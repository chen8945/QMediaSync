package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func validateEmbyDeletionContext(conn *gorm.DB, input models.EmbyDeletionInput) (*models.MediaServerConfig, error) {
	if !input.Authorized {
		return nil, ErrEmbyDeleteDisabled
	}
	config, configErr := models.ReadMediaLibraryConfigTx(conn, input.MediaServerType)
	if err := configErr; err != nil {
		return nil, err
	}
	if !config.Enabled || !config.SyncEnabled || !config.DeleteNetdiskEnabled {
		return nil, ErrEmbyDeleteDisabled
	}
	var index models.EmbyIndexState
	if err := conn.Where("media_server_type = ?", input.MediaServerType).First(&index).Error; err != nil {
		return nil, err
	}
	if input.ServerID == "" || index.ServerID != input.ServerID || index.ServerConfigKey != input.ServerConfigKey || models.EmbyServerConfigIdentity(config) != input.ServerConfigKey {
		return nil, ErrEmbySnapshotStale
	}
	return config, nil
}

func validateEmbyDeletionOwnerEvidence(conn *gorm.DB, input models.EmbyDeletionInput, owner models.EmbyDeletionOwner, requireDeleted bool) error {
	ref := embyOwnerRef(owner)
	var state models.EmbyItemState
	if err := conn.Where("media_server_type = ? AND server_id = ? AND item_id = ?", input.MediaServerType, input.ServerID, ref.ItemID).First(&state).Error; err != nil {
		return err
	}
	if state.SnapshotID != ref.SnapshotID || state.Generation != ref.Generation || requireDeleted && !state.Deleted {
		return ErrEmbySnapshotStale
	}
	var evidence models.EmbyItemEvidence
	if err := conn.First(&evidence, ref.SnapshotID).Error; err != nil {
		return err
	}
	if !sameEmbyFrozenEvidence(evidence, owner.Evidence, input.MediaServerType) || evidence.ServerID != input.ServerID || evidence.ServerConfigKey != input.ServerConfigKey || state.IdentityKey != evidence.IdentityKey ||
		models.EmbyJSON(owner.Files) != evidence.FilesJSON || owner.Item.ItemId != evidence.ItemID || owner.Item.Generation != evidence.Generation {
		return ErrEmbyIdentityAmbiguous
	}
	return nil
}

// ValidateEmbyDeletionSource 在补查前仅核验原来源、删除授权和当前状态，不需要补造物理身份。
func ValidateEmbyDeletionSource(ctx context.Context, input models.EmbyDeletionInput, owner models.EmbyDeletionOwner, source models.EmbySnapshotSource) error {
	conn := db.Db.WithContext(ctx)
	config, err := validateEmbyDeletionContext(conn, input)
	if err != nil {
		return err
	}
	if !input.CleanupPolicy.AllowsJointBatch() || !slices.ContainsFunc(input.Owners, func(frozen models.EmbyDeletionOwner) bool { return models.EmbyJSON(frozen) == models.EmbyJSON(owner) }) {
		return ErrEmbyIdentityAmbiguous
	}
	if err := validateEmbyDeletionOwnerEvidence(conn, input, owner, true); err != nil {
		return err
	}
	return validateEmbyFrozenDeletionSource(conn, config, owner, source)
}

func validateEmbyFrozenDeletionSource(conn *gorm.DB, config *models.MediaServerConfig, owner models.EmbyDeletionOwner, source models.EmbySnapshotSource) error {
	if source.SyncFileID != 0 || source.ItemID != "" && source.ItemID != owner.Item.ItemId || source.AccountID == 0 || source.AccountIdentity == "" || source.ObjectID == "" {
		return ErrEmbyIdentityAmbiguous
	}
	var sources []models.EmbySnapshotSource
	if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &sources); err != nil {
		return err
	}
	if !slices.Contains(sources, source) || embySourceAlreadyFrozen(owner, source) {
		return ErrEmbyIdentityAmbiguous
	}
	if err := validateEmbySTRMReferenceTx(conn, config, source.Reference); err != nil {
		return err
	}
	var account models.Account
	if err := conn.First(&account, source.AccountID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &EmbyDeletionOwnerConflict{IDs: []string{owner.Item.ItemId}, Err: fmt.Errorf("来源账号不存在: %w", err)}
		}
		return err
	}
	if account.SourceType != source.SourceType || models.EmbyAccountIdentity(account) != source.AccountIdentity {
		return &EmbyDeletionOwnerConflict{IDs: []string{owner.Item.ItemId}, Err: fmt.Errorf("%w: 来源账号已更换", ErrEmbyDeleteUnverified)}
	}
	switch source.SourceType {
	case models.SourceType115:
		if source.ObjectKind == "pickcode" || source.ObjectKind == "file_id" {
			return nil
		}
	case models.SourceTypeBaiduPan:
		if source.ObjectKind == "fs_id" {
			return nil
		}
	case models.SourceTypeOpenList:
		if source.ObjectKind == "openlist_id" {
			return nil
		}
	}
	return ErrEmbyDeleteUnverified
}

