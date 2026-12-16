package migration

import (
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// Migrate 初始化空库或执行已有库升级与索引校验。
func Migrate() error {
	finishPosition := models.BeginSyncPositionMutation()
	defer finishPosition()
	existing, err := InitDB()
	if err != nil {
		return err
	}
	if existing {
		migrator, err := readMigrationRecord(db.Db)
		if err != nil {
			return err
		}
		return migrateExistingDB(migrator)
	}
	return nil
}

func migrateExistingDB(migrator models.Migrator) error {
	if migrator.SchemaVersion > models.MaxVersionCode {
		return fmt.Errorf("当前数据库版本 v%d 高于当前程序支持的 v%d，请升级程序版本", migrator.SchemaVersion, models.MaxVersionCode)
	}
	if migrator.SchemaVersion < models.MinSupportedOnlineUpgradeVersion {
		return fmt.Errorf(
			"当前数据库版本 v%d 过旧，不支持直接在线升级至 v%d；请先升级至最后一个 v%d 版本完成过渡，或使用 v67–v%d 逻辑备份在全新 v%d 数据库中恢复",
			migrator.SchemaVersion, models.MaxVersionCode, models.MinSupportedOnlineUpgradeVersion, models.MinSupportedOnlineUpgradeVersion, models.MaxVersionCode,
		)
	}
	if migrator.SchemaVersion == models.MinSupportedOnlineUpgradeVersion {
		if err := migrateV74ToV75(db.Db); err != nil {
			return err
		}
		migrator.SchemaVersion = models.MaxVersionCode
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("已完成数据库 v%d -> v%d 单事务升级", models.MinSupportedOnlineUpgradeVersion, models.MaxVersionCode)
		}
		return nil
	}
	if err := ensureV75RuntimeIndexes(db.Db); err != nil {
		return err
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("当前数据库版本 %d", migrator.SchemaVersion)
	}
	return nil
}

func ensureV75RuntimeIndexes(conn *gorm.DB) error {
	if err := EnsureSyncFileLookupIndexes(conn); err != nil {
		return fmt.Errorf("补齐同步文件查询索引失败：%w", err)
	}
	if err := EnsureEmbySyncFileLookupIndexes(conn); err != nil {
		return fmt.Errorf("补齐媒体库同步文件查询索引失败：%w", err)
	}
	if err := EnsureEmbyMediaLookupIndexes(conn); err != nil {
		return fmt.Errorf("补齐媒体条目查询索引失败：%w", err)
	}
	if err := EnsureStrmGenerationQueueIndex(conn); err != nil {
		return fmt.Errorf("补齐 STRM 队列排序索引失败：%w", err)
	}
	if err := EnsureStrmGenerationActivePathIndex(conn); err != nil {
		return fmt.Errorf("补齐 STRM 活跃路径查询索引失败：%w", err)
	}
	if err := EnsureUploadTaskPendingSourceCleanupIndex(conn); err != nil {
		return fmt.Errorf("补齐待清理源文件上传任务索引失败：%w", err)
	}
	if err := EnsureDirectoryUploadProcessedTaskRuleIndex(conn); err != nil {
		return fmt.Errorf("补齐目录监控已处理账本查询索引失败：%w", err)
	}
	if err := ensureAccountIdentityUniqueIndexes(conn); err != nil {
		return fmt.Errorf("补齐账号备注和用户 ID 唯一索引失败：%w", err)
	}
	if err := ensureActiveTransferTaskUniqueIndexes(conn); err != nil {
		return fmt.Errorf("补齐活跃传输任务唯一索引失败：%w", err)
	}
	return nil
}

func findDuplicateAccountValues(dbConn *gorm.DB, tableName, column string) ([]string, error) {
	if !dbConn.Migrator().HasTable(tableName) {
		return nil, nil
	}
	var values []string
	query := fmt.Sprintf("SELECT %s FROM %s WHERE %s IS NOT NULL AND %s <> '' GROUP BY %s HAVING COUNT(*) > 1", column, tableName, column, column, column)
	if err := dbConn.Raw(query).Scan(&values).Error; err != nil {
		return nil, err
	}
	return values, nil
}

