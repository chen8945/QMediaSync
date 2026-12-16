package syncstrm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// --- 内部解析、校验、幂等哈希与脱敏汇总辅助函数 ---

func isSupportedWebhookSourceType(sourceType models.SourceType) bool {
	switch sourceType {
	case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList, models.SourceTypeLocal:
		return true
	default:
		return false
	}
}

func parseWebhookFileAction(raw string) (models.StrmGenerationTaskType, string, error) {
	action := strings.ToLower(strings.TrimSpace(raw))
	switch action {
	case "", WebhookFileActionUpsert:
		return models.StrmGenerationTaskTypeFile, WebhookFileActionUpsert, nil
	case WebhookFileActionDelete:
		return models.StrmGenerationTaskTypeFileDelete, WebhookFileActionDelete, nil
	default:
		return "", "", validation.New("action", "action 仅支持 upsert 或 delete")
	}
}

type resolvedWebhookTarget struct {
	syncPathID uint
	ruleID     uint
	accountID  uint
	sourceType models.SourceType
	remoteRoot string
}

func (t resolvedWebhookTarget) ruleIDValue() uint { return t.ruleID }
func (t resolvedWebhookTarget) ruleIDPtr() *uint {
	if t.ruleID == 0 {
		return nil
	}
	v := t.ruleID
	return &v
}

func resolveWebhookFileTarget(ctx context.Context, req WebhookFileRequest) (resolvedWebhookTarget, error) {
	if req.SyncPathID > 0 {
		sp, err := loadAndVerifyWebhookSyncPath(ctx, req.SyncPathID, req.SourceType, req.AccountID)
		if err != nil {
			return resolvedWebhookTarget{}, err
		}
		var ruleID uint
		if req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0 {
			rule, err := models.GetDirectoryUploadRuleById(*req.DirectoryUploadRuleID)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return resolvedWebhookTarget{}, validation.New("directory_upload_rule_id", "directory_upload_rule_id 不存在")
				}
				return resolvedWebhookTarget{}, err
			}
			if rule.SyncPathIDValue() != sp.ID {
				return resolvedWebhookTarget{}, validation.New("directory_upload_rule_id", "directory_upload_rule_id 与 sync_path_id 指向的同步目录不一致")
			}
			ruleID = rule.ID
		}
		return resolvedWebhookTarget{
			syncPathID: sp.ID,
			ruleID:     ruleID,
			accountID:  sp.AccountId,
			sourceType: sp.SourceType,
			remoteRoot: sp.RemotePath,
		}, nil
	}
	if req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0 {
		rule, err := models.GetDirectoryUploadRuleById(*req.DirectoryUploadRuleID)
		if err != nil {
			return resolvedWebhookTarget{}, err
		}
		if rule.SyncPathIDValue() > 0 {
			sp, err := loadAndVerifyWebhookSyncPath(ctx, rule.SyncPathIDValue(), req.SourceType, req.AccountID)
			if err != nil {
				return resolvedWebhookTarget{}, err
			}
			return resolvedWebhookTarget{
				syncPathID: sp.ID,
				ruleID:     rule.ID,
				accountID:  sp.AccountId,
				sourceType: sp.SourceType,
				remoteRoot: sp.RemotePath,
			}, nil
		}
		if req.SourceType != "" && rule.SourceType != "" && rule.SourceType != req.SourceType {
			return resolvedWebhookTarget{}, validation.New("source_type", "source_type 与 directory_upload_rule_id 指向的目录监控规则来源不一致")
		}
		if req.AccountID > 0 && rule.AccountId > 0 && rule.AccountId != req.AccountID {
			return resolvedWebhookTarget{}, validation.New("account_id", "account_id 与 directory_upload_rule_id 指向的目录监控规则账号不一致")
		}
		sourceType := rule.SourceType
		if sourceType == "" {
			sourceType = req.SourceType
		}
		if sourceType == "" {
			sourceType = models.SourceType115
		}
		if !isSupportedWebhookSourceType(sourceType) {
			return resolvedWebhookTarget{}, validation.New("directory_upload_rule_id", fmt.Sprintf("目录监控规则来源 %s 不支持 STRM Webhook", sourceType))
		}
		accountID := rule.AccountId
		if accountID == 0 {
			accountID = req.AccountID
		}
		return resolvedWebhookTarget{
			syncPathID: 0,
			ruleID:     rule.ID,
			accountID:  accountID,
			sourceType: sourceType,
			remoteRoot: rule.RemoteRootPath,
		}, nil
	}
	if !webhookItemHasAutoMatchPath(req.WebhookFileItem) {
		return resolvedWebhookTarget{}, validation.New("remote_path", "sync_path_id 为空时必须提供 remote_path 或 path + file_name")
	}
	candidates, err := loadCandidateWebhookSyncPaths(ctx, req.SourceType, req.AccountID)
	if err != nil {
		return resolvedWebhookTarget{}, err
	}
	sp, err := matchWebhookSyncPathForItemInMemory(candidates, req.WebhookFileItem)
	if err != nil {
		return resolvedWebhookTarget{}, err
	}
	return resolvedWebhookTarget{
		syncPathID: sp.ID,
		accountID:  sp.AccountId,
		sourceType: sp.SourceType,
		remoteRoot: sp.RemotePath,
	}, nil
}

