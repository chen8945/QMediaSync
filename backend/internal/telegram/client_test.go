package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"qmediasync/internal/notification"
)

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("等待操作超时")
		var zero T
		return zero
	}
}
func success(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
}

func TestSendPreservesTextEntitiesAndStreamsFiles(t *testing.T) {
	var mu sync.Mutex
	var messages []string
	var files atomic.Int32
	photo := strings.Repeat("photo-data", 10000)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getMe") {
			t.Error("发送不应探测 getMe")
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		if strings.HasSuffix(r.URL.Path, "sendPhoto") {
			if r.ContentLength != -1 {
				t.Error("本地上传应在读取期间发送")
			}
			file, _, err := r.FormFile("photo")
			if err != nil {
				t.Error(err)
				return
			}
			defer file.Close()
			data, _ := io.ReadAll(file)
			if string(data) != photo {
				t.Error("图片内容改变")
			}
			files.Add(1)
		} else {
			mu.Lock()
			messages = append(messages, r.FormValue("text"))
			mu.Unlock()
			if r.FormValue("parse_mode") != "" {
				t.Error("动态文本不能作为 HTML 执行")
			}
			var entities []models.MessageEntity
			if err := json.Unmarshal([]byte(r.FormValue("entities")), &entities); err != nil && r.FormValue("entities") != "" {
				t.Error(err)
			}
			for _, entity := range entities {
				if entity.Offset < 0 || entity.Length <= 0 || entity.Offset+entity.Length > units(r.FormValue("text")) {
					t.Error("实体偏移超出本段文本")
				}
			}
		}
		success(w)
	}))
	defer remote.Close()
	c, err := newClient("token", "", remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.http.CloseIdleConnections()
	path := filepath.Join(t.TempDir(), "image.jpg")
	if err := os.WriteFile(path, []byte(photo), 0600); err != nil {
		t.Fatal(err)
	}
	n := &notification.Notification{Title: "<b>标题 & 😀</b>", Content: strings.Repeat("😀<>&中文", 1500), Image: path, Metadata: map[string]any{"<key>": "&value"}}
	if err := c.send(t.Context(), "123", n); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	joined := strings.Join(messages, "")
	mu.Unlock()
	if joined != render(n).body || files.Load() != 1 {
		t.Fatal("长题注、特殊字符或图片丢失")
	}
	for _, part := range messages {
		if units(part) > 4096 {
			t.Fatal("消息超出限制")
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("Send 返回后文件仍被占用：%v", err)
	}
}

func TestSendTextSkipsBlankPartsAndKeepsEntitiesAndKeyboard(t *testing.T) {
	bold := func(offset, length int) []models.MessageEntity {
		return []models.MessageEntity{{Type: models.MessageEntityTypeBold, Offset: offset, Length: length}}
	}
	boundary := "😀" + strings.Repeat("x", 4094)
	for _, test := range []struct {
		name  string
		value text
		want  []text
	}{
		{
			name:  "通知末尾仅有换行",
			value: render(&notification.Notification{Title: "A", Content: strings.Repeat("x", 4094)}),
			want:  []text{{body: "A\n" + strings.Repeat("x", 4094), entities: bold(0, 1)}},
		},
		{
			name:  "跳过首段与中间空白后保留实体偏移",
			value: text{body: strings.Repeat(" ", 4096) + boundary + strings.Repeat("\n", 4096) + "结束", entities: append(bold(4096, 2), bold(12288, 2)...)},
			want:  []text{{body: boundary, entities: bold(0, 2)}, {body: "结束", entities: bold(0, 2)}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			type message struct {
				text
				keyboard models.InlineKeyboardMarkup
			}
			received := make(chan message, 4)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
					return
				}
				defer r.MultipartForm.RemoveAll()
				if strings.TrimSpace(r.FormValue("text")) == "" {
					w.WriteHeader(http.StatusBadRequest)
					io.WriteString(w, `{"ok":false,"error_code":400,"description":"Text must be non-empty"}`)
					return
				}
				m := message{text: text{body: r.FormValue("text")}}
				for field, destination := range map[string]any{"entities": &m.entities, "reply_markup": &m.keyboard} {
					if value := r.FormValue(field); value != "" {
						if err := json.Unmarshal([]byte(value), destination); err != nil {
							t.Error(err)
						}
					}
				}
				received <- m
				success(w)
			}))
			defer remote.Close()
			c, err := newClient("token", "", remote.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer c.http.CloseIdleConnections()
			keyboard := models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("状态", "status")}}}
			if err := c.sendText(t.Context(), "123", test.value, &keyboard); err != nil {
				t.Fatal(err)
			}
			if len(received) != len(test.want) {
				t.Fatalf("发送段数错误：%d", len(received))
			}
			for i, want := range test.want {
				got := <-received
				if !reflect.DeepEqual(got.text, want) {
					t.Fatalf("第 %d 段正文或实体改变：%+v", i+1, got.text)
				}
				var wantKeyboard models.InlineKeyboardMarkup
				if i == len(test.want)-1 {
					wantKeyboard = keyboard
				}
				if !reflect.DeepEqual(got.keyboard, wantKeyboard) {
					t.Fatalf("第 %d 段键盘错误：%+v", i+1, got.keyboard)
				}
			}
		})
	}
}

