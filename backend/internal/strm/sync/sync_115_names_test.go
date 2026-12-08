package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func Test115LiteralDirectoryExclusionsAcrossRounds(t *testing.T) {
	for _, tc := range []struct {
		name           string
		nested         bool
		names, regexes []string
		excluded       bool
	}{
		{name: "literal_segment", names: []string{"extras"}},
		{name: "literal_regex", regexes: []string{`^Extras/Movies$`}, excluded: true},
		{name: "ancestor", names: []string{"media"}, excluded: true},
		{name: "actual_nested", nested: true, names: []string{"extras"}, excluded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account, sp := setupStrmExclusionTestDB(t)
			sp.RemotePath = "Media"
			if err := db.Db.Save(sp).Error; err != nil {
				t.Fatal(err)
			}
			parts := []v115open.FileDetailPath{{FileId: "root", Name: "Media"}, {FileId: "parent", Name: "Extras/Movies"}}
			if tc.nested {
				parts = []v115open.FileDetailPath{{FileId: "root", Name: "Media"}, {FileId: "extras", Name: "Extras"}, {FileId: "parent", Name: "Movies"}}
			}
			remote, local := local115ParentPath(parts)
			target := filepath.Join(sp.LocalPath, local, "movie.strm")
			writeScopeFile(t, target)
			for i := 1; i < len(parts); i++ {
				parent, _ := local115ParentPath(parts[:i])
				_, relative := local115ParentPath(parts[:i+1])
				if err := db.Db.Create(&models.SyncFile{SyncPathId: sp.ID, AccountId: account.ID, SourceType: models.SourceType115,
					FileId: parts[i].FileId, ParentId: parts[i-1].FileId, FileType: v115open.TypeDir, FileName: parts[i].Name,
					RemoteDirPath: parent, LocalFilePath: filepath.ToSlash(filepath.Join(sp.LocalPath, relative))}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Db.Create(&models.SyncFile{SyncPathId: sp.ID, AccountId: account.ID, SourceType: models.SourceType115,
				FileId: "video", ParentId: "parent", FileName: "movie.mkv", FileType: v115open.TypeFile, IsVideo: true,
				RemoteDirPath: remote, LocalFilePath: filepath.ToSlash(target), V115PickCode: "old"}).Error; err != nil {
				t.Fatal(err)
			}
			for round := 0; round < 2; round++ {
				config := SyncStrmConfig{VideoExt: []string{".mkv"}, MetaExt: []string{".nfo"}, EnableDownloadMeta: 1,
					NetNotFoundFileAction: models.SyncTreeItemMetaActionDelete, ExcludeNames: tc.names, ExcludeNameRegexes: tc.regexes}
				s := newSyncStrm(account, sp.ID, "Media", "root", sp.LocalPath, config, round == 0, 0, false, false)
				t.Cleanup(s.Cancel)
				s.SyncDriver = &fakeDirectoryScanDriver{strmContent: fmt.Sprintf("fixture-%d", round)}
				s.sync115 = &Sync115{}
				if round == 0 {
					last := parts[len(parts)-1]
					if err := s.confirm115PathDetail(s.Context, "parent", "", &SyncFileCache{FileId: "parent", FileName: last.Name, FileType: v115open.TypeDir, Paths: parts[:len(parts)-1]}); err != nil {
						t.Fatal(err)
					}
				} else if _, err := s.GetExistsPath(); err != nil {
					t.Fatal(err)
				}
				file := &SyncFileCache{FileId: "video", ParentId: "parent", FileName: "movie.mkv", FileType: v115open.TypeFile,
					SourceType: models.SourceType115, IsVideo: true, PickCode: fmt.Sprintf("new-%d", round)}
				if err := s.memSyncCache.Insert(file); err != nil {
					t.Fatal(err)
				}
				if err := s.apply115Paths(); err != nil {
					t.Fatal(err)
				}
				if err := s.process115CollectedFiles(); err != nil {
					t.Fatal(err)
				}
				if (s.NewStrm == 0) != tc.excluded {
					t.Fatalf("round=%d generated=%d excluded=%t", round, s.NewStrm, tc.excluded)
				}
				single := &SyncFileCache{SourceType: models.SourceType115, FileName: "movie.mkv", Path: remote, Paths: parts}
				if (s.generationSkipReason(single) != "") != tc.excluded {
					t.Fatal("单文件入口与目录扫描的排除结果不同")
				}
				encoded, _ := json.Marshal(parts)
				entry := *file
				entry.Path, entry.Paths = remote, parts
				service := NewStrmGenerationService()
				service.buildSyncer = func(loaded *models.SyncPath, account *models.Account, _ *SyncStrmConfig) (*SyncStrm, error) {
					worker := newSyncStrm(account, loaded.ID, loaded.RemotePath, loaded.BaseCid, loaded.LocalPath, config, false, 0, false, false)
					worker.SyncDriver = &fakeDirectoryScanDriver{filesByID: map[string][]*SyncFileCache{"parent": {&entry}}}
					return worker, nil
				}
				directoryTask := &models.StrmGenerationTask{SyncPathId: sp.ID, AccountId: account.ID, TaskType: models.StrmGenerationTaskTypeDirectoryScan,
					DirectoryId: "parent", DirectoryPath: remote, RemotePathsStr: string(encoded)}
				accepted, err := service.ExpandDirectoryScan(t.Context(), directoryTask)
				if err != nil || (accepted == 0) != tc.excluded || (directoryTask.SkipReason != "") != tc.excluded {
					t.Fatalf("目录入口丢失真实组件：accepted=%d excluded=%t err=%v", accepted, tc.excluded, err)
				}
				orphan := filepath.Join(filepath.Dir(target), "orphan.nfo")
				writeScopeFile(t, orphan)
				if err := s.compareLocalFilesWithTempTable(); err != nil {
					t.Fatal(err)
				}
				_, err = os.Stat(orphan)
				if (err == nil) != tc.excluded {
					t.Fatalf("旧文件清理与真实目录排除不一致：%v", err)
				}
				view := s.backgroundLedgerView(s.Sync)
				view.Context = t.Context()
				if err := view.handleTempTableDiff(); err != nil {
					t.Fatal(err)
				}
				var saved models.SyncFile
				if err := db.Db.Where("file_id = ?", "video").First(&saved).Error; err != nil {
					t.Fatal(err)
				}
				want := file.PickCode
				if tc.excluded {
					want = "old"
				}
				if saved.V115PickCode != want {
					t.Fatalf("后台账本错误保留或修改：got=%q want=%q", saved.V115PickCode, want)
				}
			}
		})
	}
}

func Test115DirectoryScanNameCollisionKeepsIndependentVideos(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	dir := sp.RemotePath + "/Collision"
	files := []*SyncFileCache{}
	for i, name := range []string{"A/B.mkv", "A／B.mp4", "A/B.mp4"} {
		files = append(files, &SyncFileCache{FileId: fmt.Sprint(i), ParentId: "collision", Path: dir, FileName: name,
			SourceType: models.SourceType115, FileType: v115open.TypeFile, PickCode: fmt.Sprint(i), Sha1: "sha", FileSize: 1024, MTime: int64(i + 1)})
	}
	driver := &fakeDirectoryScanDriver{strmContent: "fixture", filesByID: map[string][]*SyncFileCache{
		sp.BaseCid: {
			{FileId: "collision", ParentId: sp.BaseCid, FileType: v115open.TypeDir, SourceType: models.SourceType115, FileName: "Collision", Path: sp.RemotePath},
			{FileId: "literal", ParentId: sp.BaseCid, FileType: v115open.TypeDir, SourceType: models.SourceType115, FileName: "A/B", Path: sp.RemotePath},
			{FileId: "fullwidth", ParentId: sp.BaseCid, FileType: v115open.TypeDir, SourceType: models.SourceType115, FileName: "A／B", Path: sp.RemotePath},
			{FileId: "good", ParentId: sp.BaseCid, FileType: v115open.TypeDir, SourceType: models.SourceType115, FileName: "Good", Path: sp.RemotePath},
		},
		"collision": files,
		"literal": {
			{FileId: "literal-video", ParentId: "literal", FileType: v115open.TypeFile, SourceType: models.SourceType115, FileName: "movie.mkv", Path: sp.RemotePath + "/A/B", PickCode: "literal", Sha1: "sha", FileSize: 1024, MTime: 10,
				Paths: []v115open.FileDetailPath{{FileId: sp.BaseCid, Name: strings.TrimPrefix(sp.RemotePath, "/")}, {FileId: "literal", Name: "A/B"}}},
		},
		"fullwidth": {
			{FileId: "fullwidth-video", ParentId: "fullwidth", FileType: v115open.TypeFile, SourceType: models.SourceType115, FileName: "movie.mkv", Path: sp.RemotePath + "/A／B", PickCode: "fullwidth", Sha1: "sha", FileSize: 1024, MTime: 20,
				Paths: []v115open.FileDetailPath{{FileId: sp.BaseCid, Name: strings.TrimPrefix(sp.RemotePath, "/")}, {FileId: "fullwidth", Name: "A／B"}}},
		},
		"good": {
			{FileId: "older", ParentId: "good", FileType: v115open.TypeFile, SourceType: models.SourceType115, FileName: "normal.mkv", Path: sp.RemotePath + "/Good", PickCode: "old", Sha1: "sha", FileSize: 1024, MTime: 10},
			{FileId: "newer", ParentId: "good", FileType: v115open.TypeFile, SourceType: models.SourceType115, FileName: "normal.mp4", Path: sp.RemotePath + "/Good", PickCode: "new", Sha1: "sha", FileSize: 1024, MTime: 20},
		},
	}}
	service := NewStrmGenerationService()
	service.buildSyncer = func(loaded *models.SyncPath, account *models.Account, _ *SyncStrmConfig) (*SyncStrm, error) {
		s := newSyncStrm(account, loaded.ID, loaded.RemotePath, loaded.BaseCid, loaded.LocalPath, SyncStrmConfig{VideoExt: []string{".mkv", ".mp4"}, StrmBaseUrl: "http://qms.test"}, false, 0, false, false)
		s.SyncDriver = driver
		return s, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }
	targets := []string{
		filepath.Join(sp.GetFullLocalPath(), "Collision", "A／B.strm"),
		filepath.Join(sp.GetFullLocalPath(), "A／B", "movie.strm"),
	}
	for _, target := range targets {
		writeScopeFile(t, target)
	}
	_, err := service.ExpandDirectoryScan(t.Context(), &models.StrmGenerationTask{SyncPathId: sp.ID, AccountId: account.ID,
		TaskType: models.StrmGenerationTaskTypeDirectoryScan, DirectoryId: sp.BaseCid, DirectoryPath: sp.RemotePath})
	if _, ok := errors.AsType[*name115Conflict](err); !ok {
		t.Fatalf("未报告名称冲突：%v", err)
	}
	var tasks []models.StrmGenerationTask
	if err := db.Db.Find(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].FileId != "newer" {
		t.Fatalf("冲突任务被入队或影响了普通多格式视频：%+v", tasks)
	}
	if _, err := service.Generate(t.Context(), StrmGenerationInput{Task: &tasks[0]}); err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		if content, err := os.ReadFile(target); err != nil || string(content) != "original" {
			t.Fatalf("覆盖了旧 STRM：%s %q %v", target, content, err)
		}
	}
	if _, err := os.Stat(filepath.Join(sp.GetFullLocalPath(), "Good", "normal.strm")); err != nil {
		t.Fatal(err)
	}
}

