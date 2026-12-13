package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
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
	verify      EmbyDeletionVerifier
	provider    EmbyDeleteProviderFactory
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
	record, err := SaveEmbyWebhook(ctx, envelope)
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
	if err := RecoverEmbyWebhookWork(ctx); err != nil {
		cancel()
		return err
	}
	worker := &webhookWorker{cancel: cancel, done: make(chan struct{}),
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
		records, err := ClaimEmbyWebhooks(ctx, kind, helpers.NowUnixMilli(), webhookSyncClaimBatchLimit)
		if err == nil && len(records) > 0 {
			worker.processBatch(ctx, kind, records)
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

func (worker *webhookWorker) processBatch(ctx context.Context, kind models.MediaServerType, records []models.EmbyWebhookRecord) {
	if len(records) == 0 {
		return
	}
	if isEmbySyncWebhookEvent(records[0].Event) {
		worker.processSyncBatch(ctx, kind, records)
		return
	}
	worker.processDeletionBatch(ctx, kind, records)
}

func (worker *webhookWorker) processDeletionBatch(ctx context.Context, kind models.MediaServerType, records []models.EmbyWebhookRecord) {
	if len(records) == 0 {
		return
	}
	if config, err := models.ReadMediaLibraryConfigSnapshot(kind); err == nil && !config.Enabled {
		finishEmbyWebhooksBatch(ctx, kind, records[0].ClaimToken, batchDisabledSpecs(records, helpers.NowUnixMilli()))
		return
	}
	for i, record := range records {
		if ctx.Err() != nil {
			return
		}
		if disabled := worker.processDeletionRecord(ctx, record); disabled && i+1 < len(records) {
			finishEmbyWebhooksBatch(ctx, kind, records[0].ClaimToken, batchDisabledSpecs(records[i+1:], helpers.NowUnixMilli()))
			return
		}
	}
}

func (worker *webhookWorker) processDeletionRecord(ctx context.Context, record models.EmbyWebhookRecord) (serviceDisabled bool) {
	err := worker.processDeletion(ctx, record)
	if err == nil {
		return false
	}
	// 退出时保留领取记录，下一次启动恢复；取消不计入网络失败次数。
	if ctx.Err() != nil {
		return false
	}
	// 配置可能在远端读取或执行前核验期间关闭；暂停不消耗原任务的失败次数。
	if config, readErr := models.ReadMediaLibraryConfigSnapshot(record.MediaServerType); readErr == nil && !config.Enabled {
		if finishErr := finishEmbyWebhook(ctx, record, models.EmbyWebhookRetry, "service_disabled", helpers.NowUnixMilli()+1000, false); finishErr != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("保存媒体通知暂停进度失败，通知会在重启后自动恢复：%v", finishErr)
		}
		return true
	}
	spec := webhookErrorFinishSpec(record, err, false, helpers.NowUnixMilli())
	if finishErr := finishEmbyWebhook(ctx, record, spec.status, spec.reason, spec.nextAt, spec.consumeAttempt); finishErr != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("保存媒体服务器通知处理进度失败，通知会保留并在重启后自动恢复：%v", finishErr)
	}
	return false
}

const webhookSyncCommitChunkSize = 32

type webhookSyncGroup struct {
	itemID       string
	records      []models.EmbyWebhookRecord
	unobserved   []models.EmbyWebhookRecord
	rootID       string
	snapshots    []EmbyItemSnapshot
	selected     bool
	absent       bool
	nonPhysical  bool
	err          error
	markObserved bool
}

func isEmbyWebhookSkippedContainerType(itemType string) bool {
	return itemType == "Series" || itemType == "Season" || itemType == "Folder" || itemType == "Playlist"
}

func isEmbyPhysicalItemType(itemType string) bool {
	return itemType == "Movie" || itemType == "Episode" || itemType == "Video"
}

func classifySyncWebhookBeforeFetch(config *models.MediaServerConfig, configIdentity string, rec models.EmbyWebhookRecord) (embyWebhookFinishSpec, bool) {
	if !config.SyncEnabled || configIdentity != rec.ServerConfigKey {
		return embyWebhookFinishSpec{record: rec, status: models.EmbyWebhookUnresolved, reason: "sync_disabled_or_connection_changed"}, true
	}
	if isEmbyWebhookSkippedContainerType(rec.ItemType) {
		return embyWebhookFinishSpec{record: rec, status: models.EmbyWebhookDone, reason: "nonphysical_item_skipped"}, true
	}
	return embyWebhookFinishSpec{}, false
}

