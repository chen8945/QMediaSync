package rename

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type Rename115 struct {
	RenameBase
	client *v115open.OpenClient
}

func NewRename115(ctx context.Context, scrapePath *models.ScrapePath, client *v115open.OpenClient) *Rename115 {
	return &Rename115{
		scrapePath: scrapePath,
		ctx:        ctx,
		client:     client,
	}
}

func (r *Rename115) RenameAndMove(mediaFile *models.ScrapeMediaFile, destPath, destPathId, newName string) error {
	switch mediaFile.RenameType {
	case models.RenameTypeMove:
		err := r.move(mediaFile, destPathId, destPath, newName)
		if err != nil {
			return err
		}
	case models.RenameTypeCopy:
		var err error
		err = r.copy(mediaFile, destPathId, destPath, newName)
		if err != nil {
			return err
		}
	}
	return nil
}

func is115NotFoundError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if v115open.IsAlreadyDeleted(err) || errors.Is(err, v115open.ErrEmptyPathDetail) {
		return true
	}
	apiErr, ok := errors.AsType[*v115open.OpenAPIError](err)
	return ok && (apiErr.Code == 404 || apiErr.HTTPStatus == 404)
}

func isRecorded115VideoRetry(mediaFile *models.ScrapeMediaFile, detail *v115open.FileDetail) bool {
	if detail == nil || detail.FileId == "" {
		return false
	}
	_, videoFileID, _, _, _ := recordedScrapeVideoTarget(mediaFile)
	return videoFileID != "" && videoFileID == detail.FileId
}

func isRecorded115Subtitle(mediaFile *models.ScrapeMediaFile, fileID string) bool {
	if fileID == "" {
		return false
	}
	_, _, _, _, subs := recordedScrapeVideoTarget(mediaFile)
	for _, sub := range subs {
		if sub != nil && sub.FileId != "" && sub.FileId == fileID {
			return true
		}
	}
	return false
}

func findRecorded115Subtitle(mediaFile *models.ScrapeMediaFile, fileID string, names ...string) *models.MediaMetaFiles {
	_, _, _, _, subs := recordedScrapeVideoTarget(mediaFile)
	for _, name := range names {
		if name == "" {
			continue
		}
		for _, sub := range subs {
			if sub != nil && sub.FileName == name && sub.FileId != "" {
				return &models.MediaMetaFiles{
					FileName: sub.FileName,
					FileId:   sub.FileId,
					PickCode: sub.PickCode,
				}
			}
		}
	}
	if fileID != "" {
		for _, sub := range subs {
			if sub != nil && sub.FileId == fileID {
				return &models.MediaMetaFiles{
					FileName: sub.FileName,
					FileId:   sub.FileId,
					PickCode: sub.PickCode,
				}
			}
		}
	}
	return nil
}

// copyAuxFile115 对「其他」类型的图片/NFO 执行防覆盖复制：预检目标与中转原名、优先采用 CopyWithResult 新 ID 并拒绝回显原 ID。
func (r *Rename115) copyAuxFile115(kind, srcFileID, srcName, destPathId, destPath, targetName string) (string, error) {
	if srcFileID == "" || srcName == "" {
		return "", nil
	}
	destTargetPath := path.Join(destPath, targetName)
	if existDetail, existErr := r.client.GetFsDetailByPath(r.ctx, destTargetPath); existErr != nil && !is115NotFoundError(r.ctx, existErr) {
		helpers.AppLogger.Errorf("115 预检目标%s %s 失败：错误类型=%T", kind, destTargetPath, existErr)
		if r.ctx.Err() != nil {
			return "", existErr
		}
		return "", nil
	} else if existErr == nil && existDetail != nil && existDetail.FileId != "" {
		helpers.AppLogger.Debugf("115 目标%s已存在，跳过复制以避免覆盖：%s", kind, destTargetPath)
		return "", nil
	}
	if targetName != srcName {
		interPath := path.Join(destPath, srcName)
		if interDetail, interErr := r.client.GetFsDetailByPath(r.ctx, interPath); interErr != nil && !is115NotFoundError(r.ctx, interErr) {
			helpers.AppLogger.Errorf("115 预检中转%s %s 失败：错误类型=%T", kind, interPath, interErr)
			if r.ctx.Err() != nil {
				return "", interErr
			}
			return "", nil
		} else if interErr == nil && interDetail != nil && interDetail.FileId != "" {
			helpers.AppLogger.Errorf("115 目标目录已存在同名中转%s，拒绝覆盖或误改：%s", kind, interPath)
			return "", nil
		}
	}
	copyRes, err := r.client.CopyWithResult(r.ctx, []string{srcFileID}, destPathId, false)
	if err != nil {
		helpers.AppLogger.Errorf("115 复制%s %s 失败：错误类型=%T", kind, srcName, err)
		if r.ctx.Err() != nil {
			return "", err
		}
		return "", nil
	}
	var newID string
	if copyRes != nil && len(copyRes.Candidates) == 1 && copyRes.Candidates[0].FileID != "" {
		newID = copyRes.Candidates[0].FileID
	} else {
		newDetail, newDetailErr := r.client.GetFsDetailByPath(r.ctx, path.Join(destPath, srcName))
		if newDetailErr != nil || newDetail == nil || newDetail.FileId == "" {
			helpers.AppLogger.Errorf("复制%s %s 到 %s 后，查询新文件 ID 失败：错误类型=%T", kind, srcFileID, path.Join(destPath, srcName), newDetailErr)
			if r.ctx.Err() != nil {
				return "", newDetailErr
			}
			return "", nil
		}
		newID = newDetail.FileId
	}
	if newID == srcFileID {
		helpers.AppLogger.Errorf("115 复制%s返回原文件 ID，拒绝重命名源文件：%s", kind, srcFileID)
		return "", nil
	}
	if targetName != srcName {
		if _, err := r.client.ReName(r.ctx, newID, targetName); err != nil {
			helpers.AppLogger.Errorf("115 重命名%s %s 失败：错误类型=%T", kind, srcName, err)
			if r.ctx.Err() != nil {
				return "", err
			}
			return "", nil
		}
		helpers.AppLogger.Debugf("%s %s 成功重命名为 %s", kind, srcName, targetName)
	}
	return newID, nil
}

