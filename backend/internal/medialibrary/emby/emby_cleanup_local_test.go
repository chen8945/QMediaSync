package emby

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func localEpisodeSnapshot(file models.SyncFile) (EmbyItemSnapshot, []models.EmbyMediaDirectory) {
	snapshot := snapshotForFile(file)
	snapshot.Item.Type, snapshot.Item.SeriesId, snapshot.Item.SeasonId, snapshot.Item.ParentIndexNumber = "Episode", "201", "202", 1
	season := 1
	return snapshot, []models.EmbyMediaDirectory{
		{ItemID: "201", MediaType: "Series", LocalPath: testfs.LocalPath("/strm/movies/Show")},
		{ItemID: "202", MediaType: "Season", LocalPath: testfs.LocalPath("/strm/movies/Show/Season 1"), SeasonNumber: &season},
	}
}

func forbidEmbyObservationHTTP(t *testing.T) *int {
	t.Helper()
	reads := 0
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: baiduUploadTransport(func(w http.ResponseWriter, r *http.Request) {
		reads++
		t.Errorf("普通 Emby 观察不得访问网盘：%s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected cloud access", http.StatusBadRequest)
	})}
	return &reads
}

func TestEmbyLocalDirectoryColdEvidenceRepeatsWithoutHTTP(t *testing.T) {
	token, file, _ := setupEmbyDirectoryObservation(t)
	reads := forbidEmbyObservationHTTP(t)
	snapshot, roles := localEpisodeSnapshot(file)
	for range 2 {
		collector := EmbyDirectoryEvidenceCollector{}
		if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
			t.Fatal(err)
		}
		if len(snapshot.DirectoryScopes) != 2 {
			t.Fatalf("冷库目录证据缺失：%+v", snapshot.DirectoryScopes)
		}
		if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
			t.Fatal(err)
		}
	}
	if *reads != 0 {
		t.Fatalf("网盘请求=%d", *reads)
	}
	var root models.SyncRootEvidence
	if err := db.Db.First(&root).Error; err != nil {
		t.Fatal(err)
	}
	if root.ObservedAt != 123 {
		t.Fatalf("本地命中伪造了观察时间：%d", root.ObservedAt)
	}
}

func TestEmbyLocalDirectoryUsesOnlyMatchingCurrentEvidence(t *testing.T) {
	for _, scenario := range []string{"current", "sync_scope_changed", "connection_changed", "removed_index", "generation_changed", "file_replaced", "root_invalidated", "conflicting_directory"} {
		t.Run(scenario, func(t *testing.T) {
			token, file, collector := setupEmbyDirectoryObservation(t)
			snapshot, roles := localEpisodeSnapshot(file)
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
				t.Fatal(err)
			}
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
				t.Fatal(err)
			}
			if scenario != "root_invalidated" {
				if err := db.Db.Where("sync_path_id = ?", file.SyncPathId).Delete(&models.SyncRootEvidence{}).Error; err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "sync_scope_changed", "connection_changed":
				config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby}
				if err := db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&config).Error; err != nil {
					t.Fatal(err)
				}
				if scenario == "sync_scope_changed" {
					config.SyncAllLibraries, config.SelectedLibraries = false, `["lib"]`
				} else {
					config.APIKey = "changed-key"
				}
				if err := db.Db.Save(&config).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := BeginEmbyIndexRead("server-a", &config); err != nil {
					t.Fatal(err)
				}
			case "removed_index":
				if err := db.Db.Where("item_id = ?", "101").Delete(&models.EmbyMediaItem{}).Error; err != nil {
					t.Fatal(err)
				}
			case "generation_changed":
				if err := db.Db.Model(&models.EmbyItemState{}).Where("item_id = ?", "101").Update("generation", 77).Error; err != nil {
					t.Fatal(err)
				}
			case "file_replaced":
				if err := db.Db.Model(&file).Update("content_sha1", "replacement").Error; err != nil {
					t.Fatal(err)
				}
			case "root_invalidated":
				if err := db.Db.Model(&models.SyncRootEvidence{}).Where("sync_path_id = ?", file.SyncPathId).Update("invalidated_at", 124).Error; err != nil {
					t.Fatal(err)
				}
			case "conflicting_directory":
				if err := db.Db.Model(&models.SyncFile{}).Where("file_id = ?", "show-root").Update("file_id", "replacement-show").Error; err != nil {
					t.Fatal(err)
				}
			}
			collector = EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
				t.Fatal(err)
			}
			want := 0
			if scenario == "current" || scenario == "sync_scope_changed" {
				want = 2
			}
			if len(snapshot.DirectoryScopes) != want {
				t.Fatalf("%s 目录=%+v", scenario, snapshot.DirectoryScopes)
			}
			var count int64
			if err := db.Db.Model(&models.SyncRootEvidence{}).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if scenario != "root_invalidated" && count != 0 {
				t.Fatal("历史快照回退不得伪造新的根链观察")
			}
		})
	}
}

