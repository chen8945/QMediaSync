//go:build perf

package perftest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const DefaultBenchPGAdminDSN = "postgres://postgres:qmsbenchpass@127.0.0.1:15433/postgres?sslmode=disable"

// DetailedErrorTracker tracks classified errors and keeps up to 5 representative error samples.
type DetailedErrorTracker struct {
	AtomicErrorTracker
	mu      sync.Mutex
	samples []string
	seen    map[string]struct{}
}

func (e *DetailedErrorTracker) RecordError(err error) {
	e.AtomicErrorTracker.RecordError(err)
	if err == nil {
		return
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 240 {
		msg = msg[:240] + "..."
	}
	e.mu.Lock()
	if len(e.samples) < 5 {
		if e.seen == nil {
			e.seen = make(map[string]struct{}, 5)
		}
		if _, exists := e.seen[msg]; !exists {
			e.seen[msg] = struct{}{}
			e.samples = append(e.samples, msg)
		}
	}
	e.mu.Unlock()
}

func (e *DetailedErrorTracker) Samples() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.samples) == 0 {
		return []string{}
	}
	out := make([]string, len(e.samples))
	copy(out, e.samples)
	return out
}

func (e *DetailedErrorTracker) Reset() {
	e.totalOps.Store(0)
	e.successOps.Store(0)
	e.errorCount.Store(0)
	e.deadlockCount.Store(0)
	e.sqliteBusyCount.Store(0)
	e.timeoutCount.Store(0)
	e.otherErrorCount.Store(0)
	e.mu.Lock()
	e.samples = nil
	e.seen = nil
	e.mu.Unlock()
}

// SQLCounterLogger is a silent, lightweight GORM logger that counts SQL statements,
// elapsed SQL time, and classifies SQL errors without printing any output.
type SQLCounterLogger struct {
	SQLCount             atomic.Int64
	SQLElapsedNs         atomic.Int64
	FirstPageSelects     atomic.Int64
	TrackFirstPageSelect bool
	Errors               DetailedErrorTracker
}

func (c *SQLCounterLogger) LogMode(logger.LogLevel) logger.Interface { return c }
func (c *SQLCounterLogger) Info(context.Context, string, ...any)     {}
func (c *SQLCounterLogger) Warn(context.Context, string, ...any)     {}
func (c *SQLCounterLogger) Error(context.Context, string, ...any)    {}

func (c *SQLCounterLogger) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	c.SQLCount.Add(1)
	c.SQLElapsedNs.Add(time.Since(begin).Nanoseconds())
	if c.TrackFirstPageSelect && fc != nil {
		sqlStr, _ := fc()
		if strings.Contains(sqlStr, "id > 0") {
			c.FirstPageSelects.Add(1)
		}
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.Errors.RecordError(err)
	} else {
		c.Errors.RecordSuccess()
	}
}

func (c *SQLCounterLogger) Reset() {
	c.SQLCount.Store(0)
	c.SQLElapsedNs.Store(0)
	c.FirstPageSelects.Store(0)
	c.Errors.Reset()
}

// TxCounterPool wraps *sql.DB to count explicit and implicit BeginTx/Commit/Rollback transactions.
type TxCounterPool struct {
	*sql.DB
	TxCount         atomic.Int64
	TxRollbackCount atomic.Int64
	TxElapsedNs     atomic.Int64
}

func (p *TxCounterPool) GetDBConn() (*sql.DB, error) { return p.DB, nil }

func (p *TxCounterPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	started := time.Now()
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &txCounterTx{Tx: tx, pool: p, started: started}, nil
}

func (p *TxCounterPool) Reset() {
	p.TxCount.Store(0)
	p.TxRollbackCount.Store(0)
	p.TxElapsedNs.Store(0)
}

type txCounterTx struct {
	*sql.Tx
	pool    *TxCounterPool
	started time.Time
}

func (tx *txCounterTx) Commit() error {
	err := tx.Tx.Commit()
	tx.pool.TxCount.Add(1)
	tx.pool.TxElapsedNs.Add(time.Since(tx.started).Nanoseconds())
	return err
}

