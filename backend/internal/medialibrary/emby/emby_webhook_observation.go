package emby

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// LoadEmbyDeletionBarriers 在读取前 token 下分页取得待核验状态，不把索引消失当作删除授权。
func LoadEmbyDeletionBarriers(ctx context.Context, token EmbyIndexToken, afterID uint, limit int) (states []models.EmbyItemState, err error) {
	if limit < 1 || limit > 1000 {
		return nil, ErrEmbyIdentityAmbiguous
	}
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkEmbyToken(tx, token); err != nil {
			return err
		}
		return tx.Where("media_server_type = ? AND server_id = ? AND deleted = ? AND id > ?", token.MediaServerType, token.ServerID, true, afterID).Order("id").Limit(limit).Find(&states).Error
	})
	return states, err
}

// LoadEmbyDeletionBarrierReadIDs 为隐藏分段补充可信历史父项的只读入口，绝不据此准入成员。
// 只有后续实际 GET/AdditionalParts 返回且完整核验的物理 ID 才能传给准入函数。
func LoadEmbyDeletionBarrierReadIDs(ctx context.Context, token EmbyIndexToken, barriers []models.EmbyItemState) (ids []string, err error) {
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkEmbyToken(tx, token); err != nil {
			return err
		}
		appendID := func(id string) {
			if _, err := models.ParseMediaLibraryItemID(token.MediaServerType, id); err == nil && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		for _, barrier := range barriers {
			var current models.EmbyItemState
			if err := tx.First(&current, barrier.ID).Error; err != nil {
				return err
			}
			if current != barrier || !current.Deleted || current.MediaServerType != token.MediaServerType || current.ServerID != token.ServerID || current.SnapshotID > token.EvidenceHighWatermark {
				return ErrEmbySnapshotStale
			}
			appendID(current.ItemID)
			if current.SnapshotID == 0 {
				continue
			}
			var evidence models.EmbyItemEvidence
			if err := tx.First(&evidence, current.SnapshotID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return err
			}
			if evidence.MediaServerType != token.MediaServerType || evidence.ServerID != token.ServerID || evidence.ServerConfigKey != token.ServerConfigKey || evidence.ItemID != current.ItemID || evidence.Generation != current.Generation || evidence.IdentityKey != current.IdentityKey {
				continue
			}
			var item models.EmbyMediaItem
			if err := json.Unmarshal([]byte(evidence.ItemJSON), &item); err != nil {
				return err
			}
			if item.ItemId != current.ItemID || item.ServerId != token.ServerID || item.Generation != current.Generation {
				continue
			}
			appendID(item.PartOfItemID)
			appendID(item.VersionOfItemID)
		}
		return nil
	})
	if err != nil {
		ids = nil
	}
	return ids, err
}

// AdmitEmbyObservedSurvivors 仅供完整真实 GET 已证实存活的 new/modified 主项及物理成员使用。
// 返回 true 后必须丢弃本次响应并重取 token/GET，不能提交解除屏障前读取的数据。
func AdmitEmbyObservedSurvivors(ctx context.Context, record models.EmbyWebhookRecord, token EmbyIndexToken, itemIDs []string) (admitted bool, err error) {
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, indexState, err := lockEmbyWebhookClaimWithState(tx, record)
		if err != nil {
			return err
		}
		if current.Event != "library.new" && current.Event != "library.modified" || !slices.Contains(itemIDs, current.ItemID) {
			return ErrEmbyIdentityAmbiguous
		}
		if current.MediaServerType != token.MediaServerType || current.ServerID != token.ServerID || current.ServerConfigKey != token.ServerConfigKey {
			return ErrEmbySnapshotStale
		}
		admitted, err = admitEmbyVerifiedSurvivorsLockedTx(tx, indexState, token, itemIDs)
		return err
	})
	if err != nil {
		admitted = false
	}
	return admitted, err
}

