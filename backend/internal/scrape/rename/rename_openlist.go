package rename

import (
	"context"
	"errors"
	posixpath "path"
	"path/filepath"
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
	ctx := r.context()
	oldPath := mediaFile.PathId
	if oldPath == "" && mediaFile.MediaType == models.MediaTypeTvShow {
		oldPath = mediaFile.TvshowPathId
	}
	destName := filepath.Join(destPath, newName)
	detail, err := r.client.FileDetailContext(ctx, destName)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if detail != nil && detail.Name != "" {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需移动", destName)
		return nil
	}
	if mediaFile.VideoFilename != newName {
		// 改名
		err := r.client.RenameContext(ctx, oldPath, mediaFile.VideoFilename, newName)
		if err != nil {
			helpers.AppLogger.Errorf("OpenList 重命名文件失败：错误类型=%T", err)
			return err
		} else {
			helpers.AppLogger.Debugf("文件 %s 重命名成功：%s", oldPath+"/"+mediaFile.VideoFilename, newName)
		}
	}
	// 先改名，后移动或复制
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

func (r *RenameOpenList) move(mediaFile *models.ScrapeMediaFile, newName, newPathId, oldPath string) error {
	ctx := r.context()
	helpers.AppLogger.Debugf("OpenList 准备将文件 %s 从 %s 移动到新文件夹 %s", newName, oldPath, newPathId)
	// 检查是否存在
	destFullPath := filepath.Join(newPathId, newName)
	detail, err := r.client.FileDetailContext(ctx, destFullPath)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if detail != nil && detail.Name != "" {
		helpers.AppLogger.Debugf("文件 %s 已存在，无需移动", destFullPath)
	} else {
		err := r.client.MoveContext(ctx, oldPath, newPathId, []string{newName})
		if err != nil {
			helpers.AppLogger.Errorf("OpenList 移动文件失败：错误类型=%T", err)
			return err
		} else {
			helpers.AppLogger.Debugf("OpenList 文件 %s 成功从 %s 移动到新文件夹 %s", newName, oldPath, newPathId)
		}
	}
	// 查询一下详情
	detail, err = r.client.FileDetailContext(ctx, destFullPath)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if detail == nil || detail.Name == "" {
		helpers.AppLogger.Errorf("OpenList 移动文件 %s 后，查询详情失败", destFullPath)
		return errors.New("移动文件后，查询详情失败")
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		mediaFile.Media.VideoFileId = destFullPath
		mediaFile.Media.VideoPickCode = destFullPath
		mediaFile.Media.VideoOpenListSign = detail.Sign
	} else {
		mediaFile.MediaEpisode.VideoFileId = destFullPath
		mediaFile.MediaEpisode.VideoPickCode = destFullPath
		mediaFile.MediaEpisode.VideoOpenListSign = detail.Sign
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 移动字幕文件到新目录
	if mediaFile.SubtitleFileJson != "" {
		if mediaFile.MediaType != models.MediaTypeTvShow {
			mediaFile.Media.SubtitleFiles = make([]*models.MediaMetaFiles, 0)
		} else {
			mediaFile.MediaEpisode.SubtitleFiles = make([]*models.MediaMetaFiles, 0)
		}
		files := []string{}
		for _, sub := range mediaFile.SubtitleFiles {
			newSub := &models.MediaMetaFiles{
				FileName: sub.FileName,
				FileId:   filepath.Join(newPathId, sub.FileName),
				PickCode: filepath.Join(newPathId, sub.FileName),
			}
			if mediaFile.MediaType != models.MediaTypeTvShow {
				mediaFile.Media.SubtitleFiles = append(mediaFile.Media.SubtitleFiles, newSub)
			} else {
				mediaFile.MediaEpisode.SubtitleFiles = append(mediaFile.MediaEpisode.SubtitleFiles, newSub)
			}
			files = append(files, sub.FileName)
		}
		// 移动字幕文件到新目录
		err := r.client.MoveContext(ctx, oldPath, newPathId, files)
		if err != nil {
			helpers.AppLogger.Errorf("OpenList 移动字幕文件失败：错误类型=%T", err)
			if ctx.Err() != nil {
				return err
			}
		}
		// 改名
		for _, sub := range mediaFile.SubtitleFiles {
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			if newSubName != sub.FileName {
				err := r.client.RenameContext(ctx, newPathId, sub.FileName, newSubName)
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 重命名字幕文件失败：错误类型=%T", err)
					if ctx.Err() != nil {
						return err
					}
				} else {
					helpers.AppLogger.Debugf("字幕文件 %s 重命名成功：%s", newPathId+"/"+sub.FileName, newSubName)
				}
			}
		}
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		// 保存
		mediaFile.Media.Save()
	} else {
		// 保存
		mediaFile.MediaEpisode.Save()
	}

	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			files := []string{}
			for _, imageFile := range mediaFile.ImageFiles {
				files = append(files, imageFile.FileName)
			}
			// 移动图片文件到新目录
			err := r.client.MoveContext(ctx, oldPath, newPathId, files)
			if err != nil {
				helpers.AppLogger.Errorf("OpenList 移动图片文件失败：错误类型=%T", err)
				return err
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
						helpers.AppLogger.Debugf("图片文件 %s 重命名成功：%s", newPathId+"/"+imageFile.FileName, newImageName)
					}
				}
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			// 移动 NFO 文件到新目录
			err := r.client.MoveContext(ctx, oldPath, newPathId, []string{mediaFile.NfoFileName})
			if err != nil {
				helpers.AppLogger.Errorf("OpenList 移动 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
				if ctx.Err() != nil {
					return err
				}
			}
			// 检查是否需要改名
			if newNfoName != mediaFile.NfoFileName {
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
	err := r.client.CopyContext(ctx, oldPath, newPathId, []string{newName})
	if err != nil {
		helpers.AppLogger.Errorf("OpenList 复制文件失败：错误类型=%T", err)
		return err
	} else {
		helpers.AppLogger.Debugf("OpenList 文件 %s 成功复制到 %s", oldPath+"/"+newName, newPathId+"/"+newName)
	}
	destFullPath := filepath.ToSlash(filepath.Join(newPathId, newName))
	// 查询一下详情
	detail, err := r.client.FileDetailContext(ctx, filepath.ToSlash(filepath.Join(newPathId, newName)))
	if err != nil && ctx.Err() != nil {
		return err
	}
	if detail == nil || detail.Name == "" {
		helpers.AppLogger.Errorf("OpenList 复制文件 %s 后，查询详情失败", destFullPath)
		return errors.New("复制文件后，查询详情失败")
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		mediaFile.Media.VideoFileId = destFullPath
		mediaFile.Media.VideoPickCode = destFullPath
		mediaFile.Media.VideoOpenListSign = detail.Sign
	} else {
		mediaFile.MediaEpisode.VideoFileId = destFullPath
		mediaFile.MediaEpisode.VideoPickCode = destFullPath
		mediaFile.MediaEpisode.VideoOpenListSign = detail.Sign
	}
	oldBaseName := strings.TrimSuffix(mediaFile.VideoFilename, mediaFile.VideoExt)
	// 复制字幕文件到新目录
	if mediaFile.SubtitleFileJson != "" {
		if mediaFile.MediaType != models.MediaTypeTvShow {
			mediaFile.Media.SubtitleFiles = make([]*models.MediaMetaFiles, 0)
		} else {
			mediaFile.MediaEpisode.SubtitleFiles = make([]*models.MediaMetaFiles, 0)
		}
		files := []string{}
		for _, sub := range mediaFile.SubtitleFiles {
			files = append(files, sub.FileName)
			if mediaFile.MediaType != models.MediaTypeTvShow {
				mediaFile.Media.SubtitleFiles = append(mediaFile.Media.SubtitleFiles, &models.MediaMetaFiles{
					FileName: sub.FileName,
					FileId:   filepath.Join(newPathId, sub.FileName),
					PickCode: filepath.Join(newPathId, sub.FileName),
				})
			} else {
				mediaFile.MediaEpisode.SubtitleFiles = append(mediaFile.MediaEpisode.SubtitleFiles, &models.MediaMetaFiles{
					FileName: sub.FileName,
					FileId:   filepath.Join(newPathId, sub.FileName),
					PickCode: filepath.Join(newPathId, sub.FileName),
				})
			}
		}
		// 移动字幕文件到新目录
		err := r.client.CopyContext(ctx, oldPath, newPathId, files)
		if err != nil {
			helpers.AppLogger.Errorf("OpenList 复制字幕文件失败：错误类型=%T", err)
			if ctx.Err() != nil {
				return err
			}
		}
		// 改名
		for _, sub := range mediaFile.SubtitleFiles {
			// 改名
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			if newSubName != sub.FileName {
				// 改名
				err := r.client.RenameContext(ctx, newPathId, sub.FileName, newSubName)
				if err != nil {
					helpers.AppLogger.Errorf("OpenList 重命名字幕文件失败：错误类型=%T", err)
					if ctx.Err() != nil {
						return err
					}
				} else {
					helpers.AppLogger.Debugf("字幕文件 %s 重命名成功：%s", newPathId+"/"+sub.FileName, newSubName)
				}
			}
		}
	}
	if mediaFile.MediaType != models.MediaTypeTvShow {
		// 保存
		mediaFile.Media.Save()
	} else {
		// 保存
		mediaFile.MediaEpisode.Save()
	}
	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			files := []string{}
			for _, imageFile := range mediaFile.ImageFiles {
				files = append(files, imageFile.FileName)
			}
			// 移动图片文件到新目录
			err := r.client.CopyContext(ctx, oldPath, newPathId, files)
			if err != nil {
				helpers.AppLogger.Errorf("OpenList 复制图片文件失败：错误类型=%T", err)
				return err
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
						helpers.AppLogger.Debugf("图片文件 %s 重命名成功：%s", newPathId+"/"+imageFile.FileName, newImageName)
					}
				}
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			// 移动 NFO 文件到新目录
			err := r.client.CopyContext(ctx, oldPath, newPathId, []string{mediaFile.NfoFileName})
			if err != nil {
				helpers.AppLogger.Errorf("OpenList 复制 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
				if ctx.Err() != nil {
					return err
				}
			}
			// 检查是否需要改名
			if newNfoName != mediaFile.NfoFileName {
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
				continue
			}
			if sp != nil && sp.IsVideoFile(file.Name) {
				hasVideo = true
			}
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
		// 检查是否存在
		fsDetail, err := r.client.FileDetailContext(ctx, f.FullFilePath)
		if err != nil && ctx.Err() != nil {
			return err
		}
		if err != nil || (fsDetail != nil && fsDetail.Name == "") {
			helpers.AppLogger.Debugf("OpenList 文件不存在，无需删除：路径：%s", f.FullFilePath)
			continue
		}
		err = r.client.DelContext(ctx, filepath.Dir(f.FullFilePath), []string{filepath.Base(f.FullFilePath)})
		if err != nil {
			helpers.AppLogger.Errorf("删除 OpenList 文件失败：路径：%s，错误类型=%T", f.FullFilePath, err)
			if ctx.Err() != nil {
				return err
			}
			continue
		}
		helpers.AppLogger.Debugf("删除 OpenList 文件成功，路径：%s", f.FullFilePath)
	}
	return nil
}

func (r *RenameOpenList) MoveFiles(f models.MoveNewFileToSourceFile) error {
	ctx := r.context()
	// 检查旧文件是否存在
	newFileId := filepath.Join(f.PathId, filepath.Base(f.FileId))
	fsDetail, err := r.client.FileDetailContext(ctx, newFileId)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if err == nil || (fsDetail != nil && fsDetail.Name != "") {
		helpers.AppLogger.Debugf("OpenList 文件存在，无需移动：路径：%s", newFileId)
		return nil
	}
	// 移动文件
	err = r.client.MoveContext(ctx, filepath.Dir(f.FileId), f.PathId, []string{filepath.Base(f.FileId)})
	if err != nil {
		helpers.AppLogger.Errorf("移动 OpenList 文件失败：%s => %s，错误类型=%T", f.FileId, newFileId, err)
		return err
	}
	helpers.AppLogger.Debugf("移动 OpenList 文件成功：%s => %s", f.FileId, newFileId)
	return nil
}

func (r *RenameOpenList) DeleteDir(path, pathId string) error {
	return r.client.DelContext(r.context(), filepath.Dir(pathId), []string{filepath.Base(pathId)})
}

func (r *RenameOpenList) Rename(fileId, newName string) error {
	return r.client.RenameContext(r.context(), filepath.Dir(fileId), filepath.Base(fileId), newName)
}

// 检查文件是否存在，存在就重命名，并返回新的文件 ID
func (r *RenameOpenList) ExistsAndRename(fileId, newName string) (string, error) {
	ctx := r.context()
	// 检查是否存在
	fsDetail, err := r.client.FileDetailContext(ctx, fileId)
	if err != nil && ctx.Err() != nil {
		return "", err
	}
	if err != nil || (fsDetail != nil && fsDetail.Name == "") {
		helpers.AppLogger.Debugf("OpenList 文件不存在，无需重命名：文件 ID：%s", fileId)
		return "", nil
	}
	// 如果文件名未变化，则不需要重命名
	if fsDetail.Name == newName {
		helpers.AppLogger.Debugf("OpenList 文件名未变化，无需重命名：文件 ID：%s", fileId)
		return fileId, nil
	}
	// 重命名文件
	err = r.Rename(fileId, newName)
	if err != nil {
		helpers.AppLogger.Errorf("重命名 OpenList 文件失败：%s => %s，错误类型=%T", fileId, newName, err)
		return "", err
	}
	helpers.AppLogger.Debugf("重命名 OpenList 文件成功，%s => %s", fileId, newName)
	return filepath.Join(filepath.Dir(fileId), newName), nil
}
