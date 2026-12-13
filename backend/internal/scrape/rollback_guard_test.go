package scrape

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/scrape/rename"
)

type rollbackStubRename struct {
	renameImpl
	moveCalls            []models.MoveNewFileToSourceFile
	renameCalls          [][2]string
	existsAndRenameCalls [][2]string
	deleteDirCalls       [][2]string
	checkAndMkDirFn      func(destFullPath, rootPath, rootPathId string) (string, error)
	checkAndDeleteFn     func(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error
	existsAndRenameFn    func(fileId, newName string) (string, error)
	moveFilesFn          func(f models.MoveNewFileToSourceFile) error
	renameFn             func(fileId, newName string) error
	deleteDirFn          func(path, pathId string) error
}

func (s *rollbackStubRename) CheckAndMkDir(destFullPath, rootPath, rootPathId string) (string, error) {
	if s.checkAndMkDirFn != nil {
		return s.checkAndMkDirFn(destFullPath, rootPath, rootPathId)
	}
	return destFullPath, nil
}

func (s *rollbackStubRename) CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error {
	if s.checkAndDeleteFn != nil {
		return s.checkAndDeleteFn(mediaFile, files)
	}
	return nil
}

func (s *rollbackStubRename) ExistsAndRename(fileId, newName string) (string, error) {
	s.existsAndRenameCalls = append(s.existsAndRenameCalls, [2]string{fileId, newName})
	if s.existsAndRenameFn != nil {
		return s.existsAndRenameFn(fileId, newName)
	}
	return "", nil
}

func (s *rollbackStubRename) MoveFiles(f models.MoveNewFileToSourceFile) error {
	s.moveCalls = append(s.moveCalls, f)
	if s.moveFilesFn != nil {
		return s.moveFilesFn(f)
	}
	return nil
}

func (s *rollbackStubRename) Rename(fileId, newName string) error {
	s.renameCalls = append(s.renameCalls, [2]string{fileId, newName})
	if s.renameFn != nil {
		return s.renameFn(fileId, newName)
	}
	return nil
}

func (s *rollbackStubRename) DeleteDir(path, pathId string) error {
	s.deleteDirCalls = append(s.deleteDirCalls, [2]string{path, pathId})
	if s.deleteDirFn != nil {
		return s.deleteDirFn(path, pathId)
	}
	return nil
}

func setupRollbackTestDB(t *testing.T) {
	t.Helper()
	setupTemporarySyncRecordTestDB(t)
	if err := db.Db.AutoMigrate(
		&models.ScrapeMediaFile{},
		&models.Media{},
		&models.MediaSeason{},
		&models.MediaEpisode{},
	); err != nil {
		t.Fatal(err)
	}
}

func TestIsRollbackProtectedDir(t *testing.T) {
	root := t.TempDir()
	sourceDir := filepath.Join(root, "source")
	showDir := filepath.Join(sourceDir, "Demo Show")
	seasonDir := filepath.Join(showDir, "Season 1")
	destDir := filepath.Join(root, "dest")
	movieDestDir := filepath.Join(destDir, "Demo Movie (2024)")
	siblingDir := filepath.Join(sourceDir, "Demo Show 2")

	cases := []struct {
		name      string
		candPath  string
		candID    string
		protected []rollbackProtectedDir
		want      bool
	}{
		{
			name:      "same_non_empty_id_115",
			candPath:  "/dest/Show",
			candID:    "115-dir-99",
			protected: []rollbackProtectedDir{{path: "/src/Show", id: "115-dir-99"}},
			want:      true,
		},
		{
			name:      "same_normalized_path_with_trailing_slash",
			candPath:  showDir + string(filepath.Separator),
			candID:    "",
			protected: []rollbackProtectedDir{{path: showDir, id: ""}},
			want:      true,
		},
		{
			name:      "ancestor_dir_protects_child",
			candPath:  showDir,
			candID:    showDir,
			protected: []rollbackProtectedDir{{path: seasonDir, id: seasonDir}},
			want:      true,
		},
		{
			name:      "root_source_dir_protects_nested_target",
			candPath:  sourceDir,
			candID:    sourceDir,
			protected: []rollbackProtectedDir{{path: seasonDir, id: seasonDir}},
			want:      true,
		},
		{
			name:      "path_like_id_fallback_when_path_empty",
			candPath:  "",
			candID:    showDir,
			protected: []rollbackProtectedDir{{path: "", id: seasonDir}},
			want:      true,
		},
		{
			name:      "child_of_dest_dir_is_deletable",
			candPath:  movieDestDir,
			candID:    movieDestDir,
			protected: []rollbackProtectedDir{{path: destDir, id: destDir}},
			want:      false,
		},
		{
			name:      "similar_prefix_sibling_not_protected",
			candPath:  showDir,
			candID:    showDir,
			protected: []rollbackProtectedDir{{path: siblingDir, id: siblingDir}},
			want:      false,
		},
		{
			name:      "empty_values_not_protected",
			candPath:  "",
			candID:    "",
			protected: []rollbackProtectedDir{{path: "", id: ""}},
			want:      false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isRollbackProtectedDir(tc.candPath, tc.candID, tc.protected...)
			if got != tc.want {
				t.Fatalf("isRollbackProtectedDir(%q, %q) = %v, want %v", tc.candPath, tc.candID, got, tc.want)
			}
		})
	}
}

