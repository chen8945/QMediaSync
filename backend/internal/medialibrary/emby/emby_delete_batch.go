package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

type embyDeletionScopeKey struct{}

// EmbyDeletionOwnerConflict 标识实时核验明确阻止的旧成员；未知错误不能缩小范围。
type EmbyDeletionOwnerConflict struct {
	IDs []string
	Err error
}

func (e *EmbyDeletionOwnerConflict) Error() string { return e.Err.Error() }
func (e *EmbyDeletionOwnerConflict) Unwrap() error { return e.Err }

// EmbyDeletionTargetConflict 仅阻止有明确保留使用者的目标，保留同批其他文件。
type EmbyDeletionTargetConflict struct {
	Keys []string
	Err  error
}

func (e *EmbyDeletionTargetConflict) Error() string { return e.Err.Error() }
func (e *EmbyDeletionTargetConflict) Unwrap() error { return e.Err }

// BeginEmbyDeletionExecution 在一次领取期间持有受影响范围；释放后不得复用其核验上下文。
// 未提供具体范围时保守退化为全局保护。
func BeginEmbyDeletionExecution(ctx context.Context, scopes ...syncscope.Scope) (context.Context, func(), error) {
	if len(scopes) == 0 {
		scopes = []syncscope.Scope{{Global: true}}
	}
	release, err := syncscope.Acquire(ctx, scopes...)
	if err != nil {
		return ctx, nil, err
	}
	held, cancel := context.WithCancel(context.WithValue(ctx, embyDeletionScopeKey{}, true))
	held, invalidate := beginEmbyDirectoryChecks(held)
	return held, func() { cancel(); invalidate(); release() }, nil
}

func acquireEmbyDeletionScope(ctx context.Context, scopes ...syncscope.Scope) (func(), error) {
	if held, _ := ctx.Value(embyDeletionScopeKey{}).(bool); held {
		return func() {}, ctx.Err()
	}
	if len(scopes) == 0 {
		scopes = []syncscope.Scope{{Global: true}}
	}
	return syncscope.Acquire(ctx, scopes...)
}

func resolveEmbyDeletionScopeLocalPath(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	if !filepath.IsAbs(raw) {
		return "", false
	}
	resolved, err := syncscope.ResolveLocalPath(raw)
	if err != nil {
		return "", false
	}
	return resolved, true
}

func appendEmbyDeletionScope(scopes *[]syncscope.Scope, seen map[syncscope.Scope]struct{}, scope syncscope.Scope) {
	if _, exists := seen[scope]; exists {
		return
	}
	seen[scope] = struct{}{}
	*scopes = append(*scopes, scope)
}

func appendEmbyDeletionFrozenFileScopes(scopes *[]syncscope.Scope, seen map[syncscope.Scope]struct{}, file models.EmbyFrozenFile, localOverride string) bool {
	if file.SyncPathID > 0 {
		appendEmbyDeletionScope(scopes, seen, syncscope.Scope{SyncPathID: file.SyncPathID, SharedConfig: true})
	}
	if file.Reference.SyncPathID > 0 {
		appendEmbyDeletionScope(scopes, seen, syncscope.Scope{SyncPathID: file.Reference.SyncPathID, SharedConfig: true})
	}
	if file.Reference.AutoSyncPathID > 0 {
		appendEmbyDeletionScope(scopes, seen, syncscope.Scope{SyncPathID: file.Reference.AutoSyncPathID, SharedConfig: true})
	}
	rawLocalPaths := make([]string, 0, 3)
	if localOverride != "" {
		rawLocalPaths = append(rawLocalPaths, localOverride)
	}
	if file.Reference.LocalPath != "" {
		rawLocalPaths = append(rawLocalPaths, file.Reference.LocalPath)
	}
	if file.LocalFilePath != "" {
		rawLocalPaths = append(rawLocalPaths, file.LocalFilePath)
	}
	resolvedLocalPaths := make([]string, 0, len(rawLocalPaths))
	for _, raw := range rawLocalPaths {
		resolved, ok := resolveEmbyDeletionScopeLocalPath(raw)
		if !ok {
			return false
		}
		if resolved != "" && !slices.Contains(resolvedLocalPaths, resolved) {
			resolvedLocalPaths = append(resolvedLocalPaths, resolved)
		}
	}
	primaryLocalPath := ""
	if len(resolvedLocalPaths) > 0 {
		primaryLocalPath = resolvedLocalPaths[0]
	}
	if file.SourceType != "" && file.AccountID != 0 {
		if dir, valid := models.EmbyRemoteDirectory(file.Path); valid && embySafeName(file.FileName) {
			appendEmbyDeletionScope(scopes, seen, syncscope.Scope{
				SourceType: string(file.SourceType),
				AccountID:  file.AccountID,
				RemotePath: path.Join(dir, file.FileName),
				LocalPath:  primaryLocalPath,
			})
			for i := 1; i < len(resolvedLocalPaths); i++ {
				appendEmbyDeletionScope(scopes, seen, syncscope.Scope{LocalPath: resolvedLocalPaths[i]})
			}
			return true
		}
		if file.ExternalSource && file.Path == "" && file.FileName == "" {
			appendEmbyDeletionScope(scopes, seen, syncscope.Scope{
				SourceType:   string(file.SourceType),
				AccountID:    file.AccountID,
				WholeAccount: true,
				LocalPath:    primaryLocalPath,
			})
			for i := 1; i < len(resolvedLocalPaths); i++ {
				appendEmbyDeletionScope(scopes, seen, syncscope.Scope{LocalPath: resolvedLocalPaths[i]})
			}
			return true
		}
		return false
	}
	if len(resolvedLocalPaths) > 0 {
		for _, localPath := range resolvedLocalPaths {
			appendEmbyDeletionScope(scopes, seen, syncscope.Scope{LocalPath: localPath})
		}
		return true
	}
	return false
}