func TestEmbyLocalDirectoryReusesEvidenceAfterPathFormatting(t *testing.T) {
	token, file, collector := setupEmbyDirectoryObservation(t)
	localRoot := t.TempDir()
	if err := db.Db.Model(&models.SyncPath{}).Where("id = ?", file.SyncPathId).Update("local_path", localRoot).Error; err != nil {
		t.Fatal(err)
	}
	series := filepath.Join(localRoot, "movies", "Show")
	season := filepath.Join(series, "Season 1")
	file.LocalFilePath = filepath.Join(season, "episode.strm")
	wantLocalPath := filepath.ToSlash(file.LocalFilePath)
	if err := db.Db.Save(&file).Error; err != nil {
		t.Fatal(err)
	}
	reads := forbidEmbyObservationHTTP(t)
	snapshot, roles := localEpisodeSnapshot(file)
	roles[0].LocalPath, roles[1].LocalPath = series, season
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.DirectoryScopes) != 2 {
		t.Fatalf("fixture directory scopes=%+v", snapshot.DirectoryScopes)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var before models.EmbyItemEvidence
	if err := db.Db.First(&before).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Where("sync_path_id = ?", file.SyncPathId).Delete(&models.SyncRootEvidence{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.SaveSyncFilePosition(db.Db, &file); err != nil {
		t.Fatal(err)
	}
	var saved models.SyncFile
	if err := db.Db.First(&saved, file.ID).Error; err != nil || saved.LocalFilePath != wantLocalPath {
		t.Fatalf("saved path=%q err=%v", saved.LocalFilePath, err)
	}
	for _, changed := range []bool{false, true} {
		if changed {
			file.ContentSHA1 = "replacement"
			if err := models.SaveSyncFilePosition(db.Db, &file); err != nil {
				t.Fatal(err)
			}
		}
		collector = EmbyDirectoryEvidenceCollector{}
		if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
			t.Fatal(err)
		}
		want := 2
		if changed {
			want = 0
		}
		if len(snapshot.DirectoryScopes) != want {
			t.Fatalf("changed=%v scopes=%+v", changed, snapshot.DirectoryScopes)
		}
	}
	var after models.EmbyItemEvidence
	if err := db.Db.First(&after, before.ID).Error; err != nil || before.FilesJSON != after.FilesJSON || before.SidecarsJSON != after.SidecarsJSON || *reads != 0 {
		t.Fatalf("frozen evidence changed or cloud accessed: reads=%d err=%v", *reads, err)
	}
}

func TestEmbyFrozenMatchesLedgerKeepsIdentityChecks(t *testing.T) {
	row := models.SyncFile{BaseModel: models.BaseModel{ID: 1, CreatedAt: 10}, SyncPathId: 2, SourceType: models.SourceType115, AccountId: 3,
		FileId: "video", ParentId: "parent", FileName: "E01.mkv", RemoteDirPath: "/remote", LocalFilePath: "F:/STRM/E01.strm",
		V115PickCode: "pick", ContentSHA1: "sha", FileSize: 100, ModifiedAt: 20}
	frozen := models.EmbyFrozenFile{SyncFileID: row.ID, FileCreatedAt: row.CreatedAt, SyncPathID: row.SyncPathId, SourceType: row.SourceType, AccountID: row.AccountId,
		FileID: row.FileId, ParentID: row.ParentId, FileName: row.FileName, Path: row.RemoteDirPath, LocalFilePath: row.LocalFilePath,
		PickCode: row.V115PickCode, SHA1: row.ContentSHA1, FileSize: row.FileSize, MTime: row.ModifiedAt}
	for _, tt := range []struct {
		name   string
		change func(*models.EmbyFrozenFile)
	}{
		{"reason", func(f *models.EmbyFrozenFile) { f.Reason = "unverified" }},
		{"row", func(f *models.EmbyFrozenFile) { f.SyncFileID++ }},
		{"created", func(f *models.EmbyFrozenFile) { f.FileCreatedAt++ }},
		{"root", func(f *models.EmbyFrozenFile) { f.SyncPathID++ }},
		{"account", func(f *models.EmbyFrozenFile) { f.AccountID++ }},
		{"source", func(f *models.EmbyFrozenFile) { f.SourceType = models.SourceTypeBaiduPan }},
		{"file", func(f *models.EmbyFrozenFile) { f.FileID += "new" }},
		{"parent", func(f *models.EmbyFrozenFile) { f.ParentID += "new" }},
		{"name", func(f *models.EmbyFrozenFile) { f.FileName = "E02.mkv" }},
		{"remote", func(f *models.EmbyFrozenFile) { f.Path += "/moved" }},
		{"local", func(f *models.EmbyFrozenFile) { f.LocalFilePath = "F:/STRM/E02.strm" }},
		{"case", func(f *models.EmbyFrozenFile) { f.LocalFilePath = "F:/STRM/e01.strm" }},
		{"dots", func(f *models.EmbyFrozenFile) { f.LocalFilePath = "F:/STRM/./E01.strm" }},
		{"pick", func(f *models.EmbyFrozenFile) { f.PickCode += "new" }},
		{"sha", func(f *models.EmbyFrozenFile) { f.SHA1 += "new" }},
		{"size", func(f *models.EmbyFrozenFile) { f.FileSize++ }},
		{"mtime", func(f *models.EmbyFrozenFile) { f.MTime++ }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next := frozen
			tt.change(&next)
			if !embyFrozenMatchesLedger(frozen, row) || embyFrozenMatchesLedger(next, row) {
				t.Fatalf("directory reuse accepted changed identity: %+v", next)
			}
		})
	}
}

