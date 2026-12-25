package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
	syncscope "qmediasync/internal/syncscope"
)

type restoreStoredValues struct {
	ID        uint   `gorm:"primaryKey"`
	Enabled   bool   `gorm:"default:true"`
	Count     int    `gorm:"default:7"`
	Hidden    string `json:"-"`
	Note      string
	Number    int64
	UpdatedAt int64 `gorm:"autoUpdateTime"`
	Timestamp time.Time
}

func logicalArchiveForRestore(t *testing.T, conn *gorm.DB) string {
	t.Helper()
	dir := t.TempDir()
	if err := writeLogicalBackup(conn, dir, nil); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.zip")
	if err := helpers.ZipDir(dir, archive); err != nil {
		t.Fatal(err)
	}
	return archive
}

func TestRestorePreservesDatabaseZeroNullAndHiddenValues(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&restoreStoredValues{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 10, 7, 12, 34, 56, 123456000, time.UTC)
	const id = uint(9007199254740993)
	if err := conn.Table("restore_stored_values").Create(map[string]any{
		"id": id, "enabled": false, "count": 0, "hidden": "private persisted value",
		"note": nil, "number": int64(math.MaxInt64), "updated_at": int64(0), "timestamp": when,
	}).Error; err != nil {
		t.Fatal(err)
	}
	archive := logicalArchiveForRestore(t, conn)
	if err := conn.Exec("DELETE FROM restore_stored_values").Error; err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var got restoreStoredValues
	if err := conn.First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Enabled || got.Count != 0 || got.Hidden != "private persisted value" || got.Number != math.MaxInt64 || got.UpdatedAt != 0 || !got.Timestamp.Equal(when) {
		t.Fatalf("stored values changed during restore: %+v", got)
	}
	var note sql.NullString
	if err := conn.Raw("SELECT note FROM restore_stored_values WHERE id = ?", id).Row().Scan(&note); err != nil || note.Valid {
		t.Fatalf("SQL NULL was not preserved: %+v %v", note, err)
	}
}

func TestRestoreAuthenticationAndSessionPolicy(t *testing.T) {
	testRestoreAuthenticationAndSessionPolicy(t, setupBackupTest(t))
}

