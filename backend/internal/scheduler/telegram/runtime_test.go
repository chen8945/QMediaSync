package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"
	"gorm.io/gorm"

	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/taskcontrol"
)

type operations struct {
	calls   atomic.Int32
	entered chan struct{}
	release <-chan struct{}
}

func (o *operations) Submit(context.Context, synccron.SyncTaskType, uint, bool) (taskcontrol.Receipt, error) {
	o.calls.Add(1)
	if o.entered != nil {
		o.entered <- struct{}{}
	}
	if o.release != nil {
		<-o.release
	}
	return taskcontrol.Receipt{Accepted: []uint{1}}, nil
}
func (*operations) List(context.Context, synccron.SyncTaskType, int, int, string) ([]taskcontrol.Path, int64, error) {
	return nil, 0, nil
}

func TestRuntimeReloadKeepsOnePollerAndCommandClaim(t *testing.T) {
	for _, change := range []string{"proxy", "channel", "disabled", "bot"} {
		t.Run(change, func(t *testing.T) {
			oldLogger := helpers.AppLogger
			helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
			t.Cleanup(func() { helpers.AppLogger = oldLogger })
			op := &operations{}
			replyEntered, replyCancelled := make(chan struct{}), make(chan struct{})
			confirmed := make(chan string, 20)
			var replies, active, peak, menus atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseMultipartForm(1 << 20)
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
				token := strings.TrimPrefix(strings.Split(r.URL.Path, "/")[1], "bot")
				switch filepath.Base(r.URL.Path) {
				case "getMe":
					io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test","username":"test_bot"}}`)
				case "getUpdates":
					value := active.Add(1)
					for value > peak.Load() {
						peak.CompareAndSwap(peak.Load(), value)
					}
					defer active.Add(-1)
					offset, _ := strconv.Atoi(r.FormValue("offset"))
					if offset <= 41 {
						io.WriteString(w, `{"ok":true,"result":[{"update_id":41,"message":{"message_id":1,"chat":{"id":123},"text":"/scrape@test_bot #1","entities":[{"type":"bot_command","offset":0,"length":16}]}}]}`)
						return
					}
					confirmed <- token
					<-r.Context().Done()
				case "setMyCommands":
					menus.Add(1)
					if !strings.Contains(r.FormValue("scope"), "all_private_chats") {
						t.Error("菜单作用域改变")
					}
					var commands []models.BotCommand
					if err := json.Unmarshal([]byte(r.FormValue("commands")), &commands); err != nil {
						t.Error(err)
					}
					positions := map[string]int{}
					for i, command := range commands {
						positions[command.Command] = i
					}
					for _, command := range []string{"strm_sync", "strm_inc", "scrape", "get_strm_path", "get_scrape_path", "help", "status"} {
						if _, ok := positions[command]; !ok {
							t.Error("菜单遗漏旧命令", command)
						}
					}
					if positions["strm_sync"] > positions["strm_inc"] {
						t.Error("菜单全量未排在增量前")
					}
					io.WriteString(w, `{"ok":true,"result":true}`)
				case "sendMessage":
					if replies.Add(1) == 1 {
						close(replyEntered)
						<-r.Context().Done()
						close(replyCancelled)
						return
					}
					success(w)
				default:
					io.WriteString(w, `{"ok":true,"result":true}`)
				}
			}))
			t.Cleanup(remote.Close)
			runtime := NewRuntime(op)
			runtime.endpoint = remote.URL
			conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "channels.sqlite")), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, _ := conn.DB()
			defer sqlDB.Close()
			if err := conn.AutoMigrate(&notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.TelegramChannelConfig{}); err != nil {
				t.Fatal(err)
			}
			channel := notification.NotificationChannel{ChannelType: "telegram", IsEnabled: true}
			if err := conn.Create(&channel).Error; err != nil {
				t.Fatal(err)
			}
			config := notification.TelegramChannelConfig{ChannelID: channel.ID, BotToken: "old-token", ChatID: "123"}
			if err := conn.Create(&config).Error; err != nil {
				t.Fatal(err)
			}
			var proxy atomic.Value
			proxy.Store("")
			manager := notificationmanager.NewEnhancedNotificationManager(conn, func() string { return proxy.Load().(string) }, runtime.Factory())
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := manager.StopAllContext(ctx); err != nil {
					t.Error(err)
				}
				if err := runtime.Stop(ctx); err != nil {
					t.Error(err)
				}
			})
			if err := manager.LoadChannels(); err != nil {
				t.Fatal(err)
			}
			manager.StartAll()
			await(t, replyEntered)
			if change == "proxy" {
				proxy.Store(remote.URL)
				if err := manager.LoadChannels(); err != nil {
					t.Fatal(err)
				}
			} else if change == "disabled" {
				for _, enabled := range []bool{false, true} {
					if err := conn.Model(&channel).Update("is_enabled", enabled).Error; err != nil {
						t.Fatal(err)
					}
					if err := manager.ReloadChannel(channel.ID); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				if change == "bot" {
					if err := conn.Model(&config).Update("bot_token", "new-token").Error; err != nil {
						t.Fatal(err)
					}
				} else {
					if err := conn.Model(&channel).Update("channel_name", "renamed").Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := manager.ReloadChannel(channel.ID); err != nil {
					t.Fatal(err)
				}
			}
			await(t, replyCancelled)
			desired := "old-token"
			expected := int32(1)
			if change == "bot" {
				desired = "new-token"
				expected = 2
			}
			for await(t, confirmed) != desired {
			}
			expectedMenus := int32(1)
			if change == "bot" {
				expectedMenus = 2
			}
			if menus.Load() != expectedMenus {
				t.Fatalf("重复设置菜单：%d", menus.Load())
			}
			if op.calls.Load() != expected {
				t.Fatalf("执行次数=%d，期望 %d", op.calls.Load(), expected)
			}
			// 切换 Token 时允许不同 Bot 独立；同 Token 重载必须先退出旧轮询。
			if change != "bot" && peak.Load() > 1 {
				t.Fatalf("同 Token 在途轮询峰值=%d", peak.Load())
			}
		})
	}
}

