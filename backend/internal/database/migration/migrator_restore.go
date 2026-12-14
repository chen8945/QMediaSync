package migration

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"qmediasync/internal/db/database"
	"qmediasync/internal/models"

	"gorm.io/gorm"
)

// CreateRestoreSchema 在恢复事务中建齐所选模型及关系约束，不修补或转换业务记录。
func CreateRestoreSchema(tx *gorm.DB, tables []any) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if len(tables) == 0 {
		return nil
	}
	return tx.AutoMigrate(tables...)
}

// EnsureRestoreIndexes 仅创建恢复表所需的显式索引，重复活跃任务应导致恢复失败。
func EnsureRestoreIndexes(tx *gorm.DB, tables []any) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	for _, table := range tables {
		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(table); err != nil {
			return fmt.Errorf("读取恢复模型结构失败：%w", err)
		}
		var err error
		switch stmt.Schema.Table {
		case "accounts":
			err = createAccountIdentityUniqueIndexes(tx)
		case "media_server_configs":
			err = createMediaServerConfigTypeUniqueIndex(tx)
		case "notification_rules":
			err = createNotificationRuleUniqueIndex(tx)
		case "download_tasks":
			err = createActiveDownloadTaskUniqueIndex(tx)
		case "upload_tasks":
			err = createActiveUploadTaskUniqueIndex(tx)
			if err == nil {
				err = EnsureUploadTaskPendingSourceCleanupIndex(tx)
			}
		case "directory_upload_processed_files":
			err = EnsureDirectoryUploadProcessedTaskRuleIndex(tx)
		case "sync_files":
			err = EnsureSyncFileLookupIndexes(tx)
			if err == nil {
				err = EnsureEmbySyncFileLookupIndexes(tx)
			}
		case "media_server_items":
			err = EnsureEmbyMediaLookupIndexes(tx)
		case "strm_generation_tasks":
			err = EnsureStrmGenerationQueueIndex(tx)
			if err == nil {
				err = EnsureStrmGenerationActivePathIndex(tx)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func createAccountIdentityUniqueIndexes(tx *gorm.DB) error {
	if err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ` + models.AccountNameUniqueIndexName + `
		ON accounts (name)
		WHERE name <> ''`).Error; err != nil {
		return fmt.Errorf("创建账号名称唯一索引失败：%w", err)
	}
	if err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ` + models.AccountUserIDUniqueIndexName + `
		ON accounts (provider_user_id)
		WHERE provider_user_id <> ''`).Error; err != nil {
		return fmt.Errorf("创建账号用户 ID 唯一索引失败：%w", err)
	}
	return nil
}

func createMediaServerConfigTypeUniqueIndex(tx *gorm.DB) error {
	if err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_media_server_configs_type
		ON media_server_configs (media_server_type)`).Error; err != nil {
		return fmt.Errorf("创建媒体服务器配置类型唯一索引失败：%w", err)
	}
	return nil
}

func createNotificationRuleUniqueIndex(tx *gorm.DB) error {
	if err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_notification_rules_channel_event
		ON notification_rules (channel_id, event_type)`).Error; err != nil {
		return fmt.Errorf("创建通知规则联合唯一索引失败：%w", err)
	}
	return nil
}

func createActiveDownloadTaskUniqueIndex(tx *gorm.DB) error {
	if err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ` + models.ActiveDownloadTaskUniqueIndexName + `
		ON download_tasks (source, source_type, account_id, dedup_scope_hash, dedup_locator_hash)
		WHERE dedup_scope_hash IS NOT NULL AND dedup_scope_hash <> ''
			AND dedup_locator_hash IS NOT NULL AND dedup_locator_hash <> ''
			AND status IN (0, 1)`).Error; err != nil {
		return fmt.Errorf("创建活跃下载任务唯一索引失败：%w", err)
	}
	return nil
}

func createActiveUploadTaskUniqueIndex(tx *gorm.DB) error {
	if err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ` + models.ActiveUploadTaskUniqueIndexName + `
		ON upload_tasks (source, source_type, account_id, (` + models.UploadTaskTargetSQL + `))
		WHERE ` + models.ActiveUploadTaskPredicateSQL).Error; err != nil {
		return fmt.Errorf("创建活跃上传任务唯一索引失败：%w", err)
	}
	return nil
}

