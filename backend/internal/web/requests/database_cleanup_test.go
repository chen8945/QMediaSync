package requests

import (
	"encoding/json"
	"errors"
	"testing"

	"qmediasync/internal/validation"
)

func TestDatabaseCleanupRequestValidateRejectsAllFalse(t *testing.T) {
	var req DatabaseCleanupRequest
	err := req.Validate()
	if err == nil {
		t.Fatal("6 个清理项全为 false 时应返回校验错误")
	}
	if _, ok := errors.AsType[validation.Error](err); !ok {
		t.Fatalf("期望 validation.Error，实际 = %T (%v)", err, err)
	}
}

func TestDatabaseCleanupRequestValidateAcceptsAnySingleOptionAndJSONFields(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"sync_and_transfer", `{"clean_sync_and_transfer":true}`},
		{"media_server_history", `{"clean_media_server_history":true}`},
		{"sessions_and_temp", `{"clean_sessions_and_temp":true}`},
		{"scrape_records", `{"clean_scrape_records":true}`},
		{"failed_backups", `{"clean_failed_backups":true}`},
		{"compact_database", `{"compact_database":true}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var req DatabaseCleanupRequest
			if err := json.Unmarshal([]byte(tc.body), &req); err != nil {
				t.Fatalf("反序列化 JSON 失败: %v", err)
			}
			if err := req.Validate(); err != nil {
				t.Fatalf("单项勾选 %s 应通过校验，实际错误 = %v", tc.name, err)
			}
		})
	}
}
