package models

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"qmediasync/internal/helpers"

	"gorm.io/gorm"
)

// SyncFileLocalPathFoldSQL 与索引共用表达式，两库均与 Windows 内存比较共用文件名规则。
func SyncFileLocalPathFoldSQL(dbConn *gorm.DB) string {
	if dbConn.Dialector.Name() == "sqlite" {
		return "qms_windows_path_key_v2(local_file_path)"
	}
	return `qms_windows_path_key(local_file_path) COLLATE "C"`
}

const (
	syncFileSiblingPathIndexName           = "idx_sync_files_sibling_path"
	syncFileIdentityIndexName              = "idx_sync_files_identity"
	syncFileNameIndexName                  = "idx_sync_files_file_name"
	syncFileSidecarLookupIndexName         = "idx_sync_files_sidecar_lookup"
	syncFileDirectoryNameIndexName         = "idx_sync_files_directory_name"
	syncFileDirectoryPickCodeIndexName     = "idx_sync_files_directory_pick_code"
	syncFileDirectoryRemoteObjectIndexName = "idx_sync_files_directory_remote_object_id"
	syncFileLocalPathFoldIndexName         = "idx_sync_files_local_path_fold"
)

// EnsureSyncFileLookupIndexes 为同步文件、同目录和完整名称查询补齐索引，不修改已有记录。
func EnsureSyncFileLookupIndexes(dbConn *gorm.DB) error {
	if !dbConn.Migrator().HasTable(&SyncFile{}) {
		return nil
	}
	query := "CREATE INDEX IF NOT EXISTS " + syncFileSiblingPathIndexName + " ON sync_files (sync_path_id, remote_dir_path)"
	if dbConn.Dialector.Name() == "postgres" {
		// HASH 支持路径相等查询，不受 B-tree 单项长度限制。
		query = "CREATE INDEX IF NOT EXISTS " + syncFileSiblingPathIndexName + " ON sync_files USING HASH (remote_dir_path)"
	} else if dbConn.Dialector.Name() == "sqlite" {
		if err := ensureSQLiteIndexColumns(dbConn, syncFileSiblingPathIndexName, []string{"sync_path_id", "remote_dir_path"}); err != nil {
			return err
		}
	}
	if err := dbConn.Exec(query).Error; err != nil {
		return err
	}
	if dbConn.Dialector.Name() == "sqlite" {
		if err := dbConn.Exec("CREATE INDEX IF NOT EXISTS " + syncFileIdentityIndexName + " ON sync_files (sync_path_id, file_id)").Error; err != nil {
			return err
		}
	}
	query = "CREATE INDEX IF NOT EXISTS " + syncFileNameIndexName + " ON sync_files (file_name)"
	if dbConn.Dialector.Name() == "postgres" {
		// 名称只参与相等查询；完整长名称同样不能受 B-tree 单项长度限制。
		query = "CREATE INDEX IF NOT EXISTS " + syncFileNameIndexName + " ON sync_files USING HASH (file_name)"
	}
	if err := dbConn.Exec(query).Error; err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if dbConn.Dialector.Name() == "postgres" {
			return ensureSyncFileWindowsPathIndexPostgres(dbConn)
		}
		if dbConn.Dialector.Name() == "sqlite" {
			var definition string
			if err := dbConn.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", syncFileLocalPathFoldIndexName).Scan(&definition).Error; err != nil {
				return err
			}
			if definition != "" && !strings.Contains(strings.ToLower(definition), "qms_windows_path_key_v2(") {
				if err := dbConn.Migrator().DropIndex(&SyncFile{}, syncFileLocalPathFoldIndexName); err != nil {
					return err
				}
			}
		}
		foldSQL := SyncFileLocalPathFoldSQL(dbConn)
		query = "CREATE INDEX IF NOT EXISTS " + syncFileLocalPathFoldIndexName + " ON sync_files (sync_path_id, " + foldSQL + ")"
		return dbConn.Exec(query).Error
	}
	return nil
}

