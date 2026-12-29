package controllers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/scheduler/directoryops"
	directoryupload "qmediasync/internal/strm/upload"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

type directoryUploadRuleRequest struct {
	ClientID                 string                              `json:"client_id"`
	ID                       uint                                `json:"id"`
	SyncPathID               uint                                `json:"sync_path_id"`
	AccountID                uint                                `json:"account_id"`
	Enabled                  *bool                               `json:"enabled"`
	MonitorPath              string                              `json:"monitor_path"`
	RemoteRootPath           string                              `json:"remote_root_path"`
	RemoteRootID             string                              `json:"remote_root_id"`
	Recursive                *bool                               `json:"recursive"`
	UploadMetadata           *bool                               `json:"upload_metadata"`
	WatchMode                models.DirectoryUploadWatchMode     `json:"watch_mode"`
	StartupScanEnabled       *bool                               `json:"startup_scan_enabled"`
	ProcessedCacheTTLSeconds int                                 `json:"processed_cache_ttl_seconds"`
	DeleteSourceAfterSuccess *bool                               `json:"delete_source_after_success"`
	IgnorePatterns           []string                            `json:"ignore_patterns"`
	OverwriteMode            models.DirectoryUploadOverwriteMode `json:"overwrite_mode"`
}

type directoryUploadRulesSaveRequest struct {
	Enabled *bool                         `json:"enabled"`
	Rules   *[]directoryUploadRuleRequest `json:"rules"`
}

type directoryUploadRuleView struct {
	*models.DirectoryUploadRule
	RuntimeStatus *directoryupload.RuleRuntimeStatus `json:"runtime_status,omitempty"`
}

func directoryUploadRuntimeStatusMap() map[uint]directoryupload.RuleRuntimeStatus {
	statuses := directoryupload.GetDirectoryUploadRuntimeStatuses()
	byRuleID := make(map[uint]directoryupload.RuleRuntimeStatus, len(statuses))
	for _, status := range statuses {
		byRuleID[status.RuleID] = status
	}
	return byRuleID
}

func buildDirectoryUploadRuleView(rule *models.DirectoryUploadRule, statuses map[uint]directoryupload.RuleRuntimeStatus) directoryUploadRuleView {
	view := directoryUploadRuleView{DirectoryUploadRule: rule}
	if rule != nil {
		if status, ok := statuses[rule.ID]; ok {
			copied := status
			view.RuntimeStatus = &copied
		}
	}
	return view
}

// ListDirectoryUploads 按筛选条件获取目录监控上传规则列表（GET /api/directory-uploads）。
func ListDirectoryUploads(c *gin.Context) {
	var req requests.ListDirectoryUploadsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	rules, err := models.ListDirectoryUploadRules(req.ToFilter())
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
			Code:    "INTERNAL_ERROR",
			Message: "获取目录监控规则列表失败",
			Cause:   err,
		})
		return
	}
	statuses := directoryUploadRuntimeStatusMap()
	items := make([]directoryUploadRuleView, 0, len(rules))
	for _, rule := range rules {
		items = append(items, buildDirectoryUploadRuleView(rule, statuses))
	}
	httpapi.Success(c, http.StatusOK, gin.H{
		"items": items,
		"total": len(items),
	}, "获取目录监控规则列表成功")
}

// GetDirectoryUpload 获取单条目录监控规则及其运行状态（GET /api/directory-uploads/:id）。
func GetDirectoryUpload(c *gin.Context) {
	ruleID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	rule, err := models.GetDirectoryUploadRuleByID(ruleID)
	if err != nil {
		writeDirectoryUploadLookupError(c, err, "获取目录监控规则详情失败")
		return
	}
	view := buildDirectoryUploadRuleView(rule, directoryUploadRuntimeStatusMap())
	httpapi.Success(c, http.StatusOK, view, "获取目录监控规则详情成功")
}

var directoryUploadReloadWaitTimeout = 2 * time.Second

func reloadDirectoryUploadRuleWithTimeout(
	reqCtx context.Context,
	ruleID uint,
	logAction string,
	failWarning string,
	pendingWarning string,
) []string {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	waitCtx, cancel := context.WithTimeout(reqCtx, directoryUploadReloadWaitTimeout)
	defer cancel()
	completed, err := directoryupload.ReloadRuleWithWait(waitCtx, ruleID)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("目录监控规则 %d %s，但即时热重载失败：%v", ruleID, logAction, err)
		}
		return []string{failWarning}
	}
	if !completed {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("目录监控规则 %d %s，后台任务仍在清理或初始化中，已转入后台继续热重载", ruleID, logAction)
		}
		return []string{pendingWarning}
	}
	return nil
}

