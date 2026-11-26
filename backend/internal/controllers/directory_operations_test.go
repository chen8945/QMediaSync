package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/directoryops"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/strm/scope"
	"qmediasync/internal/synccron"
	v115open "qmediasync/internal/v115/openapi"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func setupDirectoryOperations(t *testing.T) *gorm.DB {
	t.Helper()
	handle := setupControllerTestDB(t, models.AllTables...)
	previous, logger, plan := directoryops.Default, helpers.AppLogger, synccron.SyncCron
	directoryops.Default = &directoryops.Service{}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := directoryops.Default.Stop(ctx); err != nil {
			t.Error(err)
		}
		if synccron.SyncCron != nil && synccron.SyncCron != plan {
			<-synccron.SyncCron.Stop().Done()
		}
		directoryops.Default, helpers.AppLogger, synccron.SyncCron = previous, logger, plan
	})
	if err := StartDirectoryOperations(); err != nil {
		t.Fatal(err)
	}
	return handle
}

func waitDirectoryOperation(t *testing.T, handle *gorm.DB, id uint, status string) models.DirectoryOperation {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var operation models.DirectoryOperation
		if err := handle.First(&operation, id).Error; err != nil {
			t.Fatal(err)
		}
		if operation.Status == status {
			return operation
		}
		if operation.Status == "failed" || time.Now().After(deadline) {
			t.Fatalf("目录操作状态=%s，结果=%s，期望=%s", operation.Status, operation.ResultJSON, status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDirectoryOperationsSaveAndDeleteReturnBeforeDirectoryIsReleased(t *testing.T) {
	handle := setupDirectoryOperations(t)
	path := &models.SyncPath{SourceType: models.SourceTypeLocal, BaseCid: "fixture", LocalPath: t.TempDir(), RemotePath: "media"}
	if err := handle.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	release, err := syncscope.Acquire(t.Context(), path.Scope())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	router := gin.New()
	router.PUT("/paths/:id", UpdateSyncPathAggregate)
	router.POST("/delete", DeleteSyncPath)
	router.GET("/operations/:id", GetDirectoryOperation)
	router.GET("/operations", ListDirectoryOperations)
	body, err := json.Marshal(map[string]any{"sync_path": map[string]any{
		"source_type": "local", "base_cid": path.BaseCid, "local_path": path.LocalPath, "remote_path": path.RemotePath, "enable_cron": true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/paths/%d", path.ID), bytes.NewReader(body)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Prefer", "respond-async")
	request.Header.Set("Idempotency-Key", "save-once")
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { router.ServeHTTP(response, request); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("后台保存不应阻塞 HTTP 等待目录")
	}
	cancel()
	if response.Code != http.StatusAccepted {
		t.Fatalf("未受理后台保存：%s", response.Body)
	}
	var first models.DirectoryOperation
	if err := handle.Where("kind = ?", "sync_save").First(&first).Error; err != nil {
		t.Fatal(err)
	}
	var current models.SyncPath
	if err := handle.First(&current, path.ID).Error; err != nil || current.EnableCron {
		t.Fatal("等待目录时不应提前修改配置")
	}
	request = httptest.NewRequest(http.MethodPost, "/delete", strings.NewReader(fmt.Sprintf(`{"id":%d}`, path.ID)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Prefer", "respond-async")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("未受理排队删除：%s", response.Body)
	}
	var last models.DirectoryOperation
	if err := handle.Where("kind = ?", "sync_delete").First(&last).Error; err != nil {
		t.Fatal(err)
	}
	release()
	waitDirectoryOperation(t, handle, first.ID, "completed")
	waitDirectoryOperation(t, handle, last.ID, "completed")
	var count int64
	if err := handle.Model(&models.SyncPath{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("保存和删除执行顺序异常：%d %v", count, err)
	}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/operations", nil))
	var list struct {
		Data struct {
			Items []json.RawMessage `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil || len(list.Data.Items) != 2 {
		t.Fatalf("目录操作列表丢失完成记录：%s %v", response.Body, err)
	}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/operations/%d", first.ID), nil))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "key_hash") || strings.Contains(response.Body.String(), "payload") {
		t.Fatalf("查询结果泄露内部待办：%s", response.Body)
	}
}

func TestDirectoryOperationsScrapeLookupContinuesAfterRequestCancellation(t *testing.T) {
	handle := setupDirectoryOperations(t)
	account := &models.Account{ID: 11592021, SourceType: models.SourceType115, Token: "fixture"}
	if err := handle.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	previous := helpers.V115Log
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.V115Log = previous })
	executor := v115open.GetGlobalExecutor()
	executor.Start()
	t.Cleanup(executor.Stop)
	client := account.Get115Client()
	entered := make(chan struct{}, 1)
	client.SetTransport(roundTripFunc(func(request *http.Request) (*http.Response, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-request.Context().Done()
		return nil, request.Context().Err()
	}))
	t.Cleanup(func() { client.SetTransport(http.DefaultTransport) })
	body := fmt.Sprintf(`{"source_type":"115","account_id":%d,"media_type":"movie","source_path":"/source","source_path_id":"100","scrape_type":%q,"rename_type":%q,"max_threads":1}`, account.ID, models.ScrapeTypeOnly, models.RenameTypeSame)
	router := gin.New()
	router.POST("/paths", SaveScrapePath)
	ctx, cancel := context.WithCancel(t.Context())
	request := httptest.NewRequest(http.MethodPost, "/paths", strings.NewReader(body)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Prefer", "respond-async")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	cancel()
	if response.Code != http.StatusAccepted {
		t.Fatalf("未受理刮削目录保存：%s", response.Body)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("后台未继续查询网盘目录")
	}
	var operation models.DirectoryOperation
	if err := handle.Where("kind = ?", "scrape_save").First(&operation).Error; err != nil || operation.Status != "running" {
		t.Fatalf("请求取消影响后台：%v %+v", err, operation)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := directoryops.Default.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
	waitDirectoryOperation(t, handle, operation.ID, "pending")
	var count int64
	if err := handle.Model(&models.ScrapePath{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("查询未完成不应保存目录")
	}
}

func TestDirectoryOperationFailureRemainsAQueryableTaskResult(t *testing.T) {
	handle := setupDirectoryOperations(t)
	path := &models.SyncPath{SourceType: models.SourceTypeLocal, BaseCid: "failure", LocalPath: t.TempDir(), RemotePath: "media"}
	if err := handle.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	if err := handle.Callback().Query().Before("gorm:query").Register("directory-operation:read-failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_paths" {
			tx.AddError(errors.New("fixture: storage unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { handle.Callback().Query().Remove("directory-operation:read-failure") })
	operation, err := directoryops.Default.Submit(t.Context(), "sync_delete", fmt.Sprintf("sync:%d", path.ID), path.ID, "failed-delete", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitDirectoryOperation(t, handle, operation.ID, "failed")
	router := gin.New()
	router.GET("/operations/:id", GetDirectoryOperation)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/operations/%d", operation.ID), nil))
	var result struct {
		Data struct {
			Status string              `json:"status"`
			Result directoryops.Result `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || result.Data.Status != "failed" || result.Data.Result.ErrorCode != "INTERNAL_ERROR" {
		t.Fatalf("任务失败不应改变查询状态或误报目录不存在：%s %v", response.Body, err)
	}
	if strings.Contains(response.Body.String(), "fixture: storage unavailable") {
		t.Fatal("任务结果不应暴露内部错误")
	}
}

func TestDirectoryOperationsListKeepsRecentlyFinishedOlderSubmission(t *testing.T) {
	handle := setupDirectoryOperations(t)
	older := models.DirectoryOperation{Kind: "sync_save", ResourceKey: "sync:1", KeyHash: "older",
		TargetID: 1, Status: "running"}
	if err := handle.Create(&older).Error; err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		operation := models.DirectoryOperation{Kind: "sync_save", KeyHash: fmt.Sprintf("finished-%d", i),
			Status: "completed", BaseModel: models.BaseModel{UpdatedAt: time.Now().Add(-time.Minute).Unix()}}
		if err := handle.Create(&operation).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := handle.Model(&older).Update("status", "completed").Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/operations", ListDirectoryOperations)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/operations", nil))
	var list struct {
		Data struct {
			Items []models.DirectoryOperation `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil || response.Code != http.StatusOK || len(list.Data.Items) != 20 {
		t.Fatalf("目录操作列表响应异常：%s %v", response.Body, err)
	}
	if list.Data.Items[0].ID != older.ID {
		t.Fatal("刚结束的较早提交操作未出现在最近结果中")
	}
}
