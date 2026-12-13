package controllers

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/realtime"

	"github.com/gin-gonic/gin"
)

func TestEventStreamSendsSSEEventAndCleansUpSubscription(t *testing.T) {
	oldHub := realtime.GlobalEventHub
	oldLifecycle := realtime.GlobalLifecycle
	realtime.GlobalEventHub = realtime.NewEventHub()
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	t.Cleanup(func() {
		realtime.GlobalEventHub = oldHub
		realtime.GlobalLifecycle = oldLifecycle
	})

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/events/stream", EventStream)
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/events/stream")
	if err != nil {
		t.Fatalf("建立 SSE 请求失败：%v", err)
	}
	defer response.Body.Close()
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("Content-Type = %q，期望 SSE", response.Header.Get("Content-Type"))
	}

	realtime.BroadcastEvent(realtime.EventUploadQueueChanged, map[string]string{"reason": "test"})
	reader := bufio.NewReader(response.Body)
	var eventFrame strings.Builder
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			t.Fatalf("读取 SSE 事件失败：%v", readErr)
		}
		eventFrame.WriteString(line)
		if line != "\n" {
			continue
		}
		if strings.Contains(eventFrame.String(), "event:upload_queue_changed") {
			break
		}
		eventFrame.Reset()
	}
	if !strings.Contains(eventFrame.String(), `"event_type":"upload_queue_changed"`) {
		t.Fatalf("SSE data 未保留完整全局事件: %s", eventFrame.String())
	}

	_ = response.Body.Close()
	deadline := time.After(time.Second)
	for realtime.GlobalEventHub.ClientCount() != 0 {
		select {
		case <-deadline:
			t.Fatal("请求结束后全局事件订阅未注销")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestEventStreamDoesNotSubscribeWhenLifecycleAlreadyStopped(t *testing.T) {
	oldHub := realtime.GlobalEventHub
	oldLifecycle := realtime.GlobalLifecycle
	realtime.GlobalEventHub = realtime.NewEventHub()
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	realtime.GlobalLifecycle.Shutdown()
	t.Cleanup(func() {
		realtime.GlobalEventHub = oldHub
		realtime.GlobalLifecycle = oldLifecycle
	})

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/events/stream", nil)

	EventStream(context)

	if realtime.GlobalEventHub.ClientCount() != 0 {
		t.Fatal("Lifecycle 已停止时不应建立全局事件订阅")
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("Lifecycle 已停止时不应写入 SSE 首帧: %q", recorder.Body.String())
	}
}

func TestSSEFrameDoesNotDelayLifecycleShutdown(t *testing.T) {
	oldLifecycle := realtime.GlobalLifecycle
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	t.Cleanup(func() {
		realtime.GlobalLifecycle = oldLifecycle
	})

	writeStarted := make(chan struct{})
	releaseWrite := make(chan struct{})
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_ = writeSSEFrame(func() error {
			close(writeStarted)
			<-releaseWrite
			return nil
		})
	}()
	<-writeStarted

	shutdownDone := make(chan struct{})
	go func() {
		realtime.GlobalLifecycle.Shutdown()
		close(shutdownDone)
	}()

	shutdownBlocked := false
	select {
	case <-shutdownDone:
	case <-time.After(100 * time.Millisecond):
		shutdownBlocked = true
	}

	close(releaseWrite)
	<-writeDone
	<-shutdownDone
	if shutdownBlocked {
		t.Fatal("单个 SSE 帧写入不应阻塞 Lifecycle Shutdown")
	}
}

func TestEventStreamStopsSubscribedConnectionOnLifecycleShutdown(t *testing.T) {
	oldHub := realtime.GlobalEventHub
	oldLifecycle := realtime.GlobalLifecycle
	realtime.GlobalEventHub = realtime.NewEventHub()
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	t.Cleanup(func() {
		realtime.GlobalEventHub = oldHub
		realtime.GlobalLifecycle = oldLifecycle
	})

	router := gin.New()
	router.GET("/events/stream", EventStream)
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := server.Client().Get(server.URL + "/events/stream")
	if err != nil {
		t.Fatalf("建立 SSE 请求失败: %v", err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	connected := readSSEFrame(t, reader)
	if !strings.Contains(connected, ": connected") {
		t.Fatalf("首帧应为 connected 注释，frame = %q", connected)
	}
	if realtime.GlobalEventHub.ClientCount() != 1 {
		t.Fatalf("当前订阅数 = %d，期望 1", realtime.GlobalEventHub.ClientCount())
	}

	realtime.GlobalLifecycle.Shutdown()
	readResult := make(chan error, 1)
	go func() {
		_, err := reader.ReadString('\n')
		readResult <- err
	}()
	select {
	case err := <-readResult:
		if err == nil {
			t.Fatal("Lifecycle 停止后 SSE 响应应结束")
		}
	case <-time.After(time.Second):
		t.Fatal("Lifecycle 停止后 SSE 响应未及时结束")
	}

	deadline := time.After(time.Second)
	for realtime.GlobalEventHub.ClientCount() != 0 {
		select {
		case <-deadline:
			t.Fatal("Lifecycle 停止后全局事件订阅未注销")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

type failingDeadlineResponseWriter struct {
	*httptest.ResponseRecorder
	writeErr error
}

func (w *failingDeadlineResponseWriter) SetWriteDeadline(time.Time) error {
	return nil
}

func (w *failingDeadlineResponseWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.ResponseRecorder.Write(p)
}

func TestWriteSSEEventAndCommentPropagateWriteErrors(t *testing.T) {
	oldLifecycle := realtime.GlobalLifecycle
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	t.Cleanup(func() {
		realtime.GlobalLifecycle = oldLifecycle
	})

	gin.SetMode(gin.TestMode)
	writeErr := errors.New("broken sse connection")

	t.Run("writeSSEEvent 返回底层写错误", func(t *testing.T) {
		rw := &failingDeadlineResponseWriter{
			ResponseRecorder: httptest.NewRecorder(),
			writeErr:         writeErr,
		}
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodGet, "/events/stream", nil)

		if err := writeSSEEvent(c, "upload_queue_changed", map[string]string{"reason": "test"}); !errors.Is(err, writeErr) {
			t.Fatalf("writeSSEEvent() err = %v，期望 %v", err, writeErr)
		}
	})

	t.Run("writeSSEComment 返回底层写错误", func(t *testing.T) {
		rw := &failingDeadlineResponseWriter{
			ResponseRecorder: httptest.NewRecorder(),
			writeErr:         writeErr,
		}
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodGet, "/events/stream", nil)

		if err := writeSSEComment(c, "keepalive"); !errors.Is(err, writeErr) {
			t.Fatalf("writeSSEComment() err = %v，期望 %v", err, writeErr)
		}
	})

	t.Run("writeSSEEvent 与 writeSSEComment 正常输出 WHATWG 帧", func(t *testing.T) {
		rw := &failingDeadlineResponseWriter{
			ResponseRecorder: httptest.NewRecorder(),
		}
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodGet, "/events/stream", nil)

		if err := writeSSEComment(c, "connected"); err != nil {
			t.Fatalf("writeSSEComment() err = %v", err)
		}
		if err := writeSSEEvent(c, "upload_queue_changed", map[string]string{"reason": "ok"}); err != nil {
			t.Fatalf("writeSSEEvent() err = %v", err)
		}
		want := ": connected\n\nevent:upload_queue_changed\ndata:{\"reason\":\"ok\"}\n\n"
		if got := rw.Body.String(); got != want {
			t.Fatalf("SSE 输出 = %q，期望 %q", got, want)
		}
	})
}

func TestSSEStreamStopErrorRecognizesClientDisconnects(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "lifecycle_stopped", err: errSSEStreamStopped, want: true},
		{name: "context_canceled", err: fmt.Errorf("wrap: %w", context.Canceled), want: true},
		{name: "net_closed", err: fmt.Errorf("wrap: %w", net.ErrClosed), want: true},
		{name: "epipe", err: fmt.Errorf("wrap: %w", syscall.EPIPE), want: true},
		{name: "econnreset", err: fmt.Errorf("wrap: %w", syscall.ECONNRESET), want: true},
		{name: "other_error", err: errors.New("unexpected write failure"), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSSEStreamStopError(tc.err); got != tc.want {
				t.Fatalf("isSSEStreamStopError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	var logBuf bytes.Buffer
	oldLogger := helpers.AppLogger
	oldHub := realtime.GlobalEventHub
	oldLifecycle := realtime.GlobalLifecycle
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	realtime.GlobalEventHub = realtime.NewEventHub()
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		realtime.GlobalEventHub = oldHub
		realtime.GlobalLifecycle = oldLifecycle
	})

	rw := &failingDeadlineResponseWriter{
		ResponseRecorder: httptest.NewRecorder(),
		writeErr:         syscall.EPIPE,
	}
	c, _ := gin.CreateTestContext(rw)
	c.Request = httptest.NewRequest(http.MethodGet, "/events/stream", nil)
	EventStream(c)
	if logBuf.Len() != 0 {
		t.Fatalf("normal client disconnect should not log error, got: %s", logBuf.String())
	}
}
