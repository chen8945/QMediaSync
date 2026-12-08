package models

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"gorm.io/gorm"
)

const (
	EmbyAutoSTRMMaxCandidates = 256
	embyAutoSTRMMaxCandidates = EmbyAutoSTRMMaxCandidates
	EmbyAutoSTRMMaxDepth      = 64
	embyAutoSTRMMaxDepth      = EmbyAutoSTRMMaxDepth
	EmbyAutoSTRMMaxBytes      = 64 << 10
	embyAutoSTRMMaxBytes      = EmbyAutoSTRMMaxBytes
)

// EmbySTRMObservation 记录单次受控本地 STRM 文件读取后的校验指纹与文件元信息。
type EmbySTRMObservation struct {
	Digest   string
	FileInfo os.FileInfo
	RootInfo os.FileInfo
}

// EmbyPreparedSTRMReference 只在本次准备和提交之间使用，不持久化原始 STRM 内容。
type EmbyPreparedSTRMReference struct {
	Source      EmbySnapshotSource
	Reference   EmbySTRMReference
	Observation EmbySTRMObservation
}

// EmbyLocalFilePath 校验并规范化本地绝对文件路径。
func EmbyLocalFilePath(value string) (string, bool) {
	return embyLocalFilePath(value)
}

func embyLocalFilePath(value string) (string, bool) {
	if !filepath.IsAbs(value) || os.IsPathSeparator(value[len(value)-1]) {
		return "", false
	}
	if _, _, err := normalizeEmbyMappingPath(value); err != nil {
		return "", false
	}
	return filepath.Clean(value), true
}

// EmbyLocalFilePathsMatch 判断两个本地文件路径在当前平台下是否指向同一路径。
func EmbyLocalFilePathsMatch(left, right string) bool {
	return embyLocalFilePathsMatch(left, right)
}

func embyLocalFilePathsMatch(left, right string) bool {
	if left == right {
		return true
	}
	if runtime.GOOS != "windows" {
		return false
	}
	leftPath, leftOK := embyLocalFilePath(left)
	rightPath, rightOK := embyLocalFilePath(right)
	return leftOK && rightOK && leftPath == rightPath
}

// EmbyLocalFilePathRepresentations 返回用于账本查询的本地路径多表示形式（Windows 兼容正反斜杠）。
func EmbyLocalFilePathRepresentations(value string) []string {
	return embyLocalFilePathRepresentations(value)
}

func embyLocalFilePathRepresentations(value string) []string {
	values := []string{value}
	if runtime.GOOS == "windows" {
		if local, ok := embyLocalFilePath(value); ok {
			for _, candidate := range []string{local, filepath.ToSlash(local)} {
				if !slices.Contains(values, candidate) {
					values = append(values, candidate)
				}
			}
		}
	}
	return values
}

// LoadPathConfig 按媒体服务器类型加载并缓存路径映射配置。
func (c *EmbyDirectoryEvidenceCollector) LoadPathConfig(ctx context.Context, kind MediaServerType) (*MediaServerConfig, error) {
	if err := c.loadPathConfig(ctx, kind); err != nil {
		return nil, err
	}
	return c.pathConfig, nil
}

// CachedSTRMRoots 读取当前准备周期内缓存的候选同步根目录列表。
func (c *EmbyDirectoryEvidenceCollector) CachedSTRMRoots(key string) ([]SyncPath, bool) {
	if c.strmRoots == nil {
		return nil, false
	}
	roots, ok := c.strmRoots[key]
	return roots, ok
}

// SetCachedSTRMRoots 写入当前准备周期内缓存的候选同步根目录列表。
func (c *EmbyDirectoryEvidenceCollector) SetCachedSTRMRoots(key string, roots []SyncPath) {
	if c.strmRoots == nil {
		c.strmRoots = map[string][]SyncPath{}
	}
	c.strmRoots[key] = roots
}

