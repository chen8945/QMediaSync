package rename

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func setupRenameBugTestEnv(t *testing.T) {
	t.Helper()
	oldDB, oldLogger, oldV115Log, oldBaiduLog, oldOpenListLog := db.Db, helpers.AppLogger, helpers.V115Log, helpers.BaiduPanLog, helpers.OpenListLog
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := conn.AutoMigrate(&models.Media{}, &models.MediaEpisode{}, &models.ScrapeMediaFile{}); err != nil {
		t.Fatal(err)
	}
	discard := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	db.Db = conn
	helpers.AppLogger = discard
	helpers.V115Log = discard
	helpers.BaiduPanLog = discard
	helpers.OpenListLog = discard
	t.Cleanup(func() {
		db.Db = oldDB
		helpers.AppLogger = oldLogger
		helpers.V115Log = oldV115Log
		helpers.BaiduPanLog = oldBaiduLog
		helpers.OpenListLog = oldOpenListLog
		_ = sqlDB.Close()
	})
}

// 回归验证 §4.5 Bug #4：RenameBaiduPan.move 必须正确区分剧集（写 MediaEpisode）与电影（写 Media），在剧集 Media 为 nil 时不 panic。
func TestRenameBaiduPanMoveTvAndMovieGuard(t *testing.T) {
	setupRenameBugTestEnv(t)

	var (
		mu         sync.Mutex
		movedLists [][]baidupan.MoveOrCopyItem
		deleted    []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/2.0/xpan/file":
			method := r.URL.Query().Get("method")
			switch method {
			case "list":
				// FileExists 返回不存在（空列表）
				_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
			case "filemanager":
				opera := r.URL.Query().Get("opera")
				_ = r.ParseForm()
				filelist := r.FormValue("filelist")
				mu.Lock()
				switch opera {
				case "move":
					var items []baidupan.MoveOrCopyItem
					_ = json.Unmarshal([]byte(filelist), &items)
					movedLists = append(movedLists, items)
				case "delete":
					var paths []string
					_ = json.Unmarshal([]byte(filelist), &paths)
					deleted = append(deleted, paths...)
				}
				mu.Unlock()
				_, _ = io.WriteString(w, `{"errno":0,"info":[]}`)
			default:
				_, _ = io.WriteString(w, `{"errno":0}`)
			}
		default:
			_, _ = io.WriteString(w, `{"errno":0}`)
		}
	}))
	defer server.Close()

	client := baidupan.NewBaiDuPanClientWithToken("test-token")
	client.SetBaseURLs(server.URL, server.URL)
	client.SetAPIRateLimit(0)
	t.Cleanup(func() { _ = client.Close() })

	t.Run("剧集模式更新MediaEpisode且不解引用nil Media", func(t *testing.T) {
		ep := &models.MediaEpisode{SeasonNumber: 1, EpisodeNumber: 1}
		if err := db.Db.Create(ep).Error; err != nil {
			t.Fatal(err)
		}
		sub := &models.MediaMetaFiles{FileName: "Show.S01E01.zh.srt", FileId: "/src/Show/Show.S01E01.zh.srt", PickCode: "sub-pk-1"}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeTvShow,
			SourceType:       models.SourceTypeBaiduPan,
			RenameType:       models.RenameTypeMove,
			TvshowPathId:     "/src/Show",
			VideoFilename:    "Show.S01E01.mkv",
			VideoExt:         ".mkv",
			VideoPickCode:    "vid-pk-1",
			NewVideoBaseName: "绝命毒师 - S01E01",
			MediaFiles: models.MediaFiles{
				SubtitleFiles:    []*models.MediaMetaFiles{sub},
				SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
			},
			Media:        nil, // 显式为 nil，验证不会解引用 Media
			MediaEpisode: ep,
		}

		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
		if err := renamer.RenameAndMove(mediaFile, "/dest/绝命毒师/Season 1", "/dest/绝命毒师/Season 1", "绝命毒师 - S01E01.mkv"); err != nil {
			t.Fatalf("剧集 RenameBaiduPan.move 失败：%v", err)
		}
		wantVideoPath := "/dest/绝命毒师/Season 1/绝命毒师 - S01E01.mkv"
		if ep.VideoFileId != wantVideoPath || ep.VideoPickCode != "vid-pk-1" {
			t.Fatalf("MediaEpisode 视频字段未更新：%+v", ep)
		}
		if len(ep.SubtitleFiles) != 1 || ep.SubtitleFiles[0].FileName != "绝命毒师 - S01E01.zh.srt" {
			t.Fatalf("MediaEpisode 字幕字段异常：%+v", ep.SubtitleFiles)
		}
	})

	t.Run("电影模式更新Media而不依赖MediaEpisode", func(t *testing.T) {
		movie := &models.Media{Name: "星际穿越"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeBaiduPan,
			RenameType:       models.RenameTypeMove,
			PathId:           "/src/Movie",
			VideoFilename:    "Interstellar.mkv",
			VideoExt:         ".mkv",
			VideoPickCode:    "movie-pk-1",
			NewVideoBaseName: "星际穿越 (2014)",
			Media:            movie,
			MediaEpisode:     nil,
		}
		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
		if err := renamer.RenameAndMove(mediaFile, "/dest/星际穿越 (2014)", "/dest/星际穿越 (2014)", "星际穿越 (2014).mkv"); err != nil {
			t.Fatalf("电影 RenameBaiduPan.move 失败：%v", err)
		}
		wantVideoPath := "/dest/星际穿越 (2014)/星际穿越 (2014).mkv"
		if movie.VideoFileId != wantVideoPath || movie.VideoPickCode != "movie-pk-1" {
			t.Fatalf("Media 视频字段未更新：%+v", movie)
		}
	})

	t.Run("CheckAndDeleteFiles删除具体文件而非父目录", func(t *testing.T) {
		// 使用返回文件存在的测试服务端验证删除目标路径
		existServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "list":
				_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":1,"server_filename":"movie.nfo","path":"/dest/Movie/movie.nfo"}]}`)
			case "filemanager":
				_ = r.ParseForm()
				mu.Lock()
				var paths []string
				_ = json.Unmarshal([]byte(r.FormValue("filelist")), &paths)
				deleted = append(deleted, paths...)
				mu.Unlock()
				_, _ = io.WriteString(w, `{"errno":0,"info":[]}`)
			}
		}))
		defer existServer.Close()
		c2 := baidupan.NewBaiDuPanClientWithToken("test-token")
		c2.SetBaseURLs(existServer.URL, existServer.URL)
		c2.SetAPIRateLimit(0)
		defer c2.Close()

		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, c2)
		if err := renamer.CheckAndDeleteFiles(nil, []models.WillDeleteFile{{FullFilePath: "/dest/Movie/movie.nfo"}}); err != nil {
			t.Fatalf("CheckAndDeleteFiles failed: %v", err)
		}
		mu.Lock()
		gotDeleted := append([]string(nil), deleted...)
		mu.Unlock()
		if len(gotDeleted) != 1 || gotDeleted[0] != "/dest/Movie/movie.nfo" {
			t.Fatalf("应删除具体文件而非父目录，实际删除：%v", gotDeleted)
		}
	})
}

type stub115Transport struct {
	handler func(req *http.Request) (string, error)
}

func (s *stub115Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := s.handler(req)
	if err != nil {
		return nil, err
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewBufferString(body)),
		Request:    req,
	}
	resp.Header.Set("Content-Type", "application/json")
	return resp, nil
}

// 回归验证 §4.5 Bug #5：Rename115.copy 复制字幕时不得重复 append 到 Media.SubtitleFiles，且剧集模式下写入 MediaEpisode.SubtitleFiles 不得解引用 nil Media。
func TestRename115CopyDoesNotDuplicateSubtitles(t *testing.T) {
	setupRenameBugTestEnv(t)

	for _, mediaType := range []models.MediaType{models.MediaTypeMovie, models.MediaTypeTvShow} {
		t.Run(string(mediaType), func(t *testing.T) {
			var (
				mu          sync.Mutex
				copiedIDs   []string
				renamedTo   map[string]string = make(map[string]string)
				copiedPaths map[string]bool   = make(map[string]bool)
			)
			transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				_ = req.ParseForm()
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
					p := filepath.ToSlash(req.FormValue("path"))
					// 已存在的目标字幕：sub-exists
					if strings.HasSuffix(p, "NewName.en.srt") {
						return `{"state":true,"code":0,"data":{"file_id":"2003","pick_code":"dest-sub-en-pk","file_name":"NewName.en.srt"}}`, nil
					}
					if copiedPaths[p] {
						switch filepath.Base(p) {
						case "OldName.mkv":
							return `{"state":true,"code":0,"data":{"file_id":"2001","pick_code":"dest-vid-pk","file_name":"OldName.mkv"}}`, nil
						case "OldName.zh.srt":
							return `{"state":true,"code":0,"data":{"file_id":"2002","pick_code":"dest-sub-zh-pk","file_name":"OldName.zh.srt"}}`, nil
						}
					}
					return `{"state":false,"code":404,"message":"not found"}`, nil
				case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
					fid := req.FormValue("file_id")
					copiedIDs = append(copiedIDs, fid)
					switch fid {
					case "1001":
						copiedPaths["/dest/Dir/OldName.mkv"] = true
					case "1002":
						copiedPaths["/dest/Dir/OldName.zh.srt"] = true
					}
					return `{"state":true,"code":0}`, nil
				case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
					renamedTo[req.FormValue("file_id")] = req.FormValue("file_name")
					return `{"state":true,"code":0}`, nil
				default:
					return `{"state":true,"code":0}`, nil
				}
			}}

			client := v115open.NewClient(1, "app", "token", "refresh")
			client.SetTransport(transport)

			subs := []*models.MediaMetaFiles{
				{FileName: "OldName.zh.srt", FileId: "1002", PickCode: "src-sub-zh-pk"},
				{FileName: "OldName.en.srt", FileId: "1003", PickCode: "src-sub-en-pk"},
			}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:        mediaType,
				SourceType:       models.SourceType115,
				RenameType:       models.RenameTypeCopy,
				Path:             "/src/Dir",
				VideoFilename:    "OldName.mkv",
				VideoFileId:      "1001",
				VideoPickCode:    "src-vid-pk",
				VideoExt:         ".mkv",
				NewVideoBaseName: "NewName",
				MediaFiles: models.MediaFiles{
					SubtitleFiles:    subs,
					SubtitleFileJson: helpers.JsonString(subs),
				},
			}
			existingEnSub := &models.MediaMetaFiles{FileName: "NewName.en.srt", FileId: "2003", PickCode: "dest-sub-en-pk"}
			if mediaType == models.MediaTypeMovie {
				movie := &models.Media{
					Name:             "NewName",
					SubtitleFiles:    []*models.MediaMetaFiles{existingEnSub},
					SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{existingEnSub}),
				}
				if err := db.Db.Create(movie).Error; err != nil {
					t.Fatal(err)
				}
				mediaFile.Media = movie
			} else {
				ep := &models.MediaEpisode{
					SeasonNumber:     1,
					EpisodeNumber:    1,
					SubtitleFiles:    []*models.MediaMetaFiles{existingEnSub},
					SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{existingEnSub}),
				}
				if err := db.Db.Create(ep).Error; err != nil {
					t.Fatal(err)
				}
				// 显式将 Media 置空，验证剧集复制不会误写入 mediaFile.Media.SubtitleFiles 导致 panic！
				mediaFile.Media = nil
				mediaFile.MediaEpisode = ep
			}

			renamer := NewRename115(t.Context(), &models.ScrapePath{}, client)
			if err := renamer.RenameAndMove(mediaFile, "/dest/Dir", "3001", "NewName.mkv"); err != nil {
				t.Fatalf("Rename115.copy 失败：%v", err)
			}

			var gotSubs []*models.MediaMetaFiles
			if mediaType == models.MediaTypeMovie {
				gotSubs = mediaFile.Media.SubtitleFiles
			} else {
				gotSubs = mediaFile.MediaEpisode.SubtitleFiles
			}
			if len(gotSubs) != 2 {
				t.Fatalf("复制后字幕条数应为 2（不能重复 append），实际 %d：%+v", len(gotSubs), gotSubs)
			}
			if gotSubs[0].FileName != "NewName.zh.srt" || gotSubs[0].FileId != "2002" {
				t.Fatalf("第 1 条复制字幕信息异常：%+v", gotSubs[0])
			}
			if gotSubs[1].FileName != "NewName.en.srt" || gotSubs[1].FileId != "2003" {
				t.Fatalf("第 2 条已存在字幕信息异常：%+v", gotSubs[1])
			}
			mu.Lock()
			gotCopied := append([]string(nil), copiedIDs...)
			gotRenamedZh := renamedTo["2002"]
			mu.Unlock()
			// 只复制视频和尚未存在的 zh 字幕，不重复复制已存在的 en 字幕
			if len(gotCopied) != 2 || gotCopied[0] != "1001" || gotCopied[1] != "1002" {
				t.Fatalf("115 Copy 调用序列异常：%v", gotCopied)
			}
			if gotRenamedZh != "NewName.zh.srt" {
				t.Fatalf("zh 字幕重命名异常：got=%q", gotRenamedZh)
			}
		})
	}
}

// 回归验证 §4.5 Bug #1 驱动层配合：Rename115.CheckAndMkDir 接收分类目录 rootPath/rootPathId 时直接在其下建子目录，不重复建分类目录。
func TestRename115CheckAndMkDirUsesProvidedCategoryParentID(t *testing.T) {
	setupRenameBugTestEnv(t)

	type mkdirCall struct {
		pid  string
		name string
	}
	var calls []mkdirCall
	transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
		bodyBytes, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		_ = req.ParseForm()
		switch {
		case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
			return `{"state":false,"code":404,"message":"not found"}`, nil
		case strings.HasSuffix(req.URL.Path, "/open/folder/add"):
			calls = append(calls, mkdirCall{pid: req.FormValue("pid"), name: req.FormValue("file_name")})
			return `{"state":true,"code":0,"data":{"file_id":"new-movie-cid"}}`, nil
		default:
			return `{"state":true,"code":0}`, nil
		}
	}}

	client := v115open.NewClient(1, "app", "token", "refresh")
	client.SetTransport(transport)
	t.Cleanup(func() { _ = client.Close() })
	renamer := NewRename115(t.Context(), &models.ScrapePath{}, client)

	cid, err := renamer.CheckAndMkDir("/dest/华语电影/星际穿越 (2014)", "/dest/华语电影", "cat-cid-7")
	if err != nil {
		t.Fatalf("CheckAndMkDir failed: %v", err)
	}
	if cid != "new-movie-cid" {
		t.Fatalf("got cid=%q, want new-movie-cid", cid)
	}
	if len(calls) != 1 || calls[0].pid != "cat-cid-7" || calls[0].name != "星际穿越 (2014)" {
		t.Fatalf("MkDir 应直接在分类目录 cat-cid-7 下创建影片目录，实际调用：%+v", calls)
	}
}

// 回归验证 B-B1：RenameBaiduPan.MoveFiles 必须规范化路径并发起 filemanager move 请求，不得在同名跨目录时静默返回 nil。
func TestRenameBaiduPanMoveFilesSendsMoveRequest(t *testing.T) {
	setupRenameBugTestEnv(t)

	type moveReq struct {
		method string
		opera  string
		items  []baidupan.MoveOrCopyItem
	}
	var (
		mu    sync.Mutex
		moves []moveReq
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "list":
			_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
		case "filemanager":
			_ = r.ParseForm()
			var items []baidupan.MoveOrCopyItem
			_ = json.Unmarshal([]byte(r.FormValue("filelist")), &items)
			mu.Lock()
			moves = append(moves, moveReq{
				method: r.URL.Query().Get("method"),
				opera:  r.URL.Query().Get("opera"),
				items:  items,
			})
			mu.Unlock()
			_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
		default:
			_, _ = io.WriteString(w, `{"errno":0}`)
		}
	}))
	defer server.Close()

	client := baidupan.NewBaiDuPanClientWithToken("test-token")
	client.SetBaseURLs(server.URL, server.URL)
	client.SetAPIRateLimit(0)
	t.Cleanup(func() { _ = client.Close() })

	renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
	cases := []struct {
		name     string
		input    models.MoveNewFileToSourceFile
		wantItem baidupan.MoveOrCopyItem
	}{
		{
			name: "标准POSIX路径回滚",
			input: models.MoveNewFileToSourceFile{
				FileId: "/dest/Show/Season 1/Show - S01E01.mkv",
				PathId: "/src/Show/Season 1",
			},
			wantItem: baidupan.MoveOrCopyItem{
				Path:    "/dest/Show/Season 1/Show - S01E01.mkv",
				Dest:    "/src/Show/Season 1",
				NewName: "Show - S01E01.mkv",
			},
		},
		{
			name: "反斜杠与无前导斜杠路径规范化",
			input: models.MoveNewFileToSourceFile{
				FileId: `dest\Movie\movie.mkv`,
				PathId: `src\Movie`,
			},
			wantItem: baidupan.MoveOrCopyItem{
				Path:    "/dest/Movie/movie.mkv",
				Dest:    "/src/Movie",
				NewName: "movie.mkv",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			moves = nil
			mu.Unlock()

			if err := renamer.MoveFiles(tc.input); err != nil {
				t.Fatalf("MoveFiles 失败：%v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(moves) != 1 {
				t.Fatalf("期望发起 1 次 filemanager move 请求，实际 %d 次", len(moves))
			}
			if moves[0].method != "filemanager" || moves[0].opera != "move" {
				t.Fatalf("请求方法/操作异常：%+v", moves[0])
			}
			if len(moves[0].items) != 1 || moves[0].items[0] != tc.wantItem {
				t.Fatalf("move filelist = %+v，期望 %+v", moves[0].items, tc.wantItem)
			}
		})
	}
}

