package controllers

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"

	"github.com/gin-gonic/gin"
)

func TestSyncTaskResultAndFailurePagination(t *testing.T) {
	db := setupControllerTestDB(t, &models.Sync{})
	failures := make([]realtime.SyncScanFailure, 201)
	for i := range failures {
		failures[i] = realtime.SyncScanFailure{Kind: "directory", Path: fmt.Sprintf("/dir/%d", i), Reason: "read failed"}
	}
	task := &models.Sync{Status: models.SyncStatusIncomplete}
	task.SetScanResult(&realtime.SyncScanResult{FailedFiles: 0, Failures: failures, CleanupStatus: "partial"})
	if err := db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/tasks/:id/result", GetSyncTaskResult)
	router.GET("/tasks/:id/failures", GetSyncTaskFailures)
	get := func(suffix string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", fmt.Sprintf("/tasks/%d/%s", task.ID, suffix), nil))
		return response
	}
	result := get("result")
	if result.Code != 200 || !strings.Contains(result.Body.String(), `"cleanup_status":"partial"`) || strings.Contains(result.Body.String(), "failures") {
		t.Fatal(result.Body.String())
	}
	page := get("failures?offset=200&limit=100")
	var body httpapi.APIResponse[struct {
		Entries  []realtime.SyncScanFailure `json:"entries"`
		Total    int                        `json:"total"`
		Recorded bool                       `json:"recorded"`
	}]
	if err := json.Unmarshal(page.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if page.Code != 200 || body.Data.Total != 201 || !body.Data.Recorded || len(body.Data.Entries) != 1 || body.Data.Entries[0].Path != "/dir/200" {
		t.Fatal(page.Body.String())
	}
	defaultPage := get("failures")
	var defaultBody httpapi.APIResponse[struct {
		Entries  []realtime.SyncScanFailure `json:"entries"`
		Total    int                        `json:"total"`
		Recorded bool                       `json:"recorded"`
	}]
	if err := json.Unmarshal(defaultPage.Body.Bytes(), &defaultBody); err != nil {
		t.Fatal(err)
	}
	if defaultPage.Code != 200 || len(defaultBody.Data.Entries) != 100 || defaultBody.Data.Total != 201 {
		t.Fatalf("default limit=100 pagination = %d len=%d total=%d", defaultPage.Code, len(defaultBody.Data.Entries), defaultBody.Data.Total)
	}
	for _, tc := range []struct {
		query string
		field string
	}{
		{query: "offset=-1", field: "offset"},
		{query: "limit=201", field: "limit"},
		{query: "limit=0", field: "limit"},
	} {
		response := get("failures?" + tc.query)
		var failure httpapi.APIResponse[any]
		if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
			t.Fatal(err)
		}
		if response.Code != 400 || failure.ErrorCode != "INVALID_REQUEST" || len(failure.FieldErrors) != 1 || failure.FieldErrors[0].Field != tc.field {
			t.Fatalf("%s: status=%d body=%s", tc.query, response.Code, response.Body.String())
		}
	}
}
