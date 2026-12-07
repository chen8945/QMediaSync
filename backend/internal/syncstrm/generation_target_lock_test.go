package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/strm/scope"
)

func TestWindowsStrmTargetLockUsesCaseInsensitivePath(t *testing.T) {
	if filepath.Separator != '\\' {
		t.Skip("仅 Windows 使用大小写等价目标")
	}
	directory, previous := t.TempDir(), -1
	for _, name := range []string{"Movie.strm", "movie.strm"} {
		unlock := lockStrmTarget(filepath.Join(directory, name))
		locked := -1
		for i := range strmTargetLocks {
			if strmTargetLocks[i].TryLock() {
				strmTargetLocks[i].Unlock()
			} else {
				locked = i
				break
			}
		}
		unlock()
		if locked < 0 || previous >= 0 && locked != previous {
			t.Fatalf("同一 Windows 目标使用了不同的锁：previous=%d locked=%d", previous, locked)
		}
		previous = locked
	}
}

func TestGenerationRefreshResolutionFailurePreventsFileChanges(t *testing.T) {
	for _, parentTaskID := range []uint{0, 1} {
		t.Run(fmt.Sprintf("parent=%d", parentTaskID), func(t *testing.T) {
			account, syncPath := setupStrmGenerationServiceTestDB(t)
			service := newTestGenerationService(t, syncPath, account)
			service.compareStrm = func(*SyncStrm, *SyncFileCache) int { return 0 }
			service.processStrmFile = func(*SyncStrm, *SyncFileCache) error { t.Fatal("解析失败前不应写入 STRM"); return nil }
			resolutionErr := errors.New("Emby identity unavailable")
			service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) {
				return []models.EmbyRefreshTarget{{MediaServerType: models.MediaServerJellyfin, ServerID: "jellyfin-server", TargetType: models.EmbyRefreshTargetTypeItem, ItemID: "season-1"}}, resolutionErr
			}
			submitted := 0
			service.requestEmbyRefreshTargets = func(id uint, targets []models.EmbyRefreshTarget) error {
				submitted++
				if id != syncPath.ID || len(targets) != 1 || targets[0].MediaServerType != models.MediaServerJellyfin || targets[0].ServerID != "jellyfin-server" {
					t.Fatalf("有效另一端的目标丢失：syncPath=%d targets=%+v", id, targets)
				}
				return nil
			}
			_, err := service.Generate(t.Context(), StrmGenerationInput{Task: &models.StrmGenerationTask{
				Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeFile,
				SyncPathId: syncPath.ID, AccountId: account.ID, ParentTaskId: parentTaskID,
				FileId: "file", ParentId: "directory", PickCode: "pick", Path: "/remote", FileName: "movie.mkv", RefreshEmby: true,
			}})
			if !errors.Is(err, resolutionErr) || submitted != 0 {
				t.Fatalf("解析失败应保留且没有变化可刷新：err=%v submitted=%d", err, submitted)
			}
		})
	}
}

