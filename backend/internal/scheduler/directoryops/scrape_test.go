package directoryops

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	scrapeconfig "qmediasync/internal/scrape/config"
	"qmediasync/internal/validation"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestScrapeLookupKeepsFailureClassification(t *testing.T) {
	for _, test := range []struct {
		name     string
		err      error
		upstream bool
		code     string
	}{
		{"storage", errors.New("fixture: storage failure"), false, "INTERNAL_ERROR"},
		{"missing_account", gorm.ErrRecordNotFound, false, "ACCOUNT_NOT_FOUND"},
		{"missing_remote_dir", gorm.ErrRecordNotFound, true, "RESOURCE_NOT_FOUND"},
		{"invalid_account_type", validation.New("account_id", "账号类型与刮削源类型不一致"), false, "INVALID_REQUEST"},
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

func TestPrepareScrapePathEnforcesAccountExistenceAndSourceType(t *testing.T) {
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	connection.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = connection.Close() })
	if err := database.AutoMigrate(&models.Account{}, &models.ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldLogger := db.Db, helpers.V115Log
	db.Db = database
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { db.Db, helpers.V115Log = oldDB, oldLogger })
	executor := v115open.GetGlobalExecutor()
	executor.Start()
	t.Cleanup(executor.Stop)

	acc115 := &models.Account{ID: 88001, SourceType: models.SourceType115, Token: "tok-115"}
	accBaidu := &models.Account{ID: 88002, SourceType: models.SourceTypeBaiduPan, Token: "tok-baidu"}
	accOpenList := &models.Account{ID: 88003, SourceType: models.SourceTypeOpenList, Token: "tok-openlist"}
	for _, acc := range []*models.Account{acc115, accBaidu, accOpenList} {
		if err := database.Create(acc).Error; err != nil {
			t.Fatal(err)
		}
	}

	var outbound115 atomic.Int32
	for _, acc := range []*models.Account{accBaidu, accOpenList} {
		client := clients.Get115Client(acc)
		client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			outbound115.Add(1)
			return nil, errors.New("unexpected outbound 115 request")
		}))
		t.Cleanup(func() { client.SetTransport(http.DefaultTransport) })
	}

	t.Run("115_with_openlist_or_baidupan_account_rejected_without_outbound", func(t *testing.T) {
		for _, wrongID := range []uint{accOpenList.ID, accBaidu.ID} {
			cmd := scrapeconfig.SaveCommand{
				SourceType:   models.SourceType115,
				AccountID:    wrongID,
				MediaType:    models.MediaTypeMovie,
				SourcePath:   "/movies",
				SourcePathID: "100",
				ScrapeType:   models.ScrapeTypeOnly,
				RenameType:   models.RenameTypeSame,
				MaxThreads:   1,
			}
			_, acc, err := prepareScrapePath(t.Context(), cmd)
			if err == nil {
				t.Fatalf("account_id=%d 应被拒绝", wrongID)
			}
			res := scrapeLookupFailure(err, acc != nil)
			if res.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("account_id=%d error_code=%q, want INVALID_REQUEST (err=%v)", wrongID, res.ErrorCode, err)
			}
		}
		if outbound115.Load() != 0 {
			t.Fatalf("cross-provider account triggered %d outbound 115 requests", outbound115.Load())
		}
	})

	for _, sourceType := range []models.SourceType{models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
		t.Run(string(sourceType)+"_missing_account", func(t *testing.T) {
			cmd := scrapeconfig.SaveCommand{
				SourceType: sourceType,
				AccountID:  99999,
				MediaType:  models.MediaTypeMovie,
				SourcePath: "/movies",
				ScrapeType: models.ScrapeTypeOnly,
				RenameType: models.RenameTypeSame,
				MaxThreads: 1,
			}
			_, acc, err := prepareScrapePath(t.Context(), cmd)
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("missing account err=%v, want gorm.ErrRecordNotFound", err)
			}
			res := scrapeLookupFailure(err, acc != nil)
			if res.ErrorCode != "ACCOUNT_NOT_FOUND" {
				t.Fatalf("missing account error_code=%q, want ACCOUNT_NOT_FOUND", res.ErrorCode)
			}
		})

		t.Run(string(sourceType)+"_with_115_account", func(t *testing.T) {
			cmd := scrapeconfig.SaveCommand{
				SourceType: sourceType,
				AccountID:  acc115.ID,
				MediaType:  models.MediaTypeMovie,
				SourcePath: "/movies",
				ScrapeType: models.ScrapeTypeOnly,
				RenameType: models.RenameTypeSame,
				MaxThreads: 1,
			}
			_, acc, err := prepareScrapePath(t.Context(), cmd)
			if err == nil {
				t.Fatal("mismatched 115 account should fail")
			}
			res := scrapeLookupFailure(err, acc != nil)
			if res.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("mismatched account error_code=%q, want INVALID_REQUEST (err=%v)", res.ErrorCode, err)
			}
		})
	}
}
