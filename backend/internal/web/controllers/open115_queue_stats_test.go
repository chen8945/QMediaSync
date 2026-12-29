package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/cloudkit"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func setupQueueStatsControllerTest(t *testing.T, now ...time.Time) *gin.Engine {
	t.Helper()

	gin.SetMode(gin.TestMode)
	oldAppLogger, oldV115Log := helpers.AppLogger, helpers.V115Log
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		v115open.GetGlobalExecutor().Stop()
		helpers.AppLogger = oldAppLogger
		helpers.V115Log = oldV115Log
	})

	setupControllerTestDB(t, &models.RequestStat{})

	r := gin.New()
	r.GET("/115/queue/stats", GetQueueStats)
	if len(now) == 0 {
		r.GET("/115/stats/daily", GetRequestStatsByDay)
		r.GET("/115/stats/hourly", GetRequestStatsByHour)
	} else {
		r.GET("/115/stats/daily", func(c *gin.Context) { getRequestStats(c, false, now[0]) })
		r.GET("/115/stats/hourly", func(c *gin.Context) { getRequestStats(c, true, now[0]) })
	}
	return r
}

func TestGetQueueStatsReturnsPersistedStatsAfterRestart(t *testing.T) {
	r := setupQueueStatsControllerTest(t)
	nowMs := helpers.NowUnixMilli()
	stats := []models.RequestStat{
		{RequestTime: nowMs - 500, Duration: 100, IsThrottled: false},
		{RequestTime: nowMs - 30_000, Duration: 151, IsThrottled: true},
	}
	if err := db.Db.Create(&stats).Error; err != nil {
		t.Fatalf("创建请求统计失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/115/queue/stats?time_window=3600", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d，期望 200，body=%s", w.Code, w.Body.String())
	}

	var resp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("Status = %d，期望 %d，message=%s", resp.Status, http.StatusOK, resp.Message)
	}
	if got := int64(resp.Data["total_requests"].(float64)); got != 2 {
		t.Fatalf("total_requests = %d，期望 2", got)
	}
	if got := int64(resp.Data["qpm_count"].(float64)); got != 2 {
		t.Fatalf("qpm_count = %d，期望 2", got)
	}
	if got := int64(resp.Data["throttled_count"].(float64)); got != 1 {
		t.Fatalf("throttled_count = %d，期望 1", got)
	}
	if got := resp.Data["avg_response_time_ms"].(float64); math.Abs(got-125.5) > 1e-6 {
		t.Fatalf("avg_response_time_ms = %v，期望 125.5", got)
	}
	if got, ok := resp.Data["last_throttle_time"].(float64); !ok || int64(got) != nowMs-30_000 {
		t.Fatalf("last_throttle_time = %v，期望 %d", resp.Data["last_throttle_time"], nowMs-30_000)
	}
	if got, ok := resp.Data["qps_limit"].(float64); !ok || int(got) < 1 {
		t.Fatalf("qps_limit = %v，期望 >= 1", resp.Data["qps_limit"])
	}
}