func TestProcessStrmFileReleasesTargetBeforeEmby(t *testing.T) {
	for _, collision := range []bool{false, true} {
		t.Run(fmt.Sprintf("collision=%v", collision), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				account, sp := setupStrmGenerationServiceTestDB(t)
				sqlDB, _ := db.Db.DB()
				defer sqlDB.Close()
				service := newTestGenerationService(t, sp, account)
				s, _ := service.buildSyncer(sp, account, nil)
				s.Context = t.Context()
				s.Sync = &models.Sync{Logger: helpers.AppLogger}
				s.refreshScopesOnce.Do(func() {
					s.refreshScopes = []models.EmbyRefreshTarget{{MediaServerType: models.MediaServerEmby, ServerID: "fixture-server"}}
				})
				s.SyncDriver = &fakeDirectoryScanDriver{strmContent: "http://qms.local/movie"}
				entered, resume := make(chan struct{}), make(chan struct{})
				var calls atomic.Int32
				errEmby := errors.New("Emby unavailable")
				if err := db.Db.Callback().Query().Before("gorm:query").Register("test:slow_emby", func(tx *gorm.DB) {
					if tx.Statement.Table != "media_server_item_sync_files" {
						return
					}
					if calls.Add(1) == 1 {
						close(entered)
						<-resume
					}
					tx.AddError(errEmby)
				}); err != nil {
					t.Fatal(err)
				}
				file := &SyncFileCache{FileId: "video", FileName: "movie.mkv", Path: "/remote", ParentId: "/remote", SourceType: models.SourceTypeLocal, IsVideo: true, MTime: 100}
				first := make(chan error, 1)
				go func() { first <- s.ProcessStrmFile(file) }()
				select {
				case <-entered:
				case err := <-first:
					t.Fatalf("未进入 Emby: %v", err)
				}
				next := *file
				if collision {
					hash := func(path string) uint32 {
						h := fnv.New32a()
						_, _ = h.Write([]byte(path))
						return h.Sum32() % strmTargetLockCount
					}
					target := file.GetLocalFilePath(s.TargetPath, s.SourcePath)
					for i := 0; ; i++ {
						next.FileName = fmt.Sprintf("other-%d.mkv", i)
						next.LocalFilePath = ""
						if hash(next.GetLocalFilePath(s.TargetPath, s.SourcePath)) == hash(target) {
							break
						}
					}
				}
				second := make(chan error, 1)
				go func() { second <- s.ProcessStrmFile(&next) }()
				synctest.Wait()
				select {
				case err := <-second:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Error("慢 Emby 仍占用目标分段锁")
				}
				select {
				case <-first:
					t.Error("Emby 收集未结束就返回")
				default:
				}
				close(resume)
				if err := <-first; err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				want := int64(1)
				if collision {
					want = 2
				}
				if s.NewStrm != want {
					t.Fatalf("NewStrm=%d want=%d", s.NewStrm, want)
				}
				targets := s.drainEmbyRefreshTargets()
				if len(targets) != int(want) || targets[0].TargetType != models.EmbyRefreshTargetTypeLibrary {
					t.Fatalf("回退目标=%+v", targets)
				}
				info, err := os.Stat(file.GetLocalFilePath(s.TargetPath, s.SourcePath))
				if err != nil || info.ModTime().Unix() != 100 {
					t.Fatalf("mtime: %v %v", info, err)
				}
				s.SyncDriver = &fakeDirectoryScanDriver{}
				failed := *file
				failed.FileName = "failed.mkv"
				failed.LocalFilePath = ""
				if err := s.ProcessStrmFile(&failed); err == nil {
					t.Fatal("空内容写入应失败")
				}
				if s.NewStrm != want || len(s.drainEmbyRefreshTargets()) != 0 {
					t.Fatal("失败写入增加了成功计数或刷新目标")
				}
			})
		})
	}
}

func TestGenerateReleasesTargetButKeepsScopeDuringFollowup(t *testing.T) {
	for _, step := range []string{"metadata", "emby", "emby-error", "cancel"} {
		t.Run(step, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				account, sp := setupStrmGenerationServiceTestDB(t)
				sqlDB, _ := db.Db.DB()
				defer sqlDB.Close()
				service := newTestGenerationService(t, sp, account)
				entered, resume := make(chan struct{}), make(chan struct{})
				errFollowup := errors.New("followup failed")
				driver := &generationDirectoryTestDriver{fakeDirectoryScanDriver: fakeDirectoryScanDriver{strmContent: "http://qms.local/movie"}}
				driver.list = func(ctx context.Context) ([]*SyncFileCache, error) {
					close(entered)
					<-resume
					if step == "cancel" {
						return nil, ctx.Err()
					}
					return nil, errFollowup
				}
				var syncer *SyncStrm
				build := service.buildSyncer
				service.buildSyncer = func(p *models.SyncPath, a *models.Account, c *SyncStrmConfig) (*SyncStrm, error) {
					s, err := build(p, a, c)
					s.SyncDriver = driver
					s.Sync = &models.Sync{Logger: helpers.AppLogger}
					syncer = s
					return s, err
				}
				service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
					close(entered)
					<-resume
					if step == "emby-error" {
						return nil, errFollowup
					}
					return []models.EmbyRefreshTarget{{TargetType: models.EmbyRefreshTargetTypeItem, ItemID: "season-1", ItemType: "Season", Recursive: true}}, nil
				}
				task := &models.StrmGenerationTask{Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeFile, SyncPathId: sp.ID, AccountId: account.ID, FileId: "video", PickCode: "pick", ParentId: "parent", Path: "/remote", FileName: "movie.mkv", FileSize: 100, Mtime: 100, Sha1: "sha", DownloadMeta: step == "metadata" || step == "cancel", RefreshEmby: step == "emby" || step == "emby-error", ParentTaskId: 99}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				var result *StrmGenerationResult
				var resultErr error
				go func() { result, resultErr = service.Generate(ctx, StrmGenerationInput{Task: task}); close(done) }()
				<-entered
				target := filepath.Join(sp.LocalPath, "remote", "movie.strm")
				acquired := make(chan struct{})
				go func() { unlock := lockStrmTarget(target); unlock(); close(acquired) }()
				synctest.Wait()
				select {
				case <-acquired:
				default:
					t.Error("后处理仍占用目标锁")
				}
				select {
				case <-done:
					t.Error("后处理未完成就返回")
				default:
				}
				waitCtx, stop := context.WithTimeout(t.Context(), time.Second)
				_, err := syncscope.Acquire(waitCtx, sp.Scope())
				stop()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("范围提前释放: %v", err)
				}
				var row models.SyncFile
				rowErr := db.Db.Where("file_id = ?", "video").First(&row).Error
				_, fileErr := os.Stat(target)
				if step == "emby" || step == "emby-error" {
					if !errors.Is(rowErr, gorm.ErrRecordNotFound) || !os.IsNotExist(fileErr) {
						t.Fatalf("身份解析前发生文件或账本写入：row=%v file=%v", rowErr, fileErr)
					}
				} else if rowErr != nil || fileErr != nil {
					t.Fatalf("生成结果丢失：row=%v file=%v", rowErr, fileErr)
				}
				if step == "cancel" {
					cancel()
				}
				close(resume)
				<-done
				if step == "emby" {
					if resultErr != nil || !result.Changed || len(result.RefreshTargets) != 1 || result.RefreshTargets[0].ItemID != "season-1" || !result.RefreshTargets[0].Recursive {
						t.Fatalf("result=%+v err=%v", result, resultErr)
					}
				} else if resultErr == nil {
					t.Fatal("后处理错误被吞掉")
				}
				if syncer.NewStrm != 0 || len(syncer.drainEmbyRefreshTargets()) != 0 {
					t.Fatal("临时同步器仍收集无人消费的刷新和进度")
				}
				release, err := syncscope.Acquire(t.Context(), sp.Scope())
				if err != nil {
					t.Fatal(err)
				}
				release()
			})
		})
	}
}

