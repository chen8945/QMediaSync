package syncstrm

import (
	"fmt"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

const (
	syncLedgerPageSize          = 256
	syncLedgerSQLiteBatchSize   = 32
	syncLedgerPostgresBatchSize = 256
)

var syncLedgerColumns = [...]string{
	"file_name", "v115_pick_code", "remote_object_id", "file_size", "modified_at", "remote_dir_path",
	"local_file_path", "thumb_url", "openlist_sign", "content_sha1", "content_md5", "parent_id",
}

type syncLedgerRowValues struct {
	fileName       string
	v115PickCode   string
	remoteObjectID string
	fileSize       int64
	modifiedAt     int64
	remoteDirPath  string
	localFilePath  string
	thumbURL       string
	openlistSign   string
	contentSHA1    string
	contentMD5     string
	parentID       string
}

func (v syncLedgerRowValues) columnValues() [12]any {
	return [12]any{
		v.fileName, v.v115PickCode, v.remoteObjectID, v.fileSize, v.modifiedAt, v.remoteDirPath,
		v.localFilePath, v.thumbURL, v.openlistSign, v.contentSHA1, v.contentMD5, v.parentID,
	}
}

func syncLedgerValues(file *models.SyncFile) syncLedgerRowValues {
	return syncLedgerRowValues{
		fileName:       file.FileName,
		v115PickCode:   file.V115PickCode,
		remoteObjectID: file.RemoteObjectId,
		fileSize:       file.FileSize,
		modifiedAt:     file.ModifiedAt,
		remoteDirPath:  file.RemoteDirPath,
		localFilePath:  file.LocalFilePath,
		thumbURL:       file.ThumbUrl,
		openlistSign:   file.OpenlistSign,
		contentSHA1:    file.ContentSHA1,
		contentMD5:     file.ContentMD5,
		parentID:       file.ParentId,
	}
}

type syncLedgerRow struct {
	models.SyncFile
	LedgerNullFields bool
}

type syncLedgerUpdate struct {
	id     uint
	values syncLedgerRowValues
}

// handleTempTableDiff 只由持有目录范围的后台调用，扫描、下载入队和本地清理已结束。
// 每页提交成功后才消费缓存；失败页回滚，后续任务重新扫描，不重放旧缓存。
func (s *SyncStrm) handleTempTableDiff() error {
	if err := s.Context.Err(); err != nil {
		return err
	}
	if err := s.prepareSyncExclusions(); err != nil {
		return err
	}
	ledgerDB := db.Db.WithContext(s.Context)
	// 父目录索引的最后一个读者已退出，删除缓存时无需再逐条搬移子项。
	s.memSyncCache.releaseLedgerParentIndex()
	s.Logger.Debugf("内存同步缓存中共有 %d 条数据，开始分批保存", s.memSyncCache.Count())

	// 百度增量只替换本轮成功确认的同身份旧路径，未知缺项仍留待原定全量。
	successfulBaiduPaths := make(map[string]string)
	if s.Account.SourceType == models.SourceTypeBaiduPan && s.missingCleanupReason != "" {
		for _, file := range s.memSyncCache.GetAllFile() {
			if err := s.Context.Err(); err != nil {
				return err
			}
			fileID := file.GetFileId()
			failureID := fileID
			if failureID == "" {
				failureID = file.GetFullRemotePath()
			}
			s.scanMu.Lock()
			_, failed := s.scanFailures["file:"+failureID]
			_, baiduSucceeded := s.scanBaiduSucceeded[fileID]
			succeeded := !failed && file.scanStatus != syncFileScanFailed && (baiduSucceeded || file.scanStatus == syncFileScanSucceeded)
			s.scanMu.Unlock()
			if succeeded && file.PickCode != "" && file.PickCode != "0" && !s.ledgerProtected(file.GetSyncFile(s, s.Account.BaseUrl)) {
				successfulBaiduPaths[file.PickCode] = fileID
			}
		}
	}
	var supersededIDs []uint
	var cursor uint
	for {
		var page []syncLedgerRow
		// 历史 NULL 与 Go 零值不同；原写法会写回零值，不能把它们当作无需更新。
		nullFields := "(" + strings.Join(syncLedgerColumns[:], " IS NULL OR ") + " IS NULL) AS ledger_null_fields"
		if err := ledgerDB.Model(&models.SyncFile{}).Select("*, "+nullFields).
			Where("sync_path_id = ? AND id > ?", s.SyncPathId, cursor).
			Order("id ASC").Limit(syncLedgerPageSize).Find(&page).Error; err != nil {
			return fmt.Errorf("读取同步文件记录失败：%w", err)
		}
		if len(page) == 0 {
			break
		}
		var unchanged, deleted []uint
		var changed []syncLedgerUpdate
		positionChanged := false
		consumed := make(map[string]bool, len(page))
		for _, row := range page {
			if err := s.Context.Err(); err != nil {
				return err
			}
			file := &row.SyncFile
			if s.ledgerProtected(file) {
				consumed[file.FileId] = true
				continue
			}
			cached, _ := s.memSyncCache.GetByFileId(file.FileId)
			if consumed[file.FileId] {
				// 与逐条处理相同：同一身份先匹配最早的 ID。
				cached = nil
			}
			if cached == nil {
				if s.missingCleanupReason != "" {
					if newPath := successfulBaiduPaths[file.RemoteObjectId]; newPath != "" && newPath != file.FileId {
						supersededIDs = append(supersededIDs, file.ID)
					}
				} else {
					deleted = append(deleted, file.ID)
				}
				continue
			}
			next := cached.GetSyncFile(s, s.Account.BaseUrl)
			next.LocalFilePath = models.SyncFileLocalPathForWrite(next.LocalFilePath)
			consumed[file.FileId] = true
			if s.ledgerProtected(next) {
				// 新位置扫描不完整时，即使旧位置可清理也保留旧行。
				continue
			}
			positionChanged = positionChanged || !models.SameSyncFilePosition(file, next)
			values := syncLedgerValues(next)
			if !row.LedgerNullFields && values == syncLedgerValues(file) {
				unchanged = append(unchanged, file.ID)
			} else {
				changed = append(changed, syncLedgerUpdate{id: file.ID, values: values})
			}
		}
		if err := syncPathPositionTransaction(ledgerDB, s.SyncPathId, positionChanged || len(deleted) > 0, func(tx *gorm.DB) error {
			updatedAt := tx.NowFunc().UTC().UnixMilli()
			if len(unchanged) > 0 {
				if err := tx.Model(&models.SyncFile{}).Where("sync_path_id = ? AND id IN ?", s.SyncPathId, unchanged).
					UpdateColumn("updated_at", updatedAt).Error; err != nil {
					return err
				}
			}
			if err := updateSyncLedgerRows(tx, s.SyncPathId, changed, updatedAt); err != nil {
				return err
			}
			if len(deleted) > 0 {
				return tx.Where("sync_path_id = ? AND id IN ?", s.SyncPathId, deleted).Delete(&models.SyncFile{}).Error
			}
			return s.Context.Err()
		}); err != nil {
			return fmt.Errorf("保存同步文件记录失败：%w", err)
		}
		for id := range consumed {
			s.memSyncCache.DeleteByFileId(id)
		}
		cursor = page[len(page)-1].ID
		if len(page) < syncLedgerPageSize {
			break
		}
	}

	// 剩余缓存是新增记录；SQL 子批成功也要等整页提交后才移除。
	rows := make([]models.SyncFile, 0, syncLedgerPageSize)
	flush := func() error {
		if len(rows) == 0 {
			return nil
		}
		if err := syncPathPositionTransaction(ledgerDB, s.SyncPathId, true, func(tx *gorm.DB) error {
			insertBatchSize := syncLedgerSQLiteBatchSize
			if tx.Dialector.Name() == "postgres" {
				insertBatchSize = syncLedgerPostgresBatchSize
			}
			return tx.Session(&gorm.Session{SkipDefaultTransaction: true}).CreateInBatches(&rows, insertBatchSize).Error
		}); err != nil {
			return fmt.Errorf("插入同步文件记录失败：%w", err)
		}
		for _, row := range rows {
			s.memSyncCache.DeleteByFileId(row.FileId)
		}
		clear(rows)
		rows = rows[:0]
		return nil
	}
	for _, file := range s.memSyncCache.GetAllFile() {
		if err := s.Context.Err(); err != nil {
			return err
		}
		next := file.GetSyncFile(s, s.Account.BaseUrl)
		next.LocalFilePath = models.SyncFileLocalPathForWrite(next.LocalFilePath)
		if s.ledgerProtected(next) || (file.SourceType == models.SourceType115 && file.Path == "") {
			continue
		}
		rows = append(rows, *next)
		if len(rows) == syncLedgerPageSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	// 新事实全部落库后再移除精确旧行；中途写入失败时保留旧事实。
	for start := 0; start < len(supersededIDs); start += syncLedgerPageSize {
		ids := supersededIDs[start:min(start+syncLedgerPageSize, len(supersededIDs))]
		if err := syncPathPositionTransaction(ledgerDB, s.SyncPathId, true, func(tx *gorm.DB) error {
			return tx.Where("sync_path_id = ? AND id IN ?", s.SyncPathId, ids).Delete(&models.SyncFile{}).Error
		}); err != nil {
			return fmt.Errorf("删除已替换的百度旧路径记录失败：%w", err)
		}
	}
	if err := s.saveRootEvidence(); err != nil {
		return err
	}
	s.Logger.Debugf("同步文件记录保存完成，缓存中剩余 %d 条受保护数据", s.memSyncCache.Count())
	return s.Context.Err()
}

const syncLedgerPostgresUpdateSQL = `UPDATE sync_files AS s SET
	updated_at = $2,
	file_name = u.file_name,
	v115_pick_code = u.v115_pick_code,
	remote_object_id = u.remote_object_id,
	file_size = u.file_size,
	modified_at = u.modified_at,
	remote_dir_path = u.remote_dir_path,
	local_file_path = u.local_file_path,
	thumb_url = u.thumb_url,
	openlist_sign = u.openlist_sign,
	content_sha1 = u.content_sha1,
	content_md5 = u.content_md5,
	parent_id = u.parent_id
FROM unnest(
	$3::bigint[],
	$4::text[],
	$5::text[],
	$6::text[],
	$7::bigint[],
	$8::bigint[],
	$9::text[],
	$10::text[],
	$11::text[],
	$12::text[],
	$13::text[],
	$14::text[],
	$15::text[]
) AS u(
	id,
	file_name,
	v115_pick_code,
	remote_object_id,
	file_size,
	modified_at,
	remote_dir_path,
	local_file_path,
	thumb_url,
	openlist_sign,
	content_sha1,
	content_md5,
	parent_id
)
WHERE s.id = u.id AND s.sync_path_id = $1`

func updateSyncLedgerRows(tx *gorm.DB, syncPathID uint, rows []syncLedgerUpdate, updatedAt int64) error {
	if len(rows) == 0 {
		return nil
	}
	if tx.Dialector.Name() == "postgres" {
		return updateSyncLedgerRowsPostgres(tx, syncPathID, rows, updatedAt)
	}
	for start := 0; start < len(rows); start += syncLedgerSQLiteBatchSize {
		batch := rows[start:min(start+syncLedgerSQLiteBatchSize, len(rows))]
		ids := make([]uint, len(batch))
		rowValues := make([][12]any, len(batch))
		for i, row := range batch {
			ids[i] = row.id
			rowValues[i] = row.values.columnValues()
		}
		updates := map[string]any{"updated_at": updatedAt}
		for i, column := range syncLedgerColumns {
			var sql strings.Builder
			sql.WriteString("CASE id")
			args := make([]any, 0, len(batch)*2)
			for j, row := range batch {
				sql.WriteString(" WHEN ? THEN ?")
				args = append(args, row.id, rowValues[j][i])
			}
			sql.WriteString(" ELSE " + column + " END")
			updates[column] = gorm.Expr(sql.String(), args...)
		}
		if err := tx.Model(&models.SyncFile{}).Where("sync_path_id = ? AND id IN ?", syncPathID, ids).Updates(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

func updateSyncLedgerRowsPostgres(tx *gorm.DB, syncPathID uint, rows []syncLedgerUpdate, updatedAt int64) error {
	for start := 0; start < len(rows); start += syncLedgerPostgresBatchSize {
		batch := rows[start:min(start+syncLedgerPostgresBatchSize, len(rows))]
		n := len(batch)
		ids := make([]int64, n)
		fileNames := make([]string, n)
		v115PickCodes := make([]string, n)
		remoteObjectIDs := make([]string, n)
		fileSizes := make([]int64, n)
		modifiedAts := make([]int64, n)
		remoteDirPaths := make([]string, n)
		localFilePaths := make([]string, n)
		thumbURLs := make([]string, n)
		openlistSigns := make([]string, n)
		contentSHA1s := make([]string, n)
		contentMD5s := make([]string, n)
		parentIDs := make([]string, n)
		for i, row := range batch {
			ids[i] = int64(row.id)
			fileNames[i] = row.values.fileName
			v115PickCodes[i] = row.values.v115PickCode
			remoteObjectIDs[i] = row.values.remoteObjectID
			fileSizes[i] = row.values.fileSize
			modifiedAts[i] = row.values.modifiedAt
			remoteDirPaths[i] = row.values.remoteDirPath
			localFilePaths[i] = row.values.localFilePath
			thumbURLs[i] = row.values.thumbURL
			openlistSigns[i] = row.values.openlistSign
			contentSHA1s[i] = row.values.contentSHA1
			contentMD5s[i] = row.values.contentMD5
			parentIDs[i] = row.values.parentID
		}
		if err := tx.Table("sync_files").Exec(
			syncLedgerPostgresUpdateSQL,
			int64(syncPathID),
			updatedAt,
			ids,
			fileNames,
			v115PickCodes,
			remoteObjectIDs,
			fileSizes,
			modifiedAts,
			remoteDirPaths,
			localFilePaths,
			thumbURLs,
			openlistSigns,
			contentSHA1s,
			contentMD5s,
			parentIDs,
		).Error; err != nil {
			return err
		}
	}
	return nil
}

// syncPositionTransaction 将失效区间包住提交，包括失败和提交结果不确定的退出。
func syncPositionTransaction(handle *gorm.DB, changed bool, write func(*gorm.DB) error) error {
	return syncPathPositionTransaction(handle, 0, changed, write)
}

// syncPathPositionTransaction 在已知 syncPathID 时仅失效并阻塞当前目录的逻辑位置快照。
// 先取得数据库事务与来源写屏障，再登记位置变更区间，避免多写者等待数据库锁期间互相拖长读者阻塞；
// 结束回调延迟到事务提交或回滚退出之后执行，保证写入期间的未提交中间态不会发布到缓存。
func syncPathPositionTransaction(handle *gorm.DB, syncPathID uint, changed bool, write func(*gorm.DB) error) error {
	var finish func()
	defer func() {
		if finish != nil {
			finish()
		}
	}()
	return handle.Transaction(func(tx *gorm.DB) error {
		if err := models.LockEmbySourceMutationTx(tx); err != nil {
			return err
		}
		if changed && finish == nil {
			if syncPathID != 0 {
				finish = models.BeginSyncPositionPathMutation(syncPathID)
			} else {
				finish = models.BeginSyncPositionMutation()
			}
		}
		return write(tx)
	})
}
