package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func Test115RootLookupUsesOnlyNecessaryRequests(t *testing.T) {
	oldPath, oldID, oldList := read115RootByPath, read115RootByID, list115FilesPage
	t.Cleanup(func() { read115RootByPath, read115RootByID, list115FilesPage = oldPath, oldID, oldList })
	for _, mode := range []string{"normal", "known_literal", "legacy_ambiguous", "replacement", "drive_root"} {
		t.Run(mode, func(t *testing.T) {
			account, sp := setupStrmExclusionTestDB(t)
			s := newSyncStrm(account, sp.ID, "Media/Movies/A", "root", t.TempDir(), SyncStrmConfig{}, false, 0, false, false)
			t.Cleanup(s.Cancel)
			d := NewOpen115Driver(nil)
			d.SetSyncStrm(s)
			parts := []v115open.FileDetailPath{{FileId: "0"}, {FileId: "10", Name: "Media"}, {FileId: "root", Name: "Movies/A"}}
			literal := &v115open.FileDetail{FileId: "root", FileName: "Movies/A", FileCategory: v115open.TypeDir, Paths: parts[:2]}
			pathCalls, idCalls, listCalls := 0, 0, 0
			read115RootByPath = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
				pathCalls++
				if mode == "replacement" {
					return &v115open.FileDetail{FileId: "10", FileName: "Media", FileCategory: v115open.TypeDir, Paths: parts[:1]}, nil
				}
				name, id := "Movies", "root"
				if mode == "legacy_ambiguous" {
					name, id = "A", "nested"
				}
				return &v115open.FileDetail{FileId: id, FileName: name, FileCategory: v115open.TypeDir, Paths: parts[:2]}, nil
			}
			read115RootByID = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
				idCalls++
				copy := *literal
				if mode == "replacement" {
					copy.FileName = "Moved"
				}
				return &copy, nil
			}
			list115FilesPage = func(_ context.Context, _ *v115open.OpenClient, parent string, _, _, _ bool, _, _ int) (*v115open.FileListResp, error) {
				listCalls++
				if parent != "10" {
					t.Fatalf("查询了无关目录：%q", parent)
				}
				return &v115open.FileListResp{Count: 1, Path: []v115open.FileParentPath{{FileId: json.Number("0")}, {FileId: json.Number("10"), Name: "Media"}},
					RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: []v115open.File{{FileId: "new-root", Pid: "10", FileCategory: v115open.TypeDir, FileName: "Movies/A", Aid: "1"}}}}, nil
			}
			var expected []v115open.FileDetailPath
			if mode == "known_literal" || mode == "replacement" {
				expected = parts
			}
			id, remote, wantID := "root", "Media/Movies/A", "root"
			if mode == "normal" {
				remote = "Media/Movies"
			}
			if mode == "replacement" {
				wantID = "new-root"
			}
			if mode == "drive_root" {
				id, remote, wantID = "0", "/", "0"
			}
			root, err := d.prepareRoot(t.Context(), remote, id, expected)
			if err != nil || root.FileId != wantID {
				t.Fatalf("定位错误：root=%+v err=%v", root, err)
			}
			wantPath, wantIDCalls, wantList := 1, 0, 0
			switch mode {
			case "known_literal":
				wantPath, wantIDCalls = 0, 1
			case "legacy_ambiguous":
				wantIDCalls = 1
			case "replacement":
				wantIDCalls, wantList = 1, 1
			case "drive_root":
				wantPath = 0
			}
			if pathCalls != wantPath || idCalls != wantIDCalls || listCalls != wantList {
				t.Fatalf("非必要请求：path=%d id=%d list=%d", pathCalls, idCalls, listCalls)
			}
		})
	}
}

