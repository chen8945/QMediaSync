package controllers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	syncstrm "qmediasync/internal/strm/sync"
)

func setupStrmWebhookControllerTest(t *testing.T) (*gin.Engine, string, *models.SyncPath) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previousLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previousLogger })

	setupControllerTestDB(
		t,
		&models.User{},
		&models.UserSession{},
		&models.ApiKey{},
		&models.Account{},
		&models.SyncPath{},
		&models.DirectoryUploadRule{},
		&models.StrmGenerationTask{},
		&models.StrmWebhookRequest{},
	)

	user := &models.User{Username: "webhook-admin", Password: "hashed-password"}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建管理员失败：%v", err)
	}
	_, rawKey, err := models.CreateAPIKey(user.ID, "strm-webhook")
	if err != nil {
		t.Fatalf("创建 API Key 失败：%v", err)
	}

	account := &models.Account{Name: "115 测试账号", SourceType: models.SourceType115, UserId: "u-115"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败：%v", err)
	}
	syncPath := &models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  account.ID,
		BaseCid:    "root-cid",
		LocalPath:  filepath.Join(t.TempDir(), "strm"),
		RemotePath: "/Movies",
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败：%v", err)
	}

	router := gin.New()
	api := router.Group("/api", JWTAuthMiddleware())
	api.POST("/strm/webhook/files", StrmWebhookFile)
	api.POST("/strm/webhook/files/batch", StrmWebhookFileBatch)
	api.POST("/strm/webhook/directories", StrmWebhookDirectory)
	api.GET("/strm/tasks", ListStrmTasks)
	api.GET("/strm/tasks/:id", GetStrmTaskDetail)
	api.POST("/strm/tasks/:id/cancel", CancelStrmTask)
	return router, rawKey, syncPath
}

func doStrmWebhookJSON(t *testing.T, router *gin.Engine, method, path, apiKey, idemKey string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("序列化请求失败：%v", err)
		}
		body = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestStrmWebhookFileEndpoint(t *testing.T) {
	router, rawKey, syncPath := setupStrmWebhookControllerTest(t)

	// 未鉴权必须返回 401。
	unauth := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files", "", "", map[string]any{
		"sync_path_id": syncPath.ID,
		"remote_path":  "/Movies/a.mkv",
	})
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("未鉴权状态码 = %d，期望 401", unauth.Code)
	}

	// 保留 115 空格并支持 Idempotency-Key 幂等复用。
	payload := map[string]any{
		"sync_path_id":          syncPath.ID,
		"remote_path":           "/Movies/ Space Dir / clip.mkv ",
		"refresh_media_servers": true,
	}
	first := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files", rawKey, "idem-file-1", payload)
	if first.Code != http.StatusAccepted {
		t.Fatalf("首次提交失败：code=%d body=%s", first.Code, first.Body.String())
	}
	var firstResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(first.Body.Bytes(), &firstResp); err != nil {
		t.Fatal(err)
	}
	if firstResp.Data.RequestID == "" || firstResp.Data.AcceptedCount != 1 || firstResp.Data.ReusedCount != 0 || len(firstResp.Data.TaskIDs) != 1 {
		t.Fatalf("首次响应异常：%+v", firstResp.Data)
	}

	var stored models.StrmGenerationTask
	if err := db.Db.First(&stored, firstResp.Data.TaskIDs[0]).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Path != "/Movies/ Space Dir " || stored.FileName != " clip.mkv " || !stored.RefreshEmby {
		t.Fatalf("115 原始空格或刷新开关未保留：path=%q name=%q refresh=%v", stored.Path, stored.FileName, stored.RefreshEmby)
	}

	second := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files", rawKey, "idem-file-1", payload)
	if second.Code != http.StatusAccepted {
		t.Fatalf("幂等重放失败：code=%d body=%s", second.Code, second.Body.String())
	}
	var secondResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(second.Body.Bytes(), &secondResp); err != nil {
		t.Fatal(err)
	}
	if secondResp.Data.ReusedCount != 1 || secondResp.Data.TaskIDs[0] != firstResp.Data.TaskIDs[0] || secondResp.Data.RequestID != firstResp.Data.RequestID {
		t.Fatalf("幂等重放未复用已有任务或未返回原 request_id：first=%+v second=%+v", firstResp.Data, secondResp.Data)
	}

	// 拒绝 local_path。
	badLocal := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files", rawKey, "", map[string]any{
		"sync_path_id": syncPath.ID,
		"remote_path":  "/Movies/a.mkv",
		"local_path":   "/etc/evil",
	})
	if badLocal.Code != http.StatusBadRequest {
		t.Fatalf("local_path 应被拒绝：code=%d body=%s", badLocal.Code, badLocal.Body.String())
	}

	// 支持 delete 动作。
	del := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files", rawKey, "", map[string]any{
		"sync_path_id": syncPath.ID,
		"action":       "delete",
		"remote_path":  "/Movies/deleted.mkv",
	})
	if del.Code != http.StatusAccepted {
		t.Fatalf("delete 动作提交失败：code=%d body=%s", del.Code, del.Body.String())
	}
}

