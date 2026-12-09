package backup

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestRestoreFallbackInsertBatchSize(t *testing.T) {
	cases := []struct {
		dialector string
		cols      int
		want      int
	}{
		{dialector: "postgres", cols: 1, want: 2000},
		{dialector: "postgres", cols: 10, want: 2000},
		{dialector: "postgres", cols: 47, want: 1276},
		{dialector: "postgres", cols: 200, want: 300},
		{dialector: "postgres", cols: 70000, want: 1},
		{dialector: "sqlite", cols: 1, want: 500},
		{dialector: "sqlite", cols: 47, want: 21},
		{dialector: "sqlite", cols: 23, want: 43},
	}
	for _, tc := range cases {
		if got := restoreFallbackInsertBatchSize(tc.dialector, tc.cols); got != tc.want {
			t.Errorf("restoreFallbackInsertBatchSize(%q, %d) = %d, want %d", tc.dialector, tc.cols, got, tc.want)
		}
	}
}

func TestUnwrapPgxConn(t *testing.T) {
	// SQLite 维护连接解包后不是 *stdlib.Conn，应平滑回退而非 panic。
	maintDB := db.InitSqlite3(filepath.Join(t.TempDir(), "unwrap.db"))
	pool, err := maintDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sqlConn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sqlConn.Close()
	if err := sqlConn.Raw(func(driverConn any) error {
		if pgxConn, ok := unwrapPgxConn(driverConn); ok || pgxConn != nil {
			t.Fatalf("非 pgx 连接不应解包出 *pgx.Conn：(%v, %t)", pgxConn, ok)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if pgxConn, ok := unwrapPgxConn(nil); ok || pgxConn != nil {
		t.Fatalf("unwrapPgxConn(nil) = (%v, %t), want (nil, false)", pgxConn, ok)
	}
}

type testConnPoolStub struct {
	gorm.ConnPool
}

type testDBConnectorPool struct {
	gorm.ConnPool
	db  *sql.DB
	err error
}

func (p testDBConnectorPool) GetDBConn() (*sql.DB, error) {
	return p.db, p.err
}

type testUnwrapConnPool struct {
	gorm.ConnPool
	inner gorm.ConnPool
	tag   []string // 刻意包含不可比较字段，验证解包循环不会因接口相等比较触发 panic
}

func (p testUnwrapConnPool) Unwrap() gorm.ConnPool {
	return p.inner
}

type testCycleConnPool struct {
	gorm.ConnPool
	inner gorm.ConnPool
}

func (p *testCycleConnPool) Unwrap() gorm.ConnPool {
	return p.inner
}

type testConnectorFallbackUnwrapPool struct {
	gorm.ConnPool
	err   error
	inner gorm.ConnPool
}

func (p testConnectorFallbackUnwrapPool) GetDBConn() (*sql.DB, error) {
	return nil, p.err
}

func (p testConnectorFallbackUnwrapPool) Unwrap() gorm.ConnPool {
	return p.inner
}

func TestUnwrapSQLDB(t *testing.T) {
	conn := setupBackupTest(t)
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}

	var nilSQLDB *sql.DB
	var nilPrepared *gorm.PreparedStmtDB

	selfCycle := &testCycleConnPool{}
	selfCycle.inner = selfCycle

	cycleA := &testCycleConnPool{}
	cycleB := &testCycleConnPool{inner: cycleA}
	cycleA.inner = cycleB

	var tooDeep gorm.ConnPool = sqlDB
	for range maxUnwrapSQLDBDepth + 1 {
		tooDeep = testUnwrapConnPool{inner: tooDeep, tag: []string{"layer"}}
	}

	cases := []struct {
		name   string
		pool   gorm.ConnPool
		wantDB *sql.DB
		wantOK bool
	}{
		{
			name:   "direct_sql_db",
			pool:   sqlDB,
			wantDB: sqlDB,
			wantOK: true,
		},
		{
			name:   "typed_nil_sql_db",
			pool:   nilSQLDB,
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "prepared_stmt_db",
			pool:   gorm.NewPreparedStmtDB(sqlDB, 16, time.Minute),
			wantDB: sqlDB,
			wantOK: true,
		},
		{
			name:   "typed_nil_prepared_stmt_db",
			pool:   nilPrepared,
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "gorm_get_db_connector",
			pool:   testDBConnectorPool{db: sqlDB},
			wantDB: sqlDB,
			wantOK: true,
		},
		{
			name:   "gorm_get_db_connector_error",
			pool:   testDBConnectorPool{db: sqlDB, err: errors.New("connector unavailable")},
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "gorm_get_db_connector_nil_db",
			pool:   testDBConnectorPool{},
			wantDB: nil,
			wantOK: false,
		},
		{
			name: "gorm_get_db_connector_error_falls_back_to_unwrap",
			pool: testConnectorFallbackUnwrapPool{
				err:   errors.New("fallback"),
				inner: sqlDB,
			},
			wantDB: sqlDB,
			wantOK: true,
		},
		{
			name: "multi_layer_unwrap_with_prepared_and_connector",
			pool: testUnwrapConnPool{
				tag: []string{"outer"},
				inner: gorm.NewPreparedStmtDB(
					testUnwrapConnPool{
						tag:   []string{"inner"},
						inner: testDBConnectorPool{db: sqlDB},
					},
					16,
					time.Minute,
				),
			},
			wantDB: sqlDB,
			wantOK: true,
		},
		{
			name:   "self_cycle_terminates",
			pool:   selfCycle,
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "mutual_cycle_terminates",
			pool:   cycleA,
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "exceeds_max_depth",
			pool:   tooDeep,
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "unwrap_to_nil",
			pool:   testUnwrapConnPool{inner: nil},
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "nil_pool",
			pool:   nil,
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "plain_stub",
			pool:   testConnPoolStub{},
			wantDB: nil,
			wantOK: false,
		},
		{
			name:   "fault_pool_without_unwrap",
			pool:   restoreFaultPool{ConnPool: sqlDB, database: sqlDB},
			wantDB: nil,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := unwrapSQLDB(tc.pool)
			if ok != tc.wantOK || got != tc.wantDB {
				t.Fatalf("unwrapSQLDB(%s) = (%v, %t), want (%v, %t)", tc.name, got, ok, tc.wantDB, tc.wantOK)
			}
		})
	}
}

func TestNormalizeRestoreCopyRowMatchesNormalizeRestoreRow(t *testing.T) {
	type copyRowModel struct {
		ID        uint `gorm:"primaryKey"`
		Name      string
		Nullable  *string
		Count     int64
		Score     float64
		Enabled   bool
		Payload   []byte
		CreatedAt time.Time
	}
	conn := setupBackupTest(t)
	stmt := &gorm.Statement{DB: conn}
	if err := stmt.Parse(&copyRowModel{}); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 10, 7, 12, 34, 56, 123456000, time.UTC)
	input := map[string]any{
		"id":         int64(42),
		"name":       "电影",
		"nullable":   nil,
		"score":      7.875456789012345,
		"enabled":    true,
		"created_at": when,
		// count 与 payload 刻意省略，验证默认零值填充与 normalizeRestoreRow 完全一致。
	}

	wantMap := normalizeRestoreRow(stmt.Schema, input)
	gotSlice := normalizeRestoreCopyRow(stmt.Schema, input)
	if len(gotSlice) != len(stmt.Schema.DBNames) {
		t.Fatalf("列数不符：got %d, want %d", len(gotSlice), len(stmt.Schema.DBNames))
	}
	for i, col := range stmt.Schema.DBNames {
		if !reflect.DeepEqual(gotSlice[i], wantMap[col]) {
			t.Errorf("列 %s 值不一致：got %#v, want %#v", col, gotSlice[i], wantMap[col])
		}
	}
	// 验证显式 SQL NULL 未被零值覆盖。
	var nullableIdx int
	for i, col := range stmt.Schema.DBNames {
		if col == "nullable" {
			nullableIdx = i
			break
		}
	}
	if gotSlice[nullableIdx] != nil {
		t.Fatalf("显式 SQL NULL 应保持 nil，实际为 %#v", gotSlice[nullableIdx])
	}
}

