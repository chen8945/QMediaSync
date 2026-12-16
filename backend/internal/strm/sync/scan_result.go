package syncstrm

import (
	"context"
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

type fatalScanError struct{ error }

func fatalSyncError(err error) error {
	if err == nil {
		return nil
	}
	return &fatalScanError{err}
}
func (e *fatalScanError) Unwrap() error { return e.error }
func isFatalSyncError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	if _, ok := errors.AsType[*fatalScanError](err); ok {
		return true
	}
	if errors.Is(err, openlist.ErrTokenExpired) {
		return true
	}
	if apiErr, ok := errors.AsType[*v115open.OpenAPIError](err); ok {
		if apiErr.HTTPStatus == 401 || apiErr.Code == v115open.ACCESS_TOKEN_AUTH_FAIL || apiErr.Code == v115open.ACCESS_AUTH_INVALID || apiErr.Code == v115open.ACCESS_TOKEN_EXPIRY_CODE || apiErr.Code == v115open.REFRESH_TOKEN_INVALID {
			return true
		}
	}
	_, ok := errors.AsType[*baidupan.TokenInvalidError](err)
	return ok
}

func normalizedScanPath(value string) string {
	return filepath.ToSlash(filepath.Clean(value))
}
func pathWithin(root, value string) bool {
	root, value = normalizedScanPath(root), normalizedScanPath(value)
	return value == root || strings.HasPrefix(value, strings.TrimSuffix(root, "/")+"/")
}

func (s *SyncStrm) sourceType() models.SourceType {
	if s != nil && s.Account != nil && s.Account.SourceType != "" {
		return s.Account.SourceType
	}
	return models.SourceTypeLocal
}

func (s *SyncStrm) normalizedFailureRemotePath(value string) string {
	if s.sourceType() == models.SourceType115 {
		return pathpkg.Clean(value)
	}
	return normalizedScanPath(value)
}

func (s *SyncStrm) recordScanFailure(remotePath string, err error) {
	if err == nil {
		return
	}
	if remotePath == "" {
		remotePath = s.SourcePath
	}
	s.scanMu.Lock()
	if s.scanFailures == nil {
		s.scanFailures = make(map[string]realtime.SyncScanFailure)
	}
	remotePath = s.normalizedFailureRemotePath(remotePath)
	reason := helpers.SafeLogError(err)
	// 保留同一目录的不同原因，快照仍按目录聚合，避免后续路径错误覆盖分页失败。
	s.scanFailures["directory:"+remotePath+"\x00"+reason] = realtime.SyncScanFailure{Kind: "directory", Path: remotePath, Reason: reason}
	s.scanMu.Unlock()
	if s.Sync != nil {
		logf := s.Logger.Errorf
		if errors.Is(err, context.Canceled) {
			logf = s.Logger.Debugf
		} else if _, ok := errors.AsType[*name115Conflict](err); ok {
			logf = s.Logger.Warnf
		}
		logf("STRM 同步目录未完成：sync_id=%d，目录=%q，原因=%q", s.Sync.ID, remotePath, helpers.SafeLogError(err))
	}
}

