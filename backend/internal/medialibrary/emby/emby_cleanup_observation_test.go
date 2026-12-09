package emby

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func setupEmbyDirectoryObservation(t *testing.T) (EmbyIndexToken, models.SyncFile, EmbyDirectoryEvidenceCollector) {
	t.Helper()
	_, token, file := setupEmbySnapshotModelTest(t)
	file.RemoteDirPath, file.ParentId = "/movies/Show/Season 1", "season-root"
	file.LocalFilePath = testfs.LocalPath("/strm/movies/Show/Season 1/episode.strm")
	file.FileName = "episode.mkv"
	if err := db.Db.Save(&file).Error; err != nil {
		t.Fatal(err)
	}
	seedEmbyLocalRoot(t, file)
	return token, file, EmbyDirectoryEvidenceCollector{}
}

func seedEmbyLocalRoot(t *testing.T, file models.SyncFile) {
	t.Helper()
	if err := db.Db.AutoMigrate(&models.SyncRootEvidence{}); err != nil {
		t.Fatal(err)
	}
	var root models.SyncPath
	var account models.Account
	if err := db.Db.First(&root, file.SyncPathId).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(&account, file.AccountId).Error; err != nil {
		t.Fatal(err)
	}
	evidence := models.SyncRootEvidence{SyncPathID: root.ID, SourceType: root.SourceType, AccountID: account.ID,
		AccountIdentity: models.EmbyAccountIdentity(account), RootFileID: root.BaseCid, RootPath: "/movies", ObservedAt: 123,
		Ancestors: []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: root.BaseCid, ParentID: "0", Path: "/movies"}}}
	if err := models.SaveSyncRootEvidenceTx(db.Db, evidence, root.BaseCid); err != nil {
		t.Fatal(err)
	}
	directories := []models.SyncFile{
		{SourceType: file.SourceType, AccountId: file.AccountId, SyncPathId: file.SyncPathId, FileType: cloudtypes.TypeDir, FileId: "show-root", ParentId: "root", RemoteDirPath: "/movies", FileName: "Show"},
		{SourceType: file.SourceType, AccountId: file.AccountId, SyncPathId: file.SyncPathId, FileType: cloudtypes.TypeDir, FileId: "season-root", ParentId: "show-root", RemoteDirPath: "/movies/Show", FileName: "Season 1"},
	}
	if err := db.Db.Create(&directories).Error; err != nil {
		t.Fatal(err)
	}
}

