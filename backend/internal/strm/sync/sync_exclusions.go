package syncstrm

import (
	"fmt"
	"path/filepath"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

// prepareSyncExclusions 在生成和本地核对前冻结旧记录的排除保护，不逐文件查询账本。
// 保护集合随现有后台视图移交，排除本身不产生失败或推算未遍历子树的文件数。
func (s *SyncStrm) prepareSyncExclusions() error {
	if s.exclusionsPrepared || len(s.Config.ExcludeNames) == 0 && len(s.Config.excludeNameRegexes) == 0 {
		return nil
	}
	if !s.TmpSyncPath && s.SyncPathId != 0 {
		var cursor uint
		for {
			var rows []models.SyncFile
			if err := db.Db.WithContext(s.Context).
				Where("sync_path_id = ? AND account_id = ? AND source_type = ? AND id > ?", s.SyncPathId, s.Account.ID, s.Account.SourceType, cursor).
				Order("id ASC").Limit(syncLedgerPageSize).Find(&rows).Error; err != nil {
				return fatalSyncError(fmt.Errorf("读取排除项的同步文件记录失败：%w", err))
			}
			for _, row := range rows {
				local := row.LocalFilePath
				if local == "" {
					local = s.MakeFullLocalPath(&row)
				}
				file := &SyncFileCache{FileName: row.FileName, Path: row.RemoteDirPath, ParentId: row.ParentId, SourceType: row.SourceType}
				if s.isExcludedFile(file) ||
					local != "" && (s.IsExcludeName(filepath.Base(local)) || s.localSourceExcluded(local)) {
					s.protectExcludedSyncFile(&row)
				}
			}
			if len(rows) < syncLedgerPageSize {
				break
			}
			cursor = rows[len(rows)-1].ID
		}
	}
	s.exclusionsPrepared = true
	return nil
}

func (s *SyncStrm) protectExcludedSyncFile(file *models.SyncFile) {
	local := file.LocalFilePath
	if local == "" {
		local = s.MakeFullLocalPath(file)
	}
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if s.protectedFileIDs == nil {
		s.protectedFileIDs = make(map[string]bool)
	}
	s.protectedFileIDs[file.FileId] = true
	if local == "" {
		return
	}
	local = normalizedScanPath(local)
	localKey := strmTargetKey(local)
	if s.excludedLocalPaths == nil {
		s.excludedLocalPaths = make(map[string]bool)
	}
	if s.protectedLocalPaths == nil {
		s.protectedLocalPaths = make(map[string]bool)
	}
	isDir := file.FileType == cloudtypes.TypeDir
	s.excludedLocalPaths[localKey] = s.excludedLocalPaths[localKey] || isDir
	s.protectedLocalPaths[local] = true
	if isDir {
		if s.protectedLocalDirectories == nil {
			s.protectedLocalDirectories = make(map[string]bool)
		}
		s.protectedLocalDirectories[local] = true
	}
}

// localSourceExcluded 同时检查当前名称和旧源文件到本地目标的映射，如 movie.mkv → movie.strm。
func (s *SyncStrm) localSourceExcluded(local string) bool {
	if s.sync115 != nil && s.sync115.hasMappedPaths && s.memSyncCache != nil {
		if file, _ := s.memSyncCache.GetByLocalPath(filepath.ToSlash(local)); file != nil {
			return s.isExcludedFile(file) || file.FileType != cloudtypes.TypeDir && s.IsExcludeName(filepath.Base(local))
		}
		if directory, relative := s.mapped115LocalDirectory(local); directory != nil {
			return s.isExcludedFile(directory) || s.isExcludedPathNames(relative)
		}
	}
	return s.IsExcludePath(s.remotePathForLocal(local))
}

func (s *SyncStrm) localPathExcluded(local string) bool {
	if s.localSourceExcluded(local) {
		return true
	}
	local = normalizedScanPath(local)
	localKey := strmTargetKey(local)
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if len(s.excludedLocalPaths) == 0 {
		return false
	}
	if _, excluded := s.excludedLocalPaths[localKey]; excluded {
		return true
	}
	for parent := filepath.Dir(local); ; parent = filepath.Dir(parent) {
		if s.excludedLocalPaths[strmTargetKey(normalizedScanPath(parent))] {
			return true
		}
		if next := filepath.Dir(parent); next == parent {
			return false
		}
	}
}
