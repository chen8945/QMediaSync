//go:build integration

package emby

import (
	"fmt"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func setupStrmRefreshPostgresTestDB(t *testing.T) (*models.Account, *models.SyncPath) {
	t.Helper()
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN")
	}
	conn, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	schema := fmt.Sprintf("qms_c1_retry_%d", time.Now().UnixNano())
	if err := conn.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Exec("DROP SCHEMA " + schema + " CASCADE"); sqlDB.Close() })
	if err := conn.Exec("SET search_path TO " + schema).Error; err != nil {
		t.Fatal(err)
	}
	account, sp := setupStrmRefreshTestDB(t)
	db.Db = conn
	if err := conn.AutoMigrate(&models.Account{}, &models.SyncPath{}, &models.Sync{}, &models.SyncFile{}, &models.StrmGenerationTask{}, &models.Settings{}, &models.DbUploadTask{}, &models.EmbyIndexState{}); err != nil {
		t.Fatal(err)
	}
	if err := migration.EnsureSyncFileLookupIndexes(conn); err != nil {
		t.Fatal(err)
	}
	sp.ID = 0
	for _, row := range []any{account, sp, configsettings.SettingsGlobal} {
		if err := conn.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	return account, sp
}

func TestStrmRefreshRetryHealthyEndpointPostgres(t *testing.T) {
	for _, stage := range []string{"generate", "finalizing", "parent"} {
		for _, healthy := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
			for _, targetType := range []models.EmbyRefreshTargetType{models.EmbyRefreshTargetTypeLibrary, models.EmbyRefreshTargetTypeItem} {
				t.Run(stage+"/"+string(healthy)+"/"+string(targetType), func(t *testing.T) {
					account, sp := setupStrmRefreshPostgresTestDB(t)
					testStrmRefreshRetryHealthyEndpoint(t, account, sp, stage, healthy, targetType)
				})
			}
		}
	}
}

func TestStrmRefreshRecoveryPostgres(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		account, sp := setupStrmRefreshPostgresTestDB(t)
		if err := db.Db.AutoMigrate(&models.MediaServerConfig{}); err != nil {
			t.Fatal(err)
		}
		testLegacyStrmParentRefreshFinalizesForEmby(t, account, sp)
	})
	for _, stage := range []string{"resolve", "submit", "batch-submit"} {
		t.Run(stage, func(t *testing.T) {
			account, sp := setupStrmRefreshPostgresTestDB(t)
			testStrmRefreshFailureForSource(t, account, sp, stage, models.StrmGenerationSourceWebhook, models.MediaServerEmby)
		})
	}
}

func TestOrdinaryStrmRefreshRecoveryPostgres(t *testing.T) {
	for _, source := range []models.StrmGenerationSource{models.StrmGenerationSourceUploadCompleted, models.StrmGenerationSourceRemoteExists} {
		for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
			for _, stage := range []string{"resolve", "submit", "local-offline"} {
				t.Run(string(source)+"/"+string(kind)+"/"+stage, func(t *testing.T) {
					account, sp := setupStrmRefreshPostgresTestDB(t)
					testStrmRefreshFailureForSource(t, account, sp, stage, source, kind)
				})
			}
		}
	}
}