func TestGetQueueStatsReturnsRealtimeQPSAndLimit(t *testing.T) {
	r := setupQueueStatsControllerTest(t)

	exec := v115open.NewQueueExecutor(5, 300, 18000)
	exec.Start()
	t.Cleanup(exec.Stop)

	prevExecutor := queueStatsExecutor
	queueStatsExecutor = func() *v115open.QueueExecutor { return exec }
	t.Cleanup(func() { queueStatsExecutor = prevExecutor })

	nowMs := helpers.NowUnixMilli()
	seed := []models.RequestStat{
		{RequestTime: nowMs - 500, Duration: 100, IsThrottled: false},
		{RequestTime: nowMs - 30_000, Duration: 151, IsThrottled: true},
	}
	if err := db.Db.Create(&seed).Error; err != nil {
		t.Fatalf("创建请求统计失败: %v", err)
	}

	ckClient, err := cloudkit.NewClient(cloudkit.ClientConfig{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"state":true,"code":0}`)),
				Request:    req,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("创建测试 cloudkit 客户端失败: %v", err)
	}
	t.Cleanup(func() { _ = ckClient.Close() })

	queryStats := func() map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/115/queue/stats?time_window=3600", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("HTTP status = %d，期望 200，body=%s", w.Code, w.Body.String())
		}
		var resp httpapi.APIResponse[map[string]any]
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
		if resp.Status != http.StatusOK {
			t.Fatalf("Status = %d，期望 %d，message=%s", resp.Status, http.StatusOK, resp.Message)
		}
		return resp.Data
	}

	// 1. 执行器尚未产生实时请求时，即使 DB 存在 500ms 前的记录，qps_count 也应读取实时内存桶为 0；
	// 同时保留 DB 长窗口统计与执行器当前 qps_limit。
	before := queryStats()
	if got := int64(before["qps_count"].(float64)); got != 0 {
		t.Fatalf("初始 qps_count = %d，期望 0", got)
	}
	if got := int(before["qps_limit"].(float64)); got != 5 {
		t.Fatalf("初始 qps_limit = %d，期望 5", got)
	}
	if got := int64(before["total_requests"].(float64)); got != 2 {
		t.Fatalf("total_requests = %d，期望 2", got)
	}
	if got := int64(before["qpm_count"].(float64)); got != 2 {
		t.Fatalf("qpm_count = %d，期望 2", got)
	}
	if got := int64(before["qph_count"].(float64)); got != 2 {
		t.Fatalf("qph_count = %d，期望 2", got)
	}
	if got := int64(before["throttled_count"].(float64)); got != 1 {
		t.Fatalf("throttled_count = %d，期望 1", got)
	}
	if got := before["avg_response_time_ms"].(float64); math.Abs(got-125.5) > 1e-6 {
		t.Fatalf("avg_response_time_ms = %v，期望 125.5", got)
	}
	if got, ok := before["last_throttle_time"].(float64); !ok || int64(got) != nowMs-30_000 {
		t.Fatalf("last_throttle_time = %v，期望 %d", before["last_throttle_time"], nowMs-30_000)
	}

	// 2. DB 与客户端均已就绪后，紧邻发出 2 次轻量入队请求（不写 DB，模拟异步刷库延迟）并立即查询，避免滑窗漂移。
	for range 2 {
		respChan := make(chan *v115open.RequestResponse, 1)
		exec.EnqueueRequest(&v115open.QueuedRequest{
			URL:             v115open.OPEN_BASE_URL + "/open/user/info",
			Method:          http.MethodGet,
			Client:          ckClient,
			BypassRateLimit: true,
			ResponseChan:    respChan,
			CreatedAt:       time.Now(),
			Ctx:             t.Context(),
		})
		select {
		case resp := <-respChan:
			if resp == nil || resp.Error != nil {
				t.Fatalf("队列请求执行失败: %+v", resp)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("等待队列请求响应超时")
		}
	}

	after := queryStats()
	if got := int64(after["qps_count"].(float64)); got != 2 {
		t.Fatalf("实时 qps_count = %d，期望 2", got)
	}
	if got := int(after["qps_limit"].(float64)); got != 5 {
		t.Fatalf("qps_limit = %d，期望 5", got)
	}
	if got := int64(after["total_requests"].(float64)); got != 2 || int64(after["qpm_count"].(float64)) != 2 || int64(after["qph_count"].(float64)) != 2 {
		t.Fatalf("DB 长窗口统计意外变化: total=%v qpm=%v qph=%v", after["total_requests"], after["qpm_count"], after["qph_count"])
	}

	// 3. 热更新限速后，qps_limit 同步反映新配置。
	exec.SetRateLimitConfig(7, 420, 25200)
	updated := queryStats()
	if got := int(updated["qps_limit"].(float64)); got != 7 {
		t.Fatalf("更新后 qps_limit = %d，期望 7", got)
	}
}

func TestGetQueueStatsLastThrottleTimeNilWhenEmpty(t *testing.T) {
	r := setupQueueStatsControllerTest(t)

	req := httptest.NewRequest(http.MethodGet, "/115/queue/stats?time_window=3600", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d，期望 200，body=%s", w.Code, w.Body.String())
	}

	var resp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	val, exists := resp.Data["last_throttle_time"]
	if !exists || val != nil {
		t.Fatalf("无限流记录时 last_throttle_time 应为 null，实际 exists=%v val=%v", exists, val)
	}
}

func TestGetQueueStatsReturnsTotalWaitTimeWhenThrottled(t *testing.T) {
	r := setupQueueStatsControllerTest(t)
	v115open.GetGlobalExecutor().SetThrottledForTesting(true)
	t.Cleanup(func() {
		v115open.GetGlobalExecutor().SetThrottledForTesting(false)
	})

	req := httptest.NewRequest(http.MethodGet, "/115/queue/stats?time_window=3600", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d，期望 200，body=%s", w.Code, w.Body.String())
	}

	var resp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("Status = %d，期望 %d，message=%s", resp.Status, http.StatusOK, resp.Message)
	}
	if got := resp.Data["is_throttled"].(bool); !got {
		t.Fatal("is_throttled = false，期望 true")
	}
	if got := resp.Data["throttle_wait_time"].(string); got != helpers.FormatDurationMs(time.Minute.Milliseconds()) {
		t.Fatalf("throttle_wait_time = %q，期望 %q", got, helpers.FormatDurationMs(time.Minute.Milliseconds()))
	}
	if got := resp.Data["throttled_elapsed_time"].(string); got == "" || strings.ContainsAny(got, "µn") {
		t.Fatalf("throttled_elapsed_time = %q，期望可读毫秒/秒中文格式", got)
	}
	if got := resp.Data["throttled_remaining_time"].(string); got == "" || strings.ContainsAny(got, "µn") {
		t.Fatalf("throttled_remaining_time = %q，期望可读毫秒/秒中文格式", got)
	}
}

func setupUploadQueueControllerTest(t *testing.T) *gin.Engine {
	t.Helper()

	gin.SetMode(gin.TestMode)
	oldAppLogger, oldV115Log := helpers.AppLogger, helpers.V115Log
	t.Cleanup(func() {
		helpers.AppLogger = oldAppLogger
		helpers.V115Log = oldV115Log
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	setupControllerTestDB(t, &models.DbUploadTask{}, &models.UploadSession{})

	r := gin.New()
	r.GET("/upload/queue", UploadList)
	return r
}

func TestUploadListIncludesResumeProgressFields(t *testing.T) {
	r := setupUploadQueueControllerTest(t)
	task := &models.DbUploadTask{
		Source:        models.UploadSourceDirectoryMonitor,
		SourceType:    models.SourceType115,
		Status:        models.UploadStatusUploading,
		LocalFullPath: "/watch/movie.mkv",
		FileName:      "movie.mkv",
		FileSize:      100,
		UploadedBytes: 40,
		UploadResult:  models.UploadResultUnknown,
		ResumeState:   models.UploadResumeStateResumedSession,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	session := &models.UploadSession{
		UploadTaskId:  task.ID,
		Status:        models.UploadSessionStatusMultipart,
		ResumeState:   models.UploadResumeStateResumedSession,
		UploadId:      "upload-1",
		PartSize:      20,
		TotalParts:    5,
		UploadedBytes: 40,
		UploadedParts: 2,
	}
	if err := session.Save(); err != nil {
		t.Fatalf("保存上传会话失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/upload/queue?status=-1&page=1&page_size=10", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d，期望 200，body=%s", w.Code, w.Body.String())
	}

	var resp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	list := resp.Data["list"].([]any)
	if len(list) != 1 {
		t.Fatalf("上传队列数量 = %d，期望 1", len(list))
	}
	item := list[0].(map[string]any)
	if item["upload_phase"] != "multipart_uploading" {
		t.Fatalf("upload_phase = %v，期望 multipart_uploading", item["upload_phase"])
	}
	if item["total_parts"] != float64(5) || item["uploaded_parts"] != float64(2) {
		t.Fatalf("分片进度 = %v/%v，期望 2/5", item["uploaded_parts"], item["total_parts"])
	}
	if item["progress_percent"] != float64(40) {
		t.Fatalf("progress_percent = %v，期望 40", item["progress_percent"])
	}
}

func TestRequestStatsDoesNotReturnSuccessAfterCountFailure(t *testing.T) {
	for _, tc := range []struct {
		name           string
		handler        gin.HandlerFunc
		failCountQuery int
	}{
		{name: "daily total", handler: GetRequestStatsByDay, failCountQuery: 1},
		{name: "daily throttled", handler: GetRequestStatsByDay, failCountQuery: 2},
		{name: "hourly total", handler: GetRequestStatsByHour, failCountQuery: 1},
		{name: "hourly throttled", handler: GetRequestStatsByHour, failCountQuery: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupQueueStatsControllerTest(t)
			countQueries := 0
			const callback = "test:request_stats_count_failure"
			if err := db.Db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				countQueries++
				if countQueries == tc.failCountQuery {
					tx.AddError(errors.New("count query database diagnostic"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(callback) })
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/115/stats?start_date=2026-11-01&end_date=2026-11-02", nil)
			tc.handler(c)
			response := decodeAPIMessage(t, w.Body)
			if w.Code != http.StatusInternalServerError || response.Status != w.Code || response.ErrorCode != "INTERNAL_ERROR" || response.Data != nil {
				t.Fatalf("计数查询失败仍返回了成功统计: HTTP=%d response=%+v", w.Code, response)
			}
		})
	}
}

func TestRequestStatsByDayAndHourMillisHalfOpenAndDST(t *testing.T) {
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("加载 America/New_York 时区失败: %v", err)
	}
	r := setupQueueStatsControllerTest(t, time.Now().In(nyLoc))

	// 2026-03-08 为 America/New_York 春季 DST 跳表日（23 小时），2026-11-01 为秋季回退日（25 小时）。
	springStart := time.Date(2026, 3, 8, 0, 0, 0, 0, nyLoc)
	springLateNight := time.Date(2026, 3, 8, 23, 30, 0, 0, nyLoc) // 距离 springStart 22.5h，UTC 已是 2026-03-09
	springNextDay := time.Date(2026, 3, 9, 0, 0, 0, 0, nyLoc)
	springEndExclusive := time.Date(2026, 3, 10, 0, 0, 0, 0, nyLoc)

	fallStart := time.Date(2026, 11, 1, 0, 0, 0, 0, nyLoc)
	fallLateNight := time.Date(2026, 11, 1, 23, 45, 0, 0, nyLoc) // 距离 fallStart 24h45m
	fallEndExclusive := time.Date(2026, 11, 2, 0, 0, 0, 0, nyLoc)

	seed := []models.RequestStat{
		{RequestTime: springStart.UnixMilli() - 1, Duration: 999, IsThrottled: true},
		{RequestTime: springStart.UnixMilli(), Duration: 100, IsThrottled: false},
		{RequestTime: springLateNight.UnixMilli(), Duration: 103, IsThrottled: true},
		{RequestTime: springNextDay.UnixMilli(), Duration: 200, IsThrottled: false},
		{RequestTime: springEndExclusive.UnixMilli(), Duration: 888, IsThrottled: true},
		{RequestTime: fallStart.UnixMilli() - 1, Duration: 777, IsThrottled: false},
		{RequestTime: fallLateNight.UnixMilli(), Duration: 150, IsThrottled: false},
		{RequestTime: fallEndExclusive.UnixMilli(), Duration: 666, IsThrottled: false},
	}
	if err := db.Db.Create(&seed).Error; err != nil {
		t.Fatalf("创建 DST 测试请求统计失败: %v", err)
	}

	// 1. 春季 23 小时 DST 跨日按天查询（毫秒半开区间 + float64 均耗时）
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/115/stats/daily?start_date=2026-03-08&end_date=2026-03-09", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("daily HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var dailyResp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &dailyResp); err != nil {
		t.Fatal(err)
	}
	if got := int64(dailyResp.Data["total_requests"].(float64)); got != 3 {
		t.Fatalf("daily total_requests = %d, want 3 (body=%s)", got, w.Body.String())
	}
	if got := int64(dailyResp.Data["total_throttled"].(float64)); got != 1 {
		t.Fatalf("daily total_throttled = %d, want 1", got)
	}
	if got := int(dailyResp.Data["query_time_range_days"].(float64)); got != 1 {
		t.Fatalf("daily query_time_range_days = %d, want 1", got)
	}
	dailyRows := dailyResp.Data["daily_stats"].([]any)
	if len(dailyRows) != 2 {
		t.Fatalf("len(daily_stats) = %d, want 2: %s", len(dailyRows), w.Body.String())
	}
	day1 := dailyRows[0].(map[string]any)
	if day1["date"] != "2026-03-08" || int64(day1["total_requests"].(float64)) != 2 || math.Abs(day1["avg_duration"].(float64)-101.5) > 1e-6 {
		t.Fatalf("2026-03-08 row mismatch: %+v", day1)
	}
	day2 := dailyRows[1].(map[string]any)
	if day2["date"] != "2026-03-09" || int64(day2["total_requests"].(float64)) != 1 || math.Abs(day2["avg_duration"].(float64)-200.0) > 1e-6 {
		t.Fatalf("2026-03-09 row mismatch: %+v", day2)
	}

	// 2. 春季 DST 跨日按小时查询（毫秒 hour_ts 桶 + float64 avg_duration）
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/115/stats/hourly?start_date=2026-03-08&end_date=2026-03-09", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("hourly HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var hourlyResp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &hourlyResp); err != nil {
		t.Fatal(err)
	}
	if got := int64(hourlyResp.Data["total_requests"].(float64)); got != 3 {
		t.Fatalf("hourly total_requests = %d, want 3", got)
	}
	hourlyRows := hourlyResp.Data["hourly_stats"].([]any)
	if len(hourlyRows) != 3 {
		t.Fatalf("len(hourly_stats) = %d, want 3: %s", len(hourlyRows), w.Body.String())
	}
	firstHour := hourlyRows[0].(map[string]any)
	if got := int64(firstHour["hour_ts"].(float64)); got != springStart.UnixMilli() {
		t.Fatalf("hour_ts = %d, want %d", got, springStart.UnixMilli())
	}

	// 3. 秋季 25 小时 DST 单日查询，确保第 25 小时内请求被纳入当天且次日 00:00:00.000 被半开区间排除。
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/115/stats/daily?start_date=2026-11-01&end_date=2026-11-01", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("fall DST daily HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var fallResp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &fallResp); err != nil {
		t.Fatal(err)
	}
	if got := int64(fallResp.Data["total_requests"].(float64)); got != 1 {
		t.Fatalf("fall DST total_requests = %d, want 1 (body=%s)", got, w.Body.String())
	}
	fallRows := fallResp.Data["daily_stats"].([]any)
	if len(fallRows) != 1 || fallRows[0].(map[string]any)["date"] != "2026-11-01" {
		t.Fatalf("fall DST daily_stats mismatch: %+v", fallRows)
	}
}

func TestGetRequestStatsByDaySevenDayRange(t *testing.T) {
	base := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	r := setupQueueStatsControllerTest(t, base)
	seed := []models.RequestStat{
		{RequestTime: base.AddDate(0, 0, -6).UnixMilli(), Duration: 100, IsThrottled: false},
		{RequestTime: base.AddDate(0, 0, -3).UnixMilli(), Duration: 200, IsThrottled: true},
		{RequestTime: base.UnixMilli(), Duration: 300, IsThrottled: false},
	}
	if err := db.Db.Create(&seed).Error; err != nil {
		t.Fatalf("写入 7 天统计数据失败：%v", err)
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/115/stats/daily?start_date=2026-06-04&end_date=2026-06-10", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("7 天日统计返回 %d，body=%s", w.Code, w.Body.String())
	}

	var resp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败：%v", err)
	}
	if got := int64(resp.Data["total_requests"].(float64)); got != 3 {
		t.Fatalf("total_requests = %d，期望 3", got)
	}
	if got := int64(resp.Data["total_throttled"].(float64)); got != 1 {
		t.Fatalf("total_throttled = %d，期望 1", got)
	}
	if rows := resp.Data["daily_stats"].([]any); len(rows) != 3 {
		t.Fatalf("len(daily_stats) = %d，期望 3：%s", len(rows), w.Body.String())
	}
}

func TestRequestStatsSevenDayRangeAtMidnightDST(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	for _, window := range []struct {
		name                string
		today, first, total int
	}{
		{"窗口内跳时", 7, 1, 3},
		{"首日跳时", 12, 6, 2},
	} {
		t.Run(window.name, func(t *testing.T) {
			now := time.Date(2026, 9, window.today, 12, 0, 0, 0, loc)
			r := setupQueueStatsControllerTest(t, now)
			// 04:00Z 跳过当地 9 月 6 日零点，直接进入 01:00。
			transition := time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC)
			seed := []models.RequestStat{
				{RequestTime: transition.UnixMilli() - 1, Duration: 50},
				{RequestTime: transition.UnixMilli(), Duration: 100},
				{RequestTime: transition.UnixMilli() + 1, Duration: 150},
			}
			if err := db.Db.Create(&seed).Error; err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/115/stats/daily?range=7d", nil))
			var result httpapi.APIResponse[struct {
				Total int `json:"total_requests"`
				Days  []struct {
					Date  string `json:"date"`
					Count int    `json:"total_requests"`
				} `json:"daily_stats"`
			}]
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || result.Data.Total != window.total || len(result.Data.Days) != 7 {
				t.Fatalf("统计结果与预期不符：%s", w.Body.String())
			}
			var sum int
			for i, bucket := range result.Data.Days {
				wanted := time.Date(2026, 9, window.first+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
				if bucket.Date != wanted || (wanted == "2026-09-06" && bucket.Count != 2) {
					t.Fatalf("分组 %s 与预期不符：%+v", wanted, bucket)
				}
				sum += bucket.Count
			}
			if sum != result.Data.Total {
				t.Fatalf("分组合计 = %d，汇总 = %d", sum, result.Data.Total)
			}
		})
	}
}

func TestRequestStatsHourlyBucketsUseServerWallTime(t *testing.T) {
	loc := time.FixedZone("UTC+05:30", 5*3600+30*60)
	now := time.Date(2026, 12, 1, 0, 43, 0, 0, loc)
	r := setupQueueStatsControllerTest(t, now)
	if err := db.Db.Create(&models.RequestStat{RequestTime: now.Add(-time.Minute).UnixMilli()}).Error; err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/115/stats/hourly?range=24h", nil))
	var result httpapi.APIResponse[struct {
		Hours []struct {
			HourTS int64  `json:"hour_ts"`
			Local  string `json:"hour_local"`
		} `json:"hourly_stats"`
	}]
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || len(result.Data.Hours) != 24 {
		t.Fatalf("24 小时范围与预期不符：%s", w.Body.String())
	}
	last := result.Data.Hours[23]
	if last.HourTS != time.Date(2026, 11, 30, 19, 0, 0, 0, time.UTC).UnixMilli() || last.Local != "2026-12-01T00:30:00+05:30" {
		t.Fatalf("最后一组的时区边界与预期不符：%+v", last)
	}
}

func TestRequestStatsStopsWaitingWhenRequestCanceled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
	}{
		{name: "daily 7d", target: "/115/stats/daily?range=7d"},
		{name: "hourly 24h", target: "/115/stats/hourly?range=24h"},
		{name: "daily explicit", target: "/115/stats/daily?start_date=2026-11-01&end_date=2026-11-02"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setupQueueStatsControllerTest(t)
			sqlDB, err := db.Db.DB()
			if err != nil {
				t.Fatalf("获取底层 sql.DB 失败：%v", err)
			}
			sqlDB.SetMaxOpenConns(1)
			sqlDB.SetMaxIdleConns(1)

			conn, err := sqlDB.Conn(t.Context())
			if err != nil {
				t.Fatalf("占用唯一 SQLite 连接失败：%v", err)
			}
			released := false
			t.Cleanup(func() {
				if !released {
					_ = conn.Close()
				}
			})

			beforeWait := sqlDB.Stats().WaitCount
			reqCtx, cancel := context.WithCancel(t.Context())
			defer cancel()

			req := httptest.NewRequest(http.MethodGet, tc.target, nil).WithContext(reqCtx)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				r.ServeHTTP(w, req)
			}()

			deadline := time.Now().Add(2 * time.Second)
			for sqlDB.Stats().WaitCount == beforeWait {
				if time.Now().After(deadline) {
					t.Fatal("请求未进入 SQLite 单连接等待队列")
				}
				time.Sleep(time.Millisecond)
			}

			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("请求取消后未在连接释放前退出等待")
			}

			released = true
			if err := conn.Close(); err != nil {
				t.Fatalf("释放占用连接失败：%v", err)
			}
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("取消后的 HTTP 状态 = %d，期望 500，body=%s", w.Code, w.Body.String())
			}
		})
	}
}