func resolveWebhookBatchSyncPath(ctx context.Context, req WebhookFileBatchRequest) (*models.SyncPath, error) {
	if req.SyncPathID > 0 {
		return loadAndVerifyWebhookSyncPath(ctx, req.SyncPathID, req.SourceType, req.AccountID)
	}
	candidates, err := loadCandidateWebhookSyncPaths(ctx, req.SourceType, req.AccountID)
	if err != nil {
		return nil, err
	}
	var matched *models.SyncPath
	for i, item := range req.Items {
		if !webhookItemHasAutoMatchPath(item) {
			return nil, validation.New(fmt.Sprintf("items[%d]", i), "sync_path_id 为空时每个条目必须提供 remote_path 或 path + file_name")
		}
		sp, err := matchWebhookSyncPathForItemInMemory(candidates, item)
		if err != nil {
			return nil, err
		}
		if matched == nil {
			matched = sp
			continue
		}
		if matched.ID != sp.ID {
			return nil, validation.New("sync_path_id", "批量条目匹配到多个同步目录，请拆分请求或显式提供 sync_path_id")
		}
	}
	if matched == nil {
		return nil, validation.New("items", "items 不能为空")
	}
	return matched, nil
}

func resolveWebhookDirectorySyncPath(ctx context.Context, req WebhookDirectoryRequest, rawDirPath string) (*models.SyncPath, error) {
	if req.SyncPathID > 0 {
		return loadAndVerifyWebhookSyncPath(ctx, req.SyncPathID, req.SourceType, req.AccountID)
	}
	if rawDirPath == "" {
		return nil, validation.New("directory_path", "sync_path_id 为空时目录请求必须提供 directory_path 或 remote_path")
	}
	candidates, err := loadCandidateWebhookSyncPaths(ctx, req.SourceType, req.AccountID)
	if err != nil {
		return nil, err
	}
	return matchWebhookSyncPathInMemory(candidates, rawDirPath)
}

func loadAndVerifyWebhookSyncPath(ctx context.Context, syncPathID uint, sourceType models.SourceType, accountID uint) (*models.SyncPath, error) {
	sp, err := models.GetSyncPathByID(ctx, syncPathID)
	if err != nil {
		return nil, err
	}
	if !isSupportedWebhookSourceType(sp.SourceType) {
		return nil, validation.New("sync_path_id", fmt.Sprintf("同步目录来源 %s 不支持 STRM Webhook", sp.SourceType))
	}
	if sourceType != "" && sp.SourceType != sourceType {
		return nil, validation.New("source_type", "source_type 与 sync_path_id 指向的同步目录来源不一致")
	}
	if accountID > 0 && sp.AccountId != accountID {
		return nil, validation.New("account_id", "account_id 与 sync_path_id 指向的同步目录账号不一致")
	}
	return sp, nil
}

func loadCandidateWebhookSyncPaths(ctx context.Context, sourceType models.SourceType, accountID uint) ([]models.SyncPath, error) {
	q := db.Db.WithContext(ctx).Model(&models.SyncPath{}).
		Where("source_type IN ?", []models.SourceType{
			models.SourceType115,
			models.SourceTypeBaiduPan,
			models.SourceTypeOpenList,
			models.SourceTypeLocal,
		})
	if sourceType != "" {
		q = q.Where("source_type = ?", sourceType)
	}
	if accountID > 0 {
		q = q.Where("account_id = ?", accountID)
	}
	var syncPaths []models.SyncPath
	if err := q.Order("id ASC").Find(&syncPaths).Error; err != nil {
		return nil, fmt.Errorf("查询同步目录失败：%w", err)
	}
	return syncPaths, nil
}

func matchWebhookSyncPathInMemory(syncPaths []models.SyncPath, remotePath string) (*models.SyncPath, error) {
	if remotePath == "" {
		return nil, validation.New("remote_path", "远端路径为空，无法自动匹配同步目录")
	}
	return matchWebhookSyncPathByResolver(syncPaths, func(models.SourceType) string {
		return remotePath
	})
}

func matchWebhookSyncPathForItemInMemory(syncPaths []models.SyncPath, item WebhookFileItem) (*models.SyncPath, error) {
	if !webhookItemHasAutoMatchPath(item) {
		return nil, validation.New("remote_path", "远端路径为空，无法自动匹配同步目录")
	}
	return matchWebhookSyncPathByResolver(syncPaths, func(sourceType models.SourceType) string {
		return webhookItemDirOrFullPath(sourceType, item)
	})
}

