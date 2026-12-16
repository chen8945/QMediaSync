package rename

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform"
)

// localRenameMu 串行化未提供原生 RenameNoReplace 平台下的检查-重命名临界区，避免同进程并发刮削 worker 竞态覆盖。
var localRenameMu sync.Mutex

func isLocalCrossDeviceError(err error) bool {
	if err == nil {
		return false
	}
	if runtime.GOOS == "windows" {
		if errno, ok := errors.AsType[syscall.Errno](err); ok && errno == 17 {
			// Windows ERROR_NOT_SAME_DEVICE (17)
			return true
		}
	} else if errors.Is(err, syscall.EXDEV) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "cross-device link") || strings.Contains(msg, "different disk drive")
}

func isLocalRenameNoReplaceUnsupported(err error) bool {
	if err == nil {
		return false
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return true
	}
	return errors.Is(err, errors.ErrUnsupported) ||
		errors.Is(err, syscall.ENOSYS) ||
		errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOTSUP)
}

func removeLocalBestEffort(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.Chmod(path, 0o600)
		_ = os.Remove(path)
	}
}

func recordedScrapeVideoTarget(mediaFile *models.ScrapeMediaFile) (status models.MediaStatus, videoFileID, videoPickCode, openListSign string, subs []*models.MediaMetaFiles) {
	if mediaFile == nil {
		return "", "", "", "", nil
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media == nil {
			return "", "", "", "", nil
		}
		if mediaFile.Media.VideoFileId == "" && len(mediaFile.Media.SubtitleFiles) == 0 && mediaFile.Media.SubtitleFileJson == "" {
			return "", "", "", "", nil
		}
		if shared, err := mediaFile.HasOtherOwnerRecord(); err != nil || shared {
			return "", "", "", "", nil
		}
		if len(mediaFile.Media.SubtitleFiles) == 0 && mediaFile.Media.SubtitleFileJson != "" {
			mediaFile.Media.DecodeJson()
		}
		return mediaFile.Media.Status, mediaFile.Media.VideoFileId, mediaFile.Media.VideoPickCode, mediaFile.Media.VideoOpenListSign, mediaFile.Media.SubtitleFiles
	}
	if mediaFile.MediaEpisode == nil {
		return "", "", "", "", nil
	}
	if mediaFile.MediaEpisode.VideoFileId == "" && len(mediaFile.MediaEpisode.SubtitleFiles) == 0 && mediaFile.MediaEpisode.SubtitleFileJson == "" {
		return "", "", "", "", nil
	}
	if shared, err := mediaFile.HasOtherOwnerRecord(); err != nil || shared {
		return "", "", "", "", nil
	}
	if len(mediaFile.MediaEpisode.SubtitleFiles) == 0 && mediaFile.MediaEpisode.SubtitleFileJson != "" {
		mediaFile.MediaEpisode.DecodeJson()
	}
	return mediaFile.MediaEpisode.Status, mediaFile.MediaEpisode.VideoFileId, mediaFile.MediaEpisode.VideoPickCode, mediaFile.MediaEpisode.VideoOpenListSign, mediaFile.MediaEpisode.SubtitleFiles
}

func isRecordedLocalSubtitle(mediaFile *models.ScrapeMediaFile, dstPath string) bool {
	_, _, _, _, subs := recordedScrapeVideoTarget(mediaFile)
	dstClean := filepath.Clean(dstPath)
	for _, sub := range subs {
		if sub != nil && sub.FileId != "" && filepath.Clean(sub.FileId) == dstClean {
			return true
		}
	}
	return false
}

func isRecordedLocalVideoRetry(mediaFile *models.ScrapeMediaFile, srcPath, dstPath string, isCopy bool) bool {
	status, videoFileID, _, _, _ := recordedScrapeVideoTarget(mediaFile)
	if status != models.MediaStatusRenamed || videoFileID == "" {
		return false
	}
	dstClean := filepath.Clean(dstPath)
	if filepath.Clean(videoFileID) != dstClean {
		return false
	}
	dstInfo, dstErr := os.Lstat(dstClean)
	if dstErr != nil {
		return false
	}
	if !isCopy {
		// Move 模式首轮已移走源文件且目标已登记为本次产物。
		_, srcErr := os.Lstat(filepath.Clean(srcPath))
		return errors.Is(srcErr, os.ErrNotExist)
	}
	// Copy 模式复制的是软链指向的目标内容，使用 os.Stat 比较源目标内容长度。
	srcInfo, srcErr := os.Stat(filepath.Clean(srcPath))
	return srcErr == nil && !srcInfo.IsDir() && !dstInfo.IsDir() && srcInfo.Size() == dstInfo.Size()
}