// AdmitEmbyVerifiedSurvivors 供普通同步恢复完整实际读取到的存活物理项，不能传推测的成员 ID。
// 一次原子释放整组屏障；返回 true 使旧 token 失效，必须从新读取重新开始同步。
func AdmitEmbyVerifiedSurvivors(ctx context.Context, token EmbyIndexToken, itemIDs []string) (admitted bool, err error) {
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		indexState, err := models.LockEmbyIndexStateTx(tx, token.MediaServerType)
		if err != nil {
			return err
		}
		admitted, err = admitEmbyVerifiedSurvivorsLockedTx(tx, indexState, token, itemIDs)
		return err
	})
	if err != nil {
		admitted = false
	}
	return admitted, err
}

// loadEmbyDeletedBarrierItemIDs 以只读窄查询快速筛出当前带删除屏障的条目 ID，
// 无屏障时跳过空的加锁准入事务（并发新增的屏障仍由提交事务的 token/deleted 校验兜底拦截）。
func loadEmbyDeletedBarrierItemIDs(ctx context.Context, kind models.MediaServerType, serverID string, itemIDs []string) (map[string]bool, error) {
	result := map[string]bool{}
	if len(itemIDs) == 0 {
		return result, nil
	}
	unique := slices.Clone(itemIDs)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		var ids []string
		if err := db.Db.WithContext(ctx).Model(&models.EmbyItemState{}).
			Where("media_server_type = ? AND server_id = ? AND item_id IN ? AND deleted = ?", kind, serverID, chunk, true).
			Pluck("item_id", &ids).Error; err != nil {
			return nil, err
		}
		for _, id := range ids {
			result[id] = true
		}
	}
	return result, nil
}

func hasEmbyDeletionBarrier(ctx context.Context, kind models.MediaServerType, serverID string, itemIDs []string) (bool, error) {
	deleted, err := loadEmbyDeletedBarrierItemIDs(ctx, kind, serverID, itemIDs)
	return len(deleted) > 0, err
}

func admitEmbyVerifiedSurvivorsLockedTx(tx *gorm.DB, indexState *models.EmbyIndexState, token EmbyIndexToken, itemIDs []string) (bool, error) {
	if _, err := checkEmbyTokenWithState(tx, indexState, token); err != nil {
		return false, err
	}
	uniqueIDs := make([]string, 0, len(itemIDs))
	seen := make(map[string]bool, len(itemIDs))
	for _, itemID := range itemIDs {
		if _, err := models.ParseMediaLibraryItemID(token.MediaServerType, itemID); err != nil {
			return false, err
		}
		if seen[itemID] {
			continue
		}
		seen[itemID] = true
		uniqueIDs = append(uniqueIDs, itemID)
	}
	if len(uniqueIDs) == 0 {
		return false, nil
	}
	stateByID, err := loadEmbyItemStatesByIDTx(tx, token.MediaServerType, token.ServerID, uniqueIDs)
	if err != nil {
		return false, err
	}
	var states []models.EmbyItemState
	for _, itemID := range uniqueIDs {
		state, ok := stateByID[itemID]
		if !ok || !state.Deleted {
			continue
		}
		if state.SnapshotID > token.EvidenceHighWatermark || state.Revision > token.Revision {
			return false, ErrEmbySnapshotStale
		}
		states = append(states, state)
	}
	if len(states) == 0 {
		return false, nil
	}
	for _, state := range states {
		result := tx.Model(&models.EmbyItemState{}).Where("id = ? AND server_id = ? AND item_id = ? AND revision = ? AND evidence_id = ? AND deleted = ?", state.ID, token.ServerID, state.ItemID, state.Revision, state.SnapshotID, true).Update("deleted", false)
		if result.Error != nil {
			return false, result.Error
		}
		if result.RowsAffected != 1 {
			return false, ErrEmbySnapshotStale
		}
	}
	result := tx.Model(&models.EmbyIndexState{}).Where("media_server_type = ? AND revision = ?", token.MediaServerType, token.Revision).UpdateColumn("revision", gorm.Expr("revision + 1"))
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected != 1 {
		return false, ErrEmbySnapshotStale
	}
	return true, nil
}

// SaveEmbyObservedEvidence 不更改当前索引、关联或同步水位；删除收件才条件采用。
func SaveEmbyObservedEvidence(ctx context.Context, record models.EmbyWebhookRecord, token EmbyIndexToken, snapshots []EmbyItemSnapshot) error {
	item := embyWebhookSyncCommitItem{records: []models.EmbyWebhookRecord{record}, unobserved: []models.EmbyWebhookRecord{record}, snapshots: snapshots}
	return persistEmbyWebhookSyncBatch(ctx, record.MediaServerType, record.ClaimToken, token, []embyWebhookSyncCommitItem{item}, embyWebhookBatchMode{keepClaim: true})
}

