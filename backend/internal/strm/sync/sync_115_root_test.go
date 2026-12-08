package syncstrm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
