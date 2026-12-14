package controllers

import (
	"errors"
	"net"
	"net/http"
	"os"
	pathpkg "path"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/cloud/browser"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

// DirResp 与 FileItem 保持既有控制器类型别名，底层类型归属 internal/cloud/browser。
type (
	DirResp  = browser.DirEntry
	FileItem = browser.FileItem
)

func normalizeOpenListPath(value string) string {
	return browser.NormalizeOpenListPath(value)
}

// GetPathList 获取目录列表。
func GetPathList(c *gin.Context) {
	var req requests.PathListRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var account *models.Account
	if req.SourceType != models.SourceTypeLocal {
		var err error
		account, err = models.ReadAccount(c.Request.Context(), req.AccountID)
		if err != nil {
			writePathOperationError(c, err, "获取目录列表失败")
			return
		}
	}
	pathes, err := browser.ListDirs(c.Request.Context(), browser.DirListQuery{
		SourceType:   req.SourceType,
		Account:      account,
		ParentID:     req.ParentID,
		Refresh:      req.Refresh == 1,
		SortBy:       req.SortBy,
		SortOrder:    req.SortOrder,
		FoldersFirst: req.FoldersFirst,
	})
	if err != nil {
		if _, ok := errors.AsType[validation.Error](err); ok {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
			return
		}
		if account != nil {
			writeCloudUpstreamError(c, err, "获取目录列表失败", account.Token, account.RefreshToken, account.Password)
		} else {
			writePathOperationError(c, err, "获取目录列表失败")
		}
		return
	}
	httpapi.Success(c, http.StatusOK, pathes, "获取目录列表成功")
}

// GetBrowseSortOptions 返回当前来源和浏览场景的排序能力。
func GetBrowseSortOptions(c *gin.Context) {
	var req requests.BrowseSortOptionsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	options, err := browser.SortOptionsFor(req.SourceType, req.Scope)
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	httpapi.Success(c, http.StatusOK, options, "")
}

// GetNetFileList 返回网盘目录和文件分页列表。
func GetNetFileList(c *gin.Context) {
	var req requests.NetFileListRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writePathOperationError(c, err, "获取账号信息失败")
		return
	}
	resp, err := browser.ListNetFiles(c.Request.Context(), browser.FileListQuery{
		Account:      account,
		ParentID:     req.ParentID,
		Page:         req.Page,
		PageSize:     req.PageSize,
		Refresh:      req.Refresh,
		SortBy:       req.SortBy,
		SortOrder:    req.SortOrder,
		FoldersFirst: req.FoldersFirst,
	})
	if err != nil {
		if _, ok := errors.AsType[validation.Error](err); ok {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
			return
		}
		writeCloudUpstreamError(c, err, "获取目录列表失败", account.Token, account.RefreshToken, account.Password)
		return
	}
	httpapi.Success(c, http.StatusOK, resp, "")
}

// CreateDir 创建本地或网盘文件夹。
func CreateDir(c *gin.Context) {
	var req requests.CreateDirRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var account *models.Account
	if req.SourceType != models.SourceTypeLocal {
		var err error
		account, err = models.ReadAccount(c.Request.Context(), req.AccountID)
		if err != nil {
			writePathOperationError(c, err, "获取账号信息失败")
			return
		}
	}
	dirResp, err := browser.CreateDir(c.Request.Context(), browser.CreateDirInput{
		SourceType: req.SourceType,
		Account:    account,
		ParentID:   req.ParentID,
		ParentPath: req.ParentPath,
		Name:       req.Name,
	})
	if err != nil {
		if pathErr, ok := errors.AsType[*browser.CreatedDirPathError](err); ok {
			writePathOperationError(c, pathErr.Err, "读取新目录路径失败")
			return
		}
		if _, ok := errors.AsType[validation.Error](err); ok {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
			return
		}
		if errors.Is(err, browser.ErrUnsupportedSourceType) {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: err.Error(), Data: nil})
			return
		}
		if account != nil {
			writeCloudUpstreamError(c, err, "创建目录失败", account.Token, account.RefreshToken, account.Password)
		} else {
			writePathOperationError(c, err, "创建目录失败")
		}
		return
	}
	httpapi.Success(c, http.StatusCreated, dirResp, "创建目录成功")
}

var fnOSSystemPaths = []string{"/dev", "/usr", "/etc", "/var", "/bin", "/lib", "/proc", "/run", "/boot", "/sbin", "/sys", "/srv", "/lib64"}

func isLoopbackRemoteAddr(req *http.Request) bool {
	if req == nil {
		return false
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(req.RemoteAddr))
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isPathWithinPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

func cleanFnOSAccessiblePath(rawPath string) (string, bool) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || trimmed == "." || !strings.HasPrefix(trimmed, "/") {
		return "", false
	}
	if strings.ContainsRune(trimmed, '\\') || strings.ContainsRune(trimmed, '\x00') {
		return "", false
	}
	cleaned := pathpkg.Clean(trimmed)
	if cleaned == "" || cleaned == "." || cleaned == "/" || !strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	for _, sysPath := range fnOSSystemPaths {
		if isPathWithinPrefix(cleaned, sysPath) {
			return "", false
		}
	}
	return cleaned, true
}