func TestEmbyLocalDirectoryTransactionRejectsPreparedDirectoryChanges(t *testing.T) {
	for _, change := range []string{"directory_id", "directory_parent", "directory_moved", "root_invalidated", "root_ancestors"} {
		t.Run(change, func(t *testing.T) {
			token, file, collector := setupEmbyDirectoryObservation(t)
			snapshot, roles := localEpisodeSnapshot(file)
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "directory_id":
				if err := db.Db.Model(&models.SyncFile{}).Where("file_id = ?", "show-root").Update("file_id", "new-show").Error; err != nil {
					t.Fatal(err)
				}
			case "directory_parent":
				if err := db.Db.Model(&models.SyncFile{}).Where("file_id = ?", "show-root").Update("parent_id", "new-parent").Error; err != nil {
					t.Fatal(err)
				}
			case "directory_moved":
				if err := db.Db.Model(&models.SyncFile{}).Where("file_id = ?", "show-root").Updates(map[string]any{"remote_dir_path": "/movies/moved", "parent_id": "new-parent"}).Error; err != nil {
					t.Fatal(err)
				}
			case "root_invalidated":
				if err := db.Db.Model(&models.SyncRootEvidence{}).Where("sync_path_id = ?", file.SyncPathId).Update("invalidated_at", 124).Error; err != nil {
					t.Fatal(err)
				}
			case "root_ancestors":
				if err := db.Db.Model(&models.SyncRootEvidence{}).Where("sync_path_id = ?", file.SyncPathId).Update("root_file_id", "new-root").Error; err != nil {
					t.Fatal(err)
				}
			}
			err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot})
			if change == "root_ancestors" {
				if err == nil {
					t.Fatal("损坏根链应返回错误")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var evidence models.EmbyItemEvidence
			if err := db.Db.First(&evidence).Error; err != nil {
				t.Fatal(err)
			}
			metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
			if err != nil || len(metadata.DirectoryScopes) != 0 {
				t.Fatalf("旧准备目录获得授权：%+v %v", metadata, err)
			}
		})
	}
}

