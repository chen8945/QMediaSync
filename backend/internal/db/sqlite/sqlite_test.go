package sqlite

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestNormalizeDSN(t *testing.T) {
	cases := []struct {
		name string
		dsn  string
		want string
	}{
		{
			name: "empty",
			dsn:  "",
			want: "",
		},
		{
			name: "in-memory",
			dsn:  ":memory:",
			want: ":memory:?_time_format=sqlite&_pragma=busy_timeout(5000)",
		},
		{
			name: "plain path",
			dsn:  "/tmp/qmediasync/data.db",
			want: "/tmp/qmediasync/data.db?_time_format=sqlite&_pragma=busy_timeout(5000)",
		},
		{
			name: "plain path with hash is not fragment",
			dsn:  `C:\tmp\data #1.db`,
			want: `C:\tmp\data #1.db?_time_format=sqlite&_pragma=busy_timeout(5000)`,
		},
		{
			name: "file URI preserves raw encoding and strips fragment",
			dsn:  "file:/tmp/my%20dir/data%3F1.db#frag",
			want: "file:/tmp/my%20dir/data%3F1.db?_time_format=sqlite&_pragma=busy_timeout(5000)",
		},
		{
			name: "file URI with existing query strips fragment",
			dsn:  "file:/tmp/my%20dir/data%3F1.db?mode=ro#frag",
			want: "file:/tmp/my%20dir/data%3F1.db?mode=ro&_time_format=sqlite&_pragma=busy_timeout(5000)",
		},
		{
			name: "file URI already normalized still strips fragment",
			dsn:  "file:/tmp/data.db?_time_format=sqlite&_pragma=busy_timeout(10000)#frag",
			want: "file:/tmp/data.db?_time_format=sqlite&_pragma=busy_timeout(10000)",
		},
		{
			name: "file memory URI strips fragment",
			dsn:  "file::memory:#frag",
			want: "file::memory:?_time_format=sqlite&_pragma=busy_timeout(5000)",
		},
		{
			name: "file URI read-only with query_only pragma",
			dsn:  "file:/tmp/data.db?mode=ro&_pragma=query_only(1)",
			want: "file:/tmp/data.db?mode=ro&_pragma=query_only(1)&_time_format=sqlite&_pragma=busy_timeout(5000)",
		},
		{
			name: "explicit _pragma=busy_timeout(10000) preserved",
			dsn:  "/tmp/data.db?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)",
			want: "/tmp/data.db?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_time_format=sqlite",
		},
		{
			name: "explicit percent-encoded uppercase busy_timeout pragma preserved",
			dsn:  "file:/tmp/data.db?_pragma=%20BUSY_TIMEOUT%2810000%29&mode=rw",
			want: "file:/tmp/data.db?_pragma=%20BUSY_TIMEOUT%2810000%29&mode=rw&_time_format=sqlite",
		},
		{
			name: "explicit _busy_timeout preserved",
			dsn:  "/tmp/data.db?_busy_timeout=2000",
			want: "/tmp/data.db?_busy_timeout=2000&_time_format=sqlite",
		},
		{
			name: "explicit _timeout preserved",
			dsn:  "/tmp/data.db?_timeout=2000",
			want: "/tmp/data.db?_timeout=2000&_time_format=sqlite",
		},
		{
			name: "explicit _time_format=datetime preserved",
			dsn:  "/tmp/data.db?_time_format=datetime",
			want: "/tmp/data.db?_time_format=datetime&_pragma=busy_timeout(5000)",
		},
		{
			name: "already normalized is unchanged",
			dsn:  "/tmp/data.db?_time_format=sqlite&_pragma=busy_timeout(10000)",
			want: "/tmp/data.db?_time_format=sqlite&_pragma=busy_timeout(10000)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeDSN(tc.dsn)
			if got != tc.want {
				t.Fatalf("NormalizeDSN(%q) = %q, want %q", tc.dsn, got, tc.want)
			}
			// 再次规范化必须幂等。
			if again := NormalizeDSN(got); again != got {
				t.Fatalf("NormalizeDSN 非幂等：first=%q second=%q", got, again)
			}
		})
	}
}

func TestDialectorBusyTimeoutDefaultsAndOverride(t *testing.T) {
	openAndCheck := func(t *testing.T, dsn string, wantTimeout int) {
		t.Helper()
		conn, err := gorm.Open(Open(dsn), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			t.Fatalf("打开 SQLite 失败 (%q)：%v", dsn, err)
		}
		sqlDB, err := conn.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })

		var got int
		if err := conn.Raw("PRAGMA busy_timeout").Scan(&got).Error; err != nil {
			t.Fatal(err)
		}
		if got != wantTimeout {
			t.Fatalf("DSN %q 的 busy_timeout = %d, want %d", dsn, got, wantTimeout)
		}
	}

	openAndCheck(t, ":memory:", 5000)
	openAndCheck(t, ":memory:?_pragma=busy_timeout(10000)", 10000)
	openAndCheck(t, ":memory:?_busy_timeout=2000", 2000)
}

