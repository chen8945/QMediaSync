package controllers

import (
	"context"
	"errors"
	"net/http"
	pathpkg "path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/directoryops"
	"qmediasync/internal/scheduler/taskcontrol"
	syncstrm "qmediasync/internal/strm/sync"
	"qmediasync/internal/web/requests"
)

// StartSync 启动同步
func StartSync(c *gin.Context) {
	// 启动同步
	synccron.StartSyncCron()
	httpapi.Success(c, http.StatusAccepted, gin.H{"status": "accepted"}, "同步任务已添加到队列")
}

// GetSyncRecords 获取同步记录列表
func GetSyncRecords(c *gin.Context) {
	var req requests.SyncRecordsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	// 获取同步记录
	records, total, err := models.GetSyncRecordViews(c.Request.Context(), req.Page, req.PageSize)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取同步记录失败", Cause: err, Data: nil})
		return
	}

	httpapi.Success(c, http.StatusOK, map[string]any{
		"records": records,
		"total":   total,
	}, "获取同步记录成功")
}

// GetSyncTask 获取同步任务详情
func GetSyncTask(c *gin.Context) {
	var req requests.SyncTaskQueryRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	sync, err := models.GetSyncTaskState(c.Request.Context(), req.SyncID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "SYNC_TASK_NOT_FOUND", Message: "未找到对应的同步任务", Cause: err})
		return
	}
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取同步任务失败", Cause: err, Data: nil})
		return
	}

	if sync == nil {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "SYNC_TASK_NOT_FOUND", Message: "未找到对应的同步任务", Cause: nil, Data: nil})
		return
	}

	_, logPath := models.ExistingSyncLogPath(sync.ID)
	httpapi.Success(c, http.StatusOK, struct {
		*models.Sync
		LogPath string `json:"log_path"`
	}{sync, logPath}, "获取同步任务详情成功")
}

// GetSyncPathList 获取同步路径列表
func GetSyncPathList(c *gin.Context) {
	var req requests.SyncPathListRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	syncPaths, total, err := models.GetSyncPathListWithContext(c.Request.Context(), req.Page, req.PageSize, false, req.SourceType)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取同步路径列表失败", Cause: err})
		return
	}

	now := time.Now()
	for _, sp := range syncPaths {
		status := synccron.CheckNewTaskStatus(sp.ID, synccron.SyncTaskTypeStrm)
		sp.IsRunning = int(status)
		if sp.EnableCron {
			sp.NextRunAt = helpers.NextCronRunUnixMilli(sp.GetCron(), now)
		} else {
			sp.NextRunAt = 0
		}
	}

	httpapi.Success(c, http.StatusOK, map[string]any{
		"list":      syncPaths,
		"total":     total,
		"page":      req.Page,
		"page_size": req.PageSize,
	}, "获取同步路径列表成功")
}

