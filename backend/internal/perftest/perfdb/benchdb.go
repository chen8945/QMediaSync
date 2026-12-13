//go:build perf

package perfdb

import (
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/database"
	"qmediasync/internal/helpers"
	"qmediasync/internal/perftest"
)

type Handle struct {
	DB       *gorm.DB
	SQL      *perftest.SQLCounterLogger
	Tx       *perftest.TxCounterPool
	Engine   string
	Variant  string
	DBFile   string
	PGDBName string
	SkipTx   bool
}

func (h *Handle) DBSizeMB() float64 {
	if h.Engine == "sqlite" {
		return perftest.SQLiteDBSizeMB(h.DBFile)
	}
	return perftest.PostgresDBSizeMB(h.DB)
}

func (h *Handle) ResetCounters() {
	if h.SQL != nil {
		h.SQL.Reset()
	}
	if h.Tx != nil {
		h.Tx.Reset()
	}
}

func sanitizeScenarioIdentifier(scenario string) string {
	normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(scenario)), "-", "_")
	var b strings.Builder
	b.Grow(len(normalized))
	for _, r := range normalized {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "bench"
	}
	if len(out) > 32 {
		out = strings.TrimRight(out[:32], "_")
		if out == "" {
			return "bench"
		}
	}
	return out
}

func parseBenchPGConfig(adminDSN, dbName string) (*database.Config, error) {
	pgxCfg, err := pgx.ParseConfig(adminDSN)
	if err != nil {
		return nil, fmt.Errorf("parse QMS_BENCH_PG_ADMIN_DSN failed: %w", err)
	}

	sslMode := extractSSLModeFromDSN(adminDSN)
	if sslMode == "" {
		if pgxCfg.TLSConfig == nil {
			sslMode = "disable"
		} else {
			sslMode = "require"
		}
	}

	host := strings.TrimSpace(pgxCfg.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := int(pgxCfg.Port)
	if port <= 0 {
		port = 5432
	}

	return &database.Config{
		Host:         host,
		Port:         port,
		User:         pgxCfg.User,
		Password:     pgxCfg.Password,
		DBName:       dbName,
		SSLMode:      sslMode,
		MaxOpenConns: 25,
		MaxIdleConns: 25,
	}, nil
}

func extractSSLModeFromDSN(dsn string) string {
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		if v := strings.TrimSpace(u.Query().Get("sslmode")); v != "" {
			return v
		}
	}
	for field := range strings.FieldsSeq(dsn) {
		k, v, ok := strings.Cut(field, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "sslmode") {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

func OpenProductionBenchDB(t *testing.T, scenario string) *Handle {
	t.Helper()
	engine := strings.ToLower(strings.TrimSpace(os.Getenv("QMS_BENCH_ENGINE")))
	if engine == "" {
		engine = "sqlite"
	}
	skipTxOverride := os.Getenv("QMS_BENCH_SKIP_TX") == "1"
	disableTxWrap := os.Getenv("QMS_BENCH_BACKUP_NATIVE_RESTORE") == "1"
	variant := strings.TrimSpace(os.Getenv("QMS_BENCH_VARIANT"))
	if variant == "" {
		variant = "v75-" + engine
		if skipTxOverride {
			variant += "+SkipTx"
		}
	}

	prevAppLog, prev115Log := helpers.AppLogger, helpers.V115Log
	prevEngine := helpers.GlobalConfig.Db.Engine
	prevDB := db.Db

	silent := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.AppLogger = silent
	helpers.V115Log = silent
	t.Cleanup(func() {
		db.Db = prevDB
		helpers.GlobalConfig.Db.Engine = prevEngine
		helpers.AppLogger = prevAppLog
		helpers.V115Log = prev115Log
	})

	sqlCounter := &perftest.SQLCounterLogger{}
	h := &Handle{
		SQL:     sqlCounter,
		Engine:  engine,
		Variant: variant,
	}

	if engine == "sqlite" {
		helpers.GlobalConfig.Db.Engine = helpers.DbEngineSqlite
		dbFile := filepath.Join(t.TempDir(), fmt.Sprintf("qms_%s.db", sanitizeScenarioIdentifier(scenario)))
		h.DBFile = dbFile
		conn := db.InitSqlite3(dbFile)
		if skipTxOverride {
			conn.Config.SkipDefaultTransaction = true
		}
		sqlDB, err := conn.DB()
		if err != nil {
			t.Fatalf("sqlite sqlDB failed: %v", err)
		}
		txPool := &perftest.TxCounterPool{DB: sqlDB}
		if !disableTxWrap {
			conn.ConnPool, conn.Statement.ConnPool = txPool, txPool
		}
		conn.Config.Logger = sqlCounter
		conn.Logger = sqlCounter
		db.Db = conn
		h.DB = conn
		h.Tx = txPool
		h.SkipTx = conn.Config.SkipDefaultTransaction

		t.Cleanup(func() {
			_ = sqlDB.Close()
		})
		return h
	}

	if engine != "pg18" && engine != "postgres" {
		t.Fatalf("unsupported QMS_BENCH_ENGINE: %q", engine)
	}
	helpers.GlobalConfig.Db.Engine = helpers.DbEnginePostgres
	pgDBName := strings.TrimSpace(os.Getenv("QMS_BENCH_PG_DB"))
	if pgDBName == "" {
		pgDBName = fmt.Sprintf("qms_perf_%s_%d", sanitizeScenarioIdentifier(scenario), time.Now().UnixNano()%1_000_000_000)
	}
	h.PGDBName = pgDBName

	cfg, err := parseBenchPGConfig(perftest.BenchPGAdminDSN(), pgDBName)
	if err != nil {
		t.Fatalf("%v", err)
	}
	perftest.CreateBenchPostgresDB(t, pgDBName)

	if err := db.ConnectPostgres(cfg); err != nil {
		_ = perftest.DropBenchPostgresDB(pgDBName)
		t.Fatalf("ConnectPostgres(%s) failed: %v", pgDBName, err)
	}
	conn := db.Db
	if skipTxOverride {
		conn.Config.SkipDefaultTransaction = true
	}
	sqlDB, err := conn.DB()
	if err != nil {
		db.StopKeepAlive()
		_ = perftest.DropBenchPostgresDB(pgDBName)
		t.Fatalf("pg sqlDB failed: %v", err)
	}
	txPool := &perftest.TxCounterPool{DB: sqlDB}
	if !disableTxWrap {
		conn.ConnPool, conn.Statement.ConnPool = txPool, txPool
	}
	conn.Config.Logger = sqlCounter
	conn.Logger = sqlCounter
	h.DB = conn
	h.Tx = txPool
	h.SkipTx = conn.Config.SkipDefaultTransaction

	t.Cleanup(func() {
		db.StopKeepAlive()
		_ = sqlDB.Close()
		if err := perftest.DropBenchPostgresDB(pgDBName); err != nil {
			t.Errorf("drop bench pg db %s failed: %v", pgDBName, err)
		}
	})
	return h
}