func isSameLocalDirectory(dirA, dirB string) bool {
	cleanA := filepath.Clean(dirA)
	cleanB := filepath.Clean(dirB)
	if cleanA == cleanB {
		return true
	}
	infoA, errA := os.Stat(cleanA)
	infoB, errB := os.Stat(cleanB)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func checkLocalDestConflict(srcPath, dstPath string, allowSymlinkTargetMatch bool) (bool, error) {
	srcClean := filepath.Clean(srcPath)
	dstClean := filepath.Clean(dstPath)
	if srcClean == dstClean {
		return true, nil
	}
	dstInfo, dstErr := os.Lstat(dstClean)
	if errors.Is(dstErr, os.ErrNotExist) {
		return false, nil
	}
	if dstErr != nil {
		return false, dstErr
	}
	srcInfo, srcErr := os.Lstat(srcClean)
	if srcErr == nil {
		if os.SameFile(srcInfo, dstInfo) {
			return true, nil
		}
		if allowSymlinkTargetMatch && dstInfo.Mode()&os.ModeSymlink != 0 {
			if dstTargetInfo, statErr := os.Stat(dstClean); statErr == nil && os.SameFile(srcInfo, dstTargetInfo) {
				return true, nil
			}
		}
	}
	return false, fmt.Errorf("目标文件已存在，拒绝覆盖或绑定无关文件：%s", dstClean)
}

func copyLocalFileExclusive(srcPath, dstPath string) error {
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return err
	}
	if srcInfo.IsDir() {
		return fmt.Errorf("目录不支持复制为普通文件：%s", srcPath)
	}
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	// 保留源文件权限同时确保所有者可写位，避免 Windows 只读文件在复制异常回滚清理时因只读属性删除失败。
	perm := srcInfo.Mode().Perm() | 0o200
	if perm == 0o200 {
		perm = 0o644
	}
	dstFile, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dstFile, srcFile); err != nil {
		_ = dstFile.Close()
		removeLocalBestEffort(dstPath)
		return err
	}
	if err := dstFile.Close(); err != nil {
		removeLocalBestEffort(dstPath)
		return err
	}
	return nil
}

func moveLocalFileCrossDevice(srcClean, dstClean string) error {
	if copyErr := copyLocalFileExclusive(srcClean, dstClean); copyErr != nil {
		if errors.Is(copyErr, os.ErrExist) {
			return fmt.Errorf("目标文件已存在，拒绝覆盖：%s", dstClean)
		}
		return copyErr
	}
	if removeErr := os.Remove(srcClean); removeErr != nil {
		if errors.Is(removeErr, os.ErrNotExist) {
			return nil
		}
		removeLocalBestEffort(dstClean)
		return removeErr
	}
	return nil
}

