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