func TestRestoreWriteBatchErrorRedactsCause(t *testing.T) {
	secret := "super-secret-constraint-value"
	cause := errors.New("duplicate key violates unique constraint: " + secret)

	single := restoreWriteBatchError("users", 1, 1, cause)
	if !errors.Is(single, cause) {
		t.Fatal("单行错误未保留底层 cause")
	}
	if strings.Contains(single.Error(), secret) || !strings.Contains(single.Error(), "users 第 1 行写入失败") {
		t.Fatalf("单行错误信息异常：%q", single.Error())
	}

	multi := restoreWriteBatchError("sync_files", 4097, 100, cause)
	if !errors.Is(multi, cause) {
		t.Fatal("多行错误未保留底层 cause")
	}
	if strings.Contains(multi.Error(), secret) || !strings.Contains(multi.Error(), "sync_files 第 4097 行起共 100 行写入失败") {
		t.Fatalf("多行错误信息异常：%q", multi.Error())
	}
}

func TestNormalizeRestoreCopyRowCoversAllRegisteredModels(t *testing.T) {
	conn := setupBackupTest(t)
	// 验证所有业务模型均可无误生成完整列切片。
	for _, model := range []any{&models.User{}, &models.ApiKey{}, &models.SyncFile{}, &models.Sync{}, &models.MediaSeason{}} {
		stmt := &gorm.Statement{DB: conn}
		if err := stmt.Parse(model); err != nil {
			t.Fatalf("解析模型 %T 失败: %v", model, err)
		}
		var targetSchema *schema.Schema = stmt.Schema
		row := normalizeRestoreCopyRow(targetSchema, map[string]any{})
		if len(row) != len(targetSchema.DBNames) {
			t.Fatalf("模型 %s 列切片长度 = %d，期望 %d", targetSchema.Table, len(row), len(targetSchema.DBNames))
		}
	}
}

