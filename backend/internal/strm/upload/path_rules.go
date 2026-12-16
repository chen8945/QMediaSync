package directoryupload

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/models"
)

var defaultIgnoredFileSuffixes = []string{
	".part",
	".tmp",
	".download",
	".aria2",
	".torrent",
}

var defaultIgnoredRecycleDirNames = map[string]struct{}{
	"@recycle": {},
	"#recycle": {},
	".trash":   {},
	".trashes": {},
}

type ruleExtensionMatcher struct {
	ruleUploadMetadata bool
	ruleVideoExtsJSON  string
	ruleMetaExtsJSON   string
	syncPathID         uint
	inheritsVideo      bool
	inheritsMeta       bool
	videoExts          map[string]struct{}
	metaExts           map[string]struct{}
	sortedExts         []string
}

func (matcher *ruleExtensionMatcher) matches(name string) bool {
	if matcher == nil {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return false
	}
	if _, ok := matcher.videoExts[ext]; ok {
		return true
	}
	if matcher.ruleUploadMetadata {
		if _, ok := matcher.metaExts[ext]; ok {
			return true
		}
	}
	return false
}

func (matcher *ruleExtensionMatcher) inheritsGlobal() bool {
	if matcher == nil {
		return false
	}
	return matcher.inheritsVideo || (matcher.ruleUploadMetadata && matcher.inheritsMeta)
}

func (matcher *ruleExtensionMatcher) matchesRuleMeta(rule *models.DirectoryUploadRule) bool {
	if matcher == nil || rule == nil {
		return false
	}
	return matcher.ruleUploadMetadata == rule.UploadMetadata &&
		matcher.ruleVideoExtsJSON == rule.VideoExtsJSON &&
		matcher.ruleMetaExtsJSON == rule.MetaExtsJSON &&
		matcher.syncPathID == rule.SyncPathIDValue()
}

func resolveRuleSyncPath(rule *models.DirectoryUploadRule) (*models.SyncPath, uint, error) {
	if rule == nil {
		return nil, 0, errors.New("目录监控规则为空")
	}
	syncPathID := rule.SyncPathIDValue()
	if syncPathID == 0 {
		return nil, 0, nil
	}
	syncPath := models.GetSyncPathById(syncPathID)
	if syncPath == nil {
		return nil, syncPathID, fmt.Errorf("同步目录不存在：%d", syncPathID)
	}
	return syncPath, syncPathID, nil
}

func loadGlobalStrmDefaults() models.SettingStrm {
	snap := configruntime.Current()
	if snap.Generation > 0 {
		return models.SettingStrm{
			VideoExtArr: slices.Clone(snap.StrmDefaults.VideoExts),
			MetaExtArr:  slices.Clone(snap.StrmDefaults.MetaExts),
		}
	}
	defaults, _ := configsettings.StrmSnapshot()
	return defaults
}

func parseRuleExtensionJSON(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil
	}
	return normalizeExtensionList(items)
}

func normalizeExtensionList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(items))
	for _, item := range items {
		ext := strings.ToLower(strings.TrimSpace(item))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		normalized = append(normalized, ext)
	}
	if len(normalized) == 0 {
		return nil
	}
	slices.Sort(normalized)
	return slices.Compact(normalized)
}

