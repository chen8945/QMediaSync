package syncstrm

import (
	"fmt"
	"os"
	"path/filepath"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func (s *SyncStrm) checkPathExists(path string) bool {
	return helpers.PathExists(path)
}

// 获取本地根目录
func (s *SyncStrm) GetLocalBaseDir() string {
	return s.pathResolver().LocalBaseDir()
}

func (s *SyncStrm) MakeFullLocalPath(file *models.SyncFile) string {
	if file == nil {
		return ""
	}
	if file.LocalFilePath != "" {
		return file.LocalFilePath
	}
	resolver := s.pathResolver()
	if file.SourceType != "" {
		resolver.SourceType = file.SourceType
	}
	localPath, _ := resolver.ResolveLocalPath(file.RemoteDirPath, file.FileName, file.IsVideo, nil, "")
	return localPath
}

func (s *SyncStrm) isProtectedLocalRootDir(dir string) bool {
	if dir == "" {
		return false
	}
	dirKey := strmTargetKey(normalizedScanPath(dir))
	if s.TargetPath != "" && dirKey == strmTargetKey(normalizedScanPath(s.TargetPath)) {
		return true
	}
	if baseDir := s.GetLocalBaseDir(); baseDir != "" && dirKey == strmTargetKey(normalizedScanPath(baseDir)) {
		return true
	}
	return false
}

func (s *SyncStrm) removeLocalFile(filePath string, removedFileParents map[string]bool) error {
	if err := s.Context.Err(); err != nil {
		return err
	}
	if s.cleanupProtected(filePath, false) {
		return nil
	}
	if err := os.Remove(filePath); err != nil {
		return fmt.Errorf("删除文件失败：%w", err)
	}
	if removedFileParents != nil {
		removedFileParents[strmTargetKey(normalizedScanPath(filepath.Dir(filePath)))] = true
	}
	s.Logger.Infof("删除文件成功：%s", filePath)
	return nil
}

// removeEmptyLocalDirs 在遍历成功后从子目录向父目录收尾，保留之后新增的失败保护。
func (s *SyncStrm) removeEmptyLocalDirs(dirs []string, removedFileParents map[string]bool) error {
	var nonEmptyDirs int
	defer func() {
		if nonEmptyDirs > 0 {
			s.Logger.Infof("已保留非空目录：%d 个", nonEmptyDirs)
		}
	}()
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := s.Context.Err(); err != nil {
			return err
		}
		dir := dirs[i]
		if !s.Config.DelEmptyLocalDir || s.missingCleanupReason != "" {
			s.Logger.Debugf("当前设置不允许删除空目录，跳过本地目录 %s", dir)
			continue
		}
		if s.isProtectedLocalRootDir(dir) {
			s.Logger.Debugf("跳过本地同步根目录，不允许删除：%s", dir)
			continue
		}
		if s.cleanupProtected(dir, true) {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			s.Logger.Warnf("读取目录 %s 的文件列表失败：%v", dir, err)
			s.recordScanFailure(s.remotePathForLocal(dir), err)
			continue
		}
		if len(entries) != 0 {
			nonEmptyDirs++
			s.Logger.Debugf("本地目录 %s 不是空目录，跳过删除", dir)
			continue
		}
		if err := s.Context.Err(); err != nil {
			return err
		}
		if s.cleanupProtected(dir, true) {
			continue
		}
		if err := os.Remove(dir); err != nil {
			s.Logger.Warnf("删除空目录失败：local_path=%s，错误=%v", dir, err)
			s.recordScanFailure(s.remotePathForLocal(dir), err)
			continue
		}
		s.Logger.Infof("删除空目录成功：%s", dir)
		// 原本已空或仅因子目录删除变空的目录，保留本轮确认的远端账本。
		if !removedFileParents[strmTargetKey(normalizedScanPath(dir))] {
			continue
		}
		file, err := s.memSyncCache.GetByLocalPath(dir)
		if err != nil || file == nil {
			s.Logger.Warnf("查询空目录对应的网盘记录失败：%s，%v", dir, err)
			continue
		}
		if err := s.memSyncCache.DeleteByFileId(file.GetFileId()); err != nil {
			s.Logger.Warnf("删除空目录对应的网盘记录失败：%s，%v", file.GetFileId(), err)
		}
	}
	return s.Context.Err()
}

func unixSecondsToMillis(sec int64) int64 {
	if sec <= 0 {
		return 0
	}
	return helpers.UnixSecondsToMillis(sec)
}
