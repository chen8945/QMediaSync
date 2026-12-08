package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

var (
	sseEventSanitizer = strings.NewReplacer("\r", "", "\n", "")
	sseIDSanitizer    = strings.NewReplacer("\r", "", "\n", "", "\x00", "")
)

// WriteSSEEvent 按 WHATWG EventSource 规范将单个 SSE 事件帧写入 w。
// event 和 id 会剥离换行（id 额外剥离 NUL）以防止帧注入；
// string 载荷按行拆分为多行 data: 帧，其他类型通过 encoding/json 序列化后输出，
// 序列化失败时不会向 w 写入任何半截数据。
func WriteSSEEvent(w io.Writer, event, id string, data any) error {
	if w == nil {
		return errors.New("sse writer is nil")
	}

	payload, err := encodeSSEData(data)
	if err != nil {
		return err
	}

	sanitizedID := sseIDSanitizer.Replace(id)
	sanitizedEvent := sseEventSanitizer.Replace(event)

	var buf bytes.Buffer
	buf.Grow(len(sanitizedID) + len(sanitizedEvent) + len(payload) + 32)
	if sanitizedID != "" {
		buf.WriteString("id:")
		buf.WriteString(sanitizedID)
		buf.WriteByte('\n')
	}
	if sanitizedEvent != "" {
		buf.WriteString("event:")
		buf.WriteString(sanitizedEvent)
		buf.WriteByte('\n')
	}
	writeSSELines(&buf, "data:", payload)
	buf.WriteByte('\n')

	_, err = w.Write(buf.Bytes())
	return err
}

// WriteSSEComment 将 SSE 注释帧写入 w，常用于建连确认与保活心跳。
func WriteSSEComment(w io.Writer, comment string) error {
	if w == nil {
		return errors.New("sse writer is nil")
	}

	var buf bytes.Buffer
	buf.Grow(len(comment) + 8)
	writeSSELines(&buf, ": ", comment)
	buf.WriteByte('\n')

	_, err := w.Write(buf.Bytes())
	return err
}

func encodeSSEData(data any) (string, error) {
	switch v := data.(type) {
	case string:
		return v, nil
	case json.RawMessage:
		if len(v) == 0 {
			return "null", nil
		}
		return string(v), nil
	default:
		encoded, err := json.Marshal(data)
		if err != nil {
			return "", err
		}
		return string(encoded), nil
	}
}

func writeSSELines(buf *bytes.Buffer, prefix, text string) {
	escapeLeadingSpace := prefix == "data:"
	writeLine := func(line string) {
		buf.WriteString(prefix)
		if escapeLeadingSpace && strings.HasPrefix(line, " ") {
			buf.WriteByte(' ')
		}
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	if !strings.ContainsAny(text, "\r\n") {
		writeLine(text)
		return
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	for line := range strings.SplitSeq(normalized, "\n") {
		writeLine(line)
	}
}