func matchWebhookSyncPathByResolver(syncPaths []models.SyncPath, candidatePathFor func(models.SourceType) string) (*models.SyncPath, error) {
	var matched *models.SyncPath
	matchedBaseLen := -1
	ambiguous := false
	for i := range syncPaths {
		sp := &syncPaths[i]
		candidatePath := candidatePathFor(sp.SourceType)
		if candidatePath == "" {
			continue
		}
		if !RemotePathWithinForSource(sp.SourceType, candidatePath, sp.RemotePath) {
			continue
		}
		normBase := NormalizeRemotePathForSource(sp.SourceType, sp.RemotePath)
		baseLen := len(normBase)
		if baseLen > matchedBaseLen {
			matched = sp
			matchedBaseLen = baseLen
			ambiguous = false
			continue
		}
		if baseLen == matchedBaseLen {
			ambiguous = true
		}
	}
	if matched == nil {
		return nil, validation.New("remote_path", "远端路径未匹配到同步目录，请显式提供 sync_path_id")
	}
	if ambiguous {
		return nil, validation.New("sync_path_id", "远端路径匹配到多个同步目录，请显式提供 sync_path_id 或补充 source_type/account_id")
	}
	matched.ParseVideoAndMetaExt()
	return matched, nil
}

func webhookItemHasAutoMatchPath(item WebhookFileItem) bool {
	return item.RemotePath != "" || (item.Path != "" && item.FileName != "")
}

func webhookItemDirOrFullPath(sourceType models.SourceType, item WebhookFileItem) string {
	if item.RemotePath != "" {
		dir, _ := SplitRemotePath(sourceType, item.RemotePath)
		if dir != "" {
			return dir
		}
		return item.RemotePath
	}
	if item.Path != "" && item.FileName != "" {
		return item.Path
	}
	return ""
}

type preparedBatchItem struct {
	index        int
	action       string
	taskType     models.StrmGenerationTaskType
	item         WebhookFileItem
	canonicalKey string
	fileHash     string
}

func validateWebhookFileName(sourceType models.SourceType, fileName string) error {
	if fileName == "" || fileName == "." || fileName == ".." || strings.ContainsRune(fileName, 0) {
		return validation.New("file_name", "file_name 无效")
	}
	if strings.ContainsAny(fileName, "/\\") {
		return validation.New("file_name", "file_name 不允许包含路径分隔符")
	}
	if sourceType == models.SourceType115 {
		if !valid115FileName(fileName) {
			return validation.New("file_name", "file_name 无效")
		}
		return nil
	}
	if strings.TrimSpace(fileName) == "" {
		return validation.New("file_name", "file_name 不能为空白字符")
	}
	return nil
}

// prepareWebhookFileItem 规范化单条文件项，严格保留 115 文件名/路径首尾空格并校验同步根目录边界。
func prepareWebhookFileItem(sourceType models.SourceType, remoteRoot string, action string, raw WebhookFileItem) (WebhookFileItem, error) {
	item := raw
	item.Action = action
	item.FileID = strings.TrimSpace(item.FileID)
	item.PickCode = strings.TrimSpace(item.PickCode)
	item.ParentID = strings.TrimSpace(item.ParentID)
	item.Sha1 = strings.TrimSpace(item.Sha1)
	item.LocalPath = strings.TrimSpace(item.LocalPath)
	if item.FileSize < 0 {
		return WebhookFileItem{}, validation.New("file_size", "file_size 不能为负数")
	}
	if item.Mtime < 0 {
		return WebhookFileItem{}, validation.New("mtime", "mtime 不能为负数")
	}

	if item.RemotePath != "" {
		dir, name := SplitRemotePath(sourceType, item.RemotePath)
		if item.Path == "" {
			item.Path = dir
		}
		if item.FileName == "" {
			item.FileName = name
		}
	}
	if sourceType != models.SourceType115 && (item.Path == "" || item.FileName == "") && item.FileID != "" {
		// 路径型来源（baidupan / openlist / local）允许以 file_id 传入完整路径。
		dir, name := SplitRemotePath(sourceType, item.FileID)
		if item.Path == "" && dir != "" {
			item.Path = dir
		}
		if item.FileName == "" && name != "" {
			item.FileName = name
		}
	}
	if item.Path != "" {
		item.Path = NormalizeRemotePathForSource(sourceType, item.Path)
	}

	hasPathName := item.Path != "" && item.FileName != ""
	if item.FileID == "" && !hasPathName {
		if item.PickCode != "" {
			return WebhookFileItem{}, validation.New("remote_path", "仅提供 pick_code 无法定位文件，请提供 remote_path、path + file_name 或 file_id")
		}
		if item.RemotePath != "" || item.Path != "" {
			return WebhookFileItem{}, validation.New("file_name", "file_name 不能为空")
		}
		return WebhookFileItem{}, validation.New("remote_path", "remote_path、path + file_name 或 file_id 至少需要提供一组")
	}

	// 在 RemotePath 与非 115 FileID 全部拆分后再校验 file_name，防止路径穿越、分隔符与空白名绕过。
	if item.FileName != "" || item.Path != "" || item.RemotePath != "" || sourceType != models.SourceType115 {
		if err := validateWebhookFileName(sourceType, item.FileName); err != nil {
			return WebhookFileItem{}, err
		}
	}
	if sourceType != models.SourceType115 && item.Path == "" {
		return WebhookFileItem{}, validation.New("remote_path", "远端路径无效")
	}

	if item.Path != "" && remoteRoot != "" {
		if !RemotePathWithinForSource(sourceType, item.Path, remoteRoot) {
			return WebhookFileItem{}, validation.New("remote_path", "远端路径不在同步远端目录下")
		}
		if item.FileName != "" {
			joinedRemote := JoinRemotePath(sourceType, item.Path, item.FileName)
			if !RemotePathWithinForSource(sourceType, joinedRemote, remoteRoot) {
				return WebhookFileItem{}, validation.New("remote_path", "远端路径不在同步远端目录下")
			}
		}
	}
	return item, nil
}

