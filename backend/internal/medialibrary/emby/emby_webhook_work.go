package emby

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

const (
	webhookSyncClaimBatchLimit   = 64
	webhookDeleteClaimBatchLimit = 8
)

func isEmbySyncWebhookEvent(event string) bool {
	return event == "library.new" || event == "library.modified"
}

func buildIDStringCaseValue(column string, ids []uint, values []string) any {
	if len(ids) == 1 {
		return values[0]
	}
	var b strings.Builder
	args := make([]any, 0, len(ids)*2)
	b.WriteString("CASE id")
	for i, id := range ids {
		b.WriteString(" WHEN ? THEN ?")
		args = append(args, id, values[i])
	}
	b.WriteString(" ELSE ")
	b.WriteString(column)
	b.WriteString(" END")
	return gorm.Expr(b.String(), args...)
}

var ErrEmbyWebhookClaimLost = errors.New("媒体服务器通知已由其他任务处理，跳过本次")

// SaveEmbyWebhook 在短事务内冻结授权、可采用的早期观察和删除屏障，失败不确认接收。
func SaveEmbyWebhook(ctx context.Context, envelope models.EmbyWebhookEnvelope) (record models.EmbyWebhookRecord, err error) {
	if !slices.Contains([]string{"library.new", "library.modified", "library.deleted", "deep.delete"}, envelope.Event) {
		return record, ErrEmbyDeleteUnsupported
	}
	if err := envelope.MediaServerType.Validate(); err != nil {
		return record, err
	}
	if _, err := models.ParseEmbySnapshotItemID(envelope.ItemID); err != nil {
		return record, err
	}
	envelope = sanitizeEmbyWebhookEnvelope(envelope)
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		state, err := models.LockEmbyIndexStateTx(tx, envelope.MediaServerType)
		if err != nil {
			return err
		}
		config, err := models.ReadMediaLibraryConfigTx(tx, envelope.MediaServerType)
		if err != nil {
			return err
		}
		record = models.EmbyWebhookRecord{MediaServerType: envelope.MediaServerType, Event: envelope.Event, ServerID: envelope.ServerID, ServerConfigKey: models.EmbyServerConfigIdentity(config), ItemID: envelope.ItemID, ItemType: envelope.ItemType, Authorized: config.Enabled && config.SyncEnabled && config.DeleteNetdiskEnabled, PayloadJSON: models.EmbyJSON(envelope), Status: models.EmbyWebhookPending}
		if envelope.Event == "library.deleted" || envelope.Event == "deep.delete" {
			input := models.EmbyDeletionInput{MediaServerType: record.MediaServerType, ServerID: record.ServerID, ServerConfigKey: record.ServerConfigKey, ItemID: record.ItemID, ItemType: record.ItemType, Authorized: record.Authorized}
			if envelope.Blocked || state.ServerID != record.ServerID || state.ServerConfigKey != record.ServerConfigKey || record.ServerID == "" {
				input.Issues = []string{"receipt_identity_unverified"}
			} else if !slices.Contains([]string{"Movie", "Episode", "Video", "Season", "Series"}, record.ItemType) {
				input.Issues = []string{"unsupported_item_type"}
			} else {
				excluded, err := adoptEmbyObservedEvidenceTx(tx, state, record)
				if err != nil {
					return err
				}
				input, err = captureEmbyDeletionLockedTx(tx, state, config, record.MediaServerType, record.ServerID, record.ItemID, record.ItemType, excluded)
				if err != nil {
					return err
				}
				// 明确的路径冲突不能因 item ID 相同而覆盖新身份；无路径仍需后续完整核验。
				for _, owner := range input.Owners {
					if owner.Item.ItemId == record.ItemID && envelope.ItemPath != "" && owner.Item.Path != envelope.ItemPath {
						input.Owners = nil
						input.Sidecars = nil
						input.Issues = append(input.Issues, "receipt_path_conflict")
						record.Status, record.Reason = models.EmbyWebhookUnresolved, "receipt_path_conflict"
						break
					}
				}
				input.Issues = append(input.Issues, envelope.Issues...)
				if !matchEmbyWebhookCandidates(&input, envelope.Candidates) {
					record.Status, record.Reason = models.EmbyWebhookUnresolved, "candidate_identity_conflict"
				}
				ids := []string{record.ItemID}
				for _, owner := range input.Owners {
					ids = append(ids, owner.Item.ItemId)
				}
				slices.Sort(ids)
				if record.Status != models.EmbyWebhookUnresolved {
					record.DeletionRevision, err = registerEmbyDeletionLockedTx(tx, state, record.MediaServerType, record.ServerID, slices.Compact(ids))
					if err != nil {
						return err
					}
				}
			}
			record.InputJSON = models.EmbyJSON(input)
		} else if envelope.Blocked {
			record.Status, record.Reason = models.EmbyWebhookUnresolved, "receipt_identity_unverified"
		}
		if !config.Enabled {
			record.Status, record.Reason = models.EmbyWebhookUnresolved, "service_disabled_at_receipt"
		}
		if err := checkEmbyWebhookSize(record); err != nil {
			return err
		}
		return tx.Create(&record).Error
	})
	return record, err
}