func TestFileURIFragmentRoundtrip(t *testing.T) {
	t.Run("file::memory:#frag", func(t *testing.T) {
		conn, err := gorm.Open(Open("file::memory:#frag"), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			t.Fatalf("打开 file::memory:#frag 失败：%v", err)
		}
		sqlDB, err := conn.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })

		var one int
		if err := conn.Raw("SELECT 1").Scan(&one).Error; err != nil || one != 1 {
			t.Fatalf("查询 file::memory:#frag 失败：one=%d err=%v", one, err)
		}
		var timeout int
		if err := conn.Raw("PRAGMA busy_timeout").Scan(&timeout).Error; err != nil || timeout != 5000 {
			t.Fatalf("file::memory:#frag busy_timeout 异常：got=%d err=%v", timeout, err)
		}
	})

	t.Run("file temp db with fragment", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "fragment_test.db")
		seedConn, err := gorm.Open(Open(dbPath), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			t.Fatalf("创建测试 SQLite 文件失败：%v", err)
		}
		if err := seedConn.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, val TEXT)").Error; err != nil {
			t.Fatal(err)
		}
		if err := seedConn.Exec("INSERT INTO items (id, val) VALUES (1, 'hello')").Error; err != nil {
			t.Fatal(err)
		}
		seedSQL, err := seedConn.DB()
		if err != nil {
			t.Fatal(err)
		}
		if err := seedSQL.Close(); err != nil {
			t.Fatal(err)
		}

		uriPath := "/" + strings.TrimPrefix(filepath.ToSlash(dbPath), "/")
		dsns := []struct {
			name string
			dsn  string
		}{
			{
				name: "file URI without query",
				dsn:  (&url.URL{Scheme: "file", Path: uriPath, Fragment: "frag"}).String(),
			},
			{
				name: "file URI mode=ro",
				dsn:  (&url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro", Fragment: "frag"}).String(),
			},
			{
				name: "file URI already normalized with fragment",
				dsn:  (&url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro&_time_format=sqlite&_pragma=busy_timeout(5000)", Fragment: "frag"}).String(),
			},
		}

		for _, tc := range dsns {
			t.Run(tc.name, func(t *testing.T) {
				conn, err := gorm.Open(Open(tc.dsn), &gorm.Config{
					Logger: logger.Default.LogMode(logger.Silent),
				})
				if err != nil {
					t.Fatalf("打开 %q 失败：%v", tc.dsn, err)
				}
				sqlDB, err := conn.DB()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = sqlDB.Close() })

				var val string
				if err := conn.Raw("SELECT val FROM items WHERE id = 1").Scan(&val).Error; err != nil || val != "hello" {
					t.Fatalf("查询 %q 失败：val=%q err=%v", tc.dsn, val, err)
				}
			})
		}
	})
}