// 回归验证 B-M2 与 A4：目标视频为同一文件时仍须搬运字幕并落库；若为不同文件则必须报冲突错误且不得劫持 VideoFileId。
func TestRenameBaiduPanExistingVideoStillPersistsDBAndHandlesSubtitles(t *testing.T) {
	setupRenameBugTestEnv(t)

	var (
		mu        sync.Mutex
		moveCalls [][]baidupan.MoveOrCopyItem
		copyCalls [][]baidupan.MoveOrCopyItem
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "list":
			// 目标目录下视频文件已存在，附带 fs_id=9001。
			_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":9001,"server_filename":"Movie (2024).mkv","path":"/dest/Movie (2024)/Movie (2024).mkv"},{"fs_id":9002,"server_filename":"Movie (2024).zh.srt","path":"/dest/Movie (2024)/Movie (2024).zh.srt"}]}`)
		case "filemanager":
			_ = r.ParseForm()
			var items []baidupan.MoveOrCopyItem
			_ = json.Unmarshal([]byte(r.FormValue("filelist")), &items)
			mu.Lock()
			switch r.URL.Query().Get("opera") {
			case "move":
				moveCalls = append(moveCalls, items)
			case "copy":
				copyCalls = append(copyCalls, items)
			}
			mu.Unlock()
			_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
		default:
			_, _ = io.WriteString(w, `{"errno":0}`)
		}
	}))
	defer server.Close()

	client := baidupan.NewBaiDuPanClientWithToken("test-token")
	client.SetBaseURLs(server.URL, server.URL)
	client.SetAPIRateLimit(0)
	t.Cleanup(func() { _ = client.Close() })

	t.Run("目标已存在无关文件时Move和Copy均拒绝绑定并报错", func(t *testing.T) {
		for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			t.Run(string(renameType), func(t *testing.T) {
				mu.Lock()
				moveCalls = nil
				copyCalls = nil
				mu.Unlock()

				movie := &models.Media{Name: "MovieConflict"}
				if err := db.Db.Create(movie).Error; err != nil {
					t.Fatal(err)
				}
				mediaFile := &models.ScrapeMediaFile{
					MediaType:        models.MediaTypeMovie,
					SourceType:       models.SourceTypeBaiduPan,
					RenameType:       renameType,
					PathId:           "/src/Movie",
					VideoFilename:    "raw.mkv",
					VideoExt:         ".mkv",
					VideoPickCode:    "src-pk",
					NewVideoBaseName: "Movie (2024)",
					Media:            movie,
				}
				renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
				if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err == nil {
					t.Fatalf("目标已存在无关文件时 %s 应报错拒绝覆盖或绑定", renameType)
				}
				mu.Lock()
				gotMoves, gotCopies := len(moveCalls), len(copyCalls)
				mu.Unlock()
				if gotMoves != 0 || gotCopies != 0 {
					t.Fatalf("冲突时不应调用 MoveBatch/CopyBatch，实际 moves=%d copies=%d", gotMoves, gotCopies)
				}
				var persisted models.Media
				if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
					t.Fatal(err)
				}
				if persisted.VideoFileId != "" || persisted.VideoPickCode != "" {
					t.Fatalf("冲突时不得劫持 DB VideoFileId/VideoPickCode：got=(%q, %q)", persisted.VideoFileId, persisted.VideoPickCode)
				}
			})
		}
	})

	t.Run("Move模式目标已存在同一文件且无字幕跳过MoveBatch并落库VideoFileId", func(t *testing.T) {
		mu.Lock()
		moveCalls = nil
		mu.Unlock()

		movie := &models.Media{Name: "Movie"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeBaiduPan,
			RenameType:       models.RenameTypeMove,
			PathId:           "/src/Movie",
			VideoFilename:    "raw.mkv",
			VideoExt:         ".mkv",
			VideoPickCode:    "9001",
			NewVideoBaseName: "Movie (2024)",
			Media:            movie,
		}
		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
		if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err != nil {
			t.Fatalf("RenameAndMove failed: %v", err)
		}
		mu.Lock()
		gotMoves := len(moveCalls)
		mu.Unlock()
		if gotMoves != 0 {
			t.Fatalf("目标视频已存在同一文件且无字幕时不应调用 MoveBatch，实际 %d 次", gotMoves)
		}
		var persisted models.Media
		if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
			t.Fatal(err)
		}
		wantVideoID := "/dest/Movie (2024)/Movie (2024).mkv"
		if persisted.VideoFileId != wantVideoID || persisted.VideoPickCode != "9001" {
			t.Fatalf("DB 未持久化 VideoFileId/VideoPickCode：got=(%q, %q)", persisted.VideoFileId, persisted.VideoPickCode)
		}
	})

	t.Run("Move模式目标已存在同一文件且有字幕时仅移动字幕并落库", func(t *testing.T) {
		mu.Lock()
		moveCalls = nil
		mu.Unlock()

		movie := &models.Media{Name: "MovieWithSub"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		sub := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: "/src/Movie/raw.zh.srt", PickCode: "sub-pk-1"}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeBaiduPan,
			RenameType:       models.RenameTypeMove,
			PathId:           "/src/Movie",
			VideoFilename:    "raw.mkv",
			VideoExt:         ".mkv",
			VideoPickCode:    "9001",
			NewVideoBaseName: "Movie (2024)",
			MediaFiles: models.MediaFiles{
				SubtitleFiles:    []*models.MediaMetaFiles{sub},
				SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
			},
			Media: movie,
		}
		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
		if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err != nil {
			t.Fatalf("RenameAndMove failed: %v", err)
		}
		mu.Lock()
		gotMoves := append([][]baidupan.MoveOrCopyItem(nil), moveCalls...)
		mu.Unlock()
		if len(gotMoves) != 1 || len(gotMoves[0]) != 1 {
			t.Fatalf("MoveBatch 应仅移动 1 个字幕文件，实际：%+v", gotMoves)
		}
		wantSubMove := baidupan.MoveOrCopyItem{
			Path:    "/src/Movie/raw.zh.srt",
			Dest:    "/dest/Movie (2024)",
			NewName: "Movie (2024).zh.srt",
		}
		if gotMoves[0][0] != wantSubMove {
			t.Fatalf("MoveBatch 字幕项异常：got=%+v want=%+v", gotMoves[0][0], wantSubMove)
		}
		var persisted models.Media
		if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
			t.Fatal(err)
		}
		persisted.DecodeJson()
		if persisted.VideoFileId != "/dest/Movie (2024)/Movie (2024).mkv" {
			t.Fatalf("DB 未持久化 VideoFileId：%q", persisted.VideoFileId)
		}
		if len(persisted.SubtitleFiles) != 1 || persisted.SubtitleFiles[0].FileId != "/dest/Movie (2024)/Movie (2024).zh.srt" {
			t.Fatalf("DB 未持久化字幕记录：%+v", persisted.SubtitleFiles)
		}
	})

	t.Run("Copy模式目标已存在同一文件时跳过视频CopyBatch并落库VideoFileId", func(t *testing.T) {
		mu.Lock()
		copyCalls = nil
		mu.Unlock()

		movie := &models.Media{Name: "MovieCopy"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeBaiduPan,
			RenameType:       models.RenameTypeCopy,
			PathId:           "/src/Movie",
			VideoFilename:    "raw.mkv",
			VideoExt:         ".mkv",
			VideoPickCode:    "9001",
			NewVideoBaseName: "Movie (2024)",
			Media:            movie,
		}
		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
		if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err != nil {
			t.Fatalf("RenameAndMove copy failed: %v", err)
		}
		mu.Lock()
		gotCopies := len(copyCalls)
		mu.Unlock()
		if gotCopies != 0 {
			t.Fatalf("目标视频已存在同一文件且无字幕时不应调用 CopyBatch，实际 %d 次", gotCopies)
		}
		var persisted models.Media
		if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
			t.Fatal(err)
		}
		if persisted.VideoFileId != "/dest/Movie (2024)/Movie (2024).mkv" || persisted.VideoPickCode != "9001" {
			t.Fatalf("Copy 模式 DB 未持久化 VideoFileId/VideoPickCode：got=(%q, %q)", persisted.VideoFileId, persisted.VideoPickCode)
		}
	})
}

// 回归验证 B-m3：Rename115.copy 在 Media/MediaEpisode 为 nil 时不 panic，且 NFO 复制失败后跳过 GetFsDetailByPath。
func TestRename115CopyNilMediaGuardAndFailedNfoSkipsLookup(t *testing.T) {
	setupRenameBugTestEnv(t)

	var (
		mu               sync.Mutex
		videoCopied      bool
		nfoCopyAttempted bool
		nfoLookups       int
		nfoRenames       int
	)
	transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
		bodyBytes, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		_ = req.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
			p := filepath.ToSlash(req.FormValue("path"))
			if videoCopied && strings.HasSuffix(p, "OldName.mkv") {
				return `{"state":true,"code":0,"data":{"file_id":"2001","pick_code":"dest-vid-pk","file_name":"OldName.mkv"}}`, nil
			}
			if nfoCopyAttempted && strings.HasSuffix(p, "OldName.nfo") {
				nfoLookups++
			}
			return `{"state":false,"code":404,"message":"not found"}`, nil
		case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
			if req.FormValue("file_id") == "1001" {
				videoCopied = true
				return `{"state":true,"code":0}`, nil
			}
			if req.FormValue("file_id") == "1004" {
				nfoCopyAttempted = true
				return `{"state":false,"code":500,"message":"copy failed"}`, nil
			}
			return `{"state":true,"code":0}`, nil
		case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
			if req.FormValue("file_id") != "2001" {
				nfoRenames++
			}
			return `{"state":true,"code":0}`, nil
		default:
			return `{"state":true,"code":0}`, nil
		}
	}}

	client := v115open.NewClient(1, "app", "token", "refresh")
	client.SetTransport(transport)
	t.Cleanup(func() { _ = client.Close() })

	mediaFile := &models.ScrapeMediaFile{
		MediaType:        models.MediaTypeOther,
		ScrapeType:       models.ScrapeTypeOnlyRename,
		SourceType:       models.SourceType115,
		RenameType:       models.RenameTypeCopy,
		Path:             "/src/Other",
		VideoFilename:    "OldName.mkv",
		VideoFileId:      "1001",
		VideoPickCode:    "src-vid-pk",
		VideoExt:         ".mkv",
		NewVideoBaseName: "NewName",
		MediaFiles: models.MediaFiles{
			NfoFileId:   "1004",
			NfoFileName: "OldName.nfo",
		},
		Media:        nil, // 验证 nil Media 不 panic
		MediaEpisode: nil,
	}

	renamer := NewRename115(t.Context(), &models.ScrapePath{}, client)
	if err := renamer.RenameAndMove(mediaFile, "/dest/Other", "3001", "NewName.mkv"); err != nil {
		t.Fatalf("Rename115.copy 不应因 nil Media 或 NFO 复制失败而返回错误：%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if nfoLookups != 0 || nfoRenames != 0 {
		t.Fatalf("NFO 复制失败后不应继续查询或重命名，实际 lookups=%d renames=%d", nfoLookups, nfoRenames)
	}
}

// 回归验证 H-6：RemoveMediaSourcePath 必须从 offset=0、limit=1150 全量分页检查，避免漏检第 1 条或后续页视频文件导致误删源目录。
func TestRename115RemoveMediaSourcePathUsesZeroOffsetAndPagination(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("第1条即为视频文件时不删除源目录", func(t *testing.T) {
		var (
			mu         sync.Mutex
			offsets    []string
			limits     []string
			deleteHits int
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				offsets = append(offsets, req.URL.Query().Get("offset"))
				limits = append(limits, req.URL.Query().Get("limit"))
				return `{"state":true,"code":0,"count":1,"data":[{"fid":"vid-1","fn":"remaining.mkv","fc":"1"}]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deleteHits++
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		sp := &models.ScrapePath{
			SourcePathId:          "root-cid",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePathId: "root-cid",
			Path:         "/src/MovieDir",
			PathId:       "movie-dir-cid",
		}
		renamer := NewRename115(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(offsets) != 1 || offsets[0] != "" || limits[0] != "1150" {
			t.Fatalf("应以 offset=0、limit=1150 请求首屏列表，实际 offsets=%v limits=%v", offsets, limits)
		}
		if deleteHits != 0 {
			t.Fatalf("目录含视频文件时不应删除源目录，实际 Del=%d 次", deleteHits)
		}
	})

	t.Run("多页场景第2页含视频文件时不删除源目录", func(t *testing.T) {
		var (
			mu         sync.Mutex
			offsets    []string
			deleteHits int
		)
		firstPageItems := make([]map[string]any, 1150)
		for idx := range firstPageItems {
			firstPageItems[idx] = map[string]any{
				"fid": fmt.Sprintf("nfo-%d", idx),
				"fn":  fmt.Sprintf("item-%d.nfo", idx),
				"fc":  "1",
			}
		}
		firstPageBody, err := json.Marshal(map[string]any{
			"state": true,
			"code":  0,
			"count": 1151,
			"data":  firstPageItems,
		})
		if err != nil {
			t.Fatal(err)
		}
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				offset := req.URL.Query().Get("offset")
				offsets = append(offsets, offset)
				if offset == "" {
					return string(firstPageBody), nil
				}
				return `{"state":true,"code":0,"count":1151,"data":[{"fid":"vid-1151","fn":"tail.mkv","fc":"1"}]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deleteHits++
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		sp := &models.ScrapePath{
			SourcePathId:          "root-cid",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePathId: "root-cid",
			Path:         "/src/BigDir",
			PathId:       "big-dir-cid",
		}
		renamer := NewRename115(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(offsets) != 2 || offsets[0] != "" || offsets[1] != "1150" {
			t.Fatalf("应分页拉取 offset=0 和 offset=1150，实际 offsets=%v", offsets)
		}
		if deleteHits != 0 {
			t.Fatalf("第 2 页含视频文件时不应删除源目录，实际 Del=%d 次", deleteHits)
		}
	})
}

// 回归验证 H-6：删剧集目录复用 fsDetail（无冗余 RPC）、Paths 为空不 panic、电影类型跳过电视剧目录分支。
func TestRename115RemoveMediaSourcePathTvShowGuardsAndEmptyPaths(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("TvShow_Paths为空不panic且无冗余GetFsDetailByCid", func(t *testing.T) {
		var (
			mu            sync.Mutex
			cidLookups    int
			deletedFileID []string
			deletedParent []string
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				return `{"state":true,"code":0,"count":0,"data":[]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodPost:
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodGet:
				cidLookups++
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show","count":"0","paths":[]}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deletedFileID = append(deletedFileID, req.FormValue("file_ids"))
				deletedParent = append(deletedParent, req.FormValue("parent_id"))
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		sp := &models.ScrapePath{
			SourcePathId: "100",
			VideoExtList: []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePathId: "100",
			Path:         "/src/Show/Season 1",
			PathId:       "201",
			TvshowPath:   "/src/Show",
			TvshowPathId: "200",
		}
		renamer := NewRename115(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if cidLookups != 1 {
			t.Fatalf("GetFsDetailByCid 应只调用 1 次（复用 fsDetail），实际 %d 次", cidLookups)
		}
		if len(deletedFileID) != 2 || deletedFileID[0] != "201" || deletedFileID[1] != "200" {
			t.Fatalf("应依次删除季目录和剧目录，实际 deleted=%v", deletedFileID)
		}
		if deletedParent[1] != "" {
			t.Fatalf("Paths 为空时 tvshowParentId 应安全回退为空字符串，实际 %q", deletedParent[1])
		}
	})

	t.Run("TvShow_第1条为其他季目录时不删除剧目录", func(t *testing.T) {
		var (
			mu            sync.Mutex
			deletedFileID []string
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				if req.URL.Query().Get("cid") == "200" {
					return `{"state":true,"code":0,"count":1,"data":[{"fid":"202","fn":"Season 2","fc":"0"}]}`, nil
				}
				return `{"state":true,"code":0,"count":0,"data":[]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodPost:
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodGet:
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show","count":"1","paths":[{"file_id":"100","file_name":"src"}]}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deletedFileID = append(deletedFileID, req.FormValue("file_ids"))
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		sp := &models.ScrapePath{
			SourcePathId:          "100",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePathId: "100",
			Path:         "/src/Show/Season 1",
			PathId:       "201",
			TvshowPath:   "/src/Show",
			TvshowPathId: "200",
		}
		renamer := NewRename115(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(deletedFileID) != 1 || deletedFileID[0] != "201" {
			t.Fatalf("剧目录仍有其他季目录时只应删季目录，实际 deleted=%v", deletedFileID)
		}
	})

	t.Run("Movie类型跳过电视剧目录分支不调用空CID查询", func(t *testing.T) {
		var (
			mu            sync.Mutex
			cidLookups    int
			deletedFileID []string
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				return `{"state":true,"code":0,"count":0,"data":[]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodPost:
				return `{"state":true,"code":0,"data":{"file_id":"100","file_name":"src"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodGet:
				cidLookups++
				return `{"state":false,"code":400,"message":"empty cid"}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deletedFileID = append(deletedFileID, req.FormValue("file_ids"))
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		sp := &models.ScrapePath{
			SourcePathId: "100",
			VideoExtList: []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePathId: "100",
			Path:         "/src/MovieDir",
			PathId:       "301",
			TvshowPathId: "",
		}
		renamer := NewRename115(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("电影类型不应触发空 TvshowPathId 查询报错：%v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if cidLookups != 0 {
			t.Fatalf("电影类型不应调用 GetFsDetailByCid，实际 %d 次", cidLookups)
		}
		if len(deletedFileID) != 1 || deletedFileID[0] != "301" {
			t.Fatalf("电影目录应被删除，实际 deleted=%v", deletedFileID)
		}
	})
}

func TestRenameBaiduPanRemoveMediaSourcePathGuards(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("movie_force_delete_never_touches_root", func(t *testing.T) {
		var (
			mu          sync.Mutex
			listedDirs  []string
			folderFlags []string
			deleted     []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "list":
				mu.Lock()
				listedDirs = append(listedDirs, r.URL.Query().Get("dir"))
				folderFlags = append(folderFlags, r.URL.Query().Get("folder"))
				mu.Unlock()
				_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
			case "filemanager":
				_ = r.ParseForm()
				var paths []string
				_ = json.Unmarshal([]byte(r.FormValue("filelist")), &paths)
				mu.Lock()
				deleted = append(deleted, paths...)
				mu.Unlock()
				_, _ = io.WriteString(w, `{"errno":0,"info":[]}`)
			default:
				_, _ = io.WriteString(w, `{"errno":0}`)
			}
		}))
		defer server.Close()

		client := baidupan.NewBaiDuPanClientWithToken("test-token")
		client.SetBaseURLs(server.URL, server.URL)
		client.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = client.Close() })

		sp := &models.ScrapePath{
			SourcePath:            "/src",
			SourcePathId:          "/src",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePath:   "/src",
			SourcePathId: "/src",
			Path:         "/src/MovieA",
			PathId:       "/src/MovieA",
			TvshowPathId: "",
		}
		renamer := NewRenameBaiduPan(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		for _, dir := range listedDirs {
			if dir == "/" {
				t.Fatalf("电影强删不得列出根目录 /，实际 listed=%v", listedDirs)
			}
		}
		for _, flag := range folderFlags {
			if flag != "0" {
				t.Fatalf("检查源目录残留视频时 folder 参数应为 0，实际 folderFlags=%v", folderFlags)
			}
		}
		if len(deleted) != 1 || deleted[0] != "/src/MovieA" {
			t.Fatalf("应仅删除电影目录 /src/MovieA，实际 deleted=%v", deleted)
		}
	})

	t.Run("tvshow_multi_season_preserves_show_dir", func(t *testing.T) {
		var (
			mu      sync.Mutex
			deleted []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "list":
				if r.URL.Query().Get("dir") == "/src/ShowA" {
					_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":2,"server_filename":"Season 2","path":"/src/ShowA/Season 2","isdir":1}]}`)
					return
				}
				_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
			case "filemanager":
				_ = r.ParseForm()
				var paths []string
				_ = json.Unmarshal([]byte(r.FormValue("filelist")), &paths)
				mu.Lock()
				deleted = append(deleted, paths...)
				mu.Unlock()
				_, _ = io.WriteString(w, `{"errno":0,"info":[]}`)
			default:
				_, _ = io.WriteString(w, `{"errno":0}`)
			}
		}))
		defer server.Close()

		client := baidupan.NewBaiDuPanClientWithToken("test-token")
		client.SetBaseURLs(server.URL, server.URL)
		client.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = client.Close() })

		sp := &models.ScrapePath{
			SourcePath:            "/src",
			SourcePathId:          "/src",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePath:   "/src",
			SourcePathId: "/src",
			Path:         "/src/ShowA/Season 1",
			PathId:       "/src/ShowA/Season 1",
			TvshowPath:   "/src/ShowA",
			TvshowPathId: "/src/ShowA",
		}
		renamer := NewRenameBaiduPan(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(deleted) != 1 || deleted[0] != "/src/ShowA/Season 1" {
			t.Fatalf("存在其他季目录时只应删除 Season 1，实际 deleted=%v", deleted)
		}
	})

	t.Run("tvshow_remaining_video_preserves_show_dir", func(t *testing.T) {
		var (
			mu      sync.Mutex
			deleted []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "list":
				if r.URL.Query().Get("dir") == "/src/ShowA" {
					_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":3,"server_filename":"ShowA.S02E01.mkv","path":"/src/ShowA/ShowA.S02E01.mkv","isdir":0}]}`)
					return
				}
				_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
			case "filemanager":
				_ = r.ParseForm()
				var paths []string
				_ = json.Unmarshal([]byte(r.FormValue("filelist")), &paths)
				mu.Lock()
				deleted = append(deleted, paths...)
				mu.Unlock()
				_, _ = io.WriteString(w, `{"errno":0,"info":[]}`)
			default:
				_, _ = io.WriteString(w, `{"errno":0}`)
			}
		}))
		defer server.Close()

		client := baidupan.NewBaiDuPanClientWithToken("test-token")
		client.SetBaseURLs(server.URL, server.URL)
		client.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = client.Close() })

		sp := &models.ScrapePath{
			SourcePath:            "/src",
			SourcePathId:          "/src",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePath:   "/src",
			SourcePathId: "/src",
			Path:         "/src/ShowA/Season 1",
			PathId:       "/src/ShowA/Season 1",
			TvshowPath:   "/src/ShowA",
			TvshowPathId: "/src/ShowA",
		}
		renamer := NewRenameBaiduPan(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(deleted) != 1 || deleted[0] != "/src/ShowA/Season 1" {
			t.Fatalf("剧集目录存在残留视频时只应删除 Season 1，实际 deleted=%v", deleted)
		}
	})
}

