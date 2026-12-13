package emby

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

var errMediaLibraryRefreshConfigChanged = errors.New("媒体库配置变化，等待使用当前连接重试")

var embyRefreshCheckChan = make(chan struct{}, 1)
var embyRefreshCoordinatorOnce sync.Once
var embyRefreshCoordinatorState = struct {
	sync.Mutex
	stop   chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
}{}
var mediaRefreshExecutionLocks = map[models.MediaServerType]*sync.Mutex{
	models.MediaServerEmby:     {},
	models.MediaServerJellyfin: {},
}

type downloadEventBatch struct {
	mutex       sync.Mutex
	syncPathIds map[uint]struct{}
	syncFileIds map[uint]struct{}
}

var embyRefreshDownloadEventBatch = &downloadEventBatch{
	syncPathIds: make(map[uint]struct{}),
	syncFileIds: make(map[uint]struct{}),
}

var embyRefreshTimerState = struct {
	sync.Mutex
	timer       *time.Timer
	nextCheckAt int64
	generation  uint64
}{}

func resetEmbyRefreshTimerState() {
	embyRefreshTimerState.Lock()
	defer embyRefreshTimerState.Unlock()

	if embyRefreshTimerState.timer != nil {
		embyRefreshTimerState.timer.Stop()
	}
	embyRefreshTimerState.timer = nil
	embyRefreshTimerState.nextCheckAt = 0
	embyRefreshTimerState.generation++
}

func resetRefreshTestState() {
	resetEmbyRefreshTimerState()
	drainRefreshCheckChan()
	embyRefreshDownloadEventBatch.mutex.Lock()
	embyRefreshDownloadEventBatch.syncPathIds = make(map[uint]struct{})
	embyRefreshDownloadEventBatch.syncFileIds = make(map[uint]struct{})
	embyRefreshDownloadEventBatch.mutex.Unlock()
}

func drainRefreshCheckChan() {
	for {
		select {
		case <-embyRefreshCheckChan:
		default:
			return
		}
	}
}

func refreshCheckSignalChan() <-chan struct{} {
	return embyRefreshCheckChan
}

func scheduledRefreshCheckState() (bool, int64) {
	embyRefreshTimerState.Lock()
	defer embyRefreshTimerState.Unlock()
	return embyRefreshTimerState.timer != nil, embyRefreshTimerState.nextCheckAt
}

func refreshCoordinatorStopChan() <-chan struct{} {
	embyRefreshCoordinatorState.Lock()
	defer embyRefreshCoordinatorState.Unlock()
	return embyRefreshCoordinatorState.stop
}

// TriggerRefreshCheck 非阻塞唤醒后台媒体库刷新调度扫描器。
func TriggerRefreshCheck() {
	select {
	case embyRefreshCheckChan <- struct{}{}:
	default:
	}
}

func setNextEmbyLibraryRefreshCheckTimer(nextCheckAt int64, hasNext bool) {
	embyRefreshTimerState.Lock()
	defer embyRefreshTimerState.Unlock()

	// 并发调度时，较旧的 DB 查询结果可能晚于较新的更早结果返回。
	// 保留已有更早 timer，最多提前检查一次。
	if embyRefreshTimerState.timer != nil && embyRefreshTimerState.nextCheckAt > 0 {
		if !hasNext || embyRefreshTimerState.nextCheckAt <= nextCheckAt {
			return
		}
	}

	if !hasNext {
		if embyRefreshTimerState.timer != nil {
			embyRefreshTimerState.timer.Stop()
		}
		embyRefreshTimerState.timer = nil
		embyRefreshTimerState.nextCheckAt = 0
		embyRefreshTimerState.generation++
		return
	}

	if embyRefreshTimerState.timer != nil && embyRefreshTimerState.nextCheckAt == nextCheckAt {
		return
	}
	if embyRefreshTimerState.timer != nil {
		embyRefreshTimerState.timer.Stop()
	}

	delay := max(time.Until(time.UnixMilli(nextCheckAt)), 0)
	scheduledAt := nextCheckAt
	embyRefreshTimerState.generation++
	generation := embyRefreshTimerState.generation
	embyRefreshTimerState.timer = time.AfterFunc(delay, func() {
		shouldTrigger := false
		embyRefreshTimerState.Lock()
		if embyRefreshTimerState.nextCheckAt == scheduledAt && embyRefreshTimerState.generation == generation {
			embyRefreshTimerState.timer = nil
			embyRefreshTimerState.nextCheckAt = 0
			embyRefreshTimerState.generation++
			shouldTrigger = true
		}
		embyRefreshTimerState.Unlock()
		if shouldTrigger {
			TriggerRefreshCheck()
		}
	})
	embyRefreshTimerState.nextCheckAt = nextCheckAt
}