func TestEmbyLocalDirectoryReadFailurePreservesEvidence(t *testing.T) {
	token, file, collector := setupEmbyDirectoryObservation(t)
	snapshot, roles := localEpisodeSnapshot(file)
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var before models.EmbyItemState
	if err := db.Db.First(&before).Error; err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected local read failure")
	const callback = "test:emby-local-evidence-failure"
	if err := db.Db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_root_evidences" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Query().Remove(callback) })
	collector = EmbyDirectoryEvidenceCollector{}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); !errors.Is(err, injected) {
		t.Fatalf("查询错误被吞：%v", err)
	}

	// 失败观察的调用方不得提交；单独验证已有非空准备范围在事务读取失败时回滚。
	if err := db.Db.Callback().Query().Remove(callback); err != nil {
		t.Fatal(err)
	}
	collector = EmbyDirectoryEvidenceCollector{}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(&before).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_root_evidences" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); !errors.Is(err, injected) {
		t.Fatalf("事务未返回读取错误：%v", err)
	}
	var after models.EmbyItemState
	if err := db.Db.First(&after).Error; err != nil {
		t.Fatal(err)
	}
	if before.SnapshotID != after.SnapshotID {
		t.Fatal("读取失败替换了旧快照")
	}
}

func TestEmbySeasonPosterQueryUsesExactDirectory(t *testing.T) {
	token, file, collector := setupEmbyDirectoryObservation(t)
	snapshot, roles := localEpisodeSnapshot(file)
	for i := range 101 {
		poster := file
		poster.BaseModel = models.BaseModel{}
		poster.FileId, poster.V115PickCode, poster.FileName = fmt.Sprint("poster-", i), fmt.Sprint("poster-", i), "season01-poster.jpg"
		poster.IsVideo, poster.IsMeta, poster.ParentId = false, true, "show-root"
		poster.RemoteDirPath = fmt.Sprintf("/movies/Other-%d", i)
		if i == 0 {
			poster.RemoteDirPath = "/movies/Show"
		}
		poster.LocalFilePath = filepath.Join(testfs.LocalPath("/strm"), poster.RemoteDirPath, poster.FileName)
		if err := db.Db.Create(&poster).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
		t.Fatal(err)
	}
	const callback = "test:scoped-poster-query"
	queries, returned := 0, int64(0)
	if err := db.Db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if tx.Statement.Table == "sync_files" && strings.Contains(sql, "file_name =") {
			for _, arg := range tx.Statement.Vars {
				if arg == "season01-poster.jpg" {
					queries++
					returned += tx.RowsAffected
					if !strings.Contains(sql, "remote_dir_path IN") {
						t.Errorf("海报查询缺少精确目录条件：%s", sql)
					}
				}
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Query().Remove(callback) })
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	if queries != 1 || returned != 1 {
		t.Fatalf("查询=%d 返回=%d，期望仅目标目录一张", queries, returned)
	}
	for i := range snapshot.DirectoryScopes {
		snapshot.DirectoryScopes[i].Root.Path = strings.TrimPrefix(snapshot.DirectoryScopes[i].Root.Path, "/")
	}
	scoped, err := freezeEmbyScopedMetadata(db.Db, snapshot, snapshot.DirectoryScopes)
	if err != nil || len(scoped) != 1 || queries != 2 || returned != 2 {
		t.Fatalf("根相对路径的海报查询不一致：files=%+v queries=%d returned=%d err=%v", scoped, queries, returned, err)
	}
}