// 百度路径会随移动改变；失败目录的 fs_id 仅用于关联同一账号和同步目录的旧保护范围。
func (s *SyncStrm) recordOtherDirectoryFailure(ctx context.Context, item pathQueueItem, cause error) error {
	s.recordScanFailure(item.Path, cause)
	if s.Account.SourceType != models.SourceTypeBaiduPan || normalizedScanPath(item.Path) == normalizedScanPath(s.SourcePath) {
		return nil
	}
	protectRoot := func() {
		s.recordScanFailure(s.SourcePath, fmt.Errorf("无法确认百度失败目录的旧位置：%s：%w", item.Path, cause))
	}
	if s.TmpSyncPath || item.PickCode == "" || item.PickCode == "0" || !pathWithin(s.SourcePath, item.Path) {
		protectRoot()
		return nil
	}
	var previous []models.SyncFile
	if err := db.Db.WithContext(ctx).
		Where("sync_path_id = ? AND account_id = ? AND source_type = ? AND remote_object_id = ? AND file_type = ?",
			s.SyncPathId, s.Account.ID, models.SourceTypeBaiduPan, item.PickCode, v115open.TypeDir).
		Limit(2).Find(&previous).Error; err != nil {
		return fatalSyncError(fmt.Errorf("查询百度失败目录的旧位置：%w", err))
	}
	if len(previous) != 1 {
		protectRoot()
		return nil
	}
	old := previous[0]
	oldPath := normalizedScanPath(old.FileId)
	if old.FileId == "" || !pathWithin(s.SourcePath, oldPath) ||
		oldPath != normalizedScanPath(filepath.Join(old.RemoteDirPath, old.FileName)) {
		protectRoot()
		return nil
	}
	// 与增量目录移动采用相同的远端子树保护，旧事实不写入本轮缓存。
	s.recordScanFailure(oldPath, cause)
	return nil
}

func effectiveScanStatus(file, cached *SyncFileCache) uint8 {
	if file.scanStatus == syncFileScanFailed || (cached != nil && cached.scanStatus == syncFileScanFailed) {
		return syncFileScanFailed
	}
	if file.scanStatus == syncFileScanSkipped || (cached != nil && cached.scanStatus == syncFileScanSkipped) {
		return syncFileScanSkipped
	}
	if file.scanStatus == syncFileScanSucceeded || (cached != nil && cached.scanStatus == syncFileScanSucceeded) {
		return syncFileScanSucceeded
	}
	return syncFileScanNone
}

func setScanStatus(file, cached *SyncFileCache, status uint8) {
	file.scanStatus = status
	if cached != nil {
		cached.scanStatus = status
	}
}

func (s *SyncStrm) recordFileFailure(file *SyncFileCache, err error) {
	if err == nil {
		return
	}
	if file == nil {
		s.recordScanFailure(s.SourcePath, err)
		return
	}
	id := file.GetFileId()
	if id == "" {
		id = file.GetFullRemotePath()
	}
	// 严格在获取 scanMu 前查询 memSyncCache，避免锁嵌套。
	var cached *SyncFileCache
	if s.memSyncCache != nil && id != "" {
		cached, _ = s.memSyncCache.GetByFileId(id)
	}
	s.scanMu.Lock()
	if s.scanFailures == nil {
		s.scanFailures = make(map[string]realtime.SyncScanFailure)
	}
	if s.protectedFileIDs == nil {
		s.protectedFileIDs = make(map[string]bool)
	}
	if s.protectedLocalPaths == nil {
		s.protectedLocalPaths = make(map[string]bool)
	}
	if s.protectedPickCodes == nil {
		s.protectedPickCodes = make(map[string]bool)
	}
	if file.PickCode != "" {
		s.protectedPickCodes[file.PickCode] = true
	}
	if cached != nil && cached.PickCode != "" {
		s.protectedPickCodes[cached.PickCode] = true
	}
	failureKey := "file:" + id
	if _, alreadyFailed := s.scanFailures[failureKey]; !alreadyFailed {
		switch effectiveScanStatus(file, cached) {
		case syncFileScanSucceeded:
			if s.scanSucceededCount > 0 {
				s.scanSucceededCount--
			}
		case syncFileScanSkipped:
			if s.scanSkippedCount > 0 {
				s.scanSkippedCount--
			}
			delete(s.scanSkippedIDs, id)
		default:
			if _, wasSkipped := s.scanSkippedIDs[id]; wasSkipped {
				if s.scanSkippedCount > 0 {
					s.scanSkippedCount--
				}
				delete(s.scanSkippedIDs, id)
			} else if _, wasBaidu := s.scanBaiduSucceeded[id]; wasBaidu && s.scanSucceededCount > 0 {
				s.scanSucceededCount--
			}
		}
		s.scanFailedCount++
	}
	setScanStatus(file, cached, syncFileScanFailed)
	if s.scanBaiduSucceeded != nil {
		if id != "" {
			delete(s.scanBaiduSucceeded, id)
		}
		if fileID := file.GetFileId(); fileID != "" {
			delete(s.scanBaiduSucceeded, fileID)
		}
	}
	s.scanFailures[failureKey] = realtime.SyncScanFailure{Kind: "file", Path: file.GetFullRemotePath(), FileID: file.GetFileId(), Reason: helpers.SafeLogError(err)}
	if file.GetFileId() != "" {
		s.protectedFileIDs[file.GetFileId()] = true
	}
	copy := *file
	if local := s.pathResolver().ResolveFileLocalPath(&copy); local != "" {
		s.protectedLocalPaths[normalizedScanPath(local)] = true
	}
	s.scanMu.Unlock()
	if s.Sync != nil {
		logf := s.Logger.Errorf
		if errors.Is(err, context.Canceled) {
			logf = s.Logger.Debugf
		} else if _, ok := errors.AsType[*name115Conflict](err); ok {
			logf = s.Logger.Warnf
		}
		logf("STRM 同步文件未完成：sync_id=%d，file_id=%q，路径=%q，原因=%q", s.Sync.ID, file.GetFileId(), file.GetFullRemotePath(), helpers.SafeLogError(err))
	}
}