func (r *Rename115) move(mediaFile *models.ScrapeMediaFile, destPathId, destPath, newName string) error {
	// helpers.AppLogger.Infof("115 整理文件：%s 到 %s", mediaFile.Path+"/"+mediaFile.VideoFilename, destPath+"/"+newName)
	// 先检查是否已存在，如果已存在，就不移动了
	detail, detailErr := r.client.GetFsDetailByPath(r.ctx, path.Join(destPath, newName))
	if detailErr != nil && !is115NotFoundError(r.ctx, detailErr) {
		return detailErr
	}
	if detailErr != nil || detail == nil || detail.FileId == "" {
		_, err := r.client.Move(r.ctx, []string{mediaFile.VideoFileId}, destPathId)
		if err != nil {
			helpers.AppLogger.Errorf("115 移动文件失败：错误类型=%T", err)
			return err
		} else {
			helpers.AppLogger.Debugf("文件 %s 成功移动到 %s", mediaFile.Path+"/"+mediaFile.VideoFilename, destPath+"/"+newName)
		}
		if mediaFile.VideoFilename != newName {
			// 改名
			_, err := r.client.ReName(r.ctx, mediaFile.VideoFileId, newName)
			if err != nil {
				helpers.AppLogger.Errorf("115 重命名文件失败：错误类型=%T", err)
				return err
			} else {
				helpers.AppLogger.Debugf("文件 %s 成功重命名为 %s", mediaFile.VideoFilename, newName)
			}
		}
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.VideoFileId = mediaFile.VideoFileId
				mediaFile.Media.VideoPickCode = mediaFile.VideoPickCode
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.VideoFileId = mediaFile.VideoFileId
				mediaFile.MediaEpisode.VideoPickCode = mediaFile.VideoPickCode
			}
		}
	} else {
		if detail.FileId != mediaFile.VideoFileId && !isRecorded115VideoRetry(mediaFile, detail) {
			return fmt.Errorf("目标文件已存在，拒绝覆盖或绑定无关文件：%s", path.Join(destPath, newName))
		}
		helpers.AppLogger.Debugf("文件 %s 已在目标位置，无需移动", destPath+"/"+newName)
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.VideoFileId = detail.FileId
				mediaFile.Media.VideoPickCode = detail.PickCode
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.VideoFileId = detail.FileId
				mediaFile.MediaEpisode.VideoPickCode = detail.PickCode
			}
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
			targetSubName := sub.FileName
			if mediaFile.VideoFilename != newName {
				targetSubName = strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			}
			destSubPath := path.Join(destPath, targetSubName)
			existSubDetail, existSubErr := r.client.GetFsDetailByPath(r.ctx, destSubPath)
			if existSubErr != nil && !is115NotFoundError(r.ctx, existSubErr) {
				helpers.AppLogger.Errorf("115 预检目标字幕 %s 失败：错误类型=%T", destSubPath, existSubErr)
				if r.ctx.Err() != nil {
					return existSubErr
				}
				if rec := findRecorded115Subtitle(mediaFile, sub.FileId, targetSubName, sub.FileName); rec != nil {
					movedSubs = append(movedSubs, rec)
				}
				continue
			}
			if existSubErr == nil && existSubDetail != nil && existSubDetail.FileId != "" {
				if existSubDetail.FileId == sub.FileId || isRecorded115Subtitle(mediaFile, existSubDetail.FileId) {
					pickCode := existSubDetail.PickCode
					if pickCode == "" {
						pickCode = sub.PickCode
					}
					movedSubs = append(movedSubs, &models.MediaMetaFiles{
						FileName: targetSubName,
						FileId:   existSubDetail.FileId,
						PickCode: pickCode,
					})
				} else {
					helpers.AppLogger.Errorf("115 目标字幕已存在无关文件，拒绝覆盖或绑定：%s", destSubPath)
				}
				continue
			}
			// 移动字幕文件到新目录，仅在移动成功后写入目标字幕记录；重试失败时保留已落库记录防清空 DB。
			_, err := r.client.Move(r.ctx, []string{sub.FileId}, destPathId)
			if err != nil {
				helpers.AppLogger.Errorf("115 移动字幕文件 %s 失败：错误类型=%T", sub.FileName, err)
				if rec := findRecorded115Subtitle(mediaFile, sub.FileId, targetSubName, sub.FileName); rec != nil {
					movedSubs = append(movedSubs, rec)
				}
				continue
			}
			newSub := &models.MediaMetaFiles{
				FileName: sub.FileName,
				FileId:   sub.FileId,
				PickCode: sub.PickCode,
			}
			// 检查是否需要改名
			if targetSubName != sub.FileName {
				_, err := r.client.ReName(r.ctx, sub.FileId, targetSubName)
				if err != nil {
					helpers.AppLogger.Errorf("115 重命名字幕文件 %s 失败：错误类型=%T", sub.FileName, err)
				} else {
					helpers.AppLogger.Debugf("字幕文件 %s 成功重命名为 %s", sub.FileName, targetSubName)
					newSub.FileName = targetSubName
				}
			}
			movedSubs = append(movedSubs, newSub)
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

	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起转移过去
		if mediaFile.ImageFilesJson != "" {
			if len(mediaFile.ImageFiles) == 0 {
				mediaFile.DecodeJson()
			}
			for _, imageFile := range mediaFile.ImageFiles {
				if imageFile == nil {
					continue
				}
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				destImagePath := path.Join(destPath, newImageName)
				if existImg, existErr := r.client.GetFsDetailByPath(r.ctx, destImagePath); existErr != nil && !is115NotFoundError(r.ctx, existErr) {
					helpers.AppLogger.Errorf("115 预检目标图片文件 %s 失败：错误类型=%T", destImagePath, existErr)
					if r.ctx.Err() != nil {
						return existErr
					}
					continue
				} else if existErr == nil && existImg != nil && existImg.FileId != "" {
					if existImg.FileId != imageFile.FileId {
						helpers.AppLogger.Errorf("115 目标图片文件已存在无关文件，拒绝移动覆盖：%s", destImagePath)
					}
					continue
				}
				// 移动图片文件到新目录
				_, err := r.client.Move(r.ctx, []string{imageFile.FileId}, destPathId)
				if err != nil {
					helpers.AppLogger.Errorf("115 移动图片文件 %s 失败：错误类型=%T", imageFile.FileName, err)
					continue
				}
				// 检查是否需要改名
				if newImageName != imageFile.FileName {
					// 改名
					_, err := r.client.ReName(r.ctx, imageFile.FileId, newImageName)
					if err != nil {
						helpers.AppLogger.Errorf("115 重命名图片文件 %s 失败：错误类型=%T", imageFile.FileName, err)
						continue
					} else {
						helpers.AppLogger.Debugf("图片文件 %s 成功重命名为 %s", imageFile.FileName, newImageName)
					}
				}
			}
		}
		// 移动 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			destNfoPath := path.Join(destPath, newNfoName)
			skipNfo := false
			if existNfo, existErr := r.client.GetFsDetailByPath(r.ctx, destNfoPath); existErr != nil && !is115NotFoundError(r.ctx, existErr) {
				helpers.AppLogger.Errorf("115 预检目标 NFO 文件 %s 失败：错误类型=%T", destNfoPath, existErr)
				if r.ctx.Err() != nil {
					return existErr
				}
				skipNfo = true
			} else if existErr == nil && existNfo != nil && existNfo.FileId != "" {
				if existNfo.FileId != mediaFile.NfoFileId {
					helpers.AppLogger.Errorf("115 目标 NFO 文件已存在无关文件，拒绝移动覆盖：%s", destNfoPath)
				}
				skipNfo = true
			}
			if !skipNfo {
				// 移动 NFO 文件到新目录，移动失败时禁止原地重命名源目录 NFO
				_, err := r.client.Move(r.ctx, []string{mediaFile.NfoFileId}, destPathId)
				if err != nil {
					helpers.AppLogger.Errorf("115 移动 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
				} else if newNfoName != mediaFile.NfoFileName {
					// 改名
					_, err := r.client.ReName(r.ctx, mediaFile.NfoFileId, newNfoName)
					if err != nil {
						helpers.AppLogger.Errorf("115 重命名 NFO 文件 %s 失败：错误类型=%T", mediaFile.NfoFileName, err)
					} else {
						helpers.AppLogger.Debugf("NFO 文件 %s 成功重命名为 %s", mediaFile.NfoFileName, newNfoName)
					}
				}
			}
		}
	}
	return nil
}

