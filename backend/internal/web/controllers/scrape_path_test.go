package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"

	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/scheduler/directoryops"
)

func TestScrapePathQueriesDistinguishMissingAndStorageFailure(t *testing.T) {
	for _, test := range []struct {
		name, method, path, body string
		storageFailure, corrupt  bool
		wantStatus               int
	}{
		{name: "missing detail", method: http.MethodGet, path: "/paths/999", wantStatus: http.StatusNotFound},
		{name: "missing edit", method: http.MethodPost, path: "/paths", body: `{"id":999}`, wantStatus: http.StatusNotFound},
		{name: "missing delete", method: http.MethodDelete, path: "/paths/999", wantStatus: http.StatusNotFound},
		{name: "missing scan", method: http.MethodPost, path: "/paths/start", body: `{"id":999}`, wantStatus: http.StatusNotFound},
		{name: "missing toggle", method: http.MethodPost, path: "/paths/toggle", body: `{"id":999}`, wantStatus: http.StatusNotFound},
		{name: "detail database failure", method: http.MethodGet, path: "/paths/999", storageFailure: true, wantStatus: http.StatusInternalServerError},
		{name: "list database failure", method: http.MethodGet, path: "/paths", storageFailure: true, wantStatus: http.StatusInternalServerError},
		{name: "detail decode failure", method: http.MethodGet, path: "/paths/999", corrupt: true, wantStatus: http.StatusInternalServerError},
		{name: "list decode failure", method: http.MethodGet, path: "/paths", corrupt: true, wantStatus: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn := setupControllerTestDB(t, &models.ScrapePath{})
			if test.corrupt {
				if err := conn.Create(&models.ScrapePath{BaseModel: models.BaseModel{ID: 999}, VideoExt: "{invalid"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if test.storageFailure {
				if err := conn.Migrator().DropTable(&models.ScrapePath{}); err != nil {
					t.Fatal(err)
				}
			}
			router := gin.New()
			router.GET("/paths", GetScrapePathes)
			router.GET("/paths/:id", GetScrapePath)
			router.POST("/paths", SaveScrapePath)
			router.DELETE("/paths/:id", DeleteScrapePath)
			router.POST("/paths/start", ScanScrapePath)
			router.POST("/paths/toggle", ToggleScrapePathCron)
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.wantStatus || result.Status != response.Code || result.Data != nil {
				t.Fatalf("status=%d response=%s", response.Code, response.Body)
			}
			wantCode := "SCRAPE_PATH_NOT_FOUND"
			if test.storageFailure || test.corrupt {
				wantCode = "INTERNAL_ERROR"
			}
			if result.ErrorCode != wantCode || strings.Contains(result.Message, "no such table") {
				t.Fatalf("failure classification=%+v", result)
			}
		})
	}
}

func TestSaveScrapePathCancellationStopsWaitingWhileServiceOwnsLookup(t *testing.T) {
	handle := setupDirectoryOperations(t)
	account := &models.Account{ID: 11592020, SourceType: models.SourceType115, Token: "fixture"}
	if err := handle.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	previousLogger := helpers.V115Log
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.V115Log = previousLogger })
	executor := v115open.GetGlobalExecutor()
	executor.Start()
	t.Cleanup(executor.Stop)
	client := clients.Get115Client(account)
	entered := make(chan struct{}, 1)
	client.SetTransport(roundTripFunc(func(request *http.Request) (*http.Response, error) {
		entered <- struct{}{}
		<-request.Context().Done()
		return nil, request.Context().Err()
	}))
	t.Cleanup(func() { client.SetTransport(http.DefaultTransport) })
	body := fmt.Sprintf(`{"source_type":"115","account_id":%d,"media_type":"movie","source_path":"/source","source_path_id":"100","scrape_type":%q,"rename_type":%q,"max_threads":1}`, account.ID, models.ScrapeTypeOnly, models.RenameTypeSame)
	router := gin.New()
	router.POST("/paths", SaveScrapePath)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := httptest.NewRequest(http.MethodPost, "/paths", strings.NewReader(body)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); router.ServeHTTP(response, request) }()
	select {
	case <-entered:
	case <-done:
		t.Fatalf("查询未开始，请求已结束：%s", response.Body)
	case <-time.After(5 * time.Second):
		t.Fatal("未开始查询网盘目录")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("取消请求后 HTTP 等待未退出")
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := directoryops.Default.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := handle.Model(&models.ScrapePath{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("停止服务取消网盘查询后不应保存目录：count=%d err=%v", count, err)
	}
}

func TestSaveScrapePathRejectsMissingOrCrossProviderAccount(t *testing.T) {
	handle := setupDirectoryOperations(t)
	acc115 := &models.Account{ID: 11592031, SourceType: models.SourceType115, Token: "tok-115"}
	accBaidu := &models.Account{ID: 11592032, SourceType: models.SourceTypeBaiduPan, Token: "tok-baidu"}
	accOpenList := &models.Account{ID: 11592033, SourceType: models.SourceTypeOpenList, Token: "tok-openlist"}
	for _, acc := range []*models.Account{acc115, accBaidu, accOpenList} {
		if err := handle.Create(acc).Error; err != nil {
			t.Fatal(err)
		}
	}

	previousLogger := helpers.V115Log
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.V115Log = previousLogger })
	executor := v115open.GetGlobalExecutor()
	executor.Start()
	t.Cleanup(executor.Stop)

	var outbound115 int
	for _, acc := range []*models.Account{accBaidu, accOpenList} {
		client := clients.Get115Client(acc)
		client.SetTransport(roundTripFunc(func(request *http.Request) (*http.Response, error) {
			outbound115++
			return nil, fmt.Errorf("unexpected outbound 115 request")
		}))
		t.Cleanup(func() { client.SetTransport(http.DefaultTransport) })
	}

	router := gin.New()
	router.POST("/paths", SaveScrapePath)

	cases := []struct {
		name       string
		sourceType models.SourceType
		accountID  uint
		wantStatus int
		wantCode   string
		wantField  string
	}{
		{name: "115_with_openlist_account", sourceType: models.SourceType115, accountID: accOpenList.ID, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST", wantField: "account_id"},
		{name: "115_with_baidupan_account", sourceType: models.SourceType115, accountID: accBaidu.ID, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST", wantField: "account_id"},
		{name: "baidupan_missing_account", sourceType: models.SourceTypeBaiduPan, accountID: 999999, wantStatus: http.StatusNotFound, wantCode: "ACCOUNT_NOT_FOUND"},
		{name: "openlist_missing_account", sourceType: models.SourceTypeOpenList, accountID: 999999, wantStatus: http.StatusNotFound, wantCode: "ACCOUNT_NOT_FOUND"},
		{name: "baidupan_with_115_account", sourceType: models.SourceTypeBaiduPan, accountID: acc115.ID, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST", wantField: "account_id"},
		{name: "openlist_with_115_account", sourceType: models.SourceTypeOpenList, accountID: acc115.ID, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST", wantField: "account_id"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"source_type":%q,"account_id":%d,"media_type":"movie","source_path":"/source","source_path_id":"100","scrape_type":%q,"rename_type":%q,"max_threads":1}`, string(tc.sourceType), tc.accountID, string(models.ScrapeTypeOnly), string(models.RenameTypeSame))
			req := httptest.NewRequest(http.MethodPost, "/paths", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response failed: %v, body=%s", err, rec.Body.String())
			}
			if rec.Code != tc.wantStatus || resp.Status != tc.wantStatus || resp.ErrorCode != tc.wantCode {
				t.Fatalf("got HTTP %d (%+v), want HTTP %d %s", rec.Code, resp, tc.wantStatus, tc.wantCode)
			}
			if tc.wantField != "" && (len(resp.FieldErrors) != 1 || resp.FieldErrors[0].Field != tc.wantField) {
				t.Fatalf("got field_errors=%+v, want field %q", resp.FieldErrors, tc.wantField)
			}
		})
	}
	if outbound115 != 0 {
		t.Fatalf("expected 0 outbound 115 requests, got %d", outbound115)
	}
	var count int64
	if err := handle.Model(&models.ScrapePath{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("invalid scrape paths should not be persisted: count=%d err=%v", count, err)
	}
}

func TestGetScrapePathesComputesNextRunAtAndAggregatedStats(t *testing.T) {
	conn := setupControllerTestDB(t, &models.ScrapePath{}, &models.ScrapeMediaFile{})

	staleMs := int64(1_600_000_000_000)
	enabledPath := models.ScrapePath{
		SourceType:     models.SourceTypeLocal,
		MediaType:      models.MediaTypeMovie,
		SourcePath:     "/src/movies",
		DestPath:       "/dst/movies",
		EnableCron:     true,
		CronExpression: "0 4 * * *",
		NextCronRunAt:  staleMs,
		VideoExt:       `[".mkv"]`,
	}
	disabledPath := models.ScrapePath{
		SourceType:     models.SourceTypeLocal,
		MediaType:      models.MediaTypeTvShow,
		SourcePath:     "/src/shows",
		DestPath:       "/dst/shows",
		EnableCron:     false,
		CronExpression: "0 4 * * *",
		NextCronRunAt:  staleMs,
		VideoExt:       `[".mkv"]`,
	}
	if err := conn.Create(&enabledPath).Error; err != nil {
		t.Fatalf("创建启用定时刮削目录失败：%v", err)
	}
	if err := conn.Create(&disabledPath).Error; err != nil {
		t.Fatalf("创建禁用定时刮削目录失败：%v", err)
	}

	latestMs := int64(1_760_000_123_000)
	records := []models.ScrapeMediaFile{
		{ScrapePathId: enabledPath.ID, Name: "Film A", Status: models.ScrapeMediaStatusRenamed, ScrapeTime: latestMs - 10_000, RenameTime: latestMs},
		{ScrapePathId: enabledPath.ID, Name: "Film B", Status: models.ScrapeMediaStatusScraped, ScrapeTime: latestMs - 5_000},
		{ScrapePathId: enabledPath.ID, Name: "Film C", Status: models.ScrapeMediaStatusScrapeFailed, ScrapeTime: latestMs - 2_000},
	}
	if err := conn.Create(&records).Error; err != nil {
		t.Fatalf("创建刮削记录失败：%v", err)
	}

	router := gin.New()
	router.GET("/api/scrape/paths", GetScrapePathes)

	before := time.Now()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scrape/paths", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GetScrapePathes 返回 %d，body=%s", rec.Code, rec.Body.String())
	}

	var resp httpapi.APIResponse[[]models.ScrapePath]
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败：%v", err)
	}

	if len(resp.Data) != 2 || resp.Data[0].ID != enabledPath.ID || resp.Data[1].ID != disabledPath.ID {
		t.Fatalf("刮削目录列表未按 id ASC 返回：%+v", resp.Data)
	}

	byID := make(map[uint]models.ScrapePath, len(resp.Data))
	for _, item := range resp.Data {
		byID[item.ID] = item
	}

	sched, err := cron.ParseStandard("0 4 * * *")
	if err != nil {
		t.Fatal(err)
	}
	wantNext := sched.Next(before).UTC().UnixMilli()

	gotEnabled := byID[enabledPath.ID]
	if gotEnabled.NextRunAt < wantNext || gotEnabled.NextRunAt-wantNext > 60_000 {
		t.Fatalf("启用定时的 next_run_at = %d，期望接近 %d（UTC Unix 毫秒）", gotEnabled.NextRunAt, wantNext)
	}
	if gotEnabled.NextCronRunAt != gotEnabled.NextRunAt {
		t.Fatalf("next_cron_run_at (%d) 应同步刷新为 next_run_at (%d)", gotEnabled.NextCronRunAt, gotEnabled.NextRunAt)
	}
	if gotEnabled.LastScrapeAt != latestMs || gotEnabled.ScrapeSuccessCount != 2 || gotEnabled.ScrapeFailedCount != 1 {
		t.Fatalf("启用目录聚合统计异常：last=%d success=%d failed=%d", gotEnabled.LastScrapeAt, gotEnabled.ScrapeSuccessCount, gotEnabled.ScrapeFailedCount)
	}

	gotDisabled := byID[disabledPath.ID]
	if gotDisabled.NextRunAt != 0 || gotDisabled.NextCronRunAt != 0 {
		t.Fatalf("禁用定时应返回 next_run_at=0 且 next_cron_run_at=0，实际 %d/%d", gotDisabled.NextRunAt, gotDisabled.NextCronRunAt)
	}
	if gotDisabled.LastScrapeAt != 0 || gotDisabled.ScrapeSuccessCount != 0 || gotDisabled.ScrapeFailedCount != 0 {
		t.Fatalf("无记录目录应返回 0 统计，实际 last=%d success=%d failed=%d", gotDisabled.LastScrapeAt, gotDisabled.ScrapeSuccessCount, gotDisabled.ScrapeFailedCount)
	}
}