func (s *SyncStrm) recordFileSuccess(file *SyncFileCache) {
	s.recordFileResult(file, syncFileScanSucceeded)
}
func (s *SyncStrm) recordFileSkipped(file *SyncFileCache) {
	s.recordFileResult(file, syncFileScanSkipped)
}
func (s *SyncStrm) recordFileResult(file *SyncFileCache, status uint8) {
	if file == nil || file.FileType == v115open.TypeDir {
		return
	}
	id := file.GetFileId()
	if id == "" {
		id = file.GetFullRemotePath()
	}
	// 严格在获取 scanMu 前查询 memSyncCache，避免锁嵌套。
	var cached *SyncFileCache
	if s.memSyncCache != nil && id != "" {
		cached, _ = s.memSyncCache.GetByFileId(id)
	}
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	currentStatus := effectiveScanStatus(file, cached)
	if currentStatus == syncFileScanFailed {
		setScanStatus(file, cached, syncFileScanFailed)
		return
	}
	if _, failed := s.scanFailures["file:"+id]; failed {
		setScanStatus(file, cached, syncFileScanFailed)
		return
	}
	switch status {
	case syncFileScanSucceeded:
		if _, skipped := s.scanSkippedIDs[id]; skipped {
			setScanStatus(file, cached, syncFileScanSkipped)
			return
		}
		if currentStatus == syncFileScanSkipped || currentStatus == syncFileScanSucceeded {
			setScanStatus(file, cached, currentStatus)
			return
		}
		setScanStatus(file, cached, syncFileScanSucceeded)
		s.scanSucceededCount++
		if s.Account != nil && s.Account.SourceType == models.SourceTypeBaiduPan && s.missingCleanupReason != "" {
			if fileID := file.GetFileId(); fileID != "" {
				if s.scanBaiduSucceeded == nil {
					s.scanBaiduSucceeded = make(map[string]struct{})
				}
				s.scanBaiduSucceeded[fileID] = struct{}{}
			}
		}
	case syncFileScanSkipped:
		if currentStatus == syncFileScanSkipped {
			setScanStatus(file, cached, syncFileScanSkipped)
			return
		}
		if _, skipped := s.scanSkippedIDs[id]; skipped {
			setScanStatus(file, cached, syncFileScanSkipped)
			return
		}
		if currentStatus == syncFileScanSucceeded {
			if s.scanSucceededCount > 0 {
				s.scanSucceededCount--
			}
		} else if _, wasBaidu := s.scanBaiduSucceeded[id]; wasBaidu && s.scanSucceededCount > 0 {
			s.scanSucceededCount--
		}
		if s.scanBaiduSucceeded != nil {
			if id != "" {
				delete(s.scanBaiduSucceeded, id)
			}
			if fileID := file.GetFileId(); fileID != "" {
				delete(s.scanBaiduSucceeded, fileID)
			}
		}
		setScanStatus(file, cached, syncFileScanSkipped)
		s.scanSkippedCount++
		if s.scanSkippedIDs == nil {
			s.scanSkippedIDs = make(map[string]struct{})
		}
		s.scanSkippedIDs[id] = struct{}{}
	}
}

