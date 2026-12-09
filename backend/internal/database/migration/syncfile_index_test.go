package migration

import (
	"database/sql/driver"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
	sqliteDriver "modernc.org/sqlite"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func init() {
	sqliteDriver.MustRegisterDeterministicScalarFunction("qms_windows_path_key", 1, func(_ *sqliteDriver.FunctionContext, args []driver.Value) (driver.Value, error) {
		if args[0] == nil {
			return nil, nil
		}
		return strings.ToLower(strings.ReplaceAll(args[0].(string), "\\", "/")), nil
	})
}

func TestSyncFileWindowsPathFoldIndex(t *testing.T) {
	for _, expression := range []string{`LOWER(REPLACE(local_file_path, '\', '/'))`, "qms_windows_path_key(local_file_path)"} {
		t.Run(expression, func(t *testing.T) {
			setupSyncLedgerTestDB(t)
			if err := db.Db.AutoMigrate(&models.SyncFile{}); err != nil {
				t.Fatal(err)
			}
			if filepath.Separator == '\\' {
				if err := db.Db.Exec("CREATE INDEX " + syncFileLocalPathFoldIndexName + " ON sync_files (sync_path_id, " + expression + ")").Error; err != nil {
					t.Fatal(err)
				}
			}
			testSyncFileWindowsPathFoldIndex(t, db.Db)
		})
	}
}

func testSyncFileWindowsPathFoldIndex(t *testing.T, conn *gorm.DB) {
	t.Helper()
	if filepath.Separator != '\\' {
		t.Skip("仅 Windows 建立大小写等价目标索引")
	}
	rows := []models.SyncFile{
		{BaseModel: models.BaseModel{ID: 1}, SyncPathId: 10, LocalFilePath: `F:\STRM\A／BÄ.strm`},
		{BaseModel: models.BaseModel{ID: 2}, SyncPathId: 10, LocalFilePath: "f:/strm/a／bä.strm"},
		{BaseModel: models.BaseModel{ID: 3}, SyncPathId: 20, LocalFilePath: "f:/strm/a／bä.strm"},
		{BaseModel: models.BaseModel{ID: 4}, SyncPathId: 10, LocalFilePath: "F:/STRM/Σ.strm"},
		{BaseModel: models.BaseModel{ID: 6}, SyncPathId: 10, LocalFilePath: `F:\STRM\ΟΣ\İ\BI.strm`},
		{BaseModel: models.BaseModel{ID: 7}, SyncPathId: 10, LocalFilePath: `F:\STRM\𐐀.strm`},
		{BaseModel: models.BaseModel{ID: 8}, SyncPathId: 10, LocalFilePath: `F:\STRM\K.strm`},
		{BaseModel: models.BaseModel{ID: 9}, SyncPathId: 10, LocalFilePath: `F:\STRM\K.strm`},
	}
	if err := conn.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("INSERT INTO sync_files (id, sync_path_id, local_file_path) VALUES (5, 10, NULL)").Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnsureSyncFileLookupIndexes(conn); err != nil {
			t.Fatal(err)
		}
		var got []models.SyncFile
		if err := conn.Where("id <> ?", 5).Order("id").Find(&got).Error; err != nil || !reflect.DeepEqual(got, rows) {
			t.Fatalf("索引维护不能改写原路径：%+v %v", got, err)
		}
		var nullCount int64
		if err := conn.Model(&models.SyncFile{}).Where("id = 5 AND local_file_path IS NULL").Count(&nullCount).Error; err != nil || nullCount != 1 {
			t.Fatalf("索引维护应保留 NULL 路径：%d %v", nullCount, err)
		}
		condition := "sync_path_id = ? AND " + models.SyncFileLocalPathFoldSQL(conn) + " = ?"
		for _, lookup := range []struct {
			path string
			ids  []uint
		}{
			{"f:/strm/a／bä.strm", []uint{1, 2}},
			{`F:\STRM\A／BÄ.strm`, []uint{1, 2}},
			{"f:/strm/σ.strm", []uint{4}},
			{"f:/strm/οσ/İ/bi.strm", []uint{6}},
			{"f:/strm/οσ/i/bi.strm", nil},
			{"f:/strm/𐐀.strm", []uint{7}},
			{"f:/strm/𐐨.strm", nil},
			{"f:/strm/k.strm", []uint{8}},
			{"f:/strm/K.strm", []uint{9}},
			{"f:/strm/missing.strm", nil},
		} {
			key := helpers.WindowsPathKey(lookup.path)
			var ids []uint
			if err := conn.Model(&models.SyncFile{}).Where(condition, 10, key).Order("id").Pluck("id", &ids).Error; err != nil || !slices.Equal(ids, lookup.ids) {
				t.Fatalf("Unicode 目标查询应兼容旧分隔符并隔离同步目录：path=%q ids=%v err=%v", lookup.path, ids, err)
			}
			if conn.Dialector.Name() == "sqlite" {
				var plan []struct{ Detail string }
				if err := conn.Raw("EXPLAIN QUERY PLAN SELECT id FROM sync_files WHERE "+condition, 10, key).Scan(&plan).Error; err != nil {
					t.Fatal(err)
				}
				if len(plan) != 1 || !strings.Contains(plan[0].Detail, syncFileLocalPathFoldIndexName) || !strings.Contains(plan[0].Detail, "<expr>=?") {
					t.Fatalf("目标查询应使用表达式索引：%+v", plan)
				}
			} else {
				var plan []struct {
					Detail string `gorm:"column:QUERY PLAN"`
				}
				if err := conn.Transaction(func(tx *gorm.DB) error {
					if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
						return err
					}
					return tx.Raw("EXPLAIN SELECT id FROM sync_files WHERE "+condition, 10, key).Scan(&plan).Error
				}); err != nil {
					t.Fatal(err)
				}
				usesIndex := false
				for _, row := range plan {
					usesIndex = usesIndex || strings.Contains(row.Detail, syncFileLocalPathFoldIndexName)
				}
				if !usesIndex {
					t.Fatalf("目标查询应可使用 PostgreSQL 表达式索引：%+v", plan)
				}
			}
		}
	}
}

