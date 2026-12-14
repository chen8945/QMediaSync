package controllers

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/taskcontrol"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

// GetScrapePathes 获取刮削路径列表
func GetScrapePathes(c *gin.Context) {
	sourceType := c.Query("source_type")
	scrapePathes, err := models.ReadScrapePaths(c.Request.Context(), sourceType)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取刮削目录列表失败", Cause: err})
		return
	}
	pathIDs := make([]uint, 0, len(scrapePathes))
	for _, scrapePath := range scrapePathes {
		pathIDs = append(pathIDs, scrapePath.ID)
	}
	pathStats, statsErr := models.GetScrapePathStatsByPathIDs(c.Request.Context(), pathIDs)
	if statsErr != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("查询刮削目录聚合统计失败：%s", helpers.SafeLogError(statsErr))
	}

	now := time.Now()
	for _, scrapePath := range scrapePathes {
		// 检查是否正在运行
		scrapePath.IsTaskRunning = synccron.CheckNewTaskStatus(scrapePath.ID, synccron.SyncTaskTypeScrape)
		if scrapePath.EnableCron {
			nextRunAt := helpers.NextCronRunUnixMilli(scrapePath.CronExpression, now)
			scrapePath.NextRunAt = nextRunAt
			scrapePath.NextCronRunAt = nextRunAt
		} else {
			scrapePath.NextRunAt = 0
			scrapePath.NextCronRunAt = 0
		}
		if stat, ok := pathStats[scrapePath.ID]; ok {
			scrapePath.LastScrapeAt = stat.LastScrapeAt
			scrapePath.ScrapeSuccessCount = stat.SuccessCount
			scrapePath.ScrapeFailedCount = stat.FailedCount
		}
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
	httpapi.Success(c, http.StatusOK, scrapePath, "")
}

// SaveScrapePath 保存刮削路径
func SaveScrapePath(c *gin.Context) {
	var req requests.SaveScrapePathRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := validation.OptionalID("id", req.ID); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := validation.OptionalID("account_id", req.AccountID); err != nil {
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
	if req.SourceType != models.SourceTypeLocal {
		account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
		if err != nil {
			writeAccountLookupError(c, err)
			return
		}
		if account.SourceType != req.SourceType {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(validation.New("account_id", "账号类型与刮削源类型不一致")))
			return
		}
	}
	submitDirectoryOperation(c, "scrape_save", req.ID, req)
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
	submitDirectoryOperation(c, "scrape_delete", idReq.ID, idReq)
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
	if err := taskcontrol.EnqueueScrape(scrapePath, nil); err != nil {
		writeTaskEnqueueError(c, err, "添加刮削任务失败")
		return
	}

	httpapi.Success(c, http.StatusAccepted, gin.H{"task_id": scrapePath.ID, "status": "submitted"}, "刮削任务已添加到队列")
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
	_, err := models.ReadScrapePath(c.Request.Context(), req.ID)
	if err != nil {
		writeScrapePathError(c, err, "获取刮削目录失败")
		return
	}
	submitDirectoryOperation(c, "scrape_toggle", req.ID, req)
}

func writeScrapePathError(c *gin.Context, err error, message string) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "SCRAPE_PATH_NOT_FOUND", Message: "刮削目录不存在", Cause: err})
		return
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: message, Cause: err})
}