// CreateDirectoryUpload 创建绑定或独立的目录监控规则（POST /api/directory-uploads）。
func CreateDirectoryUpload(c *gin.Context) {
	var req requests.SaveDirectoryUploadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	rule := req.ToModel(nil)
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		writeDirectoryUploadSaveError(c, err, "创建目录监控规则失败")
		return
	}

	warnings := reloadDirectoryUploadRuleWithTimeout(
		c.Request.Context(),
		rule.ID,
		"已创建",
		"目录监控规则已保存，但热加载失败，请稍后重试",
		"目录监控规则已保存，后台正在完成热加载",
	)
	c.Header("Location", fmt.Sprintf("/api/directory-uploads/%d", rule.ID))
	view := buildDirectoryUploadRuleView(rule, directoryUploadRuntimeStatusMap())
	httpapi.Success(c, http.StatusCreated, view, "目录监控规则已创建", warnings...)
}

// UpdateDirectoryUpload 更新绑定或独立的目录监控规则（PUT /api/directory-uploads/:id）。
func UpdateDirectoryUpload(c *gin.Context) {
	ruleID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var req requests.SaveDirectoryUploadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	existing, err := models.GetDirectoryUploadRuleByID(ruleID)
	if err != nil {
		writeDirectoryUploadLookupError(c, err, "读取目录监控规则失败")
		return
	}
	rule := req.ToModel(existing)
	rule.ID = ruleID
	if err := models.UpdateDirectoryUploadRule(rule); err != nil {
		writeDirectoryUploadSaveError(c, err, "更新目录监控规则失败")
		return
	}

	warnings := reloadDirectoryUploadRuleWithTimeout(
		c.Request.Context(),
		rule.ID,
		"已更新",
		"目录监控规则已保存，但热加载失败，请稍后重试",
		"目录监控规则已保存，后台正在停止旧监控任务并应用变更",
	)
	view := buildDirectoryUploadRuleView(rule, directoryUploadRuntimeStatusMap())
	httpapi.Success(c, http.StatusOK, view, "目录监控规则已更新", warnings...)
}

// SetDirectoryUploadEnabled 仅更新指定目录监控规则的启用状态（POST /api/directory-uploads/:id/enabled）。
func SetDirectoryUploadEnabled(c *gin.Context) {
	ruleID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var req requests.SetDirectoryUploadEnabledRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	updated, err := models.SetDirectoryUploadRuleEnabled(ruleID, *req.Enabled)
	if err != nil {
		if errors.Is(err, models.ErrDirectoryUploadRuleNotFound) {
			writeDirectoryUploadLookupError(c, err, "更新目录监控规则状态失败")
			return
		}
		writeDirectoryUploadSaveError(c, err, "更新目录监控规则状态失败")
		return
	}

	warnings := reloadDirectoryUploadRuleWithTimeout(
		c.Request.Context(),
		updated.ID,
		"启用状态已更新",
		"目录监控状态已保存，但热加载失败，请稍后重试",
		"目录监控状态已保存，后台正在完成状态切换",
	)
	message := "已停用目录监控规则"
	if updated.Enabled {
		message = "已启用目录监控规则"
	}
	view := buildDirectoryUploadRuleView(updated, directoryUploadRuntimeStatusMap())
	httpapi.Success(c, http.StatusOK, view, message, warnings...)
}

// DeleteDirectoryUpload 删除指定目录监控规则（DELETE /api/directory-uploads/:id）。
func DeleteDirectoryUpload(c *gin.Context) {
	ruleID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	if err := models.DeleteDirectoryUploadRule(ruleID); err != nil {
		writeDirectoryUploadLookupError(c, err, "删除目录监控规则失败")
		return
	}
	warnings := reloadDirectoryUploadRuleWithTimeout(
		c.Request.Context(),
		ruleID,
		"已删除",
		"目录监控规则已删除，但清理后台监控实例失败",
		"目录监控规则已删除，后台正在清理残留监控任务",
	)
	httpapi.Success(c, http.StatusOK, gin.H{"id": ruleID}, "目录监控规则已删除", warnings...)
}

// BindDirectoryUpload 将目录监控规则绑定到指定同步目录（POST /api/directory-uploads/:id/bind）。
func BindDirectoryUpload(c *gin.Context) {
	ruleID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var req requests.BindDirectoryUploadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	updated, err := models.BindDirectoryUploadRuleSyncPath(ruleID, req.SyncPathID)
	if err != nil {
		writeDirectoryUploadSaveError(c, err, "绑定同步目录失败")
		return
	}
	warnings := reloadDirectoryUploadRuleWithTimeout(
		c.Request.Context(),
		ruleID,
		fmt.Sprintf("已绑定同步目录 %d", req.SyncPathID),
		"已绑定同步目录，但热加载失败，请稍后重试",
		"已绑定同步目录，后台正在完成热加载",
	)
	view := buildDirectoryUploadRuleView(updated, directoryUploadRuntimeStatusMap())
	httpapi.Success(c, http.StatusOK, view, "已绑定到同步目录", warnings...)
}