func TestEmbyDirectoryObservationPersistsPhysicalScopesAndSeasonPoster(t *testing.T) {
	token, file, collector := setupEmbyDirectoryObservation(t)
	snapshot := snapshotForFile(file)
	snapshot.Item.Type, snapshot.Item.SeriesId, snapshot.Item.SeasonId, snapshot.Item.ParentIndexNumber = "Episode", "201", "202", 1
	poster := file
	poster.BaseModel = models.BaseModel{}
	poster.FileId, poster.FileName, poster.ParentId = "poster", "season01-poster.jpg", "show-root"
	poster.RemoteDirPath, poster.LocalFilePath = "/movies/Show", testfs.LocalPath("/strm/movies/Show/season01-poster.jpg")
	poster.V115PickCode, poster.IsVideo, poster.IsMeta = "poster-code", false, true
	if err := db.Db.Create(&poster).Error; err != nil {
		t.Fatal(err)
	}
	seasonNumber := 1
	ancestors := []models.EmbyMediaDirectory{
		{ItemID: "201", MediaType: "Series", LocalPath: testfs.LocalPath("/strm/movies/Show")},
		{ItemID: "202", MediaType: "Season", LocalPath: testfs.LocalPath("/strm/movies/Show/Season 1"), SeasonNumber: &seasonNumber},
		{ItemID: "999", MediaType: "Series", LocalPath: testfs.LocalPath("/strm/movies")},
	}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, ancestors); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.DirectoryScopes) != 2 {
		t.Fatalf("目录范围错误：%#v", snapshot.DirectoryScopes)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var evidence models.EmbyItemEvidence
	if err := db.Db.First(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
	if err != nil || len(metadata.DirectoryScopes) != 2 || len(metadata.ScopedFiles) != 1 || metadata.ScopedFiles[0].File.FileID != "poster" {
		t.Fatalf("目录和季海报证据丢失：%#v，%v", metadata, err)
	}
	if len(metadata.ExclusiveFiles) != 0 {
		t.Fatal("剧根季海报不能伪装成视频同名旁车")
	}
	input, err := CaptureEmbyDeletionTx(db.Db, token.MediaServerType, token.ServerID, "202", "Season")
	if err != nil || len(input.DirectoryScopes) != 1 || input.DirectoryScopes[0].MediaType != "Season" {
		t.Fatalf("整季收件应仅冻结季根：%#v，%v", input.DirectoryScopes, err)
	}
}

func TestEmbyDirectoryObservationDoesNotGrantFromNameOrChangedLedger(t *testing.T) {
	for _, name := range []string{"unknown_id", "sync_root", "sibling_path", "changed_ledger"} {
		t.Run(name, func(t *testing.T) {
			token, file, collector := setupEmbyDirectoryObservation(t)
			snapshot := snapshotForFile(file)
			snapshot.Item.Type, snapshot.Item.SeriesId = "Episode", "201"
			candidate := models.EmbyMediaDirectory{ItemID: "201", MediaType: "Series", LocalPath: testfs.LocalPath("/strm/movies/Show")}
			switch name {
			case "unknown_id":
				candidate.ItemID = "999"
			case "sync_root":
				candidate.LocalPath = testfs.LocalPath("/strm/movies")
			case "sibling_path":
				candidate.LocalPath = testfs.LocalPath("/strm/movies/Other")
			}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, []models.EmbyMediaDirectory{candidate}); err != nil {
				t.Fatal(err)
			}
			if name == "changed_ledger" {
				file.FileId, file.ContentSHA1 = "replacement", "different"
				if err := db.Db.Save(&file).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
				t.Fatal(err)
			}
			var evidence models.EmbyItemEvidence
			db.Db.First(&evidence)
			metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
			if err != nil || len(metadata.DirectoryScopes) != 0 {
				t.Fatalf("不完整／变化证据获得目录授权：%#v，%v", metadata, err)
			}
		})
	}
}