func ensureSyncFileWindowsPathIndexPostgres(dbConn *gorm.DB) error {
	// 使用程序所在 Windows 的映射，不依赖 PostgreSQL 的 locale、ICU 或服务端系统。
	var from, to strings.Builder
	for r := rune(unicode.MaxASCII + 1); r <= 0xffff; r++ {
		lower := helpers.WindowsPathRuneKey(r)
		if r == lower {
			continue
		}
		from.WriteRune(r)
		to.WriteRune(lower)
	}
	// PL/pgSQL 在连接内缓存函数计划，避免逐条索引写入重新解析整张映射表。
	body := fmt.Sprintf(`BEGIN
		IF value COLLATE "C" ~ '[%[1]s]' THEN
			RETURN (SELECT translate(lower(replace(value, chr(92), '/') COLLATE "C"),
			string_agg(chars[1], ''), translate(string_agg(chars[1], ''), '%[1]s', '%[2]s'))
			FROM regexp_matches(value COLLATE "C", '[%[1]s]', 'g') AS matches(chars));
		END IF;
		RETURN lower(replace(value, chr(92), '/') COLLATE "C");
	END;`, from.String(), to.String())
	return dbConn.Transaction(func(tx *gorm.DB) error {
		var current struct {
			IndexDefinition string
			FunctionSource  string
		}
		if err := tx.Raw(`SELECT COALESCE(pg_get_indexdef(to_regclass(?)), '') AS index_definition,
			COALESCE((SELECT prosrc FROM pg_proc WHERE oid = to_regprocedure('qms_windows_path_key(text)')), '') AS function_source`,
			syncFileLocalPathFoldIndexName).Scan(&current).Error; err != nil {
			return err
		}
		// 函数映射改变时也须重建索引；DDL 同事务提交，不能让新函数读取旧索引键。
		if current.IndexDefinition != "" && (current.FunctionSource != body ||
			!strings.Contains(current.IndexDefinition, "qms_windows_path_key(") || !strings.Contains(current.IndexDefinition, `COLLATE "C"`)) {
			if err := tx.Migrator().DropIndex(&SyncFile{}, syncFileLocalPathFoldIndexName); err != nil {
				return err
			}
		}
		if current.FunctionSource != body {
			if err := tx.Exec(`CREATE OR REPLACE FUNCTION qms_windows_path_key(value text) RETURNS text
				LANGUAGE plpgsql IMMUTABLE STRICT PARALLEL SAFE AS $qms$` + body + `$qms$`).Error; err != nil {
				return err
			}
		}
		return tx.Exec("CREATE INDEX IF NOT EXISTS " + syncFileLocalPathFoldIndexName + " ON sync_files USING HASH (" + SyncFileLocalPathFoldSQL(tx) + ")").Error
	})
}

func ensureSQLiteIndexColumns(dbConn *gorm.DB, indexName string, wantColumns []string) error {
	var currentColumns []string
	if err := dbConn.Raw("SELECT name FROM pragma_index_info(?) ORDER BY seqno", indexName).Scan(&currentColumns).Error; err != nil {
		return err
	}
	if len(currentColumns) > 0 && !slices.Equal(currentColumns, wantColumns) {
		return dbConn.Migrator().DropIndex(&SyncFile{}, indexName)
	}
	return nil
}

// EnsureEmbySyncFileLookupIndexes 补齐 SQLite 的 Emby 旁车及目录定位索引。
func EnsureEmbySyncFileLookupIndexes(dbConn *gorm.DB) error {
	if dbConn.Dialector.Name() != "sqlite" || !dbConn.Migrator().HasTable(&SyncFile{}) {
		return nil
	}
	for _, spec := range []struct {
		name      string
		columns   []string
		statement string
	}{
		{
			name:      syncFileSidecarLookupIndexName,
			columns:   []string{"source_type", "account_id", "remote_dir_path", "is_meta", "is_video"},
			statement: "CREATE INDEX IF NOT EXISTS " + syncFileSidecarLookupIndexName + " ON sync_files (source_type, account_id, remote_dir_path, is_meta, is_video)",
		},
		{
			name:      syncFileDirectoryNameIndexName,
			columns:   []string{"sync_path_id", "file_name"},
			statement: "CREATE INDEX IF NOT EXISTS " + syncFileDirectoryNameIndexName + " ON sync_files (sync_path_id, file_name)",
		},
		{
			name:      syncFileDirectoryPickCodeIndexName,
			columns:   []string{"sync_path_id", "v115_pick_code"},
			statement: "CREATE INDEX IF NOT EXISTS " + syncFileDirectoryPickCodeIndexName + " ON sync_files (sync_path_id, v115_pick_code)",
		},
		{
			name:      syncFileDirectoryRemoteObjectIndexName,
			columns:   []string{"sync_path_id", "remote_object_id"},
			statement: "CREATE INDEX IF NOT EXISTS " + syncFileDirectoryRemoteObjectIndexName + " ON sync_files (sync_path_id, remote_object_id)",
		},
	} {
		if err := ensureSQLiteIndexColumns(dbConn, spec.name, spec.columns); err != nil {
			return err
		}
		if err := dbConn.Exec(spec.statement).Error; err != nil {
			return err
		}
	}
	return nil
}
