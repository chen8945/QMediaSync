package rename

import (
	"context"
	"errors"
	posixpath "path"
	"strings"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func normalizeBaiduRemotePath(raw string) string {
	p := strings.ReplaceAll(raw, "\\", "/")
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return posixpath.Clean(p)
}

func joinBaiduRemotePath(dir, name string) string {
	dir = strings.ReplaceAll(dir, "\\", "/")
	name = strings.ReplaceAll(name, "\\", "/")
	joined := posixpath.Join(dir, name)
	if joined == "" || joined == "." {
		return ""
	}
	if !strings.HasPrefix(joined, "/") {
		joined = "/" + joined
	}
	return joined
}

type RenameBaiduPan struct {
	RenameBase
	client *baidupan.Client
}

func NewRenameBaiduPan(ctx context.Context, scrapePath *models.ScrapePath, client *baidupan.Client) *RenameBaiduPan {
	return &RenameBaiduPan{
		scrapePath: scrapePath,
		ctx:        ctx,
		client:     client,
	}
}

func (r *RenameBaiduPan) RenameAndMove(mediaFile *models.ScrapeMediaFile, destPath, destPathId, newName string) error {
	oldPath := normalizeBaiduRemotePath(mediaFile.PathId)
	if oldPath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		oldPath = normalizeBaiduRemotePath(mediaFile.TvshowPathId)
	}
	destPathId = normalizeBaiduRemotePath(destPathId)
	switch mediaFile.RenameType {
	case models.RenameTypeMove:
		err := r.move(mediaFile, newName, destPathId, oldPath)
		if err != nil {
			return err
		}
	case models.RenameTypeCopy:
		err := r.copy(mediaFile, newName, destPathId, oldPath)
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *RenameBaiduPan) move(mediaFile *models.ScrapeMediaFile, newName, newPathId, oldPath string) error {
	newPathId = normalizeBaiduRemotePath(newPathId)
	oldPath = normalizeBaiduRemotePath(oldPath)
	helpers.AppLogger.Debugf("百度网盘准备将文件 %s 从 %s 移动到新文件夹 %s", newName, oldPath, newPathId)
	// 检查是否存在
	destFullPath := joinBaiduRemotePath(newPathId, newName)
	fsDetail, _ := r.client.FileExists(r.ctx, destFullPath)
	fileList := make([]baidupan.MoveOrCopyItem, 0)
	videoPickCode := mediaFile.VideoPickCode
	if fsDetail != nil && fsDetail.ServerFilename != "" {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需移动", destFullPath)
		if fsDetail.FsId > 0 {
			videoPickCode = helpers.Int64ToString(int64(fsDetail.FsId))
		}
	} else {
		fileList = append(fileList, baidupan.MoveOrCopyItem{
			Path:    joinBaiduRemotePath(oldPath, mediaFile.VideoFilename),
			Dest:    newPathId,
			NewName: newName,
		})
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.VideoFileId = destFullPath
			mediaFile.Media.VideoPickCode = videoPickCode
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.VideoFileId = destFullPath
			mediaFile.MediaEpisode.VideoPickCode = videoPickCode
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
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			fileList = append(fileList, baidupan.MoveOrCopyItem{
				Path:    joinBaiduRemotePath(oldPath, sub.FileName),
				Dest:    newPathId,
				NewName: newSubName,
			})
			movedSubs = append(movedSubs, &models.MediaMetaFiles{
				FileName: newSubName,
				FileId:   joinBaiduRemotePath(newPathId, newSubName),
				PickCode: sub.PickCode,
			})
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

	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			for _, imageFile := range mediaFile.ImageFiles {
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    joinBaiduRemotePath(oldPath, imageFile.FileName),
					Dest:    newPathId,
					NewName: newImageName,
				})
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			fileList = append(fileList, baidupan.MoveOrCopyItem{
				Path:    joinBaiduRemotePath(oldPath, mediaFile.NfoFileName),
				Dest:    newPathId,
				NewName: newNfoName,
			})
		}
	}
	// 移动文件
	if len(fileList) > 0 {
		err := r.client.MoveBatch(r.ctx, fileList)
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘移动文件失败：%v", err)
			return err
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
	return nil
}

