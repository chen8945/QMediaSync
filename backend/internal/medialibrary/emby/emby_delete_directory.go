package emby

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type embyDeletionFinalGuardKey struct{}

// IsEmbyDeletionFinalGuard 表示已进入发送前检查，只能使用已完成且未过期的核验读取。
func IsEmbyDeletionFinalGuard(ctx context.Context) bool {
	final, _ := ctx.Value(embyDeletionFinalGuardKey{}).(bool)
	return final
}

// WithEmbyDeletionFinalGuard 标记上下文已进入最终发送守卫阶段。
func WithEmbyDeletionFinalGuard(ctx context.Context) context.Context {
	return context.WithValue(ctx, embyDeletionFinalGuardKey{}, true)
}

// AddEmbyDirectoryTargets 只从已保存的媒体根选取目录，不向未证明的祖先上溯。
// 先检查保留成员，调用方随后只为未被覆盖的文件读取旁车清单。
func AddEmbyDirectoryTargets(ctx context.Context, plan *models.EmbyDeletionPlan, factory EmbyDeleteProviderFactory, verifiers ...EmbyDeletionVerifier) error {
	if plan == nil || !plan.Input.CleanupPolicy.AllowsDirectoryContent() || !slices.Contains([]string{"Movie", "Season", "Series"}, plan.Input.ItemType) {
		return nil
	}
	if factory == nil {
		factory = NewEmbyDeleteProvider
	}
	candidates := slices.Clone(plan.Input.DirectoryScopes)
	// 路径短的已证明媒体根优先；这里只消除包含关系，不寻找共同祖先。
	slices.SortFunc(candidates, func(a, b models.EmbyDirectoryScope) int {
		left, right := embyDirectoryFullPath(a), embyDirectoryFullPath(b)
		if len(left) != len(right) {
			return len(left) - len(right)
		}
		return strings.Compare(EmbyDirectoryScopeKey(a), EmbyDirectoryScopeKey(b))
	})
	logDowngrade := func(scope models.EmbyDirectoryScope, reason string) {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("%s 整目录删除降级为按文件删除（%s，ItemId %s，目录 %q）：%s",
				plan.Input.MediaServerType.DisplayName(), scope.MediaType, scope.ItemID, scope.Root.FileName, models.RedactEmbySnapshotError(reason))
		}
	}
	matchedScope := false
	for _, scope := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !validEmbyDirectoryScope(scope) || scope.MediaType != plan.Input.ItemType || scope.ItemID != plan.Input.ItemID {
			continue
		}
		matchedScope = true
		provider, err := factory(scope.Root)
		if err != nil {
			logDowngrade(scope, "无法初始化网盘客户端："+err.Error())
			continue
		}
		directoryProvider, supported := provider.(EmbyDeleteDirectoryProvider)
		if !supported || !directoryProvider.SupportsDirectoryDelete() {
			continue
		}
		target := models.EmbyDeletionTarget{Key: "directory:" + EmbyDirectoryScopeKey(scope), Kind: "directory", File: scope.Root, Directory: &scope}
		blocked := false
		for _, member := range plan.Targets {
			if !embyDirectoryContainsFile(scope, member.File) {
				continue
			}
			if member.CoveredBy != "" || member.Kind == "directory" || member.Reason != "" || member.File.Reason != "" {
				blocked = true
				break
			}
			target.CoveredKeys = append(target.CoveredKeys, member.Key)
			target.SourceBindings = append(target.SourceBindings, member.SourceBindings...)
			for _, ref := range member.Owners {
				if !slices.Contains(target.Owners, ref) {
					target.Owners = append(target.Owners, ref)
				}
			}
		}
		if blocked || len(target.CoveredKeys) == 0 || len(target.Owners) == 0 {
			logDowngrade(scope, "目录成员存在已被覆盖或异常目标")
			continue
		}
		if embyDirectoryHasUnconfirmedOwners(*plan, scope) {
			logDowngrade(scope, "目录归属条目仍存在未确认文件来源")
			continue
		}
		if err := validateEmbyDirectoryTarget(ctx, *plan, target); err != nil {
			logDowngrade(scope, err.Error())
			continue
		}
		if _, _, err := embyPrepareDirectory(ctx, scope, provider); err != nil && !errors.Is(err, ErrEmbyRemoteFileAbsent) {
			logDowngrade(scope, "原目录云端状态核验未通过："+err.Error())
			continue
		}
		if len(verifiers) > 0 && verifiers[0] != nil {
			if err := verifiers[0](ctx, plan.Input, target); err != nil {
				logDowngrade(scope, err.Error())
				continue
			}
		}
		// 已知旁车有自己的历史身份；未知文件只属于目录操作，不伪造逐文件结果。
		embyAddDirectorySidecars(plan, &target)
		for i := range plan.Targets {
			if slices.Contains(target.CoveredKeys, plan.Targets[i].Key) {
				plan.Targets[i].CoveredBy = target.Key
			}
		}
		plan.Targets = append(plan.Targets, target)
	}
	if !matchedScope && helpers.AppLogger != nil {
		helpers.AppLogger.Infof("%s 整目录删除降级为按文件删除（%s，ItemId %s）：未捕获到可信媒体目录证据",
			plan.Input.MediaServerType.DisplayName(), plan.Input.ItemType, plan.Input.ItemID)
	}
	return nil
}