func testRestoreAuthenticationAndSessionPolicy(t *testing.T, conn *gorm.DB) {
	t.Helper()
	// 注册顺序有意把引用表放在用户之前，恢复必须自己解析外键依赖。
	models.AllTables = []any{&models.ApiKey{}, &models.UserSession{}, &models.User{}, &models.UploadSession{}}
	if conn.Dialector.Name() == "sqlite" {
		if err := conn.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	secret, err := helpers.EncryptLocalSecret("restore-totp-secret")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := helpers.EncryptLocalSecret("restore-pending-secret")
	if err != nil {
		t.Fatal(err)
	}
	user := models.User{BaseModel: models.BaseModel{ID: 5}, Username: "restore-admin", Password: "password-hash", TwoFactorEnabled: true, TwoFactorSecret: secret, TwoFactorPendingSecret: pending}
	if err := conn.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	key := models.ApiKey{UserID: user.ID, Name: "test key", KeyHash: strings.Repeat("a", 64), KeyPrefix: "qms_example"}
	if err := conn.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&key).UpdateColumn("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	session := models.UserSession{UserID: user.ID, Username: user.Username, SessionID: "browser", TokenID: "browser-token", CSRFTokenHash: "browser-csrf", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	if err := conn.Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	upload := models.UploadSession{UploadTaskId: 42, UploadId: "oss-multipart-checkpoint", UploadedParts: 3}
	if err := conn.Create(&upload).Error; err != nil {
		t.Fatal(err)
	}
	archive := logicalArchiveForRestore(t, conn)
	if err := conn.Model(&user).Updates(map[string]any{"two_factor_secret": "changed", "two_factor_pending_secret": "changed"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var restoredUser models.User
	if err := conn.First(&restoredUser, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !restoredUser.TwoFactorEnabled || restoredUser.TwoFactorSecret != secret || restoredUser.TwoFactorPendingSecret != pending {
		t.Fatal("TOTP state or encrypted secrets were lost")
	}
	var restoredKey models.ApiKey
	if err := conn.First(&restoredKey, key.ID).Error; err != nil {
		t.Fatal(err)
	}
	if restoredKey.KeyHash != key.KeyHash || restoredKey.UserID != user.ID || restoredKey.IsActive {
		t.Fatal("API key hash, owner or disabled state changed")
	}
	var count int64
	if err := conn.Model(&models.UserSession{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("browser sessions were restored or retained: %d %v", count, err)
	}
	var restoredUpload models.UploadSession
	if err := conn.First(&restoredUpload).Error; err != nil || restoredUpload.UploadId != upload.UploadId || restoredUpload.UploadedParts != upload.UploadedParts {
		t.Fatalf("business upload checkpoint was lost: %+v %v", restoredUpload, err)
	}
	if !conn.Migrator().HasConstraint(&models.ApiKey{}, "User") {
		t.Fatal("API key user foreign key disappeared")
	}
	if err := conn.Model(&models.ApiKey{}).Where("id = ?", key.ID).UpdateColumn("user_id", 999999).Error; err == nil {
		t.Fatal("restored foreign key accepts an absent user")
	}
}

func TestRestoreLegacyIgnoresSessionFilesAndPreservesUploadSessions(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&backupTestItem{}, &models.UserSession{}, &models.UploadSession{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.UserSession{SessionID: "existing", TokenID: "existing-token"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.UploadSession{UploadTaskId: 123, UploadId: "keep-resume-checkpoint"}).Error; err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"backupTestItem.json": "{\"ID\":1,\"Name\":\"restored\"}\n",
		"UserSession.json":    "this old session file must be ignored even if malformed\n",
	}, zip.Deflate)
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var sessions int64
	if err := conn.Model(&models.UserSession{}).Count(&sessions).Error; err != nil || sessions != 0 {
		t.Fatalf("old browser sessions remain: %d %v", sessions, err)
	}
	var upload models.UploadSession
	if err := conn.First(&upload).Error; err != nil || upload.UploadId != "keep-resume-checkpoint" {
		t.Fatalf("missing legacy business table was not preserved: %+v %v", upload, err)
	}
}

func TestRestoreLateInsertFailureRollsBackAllTablesAndSessions(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&backupTestItem{}, &backupOtherTestItem{}, &models.UserSession{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&backupTestItem{ID: 7, Name: "original"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.UserSession{SessionID: "original-session", TokenID: "original-token"}).Error; err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"backupTestItem.json":      "{\"ID\":1,\"Name\":\"new\"}\n",
		"backupOtherTestItem.json": "{\"ID\":2,\"Name\":\"new\"}\n{\"ID\":2,\"Name\":\"duplicate\"}\n",
	}, zip.Store)
	if err := Restore(archive); err == nil {
		t.Fatal("duplicate key must fail whole restore")
	}
	var items []backupTestItem
	if err := conn.Find(&items).Error; err != nil || !reflect.DeepEqual(items, []backupTestItem{{ID: 7, Name: "original"}}) {
		t.Fatalf("earlier table did not roll back: %+v %v", items, err)
	}
	var session models.UserSession
	if err := conn.First(&session).Error; err != nil || session.SessionID != "original-session" {
		t.Fatalf("failed transaction changed existing session: %+v %v", session, err)
	}
}

func TestRestoreManifestMissingDataDoesNotFallBackToLegacy(t *testing.T) {
	conn := setupBackupTest(t)
	if err := conn.Create(&backupTestItem{ID: 9, Name: "before"}).Error; err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := writeLogicalBackup(conn, dir, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "tables", "backupTestItem.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRestorePlan(dir, conn); err == nil {
		t.Fatal("new backup with missing data must never use legacy missing-table semantics")
	}
	var got backupTestItem
	if err := conn.First(&got).Error; err != nil || got.Name != "before" {
		t.Fatalf("preflight changed the target database: %+v %v", got, err)
	}
}

func TestRestoreLegacyRechecksDependenciesAfterMaintenance(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{models.User{}, models.ApiKey{}, models.Migrator{}}
	if err := conn.AutoMigrate(&models.User{}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.User{Username: "original", Password: "original-hash"}).Error; err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json": "{\"id\":1,\"version_code\":67}\n",
		"User.json":     "{\"id\":1,\"username\":\"restored\",\"password\":\"restored-hash\"}\n",
	}, zip.Store)
	entered := false
	beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
		entered = true
		// 模拟完整预检之后、进入维护之前创建了旧包未包含的引用表。
		if err := conn.AutoMigrate(&models.ApiKey{}); err != nil {
			return nil, err
		}
		return &restoreMaintenance{database: conn}, nil
	}
	if err := Restore(archive); err == nil || !strings.Contains(err.Error(), "关联表") {
		t.Fatalf("changed legacy dependencies were not rejected: %v", err)
	}
	if !entered {
		t.Fatal("test must reach maintenance after a successful preflight")
	}
	var got models.User
	if err := conn.First(&got).Error; err != nil || got.Username != "original" {
		t.Fatalf("dependency rejection changed target: %v", err)
	}
	if !conn.Migrator().HasTable(&models.ApiKey{}) {
		t.Fatal("dependency rejection removed the newly created table")
	}
}

func TestRestoreLegacyVersionMismatchRejectedBeforeChanges(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&backupTestItem{}, &models.Migrator{}}
	if err := conn.Create(&backupTestItem{ID: 9, Name: "before"}).Error; err != nil {
		t.Fatal(err)
	}
	version, err := json.Marshal(models.Migrator{SchemaVersion: 65})
	if err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"backupTestItem.json": "{\"ID\":1,\"Name\":\"new\"}\n",
		"Migrator.json":       string(version) + "\n",
	}, zip.Deflate)
	if err := Restore(archive); err == nil {
		t.Fatal("legacy schema version mismatch must require explicit migration")
	}
	var got backupTestItem
	if err := conn.First(&got).Error; err != nil || got.Name != "before" {
		t.Fatalf("incompatible archive changed data: %+v %v", got, err)
	}
}