func TestRenameOpenListRemoveMediaSourcePathGuards(t *testing.T) {
	setupRenameBugTestEnv(t)

	type delCall struct {
		Dir   string   `json:"dir"`
		Names []string `json:"names"`
	}

	t.Run("movie_force_delete_skips_tvshow_branch", func(t *testing.T) {
		var (
			mu       sync.Mutex
			listDirs []string
			delCalls []delCall
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/fs/list":
				var req struct {
					Path string `json:"path"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				listDirs = append(listDirs, req.Path)
				mu.Unlock()
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":0,"content":[]}}`)
			case "/api/fs/remove":
				var req delCall
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				delCalls = append(delCalls, req)
				mu.Unlock()
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			default:
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			}
		}))
		defer server.Close()

		client := openlist.NewClient(0, server.URL, "user", "pass", "test-token")
		sp := &models.ScrapePath{
			SourcePath:            "/src",
			SourcePathId:          "/src",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePath:   "/src",
			SourcePathId: "/src",
			Path:         "/src/MovieA",
			PathId:       "/src/MovieA",
			TvshowPathId: "",
		}
		renamer := NewRenameOpenList(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(listDirs) != 1 || listDirs[0] != "/src/MovieA" {
			t.Fatalf("电影强删应仅列举电影目录，实际 listDirs=%v", listDirs)
		}
		if len(delCalls) != 1 || delCalls[0].Dir != "/src" || len(delCalls[0].Names) != 1 || delCalls[0].Names[0] != "MovieA" {
			t.Fatalf("应仅删除 (/src, [MovieA])，实际 delCalls=%+v", delCalls)
		}
	})

	t.Run("tvshow_deletes_parent_with_dir_and_base_and_preserves_multi_season", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			showContent string
			showTotal   int
			wantCalls   []delCall
		}{
			{
				name:        "empty_show_deletes_parent_dir_and_base",
				showContent: `[]`,
				showTotal:   0,
				wantCalls: []delCall{
					{Dir: "/src/ShowA", Names: []string{"Season 1"}},
					{Dir: "/src", Names: []string{"ShowA"}},
				},
			},
			{
				name:        "multi_season_preserves_show_dir",
				showContent: `[{"name":"Season 2","is_dir":true}]`,
				showTotal:   1,
				wantCalls: []delCall{
					{Dir: "/src/ShowA", Names: []string{"Season 1"}},
				},
			},
			{
				name:        "remaining_video_preserves_show_dir",
				showContent: `[{"name":"ShowA.S02E01.mkv","is_dir":false}]`,
				showTotal:   1,
				wantCalls: []delCall{
					{Dir: "/src/ShowA", Names: []string{"Season 1"}},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var (
					mu       sync.Mutex
					delCalls []delCall
				)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/fs/list":
						var req struct {
							Path string `json:"path"`
						}
						_ = json.NewDecoder(r.Body).Decode(&req)
						if req.Path == "/src/ShowA" {
							_, _ = fmt.Fprintf(w, `{"code":200,"message":"success","data":{"total":%d,"content":%s}}`, tc.showTotal, tc.showContent)
							return
						}
						_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":0,"content":[]}}`)
					case "/api/fs/remove":
						var req delCall
						_ = json.NewDecoder(r.Body).Decode(&req)
						mu.Lock()
						delCalls = append(delCalls, req)
						mu.Unlock()
						_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
					default:
						_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
					}
				}))
				defer server.Close()

				client := openlist.NewClient(0, server.URL, "user", "pass", "test-token")
				sp := &models.ScrapePath{
					SourcePath:            "/src",
					SourcePathId:          "/src",
					ForceDeleteSourcePath: true,
					VideoExtList:          []string{".mkv"},
				}
				mediaFile := &models.ScrapeMediaFile{
					MediaType:    models.MediaTypeTvShow,
					SourcePath:   "/src",
					SourcePathId: "/src",
					Path:         "/src/ShowA/Season 1",
					PathId:       "/src/ShowA/Season 1",
					TvshowPath:   "/src/ShowA",
					TvshowPathId: "/src/ShowA",
				}
				renamer := NewRenameOpenList(t.Context(), sp, client)
				if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
					t.Fatalf("RemoveMediaSourcePath failed: %v", err)
				}

				mu.Lock()
				defer mu.Unlock()
				if len(delCalls) != len(tc.wantCalls) {
					t.Fatalf("delCalls = %+v, want %+v", delCalls, tc.wantCalls)
				}
				for i, want := range tc.wantCalls {
					if delCalls[i].Dir != want.Dir || len(delCalls[i].Names) != len(want.Names) || delCalls[i].Names[0] != want.Names[0] {
						t.Fatalf("delCalls[%d] = %+v, want %+v", i, delCalls[i], want)
					}
				}
			})
		}
	})
}

func TestRenameLocalRemoveMediaSourcePathGuardsAndReadDirError(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("movie_force_delete_only_deletes_movie_dir", func(t *testing.T) {
		root := t.TempDir()
		movieDir := filepath.Join(root, "MovieA")
		if err := os.MkdirAll(movieDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(movieDir, "leftover.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		sp := &models.ScrapePath{
			SourcePath:            root,
			SourcePathId:          root,
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePath:   root,
			SourcePathId: root,
			Path:         movieDir,
			PathId:       movieDir,
			TvshowPathId: "",
		}
		renamer := NewRenameLocal(t.Context(), sp)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		if helpers.PathExists(movieDir) {
			t.Fatalf("电影目录应被删除：%s", movieDir)
		}
		if !helpers.PathExists(root) {
			t.Fatalf("来源根目录不得被删除：%s", root)
		}
	})

	t.Run("multi_season_preserves_other_season_dir", func(t *testing.T) {
		root := t.TempDir()
		showDir := filepath.Join(root, "ShowA")
		season1 := filepath.Join(showDir, "Season 1")
		season2 := filepath.Join(showDir, "Season 2")
		if err := os.MkdirAll(season1, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(season2, 0o755); err != nil {
			t.Fatal(err)
		}
		season2Video := filepath.Join(season2, "ShowA.S02E01.mkv")
		if err := os.WriteFile(season2Video, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}

		sp := &models.ScrapePath{
			SourcePath:            root,
			SourcePathId:          root,
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePath:   root,
			SourcePathId: root,
			Path:         season1,
			PathId:       season1,
			TvshowPath:   showDir,
			TvshowPathId: showDir,
		}
		renamer := NewRenameLocal(t.Context(), sp)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		if helpers.PathExists(season1) {
			t.Fatalf("已空的 Season 1 应被删除")
		}
		if !helpers.PathExists(season2Video) {
			t.Fatalf("未移动的 Season 2 视频不得被误删：%s", season2Video)
		}
	})

	t.Run("readdir_error_never_removes_target", func(t *testing.T) {
		root := t.TempDir()
		season1 := filepath.Join(root, "ShowA", "Season 1")
		if err := os.MkdirAll(season1, 0o755); err != nil {
			t.Fatal(err)
		}
		// 用普通文件充当 TvshowPathId 使 os.ReadDir 必然返回错误，验证出错时绝不调用 os.RemoveAll。
		notADir := filepath.Join(root, "not-a-dir-file")
		if err := os.WriteFile(notADir, []byte("keep-me"), 0o644); err != nil {
			t.Fatal(err)
		}
		sp := &models.ScrapePath{
			SourcePath:            root,
			SourcePathId:          root,
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePath:   root,
			SourcePathId: root,
			Path:         season1,
			PathId:       season1,
			TvshowPath:   notADir,
			TvshowPathId: notADir,
		}
		renamer := NewRenameLocal(t.Context(), sp)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err == nil {
			t.Fatalf("os.ReadDir 失败时必须返回错误，不能静默删除")
		}
		if !helpers.PathExists(notADir) {
			t.Fatalf("os.ReadDir 失败时不得删除目标路径：%s", notADir)
		}
	})
}

func TestRenameLocalRenameAndMovePropagatesErrors(t *testing.T) {
	setupRenameBugTestEnv(t)

	for _, renameType := range []models.RenameType{
		models.RenameTypeMove,
		models.RenameTypeCopy,
		models.RenameTypeHardSymlink,
		models.RenameTypeSoftSymlink,
	} {
		t.Run(string(renameType), func(t *testing.T) {
			root := t.TempDir()
			srcDir := filepath.Join(root, "ShowA", "Season 1")
			if err := os.MkdirAll(srcDir, 0o755); err != nil {
				t.Fatal(err)
			}
			srcVideo := filepath.Join(srcDir, "ShowA.S01E01.mkv")
			if err := os.WriteFile(srcVideo, []byte("video"), 0o644); err != nil {
				t.Fatal(err)
			}
			// 用普通文件充当目标目录路径，确保 move/copy/hard_symlink/soft_symlink 在所有操作系统上都稳定失败（避免 Linux 下悬空软链返回 nil）。
			destDirBlocker := filepath.Join(root, "dest-not-a-dir")
			if err := os.WriteFile(destDirBlocker, []byte("blocker"), 0o644); err != nil {
				t.Fatal(err)
			}
			sp := &models.ScrapePath{
				SourcePath:            root,
				SourcePathId:          root,
				ForceDeleteSourcePath: true,
				VideoExtList:          []string{".mkv"},
			}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:        models.MediaTypeTvShow,
				SourceType:       models.SourceTypeLocal,
				RenameType:       renameType,
				SourcePath:       root,
				SourcePathId:     root,
				Path:             srcDir,
				PathId:           srcDir,
				TvshowPath:       filepath.Join(root, "ShowA"),
				TvshowPathId:     filepath.Join(root, "ShowA"),
				VideoFilename:    "ShowA.S01E01.mkv",
				VideoExt:         ".mkv",
				NewVideoBaseName: "ShowA - S01E01",
				MediaEpisode:     &models.MediaEpisode{SeasonNumber: 1, EpisodeNumber: 1},
			}
			renamer := NewRenameLocal(t.Context(), sp)
			if err := renamer.RenameAndMove(mediaFile, destDirBlocker, destDirBlocker, "ShowA - S01E01.mkv"); err == nil {
				t.Fatalf("RenameLocal.RenameAndMove(%s) 目标不可写时必须返回错误，不能吞错返回 nil", renameType)
			}
			if !helpers.PathExists(srcVideo) {
				t.Fatalf("RenameLocal.RenameAndMove(%s) 失败后源文件必须保持完整：%s", renameType, srcVideo)
			}
		})
	}
}

func TestRenameBaiduPanReadFileContentRedactsDlinkOnError(t *testing.T) {
	setupRenameBugTestEnv(t)

	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}

	secretToken := "baidu-dlink-secret-token-987654"
	secretSign := "baidu-dlink-secret-sign-abcdef"
	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/2.0/xpan/multimedia":
			w.Header().Set("Content-Type", "application/json")
			dlink := fmt.Sprintf("%s/download/file.nfo?access_token=%s&sign=%s", serverURL, secretToken, secretSign)
			_, _ = fmt.Fprintf(w, `{"errno":0,"list":[{"fs_id":123,"filename":"movie.nfo","dlink":%q}]}`, dlink)
		case "/download/file.nfo":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	serverURL = server.URL
	defer server.Close()

	client := baidupan.NewBaiDuPanClientWithToken("test-token")
	client.SetBaseURLs(server.URL, server.URL)
	client.SetAPIRateLimit(0)
	t.Cleanup(func() { _ = client.Close() })

	renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
	_, err := renamer.ReadFileContent("123")
	if err == nil {
		t.Fatalf("下载返回 500 时 ReadFileContent 应返回错误")
	}
	logged := logBuf.String()
	if strings.Contains(logged, secretToken) || strings.Contains(logged, secretSign) || strings.Contains(logged, "access_token=") {
		t.Fatalf("错误日志泄露了原始 Dlink 敏感参数：%s", logged)
	}
}

func TestRename115RemoveMediaSourcePathSubdirLooseVideoAndNilSpGuards(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("flat_tvshow_with_subdir_not_deleted_even_on_force", func(t *testing.T) {
		var deleted []string
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				b, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(b))
			}
			_ = req.ParseForm()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				return `{"state":true,"code":0,"count":1,"data":[{"fid":"s2-cid","fn":"Season 2","fc":"0"}]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deleted = append(deleted, req.FormValue("file_ids"))
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}
		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		sp := &models.ScrapePath{SourcePathId: "root-cid", ForceDeleteSourcePath: true, VideoExtList: []string{".mkv"}}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePathId: "root-cid",
			PathId:       "",
			TvshowPath:   "/src/Show",
			TvshowPathId: "tvshow-cid",
		}
		if err := NewRename115(t.Context(), sp, client).RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		if len(deleted) != 0 {
			t.Fatalf("平铺剧集目录含子目录 Season 2 时禁止删除，实际 deleted=%v", deleted)
		}
	})

	t.Run("season_tvshow_with_loose_video_in_show_dir_not_deleted", func(t *testing.T) {
		var deleted []string
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				b, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(b))
			}
			_ = req.ParseForm()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				if req.URL.Query().Get("cid") == "200" {
					return `{"state":true,"code":0,"count":1,"data":[{"fid":"203","fn":"Special.mkv","fc":"1"}]}`, nil
				}
				return `{"state":true,"code":0,"count":0,"data":[]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodPost:
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodGet:
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show","count":"1","paths":[{"file_id":"100","file_name":"src"}]}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deleted = append(deleted, req.FormValue("file_ids"))
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}
		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		sp := &models.ScrapePath{SourcePathId: "100", ForceDeleteSourcePath: true, VideoExtList: []string{".mkv"}}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePathId: "100",
			Path:         "/src/Show/Season 1",
			PathId:       "201",
			TvshowPath:   "/src/Show",
			TvshowPathId: "200",
		}
		if err := NewRename115(t.Context(), sp, client).RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		if len(deleted) != 1 || deleted[0] != "201" {
			t.Fatalf("剧集根目录存在散放视频 Special.mkv 时仅允许删季目录，实际 deleted=%v", deleted)
		}
	})

	t.Run("nil_scrape_path_does_not_panic", func(t *testing.T) {
		var deleted []string
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				b, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(b))
			}
			_ = req.ParseForm()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				return `{"state":true,"code":0,"count":0,"data":[]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodPost:
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodGet:
				return `{"state":true,"code":0,"data":{"file_id":"200","file_name":"Show","count":"0","paths":[]}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deleted = append(deleted, req.FormValue("file_ids"))
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}
		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePathId: "100",
			Path:         "/src/Show/Season 1",
			PathId:       "201",
			TvshowPath:   "/src/Show",
			TvshowPathId: "200",
		}
		if err := NewRename115(t.Context(), nil, client).RemoveMediaSourcePath(mediaFile, nil); err != nil {
			t.Fatalf("sp=nil 时不应失败：%v", err)
		}
		if len(deleted) != 2 {
			t.Fatalf("sp=nil 且两级目录为空时应删除两级目录，实际 deleted=%v", deleted)
		}
	})
}

func TestRenameBaiduPanCopyListsFilesWithFolderZeroAndPopulatesIDs(t *testing.T) {
	setupRenameBugTestEnv(t)

	var (
		mu               sync.Mutex
		copied           bool
		seenFolderParams []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		method := r.URL.Query().Get("method")
		switch method {
		case "filemanager":
			mu.Lock()
			copied = true
			mu.Unlock()
			_, _ = io.WriteString(w, `{"errno":0,"taskid":1}`)
		case "list":
			folder := r.URL.Query().Get("folder")
			mu.Lock()
			isCopied := copied
			if isCopied {
				seenFolderParams = append(seenFolderParams, folder)
			}
			mu.Unlock()
			if !isCopied || folder == "1" {
				// 复制前目标目录为空；folder=1 仅返回目录，不包含任何文件
				_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
				return
			}
			_, _ = io.WriteString(w, `{"errno":0,"list":[
				{"fs_id":9001,"server_filename":"Movie (2024).mkv","isdir":0,"path":"/dest/Movie (2024)/Movie (2024).mkv"},
				{"fs_id":9002,"server_filename":"Movie (2024).zh.srt","isdir":0,"path":"/dest/Movie (2024)/Movie (2024).zh.srt"}
			]}`)
		default:
			_, _ = io.WriteString(w, `{"errno":0}`)
		}
	}))
	defer server.Close()

	client := baidupan.NewBaiDuPanClientWithToken("test-token")
	client.SetBaseURLs(server.URL, server.URL)
	client.SetAPIRateLimit(0)
	t.Cleanup(func() { _ = client.Close() })

	media := &models.Media{}
	mediaFile := &models.ScrapeMediaFile{
		MediaType:        models.MediaTypeMovie,
		PathId:           "/src/Movie",
		VideoFilename:    "origin.mkv",
		VideoExt:         ".mkv",
		NewVideoBaseName: "Movie (2024)",
		SubtitleFiles: []*models.MediaMetaFiles{
			{FileId: "/src/Movie/origin.zh.srt", FileName: "origin.zh.srt"},
		},
		Media: media,
	}

	renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client)
	if err := renamer.copy(mediaFile, "Movie (2024).mkv", "/dest/Movie (2024)", "/src/Movie"); err != nil {
		t.Fatalf("RenameBaiduPan.copy failed: %v", err)
	}
	if len(seenFolderParams) == 0 || seenFolderParams[0] != "0" {
		t.Fatalf("GetFileList 必须传 folder=0 以列举复制后的视频和字幕文件，实际=%v", seenFolderParams)
	}
	if media.VideoPickCode != "9001" {
		t.Fatalf("VideoPickCode = %q, want %q", media.VideoPickCode, "9001")
	}
	if media.VideoFileId != "/dest/Movie (2024)/Movie (2024).mkv" {
		t.Fatalf("VideoFileId = %q, want %q", media.VideoFileId, "/dest/Movie (2024)/Movie (2024).mkv")
	}
	if media.SubtitleFiles[0].PickCode != "9002" {
		t.Fatalf("SubtitleFiles[0].PickCode = %q, want %q", media.SubtitleFiles[0].PickCode, "9002")
	}
}

func TestRenameBaiduPanReadFileContentAppendsAccessTokenAndRedacts(t *testing.T) {
	setupRenameBugTestEnv(t)

	clientToken := "baidu-client-access-token-secret-xyz"

	t.Run("appends_access_token_when_dlink_missing_it", func(t *testing.T) {
		var gotAccessToken string
		var serverURL string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rest/2.0/xpan/multimedia":
				w.Header().Set("Content-Type", "application/json")
				dlink := fmt.Sprintf("%s/download/movie.nfo?sign=abc123", serverURL)
				_, _ = fmt.Fprintf(w, `{"errno":0,"list":[{"fs_id":456,"filename":"movie.nfo","dlink":%q}]}`, dlink)
			case "/download/movie.nfo":
				gotAccessToken = r.URL.Query().Get("access_token")
				if gotAccessToken != clientToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "<movie><title>Test</title></movie>")
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		serverURL = server.URL
		defer server.Close()

		client := baidupan.NewBaiDuPanClientWithToken(clientToken)
		client.SetBaseURLs(server.URL, server.URL)
		client.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = client.Close() })

		content, err := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client).ReadFileContent("456")
		if err != nil {
			t.Fatalf("ReadFileContent failed: %v", err)
		}
		if gotAccessToken != clientToken {
			t.Fatalf("请求 dlink 时未附加 access_token：got=%q want=%q", gotAccessToken, clientToken)
		}
		if string(content) != "<movie><title>Test</title></movie>" {
			t.Fatalf("读取内容不符：%q", string(content))
		}
	})

	t.Run("redacts_appended_token_and_dlink_on_error", func(t *testing.T) {
		var logBuf bytes.Buffer
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}

		secretSign := "raw-sign-secret-999"
		var serverURL string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rest/2.0/xpan/multimedia":
				w.Header().Set("Content-Type", "application/json")
				dlink := fmt.Sprintf("%s/download/fail.nfo?sign=%s", serverURL, secretSign)
				_, _ = fmt.Fprintf(w, `{"errno":0,"list":[{"fs_id":789,"filename":"fail.nfo","dlink":%q}]}`, dlink)
			case "/download/fail.nfo":
				w.WriteHeader(http.StatusForbidden)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		serverURL = server.URL
		defer server.Close()

		client := baidupan.NewBaiDuPanClientWithToken(clientToken)
		client.SetBaseURLs(server.URL, server.URL)
		client.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = client.Close() })

		if _, err := NewRenameBaiduPan(t.Context(), &models.ScrapePath{}, client).ReadFileContent("789"); err == nil {
			t.Fatal("下载返回 403 时应返回错误")
		}
		logged := logBuf.String()
		if strings.Contains(logged, clientToken) || strings.Contains(logged, secretSign) || strings.Contains(logged, "access_token=") {
			t.Fatalf("错误日志泄露了 dlink 或 access_token：%s", logged)
		}
	})
}