func sanitizeEmbyWebhookEnvelope(envelope models.EmbyWebhookEnvelope) models.EmbyWebhookEnvelope {
	envelope.ItemName = models.SanitizeEmbyWebhookName(envelope.ItemName)
	envelope.SeriesName = models.SanitizeEmbyWebhookName(envelope.SeriesName)
	envelope.SeasonName = models.SanitizeEmbyWebhookName(envelope.SeasonName)
	envelope.ItemPath = models.SanitizeEmbyEvidencePath(envelope.ItemPath)
	envelope.DeepItemPath = models.RedactEmbySnapshotError(envelope.DeepItemPath)
	envelope.DeepMountPaths = models.RedactEmbySnapshotError(envelope.DeepMountPaths)
	envelope.Candidates = slices.Clone(envelope.Candidates)
	for i := range envelope.Candidates {
		envelope.Candidates[i].Path = models.SanitizeEmbyEvidencePath(envelope.Candidates[i].Path)
		envelope.Candidates[i].PickCode = models.SanitizeEmbyEvidencePath(envelope.Candidates[i].PickCode)
	}
	envelope.Issues = slices.Clone(envelope.Issues)
	for i := range envelope.Issues {
		envelope.Issues[i] = models.RedactEmbySnapshotError(envelope.Issues[i])
	}
	return envelope
}

// sanitizeEmbyWebhookName 把条目名称按不可信文本处理：URL 凭据脱敏、剔除控制字符并限长。

// ClaimEmbyWebhook 优先尚未观察的新事件，领取与同步提交共享 SQL 锁；不永久去重 item。
func ClaimEmbyWebhook(ctx context.Context, kind models.MediaServerType, now int64) (record *models.EmbyWebhookRecord, err error) {
	records, err := ClaimEmbyWebhooks(ctx, kind, now, 1)
	if err != nil || len(records) == 0 {
		return nil, err
	}
	claimed := records[0]
	return &claimed, nil
}