func TestRestoreLegacyAuthenticationLossIsRejected(t *testing.T) {
	for _, scenario := range []string{"enabled TOTP missing secret", "enabled TOTP null secret", "API key missing hash", "API key null hash", "disabled TOTP"} {
		t.Run(scenario, func(t *testing.T) {
			conn := setupBackupTest(t)
			models.AllTables = []any{&models.User{}}
			files := map[string]string{"User.json": "{\"id\":1,\"username\":\"restored\",\"Password\":\"password-hash\",\"two_factor_enabled\":false}\n"}
			if strings.HasPrefix(scenario, "enabled TOTP") {
				files["User.json"] = strings.ReplaceAll(files["User.json"], "false", "true")
			}
			if scenario == "enabled TOTP null secret" {
				files["User.json"] = strings.ReplaceAll(files["User.json"], "true", "true,\"two_factor_secret\":null")
			}
			if strings.HasPrefix(scenario, "API key") {
				models.AllTables = append(models.AllTables, &models.ApiKey{})
				files["ApiKey.json"] = "{\"id\":1,\"user_id\":1,\"name\":\"old key\",\"key_prefix\":\"qms_old\",\"is_active\":false}\n"
			}
			if scenario == "API key null hash" {
				files["ApiKey.json"] = strings.ReplaceAll(files["ApiKey.json"], "false", "false,\"key_hash\":null")
			}
			if err := conn.AutoMigrate(models.AllTables...); err != nil {
				t.Fatal(err)
			}
			if err := conn.Create(&models.User{Username: "before", Password: "existing-hash"}).Error; err != nil {
				t.Fatal(err)
			}
			maintenanceStarted := false
			beginMaintenance := beginRestoreMaintenance
			beginRestoreMaintenance = func(ctx context.Context) (*restoreMaintenance, error) {
				maintenanceStarted = true
				return beginMaintenance(ctx)
			}
			err := Restore(writeBackupArchive(t, files, zip.Deflate))
			if (err == nil) != (scenario == "disabled TOTP") {
				t.Fatalf("unexpected legacy authentication result: %v", err)
			}
			if maintenanceStarted != (scenario == "disabled TOTP") {
				t.Fatalf("invalid authentication data reached restore maintenance: %v", err)
			}
			var user models.User
			if err := conn.First(&user).Error; err != nil {
				t.Fatal(err)
			}
			want := "before"
			if scenario == "disabled TOTP" {
				want = "restored"
			}
			if user.Username != want || user.SingletonKey != 1 {
				t.Fatalf("legacy user conversion violated atomicity or singleton: %+v", user)
			}
		})
	}
}

func TestRestoreLegacySchema66TextAdapter(t *testing.T) {
	conn := setupBackupTest(t)
	if models.MaxVersionCode < 67 || models.MaxVersionCode > 75 {
		t.Fatal("schema 66 adapter needs an explicit review for this target version")
	}
	models.AllTables = []any{&backupTestItem{}, &models.Migrator{}}
	archive := writeBackupArchive(t, map[string]string{
		"backupTestItem.json": "{\"ID\":1,\"Name\":\"preserved\"}\n",
		"Migrator.json":       "{\"id\":1,\"version_code\":66}\n",
	}, zip.Deflate)
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var version models.Migrator
	if err := conn.First(&version).Error; err != nil || version.SchemaVersion != models.MaxVersionCode {
		t.Fatalf("explicit adapter did not advance restored schema version: %+v %v", version, err)
	}
	if conn.Migrator().HasTable(&models.SyncRootEvidence{}) {
		t.Fatal("version adapter created an unregistered model")
	}
}

