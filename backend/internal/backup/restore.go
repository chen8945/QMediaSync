package backup

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// Restore 从逻辑备份恢复数据库，保留本机备份历史，其余恢复表在同一事务内替换。
func Restore(filePath string) error {
	if err := beginTask("restore"); err != nil {
		return err
	}
	return runTask(func() error { return restore(filePath) })
}

type restoreTable struct {
	model    any
	schema   *schema.Schema
	readRows func(func(map[string]any) error) error
	rowCount int64
	// 旧包保留原版本，兼容补值只能按已验证的来源版本执行。
	sourceVersion int
}

type restorePlan struct {
	tables                  []restoreTable
	legacy                  bool
	needsMediaConfigRefresh bool
}

// 数据库错误可能含约束冲突的完整字段值；公开及服务日志只保留恢复位置。
type restoreDatabaseError struct {
	operation string
	cause     error
}

func (err *restoreDatabaseError) Error() string { return err.operation }
func (err *restoreDatabaseError) Unwrap() error { return err.cause }

func restoreDBError(operation string, cause error) error {
	return &restoreDatabaseError{operation: operation, cause: cause}
}

func restore(filePath string) (err error) {
	return restoreArchive(filePath, false)
}

func restoreArchive(filePath string, publishUpload bool) (err error) {
	backupDir := filepath.Join(helpers.ConfigDir, "backups")
	if err := helpers.EnsurePrivateDir(helpers.ConfigDir, "backups"); err != nil {
		return fmt.Errorf("创建恢复目录失败：%w", err)
	}
	tempDir, err := os.MkdirTemp(backupDir, "backup-restore-*")
	if err != nil {
		return fmt.Errorf("创建临时目录失败：%w", err)
	}
	defer os.RemoveAll(tempDir)
	if err := extractBackupArchive(filePath, tempDir); err != nil {
		return fmt.Errorf("解压文件失败：%w", err)
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return fmt.Errorf("读取临时目录失败：%w", err)
	}
	inputDir := tempDir
	if len(entries) == 1 && entries[0].IsDir() {
		inputDir = filepath.Join(tempDir, entries[0].Name())
	}
	SetRunningResult("restore", "校验备份文件和数据库版本", len(models.AllTables), 0, "")
	plan, err := prepareRestorePlan(inputDir, db.Db)
	if err != nil {
		return err
	}
	if publishUpload {
		// 解压结果已经通过完整预检；发布后的归档即使数据库恢复失败也保留。
		if _, err := publishUploadedBackup(filePath); err != nil {
			return err
		}
	}
	maintenance, err := beginRestoreMaintenance(context.Background())
	if err != nil {
		return err
	}
	outcome := "not_started"
	defer func() { err = errors.Join(err, maintenance.Finish(outcome == "committed", outcome == "uncertain")) }()
	if plan.needsMediaConfigRefresh {
		// 维护门禁已排空并发请求与后台任务，按最新实时库状态原子重算单侧媒体配置合并与依赖表键重写闭包。
		plan, err = prepareRestorePlan(inputDir, maintenance.Database())
		if err != nil {
			progressMu.Lock()
			restoreOutcome = outcome
			progressMu.Unlock()
			return err
		}
	}
	finishPosition := models.BeginSyncPositionMutation()
	defer finishPosition()
	// 即使驱动在提交或回滚本身 panic，也不能把未知结果误报成未修改数据库。
	outcome = "uncertain"
	progressMu.Lock()
	restoreOutcome = outcome
	progressMu.Unlock()
	outcome, err = executeRestorePlan(maintenance.Database(), plan)
	progressMu.Lock()
	restoreOutcome = outcome
	progressMu.Unlock()
	if err != nil {
		return err
	}
	SetRunningResult("restore", "数据库恢复事务已提交", len(plan.tables), len(plan.tables), "")
	helpers.AppLogger.Infof("完成恢复任务")
	return nil
}