// ClaimEmbyWebhooks 在单个事务内批量领取最多 limit 条同类同优先级的待处理通知，
// 严格保持未观察新增/修改优先、同步与删除不混批、队列顺序与租约隔离不变量。
func ClaimEmbyWebhooks(ctx context.Context, kind models.MediaServerType, now int64, limit int) (records []models.EmbyWebhookRecord, err error) {
	if limit < 1 {
		limit = 1
	}
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := models.LockEmbyIndexStateTx(tx, kind); err != nil {
			return err
		}
		config, err := models.ReadMediaLibraryConfigTx(tx, kind)
		if err != nil {
			return err
		}
		if !config.Enabled {
			return nil
		}
		var batch []models.EmbyWebhookRecord
		err = tx.Where("media_server_type = ? AND status IN ? AND next_attempt_at <= ?", kind, []string{models.EmbyWebhookPending, models.EmbyWebhookRetry}, now).
			Order("CASE WHEN event IN ('library.new','library.modified') AND observed_at = 0 THEN 0 ELSE 1 END").Order("id").Limit(limit).Find(&batch).Error
		if err != nil || len(batch) == 0 {
			return err
		}
		firstIsSync := isEmbySyncWebhookEvent(batch[0].Event)
		firstPriority0 := firstIsSync && batch[0].ObservedAt == 0
		maxTake := len(batch)
		if !firstIsSync && maxTake > webhookDeleteClaimBatchLimit {
			maxTake = webhookDeleteClaimBatchLimit
		}
		keep := 1
		for keep < maxTake {
			cur := batch[keep]
			curIsSync := isEmbySyncWebhookEvent(cur.Event)
			if firstPriority0 {
				if !curIsSync || cur.ObservedAt != 0 {
					break
				}
			} else if firstIsSync {
				if !curIsSync {
					break
				}
			} else if curIsSync {
				break
			}
			keep++
		}
		batch = batch[:keep]
		var token [16]byte
		if _, err := rand.Read(token[:]); err != nil {
			return err
		}
		claimToken := hex.EncodeToString(token[:])
		ids := make([]uint, len(batch))
		for i := range batch {
			batch[i].ClaimToken, batch[i].Status = claimToken, models.EmbyWebhookRunning
			ids[i] = batch[i].ID
		}
		if err := tx.Model(&models.EmbyWebhookRecord{}).Where("media_server_type = ? AND id IN ?", kind, ids).
			Updates(map[string]any{"claim_token": claimToken, "status": models.EmbyWebhookRunning}).Error; err != nil {
			return err
		}
		records = batch
		return nil
	})
	return records, err
}

// RecoverEmbyWebhookWork 只在 worker 启动且无其他执行者时调用，保留计划、结果与重试次数。
func RecoverEmbyWebhookWork(ctx context.Context) error {
	return db.Db.WithContext(ctx).Model(&models.EmbyWebhookRecord{}).Where("status = ?", models.EmbyWebhookRunning).
		Updates(map[string]any{"status": models.EmbyWebhookRetry, "claim_token": ""}).Error
}

func lockEmbyWebhookClaim(tx *gorm.DB, record models.EmbyWebhookRecord) (*models.EmbyWebhookRecord, error) {
	current, _, err := lockEmbyWebhookClaimWithState(tx, record)
	return current, err
}

func lockEmbyWebhookClaimWithState(tx *gorm.DB, record models.EmbyWebhookRecord) (*models.EmbyWebhookRecord, *models.EmbyIndexState, error) {
	byID, indexState, err := lockEmbyWebhookClaimsWithState(tx, record.MediaServerType, record.ClaimToken, []uint{record.ID})
	if err != nil {
		return nil, nil, err
	}
	current := byID[record.ID]
	return &current, indexState, nil
}

func lockEmbyWebhookClaimsWithState(tx *gorm.DB, kind models.MediaServerType, claimToken string, ids []uint) (map[uint]models.EmbyWebhookRecord, *models.EmbyIndexState, error) {
	indexState, err := models.LockEmbyIndexStateTx(tx, kind)
	if err != nil {
		return nil, nil, err
	}
	if claimToken == "" || len(ids) == 0 {
		return nil, nil, ErrEmbyWebhookClaimLost
	}
	query := tx.Where("media_server_type = ? AND claim_token = ? AND status = ?", kind, claimToken, models.EmbyWebhookRunning)
	if len(ids) == 1 {
		query = query.Where("id = ?", ids[0])
	} else {
		query = query.Where("id IN ?", ids)
	}
	var rows []models.EmbyWebhookRecord
	if err := query.Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	if len(rows) != len(ids) {
		return nil, nil, ErrEmbyWebhookClaimLost
	}
	byID := make(map[uint]models.EmbyWebhookRecord, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	return byID, indexState, nil
}

func loadEmbyItemStatesByIDTx(tx *gorm.DB, kind models.MediaServerType, serverID string, itemIDs []string) (map[string]models.EmbyItemState, error) {
	stateByItem := make(map[string]models.EmbyItemState, len(itemIDs))
	for chunk := range slices.Chunk(itemIDs, 500) {
		var rows []models.EmbyItemState
		if err := tx.Where("media_server_type = ? AND server_id = ? AND item_id IN ?", kind, serverID, chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			stateByItem[row.ItemID] = row
		}
	}
	return stateByItem, nil
}

// MarkEmbyWebhookObserved 标记本次早期 GET 已尝试，无证据时不制造观察快照。
func MarkEmbyWebhookObserved(ctx context.Context, record models.EmbyWebhookRecord) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := lockEmbyWebhookClaim(tx, record)
		if err != nil {
			return err
		}
		return tx.Model(current).Update("observed_at", helpers.NowUnixMilli()).Error
	})
}