func Test115DirectListingsPreserveComponents(t *testing.T) {
	driver := new115DirectoryListingDriver(t)
	calls := 0
	list115FilesPage = func(_ context.Context, _ *v115open.OpenClient, _ string, _ bool, onlyDir bool, _ bool, _, _ int) (*v115open.FileListResp, error) {
		calls++
		kind := v115open.TypeFile
		if onlyDir {
			kind = v115open.TypeDir
		}
		return &v115open.FileListResp{Count: 1, PathStr: "Media/A/B",
			Path:         []v115open.FileParentPath{{FileId: json.Number("10"), Name: "Media"}, {FileId: json.Number("20"), Name: "A/B"}},
			RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: []v115open.File{{FileId: "30", Pid: "20", FileName: "C/D.mkv", Aid: "1", FileCategory: kind}}}}, nil
	}
	files, err := driver.GetNetFileFiles(t.Context(), "Media/A/B", "20")
	if err != nil || len(files) != 1 {
		t.Fatalf("直接列表拒绝名称：%v", err)
	}
	files[0].IsVideo = true
	want := filepath.ToSlash(filepath.Join(driver.s.TargetPath, "Media", "A／B", "C／D.strm"))
	if files[0].GetLocalFilePath(driver.s.TargetPath, driver.s.SourcePath) != want || files[0].FileName != "C/D.mkv" {
		t.Fatalf("直接列表丢失原名：%+v", files[0])
	}
	dirs, err := driver.GetDirsByPath(t.Context(), "Media/A/B", "20")
	if err != nil || len(dirs) != 1 || dirs[0].Name != "C/D.mkv" || dirs[0].LocalPath != "Media/A／B/C／D.mkv" || calls != 2 {
		t.Fatalf("子目录组件或请求次数错误：dirs=%+v calls=%d err=%v", dirs, calls, err)
	}
}