func canonicalWebhookItemKey(sourceType models.SourceType, action string, item WebhookFileItem) string {
	normPath := ""
	if item.Path != "" {
		normPath = NormalizeRemotePathForSource(sourceType, item.Path)
	}
	return models.BuildStrmRequestHash("webhook:item", action, item.FileID, item.PickCode, normPath, item.FileName)
}

func encodeWebhookBatchSnapshot(contentHash string, taskIDByKey map[string]uint) (string, error) {
	encoded, err := json.Marshal(webhookBatchIdempotencySnapshot{
		Version:     webhookBatchSnapshotVersion,
		ContentHash: contentHash,
		TaskIDByKey: taskIDByKey,
	})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func parseWebhookBatchSnapshot(raw string) (*webhookBatchIdempotencySnapshot, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var snap webhookBatchIdempotencySnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, false
	}
	if snap.Version != webhookBatchSnapshotVersion || snap.ContentHash == "" || len(snap.TaskIDByKey) == 0 {
		return nil, false
	}
	return &snap, true
}

func replayWebhookBatchFromSnapshot(
	snap *webhookBatchIdempotencySnapshot,
	batchContentHash string,
	prepared []preparedBatchItem,
	results []WebhookItemResult,
) error {
	if snap == nil || snap.ContentHash != batchContentHash {
		return ErrIdempotencyKeyConflict
	}
	for _, p := range prepared {
		if snap.TaskIDByKey[p.canonicalKey] == 0 {
			return ErrIdempotencyKeyConflict
		}
	}
	for _, p := range prepared {
		results[p.index] = WebhookItemResult{
			Index:    p.index,
			Accepted: true,
			Reused:   true,
			TaskID:   snap.TaskIDByKey[p.canonicalKey],
		}
	}
	return nil
}

func replayWebhookBatchFromReceipt(
	tx *gorm.DB,
	rec *models.StrmWebhookRequest,
	sourceType models.SourceType,
	req WebhookFileBatchRequest,
	batchContentHash string,
	prepared []preparedBatchItem,
	seenKeys map[string]struct{},
	results []WebhookItemResult,
) (uint, string, error) {
	if rec == nil || rec.ContentHash != batchContentHash ||
		rec.DownloadMeta != req.DownloadMeta || rec.RefreshEmby != req.RefreshMediaServers {
		return 0, "", ErrIdempotencyKeyConflict
	}
	if snap, ok := parseWebhookBatchSnapshot(rec.SnapshotJson); ok {
		if err := replayWebhookBatchFromSnapshot(snap, batchContentHash, prepared, results); err != nil {
			return 0, "", err
		}
		return rec.ParentTaskId, rec.RequestId, nil
	}
	if rec.ParentTaskId > 0 {
		var parent models.StrmGenerationTask
		if err := tx.First(&parent, rec.ParentTaskId).Error; err != nil {
			return 0, "", err
		}
		if err := replayWebhookBatchFromParent(tx, &parent, sourceType, req, batchContentHash, prepared, seenKeys, results); err != nil {
			return 0, "", err
		}
		reqID := rec.RequestId
		if reqID == "" {
			reqID = parent.RequestId
		}
		return parent.ID, reqID, nil
	}
	return 0, "", ErrIdempotencyKeyConflict
}

func buildBatchSnapshotAndTaskIDs(
	existingSnapshot string,
	batchContentHash string,
	prepared []preparedBatchItem,
	results []WebhookItemResult,
) (string, []uint, error) {
	seenIDs := make(map[uint]struct{}, len(prepared))
	taskIDs := make([]uint, 0, len(prepared))
	taskIDByKey := make(map[string]uint, len(prepared))
	for _, p := range prepared {
		tid := results[p.index].TaskID
		if tid == 0 {
			continue
		}
		taskIDByKey[p.canonicalKey] = tid
		if _, ok := seenIDs[tid]; !ok {
			seenIDs[tid] = struct{}{}
			taskIDs = append(taskIDs, tid)
		}
	}
	slices.Sort(taskIDs)
	if snap, ok := parseWebhookBatchSnapshot(existingSnapshot); ok && snap.ContentHash == batchContentHash {
		return existingSnapshot, taskIDs, nil
	}
	encoded, err := encodeWebhookBatchSnapshot(batchContentHash, taskIDByKey)
	if err != nil {
		return "", nil, fmt.Errorf("编码批量 STRM 幂等快照失败：%w", err)
	}
	return encoded, taskIDs, nil
}