func (r *RenameBaiduPan) copy(mediaFile *models.ScrapeMediaFile, newName, newPathId, oldPath string) error {
	newPathId = normalizeBaiduRemotePath(newPathId)
	oldPath = normalizeBaiduRemotePath(oldPath)
	destFullPath := joinBaiduRemotePath(newPathId, newName)
	fsDetail, _ := r.client.FileExists(r.ctx, destFullPath)
	fileList := make([]baidupan.MoveOrCopyItem, 0)
	if fsDetail != nil && fsDetail.ServerFilename != "" {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需复制", destFullPath)
		videoPickCode := mediaFile.VideoPickCode
		if fsDetail.FsId > 0 {
			videoPickCode = helpers.Int64ToString(int64(fsDetail.FsId))
		}
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.VideoFileId = destFullPath
				mediaFile.Media.VideoPickCode = videoPickCode
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.VideoFileId = destFullPath
				mediaFile.MediaEpisode.VideoPickCode = videoPickCode
			}
		}
	} else {
		fileList = append(fileList, baidupan.MoveOrCopyItem{
			Path:    joinBaiduRemotePath(oldPath, mediaFile.VideoFilename),
			Dest:    newPathId,
			NewName: newName,
		})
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
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			fileList = append(fileList, baidupan.MoveOrCopyItem{
				Path:    joinBaiduRemotePath(oldPath, sub.FileName),
				Dest:    newPathId,
				NewName: newSubName,
			})
			copiedSubs = append(copiedSubs, &models.MediaMetaFiles{
				FileName: newSubName,
				FileId:   joinBaiduRemotePath(newPathId, newSubName),
				PickCode: sub.PickCode,
			})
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
	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			for _, imageFile := range mediaFile.ImageFiles {
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    joinBaiduRemotePath(oldPath, imageFile.FileName),
					Dest:    newPathId,
					NewName: newImageName,
				})
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			fileList = append(fileList, baidupan.MoveOrCopyItem{
				Path:    joinBaiduRemotePath(oldPath, mediaFile.NfoFileName),
				Dest:    newPathId,
				NewName: newNfoName,
			})
		}
	}
	// 复制文件
	if len(fileList) > 0 {
		err := r.client.CopyBatch(r.ctx, fileList)
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘复制文件失败：%v", err)
			return err
		}
	}
	start := 0
	for {
		// 查询新的 fs_id
		fsList, err := r.client.GetFileList(r.ctx, newPathId, 1, 1, int32(start), 1000)
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘获取文件列表失败：ID=%s，%v", newPathId, err)
			return err
		}
		for _, file := range fsList {
			if file.ServerFilename == newName {
				if mediaFile.MediaType != models.MediaTypeTvShow {
					if mediaFile.Media != nil {
						mediaFile.Media.VideoPickCode = helpers.Int64ToString(int64(file.FsId))
						mediaFile.Media.VideoFileId = destFullPath
					}
				} else {
					if mediaFile.MediaEpisode != nil {
						mediaFile.MediaEpisode.VideoPickCode = helpers.Int64ToString(int64(file.FsId))
						mediaFile.MediaEpisode.VideoFileId = destFullPath
					}
				}
				continue
			}
			if mediaFile.MediaType != models.MediaTypeTvShow {
				if mediaFile.Media != nil {
					for _, sub := range mediaFile.Media.SubtitleFiles {
						if sub.FileName == file.ServerFilename {
							sub.PickCode = helpers.Int64ToString(int64(file.FsId))
							break
						}
					}
				}
			} else {
				if mediaFile.MediaEpisode != nil {
					for _, sub := range mediaFile.MediaEpisode.SubtitleFiles {
						if sub.FileName == file.ServerFilename {
							sub.PickCode = helpers.Int64ToString(int64(file.FsId))
							break
						}
					}
				}
			}
		}
		if len(fsList) < 1000 {
			break
		}
		start += 1000
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		// 保存
		if mediaFile.Media != nil {
			mediaFile.Media.Save()
		}
	} else {
		// 保存
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.Save()
		}
	}
	helpers.AppLogger.Debugf("百度网盘文件 %s 成功复制到 %s", joinBaiduRemotePath(oldPath, mediaFile.VideoFilename), destFullPath)
	return nil
}