func validateEmbyWebhookRecordAgainstItem(record models.EmbyWebhookRecord, item embyclientrestgo.BaseItemDtoV2) error {
	var envelope models.EmbyWebhookEnvelope
	if err := json.Unmarshal([]byte(record.PayloadJSON), &envelope); err != nil {
		return err
	}
	if item.Type != record.ItemType || envelope.ItemPath != "" && envelope.ItemPath != item.Path {
		return models.ErrEmbyIdentityAmbiguous
	}
	return nil
}

func shouldMarkSyncFailureObserved(err error) bool {
	return !errors.Is(err, models.ErrEmbySnapshotStale) && !errors.Is(err, ErrEmbySyncBusy)
}

func webhookErrorFinishSpec(record models.EmbyWebhookRecord, err error, markObserved bool, now int64) embyWebhookFinishSpec {
	refreshingRead := isEmbySyncWebhookEvent(record.Event)
	consume := !errors.Is(err, ErrEmbySyncBusy) && !(refreshingRead && errors.Is(err, models.ErrEmbySnapshotStale))
	status, nextAt := models.EmbyWebhookRetry, now+1000
	if consume {
		nextAt = now + int64((1<<min(record.Attempts, 5))*5000)
		if record.Attempts+1 >= webhookMaxAttempts {
			status, nextAt = models.EmbyWebhookUnresolved, 0
		}
	}
	return embyWebhookFinishSpec{
		record:         record,
		status:         status,
		reason:         err.Error(),
		nextAt:         nextAt,
		consumeAttempt: consume,
		markObserved:   markObserved && record.ObservationJSON == "",
	}
}

func appendBatchFinishSpecs(dst []embyWebhookFinishSpec, records []models.EmbyWebhookRecord, status, reason string, nextAt int64, markObserved bool) []embyWebhookFinishSpec {
	for _, rec := range records {
		dst = append(dst, embyWebhookFinishSpec{
			record:       rec,
			status:       status,
			reason:       reason,
			nextAt:       nextAt,
			markObserved: markObserved && rec.ObservationJSON == "",
		})
	}
	return dst
}

func batchDisabledSpecs(records []models.EmbyWebhookRecord, now int64) []embyWebhookFinishSpec {
	return appendBatchFinishSpecs(make([]embyWebhookFinishSpec, 0, len(records)), records, models.EmbyWebhookRetry, "service_disabled", now+1000, false)
}

func batchSyncFailSpecs(records []models.EmbyWebhookRecord, err error, markObserved bool, now int64) []embyWebhookFinishSpec {
	specs := make([]embyWebhookFinishSpec, 0, len(records))
	for _, rec := range records {
		specs = append(specs, webhookErrorFinishSpec(rec, err, markObserved, now))
	}
	return specs
}

func recordFetchedEmbyItems(fetchedByID map[string]embyclientrestgo.BaseItemDtoV2, duplicateIDs map[string]bool, items []embyclientrestgo.BaseItemDtoV2) {
	for _, item := range items {
		if _, exists := fetchedByID[item.Id]; exists {
			duplicateIDs[item.Id] = true
			continue
		}
		fetchedByID[item.Id] = item
	}
}

func splitNonOverlappingSyncChunks(items []embyWebhookSyncCommitItem, maxGroups int) [][]embyWebhookSyncCommitItem {
	if len(items) == 0 {
		return nil
	}
	if maxGroups < 1 {
		maxGroups = 1
	}
	var chunks [][]embyWebhookSyncCommitItem
	var current []embyWebhookSyncCommitItem
	seen := map[string]struct{}{}
	for _, item := range items {
		overlap := slices.ContainsFunc(item.snapshots, func(snap EmbyItemSnapshot) bool {
			_, ok := seen[snap.Item.ItemId]
			return ok
		})
		if len(current) > 0 && (len(current) >= maxGroups || overlap) {
			chunks = append(chunks, current)
			current = nil
			clear(seen)
		}
		current = append(current, item)
		for _, snap := range item.snapshots {
			seen[snap.Item.ItemId] = struct{}{}
		}
	}
	if len(current) > 0 {
		chunks = append(chunks, current)
	}
	return chunks
}

type embySyncBatchRun struct {
	ctx             context.Context
	kind            models.MediaServerType
	claimToken      string
	config          *models.MediaServerConfig
	client          *embyclientrestgo.Client
	serverID        string
	token           EmbyIndexToken
	syncRunToken    EmbyIndexToken
	syncAcquired    bool
	syncBusy        bool
	syncRunFinished bool
	syncRunErr      error
	totalProcessed  int64
	pendingFinishes []embyWebhookFinishSpec
	groups          []*webhookSyncGroup
	fetchGroups     []*webhookSyncGroup
}

func (run *embySyncBatchRun) aborted() bool {
	if err := run.ctx.Err(); err != nil {
		run.syncRunErr = err
		return true
	}
	return false
}

