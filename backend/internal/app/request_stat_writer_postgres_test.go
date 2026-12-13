//go:build integration

package app

import (
	"context"
	"database/sql"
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

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupRequestStatPostgres(t *testing.T) (*gorm.DB, *sql.DB, string) {
	t.Helper()
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN for an isolated PostgreSQL test database")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.User == nil || parsed.Host == "" {
		t.Fatal("QMS_TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	admin, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: dsn}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := adminSQL.Close(); err != nil {
			t.Error(err)
		}
	})

	schema := fmt.Sprintf("qms_request_stat_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})

	query := parsed.Query()
	query.Set("search_path", schema)
	query.Set("application_name", schema)
	query.Set("statement_timeout", "15000")
	parsed.RawQuery = query.Encode()

	pool, err := db.OpenMaintenanceSQL("pgx", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	// 单连接池确保 SET LOCAL synchronous_commit = off 与后续会话状态检查落在同一后端会话。
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)

	conn, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", Conn: pool}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = pool.Close()
		t.Fatal(err)
	}

	previousDB, previousLog := db.Db, helpers.V115Log
	ctx, cancel := context.WithCancel(t.Context())
	conn = conn.WithContext(ctx)
	db.Db = conn
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		cancel()
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
		db.Db, helpers.V115Log = previousDB, previousLog
	})

	if err := conn.AutoMigrate(&models.RequestStat{}); err != nil {
		t.Fatalf("AutoMigrate request_stats 失败: %v", err)
	}
	return conn, pool, schema
}

