package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

func maintenanceTestDB(t *testing.T) (*gorm.DB, *sql.DB) {
	t.Helper()
	database := InitSqlite3(filepath.Join(t.TempDir(), "maintenance.db"))
	pool, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := database.Exec("CREATE TABLE maintenance_items (id INTEGER PRIMARY KEY, value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	return database, pool
}

func waitMaintenanceBlocked(t *testing.T, database *gorm.DB) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for !IsMaintenance(database) {
		select {
		case <-deadline:
			t.Fatal("maintenance did not close admission")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestMaintenanceWaitsForTransactionsAndRejectsStaleWriters(t *testing.T) {
	database, pool := maintenanceTestDB(t)
	stmt, err := pool.Prepare("INSERT INTO maintenance_items (value) VALUES (?)")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	tx, err := pool.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO maintenance_items (value) VALUES ('old transaction')"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		maintenance *Maintenance
		err         error
	}
	finished := make(chan result, 1)
	go func() { m, err := BeginMaintenance(t.Context(), database); finished <- result{m, err} }()
	waitMaintenanceBlocked(t, database)
	select {
	case <-finished:
		t.Fatal("maintenance did not wait for open transaction")
	default:
	}
	// 维护等候期间，已经获得许可的事务必须能继续完成。
	if _, err := tx.Exec("UPDATE maintenance_items SET value='finished'"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var maintenance *Maintenance
	select {
	case result := <-finished:
		if result.err != nil {
			t.Fatal(result.err)
		}
		maintenance = result.maintenance
	case <-time.After(5 * time.Second):
		t.Fatal("maintenance deadlocked on SQLite single connection")
	}
	for name, write := range map[string]func() error{
		"gorm": func() error { return database.Exec("INSERT INTO maintenance_items (value) VALUES ('stale')").Error },
		"raw sql": func() error {
			_, err := pool.Exec("INSERT INTO maintenance_items (value) VALUES ('stale')")
			return err
		},
		"prepared statement": func() error { _, err := stmt.Exec("stale"); return err },
		"query row": func() error {
			var value string
			return pool.QueryRow("SELECT value FROM maintenance_items").Scan(&value)
		},
		"begin": func() error { _, err := pool.Begin(); return err },
	} {
		t.Run(name, func(t *testing.T) {
			if err := write(); !errors.Is(err, ErrMaintenance) {
				t.Fatalf("stale operation error=%v", err)
			}
		})
	}
	if err := maintenance.Database().Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DELETE FROM maintenance_items").Error; err != nil {
			return err
		}
		return tx.Exec("INSERT INTO maintenance_items (value) VALUES ('restored')").Error
	}); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := maintenance.Database().Raw("SELECT value FROM maintenance_items").Scan(&value).Error; err != nil || value != "restored" {
		t.Fatalf("value=%q err=%v", value, err)
	}
	if !IsMaintenance(database) {
		t.Fatal("restore transaction reopened ordinary SQL")
	}
}

func TestMaintenanceWaitsForRowsUntilClose(t *testing.T) {
	database, pool := maintenanceTestDB(t)
	if _, err := pool.Exec("INSERT INTO maintenance_items (value) VALUES ('one'), ('two')"); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query("SELECT * FROM maintenance_items")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	finished := make(chan error, 1)
	go func() { _, err := BeginMaintenance(t.Context(), database); finished <- err }()
	waitMaintenanceBlocked(t, database)
	select {
	case <-finished:
		t.Fatal("maintenance entered while rows were open")
	default:
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rows close did not release maintenance wait")
	}
}

func TestMaintenanceTimeoutKeepsGateClosed(t *testing.T) {
	database, pool := maintenanceTestDB(t)
	tx, err := pool.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err = BeginMaintenance(ctx, database)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := database.Exec("INSERT INTO maintenance_items (value) VALUES ('late')").Error; !errors.Is(err, ErrMaintenance) {
		t.Fatalf("timed out maintenance released gate: %v", err)
	}
}

func TestMaintenanceWaitsForDependentFileOperation(t *testing.T) {
	database, _ := maintenanceTestDB(t)
	release, err := AcquireOperation(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	done := make(chan error, 1)
	go func() { _, err := BeginMaintenance(t.Context(), database); done <- err }()
	waitMaintenanceBlocked(t, database)
	if _, err := AcquireOperation(t.Context(), database); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("new lease: %v", err)
	}
	select {
	case <-done:
		t.Fatal("maintenance passed active file operation")
	default:
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("maintenance did not drain file operation")
	}
}

