package syncstrm

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

func (s *SyncStrm) acquireScope() error {
	if s.TmpSyncPath {
		waitedForScope := false
		for {
			scope := s.manualScope()
			root, err := syncscope.ResolveLocalPath(scope.LocalPath)
			if err != nil {
				return err
			}
			scope.LocalPath = root
			release, waited, err := syncscope.AcquireObserved(s.Context, scope)
			if err != nil {
				return err
			}
			waitedForScope = waitedForScope || waited
			current, err := syncscope.ResolveLocalPath(s.manualScope().LocalPath)
			if err != nil {
				release()
				return err
			}
			if current != root {
				release()
				continue
			}
			s.scopeRelease, s.scopeLocalRoot = release, root
			if waitedForScope {
				s.preparedManualFile = nil
			}
			return nil
		}
	}
	syncPath, release, err := models.AcquireSyncPathScope(s.Context, s.SyncPathId)
	if err != nil {
		return fmt.Errorf("等待同步目录失败：%w", err)
	}
	s.scopeRelease = release
	s.scopeLocalRoot = syncPath.ScopeLocalRoot
	if syncPath.AccountId != s.Account.ID || syncPath.SourceType != s.Account.SourceType ||
		!sameSourceDirectory(syncPath.RemotePath, s.SourcePath) ||
		filepath.Clean(syncPath.LocalPath) != filepath.Clean(s.TargetPath) {
		return fmt.Errorf("同步目录的路径或账号已变更，请重新启动同步")
	}
	// 等待期间上一轮可能已完成，设置也可能被修改，不能继续使用旧值。
	configsettings.LoadSettings()
	config := configFromSyncPath(syncPath)
	if (s.Account.SourceType == models.SourceType115 || s.Account.SourceType == models.SourceTypeBaiduPan) && config.StrmBaseUrl == "" {
		return fmt.Errorf("同步目录未配置 STRM 直连地址")
	}
	if err := config.compileExcludeNameRegexes(); err != nil {
		return err
	}
	if s.ForceFullSync && !syncPath.IsFullSync {
		if err := syncPath.SetIsFullSyncContext(s.Context, true); err != nil {
			return fmt.Errorf("记录本次全量同步意图失败：%w", err)
		}
	}
	s.Config = config
	s.LastSyncAt, s.FullSync = syncPath.LastSyncAt, syncPath.IsFullSync || s.ForceFullSync
	s.SourcePathId = syncPath.BaseCid
	s.rootEvidenceBaseID = syncPath.BaseCid
	if s.prepared115Root != nil && (s.prepared115Root.FileId != syncPath.BaseCid && s.prepared115BaseID != syncPath.BaseCid ||
		len(syncPath.RootPathParts) > 0 && !models.Same115RootNames(syncPath.RootPathParts, detail115RootParts(s.prepared115Root))) {
		s.prepared115Root = nil
		s.SourcePath = syncPath.RemotePath
	}
	s.set115RootContext(syncPath)
	return nil
}

func (s *SyncStrm) manualScope() syncscope.Scope {
	sourcePath := s.SourcePath
	if s.IsFile {
		sourcePath = filepath.Dir(sourcePath)
	}
	syncPath := models.SyncPath{
		SourceType: s.Account.SourceType, AccountId: s.Account.ID,
		RemotePath: sourcePath, LocalPath: s.TargetPath,
	}
	if len(s.root115Parts) > 0 {
		syncPath.BaseCid = s.SourcePathId
		_ = syncPath.Set115RootPaths(s.root115Parts)
	}
	scope := syncPath.Scope()
	if file := s.preparedManualFile; s.IsFile && file != nil {
		scope.RemotePath = file.GetPath()
		scope.LocalPath = filepath.Dir(file.GetLocalFilePath(s.TargetPath, s.SourcePath))
	} else if s.IsFile && s.Account.SourceType == models.SourceTypeLocal {
		// 本地单文件按现有相对路径规则输出到目标的上一级目录。
		scope.LocalPath = filepath.Dir(s.TargetPath)
	}
	return scope
}

func (s *SyncStrm) prepareManualFile() (*SyncFileCache, error) {
	for {
		if err := s.Context.Err(); err != nil {
			return nil, err
		}
		file := s.preparedManualFile
		if file == nil {
			var err error
			file, err = s.SyncDriver.DetailByFileId(s.Context, s.SourcePathId)
			if err != nil {
				s.Sync.Logger.Errorf("获取文件 %s 详情失败：错误类型=%T", s.SourcePath, err)
				return nil, err
			}
			if file == nil {
				return nil, fmt.Errorf("文件详情为空：%s", s.SourcePath)
			}
		}
		if s.scopeRelease != nil {
			parent := filepath.Dir(s.SourcePath)
			if file.SourceType == models.SourceType115 {
				if rawParent, ok := strings.CutSuffix(s.SourcePath, "/"+file.FileName); ok {
					parent = rawParent
				}
			}
			if !sameSourceDirectory(parent, file.GetPath()) {
				return nil, fmt.Errorf("文件所在目录已变更，请重新生成 STRM：%s", file.GetFullRemotePath())
			}
		}
		if file.SourceType == models.SourceType115 && s.preparedManualFile == nil {
			s.preparedManualFile = file
			if s.TmpSyncPath && s.scopeRelease != nil {
				root, err := syncscope.ResolveLocalPath(s.manualScope().LocalPath)
				if err != nil {
					return nil, err
				}
				if root != s.scopeLocalRoot {
					s.releaseScope()
					if err := s.acquireScope(); err != nil {
						return nil, err
					}
					if s.preparedManualFile == nil {
						continue
					}
				}
			}
		}
		return file, nil
	}
}

func sameSourceDirectory(left, right string) bool {
	return path.Clean("/"+filepath.ToSlash(left)) == path.Clean("/"+filepath.ToSlash(right))
}

func (s *SyncStrm) releaseScope() {
	if s.scopeRelease != nil {
		s.scopeRelease()
		s.scopeRelease = nil
		s.scopeLocalRoot = ""
	}
}