func embyIssueAffectsItem(issue, itemID string) bool {
	if itemID == "" {
		return false
	}
	if !strings.HasPrefix(issue, "no_confirmed_files:") && !strings.HasPrefix(issue, "source_unresolved:") {
		return false
	}
	return strings.HasSuffix(issue, ":"+itemID)
}

func embyOwnerBelongsToDirectoryScope(owner models.EmbyDeletionOwner, scope models.EmbyDirectoryScope, ownersByID map[string]models.EmbyDeletionOwner) bool {
	switch scope.MediaType {
	case "Movie":
		if owner.Item.ItemId == scope.ItemID || (owner.Item.PartOfItemID != "" && owner.Item.PartOfItemID == scope.ItemID) {
			return true
		}
	case "Season":
		if owner.Item.SeasonId == scope.ItemID {
			return true
		}
		if owner.Item.PartOfItemID != "" {
			if parent, ok := ownersByID[owner.Item.PartOfItemID]; ok && parent.Item.SeasonId == scope.ItemID {
				return true
			}
		}
	case "Series":
		if owner.Item.SeriesId == scope.ItemID {
			return true
		}
		if owner.Item.PartOfItemID != "" {
			if parent, ok := ownersByID[owner.Item.PartOfItemID]; ok && parent.Item.SeriesId == scope.ItemID {
				return true
			}
		}
	}
	if metadata, err := DecodeEmbyMetadata(owner.Evidence.SidecarsJSON); err == nil {
		if slices.ContainsFunc(metadata.DirectoryScopes, func(known models.EmbyDirectoryScope) bool {
			return models.EmbyJSON(known) == models.EmbyJSON(scope)
		}) {
			return true
		}
	}
	return false
}

// embyDirectoryHasUnconfirmedOwners 阻止在存在未确认成员、异常目标或补查未解决来源时将目录升级为整目录递归删除，
// 让已确认成员安全降级回逐文件删除；外部通知附带的 candidate_unresolved 不阻断已有可靠目录归属的整删。
func embyDirectoryHasUnconfirmedOwners(plan models.EmbyDeletionPlan, scope models.EmbyDirectoryScope) bool {
	ownersByID := make(map[string]models.EmbyDeletionOwner, len(plan.Input.Owners))
	for _, owner := range plan.Input.Owners {
		if owner.Item.ItemId != "" {
			ownersByID[owner.Item.ItemId] = owner
		}
	}
	confirmedVideoOwners := make(map[models.EmbyDeletionOwnerRef]bool, len(plan.Input.Owners))
	invalidOwners := make(map[models.EmbyDeletionOwnerRef]bool)
	for _, member := range plan.Targets {
		if member.Kind == "directory" {
			continue
		}
		if member.Reason != "" || member.File.Reason != "" {
			for _, ref := range member.Owners {
				invalidOwners[ref] = true
			}
			continue
		}
		if member.Kind == "video" {
			for _, ref := range member.Owners {
				confirmedVideoOwners[ref] = true
			}
		}
	}
	for _, owner := range plan.Input.Owners {
		if !embyOwnerBelongsToDirectoryScope(owner, scope, ownersByID) {
			continue
		}
		ref := embyOwnerRef(owner)
		if invalidOwners[ref] || !confirmedVideoOwners[ref] {
			return true
		}
		for _, issue := range plan.Issues {
			if embyIssueAffectsItem(issue, owner.Item.ItemId) {
				return true
			}
		}
	}
	return false
}

func embyDirectoryFullPath(scope models.EmbyDirectoryScope) string {
	return path.Join(scope.Root.Path, scope.Root.FileName)
}

func embyDirectoryContainsFile(scope models.EmbyDirectoryScope, file models.EmbyFrozenFile) bool {
	return file.SourceType == scope.Root.SourceType && file.AccountID == scope.Root.AccountID && file.AccountIdentity == scope.Root.AccountIdentity &&
		models.EmbyRemotePathWithin(file.SourceType, embyDirectoryFullPath(scope), path.Join(file.Path, file.FileName))
}

func embyAddDirectorySidecars(plan *models.EmbyDeletionPlan, directory *models.EmbyDeletionTarget) {
	for _, file := range plan.Input.Sidecars {
		if file.Reason != "" || !embyDirectoryContainsFile(*directory.Directory, file) {
			continue
		}
		key := EmbyDeletionFileKey(file)
		if slices.ContainsFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Key == key }) {
			continue
		}
		var videos []models.EmbyRemoteFile
		for _, video := range plan.Input.DirectoryVideos {
			if embySameBatchParent(file, video) {
				videos = embyMergeVideos(videos, []models.EmbyRemoteFile{embyRemoteFromFrozen(video)})
			}
		}
		for _, target := range plan.Targets {
			if target.Kind == "video" && embySameBatchParent(file, target.File) {
				videos = embyMergeVideos(videos, []models.EmbyRemoteFile{embyRemoteFromFrozen(target.File)})
			}
		}
		refs, exclusive := embySidecarOwners(file.FileName, videos, embyDirectoryTargets(*plan, file))
		if !exclusive {
			continue
		}
		plan.Targets = append(plan.Targets, models.EmbyDeletionTarget{Key: key, Kind: "sidecar", File: file, Owners: refs, DirectoryVideos: videos})
		directory.CoveredKeys = append(directory.CoveredKeys, key)
	}
}