func TestEmbyLocalDirectoryKeepsRolesWithoutFileAndUsesExplicitMapping(t *testing.T) {
	for _, mode := range []string{"unmapped", "mapped", "mapped_unknown_child", "mapped_windows", "mapped_unc"} {
		t.Run(mode, func(t *testing.T) {
			mapped := mode != "unmapped"
			_, file, _ := setupEmbyDirectoryObservation(t)
			setupEmbySourceSettings(t, "https://qms.test")
			config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby}
			if err := db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&config).Error; err != nil {
				t.Fatal(err)
			}
			mapping := models.EmbyPathMapping{EmbyRoot: "/external", LocalRoot: testfs.LocalPath("/mounted")}
			if mode == "mapped_windows" {
				mapping.EmbyRoot = `D:\External`
			} else if mode == "mapped_unc" {
				mapping.EmbyRoot = `\\server\media\External`
			}
			if mapped {
				mapping.SyncPathID = file.SyncPathId
			}
			config.PathMappings = []models.EmbyPathMapping{mapping}
			if err := db.Db.Model(&config).Update("path_mappings_json", models.EmbyJSON(config.PathMappings)).Error; err != nil {
				t.Fatal(err)
			}
			token, err := BeginEmbyIndexRead("server-a", &config)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, roles := localEpisodeSnapshot(file)
			snapshot.Item.Path = "/external/Show/Season 1/external.strm"
			snapshot.Sources = []models.EmbySnapshotSource{{ID: "outside", ItemID: "101", Path: "https://qms.test/115/url/video.mkv?userid=owner&pickcode=untracked", PickCode: "untracked"}}
			for i := range roles {
				roles[i].LocalPath = strings.Replace(filepath.ToSlash(roles[i].LocalPath), filepath.ToSlash(testfs.LocalPath("/strm/movies")), "/external", 1)
			}
			if mode == "mapped_windows" || mode == "mapped_unc" {
				snapshot.Item.Path = mapping.EmbyRoot + `\Show\Season 1\external.strm`
				roles[0].LocalPath = mapping.EmbyRoot + `\Show`
				roles[1].LocalPath = mapping.EmbyRoot + `\Show\Season 1`
			}
			if mode == "mapped_unknown_child" {
				snapshot.Item.Path = "/external/Show/Unknown/external.strm"
				roles[1].LocalPath = "/external/Show/Unknown"
			}
			collector := EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
				t.Fatal(err)
			}
			if len(snapshot.MediaDirectories) != 2 || len(snapshot.cleanupFiles) != 0 {
				t.Fatalf("无文件时角色丢失或伪造视频：%+v", snapshot)
			}
			want := 0
			if mapped {
				want = 2
			}
			if mode == "mapped_unknown_child" {
				want = 1
			}
			if len(snapshot.DirectoryScopes) != want {
				t.Fatalf("显式映射=%v，scope=%+v", mapped, snapshot.DirectoryScopes)
			}
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
				t.Fatal(err)
			}
			var state models.EmbyItemState
			var evidence models.EmbyItemEvidence
			if err := db.Db.First(&state).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.First(&evidence, state.SnapshotID).Error; err != nil {
				t.Fatal(err)
			}
			metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
			if err != nil || len(metadata.DirectoryScopes) != want || len(metadata.MediaDirectories) != 2 {
				t.Fatalf("持久化目录能力丢失：%+v %v", metadata, err)
			}
		})
	}
}

