package db

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/db/database"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"

	"github.com/jackc/pgx/v5/pgproto3"
	"gorm.io/gorm"
)

// runReadThenWriteTx 复现账号授权落库的访问形态：事务内先做唯一性查询，再更新目标行。
// 多连接时，读快照之后其他连接的提交会让这里的写升级返回 SQLITE_BUSY_SNAPSHOT。
func runReadThenWriteTx(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Raw("SELECT COUNT(*) FROM account_probe WHERE name = ?", "taken").Scan(&count).Error; err != nil {
			return err
		}
		return tx.Exec("UPDATE account_probe SET name = ? WHERE id = 1", "new").Error
	})
}

// TestInitSqlite3限制连接池为单连接 验证 SQLite 连接池被限制为一个连接。
// SQLite 同一时间只允许一个写事务；多连接时事务的写升级可能直接失败，
// busy_timeout 不会重试快照冲突这种错误。
func TestInitSqlite3LimitsConnectionPoolToSingleConnection(t *testing.T) {
	sqliteDb := InitSqlite3(filepath.Join(t.TempDir(), "pool.db"))

	sqlDB, err := sqliteDb.DB()
	if err != nil {
		t.Fatalf("获取底层连接失败：%v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})

	if got := sqlDB.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("最大连接数应为 1，实际为 %d", got)
	}
}

// TestInitSqlite3先读后写事务在并发写入下不返回锁错误 覆盖账号授权落库的访问形态：
// 事务内先查询唯一性再更新，同时另有 goroutine 持续写入其他表（如请求统计）。
// 单连接会把这些写入排到事务前后，事务不会在写升级时遇到快照冲突。
func TestInitSqlite3ReadThenWriteTransactionsAvoidLockErrorsUnderConcurrency(t *testing.T) {
	sqliteDb := InitSqlite3(filepath.Join(t.TempDir(), "snapshot.db"))

	sqlDB, err := sqliteDb.DB()
	if err != nil {
		t.Fatalf("获取底层连接失败：%v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})

	if err := sqliteDb.Exec("CREATE TABLE account_probe (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatalf("创建账号测试表失败：%v", err)
	}
	if err := sqliteDb.Exec("CREATE TABLE stat_probe (id INTEGER PRIMARY KEY, value TEXT)").Error; err != nil {
		t.Fatalf("创建统计测试表失败：%v", err)
	}
	if err := sqliteDb.Exec("INSERT INTO account_probe (id, name) VALUES (1, 'old')").Error; err != nil {
		t.Fatalf("写入初始账号失败：%v", err)
	}

	// 后台写入者模拟请求统计的异步落库，与授权事务竞争写锁。
	stop := make(chan struct{})
	var writers sync.WaitGroup
	for range 4 {
		writers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					sqliteDb.Exec("INSERT INTO stat_probe (value) VALUES ('s')")
				}
			}
		})
	}
	t.Cleanup(func() {
		close(stop)
		writers.Wait()
	})

	// 反复执行先读后写事务，任何一次返回锁错误都说明写升级遇到了快照冲突。
	for attempt := range 30 {
		if err := runReadThenWriteTx(sqliteDb); err != nil {
			t.Fatalf("第 %d 次先读后写事务返回错误：%v", attempt+1, err)
		}
	}

	var name string
	if err := sqliteDb.Raw("SELECT name FROM account_probe WHERE id = 1").Scan(&name).Error; err != nil {
		t.Fatalf("读取账号失败：%v", err)
	}
	if name != "new" {
		t.Fatalf("账号名应为 new，实际为 %q", name)
	}
}

// TestInitSqlite3单连接下先读后写事务不会自我死锁 保证单连接配置不会因为事务内等待新连接而卡死。
func TestInitSqlite3SingleConnectionReadThenWriteTransactionDoesNotDeadlock(t *testing.T) {
	sqliteDb := InitSqlite3(filepath.Join(t.TempDir(), "deadlock.db"))

	sqlDB, err := sqliteDb.DB()
	if err != nil {
		t.Fatalf("获取底层连接失败：%v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})

	if err := sqliteDb.Exec("CREATE TABLE account_probe (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatalf("创建账号测试表失败：%v", err)
	}
	if err := sqliteDb.Exec("INSERT INTO account_probe (id, name) VALUES (1, 'old')").Error; err != nil {
		t.Fatalf("写入初始账号失败：%v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- runReadThenWriteTx(sqliteDb)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("先读后写事务返回错误：%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("先读后写事务在单连接下超时，可能出现自我死锁")
	}
}

// TestSQLiteQueryLogging 验证正常缺失不刷日志，真实 SQL 错误仍可见。
func TestSQLiteQueryLogging(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "sql-log")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = output
	t.Cleanup(func() { os.Stdout = previous; _ = output.Close() })
	conn := InitSqlite3(filepath.Join(t.TempDir(), "logging.db"))
	pool, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := conn.Exec("CREATE TABLE logging_probe (id INTEGER PRIMARY KEY)").Error; err != nil {
		t.Fatal(err)
	}
	var row struct{ ID int }
	for range 3 {
		if err := conn.Table("logging_probe").First(&row).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("缺失返回值改变：%v", err)
		}
	}
	data, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "record not found") {
		t.Fatalf("正常缺失仍输出日志：%s", data)
	}
	if err := conn.Exec("SELECT * FROM missing_logging_probe").Error; err == nil {
		t.Fatal("缺失表未返回错误")
	}
	data, err = os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "no such table: missing_logging_probe") {
		t.Fatalf("真实 SQL 错误未记录：%s", data)
	}
}

