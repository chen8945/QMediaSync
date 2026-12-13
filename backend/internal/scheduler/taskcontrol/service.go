package taskcontrol

import (
	"context"
	"fmt"
	"sync"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	synccron "qmediasync/internal/scheduler/cron"
)

// Receipt 区分队列受理和逐目录拒绝，不表示任务已成功执行。
type Receipt struct {
	Accepted []uint
	Rejected map[uint]string
}

// Path 是控制入口需要的目录快照。
type Path struct {
	ID                                    uint   // 目录配置 ID。
	Source, Target, SourceType, MediaType string // 原始路径、目标路径、来源平台和媒体类型。
	UpdatedAt                             int64  // 目录更新时间，Unix 毫秒。
	Status                                int    // 队列状态：空闲、等待或运行中。
}
type batch struct {
	mu                                                         sync.Mutex
	pending, succeeded, failed, partial, incomplete, cancelled int
	rejected, accepted                                         int
	sealed                                                     bool
	kind                                                       synccron.SyncTaskType
}

// Service 受理任务并在独立、有界的发送路径汇总真实结果。
type Service struct {
	mu      sync.Mutex
	batches map[*batch]struct{}
	stopped bool
	wake    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	notify  func(context.Context, *notification.Notification) error
}

// New 创建命令任务拥有者；汇总沿用现有 SystemAlert 规则。
func New(notify func(context.Context, *notification.Notification) error) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{batches: make(map[*batch]struct{}), wake: make(chan struct{}, 1), ctx: ctx, cancel: cancel, done: make(chan struct{}), notify: notify}
	go s.run()
	return s
}

// EnqueueSync 与 HTTP 共用队列构造，拒绝不会改变目录的全量状态。
func EnqueueSync(path *models.SyncPath, full bool, complete func(synccron.TaskOutcome)) error {
	return synccron.AddNewSyncTask(&synccron.NewSyncTask{ID: path.ID, AccountId: path.AccountId, SourceType: path.SourceType, TaskType: synccron.SyncTaskTypeStrm, ForceFull: full, OnComplete: complete})
}

// EnqueueScrape 与 HTTP 共用刮削受理。
func EnqueueScrape(path *models.ScrapePath, complete func(synccron.TaskOutcome)) error {
	return synccron.AddNewSyncTask(&synccron.NewSyncTask{ID: path.ID, AccountId: path.AccountId, SourceType: path.SourceType, TaskType: synccron.SyncTaskTypeScrape, OnComplete: complete})
}

// Submit 按 ID 或全部目录受理；最多保留 128 个尚未发送汇总的批次。
func (s *Service) Submit(ctx context.Context, kind synccron.SyncTaskType, id uint, full bool) (Receipt, error) {
	receipt := Receipt{Rejected: make(map[uint]string)}
	b := &batch{kind: kind}
	s.mu.Lock()
	if s.stopped || len(s.batches) >= 128 {
		s.mu.Unlock()
		return receipt, fmt.Errorf("命令任务汇总繁忙或已停止，请稍后重试")
	}
	s.batches[b] = struct{}{}
	s.mu.Unlock()
	accepted := false
	defer func() {
		b.mu.Lock()
		b.sealed = true
		b.mu.Unlock()
		if !accepted {
			s.mu.Lock()
			delete(s.batches, b)
			s.mu.Unlock()
		}
		s.signal()
	}()
	submit := func(id uint, enqueue func(func(synccron.TaskOutcome)) error) {
		b.mu.Lock()
		b.pending++
		b.mu.Unlock()
		err := enqueue(func(outcome synccron.TaskOutcome) {
			b.mu.Lock()
			b.pending--
			switch outcome {
			case synccron.TaskSucceeded:
				b.succeeded++
			case synccron.TaskPartial:
				b.partial++
			case synccron.TaskIncomplete:
				b.incomplete++
			case synccron.TaskCancelled:
				b.cancelled++
			default:
				b.failed++
			}
			b.mu.Unlock()
			s.signal()
		})
		if err != nil {
			b.mu.Lock()
			b.pending--
			b.rejected++
			b.mu.Unlock()
			receipt.Rejected[id] = err.Error()
		} else {
			b.mu.Lock()
			b.accepted++
			b.mu.Unlock()
			receipt.Accepted = append(receipt.Accepted, id)
			accepted = true
		}
	}
	if kind == synccron.SyncTaskTypeStrm {
		var paths []*models.SyncPath
		query := db.Db.WithContext(ctx).Select("id", "account_id", "source_type").Order("id")
		if id > 0 {
			query = query.Where("id = ?", id)
		}
		if err := query.Find(&paths).Error; err != nil {
			return receipt, err
		}
		if id > 0 && len(paths) == 0 {
			receipt.Rejected[id] = "同步目录不存在"
		}
		for _, path := range paths {
			if err := ctx.Err(); err != nil {
				return receipt, err
			}
			submit(path.ID, func(done func(synccron.TaskOutcome)) error { return EnqueueSync(path, full, done) })
		}
	} else if kind == synccron.SyncTaskTypeScrape {
		var paths []*models.ScrapePath
		query := db.Db.WithContext(ctx).Select("id", "account_id", "source_type").Order("id")
		if id > 0 {
			query = query.Where("id = ?", id)
		}
		if err := query.Find(&paths).Error; err != nil {
			return receipt, err
		}
		if id > 0 && len(paths) == 0 {
			receipt.Rejected[id] = "刮削目录不存在"
		}
		for _, path := range paths {
			if err := ctx.Err(); err != nil {
				return receipt, err
			}
			submit(path.ID, func(done func(synccron.TaskOutcome)) error { return EnqueueScrape(path, done) })
		}
	} else {
		return receipt, fmt.Errorf("未知任务类型")
	}
	return receipt, nil
}

