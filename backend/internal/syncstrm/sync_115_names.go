package syncstrm

import (
	"fmt"
	"path/filepath"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	v115open "qmediasync/internal/v115/openapi"
)

type name115Conflict struct{ target string }

func (e *name115Conflict) Error() string {
	return fmt.Sprintf("115 不同名称转换后指向同一本地路径 %q，保留相关旧文件，其他文件继续处理", e.target)
}

func same115VideoName(a, b *SyncFileCache) bool {
	return a.IsVideo && b.IsVideo && a.ParentId == b.ParentId &&
		strings.TrimSuffix(a.FileName, filepath.Ext(a.FileName)) == strings.TrimSuffix(b.FileName, filepath.Ext(b.FileName))
}

func (s *SyncStrm) isExcludedFile(file *SyncFileCache) bool {
	if s.IsExcludeName(file.FileName) {
		return true
	}
	if file.SourceType == models.SourceType115 {
		if file.trusted115Path {
			return file.excluded115Path
		}
		if len(file.Paths) > 0 {
			return s.excluded115Parts(file.Path, file.Paths)
		}
		if s.sync115 != nil && s.sync115.hasMappedPaths {
			return s.isExcluded115Directory(file.ParentId, file.Path)
		}
	}
	return s.IsExcludePath(file.GetPath())
}

func (s *SyncStrm) excluded115Parts(remote string, parts []v115open.FileDetailPath) bool {
	if len(parts) == 0 {
		return s.IsExcludePath(remote)
	}
	if helpers.IsV115PlaybackPath(remote) {
		return true
	}
	if len(s.Config.ExcludeNames) == 0 && len(s.Config.excludeNameRegexes) == 0 {
		return false
	}
	for _, part := range parts {
		if part.FileId != "0" && s.IsExcludeName(part.Name) {
			return true
		}
	}
	return false
}

// 原始节点及父 ID 已在目录响应中取得，不从拼平路径反推组件。
func (s *SyncStrm) excluded115Directory(id string, facts map[string]verified115Path) bool {
	fact := facts[id]
	if fact.exclusionsKnown {
		return fact.excluded
	}
	if helpers.IsV115PlaybackPath(fact.path) {
		return true
	}
	if len(s.Config.ExcludeNames) == 0 && len(s.Config.excludeNameRegexes) == 0 {
		return false
	}
	if fact.name == "" {
		fact.excluded = s.IsExcludePath(fact.path)
	} else {
		fact.excluded = s.IsExcludeName(fact.name)
		if !fact.excluded {
			if _, known := facts[fact.parentID]; known {
				fact.excluded = s.excluded115Directory(fact.parentID, facts)
			} else {
				fact.excluded = s.IsExcludePath(fact.parentPath)
			}
		}
	}
	fact.exclusionsKnown = true
	facts[id] = fact
	return fact.excluded
}

func (s *SyncStrm) isExcluded115Directory(id, remote string) bool {
	if s.sync115 != nil && (len(s.Config.ExcludeNames) > 0 || len(s.Config.excludeNameRegexes) > 0) {
		s.sync115.pathMu.Lock()
		defer s.sync115.pathMu.Unlock()
		for _, facts := range []map[string]verified115Path{s.sync115.paths, s.sync115.historicalPaths} {
			if fact, known := facts[id]; known && strings.TrimPrefix(fact.path, "/") == strings.TrimPrefix(remote, "/") {
				return s.excluded115Directory(id, facts)
			}
		}
	}
	return s.IsExcludePath(remote)
}

// local115ParentPath 在已有的父链上转换一次，调用方按父目录复用结果。
func local115ParentPath(parts []v115open.FileDetailPath) (remote, local string) {
	for _, part := range parts {
		if part.FileId == "0" {
			continue
		}
		previous := remote
		remote = helpers.Join115RemotePath(remote, part.Name)
		name := helpers.Local115Name(part.Name)
		if name == part.Name && local == previous {
			local = remote
		} else {
			local = filepath.ToSlash(filepath.Join(local, name))
		}
	}
	return remote, local
}

func (file *SyncFileCache) has115PathIdentity() bool {
	return file.SourceType == models.SourceType115 && file.ParentId != "" && (file.trusted115Path || len(file.Paths) > 0)
}

func restore115LocalPath(id string, facts map[string]verified115Path) string {
	fact := facts[id]
	if fact.localPath != "" {
		return fact.localPath
	}
	parent := fact.parentPath
	if _, known := facts[fact.parentID]; known {
		parent = restore115LocalPath(fact.parentID, facts)
	} else {
		parent = helpers.Local115Path(parent)
	}
	name := helpers.Local115Name(fact.name)
	if parent == fact.parentPath && name == fact.name {
		fact.localPath = fact.path
	} else {
		fact.localPath = filepath.ToSlash(filepath.Join(parent, name))
	}
	facts[id] = fact
	return fact.localPath
}

func (s *SyncStrm) remote115UploadName(local string) string {
	name := filepath.Base(local)
	if s.sync115 == nil || !s.sync115.hasMappedPaths && !s.sync115.hasMappedNames {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(local, ext)
	for _, suffix := range []string{"", "-thumb", "-poster", "-fanart", "-banner", "-landscape", "-clearlogo", "-clearart", "-disc", "-square", "-logo", "-background", "-4kbackground", "-backdrop"} {
		if !strings.HasSuffix(stem, suffix) {
			continue
		}
		owner, _ := s.memSyncCache.GetByLocalPath(filepath.ToSlash(strings.TrimSuffix(stem, suffix) + ".strm"))
		if owner != nil && owner.IsVideo && owner.SourceType == models.SourceType115 {
			return strings.TrimSuffix(owner.FileName, filepath.Ext(owner.FileName)) + suffix + ext
		}
	}
	return name
}
