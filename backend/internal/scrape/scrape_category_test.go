package scrape

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 返回固定分类名的桩实现，用于验证分类名的清理
type stubCategoryImpl struct {
	name     string
	category *models.ScrapePathCategory
}

func (s stubCategoryImpl) DoCategory(*models.ScrapeMediaFile) (string, *models.ScrapePathCategory) {
	return s.name, s.category
}

// 二级分类名参与目标路径拼接，必须先收敛为安全的相对路径
func TestGenerateCategorySanitizesPathTraversal(t *testing.T) {
	tests := []struct {
		name         string
		categoryName string
		expected     string
	}{
		{name: "正常分类名", categoryName: "华语电影", expected: "华语电影"},
		{name: "上级目录片段", categoryName: "../../outside", expected: "outside"},
		{name: "反斜杠上级目录", categoryName: `..\..\outside`, expected: "outside"},
		{name: "绝对路径", categoryName: "/etc", expected: "etc"},
		{name: "只有上级目录", categoryName: "../..", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupRenameTemplateTestDB(t)
			destRoot := t.TempDir()
			scrapePath := &models.ScrapePath{
				MediaType:      models.MediaTypeMovie,
				SourceType:     models.SourceTypeLocal,
				ScrapeType:     models.ScrapeTypeScrapeAndRename,
				RenameType:     models.RenameTypeMove,
				DestPath:       destRoot,
				DestPathId:     destRoot,
				EnableCategory: true,
			}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:      models.MediaTypeMovie,
				ScrapeType:     models.ScrapeTypeScrapeAndRename,
				EnableCategory: true,
				DestPath:       destRoot,
				DestPathId:     destRoot,
				NewPathName:    "影片 (2024)",
				VideoFilename:  "影片.mkv",
			}
			impl := &movieScrapeImpl{
				ScrapeBase: ScrapeBase{
					scrapePath:   scrapePath,
					categoryImpl: stubCategoryImpl{name: tt.categoryName, category: &models.ScrapePathCategory{}},
				},
			}

			if err := impl.GenrateCategory(mediaFile); err != nil {
				t.Fatalf("计算二级分类失败: %v", err)
			}
			if mediaFile.CategoryName != tt.expected {
				t.Errorf("分类名不符\n期望: %s\n实际: %s", tt.expected, mediaFile.CategoryName)
			}
			if err := helpers.EnsureWithinDir(destRoot, mediaFile.GetDestFullMoviePath()); err != nil {
				t.Errorf("目标路径跨出目标根目录：%v", err)
			}
		})
	}
}

// 即使数据库里存有跨出目标目录的旧值，创建目录前也必须拦下
func TestMakeParentPathRejectsEscapingDestRoot(t *testing.T) {
	tests := []struct {
		name        string
		pathName    string
		category    string
		expectError bool
	}{
		{name: "正常目标路径通过", pathName: "影片 (2024)", category: "华语电影"},
		{name: "文件夹名跨出目标目录被拒绝", pathName: "../outside", expectError: true},
		{name: "分类名跨出目标目录被拒绝", pathName: "影片 (2024)", category: "../..", expectError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupRenameTemplateTestDB(t)
			root := t.TempDir()
			destRoot := filepath.Join(root, "dest")
			if err := os.MkdirAll(destRoot, 0o777); err != nil {
				t.Fatalf("创建目标目录失败: %v", err)
			}
			scrapePath := &models.ScrapePath{
				MediaType:  models.MediaTypeMovie,
				SourceType: models.SourceTypeLocal,
				ScrapeType: models.ScrapeTypeScrapeAndRename,
				RenameType: models.RenameTypeMove,
				DestPath:   destRoot,
				DestPathId: destRoot,
			}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:      models.MediaTypeMovie,
				ScrapeType:     models.ScrapeTypeScrapeAndRename,
				DestPath:       destRoot,
				DestPathId:     destRoot,
				NewPathName:    tt.pathName,
				CategoryName:   tt.category,
				EnableCategory: tt.category != "",
				VideoFilename:  "影片.mkv",
				Media:          &models.Media{Name: "影片"},
			}
			impl, err := NewMovieScrapeImpl(scrapePath, &CategoryState{}, context.Background(), nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = impl.Close() })

			err = impl.MakeParentPath(mediaFile, nil)
			if tt.expectError {
				if err == nil {
					t.Fatalf("期望拒绝创建目录，实际成功：%s", mediaFile.NewPathId)
				}
				if helpers.PathExists(filepath.Join(root, "outside")) {
					t.Errorf("被拒绝的目录不应该被创建：%s", filepath.Join(root, "outside"))
				}
				return
			}
			if err != nil {
				t.Fatalf("创建目标目录失败: %v", err)
			}
			if !helpers.PathExists(mediaFile.NewPathId) {
				t.Errorf("目标目录未创建：%s", mediaFile.NewPathId)
			}
		})
	}
}

type mkdirCaptureRenameImpl struct {
	renameImpl
	calls []struct {
		destFullPath string
		rootPath     string
		rootPathID   string
	}
	returnID string
}