// SaveEmbyWebhookPlan 先保存不可变计划与全部目标，重复保存只能接受相同计划。
// 初次清单失败后的已知原 ID 缺失结果必须随计划原子保存，不能留下可执行的旁车候选。
func SaveEmbyWebhookPlan(ctx context.Context, record models.EmbyWebhookRecord, plan models.EmbyDeletionPlan, absent ...models.EmbyDeletionResult) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := lockEmbyWebhookClaim(tx, record)
		if err != nil {
			return err
		}
		var input models.EmbyDeletionInput
		if err := json.Unmarshal([]byte(current.InputJSON), &input); err != nil {
			return err
		}
		if models.EmbyJSON(plan.Input) != models.EmbyJSON(input) || !plan.Input.CleanupPolicy.AllowsJointBatch() {
			return ErrEmbyIdentityAmbiguous
		}
		if err := ValidateEmbyDeletionInputMetadata(plan.Input); err != nil {
			return err
		}
		confirmed := make(map[string]bool, len(absent))
		for _, result := range absent {
			if result.Outcome != models.EmbyDeletionAlreadyAbsent || result.Reason != "" || confirmed[result.Key] ||
				!slices.ContainsFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool {
					return target.Key == result.Key && slices.Contains([]string{"video", "sidecar", "scoped_metadata"}, target.Kind) && target.Reason == "" && target.File.Reason == ""
				}) {
				return ErrEmbyIdentityAmbiguous
			}
			confirmed[result.Key] = true
		}
		encoded := models.EmbyJSON(plan)
		sized := *current
		sized.PlanJSON = encoded
		if err := checkEmbyWebhookSize(sized); err != nil {
			return err
		}
		if current.PlanJSON != "" {
			var savedPlan models.EmbyDeletionPlan
			if err := json.Unmarshal([]byte(current.PlanJSON), &savedPlan); err != nil {
				return err
			}
			if models.EmbyJSON(savedPlan) != encoded {
				return ErrEmbyIdentityAmbiguous
			}
			return nil
		}
		seen := make(map[string]bool, len(plan.Targets))
		entries := make([]models.EmbyWebhookTarget, 0, len(plan.Targets))
		for _, target := range plan.Targets {
			if target.Key == "" || target.Key != EmbyDeletionTargetKey(target) || seen[target.Key] {
				return ErrEmbyIdentityAmbiguous
			}
			seen[target.Key] = true
			entry := models.EmbyWebhookTarget{RecordID: current.ID, TargetKey: target.Key, ServerID: current.ServerID, ServerConfigKey: current.ServerConfigKey, TargetJSON: models.EmbyJSON(target)}
			if confirmed[target.Key] {
				entry.Outcome = models.EmbyDeletionAlreadyAbsent
			}
			if err := checkEmbyWebhookSize(entry); err != nil {
				return err
			}
			entries = append(entries, entry)
		}
		if len(entries) > 0 {
			if err := tx.CreateInBatches(&entries, 100).Error; err != nil {
				return err
			}
		}
		return tx.Model(current).Update("plan_json", encoded).Error
	})
}

func LoadEmbyWebhookTargets(ctx context.Context, recordID uint) ([]models.EmbyWebhookTarget, error) {
	var targets []models.EmbyWebhookTarget
	err := db.Db.WithContext(ctx).Where("webhook_record_id = ?", recordID).Order("id").Find(&targets).Error
	return targets, err
}

// FindEmbyWebhookSuccess 仅复用同服务连接、同物理代际的成功，不按外层 item ID 去重。
func FindEmbyWebhookSuccess(ctx context.Context, record models.EmbyWebhookRecord, target models.EmbyDeletionTarget) (*models.EmbyDeletionResult, error) {
	results, err := FindEmbyWebhookSuccesses(ctx, record, []models.EmbyDeletionTarget{target})
	if err != nil {
		return nil, err
	}
	res, ok := results[target.Key]
	if !ok {
		return nil, nil
	}
	return &res, nil
}

