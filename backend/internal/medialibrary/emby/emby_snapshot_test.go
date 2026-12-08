package emby

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func setupEmbySnapshotModelTest(t *testing.T) (*models.MediaServerConfig, EmbyIndexToken, models.SyncFile) {
	t.Helper()
	setupEmbyMediaTestDB(t)
	if err := models.MigrateEmbyDeletionSchema(db.Db); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrarySyncPath{}, &models.SyncFile{}, &models.SyncPath{}, &models.Account{}, &models.SyncRootEvidence{}); err != nil {
		t.Fatal(err)
	}
	config := &models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: "http://emby.invalid", APIKey: "test-key", SyncEnabled: true}
	if err := db.Db.Create(config).Error; err != nil {
		t.Fatal(err)
	}
	account := models.Account{SourceType: models.SourceType115, UserId: "owner"}
	if err := db.Db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	root := models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, LocalPath: testfs.LocalPath("/strm"), RemotePath: "/movies", BaseCid: "root"}
	if err := db.Db.Create(&root).Error; err != nil {
		t.Fatal(err)
	}
	file := models.SyncFile{SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: root.ID, FileId: "f1", V115PickCode: "p1", RemoteDirPath: "/movies", LocalFilePath: filepath.Join(root.GetFullLocalPath(), "movie.strm"), FileName: "movie.mkv", FileSize: 100, ContentSHA1: "sha1", ModifiedAt: 123, IsVideo: true}
	if err := db.Db.Create(&file).Error; err != nil {
		t.Fatal(err)
	}
	token, err := BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	return config, token, file
}

func snapshotForFile(file models.SyncFile) EmbyItemSnapshot {
	code := file.V115PickCode
	if code == "" {
		code = file.RemoteObjectId
	}
	return EmbyItemSnapshot{Item: models.EmbyMediaItem{ItemId: "101", Type: "Movie", Path: file.LocalFilePath, LibraryId: "lib", PickCode: code, MediaSourcePath: "http://qms/stream?pickcode=" + code}, Sources: []models.EmbySnapshotSource{{ID: "source-101", ItemID: "101", Path: "http://qms/stream?pickcode=" + code, PickCode: code}}, LibraryName: "电影", MembersComplete: true}
}

func TestEmbyIndexPreparationFailureKeepsOnlyValidatedOwnership(t *testing.T) {
	config, _, _ := setupEmbySnapshotModelTest(t)
	if err := db.Db.Model(config).Updates(map[string]any{"sync_enabled": false, "is_running": true}).Error; err != nil {
		t.Fatal(err)
	}
	for _, serverID := range []string{"", "server-a"} {
		t.Run(serverID, func(t *testing.T) {
			token, err := BeginEmbyIndexRead(serverID, config)
			if err == nil || token != (EmbyIndexToken{MediaServerType: models.MediaServerEmby}) {
				t.Fatalf("failed preparation returned commit authority: token=%+v err=%v", token, err)
			}
		})
	}
	for _, kind := range []models.MediaServerType{"", "invalid"} {
		if err := FinishEmbyIndexSyncRun(EmbyIndexToken{MediaServerType: kind}, models.EmbySyncModeFull, 0, 100, 100, errors.New("preparation failed")); err == nil {
			t.Fatalf("invalid ownership %q accepted", kind)
		}
	}
	var after models.MediaServerConfig
	if err := db.Db.First(&after).Error; err != nil || !after.IsRunning || after.LastError != "" {
		t.Fatalf("invalid finish changed runtime: %+v err=%v", after, err)
	}
}

