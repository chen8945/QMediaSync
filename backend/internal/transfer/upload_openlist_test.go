package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 重复运行测试时也使用新账号，确保首批 worker 命中冷缓存。
var openListQueueAccountID atomic.Uint32

func writeOpenListResponse(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// 使用真实上传队列和 HTTP 替身，防止只验证调度器而遗漏驱动共享状态的竞态。
func TestUploadQueueOpenListConcurrency(t *testing.T) {
	for _, tt := range []struct {
		name        string
		concurrency int
		accounts    int
	}{
		{name: "单 worker 对照", concurrency: 1, accounts: 1},
		{name: "同账号并发", concurrency: 4, accounts: 1},
		{name: "不同账号并发", concurrency: 4, accounts: 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oldOpenListLog := helpers.OpenListLog
			t.Cleanup(func() {
				helpers.OpenListLog = oldOpenListLog
			})
			setupUpload115ProcessedTestDB(t)
			helpers.OpenListLog = helpers.AppLogger
			if err := db.Db.AutoMigrate(&models.Account{}, &models.StrmGenerationTask{}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			db.Db = db.Db.WithContext(ctx)

			taskCount := 2 * tt.concurrency
			tasks := make([]*models.DbUploadTask, taskCount)
			byPath := make(map[string]int, taskCount)
			started := make(chan struct{}, taskCount)
			release := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
			var requestsMu sync.Mutex
			requests := make(map[string]int)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var remotePath string
				switch r.URL.Path {
				case "/api/fs/put":
					if r.Method != http.MethodPut {
						t.Errorf("上传方法 = %s，期望 PUT", r.Method)
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
					decodedPath, err := url.PathUnescape(r.Header.Get("File-Path"))
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					remotePath = decodedPath
				case "/api/fs/get":
					var body struct {
						Path string `json:"path"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					remotePath = body.Path
				default:
					t.Errorf("意外请求：%s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				index, ok := byPath[remotePath]
				if !ok {
					t.Errorf("未知上传路径：%s", remotePath)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				task := tasks[index]
				if got, want := r.Header.Get("Authorization"), fmt.Sprintf("token-%d", task.AccountId); got != want {
					t.Errorf("路径 %s 的 Token = %q，期望 %q", remotePath, got, want)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.URL.Path == "/api/fs/get" {
					writeOpenListResponse(w, fmt.Sprintf(`{"code":200,"data":{"id":%q,"modified":"2026-09-01T12:00:00Z"}}`, "object-"+task.FileName))
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != task.FileName {
					t.Errorf("路径 %s 的上传内容 = %q，错误 = %v", remotePath, body, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requestsMu.Lock()
				requests[remotePath]++
				requestsMu.Unlock()
				started <- struct{}{}
				select {
				case <-release[index/tt.concurrency]:
				case <-ctx.Done():
					return
				}
				writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"uploaded","state":2,"status":"succeeded"}}}`)
			}))
			t.Cleanup(server.Close)

			accounts := make([]*models.Account, tt.accounts)
			for i := range accounts {
				id := uint(1_000_000 + openListQueueAccountID.Add(1))
				accounts[i] = &models.Account{
					ID:         id,
					SourceType: models.SourceTypeOpenList,
					BaseUrl:    server.URL,
					Token:      fmt.Sprintf("token-%d", id),
				}
				if err := db.Db.Create(accounts[i]).Error; err != nil {
					t.Fatal(err)
				}
			}
			localDir := t.TempDir()
			for i := range tasks {
				fileName := fmt.Sprintf("%d.nfo", i)
				localPath := filepath.Join(localDir, fileName)
				if err := os.WriteFile(localPath, []byte(fileName), 0o600); err != nil {
					t.Fatal(err)
				}
				tasks[i] = &models.DbUploadTask{
					AccountId:      accounts[i%tt.accounts].ID,
					SyncPathId:     1,
					Source:         models.UploadSourceStrm,
					SourceType:     models.SourceTypeOpenList,
					Status:         models.UploadStatusPending,
					LocalFullPath:  localPath,
					RemoteFullPath: "/remote/" + fileName,
					FileName:       fileName,
				}
				if err := db.Db.Create(tasks[i]).Error; err != nil {
					t.Fatal(err)
				}
				byPath[tasks[i].RemoteFullPath] = i
			}

			// 账号查询完成后同时放行，稳定覆盖客户端首次创建的并发入口。
			accountReady := make(chan struct{}, taskCount)
			startClients := make(chan struct{})
			if err := db.Db.Callback().Query().After("gorm:after_query").Register("qms:test_openlist_clients", func(tx *gorm.DB) {
				if _, ok := tx.Statement.Dest.(*models.Account); ok {
					accountReady <- struct{}{}
					select {
					case <-startClients:
					case <-ctx.Done():
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			waitBatch := func(ch <-chan struct{}) {
				t.Helper()
				for range tt.concurrency {
					select {
					case <-ch:
					case <-ctx.Done():
						t.Fatal("上传未能按配置并发执行")
					}
				}
			}
			queue := NewUploadQueue(tt.concurrency)
			t.Cleanup(func() {
				cancel()
				queue.Stop()
				queue.workers.Wait()
			})
			queue.Start()
			queue.Signal()
			waitBatch(accountReady)
			close(startClients)
			waitBatch(started)
			queue.Signal()
			close(release[0])
			waitBatch(started)
			queue.Stop()
			close(release[1])
			queue.workers.Wait()

			for _, task := range tasks {
				var got models.DbUploadTask
				if err := db.Db.First(&got, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if got.Status != models.UploadStatusCompleted || got.RemoteFileId != "object-"+task.FileName {
					t.Fatalf("上传 %d 未正确完成：status=%s remote_file_id=%q error=%q", task.ID, got.Status.String(), got.RemoteFileId, got.Error)
				}
				var strmTasks []models.StrmGenerationTask
				if err := db.Db.Where("upload_task_id = ?", task.ID).Find(&strmTasks).Error; err != nil {
					t.Fatal(err)
				}
				if len(strmTasks) != 1 || strmTasks[0].FileId != got.RemoteFileId || strmTasks[0].Path != "/remote" {
					t.Fatalf("上传 %d 的 STRM 任务 = %+v，期望唯一且保留远端 ID 与目录", task.ID, strmTasks)
				}
				requestsMu.Lock()
				count := requests[task.RemoteFullPath]
				requestsMu.Unlock()
				if count != 1 {
					t.Fatalf("路径 %s 的上传次数 = %d，期望 1", task.RemoteFullPath, count)
				}
			}
		})
	}
}

func TestUploadQueueOpenListShutdownWaitsForJoinedAuthRefresh(t *testing.T) {
	for _, phase := range []string{"upload", "detail"} {
		t.Run(phase, func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			oldLogger := helpers.OpenListLog
			helpers.OpenListLog = helpers.AppLogger
			t.Cleanup(func() { helpers.OpenListLog = oldLogger })
			openlist.SetTokenSaveCallback(nil)
			t.Cleanup(func() { openlist.SetTokenSaveCallback(nil) })
			if err := db.Db.AutoMigrate(&models.Account{}); err != nil {
				t.Fatal(err)
			}
			loginStarted, saveStarted := make(chan struct{}), make(chan struct{})
			loginGate, saveGate := make(chan struct{}), make(chan struct{})
			releaseLogin := sync.OnceFunc(func() { close(loginGate) })
			releaseSave := sync.OnceFunc(func() { close(saveGate) })
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/auth/login":
					close(loginStarted)
					<-loginGate
					writeOpenListResponse(w, `{"code":200,"data":{"token":"refreshed-token"}}`)
				case "/api/fs/put":
					if r.Method != http.MethodPut {
						t.Errorf("上传方法 = %s，期望 PUT", r.Method)
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
					_, _ = io.Copy(io.Discard, r.Body)
					if phase == "upload" {
						writeOpenListResponse(w, `{"code":401,"message":"expired"}`)
					} else {
						writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"uploaded","state":2,"status":"succeeded"}}}`)
					}
				case "/api/fs/get":
					writeOpenListResponse(w, `{"code":401,"message":"expired"}`)
				default:
					t.Errorf("意外请求：%s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			account := &models.Account{ID: uint(1_000_000 + openListQueueAccountID.Add(1)), SourceType: models.SourceTypeOpenList,
				BaseUrl: server.URL, Username: "user", Password: "password", Token: "expired-token"}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			openlist.SetTokenSaveCallback(func(event openlist.TokenSaveEvent) error {
				err := clients.HandleOpenListTokenSaveSync(event)
				close(saveStarted)
				<-saveGate
				return err
			})
			localPath := filepath.Join(t.TempDir(), "movie.nfo")
			if err := os.WriteFile(localPath, []byte("movie"), 0o600); err != nil {
				t.Fatal(err)
			}
			task := &models.DbUploadTask{AccountId: account.ID, Source: models.UploadSourceStrm, SourceType: models.SourceTypeOpenList,
				Status: models.UploadStatusPending, LocalFullPath: localPath, RemoteFullPath: "/movie.nfo", FileName: "movie.nfo"}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			queue := NewUploadQueue(1)
			t.Cleanup(func() {
				releaseLogin()
				releaseSave()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := queue.Shutdown(ctx); err != nil {
					t.Error(err)
				}
				server.Close()
			})
			wait := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(3 * time.Second):
					t.Fatal("上传未到达认证边界")
				}
			}
			assertUnfinished := func() {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				defer cancel()
				if err := queue.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("认证工作未退出时不能报告上传已排空：%v", err)
				}
			}
			queue.Start()
			queue.Signal()
			wait(loginStarted)
			assertUnfinished()
			releaseLogin()
			wait(saveStarted)
			assertUnfinished()
			releaseSave()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := queue.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			var savedAccount models.Account
			if err := db.Db.First(&savedAccount, account.ID).Error; err != nil {
				t.Fatal(err)
			}
			if savedAccount.Token != "refreshed-token" {
				t.Fatal("排空前应完成已加入的认证保存")
			}
			var savedTask models.DbUploadTask
			if err := db.Db.First(&savedTask, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if savedTask.Status != models.UploadStatusPending || savedTask.StartTime != 0 || savedTask.EndTime != 0 || savedTask.Error != "" || savedTask.RetryCount != 0 {
				t.Fatalf("最终取消应保留可恢复上传：%+v", savedTask)
			}
		})
	}
}

func TestUploadOpenListDirectoryMonitorTaskGateSourceCleanup(t *testing.T) {
	t.Cleanup(openlist.OverrideDefaultUploadTaskPollIntervalsForTest([]time.Duration{time.Millisecond}))
	t.Cleanup(openlist.OverrideRetryDelayForTest(time.Millisecond))
	setupFixture := func(t *testing.T, handler http.HandlerFunc) (*models.DbUploadTask, *models.DirectoryUploadProcessedFile, string, *[]uint) {
		t.Helper()
		oldOpenListLog := helpers.OpenListLog
		t.Cleanup(func() { helpers.OpenListLog = oldOpenListLog })
		setupTransferTestDB(t)
		helpers.OpenListLog = helpers.AppLogger

		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(2_600_000 + openListQueueAccountID.Add(1))},
			SourceType: models.SourceTypeOpenList,
			Name:       "ol-task-gate",
			BaseUrl:    server.URL,
			Token:      "ol-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}

		watchRoot := t.TempDir()
		srcFile := filepath.Join(watchRoot, "episode.mkv")
		if err := os.WriteFile(srcFile, []byte("openlist-async-payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(srcFile)
		if err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceTypeOpenList,
			Enabled:                  true,
			MonitorPath:              watchRoot,
			RemoteRootPath:           "/alist/pure",
			Recursive:                true,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		scopeHash := models.BuildDirectoryUploadScopeHash(rule)
		fp := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			AccountId:             account.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			SourceType:            models.SourceTypeOpenList,
			LocalFullPath:         srcFile,
			RelativePath:          "episode.mkv",
			SourceFingerprint:     fp,
			RemoteFullPath:        "/alist/pure/episode.mkv",
			FileName:              "episode.mkv",
			FileSize:              info.Size(),
			LocalMtime:            info.ModTime().UTC().UnixMilli(),
			LocalMtimeNs:          info.ModTime().UnixNano(),
			Status:                models.UploadStatusPending,
			SourceCleanupStatus:   models.UploadSourceCleanupStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		processed := &models.DirectoryUploadProcessedFile{
			RuleId:            rule.ID,
			AccountId:         account.ID,
			ScopeHash:         scopeHash,
			SourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, "episode.mkv"),
			RelativePath:      "episode.mkv",
			LocalFullPath:     srcFile,
			SourceFingerprint: fp,
			FileSize:          info.Size(),
			LocalMtimeNs:      info.ModTime().UnixNano(),
			Result:            models.DirectoryUploadProcessedResultQueued,
			UploadTaskId:      task.ID,
		}
		if err := db.Db.Create(processed).Error; err != nil {
			t.Fatal(err)
		}
		var hookCalls []uint
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			hookCalls = append(hookCalls, uploadTaskID)
			return nil
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })
		return task, processed, srcFile, &hookCalls
	}

	t.Run("异步上传任务失败时不标记完成且不触发删源", func(t *testing.T) {
		task, _, srcFile, hookCalls := setupFixture(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/fs/put":
				_, _ = io.Copy(io.Discard, r.Body)
				writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"tid-fail","state":0,"status":"pending"}}}`)
			case "/api/task/upload/info":
				writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-fail","state":7,"status":"uploading","error":"upstream disk full"}}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		ExecuteUploadTask(t.Context(), task)

		var got models.DbUploadTask
		if err := db.Db.First(&got, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.Status != models.UploadStatusFailed || len(*hookCalls) != 0 {
			t.Fatalf("上游任务失败时不得成功收尾或触发删源：status=%s hooks=%v", got.Status.String(), *hookCalls)
		}
		if _, err := os.Stat(srcFile); err != nil {
			t.Fatalf("本地源文件必须保留：%v", err)
		}
	})

	t.Run("查询任务接口返回403或缺少任务ID时不误删本地源文件", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			put  string
			info int
		}{
			{name: "403权限不足", put: `{"code":200,"data":{"task":{"id":"tid-403","state":1,"status":"running"}}}`, info: http.StatusForbidden},
			{name: "缺失任务ID", put: `{"code":200,"data":{"task":{"id":"","state":0,"status":"pending"}}}`, info: http.StatusOK},
			{name: "无任务ID但state为2不得绕过", put: `{"code":200,"data":{"task":{"id":"","state":2,"status":"succeeded"}}}`, info: http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				task, _, srcFile, hookCalls := setupFixture(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/fs/put":
						_, _ = io.Copy(io.Discard, r.Body)
						writeOpenListResponse(w, tc.put)
					case "/api/task/upload/info":
						w.WriteHeader(tc.info)
						writeOpenListResponse(w, `{"code":403,"message":"forbidden"}`)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				})
				ExecuteUploadTask(t.Context(), task)
				var got models.DbUploadTask
				if err := db.Db.First(&got, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if got.Status != models.UploadStatusFailed || len(*hookCalls) != 0 {
					t.Fatalf("异常终态不得完成或触发删源：status=%s hooks=%v", got.Status.String(), *hookCalls)
				}
				if _, err := os.Stat(srcFile); err != nil {
					t.Fatalf("本地源文件必须保留：%v", err)
				}
			})
		}
	})

	t.Run("等待异步任务进入succeeded后才完成任务并触发删源收尾", func(t *testing.T) {
		var polls atomic.Int32
		task, processed, _, hookCalls := setupFixture(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/fs/put":
				_, _ = io.Copy(io.Discard, r.Body)
				writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"tid-ok","state":0,"status":"pending"}}}`)
			case "/api/task/upload/info":
				if polls.Add(1) == 1 {
					writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-ok","state":1,"status":"running"}}`)
					return
				}
				writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-ok","state":2,"status":"succeeded"}}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		ExecuteUploadTask(t.Context(), task)

		if polls.Load() < 2 {
			t.Fatalf("应轮询等待上游任务从 running 转入 succeeded，实际查询 %d 次", polls.Load())
		}
		var got models.DbUploadTask
		if err := db.Db.First(&got, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.Status != models.UploadStatusCompleted || len(*hookCalls) != 1 || (*hookCalls)[0] != task.ID {
			t.Fatalf("确认 succeeded 后应完成任务并触发删源收尾：status=%s hooks=%v err=%q", got.Status.String(), *hookCalls, got.Error)
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotProcessed.Result != models.DirectoryUploadProcessedResultUploaded {
			t.Fatalf("processed.Result = %q, want uploaded", gotProcessed.Result)
		}
	})

	t.Run("异步等待期间取消保留remote_task_id恢复后直接续等不重复上传，终态失败后清空以便重试", func(t *testing.T) {
		var putCalls atomic.Int32
		var infoCalls atomic.Int32
		pollEntered := make(chan struct{}, 1)
		var returnState atomic.Int32
		returnState.Store(openlist.UploadTaskStateRunning)

		task, _, _, hookCalls := setupFixture(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/fs/put":
				putCalls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"tid-resume","state":0,"status":"pending"}}}`)
			case "/api/task/upload/info":
				infoCalls.Add(1)
				select {
				case pollEntered <- struct{}{}:
				default:
				}
				switch returnState.Load() {
				case openlist.UploadTaskStateSucceeded:
					writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-resume","state":2,"status":"succeeded","progress":100}}`)
				case openlist.UploadTaskStateFailed:
					writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-resume","state":7,"status":"uploading","error":"upstream failed"}}`)
				default:
					writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-resume","state":1,"status":"uploading","progress":33.5}}`)
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})

		// 1. 首次执行进入轮询后取消，任务回退 Pending 且持久化保留 remote_task_id。
		ctx1, cancel1 := context.WithCancel(t.Context())
		done1 := make(chan struct{})
		go func() {
			ExecuteUploadTask(ctx1, task)
			close(done1)
		}()
		select {
		case <-pollEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("等待进入任务轮询超时")
		}
		cancel1()
		<-done1

		var afterCancel models.DbUploadTask
		if err := db.Db.First(&afterCancel, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if afterCancel.Status != models.UploadStatusPending || afterCancel.RemoteTaskId != "tid-resume" {
			t.Fatalf("取消后应回退 Pending 并保留 remote_task_id：status=%s remote_task_id=%q", afterCancel.Status.String(), afterCancel.RemoteTaskId)
		}
		if putCalls.Load() != 1 || len(*hookCalls) != 0 {
			t.Fatalf("取消前应只 PUT 一次且未删源：put=%d hooks=%v", putCalls.Load(), *hookCalls)
		}

		// 2. 恢复执行应直接续等而不重复 PUT；遇到终态失败后清空 remote_task_id。
		returnState.Store(openlist.UploadTaskStateFailed)
		ExecuteUploadTask(t.Context(), &afterCancel)
		var afterFail models.DbUploadTask
		if err := db.Db.First(&afterFail, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if putCalls.Load() != 1 {
			t.Fatalf("恢复续等不得重复 PUT：put=%d", putCalls.Load())
		}
		if afterFail.Status != models.UploadStatusFailed || afterFail.RemoteTaskId != "" || len(*hookCalls) != 0 {
			t.Fatalf("续等失败应清空 remote_task_id 且不删源：status=%s remote_task_id=%q hooks=%v", afterFail.Status.String(), afterFail.RemoteTaskId, *hookCalls)
		}

		// 3. 重新置回 Pending 重试应重新 PUT 并等待成功收尾。
		if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", task.ID).Update("status", models.UploadStatusPending).Error; err != nil {
			t.Fatal(err)
		}
		afterFail.Status = models.UploadStatusPending
		returnState.Store(openlist.UploadTaskStateSucceeded)
		ExecuteUploadTask(t.Context(), &afterFail)
		var afterRetry models.DbUploadTask
		if err := db.Db.First(&afterRetry, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if putCalls.Load() != 2 || afterRetry.Status != models.UploadStatusCompleted || len(*hookCalls) != 1 {
			t.Fatalf("清空后重试应重新 PUT 并成功删源：put=%d status=%s hooks=%v err=%q", putCalls.Load(), afterRetry.Status.String(), *hookCalls, afterRetry.Error)
		}
		if infoCalls.Load() < 3 {
			t.Fatalf("续等与重试期间应持续查询任务接口，infoCalls=%d", infoCalls.Load())
		}
	})

	t.Run("停滞超时清空remote_task_id以便重试重新上传", func(t *testing.T) {
		var putCalls atomic.Int32
		task, _, _, _ := setupFixture(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/fs/put":
				putCalls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"tid-zombie","state":0,"status":"pending"}}}`)
			case "/api/task/upload/info":
				writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-zombie","state":1,"status":"uploading","progress":10.5}}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		account, err := models.GetAccountById(task.AccountId)
		if err != nil {
			t.Fatal(err)
		}
		client := clients.GetOpenListClient(account)
		client.SetUploadTaskPollIntervals([]time.Duration{2 * time.Millisecond})
		client.SetUploadTaskStallTimeout(10 * time.Millisecond)

		ExecuteUploadTask(t.Context(), task)

		var afterStall models.DbUploadTask
		if err := db.Db.First(&afterStall, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if afterStall.Status != models.UploadStatusFailed || afterStall.RemoteTaskId != "" {
			t.Fatalf("停滞超时应标记失败并清空 remote_task_id：status=%s remote_task_id=%q", afterStall.Status.String(), afterStall.RemoteTaskId)
		}
		if putCalls.Load() != 1 {
			t.Fatalf("期望 1 次 PUT，实际 %d", putCalls.Load())
		}
	})

	t.Run("STRM元数据续等期间本地文件被修改则跳过os.Chtimes保留新修改时间", func(t *testing.T) {
		oldOpenListLog := helpers.OpenListLog
		t.Cleanup(func() { helpers.OpenListLog = oldOpenListLog })
		setupTransferTestDB(t)
		helpers.OpenListLog = helpers.AppLogger

		var phase atomic.Int32
		var getCalls atomic.Int32
		pollEntered := make(chan struct{}, 1)
		remoteModified := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/fs/put":
				_, _ = io.Copy(io.Discard, r.Body)
				writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"tid-strm-nfo","state":0,"status":"pending"}}}`)
			case "/api/task/upload/info":
				select {
				case pollEntered <- struct{}{}:
				default:
				}
				if phase.Load() == 0 {
					writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-strm-nfo","state":1,"status":"uploading","progress":25.5}}`)
					return
				}
				writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-strm-nfo","state":2,"status":"succeeded","progress":100}}`)
			case "/api/fs/get":
				getCalls.Add(1)
				writeOpenListResponse(w, fmt.Sprintf(`{"code":200,"data":{"id":"f-nfo","name":"movie.nfo","size":10,"modified":"%s"}}`, remoteModified.Format(time.RFC3339)))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(2_600_000 + openListQueueAccountID.Add(1))},
			SourceType: models.SourceTypeOpenList,
			Name:       "ol-strm-nfo",
			BaseUrl:    server.URL,
			Token:      "ol-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		nfoPath := filepath.Join(t.TempDir(), "movie.nfo")
		if err := os.WriteFile(nfoPath, []byte("<old-nfo/>"), 0o600); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			AccountId:      account.ID,
			SourceType:     models.SourceTypeOpenList,
			LocalFullPath:  nfoPath,
			RemoteFullPath: "/media/movie.nfo",
			FileName:       "movie.nfo",
			Status:         models.UploadStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		ctx1, cancel1 := context.WithCancel(t.Context())
		done1 := make(chan struct{})
		go func() {
			ExecuteUploadTask(ctx1, task)
			close(done1)
		}()
		select {
		case <-pollEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("等待进入任务轮询超时")
		}
		cancel1()
		<-done1

		// 暂停期间用户修改了本地 movie.nfo，修改时间晚于旧远端时间。
		newerMtime := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
		if err := os.WriteFile(nfoPath, []byte("<updated-new-nfo-content/>"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(nfoPath, newerMtime, newerMtime); err != nil {
			t.Fatal(err)
		}

		var reloaded models.DbUploadTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		phase.Store(1)
		ExecuteUploadTask(t.Context(), &reloaded)

		infoAfter, err := os.Stat(nfoPath)
		if err != nil {
			t.Fatal(err)
		}
		if !infoAfter.ModTime().UTC().Equal(newerMtime) {
			t.Fatalf("本地已修改的 STRM 元数据文件不得被旧远端时间覆盖：got=%v want=%v", infoAfter.ModTime().UTC(), newerMtime)
		}
		if getCalls.Load() != 1 {
			t.Fatalf("STRM 续等核实应复用单次 /api/fs/get 详情结果，实际调用 %d 次", getCalls.Load())
		}
	})

	t.Run("复用历史remote_task_id返回成功但远端文件已缺失或被替换时绝不删源并清空任务ID重传", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			getResp         string
			httpStatus      int
			wantClearedTID  bool
			wantCompleteNow bool
		}{
			{
				name:           "远端文件已删除_业务500_object_not_found",
				getResp:        `{"code":500,"message":"object not found"}`,
				httpStatus:     http.StatusOK,
				wantClearedTID: true,
			},
			{
				name:           "远端文件被替换为不同大小",
				getResp:        `{"code":200,"data":{"id":"obj-other","name":"episode.mkv","size":999,"is_dir":false}}`,
				httpStatus:     http.StatusOK,
				wantClearedTID: true,
			},
			{
				name:           "远端文件SHA1不匹配",
				getResp:        `{"code":200,"data":{"id":"obj-bad-hash","name":"episode.mkv","size":22,"is_dir":false,"hash_info":{"sha1":"0000000000000000000000000000000000000000"}}}`,
				httpStatus:     http.StatusOK,
				wantClearedTID: true,
			},
			{
				name:           "查详情遇临时503保留remote_task_id不删源",
				getResp:        `{"code":503,"message":"service unavailable"}`,
				httpStatus:     http.StatusServiceUnavailable,
				wantClearedTID: false,
			},
			{
				name:            "远端文件存在且大小一致无hash_info允许完成收尾",
				getResp:         `{"code":200,"data":{"id":"obj-ok","name":"episode.mkv","size":22,"is_dir":false}}`,
				httpStatus:      http.StatusOK,
				wantCompleteNow: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var putCalls atomic.Int32
				var getCalls atomic.Int32
				task, _, srcFile, hookCalls := setupFixture(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/fs/put":
						putCalls.Add(1)
						_, _ = io.Copy(io.Discard, r.Body)
						writeOpenListResponse(w, `{"code":200,"data":{"task":{"id":"tid-reupload","state":2,"status":"succeeded"}}}`)
					case "/api/task/upload/info":
						writeOpenListResponse(w, `{"code":200,"data":{"id":"tid-old","state":2,"status":"succeeded","progress":100}}`)
					case "/api/fs/get":
						getCalls.Add(1)
						w.WriteHeader(tc.httpStatus)
						writeOpenListResponse(w, tc.getResp)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				})
				if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", task.ID).Update("remote_task_id", "tid-old").Error; err != nil {
					t.Fatal(err)
				}
				task.RemoteTaskId = "tid-old"

				ExecuteUploadTask(t.Context(), task)

				var got models.DbUploadTask
				if err := db.Db.First(&got, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if getCalls.Load() < 1 {
					t.Fatal("续等历史任务成功前必须调用 /api/fs/get 核实远端文件")
				}
				if tc.wantCompleteNow {
					if putCalls.Load() != 0 || got.Status != models.UploadStatusCompleted || got.RemoteFileId != "obj-ok" || len(*hookCalls) != 1 {
						t.Fatalf("远端文件核实通过时应无需重传直接收尾：put=%d status=%s remote_file_id=%q hooks=%v err=%q", putCalls.Load(), got.Status.String(), got.RemoteFileId, *hookCalls, got.Error)
					}
					return
				}
				if got.Status != models.UploadStatusFailed || len(*hookCalls) != 0 {
					t.Fatalf("远端核实未通过时绝不可标完成或触发删源：status=%s hooks=%v", got.Status.String(), *hookCalls)
				}
				if _, err := os.Stat(srcFile); err != nil {
					t.Fatalf("本地唯一源文件必须保留：%v", err)
				}
				if tc.wantClearedTID {
					if got.RemoteTaskId != "" {
						t.Fatalf("远端文件缺失或内容不符应清空 remote_task_id，实际=%q", got.RemoteTaskId)
					}
					// 清空后重新排队应走全新 PUT 真正上传并完成。
					if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", task.ID).Update("status", models.UploadStatusPending).Error; err != nil {
						t.Fatal(err)
					}
					got.Status = models.UploadStatusPending
					ExecuteUploadTask(t.Context(), &got)
					var afterRetry models.DbUploadTask
					if err := db.Db.First(&afterRetry, task.ID).Error; err != nil {
						t.Fatal(err)
					}
					if putCalls.Load() != 1 || afterRetry.Status != models.UploadStatusCompleted || len(*hookCalls) != 1 {
						t.Fatalf("清空旧任务 ID 后重试应重新 PUT 并成功收尾：put=%d status=%s hooks=%v err=%q", putCalls.Load(), afterRetry.Status.String(), *hookCalls, afterRetry.Error)
					}
				} else if got.RemoteTaskId != "tid-old" {
					t.Fatalf("临时查详情错误应保留 remote_task_id，实际=%q", got.RemoteTaskId)
				}
			})
		}
	})

	t.Run("remoteParentPathForStrmTask保留前导与尾随空格文件名", func(t *testing.T) {
		if got := remoteParentPathForStrmTask("/Movies/ Movie.mkv", " Movie.mkv"); got != "/Movies" {
			t.Fatalf("got=%q, want=/Movies", got)
		}
		if got := remoteParentPathForStrmTask("/ Movies / Movie.mkv ", " Movie.mkv "); got != "/ Movies " {
			t.Fatalf("got=%q, want=/ Movies ", got)
		}
	})
}