func TestGenerateRunsResolveStrmOwnerOutsideTargetLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account, sp := setupStrmGenerationServiceTestDB(t)
		sqlDB, _ := db.Db.DB()
		defer sqlDB.Close()

		service := newTestGenerationService(t, sp, account)
		driver := &generationDirectoryTestDriver{fakeDirectoryScanDriver: fakeDirectoryScanDriver{strmContent: "http://qms.local/video"}}
		build := service.buildSyncer
		service.buildSyncer = func(p *models.SyncPath, a *models.Account, c *SyncStrmConfig) (*SyncStrm, error) {
			s, err := build(p, a, c)
			if err != nil {
				return nil, err
			}
			s.SyncPathId = p.ID
			s.SourcePath = p.RemotePath
			s.SourcePathId = p.BaseCid
			s.TargetPath = p.LocalPath
			s.SyncDriver = driver
			s.Sync = &models.Sync{Logger: helpers.AppLogger}
			return s, nil
		}

		entered, release := make(chan struct{}), make(chan struct{})
		released := false
		closeRelease := func() {
			if !released {
				released = true
				close(release)
			}
		}
		defer closeRelease()
		service.resolveStrmOwner = func(_ context.Context, _ *SyncStrm, file *SyncFileCache, _ *generationDirectory) (bool, error) {
			if file.FileId == "slow-file" {
				close(entered)
				<-release
			}
			return true, nil
		}

		firstTarget := strmTargetKey(filepath.Join(sp.LocalPath, "remote", "movie.strm"))
		hashBucket := func(path string) uint32 {
			h := fnv.New32a()
			_, _ = h.Write([]byte(path))
			return h.Sum32() % strmTargetLockCount
		}
		sp2 := &models.SyncPath{
			AccountId:    account.ID,
			SourceType:   account.SourceType,
			BaseCid:      "root-2",
			RemotePath:   "/remote-other",
			LocalPath:    t.TempDir(),
			CustomConfig: true,
			SyncPathStrm: sp.SyncPathStrm,
		}
		if err := db.Db.Create(sp2).Error; err != nil {
			t.Fatal(err)
		}
		collidingName := ""
		for i := 0; ; i++ {
			candidateName := fmt.Sprintf("other-%d.mkv", i)
			candidateTarget := strmTargetKey(filepath.Join(sp2.LocalPath, "remote-other", fmt.Sprintf("other-%d.strm", i)))
			if hashBucket(candidateTarget) == hashBucket(firstTarget) {
				collidingName = candidateName
				break
			}
		}

		firstErr := make(chan error, 1)
		go func() {
			_, err := service.Generate(t.Context(), StrmGenerationInput{Task: &models.StrmGenerationTask{
				Source:     models.StrmGenerationSourceWebhook,
				TaskType:   models.StrmGenerationTaskTypeFile,
				SyncPathId: sp.ID,
				AccountId:  account.ID,
				FileId:     "slow-file",
				PickCode:   "slow-pick",
				ParentId:   "parent",
				Path:       "/remote",
				FileName:   "movie.mkv",
				FileSize:   100,
				Mtime:      100,
				Sha1:       "sha-slow",
			}})
			firstErr <- err
		}()
		<-entered

		lockFree := make(chan struct{})
		go func() {
			unlock := lockStrmTarget(firstTarget)
			unlock()
			close(lockFree)
		}()

		secondErr := make(chan error, 1)
		go func() {
			_, err := service.Generate(t.Context(), StrmGenerationInput{Task: &models.StrmGenerationTask{
				Source:     models.StrmGenerationSourceWebhook,
				TaskType:   models.StrmGenerationTaskTypeFile,
				SyncPathId: sp2.ID,
				AccountId:  account.ID,
				FileId:     "fast-file",
				PickCode:   "fast-pick",
				ParentId:   "parent-2",
				Path:       "/remote-other",
				FileName:   collidingName,
				FileSize:   100,
				Mtime:      100,
				Sha1:       "sha-fast",
			}})
			secondErr <- err
		}()
		synctest.Wait()

		select {
		case <-lockFree:
		default:
			t.Fatal("resolveStrmOwner 期间持有目标分段锁")
		}
		select {
		case err := <-secondErr:
			if err != nil {
				t.Fatalf("同桶另一目标失败：%v", err)
			}
		default:
			t.Fatal("resolveStrmOwner 仍持有目标分段锁阻塞同桶其他目标")
		}

		closeRelease()
		if err := <-firstErr; err != nil {
			t.Fatalf("首个任务失败：%v", err)
		}
	})
}

