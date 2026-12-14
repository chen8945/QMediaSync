package syncstrm

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sync/errgroup"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 115 文件路径处理器
// 查询同步缓存中 Path 为空的记录，通过 115 接口补全路径后处理该路径下的所有文件
func (s *SyncStrm) Start115PathDispathcer() error {
	// 使用 errgroup 管理并发
	eg, ctx := errgroup.WithContext(s.Context)
	eg.SetLimit(max(1, int(s.PathWorkerMax)))
	// 先找到所有路径为空的目录 ID，去重
	parentIds := make(map[string]bool)
	c := s.memSyncCache.Count()
	if c == 0 {
		s.Logger.Debugf("同步缓存中没有文件记录需要处理")
		return s.apply115Paths()
	}
	fileItems := s.memSyncCache.GetAllFile()
	for _, item := range fileItems {
		if item.FileType == cloudtypes.TypeDir || item.Path != "" {
			continue
		}
		parentIds[item.ParentId] = true
	}
	historicalParents := make(map[string]bool)
	reusable := 0
	s.sync115.pathMu.Lock()
	for id := range parentIds {
		_, historicalParents[id] = s.sync115.historicalPaths[id]
		if _, current := s.sync115.paths[id]; current || historicalParents[id] {
			reusable++
		}
	}
	s.sync115.pathMu.Unlock()
	// 将路径 ID 加入任务队列
	s.Logger.Infof("开始路径补全任务，文件父目录 %d 个，可复用 %d 个，待查询 %d 个", len(parentIds), reusable, len(parentIds)-reusable)
	for pathId := range parentIds {
		if ctx.Err() != nil {
			break
		}
		currentPathId := pathId
		eg.Go(func() error {
			if err := s.process115Path(ctx, currentPathId); err != nil {
				// 目录 ID 不能证明它位于哪个子树，旧缓存也不作为本轮路径证据。
				s.recordScanFailure(s.SourcePath, fmt.Errorf("115 目录 %s 路径未决：%w", currentPathId, err))
				if isFatalSyncError(err) {
					return err
				}
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return err
	}
	// 初次跳过的历史路径可能被其他详情中的移动信息失效。
	for {
		resolved := false
		for id, historical := range historicalParents {
			if !historical {
				continue
			}
			_, current := s.sync115.paths[id]
			_, retained := s.sync115.historicalPaths[id]
			if current || retained {
				continue
			}
			delete(historicalParents, id)
			resolved = true
			if err := s.process115Path(s.Context, id); err != nil {
				s.recordScanFailure(s.SourcePath, fmt.Errorf("115 目录 %s 路径未决：%w", id, err))
				if isFatalSyncError(err) {
					return err
				}
			}
		}
		if !resolved {
			break
		}
	}
	if err := s.Context.Err(); err != nil {
		return err
	}
	if err := s.apply115Paths(); err != nil {
		return err
	}
	s.Logger.Debugf("结束路径补全任务")
	return nil
}

func (s *SyncStrm) process115Path(ctx context.Context, pathId string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.sync115.pathMu.Lock()
	_, historical := s.sync115.historicalPaths[pathId]
	conflict := s.sync115.pathConflict
	s.sync115.pathMu.Unlock()
	if historical && !conflict {
		return nil
	}
	return s.confirm115Path(ctx, pathId, "")
}

func (s *SyncStrm) confirm115Path(ctx context.Context, pathId, expectedPath string) error {
	select {
	case <-ctx.Done():
		// 上下文取消，退出循环
		return ctx.Err()
	default:
	}
	// 获得 worker 执行位置后重查，其他详情可能已经给出了这个目录。
	s.sync115.pathMu.Lock()
	knownPath, known := s.sync115.paths[pathId]
	conflict := s.sync115.pathConflict
	s.sync115.pathMu.Unlock()
	if conflict {
		return fmt.Errorf("115 本轮目录位置存在冲突")
	}
	if known {
		if expectedPath != "" && normalizeStrmRemotePath(knownPath.path) != normalizeStrmRemotePath(expectedPath) {
			return fmt.Errorf("115 目录身份与待确认路径不匹配：path_id=%q，预期路径=%q，实际路径=%q", pathId, expectedPath, knownPath.path)
		}
		return nil
	}
	detail, fsErr := s.SyncDriver.DetailByFileId(ctx, pathId)
	if fsErr != nil {
		return fsErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.confirm115PathDetail(ctx, pathId, expectedPath, detail)
}

func (s *SyncStrm) confirm115PathDetail(ctx context.Context, pathId, expectedPath string, detail *SyncFileCache) error {
	return s.publish115DirectoryDetail(ctx, pathId, expectedPath, detail, false)
}

func (s *SyncStrm) publish115DirectoryDetail(ctx context.Context, pathId, expectedPath string, detail *SyncFileCache, allowOutside bool) error {
	if detail == nil || detail.FileId != pathId || detail.FileType != cloudtypes.TypeDir {
		if detail == nil {
			return fmt.Errorf("115 目录详情响应为空：path_id=%q", pathId)
		}
		return fmt.Errorf("115 目录详情身份或类型不匹配：请求 ID=%q，实际 ID=%q，实际类型=%q", pathId, detail.FileId, detail.FileType)
	}
	paths := append(append([]cloudtypes.PathSegment(nil), detail.Paths...), cloudtypes.PathSegment{
		FileId: detail.FileId,
		Name:   detail.FileName,
	})
	foundRoot := s.SourcePathId == "0"
	seen := make(map[string]struct{}, len(paths))
	facts := make(map[string]verified115Path, len(paths))
	fullPath, localPath, parentID := "", "", "0"
	within := foundRoot
	for i, part := range paths {
		if part.FileId == "0" {
			continue
		}
		if part.FileId == "" || !valid115FileName(part.Name) {
			return fmt.Errorf("115 目录节点身份或名称无效：path_id=%q，index=%d，ancestor_id=%q，ancestor_name=%q", pathId, i, part.FileId, part.Name)
		}
		if _, duplicate := seen[part.FileId]; duplicate {
			return fmt.Errorf("115 目录祖先身份重复：path_id=%q，index=%d，ancestor_id=%q", pathId, i, part.FileId)
		}
		seen[part.FileId] = struct{}{}
		parentPath := fullPath
		fullPath = helpers.Join115RemotePath(fullPath, part.Name)
		localName := helpers.Local115Name(part.Name)
		if localName == part.Name && localPath == parentPath {
			localPath = fullPath
		} else {
			localPath = filepath.ToSlash(filepath.Join(localPath, localName))
		}
		isRoot := part.FileId == s.SourcePathId
		within = within || isRoot
		foundRoot = foundRoot || isRoot
		facts[part.FileId] = verified115Path{path: fullPath, name: part.Name, parentPath: parentPath,
			localPath: localPath, parentID: parentID, within: within, root: isRoot}
		parentID = part.FileId
	}
	if !foundRoot && !allowOutside {
		return fmt.Errorf("115 目录不在本轮同步根内：path_id=%s", pathId)
	}
	if pathId == "0" {
		facts["0"] = verified115Path{path: "/", within: true, root: true}
	}
	if expectedPath != "" && normalizeStrmRemotePath(facts[pathId].path) != normalizeStrmRemotePath(expectedPath) {
		return fmt.Errorf("115 目录详情与待确认路径不匹配：path_id=%q，预期路径=%q，实际路径=%q", pathId, expectedPath, facts[pathId].path)
	}
	return s.publish115Paths(ctx, facts)
}

// 每个目录只保留完整路径和直接父 ID，不复制整条祖先切片。
// ponytail: 很深的目录会重复保存路径前缀；实测内存不足时再改为按父 ID 拼接。
type verified115Path struct {
	path            string
	name            string
	parentPath      string
	localPath       string
	parentID        string
	within          bool
	root            bool
	mtime           int64
	excluded        bool
	exclusionsKnown bool
}

func (s *SyncStrm) publish115Paths(ctx context.Context, facts map[string]verified115Path) error {
	s.sync115.pathMu.Lock()
	defer s.sync115.pathMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.sync115.pathConflict {
		return fmt.Errorf("115 本轮目录位置存在冲突")
	}
	newPathIDs := make(map[string]string, len(facts))
	for id, fact := range facts {
		key := normalizeStrmRemotePath(fact.path)
		old, known := s.sync115.paths[id]
		parentID := fact.parentID
		if parentID == "" {
			parentID = old.parentID
		}
		if parentID == "" {
			parent := fact.parentPath
			if parent == "" {
				parent = filepath.Dir(key)
			}
			parentID = s.sync115.pathIDs[normalizeStrmRemotePath(parent)]
		}
		if fact.within && !fact.root && s.sync115.completeDirs[parentID] && !known {
			s.sync115.pathConflict = true
			return fmt.Errorf("115 目录列表与查询结果不一致：%s", fact.path)
		}
		for absent := range s.sync115.absentDirs {
			if strmRemotePathWithin(key, absent) {
				s.sync115.pathConflict = true
				return fmt.Errorf("115 目录列表与查询结果不一致：%s", fact.path)
			}
		}
		oldID := s.sync115.pathIDs[key]
		if oldID == "" {
			oldID = newPathIDs[key]
		}
		if oldID != "" && oldID != id {
			old := s.sync115.paths[oldID]
			if old.name == "" {
				old = facts[oldID]
			}
			if old.name != "" && fact.name != "" && (old.name != fact.name || old.parentID != fact.parentID) &&
				(strings.ContainsAny(old.name, "/\\") || strings.ContainsAny(fact.name, "/\\") || old.localPath != "" && fact.localPath != "" && old.localPath != fact.localPath) {
				if s.sync115.ambiguousPaths == nil {
					s.sync115.ambiguousPaths = make(map[string]bool)
				}
				s.sync115.ambiguousPaths[key] = true
			} else {
				s.sync115.pathConflict = true
				return fmt.Errorf("115 目录路径 %q 在本轮返回了不同身份：原 ID=%q，新 ID=%q", fact.path, oldID, id)
			}
		}
		newPathIDs[key] = id
		if known && (old.path != fact.path || old.parentID != "" && fact.parentID != "" && old.parentID != fact.parentID) {
			s.sync115.pathConflict = true
			return fmt.Errorf("115 目录 %q 在本轮返回了不同位置：原路径=%q，新路径=%q，原父目录=%q，新父目录=%q", id, old.path, fact.path, old.parentID, fact.parentID)
		}
	}
	if s.sync115.paths == nil {
		s.sync115.paths = make(map[string]verified115Path)
	}
	if s.sync115.pathIDs == nil {
		s.sync115.pathIDs = make(map[string]string)
	}
	// 新事实覆盖历史身份；已知移动或路径换主使旧后代失效，后续按需重新补全。
	invalidRoots := make([]string, 0)
	for id, fact := range facts {
		if old, ok := s.sync115.historicalPaths[id]; ok &&
			(old.path != fact.path || old.parentID != "" && fact.parentID != "" && old.parentID != fact.parentID) {
			invalidRoots = append(invalidRoots, old.path)
		}
		for historyID, history := range s.sync115.historicalPaths {
			if historyID != id && normalizeStrmRemotePath(history.path) == normalizeStrmRemotePath(fact.path) {
				invalidRoots = append(invalidRoots, history.path)
			}
		}
	}
	var retiredHistory map[string]verified115Path
	for id, history := range s.sync115.historicalPaths {
		if fact, current := facts[id]; current {
			if history.path == fact.path &&
				(history.parentID == "" || fact.parentID == "" || history.parentID == fact.parentID) &&
				(history.name == "" || fact.name == "" || history.name == fact.name) {
				if retiredHistory == nil {
					retiredHistory = make(map[string]verified115Path)
				}
				retiredHistory[id] = history
			}
			delete(s.sync115.historicalPaths, id)
			continue
		}
		for _, root := range invalidRoots {
			if strmRemotePathWithin(history.path, root) {
				delete(s.sync115.historicalPaths, id)
				break
			}
		}
	}
	for id, fact := range facts {
		old, ok := s.sync115.paths[id]
		if !ok && retiredHistory != nil {
			old, ok = retiredHistory[id]
		}
		if ok {
			if fact.name == "" {
				fact.name, fact.parentPath = old.name, old.parentPath
			}
			if fact.localPath == "" {
				fact.localPath = old.localPath
			}
			if fact.parentID == "" {
				fact.parentID = old.parentID
			}
			if fact.mtime == 0 {
				fact.mtime = old.mtime
			}
		}
		s.sync115.paths[id] = fact
		key := normalizeStrmRemotePath(fact.path)
		if s.sync115.ambiguousPaths[key] {
			delete(s.sync115.pathIDs, key)
		} else {
			s.sync115.pathIDs[key] = id
		}
	}
	if s.sync115.pathsApplied && len(invalidRoots) > 0 {
		s.sync115.pathConflict = true
		err := fmt.Errorf("115 已应用文件路径后发现历史目录位置变化，本轮保留同步根并等待后续核对")
		s.recordScanFailure(s.SourcePath, err)
		return err
	}
	return nil
}

// 所有路径请求结束后才补路径或移除排除文件，避免在途响应出现冲突后无法恢复。
func (s *SyncStrm) apply115Paths() error {
	if s.sync115.pathConflict || s.rootEvidenceConflict {
		s.recordScanFailure(s.SourcePath, fmt.Errorf("115 目录位置冲突，本轮不使用已取得的路径"))
		return nil
	}
	// 只保留本轮文件引用的历史目录及祖先，供下一轮关联已知移动；无关空目录仍需确认。
	effective := make(map[string]verified115Path, len(s.sync115.paths))
	for _, file := range s.memSyncCache.GetAllFile() {
		if file.FileType == cloudtypes.TypeDir {
			continue
		}
		for id := file.ParentId; id != ""; {
			if _, exists := effective[id]; exists {
				break
			}
			fact, ok := s.sync115.historicalPaths[id]
			if !ok {
				break
			}
			effective[id] = fact
			id = fact.parentID
		}
	}
	for id, fact := range s.sync115.paths {
		effective[id] = fact
	}
	mappedDirectories := 0
	for id, fact := range effective {
		if err := s.Context.Err(); err != nil {
			return err
		}
		if !fact.within {
			continue
		}
		if fact.localPath == "" {
			if fact.name != "" {
				fact.localPath = s.restore115LocalPath(id, effective)
			} else {
				fact.localPath = s.local115ParentForRemote(fact.path)
			}
		}
		if fact.localPath != fact.path {
			mappedDirectories++
			if s.sync115.mappedLocalPaths == nil {
				s.sync115.mappedLocalPaths = make(map[string]string)
			}
			key := normalizeStrmRemotePath(fact.path)
			local := filepath.ToSlash(filepath.Join(s.TargetPath, fact.localPath))
			if old, found := s.sync115.mappedLocalPaths[key]; found && old != local {
				local = s.GetLocalBaseDir()
			}
			s.sync115.mappedLocalPaths[key] = local
			s.Logger.Debugf("115 目录名称映射：directory_id=%q，远端=%q，本地=%q", id, fact.path, local)
		}
		excluded := s.excluded115Directory(id, effective)
		fact.excluded, fact.exclusionsKnown = excluded, true
		if fact.localPath != fact.path && (len(s.Config.ExcludeNames) > 0 || len(s.Config.excludeNameRegexes) > 0) {
			if s.sync115.mappedDirFacts == nil {
				s.sync115.mappedDirFacts = make(map[string]verified115Path)
			}
			s.sync115.mappedDirFacts[id] = verified115Path{
				path:            fact.path,
				excluded:        excluded,
				exclusionsKnown: true,
			}
		}
		if !fact.root && (!excluded || fact.localPath != fact.path && !cloudtypes.IsV115PlaybackPath(fact.path)) {
			if err := s.cache115Directory(id, fact); err != nil {
				return err
			}
		}
		if excluded {
			files, _ := s.memSyncCache.GetByParentId(id)
			for _, file := range files {
				s.recordFileSkipped(file)
			}
			if err := s.memSyncCache.DeleteByParentId(id); err != nil {
				return err
			}
			continue
		}
		if err := s.memSyncCache.update115PathByParentID(id, fact.path, fact.localPath, s.TargetPath, s.SourcePath, excluded); err != nil {
			return err
		}
	}
	s.sync115.pathMu.Lock()
	s.sync115.pathsApplied = true
	s.sync115.hasMappedPaths = mappedDirectories > 0
	s.sync115.pathMu.Unlock()
	if mappedDirectories > 0 {
		s.Logger.Infof("115 名称兼容：%d 个目录路径已转换为本地可用名称，远端名称及 ID 保持原值", mappedDirectories)
	}
	return nil
}

func (s *SyncStrm) cache115Directory(id string, fact verified115Path) error {
	name, parent := fact.name, fact.parentPath
	if name == "" {
		name, parent = filepath.Base(fact.path), filepath.ToSlash(filepath.Dir(fact.path))
	}
	item := &SyncFileCache{FileId: id, FileName: name, FileType: cloudtypes.TypeDir,
		ParentId: fact.parentID, MTime: fact.mtime, Path: parent, SourceType: models.SourceType115}
	item.trusted115Path = true
	item.excluded115Path = fact.excluded
	if !fact.exclusionsKnown {
		item.excluded115Path = s.isExcluded115Directory(id, fact.path)
	}
	if fact.localPath != "" {
		item.LocalFilePath = filepath.ToSlash(filepath.Join(s.TargetPath, fact.localPath))
		item.mapped115 = fact.localPath != fact.path
	}
	s.pathResolver().ResolveFileLocalPath(item)
	if item.excluded115Path {
		s.protectExcludedSyncFile(item.GetSyncFile(s, s.Account.BaseUrl))
	}
	return s.memSyncCache.Insert(item)
}