func moveLocalFileNoOverwrite(srcPath, dstPath string) error {
	srcClean := filepath.Clean(srcPath)
	dstClean := filepath.Clean(dstPath)
	if srcClean == dstClean {
		return nil
	}
	sameFile, err := checkLocalDestConflict(srcClean, dstClean, false)
	if err != nil {
		return err
	}
	if sameFile {
		// 区分同目录仅大小写变更（走 os.Rename）与跨路径/异名硬链接（POSIX 下 os.Rename 为 no-op，直接移除源链接）。
		if isSameLocalDirectory(filepath.Dir(srcClean), filepath.Dir(dstClean)) &&
			strings.EqualFold(filepath.Base(srcClean), filepath.Base(dstClean)) {
			return os.Rename(srcClean, dstClean)
		}
		return os.Remove(srcClean)
	}

	srcInfo, statErr := os.Lstat(srcClean)
	if statErr != nil {
		return statErr
	}
	isRegular := !srcInfo.IsDir() && srcInfo.Mode()&os.ModeSymlink == 0

	// 优先调用单次内核原子 platform.RenameNoReplace（Linux renameat2(RENAME_NOREPLACE) / Windows MoveFileExW(0)），
	// 既避免外部进程 TOCTOU 覆盖，也规避 Linux fs.protected_hardlinks=1 / SMB-FUSE / EMLINK 下 os.Link 的回归。
	noReplaceErr := platform.RenameNoReplace(srcClean, dstClean)
	if noReplaceErr == nil {
		return nil
	}
	if errors.Is(noReplaceErr, os.ErrExist) {
		return fmt.Errorf("目标文件已存在，拒绝覆盖：%s", dstClean)
	}
	if isRegular && isLocalCrossDeviceError(noReplaceErr) {
		return moveLocalFileCrossDevice(srcClean, dstClean)
	}
	if !isLocalRenameNoReplaceUnsupported(noReplaceErr) {
		return noReplaceErr
	}

	// 仅在底层平台或文件系统不支持原生 RenameNoReplace 时，对普通文件尝试内核原子 os.Link + 删除源文件。
	if isRegular {
		linkErr := os.Link(srcClean, dstClean)
		if linkErr == nil {
			if removeErr := os.Remove(srcClean); removeErr != nil {
				if errors.Is(removeErr, os.ErrNotExist) {
					return nil
				}
				removeLocalBestEffort(dstClean)
				return removeErr
			}
			return nil
		}
		if errors.Is(linkErr, os.ErrExist) {
			return fmt.Errorf("目标文件已存在，拒绝覆盖：%s", dstClean)
		}
		if isLocalCrossDeviceError(linkErr) {
			return moveLocalFileCrossDevice(srcClean, dstClean)
		}
		if !platform.LinkUnsupported(srcClean, linkErr) &&
			!errors.Is(linkErr, syscall.EPERM) &&
			!errors.Is(linkErr, syscall.EMLINK) {
			return linkErr
		}
	}

	// 最终兜底（如 macOS/BSD 目录/符号链接或不支持硬链的旧文件系统）：进程内互斥复检 + os.Rename。
	localRenameMu.Lock()
	if _, dstErr := os.Lstat(dstClean); dstErr == nil {
		localRenameMu.Unlock()
		return fmt.Errorf("目标文件已存在，拒绝覆盖：%s", dstClean)
	} else if !errors.Is(dstErr, os.ErrNotExist) {
		localRenameMu.Unlock()
		return dstErr
	}
	renameErr := os.Rename(srcClean, dstClean)
	localRenameMu.Unlock()
	if renameErr == nil {
		return nil
	}
	if isRegular && isLocalCrossDeviceError(renameErr) {
		return moveLocalFileCrossDevice(srcClean, dstClean)
	}
	return renameErr
}

type RenameLocal struct {
	RenameBase
}

func NewRenameLocal(ctx context.Context, scrapePath *models.ScrapePath) *RenameLocal {
	return &RenameLocal{
		scrapePath: scrapePath,
		ctx:        ctx,
	}
}

func (r *RenameLocal) RenameAndMove(mediaFile *models.ScrapeMediaFile, destPath, destPathId, newName string) error {
	switch mediaFile.RenameType {
	case models.RenameTypeCopy:
		return r.copy(mediaFile, destPathId, newName)
	case models.RenameTypeMove:
		return r.move(mediaFile, destPathId, newName)
	case models.RenameTypeHardSymlink:
		return r.symlink(mediaFile, destPathId, newName, true)
	case models.RenameTypeSoftSymlink:
		return r.symlink(mediaFile, destPathId, newName, false)
	}
	return nil
}