// EmbyDeletionScopesForTargets 根据具体待删除目标构建窄化后的 syncscope 列表。
// 仅保护受影响的精确路径/目录及共享 SyncPath 配置；无法界定影响范围时保守退化为全局保护。
func EmbyDeletionScopesForTargets(targets []models.EmbyDeletionTarget) []syncscope.Scope {
	if len(targets) == 0 {
		return []syncscope.Scope{{Global: true}}
	}
	scopes := make([]syncscope.Scope, 0, len(targets)*2)
	seen := make(map[syncscope.Scope]struct{}, len(targets)*2)
	for _, target := range targets {
		if target.Reason != "" || target.File.Reason != "" {
			continue
		}
		if target.Kind == "directory" && target.Directory != nil {
			if !appendEmbyDeletionFrozenFileScopes(&scopes, seen, target.Directory.Root, target.Directory.LocalPath) {
				return []syncscope.Scope{{Global: true}}
			}
		} else if !appendEmbyDeletionFrozenFileScopes(&scopes, seen, target.File, "") {
			return []syncscope.Scope{{Global: true}}
		}
		for _, binding := range target.SourceBindings {
			if binding.Source.Reference.SyncPathID > 0 {
				appendEmbyDeletionScope(&scopes, seen, syncscope.Scope{SyncPathID: binding.Source.Reference.SyncPathID, SharedConfig: true})
			}
			if binding.Source.Reference.AutoSyncPathID > 0 {
				appendEmbyDeletionScope(&scopes, seen, syncscope.Scope{SyncPathID: binding.Source.Reference.AutoSyncPathID, SharedConfig: true})
			}
			if binding.Source.Reference.LocalPath != "" {
				lp, ok := resolveEmbyDeletionScopeLocalPath(binding.Source.Reference.LocalPath)
				if !ok {
					return []syncscope.Scope{{Global: true}}
				}
				appendEmbyDeletionScope(&scopes, seen, syncscope.Scope{LocalPath: lp})
			}
		}
	}
	if len(scopes) == 0 {
		return []syncscope.Scope{{Global: true}}
	}
	return scopes
}