func TestEmbySnapshotZeroValuesReplaceLinksAndPreserveHistory(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	snapshot := snapshotForFile(file)
	snapshot.Item.SeasonId = "season"
	snapshot.Item.IndexNumber = 9
	snapshot.Item.IsFolder = true
	snapshot.Item.LastSeenSyncRun = "full-1"
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var before models.EmbyMediaItem
	db.Db.First(&before)
	snapshot.Item.SeasonId = ""
	snapshot.Item.IndexNumber = 0
	snapshot.Item.IsFolder = false
	snapshot.Item.LastSeenSyncRun = ""
	snapshot.Item.PickCode = ""
	snapshot.Item.MediaSourcePath = "/local/movie.mkv"
	snapshot.Sources = []models.EmbySnapshotSource{{Path: "/local/movie.mkv"}}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var after models.EmbyMediaItem
	db.Db.First(&after)
	if after.SeasonId != "" || after.IndexNumber != 0 || after.IsFolder || after.PickCode != "" {
		t.Fatalf("zero values retained: %+v", after)
	}
	if after.CreatedAt != before.CreatedAt || after.LastSeenSyncRun != "full-1" {
		t.Fatal("local metadata cleared")
	}
	var count int64
	db.Db.Model(&models.EmbyMediaSyncFile{}).Count(&count)
	if count != 0 {
		t.Fatalf("stale links=%d", count)
	}
	var evidence models.EmbyItemEvidence
	if err := db.Db.First(&evidence, before.SnapshotID).Error; err != nil {
		t.Fatal("old evidence erased", err)
	}
	var frozen []models.EmbyFrozenFile
	if err := json.Unmarshal([]byte(evidence.FilesJSON), &frozen); err != nil {
		t.Fatal(err)
	}
	if len(frozen) != 1 || frozen[0].Reason != "" || frozen[0].FileID != "f1" {
		t.Fatalf("invalid history %+v", frozen)
	}
}

func TestEmbySnapshotWriteFailureRollsBackWholeGroup(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	initial := snapshotForFile(file)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{initial}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Create().Before("gorm:create").Register("test:fail_emby_link", func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_item_sync_files" {
			tx.AddError(errors.New("injected link failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Create().Remove("test:fail_emby_link") })
	next := snapshotForFile(file)
	next.Item.Name = "must rollback"
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{next}); err == nil {
		t.Fatal("expected failure")
	}
	var item models.EmbyMediaItem
	db.Db.First(&item)
	if item.Name != "" {
		t.Fatal("item partially updated")
	}
	var count int64
	db.Db.Model(&models.EmbyMediaSyncFile{}).Count(&count)
	if count != 1 {
		t.Fatal("old link lost")
	}
	db.Db.Model(&models.EmbyItemEvidence{}).Count(&count)
	if count != 1 {
		t.Fatal("failed snapshot history survived")
	}
}

func TestEmbySnapshotDeletionBarrierAndAdmission(t *testing.T) {
	config, old, file := setupEmbySnapshotModelTest(t)
	snapshot := snapshotForFile(file)
	if err := ApplyEmbySnapshots(old, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var revision int64
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		var err error
		revision, err = RegisterEmbyDeletionTx(tx, models.MediaServerEmby, "server-a", []string{"101", "202"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(old, []EmbyItemSnapshot{snapshot}); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatalf("old query admitted: %v", err)
	}
	fresh, err := BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(fresh, []EmbyItemSnapshot{snapshot}); !errors.Is(err, ErrEmbyItemDeleted) {
		t.Fatalf("tombstone ignored: %v", err)
	}
	if err := CleanupEmbyLibrarySnapshot(old, "lib", "new-full"); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatal("stale cleanup admitted", err)
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		return AdmitEmbyItemGenerationTx(tx, models.MediaServerEmby, "server-a", "101", revision)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(old, []EmbyItemSnapshot{snapshot}); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatal("old query after admission admitted", err)
	}
	newest, err := BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(newest, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	snapshot.Item.ItemId = "202"
	snapshot.Sources = nil
	if err := ApplyEmbySnapshots(newest, []EmbyItemSnapshot{snapshot}); !errors.Is(err, ErrEmbyItemDeleted) {
		t.Fatal("unknown item barrier lost", err)
	}
	if err := CleanupEmbyLibrarySnapshot(newest, "lib", "new-full"); err != nil {
		t.Fatal(err)
	}
	var count int64
	db.Db.Model(&models.EmbyMediaItem{}).Count(&count)
	if count != 0 {
		t.Fatal("current index not cleaned")
	}
	db.Db.Model(&models.EmbyItemEvidence{}).Count(&count)
	if count == 0 {
		t.Fatal("cleanup erased history")
	}
}

func TestEmbySnapshotAmbiguousPickCodePreservesOldLinks(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	snapshot := snapshotForFile(file)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	duplicate := file
	duplicate.BaseModel = models.BaseModel{}
	duplicate.AccountId = 999
	duplicate.FileId = "other"
	if err := db.Db.Create(&duplicate).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); !errors.Is(err, ErrEmbyIdentityAmbiguous) {
		t.Fatal("ambiguous matched", err)
	}
	var count int64
	db.Db.Model(&models.EmbyMediaSyncFile{}).Count(&count)
	if count != 1 {
		t.Fatal("old link removed")
	}
}

func TestEmbySnapshotMembershipSurvivesVideoQueryThenDetaches(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	parent := snapshotForFile(file)
	parent.Item.PartCount = 2
	child := snapshotForFile(file)
	child.Item.ItemId = "102"
	child.Item.Type = "Video"
	child.Item.PartOfItemID = "101"
	child.Sources[0].ItemID = "102"
	child.MembersComplete = false
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent, child}); err != nil {
		t.Fatal(err)
	}
	child.Item.PartOfItemID = ""
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{child}); err != nil {
		t.Fatal(err)
	}
	var item models.EmbyMediaItem
	db.Db.Where("item_id = ?", "102").First(&item)
	if item.PartOfItemID != "101" {
		t.Fatal("independent Video query lost parent")
	}
	parent.Item.PartCount = 1
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent}); err != nil {
		t.Fatal(err)
	}
	db.Db.Where("item_id = ?", "102").First(&item)
	if item.PartOfItemID != "" {
		t.Fatal("complete parent did not detach obsolete child")
	}
}

