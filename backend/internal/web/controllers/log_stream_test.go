package controllers

import (
	"bufio"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/logging"
	logstream "qmediasync/internal/logging/stream"
	"qmediasync/internal/platform/testfs"
	"qmediasync/internal/realtime"
)

func TestLogStreamEmitsAppendedLogEntry(t *testing.T) {
	oldLifecycle := realtime.GlobalLifecycle
	oldLogManager := logstream.GlobalManager
	oldConfigDir := helpers.ConfigDir
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	logstream.GlobalManager = logstream.NewManager()
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() {
		realtime.GlobalLifecycle = oldLifecycle
		logstream.GlobalManager = oldLogManager
		helpers.ConfigDir = oldConfigDir
	})

	logsDir := filepath.Join(helpers.ConfigDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("创建测试日志目录失败: %v", err)
	}
	fullLogPath := filepath.Join(logsDir, "app.log")
	if err := os.WriteFile(fullLogPath, []byte("2026/07/18 10:00:00.000000 [INFO] existing\n"), 0o644); err != nil {
		t.Fatalf("写入初始日志失败: %v", err)
	}

	router := gin.New()
	router.GET("/logs/old", GetOldLogs)
	router.GET("/logs/stream", LogStream)
	snapshotResponse := httptest.NewRecorder()
	router.ServeHTTP(snapshotResponse, httptest.NewRequest(http.MethodGet, "/logs/old?path=app.log&pos=-1", nil))
	var snapshot httpapi.APIResponse[OldLogsResponse]
	if err := json.Unmarshal(snapshotResponse.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshotResponse.Code != http.StatusOK || snapshot.Data.FileID == "" {
		t.Fatal(snapshotResponse.Body.String())
	}
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := server.Client().Get(server.URL + "/logs/stream?path=app.log&cursor=" + strconv.FormatInt(snapshot.Data.Cursor, 10) + "&file_id=" + url.QueryEscape(snapshot.Data.FileID))
	if err != nil {
		t.Fatalf("建立日志 SSE 请求失败: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("日志 SSE status = %d，期望 %d", response.StatusCode, http.StatusOK)
	}

	reader := bufio.NewReader(response.Body)
	connected := readSSEFrame(t, reader)
	if !strings.Contains(connected, ": connected") {
		t.Fatalf("首帧应为 connected 注释，frame = %q", connected)
	}

	message := "appended " + strings.Repeat("中", 360000) + " tail"
	if file, err := os.OpenFile(fullLogPath, os.O_APPEND|os.O_WRONLY, 0o644); err != nil {
		t.Fatalf("打开测试日志失败: %v", err)
	} else {
		if _, err := file.WriteString("2026/07/18 10:00:01.000000 [INFO] " + message + "\n"); err != nil {
			_ = file.Close()
			t.Fatalf("追加测试日志失败: %v", err)
		}
		if err := file.Close(); err != nil {
			t.Fatalf("关闭测试日志失败: %v", err)
		}
	}

	frame := readSSEFrame(t, reader)
	if !strings.Contains(frame, "event:log_batch") {
		t.Fatalf("未收到追加日志 SSE 事件，frame length = %d", len(frame))
	}
	var batch struct {
		Entries []logstream.Entry `json:"entries"`
		FileID  string            `json:"file_id"`
	}
	for _, line := range strings.Split(frame, "\n") {
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			if err := json.Unmarshal([]byte(data), &batch); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if batch.FileID != snapshot.Data.FileID || len(batch.Entries) != 1 || batch.Entries[0].Message != message {
		t.Fatalf("追加日志被截断: message length = %d，期望 %d", len(batch.Entries), len(message))
	}
}

func TestLogStreamEmitsResyncAfterLogTruncation(t *testing.T) {
	oldLifecycle := realtime.GlobalLifecycle
	oldLogManager := logstream.GlobalManager
	oldConfigDir := helpers.ConfigDir
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	logstream.GlobalManager = logstream.NewManager()
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() {
		realtime.GlobalLifecycle = oldLifecycle
		logstream.GlobalManager = oldLogManager
		helpers.ConfigDir = oldConfigDir
	})

	logsDir := filepath.Join(helpers.ConfigDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("创建测试日志目录失败: %v", err)
	}
	fullLogPath := filepath.Join(logsDir, "app.log")
	if err := os.WriteFile(fullLogPath, []byte("2026/07/18 10:00:00.000000 [INFO] existing\n"), 0o644); err != nil {
		t.Fatalf("写入初始日志失败: %v", err)
	}

	router := gin.New()
	router.GET("/logs/stream", LogStream)
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := server.Client().Get(server.URL + "/logs/stream?path=app.log")
	if err != nil {
		t.Fatalf("建立日志 SSE 请求失败: %v", err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	_ = readSSEFrame(t, reader)

	if err := os.WriteFile(fullLogPath, nil, 0o644); err != nil {
		t.Fatalf("截断测试日志失败: %v", err)
	}
	frame := readSSEFrame(t, reader)
	if !strings.Contains(frame, "event:resync_required") || !strings.Contains(frame, "log_file_truncated") {
		t.Fatalf("截断日志后未收到 resync_required，frame = %q", frame)
	}
}

func readSSEFrame(t *testing.T, reader *bufio.Reader) string {
	t.Helper()

	type result struct {
		frame string
		err   error
	}
	resultCh := make(chan result, 1)
	go func() {
		var frame strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				resultCh <- result{err: err}
				return
			}
			frame.WriteString(line)
			if line == "\n" {
				resultCh <- result{frame: frame.String()}
				return
			}
		}
	}()

	select {
	case result := <-resultCh:
		if result.err != nil {
			t.Fatalf("读取 SSE 帧失败: %v", result.err)
		}
		return result.frame
	// 完整行可能接近 1 MiB，并行跑包时读满一帧需要数秒；这里只做有界等待，不影响生产超时。
	case <-time.After(10 * time.Second):
		t.Fatal("读取 SSE 帧超时")
		return ""
	}
}

func TestLogSnapshotAndNativeRangeDownload(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })
	logDir := filepath.Join(helpers.ConfigDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	message := "visible-entry <script>alert('日志')</script> " + strings.Repeat("中", 360000) + " tail"
	content := "2026/11/15 10:00:00.000000 [INFO] " + message + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "app.log"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/logs/old", GetOldLogs)
	router.GET("/logs/download", DownloadLogFile)
	router.GET("/logs/view", ViewLogFile)
	for _, direction := range []string{"forward", "backward"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/logs/old?path=app.log&pos=-1&direction="+direction+"&limit=10", nil))
		var snapshot httpapi.APIResponse[OldLogsResponse]
		if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || len(snapshot.Data.Entries) != 1 || snapshot.Data.Entries[0].Message != message {
			t.Fatalf("log snapshot %s: HTTP=%d entries=%d", direction, w.Code, len(snapshot.Data.Entries))
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/logs/view?path=app.log", nil))
	if w.Code != http.StatusOK || w.Body.String() != content || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("Content-Disposition") != "inline" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("native text view: HTTP=%d headers=%v bytes=%d", w.Code, w.Header(), w.Body.Len())
	}
	for _, route := range []struct{ path, contentType string }{
		{"/logs/download", "application/octet-stream"},
		{"/logs/view", "text/plain; charset=utf-8"},
	} {
		rangeRequest := httptest.NewRequest(http.MethodGet, route.path+"?path=app.log", nil)
		rangeRequest.Header.Set("Range", "bytes=0-9")
		w = httptest.NewRecorder()
		router.ServeHTTP(w, rangeRequest)
		if w.Code != http.StatusPartialContent || w.Body.String() != content[:10] || w.Header().Get("Content-Range") == "" || w.Header().Get("Content-Type") != route.contentType {
			t.Fatalf("native range %s: HTTP=%d headers=%v body=%q", route.path, w.Code, w.Header(), w.Body.String())
		}
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/logs/view?path=missing.log", nil))
	var failure httpapi.APIResponse[any]
	if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusNotFound || failure.ErrorCode != "LOG_FILE_NOT_FOUND" {
		t.Fatalf("missing text view: HTTP=%d body=%s", w.Code, w.Body.String())
	}
}

func TestLogRoutesRejectUnsafePathsBeforeNativeOutput(t *testing.T) {
	router := gin.New()
	router.GET("/logs/old", GetOldLogs)
	router.GET("/logs/stream", LogStream)
	router.GET("/logs/download", DownloadLogFile)
	router.GET("/logs/view", ViewLogFile)
	for _, route := range []string{"/logs/old", "/logs/stream", "/logs/download", "/logs/view"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, route+"?path=../private.log", nil))
		var failure httpapi.APIResponse[any]
		if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadRequest || failure.ErrorCode != "INVALID_REQUEST" || len(failure.FieldErrors) != 1 || failure.FieldErrors[0].Field != "path" {
			t.Fatalf("unsafe log path response for %s: HTTP=%d body=%s", route, w.Code, w.Body.String())
		}
	}
}

