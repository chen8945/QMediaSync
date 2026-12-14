package rename

import (
	"context"
	"errors"
	"os"
	posixpath "path"
	"strings"

	"qmediasync/internal/cloud/openlist"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type RenameOpenList struct {
	RenameBase
	client *openlist.Client
}

func NewRenameOpenList(ctx context.Context, scrapePath *models.ScrapePath, client *openlist.Client) *RenameOpenList {
	return &RenameOpenList{
		RenameBase: RenameBase{
			scrapePath: scrapePath,
			ctx:        ctx,
		},
		client: client,
	}
}

func (r *RenameOpenList) context() context.Context {
	if r != nil && r.ctx != nil {
		return r.ctx
	}
	return context.Background()
}

func (r *RenameOpenList) RenameAndMove(mediaFile *models.ScrapeMediaFile, destPath, destPathId, newName string) error {
	oldPath := mediaFile.PathId
	if oldPath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		oldPath = mediaFile.TvshowPathId
	}
	// 先移动或复制到目标目录，再在目标目录内重命名，避免复制模式篡改源文件或传输失败破坏重试。
	switch mediaFile.RenameType {
	case models.RenameTypeMove:
		return r.move(mediaFile, newName, destPathId, oldPath)
	case models.RenameTypeCopy:
		return r.copy(mediaFile, newName, destPathId, oldPath)
	}
	return nil
}

func (r *RenameOpenList) move(mediaFile *models.ScrapeMediaFile, newName, newPathId, oldPath string) error {
	ctx := r.context()
	newPathId = normalizeOpenListRemotePath(newPathId)
	oldPath = normalizeOpenListRemotePath(oldPath)
	helpers.AppLogger.Debugf("OpenList 准备将文件 %s 从 %s 移动到新文件夹 %s", mediaFile.VideoFilename, oldPath, newPathId)
	// 检查是否存在
	destFullPath := joinOpenListRemotePath(newPathId, newName)
	sameDir := oldPath == newPathId
	detail, err := r.client.FileDetailContext(ctx, destFullPath)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if detail != nil && detail.Name != "" {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需移动", destFullPath)
	} else {
		if !sameDir {
			err := r.client.MoveContext(ctx, oldPath, newPathId, []string{mediaFile.VideoFilename})
			if err != nil {
				helpers.AppLogger.Errorf("OpenList 移动文件失败：错误类型=%T", err)
				return err
			}
			helpers.AppLogger.Debugf("OpenList 文件 %s 成功从 %s 移动到新文件夹 %s", mediaFile.VideoFilename, oldPath, newPathId)
		}
		if mediaFile.VideoFilename != newName {
			if err := r.client.RenameContext(ctx, newPathId, mediaFile.VideoFilename, newName); err != nil {
				helpers.AppLogger.Errorf("OpenList 重命名文件失败：错误类型=%T", err)
				return err
			}
			helpers.AppLogger.Debugf("文件 %s 重命名成功：%s", joinOpenListRemotePath(newPathId, mediaFile.VideoFilename), newName)
		}
		// 查询一下详情
		detail, err = r.client.FileDetailContext(ctx, destFullPath)
		if err != nil && ctx.Err() != nil {
			return err
		}
	}
	if detail == nil || detail.Name == "" {
		helpers.AppLogger.Errorf("OpenList 移动文件 %s 后，查询详情失败", destFullPath)
		return errors.New("移动文件后，查询详情失败")
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.VideoFileId = destFullPath
			mediaFile.Media.VideoPickCode = destFullPath
			mediaFile.Media.VideoOpenListSign = detail.Sign
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.VideoFileId = destFullPath
			mediaFile.MediaEpisode.VideoPickCode = destFullPath
			mediaFile.MediaEpisode.VideoOpenListSign = detail.Sign
		}
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 移动字幕文件到新目录
	if len(mediaFile.SubtitleFiles) == 0 && mediaFile.SubtitleFileJson != "" {
		mediaFile.DecodeJson()
	}
	if len(mediaFile.SubtitleFiles) > 0 {
		movedSubs := make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		srcSubs := make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		files := make([]string, 0, len(mediaFile.SubtitleFiles))
		for _, sub := range mediaFile.SubtitleFiles {
			if sub == nil || sub.FileName == "" {
				continue
			}
			srcSubs = append(srcSubs, sub)
			files = append(files, sub.FileName)
		}
		if len(files) > 0 {
			moveOK := true
			// 移动字幕文件到新目录
			if !sameDir {
				err := r.client.MoveContext(ctx, oldPath, newPathId, files)
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 移动字幕文件失败：错误类型=%T", err)
					if ctx.Err() != nil {
						return err
					}
					moveOK = false
				}
			}
			// 仅在移动成功（或同目录）后执行重命名并记录目标字幕路径
			if moveOK {
				for _, sub := range srcSubs {
					finalName := sub.FileName
					newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
					if newSubName != sub.FileName {
						err := r.client.RenameContext(ctx, newPathId, sub.FileName, newSubName)
						if err != nil {
							helpers.AppLogger.Errorf("OpenList 重命名字幕文件失败：错误类型=%T", err)
							if ctx.Err() != nil {
								return err
							}
						} else {
							finalName = newSubName
							helpers.AppLogger.Debugf("字幕文件 %s 重命名成功：%s", joinOpenListRemotePath(newPathId, sub.FileName), newSubName)
						}
					}
					finalPath := joinOpenListRemotePath(newPathId, finalName)
					movedSubs = append(movedSubs, &models.MediaMetaFiles{
						FileName: finalName,
						FileId:   finalPath,
						PickCode: finalPath,
					})
				}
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
			files := []string{}
			for _, imageFile := range mediaFile.ImageFiles {
				files = append(files, imageFile.FileName)
			}
			// 移动图片文件到新目录
			if !sameDir && len(files) > 0 {
				err := r.client.MoveContext(ctx, oldPath, newPathId, files)
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 移动图片文件失败：错误类型=%T", err)
					return err
				}
			}
			// 改名
			for _, imageFile := range mediaFile.ImageFiles {
				// 改名
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				if newImageName != imageFile.FileName {
					// 改名
					err := r.client.RenameContext(ctx, newPathId, imageFile.FileName, newImageName)
					if err != nil {
						helpers.AppLogger.Errorf("OpenList 重命名图片文件失败：错误类型=%T", err)
						return err
					} else {
						helpers.AppLogger.Debugf("图片文件 %s 重命名成功：%s", joinOpenListRemotePath(newPathId, imageFile.FileName), newImageName)
					}
				}
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			nfoMoved := true
			// 移动 NFO 文件到新目录
			if !sameDir {
				err := r.client.MoveContext(ctx, oldPath, newPathId, []string{mediaFile.NfoFileName})
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 移动 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
					if ctx.Err() != nil {
						return err
					}
					nfoMoved = false
				}
			}
			// 仅在移动成功（或同目录）后改名
			if nfoMoved && newNfoName != mediaFile.NfoFileName {
				// 改名
				err := r.client.RenameContext(ctx, newPathId, mediaFile.NfoFileName, newNfoName)
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 重命名 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
					if ctx.Err() != nil {
						return err
					}
				} else {
					helpers.AppLogger.Debugf("NFO 文件 %s 成功重命名为 %s", mediaFile.NfoFileName, newNfoName)
				}
			}
		}
	}
	return nil
}

