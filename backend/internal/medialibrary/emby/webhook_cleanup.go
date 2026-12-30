package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// processCleanupDeletion 只处理收件时明确采用当前策略的工作。
func (worker *webhookWorker) processCleanupDeletion(ctx context.Context, record models.EmbyWebhookRecord, input models.EmbyDeletionInput) error {
	var savedPlan *models.EmbyDeletionPlan
	if record.PlanJSON != "" {
		var parsed models.EmbyDeletionPlan
		if err := json.Unmarshal([]byte(record.PlanJSON), &parsed); err != nil {
			return err
		}
		if err := parsed.Input.BindMediaServerType(record.MediaServerType); err != nil {
			return err
		}
		if !parsed.Input.CleanupPolicy.AllowsJointBatch() {
			return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "unsupported_cleanup_policy", 0, false)
		}
		if err := ValidateEmbyDeletionInputMetadata(parsed.Input); err != nil {
			return finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, "invalid_metadata_evidence", 0, false)
		}
		savedPlan = &parsed
	}
	deletionScopes := EmbyDeletionScopesForInput(input, savedPlan)
	ctx, release, err := BeginEmbyDeletionExecution(ctx, deletionScopes...)
	if err != nil {
		return err
	}
	defer release()
	ctx = newEmbyDeletionVerificationContext(ctx)
	var survivors, protected []string
	var verificationFailure bool
	verificationCalls := 0
	observeVerification := func(err error) {
		if alive, ok := errors.AsType[*embySurvivingItemsError](err); ok {
			survivors = append(survivors, alive.IDs...)
		} else if shared, ok := errors.AsType[*embyProtectedOwnersError](err); ok {
			protected = append(protected, shared.IDs...)
		} else if _, ok := errors.AsType[*EmbyDeletionTargetConflict](err); ok {
			// 已明确的元数据保留者只形成目标级 unresolved，不是网络故障。
		} else if err != nil {
			verificationFailure = true
		}
	}
	verify := func(ctx context.Context, input models.EmbyDeletionInput, target models.EmbyDeletionTarget) error {
		verificationCalls++
		if err := CheckEmbyWebhookClaim(ctx, record); err != nil {
			return err
		}
		err := worker.verify(ctx, input, target)
		observeVerification(err)
		if alive, ok := errors.AsType[*embySurvivingItemsError](err); ok {
			return &EmbyDeletionOwnerConflict{IDs: alive.IDs, Err: err}
		}
		if shared, ok := errors.AsType[*embyProtectedOwnersError](err); ok {
			return &EmbyDeletionOwnerConflict{IDs: shared.IDs, Err: err}
		}
		return err
	}

	var plan models.EmbyDeletionPlan
	var supplementRetriesExhausted bool
	if savedPlan != nil {
		plan = *savedPlan
	} else {
		// 重复通知快速短路：当本次所有成员文件均已有同连接、同物理代际的历史删除成功记录，
		// 且无需外部补查时，仅做 1 次轻量 Emby 缺失确认即直接收口，0 次网盘请求。
		if done, shortErr := worker.tryShortCircuitReusedDeletion(ctx, record, input); shortErr != nil {
			return shortErr
		} else if done {
			return nil
		}
		supplements, supplementIssues, supplementErr := prepareEmbyDeletionSupplements(ctx, input, worker.provider, verify, record.Attempts+1 >= webhookMaxAttempts)
		if supplementErr != nil {
			return supplementErr
		}
		supplementRetriesExhausted = slices.ContainsFunc(supplementIssues, func(issue string) bool {
			return strings.HasPrefix(issue, "source_unresolved:source_lookup_retries_exhausted:")
		})
		plan, err = buildEmbyDeletionPlan(ctx, input, supplements, supplementIssues, worker.provider, verify)
		if err != nil {
			return err
		}
		var absent []models.EmbyDeletionResult
		plan, absent, err = ConfirmEmbyDeletionPlanInventory(ctx, plan, worker.provider, verify)
		if err != nil {
			return err
		}
		if err := SaveEmbyWebhookPlan(ctx, record, plan, absent...); err != nil {
			return err
		}
		// 目录准入失败可正常降级；文件批次会独立核验并分类真实执行错误。
		verificationFailure = false
	}
	saved, err := LoadEmbyWebhookTargets(ctx, record.ID)
	if err != nil {
		return err
	}
	states := make(map[string]models.EmbyWebhookTarget, len(saved))
	for _, target := range saved {
		states[target.TargetKey] = target
	}
	complete := func(key string) bool {
		state := states[key]
		return state.Outcome == models.EmbyDeletionDeleted || state.Outcome == models.EmbyDeletionAlreadyAbsent
	}
	targets := make(map[string]models.EmbyDeletionTarget, len(plan.Targets))
	for _, target := range plan.Targets {
		targets[target.Key] = target
	}
	persist := func(attempt string, results []models.EmbyDeletionResult) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var rows []models.EmbyWebhookTarget
		if err := persistWebhook(ctx, func() error {
			var err error
			rows, err = saveEmbyWebhookBatchResultsWithRows(ctx, record, attempt, results)
			return err
		}); err != nil {
			return err
		}
		for _, row := range rows {
			states[row.TargetKey] = row
		}
		if helpers.AppLogger != nil {
			logEmbyWebhookBatchResults(record, targets, states, results)
		}
		return nil
	}
	retainProviderFailure := func(failed []models.EmbyDeletionTarget, providerErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(failed) == 0 || !errors.Is(providerErr, gorm.ErrRecordNotFound) && !errors.Is(providerErr, models.ErrEmbyDeleteUnverified) {
			// 数据库等未知故障不能按目标缩小影响范围。
			return providerErr
		}
		original := failed[0].File
		if original.AccountID == 0 || original.AccountIdentity == "" || slices.ContainsFunc(failed, func(target models.EmbyDeletionTarget) bool {
			return target.File.SourceType != original.SourceType || target.File.AccountID != original.AccountID || target.File.AccountIdentity != original.AccountIdentity
		}) {
			return providerErr
		}
		// factory 的通用错误本身不证明账号冲突；必须核对这组原账号。
		var account models.Account
		accountErr := db.Db.WithContext(ctx).First(&account, original.AccountID).Error
		reason := "source_account_changed"
		switch {
		case errors.Is(accountErr, gorm.ErrRecordNotFound):
			reason = "source_account_missing"
		case accountErr != nil:
			return accountErr
		case account.SourceType == original.SourceType && models.EmbyAccountIdentity(account) == original.AccountIdentity:
			return providerErr
		}
		results := make([]models.EmbyDeletionResult, 0, len(failed))
		for _, target := range failed {
			results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: reason})
		}
		return persist("", results)
	}
	confirmExhausted := func(target models.EmbyDeletionTarget) error {
		provider, err := worker.provider(target.File)
		if err != nil {
			return retainProviderFailure([]models.EmbyDeletionTarget{target}, err)
		}
		result := ConfirmEmbyWebhookTargetAbsence(ctx, plan, target, provider, verify)
		// 确认不属于旧 claim 的发送，不补写旧 attempt，也不增加发送次数。
		return persist("", []models.EmbyDeletionResult{result})
	}
	// 预先批量查询所有未完成目标的历史成功代际，消除目录与文件循环内的 N+1 查询。
	incompleteTargets := make([]models.EmbyDeletionTarget, 0, len(plan.Targets))
	for _, target := range plan.Targets {
		if state, found := states[target.Key]; found && !complete(target.Key) && state.Attempts < EmbyWebhookTargetMaxAttempts {
			incompleteTargets = append(incompleteTargets, target)
		}
	}
	priorSuccesses, err := FindEmbyWebhookSuccesses(ctx, record, incompleteTargets)
	if err != nil {
		return err
	}
	// 本轮启动前已在同通知早先尝试中完成的历史视频，供整目录部分重试与旁车重试复用核验其未从回收站恢复。
	preCompletedVideos := make(map[string]bool)
	targetsByKey := make(map[string]models.EmbyDeletionTarget, len(plan.Targets))
	for _, target := range plan.Targets {
		targetsByKey[target.Key] = target
		if target.Kind == "video" && complete(target.Key) {
			preCompletedVideos[target.Key] = true
		}
	}
	checkedVideoAbsent := make(map[string]*models.EmbyDeletionResult)
	checkVideoAbsent := func(video models.EmbyDeletionTarget) *models.EmbyDeletionResult {
		if cached, ok := checkedVideoAbsent[video.Key]; ok {
			return cached
		}
		res := checkEmbyVideoAbsentForDependent(ctx, worker, video)
		checkedVideoAbsent[video.Key] = res
		return res
	}
	ctx = withEmbyDeletionWebhookRecord(ctx, record)
	// 根操作在前；正常成功后，覆盖成员与根在一个事务中完成，后续没有子项 Stat。
	for _, target := range plan.Targets {
		state, found := states[target.Key]
		if !found {
			return errors.New("媒体删除目标尚未持久保存")
		}
		if target.Kind != "directory" || complete(target.Key) {
			continue
		}
		if state.Attempts >= EmbyWebhookTargetMaxAttempts {
			if err := confirmExhausted(target); err != nil {
				return err
			}
			continue
		}
		if _, reused := priorSuccesses[target.Key]; reused {
			if err := validateEmbyDirectoryTarget(ctx, plan, target); err != nil {
				if err := persist("", []models.EmbyDeletionResult{{
					Key:     target.Key,
					Outcome: models.EmbyDeletionUnresolved,
					Reason:  models.RedactEmbySnapshotError(err.Error()),
				}}); err != nil {
					return err
				}
				continue
			}
			if err := validateEmbyDeletionBarrier(ctx, plan.Input, []models.EmbyDeletionTarget{target}); err != nil {
				if err := persist("", []models.EmbyDeletionResult{{
					Key:     target.Key,
					Outcome: models.EmbyDeletionUnresolved,
					Reason:  models.RedactEmbySnapshotError(err.Error()),
				}}); err != nil {
					return err
				}
				continue
			}
			verificationTarget := target
			verificationTarget.Directory = nil
			if err := verify(ctx, plan.Input, verificationTarget); err != nil {
				if err := persist("", []models.EmbyDeletionResult{{
					Key:     target.Key,
					Outcome: models.EmbyDeletionUnresolved,
					Reason:  models.RedactEmbySnapshotError(err.Error()),
				}}); err != nil {
					return err
				}
				continue
			}
			// 仅对同样具备同代际历史成功记录的覆盖成员标记 AlreadyAbsent；
			// 若某成员此前未确认删除（如已被移出目录标为 unresolved），或存在任一未确认删除的依赖旁车/季级元数据（不论目录内外），
			// 则把对应覆盖视频留给后续 reusedFiles/文件流程独立核验，确保共用视频重现保护。
			hasPendingDependent := func(member models.EmbyDeletionTarget) bool {
				if member.Kind != "video" {
					return false
				}
				return slices.ContainsFunc(plan.Targets, func(other models.EmbyDeletionTarget) bool {
					if other.Kind == "directory" || other.Kind == "video" || complete(other.Key) {
						return false
					}
					if _, otherReused := priorSuccesses[other.Key]; otherReused {
						return false
					}
					return slices.ContainsFunc(other.Owners, func(ref models.EmbyDeletionOwnerRef) bool {
						return slices.Contains(member.Owners, ref)
					})
				})
			}
			reusedResults := make([]models.EmbyDeletionResult, 0, 1+len(target.CoveredKeys))
			reusedResults = append(reusedResults, models.EmbyDeletionResult{
				Key:     target.Key,
				Outcome: models.EmbyDeletionAlreadyAbsent,
				Reason:  "reused_confirmed_physical_generation",
			})
			for _, coveredKey := range target.CoveredKeys {
				if !complete(coveredKey) {
					if _, coveredReused := priorSuccesses[coveredKey]; coveredReused {
						if member, ok := targetsByKey[coveredKey]; ok && hasPendingDependent(member) {
							continue
						}
						reusedResults = append(reusedResults, models.EmbyDeletionResult{
							Key:     coveredKey,
							Outcome: models.EmbyDeletionAlreadyAbsent,
							Reason:  "reused_confirmed_physical_generation",
						})
					}
				}
			}
			if err := persist("", reusedResults); err != nil {
				return err
			}
			continue
		}
		// 若首轮整目录失败后（含同代际前序通知）已在文件回退中删掉部分视频，重试整目录前必须确认这些已完成视频未从回收站恢复，
		// 避免整目录递归删除绕过文件侧重现保护；正常首轮无已完成成员，0 额外开销。
		var partialRetryFailure *models.EmbyDeletionResult
		for _, coveredKey := range target.CoveredKeys {
			_, priorCompleted := priorSuccesses[coveredKey]
			if !preCompletedVideos[coveredKey] && !priorCompleted {
				continue
			}
			if video, ok := targetsByKey[coveredKey]; ok && video.Kind == "video" {
				if failure := checkVideoAbsent(video); failure != nil {
					partialRetryFailure = failure
					break
				}
			}
		}
		if partialRetryFailure != nil {
			if err := persist("", []models.EmbyDeletionResult{{
				Key:     target.Key,
				Outcome: partialRetryFailure.Outcome,
				Reason:  partialRetryFailure.Reason,
			}}); err != nil {
				return err
			}
			continue
		}
		provider, err := worker.provider(target.File)
		if err != nil {
			if err := retainProviderFailure([]models.EmbyDeletionTarget{target}, err); err != nil {
				return err
			}
			continue
		}
		attempt := ""
		result := ExecuteEmbyDeletionDirectory(ctx, plan, target, provider, verify, func() error {
			var err error
			attempt, err = BeginEmbyWebhookAttempt(ctx, record, []models.EmbyDeletionTarget{target})
			return err
		})
		if err := persist(attempt, []models.EmbyDeletionResult{result}); err != nil {
			return err
		}
	}
	var pending []models.EmbyDeletionTarget
	var reusedFiles []models.EmbyDeletionTarget
	providers := make(map[string]EmbyDeleteProvider)
	for _, target := range plan.Targets {
		state := states[target.Key]
		if target.Kind == "directory" || complete(target.Key) {
			continue
		}
		if state.Attempts >= EmbyWebhookTargetMaxAttempts {
			if err := confirmExhausted(target); err != nil {
				return err
			}
			continue
		}
		if _, reused := priorSuccesses[target.Key]; reused {
			reusedFiles = append(reusedFiles, target)
			continue
		}
		provider, err := worker.provider(target.File)
		if err != nil {
			if err := retainProviderFailure([]models.EmbyDeletionTarget{target}, err); err != nil {
				return err
			}
			continue
		}
		providers[target.Key] = provider
		pending = append(pending, target)
	}
	// 同代际已确认删除的目标合并做 1 次轻量本地+远端核验后批量收口，不再逐个拆单发网盘 Stat；
	// 若同通知中仍有依赖该视频的未完成旁车，则 Fail-Closed 确认原视频未重现，避免误删重现视频的旁车。
	if len(reusedFiles) > 0 {
		var remaining []models.EmbyDeletionTarget
		var rejected []models.EmbyDeletionResult
		reusedValidateCtx := withEmbyDeletionValidateCache(ctx)
		if err := preloadEmbyDeletionValidateCache(reusedValidateCtx, plan, reusedFiles); err != nil {
			for _, target := range reusedFiles {
				rejected = append(rejected, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: models.RedactEmbySnapshotError(err.Error())})
			}
		} else {
			for _, target := range reusedFiles {
				if err := validateEmbyDeletionTarget(reusedValidateCtx, plan, target); err != nil {
					rejected = append(rejected, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: models.RedactEmbySnapshotError(err.Error())})
					continue
				}
				if err := validateEmbyDeletionBarrier(ctx, plan.Input, []models.EmbyDeletionTarget{target}); err != nil {
					rejected = append(rejected, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: models.RedactEmbySnapshotError(err.Error())})
					continue
				}
				remaining = append(remaining, target)
			}
		}
		for len(remaining) > 0 {
			err := verify(ctx, plan.Input, embyDeletionBatchTarget(remaining))
			if err == nil {
				break
			}
			if conflict, ok := errors.AsType[*EmbyDeletionTargetConflict](err); ok && len(conflict.Keys) > 0 {
				allMatched := true
				for _, key := range conflict.Keys {
					if !slices.ContainsFunc(remaining, func(target models.EmbyDeletionTarget) bool { return target.Key == key }) {
						allMatched = false
						break
					}
				}
				if allMatched {
					var next []models.EmbyDeletionTarget
					for _, target := range remaining {
						if slices.Contains(conflict.Keys, target.Key) {
							rejected = append(rejected, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: models.RedactEmbySnapshotError(err.Error())})
						} else {
							next = append(next, target)
						}
					}
					if len(next) < len(remaining) {
						remaining = next
						continue
					}
				}
			} else if conflict, ok := errors.AsType[*EmbyDeletionOwnerConflict](err); ok && len(conflict.IDs) > 0 {
				// 外层 Season/Series 存活等全局冲突不会命中成员 Owners，必须整体拒收并退出循环，严禁死循环。
				allMatched := true
				for _, id := range conflict.IDs {
					if !slices.ContainsFunc(remaining, func(target models.EmbyDeletionTarget) bool {
						return slices.ContainsFunc(target.Owners, func(ref models.EmbyDeletionOwnerRef) bool { return ref.ItemID == id })
					}) {
						allMatched = false
						break
					}
				}
				if allMatched {
					var next []models.EmbyDeletionTarget
					for _, target := range remaining {
						if slices.ContainsFunc(target.Owners, func(ref models.EmbyDeletionOwnerRef) bool { return slices.Contains(conflict.IDs, ref.ItemID) }) {
							rejected = append(rejected, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: models.RedactEmbySnapshotError(err.Error())})
						} else {
							next = append(next, target)
						}
					}
					if len(next) < len(remaining) {
						remaining = next
						continue
					}
				}
			}
			for _, target := range remaining {
				rejected = append(rejected, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: models.RedactEmbySnapshotError(err.Error())})
			}
			remaining = nil
		}
		batchResults := make([]models.EmbyDeletionResult, 0, len(remaining)+len(rejected))
		for _, target := range remaining {
			hasPendingDependent := target.Kind == "video" && slices.ContainsFunc(pending, func(other models.EmbyDeletionTarget) bool {
				return other.Kind != "video" && slices.ContainsFunc(other.Owners, func(ref models.EmbyDeletionOwnerRef) bool {
					return slices.Contains(target.Owners, ref)
				})
			})
			if hasPendingDependent {
				if failure := checkVideoAbsent(target); failure != nil {
					batchResults = append(batchResults, *failure)
					continue
				}
			}
			batchResults = append(batchResults, models.EmbyDeletionResult{
				Key:     target.Key,
				Outcome: models.EmbyDeletionAlreadyAbsent,
				Reason:  "reused_confirmed_physical_generation",
			})
		}
		batchResults = append(batchResults, rejected...)
		if len(batchResults) > 0 {
			if err := persist("", batchResults); err != nil {
				return err
			}
		}
	}
	// 分组复用刚取得的 provider，避免为排除失效账号增加重复查询。
	// 执行时仍获取当前 provider 并完成原有身份及发送前核验。
	groupProvider := func(file models.EmbyFrozenFile) (EmbyDeleteProvider, error) {
		provider, found := providers[EmbyDeletionFileKey(file)]
		if !found {
			return nil, models.ErrEmbyIdentityAmbiguous
		}
		return provider, nil
	}
	groups, err := GroupEmbyDeletionTargets(pending, groupProvider)
	if err != nil {
		return err
	}
	executeGroup := func(group []models.EmbyDeletionTarget) error {
		if len(group) == 0 {
			return nil
		}
		provider, err := worker.provider(group[0].File)
		if err != nil {
			return retainProviderFailure(group, err)
		}
		attempt := ""
		beforeVerification := verificationCalls
		results := ExecuteEmbyDeletionBatch(ctx, plan, group, provider, verify, func(members []models.EmbyDeletionTarget) error {
			var err error
			attempt, err = BeginEmbyWebhookAttempt(ctx, record, members)
			return err
		})
		if verificationCalls == beforeVerification && slices.ContainsFunc(results, func(result models.EmbyDeletionResult) bool { return result.Outcome == models.EmbyDeletionUnresolved }) {
			// 本地新引用可先阻止云端写入，但仍须独立核验旧条目能否清理索引。
			merged := group[0]
			merged.Owners = slices.Clone(merged.Owners)
			var ids []string
			for _, target := range group {
				for _, ref := range target.Owners {
					if !slices.Contains(ids, ref.ItemID) {
						ids = append(ids, ref.ItemID)
					}
					if !slices.Contains(merged.Owners, ref) {
						merged.Owners = append(merged.Owners, ref)
					}
				}
			}
			localErr := verifyEmbyLocalDeletion(ctx, input, ids)
			observeVerification(localErr)
			if localErr == nil {
				_ = verify(ctx, input, merged)
			}
		}
		return persist(attempt, results)
	}
	remainingVideos := make(map[string]bool, len(pending))
	for _, target := range pending {
		if target.Kind == "video" {
			remainingVideos[target.Key] = true
		}
	}
	var deferred []models.EmbyDeletionTarget
	for _, group := range groups {
		groupVideos := make(map[string]bool, len(group))
		for _, target := range group {
			if target.Kind == "video" {
				groupVideos[target.Key] = true
				delete(remainingVideos, target.Key)
			}
		}
		var eligible []models.EmbyDeletionTarget
		var retained []models.EmbyDeletionResult
		for _, target := range group {
			blocked, waitForVideo := false, false
			var videoCheckFailure *models.EmbyDeletionResult
			if target.Kind != "video" {
				for _, video := range plan.Targets {
					if video.Kind != "video" || groupVideos[video.Key] || !slices.ContainsFunc(video.Owners, func(owner models.EmbyDeletionOwnerRef) bool {
						return slices.Contains(target.Owners, owner)
					}) {
						continue
					}
					// 同通知早先尝试已记成功的依赖视频：复用同目录缓存 List 确认未从回收站恢复（0 额外网盘请求）。
					if complete(video.Key) {
						if preCompletedVideos[video.Key] {
							if failure := checkVideoAbsent(video); failure != nil {
								videoCheckFailure = failure
								break
							}
						}
						continue
					}
					if remainingVideos[video.Key] {
						waitForVideo = true
					} else {
						blocked = true
						break
					}
				}
			}
			switch {
			case videoCheckFailure != nil:
				retained = append(retained, models.EmbyDeletionResult{
					Key:     target.Key,
					Outcome: videoCheckFailure.Outcome,
					Reason:  videoCheckFailure.Reason,
				})
			case blocked:
				retained = append(retained, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: "原视频在其他批次尚未完成删除，保留其元数据"})
			case waitForVideo:
				deferred = append(deferred, target)
			default:
				eligible = append(eligible, target)
			}
		}
		if len(retained) > 0 {
			if err := persist("", retained); err != nil {
				return err
			}
		}
		if err := executeGroup(eligible); err != nil {
			return err
		}
	}
	if len(deferred) > 0 {
		var eligible []models.EmbyDeletionTarget
		var retained []models.EmbyDeletionResult
		for _, target := range deferred {
			// 本轮暂缓的附件只在全部相关视频完成后恢复，不能仅检查触发暂缓的目标。
			blocked := slices.ContainsFunc(plan.Targets, func(video models.EmbyDeletionTarget) bool {
				return video.Kind == "video" && !complete(video.Key) && slices.ContainsFunc(video.Owners, func(owner models.EmbyDeletionOwnerRef) bool {
					return slices.Contains(target.Owners, owner)
				})
			})
			if blocked {
				retained = append(retained, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved, Reason: "原视频尚未完成删除，保留本轮暂缓的元数据"})
			} else {
				eligible = append(eligible, target)
			}
		}
		if len(retained) > 0 {
			if err := persist("", retained); err != nil {
				return err
			}
		}
		deferredGroups, err := GroupEmbyDeletionTargets(eligible, groupProvider)
		if err != nil {
			return err
		}
		for _, group := range deferredGroups {
			if err := executeGroup(group); err != nil {
				return err
			}
		}
	}
	if len(survivors) > 0 {
		slices.Sort(survivors)
		if err := AdmitEmbyWebhookSurvivors(ctx, record, slices.Compact(survivors)); err != nil {
			return err
		}
	}
	if len(protected) > 0 {
		slices.Sort(protected)
		protected = slices.Compact(protected)
		if err := verifyEmbyLocalDeletion(ctx, input, protected); err != nil {
			return err
		}
		if err := FinalizeEmbyWebhookLocal(ctx, record, protected); err != nil {
			return err
		}
	}
	results := make([]models.EmbyDeletionResult, 0, len(states))
	unresolved, retry := len(plan.Targets) == 0 || embyHasBlockingPlanIssue(plan.Issues), verificationFailure
	for _, state := range states {
		results = append(results, models.EmbyDeletionResult{Key: state.TargetKey, Outcome: state.Outcome, Reason: state.Reason})
		if state.Outcome == models.EmbyDeletionFailed {
			retry = true
		}
		if !complete(state.TargetKey) {
			unresolved = true
		}
	}
	if retry {
		if err := FinalizeEmbyDeletionPlan(ctx, plan, results); err != nil {
			return err
		}
		return errors.New("部分媒体删除目标未完成，保留身份并重新核验")
	}
	status, reason := models.EmbyWebhookDone, ""
	if unresolved {
		status, reason = models.EmbyWebhookUnresolved, "部分目标或目录证据不完整，已保留原因"
	}
	return finalizeAndFinishEmbyDeletion(ctx, record, plan, results, status, reason, supplementRetriesExhausted)
}

