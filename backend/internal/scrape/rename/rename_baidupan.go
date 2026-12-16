package rename

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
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

func isBaiduPanNotFoundError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	apiErr, ok := errors.AsType[*baidupan.APIError](err)
	return ok && apiErr.Errno == -9
}

func isRecordedBaiduVideoRetry(mediaFile *models.ScrapeMediaFile, destFullPath string, fsDetail *baidupan.FileInfo) bool {
	if fsDetail == nil || fsDetail.FsId <= 0 {
		return false
	}
	_, videoFileID, videoPickCode, _, _ := recordedScrapeVideoTarget(mediaFile)
	if videoFileID == "" || videoPickCode == "" {
		return false
	}
	return normalizeBaiduRemotePath(videoFileID) == destFullPath && helpers.Int64ToString(int64(fsDetail.FsId)) == videoPickCode
}

func isRecordedBaiduSubtitle(mediaFile *models.ScrapeMediaFile, destSubPath string) bool {
	_, _, _, _, subs := recordedScrapeVideoTarget(mediaFile)
	for _, sub := range subs {
		if sub != nil && sub.FileId != "" && normalizeBaiduRemotePath(sub.FileId) == destSubPath {
			return true
		}
	}
	return false
}

func (r *RenameBaiduPan) move(mediaFile *models.ScrapeMediaFile, newName, newPathId, oldPath string) error {
	newPathId = normalizeBaiduRemotePath(newPathId)
	oldPath = normalizeBaiduRemotePath(oldPath)
	helpers.AppLogger.Debugf("百度网盘准备将文件 %s 从 %s 移动到新文件夹 %s", newName, oldPath, newPathId)
	// 检查是否存在
	srcFullPath := joinBaiduRemotePath(oldPath, mediaFile.VideoFilename)
	destFullPath := joinBaiduRemotePath(newPathId, newName)
	fsDetail, existsErr := r.client.FileExists(r.ctx, destFullPath)
	if existsErr != nil && !isBaiduPanNotFoundError(r.ctx, existsErr) {
		return existsErr
	}
	fileList := make([]baidupan.MoveOrCopyItem, 0)
	videoPickCode := mediaFile.VideoPickCode
	recordedRetry := false
	if fsDetail != nil && fsDetail.ServerFilename != "" {
		sameLocation := srcFullPath == destFullPath
		sameFsID := fsDetail.FsId > 0 && mediaFile.VideoPickCode != "" && helpers.Int64ToString(int64(fsDetail.FsId)) == mediaFile.VideoPickCode
		recordedRetry = isRecordedBaiduVideoRetry(mediaFile, destFullPath, fsDetail)
		if !sameLocation && !sameFsID && !recordedRetry {
			return fmt.Errorf("目标文件已存在，拒绝覆盖或绑定无关文件：%s", destFullPath)
		}
		helpers.AppLogger.Debugf("文件 %s 已在目标位置，无需移动", destFullPath)
		if fsDetail.FsId > 0 {
			videoPickCode = helpers.Int64ToString(int64(fsDetail.FsId))
		}
	} else {
		fileList = append(fileList, baidupan.MoveOrCopyItem{
			Path:    srcFullPath,
			Dest:    newPathId,
			NewName: newName,
		})
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 移动字幕文件到新目录
	if len(mediaFile.SubtitleFiles) == 0 && mediaFile.SubtitleFileJson != "" {
		mediaFile.DecodeJson()
	}
	var movedSubs []*models.MediaMetaFiles
	hasMovedSubs := false
	if len(mediaFile.SubtitleFiles) > 0 {
		hasMovedSubs = true
		movedSubs = make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		for _, sub := range mediaFile.SubtitleFiles {
			if sub == nil {
				continue
			}
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			srcSubPath := joinBaiduRemotePath(oldPath, sub.FileName)
			destSubPath := joinBaiduRemotePath(newPathId, newSubName)
			if srcSubPath != destSubPath && (!recordedRetry || !isRecordedBaiduSubtitle(mediaFile, destSubPath)) {
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    srcSubPath,
					Dest:    newPathId,
					NewName: newSubName,
				})
			}
			movedSubs = append(movedSubs, &models.MediaMetaFiles{
				FileName: newSubName,
				FileId:   destSubPath,
				PickCode: sub.PickCode,
			})
		}
	}

	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			for _, imageFile := range mediaFile.ImageFiles {
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				srcImgPath := joinBaiduRemotePath(oldPath, imageFile.FileName)
				destImgPath := joinBaiduRemotePath(newPathId, newImageName)
				if srcImgPath == destImgPath {
					continue
				}
				if recordedRetry {
					if existImg, checkErr := r.client.FileExists(r.ctx, destImgPath); checkErr != nil && !isBaiduPanNotFoundError(r.ctx, checkErr) {
						return checkErr
					} else if checkErr == nil && existImg != nil && existImg.ServerFilename != "" {
						continue
					}
				}
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    srcImgPath,
					Dest:    newPathId,
					NewName: newImageName,
				})
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			srcNfoPath := joinBaiduRemotePath(oldPath, mediaFile.NfoFileName)
			destNfoPath := joinBaiduRemotePath(newPathId, newNfoName)
			skipNfo := srcNfoPath == destNfoPath
			if !skipNfo && recordedRetry {
				if existNfo, checkErr := r.client.FileExists(r.ctx, destNfoPath); checkErr != nil && !isBaiduPanNotFoundError(r.ctx, checkErr) {
					return checkErr
				} else if checkErr == nil && existNfo != nil && existNfo.ServerFilename != "" {
					skipNfo = true
				}
			}
			if !skipNfo {
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    srcNfoPath,
					Dest:    newPathId,
					NewName: newNfoName,
				})
			}
		}
	}
	// 移动文件（成功后再写回内存模型与 DB，避免批处理失败时在内存中残留虚假已落库状态）
	if len(fileList) > 0 {
		err := r.client.MoveBatch(r.ctx, fileList)
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘移动文件失败：%v", err)
			return err
		}
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.VideoFileId = destFullPath
			mediaFile.Media.VideoPickCode = videoPickCode
			if hasMovedSubs {
				mediaFile.Media.SubtitleFiles = movedSubs
			}
			mediaFile.Media.Save()
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.VideoFileId = destFullPath
			mediaFile.MediaEpisode.VideoPickCode = videoPickCode
			if hasMovedSubs {
				mediaFile.MediaEpisode.SubtitleFiles = movedSubs
			}
			mediaFile.MediaEpisode.Save()
		}
	}
	return nil
}