// UnbindDirectoryUpload 解绑目录监控规则的同步目录并转为独立规则（POST /api/directory-uploads/:id/unbind）。
func UnbindDirectoryUpload(c *gin.Context) {
	ruleID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	updated, err := models.UnbindDirectoryUploadRuleSyncPath(ruleID)
	if err != nil {
		writeDirectoryUploadLookupError(c, err, "解绑同步目录失败")
		return
	}
	warnings := reloadDirectoryUploadRuleWithTimeout(
		c.Request.Context(),
		ruleID,
		"已解绑",
		"已解绑同步目录，但热加载失败，请稍后重试",
		"已解绑同步目录，后台正在完成热加载",
	)
	view := buildDirectoryUploadRuleView(updated, directoryUploadRuntimeStatusMap())
	httpapi.Success(c, http.StatusOK, view, "已解绑为独立目录监控规则", warnings...)
}

// ScanDirectoryUploadRule 手动触发单条目录监控规则扫描（POST /api/directory-uploads/:id/scan）。
func ScanDirectoryUploadRule(c *gin.Context) {
	ruleID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	rule, err := models.GetDirectoryUploadRuleByID(ruleID)
	if err != nil {
		writeDirectoryUploadLookupError(c, err, "获取目录监控规则失败")
		return
	}
	if !rule.Enabled {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{
			Code:    "DIRECTORY_UPLOAD_DISABLED",
			Message: "目录监控上传未启用",
		})
		return
	}

	scanCtx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Minute)
	defer cancel()
	accepted, err := directoryupload.TriggerRuleScan(scanCtx, ruleID)
	if err != nil {
		code := "DIRECTORY_SCAN_FAILED"
		if c.Request.Context().Err() != nil {
			code = "INTERNAL_ERROR"
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
			Code:    code,
			Message: "目录监控扫描失败",
			Cause:   err,
			Data:    gin.H{"rule_id": ruleID, "accepted": accepted},
		})
		return
	}
	httpapi.Success(c, http.StatusOK, gin.H{
		"rule_id":  ruleID,
		"accepted": accepted,
	}, "目录监控扫描已完成")
}

func writeDirectoryUploadLookupError(c *gin.Context, err error, fallbackMessage string) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{
			Code:    "DIRECTORY_UPLOAD_RULE_NOT_FOUND",
			Message: "目录监控规则不存在",
			Cause:   err,
		})
		return
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
		Code:    "INTERNAL_ERROR",
		Message: fallbackMessage,
		Cause:   err,
	})
}

func writeDirectoryUploadSaveError(c *gin.Context, err error, fallbackMessage string) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{
			Code:    "RESOURCE_NOT_FOUND",
			Message: "关联的同步目录、账号或目录监控规则不存在",
			Cause:   err,
		})
		return
	}
	if msg, ok := directoryUploadValidationMessage(err); ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
			Code:    "INVALID_REQUEST",
			Message: msg,
			Cause:   err,
		})
		return
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
		Code:    "INTERNAL_ERROR",
		Message: fallbackMessage,
		Cause:   err,
	})
}

func directoryUploadValidationMessage(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	if vErr, ok := errors.AsType[validation.Error](err); ok {
		return vErr.Error(), true
	}
	if vErr, ok := errors.AsType[*validation.Error](err); ok && vErr != nil {
		return vErr.Error(), true
	}
	if errors.Is(err, models.ErrDirectoryUploadValidation) {
		msg := err.Error()
		prefix := models.ErrDirectoryUploadValidation.Error()
		msg = strings.TrimPrefix(msg, prefix+": ")
		msg = strings.TrimPrefix(msg, prefix+"：")
		msg = strings.TrimSpace(msg)
		if msg == "" {
			msg = prefix
		}
		return msg, true
	}
	return "", false
}

// ScanDirectoryUploadSyncPathRules 按同步目录批量触发其名下已启用目录监控规则的补偿扫描。
func ScanDirectoryUploadSyncPathRules(c *gin.Context) {
	syncPathID, ok := parseUintParam(c, "sync_path_id")
	if !ok {
		return
	}
	if _, ok := loadSyncPathForRequest(c, syncPathID); !ok {
		return
	}
	rules, err := models.GetEnabledDirectoryUploadRulesBySyncPathId(syncPathID)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取目录监控上传规则失败", Cause: err, Data: nil})
		return
	}
	if len(rules) == 0 {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "DIRECTORY_UPLOAD_DISABLED", Message: "目录监控上传未启用", Cause: nil, Data: nil})
		return
	}

	if submitDirectoryOperation(c, "directory_scan", syncPathID, nil) {
		return
	}
	scanCtx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Minute)
	defer cancel()
	data, firstErr := directoryops.ScanRules(scanCtx, rules)
	if firstErr != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "DIRECTORY_SCAN_FAILED", Message: "目录监控扫描失败", Cause: firstErr, Data: data})
		return
	}
	httpapi.Success(c, http.StatusOK, data, "目录监控扫描已完成")
}

func parseUintParam(c *gin.Context, name string) (uint, bool) {
	idReq, err := requests.ParsePositiveIDRequest(c.Param(name))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "请求参数错误", Cause: err, FieldErrors: []httpapi.FieldError{{Field: name, Message: "必须是正整数"}}})
		return 0, false
	}
	return idReq.ID, true
}
