package controllers

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	logstream "qmediasync/internal/logging/stream"
	"qmediasync/internal/realtime"
	"qmediasync/internal/web/requests"

	"github.com/gin-gonic/gin"
)

// LogEntry 是日志条目结构。
type LogEntry = logstream.Entry

// parseLogLine 解析日志行，提取级别、消息和时间戳。
func parseLogLine(line string) LogEntry {
	return logstream.ParseLine(line)
}

type OldLogsResponse struct {
	Entries  []LogEntry `json:"entries"`
	FileID   string     `json:"file_id"`
	Pos      int64      `json:"pos"`
	StartPos int64      `json:"start_pos"`
	Cursor   int64      `json:"cursor"`
}

// GetOldLogs 通过 HTTP 接口获取旧日志，返回 JSON 格式。
func GetOldLogs(c *gin.Context) {
	var req requests.OldLogsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	file, stat, fullLogPath, fileID, err := openVerifiedLogFile(req.Path, req.FileID)
	if err != nil {
		logFileFailure(c, err, "读取日志文件失败")
		return
	}
	if req.Direction == "forward" {
		_ = file.Close()
		entries, start, cursor, resolvedFileID, err := logstream.ReadHistoryPage(fullLogPath, req.Pos, req.Limit, fileID)
		if err != nil {
			logFileFailure(c, err, "读取日志文件失败")
			return
		}
		completeCursor := cursor
		if len(entries) > 0 && entries[len(entries)-1].Cursor == 0 {
			completeCursor = start
			if len(entries) > 1 {
				completeCursor = entries[len(entries)-2].Cursor
			}
		}
		slices.Reverse(entries)
		httpapi.Success(c, http.StatusOK, OldLogsResponse{Entries: entries, FileID: resolvedFileID, Pos: start, StartPos: cursor, Cursor: completeCursor}, "")
		return
	}
	defer file.Close()
	if req.FileID != "" && req.Pos > stat.Size() {
		logFileFailure(c, logstream.ErrCursorInvalid, "读取日志文件失败")
		return
	}
	lines, newPos, err := helpers.ReadLinesFromFile(file, req.Pos, req.Limit, req.Direction)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取日志文件失败", Cause: err})
		return
	}
	entries := make([]LogEntry, 0, len(lines))
	for _, line := range lines {
		entries = append(entries, parseLogLine(line))
	}
	httpapi.Success(c, http.StatusOK, OldLogsResponse{Entries: entries, FileID: fileID, Pos: newPos, StartPos: req.Pos}, "")
}

func openLogFileInRoot(reqPath string) (*os.File, os.FileInfo, string, error) {
	logsDir := filepath.Join(helpers.ConfigDir, "logs")
	file, info, err := helpers.OpenRegularFileInRoot(logsDir, reqPath)
	if err != nil {
		return nil, nil, "", err
	}
	fullLogPath := filepath.Join(logsDir, filepath.Clean(filepath.FromSlash(strings.TrimSpace(reqPath))))
	return file, info, fullLogPath, nil
}

// openVerifiedLogFile 先经 os.OpenRoot 校验日志路径并打开受约束句柄，再核对 logstream.OpenFile 返回同一文件身份。
func openVerifiedLogFile(reqPath, expectedFileID string) (*os.File, os.FileInfo, string, string, error) {
	verifiedFile, verifiedInfo, fullLogPath, err := openLogFileInRoot(reqPath)
	if err != nil {
		return nil, nil, "", "", err
	}
	file, stat, fileID, err := logstream.OpenFile(fullLogPath, expectedFileID)
	_ = verifiedFile.Close()
	if err != nil {
		return nil, nil, "", "", err
	}
	if !os.SameFile(verifiedInfo, stat) {
		_ = file.Close()
		return nil, nil, "", "", helpers.ErrPathOutsideRoot
	}
	return file, stat, fullLogPath, fileID, nil
}

func logFileFailure(c *gin.Context, err error, message string) {
	status, failure := http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: message, Cause: err}
	switch {
	case errors.Is(err, logstream.ErrCursorInvalid):
		status, failure.Code, failure.Message = http.StatusConflict, "LOG_CURSOR_INVALID", "日志位置已失效，请重新加载日志"
	case errors.Is(err, helpers.ErrPathOutsideRoot):
		status, failure.Code, failure.Message = http.StatusBadRequest, "INVALID_REQUEST", "日志文件路径不合法"
		failure.FieldErrors = []httpapi.FieldError{{Field: "path", Message: "路径不合法"}}
	case errors.Is(err, logstream.ErrNotRegular), errors.Is(err, helpers.ErrNotRegularFile):
		status, failure.Code, failure.Message = http.StatusBadRequest, "INVALID_REQUEST", "日志目标不是普通文件"
		failure.FieldErrors = []httpapi.FieldError{{Field: "path", Message: "不是普通文件"}}
	case os.IsNotExist(err):
		status, failure.Code, failure.Message = http.StatusNotFound, "LOG_FILE_NOT_FOUND", "日志文件不存在"
	}
	httpapi.Failure(c, status, failure)
}

// DownloadLogFile 下载日志文件。
func DownloadLogFile(c *gin.Context) {
	serveLogFile(c, false)
}

// ViewLogFile 以内联纯文本展示完整日志文件。
func ViewLogFile(c *gin.Context) {
	serveLogFile(c, true)
}