func TestRollbackEpisodeProtectsSameAndAncestorDirs(t *testing.T) {
	t.Run("same_dir_and_ancestor_keeps_unique_video", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		showDir := filepath.Join(root, "Demo Show")
		seasonDir := filepath.Join(showDir, "Season 1")
		if err := os.MkdirAll(seasonDir, 0755); err != nil {
			t.Fatal(err)
		}
		videoName := "Demo Show - S01E01.mkv"
		videoPath := filepath.Join(seasonDir, videoName)
		if err := os.WriteFile(videoPath, []byte("unique episode video"), 0600); err != nil {
			t.Fatal(err)
		}
		subName := "Demo Show - S01E01.srt"
		subPath := filepath.Join(seasonDir, subName)
		if err := os.WriteFile(subPath, []byte("unique subtitle"), 0600); err != nil {
			t.Fatal(err)
		}

		media := &models.Media{
			Name:      "Demo Show",
			MediaType: models.MediaTypeTvShow,
			Path:      showDir,
			PathId:    showDir,
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		season := &models.MediaSeason{
			MediaId:      media.ID,
			SeasonNumber: 1,
			Path:         seasonDir,
			PathId:       seasonDir,
		}
		if err := db.Db.Create(season).Error; err != nil {
			t.Fatal(err)
		}
		epSub := []*models.MediaMetaFiles{{FileName: subName, FileId: subPath}}
		episode := &models.MediaEpisode{
			MediaId:          media.ID,
			MediaSeasonId:    season.ID,
			SeasonNumber:     1,
			EpisodeNumber:    1,
			VideoFileName:    videoName,
			VideoFileId:      videoPath,
			SubtitleFiles:    epSub,
			SubtitleFileJson: helpers.JsonString(epSub),
		}
		if err := db.Db.Create(episode).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			SourceType:     models.SourceTypeLocal,
			MediaType:      models.MediaTypeTvShow,
			ScrapeType:     models.ScrapeTypeScrapeAndRename,
			RenameType:     models.RenameTypeMove,
			Name:           "Demo Show",
			SeasonNumber:   1,
			EpisodeNumber:  1,
			SourcePath:     root,
			SourcePathId:   root,
			DestPath:       root,
			DestPathId:     root,
			TvshowPath:     showDir,
			TvshowPathId:   showDir,
			Path:           seasonDir,
			PathId:         seasonDir,
			VideoFilename:  videoName,
			VideoExt:       ".mkv",
			MediaId:        media.ID,
			MediaSeasonId:  season.ID,
			MediaEpisodeId: episode.ID,
			Media:          media,
			MediaSeason:    season,
			MediaEpisode:   episode,
		}
		if err := db.Db.Create(mediaFile).Error; err != nil {
			t.Fatal(err)
		}

		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
			ctx:        t.Context(),
			renameImpl: rename.NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal}),
		}}
		if err := impl.RollbackEpisode(mediaFile); err != nil {
			t.Fatalf("同目录且同名本地回滚不应报错：%v", err)
		}

		assertEpisodeFileContent(t, videoPath, "unique episode video")
		assertEpisodeFileContent(t, subPath, "unique subtitle")
	})

	t.Run("distinct_dest_dir_is_deleted", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		srcRoot := filepath.Join(root, "src")
		srcShowDir := filepath.Join(srcRoot, "Demo Show")
		srcSeasonDir := filepath.Join(srcShowDir, "Season 1")
		destRoot := filepath.Join(root, "dest")
		destShowDir := filepath.Join(destRoot, "Demo Show")
		destSeasonDir := filepath.Join(destShowDir, "Season 1")
		for _, dir := range []string{srcSeasonDir, destSeasonDir} {
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
		}
		destVideoPath := filepath.Join(destSeasonDir, "S01E01.mkv")
		if err := os.WriteFile(destVideoPath, []byte("episode video"), 0600); err != nil {
			t.Fatal(err)
		}

		media := &models.Media{
			Name:      "Demo Show",
			MediaType: models.MediaTypeTvShow,
			Path:      destShowDir,
			PathId:    destShowDir,
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		season := &models.MediaSeason{
			MediaId:      media.ID,
			SeasonNumber: 1,
			Path:         destSeasonDir,
			PathId:       destSeasonDir,
		}
		if err := db.Db.Create(season).Error; err != nil {
			t.Fatal(err)
		}
		episode := &models.MediaEpisode{
			MediaId:       media.ID,
			MediaSeasonId: season.ID,
			SeasonNumber:  1,
			EpisodeNumber: 1,
			VideoFileName: "S01E01.mkv",
			VideoFileId:   destVideoPath,
		}
		if err := db.Db.Create(episode).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			SourceType:     models.SourceTypeLocal,
			MediaType:      models.MediaTypeTvShow,
			ScrapeType:     models.ScrapeTypeScrapeAndRename,
			RenameType:     models.RenameTypeMove,
			Name:           "Demo Show",
			SeasonNumber:   1,
			EpisodeNumber:  1,
			SourcePath:     srcRoot,
			SourcePathId:   srcRoot,
			DestPath:       destRoot,
			DestPathId:     destRoot,
			TvshowPath:     srcShowDir,
			TvshowPathId:   srcShowDir,
			Path:           srcSeasonDir,
			PathId:         srcSeasonDir,
			VideoFilename:  "S01E01.mkv",
			VideoExt:       ".mkv",
			MediaId:        media.ID,
			MediaSeasonId:  season.ID,
			MediaEpisodeId: episode.ID,
			Media:          media,
			MediaSeason:    season,
			MediaEpisode:   episode,
		}
		if err := db.Db.Create(mediaFile).Error; err != nil {
			t.Fatal(err)
		}

		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
			ctx:        t.Context(),
			renameImpl: rename.NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal}),
		}}
		if err := impl.RollbackEpisode(mediaFile); err != nil {
			t.Fatalf("正常异目录回滚不应报错：%v", err)
		}
		assertEpisodeFileContent(t, filepath.Join(srcSeasonDir, "Demo Show - S01E01.mkv"), "episode video")
		if _, err := os.Stat(destShowDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("非受保护的目标剧集目录应被删除：err=%v", err)
		}
	})
}

