package controllers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
)

func TestTaskStartRejectsDuplicate(t *testing.T) {
	for _, test := range []struct {
		name, path, body string
		handler          gin.HandlerFunc
		taskType         synccron.SyncTaskType
	}{
		{name: "saved sync", path: "/api/sync/path/start", body: `{"id":7}`, handler: StartSyncByPath, taskType: synccron.SyncTaskTypeStrm},
		{name: "full sync", path: "/api/sync/path/full-start", body: `{"id":7}`, handler: FullStart115Sync, taskType: synccron.SyncTaskTypeStrm},
		{name: "manual sync", path: "/api/sync/manual", body: `{"account_id":3,"path_id":"remote-7","path":"/movies","target_path":"/strm","is_file":false}`, handler: ManualSync, taskType: synccron.SyncTaskTypeStrm},
		{name: "scrape scan", path: "/api/scrape/paths/start", body: `{"id":7}`, handler: ScanScrapePath, taskType: synccron.SyncTaskTypeScrape},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn := setupControllerTestDB(t, &models.Account{}, &models.SyncPath{}, &models.ScrapePath{})
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := sqlDB.Close(); err != nil {
					t.Error(err)
				}
			})
			for _, row := range []any{
				&models.Account{BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceType115},
				&models.SyncPath{BaseModel: models.BaseModel{ID: 7}, AccountId: 3, SourceType: models.SourceType115},
				&models.ScrapePath{BaseModel: models.BaseModel{ID: 7}, AccountId: 3, SourceType: models.SourceType115, VideoExt: "[]"},
			} {
				if err := conn.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			manager := setupPausedTaskQueue(t, models.SourceType115)
			router := gin.New()
			router.POST(test.path, test.handler)
			send := func() *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				return response
			}
			first := send()
			var accepted httpapi.APIResponse[map[string]any]
			if err := json.Unmarshal(first.Body.Bytes(), &accepted); err != nil {
				t.Fatal(err)
			}
			if first.Code != http.StatusAccepted || accepted.Status != first.Code || accepted.ErrorCode != "" {
				t.Fatalf("first submission status=%d response=%s", first.Code, first.Body)
			}
			switch test.name {
			case "saved sync":
				if accepted.Data["id"] != float64(7) || accepted.Data["is_running"] != float64(synccron.TaskStatusWaiting) {
					t.Fatalf("missing saved task identity: %s", first.Body)
				}
			case "scrape scan":
				if accepted.Data["task_id"] != float64(7) || accepted.Data["status"] != "submitted" {
					t.Fatalf("missing scrape task identity: %s", first.Body)
				}
			default:
				if accepted.Data["status"] != "accepted" {
					t.Fatalf("missing admission result: %s", first.Body)
				}
			}
			duplicate := send()
			var conflict httpapi.APIResponse[any]
			if err := json.Unmarshal(duplicate.Body.Bytes(), &conflict); err != nil {
				t.Fatal(err)
			}
			if duplicate.Code != http.StatusConflict || conflict.Status != duplicate.Code || conflict.ErrorCode != "TASK_ALREADY_EXISTS" || conflict.Data != nil {
				t.Errorf("duplicate submission status=%d response=%s", duplicate.Code, duplicate.Body)
			}
			if !strings.Contains(conflict.Message, "排队") || !strings.Contains(conflict.Message, "运行") || conflict.Instance == "" {
				t.Errorf("missing safe duplicate-task explanation: %s", duplicate.Body)
			}
			status := manager.GetQueueStatus(models.SourceType115)
			if status["waiting_count"] != 1 || status["status"] != synccron.QueueStatusPaused || status["is_running"] != false || status["current_task_id"] != uint(0) {
				t.Fatalf("duplicate changed queued work: %+v", status)
			}
			if test.name != "manual sync" && manager.CheckTaskStatus(7, test.taskType) != synccron.TaskStatusWaiting {
				t.Fatal("original task no longer waiting")
			}
			if test.name == "full sync" {
				var path models.SyncPath
				if err := conn.First(&path, 7).Error; err != nil {
					t.Fatal(err)
				}
				if path.IsFullSync {
					t.Fatal("queued full sync changed shared mode before execution")
				}
			}
		})
	}
}