func Test115LegacyRootPersistsComponentsAndReacquiresActualScope(t *testing.T) {
	s := newRootEvidenceTestSync(t)
	originChanges := 0
	models.SetStrmOriginsChangeHook(func() { originChanges++ })
	t.Cleanup(func() { models.SetStrmOriginsChangeHook(nil) })
	var sp models.SyncPath
	if err := db.Db.First(&sp, s.SyncPathId).Error; err != nil {
		t.Fatal(err)
	}
	sp.CustomConfig, sp.StrmBaseUrl = true, "http://qms.test"
	if err := db.Db.Save(&sp).Error; err != nil {
		t.Fatal(err)
	}
	oldPath, oldID := read115RootByPath, read115RootByID
	t.Cleanup(func() { read115RootByPath, read115RootByID = oldPath, oldID })
	pathCalls, idCalls := 0, 0
	read115RootByPath = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
		pathCalls++
		return &v115open.FileDetail{FileId: "nested", FileName: "Media", FileCategory: v115open.TypeDir, Paths: []v115open.FileDetailPath{{FileId: "0"}, {FileId: "library", Name: "Library"}}}, nil
	}
	read115RootByID = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
		idCalls++
		return &v115open.FileDetail{FileId: "root", FileName: "Library/Media", FileCategory: v115open.TypeDir, Paths: []v115open.FileDetailPath{{FileId: "0"}}}, nil
	}
	if err := s.acquireScope(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.releaseScope)
	if err := s.prepare115SyncRoot(); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(s.TargetPath, "Library／Media")
	if filepath.Clean(s.scopeLocalRoot) != filepath.Clean(want) || s.GetLocalBaseDir() != filepath.ToSlash(want) {
		t.Fatalf("仍持有拼平路径的范围：scope=%q base=%q", s.scopeLocalRoot, s.GetLocalBaseDir())
	}
	if _, err := s.SyncDriver.GetPathIdByPath(s.Context, s.SourcePath); err != nil {
		t.Fatal(err)
	}
	if err := s.saveRootEvidence(); err != nil {
		t.Fatal(err)
	}
	if evidence := readRootEvidenceTest(t, s); evidence.Ancestors[1].Name != "Library/Media" {
		t.Fatalf("根父链丢失组件：%+v", evidence)
	}
	s.releaseScope()
	if err := db.Db.First(&sp, s.SyncPathId).Error; err != nil {
		t.Fatal(err)
	}
	if sp.RootPathsStr == "" || filepath.Clean(sp.GetFullLocalPath()) != filepath.Clean(want) {
		t.Fatalf("重载配置丢失根：%+v", sp)
	}
	next := newSyncStrmWithConfig(&sp, s.Account, configFromSyncPath(&sp), false)
	t.Cleanup(next.Cancel)
	if err := next.acquireScope(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(next.releaseScope)
	if err := next.prepare115SyncRoot(); err != nil {
		t.Fatal(err)
	}
	next.releaseScope()
	if pathCalls != 1 || idCalls != 2 || originChanges != 1 {
		t.Fatalf("后续任务重复消歧或未刷新实际输出根：path=%d id=%d origins=%d", pathCalls, idCalls, originChanges)
	}
}

func Test115SpecialRootSingleFileUsesSavedScopeWithoutRemoteLookup(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	parts := []v115open.FileDetailPath{{FileId: "0"}, {FileId: "parent", Name: "Top/Folder"}, {FileId: sp.BaseCid, Name: "Movies\\2026"}}
	sp.RemotePath = models.Raw115RootPath(parts)
	if err := sp.Set115RootPaths(parts); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Save(sp).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(sp, sp.ID).Error; err != nil {
		t.Fatal(err)
	}
	service := newTestGenerationService(t, sp, account)
	service.buildSyncer = func(loaded *models.SyncPath, account *models.Account, _ *SyncStrmConfig) (*SyncStrm, error) {
		s := newSyncStrm(account, loaded.ID, loaded.RemotePath, loaded.BaseCid, loaded.LocalPath, SyncStrmConfig{VideoExt: []string{".mkv"}, StrmBaseUrl: "http://qms.test"}, false, 0, false, false)
		s.SyncDriver = &fakeDirectoryScanDriver{strmContent: "http://qms.test/movie"}
		return s, nil
	}
	service.detailByFileID = func(context.Context, *SyncStrm, string) (*SyncFileCache, error) {
		t.Fatal("完整任务不应补查网盘")
		return nil, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }
	task := generationScopeTask(account, sp)
	task.Path = sp.RemotePath + "/Season 1"
	result, err := service.Generate(t.Context(), StrmGenerationInput{Task: task})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(sp.LocalPath, "Top／Folder", "Movies＼2026", "Season 1", "movie.strm")
	if _, err := os.Stat(want); err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(result.SyncFile.LocalFilePath) != filepath.Clean(want) || result.SyncFile.RemoteDirPath != task.Path {
		t.Fatalf("生成或远端原名改变：%+v", result.SyncFile)
	}
}