func ensureAccountIdentityUniqueIndexes(dbConn *gorm.DB) error {
	if !dbConn.Migrator().HasTable(&models.Account{}) {
		return nil
	}
	for _, column := range []string{"name", "provider_user_id"} {
		values, err := findDuplicateAccountValues(dbConn, "accounts", column)
		if err != nil {
			return fmt.Errorf("检查 accounts.%s 重复值失败：%w", column, err)
		}
		if len(values) > 0 {
			return fmt.Errorf("accounts.%s 存在重复非空值 %q，请先合并或删除重复账号后重试升级", column, strings.Join(values, "、"))
		}
	}
	if err := createAccountIdentityUniqueIndexes(dbConn); err != nil {
		return err
	}
	if !dbConn.Migrator().HasIndex(&models.Account{}, models.AccountNameUniqueIndexName) || !dbConn.Migrator().HasIndex(&models.Account{}, models.AccountUserIDUniqueIndexName) {
		return fmt.Errorf("账号唯一索引创建后仍未找到")
	}
	return nil
}

func ensureActiveTransferTaskUniqueIndexes(dbConn *gorm.DB) error {
	if err := ensureActiveDownloadTaskUniqueIndex(dbConn); err != nil {
		return err
	}
	return ensureActiveUploadTaskUniqueIndex(dbConn)
}

// ensureActiveDownloadTaskUniqueIndex 让同一来源、存储类型、账号、下载范围和远端定位最多存在一个活跃下载任务。
// 远端定位不足以可靠去重的历史任务不参与约束；迁移时下载中的任务优先于待下载任务，同状态保留最早创建的任务。
func ensureActiveDownloadTaskUniqueIndex(dbConn *gorm.DB) error {
	if dbConn == nil {
		return errors.New("数据库连接为空")
	}
	if !dbConn.Migrator().HasTable(&models.DbDownloadTask{}) {
		return nil
	}
	if !dbConn.Migrator().HasColumn(&models.DbDownloadTask{}, "dedup_scope_hash") || !dbConn.Migrator().HasColumn(&models.DbDownloadTask{}, "dedup_locator_hash") {
		if err := dbConn.AutoMigrate(&models.DbDownloadTask{}); err != nil {
			return fmt.Errorf("补齐下载任务去重字段失败：%w", err)
		}
	}

	indexExists := dbConn.Migrator().HasIndex(&models.DbDownloadTask{}, models.ActiveDownloadTaskUniqueIndexName)
	needsBackfill, err := downloadTaskDeduplicationBackfillNeeded(dbConn)
	if err != nil {
		return err
	}
	if indexExists && !needsBackfill {
		return nil
	}

	return dbConn.Transaction(func(tx *gorm.DB) error {
		if tx.Migrator().HasIndex(&models.DbDownloadTask{}, models.ActiveDownloadTaskUniqueIndexName) {
			if err := tx.Exec("DROP INDEX IF EXISTS " + models.ActiveDownloadTaskUniqueIndexName).Error; err != nil {
				return fmt.Errorf("重建活跃下载任务唯一索引前删除旧索引失败：%w", err)
			}
		}
		if err := tx.Table("download_tasks").Where("status IS NULL").Update("status", models.DownloadStatusPending).Error; err != nil {
			return fmt.Errorf("初始化旧下载任务状态失败：%w", err)
		}
		if err := tx.Table("download_tasks").Where("account_id IS NULL").Update("account_id", 0).Error; err != nil {
			return fmt.Errorf("初始化旧下载任务账号失败：%w", err)
		}
		if err := backfillDownloadTaskDeduplicationKeys(tx); err != nil {
			return err
		}
		if err := cancelDuplicateActiveDownloadTasks(tx); err != nil {
			return err
		}
		return createActiveDownloadTaskUniqueIndex(tx)
	})
}

func downloadTaskDeduplicationBackfillNeeded(dbConn *gorm.DB) (bool, error) {
	var count int64
	err := dbConn.Model(&models.DbDownloadTask{}).
		Where("(COALESCE(dedup_scope_hash, '') = '' OR COALESCE(dedup_locator_hash, '') = '') AND (COALESCE(remote_file_id, '') <> '' OR COALESCE(remote_download_url, '') <> '' OR COALESCE(local_source_path, '') <> '')").
		Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("检查下载任务去重键回填状态失败：%w", err)
	}
	return count > 0, nil
}

func backfillDownloadTaskDeduplicationKeys(dbConn *gorm.DB) error {
	const batchSize = 500
	var tasks []models.DbDownloadTask
	return dbConn.Order("id ASC").FindInBatches(&tasks, batchSize, func(tx *gorm.DB, _ int) error {
		for i := range tasks {
			task := &tasks[i]
			oldScopeHash, oldLocatorHash := task.DedupScopeHash, task.DedupLocatorHash
			models.SetDownloadTaskDeduplicationKeys(task)
			if task.DedupScopeHash == oldScopeHash && task.DedupLocatorHash == oldLocatorHash {
				continue
			}
			if err := tx.Model(&models.DbDownloadTask{}).Where("id = ?", task.ID).Updates(map[string]any{
				"dedup_scope_hash":   task.DedupScopeHash,
				"dedup_locator_hash": task.DedupLocatorHash,
			}).Error; err != nil {
				return fmt.Errorf("回填下载任务 %d 去重键失败：%w", task.ID, err)
			}
		}
		return nil
	}).Error
}

