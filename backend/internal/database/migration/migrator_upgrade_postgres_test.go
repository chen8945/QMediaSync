//go:build integration

package migration

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

var migratorPostgresSchemaSeq atomic.Uint64

func openUpgradePostgresDB(t *testing.T, suffix string) (*gorm.DB, string) {
	t.Helper()
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN for an isolated PostgreSQL test database")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.User == nil || parsed.Host == "" {
		t.Fatal("QMS_TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	admin, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: dsn}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adminSQL.Close() })

	seq := migratorPostgresSchemaSeq.Add(1)
	schema := fmt.Sprintf("qms_v75_mig_%s_%d_%d_%d", suffix, os.Getpid(), time.Now().UnixNano(), seq)
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})

	query := parsed.Query()
	query.Set("search_path", schema)
	query.Set("application_name", schema)
	query.Set("statement_timeout", "30000")
	parsed.RawQuery = query.Encode()

	conn, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: parsed.String()}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)
	ctx, cancel := context.WithCancel(t.Context())
	conn = conn.WithContext(ctx)
	t.Cleanup(func() {
		cancel()
		if err := sqlDB.Close(); err != nil {
			t.Error(err)
		}
	})
	return conn, schema
}

func collectPostgresSchemaSnapshot(t *testing.T, conn *gorm.DB, schema string) (tables []string, colsByTable map[string][]string) {
	t.Helper()
	if err := conn.Raw(`
		SELECT table_name
		FROM information_schema.tables
		WHERE table_schema = ? AND table_type = 'BASE TABLE'
		ORDER BY table_name ASC`, schema).Scan(&tables).Error; err != nil {
		t.Fatalf("读取 PostgreSQL 表清单失败：%v", err)
	}
	colsByTable = make(map[string][]string, len(tables))
	for _, tbl := range tables {
		var cols []string
		if err := conn.Raw(`
			SELECT column_name
			FROM information_schema.columns
			WHERE table_schema = ? AND table_name = ?
			ORDER BY column_name ASC`, schema, tbl).Scan(&cols).Error; err != nil {
			t.Fatalf("读取 PostgreSQL 表 %s 列信息失败：%v", tbl, err)
		}
		slices.Sort(cols)
		colsByTable[tbl] = cols
	}
	return tables, colsByTable
}

func assertV75KeyIndexesPostgres(t *testing.T, conn *gorm.DB, schema string) {
	t.Helper()
	requiredIndexes := []string{models.AccountNameUniqueIndexName, models.AccountUserIDUniqueIndexName, models.ActiveDownloadTaskUniqueIndexName, models.ActiveUploadTaskUniqueIndexName, uploadTaskPendingSourceCleanupIndexName, directoryUploadProcessedTaskRuleIndexName, syncFileSiblingPathIndexName,
		syncFileNameIndexName,
		"idx_sync_files_v115_pick_code",
		"idx_sync_files_remote_object_id",
		strmGenerationQueueIndexName,
		strmGenerationActivePathNameIndexName,
		"idx_strm_generation_tasks_request_hash",
		"idx_strm_webhook_requests_idem_hash",
		"idx_notification_rules_channel_event",
		"idx_media_server_configs_type",
	}
	if runtime.GOOS == "windows" {
		requiredIndexes = append(requiredIndexes, syncFileLocalPathFoldIndexName)
	}
	var existing []string
	if err := conn.Raw(`
		SELECT indexname
		FROM pg_indexes
		WHERE schemaname = ?
		ORDER BY indexname ASC`, schema).Scan(&existing).Error; err != nil {
		t.Fatalf("读取 PostgreSQL 索引失败：%v", err)
	}
	for _, want := range requiredIndexes {
		if !slices.Contains(existing, want) {
			t.Fatalf("PostgreSQL 缺少必需的 v75 索引 %s，当前索引：%v", want, existing)
		}
	}
	for _, legacyIdx := range []string{
		"idx_account_name",
		"idx_account_user_id",
		"idx_db_download_tasks_active_target",
		"idx_db_upload_tasks_active_target",
		"idx_strm_generation_request_hash",
	} {
		if slices.Contains(existing, legacyIdx) {
			t.Fatalf("PostgreSQL 升级后不应残留旧版索引 %s", legacyIdx)
		}
	}
	// EnsureEmbySyncFileLookupIndexes 仅作用于 SQLite，PostgreSQL 不应创建这些 SQLite 专属索引。
	for _, sqliteOnlyIdx := range []string{
		syncFileSidecarLookupIndexName,
		syncFileDirectoryNameIndexName,
		syncFileDirectoryPickCodeIndexName,
		syncFileDirectoryRemoteObjectIndexName,
	} {
		if slices.Contains(existing, sqliteOnlyIdx) {
			t.Fatalf("PostgreSQL 不应存在 SQLite 专属索引 %s", sqliteOnlyIdx)
		}
	}
}