func (run *embySyncBatchRun) recordSyncRunErr(err error) {
	if run.syncRunErr == nil {
		run.syncRunErr = err
	}
}

func (run *embySyncBatchRun) failGroup(group *webhookSyncGroup, err error, allowMarkObserved bool) {
	group.err = err
	group.snapshots = nil
	if allowMarkObserved && len(group.unobserved) > 0 && shouldMarkSyncFailureObserved(err) {
		group.markObserved = true
	}
}

func (run *embySyncBatchRun) appendFailureOrDisabled(records []models.EmbyWebhookRecord, err error, markObserved bool) {
	now := helpers.NowUnixMilli()
	if latestCfg, readErr := models.ReadMediaLibraryConfigSnapshot(run.kind); readErr == nil && !latestCfg.Enabled {
		run.pendingFinishes = append(run.pendingFinishes, batchDisabledSpecs(records, now)...)
		return
	}
	run.pendingFinishes = append(run.pendingFinishes, batchSyncFailSpecs(records, err, markObserved, now)...)
}

func (run *embySyncBatchRun) flushSpecs(specs []embyWebhookFinishSpec) {
	finishEmbyWebhooksBatch(run.ctx, run.kind, run.claimToken, specs)
}

func (run *embySyncBatchRun) setGroupSnapshots(group *webhookSyncGroup, rootID string, snaps []EmbyItemSnapshot) {
	for i := range snaps {
		snaps[i].Item.MediaServerType = run.kind
	}
	group.rootID, group.snapshots = rootID, snaps
}

func (worker *webhookWorker) processSyncBatch(ctx context.Context, kind models.MediaServerType, records []models.EmbyWebhookRecord) {
	run := &embySyncBatchRun{ctx: ctx, kind: kind, claimToken: records[0].ClaimToken, syncRunToken: EmbyIndexToken{MediaServerType: kind}}
	matching, ok := run.prepareBatch(records)
	if !ok || !run.acquireSyncRun(matching) {
		return
	}
	if run.syncAcquired {
		defer run.finishSyncRunIfNeeded()
	}
	if !run.beginReadContext(matching) {
		return
	}
	fetchedByID, duplicateIDs, ok := run.fetchBatchItems()
	if !ok || !run.validateAndCollectGroups(fetchedByID, duplicateIDs) || !run.admitBarriers() || !run.enrichReadyGroups() {
		return
	}
	applyItems, observeItems := run.classifyGroupOutcomes()
	if !run.commitSyncOutputs(applyItems, observeItems) {
		return
	}
	run.flushPendingFinishes()
}

func (run *embySyncBatchRun) prepareBatch(records []models.EmbyWebhookRecord) ([]models.EmbyWebhookRecord, bool) {
	now := helpers.NowUnixMilli()
	config, err := models.ReadMediaLibraryConfigSnapshot(run.kind)
	if err != nil {
		if run.ctx.Err() == nil {
			run.flushSpecs(batchSyncFailSpecs(records, err, false, now))
		}
		return nil, false
	}
	if !config.Enabled {
		run.flushSpecs(batchDisabledSpecs(records, now))
		return nil, false
	}
	run.config = config
	configIdentity := models.EmbyServerConfigIdentity(config)
	workRecords := make([]models.EmbyWebhookRecord, 0, len(records))
	for _, rec := range records {
		if spec, done := classifySyncWebhookBeforeFetch(config, configIdentity, rec); done {
			run.pendingFinishes = append(run.pendingFinishes, spec)
			continue
		}
		workRecords = append(workRecords, rec)
	}
	if len(workRecords) == 0 {
		run.flushSpecs(run.pendingFinishes)
		return nil, false
	}
	run.client = NewClient(config)
	serverID, err := run.client.GetServerID(run.ctx)
	if err != nil {
		if run.ctx.Err() == nil {
			run.appendFailureOrDisabled(workRecords, err, true)
			run.flushSpecs(run.pendingFinishes)
		}
		return nil, false
	}
	run.serverID = serverID
	matching := make([]models.EmbyWebhookRecord, 0, len(workRecords))
	groupByItem := make(map[string]*webhookSyncGroup, len(workRecords))
	now = helpers.NowUnixMilli()
	for _, rec := range workRecords {
		if rec.ServerID != serverID {
			if rec.ObservationJSON == "" {
				run.pendingFinishes = append(run.pendingFinishes, webhookErrorFinishSpec(rec, models.ErrEmbyIdentityAmbiguous, true, now))
			} else {
				run.pendingFinishes = append(run.pendingFinishes, embyWebhookFinishSpec{record: rec, status: models.EmbyWebhookUnresolved, reason: "server_instance_changed"})
			}
			continue
		}
		matching = append(matching, rec)
		// 同批同 itemID 合并去重：仅执行一次远端读取与本地快照提交，完成后一次性收口关联的全部通知记录。
		group := groupByItem[rec.ItemID]
		if group == nil {
			group = &webhookSyncGroup{itemID: rec.ItemID}
			groupByItem[rec.ItemID] = group
			run.groups = append(run.groups, group)
		}
		group.records = append(group.records, rec)
		if rec.ObservationJSON == "" {
			group.unobserved = append(group.unobserved, rec)
		}
	}
	if len(matching) == 0 {
		run.flushSpecs(run.pendingFinishes)
		return nil, false
	}
	return matching, true
}