func (r *RenameOpenList) copy(mediaFile *models.ScrapeMediaFile, newName, newPathId, oldPath string) error {
	ctx := r.context()
	newPathId = normalizeOpenListRemotePath(newPathId)
	oldPath = normalizeOpenListRemotePath(oldPath)
	destFullPath := joinOpenListRemotePath(newPathId, newName)
	detail, err := r.client.FileDetailContext(ctx, destFullPath)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if detail != nil && detail.Name != "" {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需复制", destFullPath)
	} else {
		if err := r.client.CopyContext(ctx, oldPath, newPathId, []string{mediaFile.VideoFilename}); err != nil {
			helpers.AppLogger.Errorf("OpenList 复制文件失败：错误类型=%T", err)
			return err
		}
		helpers.AppLogger.Debugf("OpenList 文件 %s 成功复制到 %s", joinOpenListRemotePath(oldPath, mediaFile.VideoFilename), joinOpenListRemotePath(newPathId, mediaFile.VideoFilename))
		if mediaFile.VideoFilename != newName {
			if err := r.client.RenameContext(ctx, newPathId, mediaFile.VideoFilename, newName); err != nil {
				helpers.AppLogger.Errorf("OpenList 重命名复制后的文件失败：错误类型=%T", err)
				return err
			}
			helpers.AppLogger.Debugf("OpenList 文件 %s 重命名成功：%s", joinOpenListRemotePath(newPathId, mediaFile.VideoFilename), newName)
		}
		// 查询一下详情
		detail, err = r.client.FileDetailContext(ctx, destFullPath)
		if err != nil && ctx.Err() != nil {
			return err
		}
	}
	if detail == nil || detail.Name == "" {
		helpers.AppLogger.Errorf("OpenList 复制文件 %s 后，查询详情失败", destFullPath)
		return errors.New("复制文件后，查询详情失败")
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		if mediaFile.Media != nil {
			mediaFile.Media.VideoFileId = destFullPath
			mediaFile.Media.VideoPickCode = destFullPath
			mediaFile.Media.VideoOpenListSign = detail.Sign
		}
	} else {
		if mediaFile.MediaEpisode != nil {
			mediaFile.MediaEpisode.VideoFileId = destFullPath
			mediaFile.MediaEpisode.VideoPickCode = destFullPath
			mediaFile.MediaEpisode.VideoOpenListSign = detail.Sign
		}
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 复制字幕文件到新目录
	if len(mediaFile.SubtitleFiles) == 0 && mediaFile.SubtitleFileJson != "" {
		mediaFile.DecodeJson()
	}
	if len(mediaFile.SubtitleFiles) > 0 {
		copiedSubs := make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		srcSubs := make([]*models.MediaMetaFiles, 0, len(mediaFile.SubtitleFiles))
		files := make([]string, 0, len(mediaFile.SubtitleFiles))
		for _, sub := range mediaFile.SubtitleFiles {
			if sub == nil || sub.FileName == "" {
				continue
			}
			srcSubs = append(srcSubs, sub)
			files = append(files, sub.FileName)
		}
		if len(files) > 0 {
			// 复制字幕文件到新目录
			copyOK := true
			err := r.client.CopyContext(ctx, oldPath, newPathId, files)
			if err != nil {
				helpers.AppLogger.Errorf("OpenList 复制字幕文件失败：错误类型=%T", err)
				if ctx.Err() != nil {
					return err
				}
				copyOK = false
			}
			// 仅在复制成功后执行重命名并记录目标字幕路径
			if copyOK {
				for _, sub := range srcSubs {
					finalName := sub.FileName
					newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
					if newSubName != sub.FileName {
						err := r.client.RenameContext(ctx, newPathId, sub.FileName, newSubName)
						if err != nil {
							helpers.AppLogger.Errorf("OpenList 重命名字幕文件失败：错误类型=%T", err)
							if ctx.Err() != nil {
								return err
							}
						} else {
							finalName = newSubName
							helpers.AppLogger.Debugf("字幕文件 %s 重命名成功：%s", joinOpenListRemotePath(newPathId, sub.FileName), newSubName)
						}
					}
					finalPath := joinOpenListRemotePath(newPathId, finalName)
					copiedSubs = append(copiedSubs, &models.MediaMetaFiles{
						FileName: finalName,
						FileId:   finalPath,
						PickCode: finalPath,
					})
				}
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
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			files := []string{}
			for _, imageFile := range mediaFile.ImageFiles {
				files = append(files, imageFile.FileName)
			}
			// 复制图片文件到新目录
			if len(files) > 0 {
				err := r.client.CopyContext(ctx, oldPath, newPathId, files)
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 复制图片文件失败：错误类型=%T", err)
					return err
				}
			}
			// 改名
			for _, imageFile := range mediaFile.ImageFiles {
				// 改名
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				if newImageName != imageFile.FileName {
					// 改名
					err := r.client.RenameContext(ctx, newPathId, imageFile.FileName, newImageName)
					if err != nil {
						helpers.AppLogger.Errorf("OpenList 重命名图片文件失败：错误类型=%T", err)
						return err
					} else {
						helpers.AppLogger.Debugf("图片文件 %s 重命名成功：%s", joinOpenListRemotePath(newPathId, imageFile.FileName), newImageName)
					}
				}
			}
		}
		// 复制 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			// 复制 NFO 文件到新目录，复制失败时跳过重命名
			err := r.client.CopyContext(ctx, oldPath, newPathId, []string{mediaFile.NfoFileName})
			if err != nil {
				helpers.AppLogger.Errorf("OpenList 复制 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
				if ctx.Err() != nil {
					return err
				}
			} else if newNfoName != mediaFile.NfoFileName {
				// 改名
				err := r.client.RenameContext(ctx, newPathId, mediaFile.NfoFileName, newNfoName)
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 重命名 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
					if ctx.Err() != nil {
						return err
					}
				} else {
					helpers.AppLogger.Debugf("NFO 文件 %s 成功重命名为 %s", mediaFile.NfoFileName, newNfoName)
				}
			}
		}
	}
	return nil
}