// EmbyDeletionScopesForInput 根据删除冻结输入与已保存计划构建窄化后的 syncscope 列表。
// 对已明确路径的文件/目录仅锁定对应精确路径与 SharedConfig；尚未补齐远端路径的外部来源按账号隔离；
// 任何无法安全界定范围的场景均保守退化为 Global。
func EmbyDeletionScopesForInput(input models.EmbyDeletionInput, plan *models.EmbyDeletionPlan) []syncscope.Scope {
	scopes := make([]syncscope.Scope, 0, 8)
	seen := make(map[syncscope.Scope]struct{}, 8)
	supplemented := map[string]bool{}
	if plan != nil {
		for _, target := range plan.Targets {
			if target.Reason != "" || target.File.Reason != "" {
				continue
			}
			for _, binding := range target.SourceBindings {
				supplemented[models.EmbyDigest([]any{binding.Owner, binding.Source})] = true
			}
		}
		if len(plan.Targets) > 0 {
			for _, scope := range EmbyDeletionScopesForTargets(plan.Targets) {
				if scope.Global {
					return []syncscope.Scope{{Global: true}}
				}
				appendEmbyDeletionScope(&scopes, seen, scope)
			}
		}
	}
	for _, ds := range input.DirectoryScopes {
		if ds.Root.Reason != "" {
			continue
		}
		if !appendEmbyDeletionFrozenFileScopes(&scopes, seen, ds.Root, ds.LocalPath) {
			return []syncscope.Scope{{Global: true}}
		}
	}
	for _, owner := range input.Owners {
		for _, file := range owner.Files {
			if file.Reason != "" {
				continue
			}
			if !appendEmbyDeletionFrozenFileScopes(&scopes, seen, file, "") {
				return []syncscope.Scope{{Global: true}}
			}
		}
		if owner.Evidence.SourcesJSON == "" {
			continue
		}
		var sources []models.EmbySnapshotSource
		if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &sources); err != nil {
			return []syncscope.Scope{{Global: true}}
		}
		ref := embyOwnerRef(owner)
		for _, source := range sources {
			if embySourceAlreadyFrozen(owner, source) || supplemented[models.EmbyDigest([]any{ref, source})] {
				continue
			}
			if source.Reference.SyncPathID > 0 {
				appendEmbyDeletionScope(&scopes, seen, syncscope.Scope{SyncPathID: source.Reference.SyncPathID, SharedConfig: true})
			}
			if source.Reference.AutoSyncPathID > 0 {
				appendEmbyDeletionScope(&scopes, seen, syncscope.Scope{SyncPathID: source.Reference.AutoSyncPathID, SharedConfig: true})
			}
			localPath, ok := resolveEmbyDeletionScopeLocalPath(source.Reference.LocalPath)
			if !ok {
				return []syncscope.Scope{{Global: true}}
			}
			if source.SourceType != "" && source.AccountID != 0 {
				appendEmbyDeletionScope(&scopes, seen, syncscope.Scope{
					SourceType:   string(source.SourceType),
					AccountID:    source.AccountID,
					WholeAccount: true,
					LocalPath:    localPath,
				})
			} else if localPath != "" {
				appendEmbyDeletionScope(&scopes, seen, syncscope.Scope{LocalPath: localPath})
			}
		}
	}
	for _, sidecar := range input.Sidecars {
		if sidecar.Reason != "" {
			continue
		}
		if !appendEmbyDeletionFrozenFileScopes(&scopes, seen, sidecar, "") {
			return []syncscope.Scope{{Global: true}}
		}
	}
	for _, scoped := range input.ScopedFiles {
		if scoped.File.Reason != "" {
			continue
		}
		if !appendEmbyDeletionFrozenFileScopes(&scopes, seen, scoped.File, "") {
			return []syncscope.Scope{{Global: true}}
		}
	}
	if len(scopes) == 0 {
		return []syncscope.Scope{{Global: true}}
	}
	return scopes
}

// GroupEmbyDeletionTargets 按真实来源、账号和父目录分组，不因重复 SyncPath 拆包。
func GroupEmbyDeletionTargets(targets []models.EmbyDeletionTarget, factory EmbyDeleteProviderFactory) ([][]models.EmbyDeletionTarget, error) {
	var groups [][]models.EmbyDeletionTarget
	for _, target := range targets {
		if target.Kind != "video" && target.Kind != "sidecar" && target.Kind != "scoped_metadata" {
			continue
		}
		provider, err := factory(target.File)
		if err != nil {
			return nil, err
		}
		batch, ok := provider.(EmbyDeleteBatchProvider)
		if !ok {
			groups = append(groups, []models.EmbyDeletionTarget{target})
			continue
		}
		maxFiles, maxBytes := batch.BatchLimits()
		if maxFiles < 1 || maxBytes < 1 {
			return nil, ErrEmbyDeleteUnsupported
		}
		added := false
		for i, group := range groups {
			if !embySameBatchParent(group[0].File, target.File) || len(group) >= maxFiles {
				continue
			}
			files := make([]models.EmbyFrozenFile, 0, len(group)+1)
			for _, member := range group {
				files = append(files, member.File)
			}
			files = append(files, target.File)
			size, err := EmbyDeleteBatchPayloadSize(files)
			if err != nil {
				return nil, err
			}
			if size <= maxBytes {
				groups[i] = append(groups[i], target)
				added = true
				break
			}
		}
		if !added {
			size, err := EmbyDeleteBatchPayloadSize([]models.EmbyFrozenFile{target.File})
			if err != nil || size > maxBytes {
				return nil, fmt.Errorf("删除目标超出批次请求边界: %w", ErrEmbyDeleteUnverified)
			}
			groups = append(groups, []models.EmbyDeletionTarget{target})
		}
	}
	return groups, nil
}