func TestEmbyLocalDirectorySameCodeDifferentAccountKeepsUnboundScope(t *testing.T) {
	_, file, _ := setupEmbyDirectoryObservation(t)
	setupEmbySourceSettings(t, "https://qms.test")
	originalAccount, originalRoot := file.AccountId, file.SyncPathId
	other := models.Account{SourceType: models.SourceType115, UserId: "other"}
	if err := db.Db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	otherRoot := models.SyncPath{SourceType: models.SourceType115, AccountId: other.ID, LocalPath: "/other", RemotePath: "/movies", BaseCid: "other-root"}
	if err := db.Db.Create(&otherRoot).Error; err != nil {
		t.Fatal(err)
	}
	file.AccountId, file.SyncPathId = other.ID, otherRoot.ID
	file.LocalFilePath = filepath.Join(otherRoot.GetFullLocalPath(), "Show", "Season 1", "episode.strm")
	if err := db.Db.Save(&file).Error; err != nil {
		t.Fatal(err)
	}
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby}
	if err := db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&config).Error; err != nil {
		t.Fatal(err)
	}
	config.PathMappings = []models.EmbyPathMapping{{EmbyRoot: "/external", LocalRoot: testfs.LocalPath("/mounted"), SyncPathID: originalRoot}}
	if err := db.Db.Model(&config).Update("path_mappings_json", models.EmbyJSON(config.PathMappings)).Error; err != nil {
		t.Fatal(err)
	}
	token, err := BeginEmbyIndexRead("server-a", &config)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, roles := localEpisodeSnapshot(file)
	snapshot.Item.Path = "/external/Show/Season 1/episode.strm"
	snapshot.Sources = []models.EmbySnapshotSource{
		{ID: "bound-other", ItemID: "101", Path: "https://qms.test/115/newurl?userid=other&pickcode=p1", PickCode: "p1"},
		{ID: "unbound-owner", ItemID: "101", Path: "https://qms.test/115/newurl?userid=owner&pickcode=p1", PickCode: "p1"},
	}
	for i := range roles {
		roles[i].LocalPath = strings.Replace(filepath.ToSlash(roles[i].LocalPath), filepath.ToSlash(testfs.LocalPath("/strm/movies")), "/external", 1)
	}
	collector := EmbyDirectoryEvidenceCollector{}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.DirectoryScopes) != 2 {
		t.Fatalf("unbound account lost its independently mapped directories: %+v", snapshot.DirectoryScopes)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	evidence, sources, files := readSnapshotSources(t, "101")
	if len(files) != 1 || files[0].AccountID != other.ID || len(sources) != 2 || sources[1].SyncFileID != 0 || sources[1].AccountID != originalAccount {
		t.Fatalf("mixed account bindings changed: sources=%+v files=%+v", sources, files)
	}
	metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
	if err != nil || len(metadata.DirectoryScopes) != 2 {
		t.Fatalf("mapped directory evidence lost: %+v %v", metadata, err)
	}
	for _, scope := range metadata.DirectoryScopes {
		if scope.Root.AccountID != originalAccount || scope.Root.SourceID != "unbound-owner" {
			t.Fatalf("directory adopted the other account's source: %+v", scope)
		}
	}
}