func TestRuntimeRequestMaintenanceGate(t *testing.T) {
	t.Cleanup(ResetRuntimeRequestsForTest)
	release, ok := AcquireRuntimeRequest()
	if !ok {
		t.Fatal("正常状态下应允许准入运行时请求")
	}
	BlockRuntimeRequests()
	if lateRelease, lateOK := AcquireRuntimeRequest(); lateOK {
		lateRelease()
		t.Fatal("门禁关闭后不应准入新请求")
	}
	drained := make(chan error, 1)
	go func() {
		drained <- DrainRuntimeRequests(t.Context())
	}()
	select {
	case err := <-drained:
		t.Fatalf("活跃请求未释放前不应提前排空：err=%v", err)
	case <-time.After(20 * time.Millisecond):
	}
	release()
	release() // 幂等重复释放不得导致计数下溢
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("排空运行时请求失败：%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("释放全部请求后排空未返回")
	}
}

func TestMaintenanceGateHotPathZeroAllocAndConcurrentDrain(t *testing.T) {
	gate := &maintenanceGate{}
	ctx := t.Context()

	// 非维护态热路径 enter/leave 必须零分配，且绝不创建 drained 通道。
	allocs := testing.AllocsPerRun(200, func() {
		if err := gate.enter(ctx); err != nil {
			t.Fatal(err)
		}
		gate.leave()
	})
	if allocs != 0 {
		t.Fatalf("非维护态 maintenanceGate.enter/leave 期望 0 allocs，实际 %.2f", allocs)
	}
	if gate.changed != nil {
		t.Fatal("非维护态不应分配 changed 通道")
	}

	// 并发多操作排空：仅当最后一个活跃操作释放后，BeginMaintenance 才返回。
	database, _ := maintenanceTestDB(t)
	const workers = 16
	releases := make([]func(), workers)
	for i := range workers {
		release, err := AcquireOperation(ctx, database)
		if err != nil {
			t.Fatal(err)
		}
		releases[i] = release
	}

	done := make(chan error, 1)
	go func() {
		_, err := BeginMaintenance(ctx, database)
		done <- err
	}()
	waitMaintenanceBlocked(t, database)

	// 先释放前 workers-1 个操作，维护门禁仍必须阻塞等待最后一个操作退出。
	var wg sync.WaitGroup
	for i := range workers - 1 {
		idx := i
		wg.Go(func() {
			releases[idx]()
			releases[idx]() // 幂等重复释放不得导致计数下溢
		})
	}
	wg.Wait()

	select {
	case err := <-done:
		t.Fatalf("仍有 1 个活跃操作未释放时 BeginMaintenance 提前返回：err=%v", err)
	case <-time.After(20 * time.Millisecond):
	}

	// 释放最后一个操作，排空必须立刻完成。
	releases[workers-1]()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("排空多个并发操作失败：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("最后一个操作释放后 BeginMaintenance 未唤醒")
	}
}