func validateEmbyDirectoryTarget(ctx context.Context, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget) error {
	if !plan.Input.Authorized {
		return ErrEmbyDeleteDisabled
	}
	if !plan.Input.CleanupPolicy.AllowsDirectoryContent() || target.Kind != "directory" || target.Directory == nil || len(target.Owners) == 0 {
		return ErrEmbyDeleteUnverified
	}
	scope := *target.Directory
	if !validEmbyDirectoryScope(scope) || scope.Root != target.File || scope.MediaType != plan.Input.ItemType || scope.ItemID != plan.Input.ItemID || target.Key != "directory:"+EmbyDirectoryScopeKey(scope) ||
		!slices.ContainsFunc(plan.Input.DirectoryScopes, func(known models.EmbyDirectoryScope) bool { return models.EmbyJSON(known) == models.EmbyJSON(scope) }) {
		return ErrEmbyIdentityAmbiguous
	}
	if embyDirectoryHasUnconfirmedOwners(plan, scope) {
		return errors.New("媒体目录仍存在未确认或未解析来源的成员，禁止整目录删除")
	}
	seen := map[string]bool{}
	var sourceBindings []models.EmbyDeletionSupplement
	for _, key := range target.CoveredKeys {
		memberIndex := slices.IndexFunc(plan.Targets, func(member models.EmbyDeletionTarget) bool { return member.Key == key })
		if memberIndex < 0 || seen[key] {
			return ErrEmbyIdentityAmbiguous
		}
		seen[key] = true
		member := plan.Targets[memberIndex]
		if member.Kind == "directory" || !embyDirectoryContainsFile(scope, member.File) || member.CoveredBy != "" && member.CoveredBy != target.Key {
			return ErrEmbyIdentityAmbiguous
		}
		if len(member.SourceBindings) != 0 {
			if err := validateEmbyDeletionTarget(ctx, plan, member); err != nil {
				return err
			}
			sourceBindings = append(sourceBindings, member.SourceBindings...)
		}
		for _, ref := range member.Owners {
			if !slices.Contains(target.Owners, ref) {
				return ErrEmbyIdentityAmbiguous
			}
		}
	}
	if len(seen) == 0 {
		return ErrEmbyIdentityAmbiguous
	}
	if models.EmbyJSON(sourceBindings) != models.EmbyJSON(target.SourceBindings) {
		return ErrEmbyIdentityAmbiguous
	}
	conn := db.Db.WithContext(ctx)
	config, configErr := models.ReadMediaLibraryConfigTx(conn, plan.Input.MediaServerType)
	if err := configErr; err != nil {
		return err
	}
	if !config.Enabled || !config.SyncEnabled || !config.DeleteNetdiskEnabled {
		return ErrEmbyDeleteDisabled
	}
	if scope.Root.Reference.EmbyPath != "" {
		if err := validateEmbySTRMReferenceTx(conn, config, scope.Root.Reference); err != nil {
			return err
		}
	} else {
		currentReference := ResolveEmbySTRMReference(config, scope.LocalPath)
		if currentReference.LocalRoot != "" || currentReference.Reason != "" {
			return ErrEmbySnapshotStale
		}
	}
	var index models.EmbyIndexState
	if err := conn.Where("media_server_type = ?", plan.Input.MediaServerType).First(&index).Error; err != nil {
		return err
	}
	if plan.Input.ServerID == "" || index.ServerID != plan.Input.ServerID || index.ServerConfigKey != plan.Input.ServerConfigKey || models.EmbyServerConfigIdentity(config) != plan.Input.ServerConfigKey {
		return ErrEmbySnapshotStale
	}
	var account models.Account
	if err := conn.First(&account, scope.Root.AccountID).Error; err != nil {
		return err
	}
	if account.SourceType != scope.Root.SourceType || models.EmbyAccountIdentity(account) != scope.Root.AccountIdentity {
		return ErrEmbyIdentityAmbiguous
	}
	var root models.SyncPath
	if err := conn.First(&root, scope.Root.SyncPathID).Error; err != nil {
		return err
	}
	if root.SourceType != scope.Root.SourceType || root.AccountId != scope.Root.AccountID || root.GetFullLocalPath() != scope.Root.LocalRoot || root.RemotePath != scope.Root.RemoteRoot || root.BaseCid != scope.Root.RootFileID {
		return ErrEmbyIdentityAmbiguous
	}
	if !filepath.IsAbs(scope.LocalPath) || !models.EmbyPathWithin(root.GetFullLocalPath(), scope.LocalPath) || !models.EmbyRemotePathWithin(root.SourceType, root.RemotePath, embyDirectoryFullPath(scope)) {
		return ErrEmbyIdentityAmbiguous
	}
	var roots []models.SyncPath
	if err := conn.Where("source_type = ? AND account_id = ?", scope.Root.SourceType, scope.Root.AccountID).Find(&roots).Error; err != nil {
		return err
	}
	for _, protected := range roots {
		remote := protected.RemotePath
		if remote == "" {
			remote = "/"
		}
		if _, valid := models.EmbyRemoteDirectory(remote); !valid {
			return ErrEmbyIdentityAmbiguous
		}
		if scope.Root.FileID == protected.BaseCid || models.EmbyRemotePathWithin(scope.Root.SourceType, embyDirectoryFullPath(scope), remote) || models.EmbyPathWithin(scope.LocalPath, protected.GetFullLocalPath()) {
			return errors.New("媒体目录包含同步目录的根目录，禁止整目录删除")
		}
	}
	confirmed := false
	for _, ref := range target.Owners {
		ownerIndex := slices.IndexFunc(plan.Input.Owners, func(owner models.EmbyDeletionOwner) bool { return embyOwnerRef(owner) == ref })
		if ownerIndex < 0 {
			return ErrEmbyIdentityAmbiguous
		}
		owner := plan.Input.Owners[ownerIndex]
		var state models.EmbyItemState
		if err := conn.Where("media_server_type = ? AND server_id = ? AND item_id = ?", plan.Input.MediaServerType, plan.Input.ServerID, ref.ItemID).First(&state).Error; err != nil {
			return err
		}
		if state.SnapshotID != ref.SnapshotID || state.Generation != ref.Generation {
			return ErrEmbySnapshotStale
		}
		var evidence models.EmbyItemEvidence
		if err := conn.First(&evidence, ref.SnapshotID).Error; err != nil {
			return err
		}
		if !sameEmbyFrozenEvidence(evidence, owner.Evidence, plan.Input.MediaServerType) || evidence.ServerID != plan.Input.ServerID || evidence.ServerConfigKey != plan.Input.ServerConfigKey || evidence.ItemID != ref.ItemID || evidence.Generation != ref.Generation || models.EmbyJSON(owner.Files) != evidence.FilesJSON {
			return ErrEmbyIdentityAmbiguous
		}
		metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(metadata.DirectoryScopes, func(known models.EmbyDirectoryScope) bool { return models.EmbyJSON(known) == models.EmbyJSON(scope) }) {
			confirmed = true
		}
	}
	if !confirmed {
		return ErrEmbyIdentityAmbiguous
	}
	return embyCheckDirectoryRetainers(ctx, plan, target)
}