func TestEmbyManagedMediaDirectoryHonorsExplicitMappingBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, embyRoot, directory, want string
		syncPathID                      uint
	}{
		{name: "Windows", embyRoot: `D:\External`, directory: `d:\external\Show`, want: testfs.LocalPath("/strm/movies/Show"), syncPathID: 1},
		{name: "UNC", embyRoot: `\\server\share\External`, directory: `\\SERVER\share\External\Show`, want: testfs.LocalPath("/strm/movies/Show"), syncPathID: 1},
		{name: "sibling prefix", embyRoot: `D:\External`, directory: `D:\External-other\Show`, syncPathID: 1},
		{name: "traversal", embyRoot: `D:\External`, directory: `D:\External\..\Show`, syncPathID: 1},
		{name: "same text mount only", embyRoot: testfs.LocalPath("/strm/movies"), directory: testfs.LocalPath("/strm/movies/Show")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := models.EmbyFrozenFile{SyncPathID: 1, LocalRoot: testfs.LocalPath("/strm/movies"), LocalFilePath: testfs.LocalPath("/strm/movies/Show/video.strm"),
				Reference: models.EmbySTRMReference{EmbyPath: testfs.LocalPath("/strm/movies/Show/video.strm"), EmbyRoot: tc.embyRoot, LocalRoot: testfs.LocalPath("/mounted"), SyncPathID: tc.syncPathID}}
			got, valid := embyManagedMediaDirectory(file, tc.directory)
			if valid != (tc.want != "") || got != tc.want {
				t.Fatalf("directory = %q, %v; want %q", got, valid, tc.want)
			}
		})
	}
}

func TestEmbyLocalBaiduDirectoryReusesHistoricalFSIDsWithoutHTTP(t *testing.T) {
	for _, scenario := range []string{"same_file", "file_replaced", "content_changed", "directory_replaced", "directory_moved_after_prepare", "no_history"} {
		t.Run(scenario, func(t *testing.T) {
			token, file, _ := setupEmbyDirectoryObservation(t)
			var account models.Account
			if err := db.Db.First(&account, file.AccountId).Error; err != nil {
				t.Fatal(err)
			}
			account.SourceType = models.SourceTypeBaiduPan
			if err := db.Db.Save(&account).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Model(&models.SyncPath{}).Where("id = ?", file.SyncPathId).Updates(map[string]any{"source_type": models.SourceTypeBaiduPan, "remote_root_id": "/movies"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Where("sync_path_id = ?", file.SyncPathId).Delete(&models.SyncRootEvidence{}).Error; err != nil {
				t.Fatal(err)
			}
			file.SourceType, file.FileId, file.ParentId, file.V115PickCode, file.RemoteObjectId = models.SourceTypeBaiduPan, file.RemoteDirPath+"/"+file.FileName, file.RemoteDirPath, "", "1001"
			if err := db.Db.Save(&file).Error; err != nil {
				t.Fatal(err)
			}
			snapshot, roles := localEpisodeSnapshot(file)
			frozen, err := resolveEmbySnapshotFiles(db.Db, snapshot)
			if err != nil || len(frozen) != 1 {
				t.Fatalf("fixture files=%+v err=%v", frozen, err)
			}
			if scenario != "no_history" {
				// 旧版本已经记录了真实 fsid 父链；升级不能把它换成路径 ID 或重新查询。
				chain := []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: "11", ParentID: "0", Path: "/movies"}, {FileID: "12", ParentID: "11", Path: "/movies/Show"}, {FileID: "13", ParentID: "12", Path: file.RemoteDirPath}}
				for i, role := range roles {
					nodeIndex := i + 2
					node := chain[nodeIndex]
					root := frozen[0]
					root.SyncFileID, root.FileID, root.ParentID, root.FileName, root.Path, root.LocalFilePath = 0, node.FileID, node.ParentID, path.Base(node.Path), path.Dir(node.Path), role.LocalPath
					snapshot.DirectoryScopes = append(snapshot.DirectoryScopes, models.EmbyDirectoryScope{Root: root, ItemID: role.ItemID, MediaType: role.MediaType, LocalPath: role.LocalPath, SeasonNumber: role.SeasonNumber, EvidenceKind: "emby_physical_ancestor", Ancestors: chain[:nodeIndex]})
				}
				snapshot.cleanupFiles = frozen
				if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "file_replaced":
				file.RemoteObjectId = "replacement-fsid"
				if err := db.Db.Save(&file).Error; err != nil {
					t.Fatal(err)
				}
				snapshot = snapshotForFile(file)
				snapshot.Item.Type, snapshot.Item.SeriesId, snapshot.Item.SeasonId = "Episode", "201", "202"
			case "content_changed":
				if err := db.Db.Model(&file).Update("content_md5", "replacement").Error; err != nil {
					t.Fatal(err)
				}
			case "directory_replaced":
				directory := models.SyncFile{SourceType: models.SourceTypeBaiduPan, AccountId: file.AccountId, SyncPathId: file.SyncPathId, FileType: cloudtypes.TypeDir, FileId: "/movies/Show", ParentId: "/movies", RemoteDirPath: "/movies", FileName: "Show", RemoteObjectId: "replaced-directory"}
				if err := db.Db.Create(&directory).Error; err != nil {
					t.Fatal(err)
				}
			}
			reads := forbidEmbyObservationHTTP(t)
			collector := EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, roles); err != nil {
				t.Fatal(err)
			}
			want := 0
			if scenario == "same_file" || scenario == "directory_moved_after_prepare" {
				want = 2
			}
			if len(snapshot.DirectoryScopes) != want || *reads != 0 {
				t.Fatalf("%s scopes=%+v requests=%d", scenario, snapshot.DirectoryScopes, *reads)
			}
			if scenario == "directory_moved_after_prepare" {
				directory := models.SyncFile{SourceType: models.SourceTypeBaiduPan, AccountId: file.AccountId, SyncPathId: file.SyncPathId, FileType: cloudtypes.TypeDir,
					FileId: "/movies/Renamed", ParentId: "/movies", RemoteDirPath: "/movies", FileName: "Renamed", RemoteObjectId: "12"}
				if err := db.Db.Create(&directory).Error; err != nil {
					t.Fatal(err)
				}
				if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
					t.Fatal(err)
				}
				evidence, _, _ := readSnapshotSources(t, "101")
				metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
				if err != nil || len(metadata.DirectoryScopes) != 0 {
					t.Fatalf("移动后的百度目录仍采用旧位置：%+v %v", metadata, err)
				}
			}
		})
	}
}

