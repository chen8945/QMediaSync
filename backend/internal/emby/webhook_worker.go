package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

const webhookMaxAttempts = 4

var ErrWebhookUnavailable = errors.New("媒体服务器通知接收暂时停止，请稍后重试")

var webhookLifecycle struct {
	sync.Mutex
	worker   *webhookWorker
	shutdown bool
}

// receiptGate 只覆盖短收件事务，使备份恢复不会丢失已经确认保存的通知。
var receiptGate struct {
	sync.Mutex
	blocked bool
	active  int
	drained chan struct{}
}

type webhookWorker struct {
	cancel      context.CancelFunc
	done        chan struct{}
	serviceWake map[models.MediaServerType]chan struct{}
	observe     func(context.Context, models.EmbyWebhookRecord) error
	syncItem    func(context.Context, *models.MediaServerConfig, string, string) (bool, error)
	verify      models.EmbyDeletionVerifier
	provider    models.EmbyDeleteProviderFactory
}

// ReceiveWebhook 仅在事务保存后确认接收，不把网络处理绑定到 HTTP 请求。
func ReceiveWebhook(ctx context.Context, envelope models.EmbyWebhookEnvelope) (models.EmbyWebhookRecord, error) {
	receiptGate.Lock()
	if receiptGate.blocked {
		receiptGate.Unlock()
		return models.EmbyWebhookRecord{}, ErrWebhookUnavailable
	}
	if receiptGate.active == 0 {
		receiptGate.drained = make(chan struct{})
	}
	receiptGate.active++
	receiptGate.Unlock()
	record, err := models.SaveEmbyWebhook(ctx, envelope)
	receiptGate.Lock()
	receiptGate.active--
	if receiptGate.active == 0 {
		close(receiptGate.drained)
	}
	receiptGate.Unlock()
	if err == nil {
		// 保存已经验证归属；唤醒只影响此通知所属端。
		_ = WakeMediaLibraryWebhookWorker(record.MediaServerType)
	}
	return record, err
}