func (s *SyncStrm) skipMissingCleanup(reason string) {
	s.scanMu.Lock()
	s.missingCleanupReason = reason
	s.scanMu.Unlock()
}
func (s *SyncStrm) scanResultSnapshot() *realtime.SyncScanResult {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	result := &realtime.SyncScanResult{
		SucceededFiles: s.scanSucceededCount,
		SkippedFiles:   s.scanSkippedCount,
		FailedFiles:    s.scanFailedCount,
		Failures:       []realtime.SyncScanFailure{},
		CleanupStatus:  "completed",
	}
	directoryReasons := make(map[string][]string)
	for _, failure := range s.scanFailures {
		if failure.Kind == "directory" {
			directoryReasons[failure.Path] = append(directoryReasons[failure.Path], failure.Reason)
		} else {
			result.Failures = append(result.Failures, failure)
		}
	}
	for path, reasons := range directoryReasons {
		slices.Sort(reasons)
		result.Failures = append(result.Failures, realtime.SyncScanFailure{Kind: "directory", Path: path, Reason: strings.Join(reasons, "；")})
	}
	slices.SortFunc(result.Failures, func(a, b realtime.SyncScanFailure) int { return strings.Compare(a.Kind+":"+a.Path, b.Kind+":"+b.Path) })
	if !s.cleanupStarted {
		result.CleanupStatus, result.CleanupReason = "skipped", "未执行本地差异清理"
	}
	if s.missingCleanupReason != "" {
		result.CleanupStatus, result.CleanupReason = "skipped", s.missingCleanupReason
	}
	if len(result.Failures) > 0 && s.cleanupStarted && s.missingCleanupReason == "" {
		result.CleanupStatus, result.CleanupReason = "partial", "失败文件和不完整目录保留，独立完整范围已核对"
		sourceType := s.sourceType()
		for _, failure := range result.Failures {
			if failure.Kind == "directory" && RemotePathWithinForSource(sourceType, s.SourcePath, failure.Path) {
				result.CleanupStatus, result.CleanupReason = "skipped", "同步根扫描不完整，保留缺项文件和记录"
			}
		}
	}
	return result
}
func (s *SyncStrm) scanOutcome() (models.SyncStatus, error) {
	result := s.scanResultSnapshot()
	status := models.SyncStatusCompleted
	for _, failure := range result.Failures {
		if failure.Kind == "directory" {
			status = models.SyncStatusIncomplete
			break
		}
		status = models.SyncStatusPartial
	}
	if status == models.SyncStatusCompleted {
		return status, nil
	}
	return status, fmt.Errorf("%s：成功 %d，失败文件 %d，不完整目录 %d", models.SyncStatusText[status], result.SucceededFiles, result.FailedFiles, len(result.Failures)-result.FailedFiles)
}

// raw115SuffixAfterNormalizedPrefix 在不破坏后缀中字面反斜杠的前提下，按归一化前缀切分 115 原始路径后缀。
func raw115SuffixAfterNormalizedPrefix(remote, normalizedPrefix string) (string, bool) {
	cleaned := pathpkg.Clean("/" + strings.TrimPrefix(remote, "/"))
	if normalizedPrefix == "/" {
		return strings.TrimPrefix(cleaned, "/"), true
	}
	if cleaned == normalizedPrefix {
		return "", true
	}
	if trimmedPrefix := strings.TrimSuffix(normalizedPrefix, "/") + "/"; strings.HasPrefix(cleaned, trimmedPrefix) {
		return strings.TrimPrefix(cleaned, trimmedPrefix), true
	}
	parts := strings.Split(strings.TrimPrefix(cleaned, "/"), "/")
	for i := range parts {
		candidate := "/" + strings.Join(parts[:i+1], "/")
		if NormalizeRemotePath(candidate) == normalizedPrefix {
			return strings.Join(parts[i+1:], "/"), true
		}
	}
	return "", false
}