type embyWebhookSyncCommitItem struct {
	records, unobserved []models.EmbyWebhookRecord
	snapshots           []EmbyItemSnapshot
	status, reason      string
	nextAt              int64
}

// commitEmbyWebhookSyncBatch 在单个事务内合并快照提交、早期观察引用索引与 Webhook 终态收口，
// 共享同一 EmbyIndexState 行锁与 embyApplyCache，彻底消除逐条开事务和重复查表。
func commitEmbyWebhookSyncBatch(ctx context.Context, kind models.MediaServerType, claimToken string, token EmbyIndexToken, items []embyWebhookSyncCommitItem, finishSyncRun bool, totalProcessed, finishedAt int64) error {
	return persistEmbyWebhookSyncBatch(ctx, kind, claimToken, token, items, embyWebhookBatchMode{apply: true, finishRun: finishSyncRun, totalProcessed: totalProcessed, finishedAt: finishedAt})
}

// saveEmbyObservedEvidenceBatch 用于同步忙或未选库场景：单事务批量保存早期不可变观察证据并收口终态，
// 不修改当前媒体索引、关联或同步水位。
func saveEmbyObservedEvidenceBatch(ctx context.Context, kind models.MediaServerType, claimToken string, token EmbyIndexToken, items []embyWebhookSyncCommitItem) error {
	return persistEmbyWebhookSyncBatch(ctx, kind, claimToken, token, items, embyWebhookBatchMode{})
}

type embyWebhookBatchMode struct {
	apply, keepClaim, finishRun bool
	totalProcessed, finishedAt  int64
}

type embyWebhookOutcomeKey struct {
	status, reason string
	nextAt         int64
}

type embyWebhookOutcomeBatch struct {
	obsIDs, plainIDs []uint
	obsJSONs         []string
}

func makeEmbyObservedRef(prev models.EmbyItemState, revision int64, evidenceID uint) models.EmbyObservedRef {
	return models.EmbyObservedRef{
		EvidenceID: evidenceID, StateID: prev.ID, StateRevision: prev.Revision,
		SnapshotID: prev.SnapshotID, Generation: prev.Generation, IdentityKey: prev.IdentityKey, Revision: revision,
	}
}

func lockEmbySyncWebhookBatchTx(tx *gorm.DB, kind models.MediaServerType, claimToken string, token EmbyIndexToken, recordIDs []uint) (map[uint]models.EmbyWebhookRecord, *models.MediaServerConfig, error) {
	claimedByID, indexState, err := lockEmbyWebhookClaimsWithState(tx, kind, claimToken, recordIDs)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range recordIDs {
		cur := claimedByID[id]
		if !isEmbySyncWebhookEvent(cur.Event) {
			return nil, nil, ErrEmbyIdentityAmbiguous
		}
		if cur.MediaServerType != token.MediaServerType || cur.ServerID != token.ServerID || cur.ServerConfigKey != token.ServerConfigKey {
			return nil, nil, ErrEmbySnapshotStale
		}
	}
	config, err := checkEmbyTokenWithState(tx, indexState, token)
	if err != nil {
		return nil, nil, err
	}
	return claimedByID, config, nil
}

func applyEmbySyncCommitItemTx(txCached *gorm.DB, token EmbyIndexToken, cache *embyApplyCache, item embyWebhookSyncCommitItem) ([]models.EmbyObservedRef, []models.EmbyItemEvidence, []EmbyItemSnapshot, error) {
	prevStates := make([]models.EmbyItemState, len(item.snapshots))
	for i, snap := range item.snapshots {
		prev := cache.states[snap.Item.ItemId]
		if len(item.unobserved) > 0 && prev.SnapshotID > token.EvidenceHighWatermark {
			return nil, nil, nil, ErrEmbySnapshotStale
		}
		prevStates[i] = prev
	}
	groupSnaps := slices.Clone(item.snapshots)
	if err := applyEmbySnapshotGroupTx(txCached, token, groupSnaps, cache); err != nil {
		return nil, nil, nil, err
	}
	if len(item.unobserved) == 0 {
		return nil, nil, groupSnaps, nil
	}
	refs := make([]models.EmbyObservedRef, 0, len(groupSnaps))
	evidences := make([]models.EmbyItemEvidence, 0, len(groupSnaps))
	for i, snap := range groupSnaps {
		ev := cache.evidence[cache.states[snap.Item.ItemId].SnapshotID]
		refs = append(refs, makeEmbyObservedRef(prevStates[i], token.Revision, ev.ID))
		evidences = append(evidences, ev)
	}
	return refs, evidences, groupSnaps, nil
}