// StartWebhookWorker 恢复上次运行中工作并启动单一后台执行者；可重复调用。
func StartWebhookWorker() error {
	webhookLifecycle.Lock()
	defer webhookLifecycle.Unlock()
	if webhookLifecycle.shutdown {
		return ErrWebhookUnavailable
	}
	if webhookLifecycle.worker != nil {
		select {
		case <-webhookLifecycle.worker.done:
			webhookLifecycle.worker = nil
		default:
			// 已取消但尚未退出的 worker 不得与恢复后的新执行者重叠。
			receiptGate.Lock()
			blocked := receiptGate.blocked
			receiptGate.Unlock()
			if blocked {
				return ErrWebhookUnavailable
			}
			return nil
		}
	}
	receiptGate.Lock()
	active := receiptGate.active
	receiptGate.Unlock()
	if active > 0 {
		return ErrWebhookUnavailable
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := models.RecoverEmbyWebhookWork(ctx); err != nil {
		cancel()
		return err
	}
	worker := &webhookWorker{cancel: cancel, done: make(chan struct{}),
		observe: observeEmbyWebhook, syncItem: syncMediaItemByIDWithConfig,
		verify: verifyEmbyDeletion, provider: NewDeleteProvider}
	worker.serviceWake = map[models.MediaServerType]chan struct{}{models.MediaServerEmby: make(chan struct{}, 1), models.MediaServerJellyfin: make(chan struct{}, 1)}
	webhookLifecycle.worker = worker
	receiptGate.Lock()
	receiptGate.blocked = false
	receiptGate.Unlock()
	go worker.run(ctx)
	return nil
}

// StopWebhookWorker 停收、等待正在保存的回执，然后取消并等待网络和执行工作。
func StopWebhookWorker(ctx context.Context) error {
	webhookLifecycle.Lock()
	receiptGate.Lock()
	receiptGate.blocked = true
	drained, active := receiptGate.drained, receiptGate.active
	receiptGate.Unlock()
	worker := webhookLifecycle.worker
	if worker != nil {
		worker.cancel()
	}
	webhookLifecycle.Unlock()
	if active > 0 {
		select {
		case <-drained:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if worker == nil {
		return nil
	}
	select {
	case <-worker.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ShutdownWebhookWorker 永久停止本次进程服务，备份恢复的延迟 Start 不能重新开放接收。
func ShutdownWebhookWorker(ctx context.Context) error {
	webhookLifecycle.Lock()
	webhookLifecycle.shutdown = true
	webhookLifecycle.Unlock()
	return StopWebhookWorker(ctx)
}

// WakeWebhookWorker 的通知可以合并；可靠待办始终保存在数据库中。
func WakeWebhookWorker() {
	webhookLifecycle.Lock()
	defer webhookLifecycle.Unlock()
	if worker := webhookLifecycle.worker; worker != nil {
		for _, wake := range worker.serviceWake {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}
}

// WakeMediaLibraryWebhookWorker 在配置提交后唤醒本端保留的待办。
func WakeMediaLibraryWebhookWorker(kind models.MediaServerType) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	webhookLifecycle.Lock()
	defer webhookLifecycle.Unlock()
	if worker := webhookLifecycle.worker; worker != nil {
		select {
		case worker.serviceWake[kind] <- struct{}{}:
		default:
		}
	}
	return nil
}

func (worker *webhookWorker) run(ctx context.Context) {
	defer close(worker.done)
	var lanes sync.WaitGroup
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		lanes.Go(func() { worker.runService(ctx, kind, worker.serviceWake[kind]) })
	}
	lanes.Wait()
}
func (worker *webhookWorker) runService(ctx context.Context, kind models.MediaServerType, wake <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		record, err := models.ClaimEmbyWebhook(ctx, kind, time.Now().Unix())
		if err == nil && record != nil {
			worker.process(ctx, *record)
			continue
		}
		if err != nil && ctx.Err() == nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("读取媒体通知失败，稍后自动重试：%v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (worker *webhookWorker) process(ctx context.Context, record models.EmbyWebhookRecord) {
	var err error
	if record.Event == "library.new" || record.Event == "library.modified" {
		err = worker.processSync(ctx, record)
	} else {
		err = worker.processDeletion(ctx, record)
	}
	if err == nil {
		return
	}
	// 退出时保留领取记录，下一次启动恢复；取消不计入网络失败次数。
	if ctx.Err() != nil {
		return
	}
	// 配置可能在远端读取或执行前核验期间关闭；暂停不消耗原任务的失败次数。
	if config, readErr := models.ReadMediaLibraryConfigSnapshot(record.MediaServerType); readErr == nil && !config.Enabled {
		if finishErr := finishEmbyWebhook(ctx, record, models.EmbyWebhookRetry, "service_disabled", time.Now().Add(time.Second).Unix(), false); finishErr != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("保存媒体通知暂停进度失败，通知会在重启后自动恢复：%v", finishErr)
		}
		return
	}
	refreshingRead := record.Event == "library.new" || record.Event == "library.modified"
	consume := !errors.Is(err, ErrEmbySyncBusy) && !(refreshingRead && errors.Is(err, models.ErrEmbySnapshotStale))
	status, nextAt := models.EmbyWebhookRetry, time.Now().Add(time.Second).Unix()
	if consume {
		nextAt = time.Now().Add(time.Duration(1<<min(record.Attempts, 5)) * 5 * time.Second).Unix()
		if record.Attempts+1 >= webhookMaxAttempts {
			status, nextAt = models.EmbyWebhookUnresolved, 0
		}
	}
	if finishErr := finishEmbyWebhook(ctx, record, status, err.Error(), nextAt, consume); finishErr != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("保存媒体服务器通知处理进度失败，通知会保留并在重启后自动恢复：%v", finishErr)
	}
}

func (worker *webhookWorker) processSync(ctx context.Context, record models.EmbyWebhookRecord) error {
	config, err := models.ReadMediaLibraryConfigSnapshot(record.MediaServerType)
	if err != nil {
		return err
	}
	if !config.Enabled {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookRetry, "service_disabled", time.Now().Add(time.Second).Unix(), false)
	}
	if !config.SyncEnabled || models.EmbyServerConfigIdentity(config) != record.ServerConfigKey {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "sync_disabled_or_connection_changed", 0, false)
	}
	if record.ItemType == "Series" || record.ItemType == "Season" || record.ItemType == "Folder" || record.ItemType == "Playlist" {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookDone, "nonphysical_item_skipped", 0, false)
	}
	if record.ObservationJSON == "" {
		if err := worker.observe(ctx, record); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// GET 失败仍保留收件；标记观察尝试，避免一个故障条目永久占据优先级。
			if saveErr := models.MarkEmbyWebhookObserved(ctx, record); saveErr != nil {
				return saveErr
			}
			return err
		}
	}
	serverID, err := config.Client().GetServerID(ctx)
	if err != nil {
		return err
	}
	if serverID != record.ServerID {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "server_instance_changed", 0, false)
	}
	_, err = worker.syncItem(ctx, config, record.ItemID, record.ServerID)
	if err != nil {
		return err
	}
	return finishEmbyWebhook(ctx, record, models.EmbyWebhookDone, "", 0, false)
}