func TestGenerateRechecksOwnerWhen115ConflictDisappearsBeforeLock(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	sqlDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	targetPath := filepath.ToSlash(filepath.Join(sp.LocalPath, "remote", "movie.strm"))
	conflict := &models.SyncFile{
		AccountId:     account.ID,
		SyncPathId:    sp.ID,
		SourceType:    models.SourceType115,
		FileId:        "older-conflict",
		ParentId:      "parent",
		V115PickCode:  "older-pick",
		RemoteDirPath: "/remote",
		FileName:      "movie.mkv",
		LocalFilePath: targetPath,
		IsVideo:       true,
	}
	if err := db.Db.Create(conflict).Error; err != nil {
		t.Fatal(err)
	}

	service := newTestGenerationService(t, sp, account)
	driver := &generationDirectoryTestDriver{fakeDirectoryScanDriver: fakeDirectoryScanDriver{strmContent: "http://qms.local/video"}}
	build := service.buildSyncer
	service.buildSyncer = func(p *models.SyncPath, a *models.Account, c *SyncStrmConfig) (*SyncStrm, error) {
		s, err := build(p, a, c)
		if err != nil {
			return nil, err
		}
		s.SyncDriver = driver
		s.Sync = &models.Sync{Logger: helpers.AppLogger}
		return s, nil
	}

	var ownerCalls atomic.Int32
	service.resolveStrmOwner = func(ctx context.Context, _ *SyncStrm, _ *SyncFileCache, _ *generationDirectory) (bool, error) {
		if ownerCalls.Add(1) == 1 {
			// 模拟锁前裁决返回非 owner 后，冲突项在获取目标锁前被并发删除。
			if err := db.Db.WithContext(ctx).Delete(&models.SyncFile{}, conflict.ID).Error; err != nil {
				return false, err
			}
			return false, nil
		}
		return true, nil
	}

	result, err := service.Generate(t.Context(), StrmGenerationInput{Task: &models.StrmGenerationTask{
		Source:     models.StrmGenerationSourceWebhook,
		TaskType:   models.StrmGenerationTaskTypeFile,
		SyncPathId: sp.ID,
		AccountId:  account.ID,
		FileId:     "new-owner",
		PickCode:   "new-pick",
		ParentId:   "parent",
		Path:       "/remote",
		FileName:   "movie.mkv",
		FileSize:   100,
		Mtime:      200,
		Sha1:       "sha-new",
	}})
	if err != nil {
		t.Fatalf("Generate 失败：%v", err)
	}
	if ownerCalls.Load() != 2 {
		t.Fatalf("冲突消失后应触发锁内复核，resolveStrmOwner 调用次数=%d，期望 2", ownerCalls.Load())
	}
	if !result.Changed {
		t.Fatalf("冲突移除后复核成为 owner，应生成 STRM：%+v", result)
	}
	if _, err := os.Stat(targetPath); err != nil {
		t.Fatalf("目标 STRM 未生成：%v", err)
	}
}