func TestStrmWebhookFileBatchEndpoint(t *testing.T) {
	router, rawKey, syncPath := setupStrmWebhookControllerTest(t)

	// 超过 200 条返回 400。
	tooMany := make([]map[string]any, syncstrm.MaxWebhookBatchSize+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"remote_path": fmt.Sprintf("/Movies/f-%d.mkv", i)}
	}
	overResp := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "", map[string]any{
		"sync_path_id": syncPath.ID,
		"items":        tooMany,
	})
	if overResp.Code != http.StatusBadRequest {
		t.Fatalf("超限批量请求状态码 = %d，期望 400", overResp.Code)
	}

	// items[].local_path（即便混提合法项）必须整批拒绝为 400 / INVALID_REQUEST 且不创建任何任务。
	var beforeLocalPathCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&beforeLocalPathCount).Error; err != nil {
		t.Fatal(err)
	}
	badItemLocal := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "", map[string]any{
		"sync_path_id": syncPath.ID,
		"items": []map[string]any{
			{"remote_path": "/Movies/valid.mkv"},
			{"remote_path": "/Movies/b.mkv", "local_path": "/tmp/bad"},
		},
	})
	if badItemLocal.Code != http.StatusBadRequest {
		t.Fatalf("items[].local_path 状态码 = %d，期望 400，body=%s", badItemLocal.Code, badItemLocal.Body.String())
	}
	var badItemLocalResp httpapi.APIResponse[any]
	if err := json.Unmarshal(badItemLocal.Body.Bytes(), &badItemLocalResp); err != nil {
		t.Fatal(err)
	}
	if badItemLocalResp.ErrorCode != "INVALID_REQUEST" {
		t.Fatalf("items[].local_path error_code = %q，期望 INVALID_REQUEST，body=%s", badItemLocalResp.ErrorCode, badItemLocal.Body.String())
	}
	var afterLocalPathCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&afterLocalPathCount).Error; err != nil {
		t.Fatal(err)
	}
	if afterLocalPathCount != beforeLocalPathCount {
		t.Fatalf("items[].local_path 整批拒绝后不应创建任务：before=%d after=%d", beforeLocalPathCount, afterLocalPathCount)
	}

	// 全部条目被逐项业务校验拒绝返回 422 + per-item results。
	allRejected := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "", map[string]any{
		"sync_path_id": syncPath.ID,
		"items": []map[string]any{
			{"remote_path": "/Outside/a.mkv"},
			{"pick_code": "pick-only-cannot-locate"},
		},
	})
	if allRejected.Code != http.StatusUnprocessableEntity {
		t.Fatalf("全拒批量请求状态码 = %d，期望 422，body=%s", allRejected.Code, allRejected.Body.String())
	}
	var rejResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(allRejected.Body.Bytes(), &rejResp); err != nil {
		t.Fatal(err)
	}
	if rejResp.ErrorCode != "STRM_BATCH_ALL_REJECTED" || rejResp.Data.FailedCount != 2 || len(rejResp.Data.Results) != 2 {
		t.Fatalf("全拒批量响应异常：%+v", rejResp)
	}

	// 正常批量 + 顺序无关幂等复用。
	batchA := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "", map[string]any{
		"sync_path_id":          syncPath.ID,
		"refresh_media_servers": true,
		"items": []map[string]any{
			{"remote_path": "/Movies/a.mkv"},
			{"remote_path": "/Movies/b.mkv"},
		},
	})
	if batchA.Code != http.StatusAccepted {
		t.Fatalf("批量提交失败：code=%d body=%s", batchA.Code, batchA.Body.String())
	}
	var respA httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(batchA.Body.Bytes(), &respA); err != nil {
		t.Fatal(err)
	}
	if respA.Data.ParentTaskID == 0 || respA.Data.AcceptedCount != 2 || len(respA.Data.TaskIDs) != 2 {
		t.Fatalf("批量响应缺少父子任务信息：%+v", respA.Data)
	}

	batchB := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "", map[string]any{
		"sync_path_id":          syncPath.ID,
		"refresh_media_servers": true,
		"items": []map[string]any{
			{"remote_path": "/Movies/b.mkv"},
			{"remote_path": "/Movies/a.mkv"},
		},
	})
	if batchB.Code != http.StatusAccepted {
		t.Fatalf("倒序幂等批量提交失败：code=%d body=%s", batchB.Code, batchB.Body.String())
	}
	var respB httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(batchB.Body.Bytes(), &respB); err != nil {
		t.Fatal(err)
	}
	if respB.Data.ParentTaskID != respA.Data.ParentTaskID || respB.Data.ReusedCount != 2 || respB.Data.RequestID != respA.Data.RequestID {
		t.Fatalf("倒序批量未复用父子任务或未返回原 request_id：A=%+v B=%+v", respA.Data, respB.Data)
	}

	// GET /api/strm/tasks?status=waiting_children 合法且可命中活跃批量父任务。
	waitRec := doStrmWebhookJSON(t, router, http.MethodGet, "/api/strm/tasks?status=waiting_children", rawKey, "", nil)
	if waitRec.Code != http.StatusOK {
		t.Fatalf("status=waiting_children 查询失败：code=%d body=%s", waitRec.Code, waitRec.Body.String())
	}

	// 批量 Idempotency-Key 冲突返回 409 IDEMPOTENCY_KEY_CONFLICT。
	idemBatch1 := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "http-batch-idem-1", map[string]any{
		"sync_path_id": syncPath.ID,
		"items":        []map[string]any{{"remote_path": "/Movies/c1.mkv"}},
	})
	if idemBatch1.Code != http.StatusAccepted {
		t.Fatalf("首次带 Idempotency-Key 批量提交失败：code=%d body=%s", idemBatch1.Code, idemBatch1.Body.String())
	}
	idemBatchConflict := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "http-batch-idem-1", map[string]any{
		"sync_path_id": syncPath.ID,
		"items":        []map[string]any{{"remote_path": "/Movies/c2.mkv"}},
	})
	if idemBatchConflict.Code != http.StatusConflict {
		t.Fatalf("冲突 Idempotency-Key 批量提交应返回 409，实际 %d body=%s", idemBatchConflict.Code, idemBatchConflict.Body.String())
	}

	// GET /api/strm/tasks/:id?include_children=true 返回子任务与汇总。
	detailRec := doStrmWebhookJSON(t, router, http.MethodGet, fmt.Sprintf("/api/strm/tasks/%d?include_children=true", respA.Data.ParentTaskID), rawKey, "", nil)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("查询任务详情失败：code=%d body=%s", detailRec.Code, detailRec.Body.String())
	}
	var detailResp httpapi.APIResponse[syncstrm.StrmTaskDetail]
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.Data.ChildSummary == nil || detailResp.Data.ChildSummary.Total != 2 || len(detailResp.Data.Children) != 2 {
		t.Fatalf("任务详情子任务汇总异常：%+v", detailResp.Data)
	}

	// 按 request_id 查询详情。
	byReqRec := doStrmWebhookJSON(t, router, http.MethodGet, "/api/strm/tasks/0?request_id="+respA.Data.RequestID, rawKey, "", nil)
	if byReqRec.Code != http.StatusOK {
		t.Fatalf("按 request_id 查询任务详情失败：code=%d body=%s", byReqRec.Code, byReqRec.Body.String())
	}

	// 全复用既有独立单文件任务（跨不同 request_id）：不建空父任务，且返回的 request_id 在详情与列表接口均可查询。
	soloA := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files", rawKey, "", map[string]any{
		"sync_path_id": syncPath.ID,
		"remote_path":  "/Movies/full-reuse-a.mkv",
	})
	soloB := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files", rawKey, "", map[string]any{
		"sync_path_id": syncPath.ID,
		"remote_path":  "/Movies/full-reuse-b.mkv",
	})
	if soloA.Code != http.StatusAccepted || soloB.Code != http.StatusAccepted {
		t.Fatalf("独立提交失败：A=%d B=%d", soloA.Code, soloB.Code)
	}
	var soloAResp, soloBResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(soloA.Body.Bytes(), &soloAResp); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(soloB.Body.Bytes(), &soloBResp); err != nil {
		t.Fatal(err)
	}
	var beforeFullReuseTasks int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&beforeFullReuseTasks).Error; err != nil {
		t.Fatal(err)
	}
	fullReuseBatch := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "http-full-reuse-idem", map[string]any{
		"sync_path_id": syncPath.ID,
		"items": []map[string]any{
			{"remote_path": "/Movies/full-reuse-a.mkv"},
			{"remote_path": "/Movies/full-reuse-b.mkv"},
		},
	})
	if fullReuseBatch.Code != http.StatusAccepted {
		t.Fatalf("全复用批量提交失败：code=%d body=%s", fullReuseBatch.Code, fullReuseBatch.Body.String())
	}
	var fullReuseResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(fullReuseBatch.Body.Bytes(), &fullReuseResp); err != nil {
		t.Fatal(err)
	}
	if fullReuseResp.Data.ReusedCount != 2 || fullReuseResp.Data.ParentTaskID != 0 || fullReuseResp.Data.RequestID == "" {
		t.Fatalf("全复用批量响应异常：%+v", fullReuseResp.Data)
	}
	var afterFullReuseTasks int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&afterFullReuseTasks).Error; err != nil {
		t.Fatal(err)
	}
	if afterFullReuseTasks != beforeFullReuseTasks {
		t.Fatalf("全复用批量不应创建空父任务：before=%d after=%d", beforeFullReuseTasks, afterFullReuseTasks)
	}

	// 同 Idempotency-Key 提交不同批次必须返回 409 IDEMPOTENCY_KEY_CONFLICT。
	fullReuseConflict := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/files/batch", rawKey, "http-full-reuse-idem", map[string]any{
		"sync_path_id": syncPath.ID,
		"items": []map[string]any{
			{"remote_path": "/Movies/full-reuse-a.mkv"},
			{"remote_path": "/Movies/full-reuse-other.mkv"},
		},
	})
	if fullReuseConflict.Code != http.StatusConflict {
		t.Fatalf("全复用批次同键异参应返回 409，实际 %d body=%s", fullReuseConflict.Code, fullReuseConflict.Body.String())
	}

	// 按全复用批次返回的 request_id 查详情（含子项与汇总）和列表均返回 200。
	fullDetailRec := doStrmWebhookJSON(t, router, http.MethodGet, "/api/strm/tasks/0?request_id="+fullReuseResp.Data.RequestID+"&include_children=true", rawKey, "", nil)
	if fullDetailRec.Code != http.StatusOK {
		t.Fatalf("全复用批次详情查询失败：code=%d body=%s", fullDetailRec.Code, fullDetailRec.Body.String())
	}
	var fullDetailResp httpapi.APIResponse[syncstrm.StrmTaskDetail]
	if err := json.Unmarshal(fullDetailRec.Body.Bytes(), &fullDetailResp); err != nil {
		t.Fatal(err)
	}
	if fullDetailResp.Data.RequestID != fullReuseResp.Data.RequestID ||
		fullDetailResp.Data.TaskType != models.StrmGenerationTaskTypeBatchFiles ||
		fullDetailResp.Data.Status != models.StrmGenerationStatusWaitingChildren ||
		fullDetailResp.Data.TotalItems != 2 ||
		fullDetailResp.Data.ChildSummary == nil || fullDetailResp.Data.ChildSummary.Total != 2 || fullDetailResp.Data.ChildSummary.Pending != 2 ||
		len(fullDetailResp.Data.Children) != 2 {
		t.Fatalf("全复用批次详情响应异常：%+v", fullDetailResp.Data)
	}

	fullListRec := doStrmWebhookJSON(t, router, http.MethodGet, "/api/strm/tasks?request_id="+fullReuseResp.Data.RequestID, rawKey, "", nil)
	if fullListRec.Code != http.StatusOK {
		t.Fatalf("全复用批次列表查询失败：code=%d body=%s", fullListRec.Code, fullListRec.Body.String())
	}
	var fullListResp httpapi.APIResponse[syncstrm.StrmTaskListResult]
	if err := json.Unmarshal(fullListRec.Body.Bytes(), &fullListResp); err != nil {
		t.Fatal(err)
	}
	if fullListResp.Data.Total != 2 || len(fullListResp.Data.Items) != 2 {
		t.Fatalf("全复用批次列表应返回 2 条复用任务：%+v", fullListResp.Data)
	}
}

