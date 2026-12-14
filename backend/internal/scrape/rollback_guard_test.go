package scrape

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	v115open "qmediasync/internal/cloud/v115/openapi"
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
	inspectDirCalls      [][2]string
	deleteDirCalls       [][2]string
	checkAndDeleteCalls  [][]models.WillDeleteFile
	checkAndMkDirFn      func(destFullPath, rootPath, rootPathId string) (string, error)
	checkAndDeleteFn     func(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error
	existsAndRenameFn    func(fileId, newName string) (string, error)
	moveFilesFn          func(f models.MoveNewFileToSourceFile) error
	renameFn             func(fileId, newName string) error
	inspectDirFn         func(dirPath, dirID string) (bool, bool, error)
	deleteDirFn          func(path, pathId string) error
}

func (s *rollbackStubRename) CheckAndMkDir(destFullPath, rootPath, rootPathId string) (string, error) {
	if s.checkAndMkDirFn != nil {
		return s.checkAndMkDirFn(destFullPath, rootPath, rootPathId)
	}
	return destFullPath, nil
}

func (s *rollbackStubRename) CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error {
	s.checkAndDeleteCalls = append(s.checkAndDeleteCalls, append([]models.WillDeleteFile(nil), files...))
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

func (s *rollbackStubRename) InspectDir(dirPath, dirID string) (bool, bool, error) {
	s.inspectDirCalls = append(s.inspectDirCalls, [2]string{dirPath, dirID})
	if s.inspectDirFn != nil {
		return s.inspectDirFn(dirPath, dirID)
	}
	return false, false, nil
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
				wantFullPath := "/src/old.zh.srt"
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
	t.Run("empty_media_path_id_probes_source_subtitle_not_destination", func(t *testing.T) {
		setupRollbackTestDB(t)
		destSubID := "/dest/Demo Movie/old.srt"
		subs := []*models.MediaMetaFiles{{FileName: "old.srt", FileId: destSubID}}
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
		wantSrcSubID := "/src/old.srt"
		if len(stub.existsAndRenameCalls) < 1 || stub.existsAndRenameCalls[0][0] != wantSrcSubID {
			t.Fatalf("空 Media.PathId 时字幕检查应指向源目录而非目标路径：calls=%+v want=%q", stub.existsAndRenameCalls, wantSrcSubID)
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

func TestRollbackMovieScrapeTypeOnlyProtectsSourceRoot(t *testing.T) {
	t.Run("movie_directly_under_source_path_does_not_rename_source_root", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		sourceDir := filepath.Join(root, "Movies")
		if err := os.MkdirAll(sourceDir, 0o755); err != nil {
			t.Fatal(err)
		}
		videoPath := filepath.Join(sourceDir, "Inception.mkv")
		subPath := filepath.Join(sourceDir, "Inception.srt")
		siblingPath := filepath.Join(sourceDir, "Interstellar.mkv")
		if err := os.WriteFile(videoPath, []byte("movie-video"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(subPath, []byte("movie-sub"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(siblingPath, []byte("sibling-movie"), 0o600); err != nil {
			t.Fatal(err)
		}

		subs := []*models.MediaMetaFiles{{FileName: "Inception.srt", FileId: subPath}}
		media := &models.Media{
			Name:             "Inception",
			Year:             2010,
			TmdbId:           27205,
			MediaType:        models.MediaTypeMovie,
			Path:             sourceDir,
			PathId:           sourceDir,
			VideoFileName:    "Inception.mkv",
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
			ScrapeType:    models.ScrapeTypeOnly,
			RenameType:    models.RenameTypeMove,
			Name:          "Inception",
			Year:          2010,
			TmdbId:        27205,
			SourcePath:    sourceDir,
			SourcePathId:  sourceDir,
			Path:          sourceDir,
			PathId:        sourceDir,
			VideoFilename: "Inception.mkv",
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
			t.Fatalf("Rollback failed: %v", err)
		}

		if info, err := os.Stat(sourceDir); err != nil || !info.IsDir() {
			t.Fatalf("SourcePath 根目录不应被重命名：%s, err=%v", sourceDir, err)
		}
		wantBase := "Inception (2010) {tmdbid-27205}"
		assertEpisodeFileContent(t, filepath.Join(sourceDir, wantBase+".mkv"), "movie-video")
		assertEpisodeFileContent(t, filepath.Join(sourceDir, wantBase+".srt"), "movie-sub")
		assertEpisodeFileContent(t, siblingPath, "sibling-movie")
	})

	t.Run("movie_directly_under_115_source_path_skips_folder_rename", func(t *testing.T) {
		setupRollbackTestDB(t)

		subs := []*models.MediaMetaFiles{{FileName: "Inception.srt", FileId: "2002"}}
		media := &models.Media{
			Name:             "Inception",
			Year:             2010,
			TmdbId:           27205,
			MediaType:        models.MediaTypeMovie,
			Path:             "/Movies",
			PathId:           "1001",
			VideoFileName:    "Inception.mkv",
			VideoFileId:      "2001",
			SubtitleFiles:    subs,
			SubtitleFileJson: helpers.JsonString(subs),
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			SourceType:    models.SourceType115,
			MediaType:     models.MediaTypeMovie,
			ScrapeType:    models.ScrapeTypeOnly,
			RenameType:    models.RenameTypeMove,
			Name:          "Inception",
			Year:          2010,
			TmdbId:        27205,
			SourcePath:    "/Movies",
			SourcePathId:  "1001",
			Path:          "/Movies",
			PathId:        "1001",
			VideoFilename: "Inception.mkv",
			VideoExt:      ".mkv",
			MediaId:       media.ID,
			Media:         media,
		}
		if err := db.Db.Create(mediaFile).Error; err != nil {
			t.Fatal(err)
		}

		stub := &rollbackStubRename{}
		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
			ctx:        t.Context(),
			renameImpl: stub,
		}}
		if err := impl.Rollback(mediaFile); err != nil {
			t.Fatalf("Rollback failed: %v", err)
		}

		for _, call := range stub.renameCalls {
			if call[0] == "1001" {
				t.Fatalf("不应重命名受保护的 115 SourcePath 目录：calls=%+v", stub.renameCalls)
			}
		}
		if len(stub.renameCalls) != 2 {
			t.Fatalf("期望仅重命名字幕与视频共 2 次，实际 %+v", stub.renameCalls)
		}
	})

	t.Run("movie_inside_dedicated_subfolder_still_renames_folder", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		sourceDir := filepath.Join(root, "Movies")
		movieDir := filepath.Join(sourceDir, "Inception.2010.1080p")
		if err := os.MkdirAll(movieDir, 0o755); err != nil {
			t.Fatal(err)
		}
		videoPath := filepath.Join(movieDir, "Inception.mkv")
		subPath := filepath.Join(movieDir, "Inception.srt")
		if err := os.WriteFile(videoPath, []byte("movie-video"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(subPath, []byte("movie-sub"), 0o600); err != nil {
			t.Fatal(err)
		}

		subs := []*models.MediaMetaFiles{{FileName: "Inception.srt", FileId: subPath}}
		media := &models.Media{
			Name:             "Inception",
			Year:             2010,
			TmdbId:           27205,
			MediaType:        models.MediaTypeMovie,
			Path:             movieDir,
			PathId:           movieDir,
			VideoFileName:    "Inception.mkv",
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
			ScrapeType:    models.ScrapeTypeOnly,
			RenameType:    models.RenameTypeMove,
			Name:          "Inception",
			Year:          2010,
			TmdbId:        27205,
			SourcePath:    sourceDir,
			SourcePathId:  sourceDir,
			Path:          movieDir,
			PathId:        movieDir,
			VideoFilename: "Inception.mkv",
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
			t.Fatalf("Rollback failed: %v", err)
		}

		wantBase := "Inception (2010) {tmdbid-27205}"
		renamedDir := filepath.Join(sourceDir, wantBase)
		assertEpisodeFileContent(t, filepath.Join(renamedDir, wantBase+".mkv"), "movie-video")
		assertEpisodeFileContent(t, filepath.Join(renamedDir, wantBase+".srt"), "movie-sub")
		if _, err := os.Stat(movieDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("独立电影子目录应已重命名为 %s，原目录状态 err=%v", renamedDir, err)
		}
	})
}

type rollback115RoundTripFunc func(req *http.Request) (*http.Response, error)

func (f rollback115RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRollbackMoviePopulatesFileFullPathFor115IdempotentRetry(t *testing.T) {
	t.Run("populates_file_full_path_for_115_movie_video", func(t *testing.T) {
		cases := []struct {
			name             string
			mediaVideoName   string
			newVideoBaseName string
			wantVideoFull    string
		}{
			{
				name:             "prefers_media_video_file_name",
				mediaVideoName:   "Demo Movie (2024).mkv",
				newVideoBaseName: "Fallback Movie",
				wantVideoFull:    "/src/Demo Movie (2024).mkv",
			},
			{
				name:             "falls_back_to_new_video_base_name",
				mediaVideoName:   "",
				newVideoBaseName: "Fallback Movie",
				wantVideoFull:    "/src/Fallback Movie.mkv",
			},
			{
				name:             "falls_back_to_video_file_id",
				mediaVideoName:   "",
				newVideoBaseName: "",
				wantVideoFull:    "/src/115999001",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setupRollbackTestDB(t)

				media := &models.Media{
					Name:          "Demo Movie",
					Year:          2024,
					TmdbId:        42,
					MediaType:     models.MediaTypeMovie,
					Path:          "/dest/Demo Movie (2024)",
					PathId:        "9001",
					VideoFileName: tc.mediaVideoName,
					VideoFileId:   "115999001",
				}
				if err := db.Db.Create(media).Error; err != nil {
					t.Fatal(err)
				}
				mediaFile := &models.ScrapeMediaFile{
					SourceType:       models.SourceType115,
					MediaType:        models.MediaTypeMovie,
					ScrapeType:       models.ScrapeTypeScrapeAndRename,
					RenameType:       models.RenameTypeMove,
					Name:             "Demo Movie",
					Year:             2024,
					TmdbId:           42,
					SourcePath:       "/src",
					SourcePathId:     "1001",
					DestPath:         "/dest",
					DestPathId:       "2001",
					Path:             "/src",
					PathId:           "1001",
					VideoFilename:    "origin.mkv",
					VideoExt:         ".mkv",
					NewVideoBaseName: tc.newVideoBaseName,
					MediaId:          media.ID,
					Media:            media,
				}
				if err := db.Db.Create(mediaFile).Error; err != nil {
					t.Fatal(err)
				}

				stub := &rollbackStubRename{}
				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
					ctx:        t.Context(),
					renameImpl: stub,
				}}
				if err := impl.Rollback(mediaFile); err != nil {
					t.Fatalf("Rollback failed: %v", err)
				}
				if len(stub.moveCalls) != 1 {
					t.Fatalf("期望调用 1 次 MoveFiles，实际 %d", len(stub.moveCalls))
				}
				if stub.moveCalls[0].FileFullPath != tc.wantVideoFull {
					t.Fatalf("MoveFiles.FileFullPath = %q, want %q", stub.moveCalls[0].FileFullPath, tc.wantVideoFull)
				}
			})
		}
	})

	t.Run("idempotent_retry_with_rename115_skips_second_move", func(t *testing.T) {
		setupRollbackTestDB(t)

		var (
			mu           sync.Mutex
			moved        bool
			moveCalls    int
			deleteCalls  int
			getInfoPaths []string
		)
		transport := rollback115RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			mu.Lock()
			defer mu.Unlock()
			var respBody string
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				p := req.FormValue("path")
				getInfoPaths = append(getInfoPaths, p)
				switch {
				case p == "/src/Demo Movie (2024).mkv" && moved:
					respBody = `{"state":true,"code":0,"data":{"file_id":"115999001","file_name":"Demo Movie (2024).mkv"}}`
				case p == "/dest":
					respBody = `{"state":true,"code":0,"data":{"file_id":"2001","file_name":"dest"}}`
				default:
					respBody = `{"state":false,"code":430004,"message":"not found"}`
				}
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				respBody = `{"state":true,"code":0,"count":0,"data":[]}`
			case strings.HasSuffix(req.URL.Path, "/open/ufile/move"):
				moveCalls++
				moved = true
				respBody = `{"state":true,"code":0,"data":[]}`
			case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
				respBody = `{"state":true,"code":0,"data":{}}`
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deleteCalls++
				if deleteCalls == 1 {
					// 模拟首次回滚在删除目标目录阶段失败，触发二次重试
					respBody = `{"state":false,"code":20018,"message":"temporary error"}`
				} else {
					respBody = `{"state":true,"code":0,"data":[]}`
				}
			default:
				respBody = `{"state":true,"code":0}`
			}
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewBufferString(respBody)),
				Request:    req,
			}
			resp.Header.Set("Content-Type", "application/json")
			return resp, nil
		})

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)

		media := &models.Media{
			Name:          "Demo Movie",
			Year:          2024,
			TmdbId:        42,
			MediaType:     models.MediaTypeMovie,
			Path:          "/dest/Demo Movie (2024)",
			PathId:        "9001",
			VideoFileName: "Demo Movie (2024).mkv",
			VideoFileId:   "115999001",
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			SourceType:    models.SourceType115,
			MediaType:     models.MediaTypeMovie,
			ScrapeType:    models.ScrapeTypeScrapeAndRename,
			RenameType:    models.RenameTypeMove,
			Name:          "Demo Movie",
			Year:          2024,
			TmdbId:        42,
			SourcePath:    "/src",
			SourcePathId:  "1001",
			DestPath:      "/dest",
			DestPathId:    "2001",
			Path:          "/src",
			PathId:        "1001",
			VideoFilename: "origin.mkv",
			VideoExt:      ".mkv",
			MediaId:       media.ID,
			Media:         media,
		}
		if err := db.Db.Create(mediaFile).Error; err != nil {
			t.Fatal(err)
		}

		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
			ctx:        t.Context(),
			renameImpl: rename.NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, client),
		}}
		if err := impl.Rollback(mediaFile); err == nil {
			t.Fatal("首次回滚在 DeleteDir 失败时应返回错误")
		}
		if err := impl.Rollback(mediaFile); err != nil {
			t.Fatalf("二次重试回滚应幂等成功：%v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if moveCalls != 1 {
			t.Fatalf("二次重试时目标文件已存在，应仅调用 1 次 Move，实际 %d 次（getInfoPaths=%v）", moveCalls, getInfoPaths)
		}
		foundTargetCheck := false
		for _, p := range getInfoPaths {
			if p == "/src/Demo Movie (2024).mkv" {
				foundTargetCheck = true
				break
			}
		}
		if !foundTargetCheck {
			t.Fatalf("应通过 FileFullPath 检查目标视频是否已存在，实际 getInfoPaths=%v", getInfoPaths)
		}
	})
}