func TestEmbyBaiduScrapeMovieEvidenceRequiresSameFSID(t *testing.T) {
	_, file, _ := setupEmbyDirectoryObservation(t)
	if err := db.Db.AutoMigrate(&models.Media{}, &models.ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	file.SourceType, file.V115PickCode, file.RemoteObjectId = models.SourceTypeBaiduPan, "", "2002"
	scrapePath := models.ScrapePath{SourceType: file.SourceType, AccountId: file.AccountId}
	if err := db.Db.Create(&scrapePath).Error; err != nil {
		t.Fatal(err)
	}
	output := models.Media{ScrapePathId: scrapePath.ID, MediaType: models.MediaTypeMovie, Status: models.MediaStatusRenamed, VideoFileId: file.FileId, VideoFileName: file.FileName, Path: file.RemoteDirPath, PathId: file.ParentId}
	if err := db.Db.Create(&output).Error; err != nil {
		t.Fatal(err)
	}
	frozen := models.EmbyFrozenFile{SourceType: file.SourceType, AccountID: file.AccountId, FileID: file.FileId, ParentID: file.ParentId, PickCode: file.RemoteObjectId, Path: file.RemoteDirPath, FileName: file.FileName, LocalFilePath: file.LocalFilePath}
	for _, fsid := range []string{"", "1001", "2002"} {
		t.Run("historical_"+fsid, func(t *testing.T) {
			if err := db.Db.Model(&output).Update("video_pick_code", fsid).Error; err != nil {
				t.Fatal(err)
			}
			directory, err := embyScrapedMovieDirectory(t.Context(), frozen, "101")
			if err != nil || (directory != nil) != (fsid == "2002") {
				t.Fatalf("fsid=%q directory=%+v err=%v", fsid, directory, err)
			}
		})
	}
}
