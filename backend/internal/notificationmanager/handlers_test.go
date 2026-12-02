package notificationmanager

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
)

func TestResultSnapshotsPreserveOtherChannelPayloads(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
	type request struct {
		body  map[string]any
		query string
	}
	received := make(chan request, 2)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		received <- request{body: body, query: r.URL.RawQuery}
		io.WriteString(w, `{"status":200,"code":0}`)
	}))
	defer remote.Close()
	for _, test := range []struct {
		name    string
		handler ChannelHandler
	}{
		{"MeoW", NewMeoWChannelHandler(&notification.MeoWChannelConfig{Endpoint: remote.URL, Nickname: "test"})},
		{"Bark", NewBarkChannelHandler(&notification.BarkChannelConfig{ServerURL: remote.URL, DeviceKey: "test"})},
		{"ServerChan", NewServerChanChannelHandler(&notification.ServerChanChannelConfig{Endpoint: remote.URL, SCKEY: "test"})},
		{"Webhook", NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{Endpoint: remote.URL, Method: "POST", Format: "json", Template: `{"title":"{{title}}","content":"{{content}}","image":"{{image}}","timestamp":"{{timestamp}}"}`})},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := &notification.Notification{Type: notification.ScrapeFinished, Title: "原始标题", Content: "原始正文", Image: "https://example.invalid/poster.jpg", Timestamp: time.Unix(123, 0), Metadata: map[string]any{"html": true}}
			if err := test.handler.Send(t.Context(), n); err != nil {
				t.Fatal(err)
			}
			before := <-received
			n.ScrapeResult = &notification.ScrapeResult{Name: "新名称", Year: 2026}
			n.BatchResult = &notification.BatchResult{Succeeded: 9}
			if err := test.handler.Send(t.Context(), n); err != nil {
				t.Fatal(err)
			}
			after := <-received
			if !reflect.DeepEqual(before, after) {
				t.Fatal("原有通知内容、图片、HTML 或 Webhook 变量改变", before, after)
			}
		})
	}
}