func (run *embySyncBatchRun) acquireSyncRun(matching []models.EmbyWebhookRecord) bool {
	if IsMediaLibrarySyncRunning(run.kind) || !mediaSyncRunning(run.kind).CompareAndSwap(0, 1) {
		run.syncBusy = true
		return true
	}
	started, serr := models.StartMediaLibrarySyncRun(run.kind, models.EmbySyncModeWebhook, helpers.NowUnixMilli())
	if serr != nil {
		mediaSyncRunning(run.kind).Store(0)
		if run.ctx.Err() == nil {
			run.pendingFinishes = append(run.pendingFinishes, batchSyncFailSpecs(matching, serr, false, helpers.NowUnixMilli())...)
			run.flushSpecs(run.pendingFinishes)
		}
		return false
	}
	if !started {
		mediaSyncRunning(run.kind).Store(0)
		run.syncBusy = true
		return true
	}
	run.syncAcquired = true
	return true
}

func (run *embySyncBatchRun) finishSyncRunIfNeeded() {
	mediaSyncRunning(run.kind).Store(0)
	if !run.syncRunFinished {
		if ferr := FinishEmbyIndexSyncRun(run.syncRunToken, models.EmbySyncModeWebhook, run.totalProcessed, helpers.NowUnixMilli(), 0, run.syncRunErr); ferr != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("更新媒体服务器 Webhook 同步状态失败：%v", ferr)
		}
	}
}

func (run *embySyncBatchRun) beginReadContext(matching []models.EmbyWebhookRecord) bool {
	token, err := BeginEmbyIndexReadContext(run.ctx, run.serverID, run.config)
	if err != nil {
		run.syncRunErr = err
		if run.ctx.Err() == nil {
			run.appendFailureOrDisabled(matching, err, shouldMarkSyncFailureObserved(err))
			run.flushSpecs(run.pendingFinishes)
		}
		return false
	}
	run.token, run.syncRunToken = token, token
	run.fetchGroups = make([]*webhookSyncGroup, 0, len(run.groups))
	now := helpers.NowUnixMilli()
	for _, group := range run.groups {
		if run.syncBusy && len(group.unobserved) == 0 {
			run.pendingFinishes = append(run.pendingFinishes, batchSyncFailSpecs(group.records, ErrEmbySyncBusy, false, now)...)
			continue
		}
		run.fetchGroups = append(run.fetchGroups, group)
	}
	return true
}

func (run *embySyncBatchRun) fetchBatchItems() (map[string]embyclientrestgo.BaseItemDtoV2, map[string]bool, bool) {
	fetchedByID := make(map[string]embyclientrestgo.BaseItemDtoV2, len(run.fetchGroups))
	duplicateIDs := map[string]bool{}
	for chunk := range slices.Chunk(run.fetchGroups, 50) {
		if run.aborted() {
			return nil, nil, false
		}
		ids := make([]string, len(chunk))
		for i, g := range chunk {
			ids[i] = g.itemID
		}
		if items, err := readEmbyRequestedSnapshotItems(run.ctx, run.client, strings.Join(ids, ",")); err == nil {
			recordFetchedEmbyItems(fetchedByID, duplicateIDs, items)
			continue
		} else if run.aborted() {
			return nil, nil, false
		} else if len(chunk) == 1 {
			run.failGroup(chunk[0], err, true)
			continue
		}
		for _, g := range chunk {
			if run.aborted() {
				return nil, nil, false
			}
			if singleItems, singleErr := readEmbyRequestedSnapshotItems(run.ctx, run.client, g.itemID); singleErr != nil {
				if run.aborted() {
					return nil, nil, false
				}
				run.failGroup(g, singleErr, true)
			} else {
				recordFetchedEmbyItems(fetchedByID, duplicateIDs, singleItems)
			}
		}
	}
	return fetchedByID, duplicateIDs, true
}

