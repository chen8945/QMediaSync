package emby

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncstrm "qmediasync/internal/strm/sync"
)

func setupStrmRefreshTestDB(t *testing.T) (*models.Account, *models.SyncPath) {
	t.Helper()
	oldDB, oldSettings := db.Db, configsettings.SettingsGlobal
	oldLogger, oldV115 := helpers.AppLogger, helpers.V115Log
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if sqlDB, err := testDB.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	db.Db = testDB
	t.Cleanup(func() {
		db.Db, configsettings.SettingsGlobal = oldDB, oldSettings
		helpers.AppLogger, helpers.V115Log = oldLogger, oldV115
	})
	if err := db.Db.AutoMigrate(
		&models.Account{},
		&models.SyncPath{},
		&models.Sync{},
		&models.SyncFile{},
		&models.DbDownloadTask{},
		&models.DbUploadTask{},
		&models.StrmGenerationTask{},
		&models.Settings{},
		&models.MediaServerConfig{},
		&models.EmbyLibrary{},
		&models.EmbyLibrarySyncPath{},
		&models.EmbyLibraryRefreshTask{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	configsettings.SettingsGlobal = &models.Settings{
		SettingThreads: models.SettingThreads{FileDetailThreads: 2},
		SettingStrm: models.SettingStrm{
			VideoExtArr: []string{".mkv", ".mp4"},
			MetaExtArr:  []string{".nfo"},
			AddPath:     3,
		},
	}
	configsettings.SettingsGlobal.SettingStrm = *configsettings.SettingsGlobal.SettingStrm.EncodeArr()
	if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
		t.Fatalf("创建测试设置失败: %v", err)
	}
	account := &models.Account{
		SourceType: models.SourceType115,
		Name:       "115",
		UserId:     "user-1",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	syncPath := &models.SyncPath{
		AccountId:    account.ID,
		SourceType:   models.SourceType115,
		LocalPath:    t.TempDir(),
		RemotePath:   "/remote",
		BaseCid:      "root",
		CustomConfig: true,
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl: "http://qms.local",
			VideoExtArr: []string{".mkv", ".mp4"},
			MetaExtArr:  []string{".nfo"},
			AddPath:     3,
		},
	}
	syncPath.SyncPathStrm = *syncPath.SyncPathStrm.EncodeArr()
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	return account, syncPath
}

func newTestStrmRefreshService(t *testing.T, syncPath *models.SyncPath, account *models.Account) *syncstrm.StrmGenerationService {
	t.Helper()
	service := syncstrm.NewStrmGenerationService()
	service.SetBuildSyncer(func(_ *models.SyncPath, _ *models.Account, _ *syncstrm.SyncStrmConfig) (*syncstrm.SyncStrm, error) {
		return &syncstrm.SyncStrm{
			Account:      account,
			SyncPathId:   syncPath.ID,
			SourcePath:   syncPath.RemotePath,
			SourcePathId: syncPath.BaseCid,
			TargetPath:   syncPath.LocalPath,
			Config: syncstrm.SyncStrmConfig{
				StrmBaseUrl:     syncPath.StrmBaseUrl,
				StrmUrlNeedPath: syncPath.AddPath,
				VideoExt:        syncPath.VideoExtArr,
				MetaExt:         syncPath.MetaExtArr,
			},
			SyncDriver: syncstrm.NewStaticStrmDriver(""),
		}, nil
	})
	service.SetAcquireRefreshSubmission(func(context.Context) (func(), error) {
		return func() {}, nil
	})
	return service
}

func strmRefreshFinalizationFixture(t *testing.T, account *models.Account, sp *models.SyncPath) (*models.StrmGenerationTask, *syncstrm.StrmGenerationService, string) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(source, []byte("keep upload source"), 0o600); err != nil {
		t.Fatal(err)
	}
	upload := &models.DbUploadTask{Source: models.UploadSourceDirectoryMonitor, LocalFullPath: source}
	if err := db.Db.Create(upload).Error; err != nil {
		t.Fatal(err)
	}
	task, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source: models.StrmGenerationSourceUploadCompleted, TaskType: models.StrmGenerationTaskTypeFile,
		SyncPathId: sp.ID, AccountId: account.ID, UploadTaskId: upload.ID,
		FileId: "finalize-file", PickCode: "finalize-pick", ParentId: "root",
		Path: "/remote", FileName: "movie.mkv", FileSize: 1024, Mtime: 1, Sha1: "sha",
		RequestHash: "standalone-finalization",
	})
	if err != nil {
		t.Fatal(err)
	}
	service := newTestStrmRefreshService(t, sp, account)
	prevBuild := service.SetBuildSyncer(nil)
	service.SetBuildSyncer(func(path *models.SyncPath, a *models.Account, config *syncstrm.SyncStrmConfig) (*syncstrm.SyncStrm, error) {
		syncer, err := prevBuild(path, a, config)
		if err == nil {
			syncer.Sync = &models.Sync{}
			syncer.Logger = helpers.AppLogger
			syncer.SyncDriver = syncstrm.NewStaticStrmDriver("http://qms.local/finalize-file")
		}
		return syncer, err
	})
	service.SetRefreshHandlers(func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }, nil)
	t.Cleanup(syncstrm.SetCleanupSourceAfterStrmSuccessHook(func(uint) error { return os.Remove(source) }))
	return task, service, source
}

