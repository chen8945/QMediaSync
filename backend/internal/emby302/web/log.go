package web

import (
	"time"

	"qmediasync/internal/helpers"

	"github.com/gin-gonic/gin"
)

func CustomLogger(port string) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		// 处理请求
		c.Next()

		if helpers.AppLogger == nil || c.Request == nil {
			return
		}
		path := ""
		if c.Request.URL != nil {
			path = c.Request.URL.Path
		}

		// 仅记录路由路径，避免把 query 中的 api_key 等凭据写入日志
		helpers.AppLogger.Infof("%d | %v | %s | %s %s | %s %s",
			c.Writer.Status(),
			time.Since(start),
			c.ClientIP(),
			port,
			c.GetString(MatchRouteKey),
			c.Request.Method,
			path,
		)
	}
}