// DeleteSyncPathByID 删除同步路径（DELETE /api/sync/path/:id?directory_upload_action=detach|delete）。
func DeleteSyncPathByID(c *gin.Context) {
	idReq, err := requests.ParsePositiveIDRequest(c.Param("id"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	action, err := models.ParseDirectoryUploadDeleteAction(c.Query("directory_upload_action"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
			Code:        "INVALID_REQUEST",
			Message:     err.Error(),
			Cause:       err,
			FieldErrors: []httpapi.FieldError{{Field: "directory_upload_action", Message: "仅支持 detach 或 delete"}},
		})
		return
	}
	submitDirectoryOperation(c, "sync_delete", idReq.ID, directoryops.DeleteSyncPathPayload{
		ID:                    idReq.ID,
		DirectoryUploadAction: string(action),
	})
}

// GetSyncPathById 根据 ID 获取同步路径详情。
func GetSyncPathById(c *gin.Context) {
	// 从路径参数获取 ID
	idReq, err := requests.ParsePositiveIDRequest(c.Param("id"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	syncPath, ok := loadSyncPathForRequest(c, idReq.ID)
	if !ok {
		return
	}

	httpapi.Success(c, http.StatusOK, syncPath, "获取同步路径详情成功")
}

// DelSyncRecords 批量删除同步记录
func DelSyncRecords(c *gin.Context) {
	var req requests.IDListRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	result := deleteSyncRecordsByIDs(c.Request.Context(), req.NormalizedIDs())
	if len(result.Failures) > 0 {
		message := "部分同步记录删除失败"
		if len(result.DeletedIDs) == 0 {
			message = "删除同步记录失败"
		}
		httpapi.Failure(c, result.status, httpapi.Error{Code: "SYNC_RECORD_DELETE_FAILED", Message: message, Cause: result.cause, Data: result})
		return
	}
	httpapi.Success(c, http.StatusOK, result, "删除同步记录成功")
}

type deleteSyncRecordFailure struct {
	ID     uint   `json:"id"`
	Reason string `json:"reason"`
}

type deleteSyncRecordsResult struct {
	DeletedIDs []uint                    `json:"deleted_ids"`
	Failures   []deleteSyncRecordFailure `json:"failures"`
	status     int
	cause      error
}

func deleteSyncRecordsByIDs(ctx context.Context, ids []uint) deleteSyncRecordsResult {
	if ctx == nil {
		ctx = context.Background()
	}
	result := deleteSyncRecordsResult{
		DeletedIDs: make([]uint, 0, len(ids)),
		Failures:   make([]deleteSyncRecordFailure, 0),
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			result.status = max(result.status, http.StatusInternalServerError)
			result.cause = errors.Join(result.cause, err)
			result.Failures = append(result.Failures, deleteSyncRecordFailure{ID: id, Reason: "请求已取消"})
			break
		}
		if err := models.DeleteSyncRecordById(id); err != nil {
			status, reason := http.StatusInternalServerError, "删除同步记录失败"
			if errors.Is(err, models.ErrSyncRecordNotFound) {
				status, reason = http.StatusNotFound, "同步记录不存在"
			} else if errors.Is(err, models.ErrSyncRecordNotDeletable) {
				status, reason = http.StatusConflict, "同步记录未完成，不能删除"
			}
			result.status = max(result.status, status)
			result.cause = errors.Join(result.cause, err)
			result.Failures = append(result.Failures, deleteSyncRecordFailure{ID: id, Reason: reason})
			continue
		}
		result.DeletedIDs = append(result.DeletedIDs, id)
	}
	return result
}

// StartSyncByPath 启动指定路径的同步任务
func StartSyncByPath(c *gin.Context) {
	var req requests.PositiveIDRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	syncPath, ok := loadSyncPathForRequest(c, req.ID)
	if !ok {
		return
	}
	if err := taskcontrol.EnqueueSync(syncPath, false, nil); err != nil {
		writeTaskEnqueueError(c, err, "添加同步任务失败")
		return
	}

	pathStatus := synccron.CheckNewTaskStatus(syncPath.ID, synccron.SyncTaskTypeStrm)
	httpapi.Success(c, http.StatusAccepted, map[string]any{
		"id":         syncPath.ID,
		"is_running": pathStatus,
	}, "同步任务已添加到队列")
}

// StopSyncByPath 停止指定路径的同步任务
func StopSyncByPath(c *gin.Context) {
	var req requests.PositiveIDRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	syncPath, ok := loadSyncPathForRequest(c, req.ID)
	if !ok {
		return
	}
	synccron.CancelNewSyncTask(syncPath.ID, synccron.SyncTaskTypeStrm)

	httpapi.Success(c, http.StatusOK, nil, "同步任务已停止")
}

// ToggleSyncByPath 切换同步路径的定时任务
func ToggleSyncByPath(c *gin.Context) {
	var req requests.DirectoryCronRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	// 切换 enable 参数
	_, ok := loadSyncPathForRequest(c, req.ID)
	if !ok {
		return
	}
	submitDirectoryOperation(c, "sync_toggle", req.ID, req)
}

// FullStart115Sync 启动 115 全量同步
func FullStart115Sync(c *gin.Context) {
	var req requests.PositiveIDRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	syncPath, ok := loadSyncPathForRequest(c, req.ID)
	if !ok {
		return
	}
	if err := taskcontrol.EnqueueSync(syncPath, true, nil); err != nil {
		writeTaskEnqueueError(c, err, "添加同步任务失败")
		return
	}

	httpapi.Success(c, http.StatusAccepted, gin.H{"status": "accepted"}, "同步任务已添加到队列")
}

func SaveRelScrapePath(c *gin.Context) {
	var req requests.SaveRelScrapePathRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	syncPath, ok := loadSyncPathForRequest(c, req.SyncPathID)
	if !ok {
		return
	}
	// 保存关联的刮削路径
	if err := syncPath.SaveScrapePaths(req.NormalizedScrapePathIDs()); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存关联的刮削路径失败", Cause: err, Data: nil})
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "关联刮削路径已保存")
}

func GetRelScrapePath(c *gin.Context) {
	idStr := c.Param("id")
	idReq, err := requests.ParsePositiveIDRequest(idStr)
	if err != nil {
		message := "ID 参数格式错误"
		if strings.TrimSpace(idStr) == "" {
			message = "ID 参数不能为空"
		}
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: message, Cause: err, Data: nil})
		return
	}
	syncPath, ok := loadSyncPathForRequest(c, idReq.ID)
	if !ok {
		return
	}
	// 获取关联的刮削路径
	scrapePathIds := syncPath.GetScrapePathIds()
	httpapi.Success(c, http.StatusOK, scrapePathIds, "获取关联刮削路径成功")
}