func (s *SyncStrm) localDirectoryForRemote(remote string) string {
	if s.sync115 != nil && s.sync115.hasMappedPaths {
		key, prefix, local := normalizeStrmRemotePath(remote), "", ""
		for root, mapped := range s.sync115.mappedLocalPaths {
			if len(root) > len(prefix) && strmRemotePathWithin(key, root) {
				prefix, local = root, mapped
			}
		}
		if local != "" {
			suffix, ok := raw115SuffixAfterNormalizedPrefix(remote, prefix)
			if !ok {
				suffix = strings.TrimPrefix(strings.TrimPrefix(key, prefix), "/")
			}
			return normalizedScanPath(filepath.Join(local, helpers.Local115Path(suffix)))
		}
	}
	if s.Account != nil && s.Account.SourceType == models.SourceTypeLocal {
		rel, err := filepath.Rel(s.SourcePath, remote)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return s.GetLocalBaseDir()
		}
		return normalizedScanPath(filepath.Join(s.TargetPath, rel))
	}
	if s.Account != nil && s.Account.SourceType == models.SourceType115 {
		return normalizedScanPath(filepath.Join(s.TargetPath, s.local115ParentForRemote(remote)))
	}
	return normalizedScanPath(filepath.Join(s.TargetPath, remote))
}

// cleanupProtected 对目录同时检查祖先关系，避免删除容纳受保护后代的空目录。
func (s *SyncStrm) cleanupProtected(local string, isDir bool) bool {
	if s.localPathExcluded(local) {
		return true
	}
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	localKey := strmTargetKey(normalizedScanPath(local))
	sourceType := s.sourceType()
	for _, failure := range s.scanFailures {
		if failure.Kind != "directory" {
			continue
		}
		if RemotePathWithinForSource(sourceType, s.SourcePath, failure.Path) {
			return true
		}
		rootKey := strmTargetKey(s.localDirectoryForRemote(failure.Path))
		if pathWithin(rootKey, localKey) || (isDir && pathWithin(localKey, rootKey)) {
			return true
		}
	}
	if len(s.protectedLocalDirectories) == 0 && len(s.protectedLocalPaths) == 0 {
		return false
	}
	for root := range s.protectedLocalDirectories {
		rootKey := strmTargetKey(root)
		if pathWithin(rootKey, localKey) || (isDir && pathWithin(localKey, rootKey)) {
			return true
		}
	}
	for target := range s.protectedLocalPaths {
		targetKey := strmTargetKey(target)
		if localKey == targetKey || (isDir && pathWithin(localKey, targetKey)) {
			return true
		}
	}
	return false
}

func (s *SyncStrm) ledgerProtected(file *models.SyncFile) bool {
	if s.isExcludedFile(&SyncFileCache{FileName: file.FileName, Path: file.RemoteDirPath, ParentId: file.ParentId, SourceType: file.SourceType}) {
		return true
	}
	sourceType := s.sourceType()
	fileSourceType := file.SourceType
	if fileSourceType == "" {
		fileSourceType = sourceType
	}
	fileRemotePath := JoinRemotePath(fileSourceType, file.RemoteDirPath, file.FileName)
	s.scanMu.Lock()
	for _, failure := range s.scanFailures {
		if failure.Kind == "directory" && (RemotePathWithinForSource(sourceType, s.SourcePath, failure.Path) ||
			RemotePathWithinForSource(fileSourceType, fileRemotePath, failure.Path) ||
			(fileSourceType == models.SourceTypeBaiduPan && RemotePathWithinForSource(fileSourceType, file.FileId, failure.Path))) {
			s.scanMu.Unlock()
			return true
		}
	}
	idProtected := s.protectedFileIDs[file.FileId] ||
		(file.V115PickCode != "" && s.protectedPickCodes[file.V115PickCode]) ||
		(file.SourceType == models.SourceTypeBaiduPan && file.RemoteObjectId != "" && s.protectedPickCodes[file.RemoteObjectId])
	s.scanMu.Unlock()
	local := file.LocalFilePath
	if local == "" {
		local = s.MakeFullLocalPath(file)
	}
	return idProtected || s.cleanupProtected(local, file.FileType == v115open.TypeDir)
}