func Test115RootExclusionsUseActualNames(t *testing.T) {
	parts := []v115open.FileDetailPath{{FileId: "0"}, {FileId: "ancestor", Name: "Top/Folder"}, {FileId: "root", Name: "Movies\\2026"}}
	s := &SyncStrm{Account: &models.Account{SourceType: models.SourceType115}, SourcePath: models.Raw115RootPath(parts), root115Parts: parts}
	for rule, want := range map[string]bool{"folder": false, "movies": false, "2026": false, "top/folder": true, "movies\\2026": true, "season 1": true} {
		s.Config.ExcludeNames = []string{rule}
		if got := s.IsExcludePath(s.SourcePath); got != (want && rule != "season 1") {
			t.Errorf("规则 %q 错误匹配同步根：got=%v", rule, got)
		}
		if got := s.IsExcludePath(s.SourcePath + "/Season 1"); got != want {
			t.Errorf("规则 %q 错误拆分根名称：got=%v want=%v", rule, got, want)
		}
	}
}

func TestCompareLocalFilesWithTempTableUsesSanitized115LocalBaseDir(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	parts := []v115open.FileDetailPath{
		{FileId: "0"},
		{FileId: sp.BaseCid, Name: "Library/Media"},
	}
	sp.RemotePath = models.Raw115RootPath(parts)
	if err := sp.Set115RootPaths(parts); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Save(sp).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(sp, sp.ID).Error; err != nil {
		t.Fatal(err)
	}

	s := newSyncStrmWithConfig(sp, account, SyncStrmConfig{
		VideoExt:              []string{".mkv"},
		MetaExt:               []string{".nfo"},
		StrmBaseUrl:           "http://qms.test",
		EnableDownloadMeta:    0,
		DelEmptyLocalDir:      false,
		NetNotFoundFileAction: models.SyncTreeItemMetaActionDelete,
	}, false)
	t.Cleanup(s.Cancel)

	sanitizedBase := s.GetLocalBaseDir()
	wantBase := filepath.ToSlash(filepath.Join(sp.LocalPath, "Library／Media"))
	if sanitizedBase != wantBase {
		t.Fatalf("GetLocalBaseDir() = %q，期望 %q", sanitizedBase, wantBase)
	}
	keepFile := filepath.Join(sanitizedBase, "keep.strm")
	orphanFile := filepath.Join(sanitizedBase, "orphan.strm")
	writeScopeFile(t, keepFile)
	writeScopeFile(t, orphanFile)

	if err := s.memSyncCache.Insert(&SyncFileCache{
		FileId:        "keep-1",
		ParentId:      sp.BaseCid,
		FileName:      "keep.mkv",
		FileType:      v115open.TypeFile,
		SourceType:    models.SourceType115,
		IsVideo:       true,
		Path:          sp.RemotePath,
		LocalFilePath: filepath.ToSlash(keepFile),
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.compareLocalFilesWithTempTable(); err != nil {
		t.Fatalf("compareLocalFilesWithTempTable() error = %v", err)
	}
	if len(s.scanFailures) > 0 {
		t.Fatalf("合法 115 转义根目录比对不应记录扫描失败：%+v", s.scanFailures)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("缓存中的有效 STRM 文件应保留：%v", err)
	}
	if _, err := os.Stat(orphanFile); !os.IsNotExist(err) {
		t.Fatalf("已不存在于缓存的孤立 STRM 文件应被清理，stat err=%v", err)
	}
}

func Test115SanitizedRootSyncPreloadAndFailureProtection(t *testing.T) {
	for _, rootCase := range []struct {
		name          string
		rawName       string
		sanitizedName string
	}{
		{name: "slash", rawName: "Library/Media", sanitizedName: "Library／Media"},
		{name: "backslash", rawName: `Movies\2026`, sanitizedName: "Movies＼2026"},
	} {
		for _, mode := range []string{"first_sync", "full_sync", "tmp_sync"} {
			t.Run(rootCase.name+"/"+mode, func(t *testing.T) {
				account, sp := setupStrmExclusionTestDB(t)
				if err := db.Db.AutoMigrate(&models.SyncRootEvidence{}); err != nil {
					t.Fatal(err)
				}
				parts := []v115open.FileDetailPath{
					{FileId: "0"},
					{FileId: sp.BaseCid, Name: rootCase.rawName},
				}
				sp.RemotePath = models.Raw115RootPath(parts)
				sp.IsFullSync = mode == "full_sync"
				if err := sp.Set115RootPaths(parts); err != nil {
					t.Fatal(err)
				}
				if err := db.Db.Save(sp).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Db.First(sp, sp.ID).Error; err != nil {
					t.Fatal(err)
				}

				cfg := SyncStrmConfig{
					VideoExt:              []string{".mkv"},
					MetaExt:               []string{".nfo"},
					StrmBaseUrl:           "http://qms.test",
					EnableDownloadMeta:    0,
					DelEmptyLocalDir:      false,
					NetNotFoundFileAction: models.SyncTreeItemMetaActionDelete,
				}
				s := newSyncStrmWithConfig(sp, account, cfg, false)
				if mode == "tmp_sync" {
					s.TmpSyncPath = true
				}
				t.Cleanup(func() { s.Cancel(); s.Logger.Close() })
				s.threadSettings.FileListPageSize = 100

				preloadCalls := 0
				oldList := list115FilesPage
				t.Cleanup(func() { list115FilesPage = oldList })
				list115FilesPage = func(_ context.Context, _ *v115open.OpenClient, parentID string, showCur bool, onlyDir bool, _ bool, _, _ int) (*v115open.FileListResp, error) {
					if parentID != sp.BaseCid {
						return nil, os.ErrNotExist
					}
					if onlyDir {
						preloadCalls++
						return &v115open.FileListResp{
							Count:   0,
							PathStr: sp.RemotePath,
							Path: []v115open.FileParentPath{
								{FileId: json.Number("0")},
								{FileId: json.Number(sp.BaseCid), Name: rootCase.rawName},
							},
						}, nil
					}
					_ = showCur
					return &v115open.FileListResp{
						Count:   1,
						PathStr: sp.RemotePath,
						Path: []v115open.FileParentPath{
							{FileId: json.Number("0")},
							{FileId: json.Number(sp.BaseCid), Name: rootCase.rawName},
						},
						RespBaseBool: v115open.RespBaseBool[[]v115open.File]{
							Data: []v115open.File{
								{
									FileId:       "root-video-1",
									Pid:          sp.BaseCid,
									FileName:     "root-movie.mkv",
									PickCode:     "pick-root-1",
									FileCategory: v115open.TypeFile,
									FileSize:     2048,
									Utime:        1700000000,
									Sha1:         "sha-root-1",
									Aid:          "1",
								},
							},
						},
					}, nil
				}

				baseDriver := NewOpen115Driver(nil)
				baseDriver.SetSyncStrm(s)
				s.SyncDriver = &fileRepair115Driver{
					StorageDriver: baseDriver,
					detail: func(_ context.Context, id string) (*SyncFileCache, error) {
						if id == "root-video-1" {
							return &SyncFileCache{
								FileId:     "root-video-1",
								ParentId:   sp.BaseCid,
								FileName:   "root-movie.mkv",
								FileType:   v115open.TypeFile,
								SourceType: models.SourceType115,
								Path:       sp.RemotePath,
								Paths:      parts,
							}, nil
						}
						return nil, os.ErrNotExist
					},
				}

				sanitizedBase := filepath.Join(sp.LocalPath, rootCase.sanitizedName)
				existingProtected := filepath.Join(sanitizedBase, "failing.strm")
				orphanStrm := filepath.Join(sanitizedBase, "orphan.strm")
				writeScopeFile(t, existingProtected)
				writeScopeFile(t, orphanStrm)

				s.Start115Sync()
				if len(s.PathErrChan) != 0 {
					t.Fatalf("Start115Sync() 返回致命错误：%v", <-s.PathErrChan)
				}
				if s.NewStrm != 1 || len(s.scanResultSnapshot().Failures) != 0 {
					t.Fatalf("转义根文件生成失败：NewStrm=%d failures=%+v", s.NewStrm, s.scanResultSnapshot().Failures)
				}
				wantStrm := filepath.Join(sanitizedBase, "root-movie.strm")
				requireScopeFile(t, wantStrm, true)

				if preloadCalls != 1 {
					t.Fatalf("预取目录调用次数 = %d，期望 1", preloadCalls)
				}
				// 根目录事实必须保留本地转义路径，而不是回退到未转义路径。
				if fact := s.sync115.paths[sp.BaseCid]; fact.localPath != rootCase.sanitizedName {
					t.Fatalf("根目录 fact.localPath = %q，期望 %q", fact.localPath, rootCase.sanitizedName)
				}

				// 模拟未填充 LocalFilePath 的根目录文件失败，校验 recordFileFailure 保护转义本地路径而非错误路径。
				s.recordFileFailure(&SyncFileCache{
					FileId:     "failing-video",
					ParentId:   sp.BaseCid,
					Path:       sp.RemotePath,
					FileName:   "failing.mkv",
					FileType:   v115open.TypeFile,
					SourceType: models.SourceType115,
					IsVideo:    true,
				}, os.ErrPermission)

				if err := s.compareLocalFilesWithTempTable(); err != nil {
					t.Fatalf("compareLocalFilesWithTempTable() error = %v", err)
				}
				requireScopeFile(t, wantStrm, true)
				requireScopeFile(t, existingProtected, true)
				requireScopeFile(t, orphanStrm, false)
			})
		}
	}
}

func Test115RestoreAndApplyPathsRespectSanitizedRootParts(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	parts := []v115open.FileDetailPath{
		{FileId: "0"},
		{FileId: sp.BaseCid, Name: "Library/Media"},
	}
	sp.RemotePath = models.Raw115RootPath(parts)
	if err := sp.Set115RootPaths(parts); err != nil {
		t.Fatal(err)
	}
	s := newSyncStrmWithConfig(sp, account, SyncStrmConfig{VideoExt: []string{".mkv"}, StrmBaseUrl: "http://qms.test"}, false)
	t.Cleanup(func() { s.Cancel(); s.Logger.Close() })

	// 确定性验证：子目录先于无名根父项递归时，不能把未转义的 fact.path 写回父项 localPath。
	directFacts := map[string]verified115Path{
		sp.BaseCid:   {path: sp.RemotePath, within: true, root: true},
		"sub-direct": {path: sp.RemotePath + "/Direct", name: "Direct", parentPath: sp.RemotePath, parentID: sp.BaseCid, within: true},
	}
	if got := s.restore115LocalPath("sub-direct", directFacts); got != "Library／Media/Direct" {
		t.Fatalf("无名根父项递归结果 = %q，期望 %q", got, "Library／Media/Direct")
	}
	if gotRoot := directFacts[sp.BaseCid].localPath; gotRoot != "Library／Media" {
		t.Fatalf("无名根父项 localPath = %q，期望 %q", gotRoot, "Library／Media")
	}

	s.sync115 = &Sync115{
		paths: map[string]verified115Path{
			sp.BaseCid:   {path: sp.RemotePath, within: true, root: true},
			"sub-direct": {path: sp.RemotePath + "/Direct", name: "Direct", parentPath: sp.RemotePath, parentID: sp.BaseCid, within: true},
			"sub-1":      {path: sp.RemotePath + "/Sub", name: "Sub", parentPath: sp.RemotePath, parentID: "missing-parent", within: true},
		},
	}
	rootFile := &SyncFileCache{FileId: "f-root", ParentId: sp.BaseCid, FileName: "root.mkv", FileType: v115open.TypeFile, SourceType: models.SourceType115, IsVideo: true}
	directFile := &SyncFileCache{FileId: "f-direct", ParentId: "sub-direct", FileName: "direct.mkv", FileType: v115open.TypeFile, SourceType: models.SourceType115, IsVideo: true}
	subFile := &SyncFileCache{FileId: "f-sub", ParentId: "sub-1", FileName: "sub.mkv", FileType: v115open.TypeFile, SourceType: models.SourceType115, IsVideo: true}
	for _, file := range []*SyncFileCache{rootFile, directFile, subFile} {
		if err := s.memSyncCache.Insert(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.apply115Paths(); err != nil {
		t.Fatalf("apply115Paths() error = %v", err)
	}
	wantRoot := filepath.ToSlash(filepath.Join(sp.LocalPath, "Library／Media", "root.strm"))
	wantDirect := filepath.ToSlash(filepath.Join(sp.LocalPath, "Library／Media", "Direct", "direct.strm"))
	wantSub := filepath.ToSlash(filepath.Join(sp.LocalPath, "Library／Media", "Sub", "sub.strm"))
	if rootFile.LocalFilePath != wantRoot {
		t.Fatalf("根目录文件 LocalFilePath = %q，期望 %q", rootFile.LocalFilePath, wantRoot)
	}
	if directFile.LocalFilePath != wantDirect {
		t.Fatalf("直接子目录文件 LocalFilePath = %q，期望 %q", directFile.LocalFilePath, wantDirect)
	}
	if subFile.LocalFilePath != wantSub {
		t.Fatalf("缺失父项子目录文件 LocalFilePath = %q，期望 %q", subFile.LocalFilePath, wantSub)
	}
}

func Test115PublishPathsSameFlattenedPathMoveDoesNotInheritStaleHistory(t *testing.T) {
	account, sp := setupStrmExclusionTestDB(t)
	s := newSyncStrm(account, sp.ID, "Media", "10", t.TempDir(), SyncStrmConfig{VideoExt: []string{".mkv"}, StrmBaseUrl: "http://qms.test"}, false, 0, false, false)
	t.Cleanup(func() { s.Cancel(); s.Logger.Close() })

	s.sync115 = &Sync115{
		historicalPaths: map[string]verified115Path{
			"dir-1": {
				path:       "Media/A/B",
				name:       "A/B",
				parentPath: "Media",
				parentID:   "10",
				localPath:  "Media/A／B",
				mtime:      12345,
				within:     true,
			},
		},
	}
	// 目录从 Media->("A/B") 移动到 Media/A->("B")：拼平路径仍为 Media/A/B，但父目录与组件名已变化。
	if err := s.publish115Paths(s.Context, map[string]verified115Path{
		"10":    {path: "Media", name: "Media", parentID: "0", localPath: "Media", within: true, root: true},
		"20":    {path: "Media/A", name: "A", parentPath: "Media", parentID: "10", localPath: "Media/A", within: true},
		"dir-1": {path: "Media/A/B", name: "B", parentPath: "Media/A", parentID: "20", within: true},
	}); err != nil {
		t.Fatalf("publish115Paths() error = %v", err)
	}
	got := s.sync115.paths["dir-1"]
	if got.localPath != "" || got.mtime != 0 || got.parentID != "20" || got.name != "B" {
		t.Fatalf("同拼平路径移动错误继承了旧历史字段：%+v", got)
	}
	if err := s.apply115Paths(); err != nil {
		t.Fatalf("apply115Paths() error = %v", err)
	}
	cached, _ := s.memSyncCache.GetByFileId("dir-1")
	wantLocal := filepath.ToSlash(filepath.Join(s.TargetPath, "Media", "A", "B"))
	if cached == nil || cached.LocalFilePath != wantLocal {
		t.Fatalf("移动后目录本地路径 = %+v，期望 %q", cached, wantLocal)
	}
}

func Test115BackslashRootWebhookFileDeleteResolvesNormalizedPath(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmWebhookRequest{}); err != nil {
		t.Fatal(err)
	}
	parts := []v115open.FileDetailPath{
		{FileId: "0"},
		{FileId: sp.BaseCid, Name: `Movies\2026`},
	}
	sp.RemotePath = models.Raw115RootPath(parts)
	if err := sp.Set115RootPaths(parts); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Save(sp).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(sp, sp.ID).Error; err != nil {
		t.Fatal(err)
	}

	webhookSvc := NewWebhookService()
	webhookSvc.notify = func() {}

	// 非匹配兄弟路径不应命中 Movies\2026 同步根。
	if _, err := webhookSvc.SubmitWebhookFile(t.Context(), WebhookFileRequest{
		SyncPathID: sp.ID,
		WebhookFileItem: WebhookFileItem{
			Action:     WebhookFileActionDelete,
			RemotePath: "/Movies/20260/a/other.mkv",
		},
	}); err == nil {
		t.Fatal("兄弟路径 /Movies/20260/a/other.mkv 应被同步根目录边界校验拒绝")
	}

	service := newTestGenerationService(t, sp, account)
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }

	for _, tc := range []struct {
		name       string
		remotePath string
		wantPath   string
		localRel   []string
	}{
		{
			name:       "normalized_root_file",
			remotePath: "/Movies/2026/root.mkv",
			wantPath:   "/Movies/2026",
			localRel:   []string{"Movies＼2026", "root.strm"},
		},
		{
			name:       "normalized_subdir_file",
			remotePath: "/Movies/2026/Season 1/movie.mkv",
			wantPath:   "/Movies/2026/Season 1",
			localRel:   []string{"Movies＼2026", "Season 1", "movie.strm"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			submitRes, err := webhookSvc.SubmitWebhookFile(t.Context(), WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:     WebhookFileActionDelete,
					RemotePath: tc.remotePath,
				},
			})
			if err != nil || len(submitRes.TaskIDs) != 1 {
				t.Fatalf("SubmitWebhookFile(%q) failed: res=%+v err=%v", tc.remotePath, submitRes, err)
			}
			var task models.StrmGenerationTask
			if err := db.Db.First(&task, submitRes.TaskIDs[0]).Error; err != nil {
				t.Fatal(err)
			}
			if task.Path != tc.wantPath {
				t.Fatalf("webhook task.Path = %q, want %q", task.Path, tc.wantPath)
			}

			localStrm := filepath.Join(append([]string{sp.LocalPath}, tc.localRel...)...)
			writeScopeFile(t, localStrm)

			res, err := service.Generate(t.Context(), StrmGenerationInput{Task: &task})
			if err != nil {
				t.Fatalf("file_delete Generate() error = %v", err)
			}
			if !res.Changed {
				t.Fatalf("file_delete expected Changed=true, got %+v", res)
			}
			if _, err := os.Stat(localStrm); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("本地 STRM 文件应已被删除: path=%q err=%v", localStrm, err)
			}
		})
	}
}