func buildRuleExtensionMatcher(rule *models.DirectoryUploadRule, syncPath *models.SyncPath) *ruleExtensionMatcher {
	defaults := loadGlobalStrmDefaults()
	var videoList []string
	inheritsVideo := false
	if rule != nil {
		videoList = parseRuleExtensionJSON(rule.VideoExtsJSON)
	}
	if len(videoList) == 0 && syncPath != nil && len(syncPath.VideoExtArr) > 0 {
		videoList = normalizeExtensionList(syncPath.VideoExtArr)
	}
	if len(videoList) == 0 {
		videoList = normalizeExtensionList(defaults.VideoExtArr)
		inheritsVideo = true
	}

	var metaList []string
	inheritsMeta := false
	if rule != nil {
		metaList = parseRuleExtensionJSON(rule.MetaExtsJSON)
	}
	if len(metaList) == 0 && syncPath != nil && len(syncPath.MetaExtArr) > 0 {
		metaList = normalizeExtensionList(syncPath.MetaExtArr)
	}
	if len(metaList) == 0 {
		metaList = normalizeExtensionList(defaults.MetaExtArr)
		inheritsMeta = true
	}

	videoSet := make(map[string]struct{}, len(videoList))
	for _, ext := range videoList {
		videoSet[ext] = struct{}{}
	}
	metaSet := make(map[string]struct{}, len(metaList))
	for _, ext := range metaList {
		metaSet[ext] = struct{}{}
	}
	uploadMetadata := rule != nil && rule.UploadMetadata
	sorted := slices.Clone(videoList)
	if uploadMetadata {
		sorted = append(sorted, metaList...)
		slices.Sort(sorted)
		sorted = slices.Compact(sorted)
	}
	var (
		ruleVideoJSON string
		ruleMetaJSON  string
		syncPathID    uint
	)
	if rule != nil {
		ruleVideoJSON = rule.VideoExtsJSON
		ruleMetaJSON = rule.MetaExtsJSON
		syncPathID = rule.SyncPathIDValue()
	}
	return &ruleExtensionMatcher{
		ruleUploadMetadata: uploadMetadata,
		ruleVideoExtsJSON:  ruleVideoJSON,
		ruleMetaExtsJSON:   ruleMetaJSON,
		syncPathID:         syncPathID,
		inheritsVideo:      inheritsVideo,
		inheritsMeta:       inheritsMeta,
		videoExts:          videoSet,
		metaExts:           metaSet,
		sortedExts:         sorted,
	}
}

func (service *Service) setRuleMatcher(rule *models.DirectoryUploadRule, syncPath *models.SyncPath) *ruleExtensionMatcher {
	matcher := buildRuleExtensionMatcher(rule, syncPath)
	if service == nil || rule == nil || rule.ID == 0 {
		return matcher
	}
	service.mutex.Lock()
	if service.ruleMatchers == nil {
		service.ruleMatchers = make(map[uint]*ruleExtensionMatcher)
	}
	service.ruleMatchers[rule.ID] = matcher
	service.mutex.Unlock()
	return matcher
}

func (service *Service) deleteRuleMatcher(ruleID uint) {
	if service == nil || ruleID == 0 {
		return
	}
	service.mutex.Lock()
	delete(service.ruleMatchers, ruleID)
	service.mutex.Unlock()
}

func (service *Service) shouldUploadFile(rule *models.DirectoryUploadRule, syncPath *models.SyncPath, name string) bool {
	if rule == nil {
		return false
	}
	if service != nil && rule.ID > 0 {
		service.mutex.Lock()
		matcher := service.ruleMatchers[rule.ID]
		service.mutex.Unlock()
		if matcher != nil && matcher.matchesRuleMeta(rule) {
			return matcher.matches(name)
		}
	}
	return shouldUploadByRule(rule, syncPath, name)
}

func shouldUploadByRule(rule *models.DirectoryUploadRule, syncPath *models.SyncPath, name string) bool {
	if rule == nil {
		return false
	}
	return buildRuleExtensionMatcher(rule, syncPath).matches(name)
}

func cleanupInitialStatus(rule *models.DirectoryUploadRule) models.UploadSourceCleanupStatus {
	if rule != nil && rule.DeleteSourceAfterSuccess {
		return models.UploadSourceCleanupStatusPending
	}
	return models.UploadSourceCleanupStatusNone
}

func cleanRemoteFilePath(rootPath string, rel string) string {
	return joinRemoteFilePath(rootPath, rel)
}

func joinRemoteFilePath(parentPath string, rel string) string {
	if strings.TrimSpace(parentPath) == "" {
		parentPath = "/"
	} else {
		parentPath = strings.ReplaceAll(parentPath, "\\", "/")
		if !strings.HasPrefix(parentPath, "/") {
			parentPath = "/" + parentPath
		}
	}
	parts := []string{parentPath}
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return pathpkg.Clean(pathpkg.Join(parts...))
}