func Test115LiteralSeparatorDiffersFromNestedDirectories(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	s := newSyncStrm(account, sp.ID, "Media", "root", t.TempDir(), SyncStrmConfig{VideoExt: []string{".mkv"}}, false, 0, false, false)
	t.Cleanup(s.Cancel)
	s.sync115 = &Sync115{}
	s.SyncDriver = &fakeDirectoryScanDriver{strmContent: "fixture"}
	for _, detail := range []*SyncFileCache{
		{FileId: "literal", FileName: "A/B", FileType: v115open.TypeDir, Paths: []v115open.FileDetailPath{{FileId: "root", Name: "Media"}}},
		{FileId: "nested", FileName: "B", FileType: v115open.TypeDir, Paths: []v115open.FileDetailPath{{FileId: "root", Name: "Media"}, {FileId: "a", Name: "A"}}},
	} {
		if err := s.confirm115PathDetail(s.Context, detail.FileId, "", detail); err != nil {
			t.Fatal(err)
		}
		file := &SyncFileCache{FileId: "video-" + detail.FileId, ParentId: detail.FileId, FileName: "movie.mkv", FileType: v115open.TypeFile, SourceType: models.SourceType115, IsVideo: true}
		if err := s.memSyncCache.Insert(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.apply115Paths(); err != nil {
		t.Fatal(err)
	}
	if err := s.process115CollectedFiles(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"A／B", "A/B"} {
		if _, err := os.Stat(filepath.Join(s.TargetPath, "Media", dir, "movie.strm")); err != nil {
			t.Fatal(err)
		}
	}
	if s.NewStrm != 2 || s.sync115.pathConflict {
		t.Fatalf("目录组件边界仍被误判为位置冲突：%+v", s.scanResultSnapshot())
	}
}

func Test115CompleteDirectoryListsKeepParentIdentity(t *testing.T) {
	for _, order := range []string{"literal_first", "nested_first"} {
		t.Run(order, func(t *testing.T) {
			account, sp := setupStrmExclusionTestDB(t)
			s := newSyncStrm(account, sp.ID, "Media", "root", t.TempDir(), SyncStrmConfig{VideoExt: []string{".mkv"}}, false, 0, false, false)
			t.Cleanup(func() { s.Cancel(); s.Sync.Logger.Close() })
			s.sync115 = &Sync115{}
			s.SyncDriver = &fakeDirectoryScanDriver{strmContent: "fixture"}
			for _, detail := range []*SyncFileCache{
				{FileId: "literal", FileName: "A/B", FileType: v115open.TypeDir, Paths: []v115open.FileDetailPath{{FileId: "root", Name: "Media"}}},
				{FileId: "nested", FileName: "B", FileType: v115open.TypeDir, Paths: []v115open.FileDetailPath{{FileId: "root", Name: "Media"}, {FileId: "a", Name: "A"}}},
			} {
				if err := s.confirm115PathDetail(s.Context, detail.FileId, "", detail); err != nil {
					t.Fatal(err)
				}
			}
			ids := []string{"literal", "nested"}
			if order == "nested_first" {
				ids[0], ids[1] = ids[1], ids[0]
			}
			for _, id := range ids {
				var children []pathQueueItem
				if id == "nested" {
					children = []pathQueueItem{{PathId: "season", Name: "Season 1", Path: "Media/A/B/Season 1", LocalPath: "Media/A/B/Season 1"}}
				}
				if err := s.publish115DirectoryList(s.Context, "Media/A/B", id, children); err != nil {
					t.Fatalf("不同父 ID 的列表相互污染：%v", err)
				}
			}
			for _, id := range []string{"literal", "season"} {
				if err := s.memSyncCache.Insert(&SyncFileCache{FileId: "video-" + id, ParentId: id, FileName: "movie.mkv",
					FileType: v115open.TypeFile, SourceType: models.SourceType115, IsVideo: true}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.apply115Paths(); err != nil {
				t.Fatal(err)
			}
			if err := s.process115CollectedFiles(); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{"A／B", "A/B/Season 1"} {
				requireScopeFile(t, filepath.Join(s.TargetPath, "Media", dir, "movie.strm"), true)
			}
			if s.NewStrm != 2 || s.sync115.pathConflict {
				t.Fatalf("合法目录未正常生成：strm=%d failures=%+v", s.NewStrm, s.scanResultSnapshot().Failures)
			}
			if err := s.publish115DirectoryList(s.Context, "Media/A/B", "nested", nil); err == nil || !s.sync115.pathConflict {
				t.Fatal("同一父 ID 的真实存在／缺席冲突未被保护")
			}
		})
	}
}

// 保留真实响应的目录组件边界，标题及标识均已替换。
func Test115SpecialNamesAcrossScanLedgerAndGeneration(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	target := t.TempDir()
	config := SyncStrmConfig{VideoExt: []string{".mkv", ".mp4"}, MetaExt: []string{".nfo"}, EnableDownloadMeta: 1}
	s := newSyncStrm(account, sp.ID, "Media", "root", target, config, true, 0, false, false)
	t.Cleanup(s.Cancel)
	s.threadSettings.FileListPageSize = 100
	s.sync115 = &Sync115{}
	parts := []v115open.FileDetailPath{{FileId: "root", Name: "Media"}, {FileId: "parent", Name: "FE-094/FC2-1246024"}}
	if s.GetDepth(parts) != 1 {
		t.Fatal("名称分隔符被误算为嵌套目录")
	}
	listCalls, detailCalls := 0, 0
	original := list115FilesPage
	t.Cleanup(func() { list115FilesPage = original })
	list115FilesPage = func(context.Context, *v115open.OpenClient, string, bool, bool, bool, int, int) (*v115open.FileListResp, error) {
		listCalls++
		return &v115open.FileListResp{Count: 3, RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: []v115open.File{
			{FileId: "video", Pid: "parent", FileName: "A/B.mkv", FileCategory: v115open.TypeFile, PickCode: "video-pick", FileSize: 1024, Utime: 200, Sha1: "fixture-sha"},
			{FileId: "meta", Pid: "parent", FileName: "A/B.nfo", FileCategory: v115open.TypeFile, PickCode: "meta-pick"},
			{FileId: "normal", Pid: "parent", FileName: "normal.mkv", FileCategory: v115open.TypeFile, PickCode: "normal-pick"},
		}}}, nil
	}
	s.SyncDriver = &fileRepair115Driver{StorageDriver: s.SyncDriver, detail: func(_ context.Context, id string) (*SyncFileCache, error) {
		detailCalls++
		return &SyncFileCache{FileId: id, FileName: parts[1].Name, FileType: v115open.TypeDir, Paths: parts[:1]}, nil
	}}
	if err := s.Start115FileDispathcer(3); err != nil {
		t.Fatal(err)
	}
	if err := s.Start115PathDispathcer(); err != nil {
		t.Fatal(err)
	}
	video, _ := s.memSyncCache.GetByFileId("video")
	want := filepath.ToSlash(filepath.Join(target, "Media", "FE-094／FC2-1246024", "A／B.strm"))
	if video.LocalFilePath != want || video.FileName != "A/B.mkv" || video.ParentId != "parent" {
		t.Fatalf("本地映射改变了远端身份：%+v", video)
	}
	if err := s.process115CollectedFiles(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatal(err)
	}
	if listCalls != 1 || detailCalls != 1 || s.sync115.incompletePages || len(s.scanResultSnapshot().Failures) != 0 || s.NewStrm != 2 {
		t.Fatalf("名称兼容产生失败或额外查询：list=%d detail=%d result=%+v", listCalls, detailCalls, s.scanResultSnapshot())
	}
	meta, _ := s.memSyncCache.GetByFileId("meta")
	if meta.LocalFilePath != filepath.ToSlash(filepath.Join(filepath.Dir(want), "A／B.nfo")) || !meta.NeedDownload {
		t.Fatalf("元数据与视频映射不一致：%+v", meta)
	}
	dir, _ := s.memSyncCache.GetByFileId("parent")
	if dir.FileName != parts[1].Name || dir.Path != "Media" || s.remotePathForLocal(filepath.Dir(want)) != dir.GetFullRemotePath() {
		t.Fatalf("目录原名或反向定位丢失：%+v", dir)
	}
	if err := db.Db.Create(dir.GetSyncFile(s, "")).Error; err != nil {
		t.Fatal(err)
	}
	incremental := newSyncStrm(account, sp.ID, "Media", "root", target, config, false, 0, false, false)
	t.Cleanup(incremental.Cancel)
	if _, err := incremental.GetExistsPath(); err != nil {
		t.Fatal(err)
	}
	if fact := incremental.sync115.historicalPaths["parent"]; fact.name != parts[1].Name || fact.parentPath != "Media" {
		t.Fatalf("增量复用丢失组件：%+v", fact)
	}
	next := &SyncFileCache{FileId: "next", ParentId: "parent", FileName: "A/B.mkv", FileType: v115open.TypeFile, SourceType: models.SourceType115, IsVideo: true}
	if err := incremental.memSyncCache.Insert(next); err != nil {
		t.Fatal(err)
	}
	if err := incremental.apply115Paths(); err != nil || next.LocalFilePath != want {
		t.Fatalf("增量恢复路径不一致：%+v %v", next, err)
	}
	if err := incremental.record115CreatedDirectory(s.Context, "Media/FE-094/FC2-1246024/extras", "new-aux", "parent"); err != nil {
		t.Fatal(err)
	}
	if err := incremental.cache115UploadDirectory("new-aux"); err != nil {
		t.Fatal(err)
	}
	if aux, _ := incremental.memSyncCache.GetByFileId("new-aux"); aux == nil || aux.LocalFilePath != filepath.ToSlash(filepath.Join(filepath.Dir(want), "extras")) {
		t.Fatalf("历史映射目录中新建附件目录丢失本地位置：%+v", aux)
	}
	video.Paths = parts
	task := buildDirectoryScanChildTask(&models.StrmGenerationTask{SyncPathId: sp.ID}, sp, video)
	if task.RemotePathsStr == "" {
		t.Fatal("持久任务丢失原始目录组件")
	}
	if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	var saved models.StrmGenerationTask
	if err := db.Db.First(&saved, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	rebuilt, err := NewStrmGenerationService().buildFileCache(s.Context, s, sp, account, &saved)
	if err != nil || rebuilt.GetLocalFilePath(target, "Media") != want || detailCalls != 1 {
		t.Fatalf("单文件恢复不一致或产生补查：%+v err=%v", rebuilt, err)
	}
	if got := s.remote115UploadName(filepath.Join(filepath.Dir(want), "A／B-thumb.jpg")); got != "A/B-thumb.jpg" {
		t.Fatalf("回传元数据丢失原名：%q", got)
	}
}

func Test115NameCollisionKeepsIndependentFiles(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	s := newSyncStrm(account, sp.ID, "Media", "root", t.TempDir(), SyncStrmConfig{VideoExt: []string{".mkv", ".mp4"}, MetaExt: []string{".nfo"}, EnableDownloadMeta: 1}, false, 0, false, false)
	t.Cleanup(s.Cancel)
	s.SyncDriver = &fakeDirectoryScanDriver{strmContent: "fixture"}
	for i, name := range []string{"A/B.mkv", "A／B.mp4", "normal.mkv"} {
		file := &SyncFileCache{SourceType: models.SourceType115, FileId: string(rune('1' + i)), ParentId: "root", Path: "Media", FileName: name, FileType: v115open.TypeFile, IsVideo: true}
		file.GetLocalFilePath(s.TargetPath, s.SourcePath)
		if err := s.memSyncCache.Insert(file); err != nil {
			t.Fatal(err)
		}
	}
	collision := filepath.Join(s.TargetPath, "Media", "A／B.strm")
	writeScopeFile(t, collision)
	meta := &SyncFileCache{FileId: "meta", ParentId: "root", Path: "Media", FileName: "A/B.nfo", FileType: v115open.TypeFile, SourceType: models.SourceType115, IsMeta: true}
	meta.GetLocalFilePath(s.TargetPath, s.SourcePath)
	if err := s.memSyncCache.Insert(meta); err != nil {
		t.Fatal(err)
	}
	if err := s.process115CollectedFiles(); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(collision); err != nil || string(content) != "original" {
		t.Fatalf("覆盖了冲突目标：%q %v", content, err)
	}
	if s.NewStrm != 1 || s.scanResultSnapshot().FailedFiles != 3 || meta.NeedDownload {
		t.Fatalf("冲突影响独立文件：%+v", s.scanResultSnapshot())
	}
	if helpers.Local115Name("A/B.nfo") != "A／B.nfo" {
		t.Fatal("元数据文件名不一致")
	}
}

func Test115GenerationNameConflictChecksCurrentLocation(t *testing.T) {
	for _, moved := range []bool{false, true} {
		account, sp := setupStrmExclusionTestDB(t)
		s := newSyncStrm(account, sp.ID, "Media", "root", t.TempDir(), SyncStrmConfig{VideoExt: []string{".mkv"}}, false, 0, false, false)
		t.Cleanup(s.Cancel)
		current := &SyncFileCache{FileId: "current", ParentId: "literal", Path: "Media/A/B", local115Parent: "Media/A／B", FileName: "movie.mkv", SourceType: models.SourceType115, IsVideo: true}
		target := current.GetLocalFilePath(s.TargetPath, s.SourcePath)
		if err := db.Db.Create(&models.SyncFile{SyncPathId: sp.ID, FileId: "previous", ParentId: "fullwidth", FileName: "movie.mkv", IsVideo: true, LocalFilePath: target}).Error; err != nil {
			t.Fatal(err)
		}
		calls := 0
		s.SyncDriver = &incomplete115PathDriver{fakeDirectoryScanDriver: fakeDirectoryScanDriver{}, detail: func(context.Context, string) (*SyncFileCache, error) {
			calls++
			parent := "A／B"
			if moved {
				parent = "Moved"
			}
			return &SyncFileCache{FileId: "previous", ParentId: "fullwidth", Path: "Media/" + parent, FileName: "movie.mkv", SourceType: models.SourceType115,
				Paths: []v115open.FileDetailPath{{FileId: "root", Name: "Media"}, {FileId: "fullwidth", Name: parent}}}, nil
		}}
		owner, err := resolveLatest115StrmOwner(s.Context, s, current)
		if calls != 1 || moved && (err != nil || !owner) || !moved && (err == nil || owner) {
			t.Fatalf("过期账本误阻断或真实冲突漏检：moved=%t owner=%t calls=%d err=%v", moved, owner, calls, err)
		}
	}
}

func Test115WindowsCaseInsensitiveNameConflicts(t *testing.T) {
	test115WindowsCaseInsensitiveNameConflicts(t, setupStrmExclusionTestDB)
}

func test115WindowsCaseInsensitiveNameConflicts(t *testing.T, setup func(*testing.T) (*models.Account, *models.SyncPath)) {
	t.Helper()
	if filepath.Separator != '\\' {
		t.Skip("仅 Windows 使用大小写等价目标")
	}
	for _, tc := range []struct {
		names    [2]string
		conflict bool
	}{
		{[2]string{"CON.mkv", "_con.mkv"}, true}, {[2]string{"A/BÄ.mkv", "a／bä.mkv"}, true},
		{[2]string{"A/BI.mkv", "a／bi.mkv"}, true}, {[2]string{"A/ΟΣ.mkv", "a／οσ.mkv"}, true},
		{[2]string{"A/İ.mkv", "a／i.mkv"}, false}, {[2]string{"A/𐐀.mkv", "a／𐐨.mkv"}, false},
		{[2]string{"A/BK.mkv", "A／BK.mkv"}, false},
	} {
		for _, mode := range []string{"scan", "generation"} {
			t.Run(tc.names[0]+"/"+mode, func(t *testing.T) {
				account, sp := setup(t)
				s := newSyncStrm(account, sp.ID, "Media", "root", t.TempDir(), SyncStrmConfig{VideoExt: []string{".mkv"}}, false, 0, false, false)
				t.Cleanup(s.Cancel)
				files := []*SyncFileCache{}
				for i, name := range []string{tc.names[0], tc.names[1], "normal.mkv"} {
					file := &SyncFileCache{SourceType: models.SourceType115, FileId: fmt.Sprint(i + 1), ParentId: "root", Path: "Media", FileName: name, FileType: v115open.TypeFile, IsVideo: true}
					file.GetLocalFilePath(s.TargetPath, s.SourcePath)
					files = append(files, file)
				}
				target := files[1].LocalFilePath
				writeScopeFile(t, target)
				driver := &generationDirectoryTestDriver{}
				driver.list = func(context.Context) ([]*SyncFileCache, error) { return files, nil }
				driver.strmContent = "fixture"
				s.SyncDriver = driver
				if mode == "scan" {
					for _, file := range files {
						if err := s.memSyncCache.Insert(file); err != nil {
							t.Fatal(err)
						}
					}
					if err := s.process115CollectedFiles(); err != nil {
						t.Fatal(err)
					}
					wantGenerated, wantFailed := int64(3), 0
					if tc.conflict {
						wantGenerated, wantFailed = 1, 2
					}
					if s.NewStrm != wantGenerated || s.scanResultSnapshot().FailedFiles != wantFailed || driver.calls != 0 {
						t.Fatalf("冲突判断错误或产生补查：%+v generated=%d calls=%d", s.scanResultSnapshot(), s.NewStrm, driver.calls)
					}
					if !tc.conflict {
						for _, file := range files {
							if content, err := os.ReadFile(file.LocalFilePath); err != nil || string(content) != "fixture" {
								t.Fatalf("可共存目标未正常生成：%q %q %v", file.LocalFilePath, content, err)
							}
						}
					}
				} else {
					if err := db.Db.Create(&models.SyncFile{SyncPathId: sp.ID, FileId: files[1].FileId, ParentId: "root", FileName: files[1].FileName, IsVideo: true, LocalFilePath: target}).Error; err != nil {
						t.Fatal(err)
					}
					owner, err := resolveLatest115StrmOwner(s.Context, s, files[0])
					_, conflict := errors.AsType[*name115Conflict](err)
					if tc.conflict && (!conflict || owner || driver.calls != 1) || !tc.conflict && (err != nil || !owner || driver.calls != 0) {
						t.Fatalf("旧账本中的大小写等价目标漏检：owner=%t calls=%d err=%v", owner, driver.calls, err)
					}
				}
				if tc.conflict || mode == "generation" {
					if content, err := os.ReadFile(target); err != nil || string(content) != "original" {
						t.Fatalf("覆盖了旧 STRM：%q %v", content, err)
					}
				}
			})
		}
	}
}