// 同时匹配标准绝对路径和历史根相对路径；LIKE 的特殊字符始终转义。
func embyDirectorySubtreeQuery(conn *gorm.DB, scope models.EmbyDirectoryScope) *gorm.DB {
	full, valid := models.EmbyRemoteDirectory(embyDirectoryFullPath(scope))
	if !valid {
		return conn.Where("1 = 0")
	}
	relative := strings.TrimPrefix(full, "/")
	escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return conn.Where("f.source_type = ? AND f.account_id = ?", scope.Root.SourceType, scope.Root.AccountID).
		Where("(f.remote_dir_path = ? OR f.remote_dir_path LIKE ? ESCAPE '!' OR f.remote_dir_path = ? OR f.remote_dir_path LIKE ? ESCAPE '!')", full, escape.Replace(full)+"/%", relative, escape.Replace(relative)+"/%")
}

const EmbyDirectoryLedgerPageSize = 500

type embyDirectoryUser struct {
	models.SyncFile   `gorm:"embedded"`
	RelID             uint
	UserItemID        string
	UserServerID      string
	UserConfigKey     string
	UserSnapshotID    uint
	UserGeneration    int64
	CurrentSnapshotID uint
	CurrentGeneration int64
	OwnerDeleted      bool
	LiveSnapshotID    uint
	LiveGeneration    int64
	LiveServerID      string
}

