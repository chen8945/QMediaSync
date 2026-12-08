package rename

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupRenameBugTestEnv(t *testing.T) {
	t.Helper()
	oldDB, oldLogger, oldV115Log, oldBaiduLog := db.Db, helpers.AppLogger, helpers.V115Log, helpers.BaiduPanLog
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
	t.Cleanup(func() {
		db.Db = oldDB
		helpers.AppLogger = oldLogger
		helpers.V115Log = oldV115Log
		helpers.BaiduPanLog = oldBaiduLog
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
