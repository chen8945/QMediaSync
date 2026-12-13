package emby

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

type webhookBatchSQLRecorder struct {
	logger.Interface
	mu   sync.Mutex
	sqls []string
}

func (r *webhookBatchSQLRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	r.mu.Lock()
	r.sqls = append(r.sqls, sql)
	r.mu.Unlock()
}

func (r *webhookBatchSQLRecorder) reset() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sqls
	r.sqls = nil
	return out
}

func TestClaimEmbyWebhooksBatchAndPriorityIsolation(t *testing.T) {
	f := setupWebhookWorkerTest(t, true)
	now := time.Now().UTC().UnixMilli()

	// 按交错顺序入队：2 条未观察 new → 2 条 deleted → 2 条未观察 new → 1 条已观察 modified retry。
	var newIDs []uint
	var delIDs []uint
	for range 2 {
		rec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new"))
		if err != nil {
			t.Fatal(err)
		}
		newIDs = append(newIDs, rec.ID)
	}
	for range 2 {
		rec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.deleted"))
		if err != nil {
			t.Fatal(err)
		}
		delIDs = append(delIDs, rec.ID)
	}
	for range 2 {
		rec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new"))
		if err != nil {
			t.Fatal(err)
		}
		newIDs = append(newIDs, rec.ID)
	}
	retrySync, err := SaveEmbyWebhook(t.Context(), f.envelope("library.modified"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", retrySync.ID).
		Updates(map[string]any{"status": models.EmbyWebhookRetry, "observed_at": now - 10_000, "observation_json": "[]"}).Error; err != nil {
		t.Fatal(err)
	}

	// 第一批仅领取优先级 0 的全部 4 条未观察 new，绝不与 deleted 或优先级 1 混批。
	firstBatch, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, now+10_000, webhookSyncClaimBatchLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(firstBatch) != 4 {
		t.Fatalf("firstBatch len=%d want 4", len(firstBatch))
	}
	batchToken := firstBatch[0].ClaimToken
	var gotNewIDs []uint
	for _, rec := range firstBatch {
		if rec.ClaimToken == "" || rec.ClaimToken != batchToken || rec.Status != models.EmbyWebhookRunning {
			t.Fatalf("unexpected claimed record: %+v", rec)
		}
		gotNewIDs = append(gotNewIDs, rec.ID)
	}
	if !slices.Equal(gotNewIDs, newIDs) {
		t.Fatalf("claimed priority-0 ids=%v want %v", gotNewIDs, newIDs)
	}
	// 批量释放第一批。
	specs := make([]embyWebhookFinishSpec, 0, len(firstBatch))
	for _, rec := range firstBatch {
		specs = append(specs, embyWebhookFinishSpec{record: rec, status: models.EmbyWebhookDone})
	}
	if err := FinishEmbyWebhooks(t.Context(), models.MediaServerEmby, batchToken, specs); err != nil {
		t.Fatal(err)
	}

	// 第二批仅领取 2 条连续的 deleted（在尾部优先级 1 的 modified 之前截断，不混批）。
	secondBatch, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, now+10_000, webhookSyncClaimBatchLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(secondBatch) != 2 || secondBatch[0].ID != delIDs[0] || secondBatch[1].ID != delIDs[1] {
		t.Fatalf("secondBatch=%+v want deleted ids %v", secondBatch, delIDs)
	}
	if secondBatch[0].ClaimToken == batchToken {
		t.Fatal("subsequent batch reused previous claim token")
	}
	delSpecs := make([]embyWebhookFinishSpec, 0, len(secondBatch))
	for _, rec := range secondBatch {
		delSpecs = append(delSpecs, embyWebhookFinishSpec{record: rec, status: models.EmbyWebhookDone})
	}
	if err := FinishEmbyWebhooks(t.Context(), models.MediaServerEmby, secondBatch[0].ClaimToken, delSpecs); err != nil {
		t.Fatal(err)
	}

	// 第三批领取剩余的 1 条优先级 1 modified retry。
	thirdBatch, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, now+10_000, webhookSyncClaimBatchLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(thirdBatch) != 1 || thirdBatch[0].ID != retrySync.ID {
		t.Fatalf("thirdBatch=%+v want retry id %d", thirdBatch, retrySync.ID)
	}
}

func TestWebhookBatchSyncCoalescesDuplicateItemIDsAndReusesCollector(t *testing.T) {
	previousDB, previousLogger := db.Db, helpers.AppLogger
	t.Cleanup(func() {
		db.Db, helpers.AppLogger = previousDB, previousLogger
		SetEmbySyncRunning(false)
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	recorder := &webhookBatchSQLRecorder{Interface: logger.Default.LogMode(logger.Silent)}
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: recorder})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = conn
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	SetEmbySyncRunning(false)
	setupSnapshotTestTables(t)
	if err := conn.AutoMigrate(&models.Media{}, &models.ScrapePath{}, &models.SyncRootEvidence{}); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	account := models.Account{SourceType: models.SourceType115, UserId: "batch-owner"}
	if err := conn.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, LocalPath: root, RemotePath: "/tv", BaseCid: "tv-root"}
	if err := conn.Create(&syncPath).Error; err != nil {
		t.Fatal(err)
	}
	rootEv := models.SyncRootEvidence{
		SyncPathID: syncPath.ID, SourceType: syncPath.SourceType, AccountID: account.ID,
		AccountIdentity: models.EmbyAccountIdentity(account), RootFileID: "tv-root", RootPath: "/tv", ObservedAt: 123,
		Ancestors: []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: "tv-root", ParentID: "0", Path: "/tv"}},
	}
	if err := conn.Transaction(func(tx *gorm.DB) error { return models.SaveSyncRootEvidenceTx(tx, rootEv, "tv-root") }); err != nil {
		t.Fatal(err)
	}
	showDir := filepath.Join(syncPath.GetFullLocalPath(), "Show")
	seasonDir := filepath.Join(showDir, "Season 1")
	if err := os.MkdirAll(seasonDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dirRow := range []models.SyncFile{
		{SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: syncPath.ID, FileId: "dir-show", ParentId: "tv-root", FileName: "Show", RemoteDirPath: "/tv", LocalFilePath: showDir, FileType: cloudtypes.TypeDir},
		{SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: syncPath.ID, FileId: "dir-s1", ParentId: "dir-show", FileName: "Season 1", RemoteDirPath: "/tv/Show", LocalFilePath: seasonDir, FileType: cloudtypes.TypeDir},
	} {
		if err := conn.Create(&dirRow).Error; err != nil {
			t.Fatal(err)
		}
	}

	byID := map[string]embyclientrestgo.BaseItemDtoV2{}
	filesByID := map[string]models.SyncFile{}
	for i := 1; i <= 6; i++ {
		id := strconv.Itoa(100 + i)
		localPath := filepath.Join(seasonDir, fmt.Sprintf("Show.S01E%02d.strm", i))
		pickCode := fmt.Sprintf("pc-%d", i)
		playback := "http://qms/stream?pickcode=" + pickCode
		if err := os.WriteFile(localPath, []byte(playback), 0600); err != nil {
			t.Fatal(err)
		}
		file := models.SyncFile{
			SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: syncPath.ID,
			FileId: "file-" + id, ParentId: "dir-s1", V115PickCode: pickCode,
			RemoteDirPath: "/tv/Show/Season 1", LocalFilePath: localPath,
			FileName: fmt.Sprintf("Show.S01E%02d.mkv", i), FileSize: 100, ContentSHA1: "sha-" + id, ModifiedAt: 123, IsVideo: true,
		}
		if err := conn.Create(&file).Error; err != nil {
			t.Fatal(err)
		}
		filesByID[id] = file
		byID[id] = embyclientrestgo.BaseItemDtoV2{
			Id: id, Type: "Episode", Name: fmt.Sprintf("Episode %d", i), Path: localPath,
			ParentId: "301", SeasonId: "301", SeriesId: "300", IndexNumber: i, ParentIndexNumber: 1,
			MediaSources: []embyclientrestgo.MediaSource{{ID: "src-" + id, ItemID: id, Path: playback}},
		}
	}

	var serverInfoCalls, itemsCalls, virtualFolderCalls, ancestorCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/System/Info/Public"):
			serverInfoCalls.Add(1)
			fmt.Fprint(w, `{"Id":"batch-server","ProductName":"Emby Server"}`)
		case r.URL.Path == "/emby/Items":
			itemsCalls.Add(1)
			reqIDs := strings.Split(r.URL.Query().Get("Ids"), ",")
			items := []embyclientrestgo.BaseItemDtoV2{}
			for _, id := range reqIDs {
				if item, ok := byID[id]; ok {
					items = append(items, item)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": len(items)})
		case r.URL.Path == "/emby/Library/VirtualFolders":
			virtualFolderCalls.Add(1)
			_ = json.NewEncoder(w).Encode([]map[string]any{{"ItemId": "lib-tv", "Name": "TV", "Locations": []string{syncPath.GetFullLocalPath()}}})
		case strings.HasSuffix(r.URL.Path, "/Ancestors"):
			ancestorCalls.Add(1)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "301", "Type": "Season", "Path": seasonDir, "IsFolder": true, "IndexNumber": 1},
				{"Id": "300", "Type": "Series", "Path": showDir, "IsFolder": true},
				{"Id": "lib-tv", "Type": "Folder", "Path": syncPath.GetFullLocalPath(), "IsFolder": true},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	config := models.MediaServerConfig{
		MediaServerType: models.MediaServerEmby, ServerURL: server.URL, APIKey: "fixture",
		SyncEnabled: true, Enabled: true, SyncAllLibraries: true, DeleteNetdiskEnabled: true,
	}
	if err := conn.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := BeginEmbyIndexRead("batch-server", &config); err != nil {
		t.Fatal(err)
	}

	// 入队 12 条混合同步通知：含重复 itemID（101 出现 4 次、102 出现 2 次）、103..106 各 1 次、2 条非物理项。
	envelopes := []models.EmbyWebhookEnvelope{
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "101", ItemType: "Episode", ItemPath: filesByID["101"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.modified", ServerID: "batch-server", ItemID: "101", ItemType: "Episode", ItemPath: filesByID["101"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "300", ItemType: "Series", Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "102", ItemType: "Episode", ItemPath: filesByID["102"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.modified", ServerID: "batch-server", ItemID: "101", ItemType: "Episode", ItemPath: filesByID["101"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "103", ItemType: "Episode", ItemPath: filesByID["103"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.modified", ServerID: "batch-server", ItemID: "102", ItemType: "Episode", ItemPath: filesByID["102"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "301", ItemType: "Season", Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "104", ItemType: "Episode", ItemPath: filesByID["104"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "105", ItemType: "Episode", ItemPath: filesByID["105"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "batch-server", ItemID: "106", ItemType: "Episode", ItemPath: filesByID["106"].LocalFilePath, Source: "official"},
		{MediaServerType: models.MediaServerEmby, Event: "library.modified", ServerID: "batch-server", ItemID: "101", ItemType: "Episode", ItemPath: filesByID["101"].LocalFilePath, Source: "official"},
	}
	var allRecords []models.EmbyWebhookRecord
	for _, env := range envelopes {
		rec, err := SaveEmbyWebhook(t.Context(), env)
		if err != nil {
			t.Fatal(err)
		}
		allRecords = append(allRecords, rec)
	}

	recorder.reset()
	claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
	if err != nil || len(claimed) != len(envelopes) {
		t.Fatalf("claimed=%d want %d err=%v", len(claimed), len(envelopes), err)
	}
	worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
	worker.processBatch(t.Context(), models.MediaServerEmby, claimed)
	sqls := recorder.reset()

	// 1. 验证 HTTP 去重与合并效果。
	if serverInfoCalls.Load() != 1 {
		t.Fatalf("GetServerID HTTP calls=%d, want 1", serverInfoCalls.Load())
	}
	if itemsCalls.Load() != 1 {
		t.Fatalf("/emby/Items batch HTTP calls=%d, want 1", itemsCalls.Load())
	}
	if virtualFolderCalls.Load() != 1 {
		t.Fatalf("/Library/VirtualFolders HTTP calls=%d, want 1", virtualFolderCalls.Load())
	}
	if ancestorCalls.Load() != 1 {
		t.Fatalf("/Ancestors shared HTTP calls=%d, want 1", ancestorCalls.Load())
	}

	// 2. 验证 SQL 削减：零 revision + 0 脏写，目录账本仅全查 1 次。
	var dirScans, noopLockUpdates int
	for _, sql := range sqls {
		lower := strings.ToLower(sql)
		if strings.Contains(lower, "media_server_index_states") && strings.Contains(lower, "revision + 0") {
			noopLockUpdates++
		}
		if strings.Contains(lower, "sync_files") && strings.Contains(lower, "file_type = \"0\"") && !strings.Contains(lower, "remote_dir_path in") && !strings.Contains(lower, "file_id =") {
			dirScans++
		}
	}
	if noopLockUpdates != 0 {
		t.Fatalf("found %d redundant revision + 0 updates on media_server_index_states", noopLockUpdates)
	}
	if dirScans != 1 {
		t.Fatalf("sync_files dir ledger scans=%d, want 1 (collector must be reused across batch)", dirScans)
	}

	// 3. 验证所有 12 条通知终态、早期观察索引与本地媒体索引 100% 完整。
	for _, rec := range allRecords {
		fresh := readWebhookTest(t, rec.ID)
		if fresh.Status != models.EmbyWebhookDone || fresh.ClaimToken != "" {
			t.Fatalf("record %d not finished cleanly: %+v", rec.ID, fresh)
		}
		if rec.ItemType == "Series" || rec.ItemType == "Season" {
			if fresh.Reason != "nonphysical_item_skipped" {
				t.Fatalf("nonphysical record %d reason=%q", rec.ID, fresh.Reason)
			}
			continue
		}
		if fresh.ObservationJSON == "" || fresh.ObservedAt == 0 {
			t.Fatalf("physical record %d missing observation: %+v", rec.ID, fresh)
		}
	}
	countWebhookTest(t, &models.EmbyMediaItem{}, 6)
	countWebhookTest(t, &models.EmbyItemState{}, 6)
	countWebhookTest(t, &models.EmbyMediaSyncFile{}, 6)
	countWebhookTest(t, &models.EmbyItemEvidence{}, 6)
	countWebhookTest(t, &models.EmbyObservedEvidenceIndex{}, 10)

	// 验证派生观察索引可由 RebuildEmbyObservedEvidenceIndex 无损重建且数量完全一致。
	if err := models.RebuildEmbyObservedEvidenceIndex(conn); err != nil {
		t.Fatalf("RebuildEmbyObservedEvidenceIndex failed: %v", err)
	}
	countWebhookTest(t, &models.EmbyObservedEvidenceIndex{}, 10)

	// 验证同步状态在批末原子收口。
	var cfg models.MediaServerConfig
	if err := conn.First(&cfg, config.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg.IsRunning || cfg.SyncMode != models.EmbySyncModeIdle || cfg.LastSuccessSyncMode != models.EmbySyncModeWebhook || cfg.LastProcessedCount != 6 {
		t.Fatalf("unexpected final config sync state: %+v", cfg)
	}
}

func TestWebhookBatchSyncBusyAndUnselectedLibrary(t *testing.T) {
	t.Run("busy_saves_early_observation_without_index", func(t *testing.T) {
		f := setupWebhookWorkerTest(t, false)
		f.alive.Store(true)
		rec1, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new"))
		if err != nil {
			t.Fatal(err)
		}
		rec2, err := SaveEmbyWebhook(t.Context(), f.envelope("library.modified"))
		if err != nil {
			t.Fatal(err)
		}
		SetEmbySyncRunning(true)
		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return f.provider, nil }}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)
		for _, id := range []uint{rec1.ID, rec2.ID} {
			fresh := readWebhookTest(t, id)
			if fresh.Status != models.EmbyWebhookRetry || fresh.Attempts != 0 || fresh.ObservationJSON == "" || fresh.ObservedAt == 0 {
				t.Fatalf("busy record %d lost observation or consumed attempts: %+v", id, fresh)
			}
		}
		countWebhookTest(t, &models.EmbyMediaItem{}, 0)
		countWebhookTest(t, &models.EmbyItemEvidence{}, 1)
		// 后续删除收件必须能采用忙时保存的早期观察。
		f.alive.Store(false)
		deleted, err := SaveEmbyWebhook(t.Context(), f.envelope("library.deleted"))
		if err != nil {
			t.Fatal(err)
		}
		var input models.EmbyDeletionInput
		if err := json.Unmarshal([]byte(deleted.InputJSON), &input); err != nil || len(input.Owners) != 1 {
			t.Fatalf("deletion failed to adopt batch early observation: %+v err=%v", input, err)
		}
	})

	t.Run("unselected_library_saves_observation_only", func(t *testing.T) {
		f := setupWebhookWorkerTest(t, false)
		f.alive.Store(true)
		if err := db.Db.Model(&models.MediaServerConfig{}).Where("id = ?", f.config.ID).
			Updates(map[string]any{"sync_all_libraries": false, "selected_libraries": `["other-lib"]`}).Error; err != nil {
			t.Fatal(err)
		}
		rec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new"))
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return f.provider, nil }}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)
		fresh := readWebhookTest(t, rec.ID)
		if fresh.Status != models.EmbyWebhookDone || fresh.ObservationJSON == "" || fresh.ObservedAt == 0 {
			t.Fatalf("unselected library record=%+v", fresh)
		}
		countWebhookTest(t, &models.EmbyMediaItem{}, 0)
		countWebhookTest(t, &models.EmbyItemEvidence{}, 1)
	})
}