func embyCheckDirectoryRetainers(ctx context.Context, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget) error {
	input := plan.Input
	// 防重叠同步目录撞车与跨本地目录引用（0 次云盘请求，纯本地 SQL）：
	// 若该远端子树下存在未纳入本次计划的受管视频，且其隶属其他 SyncPath 任务，或其本地 STRM 路径落在待删本地目录之外，
	// 则降级为按文件删除（绝不误伤同 SyncPath 同目录下的花絮/特典视频）。
	if target.Directory != nil && target.Directory.Root.SyncPathID != 0 {
		coveredSyncIDs := make([]uint, 0, len(target.CoveredKeys))
		for _, key := range target.CoveredKeys {
			for _, member := range plan.Targets {
				if member.Key == key && member.File.SyncFileID != 0 {
					coveredSyncIDs = append(coveredSyncIDs, member.File.SyncFileID)
				}
			}
		}
		type subtreeVideo struct {
			ID            uint
			SyncPathId    uint
			LocalFilePath string
		}
		var lastVideoID uint
		targetLocal := target.Directory.LocalPath
		checkLocal := filepath.IsAbs(targetLocal)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			q := embyDirectorySubtreeQuery(db.Db.WithContext(ctx).Table("sync_files AS f"), *target.Directory).
				Where("f.is_video = ? AND f.id > ?", true, lastVideoID)
			if len(coveredSyncIDs) > 0 {
				q = q.Where("f.id NOT IN ?", coveredSyncIDs)
			}
			var batch []subtreeVideo
			if err := q.Select("f.id, f.sync_path_id, f.local_file_path").Order("f.id ASC").Limit(EmbyDirectoryLedgerPageSize).Scan(&batch).Error; err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			for _, row := range batch {
				if row.SyncPathId != target.Directory.Root.SyncPathID {
					return errors.New("媒体目录包含其他同步目录任务的视频，降级为按文件删除")
				}
				if checkLocal && row.LocalFilePath != "" && filepath.IsAbs(row.LocalFilePath) && !models.EmbyPathWithin(targetLocal, row.LocalFilePath) {
					return errors.New("媒体目录包含本地路径位于目录外的受管视频，降级为按文件删除")
				}
			}
			lastVideoID = batch[len(batch)-1].ID
			if len(batch) < EmbyDirectoryLedgerPageSize {
				break
			}
		}
	}
	var pendingKeys []string
	seenPending := map[string]struct{}{}
	var lastRelID uint
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var users []embyDirectoryUser
		query := db.Db.WithContext(ctx).Table("sync_files AS f").
			Select("f.*, r.id AS rel_id, e.item_id AS user_item_id, e.server_id AS user_server_id, e.server_config_key AS user_config_key, r.snapshot_id AS user_snapshot_id, e.generation AS user_generation, s.evidence_id AS current_snapshot_id, s.generation AS current_generation, s.deleted AS owner_deleted, i.snapshot_id AS live_snapshot_id, i.generation AS live_generation, i.server_id AS live_server_id").
			Joins("JOIN media_server_item_sync_files AS r ON r.sync_file_id = f.id").
			Where("r.media_server_type = ? AND r.id > ?", input.MediaServerType, lastRelID).
			Joins("LEFT JOIN media_server_items AS i ON i.item_id = r.item_id AND i.media_server_type = r.media_server_type").
			Joins("LEFT JOIN media_server_item_evidences AS e ON e.id = r.snapshot_id AND e.media_server_type = r.media_server_type").
			Joins("LEFT JOIN media_server_item_states AS s ON s.server_id = e.server_id AND s.item_id = e.item_id AND s.media_server_type = e.media_server_type").
			Order("r.id ASC").
			Limit(EmbyDirectoryLedgerPageSize)
		if err := embyDirectorySubtreeQuery(query, *target.Directory).Scan(&users).Error; err != nil {
			return err
		}
		if len(users) == 0 {
			break
		}
		for _, user := range users {
			ref := models.EmbyDeletionOwnerRef{ItemID: user.UserItemID, SnapshotID: user.UserSnapshotID, Generation: user.UserGeneration}
			current := user.UserServerID == input.ServerID && user.UserConfigKey == input.ServerConfigKey && user.UserSnapshotID != 0 && user.CurrentSnapshotID == user.UserSnapshotID && user.CurrentGeneration == user.UserGeneration &&
				(user.LiveSnapshotID == 0 || user.LiveSnapshotID == user.UserSnapshotID && user.LiveGeneration == user.UserGeneration && user.LiveServerID == input.ServerID)
			if current && slices.Contains(target.Owners, ref) {
				continue
			}
			// 仅被标记删除的同代际旧关联可以借用持久结果；新的使用者始终保留。
			if !current || !user.OwnerDeleted {
				return errors.New("媒体目录仍被其他媒体条目使用")
			}
			file := embyFrozenFileFromSyncFile(user.SyncFile, target.File.AccountIdentity, "")
			key := EmbyDeletionFileKey(file)
			if _, exists := seenPending[key]; !exists {
				seenPending[key] = struct{}{}
				pendingKeys = append(pendingKeys, key)
			}
		}
		lastRelID = users[len(users)-1].RelID
		if len(users) < EmbyDirectoryLedgerPageSize {
			break
		}
	}
	if len(pendingKeys) == 0 {
		return nil
	}
	var successes []string
	for start := 0; start < len(pendingKeys); start += EmbyDirectoryLedgerPageSize {
		var batch []string
		end := min(start+EmbyDirectoryLedgerPageSize, len(pendingKeys))
		if err := db.Db.WithContext(ctx).Model(&models.EmbyWebhookTarget{}).
			Where("webhook_record_id IN (?)", db.Db.Model(&models.EmbyWebhookRecord{}).Select("id").Where("media_server_type = ?", input.MediaServerType)).
			Where("server_id = ? AND server_config_key = ? AND target_key IN ? AND outcome IN ?", input.ServerID, input.ServerConfigKey, pendingKeys[start:end], []models.EmbyDeletionOutcome{models.EmbyDeletionDeleted, models.EmbyDeletionAlreadyAbsent}).
			Distinct("target_key").Pluck("target_key", &batch).Error; err != nil {
			return err
		}
		successes = append(successes, batch...)
	}
	for _, key := range pendingKeys {
		if !slices.Contains(successes, key) {
			return errors.New("媒体目录中的其他成员尚未确认删除")
		}
	}
	return nil
}