func TestRenameOpenListCopyAndMovePreserveSourceBeforeTransfer(t *testing.T) {
	setupRenameBugTestEnv(t)

	type openListFS struct {
		mu           sync.Mutex
		files        map[string]string // normalized full path -> sign
		ops          []string
		failNextCopy bool
		failNextMove bool
	}

	newOpenListTestServer := func(t *testing.T, fs *openListFS) *openlist.Client {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fs.mu.Lock()
			defer fs.mu.Unlock()

			switch r.URL.Path {
			case "/api/fs/get":
				var req struct {
					Path string `json:"path"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				p := normalizeOpenListRemotePath(req.Path)
				if sign, ok := fs.files[p]; ok {
					base := filepath.Base(p)
					_, _ = fmt.Fprintf(w, `{"code":200,"message":"success","data":{"name":%q,"sign":%q}}`, base, sign)
					return
				}
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{}}`)
			case "/api/fs/copy":
				var req struct {
					SrcDir string   `json:"src_dir"`
					DstDir string   `json:"dst_dir"`
					Names  []string `json:"names"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				fs.ops = append(fs.ops, fmt.Sprintf("copy:%s->%s:%v", req.SrcDir, req.DstDir, req.Names))
				if fs.failNextCopy {
					fs.failNextCopy = false
					_, _ = io.WriteString(w, `{"code":500,"message":"transient copy failure"}`)
					return
				}
				for _, name := range req.Names {
					src := normalizeOpenListRemotePath(req.SrcDir + "/" + name)
					sign, ok := fs.files[src]
					if !ok {
						_, _ = fmt.Fprintf(w, `{"code":500,"message":"source not found: %s"}`, src)
						return
					}
					dst := normalizeOpenListRemotePath(req.DstDir + "/" + name)
					fs.files[dst] = sign + "-copy"
				}
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"tasks":[]}}`)
			case "/api/fs/move":
				var req struct {
					SrcDir string   `json:"src_dir"`
					DstDir string   `json:"dst_dir"`
					Names  []string `json:"names"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				fs.ops = append(fs.ops, fmt.Sprintf("move:%s->%s:%v", req.SrcDir, req.DstDir, req.Names))
				if fs.failNextMove {
					fs.failNextMove = false
					_, _ = io.WriteString(w, `{"code":500,"message":"transient move failure"}`)
					return
				}
				for _, name := range req.Names {
					src := normalizeOpenListRemotePath(req.SrcDir + "/" + name)
					sign, ok := fs.files[src]
					if !ok {
						_, _ = fmt.Fprintf(w, `{"code":500,"message":"source not found: %s"}`, src)
						return
					}
					delete(fs.files, src)
					dst := normalizeOpenListRemotePath(req.DstDir + "/" + name)
					fs.files[dst] = sign
				}
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"tasks":[]}}`)
			case "/api/fs/rename":
				var req struct {
					Path      string `json:"path"`
					Name      string `json:"name"`
					Overwrite bool   `json:"overwrite"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				src := normalizeOpenListRemotePath(req.Path)
				srcDir := path.Dir(src)
				oldName := path.Base(src)
				fs.ops = append(fs.ops, fmt.Sprintf("rename:%s:%s->%s", srcDir, oldName, req.Name))
				sign, ok := fs.files[src]
				if !ok {
					_, _ = fmt.Fprintf(w, `{"code":500,"message":"rename source not found: %s"}`, src)
					return
				}
				dst := normalizeOpenListRemotePath(srcDir + "/" + req.Name)
				if !req.Overwrite && dst != src {
					if _, exists := fs.files[dst]; exists {
						_, _ = fmt.Fprintf(w, `{"code":500,"message":"target already exists: %s"}`, dst)
						return
					}
				}
				delete(fs.files, src)
				fs.files[dst] = sign
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			case "/api/fs/batch_rename":
				var req struct {
					SrcDir        string `json:"src_dir"`
					RenameObjects []struct {
						SrcName string `json:"src_name"`
						NewName string `json:"new_name"`
					} `json:"rename_objects"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				for _, obj := range req.RenameObjects {
					fs.ops = append(fs.ops, fmt.Sprintf("rename:%s:%s->%s", req.SrcDir, obj.SrcName, obj.NewName))
					src := normalizeOpenListRemotePath(req.SrcDir + "/" + obj.SrcName)
					sign, ok := fs.files[src]
					if !ok {
						_, _ = fmt.Fprintf(w, `{"code":500,"message":"rename source not found: %s"}`, src)
						return
					}
					delete(fs.files, src)
					dst := normalizeOpenListRemotePath(req.SrcDir + "/" + obj.NewName)
					fs.files[dst] = sign
				}
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			default:
				_, _ = io.WriteString(w, `{"code":404,"message":"unexpected endpoint"}`)
			}
		}))
		t.Cleanup(server.Close)
		client := openlist.NewClient(0, server.URL, "u", "p", "tok")
		t.Cleanup(func() { _ = client.Close() })
		return client
	}

	t.Run("copy_leaves_source_untouched_and_supports_retry", func(t *testing.T) {
		fs := &openListFS{
			files:        map[string]string{"/src/Movie/raw.mkv": "orig-sign"},
			failNextCopy: true,
		}
		client := newOpenListTestServer(t, fs)
		movie := &models.Media{Name: "Movie"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeOpenList,
			RenameType:       models.RenameTypeCopy,
			PathId:           "/src/Movie",
			VideoFilename:    "raw.mkv",
			VideoExt:         ".mkv",
			NewVideoBaseName: "Movie (2024)",
			Media:            movie,
		}
		renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{}, client)

		// 首次复制失败后，源文件名称必须保持原样且未触发任何重命名。
		if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err == nil {
			t.Fatal("expected first copy attempt to fail")
		}
		if _, ok := fs.files["/src/Movie/raw.mkv"]; !ok {
			t.Fatalf("failed copy mutated source filename: files=%v", fs.files)
		}
		if len(fs.ops) != 1 || !strings.HasPrefix(fs.ops[0], "copy:/src/Movie->/dest/Movie (2024):[raw.mkv]") {
			t.Fatalf("unexpected ops after failed copy: %v", fs.ops)
		}

		// 重试必须成功，且源文件保持原名，目标文件已重命名。
		if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err != nil {
			t.Fatalf("retry copy failed: %v", err)
		}
		if _, ok := fs.files["/src/Movie/raw.mkv"]; !ok {
			t.Fatalf("copy mode must preserve original source filename: files=%v", fs.files)
		}
		if _, ok := fs.files["/src/Movie/Movie (2024).mkv"]; ok {
			t.Fatalf("copy mode must not rename source file in place: files=%v", fs.files)
		}
		if _, ok := fs.files["/dest/Movie (2024)/Movie (2024).mkv"]; !ok {
			t.Fatalf("expected renamed destination copy: files=%v", fs.files)
		}
		if movie.VideoFileId != "/dest/Movie (2024)/Movie (2024).mkv" || movie.VideoOpenListSign != "orig-sign-copy" {
			t.Fatalf("movie metadata mismatch: %+v", movie)
		}
	})

	t.Run("move_preserves_source_on_failure_and_renames_in_dest_on_retry", func(t *testing.T) {
		fs := &openListFS{
			files:        map[string]string{"/src/Movie/raw.mkv": "move-sign"},
			failNextMove: true,
		}
		client := newOpenListTestServer(t, fs)
		movie := &models.Media{Name: "MovieMove"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeOpenList,
			RenameType:       models.RenameTypeMove,
			PathId:           "/src/Movie",
			VideoFilename:    "raw.mkv",
			VideoExt:         ".mkv",
			NewVideoBaseName: "Movie (2024)",
			Media:            movie,
		}
		renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{}, client)

		if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err == nil {
			t.Fatal("expected first move attempt to fail")
		}
		if _, ok := fs.files["/src/Movie/raw.mkv"]; !ok {
			t.Fatalf("failed move mutated source filename: files=%v", fs.files)
		}

		if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err != nil {
			t.Fatalf("retry move failed: %v", err)
		}
		if _, ok := fs.files["/src/Movie/raw.mkv"]; ok {
			t.Fatalf("expected source file moved away: files=%v", fs.files)
		}
		if _, ok := fs.files["/dest/Movie (2024)/Movie (2024).mkv"]; !ok {
			t.Fatalf("expected renamed moved file in dest: files=%v", fs.files)
		}
	})

	t.Run("move_same_directory_renames_in_place_without_move_call", func(t *testing.T) {
		fs := &openListFS{
			files: map[string]string{"/same/Movie/raw.mkv": "same-sign"},
		}
		client := newOpenListTestServer(t, fs)
		movie := &models.Media{Name: "SameDir"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeOpenList,
			RenameType:       models.RenameTypeMove,
			PathId:           "/same/Movie",
			VideoFilename:    "raw.mkv",
			VideoExt:         ".mkv",
			NewVideoBaseName: "SameDir (2024)",
			Media:            movie,
		}
		renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{}, client)
		if err := renamer.RenameAndMove(mediaFile, "/same/Movie", "/same/Movie", "SameDir (2024).mkv"); err != nil {
			t.Fatalf("same-dir move failed: %v", err)
		}
		for _, op := range fs.ops {
			if strings.HasPrefix(op, "move:") {
				t.Fatalf("same-dir rename should not issue move request: ops=%v", fs.ops)
			}
		}
		if _, ok := fs.files["/same/Movie/SameDir (2024).mkv"]; !ok {
			t.Fatalf("expected in-place renamed file: files=%v", fs.files)
		}
	})

	t.Run("subtitle_rename_persists_posix_paths_and_supports_rollback", func(t *testing.T) {
		for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			t.Run(string(renameType), func(t *testing.T) {
				fs := &openListFS{
					files: map[string]string{
						"/src/Movie/raw.mkv":    "vid-sign",
						"/src/Movie/raw.zh.srt": "sub-sign",
					},
				}
				client := newOpenListTestServer(t, fs)
				movie := &models.Media{Name: "SubMovie"}
				if err := db.Db.Create(movie).Error; err != nil {
					t.Fatal(err)
				}
				sub := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: "/src/Movie/raw.zh.srt", PickCode: "/src/Movie/raw.zh.srt"}
				mediaFile := &models.ScrapeMediaFile{
					MediaType:        models.MediaTypeMovie,
					SourceType:       models.SourceTypeOpenList,
					RenameType:       renameType,
					PathId:           "/src/Movie",
					VideoFilename:    "raw.mkv",
					VideoExt:         ".mkv",
					NewVideoBaseName: "Movie (2024)",
					MediaFiles: models.MediaFiles{
						SubtitleFiles:    []*models.MediaMetaFiles{sub},
						SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
					},
					Media: movie,
				}
				renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{}, client)
				if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err != nil {
					t.Fatalf("RenameAndMove(%s) failed: %v", renameType, err)
				}

				wantSubPath := "/dest/Movie (2024)/Movie (2024).zh.srt"
				if len(movie.SubtitleFiles) != 1 ||
					movie.SubtitleFiles[0].FileName != "Movie (2024).zh.srt" ||
					movie.SubtitleFiles[0].FileId != wantSubPath ||
					movie.SubtitleFiles[0].PickCode != wantSubPath {
					t.Fatalf("内存 SubtitleFiles 未更新为重命名后的 POSIX 路径：%+v", movie.SubtitleFiles)
				}
				var persisted models.Media
				if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
					t.Fatal(err)
				}
				persisted.DecodeJson()
				if len(persisted.SubtitleFiles) != 1 ||
					persisted.SubtitleFiles[0].FileName != "Movie (2024).zh.srt" ||
					persisted.SubtitleFiles[0].FileId != wantSubPath ||
					persisted.SubtitleFiles[0].PickCode != wantSubPath ||
					strings.Contains(persisted.SubtitleFiles[0].FileId, "\\") {
					t.Fatalf("落库 SubtitleFiles 路径/名称异常：%+v", persisted.SubtitleFiles)
				}

				// 使用落库后的字幕 FileId 执行 MoveFiles + Rename 回滚（仅在 move 模式验证回到空源目录）。
				if renameType == models.RenameTypeMove {
					if err := renamer.MoveFiles(models.MoveNewFileToSourceFile{
						FileId: persisted.SubtitleFiles[0].FileId,
						PathId: "/src/Movie",
					}); err != nil {
						t.Fatalf("回滚移动字幕失败：%v", err)
					}
					if err := renamer.Rename("/src/Movie/Movie (2024).zh.srt", "raw.zh.srt"); err != nil {
						t.Fatalf("回滚重命名字幕失败：%v", err)
					}
					if _, ok := fs.files["/src/Movie/raw.zh.srt"]; !ok {
						t.Fatalf("回滚后源字幕未恢复到原路径：files=%v", fs.files)
					}
				}
			})
		}
	})

	t.Run("existing_dest_video_rejects_unrelated_and_allows_same_location", func(t *testing.T) {
		for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			t.Run("unrelated_conflict_"+string(renameType), func(t *testing.T) {
				fs := &openListFS{
					files: map[string]string{
						"/src/Movie/raw.mkv":                  "src-vid-sign",
						"/src/Movie/raw.zh.srt":               "src-sub-sign",
						"/dest/Movie (2024)/Movie (2024).mkv": "existing-dest-sign",
					},
				}
				client := newOpenListTestServer(t, fs)
				movie := &models.Media{Name: "ExistingDestConflict"}
				if err := db.Db.Create(movie).Error; err != nil {
					t.Fatal(err)
				}
				sub := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: "/src/Movie/raw.zh.srt", PickCode: "/src/Movie/raw.zh.srt"}
				mediaFile := &models.ScrapeMediaFile{
					MediaType:        models.MediaTypeMovie,
					SourceType:       models.SourceTypeOpenList,
					RenameType:       renameType,
					PathId:           "/src/Movie",
					VideoFilename:    "raw.mkv",
					VideoExt:         ".mkv",
					NewVideoBaseName: "Movie (2024)",
					MediaFiles: models.MediaFiles{
						SubtitleFiles:    []*models.MediaMetaFiles{sub},
						SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
					},
					Media: movie,
				}
				renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{}, client)
				if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err == nil {
					t.Fatalf("RenameAndMove(%s) 面对不同目标视频必须报冲突错误", renameType)
				}
				if len(fs.ops) != 0 {
					t.Fatalf("目标冲突时不应执行任何文件变更操作，实际：%v", fs.ops)
				}
				if _, ok := fs.files["/src/Movie/raw.mkv"]; !ok {
					t.Fatalf("冲突时不应删除源视频：files=%v", fs.files)
				}
				if fs.files["/dest/Movie (2024)/Movie (2024).mkv"] != "existing-dest-sign" {
					t.Fatalf("冲突时不应覆盖既有目标视频：files=%v", fs.files)
				}
				var persisted models.Media
				if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
					t.Fatal(err)
				}
				if persisted.VideoFileId != "" {
					t.Fatalf("冲突时不得绑定既有无关目标视频到 DB：%+v", persisted)
				}
			})

			t.Run("same_location_idempotent_"+string(renameType), func(t *testing.T) {
				fs := &openListFS{
					files: map[string]string{
						"/dest/Movie (2024)/Movie (2024).mkv":    "existing-dest-sign",
						"/dest/Movie (2024)/Movie (2024).zh.srt": "sub-sign",
					},
				}
				client := newOpenListTestServer(t, fs)
				movie := &models.Media{Name: "SameLocation"}
				if err := db.Db.Create(movie).Error; err != nil {
					t.Fatal(err)
				}
				sub := &models.MediaMetaFiles{FileName: "Movie (2024).zh.srt", FileId: "/dest/Movie (2024)/Movie (2024).zh.srt", PickCode: "/dest/Movie (2024)/Movie (2024).zh.srt"}
				mediaFile := &models.ScrapeMediaFile{
					MediaType:        models.MediaTypeMovie,
					SourceType:       models.SourceTypeOpenList,
					RenameType:       renameType,
					PathId:           "/dest/Movie (2024)",
					VideoFilename:    "Movie (2024).mkv",
					VideoExt:         ".mkv",
					NewVideoBaseName: "Movie (2024)",
					MediaFiles: models.MediaFiles{
						SubtitleFiles:    []*models.MediaMetaFiles{sub},
						SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
					},
					Media: movie,
				}
				renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{}, client)
				if err := renamer.RenameAndMove(mediaFile, "/dest/Movie (2024)", "/dest/Movie (2024)", "Movie (2024).mkv"); err != nil {
					t.Fatalf("RenameAndMove(%s) 同位置幂等不应失败：%v", renameType, err)
				}
				for _, op := range fs.ops {
					if strings.Contains(op, "Movie (2024).mkv") {
						t.Fatalf("同位置视频不应重复搬运或重命名，实际操作：%v", fs.ops)
					}
				}
				var persisted models.Media
				if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
					t.Fatal(err)
				}
				persisted.DecodeJson()
				wantVideoPath := "/dest/Movie (2024)/Movie (2024).mkv"
				if persisted.VideoFileId != wantVideoPath || persisted.VideoPickCode != wantVideoPath || persisted.VideoOpenListSign != "existing-dest-sign" {
					t.Fatalf("同位置视频 DB 未落库元数据：%+v", persisted)
				}
			})
		}
	})
}