type postgresSequenceTarget struct {
	tableName  string
	columnName string
}

// RepairSequencesTx 在调用方事务中修复所选模型的自增主键，失败由调用方整体回滚。
// PostgreSQL 将全部目标表合并为单条 DO $$ ... $$ 语句，避免逐表多轮网络往返。
func RepairSequencesTx(tx *gorm.DB, tables []any) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	targets := make([]postgresSequenceTarget, 0, len(tables))
	seen := make(map[postgresSequenceTarget]struct{}, len(tables))
	for _, table := range tables {
		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(table); err != nil {
			return fmt.Errorf("读取恢复模型结构失败：%w", err)
		}
		for _, field := range stmt.Schema.PrimaryFields {
			if !field.AutoIncrement {
				continue
			}
			target := postgresSequenceTarget{
				tableName:  stmt.Schema.Table,
				columnName: field.DBName,
			}
			if _, exists := seen[target]; exists {
				continue
			}
			seen[target] = struct{}{}
			targets = append(targets, target)
		}
	}
	return resetPostgresSequencesTx(tx, targets)
}

// ResetSequenceTx 在事务内阻止表写入后读取最大主键，使用可回滚的 RESTART 更新序列。
// 已分配但尚未存为业务行的序列值仍保留，避免日常修复回退序列高水位。
func ResetSequenceTx(tx *gorm.DB, tableName, columnName string) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if tx.Dialector.Name() != "postgres" {
		stmt := &gorm.Statement{DB: tx}
		quotedColumn := stmt.Quote(columnName)
		var maxID sql.NullInt64
		if err := tx.Table(tableName).Select("MAX(" + quotedColumn + ")").Scan(&maxID).Error; err != nil {
			return err
		}
		// SQLite 在导入显式主键时自动更新 sqlite_sequence。
		return nil
	}
	return resetPostgresSequencesTx(tx, []postgresSequenceTarget{{
		tableName:  tableName,
		columnName: columnName,
	}})
}

func resetPostgresSequencesTx(tx *gorm.DB, targets []postgresSequenceTarget) error {
	if len(targets) == 0 {
		return nil
	}
	sqlText, err := buildRepairSequencesPostgresSQL(targets)
	if err != nil {
		return err
	}
	if err := tx.Exec(sqlText).Error; err != nil {
		if len(targets) == 1 {
			return fmt.Errorf("修复表 %s 的主键序列失败：%w", targets[0].tableName, err)
		}
		return fmt.Errorf("批量修复主键序列失败：%w", err)
	}
	return nil
}

func quotePostgresStringLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// buildRepairSequencesPostgresSQL 生成单块 PL/pgSQL，按序加表锁、取 MAX(id)、读取序列状态并执行可回滚的 RESTART。
// 所有表名与列名先经 QuotePostgresIdentifier 校验，再用单引号字面量 + PL/pgSQL format('%I') 安全引用。
func buildRepairSequencesPostgresSQL(targets []postgresSequenceTarget) (string, error) {
	if len(targets) == 0 {
		return "", nil
	}
	var valuesBuf strings.Builder
	for i, target := range targets {
		if _, err := database.QuotePostgresIdentifier(target.tableName); err != nil {
			return "", fmt.Errorf("无效的表名 %q：%w", target.tableName, err)
		}
		if _, err := database.QuotePostgresIdentifier(target.columnName); err != nil {
			return "", fmt.Errorf("无效的列名 %q：%w", target.columnName, err)
		}
		if i > 0 {
			valuesBuf.WriteString(",\n\t\t\t")
		}
		valuesBuf.WriteByte('(')
		valuesBuf.WriteString(quotePostgresStringLiteral(target.tableName))
		valuesBuf.WriteString(", ")
		valuesBuf.WriteString(quotePostgresStringLiteral(target.columnName))
		valuesBuf.WriteByte(')')
	}
	valuesSQL := valuesBuf.String()
	tag := "$qms_seq_repair$"
	for i := 0; strings.Contains(valuesSQL, tag); i++ {
		tag = fmt.Sprintf("$qms_seq_repair_%d$", i)
	}

	var b strings.Builder
	b.Grow(len(valuesSQL) + 1536)
	b.WriteString("DO ")
	b.WriteString(tag)
	b.WriteString("\nDECLARE\n")
	b.WriteString("\trec RECORD;\n")
	b.WriteString("\tseq_oid regclass;\n")
	b.WriteString("\tseq_schema text;\n")
	b.WriteString("\tseq_name text;\n")
	b.WriteString("\tseq_inc bigint;\n")
	b.WriteString("\tseq_max bigint;\n")
	b.WriteString("\tmax_id bigint;\n")
	b.WriteString("\tcur_last bigint;\n")
	b.WriteString("\tcur_called boolean;\n")
	b.WriteString("\tbase_next bigint;\n")
	b.WriteString("\tnext_val bigint;\n")
	b.WriteString("\texhausted boolean;\n")
	b.WriteString("\tfq_seq text;\n")
	b.WriteString("BEGIN\n")
	b.WriteString("\tFOR rec IN\n")
	b.WriteString("\t\tSELECT t_name, c_name\n")
	b.WriteString("\t\tFROM (VALUES\n\t\t\t")
	b.WriteString(valuesSQL)
	b.WriteString("\n\t\t) AS targets(t_name, c_name)\n")
	b.WriteString("\tLOOP\n")
	b.WriteString("\t\tEXECUTE format('LOCK TABLE %I IN SHARE ROW EXCLUSIVE MODE', rec.t_name);\n")
	b.WriteString("\t\tEXECUTE format('SELECT MAX(%I)::bigint FROM %I', rec.c_name, rec.t_name) INTO max_id;\n")
	b.WriteString("\t\tseq_oid := pg_get_serial_sequence(format('%I', rec.t_name), rec.c_name)::regclass;\n")
	b.WriteString("\t\tIF seq_oid IS NULL THEN\n")
	b.WriteString("\t\t\tCONTINUE;\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\t\tSELECT ns.nspname, cls.relname, seq.seqincrement, seq.seqmax\n")
	b.WriteString("\t\tINTO seq_schema, seq_name, seq_inc, seq_max\n")
	b.WriteString("\t\tFROM pg_sequence seq\n")
	b.WriteString("\t\tJOIN pg_class cls ON cls.oid = seq.seqrelid\n")
	b.WriteString("\t\tJOIN pg_namespace ns ON ns.oid = cls.relnamespace\n")
	b.WriteString("\t\tWHERE seq.seqrelid = seq_oid;\n")
	b.WriteString("\t\tIF NOT FOUND OR seq_name IS NULL OR seq_name = '' THEN\n")
	b.WriteString("\t\t\tCONTINUE;\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\t\tIF seq_inc <> 1 THEN\n")
	b.WriteString("\t\t\tRAISE EXCEPTION '主键序列步长 % 不受支持', seq_inc;\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\t\tfq_seq := format('%I.%I', seq_schema, seq_name);\n")
	b.WriteString("\t\tEXECUTE format('SELECT last_value, is_called FROM %s', fq_seq) INTO cur_last, cur_called;\n")
	b.WriteString("\t\tIF cur_called AND cur_last = seq_max THEN\n")
	b.WriteString("\t\t\tCONTINUE;\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\t\tbase_next := cur_last;\n")
	b.WriteString("\t\tIF cur_called THEN\n")
	b.WriteString("\t\t\tbase_next := base_next + 1;\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\t\tnext_val := base_next;\n")
	b.WriteString("\t\texhausted := (max_id IS NOT NULL AND max_id >= seq_max);\n")
	b.WriteString("\t\tIF exhausted THEN\n")
	b.WriteString("\t\t\tnext_val := seq_max;\n")
	b.WriteString("\t\tELSIF max_id IS NOT NULL AND max_id >= next_val THEN\n")
	b.WriteString("\t\t\tnext_val := max_id + 1;\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\t\tIF NOT exhausted AND next_val = base_next THEN\n")
	b.WriteString("\t\t\tCONTINUE;\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\t\tEXECUTE format('ALTER SEQUENCE %s RESTART WITH %s', fq_seq, next_val);\n")
	b.WriteString("\t\tIF exhausted THEN\n")
	b.WriteString("\t\t\tPERFORM nextval(fq_seq::regclass);\n")
	b.WriteString("\t\tEND IF;\n")
	b.WriteString("\tEND LOOP;\n")
	b.WriteString("END\n")
	b.WriteString(tag)
	b.WriteByte(';')
	return b.String(), nil
}