func TestMigratorV74ToV75FullLosslessPostgres(t *testing.T) {
	_, configDir := setupIsolatedUpgradeEnv(t)

	legacyYAML := `httpHost: ":12333"
db:
  engine: postgres
  postgresConfig:
    host: "pg.local"
    port: 5432
    user: "qms"
    password: "pg-secret-password"
    database: "qms_prod"
    ssl: true
    maxOpenConns: 25
    maxIdleConns: 10
jwtSecret: "test-pg-jwt-secret"
log:
  level: debug
  maxSizeMB: 25
  maxBackups: 9
  maxAgeDays: 14
  app: app.log
cacheSize: 67108864
trustedOrigins:
  - "https://ui.example"
authServer: "https://auth.custom"
newAuthServer: "https://newauth.custom"
baiDuPanAppId: "custom-bd-app"
emby302:
  images_original: true
  insecure_skip_verify: true
`
	cfgPath := filepath.Join(configDir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	jsDir := filepath.Join(configDir, "custom-js")
	cssDir := filepath.Join(configDir, "custom-css")
	if err := os.MkdirAll(jsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cssDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jsURLFile := filepath.Join(jsDir, "01-cdn.js")
	jsInlineFile := filepath.Join(jsDir, "02-inline.js")
	cssInlineFile := filepath.Join(cssDir, "01-theme.css")
	cssURLFile := filepath.Join(cssDir, "02-remote.css")
	for filePath, body := range map[string]string{
		jsURLFile:     "  https://cdn.example/plugin.js  \n",
		jsInlineFile:  "console.log('hello');\n",
		cssInlineFile: "body { background: #111; }\n",
		cssURLFile:    "http://cdn.example/theme.css",
	} {
		if err := os.WriteFile(filePath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	conn, schema := openUpgradePostgresDB(t, "full")
	db.Db = conn
	expected := seedFullV74UpgradeFixture(t, conn)

	// 在同一 schema 内创建非 QMediaSync 同库共存表及其唯一索引，验证 pgDropOldNonConstraintIndexes 不得误删。
	if err := conn.Exec(`CREATE TABLE external_colocated_table (id BIGSERIAL PRIMARY KEY, code TEXT NOT NULL)`).Error; err != nil {
		t.Fatalf("创建共存外部测试表失败：%v", err)
	}
	if err := conn.Exec(`CREATE UNIQUE INDEX idx_external_colocated_table_code ON external_colocated_table (code)`).Error; err != nil {
		t.Fatalf("创建共存外部测试表唯一索引失败：%v", err)
	}

	if err := Migrate(); err != nil {
		t.Fatalf("v74 -> v75 PostgreSQL 升级失败：%v", err)
	}

	assertV74ToV75FullLossless(t, conn, expected)
	assertV75KeyIndexesPostgres(t, conn, schema)

	var colocatedIdxCount int64
	if err := conn.Raw(`
		SELECT COUNT(*)
		FROM pg_indexes
		WHERE schemaname = ? AND tablename = 'external_colocated_table' AND indexname = 'idx_external_colocated_table_code'`,
		schema,
	).Scan(&colocatedIdxCount).Error; err != nil || colocatedIdxCount != 1 {
		t.Fatalf("共享 schema 中非 QMediaSync 表的索引 idx_external_colocated_table_code 遭到误删：count=%d err=%v", colocatedIdxCount, err)
	}

	for _, filePath := range []string{jsURLFile, jsInlineFile, cssInlineFile, cssURLFile} {
		if !helpers.PathExists(filePath) {
			t.Fatalf("PostgreSQL 迁移不应删除原磁盘自定义资源文件：%s", filePath)
		}
	}

	rewritten, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("读取收敛后 config.yaml 失败：%v", err)
	}
	rewrittenText := string(rewritten)
	for _, strippedKey := range []string{"cacheSize", "trustedOrigins", "emby302", "authServer", "newAuthServer", "baiDuPanAppId", "maxSizeMB", "maxBackups", "maxAgeDays"} {
		if strings.Contains(rewrittenText, strippedKey) {
			t.Fatalf("收敛后 config.yaml 不应再保留 A 类字段 %s：\n%s", strippedKey, rewrittenText)
		}
	}
	var converged helpers.Config
	if err := yaml.Unmarshal(rewritten, &converged); err != nil {
		t.Fatalf("解析收敛后 PostgreSQL config.yaml 失败：%v\n%s", err, rewrittenText)
	}
	if converged.HttpHost != ":12333" ||
		converged.JwtSecret != "test-pg-jwt-secret" ||
		converged.Db.Engine != helpers.DbEnginePostgres ||
		converged.Db.PostgresConfig.Host != "pg.local" ||
		converged.Db.PostgresConfig.Port != 5432 ||
		converged.Db.PostgresConfig.User != "qms" ||
		converged.Db.PostgresConfig.Password != "pg-secret-password" ||
		converged.Db.PostgresConfig.Database != "qms_prod" ||
		!converged.Db.PostgresConfig.SSL ||
		converged.Db.PostgresConfig.MaxOpenConns != 25 ||
		converged.Db.PostgresConfig.MaxIdleConns != 10 {
		t.Fatalf("收敛后 PostgreSQL config.yaml 引导配置字段受损：%+v\n%s", converged, rewrittenText)
	}

	// 验证重复执行 Migrate() 幂等
	if err := Migrate(); err != nil {
		t.Fatalf("PostgreSQL 升级后重复调用 Migrate() 失败：%v", err)
	}

	// 验证 PostgreSQL 序列已修复，后续新插入记录不发生主键冲突
	newAcc := models.Account{Name: "pg-post-upgrade-acc", SourceType: models.SourceType115, UserId: "pg-post-uid-115"}
	if err := conn.Create(&newAcc).Error; err != nil || newAcc.ID <= 3 {
		t.Fatalf("PostgreSQL 升级后插入新账号失败或序列未修复：acc=%+v err=%v", newAcc, err)
	}
	newCh := models.NotificationChannel{ChannelType: "bark", ChannelName: "pg-post-bark", IsEnabled: true}
	if err := conn.Create(&newCh).Error; err != nil || newCh.ID <= 5 {
		t.Fatalf("PostgreSQL 升级后插入新通知渠道失败或序列未修复：ch=%+v err=%v", newCh, err)
	}
}

func TestMigratorV74ToV75SchemaAndDefaultEquivalencePostgres(t *testing.T) {
	setupIsolatedUpgradeEnv(t)

	// 1. 全新 InitDB() PostgreSQL 库
	freshConn, freshSchema := openUpgradePostgresDB(t, "fresh")
	db.Db = freshConn
	if err := Migrate(); err != nil {
		t.Fatalf("PostgreSQL 全新 v75 InitDB 失败：%v", err)
	}
	freshTables, freshCols := collectPostgresSchemaSnapshot(t, freshConn, freshSchema)
	if len(freshTables) != 54 {
		t.Fatalf("PostgreSQL 全新 v75 表数量 = %d，期望 54；表列表：%v", len(freshTables), freshTables)
	}
	assertV75KeyIndexesPostgres(t, freshConn, freshSchema)

	// 2. 完整 54 表 v74 PostgreSQL 库升级到 v75
	upgradedConn, upgradedSchema := openUpgradePostgresDB(t, "upgraded")
	db.Db = upgradedConn
	createCompleteV74Schema(t, upgradedConn)
	if err := upgradedConn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := upgradedConn.Create(&v74ScrapeSettings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(); err != nil {
		t.Fatalf("PostgreSQL v74 -> v75 升级失败：%v", err)
	}
	upgradedTables, upgradedCols := collectPostgresSchemaSnapshot(t, upgradedConn, upgradedSchema)
	assertV75KeyIndexesPostgres(t, upgradedConn, upgradedSchema)

	// 3. 逐表逐列对比
	if !slices.Equal(freshTables, upgradedTables) {
		t.Fatalf("PostgreSQL 表集合不等价：\nInitDB (%d): %v\nv74->v75 (%d): %v", len(freshTables), freshTables, len(upgradedTables), upgradedTables)
	}
	for _, tbl := range freshTables {
		if !slices.Equal(freshCols[tbl], upgradedCols[tbl]) {
			t.Fatalf("PostgreSQL 表 %s 列集合不等价：\nInitDB:   %v\nv74->v75: %v", tbl, freshCols[tbl], upgradedCols[tbl])
		}
	}

	// 验证 scrape_paths 与 notification_* 转换后列的 column_default 与 InitDB 一致（无残留 DEFAULT 0）。
	for _, check := range []struct {
		table string
		cols  []string
	}{
		{"scrape_paths", []string{"last_cron_run_at", "next_cron_run_at"}},
		{"notification_channels", []string{"created_at", "updated_at"}},
		{"telegram_channel_configs", []string{"created_at", "updated_at"}},
		{"meo_w_channel_configs", []string{"created_at", "updated_at"}},
		{"bark_channel_configs", []string{"created_at", "updated_at"}},
		{"server_chan_channel_configs", []string{"created_at", "updated_at"}},
		{"custom_webhook_channel_configs", []string{"created_at", "updated_at"}},
		{"notification_rules", []string{"created_at", "updated_at"}},
	} {
		for _, col := range check.cols {
			var freshDefault, upgradedDefault *string
			if err := freshConn.Raw(`SELECT column_default FROM information_schema.columns WHERE table_schema = ? AND table_name = ? AND column_name = ?`, freshSchema, check.table, col).Scan(&freshDefault).Error; err != nil {
				t.Fatal(err)
			}
			if err := upgradedConn.Raw(`SELECT column_default FROM information_schema.columns WHERE table_schema = ? AND table_name = ? AND column_name = ?`, upgradedSchema, check.table, col).Scan(&upgradedDefault).Error; err != nil {
				t.Fatal(err)
			}
			if (freshDefault == nil) != (upgradedDefault == nil) || (freshDefault != nil && *freshDefault != *upgradedDefault) {
				t.Fatalf("PostgreSQL %s.%s column_default 不等价：InitDB=%v v74->v75=%v", check.table, col, freshDefault, upgradedDefault)
			}
		}
	}

	// 4. 默认 Settings 与 ScrapeSettings 新增默认值等价
	var freshSettings, upgradedSettings models.Settings
	if err := freshConn.First(&freshSettings).Error; err != nil {
		t.Fatal(err)
	}
	if err := upgradedConn.First(&upgradedSettings).Error; err != nil {
		t.Fatal(err)
	}
	if freshSettings.LogLevel != upgradedSettings.LogLevel ||
		freshSettings.LogMaxSizeBytes != upgradedSettings.LogMaxSizeBytes ||
		freshSettings.LogMaxBackups != upgradedSettings.LogMaxBackups ||
		freshSettings.LogMaxAgeDays != upgradedSettings.LogMaxAgeDays ||
		freshSettings.BaiduPanApiQPS != upgradedSettings.BaiduPanApiQPS ||
		freshSettings.UploadRapidWaitTimeoutSeconds != upgradedSettings.UploadRapidWaitTimeoutSeconds ||
		freshSettings.UploadRapidWaitIntervalSeconds != upgradedSettings.UploadRapidWaitIntervalSeconds ||
		freshSettings.UploadRapidWaitMaxIntervalSeconds != upgradedSettings.UploadRapidWaitMaxIntervalSeconds ||
		freshSettings.UploadRapidWaitMaxAttempts != upgradedSettings.UploadRapidWaitMaxAttempts ||
		freshSettings.TrustedProxiesJSON != upgradedSettings.TrustedProxiesJSON ||
		freshSettings.AutoCheckUpdate != upgradedSettings.AutoCheckUpdate ||
		freshSettings.AutoUpdate != upgradedSettings.AutoUpdate ||
		freshSettings.UpdateCheckCron != upgradedSettings.UpdateCheckCron {
		t.Fatalf("PostgreSQL Settings 新增默认值不等价：\nfresh:    %+v\nupgraded: %+v", freshSettings, upgradedSettings)
	}

	var freshScrape, upgradedScrape models.ScrapeSettings
	if err := freshConn.First(&freshScrape).Error; err != nil {
		t.Fatal(err)
	}
	if err := upgradedConn.First(&upgradedScrape).Error; err != nil {
		t.Fatal(err)
	}
	if freshScrape.AIProtocol != "openai_chat" || upgradedScrape.AIProtocol != "openai_chat" || freshScrape.AIEnableProxy || upgradedScrape.AIEnableProxy {
		t.Fatalf("PostgreSQL ScrapeSettings 默认值不等价：fresh=%+v upgraded=%+v", freshScrape, upgradedScrape)
	}
}

func TestMigratorV74ToV75RollbackAtomicityPostgres(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn, _ := openUpgradePostgresDB(t, "rollback")
	testV74ToV75RollbackAtomicity(t, conn)
}

func TestMigratorOnlineUpgradeFloorAndNewerVersionPostgres(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	testOnlineUpgradeFloorAndNewerVersion(t, func(t *testing.T, suffix string) *gorm.DB {
		conn, _ := openUpgradePostgresDB(t, "floor_"+suffix)
		return conn
	})
}

func TestMigratorRestoreSchemaCreatesAll54TablesAndV75IndexesPostgres(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn, schema := openUpgradePostgresDB(t, "restore")
	if err := CreateRestoreSchema(conn, models.AllTables); err != nil {
		t.Fatalf("PostgreSQL CreateRestoreSchema 失败：%v", err)
	}
	if err := EnsureRestoreIndexes(conn, models.AllTables); err != nil {
		t.Fatalf("PostgreSQL EnsureRestoreIndexes 失败：%v", err)
	}
	tables, _ := collectPostgresSchemaSnapshot(t, conn, schema)
	if len(tables) != 54 {
		t.Fatalf("PostgreSQL CreateRestoreSchema 表数量 = %d，期望 54；表清单：%v", len(tables), tables)
	}
	assertV75KeyIndexesPostgres(t, conn, schema)
}

func TestMigratorV74ToV75UnitsSizesDeadColsAndSignaturesPostgres(t *testing.T) {
	testV74ToV75UnitsSizesDeadColsAndSignatures(t, func(t *testing.T, suffix string) *gorm.DB {
		conn, _ := openUpgradePostgresDB(t, "units_"+suffix)
		return conn
	})
}

func TestMigratorV74ToV75OverflowRollbackAtomicityPostgres(t *testing.T) {
	testV74ToV75OverflowRollbackAtomicity(t, func(t *testing.T, suffix string) *gorm.DB {
		conn, _ := openUpgradePostgresDB(t, suffix)
		return conn
	})
}

func TestMigratorV74ToV75EmbyFrozenEvidenceAndIdentityClosurePostgres(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn, _ := openUpgradePostgresDB(t, "emby_closure")
	testV74ToV75EmbyFrozenEvidenceAndIdentityClosure(t, conn)
}

func TestMigratorV74ToV75UploadSubsecondMtimeRecoveryPostgres(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn, _ := openUpgradePostgresDB(t, "upload_subsec")
	testV74ToV75UploadSubsecondMtimeRecovery(t, conn)
}