func (r *RenameLocal) move(mediaFile *models.ScrapeMediaFile, destPathId, newName string) error {
	// 将视频文件复制到目标位置
	sourcePath := mediaFile.PathId
	if sourcePath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		sourcePath = mediaFile.TvshowPathId
	}
	sourceFullPath := filepath.Join(sourcePath, mediaFile.VideoFilename)
	destFullPath := filepath.Join(destPathId, newName)
	if !isRecordedLocalVideoRetry(mediaFile, sourceFullPath, destFullPath, false) {
		if err := moveLocalFileNoOverwrite(sourceFullPath, destFullPath); err != nil {
			helpers.AppLogger.Errorf("移动文件失败：%v", err)
			return err
		}
		helpers.AppLogger.Debugf("文件 %s 成功移动到 %s", sourcePath+"/"+mediaFile.VideoFilename, destPathId+"/"+newName)
	} else {
		helpers.AppLogger.Debugf("文件 %s 已在先前整理步骤中移至目标位置，跳过重复移动", destFullPath)
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.VideoFileId = destFullPath
			mediaFile.Media.VideoPickCode = destFullPath
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.VideoFileId = destFullPath
			mediaFile.MediaEpisode.VideoPickCode = destFullPath
		}
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 移动字幕文件到新目录
	if len(mediaFile.SubtitleFiles) == 0 && mediaFile.SubtitleFileJson != "" {
		mediaFile.DecodeJson()
	}
	if len(mediaFile.SubtitleFiles) > 0 {
		movedSubs := make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		for _, sub := range mediaFile.SubtitleFiles {
			if sub == nil {
				continue
			}
			// 重命名并移动
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			newSubFullPath := filepath.Join(destPathId, newSubName)
			var err error
			recordedSub := isRecordedLocalSubtitle(mediaFile, newSubFullPath)
			_, srcStatErr := os.Lstat(sub.FileId)
			_, dstStatErr := os.Lstat(newSubFullPath)
			preserveRecordedSub := recordedSub && ((errors.Is(srcStatErr, os.ErrNotExist) && dstStatErr == nil) || (dstStatErr != nil && !errors.Is(dstStatErr, os.ErrNotExist)))
			if !preserveRecordedSub {
				err = moveLocalFileNoOverwrite(sub.FileId, newSubFullPath)
			}
			if err != nil {
				helpers.AppLogger.Errorf("移动字幕文件 %s 到 %s 失败：%v", sub.FileName, destPathId+"/"+newSubName, err)
			} else {
				helpers.AppLogger.Debugf("字幕文件 %s 成功移动到 %s", sub.FileId, destPathId+"/"+newSubName)
				movedSubs = append(movedSubs, &models.MediaMetaFiles{
					FileName: newSubName,
					FileId:   newSubFullPath,
					PickCode: newSubFullPath,
				})
			}
		}
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.SubtitleFiles = movedSubs
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.SubtitleFiles = movedSubs
			}
		}
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.Save()
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.Save()
		}
	}
	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			for _, imageFile := range mediaFile.ImageFiles {
				// 重命名并移动
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				err := moveLocalFileNoOverwrite(imageFile.FileId, filepath.Join(destPathId, newImageName))
				if err != nil {
					helpers.AppLogger.Errorf("移动图片文件 %s 到 %s 失败：%v", imageFile.FileName, destPathId+"/"+newImageName, err)
				} else {
					helpers.AppLogger.Debugf("图片文件 %s 成功移动到 %s", imageFile.FileId, destPathId+"/"+newImageName)
				}
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			// 移动 NFO 文件到新目录
			err := moveLocalFileNoOverwrite(mediaFile.NfoFileId, filepath.Join(destPathId, newNfoName))
			if err != nil {
				helpers.AppLogger.Errorf("移动 NFO 文件 %s 到 %s 失败：%v", mediaFile.NfoFileName, destPathId+"/"+newNfoName, err)
			} else {
				helpers.AppLogger.Debugf("NFO 文件 %s 成功移动到 %s", mediaFile.NfoFileId, destPathId+"/"+newNfoName)
			}
		}
	}
	return nil
}

