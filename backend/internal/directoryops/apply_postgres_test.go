//go:build integration

package directoryops

import (
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestDirectoryApplicationsPostgres(t *testing.T) {
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN for an isolated PostgreSQL database")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Host == "" {
		t.Fatal("QMS_TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer adminSQL.Close()
	schema := fmt.Sprintf("qms_directoryops_%d", time.Now().UnixNano())
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	database, err := gorm.Open(postgres.Open(parsed.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	connection.SetMaxOpenConns(4)
	defer connection.Close()
	if err := database.AutoMigrate(&models.DirectoryOperation{}, &models.SyncPath{}); err != nil {
		t.Fatal(err)
	}
	previous := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	defer func() { helpers.AppLogger = previous }()
	t.Run("snapshot and independent services", func(t *testing.T) { testApplicationsCoverSnapshot(t, database) })
	if err := database.Exec("TRUNCATE directory_operations RESTART IDENTITY").Error; err != nil {
		t.Fatal(err)
	}
	t.Run("atomic config and application rollback", func(t *testing.T) { testSyncSaveApplicationRollback(t, database) })
}