func replayWebhookBatchFromParent(
	tx *gorm.DB,
	existingParent *models.StrmGenerationTask,
	sourceType models.SourceType,
	req WebhookFileBatchRequest,
	batchContentHash string,
	prepared []preparedBatchItem,
	seenKeys map[string]struct{},
	results []WebhookItemResult,
) error {
	if existingParent.DownloadMeta != req.DownloadMeta || existingParent.RefreshEmby != req.RefreshMediaServers {
		return ErrIdempotencyKeyConflict
	}
	if snap, ok := parseWebhookBatchSnapshot(existingParent.RemotePathsStr); ok {
		return replayWebhookBatchFromSnapshot(snap, batchContentHash, prepared, results)
	}
	existingChildren, err := getWebhookChildrenWithDB(tx, existingParent.ID)
	if err != nil {
		return err
	}
	childByKey := make(map[string]models.StrmGenerationTask, len(existingChildren))
	for _, child := range existingChildren {
		k := canonicalKeyFromTask(sourceType, &child)
		if _, exists := childByKey[k]; !exists {
			childByKey[k] = child
		}
		if _, inIncoming := seenKeys[k]; !inIncoming {
			return ErrIdempotencyKeyConflict
		}
	}
	for _, p := range prepared {
		if _, ok := childByKey[p.canonicalKey]; !ok {
			return ErrIdempotencyKeyConflict
		}
	}
	for _, p := range prepared {
		child := childByKey[p.canonicalKey]
		results[p.index] = WebhookItemResult{
			Index:    p.index,
			Accepted: true,
			Reused:   true,
			TaskID:   child.ID,
		}
	}
	return nil
}

func canonicalKeyFromTask(sourceType models.SourceType, task *models.StrmGenerationTask) string {
	action := WebhookFileActionUpsert
	if task.TaskType == models.StrmGenerationTaskTypeFileDelete {
		action = WebhookFileActionDelete
	}
	return canonicalWebhookItemKey(sourceType, action, WebhookFileItem{
		FileID:   task.FileId,
		PickCode: task.PickCode,
		Path:     task.Path,
		FileName: task.FileName,
	})
}

func webhookIdempotencyHash(scope string, syncPathID uint, idempotencyKey string) string {
	return models.BuildStrmRequestHash("webhook:idem", scope, fmt.Sprint(syncPathID), idempotencyKey)
}

func webhookFileIdempotencyHash(syncPathID uint, ruleID uint, idempotencyKey string) string {
	if syncPathID == 0 && ruleID > 0 {
		return models.BuildStrmRequestHash("webhook:idem", "file", fmt.Sprintf("rule:%d", ruleID), idempotencyKey)
	}
	return webhookIdempotencyHash("file", syncPathID, idempotencyKey)
}

func webhookFileContentHash(syncPathID uint, ruleID uint, taskType models.StrmGenerationTaskType, downloadMeta, refreshMedia bool, item WebhookFileItem) string {
	return models.BuildStrmRequestHash(
		"webhook:file",
		fmt.Sprint(syncPathID),
		fmt.Sprint(ruleID),
		string(taskType),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
		item.FileID,
		item.PickCode,
		item.Path,
		item.FileName,
	)
}

func webhookBatchContentHash(syncPathID uint, downloadMeta, refreshMedia bool, sortedCanonicalKeys []string) string {
	fields := make([]string, 0, 3+len(sortedCanonicalKeys))
	fields = append(fields,
		fmt.Sprint(syncPathID),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
	)
	fields = append(fields, sortedCanonicalKeys...)
	return models.BuildStrmRequestHash("webhook:batch", fields...)
}

func webhookBatchChildHash(syncPathID, parentTaskID uint, taskType models.StrmGenerationTaskType, downloadMeta, refreshMedia bool, canonicalKey string) string {
	return models.BuildStrmRequestHash(
		"webhook:batch_item",
		fmt.Sprint(syncPathID),
		fmt.Sprint(parentTaskID),
		string(taskType),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
		canonicalKey,
	)
}

func webhookDirectoryContentHash(syncPathID uint, downloadMeta, refreshMedia bool, directoryID, directoryPath string) string {
	return models.BuildStrmRequestHash(
		"webhook:directory",
		fmt.Sprint(syncPathID),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
		directoryID,
		directoryPath,
	)
}

func newWebhookChildTask(syncPath *models.SyncPath, parentID uint, requestID string, downloadMeta, refreshMedia bool, taskType models.StrmGenerationTaskType, item WebhookFileItem, requestHash string) *models.StrmGenerationTask {
	return &models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceWebhook,
		TaskType:     taskType,
		ParentTaskId: parentID,
		SyncPathId:   syncPath.ID,
		RequestId:    requestID,
		AccountId:    syncPath.AccountId,
		DownloadMeta: downloadMeta,
		RefreshEmby:  refreshMedia,
		FileId:       item.FileID,
		ParentId:     item.ParentID,
		PickCode:     item.PickCode,
		Path:         item.Path,
		FileName:     item.FileName,
		FileSize:     item.FileSize,
		Sha1:         item.Sha1,
		Mtime:        item.Mtime,
		Status:       models.StrmGenerationStatusPending,
		RequestHash:  requestHash,
	}
}