func (r *RenameLocal) copy(mediaFile *models.ScrapeMediaFile, destPathId, newName string) error {
	sourcePath := mediaFile.PathId
	if sourcePath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		sourcePath = mediaFile.TvshowPathId
	}
	sourceFullPath := filepath.Join(sourcePath, mediaFile.VideoFilename)
	destFullPath := filepath.Join(destPathId, newName)
	if !isRecordedLocalVideoRetry(mediaFile, sourceFullPath, destFullPath, true) {
		sameFile, conflictErr := checkLocalDestConflict(sourceFullPath, destFullPath, false)
		if conflictErr != nil {
			helpers.AppLogger.Errorf("复制文件冲突：%v", conflictErr)
			return conflictErr
		}
		if !sameFile {
			err := copyLocalFileExclusive(sourceFullPath, destFullPath)
			if err != nil {
				if errors.Is(err, os.ErrExist) {
					err = fmt.Errorf("目标文件已存在，拒绝覆盖或绑定无关文件：%s", filepath.Clean(destFullPath))
				}
				helpers.AppLogger.Errorf("复制文件失败：%v", err)
				return err
			}
			helpers.AppLogger.Debugf("文件 %s 成功复制到 %s", sourcePath+"/"+mediaFile.VideoFilename, destPathId+"/"+newName)
		}
	} else {
		helpers.AppLogger.Debugf("文件 %s 已在先前整理步骤中复制到目标位置，跳过重复复制", destFullPath)
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.VideoFileId = destFullPath
			mediaFile.Media.VideoPickCode = destFullPath
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.VideoFileId = destFullPath
			mediaFile.MediaEpisode.VideoPickCode = destFullPath
		}
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 复制字幕文件到新目录
	if len(mediaFile.SubtitleFiles) == 0 && mediaFile.SubtitleFileJson != "" {
		mediaFile.DecodeJson()
	}
	if len(mediaFile.SubtitleFiles) > 0 {
		copiedSubs := make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		for _, sub := range mediaFile.SubtitleFiles {
			if sub == nil {
				continue
			}
			// 重命名并复制
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			newSubFullPath := filepath.Join(destPathId, newSubName)
			var err error
			recordedSub := isRecordedLocalSubtitle(mediaFile, newSubFullPath)
			_, dstStatErr := os.Lstat(newSubFullPath)
			preserveRecordedSub := recordedSub && (dstStatErr == nil || !errors.Is(dstStatErr, os.ErrNotExist))
			if !preserveRecordedSub {
				var sameSub bool
				sameSub, err = checkLocalDestConflict(sub.FileId, newSubFullPath, false)
				if err == nil && !sameSub {
					err = copyLocalFileExclusive(sub.FileId, newSubFullPath)
				}
			}
			if err != nil {
				helpers.AppLogger.Errorf("复制字幕文件 %s 到 %s 失败：%v", sub.FileName, destPathId+"/"+newSubName, err)
			} else {
				helpers.AppLogger.Debugf("字幕文件 %s 成功复制到 %s", sub.FileId, destPathId+"/"+newSubName)
				copiedSubs = append(copiedSubs, &models.MediaMetaFiles{
					FileName: newSubName,
					FileId:   newSubFullPath,
					PickCode: newSubFullPath,
				})
			}
		}
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.SubtitleFiles = copiedSubs
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.SubtitleFiles = copiedSubs
			}
		}
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.Save()
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.Save()
		}
	}

	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起复制过去
		if mediaFile.ImageFilesJson != "" {
			for _, imageFile := range mediaFile.ImageFiles {
				// 重命名并复制
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				targetImagePath := filepath.Join(destPathId, newImageName)
				sameImg, err := checkLocalDestConflict(imageFile.FileId, targetImagePath, false)
				if err == nil && !sameImg {
					err = copyLocalFileExclusive(imageFile.FileId, targetImagePath)
				}
				if err != nil {
					helpers.AppLogger.Errorf("复制图片文件 %s 到 %s 失败：%v", imageFile.FileName, destPathId+"/"+newImageName, err)
				} else {
					helpers.AppLogger.Debugf("图片文件 %s 成功复制到 %s", imageFile.FileId, destPathId+"/"+newImageName)
				}
			}
		}
		// 复制 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			targetNfoPath := filepath.Join(destPathId, newNfoName)
			// 复制 NFO 文件到新目录
			sameNfo, err := checkLocalDestConflict(mediaFile.NfoFileId, targetNfoPath, false)
			if err == nil && !sameNfo {
				err = copyLocalFileExclusive(mediaFile.NfoFileId, targetNfoPath)
			}
			if err != nil {
				helpers.AppLogger.Errorf("复制 NFO 文件 %s 到 %s 失败：%v", mediaFile.NfoFileName, destPathId+"/"+newNfoName, err)
			} else {
				helpers.AppLogger.Debugf("NFO 文件 %s 成功复制到 %s", mediaFile.NfoFileId, destPathId+"/"+newNfoName)
			}
		}
	}
	return nil
}

