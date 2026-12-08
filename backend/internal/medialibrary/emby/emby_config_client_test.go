package emby

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"qmediasync/internal/models"
)

func TestMediaLibraryConfigClientRejectsInvalidOwner(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	for _, kind := range []models.MediaServerType{"", "other"} {
		config := &models.MediaServerConfig{MediaServerType: kind, ServerURL: server.URL, APIKey: "key"}
		if _, err := NewClient(config).CheckConnection(t.Context()); err == nil {
			t.Fatalf("invalid owner %q silently used Emby", kind)
		}
		if _, err := NewClient(config).GetServerID(t.Context()); err == nil {
			t.Fatalf("invalid owner %q queried a server identity", kind)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid owner reached a remote server")
	}
}