func embySameBatchParent(left, right models.EmbyFrozenFile) bool {
	return left.SourceType == right.SourceType && left.AccountID == right.AccountID && left.AccountIdentity == right.AccountIdentity &&
		left.ParentID == right.ParentID && models.EmbyRemoteDirectoriesMatch(left.SourceType, left.Path, right.Path)
}

type embyDeletionWebhookRecordKey struct{}

func withEmbyDeletionWebhookRecord(ctx context.Context, record models.EmbyWebhookRecord) context.Context {
	if record.ID == 0 || record.ClaimToken == "" {
		return ctx
	}
	return context.WithValue(ctx, embyDeletionWebhookRecordKey{}, record)
}

func embyDeletionWebhookRecordFromContext(ctx context.Context) (models.EmbyWebhookRecord, bool) {
	if ctx == nil {
		return models.EmbyWebhookRecord{}, false
	}
	record, ok := ctx.Value(embyDeletionWebhookRecordKey{}).(models.EmbyWebhookRecord)
	return record, ok && record.ID > 0 && record.ClaimToken != ""
}

func registerEmbyDeletionTargets(ctx context.Context, plan models.EmbyDeletionPlan, targets []models.EmbyDeletionTarget) error {
	webhookRecord, hasWebhookRecord := embyDeletionWebhookRecordFromContext(ctx)
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var (
			currentRecord *models.EmbyWebhookRecord
			indexState    *models.EmbyIndexState
			err           error
		)
		if hasWebhookRecord {
			currentRecord, indexState, err = lockEmbyWebhookClaimWithState(tx, webhookRecord)
		} else {
			indexState, err = models.LockEmbyIndexStateTx(tx, plan.Input.MediaServerType)
		}
		if err != nil {
			return err
		}
		refIDs := make([]string, 0, len(targets))
		seenRef := map[string]struct{}{}
		for _, target := range targets {
			for _, ref := range target.Owners {
				if _, ok := seenRef[ref.ItemID]; !ok {
					seenRef[ref.ItemID] = struct{}{}
					refIDs = append(refIDs, ref.ItemID)
				}
			}
		}
		statesByID, err := loadEmbyItemStatesByIDTx(tx, plan.Input.MediaServerType, plan.Input.ServerID, refIDs)
		if err != nil {
			return err
		}
		var ids []string
		for _, target := range targets {
			for _, ref := range target.Owners {
				state, ok := statesByID[ref.ItemID]
				if !ok {
					return gorm.ErrRecordNotFound
				}
				if state.SnapshotID != ref.SnapshotID || state.Generation != ref.Generation {
					return ErrEmbySnapshotStale
				}
				if !state.Deleted && !slices.Contains(ids, ref.ItemID) {
					ids = append(ids, ref.ItemID)
				}
			}
		}
		if len(ids) == 0 {
			return nil
		}
		if currentRecord != nil {
			// 重试轮次刷新删除屏障时，将本通知仍处于当前 DeletionRevision 的其余已删除条目一并提升到新版本，
			// 并同步写回 record.DeletionRevision，避免后续 AdmitEmbyWebhookSurvivors / FinalizeEmbyWebhookLocal
			// 因 state.Revision != current.DeletionRevision 卡死在 ErrEmbySnapshotStale。
			syncIDs := slices.Clone(ids)
			candidateIDs := make([]string, 0, len(plan.Input.Owners)+1)
			if currentRecord.ItemID != "" && !slices.Contains(syncIDs, currentRecord.ItemID) {
				candidateIDs = append(candidateIDs, currentRecord.ItemID)
			}
			ownerByID := make(map[string]models.EmbyDeletionOwner, len(plan.Input.Owners))
			for _, owner := range plan.Input.Owners {
				ownerByID[owner.Item.ItemId] = owner
				if owner.Item.ItemId != "" && !slices.Contains(syncIDs, owner.Item.ItemId) && !slices.Contains(candidateIDs, owner.Item.ItemId) {
					candidateIDs = append(candidateIDs, owner.Item.ItemId)
				}
			}
			if len(candidateIDs) > 0 {
				otherStates, loadErr := loadEmbyItemStatesByIDTx(tx, plan.Input.MediaServerType, plan.Input.ServerID, candidateIDs)
				if loadErr != nil {
					return loadErr
				}
				for _, id := range candidateIDs {
					st, ok := otherStates[id]
					if !ok || !st.Deleted || st.Revision != currentRecord.DeletionRevision {
						continue
					}
					if owner, isOwner := ownerByID[id]; isOwner {
						if st.SnapshotID != owner.Evidence.ID || st.Generation != owner.Evidence.Generation {
							continue
						}
					}
					syncIDs = append(syncIDs, id)
				}
			}
			slices.Sort(syncIDs)
			newRev, regErr := registerEmbyDeletionLockedTx(tx, indexState, plan.Input.MediaServerType, plan.Input.ServerID, slices.Compact(syncIDs))
			if regErr != nil {
				return regErr
			}
			return tx.Model(&models.EmbyWebhookRecord{}).
				Where("media_server_type = ? AND id = ? AND claim_token = ? AND status = ?",
					currentRecord.MediaServerType, currentRecord.ID, currentRecord.ClaimToken, models.EmbyWebhookRunning).
				Update("deletion_revision", newRev).Error
		}
		_, err = registerEmbyDeletionLockedTx(tx, indexState, plan.Input.MediaServerType, plan.Input.ServerID, ids)
		return err
	})
}

