package syncstrm

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/models"
)

// FilterDecision 表示单个文件经过 FilterEvaluator 评估后的结果。
type FilterDecision struct {
	Allowed    bool
	IsVideo    bool
	IsMeta     bool
	SkipReason string
}

// FilterEvaluator 是全站唯一的 STRM 文件过滤与排除规则评估器，
// 统一求值 min_video_size_bytes、video_ext、meta_ext、exclude_name 和 exclude_name_regex。
type FilterEvaluator struct {
	MinVideoSizeBytes  int64
	EnableDownloadMeta bool
	VideoExts          []string
	MetaExts           []string
	ExcludeNames       []string
	ExcludeRegexes     []*regexp.Regexp
	SourceType         models.SourceType
	SourcePath         string
	Root115Parts       []cloudtypes.PathSegment
}

// NewFilterEvaluator 根据 STRM 配置构造并编译过滤评估器。
func NewFilterEvaluator(cfg SyncStrmConfig, sourceType models.SourceType, sourcePath string, root115Parts []cloudtypes.PathSegment) (*FilterEvaluator, error) {
	if err := cfg.compileExcludeNameRegexes(); err != nil {
		return nil, err
	}
	return newFilterEvaluatorCompiled(cfg, sourceType, sourcePath, root115Parts), nil
}

func buildFilterEvaluator(cfg *SyncStrmConfig, sourceType models.SourceType, sourcePath string, root115Parts []cloudtypes.PathSegment) FilterEvaluator {
	regexes := cfg.excludeNameRegexes
	if len(regexes) == 0 && len(cfg.ExcludeNameRegexes) > 0 {
		// 兼容直接字面量构造 SyncStrmConfig 的场景，按缓存惰性编译有效正则。
		compiled := make([]*regexp.Regexp, 0, len(cfg.ExcludeNameRegexes))
		for _, pattern := range cfg.ExcludeNameRegexes {
			if pattern == "" {
				continue
			}
			if expr, err := cachedExcludeNameRegexp(pattern); err == nil {
				compiled = append(compiled, expr)
			}
		}
		regexes = compiled
	}
	return FilterEvaluator{
		MinVideoSizeBytes:  cfg.MinVideoSizeBytes,
		EnableDownloadMeta: cfg.EnableDownloadMeta > 0,
		VideoExts:          cfg.VideoExt,
		MetaExts:           cfg.MetaExt,
		ExcludeNames:       cfg.ExcludeNames,
		ExcludeRegexes:     regexes,
		SourceType:         sourceType,
		SourcePath:         sourcePath,
		Root115Parts:       root115Parts,
	}
}

func newFilterEvaluatorCompiled(cfg SyncStrmConfig, sourceType models.SourceType, sourcePath string, root115Parts []cloudtypes.PathSegment) *FilterEvaluator {
	eval := buildFilterEvaluator(&cfg, sourceType, sourcePath, root115Parts)
	return &eval
}

// EffectiveMinVideoSizeBytes 返回以字节为单位的有效视频最小体积门槛。
func (f *FilterEvaluator) EffectiveMinVideoSizeBytes() int64 {
	if f == nil || f.MinVideoSizeBytes <= 0 {
		return 0
	}
	return f.MinVideoSizeBytes
}

// IsVideoExt 判断文件名扩展名是否属于配置的视频扩展名。
func (f *FilterEvaluator) IsVideoExt(filename string) bool {
	if f == nil || len(f.VideoExts) == 0 {
		return false
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		return false
	}
	for _, allowed := range f.VideoExts {
		if strings.ToLower(allowed) == ext {
			return true
		}
	}
	return false
}

// IsMetaExt 判断文件名扩展名是否属于配置的元数据/字幕扩展名。
func (f *FilterEvaluator) IsMetaExt(filename string) bool {
	if f == nil || len(f.MetaExts) == 0 {
		return false
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		return false
	}
	for _, allowed := range f.MetaExts {
		if strings.ToLower(allowed) == ext {
			return true
		}
	}
	return false
}

// IsExcludedName 判断单个文件或目录名称是否命中精确排除或正则排除规则。
func (f *FilterEvaluator) IsExcludedName(filename string) bool {
	if f == nil {
		return false
	}
	if len(f.ExcludeNames) > 0 {
		lower := strings.ToLower(filename)
		if slices.Contains(f.ExcludeNames, lower) {
			return true
		}
		for _, excluded := range f.ExcludeNames {
			if strings.ToLower(excluded) == lower {
				return true
			}
		}
	}
	for _, expression := range f.ExcludeRegexes {
		if expression != nil && expression.MatchString(filename) {
			return true
		}
	}
	return false
}