func (r *RenameBaiduPan) CheckAndMkDir(destFullPath string, rootPath, rootPathId string) (string, error) {
	destFullPath = normalizeBaiduRemotePath(destFullPath)
	exists, err := r.client.PathExists(r.ctx, destFullPath)
	if err != nil || !exists {
		// 创建文件夹
		err = r.client.Mkdir(r.ctx, destFullPath)
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘创建文件夹失败：%s，错误：%v", destFullPath, err)
			return "", err
		}
	}
	return destFullPath, nil
}

func (r *RenameBaiduPan) RemoveMediaSourcePath(mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) error {
	sourcePath := mediaFile.PathId
	if sourcePath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		sourcePath = mediaFile.TvshowPathId
	}
	fsList, err := r.client.GetFileList(r.ctx, sourcePath, 1, 1, 0, 1000)
	if err != nil {
		helpers.AppLogger.Errorf("百度网盘获取文件列表失败：ID=%s，%v", mediaFile.PathId, err)
		return err
	}
	if len(fsList) > 0 {
		for _, file := range fsList {
			if sp.IsVideoFile(file.ServerFilename) {
				helpers.AppLogger.Debugf("目录 %s 下有其他视频文件，不删除", mediaFile.PathId)
				return nil
			}
		}
	}
	if len(fsList) == 0 || sp.ForceDeleteSourcePath {
		if sourcePath == sp.SourcePath {
			helpers.AppLogger.Debug("视频文件的父目录是来源根路径，不删除")
			return nil
		}
		// 删除目录
		err := r.client.Del(r.ctx, []string{sourcePath})
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘删除文件夹失败：%s，%v", sourcePath, err)
			return err
		}
		helpers.AppLogger.Debugf("刮削完成，已尝试删除百度网盘文件夹，路径：%s", sourcePath)
	}
	// 再删除电视剧文件夹
	if mediaFile.PathId != "" {
		// 检查电视剧文件夹的父目录是否是来源根路径
		tvshowParentId := mediaFile.TvshowPathId
		if tvshowParentId == sp.SourcePath {
			helpers.AppLogger.Debug("电视剧的父目录是来源根路径，不删除")
			return nil
		}
		fsList, err := r.client.GetFileList(r.ctx, tvshowParentId, 1, 1, 0, 1000)
		if err != nil {
			helpers.AppLogger.Errorf("删除百度网盘文件失败：%s，%v", mediaFile.PathId, err)
			return err
		}
		if len(fsList) == 0 || sp.ForceDeleteSourcePath {
			// 删除目录
			err := r.client.Del(r.ctx, []string{tvshowParentId})
			if err != nil {
				helpers.AppLogger.Errorf("删除百度网盘电视剧文件夹失败：%s，%v", mediaFile.TvshowPathId, err)
				return err
			}
			helpers.AppLogger.Debugf("刮削完成，已尝试删除百度网盘电视剧文件夹，路径：%s", mediaFile.TvshowPathId)
		}

	}
	return nil
}