// 从网盘文件管理器手动触发同步
func ManualSync(c *gin.Context) {
	var req requests.ManualSyncRequest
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
		status, code, message := http.StatusInternalServerError, "INTERNAL_ERROR", "读取同步账号失败"
		if errors.Is(err, gorm.ErrRecordNotFound) {
			status, code, message = http.StatusNotFound, "ACCOUNT_NOT_FOUND", "账号不存在"
		}
		httpapi.Failure(c, status, httpapi.Error{Code: code, Message: message, Cause: err})
		return
	}
	manualFileReq := syncstrm.ManualFileStrmEnqueueRequest{
		AccountID:      req.AccountID,
		SourceType:     account.SourceType,
		LocalTargetDir: req.TargetPath,
		FileID:         req.PathID,
		Path:           req.Path,
	}
	if req.Path == "" {
		// 使用文件 ID 查询详情
		switch account.SourceType {
		case models.SourceType115:
			client := clients.Get115Client(account)
			// 115 网盘文件详情接口
			fileDetail, err := client.GetFsDetailByCid(c.Request.Context(), req.PathID)
			if err != nil {
				writeCloudUpstreamError(c, err, "获取文件详情失败", account.Token, account.RefreshToken, account.Password)
				return
			}
			req.Path = resolve115ManualSyncPath(fileDetail)
			req.IsFile = fileDetail.FileCategory == v115open.TypeFile
			if req.IsFile {
				parentID := ""
				if len(fileDetail.Paths) > 0 {
					parentID = fileDetail.Paths[len(fileDetail.Paths)-1].FileId
				}
				parentPath := fileDetail.Path
				if parentPath == "" {
					parentPath = "/"
				}
				manualFileReq.FileID = fileDetail.FileId
				manualFileReq.ParentID = parentID
				manualFileReq.PickCode = fileDetail.PickCode
				manualFileReq.Path = parentPath
				manualFileReq.RemotePaths = []cloudtypes.PathSegment(fileDetail.Paths)
				manualFileReq.FileName = fileDetail.FileName
				manualFileReq.FileSize = fileDetail.FileSizeByte
				manualFileReq.Sha1 = fileDetail.Sha1
				if sec := fileDetail.ModifiedAt(); sec > 0 {
					if mtimeMs, ok := helpers.SafeMultiplyInt64(sec, 1000); ok {
						manualFileReq.Mtime = mtimeMs
					}
				}
			}
		case models.SourceTypeBaiduPan:
			client := clients.GetBaiDuPanClient(account)
			// 百度网盘文件详情接口
			fileDetail, err := client.FileExists(c.Request.Context(), req.PathID)
			if err != nil {
				writeCloudUpstreamError(c, err, "获取文件详情失败", account.Token, account.RefreshToken, account.Password)
				return
			}
			// 目标不存在时 FileExists 返回空详情而不是错误
			if fileDetail == nil {
				httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "RESOURCE_NOT_FOUND", Message: "文件不存在", Cause: nil, Data: nil})
				return
			}
			req.Path = fileDetail.Path
			req.IsFile = fileDetail.IsDir == 0
			if req.IsFile {
				parentPath, fileName := syncstrm.SplitRemotePath(models.SourceTypeBaiduPan, fileDetail.Path)
				if fileDetail.ServerFilename != "" {
					fileName = fileDetail.ServerFilename
				}
				fileSize, sizeErr := baidupan.SafeFileSize(fileDetail.Size)
				if sizeErr != nil {
					httpapi.Failure(c, http.StatusBadGateway, httpapi.Error{Code: "UPSTREAM_RESPONSE_INVALID", Message: "网盘返回的文件大小超出范围", Cause: sizeErr})
					return
				}
				mtimeMs, mtimeErr := baidupan.SafeUnixSecondsToMilli(fileDetail.ServerMtime)
				if mtimeErr != nil {
					httpapi.Failure(c, http.StatusBadGateway, httpapi.Error{Code: "UPSTREAM_RESPONSE_INVALID", Message: "网盘返回的文件修改时间超出范围", Cause: mtimeErr})
					return
				}
				manualFileReq.FileID = fileDetail.Path
				manualFileReq.ParentID = parentPath
				manualFileReq.Path = parentPath
				manualFileReq.FileName = fileName
				manualFileReq.FileSize = fileSize
				manualFileReq.Mtime = mtimeMs
				if fileDetail.FsId > 0 {
					manualFileReq.PickCode = strconv.FormatUint(fileDetail.FsId, 10)
				}
			}
		case models.SourceTypeOpenList:
			client := clients.GetOpenListClient(account)
			// OpenList 以完整路径作为文件 ID，详情只用于确认存在和区分目录
			remotePath := normalizeOpenListPath(req.PathID)
			fileDetail, err := client.FileDetailContext(c.Request.Context(), remotePath)
			if err != nil {
				writeCloudUpstreamError(c, err, "获取文件详情失败", account.Token, account.RefreshToken, account.Password)
				return
			}
			if fileDetail == nil || strings.TrimSpace(fileDetail.Name) == "" {
				httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "RESOURCE_NOT_FOUND", Message: "文件不存在", Cause: nil, Data: nil})
				return
			}
			req.Path = remotePath
			// 归一后的路径同时作为入口 ID，避免单文件同步和队列去重用到未归一的原始值
			req.PathID = remotePath
			req.IsFile = !fileDetail.IsDir
			if req.IsFile {
				parentPath, fileName := syncstrm.SplitRemotePath(models.SourceTypeOpenList, remotePath)
				if fileDetail.Name != "" {
					fileName = fileDetail.Name
				}
				sha1, _ := openlist.KnownHashes(fileDetail.HashInfoMap)
				var mtime int64
				if parsedMs, parseErr := helpers.ParseRFC3339UnixMilli(fileDetail.Modified); parseErr == nil {
					mtime = parsedMs
				}
				manualFileReq.FileID = remotePath
				manualFileReq.ParentID = parentPath
				manualFileReq.Path = parentPath
				manualFileReq.FileName = fileName
				manualFileReq.FileSize = fileDetail.Size
				manualFileReq.PickCode = fileDetail.Sign
				manualFileReq.Sha1 = sha1
				manualFileReq.Mtime = mtime
			}
		default:
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "不支持的文件类型", Cause: nil, Data: nil})
			return
		}
		// 远端路径为空会让同步入口退化成网盘根目录，必须在入队前拦截
		if req.Path == "" {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "REMOTE_PATH_UNAVAILABLE", Message: "解析远端路径失败", Cause: errors.New("文件详情未返回有效路径")})
			return
		}
	}
	if req.IsFile {
		task, reused, err := syncstrm.EnqueueManualFileStrmTask(c.Request.Context(), manualFileReq)
		if err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "添加同步任务失败", Cause: err})
			return
		}
		if reused {
			writeTaskEnqueueError(c, synccron.ErrTaskAlreadyExists, "添加同步任务失败")
			return
		}
		httpapi.Success(c, http.StatusAccepted, gin.H{"status": "accepted", "task_id": task.ID}, "同步任务已添加到队列")
		return
	}
	// 手动目录同步走批量同步管道
	taskObj := &synccron.NewSyncTask{
		ID:           0,
		TaskType:     synccron.SyncTaskTypeStrm,
		SourcePath:   req.Path,
		SourcePathId: req.PathID,
		TargetPath:   req.TargetPath,
		IsFile:       false,
		SourceType:   account.SourceType,
		AccountId:    req.AccountID,
	}
	if err := synccron.AddNewSyncTask(taskObj); err != nil {
		writeTaskEnqueueError(c, err, "添加同步任务失败")
		return
	}
	httpapi.Success(c, http.StatusAccepted, gin.H{"status": "accepted"}, "同步任务已添加到队列")
}

