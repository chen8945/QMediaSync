package migration

import (
	"errors"
	"fmt"

	"qmediasync/internal/models"

	"gorm.io/gorm"
)

func readMigrationRecord(conn *gorm.DB) (models.Migrator, error) {
	if conn == nil {
		return models.Migrator{}, errors.New("数据库连接为空")
	}
	if !conn.Migrator().HasTable("migrator") {
		return models.Migrator{}, errors.New("数据库版本表 migrator 缺失，无法确定迁移起点")
	}
	versionColumn := ""
	switch {
	case conn.Migrator().HasColumn("migrator", "schema_version"):
		versionColumn = "schema_version"
	case conn.Migrator().HasColumn("migrator", "version_code"):
		versionColumn = "version_code"
	default:
		return models.Migrator{}, errors.New("数据库版本表 migrator 缺少 schema_version 或 version_code 字段")
	}

	createdExpr := "0"
	if conn.Migrator().HasColumn("migrator", "created_at") {
		createdExpr = "COALESCE(created_at, 0)"
	}
	updatedExpr := "0"
	if conn.Migrator().HasColumn("migrator", "updated_at") {
		updatedExpr = "COALESCE(updated_at, 0)"
	}

	type migrationRow struct {
		ID            uint  `gorm:"column:id"`
		CreatedAt     int64 `gorm:"column:created_at"`
		UpdatedAt     int64 `gorm:"column:updated_at"`
		SchemaVersion int   `gorm:"column:schema_version"`
	}
	var records []migrationRow
	query := fmt.Sprintf(
		"SELECT id, %s AS created_at, %s AS updated_at, %s AS schema_version FROM migrator LIMIT 2",
		createdExpr, updatedExpr, versionColumn,
	)
	if err := conn.Raw(query).Scan(&records).Error; err != nil {
		return models.Migrator{}, fmt.Errorf("读取数据库版本记录失败：%w", err)
	}
	if len(records) != 1 {
		return models.Migrator{}, errors.New("数据库版本表 migrator 必须包含且仅包含一条版本记录")
	}
	record := models.Migrator{
		BaseModel: models.BaseModel{
			ID:        records[0].ID,
			CreatedAt: records[0].CreatedAt,
			UpdatedAt: records[0].UpdatedAt,
		},
		SchemaVersion: records[0].SchemaVersion,
	}
	if record.SchemaVersion < 1 {
		return models.Migrator{}, fmt.Errorf("数据库版本 %d 不在支持范围 1–%d 内", record.SchemaVersion, models.MaxVersionCode)
	}
	if record.SchemaVersion > models.MaxVersionCode {
		return models.Migrator{}, fmt.Errorf("当前数据库版本 v%d 高于当前程序支持的 v%d（不在支持范围 1–%d 内），请升级程序版本", record.SchemaVersion, models.MaxVersionCode, models.MaxVersionCode)
	}
	return record, nil
}

// RepairDatabase 在可信版本元数据存在时补齐结构、派生索引和主键序列。
// 结构修复仍保留历史行为：回填传输去重键，并取消重复的活跃传输任务。
func RepairDatabase(conn *gorm.DB) error {
	version, err := readMigrationRecord(conn)
	if err != nil {
		return err
	}
	if version.SchemaVersion != models.MaxVersionCode {
		return errors.New("请先启动当前版本程序完成数据库升级，再执行修复")
	}
	if err := batchCreateTable(conn, false); err != nil {
		return fmt.Errorf("补齐数据库结构失败：%w", err)
	}
	if conn.Dialector.Name() != "postgres" {
		return nil
	}
	for _, model := range models.AllTables {
		if err := conn.Transaction(func(tx *gorm.DB) error {
			return RepairSequencesTx(tx, []any{model})
		}); err != nil {
			return err
		}
	}
	return nil
}