func TestRequestStatWriterPostgresBatchAndColumns(t *testing.T) {
	t.Run("single_row_zero_timestamps_and_varchar10_alignment", func(t *testing.T) {
		conn, _, schema := setupRequestStatPostgres(t)

		var methodCol struct {
			DataType      string        `gorm:"column:data_type"`
			MaxCharLength sql.NullInt64 `gorm:"column:character_maximum_length"`
		}
		if err := conn.Raw(`SELECT data_type, character_maximum_length
			FROM information_schema.columns
			WHERE table_schema = ? AND table_name = 'request_stats' AND column_name = 'method'`, schema).
			Scan(&methodCol).Error; err != nil {
			t.Fatal(err)
		}
		if methodCol.DataType != "character varying" || !methodCol.MaxCharLength.Valid || methodCol.MaxCharLength.Int64 != 10 {
			t.Fatalf("method 列类型与模型 varchar(10) 不一致: %+v", methodCol)
		}

		const fixedNow int64 = 1_800_001_234_567
		single := []*models.RequestStat{
			{
				RequestTime: 1_800_001_000_123,
				URL:         "https://proapi.115.com/open/ufile/files?cid=0&name=中文",
				Method:      "PROPFIND10", // 精确 10 字节边界，验证 text[] -> varchar(10) 对齐
				Duration:    128,
				IsThrottled: true,
				AccountID:   7,
			},
		}
		if err := saveRequestStatBatchWithDB(conn, single, fixedNow); err != nil {
			t.Fatalf("单条写入 PostgreSQL 失败: %v", err)
		}

		// 验证非零 CreatedAt/UpdatedAt 不会被覆盖。
		explicit := []*models.RequestStat{
			{
				BaseModel: models.BaseModel{
					CreatedAt: 1_700_000_111_222,
					UpdatedAt: 1_700_000_222_333,
				},
				RequestTime: 1_800_001_001_456,
				URL:         "/open/user/info",
				Method:      "GET",
				Duration:    15,
				IsThrottled: false,
				AccountID:   9,
			},
		}
		if err := saveRequestStatBatchWithDB(conn, explicit, fixedNow); err != nil {
			t.Fatalf("显式时间戳写入 PostgreSQL 失败: %v", err)
		}

		var rows []models.RequestStat
		if err := conn.Order("requested_at ASC").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("写入记录数 = %d，期望 2", len(rows))
		}
		if rows[0].CreatedAt != fixedNow || rows[0].UpdatedAt != fixedNow ||
			rows[0].RequestTime != 1_800_001_000_123 || rows[0].URL != single[0].URL ||
			rows[0].Method != "PROPFIND10" || rows[0].Duration != 128 ||
			!rows[0].IsThrottled || rows[0].AccountID != 7 {
			t.Fatalf("首条记录 8 列内容不符: %+v", rows[0])
		}
		if rows[1].CreatedAt != 1_700_000_111_222 || rows[1].UpdatedAt != 1_700_000_222_333 ||
			rows[1].RequestTime != 1_800_001_001_456 || rows[1].URL != "/open/user/info" ||
			rows[1].Method != "GET" || rows[1].Duration != 15 ||
			rows[1].IsThrottled || rows[1].AccountID != 9 {
			t.Fatalf("第二条记录 8 列内容不符: %+v", rows[1])
		}

		// 超过 varchar(10) 的 method 必须由 PostgreSQL 拒绝，不得静默截断。
		tooLong := []*models.RequestStat{
			{
				RequestTime: 1_800_001_999_000,
				URL:         "/too-long",
				Method:      "OVER10CHARS",
				Duration:    1,
			},
		}
		if err := saveRequestStatBatchWithDB(conn, tooLong, fixedNow); err == nil {
			t.Fatal("超过 varchar(10) 的 method 应被 PostgreSQL 拒绝")
		}
	})

	t.Run("cross_batch_over_256_and_local_synchronous_commit_isolation", func(t *testing.T) {
		conn, _, _ := setupRequestStatPostgres(t)

		if err := conn.Exec("SET SESSION synchronous_commit = on").Error; err != nil {
			t.Fatal(err)
		}
		var beforePID int
		var beforeSyncCommit string
		if err := conn.Raw("SELECT pg_backend_pid()").Scan(&beforePID).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Raw("SHOW synchronous_commit").Scan(&beforeSyncCommit).Error; err != nil {
			t.Fatal(err)
		}
		if beforeSyncCommit != "on" {
			t.Fatalf("前置会话 synchronous_commit = %q，期望 on", beforeSyncCommit)
		}

		const total = requestStatBatchSize + 45 // 301 条，跨越 256 单批边界
		const fixedNow int64 = 1_800_002_000_000
		methods := []string{"GET", "POST", "PUT", "DELETE", "PROPFIND10"}
		batch := make([]*models.RequestStat, total)
		for i := range total {
			stat := &models.RequestStat{
				RequestTime: 1_800_002_000_000 + int64(i),
				URL:         fmt.Sprintf("/api/v115/item/%d", i),
				Method:      methods[i%len(methods)],
				Duration:    int64(i*3 + 1),
				IsThrottled: i%7 == 0,
				AccountID:   uint(i % 5),
			}
			if i%2 == 1 {
				stat.CreatedAt = fixedNow - 100
				stat.UpdatedAt = fixedNow - 50
			}
			batch[i] = stat
		}

		if err := saveRequestStatBatchWithDB(conn, batch, fixedNow); err != nil {
			t.Fatalf("跨批写入 %d 条统计失败: %v", total, err)
		}

		var afterPID int
		var afterSyncCommit string
		if err := conn.Raw("SELECT pg_backend_pid()").Scan(&afterPID).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Raw("SHOW synchronous_commit").Scan(&afterSyncCommit).Error; err != nil {
			t.Fatal(err)
		}
		if afterPID != beforePID {
			t.Fatalf("单连接池后端 PID 变化：before=%d after=%d", beforePID, afterPID)
		}
		if afterSyncCommit != "on" {
			t.Fatalf("SET LOCAL synchronous_commit = off 不应改变会话全局设置，实际为 %q", afterSyncCommit)
		}

		var rows []models.RequestStat
		if err := conn.Order("requested_at ASC").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != total {
			t.Fatalf("跨批写入记录数 = %d，期望 %d", len(rows), total)
		}
		for i, got := range rows {
			want := batch[i]
			wantCreated := want.CreatedAt
			if wantCreated == 0 {
				wantCreated = fixedNow
			}
			wantUpdated := want.UpdatedAt
			if wantUpdated == 0 {
				wantUpdated = fixedNow
			}
			if got.ID == 0 ||
				got.CreatedAt != wantCreated ||
				got.UpdatedAt != wantUpdated ||
				got.RequestTime != want.RequestTime ||
				got.URL != want.URL ||
				got.Method != want.Method ||
				got.Duration != want.Duration ||
				got.IsThrottled != want.IsThrottled ||
				got.AccountID != want.AccountID {
				t.Fatalf("第 %d 条跨批统计字段不匹配: got=%+v want=%+v", i, got, want)
			}
		}
	})

	t.Run("writer_graceful_shutdown_flushes_all_batches", func(t *testing.T) {
		conn, _, _ := setupRequestStatPostgres(t)

		if err := conn.Exec("SET SESSION synchronous_commit = on").Error; err != nil {
			t.Fatal(err)
		}

		const total = requestStatBatchSize + 44 // 300 条，触发满批 + 关机排空尾批
		writer := NewRequestStatWriter()
		for i := range total {
			method := "GET"
			if i%3 == 0 {
				method = "POST"
			}
			writer.Enqueue(1_800_003_000_000+int64(i), fmt.Sprintf("/open/file/%d", i), method, int64(10+i), i%11 == 0)
		}
		writer.Close()

		if dropped := writer.DroppedCount(); dropped != 0 {
			t.Fatalf("正常容量下不应丢弃请求统计，实际丢弃 %d", dropped)
		}

		var afterSyncCommit string
		if err := conn.Raw("SHOW synchronous_commit").Scan(&afterSyncCommit).Error; err != nil {
			t.Fatal(err)
		}
		if afterSyncCommit != "on" {
			t.Fatalf("RequestStatWriter 关机落库后会话 synchronous_commit 被意外改变为 %q", afterSyncCommit)
		}

		var rows []models.RequestStat
		if err := conn.Order("requested_at ASC").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != total {
			t.Fatalf("优雅关机 flush 后记录数 = %d，期望 %d", len(rows), total)
		}
		for i, got := range rows {
			wantMethod := "GET"
			if i%3 == 0 {
				wantMethod = "POST"
			}
			if got.CreatedAt < 1_000_000_000_000 || got.UpdatedAt < 1_000_000_000_000 ||
				got.RequestTime != 1_800_003_000_000+int64(i) ||
				got.URL != fmt.Sprintf("/open/file/%d", i) ||
				got.Method != wantMethod ||
				got.Duration != int64(10+i) ||
				got.IsThrottled != (i%11 == 0) ||
				got.AccountID != 0 {
				t.Fatalf("优雅关机第 %d 条记录字段异常: %+v", i, got)
			}
		}
	})
}