func TestStrmRefreshRetryDoesNotPostponeHealthyEndpoint(t *testing.T) {
	for _, stage := range []string{"generate", "finalizing", "parent"} {
		for _, healthy := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
			for _, targetType := range []models.EmbyRefreshTargetType{models.EmbyRefreshTargetTypeLibrary, models.EmbyRefreshTargetTypeItem} {
				t.Run(stage+"/"+string(healthy)+"/"+string(targetType), func(t *testing.T) {
					account, sp := setupStrmRefreshTestDB(t)
					testStrmRefreshRetryHealthyEndpoint(t, account, sp, stage, healthy, targetType)
				})
			}
		}
	}
}

func testStrmRefreshRetryHealthyEndpoint(t *testing.T, account *models.Account, sp *models.SyncPath, stage string, healthy models.MediaServerType, targetType models.EmbyRefreshTargetType) {
	t.Helper()
	if err := db.Db.AutoMigrate(&models.DbDownloadTask{}, &models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}, &models.EmbyLibraryRefreshTask{}, &models.EmbyIndexState{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
		t.Fatal(err)
	}
	var offline atomic.Bool
	offline.Store(true)
	var refreshes atomic.Int32
	var targets []models.EmbyRefreshTarget
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if kind != healthy && offline.Load() {
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
				fmt.Fprintf(w, `{"Id":%q,"ProductName":%q}`, "server-"+string(kind), kind.DisplayName()+" Server")
				return
			}
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Refresh") {
				if kind == healthy {
					refreshes.Add(1)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(server.Close)
		config := &models.MediaServerConfig{MediaServerType: kind, Enabled: true, ServerURL: server.URL, APIKey: "fixture", RefreshLibraryEnabled: true}
		if err := db.Db.Create(config).Error; err != nil {
			t.Fatal(err)
		}
		const libraryID = "11111111111111111111111111111111"
		if err := db.Db.Create(&models.EmbyLibrarySyncPath{MediaServerType: kind, SyncPathId: sp.ID, LibraryId: libraryID}).Error; err != nil {
			t.Fatal(err)
		}
		target := models.EmbyRefreshTarget{MediaServerType: kind, ServerID: "server-" + string(kind), TargetType: targetType, FallbackLibraryId: libraryID}
		if targetType == models.EmbyRefreshTargetTypeItem {
			target.ItemID = "101"
			if kind == models.MediaServerJellyfin {
				target.ItemID = "22222222222222222222222222222222"
			}
			if err := db.Db.Create(&models.EmbyMediaItem{MediaServerType: kind, ServerId: target.ServerID, ItemId: target.ItemID, LibraryId: libraryID, Type: "Movie"}).Error; err != nil {
				t.Fatal(err)
			}
		}
		targets = append(targets, target)
	}
	task, service, _ := strmRefreshFinalizationFixture(t, account, sp)
	service.SetRefreshHandlers(
		func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return targets, nil },
		func(id uint, pending []models.EmbyRefreshTarget) error {
			if len(pending) > 0 && pending[0].MediaServerType != healthy && offline.Load() {
				return errors.New("refresh queue temporarily unavailable")
			}
			return RequestMediaLibraryRefreshTargets(id, pending)
		},
	)
	if stage != "generate" {
		task.Status = models.StrmGenerationStatusFinalizing
		task.SetRefreshTargets(targets)
		if stage == "parent" {
			parent := &models.StrmGenerationTask{SyncPathId: sp.ID, AccountId: account.ID, Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeBatchFiles, RefreshEmby: true, Status: models.StrmGenerationStatusCompleted, TotalItems: 1, AcceptedItems: 1, ChangedItems: 1}
			parent.SetRefreshTargets(targets)
			if err := db.Db.Create(parent).Error; err != nil {
				t.Fatal(err)
			}
			task.ParentTaskId = parent.ID
		}
		if err := db.Db.Save(task).Error; err != nil {
			t.Fatal(err)
		}
		if err := service.CompleteFinalizingTask(t.Context(), task); err == nil {
			t.Fatal("offline endpoint unexpectedly submitted")
		}
	} else if _, err := syncstrm.ProcessPendingStrmGenerationTasks(t.Context(), service, 1); err == nil {
		t.Fatal("offline endpoint unexpectedly generated without refresh failure")
	}
	var queued models.EmbyLibraryRefreshTask
	if err := db.Db.Where("media_server_type = ?", healthy).First(&queued).Error; err != nil {
		t.Fatal(err)
	}
	// 把首次防抖时间移到已到期，避免靠真实等待验证重试是否推迟执行。
	due := time.Now().UTC().UnixMilli() - 1
	if err := db.Db.Model(&queued).Update("refresh_after_at", due).Error; err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := db.Db.First(task, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := service.CompleteFinalizingTask(t.Context(), task); err == nil {
			t.Fatal("offline endpoint unexpectedly recovered")
		}
		if err := db.Db.First(&queued, queued.ID).Error; err != nil {
			t.Fatal(err)
		}
		if queued.RefreshAfterAt != due {
			t.Fatalf("healthy endpoint postponed: got=%d want=%d", queued.RefreshAfterAt, due)
		}
	}
	if stage == "parent" {
		sibling := *task
		sibling.BaseModel = models.BaseModel{}
		sibling.UploadTaskId, sibling.RequestHash = 0, ""
		if err := db.Db.Create(&sibling).Error; err != nil {
			t.Fatal(err)
		}
		if err := service.CompleteFinalizingTask(t.Context(), &sibling); err == nil {
			t.Fatal("sibling unexpectedly completed while peer offline")
		}
		if err := db.Db.First(&queued, queued.ID).Error; err != nil || queued.RefreshAfterAt != due {
			t.Fatalf("sibling resubmitted healthy target: %+v err=%v", queued, err)
		}
	}
	CheckPendingRefreshTasks()
	if refreshes.Load() != 1 {
		db.Db.First(&queued, queued.ID)
		t.Fatalf("healthy endpoint did not refresh while peer offline: calls=%d task=%+v", refreshes.Load(), queued)
	}
	offline.Store(false)
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.CompleteFinalizingTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(&queued, queued.ID).Error; err != nil || queued.Status != models.EmbyLibraryRefreshStatusCompleted {
		t.Fatalf("peer recovery resubmitted healthy endpoint: %+v err=%v", queued, err)
	}
	var recovered []models.EmbyLibraryRefreshTask
	if err := db.Db.Where("media_server_type <> ?", healthy).Find(&recovered).Error; err != nil || len(recovered) != 1 || recovered[0].Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("recovered peer did not receive its pending refresh: %+v err=%v", recovered, err)
	}
	for _, target := range targets {
		if target.MediaServerType == healthy {
			if err := RequestMediaLibraryRefreshTargets(sp.ID, []models.EmbyRefreshTarget{target}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Db.First(&queued, queued.ID).Error; err != nil || queued.RefreshAfterAt <= due || queued.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("new change did not restart debounce: %+v err=%v", queued, err)
	}
}

func testLegacyStrmParentRefreshFinalizesForEmby(t *testing.T, account *models.Account, sp *models.SyncPath) {
	t.Helper()
	parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeBatchFiles, SyncPathId: sp.ID, AccountId: account.ID, RefreshEmby: true, TotalItems: 1, AcceptedItems: 1, ChangedItems: 1, Status: models.StrmGenerationStatusCompleted, RefreshTargetsStr: `[{"TargetType":"library","SyncPathID":1}]`})
	if err != nil {
		t.Fatal(err)
	}
	child, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeFile, ParentTaskId: parent.ID, SyncPathId: sp.ID, AccountId: account.ID, Status: models.StrmGenerationStatusFinalizing, FileId: "legacy-file", FileName: "legacy.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	service := newTestStrmRefreshService(t, sp, account)
	if n, err := syncstrm.ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || err != nil {
		t.Fatalf("legacy finalization with refresh disabled: n=%d err=%v", n, err)
	}
	if err := db.Db.First(child, child.ID).Error; err != nil {
		t.Fatal(err)
	}
	if child.Status != models.StrmGenerationStatusCompleted {
		t.Fatalf("legacy child: %+v", child)
	}
}