func TestWebhookDeletionBatchSQLAndCheckClaimNoWriteLock(t *testing.T) {
	previousDB, previousLogger := db.Db, helpers.AppLogger
	t.Cleanup(func() { db.Db, helpers.AppLogger = previousDB, previousLogger })
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	recorder := &webhookBatchSQLRecorder{Interface: logger.Default.LogMode(logger.Silent)}
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: recorder})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = conn
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	setupSnapshotTestTables(t)

	root := t.TempDir()
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://emby.invalid", APIKey: "fixture", SyncEnabled: true, Enabled: true, SyncAllLibraries: true, DeleteNetdiskEnabled: true}
	account := models.Account{SourceType: models.SourceType115, UserId: "del-batch-owner"}
	if err := conn.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, LocalPath: root, RemotePath: "/tv", BaseCid: "tv-root"}
	if err := conn.Create(&syncPath).Error; err != nil {
		t.Fatal(err)
	}
	token, err := BeginEmbyIndexRead("server-a", &config)
	if err != nil {
		t.Fatal(err)
	}
	provider := &embyDeleteTestProvider{files: map[string]models.EmbyRemoteFile{}}
	for i := 1; i <= 4; i++ {
		itemID := strconv.Itoa(200 + i)
		video := models.SyncFile{
			SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: syncPath.ID,
			FileId: fmt.Sprintf("v-%d", i), ParentId: "tv-root", V115PickCode: fmt.Sprintf("vp-%d", i),
			RemoteDirPath: "/tv", LocalFilePath: filepath.Join(syncPath.GetFullLocalPath(), fmt.Sprintf("ep%d.strm", i)),
			FileName: fmt.Sprintf("ep%d.mkv", i), FileSize: 100, ContentSHA1: fmt.Sprintf("vsha-%d", i), ModifiedAt: 123, IsVideo: true,
		}
		meta := models.SyncFile{
			SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: syncPath.ID,
			FileId: fmt.Sprintf("m-%d", i), ParentId: "tv-root",
			RemoteDirPath: "/tv", LocalFilePath: filepath.Join(syncPath.GetFullLocalPath(), fmt.Sprintf("ep%d.nfo", i)),
			FileName: fmt.Sprintf("ep%d.nfo", i), FileSize: 10, ContentSHA1: fmt.Sprintf("msha-%d", i), ModifiedAt: 123, IsMeta: true,
		}
		if err := conn.Create(&video).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&meta).Error; err != nil {
			t.Fatal(err)
		}
		provider.files[video.FileId] = models.EmbyRemoteFile{FileID: video.FileId, ParentID: video.ParentId, FileName: video.FileName, Path: video.RemoteDirPath, PickCode: video.V115PickCode, SHA1: video.ContentSHA1, FileSize: video.FileSize, MTime: video.ModifiedAt}
		provider.files[meta.FileId] = models.EmbyRemoteFile{FileID: meta.FileId, ParentID: meta.ParentId, FileName: meta.FileName, Path: meta.RemoteDirPath, SHA1: meta.ContentSHA1, FileSize: meta.FileSize, MTime: meta.ModifiedAt}
		snap := EmbyItemSnapshot{
			Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: itemID, Type: "Episode", SeasonId: "900", SeriesId: "800", Path: video.LocalFilePath, PickCode: video.V115PickCode},
			Sources:         []models.EmbySnapshotSource{{ID: "src-" + itemID, ItemID: itemID, Path: "http://qms/stream?pickcode=" + video.V115PickCode, PickCode: video.V115PickCode}},
			MembersComplete: true,
		}
		if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snap}); err != nil {
			t.Fatal(err)
		}
	}

	env := models.EmbyWebhookEnvelope{MediaServerType: models.MediaServerEmby, Event: "library.deleted", ServerID: "server-a", ItemID: "900", ItemType: "Season", Source: "official"}
	record, err := SaveEmbyWebhook(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ClaimEmbyWebhook(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000)
	if err != nil || claimed == nil || claimed.ID != record.ID {
		t.Fatalf("claim failed: %+v err=%v", claimed, err)
	}
	var input models.EmbyDeletionInput
	if err := json.Unmarshal([]byte(claimed.InputJSON), &input); err != nil {
		t.Fatal(err)
	}
	if err := input.BindMediaServerType(models.MediaServerEmby); err != nil {
		t.Fatal(err)
	}
	plan, err := BuildEmbyDeletionPlan(t.Context(), input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil })
	if err != nil || len(plan.Targets) != 8 {
		t.Fatalf("plan targets=%d err=%v", len(plan.Targets), err)
	}

	// 1. CheckEmbyWebhookClaim：仅 1 条只读 SELECT，无索引锁写。
	recorder.reset()
	if err := CheckEmbyWebhookClaim(t.Context(), *claimed); err != nil {
		t.Fatal(err)
	}
	if sqls := recorder.reset(); len(sqls) != 1 || strings.Contains(strings.ToLower(sqls[0]), "media_server_index_states") {
		t.Fatalf("CheckEmbyWebhookClaim emitted unexpected SQLs: %v", sqls)
	}

	// 2. SaveEmbyWebhookPlan：8 个目标单次批量 INSERT。
	recorder.reset()
	if err := SaveEmbyWebhookPlan(t.Context(), *claimed, plan); err != nil {
		t.Fatal(err)
	}
	var targetInserts int
	for _, sql := range recorder.reset() {
		lower := strings.ToLower(sql)
		if strings.HasPrefix(strings.TrimSpace(lower), "insert ") && strings.Contains(lower, "media_server_webhook_targets") {
			targetInserts++
		}
	}
	if targetInserts != 1 {
		t.Fatalf("SaveEmbyWebhookPlan executed %d target INSERTs, want 1", targetInserts)
	}

	// 3. BeginEmbyWebhookAttempt：8 个目标单次批量 UPDATE。
	recorder.reset()
	attemptID, err := BeginEmbyWebhookAttempt(t.Context(), *claimed, plan.Targets)
	if err != nil || attemptID == "" {
		t.Fatalf("BeginEmbyWebhookAttempt: id=%q err=%v", attemptID, err)
	}
	var attemptUpdates int
	for _, sql := range recorder.reset() {
		lower := strings.ToLower(sql)
		if strings.HasPrefix(strings.TrimSpace(lower), "update ") && strings.Contains(lower, "media_server_webhook_targets") {
			attemptUpdates++
		}
	}
	if attemptUpdates != 1 {
		t.Fatalf("BeginEmbyWebhookAttempt executed %d target UPDATEs, want 1", attemptUpdates)
	}

	// 4. SaveEmbyWebhookBatchResults：8 个结果仅 1 次 SELECT + 1 次批量 UPDATE。
	results := make([]models.EmbyDeletionResult, len(plan.Targets))
	for i, target := range plan.Targets {
		results[i] = models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionDeleted}
	}
	recorder.reset()
	if err := SaveEmbyWebhookBatchResults(t.Context(), *claimed, attemptID, results); err != nil {
		t.Fatal(err)
	}
	var resultSelects, resultUpdates int
	for _, sql := range recorder.reset() {
		lower := strings.ToLower(sql)
		if strings.Contains(lower, "media_server_webhook_targets") {
			if strings.HasPrefix(strings.TrimSpace(lower), "select ") {
				resultSelects++
			} else if strings.HasPrefix(strings.TrimSpace(lower), "update ") {
				resultUpdates++
			}
		}
	}
	if resultSelects != 1 || resultUpdates != 1 {
		t.Fatalf("SaveEmbyWebhookBatchResults selects=%d updates=%d, want 1 and 1", resultSelects, resultUpdates)
	}

	// 5. FinalizeEmbyDeletionPlan：4 条 link 与 4 条 item 各自单次批量 DELETE。
	recorder.reset()
	if err := FinalizeEmbyDeletionPlan(t.Context(), plan, results); err != nil {
		t.Fatal(err)
	}
	var linkDeletes, itemDeletes int
	for _, sql := range recorder.reset() {
		lower := strings.ToLower(sql)
		if strings.HasPrefix(strings.TrimSpace(lower), "delete ") {
			if strings.Contains(lower, "media_server_item_sync_files") {
				linkDeletes++
			} else if strings.Contains(lower, "media_server_items") {
				itemDeletes++
			}
		}
	}
	if linkDeletes != 1 || itemDeletes != 1 {
		t.Fatalf("FinalizeEmbyDeletionPlan linkDeletes=%d itemDeletes=%d, want 1 and 1", linkDeletes, itemDeletes)
	}
	countWebhookTest(t, &models.EmbyMediaItem{}, 0)
	countWebhookTest(t, &models.EmbyMediaSyncFile{}, 0)
}

