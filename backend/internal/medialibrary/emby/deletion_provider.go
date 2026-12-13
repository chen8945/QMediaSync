package emby

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type embyDelete115Client interface {
	GetFsDetailByCidForDeletion(context.Context, string) (*v115open.FileDetail, error)
	GetFsListWithOptions(context.Context, string, bool, bool, bool, int, int, v115open.FileListOptions) (*v115open.FileListResp, error)
	DelOnceGuarded(context.Context, []string, string, func() error) (bool, error)
}

type embyDeleteBaiduClient interface {
	GetFileDetail(context.Context, string, int32) (*baidupan.FileDetail, error)
	GetFileListWithOptions(context.Context, string, int, int32, int32, int32, baidupan.FileListOptions) ([]*baidupan.FileInfo, error)
	Del(context.Context, []string) error
}

type embyDeleteOpenListClient interface {
	FileDetailContext(context.Context, string) (*openlist.FileDetail, error)
	FileListWithRefresh(context.Context, string, int, int, bool) (*openlist.FileListResp, error)
	DelContext(context.Context, string, []string) error
}

type embyDeleteProvider struct {
	source          models.SourceType
	accountID       uint
	accountIdentity string
	v115            embyDelete115Client
	baidu           embyDeleteBaiduClient
	openlist        embyDeleteOpenListClient
}

// NewDeleteProvider 按原账号获取当前凭据并构造云盘删盘执行器；账号不存在或主体已变更时拒绝执行。
func NewDeleteProvider(file models.EmbyFrozenFile) (EmbyDeleteProvider, error) {
	if file.SourceType != models.SourceType115 && file.SourceType != models.SourceTypeBaiduPan && file.SourceType != models.SourceTypeOpenList {
		return nil, ErrEmbyDeleteUnsupported
	}
	if file.AccountID == 0 || file.AccountIdentity == "" {
		return nil, models.ErrEmbyDeleteUnverified
	}
	var account models.Account
	if err := db.Db.First(&account, file.AccountID).Error; err != nil {
		return nil, fmt.Errorf("读取媒体服务器删除原账号：%w", err)
	}
	if account.SourceType != file.SourceType || models.EmbyAccountIdentity(account) != file.AccountIdentity {
		return nil, models.ErrEmbyDeleteUnverified
	}
	p := &embyDeleteProvider{source: file.SourceType, accountID: file.AccountID, accountIdentity: file.AccountIdentity}
	switch file.SourceType {
	case models.SourceType115:
		p.v115 = clients.Get115Client(&account)
	case models.SourceTypeBaiduPan:
		p.baidu = clients.GetBaiDuPanClient(&account)
	case models.SourceTypeOpenList:
		p.openlist = clients.GetOpenListClient(&account)
	}
	return p, nil
}

// UsesCachedDeletionListing 标记 List 自身已使用执行期目录清单缓存，避免 ListEmbyDeletionDirectory 重复包装等待。
func (*embyDeleteProvider) UsesCachedDeletionListing() bool {
	return true
}

func (p *embyDeleteProvider) validate(ctx context.Context, file models.EmbyFrozenFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if file.SourceType != p.source || file.AccountID != p.accountID || file.AccountIdentity != p.accountIdentity || file.Reason != "" {
		return models.ErrEmbyDeleteUnverified
	}
	if p.source == models.SourceTypeBaiduPan {
		if EmbyFrozenPhysicalID(file) == "" {
			return models.ErrEmbyDeleteUnverified
		}
	}
	if _, valid := models.EmbyRemoteDirectory(file.Path); !valid || file.FileID == "" || !EmbyDeleteBasename(file.FileName) || p.source == models.SourceType115 && file.ParentID == "" {
		return models.ErrEmbyDeleteUnverified
	}
	return nil
}