func TestSharedBotAuthorizationAndRevokeDoNotHoldRegistryLock(t *testing.T) {
	release := make(chan struct{})
	op := &operations{entered: make(chan struct{}, 10), release: release}
	polled := make(chan struct{}, 10)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch filepath.Base(r.URL.Path) {
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"test_bot"}}`)
		case "getUpdates":
			polled <- struct{}{}
			<-r.Context().Done()
		default:
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(remote.Close)
	runtime := NewRuntime(op)
	runtime.endpoint = remote.URL
	makeChannel := func(id uint, chat string) *Channel {
		h, err := runtime.prepare(&notification.TelegramChannelConfig{ChannelID: id, BotToken: "token", ChatID: chat}, "")
		if err != nil {
			t.Fatal(err)
		}
		c := h.(*Channel)
		c.Start(t.Context())
		return c
	}
	a, b, duplicate := makeChannel(1, "123"), makeChannel(2, "456"), makeChannel(3, "123")
	await(t, polled)
	runtime.mu.Lock()
	s := runtime.sessions["token"]
	g := s.current
	runtime.mu.Unlock()
	sender, err := newClient("token", "", remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer sender.http.CloseIdleConnections()
	dispatch := func(id int64, chat int64) {
		data := fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"q","data":"scrape #1","message":{"date":0,"chat":{"id":%d}}}}`, id, chat)
		var update models.Update
		if err := json.Unmarshal([]byte(data), &update); err != nil {
			t.Fatal(err)
		}
		runtime.handle(g.ctx, sender.api, &update, s, g)
	}
	finished := make(chan struct{})
	go func() { dispatch(41, 123); close(finished) }()
	await(t, op.entered)
	a.Stop()
	duplicate.Stop()
	// 已准入的慢业务不占登记锁，其他会话可以撤权或增加引用。
	other := makeChannel(4, "789")
	other.Stop()
	dispatch(42, 123)
	if op.calls.Load() != 1 {
		t.Fatal("撤权后仍准入命令")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.Wait(ctx); err == nil {
		if err := duplicate.Wait(ctx); err == nil {
			t.Fatal("仍有受理工作时假报退出")
		}
	}
	close(release)
	await(t, finished)
	ctx2, cancel2 := context.WithTimeout(t.Context(), time.Second)
	defer cancel2()
	if err := a.Wait(ctx2); err != nil {
		t.Fatal(err)
	}
	if err := duplicate.Wait(ctx2); err != nil {
		t.Fatal(err)
	}
	var inline models.Update
	if err := json.Unmarshal([]byte(`{"update_id":43,"callback_query":{"id":"q","data":"scrape #1","from":{"id":456}}}`), &inline); err != nil {
		t.Fatal(err)
	}
	runtime.handle(g.ctx, sender.api, &inline, s, g)
	if op.calls.Load() != 1 {
		t.Fatal("不能用点击者身份替代会话授权")
	}
	dispatch(44, 456)
	if op.calls.Load() != 2 {
		t.Fatal("其他授权会话被错误撤销")
	}
	b.Stop()
	if err := runtime.Stop(ctx2); err != nil {
		t.Fatal(err)
	}
}