type webhookPathNamePair struct {
	path     string
	fileName string
}

func isSQLiteDB(tx *gorm.DB) bool {
	return tx != nil && tx.Dialector != nil && tx.Dialector.Name() == "sqlite"
}

func appendUniqueStrmTasksByID(dst []models.StrmGenerationTask, seen map[uint]struct{}, rows []models.StrmGenerationTask) []models.StrmGenerationTask {
	for _, row := range rows {
		if _, ok := seen[row.ID]; ok {
			continue
		}
		seen[row.ID] = struct{}{}
		dst = append(dst, row)
	}
	return dst
}

func findActiveStandaloneTasksForBatchItems(
	tx *gorm.DB,
	syncPathID uint,
	ruleID uint,
	sourceType models.SourceType,
	downloadMeta bool,
	refreshMedia bool,
	items []preparedBatchItem,
) (map[int]models.StrmGenerationTask, error) {
	matched := make(map[int]models.StrmGenerationTask)
	if tx == nil || len(items) == 0 {
		return matched, nil
	}
	taskTypeSet := make(map[models.StrmGenerationTaskType]struct{}, 2)
	taskTypes := make([]models.StrmGenerationTaskType, 0, 2)
	fileIDSet := make(map[string]struct{}, len(items))
	fileIDs := make([]string, 0, len(items))
	pairSet := make(map[webhookPathNamePair]struct{}, len(items))
	pairs := make([]webhookPathNamePair, 0, len(items))
	for _, p := range items {
		if _, ok := taskTypeSet[p.taskType]; !ok {
			taskTypeSet[p.taskType] = struct{}{}
			taskTypes = append(taskTypes, p.taskType)
		}
		if fid := strings.TrimSpace(p.item.FileID); fid != "" {
			if _, ok := fileIDSet[fid]; !ok {
				fileIDSet[fid] = struct{}{}
				fileIDs = append(fileIDs, fid)
			}
		}
		if p.item.Path != "" && p.item.FileName != "" {
			normPath := NormalizeRemotePathForSource(sourceType, p.item.Path)
			pair := webhookPathNamePair{path: normPath, fileName: p.item.FileName}
			if _, ok := pairSet[pair]; !ok {
				pairSet[pair] = struct{}{}
				pairs = append(pairs, pair)
			}
		}
	}
	if len(fileIDs) == 0 && len(pairs) == 0 {
		return matched, nil
	}

	buildBaseQuery := func(preferFileIDIndex bool) *gorm.DB {
		q := tx.Model(&models.StrmGenerationTask{})
		if preferFileIDIndex && isSQLiteDB(tx) {
			// 未执行 ANALYZE 时避免 SQLite 在等权单列索引间退化到 sync_path_id 全量扫描。
			q = q.Where("+sync_path_id = ? AND COALESCE(parent_task_id, 0) = 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, downloadMeta, refreshMedia).
				Where("+task_type IN ?", taskTypes)
		} else {
			q = q.Where("sync_path_id = ? AND COALESCE(parent_task_id, 0) = 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, downloadMeta, refreshMedia).
				Where("task_type IN ?", taskTypes)
		}
		// 使用与部分索引 idx_strm_gen_active_path_name 一致的字面量状态谓词，保证 SQLite 与 PostgreSQL 均可命中部分索引。
		q = q.Where(models.StrmGenerationActivePathPredicateSQL)
		if ruleID > 0 {
			q = q.Where("directory_upload_rule_id = ?", ruleID)
		} else {
			q = q.Where("directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0")
		}
		return q
	}

	seenIDs := make(map[uint]struct{}, len(items))
	rows := make([]models.StrmGenerationTask, 0, len(items))

	// 1. 拆分 OR：优先按 file_id 批量查活跃独立任务（走 idx_strm_generation_tasks_file_id）。
	if len(fileIDs) > 0 {
		var fileIDRows []models.StrmGenerationTask
		if err := buildBaseQuery(true).
			Where("file_id <> '' AND file_id IN ?", fileIDs).
			Find(&fileIDRows).Error; err != nil {
			return nil, err
		}
		rows = appendUniqueStrmTasksByID(rows, seenIDs, fileIDRows)
	}

	// 2. 仅对尚未由 file_id 找到无冲突匹配的条目按 (sync_path_id, path, file_name) 查部分索引。
	var remainingPairs []webhookPathNamePair
	if len(pairs) > 0 {
		if len(rows) == 0 {
			remainingPairs = pairs
		} else {
			slices.SortFunc(rows, func(a, b models.StrmGenerationTask) int {
				return cmp.Compare(a.ID, b.ID)
			})
			byFileIDFast := make(map[string][]models.StrmGenerationTask, len(rows))
			for _, row := range rows {
				if rowFileID := strings.TrimSpace(row.FileId); rowFileID != "" {
					key := string(row.TaskType) + "\x00" + rowFileID
					byFileIDFast[key] = append(byFileIDFast[key], row)
				}
			}
			remSet := make(map[webhookPathNamePair]struct{}, len(pairs))
			for _, p := range items {
				if p.item.Path == "" || p.item.FileName == "" {
					continue
				}
				matchedByFID := false
				if fid := strings.TrimSpace(p.item.FileID); fid != "" {
					for _, row := range byFileIDFast[string(p.taskType)+"\x00"+fid] {
						if !webhookTaskConflictsWithItem(sourceType, row, p.item) {
							matchedByFID = true
							break
						}
					}
				}
				if !matchedByFID {
					normPath := NormalizeRemotePathForSource(sourceType, p.item.Path)
					pair := webhookPathNamePair{path: normPath, fileName: p.item.FileName}
					if _, ok := remSet[pair]; !ok {
						remSet[pair] = struct{}{}
						remainingPairs = append(remainingPairs, pair)
					}
				}
			}
		}
	}

	if len(remainingPairs) > 0 {
		for start := 0; start < len(remainingPairs); start += MaxWebhookBatchSize {
			chunk := remainingPairs[start:min(start+MaxWebhookBatchSize, len(remainingPairs))]
			q := buildBaseQuery(false)
			if len(chunk) == 1 {
				q = q.Where("path = ? AND file_name = ?", chunk[0].path, chunk[0].fileName)
			} else {
				var expr strings.Builder
				expr.WriteString("(path, file_name) IN (VALUES ")
				args := make([]any, 0, len(chunk)*2)
				for i, pair := range chunk {
					if i > 0 {
						expr.WriteString(", ")
					}
					expr.WriteString("(CAST(? AS TEXT), CAST(? AS TEXT))")
					args = append(args, pair.path, pair.fileName)
				}
				expr.WriteByte(')')
				q = q.Where(expr.String(), args...)
			}
			var pathRows []models.StrmGenerationTask
			if err := q.Find(&pathRows).Error; err != nil {
				return nil, err
			}
			rows = appendUniqueStrmTasksByID(rows, seenIDs, pathRows)
		}
	}

	if len(rows) == 0 {
		return matched, nil
	}
	slices.SortFunc(rows, func(a, b models.StrmGenerationTask) int {
		return cmp.Compare(a.ID, b.ID)
	})

	byFileID := make(map[string][]models.StrmGenerationTask, len(rows))
	byPathName := make(map[string][]models.StrmGenerationTask, len(rows))
	for _, row := range rows {
		if rowFileID := strings.TrimSpace(row.FileId); rowFileID != "" {
			key := string(row.TaskType) + "\x00" + rowFileID
			byFileID[key] = append(byFileID[key], row)
		}
		if row.Path != "" && row.FileName != "" {
			normPath := NormalizeRemotePathForSource(sourceType, row.Path)
			key := string(row.TaskType) + "\x00" + normPath + "\x00" + row.FileName
			byPathName[key] = append(byPathName[key], row)
		}
	}
	for _, p := range items {
		found := false
		if fid := strings.TrimSpace(p.item.FileID); fid != "" {
			for _, row := range byFileID[string(p.taskType)+"\x00"+fid] {
				if webhookTaskConflictsWithItem(sourceType, row, p.item) {
					continue
				}
				matched[p.index] = row
				found = true
				break
			}
			if found {
				continue
			}
		}
		if p.item.Path != "" && p.item.FileName != "" {
			normPath := NormalizeRemotePathForSource(sourceType, p.item.Path)
			for _, row := range byPathName[string(p.taskType)+"\x00"+normPath+"\x00"+p.item.FileName] {
				if webhookTaskConflictsWithItem(sourceType, row, p.item) {
					continue
				}
				matched[p.index] = row
				break
			}
		}
	}
	return matched, nil
}

func baiduWebhookIdentity(fileID, pickCode, fileName string) (objectID, pathID string) {
	objectID = pickCode
	if fileID == "" {
		return objectID, ""
	}
	if isBaiduObjectIDCandidate(fileID, fileName) {
		if objectID == "" {
			objectID = fileID
		}
		return objectID, ""
	}
	return objectID, NormalizeRemotePathForSource(models.SourceTypeBaiduPan, fileID)
}

// webhookTaskConflictsWithItem 按存储来源判断既有活跃任务与新 Webhook 条目是否存在明确身份冲突，
// 防止同路径文件被替换后，跨模式去重误复用旧版本任务而静默丢弃新版本的 upsert 或 file_delete。
func webhookTaskConflictsWithItem(sourceType models.SourceType, row models.StrmGenerationTask, item WebhookFileItem) bool {
	rowFileID := strings.TrimSpace(row.FileId)
	rowPickCode := strings.TrimSpace(row.PickCode)
	itemFileID := strings.TrimSpace(item.FileID)
	itemPickCode := strings.TrimSpace(item.PickCode)

	switch sourceType {
	case models.SourceTypeBaiduPan:
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		rowObjID, rowPathID := baiduWebhookIdentity(rowFileID, rowPickCode, row.FileName)
		itemObjID, itemPathID := baiduWebhookIdentity(itemFileID, itemPickCode, item.FileName)
		if rowObjID != "" && itemObjID != "" && rowObjID != itemObjID {
			return true
		}
		if rowPathID != "" && itemPathID != "" && rowPathID != itemPathID {
			return true
		}
		return false
	case models.SourceTypeOpenList:
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		if rowFileID != "" && itemFileID != "" &&
			NormalizeRemotePathForSource(models.SourceTypeOpenList, rowFileID) != NormalizeRemotePathForSource(models.SourceTypeOpenList, itemFileID) {
			return true
		}
		return false
	case models.SourceTypeLocal:
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		if rowFileID != "" && itemFileID != "" {
			normRow := NormalizeRemotePathForSource(models.SourceTypeLocal, rowFileID)
			normItem := NormalizeRemotePathForSource(models.SourceTypeLocal, itemFileID)
			if !models.SameSyncFileLocalPath(normRow, normItem) {
				return true
			}
		}
		return false
	default:
		if rowFileID != "" && itemFileID != "" && rowFileID != itemFileID {
			return true
		}
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		return false
	}
}

func findActiveWebhookBatchChildByItem(tx *gorm.DB, syncPathID uint, ruleID uint, sourceType models.SourceType, taskType models.StrmGenerationTaskType, downloadMeta, refreshMedia bool, item WebhookFileItem) (*models.StrmGenerationTask, bool, error) {
	if tx == nil || syncPathID == 0 || ruleID > 0 {
		return nil, false, nil
	}
	fileID := strings.TrimSpace(item.FileID)
	normPath := ""
	if item.Path != "" {
		normPath = NormalizeRemotePathForSource(sourceType, item.Path)
	}
	if fileID == "" && (normPath == "" || item.FileName == "") {
		return nil, false, nil
	}

	// 1. 拆分 OR：优先按 file_id 索引查找活跃批量子任务，避免 OR 导致索引失效。
	if fileID != "" {
		q := tx.Model(&models.StrmGenerationTask{})
		if isSQLiteDB(tx) {
			q = q.Where("+sync_path_id = ? AND +task_type = ? AND parent_task_id > 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, taskType, downloadMeta, refreshMedia)
		} else {
			q = q.Where("sync_path_id = ? AND task_type = ? AND parent_task_id > 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, taskType, downloadMeta, refreshMedia)
		}
		var rows []models.StrmGenerationTask
		if err := q.Where("directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0").
			Where(models.StrmGenerationActivePathPredicateSQL).
			Where("file_id = ?", fileID).
			Order("id ASC").
			Find(&rows).Error; err != nil {
			return nil, false, err
		}
		for i := range rows {
			if !webhookTaskConflictsWithItem(sourceType, rows[i], item) {
				matched := rows[i]
				return &matched, true, nil
			}
		}
	}

	// 2. 未命中无冲突 file_id 时，按 (sync_path_id, path, file_name) 直接走部分索引 idx_strm_gen_active_path_name。
	if normPath != "" && item.FileName != "" {
		var rows []models.StrmGenerationTask
		if err := tx.Model(&models.StrmGenerationTask{}).
			Where("sync_path_id = ? AND path = ? AND file_name = ? AND task_type = ? AND parent_task_id > 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, normPath, item.FileName, taskType, downloadMeta, refreshMedia).
			Where("directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0").
			Where(models.StrmGenerationActivePathPredicateSQL).
			Order("id ASC").
			Find(&rows).Error; err != nil {
			return nil, false, err
		}
		for i := range rows {
			if !webhookTaskConflictsWithItem(sourceType, rows[i], item) {
				matched := rows[i]
				return &matched, true, nil
			}
		}
	}

	return nil, false, nil
}

func getWebhookChildrenWithDB(tx *gorm.DB, parentID uint) ([]models.StrmGenerationTask, error) {
	var children []models.StrmGenerationTask
	if err := tx.Where("parent_task_id = ?", parentID).Order("id ASC").Find(&children).Error; err != nil {
		return nil, err
	}
	return children, nil
}

func newWebhookRequestID() string {
	return "strm_" + helpers.RandStr(16)
}

func webhookPublicValidationMessage(err error) string {
	if vErr, ok := errors.AsType[validation.Error](err); ok {
		return vErr.Message
	}
	return "STRM 项参数校验失败"
}

func withSQLiteLockRetry(fn func() error) error {
	var err error
	for attempt := range webhookBatchTxMaxAttempts {
		err = fn()
		if err == nil {
			return nil
		}
		if !isWebhookRetryableSQLiteLockError(err) || attempt == webhookBatchTxMaxAttempts-1 {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * webhookBatchTxRetryDelay)
	}
	return err
}

func isWebhookRetryableSQLiteLockError(err error) bool {
	if err == nil {
		return false
	}
	type sqliteError interface {
		error
		Code() int
	}
	sqliteErr, ok := errors.AsType[sqliteError](err)
	if !ok {
		return false
	}
	switch sqliteErr.Code() & 0xff {
	case 5, 6: // SQLITE_BUSY、SQLITE_LOCKED
		return true
	default:
		return false
	}
}