func TestStrmWebhookDirectoryAndCancelEndpoints(t *testing.T) {
	router, rawKey, syncPath := setupStrmWebhookControllerTest(t)

	dirRec := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/webhook/directories", rawKey, "idem-dir-1", map[string]any{
		"sync_path_id":          syncPath.ID,
		"directory_path":        "/Movies/2026",
		"refresh_media_servers": true,
	})
	if dirRec.Code != http.StatusAccepted {
		t.Fatalf("目录触发失败：code=%d body=%s", dirRec.Code, dirRec.Body.String())
	}
	var dirResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(dirRec.Body.Bytes(), &dirResp); err != nil {
		t.Fatal(err)
	}
	taskID := dirResp.Data.TaskIDs[0]

	// 取消待执行任务返回 200。
	cancelRec := doStrmWebhookJSON(t, router, http.MethodPost, fmt.Sprintf("/api/strm/tasks/%d/cancel", taskID), rawKey, "", nil)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("取消任务失败：code=%d body=%s", cancelRec.Code, cancelRec.Body.String())
	}
	var cancelResp httpapi.APIResponse[syncstrm.StrmTaskCancelResult]
	if err := json.Unmarshal(cancelRec.Body.Bytes(), &cancelResp); err != nil {
		t.Fatal(err)
	}
	if cancelResp.Data.Task.Status != models.StrmGenerationStatusCancelled {
		t.Fatalf("取消后状态 = %s，期望 cancelled", cancelResp.Data.Task.Status)
	}

	// 已完成任务尝试取消返回 409。
	completed := &models.StrmGenerationTask{
		SyncPathId: syncPath.ID,
		Source:     models.StrmGenerationSourceWebhook,
		TaskType:   models.StrmGenerationTaskTypeFile,
		Status:     models.StrmGenerationStatusCompleted,
	}
	if err := db.Db.Create(completed).Error; err != nil {
		t.Fatal(err)
	}
	conflictRec := doStrmWebhookJSON(t, router, http.MethodPost, fmt.Sprintf("/api/strm/tasks/%d/cancel", completed.ID), rawKey, "", nil)
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("已完成任务取消应返回 409，实际 %d body=%s", conflictRec.Code, conflictRec.Body.String())
	}

	// 不存在的任务取消/查询返回 404。
	notFoundCancel := doStrmWebhookJSON(t, router, http.MethodPost, "/api/strm/tasks/999999/cancel", rawKey, "", nil)
	if notFoundCancel.Code != http.StatusNotFound {
		t.Fatalf("缺失任务取消应返回 404，实际 %d", notFoundCancel.Code)
	}
	notFoundDetail := doStrmWebhookJSON(t, router, http.MethodGet, "/api/strm/tasks/999999", rawKey, "", nil)
	if notFoundDetail.Code != http.StatusNotFound {
		t.Fatalf("缺失任务详情应返回 404，实际 %d", notFoundDetail.Code)
	}
}