func TestErrorTranslation(t *testing.T) {
	conn, err := gorm.Open(Open(":memory:"), &gorm.Config{
		Logger:         logger.Default.LogMode(logger.Silent),
		TranslateError: true,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败：%v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := conn.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		t.Fatal(err)
	}

	type parentRecord struct {
		ID   uint   `gorm:"primaryKey;autoIncrement:false"`
		Code string `gorm:"uniqueIndex"`
	}
	type childRecord struct {
		ID       uint `gorm:"primaryKey"`
		ParentID uint `gorm:"not null"`
	}
	if err := conn.AutoMigrate(&parentRecord{}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(`CREATE TABLE child_records (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		parent_id INTEGER NOT NULL,
		FOREIGN KEY (parent_id) REFERENCES parent_records(id)
	)`).Error; err != nil {
		t.Fatal(err)
	}

	if err := conn.Create(&parentRecord{ID: 1, Code: "A001"}).Error; err != nil {
		t.Fatalf("首次插入父记录失败：%v", err)
	}

	// UNIQUE 约束冲突 -> gorm.ErrDuplicatedKey
	if err := conn.Create(&parentRecord{ID: 2, Code: "A001"}).Error; !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("UNIQUE 冲突应翻译为 gorm.ErrDuplicatedKey，实际为：%v", err)
	}

	// PRIMARY KEY 约束冲突 -> gorm.ErrDuplicatedKey
	if err := conn.Create(&parentRecord{ID: 1, Code: "A002"}).Error; !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("PRIMARY KEY 冲突应翻译为 gorm.ErrDuplicatedKey，实际为：%v", err)
	}

	// FOREIGN KEY 约束冲突 -> gorm.ErrForeignKeyViolated
	if err := conn.Create(&childRecord{ParentID: 999}).Error; !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Fatalf("FOREIGN KEY 冲突应翻译为 gorm.ErrForeignKeyViolated，实际为：%v", err)
	}

	// 验证 Dialector.Translate 可穿透包装错误。
	rawConn, err := gorm.Open(Open(":memory:"), &gorm.Config{
		Logger:         logger.Default.LogMode(logger.Silent),
		TranslateError: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	rawSQL, _ := rawConn.DB()
	t.Cleanup(func() { _ = rawSQL.Close() })
	if err := rawConn.AutoMigrate(&parentRecord{}); err != nil {
		t.Fatal(err)
	}
	_ = rawConn.Create(&parentRecord{ID: 1, Code: "DUP"}).Error
	rawErr := rawConn.Create(&parentRecord{ID: 2, Code: "DUP"}).Error
	if rawErr == nil {
		t.Fatal("期望原始 UNIQUE 冲突错误")
	}
	translated := (Dialector{}).Translate(fmt.Errorf("wrapped: %w", rawErr))
	if !errors.Is(translated, gorm.ErrDuplicatedKey) {
		t.Fatalf("包装后的 SQLite UNIQUE 错误应翻译为 gorm.ErrDuplicatedKey，实际为：%v", translated)
	}
}

func TestMigratorBasicOperations(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "migrator.db")
	conn, err := gorm.Open(Open(dbPath), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败：%v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	type migratorSample struct {
		ID    uint   `gorm:"primaryKey"`
		Title string `gorm:"index:idx_sample_title"`
		Extra string
	}

	m := conn.Migrator()
	if m.HasTable(&migratorSample{}) {
		t.Fatal("建表前 HasTable 应为 false")
	}
	if err := m.AutoMigrate(&migratorSample{}); err != nil {
		t.Fatalf("AutoMigrate 失败：%v", err)
	}
	if !m.HasTable(&migratorSample{}) {
		t.Fatal("建表后 HasTable 应为 true")
	}
	tables, err := m.GetTables()
	if err != nil || !slices.Contains(tables, "migrator_samples") {
		t.Fatalf("GetTables 未包含 migrator_samples：tables=%v err=%v", tables, err)
	}
	if !m.HasColumn(&migratorSample{}, "Title") || !m.HasColumn(&migratorSample{}, "extra") {
		t.Fatal("HasColumn 未识别已迁移列")
	}
	if !m.HasIndex(&migratorSample{}, "idx_sample_title") {
		t.Fatal("HasIndex 未识别 idx_sample_title")
	}
	indexes, err := m.GetIndexes(&migratorSample{})
	if err != nil {
		t.Fatalf("GetIndexes 失败：%v", err)
	}
	foundIdx := false
	for _, idx := range indexes {
		if idx.Name() == "idx_sample_title" {
			foundIdx = true
			break
		}
	}
	if !foundIdx {
		t.Fatalf("GetIndexes 未返回 idx_sample_title：indexes=%v", indexes)
	}
	colTypes, err := m.ColumnTypes(&migratorSample{})
	if err != nil || len(colTypes) != 3 {
		t.Fatalf("ColumnTypes 异常：len=%d err=%v", len(colTypes), err)
	}
	if err := m.RenameIndex(&migratorSample{}, "idx_sample_title", "idx_sample_title_v2"); err != nil {
		t.Fatalf("RenameIndex 失败：%v", err)
	}
	if !m.HasIndex(&migratorSample{}, "idx_sample_title_v2") || m.HasIndex(&migratorSample{}, "idx_sample_title") {
		t.Fatal("RenameIndex 后索引名不符合预期")
	}
	if err := m.DropIndex(&migratorSample{}, "idx_sample_title_v2"); err != nil {
		t.Fatalf("DropIndex 失败：%v", err)
	}
	if m.HasIndex(&migratorSample{}, "idx_sample_title_v2") {
		t.Fatal("DropIndex 后索引仍然存在")
	}
	if err := m.DropColumn(&migratorSample{}, "extra"); err != nil {
		t.Fatalf("DropColumn 失败：%v", err)
	}
	if m.HasColumn(&migratorSample{}, "extra") {
		t.Fatal("DropColumn 后列仍然存在")
	}
	if err := m.DropTable(&migratorSample{}); err != nil {
		t.Fatalf("DropTable 失败：%v", err)
	}
	if m.HasTable(&migratorSample{}) {
		t.Fatal("DropTable 后表仍然存在")
	}
}

func TestTimeFormatSQLiteRoundtrip(t *testing.T) {
	conn, err := gorm.Open(Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败：%v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	type eventRecord struct {
		ID        uint `gorm:"primaryKey"`
		CreatedAt time.Time
	}
	if err := conn.AutoMigrate(&eventRecord{}); err != nil {
		t.Fatal(err)
	}

	loc := time.FixedZone("CST", 8*3600)
	want := time.Date(2026, 7, 15, 14, 30, 45, 123456789, loc)
	if err := conn.Create(&eventRecord{ID: 1, CreatedAt: want}).Error; err != nil {
		t.Fatalf("写入时间记录失败：%v", err)
	}

	var rawText string
	if err := conn.Raw("SELECT CAST(created_at AS TEXT) FROM event_records WHERE id = 1").Scan(&rawText).Error; err != nil {
		t.Fatalf("读取原始时间文本失败：%v", err)
	}
	wantText := want.Format("2006-01-02 15:04:05.999999999-07:00")
	if rawText != wantText {
		t.Fatalf("原始存储格式不匹配：got=%q want=%q", rawText, wantText)
	}
	if strings.Contains(rawText, "m=") {
		t.Fatalf("时间格式不应包含 monotonic 后缀：%q", rawText)
	}

	var got eventRecord
	if err := conn.First(&got, 1).Error; err != nil {
		t.Fatalf("读取时间记录失败：%v", err)
	}
	if !got.CreatedAt.Equal(want) {
		t.Fatalf("回读时间不匹配：got=%v want=%v", got.CreatedAt, want)
	}

	// 写入包含真实 monotonic 读数的 time.Now()，验证 _time_format=sqlite 剥离 "m=+" 后缀。
	now := time.Now()
	if !strings.Contains(now.String(), "m=") {
		t.Fatalf("期望 time.Now() 包含 monotonic 读数，实际为 %q", now.String())
	}
	if err := conn.Create(&eventRecord{ID: 2, CreatedAt: now}).Error; err != nil {
		t.Fatalf("写入 time.Now() 记录失败：%v", err)
	}
	var rawNowText string
	if err := conn.Raw("SELECT CAST(created_at AS TEXT) FROM event_records WHERE id = 2").Scan(&rawNowText).Error; err != nil {
		t.Fatalf("读取 time.Now() 原始文本失败：%v", err)
	}
	if strings.Contains(rawNowText, "m=") {
		t.Fatalf("time.Now() 写入格式不应包含 monotonic 后缀：%q", rawNowText)
	}
	wantNowText := now.Format("2006-01-02 15:04:05.999999999-07:00")
	if rawNowText != wantNowText {
		t.Fatalf("time.Now() 原始存储格式不匹配：got=%q want=%q", rawNowText, wantNowText)
	}
	var gotNow eventRecord
	if err := conn.First(&gotNow, 2).Error; err != nil {
		t.Fatalf("读取 time.Now() 记录失败：%v", err)
	}
	if !gotNow.CreatedAt.Equal(now) {
		t.Fatalf("time.Now() 回读时间不匹配：got=%v want=%v", gotNow.CreatedAt, now)
	}
}

func TestSavePointAndRollbackTo(t *testing.T) {
	conn, err := gorm.Open(Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败：%v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	type item struct {
		ID   uint `gorm:"primaryKey"`
		Name string
	}
	if err := conn.AutoMigrate(&item{}); err != nil {
		t.Fatal(err)
	}

	t.Run("正常保存点回滚仅撤销保存点之后写入", func(t *testing.T) {
		if err := conn.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&item{ID: 1, Name: "before"}).Error; err != nil {
				return err
			}
			if err := tx.SavePoint("sp1").Error; err != nil {
				return err
			}
			if err := tx.Create(&item{ID: 2, Name: "after"}).Error; err != nil {
				return err
			}
			if err := tx.RollbackTo("sp1").Error; err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("事务执行失败：%v", err)
		}

		var rows []item
		if err := conn.Order("id ASC").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != 1 || rows[0].Name != "before" {
			t.Fatalf("保存点回滚结果不符：got=%+v", rows)
		}
	})

	t.Run("RollbackTo不存在的保存点返回错误", func(t *testing.T) {
		tx := conn.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()

		if err := tx.RollbackTo("missing_savepoint").Error; err == nil {
			t.Fatal("RollbackTo 不存在的保存点应返回错误，实际为 nil")
		}
	})

	t.Run("SavePoint语法错误传播而非吞错", func(t *testing.T) {
		tx := conn.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()

		if err := tx.SavePoint("invalid savepoint name").Error; err == nil {
			t.Fatal("SavePoint 非法名称应返回错误，实际为 nil")
		}
	})
}