func embyDeletionPhysicalKey(file models.EmbyFrozenFile) string {
	id := embyFrozenPhysicalID(file)
	if file.SourceType == models.SourceTypeOpenList {
		id = file.OpenlistObjectID
	}
	if id == "" {
		return ""
	}
	return models.EmbyDigest([]any{file.SourceType, file.AccountID, file.AccountIdentity, id})
}

// 同一稳定对象可能由不同 PickCode 或 STRM 引用定位，仍须核对位置和内容代际。
func embySupplementFilesMatch(left, right models.EmbyFrozenFile) bool {
	if embyDeletionPhysicalKey(left) == "" || embyDeletionPhysicalKey(left) != embyDeletionPhysicalKey(right) {
		return false
	}
	l, r := embyRemoteFromFrozen(left), embyRemoteFromFrozen(right)
	l.Path, _ = models.EmbyRemoteDirectory(l.Path)
	r.Path, _ = models.EmbyRemoteDirectory(r.Path)
	l.PickCode, r.PickCode = "", ""
	if l.MTime != 0 && r.MTime != 0 && helpers.SameSecondUnixMilli(l.MTime, r.MTime) {
		l.MTime, r.MTime = 0, 0
	}
	return l == r
}

func embySourceAlreadyFrozen(owner models.EmbyDeletionOwner, source models.EmbySnapshotSource) bool {
	return slices.ContainsFunc(owner.Files, func(file models.EmbyFrozenFile) bool {
		if source.SourceType != "" && source.SourceType != file.SourceType ||
			source.AccountID != 0 && source.AccountID != file.AccountID ||
			source.AccountIdentity != "" && source.AccountIdentity != file.AccountIdentity {
			return false
		}
		return source.SyncFileID != 0 && source.SyncFileID == file.SyncFileID ||
			source.ObjectID == "" && source.ID != "" && source.ID == file.SourceID ||
			source.PickCode != "" && source.PickCode == file.PickCode
	})
}