func (r *RenameBaiduPan) ReadFileContent(fileId string) ([]byte, error) {
	fsDetail, err := r.client.GetFileDetail(r.ctx, fileId, 1)
	if err != nil || fsDetail == nil || fsDetail.Dlink == "" {
		helpers.AppLogger.Errorf("获取百度网盘文件下载链接失败：fileId=%s，URL 为空", fileId)
		return nil, errors.New("获取百度网盘文件下载链接失败，URL 为空")
	}
	// 读取 URL 的内容
	content, err := helpers.ReadFromUrl(fsDetail.Dlink, "pan.baidu.com")
	if err != nil {
		helpers.AppLogger.Errorf("百度网盘读取文件下载链接内容失败：fileId=%s，URL=%s，%v", fileId, fsDetail.Dlink, err)
		return nil, err
	}
	return content, nil
}

func (r *RenameBaiduPan) CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error {
	for _, f := range files {
		targetPath := normalizeBaiduRemotePath(f.FullFilePath)
		// 检查是否存在
		fsDetail, err := r.client.FileExists(r.ctx, targetPath)
		if err != nil || fsDetail == nil || fsDetail.ServerFilename == "" {
			helpers.AppLogger.Debugf("百度网盘文件不存在，无需删除：路径：%s", targetPath)
			continue
		}
		err = r.client.Del(r.ctx, []string{targetPath})
		if err != nil {
			helpers.AppLogger.Errorf("删除百度网盘文件失败：路径：%s，%v", targetPath, err)
			continue
		}
		helpers.AppLogger.Debugf("删除百度网盘文件成功，路径：%s", targetPath)
	}
	return nil
}

func (r *RenameBaiduPan) MoveFiles(f models.MoveNewFileToSourceFile) error {
	// 检查目标位置是否已存在同名文件
	srcPath := normalizeBaiduRemotePath(f.FileId)
	destDir := normalizeBaiduRemotePath(f.PathId)
	fileName := posixpath.Base(srcPath)
	newFileId := joinBaiduRemotePath(destDir, fileName)
	fsDetail, err := r.client.FileExists(r.ctx, newFileId)
	if err == nil && fsDetail != nil && fsDetail.ServerFilename != "" {
		helpers.AppLogger.Debugf("百度网盘文件存在，无需移动：路径：%s", newFileId)
		return nil
	}
	// 移动文件
	err = r.client.Move(r.ctx, srcPath, destDir, fileName)
	if err != nil {
		helpers.AppLogger.Errorf("移动百度网盘文件失败：%s => %s，错误：%v", srcPath, newFileId, err)
		return err
	}
	helpers.AppLogger.Debugf("移动百度网盘文件成功：%s => %s", srcPath, newFileId)
	return nil
}

func (r *RenameBaiduPan) DeleteDir(path, pathId string) error {
	return r.client.Del(r.ctx, []string{normalizeBaiduRemotePath(pathId)})
}

func (r *RenameBaiduPan) Rename(fileId, newName string) error {
	return r.client.Rename(r.ctx, normalizeBaiduRemotePath(fileId), newName)
}

// 检查文件是否存在，存在就重命名，并返回新的文件 ID
func (r *RenameBaiduPan) ExistsAndRename(fileId, newName string) (string, error) {
	fileId = normalizeBaiduRemotePath(fileId)
	// 检查是否存在
	fsDetail, err := r.client.FileExists(r.ctx, fileId)
	if err != nil || fsDetail == nil || fsDetail.ServerFilename == "" {
		helpers.AppLogger.Debugf("百度网盘文件不存在，无需重命名：文件 ID：%s", fileId)
		return "", nil
	}
	// 如果文件名未变化，则不需要重命名
	if fsDetail.ServerFilename == newName {
		helpers.AppLogger.Debugf("百度网盘文件名未变化，无需重命名：文件 ID：%s", fileId)
		return fileId, nil
	}
	// 重命名文件
	err = r.Rename(fileId, newName)
	if err != nil {
		helpers.AppLogger.Errorf("重命名百度网盘文件失败：%s => %s，错误：%v", fileId, newName, err)
		return "", err
	}
	helpers.AppLogger.Debugf("重命名百度网盘文件成功，%s => %s", fileId, newName)
	return joinBaiduRemotePath(posixpath.Dir(fileId), newName), nil
}
