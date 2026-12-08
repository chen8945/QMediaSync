package telegram

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/notification"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/taskcontrol"
)

type pollingOperations struct {
	operations
	submit func(context.Context, uint) (taskcontrol.Receipt, error)
}

func (o *pollingOperations) Submit(ctx context.Context, _ synccron.SyncTaskType, id uint, _ bool) (taskcontrol.Receipt, error) {
	return o.submit(ctx, id)
}

func pollingRuntime(t *testing.T, remote string, operations Operations) (*Runtime, *Channel) {
	t.Helper()
	runtime := NewRuntime(operations)
	runtime.endpoint = remote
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
		if err := channel.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	channel.Start(t.Context())
	return runtime, channel
}

func TestPollingConfirmsOnlyAfterApplicationHandling(t *testing.T) {
	entered, release, confirmed := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	operations := &pollingOperations{submit: func(ctx context.Context, id uint) (taskcontrol.Receipt, error) {
		close(entered)
		select {
		case <-release:
			return taskcontrol.Receipt{Accepted: []uint{id}}, nil
		case <-ctx.Done():
			return taskcontrol.Receipt{}, ctx.Err()
		}
	}}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "getUpdates":
			offset, _ := strconv.Atoi(r.FormValue("offset"))
			if r.MultipartForm != nil {
				defer r.MultipartForm.RemoveAll()
			}
			if offset <= 41 {
				io.WriteString(w, `{"ok":true,"result":[{"update_id":41,"message":{"chat":{"id":123},"text":"/scrape #1","entities":[{"type":"bot_command","offset":0,"length":7}]}}]}`)
			} else {
				confirmed <- struct{}{}
				<-r.Context().Done()
			}
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true}}`)
		case "sendMessage":
			success(w)
		default:
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(remote.Close)
	pollingRuntime(t, remote.URL, operations)
	await(t, entered)
	// 受理被明确阻塞时，不能提前请求更大的服务端 offset。
	select {
	case <-confirmed:
		t.Fatal("应用仍在处理，更新已被服务端确认")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	await(t, confirmed)
}

func TestPollingReloadKeepsUnclaimedUpdates(t *testing.T) {
	entered, confirmed := make(chan uint, 2), make(chan struct{}, 1)
	var calls atomic.Int32
	operations := &pollingOperations{submit: func(ctx context.Context, id uint) (taskcontrol.Receipt, error) {
		calls.Add(1)
		entered <- id
		if id == 1 {
			<-ctx.Done()
			return taskcontrol.Receipt{}, ctx.Err()
		}
		return taskcontrol.Receipt{Accepted: []uint{id}}, nil
	}}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "getUpdates":
			offset, _ := strconv.Atoi(r.FormValue("offset"))
			if r.MultipartForm != nil {
				defer r.MultipartForm.RemoveAll()
			}
			if offset >= 43 {
				confirmed <- struct{}{}
				<-r.Context().Done()
				return
			}
			updates := `{"update_id":42,"message":{"chat":{"id":123},"text":"/scrape #2","entities":[{"type":"bot_command","offset":0,"length":7}]}}`
			if offset <= 41 {
				updates = `{"update_id":41,"message":{"chat":{"id":123},"text":"/scrape #1","entities":[{"type":"bot_command","offset":0,"length":7}]}},` + updates
			}
			fmt.Fprintf(w, `{"ok":true,"result":[%s]}`, updates)
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true}}`)
		case "sendMessage":
			success(w)
		default:
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(remote.Close)
	runtime, first := pollingRuntime(t, remote.URL, operations)
	if id := await(t, entered); id != 1 {
		t.Fatal(id)
	}
	first.Stop()
	if err := first.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	handler, err := runtime.prepare(&notification.TelegramChannelConfig{ChannelID: 1, BotToken: "token", ChatID: "123"}, "")
	if err != nil {
		t.Fatal(err)
	}
	second := handler.(*Channel)
	t.Cleanup(second.Stop)
	second.Start(t.Context())
	if id := await(t, entered); id != 2 {
		t.Fatalf("重载丢失未领取命令，或重复执行旧命令：%d", id)
	}
	await(t, confirmed)
	if calls.Load() != 2 {
		t.Fatal("重载重复受理命令")
	}
}

func TestPollingSkipsMalformedKnownUpdateAndCancelsRateLimit(t *testing.T) {
	limited := make(chan struct{})
	var calls atomic.Int32
	operations := &pollingOperations{submit: func(_ context.Context, id uint) (taskcontrol.Receipt, error) {
		if id != 2 {
			t.Errorf("解码失败的命令被受理：%d", id)
		}
		calls.Add(1)
		return taskcontrol.Receipt{Accepted: []uint{id}}, nil
	}}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "getUpdates":
			_ = r.FormValue("offset")
			if r.MultipartForm != nil {
				defer r.MultipartForm.RemoveAll()
			}
			if r.FormValue("timeout") != "60" || r.FormValue("limit") != "100" {
				t.Error("长轮询超时或批大小改变")
			}
			if r.FormValue("offset") == "43" {
				io.WriteString(w, `{"ok":false,"error_code":429,"description":"limited","parameters":{"retry_after":3600}}`)
				close(limited)
				return
			}
			io.WriteString(w, `{"ok":true,"result":[{"update_id":41,"message":{"text":123}},{"update_id":42,"message":{"chat":{"id":123},"text":"/scrape #2","entities":[{"type":"bot_command","offset":0,"length":7}]}}]}`)
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true}}`)
		case "sendMessage":
			success(w)
		default:
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(remote.Close)
	runtime, channel := pollingRuntime(t, remote.URL, operations)
	await(t, limited)
	channel.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := runtime.Stop(ctx); err != nil {
		t.Fatal("限流退避没有随停止取消", err)
	}
	if calls.Load() != 1 {
		t.Fatal("损坏更新阻塞正常命令，或导致重复受理")
	}
}
