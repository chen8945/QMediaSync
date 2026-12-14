package syncstrm

import (
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"strings"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

// StrmPathResolver 是全站唯一的 STRM 远程/本地路径归一化、目标路径计算、字幕/元数据路径映射与越界校验核心。
// 115 来源严格保留原始路径和文件名中的首尾空格与字面分隔符语义。
type StrmPathResolver struct {
	SourceType   models.SourceType
	SourcePath   string
	TargetPath   string
	Root115Parts []cloudtypes.PathSegment
	Local115Root string
}

// NewStrmPathResolver 构造 STRM 路径解析器。
func NewStrmPathResolver(sourceType models.SourceType, sourcePath, targetPath string, root115Parts []cloudtypes.PathSegment) StrmPathResolver {
	r := StrmPathResolver{
		SourceType:   sourceType,
		SourcePath:   sourcePath,
		TargetPath:   targetPath,
		Root115Parts: root115Parts,
	}
	if sourceType == models.SourceType115 && len(root115Parts) > 0 {
		_, local := local115ParentPath(root115Parts)
		r.Local115Root = filepath.ToSlash(filepath.Join(targetPath, local))
	}
	return r
}

// NormalizeRemotePath 归一化云盘远端路径，保留 115 目录名和文件名中的首尾空格。
func NormalizeRemotePath(value string) string {
	// 首尾空格可能属于真实目录名，不能在范围校验或目录身份比较时移除。
	value = strings.ReplaceAll(value, "\\", "/")
	if value == "" {
		return ""
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	return pathpkg.Clean(value)
}

// NormalizeRemotePathForSource 按存储来源归一化远端路径；local 保留平台绝对路径，其余来源保留空格并统一前导斜杠。
func NormalizeRemotePathForSource(sourceType models.SourceType, value string) string {
	if value == "" {
		return ""
	}
	if sourceType == models.SourceTypeLocal {
		cleaned := filepath.ToSlash(filepath.Clean(value))
		if runtime.GOOS != "windows" && !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
		return cleaned
	}
	return NormalizeRemotePath(value)
}

// RemotePathWithin 判断云盘远端路径是否位于指定基准目录子树内。
func RemotePathWithin(remotePath, basePath string) bool {
	remotePath = NormalizeRemotePath(remotePath)
	basePath = NormalizeRemotePath(basePath)
	if remotePath == "" || basePath == "" {
		return false
	}
	if basePath == "/" {
		return strings.HasPrefix(remotePath, "/")
	}
	return remotePath == basePath || strings.HasPrefix(remotePath, basePath+"/")
}

// RemotePathWithinForSource 按来源判断远端路径是否在基准目录子树内。
func RemotePathWithinForSource(sourceType models.SourceType, remotePath, basePath string) bool {
	if sourceType == models.SourceTypeLocal {
		if remotePath == "" || basePath == "" {
			return false
		}
		normRemote := NormalizeRemotePathForSource(sourceType, remotePath)
		normBase := NormalizeRemotePathForSource(sourceType, basePath)
		if runtime.GOOS == "windows" {
			normRemote = helpers.WindowsPathKey(normRemote)
			normBase = helpers.WindowsPathKey(normBase)
		}
		if normBase == "/" {
			return strings.HasPrefix(normRemote, "/")
		}
		return normRemote == normBase || strings.HasPrefix(normRemote, strings.TrimSuffix(normBase, "/")+"/")
	}
	return RemotePathWithin(remotePath, basePath)
}

// SplitRemotePath 将完整远端路径拆分为 (父目录, 文件名)，对 115 保留首尾空格。
func SplitRemotePath(sourceType models.SourceType, fullRemotePath string) (dirPath, fileName string) {
	if fullRemotePath == "" {
		return "", ""
	}
	if sourceType == models.SourceTypeLocal {
		cleaned := NormalizeRemotePathForSource(sourceType, fullRemotePath)
		idx := strings.LastIndex(cleaned, "/")
		if idx < 0 {
			return "", cleaned
		}
		if idx == 0 {
			return "/", cleaned[1:]
		}
		dir := cleaned[:idx]
		// Windows 盘符根如 C:/movie.mkv -> dir="C:/", fileName="movie.mkv"
		if len(dir) == 2 && dir[1] == ':' {
			dir += "/"
		}
		return dir, cleaned[idx+1:]
	}
	normalized := strings.ReplaceAll(fullRemotePath, "\\", "/")
	if normalized == "/" {
		return "/", ""
	}
	normalized = strings.TrimRight(normalized, "/")
	if normalized == "" {
		return "/", ""
	}
	idx := strings.LastIndex(normalized, "/")
	if idx < 0 {
		return "/", normalized
	}
	if idx == 0 {
		return "/", normalized[1:]
	}
	return NormalizeRemotePath(normalized[:idx]), normalized[idx+1:]
}

// JoinRemotePath 按存储来源拼接父目录与文件名，115 保留原始名称空格与字面分隔符。
func JoinRemotePath(sourceType models.SourceType, dirPath, fileName string) string {
	switch sourceType {
	case models.SourceType115:
		return helpers.Join115RemotePath(dirPath, fileName)
	case models.SourceTypeLocal:
		if dirPath == "" {
			return filepath.ToSlash(fileName)
		}
		return filepath.ToSlash(filepath.Join(dirPath, fileName))
	default:
		if dirPath == "" || dirPath == "." {
			return fileName
		}
		if dirPath == "/" {
			return "/" + fileName
		}
		return strings.TrimSuffix(strings.ReplaceAll(dirPath, "\\", "/"), "/") + "/" + fileName
	}
}

// LocalBaseDir 计算当前同步根对应的本地 STRM 根目录。
func (r StrmPathResolver) LocalBaseDir() string {
	if r.SourceType == models.SourceType115 && r.Local115Root != "" {
		return r.Local115Root
	}
	if r.SourceType == models.SourceTypeLocal {
		return filepath.ToSlash(r.TargetPath)
	}
	fullPath := filepath.Join(r.TargetPath, r.SourcePath)
	if r.SourceType == models.SourceType115 {
		fullPath = filepath.Join(r.TargetPath, helpers.Local115Path(r.SourcePath))
	}
	return filepath.ToSlash(fullPath)
}

// match115RootPrefix 先按原始根路径匹配以保留后缀中的字面反斜杠，未命中时再按归一化路径回退匹配。
func match115RootPrefix(sourcePath, remote string) (suffix string, matched bool) {
	root := strings.TrimPrefix(sourcePath, "/")
	trimmed := strings.TrimPrefix(remote, "/")
	if root != "" {
		if trimmed == root {
			return "", true
		}
		if tail, within := strings.CutPrefix(trimmed, root+"/"); within {
			return tail, true
		}
	}
	normRoot := strings.TrimPrefix(NormalizeRemotePath(sourcePath), "/")
	if normRoot == "" {
		return "", false
	}
	normRemote := strings.TrimPrefix(NormalizeRemotePath(remote), "/")
	if normRemote == normRoot {
		return "", true
	}
	if tail, within := strings.CutPrefix(normRemote, normRoot+"/"); within {
		return tail, true
	}
	return "", false
}

// Local115ParentForRemote 将 115 远端父路径映射为本地相对父目录。
func (r StrmPathResolver) Local115ParentForRemote(remote string) string {
	if len(r.Root115Parts) > 0 {
		if suffix, matched := match115RootPrefix(r.SourcePath, remote); matched {
			_, local := local115ParentPath(r.Root115Parts)
			if suffix == "" {
				return local
			}
			return filepath.ToSlash(filepath.Join(local, helpers.Local115Path(suffix)))
		}
	}
	return helpers.Local115Path(remote)
}

// ResolveLocalPath 根据远端父目录、文件名与类型计算本地 STRM 或字幕/元数据目标路径。
func (r StrmPathResolver) ResolveLocalPath(remoteDirPath, fileName string, isVideo bool, remotePaths []cloudtypes.PathSegment, local115Parent string) (localPath string, mapped115 bool) {
	resolvedName := fileName
	if isVideo {
		ext := filepath.Ext(resolvedName)
		baseName := strings.TrimSuffix(resolvedName, ext)
		resolvedName = baseName + ".strm"
	}
	parent := remoteDirPath
	if r.SourceType == models.SourceType115 {
		localName := helpers.Local115Name(resolvedName)
		mapped115 = localName != resolvedName
		resolvedName = localName
		switch {
		case local115Parent != "":
			parent = local115Parent
		case len(remotePaths) > 0:
			_, parent = local115ParentPath(remotePaths)
		default:
			parent = r.Local115ParentForRemote(parent)
		}
		mapped115 = mapped115 || parent != remoteDirPath && parent != strings.TrimPrefix(remoteDirPath, "/")
	}
	fullPath := filepath.Join(r.TargetPath, parent, resolvedName)
	if r.SourceType == models.SourceTypeLocal {
		relPath, err := filepath.Rel(r.SourcePath, remoteDirPath)
		if err != nil {
			return "", false
		}
		fullPath = filepath.Join(r.TargetPath, relPath, resolvedName)
	}
	return filepath.ToSlash(fullPath), mapped115
}

// ResolveSubtitleOrMetaPath 计算字幕或元数据文件在本地 STRM 目录下的目标路径。
func (r StrmPathResolver) ResolveSubtitleOrMetaPath(remoteDirPath, fileName string, remotePaths []cloudtypes.PathSegment, local115Parent string) (string, bool) {
	return r.ResolveLocalPath(remoteDirPath, fileName, false, remotePaths, local115Parent)
}

// ResolveFileLocalPath 计算并缓存 SyncFileCache 的本地目标路径。
func (r StrmPathResolver) ResolveFileLocalPath(file *SyncFileCache) string {
	if file == nil {
		return ""
	}
	if file.LocalFilePath != "" {
		return file.LocalFilePath
	}
	resolver := r
	if resolver.SourceType == "" {
		resolver.SourceType = file.SourceType
	}
	if resolver.SourceType == models.SourceType115 && file.local115Parent == "" && len(file.Paths) > 0 {
		_, parent := local115ParentPath(file.Paths)
		file.local115Parent = parent
	}
	localPath, mapped := resolver.ResolveLocalPath(file.GetPath(), file.FileName, file.IsVideo, file.Paths, file.local115Parent)
	if resolver.SourceType == models.SourceType115 {
		file.mapped115 = mapped
	}
	file.LocalFilePath = localPath
	return file.LocalFilePath
}

// StrmQueryPathValue 按 add_path 模式计算 STRM URL 中的 path 参数值：
// 1 = 完整远端路径，2 = 仅文件名，3 或其他 = 不附带 path。
func StrmQueryPathValue(addPathMode int, remoteFullPath, fileName string) string {
	switch addPathMode {
	case 1:
		return remoteFullPath
	case 2:
		return fileName
	default:
		return ""
	}
}

// MatchedMetadataNames 返回与视频文件强相关的同名元数据及缩略图文件名集合。
func MatchedMetadataNames(videoName string, metaExt []string) map[string]bool {
	base := strings.TrimSuffix(videoName, filepath.Ext(videoName))
	names := make(map[string]bool, len(metaExt)*2)
	for _, ext := range metaExt {
		ext = strings.TrimSpace(ext)
		if ext == "" {
			continue
		}
		names[base+ext] = true
		names[base+"-thumb"+ext] = true
	}
	return names
}

// EnsureLocalPathWithinRoot 校验目标本地路径在解析软链接后严格位于给定根目录内部。
func EnsureLocalPathWithinRoot(rootPath, targetPath string) error {
	if rootPath == "" || targetPath == "" {
		return errors.New("STRM 目标根路径或文件路径为空")
	}
	resolvedRoot, err := syncscope.ResolveLocalPath(rootPath)
	if err != nil {
		return fmt.Errorf("无法确定 STRM 根目录：%w", err)
	}
	return EnsureLocalPathWithinResolvedRoot(resolvedRoot, targetPath)
}

// EnsureLocalPathWithinResolvedRoot 校验目标本地路径在解析软链接后严格位于已解析根目录内部。
func EnsureLocalPathWithinResolvedRoot(resolvedRoot, targetPath string) error {
	if resolvedRoot == "" || targetPath == "" {
		return errors.New("STRM 目标根路径或文件路径为空")
	}
	resolvedTarget, err := syncscope.ResolveLocalPath(targetPath)
	if err != nil {
		return fmt.Errorf("无法确定 STRM 文件路径：%w", err)
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil {
		return fmt.Errorf("检查 STRM 文件路径失败：%w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("文件路径超出 STRM 目录：%s", resolvedTarget)
	}
	return nil
}