func TestEmbyMovieDirectoryRequiresPositiveEvidence(t *testing.T) {
	_, file, collector := setupEmbyDirectoryObservation(t)
	if err := db.Db.AutoMigrate(&models.Media{}, &models.ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	snapshot := snapshotForFile(file)
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, nil); err != nil || len(snapshot.DirectoryScopes) != 0 {
		t.Fatalf("孤立 Movie 不能从 dirname 获得作品根：%#v %v", snapshot.DirectoryScopes, err)
	}
	physical := models.EmbyMediaDirectory{ItemID: snapshot.Item.ItemId, MediaType: "Movie", LocalPath: testfs.LocalPath("/strm/movies/Show")}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, []models.EmbyMediaDirectory{physical}); err != nil || len(snapshot.DirectoryScopes) != 1 {
		t.Fatalf("Movie 物理父目录没有获得作品根：%#v %v", snapshot.DirectoryScopes, err)
	}
	scope := snapshot.DirectoryScopes[0]
	if scope.MediaType != "Movie" || scope.ItemID != "101" || scope.EvidenceKind != "emby_physical_ancestor" ||
		scope.LocalPath != physical.LocalPath || scope.Root.FileID != "show-root" || scope.Root.FileName != "Show" {
		t.Fatalf("Movie 物理父目录证据错误：%#v", scope)
	}
	unrelated := physical
	unrelated.ItemID = "999"
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, []models.EmbyMediaDirectory{unrelated}); err != nil || len(snapshot.DirectoryScopes) != 0 {
		t.Fatalf("其他条目的电影目录角色不能获得授权：%#v %v", snapshot.DirectoryScopes, err)
	}
	scrapePath := models.ScrapePath{SourceType: file.SourceType, AccountId: file.AccountId}
	if err := db.Db.Create(&scrapePath).Error; err != nil {
		t.Fatal(err)
	}
	output := models.Media{ScrapePathId: scrapePath.ID, MediaType: models.MediaTypeMovie, Status: models.MediaStatusRenamed,
		VideoFileId: file.FileId, VideoFileName: file.FileName, Path: file.RemoteDirPath, PathId: file.ParentId}
	if err := db.Db.Create(&output).Error; err != nil {
		t.Fatal(err)
	}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, nil); err != nil || len(snapshot.DirectoryScopes) != 1 {
		t.Fatalf("明确 Movie 整理输出没有获得作品根：%#v %v", snapshot.DirectoryScopes, err)
	}
	if scope := snapshot.DirectoryScopes[0]; scope.EvidenceKind != "qms_scrape_output" || scope.LocalPath != filepath.Dir(file.LocalFilePath) {
		t.Fatalf("Movie 根证据错误：%#v", scope)
	}
	// 115 以稳定文件 ID 核对刮削输出，不能要求历史 PickCode 同时存在或相等。
	if err := db.Db.Model(&output).Update("video_pick_code", "historical-pick-code").Error; err != nil {
		t.Fatal(err)
	}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, nil); err != nil || len(snapshot.DirectoryScopes) != 1 {
		t.Fatalf("115 稳定文件 ID 的整理证据被 PickCode 变化拒绝：%#v %v", snapshot.DirectoryScopes, err)
	}
	// 同一目录两种证据并存时按 EmbyDirectoryScopeKey 去重，物理祖先在先。
	both := models.EmbyMediaDirectory{ItemID: snapshot.Item.ItemId, MediaType: "Movie", LocalPath: filepath.Dir(file.LocalFilePath)}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, []models.EmbyMediaDirectory{both}); err != nil || len(snapshot.DirectoryScopes) != 1 {
		t.Fatalf("同一目录两种证据没有去重：%#v %v", snapshot.DirectoryScopes, err)
	}
	if scope := snapshot.DirectoryScopes[0]; scope.EvidenceKind != "emby_physical_ancestor" {
		t.Fatalf("物理祖先证据应优先保留：%#v", scope)
	}
}

func TestEmbyMoviePhysicalDirectoryReachesDeletionCapture(t *testing.T) {
	token, file, collector := setupEmbyDirectoryObservation(t)
	if err := db.Db.AutoMigrate(&models.Media{}, &models.ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	snapshot := snapshotForFile(file)
	physical := models.EmbyMediaDirectory{ItemID: "101", MediaType: "Movie", LocalPath: testfs.LocalPath("/strm/movies/Show")}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, []models.EmbyMediaDirectory{physical}); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.DirectoryScopes) != 1 {
		t.Fatalf("物理父目录范围缺失：%#v", snapshot.DirectoryScopes)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	input, err := CaptureEmbyDeletionTx(db.Db, token.MediaServerType, token.ServerID, "101", "Movie")
	if err != nil || len(input.DirectoryScopes) != 1 || input.DirectoryScopes[0].MediaType != "Movie" || input.DirectoryScopes[0].ItemID != "101" {
		t.Fatalf("Movie 收件应冻结物理目录范围：%#v，%v", input.DirectoryScopes, err)
	}
}