func TestClaimEmbyWebhooksDeleteBatchLimitIsEight(t *testing.T) {
	f := setupWebhookWorkerTest(t, true)
	now := time.Now().UTC().UnixMilli()
	for range 12 {
		if _, err := SaveEmbyWebhook(t.Context(), f.envelope("library.deleted")); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, now+10_000, webhookSyncClaimBatchLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != webhookDeleteClaimBatchLimit || webhookDeleteClaimBatchLimit != 8 {
		t.Fatalf("claimed delete batch len=%d limit=%d, want 8", len(claimed), webhookDeleteClaimBatchLimit)
	}
}

func TestWebhookBatchSyncBusyAbsentRetriesAndRecoversWhenIdle(t *testing.T) {
	f := setupWebhookWorkerTest(t, false)
	root := filepath.Dir(f.file.LocalFilePath)
	f.partFile = models.SyncFile{
		SourceType: models.SourceType115, AccountId: f.file.AccountId, SyncPathId: f.file.SyncPathId,
		FileId: "f2", ParentId: "root", V115PickCode: "p2", RemoteDirPath: "/movies",
		LocalFilePath: filepath.Join(root, "movie-part2.strm"), FileName: "movie-part2.mkv",
		FileSize: 100, ContentSHA1: "sha2", ModifiedAt: 123, IsVideo: true,
	}
	if err := db.Db.Create(&f.partFile).Error; err != nil {
		t.Fatal(err)
	}
	var partCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/System/Info/Public":
			fmt.Fprint(w, `{"Id":"server-a"}`)
		case "/emby/Items":
			// 隐藏分段 102 不在主列表返回，仅主项 101 可直查。
			ids := strings.Split(r.URL.Query().Get("Ids"), ",")
			items := []embyclientrestgo.BaseItemDtoV2{}
			if slices.Contains(ids, "101") {
				items = append(items, embyclientrestgo.BaseItemDtoV2{
					Id: "101", Type: "Movie", Name: "Movie Main", Path: f.file.LocalFilePath, PartCount: 2,
					MediaSources: []embyclientrestgo.MediaSource{{ID: "source-101", ItemID: "101", Path: "http://qms/stream?pickcode=p1"}},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": len(items)})
		case "/emby/Videos/101/AdditionalParts":
			partCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []embyclientrestgo.BaseItemDtoV2{{
					Id: "102", Type: "Video", Name: "Movie Part 2 Recovered", Path: f.partFile.LocalFilePath,
					MediaSources: []embyclientrestgo.MediaSource{{ID: "source-102", ItemID: "102", Path: "http://qms/stream?pickcode=p2"}},
				}},
				"TotalRecordCount": 1,
			})
		case "/emby/Items/101/Ancestors":
			fmt.Fprintf(w, `[{"Id":"100","Type":"Folder","Path":%q}]`, root)
		case "/emby/Library/VirtualFolders":
			fmt.Fprintf(w, `[{"ItemId":"99","Name":"fixture","Locations":[%q]}]`, root)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("id = ?", f.config.ID).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}
	f.config.ServerURL = server.URL
	token, err := BeginEmbyIndexRead("server-a", &f.config)
	if err != nil {
		t.Fatal(err)
	}
	// 先在当前连接身份下索引主项 101 与隐藏分段 102，使 LoadEmbyItemRecoveryReadIDs("102") 可指向父项 101。
	parentSnap := workerSnapshot(f.file)
	partSnap := EmbyItemSnapshot{
		Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "102", Type: "Video", PartOfItemID: "101", Path: f.partFile.LocalFilePath, PickCode: f.partFile.V115PickCode},
		Sources:         []models.EmbySnapshotSource{{ID: "source-102", ItemID: "102", Path: "http://qms/stream?pickcode=p2", PickCode: f.partFile.V115PickCode}},
		MembersComplete: true,
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parentSnap, partSnap}); err != nil {
		t.Fatal(err)
	}

	env := models.EmbyWebhookEnvelope{
		MediaServerType: models.MediaServerEmby, Event: "library.modified", ServerID: "server-a",
		ItemID: "102", ItemType: "Video", ItemPath: f.partFile.LocalFilePath, Source: "official",
	}
	rec, err := SaveEmbyWebhook(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 同步忙时目标 102 不在主列表返回：必须保留 Retry、不耗 Attempt、标记已观察且绝不标 Done。
	SetEmbySyncRunning(true)
	claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("busy claim=%d err=%v", len(claimed), err)
	}
	worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
	worker.processBatch(t.Context(), models.MediaServerEmby, claimed)
	busyRec := readWebhookTest(t, rec.ID)
	if busyRec.Status != models.EmbyWebhookRetry || busyRec.Reason != ErrEmbySyncBusy.Error() || busyRec.Attempts != 0 || busyRec.ObservedAt == 0 || busyRec.NextAttemptAt == 0 || busyRec.ClaimToken != "" {
		t.Fatalf("syncBusy absent record must retry without consuming attempts: %+v", busyRec)
	}
	if partCalls.Load() != 0 {
		t.Fatalf("recovery should not run while syncBusy: partCalls=%d", partCalls.Load())
	}

	// 2. 同步空闲后重新领取，必须通过 LoadEmbyItemRecoveryReadIDs 恢复父项 101 与隐藏分段 102 并落 Done。
	SetEmbySyncRunning(false)
	claimed2, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, busyRec.NextAttemptAt+10, webhookSyncClaimBatchLimit)
	if err != nil || len(claimed2) != 1 || claimed2[0].ID != rec.ID {
		t.Fatalf("idle claim=%+v err=%v", claimed2, err)
	}
	worker.processBatch(t.Context(), models.MediaServerEmby, claimed2)
	doneRec := readWebhookTest(t, rec.ID)
	if doneRec.Status != models.EmbyWebhookDone || doneRec.Attempts != 0 || doneRec.ClaimToken != "" {
		t.Fatalf("idle recovery did not finish cleanly: %+v", doneRec)
	}
	if partCalls.Load() != 1 {
		t.Fatalf("expected 1 AdditionalParts recovery call, got %d", partCalls.Load())
	}
	var recovered models.EmbyMediaItem
	if err := db.Db.Where("media_server_type = ? AND item_id = ?", models.MediaServerEmby, "102").First(&recovered).Error; err != nil {
		t.Fatal(err)
	}
	if recovered.Name != "Movie Part 2 Recovered" || recovered.PartOfItemID != "101" {
		t.Fatalf("recovered hidden part mismatch: %+v", recovered)
	}
}