func Test115BackslashRootWebhookFileDeleteCleansSyncFileAndMultiVersion(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmWebhookRequest{}); err != nil {
		t.Fatal(err)
	}
	parts := []v115open.FileDetailPath{
		{FileId: "0"},
		{FileId: sp.BaseCid, Name: `Movies\2026`},
	}
	sp.RemotePath = models.Raw115RootPath(parts)
	sp.StrmBaseUrl = "http://qms.test"
	if err := sp.Set115RootPaths(parts); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Save(sp).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(sp, sp.ID).Error; err != nil {
		t.Fatal(err)
	}

	webhookSvc := NewWebhookService()
	webhookSvc.notify = func() {}
	service := newTestGenerationService(t, sp, account)
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }

	submitAndRunDelete := func(t *testing.T, remotePath string) *StrmGenerationResult {
		t.Helper()
		submitRes, err := webhookSvc.SubmitWebhookFile(t.Context(), WebhookFileRequest{
			SyncPathID: sp.ID,
			WebhookFileItem: WebhookFileItem{
				Action:     WebhookFileActionDelete,
				RemotePath: remotePath,
			},
		})
		if err != nil || len(submitRes.TaskIDs) != 1 {
			t.Fatalf("SubmitWebhookFile(%q) failed: res=%+v err=%v", remotePath, submitRes, err)
		}
		var task models.StrmGenerationTask
		if err := db.Db.First(&task, submitRes.TaskIDs[0]).Error; err != nil {
			t.Fatal(err)
		}
		res, err := service.Generate(t.Context(), StrmGenerationInput{Task: &task})
		if err != nil {
			t.Fatalf("file_delete Generate(%q) error = %v", remotePath, err)
		}
		return res
	}

	t.Run("single_version_deletes_strm_and_sync_file_row", func(t *testing.T) {
		localStrm := filepath.Join(sp.LocalPath, "Movies＼2026", "Season 1", "solo.strm")
		writeScopeFile(t, localStrm)
		row := models.SyncFile{
			SyncPathId:    sp.ID,
			AccountId:     account.ID,
			SourceType:    models.SourceType115,
			FileId:        "vid-solo",
			V115PickCode:  "pc-solo",
			RemoteDirPath: `Movies\2026/Season 1`,
			FileName:      "solo.mkv",
			LocalFilePath: filepath.ToSlash(localStrm),
			IsVideo:       true,
			ModifiedAt:    1000,
		}
		if err := db.Db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}

		res := submitAndRunDelete(t, "/Movies/2026/Season 1/solo.mkv")
		if !res.Changed || res.SyncFile == nil || res.SyncFile.ID != row.ID {
			t.Fatalf("expected SyncFile deletion for normalized remote_path, got res=%+v", res)
		}
		if _, err := os.Stat(localStrm); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("solo.strm should be removed, err=%v", err)
		}
		var count int64
		if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", row.ID).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("sync_files row id=%d was orphaned after normalized webhook delete", row.ID)
		}
	})

	t.Run("multi_version_delete_does_not_resurrect_deleted_version", func(t *testing.T) {
		localStrm := filepath.Join(sp.LocalPath, "Movies＼2026", "Season 1", "movie.strm")
		if err := os.MkdirAll(filepath.Dir(localStrm), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(localStrm, []byte("http://qms.test/115/url?pickcode=pc-mkv"), 0600); err != nil {
			t.Fatal(err)
		}
		mkvRow := models.SyncFile{
			SyncPathId:    sp.ID,
			AccountId:     account.ID,
			SourceType:    models.SourceType115,
			FileId:        "vid-mkv",
			V115PickCode:  "pc-mkv",
			RemoteDirPath: `Movies\2026/Season 1`,
			FileName:      "movie.mkv",
			LocalFilePath: filepath.ToSlash(localStrm),
			IsVideo:       true,
			ModifiedAt:    2000,
		}
		mp4Row := models.SyncFile{
			SyncPathId:    sp.ID,
			AccountId:     account.ID,
			SourceType:    models.SourceType115,
			FileId:        "vid-mp4",
			V115PickCode:  "pc-mp4",
			RemoteDirPath: `Movies\2026/Season 1`,
			FileName:      "movie.mp4",
			LocalFilePath: filepath.ToSlash(localStrm),
			IsVideo:       true,
			ModifiedAt:    1000,
		}
		if err := db.Db.Create(&mkvRow).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(&mp4Row).Error; err != nil {
			t.Fatal(err)
		}

		// 第一步：删除 movie.mkv，应清理 movie.mkv 的 sync_files 行并将 movie.strm 切换至 movie.mp4。
		res1 := submitAndRunDelete(t, "/Movies/2026/Season 1/movie.mkv")
		if !res1.Changed || res1.SyncFile == nil || res1.SyncFile.ID != mkvRow.ID {
			t.Fatalf("first multi-version delete unexpected result: %+v", res1)
		}
		rawAfterFirst, err := os.ReadFile(localStrm)
		if err != nil {
			t.Fatalf("movie.strm should remain after first delete: %v", err)
		}
		if !strings.Contains(string(rawAfterFirst), "pc-mp4") || strings.Contains(string(rawAfterFirst), "pc-mkv") {
			t.Fatalf("movie.strm should be rewritten to pc-mp4, got %q", string(rawAfterFirst))
		}
		var remaining []models.SyncFile
		if err := db.Db.Where("sync_path_id = ? AND file_id IN ?", sp.ID, []string{"vid-mkv", "vid-mp4"}).Order("id ASC").Find(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		if len(remaining) != 1 || remaining[0].ID != mp4Row.ID {
			t.Fatalf("after deleting movie.mkv, expected only movie.mp4 row to remain, got %+v", remaining)
		}

		// 第二步：再删除 movie.mp4，应彻底移除 movie.strm 与全部行，绝不复活已删除的 movie.mkv。
		res2 := submitAndRunDelete(t, "/Movies/2026/Season 1/movie.mp4")
		if !res2.Changed || res2.SyncFile == nil || res2.SyncFile.ID != mp4Row.ID {
			t.Fatalf("second multi-version delete unexpected result: %+v", res2)
		}
		if _, err := os.Stat(localStrm); !errors.Is(err, os.ErrNotExist) {
			content, _ := os.ReadFile(localStrm)
			t.Fatalf("movie.strm was resurrected instead of deleted: err=%v content=%q", err, string(content))
		}
		var finalCount int64
		if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = ? AND file_id IN ?", sp.ID, []string{"vid-mkv", "vid-mp4"}).Count(&finalCount).Error; err != nil {
			t.Fatal(err)
		}
		if finalCount != 0 {
			t.Fatalf("expected 0 remaining sync_files rows after deleting both versions, got %d", finalCount)
		}
	})
}