func safeRelativePath(basePath string, path string) (string, error) {
	basePath = filepath.Clean(basePath)
	path = filepath.Clean(path)
	rel, err := filepath.Rel(basePath, path)
	if err != nil {
		return "", fmt.Errorf("计算相对路径失败：%w", err)
	}
	if rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", fmt.Errorf("文件路径越界：%s", path)
	}
	return filepath.ToSlash(rel), nil
}

func statFileWithinMonitor(monitorPath string, path string) (os.FileInfo, error) {
	if strings.TrimSpace(monitorPath) == "" {
		return nil, errors.New("监控目录不能为空")
	}
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if _, err := relativePathInMonitor(monitorPath, path); err != nil {
		return nil, err
	}
	monitorRealRoot, err := resolveMonitorRoot(monitorPath)
	if err != nil {
		return nil, err
	}
	return statFileWithinResolvedMonitor(monitorPath, monitorRealRoot, path)
}

func statFileWithinResolvedMonitor(monitorPath string, monitorRealRoot string, path string) (os.FileInfo, error) {
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if _, err := relativePathInMonitor(monitorPath, path); err != nil {
		return nil, err
	}
	realPath, err := ensurePathResolvesWithinResolvedMonitor(monitorRealRoot, path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(realPath)
	if err != nil {
		return nil, err
	}
	if base := filepath.Base(path); base != "" && base != info.Name() {
		return namedFileInfo{FileInfo: info, name: base}, nil
	}
	return info, nil
}

func ensureStableFileStillWithinMonitor(monitorPath string, path string) error {
	if _, err := ensurePathResolvesWithinMonitor(monitorPath, path); err != nil {
		if errors.Is(err, errPathResolvedOutsideMonitor) {
			return fmt.Errorf("%w：%w", errStableFileNoRetry, err)
		}
		return fmt.Errorf("校验稳定文件真实路径失败：%w", err)
	}
	return nil
}

func resolveMonitorRoot(monitorPath string) (string, error) {
	if strings.TrimSpace(monitorPath) == "" {
		return "", errors.New("监控目录不能为空")
	}
	monitorPath = filepath.Clean(monitorPath)
	realMonitorPath, err := evalSymlinks(monitorPath)
	if err != nil {
		return "", fmt.Errorf("解析监控目录真实路径失败：%w", err)
	}
	return filepath.Clean(realMonitorPath), nil
}

// resolveSymlinkWalkRootWithResolved 在遍历根本身为符号链接时返回已解析的真实目录路径，
// 使 filepath.WalkDir 能正常向下遍历；当遍历根不是符号链接或 Lstat 失败时保持原路径不变。
func resolveSymlinkWalkRootWithResolved(root string, resolvedRoot string) string {
	root = filepath.Clean(root)
	if strings.TrimSpace(resolvedRoot) == "" {
		return root
	}
	resolvedRoot = filepath.Clean(resolvedRoot)
	if resolvedRoot == root {
		return root
	}
	if linfo, err := lstatFile(root); err == nil && linfo.Mode()&os.ModeSymlink != 0 {
		return resolvedRoot
	}
	return root
}

// resolveSymlinkWalkRoot 在遍历根本身为指向目录的符号链接时解析真实目标目录，
// 避免 filepath.WalkDir 对符号链接根执行 Lstat 后停止向下遍历。
func resolveSymlinkWalkRoot(root string) (string, error) {
	root = filepath.Clean(root)
	linfo, err := lstatFile(root)
	if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		return root, nil
	}
	resolved, err := evalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("解析符号链接目录失败：%w", err)
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return root, nil
	}
	return resolved, nil
}

