package emby

import (
	"context"
	"errors"
	"path"
	"strconv"
	"time"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/models"
)

func (p *embyDeleteProvider) BatchLimits() (int, int) {
	return EmbyDeleteBatchMaxFiles, EmbyDeleteBatchMaxBytes
}

func (p *embyDeleteProvider) validateBatch(ctx context.Context, files []models.EmbyFrozenFile) error {
	maxFiles, maxBytes := p.BatchLimits()
	if len(files) == 0 || len(files) > maxFiles {
		return models.ErrEmbyDeleteUnverified
	}
	first := files[0]
	ids, names := make(map[string]bool, len(files)), make(map[string]bool, len(files))
	for _, file := range files {
		if err := p.validate(ctx, file); err != nil {
			return err
		}
		if file.ParentID != first.ParentID || !models.EmbyRemoteDirectoriesMatch(p.source, file.Path, first.Path) || ids[EmbyFrozenPhysicalID(file)] || names[file.FileName] {
			return models.ErrEmbyDeleteUnverified
		}
		if p.source == models.SourceType115 {
			id, err := strconv.ParseUint(file.FileID, 10, 64)
			if err != nil || id == 0 {
				return models.ErrEmbyDeleteUnverified
			}
		}
		ids[EmbyFrozenPhysicalID(file)], names[file.FileName] = true, true
	}
	size, err := EmbyDeleteBatchPayloadSize(files)
	if err != nil {
		return err
	}
	if size > maxBytes {
		return models.ErrEmbyDeleteUnverified
	}
	return nil
}