func TestEnsureEmbySyncFileLookupIndexesUpgradesDirectoryNameIndex(t *testing.T) {
	setupSyncLedgerTestDB(t)
	if err := db.Db.AutoMigrate(&models.SyncFile{}); err != nil {
		t.Fatal(err)
	}
	// 模拟历史 3 列索引 (sync_path_id, remote_dir_path, file_name)，确认升级后重建为 2 列 (sync_path_id, file_name)。
	if err := db.Db.Exec("CREATE INDEX " + syncFileDirectoryNameIndexName + " ON sync_files (sync_path_id, remote_dir_path, file_name)").Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnsureEmbySyncFileLookupIndexes(db.Db); err != nil {
			t.Fatal(err)
		}
		var cols []string
		if err := db.Db.Raw("SELECT name FROM pragma_index_info(?) ORDER BY seqno", syncFileDirectoryNameIndexName).Scan(&cols).Error; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(cols, []string{"sync_path_id", "file_name"}) {
			t.Fatalf("idx_sync_files_directory_name 列不匹配：got=%v want=[sync_path_id file_name]", cols)
		}
	}
}

func TestSyncFileIdentityCompositeIndex(t *testing.T) {
	setupSyncLedgerTestDB(t)
	if err := db.Db.AutoMigrate(&models.SyncFile{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnsureSyncFileLookupIndexes(db.Db); err != nil {
			t.Fatal(err)
		}
		var cols []string
		if err := db.Db.Raw("SELECT name FROM pragma_index_info(?) ORDER BY seqno", syncFileIdentityIndexName).Scan(&cols).Error; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(cols, []string{"sync_path_id", "file_id"}) {
			t.Fatalf("idx_sync_files_identity 列不匹配：got=%v want=[sync_path_id file_id]", cols)
		}
	}
}