func (r *RenameLocal) symlink(mediaFile *models.ScrapeMediaFile, destPathId, newName string, isHard bool) error {
	sourcePath := mediaFile.PathId
	if sourcePath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		sourcePath = mediaFile.TvshowPathId
	}
	sourceFullPath := filepath.Join(sourcePath, mediaFile.VideoFilename)
	destFullPath := filepath.Join(destPathId, newName)
	sameFile, conflictErr := checkLocalDestConflict(sourceFullPath, destFullPath, !isHard)
	if conflictErr != nil {
		helpers.AppLogger.Errorf("创建链接冲突：%v", conflictErr)
		return conflictErr
	}
	if !sameFile {
		var err error
		if isHard {
			err = os.Link(sourceFullPath, destFullPath)
		} else {
			err = os.Symlink(sourceFullPath, destFullPath)
		}
		if err != nil {
			helpers.AppLogger.Errorf("创建链接失败：%v", err)
			return err
		}
		helpers.AppLogger.Debugf("文件 %s 成功链接到 %s", sourceFullPath, destFullPath)
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.VideoFileId = destFullPath
			mediaFile.Media.VideoPickCode = destFullPath
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.VideoFileId = destFullPath
			mediaFile.MediaEpisode.VideoPickCode = destFullPath
		}
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 创建字幕文件链接到新目录
	if len(mediaFile.SubtitleFiles) == 0 && mediaFile.SubtitleFileJson != "" {
		mediaFile.DecodeJson()
	}
	if len(mediaFile.SubtitleFiles) > 0 {
		linkedSubs := make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		for _, sub := range mediaFile.SubtitleFiles {
			if sub == nil {
				continue
			}
			// 重命名并创建链接
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			newSubFullPath := filepath.Join(destPathId, newSubName)
			sameSub, err := checkLocalDestConflict(sub.FileId, newSubFullPath, !isHard)
			if err == nil && !sameSub {
				if isHard {
					err = os.Link(sub.FileId, newSubFullPath)
				} else {
					err = os.Symlink(sub.FileId, newSubFullPath)
				}
			}
			if err != nil {
				helpers.AppLogger.Errorf("创建字幕文件链接 %s 到 %s 失败：%v", sub.FileName, destPathId+"/"+newSubName, err)
			} else {
				helpers.AppLogger.Debugf("字幕文件 %s 成功链接到 %s", sub.FileId, destPathId+"/"+newSubName)
				linkedSubs = append(linkedSubs, &models.MediaMetaFiles{
					FileName: newSubName,
					FileId:   newSubFullPath,
					PickCode: newSubFullPath,
				})
			}
		}
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.SubtitleFiles = linkedSubs
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.SubtitleFiles = linkedSubs
			}
		}
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.Save()
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.Save()
		}
	}
	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起链接过去
		if mediaFile.ImageFilesJson != "" {
			for _, imageFile := range mediaFile.ImageFiles {
				// 重命名并创建链接
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				targetImagePath := filepath.Join(destPathId, newImageName)
				sameImg, err := checkLocalDestConflict(imageFile.FileId, targetImagePath, !isHard)
				if err == nil && !sameImg {
					if isHard {
						err = os.Link(imageFile.FileId, targetImagePath)
					} else {
						err = os.Symlink(imageFile.FileId, targetImagePath)
					}
				}
				if err != nil {
					helpers.AppLogger.Errorf("创建图片文件链接 %s 到 %s 失败：%v", imageFile.FileName, destPathId+"/"+newImageName, err)
				} else {
					helpers.AppLogger.Debugf("图片文件 %s 成功链接到 %s", imageFile.FileId, destPathId+"/"+newImageName)
				}
			}
		}
		// 创建 NFO 文件链接
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			targetNfoPath := filepath.Join(destPathId, newNfoName)
			// 创建 NFO 文件链接到新目录
			sameNfo, err := checkLocalDestConflict(mediaFile.NfoFileId, targetNfoPath, !isHard)
			if err == nil && !sameNfo {
				if isHard {
					err = os.Link(mediaFile.NfoFileId, targetNfoPath)
				} else {
					err = os.Symlink(mediaFile.NfoFileId, targetNfoPath)
				}
			}
			if err != nil {
				helpers.AppLogger.Errorf("创建 NFO 文件链接 %s 到 %s 失败：%v", mediaFile.NfoFileName, destPathId+"/"+newNfoName, err)
			} else {
				helpers.AppLogger.Debugf("NFO 文件 %s 成功链接到 %s", mediaFile.NfoFileId, destPathId+"/"+newNfoName)
			}
		}
	}
	return nil
}

func (r *RenameLocal) CheckAndMkDir(destFullPath string, rootPath, rootPathId string) (string, error) {
	if !helpers.PathExists(destFullPath) {
		err := os.MkdirAll(destFullPath, 0777)
		if err != nil {
			helpers.AppLogger.Errorf("创建父文件夹失败：%v", err)
			return "", err
		}
	}
	return destFullPath, nil
}