func TestRollbackEpisodeAbortsOnSubtitleOrVideoErrors(t *testing.T) {
	cases := []struct {
		name       string
		renameType models.RenameType
		setupStub  func(stub *rollbackStubRename, errBoom error)
	}{
		{
			name:       "subtitle_move_error",
			renameType: models.RenameTypeMove,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.moveFilesFn = func(f models.MoveNewFileToSourceFile) error {
					return errBoom
				}
			},
		},
		{
			name:       "subtitle_rename_error",
			renameType: models.RenameTypeMove,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.renameFn = func(fileId, newName string) error {
					return errBoom
				}
			},
		},
		{
			name:       "subtitle_exists_and_rename_error",
			renameType: models.RenameTypeCopy,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.existsAndRenameFn = func(fileId, newName string) (string, error) {
					return "", errBoom
				}
			},
		},
		{
			name:       "video_exists_and_rename_error",
			renameType: models.RenameTypeCopy,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.existsAndRenameFn = func(fileId, newName string) (string, error) {
					if filepath.Ext(newName) == ".mkv" {
						return "", errBoom
					}
					return fileId, nil
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupRollbackTestDB(t)
			errBoom := errors.New("boom")

			media := &models.Media{
				Name:      "Demo Show",
				MediaType: models.MediaTypeTvShow,
				Path:      "/dest/Demo Show",
				PathId:    "/dest/Demo Show",
			}
			if err := db.Db.Create(media).Error; err != nil {
				t.Fatal(err)
			}
			season := &models.MediaSeason{
				MediaId:      media.ID,
				SeasonNumber: 1,
				Path:         "/dest/Demo Show/Season 1",
				PathId:       "/dest/Demo Show/Season 1",
			}
			if err := db.Db.Create(season).Error; err != nil {
				t.Fatal(err)
			}
			epSub := []*models.MediaMetaFiles{{FileName: "old.srt", FileId: "/dest/Demo Show/Season 1/old.srt"}}
			episode := &models.MediaEpisode{
				MediaId:          media.ID,
				MediaSeasonId:    season.ID,
				SeasonNumber:     1,
				EpisodeNumber:    1,
				VideoFileName:    "old.mkv",
				VideoFileId:      "/dest/Demo Show/Season 1/old.mkv",
				SubtitleFiles:    epSub,
				SubtitleFileJson: helpers.JsonString(epSub),
			}
			if err := db.Db.Create(episode).Error; err != nil {
				t.Fatal(err)
			}
			mediaFile := &models.ScrapeMediaFile{
				SourceType:     models.SourceTypeOpenList,
				MediaType:      models.MediaTypeTvShow,
				ScrapeType:     models.ScrapeTypeScrapeAndRename,
				RenameType:     tc.renameType,
				Name:           "Demo Show",
				SeasonNumber:   1,
				EpisodeNumber:  1,
				SourcePath:     "/src",
				SourcePathId:   "/src",
				DestPath:       "/dest",
				DestPathId:     "/dest",
				TvshowPath:     "/src/Demo Show",
				TvshowPathId:   "/src/Demo Show",
				Path:           "/src/Demo Show/Season 1",
				PathId:         "/src/Demo Show/Season 1",
				VideoFilename:  "old.mkv",
				VideoExt:       ".mkv",
				MediaId:        media.ID,
				MediaSeasonId:  season.ID,
				MediaEpisodeId: episode.ID,
				Media:          media,
				MediaSeason:    season,
				MediaEpisode:   episode,
			}
			if err := db.Db.Create(mediaFile).Error; err != nil {
				t.Fatal(err)
			}

			stub := &rollbackStubRename{}
			tc.setupStub(stub, errBoom)
			impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
				ctx:        t.Context(),
				renameImpl: stub,
			}}

			err := impl.RollbackEpisode(mediaFile)
			if !errors.Is(err, errBoom) {
				t.Fatalf("期望返回 %v，实际 %v", errBoom, err)
			}
			if len(stub.deleteDirCalls) != 0 {
				t.Fatalf("失败时禁止删除目录：%+v", stub.deleteDirCalls)
			}
			var count int64
			if err := db.Db.Model(&models.ScrapeMediaFile{}).Where("id = ?", mediaFile.ID).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("失败时禁止删除数据库记录：count=%d, err=%v", count, err)
			}
		})
	}
}