func TestWebhookBatchSyncValidatesEveryUnobservedRecordWithoutPunishingHealthy(t *testing.T) {
	t.Run("earlier_invalid_unobserved_caught_and_later_healthy_succeeds", func(t *testing.T) {
		f := setupWebhookWorkerTest(t, false)
		f.alive.Store(true)

		badEnv := f.envelope("library.new")
		badEnv.ItemPath = filepath.Join(filepath.Dir(f.file.LocalFilePath), "wrong-path.strm")
		badRec, err := SaveEmbyWebhook(t.Context(), badEnv)
		if err != nil {
			t.Fatal(err)
		}
		goodRec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.modified"))
		if err != nil {
			t.Fatal(err)
		}

		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		freshBad := readWebhookTest(t, badRec.ID)
		if freshBad.Status != models.EmbyWebhookRetry || freshBad.Attempts != 1 || freshBad.ObservedAt == 0 || freshBad.ObservationJSON != "" || !strings.Contains(freshBad.Reason, models.ErrEmbyIdentityAmbiguous.Error()) {
			t.Fatalf("earlier invalid unobserved record was missed or malformed: %+v", freshBad)
		}
		freshGood := readWebhookTest(t, goodRec.ID)
		if freshGood.Status != models.EmbyWebhookDone || freshGood.Attempts != 0 || freshGood.ObservationJSON == "" || freshGood.ObservedAt == 0 {
			t.Fatalf("healthy later record was punished by earlier invalid record: %+v", freshGood)
		}
		countWebhookTest(t, &models.EmbyMediaItem{}, 1)
	})

	t.Run("later_invalid_unobserved_does_not_punish_healthy_observed_record", func(t *testing.T) {
		f := setupWebhookWorkerTest(t, false)
		f.alive.Store(true)
		now := time.Now().UTC().UnixMilli()

		// 两条记录同属优先级 1（observed_at != 0），确保同批领取：
		// observedRec 已有 ObservationJSON（健康已观察），badUnobs 尚无 ObservationJSON 且 ItemPath 冲突。
		observedRec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new"))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", observedRec.ID).
			Updates(map[string]any{"observed_at": now - 20_000, "observation_json": "[]"}).Error; err != nil {
			t.Fatal(err)
		}
		badEnv := f.envelope("library.modified")
		badEnv.ItemPath = filepath.Join(filepath.Dir(f.file.LocalFilePath), "conflict-path.strm")
		badUnobs, err := SaveEmbyWebhook(t.Context(), badEnv)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", badUnobs.ID).
			Update("observed_at", now-10_000).Error; err != nil {
			t.Fatal(err)
		}

		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, now+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		freshObs := readWebhookTest(t, observedRec.ID)
		if freshObs.Status != models.EmbyWebhookDone || freshObs.Attempts != 0 {
			t.Fatalf("healthy observed record was punished: %+v", freshObs)
		}
		freshBad := readWebhookTest(t, badUnobs.ID)
		if freshBad.Status != models.EmbyWebhookRetry || freshBad.Attempts != 1 || !strings.Contains(freshBad.Reason, models.ErrEmbyIdentityAmbiguous.Error()) {
			t.Fatalf("invalid unobserved record did not fail as expected: %+v", freshBad)
		}
		countWebhookTest(t, &models.EmbyMediaItem{}, 1)
	})

	t.Run("all_invalid_unobserved_skips_snapshot_sync", func(t *testing.T) {
		f := setupWebhookWorkerTest(t, false)
		f.alive.Store(true)
		if err := db.Db.Model(&models.MediaServerConfig{}).Where("id = ?", f.config.ID).Updates(map[string]any{
			"last_synced_at":         1000,
			"last_success_sync_mode": models.EmbySyncModeFull,
		}).Error; err != nil {
			t.Fatal(err)
		}

		badEnv := f.envelope("library.new")
		badEnv.ItemType = "Episode" // 服务端返回 Movie，与声明类型冲突
		badRec, err := SaveEmbyWebhook(t.Context(), badEnv)
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		freshBad := readWebhookTest(t, badRec.ID)
		if freshBad.Status != models.EmbyWebhookRetry || freshBad.Attempts != 1 || freshBad.ObservedAt == 0 || !strings.Contains(freshBad.Reason, models.ErrEmbyIdentityAmbiguous.Error()) {
			t.Fatalf("all-invalid group record mismatch: %+v", freshBad)
		}
		var cfg models.MediaServerConfig
		if err := db.Db.Where("id = ?", f.config.ID).First(&cfg).Error; err != nil {
			t.Fatal(err)
		}
		if cfg.LastError == "" || cfg.LastSyncedAt != 1000 || cfg.LastSuccessSyncMode != models.EmbySyncModeFull {
			t.Fatalf("all-invalid batch overwrote sync status: %+v", cfg)
		}
		countWebhookTest(t, &models.EmbyMediaItem{}, 0)
	})
}

