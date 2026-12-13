package rename

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if err := conn.AutoMigrate(&models.Media{}, &models.MediaEpisode{}); err != nil {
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
						return `{"state":true,"code":0,"data":{"file_id":"dest-sub-en-cid","pick_code":"dest-sub-en-pk","file_name":"NewName.en.srt"}}`, nil
					}
					if copiedPaths[p] {
						switch filepath.Base(p) {
						case "OldName.mkv":
							return `{"state":true,"code":0,"data":{"file_id":"dest-vid-cid","pick_code":"dest-vid-pk","file_name":"OldName.mkv"}}`, nil
						case "OldName.zh.srt":
							return `{"state":true,"code":0,"data":{"file_id":"dest-sub-zh-cid","pick_code":"dest-sub-zh-pk","file_name":"OldName.zh.srt"}}`, nil
						}
					}
					return `{"state":false,"code":404,"message":"not found"}`, nil
				case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
					fid := req.FormValue("file_id")
					copiedIDs = append(copiedIDs, fid)
					switch fid {
					case "src-vid-cid":
						copiedPaths["/dest/Dir/OldName.mkv"] = true
					case "src-sub-zh-cid":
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
				{FileName: "OldName.zh.srt", FileId: "src-sub-zh-cid", PickCode: "src-sub-zh-pk"},
				{FileName: "OldName.en.srt", FileId: "src-sub-en-cid", PickCode: "src-sub-en-pk"},
			}
			mediaFile := &models.ScrapeMediaFile{
				MediaType:        mediaType,
				SourceType:       models.SourceType115,
				RenameType:       models.RenameTypeCopy,
				Path:             "/src/Dir",
				VideoFilename:    "OldName.mkv",
				VideoFileId:      "src-vid-cid",
				VideoPickCode:    "src-vid-pk",
				VideoExt:         ".mkv",
				NewVideoBaseName: "NewName",
				MediaFiles: models.MediaFiles{
					SubtitleFiles:    subs,
					SubtitleFileJson: helpers.JsonString(subs),
				},
			}
			if mediaType == models.MediaTypeMovie {
				movie := &models.Media{Name: "NewName"}
				if err := db.Db.Create(movie).Error; err != nil {
					t.Fatal(err)
				}
				mediaFile.Media = movie
			} else {
				ep := &models.MediaEpisode{SeasonNumber: 1, EpisodeNumber: 1}
				if err := db.Db.Create(ep).Error; err != nil {
					t.Fatal(err)
				}
				// 显式将 Media 置空，验证剧集复制不会误写入 mediaFile.Media.SubtitleFiles 导致 panic！
				mediaFile.Media = nil
				mediaFile.MediaEpisode = ep
			}

			renamer := NewRename115(t.Context(), &models.ScrapePath{}, client)
			if err := renamer.RenameAndMove(mediaFile, "/dest/Dir", "dest-dir-cid", "NewName.mkv"); err != nil {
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
			if gotSubs[0].FileName != "NewName.zh.srt" || gotSubs[0].FileId != "dest-sub-zh-cid" {
				t.Fatalf("第 1 条复制字幕信息异常：%+v", gotSubs[0])
			}
			if gotSubs[1].FileName != "NewName.en.srt" || gotSubs[1].FileId != "dest-sub-en-cid" {
				t.Fatalf("第 2 条已存在字幕信息异常：%+v", gotSubs[1])
			}
			mu.Lock()
			gotCopied := append([]string(nil), copiedIDs...)
			gotRenamedZh := renamedTo["dest-sub-zh-cid"]
			mu.Unlock()
			// 只复制视频和尚未存在的 zh 字幕，不重复复制已存在的 en 字幕
			if len(gotCopied) != 2 || gotCopied[0] != "src-vid-cid" || gotCopied[1] != "src-sub-zh-cid" {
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

// 回归验证 B-M2：目标视频已存在时，RenameBaiduPan.RenameAndMove(move/copy) 不得提前返回跳过字幕搬运与 DB 持久化。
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

	t.Run("Move模式目标已存在且无字幕跳过MoveBatch并落库VideoFileId", func(t *testing.T) {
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
			VideoPickCode:    "src-pk",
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
			t.Fatalf("目标视频已存在且无字幕时不应调用 MoveBatch，实际 %d 次", gotMoves)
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

	t.Run("Move模式目标已存在且有字幕时仅移动字幕并落库", func(t *testing.T) {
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
			VideoPickCode:    "src-pk",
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

	t.Run("Copy模式目标已存在时跳过视频CopyBatch并落库VideoFileId", func(t *testing.T) {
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
			VideoPickCode:    "src-pk",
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
			t.Fatalf("目标视频已存在且无字幕时不应调用 CopyBatch，实际 %d 次", gotCopies)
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
		mu         sync.Mutex
		nfoLookups int
		nfoRenames int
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
			if strings.HasSuffix(p, "NewName.mkv") {
				return `{"state":true,"code":0,"data":{"file_id":"dest-vid-cid","pick_code":"dest-vid-pk","file_name":"NewName.mkv"}}`, nil
			}
			if strings.HasSuffix(p, "OldName.nfo") {
				nfoLookups++
			}
			return `{"state":false,"code":404,"message":"not found"}`, nil
		case strings.HasSuffix(req.URL.Path, "/open/ufile/copy"):
			if req.FormValue("file_id") == "src-nfo-cid" {
				return `{"state":false,"code":500,"message":"copy failed"}`, nil
			}
			return `{"state":true,"code":0}`, nil
		case strings.HasSuffix(req.URL.Path, "/open/ufile/update"):
			nfoRenames++
			return `{"state":true,"code":0}`, nil
		default:
			return `{"state":true,"code":0}`, nil
		}
	}}

	client := v115open.NewClient(1, "app", "token", "refresh")
	client.SetTransport(transport)

	mediaFile := &models.ScrapeMediaFile{
		MediaType:        models.MediaTypeOther,
		ScrapeType:       models.ScrapeTypeOnlyRename,
		SourceType:       models.SourceType115,
		RenameType:       models.RenameTypeCopy,
		Path:             "/src/Other",
		VideoFilename:    "OldName.mkv",
		VideoFileId:      "src-vid-cid",
		VideoPickCode:    "src-vid-pk",
		VideoExt:         ".mkv",
		NewVideoBaseName: "NewName",
		MediaFiles: models.MediaFiles{
			NfoFileId:   "src-nfo-cid",
			NfoFileName: "OldName.nfo",
		},
		Media:        nil, // 验证 nil Media 不 panic
		MediaEpisode: nil,
	}

	renamer := NewRename115(t.Context(), &models.ScrapePath{}, client)
	if err := renamer.RenameAndMove(mediaFile, "/dest/Other", "dest-dir-cid", "NewName.mkv"); err != nil {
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
				return `{"state":true,"code":0,"data":{"file_id":"tvshow-cid","file_name":"Show"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodGet:
				cidLookups++
				return `{"state":true,"code":0,"data":{"file_id":"tvshow-cid","file_name":"Show","count":"0","paths":[]}}`, nil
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
			SourcePathId: "root-cid",
			VideoExtList: []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePathId: "root-cid",
			Path:         "/src/Show/Season 1",
			PathId:       "season-cid",
			TvshowPath:   "/src/Show",
			TvshowPathId: "tvshow-cid",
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
		if len(deletedFileID) != 2 || deletedFileID[0] != "season-cid" || deletedFileID[1] != "tvshow-cid" {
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
				if req.URL.Query().Get("cid") == "tvshow-cid" {
					return `{"state":true,"code":0,"count":1,"data":[{"fid":"season-2-cid","fn":"Season 2","fc":"0"}]}`, nil
				}
				return `{"state":true,"code":0,"count":0,"data":[]}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodPost:
				return `{"state":true,"code":0,"data":{"file_id":"tvshow-cid","file_name":"Show"}}`, nil
			case strings.HasSuffix(req.URL.Path, "/open/folder/get_info") && req.Method == http.MethodGet:
				return `{"state":true,"code":0,"data":{"file_id":"tvshow-cid","file_name":"Show","count":"1","paths":[{"file_id":"root-cid","file_name":"src"}]}}`, nil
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
			SourcePathId:          "root-cid",
			ForceDeleteSourcePath: true,
			VideoExtList:          []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeTvShow,
			SourcePathId: "root-cid",
			Path:         "/src/Show/Season 1",
			PathId:       "season-cid",
			TvshowPath:   "/src/Show",
			TvshowPathId: "tvshow-cid",
		}
		renamer := NewRename115(t.Context(), sp, client)
		if err := renamer.RemoveMediaSourcePath(mediaFile, sp); err != nil {
			t.Fatalf("RemoveMediaSourcePath failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(deletedFileID) != 1 || deletedFileID[0] != "season-cid" {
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
				return `{"state":true,"code":0,"data":{"file_id":"root-cid","file_name":"src"}}`, nil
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
			SourcePathId: "root-cid",
			VideoExtList: []string{".mkv"},
		}
		mediaFile := &models.ScrapeMediaFile{
			MediaType:    models.MediaTypeMovie,
			SourcePathId: "root-cid",
			Path:         "/src/MovieDir",
			PathId:       "movie-dir-cid",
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
		if len(deletedFileID) != 1 || deletedFileID[0] != "movie-dir-cid" {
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