func TestRollbackMovieProtectsSameAndAncestorDirs(t *testing.T) {
	cases := []struct {
		name              string
		setup             func(t *testing.T, root string) (sourceRoot, destRoot, fileDir, mediaDir, videoDir string, expectMediaDirDeleted bool)
		expectedVideoName string
	}{
		{
			name:              "same_nested_dir_as_new_path",
			expectedVideoName: "Demo Movie (2024) {tmdbid-42}.mkv",
			setup: func(t *testing.T, root string) (string, string, string, string, string, bool) {
				srcRoot := filepath.Join(root, "src")
				movieDir := filepath.Join(srcRoot, "group", "Demo Movie (2024) {tmdbid-42}")
				if err := os.MkdirAll(movieDir, 0755); err != nil {
					t.Fatal(err)
				}
				return srcRoot, srcRoot, movieDir, movieDir, movieDir, false
			},
		},
		{
			name:              "same_source_root_dir",
			expectedVideoName: "Demo Movie (2024) {tmdbid-42}.mkv",
			setup: func(t *testing.T, root string) (string, string, string, string, string, bool) {
				srcRoot := filepath.Join(root, "src")
				if err := os.MkdirAll(srcRoot, 0755); err != nil {
					t.Fatal(err)
				}
				return srcRoot, srcRoot, srcRoot, srcRoot, srcRoot, false
			},
		},
		{
			name:              "media_dir_is_ancestor_of_new_path",
			expectedVideoName: "Demo Movie (2024) {tmdbid-42}.mkv",
			setup: func(t *testing.T, root string) (string, string, string, string, string, bool) {
				srcRoot := filepath.Join(root, "src")
				groupDir := filepath.Join(srcRoot, "group")
				movieDir := filepath.Join(groupDir, "Demo Movie (2024) {tmdbid-42}")
				if err := os.MkdirAll(movieDir, 0755); err != nil {
					t.Fatal(err)
				}
				return srcRoot, srcRoot, movieDir, groupDir, movieDir, false
			},
		},
		{
			name:              "distinct_dest_dir_is_deleted",
			expectedVideoName: "Demo Movie (2024) {tmdbid-42}.mkv",
			setup: func(t *testing.T, root string) (string, string, string, string, string, bool) {
				srcRoot := filepath.Join(root, "src")
				srcMovieDir := filepath.Join(srcRoot, "group", "Old Name")
				destRoot := filepath.Join(root, "dest")
				destMovieDir := filepath.Join(destRoot, "Demo Movie (2024)")
				for _, dir := range []string{srcMovieDir, destMovieDir} {
					if err := os.MkdirAll(dir, 0755); err != nil {
						t.Fatal(err)
					}
				}
				newDir := filepath.Join(srcRoot, "group", "Demo Movie (2024) {tmdbid-42}")
				return srcRoot, destRoot, srcMovieDir, destMovieDir, newDir, true
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupRollbackTestDB(t)

			root := t.TempDir()
			srcRoot, destRoot, fileDir, mediaDir, expectedDir, expectMediaDirDeleted := tc.setup(t, root)
			videoName := tc.expectedVideoName
			subName := "Demo Movie (2024) {tmdbid-42}.srt"
			if expectMediaDirDeleted {
				videoName = "origin.mkv"
				subName = "origin.srt"
			}
			videoPath := filepath.Join(mediaDir, videoName)
			subPath := filepath.Join(mediaDir, subName)
			if err := os.WriteFile(videoPath, []byte("unique movie video"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(subPath, []byte("unique movie subtitle"), 0600); err != nil {
				t.Fatal(err)
			}

			subs := []*models.MediaMetaFiles{{FileName: subName, FileId: subPath}}
			media := &models.Media{
				Name:             "Demo Movie",
				Year:             2024,
				TmdbId:           42,
				MediaType:        models.MediaTypeMovie,
				Path:             mediaDir,
				PathId:           mediaDir,
				VideoFileName:    videoName,
				VideoFileId:      videoPath,
				SubtitleFiles:    subs,
				SubtitleFileJson: helpers.JsonString(subs),
			}
			if err := db.Db.Create(media).Error; err != nil {
				t.Fatal(err)
			}
			mediaFile := &models.ScrapeMediaFile{
				SourceType:    models.SourceTypeLocal,
				MediaType:     models.MediaTypeMovie,
				ScrapeType:    models.ScrapeTypeScrapeAndRename,
				RenameType:    models.RenameTypeMove,
				Name:          "Demo Movie",
				Year:          2024,
				TmdbId:        42,
				SourcePath:    srcRoot,
				SourcePathId:  srcRoot,
				DestPath:      destRoot,
				DestPathId:    destRoot,
				Path:          fileDir,
				PathId:        fileDir,
				VideoFilename: videoName,
				VideoExt:      ".mkv",
				MediaId:       media.ID,
				Media:         media,
			}
			if err := db.Db.Create(mediaFile).Error; err != nil {
				t.Fatal(err)
			}

			impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
				ctx:        t.Context(),
				renameImpl: rename.NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal}),
			}}
			if err := impl.Rollback(mediaFile); err != nil {
				t.Fatalf("电影回滚不应报错：%v", err)
			}

			assertEpisodeFileContent(t, filepath.Join(expectedDir, tc.expectedVideoName), "unique movie video")
			assertEpisodeFileContent(t, filepath.Join(expectedDir, "Demo Movie (2024) {tmdbid-42}.srt"), "unique movie subtitle")
			if expectMediaDirDeleted {
				if _, err := os.Stat(mediaDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("非受保护的目标电影目录应被删除：err=%v", err)
				}
			}
		})
	}
}