func observeEmbyWebhook(ctx context.Context, record models.EmbyWebhookRecord) error {
	config, err := models.ReadMediaLibraryConfigSnapshot(record.MediaServerType)
	if err != nil {
		return err
	}
	if !config.Enabled || models.EmbyServerConfigIdentity(config) != record.ServerConfigKey {
		return models.ErrEmbySnapshotStale
	}
	client := config.Client()
	serverID, err := client.GetServerID(ctx)
	if err != nil {
		return err
	}
	if serverID != record.ServerID {
		return models.ErrEmbyIdentityAmbiguous
	}
	token, err := models.BeginEmbyIndexRead(serverID, config)
	if err != nil {
		return err
	}
	items, err := client.GetDeletionVerificationItems(ctx, record.ItemID)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return models.MarkEmbyWebhookObserved(ctx, record)
	}
	if len(items) != 1 || items[0].Id != record.ItemID {
		return models.ErrEmbyIdentityAmbiguous
	}
	item := items[0]
	if item.Type != "Movie" && item.Type != "Episode" && item.Type != "Video" {
		return models.MarkEmbyWebhookObserved(ctx, record)
	}
	var envelope models.EmbyWebhookEnvelope
	if err := json.Unmarshal([]byte(record.PayloadJSON), &envelope); err != nil {
		return err
	}
	if item.Type != record.ItemType || envelope.ItemPath != "" && envelope.ItemPath != item.Path {
		return models.ErrEmbyIdentityAmbiguous
	}
	// 早期证据不等待全量/增量 busy，也不写当前索引及 LastSeen；后续普通同步解析选库。
	snapshots, err := collectEmbySnapshots(ctx, client, item, "", "", "", 0)
	if err != nil {
		return err
	}
	for i := range snapshots {
		snapshots[i].Item.MediaServerType = record.MediaServerType
	}
	ids := make([]string, 0, len(snapshots))
	for _, snapshot := range snapshots {
		ids = append(ids, snapshot.Item.ItemId)
	}
	admitted, err := models.AdmitEmbyObservedSurvivors(ctx, record, token, ids)
	if err != nil {
		return err
	}
	if admitted {
		// 条件释放屏障会推进版本；丢弃此次读取，下一轮重新取 token 和完整快照。
		return models.ErrEmbySnapshotStale
	}
	if err := enrichEmbyCleanupEvidence(ctx, client, snapshots); err != nil {
		return err
	}
	return models.SaveEmbyObservedEvidence(ctx, record, token, snapshots)
}

func (worker *webhookWorker) processDeletion(ctx context.Context, record models.EmbyWebhookRecord) error {
	var input models.EmbyDeletionInput
	if err := json.Unmarshal([]byte(record.InputJSON), &input); err != nil {
		return err
	}
	if err := input.BindMediaServerType(record.MediaServerType); err != nil {
		return err
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(record.MediaServerType)
	if err != nil {
		return err
	}
	if !config.Enabled {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookRetry, "service_disabled", time.Now().Add(time.Second).Unix(), false)
	}
	if len(input.Owners) == 0 {
		if record.DeletionRevision != 0 {
			err := verifyEmbyLocalDeletion(ctx, input, []string{input.ItemID})
			if alive, ok := errors.AsType[*embySurvivingItemsError](err); ok {
				if err := models.AdmitEmbyWebhookSurvivors(ctx, record, alive.IDs); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "no_confirmed_historical_identity", 0, false)
	}
	if err := models.ValidateEmbyDeletionInputMetadata(input); err != nil {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "invalid_metadata_evidence", 0, false)
	}
	if models.EmbyServerConfigIdentity(config) != record.ServerConfigKey {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "connection_changed", 0, false)
	}
	if !record.Authorized || !input.Authorized {
		return worker.processLocalDeletion(ctx, record, input)
	}
	if !config.SyncEnabled || !config.DeleteNetdiskEnabled {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "deletion_disabled", 0, false)
	}
	if !input.CleanupPolicy.AllowsJointBatch() {
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "unsupported_cleanup_policy", 0, false)
	}
	return worker.processCleanupDeletion(ctx, record, input)
}

