package app

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

const (
	requestStatQueueSize     = 2048
	requestStatBatchSize     = 256
	requestStatFlushInterval = 500 * time.Millisecond
)

const requestStatPostgresInsertSQL = `INSERT INTO request_stats (
	created_at,
	updated_at,
	requested_at,
	url,
	method,
	duration_ms,
	is_throttled,
	account_id
)
SELECT
	u.created_at,
	u.updated_at,
	u.requested_at,
	u.url,
	u.method,
	u.duration_ms,
	u.is_throttled,
	u.account_id
FROM unnest(
	$1::bigint[],
	$2::bigint[],
	$3::bigint[],
	$4::text[],
	$5::text[],
	$6::bigint[],
	$7::boolean[],
	$8::bigint[]
) AS u(
	created_at,
	updated_at,
	requested_at,
	url,
	method,
	duration_ms,
	is_throttled,
	account_id
)`

type requestStatBatchSaver func([]*models.RequestStat) error

// RequestStatWriter 将 115 请求统计放入有界队列，由单个 worker 批量写入数据库。
// 统计数据用于监控展示，队列满时允许丢弃，不能阻塞 115 请求 worker。
type RequestStatWriter struct {
	queue         chan *models.RequestStat
	batchSize     int
	flushInterval time.Duration
	saveBatch     requestStatBatchSaver
	stop          chan struct{}
	closed        atomic.Bool
	dropped       atomic.Uint64
	closeOnce     sync.Once
	enqueueMu     sync.RWMutex
	workerWG      sync.WaitGroup
}

// NewRequestStatWriter 创建默认配置的请求统计写入器。
func NewRequestStatWriter() *RequestStatWriter {
	return newRequestStatWriter(
		requestStatQueueSize,
		requestStatBatchSize,
		requestStatFlushInterval,
		saveRequestStatBatch,
	)
}

func newRequestStatWriter(queueSize, batchSize int, flushInterval time.Duration, saveBatch requestStatBatchSaver) *RequestStatWriter {
	if queueSize <= 0 {
		queueSize = 1
	}
	if batchSize <= 0 {
		batchSize = 1
	}
	if flushInterval <= 0 {
		flushInterval = time.Second
	}
	if saveBatch == nil {
		saveBatch = saveRequestStatBatch
	}

	writer := &RequestStatWriter{
		queue:         make(chan *models.RequestStat, queueSize),
		batchSize:     batchSize,
		flushInterval: flushInterval,
		saveBatch:     saveBatch,
		stop:          make(chan struct{}),
	}
	writer.workerWG.Add(1)
	go writer.run()
	return writer
}

// Enqueue 非阻塞地提交一条请求统计（requestTime 为 UTC Unix 毫秒，duration 为毫秒），方法签名与 v115open.RequestStatSaver 兼容。
func (w *RequestStatWriter) Enqueue(requestTime int64, url, method string, duration int64, isThrottled bool) {
	if w == nil {
		return
	}
	w.enqueueMu.RLock()
	defer w.enqueueMu.RUnlock()
	if w.closed.Load() {
		return
	}

	stat := &models.RequestStat{
		RequestTime: requestTime,
		URL:         url,
		Method:      method,
		Duration:    duration,
		IsThrottled: isThrottled,
		AccountID:   0, // 可以后续扩展传入账号 ID
	}
	select {
	case w.queue <- stat:
	default:
		w.dropped.Add(1)
	}
}

// DroppedCount 返回队列已丢弃的统计数量，供关闭时日志和运行时观测使用。
func (w *RequestStatWriter) DroppedCount() uint64 {
	if w == nil {
		return 0
	}
	return w.dropped.Load()
}

// Close 停止 worker，并在退出前尽量写完队列中已经接收的统计。
func (w *RequestStatWriter) Close() {
	if w == nil {
		return
	}
	w.closeOnce.Do(func() {
		w.enqueueMu.Lock()
		w.closed.Store(true)
		w.enqueueMu.Unlock()
		close(w.stop)
		w.workerWG.Wait()

		if dropped := w.DroppedCount(); dropped > 0 && helpers.V115Log != nil {
			helpers.V115Log.Warnf("115 请求统计队列已丢弃 %d 条记录", dropped)
		}
	})
}