func (worker *webhookWorker) tryShortCircuitReusedDeletion(ctx context.Context, record models.EmbyWebhookRecord, input models.EmbyDeletionInput) (bool, error) {
	if !record.Authorized || !input.Authorized || len(input.Owners) == 0 || !input.CleanupPolicy.AllowsJointBatch() {
		return false, nil
	}
	if err := ValidateEmbyDeletionInputMetadata(input); err != nil {
		return false, nil
	}
	if embyHasBlockingPlanIssue(input.Issues) {
		return false, nil
	}
	var candidates []models.EmbyDeletionTarget
	byKey := map[string]int{}
	ownerIDs := make([]string, 0, len(input.Owners))
	for _, owner := range input.Owners {
		if len(owner.Files) == 0 {
			return false, nil
		}
		var sources []models.EmbySnapshotSource
		if owner.Evidence.SourcesJSON != "" {
			if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &sources); err != nil {
				return false, nil
			}
			for _, source := range sources {
				if !embySourceAlreadyFrozen(owner, source) {
					return false, nil
				}
			}
		}
		ownerIDs = append(ownerIDs, owner.Item.ItemId)
		ref := embyOwnerRef(owner)
		for _, file := range owner.Files {
			if file.Reason != "" {
				return false, nil
			}
			key := EmbyDeletionFileKey(file)
			if idx, ok := byKey[key]; ok {
				if !slices.Contains(candidates[idx].Owners, ref) {
					candidates[idx].Owners = append(candidates[idx].Owners, ref)
				}
				continue
			}
			byKey[key] = len(candidates)
			candidates = append(candidates, models.EmbyDeletionTarget{Key: key, Kind: "video", File: file, Owners: []models.EmbyDeletionOwnerRef{ref}})
		}
	}
	for _, sidecar := range input.Sidecars {
		if sidecar.Reason != "" {
			return false, nil
		}
		key := EmbyDeletionFileKey(sidecar)
		if _, ok := byKey[key]; ok {
			continue
		}
		byKey[key] = len(candidates)
		candidates = append(candidates, models.EmbyDeletionTarget{Key: key, Kind: "sidecar", File: sidecar})
	}
	for _, scoped := range input.ScopedFiles {
		if !embyScopedFileAuthorized(input, scoped) {
			continue
		}
		if scoped.File.Reason != "" {
			return false, nil
		}
		key := EmbyDeletionFileKey(scoped.File)
		if _, ok := byKey[key]; ok {
			continue
		}
		byKey[key] = len(candidates)
		candidates = append(candidates, models.EmbyDeletionTarget{Key: key, Kind: "scoped_metadata", File: scoped.File})
	}
	if len(candidates) == 0 {
		return false, nil
	}
	priorSuccesses, err := FindEmbyWebhookSuccesses(ctx, record, candidates)
	if err != nil {
		return false, err
	}
	if len(priorSuccesses) != len(candidates) {
		return false, nil
	}
	// 所有待删物理目标（含已冻结旁车与季级元数据）此前均已在本服务器同代际确认删除；
	// 仅在租约有效、删除屏障未释放且所有 owner 确已从媒体服务器消失时快速收口。
	var videoCandidates []models.EmbyDeletionTarget
	for _, candidate := range candidates {
		if candidate.Kind == "video" {
			videoCandidates = append(videoCandidates, candidate)
		}
	}
	if len(videoCandidates) == 0 {
		return false, nil
	}
	if err := CheckEmbyWebhookClaim(ctx, record); err != nil {
		return false, err
	}
	if err := validateEmbyDeletionBarrier(ctx, input, videoCandidates); err != nil {
		return false, nil
	}
	if err := worker.verify(ctx, input, embyDeletionBatchTarget(videoCandidates)); err != nil {
		if alive, ok := errors.AsType[*embySurvivingItemsError](err); ok {
			// 多条目且非外层容器全局存活、仅部分成员存活时，回退标准流程做单条目隔离。
			outerSurviving := slices.Contains(alive.IDs, input.ItemID)
			hasAbsentOwner := slices.ContainsFunc(ownerIDs, func(id string) bool { return !slices.Contains(alive.IDs, id) })
			if len(ownerIDs) > 1 && !outerSurviving && hasAbsentOwner {
				return false, nil
			}
			if admitErr := AdmitEmbyWebhookSurvivors(ctx, record, alive.IDs); admitErr != nil {
				return false, admitErr
			}
			return true, finishEmbyWebhook(ctx, record, models.EmbyWebhookUnresolved, alive.Error(), 0, false)
		}
		// 其他核验问题回退标准计划流程处理，保证语义一致。
		return false, nil
	}
	if err := persistWebhook(ctx, func() error {
		return finalizeAndFinishEmbyWebhookLocal(ctx, record, ownerIDs, models.EmbyWebhookDone, "reused_confirmed_physical_generation")
	}); err != nil {
		return false, err
	}
	logEmbyWebhookFinished(record, models.EmbyWebhookDone, "reused_confirmed_physical_generation")
	return true, nil
}

