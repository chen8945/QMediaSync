package controllers

import (
	"errors"
	"net/http"
	"strings"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	syncconfig "qmediasync/internal/strm/config"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"

	"github.com/gin-gonic/gin"
	validator "github.com/go-playground/validator/v10"
)

type saveSyncPathAggregateRequest struct {
	SyncPath        requests.SyncPathRequest         `json:"sync_path"`
	DirectoryUpload *directoryUploadRulesSaveRequest `json:"directory_upload"`
}

// CreateSyncPathAggregate 原子创建同步目录和目录监控上传规则。
func CreateSyncPathAggregate(c *gin.Context) {
	saveSyncPathAggregate(c, 0)
}

// UpdateSyncPathAggregate 原子更新同步目录和目录监控上传规则。
func UpdateSyncPathAggregate(c *gin.Context) {
	syncPathID, ok := parseSyncPathAggregateIDParam(c, "id")
	if !ok {
		return
	}
	saveSyncPathAggregate(c, syncPathID)
}

func parseSyncPathAggregateIDParam(c *gin.Context, name string) (uint, bool) {
	idReq, err := requests.ParsePositiveIDRequest(c.Param(name))
	if err != nil {
		writeSyncPathSaveError(
			c,
			http.StatusBadRequest,
			syncconfig.ErrorCodeInvalidRequest,
			"请求参数错误",
			[]syncconfig.FieldError{{Field: name, Message: "格式错误"}},
			err,
		)
		return 0, false
	}
	return idReq.ID, true
}

func saveSyncPathAggregate(c *gin.Context, syncPathID uint) {
	var req saveSyncPathAggregateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeSyncPathSaveError(c, http.StatusBadRequest, syncconfig.ErrorCodeInvalidRequest, "请求参数错误", syncPathRequestFieldErrors(err), err)
		return
	}
	if err := req.SyncPath.Validate(); err != nil {
		writeSyncPathSaveError(c, http.StatusBadRequest, syncconfig.ErrorCodeInvalidRequest, err.Error(), syncPathRequestFieldErrors(err), err)
		return
	}
	directoryInput, err := buildDirectoryUploadCommandInput(req.DirectoryUpload)
	if err != nil {
		writeSyncPathSaveError(c, http.StatusBadRequest, syncconfig.ErrorCodeInvalidRequest, err.Error(), syncPathRequestFieldErrors(err), err)
		return
	}
	command := syncconfig.SaveSyncPathCommand{
		ID:             syncPathID,
		IdempotencyKey: strings.TrimSpace(c.GetHeader("Idempotency-Key")),
		SyncPath: syncconfig.SyncPathInput{
			RootPathParts: req.SyncPath.RootPathParts,
			SourceType:    req.SyncPath.SourceType,
			AccountID:     req.SyncPath.AccountID,
			BaseCid:       strings.TrimSpace(req.SyncPath.BaseCid),
			LocalPath:     strings.TrimSpace(req.SyncPath.LocalPath),
			RemotePath:    req.SyncPath.RemotePath,
			EnableCron:    req.SyncPath.EnableCron,
			CustomConfig:  req.SyncPath.CustomConfig,
			Setting:       req.SyncPath.StrmSettingModel(),
		},
		DirectoryUpload: directoryInput,
	}
	submitDirectoryOperation(c, "sync_save", syncPathID, command)
}

// syncPathRequestFieldErrors 将请求绑定和基础配置校验错误映射到表单字段。
func syncPathRequestFieldErrors(err error) []syncconfig.FieldError {
	if requestErr, ok := errors.AsType[validation.Error](err); ok {
		return []syncconfig.FieldError{{Field: requestErr.Field, Message: requestErr.Message}}
	}
	bindingErrs, ok := errors.AsType[validator.ValidationErrors](err)
	if !ok {
		return nil
	}
	fieldNames := map[string]string{
		"SourceType": "source_type",
		"AccountID":  "account_id",
		"BaseCid":    "base_cid",
		"LocalPath":  "local_path",
		"RemotePath": "remote_path",
	}
	fieldErrors := make([]syncconfig.FieldError, 0, len(bindingErrs))
	for _, bindingErr := range bindingErrs {
		field, ok := fieldNames[bindingErr.Field()]
		if !ok {
			continue
		}
		message := "格式错误"
		if bindingErr.Tag() == "required" {
			message = "不能为空"
		}
		fieldErrors = append(fieldErrors, syncconfig.FieldError{Field: field, Message: message})
	}
	return fieldErrors
}

func buildDirectoryUploadCommandInput(req *directoryUploadRulesSaveRequest) (*syncconfig.DirectoryUploadInput, error) {
	if req == nil {
		return nil, nil
	}
	if req.Enabled == nil || req.Rules == nil {
		return nil, errors.New("目录监控上传配置格式错误")
	}
	result := &syncconfig.DirectoryUploadInput{Enabled: *req.Enabled, Rules: make([]syncconfig.DirectoryUploadRuleInput, 0, len(*req.Rules))}
	for _, item := range *req.Rules {
		if err := validation.OptionalID("id", item.ID); err != nil {
			return nil, err
		}
		if err := validation.OptionalID("sync_path_id", item.SyncPathID); err != nil {
			return nil, err
		}
		if err := validation.OptionalID("account_id", item.AccountID); err != nil {
			return nil, err
		}
		enabled := true
		if item.Enabled != nil {
			enabled = *item.Enabled
		}
		recursive := true
		if item.Recursive != nil {
			recursive = *item.Recursive
		}
		startupScanEnabled := true
		if item.StartupScanEnabled != nil {
			startupScanEnabled = *item.StartupScanEnabled
		}
		watchMode := item.WatchMode
		if watchMode == "" {
			watchMode = models.DirectoryUploadWatchModeAuto
		}
		processedTTL := item.ProcessedCacheTTLSeconds
		if processedTTL <= 0 {
			processedTTL = 600
		}
		overwriteMode := item.OverwriteMode
		if overwriteMode == "" {
			overwriteMode = models.DirectoryUploadOverwriteSkipSame
		}
		deleteSource := false
		if item.DeleteSourceAfterSuccess != nil {
			deleteSource = *item.DeleteSourceAfterSuccess
		}
		uploadMetadata := false
		if item.UploadMetadata != nil {
			uploadMetadata = *item.UploadMetadata
		}
		result.Rules = append(result.Rules, syncconfig.DirectoryUploadRuleInput{
			ClientID:                 item.ClientID,
			ID:                       item.ID,
			Enabled:                  enabled,
			MonitorPath:              item.MonitorPath,
			RemoteRootPath:           item.RemoteRootPath,
			RemoteRootID:             item.RemoteRootID,
			Recursive:                recursive,
			UploadMetadata:           uploadMetadata,
			WatchMode:                watchMode,
			StartupScanEnabled:       startupScanEnabled,
			ProcessedCacheTTLSeconds: processedTTL,
			DeleteSourceAfterSuccess: deleteSource,
			IgnorePatterns:           item.IgnorePatterns,
			OverwriteMode:            overwriteMode,
		})
	}
	return result, nil
}

func writeSyncPathSaveError(c *gin.Context, status int, errorCode string, message string, fieldErrors []syncconfig.FieldError, cause error) {
	fields := make([]httpapi.FieldError, 0, len(fieldErrors))
	for _, field := range fieldErrors {
		fields = append(fields, httpapi.FieldError{Field: field.Field, Message: field.Message, ClientID: field.ClientID})
	}
	httpapi.Failure(c, status, httpapi.Error{Code: errorCode, Message: message, Cause: cause, FieldErrors: fields})
}