func (c *mkdirCaptureRenameImpl) CheckAndMkDir(destFullPath, rootPath, rootPathID string) (string, error) {
	c.calls = append(c.calls, struct {
		destFullPath string
		rootPath     string
		rootPathID   string
	}{destFullPath: destFullPath, rootPath: rootPath, rootPathID: rootPathID})
	return c.returnID, nil
}

// 回归验证 §4.5 Bug #1：MakeParentPath / MakeTvshowPath / MakeSeasonPath 必须透传二级分类或剧集父目录的 parentId 与对应 rootPath。
func TestMakePathsPropagateCategoryAndTvshowParentID(t *testing.T) {
	t.Run("MakeParentPath透传二级分类parentId与parentPath", func(t *testing.T) {
		setupRenameTemplateTestDB(t)
		destRoot := filepath.Join(t.TempDir(), "dest")
		capture := &mkdirCaptureRenameImpl{returnID: "movie-dir-cid"}
		media := &models.Media{Name: "星际穿越"}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:            models.MediaTypeMovie,
			SourceType:           models.SourceType115,
			ScrapeType:           models.ScrapeTypeScrapeAndRename,
			EnableCategory:       true,
			CategoryName:         "华语电影",
			ScrapePathCategoryId: 7,
			DestPath:             destRoot,
			DestPathId:           "dest-root-cid",
			NewPathName:          "星际穿越 (2014)",
			Media:                media,
		}
		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{renameImpl: capture}}
		categoryMap := map[uint]string{7: "cat-cid-7"}

		if err := impl.MakeParentPath(mediaFile, categoryMap); err != nil {
			t.Fatalf("MakeParentPath failed: %v", err)
		}
		if len(capture.calls) != 1 {
			t.Fatalf("CheckAndMkDir 调用次数 = %d，期望 1", len(capture.calls))
		}
		got := capture.calls[0]
		wantDest := filepath.Join(destRoot, "华语电影", "星际穿越 (2014)")
		wantParentPath := filepath.Join(destRoot, "华语电影")
		if got.destFullPath != wantDest || got.rootPath != wantParentPath || got.rootPathID != "cat-cid-7" {
			t.Fatalf("CheckAndMkDir 参数错误：got=%+v, want dest=%q rootPath=%q rootID=%q", got, wantDest, wantParentPath, "cat-cid-7")
		}
		if mediaFile.NewPathId != "movie-dir-cid" || media.PathId != "movie-dir-cid" {
			t.Fatalf("NewPathId 未回写：file=%q media=%q", mediaFile.NewPathId, media.PathId)
		}
	})

	t.Run("MakeTvshowPath与MakeSeasonPath透传parentId与parentPath", func(t *testing.T) {
		setupRenameTemplateTestDB(t)
		if err := db.Db.AutoMigrate(&models.MediaSeason{}); err != nil {
			t.Fatal(err)
		}
		destRoot := filepath.Join(t.TempDir(), "dest")
		capture := &mkdirCaptureRenameImpl{returnID: "tv-dir-cid"}
		media := &models.Media{Name: "绝命毒师"}
		season := &models.MediaSeason{SeasonNumber: 1}
		mediaFile := &models.ScrapeMediaFile{
			ScrapePathId:         1,
			MediaType:            models.MediaTypeTvShow,
			SourceType:           models.SourceType115,
			ScrapeType:           models.ScrapeTypeScrapeAndRename,
			EnableCategory:       true,
			CategoryName:         "欧美剧",
			ScrapePathCategoryId: 9,
			DestPath:             destRoot,
			DestPathId:           "dest-root-cid",
			TvshowPath:           "/src/BreakingBad",
			BatchNo:              "b1",
			NewPathName:          "绝命毒师 (2008)",
			SeasonNumber:         1,
			Media:                media,
			MediaSeason:          season,
		}
		if err := db.Db.Create(mediaFile).Error; err != nil {
			t.Fatal(err)
		}
		categoryMap := map[uint]string{9: "cat-cid-9"}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
			scrapePath:    &models.ScrapePath{},
			categoryState: &CategoryState{CategoryMap: categoryMap},
			renameImpl:    capture,
		}}

		if err := impl.MakeTvshowPath(mediaFile, categoryMap); err != nil {
			t.Fatalf("MakeTvshowPath failed: %v", err)
		}
		if len(capture.calls) != 1 {
			t.Fatalf("MakeTvshowPath 调用 CheckAndMkDir 次数 = %d，期望 1", len(capture.calls))
		}
		gotShow := capture.calls[0]
		wantShowDest := filepath.Join(destRoot, "欧美剧", "绝命毒师 (2008)")
		wantCatPath := filepath.Join(destRoot, "欧美剧")
		if gotShow.destFullPath != wantShowDest || gotShow.rootPath != wantCatPath || gotShow.rootPathID != "cat-cid-9" {
			t.Fatalf("MakeTvshowPath 传参错误：got=%+v, want dest=%q rootPath=%q rootID=%q", gotShow, wantShowDest, wantCatPath, "cat-cid-9")
		}

		capture.returnID = "season-dir-cid"
		if err := impl.MakeSeasonPath(mediaFile); err != nil {
			t.Fatalf("MakeSeasonPath failed: %v", err)
		}
		if len(capture.calls) != 2 {
			t.Fatalf("MakeSeasonPath 调用 CheckAndMkDir 次数 = %d，期望 2", len(capture.calls))
		}
		gotSeason := capture.calls[1]
		wantSeasonDest := filepath.Join(wantShowDest, "Season 1")
		if gotSeason.destFullPath != wantSeasonDest || gotSeason.rootPath != wantShowDest || gotSeason.rootPathID != "tv-dir-cid" {
			t.Fatalf("MakeSeasonPath 传参错误：got=%+v, want dest=%q rootPath=%q rootID=%q", gotSeason, wantSeasonDest, wantShowDest, "tv-dir-cid")
		}
		if mediaFile.NewSeasonPathId != "season-dir-cid" || season.PathId != "season-dir-cid" {
			t.Fatalf("NewSeasonPathId 未回写：file=%q season=%q", mediaFile.NewSeasonPathId, season.PathId)
		}
	})
}