func TestRollbackMovieAbortsOnErrorsAndFixesSubtitlePaths(t *testing.T) {
	cases := []struct {
		name       string
		scrapeType models.ScrapeType
		renameType models.RenameType
		setupStub  func(stub *rollbackStubRename, errBoom error)
		verifyMove bool
	}{
		{
			name:       "subtitle_move_error_preserves_file_id_and_full_path",
			scrapeType: models.ScrapeTypeScrapeAndRename,
			renameType: models.RenameTypeCopy,
			verifyMove: true,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.moveFilesFn = func(f models.MoveNewFileToSourceFile) error {
					return errBoom
				}
			},
		},
		{
			name:       "subtitle_rename_error",
			scrapeType: models.ScrapeTypeScrapeAndRename,
			renameType: models.RenameTypeMove,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.renameFn = func(fileId, newName string) error {
					return errBoom
				}
			},
		},
		{
			name:       "subtitle_exists_and_rename_error",
			scrapeType: models.ScrapeTypeScrapeAndRename,
			renameType: models.RenameTypeCopy,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.existsAndRenameFn = func(fileId, newName string) (string, error) {
					if filepath.Ext(newName) == ".srt" {
						return "", errBoom
					}
					return "", nil
				}
			},
		},
		{
			name:       "video_rename_error",
			scrapeType: models.ScrapeTypeScrapeAndRename,
			renameType: models.RenameTypeMove,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.renameFn = func(fileId, newName string) error {
					if filepath.Ext(newName) == ".mkv" {
						return errBoom
					}
					return nil
				}
			},
		},
		{
			name:       "scrape_only_rename_error",
			scrapeType: models.ScrapeTypeOnly,
			renameType: models.RenameTypeMove,
			setupStub: func(stub *rollbackStubRename, errBoom error) {
				stub.renameFn = func(fileId, newName string) error {
					return errBoom
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupRollbackTestDB(t)
			errBoom := errors.New("movie-boom")

			origSubID := "/dest/Demo Movie/old.zh.srt"
			subs := []*models.MediaMetaFiles{{FileName: "old.zh.srt", FileId: origSubID}}
			media := &models.Media{
				Name:             "Demo Movie",
				Year:             2024,
				TmdbId:           42,
				MediaType:        models.MediaTypeMovie,
				Path:             "/dest/Demo Movie",
				PathId:           "/dest/Demo Movie",
				VideoFileName:    "old.mkv",
				VideoFileId:      "/dest/Demo Movie/old.mkv",
				SubtitleFiles:    subs,
				SubtitleFileJson: helpers.JsonString(subs),
			}
			if err := db.Db.Create(media).Error; err != nil {
				t.Fatal(err)
			}
			mediaFile := &models.ScrapeMediaFile{
				SourceType:    models.SourceTypeOpenList,
				MediaType:     models.MediaTypeMovie,
				ScrapeType:    tc.scrapeType,
				RenameType:    tc.renameType,
				Name:          "Demo Movie",
				Year:          2024,
				TmdbId:        42,
				SourcePath:    "/src",
				SourcePathId:  "/src",
				DestPath:      "/dest",
				DestPathId:    "/dest",
				Path:          "/src",
				PathId:        "/src",
				VideoFilename: "old.mkv",
				VideoFileId:   "/src/old.mkv",
				VideoExt:      ".mkv",
				MediaId:       media.ID,
				Media:         media,
			}
			if err := db.Db.Create(mediaFile).Error; err != nil {
				t.Fatal(err)
			}

			stub := &rollbackStubRename{}
			tc.setupStub(stub, errBoom)
			impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
				ctx:        t.Context(),
				renameImpl: stub,
			}}

			err := impl.Rollback(mediaFile)
			if !errors.Is(err, errBoom) {
				t.Fatalf("期望返回 %v，实际 %v", errBoom, err)
			}
			if len(stub.deleteDirCalls) != 0 {
				t.Fatalf("失败时禁止删除目标目录：%+v", stub.deleteDirCalls)
			}
			var count int64
			if err := db.Db.Model(&models.ScrapeMediaFile{}).Where("id = ?", mediaFile.ID).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("失败时禁止删除数据库记录：count=%d, err=%v", count, err)
			}
			if tc.verifyMove {
				if len(stub.moveCalls) != 1 {
					t.Fatalf("期望调用 1 次 MoveFiles，实际 %d", len(stub.moveCalls))
				}
				got := stub.moveCalls[0]
				if got.FileId != origSubID {
					t.Fatalf("sub.FileId 不应被原地覆写：got=%q, want=%q", got.FileId, origSubID)
				}
				wantFullPath := filepath.Join("/src", "old.zh.srt")
				if got.FileFullPath != wantFullPath {
					t.Fatalf("MoveFiles.FileFullPath = %q, want %q", got.FileFullPath, wantFullPath)
				}
				if mediaFile.Media.SubtitleFiles[0].FileId != origSubID {
					t.Fatalf("内存中的 sub.FileId 被覆写：got=%q, want=%q", mediaFile.Media.SubtitleFiles[0].FileId, origSubID)
				}
			}
		})
	}
}