type batchMultiMovieFixture struct {
	root        string
	config      models.MediaServerConfig
	token       EmbyIndexToken
	files       map[string]models.SyncFile
	items       map[string]embyclientrestgo.BaseItemDtoV2
	dupIDs      map[string]bool
	failItems   atomic.Bool
	failAncOf   string
	onItemsCall func()
}

func setupBatchMultiMovieFixture(t *testing.T, itemIDs []string) *batchMultiMovieFixture {
	t.Helper()
	previousDB, previousLogger := db.Db, helpers.AppLogger
	t.Cleanup(func() {
		db.Db, helpers.AppLogger = previousDB, previousLogger
		SetEmbySyncRunning(false)
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = conn
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	SetEmbySyncRunning(false)
	setupSnapshotTestTables(t)
	if err := conn.AutoMigrate(&models.Media{}, &models.ScrapePath{}, &models.SyncRootEvidence{}); err != nil {
		t.Fatal(err)
	}

	f := &batchMultiMovieFixture{
		root:   t.TempDir(),
		files:  map[string]models.SyncFile{},
		items:  map[string]embyclientrestgo.BaseItemDtoV2{},
		dupIDs: map[string]bool{},
	}
	account := models.Account{SourceType: models.SourceType115, UserId: "multi-owner"}
	if err := conn.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, LocalPath: f.root, RemotePath: "/movies", BaseCid: "movies-root"}
	if err := conn.Create(&syncPath).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(syncPath.GetFullLocalPath(), 0700); err != nil {
		t.Fatal(err)
	}
	for _, id := range itemIDs {
		localPath := filepath.Join(syncPath.GetFullLocalPath(), fmt.Sprintf("movie-%s.strm", id))
		pickCode := "pc-" + id
		playback := "http://qms/stream?pickcode=" + pickCode
		if err := os.WriteFile(localPath, []byte(playback), 0600); err != nil {
			t.Fatal(err)
		}
		sf := models.SyncFile{
			SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: syncPath.ID,
			FileId: "file-" + id, ParentId: "movies-root", V115PickCode: pickCode,
			RemoteDirPath: "/movies", LocalFilePath: localPath, FileName: fmt.Sprintf("movie-%s.mkv", id),
			FileSize: 100, ContentSHA1: "sha-" + id, ModifiedAt: 123, IsVideo: true,
		}
		if err := conn.Create(&sf).Error; err != nil {
			t.Fatal(err)
		}
		f.files[id] = sf
		f.items[id] = embyclientrestgo.BaseItemDtoV2{
			Id: id, Type: "Movie", Name: "Movie " + id, Path: localPath,
			MediaSources: []embyclientrestgo.MediaSource{{ID: "src-" + id, ItemID: id, Path: playback}},
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/System/Info/Public"):
			fmt.Fprint(w, `{"Id":"multi-server","ProductName":"Emby Server"}`)
		case r.URL.Path == "/emby/Items":
			if f.onItemsCall != nil {
				f.onItemsCall()
			}
			if f.failItems.Load() {
				http.Error(w, "emby unavailable", http.StatusInternalServerError)
				return
			}
			reqIDs := strings.Split(r.URL.Query().Get("Ids"), ",")
			items := []embyclientrestgo.BaseItemDtoV2{}
			for _, id := range reqIDs {
				if item, ok := f.items[id]; ok {
					items = append(items, item)
					if f.dupIDs[id] {
						items = append(items, item)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": len(items)})
		case r.URL.Path == "/emby/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"ItemId": "lib-movies", "Name": "Movies", "Locations": []string{syncPath.GetFullLocalPath()}}})
		case strings.HasSuffix(r.URL.Path, "/Ancestors"):
			if f.failAncOf != "" && strings.Contains(r.URL.Path, "/Items/"+f.failAncOf+"/Ancestors") {
				http.Error(w, "ancestors failed", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "lib-movies", "Type": "Folder", "Path": syncPath.GetFullLocalPath(), "IsFolder": true}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	f.config = models.MediaServerConfig{
		MediaServerType: models.MediaServerEmby, ServerURL: server.URL, APIKey: "fixture",
		SyncEnabled: true, Enabled: true, SyncAllLibraries: true, DeleteNetdiskEnabled: true,
	}
	if err := conn.Create(&f.config).Error; err != nil {
		t.Fatal(err)
	}
	f.token, err = BeginEmbyIndexRead("multi-server", &f.config)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *batchMultiMovieFixture) envelope(event, itemID string) models.EmbyWebhookEnvelope {
	itemPath := ""
	if sf, ok := f.files[itemID]; ok {
		itemPath = sf.LocalFilePath
	}
	return models.EmbyWebhookEnvelope{
		MediaServerType: models.MediaServerEmby, Event: event, ServerID: "multi-server",
		ItemID: itemID, ItemType: "Movie", ItemPath: itemPath, Source: "official",
	}
}

func TestWebhookBatchSyncDegradedApplyClaimLostAndGroupErrPropagation(t *testing.T) {
	t.Run("degraded_apply_claim_lost_does_not_poison_healthy_finishes", func(t *testing.T) {
		f := setupBatchMultiMovieFixture(t, []string{"101", "102"})
		recA, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		recB, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "102"))
		if err != nil {
			t.Fatal(err)
		}
		nonPhysEnv := models.EmbyWebhookEnvelope{
			MediaServerType: models.MediaServerEmby, Event: "library.new", ServerID: "multi-server",
			ItemID: "300", ItemType: "Series", Source: "official",
		}
		recC, err := SaveEmbyWebhook(t.Context(), nonPhysEnv)
		if err != nil {
			t.Fatal(err)
		}
		// 让 recB 在写入 ObservationJSON 时触发 ErrEmbyWebhookTooLarge，从而把整批提交打入降级逐组路径。
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", recB.ID).
			Update("reason", strings.Repeat("x", models.EmbyWebhookMaxStoredBytes-10)).Error; err != nil {
			t.Fatal(err)
		}

		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 3 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}

		// 当降级逐组提交完成 recA 更新时，在同一事务里把 recB 的 claim_token 改写模拟失锁。
		var stolen atomic.Bool
		const cbName = "test:steal_recB_claim_on_recA_commit"
		if err := db.Db.Callback().Update().After("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Error != nil || tx.Statement == nil || tx.Statement.Table != "media_server_webhook_records" {
				return
			}
			if !stolen.CompareAndSwap(false, true) {
				return
			}
			_ = tx.Session(&gorm.Session{NewDB: true}).Table("media_server_webhook_records").
				Where("id = ?", recB.ID).Update("claim_token", "stolen-by-other").Error
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		if !stolen.Load() {
			t.Fatal("expected degraded single-group commit callback to steal recB claim")
		}
		freshA := readWebhookTest(t, recA.ID)
		if freshA.Status != models.EmbyWebhookDone || freshA.ClaimToken != "" {
			t.Fatalf("healthy recA did not commit cleanly: %+v", freshA)
		}
		freshB := readWebhookTest(t, recB.ID)
		if freshB.Status != models.EmbyWebhookRunning || freshB.ClaimToken != "stolen-by-other" {
			t.Fatalf("claim-lost recB must not be overwritten: %+v", freshB)
		}
		freshC := readWebhookTest(t, recC.ID)
		if freshC.Status != models.EmbyWebhookDone || freshC.Reason != "nonphysical_item_skipped" || freshC.ClaimToken != "" {
			t.Fatalf("healthy pendingFinishes recC was poisoned by recB claim loss: %+v", freshC)
		}
		countWebhookTest(t, &models.EmbyMediaItem{}, 1)
	})

	t.Run("fetch_and_enrich_group_errors_propagate_to_sync_run_err", func(t *testing.T) {
		f := setupBatchMultiMovieFixture(t, []string{"101", "102"})
		if err := db.Db.Model(&models.MediaServerConfig{}).Where("id = ?", f.config.ID).
			Updates(map[string]any{"last_synced_at": 1000, "last_success_sync_mode": models.EmbySyncModeFull, "last_error": ""}).Error; err != nil {
			t.Fatal(err)
		}

		// 1. 拉取阶段组级错误：绝不能清空 last_error 或推进 last_synced_at / last_success_sync_mode。
		f.failItems.Store(true)
		rec1, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		var cfg models.MediaServerConfig
		if err := db.Db.First(&cfg, f.config.ID).Error; err != nil {
			t.Fatal(err)
		}
		if cfg.IsRunning || cfg.SyncMode != models.EmbySyncModeIdle || cfg.LastError == "" || cfg.LastSyncedAt != 1000 || cfg.LastSuccessSyncMode != models.EmbySyncModeFull {
			t.Fatalf("fetch group error falsely reported sync run success: %+v", cfg)
		}
		if fresh1 := readWebhookTest(t, rec1.ID); fresh1.Status != models.EmbyWebhookRetry || fresh1.Attempts != 1 {
			t.Fatalf("rec1 mismatch: %+v", fresh1)
		}

		// 2. 部分 Enrich/选库阶段组级错误（101 健康，102 /Ancestors 失败）：101 提交成功但 sync run 必须记录失败而非误报成功。
		f.failItems.Store(false)
		f.failAncOf = "102"
		if err := db.Db.Model(&models.MediaServerConfig{}).Where("id = ?", f.config.ID).
			Updates(map[string]any{"last_synced_at": 1000, "last_success_sync_mode": models.EmbySyncModeFull, "last_error": ""}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", rec1.ID).
			Updates(map[string]any{"status": models.EmbyWebhookDone}).Error; err != nil {
			t.Fatal(err)
		}
		recGood, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		recBadLib, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "102"))
		if err != nil {
			t.Fatal(err)
		}
		claimed2, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed2) != 2 {
			t.Fatalf("claimed2=%d err=%v", len(claimed2), err)
		}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed2)

		if err := db.Db.First(&cfg, f.config.ID).Error; err != nil {
			t.Fatal(err)
		}
		if cfg.IsRunning || cfg.LastError == "" || cfg.LastSyncedAt != 1000 || cfg.LastSuccessSyncMode != models.EmbySyncModeFull || cfg.LastProcessedCount != 1 {
			t.Fatalf("partial enrich/library error falsely reported success: %+v", cfg)
		}
		if freshGood := readWebhookTest(t, recGood.ID); freshGood.Status != models.EmbyWebhookDone {
			t.Fatalf("healthy recGood should finish Done: %+v", freshGood)
		}
		if freshBad := readWebhookTest(t, recBadLib.ID); freshBad.Status != models.EmbyWebhookRetry || freshBad.Attempts != 1 || freshBad.ObservedAt == 0 {
			t.Fatalf("failed recBadLib mismatch: %+v", freshBad)
		}
	})

	t.Run("degraded_apply_stops_immediately_on_context_cancel", func(t *testing.T) {
		f := setupBatchMultiMovieFixture(t, []string{"101", "102"})
		recA, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		recB, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "102"))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", recB.ID).
			Update("reason", strings.Repeat("x", models.EmbyWebhookMaxStoredBytes-10)).Error; err != nil {
			t.Fatal(err)
		}
		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var canceled atomic.Bool
		// recA 在降级循环内提交完成并记录完成日志后立刻取消 ctx，验证 recB 迭代前立即退出。
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(webhookTestWriterFunc(func(p []byte) (int, error) {
			if strings.Contains(string(p), "101") && canceled.CompareAndSwap(false, true) {
				cancel()
			}
			return len(p), nil
		}), "", 0)}

		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(ctx, models.MediaServerEmby, claimed)

		if !canceled.Load() {
			t.Fatal("expected context cancellation during degraded loop")
		}
		if freshA := readWebhookTest(t, recA.ID); freshA.Status != models.EmbyWebhookDone {
			t.Fatalf("recA should have committed before cancel: %+v", freshA)
		}
		if freshB := readWebhookTest(t, recB.ID); freshB.Status != models.EmbyWebhookRunning || freshB.Attempts != 0 {
			t.Fatalf("recB should stay running without consuming attempts after ctx cancel: %+v", freshB)
		}
		var cfg models.MediaServerConfig
		if err := db.Db.First(&cfg, f.config.ID).Error; err != nil {
			t.Fatal(err)
		}
		if cfg.IsRunning || cfg.LastError == "" {
			t.Fatalf("sync run should record ctx cancel error on exit: %+v", cfg)
		}
	})
}