// resolve115ManualSyncPath 把 115 文件详情拼成完整远端路径。
// 115 `/open/folder/get_info` 的 paths 只包含父目录链，漏掉自身名称会让同步入口退化成父目录，
// 进而对父目录下的所有文件生成 STRM。
// 名称按 115 返回的原样拼接：远端可能存在首尾空格的名称，修饰后会导致路径反查不到。
func resolve115ManualSyncPath(detail *v115open.FileDetail) string {
	if detail == nil || strings.TrimSpace(detail.FileName) == "" {
		return ""
	}
	return pathpkg.Join(detail.Path, detail.FileName)
}

// loadSyncPathForRequest 将资源缺失与内部读取错误分别投影到 HTTP。
func loadSyncPathForRequest(c *gin.Context, id uint) (*models.SyncPath, bool) {
	syncPath, err := models.GetSyncPathByID(c.Request.Context(), id)
	if err != nil {
		status, code, message := http.StatusInternalServerError, "INTERNAL_ERROR", "读取同步目录失败"
		if errors.Is(err, gorm.ErrRecordNotFound) {
			status, code, message = http.StatusNotFound, "SYNC_PATH_NOT_FOUND", "同步路径不存在"
		}
		httpapi.Failure(c, status, httpapi.Error{Code: code, Message: message, Cause: err})
		return nil, false
	}
	return syncPath, true
}

func writeTaskEnqueueError(c *gin.Context, err error, message string) {
	status, code := http.StatusInternalServerError, "INTERNAL_ERROR"
	if errors.Is(err, synccron.ErrTaskAlreadyExists) {
		status, code, message = http.StatusConflict, "TASK_ALREADY_EXISTS", "任务已在排队或正在运行，请等待当前任务完成"
	}
	httpapi.Failure(c, status, httpapi.Error{Code: code, Message: message, Cause: err})
}