// List 返回有界目录页，避免解码任务配置和逐账号查询。
func (s *Service) List(ctx context.Context, kind synccron.SyncTaskType, offset, size int, source string) ([]Path, int64, error) {
	if offset < 0 || size < 1 || size > 100 {
		return nil, 0, fmt.Errorf("目录偏移无效或单次读取超过 100 条")
	}
	var total int64
	var result []Path
	if kind == synccron.SyncTaskTypeStrm {
		var paths []models.SyncPath
		q := db.Db.WithContext(ctx).Model(&models.SyncPath{})
		if source != "" {
			q = q.Where("source_type = ?", source)
		}
		if err := q.Count(&total).Error; err != nil {
			return nil, 0, err
		}
		if err := q.Select("id", "remote_path", "local_path", "source_type", "updated_at").Order("id DESC").Offset(offset).Limit(size).Find(&paths).Error; err != nil {
			return nil, 0, err
		}
		for i := range paths {
			p := &paths[i]
			result = append(result, Path{ID: p.ID, Source: p.RemotePath, Target: p.LocalPath, SourceType: string(p.SourceType), UpdatedAt: p.UpdatedAt, Status: synccron.CheckNewTaskStatusBySource(p.ID, kind, p.SourceType)})
		}
	} else if kind == synccron.SyncTaskTypeScrape {
		var paths []models.ScrapePath
		q := db.Db.WithContext(ctx).Model(&models.ScrapePath{})
		if source != "" {
			q = q.Where("source_type = ?", source)
		}
		if err := q.Count(&total).Error; err != nil {
			return nil, 0, err
		}
		if err := q.Select("id", "source_path", "dest_path", "source_type", "media_type", "updated_at").Order("id DESC").Offset(offset).Limit(size).Find(&paths).Error; err != nil {
			return nil, 0, err
		}
		for i := range paths {
			p := &paths[i]
			result = append(result, Path{ID: p.ID, Source: p.SourcePath, Target: p.DestPath, SourceType: string(p.SourceType), MediaType: string(p.MediaType), UpdatedAt: p.UpdatedAt, Status: synccron.CheckNewTaskStatusBySource(p.ID, kind, p.SourceType)})
		}
	} else {
		return nil, 0, fmt.Errorf("未知任务类型")
	}
	return result, total, nil
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *Service) run() {
	defer close(s.done)
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		}
		s.mu.Lock()
		items := make([]*batch, 0, len(s.batches))
		for b := range s.batches {
			items = append(items, b)
		}
		s.mu.Unlock()
		for _, b := range items {
			b.mu.Lock()
			ready := b.sealed && b.pending == 0 && b.accepted > 0
			kind := b.kind
			result := notification.BatchResult{Succeeded: b.succeeded, Failed: b.failed, Partial: b.partial, Incomplete: b.incomplete, Cancelled: b.cancelled, Rejected: b.rejected}
			b.mu.Unlock()
			if !ready {
				continue
			}
			result.TaskName = kind.DisplayName()
			text := fmt.Sprintf("%s：成功 %d，失败 %d，部分完成 %d，扫描不完整 %d，取消 %d，受理拒绝 %d", result.TaskName, result.Succeeded, result.Failed, result.Partial, result.Incomplete, result.Cancelled, result.Rejected)
			if s.notify != nil && s.ctx.Err() == nil {
				ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
				err := s.notify(ctx, &notification.Notification{Type: notification.SystemAlert, Title: "命令任务批次已结束", Content: text, Timestamp: time.Now(), Priority: notification.NormalPriority, BatchResult: &result})
				if err != nil && helpers.AppLogger != nil {
					helpers.AppLogger.Warnf("发送命令批次汇总失败：%s", helpers.SafeLogError(err))
				}
				cancel()
			}
			s.mu.Lock()
			delete(s.batches, b)
			s.mu.Unlock()
		}
	}
}

// Stop 先停止批次受理，再取消并等待汇总发送；不取消队列内已受理任务。
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	s.batches = make(map[*batch]struct{})
	s.mu.Unlock()
	s.cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