func TestRollbackEpisodePreservesSubtitlesAfterDBRoundtrip(t *testing.T) {
	setupRollbackTestDB(t)

	root := t.TempDir()
	srcRoot := filepath.Join(root, "src")
	srcShowDir := filepath.Join(srcRoot, "Old Show")
	srcSeasonDir := filepath.Join(srcShowDir, "Season 1")
	destRoot := filepath.Join(root, "dest")
	destShowDir := filepath.Join(destRoot, "Demo Show")
	destSeasonDir := filepath.Join(destShowDir, "Season 1")
	for _, dir := range []string{srcSeasonDir, destSeasonDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	srcVideo := filepath.Join(srcSeasonDir, "old-ep01.mkv")
	srcSub := filepath.Join(srcSeasonDir, "old-ep01.srt")
	if err := os.WriteFile(srcVideo, []byte("episode-video-body"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcSub, []byte("episode-subtitle-body"), 0o600); err != nil {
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
		VideoFileName: "Demo Show - S01E01.mkv",
	}
	if err := db.Db.Create(episode).Error; err != nil {
		t.Fatal(err)
	}

	origSubs := []*models.MediaMetaFiles{{FileName: "old-ep01.srt", FileId: srcSub, PickCode: srcSub}}
	mediaFile := &models.ScrapeMediaFile{
		SourceType:       models.SourceTypeLocal,
		MediaType:        models.MediaTypeTvShow,
		ScrapeType:       models.ScrapeTypeScrapeAndRename,
		RenameType:       models.RenameTypeMove,
		Name:             "Demo Show",
		SeasonNumber:     1,
		EpisodeNumber:    1,
		SourcePath:       srcRoot,
		SourcePathId:     srcRoot,
		DestPath:         destRoot,
		DestPathId:       destRoot,
		TvshowPath:       srcShowDir,
		TvshowPathId:     srcShowDir,
		Path:             srcSeasonDir,
		PathId:           srcSeasonDir,
		VideoFilename:    "old-ep01.mkv",
		VideoFileId:      srcVideo,
		VideoExt:         ".mkv",
		NewVideoBaseName: "Demo Show - S01E01",
		MediaFiles: models.MediaFiles{
			SubtitleFiles:    origSubs,
			SubtitleFileJson: helpers.JsonString(origSubs),
		},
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

	localRenamer := rename.NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal})
	if err := localRenamer.RenameAndMove(mediaFile, destSeasonDir, destSeasonDir, "Demo Show - S01E01.mkv"); err != nil {
		t.Fatalf("RenameAndMove failed: %v", err)
	}

	// 从数据库重新加载并关联 Media/MediaSeason/MediaEpisode，验证 MediaEpisode.Save() 确实持久化了字幕。
	var reloaded models.ScrapeMediaFile
	if err := db.Db.First(&reloaded, mediaFile.ID).Error; err != nil {
		t.Fatalf("reload ScrapeMediaFile failed: %v", err)
	}
	reloaded.QueryRelation()
	if reloaded.MediaEpisode == nil || len(reloaded.MediaEpisode.SubtitleFiles) != 1 {
		t.Fatalf("DB 重载后 MediaEpisode.SubtitleFiles 丢失：ep=%+v", reloaded.MediaEpisode)
	}

	impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
		ctx:        t.Context(),
		renameImpl: localRenamer,
	}}
	if err := impl.RollbackEpisode(&reloaded); err != nil {
		t.Fatalf("RollbackEpisode failed: %v", err)
	}

	assertEpisodeFileContent(t, filepath.Join(srcSeasonDir, "Demo Show - S01E01.mkv"), "episode-video-body")
	assertEpisodeFileContent(t, filepath.Join(srcSeasonDir, "Demo Show - S01E01.srt"), "episode-subtitle-body")
	if _, err := os.Stat(destShowDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("回滚后非受保护目标剧集目录应被删除：err=%v", err)
	}
}