// ExecuteEmbyDeletionDirectory 在稳定原目录上执行一次递归请求，并只确认原目录 ID。
// CoveredKeys 由持久调用方关联到本操作，不代表逐个查证历史文件在任何位置都不存在。
func ExecuteEmbyDeletionDirectory(ctx context.Context, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget, provider EmbyDeleteProvider, verify EmbyDeletionVerifier, beforeSend func() error) models.EmbyDeletionResult {
	result := models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionUnresolved}
	fail := func(outcome models.EmbyDeletionOutcome, err error) models.EmbyDeletionResult {
		result.Outcome, result.Reason = outcome, models.RedactEmbySnapshotError(err.Error())
		return result
	}
	directoryProvider, supported := provider.(EmbyDeleteDirectoryProvider)
	if !supported || !directoryProvider.SupportsDirectoryDelete() || verify == nil || beforeSend == nil || target.Directory == nil {
		return fail(models.EmbyDeletionUnresolved, ErrEmbyDeleteUnverified)
	}
	if !slices.ContainsFunc(plan.Targets, func(known models.EmbyDeletionTarget) bool { return models.EmbyJSON(known) == models.EmbyJSON(target) }) {
		return fail(models.EmbyDeletionUnresolved, ErrEmbyIdentityAmbiguous)
	}
	release, err := acquireEmbyDeletionScope(ctx, EmbyDeletionScopesForTargets([]models.EmbyDeletionTarget{target})...)
	if err != nil {
		return fail(models.EmbyDeletionFailed, err)
	}
	defer release()
	if err := validateEmbyDirectoryTarget(ctx, plan, target); err != nil {
		return fail(models.EmbyDeletionUnresolved, err)
	}
	if err := registerEmbyDeletionTargets(ctx, plan, []models.EmbyDeletionTarget{target}); err != nil {
		return fail(models.EmbyDeletionUnresolved, err)
	}
	current, preparedAt, err := embyPrepareDirectory(ctx, *target.Directory, provider)
	absent := errors.Is(err, ErrEmbyRemoteFileAbsent)
	if err != nil && !absent {
		if errors.Is(err, ErrEmbyIdentityAmbiguous) || errors.Is(err, ErrEmbyDeleteUnverified) {
			return fail(models.EmbyDeletionUnresolved, err)
		}
		return fail(models.EmbyDeletionFailed, err)
	}
	verificationTarget := target
	if absent {
		// 原目录已明确缺失时只核验原条目／STRM 等保护，不要求读取不存在的目录。
		verificationTarget.Directory = nil
	}
	if err := verify(ctx, plan.Input, verificationTarget); err != nil {
		return fail(models.EmbyDeletionUnresolved, err)
	}
	if absent {
		result.Outcome, result.Reason = models.EmbyDeletionAlreadyAbsent, "original_directory_id_absent"
		return result
	}
	if !embyDirectoryIdentityMatches(*target.Directory, current) {
		return fail(models.EmbyDeletionUnresolved, errors.New("原媒体目录身份或位置已变化"))
	}
	attemptRegistered := false
	ok, err := directoryProvider.DeleteDirectory(ctx, *target.Directory, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		dbCtx, cancelDB := context.WithTimeout(ctx, embyBeforeSendDBTimeout)
		defer cancelDB()
		if err := validateEmbyDirectoryTarget(dbCtx, plan, target); err != nil {
			return err
		}
		finalCtx := context.WithValue(dbCtx, embyDeletionFinalGuardKey{}, true)
		if err := verify(finalCtx, plan.Input, target); err != nil {
			return err
		}
		// guard 可能在同一个供应商队列内执行，不能再次排入云端读取。
		if time.Since(preparedAt) > embyDeletePreflightValidity {
			return ErrEmbyDeleteTransient
		}
		if err := validateEmbyDeletionBarrier(dbCtx, plan.Input, []models.EmbyDeletionTarget{target}); err != nil {
			return err
		}
		embyForgetDirectoryRead(ctx, *target.Directory)
		if err := beforeSend(); err != nil {
			return err
		}
		attemptRegistered = true
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrEmbyDeletionReappeared) || (!attemptRegistered && !errors.Is(err, ErrEmbyDeleteTransient) && (errors.Is(err, ErrEmbyDeleteUnverified) || errors.Is(err, ErrEmbyIdentityAmbiguous) || errors.Is(err, ErrEmbySnapshotStale) || errors.Is(err, ErrEmbyDeleteDisabled))) {
			return fail(models.EmbyDeletionUnresolved, err)
		}
		if !attemptRegistered {
			return fail(models.EmbyDeletionFailed, err)
		}
		// 请求超时或错误时兜底核查 1 次原目录是否实际已删除，避免无谓重试。
		if _, statErr := directoryProvider.StatDirectory(ctx, *target.Directory); errors.Is(statErr, ErrEmbyRemoteFileAbsent) {
			result.Outcome, result.Reason = models.EmbyDeletionDeleted, "confirmed_directory_operation"
			return result
		}
		return fail(models.EmbyDeletionFailed, err)
	}
	if !ok {
		if attemptRegistered {
			if _, statErr := directoryProvider.StatDirectory(ctx, *target.Directory); errors.Is(statErr, ErrEmbyRemoteFileAbsent) {
				result.Outcome, result.Reason = models.EmbyDeletionDeleted, "confirmed_directory_operation"
				return result
			}
		}
		return fail(models.EmbyDeletionFailed, errors.New("网盘未确认媒体目录删除成功"))
	}
	result.Outcome, result.Reason = models.EmbyDeletionDeleted, "confirmed_directory_operation"
	return result
}