// embyCompletedProvider 对跨通知已完成的物理代际仍允许重新 Stat，绝不重复发送删除。
type embyCompletedProvider struct{ models.EmbyDeleteProvider }

func (embyCompletedProvider) Delete(context.Context, models.EmbyFrozenFile, func() error) (bool, error) {
	return false, models.ErrEmbyDeletionReappeared
}

func (worker *webhookWorker) processLocalDeletion(ctx context.Context, record models.EmbyWebhookRecord, input models.EmbyDeletionInput) error {
	var ids []string
	for _, owner := range input.Owners {
		ids = append(ids, owner.Item.ItemId)
	}
	if err := verifyEmbyLocalDeletion(ctx, input, ids); err != nil {
		if alive, ok := errors.AsType[*embySurvivingItemsError](err); ok {
			if err := models.AdmitEmbyWebhookSurvivors(ctx, record, alive.IDs); err != nil {
				return err
			}
			return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, alive.Error(), 0, false)
		}
		return fmt.Errorf("只清理了本地索引，还需确认网盘文件身份: %w", err)
	}
	if err := models.FinalizeEmbyWebhookLocal(ctx, record, ids); err != nil {
		return err
	}
	return finishEmbyWebhook(ctx, record, models.EmbyWebhookDone, "received_without_deletion_authorization", 0, false)
}

const (
	persistWebhookInitialBackoff = 200 * time.Millisecond
	persistWebhookMaxBackoff     = 15 * time.Second
)

// persistWebhookBackoffDelay 计算带 ±20% 抖动的有界指数退避时长。
func persistWebhookBackoffDelay(base, maxDelay time.Duration, jitterFraction func() float64) time.Duration {
	if base <= 0 {
		base = persistWebhookInitialBackoff
	}
	if maxDelay > 0 && base > maxDelay {
		base = maxDelay
	}
	if jitterFraction == nil {
		jitterFraction = rand.Float64
	}
	factor := 0.8 + 0.4*jitterFraction()
	delay := time.Duration(float64(base) * factor)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	if maxDelay > 0 && delay > maxDelay {
		delay = maxDelay
	}
	return delay
}

// persistWebhook 在网络结果已知之后只重试保存，不重新发送远端删除。
// 遇到瞬时数据库错误采用带抖动的有界指数退避，并立即响应 ctx 取消以避免拖慢停机。
func persistWebhook(ctx context.Context, save func() error) error {
	return persistWebhookWithBackoff(ctx, save, persistWebhookInitialBackoff, persistWebhookMaxBackoff, nil, nil)
}

func persistWebhookWithBackoff(
	ctx context.Context,
	save func() error,
	initial, maxDelay time.Duration,
	jitterFraction func() float64,
	sleep func(context.Context, time.Duration) error,
) error {
	if initial <= 0 {
		initial = persistWebhookInitialBackoff
	}
	if maxDelay < initial {
		maxDelay = initial
	}
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	backoff := initial
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := save()
		if err == nil || errors.Is(err, models.ErrEmbyWebhookClaimLost) || errors.Is(err, models.ErrEmbyIdentityAmbiguous) || errors.Is(err, models.ErrEmbySnapshotStale) || errors.Is(err, models.ErrEmbyWebhookTooLarge) {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		delay := persistWebhookBackoffDelay(backoff, maxDelay, jitterFraction)
		if waitErr := sleep(ctx, delay); waitErr != nil {
			return waitErr
		}
		if backoff < maxDelay {
			backoff = min(backoff*2, maxDelay)
		}
	}
}