// ScheduleNextRefreshCheck 调度最近一个未来的媒体库刷新检查。
func ScheduleNextRefreshCheck() {
	if db.Db == nil {
		return
	}
	now := helpers.NowUnixMilli()
	kinds := schedulableMediaLibraryRefreshTypes()
	dueUnchecked, err := models.HasDueUncheckedEmbyLibraryRefreshTask(now, kinds)
	if err != nil {
		helpers.AppLogger.Errorf("查询已到期 媒体库刷新任务失败：%v", err)
		return
	}
	nextCheckAt, hasNext, err := models.NextPendingEmbyLibraryRefreshCheckAt(now, kinds)
	if err != nil {
		helpers.AppLogger.Errorf("调度下一次 媒体库刷新检查失败：%v", err)
		return
	}
	setNextEmbyLibraryRefreshCheckTimer(nextCheckAt, hasNext)
	if dueUnchecked {
		TriggerRefreshCheck()
	}
}

// HandleDownloadTaskStatusChanged 消费下载任务状态变化事件并合批通知待刷新任务重置防抖。
func HandleDownloadTaskStatusChanged(payload models.DownloadTaskStatusChangedPayload) {
	EnqueueRefreshDownloadTaskChanged(payload.SyncPathId, payload.SyncFileId)
}

// EnqueueRefreshDownloadTaskChanged 将下载变化记录到待合批队列。
func EnqueueRefreshDownloadTaskChanged(syncPathId uint, syncFileId uint) {
	embyRefreshDownloadEventBatch.mutex.Lock()
	defer embyRefreshDownloadEventBatch.mutex.Unlock()
	if syncPathId > 0 {
		embyRefreshDownloadEventBatch.syncPathIds[syncPathId] = struct{}{}
		return
	}
	if syncFileId == 0 {
		return
	}
	embyRefreshDownloadEventBatch.syncFileIds[syncFileId] = struct{}{}
}

func drainPendingEmbyRefreshDownloadTaskChanges() ([]uint, []uint) {
	embyRefreshDownloadEventBatch.mutex.Lock()
	defer embyRefreshDownloadEventBatch.mutex.Unlock()
	if len(embyRefreshDownloadEventBatch.syncPathIds) == 0 && len(embyRefreshDownloadEventBatch.syncFileIds) == 0 {
		return nil, nil
	}
	syncPathIds := make([]uint, 0, len(embyRefreshDownloadEventBatch.syncPathIds))
	for syncPathId := range embyRefreshDownloadEventBatch.syncPathIds {
		syncPathIds = append(syncPathIds, syncPathId)
	}
	syncFileIds := make([]uint, 0, len(embyRefreshDownloadEventBatch.syncFileIds))
	for syncFileId := range embyRefreshDownloadEventBatch.syncFileIds {
		syncFileIds = append(syncFileIds, syncFileId)
	}
	embyRefreshDownloadEventBatch.syncPathIds = make(map[uint]struct{})
	embyRefreshDownloadEventBatch.syncFileIds = make(map[uint]struct{})
	return syncPathIds, syncFileIds
}

func flushPendingEmbyRefreshDownloadTaskChanges() error {
	syncPathIds, syncFileIds := drainPendingEmbyRefreshDownloadTaskChanges()
	if len(syncPathIds) > 0 {
		if err := models.NotifyEmbyRefreshDownloadTasksChangedBySyncPathIds(syncPathIds); err != nil {
			return err
		}
	}
	if len(syncFileIds) > 0 {
		return models.NotifyEmbyRefreshDownloadTasksChanged(syncFileIds)
	}
	return nil
}

func runEmbyLibraryRefreshDownloadEventBatcher(stop <-chan struct{}) {
	ticker := time.NewTicker(time.Duration(models.DefaultEmbyRefreshDownloadEventBatchSeconds) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
				helpers.AppLogger.Errorf("批量处理下载任务状态变化事件失败：%v", err)
			}
		}
	}
}