func TestTaskStartQueueFullRemainsInternalError(t *testing.T) {
	conn := setupControllerTestDB(t, &models.SyncPath{})
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := conn.Create(&models.SyncPath{BaseModel: models.BaseModel{ID: 99}, SourceType: models.SourceType115}).Error; err != nil {
		t.Fatal(err)
	}
	manager := setupPausedTaskQueue(t, models.SourceType115)
	for id := uint(1); id <= 50; id++ {
		if err := synccron.AddNewSyncTask(&synccron.NewSyncTask{ID: id, TaskType: synccron.SyncTaskTypeStrm, SourceType: models.SourceType115}); err != nil {
			t.Fatal(err)
		}
	}
	router := gin.New()
	router.POST("/api/sync/path/start", StartSyncByPath)
	request := httptest.NewRequest(http.MethodPost, "/api/sync/path/start", strings.NewReader(`{"id":99}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var failure httpapi.APIResponse[any]
	if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || failure.Status != response.Code || failure.ErrorCode != "INTERNAL_ERROR" || failure.Data != nil {
		t.Fatalf("queue full status=%d response=%s", response.Code, response.Body)
	}
	if failure.Message == "" || strings.Contains(failure.Message, "ID=") || strings.Contains(failure.Message, "类型=") {
		t.Fatalf("unsafe queue error: %s", response.Body)
	}
	if count := manager.GetQueueStatus(models.SourceType115)["waiting_count"]; count != 50 {
		t.Fatalf("queue full changed accepted work: count=%v", count)
	}
	if manager.CheckTaskStatus(99, synccron.SyncTaskTypeStrm) != synccron.TaskStatusNone {
		t.Fatal("queue full admitted rejected task")
	}
}

func TestWriteTaskEnqueueError(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		code string
		http int
	}{
		{name: "wrapped duplicate", err: fmt.Errorf("internal-private-detail: %w", synccron.ErrTaskAlreadyExists), code: "TASK_ALREADY_EXISTS", http: http.StatusConflict},
		{name: "unknown containing duplicate text", err: errors.New("任务已存在：internal-private-detail"), code: "INTERNAL_ERROR", http: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			router := gin.New()
			router.POST("/enqueue", func(c *gin.Context) {
				writeTaskEnqueueError(c, test.err, "test enqueue failure")
			})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/enqueue", nil))
			var failure httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.http || failure.Status != response.Code || failure.ErrorCode != test.code || failure.Data != nil || failure.Instance == "" {
				t.Fatalf("enqueue error status=%d response=%s", response.Code, response.Body)
			}
			if failure.Message == "" || strings.Contains(failure.Message, "internal-private-detail") {
				t.Fatalf("unsafe enqueue error message: %s", response.Body)
			}
			if test.http == http.StatusInternalServerError && failure.Message != "test enqueue failure" {
				t.Fatalf("fallback message lost: %s", response.Body)
			}
		})
	}
}

func setupPausedTaskQueue(t *testing.T, sourceType models.SourceType) *synccron.NewSyncQueueManager {
	t.Helper()
	oldManager := synccron.GlobalNewSyncQueueManager
	oldPause, oldResume, oldActive := models.PauseSyncQueuesFunc, models.ResumeSyncQueuesFunc, models.IsStrmSyncTaskActiveFunc
	synccron.GlobalNewSyncQueueManager = nil
	manager := synccron.InitNewSyncQueueManager()
	manager.GetQueueStatus(sourceType)
	manager.PauseAll()
	t.Cleanup(func() {
		synccron.GlobalNewSyncQueueManager = oldManager
		models.PauseSyncQueuesFunc, models.ResumeSyncQueuesFunc, models.IsStrmSyncTaskActiveFunc = oldPause, oldResume, oldActive
	})
	return manager
}

func TestSyncMigratedQueryDTOsAndFieldErrors(t *testing.T) {
	conn := setupControllerTestDB(t, &models.Sync{}, &models.SyncPath{}, &models.DirectoryUploadRule{})
	if err := conn.Create(&models.Sync{BaseModel: models.BaseModel{ID: 11}, Status: models.SyncStatusCompleted}).Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if err := conn.Create(&models.SyncPath{
			BaseModel:  models.BaseModel{ID: uint(i)},
			SourceType: models.SourceType115,
			BaseCid:    fmt.Sprintf("cid-%d", i),
			RemotePath: fmt.Sprintf("/media/%d", i),
			LocalPath:  fmt.Sprintf("/strm/%d", i),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	router := gin.New()
	router.GET("/api/sync/records", GetSyncRecords)
	router.GET("/api/sync/task", GetSyncTask)
	router.GET("/api/sync/path-list", GetSyncPathList)

	t.Run("GetSyncRecords 校验字段错误与规范分页", func(t *testing.T) {
		for _, tc := range []struct {
			query string
			field string
		}{
			{"page=-1", "page"},
			{"page_size=-1", "page_size"},
		} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sync/records?"+tc.query, nil))
			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" || len(body.FieldErrors) != 1 || body.FieldErrors[0].Field != tc.field {
				t.Fatalf("GetSyncRecords(%s) = %d %s", tc.query, w.Code, w.Body.String())
			}
		}

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sync/records?page=1&page_size=10", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GetSyncRecords canonical page_size = %d %s", w.Code, w.Body.String())
		}

		// 旧参数 pageSize 已下线不再绑定，传入非法值时按默认值 50 放行。
		ignored := httptest.NewRecorder()
		router.ServeHTTP(ignored, httptest.NewRequest(http.MethodGet, "/api/sync/records?page=1&pageSize=-1", nil))
		if ignored.Code != http.StatusOK {
			t.Fatalf("GetSyncRecords ignored legacy pageSize = %d %s", ignored.Code, ignored.Body.String())
		}
	})

	t.Run("GetSyncTask 校验 sync_id 字段错误与正常查询", func(t *testing.T) {
		for _, query := range []string{"", "sync_id=0"} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sync/task?"+query, nil))
			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" || len(body.FieldErrors) != 1 || body.FieldErrors[0].Field != "sync_id" {
				t.Fatalf("GetSyncTask(%q) = %d %s", query, w.Code, w.Body.String())
			}
		}

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sync/task?sync_id=11", nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":11`) {
			t.Fatalf("GetSyncTask(11) = %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("GetSyncPathList 校验字段错误与规范 page_size", func(t *testing.T) {
		for _, tc := range []struct {
			query string
			field string
		}{
			{"page=-1", "page"},
			{"page_size=-1", "page_size"},
			{"source_type=invalid", "source_type"},
		} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sync/path-list?"+tc.query, nil))
			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" || len(body.FieldErrors) != 1 || body.FieldErrors[0].Field != tc.field {
				t.Fatalf("GetSyncPathList(%s) = %d %s", tc.query, w.Code, w.Body.String())
			}
		}

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sync/path-list?page=1&page_size=2&source_type=115", nil))
		var resp httpapi.APIResponse[struct {
			List     []any `json:"list"`
			Total    int64 `json:"total"`
			PageSize int   `json:"page_size"`
		}]
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || resp.Data.PageSize != 2 || len(resp.Data.List) != 2 || resp.Data.Total != 3 {
			t.Fatalf("GetSyncPathList canonical page_size = %d %s", w.Code, w.Body.String())
		}

		// 旧参数 pageSize 已下线不再绑定，使用默认 page_size=20。
		legacyW := httptest.NewRecorder()
		router.ServeHTTP(legacyW, httptest.NewRequest(http.MethodGet, "/api/sync/path-list?page=1&pageSize=1&source_type=115", nil))
		var legacyResp httpapi.APIResponse[struct {
			List     []any `json:"list"`
			Total    int64 `json:"total"`
			PageSize int   `json:"page_size"`
		}]
		if err := json.Unmarshal(legacyW.Body.Bytes(), &legacyResp); err != nil {
			t.Fatal(err)
		}
		if legacyW.Code != http.StatusOK || legacyResp.Data.PageSize != 20 || len(legacyResp.Data.List) != 3 || legacyResp.Data.Total != 3 {
			t.Fatalf("GetSyncPathList ignored legacy pageSize = %d %s", legacyW.Code, legacyW.Body.String())
		}
	})
}