type webhookTestWriterFunc func([]byte) (int, error)

func (fn webhookTestWriterFunc) Write(p []byte) (int, error) {
	return fn(p)
}

func TestWebhookBatchSyncRejectsDuplicateItemIDFromServer(t *testing.T) {
	// 1. 单元测试 fetchedByID 组装函数：遇到同 ItemID 重复返回时标记冲突而不静默覆盖。
	fetched := map[string]embyclientrestgo.BaseItemDtoV2{}
	dups := map[string]bool{}
	recordFetchedEmbyItems(fetched, dups, []embyclientrestgo.BaseItemDtoV2{
		{Id: "101", Type: "Movie", Path: "/a.strm"},
		{Id: "101", Type: "Movie", Path: "/b.strm"},
		{Id: "102", Type: "Movie", Path: "/c.strm"},
	})
	if !dups["101"] || dups["102"] {
		t.Fatalf("expected duplicate flag only for 101, got %+v", dups)
	}
	if fetched["101"].Path != "/a.strm" || fetched["102"].Path != "/c.strm" {
		t.Fatalf("unexpected fetched map: %+v", fetched)
	}

	// 2. 端到端批处理：服务端对 101 返回重复条目时，101 明确失败且不连累同批健康的 102。
	f := setupBatchMultiMovieFixture(t, []string{"101", "102"})
	f.dupIDs["101"] = true

	recDup, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
	if err != nil {
		t.Fatal(err)
	}
	recOK, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "102"))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("claimed=%d err=%v", len(claimed), err)
	}
	worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
	worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

	freshDup := readWebhookTest(t, recDup.ID)
	if freshDup.Status != models.EmbyWebhookRetry || freshDup.Attempts != 1 || freshDup.ObservedAt == 0 ||
		(!strings.Contains(freshDup.Reason, models.ErrEmbyIdentityAmbiguous.Error()) && !strings.Contains(freshDup.Reason, "身份缺失或重复")) {
		t.Fatalf("duplicate ItemID must fail with identity conflict: %+v", freshDup)
	}
	freshOK := readWebhookTest(t, recOK.ID)
	if freshOK.Status != models.EmbyWebhookDone || freshOK.ObservationJSON == "" {
		t.Fatalf("healthy sibling item must succeed: %+v", freshOK)
	}
	countWebhookTest(t, &models.EmbyMediaItem{}, 1)
	var saved models.EmbyMediaItem
	if err := db.Db.First(&saved).Error; err != nil || saved.ItemId != "102" {
		t.Fatalf("expected only item 102 indexed, got %+v err=%v", saved, err)
	}
}