func (r *RenameOpenList) CheckAndMkDir(destFullPath string, rootPath, rootPathId string) (string, error) {
	ctx := r.context()
	fsDetail, err := r.client.FileDetailContext(ctx, destFullPath)
	if err != nil && ctx.Err() != nil {
		return destFullPath, err
	}
	if err != nil || (fsDetail != nil && fsDetail.Name == "") {
		// 创建文件夹
		err = r.client.MkdirContext(ctx, destFullPath)
		if err != nil {
			helpers.AppLogger.Errorf("创建文件夹失败：%s，错误类型=%T", destFullPath, err)
			return destFullPath, err
		}
	}
	return destFullPath, nil
}

func normalizeOpenListRemotePath(raw string) string {
	p := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return posixpath.Clean(p)
}

func joinOpenListRemotePath(dir, name string) string {
	normDir := normalizeOpenListRemotePath(dir)
	if normDir == "" {
		normDir = "/"
	}
	name = strings.ReplaceAll(name, "\\", "/")
	return posixpath.Join(normDir, name)
}

func isOpenListProtectedSourceRoot(p string, mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) bool {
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
		if normalized := normalizeOpenListRemotePath(raw); normalized != "" && p == normalized {
			return true
		}
	}
	return false
}

func (r *RenameOpenList) inspectDirEntries(ctx context.Context, dirPath string, sp *models.ScrapePath) (totalCount int64, hasVideo bool, hasOtherDir bool, err error) {
	return r.inspectDirEntriesWithMatcher(ctx, dirPath, func(fileName string) bool {
		return sp != nil && sp.IsVideoFile(fileName)
	}, false)
}

