package rename

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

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
	if helpers.PathExists(destFullPath) {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需移动", destFullPath)
	} else {
		err := helpers.MoveFile(sourceFullPath, destFullPath, false)
		if err != nil {
			helpers.AppLogger.Errorf("移动文件失败：%v", err)
			return err
		} else {
			helpers.AppLogger.Debugf("文件 %s 成功移动到 %s", sourcePath+"/"+mediaFile.VideoFilename, destPathId+"/"+newName)
		}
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
			err := helpers.MoveFile(sub.FileId, newSubFullPath, false)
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
				err := helpers.MoveFile(imageFile.FileId, filepath.Join(destPathId, newImageName), false)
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
			err := helpers.MoveFile(mediaFile.NfoFileId, filepath.Join(destPathId, newNfoName), false)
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
	if helpers.PathExists(destFullPath) {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需复制", destFullPath)
	} else {
		err := helpers.CopyFile(sourceFullPath, destFullPath)
		if err != nil {
			helpers.AppLogger.Errorf("复制文件失败：%v", err)
			return err
		} else {
			helpers.AppLogger.Debugf("文件 %s 成功复制到 %s", sourcePath+"/"+mediaFile.VideoFilename, destPathId+"/"+newName)
		}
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
			err := helpers.CopyFile(sub.FileId, newSubFullPath)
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
				err := helpers.CopyFile(imageFile.FileId, filepath.Join(destPathId, newImageName))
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
			// 复制 NFO 文件到新目录
			err := helpers.CopyFile(mediaFile.NfoFileId, filepath.Join(destPathId, newNfoName))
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
	if helpers.PathExists(destFullPath) {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需创建链接", destFullPath)
	} else {
		var err error
		if isHard {
			err = os.Link(sourceFullPath, destFullPath)
		} else {
			err = os.Symlink(sourceFullPath, destFullPath)
		}
		if err != nil {
			helpers.AppLogger.Errorf("创建链接失败：%v", err)
			return err
		} else {
			helpers.AppLogger.Debugf("文件 %s 成功链接到 %s", sourceFullPath, destFullPath)
		}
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
			var err error
			if !helpers.PathExists(newSubFullPath) {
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
				var err error
				if !helpers.PathExists(targetImagePath) {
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
			var err error
			if !helpers.PathExists(targetNfoPath) {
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
		if !entry.IsDir() && sp != nil && sp.IsVideoFile(entry.Name()) {
			helpers.AppLogger.Debugf("目录 %s 下有其他视频文件，不删除", sourcePath)
			return nil
		}
		if mediaFile.MediaType == models.MediaTypeTvShow && mediaFile.PathId == "" && entry.IsDir() {
			helpers.AppLogger.Debugf("电视剧目录 %s 下有其他目录，不删除", sourcePath)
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
			if entry.IsDir() || (sp != nil && sp.IsVideoFile(entry.Name())) {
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
	if helpers.PathExists(newFileId) {
		helpers.AppLogger.Debugf("目标文件已存在，无需移动：路径：%s", newFileId)
		return nil
	}
	// 移动文件到旧目录
	err := helpers.MoveFile(f.FileId, newFileId, true)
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
	return helpers.MoveFile(fileId, filepath.Join(filepath.Dir(fileId), newName), false)
}

// 检查文件是否存在，存在就重命名，并返回新的文件路径
func (r *RenameLocal) ExistsAndRename(fileId, newName string) (string, error) {
	// 检查是否存在
	if !helpers.PathExists(fileId) {
		helpers.AppLogger.Debugf("本地文件不存在，无需重命名：路径：%s", fileId)
		return "", nil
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
