package migration

import (
	"errors"
	"io"
	"log"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type freshInitializationFailure struct {
	name      string
	operation string
	model     any
	sql       string
	skip      int
}

func freshInitializationFailures() []freshInitializationFailure {
	return []freshInitializationFailure{
		{name: "late_table", operation: "raw", sql: `CREATE TABLE`, model: &models.EmbyWebhookTarget{}},
		{name: "required_index", operation: "raw", sql: "idx_sync_files_sibling_path"},
		{name: "transfer_index", operation: "raw", sql: models.ActiveUploadTaskUniqueIndexName},
		{name: "queue_index", operation: "raw", sql: strmGenerationQueueIndexName},
		{name: "strm_active_path_index", operation: "raw", sql: strmGenerationActivePathNameIndexName},
		{name: "pending_cleanup_index", operation: "raw", sql: uploadTaskPendingSourceCleanupIndexName},
		{name: "processed_task_rule_index", operation: "raw", sql: directoryUploadProcessedTaskRuleIndexName},
		{name: "settings_query", operation: "query", model: &models.Settings{}},
		{name: "settings_save", operation: "create", model: &models.Settings{}},
		{name: "scrape_query", operation: "query", model: &models.ScrapeSettings{}},
		{name: "scrape_save", operation: "create", model: &models.ScrapeSettings{}},
		{name: "movie_category", operation: "create", model: &models.MovieCategory{}, skip: 1},
		{name: "tv_category", operation: "create", model: &models.TvShowCategory{}, skip: 7},
		{name: "media_server_config", operation: "create", model: &models.MediaServerConfig{}},
		{name: "version_save", operation: "version", model: &models.Migrator{}},
	}
}

func TestMigrateFreshSQLiteRollsBackAndRetries(t *testing.T) {
	for _, failure := range freshInitializationFailures() {
		t.Run(failure.name, func(t *testing.T) {
			reopen := setupFreshInitializationSQLite(t)
			testFreshInitializationFailure(t, db.Db, reopen, failure)
		})
	}
}

func TestMigrateFreshSQLiteDefaultsAndRepeatedStartup(t *testing.T) {
	setupFreshInitializationSQLite(t)
	if err := Migrate(); err != nil {
		t.Fatal(err)
	}
	assertFreshInitializationDefaults(t, db.Db)
	assertFreshInitializationPreservesSettings(t, db.Db)
}

func TestBatchCreateTableKeepsRepairContinuation(t *testing.T) {
	setupFreshInitializationSQLite(t)
	_, injected, _ := failFreshInitialization(t, db.Db, freshInitializationFailure{
		name: "late_table", operation: "raw", sql: "CREATE TABLE", model: &models.EmbyWebhookTarget{},
	})
	if err := BatchCreateTable(); err == nil || !strings.Contains(err.Error(), "INITDB_FAILURE") || !*injected {
		t.Fatalf("repair did not report the table failure: %v", err)
	}
	if !db.Db.Migrator().HasTable(&models.NotificationRule{}) || db.Db.Migrator().HasTable(&models.EmbyWebhookTarget{}) {
		t.Fatal("repair no longer attempts tables after a failure")
	}
}

func TestInitScrapeSettingKeepsLegacyFailureContinuation(t *testing.T) {
	setupFreshInitializationSQLite(t)
	if err := db.Db.AutoMigrate(&models.ScrapeSettings{}, &models.MovieCategory{}, &models.TvShowCategory{}); err != nil {
		t.Fatal(err)
	}
	_, injected, _ := failFreshInitialization(t, db.Db, freshInitializationFailure{
		name: "movie_category", operation: "create", model: &models.MovieCategory{}, skip: 1,
	})
	models.InitScrapeSetting()
	if !*injected {
		t.Fatal("did not reach legacy category failure")
	}
	var names []string
	if err := db.Db.Model(&models.MovieCategory{}).Order("id").Pluck("name", &names).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(names, []string{"外语电影", "动画电影"}) {
		t.Fatalf("legacy initialization did not continue after failed category: %v", names)
	}
	var count int64
	if err := db.Db.Model(&models.TvShowCategory{}).Count(&count).Error; err != nil || count != 8 {
		t.Fatalf("legacy initialization skipped later categories: count=%d err=%v", count, err)
	}
}

func setupFreshInitializationSQLite(t *testing.T) func() *gorm.DB {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "fresh.db")
	previousDB, previousLogger := db.Db, helpers.AppLogger
	var conn *gorm.DB
	open := func() *gorm.DB {
		if conn != nil {
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := sqlDB.Close(); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		conn, err = gorm.Open(sqlite.Open(filename+"?_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)"), &gorm.Config{SkipDefaultTransaction: true, Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := conn.DB()
		if err != nil {
			t.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(1)
		db.Db = conn
		return conn
	}
	open()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		sqlDB, err := conn.DB()
		if err != nil {
			t.Error(err)
		} else if err := sqlDB.Close(); err != nil {
			t.Error(err)
		}
		db.Db, helpers.AppLogger = previousDB, previousLogger
	})
	return open
}

func testFreshInitializationFailure(t *testing.T, conn *gorm.DB, reopen func() *gorm.DB, failure freshInitializationFailure) {
	t.Helper()
	var output strings.Builder
	previousLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previousLogger })
	remove, injected, expected := failFreshInitialization(t, conn, failure)
	err := Migrate()
	if failure.operation == "raw" {
		if err == nil || !strings.Contains(err.Error(), "INITDB_FAILURE") {
			t.Fatalf("lost original database initialization error: %v", err)
		}
	} else if !errors.Is(err, expected) {
		t.Fatalf("lost initialization error: got=%v want=%v", err, expected)
	}
	if !*injected {
		t.Fatal("did not reach injected initialization failure")
	}
	assertFreshInitializationRolledBack(t, conn)
	if strings.Contains(output.String(), "已完成数据库初始化") || strings.Contains(output.String(), "已默认添加") || strings.Contains(output.String(), "初始化数据库版本表，当前版本") {
		t.Fatalf("failed initialization logged success: %s", output.String())
	}
	remove()
	conn = reopen()
	assertFreshInitializationRolledBack(t, conn)
	if err := Migrate(); err != nil {
		t.Fatal(err)
	}
	assertFreshInitializationDefaults(t, conn)
	assertFreshInitializationPreservesSettings(t, conn)
}