func addEmbyDeletionSupplements(ctx context.Context, plan *models.EmbyDeletionPlan) error {
	for i, supplement := range plan.Supplements {
		// 同一来源只能绑定一次，不能在重试或同一计划内改指另一个对象。
		if slices.ContainsFunc(plan.Supplements[:i], func(previous models.EmbyDeletionSupplement) bool {
			return previous.Owner == supplement.Owner && previous.Source == supplement.Source
		}) {
			return ErrEmbyIdentityAmbiguous
		}
		index := slices.IndexFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool {
			return target.Kind == "video" && embyDeletionPhysicalKey(target.File) != "" && embyDeletionPhysicalKey(target.File) == embyDeletionPhysicalKey(supplement.File)
		})
		if index == -1 {
			index = len(plan.Targets)
			plan.Targets = append(plan.Targets, models.EmbyDeletionTarget{Key: EmbyDeletionFileKey(supplement.File), Kind: "video", File: supplement.File})
		}
		target := &plan.Targets[index]
		if !embySupplementFilesMatch(target.File, supplement.File) {
			target.Reason = "source_identity_conflict"
		}
		if !slices.Contains(target.Owners, supplement.Owner) {
			target.Owners = append(target.Owners, supplement.Owner)
		}
		target.SourceBindings = append(target.SourceBindings, supplement)
	}
	for _, owner := range plan.Input.Owners {
		var sources []models.EmbySnapshotSource
		if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &sources); err != nil {
			return err
		}
		for _, source := range sources {
			if embySourceAlreadyFrozen(owner, source) || slices.ContainsFunc(plan.Supplements, func(supplement models.EmbyDeletionSupplement) bool {
				return supplement.Owner == embyOwnerRef(owner) && supplement.Source == source
			}) {
				continue
			}
			issue := "source_unresolved:" + owner.Item.ItemId
			if !slices.Contains(plan.Issues, issue) {
				plan.Issues = append(plan.Issues, issue)
			}
		}
	}
	for _, target := range plan.Targets {
		if len(target.SourceBindings) != 0 && target.Reason == "" {
			if err := validateEmbyDeletionTarget(ctx, *plan, target); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateEmbyTargetSourceBindings(conn *gorm.DB, config *models.MediaServerConfig, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget) error {
	if target.File.ExternalSource && target.Kind != "sidecar" && (target.Kind != "video" || len(target.SourceBindings) == 0) {
		return ErrEmbyIdentityAmbiguous
	}
	for _, binding := range target.SourceBindings {
		if !slices.ContainsFunc(plan.Supplements, func(supplement models.EmbyDeletionSupplement) bool {
			return models.EmbyJSON(supplement) == models.EmbyJSON(binding)
		}) ||
			!slices.Contains(target.Owners, binding.Owner) || !embySupplementFilesMatch(binding.File, target.File) {
			return ErrEmbyIdentityAmbiguous
		}
		ownerIndex := slices.IndexFunc(plan.Input.Owners, func(owner models.EmbyDeletionOwner) bool { return embyOwnerRef(owner) == binding.Owner })
		if ownerIndex == -1 {
			return ErrEmbyIdentityAmbiguous
		}
		if err := validateEmbyDeletionSupplement(conn, config, plan.Input.Owners[ownerIndex], binding); err != nil {
			return err
		}
	}
	// 同对象的其他引用不能通过删减 target.Owners 或 SourceBindings 被绕过。
	for _, binding := range plan.Supplements {
		if embyDeletionPhysicalKey(binding.File) == embyDeletionPhysicalKey(target.File) &&
			!slices.ContainsFunc(target.SourceBindings, func(present models.EmbyDeletionSupplement) bool {
				return models.EmbyJSON(present) == models.EmbyJSON(binding)
			}) {
			return ErrEmbyIdentityAmbiguous
		}
	}
	return nil
}

func validateEmbyDeletionSupplement(conn *gorm.DB, config *models.MediaServerConfig, owner models.EmbyDeletionOwner, binding models.EmbyDeletionSupplement) error {
	file, source := binding.File, binding.Source
	if binding.Owner != embyOwnerRef(owner) || binding.ReadAt.IsZero() || binding.ReadAt.After(time.Now()) ||
		!file.ExternalSource || file.SyncFileID != 0 || file.SyncPathID != 0 || file.LocalRoot != "" || file.LocalFilePath != "" || file.RemoteRoot != "" || file.RootFileID != "" || file.FileCreatedAt != 0 || file.Reason != "" ||
		source.SyncFileID != 0 || source.ItemID != "" && source.ItemID != owner.Item.ItemId ||
		file.SourceType != source.SourceType || file.AccountID == 0 || file.AccountID != source.AccountID || file.AccountIdentity == "" || file.AccountIdentity != source.AccountIdentity || file.SourceID != source.ID || file.Reference != source.Reference {
		return ErrEmbyIdentityAmbiguous
	}
	if err := validateEmbyFrozenDeletionSource(conn, config, owner, source); err != nil {
		return err
	}
	if source.ObjectID == "" || embyDeletionPhysicalKey(file) == "" || !embyRemoteMatches(file, embyRemoteFromFrozen(file)) {
		return ErrEmbyIdentityAmbiguous
	}
	switch file.SourceType {
	case models.SourceType115:
		if file.ParentID == "" || !(source.ObjectKind == "pickcode" && source.ObjectID == file.PickCode || source.ObjectKind == "file_id" && source.ObjectID == file.FileID) {
			return ErrEmbyIdentityAmbiguous
		}
	case models.SourceTypeBaiduPan:
		if source.ObjectKind != "fs_id" || source.ObjectID != embyFrozenPhysicalID(file) {
			return ErrEmbyIdentityAmbiguous
		}
	case models.SourceTypeOpenList:
		// 删除期首次得到的对象 ID 不能证明路径自观察以来未被替换。
		if source.ObjectKind != "openlist_id" || source.ObjectID != file.OpenlistObjectID || !models.EmbyRemoteDirectoriesMatch(file.SourceType, file.FileID, path.Join(file.Path, file.FileName)) {
			return ErrEmbyDeleteUnverified
		}
	default:
		return ErrEmbyDeleteUnsupported
	}
	return nil
}

// ValidateEmbyDeletionSupplement 在远端补查结果进入首次计划前核验其来源和当前账号。
func ValidateEmbyDeletionSupplement(ctx context.Context, owner models.EmbyDeletionOwner, supplement models.EmbyDeletionSupplement) error {
	conn := db.Db.WithContext(ctx)
	config, configErr := models.ReadMediaLibraryConfigTx(conn, owner.Evidence.MediaServerType)
	if err := configErr; err != nil {
		return err
	}
	return validateEmbyDeletionSupplement(conn, config, owner, supplement)
}
