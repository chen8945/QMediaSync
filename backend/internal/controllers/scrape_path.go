package controllers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/requests"
	"qmediasync/internal/synccron"
)

// GetScrapePathes 获取刮削路径列表
func GetScrapePathes(c *gin.Context) {
	sourceType := c.Query("source_type")
	scrapePathes, err := models.ReadScrapePaths(c.Request.Context(), sourceType)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取刮削目录列表失败", Cause: err})
		return
	}
	for _, scrapePath := range scrapePathes {
		// 检查是否正在运行
		scrapePath.IsTaskRunning = synccron.CheckNewTaskStatus(scrapePath.ID, synccron.SyncTaskTypeScrape)
	}
	httpapi.Success(c, http.StatusOK, scrapePathes, "")
}

// GetScrapePath 获取刮削路径详情
func GetScrapePath(c *gin.Context) {
	idReq, err := requests.ParsePositiveIDRequest(c.Param("id"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	scrapePath, err := models.ReadScrapePath(c.Request.Context(), idReq.ID)
	if err != nil {
		writeScrapePathError(c, err, "获取刮削目录失败")
		return
	}
	if scrapePath.EnableAi == "" {
		scrapePath.EnableAi = models.AiActionOff
	}
	httpapi.Success(c, http.StatusOK, scrapePath, "")
}

// SaveScrapePath 保存刮削路径
func SaveScrapePath(c *gin.Context) {
	var req requests.SaveScrapePathRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var oldScrapePath *models.ScrapePath
	if req.ID > 0 {
		var err error
		oldScrapePath, err = models.ReadScrapePath(c.Request.Context(), req.ID)
		if err != nil {
			writeScrapePathError(c, err, "获取刮削目录失败")
			return
		}
		if err := req.ValidateUpdate(oldScrapePath); err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
			return
		}
	} else if err := req.ValidateCreate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if submitDirectoryOperation(c, "scrape_save", req.ID, req) {
		return
	}
	reqData, account, err := prepareScrapePath(c.Request.Context(), req)
	if err != nil {
		if account == nil {
			writePathOperationError(c, err, "获取账号信息失败")
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "RESOURCE_NOT_FOUND", Message: "来源或目标目录不存在", Cause: err})
		} else {
			writeCloudUpstreamError(c, err, "查询网盘目录失败", account.Token, account.RefreshToken, account.Password)
		}
		return
	}
	helpers.AppLogger.Infof("最大线程数：%d", reqData.MaxThreads)
	if c.Request.Context().Err() != nil {
		return
	}

	if err := reqData.Save(); err != nil {
		writeScrapePathError(c, err, "保存刮削目录失败")
		return
	}

	completeScrapePathSave(c, "刮削目录已保存")
}

// DeleteScrapePath 删除刮削路径
func DeleteScrapePath(c *gin.Context) {
	idReq, err := requests.ParsePositiveIDRequest(c.Param("id"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	if _, err := models.ReadScrapePath(c.Request.Context(), idReq.ID); err != nil {
		writeScrapePathError(c, err, "获取刮削目录失败")
		return
	}
	if submitDirectoryOperation(c, "scrape_delete", idReq.ID, idReq) {
		return
	}
	if err := models.DeleteScrapePath(idReq.ID); err != nil {
		writeScrapePathError(c, err, "删除刮削目录失败")
		return
	}

	completeScrapePathSave(c, "刮削目录已删除")
}

// ScanScrapePath 启动刮削路径扫描
func ScanScrapePath(c *gin.Context) {
	var req requests.PositiveIDRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	// 查询 ScrapePath
	scrapePath, err := models.ReadScrapePath(c.Request.Context(), req.ID)
	if err != nil {
		writeScrapePathError(c, err, "获取刮削目录失败")
		return
	}
	// 添加刮削任务到队列
	taskObj := &synccron.NewSyncTask{
		ID:           scrapePath.ID,
		SourcePath:   "",
		SourcePathId: "",
		TargetPath:   "",
		AccountId:    scrapePath.AccountId,
		SourceType:   scrapePath.SourceType,
		IsFile:       false,
		TaskType:     synccron.SyncTaskTypeScrape,
	}
	if err := synccron.AddNewSyncTask(taskObj); err != nil {
		writeTaskEnqueueError(c, err, "添加刮削任务失败")
		return
	}

	httpapi.Success(c, http.StatusAccepted, gin.H{"task_id": taskObj.ID, "status": "submitted"}, "刮削任务已添加到队列")
}

// ToggleScrapePathCron 切换刮削路径的定时任务
func ToggleScrapePathCron(c *gin.Context) {
	var req requests.DirectoryCronRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	// 使用 ID 查询 ScrapePath
	scrapePath, err := models.ReadScrapePath(c.Request.Context(), req.ID)
	if err != nil {
		writeScrapePathError(c, err, "获取刮削目录失败")
		return
	}
	if submitDirectoryOperation(c, "scrape_toggle", req.ID, req) {
		return
	}
	// 切换定时刮削
	err = scrapePath.ToggleCron()
	if err != nil {
		writeScrapePathError(c, err, "切换定时刮削失败")
		return
	}

	completeScrapePathSave(c, "定时刮削状态已切换")
}

func completeScrapePathSave(c *gin.Context, message string) {
	httpapi.Success(c, http.StatusOK, nil, message, applyScrapeRuntime()...)
}

func writeScrapePathError(c *gin.Context, err error, message string) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "SCRAPE_PATH_NOT_FOUND", Message: "刮削目录不存在", Cause: err})
		return
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: message, Cause: err})
}