func TestRollbackMovieCopy115SubtitleResolution(t *testing.T) {
	const (
		srcDirCID    = "1001"
		destDirCID   = "9001"
		srcVideoCID  = "115-src-video"
		destVideoCID = "115-dest-video"
		srcSubCID    = "115-src-sub"
		destSubCID   = "115-dest-sub"
		wantSubName  = "Demo Movie (2024) {tmdbid-42}.srt"
	)

	createRow := func(t *testing.T, withSourceSubMeta bool) *models.ScrapeMediaFile {
		t.Helper()
		destSubs := []*models.MediaMetaFiles{{FileName: "Demo Movie (2024).srt", FileId: destSubCID}}
		media := &models.Media{
			Name:             "Demo Movie",
			Year:             2024,
			TmdbId:           42,
			MediaType:        models.MediaTypeMovie,
			Path:             "/dest/Demo Movie (2024)",
			PathId:           destDirCID,
			VideoFileName:    "Demo Movie (2024).mkv",
			VideoFileId:      destVideoCID,
			SubtitleFiles:    destSubs,
			SubtitleFileJson: helpers.JsonString(destSubs),
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		mf := &models.ScrapeMediaFile{
			SourceType:    models.SourceType115,
			MediaType:     models.MediaTypeMovie,
			ScrapeType:    models.ScrapeTypeScrapeAndRename,
			RenameType:    models.RenameTypeCopy,
			Name:          "Demo Movie",
			Year:          2024,
			TmdbId:        42,
			SourcePath:    "/src",
			SourcePathId:  srcDirCID,
			DestPath:      "/dest",
			DestPathId:    "2001",
			Path:          "/src",
			PathId:        srcDirCID,
			VideoFilename: "origin.mkv",
			VideoFileId:   srcVideoCID,
			VideoExt:      ".mkv",
			MediaId:       media.ID,
		}
		if withSourceSubMeta {
			origSubs := []*models.MediaMetaFiles{{FileName: "origin.srt", FileId: srcSubCID}}
			mf.SubtitleFileJson = helpers.JsonString(origSubs)
		}
		if err := db.Db.Create(mf).Error; err != nil {
			t.Fatal(err)
		}
		var reloaded models.ScrapeMediaFile
		if err := db.Db.First(&reloaded, mf.ID).Error; err != nil {
			t.Fatal(err)
		}
		return &reloaded
	}

	t.Run("source_subtitle_removed_moves_destination_copy_before_delete_dir", func(t *testing.T) {
		setupRollbackTestDB(t)
		reloaded := createRow(t, true)

		var events []string
		stub := &rollbackStubRename{
			existsAndRenameFn: func(fileId, newName string) (string, error) {
				events = append(events, "exists:"+fileId)
				if fileId == destSubCID {
					t.Errorf("115 复制模式回滚绝不能对目标字幕 CID 调用 ExistsAndRename：%q", fileId)
				}
				if fileId == srcVideoCID {
					return srcVideoCID, nil
				}
				return "", nil
			},
			moveFilesFn: func(f models.MoveNewFileToSourceFile) error {
				events = append(events, "move:"+f.FileId+"->"+f.PathId)
				return nil
			},
			renameFn: func(fileId, newName string) error {
				events = append(events, "rename:"+fileId+"->"+newName)
				return nil
			},
			deleteDirFn: func(path, pathId string) error {
				events = append(events, "deleteDir:"+pathId)
				return nil
			},
		}
		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
		if err := impl.Rollback(reloaded); err != nil {
			t.Fatalf("Rollback failed: %v", err)
		}

		wantEvents := []string{
			"exists:" + srcSubCID,
			"move:" + destSubCID + "->" + srcDirCID,
			"rename:" + destSubCID + "->" + wantSubName,
			"exists:" + srcVideoCID,
			"deleteDir:" + destDirCID,
		}
		if strings.Join(events, "|") != strings.Join(wantEvents, "|") {
			t.Fatalf("回滚事件顺序异常：got=%v want=%v", events, wantEvents)
		}
	})

	t.Run("source_subtitle_exists_renames_source_without_touching_destination_cid", func(t *testing.T) {
		setupRollbackTestDB(t)
		reloaded := createRow(t, true)

		stub := &rollbackStubRename{
			existsAndRenameFn: func(fileId, newName string) (string, error) {
				if fileId == destSubCID {
					t.Errorf("115 复制模式回滚绝不能对目标字幕 CID 调用 ExistsAndRename：%q", fileId)
				}
				return fileId, nil
			},
		}
		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
		if err := impl.Rollback(reloaded); err != nil {
			t.Fatalf("Rollback failed: %v", err)
		}

		if len(stub.existsAndRenameCalls) != 2 ||
			stub.existsAndRenameCalls[0] != [2]string{srcSubCID, wantSubName} ||
			stub.existsAndRenameCalls[1] != [2]string{srcVideoCID, "Demo Movie (2024) {tmdbid-42}.mkv"} {
			t.Fatalf("ExistsAndRename 调用不符：got=%+v", stub.existsAndRenameCalls)
		}
		if len(stub.moveCalls) != 0 {
			t.Fatalf("源字幕仍存在时不应移动目标字幕：got=%+v", stub.moveCalls)
		}
		if len(stub.renameCalls) != 0 {
			t.Fatalf("源字幕已由 ExistsAndRename 改名时不应再调用 Rename：got=%+v", stub.renameCalls)
		}
		if len(stub.deleteDirCalls) != 1 || stub.deleteDirCalls[0][1] != destDirCID {
			t.Fatalf("应删除目标目录 %s：got=%+v", destDirCID, stub.deleteDirCalls)
		}
	})

	t.Run("missing_source_subtitle_metadata_never_probes_destination_cid", func(t *testing.T) {
		setupRollbackTestDB(t)
		reloaded := createRow(t, false)

		var events []string
		stub := &rollbackStubRename{
			existsAndRenameFn: func(fileId, newName string) (string, error) {
				events = append(events, "exists:"+fileId)
				if fileId == destSubCID {
					t.Errorf("缺少源字幕元数据时绝不能对目标字幕 CID 调用 ExistsAndRename：%q", fileId)
				}
				return fileId, nil
			},
			moveFilesFn: func(f models.MoveNewFileToSourceFile) error {
				events = append(events, "move:"+f.FileId+"->"+f.PathId)
				return nil
			},
			renameFn: func(fileId, newName string) error {
				events = append(events, "rename:"+fileId+"->"+newName)
				return nil
			},
			deleteDirFn: func(path, pathId string) error {
				events = append(events, "deleteDir:"+pathId)
				return nil
			},
		}
		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
		if err := impl.Rollback(reloaded); err != nil {
			t.Fatalf("Rollback failed: %v", err)
		}

		wantEvents := []string{
			"move:" + destSubCID + "->" + srcDirCID,
			"rename:" + destSubCID + "->" + wantSubName,
			"exists:" + srcVideoCID,
			"deleteDir:" + destDirCID,
		}
		if strings.Join(events, "|") != strings.Join(wantEvents, "|") {
			t.Fatalf("缺少源字幕元数据时应直接搬回目标字幕后再删目录：got=%v want=%v", events, wantEvents)
		}
	})
}

func TestRollbackMovieLocalCopyAndSymlinkRenamedSubtitle(t *testing.T) {
	setupLocalMovie := func(t *testing.T, renameType models.RenameType, removeSourceSub bool) (string, string, *models.ScrapeMediaFile) {
		t.Helper()
		root := t.TempDir()
		srcRoot := filepath.Join(root, "src")
		groupDir := filepath.Join(srcRoot, "group")
		srcMovieDir := filepath.Join(groupDir, "OldMovie")
		destRoot := filepath.Join(root, "dest")
		destMovieDir := filepath.Join(destRoot, "Demo Movie (2024)")
		for _, dir := range []string{srcMovieDir, destMovieDir} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		srcVideo := filepath.Join(srcMovieDir, "raw_movie.mkv")
		srcSub := filepath.Join(srcMovieDir, "raw_movie.srt")
		destVideo := filepath.Join(destMovieDir, "Demo Movie (2024).mkv")
		destSub := filepath.Join(destMovieDir, "Demo Movie (2024).srt")

		if err := os.WriteFile(srcVideo, []byte("src-video-body"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(srcSub, []byte("src-sub-original"), 0o600); err != nil {
			t.Fatal(err)
		}
		switch renameType {
		case models.RenameTypeHardSymlink:
			if err := os.Link(srcVideo, destVideo); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(srcSub, destSub); err != nil {
				t.Fatal(err)
			}
		case models.RenameTypeSoftSymlink:
			if err := os.Symlink(srcVideo, destVideo); err != nil {
				// Windows 无符号链接权限时用普通文件占位目标路径，仍完整覆盖 SoftSymlink 回滚分支。
				if writeErr := os.WriteFile(destVideo, []byte("dest-video-copy"), 0o600); writeErr != nil {
					t.Fatal(writeErr)
				}
				if writeErr := os.WriteFile(destSub, []byte("dest-sub-copy"), 0o600); writeErr != nil {
					t.Fatal(writeErr)
				}
			} else if err := os.Symlink(srcSub, destSub); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(destVideo, []byte("dest-video-copy"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(destSub, []byte("dest-sub-copy"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if removeSourceSub {
			if err := os.Remove(srcSub); err != nil {
				t.Fatal(err)
			}
		}

		destSubs := []*models.MediaMetaFiles{{FileName: "Demo Movie (2024).srt", FileId: destSub}}
		media := &models.Media{
			Name:             "Demo Movie",
			Year:             2024,
			TmdbId:           42,
			MediaType:        models.MediaTypeMovie,
			Path:             destMovieDir,
			PathId:           destMovieDir,
			VideoFileName:    "Demo Movie (2024).mkv",
			VideoFileId:      destVideo,
			SubtitleFiles:    destSubs,
			SubtitleFileJson: helpers.JsonString(destSubs),
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		origSubs := []*models.MediaMetaFiles{{FileName: "raw_movie.srt", FileId: srcSub}}
		mf := &models.ScrapeMediaFile{
			SourceType:    models.SourceTypeLocal,
			MediaType:     models.MediaTypeMovie,
			ScrapeType:    models.ScrapeTypeScrapeAndRename,
			RenameType:    renameType,
			Name:          "Demo Movie",
			Year:          2024,
			TmdbId:        42,
			SourcePath:    srcRoot,
			SourcePathId:  srcRoot,
			DestPath:      destRoot,
			DestPathId:    destRoot,
			Path:          srcMovieDir,
			PathId:        srcMovieDir,
			VideoFilename: "raw_movie.mkv",
			VideoFileId:   srcVideo,
			VideoExt:      ".mkv",
			MediaFiles: models.MediaFiles{
				SubtitleFileJson: helpers.JsonString(origSubs),
			},
			MediaId: media.ID,
		}
		if err := db.Db.Create(mf).Error; err != nil {
			t.Fatal(err)
		}
		var reloaded models.ScrapeMediaFile
		if err := db.Db.First(&reloaded, mf.ID).Error; err != nil {
			t.Fatal(err)
		}
		rolledDir := filepath.Join(groupDir, "Demo Movie (2024) {tmdbid-42}")
		return rolledDir, destMovieDir, &reloaded
	}

	for _, tc := range []struct {
		name       string
		renameType models.RenameType
	}{
		{name: "copy_source_exists_renames_original_subtitle", renameType: models.RenameTypeCopy},
		{name: "hard_symlink_source_exists_renames_original_subtitle", renameType: models.RenameTypeHardSymlink},
		{name: "soft_symlink_source_exists_renames_original_subtitle", renameType: models.RenameTypeSoftSymlink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupRollbackTestDB(t)
			rolledDir, destMovieDir, reloaded := setupLocalMovie(t, tc.renameType, false)

			impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
				ctx:        t.Context(),
				renameImpl: rename.NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal}),
			}}
			if err := impl.Rollback(reloaded); err != nil {
				t.Fatalf("Rollback failed: %v", err)
			}

			assertEpisodeFileContent(t, filepath.Join(rolledDir, "Demo Movie (2024) {tmdbid-42}.mkv"), "src-video-body")
			assertEpisodeFileContent(t, filepath.Join(rolledDir, "Demo Movie (2024) {tmdbid-42}.srt"), "src-sub-original")
			if _, err := os.Stat(filepath.Join(rolledDir, "raw_movie.srt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("原字幕 raw_movie.srt 应已被改名而非残留：err=%v", err)
			}
			if _, err := os.Stat(destMovieDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("目标电影目录应已被删除：err=%v", err)
			}
		})
	}

	t.Run("copy_source_removed_restores_destination_subtitle_before_delete_dir", func(t *testing.T) {
		setupRollbackTestDB(t)
		rolledDir, destMovieDir, reloaded := setupLocalMovie(t, models.RenameTypeCopy, true)

		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{
			ctx:        t.Context(),
			renameImpl: rename.NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal}),
		}}
		if err := impl.Rollback(reloaded); err != nil {
			t.Fatalf("Rollback failed: %v", err)
		}

		assertEpisodeFileContent(t, filepath.Join(rolledDir, "Demo Movie (2024) {tmdbid-42}.mkv"), "src-video-body")
		assertEpisodeFileContent(t, filepath.Join(rolledDir, "Demo Movie (2024) {tmdbid-42}.srt"), "dest-sub-copy")
		if _, err := os.Stat(destMovieDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("目标电影目录应已被删除：err=%v", err)
		}
	})
}

func TestRollbackMovieRemoteCopyPOSIXSubtitlesWithEmptyMediaPathID(t *testing.T) {
	const (
		destDir     = "/dest/Demo Movie (2024)"
		destSubPath = "/dest/Demo Movie (2024)/Demo Movie (2024).zh.srt"
		srcOrigSub  = "/src/raw_sub.zh.srt"
		wantSubName = "Demo Movie (2024) {tmdbid-42}.srt"
	)

	for _, sourceType := range []models.SourceType{models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
		t.Run(string(sourceType), func(t *testing.T) {
			createRemoteRow := func(t *testing.T, withSourceSubMeta bool) *models.ScrapeMediaFile {
				t.Helper()
				destSubs := []*models.MediaMetaFiles{{FileName: "Demo Movie (2024).zh.srt", FileId: destSubPath}}
				media := &models.Media{
					Name:             "Demo Movie",
					Year:             2024,
					TmdbId:           42,
					MediaType:        models.MediaTypeMovie,
					Path:             destDir,
					PathId:           "",
					VideoFileName:    "Demo Movie (2024).mkv",
					VideoFileId:      destDir + "/Demo Movie (2024).mkv",
					SubtitleFiles:    destSubs,
					SubtitleFileJson: helpers.JsonString(destSubs),
				}
				if err := db.Db.Create(media).Error; err != nil {
					t.Fatal(err)
				}
				mf := &models.ScrapeMediaFile{
					SourceType:    sourceType,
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
					VideoFilename: "raw_movie.mkv",
					VideoFileId:   "/src/raw_movie.mkv",
					VideoExt:      ".mkv",
					MediaId:       media.ID,
				}
				if withSourceSubMeta {
					origSubs := []*models.MediaMetaFiles{{FileName: "raw_sub.zh.srt", FileId: srcOrigSub}}
					mf.SubtitleFileJson = helpers.JsonString(origSubs)
				}
				if err := db.Db.Create(mf).Error; err != nil {
					t.Fatal(err)
				}
				var reloaded models.ScrapeMediaFile
				if err := db.Db.First(&reloaded, mf.ID).Error; err != nil {
					t.Fatal(err)
				}
				return &reloaded
			}

			t.Run("source_exists_uses_posix_source_path", func(t *testing.T) {
				setupRollbackTestDB(t)
				reloaded := createRemoteRow(t, true)

				stub := &rollbackStubRename{
					existsAndRenameFn: func(fileId, newName string) (string, error) {
						if strings.HasPrefix(fileId, "/dest/") {
							t.Errorf("远端复制模式回滚绝不能对目标路径调用 ExistsAndRename：%q", fileId)
						}
						return fileId, nil
					},
				}
				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
				if err := impl.Rollback(reloaded); err != nil {
					t.Fatalf("Rollback failed: %v", err)
				}
				if len(stub.existsAndRenameCalls) != 2 || stub.existsAndRenameCalls[0] != [2]string{srcOrigSub, wantSubName} {
					t.Fatalf("应以 POSIX 源路径检查原字幕：got=%+v want[0]=%q", stub.existsAndRenameCalls, srcOrigSub)
				}
				if len(stub.moveCalls) != 0 {
					t.Fatalf("源字幕仍存在时不应移动目标字幕：got=%+v", stub.moveCalls)
				}
			})

			t.Run("source_removed_moves_and_renames_with_posix_path", func(t *testing.T) {
				setupRollbackTestDB(t)
				reloaded := createRemoteRow(t, true)

				stub := &rollbackStubRename{
					existsAndRenameFn: func(fileId, newName string) (string, error) {
						if fileId == "/src/raw_movie.mkv" {
							return fileId, nil
						}
						return "", nil
					},
				}
				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
				if err := impl.Rollback(reloaded); err != nil {
					t.Fatalf("Rollback failed: %v", err)
				}
				if len(stub.existsAndRenameCalls) < 1 || stub.existsAndRenameCalls[0][0] != srcOrigSub {
					t.Fatalf("应先检查源字幕 POSIX 路径：got=%+v", stub.existsAndRenameCalls)
				}
				if len(stub.moveCalls) != 1 || stub.moveCalls[0].FileId != destSubPath || stub.moveCalls[0].PathId != "/src" {
					t.Fatalf("源字幕已删除时应搬回目标字幕：got=%+v", stub.moveCalls)
				}
				wantMovedID := "/src/Demo Movie (2024).zh.srt"
				if len(stub.renameCalls) != 1 || stub.renameCalls[0] != [2]string{wantMovedID, wantSubName} {
					t.Fatalf("搬回后应以 POSIX 路径重命名字幕：got=%+v want=%q", stub.renameCalls, wantMovedID)
				}
				if len(stub.deleteDirCalls) != 1 || stub.deleteDirCalls[0][0] != destDir {
					t.Fatalf("搬回后应删除目标目录：got=%+v", stub.deleteDirCalls)
				}
			})

			t.Run("missing_source_subtitles_falls_back_to_posix_source_path", func(t *testing.T) {
				setupRollbackTestDB(t)
				reloaded := createRemoteRow(t, false)

				stub := &rollbackStubRename{
					existsAndRenameFn: func(fileId, newName string) (string, error) {
						if strings.HasPrefix(fileId, "/dest/") {
							t.Errorf("空 Media.PathId 且缺少源字幕元数据时绝不能对目标路径调用 ExistsAndRename：%q", fileId)
						}
						return fileId, nil
					},
				}
				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
				if err := impl.Rollback(reloaded); err != nil {
					t.Fatalf("Rollback failed: %v", err)
				}
				wantFallback := "/src/Demo Movie (2024).zh.srt"
				if len(stub.existsAndRenameCalls) < 1 || stub.existsAndRenameCalls[0][0] != wantFallback {
					t.Fatalf("缺少源字幕元数据时应回退到源目录 POSIX 路径：got=%+v want=%q", stub.existsAndRenameCalls, wantFallback)
				}
			})
		})
	}
}

func TestRollbackEpisodeMultiBatchPreservesSharedSeasonAndShowDirs(t *testing.T) {
	for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
		t.Run("same_season_cross_batch_"+string(renameType), func(t *testing.T) {
			setupRollbackTestDB(t)

			root := t.TempDir()
			srcRoot := filepath.Join(root, "src")
			srcShow1 := filepath.Join(srcRoot, "Batch1Show")
			srcS1B1 := filepath.Join(srcShow1, "Season 1")
			srcShow2 := filepath.Join(srcRoot, "Batch2Show")
			srcS1B2 := filepath.Join(srcShow2, "Season 1")
			destRoot := filepath.Join(root, "dest")
			destShow := filepath.Join(destRoot, "Demo Show (2024)")
			destSeason1 := filepath.Join(destShow, "Season 1")
			for _, dir := range []string{srcS1B1, srcS1B2, destSeason1} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			ep1Dest := filepath.Join(destSeason1, "Demo Show - S01E01.mkv")
			ep2Dest := filepath.Join(destSeason1, "Demo Show - S01E02.mkv")
			ep3Dest := filepath.Join(destSeason1, "Demo Show - S01E03.mkv")
			ep3DestSub := filepath.Join(destSeason1, "Demo Show - S01E03.zh.srt")
			ep3DestNfo := filepath.Join(destSeason1, "Demo Show - S01E03.nfo")
			ep3DestJpg := filepath.Join(destSeason1, "Demo Show - S01E03.jpg")
			tvshowNfo := filepath.Join(destShow, "tvshow.nfo")
			seasonNfo := filepath.Join(destSeason1, "season.nfo")
			for p, body := range map[string]string{
				ep1Dest:    "ep1-video",
				ep2Dest:    "ep2-video",
				ep3Dest:    "ep3-dest-video",
				ep3DestSub: "ep3-dest-sub",
				ep3DestNfo: "ep3-nfo",
				ep3DestJpg: "ep3-jpg",
				tvshowNfo:  "shared-tvshow-nfo",
				seasonNfo:  "shared-season-nfo",
			} {
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ep3Src := filepath.Join(srcS1B2, "raw-s01e03.mkv")
			ep3SrcSub := filepath.Join(srcS1B2, "raw-s01e03.zh.srt")
			if renameType == models.RenameTypeCopy {
				if err := os.WriteFile(ep3Src, []byte("ep3-src-video"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ep3SrcSub, []byte("ep3-src-sub"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// Batch 1: own Media + MediaSeason + S01E01/S01E02
			m1 := &models.Media{Name: "Demo Show", Year: 2024, TmdbId: 100, MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow, Status: models.MediaStatusRenamed}
			if err := db.Db.Create(m1).Error; err != nil {
				t.Fatal(err)
			}
			s1 := &models.MediaSeason{MediaId: m1.ID, SeasonNumber: 1, Path: destSeason1, PathId: destSeason1, Status: models.MediaStatusRenamed}
			if err := db.Db.Create(s1).Error; err != nil {
				t.Fatal(err)
			}
			for epNum, destPath := range map[int]string{1: ep1Dest, 2: ep2Dest} {
				ep := &models.MediaEpisode{MediaId: m1.ID, MediaSeasonId: s1.ID, SeasonNumber: 1, EpisodeNumber: epNum, VideoFileName: filepath.Base(destPath), VideoFileId: destPath, Status: models.MediaStatusRenamed}
				if err := db.Db.Create(ep).Error; err != nil {
					t.Fatal(err)
				}
				mf := &models.ScrapeMediaFile{
					SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow,
					ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
					Name: "Demo Show", Year: 2024, TmdbId: 100, BatchNo: "batch-1",
					SeasonNumber: 1, EpisodeNumber: epNum,
					SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
					TvshowPath: srcShow1, TvshowPathId: srcShow1, Path: srcS1B1, PathId: srcS1B1,
					VideoFilename: filepath.Base(destPath), VideoExt: ".mkv",
					MediaId: m1.ID, MediaSeasonId: s1.ID, MediaEpisodeId: ep.ID,
				}
				if err := db.Db.Create(mf).Error; err != nil {
					t.Fatal(err)
				}
			}

			// Batch 2: brand-new Media + MediaSeason pointing to the SAME destination dirs
			m2 := &models.Media{Name: "Demo Show", Year: 2024, TmdbId: 100, MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow, Status: models.MediaStatusRenamed}
			if err := db.Db.Create(m2).Error; err != nil {
				t.Fatal(err)
			}
			s2 := &models.MediaSeason{MediaId: m2.ID, SeasonNumber: 1, Path: destSeason1, PathId: destSeason1, Status: models.MediaStatusRenamed}
			if err := db.Db.Create(s2).Error; err != nil {
				t.Fatal(err)
			}
			ep3DestSubs := []*models.MediaMetaFiles{{FileName: "Demo Show - S01E03.zh.srt", FileId: ep3DestSub}}
			ep3 := &models.MediaEpisode{
				MediaId: m2.ID, MediaSeasonId: s2.ID, SeasonNumber: 1, EpisodeNumber: 3,
				VideoFileName: "Demo Show - S01E03.mkv", VideoFileId: ep3Dest,
				SubtitleFiles: ep3DestSubs, SubtitleFileJson: helpers.JsonString(ep3DestSubs),
				Status: models.MediaStatusRenamed,
			}
			if err := db.Db.Create(ep3).Error; err != nil {
				t.Fatal(err)
			}
			origSubs3 := []*models.MediaMetaFiles{{FileName: "raw-s01e03.zh.srt", FileId: ep3SrcSub}}
			mf3 := &models.ScrapeMediaFile{
				SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow,
				ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
				Name: "Demo Show", Year: 2024, TmdbId: 100, BatchNo: "batch-2",
				SeasonNumber: 1, EpisodeNumber: 3,
				SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
				TvshowPath: srcShow2, TvshowPathId: srcShow2, Path: srcS1B2, PathId: srcS1B2,
				VideoFilename: "raw-s01e03.mkv", VideoFileId: ep3Src, VideoExt: ".mkv",
				NewVideoBaseName: "Demo Show - S01E03",
				MediaFiles:       models.MediaFiles{SubtitleFiles: origSubs3, SubtitleFileJson: helpers.JsonString(origSubs3)},
				MediaId:          m2.ID, MediaSeasonId: s2.ID, MediaEpisodeId: ep3.ID,
				Media: m2, MediaSeason: s2, MediaEpisode: ep3,
			}
			if err := db.Db.Create(mf3).Error; err != nil {
				t.Fatal(err)
			}

			sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
			impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
				scrapePath: sp,
				ctx:        t.Context(),
				renameImpl: rename.NewRenameLocal(t.Context(), sp),
			}}
			if err := impl.RollbackEpisode(mf3); err != nil {
				t.Fatalf("RollbackEpisode failed: %v", err)
			}

			// Batch 1 files and shared show/season dirs + shared NFOs must survive!
			assertEpisodeFileContent(t, ep1Dest, "ep1-video")
			assertEpisodeFileContent(t, ep2Dest, "ep2-video")
			assertEpisodeFileContent(t, tvshowNfo, "shared-tvshow-nfo")
			assertEpisodeFileContent(t, seasonNfo, "shared-season-nfo")

			// S01E03's own destination video, subtitle, and episode metadata must be removed.
			for _, removed := range []string{ep3Dest, ep3DestSub, ep3DestNfo, ep3DestJpg} {
				if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("rolled-back episode own destination file %s should be removed: err=%v", removed, err)
				}
			}

			// S01E03 must be restored in source with preserved .zh.srt suffix.
			wantVideoBody := "ep3-dest-video"
			wantSubBody := "ep3-dest-sub"
			if renameType == models.RenameTypeCopy {
				wantVideoBody = "ep3-src-video"
				wantSubBody = "ep3-src-sub"
			}
			assertEpisodeFileContent(t, filepath.Join(srcS1B2, "Demo Show - S01E03.mkv"), wantVideoBody)
			assertEpisodeFileContent(t, filepath.Join(srcS1B2, "Demo Show - S01E03.zh.srt"), wantSubBody)

			// Batch 1 DB rows stay intact while Batch 2 rows are cleaned up.
			var remainingFiles int64
			if err := db.Db.Model(&models.ScrapeMediaFile{}).Count(&remainingFiles).Error; err != nil || remainingFiles != 2 {
				t.Fatalf("Batch 1 ScrapeMediaFile rows should remain (2), got %d (err=%v)", remainingFiles, err)
			}
		})
	}

	t.Run("different_season_cross_batch_deletes_only_isolated_season_not_show", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		srcRoot := filepath.Join(root, "src")
		srcS2 := filepath.Join(srcRoot, "Batch2Show", "Season 2")
		destRoot := filepath.Join(root, "dest")
		destShow := filepath.Join(destRoot, "Demo Show (2024)")
		destS1 := filepath.Join(destShow, "Season 1")
		destS2 := filepath.Join(destShow, "Season 2")
		for _, dir := range []string{srcS2, destS1, destS2} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		s1ep1 := filepath.Join(destS1, "Demo Show - S01E01.mkv")
		s2ep1 := filepath.Join(destS2, "Demo Show - S02E01.mkv")
		if err := os.WriteFile(s1ep1, []byte("s1e1"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s2ep1, []byte("s2e1"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Batch 1 owns Season 1
		m1 := &models.Media{Name: "Demo Show", MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow}
		_ = db.Db.Create(m1).Error
		season1 := &models.MediaSeason{MediaId: m1.ID, SeasonNumber: 1, Path: destS1, PathId: destS1}
		_ = db.Db.Create(season1).Error
		mf1 := &models.ScrapeMediaFile{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow, MediaId: m1.ID, MediaSeasonId: season1.ID}
		_ = db.Db.Create(mf1).Error

		// Batch 2 owns Season 2 (isolated)
		m2 := &models.Media{Name: "Demo Show", MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow}
		_ = db.Db.Create(m2).Error
		season2 := &models.MediaSeason{MediaId: m2.ID, SeasonNumber: 2, Path: destS2, PathId: destS2}
		_ = db.Db.Create(season2).Error
		ep2 := &models.MediaEpisode{MediaId: m2.ID, MediaSeasonId: season2.ID, SeasonNumber: 2, EpisodeNumber: 1, VideoFileName: "Demo Show - S02E01.mkv", VideoFileId: s2ep1}
		_ = db.Db.Create(ep2).Error
		mf2 := &models.ScrapeMediaFile{
			SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow,
			ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
			Name: "Demo Show", SeasonNumber: 2, EpisodeNumber: 1,
			SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
			TvshowPath: filepath.Dir(srcS2), TvshowPathId: filepath.Dir(srcS2), Path: srcS2, PathId: srcS2,
			VideoFilename: "s2e1.mkv", VideoExt: ".mkv",
			MediaId: m2.ID, MediaSeasonId: season2.ID, MediaEpisodeId: ep2.ID,
			Media: m2, MediaSeason: season2, MediaEpisode: ep2,
		}
		_ = db.Db.Create(mf2).Error

		sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
		if err := impl.RollbackEpisode(mf2); err != nil {
			t.Fatalf("RollbackEpisode failed: %v", err)
		}

		if _, err := os.Stat(destS2); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("isolated Season 2 should be deleted: err=%v", err)
		}
		assertEpisodeFileContent(t, s1ep1, "s1e1")
		if info, err := os.Stat(destShow); err != nil || !info.IsDir() {
			t.Fatalf("shared show dir must be preserved: err=%v", err)
		}
	})
}

func TestRollbackEpisodeUntrackedSiblingVideoOrSubdirRefusesDeleteDir(t *testing.T) {
	t.Run("untracked_sibling_video_blocks_season_and_show_delete", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		srcRoot := filepath.Join(root, "src")
		srcSeason := filepath.Join(srcRoot, "OldShow", "Season 1")
		destRoot := filepath.Join(root, "dest")
		destShow := filepath.Join(destRoot, "Demo Show")
		destSeason := filepath.Join(destShow, "Season 1")
		for _, dir := range []string{srcSeason, destSeason} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		trackedVideo := filepath.Join(destSeason, "Demo Show - S01E01.mkv")
		untrackedSibling := filepath.Join(destSeason, "PreExisting - S01E99.mkv")
		if err := os.WriteFile(trackedVideo, []byte("tracked-ep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(untrackedSibling, []byte("untracked-must-survive"), 0o600); err != nil {
			t.Fatal(err)
		}

		m := &models.Media{Name: "Demo Show", MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow}
		_ = db.Db.Create(m).Error
		s := &models.MediaSeason{MediaId: m.ID, SeasonNumber: 1, Path: destSeason, PathId: destSeason}
		_ = db.Db.Create(s).Error
		ep := &models.MediaEpisode{MediaId: m.ID, MediaSeasonId: s.ID, SeasonNumber: 1, EpisodeNumber: 1, VideoFileName: "Demo Show - S01E01.mkv", VideoFileId: trackedVideo}
		_ = db.Db.Create(ep).Error
		mf := &models.ScrapeMediaFile{
			SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow,
			ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
			Name: "Demo Show", SeasonNumber: 1, EpisodeNumber: 1,
			SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
			TvshowPath: filepath.Dir(srcSeason), TvshowPathId: filepath.Dir(srcSeason), Path: srcSeason, PathId: srcSeason,
			VideoFilename: "ep01.mkv", VideoExt: ".mkv",
			MediaId: m.ID, MediaSeasonId: s.ID, MediaEpisodeId: ep.ID,
			Media: m, MediaSeason: s, MediaEpisode: ep,
		}
		_ = db.Db.Create(mf).Error

		// Intentionally omit VideoExtList to also test built-in fallback video extension detection.
		sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
		if err := impl.RollbackEpisode(mf); err != nil {
			t.Fatalf("RollbackEpisode failed: %v", err)
		}

		assertEpisodeFileContent(t, filepath.Join(srcSeason, "Demo Show - S01E01.mkv"), "tracked-ep")
		assertEpisodeFileContent(t, untrackedSibling, "untracked-must-survive")
		if info, err := os.Stat(destShow); err != nil || !info.IsDir() {
			t.Fatalf("show dir containing non-empty season must survive: err=%v", err)
		}
	})

	t.Run("untracked_other_season_subdir_blocks_show_delete", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		srcRoot := filepath.Join(root, "src")
		srcSeason := filepath.Join(srcRoot, "OldShow", "Season 1")
		destRoot := filepath.Join(root, "dest")
		destShow := filepath.Join(destRoot, "Demo Show")
		destSeason1 := filepath.Join(destShow, "Season 1")
		destSeason2 := filepath.Join(destShow, "Season 2")
		for _, dir := range []string{srcSeason, destSeason1, destSeason2} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		trackedVideo := filepath.Join(destSeason1, "Demo Show - S01E01.mkv")
		untrackedS2 := filepath.Join(destSeason2, "Demo Show - S02E01.mkv")
		_ = os.WriteFile(trackedVideo, []byte("s1e1"), 0o600)
		_ = os.WriteFile(untrackedS2, []byte("s2e1-untracked"), 0o600)

		m := &models.Media{Name: "Demo Show", MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow}
		_ = db.Db.Create(m).Error
		s := &models.MediaSeason{MediaId: m.ID, SeasonNumber: 1, Path: destSeason1, PathId: destSeason1}
		_ = db.Db.Create(s).Error
		ep := &models.MediaEpisode{MediaId: m.ID, MediaSeasonId: s.ID, SeasonNumber: 1, EpisodeNumber: 1, VideoFileName: "Demo Show - S01E01.mkv", VideoFileId: trackedVideo}
		_ = db.Db.Create(ep).Error
		mf := &models.ScrapeMediaFile{
			SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow,
			ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
			Name: "Demo Show", SeasonNumber: 1, EpisodeNumber: 1,
			SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
			TvshowPath: filepath.Dir(srcSeason), TvshowPathId: filepath.Dir(srcSeason), Path: srcSeason, PathId: srcSeason,
			VideoFilename: "ep01.mkv", VideoExt: ".mkv",
			MediaId: m.ID, MediaSeasonId: s.ID, MediaEpisodeId: ep.ID,
			Media: m, MediaSeason: s, MediaEpisode: ep,
		}
		_ = db.Db.Create(mf).Error

		sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
		if err := impl.RollbackEpisode(mf); err != nil {
			t.Fatalf("RollbackEpisode failed: %v", err)
		}

		if _, err := os.Stat(destSeason1); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("empty isolated Season 1 should be deleted: err=%v", err)
		}
		assertEpisodeFileContent(t, untrackedS2, "s2e1-untracked")
	})

	t.Run("inspect_dir_error_fails_closed_and_not_exist_succeeds", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			inspectErr error
			wantErr    bool
		}{
			{name: "permission_error_fails_closed", inspectErr: os.ErrPermission, wantErr: true},
			{name: "not_exist_skips_delete_cleanly", inspectErr: os.ErrNotExist, wantErr: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setupRollbackTestDB(t)
				m := &models.Media{Name: "Demo Show", MediaType: models.MediaTypeTvShow, Path: "/dest/Show", PathId: "/dest/Show"}
				_ = db.Db.Create(m).Error
				s := &models.MediaSeason{MediaId: m.ID, SeasonNumber: 1, Path: "/dest/Show/Season 1", PathId: "/dest/Show/Season 1"}
				_ = db.Db.Create(s).Error
				ep := &models.MediaEpisode{MediaId: m.ID, MediaSeasonId: s.ID, SeasonNumber: 1, EpisodeNumber: 1, VideoFileName: "ep1.mkv", VideoFileId: "/dest/Show/Season 1/ep1.mkv"}
				_ = db.Db.Create(ep).Error
				mf := &models.ScrapeMediaFile{
					SourceType: models.SourceTypeOpenList, MediaType: models.MediaTypeTvShow,
					ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
					Name: "Demo Show", SeasonNumber: 1, EpisodeNumber: 1,
					SourcePath: "/src", SourcePathId: "/src", DestPath: "/dest", DestPathId: "/dest",
					TvshowPath: "/src/Show", TvshowPathId: "/src/Show", Path: "/src/Show/Season 1", PathId: "/src/Show/Season 1",
					VideoFilename: "ep1.mkv", VideoExt: ".mkv",
					MediaId: m.ID, MediaSeasonId: s.ID, MediaEpisodeId: ep.ID,
					Media: m, MediaSeason: s, MediaEpisode: ep,
				}
				_ = db.Db.Create(mf).Error

				stub := &rollbackStubRename{
					inspectDirFn: func(_, _ string) (bool, bool, error) {
						return false, false, tc.inspectErr
					},
				}
				impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
				err := impl.RollbackEpisode(mf)
				if tc.wantErr && !errors.Is(err, tc.inspectErr) {
					t.Fatalf("expected error %v, got %v", tc.inspectErr, err)
				}
				if !tc.wantErr && err != nil {
					t.Fatalf("expected nil error on NotExist, got %v", err)
				}
				if len(stub.deleteDirCalls) != 0 {
					t.Fatalf("DeleteDir must never be called when InspectDir errors or returns NotExist: %+v", stub.deleteDirCalls)
				}
			})
		}
	})

	t.Run("isolated_last_episode_copy_mode_cleans_dedicated_folders", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		srcRoot := filepath.Join(root, "src")
		srcSeason := filepath.Join(srcRoot, "OldShow", "Season 1")
		destRoot := filepath.Join(root, "dest")
		destShow := filepath.Join(destRoot, "Demo Show")
		destSeason := filepath.Join(destShow, "Season 1")
		for _, dir := range []string{srcSeason, destSeason} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		srcVideo := filepath.Join(srcSeason, "raw-ep1.mkv")
		destVideo := filepath.Join(destSeason, "Demo Show - S01E01.mkv")
		_ = os.WriteFile(srcVideo, []byte("src-ep1"), 0o600)
		_ = os.WriteFile(destVideo, []byte("dest-ep1"), 0o600)
		_ = os.WriteFile(filepath.Join(destShow, "tvshow.nfo"), []byte("nfo"), 0o600)
		_ = os.WriteFile(filepath.Join(destSeason, "season.nfo"), []byte("snfo"), 0o600)

		m := &models.Media{Name: "Demo Show", MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow}
		_ = db.Db.Create(m).Error
		s := &models.MediaSeason{MediaId: m.ID, SeasonNumber: 1, Path: destSeason, PathId: destSeason}
		_ = db.Db.Create(s).Error
		ep := &models.MediaEpisode{MediaId: m.ID, MediaSeasonId: s.ID, SeasonNumber: 1, EpisodeNumber: 1, VideoFileName: "Demo Show - S01E01.mkv", VideoFileId: destVideo}
		_ = db.Db.Create(ep).Error
		mf := &models.ScrapeMediaFile{
			SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow,
			ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeCopy,
			Name: "Demo Show", SeasonNumber: 1, EpisodeNumber: 1,
			SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
			TvshowPath: filepath.Dir(srcSeason), TvshowPathId: filepath.Dir(srcSeason), Path: srcSeason, PathId: srcSeason,
			VideoFilename: "raw-ep1.mkv", VideoFileId: srcVideo, VideoExt: ".mkv",
			NewVideoBaseName: "Demo Show - S01E01",
			MediaId:          m.ID, MediaSeasonId: s.ID, MediaEpisodeId: ep.ID,
			Media: m, MediaSeason: s, MediaEpisode: ep,
		}
		_ = db.Db.Create(mf).Error

		sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
		if err := impl.RollbackEpisode(mf); err != nil {
			t.Fatalf("Copy mode isolated episode rollback failed: %v", err)
		}
		assertEpisodeFileContent(t, filepath.Join(srcSeason, "Demo Show - S01E01.mkv"), "src-ep1")
		if _, err := os.Stat(destShow); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("isolated dedicated show folder should be deleted after Copy rollback: err=%v", err)
		}
	})
}