func TestRollbackMovieProtectsSharedSourceSubdirAndOtherMovie(t *testing.T) {
	setupRollbackTestDB(t)

	root := t.TempDir()
	mediaRoot := filepath.Join(root, "media")
	incomingDir := filepath.Join(mediaRoot, "Incoming")
	if err := os.MkdirAll(incomingDir, 0755); err != nil {
		t.Fatal(err)
	}

	movieVideo := filepath.Join(incomingDir, "Demo Movie (2024).mkv")
	movieSub := filepath.Join(incomingDir, "Demo Movie (2024).srt")
	otherMovie := filepath.Join(incomingDir, "Other Movie (2023).mkv")
	if err := os.WriteFile(movieVideo, []byte("target movie video"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(movieSub, []byte("target movie subtitle"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherMovie, []byte("other movie must survive"), 0600); err != nil {
		t.Fatal(err)
	}

	subs := []*models.MediaMetaFiles{{FileName: "Demo Movie (2024).srt", FileId: movieSub}}
	media := &models.Media{
		Name:             "Demo Movie",
		Year:             2024,
		TmdbId:           42,
		MediaType:        models.MediaTypeMovie,
		Path:             incomingDir,
		PathId:           incomingDir,
		VideoFileName:    "Demo Movie (2024).mkv",
		VideoFileId:      movieVideo,
		SubtitleFiles:    subs,
		SubtitleFileJson: helpers.JsonString(subs),
	}
	if err := db.Db.Create(media).Error; err != nil {
		t.Fatal(err)
	}
	mediaFile := &models.ScrapeMediaFile{
		SourceType:    models.SourceTypeLocal,
		MediaType:     models.MediaTypeMovie,
		ScrapeType:    models.ScrapeTypeScrapeAndRename,
		RenameType:    models.RenameTypeMove,
		Name:          "Demo Movie",
		Year:          2024,
		TmdbId:        42,
		SourcePath:    mediaRoot,
		SourcePathId:  mediaRoot,
		DestPath:      mediaRoot,
		DestPathId:    mediaRoot,
		Path:          incomingDir,
		PathId:        incomingDir,
		VideoFilename: "Demo Movie (2024).mkv",
		VideoExt:      ".mkv",
		MediaId:       media.ID,
		Media:         media,
	}
	if err := db.Db.Create(mediaFile).Error; err != nil {
		t.Fatal(err)
	}

	impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
		ctx:        t.Context(),
		renameImpl: rename.NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal}),
	}}
	if err := impl.Rollback(mediaFile); err != nil {
		t.Fatalf("共享直接子目录回滚不应报错：%v", err)
	}

	assertEpisodeFileContent(t, filepath.Join(mediaRoot, "Demo Movie (2024) {tmdbid-42}.mkv"), "target movie video")
	assertEpisodeFileContent(t, filepath.Join(mediaRoot, "Demo Movie (2024) {tmdbid-42}.srt"), "target movie subtitle")
	if info, err := os.Stat(incomingDir); err != nil || !info.IsDir() {
		t.Fatalf("受保护的共享子目录 %s 被误删：err=%v", incomingDir, err)
	}
	assertEpisodeFileContent(t, otherMovie, "other movie must survive")
}