// InitRefreshCoordinator 恢复任务后启动共享管理者及两个有界执行分支。
func InitRefreshCoordinator() {
	embyRefreshCoordinatorState.Lock()
	defer embyRefreshCoordinatorState.Unlock()
	if embyRefreshCoordinatorState.stop != nil {
		return
	}
	models.ResetRefreshingEmbyLibraryRefreshTasks()
	embyRefreshCoordinatorOnce.Do(func() { models.SetOnDownloadTaskStatusChangedHook(HandleDownloadTaskStatusChanged) })
	stop, done := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	embyRefreshCoordinatorState.stop, embyRefreshCoordinatorState.done, embyRefreshCoordinatorState.cancel = stop, done, cancel
	go func() {
		defer cancel()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); runEmbyLibraryRefreshDownloadEventBatcher(stop) }()
		go func() { defer wg.Done(); runEmbyLibraryRefreshScanner(ctx, stop) }()
		wg.Wait()
		close(done)
	}()
	ScheduleNextRefreshCheck()
}

// StopRefreshCoordinator 等待全部在途刷新退出，再允许恢复或重新启动。
func StopRefreshCoordinator() {
	embyRefreshCoordinatorState.Lock()
	defer embyRefreshCoordinatorState.Unlock()
	if embyRefreshCoordinatorState.stop == nil {
		return
	}
	if embyRefreshCoordinatorState.cancel != nil {
		embyRefreshCoordinatorState.cancel()
	}
	close(embyRefreshCoordinatorState.stop)
	<-embyRefreshCoordinatorState.done
	resetEmbyRefreshTimerState()
	embyRefreshCoordinatorState.stop, embyRefreshCoordinatorState.done, embyRefreshCoordinatorState.cancel = nil, nil, nil
}

func runEmbyLibraryRefreshScanner(ctx context.Context, stop <-chan struct{}) {
	ticker := time.NewTicker(time.Duration(models.DefaultEmbyRefreshScanSeconds) * time.Second)
	defer ticker.Stop()
	workers := map[models.MediaServerType]chan struct{}{
		models.MediaServerEmby:     make(chan struct{}, 1),
		models.MediaServerJellyfin: make(chan struct{}, 1),
	}
	var wg sync.WaitGroup
	for kind, wake := range workers {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-wake:
					if models.IsMediaLibraryRefreshEnabled(kind) {
						checkPendingMediaLibraryRefreshTasks(ctx, kind, helpers.NowUnixMilli(), stop)
					}
					ScheduleNextRefreshCheck()
				}
			}
		})
	}
	defer wg.Wait()
	for {
		select {
		case <-stop:
			return
		case <-embyRefreshCheckChan:
		case <-ticker.C:
		}
		if db.IsMaintenance(db.Db) {
			continue
		}
		if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
			helpers.AppLogger.Errorf("处理下载变化失败：%v", err)
		}
		if err := models.ReconcilePendingEmbyRefreshTasks(helpers.NowUnixMilli()); err != nil {
			helpers.AppLogger.Errorf("协调媒体库刷新任务失败：%v", err)
			continue
		}
		for kind, wake := range workers {
			if !models.IsMediaLibraryRefreshEnabled(kind) {
				continue
			}
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}
}