func TestRollbackMovieProtectsSharedVersionAndCategoryDirs(t *testing.T) {
	t.Run("multi_version_shared_movie_dir_move_and_copy", func(t *testing.T) {
		for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			t.Run(string(renameType), func(t *testing.T) {
				setupRollbackTestDB(t)

				root := t.TempDir()
				srcRoot := filepath.Join(root, "src")
				srcV1Dir := filepath.Join(srcRoot, "group", "Avatar4K")
				destRoot := filepath.Join(root, "dest")
				sharedDestDir := filepath.Join(destRoot, "Avatar (2009)")
				for _, dir := range []string{srcV1Dir, sharedDestDir} {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				destV1 := filepath.Join(sharedDestDir, "Avatar.4K.mkv")
				destV1Nfo := filepath.Join(sharedDestDir, "Avatar.4K.nfo")
				destV2 := filepath.Join(sharedDestDir, "Avatar.1080p.mkv")
				sharedPoster := filepath.Join(sharedDestDir, "poster.jpg")
				for p, body := range map[string]string{
					destV1:       "avatar-4k-dest",
					destV1Nfo:    "avatar-4k-nfo",
					destV2:       "avatar-1080p-must-survive",
					sharedPoster: "shared-poster",
				} {
					if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				srcV1 := filepath.Join(srcV1Dir, "Avatar.4K.raw.mkv")
				if renameType == models.RenameTypeCopy {
					if err := os.WriteFile(srcV1, []byte("avatar-4k-src"), 0o600); err != nil {
						t.Fatal(err)
					}
				}

				m1 := &models.Media{Name: "Avatar", Year: 2009, TmdbId: 19995, MediaType: models.MediaTypeMovie, Path: sharedDestDir, PathId: sharedDestDir, VideoFileName: "Avatar.4K.mkv", VideoFileId: destV1}
				m2 := &models.Media{Name: "Avatar", Year: 2009, TmdbId: 19995, MediaType: models.MediaTypeMovie, Path: sharedDestDir, PathId: sharedDestDir, VideoFileName: "Avatar.1080p.mkv", VideoFileId: destV2}
				_ = db.Db.Create([]*models.Media{m1, m2}).Error

				mf1 := &models.ScrapeMediaFile{
					SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
					ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
					Name: "Avatar", Year: 2009, TmdbId: 19995,
					SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
					Path: srcV1Dir, PathId: srcV1Dir,
					VideoFilename: "Avatar.4K.raw.mkv", VideoFileId: srcV1, VideoExt: ".mkv",
					NewVideoBaseName: "Avatar.4K",
					MediaId:          m1.ID, Media: m1,
				}
				mf2 := &models.ScrapeMediaFile{
					SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
					ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
					Name: "Avatar", Year: 2009, TmdbId: 19995,
					SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
					MediaId: m2.ID,
				}
				_ = db.Db.Create([]*models.ScrapeMediaFile{mf1, mf2}).Error

				sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie}
				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
				if err := impl.Rollback(mf1); err != nil {
					t.Fatalf("Rollback failed: %v", err)
				}

				assertEpisodeFileContent(t, destV2, "avatar-1080p-must-survive")
				assertEpisodeFileContent(t, sharedPoster, "shared-poster")
				if _, err := os.Stat(destV1); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("rolled-back movie dest video should be gone: err=%v", err)
				}
				if renameType == models.RenameTypeCopy {
					if _, err := os.Stat(destV1Nfo); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("rolled-back movie own NFO should be cleaned in Copy mode: err=%v", err)
					}
				}
			})
		}
	})

	t.Run("shared_category_dir_with_empty_folder_template_is_protected", func(t *testing.T) {
		setupRollbackTestDB(t)

		root := t.TempDir()
		srcRoot := filepath.Join(root, "src")
		destRoot := filepath.Join(root, "dest")
		catDir := filepath.Join(destRoot, "SciFi")
		for _, dir := range []string{srcRoot, catDir} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		movieDest := filepath.Join(catDir, "Avatar (2009).mkv")
		siblingDest := filepath.Join(catDir, "Dune (2021).mkv")
		_ = os.WriteFile(movieDest, []byte("avatar"), 0o600)
		_ = os.WriteFile(siblingDest, []byte("dune-must-survive"), 0o600)

		media := &models.Media{
			Name: "Avatar", Year: 2009, TmdbId: 19995, MediaType: models.MediaTypeMovie,
			Path: catDir, PathId: catDir,
			VideoFileName: "Avatar (2009).mkv", VideoFileId: movieDest,
		}
		_ = db.Db.Create(media).Error
		mf := &models.ScrapeMediaFile{
			SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
			ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
			EnableCategory: true, CategoryName: "SciFi",
			Name: "Avatar", Year: 2009, TmdbId: 19995,
			SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
			Path: srcRoot, PathId: srcRoot,
			VideoFilename: "Avatar.mkv", VideoExt: ".mkv",
			MediaId: media.ID, Media: media,
		}
		_ = db.Db.Create(mf).Error

		sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie}
		impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
		if err := impl.Rollback(mf); err != nil {
			t.Fatalf("Rollback in category dir failed: %v", err)
		}

		assertEpisodeFileContent(t, filepath.Join(srcRoot, "Avatar (2009) {tmdbid-19995}.mkv"), "avatar")
		assertEpisodeFileContent(t, siblingDest, "dune-must-survive")
		if info, err := os.Stat(catDir); err != nil || !info.IsDir() {
			t.Fatalf("category dir must never be deleted: err=%v", err)
		}
	})

	t.Run("isolated_movie_inside_category_subfolder_deletes_only_movie_dir", func(t *testing.T) {
		for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			t.Run(string(renameType), func(t *testing.T) {
				setupRollbackTestDB(t)

				root := t.TempDir()
				srcRoot := filepath.Join(root, "src")
				destRoot := filepath.Join(root, "dest")
				catDir := filepath.Join(destRoot, "SciFi")
				movieDir := filepath.Join(catDir, "Isolated Movie (2024)")
				for _, dir := range []string{srcRoot, movieDir} {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				destVideo := filepath.Join(movieDir, "Isolated Movie (2024).mkv")
				_ = os.WriteFile(destVideo, []byte("dest-isolated"), 0o600)
				_ = os.WriteFile(filepath.Join(movieDir, "poster.jpg"), []byte("poster"), 0o600)
				srcVideo := filepath.Join(srcRoot, "isolated.mkv")
				if renameType == models.RenameTypeCopy {
					_ = os.WriteFile(srcVideo, []byte("src-isolated"), 0o600)
				}

				media := &models.Media{
					Name: "Isolated Movie", Year: 2024, TmdbId: 77, MediaType: models.MediaTypeMovie,
					Path: movieDir, PathId: movieDir, VideoFileName: "Isolated Movie (2024).mkv", VideoFileId: destVideo,
				}
				_ = db.Db.Create(media).Error
				mf := &models.ScrapeMediaFile{
					SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
					ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
					EnableCategory: true, CategoryName: "SciFi",
					Name: "Isolated Movie", Year: 2024, TmdbId: 77,
					SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
					Path: srcRoot, PathId: srcRoot,
					VideoFilename: "isolated.mkv", VideoFileId: srcVideo, VideoExt: ".mkv",
					NewVideoBaseName: "Isolated Movie (2024)",
					MediaId:          media.ID, Media: media,
				}
				_ = db.Db.Create(mf).Error

				sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie}
				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
				if err := impl.Rollback(mf); err != nil {
					t.Fatalf("Rollback isolated movie failed: %v", err)
				}

				if _, err := os.Stat(movieDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("isolated dedicated movie folder should be deleted: err=%v", err)
				}
				if info, err := os.Stat(catDir); err != nil || !info.IsDir() {
					t.Fatalf("parent category dir must be preserved: err=%v", err)
				}
			})
		}
	})
}

