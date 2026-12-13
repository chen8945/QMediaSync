package app

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/models"
)

func TestNewRequestStatWriterUsesConfiguredQueueCapacity(t *testing.T) {
	writer := NewRequestStatWriter()
	writer.Close()

	if got := cap(writer.queue); got != 2048 {
		t.Fatalf("默认请求统计队列容量 = %d，期望 2048", got)
	}
	if got := writer.batchSize; got != 256 {
		t.Fatalf("默认请求统计批大小 = %d，期望 256", got)
	}
}

func TestRequestStatWriterFlushesQueuedStatsInBatches(t *testing.T) {
	var mu sync.Mutex
	var batches [][]models.RequestStat

	writer := newRequestStatWriter(8, 2, time.Hour, func(stats []*models.RequestStat) error {
		batch := make([]models.RequestStat, len(stats))
		for i, stat := range stats {
			batch[i] = *stat
		}
		mu.Lock()
		batches = append(batches, batch)
		mu.Unlock()
		return nil
	})

	for i := int64(1); i <= 5; i++ {
		writer.Enqueue(i, "/api/test", "GET", i*10, false)
	}
	writer.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 3 {
		t.Fatalf("批量写入次数 = %d，期望 3", len(batches))
	}
	if len(batches[0]) != 2 || len(batches[1]) != 2 || len(batches[2]) != 1 {
		t.Fatalf("批量大小 = [%d %d %d]，期望 [2 2 1]", len(batches[0]), len(batches[1]), len(batches[2]))
	}
	if got := writer.DroppedCount(); got != 0 {
		t.Fatalf("正常队列容量下丢弃数量 = %d，期望 0", got)
	}
}

func TestRequestStatWriterDropsWhenQueueIsFull(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	writer := newRequestStatWriter(1, 1, time.Hour, func([]*models.RequestStat) error {
		once.Do(func() { close(started) })
		<-release
		return nil
	})

	writer.Enqueue(1, "/api/test", "GET", 1, false)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("统计 worker 未开始处理首条记录")
	}

	writer.Enqueue(2, "/api/test", "GET", 2, false)
	writer.Enqueue(3, "/api/test", "GET", 3, false)
	if got := writer.DroppedCount(); got != 1 {
		t.Fatalf("队列满时丢弃数量 = %d，期望 1", got)
	}

	close(release)
	writer.Close()
}

