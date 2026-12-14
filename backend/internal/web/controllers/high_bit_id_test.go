package controllers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestHighBitUintIDRejectedWithInvalidRequestAcrossControllers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupControllerTestDB(
		t,
		&models.Account{},
		&models.SyncPath{},
		&models.ScrapePath{},
		&models.SyncPathScrapePath{},
		&models.ScrapeStrmPath{},
		&models.MovieCategory{},
		&models.TvShowCategory{},
		&models.DirectoryUploadRule{},
		&models.StrmGenerationTask{},
		&models.NotificationChannel{},
		&models.TelegramChannelConfig{},
	)

	router := gin.New()
	router.GET("/api/directory-uploads", ListDirectoryUploads)
	router.GET("/api/directory-uploads/:id", GetDirectoryUpload)
	router.POST("/api/directory-uploads/sync-paths/:sync_path_id/scan", ScanDirectoryUploadSyncPathRules)
	router.GET("/api/strm/tasks", ListStrmTasks)
	router.GET("/api/strm/tasks/:id", GetStrmTaskDetail)
	router.POST("/api/strm/tasks/:id/cancel", CancelStrmTask)
	router.PUT("/api/sync/paths/:id/aggregate", UpdateSyncPathAggregate)
	router.POST("/api/sync/path/scrape-paths", SaveRelScrapePath)
	router.POST("/api/scrape/sync-paths", SaveScrapeStrmPath)
	router.POST("/api/scrape/movie-categories", SaveMovieCategory)
	router.POST("/api/scrape/tvshow-categories", SaveTvshowCategory)
	router.POST("/api/scrape/paths", SaveScrapePath)
	router.DELETE("/api/scrape/records", DeleteScrapeMediaFile)
	router.PUT("/api/setting/notification/channels/status", UpdateChannelStatus)
	router.PUT("/api/setting/notification/channels/telegram", UpdateTelegramChannel)

	const highBitID = "9223372036854775808"

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{
			name:   "path_param_directory_upload_id",
			method: http.MethodGet,
			path:   "/api/directory-uploads/" + highBitID,
		},
		{
			name:   "path_param_directory_upload_sync_path_id",
			method: http.MethodPost,
			path:   "/api/directory-uploads/sync-paths/" + highBitID + "/scan",
		},
		{
			name:   "path_param_strm_task_detail",
			method: http.MethodGet,
			path:   "/api/strm/tasks/" + highBitID,
		},
		{
			name:   "path_param_strm_task_cancel",
			method: http.MethodPost,
			path:   "/api/strm/tasks/" + highBitID + "/cancel",
		},
		{
			name:   "path_param_sync_config_aggregate",
			method: http.MethodPut,
			path:   "/api/sync/paths/" + highBitID + "/aggregate",
			body:   `{"sync_path":{"source_type":"local","base_cid":"/src","local_path":"/strm","remote_path":"/src"}}`,
		},
		{
			name:   "query_param_strm_results_sync_path_id",
			method: http.MethodGet,
			path:   "/api/strm/tasks?sync_path_id=" + highBitID,
		},
		{
			name:   "query_param_directory_uploads_sync_path_id",
			method: http.MethodGet,
			path:   "/api/directory-uploads?sync_path_id=" + highBitID,
		},
		{
			name:   "query_param_delete_scrape_records_csv",
			method: http.MethodDelete,
			path:   "/api/scrape/records?ids=" + highBitID,
		},
		{
			name:   "json_optional_id_movie_category",
			method: http.MethodPost,
			path:   "/api/scrape/movie-categories",
			body:   `{"id":` + highBitID + `,"name":"test"}`,
		},
		{
			name:   "json_optional_id_tvshow_category",
			method: http.MethodPost,
			path:   "/api/scrape/tvshow-categories",
			body:   `{"id":` + highBitID + `,"name":"test"}`,
		},
		{
			name:   "json_batch_id_save_rel_scrape_path",
			method: http.MethodPost,
			path:   "/api/sync/path/scrape-paths",
			body:   `{"sync_path_id":1,"scrape_path_ids":[` + highBitID + `]}`,
		},
		{
			name:   "json_batch_id_save_scrape_strm_path",
			method: http.MethodPost,
			path:   "/api/scrape/sync-paths",
			body:   `{"scrape_path_id":1,"sync_path_ids":[` + highBitID + `]}`,
		},
		{
			name:   "json_optional_id_save_scrape_path",
			method: http.MethodPost,
			path:   "/api/scrape/paths",
			body:   `{"id":` + highBitID + `,"source_type":"local","media_type":"movie","scrape_type":"only_scrape","rename_type":"same","source_path":"/movies","max_threads":1}`,
		},
		{
			name:   "json_nested_rule_id_sync_config_aggregate",
			method: http.MethodPut,
			path:   "/api/sync/paths/1/aggregate",
			body:   `{"sync_path":{"source_type":"local","base_cid":"/src","local_path":"/strm","remote_path":"/src"},"directory_upload":{"enabled":true,"rules":[{"id":` + highBitID + `,"monitor_path":"/in","remote_root_path":"/out"}]}}`,
		},
		{
			name:   "json_notification_channel_status",
			method: http.MethodPut,
			path:   "/api/setting/notification/channels/status",
			body:   `{"channel_id":` + highBitID + `,"is_enabled":true}`,
		},
		{
			name:   "json_notification_telegram_update",
			method: http.MethodPut,
			path:   "/api/setting/notification/channels/telegram",
			body:   `{"channel_id":` + highBitID + `,"channel_name":"tg"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bodyReader *bytes.Reader
			if tc.body != "" {
				bodyReader = bytes.NewReader([]byte(tc.body))
			} else {
				bodyReader = bytes.NewReader(nil)
			}
			req := httptest.NewRequest(tc.method, tc.path, bodyReader)
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, want 400, body = %s", tc.name, w.Code, w.Body.String())
			}
			var payload struct {
				ErrorCode string `json:"error_code"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatalf("%s: unmarshal response failed: %v body=%s", tc.name, err, w.Body.String())
			}
			if payload.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("%s: error_code = %q, want INVALID_REQUEST, body = %s", tc.name, payload.ErrorCode, w.Body.String())
			}
		})
	}

	// 验证 movie_categories / tv_show_categories 未被写入负 ID 脏行。
	var movieCount, tvCount int64
	if err := db.Db.Model(&models.MovieCategory{}).Count(&movieCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.TvShowCategory{}).Count(&tvCount).Error; err != nil {
		t.Fatal(err)
	}
	if movieCount != 0 || tvCount != 0 {
		t.Fatalf("high-bit ID leaked rows into category tables: movie=%d tv=%d", movieCount, tvCount)
	}

	// 回归确认：GET /api/strm/tasks/0?request_id=... 仍允许 id=0 搭配 request_id 查询。
	task := models.StrmGenerationTask{
		SyncPathId: 1,
		Source:     models.StrmGenerationSourceWebhook,
		TaskType:   models.StrmGenerationTaskTypeFile,
		RequestId:  "req-zero-id-lookup",
		Status:     models.StrmGenerationStatusCompleted,
	}
	if err := db.Db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	zeroReq := httptest.NewRequest(http.MethodGet, "/api/strm/tasks/0?request_id=req-zero-id-lookup", nil)
	zeroRec := httptest.NewRecorder()
	router.ServeHTTP(zeroRec, zeroReq)
	if zeroRec.Code != http.StatusOK {
		t.Fatalf("GET /api/strm/tasks/0?request_id=... status = %d, want 200, body = %s", zeroRec.Code, zeroRec.Body.String())
	}
}
