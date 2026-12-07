//go:build integration

package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"io"
	"log"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/db/database"
	"qmediasync/internal/helpers"

	"github.com/jackc/pgx/v5"
)

func parseIntegrationPostgresConfig(t *testing.T, dsn string) database.Config {
	t.Helper()
	parsed, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("解析 QMS_TEST_POSTGRES_DSN 失败: %v", err)
	}
	sslMode := ""
	if u, uErr := url.Parse(dsn); uErr == nil {
		sslMode = strings.TrimSpace(u.Query().Get("sslmode"))
	}
	if sslMode == "" {
		if parsed.TLSConfig != nil {
			sslMode = "require"
		} else {
			sslMode = "disable"
		}
	}
	return database.Config{
		Host:         parsed.Host,
		Port:         int(parsed.Port),
		User:         parsed.User,
		Password:     parsed.Password,
		DBName:       parsed.Database,
		SSLMode:      sslMode,
		MaxOpenConns: 7,
		MaxIdleConns: 3,
	}
}

func dropPostgresDatabaseCleanup(t *testing.T, adminCfg database.Config, dbNames ...string) {
	t.Helper()
	adminCfg.DBName = "postgres"
	admin, err := sql.Open("pgx", BuildPostgresDSN(adminCfg))
	if err != nil {
		t.Errorf("打开 PostgreSQL 清理连接失败: %v", err)
		return
	}
	defer admin.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, name := range dbNames {
		quoted, qErr := database.QuotePostgresIdentifier(name)
		if qErr != nil {
			t.Errorf("构造删除数据库语句失败 (%s): %v", name, qErr)
			continue
		}
		if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("清理测试数据库 %s 失败: %v", name, err)
		}
	}
}

func TestConnectPostgresAndCreateDatabaseIntegration(t *testing.T) {
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN")
	}

	baseCfg := parseIntegrationPostgresConfig(t, dsn)
	suffix := strings.ToLower(rand.Text())
	if len(suffix) > 12 {
		suffix = suffix[:12]
	}
	createDBName := "qms_create_" + suffix
	connectDBName := "qms_connect_" + suffix

	prevDb := Db
	prevLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		StopKeepAlive()
		if Db != nil && Db != prevDb {
			if pool, err := Db.DB(); err == nil && pool != nil {
				maintenancePools.Delete(pool)
				_ = pool.Close()
			}
		}
		Db = prevDb
		helpers.AppLogger = prevLogger
		dropPostgresDatabaseCleanup(t, baseCfg, createDBName, connectDBName)
	})

	createCfg := baseCfg
	createCfg.DBName = createDBName
	if err := CreatePostgresDatabase(&createCfg); err != nil {
		t.Fatalf("CreatePostgresDatabase 首次创建失败: %v", err)
	}
	if err := CreatePostgresDatabase(&createCfg); err != nil {
		t.Fatalf("CreatePostgresDatabase 幂等重复调用失败: %v", err)
	}

	adminCfg := baseCfg
	adminCfg.DBName = "postgres"
	admin, err := sql.Open("pgx", BuildPostgresDSN(adminCfg))
	if err != nil {
		t.Fatalf("打开 PostgreSQL 管理连接失败: %v", err)
	}
	defer admin.Close()

	var exists bool
	if err := admin.QueryRowContext(t.Context(), "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", createDBName).Scan(&exists); err != nil || !exists {
		t.Fatalf("未确认创建的数据库 %s 存在: exists=%t err=%v", createDBName, exists, err)
	}

	connectCfg := baseCfg
	connectCfg.DBName = connectDBName
	if err := ConnectPostgres(&connectCfg); err != nil {
		t.Fatalf("ConnectPostgres 自动建库并连接失败: %v", err)
	}
	if Db == nil {
		t.Fatal("ConnectPostgres 未设置全局 db.Db")
	}
	pool, err := Db.DB()
	if err != nil {
		t.Fatalf("获取 ConnectPostgres 连接池失败: %v", err)
	}
	if got := pool.Stats().MaxOpenConnections; got != connectCfg.MaxOpenConns {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, connectCfg.MaxOpenConns)
	}
	var currentDB string
	if err := pool.QueryRowContext(t.Context(), "SELECT current_database()").Scan(&currentDB); err != nil || currentDB != connectDBName {
		t.Fatalf("current_database() = %q, want %q, err=%v", currentDB, connectDBName, err)
	}
	StopKeepAlive()
}