func embyDirectoryIdentityMatches(scope models.EmbyDirectoryScope, remote models.EmbyRemoteFile) bool {
	return remote.IsDir && remote.FileID == scope.Root.FileID && remote.ParentID == scope.Root.ParentID && remote.FileName == scope.Root.FileName && models.EmbyRemoteDirectoriesMatch(scope.Root.SourceType, remote.Path, scope.Root.Path)
}

// ValidateEmbyDirectoryTarget 供持久执行层在恢复前复核原授权与当前保留成员。
func ValidateEmbyDirectoryTarget(ctx context.Context, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget) error {
	if target.Directory == nil {
		return fmt.Errorf("缺少媒体目录身份: %w", ErrEmbyDeleteUnverified)
	}
	return validateEmbyDirectoryTarget(ctx, plan, target)
}

// AddEmbyScopedMetadataTargets 加入独立证明归属的季级元数据，不靠文件名扩权。
func AddEmbyScopedMetadataTargets(plan *models.EmbyDeletionPlan) {
	if plan == nil || !plan.Input.CleanupPolicy.AllowsJointBatch() {
		return
	}
	for _, scoped := range plan.Input.ScopedFiles {
		if !embyScopedFileAuthorized(plan.Input, scoped) || scoped.File.Reason != "" {
			continue
		}
		key := EmbyDeletionFileKey(scoped.File)
		if slices.ContainsFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Key == key }) {
			continue
		}
		target := models.EmbyDeletionTarget{Key: key, Kind: "scoped_metadata", File: scoped.File}
		for _, owner := range plan.Input.Owners {
			metadata, err := DecodeEmbyMetadata(owner.Evidence.SidecarsJSON)
			if err != nil || !slices.Contains(metadata.ScopedFiles, scoped) {
				continue
			}
			if slices.ContainsFunc(metadata.DirectoryScopes, func(scope models.EmbyDirectoryScope) bool {
				return scope.MediaType == scoped.ScopeType && scope.ItemID == scoped.ScopeItemID && EmbyDirectoryScopeKey(scope) == scoped.ScopeDirectoryKey
			}) {
				target.Owners = append(target.Owners, embyOwnerRef(owner))
			}
		}
		if len(target.Owners) != 0 {
			plan.Targets = append(plan.Targets, target)
		}
	}
}

// 其余账号、当前账本、根与物理共享校验由 validateEmbyDeletionTarget 统一执行。
func validateEmbyScopedDeletionTarget(ctx context.Context, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget) error {
	if !plan.Input.CleanupPolicy.AllowsJointBatch() || target.Kind != "scoped_metadata" || len(target.Owners) == 0 {
		return ErrEmbyDeleteUnverified
	}
	matching := false
	var seasonIDs []string
	for _, scoped := range plan.Input.ScopedFiles {
		if scoped.File != target.File || !embyScopedFileAuthorized(plan.Input, scoped) {
			continue
		}
		matching = true
		if !slices.Contains(seasonIDs, scoped.ScopeItemID) {
			seasonIDs = append(seasonIDs, scoped.ScopeItemID)
		}
		for _, ref := range target.Owners {
			found := false
			for _, owner := range plan.Input.Owners {
				if embyOwnerRef(owner) != ref || owner.Item.SeasonId != scoped.ScopeItemID {
					continue
				}
				metadata, err := DecodeEmbyMetadata(owner.Evidence.SidecarsJSON)
				if err != nil {
					return err
				}
				if slices.Contains(metadata.ScopedFiles, scoped) && slices.ContainsFunc(metadata.DirectoryScopes, func(scope models.EmbyDirectoryScope) bool {
					return scope.MediaType == scoped.ScopeType && scope.ItemID == scoped.ScopeItemID && EmbyDirectoryScopeKey(scope) == scoped.ScopeDirectoryKey
				}) {
					found = true
				}
			}
			if !found {
				return ErrEmbyIdentityAmbiguous
			}
		}
	}
	if !matching {
		return ErrEmbyIdentityAmbiguous
	}
	var users []models.EmbyMediaItem
	if err := db.Db.WithContext(ctx).Where("media_server_type = ? AND server_id = ? AND season_id IN ?", plan.Input.MediaServerType, plan.Input.ServerID, seasonIDs).Find(&users).Error; err != nil {
		return err
	}
	for _, user := range users {
		if !slices.Contains(target.Owners, models.EmbyDeletionOwnerRef{ItemID: user.ItemId, SnapshotID: user.SnapshotID, Generation: user.Generation}) {
			return errors.New("本季元数据仍被保留成员使用")
		}
	}
	return nil
}

