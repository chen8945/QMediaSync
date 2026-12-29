package transfer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func publishTestRapidWaitSettings(t *testing.T, enabled int, intervalSec int, timeoutSec int, maxAttempts int, minSize int64, skipUpload int) {
	t.Helper()
	if err := db.Db.AutoMigrate(&models.Settings{}); err != nil {
		t.Fatalf("迁移 settings 表失败：%v", err)
	}
	var existing models.Settings
	if err := db.Db.First(&existing).Error; err != nil {
		existing = models.DefaultV75Settings()
	}
	existing.DownloadThreads = 1
	existing.FileDetailThreads = 3
	existing.OpenlistQPS = 2
	existing.UploadThreads = 1
	existing.BaiduPanApiQPS = 3
	existing.UploadRapidWaitEnabled = enabled
	existing.UploadRapidWaitIntervalSeconds = intervalSec
	existing.UploadRapidWaitMaxIntervalSeconds = intervalSec
	existing.UploadRapidWaitTimeoutSeconds = timeoutSec
	existing.UploadRapidWaitMaxAttempts = maxAttempts
	existing.UploadRapidWaitMinSize = minSize
	existing.UploadRapidWaitSkipUpload = skipUpload
	if existing.ID == 0 {
		if err := db.Db.Create(&existing).Error; err != nil {
			t.Fatalf("创建测试设置失败：%v", err)
		}
	} else {
		if err := db.Db.Save(&existing).Error; err != nil {
			t.Fatalf("保存测试设置失败：%v", err)
		}
	}
	configsettings.LoadSettings()
	t.Cleanup(func() {
		configsettings.ResetRuntimeSettingsState()
	})
}

func make115JSONResponse(req *http.Request, body any) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(encoded)),
		Request:    req,
	}, nil
}

