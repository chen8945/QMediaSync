package controllers

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
)

func TestStartMediaLibrarySyncLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousDB, previousLogger := db.Db, helpers.AppLogger
	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "emby-sync-ctrl.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
	t.Cleanup(func() {
		_ = emby.StopManualMediaLibrarySync(context.Background())
		emby.ResumeManualMediaLibrarySync()
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
		db.Db, helpers.AppLogger = previousDB, previousLogger
		_ = sqlDB.Close()
	})
	if err := models.MigrateEmbyDeletionSchema(conn); err != nil {
		t.Fatal(err)
	}
	if err := conn.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}, &models.SyncFile{}, &models.SyncPath{}, &models.Account{}, &models.Media{}, &models.ScrapePath{}, &models.SyncRootEvidence{}); err != nil {
		t.Fatal(err)
	}

	entered, cancelled := make(chan struct{}), make(chan struct{})
	var enteredOnce, cancelledOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
			enteredOnce.Do(func() { close(entered) })
			<-r.Context().Done()
			cancelledOnce.Do(func() { close(cancelled) })
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, SyncEnabled: true, ServerURL: server.URL, APIKey: "test-key"}
	if err := conn.Create(&config).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.POST("/emby/sync/start", StartEmbySync)

	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/emby/sync/start", nil))
	if resp.Code != http.StatusAccepted {
		t.Fatalf("first StartEmbySync status = %d, body = %s", resp.Code, resp.Body.String())
	}

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("manual Emby sync did not start HTTP request")
	}

	dupResp := httptest.NewRecorder()
	router.ServeHTTP(dupResp, httptest.NewRequest(http.MethodPost, "/emby/sync/start", nil))
	var dupBody httpapi.APIResponse[any]
	if err := json.Unmarshal(dupResp.Body.Bytes(), &dupBody); err != nil {
		t.Fatal(err)
	}
	if dupResp.Code != http.StatusConflict || dupBody.ErrorCode != "MEDIA_LIBRARY_SYNC_RUNNING" {
		t.Fatalf("duplicate StartEmbySync = (%d, %s), want (409, MEDIA_LIBRARY_SYNC_RUNNING)", dupResp.Code, dupBody.ErrorCode)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := emby.StopManualMediaLibrarySync(ctx); err != nil {
		t.Fatalf("StopManualMediaLibrarySync() error = %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("StopManualMediaLibrarySync() did not cancel controller-launched sync")
	}

	stoppedResp := httptest.NewRecorder()
	router.ServeHTTP(stoppedResp, httptest.NewRequest(http.MethodPost, "/emby/sync/start", nil))
	var stoppedBody httpapi.APIResponse[any]
	if err := json.Unmarshal(stoppedResp.Body.Bytes(), &stoppedBody); err != nil {
		t.Fatal(err)
	}
	if stoppedResp.Code != http.StatusConflict || stoppedBody.ErrorCode != "MEDIA_LIBRARY_SYNC_UNAVAILABLE" {
		t.Fatalf("stopped StartEmbySync = (%d, %s), want (409, MEDIA_LIBRARY_SYNC_UNAVAILABLE)", stoppedResp.Code, stoppedBody.ErrorCode)
	}
}