func TestRenameLocalExistingDestVideoStillPersistsAndTransfersSubtitles(t *testing.T) {
	setupRenameBugTestEnv(t)

	for _, renameType := range []models.RenameType{
		models.RenameTypeMove,
		models.RenameTypeCopy,
		models.RenameTypeHardSymlink,
		models.RenameTypeSoftSymlink,
	} {
		t.Run("unrelated_conflict_"+string(renameType), func(t *testing.T) {
			root := t.TempDir()
			if renameType == models.RenameTypeSoftSymlink {
				probeTarget := filepath.Join(root, "probe-target")
				if err := os.WriteFile(probeTarget, []byte("ok"), 0o600); err != nil {
					t.Fatal(err)
				}
				testfs.Symlink(t, probeTarget, filepath.Join(root, "probe-link"))
			}

			srcDir := filepath.Join(root, "src")
			destDir := filepath.Join(root, "dest")
			if err := os.MkdirAll(srcDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(destDir, 0o755); err != nil {
				t.Fatal(err)
			}

			srcVideo := filepath.Join(srcDir, "raw.mkv")
			srcSub := filepath.Join(srcDir, "raw.zh.srt")
			destVideo := filepath.Join(destDir, "Movie (2024).mkv")
			if err := os.WriteFile(srcVideo, []byte("source-video"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(srcSub, []byte("subtitle-body"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(destVideo, []byte("existing-dest-video"), 0o644); err != nil {
				t.Fatal(err)
			}

			movie := &models.Media{Name: "LocalExistingConflict"}
			if err := db.Db.Create(movie).Error; err != nil {
				t.Fatal(err)
			}
			sub := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: srcSub, PickCode: srcSub}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:        models.MediaTypeMovie,
				SourceType:       models.SourceTypeLocal,
				RenameType:       renameType,
				Path:             srcDir,
				PathId:           srcDir,
				VideoFilename:    "raw.mkv",
				VideoExt:         ".mkv",
				NewVideoBaseName: "Movie (2024)",
				MediaFiles: models.MediaFiles{
					SubtitleFiles:    []*models.MediaMetaFiles{sub},
					SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
				},
				Media: movie,
			}

			renamer := NewRenameLocal(t.Context(), &models.ScrapePath{})
			if err := renamer.RenameAndMove(mediaFile, destDir, destDir, "Movie (2024).mkv"); err == nil {
				t.Fatalf("RenameLocal.RenameAndMove(%s) 面对不同既有目标文件应报冲突错误", renameType)
			}

			// 源视频与既有目标视频内容均不得丢失或被覆盖，且 DB 不得劫持既有目标文件。
			srcBytes, err := os.ReadFile(srcVideo)
			if err != nil || string(srcBytes) != "source-video" {
				t.Fatalf("源视频不应被删除或修改：content=%q err=%v", string(srcBytes), err)
			}
			destBytes, err := os.ReadFile(destVideo)
			if err != nil || string(destBytes) != "existing-dest-video" {
				t.Fatalf("既有目标视频不应被覆盖：content=%q err=%v", string(destBytes), err)
			}
			var persisted models.Media
			if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
				t.Fatal(err)
			}
			if persisted.VideoFileId != "" {
				t.Fatalf("冲突时不得持久化既有目标 VideoFileId：got=%q", persisted.VideoFileId)
			}
		})

		t.Run("same_file_idempotent_"+string(renameType), func(t *testing.T) {
			root := t.TempDir()
			if renameType == models.RenameTypeSoftSymlink {
				probeTarget := filepath.Join(root, "probe-target")
				if err := os.WriteFile(probeTarget, []byte("ok"), 0o600); err != nil {
					t.Fatal(err)
				}
				testfs.Symlink(t, probeTarget, filepath.Join(root, "probe-link"))
			}

			srcDir := filepath.Join(root, "src")
			destDir := filepath.Join(root, "dest")
			if err := os.MkdirAll(srcDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(destDir, 0o755); err != nil {
				t.Fatal(err)
			}

			var srcVideo, srcSub, destVideo, destSub, videoName string
			switch renameType {
			case models.RenameTypeMove, models.RenameTypeCopy:
				srcDir = destDir
				videoName = "Movie (2024).mkv"
				srcVideo = filepath.Join(destDir, videoName)
				destVideo = srcVideo
				srcSub = filepath.Join(srcDir, "Movie (2024).zh.srt")
				destSub = srcSub
				if err := os.WriteFile(srcVideo, []byte("source-video"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(srcSub, []byte("subtitle-body"), 0o644); err != nil {
					t.Fatal(err)
				}
			case models.RenameTypeHardSymlink:
				videoName = "raw.mkv"
				srcVideo = filepath.Join(srcDir, videoName)
				destVideo = filepath.Join(destDir, "Movie (2024).mkv")
				srcSub = filepath.Join(srcDir, "raw.zh.srt")
				destSub = filepath.Join(destDir, "Movie (2024).zh.srt")
				if err := os.WriteFile(srcVideo, []byte("source-video"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(srcSub, []byte("subtitle-body"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(srcVideo, destVideo); err != nil {
					t.Fatal(err)
				}
			case models.RenameTypeSoftSymlink:
				videoName = "raw.mkv"
				srcVideo = filepath.Join(srcDir, videoName)
				destVideo = filepath.Join(destDir, "Movie (2024).mkv")
				srcSub = filepath.Join(srcDir, "raw.zh.srt")
				destSub = filepath.Join(destDir, "Movie (2024).zh.srt")
				if err := os.WriteFile(srcVideo, []byte("source-video"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(srcSub, []byte("subtitle-body"), 0o644); err != nil {
					t.Fatal(err)
				}
				testfs.Symlink(t, srcVideo, destVideo)
			}

			movie := &models.Media{Name: "LocalExistingSame"}
			if err := db.Db.Create(movie).Error; err != nil {
				t.Fatal(err)
			}
			sub := &models.MediaMetaFiles{FileName: filepath.Base(srcSub), FileId: srcSub, PickCode: srcSub}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:        models.MediaTypeMovie,
				SourceType:       models.SourceTypeLocal,
				RenameType:       renameType,
				Path:             srcDir,
				PathId:           srcDir,
				VideoFilename:    videoName,
				VideoExt:         ".mkv",
				NewVideoBaseName: "Movie (2024)",
				MediaFiles: models.MediaFiles{
					SubtitleFiles:    []*models.MediaMetaFiles{sub},
					SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
				},
				Media: movie,
			}

			renamer := NewRenameLocal(t.Context(), &models.ScrapePath{})
			if err := renamer.RenameAndMove(mediaFile, destDir, destDir, "Movie (2024).mkv"); err != nil {
				t.Fatalf("RenameLocal.RenameAndMove(%s) 同文件幂等不应失败：%v", renameType, err)
			}

			subBytes, err := os.ReadFile(destSub)
			if err != nil || string(subBytes) != "subtitle-body" {
				t.Fatalf("目标字幕未成功保留/转移：content=%q err=%v", string(subBytes), err)
			}
			var persisted models.Media
			if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
				t.Fatal(err)
			}
			persisted.DecodeJson()
			if persisted.VideoFileId != destVideo || persisted.VideoPickCode != destVideo {
				t.Fatalf("DB 未持久化 VideoFileId/VideoPickCode：got=(%q, %q) want=%q", persisted.VideoFileId, persisted.VideoPickCode, destVideo)
			}
			if len(persisted.SubtitleFiles) != 1 || persisted.SubtitleFiles[0].FileName != "Movie (2024).zh.srt" || persisted.SubtitleFiles[0].FileId != destSub {
				t.Fatalf("DB 未持久化字幕记录：%+v", persisted.SubtitleFiles)
			}
		})
	}

	t.Run("move_same_source_and_dest_never_deletes_video", func(t *testing.T) {
		dir := t.TempDir()
		videoPath := filepath.Join(dir, "Movie (2024).mkv")
		subPath := filepath.Join(dir, "Movie (2024).zh.srt")
		if err := os.WriteFile(videoPath, []byte("keep-me"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(subPath, []byte("keep-sub"), 0o644); err != nil {
			t.Fatal(err)
		}
		movie := &models.Media{Name: "SamePath"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		sub := &models.MediaMetaFiles{FileName: "Movie (2024).zh.srt", FileId: subPath, PickCode: subPath}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:        models.MediaTypeMovie,
			SourceType:       models.SourceTypeLocal,
			RenameType:       models.RenameTypeMove,
			Path:             dir,
			PathId:           dir,
			VideoFilename:    "Movie (2024).mkv",
			VideoExt:         ".mkv",
			NewVideoBaseName: "Movie (2024)",
			MediaFiles: models.MediaFiles{
				SubtitleFiles:    []*models.MediaMetaFiles{sub},
				SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{sub}),
			},
			Media: movie,
		}
		if err := NewRenameLocal(t.Context(), &models.ScrapePath{}).RenameAndMove(mediaFile, dir, dir, "Movie (2024).mkv"); err != nil {
			t.Fatalf("same-path RenameAndMove failed: %v", err)
		}
		gotVideo, err := os.ReadFile(videoPath)
		if err != nil || string(gotVideo) != "keep-me" {
			t.Fatalf("同路径 Move 破坏了源视频：content=%q err=%v", string(gotVideo), err)
		}
		if movie.VideoFileId != videoPath || len(movie.SubtitleFiles) != 1 || movie.SubtitleFiles[0].FileId != subPath {
			t.Fatalf("同路径 Move 未保留元数据：video=%q subs=%+v", movie.VideoFileId, movie.SubtitleFiles)
		}
	})
}

func TestRename115RootChildDeleteAndCleanup(t *testing.T) {
	setupRenameBugTestEnv(t)

	type delCall struct {
		fileIDs  string
		parentID string
	}

	t.Run("remove_media_source_path_direct_child_of_root", func(t *testing.T) {
		for _, sourcePath := range []string{"/MovieDir", `\MovieDir`} {
			t.Run(sourcePath, func(t *testing.T) {
				var (
					mu          sync.Mutex
					delCalls    []delCall
					detailPaths []string
				)
				transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
					if req.Body != nil {
						bodyBytes, _ := io.ReadAll(req.Body)
						req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
					}
					_ = req.ParseForm()
					mu.Lock()
					defer mu.Unlock()
					switch {
					case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
						return `{"state":true,"code":0,"count":0,"data":[]}`, nil
					case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
						detailPaths = append(detailPaths, req.FormValue("path"))
						return `{"state":false,"code":404,"message":"unexpected get_info"}`, nil
					case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
						delCalls = append(delCalls, delCall{
							fileIDs:  req.FormValue("file_ids"),
							parentID: req.FormValue("parent_id"),
						})
						return `{"state":true,"code":0,"data":[]}`, nil
					default:
						return `{"state":true,"code":0}`, nil
					}
				}}
				client := v115open.NewClient(1, "app", "token", "refresh")
				client.SetTransport(transport)

				sp := &models.ScrapePath{SourceType: models.SourceType115, SourcePath: "/", SourcePathId: "0"}
				mediaFile := &models.ScrapeMediaFile{
					MediaType:    models.MediaTypeMovie,
					SourceType:   models.SourceType115,
					SourcePath:   "/",
					SourcePathId: "0",
					Path:         sourcePath,
					PathId:       "2001",
				}
				if err := NewRename115(t.Context(), sp, client).RemoveMediaSourcePath(mediaFile, sp); err != nil {
					t.Fatalf("RemoveMediaSourcePath(%q) failed: %v", sourcePath, err)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(detailPaths) != 0 {
					t.Fatalf("根目录直接子项不应请求父目录 GetFsDetailByPath：%v", detailPaths)
				}
				if len(delCalls) != 1 || delCalls[0].fileIDs != "2001" || delCalls[0].parentID != "0" {
					t.Fatalf("Del 调用参数异常：%+v", delCalls)
				}
			})
		}
	})

	t.Run("check_and_delete_files_direct_child_of_root", func(t *testing.T) {
		var (
			mu          sync.Mutex
			delCalls    []delCall
			detailPaths []string
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				p := req.FormValue("path")
				detailPaths = append(detailPaths, p)
				switch p {
				case "/poster.jpg":
					return `{"state":true,"code":0,"data":{"file_id":"3001","file_name":"poster.jpg"}}`, nil
				case "/movie.nfo":
					return `{"state":true,"code":0,"data":{"file_id":"3002","file_name":"movie.nfo"}}`, nil
				default:
					return `{"state":false,"code":404,"message":"not found"}`, nil
				}
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				delCalls = append(delCalls, delCall{
					fileIDs:  req.FormValue("file_ids"),
					parentID: req.FormValue("parent_id"),
				})
				return `{"state":true,"code":0,"data":[]}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}
		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)

		files := []models.WillDeleteFile{
			{FullFilePath: "/poster.jpg"},
			{FullFilePath: `\movie.nfo`},
		}
		if err := NewRename115(t.Context(), &models.ScrapePath{}, client).CheckAndDeleteFiles(nil, files); err != nil {
			t.Fatalf("CheckAndDeleteFiles failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(detailPaths) != 2 || detailPaths[0] != "/poster.jpg" || detailPaths[1] != "/movie.nfo" {
			t.Fatalf("仅应查询文件本身详情，不应查询根目录：%v", detailPaths)
		}
		if len(delCalls) != 2 ||
			delCalls[0].fileIDs != "3001" || delCalls[0].parentID != "0" ||
			delCalls[1].fileIDs != "3002" || delCalls[1].parentID != "0" {
			t.Fatalf("Del 调用参数异常：%+v", delCalls)
		}
	})

	t.Run("delete_dir_direct_child_of_root", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			dirPath string
			dirID   string
		}{
			{name: "posix_root_child", dirPath: "/Demo Movie (2024)", dirID: "4001"},
			{name: "backslash_root_child", dirPath: `\Demo Movie (2024)`, dirID: "4002"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var (
					mu          sync.Mutex
					delCalls    []delCall
					detailPaths []string
				)
				transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
					if req.Body != nil {
						bodyBytes, _ := io.ReadAll(req.Body)
						req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
					}
					_ = req.ParseForm()
					mu.Lock()
					defer mu.Unlock()
					switch {
					case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
						detailPaths = append(detailPaths, req.FormValue("path"))
						return `{"state":false,"code":404,"message":"unexpected get_info"}`, nil
					case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
						delCalls = append(delCalls, delCall{
							fileIDs:  req.FormValue("file_ids"),
							parentID: req.FormValue("parent_id"),
						})
						return `{"state":true,"code":0,"data":[]}`, nil
					default:
						return `{"state":true,"code":0}`, nil
					}
				}}
				client := v115open.NewClient(1, "app", "token", "refresh")
				client.SetTransport(transport)

				if err := NewRename115(t.Context(), &models.ScrapePath{}, client).DeleteDir(tc.dirPath, tc.dirID); err != nil {
					t.Fatalf("DeleteDir(%q, %q) failed: %v", tc.dirPath, tc.dirID, err)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(detailPaths) != 0 {
					t.Fatalf("根目录直接子目录不应请求父目录 GetFsDetailByPath：%v", detailPaths)
				}
				if len(delCalls) != 1 || delCalls[0].fileIDs != tc.dirID || delCalls[0].parentID != "0" {
					t.Fatalf("Del 调用参数异常：%+v", delCalls)
				}
			})
		}
	})

	t.Run("delete_dir_errors_on_empty_parent_or_root_path", func(t *testing.T) {
		var delCalls int
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				return `{"state":true,"code":0,"data":[]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				delCalls++
				return `{"state":true,"code":0,"data":[]}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}
		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		renamer := NewRename115(t.Context(), &models.ScrapePath{}, client)

		if err := renamer.DeleteDir("/nested/child", "5001"); err == nil {
			t.Fatal("父目录详情为空时 DeleteDir 应返回显式错误")
		}
		if err := renamer.DeleteDir("/", "0"); err == nil {
			t.Fatal("根目录路径 DeleteDir 应返回显式错误")
		}
		if err := renamer.DeleteDir(`\`, "0"); err == nil {
			t.Fatal("反斜杠根目录路径 DeleteDir 应返回显式错误")
		}
		if delCalls != 0 {
			t.Fatalf("非法或父目录缺失场景禁止调用 Del，实际调用 %d 次", delCalls)
		}
	})
}

func TestRenameOpenListMoveAndCopyErrorDoesNotPersistPhantomSubsOrRenameNfo(t *testing.T) {
	for _, tc := range []struct {
		name       string
		renameType models.RenameType
		transferEP string
	}{
		{name: "move_failure", renameType: models.RenameTypeMove, transferEP: "/api/fs/move"},
		{name: "copy_failure", renameType: models.RenameTypeCopy, transferEP: "/api/fs/copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupRenameBugTestEnv(t)

			var (
				mu               sync.Mutex
				videoTransferred bool
				renameCalls      []string
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body, _ := io.ReadAll(r.Body)
				switch r.URL.Path {
				case "/api/fs/get":
					var req struct {
						Path string `json:"path"`
					}
					_ = json.Unmarshal(body, &req)
					mu.Lock()
					transferred := videoTransferred
					mu.Unlock()
					if transferred && strings.HasSuffix(req.Path, "NewName.mkv") {
						_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"name":"NewName.mkv","sign":"sig-1"}}`)
						return
					}
					_, _ = io.WriteString(w, `{"code":404,"message":"object not found"}`)
				case tc.transferEP:
					var req struct {
						Names []string `json:"names"`
					}
					_ = json.Unmarshal(body, &req)
					// Fail subtitle and NFO transfer with non-canceled API error (403).
					if len(req.Names) > 0 && (strings.HasSuffix(req.Names[0], ".srt") || strings.HasSuffix(req.Names[0], ".nfo")) {
						_, _ = io.WriteString(w, `{"code":403,"message":"permission denied"}`)
						return
					}
					if len(req.Names) > 0 && strings.HasSuffix(req.Names[0], ".mkv") {
						mu.Lock()
						videoTransferred = true
						mu.Unlock()
					}
					_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
				case "/api/fs/rename":
					var req struct {
						Path string `json:"path"`
						Name string `json:"name"`
					}
					_ = json.Unmarshal(body, &req)
					if !strings.HasSuffix(req.Path, ".mkv") {
						mu.Lock()
						renameCalls = append(renameCalls, req.Path+"->"+req.Name)
						mu.Unlock()
					}
					_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
				default:
					_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
				}
			}))
			defer server.Close()

			client := openlist.NewClient(1, server.URL, "", "", "test-token")
			t.Cleanup(func() { _ = client.Close() })

			movie := &models.Media{Name: "NewName"}
			if err := db.Db.Create(movie).Error; err != nil {
				t.Fatal(err)
			}
			subs := []*models.MediaMetaFiles{
				{FileName: "OldName.zh.srt", FileId: "/src/Dir/OldName.zh.srt"},
				{FileName: "OldName.en.srt", FileId: "/src/Dir/OldName.en.srt"},
			}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:        models.MediaTypeOther,
				ScrapeType:       models.ScrapeTypeOnlyRename,
				SourceType:       models.SourceTypeOpenList,
				RenameType:       tc.renameType,
				PathId:           "/src/Dir",
				VideoFilename:    "OldName.mkv",
				VideoExt:         ".mkv",
				NewVideoBaseName: "NewName",
				MediaFiles: models.MediaFiles{
					SubtitleFileJson: helpers.JsonString(subs),
					NfoFileId:        "/src/Dir/OldName.nfo",
					NfoFileName:      "OldName.nfo",
				},
				Media: movie,
			}

			renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, client)
			if err := renamer.RenameAndMove(mediaFile, "/dest/Dir", "/dest/Dir", "NewName.mkv"); err != nil {
				t.Fatalf("RenameAndMove unexpected error: %v", err)
			}

			var persisted models.Media
			if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
				t.Fatal(err)
			}
			persisted.DecodeJson()
			if len(persisted.SubtitleFiles) != 0 {
				t.Fatalf("failed subtitle transfer must not persist phantom subtitle paths: got=%+v", persisted.SubtitleFiles)
			}
			mu.Lock()
			gotRenames := append([]string(nil), renameCalls...)
			mu.Unlock()
			if len(gotRenames) != 0 {
				t.Fatalf("failed subtitle/NFO transfer must not call RenameContext: got=%v", gotRenames)
			}
		})
	}
}

func TestRename115MoveDecodesSubtitlesAndGuardsFailedMove(t *testing.T) {
	setupRenameBugTestEnv(t)

	var (
		mu        sync.Mutex
		renamedID []string
	)
	transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
		if req.Body != nil {
			bodyBytes, _ := io.ReadAll(req.Body)
			req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		}
		_ = req.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
			return `{"state":false,"code":404,"message":"not found"}`, nil
		case strings.HasSuffix(req.URL.Path, "/open/ufile/move"):
			fid := req.FormValue("file_ids")
			// Fail 1st subtitle (1002) and NFO (1004) move; succeed video (1001) and 2nd subtitle (1003) move.
			if fid == "1002" || fid == "1004" {
				return `{"state":false,"code":500,"message":"move failed"}`, nil
			}
			return `{"state":true,"code":0}`, nil
		case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
			renamedID = append(renamedID, req.FormValue("file_id")+"->"+req.FormValue("file_name"))
			return `{"state":true,"code":0}`, nil
		default:
			return `{"state":true,"code":0}`, nil
		}
	}}

	client := v115open.NewClient(1, "app", "token", "refresh")
	client.SetTransport(transport)
	t.Cleanup(func() { _ = client.Close() })

	movie := &models.Media{Name: "NewName"}
	if err := db.Db.Create(movie).Error; err != nil {
		t.Fatal(err)
	}
	subs := []*models.MediaMetaFiles{
		{FileName: "OldName.zh.srt", FileId: "1002", PickCode: "pk-sub-1"},
		{FileName: "OldName.en.srt", FileId: "1003", PickCode: "pk-sub-2"},
	}
	mediaFile := &models.ScrapeMediaFile{
		MediaType:        models.MediaTypeOther,
		ScrapeType:       models.ScrapeTypeOnlyRename,
		SourceType:       models.SourceType115,
		RenameType:       models.RenameTypeMove,
		Path:             "/src/Other",
		VideoFilename:    "OldName.mkv",
		VideoFileId:      "1001",
		VideoPickCode:    "vid-pk",
		VideoExt:         ".mkv",
		NewVideoBaseName: "NewName",
		MediaFiles: models.MediaFiles{
			// Leave SubtitleFiles empty to verify move() calls DecodeJson().
			SubtitleFileJson: helpers.JsonString(subs),
			NfoFileId:        "1004",
			NfoFileName:      "OldName.nfo",
		},
		Media: movie,
	}

	renamer := NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, client)
	if err := renamer.RenameAndMove(mediaFile, "/dest/Other", "3001", "NewName.mkv"); err != nil {
		t.Fatalf("Rename115.move failed: %v", err)
	}

	var persisted models.Media
	if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
		t.Fatal(err)
	}
	persisted.DecodeJson()
	if len(persisted.SubtitleFiles) != 1 || persisted.SubtitleFiles[0].FileId != "1003" || persisted.SubtitleFiles[0].FileName != "NewName.en.srt" {
		t.Fatalf("only succeeded subtitle move should be persisted: got=%+v", persisted.SubtitleFiles)
	}

	mu.Lock()
	gotRenames := append([]string(nil), renamedID...)
	mu.Unlock()
	for _, r := range gotRenames {
		if strings.HasPrefix(r, "1002") || strings.HasPrefix(r, "1004") {
			t.Fatalf("failed Move must never trigger in-place ReName: got=%v", gotRenames)
		}
	}
	if len(gotRenames) != 2 || gotRenames[0] != "1001->NewName.mkv" || gotRenames[1] != "1003->NewName.en.srt" {
		t.Fatalf("unexpected 115 ReName calls: got=%v", gotRenames)
	}
}