func (r *RenameOpenList) inspectDirEntriesWithMatcher(ctx context.Context, dirPath string, isVideo func(string) bool, stopOnAny bool) (totalCount int64, hasVideo bool, hasOtherDir bool, err error) {
	const perPage = 100
	var seen int64
	for page := 1; ; page++ {
		fsDetail, listErr := r.client.FileList(ctx, dirPath, page, perPage)
		if listErr != nil {
			return 0, false, false, listErr
		}
		if fsDetail == nil {
			break
		}
		if fsDetail.Total > totalCount {
			totalCount = fsDetail.Total
		}
		for _, file := range fsDetail.Content {
			if file.IsDir {
				hasOtherDir = true
				if stopOnAny {
					return totalCount, hasVideo, true, nil
				}
				continue
			}
			if isVideo != nil && isVideo(file.Name) {
				hasVideo = true
				if stopOnAny {
					return totalCount, true, hasOtherDir, nil
				}
			}
		}
		if hasVideo && hasOtherDir {
			return totalCount, true, true, nil
		}
		seen += int64(len(fsDetail.Content))
		if seen > totalCount {
			totalCount = seen
		}
		if len(fsDetail.Content) == 0 || len(fsDetail.Content) < perPage || (fsDetail.Total > 0 && seen >= fsDetail.Total) {
			break
		}
	}
	return totalCount, hasVideo, hasOtherDir, nil
}

func isOpenListDirNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(msg, "object not found") ||
		strings.Contains(msg, "path not found") ||
		strings.Contains(msg, "file not found") ||
		strings.Contains(msg, "dir not found") ||
		strings.Contains(msg, "no such file or directory") ||
		strings.Contains(msg, "业务状态异常：404") ||
		strings.Contains(msg, "http 状态异常：404")
}

func (r *RenameOpenList) InspectDir(dirPath, dirID string) (bool, bool, error) {
	if r == nil || r.client == nil {
		return false, false, errors.New("OpenList 客户端未初始化，无法检查目录内容")
	}
	target := normalizeOpenListRemotePath(dirID)
	if target == "" {
		target = normalizeOpenListRemotePath(dirPath)
	}
	if target == "" || target == "/" {
		return false, false, errors.New("缺少有效的 OpenList 目录路径，无法检查目录内容")
	}
	_, hasVideo, hasOtherDir, err := r.inspectDirEntriesWithMatcher(r.context(), target, func(fileName string) bool {
		return isRollbackVideoFile(r.scrapePath, fileName)
	}, true)
	if err != nil {
		if isOpenListDirNotFoundError(err) {
			return false, false, os.ErrNotExist
		}
		return false, false, err
	}
	return hasVideo, hasOtherDir, nil
}