func (w *RequestStatWriter) run() {
	defer w.workerWG.Done()

	ticker := time.NewTicker(w.flushInterval)
	defer ticker.Stop()

	batch := make([]*models.RequestStat, 0, w.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		pending := batch
		batch = make([]*models.RequestStat, 0, w.batchSize)
		if err := w.saveBatch(pending); err != nil && helpers.V115Log != nil {
			helpers.V115Log.Errorf("批量写入 115 请求统计失败（%d 条）：%v", len(pending), err)
		}
	}
	drain := func() {
		for {
			select {
			case stat := <-w.queue:
				batch = append(batch, stat)
				if len(batch) >= w.batchSize {
					flush()
				}
			default:
				flush()
				return
			}
		}
	}

	for {
		select {
		case stat := <-w.queue:
			batch = append(batch, stat)
			if len(batch) >= w.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-w.stop:
			drain()
			return
		}
	}
}

func saveRequestStatBatch(stats []*models.RequestStat) error {
	if len(stats) == 0 {
		return nil
	}
	if db.Db == nil {
		return fmt.Errorf("数据库尚未初始化")
	}
	return saveRequestStatBatchWithDB(db.Db, stats, helpers.NowUnixMilli())
}

func saveRequestStatBatchWithDB(conn *gorm.DB, stats []*models.RequestStat, nowMs int64) error {
	if len(stats) == 0 {
		return nil
	}
	if conn.Dialector != nil && conn.Dialector.Name() == "postgres" {
		return saveRequestStatBatchPostgres(conn, stats, nowMs)
	}
	return saveRequestStatBatchSQLite(conn, stats, nowMs)
}

func saveRequestStatBatchPostgres(conn *gorm.DB, stats []*models.RequestStat, nowMs int64) error {
	return conn.Transaction(func(tx *gorm.DB) error {
		// 请求统计属于有界可丢弃监控数据，局部关闭同步提交等待仅作用于当前短事务。
		if err := tx.Exec("SET LOCAL synchronous_commit = off").Error; err != nil {
			return err
		}
		for start := 0; start < len(stats); start += requestStatBatchSize {
			batch := stats[start:min(start+requestStatBatchSize, len(stats))]
			n := len(batch)
			createdAts := make([]int64, n)
			updatedAts := make([]int64, n)
			requestedAts := make([]int64, n)
			urls := make([]string, n)
			methods := make([]string, n)
			durations := make([]int64, n)
			throttleds := make([]bool, n)
			accountIDs := make([]int64, n)
			for i, stat := range batch {
				createdAt := stat.CreatedAt
				if createdAt == 0 {
					createdAt = nowMs
				}
				updatedAt := stat.UpdatedAt
				if updatedAt == 0 {
					updatedAt = nowMs
				}
				requestedAt := stat.RequestTime
				if requestedAt == 0 {
					requestedAt = nowMs
				}
				createdAts[i] = createdAt
				updatedAts[i] = updatedAt
				requestedAts[i] = requestedAt
				urls[i] = stat.URL
				methods[i] = stat.Method
				durations[i] = stat.Duration
				throttleds[i] = stat.IsThrottled
				accountIDs[i] = int64(stat.AccountID)
			}
			if err := tx.Exec(
				requestStatPostgresInsertSQL,
				createdAts,
				updatedAts,
				requestedAts,
				urls,
				methods,
				durations,
				throttleds,
				accountIDs,
			).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func saveRequestStatBatchSQLite(conn *gorm.DB, stats []*models.RequestStat, nowMs int64) error {
	for start := 0; start < len(stats); start += requestStatBatchSize {
		batch := stats[start:min(start+requestStatBatchSize, len(stats))]
		query, args := buildRequestStatInsertSQL(batch, nowMs)
		if err := conn.Exec(query, args...).Error; err != nil {
			return err
		}
	}
	return nil
}

func buildRequestStatInsertSQL(batch []*models.RequestStat, nowMs int64) (string, []any) {
	const prefix = "INSERT INTO request_stats (created_at, updated_at, requested_at, url, method, duration_ms, is_throttled, account_id) VALUES "
	const tuple = "(?, ?, ?, ?, ?, ?, ?, ?)"
	var b strings.Builder
	b.Grow(len(prefix) + len(batch)*(len(tuple)+2))
	b.WriteString(prefix)
	args := make([]any, 0, len(batch)*8)
	for i, stat := range batch {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(tuple)
		createdAt := stat.CreatedAt
		if createdAt == 0 {
			createdAt = nowMs
		}
		updatedAt := stat.UpdatedAt
		if updatedAt == 0 {
			updatedAt = nowMs
		}
		requestedAt := stat.RequestTime
		if requestedAt == 0 {
			requestedAt = nowMs
		}
		args = append(args,
			createdAt,
			updatedAt,
			requestedAt,
			stat.URL,
			stat.Method,
			stat.Duration,
			stat.IsThrottled,
			stat.AccountID,
		)
	}
	return b.String(), args
}