func TestDatabaseLoggerIgnoresCallerCanceled(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "sql-cancel-log")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = output
	t.Cleanup(func() { os.Stdout = previous; _ = output.Close() })

	conn := InitSqlite3(filepath.Join(t.TempDir(), "cancel-logging.db"))
	pool, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := conn.WithContext(canceledCtx).Exec("SELECT 1").Error; !errors.Is(err, context.Canceled) {
		t.Fatalf("期望返回 context.Canceled，实际为：%v", err)
	}
	if err := conn.Debug().WithContext(canceledCtx).Exec("SELECT 2").Error; !errors.Is(err, context.Canceled) {
		t.Fatalf("Debug 模式下期望返回 context.Canceled，实际为：%v", err)
	}
	data, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "context canceled") || strings.Contains(string(data), "SELECT 1") || strings.Contains(string(data), "SELECT 2") {
		t.Fatalf("调用方取消仍输出了 SQL 日志：%s", data)
	}

	// 调用方上下文未取消时，内部返回 context.Canceled 仍应记录。
	newDatabaseLogger().Trace(t.Context(), time.Now(), func() (string, int64) { return "SELECT internal_cancel_probe", 0 }, context.Canceled)
	data, err = os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "internal_cancel_probe") || !strings.Contains(string(data), "db_test.go:") {
		t.Fatalf("非调用方取消未记录或调用方位置丢失：%s", data)
	}
}

type slowExecConnPool struct {
	gorm.ConnPool
	delay time.Duration
}

func (p *slowExecConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	time.Sleep(p.delay)
	return p.ConnPool.ExecContext(ctx, query, args...)
}

func TestDatabaseLoggerParameterizedQueriesDropsBoundSecrets(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "sql-param-log")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = output
	t.Cleanup(func() { os.Stdout = previous; _ = output.Close() })

	conn := InitSqlite3(filepath.Join(t.TempDir(), "param-logging.db"))
	pool, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	if err := conn.Exec("CREATE TABLE secret_probe (id INTEGER PRIMARY KEY, secret TEXT NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	const (
		errSecret  = "err-plaintext-token-secret-xyz987"
		slowSecret = "slow-plaintext-token-secret-abc654"
	)
	if err := conn.Exec("INSERT INTO secret_probe (id, secret) VALUES (?, ?)", 1, "initial").Error; err != nil {
		t.Fatal(err)
	}

	// 1. SQL 错误路径（主键冲突）：必须记录 SQL 模板，但绝不能输出绑定参数明文。
	if err := conn.Exec("INSERT INTO secret_probe (id, secret) VALUES (?, ?)", 1, errSecret).Error; err == nil {
		t.Fatal("duplicate primary key insert should fail")
	}

	// 2. 慢 SQL 路径（>= 200ms）：通过包装连接池触发真实慢查询日志，验证保留模板且隐藏绑定参数。
	slowDB, err := gorm.Open(sqlite.Dialector{Conn: &slowExecConnPool{ConnPool: pool, delay: 220 * time.Millisecond}}, &gorm.Config{
		SkipDefaultTransaction: true,
		Logger:                 newDatabaseLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := slowDB.Exec("UPDATE secret_probe SET secret = ? WHERE id = ?", slowSecret, 1).Error; err != nil {
		t.Fatalf("slow update failed: %v", err)
	}

	data, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	logged := string(data)
	if !strings.Contains(logged, "INSERT INTO secret_probe") {
		t.Fatalf("SQL error log missing query template:\n%s", logged)
	}
	if !strings.Contains(logged, "SLOW SQL") || !strings.Contains(logged, "UPDATE secret_probe") {
		t.Fatalf("slow SQL log missing SLOW SQL marker or query template:\n%s", logged)
	}
	for _, secret := range []string{errSecret, slowSecret} {
		if strings.Contains(logged, secret) {
			t.Fatalf("newDatabaseLogger() leaked bound secret %q:\n%s", secret, logged)
		}
	}
}

type keepAlivePingStubConnector struct {
	pingFn func(context.Context) error
}

func (c *keepAlivePingStubConnector) Connect(context.Context) (driver.Conn, error) {
	return &keepAlivePingStubConn{pingFn: c.pingFn}, nil
}

func (c *keepAlivePingStubConnector) Driver() driver.Driver { return nil }

type keepAlivePingStubConn struct {
	pingFn func(context.Context) error
}

func (c *keepAlivePingStubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unused")
}
func (c *keepAlivePingStubConn) Close() error                   { return nil }
func (c *keepAlivePingStubConn) Begin() (driver.Tx, error)      { return nil, errors.New("unused") }
func (c *keepAlivePingStubConn) Ping(ctx context.Context) error { return c.pingFn(ctx) }

func TestStopKeepAliveIdempotencyAndKeepAliveResilience(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		StopKeepAlive()
		helpers.AppLogger = oldLogger
	})

	// 未启动时多次调用 StopKeepAlive 必须安全且幂等。
	StopKeepAlive()
	StopKeepAlive()

	// nil Db 与空 gorm.DB 均不应导致 panic。
	startKeepAlive(nil, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	StopKeepAlive()

	startKeepAlive(&gorm.DB{}, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	StopKeepAlive()

	var pings atomic.Int32
	var missingDeadline atomic.Bool
	reachedFour := make(chan struct{})
	var signalOnce sync.Once

	pool := sql.OpenDB(&keepAlivePingStubConnector{
		pingFn: func(ctx context.Context) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > keepAlivePingTimeout+500*time.Millisecond {
				missingDeadline.Store(true)
			}
			n := pings.Add(1)
			switch n {
			case 1:
				return errors.New("transient network error")
			case 2:
				return fmt.Errorf("maintenance: %w", ErrMaintenance)
			default:
				if n >= 4 {
					signalOnce.Do(func() { close(reachedFour) })
				}
				return nil
			}
		},
	})
	defer pool.Close()

	stubDB := &gorm.DB{Config: &gorm.Config{ConnPool: pool}}

	startKeepAlive(stubDB, 5*time.Millisecond)
	select {
	case <-reachedFour:
	case <-time.After(3 * time.Second):
		t.Fatalf("keepGormAlive 在错误或维护状态后意外退出，实际 ping 次数=%d", pings.Load())
	}
	if missingDeadline.Load() {
		t.Fatal("keepGormAlive 未为 PingContext 设置 5 秒超时")
	}

	// 并发与重复调用 StopKeepAlive 必须安全退出且无竞争。
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			StopKeepAlive()
		})
	}
	wg.Wait()
	StopKeepAlive()

	afterStop := pings.Load()
	time.Sleep(25 * time.Millisecond)
	if got := pings.Load(); got != afterStop {
		t.Fatalf("StopKeepAlive 返回后仍有保活 ping 执行：before=%d after=%d", afterStop, got)
	}
}