// 删除屏障一旦被存活条目释放，旧执行者不能继续使用原负查询结果。
func validateEmbyDeletionBarrier(ctx context.Context, input models.EmbyDeletionInput, targets []models.EmbyDeletionTarget) error {
	refs := map[string]models.EmbyDeletionOwnerRef{}
	var ids []string
	for _, target := range targets {
		for _, ref := range target.Owners {
			if previous, exists := refs[ref.ItemID]; exists && previous != ref {
				return ErrEmbyIdentityAmbiguous
			}
			if _, exists := refs[ref.ItemID]; !exists {
				ids = append(ids, ref.ItemID)
			}
			refs[ref.ItemID] = ref
		}
	}
	var states []models.EmbyItemState
	if err := db.Db.WithContext(ctx).Where("media_server_type = ? AND server_id = ? AND item_id IN ?", input.MediaServerType, input.ServerID, ids).Find(&states).Error; err != nil {
		return err
	}
	if len(states) != len(refs) {
		return ErrEmbySnapshotStale
	}
	for _, state := range states {
		ref := refs[state.ItemID]
		if !state.Deleted || state.SnapshotID != ref.SnapshotID || state.Generation != ref.Generation {
			return ErrEmbySnapshotStale
		}
	}
	return nil
}

func embyDeletionBatchTarget(targets []models.EmbyDeletionTarget) models.EmbyDeletionTarget {
	merged := targets[0]
	merged.Owners = slices.Clone(merged.Owners)
	merged.SourceBindings = slices.Clone(merged.SourceBindings)
	merged.ScopedMetadata = nil
	for _, target := range targets {
		if target.Kind == "scoped_metadata" {
			merged.ScopedMetadata = append(merged.ScopedMetadata, target.File)
		}
	}
	for _, target := range targets[1:] {
		for _, binding := range target.SourceBindings {
			if !slices.ContainsFunc(merged.SourceBindings, func(known models.EmbyDeletionSupplement) bool {
				return models.EmbyJSON(known) == models.EmbyJSON(binding)
			}) {
				merged.SourceBindings = append(merged.SourceBindings, binding)
			}
		}
		for _, ref := range target.Owners {
			if !slices.Contains(merged.Owners, ref) {
				merged.Owners = append(merged.Owners, ref)
			}
		}
	}
	return merged
}

// embyDeletionTargetJSONIndex 仅索引候选，仍以完整 JSON 确认目标身份。
func embyDeletionTargetJSONIndex(targets []models.EmbyDeletionTarget) map[string][]string {
	index := make(map[string][]string, len(targets))
	for _, target := range targets {
		index[target.Key] = append(index[target.Key], models.EmbyJSON(target))
	}
	return index
}