func embyScopedFileAuthorized(input models.EmbyDeletionInput, scoped models.EmbyScopedFile) bool {
	if scoped.ScopeType != "Season" {
		return false
	}
	if input.ItemType == "Season" {
		return scoped.ScopeItemID == input.ItemID
	}
	if input.ItemType != "Series" {
		return false
	}
	return slices.ContainsFunc(input.Owners, func(owner models.EmbyDeletionOwner) bool {
		return owner.Item.SeriesId == input.ItemID && owner.Item.SeasonId == scoped.ScopeItemID
	})
}

type embyDirectoryChecksKey struct{}

type embyDirectoryRead struct {
	file models.EmbyRemoteFile
	err  error
	at   time.Time
}

type embyDirectoryChecks struct {
	mu                sync.Mutex
	active            bool
	reads             map[string]embyDirectoryRead
	listings          map[embyDeletionListingKey]embyDeletionListing
	stats             map[embyDeletionStatKey]embyDeletionStat
	statReads         map[embyDeletionStatKey]*embyDeletionPendingRead
	listReads         map[embyDeletionListingKey]*embyDeletionPendingRead
	done              chan struct{}
	statInvalidatedAt time.Time
	listingGeneration uint64
}

// BeginEmbyDirectoryChecks 创建单次执行期的目录核验与清单/详情共享缓存上下文。
// 仅一次已持有 syncscope 的执行可复用；释放范围立即使所有云端边界读取失效。
func BeginEmbyDirectoryChecks(ctx context.Context) (context.Context, func()) {
	return beginEmbyDirectoryChecks(ctx)
}

// 仅一次已持有 syncscope 的执行可复用；释放范围立即使所有云端边界读取失效。
func beginEmbyDirectoryChecks(ctx context.Context) (context.Context, func()) {
	checks := &embyDirectoryChecks{
		active: true, reads: map[string]embyDirectoryRead{}, listings: map[embyDeletionListingKey]embyDeletionListing{},
		statReads: map[embyDeletionStatKey]*embyDeletionPendingRead{}, listReads: map[embyDeletionListingKey]*embyDeletionPendingRead{},
		done: make(chan struct{}), statInvalidatedAt: time.Now(),
	}
	return context.WithValue(ctx, embyDirectoryChecksKey{}, checks), func() {
		checks.mu.Lock()
		defer checks.mu.Unlock()
		if checks.active {
			checks.active = false
			close(checks.done)
		}
		clear(checks.reads)
		clear(checks.listings)
		clear(checks.stats)
	}
}

func embyDirectoryCachedRead(ctx context.Context, key string, read func() (models.EmbyRemoteFile, error)) (models.EmbyRemoteFile, time.Time, error) {
	checks, _ := ctx.Value(embyDirectoryChecksKey{}).(*embyDirectoryChecks)
	if checks != nil {
		checks.mu.Lock()
		cached, exists := checks.reads[key]
		active := checks.active
		checks.mu.Unlock()
		if !active {
			return models.EmbyRemoteFile{}, time.Time{}, ErrEmbyDeleteUnverified
		}
		if exists && time.Since(cached.at) < embyDeletePreflightValidity {
			return cached.file, cached.at, cached.err
		}
	}
	at := time.Now()
	file, err := read()
	if checks != nil && (err == nil || errors.Is(err, ErrEmbyRemoteFileAbsent)) {
		checks.mu.Lock()
		if checks.active {
			checks.reads[key] = embyDirectoryRead{file: file, err: err, at: at}
		}
		checks.mu.Unlock()
	}
	return file, at, err
}

func embyPrepareDirectory(ctx context.Context, scope models.EmbyDirectoryScope, provider EmbyDeleteProvider) (models.EmbyRemoteFile, time.Time, error) {
	directory, supported := provider.(EmbyDeleteDirectoryProvider)
	if !supported {
		return models.EmbyRemoteFile{}, time.Time{}, ErrEmbyDeleteUnsupported
	}
	remote, at, err := embyDirectoryCachedRead(ctx, "root:"+EmbyDirectoryScopeKey(scope), func() (models.EmbyRemoteFile, error) { return directory.StatDirectory(ctx, scope) })
	if err != nil {
		return remote, at, err
	}
	if !embyDirectoryIdentityMatches(scope, remote) {
		return remote, at, ErrEmbyIdentityAmbiguous
	}
	return remote, at, nil
}

func embyForgetDirectoryRead(ctx context.Context, scope models.EmbyDirectoryScope) {
	if checks, _ := ctx.Value(embyDirectoryChecksKey{}).(*embyDirectoryChecks); checks != nil {
		checks.mu.Lock()
		defer checks.mu.Unlock()
		delete(checks.reads, "root:"+EmbyDirectoryScopeKey(scope))
	}
}