func finalizeAndFinishEmbyDeletion(
	ctx context.Context,
	record models.EmbyWebhookRecord,
	plan models.EmbyDeletionPlan,
	results []models.EmbyDeletionResult,
	status, reason string,
	consume bool,
) error {
	err := persistWebhook(ctx, func() error {
		return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			current, state, err := lockEmbyWebhookClaimWithState(tx, record)
			if err != nil {
				return err
			}
			if err := finalizeEmbyDeletionPlanLockedTx(tx, state, plan, results); err != nil {
				return err
			}
			return finishEmbyWebhookLockedTx(tx, current, status, reason, 0, consume)
		})
	})
	if err == nil {
		logEmbyWebhookFinished(record, status, reason)
	}
	return err
}

// checkEmbyVideoAbsentForDependent 在放行部分重试的整目录或依赖某已完成视频的旁车/季级元数据前，
// 按已知稳定 ID（Stat）核验原视频确已从网盘缺失，覆盖原位恢复、改名与移入子目录等情形。
func checkEmbyVideoAbsentForDependent(ctx context.Context, worker *webhookWorker, video models.EmbyDeletionTarget) *models.EmbyDeletionResult {
	prov, err := worker.provider(video.File)
	if err != nil {
		outcome := models.EmbyDeletionFailed
		if errors.Is(err, models.ErrEmbyDeleteUnverified) || errors.Is(err, models.ErrEmbyIdentityAmbiguous) {
			outcome = models.EmbyDeletionUnresolved
		}
		return &models.EmbyDeletionResult{
			Key:     video.Key,
			Outcome: outcome,
			Reason:  models.RedactEmbySnapshotError(err.Error()),
		}
	}
	remote, statErr := prov.Stat(ctx, video.File)
	switch {
	case errors.Is(statErr, ErrEmbyRemoteFileAbsent):
		return nil
	case statErr != nil:
		return &models.EmbyDeletionResult{
			Key:     video.Key,
			Outcome: models.EmbyDeletionFailed,
			Reason:  models.RedactEmbySnapshotError(statErr.Error()),
		}
	case embyRemoteMatches(video.File, remote):
		return &models.EmbyDeletionResult{
			Key:     video.Key,
			Outcome: models.EmbyDeletionUnresolved,
			Reason:  models.RedactEmbySnapshotError(ErrEmbyDeletionReappeared.Error()),
		}
	default:
		return &models.EmbyDeletionResult{
			Key:     video.Key,
			Outcome: models.EmbyDeletionUnresolved,
			Reason:  "远端文件身份或位置已变化，保留核验",
		}
	}
}