func TestCloudRenameInspectDirDetectsVideoSubdirNotExistAndErrors(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("baidupan_inspect_dir_cases", func(t *testing.T) {
		var mode string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch mode {
			case "video":
				_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":1,"server_filename":"sibling.mkv","isdir":0}]}`)
			case "subdir":
				_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":2,"server_filename":"Season 2","isdir":1}]}`)
			case "not_exist":
				_, _ = io.WriteString(w, `{"errno":-9,"errmsg":"file does not exist"}`)
			case "error":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"errno":500}`)
			default:
				_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":3,"server_filename":"poster.jpg","isdir":0}]}`)
			}
		}))
		defer server.Close()

		client := baidupan.NewBaiDuPanClientWithToken("tok")
		client.SetBaseURLs(server.URL, server.URL)
		client.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = client.Close() })
		// Empty VideoExtList intentionally verifies built-in default video ext detection.
		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeBaiduPan}, client)

		mode = "video"
		if hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "/dest/Show"); err != nil || !hasVid || hasDir {
			t.Fatalf("video case: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		mode = "subdir"
		if hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "/dest/Show"); err != nil || hasVid || !hasDir {
			t.Fatalf("subdir case: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		mode = "meta_only"
		if hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "/dest/Show"); err != nil || hasVid || hasDir {
			t.Fatalf("meta_only case: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		mode = "not_exist"
		if _, _, err := renamer.InspectDir("/dest/Show", "/dest/Show"); !os.IsNotExist(err) {
			t.Fatalf("not_exist case should map errno -9 to os.ErrNotExist, got %v", err)
		}
		mode = "error"
		if _, _, err := renamer.InspectDir("/dest/Show", "/dest/Show"); err == nil || os.IsNotExist(err) {
			t.Fatalf("server error should fail closed with non-NotExist error, got %v", err)
		}
	})

	t.Run("openlist_inspect_dir_cases", func(t *testing.T) {
		var mode string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch mode {
			case "video":
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":1,"content":[{"name":"other.mp4","is_dir":false}]}}`)
			case "not_exist":
				_, _ = io.WriteString(w, `{"code":500,"message":"object not found"}`)
			case "error":
				_, _ = io.WriteString(w, `{"code":403,"message":"forbidden"}`)
			default:
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":0,"content":[]}}`)
			}
		}))
		defer server.Close()

		client := openlist.NewClient(1, server.URL, "", "", "tok")
		t.Cleanup(func() { _ = client.Close() })
		renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, client)

		mode = "video"
		if hasVid, hasDir, err := renamer.InspectDir("/dest/Movie", "/dest/Movie"); err != nil || !hasVid || hasDir {
			t.Fatalf("video case: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		mode = "not_exist"
		if _, _, err := renamer.InspectDir("/dest/Movie", "/dest/Movie"); !os.IsNotExist(err) {
			t.Fatalf("not_exist case should map object not found to os.ErrNotExist, got %v", err)
		}
		mode = "error"
		if _, _, err := renamer.InspectDir("/dest/Movie", "/dest/Movie"); err == nil || os.IsNotExist(err) {
			t.Fatalf("forbidden error should fail closed, got %v", err)
		}
	})

	t.Run("v115_inspect_dir_and_delete_dir_empty_path_id", func(t *testing.T) {
		var (
			mu          sync.Mutex
			mode        string
			deletedIDs  []string
			deletedPids []string
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			mu.Lock()
			curMode := mode
			mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				p := req.FormValue("path")
				if curMode == "not_exist" {
					return `{"state":false,"code":430004,"message":"not found"}`, nil
				}
				if p == "/dest/Show" {
					return `{"state":true,"code":0,"data":{"file_id":"5001","file_name":"Show"}}`, nil
				}
				if p == "/dest" {
					return `{"state":true,"code":0,"data":{"file_id":"2001","file_name":"dest"}}`, nil
				}
				return `{"state":false,"code":430004,"message":"not found"}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				switch curMode {
				case "video":
					return `{"state":true,"code":0,"count":1,"data":[{"fid":"901","fn":"sibling.mkv","fc":"1"}]}`, nil
				case "subdir":
					return `{"state":true,"code":0,"count":1,"data":[{"fid":"902","fn":"Season 2","fc":"0"}]}`, nil
				case "not_exist":
					return `{"state":false,"code":430004,"message":"not found"}`, nil
				case "error":
					return `{"state":false,"code":500,"message":"internal error"}`, nil
				default:
					return `{"state":true,"code":0,"count":1,"data":[{"fid":"903","fn":"poster.jpg","fc":"1"}]}`, nil
				}
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				if curMode == "del_already_deleted" {
					return `{"state":false,"code":430004,"message":"not found"}`, nil
				}
				mu.Lock()
				deletedIDs = append(deletedIDs, req.FormValue("file_ids"))
				deletedPids = append(deletedPids, req.FormValue("parent_id"))
				mu.Unlock()
				return `{"state":true,"code":0,"data":[]}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		t.Cleanup(func() { _ = client.Close() })
		renamer := NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, client)

		mode = "video"
		if hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "5001"); err != nil || !hasVid || hasDir {
			t.Fatalf("v115 video case: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		mode = "subdir"
		if hasVid, hasDir, err := renamer.InspectDir("/dest/Show", ""); err != nil || hasVid || !hasDir {
			t.Fatalf("v115 subdir with empty dirID resolved via dirPath: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		mode = "meta_only"
		if hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "5001"); err != nil || hasVid || hasDir {
			t.Fatalf("v115 meta_only case: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		mode = "not_exist"
		if _, _, err := renamer.InspectDir("/dest/Show", "5001"); !os.IsNotExist(err) {
			t.Fatalf("v115 not_exist case should map to os.ErrNotExist, got %v", err)
		}
		mode = "error"
		if _, _, err := renamer.InspectDir("/dest/Show", "5001"); err == nil || os.IsNotExist(err) {
			t.Fatalf("v115 error case should fail closed with non-NotExist error, got %v", err)
		}

		// DeleteDir with empty pathId should resolve CID from dirPath and delete cleanly.
		mode = "meta_only"
		if err := renamer.DeleteDir("/dest/Show", ""); err != nil {
			t.Fatalf("v115 DeleteDir with empty pathId failed: %v", err)
		}
		mu.Lock()
		gotIDs := append([]string(nil), deletedIDs...)
		gotPids := append([]string(nil), deletedPids...)
		mu.Unlock()
		if len(gotIDs) != 1 || gotIDs[0] != "5001" || len(gotPids) != 1 || gotPids[0] != "2001" {
			t.Fatalf("v115 DeleteDir resolved wrong IDs: ids=%v pids=%v", gotIDs, gotPids)
		}

		// DeleteDir should map already-deleted error to os.ErrNotExist.
		mode = "del_already_deleted"
		if err := renamer.DeleteDir("/dest/Show", "5001"); !os.IsNotExist(err) {
			t.Fatalf("v115 DeleteDir already deleted should map to os.ErrNotExist, got %v", err)
		}
	})

	t.Run("nil_receiver_and_nil_client_fail_closed", func(t *testing.T) {
		var nilLocal *RenameLocal
		if _, _, err := nilLocal.InspectDir("/tmp", "/tmp"); err == nil {
			t.Fatal("nil RenameLocal.InspectDir should fail closed")
		}
		if _, _, err := (&Rename115{}).InspectDir("/dest", "5001"); err == nil {
			t.Fatal("nil client Rename115.InspectDir should fail closed")
		}
		if err := (&Rename115{}).DeleteDir("/dest", "5001"); err == nil {
			t.Fatal("nil client Rename115.DeleteDir should fail closed")
		}
		if _, _, err := (&RenameBaiduPan{}).InspectDir("/dest", "/dest"); err == nil {
			t.Fatal("nil client RenameBaiduPan.InspectDir should fail closed")
		}
		if _, _, err := (&RenameOpenList{}).InspectDir("/dest", "/dest"); err == nil {
			t.Fatal("nil client RenameOpenList.InspectDir should fail closed")
		}
	})
}

func TestRenameLocalCheckAndDeleteFilesRemovesDanglingSymlink(t *testing.T) {
	setupRenameBugTestEnv(t)

	root := t.TempDir()
	srcFile := filepath.Join(root, "source.mkv")
	if err := os.WriteFile(srcFile, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	destDir := filepath.Join(root, "dest")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(destDir, "Demo (2024).mkv")
	testfs.Symlink(t, srcFile, danglingLink)

	// Rename source file so destination symlink becomes dangling (mirrors SoftSymlink rollback).
	if err := os.Rename(srcFile, filepath.Join(root, "source-renamed.mkv")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(danglingLink); !os.IsNotExist(err) {
		t.Fatalf("expected dangling symlink os.Stat to fail with ErrNotExist, got %v", err)
	}
	if _, err := os.Lstat(danglingLink); err != nil {
		t.Fatalf("expected dangling symlink os.Lstat to succeed, got %v", err)
	}

	renamer := NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal})
	if err := renamer.CheckAndDeleteFiles(nil, []models.WillDeleteFile{{FullFilePath: danglingLink}}); err != nil {
		t.Fatalf("CheckAndDeleteFiles failed on dangling symlink: %v", err)
	}
	if _, err := os.Lstat(danglingLink); !os.IsNotExist(err) {
		t.Fatalf("dangling symlink must be removed by CheckAndDeleteFiles, Lstat err=%v", err)
	}
	hasVideo, hasSubdir, err := renamer.InspectDir(destDir, destDir)
	if err != nil || hasVideo || hasSubdir {
		t.Fatalf("destDir should be empty after dangling symlink removal: hasVideo=%v hasSubdir=%v err=%v", hasVideo, hasSubdir, err)
	}
}

func TestCloudRenameInspectDirStopsOnFirstPageWhenVideoOrSubdirFound(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("v115_inspect_dir_stops_on_first_page_while_remove_source_paginates", func(t *testing.T) {
		var (
			mu        sync.Mutex
			mode      string
			listCalls int
			delCalls  int
		)
		buildPage := func(firstItem map[string]any, size int) string {
			items := make([]map[string]any, size)
			items[0] = firstItem
			for i := 1; i < size; i++ {
				items[i] = map[string]any{
					"fid": fmt.Sprintf("meta-%d", i),
					"fn":  fmt.Sprintf("meta-%04d.nfo", i),
					"fc":  "1",
				}
			}
			b, _ := json.Marshal(map[string]any{
				"state": true,
				"code":  0,
				"count": size * 3,
				"data":  items,
			})
			return string(b)
		}
		videoPage := buildPage(map[string]any{"fid": "vid-1", "fn": "ep01.mkv", "fc": "1"}, rename115ListPageLimit)
		subdirPage := buildPage(map[string]any{"fid": "dir-1", "fn": "Season 2", "fc": "0"}, rename115ListPageLimit)

		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				listCalls++
				offset := req.URL.Query().Get("offset")
				switch mode {
				case "video":
					return videoPage, nil
				case "subdir":
					return subdirPage, nil
				case "remove_source_subdir_then_video":
					if offset == "" || offset == "0" {
						return subdirPage, nil
					}
					return `{"state":true,"code":0,"count":2300,"data":[{"fid":"vid-p2","fn":"page2.mkv","fc":"1"}]}`, nil
				default:
					return `{"state":true,"code":0,"count":0,"data":[]}`, nil
				}
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				delCalls++
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}

		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		t.Cleanup(func() { _ = client.Close() })
		sp := &models.ScrapePath{
			SourceType:            models.SourceType115,
			SourcePathId:          "root-cid",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		renamer := NewRename115(t.Context(), sp, client)

		mode = "video"
		listCalls = 0
		hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "5001")
		if err != nil || !hasVid || hasDir {
			t.Fatalf("v115 video early-exit: got (%v, %v, %v), want (true, false, nil)", hasVid, hasDir, err)
		}
		if listCalls != 1 {
			t.Fatalf("v115 InspectDir should stop on page 1 when video found, got %d list RPCs", listCalls)
		}

		mode = "subdir"
		listCalls = 0
		hasVid, hasDir, err = renamer.InspectDir("/dest/Show", "5001")
		if err != nil || hasVid || !hasDir {
			t.Fatalf("v115 subdir early-exit: got (%v, %v, %v), want (false, true, nil)", hasVid, hasDir, err)
		}
		if listCalls != 1 {
			t.Fatalf("v115 InspectDir should stop on page 1 when subdir found, got %d list RPCs", listCalls)
		}

		// RemoveMediaSourcePath must keep stopOnAny=false so a movie dir with a subdir on page 1 still scans page 2 for videos.
		mode = "remove_source_subdir_then_video"
		listCalls = 0
		delCalls = 0
		mf := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePathId: "root-cid",
			Path:         "/src/MovieDir",
			PathId:       "movie-dir-cid",
		}
		if err := renamer.RemoveMediaSourcePath(mf, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		if listCalls < 2 {
			t.Fatalf("RemoveMediaSourcePath should paginate past page 1 when only subdir found, got %d list RPCs", listCalls)
		}
		if delCalls != 0 {
			t.Fatalf("RemoveMediaSourcePath must not delete when page 2 has video, got %d delete calls", delCalls)
		}
	})

	t.Run("baidupan_inspect_dir_stops_on_first_page", func(t *testing.T) {
		var (
			mu        sync.Mutex
			mode      string
			listCalls int
		)
		buildPage := func(firstItem map[string]any) string {
			items := make([]map[string]any, 1000)
			items[0] = firstItem
			for i := 1; i < len(items); i++ {
				items[i] = map[string]any{
					"fs_id":           i + 10,
					"server_filename": fmt.Sprintf("meta-%04d.jpg", i),
					"isdir":           0,
				}
			}
			b, _ := json.Marshal(map[string]any{"errno": 0, "list": items})
			return string(b)
		}
		videoPage := buildPage(map[string]any{"fs_id": 1, "server_filename": "ep01.mkv", "isdir": 0})
		subdirPage := buildPage(map[string]any{"fs_id": 2, "server_filename": "Season 2", "isdir": 1})

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			listCalls++
			curMode := mode
			mu.Unlock()
			if curMode == "subdir" {
				_, _ = io.WriteString(w, subdirPage)
				return
			}
			_, _ = io.WriteString(w, videoPage)
		}))
		defer server.Close()

		client := baidupan.NewBaiDuPanClientWithToken("tok")
		client.SetBaseURLs(server.URL, server.URL)
		client.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = client.Close() })
		renamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeBaiduPan}, client)

		mode = "video"
		listCalls = 0
		hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "/dest/Show")
		if err != nil || !hasVid || hasDir {
			t.Fatalf("baidupan video early-exit: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		if listCalls != 1 {
			t.Fatalf("baidupan InspectDir should stop on page 1 when video found, got %d list RPCs", listCalls)
		}

		mode = "subdir"
		listCalls = 0
		hasVid, hasDir, err = renamer.InspectDir("/dest/Show", "/dest/Show")
		if err != nil || hasVid || !hasDir {
			t.Fatalf("baidupan subdir early-exit: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		if listCalls != 1 {
			t.Fatalf("baidupan InspectDir should stop on page 1 when subdir found, got %d list RPCs", listCalls)
		}
	})

	t.Run("openlist_inspect_dir_stops_on_first_page", func(t *testing.T) {
		var (
			mu        sync.Mutex
			mode      string
			listCalls int
		)
		buildPage := func(firstItem map[string]any) string {
			items := make([]map[string]any, 100)
			items[0] = firstItem
			for i := 1; i < len(items); i++ {
				items[i] = map[string]any{
					"name":   fmt.Sprintf("meta-%03d.nfo", i),
					"is_dir": false,
				}
			}
			b, _ := json.Marshal(map[string]any{
				"code":    200,
				"message": "success",
				"data": map[string]any{
					"total":   500,
					"content": items,
				},
			})
			return string(b)
		}
		videoPage := buildPage(map[string]any{"name": "ep01.mp4", "is_dir": false})
		subdirPage := buildPage(map[string]any{"name": "Season 2", "is_dir": true})

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			listCalls++
			curMode := mode
			mu.Unlock()
			if curMode == "subdir" {
				_, _ = io.WriteString(w, subdirPage)
				return
			}
			_, _ = io.WriteString(w, videoPage)
		}))
		defer server.Close()

		client := openlist.NewTemporaryClient(server.URL, "", "", "tok")
		client.SetRateLimitConfig(0, 0, 0)
		t.Cleanup(func() { _ = client.Close() })
		renamer := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, client)

		mode = "video"
		listCalls = 0
		hasVid, hasDir, err := renamer.InspectDir("/dest/Show", "/dest/Show")
		if err != nil || !hasVid || hasDir {
			t.Fatalf("openlist video early-exit: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		if listCalls != 1 {
			t.Fatalf("openlist InspectDir should stop on page 1 when video found, got %d list RPCs", listCalls)
		}

		mode = "subdir"
		listCalls = 0
		hasVid, hasDir, err = renamer.InspectDir("/dest/Show", "/dest/Show")
		if err != nil || hasVid || !hasDir {
			t.Fatalf("openlist subdir early-exit: got (%v, %v, %v)", hasVid, hasDir, err)
		}
		if listCalls != 1 {
			t.Fatalf("openlist InspectDir should stop on page 1 when subdir found, got %d list RPCs", listCalls)
		}
	})
}

func TestRenameLocalInspectDirEarlyExitAndHandleRelease(t *testing.T) {
	setupRenameBugTestEnv(t)

	dir := t.TempDir()
	target := filepath.Join(dir, "dest_movie")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed more than one ReadDir batch (64) of metadata-only files.
	for i := range 90 {
		p := filepath.Join(target, fmt.Sprintf("meta_%03d.nfo", i))
		if err := os.WriteFile(p, []byte("<nfo/>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	renamer := NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal})
	if hasVid, hasDir, err := renamer.InspectDir(target, target); err != nil || hasVid || hasDir {
		t.Fatalf("meta-only dir should return (false, false, nil), got (%v, %v, %v)", hasVid, hasDir, err)
	}

	videoPath := filepath.Join(target, "a_video.mkv")
	if err := os.WriteFile(videoPath, []byte("vid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hasVid, hasDir, err := renamer.InspectDir(target, target); err != nil || !hasVid || hasDir {
		t.Fatalf("video dir should return (true, false, nil), got (%v, %v, %v)", hasVid, hasDir, err)
	}
	if err := os.Remove(videoPath); err != nil {
		t.Fatal(err)
	}

	subDir := filepath.Join(target, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if hasVid, hasDir, err := renamer.InspectDir(target, target); err != nil || hasVid || !hasDir {
		t.Fatalf("subdir dir should return (false, true, nil), got (%v, %v, %v)", hasVid, hasDir, err)
	}
	if err := os.Remove(subDir); err != nil {
		t.Fatal(err)
	}

	if hasVid, hasDir, err := renamer.InspectDir(target, target); err != nil || hasVid || hasDir {
		t.Fatalf("cleaned meta-only dir should return (false, false, nil), got (%v, %v, %v)", hasVid, hasDir, err)
	}
	// Verify directory handle was released before DeleteDir (especially critical on Windows).
	if err := renamer.DeleteDir(target, target); err != nil {
		t.Fatalf("DeleteDir after InspectDir failed: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target dir should be removed, stat err=%v", err)
	}
}

func TestRemoveMediaSourcePathProtectsSubdirsAcrossDrivers(t *testing.T) {
	setupRenameBugTestEnv(t)

	spForce := &models.ScrapePath{ForceDeleteSourcePath: true}

	t.Run("local_movie_and_season_with_subdir_preserved", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			mediaType models.MediaType
		}{
			{name: "movie", mediaType: models.MediaTypeMovie},
			{name: "tv_season", mediaType: models.MediaTypeTvShow},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				srcDir := filepath.Join(root, "item")
				subDir := filepath.Join(srcDir, "BDMV")
				if err := os.MkdirAll(subDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(srcDir, "movie.nfo"), []byte("<nfo/>"), 0o600); err != nil {
					t.Fatal(err)
				}
				mf := &models.ScrapeMediaFile{
					MediaType:  tc.mediaType,
					SourcePath: root, SourcePathId: root,
					Path: srcDir, PathId: srcDir,
					TvshowPath: root, TvshowPathId: root,
				}
				renamer := NewRenameLocal(t.Context(), spForce)
				if err := renamer.RemoveMediaSourcePath(mf, spForce); err != nil {
					t.Fatalf("RemoveMediaSourcePath failed: %v", err)
				}
				if _, err := os.Stat(srcDir); err != nil {
					t.Fatalf("存在子目录时不应删除源目录：%v", err)
				}
				// 移除子目录后仅剩非视频文件，ForceDeleteSourcePath=true 应正常删除源目录。
				if err := os.RemoveAll(subDir); err != nil {
					t.Fatal(err)
				}
				if err := renamer.RemoveMediaSourcePath(mf, spForce); err != nil {
					t.Fatalf("RemoveMediaSourcePath after subdir removed failed: %v", err)
				}
				if _, err := os.Stat(srcDir); !os.IsNotExist(err) {
					t.Fatalf("无子目录且无视频时应删除源目录，stat err=%v", err)
				}
			})
		}
	})

	t.Run("115_movie_and_season_with_subdir_preserved", func(t *testing.T) {
		var (
			mu          sync.Mutex
			hasSubdir   bool
			deleteCalls int
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/ufile/files"):
				if hasSubdir {
					return `{"state":true,"code":0,"count":2,"data":[{"fid":"301","fc":"0","fn":"Extras"},{"fid":"302","fc":"1","fn":"readme.txt"}]}`, nil
				}
				return `{"state":true,"code":0,"count":1,"data":[{"fid":"302","fc":"1","fn":"readme.txt"}]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				return `{"state":true,"code":0,"data":{"file_id":"201","file_name":"Item","paths":[{"file_id":"0","file_name":"root"},{"file_id":"100","file_name":"src"}]}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/delete"):
				deleteCalls++
				return `{"state":true,"code":0,"data":[]}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}
		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		t.Cleanup(func() { _ = client.Close() })
		renamer := NewRename115(t.Context(), spForce, client)

		for _, mediaType := range []models.MediaType{models.MediaTypeMovie, models.MediaTypeTvShow} {
			mu.Lock()
			hasSubdir = true
			deleteCalls = 0
			mu.Unlock()
			mf := &models.ScrapeMediaFile{
				MediaType:  mediaType,
				SourcePath: "/src", SourcePathId: "100",
				Path: "/src/Item", PathId: "201",
				TvshowPath: "/src", TvshowPathId: "100",
			}
			if err := renamer.RemoveMediaSourcePath(mf, spForce); err != nil {
				t.Fatalf("115 RemoveMediaSourcePath(%s) failed: %v", mediaType, err)
			}
			mu.Lock()
			got := deleteCalls
			mu.Unlock()
			if got != 0 {
				t.Fatalf("115 %s 存在子目录时不得删除源目录，实际调用删除 %d 次", mediaType, got)
			}
		}

		mu.Lock()
		hasSubdir = false
		deleteCalls = 0
		mu.Unlock()
		mf := &models.ScrapeMediaFile{
			MediaType:  models.MediaTypeMovie,
			SourcePath: "/src", SourcePathId: "100",
			Path: "/src/Item", PathId: "201",
		}
		if err := renamer.RemoveMediaSourcePath(mf, spForce); err != nil {
			t.Fatalf("115 RemoveMediaSourcePath without subdir failed: %v", err)
		}
		mu.Lock()
		got := deleteCalls
		mu.Unlock()
		if got != 1 {
			t.Fatalf("115 无子目录且无视频时 ForceDeleteSourcePath=true 应删除 1 次，实际 %d", got)
		}
	})

	t.Run("openlist_and_baidupan_with_subdir_preserved", func(t *testing.T) {
		var (
			mu          sync.Mutex
			olHasSubdir bool
			olDeletes   int
			bdHasSubdir bool
			bdDeletes   int
		)
		olServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case "/api/fs/list":
				if olHasSubdir {
					_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":2,"content":[{"name":"Extras","is_dir":true},{"name":"movie.nfo","is_dir":false}]}}`)
				} else {
					_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":1,"content":[{"name":"movie.nfo","is_dir":false}]}}`)
				}
			case "/api/fs/remove":
				olDeletes++
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			default:
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			}
		}))
		defer olServer.Close()
		olClient := openlist.NewClient(1, olServer.URL, "", "", "tok")
		t.Cleanup(func() { _ = olClient.Close() })
		olRenamer := NewRenameOpenList(t.Context(), spForce, olClient)

		bdServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Query().Get("method") {
			case "list":
				if bdHasSubdir {
					_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":1,"server_filename":"Extras","isdir":1,"path":"/src/Item/Extras"},{"fs_id":2,"server_filename":"movie.nfo","isdir":0,"path":"/src/Item/movie.nfo"}]}`)
				} else {
					_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":2,"server_filename":"movie.nfo","isdir":0,"path":"/src/Item/movie.nfo"}]}`)
				}
			case "filemanager":
				if r.URL.Query().Get("opera") == "delete" {
					bdDeletes++
				}
				_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
			default:
				_, _ = io.WriteString(w, `{"errno":0}`)
			}
		}))
		defer bdServer.Close()
		bdClient := baidupan.NewBaiDuPanClientWithToken("tok")
		bdClient.SetBaseURLs(bdServer.URL, bdServer.URL)
		bdClient.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = bdClient.Close() })
		bdRenamer := NewRenameBaiduPan(t.Context(), spForce, bdClient)

		for _, mediaType := range []models.MediaType{models.MediaTypeMovie, models.MediaTypeTvShow} {
			mu.Lock()
			olHasSubdir, bdHasSubdir = true, true
			olDeletes, bdDeletes = 0, 0
			mu.Unlock()
			mf := &models.ScrapeMediaFile{
				MediaType:  mediaType,
				SourcePath: "/src", SourcePathId: "/src",
				Path: "/src/Item", PathId: "/src/Item",
				TvshowPath: "/src", TvshowPathId: "/src",
			}
			if err := olRenamer.RemoveMediaSourcePath(mf, spForce); err != nil {
				t.Fatalf("OpenList RemoveMediaSourcePath(%s) failed: %v", mediaType, err)
			}
			if err := bdRenamer.RemoveMediaSourcePath(mf, spForce); err != nil {
				t.Fatalf("BaiduPan RemoveMediaSourcePath(%s) failed: %v", mediaType, err)
			}
			mu.Lock()
			gotOL, gotBD := olDeletes, bdDeletes
			mu.Unlock()
			if gotOL != 0 || gotBD != 0 {
				t.Fatalf("%s 存在子目录时 OpenList(%d)/BaiduPan(%d) 均不得删除源目录", mediaType, gotOL, gotBD)
			}
		}

		mu.Lock()
		olHasSubdir, bdHasSubdir = false, false
		olDeletes, bdDeletes = 0, 0
		mu.Unlock()
		mf := &models.ScrapeMediaFile{
			MediaType:  models.MediaTypeMovie,
			SourcePath: "/src", SourcePathId: "/src",
			Path: "/src/Item", PathId: "/src/Item",
		}
		if err := olRenamer.RemoveMediaSourcePath(mf, spForce); err != nil {
			t.Fatalf("OpenList RemoveMediaSourcePath without subdir failed: %v", err)
		}
		if err := bdRenamer.RemoveMediaSourcePath(mf, spForce); err != nil {
			t.Fatalf("BaiduPan RemoveMediaSourcePath without subdir failed: %v", err)
		}
		mu.Lock()
		gotOL, gotBD := olDeletes, bdDeletes
		mu.Unlock()
		if gotOL != 1 || gotBD != 1 {
			t.Fatalf("无子目录且无视频时 ForceDeleteSourcePath=true 应各删除 1 次，实际 OpenList=%d BaiduPan=%d", gotOL, gotBD)
		}
	})
}