// FindEmbyWebhookSuccesses 批量查询同服务连接、同物理代际的历史成功目标，消除清理循环内的 N+1 查询。
func FindEmbyWebhookSuccesses(ctx context.Context, record models.EmbyWebhookRecord, targets []models.EmbyDeletionTarget) (map[string]models.EmbyDeletionResult, error) {
	results := map[string]models.EmbyDeletionResult{}
	if !record.Authorized || len(targets) == 0 {
		return results, nil
	}
	keys := make([]string, 0, len(targets))
	seen := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		if target.Key == "" || target.Key != EmbyDeletionTargetKey(target) {
			continue
		}
		if _, ok := seen[target.Key]; !ok {
			seen[target.Key] = struct{}{}
			keys = append(keys, target.Key)
		}
	}
	if len(keys) == 0 {
		return results, nil
	}
	recordSubquery := db.Db.Model(&models.EmbyWebhookRecord{}).Select("id").Where("media_server_type = ?", record.MediaServerType)
	for chunk := range slices.Chunk(keys, 500) {
		var rows []models.EmbyWebhookTarget
		if err := db.Db.WithContext(ctx).
			Select("id", "target_key", "outcome").
			Where("webhook_record_id IN (?)", recordSubquery).
			Where("server_id = ? AND server_config_key = ? AND target_key IN ? AND outcome IN ?", record.ServerID, record.ServerConfigKey, chunk, []models.EmbyDeletionOutcome{models.EmbyDeletionDeleted, models.EmbyDeletionAlreadyAbsent}).
			Order("id").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			if _, exists := results[row.TargetKey]; !exists {
				results[row.TargetKey] = models.EmbyDeletionResult{Key: row.TargetKey, Outcome: row.Outcome, Reason: "reused_confirmed_physical_generation"}
			}
		}
	}
	return results, nil
}

type embyWebhookFinishSpec struct {
	record         models.EmbyWebhookRecord
	status         string
	reason         string
	nextAt         int64
	consumeAttempt bool
	markObserved   bool
}

func isValidEmbyWebhookFinishStatus(status string) bool {
	return status == models.EmbyWebhookRetry || status == models.EmbyWebhookUnresolved || status == models.EmbyWebhookDone
}

func buildEmbyWebhookFinishUpdates(status, reason string, nextAt int64, consumeAttempt bool, observedAt int64) map[string]any {
	updates := map[string]any{
		"status":          status,
		"reason":          embyWebhookReason(reason),
		"next_attempt_at": nextAt,
		"claim_token":     "",
	}
	if consumeAttempt {
		updates["attempts"] = gorm.Expr("attempts + 1")
	}
	if observedAt > 0 {
		updates["observed_at"] = observedAt
	}
	return updates
}

// FinishEmbyWebhook 释放领取；忙时和取消不得消耗网络失败次数。
func FinishEmbyWebhook(ctx context.Context, record models.EmbyWebhookRecord, status, reason string, nextAt int64, consumeAttempt bool) error {
	return FinishEmbyWebhooks(ctx, record.MediaServerType, record.ClaimToken, []embyWebhookFinishSpec{{
		record:         record,
		status:         status,
		reason:         reason,
		nextAt:         nextAt,
		consumeAttempt: consumeAttempt,
	}})
}

func finishEmbyWebhookLockedTx(tx *gorm.DB, current *models.EmbyWebhookRecord, status, reason string, nextAt int64, consumeAttempt bool) error {
	if !isValidEmbyWebhookFinishStatus(status) {
		return ErrEmbyIdentityAmbiguous
	}
	return tx.Model(current).Updates(buildEmbyWebhookFinishUpdates(status, reason, nextAt, consumeAttempt, 0)).Error
}