func TestUploadQueueNonBlockingRapidWaitReleasesSlotAndReusesSession(t *testing.T) {
	setupTransferTestDB(t)
	publishTestRapidWaitSettings(t, 1, 60, 600, 3, 100, 0)

	account := &models.Account{
		Name:       "115-rapid-nonblocking",
		SourceType: models.SourceType115,
		Token:      "test-token",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建 115 测试账号失败：%v", err)
	}
	clients.EvictAccountClient(models.SourceType115, account.ID)
	t.Cleanup(func() {
		clients.EvictAccountClient(models.SourceType115, account.ID)
	})

	dir := t.TempDir()
	fileA := filepath.Join(dir, "big-movie.mkv")
	fileB := filepath.Join(dir, "small-other.nfo")
	localDestB := filepath.Join(dir, "dest", "small-other.nfo")
	if err := os.WriteFile(fileA, bytes.Repeat([]byte("A"), 256), 0o600); err != nil {
		t.Fatal(err)
	}
	statA, err := os.Stat(fileA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("small-nfo"), 0o600); err != nil {
		t.Fatal(err)
	}

	taskA := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		AccountId:         account.ID,
		FileName:          "big-movie.mkv",
		LocalFullPath:     fileA,
		SourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(statA.Size(), statA.ModTime().UnixNano()),
		RemoteFullPath:    "/Media/big-movie.mkv",
		RemotePathId:      "parent-100",
		Status:            models.UploadStatusPending,
		FileSize:          256,
	}
	if err := db.Db.Create(taskA).Error; err != nil {
		t.Fatalf("创建任务 A 失败：%v", err)
	}
	// 任务 B 排在任务 A 之后；在 upload_threads=1 下，若 A 未释放名额则 B 无法完成。
	taskB := &models.DbUploadTask{
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceTypeLocal,
		AccountId:      0,
		FileName:       "small-other.nfo",
		LocalFullPath:  fileB,
		RemoteFullPath: localDestB,
		Status:         models.UploadStatusPending,
		FileSize:       9,
	}
	if err := db.Db.Create(taskB).Error; err != nil {
		t.Fatalf("创建任务 B 失败：%v", err)
	}

	var pathDetailCalls atomic.Int32
	var parentDetailCalls atomic.Int32
	var rapidCompleteDetailCalls atomic.Int32
	var initCalls atomic.Int32
	firstInitDone := make(chan struct{})
	var firstInitOnce sync.Once

	client := clients.Get115Client(account)
	client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/open/folder/get_info":
			if req.Method == http.MethodPost {
				pathDetailCalls.Add(1)
				return make115JSONResponse(req, map[string]any{
					"state": false,
					"code":  404,
					"error": "not found",
				})
			}
			fileID := req.URL.Query().Get("file_id")
			if fileID == "parent-100" {
				parentDetailCalls.Add(1)
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":   "parent-100",
						"file_name": "Media",
					},
				})
			}
			if fileID == "fid-rapid-a" {
				rapidCompleteDetailCalls.Add(1)
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":        "fid-rapid-a",
						"file_name":      "big-movie.mkv",
						"pick_code":      "pc-rapid-a",
						"sha1":           "AABBCCDD",
						"file_size_byte": 256,
						"utime":          "1700000500",
					},
				})
			}
		case "/open/upload/init":
			n := initCalls.Add(1)
			if n == 1 {
				defer firstInitOnce.Do(func() { close(firstInitDone) })
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "pc-init-1",
						"target":    "U_1_parent-100",
						"bucket":    "oss-bucket",
						"object":    "oss-object",
						"callback": map[string]any{
							"callback":     "cb",
							"callback_var": "{}",
						},
					},
				})
			}
			return make115JSONResponse(req, map[string]any{
				"state": true,
				"data": map[string]any{
					"status":    v115open.UploadInitStatusRapidUploaded,
					"file_id":   "fid-rapid-a",
					"pick_code": "pc-rapid-a",
				},
			})
		}
		t.Errorf("收到未预期的 115 请求：%s?%s", req.URL.Path, req.URL.RawQuery)
		return make115JSONResponse(req, map[string]any{"state": false, "error": "unexpected"})
	}))

	var clockMu sync.Mutex
	virtualNow := time.Unix(1_700_000_000, 0)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return virtualNow
	}
	advanceNow := func(d time.Duration) {
		clockMu.Lock()
		virtualNow = virtualNow.Add(d)
		clockMu.Unlock()
	}

	queue := NewUploadQueue(1)
	queue.nowFn = getNow
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})

	queue.Start()
	queue.Signal()

	select {
	case <-firstInitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("任务 A 首次 UploadInit 超时未触发")
	}

	// 验证在单并发队列下，任务 A 进入秒传冷却并释放名额后，排在后面的任务 B 立刻完成。
	deadline := time.Now().Add(5 * time.Second)
	for {
		var reloadedB models.DbUploadTask
		if err := db.Db.First(&reloadedB, taskB.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloadedB.Status == models.UploadStatusCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("任务 A 秒传冷却期间阻塞了后续任务 B：taskB.status=%v", reloadedB.Status)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 验证任务 A 退回 status=0 但保留 rapid_waiting 展示、首次 started_at 与 new_session 续传态。
	var cooledA models.DbUploadTask
	if err := db.Db.First(&cooledA, taskA.ID).Error; err != nil {
		t.Fatal(err)
	}
	models.HydrateUploadTaskQueueFields([]*models.DbUploadTask{&cooledA})
	if cooledA.Status != models.UploadStatusPending ||
		cooledA.UploadPhase != models.UploadPhaseRapidWaiting ||
		cooledA.RapidWaitUntil <= 0 ||
		cooledA.StartTime <= 0 ||
		cooledA.ResumeState != models.UploadResumeStateNewSession {
		t.Fatalf("任务 A 冷却态字段异常：status=%v phase=%q waitUntil=%d startTime=%d resumeState=%s",
			cooledA.Status, cooledA.UploadPhase, cooledA.RapidWaitUntil, cooledA.StartTime, cooledA.ResumeState)
	}
	originalStartTime := cooledA.StartTime

	// 验证手动暂停（Stop）再恢复（Start）保留秒传冷却，不提前烧掉下一次探测次数。
	queue.Stop()
	queue.Start()
	queue.Signal()
	time.Sleep(80 * time.Millisecond)
	if calls := initCalls.Load(); calls != 1 {
		t.Fatalf("暂停再恢复不应提前消耗秒传次数：initCalls=%d，期望 1", calls)
	}

	// 推进虚拟时钟越过 60s 冷却间隔并触发唤醒，验证任务 A 走快速唤醒路径命中秒传且零多余远端查重/父目录查询。
	advanceNow(61 * time.Second)
	queue.armFinalizeWakeTimer()

	deadline = time.Now().Add(5 * time.Second)
	for {
		var finishedA models.DbUploadTask
		if err := db.Db.First(&finishedA, taskA.ID).Error; err != nil {
			t.Fatal(err)
		}
		if finishedA.Status == models.UploadStatusCompleted {
			if finishedA.UploadResult != models.UploadResultRapidUpload {
				t.Fatalf("任务 A 完成结果 = %s，期望 rapid_upload", finishedA.UploadResult)
			}
			if finishedA.StartTime != originalStartTime {
				t.Fatalf("冷却唤醒不应覆写首次 started_at：got=%d want=%d", finishedA.StartTime, originalStartTime)
			}
			if finishedA.ResumeState != models.UploadResumeStateNewSession {
				t.Fatalf("未进入分片上传的新任务不应误标为 resumed_session：got=%s", finishedA.ResumeState)
			}
			if finishedA.RapidWaitUntil != 0 || finishedA.RapidWaitAttempts != 1 {
				t.Fatalf("秒传完成后统计字段异常：attempts=%d waitUntil=%d", finishedA.RapidWaitAttempts, finishedA.RapidWaitUntil)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("冷却到期后任务 A 未完成：status=%v err=%q initCalls=%d", finishedA.Status, finishedA.Error, initCalls.Load())
		}
		time.Sleep(15 * time.Millisecond)
	}

	if initCalls.Load() != 2 {
		t.Fatalf("initCalls = %d，期望 2（首轮 1 次 + 唤醒 1 次）", initCalls.Load())
	}
	if pathDetailCalls.Load() != 1 || parentDetailCalls.Load() != 1 {
		t.Fatalf("唤醒路径不得重复调用远端查重与父目录查询：pathDetail=%d parentDetail=%d（均期望 1）",
			pathDetailCalls.Load(), parentDetailCalls.Load())
	}
	if rapidCompleteDetailCalls.Load() != 1 {
		t.Fatalf("秒传补全详情调用次数 = %d，期望 1", rapidCompleteDetailCalls.Load())
	}
	if _, stillCooled := queue.peekRapidWaitState(taskA.ID); stillCooled {
		t.Fatal("任务 A 完成后应清理内存 rapidWaitCooldown 记录")
	}
}

func TestUploadQueueRapidWaitHotDisableAndOver500CooldownSplitScan(t *testing.T) {
	t.Run("热关闭秒传等待立即唤醒冷却任务并直接复用调度进入分片上传", func(t *testing.T) {
		setupTransferTestDB(t)
		publishTestRapidWaitSettings(t, 1, 3600, 7200, 5, 0, 0)

		account := &models.Account{
			Name:       "115-hot-disable",
			SourceType: models.SourceType115,
			Token:      "test-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			clients.EvictAccountClient(models.SourceType115, account.ID)
		})

		localFile := filepath.Join(t.TempDir(), "movie.mkv")
		if err := os.WriteFile(localFile, bytes.Repeat([]byte("M"), 128), 0o600); err != nil {
			t.Fatal(err)
		}
		statLocal, err := os.Stat(localFile)
		if err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:            models.UploadSourceDirectoryMonitor,
			SourceType:        models.SourceType115,
			AccountId:         account.ID,
			FileName:          "movie.mkv",
			LocalFullPath:     localFile,
			SourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(statLocal.Size(), statLocal.ModTime().UnixNano()),
			RemoteFullPath:    "/Media/movie.mkv",
			RemotePathId:      "parent-200",
			Status:            models.UploadStatusPending,
			FileSize:          128,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		var initCalls atomic.Int32
		firstDeferred := make(chan struct{})
		var deferOnce sync.Once
		client := clients.Get115Client(account)
		client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/open/folder/get_info":
				if req.Method == http.MethodPost {
					return make115JSONResponse(req, map[string]any{"state": false, "code": 404})
				}
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data":  map[string]any{"file_id": "parent-200", "file_name": "Media"},
				})
			case "/open/upload/init":
				initCalls.Add(1)
				defer deferOnce.Do(func() { close(firstDeferred) })
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "pc-hot-1",
						"target":    "U_1_parent-200",
						"bucket":    "bucket-hot",
						"object":    "object-hot",
						"callback": map[string]any{
							"callback":     "cb-hot",
							"callback_var": "{}",
						},
					},
				})
			}
			return make115JSONResponse(req, map[string]any{"state": false})
		}))

		var multipartCalls atomic.Int32
		origMultipart := upload115MultipartWithResult
		t.Cleanup(func() { upload115MultipartWithResult = origMultipart })
		upload115MultipartWithResult = func(ctx context.Context, c *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
			multipartCalls.Add(1)
			return v115open.OSSMultipartUploadResult{
				UploadId:      "oss-up-1",
				PartSize:      128,
				TotalParts:    1,
				UploadedParts: 1,
				UploadedBytes: 128,
				CallbackResult: map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":   "fid-mp-1",
						"pick_code": "pc-mp-1",
						"parent_id": "parent-200",
						"sha1":      "ABCD",
						"size":      128,
						"mtime":     1700000600,
					},
				},
			}, nil
		}

		queue := NewUploadQueue(1)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := queue.Shutdown(ctx); err != nil {
				t.Error(err)
			}
		})
		queue.Start()
		queue.Signal()

		select {
		case <-firstDeferred:
		case <-time.After(5 * time.Second):
			t.Fatal("等待首次 init 进入 1 小时冷却超时")
		}
		// 等任务落库并登记冷却完成
		waitDeadline := time.Now().Add(3 * time.Second)
		for {
			if _, ok := queue.peekRapidWaitState(task.ID); ok {
				var cur models.DbUploadTask
				if err := db.Db.First(&cur, task.ID).Error; err == nil && cur.Status == models.UploadStatusPending {
					break
				}
			}
			if time.Now().After(waitDeadline) {
				t.Fatal("任务未进入 pending 秒传冷却态")
			}
			time.Sleep(10 * time.Millisecond)
		}

		// 热关闭秒传等待并触发唤醒，任务应立刻（无需等 1 小时）复用既有调度完成分片上传且不再重复 init。
		publishTestRapidWaitSettings(t, 0, 3600, 7200, 5, 0, 0)
		queue.WakeRapidWaitTasks()

		waitDeadline = time.Now().Add(5 * time.Second)
		for {
			var cur models.DbUploadTask
			if err := db.Db.First(&cur, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if cur.Status == models.UploadStatusCompleted {
				if cur.UploadResult != models.UploadResultMultipartUploaded || cur.RapidWaitUntil != 0 {
					t.Fatalf("热关闭后完成态异常：result=%s waitUntil=%d", cur.UploadResult, cur.RapidWaitUntil)
				}
				break
			}
			if time.Now().After(waitDeadline) {
				t.Fatalf("热关闭秒传等待后任务未立即完成：status=%v err=%q", cur.Status, cur.Error)
			}
			time.Sleep(15 * time.Millisecond)
		}
		if initCalls.Load() != 1 || multipartCalls.Load() != 1 {
			t.Fatalf("应复用已有调度直接分片上传：initCalls=%d multipartCalls=%d（均期望 1）", initCalls.Load(), multipartCalls.Load())
		}
	})

	t.Run("超过 500 条秒传冷却 status=0 任务走无水合游标过滤不膨胀 SQL 参数", func(t *testing.T) {
		setupTransferTestDB(t)
		const cooledCount = 520
		cooledTasks := make([]*models.DbUploadTask, cooledCount)
		for i := range cooledTasks {
			cooledTasks[i] = &models.DbUploadTask{
				AccountId:      1,
				Source:         models.UploadSourceDirectoryMonitor,
				SourceType:     models.SourceType115,
				Status:         models.UploadStatusPending,
				LocalFullPath:  fmt.Sprintf("/tmp/cooled-%d.mkv", i),
				RemoteFullPath: fmt.Sprintf("/Media/cooled-%d.mkv", i),
				RemotePathId:   "parent-1",
				FileName:       fmt.Sprintf("cooled-%d.mkv", i),
				FileSize:       1024,
			}
		}
		if err := db.Db.CreateInBatches(cooledTasks, 100).Error; err != nil {
			t.Fatal(err)
		}
		readyTasks := []*models.DbUploadTask{
			{
				AccountId:      1,
				Source:         models.UploadSourceDirectoryMonitor,
				SourceType:     models.SourceType115,
				Status:         models.UploadStatusPending,
				LocalFullPath:  "/tmp/ready-1.mkv",
				RemoteFullPath: "/Media/ready-1.mkv",
				RemotePathId:   "parent-1",
				FileName:       "ready-1.mkv",
				FileSize:       1024,
			},
			{
				AccountId:      1,
				Source:         models.UploadSourceDirectoryMonitor,
				SourceType:     models.SourceType115,
				Status:         models.UploadStatusPending,
				LocalFullPath:  "/tmp/ready-2.mkv",
				RemoteFullPath: "/Media/ready-2.mkv",
				RemotePathId:   "parent-1",
				FileName:       "ready-2.mkv",
				FileSize:       1024,
			},
		}
		if err := db.Db.Create(readyTasks).Error; err != nil {
			t.Fatal(err)
		}

		var maxUploadTaskBindVars atomic.Int64
		var sessionQueryCount atomic.Int64
		var maxSessionBindVars atomic.Int64
		const cbName = "test:rapid_wait_over_500_split_guard"
		if err := db.Db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil {
				return
			}
			n := int64(len(tx.Statement.Vars))
			switch tx.Statement.Table {
			case "upload_tasks":
				for cur := maxUploadTaskBindVars.Load(); n > cur && !maxUploadTaskBindVars.CompareAndSwap(cur, n); cur = maxUploadTaskBindVars.Load() {
				}
			case "upload_sessions":
				sessionQueryCount.Add(1)
				for cur := maxSessionBindVars.Load(); n > cur && !maxSessionBindVars.CompareAndSwap(cur, n); cur = maxSessionBindVars.Load() {
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

		now := time.Unix(3000, 0)
		queue := NewUploadQueue(2)
		queue.nowFn = func() time.Time { return now }
		queue.finalizeMu.Lock()
		for _, task := range cooledTasks {
			queue.rapidWaitCooldown[task.ID] = uploadRapidWaitCooldownState{
				nextAttemptAt: now.Add(5 * time.Minute),
				deadline:      now.Add(30 * time.Minute),
				hasTimeout:    true,
			}
		}
		queue.finalizeMu.Unlock()

		got, err := queue.pendingTasks(t.Context(), 2, nil)
		if err != nil {
			t.Fatalf("pendingTasks 失败：%v", err)
		}
		gotIDs := make([]uint, 0, len(got))
		for _, task := range got {
			gotIDs = append(gotIDs, task.ID)
		}
		wantIDs := []uint{readyTasks[0].ID, readyTasks[1].ID}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("游标过滤结果 = %v，期望 %v", gotIDs, wantIDs)
		}
		if binds := maxUploadTaskBindVars.Load(); binds > 16 {
			t.Fatalf("upload_tasks SQL 绑定参数峰值 = %d，期望 <= 16", binds)
		}
		if sessionQueryCount.Load() != 1 || maxSessionBindVars.Load() != 2 {
			t.Fatalf("仅应对最终选中的 2 条任务做 1 次 upload_sessions 水合：queries=%d maxVars=%d",
				sessionQueryCount.Load(), maxSessionBindVars.Load())
		}
	})
}