func cancelDuplicateActiveDownloadTasks(dbConn *gorm.DB) error {
	type downloadTaskScope struct {
		source           models.DownloadSource
		sourceType       models.SourceType
		accountID        uint
		dedupScopeHash   string
		dedupLocatorHash string
	}

	var tasks []models.DbDownloadTask
	if err := dbConn.
		Where("dedup_scope_hash IS NOT NULL AND dedup_scope_hash <> '' AND dedup_locator_hash IS NOT NULL AND dedup_locator_hash <> '' AND status IN ?", models.ActiveDownloadTaskStatuses()).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		return fmt.Errorf("读取活跃下载任务失败：%w", err)
	}

	groups := make(map[downloadTaskScope][]models.DbDownloadTask)
	for _, task := range tasks {
		scope := downloadTaskScope{
			source:           task.Source,
			sourceType:       task.SourceType,
			accountID:        task.AccountId,
			dedupScopeHash:   task.DedupScopeHash,
			dedupLocatorHash: task.DedupLocatorHash,
		}
		groups[scope] = append(groups[scope], task)
	}

	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		retained := group[0]
		for _, task := range group[1:] {
			if activeDownloadTaskStatusPriority(task.Status) > activeDownloadTaskStatusPriority(retained.Status) {
				retained = task
			}
		}
		for _, task := range group {
			if task.ID == retained.ID {
				continue
			}
			result := dbConn.Model(&models.DbDownloadTask{}).
				Where("id = ? AND status IN ?", task.ID, models.ActiveDownloadTaskStatuses()).
				Updates(map[string]any{
					"status":        models.DownloadStatusCancelled,
					"error_message": fmt.Sprintf("数据库迁移时取消：同一下载目标已存在活跃下载任务 %d", retained.ID),
					"ended_at":      helpers.NowUnixMilli(),
				})
			if result.Error != nil {
				return fmt.Errorf("取消重复活跃下载任务 %d 失败：%w", task.ID, result.Error)
			}
		}
	}
	return nil
}

func activeDownloadTaskStatusPriority(status models.DownloadStatus) int {
	switch status {
	case models.DownloadStatusDownloading:
		return 2
	case models.DownloadStatusPending:
		return 1
	default:
		return 0
	}
}

// ensureActiveUploadTaskUniqueIndex 让同一来源、存储类型、账号和真实目标最多存在一个活跃上传任务。
// 历史任务没有可确认的完整目标路径时不参与约束；迁移时保留最靠近完成状态的任务，同状态保留最早创建的任务。
func ensureActiveUploadTaskUniqueIndex(dbConn *gorm.DB) error {
	if dbConn == nil {
		return errors.New("数据库连接为空")
	}
	if !dbConn.Migrator().HasTable(&models.DbUploadTask{}) {
		return nil
	}
	if dbConn.Migrator().HasIndex(&models.DbUploadTask{}, models.ActiveUploadTaskUniqueIndexName) {
		return nil
	}
	return dbConn.Transaction(func(tx *gorm.DB) error {
		if tx.Migrator().HasIndex(&models.DbUploadTask{}, models.ActiveUploadTaskUniqueIndexName) {
			return nil
		}
		if err := tx.Table("upload_tasks").Where("status IS NULL").Update("status", models.UploadStatusPending).Error; err != nil {
			return fmt.Errorf("初始化旧上传任务状态失败：%w", err)
		}
		if err := tx.Table("upload_tasks").Where("account_id IS NULL").Update("account_id", 0).Error; err != nil {
			return fmt.Errorf("初始化旧上传任务账号失败：%w", err)
		}
		if err := cancelDuplicateActiveUploadTasks(tx); err != nil {
			return err
		}
		return createActiveUploadTaskUniqueIndex(tx)
	})
}