func TestEmbySnapshotEvidenceRedactsReplayCredentials(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	snapshot := snapshotForFile(file)
	secretURL := "https://user:password@qms/stream?pickcode=p1&token=secret-token&sign=secret-sign#secret-fragment"
	snapshot.Item.MediaSourcePath = secretURL
	snapshot.Sources[0].Path = secretURL
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var evidence models.EmbyItemEvidence
	db.Db.First(&evidence)
	for _, secret := range []string{"password", "secret-token", "secret-sign", "secret-fragment"} {
		if strings.Contains(evidence.ItemJSON+evidence.SourcesJSON+evidence.FilesJSON, secret) {
			t.Fatal("credential saved in historical evidence")
		}
	}
}

func TestEmbySnapshotFinishChecksTokenEvenWithoutItems(t *testing.T) {
	config, token, _ := setupEmbySnapshotModelTest(t)
	if err := db.Db.Model(config).Updates(map[string]any{"last_saved_cursor_at": 100, "last_full_sync_at": 50}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		_, err := RegisterEmbyDeletionTx(tx, models.MediaServerEmby, "server-a", []string{"101"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := FinishEmbyIndexSyncRun(token, models.EmbySyncModeIncremental, 0, 200, 150, nil); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatal("zero-item stale run advanced", err)
	}
	var fresh models.MediaServerConfig
	db.Db.First(&fresh)
	if fresh.LastSavedCursorAt != 100 || fresh.LastFullSyncAt != 50 || fresh.LastError == "" {
		t.Fatalf("bad finished state %+v", fresh)
	}
}

func TestEmbySnapshotFinishAdvancesSuccessfulCursorMonotonically(t *testing.T) {
	config, token, _ := setupEmbySnapshotModelTest(t)
	for _, test := range []struct {
		name          string
		mode          string
		initialCursor any
		cursor        int64
		runErr        error
		wantCursor    int64
	}{
		{name: "full initializes NULL", mode: models.EmbySyncModeFull, initialCursor: nil, cursor: 100, wantCursor: 100},
		{name: "incremental does not move backward", mode: models.EmbySyncModeIncremental, initialCursor: int64(100), cursor: 80, wantCursor: 100},
		{name: "full does not move backward", mode: models.EmbySyncModeFull, initialCursor: int64(100), cursor: 90, wantCursor: 100},
		{name: "failed full does not advance", mode: models.EmbySyncModeFull, initialCursor: int64(100), cursor: 200, runErr: errors.New("scan failed"), wantCursor: 100},
		{name: "failed incremental does not advance", mode: models.EmbySyncModeIncremental, initialCursor: int64(100), cursor: 200, runErr: errors.New("scan failed"), wantCursor: 100},
		{name: "incremental advances", mode: models.EmbySyncModeIncremental, initialCursor: int64(100), cursor: 150, wantCursor: 150},
		{name: "webhook does not own cursor", mode: models.EmbySyncModeWebhook, initialCursor: int64(150), cursor: 300, wantCursor: 150},
		{name: "zero cursor leaves watermark", mode: models.EmbySyncModeFull, initialCursor: int64(150), wantCursor: 150},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := db.Db.Model(config).UpdateColumn("last_saved_cursor_at", test.initialCursor).Error; err != nil {
				t.Fatal(err)
			}
			var before models.MediaServerConfig
			if err := db.Db.First(&before, config.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := FinishEmbyIndexSyncRun(token, test.mode, 0, before.LastSyncedAt+1, test.cursor, test.runErr); err != nil {
				t.Fatal(err)
			}
			var after models.MediaServerConfig
			if err := db.Db.First(&after, config.ID).Error; err != nil {
				t.Fatal(err)
			}
			if after.LastSavedCursorAt != test.wantCursor || (after.LastError != "") != (test.runErr != nil) {
				t.Fatalf("unexpected cursor/error: cursor=%d error=%q", after.LastSavedCursorAt, after.LastError)
			}
			if test.runErr != nil && (after.LastSyncedAt != before.LastSyncedAt || after.LastFullSyncAt != before.LastFullSyncAt || after.LastIncrementalSyncAt != before.LastIncrementalSyncAt) {
				t.Fatal("failed run advanced success watermarks")
			}
		})
	}
}

func TestEmbySnapshotGroupsRollbackAndBound(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	first, second := snapshotForFile(file), snapshotForFile(file)
	second.Item.ItemId, second.Sources[0].ItemID = "102", "102"
	testEmbySnapshotGroupsRollbackAndBound(t, token, first, second)
}

func testEmbySnapshotGroupsRollbackAndBound(t *testing.T, token EmbyIndexToken, first, second EmbyItemSnapshot) {
	t.Helper()
	groups := [][]EmbyItemSnapshot{{first}, {second}}
	if err := ApplyEmbySnapshotGroupsContext(t.Context(), token, groups, false); err != nil {
		t.Fatal(err)
	}
	before := readEmbyMembershipTables(t)
	for i := range groups {
		groups[i][0].Item.Name = "must rollback"
	}
	injected := errors.New("second group membership failed")
	const callback = "test:batch_membership_failure"
	if err := db.Db.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_item_memberships" {
			if row, ok := tx.Statement.Dest.(*models.EmbyItemMembership); ok && row.ItemID == second.Item.ItemId {
				tx.AddError(injected)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Create().Remove(callback)
	if err := ApplyEmbySnapshotGroupsContext(t.Context(), token, groups, false); !errors.Is(err, injected) {
		t.Fatalf("second group failure ignored: %v", err)
	}
	if after := readEmbyMembershipTables(t); !reflect.DeepEqual(before, after) {
		t.Fatal("later group failure partially committed earlier group")
	}
	if err := ApplyEmbySnapshotGroupsContext(t.Context(), token, make([][]EmbyItemSnapshot, 5), false); err == nil {
		t.Fatal("oversized snapshot batch accepted")
	}
	if after := readEmbyMembershipTables(t); !reflect.DeepEqual(before, after) {
		t.Fatal("oversized batch changed snapshot data")
	}
}

func TestEmbySnapshotGroupsKeepSeparateMemberSets(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	first, firstPart := snapshotForFile(file), snapshotForFile(file)
	firstPart.Item.ItemId, firstPart.Item.Type, firstPart.Item.PartOfItemID = "102", "Video", "101"
	firstPart.Sources[0].ItemID, firstPart.MembersComplete = "102", false
	second, secondPart := snapshotForFile(file), snapshotForFile(file)
	second.Item.ItemId, second.Sources[0].ItemID = "201", "201"
	secondPart.Item.ItemId, secondPart.Item.Type, secondPart.Item.PartOfItemID = "202", "Video", "201"
	secondPart.Sources[0].ItemID, secondPart.MembersComplete = "202", false
	if err := ApplyEmbySnapshotGroupsContext(t.Context(), token, [][]EmbyItemSnapshot{{first, firstPart}, {second, secondPart}}, false); err != nil {
		t.Fatal(err)
	}
	var original models.EmbyItemEvidence
	if err := db.Db.Where("item_id = ?", "102").First(&original).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshotGroupsContext(t.Context(), token, [][]EmbyItemSnapshot{{first}, {second, secondPart}}, false); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ id, parent string }{{"102", ""}, {"202", "201"}} {
		var item models.EmbyMediaItem
		var state models.EmbyItemState
		var member models.EmbyItemMembership
		var links []models.EmbyMediaSyncFile
		for _, row := range []any{&item, &state, &member} {
			if err := db.Db.Where("item_id = ?", test.id).First(row).Error; err != nil {
				t.Fatal(err)
			}
		}
		if item.PartOfItemID != test.parent || member.PartOfItemID != test.parent || state.SnapshotID != item.SnapshotID || member.SnapshotID != item.SnapshotID {
			t.Fatalf("group membership diverged: item=%+v state=%+v membership=%+v", item, state, member)
		}
		if err := db.Db.Where("item_id = ?", item.ItemId).Find(&links).Error; err != nil {
			t.Fatal(err)
		}
		if len(links) != 1 || links[0].SnapshotID != item.SnapshotID {
			t.Fatalf("group links lost or stale: %+v", links)
		}
		if test.parent == "" {
			var detached models.EmbyItemEvidence
			if err := db.Db.First(&detached, item.SnapshotID).Error; err != nil {
				t.Fatal(err)
			}
			if detached.ID == original.ID || detached.FilesJSON != original.FilesJSON || detached.SidecarsJSON != original.SidecarsJSON {
				t.Fatal("detach did not preserve the original physical evidence")
			}
		}
	}
}

func TestEmbySnapshotDetachKeepsOldFileGeneration(t *testing.T) {
	for _, relation := range []string{"part", "version"} {
		t.Run(relation, func(t *testing.T) {
			testEmbySnapshotDetachKeepsOldFileGeneration(t, relation)
		})
	}
}

func testEmbySnapshotDetachKeepsOldFileGeneration(t *testing.T, relation string) {
	t.Helper()
	_, token, file := setupEmbySnapshotModelTest(t)
	parent := snapshotForFile(file)
	parent.Item.PartCount = 2
	child := snapshotForFile(file)
	child.Item.ItemId = "102"
	child.Item.Type = "Video"
	if relation == "part" {
		child.Item.PartOfItemID = "101"
	} else {
		child.Item.VersionOfItemID = "101"
	}
	child.Sources[0].ItemID = "102"
	child.MembersComplete = false
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent, child}); err != nil {
		t.Fatal(err)
	}
	var beforeState models.EmbyItemState
	if err := db.Db.Where("item_id = ?", "102").First(&beforeState).Error; err != nil {
		t.Fatal(err)
	}
	var beforeEvidence models.EmbyItemEvidence
	if err := db.Db.First(&beforeEvidence, beforeState.SnapshotID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&file).Updates(map[string]any{"file_id": "new-file", "content_sha1": "new-sha"}).Error; err != nil {
		t.Fatal(err)
	}
	parent.Item.PartCount = 1
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent}); err != nil {
		t.Fatal(err)
	}
	var current models.EmbyMediaItem
	if err := db.Db.Where("item_id = ?", "102").First(&current).Error; err != nil {
		t.Fatal(err)
	}
	if current.PartOfItemID != "" || current.VersionOfItemID != "" || current.Generation != beforeState.Generation || current.SnapshotID == beforeState.SnapshotID {
		t.Fatalf("membership changed physical generation: %+v", current)
	}
	var evidence models.EmbyItemEvidence
	if err := db.Db.First(&evidence, current.SnapshotID).Error; err != nil {
		t.Fatal(err)
	}
	if evidence.FilesJSON != beforeEvidence.FilesJSON || evidence.SourcesJSON != beforeEvidence.SourcesJSON || evidence.SidecarsJSON != beforeEvidence.SidecarsJSON || evidence.Generation != beforeEvidence.Generation || evidence.CreatedAt != beforeEvidence.CreatedAt {
		t.Fatal("detaching replaced the original observation")
	}
	var original models.EmbyItemEvidence
	if err := db.Db.First(&original, beforeEvidence.ID).Error; err != nil || original != beforeEvidence {
		t.Fatalf("detaching rewrote immutable evidence: %v", err)
	}
	var frozen []models.EmbyFrozenFile
	if err := json.Unmarshal([]byte(evidence.FilesJSON), &frozen); err != nil {
		t.Fatal(err)
	}
	if len(frozen) != 1 || frozen[0].FileID != "f1" || frozen[0].SHA1 != "sha1" {
		t.Fatalf("detaching reobserved current file: %+v", frozen)
	}
}