// 失败后才补读旧身份和目标 owner；成功任务不增加这些保护查询。
func (s *SyncStrm) prepareCleanupProtection() error {
	if s.TmpSyncPath {
		return nil
	}
	s.scanMu.Lock()
	ids := make([]string, 0, len(s.protectedFileIDs))
	for id := range s.protectedFileIDs {
		ids = append(ids, id)
	}
	pickCodes := make([]string, 0, len(s.protectedPickCodes))
	for code := range s.protectedPickCodes {
		pickCodes = append(pickCodes, code)
	}
	s.scanMu.Unlock()
	addRows := func(rows []models.SyncFile) {
		s.scanMu.Lock()
		defer s.scanMu.Unlock()
		if s.protectedFileIDs == nil {
			s.protectedFileIDs = make(map[string]bool)
		}
		if s.protectedLocalPaths == nil {
			s.protectedLocalPaths = make(map[string]bool)
		}
		if s.protectedLocalDirectories == nil {
			s.protectedLocalDirectories = make(map[string]bool)
		}
		for _, row := range rows {
			s.protectedFileIDs[row.FileId] = true
			local := row.LocalFilePath
			if local == "" {
				local = s.MakeFullLocalPath(&row)
			}
			if local != "" {
				s.protectedLocalPaths[normalizedScanPath(local)] = true
				if row.FileType == v115open.TypeDir {
					s.protectedLocalDirectories[normalizedScanPath(local)] = true
				}
			}
		}
	}
	for start := 0; start < len(ids); start += 256 {
		var rows []models.SyncFile
		if err := db.Db.WithContext(s.Context).Where("sync_path_id = ? AND file_id IN ?", s.SyncPathId, ids[start:min(start+256, len(ids))]).Find(&rows).Error; err != nil {
			return fatalSyncError(err)
		}
		addRows(rows)
	}
	for start := 0; start < len(pickCodes); start += 256 {
		chunk := pickCodes[start:min(start+256, len(pickCodes))]
		var rows []models.SyncFile
		q := db.Db.WithContext(s.Context).Where("sync_path_id = ?", s.SyncPathId)
		switch s.Account.SourceType {
		case models.SourceType115:
			q = q.Where("v115_pick_code IN ?", chunk)
		case models.SourceTypeBaiduPan:
			q = q.Where("remote_object_id IN ?", chunk)
		default:
			q = q.Where("(v115_pick_code IN ? OR remote_object_id IN ?)", chunk, chunk)
		}
		if err := q.Find(&rows).Error; err != nil {
			return fatalSyncError(err)
		}
		addRows(rows)
	}
	if s.Account.SourceType == models.SourceTypeBaiduPan {
		// 后代可能保存了不同于当前目录映射的本地目标，必须分页保留这些实际目标。
		var roots []string
		for _, failure := range s.scanResultSnapshot().Failures {
			if failure.Kind != "directory" || slices.ContainsFunc(roots, func(root string) bool { return pathWithin(root, failure.Path) }) {
				continue
			}
			roots = slices.DeleteFunc(roots, func(root string) bool { return pathWithin(failure.Path, root) })
			roots = append(roots, failure.Path)
		}
		for _, root := range roots {
			prefix := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.TrimSuffix(root, "/")+"/") + "%"
			var cursor uint
			for {
				var rows []models.SyncFile
				if err := db.Db.WithContext(s.Context).
					Where("sync_path_id = ? AND account_id = ? AND source_type = ? AND id > ?", s.SyncPathId, s.Account.ID, models.SourceTypeBaiduPan, cursor).
					Where("file_id = ? OR file_id LIKE ? ESCAPE '!'", root, prefix).
					Order("id ASC").Limit(256).Find(&rows).Error; err != nil {
					return fatalSyncError(fmt.Errorf("查询百度失败目录的旧本地目标：%w", err))
				}
				// SQLite LIKE 默认不区分大小写，按真实路径复核以保留兄弟目录独立清理资格。
				protected := make([]models.SyncFile, 0, len(rows))
				for _, row := range rows {
					if pathWithin(root, row.FileId) {
						protected = append(protected, row)
					}
				}
				addRows(protected)
				if len(rows) < 256 {
					break
				}
				cursor = rows[len(rows)-1].ID
			}
		}
	}
	s.scanMu.Lock()
	targets := make([]string, 0, len(s.protectedLocalPaths))
	for target := range s.protectedLocalPaths {
		targets = append(targets, target)
	}
	s.scanMu.Unlock()
	for start := 0; start < len(targets); start += 256 {
		var rows []models.SyncFile
		if err := db.Db.WithContext(s.Context).Where("sync_path_id = ? AND local_file_path IN ?", s.SyncPathId, targets[start:min(start+256, len(targets))]).Find(&rows).Error; err != nil {
			return fatalSyncError(err)
		}
		addRows(rows)
	}
	return nil
}