func createEmbyObservedEvidenceGroupTx(tx, txCached *gorm.DB, token EmbyIndexToken, cache *embyApplyCache, snapshots []EmbyItemSnapshot) ([]models.EmbyObservedRef, []models.EmbyItemEvidence, error) {
	var refs []models.EmbyObservedRef
	var evidences []models.EmbyItemEvidence
	if len(snapshots) > 0 {
		refs = make([]models.EmbyObservedRef, 0, len(snapshots))
		evidences = make([]models.EmbyItemEvidence, 0, len(snapshots))
	}
	for i := range snapshots {
		snapshot := snapshots[i]
		id, err := models.ParseMediaLibraryItemID(token.MediaServerType, snapshot.Item.ItemId)
		if err != nil {
			return nil, nil, err
		}
		snapshot.Item.ItemIdInt, snapshot.Item.ServerId, snapshot.Item.MediaServerType = id, token.ServerID, token.MediaServerType
		state := cache.states[snapshot.Item.ItemId]
		if state.Deleted {
			return nil, nil, ErrEmbyItemDeleted
		}
		if state.SnapshotID > token.EvidenceHighWatermark {
			return nil, nil, ErrEmbySnapshotStale
		}
		prev := state
		evidence, _, err := buildEmbySnapshotEvidence(txCached, token, &snapshot, &state)
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Create(&evidence).Error; err != nil {
			return nil, nil, err
		}
		refs = append(refs, makeEmbyObservedRef(prev, token.Revision, evidence.ID))
		evidences = append(evidences, evidence)
	}
	return refs, evidences, nil
}

