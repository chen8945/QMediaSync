package models

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"

	"gorm.io/gorm"
)

// Migrator 保存当前数据库结构版本号。
type Migrator struct {
	BaseModel
	SchemaVersion int `gorm:"column:schema_version" json:"schema_version"` // 数据库结构版本号
}

// MaxVersionCode 是当前程序支持的数据库结构版本号。
var MaxVersionCode = 75

// MinSupportedOnlineUpgradeVersion 是支持直接在线升级的最低旧数据库版本。
const MinSupportedOnlineUpgradeVersion = 74

const (
	activeDownloadTaskUniqueIndexName = "idx_download_tasks_active_target"
	activeUploadTaskUniqueIndexName   = "idx_upload_tasks_active_target"
	accountNameUniqueIndexName        = "idx_accounts_name"
	accountUserIDUniqueIndexName      = "idx_accounts_provider_user_id"
)

// AllTables 注册 v75 全量 53 张持久化表模型。
var AllTables = []any{
	Migrator{}, DirectoryOperation{},
	BackupConfig{}, BackupRecord{},
	ApiKey{}, UserSession{}, Settings{}, FnosProxyConfig{}, Sync{}, User{}, Account{},
	SyncPath{}, SyncFile{}, SyncRootEvidence{}, SyncPathScrapePath{}, DirectoryUploadRule{}, DirectoryUploadProcessedFile{}, SyncPathIdempotencyRecord{},
	ScrapeSettings{}, ScrapePath{}, MovieCategory{}, TvShowCategory{}, ScrapePathCategory{},
	ScrapeMediaFile{}, Media{}, MediaSeason{}, MediaEpisode{}, ScrapeStrmPath{},
	RequestStat{}, MediaServerConfig{}, EmbyMediaItem{}, EmbyMediaSyncFile{}, EmbyLibrary{}, EmbyLibrarySyncPath{}, EmbyLibraryRefreshTask{},
	EmbyIndexState{}, EmbyItemState{}, EmbyItemEvidence{}, EmbyWebhookRecord{}, EmbyWebhookTarget{}, EmbyObservedEvidenceIndex{}, EmbyItemMembership{},
	DbDownloadTask{}, DbUploadTask{}, UploadSession{}, StrmGenerationTask{}, NotificationChannel{}, TelegramChannelConfig{}, MeoWChannelConfig{}, BarkChannelConfig{},
	ServerChanChannelConfig{}, CustomWebhookChannelConfig{}, NotificationRule{},
}

func (*Migrator) TableName() string {
	return "migrator"
}