// 回归验证 §4.5 Bug #6：CategoryMovieImpl / CategoryTvShowImpl 在分类切片为空或含 nil 元素时不得 panic，并安全返回空结果。
func TestCategoryDoCategoryHandlesEmptySlicesWithoutPanic(t *testing.T) {
	setupRenameTemplateTestDB(t)
	movieFile := &models.ScrapeMediaFile{
		MediaType: models.MediaTypeMovie,
		Media: &models.Media{
			Name:             "测试电影",
			OriginalLanguage: "zh",
		},
	}
	tvFile := &models.ScrapeMediaFile{
		MediaType: models.MediaTypeTvShow,
		Media: &models.Media{
			Name:          "测试剧集",
			OriginCountry: []string{"CN"},
		},
	}

	t.Run("Movie空分类列表与空PathCategory", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			sp    *models.ScrapePath
			state *CategoryState
		}{
			{name: "nil ScrapePath", sp: nil, state: &CategoryState{}},
			{name: "空 MovieCategory", sp: &models.ScrapePath{}, state: &CategoryState{}},
			{name: "仅含 nil 元素", sp: &models.ScrapePath{}, state: &CategoryState{MovieCategory: []*models.MovieCategory{nil}}},
			{name: "有分类但空 PathCategory", sp: &models.ScrapePath{}, state: &CategoryState{
				MovieCategory: []*models.MovieCategory{{BaseModel: models.BaseModel{ID: 1}, Name: "华语电影", LanguageArray: []string{"zh"}}},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cm := NewCategoryMovieImpl(tc.sp, tc.state)
				name, spc := cm.DoCategory(movieFile)
				if name != "" || spc != nil {
					t.Fatalf("期望返回空分类，实际 name=%q spc=%+v", name, spc)
				}
			})
		}
	})

	t.Run("TvShow空分类列表与空PathCategory", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			sp    *models.ScrapePath
			state *CategoryState
		}{
			{name: "nil ScrapePath", sp: nil, state: &CategoryState{}},
			{name: "空 TvShowCategory", sp: &models.ScrapePath{}, state: &CategoryState{}},
			{name: "仅含 nil 元素", sp: &models.ScrapePath{}, state: &CategoryState{TvShowCategory: []*models.TvShowCategory{nil}}},
			{name: "有分类但空 PathCategory", sp: &models.ScrapePath{}, state: &CategoryState{
				TvShowCategory: []*models.TvShowCategory{{BaseModel: models.BaseModel{ID: 1}, Name: "国产剧", CountryArray: []string{"CN"}}},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ct := NewCategoryTvShowImpl(tc.sp, tc.state)
				name, spc := ct.DoCategory(tvFile)
				if name != "" || spc != nil {
					t.Fatalf("期望返回空分类，实际 name=%q spc=%+v", name, spc)
				}
			})
		}
	})

	t.Run("GenrateCategory遇到空分类返回错误不panic", func(t *testing.T) {
		movieImpl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
			categoryImpl: stubCategoryImpl{name: "有效名称但目录缺失", category: nil},
		}}
		mf := &models.ScrapeMediaFile{Name: "测试电影", EnableCategory: true, MediaType: models.MediaTypeMovie}
		if err := movieImpl.GenrateCategory(mf); err == nil {
			t.Fatal("缺少 ScrapePathCategory 时应返回错误")
		}
		tvImpl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
			categoryImpl: stubCategoryImpl{name: "有效名称但目录缺失", category: nil},
		}}
		tf := &models.ScrapeMediaFile{Name: "测试剧集", EnableCategory: true, MediaType: models.MediaTypeTvShow}
		if err := tvImpl.GenrateCategory(tf); err == nil {
			t.Fatal("缺少 ScrapePathCategory 时应返回错误")
		}
	})
}