func (tx *txCounterTx) Rollback() error {
	err := tx.Tx.Rollback()
	tx.pool.TxCount.Add(1)
	tx.pool.TxRollbackCount.Add(1)
	tx.pool.TxElapsedNs.Add(time.Since(tx.started).Nanoseconds())
	return err
}

func BenchPGAdminDSN() string {
	if v := strings.TrimSpace(os.Getenv("QMS_BENCH_PG_ADMIN_DSN")); v != "" {
		return v
	}
	return DefaultBenchPGAdminDSN
}

func validateBenchPGDBName(dbName string) error {
	if dbName == "" {
		return errors.New("bench postgres database name is empty")
	}
	if len(dbName) > 63 {
		return fmt.Errorf("bench postgres database name %q exceeds 63 bytes", dbName)
	}
	for i := range len(dbName) {
		ch := dbName[i]
		isAlpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		isDigit := ch >= '0' && ch <= '9'
		if !isAlpha && !isDigit && ch != '_' {
			return fmt.Errorf("invalid bench postgres database name %q: only [a-zA-Z0-9_] allowed", dbName)
		}
	}
	return nil
}

func CreateBenchPostgresDB(t *testing.T, dbName string) {
	t.Helper()
	if err := validateBenchPGDBName(dbName); err != nil {
		t.Fatalf("invalid bench pg db name: %v", err)
	}
	admin, err := sql.Open("pgx", BenchPGAdminDSN())
	if err != nil {
		t.Fatalf("open pg admin failed: %v", err)
	}
	defer admin.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, dbName)); err != nil {
		t.Fatalf("drop existing bench pg db %s failed: %v", dbName, err)
	}
	if _, err := admin.ExecContext(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, dbName)); err != nil {
		t.Fatalf("create bench pg db %s failed: %v", dbName, err)
	}
}

func DropBenchPostgresDB(dbName string) error {
	if err := validateBenchPGDBName(dbName); err != nil {
		return err
	}
	admin, err := sql.Open("pgx", BenchPGAdminDSN())
	if err != nil {
		return err
	}
	defer admin.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = admin.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, dbName))
	return err
}

func SQLiteDBSizeMB(dbFile string) float64 {
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if info, err := os.Stat(dbFile + suffix); err == nil {
			total += info.Size()
		}
	}
	return round4(float64(total) / (1024 * 1024))
}

func PostgresDBSizeMB(conn *gorm.DB) float64 {
	var bytes int64
	if err := conn.Raw("SELECT pg_database_size(current_database())").Scan(&bytes).Error; err != nil {
		return 0
	}
	return round4(float64(bytes) / (1024 * 1024))
}

func PostgresTableSizesMB(conn *gorm.DB, tables ...string) map[string]any {
	out := make(map[string]any, len(tables))
	if conn == nil || conn.Dialector.Name() != "postgres" || len(tables) == 0 {
		return out
	}
	var rows []struct {
		TableName  string
		HeapBytes  int64
		IndexBytes int64
		TotalBytes int64
	}
	err := conn.Raw(`
		SELECT c.relname AS table_name,
		       pg_relation_size(c.oid) AS heap_bytes,
		       pg_indexes_size(c.oid) AS index_bytes,
		       pg_total_relation_size(c.oid) AS total_bytes
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname IN ?
		ORDER BY c.relname`, tables).Scan(&rows).Error
	if err != nil {
		return out
	}
	for _, r := range rows {
		out[r.TableName] = map[string]float64{
			"heap_mb":  round4(float64(r.HeapBytes) / (1024 * 1024)),
			"index_mb": round4(float64(r.IndexBytes) / (1024 * 1024)),
			"total_mb": round4(float64(r.TotalBytes) / (1024 * 1024)),
		}
	}
	return out
}

func Round4(v float64) float64 { return round4(v) }
func Round6(v float64) float64 { return round6(v) }