func TestSendFallbackAndUnknownDelivery(t *testing.T) {
	for _, code := range []int{400, 403, 500} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var textCalls atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if strings.HasSuffix(r.URL.Path, "sendPhoto") {
					fmtBody := map[string]any{"ok": false, "error_code": code, "description": "rejected"}
					_ = json.NewEncoder(w).Encode(fmtBody)
				} else {
					textCalls.Add(1)
					success(w)
				}
			}))
			defer remote.Close()
			c, err := newClient("token", "", remote.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer c.http.CloseIdleConnections()
			err = c.send(t.Context(), "123", &notification.Notification{Title: "title", Content: "body", Image: "https://example.invalid/photo.jpg"})
			if code == 400 {
				if err != nil || textCalls.Load() != 1 {
					t.Fatal("确定图片拒绝未回退文本", err)
				}
			} else if err == nil || textCalls.Load() != 0 {
				t.Fatal("不明确或权限错误不应补发")
			}
		})
	}
}

func TestUploadCancellationReleasesFileAndRequest(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-release }))
	defer remote.Close()
	defer close(release)
	path := filepath.Join(t.TempDir(), "large.jpg")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Truncate(32 << 20); err != nil {
		t.Fatal(err)
	}
	file.Close()
	c, err := newClient("token", "", remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.http.CloseIdleConnections()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.upload(ctx, "123", path, text{}) }()
	await(t, entered)
	cancel()
	if err := await(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("未保留取消错误链：%v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("取消后仍持有文件：%v", err)
	}
}

func TestRateLimitUsesWrappedErrorAndTotalBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attempted := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- retry(ctx, func() error {
			close(attempted)
			return errors.Join(errors.New("send"), &bot.TooManyRequestsError{RetryAfter: 60})
		})
	}()
	await(t, attempted)
	cancel()
	if err := await(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

}

func TestSendNormalizesInvalidUTF8WithoutDroppingSurroundingText(t *testing.T) {
	received := make(chan string, 1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		received <- r.FormValue("text")
		success(w)
	}))
	defer remote.Close()
	c, err := newClient("token", "", remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.http.CloseIdleConnections()
	if err := c.send(t.Context(), "123", &notification.Notification{Title: "标题", Content: "prefix\xff\xfe😀suffix"}); err != nil {
		t.Fatal(err)
	}
	if value := await(t, received); value != "标题\nprefix��😀suffix\n" {
		t.Fatalf("文本损坏：%q", value)
	}
}
