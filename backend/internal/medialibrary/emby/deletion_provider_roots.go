package emby

import (
	"context"
	"errors"
	"path"
	"strconv"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/models"
)

func (p *embyDeleteProvider) LocateDirectory(ctx context.Context, id string) (models.EmbyRemoteFile, error) {
	if err := ctx.Err(); err != nil {
		return models.EmbyRemoteFile{}, err
	}
	if !p.SupportsDirectoryDelete() {
		return models.EmbyRemoteFile{}, ErrEmbyDeleteUnsupported
	}
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || number <= 0 || p.accountID == 0 || p.accountIdentity == "" {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	if p.source == models.SourceType115 {
		detail, err := p.v115.GetFsDetailByCidForDeletion(ctx, id)
		if v115open.IsAlreadyDeleted(err) {
			return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
		}
		if err != nil {
			return models.EmbyRemoteFile{}, EmbyDeleteProviderError("115 保护目录定位", err)
		}
		if detail == nil || detail.FileId != id || detail.FileCategory != v115open.TypeDir || !EmbyDeleteBasename(detail.FileName) || len(detail.Paths) == 0 {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		parent := detail.Paths[len(detail.Paths)-1].FileId
		if parent == "" {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		directory, valid := models.EmbyRemoteDirectory(EmbyDeleteDirectory(detail.Path))
		if !valid {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		return models.EmbyRemoteFile{FileID: id, ParentID: parent, FileName: detail.FileName, Path: directory, IsDir: true}, nil
	}
	detail, err := p.baidu.GetFileDetail(ctx, id, 0)
	if errors.Is(err, baidupan.ErrFileAbsent) {
		return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
	}
	if err != nil {
		return models.EmbyRemoteFile{}, EmbyDeleteProviderError("百度网盘保护目录定位", err)
	}
	if detail == nil || strconv.FormatUint(detail.FsID, 10) != id || detail.IsDir != 1 || !EmbyDeleteBasename(detail.FileName) || path.Base(detail.Path) != detail.FileName {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	full, valid := models.EmbyRemoteDirectory(detail.Path)
	if !valid {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	return models.EmbyRemoteFile{FileID: id, FileName: detail.FileName, Path: path.Dir(full), IsDir: true}, nil
}