func failFreshInitialization(t *testing.T, conn *gorm.DB, failure freshInitializationFailure) (func(), *bool, error) {
	t.Helper()
	injected := false
	expected := errors.New("injected initialization failure: " + failure.name)
	hits := 0
	callback := func(tx *gorm.DB) {
		if failure.operation == "raw" {
			query := tx.Statement.SQL.String()
			if !strings.Contains(query, failure.sql) || failure.model != nil && !strings.Contains(query, models.GetTableName(failure.model)) {
				return
			}
		} else if tx.Statement.Table != models.GetTableName(failure.model) {
			return
		}
		hits++
		if hits != failure.skip+1 {
			return
		}
		injected = true
		if failure.operation == "raw" {
			tx.Statement.SQL.WriteString(" INITDB_FAILURE")
		} else {
			tx.AddError(expected)
		}
	}
	operations := []string{failure.operation}
	if failure.operation == "version" {
		operations = []string{"create", "update"}
	}
	removers := []func(){}
	for _, operation := range operations {
		processor := conn.Callback().Raw()
		switch operation {
		case "create":
			processor = conn.Callback().Create()
		case "update":
			processor = conn.Callback().Update()
		case "query":
			processor = conn.Callback().Query()
		}
		const name = "test:fresh_initialization_failure"
		if err := processor.Before("gorm:"+operation).Register(name, callback); err != nil {
			t.Fatal(err)
		}
		removed := false
		removers = append(removers, func() {
			if !removed {
				if err := processor.Remove(name); err != nil {
					t.Error(err)
				}
				removed = true
			}
		})
	}
	remove := func() {
		for _, remove := range removers {
			remove()
		}
	}
	t.Cleanup(remove)
	return remove, &injected, expected
}

func assertFreshInitializationRolledBack(t *testing.T, conn *gorm.DB) {
	t.Helper()
	tables := []string{}
	for _, model := range models.AllTables {
		if conn.Migrator().HasTable(model) {
			tables = append(tables, models.GetTableName(model))
		}
	}
	if len(tables) != 0 {
		t.Fatalf("failed fresh initialization retained tables: %v", tables)
	}
}