// mapWalkedPathToLogical 将在解析后真实根目录 walkRoot 下遍历得到的路径还原回逻辑根 root 下的路径。
func mapWalkedPathToLogical(root string, walkRoot string, walkedPath string) (string, error) {
	if walkRoot == root {
		return walkedPath, nil
	}
	relFromWalkRoot, err := filepath.Rel(walkRoot, walkedPath)
	if err != nil {
		return "", fmt.Errorf("映射遍历路径失败：%w", err)
	}
	if relFromWalkRoot == "." {
		return root, nil
	}
	if relFromWalkRoot == ".." || strings.HasPrefix(relFromWalkRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relFromWalkRoot) {
		return "", fmt.Errorf("遍历路径越界：%s", walkedPath)
	}
	return filepath.Join(root, relFromWalkRoot), nil
}

func ensurePathResolvesWithinResolvedMonitor(monitorRealRoot string, candidatePath string) (string, error) {
	if strings.TrimSpace(monitorRealRoot) == "" {
		return "", errors.New("监控目录不能为空")
	}
	monitorRealRoot = filepath.Clean(monitorRealRoot)
	candidatePath = filepath.Clean(candidatePath)
	realPath, err := evalSymlinks(candidatePath)
	if err != nil {
		return "", fmt.Errorf("解析源文件真实路径失败：%w", err)
	}
	realPath = filepath.Clean(realPath)
	rel, err := filepath.Rel(monitorRealRoot, realPath)
	if err != nil {
		return "", fmt.Errorf("计算真实路径边界失败：%w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w：%s -> %s", errPathResolvedOutsideMonitor, candidatePath, realPath)
	}
	return realPath, nil
}

func ensurePathResolvesWithinMonitor(monitorPath string, path string) (string, error) {
	if strings.TrimSpace(monitorPath) == "" {
		return "", errors.New("监控目录不能为空")
	}
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if _, err := relativePathInMonitor(monitorPath, path); err != nil {
		return "", err
	}
	realMonitorPath, err := resolveMonitorRoot(monitorPath)
	if err != nil {
		return "", err
	}
	return ensurePathResolvesWithinResolvedMonitor(realMonitorPath, path)
}

func shouldSkipMonitorBoundaryError(err error) bool {
	return errors.Is(err, errPathResolvedOutsideMonitor) || errors.Is(err, os.ErrNotExist)
}

func ensurePathInMonitor(monitorPath string, path string) error {
	_, err := relativePathInMonitor(monitorPath, path)
	return err
}

func relativePathInMonitor(monitorPath string, path string) (string, error) {
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if path == monitorPath {
		return ".", nil
	}
	return safeRelativePath(monitorPath, path)
}

func isNestedRelativePath(rel string) bool {
	rel = pathpkg.Clean(filepath.ToSlash(rel))
	return rel != "." && pathpkg.Dir(rel) != "."
}

func parseIgnorePatterns(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var patterns []string
	if err := json.Unmarshal([]byte(raw), &patterns); err == nil {
		return compactPatterns(patterns)
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';'
	})
	return compactPatterns(fields)
}

func compactPatterns(patterns []string) []string {
	result := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern != "" {
			result = append(result, pattern)
		}
	}
	return result
}

func shouldIgnorePath(rel string, name string, isDir bool, patterns []string) bool {
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, ".") {
		return true
	}
	lowerName := strings.ToLower(name)
	if isDir && isDefaultRecycleDirName(lowerName) {
		return true
	}
	for _, suffix := range defaultIgnoredFileSuffixes {
		if strings.HasSuffix(lowerName, suffix) {
			return true
		}
	}
	rel = filepath.ToSlash(rel)
	for _, pattern := range patterns {
		if matched, _ := pathpkg.Match(pattern, rel); matched {
			return true
		}
		if matched, _ := pathpkg.Match(pattern, name); matched {
			return true
		}
		if isDir && strings.TrimSuffix(pattern, "/") == rel {
			return true
		}
	}
	return false
}

func isDefaultRecycleDirName(lowerName string) bool {
	_, ok := defaultIgnoredRecycleDirNames[lowerName]
	return ok
}
