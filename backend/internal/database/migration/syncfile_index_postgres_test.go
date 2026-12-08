//go:build integration

package migration

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestSyncFileWindowsPathFoldIndexPostgres(t *testing.T) {
	if filepath.Separator != '\\' {
		t.Skip("仅 Windows 建立大小写等价目标索引")
	}
	for _, collation := range []string{"default", "C", "tr", "stale_function"} {
		t.Run(collation, func(t *testing.T) {
			conn, _ := setupEmbySnapshotPostgres(t)
			if err := conn.AutoMigrate(&models.SyncFile{}); err != nil {
				t.Fatal(err)
			}
			switch collation {
			case "C":
				if err := conn.Exec(`ALTER TABLE sync_files ALTER COLUMN local_file_path TYPE text COLLATE "C"`).Error; err != nil {
					t.Fatal(err)
				}
			case "tr":
				var hasICU bool
				if err := conn.Raw("SELECT EXISTS (SELECT 1 FROM pg_collation WHERE collprovider = 'i')").Scan(&hasICU).Error; err != nil {
					t.Fatal(err)
				}
				if !hasICU {
					t.Skip("PostgreSQL 未编译 ICU 支持")
				}
				if err := conn.Exec("CREATE COLLATION qms_tr (provider = icu, locale = 'tr')").Error; err != nil {
					t.Fatal(err)
				}
				if err := conn.Exec("ALTER TABLE sync_files ALTER COLUMN local_file_path TYPE text COLLATE qms_tr").Error; err != nil {
					t.Fatal(err)
				}
			}
			legacyExpression := `LOWER(REPLACE(local_file_path, '\', '/'))`
			if collation == "stale_function" {
				if err := conn.Exec(`CREATE FUNCTION qms_windows_path_key(value text) RETURNS text LANGUAGE SQL IMMUTABLE STRICT AS $$ SELECT value $$`).Error; err != nil {
					t.Fatal(err)
				}
				legacyExpression = `qms_windows_path_key(local_file_path) COLLATE "C"`
			}
			if err := conn.Exec("CREATE INDEX " + syncFileLocalPathFoldIndexName + " ON sync_files USING HASH (" + legacyExpression + ")").Error; err != nil {
				t.Fatal(err)
			}
			if collation == "stale_function" {
				injected := errors.New("index rebuild failed")
				const callback = "test:fail_windows_path_index"
				if err := conn.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
					if strings.HasPrefix(tx.Statement.SQL.String(), "CREATE INDEX IF NOT EXISTS "+syncFileLocalPathFoldIndexName) {
						tx.AddError(injected)
					}
				}); err != nil {
					t.Fatal(err)
				}
				err := EnsureSyncFileLookupIndexes(conn)
				conn.Callback().Raw().Remove(callback)
				if !errors.Is(err, injected) {
					t.Fatalf("索引重建失败应传回调用方：%v", err)
				}
				var original string
				if err := conn.Raw("SELECT qms_windows_path_key(?)", `F:\STRM\Ä.strm`).Scan(&original).Error; err != nil || original != `F:\STRM\Ä.strm` || !conn.Migrator().HasIndex(&models.SyncFile{}, syncFileLocalPathFoldIndexName) {
					t.Fatalf("失败重建应保留原函数和索引：key=%q err=%v", original, err)
				}
			}
			testSyncFileWindowsPathFoldIndex(t, conn)

			// 核对完整 UTF-16 字符范围和补充平面边界，不能只证明某种数据库 locale 可用。
			var path strings.Builder
			path.WriteString(`F:\STRM\ΟΣ\İ\BI\𐐀𐐨\`)
			for r := rune(1); r <= 0xffff; r++ {
				if r < 0xd800 || r > 0xdfff {
					path.WriteRune(r)
				}
			}
			var got string
			expression := strings.ReplaceAll(models.SyncFileLocalPathFoldSQL(conn), "local_file_path", "?")
			if err := conn.Raw("SELECT "+expression, path.String()).Scan(&got).Error; err != nil {
				t.Fatal(err)
			}
			if got != helpers.WindowsPathKey(path.String()) {
				t.Fatal("PostgreSQL 目标键与 Windows 文件名映射不一致")
			}
		})
	}
}