type pausedLogResponse struct {
	*httptest.ResponseRecorder
	entered, release chan struct{}
	once             sync.Once
}

func (w *pausedLogResponse) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered); <-w.release })
	return w.ResponseRecorder.Write(p)
}
func TestLogPreviewKeepsOpenedFileDuringRotation(t *testing.T) {
	oldDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	defer func() { helpers.ConfigDir = oldDir }()
	old := logging.Snapshot()
	logging.Publish(logging.Settings{MaxSizeBytes: logging.MinMaxSizeBytes})
	defer logging.Publish(old)
	r := logging.NewRuntime()
	path := filepath.Join(helpers.ConfigDir, "logs", "app.log")
	logger := r.NewLogger(path, nil, true)
	defer logger.Close()
	logger.SetFlags(0)
	original := strings.Repeat("x", 768*1024) + "\n"
	if err := logger.Output(2, original); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/logs/view", ViewLogFile)
	writer := &pausedLogResponse{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		router.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/logs/view?path=app.log", nil))
		close(done)
	}()
	select {
	case <-writer.entered:
	case <-time.After(5 * time.Second):
		close(writer.release)
		<-done
		t.Fatal("preview did not send body")
	}
	err := logger.Output(2, strings.Repeat("y", 512*1024))
	close(writer.release)
	<-done
	if err != nil {
		t.Fatalf("reader blocked rotation: %v", err)
	}
	if writer.Code != http.StatusOK || writer.Body.String() != original {
		t.Fatalf("preview changed file: HTTP=%d bytes=%d", writer.Code, writer.Body.Len())
	}
}