func prepareRestorePlan(dir string, database *gorm.DB) (*restorePlan, error) {
	var manifest *logicalManifest
	_, err := os.Stat(filepath.Join(dir, logicalManifestFile))
	if err == nil {
		manifest, err = prepareLogicalBackup(dir, database)
		if err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	plan := &restorePlan{legacy: manifest == nil}
	sourceVersion := 0
	if manifest != nil {
		sourceVersion = manifest.SchemaVersion
		for _, table := range manifest.Tables {
			entry, err := newRestoreTable(database, table.Model)
			if err != nil {
				return nil, err
			}
			// prepareLogicalBackup 已校验全部归档内容；本机历史不参与后续 DDL、导入或序列重置。
			if entry.schema.Table == "backup_record" || entry.schema.Table == "backup_records" {
				continue
			}
			entry.rowCount = table.RowCount
			entry.readRows = func(consume func(map[string]any) error) error {
				return readLogicalRows(dir, table, consume)
			}
			plan.tables = append(plan.tables, entry)
		}
	} else {
		helpers.AppLogger.Warnf("正在恢复旧格式备份：旧包未保存的字段无法补回，缺少的业务表保持原状")
		hasMigratorFile, detectedVersion, isLegacyV75, err := detectLegacyArchiveVersion(dir)
		if err != nil {
			return nil, err
		}
		if hasMigratorFile {
			sourceVersion = detectedVersion
		} else {
			sourceVersion = models.MaxVersionCode
			isLegacyV75 = true
		}
		if isLegacyV75 {
			for _, model := range models.AllTables {
				if restoreRebuildsModel(model) {
					continue
				}
				entry, exists, err := prepareLegacyRestoreTable(dir, helpers.GetStructName(model), model, database, sourceVersion)
				if err != nil {
					return nil, err
				}
				if exists && entry.schema.Table != "backup_record" && entry.schema.Table != "backup_records" {
					plan.tables = append(plan.tables, entry)
				} else if !exists && entry.schema.Table == "migrator" {
					return nil, fmt.Errorf("%w：旧备份缺少 Migrator.json，无法确认数据库版本", ErrArchiveInvalid)
				}
			}
		} else {
			for _, legacyEntry := range legacyV74RestoreEntries() {
				entry, exists, err := prepareLegacyRestoreTable(dir, legacyEntry.modelName, legacyEntry.model, database, sourceVersion)
				if err != nil {
					return nil, err
				}
				if exists && entry.schema.Table != "backup_record" && entry.schema.Table != "backup_records" {
					plan.tables = append(plan.tables, entry)
					if entry.schema.Table == "migrator" {
						sourceVersion = entry.sourceVersion
					}
				} else if !exists && entry.schema.Table == "migrator" {
					return nil, fmt.Errorf("%w：旧备份缺少 Migrator.json，无法确认数据库版本", ErrArchiveInvalid)
				}
			}
		}
	}
	if len(plan.tables) == 0 {
		return nil, fmt.Errorf("%w：备份中没有可恢复的模型文件", ErrArchiveInvalid)
	}
	if sourceVersion < 68 {
		if err := adaptEmbySyncRestorePlan(database, plan); err != nil {
			return nil, err
		}
	}
	if sourceVersion < 69 {
		if err := adaptFnosProxyRestorePlan(database, plan); err != nil {
			return nil, err
		}
	}
	if sourceVersion < 70 {
		adaptPreloadRestorePlan(plan)
	}
	if sourceVersion < 71 {
		if err := adaptEmbyIdentityRestorePlan(plan); err != nil {
			return nil, err
		}
		if err := adaptMediaLibraryRestorePlan(database, plan); err != nil {
			return nil, err
		}
	}
	if sourceVersion < 72 {
		adaptSyncDurationRestorePlan(plan)
	}
	if sourceVersion < models.MaxVersionCode {
		if err := adaptV74ToV75RestorePlan(database, plan); err != nil {
			return nil, err
		}
	}
	adaptMediaServerProxyOptionsRestorePlan(plan)
	// 浏览器会话一律清空；派生索引只从恢复后的原始记录重建。
	for _, model := range models.AllTables {
		if restoreRebuildsModel(model) {
			entry, err := newRestoreTable(database, model)
			if err != nil {
				return nil, err
			}
			plan.tables = append(plan.tables, entry)
		}
	}
	if err := orderRestoreTables(plan); err != nil {
		return nil, err
	}
	if manifest == nil {
		if err := checkLegacyRestoreDependencies(database, plan); err != nil {
			return nil, err
		}
	}
	if err := checkRestoreLocalSecrets(plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func checkRestoreLocalSecrets(plan *restorePlan) error {
	for _, table := range plan.tables {
		if table.schema.Table != "users" || table.readRows == nil {
			continue
		}
		if err := table.readRows(func(row map[string]any) error {
			for _, name := range []string{"two_factor_secret", "two_factor_pending_secret"} {
				secret, ok := row[name].(string)
				if !ok || secret == "" {
					continue
				}
				if _, err := helpers.DecryptLocalSecretWithCurrentKey(secret); err != nil {
					// 不保留底层解密错误、密文或明文，避免日志泄露认证数据。
					return ErrRestoreKeyMismatch
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// executeRestorePlan 保留回滚结果，提交/回滚结果不确定时不能声称旧库完整。
func executeRestorePlan(database *gorm.DB, plan *restorePlan) (outcome string, err error) {
	outcome = "not_started"
	ctx := restoreContext(database)
	sessionDB := database.Session(&gorm.Session{
		Context: ctx,
		Logger:  logger.Default.LogMode(logger.Silent),
	})
	var sqlConn *sql.Conn
	usePgx := false
	beginDB := sessionDB
	if sessionDB.Dialector.Name() == "postgres" {
		if sqlDB, ok := unwrapSQLDB(sessionDB.Statement.ConnPool); ok {
			sqlConn, err = sqlDB.Conn(ctx)
			if err != nil {
				return outcome, restoreDBError("获取恢复数据库连接失败", err)
			}
			// 必须在 panic 回滚 defer 之前注册，确保先结束事务释放连接读锁，再归还 *sql.Conn。
			defer func() {
				_ = sqlConn.Close()
			}()
			if rawErr := runPgxOnRestoreConn(sqlConn, func(pgxConn *pgx.Conn) error {
				usePgx = pgxConn != nil
				return nil
			}); rawErr != nil {
				return outcome, restoreDBError("检查恢复数据库连接驱动失败", rawErr)
			}
			// 必须克隆独立 Statement，绝不能修改调用方 database.Statement.ConnPool。
			beginDB = sessionDB.Session(&gorm.Session{Context: ctx})
			beginDB.Statement.ConnPool = sqlConn
		}
	}
	tx := beginDB.Begin()
	if tx.Error != nil {
		return outcome, restoreDBError("开始恢复事务失败", tx.Error)
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			outcome = "uncertain"
			rollbackErr := tx.Rollback().Error
			if rollbackErr == nil {
				outcome = "rolled_back"
			}
			if sqlConn != nil {
				// 事务已结束并释放 closemu.RLock()，此时显式通知 database/sql 销毁异常连接。
				_ = sqlConn.Raw(func(any) error { return driver.ErrBadConn })
			}
			err = errors.New("恢复事务异常")
			if rollbackErr != nil {
				err = errors.Join(err, restoreDBError("回滚恢复事务失败", rollbackErr))
			}
		}
	}()
	if err := applyRestorePlan(tx, sqlConn, usePgx, plan); err != nil {
		rollbackErr := tx.Rollback().Error
		if sqlConn != nil && (errors.Is(err, driver.ErrBadConn) || rollbackErr != nil) {
			// 活动事务期间 runPgxOnRestoreConn 未将 ErrBadConn 传回 sqlConn.Raw 以避免死锁；
			// 事务回滚释放读锁后再销毁坏连接（若 Rollback 已关闭则安全返回 ErrConnDone）。
			_ = sqlConn.Raw(func(any) error { return driver.ErrBadConn })
		}
		if rollbackErr != nil {
			return "uncertain", errors.Join(err, restoreDBError("回滚恢复事务失败", rollbackErr))
		}
		return "rolled_back", err
	}
	if err := tx.Commit().Error; err != nil {
		models.InvalidateMediaLibraryDownloadEnabledCache()
		return "uncertain", restoreDBError("提交恢复事务失败", err)
	}
	models.InvalidateMediaLibraryDownloadEnabledCache()
	return "committed", nil
}

func restoreContext(database *gorm.DB) context.Context {
	if database != nil && database.Statement != nil && database.Statement.Context != nil {
		return database.Statement.Context
	}
	return context.Background()
}

const maxUnwrapSQLDBDepth = 16

func unwrapSQLDB(pool gorm.ConnPool) (*sql.DB, bool) {
	type connPoolUnwrapper interface {
		Unwrap() gorm.ConnPool
	}
	for depth := 0; depth <= maxUnwrapSQLDBDepth; depth++ {
		if pool == nil {
			return nil, false
		}
		if sqlDB, ok := pool.(*sql.DB); ok {
			return sqlDB, sqlDB != nil
		}
		// 先于 gorm.GetDBConnector 解包 *gorm.PreparedStmtDB，避免 typed-nil 触发其 GetDBConn 空指针解引用，
		// 同时支持 PreparedStmtDB 内层嵌套自定义 Unwrap() 包装。
		if prepared, ok := pool.(*gorm.PreparedStmtDB); ok {
			if prepared == nil {
				return nil, false
			}
			pool = prepared.ConnPool
			continue
		}
		if connector, ok := pool.(gorm.GetDBConnector); ok {
			if sqlDB, err := connector.GetDBConn(); err == nil && sqlDB != nil {
				return sqlDB, true
			}
		}
		if unwrapper, ok := pool.(connPoolUnwrapper); ok {
			pool = unwrapper.Unwrap()
			continue
		}
		return nil, false
	}
	return nil, false
}

func unwrapPgxConn(driverConn any) (*pgx.Conn, bool) {
	unwrapped := db.UnwrapDriverConn(driverConn)
	stdlibConn, ok := unwrapped.(*stdlib.Conn)
	if !ok || stdlibConn == nil {
		return nil, false
	}
	pgxConn := stdlibConn.Conn()
	return pgxConn, pgxConn != nil
}

// runPgxOnRestoreConn 在受控的 sqlConn.Raw 回调内解包 *pgx.Conn 并执行 fn。
// 活动事务持有 sql.Conn 内部读锁 closemu.RLock()；若 Raw 回调返回 driver.ErrBadConn
// 或让 panic 穿过 Raw 的 defer，database/sql 会尝试获取写锁 closemu.Lock() 销毁连接导致自死锁。
// 因此回调内必须捕获 panic 与业务错误并始终向 sqlConn.Raw 返回 nil，待 Raw 释放读锁退出后
// 再重新 panic 或返回错误，由外层先执行 tx.Rollback()，再由 sqlConn.Close() 回收坏连接。
func runPgxOnRestoreConn(sqlConn *sql.Conn, fn func(*pgx.Conn) error) (err error) {
	if sqlConn == nil {
		return errors.New("恢复数据库连接为空")
	}
	if fn == nil {
		return nil
	}
	var (
		fnErr    error
		panicVal any
		panicked bool
	)
	rawErr := sqlConn.Raw(func(driverConn any) error {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
				panicVal = r
			}
		}()
		pgxConn, _ := unwrapPgxConn(driverConn)
		fnErr = fn(pgxConn)
		return nil
	})
	if panicked {
		panic(panicVal)
	}
	if rawErr != nil {
		return rawErr
	}
	return fnErr
}

func restoreRebuildsModel(model any) bool {
	switch model.(type) {
	case models.DirectoryOperation, *models.DirectoryOperation, models.UserSession, *models.UserSession,
		models.EmbyObservedEvidenceIndex, *models.EmbyObservedEvidenceIndex,
		models.EmbyItemMembership, *models.EmbyItemMembership:
		return true
	default:
		return false
	}
}

func newRestoreTable(database *gorm.DB, model any) (restoreTable, error) {
	statement := &gorm.Statement{DB: database}
	if err := statement.Parse(model); err != nil {
		return restoreTable{}, fmt.Errorf("解析恢复模型失败：%w", err)
	}
	return restoreTable{model: model, schema: statement.Schema}, nil
}

// orderRestoreTables 按模型声明的外键依赖排序，不另维护一份表名清单。
func orderRestoreTables(plan *restorePlan) error {
	byName := make(map[string]restoreTable, len(plan.tables))
	for _, table := range plan.tables {
		if _, exists := byName[table.schema.Table]; exists {
			return fmt.Errorf("恢复表重复：%s", table.schema.Table)
		}
		byName[table.schema.Table] = table
	}
	visited := make(map[string]bool)
	visiting := make(map[string]bool)
	ordered := make([]restoreTable, 0, len(plan.tables))
	var visit func(restoreTable) error
	visit = func(table restoreTable) error {
		name := table.schema.Table
		if visited[name] {
			return nil
		}
		if visiting[name] {
			return fmt.Errorf("恢复模型存在循环外键依赖：%s", name)
		}
		visiting[name] = true
		for _, relation := range table.schema.Relationships.Relations {
			constraint := relation.ParseConstraint()
			if constraint == nil || constraint.Schema.Table != name || constraint.ReferenceSchema.Table == name {
				continue
			}
			if dependency, exists := byName[constraint.ReferenceSchema.Table]; exists {
				if err := visit(dependency); err != nil {
					return err
				}
			}
		}
		visiting[name], visited[name] = false, true
		ordered = append(ordered, table)
		return nil
	}
	for _, table := range plan.tables {
		if err := visit(table); err != nil {
			return err
		}
	}
	plan.tables = ordered
	return nil
}

// 旧包缺少无关表时保留目标数据；不允许删除父表时悄悄移除保留表的外键。
func checkLegacyRestoreDependencies(database *gorm.DB, plan *restorePlan) error {
	replaced := make(map[string]bool, len(plan.tables))
	for _, table := range plan.tables {
		replaced[table.schema.Table] = true
	}
	for _, model := range models.AllTables {
		table, err := newRestoreTable(database, model)
		if err != nil {
			return err
		}
		if replaced[table.schema.Table] || !database.Migrator().HasTable(model) {
			continue
		}
		if table.schema.Table == "sync_root_evidences" {
			// 根链没有外键，但必须与同一份账号、同步目录及根下账本一起恢复。
			for _, dependency := range []string{"accounts", "sync_paths", "sync_files"} {
				if replaced[dependency] {
					return fmt.Errorf("%w：旧备份缺少关联表 %s，不能单独替换其引用的 %s", ErrArchiveUnsupported, table.schema.Table, dependency)
				}
			}
		}
		if table.schema.Table == "strm_webhook_requests" {
			// Webhook 幂等键与回执映射无外键，但引用任务、同步目录、目录监控规则与账号 ID。
			for _, dependency := range []string{"strm_generation_tasks", "sync_paths", "directory_upload_rules", "accounts"} {
				if replaced[dependency] {
					return fmt.Errorf("%w：旧备份缺少关联表 %s，不能单独替换其引用的 %s", ErrArchiveUnsupported, table.schema.Table, dependency)
				}
			}
		}
		for _, relation := range table.schema.Relationships.Relations {
			constraint := relation.ParseConstraint()
			if constraint != nil && constraint.Schema.Table == table.schema.Table && replaced[constraint.ReferenceSchema.Table] {
				return fmt.Errorf("%w：旧备份缺少关联表 %s，不能单独替换其引用的 %s", ErrArchiveUnsupported, table.schema.Table, constraint.ReferenceSchema.Table)
			}
		}
	}
	return nil
}

func applyRestorePlan(tx *gorm.DB, sqlConn *sql.Conn, usePgx bool, plan *restorePlan) error {
	if tx.Dialector.Name() == "postgres" && usePgx {
		// 单事务原子恢复内局部关闭同步提交等待，仅作用于当前事务，失败全滚且不影响全局设置。
		if err := tx.Exec("SET LOCAL synchronous_commit = off").Error; err != nil {
			return restoreDBError("设置恢复事务同步提交模式失败", err)
		}
	}
	if plan.legacy {
		if err := checkLegacyRestoreDependencies(tx, plan); err != nil {
			return err
		}
	}
	allModels := make([]any, 0, len(plan.tables))
	for _, table := range plan.tables {
		allModels = append(allModels, table.model)
	}
	// 先删完旧表，再一次建齐结构，避免随后删除父表时级联移除新外键。
	for i := len(plan.tables) - 1; i >= 0; i-- {
		if err := tx.Migrator().DropTable(plan.tables[i].model); err != nil {
			return restoreDBError(fmt.Sprintf("删除表 %s 失败", plan.tables[i].schema.Table), err)
		}
	}
	// 清理目标库中可能残留的 pre-v75 旧表名；无条件保留 backup_records，仅在 backup_records 已存在时才删除旧 backup_record。
	for _, legacyTable := range legacyV74DropTableNames {
		if tx.Migrator().HasTable(legacyTable) {
			if err := tx.Migrator().DropTable(legacyTable); err != nil {
				return restoreDBError(fmt.Sprintf("删除旧表 %s 失败", legacyTable), err)
			}
		}
	}
	if tx.Migrator().HasTable("backup_records") && tx.Migrator().HasTable("backup_record") {
		if err := tx.Migrator().DropTable("backup_record"); err != nil {
			return restoreDBError("删除旧表 backup_record 失败", err)
		}
	}
	if err := migration.CreateRestoreSchema(tx, allModels); err != nil {
		return restoreDBError("创建恢复表结构失败", err)
	}
	if usePgx && sqlConn != nil {
		ctx := restoreContext(tx)
		// 重建表后清理当前恢复连接上的 pgx 语句与描述缓存，避免 CopyFrom 命中旧表 OID 描述。
		if err := runPgxOnRestoreConn(sqlConn, func(pgxConn *pgx.Conn) error {
			if pgxConn == nil {
				usePgx = false
				return nil
			}
			return pgxConn.DeallocateAll(ctx)
		}); err != nil {
			return restoreDBError("清理恢复连接语句缓存失败", err)
		}
	}
	for i, table := range plan.tables {
		if table.readRows == nil {
			continue
		}
		var imported int64
		var err error
		if usePgx && sqlConn != nil {
			imported, err = importRestoreTableWithPgxCopy(tx, sqlConn, table)
		} else {
			imported, err = importRestoreTableInBatches(tx, table)
		}
		if err != nil {
			return err
		}
		if imported != table.rowCount {
			return fmt.Errorf("表 %s 导入行数不符", table.schema.Table)
		}
		SetRunningResult("restore", fmt.Sprintf("已校验导入 %s：%d 条，等待事务提交", table.schema.Table, imported), len(plan.tables), i+1, "")
	}
	// 即使旧格式未包含会话文件、或测试/扩展表清单未列出会话，也撤销目标浏览器会话。
	if tx.Migrator().HasTable(&models.UserSession{}) {
		if err := tx.Where("1 = 1").Delete(&models.UserSession{}).Error; err != nil {
			return restoreDBError("清空浏览器会话失败", err)
		}
	}
	if err := migration.EnsureRestoreIndexes(tx, allModels); err != nil {
		return restoreDBError("重建恢复索引失败", err)
	}
	for _, table := range plan.tables {
		switch table.model.(type) {
		case models.EmbyObservedEvidenceIndex, *models.EmbyObservedEvidenceIndex:
			if err := models.RebuildEmbyObservedEvidenceIndex(tx); err != nil {
				return restoreDBError("重建媒体观察索引失败", err)
			}
		case models.EmbyItemMembership, *models.EmbyItemMembership:
			if err := models.RebuildEmbyItemMembership(tx); err != nil {
				return restoreDBError("重建媒体成员索引失败", err)
			}
		}
	}
	if err := migration.RepairSequencesTx(tx, allModels); err != nil {
		return restoreDBError("重置恢复主键序列失败", err)
	}
	if tx.Dialector.Name() == "sqlite" {
		// SQLite 连接可能未开启即时外键检查，提交前仍必须验证恢复的引用完整性。
		statement := &gorm.Statement{DB: tx}
		for _, table := range plan.tables {
			var violations []struct{ Table string }
			if err := tx.Raw("PRAGMA foreign_key_check(" + statement.Quote(table.schema.Table) + ")").Scan(&violations).Error; err != nil {
				return restoreDBError(fmt.Sprintf("检查表 %s 的外键失败", table.schema.Table), err)
			}
			if len(violations) != 0 {
				return fmt.Errorf("恢复表 %s 存在缺失的外键引用", table.schema.Table)
			}
		}
	}
	return nil
}

func prepareLegacyRestoreTable(dir, modelName string, model any, database *gorm.DB, sourceVersion int) (restoreTable, bool, error) {
	table, err := newRestoreTable(database, model)
	if err != nil {
		return table, false, err
	}
	logical, err := describeLogicalTable(database, model)
	if err != nil {
		return table, false, err
	}
	table.sourceVersion = sourceVersion
	if sourceVersion > 0 && sourceVersion < 71 && logical.Name == "emby_media_sync_files" {
		for i := range logical.Columns {
			if logical.Columns[i].Name == "emby_item_id" {
				logical.Columns[i] = legacyEmbyIdentityColumn()
			}
		}
	}
	path := filepath.Join(dir, modelName+".json")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return table, false, nil
		}
		return table, false, fmt.Errorf("读取 %s 备份失败：%w", modelName, err)
	}
	table.readRows = func(consume func(map[string]any) error) error {
		return readLegacyRows(path, table, func(row map[string]any) error {
			if table.schema.Table == "migrator" {
				if version, ok := row["schema_version"].(int64); ok {
					table.sourceVersion = int(version)
					if version != int64(models.MaxVersionCode) {
						return fmt.Errorf("%w：旧备份数据库版本不兼容，需先使用对应版本程序升级后重新备份", ErrArchiveUnsupported)
					}
				} else {
					version, _ := row["version_code"].(int64)
					table.sourceVersion = int(version)
					if err := adaptLegacyVersion(row); err != nil {
						return err
					}
				}
			}
			return consume(row)
		})
	}
	if err := table.readRows(func(row map[string]any) error {
		if err := validateLogicalTargetRow(database, logical, row); err != nil {
			return fmt.Errorf("%w：旧备份表 %s 第 %d 行：%w", ErrArchiveInvalid, table.schema.Table, table.rowCount+1, err)
		}
		table.rowCount++
		return nil
	}); err != nil {
		return table, false, err
	}
	if table.schema.Table == "migrator" && table.rowCount != 1 {
		return table, false, fmt.Errorf("%w：旧备份版本记录必须有且仅有一条", ErrArchiveInvalid)
	}
	return table, true, nil
}

func adaptLegacyVersion(row map[string]any) error {
	version, ok := row["version_code"].(int64)
	// 旧版结构差异在计划中按来源版本转换，最终由 adaptV74ToV75RestorePlan 推进为 schema_version = 75。
	if ok && version >= 66 && version < int64(models.MaxVersionCode) {
		return nil
	}
	return fmt.Errorf("%w：旧备份数据库版本不兼容，需先使用对应版本程序升级后重新备份", ErrArchiveUnsupported)
}

// detectLegacyArchiveVersion 探测 v1 无清单 JSON 归档的 Migrator.json 是 v75 还是 v66–v74。
func detectLegacyArchiveVersion(dir string) (exists bool, version int, isV75 bool, err error) {
	path := filepath.Join(dir, "Migrator.json")
	if _, statErr := os.Stat(path); statErr != nil {
		if os.IsNotExist(statErr) {
			return false, 0, false, nil
		}
		return false, 0, false, fmt.Errorf("读取 Migrator 备份失败：%w", statErr)
	}
	file, err := os.Open(path)
	if err != nil {
		return false, 0, false, fmt.Errorf("打开 migrator 备份失败：%w", err)
	}
	defer file.Close()

	var firstRow map[string]json.RawMessage
	rowCount := 0
	if err := readBackupRows(file, maxBackupRowSize, func(line json.RawMessage) error {
		rowCount++
		if rowCount > 1 {
			return fmt.Errorf("%w：旧备份版本记录必须有且仅有一条", ErrArchiveInvalid)
		}
		if err := validateJSONUnicode(line); err != nil {
			return fmt.Errorf("%w：migrator 第 %d 行：%w", ErrArchiveInvalid, rowCount, err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(line, &raw); err != nil || raw == nil {
			return fmt.Errorf("%w：migrator 第 %d 行：记录必须是有效 JSON 对象", ErrArchiveInvalid, rowCount)
		}
		firstRow = raw
		return nil
	}); err != nil {
		return false, 0, false, err
	}
	if rowCount != 1 {
		return false, 0, false, fmt.Errorf("%w：旧备份版本记录必须有且仅有一条", ErrArchiveInvalid)
	}
	raw := firstRow
	findRaw := func(names ...string) (json.RawMessage, bool) {
		for _, target := range names {
			if val, ok := raw[target]; ok {
				return val, true
			}
		}
		for key, val := range raw {
			for _, target := range names {
				if strings.EqualFold(key, target) {
					return val, true
				}
			}
		}
		return nil, false
	}

	if encoded, ok := findRaw("schema_version", "SchemaVersion"); ok {
		decoded, err := decodeLogicalValue(logicalColumn{Name: "schema_version", Type: "integer", Bits: 64}, encoded)
		if err != nil {
			return false, 0, false, fmt.Errorf("%w：migrator 第 1 行：列 schema_version：%w", ErrArchiveInvalid, err)
		}
		v, _ := decoded.(int64)
		if v == int64(models.MaxVersionCode) {
			return true, models.MaxVersionCode, true, nil
		}
		return false, 0, false, fmt.Errorf("%w：旧备份数据库版本不兼容，需先使用对应版本程序升级后重新备份", ErrArchiveUnsupported)
	}
	if encoded, ok := findRaw("version_code", "VersionCode"); ok {
		decoded, err := decodeLogicalValue(logicalColumn{Name: "version_code", Type: "integer", Bits: 64}, encoded)
		if err != nil {
			return false, 0, false, fmt.Errorf("%w：migrator 第 1 行：列 version_code：%w", ErrArchiveInvalid, err)
		}
		v, _ := decoded.(int64)
		if v >= 66 && v < int64(models.MaxVersionCode) {
			return true, int(v), false, nil
		}
		return false, 0, false, fmt.Errorf("%w：旧备份数据库版本不兼容，需先使用对应版本程序升级后重新备份", ErrArchiveUnsupported)
	}
	return false, 0, false, fmt.Errorf("%w：旧备份数据库版本不兼容，需先使用对应版本程序升级后重新备份", ErrArchiveUnsupported)
}

const restoreCopyBatchSize = 4096

func importRestoreTableWithPgxCopy(tx *gorm.DB, sqlConn *sql.Conn, table restoreTable) (int64, error) {
	cols := table.schema.DBNames
	if len(cols) == 0 {
		return 0, fmt.Errorf("恢复表 %s 没有持久化列", table.schema.Table)
	}
	ctx := restoreContext(tx)
	initCap := restoreCopyBatchSize
	if table.rowCount > 0 && table.rowCount < int64(initCap) {
		initCap = int(table.rowCount)
	}
	rows := make([][]any, 0, initCap)
	var imported int64
	callbackChecked := false
	flushCopy := func() error {
		if len(rows) == 0 {
			return nil
		}
		startRow := imported + 1
		if !callbackChecked {
			callbackChecked = true
			// 仅执行一次零 SQL 的 DryRun Create 回调，兼容测试或插件注册的表级 Create 钩子。
			if err := tx.Session(&gorm.Session{DryRun: true, SkipHooks: true, SkipDefaultTransaction: true}).
				Table(table.schema.Table).Create(map[string]any{cols[0]: nil}).Error; err != nil {
				return restoreWriteBatchError(table.schema.Table, startRow, len(rows), err)
			}
		}
		var copied int64
		err := runPgxOnRestoreConn(sqlConn, func(pgxConn *pgx.Conn) error {
			if pgxConn == nil {
				return errors.New("底层连接不支持 pgx CopyFrom")
			}
			var copyErr error
			copied, copyErr = pgxConn.CopyFrom(ctx, pgx.Identifier{table.schema.Table}, cols, pgx.CopyFromRows(rows))
			return copyErr
		})
		if err != nil {
			return restoreWriteBatchError(table.schema.Table, startRow, len(rows), err)
		}
		if copied != int64(len(rows)) {
			return fmt.Errorf("表 %s 导入行数不符：期望 %d，实际 %d", table.schema.Table, len(rows), copied)
		}
		imported += copied
		rows = rows[:0]
		return nil
	}
	if err := table.readRows(func(row map[string]any) error {
		rows = append(rows, normalizeRestoreCopyRow(table.schema, row))
		if len(rows) >= restoreCopyBatchSize {
			return flushCopy()
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if err := flushCopy(); err != nil {
		return 0, err
	}
	return imported, nil
}

func importRestoreTableInBatches(tx *gorm.DB, table restoreTable) (int64, error) {
	batchSize := restoreFallbackInsertBatchSize(tx.Dialector.Name(), len(table.schema.DBNames))
	batch := make([]map[string]any, 0, batchSize)
	var imported int64
	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		startRow := imported + 1
		// map 批量写入只使用显式完整列集合，不执行模型 hooks、默认值或自动时间赋值。
		if err := tx.Session(&gorm.Session{SkipHooks: true, SkipDefaultTransaction: true}).
			Table(table.schema.Table).CreateInBatches(batch, batchSize).Error; err != nil {
			return restoreWriteBatchError(table.schema.Table, startRow, len(batch), err)
		}
		imported += int64(len(batch))
		batch = batch[:0]
		return nil
	}
	if err := table.readRows(func(row map[string]any) error {
		batch = append(batch, normalizeRestoreRow(table.schema, row))
		if len(batch) >= batchSize {
			return flushBatch()
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if err := flushBatch(); err != nil {
		return 0, err
	}
	return imported, nil
}

func restoreWriteBatchError(tableName string, startRow int64, batchLen int, cause error) error {
	if batchLen == 1 {
		return restoreDBError(fmt.Sprintf("%s 第 %d 行写入失败", tableName, startRow), cause)
	}
	return restoreDBError(fmt.Sprintf("%s 第 %d 行起共 %d 行写入失败", tableName, startRow, batchLen), cause)
}

// restoreInsertBatchSize 按目标数据库绑定参数上限动态计算批量写入大小，避免宽表触发参数溢出。
func restoreInsertBatchSize(dialectorName string, colCount int) int {
	const maxBatchSize = 500
	maxParams := 999
	if dialectorName == "postgres" {
		maxParams = 60000
	}
	if colCount <= 0 {
		colCount = 1
	}
	return max(1, min(maxBatchSize, maxParams/colCount))
}

// restoreFallbackInsertBatchSize 为无法穿透到原生 pgx.Conn 的 PostgreSQL 回退路径提供更大的批大小；
// SQLite 继续沿用 restoreInsertBatchSize 限制。
func restoreFallbackInsertBatchSize(dialectorName string, colCount int) int {
	if dialectorName != "postgres" {
		return restoreInsertBatchSize(dialectorName, colCount)
	}
	const maxPostgresFallbackBatchSize = 2000
	const maxPostgresParams = 60000
	if colCount <= 0 {
		colCount = 1
	}
	return max(1, min(maxPostgresFallbackBatchSize, maxPostgresParams/colCount))
}

// normalizeRestoreCopyRow 按目标模型 DBNames 顺序构造 CopyFrom 行切片，语义与 normalizeRestoreRow 完全等价。
func normalizeRestoreCopyRow(targetSchema *schema.Schema, row map[string]any) []any {
	values := make([]any, len(targetSchema.DBNames))
	for i, col := range targetSchema.DBNames {
		if val, exists := row[col]; exists {
			values[i] = val
			continue
		}
		values[i] = defaultZeroValueForRestoreField(targetSchema.FieldsByDBName[col])
	}
	return values
}

// normalizeRestoreRow 确保同批所有 map[string]any 拥有与目标模型完全一致的列键集合，
// 防止 GORM CreateInBatches 因行键不一致而丢列或报错，同时完整保留显式 SQL NULL。
func normalizeRestoreRow(targetSchema *schema.Schema, row map[string]any) map[string]any {
	normalized := make(map[string]any, len(targetSchema.DBNames))
	for _, col := range targetSchema.DBNames {
		if val, exists := row[col]; exists {
			normalized[col] = val
			continue
		}
		field := targetSchema.FieldsByDBName[col]
		normalized[col] = defaultZeroValueForRestoreField(field)
	}
	return normalized
}

func defaultZeroValueForRestoreField(field *schema.Field) any {
	if field == nil {
		return nil
	}
	if field.FieldType != nil && field.FieldType.Kind() == reflect.Pointer {
		return nil
	}
	switch field.GORMDataType {
	case schema.Int, schema.Uint:
		return int64(0)
	case schema.Float:
		return float64(0)
	case schema.Bool:
		return false
	case schema.String:
		return ""
	case schema.Bytes:
		return []byte{}
	case schema.Time:
		return time.Time{}
	default:
		return nil
	}
}

func readLegacyRows(path string, table restoreTable, consume func(map[string]any) error) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开 %s 备份失败：%w", table.schema.Table, err)
	}
	defer file.Close()
	lineNumber := 0
	return readBackupRows(file, maxBackupRowSize, func(raw json.RawMessage) error {
		lineNumber++
		row, err := decodeLegacyRow(raw, table)
		if err != nil {
			return fmt.Errorf("%w：%s 第 %d 行：%w", ErrArchiveInvalid, table.schema.Table, lineNumber, err)
		}
		return consume(row)
	})
}

func decodeLegacyRow(line []byte, table restoreTable) (map[string]any, error) {
	if err := validateJSONUnicode(line); err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, fmt.Errorf("解析 JSON 失败：%w", err)
	}
	if raw == nil {
		return nil, fmt.Errorf("记录必须是 JSON 对象")
	}
	item := reflect.New(table.schema.ModelType)
	legacyIdentity := table.schema.Table == "emby_media_sync_files" && table.sourceVersion > 0 && table.sourceVersion < 71
	modelLine := line
	if legacyIdentity {
		// 先按旧整数契约解码；当前模型只用于其他字段，不让 string 提前拒绝旧行。
		modelRaw := make(map[string]json.RawMessage, len(raw))
		for name, value := range raw {
			if strings.EqualFold(name, "emby_item_id") || strings.EqualFold(name, "EmbyItemId") {
				decoded, err := decodeLogicalValue(legacyEmbyIdentityColumn(), value)
				if err != nil {
					return nil, err
				}
				if decoded != nil {
					value, _ = json.Marshal(strconv.FormatInt(decoded.(int64), 10))
				}
			}
			modelRaw[name] = value
		}
		var err error
		modelLine, err = json.Marshal(modelRaw)
		if err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal(modelLine, item.Interface()); err != nil {
		return nil, fmt.Errorf("解析旧格式记录失败：%w", err)
	}
	row := make(map[string]any, len(table.schema.DBNames))
	for _, field := range table.schema.Fields {
		if field.DBName == "" {
			continue
		}
		value, _ := field.ValueOf(context.Background(), item)
		if field.Serializer != nil {
			// ValueOf 对 serializer 字段返回 driver.Valuer 包装器，旧 JSON 需要实际模型值。
			value = field.ReflectValueOf(context.Background(), item).Interface()
		}
		encoded, exists := findLegacyFieldValue(raw, field)
		if exists {
			if bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
				value = nil
			} else {
				fieldType := field.FieldType
				if legacyIdentity && field.DBName == "emby_item_id" {
					fieldType = reflect.TypeFor[uint]()
				}
				typed := reflect.New(fieldType)
				if err := json.Unmarshal(encoded, typed.Interface()); err != nil {
					return nil, fmt.Errorf("列 %s 类型不兼容：%w", field.DBName, err)
				}
				value = typed.Elem().Interface()
			}
		} else if table.schema.Table == "users" && field.DBName == "singleton_key" {
			// 旧包未导出单例键，原 BeforeCreate 的固定值是旧格式唯一的兼容补值。
			value = uint8(1)
		} else if table.schema.Table == "scrape_paths" && field.DBName == "enable_cron" {
			// 旧包缺失 enable_cron 字段时保留 nil，避免零值 false 遮蔽 cron_enabled 回退。
			value = nil
		}
		column, err := describeLogicalColumn(field)
		if err != nil {
			return nil, fmt.Errorf("列 %s 类型不兼容：%w", field.DBName, err)
		}
		if legacyIdentity && field.DBName == "emby_item_id" {
			column = legacyEmbyIdentityColumn()
			if !exists {
				value = uint(0)
			}
		}
		if field.Serializer != nil {
			if _, ok := field.Serializer.(schema.JSONSerializer); !ok {
				return nil, fmt.Errorf("列 %s 的旧格式序列化方式尚未定义适配", field.DBName)
			}
			if value != nil {
				// 旧备份是模型 JSON 对象；先转回 JSON serializer 的数据库文本，NULL 仍是 NULL。
				value, err = field.Serializer.Value(context.Background(), field, item, value)
				if err != nil {
					return nil, fmt.Errorf("列 %s 的旧格式 JSON 序列化失败：%w", field.DBName, err)
				}
			}
		}
		if column.Type == "timestamp" && value != nil {
			indirect := reflect.ValueOf(value)
			for indirect.Kind() == reflect.Pointer && !indirect.IsNil() {
				indirect = indirect.Elem()
			}
			if timestamp, ok := indirect.Interface().(time.Time); ok {
				value = timestamp.UTC().Round(time.Microsecond)
			}
		}
		encodedValue, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("列 %s 无法转换：%w", field.DBName, err)
		}
		value, err = decodeLogicalValue(column, encodedValue)
		if err != nil {
			return nil, fmt.Errorf("列 %s 无法转换：%w", field.DBName, err)
		}
		row[field.DBName] = value
	}
	if table.schema.Table == "users" && row["two_factor_enabled"] == true {
		if secret, ok := row["two_factor_secret"].(string); !ok || secret == "" {
			return nil, fmt.Errorf("旧备份缺少已启用两步验证的密钥，请在源实例升级后重新备份")
		}
	}
	if table.schema.Table == "api_keys" && row["key_hash"] == "" {
		return nil, fmt.Errorf("旧备份缺少 API Key 认证字段，请在源实例升级后重新备份")
	}
	return row, nil
}

// findLegacyFieldValue 按数据库列名、JSON 字段名及字段原名查找旧格式记录列值，
// 即使当前模型字段标记了 json:"-"，也能兼容恢复旧包已导出的字段。
func findLegacyFieldValue(raw map[string]json.RawMessage, field *schema.Field) (json.RawMessage, bool) {
	if encoded, exists := raw[field.DBName]; exists {
		return encoded, true
	}
	jsonName := strings.Split(field.StructField.Tag.Get("json"), ",")[0]
	if jsonName != "" && jsonName != "-" {
		if encoded, exists := raw[jsonName]; exists {
			return encoded, true
		}
		for name, candidate := range raw {
			if strings.EqualFold(name, jsonName) {
				return candidate, true
			}
		}
	}
	for name, candidate := range raw {
		if strings.EqualFold(name, field.DBName) {
			return candidate, true
		}
	}
	if encoded, exists := raw[field.Name]; exists {
		return encoded, true
	}
	for name, candidate := range raw {
		if strings.EqualFold(name, field.Name) {
			return candidate, true
		}
	}
	return nil, false
}
