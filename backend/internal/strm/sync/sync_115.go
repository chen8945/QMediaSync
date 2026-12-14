package syncstrm

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 115 网盘的同步器
// 先收集文件，再按直接父目录补全本轮路径。

type Sync115 struct {
	pathMu           sync.Mutex
	paths            map[string]verified115Path // 仅保存本轮成功响应确认的目录
	pathIDs          map[string]string          // 完整路径对应的本轮目录 ID
	completeDirs     map[string]bool            // 已完整列举直接子目录的本轮父目录 ID
	absentDirs       map[string]bool            // 本轮明确缺席的路径，后代可复用
	historicalPaths  map[string]verified115Path // 增量同步可复用的持久目录，不代表本轮观察到目录仍存在
	pathsApplied     bool                       // 文件路径已应用后发现旧目录矛盾，只能保护本轮并等待后续核对
	hasMappedPaths   bool
	hasMappedNames   bool
	mappedLocalPaths map[string]string
	mappedDirFacts   map[string]verified115Path // 映射目录已求值的排除状态，供后台账本沿用真实组件语义
	ambiguousPaths   map[string]bool            // 拼平路径相同，但真实组件和父 ID 不同。
	pathConflict     bool
	expectedTotal    int64 // 文件 worker 启动前固定，按原始响应校验，不使用过滤后的缓存数
	firstFileID      string
	firstFile        *SyncFileCache // 复用预取详情，异常条目补全不重复请求。
	pageMu           sync.Mutex
	rawFileIDs       map[string]struct{}
	rawFileCount     int
	incompletePages  bool
	unresolvedFiles  []*SyncFileCache
}

func (s *SyncStrm) Start115Sync() {
	if err := s.updateSyncSubStatus(models.SyncSubStatusProcessNetFileList); err != nil {
		s.PathErrChan <- err
		return
	}
	s.sync115 = &Sync115{}
	// 115 同步器
	var existsPathesCount int64 = 0
	// 增量同步恢复历史目录，本轮取得的新位置会覆盖历史信息。
	if !s.TmpSyncPath && !s.FullSync {
		// 临时同步和全量同步不能执行该操作
		var err error
		existsPathesCount, err = s.GetExistsPath()
		if err != nil {
			s.PathErrChan <- err
			return
		}
		s.Logger.Debugf("已存在路径总数：%d", existsPathesCount)
	}
	// 查询文件总数
	scanner, ok := s.SyncDriver.(Flat115Scanner)
	if !ok {
		err := fatalSyncError(fmt.Errorf("当前存储驱动不支持 115 扁平扫描能力"))
		s.recordScanFailure(s.SourcePath, err)
		s.PathErrChan <- err
		return
	}
	total, firstFileId, totalErr := scanner.GetTotalFileCount(s.Context)
	if totalErr != nil {
		s.recordScanFailure(s.SourcePath, totalErr)
		if isFatalSyncError(totalErr) {
			s.PathErrChan <- totalErr
		}
		return
	}
	if total == 0 {
		s.Logger.Infof("没有需要同步的文件")
		return
	}
	s.Logger.Infof("115 网盘文件总数：%d", total)
	s.sync115.firstFileID = firstFileId
	atomic.StoreInt64(&s.TotalFile, total)
	if err := s.PublishProgress(true); err != nil {
		s.PathErrChan <- err
		return
	}
	// 如果没有路径缓存或者全量同步，则先预取
	if existsPathesCount == 0 || s.FullSync {
		// 没有旧目录时，先按原范围预取两层目录。
		s.Logger.Debugf("开始预取两层目录")
		err := s.Preload115Dirs(firstFileId)
		if err != nil {
			s.Logger.Errorf("预取 115 目录失败：错误类型=%T", err)
			s.recordScanFailure(s.SourcePath, err)
			if isFatalSyncError(err) {
				s.PathErrChan <- err
				return
			}
		}
		s.Logger.Debugf("完成预取两层目录")
	}
	// 启动文件调度器
	s.Logger.Infof("开始扫描 115 网盘文件，共 %d 个", total)
	filerr := s.Start115FileDispathcer(total)
	if filerr != nil {
		s.Logger.Errorf("启动 115 文件调度器失败：错误类型=%T", filerr)
		s.PathErrChan <- filerr
		return
	}
	// 启动路径调度器
	s.Logger.Debugf("启动 115 路径调度器")
	patherr := s.Start115PathDispathcer()
	if patherr != nil {
		s.Logger.Errorf("启动 115 路径调度器失败：错误类型=%T", patherr)
		s.PathErrChan <- patherr
		return
	}
	if err := s.process115CollectedFiles(); err != nil {
		s.Logger.Errorf("处理 115 文件失败：错误类型=%T", err)
		s.PathErrChan <- err
		return
	}
	s.Logger.Infof("115 文件和路径同步完成")
}