func isLocalProtectedSourceRoot(p string, mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) bool {
	if p == "" || filepath.Dir(p) == p {
		return true
	}
	candidates := make([]string, 0, 4)
	if sp != nil {
		candidates = append(candidates, sp.SourcePath, sp.SourcePathId)
	}
	if mediaFile != nil {
		candidates = append(candidates, mediaFile.SourcePath, mediaFile.SourcePathId)
	}
	for _, raw := range candidates {
		if raw != "" && p == filepath.Clean(raw) {
			return true
		}
	}
	return false
}

func (r *RenameLocal) RemoveMediaSourcePath(mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) error {
	sourcePath := mediaFile.PathId
	if sourcePath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		sourcePath = mediaFile.TvshowPathId
	}
	if sourcePath == "" {
		return nil
	}
	sourcePath = filepath.Clean(sourcePath)
	if isLocalProtectedSourceRoot(sourcePath, mediaFile, sp) {
		helpers.AppLogger.Debug("视频文件的父目录是来源根路径，不删除")
		return nil
	}
	// 判断这个目录下是否没有任何其他文件或目录
	dirEntries, err := os.ReadDir(sourcePath)
	if err != nil {
		helpers.AppLogger.Errorf("读取本地目录失败：%s，%v", sourcePath, err)
		return err
	}
	for _, entry := range dirEntries {
		if !entry.IsDir() && isRollbackVideoFile(sp, entry.Name()) {
			helpers.AppLogger.Debugf("目录 %s 下有其他视频文件，不删除", sourcePath)
			return nil
		}
		if entry.IsDir() {
			helpers.AppLogger.Debugf("目录 %s 下有其他目录，不删除", sourcePath)
			return nil
		}
	}
	if len(dirEntries) == 0 || (sp != nil && sp.ForceDeleteSourcePath) {
		// 删除本地目录
		if err := os.RemoveAll(sourcePath); err != nil {
			helpers.AppLogger.Errorf("删除本地目录失败：%s，%v", sourcePath, err)
			return err
		}
		helpers.AppLogger.Debugf("刮削完成，已尝试删除本地目录，路径：%s", sourcePath)
	}
	// 如果有电视剧文件夹，则删除
	if mediaFile.MediaType == models.MediaTypeTvShow && mediaFile.PathId != "" && mediaFile.TvshowPathId != "" {
		tvshowPathId := filepath.Clean(mediaFile.TvshowPathId)
		if tvshowPathId == sourcePath || isLocalProtectedSourceRoot(tvshowPathId, mediaFile, sp) {
			helpers.AppLogger.Debug("电视剧的父目录是来源根路径，不删除")
			return nil
		}
		// 判断这个目录下是否没有任何其他文件或目录
		tvshowEntries, err := os.ReadDir(tvshowPathId)
		if err != nil {
			helpers.AppLogger.Errorf("读取本地电视剧目录失败：%s，%v", tvshowPathId, err)
			return err
		}
		for _, entry := range tvshowEntries {
			if entry.IsDir() || isRollbackVideoFile(sp, entry.Name()) {
				helpers.AppLogger.Debugf("电视剧目录 %s 下有其他目录或视频文件，不删除", tvshowPathId)
				return nil
			}
		}
		if len(tvshowEntries) == 0 || (sp != nil && sp.ForceDeleteSourcePath) {
			if err := os.RemoveAll(tvshowPathId); err != nil {
				helpers.AppLogger.Errorf("删除电视剧文件夹失败：%s，%v", tvshowPathId, err)
				return err
			}
			helpers.AppLogger.Debugf("刮削完成，已尝试删除本地电视剧文件夹，路径：%s", tvshowPathId)
		}
	}
	return nil
}

func (r *RenameLocal) ReadFileContent(fileId string) ([]byte, error) {
	// 读取文件内容并返回
	content, err := os.ReadFile(fileId)
	if err != nil {
		helpers.AppLogger.Errorf("读取文件内容失败：%s，%v", fileId, err)
		return nil, err
	}
	return content, nil
}