func TestJellyfinManagedMovieDirectoryPersistsWithoutScrapeOrPhysicalFolder(t *testing.T) {
	_, file, collector := setupEmbyDirectoryObservation(t)
	if err := db.Db.AutoMigrate(&models.Media{}, &models.ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	config := models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, SyncEnabled: true, DeleteNetdiskEnabled: true, ServerURL: "http://jellyfin", APIKey: "key", SyncAllLibraries: true}
	if err := db.Db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	token, err := BeginEmbyIndexRead("jellyfin-server", &config)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := snapshotForFile(file)
	snapshot.Item.Type = "Movie"
	snapshot.Item.ItemId = "a1111111111111111111111111111111"
	snapshot.Sources[0].ItemID = snapshot.Item.ItemId
	if err := collector.Enrich(t.Context(), models.MediaServerJellyfin, &snapshot, nil); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.DirectoryScopes) != 1 || snapshot.DirectoryScopes[0].EvidenceKind != "jellyfin_managed_movie" {
		t.Fatalf("scopes=%+v", snapshot.DirectoryScopes)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	input, err := CaptureEmbyDeletionTx(db.Db, models.MediaServerJellyfin, token.ServerID, snapshot.Item.ItemId, "Movie")
	if err != nil || len(input.DirectoryScopes) != 1 {
		t.Fatalf("input=%+v err=%v", input, err)
	}
	frozen := input.Owners[0].Files[0]
	scope := input.DirectoryScopes[0]
	provider := &embyDirectoryTestProvider{embyDeleteTestProvider: &embyDeleteTestProvider{files: map[string]models.EmbyRemoteFile{
		frozen.FileID: embyRemoteFromFrozen(frozen),
		"unknown":     {FileID: "unknown", Path: frozen.Path + "/attachments", FileName: "readme.txt"},
	}}, root: models.EmbyRemoteFile{FileID: scope.Root.FileID, ParentID: scope.Root.ParentID, Path: scope.Root.Path, FileName: scope.Root.FileName, IsDir: true}}
	plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
	targets := embyDirectoryTargetsOnly(plan)
	if len(targets) != 1 {
		t.Fatalf("GUID directory did not reach plan: %+v", plan.Targets)
	}
	protected := embyDirectoryPlan(t, input, provider, func(context.Context, models.EmbyDeletionInput, models.EmbyDeletionTarget) error {
		return ErrEmbyDeleteUnverified
	})
	if len(embyDirectoryTargetsOnly(protected)) != 0 {
		t.Fatal("live retainer did not prevent whole directory")
	}
	result := ExecuteEmbyDeletionDirectory(t.Context(), plan, targets[0], provider, allowEmbyDeleteTest, func() error { return nil })
	if result.Outcome != models.EmbyDeletionDeleted || provider.rootWrites != 1 || len(provider.files) != 0 {
		t.Fatalf("GUID directory execution=%+v provider=%+v", result, provider)
	}
	// 媒体直接位于同步根下时不能把整个同步根作为电影目录。
	snapshot = snapshotForFile(file)
	snapshot.Item.Type = "Movie"
	file.LocalFilePath = testfs.LocalPath("/strm/movies/root-movie.strm")
	file.RemoteDirPath = "/movies"
	file.ParentId = "root"
	if err := db.Db.Save(&file).Error; err != nil {
		t.Fatal(err)
	}
	snapshot = snapshotForFile(file)
	collector = EmbyDirectoryEvidenceCollector{}
	if err := collector.Enrich(t.Context(), models.MediaServerJellyfin, &snapshot, nil); err != nil || len(snapshot.DirectoryScopes) != 0 {
		t.Fatalf("root authorized=%+v err=%v", snapshot.DirectoryScopes, err)
	}
}