func TestRollbackMovieGuardsEmptyMediaPathIDAndChecksDBDeleteErrors(t *testing.T) {
	t.Run("empty_media_path_id_does_not_prepend_path_id_to_subtitle", func(t *testing.T) {
		setupRollbackTestDB(t)
		origSubID := "/dest/Demo Movie/old.srt"
		subs := []*models.MediaMetaFiles{{FileName: "old.srt", FileId: origSubID}}
		media := &models.Media{
			Name:             "Demo Movie",
			Year:             2024,
			TmdbId:           42,
			MediaType:        models.MediaTypeMovie,
			Path:             "/dest/Demo Movie",
			PathId:           "",
			VideoFileName:    "old.mkv",
			VideoFileId:      "/dest/Demo Movie/old.mkv",
			SubtitleFiles:    subs,
			SubtitleFileJson: helpers.JsonString(subs),
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			SourceType:    models.SourceTypeOpenList,
			MediaType:     models.MediaTypeMovie,
			ScrapeType:    models.ScrapeTypeScrapeAndRename,
			RenameType:    models.RenameTypeCopy,
			Name:          "Demo Movie",
			Year:          2024,
			TmdbId:        42,
			SourcePath:    "/src",
			SourcePathId:  "/src",
			DestPath:      "/dest",
			DestPathId:    "/dest",
			Path:          "/src",
			PathId:        "/src",
			VideoFilename: "old.mkv",
			VideoFileId:   "/src/old.mkv",
			VideoExt:      ".mkv",
			MediaId:       media.ID,
			Media:         media,
		}
		if err := db.Db.Create(mediaFile).Error; err != nil {
			t.Fatal(err)
		}

		stub := &rollbackStubRename{
			existsAndRenameFn: func(fileId, newName string) (string, error) {
				return fileId, nil
			},
		}
		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
			ctx:        t.Context(),
			renameImpl: stub,
		}}
		if err := impl.Rollback(mediaFile); err != nil {
			t.Fatalf("空 Media.PathId 回滚不应报错：%v", err)
		}
		if len(stub.existsAndRenameCalls) < 1 || stub.existsAndRenameCalls[0][0] != origSubID {
			t.Fatalf("空 Media.PathId 时字幕检查 ID 被污染：calls=%+v want=%q", stub.existsAndRenameCalls, origSubID)
		}
	})

	t.Run("db_delete_error_is_returned", func(t *testing.T) {
		for _, failTable := range []string{"media", "scrape_media_files"} {
			t.Run(failTable, func(t *testing.T) {
				setupRollbackTestDB(t)
				media := &models.Media{
					Name:          "Demo Movie",
					Year:          2024,
					TmdbId:        42,
					MediaType:     models.MediaTypeMovie,
					Path:          "/dest/Demo Movie",
					PathId:        "/dest/Demo Movie",
					VideoFileName: "old.mkv",
					VideoFileId:   "/dest/Demo Movie/old.mkv",
				}
				if err := db.Db.Create(media).Error; err != nil {
					t.Fatal(err)
				}
				mediaFile := &models.ScrapeMediaFile{
					SourceType:    models.SourceTypeOpenList,
					MediaType:     models.MediaTypeMovie,
					ScrapeType:    models.ScrapeTypeScrapeAndRename,
					RenameType:    models.RenameTypeMove,
					Name:          "Demo Movie",
					Year:          2024,
					TmdbId:        42,
					SourcePath:    "/src",
					SourcePathId:  "/src",
					DestPath:      "/dest",
					DestPathId:    "/dest",
					Path:          "/src",
					PathId:        "/src",
					VideoFilename: "old.mkv",
					VideoExt:      ".mkv",
					MediaId:       media.ID,
					Media:         media,
				}
				if err := db.Db.Create(mediaFile).Error; err != nil {
					t.Fatal(err)
				}

				errDeleteBoom := errors.New("delete-" + failTable + "-failed")
				cbName := "test:fail_delete_" + failTable
				if err := db.Db.Callback().Delete().Before("gorm:delete").Register(cbName, func(tx *gorm.DB) {
					if tx.Statement != nil && tx.Statement.Table == failTable {
						_ = tx.AddError(errDeleteBoom)
					}
				}); err != nil {
					t.Fatal(err)
				}
				defer func() {
					_ = db.Db.Callback().Delete().Remove(cbName)
				}()

				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
					ctx:        t.Context(),
					renameImpl: &rollbackStubRename{},
				}}
				err := impl.Rollback(mediaFile)
				if !errors.Is(err, errDeleteBoom) {
					t.Fatalf("删除 %s 失败时应返回错误 %v，实际 %v", failTable, errDeleteBoom, err)
				}
			})
		}
	})
}