func TestEmbySnapshotDetachRejectsUnsupportedMetadata(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "legacy_empty_array", raw: `[]`},
		{name: "legacy_file_array", raw: `[{"file_id":"sidecar-1"}]`},
		{name: "malformed", raw: `{`},
		{name: "unsupported_version", raw: `{"version":1,"exclusive_files":[],"scoped_files":[],"directory_scopes":[]}`},
	} {
		for _, relation := range []string{"part", "version"} {
			t.Run(tc.name+"/"+relation, func(t *testing.T) {
				_, token, file := setupEmbySnapshotModelTest(t)
				parent := snapshotForFile(file)
				parent.Item.PartCount = 2
				child := snapshotForFile(file)
				child.Item.ItemId, child.Item.Type = "102", "Video"
				child.Sources[0].ItemID = "102"
				child.MembersComplete = false
				if relation == "part" {
					child.Item.PartOfItemID = "101"
				} else {
					child.Item.VersionOfItemID = "101"
				}
				if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent, child}); err != nil {
					t.Fatal(err)
				}
				if err := db.Db.Model(&models.EmbyItemEvidence{}).Where("item_id = ?", "102").Update("sidecars_json", tc.raw).Error; err != nil {
					t.Fatal(err)
				}
				type snapshotState struct {
					Items    []models.EmbyMediaItem
					States   []models.EmbyItemState
					Evidence []models.EmbyItemEvidence
					Links    []models.EmbyMediaSyncFile
				}
				load := func() snapshotState {
					t.Helper()
					var saved snapshotState
					for _, rows := range []any{&saved.Items, &saved.States, &saved.Evidence, &saved.Links} {
						if err := db.Db.Order("id").Find(rows).Error; err != nil {
							t.Fatal(err)
						}
					}
					return saved
				}
				before := load()
				parent.Item.PartCount = 1
				if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent}); err == nil {
					t.Fatal("detaching copied unsupported metadata into a new snapshot")
				}
				if after := load(); !reflect.DeepEqual(before, after) {
					t.Fatal("rejected membership change did not roll back index, links, state and immutable evidence")
				}
			})
		}
	}
}