func TestWebhookBatchSyncBarrierAdmissionPreservesHealthyGroupWithoutMaskingExternalConflict(t *testing.T) {
	t.Run("own_barrier_admission_advances_revision_for_healthy_group", func(t *testing.T) {
		f := setupBatchMultiMovieFixture(t, []string{"101", "102"})
		snap101 := EmbyItemSnapshot{
			Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "101", Type: "Movie", Path: f.files["101"].LocalFilePath, PickCode: f.files["101"].V115PickCode},
			Sources:         []models.EmbySnapshotSource{{ID: "src-101", ItemID: "101", Path: "http://qms/stream?pickcode=pc-101", PickCode: f.files["101"].V115PickCode}},
			MembersComplete: true,
		}
		if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{snap101}); err != nil {
			t.Fatal(err)
		}
		// 仅对 101 登记删除屏障，同时把删除记录标记为已完成以免干扰同步批量领取。
		delRec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.deleted", "101"))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", delRec.ID).Update("status", models.EmbyWebhookDone).Error; err != nil {
			t.Fatal(err)
		}

		recBarrier, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		recHealthy, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "102"))
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		// 101 屏障应已解除并按规范丢弃准入前读取进入无惩罚 stale 重试；102 无屏障健康组必须本批直接成功！
		var state101 models.EmbyItemState
		if err := db.Db.Where("media_server_type = ? AND item_id = ?", models.MediaServerEmby, "101").First(&state101).Error; err != nil {
			t.Fatal(err)
		}
		if state101.Deleted {
			t.Fatal("item 101 deletion barrier should have been admitted")
		}
		freshBarrier := readWebhookTest(t, recBarrier.ID)
		if freshBarrier.Status != models.EmbyWebhookRetry || freshBarrier.Attempts != 0 || freshBarrier.ObservedAt != 0 || !strings.Contains(freshBarrier.Reason, models.ErrEmbySnapshotStale.Error()) {
			t.Fatalf("barrier record should retry stale without attempt/observed penalty: %+v", freshBarrier)
		}
		freshHealthy := readWebhookTest(t, recHealthy.ID)
		if freshHealthy.Status != models.EmbyWebhookDone || freshHealthy.ObservationJSON == "" {
			t.Fatalf("healthy sibling group 102 was falsely staled by own batch barrier admission: %+v", freshHealthy)
		}
		var item102 models.EmbyMediaItem
		if err := db.Db.Where("media_server_type = ? AND item_id = ?", models.MediaServerEmby, "102").First(&item102).Error; err != nil {
			t.Fatalf("healthy item 102 not indexed: %v", err)
		}
	})

	t.Run("external_concurrent_revision_still_triggers_stale_for_healthy_group", func(t *testing.T) {
		f := setupBatchMultiMovieFixture(t, []string{"101", "102", "103"})
		snap101 := EmbyItemSnapshot{
			Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "101", Type: "Movie", Path: f.files["101"].LocalFilePath, PickCode: f.files["101"].V115PickCode},
			Sources:         []models.EmbySnapshotSource{{ID: "src-101", ItemID: "101", Path: "http://qms/stream?pickcode=pc-101", PickCode: f.files["101"].V115PickCode}},
			MembersComplete: true,
		}
		if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{snap101}); err != nil {
			t.Fatal(err)
		}
		delRec, err := SaveEmbyWebhook(t.Context(), f.envelope("library.deleted", "101"))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", delRec.ID).Update("status", models.EmbyWebhookDone).Error; err != nil {
			t.Fatal(err)
		}

		// 模拟外部并发写者在 BeginEmbyIndexReadContext 之后、Admit* 之前登记一条无关删除，推进 revision。
		var injected atomic.Bool
		f.onItemsCall = func() {
			if injected.CompareAndSwap(false, true) {
				extRec, err := SaveEmbyWebhook(context.Background(), f.envelope("library.deleted", "103"))
				if err == nil {
					_ = db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", extRec.ID).Update("status", models.EmbyWebhookDone).Error
				}
			}
		}

		recBarrier, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		recHealthy, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "102"))
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		var state101 models.EmbyItemState
		if err := db.Db.Where("media_server_type = ? AND item_id = ?", models.MediaServerEmby, "101").First(&state101).Error; err != nil {
			t.Fatal(err)
		}
		if !state101.Deleted {
			t.Fatal("external concurrent revision should prevent admitting 101 under stale token")
		}
		freshBarrier := readWebhookTest(t, recBarrier.ID)
		freshHealthy := readWebhookTest(t, recHealthy.ID)
		if freshBarrier.Status != models.EmbyWebhookRetry || freshBarrier.Attempts != 0 || freshBarrier.ObservedAt != 0 || !strings.Contains(freshBarrier.Reason, models.ErrEmbySnapshotStale.Error()) {
			t.Fatalf("barrier record should stale retry: %+v", freshBarrier)
		}
		if freshHealthy.Status != models.EmbyWebhookRetry || freshHealthy.Attempts != 0 || freshHealthy.ObservedAt != 0 || !strings.Contains(freshHealthy.Reason, models.ErrEmbySnapshotStale.Error()) {
			t.Fatalf("healthy group must still stale retry on external concurrent revision: %+v", freshHealthy)
		}
		var count102 int64
		if err := db.Db.Model(&models.EmbyMediaItem{}).Where("item_id = ?", "102").Count(&count102).Error; err != nil || count102 != 0 {
			t.Fatalf("item 102 should not commit under external concurrent revision: count=%d err=%v", count102, err)
		}
	})
}