func TestRollbackMovieSanitizesPathSegments(t *testing.T) {
	setupRollbackTestDB(t)

	root := t.TempDir()
	srcRoot := filepath.Join(root, "src")
	groupDir := filepath.Join(srcRoot, "group")
	oldDir := filepath.Join(groupDir, "Old Name")
	destRoot := filepath.Join(root, "dest")
	destMovieDir := filepath.Join(destRoot, "Movie")
	for _, dir := range []string{oldDir, destMovieDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	videoPath := filepath.Join(destMovieDir, "movie.mkv")
	if err := os.WriteFile(videoPath, []byte("movie-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	media := &models.Media{
		Name:          "../../Evil/Demo Movie",
		Year:          2024,
		TmdbId:        99,
		MediaType:     models.MediaTypeMovie,
		Path:          destMovieDir,
		PathId:        destMovieDir,
		VideoFileName: "movie.mkv",
		VideoFileId:   videoPath,
	}
	if err := db.Db.Create(media).Error; err != nil {
		t.Fatal(err)
	}
	mediaFile := &models.ScrapeMediaFile{
		SourceType:    models.SourceTypeLocal,
		MediaType:     models.MediaTypeMovie,
		ScrapeType:    models.ScrapeTypeScrapeAndRename,
		RenameType:    models.RenameTypeMove,
		Name:          "../../Evil/Demo Movie",
		Year:          2024,
		TmdbId:        99,
		SourcePath:    srcRoot,
		SourcePathId:  srcRoot,
		DestPath:      destRoot,
		DestPathId:    destRoot,
		Path:          oldDir,
		PathId:        oldDir,
		VideoFilename: "movie.mkv",
		VideoExt:      ".mkv",
		MediaId:       media.ID,
		Media:         media,
	}
	if err := db.Db.Create(mediaFile).Error; err != nil {
		t.Fatal(err)
	}

	var createdDirs []string
	var renamedTo []string
	stub := &rollbackStubRename{
		checkAndMkDirFn: func(destFullPath, _, _ string) (string, error) {
			createdDirs = append(createdDirs, destFullPath)
			return destFullPath, nil
		},
		renameFn: func(_, newName string) error {
			renamedTo = append(renamedTo, newName)
			return nil
		},
	}

	impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
		ctx:        t.Context(),
		renameImpl: stub,
	}}
	if err := impl.Rollback(mediaFile); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}

	if len(createdDirs) != 1 {
		t.Fatalf("应调用 CheckAndMkDir 1 次，实际 %v", createdDirs)
	}
	if err := helpers.EnsureWithinDir(groupDir, createdDirs[0]); err != nil {
		t.Fatalf("电影回滚目录路径发生穿越：dir=%q，err=%v", createdDirs[0], err)
	}
	wantSanitizedBase := "Evil/Demo Movie (2024) {tmdbid-99}"
	wantDir := filepath.Join(groupDir, filepath.FromSlash(wantSanitizedBase))
	if filepath.Clean(createdDirs[0]) != filepath.Clean(wantDir) {
		t.Fatalf("createdDir = %q, want %q", createdDirs[0], wantDir)
	}
	if len(renamedTo) != 1 || renamedTo[0] != wantSanitizedBase+".mkv" {
		t.Fatalf("renamedTo = %v, want [%q]", renamedTo, wantSanitizedBase+".mkv")
	}
}