func TestRenameDriversRejectCollisionOnMoveFilesAndRename(t *testing.T) {
	setupRenameBugTestEnv(t)

	t.Run("local_MoveFiles_and_Rename_reject_unrelated_collision", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "src")
		dstDir := filepath.Join(root, "dst")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatal(err)
		}
		srcFile := filepath.Join(srcDir, "movie.mkv")
		dstExisting := filepath.Join(dstDir, "movie.mkv")
		siblingExisting := filepath.Join(srcDir, "occupied.mkv")
		for p, content := range map[string]string{
			srcFile:         "source-body",
			dstExisting:     "dest-unrelated",
			siblingExisting: "sibling-unrelated",
		} {
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		renamer := NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal})
		if err := renamer.MoveFiles(models.MoveNewFileToSourceFile{FileId: srcFile, PathId: dstDir}); err == nil {
			t.Fatal("RenameLocal.MoveFiles 面对已存在不同文件必须报错拒绝覆盖")
		}
		if err := renamer.Rename(srcFile, "occupied.mkv"); err == nil {
			t.Fatal("RenameLocal.Rename 面对已存在不同文件必须报错拒绝覆盖")
		}
		if b, err := os.ReadFile(srcFile); err != nil || string(b) != "source-body" {
			t.Fatalf("源文件受损：content=%q err=%v", string(b), err)
		}
		if b, err := os.ReadFile(dstExisting); err != nil || string(b) != "dest-unrelated" {
			t.Fatalf("目标无关文件被覆盖：content=%q err=%v", string(b), err)
		}
		if b, err := os.ReadFile(siblingExisting); err != nil || string(b) != "sibling-unrelated" {
			t.Fatalf("同目录无关文件被覆盖：content=%q err=%v", string(b), err)
		}
		if err := renamer.Rename(srcFile, "movie.mkv"); err != nil {
			t.Fatalf("同名重命名应幂等返回 nil：%v", err)
		}
	})

	t.Run("115_move_copy_and_MoveFiles_reject_different_file_id", func(t *testing.T) {
		var (
			mu        sync.Mutex
			moveCalls int
			copyCalls int
		)
		transport := &stub115Transport{handler: func(req *http.Request) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				return `{"state":true,"code":0,"data":{"file_id":"9999","pick_code":"other-pk","file_name":"Movie.mkv"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/move"):
				moveCalls++
				return `{"state":true,"code":0}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
				copyCalls++
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}}
		client := v115open.NewClient(1, "app", "token", "refresh")
		client.SetTransport(transport)
		t.Cleanup(func() { _ = client.Close() })
		renamer := NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, client)

		for _, renameType := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			movie := &models.Media{Name: "Conflict115"}
			if err := db.Db.Create(movie).Error; err != nil {
				t.Fatal(err)
			}
			mf := &models.ScrapeMediaFile{
				MediaType: models.MediaTypeMovie, SourceType: models.SourceType115, RenameType: renameType,
				Path: "/src", VideoFilename: "raw.mkv", VideoFileId: "1001", VideoPickCode: "src-pk", VideoExt: ".mkv",
				Media: movie,
			}
			if err := renamer.RenameAndMove(mf, "/dest", "3001", "Movie.mkv"); err == nil {
				t.Fatalf("Rename115 %s 面对不同 FileId 目标文件必须报冲突错误", renameType)
			}
			if movie.VideoFileId != "" {
				t.Fatalf("Rename115 冲突时不得绑定无关 FileId：%q", movie.VideoFileId)
			}
		}
		if err := renamer.MoveFiles(models.MoveNewFileToSourceFile{FileId: "1001", FileFullPath: "/src/Movie.mkv", PathId: "2001"}); err == nil {
			t.Fatal("Rename115.MoveFiles 面对不同 FileId 目标文件必须报错")
		}
		if err := renamer.MoveFiles(models.MoveNewFileToSourceFile{FileId: "9999", FileFullPath: "/src/Movie.mkv", PathId: "2001"}); err != nil {
			t.Fatalf("Rename115.MoveFiles 同一 FileId 应幂等成功：%v", err)
		}
		mu.Lock()
		gotMoves, gotCopies := moveCalls, copyCalls
		mu.Unlock()
		if gotMoves != 0 || gotCopies != 0 {
			t.Fatalf("冲突或同文件幂等时不应触发 Move/Copy，实际 moves=%d copies=%d", gotMoves, gotCopies)
		}
	})

	t.Run("openlist_and_baidupan_MoveFiles_and_Rename_reject_existing_target", func(t *testing.T) {
		var (
			olMu         sync.Mutex
			olWriteCalls int
		)
		olServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			body, _ := io.ReadAll(r.Body)
			switch r.URL.Path {
			case "/api/fs/get":
				var req struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(body, &req)
				switch req.Path {
				case "/src/Movie.mkv":
					_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"name":"Movie.mkv","sign":"existing-src-sig"}}`)
				case "/dest/Renamed.mkv":
					_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"name":"Renamed.mkv","sign":"existing-renamed-sig"}}`)
				default:
					_, _ = io.WriteString(w, `{"code":404,"message":"not found"}`)
				}
			case "/api/fs/move", "/api/fs/rename", "/api/fs/batch_rename":
				olMu.Lock()
				olWriteCalls++
				olMu.Unlock()
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			default:
				t.Errorf("unexpected OpenList request path: %s", r.URL.Path)
				_, _ = io.WriteString(w, `{"code":500,"message":"unexpected"}`)
			}
		}))
		defer olServer.Close()
		olClient := openlist.NewClient(1, olServer.URL, "", "", "tok")
		t.Cleanup(func() { _ = olClient.Close() })
		olRenamer := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, olClient)
		if err := olRenamer.MoveFiles(models.MoveNewFileToSourceFile{FileId: "/dest/Movie.mkv", PathId: "/src"}); err == nil {
			t.Fatal("RenameOpenList.MoveFiles 面对已存在目标文件必须报错")
		}
		if err := olRenamer.Rename("/dest/Movie.mkv", "Renamed.mkv"); err == nil {
			t.Fatal("RenameOpenList.Rename 面对已存在目标文件必须报错")
		}
		olMu.Lock()
		gotOLWrites := olWriteCalls
		olMu.Unlock()
		if gotOLWrites != 0 {
			t.Fatalf("OpenList 冲突时不得发起 move/rename，实际写入次数=%d", gotOLWrites)
		}

		var (
			mu           sync.Mutex
			bdWriteCalls int
		)
		bdServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "list":
				switch r.URL.Query().Get("dir") {
				case "/src":
					_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":701,"server_filename":"Movie.mkv","path":"/src/Movie.mkv"}]}`)
				case "/dest":
					_, _ = io.WriteString(w, `{"errno":0,"list":[{"fs_id":702,"server_filename":"Renamed.mkv","path":"/dest/Renamed.mkv"}]}`)
				default:
					_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
				}
			case "filemanager":
				mu.Lock()
				bdWriteCalls++
				mu.Unlock()
				_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
			default:
				_, _ = io.WriteString(w, `{"errno":0}`)
			}
		}))
		defer bdServer.Close()
		bdClient := baidupan.NewBaiDuPanClientWithToken("tok")
		bdClient.SetBaseURLs(bdServer.URL, bdServer.URL)
		bdClient.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = bdClient.Close() })
		bdRenamer := NewRenameBaiduPan(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeBaiduPan}, bdClient)

		if err := bdRenamer.MoveFiles(models.MoveNewFileToSourceFile{FileId: "/dest/Movie.mkv", PathId: "/src"}); err == nil {
			t.Fatal("RenameBaiduPan.MoveFiles 面对已存在目标文件必须报错")
		}
		if err := bdRenamer.Rename("/dest/Movie.mkv", "Renamed.mkv"); err == nil {
			t.Fatal("RenameBaiduPan.Rename 面对已存在目标文件必须报错")
		}
		mu.Lock()
		gotWrites := bdWriteCalls
		mu.Unlock()
		if gotWrites != 0 {
			t.Fatalf("BaiduPan 冲突时不得发起 filemanager 写入，实际=%d", gotWrites)
		}
	})

	t.Run("cloud_precheck_transient_errors_fail_closed_and_intermediate_collisions_blocked", func(t *testing.T) {
		// 1. 115：503 预检错误必须失败关闭；中转原名已存在时 Copy 必须拒绝并零写操作。
		var (
			mu115       sync.Mutex
			mode115     string
			write115Hit int
		)
		client115 := v115open.NewClient(1, "app", "token", "refresh")
		client115.SetTransport(&stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			mu115.Lock()
			m := mode115
			mu115.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				if m == "transient" {
					return `{"state":false,"code":503,"message":"service unavailable"}`, nil
				}
				p := filepath.ToSlash(req.FormValue("path"))
				if strings.HasSuffix(p, "/raw.mkv") {
					return `{"state":true,"code":0,"data":{"file_id":"8888","pick_code":"other-inter","file_name":"raw.mkv"}}`, nil
				}
				return `{"state":false,"code":231011,"message":"not found"}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/move"),
				strings.HasSuffix(req.URL.Path, "/open/ufile/copy"),
				strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
				mu115.Lock()
				write115Hit++
				mu115.Unlock()
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}})
		t.Cleanup(func() { _ = client115.Close() })
		r115 := NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, client115)

		mode115 = "transient"
		mf115 := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceType115, RenameType: models.RenameTypeCopy,
			Path: "/src", VideoFilename: "raw.mkv", VideoFileId: "1001", VideoPickCode: "pk-1001", VideoExt: ".mkv",
		}
		if err := r115.RenameAndMove(mf115, "/dest", "3001", "Movie.mkv"); err == nil {
			t.Fatal("115 预检遇到 503 必须失败关闭，不得继续复制")
		}
		if _, err := r115.ExistsAndRename("1001", "Movie.mkv"); err == nil {
			t.Fatal("115 ExistsAndRename 遇到 503 必须返回错误，不得伪装不存在")
		}
		mode115 = "intermediate"
		if err := r115.RenameAndMove(mf115, "/dest", "3001", "Movie.mkv"); err == nil {
			t.Fatal("115 Copy 目标目录已存在同名中转文件 raw.mkv 时必须报冲突错误")
		}
		if write115Hit != 0 {
			t.Fatalf("115 瞬时错误或中转冲突均不得发起任何写操作，实际=%d", write115Hit)
		}

		// 2. OpenList：502 预检错误必须失败关闭；中转原名已存在时 Move/Copy 均必须拒绝并零写操作。
		var (
			muOL       sync.Mutex
			modeOL     string
			writeOLHit int
		)
		olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			body, _ := io.ReadAll(r.Body)
			muOL.Lock()
			m := modeOL
			muOL.Unlock()
			switch r.URL.Path {
			case "/api/fs/get":
				if m == "transient" {
					_, _ = io.WriteString(w, `{"code":502,"message":"bad gateway"}`)
					return
				}
				var req struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(body, &req)
				if req.Path == "/dest/raw.mkv" {
					_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"name":"raw.mkv","sign":"other-sig"}}`)
					return
				}
				_, _ = io.WriteString(w, `{"code":404,"message":"object not found"}`)
			case "/api/fs/move", "/api/fs/copy", "/api/fs/rename", "/api/fs/batch_rename":
				muOL.Lock()
				writeOLHit++
				muOL.Unlock()
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			default:
				t.Errorf("unexpected OpenList path: %s", r.URL.Path)
			}
		}))
		defer olSrv.Close()
		olClient := openlist.NewClient(1, olSrv.URL, "", "", "tok")
		t.Cleanup(func() { _ = olClient.Close() })
		rOL := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, olClient)

		modeOL = "transient"
		mfOL := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeOpenList, RenameType: models.RenameTypeMove,
			PathId: "/src", VideoFilename: "raw.mkv", VideoExt: ".mkv",
		}
		if err := rOL.RenameAndMove(mfOL, "/dest", "/dest", "Movie.mkv"); err == nil {
			t.Fatal("OpenList 预检遇 502 必须失败关闭")
		}
		if _, err := rOL.ExistsAndRename("/src/raw.mkv", "Movie.mkv"); err == nil {
			t.Fatal("OpenList ExistsAndRename 遇 502 必须返回错误")
		}
		modeOL = "intermediate"
		for _, rt := range []models.RenameType{models.RenameTypeMove, models.RenameTypeCopy} {
			mfOL.RenameType = rt
			if err := rOL.RenameAndMove(mfOL, "/dest", "/dest", "Movie.mkv"); err == nil {
				t.Fatalf("OpenList %s 目标目录已存在中转原名 raw.mkv 时必须拒绝", rt)
			}
		}
		if writeOLHit != 0 {
			t.Fatalf("OpenList 瞬时错误或中转冲突不得发起任何写操作，实际=%d", writeOLHit)
		}

		// 3. BaiduPan：31034 限流预检错误必须失败关闭。
		var bdWrites int
		bdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "list":
				_, _ = io.WriteString(w, `{"errno":31034,"errmsg":"hit freq"}`)
			case "filemanager":
				bdWrites++
				_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
			}
		}))
		defer bdSrv.Close()
		bdClient := baidupan.NewBaiDuPanClientWithToken("tok")
		bdClient.SetBaseURLs(bdSrv.URL, bdSrv.URL)
		bdClient.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = bdClient.Close() })
		rBD := NewRenameBaiduPan(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeBaiduPan}, bdClient)
		mfBD := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeBaiduPan, RenameType: models.RenameTypeMove,
			PathId: "/src", VideoFilename: "raw.mkv", VideoExt: ".mkv",
		}
		if err := rBD.RenameAndMove(mfBD, "/dest", "/dest", "Movie.mkv"); err == nil {
			t.Fatal("BaiduPan 预检遇 31034 限流必须失败关闭")
		}
		if _, err := rBD.ExistsAndRename("/src/raw.mkv", "Movie.mkv"); err == nil {
			t.Fatal("BaiduPan ExistsAndRename 遇 31034 限流必须返回错误")
		}
		if bdWrites != 0 {
			t.Fatalf("BaiduPan 预检失败不得发起任何写操作，实际=%d", bdWrites)
		}
	})

	t.Run("local_retry_after_MediaStatusRenamed_and_cross_path_hardlink_move", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "src")
		dstDir := filepath.Join(root, "dst")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatal(err)
		}

		// 1. 模拟 Move 首轮成功后上传元数据失败，重入 RenameAndMove 应幂等放行。
		dstVideo := filepath.Join(dstDir, "Movie (2024).mkv")
		if err := os.WriteFile(dstVideo, []byte("moved-video"), 0o600); err != nil {
			t.Fatal(err)
		}
		movie := &models.Media{
			Name: "Movie", Status: models.MediaStatusRenamed,
			VideoFileId: dstVideo, VideoPickCode: dstVideo,
		}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		mf := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeLocal, RenameType: models.RenameTypeMove,
			Path: srcDir, PathId: srcDir, VideoFilename: "raw.mkv", VideoExt: ".mkv", NewVideoBaseName: "Movie (2024)",
			Media: movie,
		}
		renamer := NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal})
		if err := renamer.RenameAndMove(mf, dstDir, dstDir, "Movie (2024).mkv"); err != nil {
			t.Fatalf("已落库 MediaStatusRenamed 的 Move 重试应幂等成功：%v", err)
		}

		// 2. 跨路径硬链接 Move 应移除源链接（防止 POSIX rename no-op 残留源文件）。
		hlSrc := filepath.Join(srcDir, "hl.mkv")
		hlDst := filepath.Join(dstDir, "hl.mkv")
		if err := os.WriteFile(hlSrc, []byte("hl-body"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(hlSrc, hlDst); err != nil {
			t.Fatal(err)
		}
		if err := moveLocalFileNoOverwrite(hlSrc, hlDst); err != nil {
			t.Fatalf("跨路径同 inode 硬链接 Move 失败：%v", err)
		}
		if _, err := os.Lstat(hlSrc); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("跨路径硬链接 Move 后源链接必须被移除，stat err=%v", err)
		}
		if b, err := os.ReadFile(hlDst); err != nil || string(b) != "hl-body" {
			t.Fatalf("目标硬链接内容受损：content=%q err=%v", string(b), err)
		}
	})

	t.Run("openlist_404_custom_message_move_retry_preserves_subtitles_and_115_same_id_copy_rejected", func(t *testing.T) {
		// 1. OpenList 返回 code=404 且非英文短语（如 "文件不存在"）时应识别为不存在并正常完成移动、回滚与重命名。
		var (
			olMu       sync.Mutex
			olFiles    = map[string]string{"/src/raw.mkv": "vid-sig", "/src/raw.zh.srt": "sub-sig"}
			olCopyHits int
			olMoveHits int
		)
		olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			body, _ := io.ReadAll(r.Body)
			olMu.Lock()
			defer olMu.Unlock()
			switch r.URL.Path {
			case "/api/fs/get":
				var req struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(body, &req)
				if sig, ok := olFiles[req.Path]; ok {
					_, _ = fmt.Fprintf(w, `{"code":200,"message":"success","data":{"name":%q,"sign":%q}}`, path.Base(req.Path), sig)
					return
				}
				_, _ = io.WriteString(w, `{"code":404,"message":"文件不存在"}`)
			case "/api/fs/move":
				var req struct {
					SrcDir string   `json:"src_dir"`
					DstDir string   `json:"dst_dir"`
					Names  []string `json:"names"`
				}
				_ = json.Unmarshal(body, &req)
				olMoveHits++
				for _, n := range req.Names {
					src := path.Join(req.SrcDir, n)
					sig, ok := olFiles[src]
					if !ok {
						_, _ = io.WriteString(w, `{"code":500,"message":"source missing"}`)
						return
					}
					delete(olFiles, src)
					olFiles[path.Join(req.DstDir, n)] = sig
				}
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"tasks":[]}}`)
			case "/api/fs/copy":
				olCopyHits++
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"tasks":[]}}`)
			case "/api/fs/rename":
				var req struct {
					Path      string `json:"path"`
					Name      string `json:"name"`
					Overwrite bool   `json:"overwrite"`
				}
				_ = json.Unmarshal(body, &req)
				if req.Overwrite {
					t.Errorf("OpenList 必须传 overwrite=false")
				}
				sig, ok := olFiles[req.Path]
				if !ok {
					_, _ = io.WriteString(w, `{"code":500,"message":"rename source missing"}`)
					return
				}
				dst := path.Join(path.Dir(req.Path), req.Name)
				delete(olFiles, req.Path)
				olFiles[dst] = sig
				_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
			default:
				t.Errorf("unexpected OpenList endpoint: %s", r.URL.Path)
			}
		}))
		defer olSrv.Close()
		olClient := openlist.NewClient(1, olSrv.URL, "", "", "tok")
		t.Cleanup(func() { _ = olClient.Close() })
		rOL := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, olClient)

		movie := &models.Media{Name: "OpenListRetry"}
		if err := db.Db.Create(movie).Error; err != nil {
			t.Fatal(err)
		}
		srcSub := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: "/src/raw.zh.srt", PickCode: "/src/raw.zh.srt"}
		mf := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeOpenList, RenameType: models.RenameTypeMove,
			PathId: "/src", VideoFilename: "raw.mkv", VideoExt: ".mkv", NewVideoBaseName: "Movie (2024)",
			MediaFiles: models.MediaFiles{
				SubtitleFiles:    []*models.MediaMetaFiles{srcSub},
				SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{srcSub}),
			},
			Media: movie,
		}
		if err := rOL.RenameAndMove(mf, "/dest", "/dest", "Movie (2024).mkv"); err != nil {
			t.Fatalf("OpenList 面对 code=404 中文消息应正常完成首轮移动：%v", err)
		}
		// 模拟上传元数据失败后的次轮重入：源目录文件已搬空，次轮应保留已落库字幕且不清空 DB。
		olMu.Lock()
		movesAfterFirst := olMoveHits
		olMu.Unlock()
		if err := rOL.RenameAndMove(mf, "/dest", "/dest", "Movie (2024).mkv"); err != nil {
			t.Fatalf("OpenList Move 重试失败：%v", err)
		}
		olMu.Lock()
		movesAfterSecond := olMoveHits
		olMu.Unlock()
		if movesAfterSecond != movesAfterFirst {
			t.Fatalf("已落库 Move 重试不应再次发起 MoveContext：before=%d after=%d", movesAfterFirst, movesAfterSecond)
		}
		var persisted models.Media
		if err := db.Db.First(&persisted, movie.ID).Error; err != nil {
			t.Fatal(err)
		}
		persisted.DecodeJson()
		if len(persisted.SubtitleFiles) != 1 || persisted.SubtitleFiles[0].FileId != "/dest/Movie (2024).zh.srt" {
			t.Fatalf("OpenList Move 重试不得清空 DB SubtitleFiles：%+v", persisted.SubtitleFiles)
		}

		// Copy 模式同位置幂等不得触发 CopyContext。
		mfSameCopy := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeOpenList, RenameType: models.RenameTypeCopy,
			PathId: "/dest", VideoFilename: "Movie (2024).mkv", VideoExt: ".mkv", NewVideoBaseName: "Movie (2024)",
			MediaFiles: models.MediaFiles{
				SubtitleFiles:    []*models.MediaMetaFiles{{FileName: "Movie (2024).zh.srt", FileId: "/dest/Movie (2024).zh.srt"}},
				SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{{FileName: "Movie (2024).zh.srt", FileId: "/dest/Movie (2024).zh.srt"}}),
			},
			Media: movie,
		}
		if err := rOL.RenameAndMove(mfSameCopy, "/dest", "/dest", "Movie (2024).mkv"); err != nil {
			t.Fatalf("OpenList 同位置 Copy 不应失败：%v", err)
		}
		olMu.Lock()
		gotCopies := olCopyHits
		olMu.Unlock()
		if gotCopies != 0 {
			t.Fatalf("OpenList 同位置 Copy 不得调用 CopyContext，实际=%d", gotCopies)
		}

		// 2. 115 Copy 若异常返回原文件 ID，必须拒绝重命名源文件。
		var rename115Called int
		client115 := v115open.NewClient(1, "app", "token", "refresh")
		client115.SetTransport(&stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				return `{"state":false,"code":231011,"message":"not found"}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
				return `{"state":true,"code":0,"data":[{"file_id":"1001","pick_code":"src-pk"}]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
				rename115Called++
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}})
		t.Cleanup(func() { _ = client115.Close() })
		r115 := NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, client115)
		mf115 := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceType115, RenameType: models.RenameTypeCopy,
			Path: "/src", VideoFilename: "raw.mkv", VideoFileId: "1001", VideoPickCode: "src-pk", VideoExt: ".mkv",
		}
		if err := r115.RenameAndMove(mf115, "/dest", "3001", "Movie.mkv"); err == nil {
			t.Fatal("115 Copy 返回原文件 ID 时必须报错拒绝重命名源文件")
		}
		if rename115Called != 0 {
			t.Fatalf("115 Copy 返回原文件 ID 时不得调用 ReName，实际=%d", rename115Called)
		}
	})

	t.Run("r3_115_aux_copy_guard_shared_media_rejection_retry_sub_preservation_and_baidu_no_memory_pollution", func(t *testing.T) {
		// 1. 115 Copy 「其他」类型图片/NFO 中转原名冲突时，不得改名目标无关文件。
		var (
			muAux         sync.Mutex
			auxRenamedIDs []string
		)
		clientAux := v115open.NewClient(1, "app", "token", "refresh")
		clientAux.SetTransport(&stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			muAux.Lock()
			defer muAux.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				p := filepath.ToSlash(req.FormValue("path"))
				switch {
				case strings.HasSuffix(p, "/Old.nfo"):
					return `{"state":true,"code":0,"data":{"file_id":"9010","pick_code":"other-nfo","file_name":"Old.nfo"}}`, nil
				case strings.HasSuffix(p, "/Old-poster.jpg"):
					return `{"state":true,"code":0,"data":{"file_id":"9011","pick_code":"other-img","file_name":"Old-poster.jpg"}}`, nil
				default:
					return `{"state":false,"code":231011,"message":"not found"}`, nil
				}
			case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
				if req.FormValue("file_id") == "1001" {
					return `{"state":true,"code":0,"data":[{"file_id":"2001","pick_code":"copied-vid"}]}`, nil
				}
				return `{"state":true,"code":0}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
				auxRenamedIDs = append(auxRenamedIDs, req.FormValue("file_id"))
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}})
		t.Cleanup(func() { _ = clientAux.Close() })
		rAux := NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, clientAux)
		imgs := []*models.MediaMetaFiles{{FileName: "Old-poster.jpg", FileId: "1002"}}
		mfAux := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeOther, ScrapeType: models.ScrapeTypeOnlyRename,
			SourceType: models.SourceType115, RenameType: models.RenameTypeCopy,
			Path: "/src", VideoFilename: "Old.mkv", VideoFileId: "1001", VideoPickCode: "pk-1001", VideoExt: ".mkv",
			NewVideoBaseName: "New",
			MediaFiles: models.MediaFiles{
				ImageFilesJson: helpers.JsonString(imgs),
				NfoFileId:      "1003",
				NfoFileName:    "Old.nfo",
			},
		}
		if err := rAux.RenameAndMove(mfAux, "/dest", "3001", "New.mkv"); err != nil {
			t.Fatalf("115 Copy 其他类型不应失败：%v", err)
		}
		for _, rid := range auxRenamedIDs {
			if rid == "9010" || rid == "9011" {
				t.Fatalf("115 Copy 中转冲突时绝不可重命名目标无关图片/NFO，实际重命名 IDs=%v", auxRenamedIDs)
			}
		}

		// 2. 两条不同 ScrapeMediaFile 共享同一已整理 Media 行时，第二条绝不可被误判为已落库重试。
		sharedMedia := &models.Media{
			Name: "Shared", Status: models.MediaStatusRenamed,
			VideoFileId: "/dest/Shared.mkv", VideoPickCode: "/dest/Shared.mkv", VideoOpenListSign: "sig-shared",
		}
		if err := db.Db.Create(sharedMedia).Error; err != nil {
			t.Fatal(err)
		}
		firstMF := &models.ScrapeMediaFile{MediaType: models.MediaTypeMovie, MediaId: sharedMedia.ID, VideoFilename: "first.mkv"}
		secondMF := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeOpenList, RenameType: models.RenameTypeMove,
			PathId: "/src2", VideoFilename: "second.mkv", VideoExt: ".mkv", NewVideoBaseName: "Shared",
			MediaId: sharedMedia.ID, Media: sharedMedia,
		}
		if err := db.Db.Create(firstMF).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(secondMF).Error; err != nil {
			t.Fatal(err)
		}
		sharedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/fs/get" {
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"name":"Shared.mkv","sign":"sig-shared"}}`)
				return
			}
			t.Errorf("shared Media conflict must not trigger write: %s", r.URL.Path)
		}))
		defer sharedSrv.Close()
		sharedClient := openlist.NewClient(1, sharedSrv.URL, "", "", "tok")
		t.Cleanup(func() { _ = sharedClient.Close() })
		rShared := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, sharedClient)
		if err := rShared.RenameAndMove(secondMF, "/dest", "/dest", "Shared.mkv"); err == nil {
			t.Fatal("共享 Media 行的另一条 ScrapeMediaFile 不得被误判为合法重试")
		}

		// 3. OpenList Move 重试期间字幕预检遇 502 瞬时错误时必须保留已落库 DB SubtitleFiles。
		retryMovie := &models.Media{
			Name: "Sub502", Status: models.MediaStatusRenamed,
			VideoFileId: "/dest/Sub502.mkv", VideoPickCode: "/dest/Sub502.mkv", VideoOpenListSign: "sig-502",
			SubtitleFiles:    []*models.MediaMetaFiles{{FileName: "Sub502.zh.srt", FileId: "/dest/Sub502.zh.srt", PickCode: "/dest/Sub502.zh.srt"}},
			SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{{FileName: "Sub502.zh.srt", FileId: "/dest/Sub502.zh.srt", PickCode: "/dest/Sub502.zh.srt"}}),
		}
		if err := db.Db.Create(retryMovie).Error; err != nil {
			t.Fatal(err)
		}
		var sub502Lookups int
		sub502Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			body, _ := io.ReadAll(r.Body)
			if r.URL.Path == "/api/fs/get" {
				var req struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(body, &req)
				if req.Path == "/dest/Sub502.mkv" {
					_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"name":"Sub502.mkv","sign":"sig-502"}}`)
					return
				}
				sub502Lookups++
				_, _ = io.WriteString(w, `{"code":403,"message":"permission denied"}`)
				return
			}
			t.Errorf("unexpected write on 502 retry: %s", r.URL.Path)
		}))
		defer sub502Srv.Close()
		sub502Client := openlist.NewClient(1, sub502Srv.URL, "", "", "tok")
		t.Cleanup(func() { _ = sub502Client.Close() })
		rSub502 := NewRenameOpenList(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeOpenList}, sub502Client)
		srcSub502 := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: "/src/raw.zh.srt"}
		mfSub502 := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeOpenList, RenameType: models.RenameTypeMove,
			PathId: "/src", VideoFilename: "raw.mkv", VideoExt: ".mkv", NewVideoBaseName: "Sub502",
			MediaFiles: models.MediaFiles{SubtitleFiles: []*models.MediaMetaFiles{srcSub502}, SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{srcSub502})},
			Media:      retryMovie,
		}
		if err := rSub502.RenameAndMove(mfSub502, "/dest", "/dest", "Sub502.mkv"); err != nil {
			t.Fatalf("OpenList Move 重试遇字幕 502 不应失败：%v", err)
		}
		if sub502Lookups != 1 {
			t.Fatalf("字幕 502 瞬时错应只查 1 次并保留原记录，实际查 %d 次", sub502Lookups)
		}
		var persistedSub502 models.Media
		if err := db.Db.First(&persistedSub502, retryMovie.ID).Error; err != nil {
			t.Fatal(err)
		}
		persistedSub502.DecodeJson()
		if len(persistedSub502.SubtitleFiles) != 1 || persistedSub502.SubtitleFiles[0].FileId != "/dest/Sub502.zh.srt" {
			t.Fatalf("字幕 502 瞬时错不得清空 DB SubtitleFiles：%+v", persistedSub502.SubtitleFiles)
		}

		// 4. BaiduPan MoveBatch 失败时不得提前污染内存中的 Media.VideoFileId。
		bdFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "list":
				_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
			case "filemanager":
				_, _ = io.WriteString(w, `{"errno":12,"info":[{"errno":-8}]}`)
			}
		}))
		defer bdFailSrv.Close()
		bdFailClient := baidupan.NewBaiDuPanClientWithToken("tok")
		bdFailClient.SetBaseURLs(bdFailSrv.URL, bdFailSrv.URL)
		bdFailClient.SetAPIRateLimit(0)
		t.Cleanup(func() { _ = bdFailClient.Close() })
		bdFailMedia := &models.Media{Name: "FailMem"}
		if err := db.Db.Create(bdFailMedia).Error; err != nil {
			t.Fatal(err)
		}
		bdFailMF := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceTypeBaiduPan, RenameType: models.RenameTypeMove,
			PathId: "/src", VideoFilename: "raw.mkv", VideoPickCode: "src-pk", VideoExt: ".mkv", NewVideoBaseName: "FailMem",
			Media: bdFailMedia,
		}
		rBDFail := NewRenameBaiduPan(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeBaiduPan}, bdFailClient)
		if err := rBDFail.RenameAndMove(bdFailMF, "/dest", "/dest", "FailMem.mkv"); err == nil {
			t.Fatal("MoveBatch 失败应返回错误")
		}
		if bdFailMedia.VideoFileId != "" {
			t.Fatalf("MoveBatch 失败不得提前改写内存中的 VideoFileId：%q", bdFailMedia.VideoFileId)
		}

		// 5. 115 Copy 首轮中转字幕已落库但 ReName 失败后，次轮重试应补重命名并保留 DB SubtitleFiles（不清空）。
		recordedInterSub := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: "2002", PickCode: "copied-sub-pk"}
		interMovie := &models.Media{
			Name:             "Inter115",
			Status:           models.MediaStatusRenamed,
			VideoFileId:      "2001",
			VideoPickCode:    "copied-vid-pk",
			SubtitleFiles:    []*models.MediaMetaFiles{recordedInterSub},
			SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{recordedInterSub}),
		}
		if err := db.Db.Create(interMovie).Error; err != nil {
			t.Fatal(err)
		}
		var (
			interMu        sync.Mutex
			interCopyCalls int
			interRenameTo  string
		)
		clientInter := v115open.NewClient(1, "app", "token", "refresh")
		clientInter.SetTransport(&stub115Transport{handler: func(req *http.Request) (string, error) {
			if req.Body != nil {
				bodyBytes, _ := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
			_ = req.ParseForm()
			interMu.Lock()
			defer interMu.Unlock()
			switch {
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info"):
				p := filepath.ToSlash(req.FormValue("path"))
				switch {
				case strings.HasSuffix(p, "/New.mkv"):
					return `{"state":true,"code":0,"data":{"file_id":"2001","pick_code":"copied-vid-pk","file_name":"New.mkv"}}`, nil
				case strings.HasSuffix(p, "/raw.zh.srt"):
					return `{"state":true,"code":0,"data":{"file_id":"2002","pick_code":"copied-sub-pk","file_name":"raw.zh.srt"}}`, nil
				default:
					return `{"state":false,"code":231011,"message":"not found"}`, nil
				}
			case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
				interCopyCalls++
				return `{"state":true,"code":0}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
				if req.FormValue("file_id") == "2002" {
					interRenameTo = req.FormValue("file_name")
				}
				return `{"state":true,"code":0}`, nil
			default:
				return `{"state":true,"code":0}`, nil
			}
		}})
		t.Cleanup(func() { _ = clientInter.Close() })
		rInter := NewRename115(t.Context(), &models.ScrapePath{SourceType: models.SourceType115}, clientInter)
		srcInterSub := &models.MediaMetaFiles{FileName: "raw.zh.srt", FileId: "1002", PickCode: "src-sub-pk"}
		mfInter := &models.ScrapeMediaFile{
			MediaType: models.MediaTypeMovie, SourceType: models.SourceType115, RenameType: models.RenameTypeCopy,
			Path: "/src", VideoFilename: "raw.mkv", VideoFileId: "1001", VideoPickCode: "src-vid-pk", VideoExt: ".mkv",
			NewVideoBaseName: "New",
			MediaFiles:       models.MediaFiles{SubtitleFiles: []*models.MediaMetaFiles{srcInterSub}, SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{srcInterSub})},
			Media:            interMovie,
		}
		if err := rInter.RenameAndMove(mfInter, "/dest", "3001", "New.mkv"); err != nil {
			t.Fatalf("115 Copy 中转已落库字幕重试失败：%v", err)
		}
		interMu.Lock()
		gotInterCopies, gotInterRename := interCopyCalls, interRenameTo
		interMu.Unlock()
		if gotInterCopies != 0 || gotInterRename != "New.zh.srt" {
			t.Fatalf("115 Copy 中转已落库字幕重试应零重复 Copy 并补重命名为 New.zh.srt：copies=%d rename=%q", gotInterCopies, gotInterRename)
		}
		var persistedInter models.Media
		if err := db.Db.First(&persistedInter, interMovie.ID).Error; err != nil {
			t.Fatal(err)
		}
		persistedInter.DecodeJson()
		if len(persistedInter.SubtitleFiles) != 1 || persistedInter.SubtitleFiles[0].FileId != "2002" || persistedInter.SubtitleFiles[0].FileName != "New.zh.srt" {
			t.Fatalf("115 Copy 中转字幕重试后 DB 字幕记录异常：%+v", persistedInter.SubtitleFiles)
		}
	})
}