func TestEmbySnapshotFinishRedactsTransportCredentials(t *testing.T) {
	_, token, _ := setupEmbySnapshotModelTest(t)
	failure := errors.New(`Get "https://user:password@emby.invalid/emby/Items?api_key=secret-key&token=secret-token": dial refused`)
	if err := FinishEmbyIndexSyncRun(token, models.EmbySyncModeFull, 0, 200, 0, failure); err != nil {
		t.Fatal(err)
	}
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby}
	db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&config)
	for _, secret := range []string{"password", "secret-key", "secret-token"} {
		if strings.Contains(config.LastError, secret) {
			t.Fatal("persisted replay credential")
		}
	}
}

func TestEmbySnapshotLibrarySelectionDoesNotChangeServerEvidenceIdentity(t *testing.T) {
	config, before, file := setupEmbySnapshotModelTest(t)
	if err := ApplyEmbySnapshots(before, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	config.SyncAllLibraries = false
	config.SelectedLibraries = `["other-library"]`
	if err := db.Db.Model(config).Select("sync_all_libraries", "selected_libraries").Updates(config).Error; err != nil {
		t.Fatal(err)
	}
	after, err := BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	if before.ConfigKey == after.ConfigKey || before.ServerConfigKey != after.ServerConfigKey {
		t.Fatal("sync selection became deletion authorization")
	}
	var evidence models.EmbyItemEvidence
	db.Db.First(&evidence)
	if evidence.ServerConfigKey != after.ServerConfigKey {
		t.Fatal("old evidence lost same-server identity")
	}
}

func TestEmbySnapshotGUIDBindingsAndCleanup(t *testing.T) {
	_, token, file := setupEmbySnapshotModelTest(t)
	testEmbySnapshotGUIDBindingsAndCleanup(t, token, snapshotForFile(file))
}

func testEmbySnapshotGUIDBindingsAndCleanup(t *testing.T, token EmbyIndexToken, template EmbyItemSnapshot) {
	t.Helper()
	ids := []string{
		"00000000000000000000000000000001", "aaaaaaaa111122223333444444444442",
		"aaaaaaaa111122223333444444444443", "aaaaaaaa111122223333444444444444",
	}
	var snapshots []EmbyItemSnapshot
	for i, id := range ids {
		snapshot := template
		snapshot.Item.BaseModel = models.BaseModel{}
		snapshot.Item.ItemId, snapshot.Item.ItemIdInt, snapshot.Item.SnapshotID = id, 0, 0
		snapshot.Item.LastSeenSyncRun = "old-run"
		if i == 2 {
			snapshot.Item.LastSeenSyncRun = "current-run"
		}
		if i == 3 {
			snapshot.Item.LibraryId = "other-library"
		}
		snapshot.Sources = append([]models.EmbySnapshotSource(nil), template.Sources...)
		for j := range snapshot.Sources {
			snapshot.Sources[j].ItemID, snapshot.Sources[j].ID = id, "source-"+id
		}
		snapshots = append(snapshots, snapshot)
	}
	for range 2 {
		if err := ApplyEmbySnapshots(token, snapshots); err != nil {
			t.Fatal(err)
		}
	}
	var media []models.EmbyMediaItem
	if err := db.Db.Where("item_id IN ?", ids).Find(&media).Error; err != nil || len(media) != len(ids) {
		t.Fatalf("GUID media was not persisted: %+v %v", media, err)
	}
	for _, item := range media {
		if item.ItemIdInt != 0 {
			t.Fatalf("GUID %s was interpreted as numeric ID %d", item.ItemId, item.ItemIdInt)
		}
	}
	var before []models.EmbyItemEvidence
	if err := db.Db.Where("item_id IN ?", ids).Order("item_id").Find(&before).Error; err != nil || len(before) != len(ids) {
		t.Fatalf("GUID resync did not reuse evidence: %d %v", len(before), err)
	}
	var links []models.EmbyMediaSyncFile
	if err := db.Db.Where("item_id IN ?", ids).Order("item_id").Find(&links).Error; err != nil || len(links) != len(ids) {
		t.Fatalf("GUID identities shared or duplicated links: %+v %v", links, err)
	}
	for i, link := range links {
		if link.EmbyItemId != ids[i] || link.SyncFileId == 0 || link.SnapshotID != before[i].ID {
			t.Fatalf("wrong GUID binding: %+v", link)
		}
	}
	if err := models.RebuildEmbyItemMembership(db.Db); err != nil {
		t.Fatal(err)
	}
	var memberships int64
	if err := db.Db.Model(&models.EmbyItemMembership{}).Where("item_id IN ?", ids).Count(&memberships).Error; err != nil || memberships != int64(len(ids)) {
		t.Fatalf("GUID membership rebuild = %d: %v", memberships, err)
	}
	if input, err := CaptureEmbyDeletionTx(db.Db, token.MediaServerType, token.ServerID, ids[1], "Movie"); err != nil || len(input.Owners) != 1 || input.Owners[0].Item.ItemId != ids[1] {
		t.Fatalf("valid GUID ownership was not retained: %+v %v", input, err)
	}
	if err := CleanupEmbyLibrarySnapshot(token, template.Item.LibraryId, "current-run"); err != nil {
		t.Fatal(err)
	}
	for _, model := range []any{&models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}} {
		column := "item_id"
		var remaining []string
		if err := db.Db.Model(model).Where(column+" IN ?", ids).Order(column).Pluck(column, &remaining).Error; err != nil || !reflect.DeepEqual(remaining, ids[2:]) {
			t.Fatalf("%T cleanup changed current run/other library: %v %v", model, remaining, err)
		}
	}
	var after []models.EmbyItemEvidence
	if err := db.Db.Where("item_id IN ?", ids).Order("item_id").Find(&after).Error; err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("cleanup rewrote GUID history: %v", err)
	}
	for _, model := range []any{&models.EmbyItemState{}, &models.EmbyItemMembership{}} {
		var count int64
		if err := db.Db.Model(model).Where("item_id IN ?", ids).Count(&count).Error; err != nil || count != int64(len(ids)) {
			t.Fatalf("%T history count = %d: %v", model, count, err)
		}
	}
	var files int64
	if err := db.Db.Model(&models.SyncFile{}).Count(&files).Error; err != nil || files == 0 {
		t.Fatalf("index cleanup deleted source files: %v", err)
	}
}