// UpdateFNPath 更新飞牛已授权访问的目录列表（仅允许飞牛环境本机回环调用）。
func UpdateFNPath(c *gin.Context) {
	if !helpers.IsFnOS || !isLoopbackRemoteAddr(c.Request) {
		httpapi.Failure(c, http.StatusForbidden, httpapi.Error{Code: ErrorCodeForbidden, Message: "仅允许飞牛环境本机调用"})
		return
	}
	var req requests.FNPathRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	paths := strings.Split(*req.Path, ":")
	safePathes := make([]string, 0, len(paths))
	for _, rawPath := range paths {
		if safePath, ok := cleanFnOSAccessiblePath(rawPath); ok {
			safePathes = append(safePathes, safePath)
		}
	}
	joined := strings.Join(safePathes, ":")
	helpers.SetAccessiblePathes(joined)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("更新飞牛有权限的目录为：%s", joined)
	}
	httpapi.Success(c, http.StatusOK, nil, "更新目录成功")
}

// DeleteDir 删除单个网盘目录或文件。
func DeleteDir(c *gin.Context) {
	var req requests.DeleteDirRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writePathOperationError(c, err, "获取账号信息失败")
		return
	}
	if err := browser.DeleteDir(c.Request.Context(), browser.DeleteDirInput{
		Account:  account,
		ParentID: req.ParentID,
		FileID:   req.FileID,
	}); err != nil {
		writeCloudFileOperationError(c, err, "删除目录失败", account)
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "删除目录成功")
}

type fileTransferResult struct {
	Status  string   `json:"status"`
	TaskIDs []string `json:"task_ids"`
}

func sendFileTransferResult(c *gin.Context, action string, taskIDs []string) {
	result := fileTransferResult{Status: "completed", TaskIDs: []string{}}
	message := "批量" + action + "成功"
	status := http.StatusOK
	if len(taskIDs) > 0 {
		status = http.StatusAccepted
		result.Status = "submitted"
		result.TaskIDs = taskIDs
		message = "批量" + action + "已提交，请在 OpenList 查看任务进度和结果"
	}
	httpapi.Success(c, status, result, message)
}

// DeleteFiles 批量删除网盘文件或目录。
func DeleteFiles(c *gin.Context) {
	var req requests.DeleteFilesRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writePathOperationError(c, err, "获取账号信息失败")
		return
	}
	if err := browser.DeleteFiles(c.Request.Context(), browser.BatchDeleteInput{
		Account:  account,
		ParentID: req.ParentID,
		FileIDs:  req.NormalizedFileIDs(account.SourceType),
	}); err != nil {
		writeCloudFileOperationError(c, err, "批量删除失败", account)
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "批量删除成功")
}

// MoveFiles 批量移动网盘文件或目录。
func MoveFiles(c *gin.Context) {
	var req requests.MoveFilesRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writePathOperationError(c, err, "获取账号信息失败")
		return
	}
	result, err := browser.MoveFiles(c.Request.Context(), browser.BatchTransferInput{
		Account:        account,
		ParentID:       req.ParentID,
		TargetParentID: req.TargetParentID,
		FileIDs:        req.NormalizedFileIDs(account.SourceType),
	})
	if err != nil {
		writeCloudFileOperationError(c, err, "批量移动失败", account)
		return
	}
	sendFileTransferResult(c, "移动", result.TaskIDs)
}

// CopyFiles 批量复制网盘文件或目录。同名冲突不覆盖，由网盘服务端处理。
func CopyFiles(c *gin.Context) {
	var req requests.CopyFilesRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writePathOperationError(c, err, "获取账号信息失败")
		return
	}
	result, err := browser.CopyFiles(c.Request.Context(), browser.BatchTransferInput{
		Account:        account,
		ParentID:       req.ParentID,
		TargetParentID: req.TargetParentID,
		FileIDs:        req.NormalizedFileIDs(account.SourceType),
	})
	if err != nil {
		writeCloudFileOperationError(c, err, "批量复制失败", account)
		return
	}
	sendFileTransferResult(c, "复制", result.TaskIDs)
}

// RenameFile 重命名网盘文件或目录。
func RenameFile(c *gin.Context) {
	var req requests.RenameFileRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writePathOperationError(c, err, "获取账号信息失败")
		return
	}
	if err := browser.RenameFile(c.Request.Context(), browser.RenameInput{
		Account:  account,
		ParentID: req.ParentID,
		FileID:   req.FileID,
		NewName:  req.NewName,
	}); err != nil {
		writeCloudFileOperationError(c, err, "重命名失败", account)
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "重命名成功")
}

func writeCloudFileOperationError(c *gin.Context, err error, message string, account *models.Account) {
	if _, ok := errors.AsType[validation.Error](err); ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if errors.Is(err, browser.ErrUnsupportedFileSystem) {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: err.Error(), Data: nil})
		return
	}
	writeCloudUpstreamError(c, err, message, account.Token, account.RefreshToken, account.Password)
}

func writePathOperationError(c *gin.Context, err error, message string, secrets ...string) {
	if _, ok := errors.AsType[validation.Error](err); ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	status, code := http.StatusInternalServerError, "INTERNAL_ERROR"
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		status, code, message = http.StatusNotFound, "ACCOUNT_NOT_FOUND", "账号不存在"
	case errors.Is(err, browser.ErrFnOSPathNotAllowed):
		status, code, message = http.StatusForbidden, ErrorCodeForbidden, browser.ErrFnOSPathNotAllowed.Error()
	case errors.Is(err, os.ErrNotExist):
		status, code, message = http.StatusNotFound, "RESOURCE_NOT_FOUND", "目录或文件不存在"
	case errors.Is(err, os.ErrExist):
		status, code, message = http.StatusConflict, "RESOURCE_ALREADY_EXISTS", "目录或文件已存在"
	}
	httpapi.Failure(c, status, httpapi.Error{Code: code, Message: message, Cause: err, Secrets: secrets})
}