func TestSyncSaveRelScrapePathCanonical(t *testing.T) {
	conn := setupControllerTestDB(t, &models.SyncPath{}, &models.SyncPathScrapePath{}, &models.DirectoryUploadRule{})
	if err := conn.Create(&models.SyncPath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, BaseCid: "cid-rel-1"}).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.POST("/api/sync/path/scrape-paths", SaveRelScrapePath)
	router.GET("/api/sync/path/:id/scrape-paths", GetRelScrapePath)

	post := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/sync/path/scrape-paths", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	fetch := func() []uint {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sync/path/1/scrape-paths", nil))
		var resp httpapi.APIResponse[[]uint]
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK {
			t.Fatalf("GetRelScrapePath = %d %s", w.Code, w.Body.String())
		}
		return resp.Data
	}

	// 1. 规范字段 scrape_path_ids + sync_path_id（含去重）。
	if w := post(`{"sync_path_id":1,"scrape_path_ids":[10,20,10]}`); w.Code != http.StatusOK {
		t.Fatalf("canonical SaveRelScrapePath = %d %s", w.Code, w.Body.String())
	}
	if ids := fetch(); len(ids) != 2 || ids[0] != 10 || ids[1] != 20 {
		t.Fatalf("canonical saved ids = %v, want [10 20]", ids)
	}

	// 2. 旧字段 id + scrape_path_id 已下线，缺少 sync_path_id 返回 400 且不改动已保存关联。
	legacyID := post(`{"id":1,"scrape_path_id":[30,40]}`)
	var legacyFailure httpapi.APIResponse[any]
	if err := json.Unmarshal(legacyID.Body.Bytes(), &legacyFailure); err != nil {
		t.Fatal(err)
	}
	if legacyID.Code != http.StatusBadRequest || legacyFailure.ErrorCode != "INVALID_REQUEST" || len(legacyFailure.FieldErrors) != 1 || legacyFailure.FieldErrors[0].Field != "sync_path_id" {
		t.Fatalf("legacy id payload = %d %s", legacyID.Code, legacyID.Body.String())
	}
	if ids := fetch(); len(ids) != 2 || ids[0] != 10 || ids[1] != 20 {
		t.Fatalf("failed legacy payload mutated relations: %v", ids)
	}

	// 3. 仅传旧字段 scrape_path_id 时忽略不绑定，规范显式空数组清空关联。
	if w := post(`{"sync_path_id":1,"scrape_path_id":[30,40]}`); w.Code != http.StatusOK {
		t.Fatalf("canonical sync_path_id without scrape_path_ids = %d %s", w.Code, w.Body.String())
	}
	if ids := fetch(); len(ids) != 0 {
		t.Fatalf("legacy scrape_path_id should be ignored, got %v", ids)
	}

	if w := post(`{"sync_path_id":1,"scrape_path_ids":[10]}`); w.Code != http.StatusOK {
		t.Fatalf("re-save canonical = %d %s", w.Code, w.Body.String())
	}
	if w := post(`{"sync_path_id":1,"scrape_path_ids":[]}`); w.Code != http.StatusOK {
		t.Fatalf("canonical empty clear = %d %s", w.Code, w.Body.String())
	}
	if ids := fetch(); len(ids) != 0 {
		t.Fatalf("canonical empty scrape_path_ids should clear relations, got %v", ids)
	}

	// 4. 非法元素返回 400 INVALID_REQUEST + field_errors。
	bad := post(`{"sync_path_id":1,"scrape_path_ids":[10,0]}`)
	var failure httpapi.APIResponse[any]
	if err := json.Unmarshal(bad.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if bad.Code != http.StatusBadRequest || failure.ErrorCode != "INVALID_REQUEST" || len(failure.FieldErrors) != 1 || failure.FieldErrors[0].Field != "scrape_path_ids" {
		t.Fatalf("invalid scrape_path_ids = %d %s", bad.Code, bad.Body.String())
	}
}