// IsExcludedPath 判断远端路径（含 115 播放临时目录与祖先组件）是否被排除。
func (f *FilterEvaluator) IsExcludedPath(remotePath string) bool {
	if f == nil {
		return false
	}
	if f.SourceType == models.SourceType115 && cloudtypes.IsV115PlaybackPath(remotePath) {
		return true
	}
	if len(f.ExcludeNames) == 0 && len(f.ExcludeRegexes) == 0 {
		return false
	}
	if len(f.Root115Parts) > 0 {
		root, candidate := strings.TrimPrefix(f.SourcePath, "/"), strings.TrimPrefix(remotePath, "/")
		tail, within := strings.CutPrefix(candidate, root+"/")
		if candidate == root || within {
			for _, part := range f.Root115Parts {
				if part.FileId != "0" && f.IsExcludedName(part.Name) {
					return true
				}
			}
			if candidate == root {
				return false
			}
			remotePath = tail
		}
	}
	return f.IsExcludedPathNames(remotePath)
}

// IsExcludedPathNames 逐路径段检查是否存在被排除的目录或文件名称。
func (f *FilterEvaluator) IsExcludedPathNames(pathValue string) bool {
	if f == nil || (len(f.ExcludeNames) == 0 && len(f.ExcludeRegexes) == 0) {
		return false
	}
	for part := range strings.SplitSeq(filepath.ToSlash(pathValue), "/") {
		if part == "" || part == "." || part == ".." {
			continue
		}
		if f.IsExcludedName(part) {
			return true
		}
	}
	return false
}

// IsExcluded115Parts 按 115 原始目录组件逐级检查排除规则。
func (f *FilterEvaluator) IsExcluded115Parts(remote string, parts []cloudtypes.PathSegment) bool {
	if len(parts) == 0 {
		return f.IsExcludedPath(remote)
	}
	if cloudtypes.IsV115PlaybackPath(remote) {
		return true
	}
	if f == nil || (len(f.ExcludeNames) == 0 && len(f.ExcludeRegexes) == 0) {
		return false
	}
	for _, part := range parts {
		if part.FileId != "0" && f.IsExcludedName(part.Name) {
			return true
		}
	}
	return false
}

// EvaluateFile 对文件执行完整的排除、类型与大小评估。
func (f *FilterEvaluator) EvaluateFile(file *SyncFileCache) FilterDecision {
	if file == nil {
		return FilterDecision{Allowed: false, SkipReason: "文件为空"}
	}
	if f.IsExcludedName(file.FileName) {
		return FilterDecision{Allowed: false, SkipReason: "文件名称或父目录被排除"}
	}
	if file.SourceType == models.SourceType115 {
		if file.trusted115Path {
			if file.excluded115Path {
				return FilterDecision{Allowed: false, SkipReason: "文件名称或父目录被排除"}
			}
		} else if len(file.Paths) > 0 {
			if f.IsExcluded115Parts(file.Path, file.Paths) {
				return FilterDecision{Allowed: false, SkipReason: "文件名称或父目录被排除"}
			}
		} else if f.IsExcludedPath(file.GetPath()) {
			return FilterDecision{Allowed: false, SkipReason: "文件名称或父目录被排除"}
		}
	} else if f.IsExcludedPath(file.GetPath()) {
		return FilterDecision{Allowed: false, SkipReason: "文件名称或父目录被排除"}
	}

	isVideo := f.IsVideoExt(file.FileName)
	isMeta := f.IsMetaExt(file.FileName)
	if !isVideo && !isMeta {
		return FilterDecision{Allowed: false, SkipReason: "文件不是视频或元数据"}
	}
	if isVideo && file.FileSize < f.EffectiveMinVideoSizeBytes() {
		return FilterDecision{Allowed: false, IsVideo: true, SkipReason: "视频文件小于最小大小要求"}
	}
	if isMeta && !f.EnableDownloadMeta {
		return FilterDecision{Allowed: false, IsMeta: true, SkipReason: "未启用元数据下载"}
	}
	return FilterDecision{Allowed: true, IsVideo: isVideo, IsMeta: isMeta}
}

// GenerationSkipReason 评估单文件生成/后处理阶段的跳过原因（排除规则和最小视频体积）。
func (f *FilterEvaluator) GenerationSkipReason(file *SyncFileCache, excluded bool) string {
	if excluded {
		return "文件名称或父目录被排除"
	}
	if file != nil && file.IsVideo && file.FileSize < f.EffectiveMinVideoSizeBytes() {
		return "视频文件小于最小大小要求"
	}
	return ""
}