func TestLogStreamCatchUpValidationReturnsFieldErrors(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })

	logsDir := filepath.Join(helpers.ConfigDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "app.log"), []byte("2026/07/18 10:00:00.000000 [INFO] line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/logs/old", GetOldLogs)
	router.GET("/logs/catch-up", CatchUpLogs)

	for _, tc := range []struct {
		name      string
		query     string
		wantField string
	}{
		{name: "非法路径", query: "path=../secret.log&cursor=0", wantField: "path"},
		{name: "负游标", query: "path=app.log&cursor=-1", wantField: "cursor"},
		{name: "显式零 limit", query: "path=app.log&cursor=0&limit=0", wantField: "limit"},
		{name: "超过上限 limit", query: "path=app.log&cursor=0&limit=1001", wantField: "limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/logs/catch-up?"+tc.query, nil))
			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" || len(body.FieldErrors) != 1 || body.FieldErrors[0].Field != tc.wantField {
				t.Fatalf("CatchUpLogs(%s) = %d %s", tc.query, w.Code, w.Body.String())
			}
		})
	}

	// 缺少 file_id 保持 409 LOG_CURSOR_INVALID。
	missingID := httptest.NewRecorder()
	router.ServeHTTP(missingID, httptest.NewRequest(http.MethodGet, "/logs/catch-up?path=app.log&cursor=0", nil))
	var conflict httpapi.APIResponse[any]
	if err := json.Unmarshal(missingID.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if missingID.Code != http.StatusConflict || conflict.ErrorCode != "LOG_CURSOR_INVALID" {
		t.Fatalf("missing file_id = %d %s", missingID.Code, missingID.Body.String())
	}

	// 省略 limit 时使用默认 500 正常补读。
	snapRec := httptest.NewRecorder()
	router.ServeHTTP(snapRec, httptest.NewRequest(http.MethodGet, "/logs/old?path=app.log&pos=-1", nil))
	var snap httpapi.APIResponse[OldLogsResponse]
	if err := json.Unmarshal(snapRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	okRec := httptest.NewRecorder()
	router.ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, "/logs/catch-up?path=app.log&cursor=0&file_id="+url.QueryEscape(snap.Data.FileID), nil))
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), "line1") {
		t.Fatalf("CatchUpLogs default limit = %d %s", okRec.Code, okRec.Body.String())
	}
}

