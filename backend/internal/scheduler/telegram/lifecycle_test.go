package telegram

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
)

func TestRuntimeRepeatedReconfigurationDrainsRequests(t *testing.T) {
	polled := make(chan struct{}, 100)
	var active atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch filepath.Base(r.URL.Path) {
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true}}`)
		case "getUpdates":
			active.Add(1)
			polled <- struct{}{}
			<-r.Context().Done()
			active.Add(-1)
		default:
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(remote.Close)
	runtime := NewRuntime(nil)
	runtime.endpoint = remote.URL
	factory := runtime.Factory()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	for i := range 100 {
		config := &notification.TelegramChannelConfig{ChannelID: uint(i + 1), BotToken: "token", ChatID: "123"}
		handler, err := factory.Telegram(config, "")
		if err != nil {
			t.Fatal(err)
		}
		background := handler.(notificationmanager.BackgroundHandler)
		background.Start(ctx)
		await(t, polled)
		background.Stop()
		if err := background.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		factory.Remove(config.ChannelID)
	}
	if err := runtime.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	// 轮询已退出；服务端收到取消后也应排空，不要求固定 goroutine 数。
	deadline := time.After(time.Second)
	for active.Load() != 0 {
		select {
		case <-deadline:
			t.Fatal("重载后仍有在途请求")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestSlowBotInitializationDoesNotBlockAnotherBot(t *testing.T) {
	initializing, polled := make(chan struct{}), make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if strings.HasPrefix(r.URL.Path, "/botslow/") {
			close(initializing)
			<-r.Context().Done()
			return
		}
		switch filepath.Base(r.URL.Path) {
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":2,"is_bot":true}}`)
		case "getUpdates":
			close(polled)
			<-r.Context().Done()
		default:
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(remote.Close)
	runtime := NewRuntime(nil)
	runtime.endpoint = remote.URL
	factory := runtime.Factory()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := runtime.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	var backgrounds []notificationmanager.BackgroundHandler
	for i, token := range []string{"slow", "fast"} {
		handler, err := factory.Telegram(&notification.TelegramChannelConfig{ChannelID: uint(i + 1), BotToken: token, ChatID: "123"}, "")
		if err != nil {
			t.Fatal(err)
		}
		bg := handler.(notificationmanager.BackgroundHandler)
		backgrounds = append(backgrounds, bg)
		bg.Start(t.Context())
		if i == 0 {
			await(t, initializing)
		}
	}
	await(t, polled)
	for _, bg := range backgrounds {
		bg.Stop()
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := runtime.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	for _, bg := range backgrounds {
		if err := bg.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
