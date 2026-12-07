package db

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"qmediasync/internal/db/database"
	"qmediasync/internal/helpers"

	"github.com/glebarez/sqlite"
	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
)

func TestOpenExistingSQLiteURI(t *testing.T) {
	for _, tc := range []struct {
		path string
		want string
	}{
		{path: "/tmp/QMS config/data ?#&.db", want: "/tmp/QMS config/data ?#&.db"},
		{path: "C:/QMediaSync/config/data.db", want: "/C:/QMediaSync/config/data.db"},
	} {
		dsn := existingSQLiteDSN(tc.path)
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("解析 SQLite URI %q：%v", dsn, err)
		}
		if parsed.Scheme != "file" || parsed.Host != "" || parsed.Path != tc.want ||
			parsed.Query().Get("mode") != "rw" || parsed.Query().Get("_pragma") != "busy_timeout(10000)" {
			t.Errorf("SQLite URI 未保留绝对文件路径和只打开已有文件的选项：%q", dsn)
		}
	}
}

func TestOpenExisting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		file        string
		prepare     bool
		canceled    bool
		wantError   bool
		skipWindows bool
	}{
		{name: "existing file", file: "data.db", prepare: true},
		// 跨平台合法的 URI 相关字符必须按普通文件名处理，不能被当成 DSN 参数。
		{name: "URI characters in filename", file: "data #&+%.db", prepare: true},
		// ? 是 Windows 文件名禁用字符，只在可表示的平台上覆盖 DSN 查询分隔符。
		{name: "URI query separator in filename", file: "data ?#&.db", prepare: true, skipWindows: true},
		{name: "missing file", file: "missing.db", wantError: true},
		{name: "empty filename", wantError: true},
		{name: "directory", file: ".", wantError: true},
		{name: "canceled", file: "data.db", prepare: true, canceled: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWindows && runtime.GOOS == "windows" {
				t.Skip("Windows 文件名不允许 ?，该路径无法在文件系统中表示")
			}
			dir := t.TempDir()
			path := filepath.Join(dir, tc.file)
			if tc.prepare {
				// 先创建普通数据库再改名，避免测试准备把文件名解释成 URI 参数。
				tmp := filepath.Join(dir, "initial.db")
				conn, err := gorm.Open(sqlite.Open(tmp), &gorm.Config{})
				if err != nil {
					t.Fatal(err)
				}
				if err := conn.Exec("CREATE TABLE existing_marker (value TEXT)").Error; err != nil {
					t.Fatal(err)
				}
				sqlDB, err := conn.DB()
				if err != nil {
					t.Fatal(err)
				}
				if err := sqlDB.Close(); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(tmp, path); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			if tc.canceled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			conn, err := OpenExisting(ctx, dir, helpers.ConfigDb{Engine: helpers.DbEngineSqlite, SqliteFile: tc.file})
			if tc.wantError {
				if err == nil {
					sqlDB, _ := conn.DB()
					sqlDB.Close()
					t.Fatal("应拒绝无效数据库或取消的连接")
				}
				if tc.name == "missing file" {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatal("恢复入口创建了不存在的数据库")
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			defer sqlDB.Close()
			if !conn.Migrator().HasTable("existing_marker") || conn.Migrator().HasTable("users") {
				t.Fatal("恢复连接未打开原数据库，或意外执行了迁移")
			}
		})
	}
	for _, config := range []helpers.ConfigDb{
		{},
		{Engine: helpers.DbEnginePostgres, PostgresType: helpers.PostgresTypeEmbedded},
		{Engine: helpers.DbEnginePostgres, PostgresType: helpers.PostgresTypeExternal},
	} {
		if _, err := OpenExisting(t.Context(), t.TempDir(), config); err == nil {
			t.Fatal("无效配置或内嵌数据库不能用于恢复")
		}
	}
}

func TestBuildPostgresDSNAndSafePostgresSummary(t *testing.T) {
	cases := []struct {
		name    string
		cfg     database.Config
		wantTLS bool
		wantSSL string
	}{
		{
			name: "密码包含全部特殊字符与空格",
			cfg: database.Config{
				Host:     "db.internal",
				Port:     5432,
				User:     "qms:user@1",
				Password: "p@s:s/w?o%r#d +&=",
				DBName:   "qmediasync",
				SSLMode:  "disable",
			},
			wantTLS: false,
			wantSSL: "disable",
		},
		{
			name: "仅特殊字符密码与启用SSL",
			cfg: database.Config{
				Host:     "127.0.0.1",
				Port:     15432,
				User:     "admin",
				Password: "@:/?%# ",
				DBName:   "qms_prod",
				SSLMode:  "require",
			},
			wantTLS: true,
			wantSSL: "require",
		},
		{
			name: "Unix socket 与空密码及默认 sslmode",
			cfg: database.Config{
				Host:     "/var/run/postgresql",
				Port:     5432,
				User:     "postgres",
				Password: "",
				DBName:   "postgres",
				SSLMode:  "",
			},
			wantTLS: false,
			wantSSL: "disable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dsn := BuildPostgresDSN(tc.cfg)
			parsed, err := pgx.ParseConfig(dsn)
			if err != nil {
				t.Fatalf("pgx.ParseConfig(%q) 失败：%v", dsn, err)
			}
			if parsed.Host != tc.cfg.Host || int(parsed.Port) != tc.cfg.Port ||
				parsed.User != tc.cfg.User || parsed.Password != tc.cfg.Password ||
				parsed.Database != tc.cfg.DBName {
				t.Fatalf("解析结果不匹配：got host=%q port=%d user=%q pass=%q db=%q, want %+v",
					parsed.Host, parsed.Port, parsed.User, parsed.Password, parsed.Database, tc.cfg)
			}
			if (parsed.TLSConfig != nil) != tc.wantTLS {
				t.Fatalf("TLSConfig=%v, wantTLS=%v", parsed.TLSConfig != nil, tc.wantTLS)
			}

			summary := SafePostgresSummary(tc.cfg)
			if tc.cfg.Password != "" && strings.Contains(summary, tc.cfg.Password) {
				t.Fatalf("SafePostgresSummary 泄露了密码：%q", summary)
			}
			if strings.Contains(summary, "password=") {
				t.Fatalf("SafePostgresSummary 不应包含 password 字段：%q", summary)
			}
			for _, want := range []string{
				"host=" + tc.cfg.Host,
				"port=" + strconv.Itoa(tc.cfg.Port),
				"user=" + tc.cfg.User,
				"dbname=" + tc.cfg.DBName,
				"sslmode=" + tc.wantSSL,
			} {
				if !strings.Contains(summary, want) {
					t.Fatalf("SafePostgresSummary %q 缺少 %q", summary, want)
				}
			}
		})
	}
}