func (run *embySyncBatchRun) filterInvalidUnobserved(group *webhookSyncGroup, item embyclientrestgo.BaseItemDtoV2) {
	failedIDs := map[uint]bool{}
	validUnobserved := group.unobserved[:0]
	validateNow := helpers.NowUnixMilli()
	for _, rec := range group.unobserved {
		if recErr := validateEmbyWebhookRecordAgainstItem(rec, item); recErr != nil {
			failedIDs[rec.ID] = true
			run.recordSyncRunErr(recErr)
			run.pendingFinishes = append(run.pendingFinishes, webhookErrorFinishSpec(rec, recErr, true, validateNow))
			continue
		}
		validUnobserved = append(validUnobserved, rec)
	}
	group.unobserved = validUnobserved
	if len(failedIDs) > 0 {
		group.records = slices.DeleteFunc(group.records, func(rec models.EmbyWebhookRecord) bool { return failedIDs[rec.ID] })
	}
}

func (run *embySyncBatchRun) validateAndCollectGroups(fetchedByID map[string]embyclientrestgo.BaseItemDtoV2, duplicateIDs map[string]bool) bool {
	readDetails := func(ctx context.Context, ids string) ([]embyclientrestgo.BaseItemDtoV2, error) {
		return readEmbyRequestedSnapshotItems(ctx, run.client, ids)
	}
	for _, group := range run.fetchGroups {
		if run.aborted() {
			return false
		}
		if group.err != nil {
			continue
		}
		if duplicateIDs[group.itemID] {
			run.failGroup(group, models.ErrEmbyIdentityAmbiguous, true)
			continue
		}
		item, found := fetchedByID[group.itemID]
		if found {
			if !isEmbyPhysicalItemType(item.Type) {
				group.nonPhysical, group.markObserved = true, len(group.unobserved) > 0
				continue
			}
			if len(group.unobserved) > 0 {
				run.filterInvalidUnobserved(group, item)
				if len(group.records) == 0 || (run.syncBusy && len(group.unobserved) == 0) {
					continue
				}
			}
		}
		if !found || (!run.syncBusy && item.Type == "Video" && run.token.MediaServerType == models.MediaServerJellyfin) {
			if !run.syncBusy {
				parentID, snaps, recovered, recErr := recoverEmbyItemSnapshotsFromParents(run.ctx, run.client, run.token, group.itemID, readDetails)
				if recErr != nil {
					if run.aborted() {
						return false
					}
					run.failGroup(group, recErr, true)
					continue
				}
				if recovered {
					run.setGroupSnapshots(group, parentID, snaps)
					continue
				}
			}
			if !found {
				group.absent, group.markObserved = true, len(group.unobserved) > 0
				continue
			}
		}
		snaps, err := collectEmbySnapshotsWithReader(run.ctx, run.client, item, "", "", "", 0, readDetails, true)
		if err != nil {
			if run.aborted() {
				return false
			}
			run.failGroup(group, err, true)
			continue
		}
		run.setGroupSnapshots(group, item.Id, snaps)
	}
	return true
}

// admitBarriers 单次只读批量检查删除屏障；仅在确有屏障时才触发准入事务并按规范丢弃准入前读取。
func (run *embySyncBatchRun) admitBarriers() bool {
	allSnapIDs := make([]string, 0, len(run.fetchGroups))
	for _, group := range run.fetchGroups {
		if group.err == nil {
			for _, snap := range group.snapshots {
				allSnapIDs = append(allSnapIDs, snap.Item.ItemId)
			}
		}
	}
	if len(allSnapIDs) == 0 {
		return true
	}
	deletedSet, err := loadEmbyDeletedBarrierItemIDs(run.ctx, run.kind, run.serverID, allSnapIDs)
	if err != nil {
		if run.aborted() {
			return false
		}
		for _, group := range run.fetchGroups {
			if group.err == nil && len(group.snapshots) > 0 {
				run.failGroup(group, err, false)
			}
		}
		return true
	}
	if len(deletedSet) == 0 {
		return true
	}
	admittedBarrierIDs := map[string]bool{}
	baseRevision := run.token.Revision
	for _, group := range run.fetchGroups {
		if run.aborted() {
			return false
		}
		if group.err != nil || len(group.snapshots) == 0 {
			continue
		}
		hasAdmitted, hasRemaining := false, false
		groupIDs := make([]string, 0, len(group.snapshots))
		for _, snap := range group.snapshots {
			id := snap.Item.ItemId
			groupIDs = append(groupIDs, id)
			if deletedSet[id] {
				if admittedBarrierIDs[id] {
					hasAdmitted = true
				} else {
					hasRemaining = true
				}
			}
		}
		if !hasRemaining {
			if hasAdmitted {
				run.failGroup(group, models.ErrEmbySnapshotStale, false)
			}
			continue
		}
		var admitted bool
		var admitErr error
		if len(group.unobserved) > 0 {
			admitted, admitErr = AdmitEmbyObservedSurvivors(run.ctx, group.unobserved[len(group.unobserved)-1], run.token, groupIDs)
		} else {
			admitted, admitErr = AdmitEmbyVerifiedSurvivors(run.ctx, run.token, groupIDs)
		}
		if admitErr != nil {
			if run.aborted() {
				return false
			}
			run.failGroup(group, admitErr, false)
			continue
		}
		if admitted {
			// Admit* 事务在索引行锁内已验证 prevRev == token.Revision 并原子递增 1，
			// 无外部并发写者插队时安全前推本批 baseRevision，避免误杀同批无屏障健康组。
			if run.token.Revision == baseRevision {
				baseRevision++
				run.token.Revision, run.syncRunToken.Revision = baseRevision, baseRevision
			}
			for _, id := range groupIDs {
				if deletedSet[id] {
					admittedBarrierIDs[id] = true
				}
			}
		}
		if admitted || hasAdmitted {
			run.failGroup(group, models.ErrEmbySnapshotStale, false)
		}
	}
	return true
}