// FreezeEmbySnapshotSources 冻结快照中的全部媒体来源引用，供 STRM 自动探测与提交核验复用。
func FreezeEmbySnapshotSources(tx *gorm.DB, snapshot EmbyItemSnapshot, files []EmbyFrozenFile) ([]EmbySnapshotSource, error) {
	return freezeEmbySnapshotSources(tx, snapshot, files)
}

// EmbyAutoSTRMReference 构造自动探测命中的受管 STRM 引用描述。
func EmbyAutoSTRMReference(embyPath, localPath string, root SyncPath, accountIdentity string) EmbySTRMReference {
	return embyAutoSTRMReference(embyPath, localPath, root, accountIdentity)
}

// ValidateEmbyAutoSTRMReference 校验自动探测到的 STRM 引用与当前同步根配置是否仍然一致。
func ValidateEmbyAutoSTRMReference(config *MediaServerConfig, reference EmbySTRMReference, root SyncPath, accountIdentity string) error {
	return validateEmbyAutoSTRMReference(config, reference, root, accountIdentity)
}

// LoadEmbyApplyRoot 读取同步根配置记录。
func LoadEmbyApplyRoot(tx *gorm.DB, id uint) (SyncPath, error) {
	return loadEmbyApplyRoot(tx, id)
}

// EmbySourceURL 解析媒体来源 URL 及其查询参数。
func EmbySourceURL(raw string) (*url.URL, url.Values, bool) {
	return embySourceURL(raw)
}

// EmbySourceAccountHint 从媒体来源路径提取来源类型、账号与对象查找键提示。
func EmbySourceAccountHint(source EmbySnapshotSource) (SourceType, string, string, bool) {
	return embySourceAccountHint(source)
}

// SyncFileLookupKey 返回同步文件在媒体服务器侧对应的唯一查找键。
func SyncFileLookupKey(file SyncFile) string {
	return syncFileLookupKey(file)
}

// EmbyDigest 计算规范化结构数据的稳定摘要，用于去重与防篡改校验。
func EmbyDigest(value any) string {
	return embyDigest(value)
}

// InferEmbyPathMapping 从媒体服务器路径与本地根/路径反推路径映射关系。
func InferEmbyPathMapping(embyPath, localRoot, localPath string) (EmbyPathMapping, bool) {
	return inferEmbyPathMapping(embyPath, localRoot, localPath)
}

// NormalizeEmbyMappingPath 规范化 Emby/Jellyfin 路径映射中的路径表示。
func NormalizeEmbyMappingPath(value string) (string, bool, error) {
	return normalizeEmbyMappingPath(value)
}

func (c *EmbyDirectoryEvidenceCollector) prepareSTRMReferences(ctx context.Context, snapshot *EmbyItemSnapshot, files []EmbyFrozenFile) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.PrepareSTRMReferences != nil {
		return hooks.PrepareSTRMReferences(ctx, c, snapshot, files)
	}
	snapshot.preparedSTRMReferences = nil
	return nil
}

func readEmbyAutoSTRM(reference EmbySTRMReference) (string, EmbySTRMObservation, error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ReadEmbyAutoSTRM != nil {
		return hooks.ReadEmbyAutoSTRM(reference)
	}
	return "", EmbySTRMObservation{}, ErrEmbyDeleteUnverified
}

func validatePreparedEmbySTRMReference(tx *gorm.DB, config *MediaServerConfig, source EmbySnapshotSource, prepared EmbyPreparedSTRMReference) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ValidatePreparedSTRMReference != nil {
		return hooks.ValidatePreparedSTRMReference(tx, config, source, prepared)
	}
	return ErrEmbySnapshotStale
}

// RecoverJellyfinSTRMSources 补回误报的受管 STRM；返回是否有已知受管来源未能核验。
func (c *EmbyDirectoryEvidenceCollector) RecoverJellyfinSTRMSources(ctx context.Context, snapshot *EmbyItemSnapshot) (unresolvedManaged bool, err error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RecoverJellyfinSTRMSources != nil {
		return hooks.RecoverJellyfinSTRMSources(ctx, c, snapshot)
	}
	return false, nil
}