func TestRequestStatWriterPersistsStats(t *testing.T) {
	oldDB := db.Db
	testDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "request-stats.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开请求统计测试数据库失败: %v", err)
	}
	db.Db = testDB
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取请求统计测试连接失败: %v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
	})
	if err := db.Db.AutoMigrate(&models.RequestStat{}); err != nil {
		t.Fatalf("创建请求统计表失败: %v", err)
	}

	writer := NewRequestStatWriter()
	writer.Enqueue(1_800_000_000_123, "/api/test", "GET", 42, true)
	writer.Enqueue(1_800_000_001_456, "/api/test", "POST", 84, false)
	writer.Close()

	var stats []models.RequestStat
	if err := db.Db.Order("requested_at ASC").Find(&stats).Error; err != nil {
		t.Fatalf("读取批量写入的请求统计失败: %v", err)
	}
	if len(stats) != 2 {
		t.Fatalf("批量写入统计数量 = %d，期望 2", len(stats))
	}
	if stats[0].RequestTime != 1_800_000_000_123 || stats[0].Duration != 42 || !stats[0].IsThrottled || stats[0].CreatedAt < 1_000_000_000_000 || stats[0].UpdatedAt < 1_000_000_000_000 {
		t.Fatalf("首条请求统计内容错误: %#v", stats[0])
	}
	if stats[1].RequestTime != 1_800_000_001_456 || stats[1].Method != "POST" || stats[1].IsThrottled || stats[1].CreatedAt < 1_000_000_000_000 || stats[1].UpdatedAt < 1_000_000_000_000 {
		t.Fatalf("第二条请求统计内容错误: %#v", stats[1])
	}

	const fixedNowMs int64 = 1_800_000_099_789
	explicitBatch := []*models.RequestStat{
		{
			RequestTime: 1_800_000_002_000,
			URL:         "/api/default-ts",
			Method:      "GET",
			Duration:    10,
		},
		{
			BaseModel: models.BaseModel{
				CreatedAt: 1_700_000_111_222,
				UpdatedAt: 1_700_000_333_444,
			},
			RequestTime: 1_800_000_003_000,
			URL:         "/api/explicit-ts",
			Method:      "POST",
			Duration:    20,
		},
	}
	if err := saveRequestStatBatchWithDB(db.Db, explicitBatch, fixedNowMs); err != nil {
		t.Fatalf("显式毫秒批写入失败: %v", err)
	}
	var savedDefault, savedExplicit models.RequestStat
	if err := db.Db.Where("url = ?", "/api/default-ts").First(&savedDefault).Error; err != nil {
		t.Fatal(err)
	}
	if savedDefault.CreatedAt != fixedNowMs || savedDefault.UpdatedAt != fixedNowMs {
		t.Fatalf("零时间戳应补写显式毫秒值 %d: %#v", fixedNowMs, savedDefault)
	}
	if err := db.Db.Where("url = ?", "/api/explicit-ts").First(&savedExplicit).Error; err != nil {
		t.Fatal(err)
	}
	if savedExplicit.CreatedAt != 1_700_000_111_222 || savedExplicit.UpdatedAt != 1_700_000_333_444 || savedExplicit.RequestTime != 1_800_000_003_000 {
		t.Fatalf("显式毫秒时间戳未被原样保留: %#v", savedExplicit)
	}
}

func TestRequestStatWriterLargeBatchSQLiteAndNoReturning(t *testing.T) {
	oldDB := db.Db
	testDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "request-stats-large.db")), &gorm.Config{
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatalf("打开请求统计测试数据库失败: %v", err)
	}
	db.Db = testDB
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取请求统计测试连接失败: %v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
	})
	if err := db.Db.AutoMigrate(&models.RequestStat{}); err != nil {
		t.Fatalf("创建请求统计表失败: %v", err)
	}

	var executedSQL []string
	if err := testDB.Callback().Raw().After("gorm:raw").Register("test:capture_request_stat_sql", func(tx *gorm.DB) {
		executedSQL = append(executedSQL, tx.Statement.SQL.String())
	}); err != nil {
		t.Fatal(err)
	}

	const total = 300
	writer := NewRequestStatWriter()
	for i := range total {
		writer.Enqueue(1_800_000_000_000+int64(i), "/api/open115/file", "GET", int64(i+1), i%10 == 0)
	}
	writer.Close()

	var count int64
	if err := db.Db.Model(&models.RequestStat{}).Count(&count).Error; err != nil {
		t.Fatalf("统计请求记录失败: %v", err)
	}
	if count != total {
		t.Fatalf("大批量写入统计数量 = %d，期望 %d", count, total)
	}
	if len(executedSQL) == 0 {
		t.Fatal("未捕获到统计写入 SQL")
	}
	for _, sqlText := range executedSQL {
		upper := strings.ToUpper(sqlText)
		if strings.Contains(upper, "RETURNING") {
			t.Fatalf("统计写入不应包含无用的 RETURNING 子句: %s", sqlText)
		}
		if strings.Contains(upper, "SET LOCAL") {
			t.Fatalf("SQLite 统计写入不应发送 SET LOCAL: %s", sqlText)
		}
	}
	if strings.Contains(strings.ToUpper(requestStatPostgresInsertSQL), "RETURNING") {
		t.Fatalf("PostgreSQL 统计写入 SQL 不应包含 RETURNING: %s", requestStatPostgresInsertSQL)
	}
}