func (r *RenameOpenList) RemoveMediaSourcePath(mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) error {
	ctx := r.context()
	normalizedPathID := normalizeOpenListRemotePath(mediaFile.PathId)
	normalizedTvshowPathID := normalizeOpenListRemotePath(mediaFile.TvshowPathId)
	sourcePath := normalizedPathID
	if sourcePath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		sourcePath = normalizedTvshowPathID
	}
	if sourcePath == "" {
		return nil
	}
	if isOpenListProtectedSourceRoot(sourcePath, mediaFile, sp) {
		helpers.AppLogger.Debug("视频文件的父目录是来源根路径，不删除")
		return nil
	}
	totalCount, hasVideo, hasOtherDir, err := r.inspectDirEntries(ctx, sourcePath, sp)
	if err != nil {
		helpers.AppLogger.Errorf("获取 OpenList 文件列表失败：ID=%s，错误类型=%T", sourcePath, err)
		return err
	}
	if hasVideo {
		helpers.AppLogger.Debugf("目录 %s 下有其他视频文件，不删除", sourcePath)
		return nil
	}
	if mediaFile.MediaType == models.MediaTypeTvShow && normalizedPathID == "" && hasOtherDir {
		helpers.AppLogger.Debugf("电视剧目录 %s 下有其他目录，不删除", sourcePath)
		return nil
	}
	if totalCount == 0 || (sp != nil && sp.ForceDeleteSourcePath) {
		parentDir := posixpath.Dir(sourcePath)
		baseName := posixpath.Base(sourcePath)
		if baseName == "" || baseName == "." || baseName == "/" {
			return nil
		}
		// 删除目录
		if err := r.client.DelContext(ctx, parentDir, []string{baseName}); err != nil {
			helpers.AppLogger.Errorf("删除 OpenList 文件失败：%s，错误类型=%T", sourcePath, err)
			return err
		}
		helpers.AppLogger.Debugf("刮削完成，已尝试删除 OpenList 文件夹，路径：%s", sourcePath)
	}
	// 再删除电视剧文件夹
	if mediaFile.MediaType == models.MediaTypeTvShow && normalizedPathID != "" && normalizedTvshowPathID != "" {
		tvshowPathId := normalizedTvshowPathID
		if tvshowPathId == sourcePath || isOpenListProtectedSourceRoot(tvshowPathId, mediaFile, sp) {
			helpers.AppLogger.Debug("电视剧的父目录是来源根路径，不删除")
			return nil
		}
		tvTotalCount, tvHasVideo, tvHasOtherDir, err := r.inspectDirEntries(ctx, tvshowPathId, sp)
		if err != nil {
			helpers.AppLogger.Errorf("获取 OpenList 电视剧目录列表失败：%s，错误类型=%T", tvshowPathId, err)
			return err
		}
		if tvHasOtherDir || tvHasVideo {
			helpers.AppLogger.Debugf("电视剧目录 %s 下有其他目录或视频文件，不删除", tvshowPathId)
			return nil
		}
		if tvTotalCount == 0 || (sp != nil && sp.ForceDeleteSourcePath) {
			tvshowParent := posixpath.Dir(tvshowPathId)
			tvshowBase := posixpath.Base(tvshowPathId)
			if tvshowBase == "" || tvshowBase == "." || tvshowBase == "/" {
				return nil
			}
			// 删除目录
			if err := r.client.DelContext(ctx, tvshowParent, []string{tvshowBase}); err != nil {
				helpers.AppLogger.Errorf("删除 OpenList 文件失败：%s，错误类型=%T", tvshowPathId, err)
				return err
			}
			helpers.AppLogger.Debugf("刮削完成，已尝试删除 OpenList 中的电视剧文件夹，路径：%s", tvshowPathId)
		}
	}
	return nil
}

func (r *RenameOpenList) ReadFileContent(fileId string) ([]byte, error) {
	url := r.client.GetRawUrlContext(r.context(), fileId)
	if url == "" {
		helpers.AppLogger.Errorf("获取 OpenList 文件下载链接失败：fileId=%s，URL 为空", fileId)
		return nil, errors.New("获取 OpenList 文件下载链接失败，URL 为空")
	}
	// 读取 URL 的内容
	content, err := helpers.ReadFromUrl(url, cloudtypes.DefaultUserAgent)
	if err != nil {
		helpers.AppLogger.Errorf("OpenList 读取文件下载链接内容失败：fileId=%s，原因=%q，错误类型=%T", fileId, helpers.SafeLogError(err), err)
		return nil, err
	}
	return content, nil
}