func cancelDuplicateActiveUploadTasks(dbConn *gorm.DB) error {
	type uploadTaskScope struct {
		source     models.UploadSource
		sourceType models.SourceType
		accountID  uint
		target     string
	}
	var tasks []models.DbUploadTask
	if err := dbConn.
		Where("remote_full_path IS NOT NULL AND remote_full_path <> '' AND status IN ?", models.ActiveUploadTaskStatuses()).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		return fmt.Errorf("读取活跃上传任务失败：%w", err)
	}

	groups := make(map[uploadTaskScope][]models.DbUploadTask)
	for _, task := range tasks {
		scope := uploadTaskScope{
			source:     task.Source,
			sourceType: task.SourceType,
			accountID:  task.AccountId,
			target:     task.TargetKey(),
		}
		groups[scope] = append(groups[scope], task)
	}

	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		retained := group[0]
		for _, task := range group[1:] {
			if activeUploadTaskStatusPriority(task.Status) > activeUploadTaskStatusPriority(retained.Status) {
				retained = task
			}
		}
		for _, task := range group {
			if task.ID == retained.ID {
				continue
			}
			result := dbConn.Model(&models.DbUploadTask{}).
				Where("id = ? AND status IN ?", task.ID, models.ActiveUploadTaskStatuses()).
				Updates(map[string]any{
					"status":                models.UploadStatusCancelled,
					"error_message":         fmt.Sprintf("数据库迁移时取消：同一远端目标已存在活跃上传任务 %d", retained.ID),
					"ended_at":              helpers.NowUnixMilli(),
					"source_cleanup_status": models.PendingSourceCleanupToNoneExpr(),
				})
			if result.Error != nil {
				return fmt.Errorf("取消重复活跃上传任务 %d 失败：%w", task.ID, result.Error)
			}
		}
	}
	return nil
}

func activeUploadTaskStatusPriority(status models.UploadStatus) int {
	switch status {
	case models.UploadStatusRemoteCompletedFinalizing:
		return 4
	case models.UploadStatusRemoteCompletedPendingFinalize:
		return 3
	case models.UploadStatusUploading:
		return 2
	case models.UploadStatusPending:
		return 1
	default:
		return 0
	}
}

// BatchCreateTable 补齐缺失的表、字段和派生索引。
func BatchCreateTable() error {
	return batchCreateTable(db.Db, false)
}