func TestRunPgxOnRestoreConnNoDeadlockInActiveTx(t *testing.T) {
	openConnAndTx := func(t *testing.T) (*sql.DB, *sql.Conn, *sql.Tx) {
		t.Helper()
		gormDB := db.InitSqlite3(filepath.Join(t.TempDir(), "restore_raw.db"))
		sqlDB, err := gormDB.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		sqlConn, err := sqlDB.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		tx, err := sqlConn.BeginTx(t.Context(), nil)
		if err != nil {
			_ = sqlConn.Close()
			t.Fatal(err)
		}
		return sqlDB, sqlConn, tx
	}

	runWithDeadline := func(t *testing.T, name string, fn func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			done <- fn()
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s 失败: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s 在活动事务内发生自死锁", name)
		}
	}

	t.Run("panic_in_active_tx_rolls_back_and_closes", func(t *testing.T) {
		_, sqlConn, tx := openConnAndTx(t)
		runWithDeadline(t, "panic", func() (retErr error) {
			// 按 executeRestorePlan 的 defer 顺序：外层先注册 Close，内层 recover 先 Rollback 再销毁连接。
			var rolledBack, closed bool
			defer func() {
				if err := sqlConn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
					retErr = fmt.Errorf("sqlConn.Close 失败: %w", err)
					return
				}
				closed = true
				if !rolledBack || !closed {
					retErr = fmt.Errorf("清理未完整执行: rolledBack=%t closed=%t", rolledBack, closed)
				}
			}()
			defer func() {
				r := recover()
				if r != "simulated pgx copy panic" {
					retErr = fmt.Errorf("未捕获预期 panic，实际为 %#v", r)
					return
				}
				if err := tx.Rollback(); err != nil {
					retErr = fmt.Errorf("tx.Rollback 失败: %w", err)
					return
				}
				rolledBack = true
				if err := sqlConn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
					retErr = fmt.Errorf("回滚后销毁坏连接应返回 driver.ErrBadConn，实际为 %v", err)
				}
			}()
			_ = runPgxOnRestoreConn(sqlConn, func(*pgx.Conn) error {
				panic("simulated pgx copy panic")
			})
			return errors.New("runPgxOnRestoreConn 应重新抛出 panic")
		})
	})

	t.Run("err_bad_conn_in_active_tx_rolls_back_and_closes", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			err         error
			discardConn bool
		}{
			{name: "direct_close", err: driver.ErrBadConn, discardConn: false},
			{name: "wrapped_discard", err: fmt.Errorf("copy broken: %w", driver.ErrBadConn), discardConn: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, sqlConn, tx := openConnAndTx(t)
				runWithDeadline(t, tc.name, func() error {
					gotErr := runPgxOnRestoreConn(sqlConn, func(*pgx.Conn) error {
						return tc.err
					})
					if !errors.Is(gotErr, driver.ErrBadConn) {
						return fmt.Errorf("期望返回 driver.ErrBadConn，实际为 %v", gotErr)
					}
					if err := tx.Rollback(); err != nil {
						return fmt.Errorf("tx.Rollback 失败: %w", err)
					}
					if tc.discardConn {
						if err := sqlConn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
							return fmt.Errorf("回滚后销毁坏连接失败: %v", err)
						}
						if err := sqlConn.Close(); !errors.Is(err, sql.ErrConnDone) {
							return fmt.Errorf("已销毁连接再次 Close 应返回 sql.ErrConnDone，实际为 %v", err)
						}
						return nil
					}
					if err := sqlConn.Close(); err != nil {
						return fmt.Errorf("sqlConn.Close 失败: %w", err)
					}
					return nil
				})
			})
		}
	})

	t.Run("nil_and_closed_conn_boundaries", func(t *testing.T) {
		if err := runPgxOnRestoreConn(nil, func(*pgx.Conn) error { return nil }); err == nil {
			t.Fatal("nil sqlConn 应返回错误")
		}
		_, sqlConn, tx := openConnAndTx(t)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := runPgxOnRestoreConn(sqlConn, nil); err != nil {
			t.Fatalf("nil fn 应返回 nil，实际为 %v", err)
		}
		if err := sqlConn.Close(); err != nil {
			t.Fatal(err)
		}
		if err := runPgxOnRestoreConn(sqlConn, func(*pgx.Conn) error { return nil }); !errors.Is(err, sql.ErrConnDone) {
			t.Fatalf("已关闭连接应返回 sql.ErrConnDone，实际为 %v", err)
		}
	})
}
