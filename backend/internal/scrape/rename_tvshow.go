package scrape

import (
	"context"
	"errors"
	"fmt"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/scrape/rename"
)

// 重命名电视剧文件
type renameTvShowImpl struct {
	scrapePath *models.ScrapePath
	ctx        context.Context
	renameImpl renameImpl
}

func NewRenameTvShowImpl(scrapePath *models.ScrapePath, ctx context.Context, v115Client *v115open.OpenClient, openlistClient *openlist.Client, baiduPanClient *baidupan.Client) renameImpl {
	var ri renameImpl
	switch scrapePath.SourceType {
	case models.SourceType115:
		ri = rename.NewRename115(ctx, scrapePath, v115Client)
	case models.SourceTypeOpenList:
		ri = rename.NewRenameOpenList(ctx, scrapePath, openlistClient)
	case models.SourceTypeBaiduPan:
		ri = rename.NewRenameBaiduPan(ctx, scrapePath, baiduPanClient)
	default:
		ri = rename.NewRenameLocal(ctx, scrapePath)
	}
	return &renameTvShowImpl{
		scrapePath: scrapePath,
		ctx:        ctx,
		renameImpl: ri,
	}
}

func (r *renameTvShowImpl) RenameAndMove(mediaFile *models.ScrapeMediaFile, destPath, destPathId, newName string) error {
	if mediaFile.NewPathId == "" {
		helpers.AppLogger.Errorf("新目录 ID 为空，无法改名和移动文件")
		return errors.New("新目录 ID 为空")
	}
	if newName == "" {
		newName = fmt.Sprintf("%s%s", mediaFile.NewVideoBaseName, mediaFile.VideoExt)
	}
	helpers.AppLogger.Debugf("开始根据整理规则重命名或移动文件：%s", newName)
	if err := r.renameImpl.RenameAndMove(mediaFile, mediaFile.GetDestFullSeasonPath(), mediaFile.NewSeasonPathId, newName); err != nil {
		return err
	}
	return nil
}

func (r *renameTvShowImpl) CheckAndMkDir(destFullPath, rootPath, rootPathId string) (string, error) {
	return r.renameImpl.CheckAndMkDir(destFullPath, rootPath, rootPathId)
}

func (r *renameTvShowImpl) RemoveMediaSourcePath(mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) error {
	return r.renameImpl.RemoveMediaSourcePath(mediaFile, sp)
}

func (r *renameTvShowImpl) ReadFileContent(fileId string) ([]byte, error) {
	return r.renameImpl.ReadFileContent(fileId)
}

func (r *renameTvShowImpl) CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error {
	return r.renameImpl.CheckAndDeleteFiles(mediaFile, files)
}

func (r *renameTvShowImpl) MoveFiles(f models.MoveNewFileToSourceFile) error {
	return r.renameImpl.MoveFiles(f)
}

func (r *renameTvShowImpl) InspectDir(dirPath, dirID string) (bool, bool, error) {
	return r.renameImpl.InspectDir(dirPath, dirID)
}

func (r *renameTvShowImpl) DeleteDir(path, pathId string) error {
	return r.renameImpl.DeleteDir(path, pathId)
}

func (r *renameTvShowImpl) Rename(fileId, newName string) error {
	return r.renameImpl.Rename(fileId, newName)
}

func (r *renameTvShowImpl) ExistsAndRename(fileId, newName string) (string, error) {
	return r.renameImpl.ExistsAndRename(fileId, newName)
}