const embyDeletionPerFileInfoLogLimit = 10

// logEmbyWebhookBatchResults 输出删除批次结果日志：
// 1. 复用整目录成功时仅打印 1 条目录汇总 INFO（附覆盖文件数），覆盖成员降为 DEBUG，避免大剧刷屏；
// 2. 失败/未确认项始终逐条输出 INFO/WARN 便于排障；
// 3. 文件模式成功项 ≤ 10 个时逐条输出 INFO，超过 10 个时合并为 1 条汇总 INFO、逐文件明细降为 DEBUG。
func logEmbyWebhookBatchResults(
	record models.EmbyWebhookRecord,
	targets map[string]models.EmbyDeletionTarget,
	states map[string]models.EmbyWebhookTarget,
	results []models.EmbyDeletionResult,
) {
	item := embyWebhookLogItem(record.ItemID, embyWebhookRecordLabel(record))
	serverName := mediaServerName(record.MediaServerType)
	resultByKey := make(map[string]models.EmbyDeletionResult, len(results))
	for _, r := range results {
		resultByKey[r.Key] = r
	}
	suppressedByDir := make(map[string]bool)
	dirCoveredCounts := make(map[string]int)
	for _, r := range results {
		target := targets[r.Key]
		if target.Kind != "directory" || (r.Outcome != models.EmbyDeletionDeleted && r.Outcome != models.EmbyDeletionAlreadyAbsent) {
			continue
		}
		count := 0
		for _, coveredKey := range target.CoveredKeys {
			if cr, ok := resultByKey[coveredKey]; ok && (cr.Outcome == models.EmbyDeletionDeleted || cr.Outcome == models.EmbyDeletionAlreadyAbsent) {
				suppressedByDir[coveredKey] = true
				count++
			}
		}
		if count > 0 {
			dirCoveredCounts[r.Key] = count
		}
	}

	var fileSuccesses []models.EmbyDeletionResult
	for _, result := range results {
		target := targets[result.Key]
		reasonLabel := embyWebhookReasonLabel(webhookLogURL.ReplaceAllString(result.Reason, "[URL]"))
		if reasonLabel != "" {
			reasonLabel = "，原因：" + reasonLabel
		}
		if suppressedByDir[result.Key] {
			helpers.AppLogger.Debugf("%s 删除文件结果：通知 #%d，%s，%s %q，结果：%s%s", serverName, record.ID, item, embyDeletionTargetNoun(target.Kind),
				webhookLogURL.ReplaceAllString(target.File.FileName, "[URL]"), embyDeletionOutcomeLabel(result.Outcome), reasonLabel)
			continue
		}
		if result.Outcome == models.EmbyDeletionFailed {
			helpers.AppLogger.Warnf("%s 删除诊断：通知 #%d，处理轮次=%d，账号=%d，来源=%q，file_id=%.128q，parent_id=%.128q，已发送次数=%d",
				record.MediaServerType.DisplayName(), record.ID, record.Attempts+1, target.File.AccountID, target.File.SourceType,
				webhookLogURL.ReplaceAllString(target.File.FileID, "[URL]"), webhookLogURL.ReplaceAllString(target.File.ParentID, "[URL]"), states[result.Key].Attempts)
		}
		if target.Kind == "directory" {
			coveredNote := ""
			if n := dirCoveredCounts[result.Key]; n > 0 {
				coveredNote = fmt.Sprintf("（含 %d 个已覆盖文件）", n)
			}
			helpers.AppLogger.Infof("%s 删除文件结果：通知 #%d，%s，%s %q%s，结果：%s%s", serverName, record.ID, item, embyDeletionTargetNoun(target.Kind),
				webhookLogURL.ReplaceAllString(target.File.FileName, "[URL]"), coveredNote, embyDeletionOutcomeLabel(result.Outcome), reasonLabel)
			continue
		}
		if result.Outcome == models.EmbyDeletionDeleted || result.Outcome == models.EmbyDeletionAlreadyAbsent {
			fileSuccesses = append(fileSuccesses, result)
			continue
		}
		helpers.AppLogger.Infof("%s 删除文件结果：通知 #%d，%s，%s %q，结果：%s%s", serverName, record.ID, item, embyDeletionTargetNoun(target.Kind),
			webhookLogURL.ReplaceAllString(target.File.FileName, "[URL]"), embyDeletionOutcomeLabel(result.Outcome), reasonLabel)
	}

	if len(fileSuccesses) == 0 {
		return
	}
	if len(fileSuccesses) <= embyDeletionPerFileInfoLogLimit {
		for _, result := range fileSuccesses {
			target := targets[result.Key]
			reasonLabel := embyWebhookReasonLabel(webhookLogURL.ReplaceAllString(result.Reason, "[URL]"))
			if reasonLabel != "" {
				reasonLabel = "，原因：" + reasonLabel
			}
			helpers.AppLogger.Infof("%s 删除文件结果：通知 #%d，%s，%s %q，结果：%s%s", serverName, record.ID, item, embyDeletionTargetNoun(target.Kind),
				webhookLogURL.ReplaceAllString(target.File.FileName, "[URL]"), embyDeletionOutcomeLabel(result.Outcome), reasonLabel)
		}
		return
	}
	deletedCount, absentCount := 0, 0
	for _, result := range fileSuccesses {
		target := targets[result.Key]
		if result.Outcome == models.EmbyDeletionDeleted {
			deletedCount++
		} else {
			absentCount++
		}
		reasonLabel := embyWebhookReasonLabel(webhookLogURL.ReplaceAllString(result.Reason, "[URL]"))
		if reasonLabel != "" {
			reasonLabel = "，原因：" + reasonLabel
		}
		helpers.AppLogger.Debugf("%s 删除文件结果：通知 #%d，%s，%s %q，结果：%s%s", serverName, record.ID, item, embyDeletionTargetNoun(target.Kind),
			webhookLogURL.ReplaceAllString(target.File.FileName, "[URL]"), embyDeletionOutcomeLabel(result.Outcome), reasonLabel)
	}
	var parts []string
	if deletedCount > 0 {
		parts = append(parts, fmt.Sprintf("已删除 %d 个", deletedCount))
	}
	if absentCount > 0 {
		parts = append(parts, fmt.Sprintf("网盘上已不存在 %d 个", absentCount))
	}
	helpers.AppLogger.Infof("%s 删除文件结果：通知 #%d，%s，本批共完成 %d 个文件（%s）",
		serverName, record.ID, item, len(fileSuccesses), strings.Join(parts, "，"))
}
