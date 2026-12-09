package models

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db/sqlite"
)

type embySnapshotSQLRecorder struct {
	logger.Interface
	mu   sync.Mutex
	sqls []string
}

func (r *embySnapshotSQLRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	r.mu.Lock()
	r.sqls = append(r.sqls, sql)
	r.mu.Unlock()
}

func (r *embySnapshotSQLRecorder) reset() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sqls
	r.sqls = nil
	return out
}

func TestEmbyLockIndexStateSteadyStateNoRedundantWrites(t *testing.T) {
	recorder := &embySnapshotSQLRecorder{Interface: logger.Default.LogMode(logger.Silent)}
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: recorder})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := conn.AutoMigrate(&EmbyIndexState{}); err != nil {
		t.Fatal(err)
	}

	// 非法服务类型应直接拒绝且不发任何 SQL。
	recorder.reset()
	if err := conn.Transaction(func(tx *gorm.DB) error {
		_, err := LockEmbyIndexStateTx(tx, MediaServerType("invalid"))
		return err
	}); err == nil {
		t.Fatal("expected error for invalid media server type")
	}
	if sqls := recorder.reset(); len(sqls) != 0 {
		t.Fatalf("invalid kind emitted SQL: %v", sqls)
	}

	// 冷启动首次加锁应自动初始化 Emby 行，且不执行 revision + 0 脏写。
	var initial *EmbyIndexState
	if err := conn.Transaction(func(tx *gorm.DB) error {
		var err error
		initial, err = LockEmbyIndexStateTx(tx, MediaServerEmby)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if initial == nil || initial.ID == 0 || initial.MediaServerType != MediaServerEmby {
		t.Fatalf("unexpected initial state: %+v", initial)
	}
	coldSQLs := recorder.reset()
	for _, sql := range coldSQLs {
		if strings.Contains(strings.ToLower(sql), "update ") {
			t.Fatalf("cold LockEmbyIndexStateTx executed unexpected UPDATE: %s", sql)
		}
	}

	// 稳态调用仅允许 1 条 SELECT（零 INSERT、零 UPDATE revision + 0）。
	var steady *EmbyIndexState
	if err := conn.Transaction(func(tx *gorm.DB) error {
		var err error
		steady, err = LockEmbyIndexStateTx(tx, MediaServerEmby)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if steady == nil || steady.ID != initial.ID || steady.MediaServerType != MediaServerEmby {
		t.Fatalf("unexpected steady state: %+v", steady)
	}
	steadySQLs := recorder.reset()
	if len(steadySQLs) != 1 {
		t.Fatalf("steady LockEmbyIndexStateTx executed %d SQLs, want 1: %v", len(steadySQLs), steadySQLs)
	}
	lower := strings.ToLower(steadySQLs[0])
	if !strings.HasPrefix(strings.TrimSpace(lower), "select ") || strings.Contains(lower, "insert ") || strings.Contains(lower, "update ") {
		t.Fatalf("steady LockEmbyIndexStateTx SQL = %q, want single SELECT", steadySQLs[0])
	}

	// 双端隔离：Jellyfin 独立初始化，不影响 Emby。
	var jellyfin *EmbyIndexState
	if err := conn.Transaction(func(tx *gorm.DB) error {
		var err error
		jellyfin, err = LockEmbyIndexStateTx(tx, MediaServerJellyfin)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if jellyfin == nil || jellyfin.ID == initial.ID || jellyfin.MediaServerType != MediaServerJellyfin {
		t.Fatalf("unexpected jellyfin state: %+v", jellyfin)
	}
	recorder.reset()
	if err := conn.Transaction(func(tx *gorm.DB) error {
		_, err := LockEmbyIndexStateTx(tx, MediaServerJellyfin)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if sqls := recorder.reset(); len(sqls) != 1 {
		t.Fatalf("steady jellyfin LockEmbyIndexStateTx executed %d SQLs, want 1: %v", len(sqls), sqls)
	}
}
