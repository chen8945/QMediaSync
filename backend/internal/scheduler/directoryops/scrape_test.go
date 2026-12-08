package directoryops

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	v115open "qmediasync/internal/cloud/v115/openapi"
)

func TestScrapeLookupKeepsFailureClassification(t *testing.T) {
	for _, test := range []struct {
		name     string
		err      error
		upstream bool
		code     string
	}{
		{"storage", errors.New("fixture: storage failure"), false, "INTERNAL_ERROR"},
		{"missing", gorm.ErrRecordNotFound, false, "RESOURCE_NOT_FOUND"},
		{"remote", errors.New("fixture: remote failure"), true, "UPSTREAM_ERROR"},
		{"timeout", context.DeadlineExceeded, true, "UPSTREAM_TIMEOUT"},
		{"cancel", context.Canceled, true, "REQUEST_CANCELED"},
		{"credentials", &v115open.OpenAPIError{HTTPStatus: 401}, true, "UPSTREAM_CREDENTIALS_INVALID"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := scrapeLookupFailure(test.err, test.upstream)
			if result.ErrorCode != test.code || result.Message == "" {
				t.Fatalf("错误分类丢失：%+v", result)
			}
		})
	}
}