// ExecuteEmbyDeletionBatch 共同提交选定视频与专属旁车，逐原对象确认部分结果。
// beforeSend 必须先持久登记实际发送的成员，失败即禁止写请求。
func ExecuteEmbyDeletionBatch(ctx context.Context, plan models.EmbyDeletionPlan, targets []models.EmbyDeletionTarget, provider EmbyDeleteProvider, verify EmbyDeletionVerifier, beforeSend func([]models.EmbyDeletionTarget) error) []models.EmbyDeletionResult {
	results := make([]models.EmbyDeletionResult, 0, len(targets))
	failAll := func(outcome models.EmbyDeletionOutcome, err error) []models.EmbyDeletionResult {
		for _, target := range targets {
			results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: outcome, Reason: models.RedactEmbySnapshotError(err.Error())})
		}
		return results
	}
	if len(targets) == 0 {
		return results
	}
	if !plan.Input.CleanupPolicy.AllowsJointBatch() || provider == nil || verify == nil || beforeSend == nil {
		return failAll(models.EmbyDeletionUnresolved, ErrEmbyDeleteUnverified)
	}
	release, err := acquireEmbyDeletionScope(ctx, EmbyDeletionScopesForTargets(targets)...)
	if err != nil {
		return failAll(models.EmbyDeletionFailed, err)
	}
	defer release()
	blockedOwners := map[models.EmbyDeletionOwnerRef]bool{}
	reject := func(target models.EmbyDeletionTarget, outcome models.EmbyDeletionOutcome, err error) {
		results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: outcome, Reason: models.RedactEmbySnapshotError(err.Error())})
		if target.Kind == "video" {
			for _, ref := range target.Owners {
				blockedOwners[ref] = true
			}
		}
	}
	protectDependentMetadata := func(members []models.EmbyDeletionTarget) []models.EmbyDeletionTarget {
		var eligible []models.EmbyDeletionTarget
		for _, target := range members {
			if target.Kind != "video" && slices.ContainsFunc(target.Owners, func(ref models.EmbyDeletionOwnerRef) bool { return blockedOwners[ref] }) {
				reject(target, models.EmbyDeletionUnresolved, errors.New("配套文件的原视频仍需保留或无法确认"))
				continue
			}
			eligible = append(eligible, target)
		}
		return eligible
	}
	knownTargets := embyDeletionTargetJSONIndex(plan.Targets)
	preValidateCtx := withEmbyDeletionValidateCache(ctx)
	if err := preloadEmbyDeletionValidateCache(preValidateCtx, plan, targets); err != nil {
		return failAll(models.EmbyDeletionUnresolved, err)
	}
	var eligible []models.EmbyDeletionTarget
	for _, target := range targets {
		if target.Kind != "video" && target.Kind != "sidecar" && target.Kind != "scoped_metadata" || target.Reason != "" || target.File.Reason != "" ||
			!embySameBatchParent(targets[0].File, target.File) || !slices.Contains(knownTargets[target.Key], models.EmbyJSON(target)) {
			reject(target, models.EmbyDeletionUnresolved, ErrEmbyIdentityAmbiguous)
			continue
		}
		if err := validateEmbyDeletionTarget(preValidateCtx, plan, target); err != nil {
			// 只隔离已明确的成员冲突。数据库／未知查询错误仍阻止整个共同请求。
			if !errors.Is(err, ErrEmbyDeleteUnverified) && !errors.Is(err, ErrEmbyIdentityAmbiguous) && !errors.Is(err, ErrEmbySnapshotStale) && !errors.Is(err, ErrEmbyDeleteUnsupported) && !errors.Is(err, gorm.ErrRecordNotFound) {
				results = results[:0]
				return failAll(models.EmbyDeletionUnresolved, err)
			}
			reject(target, models.EmbyDeletionUnresolved, err)
			continue
		}
		eligible = append(eligible, target)
	}
	targets = protectDependentMetadata(eligible)
	if len(targets) == 0 {
		return results
	}
	if err := registerEmbyDeletionTargets(ctx, plan, targets); err != nil {
		return failAll(models.EmbyDeletionUnresolved, err)
	}
	for len(targets) > 0 {
		err := verify(ctx, plan.Input, embyDeletionBatchTarget(targets))
		if err == nil {
			break
		}
		if conflict, known := errors.AsType[*EmbyDeletionTargetConflict](err); known && len(conflict.Keys) > 0 {
			for _, key := range conflict.Keys {
				if !slices.ContainsFunc(targets, func(target models.EmbyDeletionTarget) bool { return target.Key == key }) {
					return failAll(models.EmbyDeletionUnresolved, err)
				}
			}
			eligible = nil
			for _, target := range targets {
				if slices.Contains(conflict.Keys, target.Key) {
					reject(target, models.EmbyDeletionUnresolved, err)
				} else {
					eligible = append(eligible, target)
				}
			}
			targets = protectDependentMetadata(eligible)
			continue
		}
		conflict, known := errors.AsType[*EmbyDeletionOwnerConflict](err)
		if !known || len(conflict.IDs) == 0 {
			return failAll(models.EmbyDeletionUnresolved, err)
		}
		for _, id := range conflict.IDs {
			if !slices.ContainsFunc(targets, func(target models.EmbyDeletionTarget) bool {
				return slices.ContainsFunc(target.Owners, func(ref models.EmbyDeletionOwnerRef) bool { return ref.ItemID == id })
			}) {
				// 整剧／整季外层条目仍存在等全局冲突不得缩为某个 Episode。
				return failAll(models.EmbyDeletionUnresolved, err)
			}
		}
		eligible = nil
		for _, target := range targets {
			if slices.ContainsFunc(target.Owners, func(ref models.EmbyDeletionOwnerRef) bool { return slices.Contains(conflict.IDs, ref.ItemID) }) {
				reject(target, models.EmbyDeletionUnresolved, err)
			} else {
				eligible = append(eligible, target)
			}
		}
		targets = protectDependentMetadata(eligible)
		// 异常时重新核验剩余 owner 集合，完整清单继续使用同一有界上下文。
	}
	if len(targets) == 0 {
		return results
	}
	listing, err := provider.List(ctx, targets[0].File)
	if err != nil || !embyValidListing(targets[0].File.Path, listing) {
		// 目录已经不存在时，不能让原父目录列表阻断已知原 ID 的异常恢复。
		// 这里只确认结果，不在缺少完整旁车清单时发送任何删除。
		outcome := models.EmbyDeletionFailed
		if err == nil {
			err, outcome = ErrEmbyIdentityAmbiguous, models.EmbyDeletionUnresolved
		}
		for _, target := range targets {
			remote, statErr := provider.Stat(ctx, target.File)
			switch {
			case errors.Is(statErr, ErrEmbyRemoteFileAbsent):
				results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionAlreadyAbsent})
			case statErr != nil:
				reject(target, models.EmbyDeletionFailed, statErr)
			case !embyRemoteMatches(target.File, remote):
				reject(target, models.EmbyDeletionUnresolved, errors.New("原目录不可列举且已知文件身份或位置变化"))
			default:
				reject(target, outcome, err)
			}
		}
		return results
	}
	eligible = nil
	for _, target := range targets {
		if target.Kind != "sidecar" {
			eligible = append(eligible, target)
			continue
		}
		videos := embyMergeVideos(target.DirectoryVideos, embyDirectoryVideos(listing))
		refs, exclusive := embySidecarOwners(target.File.FileName, videos, embyDirectoryTargets(plan, target.File))
		if !exclusive || len(refs) != len(target.Owners) {
			reject(target, models.EmbyDeletionUnresolved, errors.New("配套文件存在需保留或来源不明的视频"))
			continue
		}
		if slices.ContainsFunc(refs, func(ref models.EmbyDeletionOwnerRef) bool { return !slices.Contains(target.Owners, ref) }) {
			reject(target, models.EmbyDeletionUnresolved, ErrEmbyIdentityAmbiguous)
			continue
		}
		eligible = append(eligible, target)
	}
	targets = eligible
	var pending []models.EmbyDeletionTarget
	for _, target := range targets {
		matching := slices.ContainsFunc(listing, func(remote models.EmbyRemoteFile) bool { return embyRemoteMatches(target.File, remote) })
		if !matching {
			remote, err := provider.Stat(ctx, target.File)
			if errors.Is(err, ErrEmbyRemoteFileAbsent) {
				results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionAlreadyAbsent})
				continue
			}
			if err != nil {
				reject(target, models.EmbyDeletionFailed, err)
				continue
			}
			if !embyRemoteMatches(target.File, remote) {
				reject(target, models.EmbyDeletionUnresolved, errors.New("远端文件身份或内容已变化"))
				continue
			}
		}
		pending = append(pending, target)
	}
	pending = protectDependentMetadata(pending)
	if len(pending) == 0 {
		return results
	}
	attemptRegistered := false
	guard := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		dbCtx, cancelDB := context.WithTimeout(ctx, embyBeforeSendDBTimeout)
		defer cancelDB()
		guardValidateCtx := withEmbyDeletionValidateCache(dbCtx)
		if err := preloadEmbyDeletionValidateCache(guardValidateCtx, plan, pending); err != nil {
			return err
		}
		for _, target := range pending {
			if err := validateEmbyDeletionTarget(guardValidateCtx, plan, target); err != nil {
				return err
			}
		}
		finalCtx := context.WithValue(dbCtx, embyDeletionFinalGuardKey{}, true)
		if err := verify(finalCtx, plan.Input, embyDeletionBatchTarget(pending)); err != nil {
			return err
		}
		if err := validateEmbyDeletionBarrier(dbCtx, plan.Input, pending); err != nil {
			return err
		}
		if err := beforeSend(pending); err != nil {
			return err
		}
		attemptRegistered = true
		return nil
	}
	files := make([]models.EmbyFrozenFile, 0, len(pending))
	for _, target := range pending {
		files = append(files, target.File)
	}
	var sent bool
	var sendErr error
	if batch, ok := provider.(EmbyDeleteBatchProvider); ok {
		sent, sendErr = batch.DeleteBatch(ctx, files, guard)
	} else if len(files) == 1 {
		sent, sendErr = provider.Delete(ctx, files[0], guard)
	} else {
		sendErr = ErrEmbyDeleteUnsupported
	}
	// 单文件删除明确返回成功时直接收口，0 次删后确认。
	if sent && sendErr == nil && len(pending) == 1 {
		results = append(results, models.EmbyDeletionResult{Key: pending[0].Key, Outcome: models.EmbyDeletionDeleted})
		return results
	}
	// 尚未通过 guard/beforeSend 即被阻断时，未发出任何网盘删除请求，无需再发云端核验。
	// 预检时效过期或 115 目录并发写冲突（ErrEmbyDeleteTransient）归为 Failed 以允许退避重试。
	if !attemptRegistered && !(sent && sendErr == nil) {
		outcome := models.EmbyDeletionFailed
		if !errors.Is(sendErr, ErrEmbyDeleteTransient) && (errors.Is(sendErr, ErrEmbyDeletionReappeared) || errors.Is(sendErr, ErrEmbyDeleteUnverified) ||
			errors.Is(sendErr, ErrEmbyIdentityAmbiguous) || errors.Is(sendErr, ErrEmbySnapshotStale) ||
			errors.Is(sendErr, ErrEmbyDeleteDisabled)) {
			outcome = models.EmbyDeletionUnresolved
		}
		reason := "网盘删除前核验未通过"
		if sendErr != nil {
			reason = models.RedactEmbySnapshotError(sendErr.Error())
		}
		for _, target := range pending {
			results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: outcome, Reason: reason})
		}
		return results
	}
	// 多文件批量显式成功（热路径）或已发请求返回异常（冷路径）统一走删后确认：
	// 多文件优先 1 次父目录 List（O(1)）；热路径下列表中消失即视为已删，冷路径下消失项补 Stat 区分真删除与已移出目录；
	// 若清单不可用（含显式成功时的罕见 List 失败），退回按稳定 ID 的 Stat 确认，绝不将非原子残留误记为成功。
	return append(results, embyConfirmBatchAfterWrite(ctx, pending, provider, sent, sendErr)...)
}