// Migrate 初始化空库或执行已有库升级与索引校验。
func Migrate() error {
	finishPosition := BeginSyncPositionMutation()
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

func migrateExistingDB(migrator Migrator) error {
	if migrator.SchemaVersion > MaxVersionCode {
		return fmt.Errorf("当前数据库版本 v%d 高于当前程序支持的 v%d，请升级程序版本", migrator.SchemaVersion, MaxVersionCode)
	}
	if migrator.SchemaVersion < MinSupportedOnlineUpgradeVersion {
		return fmt.Errorf(
			"当前数据库版本 v%d 过旧，不支持直接在线升级至 v%d；请先升级至最后一个 v%d 版本完成过渡，或使用 v67–v%d 逻辑备份在全新 v%d 数据库中恢复",
			migrator.SchemaVersion, MaxVersionCode, MinSupportedOnlineUpgradeVersion, MinSupportedOnlineUpgradeVersion, MaxVersionCode,
		)
	}
	if migrator.SchemaVersion == MinSupportedOnlineUpgradeVersion {
		if err := migrateV74ToV75(db.Db); err != nil {
			return err
		}
		migrator.SchemaVersion = MaxVersionCode
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("已完成数据库 v%d -> v%d 单事务升级", MinSupportedOnlineUpgradeVersion, MaxVersionCode)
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
	if err := ensureAccountIdentityUniqueIndexes(conn); err != nil {
		return fmt.Errorf("补齐账号备注和用户 ID 唯一索引失败：%w", err)
	}
	if err := ensureActiveTransferTaskUniqueIndexes(conn); err != nil {
		return fmt.Errorf("补齐活跃传输任务唯一索引失败：%w", err)
	}
	return nil
}

// MigrateEmbyDeletionSchema 补齐媒体服务器索引、身份及持久删除结构，不从旧媒体行生成可信证据。
func MigrateEmbyDeletionSchema(tx *gorm.DB) error {
	return tx.AutoMigrate(
		&EmbyMediaItem{},
		&EmbyMediaSyncFile{},
		&EmbyIndexState{},
		&EmbyItemState{},
		&EmbyItemEvidence{},
		&EmbyWebhookRecord{},
		&EmbyWebhookTarget{},
		&EmbyObservedEvidenceIndex{},
		&EmbyItemMembership{},
	)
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
	if !dbConn.Migrator().HasTable(&Account{}) {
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
	if !dbConn.Migrator().HasIndex(&Account{}, accountNameUniqueIndexName) || !dbConn.Migrator().HasIndex(&Account{}, accountUserIDUniqueIndexName) {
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
	if !dbConn.Migrator().HasTable(&DbDownloadTask{}) {
		return nil
	}
	if !dbConn.Migrator().HasColumn(&DbDownloadTask{}, "dedup_scope_hash") || !dbConn.Migrator().HasColumn(&DbDownloadTask{}, "dedup_locator_hash") {
		if err := dbConn.AutoMigrate(&DbDownloadTask{}); err != nil {
			return fmt.Errorf("补齐下载任务去重字段失败：%w", err)
		}
	}

	indexExists := dbConn.Migrator().HasIndex(&DbDownloadTask{}, activeDownloadTaskUniqueIndexName)
	needsBackfill, err := downloadTaskDeduplicationBackfillNeeded(dbConn)
	if err != nil {
		return err
	}
	if indexExists && !needsBackfill {
		return nil
	}

	return dbConn.Transaction(func(tx *gorm.DB) error {
		if tx.Migrator().HasIndex(&DbDownloadTask{}, activeDownloadTaskUniqueIndexName) {
			if err := tx.Exec("DROP INDEX IF EXISTS " + activeDownloadTaskUniqueIndexName).Error; err != nil {
				return fmt.Errorf("重建活跃下载任务唯一索引前删除旧索引失败：%w", err)
			}
		}
		if err := tx.Table("download_tasks").Where("status IS NULL").Update("status", DownloadStatusPending).Error; err != nil {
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
	err := dbConn.Model(&DbDownloadTask{}).
		Where("(COALESCE(dedup_scope_hash, '') = '' OR COALESCE(dedup_locator_hash, '') = '') AND (COALESCE(remote_file_id, '') <> '' OR COALESCE(remote_download_url, '') <> '' OR COALESCE(local_source_path, '') <> '')").
		Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("检查下载任务去重键回填状态失败：%w", err)
	}
	return count > 0, nil
}

func backfillDownloadTaskDeduplicationKeys(dbConn *gorm.DB) error {
	const batchSize = 500
	var tasks []DbDownloadTask
	return dbConn.Order("id ASC").FindInBatches(&tasks, batchSize, func(tx *gorm.DB, _ int) error {
		for i := range tasks {
			task := &tasks[i]
			oldScopeHash, oldLocatorHash := task.DedupScopeHash, task.DedupLocatorHash
			setDownloadTaskDeduplicationKeys(task)
			if task.DedupScopeHash == oldScopeHash && task.DedupLocatorHash == oldLocatorHash {
				continue
			}
			if err := tx.Model(&DbDownloadTask{}).Where("id = ?", task.ID).Updates(map[string]any{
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
		source           DownloadSource
		sourceType       SourceType
		accountID        uint
		dedupScopeHash   string
		dedupLocatorHash string
	}

	var tasks []DbDownloadTask
	if err := dbConn.
		Where("dedup_scope_hash IS NOT NULL AND dedup_scope_hash <> '' AND dedup_locator_hash IS NOT NULL AND dedup_locator_hash <> '' AND status IN ?", activeDownloadTaskStatuses()).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		return fmt.Errorf("读取活跃下载任务失败：%w", err)
	}

	groups := make(map[downloadTaskScope][]DbDownloadTask)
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
			result := dbConn.Model(&DbDownloadTask{}).
				Where("id = ? AND status IN ?", task.ID, activeDownloadTaskStatuses()).
				Updates(map[string]any{
					"status":        DownloadStatusCancelled,
					"error_message": fmt.Sprintf("数据库迁移时取消：同一下载目标已存在活跃下载任务 %d", retained.ID),
					"ended_at":      time.Now().Unix(),
				})
			if result.Error != nil {
				return fmt.Errorf("取消重复活跃下载任务 %d 失败：%w", task.ID, result.Error)
			}
		}
	}
	return nil
}

func activeDownloadTaskStatusPriority(status DownloadStatus) int {
	switch status {
	case DownloadStatusDownloading:
		return 2
	case DownloadStatusPending:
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
	if !dbConn.Migrator().HasTable(&DbUploadTask{}) {
		return nil
	}
	if dbConn.Migrator().HasIndex(&DbUploadTask{}, activeUploadTaskUniqueIndexName) {
		return nil
	}
	return dbConn.Transaction(func(tx *gorm.DB) error {
		if tx.Migrator().HasIndex(&DbUploadTask{}, activeUploadTaskUniqueIndexName) {
			return nil
		}
		if err := tx.Table("upload_tasks").Where("status IS NULL").Update("status", UploadStatusPending).Error; err != nil {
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
		source     UploadSource
		sourceType SourceType
		accountID  uint
		target     string
	}
	var tasks []DbUploadTask
	if err := dbConn.
		Where("remote_full_path IS NOT NULL AND remote_full_path <> '' AND status IN ?", activeUploadTaskStatuses()).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		return fmt.Errorf("读取活跃上传任务失败：%w", err)
	}

	groups := make(map[uploadTaskScope][]DbUploadTask)
	for _, task := range tasks {
		scope := uploadTaskScope{
			source:     task.Source,
			sourceType: task.SourceType,
			accountID:  task.AccountId,
			target:     task.targetKey(),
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
			result := dbConn.Model(&DbUploadTask{}).
				Where("id = ? AND status IN ?", task.ID, activeUploadTaskStatuses()).
				Updates(map[string]any{
					"status":        UploadStatusCancelled,
					"error_message": fmt.Sprintf("数据库迁移时取消：同一远端目标已存在活跃上传任务 %d", retained.ID),
					"ended_at":      time.Now().Unix(),
				})
			if result.Error != nil {
				return fmt.Errorf("取消重复活跃上传任务 %d 失败：%w", task.ID, result.Error)
			}
		}
	}
	return nil
}

func activeUploadTaskStatusPriority(status UploadStatus) int {
	switch status {
	case UploadStatusRemoteCompletedFinalizing:
		return 4
	case UploadStatusRemoteCompletedPendingFinalize:
		return 3
	case UploadStatusUploading:
		return 2
	case UploadStatusPending:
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
	for _, table := range AllTables {
		switch table.(type) {
		case EmbyObservedEvidenceIndex, *EmbyObservedEvidenceIndex, EmbyItemMembership, *EmbyItemMembership:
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
	return conn.Transaction(func(tx *gorm.DB) error {
		for _, table := range AllTables {
			switch table.(type) {
			case EmbyObservedEvidenceIndex, *EmbyObservedEvidenceIndex:
				if err := RebuildEmbyObservedEvidenceIndex(tx); err != nil {
					return err
				}
			case EmbyItemMembership, *EmbyItemMembership:
				if err := RebuildEmbyItemMembership(tx); err != nil {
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
	migrator := Migrator{BaseModel: BaseModel{ID: 1}, SchemaVersion: version}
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
	for _, table := range AllTables {
		if db.Db.Migrator().HasTable(table) {
			return false, fmt.Errorf("数据库版本表 migrator 缺失，但已存在业务表 %s，无法确定迁移起点", GetTableName(table))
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
		if err := initScrapeSetting(tx, true); err != nil {
			return fmt.Errorf("初始化刮削配置和分类失败：%w", err)
		}
		if err := initMediaServerConfig(tx, MediaServerEmby); err != nil {
			return fmt.Errorf("初始化 Emby 配置失败：%w", err)
		}
		if err := initMediaServerConfig(tx, MediaServerJellyfin); err != nil {
			return fmt.Errorf("初始化 Jellyfin 配置失败：%w", err)
		}
		if err := initMigrationTable(tx, MaxVersionCode); err != nil {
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
	var existing Settings
	serr := conn.Model(&Settings{}).First(&existing).Error
	if serr == nil {
		return false, nil
	}
	if !errors.Is(serr, gorm.ErrRecordNotFound) {
		return false, serr
	}
	defaultSettings := DefaultV75Settings()
	if ipv4, ipErr := helpers.GetLocalIP(); ipErr == nil && ipv4 != "" {
		defaultSettings.StrmBaseUrl = fmt.Sprintf("http://%s:12333", ipv4)
	}
	if err := conn.Save(&defaultSettings).Error; err != nil {
		return false, err
	}
	return true, nil
}

func InitScrapeSetting() {
	// 旧调用方保留分类保存失败后继续尝试其余分类的行为。
	if err := initScrapeSetting(db.Db, false); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("初始化刮削设置失败：%v", err)
	}
}

func initScrapeSetting(conn *gorm.DB, stopOnError bool) error {
	var count int64
	if err := conn.Model(&ScrapeSettings{}).Count(&count).Error; err != nil && stopOnError {
		return err
	}
	if count > 0 {
		if !stopOnError && helpers.AppLogger != nil {
			helpers.AppLogger.Debug("刮削设置已存在，跳过初始化")
		}
		return nil
	}

	scrapeSettings := ScrapeSettings{
		TmdbApiKey:      "",
		TmdbAccessToken: "",
		TmdbUrl:         "",
		TmdbImageUrl:    "",
		TmdbLanguage:    helpers.DEFAULT_TMDB_LANGUAGE,
		TmdbEnableProxy: true,
		EnableAi:        AiActionAssist,
		AIProtocol:      "openai_chat",
		AIEnableProxy:   false,
	}
	if err := conn.Save(&scrapeSettings).Error; err != nil && stopOnError {
		return err
	}
	if !stopOnError && helpers.AppLogger != nil {
		helpers.AppLogger.Info("已默认添加刮削设置")
	}

	movieCategories := []MovieCategory{
		{Name: "外语电影", GenreIds: "[]", Language: "[]"},
		{Name: "华语电影", GenreIds: "[]", Language: `["zh", "cn", "bo","za"]`},
		{Name: "动画电影", GenreIds: "[16]", Language: ""},
	}
	for i := range movieCategories {
		if err := conn.Save(&movieCategories[i]).Error; err != nil {
			if stopOnError {
				return err
			}
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("添加%s分类失败：%v", movieCategories[i].Name, err)
			}
		} else if !stopOnError && helpers.AppLogger != nil {
			helpers.AppLogger.Infof("已默认添加%s分类", movieCategories[i].Name)
		}
	}

	tvCategories := []TvShowCategory{
		{Name: "其他剧", GenreIds: "", Countries: ""},
		{Name: "国产剧", GenreIds: "", Countries: `["CN","TW", "HK", "MO"]`},
		{Name: "欧美剧", GenreIds: "", Countries: `["US","GB", "DE", "FR", "ES", "IT", "PT", "RU", "UA"]`},
		{Name: "日韩泰剧", GenreIds: "", Countries: `["JP","KR", "KP", "TH", "IN", "SG"]`},
		{Name: "国漫", GenreIds: "[16]", Countries: `["CN","TW", "HK","MO"]`},
		{Name: "日番", GenreIds: "[16]", Countries: `["JP"]`},
		{Name: "综艺", GenreIds: "[10764, 10767]", Countries: ""},
		{Name: "纪录片", GenreIds: "[99]", Countries: ""},
	}
	for i := range tvCategories {
		if err := conn.Save(&tvCategories[i]).Error; err != nil {
			if stopOnError {
				return err
			}
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("添加%s分类失败：%v", tvCategories[i].Name, err)
			}
		} else if !stopOnError && helpers.AppLogger != nil {
			helpers.AppLogger.Infof("已默认添加%s分类", tvCategories[i].Name)
		}
	}
	return nil
}

// InitEmbyConfig 为新库初始化默认 Emby 媒体服务器配置记录。
func InitEmbyConfig() {
	if err := initMediaServerConfig(db.Db, MediaServerEmby); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("初始化 Emby 配置失败：%v", err)
		}
		return
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Info("已默认添加 Emby 配置")
	}
}

func initMediaServerConfig(conn *gorm.DB, kind MediaServerType) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	var count int64
	if err := conn.Model(&MediaServerConfig{}).Where("media_server_type = ?", kind).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	now := helpers.NowUnix()
	return conn.Model(&MediaServerConfig{}).Create(map[string]any{
		"created_at":                    now,
		"updated_at":                    now,
		"media_server_type":             kind,
		"server_url":                    "",
		"api_key":                       "",
		"last_synced_at":                int64(0),
		"enabled":                       false,
		"sync_enabled":                  false,
		"sync_all_libraries":            true,
		"delete_netdisk_enabled":        false,
		"refresh_library_enabled":       false,
		"media_notification_enabled":    false,
		"extract_media_info_enabled":    false,
		"webhook_auth_enabled":          true,
		"daily_first_full_sync_enabled": true,
		"playback_overview_enabled":     false,
		"playback_progress_enabled":     false,
		"sync_cron":                     "0 * * * *",
		"sync_mode":                     EmbySyncModeIdle,
		"selected_libraries":            "[]",
		"path_mappings_json":            "[]",
		"proxy_options_json":            "",
		"custom_assets_json":            "",
	}).Error
}

func BatchDropTable() error {
	finishPosition := BeginSyncPositionMutation()
	defer finishPosition()
	var err, lastErr error
	for _, table := range AllTables {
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
	for _, table := range AllTables {
		tableName := GetTableName(table)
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