func TestLegacyStrmParentRefreshEnabledKeepsEmbyOwnership(t *testing.T) {
	account, sp := setupStrmRefreshTestDB(t)
	if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyIndexState{}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/System/Info/Public" {
			t.Errorf("unexpected Emby request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"Id":"original-server","ProductName":"Emby Server"}`)
	}))
	defer server.Close()
	var jellyfinRequests atomic.Int32
	jellyfin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jellyfinRequests.Add(1)
		http.Error(w, "legacy Emby target must not reach Jellyfin", http.StatusServiceUnavailable)
	}))
	defer jellyfin.Close()
	for _, row := range []any{
		&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: server.URL, APIKey: "test-key", RefreshLibraryEnabled: true},
		&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, ServerURL: jellyfin.URL, APIKey: "test-key", RefreshLibraryEnabled: true},
		&models.EmbyLibrarySyncPath{MediaServerType: models.MediaServerEmby, SyncPathId: sp.ID, LibraryId: "library-1"},
	} {
		if err := db.Db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	testLegacyStrmParentRefreshFinalizesForEmby(t, account, sp)
	var queued []models.EmbyLibraryRefreshTask
	if err := db.Db.Find(&queued).Error; err != nil {
		t.Fatal(err)
	}
	if len(queued) != 1 || queued[0].MediaServerType != models.MediaServerEmby || queued[0].ServerID != "original-server" || jellyfinRequests.Load() != 0 {
		t.Fatalf("legacy target lost ownership: queued=%+v Jellyfin requests=%d", queued, jellyfinRequests.Load())
	}
}

