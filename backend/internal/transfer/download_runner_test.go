package transfer

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
)

func TestMetadataHTTPFailurePreservesTarget(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	for _, mode := range []string{"status", "truncated", "chunked", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a.nfo")
			if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
				t.Fatal(err)
			}
			baseline, err := mediautil.MetadataFingerprint(path)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.UserAgent() != "metadata-test" {
					t.Error("missing UA")
				}
				if mode == "status" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if mode == "truncated" {
					w.Header().Set("Content-Length", "20")
					_, _ = io.WriteString(w, "short")
					return
				}
				if mode == "redirect" && r.URL.Path == "/" {
					http.Redirect(w, r, "http://"+r.Host+"/file", http.StatusFound)
					return
				}
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, "new")
			}))
			defer server.Close()

			err = helpers.DownloadFileStreamContext(context.Background(), server.URL, "metadata-test", func(reader io.Reader) error {
				return mediautil.WriteMetadataFile(path, baseline, 3, "", "", 100, func(w io.Writer) error {
					_, copyErr := io.Copy(w, reader)
					return copyErr
				}, nil)
			})
			success := mode == "chunked" || mode == "redirect"
			if (err == nil) != success {
				t.Fatalf("err=%v", err)
			}
			got, _ := os.ReadFile(path)
			want := "old"
			if success {
				want = "new"
			}
			if string(got) != want {
				t.Fatalf("got %q", got)
			}
		})
	}
}