// FinishEmbyWebhooks 在单个事务内按终态分组批量释放已领取的通知记录，显著压降批量处理尾部的事务与 SQL 次数。
func FinishEmbyWebhooks(ctx context.Context, kind models.MediaServerType, claimToken string, specs []embyWebhookFinishSpec) error {
	if len(specs) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(specs))
	seen := make(map[uint]struct{}, len(specs))
	type groupKey struct {
		status         string
		reason         string
		nextAt         int64
		consumeAttempt bool
		markObserved   bool
	}
	groups := make(map[groupKey][]uint, 1)
	var order []groupKey
	for _, s := range specs {
		if !isValidEmbyWebhookFinishStatus(s.status) {
			return ErrEmbyIdentityAmbiguous
		}
		if s.record.MediaServerType != kind || s.record.ClaimToken != claimToken {
			return ErrEmbyWebhookClaimLost
		}
		if _, dup := seen[s.record.ID]; dup {
			return ErrEmbyIdentityAmbiguous
		}
		seen[s.record.ID] = struct{}{}
		ids = append(ids, s.record.ID)
		key := groupKey{
			status:         s.status,
			reason:         embyWebhookReason(s.reason),
			nextAt:         s.nextAt,
			consumeAttempt: s.consumeAttempt,
			markObserved:   s.markObserved,
		}
		if _, exists := groups[key]; !exists {
			order = append(order, key)
		}
		groups[key] = append(groups[key], s.record.ID)
	}
	observedAt := helpers.NowUnixMilli()
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, _, err := lockEmbyWebhookClaimsWithState(tx, kind, claimToken, ids); err != nil {
			return err
		}
		for _, key := range order {
			obsAt := int64(0)
			if key.markObserved {
				obsAt = observedAt
			}
			updates := buildEmbyWebhookFinishUpdates(key.status, key.reason, key.nextAt, key.consumeAttempt, obsAt)
			for chunk := range slices.Chunk(groups[key], 200) {
				if err := tx.Model(&models.EmbyWebhookRecord{}).
					Where("media_server_type = ? AND id IN ? AND claim_token = ? AND status = ?", kind, chunk, claimToken, models.EmbyWebhookRunning).
					Updates(updates).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// AdmitEmbyWebhookSurvivors 只能释放本次屏障和冻结代际，不能释放更晚的删除。
func AdmitEmbyWebhookSurvivors(ctx context.Context, record models.EmbyWebhookRecord, itemIDs []string) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, indexState, err := lockEmbyWebhookClaimWithState(tx, record)
		if err != nil {
			return err
		}
		var input models.EmbyDeletionInput
		if err := json.Unmarshal([]byte(current.InputJSON), &input); err != nil {
			return err
		}
		if len(itemIDs) == 0 {
			return nil
		}
		stateByItem, err := loadEmbyItemStatesByIDTx(tx, current.MediaServerType, current.ServerID, itemIDs)
		if err != nil {
			return err
		}
		var admittedCount int64
		for _, id := range itemIDs {
			state, ok := stateByItem[id]
			if !ok {
				return gorm.ErrRecordNotFound
			}
			if !state.Deleted {
				continue
			}
			if state.Revision != current.DeletionRevision {
				return ErrEmbySnapshotStale
			}
			for _, owner := range input.Owners {
				if owner.Item.ItemId == id && (state.SnapshotID != owner.Evidence.ID || state.Generation != owner.Evidence.Generation) {
					return ErrEmbySnapshotStale
				}
			}
			if id != current.ItemID && !slices.ContainsFunc(input.Owners, func(owner models.EmbyDeletionOwner) bool { return owner.Item.ItemId == id }) {
				return ErrEmbyIdentityAmbiguous
			}
			if err := admitEmbyItemGenerationLockedTx(tx, indexState, current.MediaServerType, current.ServerID, id, current.DeletionRevision, false); err != nil {
				return err
			}
			state.Deleted = false
			stateByItem[id] = state
			admittedCount++
		}
		if admittedCount > 0 {
			return tx.Model(indexState).UpdateColumn("revision", gorm.Expr("revision + ?", admittedCount)).Error
		}
		return nil
	})
}

// FinalizeEmbyWebhookLocal 仅清显式列出的冻结旧条目；调用方必须独立核验这些原 ID 已消失。
// 关闭联动删除或已确认新 ID/共享源保护时可用，不因云端失败、路径消失或任意查询错误调用。
func FinalizeEmbyWebhookLocal(ctx context.Context, record models.EmbyWebhookRecord, itemIDs []string) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, index, err := lockEmbyWebhookClaimWithState(tx, record)
		if err != nil {
			return err
		}
		return finalizeEmbyWebhookLocalLockedTx(tx, current, index, itemIDs)
	})
}