func TestConnectPostgresClosesPoolAndRedactsPasswordOnFailure(t *testing.T) {
	oldDB, oldLogger := Db, helpers.AppLogger
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	t.Cleanup(func() {
		StopKeepAlive()
		Db, helpers.AppLogger = oldDB, oldLogger
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	var conns sync.WaitGroup
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			attempts.Add(1)
			conns.Go(func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				backend := pgproto3.NewBackend(conn, conn)
				if _, err := backend.ReceiveStartupMessage(); err != nil {
					return
				}
				backend.Send(&pgproto3.ErrorResponse{
					Severity: "FATAL",
					Code:     "28P01",
					Message:  "password authentication failed for user",
				})
				_ = backend.Flush()
			})
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-accepted
		conns.Wait()
	})

	countMaintenancePools := func() int {
		count := 0
		maintenancePools.Range(func(_, _ any) bool {
			count++
			return true
		})
		return count
	}
	beforePools := countMaintenancePools()
	sentinelDB := &gorm.DB{}
	Db = sentinelDB

	password := "secret @:/?%# password"
	cfg := &database.Config{
		Host:         "127.0.0.1",
		Port:         listener.Addr().(*net.TCPAddr).Port,
		User:         "qms_user",
		Password:     password,
		DBName:       "qms_test",
		SSLMode:      "disable",
		MaxOpenConns: 5,
		MaxIdleConns: 2,
	}
	if err := ConnectPostgres(cfg); err == nil {
		t.Fatal("认证失败的连接不应返回 nil")
	}
	if Db != sentinelDB {
		t.Fatal("ConnectPostgres 失败后不应覆盖全局 db.Db 为已关闭连接池")
	}
	if attempts.Load() != 3 {
		t.Fatalf("应重试 3 次，实际尝试 %d 次", attempts.Load())
	}
	if afterPools := countMaintenancePools(); afterPools != beforePools {
		t.Fatalf("失败重连泄漏了维护连接池：before=%d after=%d", beforePools, afterPools)
	}
	logs := logBuf.String()
	if strings.Contains(logs, password) || strings.Contains(logs, "password=") {
		t.Fatalf("连接失败日志泄露了密码：%s", logs)
	}
	if !strings.Contains(logs, SafePostgresSummary(*cfg)) {
		t.Fatalf("连接日志缺少安全摘要 %q：%s", SafePostgresSummary(*cfg), logs)
	}
}