func TestRestoreLegacySchema66DownloadHiddenFields(t *testing.T) {
	testRestoreLegacySchema66DownloadHiddenFields(t, setupBackupTest(t))
}

func testRestoreLegacySchema66DownloadHiddenFields(t *testing.T, conn *gorm.DB) {
	t.Helper()
	models.AllTables = []any{&models.Migrator{}, &models.DbDownloadTask{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	// 固定旧版专用表示的 JSON，不依赖当前模型编码，防止隐藏字段被同时漏写、漏读。
	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json": "{\"id\":1,\"version_code\":66}\n",
		"DbDownloadTask.json": `{"id":42,"status":1,"source":"emby_media",` +
			`"replace_baseline":"3:100:oldhash","published_sha256":"newhash",` +
			`"remote_download_url":"https://example.invalid/file?token=legacy",` +
			`"local_source_path":"/source/旧媒体.nfo","emby_item_id":"legacy-emby-item",` +
			`"dedup_scope_hash":"legacy-scope","dedup_locator_hash":"legacy-locator"}` + "\n",
	}, zip.Deflate)
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var got models.DbDownloadTask
	if err := conn.First(&got, 42).Error; err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct {
		name string
		got  string
		want string
	}{
		{"replace_baseline", got.ReplaceBaseline, "3:100:oldhash"},
		{"published_sha256", got.PublishedSHA256, "newhash"},
		{"remote_download_url", got.RemoteDownloadUrl, "https://example.invalid/file?token=legacy"},
		{"local_source_path", got.LocalSourcePath, "/source/旧媒体.nfo"},
		{"media_server_item_id", got.MediaServerItemId, "legacy-emby-item"},
		{"dedup_scope_hash", got.DedupScopeHash, "legacy-scope"},
		{"dedup_locator_hash", got.DedupLocatorHash, "legacy-locator"},
	} {
		t.Run(field.name, func(t *testing.T) {
			if field.got != field.want {
				t.Errorf("旧下载任务隐藏字段未恢复：got %q, want %q", field.got, field.want)
			}
		})
	}
}

func TestRestoreLegacyRegisteredVersionFileIsRequired(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&backupTestItem{}, &models.Migrator{}}
	archive := writeBackupArchive(t, map[string]string{"backupTestItem.json": "{\"ID\":1,\"Name\":\"new\"}\n"}, zip.Deflate)
	if err := Restore(archive); err == nil {
		t.Fatal("registered schema version cannot be guessed from an archive without Migrator.json")
	}
	var count int64
	if err := conn.Model(&backupTestItem{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("unversioned archive mutated target data: %d %v", count, err)
	}
}

func TestRestoreActiveTransferIndexesDoNotCancelDuplicates(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(map[bool]string{false: "indexes restored", true: "duplicates roll back"}[duplicate], func(t *testing.T) {
			conn := setupBackupTest(t)
			models.AllTables = []any{&models.DbDownloadTask{}, &models.DbUploadTask{}}
			if err := conn.AutoMigrate(models.AllTables...); err != nil {
				t.Fatal(err)
			}
			original := models.DbDownloadTask{BaseModel: models.BaseModel{ID: 8}, DedupScopeHash: "original-scope", DedupLocatorHash: "original-locator", Status: models.DownloadStatusPending}
			if err := conn.Create(&original).Error; err != nil {
				t.Fatal(err)
			}
			if err := migration.EnsureRestoreIndexes(conn, models.AllTables); err != nil {
				t.Fatal(err)
			}
			archive := logicalArchiveForRestore(t, conn)
			if duplicate {
				archive = writeBackupArchive(t, map[string]string{
					"DbDownloadTask.json": "{\"id\":1,\"status\":0,\"dedup_scope_hash\":\"same\",\"dedup_locator_hash\":\"same\"}\n{\"id\":2,\"status\":0,\"dedup_scope_hash\":\"same\",\"dedup_locator_hash\":\"same\"}\n",
					"DbUploadTask.json":   "",
				}, zip.Deflate)
			}
			err := Restore(archive)
			if (err != nil) != duplicate {
				t.Fatalf("unexpected duplicate handling: %v", err)
			}
			for _, index := range []struct {
				model any
				name  string
			}{
				{&models.DbDownloadTask{}, "idx_download_tasks_active_target"},
				{&models.DbUploadTask{}, "idx_upload_tasks_active_target"},
			} {
				if !conn.Migrator().HasIndex(index.model, index.name) {
					t.Fatalf("required active transfer index is missing: %s", index.name)
				}
			}
			var got []models.DbDownloadTask
			if err := conn.Find(&got).Error; err != nil || len(got) != 1 || got[0].ID != original.ID || got[0].Status != original.Status {
				t.Fatalf("restore changed or cancelled original task: %+v %v", got, err)
			}
		})
	}
}

