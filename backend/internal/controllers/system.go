package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/backup"
	"qmediasync/internal/configruntime"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
	v115open "qmediasync/internal/v115/openapi"
)

const deleteAllTablesDrainTimeout = 30 * time.Second

var (
	deleteAllTablesInProgress    atomic.Bool
	stopDeleteAllBackgroundTasks = backup.StopBackgroundTasks
)

func IsFnOS(c *gin.Context) {
	httpapi.Success(c, http.StatusOK, helpers.IsFnOS, "")
}

func RepairDB(c *gin.Context) {
	// 修复数据库，补齐缺失的表、字段和索引
	err := models.RepairDatabase(db.Db.WithContext(c.Request.Context()))
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "修复数据库失败，请查看服务日志", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "已补齐数据库表结构，并完成主键序列检查")
}

func GetAnnounce(c *gin.Context) {
	// 从 https://api.mqfamily.top/desc.json 获取公告
	bytes, err := helpers.ReadFromUrl("https://api.mqfamily.top/desc.json", v115open.DEFAULTUA)
	if err != nil {
		httpapi.Failure(c, http.StatusBadGateway, httpapi.Error{Code: "ANNOUNCEMENT_FETCH_FAILED", Message: "获取公告失败", Cause: err})
		return
	}
	// helpers.AppLogger.Infof("获取到的公告：%s", string(bytes))
	// 解析 JSON
	type announce struct {
		ID      int    `json:"id"`
		Title   string `json:"title"`
		Content string `json:"content"`
		Time    string `json:"time"`
	}
	var announces []announce
	err = json.Unmarshal(bytes, &announces)
	if err != nil {
		httpapi.Failure(c, http.StatusBadGateway, httpapi.Error{Code: "ANNOUNCEMENT_RESPONSE_INVALID", Message: "公告服务响应无效", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, announces, "获取公告成功")
}

func dropAllTablesWithDB(target *gorm.DB) error {
	finishPosition := models.BeginSyncPositionMutation()
	defer finishPosition()
	var lastErr error
	for _, table := range models.AllTables {
		if err := target.Migrator().DropTable(table); err != nil {
			lastErr = err
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("删除表失败：%v", err)
			}
		}
	}
	return lastErr
}

func resetNetFileCache() {
	if netFileCache == nil {
		return
	}
	netFileCache.mu.Lock()
	defer netFileCache.mu.Unlock()
	netFileCache.items = make(map[netFileBatchCacheKey]netFileBatchEntry)
	netFileCache.views = make(map[netFileBatchCacheViewKey]netFileGenerationEntry)
	netFileCache.paths = make(map[netFileBatchCachePathKey]netFileGenerationEntry)
	netFileCache.trees = make(map[netFileBatchCachePathKey]netFileGenerationEntry)
	netFileCache.minGeneration = 0
	if netFileCache.order != nil {
		netFileCache.order.Init()
	}
}

func finalizeDeleteAllTeardown(c *gin.Context) {
	db.StopKeepAlive()
	teardownCtx, teardownCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = stopDeleteAllBackgroundTasks(teardownCtx)
	teardownCancel()
	configruntime.Reset()
	db.Cache.Clear()
	models.ResetRuntimeSettingsState()
	resetNetFileCache()
	realtime.GlobalLifecycle.Shutdown()
	clearSessionCookies(c)
}

func DeleteAllTabble(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	if db.Db == nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "删除数据库所有表失败"})
		return
	}

	// 在停止任何运行态组件前先做维护状态快速失败与并发互斥，防止重复调用干扰已停机或正在排空的流程。
	if db.IsMaintenance(db.Db) {
		c.Header("Retry-After", "30")
		httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{
			Code:    "DATABASE_MAINTENANCE",
			Message: "数据库正在维护，请重启应用后再试",
			Cause:   db.ErrMaintenance,
			Data:    gin.H{"restart_required": true},
		})
		return
	}
	if !deleteAllTablesInProgress.CompareAndSwap(false, true) {
		c.Header("Retry-After", "30")
		httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{
			Code:    "DATABASE_MAINTENANCE",
			Message: "数据库正在维护，请重启应用后再试",
			Cause:   db.ErrMaintenance,
			Data:    gin.H{"restart_required": true},
		})
		return
	}
	defer deleteAllTablesInProgress.Store(false)
	if db.IsMaintenance(db.Db) {
		c.Header("Retry-After", "30")
		httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{
			Code:    "DATABASE_MAINTENANCE",
			Message: "数据库正在维护，请重启应用后再试",
			Cause:   db.ErrMaintenance,
			Data:    gin.H{"restart_required": true},
		})
		return
	}

	// 使用 WithoutCancel 隔离客户端断连，确保排空与停机收尾在维护门禁生效后不会被半途打断。
	drainCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), deleteAllTablesDrainTimeout)
	defer cancel()

	// 先停止全部后台调度、队列、预加载与设置写入，让在途后台 DB 操作收到取消信号并有序排空后再锁存维护门禁。
	bgErr := stopDeleteAllBackgroundTasks(drainCtx)
	settingsErr := models.StopSettingsRuntime(drainCtx)
	mediaSettingsErr := models.StopMediaLibrarySettingsRuntime(drainCtx)
	stopErr := errors.Join(bgErr, settingsErr, mediaSettingsErr)

	maintenance, maintErr := db.BeginMaintenance(drainCtx, db.Db)
	switch {
	case maintErr == nil && maintenance != nil:
		if stopErr != nil {
			finalizeDeleteAllTeardown(c)
			c.Header("Retry-After", "30")
			httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{
				Code:    "DATABASE_MAINTENANCE",
				Message: "等待后台任务或设置写入退出失败，服务已进入维护状态，请重启应用后再试",
				Cause:   stopErr,
				Data:    gin.H{"restart_required": true},
			})
			return
		}
		dropDB := maintenance.Database().WithContext(context.WithoutCancel(maintenance.Database().Statement.Context))
		dropErr := dropAllTablesWithDB(dropDB)
		finalizeDeleteAllTeardown(c)
		if dropErr != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
				Code:    "INTERNAL_ERROR",
				Message: "删除数据库所有表失败，服务已进入维护状态，请重启应用后再试",
				Cause:   dropErr,
				Data:    gin.H{"restart_required": true},
			})
			return
		}
	case errors.Is(maintErr, db.ErrMaintenance):
		finalizeDeleteAllTeardown(c)
		c.Header("Retry-After", "30")
		httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{
			Code:    "DATABASE_MAINTENANCE",
			Message: "数据库正在维护，请重启应用后再试",
			Cause:   maintErr,
			Data:    gin.H{"restart_required": true},
		})
		return
	case maintenance != nil:
		// 排空超时后维护门禁已生效，必须完成不可逆进程清理并告知客户端需要重启，不能继续删表。
		finalizeDeleteAllTeardown(c)
		c.Header("Retry-After", "30")
		httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{
			Code:    "DATABASE_MAINTENANCE",
			Message: "等待数据库操作退出超时，服务已进入维护状态，请重启应用后再试",
			Cause:   errors.Join(maintErr, stopErr),
			Data:    gin.H{"restart_required": true},
		})
		return
	case errors.Is(maintErr, db.ErrMaintenanceNotInstalled):
		if stopErr != nil {
			finalizeDeleteAllTeardown(c)
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
				Code:    "INTERNAL_ERROR",
				Message: "删除数据库所有表失败，请重启应用后再试",
				Cause:   stopErr,
				Data:    gin.H{"restart_required": true},
			})
			return
		}
		dropErr := models.BatchDropTable()
		finalizeDeleteAllTeardown(c)
		if dropErr != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
				Code:    "INTERNAL_ERROR",
				Message: "删除数据库所有表失败，请重启应用后再试",
				Cause:   dropErr,
				Data:    gin.H{"restart_required": true},
			})
			return
		}
	default:
		finalizeDeleteAllTeardown(c)
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
			Code:    "INTERNAL_ERROR",
			Message: "删除数据库所有表失败，请重启应用后再试",
			Cause:   errors.Join(maintErr, stopErr),
			Data:    gin.H{"restart_required": true},
		})
		return
	}

	httpapi.Success(c, http.StatusOK, gin.H{"restart_required": true}, "已清空数据库，请重启应用并重新初始化")
}
