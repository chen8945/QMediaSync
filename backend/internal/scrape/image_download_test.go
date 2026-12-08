package scrape

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"qmediasync/internal/models"
)

func TestDownloadScrapeImagesRuntime(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("img-bytes"))
	}))
	defer server.Close()

	dir := t.TempDir()
	existingPath := filepath.Join(dir, "existing.jpg")
	if err := os.WriteFile(existingPath, []byte("keep-existing"), 0o600); err != nil {
		t.Fatal(err)
	}

	base := &ScrapeBase{
		ctx:      t.Context(),
		settings: models.ScrapeSettings{TmdbImageUrl: server.URL + "/base"},
	}
	base.DownloadImages(dir, "test-ua", map[string]string{
		"poster.jpg":   server.URL + "/poster.jpg",
		"existing.jpg": server.URL + "/should-skip.jpg",
		"empty.jpg":    "",
		"baseonly.jpg": server.URL + "/base",
	})

	if hits.Load() != 1 {
		t.Fatalf("期望仅发起 1 次图片下载，实际 %d 次", hits.Load())
	}
	gotPoster, err := os.ReadFile(filepath.Join(dir, "poster.jpg"))
	if err != nil || string(gotPoster) != "img-bytes" {
		t.Fatalf("下载的海报内容不符：got=%q err=%v", gotPoster, err)
	}
	gotExisting, err := os.ReadFile(existingPath)
	if err != nil || string(gotExisting) != "keep-existing" {
		t.Fatalf("已存在图片不应被覆盖：got=%q err=%v", gotExisting, err)
	}

	// 已取消的上下文不应发起新下载。
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	downloadScrapeImages(canceledCtx, "", dir, "test-ua", "", map[string]string{
		"after-cancel.jpg": server.URL + "/after-cancel.jpg",
	})
	if hits.Load() != 1 {
		t.Fatalf("上下文取消后不应继续下载图片，实际请求 %d 次", hits.Load())
	}
}