// releaseSync115ScanMaps 在本地对比完成后释放 115 扫描阶段中间映射，保留轻量标记供后续状态汇总结算使用。
func (s *SyncStrm) releaseSync115ScanMaps() {
	if s == nil || s.sync115 == nil {
		return
	}
	s.sync115.pathMu.Lock()
	s.sync115.paths = nil
	s.sync115.pathIDs = nil
	s.sync115.completeDirs = nil
	s.sync115.absentDirs = nil
	s.sync115.historicalPaths = nil
	s.sync115.mappedLocalPaths = nil
	s.sync115.mappedDirFacts = nil
	s.sync115.ambiguousPaths = nil
	s.sync115.firstFile = nil
	s.sync115.pathMu.Unlock()

	s.sync115.pageMu.Lock()
	s.sync115.rawFileIDs = nil
	s.sync115.unresolvedFiles = nil
	s.sync115.pageMu.Unlock()
}

// GetExistsPath 载入增量同步可复用的目录；排除规则在路径收集结束后按本轮配置应用。
func (s *SyncStrm) GetExistsPath() (int64, error) {
	if s.TmpSyncPath || s.FullSync {
		return 0, nil
	}
	if s.sync115 == nil {
		s.sync115 = &Sync115{}
	}
	facts := make(map[string]verified115Path)
	pathIDs := make(map[string]string)
	invalid := make(map[string]bool)
	var rows []models.SyncFile
	err := db.Db.WithContext(s.Context).
		Select("id", "file_id", "parent_id", "remote_dir_path", "file_name", "modified_at").
		Where("file_type = ? AND sync_path_id = ? AND account_id = ? AND source_type = ?",
			cloudtypes.TypeDir, s.SyncPathId, s.Account.ID, models.SourceType115).
		FindInBatches(&rows, 256, func(_ *gorm.DB, _ int) error {
			for _, row := range rows {
				fullPath := helpers.Join115RemotePath(row.RemoteDirPath, row.FileName)
				if row.FileId == "" || !valid115FileName(row.FileName) || !strmRemotePathWithin(fullPath, s.SourcePath) {
					invalid[row.FileId] = true
					continue
				}

				fact := verified115Path{path: strings.TrimPrefix(fullPath, "/"), name: row.FileName, parentPath: row.RemoteDirPath, parentID: row.ParentId,
					within: true, root: row.FileId == s.SourcePathId, mtime: row.ModifiedAt}
				if old, ok := facts[row.FileId]; ok && (old.path != fact.path || old.parentID != fact.parentID) {
					invalid[row.FileId] = true
				}
				key := normalizeStrmRemotePath(fact.path)
				if oldID, ok := pathIDs[key]; ok && oldID != row.FileId {
					invalid[oldID], invalid[row.FileId] = true, true
				}
				facts[row.FileId], pathIDs[key] = fact, row.FileId
			}
			return nil
		}).Error
	if err != nil {
		return 0, fatalSyncError(fmt.Errorf("查询已存在路径失败：%w", err))
	}
	// 不一致的旧关系不能用于推断后代位置；它们按需进入普通详情补全。
	for id, fact := range facts {
		if parent, ok := facts[fact.parentID]; ok &&
			normalizeStrmRemotePath(fact.parentPath) != normalizeStrmRemotePath(parent.path) {
			invalid[id] = true
		}
	}
	invalidPaths := make([]string, 0, len(invalid))
	for id := range invalid {
		if bad, exists := facts[id]; exists {
			invalidPaths = append(invalidPaths, bad.path)
		}
	}
	for id, fact := range facts {
		for _, badPath := range invalidPaths {
			if strmRemotePathWithin(fact.path, badPath) {
				invalid[id] = true
				break
			}
		}
	}
	// 无效父行可能因名称损坏而未进入 facts，仍须按稳定父 ID 淘汰后代。
	children := make(map[string][]string)
	for id, fact := range facts {
		children[fact.parentID] = append(children[fact.parentID], id)
	}
	pending := make([]string, 0, len(invalid))
	for id := range invalid {
		pending = append(pending, id)
	}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		delete(facts, id)
		for _, child := range children[id] {
			if !invalid[child] {
				invalid[child] = true
				pending = append(pending, child)
			}
		}
	}
	count := int64(len(facts))
	if count > 0 && s.SourcePathId != "" {
		rootPath := strings.TrimPrefix(normalizeStrmRemotePath(s.SourcePath), "/")
		if rootPath == "" {
			rootPath = "/"
		}
		facts[s.SourcePathId] = verified115Path{path: rootPath, within: true, root: true}
		if len(s.root115Parts) > 0 {
			_, local := local115ParentPath(s.root115Parts)
			facts[s.SourcePathId] = verified115Path{path: strings.TrimPrefix(s.SourcePath, "/"), localPath: local, within: true, root: true}
		}
	}
	s.sync115.pathMu.Lock()
	s.sync115.historicalPaths = facts
	s.sync115.pathMu.Unlock()
	return count, nil
}