func TestStrmRefreshStrictTypeRejectsInvalidTargets(t *testing.T) {
	for _, kind := range []models.MediaServerType{"", "invalid"} {
		if err := RequestMediaLibraryRefreshTargets(1, []models.EmbyRefreshTarget{{MediaServerType: kind}}); err == nil {
			t.Fatalf("strict entry accepted type %q", kind)
		}
	}
}

func TestStrmRefreshIdentityFailureRemainsRecoverable(t *testing.T) {
	for _, stage := range []string{"resolve", "submit", "batch-submit"} {
		t.Run(stage, func(t *testing.T) {
			account, sp := setupStrmRefreshTestDB(t)
			testStrmRefreshFailureForSource(t, account, sp, stage, models.StrmGenerationSourceWebhook, models.MediaServerEmby)
		})
	}
}

func TestStrmRefreshConfigReadFailureRetainsTargets(t *testing.T) {
	for _, stage := range []string{"finalizing", "parent"} {
		for _, failed := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
			t.Run(stage+"/"+string(failed), func(t *testing.T) {
				account, sp := setupStrmRefreshTestDB(t)
				testStrmRefreshConfigReadFailureRetainsTargets(t, account, sp, stage, failed)
			})
		}
	}
}

func testStrmRefreshConfigReadFailureRetainsTargets(t *testing.T, account *models.Account, sp *models.SyncPath, stage string, failed models.MediaServerType) {
	t.Helper()
	if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyIndexState{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
		t.Fatal(err)
	}
	var targets []models.EmbyRefreshTarget
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		config := &models.MediaServerConfig{MediaServerType: kind, Enabled: true, ServerURL: "http://unused.invalid", APIKey: "fixture", RefreshLibraryEnabled: true}
		if err := db.Db.Create(config).Error; err != nil {
			t.Fatal(err)
		}
		targets = append(targets, models.EmbyRefreshTarget{MediaServerType: kind, ServerID: "original-" + string(kind), TargetType: models.EmbyRefreshTargetTypeLibrary, FallbackLibraryId: "11111111111111111111111111111111"})
	}
	task, service, source := strmRefreshFinalizationFixture(t, account, sp)
	task.Status = models.StrmGenerationStatusFinalizing
	pending := task
	if stage == "parent" {
		pending = &models.StrmGenerationTask{SyncPathId: sp.ID, AccountId: account.ID, Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeBatchFiles, RefreshEmby: true, Status: models.StrmGenerationStatusCompleted, TotalItems: 1, AcceptedItems: 1, ChangedItems: 1}
		if err := db.Db.Create(pending).Error; err != nil {
			t.Fatal(err)
		}
		task.ParentTaskId = pending.ID
	}
	pending.SetRefreshTargets(targets)
	if err := db.Db.Save(pending).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Save(task).Error; err != nil {
		t.Fatal(err)
	}
	service.SetBuildSyncer(func(*models.SyncPath, *models.Account, *syncstrm.SyncStrmConfig) (*syncstrm.SyncStrm, error) {
		t.Fatal("refresh recovery regenerated the STRM")
		return nil, nil
	})
	queryErr := errors.New("temporary configuration read failure")
	var submittingFailed, injected atomic.Bool
	conn := db.Db
	const callback = "test:refresh_submission_config_read"
	if err := conn.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if submittingFailed.Load() && tx.Statement.Table == "media_server_configs" && injected.CompareAndSwap(false, true) {
			tx.AddError(queryErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Callback().Query().Remove(callback) })
	service.SetRefreshHandlers(nil, func(id uint, selected []models.EmbyRefreshTarget) error {
		submittingFailed.Store(selected[0].MediaServerType == failed)
		defer submittingFailed.Store(false)
		return RequestMediaLibraryRefreshTargets(id, selected)
	})
	n, err := syncstrm.ProcessPendingStrmGenerationTasks(t.Context(), service, 1)
	if err := conn.First(pending, pending.ID).Error; err != nil {
		t.Fatal(err)
	}
	remaining := pending.GetRefreshTargets()
	if n != 1 || !injected.Load() || !errors.Is(err, queryErr) {
		t.Fatalf("configuration failure was not propagated: n=%d injected=%v err=%v submitted=%v remaining=%+v", n, injected.Load(), err, pending.RefreshSubmitted, remaining)
	}
	if pending.RefreshSubmitted || len(remaining) != 1 || remaining[0].MediaServerType != failed || remaining[0].ServerID != "original-"+string(failed) {
		t.Fatalf("configuration failure lost the original target: %+v", pending)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("source cleaned before refresh submission: %v", err)
	}
	var queued []models.EmbyLibraryRefreshTask
	if err := conn.Find(&queued).Error; err != nil || len(queued) != 1 || queued[0].MediaServerType == failed {
		t.Fatalf("failed endpoint blocked healthy submission: tasks=%+v err=%v", queued, err)
	}
	due := time.Now().UTC().UnixMilli() - 1
	if err := conn.Model(&queued[0]).Update("refresh_after_at", due).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(task).Update("last_retried_at", time.Now().UTC().UnixMilli()-5_000).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := syncstrm.ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || err != nil {
		t.Fatalf("configuration recovery did not finish: n=%d err=%v", n, err)
	}
	if err := conn.First(pending, pending.ID).Error; err != nil || !pending.RefreshSubmitted || len(pending.GetRefreshTargets()) != 0 {
		t.Fatalf("recovered targets did not finalize: %+v err=%v", pending, err)
	}
	var recovered models.EmbyLibraryRefreshTask
	if err := conn.Where("media_server_type = ?", failed).First(&recovered).Error; err != nil || recovered.ServerID != "original-"+string(failed) || recovered.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("recovery lost original instance: %+v err=%v", recovered, err)
	}
	if err := conn.First(&queued[0], queued[0].ID).Error; err != nil || queued[0].RefreshAfterAt != due {
		t.Fatalf("recovery postponed the healthy endpoint: %+v err=%v", queued[0], err)
	}
}

