package controllers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/scheduler/directoryops"
	syncconfig "qmediasync/internal/strm/config"
	"qmediasync/internal/web/requests"
)

func wantsDirectoryOperation(c *gin.Context) bool {
	for _, preference := range strings.Split(c.GetHeader("Prefer"), ",") {
		if strings.TrimSpace(preference) == "respond-async" {
			return true
		}
	}
	return false
}

func submitDirectoryOperation(c *gin.Context, kind string, id uint, payload any) bool {
	if !wantsDirectoryOperation(c) && kind == "directory_scan" {
		return false
	}
	resource := "sync"
	if strings.HasPrefix(kind, "scrape_") {
		resource = "scrape"
	}
	operation, err := directoryops.Default.SubmitOrSave(c.Request.Context(), kind, fmt.Sprintf("%s:%d", resource, id), id, strings.TrimSpace(c.GetHeader("Idempotency-Key")), payload, directoryops.Default.TrySave)
	if err != nil {
		httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{Code: "DIRECTORY_OPERATION_SUBMIT_FAILED", Message: "目录操作未能提交，请稍后重试", Cause: err})
		return true
	}
	if !wantsDirectoryOperation(c) {
		if err := directoryops.Default.WaitResult(c.Request.Context(), operation); err != nil {
			if c.Request.Context().Err() == nil {
				httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取目录操作失败", Cause: err})
			}
			return true
		}
	}
	if operation.Status == "completed" || operation.Status == "failed" {
		writeDirectoryOperationResult(c, operation)
		return true
	}
	c.Header("Preference-Applied", "respond-async")
	c.Header("Location", fmt.Sprintf("/api/directory-operations/%d", operation.ID))
	httpapi.Success(c, http.StatusAccepted, gin.H{"operation": directoryOperationView(operation)}, "已提交，等待后台处理")
	return true
}

func directoryOperationView(operation *models.DirectoryOperation) gin.H {
	var result directoryops.Result
	if operation.ResultJSON != "" {
		_ = json.Unmarshal([]byte(operation.ResultJSON), &result)
	}
	return gin.H{"id": operation.ID, "kind": operation.Kind, "target_id": operation.TargetID,
		"status": operation.Status, "created_at": operation.CreatedAt, "updated_at": operation.UpdatedAt, "result": result}
}

// ListDirectoryOperations 查询最近操作和全部仍在等待的操作。
func ListDirectoryOperations(c *gin.Context) {
	var recent []models.DirectoryOperation
	query := db.Db.WithContext(c.Request.Context())
	const columns = "id, kind, target_id, status, result_json, created_at, updated_at"
	if err := query.Select(columns).Where("kind NOT LIKE ?", "apply_%").Where("status IN ?", []string{"pending", "running"}).Order("id ASC").Find(&recent).Error; err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取目录操作失败", Cause: err})
		return
	}
	var finished []models.DirectoryOperation
	if err := query.Select(columns).Where("kind NOT LIKE ?", "apply_%").Where("status IN ?", []string{"completed", "failed"}).Order("updated_at DESC, id DESC").Limit(20).Find(&finished).Error; err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取目录操作失败", Cause: err})
		return
	}
	items := make([]gin.H, 0, len(recent)+len(finished))
	for _, operation := range append(recent, finished...) {
		items = append(items, directoryOperationView(&operation))
	}
	httpapi.Success(c, http.StatusOK, gin.H{"items": items}, "")
}

// GetDirectoryOperation 返回单次提交的最终结果，包括部分扫描结果和字段错误。
func GetDirectoryOperation(c *gin.Context) {
	id, err := requests.ParsePositiveIDRequest(c.Param("id"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var operation models.DirectoryOperation
	if err := db.Db.WithContext(c.Request.Context()).Where("kind NOT LIKE ?", "apply_%").First(&operation, id.ID).Error; err != nil {
		status, code := http.StatusInternalServerError, "INTERNAL_ERROR"
		if errors.Is(err, gorm.ErrRecordNotFound) {
			status, code = http.StatusNotFound, "RESOURCE_NOT_FOUND"
		}
		httpapi.Failure(c, status, httpapi.Error{Code: code, Message: "无法读取该目录操作", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, directoryOperationView(&operation), "")
}

func writeDirectoryOperationResult(c *gin.Context, operation *models.DirectoryOperation) {
	var result directoryops.Result
	if err := json.Unmarshal([]byte(operation.ResultJSON), &result); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取目录操作失败", Cause: err})
		return
	}
	if operation.Status == "failed" {
		status := http.StatusBadRequest
		switch result.ErrorCode {
		case "SYNC_PATH_NOT_FOUND", "SCRAPE_PATH_NOT_FOUND", "ACCOUNT_NOT_FOUND", "RESOURCE_NOT_FOUND":
			status = http.StatusNotFound
		case "IDEMPOTENCY_CONFLICT":
			status = http.StatusConflict
		case "INTERNAL_ERROR", "DATABASE_SAVE_FAILED", "DIRECTORY_SCAN_FAILED":
			status = http.StatusInternalServerError
		case "UPSTREAM_ERROR":
			status = http.StatusBadGateway
		case "UPSTREAM_TIMEOUT":
			status = http.StatusGatewayTimeout
		case "REQUEST_CANCELED", "UPSTREAM_RATE_LIMITED":
			status = http.StatusServiceUnavailable
		}
		var fields []httpapi.FieldError
		if encoded, err := json.Marshal(result.FieldErrors); err == nil {
			_ = json.Unmarshal(encoded, &fields)
		}
		httpapi.Failure(c, status, httpapi.Error{Code: result.ErrorCode, Message: result.Message, FieldErrors: fields, Data: result.Data, Cause: fmt.Errorf("目录操作 %d 执行失败：%s", operation.ID, result.ErrorCode)})
		return
	}
	status := http.StatusOK
	if operation.Kind == "sync_delete" {
		result.Message = "删除同步路径成功"
	}
	if operation.Kind == "sync_save" {
		var saved struct {
			Data syncconfig.SaveSyncPathResult `json:"data"`
		}
		if err := json.Unmarshal([]byte(operation.ResultJSON), &saved); err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取目录操作失败", Cause: err})
			return
		}
		result.Data = gin.H{"sync_path": saved.Data.SyncPath, "directory_upload": saved.Data.DirectoryUpload}
		result.Message = "保存同步目录成功"
		if operation.TargetID == 0 {
			status = http.StatusCreated
			result.Message = "添加同步目录成功"
			c.Header("Location", fmt.Sprintf("/api/sync/path/%d", saved.Data.SyncPath.ID))
		}
	}
	httpapi.Success(c, status, result.Data, result.Message, result.Warnings...)
}