func TestJellyfinGUIDSeasonSeriesScopesReachDeletionPlan(t *testing.T) {
	for _, kind := range []string{"Season", "Series"} {
		t.Run(kind, func(t *testing.T) {
			_, file, collector := setupEmbyDirectoryObservation(t)
			config := models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, SyncEnabled: true, DeleteNetdiskEnabled: true, ServerURL: "http://jellyfin", APIKey: "key", SyncAllLibraries: true}
			if err := db.Db.Create(&config).Error; err != nil {
				t.Fatal(err)
			}
			token, err := BeginEmbyIndexRead("jellyfin-server", &config)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := snapshotForFile(file)
			snapshot.Item.Type = "Episode"
			snapshot.Item.ItemId = "a1111111111111111111111111111111"
			snapshot.Sources[0].ItemID = snapshot.Item.ItemId
			snapshot.Item.SeriesId = "b2222222222222222222222222222222"
			snapshot.Item.SeasonId = "c3333333333333333333333333333333"
			roles := []models.EmbyMediaDirectory{{ItemID: snapshot.Item.SeriesId, MediaType: "Series", LocalPath: testfs.LocalPath("/strm/movies/Show")}, {ItemID: snapshot.Item.SeasonId, MediaType: "Season", LocalPath: testfs.LocalPath("/strm/movies/Show/Season 1")}}
			if err := collector.Enrich(t.Context(), models.MediaServerJellyfin, &snapshot, roles); err != nil {
				t.Fatal(err)
			}
			if len(snapshot.DirectoryScopes) != 2 {
				t.Fatalf("scopes=%+v", snapshot.DirectoryScopes)
			}
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
				t.Fatal(err)
			}
			id := snapshot.Item.SeasonId
			if kind == "Series" {
				id = snapshot.Item.SeriesId
			}
			input, err := CaptureEmbyDeletionTx(db.Db, models.MediaServerJellyfin, token.ServerID, id, kind)
			if err != nil || len(input.Owners) != 1 {
				t.Fatalf("input=%+v err=%v", input, err)
			}
			scope := input.DirectoryScopes[0]
			for _, candidate := range input.DirectoryScopes {
				if candidate.MediaType == kind {
					scope = candidate
				}
			}
			frozen := input.Owners[0].Files[0]
			provider := &embyDirectoryTestProvider{embyDeleteTestProvider: &embyDeleteTestProvider{files: map[string]models.EmbyRemoteFile{frozen.FileID: embyRemoteFromFrozen(frozen)}}, root: models.EmbyRemoteFile{FileID: scope.Root.FileID, ParentID: scope.Root.ParentID, Path: scope.Root.Path, FileName: scope.Root.FileName, IsDir: true}}
			plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
			if targets := embyDirectoryTargetsOnly(plan); len(targets) != 1 || targets[0].Directory.ItemID != id {
				t.Fatalf("targets=%+v", plan.Targets)
			}
		})
	}
}