func (r *RenameBaiduPan) copy(mediaFile *models.ScrapeMediaFile, newName, newPathId, oldPath string) error {
	newPathId = normalizeBaiduRemotePath(newPathId)
	oldPath = normalizeBaiduRemotePath(oldPath)
	srcFullPath := joinBaiduRemotePath(oldPath, mediaFile.VideoFilename)
	destFullPath := joinBaiduRemotePath(newPathId, newName)
	fsDetail, existsErr := r.client.FileExists(r.ctx, destFullPath)
	if existsErr != nil && !isBaiduPanNotFoundError(r.ctx, existsErr) {
		return existsErr
	}
	fileList := make([]baidupan.MoveOrCopyItem, 0)
	recordedRetry := false
	hasExistingVideo := false
	existingVideoPickCode := mediaFile.VideoPickCode
	if fsDetail != nil && fsDetail.ServerFilename != "" {
		sameLocation := srcFullPath == destFullPath
		sameFsID := fsDetail.FsId > 0 && mediaFile.VideoPickCode != "" && helpers.Int64ToString(int64(fsDetail.FsId)) == mediaFile.VideoPickCode
		recordedRetry = isRecordedBaiduVideoRetry(mediaFile, destFullPath, fsDetail)
		if !sameLocation && !sameFsID && !recordedRetry {
			return fmt.Errorf("目标文件已存在，拒绝覆盖或绑定无关文件：%s", destFullPath)
		}
		helpers.AppLogger.Debugf("文件 %s 已在目标位置，无需复制", destFullPath)
		hasExistingVideo = true
		if fsDetail.FsId > 0 {
			existingVideoPickCode = helpers.Int64ToString(int64(fsDetail.FsId))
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
	var copiedSubs []*models.MediaMetaFiles
	hasCopiedSubs := false
	if len(mediaFile.SubtitleFiles) > 0 {
		hasCopiedSubs = true
		copiedSubs = make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		for _, sub := range mediaFile.SubtitleFiles {
			if sub == nil {
				continue
			}
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			srcSubPath := joinBaiduRemotePath(oldPath, sub.FileName)
			destSubPath := joinBaiduRemotePath(newPathId, newSubName)
			if srcSubPath != destSubPath && (!recordedRetry || !isRecordedBaiduSubtitle(mediaFile, destSubPath)) {
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    srcSubPath,
					Dest:    newPathId,
					NewName: newSubName,
				})
			}
			copiedSubs = append(copiedSubs, &models.MediaMetaFiles{
				FileName: newSubName,
				FileId:   destSubPath,
				PickCode: sub.PickCode,
			})
		}
	}
	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			for _, imageFile := range mediaFile.ImageFiles {
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				srcImgPath := joinBaiduRemotePath(oldPath, imageFile.FileName)
				destImgPath := joinBaiduRemotePath(newPathId, newImageName)
				if srcImgPath == destImgPath {
					continue
				}
				if recordedRetry {
					if existImg, checkErr := r.client.FileExists(r.ctx, destImgPath); checkErr != nil && !isBaiduPanNotFoundError(r.ctx, checkErr) {
						return checkErr
					} else if checkErr == nil && existImg != nil && existImg.ServerFilename != "" {
						continue
					}
				}
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    srcImgPath,
					Dest:    newPathId,
					NewName: newImageName,
				})
			}
		}
		// 复制 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			srcNfoPath := joinBaiduRemotePath(oldPath, mediaFile.NfoFileName)
			destNfoPath := joinBaiduRemotePath(newPathId, newNfoName)
			skipNfo := srcNfoPath == destNfoPath
			if !skipNfo && recordedRetry {
				if existNfo, checkErr := r.client.FileExists(r.ctx, destNfoPath); checkErr != nil && !isBaiduPanNotFoundError(r.ctx, checkErr) {
					return checkErr
				} else if checkErr == nil && existNfo != nil && existNfo.ServerFilename != "" {
					skipNfo = true
				}
			}
			if !skipNfo {
				fileList = append(fileList, baidupan.MoveOrCopyItem{
					Path:    srcNfoPath,
					Dest:    newPathId,
					NewName: newNfoName,
				})
			}
		}
	}
	// 复制文件（成功后再写回内存模型与 DB，避免批处理失败时污染内存状态）
	if len(fileList) > 0 {
		err := r.client.CopyBatch(r.ctx, fileList)
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘复制文件失败：%v", err)
			return err
		}
	}
	if hasExistingVideo {
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.VideoFileId = destFullPath
				mediaFile.Media.VideoPickCode = existingVideoPickCode
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.VideoFileId = destFullPath
				mediaFile.MediaEpisode.VideoPickCode = existingVideoPickCode
			}
		}
	}
	if hasCopiedSubs {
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
	start := 0
	for {
		// 查询新的 fs_id
		fsList, err := r.client.GetFileList(r.ctx, newPathId, 0, 1, int32(start), 1000)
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

func isBaiduProtectedSourceRoot(p string, mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) bool {
	if p == "" || p == "/" {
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
		if normalized := normalizeBaiduRemotePath(raw); normalized != "" && p == normalized {
			return true
		}
	}
	return false
}

func (r *RenameBaiduPan) inspectDirEntries(dirPath string, sp *models.ScrapePath) (totalCount int, hasVideo bool, hasOtherDir bool, err error) {
	return r.inspectDirEntriesWithMatcher(dirPath, func(fileName string) bool {
		return isRollbackVideoFile(sp, fileName)
	}, false)
}

func (r *RenameBaiduPan) inspectDirEntriesWithMatcher(dirPath string, isVideo func(string) bool, stopOnAny bool) (totalCount int, hasVideo bool, hasOtherDir bool, err error) {
	const pageSize int32 = 1000
	var start int32
	for {
		fsList, listErr := r.client.GetFileList(r.ctx, dirPath, 0, 1, start, pageSize)
		if listErr != nil {
			return 0, false, false, listErr
		}
		totalCount += len(fsList)
		for _, file := range fsList {
			if file == nil {
				continue
			}
			if file.IsDir == 1 {
				hasOtherDir = true
				if stopOnAny {
					return totalCount, hasVideo, true, nil
				}
				continue
			}
			if isVideo != nil && isVideo(file.ServerFilename) {
				hasVideo = true
				if stopOnAny {
					return totalCount, true, hasOtherDir, nil
				}
			}
		}
		if hasVideo && hasOtherDir {
			return totalCount, true, true, nil
		}
		if int32(len(fsList)) < pageSize {
			break
		}
		start += pageSize
	}
	return totalCount, hasVideo, hasOtherDir, nil
}

func (r *RenameBaiduPan) InspectDir(dirPath, dirID string) (bool, bool, error) {
	if r == nil || r.client == nil {
		return false, false, errors.New("百度网盘客户端未初始化，无法检查目录内容")
	}
	target := normalizeBaiduRemotePath(dirID)
	if target == "" {
		target = normalizeBaiduRemotePath(dirPath)
	}
	if target == "" || target == "/" {
		return false, false, errors.New("缺少有效的百度网盘目录路径，无法检查目录内容")
	}
	_, hasVideo, hasOtherDir, err := r.inspectDirEntriesWithMatcher(target, func(fileName string) bool {
		return isRollbackVideoFile(r.scrapePath, fileName)
	}, true)
	if err != nil {
		if apiErr, ok := errors.AsType[*baidupan.APIError](err); ok && apiErr.Errno == -9 {
			return false, false, os.ErrNotExist
		}
		return false, false, err
	}
	return hasVideo, hasOtherDir, nil
}

func (r *RenameBaiduPan) RemoveMediaSourcePath(mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) error {
	sourcePath := normalizeBaiduRemotePath(mediaFile.PathId)
	if sourcePath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		sourcePath = normalizeBaiduRemotePath(mediaFile.TvshowPathId)
	}
	if sourcePath == "" {
		return nil
	}
	if isBaiduProtectedSourceRoot(sourcePath, mediaFile, sp) {
		helpers.AppLogger.Debug("视频文件的父目录是来源根路径，不删除")
		return nil
	}
	totalCount, hasVideo, hasOtherDir, err := r.inspectDirEntries(sourcePath, sp)
	if err != nil {
		helpers.AppLogger.Errorf("百度网盘获取文件列表失败：ID=%s，%s", sourcePath, helpers.SafeLogError(err))
		return err
	}
	if hasVideo {
		helpers.AppLogger.Debugf("目录 %s 下有其他视频文件，不删除", sourcePath)
		return nil
	}
	if hasOtherDir {
		helpers.AppLogger.Debugf("目录 %s 下有其他目录，不删除", sourcePath)
		return nil
	}
	if totalCount == 0 || (sp != nil && sp.ForceDeleteSourcePath) {
		// 删除目录
		if err := r.client.Del(r.ctx, []string{sourcePath}); err != nil {
			helpers.AppLogger.Errorf("百度网盘删除文件夹失败：%s，%s", sourcePath, helpers.SafeLogError(err))
			return err
		}
		helpers.AppLogger.Debugf("刮削完成，已尝试删除百度网盘文件夹，路径：%s", sourcePath)
	}
	// 再删除电视剧文件夹
	if mediaFile.MediaType == models.MediaTypeTvShow && mediaFile.PathId != "" && mediaFile.TvshowPathId != "" {
		tvshowPathId := normalizeBaiduRemotePath(mediaFile.TvshowPathId)
		if tvshowPathId == sourcePath || isBaiduProtectedSourceRoot(tvshowPathId, mediaFile, sp) {
			helpers.AppLogger.Debug("电视剧的父目录是来源根路径，不删除")
			return nil
		}
		tvTotalCount, tvHasVideo, tvHasOtherDir, err := r.inspectDirEntries(tvshowPathId, sp)
		if err != nil {
			helpers.AppLogger.Errorf("百度网盘获取电视剧目录列表失败：%s，%s", tvshowPathId, helpers.SafeLogError(err))
			return err
		}
		if tvHasOtherDir || tvHasVideo {
			helpers.AppLogger.Debugf("电视剧目录 %s 下有其他目录或视频文件，不删除", tvshowPathId)
			return nil
		}
		if tvTotalCount == 0 || (sp != nil && sp.ForceDeleteSourcePath) {
			// 删除目录
			if err := r.client.Del(r.ctx, []string{tvshowPathId}); err != nil {
				helpers.AppLogger.Errorf("删除百度网盘电视剧文件夹失败：%s，%s", tvshowPathId, helpers.SafeLogError(err))
				return err
			}
			helpers.AppLogger.Debugf("刮削完成，已尝试删除百度网盘电视剧文件夹，路径：%s", tvshowPathId)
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
	authDlink := r.client.AuthenticateDlink(fsDetail.Dlink)
	// 读取 URL 的内容
	content, err := helpers.ReadFromUrlContext(r.ctx, authDlink, "pan.baidu.com")
	if err != nil {
		secrets := []string{fsDetail.Dlink, authDlink}
		if parsed, parseErr := url.Parse(authDlink); parseErr == nil {
			if token := parsed.Query().Get("access_token"); token != "" {
				secrets = append(secrets, token)
			}
		}
		helpers.AppLogger.Errorf("百度网盘读取文件下载链接内容失败：fileId=%s，原因=%q", fileId, helpers.SafeLogError(err, secrets...))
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
	if srcPath == newFileId {
		return nil
	}
	fsDetail, err := r.client.FileExists(r.ctx, newFileId)
	if err != nil && !isBaiduPanNotFoundError(r.ctx, err) {
		return err
	}
	if err == nil && fsDetail != nil && fsDetail.ServerFilename != "" {
		return fmt.Errorf("回滚目标文件已存在，拒绝覆盖：%s", newFileId)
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
	target := normalizeBaiduRemotePath(pathId)
	if target == "" {
		target = normalizeBaiduRemotePath(path)
	}
	if target == "" || target == "/" {
		return errors.New("缺少有效的百度网盘目录路径")
	}
	return r.client.Del(r.ctx, []string{target})
}

func (r *RenameBaiduPan) Rename(fileId, newName string) error {
	normPath := normalizeBaiduRemotePath(fileId)
	targetPath := joinBaiduRemotePath(posixpath.Dir(normPath), newName)
	if normPath == targetPath {
		return nil
	}
	fsDetail, err := r.client.FileExists(r.ctx, targetPath)
	if err != nil && !isBaiduPanNotFoundError(r.ctx, err) {
		return err
	}
	if err == nil && fsDetail != nil && fsDetail.ServerFilename != "" {
		return fmt.Errorf("目标文件已存在，拒绝覆盖重命名：%s", targetPath)
	}
	return r.client.Rename(r.ctx, normPath, newName)
}

// 检查文件是否存在，存在就重命名，并返回新的文件 ID
func (r *RenameBaiduPan) ExistsAndRename(fileId, newName string) (string, error) {
	fileId = normalizeBaiduRemotePath(fileId)
	// 检查是否存在
	fsDetail, err := r.client.FileExists(r.ctx, fileId)
	if err != nil {
		if isBaiduPanNotFoundError(r.ctx, err) {
			helpers.AppLogger.Debugf("百度网盘文件不存在，无需重命名：文件 ID：%s", fileId)
			return "", nil
		}
		return "", err
	}
	if fsDetail == nil || fsDetail.ServerFilename == "" {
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