// 空库事务遇错立即返回；公开修复入口仍尝试其余表并返回最后一项错误。
func batchCreateTable(conn *gorm.DB, stopOnError bool) error {
	var err error
	var lastErr error
	for _, table := range models.AllTables {
		switch table.(type) {
		case models.EmbyObservedEvidenceIndex, *models.EmbyObservedEvidenceIndex, models.EmbyItemMembership, *models.EmbyItemMembership:
			// 派生表须与回填原子发布，修复缺表时不能先暴露空索引。
			continue
		}
		err = conn.AutoMigrate(table)
		if err != nil {
			if stopOnError {
				return err
			}
			lastErr = err
		}
	}
	if lastErr != nil {
		return lastErr
	}
	if err := ensureAccountIdentityUniqueIndexes(conn); err != nil {
		return err
	}
	if err := ensureActiveTransferTaskUniqueIndexes(conn); err != nil {
		return err
	}
	if err := EnsureSyncFileLookupIndexes(conn); err != nil {
		return err
	}
	if err := EnsureEmbySyncFileLookupIndexes(conn); err != nil {
		return err
	}
	if err := EnsureEmbyMediaLookupIndexes(conn); err != nil {
		return err
	}
	if err := EnsureStrmGenerationQueueIndex(conn); err != nil {
		return err
	}
	if err := EnsureStrmGenerationActivePathIndex(conn); err != nil {
		return err
	}
	if err := EnsureUploadTaskPendingSourceCleanupIndex(conn); err != nil {
		return err
	}
	if err := EnsureDirectoryUploadProcessedTaskRuleIndex(conn); err != nil {
		return err
	}
	return conn.Transaction(func(tx *gorm.DB) error {
		for _, table := range models.AllTables {
			switch table.(type) {
			case models.EmbyObservedEvidenceIndex, *models.EmbyObservedEvidenceIndex:
				if err := models.RebuildEmbyObservedEvidenceIndex(tx); err != nil {
					return err
				}
			case models.EmbyItemMembership, *models.EmbyItemMembership:
				if err := models.RebuildEmbyItemMembership(tx); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func InitMigrationTable(version int) {
	if err := initMigrationTable(db.Db, version); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("初始化数据库版本表失败：%v", err)
		}
		return
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("初始化数据库版本表，当前版本为 %d", version)
	}
}

func initMigrationTable(conn *gorm.DB, version int) error {
	migrator := models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: version}
	return conn.Save(&migrator).Error
}

// InitDB 将空库结构、默认数据及版本放入同一事务；existing 表示已存在版本表。
func InitDB() (existing bool, err error) {
	if db.Db.Migrator().HasTable("migrator") {
		if _, err := readMigrationRecord(db.Db); err != nil {
			return true, err
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debug("数据库版本表已存在，跳过初始化数据库过程")
		}
		return true, nil
	}
	for _, table := range models.AllTables {
		if db.Db.Migrator().HasTable(table) {
			return false, fmt.Errorf("数据库版本表 migrator 缺失，但已存在业务表 %s，无法确定迁移起点", models.GetTableName(table))
		}
	}
	for _, legacyTable := range legacyV74BusinessTableNames() {
		if db.Db.Migrator().HasTable(legacyTable) {
			return false, fmt.Errorf("数据库版本表 migrator 缺失，但已存在业务表 %s，无法确定迁移起点", legacyTable)
		}
	}
	err = db.Db.Transaction(func(tx *gorm.DB) error {
		if err := batchCreateTable(tx, true); err != nil {
			return fmt.Errorf("初始化数据库结构失败：%w", err)
		}
		if _, err := initSettings(tx); err != nil {
			return fmt.Errorf("初始化默认配置失败：%w", err)
		}
		if err := models.InitScrapeSettingWithDB(tx, true); err != nil {
			return fmt.Errorf("初始化刮削配置和分类失败：%w", err)
		}
		if err := models.InitMediaServerConfig(tx, models.MediaServerEmby); err != nil {
			return fmt.Errorf("初始化 Emby 配置失败：%w", err)
		}
		if err := models.InitMediaServerConfig(tx, models.MediaServerJellyfin); err != nil {
			return fmt.Errorf("初始化 Jellyfin 配置失败：%w", err)
		}
		if err := initMigrationTable(tx, models.MaxVersionCode); err != nil {
			return fmt.Errorf("初始化数据库版本表失败：%w", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	runSQLiteOptimizeBestEffort(db.Db)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Info("已完成数据库初始化")
	}
	return false, nil
}

func InitSettings() {
	created, err := initSettings(db.Db)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("初始化默认配置失败：%v", err)
		}
		return
	}
	if created && helpers.AppLogger != nil {
		helpers.AppLogger.Info("已默认添加配置")
	}
}

func initSettings(conn *gorm.DB) (bool, error) {
	var existing models.Settings
	serr := conn.Model(&models.Settings{}).First(&existing).Error
	if serr == nil {
		return false, nil
	}
	if !errors.Is(serr, gorm.ErrRecordNotFound) {
		return false, serr
	}
	defaultSettings := models.DefaultV75Settings()
	if ipv4, ipErr := helpers.GetLocalIP(); ipErr == nil && ipv4 != "" {
		defaultSettings.StrmBaseUrl = fmt.Sprintf("http://%s:12333", ipv4)
	}
	if err := conn.Save(&defaultSettings).Error; err != nil {
		return false, err
	}
	return true, nil
}

func BatchDropTable() error {
	finishPosition := models.BeginSyncPositionMutation()
	defer finishPosition()
	var err, lastErr error
	for _, table := range models.AllTables {
		err = db.Db.Migrator().DropTable(table)
		if err != nil {
			lastErr = err
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("删除表失败：%v", err)
			}
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return nil
}

// BatchRepairTableSeq 批量更新表的主键序列（仅处理 PostgreSQL）。
func BatchRepairTableSeq() error {
	if db.Db.Dialector.Name() != "postgres" {
		return nil
	}
	var err, lastErr error
	for _, table := range models.AllTables {
		tableName := models.GetTableName(table)
		err = ResetSequence(tableName, "id")
		if err != nil {
			lastErr = err
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("修复表 %s 的主键序列失败：%v", tableName, err)
			}
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return nil
}

func ResetSequence(tableName string, columnName string) error {
	return db.Db.Transaction(func(tx *gorm.DB) error {
		return ResetSequenceTx(tx, tableName, columnName)
	})
}

// EnsureActiveDownloadTaskUniqueIndex 清理重复活跃下载任务并补齐活跃下载任务唯一索引。
func EnsureActiveDownloadTaskUniqueIndex(dbConn *gorm.DB) error {
	return ensureActiveDownloadTaskUniqueIndex(dbConn)
}

// EnsureActiveUploadTaskUniqueIndex 清理重复活跃上传任务并补齐活跃上传任务唯一索引。
func EnsureActiveUploadTaskUniqueIndex(dbConn *gorm.DB) error {
	return ensureActiveUploadTaskUniqueIndex(dbConn)
}