func flushEmbyWebhookObservationUpdatesTx(tx *gorm.DB, kind models.MediaServerType, claimToken string, keepClaim bool, observedIDs []uint, allIndexed []models.EmbyObservedEvidenceIndex, order []embyWebhookOutcomeKey, groups map[embyWebhookOutcomeKey]*embyWebhookOutcomeBatch) error {
	if len(observedIDs) > 0 {
		for chunk := range slices.Chunk(observedIDs, 200) {
			if err := tx.Where("record_id IN ?", chunk).Delete(&models.EmbyObservedEvidenceIndex{}).Error; err != nil {
				return err
			}
		}
		if len(allIndexed) > 0 {
			if err := tx.CreateInBatches(&allIndexed, 100).Error; err != nil {
				return err
			}
		}
	}
	nowMs := helpers.NowUnixMilli()
	updateRecords := func(ids []uint, updates map[string]any) error {
		return tx.Model(&models.EmbyWebhookRecord{}).Where("media_server_type = ? AND id IN ? AND claim_token = ? AND status = ?", kind, ids, claimToken, models.EmbyWebhookRunning).Updates(updates).Error
	}
	for _, outcome := range order {
		group := groups[outcome]
		for start := 0; start < len(group.obsIDs); start += 100 {
			end := min(start+100, len(group.obsIDs))
			idsChunk, jsonsChunk := group.obsIDs[start:end], group.obsJSONs[start:end]
			updates := map[string]any{"observed_at": nowMs}
			if !keepClaim {
				updates = buildEmbyWebhookFinishUpdates(outcome.status, outcome.reason, outcome.nextAt, false, nowMs)
			}
			updates["observation_json"] = buildIDStringCaseValue("observation_json", idsChunk, jsonsChunk)
			if err := updateRecords(idsChunk, updates); err != nil {
				return err
			}
		}
		if len(group.plainIDs) > 0 {
			updates := buildEmbyWebhookFinishUpdates(outcome.status, outcome.reason, outcome.nextAt, false, 0)
			for chunk := range slices.Chunk(group.plainIDs, 200) {
				if err := updateRecords(chunk, updates); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func persistEmbyWebhookSyncBatch(ctx context.Context, kind models.MediaServerType, claimToken string, token EmbyIndexToken, items []embyWebhookSyncCommitItem, mode embyWebhookBatchMode) error {
	if len(items) == 0 {
		return nil
	}
	recordIDs := make([]uint, 0, len(items))
	allSnapshots := make([]EmbyItemSnapshot, 0, len(items))
	for _, item := range items {
		for _, rec := range item.records {
			recordIDs = append(recordIDs, rec.ID)
		}
		allSnapshots = append(allSnapshots, item.snapshots...)
	}
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		claimedByID, config, err := lockEmbySyncWebhookBatchTx(tx, kind, claimToken, token, recordIDs)
		if err != nil {
			return err
		}
		// 本事务已持有 media_server_index_states 行级排他锁，天然串行同端全部快照与来源写路径，无需重复逐项 pg_advisory_xact_lock。
		cache := newEmbyApplyCache(config)
		txCached := tx.Set(embyApplyCacheKey, cache).Session(&gorm.Session{})
		if mode.apply {
			if err := loadEmbyApplyItems(txCached, token, allSnapshots, cache); err != nil {
				return err
			}
			if err := loadEmbyApplySources(txCached, allSnapshots, cache); err != nil {
				return err
			}
		} else if err := loadEmbyObservedCache(txCached, token, allSnapshots, cache); err != nil {
			return err
		}
		if err := preloadEmbyBatchSidecarsTx(txCached, cache); err != nil {
			return err
		}
		var applied []EmbyItemSnapshot
		var observedIDs []uint
		var allIndexed []models.EmbyObservedEvidenceIndex
		var outcomeOrder []embyWebhookOutcomeKey
		byOutcome := map[embyWebhookOutcomeKey]*embyWebhookOutcomeBatch{}
		for _, item := range items {
			var refs []models.EmbyObservedRef
			var evidences []models.EmbyItemEvidence
			outcome := embyWebhookOutcomeKey{status: item.status, reason: embyWebhookReason(item.reason), nextAt: item.nextAt}
			if mode.apply {
				var groupSnaps []EmbyItemSnapshot
				if refs, evidences, groupSnaps, err = applyEmbySyncCommitItemTx(txCached, token, cache, item); err != nil {
					return err
				}
				applied = append(applied, groupSnaps...)
				outcome = embyWebhookOutcomeKey{status: models.EmbyWebhookDone}
			} else if len(item.unobserved) > 0 {
				if refs, evidences, err = createEmbyObservedEvidenceGroupTx(tx, txCached, token, cache, item.snapshots); err != nil {
					return err
				}
			}
			group := byOutcome[outcome]
			if group == nil {
				group = &embyWebhookOutcomeBatch{}
				byOutcome[outcome] = group
				outcomeOrder = append(outcomeOrder, outcome)
			}
			unobservedSet := make(map[uint]bool, len(item.unobserved))
			if len(item.unobserved) > 0 {
				obsJSON := models.EmbyJSON(refs)
				for _, rec := range item.unobserved {
					unobservedSet[rec.ID] = true
					cur := claimedByID[rec.ID]
					cur.ObservationJSON = obsJSON
					if err := checkEmbyWebhookSize(cur); err != nil {
						return err
					}
					observedIDs = append(observedIDs, rec.ID)
					group.obsIDs = append(group.obsIDs, rec.ID)
					group.obsJSONs = append(group.obsJSONs, obsJSON)
					for i, ev := range evidences {
						row, err := models.MakeEmbyObservedIndex(cur, i, ev)
						if err != nil {
							return err
						}
						allIndexed = append(allIndexed, row)
					}
				}
			}
			if !mode.keepClaim {
				for _, rec := range item.records {
					if !unobservedSet[rec.ID] {
						group.plainIDs = append(group.plainIDs, rec.ID)
					}
				}
			}
		}
		for _, validate := range cache.validations {
			if err := validate(); err != nil {
				return err
			}
		}
		if mode.apply {
			if err := saveEmbyApplyLibraryRelations(txCached, applied, cache); err != nil {
				return err
			}
		}
		if err := flushEmbyWebhookObservationUpdatesTx(tx, kind, claimToken, mode.keepClaim, observedIDs, allIndexed, outcomeOrder, byOutcome); err != nil {
			return err
		}
		if mode.finishRun {
			return finishEmbyIndexSyncRunLockedTx(tx, kind, models.EmbySyncModeWebhook, mode.totalProcessed, mode.finishedAt, 0, nil)
		}
		return nil
	})
}

func adoptEmbyObservedEvidenceTx(tx *gorm.DB, index *models.EmbyIndexState, record models.EmbyWebhookRecord) (map[string]bool, error) {
	batch, err := loadEmbyObservedBatchTx(tx, record)
	if err != nil {
		return nil, err
	}
	// 重试可颠倒收件与成功观察的顺序；证据 ID 单调递增且不受秒级时钟影响。
	slices.SortFunc(batch.refs, func(a, b models.EmbyObservedRef) int { return cmp.Compare(b.EvidenceID, a.EvidenceID) })
	seen := map[string]bool{}
	excluded := map[string]bool{}
	for _, ref := range batch.refs {
		evidence := batch.evidence[ref.EvidenceID]
		if seen[evidence.ItemID] {
			continue
		}
		item, err := models.EmbyObservedEvidenceItem(evidence, record.ServerID, record.ServerConfigKey)
		if err != nil {
			return nil, err
		}
		state := batch.states[evidence.ItemID]
		// 保存时已经检查全局读取 token；采用时只拒绝此条目发生过的变化。
		// 无关条目的删除不能丢掉本条目观察，而删除后再释放屏障仍会改变 Revision。
		if state.Deleted || state.ID != ref.StateID || state.Revision != ref.StateRevision || state.SnapshotID != ref.SnapshotID || state.Generation != ref.Generation || state.IdentityKey != ref.IdentityKey {
			continue
		}
		// 先选最新有效观察，再判断范围；最新成员已移出时不能回退到旧关系。
		seen[evidence.ItemID] = true
		// 只采用与本次主项、季剧或电影分段明确有关的历史观察。
		scopeID := embyObservationScopeID(item, record.ItemType)
		if item.ItemId != record.ItemID && scopeID != record.ItemID {
			// 明确的新归属只排除本次候选，不改当前状态。空归属可能是独立 Video 读取，仍保留历史关系。
			if scopeID != "" {
				excluded[evidence.ItemID] = true
			}
			continue
		}
		// 收件只协调已有索引的身份，不改播放字段或普通同步水位。
		result := tx.Model(&models.EmbyMediaItem{}).
			Where("media_server_type = ? AND server_id = ? AND item_id = ? AND snapshot_id = ? AND generation = ?", record.MediaServerType, record.ServerID, evidence.ItemID, state.SnapshotID, state.Generation).
			Updates(map[string]any{"snapshot_id": evidence.ID, "generation": evidence.Generation})
		if result.Error != nil {
			return nil, result.Error
		}
		if result.RowsAffected > 0 {
			// 观察可能已换文件；从冻结证据重建关联，不能把旧关联直接改挂新快照。
			if err := tx.Select("files_json").First(&evidence, evidence.ID).Error; err != nil {
				return nil, err
			}
			var files []models.EmbyFrozenFile
			if err := json.Unmarshal([]byte(evidence.FilesJSON), &files); err != nil {
				return nil, err
			}
			if err := tx.Where("media_server_type = ? AND item_id = ? AND snapshot_id = ?", record.MediaServerType, item.ItemId, state.SnapshotID).Delete(&models.EmbyMediaSyncFile{}).Error; err != nil {
				return nil, err
			}
			if len(files) > 0 {
				links := make([]models.EmbyMediaSyncFile, 0, len(files))
				for _, file := range files {
					links = append(links, models.EmbyMediaSyncFile{MediaServerType: record.MediaServerType, EmbyItemId: item.ItemId, SyncFileId: file.SyncFileID, SyncPathId: file.SyncPathID, PickCode: file.PickCode, SnapshotID: evidence.ID, SourceID: file.SourceID})
				}
				if err := tx.CreateInBatches(&links, 100).Error; err != nil {
					return nil, err
				}
			}
		}
		state.ServerID, state.ItemID, state.MediaServerType = record.ServerID, evidence.ItemID, record.MediaServerType
		state.IdentityKey, state.Generation, state.SnapshotID, state.Revision = evidence.IdentityKey, evidence.Generation, evidence.ID, index.Revision
		if err := tx.Save(&state).Error; err != nil {
			return nil, err
		}
		if err := models.SaveEmbyItemMembershipTx(tx, state, evidence); err != nil {
			return nil, err
		}
	}
	return excluded, nil
}

// preloadEmbyBatchSidecarsTx 在批提交事务内将多目录旁车查询合并为按账号分片的 IN 查询，
// 消除同批不同目录电影逐条触发 SELECT sync_files (is_meta=true) 的 N+1 往返。
func preloadEmbyBatchSidecarsTx(tx *gorm.DB, cache *embyApplyCache) error {
	if cache == nil || len(cache.files) == 0 {
		return nil
	}
	type accountKey struct {
		sourceType models.SourceType
		accountID  uint
	}
	dirsByAccount := map[accountKey][]string{}
	seenDir := map[string]struct{}{}
	for _, file := range cache.files {
		if !file.IsVideo || file.RemoteDirPath == "" {
			continue
		}
		cacheKey := "sidecars:" + models.EmbyJSON([]any{file.SourceType, file.AccountId, file.RemoteDirPath})
		if _, loaded := cache.candidates[cacheKey]; loaded {
			continue
		}
		if _, dup := seenDir[cacheKey]; dup {
			continue
		}
		seenDir[cacheKey] = struct{}{}
		ak := accountKey{sourceType: file.SourceType, accountID: file.AccountId}
		dirsByAccount[ak] = append(dirsByAccount[ak], file.RemoteDirPath)
	}
	for ak, dirs := range dirsByAccount {
		if len(dirs) < 2 {
			continue
		}
		slices.Sort(dirs)
		for chunk := range slices.Chunk(dirs, 200) {
			query := tx
			if !cache.noLock {
				query = query.Clauses(clause.Locking{Strength: "SHARE"})
			}
			var rows []models.SyncFile
			if err := query.Where("source_type = ? AND account_id = ? AND remote_dir_path IN ? AND is_meta = ? AND is_video = ?", ak.sourceType, ak.accountID, chunk, true, false).
				Order("id").Find(&rows).Error; err != nil {
				return err
			}
			for _, dir := range chunk {
				key := "sidecars:" + models.EmbyJSON([]any{ak.sourceType, ak.accountID, dir})
				cache.candidates[key] = nil
			}
			for _, row := range rows {
				key := "sidecars:" + models.EmbyJSON([]any{row.SourceType, row.AccountId, row.RemoteDirPath})
				cache.candidates[key] = append(cache.candidates[key], row)
				cache.files[row.ID] = row
			}
		}
	}
	return nil
}

// freezeEmbySnapshotSidecars 在读取 Emby 物理身份时冻结已有旁车，不在删除收件时补造历史。
func freezeEmbySnapshotSidecars(tx *gorm.DB, files []models.EmbyFrozenFile) ([]models.EmbyFrozenFile, error) {
	sidecars := []models.EmbyFrozenFile{}
	seen := map[uint]bool{}
	for _, video := range files {
		candidates, err := embyApplyFileCandidates(tx, "sidecars:"+models.EmbyJSON([]any{video.SourceType, video.AccountID, video.Path}), tx.Where("source_type = ? AND account_id = ? AND remote_dir_path = ? AND is_meta = ? AND is_video = ?", video.SourceType, video.AccountID, video.Path, true, false).Order("id"))
		if err != nil {
			return nil, err
		}
		for _, candidate := range candidates {
			if seen[candidate.ID] || !embySidecarMatches(candidate.FileName, video.FileName) {
				continue
			}
			seen[candidate.ID] = true
			frozen, err := freezeEmbyFile(tx, candidate, "", candidate.LocalFilePath)
			if err != nil {
				return nil, err
			}
			sidecars = append(sidecars, frozen)
		}
	}
	return sidecars, nil
}