func TestManualSyncSingleFileUsesGenerationPipeline(t *testing.T) {
	conn := setupControllerTestDB(t, &models.Account{}, &models.Sync{}, &models.StrmGenerationTask{})
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := conn.Create(&models.Account{
		BaseModel:  models.BaseModel{ID: 3},
		SourceType: models.SourceType115,
	}).Error; err != nil {
		t.Fatal(err)
	}

	manager := setupPausedTaskQueue(t, models.SourceType115)
	router := gin.New()
	router.POST("/api/sync/manual", ManualSync)

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/sync/manual", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	fileBody := `{"account_id":3,"path_id":"file-99","path":"/movies/2026/hero.mkv","target_path":"/strm/out","is_file":true}`
	first := post(fileBody)
	var accepted httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(first.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	if first.Code != http.StatusAccepted || accepted.Status != http.StatusAccepted || accepted.Data["status"] != "accepted" || accepted.Data["task_id"] == nil {
		t.Fatalf("手动单文件首次提交失败：status=%d body=%s", first.Code, first.Body.String())
	}

	// 验证不进批量同步队列，也不创建临时 syncs 记录。
	queueStatus := manager.GetQueueStatus(models.SourceType115)
	if queueStatus["waiting_count"] != 0 {
		t.Fatalf("手动单文件不应进入批量同步队列：%+v", queueStatus)
	}
	var syncCount int64
	if err := conn.Model(&models.Sync{}).Count(&syncCount).Error; err != nil {
		t.Fatal(err)
	}
	if syncCount != 0 {
		t.Fatalf("手动单文件不应创建 syncs 记录，got=%d", syncCount)
	}

	var tasks []models.StrmGenerationTask
	if err := conn.Find(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Source != models.StrmGenerationSourceManual || tasks[0].SyncPathId != 0 ||
		tasks[0].LocalTargetDir != "/strm/out" || tasks[0].FileId != "file-99" ||
		tasks[0].Path != "/movies/2026" || tasks[0].FileName != "hero.mkv" {
		t.Fatalf("入队的 StrmGenerationTask 字段异常：%+v", tasks)
	}

	// 重复提交活跃手动单文件任务返回 409 TASK_ALREADY_EXISTS。
	dup := post(fileBody)
	var conflict httpapi.APIResponse[any]
	if err := json.Unmarshal(dup.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if dup.Code != http.StatusConflict || conflict.ErrorCode != "TASK_ALREADY_EXISTS" {
		t.Fatalf("重复提交手动单文件应返回 409 TASK_ALREADY_EXISTS：status=%d body=%s", dup.Code, dup.Body.String())
	}

	// 手动目录同步仍正常走 BulkSyncPipeline 队列，不受影响。
	dirBody := `{"account_id":3,"path_id":"dir-1","path":"/movies/2026","target_path":"/strm/out","is_file":false}`
	dirResp := post(dirBody)
	if dirResp.Code != http.StatusAccepted {
		t.Fatalf("手动目录同步提交失败：status=%d body=%s", dirResp.Code, dirResp.Body.String())
	}
	queueStatus = manager.GetQueueStatus(models.SourceType115)
	if queueStatus["waiting_count"] != 1 {
		t.Fatalf("手动目录同步应进入批量同步队列：%+v", queueStatus)
	}
}

func TestGetSyncPathListComputesNextRunAtUnixMilli(t *testing.T) {
	conn := setupControllerTestDB(t, &models.SyncPath{}, &models.DirectoryUploadRule{}, &models.Account{})

	paths := []models.SyncPath{
		{BaseCid: "cid-custom", LocalPath: "/strm/1", RemotePath: "/Movies", SourceType: models.SourceTypeLocal, EnableCron: true, SyncPathStrm: models.SyncPathStrm{Cron: "0 2 * * *"}},
		{BaseCid: "cid-inherit", LocalPath: "/strm/2", RemotePath: "/Shows", SourceType: models.SourceTypeLocal, EnableCron: true},
		{BaseCid: "cid-disabled", LocalPath: "/strm/3", RemotePath: "/Docs", SourceType: models.SourceTypeLocal, EnableCron: false, SyncPathStrm: models.SyncPathStrm{Cron: "0 2 * * *"}},
		{BaseCid: "cid-invalid", LocalPath: "/strm/4", RemotePath: "/Bad", SourceType: models.SourceTypeLocal, EnableCron: true, SyncPathStrm: models.SyncPathStrm{Cron: "not-a-cron"}},
	}
	if err := conn.Create(&paths).Error; err != nil {
		t.Fatalf("创建同步目录失败：%v", err)
	}

	router := gin.New()
	router.GET("/api/sync/path-list", GetSyncPathList)

	before := time.Now()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sync/path-list?page=1&page_size=20", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GetSyncPathList 返回 %d，body=%s", rec.Code, rec.Body.String())
	}

	var resp httpapi.APIResponse[struct {
		List []models.SyncPath `json:"list"`
	}]
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败：%v", err)
	}

	if len(resp.Data.List) != len(paths) {
		t.Fatalf("同步目录列表数量 = %d，期望 %d", len(resp.Data.List), len(paths))
	}
	for i := range paths {
		if resp.Data.List[i].ID != paths[i].ID {
			t.Fatalf("同步目录列表未按 id ASC 返回：index=%d got=%d want=%d", i, resp.Data.List[i].ID, paths[i].ID)
		}
	}

	byCid := make(map[string]models.SyncPath, len(resp.Data.List))
	for _, item := range resp.Data.List {
		byCid[item.BaseCid] = item
	}

	sched, err := cron.ParseStandard("0 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	wantCustom := sched.Next(before).UTC().UnixMilli()
	if got := byCid["cid-custom"].NextRunAt; got < wantCustom || got-wantCustom > 60_000 {
		t.Fatalf("cid-custom next_run_at = %d，期望接近 %d（UTC Unix 毫秒）", got, wantCustom)
	}
	if got := byCid["cid-inherit"].NextRunAt; got <= before.UTC().UnixMilli() {
		t.Fatalf("cid-inherit 继承全局 Cron 时 next_run_at 应大于当前毫秒时间戳，实际 %d", got)
	}
	if got := byCid["cid-disabled"].NextRunAt; got != 0 {
		t.Fatalf("禁用定时时 next_run_at 应为 0，实际 %d", got)
	}
	if got := byCid["cid-invalid"].NextRunAt; got != 0 {
		t.Fatalf("无效 Cron 时 next_run_at 应为 0，实际 %d", got)
	}
}