func (r *RenameLocal) CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error {
	for _, f := range files {
		// 使用 os.Lstat 检查条目本身而非跟随符号链接目标，避免悬空软链接被误判为不存在而残留。
		if _, statErr := os.Lstat(f.FullFilePath); errors.Is(statErr, os.ErrNotExist) {
			helpers.AppLogger.Debugf("本地文件不存在，无需删除：路径：%s", f.FullFilePath)
			continue
		}
		err := os.Remove(f.FullFilePath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				helpers.AppLogger.Debugf("本地文件不存在，无需删除：路径：%s", f.FullFilePath)
				continue
			}
			helpers.AppLogger.Errorf("删除本地文件失败：路径：%s，%v", f.FullFilePath, err)
			continue
		}
		helpers.AppLogger.Debugf("删除本地文件成功，路径：%s", f.FullFilePath)
	}
	return nil
}

func (r *RenameLocal) MoveFiles(f models.MoveNewFileToSourceFile) error {
	newFileId := filepath.Join(f.PathId, filepath.Base(f.FileId))
	// 移动文件到旧目录，目标已存在不同文件时显式报错拒绝覆盖。
	err := moveLocalFileNoOverwrite(f.FileId, newFileId)
	if err != nil {
		helpers.AppLogger.Errorf("移动本地文件失败：%s => %s，错误：%v", f.FileId, newFileId, err)
		return err
	}
	helpers.AppLogger.Debugf("移动本地文件成功：%s => %s", f.FileId, newFileId)
	return nil
}

func (r *RenameLocal) InspectDir(dirPath, dirID string) (bool, bool, error) {
	if r == nil {
		return false, false, errors.New("本地重命名驱动未初始化")
	}
	target := strings.TrimSpace(dirID)
	if target == "" {
		target = strings.TrimSpace(dirPath)
	}
	if target == "" {
		return false, false, os.ErrInvalid
	}
	f, err := os.Open(target)
	if err != nil {
		return false, false, err
	}
	defer f.Close()

	const readDirBatchSize = 64
	for {
		entries, readErr := f.ReadDir(readDirBatchSize)
		for _, entry := range entries {
			if entry.IsDir() {
				return false, true, nil
			}
			if isRollbackVideoFile(r.scrapePath, entry.Name()) {
				return true, false, nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return false, false, nil
			}
			return false, false, readErr
		}
	}
}

func (r *RenameLocal) DeleteDir(path, pathId string) error {
	target := strings.TrimSpace(pathId)
	if target == "" {
		target = strings.TrimSpace(path)
	}
	if target == "" {
		return nil
	}
	return os.RemoveAll(target)
}

func (r *RenameLocal) Rename(fileId, newName string) error {
	return moveLocalFileNoOverwrite(fileId, filepath.Join(filepath.Dir(fileId), newName))
}

// 检查文件是否存在，存在就重命名，并返回新的文件路径
func (r *RenameLocal) ExistsAndRename(fileId, newName string) (string, error) {
	// 先用 os.Lstat 检查条目本身；若为符号链接或重解析点（如 Windows 目录联接），
	// 再用 os.Stat 验证目标可达，避免悬空软链被误判为有效原文件而导致复制模式回滚删除整理目录中的唯一副本。
	linfo, statErr := os.Lstat(fileId)
	if errors.Is(statErr, os.ErrNotExist) {
		helpers.AppLogger.Debugf("本地文件不存在，无需重命名：路径：%s", fileId)
		return "", nil
	}
	if statErr != nil {
		return "", statErr
	}
	if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		if _, err := os.Stat(fileId); err != nil {
			helpers.AppLogger.Errorf("本地符号链接目标不可访问，拒绝视为有效源文件：%s，错误：%v", fileId, err)
			return "", fmt.Errorf("源符号链接目标不可访问，拒绝回滚覆盖或删除目标副本：%s：%w", fileId, err)
		}
	}
	// 如果文件名未变化，则不需要重命名
	if filepath.Base(fileId) == newName {
		helpers.AppLogger.Debugf("本地文件名未变化，无需重命名：路径：%s", fileId)
		return fileId, nil
	}
	// 重命名文件
	err := r.Rename(fileId, newName)
	if err != nil {
		helpers.AppLogger.Errorf("重命名本地文件失败：%s => %s，错误：%v", fileId, newName, err)
		return "", err
	}
	helpers.AppLogger.Debugf("重命名本地文件成功，%s => %s", fileId, newName)
	return filepath.Join(filepath.Dir(fileId), newName), nil
}