func TestUploadQueueRapidWaitEdgeCases(t *testing.T) {
	t.Run("Stop 后迟到的 armFinalizeWakeTimer 不得复活定时器", func(t *testing.T) {
		setupTransferTestDB(t)
		now := time.Unix(4000, 0)
		queue := NewUploadQueue(1)
		queue.nowFn = func() time.Time { return now }
		queue.Start()
		queue.scheduleRapidWaitCooldown(42, uploadRapidWaitCooldownState{
			nextAttemptAt: now.Add(5 * time.Minute),
			deadline:      now.Add(30 * time.Minute),
			hasTimeout:    true,
		})
		queue.Stop()

		// 模拟旧 OnRunningChanged(true) 回调晚于 Stop() 抵达。
		queue.armFinalizeWakeTimer()

		queue.finalizeMu.Lock()
		stopped := queue.finalizeWakeStopped
		timer := queue.finalizeWakeTimer
		_, keptCooldown := queue.rapidWaitCooldown[42]
		queue.finalizeMu.Unlock()
		if !stopped || timer != nil {
			t.Fatalf("停止态下 armFinalizeWakeTimer 不得重启定时器：stopped=%v timer=%v", stopped, timer)
		}
		if !keptCooldown {
			t.Fatal("Stop() 应保留 rapidWaitCooldown 冷却进度")
		}
	})

	t.Run("并发取消清理复活会话且终态不残留 rapid_waiting 阶段", func(t *testing.T) {
		setupTransferTestDB(t)
		task := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      1,
			FileName:       "cancel-race.mkv",
			LocalFullPath:  "/tmp/cancel-race.mkv",
			RemoteFullPath: "/Media/cancel-race.mkv",
			RemotePathId:   "parent-1",
			Status:         models.UploadStatusUploading,
			UploadPhase:    models.UploadPhaseRapidWaiting,
			FileSize:       1024,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		session := &models.UploadSession{
			UploadTaskId: task.ID,
			AccountId:    1,
			FileName:     "cancel-race.mkv",
			FileSize:     1024,
			Status:       models.UploadSessionStatusInit,
			ResumeState:  models.UploadResumeStateNewSession,
		}
		if err := session.Save(); err != nil {
			t.Fatal(err)
		}

		// 并发取消任务（会删除 upload_sessions 并将 status 置为 cancelled），且不残留 rapid_waiting 阶段。
		task.Cancel()
		if task.UploadPhase != models.UploadPhaseCancelled {
			t.Fatalf("取消后 UploadPhase = %q，期望 %q", task.UploadPhase, models.UploadPhaseCancelled)
		}

		publishTestRapidWaitSettings(t, 1, 60, 600, 3, 0, 0)
		queue := NewUploadQueue(1)
		res, deferred, err := deferRapidWaitTask(task, session, queue, task.FileSize, time.Now().Add(time.Minute), true, v115open.RapidUploadWaitStepPlan{
			Wait:          true,
			SleepDuration: time.Minute,
		})
		if err != nil || !deferred || !res.RapidWaitDeferred {
			t.Fatalf("并发取消后 deferRapidWaitTask 应静默退出：res=%+v deferred=%v err=%v", res, deferred, err)
		}
		if _, exists := queue.peekRapidWaitState(task.ID); exists {
			t.Fatal("并发取消后不应残留内存 rapidWaitCooldown")
		}
		var sessionCount int64
		if err := db.Db.Model(&models.UploadSession{}).Where("upload_task_id = ?", task.ID).Count(&sessionCount).Error; err != nil {
			t.Fatal(err)
		}
		if sessionCount != 0 {
			t.Fatalf("并发取消后不应残留复活的 rapid_waiting upload_sessions 行，count=%d", sessionCount)
		}

		// 另验证 Fail 迁移同样清空残留的 rapid_waiting 阶段。
		failTask := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      1,
			FileName:       "fail-phase.mkv",
			LocalFullPath:  "/tmp/fail-phase.mkv",
			RemoteFullPath: "/Media/fail-phase.mkv",
			Status:         models.UploadStatusUploading,
			UploadPhase:    models.UploadPhaseRapidWaiting,
		}
		if err := db.Db.Create(failTask).Error; err != nil {
			t.Fatal(err)
		}
		failTask.Fail(fmt.Errorf("mock fail"))
		if failTask.UploadPhase != models.UploadPhaseFailed {
			t.Fatalf("失败后 UploadPhase = %q，期望 %q", failTask.UploadPhase, models.UploadPhaseFailed)
		}
	})

	t.Run("UploadInit 在途期间热关闭秒传等待不入冷直接分片上传", func(t *testing.T) {
		setupTransferTestDB(t)
		publishTestRapidWaitSettings(t, 1, 3600, 7200, 5, 0, 0)

		account := &models.Account{Name: "115-toctou", SourceType: models.SourceType115, Token: "tok"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		clients.EvictAccountClient(models.SourceType115, account.ID)
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceType115, account.ID) })

		localFile := filepath.Join(t.TempDir(), "toctou.mkv")
		if err := os.WriteFile(localFile, bytes.Repeat([]byte("T"), 128), 0o600); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "toctou.mkv",
			LocalFullPath:  localFile,
			RemoteFullPath: "/Media/toctou.mkv",
			RemotePathId:   "parent-300",
			Status:         models.UploadStatusPending,
			FileSize:       128,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		client := clients.Get115Client(account)
		client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/open/folder/get_info":
				if req.Method == http.MethodPost {
					return make115JSONResponse(req, map[string]any{"state": false, "code": 404})
				}
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data":  map[string]any{"file_id": "parent-300", "file_name": "Media"},
				})
			case "/open/upload/init":
				// 模拟 UploadInit 请求在途期间用户热关闭秒传等待。
				publishTestRapidWaitSettings(t, 0, 3600, 7200, 5, 0, 0)
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "pc-toctou",
						"target":    "U_1_parent-300",
						"bucket":    "b-toctou",
						"object":    "o-toctou",
						"callback":  map[string]any{"callback": "cb", "callback_var": "{}"},
					},
				})
			}
			return make115JSONResponse(req, map[string]any{"state": false})
		}))

		var multipartCalls atomic.Int32
		origMultipart := upload115MultipartWithResult
		t.Cleanup(func() { upload115MultipartWithResult = origMultipart })
		upload115MultipartWithResult = func(ctx context.Context, c *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
			multipartCalls.Add(1)
			return v115open.OSSMultipartUploadResult{
				UploadId:      "oss-toctou",
				PartSize:      128,
				TotalParts:    1,
				UploadedParts: 1,
				UploadedBytes: 128,
				CallbackResult: map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":   "fid-toctou",
						"pick_code": "pc-toctou-done",
						"parent_id": "parent-300",
						"sha1":      "AABB",
						"size":      128,
						"mtime":     1700000700,
					},
				},
			}, nil
		}

		queue := NewUploadQueue(1)
		res := executeUploadTaskWithRapidWait(t.Context(), task, queue)
		if res.rapidWaitDeferred {
			t.Fatal("UploadInit 在途热关闭秒传等待后不得再进入长冷却")
		}
		if multipartCalls.Load() != 1 {
			t.Fatalf("应直接转入分片上传：multipartCalls=%d", multipartCalls.Load())
		}
		var saved models.DbUploadTask
		if err := db.Db.First(&saved, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if saved.Status != models.UploadStatusCompleted || saved.UploadResult != models.UploadResultMultipartUploaded {
			t.Fatalf("最终状态异常：status=%v result=%s", saved.Status, saved.UploadResult)
		}
	})

	t.Run("次数耗尽跳过与覆盖删旧强制分片及文件变更重置与全冷却不误重跑失败任务", func(t *testing.T) {
		setupTransferTestDB(t)
		publishTestRapidWaitSettings(t, 1, 60, 600, 1, 0, 1)

		account := &models.Account{Name: "115-exhaust", SourceType: models.SourceType115, Token: "tok"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		clients.EvictAccountClient(models.SourceType115, account.ID)
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceType115, account.ID) })

		dir := t.TempDir()
		skipFile := filepath.Join(dir, "skip.mkv")
		replaceFile := filepath.Join(dir, "replace.mkv")
		changedFile := filepath.Join(dir, "changed.mkv")
		for _, p := range []string{skipFile, replaceFile, changedFile} {
			if err := os.WriteFile(p, bytes.Repeat([]byte("X"), 128), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		client := clients.Get115Client(account)
		client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/open/folder/get_info":
				if req.Method == http.MethodPost {
					return make115JSONResponse(req, map[string]any{"state": false, "code": 404})
				}
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data":  map[string]any{"file_id": "parent-400", "file_name": "Media"},
				})
			case "/open/upload/init":
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "pc-ex",
						"target":    "U_1_parent-400",
						"bucket":    "b-ex",
						"object":    "o-ex",
						"callback":  map[string]any{"callback": "cb", "callback_var": "{}"},
					},
				})
			}
			return make115JSONResponse(req, map[string]any{"state": false})
		}))

		var multipartCalls atomic.Int32
		origMultipart := upload115MultipartWithResult
		t.Cleanup(func() { upload115MultipartWithResult = origMultipart })
		upload115MultipartWithResult = func(ctx context.Context, c *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
			multipartCalls.Add(1)
			return v115open.OSSMultipartUploadResult{
				UploadId:      "oss-replace",
				PartSize:      128,
				TotalParts:    1,
				UploadedParts: 1,
				UploadedBytes: 128,
				CallbackResult: map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":   "fid-replace",
						"pick_code": "pc-replace",
						"parent_id": "parent-400",
						"sha1":      "CCDD",
						"size":      128,
						"mtime":     1700000800,
					},
				},
			}, nil
		}

		now := time.Unix(5000, 0)
		queue := NewUploadQueue(1)
		queue.nowFn = func() time.Time { return now }

		// 1. 普通任务：第 1 次 init 入冷，唤醒后第 1 次重查达到 MaxAttempts=1 且 SkipUpload=1 -> 跳过真实上传。
		skipTask := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "skip.mkv",
			LocalFullPath:  skipFile,
			RemoteFullPath: "/Media/skip.mkv",
			RemotePathId:   "parent-400",
			Status:         models.UploadStatusPending,
			FileSize:       128,
		}
		if err := db.Db.Create(skipTask).Error; err != nil {
			t.Fatal(err)
		}
		if res := executeUploadTaskWithRapidWait(t.Context(), skipTask, queue); !res.rapidWaitDeferred {
			t.Fatal("skipTask 首轮应进入非阻塞秒传冷却")
		}

		// 同时写入一条失败任务，验证全冷却期间 pendingTasks 不误触发空闲自动重试。
		failedTask := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "failed.mkv",
			LocalFullPath:  "/tmp/failed.mkv",
			RemoteFullPath: "/Media/failed.mkv",
			Status:         models.UploadStatusFailed,
			RetryCount:     0,
		}
		if err := db.Db.Create(failedTask).Error; err != nil {
			t.Fatal(err)
		}
		picked, err := queue.pendingTasks(t.Context(), 1, nil)
		if err != nil || len(picked) != 0 {
			t.Fatalf("全冷却期间不应派发冷却任务：picked=%d err=%v", len(picked), err)
		}
		var failedReloaded models.DbUploadTask
		if err := db.Db.First(&failedReloaded, failedTask.ID).Error; err != nil {
			t.Fatal(err)
		}
		if failedReloaded.Status != models.UploadStatusFailed {
			t.Fatalf("全冷却队列不得误触发空闲自动重试失败任务：status=%v", failedReloaded.Status)
		}

		// 唤醒 skipTask 耗尽 MaxAttempts=1 -> 跳过上传。
		now = now.Add(65 * time.Second)
		if res := executeUploadTaskWithRapidWait(t.Context(), skipTask, queue); res.rapidWaitDeferred {
			t.Fatal("skipTask 达到 MaxAttempts=1 应结束等待")
		}
		var skipSaved models.DbUploadTask
		if err := db.Db.First(&skipSaved, skipTask.ID).Error; err != nil {
			t.Fatal(err)
		}
		if skipSaved.Status != models.UploadStatusCompleted || skipSaved.UploadResult != models.UploadResultSkippedAfterRapidWait {
			t.Fatalf("skipTask 应跳过真实上传：status=%v result=%s", skipSaved.Status, skipSaved.UploadResult)
		}
		if multipartCalls.Load() != 0 {
			t.Fatalf("skipTask 不应触发分片上传：multipartCalls=%d", multipartCalls.Load())
		}

		// 2. 覆盖删旧任务（ReplacedRemoteFileId 非空）：即使 SkipUpload=1 也必须强制转分片上传。
		replaceTask := &models.DbUploadTask{
			Source:               models.UploadSourceStrm,
			SourceType:           models.SourceType115,
			AccountId:            account.ID,
			FileName:             "replace.mkv",
			LocalFullPath:        replaceFile,
			RemoteFullPath:       "/Media/replace.mkv",
			RemotePathId:         "parent-400",
			ReplacedRemoteFileId: "old-fid-999",
			Status:               models.UploadStatusPending,
			FileSize:             128,
		}
		if err := db.Db.Create(replaceTask).Error; err != nil {
			t.Fatal(err)
		}
		if res := executeUploadTaskWithRapidWait(t.Context(), replaceTask, queue); !res.rapidWaitDeferred {
			t.Fatal("replaceTask 首轮应进入冷却")
		}
		now = now.Add(65 * time.Second)
		if res := executeUploadTaskWithRapidWait(t.Context(), replaceTask, queue); res.rapidWaitDeferred {
			t.Fatal("replaceTask 达到 MaxAttempts=1 应结束等待并强制上传")
		}
		var replaceSaved models.DbUploadTask
		if err := db.Db.First(&replaceSaved, replaceTask.ID).Error; err != nil {
			t.Fatal(err)
		}
		if replaceSaved.Status != models.UploadStatusCompleted || replaceSaved.UploadResult != models.UploadResultMultipartUploaded || multipartCalls.Load() != 1 {
			t.Fatalf("覆盖删旧任务必须强制分片上传：status=%v result=%s multipartCalls=%d", replaceSaved.Status, replaceSaved.UploadResult, multipartCalls.Load())
		}

		// 3. 冷却期间本地文件变更：唤醒时识别指纹变化，重置会话为 session_expired_restarted 并清零 RapidWaitAttempts 重新入冷。
		publishTestRapidWaitSettings(t, 1, 60, 600, 3, 0, 1)
		changedTask := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "changed.mkv",
			LocalFullPath:  changedFile,
			RemoteFullPath: "/Media/changed.mkv",
			RemotePathId:   "parent-400",
			Status:         models.UploadStatusPending,
			FileSize:       128,
		}
		if err := db.Db.Create(changedTask).Error; err != nil {
			t.Fatal(err)
		}
		if res := executeUploadTaskWithRapidWait(t.Context(), changedTask, queue); !res.rapidWaitDeferred {
			t.Fatal("changedTask 首轮应进入冷却")
		}
		// 模拟已累计 2 次尝试后本地文件内容变更。
		sessBefore, err := models.GetUploadSessionByUploadTaskId(changedTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		sessBefore.RapidWaitAttempts = 2
		if err := sessBefore.Save(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(changedFile, bytes.Repeat([]byte("Y"), 200), 0o600); err != nil {
			t.Fatal(err)
		}
		now = now.Add(65 * time.Second)
		if res := executeUploadTaskWithRapidWait(t.Context(), changedTask, queue); !res.rapidWaitDeferred {
			t.Fatal("文件变更重建会话后应以新文件重新进入首轮冷却")
		}
		sessAfter, err := models.GetUploadSessionByUploadTaskId(changedTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		if sessAfter.ResumeState != models.UploadResumeStateSessionExpiredRestarted || sessAfter.RapidWaitAttempts != 0 || sessAfter.FileSize != 200 {
			t.Fatalf("文件变更未正确重置会话：resumeState=%s attempts=%d size=%d", sessAfter.ResumeState, sessAfter.RapidWaitAttempts, sessAfter.FileSize)
		}
	})

	t.Run("清空待上传队列保护覆盖删旧补传任务", func(t *testing.T) {
		setupTransferTestDB(t)
		normalPending := &models.DbUploadTask{
			Source:         models.UploadSourceDirectoryMonitor,
			SourceType:     models.SourceType115,
			AccountId:      1,
			FileName:       "normal.mkv",
			LocalFullPath:  "/tmp/normal.mkv",
			RemoteFullPath: "/Media/normal.mkv",
			Status:         models.UploadStatusPending,
		}
		replacePending := &models.DbUploadTask{
			Source:               models.UploadSourceDirectoryMonitor,
			SourceType:           models.SourceType115,
			AccountId:            1,
			FileName:             "replace.mkv",
			LocalFullPath:        "/tmp/replace.mkv",
			RemoteFullPath:       "/Media/replace.mkv",
			ReplacedRemoteFileId: "old-remote-file-1",
			Status:               models.UploadStatusPending,
		}
		if err := db.Db.Create(normalPending).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(replacePending).Error; err != nil {
			t.Fatal(err)
		}
		replaceSess := &models.UploadSession{
			UploadTaskId: replacePending.ID,
			AccountId:    1,
			FileName:     "replace.mkv",
			Status:       models.UploadSessionStatusRapidWaiting,
		}
		if err := replaceSess.Save(); err != nil {
			t.Fatal(err)
		}

		baseNow := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
		queue := NewUploadQueue(1)
		queue.nowFn = func() time.Time { return baseNow }
		t.Cleanup(func() {
			_ = queue.Shutdown(t.Context())
		})
		replaceNext := baseNow.Add(10 * time.Minute)
		replaceDeadline := baseNow.Add(30 * time.Minute)
		queue.scheduleRapidWaitCooldown(normalPending.ID, uploadRapidWaitCooldownState{
			nextAttemptAt: baseNow.Add(5 * time.Minute),
			deadline:      baseNow.Add(30 * time.Minute),
			hasTimeout:    true,
		})
		queue.scheduleRapidWaitCooldown(replacePending.ID, uploadRapidWaitCooldownState{
			nextAttemptAt: replaceNext,
			deadline:      replaceDeadline,
			hasTimeout:    true,
		})

		if err := models.ClearPendingUploadTasks(); err != nil {
			t.Fatalf("ClearPendingUploadTasks 失败：%v", err)
		}
		queue.PruneRapidWaitCooldown()

		var normalCount int64
		if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", normalPending.ID).Count(&normalCount).Error; err != nil {
			t.Fatal(err)
		}
		if normalCount != 0 {
			t.Fatal("普通 pending 任务应被清空")
		}
		if _, ok := queue.peekRapidWaitState(normalPending.ID); ok {
			t.Fatal("已删除的普通任务应从内存秒传冷却表中裁剪")
		}
		var replaceSaved models.DbUploadTask
		if err := db.Db.First(&replaceSaved, replacePending.ID).Error; err != nil {
			t.Fatalf("已删远端旧文件的覆盖补传任务不应被清空待上传删除：%v", err)
		}
		if _, err := models.GetUploadSessionByUploadTaskId(replacePending.ID); err != nil {
			t.Fatalf("覆盖补传任务关联的上传会话不应被误删：%v", err)
		}
		gotState, ok := queue.peekRapidWaitState(replacePending.ID)
		if !ok || !gotState.nextAttemptAt.Equal(replaceNext) || !gotState.deadline.Equal(replaceDeadline) {
			t.Fatalf("保留下来的覆盖补传任务应保留原内存冷却状态：ok=%v state=%+v", ok, gotState)
		}
		claimable, err := queue.pendingTasks(t.Context(), 10, nil)
		if err != nil {
			t.Fatalf("pendingTasks 失败：%v", err)
		}
		if len(claimable) != 0 {
			t.Fatalf("仍在 10 分钟冷却中的覆盖补传任务不应在清空队列后被提前领取：got=%d", len(claimable))
		}
	})

	t.Run("重启恢复遵守持久化截止时间：已过期零探测收口，未过期仅继承剩余预算", func(t *testing.T) {
		setupTransferTestDB(t)
		// 纯时长模式（MaxAttempts=0, Timeout=1800s, SkipUpload=1）
		publishTestRapidWaitSettings(t, 1, 60, 1800, 0, 0, 1)

		account := &models.Account{Name: "115-restart-deadline", SourceType: models.SourceType115, Token: "tok"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		clients.EvictAccountClient(models.SourceType115, account.ID)
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceType115, account.ID) })

		dir := t.TempDir()
		expiredFile := filepath.Join(dir, "expired.mkv")
		activeFile := filepath.Join(dir, "active.mkv")
		for _, p := range []string{expiredFile, activeFile} {
			if err := os.WriteFile(p, bytes.Repeat([]byte("R"), 128), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		expiredInfo, err := BuildUpload115LocalFileInfo(expiredFile, "expired.mkv")
		if err != nil {
			t.Fatal(err)
		}
		activeInfo, err := BuildUpload115LocalFileInfo(activeFile, "active.mkv")
		if err != nil {
			t.Fatal(err)
		}

		var initCalls atomic.Int32
		client := clients.Get115Client(account)
		client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/open/upload/init" {
				initCalls.Add(1)
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "pc-r",
						"target":    "U_1_parent-500",
						"bucket":    "b-r",
						"object":    "o-r",
						"callback":  map[string]any{"callback": "cb", "callback_var": "{}"},
					},
				})
			}
			return make115JSONResponse(req, map[string]any{"state": false})
		}))

		now := time.Unix(1_700_000_000, 0)
		// 全新队列实例模拟进程重启（内存 rapidWaitCooldown 为空）。
		queue := NewUploadQueue(1)
		queue.nowFn = func() time.Time { return now }

		// 1. 已过期的持久化会话（RapidWaitUntil 在 now 之前）：应零探测直接跳过上传，不再重算 30 分钟。
		expiredTask := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "expired.mkv",
			LocalFullPath:  expiredFile,
			RemoteFullPath: "/Media/expired.mkv",
			RemotePathId:   "parent-500",
			Status:         models.UploadStatusPending,
			FileSize:       expiredInfo.FileSize,
			RapidWaitUntil: now.Add(-10 * time.Second).UTC().UnixMilli(),
		}
		if err := db.Db.Create(expiredTask).Error; err != nil {
			t.Fatal(err)
		}
		expiredSess := &models.UploadSession{
			UploadTaskId:   expiredTask.ID,
			AccountId:      account.ID,
			LocalFullPath:  expiredFile,
			FileName:       "expired.mkv",
			FileSize:       expiredInfo.FileSize,
			LocalMtime:     expiredInfo.LocalMtime,
			LocalSignature: expiredInfo.LocalSignature,
			FileSha1:       expiredInfo.FileSha1,
			Preid:          expiredInfo.Preid,
			ParentFileId:   "parent-500",
			Status:         models.UploadSessionStatusRapidWaiting,
			ResumeState:    models.UploadResumeStateNewSession,
			RapidWaitUntil: expiredTask.RapidWaitUntil,
		}
		if err := expiredSess.Save(); err != nil {
			t.Fatal(err)
		}

		res := executeUploadTaskWithRapidWait(t.Context(), expiredTask, queue)
		if res.rapidWaitDeferred {
			t.Fatal("已过期会话重启恢复后不得再次入冷")
		}
		if initCalls.Load() != 0 {
			t.Fatalf("已过期会话重启恢复后应零探测直接收口，实际 initCalls=%d", initCalls.Load())
		}
		var expiredSaved models.DbUploadTask
		if err := db.Db.First(&expiredSaved, expiredTask.ID).Error; err != nil {
			t.Fatal(err)
		}
		if expiredSaved.Status != models.UploadStatusCompleted || expiredSaved.UploadResult != models.UploadResultSkippedAfterRapidWait {
			t.Fatalf("已过期会话应按 SkipUpload=1 跳过：status=%v result=%s", expiredSaved.Status, expiredSaved.UploadResult)
		}

		// 2. 未过期的持久化会话（剩余 120s）：重启后应继承原截止时间（不延长到 1800s）。
		persistedUntil := now.Add(120 * time.Second).UTC().UnixMilli()
		activeTask := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "active.mkv",
			LocalFullPath:  activeFile,
			RemoteFullPath: "/Media/active.mkv",
			RemotePathId:   "parent-500",
			Status:         models.UploadStatusPending,
			FileSize:       activeInfo.FileSize,
			RapidWaitUntil: persistedUntil,
		}
		if err := db.Db.Create(activeTask).Error; err != nil {
			t.Fatal(err)
		}
		activeSess := &models.UploadSession{
			UploadTaskId:   activeTask.ID,
			AccountId:      account.ID,
			LocalFullPath:  activeFile,
			FileName:       "active.mkv",
			FileSize:       activeInfo.FileSize,
			LocalMtime:     activeInfo.LocalMtime,
			LocalSignature: activeInfo.LocalSignature,
			FileSha1:       activeInfo.FileSha1,
			Preid:          activeInfo.Preid,
			ParentFileId:   "parent-500",
			Status:         models.UploadSessionStatusRapidWaiting,
			ResumeState:    models.UploadResumeStateNewSession,
			RapidWaitUntil: persistedUntil,
		}
		if err := activeSess.Save(); err != nil {
			t.Fatal(err)
		}

		res = executeUploadTaskWithRapidWait(t.Context(), activeTask, queue)
		if !res.rapidWaitDeferred {
			t.Fatal("未过期会话应按剩余预算继续冷却")
		}
		state, ok := queue.peekRapidWaitState(activeTask.ID)
		if !ok {
			t.Fatal("未过期会话应登记内存冷却状态")
		}
		if state.deadline.UTC().UnixMilli() != persistedUntil {
			t.Fatalf("重启后应继承原持久化截止时间：got=%d want=%d", state.deadline.UTC().UnixMilli(), persistedUntil)
		}
	})

	t.Run("session.Save 期间热关闭秒传等待在锁内拒绝入冷并直接转分片上传", func(t *testing.T) {
		setupTransferTestDB(t)
		publishTestRapidWaitSettings(t, 1, 600, 1800, 5, 0, 0)

		account := &models.Account{Name: "115-save-race", SourceType: models.SourceType115, Token: "tok"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		clients.EvictAccountClient(models.SourceType115, account.ID)
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceType115, account.ID) })

		localFile := filepath.Join(t.TempDir(), "save-race.mkv")
		if err := os.WriteFile(localFile, bytes.Repeat([]byte("S"), 128), 0o600); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "save-race.mkv",
			LocalFullPath:  localFile,
			RemoteFullPath: "/Media/save-race.mkv",
			RemotePathId:   "parent-600",
			Status:         models.UploadStatusPending,
			FileSize:       128,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		client := clients.Get115Client(account)
		client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/open/folder/get_info":
				if req.Method == http.MethodPost {
					return make115JSONResponse(req, map[string]any{"state": false, "code": 404})
				}
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data":  map[string]any{"file_id": "parent-600", "file_name": "Media"},
				})
			case "/open/upload/init":
				return make115JSONResponse(req, map[string]any{
					"state": true,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "pc-sr",
						"target":    "U_1_parent-600",
						"bucket":    "b-sr",
						"object":    "o-sr",
						"callback":  map[string]any{"callback": "cb", "callback_var": "{}"},
					},
				})
			}
			return make115JSONResponse(req, map[string]any{"state": false})
		}))

		var multipartCalls atomic.Int32
		origMultipart := upload115MultipartWithResult
		t.Cleanup(func() { upload115MultipartWithResult = origMultipart })
		upload115MultipartWithResult = func(ctx context.Context, c *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
			multipartCalls.Add(1)
			return v115open.OSSMultipartUploadResult{
				UploadId:      "oss-sr",
				PartSize:      128,
				TotalParts:    1,
				UploadedParts: 1,
				UploadedBytes: 128,
				CallbackResult: map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":   "fid-sr",
						"pick_code": "pc-sr-done",
						"parent_id": "parent-600",
						"sha1":      "EEFF",
						"size":      128,
						"mtime":     1700000900,
					},
				},
			}, nil
		}

		queue := NewUploadQueue(1)
		// 精确模拟：在 deferRapidWaitTask 保存 rapid_waiting 会话完成、进入 scheduleRapidWaitCooldownIf 之前，
		// 用户热关闭秒传等待并执行 WakeRapidWaitTasks()（此时该任务尚不在冷却表中）。
		var flipped atomic.Bool
		const cbName = "test:hot_disable_during_session_save"
		if err := db.Db.Callback().Update().After("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "upload_sessions" {
				return
			}
			if sess, ok := tx.Statement.Dest.(*models.UploadSession); ok &&
				sess.Status == models.UploadSessionStatusRapidWaiting &&
				flipped.CompareAndSwap(false, true) {
				publishTestRapidWaitSettings(t, 0, 600, 1800, 5, 0, 0)
				queue.WakeRapidWaitTasks()
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		res := executeUploadTaskWithRapidWait(t.Context(), task, queue)
		if !flipped.Load() {
			t.Fatal("未触发 session.Save 期间的热关闭窗口模拟")
		}
		if res.rapidWaitDeferred {
			t.Fatal("session.Save 期间已热关闭秒传等待，锁内复核必须拒绝入冷")
		}
		if _, cooled := queue.peekRapidWaitState(task.ID); cooled {
			t.Fatal("拒绝入冷后不得残留内存冷却项")
		}
		if multipartCalls.Load() != 1 {
			t.Fatalf("拒绝入冷后应直接转分片上传：multipartCalls=%d", multipartCalls.Load())
		}
		var saved models.DbUploadTask
		if err := db.Db.First(&saved, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if saved.Status != models.UploadStatusCompleted || saved.UploadResult != models.UploadResultMultipartUploaded {
			t.Fatalf("最终状态异常：status=%v result=%s", saved.Status, saved.UploadResult)
		}
	})

	t.Run("停机打断在途秒传探测时保留会话与持久化截止时间，重启后不重置预算", func(t *testing.T) {
		setupTransferTestDB(t)
		publishTestRapidWaitSettings(t, 1, 60, 1800, 0, 0, 1)

		account := &models.Account{Name: "115-shutdown-mid-probe", SourceType: models.SourceType115, Token: "tok"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		clients.EvictAccountClient(models.SourceType115, account.ID)
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceType115, account.ID) })

		filePath := filepath.Join(t.TempDir(), "shutdown-probe.mkv")
		if err := os.WriteFile(filePath, bytes.Repeat([]byte("S"), 128), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := BuildUpload115LocalFileInfo(filePath, "shutdown-probe.mkv")
		if err != nil {
			t.Fatal(err)
		}

		baseNow := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
		origUntil := baseNow.Add(5 * time.Second).UTC().UnixMilli()

		task := &models.DbUploadTask{
			Source:            models.UploadSourceStrm,
			SourceType:        models.SourceType115,
			AccountId:         account.ID,
			FileName:          info.FileName,
			FileSize:          info.FileSize,
			LocalFullPath:     filePath,
			RemotePathId:      "cid-root",
			RemoteFullPath:    "/Media/shutdown-probe.mkv",
			Status:            models.UploadStatusPending,
			RapidWaitAttempts: 1,
			RapidWaitUntil:    origUntil,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		sess := &models.UploadSession{
			UploadTaskId:      task.ID,
			AccountId:         account.ID,
			ParentFileId:      "cid-root",
			FileName:          info.FileName,
			FileSize:          info.FileSize,
			LocalMtime:        info.LocalMtime,
			FileSha1:          info.FileSha1,
			Preid:             info.Preid,
			LocalSignature:    info.LocalSignature,
			Status:            models.UploadSessionStatusRapidWaiting,
			ResumeState:       models.UploadResumeStateNewSession,
			RapidWaitAttempts: 1,
			RapidWaitUntil:    origUntil,
		}
		if err := sess.Save(); err != nil {
			t.Fatal(err)
		}

		var initCalls atomic.Int32
		probeStarted := make(chan struct{})
		client := clients.Get115Client(account)
		client.SetTransport(upload115StubTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/open/upload/init" {
				return nil, fmt.Errorf("未预期请求：%s", r.URL.Path)
			}
			if initCalls.Add(1) == 1 {
				close(probeStarted)
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"state":true,"data":{"status":1,"pick_code":"pc-s","bucket":"b","object":"o","target":"U_1_0"}}`))),
				Request:    r,
			}, nil
		}))

		queue1 := NewUploadQueue(1)
		queue1.nowFn = func() time.Time { return baseNow }
		t.Cleanup(func() { _ = queue1.Shutdown(t.Context()) })

		runCtx, cancelRun := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			executeUploadTaskWithRapidWait(runCtx, task, queue1)
		}()
		<-probeStarted
		cancelRun()
		<-done

		var taskAfterShutdown models.DbUploadTask
		if err := db.Db.First(&taskAfterShutdown, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if taskAfterShutdown.Status != models.UploadStatusPending || taskAfterShutdown.RapidWaitUntil != origUntil {
			t.Fatalf("停机回退后任务应保留 pending 与原截止时间：status=%v until=%d (want %d)",
				taskAfterShutdown.Status, taskAfterShutdown.RapidWaitUntil, origUntil)
		}
		sessAfterShutdown, err := models.GetUploadSessionByUploadTaskId(task.ID)
		if err != nil {
			t.Fatalf("停机后会话不应丢失：%v", err)
		}
		if sessAfterShutdown.Status != models.UploadSessionStatusRapidWaiting || sessAfterShutdown.RapidWaitUntil != origUntil {
			t.Fatalf("停机取消在途探测时应保留 rapid_waiting 会话与原截止时间：status=%s until=%d (want %d)",
				sessAfterShutdown.Status, sessAfterShutdown.RapidWaitUntil, origUntil)
		}

		// 模拟重启且此时已超过原截止时间（10s > 5s）：新队列必须零探测直接收口，而非重新签发 30 分钟预算。
		initCalls.Store(0)
		restartNow := baseNow.Add(10 * time.Second)
		queue2 := NewUploadQueue(1)
		queue2.nowFn = func() time.Time { return restartNow }
		t.Cleanup(func() { _ = queue2.Shutdown(t.Context()) })

		executeUploadTaskWithRapidWait(t.Context(), &taskAfterShutdown, queue2)
		if got := initCalls.Load(); got != 0 {
			t.Fatalf("重启时原截止时间已过期应零探测直接收口：initCalls=%d", got)
		}
		var finalTask models.DbUploadTask
		if err := db.Db.First(&finalTask, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if finalTask.Status != models.UploadStatusCompleted || finalTask.UploadResult != models.UploadResultSkippedAfterRapidWait {
			t.Fatalf("重启后过期会话应跳过上传完成：status=%v result=%s", finalTask.Status, finalTask.UploadResult)
		}
	})

	t.Run("正常重启按 last_init_at 续接本轮剩余冷却，不提前消耗重试次数", func(t *testing.T) {
		setupTransferTestDB(t)
		// 等待 10 分钟、最多重试 1 次、总时长 30 分钟、未命中跳过上传
		publishTestRapidWaitSettings(t, 1, 600, 1800, 1, 0, 1)

		account := &models.Account{Name: "115-restart-interval", SourceType: models.SourceType115, Token: "tok"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		clients.EvictAccountClient(models.SourceType115, account.ID)
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceType115, account.ID) })

		filePath := filepath.Join(t.TempDir(), "restart-interval.mkv")
		if err := os.WriteFile(filePath, bytes.Repeat([]byte("I"), 128), 0o600); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			FileName:       "restart-interval.mkv",
			FileSize:       128,
			LocalFullPath:  filePath,
			RemotePathId:   "cid-root",
			RemoteFullPath: "/Media/restart-interval.mkv",
			Status:         models.UploadStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		var initCalls atomic.Int32
		client := clients.Get115Client(account)
		client.SetTransport(upload115StubTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/open/folder/get_info":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"state":true,"data":{"file_id":"cid-root","file_name":"Media"}}`))),
					Request:    r,
				}, nil
			case "/open/ufile/get_file_info":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"state":false,"code":404}`))),
					Request:    r,
				}, nil
			case "/open/upload/init":
				initCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"state":true,"data":{"status":1,"pick_code":"pc-i","bucket":"b","object":"o","target":"U_1_0"}}`))),
					Request:    r,
				}, nil
			default:
				return nil, fmt.Errorf("未预期请求：%s", r.URL.Path)
			}
		}))

		t0 := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
		queue1 := NewUploadQueue(1)
		queue1.nowFn = func() time.Time { return t0 }
		res1 := executeUploadTaskWithRapidWait(t.Context(), task, queue1)
		if !res1.rapidWaitDeferred || initCalls.Load() != 1 {
			t.Fatalf("首次探测未命中应入冷：res=%+v initCalls=%d", res1, initCalls.Load())
		}
		// 模拟 30 秒后停机重启：内存冷却表清空，新建队列。
		_ = queue1.Shutdown(t.Context())

		tRestart1 := t0.Add(30 * time.Second)
		queue2 := NewUploadQueue(1)
		queue2.nowFn = func() time.Time { return tRestart1 }
		t.Cleanup(func() { _ = queue2.Shutdown(t.Context()) })

		var reloaded1 models.DbUploadTask
		if err := db.Db.First(&reloaded1, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		res2 := executeUploadTaskWithRapidWait(t.Context(), &reloaded1, queue2)
		if !res2.rapidWaitDeferred {
			t.Fatalf("重启仅过 30 秒应继续等待剩余 9 分半而非立即探测：res=%+v", res2)
		}
		if got := initCalls.Load(); got != 1 {
			t.Fatalf("重启仅过 30 秒不得额外发起 UploadInit：initCalls=%d", got)
		}
		state2, ok := queue2.peekRapidWaitState(task.ID)
		if !ok || !state2.nextAttemptAt.Equal(t0.Add(10*time.Minute)) {
			t.Fatalf("重启后应精确对齐原 10 分钟唤醒时刻：ok=%v next=%v want=%v", ok, state2.nextAttemptAt, t0.Add(10*time.Minute))
		}
		_ = queue2.Shutdown(t.Context())

		// 再次于 3 分钟处重启，验证多次重启不漂移也不烧次数，直到满 10 分钟才真正消耗唯一一次重试。
		currentTime := t0.Add(3 * time.Minute)
		queue3 := NewUploadQueue(1)
		queue3.nowFn = func() time.Time { return currentTime }
		t.Cleanup(func() { _ = queue3.Shutdown(t.Context()) })

		var reloaded2 models.DbUploadTask
		if err := db.Db.First(&reloaded2, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		res3 := executeUploadTaskWithRapidWait(t.Context(), &reloaded2, queue3)
		if !res3.rapidWaitDeferred || initCalls.Load() != 1 {
			t.Fatalf("3 分钟处二次重启仍应续接剩余 7 分钟冷却：res=%+v initCalls=%d", res3, initCalls.Load())
		}
		state3, ok := queue3.peekRapidWaitState(task.ID)
		if !ok || !state3.nextAttemptAt.Equal(t0.Add(10*time.Minute)) {
			t.Fatalf("二次重启后唤醒时刻漂移：ok=%v next=%v want=%v", ok, state3.nextAttemptAt, t0.Add(10*time.Minute))
		}

		// 推进时钟至 10 分钟到期，执行唯一一次重试并按配置跳过上传。
		currentTime = t0.Add(10 * time.Minute)
		var reloaded3 models.DbUploadTask
		if err := db.Db.First(&reloaded3, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		res4 := executeUploadTaskWithRapidWait(t.Context(), &reloaded3, queue3)
		if res4.rapidWaitDeferred || initCalls.Load() != 2 {
			t.Fatalf("满 10 分钟后应发起唯一一次重试并结束等待：res=%+v initCalls=%d", res4, initCalls.Load())
		}
		var finalTask models.DbUploadTask
		if err := db.Db.First(&finalTask, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if finalTask.Status != models.UploadStatusCompleted || finalTask.UploadResult != models.UploadResultSkippedAfterRapidWait || finalTask.RapidWaitAttempts != 1 {
			t.Fatalf("到期重试未命中后应跳过上传完成：status=%v result=%s attempts=%d",
				finalTask.Status, finalTask.UploadResult, finalTask.RapidWaitAttempts)
		}
	})
}
