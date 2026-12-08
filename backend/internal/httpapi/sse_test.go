package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

type failingSSEWriter struct {
	err error
}

func (f failingSSEWriter) Write(_ []byte) (int, error) {
	return 0, f.err
}

func TestWriteSSEEvent(t *testing.T) {
	tests := []struct {
		name  string
		event string
		id    string
		data  any
		want  string
	}{
		{
			name:  "结构体 JSON 编码并携带 id 和 event",
			event: "task_patch",
			id:    "epoch1:42",
			data: struct {
				SyncID uint   `json:"sync_id"`
				Status string `json:"status"`
			}{SyncID: 7, Status: "running"},
			want: "id:epoch1:42\nevent:task_patch\ndata:{\"sync_id\":7,\"status\":\"running\"}\n\n",
		},
		{
			name:  "省略空 id 与空 event",
			event: "",
			id:    "",
			data:  map[string]int{"count": 3},
			want:  "data:{\"count\":3}\n\n",
		},
		{
			name:  "纯文本多行按 CRLF CR LF 拆分为多行 data 帧",
			event: "message",
			id:    "1",
			data:  "first\r\nsecond\nthird\rfourth",
			want:  "id:1\nevent:message\ndata:first\ndata:second\ndata:third\ndata:fourth\n\n",
		},
		{
			name:  "以空格开头的单行与多行纯文本额外补一个前导空格以无损通过 EventSource 解码",
			event: "message",
			id:    "2",
			data:  " leading\n  two\r\nplain\n ",
			want:  "id:2\nevent:message\ndata:  leading\ndata:   two\ndata:plain\ndata:  \n\n",
		},
		{
			name:  "单行前导空格文本额外补一个空格",
			event: "text",
			id:    "",
			data:  " hello",
			want:  "event:text\ndata:  hello\n\n",
		},
		{
			name:  "空字符串仍输出有效空 data 帧",
			event: "ping",
			id:    "",
			data:  "",
			want:  "event:ping\ndata:\n\n",
		},
		{
			name:  "剥离 event 与 id 中的换行及 NUL 防止帧注入",
			event: "log_batch\r\ndata:injected",
			id:    "10\r\n20\x0030",
			data:  "ok",
			want:  "id:102030\nevent:log_batchdata:injected\ndata:ok\n\n",
		},
		{
			name:  "仅包含换行的 event 和 id 在剥离后省略字段行",
			event: "\r\n",
			id:    "\n\x00",
			data:  "clean",
			want:  "data:clean\n\n",
		},
		{
			name:  "RawMessage 原样输出",
			event: "raw",
			id:    "9",
			data:  json.RawMessage(`{"ok":true}`),
			want:  "id:9\nevent:raw\ndata:{\"ok\":true}\n\n",
		},
		{
			name:  "nil 数据编码为 null",
			event: "empty",
			id:    "",
			data:  nil,
			want:  "event:empty\ndata:null\n\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := WriteSSEEvent(&buf, tt.event, tt.id, tt.data); err != nil {
				t.Fatalf("WriteSSEEvent() error = %v", err)
			}
			if got := buf.String(); got != tt.want {
				t.Fatalf("WriteSSEEvent() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWriteSSEEventErrors(t *testing.T) {
	t.Run("nil writer 返回错误", func(t *testing.T) {
		if err := WriteSSEEvent(nil, "ev", "1", "hi"); err == nil {
			t.Fatal("WriteSSEEvent(nil) error = nil, want error")
		}
	})

	t.Run("不可序列化数据不写入半截帧", func(t *testing.T) {
		var buf bytes.Buffer
		if err := WriteSSEEvent(&buf, "broken", "1", make(chan int)); err == nil {
			t.Fatal("WriteSSEEvent(chan) error = nil, want error")
		}
		if buf.Len() != 0 {
			t.Fatalf("序列化失败后不应写入任何字节，实际写入 %q", buf.String())
		}
	})

	t.Run("底层写错误直接返回", func(t *testing.T) {
		writeErr := errors.New("broken pipe")
		err := WriteSSEEvent(failingSSEWriter{err: writeErr}, "ev", "1", "hi")
		if !errors.Is(err, writeErr) {
			t.Fatalf("WriteSSEEvent() error = %v, want %v", err, writeErr)
		}
	})
}

func TestWriteSSEComment(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteSSEComment(&buf, "connected"); err != nil {
		t.Fatalf("WriteSSEComment() error = %v", err)
	}
	if got := buf.String(); got != ": connected\n\n" {
		t.Fatalf("WriteSSEComment() = %q, want %q", got, ": connected\n\n")
	}

	buf.Reset()
	if err := WriteSSEComment(&buf, "line1\r\nline2"); err != nil {
		t.Fatalf("WriteSSEComment(multiline) error = %v", err)
	}
	if got := buf.String(); got != ": line1\n: line2\n\n" {
		t.Fatalf("WriteSSEComment(multiline) = %q, want %q", got, ": line1\n: line2\n\n")
	}

	if err := WriteSSEComment(nil, "x"); err == nil {
		t.Fatal("WriteSSEComment(nil) error = nil, want error")
	}
}
