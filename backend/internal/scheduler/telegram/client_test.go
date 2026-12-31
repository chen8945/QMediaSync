package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"unicode/utf16"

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
		{
			name:  "优先保留目录条目和段落",
			value: text{body: strings.Repeat("甲", 3000) + "\n\n" + strings.Repeat("乙", 1500), entities: bold(3002, 1500)},
			want:  []text{{body: strings.Repeat("甲", 3000) + "\n\n"}, {body: strings.Repeat("乙", 1500), entities: bold(0, 1500)}},
		},
		{
			name:  "超长字段保留跨段实体",
			value: text{body: strings.Repeat("😀", 2500), entities: bold(0, 5000)},
			want:  []text{{body: strings.Repeat("😀", 2048), entities: bold(0, 4096)}, {body: strings.Repeat("😀", 452), entities: bold(0, 904)}},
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestUploadCancellationTakesPrecedenceOverPipeError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, []byte("photo"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &client{endpoint: "http://example.invalid", http: &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			cancel()
			return nil, io.ErrClosedPipe
		}),
	}}
	if err := c.upload(ctx, "123", path, text{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("上传取消错误 = %v，期望 context.Canceled", err)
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

func TestResultNotificationsSendStructuredFactsAndBoldNames(t *testing.T) {
	received := make(chan text, 1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		body, entities := "text", "entities"
		if strings.HasSuffix(r.URL.Path, "sendPhoto") {
			body, entities = "caption", "caption_entities"
		}
		value := text{body: r.FormValue(body)}
		if encoded := r.FormValue(entities); encoded != "" {
			if err := json.Unmarshal([]byte(encoded), &value.entities); err != nil {
				t.Error(err)
			}
		}
		if r.FormValue("parse_mode") != "" {
			t.Error("动态媒体名不能解析为 HTML")
		}
		received <- value
		success(w)
	}))
	defer remote.Close()
	c, err := newClient("token", "", remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.http.CloseIdleConnections()
	for _, media := range []struct{ kind, name string }{{"movie", "电影"}, {"tvshow", "电视剧"}} {
		kind := media.kind
		for _, year := range []int{2026, 0, -1} {
			t.Run(fmt.Sprintf("%s/%d", kind, year), func(t *testing.T) {
				result := &notification.ScrapeResult{Name: "<示例 & 😀>", Year: year, MediaType: kind, Category: "剧情", Resolution: "2160p"}
				if kind == "tvshow" {
					result.Episodes = "S01E01-03"
				}
				n := &notification.Notification{Type: notification.ScrapeFinished, Title: "旧标题", Content: "旧正文", Image: "https://example.invalid/poster.jpg", Timestamp: time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC), Metadata: map[string]any{"原元数据": "保留"}, ScrapeResult: result}
				if err := c.send(t.Context(), "123", n); err != nil {
					t.Fatal(err)
				}
				value := await(t, received)
				name := result.Name
				if year > 0 {
					name += fmt.Sprintf("（%d）", year)
				}
				encoded := utf16.Encode([]rune(value.body))
				var bold []string
				for _, entity := range value.entities {
					if entity.Type == models.MessageEntityTypeBold {
						bold = append(bold, string(utf16.Decode(encoded[entity.Offset:entity.Offset+entity.Length])))
					}
				}
				if !reflect.DeepEqual(bold, []string{"✅ 刮削整理完成", name, "原元数据:"}) {
					t.Fatal("结果、媒体名或元数据实体不符", bold)
				}
				for _, field := range []string{"📊 类型：" + media.name, "🏷️ 类别：剧情", "🖥️ 分辨率：2160p", "⏰ 时间：2026-12-02 10:30:00", "原元数据: 保留"} {
					if !strings.Contains(value.body, field) {
						t.Fatal("通知字段缺失", field, value.body)
					}
				}
				if strings.Contains(value.body, "📺 季集：S01E01-03") != (kind == "tvshow") || strings.Contains(value.body, "旧正文") || strings.Contains(value.body, "（0）") || strings.Contains(value.body, "（-1）") {
					t.Fatal("媒体通知排版错误", value.body)
				}
			})
		}
	}
	for _, test := range []struct {
		name  string
		kind  notification.NotificationType
		batch *notification.BatchResult
		want  []string
	}{
		{"混合批次", notification.SystemAlert, &notification.BatchResult{TaskName: "STRM 同步", Succeeded: 2, Failed: 1, Partial: 3, Incomplete: 4, Cancelled: 5, Rejected: 6}, []string{"🏁 任务批次已结束", "任务类型：STRM 同步", "成功：2", "失败：1", "部分完成：3", "扫描不完整：4", "取消：5", "本次未加入：6"}},
		{"其他系统警告", notification.SystemAlert, nil, []string{"原始标题\n原始正文"}},
		{"类型不匹配时沿用原文", notification.SyncFinished, &notification.BatchResult{Succeeded: 99}, []string{"原始标题\n原始正文"}},
		{"旧刮削通知", notification.ScrapeFinished, nil, []string{"原始标题\n原始正文"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := c.send(t.Context(), "123", &notification.Notification{Type: test.kind, Title: "原始标题", Content: "原始正文", BatchResult: test.batch}); err != nil {
				t.Fatal(err)
			}
			value := await(t, received)
			for _, want := range test.want {
				if !strings.Contains(value.body, want) {
					t.Fatal("批次结果或旧通知丢失", want, value.body)
				}
			}
		})
	}
}

func TestNewClientKeepsNilProxyWithoutEnvOverride(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	c, err := newClient("token", "", "https://api.telegram.org")
	if err != nil {
		t.Fatal(err)
	}
	defer c.http.CloseIdleConnections()
	transport, ok := c.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("期望 *http.Transport，实际 %T", c.http.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("未配置出站代理时 transport.Proxy 必须保持为 nil，不得继承环境变量")
	}
}

func TestDecodeResponseRejectsOversizedBody(t *testing.T) {
	oversized := `{"ok":true,"result":"` + strings.Repeat("a", maxTelegramResponseBytes) + `"}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(oversized)),
	}
	if err := decodeResponse(resp, nil); err == nil {
		t.Fatal("超过 8 MiB 的 Telegram 响应体应被拒绝")
	}
}