func (run *embySyncBatchRun) enrichReadyGroups() bool {
	readyGroups := make([]*webhookSyncGroup, 0, len(run.fetchGroups))
	allReadySnapshots := make([]EmbyItemSnapshot, 0, len(run.fetchGroups))
	for _, group := range run.fetchGroups {
		if group.err == nil && len(group.snapshots) > 0 {
			readyGroups = append(readyGroups, group)
			allReadySnapshots = append(allReadySnapshots, group.snapshots...)
		}
	}
	if len(readyGroups) == 0 {
		return true
	}
	collector := &embyCleanupEvidenceCollector{}
	if err := collector.local.preloadBatch(run.ctx, run.config, allReadySnapshots); err != nil {
		if run.aborted() {
			return false
		}
		for _, group := range readyGroups {
			run.failGroup(group, err, false)
		}
		return true
	}
	var virtualFolders []embyclientrestgo.VirtualFolderDto
	var vfErr error
	if !run.syncBusy {
		virtualFolders, vfErr = run.client.GetLibraryVirtualFoldersContext(run.ctx)
		if run.aborted() {
			return false
		}
	}
	seenAt := helpers.NowUnixMilli()
	for _, group := range readyGroups {
		if run.aborted() {
			return false
		}
		if !run.syncBusy {
			var libraryID, libraryName string
			var libErr error
			if vfErr != nil {
				libraryID, libraryName, libErr = resolveEmbyItemLibraryContext(run.ctx, run.client, group.rootID)
			} else {
				libraryID, libraryName, libErr = collector.resolveItemLibrary(run.ctx, run.client, group.rootID, group.snapshots[0].Item, virtualFolders)
			}
			if libErr != nil {
				if run.aborted() {
					return false
				}
				run.failGroup(group, libErr, true)
				continue
			}
			group.selected = isEmbyLibrarySelected(run.config, libraryID)
			if group.selected {
				for i := range group.snapshots {
					group.snapshots[i].Item.LibraryId, group.snapshots[i].LibraryName, group.snapshots[i].Item.LastSeenAt = libraryID, libraryName, seenAt
				}
			} else if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("%s 单项同步跳过未选择的媒体库：Item ID=%s，Library ID=%s", mediaServerName(run.kind), group.itemID, libraryID)
			}
		}
		if err := collector.enrich(run.ctx, run.client, group.snapshots); err != nil {
			if run.aborted() {
				return false
			}
			run.failGroup(group, err, true)
		}
	}
	return true
}

