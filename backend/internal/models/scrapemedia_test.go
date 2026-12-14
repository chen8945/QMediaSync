package models

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupScrapeMediaModelTestDB(t *testing.T) {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	oldDB, oldLogger := db.Db, helpers.AppLogger
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
		helpers.AppLogger = oldLogger
	})
	if err := conn.AutoMigrate(&ScrapeMediaFile{}, &Media{}, &MediaSeason{}, &MediaEpisode{}, &DbUploadTask{}); err != nil {
		t.Fatal(err)
	}
}

func TestScrapeMediaFileScannedSetsScannedStatus(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	sm := &ScrapeMediaFile{
		ScrapePathId: 1,
		Name:         "测试影片",
		Status:       ScrapeMediaStatusScrapeFailed,
		FailedReason: "temporary error",
	}
	if err := db.Db.Create(sm).Error; err != nil {
		t.Fatal(err)
	}

	sm.Scanned()
	if sm.Status != ScrapeMediaStatusScanned {
		t.Fatalf("sm.Status = %q, want %q", sm.Status, ScrapeMediaStatusScanned)
	}

	var saved ScrapeMediaFile
	if err := db.Db.First(&saved, sm.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Status != ScrapeMediaStatusScanned || saved.FailedReason != "" {
		t.Fatalf("saved = {Status:%q FailedReason:%q}, want Status=%q and empty FailedReason", saved.Status, saved.FailedReason, ScrapeMediaStatusScanned)
	}
}

func TestDecodeScrapeMediaFilesDeduplicatesRelationQueries(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	media := &Media{Name: "测试剧集", GenresJson: `[{"id":18,"name":"剧情"}]`}
	if err := db.Db.Create(media).Error; err != nil {
		t.Fatal(err)
	}
	season := &MediaSeason{MediaId: media.ID, SeasonNumber: 1, SeasonName: "第 1 季"}
	if err := db.Db.Create(season).Error; err != nil {
		t.Fatal(err)
	}
	ep1 := &MediaEpisode{MediaId: media.ID, MediaSeasonId: season.ID, EpisodeNumber: 1, EpisodeName: "第 1 集", PosterPath: "/s1e1.jpg"}
	ep2 := &MediaEpisode{MediaId: media.ID, MediaSeasonId: season.ID, EpisodeNumber: 2, EpisodeName: "第 2 集", PosterPath: "/s1e2.jpg"}
	if err := db.Db.Create([]*MediaEpisode{ep1, ep2}).Error; err != nil {
		t.Fatal(err)
	}

	sm1 := &ScrapeMediaFile{
		ScrapePathId:    1,
		MediaType:       MediaTypeTvShow,
		MediaId:         media.ID,
		MediaSeasonId:   season.ID,
		MediaEpisodeId:  ep1.ID,
		Name:            "E01",
		TvshowFilesJson: `[{"file_name":"tvshow.nfo","path":"/shows/tvshow.nfo"}]`,
		SeasonFilesJson: `[{"file_name":"season.nfo","path":"/shows/Season 01/season.nfo"}]`,
	}
	sm2 := &ScrapeMediaFile{
		ScrapePathId:    1,
		MediaType:       MediaTypeTvShow,
		MediaId:         media.ID,
		MediaSeasonId:   season.ID,
		MediaEpisodeId:  ep2.ID,
		Name:            "E02",
		TvshowFilesJson: `[{"file_name":"tvshow.nfo","path":"/shows/tvshow.nfo"}]`,
		SeasonFilesJson: `[{"file_name":"season.nfo","path":"/shows/Season 01/season.nfo"}]`,
	}

	var mediaInArgsLen int
	if err := db.Db.Callback().Query().After("gorm:query").Register("inspect_scrape_relation_in", func(tx *gorm.DB) {
		if tx.Statement.Table == "media" && len(tx.Statement.Vars) > 0 {
			mediaInArgsLen = len(tx.Statement.Vars)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove("inspect_scrape_relation_in") })

	got, err := decodeScrapeMediaFiles(t.Context(), []*ScrapeMediaFile{sm1, sm2})
	if err != nil {
		t.Fatalf("decodeScrapeMediaFiles failed: %v", err)
	}
	if mediaInArgsLen != 1 {
		t.Fatalf("expected deduplicated MediaId IN list len=1, got %d", mediaInArgsLen)
	}
	if got[0].Media == nil || got[1].Media == nil || got[0].Media.ID != media.ID || got[1].Media.ID != media.ID {
		t.Fatalf("expected both files to share decoded media: %+v %+v", got[0].Media, got[1].Media)
	}
	if len(got[0].Media.Genres) != 1 || got[0].Media.Genres[0].Name != "剧情" {
		t.Fatalf("expected decoded Media.Genres, got %+v", got[0].Media.Genres)
	}
	if got[0].MediaSeason == nil || got[1].MediaSeason == nil || got[0].MediaSeason.ID != season.ID {
		t.Fatalf("expected decoded MediaSeason on both rows")
	}
	if got[0].MediaEpisode == nil || got[0].MediaEpisode.EpisodeNumber != 1 || got[1].MediaEpisode == nil || got[1].MediaEpisode.EpisodeNumber != 2 {
		t.Fatalf("expected distinct decoded MediaEpisode: ep1=%+v ep2=%+v", got[0].MediaEpisode, got[1].MediaEpisode)
	}
	if len(got[0].TvshowFiles) != 1 || len(got[0].SeasonFiles) != 1 {
		t.Fatalf("expected TvshowFiles/SeasonFiles decoded: %+v %+v", got[0].TvshowFiles, got[0].SeasonFiles)
	}
}

func TestScrapeMediaFileReScrapePersistenceHelpers(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	media := &Media{Name: "旧剧集"}
	if err := db.Db.Create(media).Error; err != nil {
		t.Fatal(err)
	}
	ep1 := &ScrapeMediaFile{
		ScrapePathId: 1,
		MediaType:    MediaTypeTvShow,
		MediaId:      media.ID,
		BatchNo:      "b1",
		TvshowPathId: "tv-1",
		Name:         "新剧集",
		Year:         2024,
		TmdbId:       100,
		Status:       ScrapeMediaStatusRenamed,
	}
	ep2 := &ScrapeMediaFile{
		ScrapePathId: 1,
		MediaType:    MediaTypeTvShow,
		MediaId:      media.ID,
		BatchNo:      "b1",
		TvshowPathId: "tv-1",
		Name:         "旧剧集",
		Year:         2020,
		TmdbId:       50,
		Status:       ScrapeMediaStatusRenamed,
	}
	otherPath := &ScrapeMediaFile{
		ScrapePathId: 2,
		MediaType:    MediaTypeTvShow,
		BatchNo:      "b1",
		TvshowPathId: "tv-1",
		Name:         "其他目录剧集",
		Status:       ScrapeMediaStatusRenamed,
	}
	for _, rec := range []*ScrapeMediaFile{ep1, ep2, otherPath} {
		if err := db.Db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := ep1.ApplyReScrapeRollback(); err != nil {
		t.Fatalf("ApplyReScrapeRollback failed: %v", err)
	}
	var gotEp2, gotOther ScrapeMediaFile
	_ = db.Db.First(&gotEp2, ep2.ID).Error
	_ = db.Db.First(&gotOther, otherPath.ID).Error
	if gotEp2.Status != ScrapeMediaStatusRollbacking || gotEp2.TmdbId != 100 {
		t.Fatalf("同目录同剧集应标记为回滚中: %+v", gotEp2)
	}
	if gotOther.Status != ScrapeMediaStatusRenamed || gotOther.Name != "其他目录剧集" {
		t.Fatalf("不同 scrape_path_id 的剧集不应被修改: %+v", gotOther)
	}
}

func TestScrapeMediaRemoveMovieTmpFileConcurrentSameDir(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	for _, tc := range []struct {
		name     string
		assignID bool
	}{
		{name: "isolated_by_id", assignID: true},
		{name: "shared_dir_zero_id_guarded", assignID: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			scrapeRoot := filepath.Join(root, "tmp", "刮削临时文件", "1", "电影或其他")
			destDir := filepath.Join(root, "dest", "dir_shared")
			if err := os.MkdirAll(scrapeRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(destDir, 0o700); err != nil {
				t.Fatal(err)
			}
			sp := &ScrapePath{
				BaseModel:    BaseModel{ID: 1},
				MediaType:    MediaTypeMovie,
				SourceType:   SourceTypeLocal,
				ScrapeType:   ScrapeTypeOnly,
				SourcePath:   filepath.Join(root, "dest"),
				SourcePathId: filepath.Join(root, "dest"),
			}

			const rounds = 20
			const movies = 10
			const workers = 8

			for round := range rounds {
				jobs := make(chan int, movies)
				for i := range movies {
					jobs <- i
				}
				close(jobs)

				errCh := make(chan error, movies)
				var wg sync.WaitGroup
				for range workers {
					wg.Go(func() {
						for idx := range jobs {
							var id uint
							if tc.assignID {
								id = uint(round*movies + idx + 1)
							}
							baseName := fmt.Sprintf("movie_%d_%d", round, idx)
							sm := &ScrapeMediaFile{
								BaseModel:        BaseModel{ID: id},
								ScrapePathId:     sp.ID,
								MediaType:        MediaTypeMovie,
								SourceType:       SourceTypeLocal,
								ScrapeType:       ScrapeTypeOnly,
								SourcePath:       sp.SourcePath,
								Path:             destDir,
								Name:             baseName,
								NewVideoBaseName: baseName,
								ScrapeRootPath:   scrapeRoot,
							}
							tmpDir := sm.GetTmpFullMoviePath()
							release, err := EnsureMovieTmpDir(tmpDir)
							if err != nil {
								errCh <- fmt.Errorf("EnsureMovieTmpDir(%s): %w", tmpDir, err)
								return
							}
							nfoName := sp.GetMovieRealName(sm, "nfo", "nfo")
							posterName := sp.GetMovieRealName(sm, "poster.jpg", "image")
							nfoPath := filepath.Join(tmpDir, nfoName)
							posterPath := filepath.Join(tmpDir, posterName)
							if err := os.WriteFile(nfoPath, []byte("<movie/>"), 0o600); err != nil {
								release()
								errCh <- fmt.Errorf("write nfo %s: %w", nfoPath, err)
								return
							}
							if err := os.WriteFile(posterPath, []byte("jpg"), 0o600); err != nil {
								release()
								errCh <- fmt.Errorf("write poster %s: %w", posterPath, err)
								return
							}
							if tc.assignID {
								entries, err := os.ReadDir(tmpDir)
								if err != nil {
									release()
									errCh <- fmt.Errorf("ReadDir %s: %w", tmpDir, err)
									return
								}
								if len(entries) != 2 {
									release()
									errCh <- fmt.Errorf("isolated dir %s expected 2 entries, got %d", tmpDir, len(entries))
									return
								}
							}
							if err := os.Rename(nfoPath, filepath.Join(destDir, nfoName)); err != nil {
								release()
								errCh <- fmt.Errorf("rename nfo %s: %w", nfoPath, err)
								return
							}
							if err := os.Rename(posterPath, filepath.Join(destDir, posterName)); err != nil {
								release()
								errCh <- fmt.Errorf("rename poster %s: %w", posterPath, err)
								return
							}
							release()
							sm.RemoveMovieTmpFile(sp, nil)
						}
					})
				}
				wg.Wait()
				close(errCh)
				for err := range errCh {
					t.Fatal(err)
				}
			}

			// 刮削根临时目录绝不能被误删，子目录应在所有并发任务结束后清理完毕。
			if _, err := os.Stat(scrapeRoot); err != nil {
				t.Fatalf("刮削根临时目录不应被删除：%v", err)
			}
			remaining, err := os.ReadDir(scrapeRoot)
			if err != nil {
				t.Fatal(err)
			}
			if len(remaining) != 0 {
				t.Fatalf("所有电影完成后应清理临时子目录，实际剩余 %d 个", len(remaining))
			}
		})
	}

	t.Run("never_removes_scrape_root", func(t *testing.T) {
		root := t.TempDir()
		scrapeRoot := filepath.Join(root, "tmp", "刮削临时文件", "1", "电影或其他")
		if err := os.MkdirAll(scrapeRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		sp := &ScrapePath{
			BaseModel:    BaseModel{ID: 1},
			MediaType:    MediaTypeMovie,
			SourceType:   SourceTypeLocal,
			ScrapeType:   ScrapeTypeOnly,
			SourcePath:   filepath.Join(root, "src"),
			SourcePathId: filepath.Join(root, "src"),
		}
		sm := &ScrapeMediaFile{
			ScrapePathId:   sp.ID,
			MediaType:      MediaTypeMovie,
			SourceType:     SourceTypeLocal,
			ScrapeType:     ScrapeTypeOnly,
			SourcePath:     sp.SourcePath,
			Path:           sp.SourcePath,
			ScrapeRootPath: scrapeRoot,
		}
		sm.RemoveMovieTmpFile(sp, nil)
		if _, err := os.Stat(scrapeRoot); err != nil {
			t.Fatalf("电影在来源根目录时不应删除 ScrapeRootPath：%v", err)
		}
	})
}

func TestScrapeMediaDeferredMovieTmpDirCleanupOnRelease(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	newCloudMovieFixture := func(t *testing.T, id uint) (string, *ScrapePath, *ScrapeMediaFile, string) {
		t.Helper()
		root := t.TempDir()
		scrapeRoot := filepath.Join(root, "tmp", "刮削临时文件", "1", "电影或其他")
		if err := os.MkdirAll(scrapeRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		sp := &ScrapePath{
			BaseModel:    BaseModel{ID: 1},
			MediaType:    MediaTypeMovie,
			SourceType:   SourceType115,
			ScrapeType:   ScrapeTypeScrapeAndRename,
			SourcePath:   "/cloud/src",
			SourcePathId: "src-root-id",
		}
		sm := &ScrapeMediaFile{
			BaseModel:      BaseModel{ID: id},
			ScrapePathId:   sp.ID,
			MediaType:      MediaTypeMovie,
			SourceType:     SourceType115,
			ScrapeType:     ScrapeTypeScrapeAndRename,
			SourcePath:     sp.SourcePath,
			Path:           "/cloud/src/movie",
			Name:           fmt.Sprintf("云端电影_%d", id),
			ScrapeRootPath: scrapeRoot,
		}
		tmpDir := sm.GetTmpFullMoviePath()
		return scrapeRoot, sp, sm, tmpDir
	}

	assertMapCleaned := func(t *testing.T, dir string) {
		t.Helper()
		key := movieTmpDirKey(dir)
		movieTmpDirs.mu.Lock()
		entry, exists := movieTmpDirs.entries[key]
		movieTmpDirs.mu.Unlock()
		if exists {
			t.Fatalf("目录释放后不应残留状态：entry=%+v key=%s", entry, key)
		}
	}

	t.Run("cleans_empty_movie_dir_immediately_on_final_release", func(t *testing.T) {
		scrapeRoot, sp, sm, tmpDir := newCloudMovieFixture(t, 42)
		releaseOuter := AcquireMovieTmpDir(tmpDir)
		releaseInner, err := EnsureMovieTmpDir(tmpDir)
		if err != nil {
			releaseOuter()
			t.Fatal(err)
		}
		nfoPath := filepath.Join(tmpDir, "movie.nfo")
		if err := os.WriteFile(nfoPath, []byte("<movie/>"), 0o600); err != nil {
			releaseInner()
			releaseOuter()
			t.Fatal(err)
		}

		// 模拟网盘快速上传完成：在 AcquireMovieTmpDir 仍持有期间并发删除临时文件并触发 RemoveMovieTmpFile。
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = os.Remove(nfoPath)
			sm.RemoveMovieTmpFile(sp, &DbUploadTask{LocalFullPath: nfoPath})
		}()
		<-done

		if _, err := os.Stat(tmpDir); err != nil {
			t.Fatalf("仍有活跃占用时不应提前删除目录：%v", err)
		}

		// 内层释放后外层仍持有，目录依然保留。
		releaseInner()
		releaseInner() // 幂等重复释放不得影响引用计数
		if _, err := os.Stat(tmpDir); err != nil {
			t.Fatalf("外层占用未释放前不应删除目录：%v", err)
		}

		// 外层释放瞬间应自动清理空的 movie_<id> 目录。
		releaseOuter()
		releaseOuter()
		if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
			t.Fatalf("最终 release() 后应自动清理空目录 %s，实际 err=%v", tmpDir, err)
		}
		if _, err := os.Stat(scrapeRoot); err != nil {
			t.Fatalf("刮削临时根目录不应被删除：%v", err)
		}
		assertMapCleaned(t, tmpDir)
	})

	t.Run("preserves_non_empty_dir_on_release_and_clears_state", func(t *testing.T) {
		_, sp, sm, tmpDir := newCloudMovieFixture(t, 43)
		release, err := EnsureMovieTmpDir(tmpDir)
		if err != nil {
			t.Fatal(err)
		}
		nfoPath := filepath.Join(tmpDir, "movie.nfo")
		posterPath := filepath.Join(tmpDir, "poster.jpg")
		if err := os.WriteFile(nfoPath, []byte("<movie/>"), 0o600); err != nil {
			release()
			t.Fatal(err)
		}
		if err := os.WriteFile(posterPath, []byte("jpg"), 0o600); err != nil {
			release()
			t.Fatal(err)
		}

		// 首文件上传完成并删除，但目录内仍有未上传的海报文件。
		_ = os.Remove(nfoPath)
		sm.RemoveMovieTmpFile(sp, &DbUploadTask{LocalFullPath: nfoPath})

		release()
		if _, err := os.Stat(posterPath); err != nil {
			t.Fatalf("非空目录及其剩余文件不应被删除：%v", err)
		}
		assertMapCleaned(t, tmpDir)

		// 最后一个文件上传完成后可正常回收空目录。
		_ = os.Remove(posterPath)
		sm.RemoveMovieTmpFile(sp, &DbUploadTask{LocalFullPath: posterPath})
		if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
			t.Fatalf("剩余文件删除后应回收空目录：%v", err)
		}
		assertMapCleaned(t, tmpDir)
	})

	t.Run("never_removes_scrape_root_on_deferred_release", func(t *testing.T) {
		scrapeRoot, sp, sm, _ := newCloudMovieFixture(t, 0)
		sm.ScrapeType = ScrapeTypeOnly
		sm.Path = sp.SourcePath
		release := AcquireMovieTmpDir(scrapeRoot)
		sm.RemoveMovieTmpFile(sp, nil)
		release()
		if _, err := os.Stat(scrapeRoot); err != nil {
			t.Fatalf("延迟清理绝不能删除 ScrapeRootPath：%v", err)
		}
		assertMapCleaned(t, scrapeRoot)
	})
}

func TestScrapeMediaMovieTmpDirPerKeyConcurrencyAndZeroLeak(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	assertEntriesEmpty := func(t *testing.T) {
		t.Helper()
		movieTmpDirs.mu.Lock()
		n := len(movieTmpDirs.entries)
		movieTmpDirs.mu.Unlock()
		if n != 0 {
			t.Fatalf("movieTmpDirs.entries 应全部回收，实际残留 %d 条", n)
		}
	}

	t.Run("distinct_dir_not_blocked_while_other_dir_locked", func(t *testing.T) {
		root := t.TempDir()
		scrapeRoot := filepath.Join(root, "tmp", "刮削临时文件", "1", "电影或其他")
		if err := os.MkdirAll(scrapeRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		dirA := filepath.Join(scrapeRoot, "movie_101")
		dirB := filepath.Join(scrapeRoot, "movie_102")
		keyA := movieTmpDirKey(dirA)

		// 模拟 dirA 正在执行耗时的目录级磁盘 syscall，持有其独立目录锁 entryA.mu。
		entryA := lockMovieTmpDir(keyA)
		entryAUnlocked := false
		defer func() {
			if !entryAUnlocked {
				unlockMovieTmpDir(keyA, entryA)
			}
		}()

		// 不同目录 dirB 必须可以并发完成创建、写入、释放与清理，不被 dirA 阻塞。
		doneB := make(chan error, 1)
		go func() {
			releaseB, err := EnsureMovieTmpDir(dirB)
			if err != nil {
				doneB <- err
				return
			}
			f := filepath.Join(dirB, "movie.nfo")
			if err := os.WriteFile(f, []byte("<movie/>"), 0o600); err != nil {
				releaseB()
				doneB <- err
				return
			}
			_ = os.Remove(f)
			releaseB()
			removeEmptyMovieTmpDir(dirB, scrapeRoot, "", "movie_102")
			doneB <- nil
		}()

		select {
		case err := <-doneB:
			if err != nil {
				t.Fatalf("dirB 并发执行失败：%v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("持有 dirA 目录锁时不应阻塞不同目录 dirB 的 EnsureMovieTmpDir/清理操作")
		}
		if _, err := os.Stat(dirB); !os.IsNotExist(err) {
			t.Fatalf("dirB 清理后应不存在，实际 err=%v", err)
		}

		// 同一目录 dirA 的竞争请求仍须串行等待 entryA.mu 释放。
		doneA := make(chan error, 1)
		go func() {
			releaseA, err := EnsureMovieTmpDir(dirA)
			if err != nil {
				doneA <- err
				return
			}
			releaseA()
			removeEmptyMovieTmpDir(dirA, scrapeRoot, "", "movie_101")
			doneA <- nil
		}()

		select {
		case err := <-doneA:
			t.Fatalf("同一目录 dirA 在目录锁释放前不应提前完成，err=%v", err)
		case <-time.After(50 * time.Millisecond):
		}

		entryAUnlocked = true
		unlockMovieTmpDir(keyA, entryA)

		select {
		case err := <-doneA:
			if err != nil {
				t.Fatalf("释放 dirA 目录锁后等待方执行失败：%v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("释放 dirA 目录锁后等待方未按预期恢复执行")
		}
		if _, err := os.Stat(dirA); !os.IsNotExist(err) {
			t.Fatalf("dirA 清理后应不存在，实际 err=%v", err)
		}
		assertEntriesEmpty(t)
	})

	t.Run("high_concurrency_multi_dir_and_deferred_cleanup_zero_leak", func(t *testing.T) {
		root := t.TempDir()
		scrapeRoot := filepath.Join(root, "tmp", "刮削临时文件", "2", "电影或其他")
		if err := os.MkdirAll(scrapeRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		sp := &ScrapePath{
			BaseModel:    BaseModel{ID: 2},
			MediaType:    MediaTypeMovie,
			SourceType:   SourceType115,
			ScrapeType:   ScrapeTypeScrapeAndRename,
			SourcePath:   "/cloud/src",
			SourcePathId: "src-root-id",
		}

		const totalMovies = 48
		const workers = 8
		jobs := make(chan int, totalMovies)
		for i := range totalMovies {
			jobs <- i + 1
		}
		close(jobs)

		errCh := make(chan error, totalMovies)
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for idx := range jobs {
					sm := &ScrapeMediaFile{
						BaseModel:      BaseModel{ID: uint(idx)},
						ScrapePathId:   sp.ID,
						MediaType:      MediaTypeMovie,
						SourceType:     SourceType115,
						ScrapeType:     ScrapeTypeScrapeAndRename,
						SourcePath:     sp.SourcePath,
						Path:           "/cloud/src/movie",
						Name:           fmt.Sprintf("并发电影_%d", idx),
						ScrapeRootPath: scrapeRoot,
					}
					tmpDir := sm.GetTmpFullMoviePath()
					releaseOuter := AcquireMovieTmpDir(tmpDir)
					releaseInner, err := EnsureMovieTmpDir(tmpDir)
					if err != nil {
						releaseOuter()
						errCh <- fmt.Errorf("EnsureMovieTmpDir(%s): %w", tmpDir, err)
						return
					}
					nfoPath := filepath.Join(tmpDir, "movie.nfo")
					if err := os.WriteFile(nfoPath, []byte("<movie/>"), 0o600); err != nil {
						releaseInner()
						releaseOuter()
						errCh <- fmt.Errorf("write %s: %w", nfoPath, err)
						return
					}

					// 并发触发上传完成回调：与 releaseInner/releaseOuter 竞态执行延迟清理或立即清理。
					var cleanWG sync.WaitGroup
					cleanWG.Go(func() {
						_ = os.Remove(nfoPath)
						sm.RemoveMovieTmpFile(sp, &DbUploadTask{LocalFullPath: nfoPath})
					})
					releaseInner()
					releaseOuter()
					cleanWG.Wait()
					sm.RemoveMovieTmpFile(sp, nil)
				}
			})
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}

		if _, err := os.Stat(scrapeRoot); err != nil {
			t.Fatalf("刮削临时根目录不应被删除：%v", err)
		}
		remaining, err := os.ReadDir(scrapeRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(remaining) != 0 {
			t.Fatalf("所有并发任务结束后应清空子目录，实际剩余 %d 个", len(remaining))
		}
		assertEntriesEmpty(t)
	})

	t.Run("mkdir_error_cleans_up_entry", func(t *testing.T) {
		root := t.TempDir()
		blocker := filepath.Join(root, "not_a_dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureMovieTmpDir(filepath.Join(blocker, "movie_999")); err == nil {
			t.Fatal("父路径为普通文件时 EnsureMovieTmpDir 应返回错误")
		}
		assertEntriesEmpty(t)
	})
}

func TestScrapeMediaRemoveTvShowTmpFileGuards(t *testing.T) {
	t.Run("never_removes_scrape_root", func(t *testing.T) {
		setupScrapeMediaModelTestDB(t)
		scrapeRoot := filepath.Join(t.TempDir(), "scrape-root")
		if err := os.MkdirAll(scrapeRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		sm := &ScrapeMediaFile{
			ScrapePathId:   1,
			MediaType:      MediaTypeTvShow,
			ScrapeType:     ScrapeTypeScrapeAndRename,
			TmdbId:         1001,
			BatchNo:        "batch-root",
			Name:           "RootShow",
			NewPathName:    "", // makes GetTmpFullTvshowPath() == ScrapeRootPath
			Status:         ScrapeMediaStatusRenamed,
			ScrapeRootPath: scrapeRoot,
		}
		if err := db.Db.Create(sm).Error; err != nil {
			t.Fatal(err)
		}
		sm.RemoveTvShowTmpFile(&ScrapePath{BaseModel: BaseModel{ID: 1}}, nil)
		if _, err := os.Stat(scrapeRoot); err != nil {
			t.Fatalf("RemoveTvShowTmpFile must never remove ScrapeRootPath: %v", err)
		}
	})

	t.Run("does_not_delete_on_readdir_error", func(t *testing.T) {
		setupScrapeMediaModelTestDB(t)
		scrapeRoot := filepath.Join(t.TempDir(), "scrape-root")
		if err := os.MkdirAll(scrapeRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		regularFilePath := filepath.Join(scrapeRoot, "not-a-dir")
		if err := os.WriteFile(regularFilePath, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
		sm := &ScrapeMediaFile{
			ScrapePathId:   1,
			MediaType:      MediaTypeTvShow,
			ScrapeType:     ScrapeTypeScrapeAndRename,
			TmdbId:         1002,
			BatchNo:        "batch-file",
			Name:           "NotADirShow",
			NewPathName:    "not-a-dir",
			Status:         ScrapeMediaStatusRenamed,
			ScrapeRootPath: scrapeRoot,
		}
		if err := db.Db.Create(sm).Error; err != nil {
			t.Fatal(err)
		}
		sm.RemoveTvShowTmpFile(&ScrapePath{BaseModel: BaseModel{ID: 1}}, nil)
		if _, err := os.Stat(regularFilePath); err != nil {
			t.Fatalf("RemoveTvShowTmpFile deleted target when os.ReadDir returned an error: %v", err)
		}
	})

	t.Run("removes_empty_tvshow_subdir_and_keeps_non_empty", func(t *testing.T) {
		setupScrapeMediaModelTestDB(t)
		scrapeRoot := filepath.Join(t.TempDir(), "scrape-root")
		emptyDir := filepath.Join(scrapeRoot, "EmptyShow")
		nonEmptyDir := filepath.Join(scrapeRoot, "NonEmptyShow")
		if err := os.MkdirAll(emptyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(nonEmptyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		remainingFile := filepath.Join(nonEmptyDir, "tvshow.nfo")
		if err := os.WriteFile(remainingFile, []byte("<tvshow/>"), 0o600); err != nil {
			t.Fatal(err)
		}

		emptySM := &ScrapeMediaFile{
			ScrapePathId:   1,
			MediaType:      MediaTypeTvShow,
			ScrapeType:     ScrapeTypeScrapeAndRename,
			TmdbId:         1003,
			BatchNo:        "batch-empty",
			Name:           "EmptyShow",
			NewPathName:    "EmptyShow",
			Status:         ScrapeMediaStatusRenamed,
			ScrapeRootPath: scrapeRoot,
		}
		nonEmptySM := &ScrapeMediaFile{
			ScrapePathId:   1,
			MediaType:      MediaTypeTvShow,
			ScrapeType:     ScrapeTypeScrapeAndRename,
			TmdbId:         1004,
			BatchNo:        "batch-non-empty",
			Name:           "NonEmptyShow",
			NewPathName:    "NonEmptyShow",
			Status:         ScrapeMediaStatusRenamed,
			ScrapeRootPath: scrapeRoot,
		}
		if err := db.Db.Create(emptySM).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(nonEmptySM).Error; err != nil {
			t.Fatal(err)
		}

		sp := &ScrapePath{BaseModel: BaseModel{ID: 1}}
		emptySM.RemoveTvShowTmpFile(sp, nil)
		nonEmptySM.RemoveTvShowTmpFile(sp, nil)

		if _, err := os.Stat(emptyDir); !os.IsNotExist(err) {
			t.Fatalf("expected empty tvshow subdir to be removed, got err=%v", err)
		}
		if _, err := os.Stat(remainingFile); err != nil {
			t.Fatalf("expected non-empty tvshow subdir and file to be preserved: %v", err)
		}
		if _, err := os.Stat(scrapeRoot); err != nil {
			t.Fatalf("expected scrapeRoot to remain intact: %v", err)
		}
	})
}

func TestScrapeMediaFileFailureRedactsCredentialsInDBAndNotifications(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	prevHooks := registeredNotificationHooks.Load()
	var (
		mu      sync.Mutex
		notices []*Notification
	)
	RegisterNotificationHooks(NotificationHooks{
		Enqueue: func(notif *Notification) {
			mu.Lock()
			notices = append(notices, notif)
			mu.Unlock()
		},
	})
	t.Cleanup(func() {
		registeredNotificationHooks.Store(prevHooks)
	})

	const (
		tmdbKey     = "TMDB_SECRET_KEY_987654"
		baiduToken  = "BAIDU_ACCESS_TOKEN_123456"
		proxySecret = "proxyuser:proxypass999"
	)
	rawReason := fmt.Sprintf(
		`Get "https://api.themoviedb.org/3/movie/1?api_key=%s": proxyconnect tcp: dial tcp http://%s@proxy.internal:8080; baidu="https://pan.baidu.com/rest/2.0/xpan/file?access_token=%s"`,
		tmdbKey, proxySecret, baiduToken,
	)

	sm := &ScrapeMediaFile{
		ScrapePathId: 1,
		Name:         "脱敏测试影片",
		Status:       ScrapeMediaStatusScraping,
	}
	if err := db.Db.Create(sm).Error; err != nil {
		t.Fatal(err)
	}

	sm.Failed(rawReason)
	var savedScrapeFail ScrapeMediaFile
	if err := db.Db.First(&savedScrapeFail, sm.ID).Error; err != nil {
		t.Fatal(err)
	}

	sm.RenameFailed(rawReason)
	var savedRenameFail ScrapeMediaFile
	if err := db.Db.First(&savedRenameFail, sm.ID).Error; err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	captured := append([]*Notification(nil), notices...)
	mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("captured notifications = %d, want 2", len(captured))
	}

	checks := map[string]string{
		"db_failed":           savedScrapeFail.FailedReason,
		"db_rename_failed":    savedRenameFail.FailedReason,
		"notif_failed":        captured[0].Content,
		"notif_rename_failed": captured[1].Content,
	}
	for label, text := range checks {
		for _, secret := range []string{tmdbKey, baiduToken, proxySecret, "proxypass999"} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s leaked secret %q in %q", label, secret, text)
			}
		}
	}
}

func TestMediaEpisodeSaveAndDecodeJsonPersistsSubtitleFiles(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	media := &Media{Name: "测试剧集", MediaType: MediaTypeTvShow}
	if err := db.Db.Create(media).Error; err != nil {
		t.Fatal(err)
	}
	season := &MediaSeason{MediaId: media.ID, SeasonNumber: 1, SeasonName: "Season 1"}
	if err := db.Db.Create(season).Error; err != nil {
		t.Fatal(err)
	}
	ep := &MediaEpisode{
		MediaId:       media.ID,
		MediaSeasonId: season.ID,
		SeasonNumber:  1,
		EpisodeNumber: 1,
		EpisodeName:   "Pilot",
		SubtitleFiles: []*MediaMetaFiles{
			{
				FileName: "Show - S01E01.zh.srt",
				FileId:   "/dest/Show/Season 01/Show - S01E01.zh.srt",
				PickCode: "pc-sub-1",
			},
			{
				FileName: "Show - S01E01.en.ass",
				FileId:   "/dest/Show/Season 01/Show - S01E01.en.ass",
				PickCode: "pc-sub-2",
			},
		},
	}
	ep.Save()
	if ep.ID == 0 {
		t.Fatal("MediaEpisode.Save() did not persist episode")
	}
	if ep.SubtitleFileJson == "" {
		t.Fatal("MediaEpisode.Save() did not serialize SubtitleFiles into SubtitleFileJson")
	}

	// 1. 直接从 DB 重新加载并调用 DecodeJson() 验证往返一致性。
	var reloaded MediaEpisode
	if err := db.Db.First(&reloaded, ep.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.SubtitleFileJson == "" {
		t.Fatal("reloaded MediaEpisode.SubtitleFileJson is empty in DB")
	}
	reloaded.DecodeJson()
	if len(reloaded.SubtitleFiles) != 2 ||
		reloaded.SubtitleFiles[0].FileName != "Show - S01E01.zh.srt" ||
		reloaded.SubtitleFiles[0].FileId != "/dest/Show/Season 01/Show - S01E01.zh.srt" ||
		reloaded.SubtitleFiles[0].PickCode != "pc-sub-1" ||
		reloaded.SubtitleFiles[1].FileName != "Show - S01E01.en.ass" {
		t.Fatalf("reloaded MediaEpisode.SubtitleFiles mismatch: %+v", reloaded.SubtitleFiles)
	}

	// 2. 通过 GetMediaEpisodeById 与 ScrapeMediaFile.QueryRelation() 校验重载路径。
	byID, err := GetMediaEpisodeById(ep.ID)
	if err != nil || byID == nil || len(byID.SubtitleFiles) != 2 || byID.SubtitleFiles[1].PickCode != "pc-sub-2" {
		t.Fatalf("GetMediaEpisodeById() failed to decode SubtitleFiles: ep=%+v err=%v", byID, err)
	}
	sm := &ScrapeMediaFile{
		ScrapePathId:   1,
		MediaType:      MediaTypeTvShow,
		MediaId:        media.ID,
		MediaSeasonId:  season.ID,
		MediaEpisodeId: ep.ID,
		Name:           "Show S01E01",
	}
	if err := db.Db.Create(sm).Error; err != nil {
		t.Fatal(err)
	}
	sm.QueryRelation()
	if sm.MediaEpisode == nil || len(sm.MediaEpisode.SubtitleFiles) != 2 || sm.MediaEpisode.SubtitleFiles[0].FileId != "/dest/Show/Season 01/Show - S01E01.zh.srt" {
		t.Fatalf("QueryRelation() failed to restore MediaEpisode.SubtitleFiles: %+v", sm.MediaEpisode)
	}

	// 3. 清空字幕后再次保存与非法 JSON 降级保护。
	ep.SubtitleFiles = nil
	ep.Save()
	cleared, err := GetMediaEpisodeById(ep.ID)
	if err != nil || cleared == nil || len(cleared.SubtitleFiles) != 0 {
		t.Fatalf("clearing SubtitleFiles should persist empty list, got ep=%+v err=%v", cleared, err)
	}
	corrupted := MediaEpisode{SubtitleFileJson: "{invalid-json"}
	corrupted.DecodeJson()
	if corrupted.SubtitleFiles == nil || len(corrupted.SubtitleFiles) != 0 {
		t.Fatalf("malformed SubtitleFileJson should fall back to empty slice, got %+v", corrupted.SubtitleFiles)
	}
}

func TestScrapeMediaBatchOperationsChunkLargeIDLists(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	// 创建 600 条带关联元数据的记录（跨 500 条分片边界），并拼装 35,000 个 ID（超过 SQLite 32,766 变量上限）。
	const realCount = 600
	const totalIDs = 35000

	medias := make([]*Media, realCount)
	for i := range realCount {
		medias[i] = &Media{Name: fmt.Sprintf("Movie %d", i+1), Status: MediaStatusScraped}
	}
	if err := db.Db.CreateInBatches(medias, 500).Error; err != nil {
		t.Fatal(err)
	}

	files := make([]*ScrapeMediaFile, realCount)
	for i := range realCount {
		files[i] = &ScrapeMediaFile{
			ScrapePathId: 1,
			MediaType:    MediaTypeMovie,
			MediaId:      medias[i].ID,
			Name:         fmt.Sprintf("Movie %d", i+1),
			Status:       ScrapeMediaStatusRenameFailed,
			FailedReason: "boom",
		}
	}
	if err := db.Db.CreateInBatches(files, 500).Error; err != nil {
		t.Fatal(err)
	}

	ids := make([]uint, 0, totalIDs)
	for _, f := range files {
		ids = append(ids, f.ID)
	}
	for i := realCount; i < totalIDs; i++ {
		ids = append(ids, uint(100000+i))
	}

	// 1. GetScrapeMediaFilesByIds 必须分批查询主表与关联表，并维持 id DESC 排序。
	loaded, err := GetScrapeMediaFilesByIds(t.Context(), ids)
	if err != nil {
		t.Fatalf("GetScrapeMediaFilesByIds(%d IDs) failed: %v", len(ids), err)
	}
	if len(loaded) != realCount {
		t.Fatalf("GetScrapeMediaFilesByIds returned %d rows, want %d", len(loaded), realCount)
	}
	for i := 1; i < len(loaded); i++ {
		if loaded[i-1].ID <= loaded[i].ID {
			t.Fatalf("expected descending ID order at index %d: prev=%d curr=%d", i, loaded[i-1].ID, loaded[i].ID)
		}
	}
	if loaded[0].Media == nil || loaded[len(loaded)-1].Media == nil {
		t.Fatal("expected decoded Media relations on chunked result")
	}

	// 2. RenameFailedScrapeRecords 必须分批更新主表及关联 Media 状态。
	if err := RenameFailedScrapeRecords(ids); err != nil {
		t.Fatalf("RenameFailedScrapeRecords(%d IDs) failed: %v", len(ids), err)
	}
	var scannedCount int64
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("status = ? AND failure_reason = ''", ScrapeMediaStatusScanned).Count(&scannedCount).Error; err != nil {
		t.Fatal(err)
	}
	if scannedCount != realCount {
		t.Fatalf("scanned scrape_media_files count = %d, want %d", scannedCount, realCount)
	}
	var resetMediaCount int64
	if err := db.Db.Model(&Media{}).Where("status = ?", MediaStatusUnScraped).Count(&resetMediaCount).Error; err != nil {
		t.Fatal(err)
	}
	if resetMediaCount != realCount {
		t.Fatalf("reset media count = %d, want %d", resetMediaCount, realCount)
	}

	// 3. ClearFailedScrapeRecords 必须分批查询并删除记录与孤儿元数据。
	if err := ClearFailedScrapeRecords(ids); err != nil {
		t.Fatalf("ClearFailedScrapeRecords(%d IDs) failed: %v", len(ids), err)
	}
	var remainingFiles, remainingMedia int64
	if err := db.Db.Model(&ScrapeMediaFile{}).Count(&remainingFiles).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&Media{}).Count(&remainingMedia).Error; err != nil {
		t.Fatal(err)
	}
	if remainingFiles != 0 || remainingMedia != 0 {
		t.Fatalf("expected 0 remaining rows after ClearFailedScrapeRecords, got files=%d media=%d", remainingFiles, remainingMedia)
	}
}

func TestGetScrapePathStatsByPathIDsEmptyAndPopulated(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	// 1. 空入参与空表安全返回
	emptyStats, err := GetScrapePathStatsByPathIDs(t.Context(), nil)
	if err != nil || len(emptyStats) != 0 {
		t.Fatalf("空 pathIDs 异常：stats=%+v err=%v", emptyStats, err)
	}
	noRowStats, err := GetScrapePathStatsByPathIDs(t.Context(), []uint{10, 20})
	if err != nil || len(noRowStats) != 0 {
		t.Fatalf("空表查询异常：stats=%+v err=%v", noRowStats, err)
	}

	// 2. 多目录混合状态单次 GROUP BY 聚合
	t1 := int64(1_750_000_001_000)
	t2 := int64(1_750_000_009_000)
	t3 := int64(1_750_000_005_000)
	seed := []ScrapeMediaFile{
		{ScrapePathId: 10, Name: "m1", Status: ScrapeMediaStatusScraped, ScrapeTime: t1},
		{ScrapePathId: 10, Name: "m2", Status: ScrapeMediaStatusRenamed, ScrapeTime: t1, RenameTime: t2},
		{ScrapePathId: 10, Name: "m3", Status: ScrapeMediaStatusScrapeFailed, ScrapeTime: t3},
		{ScrapePathId: 10, Name: "m4", Status: ScrapeMediaStatusRenameFailed, RenameTime: t1},
		{ScrapePathId: 10, Name: "m5", Status: ScrapeMediaStatusIgnore},
		{ScrapePathId: 20, Name: "m6", Status: ScrapeMediaStatusUnscanned},
	}
	if err := db.Db.Create(&seed).Error; err != nil {
		t.Fatalf("写入刮削测试数据失败：%v", err)
	}

	var queryCount int
	const cb = "test:count_scrape_path_stats_queries"
	if err := db.Db.Callback().Row().Before("gorm:row").Register(cb, func(tx *gorm.DB) {
		queryCount++
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Row().Remove(cb) })

	stats, err := GetScrapePathStatsByPathIDs(t.Context(), []uint{10, 20, 30})
	if err != nil {
		t.Fatalf("GetScrapePathStatsByPathIDs() error = %v", err)
	}
	if queryCount != 1 {
		t.Fatalf("期望单次 GROUP BY 查询，实际执行 %d 次", queryCount)
	}

	s10 := stats[10]
	if s10.LastScrapeAt != t2 || s10.SuccessCount != 2 || s10.FailedCount != 2 {
		t.Fatalf("目录 10 统计异常：%+v，期望 LastScrapeAt=%d Success=2 Failed=2", s10, t2)
	}
	s20 := stats[20]
	if s20.LastScrapeAt != 0 || s20.SuccessCount != 0 || s20.FailedCount != 0 {
		t.Fatalf("目录 20 统计异常：%+v，期望全 0", s20)
	}
	if _, exists := stats[30]; exists {
		t.Fatalf("无记录目录 30 不应出现在聚合结果中：%+v", stats[30])
	}

	// 3. 单列为 SQL NULL 时 COALESCE 仍能保留另一列非空毫秒时间戳
	tNullCase := int64(1_750_000_020_000)
	if err := db.Db.Exec(
		"INSERT INTO scrape_media_files (scrape_path_id, name, status, scraped_at, renamed_at) VALUES (?, ?, ?, ?, NULL)",
		uint(40), "null-renamed", string(ScrapeMediaStatusScraped), tNullCase,
	).Error; err != nil {
		t.Fatalf("写入含 SQL NULL 时间戳测试记录失败：%v", err)
	}
	nullStats, err := GetScrapePathStatsByPathIDs(t.Context(), []uint{40})
	if err != nil {
		t.Fatalf("含 SQL NULL 列聚合查询失败：%v", err)
	}
	if got := nullStats[40]; got.LastScrapeAt != tNullCase || got.SuccessCount != 1 || got.FailedCount != 0 {
		t.Fatalf("含 SQL NULL 列聚合统计异常：%+v，期望 LastScrapeAt=%d Success=1 Failed=0", got, tNullCase)
	}
}