func (r *RenameOpenList) CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error {
	ctx := r.context()
	for _, f := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		targetPath := normalizeOpenListRemotePath(f.FullFilePath)
		// 检查是否存在
		fsDetail, err := r.client.FileDetailContext(ctx, targetPath)
		if err != nil && ctx.Err() != nil {
			return err
		}
		if err != nil || (fsDetail != nil && fsDetail.Name == "") {
			helpers.AppLogger.Debugf("OpenList 文件不存在，无需删除：路径：%s", targetPath)
			continue
		}
		err = r.client.DelContext(ctx, posixpath.Dir(targetPath), []string{posixpath.Base(targetPath)})
		if err != nil {
			helpers.AppLogger.Errorf("删除 OpenList 文件失败：路径：%s，错误类型=%T", targetPath, err)
			if ctx.Err() != nil {
				return err
			}
			continue
		}
		helpers.AppLogger.Debugf("删除 OpenList 文件成功，路径：%s", targetPath)
	}
	return nil
}

func (r *RenameOpenList) MoveFiles(f models.MoveNewFileToSourceFile) error {
	ctx := r.context()
	srcPath := normalizeOpenListRemotePath(f.FileId)
	destDir := normalizeOpenListRemotePath(f.PathId)
	fileName := posixpath.Base(srcPath)
	// 检查目标位置是否已存在同名文件
	newFileId := joinOpenListRemotePath(destDir, fileName)
	fsDetail, err := r.client.FileDetailContext(ctx, newFileId)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if err == nil && fsDetail != nil && fsDetail.Name != "" {
		helpers.AppLogger.Debugf("OpenList 文件存在，无需移动：路径：%s", newFileId)
		return nil
	}
	// 移动文件
	err = r.client.MoveContext(ctx, posixpath.Dir(srcPath), destDir, []string{fileName})
	if err != nil {
		helpers.AppLogger.Errorf("移动 OpenList 文件失败：%s => %s，错误类型=%T", srcPath, newFileId, err)
		return err
	}
	helpers.AppLogger.Debugf("移动 OpenList 文件成功：%s => %s", srcPath, newFileId)
	return nil
}

func (r *RenameOpenList) DeleteDir(path, pathId string) error {
	normPath := normalizeOpenListRemotePath(pathId)
	if normPath == "" {
		normPath = normalizeOpenListRemotePath(path)
	}
	if normPath == "" || normPath == "/" {
		return errors.New("缺少有效的 OpenList 目录路径")
	}
	return r.client.DelContext(r.context(), posixpath.Dir(normPath), []string{posixpath.Base(normPath)})
}

func (r *RenameOpenList) Rename(fileId, newName string) error {
	normPath := normalizeOpenListRemotePath(fileId)
	return r.client.RenameContext(r.context(), posixpath.Dir(normPath), posixpath.Base(normPath), newName)
}

// 检查文件是否存在，存在就重命名，并返回新的文件 ID
func (r *RenameOpenList) ExistsAndRename(fileId, newName string) (string, error) {
	ctx := r.context()
	normPath := normalizeOpenListRemotePath(fileId)
	// 检查是否存在
	fsDetail, err := r.client.FileDetailContext(ctx, normPath)
	if err != nil && ctx.Err() != nil {
		return "", err
	}
	if err != nil || (fsDetail != nil && fsDetail.Name == "") {
		helpers.AppLogger.Debugf("OpenList 文件不存在，无需重命名：文件 ID：%s", normPath)
		return "", nil
	}
	// 如果文件名未变化，则不需要重命名
	if fsDetail.Name == newName {
		helpers.AppLogger.Debugf("OpenList 文件名未变化，无需重命名：文件 ID：%s", normPath)
		return normPath, nil
	}
	// 重命名文件
	err = r.Rename(normPath, newName)
	if err != nil {
		helpers.AppLogger.Errorf("重命名 OpenList 文件失败：%s => %s，错误类型=%T", normPath, newName, err)
		return "", err
	}
	helpers.AppLogger.Debugf("重命名 OpenList 文件成功，%s => %s", normPath, newName)
	return joinOpenListRemotePath(posixpath.Dir(normPath), newName), nil
}