func (p *embyDeleteProvider) Stat(ctx context.Context, file models.EmbyFrozenFile) (models.EmbyRemoteFile, error) {
	if file.SourceType != p.source || file.AccountID != p.accountID || file.AccountIdentity != p.accountIdentity || file.Reason != "" {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	if file.ExternalSource && (file.SyncFileID != 0 || file.SyncPathID != 0) {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	remote, err := CachedEmbyDeletionStat(ctx, file, func() (models.EmbyRemoteFile, error) { return p.statFresh(ctx, file) })
	if err == nil && file.ExternalSource && !EmbyDeletionStatComplete(file, remote) {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	return remote, err
}

func (p *embyDeleteProvider) statFresh(ctx context.Context, file models.EmbyFrozenFile) (models.EmbyRemoteFile, error) {
	if file.ExternalSource && (p.source == models.SourceType115 || p.source == models.SourceTypeBaiduPan) {
		if err := ctx.Err(); err != nil {
			return models.EmbyRemoteFile{}, err
		}
		if file.SyncFileID != 0 || file.SyncPathID != 0 || EmbyFrozenPhysicalID(file) == "" {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
	} else {
		if err := p.validate(ctx, file); err != nil {
			return models.EmbyRemoteFile{}, err
		}
	}
	if p.source == models.SourceTypeBaiduPan && file.ExternalSource && (file.Path == "" || file.FileName == "") {
		return p.statExternalBaidu(ctx, file)
	}
	switch p.source {
	case models.SourceType115:
		detail, err := p.v115.GetFsDetailByCidForDeletion(ctx, file.FileID)
		if v115open.IsAlreadyDeleted(err) {
			return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
		}
		if err != nil {
			return models.EmbyRemoteFile{}, EmbyDeleteProviderError("115 文件详情", err)
		}
		if detail == nil || detail.FileId == "" || len(detail.Paths) == 0 || detail.Paths[len(detail.Paths)-1].FileId == "" || !EmbyDeleteBasename(detail.FileName) || (detail.FileCategory != v115open.TypeFile && detail.FileCategory != v115open.TypeDir) {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		directory, valid := models.EmbyRemoteDirectory(EmbyDeleteDirectory(detail.Path))
		if !valid {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		if file.ExternalSource {
			if detail.FileCategory != v115open.TypeFile || detail.FileId != file.FileID || file.PickCode != "" && detail.PickCode != file.PickCode {
				return models.EmbyRemoteFile{}, models.ErrEmbyIdentityAmbiguous
			}
			var err error
			directory, err = emby115SourceDirectory(detail)
			if err != nil {
				return models.EmbyRemoteFile{}, err
			}
		}
		createdAtSec, _ := strconv.ParseInt(detail.Ptime, 10, 64)
		mtimeMs, mtimeOK := helpers.SafeMultiplyInt64(detail.ModifiedAt(), 1000)
		createdAtMs, createdOK := helpers.SafeMultiplyInt64(createdAtSec, 1000)
		if !mtimeOK || !createdOK {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		return models.EmbyRemoteFile{FileID: detail.FileId, ParentID: detail.Paths[len(detail.Paths)-1].FileId, FileName: detail.FileName, Path: directory, PickCode: detail.PickCode, SHA1: detail.Sha1, FileSize: detail.FileSizeByte, MTime: mtimeMs, FileCreatedAt: createdAtMs, IsDir: detail.FileCategory == v115open.TypeDir}, nil
	case models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		// 无结构化 not-found 的客户端用完整新鲜目录证明缺失，不能解析错误文案。
		files, err := p.List(ctx, file)
		if err != nil {
			if p.source == models.SourceTypeBaiduPan {
				// 原父目录可能已随目录操作消失；单独查原 fsid，不能把列表错误当缺失。
				_, identityErr := p.baidu.GetFileDetail(ctx, EmbyFrozenPhysicalID(file), 0)
				if errors.Is(identityErr, baidupan.ErrFileAbsent) {
					return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
				}
				if identityErr != nil {
					return models.EmbyRemoteFile{}, EmbyDeleteProviderError("百度网盘原文件详情", identityErr)
				}
				return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
			}
			return models.EmbyRemoteFile{}, err
		}
		for _, current := range files {
			if current.FileName != file.FileName {
				if current.FileID == EmbyFrozenPhysicalID(file) || (file.OpenlistObjectID != "" && current.OpenlistObjectID == file.OpenlistObjectID) {
					return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
				}
				continue
			}
			if p.source == models.SourceTypeBaiduPan {
				return current, nil
			}
			return p.statOpenListDetail(ctx, file, current)
		}
		if p.source == models.SourceTypeBaiduPan {
			_, err := p.baidu.GetFileDetail(ctx, EmbyFrozenPhysicalID(file), 0)
			if errors.Is(err, baidupan.ErrFileAbsent) {
				return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
			}
			if err != nil {
				return models.EmbyRemoteFile{}, EmbyDeleteProviderError("百度网盘原文件详情", err)
			}
			// 原 ID 仍存在但不在冻结路径，不能把移动当成已删除。
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
	default:
		return models.EmbyRemoteFile{}, ErrEmbyDeleteUnsupported
	}
}

func embyRemoteFileMatchesObservation(observed, current models.EmbyRemoteFile) bool {
	sameMTime := (observed.MTime == 0 && current.MTime == 0) ||
		(observed.MTime != 0 && current.MTime != 0 && helpers.SameSecondUnixMilli(observed.MTime, current.MTime))
	if !sameMTime {
		return false
	}
	observed.MTime, current.MTime = 0, 0
	return observed == current
}

func (p *embyDeleteProvider) statOpenListDetail(ctx context.Context, file models.EmbyFrozenFile, listed models.EmbyRemoteFile) (models.EmbyRemoteFile, error) {
	detail, err := p.openlist.FileDetailContext(ctx, path.Join(file.Path, file.FileName))
	if err != nil {
		return models.EmbyRemoteFile{}, EmbyDeleteProviderError("OpenList 文件详情", err)
	}
	if detail == nil {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	observed, err := embyRemoteOpenList(file.Path, openlist.FileListItemInfo{Name: detail.Name, ID: detail.ID, Size: detail.Size, IsDir: detail.IsDir, Modified: detail.Modified, HashInfoMap: detail.HashInfoMap})
	if err != nil || !embyRemoteFileMatchesObservation(observed, listed) {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	return observed, nil
}

// emby115SourceDirectory 从完整祖先链核对文件真实目录，不赋予任何历史目录删除权限。
func emby115SourceDirectory(detail *v115open.FileDetail) (string, error) {
	if detail == nil || detail.FileId == "" || !EmbyDeleteBasename(detail.FileName) || len(detail.Paths) == 0 || detail.Paths[0].FileId != "0" {
		return "", models.ErrEmbyIdentityAmbiguous
	}
	seen := map[string]bool{detail.FileId: true}
	directory := "/"
	for i, parent := range detail.Paths {
		if parent.FileId == "" || seen[parent.FileId] || i > 0 && !EmbyDeleteBasename(parent.Name) {
			return "", models.ErrEmbyIdentityAmbiguous
		}
		seen[parent.FileId] = true
		if i > 0 {
			directory = path.Join(directory, parent.Name)
		}
	}
	if detail.Path != "" && "/"+strings.TrimPrefix(detail.Path, "/") != directory {
		return "", models.ErrEmbyIdentityAmbiguous
	}
	return directory, nil
}

func (p *embyDeleteProvider) statExternalBaidu(ctx context.Context, file models.EmbyFrozenFile) (models.EmbyRemoteFile, error) {
	identity := EmbyFrozenPhysicalID(file)
	detail, err := p.baidu.GetFileDetail(ctx, identity, 0)
	if errors.Is(err, baidupan.ErrFileAbsent) {
		return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
	}
	if err != nil {
		return models.EmbyRemoteFile{}, EmbyDeleteProviderError("百度网盘原文件详情", err)
	}
	if detail == nil || detail.FsID == 0 || strconv.FormatUint(detail.FsID, 10) != identity || detail.IsDir != 0 || detail.Size > math.MaxInt64 || detail.ServerMtime > math.MaxInt64/1000 || detail.ServerCtime > math.MaxInt64/1000 || !EmbyDeleteBasename(detail.FileName) || path.Base(detail.Path) != detail.FileName {
		return models.EmbyRemoteFile{}, models.ErrEmbyIdentityAmbiguous
	}
	full, valid := models.EmbyRemoteDirectory(detail.Path)
	if !valid || !strings.HasPrefix(detail.Path, "/") || full != detail.Path {
		return models.EmbyRemoteFile{}, models.ErrEmbyIdentityAmbiguous
	}
	directory := path.Dir(full)
	return models.EmbyRemoteFile{FileID: identity, ParentID: directory, Path: directory, FileName: detail.FileName, FileSize: int64(detail.Size), MTime: int64(detail.ServerMtime) * 1000, FileCreatedAt: int64(detail.ServerCtime) * 1000}, nil
}

// List 只在当前持有范围的执行内复用完整清单；旧单目标调用仍每次读取。
func (p *embyDeleteProvider) List(ctx context.Context, file models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error) {
	if err := p.validate(ctx, file); err != nil {
		return nil, err
	}
	return CachedEmbyDeletionListing(ctx, file, func() ([]models.EmbyRemoteFile, error) { return p.listFresh(ctx, file) })
}

func (p *embyDeleteProvider) listFresh(ctx context.Context, file models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error) {
	if err := p.validate(ctx, file); err != nil {
		return nil, err
	}
	version, idle := uint64(0), true
	if p.source == models.SourceType115 {
		version, idle = v115open.DirectoryReadVersion(p.accountID, file.ParentID)
		if !idle {
			return nil, models.ErrEmbyDeleteUnverified
		}
	}
	checkVersion := func() error {
		if p.source == models.SourceType115 {
			current, idle := v115open.DirectoryReadVersion(p.accountID, file.ParentID)
			if !idle || current != version {
				return models.ErrEmbyDeleteUnverified
			}
		}
		return nil
	}
	var files []models.EmbyRemoteFile
	seenNames, seenIDs := map[string]bool{}, map[string]bool{}
	total := int64(-1)
	for offset := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var page []models.EmbyRemoteFile
		switch p.source {
		case models.SourceType115:
			if file.ParentID == "" {
				return nil, models.ErrEmbyDeleteUnverified
			}
			response, err := p.v115.GetFsListWithOptions(ctx, file.ParentID, true, true, true, offset, embyDeleteListPageSize, v115open.FileListOptions{Order: "file_name", Asc: "1"})
			if err != nil {
				return nil, EmbyDeleteProviderError("115 目录清单", err)
			}
			if response == nil || response.Count < 0 || len(response.Path) == 0 || response.Path[len(response.Path)-1].FileId.String() != file.ParentID || !models.EmbyRemoteDirectoriesMatch(p.source, EmbyDeleteDirectory(response.PathStr), file.Path) {
				return nil, models.ErrEmbyDeleteUnverified
			}
			if total != -1 && total != int64(response.Count) {
				return nil, models.ErrEmbyDeleteUnverified
			}
			total = int64(response.Count)
			if response.Offset.String() != "" && response.Offset.String() != strconv.Itoa(offset) {
				return nil, models.ErrEmbyDeleteUnverified
			}
			for _, f := range response.Data {
				if f.Pid != file.ParentID || f.FileId == "" || (f.FileCategory != v115open.TypeFile && f.FileCategory != v115open.TypeDir) || (f.Aid != "" && f.Aid != "1") {
					return nil, models.ErrEmbyDeleteUnverified
				}
				mtimeMs, ok := helpers.SafeMultiplyInt64(f.ModifiedAt(), 1000)
				if !ok {
					return nil, models.ErrEmbyDeleteUnverified
				}
				page = append(page, models.EmbyRemoteFile{FileID: f.FileId, ParentID: f.Pid, FileName: f.FileName, Path: file.Path, PickCode: f.PickCode, SHA1: f.Sha1, FileSize: f.FileSize, MTime: mtimeMs, IsDir: f.FileCategory == v115open.TypeDir})
			}
		case models.SourceTypeBaiduPan:
			if offset > math.MaxInt32 {
				return nil, models.ErrEmbyDeleteUnverified
			}
			ascending := int32(0)
			response, err := p.baidu.GetFileListWithOptions(ctx, file.Path, 0, 1, int32(offset), embyDeleteListPageSize, baidupan.FileListOptions{Order: "name", Desc: &ascending})
			if err != nil {
				return nil, EmbyDeleteProviderError("百度网盘目录清单", err)
			}
			if response == nil {
				return nil, models.ErrEmbyDeleteUnverified
			}
			for _, f := range response {
				if f == nil || f.FsId == 0 || f.Size > math.MaxInt64 || f.ServerMtime > math.MaxInt64/1000 || f.IsDir > 1 || path.Dir(f.Path) != EmbyDeleteDirectory(file.Path) || path.Base(f.Path) != f.ServerFilename {
					return nil, models.ErrEmbyDeleteUnverified
				}
				page = append(page, models.EmbyRemoteFile{FileID: strconv.FormatUint(f.FsId, 10), ParentID: file.ParentID, FileName: f.ServerFilename, Path: file.Path, SHA1: f.Md5, FileSize: int64(f.Size), MTime: int64(f.ServerMtime) * 1000, IsDir: f.IsDir == 1})
			}
		case models.SourceTypeOpenList:
			response, err := p.openlist.FileListWithRefresh(ctx, file.Path, offset/embyDeleteListPageSize+1, embyDeleteListPageSize, true)
			if err != nil {
				return nil, EmbyDeleteProviderError("OpenList 目录清单", err)
			}
			if response == nil || response.Total < 0 || (total != -1 && total != response.Total) {
				return nil, models.ErrEmbyDeleteUnverified
			}
			total = response.Total
			for _, f := range response.Content {
				current, err := embyRemoteOpenList(file.Path, f)
				if err != nil {
					return nil, err
				}
				page = append(page, current)
			}
		default:
			return nil, ErrEmbyDeleteUnsupported
		}
		if len(page) > embyDeleteListPageSize {
			return nil, models.ErrEmbyDeleteUnverified
		}
		for _, current := range page {
			if !EmbyDeleteBasename(current.FileName) || seenNames[current.FileName] || (current.FileID != "" && seenIDs[current.FileID]) {
				return nil, models.ErrEmbyDeleteUnverified
			}
			seenNames[current.FileName], seenIDs[current.FileID] = true, true
			files = append(files, current)
		}
		if total >= 0 {
			if int64(len(files)) > total || (len(page) == 0 && int64(len(files)) != total) {
				return nil, models.ErrEmbyDeleteUnverified
			}
			if int64(len(files)) == total {
				if err := checkVersion(); err != nil {
					return nil, err
				}
				return files, nil
			}
		} else if len(page) < embyDeleteListPageSize {
			if err := checkVersion(); err != nil {
				return nil, err
			}
			return files, nil
		}
		if len(page) != embyDeleteListPageSize {
			return nil, models.ErrEmbyDeleteUnverified
		}
		offset += len(page)
	}
}

func embyRemoteOpenList(directory string, f openlist.FileListItemInfo) (models.EmbyRemoteFile, error) {
	if !EmbyDeleteBasename(f.Name) || f.Size < 0 {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	mtime := int64(0)
	if f.Modified != "" {
		parsedMs, err := helpers.ParseRFC3339UnixMilli(f.Modified)
		if err != nil {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		mtime = parsedMs
	}
	sha1, md5 := openlist.KnownHashes(f.HashInfoMap)
	return models.EmbyRemoteFile{FileID: path.Join(directory, f.Name), ParentID: directory, FileName: f.Name, Path: directory, OpenlistObjectID: f.ID, OpenlistSHA1: sha1, OpenlistMD5: md5, FileSize: f.Size, MTime: mtime, IsDir: f.IsDir}, nil
}

func (p *embyDeleteProvider) Delete(ctx context.Context, file models.EmbyFrozenFile, beforeDelete func() error) (bool, error) {
	defer InvalidateEmbyDeletionListings(ctx, file, false)
	if beforeDelete == nil {
		return false, models.ErrEmbyDeleteUnverified
	}
	deadline := time.Now().Add(EmbyDeletePreflightValidity)
	current, err := p.Stat(ctx, file)
	if err != nil {
		return false, err
	}
	beforeDelete = embyDeleteFreshGuard(ctx, EmbyDeletionListingDeadline(ctx, file, deadline), beforeDelete)
	if !EmbyProviderFileMatches(file, current) {
		return false, models.ErrEmbyDeleteUnverified
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if p.source != models.SourceType115 {
		if err := beforeDelete(); err != nil {
			return false, err
		}
	}
	switch p.source {
	case models.SourceType115:
		return p.delete115(ctx, []string{current.FileID}, current.ParentID, beforeDelete)
	case models.SourceTypeBaiduPan:
		err = p.baidu.Del(ctx, []string{path.Join(current.Path, current.FileName)})
	case models.SourceTypeOpenList:
		err = p.openlist.DelContext(ctx, current.Path, []string{current.FileName})
	default:
		return false, ErrEmbyDeleteUnsupported
	}
	if err != nil {
		return false, EmbyDeleteProviderError("网盘文件删除", err)
	}
	return true, nil
}