func (run *embySyncBatchRun) classifyGroupOutcomes() (applyItems, observeItems []embyWebhookSyncCommitItem) {
	now := helpers.NowUnixMilli()
	for _, group := range run.fetchGroups {
		if len(group.records) == 0 {
			continue
		}
		switch {
		case group.err != nil:
			run.recordSyncRunErr(group.err)
			if !errors.Is(group.err, ErrEmbyWebhookClaimLost) {
				run.pendingFinishes = append(run.pendingFinishes, batchSyncFailSpecs(group.records, group.err, group.markObserved, now)...)
			}
		case group.absent && run.syncBusy:
			run.pendingFinishes = appendBatchFinishSpecs(run.pendingFinishes, group.records, models.EmbyWebhookRetry, ErrEmbySyncBusy.Error(), now+1000, group.markObserved)
		case group.absent || group.nonPhysical:
			run.pendingFinishes = appendBatchFinishSpecs(run.pendingFinishes, group.records, models.EmbyWebhookDone, "", 0, group.markObserved)
		case !run.syncBusy && group.selected && len(group.snapshots) > 0:
			applyItems = append(applyItems, embyWebhookSyncCommitItem{records: group.records, unobserved: group.unobserved, snapshots: group.snapshots, status: models.EmbyWebhookDone})
		case len(group.unobserved) > 0 && len(group.snapshots) > 0:
			status, reason, nextAt := models.EmbyWebhookDone, "", int64(0)
			if run.syncBusy {
				status, reason, nextAt = models.EmbyWebhookRetry, ErrEmbySyncBusy.Error(), now+1000
			}
			observeItems = append(observeItems, embyWebhookSyncCommitItem{records: group.records, unobserved: group.unobserved, snapshots: group.snapshots, status: status, reason: reason, nextAt: nextAt})
		case run.syncBusy:
			run.pendingFinishes = append(run.pendingFinishes, batchSyncFailSpecs(group.records, ErrEmbySyncBusy, false, now)...)
		default:
			run.pendingFinishes = appendBatchFinishSpecs(run.pendingFinishes, group.records, models.EmbyWebhookDone, "", 0, false)
		}
	}
	return applyItems, observeItems
}

func (run *embySyncBatchRun) recordCommitFailure(items []embyWebhookSyncCommitItem, err error, wrapDeletedAsStale bool) {
	if wrapDeletedAsStale && errors.Is(err, models.ErrEmbyItemDeleted) {
		err = fmt.Errorf("%w: %v", models.ErrEmbySnapshotStale, err)
	}
	run.recordSyncRunErr(err)
	if errors.Is(err, ErrEmbyWebhookClaimLost) {
		return
	}
	markObs, now := shouldMarkSyncFailureObserved(err), helpers.NowUnixMilli()
	for _, item := range items {
		run.pendingFinishes = append(run.pendingFinishes, batchSyncFailSpecs(item.records, err, markObs, now)...)
	}
}

func (run *embySyncBatchRun) commitChunk(chunk []embyWebhookSyncCommitItem, apply, canFinishRun bool) bool {
	if run.aborted() {
		return false
	}
	var chunkProcessed int64
	if apply {
		for _, item := range chunk {
			chunkProcessed += int64(len(item.snapshots))
		}
	}
	exec := func(items []embyWebhookSyncCommitItem, finishRun bool) error {
		if apply {
			return commitEmbyWebhookSyncBatch(run.ctx, run.kind, run.claimToken, run.token, items, finishRun, run.totalProcessed+chunkProcessed, helpers.NowUnixMilli())
		}
		return saveEmbyObservedEvidenceBatch(run.ctx, run.kind, run.claimToken, run.token, items)
	}
	onOK := func(items []embyWebhookSyncCommitItem, processed int64, finishedRun bool) {
		run.totalProcessed += processed
		if finishedRun {
			run.syncRunFinished = true
		}
		for _, item := range items {
			for _, rec := range item.records {
				logEmbyWebhookFinished(rec, item.status, item.reason)
			}
		}
	}
	err := exec(chunk, canFinishRun)
	if err == nil {
		onOK(chunk, chunkProcessed, canFinishRun)
		return true
	}
	if run.aborted() {
		return false
	}
	// 单批遇条目级错误时降级逐组提交，避免单条异常连累同批其余健康条目。
	if len(chunk) > 1 && !errors.Is(err, models.ErrEmbySnapshotStale) && !errors.Is(err, ErrEmbyWebhookClaimLost) {
		for _, item := range chunk {
			if run.aborted() {
				return false
			}
			singleErr := exec([]embyWebhookSyncCommitItem{item}, false)
			if singleErr == nil {
				var n int64
				if apply {
					n = int64(len(item.snapshots))
				}
				onOK([]embyWebhookSyncCommitItem{item}, n, false)
				continue
			}
			if run.aborted() {
				return false
			}
			run.recordCommitFailure([]embyWebhookSyncCommitItem{item}, singleErr, apply)
		}
		return true
	}
	run.recordCommitFailure(chunk, err, apply)
	return true
}

// commitSyncOutputs 按至多 32 组无重叠分片提交同步批（最后一片同步收口 sync run），再批量落盘观察项。
func (run *embySyncBatchRun) commitSyncOutputs(applyItems, observeItems []embyWebhookSyncCommitItem) bool {
	applyChunks := splitNonOverlappingSyncChunks(applyItems, webhookSyncCommitChunkSize)
	hasAnyGroupErr := slices.ContainsFunc(run.fetchGroups, func(g *webhookSyncGroup) bool { return g.err != nil })
	for chunkIdx, chunk := range applyChunks {
		canFinishRun := run.syncAcquired && chunkIdx == len(applyChunks)-1 && len(observeItems) == 0 && !hasAnyGroupErr && run.syncRunErr == nil
		if !run.commitChunk(chunk, true, canFinishRun) {
			return false
		}
	}
	return len(observeItems) == 0 || run.commitChunk(observeItems, false, false)
}