func TestRestoreSQLiteChecksForeignKeysWhenConnectionDoesNot(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.ApiKey{}, &models.User{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("PRAGMA foreign_keys = OFF").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.User{Username: "original", Password: "original-hash"}).Error; err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"User.json":   "",
		"ApiKey.json": "{\"id\":1,\"user_id\":999,\"name\":\"orphan\",\"key_hash\":\"stored-hash\",\"key_prefix\":\"qms_old\",\"is_active\":false}\n",
	}, zip.Deflate)
	if err := Restore(archive); err == nil {
		t.Fatal("restore committed an orphaned foreign key with connection checks disabled")
	}
	var user models.User
	if err := conn.First(&user).Error; err != nil || user.Username != "original" {
		t.Fatalf("foreign key validation failure did not roll back: %+v %v", user, err)
	}
}

func TestRestoreFailureDoesNotLogCredentialValues(t *testing.T) {
	conn := setupBackupTest(t)
	const secret = "private-backup-credential"
	var output bytes.Buffer
	conn.Logger = logger.New(log.New(&output, "", 0), logger.Config{LogLevel: logger.Info})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
	injected := errors.New("database rejected " + secret)
	if err := conn.Callback().Create().Before("gorm:create").Register("test:restore_sensitive_error", func(tx *gorm.DB) {
		if tx.Statement.Table == "backup_test_items" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"backupTestItem.json": "{\"ID\":1,\"Name\":\"" + secret + "\"}\n",
	}, zip.Deflate)
	err := Restore(archive)
	if !errors.Is(err, injected) {
		t.Fatalf("restore lost underlying error identity: %v", err)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(output.String(), secret) {
		t.Fatal("restore error exposed backed-up credential values")
	}
	if !strings.Contains(err.Error(), "backup_test_items") || !strings.Contains(err.Error(), "第 1 行") {
		t.Fatalf("restore error lost safe table/row location: %v", err)
	}
}

func TestRestoreLegacyRejectsInvalidUnicodeBeforeMutation(t *testing.T) {
	conn := setupBackupTest(t)
	if err := conn.Create(&backupTestItem{ID: 9, Name: "original"}).Error; err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"backupTestItem.json": "{\"ID\":1,\"Name\":\"\\ud800\"}\n",
	}, zip.Deflate)
	if err := Restore(archive); err == nil {
		t.Fatal("invalid Unicode must not be silently replaced during legacy import")
	}
	var got backupTestItem
	if err := conn.First(&got).Error; err != nil || got.Name != "original" {
		t.Fatalf("invalid Unicode preflight changed target rows: %+v %v", got, err)
	}
}

func TestRestoreLegacySchema66JSONSerializer(t *testing.T) {
	testRestoreLegacySchema66JSONSerializer(t, setupBackupTest(t))
}