func TestMaintenanceConnUnwrapDriverConn(t *testing.T) {
	_, pool := maintenanceTestDB(t)
	sqlConn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sqlConn.Close()

	if err := sqlConn.Raw(func(driverConn any) error {
		mc, ok := driverConn.(*maintenanceConn)
		if !ok {
			t.Fatalf("期望 driverConn 为 *maintenanceConn，实际为 %T", driverConn)
		}
		if mc.Unwrap() == nil || mc.Unwrap() != mc.Conn {
			t.Fatal("maintenanceConn.Unwrap() 未返回底层驱动连接")
		}
		unwrapped := UnwrapDriverConn(driverConn)
		if _, stillWrapped := unwrapped.(*maintenanceConn); stillWrapped {
			t.Fatal("UnwrapDriverConn 未解包 maintenanceConn")
		}
		if unwrapped != mc.Conn {
			t.Fatalf("UnwrapDriverConn 返回 %T，期望底层连接 %T", unwrapped, mc.Conn)
		}
		// 嵌套包装与 nil/裸连接边界测试。
		nested := &maintenanceConn{Conn: mc}
		if UnwrapDriverConn(nested) != mc.Conn {
			t.Fatal("UnwrapDriverConn 未逐层解包嵌套包装")
		}
		empty := &maintenanceConn{}
		if UnwrapDriverConn(empty) != empty {
			t.Fatal("底层为 nil 时 UnwrapDriverConn 应返回当前连接")
		}
		var plain driver.Conn = mc.Conn
		if UnwrapDriverConn(plain) != plain {
			t.Fatal("裸连接不应被改写")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type valueCountingContext struct {
	context.Context
	calls atomic.Int64
}

func (c *valueCountingContext) Value(key any) any {
	c.calls.Add(1)
	return c.Context.Value(key)
}

func TestMaintenanceGateEnterFastAndExemptPaths(t *testing.T) {
	gate := &maintenanceGate{}
	fastCtx := &valueCountingContext{Context: t.Context()}

	// 非维护态快路径不应调用 ctx.Value。
	for range 10 {
		if err := gate.enter(fastCtx); err != nil {
			t.Fatalf("非维护态 enter 失败: %v", err)
		}
		gate.leave()
	}
	if got := fastCtx.calls.Load(); got != 0 {
		t.Fatalf("非维护态快路径不应查询 ctx.Value，实际调用 %d 次", got)
	}
	if gate.active != 0 {
		t.Fatalf("快路径释放后 active = %d，期望 0", gate.active)
	}

	// 进入维护态后，按需检查维护豁免标记。
	owner := &Maintenance{gate: gate}
	gate.blocked = true
	gate.owner = owner

	if err := gate.enter(nil); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("维护态 nil context 应返回 ErrMaintenance，实际为 %v", err)
	}

	unexemptCtx := &valueCountingContext{Context: t.Context()}
	if err := gate.enter(unexemptCtx); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("维护态普通 context 应返回 ErrMaintenance，实际为 %v", err)
	}
	if unexemptCtx.calls.Load() != 1 {
		t.Fatalf("维护态普通 context 应检查一次 ctx.Value，实际 %d 次", unexemptCtx.calls.Load())
	}

	foreignCtx := &valueCountingContext{
		Context: context.WithValue(t.Context(), maintenanceContextKey{}, &Maintenance{gate: gate}),
	}
	if err := gate.enter(foreignCtx); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("非当前 owner 的维护上下文应返回 ErrMaintenance，实际为 %v", err)
	}
	if foreignCtx.calls.Load() != 1 {
		t.Fatalf("非当前 owner 应检查一次 ctx.Value，实际 %d 次", foreignCtx.calls.Load())
	}

	exemptCtx := &valueCountingContext{
		Context: context.WithValue(t.Context(), maintenanceContextKey{}, owner),
	}
	if err := gate.enter(exemptCtx); err != nil {
		t.Fatalf("当前维护 owner 上下文应豁免通过，实际为 %v", err)
	}
	if exemptCtx.calls.Load() != 1 {
		t.Fatalf("豁免上下文应检查一次 ctx.Value，实际 %d 次", exemptCtx.calls.Load())
	}
	if gate.active != 1 {
		t.Fatalf("豁免进入后 active = %d，期望 1", gate.active)
	}
	gate.leave()
	if gate.active != 0 {
		t.Fatalf("豁免退出后 active = %d，期望 0", gate.active)
	}
}

type stubDriverConnector struct{}

func (stubDriverConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("not implemented")
}

func (stubDriverConnector) Driver() driver.Driver { return nil }

type stubCloserConnector struct {
	stubDriverConnector
	closeErr   error
	closeCalls atomic.Int64
}

func (c *stubCloserConnector) Close() error {
	c.closeCalls.Add(1)
	return c.closeErr
}

func TestMaintenanceConnectorCloseForwardsCloser(t *testing.T) {
	var _ io.Closer = (*maintenanceConnector)(nil)

	t.Run("forwards_nil_error", func(t *testing.T) {
		inner := &stubCloserConnector{}
		mc := &maintenanceConnector{connector: inner}
		if err := mc.Close(); err != nil {
			t.Fatalf("Close 返回意外错误: %v", err)
		}
		if got := inner.closeCalls.Load(); got != 1 {
			t.Fatalf("底层 Close 调用次数 = %d，期望 1", got)
		}
	})

	t.Run("forwards_close_error", func(t *testing.T) {
		wantErr := errors.New("connector close failed")
		inner := &stubCloserConnector{closeErr: wantErr}
		mc := &maintenanceConnector{connector: inner}
		if err := mc.Close(); !errors.Is(err, wantErr) {
			t.Fatalf("Close 错误 = %v，期望 %v", err, wantErr)
		}
		if got := inner.closeCalls.Load(); got != 1 {
			t.Fatalf("底层 Close 调用次数 = %d，期望 1", got)
		}
	})

	t.Run("non_closer_and_nil_return_nil", func(t *testing.T) {
		if err := (&maintenanceConnector{connector: stubDriverConnector{}}).Close(); err != nil {
			t.Fatalf("非 io.Closer 底层连接器 Close 应返回 nil，实际 %v", err)
		}
		if err := (&maintenanceConnector{}).Close(); err != nil {
			t.Fatalf("nil 底层连接器 Close 应返回 nil，实际 %v", err)
		}
	})

	t.Run("sql_db_close_invokes_connector_close", func(t *testing.T) {
		inner := &stubCloserConnector{}
		pool := sql.OpenDB(&maintenanceConnector{connector: inner, gate: &maintenanceGate{}})
		if err := pool.Close(); err != nil {
			t.Fatalf("sql.DB.Close 失败: %v", err)
		}
		if got := inner.closeCalls.Load(); got != 1 {
			t.Fatalf("sql.DB.Close 应触发底层 connector.Close 1 次，实际 %d 次", got)
		}
	})
}
