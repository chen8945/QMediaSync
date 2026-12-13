package models

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/postgres"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/platform/testfs"
	syncscope "qmediasync/internal/syncscope"
)

func TestSyncPositionCacheColdHotAndContentUpdate(t *testing.T) {
	sp := setupSyncScopeTest(t)
	testSyncPositionCacheColdHot(t, sp)
}

func TestSameSyncFilePosition(t *testing.T) {
	base := SyncFile{SyncPathId: 1, SourceType: SourceType115, AccountId: 2, RemoteDirPath: "/remote", LocalFilePath: "F:/STRM/Show/E01.strm"}
	for _, tt := range []struct {
		name        string
		change      func(*SyncFile)
		samePOSIX   bool
		sameWindows bool
	}{
		{"same", func(*SyncFile) {}, true, true},
		{"content", func(f *SyncFile) { f.ModifiedAt++; f.FileSize++; f.ContentSHA1 = "new" }, true, true},
		{"native", func(f *SyncFile) { f.LocalFilePath = `F:\STRM\Show\E01.strm` }, false, true},
		{"repeated", func(f *SyncFile) { f.LocalFilePath = `F:\\STRM/\Show//E01.strm` }, false, true},
		{"move", func(f *SyncFile) { f.LocalFilePath = "F:/STRM/Other/E01.strm" }, false, false},
		{"case", func(f *SyncFile) { f.LocalFilePath = "F:/STRM/show/E01.strm" }, false, false},
		{"dots", func(f *SyncFile) { f.LocalFilePath = "F:/STRM/./Show/E01.strm" }, false, false},
		{"trailing", func(f *SyncFile) { f.LocalFilePath += "/" }, false, false},
		{"leading", func(f *SyncFile) { f.LocalFilePath = "/" + f.LocalFilePath }, false, false},
		{"namespace", func(f *SyncFile) { f.LocalFilePath = `\\?\F:\STRM\Show\E01.strm` }, false, false},
		{"root", func(f *SyncFile) { f.SyncPathId++ }, false, false},
		{"source", func(f *SyncFile) { f.SourceType = SourceTypeBaiduPan }, false, false},
		{"account", func(f *SyncFile) { f.AccountId++ }, false, false},
		{"remote", func(f *SyncFile) { f.RemoteDirPath = "/elsewhere" }, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next := base
			tt.change(&next)
			want := tt.samePOSIX
			if filepath.Separator == '\\' {
				want = tt.sameWindows
			}
			if SameSyncFilePosition(&base, &next) != want || SameSyncFilePosition(&next, &base) != want {
				t.Fatalf("position comparison=%+v, want same=%v", next, want)
			}
		})
	}
	if SameSyncFilePosition(nil, &base) || SameSyncFilePosition(&base, nil) || SameSyncFilePosition(nil, nil) {
		t.Fatal("missing position must not match")
	}
}