func finishEmbyWebhook(ctx context.Context, record models.EmbyWebhookRecord, status, reason string, nextAt int64, consume bool) error {
	err := persistWebhook(ctx, func() error { return models.FinishEmbyWebhook(ctx, record, status, reason, nextAt, consume) })
	if err == nil && helpers.AppLogger != nil {
		reasonLabel := embyWebhookReasonLabel(webhookLogURL.ReplaceAllString(reason, "[URL]"))
		if reasonLabel != "" {
			reasonLabel = "，原因：" + reasonLabel
		}
		if reason == "nonphysical_item_skipped" {
			helpers.AppLogger.Debugf("%s 媒体通知：%s，%s", mediaServerName(record.MediaServerType), embyWebhookLogItem(record.ItemID, embyWebhookRecordLabel(record)), "条目同步"+embyWebhookReasonLabel(reason))
		} else {
			helpers.AppLogger.Infof("%s 媒体通知：%s，%s%s", mediaServerName(record.MediaServerType), embyWebhookLogItem(record.ItemID, embyWebhookRecordLabel(record)), embyWebhookStatusLabel(record.Event, status), reasonLabel)
		}
	}
	return err
}

// embyWebhookRecordLabel 返回日志标签；删除通知仅从本次冻结输入补缺，不读取当前索引或远端。
func embyWebhookRecordLabel(record models.EmbyWebhookRecord) string {
	if record.PayloadJSON == "" {
		return ""
	}
	var envelope models.EmbyWebhookEnvelope
	if err := json.Unmarshal([]byte(record.PayloadJSON), &envelope); err != nil {
		return ""
	}
	if envelope.ItemType == "" {
		envelope.ItemType = record.ItemType
	}
	if record.Event != "library.deleted" && record.Event != "deep.delete" {
		return envelope.DisplayLabel()
	}
	var input models.EmbyDeletionInput
	if json.Unmarshal([]byte(record.InputJSON), &input) != nil || input.ServerID != record.ServerID || input.ItemID != record.ItemID || input.ItemType != record.ItemType || input.ServerConfigKey != record.ServerConfigKey {
		return envelope.DisplayLabel()
	}
	var history *models.EmbyMediaItem
	var nameConflict, seriesConflict, seasonConflict, episodeConflict bool
	for _, owner := range input.Owners {
		item := owner.Item
		if item.ServerId != record.ServerID {
			continue
		}
		if record.ItemType == "Season" || record.ItemType == "Series" {
			// 隐藏分段的季集字段可能全为零，只采用对应主 Episode 的资料。
			if item.Type != "Episode" || record.ItemType == "Season" && item.SeasonId != record.ItemID || record.ItemType == "Series" && item.SeriesId != record.ItemID {
				continue
			}
		} else if item.ItemId != record.ItemID || item.Type != record.ItemType {
			continue
		}
		if history == nil {
			history = &item
			continue
		}
		if item.Name != "" {
			nameConflict = nameConflict || history.Name != "" && history.Name != item.Name
			history.Name = item.Name
		}
		if item.SeriesName != "" {
			seriesConflict = seriesConflict || history.SeriesName != "" && history.SeriesName != item.SeriesName
			history.SeriesName = item.SeriesName
		}
		seasonConflict = seasonConflict || history.ParentIndexNumber != item.ParentIndexNumber
		episodeConflict = episodeConflict || history.IndexNumber != item.IndexNumber
	}
	if history == nil {
		return envelope.DisplayLabel()
	}
	if envelope.SeriesName == "" && !seriesConflict {
		envelope.SeriesName = history.SeriesName
	}
	switch record.ItemType {
	case "Season":
		if envelope.IndexNumber == nil && envelope.ParentIndexNumber == nil && !seasonConflict && history.ParentIndexNumber >= 0 {
			envelope.ParentIndexNumber = &history.ParentIndexNumber
		}
	case "Series":
		if envelope.ItemName == "" && !seriesConflict {
			envelope.ItemName = history.SeriesName
		}
	default:
		if envelope.ItemName == "" && !nameConflict {
			envelope.ItemName = history.Name
		}
		if history.Type == "Episode" {
			if envelope.ParentIndexNumber == nil && !seasonConflict && (history.ParentIndexNumber > 0 || history.ParentIndexNumber == 0 && history.SeasonId != "") {
				envelope.ParentIndexNumber = &history.ParentIndexNumber
			}
			if envelope.IndexNumber == nil && !episodeConflict && history.IndexNumber > 0 {
				envelope.IndexNumber = &history.IndexNumber
			}
		}
	}
	return envelope.DisplayLabel()
}

var webhookLogURL = regexp.MustCompile(`(?i)https?://[^\s"<>]+`)