func (s *SyncStrm) mapped115LocalDirectory(local string) (*SyncFileCache, string) {
	if s.has115MappedLocalPaths() && s.memSyncCache != nil {
		baseKey := strmTargetKey(normalizedScanPath(s.GetLocalBaseDir()))
		for dir := local; pathWithin(baseKey, strmTargetKey(normalizedScanPath(dir))); {
			if cached, _ := s.memSyncCache.GetByLocalPath(filepath.ToSlash(dir)); cached != nil && cached.FileType == v115open.TypeDir {
				rel, err := filepath.Rel(dir, local)
				if err == nil {
					return cached, filepath.ToSlash(rel)
				}
			}
			if strmTargetKey(normalizedScanPath(dir)) == baseKey {
				break
			}
			next := filepath.Dir(dir)
			if next == dir {
				break
			}
			dir = next
		}
	}
	return nil, ""
}

func (s *SyncStrm) remotePathForLocal(local string) string {
	if directory, relative := s.mapped115LocalDirectory(local); directory != nil {
		if relative == "." {
			return directory.GetFullRemotePath()
		}
		return helpers.Join115RemotePath(directory.GetFullRemotePath(), relative)
	}
	rel, err := filepath.Rel(s.GetLocalBaseDir(), local)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return s.SourcePath
	}
	if len(s.root115Parts) > 0 {
		if rel == "." {
			return s.SourcePath
		}
		return helpers.Join115RemotePath(s.SourcePath, filepath.ToSlash(rel))
	}
	return normalizedScanPath(filepath.Join(s.SourcePath, rel))
}
func (s *SyncStrm) recordLocalFileFailure(local string, err error) {
	if s.memSyncCache != nil {
		slashLocal := filepath.ToSlash(local)
		cached, _ := s.memSyncCache.GetByLocalPath(slashLocal)
		if cached == nil && slashLocal != local {
			cached, _ = s.memSyncCache.GetByLocalPath(local)
		}
		if cached != nil && cached.FileType != v115open.TypeDir {
			s.recordFileFailure(cached, err)
			return
		}
	}
	remote := s.remotePathForLocal(local)
	s.recordFileFailure(&SyncFileCache{SourceType: s.Account.SourceType, FileId: remote, ParentId: filepath.Dir(remote), Path: filepath.Dir(remote), FileName: filepath.Base(remote), LocalFilePath: local}, err)
}