func (run *embySyncBatchRun) flushPendingFinishes() {
	if len(run.pendingFinishes) == 0 || run.ctx.Err() != nil {
		return
	}
	hasFailure := slices.ContainsFunc(run.pendingFinishes, func(s embyWebhookFinishSpec) bool {
		return s.status == models.EmbyWebhookRetry && s.reason != "service_disabled" && s.reason != ErrEmbySyncBusy.Error() || s.consumeAttempt
	})
	if hasFailure {
		if latestCfg, readErr := models.ReadMediaLibraryConfigSnapshot(run.kind); readErr == nil && !latestCfg.Enabled {
			now := helpers.NowUnixMilli()
			for i := range run.pendingFinishes {
				if run.pendingFinishes[i].status != models.EmbyWebhookDone && run.pendingFinishes[i].reason != "sync_disabled_or_connection_changed" && run.pendingFinishes[i].reason != "server_instance_changed" {
					run.pendingFinishes[i] = embyWebhookFinishSpec{record: run.pendingFinishes[i].record, status: models.EmbyWebhookRetry, reason: "service_disabled", nextAt: now + 1000}
				}
			}
		}
	}
	run.flushSpecs(run.pendingFinishes)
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
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookRetry, "service_disabled", helpers.NowUnixMilli()+1000, false)
	}
	if len(input.Owners) == 0 {
		if record.DeletionRevision != 0 {
			err := verifyEmbyLocalDeletion(ctx, input, []string{input.ItemID})
			if alive, ok := errors.AsType[*embySurvivingItemsError](err); ok {
				if err := AdmitEmbyWebhookSurvivors(ctx, record, alive.IDs); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "no_confirmed_historical_identity", 0, false)
	}
	if err := ValidateEmbyDeletionInputMetadata(input); err != nil {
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
type embyCompletedProvider struct{ EmbyDeleteProvider }

func (embyCompletedProvider) Delete(context.Context, models.EmbyFrozenFile, func() error) (bool, error) {
	return false, ErrEmbyDeletionReappeared
}

func (worker *webhookWorker) processLocalDeletion(ctx context.Context, record models.EmbyWebhookRecord, input models.EmbyDeletionInput) error {
	var ids []string
	for _, owner := range input.Owners {
		ids = append(ids, owner.Item.ItemId)
	}
	if err := verifyEmbyLocalDeletion(ctx, input, ids); err != nil {
		if alive, ok := errors.AsType[*embySurvivingItemsError](err); ok {
			if err := AdmitEmbyWebhookSurvivors(ctx, record, alive.IDs); err != nil {
				return err
			}
			return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, alive.Error(), 0, false)
		}
		return fmt.Errorf("只清理了本地索引，还需确认网盘文件身份: %w", err)
	}
	if err := finalizeAndFinishEmbyWebhookLocal(ctx, record, ids, models.EmbyWebhookDone, "received_without_deletion_authorization"); err != nil {
		return err
	}
	logEmbyWebhookFinished(record, models.EmbyWebhookDone, "received_without_deletion_authorization")
	return nil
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
		if err == nil || errors.Is(err, ErrEmbyWebhookClaimLost) || errors.Is(err, models.ErrEmbyIdentityAmbiguous) || errors.Is(err, models.ErrEmbySnapshotStale) || errors.Is(err, ErrEmbyWebhookTooLarge) || errors.Is(err, ErrEmbyDeleteDisabled) || errors.Is(err, gorm.ErrRecordNotFound) {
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
	err := persistWebhook(ctx, func() error { return FinishEmbyWebhook(ctx, record, status, reason, nextAt, consume) })
	if err == nil {
		logEmbyWebhookFinished(record, status, reason)
	}
	return err
}

func finishEmbyWebhooksBatch(ctx context.Context, kind models.MediaServerType, claimToken string, specs []embyWebhookFinishSpec) {
	if len(specs) == 0 {
		return
	}
	err := persistWebhook(ctx, func() error { return FinishEmbyWebhooks(ctx, kind, claimToken, specs) })
	if err != nil {
		if ctx.Err() == nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("批量保存媒体服务器通知处理进度失败，通知会保留并在重启后自动恢复：%v", err)
		}
		return
	}
	for _, spec := range specs {
		logEmbyWebhookFinished(spec.record, spec.status, spec.reason)
	}
}

func logEmbyWebhookFinished(record models.EmbyWebhookRecord, status, reason string) {
	if helpers.AppLogger == nil {
		return
	}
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