func TestCommandErrorSendsOneContextualReplyWithoutRepeatingTask(t *testing.T) {
	for _, test := range []struct {
		command, want string
		submitted     int
	}{
		{"strm_inc #7", "已加入队列：1 个目录", 1},
		{"get_strm_path #2 #20", "目录查询失败", 0},
	} {
		t.Run(test.command, func(t *testing.T) {
			confirmed := make(chan struct{})
			received := make(chan string, 4)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
					err = r.ParseMultipartForm(1 << 20)
				} else {
					err = r.ParseForm()
				}
				if err != nil {
					t.Error(err)
					return
				}
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
				switch filepath.Base(r.URL.Path) {
				case "getMe":
					io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"test_bot"}}`)
				case "getUpdates":
					offset, _ := strconv.Atoi(r.FormValue("offset"))
					if offset <= 41 {
						fmt.Fprintf(w, `{"ok":true,"result":[{"update_id":41,"callback_query":{"id":"q","data":%q,"message":{"date":0,"chat":{"id":123}}}}]}`, test.command)
					} else {
						close(confirmed)
						<-r.Context().Done()
					}
				case "sendMessage":
					received <- r.FormValue("text")
					success(w)
				default:
					io.WriteString(w, `{"ok":true,"result":true}`)
				}
			}))
			t.Cleanup(remote.Close)
			op := &commandOperations{receipt: &taskcontrol.Receipt{Accepted: []uint{7}}, err: errors.New("secret database error")}
			runtime := NewRuntime(op)
			runtime.endpoint = remote.URL
			handler, err := runtime.prepare(&notification.TelegramChannelConfig{ChannelID: 1, BotToken: "token", ChatID: "123"}, "")
			if err != nil {
				t.Fatal(err)
			}
			channel := handler.(*Channel)
			t.Cleanup(func() {
				channel.Stop()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := runtime.Stop(ctx); err != nil {
					t.Error(err)
				}
			})
			channel.Start(t.Context())
			await(t, confirmed)
			if len(received) != 1 || op.submitted != test.submitted {
				t.Fatal("已解释的错误重复回复或重复提交", len(received), op.submitted)
			}
			if body := <-received; !strings.Contains(body, test.want) || strings.Contains(body, "secret") || strings.Contains(body, "操作失败，请") {
				t.Fatal("丢失具体结果或泄露底层错误", body)
			}
		})
	}
}