func TestSyncPositionCacheReusesSeparatorOnlySave(t *testing.T) {
	if filepath.Separator != '\\' {
		t.Skip("Windows 路径表示与实际范围保护")
	}
	sp := setupSyncScopeTest(t)
	outside := t.TempDir()
	file := SyncFile{SyncPathId: sp.ID, SourceType: sp.SourceType, AccountId: sp.AccountId,
		RemoteDirPath: sp.RemotePath, LocalFilePath: filepath.Join(outside, "episode.strm")}
	if err := db.Db.Create(&file).Error; err != nil {
		t.Fatal(err)
	}
	_, release, err := AcquireSyncPathScope(t.Context(), sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	release()
	version := syncPositionVersion()
	file.LocalFilePath = filepath.ToSlash(file.LocalFilePath)
	if err := SaveSyncFilePosition(db.Db, &file); err != nil {
		t.Fatal(err)
	}
	if syncPositionVersion() != version {
		t.Fatal("separator-only save discarded warm positions")
	}
	busy, err := syncscope.Acquire(t.Context(), syncscope.Scope{LocalPath: outside})
	if err != nil {
		t.Fatal(err)
	}
	defer busy()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, release, err = AcquireSyncPathScope(ctx, sp.ID)
	if release != nil {
		release()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cached old spelling no longer protects the same actual directory: %v", err)
	}
}

func testSyncPositionCacheColdHot(t *testing.T, sp *SyncPath) {
	file := &SyncFile{SyncPathId: sp.ID, SourceType: sp.SourceType, AccountId: sp.AccountId, RemoteDirPath: sp.RemotePath, LocalFilePath: filepath.Join(sp.GetFullLocalPath(), "movie.strm")}
	if err := SaveSyncFilePosition(db.Db, file); err != nil {
		t.Fatal(err)
	}
	queries := 0
	if err := db.Db.Callback().Query().After("gorm:query").Register("count_positions", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_files" {
			if _, ok := tx.Statement.Dest.(*[]SyncFile); ok {
				queries++
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Query().Remove("count_positions")
	acquire := func() {
		t.Helper()
		_, release, err := AcquireSyncPathScope(t.Context(), sp.ID)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	acquire()
	if queries != 1 {
		t.Fatalf("cold queries=%d", queries)
	}
	acquire()
	if queries != 1 {
		t.Fatalf("hot queries=%d", queries)
	}
	file.ModifiedAt++
	file.FileSize++
	file.ContentSHA1 = "changed"
	if err := SaveSyncFilePosition(db.Db, file); err != nil {
		t.Fatal(err)
	}
	acquire()
	if queries != 1 {
		t.Fatalf("content-only update discarded cache: %d", queries)
	}
	file.LocalFilePath = filepath.Join(t.TempDir(), "moved.strm")
	if err := SaveSyncFilePosition(db.Db, file); err != nil {
		t.Fatal(err)
	}
	acquire()
	if queries != 2 {
		t.Fatalf("move must rebuild: %d", queries)
	}
	finish := BeginSyncPositionMutation()
	err := db.Db.Delete(file).Error
	finish()
	if err != nil {
		t.Fatal(err)
	}
	acquire()
	if queries != 3 {
		t.Fatalf("delete must rebuild: %d", queries)
	}
}

func TestSyncPositionCacheRevalidatesSymlinkAcrossRounds(t *testing.T) {
	sp := setupSyncScopeTest(t)
	root := sp.GetFullLocalPath()
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked")
	if err := os.Mkdir(link, 0755); err != nil {
		t.Fatal(err)
	}
	file := &SyncFile{SyncPathId: sp.ID, SourceType: sp.SourceType, AccountId: sp.AccountId, RemoteDirPath: sp.RemotePath, LocalFilePath: filepath.Join(link, "file.strm")}
	if err := SaveSyncFilePosition(db.Db, file); err != nil {
		t.Fatal(err)
	}
	_, release, err := AcquireSyncPathScope(t.Context(), sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	testfs.Symlink(t, outside, link)
	busy, err := syncscope.Acquire(t.Context(), syncscope.Scope{LocalPath: outside})
	if err != nil {
		t.Fatal(err)
	}
	defer busy()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, release, err = AcquireSyncPathScope(ctx, sp.ID)
	if release != nil {
		release()
	}
	if err == nil {
		t.Fatal("cached logical path skipped moved symlink")
	}
}

func TestSyncPositionCacheRejectsBuildDuringMutation(t *testing.T) {
	sp := setupSyncScopeTest(t)
	count := 0
	if err := db.Db.Callback().Query().After("gorm:query").Register("mutate_during_positions", func(tx *gorm.DB) {
		if tx.Statement.Table != "sync_files" {
			return
		}
		count++
		if count == 1 {
			finish := BeginSyncPositionMutation()
			finish()
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Query().Remove("mutate_during_positions")
	_, release, err := AcquireSyncPathScope(t.Context(), sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if count != 2 {
		t.Fatalf("must discard interrupted build, queries=%d", count)
	}
}

func TestSyncPositionCachePostgres(t *testing.T) {
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN")
	}
	conn, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	schema := fmt.Sprintf("qms_scope_%d", time.Now().UnixNano())
	if err := conn.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	previous := db.Db
	db.Db = conn
	t.Cleanup(func() { db.Db = previous; conn.Exec("DROP SCHEMA " + schema + " CASCADE"); sqlDB.Close() })
	if err := conn.Exec("SET search_path TO " + schema).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.AutoMigrate(&SyncPath{}, &SyncFile{}); err != nil {
		t.Fatal(err)
	}
	sp := &SyncPath{SourceType: SourceType115, AccountId: 1, BaseCid: "root", LocalPath: t.TempDir(), RemotePath: "/movies"}
	if err := conn.Create(sp).Error; err != nil {
		t.Fatal(err)
	}
	testSyncPositionCacheColdHot(t, sp)
}

func TestSyncPositionCacheChecksVersionAfterAcquire(t *testing.T) {
	sp := setupSyncScopeTest(t)
	reads := 0
	if err := db.Db.Callback().Query().After("gorm:query").Register("mutate_after_scope_acquired", func(tx *gorm.DB) {
		if tx.Statement.Table != "sync_paths" {
			return
		}
		reads++
		// 无实际等待时，取得许可后的配置重读期间仍可能发生位置提交。
		if reads == 2 {
			finish := BeginSyncPositionMutation()
			finish()
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Query().Remove("mutate_after_scope_acquired")
	_, release, err := AcquireSyncPathScope(t.Context(), sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if reads != 4 {
		t.Fatalf("acquired scope must retry version change: reads=%d", reads)
	}
}

func TestSaveSyncFilePositionLocalPathFormat(t *testing.T) {
	for _, tt := range []struct {
		name, path, windows string
	}{
		{"native", `F:\STRM\Show\E01.strm`, "F:/STRM/Show/E01.strm"},
		{"repeated-backslash", `F:\\STRM\\Show\\E01.strm`, "F:/STRM/Show/E01.strm"},
		{"repeated-slash", "F://STRM//Show//E01.strm", "F:/STRM/Show/E01.strm"},
		{"mixed", `F:\/STRM/\Show\\E01.strm`, "F:/STRM/Show/E01.strm"},
		{"slash", "F:/STRM/Show/E01.strm", "F:/STRM/Show/E01.strm"},
		{"names", `f:\STRM\剧集\Episode A.strm`, "f:/STRM/剧集/Episode A.strm"},
		{"unc", `\\NAS\Media\Show\E01.strm`, "//NAS/Media/Show/E01.strm"},
		{"unc-repeated", `\\NAS\\Media\\Show\\E01.strm`, "//NAS/Media/Show/E01.strm"},
		{"single-root", `\STRM\\Show\E01.strm`, "/STRM/Show/E01.strm"},
		{"nonstandard-leading", `\\\NAS\\Media\E01.strm`, "///NAS/Media/E01.strm"},
		{"extended", `\\?\F:\\STRM\\Show\E01.strm`, `\\?\F:\\STRM\\Show\E01.strm`},
		{"device", `\\.\F:\\STRM\E01.strm`, `\\.\F:\\STRM\E01.strm`},
		{"nt-namespace", `\??\F:\\STRM\E01.strm`, `\??\F:\\STRM\E01.strm`},
		{"namespace-variant", `//?\F:\\STRM\E01.strm`, `//?\F:\\STRM\E01.strm`},
		{"trailing", `F:\STRM\\`, "F:/STRM/"},
		{"drive-root", `F:\\`, "F:/"},
		{"drive-relative", `F:Show\\E01.strm`, "F:Show/E01.strm"},
		{"dots", `F:\\STRM\.\Show\\..\\Other\E01.strm`, "F:/STRM/./Show/../Other/E01.strm"},
		{"relative", `Show\\E01.strm`, "Show/E01.strm"},
		{"posix-backslash", `/data/STRM/Show/Episode\A.strm`, "/data/STRM/Show/Episode/A.strm"},
		{"posix-repeated-slash", "/data/STRM//Show/E01.strm", "/data/STRM/Show/E01.strm"},
		{"empty", "", ""},
	} {
		t.Run("insert/"+tt.name, func(t *testing.T) {
			sp := setupSyncScopeTest(t)
			file := &SyncFile{SyncPathId: sp.ID, SourceType: sp.SourceType, AccountId: sp.AccountId,
				FileId: "video", FileName: "E01.mkv", RemoteDirPath: sp.RemotePath, LocalFilePath: tt.path, Uploaded: true}
			if err := SaveSyncFilePosition(db.Db, file); err != nil {
				t.Fatal(err)
			}
			want := tt.path
			if filepath.Separator == '\\' {
				want = tt.windows
			}
			var got SyncFile
			if err := db.Db.First(&got, file.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.LocalFilePath != want || file.LocalFilePath != want || got.ID == 0 || !got.Uploaded || got.FileName != "E01.mkv" {
				t.Fatalf("saved=%+v object path=%q, want path=%q", got, file.LocalFilePath, want)
			}
		})
	}
	for _, tt := range []struct {
		name, previous, next, windows string
		sameWindows                   bool
	}{
		{"native-to-slash", `F:\STRM\Show\E01.strm`, "F:/STRM/Show/E01.strm", "F:/STRM/Show/E01.strm", true},
		{"slash-to-native", "F:/STRM/Show/E01.strm", `F:\STRM\Show\E01.strm`, "F:/STRM/Show/E01.strm", true},
		{"repeated-to-slash", `F:\\STRM\\Show\\E01.strm`, "F:/STRM/Show/E01.strm", "F:/STRM/Show/E01.strm", true},
		{"slash-to-repeated", "F:/STRM/Show/E01.strm", `F:\\STRM\\Show\\E01.strm`, "F:/STRM/Show/E01.strm", true},
		{"unc-alias", `\\NAS\\Media\\E01.strm`, "//NAS/Media/E01.strm", "//NAS/Media/E01.strm", true},
		{"move", `F:\STRM\Show\E01.strm`, `F:\\STRM\\Other\\E02.strm`, "F:/STRM/Other/E02.strm", false},
		{"case-change", `F:\STRM\Show\Movie.strm`, `F:\STRM\Show\movie.strm`, "F:/STRM/Show/movie.strm", false},
		{"namespace-alias-keeps-next", `\\?\F:\STRM\E01.strm`, "//?/F:/STRM/E01.strm", "//?/F:/STRM/E01.strm", false},
	} {
		t.Run("update/"+tt.name, func(t *testing.T) {
			sp := setupSyncScopeTest(t)
			old := SyncFile{SyncPathId: sp.ID, SourceType: sp.SourceType, AccountId: sp.AccountId,
				FileId: "video", FileName: "E01.mkv", RemoteDirPath: sp.RemotePath, LocalFilePath: tt.previous, Uploaded: true}
			if err := db.Db.Create(&old).Error; err != nil {
				t.Fatal(err)
			}
			frozen := EmbyFrozenFile{SyncFileID: old.ID, FileCreatedAt: old.CreatedAt, SyncPathID: old.SyncPathId,
				SourceType: old.SourceType, AccountID: old.AccountId, FileID: old.FileId, FileName: old.FileName,
				Path: old.RemoteDirPath, LocalFilePath: old.LocalFilePath}
			if _, err := readSyncLogicalPositions(t.Context(), db.Db, sp.ID, true, "", ""); err != nil {
				t.Fatal(err)
			}
			version := syncPositionVersion()
			next := old
			next.LocalFilePath, next.ThumbUrl = tt.next, "new-thumb"
			if err := SaveSyncFilePosition(db.Db, &next); err != nil {
				t.Fatal(err)
			}
			want := tt.next
			if filepath.Separator == '\\' {
				want = tt.windows
			}
			var got SyncFile
			if err := db.Db.First(&got, old.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.LocalFilePath != want || next.LocalFilePath != want || got.CreatedAt != old.CreatedAt || got.ThumbUrl != "new-thumb" || !got.Uploaded {
				t.Fatalf("saved=%+v object path=%q, want path=%q", got, next.LocalFilePath, want)
			}
			positionChanged := want != tt.previous
			if filepath.Separator == '\\' {
				positionChanged = !tt.sameWindows
			}
			if (syncPositionVersion() != version) != positionChanged {
				t.Fatalf("position cache invalidation: changed=%v", positionChanged)
			}
			cachedPath := want
			if !positionChanged {
				cachedPath = tt.previous
			}
			positions, err := readSyncLogicalPositions(t.Context(), db.Db, sp.ID, true, "", "")
			if err != nil || len(positions) != 1 || positions[0].LocalFilePath != cachedPath {
				t.Fatalf("positions=%+v err=%v", positions, err)
			}
			if embyFrozenMatchesLedger(frozen, got) != !positionChanged {
				t.Fatalf("directory evidence match: positionChanged=%v", positionChanged)
			}
		})
	}
}

func TestSyncPositionCachePathMutationIsolatesOtherPaths(t *testing.T) {
	sp1 := setupSyncScopeTest(t)
	sp2 := &SyncPath{
		AccountId:  sp1.AccountId,
		SourceType: sp1.SourceType,
		BaseCid:    "base-second",
		RemotePath: "/remote-second",
		LocalPath:  t.TempDir(),
	}
	if err := db.Db.Create(sp2).Error; err != nil {
		t.Fatal(err)
	}
	for _, sp := range []*SyncPath{sp1, sp2} {
		file := &SyncFile{
			SyncPathId:    sp.ID,
			SourceType:    sp.SourceType,
			AccountId:     sp.AccountId,
			RemoteDirPath: sp.RemotePath,
			LocalFilePath: filepath.Join(sp.GetFullLocalPath(), "movie.strm"),
		}
		if err := SaveSyncFilePosition(db.Db, file); err != nil {
			t.Fatal(err)
		}
	}

	var queries int
	if err := db.Db.Callback().Query().After("gorm:query").Register("count_path_isolation_positions", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_files" {
			if _, ok := tx.Statement.Dest.(*[]SyncFile); ok {
				queries++
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove("count_path_isolation_positions") })

	if _, err := readSyncLogicalPositions(t.Context(), db.Db, sp1.ID, true, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := readSyncLogicalPositions(t.Context(), db.Db, sp2.ID, true, "", ""); err != nil {
		t.Fatal(err)
	}
	if queries != 2 {
		t.Fatalf("expected 2 initial cold queries, got %d", queries)
	}

	finish := BeginSyncPositionPathMutation(sp1.ID)
	defer finish()

	// sp2 缓存不受 sp1 路径写入影响，既不失效也不阻塞。
	ctx2, cancel2 := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel2()
	positions2, err := readSyncLogicalPositions(ctx2, db.Db, sp2.ID, true, "", "")
	if err != nil || len(positions2) != 1 || queries != 2 {
		t.Fatalf("sp2 should stay warm and unblocked: err=%v len=%d queries=%d", err, len(positions2), queries)
	}

	// sp1 写入期间读必须阻塞直到写入完成。
	ctx1, cancel1 := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel1()
	if _, err := readSyncLogicalPositions(ctx1, db.Db, sp1.ID, true, "", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sp1 read during active mutation should block, got %v", err)
	}

	finish()
	if _, err := readSyncLogicalPositions(t.Context(), db.Db, sp1.ID, true, "", ""); err != nil {
		t.Fatal(err)
	}
	if queries != 3 {
		t.Fatalf("sp1 should refresh once while sp2 stayed cached, got queries=%d", queries)
	}
}

func TestSyncPositionCacheLRUEviction(t *testing.T) {
	cache := newSyncPositionConfigCache()
	for id := uint(1); id <= maxSyncPositionCacheEntries; id++ {
		cache.put(&syncPositionEntry{syncPathID: id, globalEpoch: 1, pathVersion: 1})
	}
	if cache.order.Len() != maxSyncPositionCacheEntries {
		t.Fatalf("unexpected cache size: %d", cache.order.Len())
	}
	// 访问 id=1 使其成为最近使用，下一次淘汰应淘汰最久未使用的 id=2。
	if _, ok := cache.get(1); !ok {
		t.Fatal("expected id=1 to be present")
	}
	cache.put(&syncPositionEntry{syncPathID: maxSyncPositionCacheEntries + 1, globalEpoch: 1, pathVersion: 1})
	if cache.order.Len() != maxSyncPositionCacheEntries {
		t.Fatalf("cache size exceeded cap: %d", cache.order.Len())
	}
	if _, ok := cache.get(2); ok {
		t.Fatal("expected least-recently-used id=2 to be evicted")
	}
	if _, ok := cache.get(1); !ok {
		t.Fatal("expected promoted id=1 to remain cached")
	}
	if _, ok := cache.get(maxSyncPositionCacheEntries + 1); !ok {
		t.Fatal("expected newly inserted entry to remain cached")
	}
}

func TestSyncPositionCacheSingleflightCoalescesConcurrentReaders(t *testing.T) {
	sp := setupSyncScopeTest(t)
	file := &SyncFile{
		SyncPathId:    sp.ID,
		SourceType:    sp.SourceType,
		AccountId:     sp.AccountId,
		RemoteDirPath: sp.RemotePath,
		LocalFilePath: filepath.Join(sp.GetFullLocalPath(), "movie.strm"),
	}
	if err := SaveSyncFilePosition(db.Db, file); err != nil {
		t.Fatal(err)
	}

	var queries atomic.Int32
	queryStarted := make(chan struct{})
	releaseQuery := make(chan struct{})
	var startOnce sync.Once

	if err := db.Db.Callback().Query().Before("gorm:query").Register("singleflight_gate", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_files" {
			if _, ok := tx.Statement.Dest.(*[]SyncFile); ok {
				queries.Add(1)
				startOnce.Do(func() { close(queryStarted) })
				<-releaseQuery
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove("singleflight_gate") })

	// 先制造一次路径写失效，所有 16 个读者同时在写结束后醒来穿透。
	finish := BeginSyncPositionPathMutation(sp.ID)

	const totalReaders = 16
	cancelCtx, cancelOne := context.WithCancel(t.Context())
	defer cancelOne()

	var wg sync.WaitGroup
	errs := make([]error, totalReaders)
	counts := make([]int, totalReaders)
	for i := range totalReaders {
		wg.Go(func() {
			ctx := t.Context()
			if i == 0 {
				ctx = cancelCtx
			}
			files, err := readSyncLogicalPositions(ctx, db.Db, sp.ID, true, "", "")
			errs[i] = err
			counts[i] = len(files)
		})
	}

	// 等读协程阻塞在路径写通道上后结束写操作，制造惊群唤醒。
	time.Sleep(15 * time.Millisecond)
	finish()

	select {
	case <-queryStarted:
	case <-time.After(3 * time.Second):
		close(releaseQuery)
		t.Fatal("singleflight query did not start")
	}

	// 等待其余读者加入同一 flight。
	deadline := time.Now().Add(3 * time.Second)
	for {
		syncPositions.Lock()
		flight := syncPositions.flights[syncPositionFlightKey{config: db.Db.Config, syncPathID: sp.ID}]
		waiters := 0
		if flight != nil {
			waiters = flight.waiters
		}
		syncPositions.Unlock()
		if waiters == totalReaders || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	// 取消其中一个等待者，不应毒化同批次其余 15 个读者。
	cancelOne()
	time.Sleep(5 * time.Millisecond)
	close(releaseQuery)
	wg.Wait()

	if !errors.Is(errs[0], context.Canceled) {
		t.Fatalf("canceled reader err = %v, want context.Canceled", errs[0])
	}
	for i := 1; i < totalReaders; i++ {
		if errs[i] != nil || counts[i] != 1 {
			t.Fatalf("reader %d got (len=%d, err=%v), want (1, nil)", i, counts[i], errs[i])
		}
	}
	if got := queries.Load(); got != 1 {
		t.Fatalf("singleflight expected 1 DB reload for %d concurrent readers, got %d", totalReaders, got)
	}
}

func TestSyncPositionCacheConcurrentReadersAndWriters(t *testing.T) {
	sp := setupSyncScopeTest(t)
	file := &SyncFile{
		SyncPathId:    sp.ID,
		SourceType:    sp.SourceType,
		AccountId:     sp.AccountId,
		RemoteDirPath: sp.RemotePath,
		LocalFilePath: filepath.Join(sp.GetFullLocalPath(), "v0.strm"),
	}
	if err := SaveSyncFilePosition(db.Db, file); err != nil {
		t.Fatal(err)
	}

	var queries atomic.Int64
	if err := db.Db.Callback().Query().After("gorm:query").Register("count_rw_positions", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_files" {
			if _, ok := tx.Statement.Dest.(*[]SyncFile); ok {
				queries.Add(1)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove("count_rw_positions") })

	const writerRounds = 12
	const readers = 16
	var totalReads atomic.Int64
	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	errCh := make(chan error, readers)

	for range readers {
		readerWG.Go(func() {
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				files, err := readSyncLogicalPositions(t.Context(), db.Db, sp.ID, true, "", "")
				if err != nil {
					errCh <- err
					return
				}
				if len(files) != 1 {
					errCh <- fmt.Errorf("unexpected position count: %d", len(files))
					return
				}
				totalReads.Add(1)
			}
		})
	}

	// 并发写者轮番推进版本并更新位置。
	var finalPath string
	for round := 1; round <= writerRounds; round++ {
		finalPath = SyncFileLocalPathForWrite(filepath.Join(sp.GetFullLocalPath(), fmt.Sprintf("v%d.strm", round)))
		finish := BeginSyncPositionPathMutation(sp.ID)
		err := db.Db.Model(&SyncFile{}).Where("id = ?", file.ID).Update("local_file_path", finalPath).Error
		finish()
		if err != nil {
			close(stopReaders)
			readerWG.Wait()
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	close(stopReaders)
	readerWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// 写结束后必须能立刻读到最终已提交位置，不能返回陈旧快照。
	finalFiles, err := readSyncLogicalPositions(t.Context(), db.Db, sp.ID, true, "", "")
	if err != nil || len(finalFiles) != 1 || finalFiles[0].LocalFilePath != finalPath {
		t.Fatalf("final read = (%+v, %v), want path %q", finalFiles, err, finalPath)
	}
	// 单飞合并应使 DB 重载次数远低于并发读总次数。
	if reads, dbQueries := totalReads.Load(), queries.Load(); reads > 0 && dbQueries > int64(writerRounds*3+2) {
		t.Fatalf("DB reloads not effectively coalesced: reads=%d queries=%d writerRounds=%d", reads, dbQueries, writerRounds)
	}
}

func TestSyncPositionCacheRejectsActiveTransactionHandle(t *testing.T) {
	sp := setupSyncScopeTest(t)
	file := &SyncFile{
		SyncPathId:    sp.ID,
		SourceType:    sp.SourceType,
		AccountId:     sp.AccountId,
		FileId:        "tx-guard-file",
		RemoteDirPath: "/remote/tx-guard",
		LocalFilePath: SyncFileLocalPathForWrite(filepath.Join(sp.GetFullLocalPath(), "tx-guard.strm")),
	}

	err := db.Db.Transaction(func(tx *gorm.DB) error {
		if _, err := readSyncLogicalPositions(t.Context(), tx, sp.ID, false, file.FileId, ""); !errors.Is(err, ErrSyncPositionCacheActiveTx) {
			t.Fatalf("readSyncLogicalPositions(allFiles=false) 传入事务句柄返回 %v，期望 ErrSyncPositionCacheActiveTx", err)
		}
		if _, err := readSyncLogicalPositions(t.Context(), tx, sp.ID, true, "", ""); !errors.Is(err, ErrSyncPositionCacheActiveTx) {
			t.Fatalf("readSyncLogicalPositions(allFiles=true) 传入事务句柄返回 %v，期望 ErrSyncPositionCacheActiveTx", err)
		}
		if _, err := readAllSyncLogicalPositions(t.Context(), tx, sp.ID); !errors.Is(err, ErrSyncPositionCacheActiveTx) {
			t.Fatalf("readAllSyncLogicalPositions 传入事务句柄返回 %v，期望 ErrSyncPositionCacheActiveTx", err)
		}
		if err := SaveSyncFilePosition(tx, file); !errors.Is(err, ErrSyncPositionCacheActiveTx) {
			t.Fatalf("SaveSyncFilePosition 传入事务句柄返回 %v，期望 ErrSyncPositionCacheActiveTx", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("事务执行失败: %v", err)
	}
}