func testRestoreLegacySchema66JSONSerializer(t *testing.T, conn *gorm.DB) {
	t.Helper()
	models.AllTables = []any{&models.Migrator{}, &models.Sync{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	wantWithFailures := &realtime.SyncScanResult{
		SucceededFiles: 3, FailedFiles: 1, SkippedFiles: 2,
		Failures:      []realtime.SyncScanFailure{{Kind: "file", Path: "/dir/bad.mkv", FileID: "fid-1", Reason: `写入 "失败"`}},
		CleanupStatus: "skipped", CleanupReason: "扫描结果包含中文和 \"引号\"",
	}
	wantZeroFailures := &realtime.SyncScanResult{
		SucceededFiles: 5, FailedFiles: 0, SkippedFiles: 1,
		Failures:      []realtime.SyncScanFailure{},
		CleanupStatus: "completed", CleanupReason: "",
	}
	legacyRows := []v74Sync{
		{BaseModel: models.BaseModel{ID: 1}, ScanResult: wantWithFailures, Status: models.SyncStatusPartial},
		{BaseModel: models.BaseModel{ID: 2}, ScanResult: wantZeroFailures, Status: models.SyncStatusCompleted},
		{BaseModel: models.BaseModel{ID: 3}, ScanResult: nil, Status: models.SyncStatusCompleted},
	}
	want := make([]models.Sync, 5)
	want[0] = models.Sync{BaseModel: models.BaseModel{ID: 1}, Status: models.SyncStatusPartial}
	want[0].SetScanResult(wantWithFailures)
	want[1] = models.Sync{BaseModel: models.BaseModel{ID: 2}, Status: models.SyncStatusCompleted}
	want[1].SetScanResult(wantZeroFailures)
	want[2] = models.Sync{BaseModel: models.BaseModel{ID: 3}, Status: models.SyncStatusCompleted}
	want[3] = models.Sync{BaseModel: models.BaseModel{ID: 4}}
	want[3].SetScanResult(&realtime.SyncScanResult{})
	want[4] = models.Sync{BaseModel: models.BaseModel{ID: 5}}

	// 旧版本直接编码 v74 模型，因此 serializer 字段在文件中是对象或 null。
	var lines strings.Builder
	for _, row := range legacyRows {
		data, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(data)
		lines.WriteByte('\n')
	}
	// 手写边界值，避免模型编码把空对象补齐字段或把省略值改成 null。
	lines.WriteString("{\"id\":4,\"scan_result\":{}}\n{\"id\":5}\n")
	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json": "{\"id\":1,\"version_code\":66}\n",
		"Sync.json":     lines.String(),
	}, zip.Deflate)
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var restored []models.Sync
	if err := conn.Order("id").Find(&restored).Error; err != nil || !reflect.DeepEqual(restored, want) {
		t.Fatalf("旧扫描结果未完整拆列恢复：got=%+v want=%+v err=%v", restored, want, err)
	}
	for _, row := range want {
		var storedSummary, storedFailures sql.NullString
		if err := conn.Raw("SELECT scan_summary_json, scan_failures_json FROM syncs WHERE id = ?", row.ID).Row().Scan(&storedSummary, &storedFailures); err != nil {
			t.Fatal(err)
		}
		if row.ScanSummary == nil {
			if storedSummary.Valid {
				t.Fatalf("行 %d 旧 null 扫描摘要未保留 SQL NULL：%q", row.ID, storedSummary.String)
			}
		} else {
			wantSummaryJSON, err := json.Marshal(row.ScanSummary)
			if err != nil {
				t.Fatal(err)
			}
			if !storedSummary.Valid || storedSummary.String != string(wantSummaryJSON) {
				t.Fatalf("行 %d 扫描摘要必须只编码一层数据库 JSON 文本：got=%q want=%q", row.ID, storedSummary.String, wantSummaryJSON)
			}
		}
		if row.ScanFailures == nil {
			if storedFailures.Valid {
				t.Fatalf("行 %d 零失败/空记录未保留 SQL NULL：%q", row.ID, storedFailures.String)
			}
		} else {
			wantFailuresJSON, err := json.Marshal(row.ScanFailures)
			if err != nil {
				t.Fatal(err)
			}
			if !storedFailures.Valid || storedFailures.String != string(wantFailuresJSON) {
				t.Fatalf("行 %d 扫描失败明细必须只编码一层数据库 JSON 文本：got=%q want=%q", row.ID, storedFailures.String, wantFailuresJSON)
			}
		}
	}
}

func TestRestoreDerivedIndexesAndRollback(t *testing.T) {
	t.Run("strm_generation_queue_index", func(t *testing.T) {
		for _, failIndex := range []bool{false, true} {
			t.Run(map[bool]string{false: "success", true: "index_failure"}[failIndex], func(t *testing.T) {
				conn := setupBackupTest(t)
				models.AllTables = []any{&models.StrmGenerationTask{}}
				if err := os.MkdirAll(filepath.Join(helpers.ConfigDir, "backups"), 0755); err != nil {
					t.Fatal(err)
				}
				indexErr := errors.New("queue index creation failed")
				if failIndex {
					if err := conn.Callback().Raw().Before("gorm:raw").Register("test:queue_index", func(tx *gorm.DB) {
						if strings.Contains(tx.Statement.SQL.String(), "CREATE INDEX IF NOT EXISTS idx_strm_generation_tasks_queue") {
							tx.AddError(indexErr)
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				err := Restore(writeBackupArchive(t, map[string]string{"StrmGenerationTask.json": "{\"id\":1,\"status\":\"pending\"}\n"}, zip.Deflate))
				if failIndex {
					if !errors.Is(err, indexErr) || GetRunningResult().Status != models.BackupStatusFailed {
						t.Fatalf("index failure must fail restore: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if conn.Migrator().HasIndex(&models.StrmGenerationTask{}, "idx_strm_generation_tasks_queue") == failIndex {
					t.Fatal("unexpected index state")
				}
				if failIndex {
					if conn.Migrator().HasTable(&models.StrmGenerationTask{}) {
						t.Fatal("index failure must roll back table creation")
					}
					return
				}
				var task models.StrmGenerationTask
				if err := conn.First(&task, 1).Error; err != nil || task.Status != models.StrmGenerationStatusPending {
					t.Fatalf("restored task lost: %+v %v", task, err)
				}
			})
		}
	})

	t.Run("emby_media_lookup_indexes", func(t *testing.T) {
		for _, scenario := range []string{"rows", "empty", "idx_emby_server_part_lookup", "idx_emby_server_version_lookup"} {
			t.Run(scenario, func(t *testing.T) {
				conn := setupBackupTest(t)
				models.AllTables = []any{&models.EmbyMediaItem{}}
				if err := conn.AutoMigrate(&models.EmbyMediaItem{}); err != nil {
					t.Fatal(err)
				}
				if err := migration.EnsureEmbyMediaLookupIndexes(conn); err != nil {
					t.Fatal(err)
				}
				before := models.EmbyMediaItem{BaseModel: models.BaseModel{ID: 9}, ItemId: "old", ServerId: "server", PartOfItemID: "old-parent", VersionOfItemID: "old-version"}
				if err := conn.Create(&before).Error; err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(helpers.ConfigDir, "backups"), 0755); err != nil {
					t.Fatal(err)
				}
				content := "{\"id\":1,\"item_id\":\"restored-1\",\"server_id\":\"server\",\"part_of_item_id\":\"parent\",\"version_of_item_id\":\"version\"}\n" +
					"{\"id\":2,\"item_id\":\"restored-2\",\"server_id\":\"server\",\"part_of_item_id\":\"parent\",\"version_of_item_id\":\"version\"}\n"
				if scenario == "empty" {
					content = ""
				}
				failIndex := strings.HasPrefix(scenario, "idx_")
				indexErr := errors.New("member lookup index creation failed")
				if failIndex {
					if err := conn.Callback().Raw().Before("gorm:raw").Register("test:member_lookup_index", func(tx *gorm.DB) {
						if strings.Contains(tx.Statement.SQL.String(), "CREATE INDEX IF NOT EXISTS "+scenario) {
							tx.AddError(indexErr)
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				err := Restore(writeBackupArchive(t, map[string]string{"EmbyMediaItem.json": content}, zip.Deflate))
				if failIndex {
					if !errors.Is(err, indexErr) || GetRunningResult().RestoreOutcome != "rolled_back" {
						t.Fatalf("index failure must roll back restore: %v, %+v", err, GetRunningResult())
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if conn.Migrator().HasTable(&models.SyncFile{}) {
					t.Fatal("restoring only media items must not require or create sync files")
				}
				for _, index := range []string{"idx_emby_server_part_lookup", "idx_emby_server_version_lookup"} {
					if !conn.Migrator().HasIndex(&models.EmbyMediaItem{}, index) {
						t.Fatalf("restore or rollback omitted member index %s", index)
					}
				}
				var rows []models.EmbyMediaItem
				if err := conn.Order("id").Find(&rows).Error; err != nil {
					t.Fatal(err)
				}
				switch {
				case failIndex:
					if len(rows) != 1 || rows[0] != before {
						t.Fatalf("failed restore changed original media: %+v", rows)
					}
				case scenario == "empty":
					if len(rows) != 0 {
						t.Fatalf("empty archive retained media: %+v", rows)
					}
				default:
					if len(rows) != 2 || rows[0].PartOfItemID != "parent" || rows[1].PartOfItemID != "parent" || rows[0].VersionOfItemID != "version" || rows[1].VersionOfItemID != "version" {
						t.Fatalf("restored member relationships changed: %+v", rows)
					}
				}
			})
		}
	})
}

func TestRestoreSideEffectsAndLocalStateReset(t *testing.T) {
	t.Run("clears_local_directory_operations", func(t *testing.T) {
		connection := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &backupTestItem{}, &models.DirectoryOperation{}}
		if err := connection.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		operation := &models.DirectoryOperation{Kind: "sync_delete", ResourceKey: "sync:1", TargetID: 1, KeyHash: "fixture", Status: "pending", Payload: `{"id":1}`}
		if err := connection.Create(operation).Error; err != nil {
			t.Fatal(err)
		}
		directory := t.TempDir()
		if err := writeLogicalBackup(connection, directory, nil); err != nil {
			t.Fatal(err)
		}
		manifest, err := prepareLogicalBackup(directory, connection)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(manifest.Tables, func(table logicalTable) bool { return table.Name == "directory_operations" }) {
			t.Fatal("本机待办不应复制到备份")
		}
		archive := filepath.Join(t.TempDir(), "directory-operations.zip")
		if err := helpers.ZipDir(directory, archive); err != nil {
			t.Fatal(err)
		}
		if err := Restore(archive); err != nil {
			t.Fatal(err)
		}
		var count int64
		if err := connection.Model(&models.DirectoryOperation{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("恢复后仍有旧操作：%d %v", count, err)
		}
	})

	t.Run("invalidates_sync_positions", func(t *testing.T) {
		conn := setupBackupTest(t)
		if err := conn.AutoMigrate(&models.SyncPath{}, &models.SyncFile{}); err != nil {
			t.Fatal(err)
		}
		sp := &models.SyncPath{SourceType: models.SourceType115, AccountId: 1, BaseCid: "root", LocalPath: t.TempDir(), RemotePath: "/movies"}
		if err := conn.Create(sp).Error; err != nil {
			t.Fatal(err)
		}
		_, release, err := models.AcquireSyncPathScope(t.Context(), sp.ID)
		if err != nil {
			t.Fatal(err)
		}
		release()
		file := models.SyncFile{BaseModel: models.BaseModel{ID: 1}, SyncPathId: sp.ID, SourceType: sp.SourceType, AccountId: sp.AccountId, RemoteDirPath: "/restored", LocalFilePath: filepath.Join(t.TempDir(), "restored.strm")}
		data, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "SyncFile.json"), append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		count := 0
		if err := restoreFromJsonFile(dir, "SyncFile", 1, &count, &models.SyncFile{}); err != nil {
			t.Fatal(err)
		}
		busy, err := syncscope.Acquire(t.Context(), syncscope.Scope{SourceType: "115", AccountID: 1, RemotePath: "/restored"})
		if err != nil {
			t.Fatal(err)
		}
		defer busy()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		_, release, err = models.AcquireSyncPathScope(ctx, sp.ID)
		if release != nil {
			release()
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("restore reused empty cached positions: %v", err)
		}
	})

	t.Run("invalidates_media_library_download_enabled_cache", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &models.MediaServerConfig{}, &models.DbDownloadTask{}}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(models.InvalidateMediaLibraryDownloadEnabledCache)
		models.InvalidateMediaLibraryDownloadEnabledCache()
		if err := conn.Create(&models.MediaServerConfig{
			BaseModel:       models.BaseModel{ID: 1},
			MediaServerType: models.MediaServerEmby,
			ServerURL:       "http://emby.disabled.invalid",
			APIKey:          "key-1",
			Enabled:         false,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.DbDownloadTask{
			BaseModel:         models.BaseModel{ID: 1},
			Source:            models.DownloadSourceEmbyMedia,
			SourceType:        models.SourceTypeEmbyMedia,
			MediaServerID:     "srv-1",
			MediaServerItemId: "item-1",
			Status:            models.DownloadStatusPending,
		}).Error; err != nil {
			t.Fatal(err)
		}
		// 预热下载启用态缓存：当前 Emby 关闭，应返回 0 条可运行任务。
		if pending := models.GetPendingDownloadTasks(10); len(pending) != 0 {
			t.Fatalf("Emby 关闭时不应返回媒体提取下载任务：len=%d", len(pending))
		}
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":          `{"id":1,"schema_version":75}` + "\n",
			"MediaServerConfig.json": `{"id":1,"media_server_type":"emby","server_url":"http://emby.enabled.invalid","api_key":"key-2","enabled":true}` + "\n",
			"DbDownloadTask.json":    `{"id":1,"source":"emby_media","source_type":"emby_media","media_server_id":"srv-1","media_server_item_id":"item-1","status":0}` + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("恢复启用 Emby 的归档失败：%v", err)
		}
		// 恢复提交后必须已自动失效下载启用态缓存，无需手动刷新即可立即看到新任务。
		if pending := models.GetPendingDownloadTasks(10); len(pending) != 1 || pending[0].ID != 1 {
			t.Fatalf("恢复后媒体库下载启用态缓存未失效：pending=%+v", pending)
		}
	})
}