func finalizeAndFinishEmbyWebhookLocal(ctx context.Context, record models.EmbyWebhookRecord, itemIDs []string, status, reason string) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, index, err := lockEmbyWebhookClaimWithState(tx, record)
		if err != nil {
			return err
		}
		if err := finalizeEmbyWebhookLocalLockedTx(tx, current, index, itemIDs); err != nil {
			return err
		}
		return finishEmbyWebhookLockedTx(tx, current, status, reason, 0, false)
	})
}

func finalizeEmbyWebhookLocalLockedTx(tx *gorm.DB, current *models.EmbyWebhookRecord, index *models.EmbyIndexState, itemIDs []string) error {
	var input models.EmbyDeletionInput
	if err := json.Unmarshal([]byte(current.InputJSON), &input); err != nil {
		return err
	}
	config, err := models.ReadMediaLibraryConfigTx(tx, current.MediaServerType)
	if err != nil {
		return err
	}
	if !config.Enabled {
		return ErrEmbyDeleteDisabled
	}
	if models.EmbyServerConfigIdentity(config) != current.ServerConfigKey {
		return ErrEmbySnapshotStale
	}
	if index == nil || index.ServerID != current.ServerID || index.ServerConfigKey != current.ServerConfigKey {
		return ErrEmbySnapshotStale
	}
	for _, id := range itemIDs {
		if !slices.ContainsFunc(input.Owners, func(owner models.EmbyDeletionOwner) bool { return owner.Item.ItemId == id }) {
			return ErrEmbyIdentityAmbiguous
		}
	}
	selectedOwners := make([]models.EmbyDeletionOwner, 0, len(itemIDs))
	selectedIDs := make([]string, 0, len(itemIDs))
	for _, owner := range input.Owners {
		if !slices.Contains(itemIDs, owner.Item.ItemId) {
			continue
		}
		selectedOwners = append(selectedOwners, owner)
		selectedIDs = append(selectedIDs, owner.Item.ItemId)
	}
	if len(selectedOwners) == 0 {
		return nil
	}
	stateByItem, err := loadEmbyItemStatesByIDTx(tx, current.MediaServerType, current.ServerID, selectedIDs)
	if err != nil {
		return err
	}
	activeOwners := make([]models.EmbyDeletionOwner, 0, len(selectedOwners))
	for _, owner := range selectedOwners {
		state, ok := stateByItem[owner.Item.ItemId]
		if !ok {
			return gorm.ErrRecordNotFound
		}
		if state.SnapshotID != owner.Evidence.ID || state.Generation != owner.Evidence.Generation || state.Revision != current.DeletionRevision || !state.Deleted {
			continue
		}
		activeOwners = append(activeOwners, owner)
	}
	return deleteEmbyOwnersBatchTx(tx, current.MediaServerType, current.ServerID, current.ServerConfigKey, activeOwners, stateByItem, false, false)
}

// ErrEmbyWebhookTooLarge 表示冻结证据超出持久边界，重试相同内容无法恢复。
var ErrEmbyWebhookTooLarge = errors.New("媒体服务器通知证据超过持久记录大小限制")

func checkEmbyWebhookSize(value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(encoded) > models.EmbyWebhookMaxStoredBytes {
		return ErrEmbyWebhookTooLarge
	}
	return nil
}

// embyWebhookReason 限制后续远端错误的大小，避免诊断更新突破备份单行上限。
func embyWebhookReason(reason string) string {
	reason = models.RedactEmbySnapshotError(reason)
	const maxBytes = 4096
	if len(reason) <= maxBytes {
		return reason
	}
	end := maxBytes - len("…")
	for !utf8.RuneStart(reason[end]) {
		end--
	}
	return reason[:end] + "…"
}