func schedulableMediaLibraryRefreshTypes() []models.MediaServerType {
	var kinds []models.MediaServerType
	for _, kind := range models.EnabledMediaLibraryRefreshTypes() {
		lock := mediaRefreshExecutionLocks[kind]
		if lock.TryLock() {
			lock.Unlock()
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// CheckPendingRefreshTasks 立即执行一次合批、任务协调与双端待执行刷新扫描。
func CheckPendingRefreshTasks() {
	kinds := models.EnabledMediaLibraryRefreshTypes()
	if len(kinds) == 0 {
		return
	}
	defer ScheduleNextRefreshCheck()
	if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
		helpers.AppLogger.Errorf("处理下载变化失败：%v", err)
	}
	now := helpers.NowUnixMilli()
	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		helpers.AppLogger.Errorf("协调媒体库刷新任务失败：%v", err)
		return
	}
	var wg sync.WaitGroup
	for _, kind := range kinds {
		wg.Go(func() { checkPendingMediaLibraryRefreshTasks(context.Background(), kind, now, nil) })
	}
	wg.Wait()
}

func checkPendingMediaLibraryRefreshTasks(ctx context.Context, kind models.MediaServerType, now int64, stop <-chan struct{}) {
	if ctx == nil {
		ctx = context.Background()
	}
	lock := mediaRefreshExecutionLocks[kind]
	if lock == nil || !lock.TryLock() {
		return
	}
	defer lock.Unlock()

	var tasks []models.EmbyLibraryRefreshTask
	if err := db.Db.Where("status = ? AND media_server_type = ?", models.EmbyLibraryRefreshStatusPending, kind).
		Where("refresh_after_at <= ? OR deadline_at <= ?", now, now).
		Order("updated_at ASC, id ASC").
		Find(&tasks).Error; err != nil {
		helpers.AppLogger.Errorf("查询 媒体库待刷新任务失败：%v", err)
		return
	}

	for i := range tasks {
		select {
		case <-stop:
			return
		default:
		}
		if ctx.Err() != nil {
			return
		}
		task := tasks[i]
		ready, reason, err := models.IsEmbyLibraryRefreshTaskReady(&task, now)
		if err != nil {
			if updateErr := models.UpdatePendingEmbyRefreshTaskCheckResult(&task, now, err); updateErr != nil {
				helpers.AppLogger.Errorf("记录 媒体库 %s 刷新任务检查错误失败：%v", task.LibraryName, updateErr)
			}
			continue
		}
		if reason == "deadline_expired" {
			if err := models.MarkEmbyRefreshTaskCancelled(&task, "等待超过最大时长，取消刷新"); err != nil {
				helpers.AppLogger.Errorf("取消 媒体库 %s 刷新任务失败：%v", task.LibraryName, err)
				continue
			}
			if task.Status == models.EmbyLibraryRefreshStatusCancelled {
				helpers.AppLogger.Warnf("媒体库 %s 等待超过最大时长，取消刷新", task.LibraryName)
			}
			continue
		}
		if !ready {
			if updateErr := models.UpdatePendingEmbyRefreshTaskCheckResult(&task, now, nil); updateErr != nil {
				helpers.AppLogger.Errorf("记录 媒体库 %s 刷新任务检查时间失败：%v", task.LibraryName, updateErr)
			}
			helpers.AppLogger.Debugf("媒体库 %s 暂不刷新，原因：%s", task.LibraryName, reason)
			continue
		}
		if err := RefreshLibraryTaskContext(ctx, &task); err != nil {
			helpers.AppLogger.Errorf("刷新 媒体库 %s 失败：%v", task.LibraryName, err)
		}
	}
}

// RefreshLibraryTaskContext 核验远端服务器身份、原子认领并执行单条媒体库/条目刷新任务。
func RefreshLibraryTaskContext(ctx context.Context, task *models.EmbyLibraryRefreshTask) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if task == nil || !models.IsMediaLibraryRefreshEnabled(task.MediaServerType) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var current models.EmbyLibraryRefreshTask
	if err := db.Db.First(&current, task.ID).Error; err != nil {
		return err
	}
	now := helpers.NowUnixMilli()
	if current.Status != models.EmbyLibraryRefreshStatusPending || current.RefreshAfterAt > now || (current.DeadlineAt > 0 && current.DeadlineAt <= now) {
		return nil
	}
	*task = current
	config, err := models.ReadMediaLibraryConfigSnapshot(task.MediaServerType)
	if err != nil {
		return err
	}
	client := NewClient(config)
	// 旧任务没有可信服务器身份，不能用新连接补造原目标。
	if task.ServerID == "" {
		return models.CancelEmbyRefreshTaskForIdentity(task, "刷新任务缺少原服务器身份，请重新提交")
	}
	serverID, err := client.GetServerID(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		return models.UpdatePendingEmbyRefreshTaskCheckResult(task, helpers.NowUnixMilli(), err)
	}
	if serverID != task.ServerID {
		return models.CancelEmbyRefreshTaskForIdentity(task, "刷新目标所属服务器已变更")
	}
	claimed, err := models.ClaimEmbyRefreshTaskForExecution(task, config)
	if err != nil || !claimed {
		return err
	}
	if executeErr := ExecuteRefreshTaskContext(ctx, client, task, config); executeErr != nil {
		if ctx.Err() != nil || errors.Is(executeErr, context.Canceled) {
			return executeErr
		}
		if errors.Is(executeErr, errMediaLibraryRefreshConfigChanged) {
			return models.RequeueRefreshingEmbyRefreshTask(task.ID, helpers.NowUnixMilli())
		}
		if markErr := models.MarkEmbyRefreshTaskFailed(task, executeErr.Error()); markErr != nil {
			return errors.Join(executeErr, markErr)
		}
		return executeErr
	}
	return models.MarkEmbyRefreshTaskCompleted(task)
}