func (p *embyDeleteProvider) DeleteBatch(ctx context.Context, files []models.EmbyFrozenFile, beforeDelete func() error) (bool, error) {
	if beforeDelete == nil {
		return false, models.ErrEmbyDeleteUnverified
	}
	deadline := time.Now().Add(EmbyDeletePreflightValidity)
	if err := p.validateBatch(ctx, files); err != nil {
		return false, err
	}
	defer InvalidateEmbyDeletionListings(ctx, files[0], false)
	// 一份完整列表验证整包；不为每个成员重复 List/Stat。
	listed, err := p.List(ctx, files[0])
	if err != nil {
		return false, err
	}
	beforeDelete = embyDeleteFreshGuard(ctx, EmbyDeletionListingDeadline(ctx, files[0], deadline), beforeDelete)
	byID := make(map[string]models.EmbyRemoteFile, len(listed))
	for _, file := range listed {
		byID[file.FileID] = file
	}
	for _, file := range files {
		current, found := byID[EmbyFrozenPhysicalID(file)]
		if !found || !EmbyProviderFileMatches(file, current) {
			return false, models.ErrEmbyDeleteUnverified
		}
		if p.source == models.SourceTypeOpenList {
			observed, err := CachedEmbyDeletionStat(ctx, file, func() (models.EmbyRemoteFile, error) {
				return p.statOpenListDetail(ctx, file, current)
			})
			if err != nil {
				return false, err
			}
			if !embyRemoteFileMatchesObservation(observed, current) {
				return false, models.ErrEmbyDeleteUnverified
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if p.source != models.SourceType115 {
		if err := beforeDelete(); err != nil {
			return false, err
		}
	}
	values := make([]string, 0, len(files))
	for _, file := range files {
		switch p.source {
		case models.SourceType115:
			values = append(values, file.FileID)
		case models.SourceTypeBaiduPan:
			values = append(values, path.Join(file.Path, file.FileName))
		case models.SourceTypeOpenList:
			values = append(values, file.FileName)
		}
	}
	switch p.source {
	case models.SourceType115:
		return p.delete115(ctx, values, files[0].ParentID, beforeDelete)
	case models.SourceTypeBaiduPan:
		err = p.baidu.Del(ctx, values)
	case models.SourceTypeOpenList:
		err = p.openlist.DelContext(ctx, files[0].Path, values)
	default:
		return false, ErrEmbyDeleteUnsupported
	}
	if err != nil {
		return false, EmbyDeleteProviderError("网盘批量删除", err)
	}
	return true, nil
}

// 最后读取和实际发送之间只允许短窗口；guard 自身耗时也不能延长清单寿命。
func embyDeleteFreshGuard(ctx context.Context, validUntil time.Time, guard func() error) func() error {
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(validUntil) {
			return ErrEmbyDeleteTransient
		}
		return nil
	}
	return func() error {
		if err := check(); err != nil {
			return err
		}
		if err := guard(); err != nil {
			return err
		}
		return check()
	}
}

// embyDeleteGuardError 保留队列最终核查的本地错误，同时屏蔽上游错误中的凭据。
type embyDeleteGuardError struct{ cause error }

func (e *embyDeleteGuardError) Error() string { return e.cause.Error() }
func (e *embyDeleteGuardError) Unwrap() error { return e.cause }

// queueGuard 只运行当前授权核查，不在 115 队列线程里补发同队列的读取请求。
func (p *embyDeleteProvider) delete115(ctx context.Context, ids []string, parent string, beforeDelete func() error) (bool, error) {
	ok, err := p.v115.DelOnceGuarded(ctx, ids, parent, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := beforeDelete(); err != nil {
			return &embyDeleteGuardError{cause: err}
		}
		return nil
	})
	if guardErr, ok := errors.AsType[*embyDeleteGuardError](err); ok {
		return false, guardErr.cause
	}
	if err != nil {
		if v115open.IsDeletionBusy(err) {
			return false, errors.New("115 上一项删除尚未完成")
		}
		return false, EmbyDeleteProviderError("115 删除", err)
	}
	if !ok {
		return false, errors.New("115 未确认删除成功")
	}
	return true, nil
}

func (p *embyDeleteProvider) SupportsDirectoryDelete() bool {
	return p.source == models.SourceType115 || p.source == models.SourceTypeBaiduPan
}

func (p *embyDeleteProvider) StatDirectory(ctx context.Context, scope models.EmbyDirectoryScope) (models.EmbyRemoteFile, error) {
	if !p.SupportsDirectoryDelete() {
		return models.EmbyRemoteFile{}, ErrEmbyDeleteUnsupported
	}
	root := scope.Root
	if err := p.validate(ctx, root); err != nil {
		return models.EmbyRemoteFile{}, err
	}
	if p.source == models.SourceType115 {
		detail, err := p.v115.GetFsDetailByCidForDeletion(ctx, root.FileID)
		if v115open.IsAlreadyDeleted(err) {
			return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
		}
		if err != nil {
			return models.EmbyRemoteFile{}, EmbyDeleteProviderError("115 原目录详情", err)
		}
		if detail == nil || detail.FileCategory != v115open.TypeDir || detail.FileId != root.FileID || detail.FileName != root.FileName || !EmbyDeleteBasename(detail.FileName) || !emby115DirectoryAncestorsMatch(scope, detail) {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		return models.EmbyRemoteFile{FileID: detail.FileId, FileName: detail.FileName, ParentID: detail.Paths[len(detail.Paths)-1].FileId, Path: EmbyDeleteDirectory(detail.Path), IsDir: true}, nil
	}
	if len(scope.Ancestors) == 0 || scope.Ancestors[len(scope.Ancestors)-1].FileID != root.ParentID {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	// 单次 filemetas 批量请求同时核验目标目录与全部非根祖先 fs_id，0 额外 HTTP 且保住父链防替换护栏。
	queryIDs := make([]string, 0, len(scope.Ancestors)+1)
	queryIDs = append(queryIDs, root.FileID)
	for _, ancestor := range scope.Ancestors {
		if ancestor.FileID == "0" || ancestor.FileID == "" {
			continue
		}
		queryIDs = append(queryIDs, ancestor.FileID)
	}
	requestedIDs := make(map[string]struct{}, len(queryIDs))
	for _, id := range queryIDs {
		requestedIDs[id] = struct{}{}
	}
	details, err := p.baidu.GetFileDetails(ctx, queryIDs, 0)
	if err != nil {
		return models.EmbyRemoteFile{}, EmbyDeleteProviderError("百度网盘原目录详情", err)
	}
	byID := make(map[string]*baidupan.FileDetail, len(details))
	for _, item := range details {
		if item == nil || item.FsID == 0 {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		idStr := strconv.FormatUint(item.FsID, 10)
		if _, requested := requestedIDs[idStr]; !requested {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		if _, dup := byID[idStr]; dup {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
		byID[idStr] = item
	}
	detail, ok := byID[root.FileID]
	if !ok {
		return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
	}
	if detail.FsID == 0 || strconv.FormatUint(detail.FsID, 10) != root.FileID || detail.IsDir != 1 || detail.Path == "" || detail.FileName != root.FileName || detail.FileName != path.Base(detail.Path) || !EmbyDeleteBasename(detail.FileName) || !models.EmbyRemoteDirectoriesMatch(p.source, path.Dir(detail.Path), root.Path) {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	if _, valid := models.EmbyRemoteDirectory(detail.Path); !valid {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	for _, ancestor := range scope.Ancestors {
		if ancestor.FileID == "0" {
			if ancestor.Path != "/" {
				return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
			}
			continue
		}
		ancDetail, exists := byID[ancestor.FileID]
		if !exists || ancDetail.IsDir != 1 || ancDetail.Path == "" || ancDetail.FileName != path.Base(ancDetail.Path) || !EmbyDeleteBasename(ancDetail.FileName) || !models.EmbyRemoteDirectoriesMatch(p.source, ancDetail.Path, ancestor.Path) {
			return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
		}
	}
	if !models.EmbyRemoteDirectoriesMatch(p.source, scope.Ancestors[len(scope.Ancestors)-1].Path, path.Dir(detail.Path)) {
		return models.EmbyRemoteFile{}, models.ErrEmbyDeleteUnverified
	}
	return models.EmbyRemoteFile{FileID: strconv.FormatUint(detail.FsID, 10), FileName: detail.FileName, Path: path.Dir(detail.Path), ParentID: root.ParentID, IsDir: true}, nil
}

func emby115DirectoryAncestorsMatch(scope models.EmbyDirectoryScope, detail *v115open.FileDetail) bool {
	if len(scope.Ancestors) == 0 || len(scope.Ancestors) != len(detail.Paths) {
		return false
	}
	full, parent := "/", ""
	for i, current := range detail.Paths {
		if current.FileId == "0" {
			if i != 0 {
				return false
			}
		} else {
			if !EmbyDeleteBasename(current.Name) {
				return false
			}
			full = path.Join(full, current.Name)
		}
		ancestor := scope.Ancestors[i]
		if ancestor.FileID != current.FileId || ancestor.ParentID != parent || !models.EmbyRemoteDirectoriesMatch(scope.Root.SourceType, ancestor.Path, full) {
			return false
		}
		parent = current.FileId
	}
	return parent == scope.Root.ParentID && models.EmbyRemoteDirectoriesMatch(scope.Root.SourceType, full, EmbyDeleteDirectory(detail.Path))
}

func (p *embyDeleteProvider) DeleteDirectory(ctx context.Context, scope models.EmbyDirectoryScope, beforeDelete func() error) (bool, error) {
	defer InvalidateEmbyDeletionListings(ctx, scope.Root, true)
	if beforeDelete == nil {
		return false, models.ErrEmbyDeleteUnverified
	}
	current, observedAt, err := embyDirectoryCachedRead(ctx, "root:"+EmbyDirectoryScopeKey(scope), func() (models.EmbyRemoteFile, error) {
		return p.StatDirectory(ctx, scope)
	})
	if err != nil {
		return false, err
	}
	beforeDelete = embyDeleteFreshGuard(ctx, observedAt.Add(EmbyDeletePreflightValidity), beforeDelete)
	root := scope.Root
	if !current.IsDir || current.FileID != root.FileID || current.ParentID != root.ParentID || current.FileName != root.FileName || !models.EmbyRemoteDirectoriesMatch(p.source, current.Path, root.Path) {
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
	if p.source == models.SourceType115 {
		return p.delete115(ctx, []string{current.FileID}, current.ParentID, beforeDelete)
	}
	if err := p.baidu.Del(ctx, []string{path.Join(current.Path, current.FileName)}); err != nil {
		return false, EmbyDeleteProviderError("百度网盘目录删除", err)
	}
	return true, nil
}
