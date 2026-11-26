package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/directoryops"
	"qmediasync/internal/directoryupload"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/requests"
	syncconfig "qmediasync/internal/strm/config"
	"qmediasync/internal/synccron"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// StartDirectoryOperations 在所有目录运行服务准备好后恢复待办。
func StartDirectoryOperations() error {
	return directoryops.Default.Start(db.Db, map[string]directoryops.Handler{
		"sync_save":      executeSyncSave,
		"sync_delete":    executeSyncDelete,
		"directory_scan": executeDirectoryScan,
		"scrape_save":    executeScrapeSave,
		"sync_toggle":    executeDirectoryToggle,
		"scrape_toggle":  executeDirectoryToggle,
		"scrape_delete":  executeScrapeDelete,
	})
}

func wantsDirectoryOperation(c *gin.Context) bool {
	for _, preference := range strings.Split(c.GetHeader("Prefer"), ",") {
		if strings.TrimSpace(preference) == "respond-async" {
			return true
		}
	}
	return false
}

func submitDirectoryOperation(c *gin.Context, kind string, id uint, payload any) bool {
	if !wantsDirectoryOperation(c) {
		return false
	}
	resource := "sync"
	if strings.HasPrefix(kind, "scrape_") {
		resource = "scrape"
	}
	operation, err := directoryops.Default.Submit(c.Request.Context(), kind, fmt.Sprintf("%s:%d", resource, id), id, strings.TrimSpace(c.GetHeader("Idempotency-Key")), payload)
	if err != nil {
		httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{Code: "DIRECTORY_OPERATION_SUBMIT_FAILED", Message: "目录操作未能提交，请稍后重试", Cause: err})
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
	if err := query.Select(columns).Where("status IN ?", []string{"pending", "running"}).Order("id ASC").Find(&recent).Error; err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取目录操作失败", Cause: err})
		return
	}
	var finished []models.DirectoryOperation
	if err := query.Select(columns).Where("status IN ?", []string{"completed", "failed"}).Order("updated_at DESC, id DESC").Limit(20).Find(&finished).Error; err != nil {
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
	if err := db.Db.WithContext(c.Request.Context()).First(&operation, id.ID).Error; err != nil {
		status, code := http.StatusInternalServerError, "INTERNAL_ERROR"
		if errors.Is(err, gorm.ErrRecordNotFound) {
			status, code = http.StatusNotFound, "RESOURCE_NOT_FOUND"
		}
		httpapi.Failure(c, status, httpapi.Error{Code: code, Message: "无法读取该目录操作", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, directoryOperationView(&operation), "")
}

func checkpointResult(operation *models.DirectoryOperation) (directoryops.Result, error) {
	var result directoryops.Result
	err := json.Unmarshal([]byte(operation.ResultJSON), &result)
	return result, err
}

func executeSyncSave(ctx context.Context, operation *models.DirectoryOperation) (directoryops.Result, error) {
	if operation.Committed {
		var saved struct {
			Data    syncconfig.SaveSyncPathResult `json:"data"`
			Message string                        `json:"message"`
		}
		if err := json.Unmarshal([]byte(operation.ResultJSON), &saved); err != nil {
			return directoryops.Result{}, err
		}
		warnings := applySavedSyncPath(saved.Data.SyncPath, saved.Data.OriginsChanged)
		return directoryops.Result{Data: saved.Data, Message: saved.Message, Warnings: warnings}, nil
	}
	var command syncconfig.SaveSyncPathCommand
	if err := json.Unmarshal([]byte(operation.Payload), &command); err != nil {
		return directoryops.Result{}, err
	}
	message := "同步目录已保存"
	service := syncconfig.NewService(syncconfig.ServiceOptions{
		DB:                   db.Db,
		CreateLocalDirectory: func(path string) error { return os.MkdirAll(path, 0o777) },
		Committed: func(tx *gorm.DB, saved *syncconfig.SaveSyncPathResult) error {
			return operation.Checkpoint(tx, directoryops.Result{Data: saved, Message: message})
		},
	})
	saved, err := service.Save(ctx, command)
	if err != nil {
		result := directoryops.Result{Message: "保存同步目录失败", ErrorCode: "DATABASE_SAVE_FAILED"}
		if failure, ok := errors.AsType[*syncconfig.SaveError](err); ok {
			result.Message, result.ErrorCode, result.FieldErrors = failure.Message, failure.Code, failure.FieldErrors
		}
		return result, err
	}
	return directoryops.Result{Data: saved, Message: message, Warnings: append(saved.Warnings, applyDirectoryRuntime()...)}, nil
}

func applySavedSyncPath(path *models.SyncPath, originsChanged bool) []string {
	var warnings []string
	if err := os.MkdirAll(path.GetFullLocalPath(), 0o777); err != nil {
		warnings = append(warnings, "同步目录已保存，但创建本地目录失败")
	}
	if originsChanged {
		models.NotifyStrmOriginsChanged()
	}
	return append(warnings, applyDirectoryRuntime()...)
}

func applyDirectoryRuntime() []string {
	warnings := applySyncPathCron()
	if err := directoryupload.ReloadDirectoryUploadServiceWithError(); err != nil {
		helpers.AppLogger.Warnf("目录配置已保存，但监控更新失败：%v", err)
		warnings = append(warnings, "目录配置已保存，但监控未更新，请重新应用设置")
	}
	return warnings
}

func executeSyncDelete(ctx context.Context, operation *models.DirectoryOperation) (directoryops.Result, error) {
	result := directoryops.Result{Message: "同步目录已删除"}
	if !operation.Committed {
		if err := models.DeleteSyncPathWithCommit(ctx, operation.TargetID, func(tx *gorm.DB) error { return operation.Checkpoint(tx, result) }); err != nil {
			code := "INTERNAL_ERROR"
			if errors.Is(err, gorm.ErrRecordNotFound) {
				code = "SYNC_PATH_NOT_FOUND"
			}
			return directoryops.Result{Message: "删除同步目录失败", ErrorCode: code}, err
		}
	}
	models.NotifyStrmOriginsChanged()
	result.Warnings = applyDirectoryRuntime()
	return result, nil
}

func executeDirectoryScan(ctx context.Context, operation *models.DirectoryOperation) (directoryops.Result, error) {
	rules, err := models.GetEnabledDirectoryUploadRulesBySyncPathId(operation.TargetID)
	if err != nil {
		return directoryops.Result{}, err
	}
	if len(rules) == 0 {
		return directoryops.Result{Message: "目录监控上传未启用", ErrorCode: "DIRECTORY_UPLOAD_DISABLED"}, fmt.Errorf("目录监控未启用")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	data, err := scanDirectoryUploadRules(ctx, rules)
	message := fmt.Sprintf("目录监控扫描完成，发现 %d 个候选文件", data.Accepted)
	result := directoryops.Result{Data: data, Message: message}
	if err != nil {
		result.Message, result.ErrorCode = "目录监控扫描未全部完成，已发现的候选文件继续处理", "DIRECTORY_SCAN_FAILED"
	}
	return result, err
}

func executeScrapeSave(ctx context.Context, operation *models.DirectoryOperation) (directoryops.Result, error) {
	result := directoryops.Result{Message: "刮削目录已保存"}
	if operation.Committed {
		var err error
		result, err = checkpointResult(operation)
		if err != nil {
			return result, err
		}
	} else {
		var req requests.SaveScrapePathRequest
		if err := json.Unmarshal([]byte(operation.Payload), &req); err != nil {
			return result, err
		}
		var err error
		if req.ID > 0 {
			old, readErr := models.ReadScrapePath(ctx, req.ID)
			if readErr != nil {
				message, code := "读取刮削目录失败", "INTERNAL_ERROR"
				if errors.Is(readErr, gorm.ErrRecordNotFound) {
					message, code = "刮削目录不存在", "SCRAPE_PATH_NOT_FOUND"
				}
				return directoryops.Result{Message: message, ErrorCode: code}, readErr
			}
			err = req.ValidateUpdate(old)
		} else {
			err = req.ValidateCreate()
		}
		if err != nil {
			return directoryops.Result{Message: err.Error(), ErrorCode: "INVALID_REQUEST"}, err
		}
		path, account, err := prepareScrapePath(ctx, req)
		if err != nil {
			message, code := "保存刮削目录失败，请查看运行日志", "INTERNAL_ERROR"
			if account != nil {
				message, code = "查询网盘目录失败，请检查账号和运行日志", "UPSTREAM_ERROR"
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				message, code = "账号、来源或目标目录不存在", "RESOURCE_NOT_FOUND"
			}
			return directoryops.Result{Message: message, ErrorCode: code}, err
		}
		if err := db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := path.SaveWithDB(tx); err != nil {
				return err
			}
			result.Data = gin.H{"id": path.ID}
			return operation.Checkpoint(tx, result)
		}); err != nil {
			return directoryops.Result{Message: "保存刮削目录失败", ErrorCode: "DATABASE_SAVE_FAILED"}, err
		}
	}
	result.Warnings = applyScrapeRuntime()
	return result, nil
}

func prepareScrapePath(ctx context.Context, req requests.SaveScrapePathRequest) (*models.ScrapePath, *models.Account, error) {
	path := req.ToModel()
	if path.SourceType != models.SourceType115 {
		return &path, nil, nil
	}
	account, err := models.ReadAccount(ctx, path.AccountId)
	if err != nil {
		return nil, nil, err
	}
	path.SourcePath, err = models.GetPathByPathFileIDContext(ctx, account, path.SourcePathId)
	if err != nil {
		return nil, account, helpers.WithLogSecrets(fmt.Errorf("查询来源目录失败：%w", err), account.Token, account.RefreshToken, account.Password)
	}
	if path.SourcePath == "" {
		return nil, account, fmt.Errorf("来源目录不存在：%w", gorm.ErrRecordNotFound)
	}
	if path.DestPathId != "" {
		path.DestPath, err = models.GetPathByPathFileIDContext(ctx, account, path.DestPathId)
		if err != nil {
			return nil, account, helpers.WithLogSecrets(fmt.Errorf("查询目标目录失败：%w", err), account.Token, account.RefreshToken, account.Password)
		}
		if path.DestPath == "" {
			return nil, account, fmt.Errorf("目标目录不存在：%w", gorm.ErrRecordNotFound)
		}
	}
	return &path, account, nil
}

func applyScrapeRuntime() []string {
	if err := synccron.InitScrapeCronWithError(); err != nil {
		helpers.AppLogger.Warnf("刮削目录已保存，但定时任务应用失败：%v", err)
		return []string{"设置已保存，但定时任务应用失败，请重新保存重试"}
	}
	return nil
}

func executeDirectoryToggle(ctx context.Context, operation *models.DirectoryOperation) (directoryops.Result, error) {
	result := directoryops.Result{Message: "定时开关已更新"}
	if !operation.Committed {
		var requested requests.DirectoryCronRequest
		if err := json.Unmarshal([]byte(operation.Payload), &requested); err != nil {
			return result, err
		}
		if err := db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var model any
			var enabled bool
			if operation.Kind == "sync_toggle" {
				var path models.SyncPath
				if err := tx.First(&path, operation.TargetID).Error; err != nil {
					return err
				}
				model, enabled = &path, !path.EnableCron
			} else {
				var path models.ScrapePath
				if err := tx.First(&path, operation.TargetID).Error; err != nil {
					return err
				}
				model, enabled = &path, !path.EnableCron
			}
			if requested.Enabled != nil {
				enabled = *requested.Enabled
			}
			if err := tx.Model(model).Update("enable_cron", enabled).Error; err != nil {
				return err
			}
			return operation.Checkpoint(tx, result)
		}); err != nil {
			return directoryops.Result{Message: "更新定时开关失败", ErrorCode: "INTERNAL_ERROR"}, err
		}
	}
	if operation.Kind == "sync_toggle" {
		result.Warnings = applySyncPathCron()
	} else {
		result.Warnings = applyScrapeRuntime()
	}
	return result, nil
}

func executeScrapeDelete(ctx context.Context, operation *models.DirectoryOperation) (directoryops.Result, error) {
	result := directoryops.Result{Message: "刮削目录已删除"}
	if !operation.Committed {
		if err := db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := models.DeleteScrapePathWithDB(tx, operation.TargetID); err != nil {
				return err
			}
			return operation.Checkpoint(tx, result)
		}); err != nil {
			return directoryops.Result{Message: "删除刮削目录失败", ErrorCode: "INTERNAL_ERROR"}, err
		}
	}
	result.Warnings = applyScrapeRuntime()
	return result, nil
}