func embyConfirmBatchAfterWrite(ctx context.Context, pending []models.EmbyDeletionTarget, provider EmbyDeleteProvider, sent bool, sendErr error) []models.EmbyDeletionResult {
	results := make([]models.EmbyDeletionResult, 0, len(pending))
	explicitSuccess := sent && sendErr == nil
	classifyPresent := func(target models.EmbyDeletionTarget, remote models.EmbyRemoteFile) models.EmbyDeletionResult {
		result := models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionFailed}
		switch {
		case !embyRemoteMatches(target.File, remote):
			result.Outcome, result.Reason = models.EmbyDeletionUnresolved, "请求后原文件身份或位置变化，保留核验"
		case errors.Is(sendErr, ErrEmbyDeletionReappeared):
			result.Outcome, result.Reason = models.EmbyDeletionUnresolved, models.RedactEmbySnapshotError(sendErr.Error())
		case sendErr != nil:
			result.Reason = models.RedactEmbySnapshotError(sendErr.Error())
		case !sent:
			result.Reason = "网盘未确认批量删除，原文件仍存在"
		default:
			result.Reason = "网盘返回成功但原文件仍存在"
		}
		return result
	}
	confirmByStat := func(target models.EmbyDeletionTarget) models.EmbyDeletionResult {
		remote, statErr := provider.Stat(ctx, target.File)
		switch {
		case errors.Is(statErr, ErrEmbyRemoteFileAbsent):
			return models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionDeleted}
		case statErr != nil:
			return models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionFailed, Reason: models.RedactEmbySnapshotError(statErr.Error())}
		default:
			return classifyPresent(target, remote)
		}
	}
	if len(pending) > 1 {
		if postListing, listErr := provider.List(ctx, pending[0].File); listErr == nil && embyValidListing(pending[0].File.Path, postListing) {
			byID := make(map[string]models.EmbyRemoteFile, len(postListing))
			byName := make(map[string]models.EmbyRemoteFile, len(postListing))
			for _, remote := range postListing {
				if remote.FileID != "" {
					byID[remote.FileID] = remote
				}
				byName[remote.FileName] = remote
			}
			for _, target := range pending {
				remote, exists := byID[embyFrozenPhysicalID(target.File)]
				if !exists {
					remote, exists = byName[target.File.FileName]
				}
				if !exists {
					if explicitSuccess {
						results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionDeleted})
					} else {
						results = append(results, confirmByStat(target))
					}
					continue
				}
				results = append(results, classifyPresent(target, remote))
			}
			return results
		}
	}
	for _, target := range pending {
		results = append(results, confirmByStat(target))
	}
	return results
}