func TestRollbackCloudPathsPOSIXProtectionAndUploadTargets(t *testing.T) {
	t.Run("cloud_direct_child_source_subdir_protected_on_windows", func(t *testing.T) {
		for _, sourceType := range []models.SourceType{models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
			for _, renameType := range []models.RenameType{models.RenameTypeCopy, models.RenameTypeMove} {
				for _, pathVariant := range []string{"/media/Incoming", `\media\Incoming`} {
					t.Run(string(sourceType)+"_"+string(renameType)+"_"+strings.ReplaceAll(pathVariant, `\`, "bs"), func(t *testing.T) {
						setupRollbackTestDB(t)

						pathID := "/media/Incoming"
						srcRootID := "/media"
						videoID := "/media/Incoming/Demo.mkv"
						destDir := "/dest/Demo (2024)"
						destDirID := destDir
						destVideoID := destDir + "/Demo (2024).mkv"
						if sourceType == models.SourceType115 {
							pathID = "cid-incoming"
							srcRootID = "cid-media"
							videoID = "cid-src-vid"
							destDirID = "cid-dest-movie"
							destVideoID = "cid-dest-vid"
						}

						media := &models.Media{
							Name: "Demo", Year: 2024, TmdbId: 55, MediaType: models.MediaTypeMovie,
							Path: destDir, PathId: destDirID,
							VideoFileName: "Demo (2024).mkv", VideoFileId: destVideoID,
						}
						_ = db.Db.Create(media).Error
						mf := &models.ScrapeMediaFile{
							SourceType: sourceType, MediaType: models.MediaTypeMovie,
							ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
							Name: "Demo", Year: 2024, TmdbId: 55,
							SourcePath: "/media", SourcePathId: srcRootID,
							DestPath: "/dest", DestPathId: "/dest",
							Path: pathVariant, PathId: pathID,
							VideoFilename: "Demo.mkv", VideoFileId: videoID, VideoExt: ".mkv",
							NewVideoBaseName: "Demo (2024)",
							MediaId:          media.ID, Media: media,
						}
						_ = db.Db.Create(mf).Error

						var mkDirCalled int
						stub := &rollbackStubRename{
							checkAndMkDirFn: func(destFullPath, _, _ string) (string, error) {
								mkDirCalled++
								return destFullPath, nil
							},
							existsAndRenameFn: func(fileId, _ string) (string, error) {
								if fileId == pathID {
									t.Errorf("shared direct-child source dir %q must NEVER be renamed on %s", fileId, sourceType)
								}
								return fileId, nil
							},
						}
						impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
						if err := impl.Rollback(mf); err != nil {
							t.Fatalf("Rollback failed: %v", err)
						}
						if mkDirCalled != 0 {
							t.Fatalf("direct child of cloud SourcePath must fall back to SourcePath without CheckAndMkDir, got %d calls", mkDirCalled)
						}
						if renameType == models.RenameTypeMove {
							if len(stub.moveCalls) != 1 || stub.moveCalls[0].PathId != srcRootID || stub.moveCalls[0].FileFullPath != "/media/Demo (2024).mkv" {
								t.Fatalf("MoveFiles should target cloud SourcePath POSIX path: got=%+v", stub.moveCalls)
							}
							if sourceType != models.SourceType115 {
								if len(stub.renameCalls) != 1 || stub.renameCalls[0][0] != "/media/Demo (2024).mkv" {
									t.Fatalf("Rename movedVideoID should be POSIX path: got=%+v", stub.renameCalls)
								}
							}
						}
					})
				}
			}
		}
	})

	t.Run("cloud_upload_tasks_use_posix_remote_full_path", func(t *testing.T) {
		setupRollbackTestDB(t)
		if err := db.Db.AutoMigrate(&models.DbUploadTask{}, &models.ScrapeStrmPath{}, &models.SyncPath{}); err != nil {
			t.Fatal(err)
		}

		tmpRoot := t.TempDir()
		movieTmp := filepath.Join(tmpRoot, "movie_1")
		tvTmp := filepath.Join(tmpRoot, "Show (2024)")
		seasonTmp := filepath.Join(tvTmp, "Season 1")
		for _, dir := range []string{movieTmp, seasonTmp} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		_ = os.WriteFile(filepath.Join(movieTmp, "Avatar (2009).nfo"), []byte("<movie/>"), 0o600)
		_ = os.WriteFile(filepath.Join(tvTmp, "tvshow.nfo"), []byte("<tvshow/>"), 0o600)
		_ = os.WriteFile(filepath.Join(seasonTmp, "season.nfo"), []byte("<season/>"), 0o600)
		_ = os.WriteFile(filepath.Join(seasonTmp, "Show - S01E01.nfo"), []byte("<episodedetails/>"), 0o600)

		spMovie := &models.ScrapePath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceTypeBaiduPan, AccountId: 1}
		movieMF := &models.ScrapeMediaFile{
			BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceTypeBaiduPan, MediaType: models.MediaTypeMovie,
			ScrapePathId: 1, DestPath: "/movies", NewPathName: "Avatar (2009)", NewPathId: "/movies/Avatar (2009)",
			NewVideoBaseName: "Avatar (2009)", ScrapeRootPath: tmpRoot,
		}
		movieImpl := &movieScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: spMovie, ctx: t.Context()}}
		if err := movieImpl.UploadMovieScrapeFile(movieMF); err != nil {
			t.Fatalf("UploadMovieScrapeFile failed: %v", err)
		}

		spTV := &models.ScrapePath{BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeBaiduPan, AccountId: 1}
		tvMF := &models.ScrapeMediaFile{
			BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeBaiduPan, MediaType: models.MediaTypeTvShow,
			ScrapePathId: 2, DestPath: "/tv", NewPathName: "Show (2024)", NewPathId: "/tv/Show (2024)",
			NewSeasonPathName: "Season 1", NewSeasonPathId: "/tv/Show (2024)/Season 1",
			SeasonNumber: 1, EpisodeNumber: 1, NewVideoBaseName: "Show - S01E01",
			ScrapeRootPath: tmpRoot,
		}
		tvImpl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: spTV, ctx: t.Context()}}
		if err := tvImpl.UploadTvshowScrapeFile(tvMF); err != nil {
			t.Fatalf("UploadTvshowScrapeFile failed: %v", err)
		}
		if err := tvImpl.UploadSeasonScrapeFile(tvMF); err != nil {
			t.Fatalf("UploadSeasonScrapeFile failed: %v", err)
		}
		if err := tvImpl.UploadEpisodeScrapeFile(tvMF); err != nil {
			t.Fatalf("UploadEpisodeScrapeFile failed: %v", err)
		}

		var tasks []models.DbUploadTask
		if err := db.Db.Find(&tasks).Error; err != nil {
			t.Fatal(err)
		}
		if len(tasks) < 4 {
			t.Fatalf("expected >=4 upload tasks, got %d", len(tasks))
		}
		gotPaths := map[string]bool{}
		for _, task := range tasks {
			if strings.Contains(task.RemoteFullPath, `\`) {
				t.Fatalf("cloud upload task RemoteFullPath contains backslash: %q", task.RemoteFullPath)
			}
			gotPaths[task.RemoteFullPath] = true
		}
		for _, want := range []string{
			"/movies/Avatar (2009)/Avatar (2009).nfo",
			"/tv/Show (2024)/tvshow.nfo",
			"/tv/Show (2024)/Season 1/season.nfo",
			"/tv/Show (2024)/Season 1/Show - S01E01.nfo",
		} {
			if !gotPaths[want] {
				t.Fatalf("missing expected POSIX upload path %q in %+v", want, gotPaths)
			}
		}
	})

	t.Run("cloud_tvshow_season_episode_rollback_uses_posix_ids", func(t *testing.T) {
		setupRollbackTestDB(t)

		m := &models.Media{Name: "Show", Year: 2024, TmdbId: 88, MediaType: models.MediaTypeTvShow, Path: "/dest/Show", PathId: "/dest/Show", Status: models.MediaStatusRenamed}
		_ = db.Db.Create(m).Error
		s := &models.MediaSeason{MediaId: m.ID, SeasonNumber: 1, Path: "/dest/Show/Season 1", PathId: "/dest/Show/Season 1", Status: models.MediaStatusRenamed}
		_ = db.Db.Create(s).Error
		ep := &models.MediaEpisode{MediaId: m.ID, MediaSeasonId: s.ID, SeasonNumber: 1, EpisodeNumber: 1, VideoFileName: "Show - S01E01.mkv", VideoFileId: "", Status: models.MediaStatusRenamed}
		_ = db.Db.Create(ep).Error
		mf := &models.ScrapeMediaFile{
			ScrapePathId: 1, SourceType: models.SourceTypeOpenList, MediaType: models.MediaTypeTvShow,
			ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeCopy,
			Name: "Corrected Show", Year: 2024, TmdbId: 88, BatchNo: "b-posix",
			SeasonNumber: 1, EpisodeNumber: 1,
			SourcePath: "/src", SourcePathId: "/src", DestPath: "/dest", DestPathId: "/dest",
			TvshowPath: "/src/OldShow", TvshowPathId: "/src/OldShow",
			Path: "/src/OldShow/Season 1", PathId: "/src/OldShow/Season 1",
			NewPathName: "Show", NewSeasonPathName: "Season 1",
			VideoFilename: "raw.s01e01.mkv", VideoFileId: "/src/OldShow/Season 1/raw.s01e01.mkv",
			VideoExt: ".mkv", NewVideoBaseName: "Show - S01E01",
			MediaId: m.ID, MediaSeasonId: s.ID, MediaEpisodeId: ep.ID,
			Media: m, MediaSeason: s, MediaEpisode: ep,
		}
		_ = db.Db.Create(mf).Error

		stub := &rollbackStubRename{
			existsAndRenameFn: func(fileId, newName string) (string, error) {
				if strings.Contains(fileId, `\`) {
					t.Errorf("ExistsAndRename received backslash in cloud ID: %q", fileId)
				}
				if strings.HasSuffix(fileId, "OldShow") {
					return "/src/" + newName, nil
				}
				if strings.HasSuffix(fileId, "Season 1") {
					return "/src/Corrected Show (2024) {tmdbid-88}/Season 1", nil
				}
				// Force fallback MoveFiles path for video to test destVideoID & movedVideoID POSIX joining!
				return "", nil
			},
			moveFilesFn: func(f models.MoveNewFileToSourceFile) error {
				if strings.Contains(f.FileId, `\`) || strings.Contains(f.FileFullPath, `\`) || strings.Contains(f.PathId, `\`) {
					t.Errorf("MoveFiles received backslash in cloud paths: %+v", f)
				}
				return nil
			},
			renameFn: func(fileId, _ string) error {
				if strings.Contains(fileId, `\`) {
					t.Errorf("Rename received backslash in cloud ID: %q", fileId)
				}
				return nil
			},
		}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
		if err := impl.Rollback(mf); err != nil {
			t.Fatalf("cloud TV Rollback failed: %v", err)
		}
		if len(stub.moveCalls) != 1 || stub.moveCalls[0].FileId != "/dest/Show/Season 1/Show - S01E01.mkv" {
			t.Fatalf("unexpected fallback destVideoID: %+v", stub.moveCalls)
		}
		if len(stub.renameCalls) != 1 || stub.renameCalls[0] != [2]string{"/src/Corrected Show (2024) {tmdbid-88}/Season 1/Show - S01E01.mkv", "Corrected Show - S01E01.mkv"} {
			t.Fatalf("unexpected movedVideoID: %+v", stub.renameCalls)
		}
	})

	t.Run("rollback_season_passes_normalized_parent_path_to_check_and_mkdir", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			tvshowPath     string
			seasonPath     string
			wantParentPath string
			wantNewPath    string
		}{
			{
				name:           "unrooted_115_tvshow_path",
				tvshowPath:     "media/tv/Show",
				seasonPath:     "media/tv/Show/Season 1",
				wantParentPath: "/media/tv/Show",
				wantNewPath:    "/media/tv/Show/Season 1",
			},
			{
				name:           "empty_tvshow_path_falls_back_to_parent_dir",
				tvshowPath:     "",
				seasonPath:     "/media/tv/Show/Season 2",
				wantParentPath: "/media/tv/Show",
				wantNewPath:    "/media/tv/Show/Season 2",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setupRollbackTestDB(t)
				season := &models.MediaSeason{MediaId: 1, SeasonNumber: 1, Status: models.MediaStatusRenamed}
				_ = db.Db.Create(season).Error
				mf := &models.ScrapeMediaFile{
					ScrapePathId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeTvShow,
					ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
					Name: "Show", BatchNo: "b-season", SeasonNumber: 1,
					TvshowPath: tc.tvshowPath, TvshowPathId: "cid-show",
					Path: tc.seasonPath, PathId: "cid-season",
					MediaSeasonId: season.ID, MediaSeason: season,
				}
				_ = db.Db.Create(mf).Error

				var gotDest, gotRoot, gotRootID string
				stub := &rollbackStubRename{
					checkAndMkDirFn: func(destFullPath, rootPath, rootPathId string) (string, error) {
						gotDest, gotRoot, gotRootID = destFullPath, rootPath, rootPathId
						return "cid-new-season", nil
					},
				}
				impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
				if err := impl.RollbackTvShowSeason(mf); err != nil {
					t.Fatalf("RollbackTvShowSeason failed: %v", err)
				}
				if gotDest != tc.wantNewPath || gotRoot != tc.wantParentPath || gotRootID != "cid-show" {
					t.Fatalf("CheckAndMkDir args = (%q, %q, %q), want (%q, %q, %q)", gotDest, gotRoot, gotRootID, tc.wantNewPath, tc.wantParentPath, "cid-show")
				}
			})
		}
	})

	t.Run("has_other_dest_dir_ref_handles_missing_table_and_null_source_type", func(t *testing.T) {
		setupTemporarySyncRecordTestDB(t)
		// Table scrape_media_files intentionally not migrated yet.
		hasRef, err := hasOtherRollbackDestDirRef(&models.ScrapeMediaFile{SourceType: models.SourceTypeLocal}, "/dest/Show", "/dest/Show")
		if err != nil || hasRef {
			t.Fatalf("missing table should return (false, nil), got (%v, %v)", hasRef, err)
		}

		setupRollbackTestDB(t)
		m := &models.Media{Name: "Show", MediaType: models.MediaTypeMovie, Path: "/dest/Show", PathId: "/dest/Show"}
		_ = db.Db.Create(m).Error
		if err := db.Db.Exec("INSERT INTO scrape_media_files (media_id, source_type) VALUES (?, NULL)", m.ID).Error; err != nil {
			t.Fatal(err)
		}
		hasRef, err = hasOtherRollbackDestDirRef(&models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 999}, SourceType: models.SourceTypeOpenList}, "/dest/Show", "/dest/Show")
		if err != nil || !hasRef {
			t.Fatalf("NULL source_type row referencing same dest dir must be detected: hasRef=%v err=%v", hasRef, err)
		}
	})
}

func TestRollbackSubtitleTargetNamePreservesLanguageSuffixes(t *testing.T) {
	cases := []struct {
		name             string
		subFileName      string
		oldBaseName      string
		newVideoBaseName string
		targetBaseName   string
		want             string
	}{
		{
			name:             "renamed_dest_sub_zh_srt",
			subFileName:      "Movie (2024).zh.srt",
			oldBaseName:      "Movie",
			newVideoBaseName: "Movie (2024)",
			targetBaseName:   "Movie (2024) {tmdbid-1}",
			want:             "Movie (2024) {tmdbid-1}.zh.srt",
		},
		{
			name:             "renamed_dest_sub_en_srt",
			subFileName:      "Movie (2024).en.srt",
			oldBaseName:      "Movie",
			newVideoBaseName: "Movie (2024)",
			targetBaseName:   "Movie (2024) {tmdbid-1}",
			want:             "Movie (2024) {tmdbid-1}.en.srt",
		},
		{
			name:             "renamed_dest_sub_chs_ass",
			subFileName:      "Movie (2024).chs.ass",
			oldBaseName:      "Movie",
			newVideoBaseName: "Movie (2024)",
			targetBaseName:   "Movie (2024) {tmdbid-1}",
			want:             "Movie (2024) {tmdbid-1}.chs.ass",
		},
		{
			name:             "copy_orig_sub_longer_old_prefix",
			subFileName:      "Movie (2024) 1080p.zh.srt",
			oldBaseName:      "Movie (2024) 1080p",
			newVideoBaseName: "Movie (2024)",
			targetBaseName:   "Movie (2024) {tmdbid-1}",
			want:             "Movie (2024) {tmdbid-1}.zh.srt",
		},
		{
			name:             "plain_ext_subtitle",
			subFileName:      "Movie (2024).srt",
			oldBaseName:      "Movie",
			newVideoBaseName: "Movie (2024)",
			targetBaseName:   "Movie (2024) {tmdbid-1}",
			want:             "Movie (2024) {tmdbid-1}.srt",
		},
		{
			name:             "unmatched_prefix_falls_back_to_ext",
			subFileName:      "unrelated.zh.srt",
			oldBaseName:      "Movie",
			newVideoBaseName: "Movie (2024)",
			targetBaseName:   "Movie (2024) {tmdbid-1}",
			want:             "Movie (2024) {tmdbid-1}.srt",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rollbackSubtitleTargetName(tc.subFileName, tc.oldBaseName, tc.newVideoBaseName, tc.targetBaseName)
			if got != tc.want {
				t.Fatalf("rollbackSubtitleTargetName(%q, %q, %q, %q) = %q, want %q",
					tc.subFileName, tc.oldBaseName, tc.newVideoBaseName, tc.targetBaseName, got, tc.want)
			}
		})
	}
}

func TestRollbackMultiLanguageSubtitlesPreservesTagsWithoutCollision(t *testing.T) {
	t.Run("movie_local_move_and_copy_preserve_all_language_tags", func(t *testing.T) {
		for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			t.Run(string(renameType), func(t *testing.T) {
				setupRollbackTestDB(t)

				root := t.TempDir()
				srcRoot := filepath.Join(root, "src")
				destRoot := filepath.Join(root, "dest")
				destDir := filepath.Join(destRoot, "Movie (2024)")
				for _, dir := range []string{srcRoot, destDir} {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				destVideo := filepath.Join(destDir, "Movie (2024).mkv")
				destZh := filepath.Join(destDir, "Movie (2024).zh.srt")
				destEn := filepath.Join(destDir, "Movie (2024).en.srt")
				destAss := filepath.Join(destDir, "Movie (2024).chs.ass")
				for p, body := range map[string]string{
					destVideo: "movie-video",
					destZh:    "sub-zh",
					destEn:    "sub-en",
					destAss:   "sub-ass",
				} {
					if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				srcVideo := filepath.Join(srcRoot, "raw_movie.mkv")
				srcZh := filepath.Join(srcRoot, "raw_movie.zh.srt")
				srcEn := filepath.Join(srcRoot, "raw_movie.en.srt")
				srcAss := filepath.Join(srcRoot, "raw_movie.chs.ass")
				if renameType == models.RenameTypeCopy {
					for p, body := range map[string]string{
						srcVideo: "movie-video",
						srcZh:    "sub-zh",
						srcEn:    "sub-en",
						srcAss:   "sub-ass",
					} {
						if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}

				destSubs := []*models.MediaMetaFiles{
					{FileName: "Movie (2024).zh.srt", FileId: destZh},
					{FileName: "Movie (2024).en.srt", FileId: destEn},
					{FileName: "Movie (2024).chs.ass", FileId: destAss},
				}
				origSubs := []*models.MediaMetaFiles{
					{FileName: "raw_movie.zh.srt", FileId: srcZh},
					{FileName: "raw_movie.en.srt", FileId: srcEn},
					{FileName: "raw_movie.chs.ass", FileId: srcAss},
				}
				media := &models.Media{
					Name: "Movie", Year: 2024, TmdbId: 1, MediaType: models.MediaTypeMovie,
					Path: destDir, PathId: destDir, VideoFileName: "Movie (2024).mkv", VideoFileId: destVideo,
					SubtitleFiles: destSubs, SubtitleFileJson: helpers.JsonString(destSubs),
				}
				_ = db.Db.Create(media).Error
				mf := &models.ScrapeMediaFile{
					SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
					ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
					Name: "Movie", Year: 2024, TmdbId: 1,
					SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
					Path: srcRoot, PathId: srcRoot,
					VideoFilename: "raw_movie.mkv", VideoFileId: srcVideo, VideoExt: ".mkv",
					NewVideoBaseName: "Movie (2024)",
					MediaFiles:       models.MediaFiles{SubtitleFiles: origSubs, SubtitleFileJson: helpers.JsonString(origSubs)},
					MediaId:          media.ID, Media: media,
				}
				_ = db.Db.Create(mf).Error

				sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie}
				impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
				if err := impl.Rollback(mf); err != nil {
					t.Fatalf("multi-subtitle local movie rollback failed: %v", err)
				}

				assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.mkv"), "movie-video")
				assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.zh.srt"), "sub-zh")
				assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.en.srt"), "sub-en")
				assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.chs.ass"), "sub-ass")
			})
		}

		t.Run("scrape_only_preserves_language_tags", func(t *testing.T) {
			setupRollbackTestDB(t)
			root := t.TempDir()
			srcRoot := filepath.Join(root, "Movies")
			if err := os.MkdirAll(srcRoot, 0o755); err != nil {
				t.Fatal(err)
			}
			vPath := filepath.Join(srcRoot, "Movie.mkv")
			zhPath := filepath.Join(srcRoot, "Movie.zh.srt")
			enPath := filepath.Join(srcRoot, "Movie.en.srt")
			assPath := filepath.Join(srcRoot, "Movie.chs.ass")
			for p, body := range map[string]string{vPath: "v", zhPath: "zh", enPath: "en", assPath: "ass"} {
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			subs := []*models.MediaMetaFiles{
				{FileName: "Movie.zh.srt", FileId: zhPath},
				{FileName: "Movie.en.srt", FileId: enPath},
				{FileName: "Movie.chs.ass", FileId: assPath},
			}
			media := &models.Media{
				Name: "Movie", Year: 2024, TmdbId: 1, MediaType: models.MediaTypeMovie,
				Path: srcRoot, PathId: srcRoot, VideoFileName: "Movie.mkv", VideoFileId: vPath,
				SubtitleFiles: subs, SubtitleFileJson: helpers.JsonString(subs),
			}
			_ = db.Db.Create(media).Error
			mf := &models.ScrapeMediaFile{
				SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
				ScrapeType: models.ScrapeTypeOnly, RenameType: models.RenameTypeSame,
				Name: "Movie", Year: 2024, TmdbId: 1,
				SourcePath: srcRoot, SourcePathId: srcRoot, Path: srcRoot, PathId: srcRoot,
				VideoFilename: "Movie.mkv", VideoExt: ".mkv", NewVideoBaseName: "Movie",
				MediaId: media.ID, Media: media,
			}
			_ = db.Db.Create(mf).Error

			sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie}
			impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
			if err := impl.Rollback(mf); err != nil {
				t.Fatalf("ScrapeTypeOnly multi-subtitle rollback failed: %v", err)
			}
			assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.mkv"), "v")
			assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.zh.srt"), "zh")
			assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.en.srt"), "en")
			assertEpisodeFileContent(t, filepath.Join(srcRoot, "Movie (2024) {tmdbid-1}.chs.ass"), "ass")
		})
	})

	t.Run("movie_and_episode_cloud_rejects_duplicate_target_names", func(t *testing.T) {
		t.Run("movie_openlist_move", func(t *testing.T) {
			setupRollbackTestDB(t)
			destSubs := []*models.MediaMetaFiles{
				{FileName: "Movie (2024).zh.srt", FileId: "/dest/Movie (2024)/Movie (2024).zh.srt"},
				{FileName: "Movie (2024).en.srt", FileId: "/dest/Movie (2024)/Movie (2024).en.srt"},
				{FileName: "Movie (2024).chs.ass", FileId: "/dest/Movie (2024)/Movie (2024).chs.ass"},
			}
			media := &models.Media{
				Name: "Movie", Year: 2024, TmdbId: 1, MediaType: models.MediaTypeMovie,
				Path: "/dest/Movie (2024)", PathId: "/dest/Movie (2024)",
				VideoFileName: "Movie (2024).mkv", VideoFileId: "/dest/Movie (2024)/Movie (2024).mkv",
				SubtitleFiles: destSubs, SubtitleFileJson: helpers.JsonString(destSubs),
			}
			_ = db.Db.Create(media).Error
			mf := &models.ScrapeMediaFile{
				SourceType: models.SourceTypeOpenList, MediaType: models.MediaTypeMovie,
				ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
				Name: "Movie", Year: 2024, TmdbId: 1,
				SourcePath: "/src", SourcePathId: "/src", DestPath: "/dest", DestPathId: "/dest",
				Path: "/src", PathId: "/src",
				VideoFilename: "raw.mkv", VideoExt: ".mkv", NewVideoBaseName: "Movie (2024)",
				MediaId: media.ID, Media: media,
			}
			_ = db.Db.Create(mf).Error

			seenTargets := map[string]bool{}
			stub := &rollbackStubRename{
				renameFn: func(_, newName string) error {
					if seenTargets[newName] {
						return errors.New("duplicate filename collision: " + newName)
					}
					seenTargets[newName] = true
					return nil
				},
			}
			impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
			if err := impl.Rollback(mf); err != nil {
				t.Fatalf("cloud movie multi-subtitle rollback failed: %v", err)
			}
			for _, want := range []string{
				"Movie (2024) {tmdbid-1}.zh.srt",
				"Movie (2024) {tmdbid-1}.en.srt",
				"Movie (2024) {tmdbid-1}.chs.ass",
				"Movie (2024) {tmdbid-1}.mkv",
			} {
				if !seenTargets[want] {
					t.Fatalf("missing expected renamed target %q in %+v", want, seenTargets)
				}
			}
		})

		t.Run("episode_local_and_cloud_preserve_language_tags", func(t *testing.T) {
			setupRollbackTestDB(t)
			destSubs := []*models.MediaMetaFiles{
				{FileName: "Show - S01E01.zh.srt", FileId: "/dest/Show/Season 1/Show - S01E01.zh.srt"},
				{FileName: "Show - S01E01.en.srt", FileId: "/dest/Show/Season 1/Show - S01E01.en.srt"},
				{FileName: "Show - S01E01.chs.ass", FileId: "/dest/Show/Season 1/Show - S01E01.chs.ass"},
			}
			m := &models.Media{Name: "Show", MediaType: models.MediaTypeTvShow, Path: "/dest/Show", PathId: "/dest/Show"}
			_ = db.Db.Create(m).Error
			s := &models.MediaSeason{MediaId: m.ID, SeasonNumber: 1, Path: "/dest/Show/Season 1", PathId: "/dest/Show/Season 1"}
			_ = db.Db.Create(s).Error
			ep := &models.MediaEpisode{
				MediaId: m.ID, MediaSeasonId: s.ID, SeasonNumber: 1, EpisodeNumber: 1,
				VideoFileName: "Show - S01E01.mkv", VideoFileId: "/dest/Show/Season 1/Show - S01E01.mkv",
				SubtitleFiles: destSubs, SubtitleFileJson: helpers.JsonString(destSubs),
			}
			_ = db.Db.Create(ep).Error
			mf := &models.ScrapeMediaFile{
				SourceType: models.SourceTypeBaiduPan, MediaType: models.MediaTypeTvShow,
				ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
				Name: "Correct Show", SeasonNumber: 1, EpisodeNumber: 1,
				SourcePath: "/src", SourcePathId: "/src", DestPath: "/dest", DestPathId: "/dest",
				TvshowPath: "/src/Show", TvshowPathId: "/src/Show", Path: "/src/Show/Season 1", PathId: "/src/Show/Season 1",
				VideoFilename: "raw.s01e01.mkv", VideoExt: ".mkv", NewVideoBaseName: "Show - S01E01",
				MediaId: m.ID, MediaSeasonId: s.ID, MediaEpisodeId: ep.ID,
				Media: m, MediaSeason: s, MediaEpisode: ep,
			}
			_ = db.Db.Create(mf).Error

			seenTargets := map[string]bool{}
			stub := &rollbackStubRename{
				renameFn: func(_, newName string) error {
					if seenTargets[newName] {
						return errors.New("duplicate filename collision: " + newName)
					}
					seenTargets[newName] = true
					return nil
				},
			}
			impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{ctx: t.Context(), renameImpl: stub}}
			if err := impl.RollbackEpisode(mf); err != nil {
				t.Fatalf("cloud episode multi-subtitle rollback failed: %v", err)
			}
			for _, want := range []string{
				"Correct Show - S01E01.zh.srt",
				"Correct Show - S01E01.en.srt",
				"Correct Show - S01E01.chs.ass",
				"Correct Show - S01E01.mkv",
			} {
				if !seenTargets[want] {
					t.Fatalf("missing expected renamed episode target %q in %+v", want, seenTargets)
				}
			}
		})

		t.Run("episode_local_move_and_copy_preserve_all_language_tags", func(t *testing.T) {
			for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
				t.Run(string(renameType), func(t *testing.T) {
					setupRollbackTestDB(t)

					root := t.TempDir()
					srcRoot := filepath.Join(root, "src")
					srcSeason := filepath.Join(srcRoot, "OldShow", "Season 1")
					destRoot := filepath.Join(root, "dest")
					destShow := filepath.Join(destRoot, "Show")
					destSeason := filepath.Join(destShow, "Season 1")
					for _, dir := range []string{srcSeason, destSeason} {
						if err := os.MkdirAll(dir, 0o755); err != nil {
							t.Fatal(err)
						}
					}
					destVid := filepath.Join(destSeason, "Show - S01E01.mkv")
					destZh := filepath.Join(destSeason, "Show - S01E01.zh.srt")
					destEn := filepath.Join(destSeason, "Show - S01E01.en.srt")
					destAss := filepath.Join(destSeason, "Show - S01E01.chs.ass")
					for p, body := range map[string]string{destVid: "ep-v", destZh: "ep-zh", destEn: "ep-en", destAss: "ep-ass"} {
						if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					srcVid := filepath.Join(srcSeason, "raw.s01e01.mkv")
					srcZh := filepath.Join(srcSeason, "raw.s01e01.zh.srt")
					srcEn := filepath.Join(srcSeason, "raw.s01e01.en.srt")
					srcAss := filepath.Join(srcSeason, "raw.s01e01.chs.ass")
					if renameType == models.RenameTypeCopy {
						for p, body := range map[string]string{srcVid: "ep-v", srcZh: "ep-zh", srcEn: "ep-en", srcAss: "ep-ass"} {
							if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
								t.Fatal(err)
							}
						}
					}

					destSubs := []*models.MediaMetaFiles{
						{FileName: "Show - S01E01.zh.srt", FileId: destZh},
						{FileName: "Show - S01E01.en.srt", FileId: destEn},
						{FileName: "Show - S01E01.chs.ass", FileId: destAss},
					}
					origSubs := []*models.MediaMetaFiles{
						{FileName: "raw.s01e01.zh.srt", FileId: srcZh},
						{FileName: "raw.s01e01.en.srt", FileId: srcEn},
						{FileName: "raw.s01e01.chs.ass", FileId: srcAss},
					}
					m := &models.Media{Name: "Show", MediaType: models.MediaTypeTvShow, Path: destShow, PathId: destShow}
					_ = db.Db.Create(m).Error
					s := &models.MediaSeason{MediaId: m.ID, SeasonNumber: 1, Path: destSeason, PathId: destSeason}
					_ = db.Db.Create(s).Error
					ep := &models.MediaEpisode{
						MediaId: m.ID, MediaSeasonId: s.ID, SeasonNumber: 1, EpisodeNumber: 1,
						VideoFileName: "Show - S01E01.mkv", VideoFileId: destVid,
						SubtitleFiles: destSubs, SubtitleFileJson: helpers.JsonString(destSubs),
					}
					_ = db.Db.Create(ep).Error
					mf := &models.ScrapeMediaFile{
						SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow,
						ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: renameType,
						Name: "Correct Show", SeasonNumber: 1, EpisodeNumber: 1,
						SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
						TvshowPath: filepath.Dir(srcSeason), TvshowPathId: filepath.Dir(srcSeason),
						Path: srcSeason, PathId: srcSeason,
						VideoFilename: "raw.s01e01.mkv", VideoFileId: srcVid, VideoExt: ".mkv",
						NewVideoBaseName: "Show - S01E01",
						MediaFiles:       models.MediaFiles{SubtitleFiles: origSubs, SubtitleFileJson: helpers.JsonString(origSubs)},
						MediaId:          m.ID, MediaSeasonId: s.ID, MediaEpisodeId: ep.ID,
						Media: m, MediaSeason: s, MediaEpisode: ep,
					}
					_ = db.Db.Create(mf).Error

					sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
					impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp)}}
					if err := impl.RollbackEpisode(mf); err != nil {
						t.Fatalf("local episode multi-subtitle rollback failed: %v", err)
					}
					assertEpisodeFileContent(t, filepath.Join(srcSeason, "Correct Show - S01E01.mkv"), "ep-v")
					assertEpisodeFileContent(t, filepath.Join(srcSeason, "Correct Show - S01E01.zh.srt"), "ep-zh")
					assertEpisodeFileContent(t, filepath.Join(srcSeason, "Correct Show - S01E01.en.srt"), "ep-en")
					assertEpisodeFileContent(t, filepath.Join(srcSeason, "Correct Show - S01E01.chs.ass"), "ep-ass")
				})
			}
		})
	})
}

type rollbackSQLTraceLogger struct {
	mu      sync.Mutex
	queries []string
}

func (l *rollbackSQLTraceLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }
func (l *rollbackSQLTraceLogger) Info(context.Context, string, ...any)             {}
func (l *rollbackSQLTraceLogger) Warn(context.Context, string, ...any)             {}
func (l *rollbackSQLTraceLogger) Error(context.Context, string, ...any)            {}
func (l *rollbackSQLTraceLogger) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	if fc == nil {
		return
	}
	sqlStr, _ := fc()
	l.mu.Lock()
	l.queries = append(l.queries, sqlStr)
	l.mu.Unlock()
}

func (l *rollbackSQLTraceLogger) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.queries))
	copy(out, l.queries)
	return out
}

func (l *rollbackSQLTraceLogger) reset() {
	l.mu.Lock()
	l.queries = nil
	l.mu.Unlock()
}

func TestHasOtherRollbackDestDirRefSQLPushdownAndEdgeCases(t *testing.T) {
	t.Run("zero_catalog_queries_and_early_exit_on_first_matching_query", func(t *testing.T) {
		setupRollbackTestDB(t)

		m := &models.Media{
			Name:      "Shared Show",
			MediaType: models.MediaTypeTvShow,
			Path:      "/dest/Shared Show",
			PathId:    "/dest/Shared Show",
		}
		if err := db.Db.Create(m).Error; err != nil {
			t.Fatal(err)
		}
		mf := &models.ScrapeMediaFile{
			SourceType: models.SourceTypeOpenList,
			MediaType:  models.MediaTypeTvShow,
			MediaId:    m.ID,
			NewPathId:  "/dest/Shared Show",
		}
		if err := db.Db.Create(mf).Error; err != nil {
			t.Fatal(err)
		}

		tracer := &rollbackSQLTraceLogger{}
		prevLogger := db.Db.Logger
		db.Db.Logger = tracer
		t.Cleanup(func() { db.Db.Logger = prevLogger })

		// Query 1 matches -> must return true in 1 SQL query with 0 catalog checks.
		hasRef, err := hasOtherRollbackDestDirRef(&models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 9999}, SourceType: models.SourceTypeOpenList}, "/dest/Shared Show", "/dest/Shared Show")
		if err != nil || !hasRef {
			t.Fatalf("expected (true, nil), got (%v, %v)", hasRef, err)
		}
		queries := tracer.snapshot()
		if len(queries) != 1 {
			t.Fatalf("expected early exit after 1 SQL query on media hit, got %d: %v", len(queries), queries)
		}
		for _, q := range queries {
			lower := strings.ToLower(q)
			if strings.Contains(lower, "sqlite_master") || strings.Contains(lower, "information_schema") {
				t.Fatalf("hot path must not execute catalog HasTable queries: %s", q)
			}
		}

		// No match -> executes 3 targeted queries and 0 catalog queries.
		tracer.reset()
		hasRef, err = hasOtherRollbackDestDirRef(&models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 9999}, SourceType: models.SourceTypeOpenList}, "/dest/Isolated Show", "/dest/Isolated Show")
		if err != nil || hasRef {
			t.Fatalf("expected (false, nil), got (%v, %v)", hasRef, err)
		}
		queries = tracer.snapshot()
		if len(queries) != 3 {
			t.Fatalf("expected 3 targeted SQL queries on miss, got %d: %v", len(queries), queries)
		}
		for _, q := range queries {
			lower := strings.ToLower(q)
			if strings.Contains(lower, "sqlite_master") || strings.Contains(lower, "information_schema") {
				t.Fatalf("miss path must not execute catalog HasTable queries: %s", q)
			}
		}
	})

	t.Run("matches_descendants_slash_variants_like_metachars_and_115_cids", func(t *testing.T) {
		setupRollbackTestDB(t)

		// 1. Cloud descendant in media_seasons with Windows backslashes + SQL LIKE metachars (% _ !).
		mSpecial := &models.Media{Name: "100%_!Show", MediaType: models.MediaTypeTvShow, Path: "/other/unrelated", PathId: "/other/unrelated"}
		_ = db.Db.Create(mSpecial).Error
		sSpecial := &models.MediaSeason{MediaId: mSpecial.ID, SeasonNumber: 1, Path: `\dest\100%_!Show\Season 1`, PathId: `\dest\100%_!Show\Season 1`}
		_ = db.Db.Create(sSpecial).Error
		mfSpecial := &models.ScrapeMediaFile{SourceType: models.SourceTypeOpenList, MediaId: mSpecial.ID, MediaSeasonId: sSpecial.ID}
		_ = db.Db.Create(mfSpecial).Error

		// 2. Unrooted cloud path in media.
		mUnrooted := &models.Media{Name: "Unrooted", MediaType: models.MediaTypeMovie, Path: "dest/Unrooted Movie/", PathId: "dest/Unrooted Movie/"}
		_ = db.Db.Create(mUnrooted).Error
		mfUnrooted := &models.ScrapeMediaFile{SourceType: models.SourceTypeBaiduPan, MediaId: mUnrooted.ID}
		_ = db.Db.Create(mfUnrooted).Error

		// 3. 115 CID match only in scrape_media_files.new_season_path_id.
		mf115 := &models.ScrapeMediaFile{SourceType: models.SourceType115, NewPathId: "cid-show-1", NewSeasonPathId: "cid-season-99"}
		_ = db.Db.Create(mf115).Error

		// 4. Sibling dir with matching prefix that must NOT match "/dest/Show".
		mSibling := &models.Media{Name: "Show 2", MediaType: models.MediaTypeMovie, Path: "/dest/Show 2", PathId: "/dest/Show 2"}
		_ = db.Db.Create(mSibling).Error
		mfSibling := &models.ScrapeMediaFile{SourceType: models.SourceTypeOpenList, MediaId: mSibling.ID}
		_ = db.Db.Create(mfSibling).Error

		// 5. Local path with non-ASCII uppercase letter (É) to verify SQLite qms_windows_path_key_v2 Unicode folding.
		localRoot := t.TempDir()
		unicodeDir := filepath.Join(localRoot, "Été (2024)")
		unicodeSeason := filepath.Join(unicodeDir, "Season 1")
		mUnicode := &models.Media{Name: "Été", MediaType: models.MediaTypeTvShow, Path: unicodeSeason, PathId: unicodeSeason}
		_ = db.Db.Create(mUnicode).Error
		mfUnicode := &models.ScrapeMediaFile{SourceType: models.SourceTypeLocal, MediaId: mUnicode.ID}
		_ = db.Db.Create(mfUnicode).Error

		// 6. Single-segment backslash descendant (cloud: "Show\Season 1" vs "/Show"; local: "LocalShow\Season 1" vs "LocalShow").
		mSingleCloud := &models.Media{Name: "SingleCloud", MediaType: models.MediaTypeTvShow, Path: `SingleShow\Season 1`, PathId: `SingleShow\Season 1`}
		_ = db.Db.Create(mSingleCloud).Error
		_ = db.Db.Create(&models.ScrapeMediaFile{SourceType: models.SourceTypeOpenList, MediaId: mSingleCloud.ID}).Error

		// 7. Mixed slash/backslash separators in cloud DB paths.
		mMixedCloud1 := &models.Media{Name: "MixedCloud1", MediaType: models.MediaTypeTvShow, Path: `/dest/MixedShow\Season 1`, PathId: `/dest/MixedShow\Season 1`}
		_ = db.Db.Create(mMixedCloud1).Error
		_ = db.Db.Create(&models.ScrapeMediaFile{SourceType: models.SourceTypeOpenList, MediaId: mMixedCloud1.ID}).Error

		mMixedCloud2 := &models.Media{Name: "MixedCloud2", MediaType: models.MediaTypeTvShow, Path: `\dest/MixedShow2/Season 1`, PathId: `\dest/MixedShow2/Season 1`}
		_ = db.Db.Create(mMixedCloud2).Error
		_ = db.Db.Create(&models.ScrapeMediaFile{SourceType: models.SourceTypeBaiduPan, MediaId: mMixedCloud2.ID}).Error

		// 8. Windows-specific local edge cases: single-segment backslash, mixed separators, and lowercase Unicode target.
		mixedLocalDir := filepath.Join(localRoot, "MixedLocal")
		mixedLocalSeason := mixedLocalDir + "/Season 1"
		mMixedLocal := &models.Media{Name: "MixedLocal", MediaType: models.MediaTypeTvShow, Path: mixedLocalSeason, PathId: mixedLocalSeason}
		_ = db.Db.Create(mMixedLocal).Error
		_ = db.Db.Create(&models.ScrapeMediaFile{SourceType: models.SourceTypeLocal, MediaId: mMixedLocal.ID}).Error

		if runtime.GOOS == "windows" {
			mSingleLocal := &models.Media{Name: "SingleLocal", MediaType: models.MediaTypeTvShow, Path: `Show\Season 1`, PathId: `Show\Season 1`}
			_ = db.Db.Create(mSingleLocal).Error
			_ = db.Db.Create(&models.ScrapeMediaFile{SourceType: models.SourceTypeLocal, MediaId: mSingleLocal.ID}).Error

			mWinMixed := &models.Media{Name: "WinMixed", MediaType: models.MediaTypeTvShow, Path: `C:\dest\Show/Season 1`, PathId: `C:\dest\Show/Season 1`}
			_ = db.Db.Create(mWinMixed).Error
			_ = db.Db.Create(&models.ScrapeMediaFile{SourceType: models.SourceTypeLocal, MediaId: mWinMixed.ID}).Error

			mWinUnicode := &models.Media{Name: "WinUnicode", MediaType: models.MediaTypeTvShow, Path: `C:\dest\Été (2024)\Season 1`, PathId: `C:\dest\Été (2024)\Season 1`}
			_ = db.Db.Create(mWinUnicode).Error
			_ = db.Db.Create(&models.ScrapeMediaFile{SourceType: models.SourceTypeLocal, MediaId: mWinUnicode.ID}).Error
		}

		selfOther := func(st models.SourceType) *models.ScrapeMediaFile {
			return &models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 99999}, SourceType: st}
		}

		// Descendant + LIKE metacharacters + backslash normalization.
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeOpenList), "/dest/100%_!Show", "/dest/100%_!Show"); err != nil || !hasRef {
			t.Fatalf("expected descendant with LIKE metachars and backslashes to match: hasRef=%v err=%v", hasRef, err)
		}
		// Ensure LIKE metacharacters were properly escaped (100XX!Show must NOT match 100%_!Show).
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeOpenList), "/dest/100XX!Show", "/dest/100XX!Show"); err != nil || hasRef {
			t.Fatalf("escaped LIKE metachars must not over-match: hasRef=%v err=%v", hasRef, err)
		}
		// Unrooted + trailing slash.
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeBaiduPan), "/dest/Unrooted Movie", "/dest/Unrooted Movie"); err != nil || !hasRef {
			t.Fatalf("expected unrooted cloud path with trailing slash to match: hasRef=%v err=%v", hasRef, err)
		}
		// Single-segment cloud backslash descendant ("SingleShow\Season 1" vs "/SingleShow").
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeOpenList), "/SingleShow", "/SingleShow"); err != nil || !hasRef {
			t.Fatalf("expected single-segment cloud backslash descendant to match: hasRef=%v err=%v", hasRef, err)
		}
		// Mixed-separator cloud paths ("/dest/MixedShow\Season 1" and "\dest/MixedShow2/Season 1").
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeOpenList), "/dest/MixedShow", "/dest/MixedShow"); err != nil || !hasRef {
			t.Fatalf("expected mixed-separator cloud path /dest/MixedShow\\Season 1 to match: hasRef=%v err=%v", hasRef, err)
		}
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeBaiduPan), "/dest/MixedShow2", "/dest/MixedShow2"); err != nil || !hasRef {
			t.Fatalf("expected mixed-separator cloud path \\dest/MixedShow2/Season 1 to match: hasRef=%v err=%v", hasRef, err)
		}
		// 115 CID fallback in Query 3 (scrape_media_files.new_season_path_id).
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceType115), "/dest/Other", "cid-season-99"); err != nil || !hasRef {
			t.Fatalf("expected 115 CID in new_season_path_id to match: hasRef=%v err=%v", hasRef, err)
		}
		// Sibling prefix must NOT match.
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeOpenList), "/dest/Show", "/dest/Show"); err != nil || hasRef {
			t.Fatalf("sibling prefix /dest/Show 2 must not match /dest/Show: hasRef=%v err=%v", hasRef, err)
		}
		// Local mixed-separator & non-ASCII Unicode descendant.
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeLocal), mixedLocalDir, mixedLocalDir); err != nil || !hasRef {
			t.Fatalf("expected local mixed-separator descendant to match: hasRef=%v err=%v", hasRef, err)
		}
		if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeLocal), unicodeDir, unicodeDir); err != nil || !hasRef {
			t.Fatalf("expected local non-ASCII Unicode descendant to match: hasRef=%v err=%v", hasRef, err)
		}
		// Windows local case-insensitive (including Unicode lowercase é vs DB É), mixed-separator, and single-segment backslash checks.
		if runtime.GOOS == "windows" {
			lowerUnicodeDir := strings.ToLower(unicodeDir)
			if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeLocal), lowerUnicodeDir, lowerUnicodeDir); err != nil || !hasRef {
				t.Fatalf("expected Windows full-Unicode lowercase target %q to match DB %q: hasRef=%v err=%v", lowerUnicodeDir, unicodeSeason, hasRef, err)
			}
			lowerWinUnicode := strings.ToLower(`C:\dest\Été (2024)`)
			if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeLocal), lowerWinUnicode, lowerWinUnicode); err != nil || !hasRef {
				t.Fatalf("expected Windows lowercase Unicode target %q to match C:\\dest\\Été (2024)\\Season 1: hasRef=%v err=%v", lowerWinUnicode, hasRef, err)
			}
			if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeLocal), "Show", "Show"); err != nil || !hasRef {
				t.Fatalf("expected Windows single-segment local target Show to match Show\\Season 1: hasRef=%v err=%v", hasRef, err)
			}
			if hasRef, err := hasOtherRollbackDestDirRef(selfOther(models.SourceTypeLocal), `C:\dest\Show`, `C:\dest\Show`); err != nil || !hasRef {
				t.Fatalf("expected Windows local target C:\\dest\\Show to match C:\\dest\\Show/Season 1: hasRef=%v err=%v", hasRef, err)
			}
		}

		// Verify SQL dialect shapes: SQLite uses qms_windows_path_key_v2, PostgreSQL uses LOWER(REPLACE(..., ?, '/')).
		var localFilter rollbackSQLPathFilter
		localFilter.addTarget(models.SourceTypeLocal, unicodeDir)
		sqliteSQL, _ := localFilter.buildColumnSQL("m.path", true)
		if !strings.Contains(sqliteSQL, "qms_windows_path_key_v2(m.path)") {
			t.Fatalf("SQLite local filter must use qms_windows_path_key_v2: %s", sqliteSQL)
		}
		pgSQL, pgArgs := localFilter.buildColumnSQL("m.path", false)
		if !strings.Contains(pgSQL, "LOWER(REPLACE(m.path, ?, '/'))") || len(pgArgs) < 4 || pgArgs[0] != `\` {
			t.Fatalf("PostgreSQL local filter must use LOWER(REPLACE(m.path, ?, '/')) with backslash arg: sql=%s args=%v", pgSQL, pgArgs)
		}
	})

	t.Run("partial_db_missing_media_or_seasons_still_checks_remaining_tables_and_db_error_fails_closed", func(t *testing.T) {
		// Partial DB: only scrape_media_files migrated (media and media_seasons missing).
		setupTemporarySyncRecordTestDB(t)
		if err := db.Db.AutoMigrate(&models.ScrapeMediaFile{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(&models.ScrapeMediaFile{
			SourceType: models.SourceTypeOpenList,
			NewPathId:  "/dest/OnlyInSMF",
		}).Error; err != nil {
			t.Fatal(err)
		}
		hasRef, err := hasOtherRollbackDestDirRef(&models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 999}, SourceType: models.SourceTypeOpenList}, "/dest/OnlyInSMF", "/dest/OnlyInSMF")
		if err != nil || !hasRef {
			t.Fatalf("partial DB with only scrape_media_files should still detect NewPathId ref: hasRef=%v err=%v", hasRef, err)
		}

		// Non-missing-table DB error (including closed DB) must fail closed without falling back to HasTable.
		setupRollbackTestDB(t)
		errDBBoom := errors.New("simulated-db-io-error")
		cbName := "test:fail_rollback_ref_row"
		if err := db.Db.Callback().Row().Before("gorm:row").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.TableExpr != nil && strings.HasPrefix(tx.Statement.TableExpr.SQL, "media") {
				_ = tx.AddError(errDBBoom)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Row().Remove(cbName) })

		hasRef, err = hasOtherRollbackDestDirRef(&models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 999}, SourceType: models.SourceTypeOpenList}, "/dest/Show", "/dest/Show")
		if !errors.Is(err, errDBBoom) || hasRef {
			t.Fatalf("non-missing-table DB error must fail closed with (%v), got (%v, %v)", errDBBoom, hasRef, err)
		}

		// Closed DB connection must also fail closed rather than silently succeeding via HasTable() == false.
		setupRollbackTestDB(t)
		sqlDB, sqlErr := db.Db.DB()
		if sqlErr != nil {
			t.Fatal(sqlErr)
		}
		_ = sqlDB.Close()
		hasRef, err = hasOtherRollbackDestDirRef(&models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 999}, SourceType: models.SourceTypeOpenList}, "/dest/Show", "/dest/Show")
		if err == nil || hasRef {
			t.Fatalf("closed DB connection must fail closed with non-nil error, got (%v, %v)", hasRef, err)
		}
	})
}