func (r *Rename115) copy(mediaFile *models.ScrapeMediaFile, destPathId, destPath, newName string) error {
	// helpers.AppLogger.Infof("115 整理文件：%s 到 %s", filepath.Join(mediaFile.Path, mediaFile.VideoFilename), filepath.Join(destPath, newName))
	var err error
	var videoFileId string = mediaFile.VideoFileId
	var pickcode string = mediaFile.VideoPickCode
	// 先检查是否已存在，如果已存在，就不移动了
	detail, detailErr := r.client.GetFsDetailByPath(r.ctx, path.Join(destPath, newName))
	if detailErr != nil && !is115NotFoundError(r.ctx, detailErr) {
		return detailErr
	}
	if detailErr != nil || detail == nil || detail.FileId == "" {
		if mediaFile.VideoFilename != newName {
			intermediatePath := path.Join(destPath, mediaFile.VideoFilename)
			interDetail, interErr := r.client.GetFsDetailByPath(r.ctx, intermediatePath)
			if interErr != nil && !is115NotFoundError(r.ctx, interErr) {
				return interErr
			}
			if interErr == nil && interDetail != nil && interDetail.FileId != "" {
				return fmt.Errorf("目标目录已存在同名中转文件，拒绝覆盖或误改：%s", intermediatePath)
			}
		}
		copyRes, copyErr := r.client.CopyWithResult(r.ctx, []string{mediaFile.VideoFileId}, destPathId, false)
		if copyErr != nil {
			helpers.AppLogger.Errorf("115 复制文件失败：错误类型=%T", copyErr)
			return copyErr
		}
		helpers.AppLogger.Debugf("文件 %s 成功复制到 %s", filepath.Join(mediaFile.Path, mediaFile.VideoFilename), path.Join(destPath, newName))
		if copyRes != nil && len(copyRes.Candidates) == 1 && copyRes.Candidates[0].FileID != "" {
			videoFileId = copyRes.Candidates[0].FileID
			pickcode = copyRes.Candidates[0].PickCode
			if pickcode == "" {
				if cidDetail, cidErr := r.client.GetFsDetailByCid(r.ctx, videoFileId); cidErr == nil && cidDetail != nil && cidDetail.PickCode != "" {
					pickcode = cidDetail.PickCode
				}
			}
		} else {
			// 复制接口未返回候选新 ID 时，按预检确认过的原名反查新副本（并确保不是原文件 ID）。
			newDetail, newDetailErr := r.client.GetFsDetailByPath(r.ctx, path.Join(destPath, mediaFile.VideoFilename))
			if newDetailErr != nil || newDetail == nil || newDetail.FileId == "" {
				helpers.AppLogger.Errorf("复制文件 %s 到 %s 后，查询新文件 ID 失败：错误类型=%T", mediaFile.VideoFileId, path.Join(destPath, newName), newDetailErr)
				if newDetailErr == nil {
					return fmt.Errorf("复制文件 %s 到 %s 后未查询到新文件 ID", mediaFile.VideoFileId, path.Join(destPath, mediaFile.VideoFilename))
				}
				return newDetailErr
			}
			helpers.AppLogger.Debugf("复制文件 %s 到 %s 后，新文件 ID 为 %s", mediaFile.VideoFilename, path.Join(destPath, mediaFile.VideoFilename), newDetail.FileId)
			videoFileId = newDetail.FileId
			pickcode = newDetail.PickCode
		}
		if videoFileId == mediaFile.VideoFileId {
			return fmt.Errorf("115 复制返回了原文件 ID，拒绝重命名或绑定源文件：%s", videoFileId)
		}
		if mediaFile.VideoFilename != newName {
			// 改名
			_, err = r.client.ReName(r.ctx, videoFileId, newName)
			if err != nil {
				helpers.AppLogger.Errorf("115 重命名文件失败：%s => %s，错误类型=%T", videoFileId, newName, err)
				return err
			} else {
				helpers.AppLogger.Debugf("文件 %s 成功重命名为 %s", filepath.Join(mediaFile.Path, mediaFile.VideoFilename), path.Join(destPath, newName))
			}
		}
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.VideoFileId = videoFileId
				mediaFile.Media.VideoPickCode = pickcode
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.VideoFileId = videoFileId
				mediaFile.MediaEpisode.VideoPickCode = pickcode
			}
		}
	} else {
		if detail.FileId != mediaFile.VideoFileId && !isRecorded115VideoRetry(mediaFile, detail) {
			return fmt.Errorf("目标文件已存在，拒绝覆盖或绑定无关文件：%s", path.Join(destPath, newName))
		}
		helpers.AppLogger.Debugf("文件 %s 已在目标位置，无需复制", destPath+"/"+newName)
		if mediaFile.MediaType != models.MediaTypeTvShow {
			if mediaFile.Media != nil {
				mediaFile.Media.VideoFileId = detail.FileId
				mediaFile.Media.VideoPickCode = detail.PickCode
			}
		} else {
			if mediaFile.MediaEpisode != nil {
				mediaFile.MediaEpisode.VideoFileId = detail.FileId
				mediaFile.MediaEpisode.VideoPickCode = detail.PickCode
			}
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
			// 改名
			newSubName := strings.Replace(sub.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			newSub := &models.MediaMetaFiles{
				FileName: newSubName,
				FileId:   sub.FileId,
				PickCode: sub.PickCode,
			}
			// 先检查目标目录中是否已存在目标名称字幕
			destSubPath := path.Join(destPath, newSubName)
			newSubDetail, newSubDetailErr := r.client.GetFsDetailByPath(r.ctx, destSubPath)
			if newSubDetailErr != nil && !is115NotFoundError(r.ctx, newSubDetailErr) {
				helpers.AppLogger.Errorf("115 预检目标字幕 %s 失败：错误类型=%T", destSubPath, newSubDetailErr)
				if r.ctx.Err() != nil {
					return newSubDetailErr
				}
				if rec := findRecorded115Subtitle(mediaFile, "", newSubName, sub.FileName); rec != nil {
					copiedSubs = append(copiedSubs, rec)
				}
				continue
			}
			if newSubDetailErr == nil && newSubDetail != nil && newSubDetail.FileId != "" {
				if newSubDetail.FileId != sub.FileId && !isRecorded115Subtitle(mediaFile, newSubDetail.FileId) {
					helpers.AppLogger.Errorf("115 目标字幕已存在无关文件，拒绝覆盖或绑定：%s", destSubPath)
					continue
				}
				// 同源或已落库重试字幕，无需重复复制
				newSub.FileId = newSubDetail.FileId
				newSub.PickCode = newSubDetail.PickCode
				copiedSubs = append(copiedSubs, newSub)
				continue
			}
			if newSubName != sub.FileName {
				interSubPath := path.Join(destPath, sub.FileName)
				if interSubDetail, interSubErr := r.client.GetFsDetailByPath(r.ctx, interSubPath); interSubErr != nil && !is115NotFoundError(r.ctx, interSubErr) {
					helpers.AppLogger.Errorf("115 预检中转字幕 %s 失败：错误类型=%T", interSubPath, interSubErr)
					if r.ctx.Err() != nil {
						return interSubErr
					}
					if rec := findRecorded115Subtitle(mediaFile, "", sub.FileName); rec != nil {
						copiedSubs = append(copiedSubs, rec)
					}
					continue
				} else if interSubErr == nil && interSubDetail != nil && interSubDetail.FileId != "" {
					if isRecorded115Subtitle(mediaFile, interSubDetail.FileId) {
						// 首轮已复制生成中转副本但重命名失败，次轮补做重命名并保留实际记录，防止清空 DB SubtitleFiles。
						newSub.FileId = interSubDetail.FileId
						newSub.PickCode = interSubDetail.PickCode
						if _, renameErr := r.client.ReName(r.ctx, newSub.FileId, newSubName); renameErr != nil {
							helpers.AppLogger.Errorf("115 补重命名中转字幕 %s 失败：错误类型=%T", sub.FileName, renameErr)
							newSub.FileName = sub.FileName
						}
						copiedSubs = append(copiedSubs, newSub)
						continue
					}
					helpers.AppLogger.Errorf("115 目标目录已存在同名中转字幕，拒绝覆盖或误改：%s", interSubPath)
					continue
				}
			}
			// 复制字幕文件到新目录
			subCopyRes, err := r.client.CopyWithResult(r.ctx, []string{sub.FileId}, destPathId, false)
			if err != nil {
				helpers.AppLogger.Errorf("115 复制字幕文件 %s 失败：错误类型=%T", sub.FileName, err)
				continue
			}
			if subCopyRes != nil && len(subCopyRes.Candidates) == 1 && subCopyRes.Candidates[0].FileID != "" {
				newSub.FileId = subCopyRes.Candidates[0].FileID
				newSub.PickCode = subCopyRes.Candidates[0].PickCode
				if newSub.PickCode == "" {
					if cidDetail, cidErr := r.client.GetFsDetailByCid(r.ctx, newSub.FileId); cidErr == nil && cidDetail != nil && cidDetail.PickCode != "" {
						newSub.PickCode = cidDetail.PickCode
					}
				}
			} else {
				// 查询新文件 ID
				newSubDetail, newSubDetailErr = r.client.GetFsDetailByPath(r.ctx, path.Join(destPath, sub.FileName))
				if newSubDetailErr != nil || newSubDetail == nil || newSubDetail.FileId == "" {
					helpers.AppLogger.Errorf("复制字幕文件 %s 到 %s 后，查询新文件 ID 失败：错误类型=%T", sub.FileId, path.Join(destPath, sub.FileName), newSubDetailErr)
					continue
				}
				newSub.FileId = newSubDetail.FileId
				newSub.PickCode = newSubDetail.PickCode
			}
			if newSub.FileId == sub.FileId {
				helpers.AppLogger.Errorf("115 复制字幕返回原文件 ID，拒绝重命名源文件：%s", sub.FileId)
				continue
			}
			// 检查是否需要改名
			if newSubName != sub.FileName {
				_, err := r.client.ReName(r.ctx, newSub.FileId, newSubName)
				if err != nil {
					helpers.AppLogger.Errorf("115 重命名字幕文件 %s 失败：错误类型=%T", sub.FileName, err)
					newSub.FileName = sub.FileName
				} else {
					helpers.AppLogger.Debugf("字幕文件 %s 成功重命名为 %s", sub.FileName, newSubName)
				}
			}
			copiedSubs = append(copiedSubs, newSub)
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
	if mediaFile.ScrapeType == models.ScrapeTypeOnlyRename && mediaFile.MediaType == models.MediaTypeOther {
		// 其他类型仅整理时，也需要把图片和 NFO 一起安全复制过去
		if mediaFile.ImageFilesJson != "" {
			if len(mediaFile.ImageFiles) == 0 {
				mediaFile.DecodeJson()
			}
			for _, imageFile := range mediaFile.ImageFiles {
				if imageFile == nil {
					continue
				}
				newImageName := strings.Replace(imageFile.FileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
				newID, err := r.copyAuxFile115("图片文件", imageFile.FileId, imageFile.FileName, destPathId, destPath, newImageName)
				if err != nil {
					return err
				}
				if newID != "" {
					imageFile.FileId = newID
				}
			}
		}
		// 复制 NFO 文件
		if mediaFile.NfoFileId != "" {
			newNfoName := strings.Replace(mediaFile.NfoFileName, oldBaseName, mediaFile.NewVideoBaseName, 1)
			newID, err := r.copyAuxFile115("NFO 文件", mediaFile.NfoFileId, mediaFile.NfoFileName, destPathId, destPath, newNfoName)
			if err != nil {
				return err
			}
			if newID != "" {
				mediaFile.NfoFileId = newID
			}
		}
	}
	return nil
}

func (r *Rename115) CheckAndMkDir(destFullPath string, rootPath, rootPathId string) (string, error) {
	fsDetail, err := r.client.GetFsDetailByPath(r.ctx, destFullPath)
	if err == nil && fsDetail != nil && fsDetail.FileId != "" {
		return fsDetail.FileId, nil
	}
	relPath, err := filepath.Rel(rootPath, destFullPath)
	if err != nil {
		helpers.AppLogger.Errorf("获取相对路径失败：%v", err)
		return "", err
	}
	// 将 newPath 中的 \ 替换为 /
	relPath = strings.ReplaceAll(relPath, "\\", "/")
	if relPath == "" || relPath == "." {
		return rootPathId, nil
	}
	pathParts := strings.SplitSeq(relPath, "/")
	currentParentPath := rootPath
	currentParentId := rootPathId
	for p := range pathParts {
		if p == "" || p == "." {
			continue
		}
		currentCheckPath := filepath.Join(currentParentPath, p)
		// 先检查是否存在
		pDetail, pErr := r.client.GetFsDetailByPath(r.ctx, currentCheckPath)
		if pErr == nil && pDetail != nil && pDetail.FileId != "" {
			currentParentPath = currentCheckPath
			currentParentId = pDetail.FileId
			continue
		}
		// 分段创建目录
		cpId, mErr := r.client.MkDir(r.ctx, currentParentId, p)
		if mErr != nil {
			helpers.AppLogger.Errorf("创建父文件夹 %s 失败：错误类型=%T", currentCheckPath, mErr)
			return "", mErr
		} else {
			helpers.AppLogger.Debugf("父文件夹创建成功，路径：%s，目录 ID：%s", currentCheckPath, cpId)
		}
		currentParentPath = currentCheckPath
		currentParentId = cpId
	}
	return currentParentId, nil
}

const rename115ListPageLimit = 1150

// inspectDirEntries 从 offset=0 开始按 limit=1150 全量分页遍历 115 目录，
// 统计总条目数并检查是否仍存在视频文件或其他子目录。
func (r *Rename115) inspectDirEntries(dirID string, sp *models.ScrapePath) (totalCount int, hasVideo bool, hasOtherDir bool, err error) {
	return r.inspectDirEntriesWithMatcher(dirID, func(fileName string) bool {
		return isRollbackVideoFile(sp, fileName)
	}, false)
}

func (r *Rename115) inspectDirEntriesWithMatcher(dirID string, isVideo func(string) bool, stopOnAny bool) (totalCount int, hasVideo bool, hasOtherDir bool, err error) {
	if r == nil || r.client == nil {
		return 0, false, false, errors.New("115 客户端未初始化")
	}
	offset := 0
	for {
		fsList, listErr := r.client.GetFsList(r.ctx, dirID, true, false, true, offset, rename115ListPageLimit)
		if listErr != nil {
			return 0, false, false, listErr
		}
		if fsList == nil {
			return 0, false, false, errors.New("115 目录列表响应为空")
		}
		if offset == 0 {
			totalCount = fsList.Count
		}
		for _, item := range fsList.Data {
			if item.FileCategory == v115open.TypeDir {
				hasOtherDir = true
				if stopOnAny {
					return totalCount, hasVideo, true, nil
				}
				continue
			}
			if isVideo != nil && isVideo(item.FileName) {
				hasVideo = true
				if stopOnAny {
					return totalCount, true, hasOtherDir, nil
				}
			}
		}
		if hasVideo && hasOtherDir {
			return totalCount, true, true, nil
		}
		if len(fsList.Data) == 0 {
			break
		}
		offset += len(fsList.Data)
		if offset >= fsList.Count {
			break
		}
	}
	return totalCount, hasVideo, hasOtherDir, nil
}

func (r *Rename115) InspectDir(dirPath, dirID string) (bool, bool, error) {
	if r == nil || r.client == nil {
		return false, false, errors.New("115 客户端未初始化，无法检查目录内容")
	}
	targetID := strings.TrimSpace(dirID)
	if targetID == "" && strings.TrimSpace(dirPath) != "" {
		detail, err := r.client.GetFsDetailByPath(r.ctx, dirPath)
		if err != nil {
			if v115open.IsAlreadyDeleted(err) {
				return false, false, os.ErrNotExist
			}
			return false, false, err
		}
		if detail == nil || detail.FileId == "" {
			return false, false, fmt.Errorf("未获取到 115 目录 ID：路径=%s", dirPath)
		}
		targetID = detail.FileId
	}
	if targetID == "" {
		return false, false, errors.New("缺少 115 目录 ID，无法检查目录内容")
	}
	_, hasVideo, hasOtherDir, err := r.inspectDirEntriesWithMatcher(targetID, func(fileName string) bool {
		return isRollbackVideoFile(r.scrapePath, fileName)
	}, true)
	if err != nil {
		if v115open.IsAlreadyDeleted(err) {
			return false, false, os.ErrNotExist
		}
		return false, false, err
	}
	return hasVideo, hasOtherDir, nil
}

// resolveParentID 解析 115 远程路径对应父目录的 CID。
// 根目录 "/" 下的直接子项父目录固定为 "0"；非根父目录经 GetFsDetailByPath 查询并校验非空 FileId。
func (r *Rename115) resolveParentID(remotePath, targetID string) (string, error) {
	if remotePath != "" {
		normalized := strings.ReplaceAll(remotePath, "\\", "/")
		cleaned := path.Clean("/" + normalized)
		if cleaned == "/" {
			return "", fmt.Errorf("不能解析 115 根目录的父目录：%q", remotePath)
		}
		parentPath := path.Dir(cleaned)
		if parentPath == "/" || parentPath == "." || parentPath == "" {
			return "0", nil
		}
		parentDetail, err := r.client.GetFsDetailByPath(r.ctx, parentPath)
		if err != nil {
			return "", err
		}
		if parentDetail == nil || parentDetail.FileId == "" {
			return "", fmt.Errorf("未获取到 115 父目录 ID：路径=%s", parentPath)
		}
		return parentDetail.FileId, nil
	}
	if targetID != "" {
		detail, err := r.client.GetFsDetailByCid(r.ctx, targetID)
		if err != nil {
			return "", err
		}
		if detail == nil || len(detail.Paths) == 0 || detail.Paths[len(detail.Paths)-1].FileId == "" {
			return "", fmt.Errorf("未获取到 115 父目录 ID：文件 ID=%s", targetID)
		}
		return detail.Paths[len(detail.Paths)-1].FileId, nil
	}
	return "", fmt.Errorf("缺少 115 目标路径与 ID，无法解析父目录")
}

func (r *Rename115) RemoveMediaSourcePath(mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) error {
	sourcePathId := mediaFile.PathId
	sourcePath := mediaFile.Path
	if sourcePathId == "" {
		sourcePathId = mediaFile.TvshowPathId
		sourcePath = mediaFile.TvshowPath
	}
	if sourcePathId == "" {
		return nil
	}
	if sourcePathId == mediaFile.SourcePathId || (sp != nil && sourcePathId == sp.SourcePathId) {
		helpers.AppLogger.Warnf("视频文件 %s 所在目录 %s 是来源根路径，不删除", mediaFile.Path, sourcePath)
		return nil
	}
	// 查询 sourcePathId 下是否存在其他视频文件或子目录
	sourceCount, hasVideo, hasOtherDir, err := r.inspectDirEntries(sourcePathId, sp)
	if err != nil {
		helpers.AppLogger.Errorf("获取 115 文件详情失败：路径：%s，文件夹 ID：%s，错误类型=%T", sourcePath, sourcePathId, err)
		return err
	}
	if hasVideo {
		helpers.AppLogger.Debugf("目录 %s 下有其他视频文件，不删除", sourcePathId)
		return nil
	}
	if hasOtherDir {
		helpers.AppLogger.Debugf("目录 %s 下有其他目录，不删除", sourcePath)
		return nil
	}
	if sourceCount == 0 || (sp != nil && sp.ForceDeleteSourcePath) {
		parentId, perr := r.resolveParentID(sourcePath, sourcePathId)
		if perr != nil {
			return perr
		}
		// 删除季文件夹
		ok, err := r.client.Del(r.ctx, []string{sourcePathId}, parentId)
		if err != nil {
			helpers.AppLogger.Errorf("删除 115 文件失败：路径：%s，文件夹 ID：%s，错误类型=%T", mediaFile.Path, mediaFile.PathId, err)
			return err
		}
		if !ok {
			helpers.AppLogger.Errorf("删除 115 文件失败：路径：%s，文件夹 ID：%s", mediaFile.Path, mediaFile.PathId)
			return fmt.Errorf("删除 115 文件夹失败：%s", sourcePathId)
		}
		helpers.AppLogger.Debugf("刮削完成，已尝试删除 115 中的文件夹，路径：%s，文件夹 ID：%s", sourcePath, sourcePathId)
	}
	// 再删除电视剧文件夹
	if mediaFile.MediaType == models.MediaTypeTvShow && mediaFile.PathId != "" && mediaFile.TvshowPathId != "" {
		if (sp != nil && mediaFile.TvshowPathId == sp.SourcePathId) || mediaFile.TvshowPathId == mediaFile.SourcePathId || mediaFile.TvshowPathId == sourcePathId {
			helpers.AppLogger.Debugf("电视剧目录 %s 是来源根路径，不删除", mediaFile.TvshowPath)
			return nil
		}
		fsDetail, err := r.client.GetFsDetailByCid(r.ctx, mediaFile.TvshowPathId)
		if err != nil {
			return err
		}
		_, tvHasVideo, tvHasOtherDir, err := r.inspectDirEntries(mediaFile.TvshowPathId, sp)
		if err != nil {
			helpers.AppLogger.Errorf("获取 115 文件详情失败：路径：%s，文件夹 ID：%s，错误类型=%T", mediaFile.TvshowPath, mediaFile.TvshowPathId, err)
			return err
		}
		if tvHasOtherDir || tvHasVideo {
			helpers.AppLogger.Debugf("电视剧目录 %s 下有其他目录或视频文件，不删除", mediaFile.TvshowPath)
			return nil
		}
		if fsDetail.Count == "0" || (sp != nil && sp.ForceDeleteSourcePath) {
			tvshowParentId := ""
			if len(fsDetail.Paths) > 0 {
				tvshowParentId = fsDetail.Paths[len(fsDetail.Paths)-1].FileId
			}
			ok, err := r.client.Del(r.ctx, []string{mediaFile.TvshowPathId}, tvshowParentId)
			if err != nil {
				helpers.AppLogger.Errorf("删除 115 文件失败：路径：%s，文件夹 ID：%s，错误类型=%T", mediaFile.TvshowPath, mediaFile.TvshowPathId, err)
				return err
			}
			if !ok {
				helpers.AppLogger.Errorf("删除 115 文件失败：路径：%s，文件夹 ID：%s", mediaFile.TvshowPath, mediaFile.TvshowPathId)
				return fmt.Errorf("删除 115 电视剧文件夹失败：%s", mediaFile.TvshowPathId)
			}
			helpers.AppLogger.Debugf("刮削完成，已删除 115 中的电视剧文件夹，路径：%s，文件夹 ID：%s", mediaFile.TvshowPath, mediaFile.TvshowPathId)
		}
	}
	return nil
}

func (r *Rename115) ReadFileContent(fileId string) ([]byte, error) {
	ctx := context.Background()
	url := r.client.GetDownloadUrl(ctx, fileId, v115open.DEFAULTUA, false)
	if url == "" {
		helpers.AppLogger.Errorf("获取 115 文件下载链接失败：PickCode=%s，URL 为空", fileId)
		return nil, errors.New("获取 115 文件下载链接失败，URL 为空")
	}
	// 读取 URL 的内容
	content, err := helpers.ReadFromUrl(url, v115open.DEFAULTUA)
	if err != nil {
		helpers.AppLogger.Errorf("115 读取文件下载链接内容失败：PickCode=%s，原因=%q，错误类型=%T", fileId, helpers.SafeLogError(err), err)
		return nil, err
	}
	return content, nil
}

func (r *Rename115) CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error {
	for _, f := range files {
		// 检查是否存在
		fsDetail, err := r.client.GetFsDetailByPath(r.ctx, f.FullFilePath)
		if err != nil || fsDetail == nil || fsDetail.FileId == "" {
			helpers.AppLogger.Debugf("115 文件不存在，无需删除：路径：%s", f.FullFilePath)
			continue
		}
		// 查询父目录
		parentID, err := r.resolveParentID(f.FullFilePath, fsDetail.FileId)
		if err != nil {
			helpers.AppLogger.Errorf("获取 115 父目录 ID 失败：路径：%s，错误类型=%T", f.FullFilePath, err)
			continue
		}
		ok, err := r.client.Del(r.ctx, []string{fsDetail.FileId}, parentID)
		if err != nil {
			helpers.AppLogger.Errorf("删除 115 文件失败：路径：%s，错误类型=%T", f.FullFilePath, err)
			continue
		}
		if !ok {
			helpers.AppLogger.Errorf("删除 115 文件失败：路径：%s", f.FullFilePath)
			continue
		}
		helpers.AppLogger.Debugf("删除 115 文件成功，路径：%s", f.FullFilePath)
	}
	return nil
}

func (r *Rename115) MoveFiles(f models.MoveNewFileToSourceFile) error {
	// 检查是否存在
	fsDetail, err := r.client.GetFsDetailByPath(r.ctx, f.FileFullPath)
	if err != nil && !is115NotFoundError(r.ctx, err) {
		return err
	}
	if err == nil && (fsDetail != nil && fsDetail.FileId != "") {
		if fsDetail.FileId == f.FileId {
			helpers.AppLogger.Debugf("115 文件已在目标路径，无需移动：路径：%s", f.FileFullPath)
			return nil
		}
		return fmt.Errorf("回滚目标文件已存在，拒绝覆盖：%s", f.FileFullPath)
	}
	// 移动文件
	_, err = r.client.Move(r.ctx, []string{f.FileId}, f.PathId)
	if err != nil {
		helpers.AppLogger.Errorf("移动 115 文件失败：新路径：%s，错误类型=%T", f.FileFullPath, err)
		return err
	}
	helpers.AppLogger.Debugf("移动 115 文件成功，%s => %s", f.FileId, f.FileFullPath)
	return nil
}

func (r *Rename115) DeleteDir(dirPath, pathId string) error {
	if r == nil || r.client == nil {
		return errors.New("115 客户端未初始化")
	}
	targetID := strings.TrimSpace(pathId)
	if targetID == "" && strings.TrimSpace(dirPath) != "" {
		detail, err := r.client.GetFsDetailByPath(r.ctx, dirPath)
		if err != nil {
			if v115open.IsAlreadyDeleted(err) {
				return os.ErrNotExist
			}
			helpers.AppLogger.Errorf("解析 115 目录 ID 失败：路径：%s，错误类型=%T", dirPath, err)
			return err
		}
		if detail == nil || detail.FileId == "" {
			return fmt.Errorf("未获取到 115 目录 ID：路径=%s", dirPath)
		}
		targetID = detail.FileId
	}
	if targetID == "" {
		return errors.New("缺少 115 目录 ID，无法删除目录")
	}
	parentID, err := r.resolveParentID(dirPath, targetID)
	if err != nil {
		if v115open.IsAlreadyDeleted(err) {
			return os.ErrNotExist
		}
		helpers.AppLogger.Errorf("获取 115 父目录 ID 失败：路径：%s，错误类型=%T", dirPath, err)
		return err
	}
	// 删除目录
	ok, err := r.client.Del(r.ctx, []string{targetID}, parentID)
	if err != nil {
		if v115open.IsAlreadyDeleted(err) {
			return os.ErrNotExist
		}
		helpers.AppLogger.Errorf("删除 115 目录失败：路径：%s，错误类型=%T", targetID, err)
		return err
	}
	if !ok {
		helpers.AppLogger.Errorf("删除 115 目录失败：路径：%s", targetID)
		return fmt.Errorf("删除 115 目录失败：%s", targetID)
	}
	helpers.AppLogger.Debugf("删除 115 目录成功，路径：%s", targetID)
	return nil
}

func (r *Rename115) Rename(fileId, newName string) error {
	// 重命名文件
	_, err := r.client.ReName(r.ctx, fileId, newName)
	if err != nil {
		helpers.AppLogger.Errorf("重命名 115 文件失败：%s => %s，错误类型=%T", fileId, newName, err)
		return err
	}
	helpers.AppLogger.Debugf("重命名 115 文件成功，%s => %s", fileId, newName)
	return nil
}

// 检查文件是否存在，存在就重命名，并返回新的文件 ID
func (r *Rename115) ExistsAndRename(fileId, newName string) (string, error) {
	// 检查是否存在
	fsDetail, err := r.client.GetFsDetailByCid(r.ctx, fileId)
	if err != nil {
		if is115NotFoundError(r.ctx, err) {
			helpers.AppLogger.Debugf("115 文件不存在，无需重命名：文件 ID：%s", fileId)
			return "", nil
		}
		return "", err
	}
	if fsDetail == nil || fsDetail.FileId == "" {
		helpers.AppLogger.Debugf("115 文件不存在，无需重命名：文件 ID：%s", fileId)
		return "", nil
	}
	// 如果文件名未变化，则不需要重命名
	if fsDetail.FileName == newName {
		helpers.AppLogger.Debugf("115 文件名未变化，无需重命名：文件 ID：%s", fileId)
		return fileId, nil
	}
	// 重命名文件
	_, err = r.client.ReName(r.ctx, fileId, newName)
	if err != nil {
		helpers.AppLogger.Errorf("重命名 115 文件失败：%s => %s，错误类型=%T", fileId, newName, err)
		return "", err
	}
	helpers.AppLogger.Debugf("重命名 115 文件成功，%s => %s", fileId, newName)
	return fileId, nil
}