func TestLogEndpointsRejectSymlinkEscape(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	oldSyncLogDir := helpers.GlobalConfig.Log.SyncLogDir
	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig.Log.SyncLogDir = "logs/sync"
	t.Cleanup(func() {
		helpers.ConfigDir = oldConfigDir
		helpers.GlobalConfig.Log.SyncLogDir = oldSyncLogDir
	})

	logsDir := filepath.Join(helpers.ConfigDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.log")
	if err := os.WriteFile(outsideFile, []byte("2026/07/18 10:00:00.000000 [INFO] secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	leafLink := filepath.Join(logsDir, "leaf.log")
	testfs.Symlink(t, outsideFile, leafLink)
	syncDirLink := filepath.Join(logsDir, "sync")
	testfs.Symlink(t, outsideDir, syncDirLink)

	router := gin.New()
	router.GET("/logs/old", GetOldLogs)
	router.GET("/logs/download", DownloadLogFile)
	router.GET("/logs/view", ViewLogFile)
	router.GET("/logs/stream", LogStream)
	router.GET("/logs/catch-up", CatchUpLogs)

	for _, targetPath := range []string{"leaf.log", "sync/secret.log"} {
		for _, route := range []string{
			"/logs/old?path=" + url.QueryEscape(targetPath) + "&pos=-1&direction=forward",
			"/logs/old?path=" + url.QueryEscape(targetPath) + "&pos=-1&direction=backward",
			"/logs/download?path=" + url.QueryEscape(targetPath),
			"/logs/view?path=" + url.QueryEscape(targetPath),
			"/logs/stream?path=" + url.QueryEscape(targetPath),
			"/logs/catch-up?path=" + url.QueryEscape(targetPath) + "&cursor=0&file_id=abc",
		} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, route, nil))
			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s returned non-JSON: %d %s (%v)", route, w.Code, w.Body.String(), err)
			}
			if w.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" || strings.Contains(w.Body.String(), "secret") {
				t.Fatalf("%s should reject symlink with 400 INVALID_REQUEST, got HTTP=%d body=%s", route, w.Code, w.Body.String())
			}
		}
	}
}

func TestDownloadLogFileSetsPrivateNoStoreAndRFC6266Disposition(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })

	logsDir := filepath.Join(helpers.ConfigDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileName := "应用 日志.log"
	if err := os.WriteFile(filepath.Join(logsDir, fileName), []byte("2026/07/18 10:00:00.000000 [INFO] ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/logs/download", DownloadLogFile)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/logs/download?path="+url.QueryEscape(fileName), nil))

	if w.Code != http.StatusOK {
		t.Fatalf("DownloadLogFile failed: HTTP=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store, private" {
		t.Fatalf("Cache-Control = %q, want %q", got, "no-store, private")
	}
	if got := w.Header().Get("Pragma"); got != "" {
		t.Fatalf("Pragma = %q, want empty", got)
	}
	wantDisp := mime.FormatMediaType("attachment", map[string]string{"filename": fileName})
	if got := w.Header().Get("Content-Disposition"); got != wantDisp {
		t.Fatalf("Content-Disposition = %q, want %q", got, wantDisp)
	}
}

func TestGetOldLogsRejectsPosBelowMinusOne(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })

	logsDir := filepath.Join(helpers.ConfigDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "app.log"), []byte("2026/07/18 10:00:00.000000 [INFO] ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/logs/old", GetOldLogs)

	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/logs/old?path=app.log&direction=backward&pos=-2", nil))
	var badResp httpapi.APIResponse[any]
	if err := json.Unmarshal(badRec.Body.Bytes(), &badResp); err != nil {
		t.Fatal(err)
	}
	if badRec.Code != http.StatusBadRequest || badResp.ErrorCode != "INVALID_REQUEST" || len(badResp.FieldErrors) != 1 || badResp.FieldErrors[0].Field != "pos" {
		t.Fatalf("pos=-2 expected 400 INVALID_REQUEST on pos, got %d %s", badRec.Code, badRec.Body.String())
	}

	okRec := httptest.NewRecorder()
	router.ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, "/logs/old?path=app.log&direction=backward&pos=-1", nil))
	if okRec.Code != http.StatusOK {
		t.Fatalf("pos=-1 expected 200 OK, got %d %s", okRec.Code, okRec.Body.String())
	}
}
