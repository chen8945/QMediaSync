package migration

import (
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestDatabaseRepairAndStartupRejectUntrustedVersion(t *testing.T) {
	for _, test := range []struct {
		name     string
		versions []int
		missing  bool
		wantErr  string
	}{
		{name: "missing_table", missing: true, wantErr: "migrator 缺失"},
		{name: "empty_table", wantErr: "仅包含一条版本记录"},
		{name: "multiple_records", versions: []int{65, 66}, wantErr: "仅包含一条版本记录"},
		{name: "zero_version", versions: []int{0}, wantErr: "不在支持范围"},
		{name: "future_version", versions: []int{models.MaxVersionCode + 1}, wantErr: "不在支持范围"},
	} {
		for _, operation := range []string{"repair", "startup"} {
			t.Run(test.name+"/"+operation, func(t *testing.T) {
				setupFreshInitializationSQLite(t)
				if err := db.Db.AutoMigrate(&models.Account{}); err != nil {
					t.Fatal(err)
				}
				account := models.Account{Name: "saved account"}
				if err := db.Db.Create(&account).Error; err != nil {
					t.Fatal(err)
				}
				if !test.missing {
					if err := db.Db.AutoMigrate(&models.Migrator{}); err != nil {
						t.Fatal(err)
					}
					for _, version := range test.versions {
						if err := db.Db.Create(&models.Migrator{SchemaVersion: version}).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				before, err := db.Db.Migrator().GetTables()
				if err != nil {
					t.Fatal(err)
				}
				if operation == "repair" {
					err = RepairDatabase(db.Db)
				} else {
					err = Migrate()
				}
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("got %v, want error containing %q", err, test.wantErr)
				}
				after, err := db.Db.Migrator().GetTables()
				if err != nil || !reflect.DeepEqual(before, after) {
					t.Fatalf("rejected operation changed tables: before=%v after=%v err=%v", before, after, err)
				}
				var saved models.Account
				if err := db.Db.First(&saved, account.ID).Error; err != nil || !reflect.DeepEqual(account, saved) {
					t.Fatalf("rejected operation changed account: got=%+v want=%+v err=%v", saved, account, err)
				}
				if !test.missing {
					var versions []int
					if err := db.Db.Model(&models.Migrator{}).Order("id").Pluck("schema_version", &versions).Error; err != nil || !reflect.DeepEqual(versions, append([]int{}, test.versions...)) {
						t.Fatalf("rejected operation changed versions: %v err=%v", versions, err)
					}
				}
			})
		}
	}
}

func TestRepairDatabaseRestoresMissingSchemaWithVersion(t *testing.T) {
	setupFreshInitializationSQLite(t)
	if err := Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Migrator().DropTable(&models.SyncFile{}); err != nil {
		t.Fatal(err)
	}
	if err := RepairDatabase(db.Db); err != nil {
		t.Fatal(err)
	}
	if !db.Db.Migrator().HasTable(&models.SyncFile{}) {
		t.Fatal("repair did not restore missing business table")
	}
	assertSyncFileLookupIndexes(t)
	version, err := readMigrationRecord(db.Db)
	if err != nil || version.SchemaVersion != models.MaxVersionCode {
		t.Fatalf("repair changed trusted version metadata: %+v, %v", version, err)
	}
}

func TestRestoreSchemaUsesCallerTransaction(t *testing.T) {
	setupFreshInitializationSQLite(t)
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		tables := []any{models.ApiKey{}, models.User{}, models.DbDownloadTask{}, models.DbUploadTask{}, models.DirectoryUploadProcessedFile{}, models.SyncFile{}, models.EmbyMediaItem{}, models.StrmGenerationTask{}}
		if err := CreateRestoreSchema(tx, tables); err != nil {
			return err
		}
		if !tx.Migrator().HasConstraint(&models.ApiKey{}, "fk_api_keys_user") {
			t.Fatal("restore did not create the API key foreign key")
		}
		if err := EnsureRestoreIndexes(tx, tables); err != nil {
			return err
		}
		for _, test := range []struct {
			model any
			index string
		}{
			{models.DbDownloadTask{}, models.ActiveDownloadTaskUniqueIndexName},
			{models.DbUploadTask{}, models.ActiveUploadTaskUniqueIndexName},
			{models.DbUploadTask{}, uploadTaskPendingSourceCleanupIndexName},
			{models.DirectoryUploadProcessedFile{}, directoryUploadProcessedTaskRuleIndexName},
			{models.SyncFile{}, syncFileSiblingPathIndexName},
			{models.SyncFile{}, syncFileNameIndexName},
			{models.SyncFile{}, syncFileSidecarLookupIndexName},
			{models.SyncFile{}, syncFileDirectoryNameIndexName},
			{models.SyncFile{}, syncFileDirectoryPickCodeIndexName},
			{models.EmbyMediaItem{}, embyMediaPartLookupIndexName},
			{models.EmbyMediaItem{}, embyMediaVersionLookupIndexName},
			{models.StrmGenerationTask{}, strmGenerationQueueIndexName},
			{models.StrmGenerationTask{}, strmGenerationActivePathNameIndexName},
		} {
			if !tx.Migrator().HasIndex(test.model, test.index) {
				t.Fatalf("restore omitted index %s", test.index)
			}
		}
		return RepairSequencesTx(tx, tables)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreIndexesRejectDuplicatesWithoutChangingTasks(t *testing.T) {
	for _, test := range []struct {
		name  string
		model any
		sql   string
	}{
		{
			name: "download", model: models.DbDownloadTask{},
			sql: `INSERT INTO download_tasks (id, source, source_type, account_id, dedup_scope_hash, dedup_locator_hash, status)
				VALUES (1, 'sync', '115', 1, 'scope', 'locator', 0), (2, 'sync', '115', 1, 'scope', 'locator', 0)`,
		},
		{
			name: "upload", model: models.DbUploadTask{},
			sql: `INSERT INTO upload_tasks (id, source, source_type, account_id, remote_full_path, status)
				VALUES (1, 'sync', '115', 1, '/duplicate/file', 0), (2, 'sync', '115', 1, '/duplicate/file', 0)`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			setupFreshInitializationSQLite(t)
			if err := db.Db.AutoMigrate(test.model); err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Exec(test.sql).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Transaction(func(tx *gorm.DB) error {
				return EnsureRestoreIndexes(tx, []any{test.model})
			}); err == nil {
				t.Fatal("duplicate active tasks should reject index creation")
			}
			var statuses []int
			if err := db.Db.Model(test.model).Order("id").Pluck("status", &statuses).Error; err != nil || !reflect.DeepEqual(statuses, []int{0, 0}) {
				t.Fatalf("restore changed duplicate task status: %v, %v", statuses, err)
			}
		})
	}
}