func TestWebhookBatchSyncApplyItemErrorMarksUnobservedAsObserved(t *testing.T) {
	t.Run("multi_group_degraded_too_large_demotes_from_priority_0", func(t *testing.T) {
		f := setupBatchMultiMovieFixture(t, []string{"101", "102"})
		recGood, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		recHuge, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "102"))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", recHuge.ID).
			Update("reason", strings.Repeat("x", models.EmbyWebhookMaxStoredBytes-10)).Error; err != nil {
			t.Fatal(err)
		}

		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		freshGood := readWebhookTest(t, recGood.ID)
		if freshGood.Status != models.EmbyWebhookDone || freshGood.ObservationJSON == "" {
			t.Fatalf("healthy sibling record did not commit via degraded path: %+v", freshGood)
		}
		freshHuge := readWebhookTest(t, recHuge.ID)
		if freshHuge.Status != models.EmbyWebhookRetry || freshHuge.Attempts != 1 || freshHuge.ObservedAt == 0 || freshHuge.ObservationJSON != "" || !strings.Contains(freshHuge.Reason, ErrEmbyWebhookTooLarge.Error()) {
			t.Fatalf("too-large record must mark observed_at to avoid pinning Priority-0: %+v", freshHuge)
		}
	})

	t.Run("single_group_chunk_too_large_demotes_from_priority_0", func(t *testing.T) {
		f := setupBatchMultiMovieFixture(t, []string{"101"})
		recHuge, err := SaveEmbyWebhook(t.Context(), f.envelope("library.new", "101"))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.EmbyWebhookRecord{}).Where("id = ?", recHuge.ID).
			Update("reason", strings.Repeat("x", models.EmbyWebhookMaxStoredBytes-10)).Error; err != nil {
			t.Fatal(err)
		}

		claimed, err := ClaimEmbyWebhooks(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000, webhookSyncClaimBatchLimit)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claimed=%d err=%v", len(claimed), err)
		}
		worker := &webhookWorker{verify: verifyEmbyDeletion, provider: NewDeleteProvider}
		worker.processBatch(t.Context(), models.MediaServerEmby, claimed)

		freshHuge := readWebhookTest(t, recHuge.ID)
		if freshHuge.Status != models.EmbyWebhookRetry || freshHuge.Attempts != 1 || freshHuge.ObservedAt == 0 || freshHuge.ObservationJSON != "" || !strings.Contains(freshHuge.Reason, ErrEmbyWebhookTooLarge.Error()) {
			t.Fatalf("single-chunk too-large record must mark observed_at to avoid pinning Priority-0: %+v", freshHuge)
		}
	})
}