// ExecuteRefreshTaskContext 使用给定的客户端向 Emby/Jellyfin 提交条目或库级刷新请求，并在条目失败时按归属库安全降级。
func ExecuteRefreshTaskContext(ctx context.Context, client *embyclientrestgo.Client, task *models.EmbyLibraryRefreshTask, configs ...*models.MediaServerConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}
	refreshLibrary := func(libraryID, libraryName string) error {
		if err := client.RefreshLibraryContext(ctx, libraryID, libraryName); err != nil {
			return err
		}
		helpers.AppLogger.Infof("已触发 %s 媒体库 %s => %s 刷新", task.MediaServerType.DisplayName(), libraryID, libraryName)
		return nil
	}
	checkConfig := func() error {
		if len(configs) == 0 {
			return nil
		}
		if err := task.MediaServerType.Validate(); err != nil {
			return err
		}
		if db.IsMaintenance(db.Db) {
			return errMediaLibraryRefreshConfigChanged
		}
		var current struct {
			Enabled               bool   `gorm:"column:enabled"`
			RefreshLibraryEnabled bool   `gorm:"column:refresh_library_enabled"`
			ServerURL             string `gorm:"column:server_url"`
			APIKey                string `gorm:"column:api_key"`
		}
		err := db.Db.Model(&models.MediaServerConfig{}).
			Select("enabled, refresh_library_enabled, server_url, api_key").
			Where("media_server_type = ?", task.MediaServerType).
			Take(&current).Error
		if err != nil {
			return err
		}
		if !current.Enabled || !current.RefreshLibraryEnabled || current.ServerURL != configs[0].ServerURL || current.APIKey != configs[0].APIKey {
			return errMediaLibraryRefreshConfigChanged
		}
		return nil
	}
	if err := checkConfig(); err != nil {
		return err
	}
	if task.TargetType == models.EmbyLibraryRefreshTargetTypeItem {
		itemIds := task.GetItemIds()
		if len(itemIds) == 0 {
			return errors.New("媒体条目 刷新任务缺少 item ID")
		}
		for _, itemId := range itemIds {
			if err := checkConfig(); err != nil {
				return err
			}
			if err := client.RefreshItemContext(ctx, itemId, task.LibraryName, task.ItemRecursive); err != nil {
				if ctx.Err() != nil {
					return err
				}
				resolution, resolveErr := models.ResolveEmbyTargetLibraryWithDB(db.Db, models.EmbyRefreshTarget{
					MediaServerType:     task.MediaServerType,
					ServerID:            task.ServerID,
					TargetType:          models.EmbyRefreshTargetTypeItem,
					ItemID:              itemId,
					FallbackLibraryId:   task.FallbackLibraryId,
					FallbackLibraryName: task.FallbackLibraryName,
				}, task.GetSyncPathIds())
				if resolveErr != nil {
					return errors.Join(err, resolveErr)
				}
				if err := checkConfig(); err != nil {
					return err
				}
				if !resolution.Resolved {
					resolution = ResolveTargetLibraryRemoteContext(ctx, models.EmbyRefreshTarget{
						MediaServerType: task.MediaServerType,
						ServerID:        task.ServerID,
						TargetType:      models.EmbyRefreshTargetTypeItem,
						ItemID:          itemId,
					}, configs...)
				}
				if !resolution.Resolved && len(task.GetSyncPathIds()) == 0 && len(resolution.Candidates) == 0 && strings.TrimSpace(task.FallbackLibraryId) != "" {
					resolution = models.ResolvedEmbyLibrary(task.FallbackLibraryId, models.EmbyLibraryNameWithDB(db.Db, task.FallbackLibraryId, task.FallbackLibraryName, task.MediaServerType), models.EmbyLibraryResolutionSourceFallbackHint, nil)
				}
				if !resolution.Resolved {
					return err
				}
				task.FallbackLibraryId = resolution.LibraryID
				task.FallbackLibraryName = resolution.LibraryName
				if saveErr := models.UpdateEmbyRefreshTaskFallbackLibrary(task.ID, task.FallbackLibraryId, task.FallbackLibraryName); saveErr != nil {
					return errors.Join(err, saveErr)
				}
				if err := checkConfig(); err != nil {
					return err
				}
				return refreshLibrary(task.FallbackLibraryId, task.FallbackLibraryName)
			}
			helpers.AppLogger.Infof("已触发 %s 条目刷新，ItemId %s => %s，recursive=%v", task.MediaServerType.DisplayName(), itemId, task.LibraryName, task.ItemRecursive)
		}
		return nil
	}
	if strings.TrimSpace(task.LibraryId) == "" {
		return errors.New("媒体库刷新任务缺少 library ID")
	}
	return refreshLibrary(task.LibraryId, task.LibraryName)
}