// matchEmbyWebhookCandidates 只核对已确认历史范围，候选本身不能新增删除目标。
func matchEmbyWebhookCandidates(input *models.EmbyDeletionInput, candidates []models.EmbyWebhookCandidate) bool {
	consistent := true
	for _, candidate := range candidates {
		matched := false
		for _, owner := range input.Owners {
			var sources []models.EmbySnapshotSource
			if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &sources); err != nil {
				input.Issues = append(input.Issues, "candidate_history_invalid")
				consistent = false
				continue
			}
			for _, file := range owner.Files {
				pathMatch := candidate.Path != "" && (candidate.Path == file.LocalFilePath ||
					candidate.Path == path.Join(file.Path, file.FileName))
				for _, source := range sources {
					if source.ID == file.SourceID && candidate.Path != "" && candidate.Path == source.Path {
						pathMatch = true
					}
				}
				codeMatch := candidate.PickCode != "" && candidate.PickCode == file.PickCode
				if pathMatch && candidate.PickCode != "" && file.PickCode != "" && !codeMatch {
					input.Issues = append(input.Issues, "candidate_identity_conflict")
					consistent = false
				}
				if codeMatch || pathMatch {
					matched = true
					key := EmbyDeletionFileKey(file)
					if !slices.Contains(input.CandidateKeys, key) {
						input.CandidateKeys = append(input.CandidateKeys, key)
					}
				}
			}
		}
		// 插件（如神医助手 / MediaInfoKeeper）在整剧/整季/电影 deep.delete 中常传媒体目录路径（本地、网盘或 Emby 容器挂载路径），
		// 仅在无 PickCode 候选时核对已证实的 DirectoryScopes 或条目级路径，避免把条目路径套到多来源的其他文件上造成误冲突。
		if !matched && candidate.Path != "" && candidate.PickCode == "" && embyCandidateMatchesDirectoryScope(candidate.Path, input) {
			matched = true
		}
		if !matched {
			input.Issues = append(input.Issues, "candidate_unresolved")
		}
	}
	return consistent
}

func normalizeEmbyCandidateDir(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	cleaned = strings.ReplaceAll(cleaned, "\\", "/")
	for len(cleaned) > 1 && strings.HasSuffix(cleaned, "/") {
		cleaned = strings.TrimSuffix(cleaned, "/")
	}
	return cleaned
}

func embyCandidatePathsEqual(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" || right == "" {
		return false
	}
	normLeft, winLeft, errLeft := models.NormalizeEmbyMappingPath(left)
	normRight, winRight, errRight := models.NormalizeEmbyMappingPath(right)
	if errLeft == nil && errRight == nil {
		if winLeft != winRight {
			return false
		}
		if winLeft {
			return strings.EqualFold(normLeft, normRight)
		}
		return normLeft == normRight
	}
	return normalizeEmbyCandidateDir(left) == normalizeEmbyCandidateDir(right)
}

func embyCandidateMatchesDirectoryScope(candidatePath string, input *models.EmbyDeletionInput) bool {
	if strings.TrimSpace(candidatePath) == "" {
		return false
	}
	for _, owner := range input.Owners {
		if owner.Item.Path != "" && embyCandidatePathsEqual(owner.Item.Path, candidatePath) {
			return true
		}
		for _, file := range owner.Files {
			if file.Reference.EmbyPath != "" && embyCandidatePathsEqual(file.Reference.EmbyPath, candidatePath) {
				return true
			}
		}
	}
	for _, scope := range input.DirectoryScopes {
		for _, known := range []string{
			scope.LocalPath,
			scope.Root.LocalFilePath,
			scope.Root.Reference.EmbyPath,
			embyDirectoryFullPath(scope),
		} {
			if known != "" && embyCandidatePathsEqual(known, candidatePath) {
				return true
			}
		}
		if scope.LocalPath == "" {
			continue
		}
		for _, owner := range input.Owners {
			for _, file := range owner.Files {
				if file.Reference.EmbyRoot == "" || file.Reference.LocalRoot == "" {
					continue
				}
				mapping := models.EmbyPathMapping{
					EmbyRoot:  file.Reference.EmbyRoot,
					LocalRoot: file.Reference.LocalRoot,
				}
				if mapped, ok := mapping.ResolveRemotePath(scope.LocalPath); ok && embyCandidatePathsEqual(mapped, candidatePath) {
					return true
				}
			}
		}
	}
	return false
}