func TestOrdinaryStrmRefreshFailureRemainsRecoverable(t *testing.T) {
	for _, source := range []models.StrmGenerationSource{models.StrmGenerationSourceUploadCompleted, models.StrmGenerationSourceRemoteExists} {
		for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
			for _, stage := range []string{"resolve", "submit", "local-offline"} {
				t.Run(string(source)+"/"+string(kind)+"/"+stage, func(t *testing.T) {
					account, sp := setupStrmRefreshTestDB(t)
					testStrmRefreshFailureForSource(t, account, sp, stage, source, kind)
				})
			}
		}
	}
}

func TestOrdinaryStrmNoopOrDisabledRefreshWorksOffline(t *testing.T) {
	for _, state := range []string{"unchanged", "non-owner", "refresh-disabled"} {
		t.Run(state, func(t *testing.T) {
			account, sp := setupStrmRefreshTestDB(t)
			if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyIndexState{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Error(w, "offline", http.StatusServiceUnavailable)
			}))
			t.Cleanup(server.Close)
			config := &models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: server.URL, APIKey: "key", RefreshLibraryEnabled: true}
			if state == "refresh-disabled" {
				config.RefreshLibraryEnabled = false
			}
			if err := db.Db.Create(config).Error; err != nil {
				t.Fatal(err)
			}
			service := newTestStrmRefreshService(t, sp, account)
			writes := 0
			service.SetStrmHandlers(
				func(*syncstrm.SyncStrm, *syncstrm.SyncFileCache) int {
					if state == "unchanged" {
						return 1
					}
					return 0
				},
				func(*syncstrm.SyncStrm, *syncstrm.SyncFileCache) error { writes++; return nil },
			)
			if state == "non-owner" {
				service.SetResolveStrmOwner(func(context.Context, *syncstrm.SyncStrm, *syncstrm.SyncFileCache) (bool, error) {
					return false, nil
				})
			}
			result, err := service.Generate(t.Context(), syncstrm.StrmGenerationInput{Task: &models.StrmGenerationTask{Source: models.StrmGenerationSourceUploadCompleted, TaskType: models.StrmGenerationTaskTypeFile, SyncPathId: sp.ID, AccountId: account.ID, FileId: "file", PickCode: "pick", ParentId: "root", Path: "/remote", FileName: "movie.mkv", FileSize: 1024, Sha1: "sha", Mtime: 1}})
			wantWrites := 0
			if state == "refresh-disabled" {
				wantWrites = 1
			}
			if err != nil || result == nil || writes != wantWrites {
				t.Fatalf("offline noop/disabled generation blocked: result=%+v err=%v writes=%d", result, err, writes)
			}
			if state == "refresh-disabled" && requests.Load() != 0 {
				t.Fatalf("disabled refresh queried server %d times", requests.Load())
			}
		})
	}
}