func TestRenameLocalExistsAndRenameRejectsDanglingSymlinkOrJunction(t *testing.T) {
	setupRenameBugTestEnv(t)
	renamer := NewRenameLocal(t.Context(), &models.ScrapePath{SourceType: models.SourceTypeLocal})

	// 1. 悬空目录联接/目录软链（Windows 无需管理员权限也可经 mklink /J 实测，POSIX 走 os.Symlink）。
	t.Run("broken_dir_link_rejected", func(t *testing.T) {
		base := t.TempDir()
		realTarget := filepath.Join(base, "real-dir")
		if err := os.MkdirAll(realTarget, 0o755); err != nil {
			t.Fatal(err)
		}
		brokenLink := filepath.Join(base, "broken-dir-link")
		if runtime.GOOS == "windows" {
			cmd := exec.Command("cmd", "/C", "mklink", "/J", brokenLink, realTarget)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Skipf("当前环境无法创建目录联接：%v (%s)", err, string(out))
			}
		} else {
			if err := os.Symlink(realTarget, brokenLink); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.RemoveAll(realTarget); err != nil {
			t.Fatal(err)
		}
		got, err := renamer.ExistsAndRename(brokenLink, "restored-dir")
		if err == nil || got != "" {
			t.Fatalf("悬空目录软链/联接必须报错中止回滚，got=(%q, %v)", got, err)
		}
	})

	// 2. 悬空文件软链（POSIX 必跑，Windows 有软链权限时实跑）。
	t.Run("broken_file_symlink_rejected", func(t *testing.T) {
		base := t.TempDir()
		realFile := filepath.Join(base, "origin.mkv")
		if err := os.WriteFile(realFile, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		brokenFileLink := filepath.Join(base, "raw.mkv")
		if err := os.Symlink(realFile, brokenFileLink); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("当前 Windows 环境无文件符号链接权限：%v", err)
			}
			t.Fatal(err)
		}
		if err := os.Remove(realFile); err != nil {
			t.Fatal(err)
		}
		got, err := renamer.ExistsAndRename(brokenFileLink, "Movie.mkv")
		if err == nil || got != "" {
			t.Fatalf("悬空文件软链必须报错中止回滚以防删除整理目录唯一有效副本，got=(%q, %v)", got, err)
		}
		if _, lerr := os.Lstat(brokenFileLink); lerr != nil {
			t.Fatalf("中止回滚后原悬空链接不应被改名或删除：%v", lerr)
		}
	})
}
