package https

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestProxyPassPreservesCancellationError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/image", nil)
	err := ProxyPass(req, httptest.NewRecorder(), "http://127.0.0.1:1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("proxy error = %v, want wrapped context.Canceled", err)
	}
}

func TestProxyPassReturnsResponseCopyErrors(t *testing.T) {
	writeErr := errors.New("client write failed")
	for _, tt := range []struct {
		name     string
		writeErr error
		wantErr  error
	}{
		{name: "upstream_read", wantErr: io.ErrUnexpectedEOF},
		{name: "client_write", writeErr: writeErr, wantErr: writeErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "10")
				_, _ = io.WriteString(w, "part")
			}))
			defer origin.Close()
			var writer http.ResponseWriter = httptest.NewRecorder()
			if tt.writeErr != nil {
				writer = proxyFailingWriter{ResponseWriter: writer, err: tt.writeErr}
			}
			err := ProxyPass(httptest.NewRequest(http.MethodGet, "/stream", nil), writer, origin.URL)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("copy error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

type proxyFailingWriter struct {
	http.ResponseWriter
	err error
}

func (w proxyFailingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestProxyPassStripsQMSCredentialsAndSetCookieWithoutMutatingInbound(t *testing.T) {
	var receivedHeader http.Header
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Clone()
		http.SetCookie(w, &http.Cookie{Name: "auth_token", Value: "hijack", Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: "hijack", Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "emby_session", Value: "upstream-ok", Path: "/", HttpOnly: true})
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer origin.Close()

	req := httptest.NewRequest(http.MethodGet, "/Items/1", nil)
	req.Header.Set("Cookie", "auth_token=qms-auth; csrf_token=qms-csrf; emby_cookie=stay")
	req.Header.Set("X-API-Key", "qms-api-key")
	req.Header.Set("X-CSRF-Token", "qms-csrf-token")
	req.Header.Set("X-Restore-Receipt", "qms-receipt")
	req.Header.Set("Authorization", `MediaBrowser Token="emby-secret"`)
	inboundSnapshot := req.Header.Clone()

	rec := httptest.NewRecorder()
	if err := ProxyPass(req, rec, origin.URL); err != nil {
		t.Fatalf("ProxyPass error: %v", err)
	}
	if !reflect.DeepEqual(req.Header, inboundSnapshot) {
		t.Fatalf("inbound request header mutated: got=%v want=%v", req.Header, inboundSnapshot)
	}
	for _, forbidden := range []string{"X-API-Key", "X-CSRF-Token", "X-Restore-Receipt"} {
		if got := receivedHeader.Get(forbidden); got != "" {
			t.Fatalf("outbound leaked reserved header %s=%q", forbidden, got)
		}
	}
	if receivedHeader.Get("Authorization") != `MediaBrowser Token="emby-secret"` {
		t.Fatalf("outbound lost Emby Authorization header: %v", receivedHeader)
	}
	upstreamReq := &http.Request{Header: receivedHeader}
	if _, err := upstreamReq.Cookie("auth_token"); err == nil {
		t.Fatal("outbound leaked auth_token cookie")
	}
	if _, err := upstreamReq.Cookie("csrf_token"); err == nil {
		t.Fatal("outbound leaked csrf_token cookie")
	}
	if c, err := upstreamReq.Cookie("emby_cookie"); err != nil || c.Value != "stay" {
		t.Fatalf("outbound dropped non-QMS cookie: %v %v", c, err)
	}

	respCookies := rec.Result().Cookies()
	if len(respCookies) != 1 || respCookies[0].Name != "emby_session" || respCookies[0].Value != "upstream-ok" {
		t.Fatalf("response Set-Cookie mismatch: %+v", respCookies)
	}
}

type trackingBody struct {
	io.Reader
	closes int
}

func (b *trackingBody) Close() error {
	b.closes++
	return nil
}

type errReader struct {
	err error
}

func (r errReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestExtractReqBodySmallBodyExtractsAndClosesOriginal(t *testing.T) {
	orig := &trackingBody{Reader: strings.NewReader(`{"MediaSourceId":"ms-1"}`)}
	gotBytes, restored, err := ExtractReqBody(orig)
	if err != nil {
		t.Fatalf("ExtractReqBody error: %v", err)
	}
	if string(gotBytes) != `{"MediaSourceId":"ms-1"}` {
		t.Fatalf("extracted = %q, want JSON body", gotBytes)
	}
	if orig.closes != 1 {
		t.Fatalf("orig closes = %d, want 1", orig.closes)
	}
	reRead, err := io.ReadAll(restored)
	if err != nil || string(reRead) != `{"MediaSourceId":"ms-1"}` {
		t.Fatalf("restored read = %q err=%v", reRead, err)
	}
	_ = restored.Close()
}

func TestExtractReqBodyOversizedRestoresStreamAndPreservesCloser(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), MaxExtractReqBodyBytes+1024)
	orig := &trackingBody{Reader: bytes.NewReader(payload)}

	gotBytes, restored, err := ExtractReqBody(orig)
	if err != nil {
		t.Fatalf("ExtractReqBody oversized error: %v", err)
	}
	if gotBytes != nil {
		t.Fatalf("expected nil extracted bytes for oversized body, got %d bytes", len(gotBytes))
	}
	if orig.closes != 0 {
		t.Fatalf("original Closer closed prematurely before restored body closed: %d", orig.closes)
	}
	reRead, err := io.ReadAll(restored)
	if err != nil {
		t.Fatalf("reading restored body failed: %v", err)
	}
	if !bytes.Equal(reRead, payload) {
		t.Fatalf("restored body mismatch: got %d bytes, want %d bytes", len(reRead), len(payload))
	}
	if err := restored.Close(); err != nil {
		t.Fatalf("restored Close error: %v", err)
	}
	if orig.closes != 1 {
		t.Fatalf("orig closes after restored.Close() = %d, want 1", orig.closes)
	}
}

func TestExtractReqBodyReadErrorClosesOriginal(t *testing.T) {
	readErr := errors.New("boom")
	orig := &trackingBody{Reader: errReader{err: readErr}}
	gotBytes, restored, err := ExtractReqBody(orig)
	if !errors.Is(err, readErr) {
		t.Fatalf("err = %v, want %v", err, readErr)
	}
	if gotBytes != nil || restored != nil {
		t.Fatalf("expected nil outputs on error, got bytes=%v restored=%v", gotBytes, restored)
	}
	if orig.closes != 1 {
		t.Fatalf("orig closes = %d, want 1", orig.closes)
	}
}