func serveLogFile(c *gin.Context, inline bool) {
	var req requests.LogFileRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	file, info, fullLogPath, err := openLogFileInRoot(req.Path)
	if err != nil {
		logFileFailure(c, err, "读取日志文件失败")
		return
	}
	defer file.Close()
	if inline {
		c.Header("Content-Disposition", "inline")
		c.Header("Content-Type", "text/plain; charset=utf-8")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Cache-Control", "no-store")
	} else {
		c.Header("Content-Description", "File Transfer")
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(fullLogPath)}))
		c.Header("Content-Type", "application/octet-stream")
		c.Header("Content-Transfer-Encoding", "binary")
		c.Header("Expires", "0")
		c.Header("Cache-Control", "no-store, private")
	}
	http.ServeContent(c.Writer, c.Request, info.Name(), info.ModTime(), file)
}

// LogStream 推送指定日志文件的新增日志行。
func LogStream(c *gin.Context) {
	fullLogPath, cursor, fileID, ok := prepareLogStream(c)
	if !ok {
		return
	}

	streamCtx, cleanup := realtime.GlobalLifecycle.StreamContext(c.Request.Context())
	defer cleanup()
	if isSSEStreamStopped(streamCtx) {
		return
	}

	messages, unsubscribe, err := logstream.GlobalManager.Subscribe(streamCtx, fullLogPath, cursor, 256, fileID)
	if err != nil {
		logFileFailure(c, err, "订阅日志流失败")
		return
	}
	defer unsubscribe()
	if isSSEStreamStopped(streamCtx) {
		return
	}
	setSSEHeaders(c)
	if err := writeSSEComment(c, "connected"); err != nil {
		if isSSEStreamStopError(err) {
			return
		}
		helpers.AppLogger.Errorf("日志 SSE 建连失败: %v", err)
		return
	}

	keepalive := time.NewTicker(sseKeepaliveInterval)
	defer keepalive.Stop()
	flushTick := time.NewTicker(100 * time.Millisecond)
	defer flushTick.Stop()
	entries := make([]logstream.Entry, 0, 100)
	bytes := 0
	flush := func() error {
		if len(entries) == 0 {
			return nil
		}
		last := entries[len(entries)-1].Cursor
		err := writeSSEEventWithID(c, "log_batch", strconv.FormatInt(last, 10), gin.H{"entries": entries, "cursor": last, "file_id": fileID})
		entries = entries[:0]
		bytes = 0
		return err
	}
	for {
		select {
		case <-streamCtx.Done():
			return
		case <-flushTick.C:
			if err := flush(); err != nil {
				return
			}
		case <-keepalive.C:
			if isSSEStreamStopped(streamCtx) {
				return
			}
			if err := writeSSEComment(c, "keepalive"); err != nil {
				if isSSEStreamStopError(err) {
					return
				}
				helpers.AppLogger.Errorf("写入日志 SSE 心跳失败: %v", err)
				return
			}
		case message, ok := <-messages:
			if !ok {
				_ = flush()
				return
			}
			if isSSEStreamStopped(streamCtx) {
				return
			}
			switch message.Type {
			case "log_append":
				entries = append(entries, message.Entry)
				bytes += len(message.Entry.Message)
				if len(entries) >= 100 || bytes >= 64*1024 {
					err = flush()
				}
			case "resync_required", "error":
				if err = flush(); err != nil {
					return
				}
				err = writeSSEEvent(c, message.Type, gin.H{"reason": message.Reason})
			default:
				continue
			}
			if err != nil {
				if isSSEStreamStopError(err) {
					return
				}
				helpers.AppLogger.Errorf("写入日志 SSE 事件失败: %v", err)
				return
			}
		}
	}
}

func prepareLogStream(c *gin.Context) (string, int64, string, bool) {
	req := requests.LogFileRequest{Path: c.Query("path")}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return "", 0, "", false
	}
	file, stat, fullLogPath, fileID, err := openVerifiedLogFile(req.Path, c.Query("file_id"))
	if err != nil {
		logFileFailure(c, err, "读取日志文件失败")
		return "", 0, "", false
	}
	defer file.Close()
	cursor := stat.Size()
	requested := c.GetHeader("Last-Event-ID")
	if requested == "" {
		requested = c.Query("cursor")
	}
	if requested != "" {
		parsed, parseErr := strconv.ParseInt(requested, 10, 64)
		if parseErr != nil || parsed < 0 || parsed > cursor || c.Query("file_id") == "" {
			logFileFailure(c, logstream.ErrCursorInvalid, "读取日志文件失败")
			return "", 0, "", false
		}
		cursor = parsed
	}
	return fullLogPath, cursor, fileID, true
}

// CatchUpLogs 按完整行分页补读，未完成尾行留待后续换行。
func CatchUpLogs(c *gin.Context) {
	var req requests.CatchUpLogsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	file, _, path, fileID, err := openVerifiedLogFile(req.Path, req.FileID)
	if err != nil {
		logFileFailure(c, err, "补读日志失败")
		return
	}
	_ = file.Close()
	if req.FileID == "" {
		logFileFailure(c, logstream.ErrCursorInvalid, "补读日志失败")
		return
	}
	entries, cursor, end, err := logstream.ReadEntriesFromCursor(path, req.Cursor, req.NormalizedLimit(), fileID)
	if err != nil {
		logFileFailure(c, err, "补读日志失败")
		return
	}
	httpapi.Success(c, http.StatusOK, gin.H{"entries": entries, "cursor": cursor, "file_id": req.FileID, "has_more": len(entries) > 0 && cursor < end}, "")
}