func assertFreshInitializationDefaults(t *testing.T, conn *gorm.DB) {
	t.Helper()
	assertEmbyMigrationVersion(t, conn, models.MaxVersionCode)
	for _, model := range models.AllTables {
		if !conn.Migrator().HasTable(model) {
			t.Fatalf("missing initialized table %s", models.GetTableName(model))
		}
	}
	for _, entry := range []struct {
		model any
		count int64
	}{
		{&models.Migrator{}, 1}, {&models.Settings{}, 1}, {&models.ScrapeSettings{}, 1}, {&models.MovieCategory{}, 3},
		{&models.TvShowCategory{}, 8}, {&models.MediaServerConfig{}, 2}, {&models.User{}, 0},
	} {
		var count int64
		if err := conn.Model(entry.model).Count(&count).Error; err != nil || count != entry.count {
			t.Fatalf("initial %T count=%d want=%d err=%v", entry.model, count, entry.count, err)
		}
	}
	var movies []models.MovieCategory
	var tvShows []models.TvShowCategory
	if err := conn.Order("id").Find(&movies).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Order("id").Find(&tvShows).Error; err != nil {
		t.Fatal(err)
	}
	if movies[0].ID != 1 || tvShows[0].ID != 1 {
		t.Fatalf("default protected category IDs changed: movie=%d tv=%d", movies[0].ID, tvShows[0].ID)
	}
	for i := range movies {
		movies[i].BaseModel = models.BaseModel{}
	}
	for i := range tvShows {
		tvShows[i].BaseModel = models.BaseModel{}
	}
	wantMovies := []models.MovieCategory{
		{Name: "外语电影", GenreIds: "[]", Language: "[]"},
		{Name: "华语电影", GenreIds: "[]", Language: `["zh", "cn", "bo","za"]`},
		{Name: "动画电影", GenreIds: "[16]"},
	}
	wantTVShows := []models.TvShowCategory{
		{Name: "其他剧"},
		{Name: "国产剧", Countries: `["CN","TW", "HK", "MO"]`},
		{Name: "欧美剧", Countries: `["US","GB", "DE", "FR", "ES", "IT", "PT", "RU", "UA"]`},
		{Name: "日韩泰剧", Countries: `["JP","KR", "KP", "TH", "IN", "SG"]`},
		{Name: "国漫", GenreIds: "[16]", Countries: `["CN","TW", "HK","MO"]`},
		{Name: "日番", GenreIds: "[16]", Countries: `["JP"]`},
		{Name: "综艺", GenreIds: "[10764, 10767]"},
		{Name: "纪录片", GenreIds: "[99]"},
	}
	if !reflect.DeepEqual(movies, wantMovies) || !reflect.DeepEqual(tvShows, wantTVShows) {
		t.Fatalf("changed default categories or order: movies=%+v tv=%+v", movies, tvShows)
	}
	assertSyncFileLookupIndexes(t)
	assertSQLiteEmbyLookupIndexes(t, conn)
	if !conn.Migrator().HasIndex(&models.DbUploadTask{}, models.ActiveUploadTaskUniqueIndexName) {
		t.Fatal("missing required upload uniqueness index")
	}
	if !conn.Migrator().HasIndex(&models.DbUploadTask{}, uploadTaskPendingSourceCleanupIndexName) {
		t.Fatal("missing required pending source cleanup index")
	}
	if !conn.Migrator().HasIndex(&models.DirectoryUploadProcessedFile{}, directoryUploadProcessedTaskRuleIndexName) {
		t.Fatal("missing required directory upload processed task-rule index")
	}
	if !conn.Migrator().HasIndex(&models.StrmGenerationTask{}, strmGenerationQueueIndexName) {
		t.Fatal("missing required queue index")
	}
	if !conn.Migrator().HasIndex(&models.StrmGenerationTask{}, strmGenerationActivePathNameIndexName) {
		t.Fatal("missing required active strm path-name index")
	}
}

func assertFreshInitializationPreservesSettings(t *testing.T, conn *gorm.DB) {
	t.Helper()
	if err := conn.Model(&models.Settings{}).Where("id > 0").Update("cron_expression", "saved-user-cron").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", "http://saved.invalid").Error; err != nil {
		t.Fatal(err)
	}
	models := []any{&models.Settings{}, &models.ScrapeSettings{}, &models.MovieCategory{}, &models.TvShowCategory{}, &models.MediaServerConfig{}, &models.Migrator{}}
	before := make([]any, len(models))
	for i, model := range models {
		before[i] = reflect.New(reflect.SliceOf(reflect.Indirect(reflect.ValueOf(model)).Type())).Interface()
		if err := conn.Order("id").Find(before[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := Migrate(); err != nil {
			t.Fatal(err)
		}
		for i, model := range models {
			after := reflect.New(reflect.SliceOf(reflect.Indirect(reflect.ValueOf(model)).Type())).Interface()
			if err := conn.Order("id").Find(after).Error; err != nil || !reflect.DeepEqual(before[i], after) {
				t.Fatalf("repeated startup changed %T: before=%+v after=%+v err=%v", model, before[i], after, err)
			}
		}
	}
}