func TestEmbyPreloadBatchDoesNotDropUnpreloadedMovieScrapeEvidence(t *testing.T) {
	_, fileA, _ := setupEmbyDirectoryObservation(t)
	if err := db.Db.AutoMigrate(&models.Media{}, &models.ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	var root models.SyncPath
	if err := db.Db.First(&root, fileA.SyncPathId).Error; err != nil {
		t.Fatal(err)
	}
	var account models.Account
	if err := db.Db.First(&account, fileA.AccountId).Error; err != nil {
		t.Fatal(err)
	}
	tempRoot := t.TempDir()
	root.LocalPath = tempRoot
	if err := db.Db.Save(&root).Error; err != nil {
		t.Fatal(err)
	}

	movieADir := filepath.Join(root.GetFullLocalPath(), "MovieA")
	movieBDir := filepath.Join(root.GetFullLocalPath(), "MovieB")
	if err := os.MkdirAll(movieADir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(movieBDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dirRow := range []models.SyncFile{
		{SourceType: fileA.SourceType, AccountId: fileA.AccountId, SyncPathId: root.ID, FileType: cloudtypes.TypeDir, FileId: "dir-movie-a", ParentId: root.BaseCid, RemoteDirPath: "/movies", FileName: "MovieA", LocalFilePath: movieADir},
		{SourceType: fileA.SourceType, AccountId: fileA.AccountId, SyncPathId: root.ID, FileType: cloudtypes.TypeDir, FileId: "dir-movie-b", ParentId: root.BaseCid, RemoteDirPath: "/movies", FileName: "MovieB", LocalFilePath: movieBDir},
	} {
		if err := db.Db.Create(&dirRow).Error; err != nil {
			t.Fatal(err)
		}
	}

	movieAPath := filepath.Join(movieADir, "MovieA.strm")
	movieBPath := filepath.Join(movieBDir, "MovieB.strm")
	movieAURL := fmt.Sprintf("http://qms/115/url/MovieA.mkv?userid=%s&pickcode=pick-a", account.UserId)
	movieBURL := fmt.Sprintf("http://qms/115/url/MovieB.mkv?userid=%s&pickcode=pick-b", account.UserId)
	if err := os.WriteFile(movieAPath, []byte(movieAURL), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(movieBPath, []byte(movieBURL), 0600); err != nil {
		t.Fatal(err)
	}

	fileA.FileId, fileA.ParentId, fileA.V115PickCode = "file-movie-a", "dir-movie-a", "pick-a"
	fileA.RemoteDirPath, fileA.LocalFilePath, fileA.FileName = "/movies/MovieA", movieAPath, "MovieA.mkv"
	if err := db.Db.Save(&fileA).Error; err != nil {
		t.Fatal(err)
	}
	fileB := fileA
	fileB.BaseModel = models.BaseModel{}
	fileB.FileId, fileB.ParentId, fileB.V115PickCode = "file-movie-b", "dir-movie-b", "pick-b"
	fileB.RemoteDirPath, fileB.LocalFilePath, fileB.FileName = "/movies/MovieB", movieBPath, "MovieB.mkv"
	if err := db.Db.Create(&fileB).Error; err != nil {
		t.Fatal(err)
	}

	scrapePath := models.ScrapePath{SourceType: fileA.SourceType, AccountId: fileA.AccountId}
	if err := db.Db.Create(&scrapePath).Error; err != nil {
		t.Fatal(err)
	}
	for _, out := range []models.Media{
		{ScrapePathId: scrapePath.ID, MediaType: models.MediaTypeMovie, Status: models.MediaStatusRenamed, VideoFileId: fileA.FileId, VideoFileName: fileA.FileName, Path: fileA.RemoteDirPath, PathId: fileA.ParentId},
		{ScrapePathId: scrapePath.ID, MediaType: models.MediaTypeMovie, Status: models.MediaStatusRenamed, VideoFileId: fileB.FileId, VideoFileName: fileB.FileName, Path: fileB.RemoteDirPath, PathId: fileB.ParentId},
	} {
		if err := db.Db.Create(&out).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 场景 1：Jellyfin 同批含已预热 PickCode 电影 A + 预 Enrich 阶段尚无 PickCode（由本地 STRM 回填）电影 B。
	jfCfg := models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, SyncEnabled: true, DeleteNetdiskEnabled: true, ServerURL: "http://jellyfin", APIKey: "key", SyncAllLibraries: true}
	if err := db.Db.Create(&jfCfg).Error; err != nil {
		t.Fatal(err)
	}
	snapA := EmbyItemSnapshot{
		Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerJellyfin, ItemId: "a1111111111111111111111111111111", Type: "Movie", Path: movieAPath, PickCode: "pick-a"},
		Sources:         []models.EmbySnapshotSource{{ID: "src-a", ItemID: "a1111111111111111111111111111111", Path: movieAURL, PickCode: "pick-a"}},
		MembersComplete: true,
	}
	snapB := EmbyItemSnapshot{
		Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerJellyfin, ItemId: "b2222222222222222222222222222222", Type: "Movie", Path: movieBPath},
		Sources:         []models.EmbySnapshotSource{{ID: "src-b", ItemID: "b2222222222222222222222222222222", Path: movieBPath}},
		MembersComplete: true,
	}
	var jfCollector EmbyDirectoryEvidenceCollector
	if err := jfCollector.preloadBatch(t.Context(), &jfCfg, []EmbyItemSnapshot{snapA, snapB}); err != nil {
		t.Fatalf("preloadBatch failed: %v", err)
	}
	if !jfCollector.scrapedMovieFileIDsLoaded[fileA.FileId] {
		t.Fatalf("expected preloaded fileA %q in scrapedMovieFileIDsLoaded", fileA.FileId)
	}
	if jfCollector.scrapedMovieFileIDsLoaded[fileB.FileId] {
		t.Fatalf("unexpected unpreloaded fileB %q in scrapedMovieFileIDsLoaded", fileB.FileId)
	}
	if err := jfCollector.Enrich(t.Context(), models.MediaServerJellyfin, &snapA, nil); err != nil {
		t.Fatalf("Enrich snapA failed: %v", err)
	}
	if err := jfCollector.Enrich(t.Context(), models.MediaServerJellyfin, &snapB, nil); err != nil {
		t.Fatalf("Enrich snapB failed: %v", err)
	}
	hasScrapeDir := func(dirs []models.EmbyMediaDirectory, wantPath string) bool {
		return slices.ContainsFunc(dirs, func(d models.EmbyMediaDirectory) bool {
			return d.EvidenceKind == "qms_scrape_output" && d.LocalPath == wantPath
		})
	}
	if !hasScrapeDir(snapA.MediaDirectories, movieADir) {
		t.Fatalf("preloaded movie A lost qms_scrape_output evidence: %+v", snapA.MediaDirectories)
	}
	if !hasScrapeDir(snapB.MediaDirectories, movieBDir) {
		t.Fatalf("unpreloaded Jellyfin STRM movie B lost qms_scrape_output evidence: %+v", snapB.MediaDirectories)
	}

	// 场景 2：Emby 下仅预热电影 A 后，同 collector 再 Enrich 未预热的电影 B，仍须回退查库产出 qms_scrape_output 目录作用域。
	embySnapA := EmbyItemSnapshot{
		Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "101", Type: "Movie", Path: movieAPath, PickCode: "pick-a"},
		Sources:         []models.EmbySnapshotSource{{ID: "src-a", ItemID: "101", Path: "http://qms/stream?pickcode=pick-a", PickCode: "pick-a"}},
		MembersComplete: true,
	}
	embySnapB := EmbyItemSnapshot{
		Item:            models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "102", Type: "Movie", Path: movieBPath, PickCode: "pick-b"},
		Sources:         []models.EmbySnapshotSource{{ID: "src-b", ItemID: "102", Path: "http://qms/stream?pickcode=pick-b", PickCode: "pick-b"}},
		MembersComplete: true,
	}
	var embyCollector EmbyDirectoryEvidenceCollector
	if err := embyCollector.preloadBatch(t.Context(), nil, []EmbyItemSnapshot{embySnapA}); err != nil {
		t.Fatalf("emby preloadBatch failed: %v", err)
	}
	if err := embyCollector.Enrich(t.Context(), models.MediaServerEmby, &embySnapA, nil); err != nil {
		t.Fatalf("emby Enrich A failed: %v", err)
	}
	if err := embyCollector.Enrich(t.Context(), models.MediaServerEmby, &embySnapB, nil); err != nil {
		t.Fatalf("emby Enrich B failed: %v", err)
	}
	if len(embySnapB.DirectoryScopes) != 1 || embySnapB.DirectoryScopes[0].EvidenceKind != "qms_scrape_output" || embySnapB.DirectoryScopes[0].LocalPath != movieBDir {
		t.Fatalf("unpreloaded Emby movie B lost qms_scrape_output directory scope: %+v", embySnapB.DirectoryScopes)
	}
}