func testStrmRefreshFailureForSource(t *testing.T, account *models.Account, sp *models.SyncPath, stage string, source models.StrmGenerationSource, kind models.MediaServerType) {
	t.Helper()
	if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}, &models.EmbyLibraryRefreshTask{}, &models.EmbyIndexState{}, &models.EmbyItemEvidence{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
		t.Fatal(err)
	}
	var offline atomic.Bool
	offline.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" && offline.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/System/Info/Public":
			fmt.Fprintf(w, `{"Id":"original-server","ProductName":%q}`, kind.DisplayName()+" Server")
		case "/emby/Items":
			fmt.Fprint(w, `{"Items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	configRow := &models.MediaServerConfig{MediaServerType: kind, Enabled: true, SyncEnabled: true, ServerURL: server.URL, APIKey: "test-key", RefreshLibraryEnabled: true}
	if err := db.Db.Create(configRow).Error; err != nil {
		t.Fatal(err)
	}
	if stage == "local-offline" {
		config, err := models.ReadMediaLibraryConfigSnapshot(kind)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := BeginEmbyIndexRead("original-server", config); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Db.Create(&models.EmbyLibrarySyncPath{MediaServerType: kind, SyncPathId: sp.ID, LibraryId: "library-1"}).Error; err != nil {
		t.Fatal(err)
	}
	task, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{Source: source, TaskType: models.StrmGenerationTaskTypeFile, SyncPathId: sp.ID, AccountId: account.ID, RefreshEmby: true, FileId: "recover-file", PickCode: "recover-pick", ParentId: "root", Path: "/remote", FileName: "recover.mkv", Mtime: 1, FileSize: 1024, Sha1: "sha", RequestHash: "refresh-recovery"})
	if err != nil {
		t.Fatal(err)
	}
	if stage == "batch-submit" {
		parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeBatchFiles, SyncPathId: sp.ID, AccountId: account.ID, RefreshEmby: true, TotalItems: 1, Status: models.StrmGenerationStatusWaitingChildren})
		if err != nil {
			t.Fatal(err)
		}
		task.ParentTaskId = parent.ID
		if err := db.Db.Model(task).Update("parent_task_id", parent.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	service := newTestStrmRefreshService(t, sp, account)
	prevBuild := service.SetBuildSyncer(nil)
	service.SetBuildSyncer(func(p *models.SyncPath, a *models.Account, c *syncstrm.SyncStrmConfig) (*syncstrm.SyncStrm, error) {
		s, err := prevBuild(p, a, c)
		s.Sync = &models.Sync{}
		s.Logger = helpers.AppLogger
		s.SyncDriver = syncstrm.NewStaticStrmDriver("http://qms.local/115/url/video.mkv?pickcode=recover-pick&userid=user-1")
		return s, err
	})
	writes := 0
	_, originalWrite := service.SetStrmHandlers(nil, nil)
	service.SetStrmHandlers(nil, func(s *syncstrm.SyncStrm, f *syncstrm.SyncFileCache) error { writes++; return originalWrite(s, f) })
	if stage == "submit" || stage == "batch-submit" {
		resolve, submit := service.SetRefreshHandlers(nil, nil)
		offline.Store(false)
		service.SetRefreshHandlers(
			func(f *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
				targets, err := resolve(f)
				offline.Store(true)
				return targets, err
			},
			func(id uint, targets []models.EmbyRefreshTarget) error {
				if offline.Load() {
					return errors.New("refresh queue temporarily unavailable")
				}
				return submit(id, targets)
			},
		)
	}
	_, _ = syncstrm.ProcessPendingStrmGenerationTasks(t.Context(), service, 1)
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stage != "resolve" && stage != "local-offline" {
		if task.Status != models.StrmGenerationStatusFinalizing {
			t.Fatalf("submission failure lost retry: %+v", task)
		}
		if stage == "submit" && (len(task.GetRefreshTargets()) != 1 || task.GetRefreshTargets()[0].ServerID != "original-server") {
			t.Fatalf("identity lost: %+v", task)
		}
	}
	if stage == "local-offline" {
		if task.Status != models.StrmGenerationStatusCompleted {
			t.Fatalf("known offline identity did not persist refresh: %+v", task)
		}
	} else {
		offline.Store(false)
		if task.Status == models.StrmGenerationStatusFinalizing {
			if err := db.Db.Model(task).Update("last_retried_at", time.Now().UTC().UnixMilli()-5_000).Error; err != nil {
				t.Fatal(err)
			}
		} else {
			duplicate := *task
			duplicate.BaseModel = models.BaseModel{}
			duplicate.Status = models.StrmGenerationStatusPending
			task, err = models.EnqueueStrmGenerationTask(&duplicate)
			if err != nil {
				t.Fatal(err)
			}
		}
		service.SetRefreshHandlers(ResolveMediaLibraryRefreshTargets, nil)
		if n, err := syncstrm.ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || err != nil {
			t.Fatalf("recovery n=%d err=%v", n, err)
		}
	}
	var count int64
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("media_server_type = ? AND server_id = ?", kind, "original-server").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 || writes != 1 {
		t.Fatalf("lost refresh or regenerated file: refreshes=%d writes=%d", count, writes)
	}
	if task.ParentTaskId > 0 {
		parent, err := models.GetStrmGenerationTaskByID(task.ParentTaskId)
		if err != nil || parent.AcceptedItems != 1 || parent.ChangedItems != 1 || !parent.RefreshSubmitted {
			t.Fatalf("parent progress duplicated: %+v %v", parent, err)
		}
	}
	var ledger models.SyncFile
	if err := db.Db.Where("file_id = ?", task.FileId).First(&ledger).Error; err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(ledger.LocalFilePath); err != nil || string(data) != "http://qms.local/115/url/video.mkv?pickcode=recover-pick&userid=user-1" {
		t.Fatalf("STRM=%q %v", data, err)
	}
}
