package helpers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"qmediasync/internal/logging"
)

const testSQLiteConfig = "db:\n  engine: sqlite\n  sqliteFile: qmediasync.db\n"

func TestInitConfigReadsConfigYaml(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		writeTestConfig(t, filepath.Join(configDir, "config.yaml"), "from-yaml")

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}

		if GlobalConfig.JwtSecret != "from-yaml" {
			t.Fatalf("GlobalConfig.JwtSecret = %q, want %q", GlobalConfig.JwtSecret, "from-yaml")
		}
	})
}

func TestInitConfigFallsBackToConfigYml(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		writeTestConfig(t, filepath.Join(configDir, "config.yml"), "from-yml")

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}

		if GlobalConfig.JwtSecret != "from-yml" {
			t.Fatalf("GlobalConfig.JwtSecret = %q, want %q", GlobalConfig.JwtSecret, "from-yml")
		}
	})
}

func TestInitConfigPrefersConfigYamlOverConfigYml(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		writeTestConfig(t, filepath.Join(configDir, "config.yaml"), "from-yaml")
		writeTestConfig(t, filepath.Join(configDir, "config.yml"), "from-yml")

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}

		if GlobalConfig.JwtSecret != "from-yaml" {
			t.Fatalf("GlobalConfig.JwtSecret = %q, want %q", GlobalConfig.JwtSecret, "from-yaml")
		}
	})
}

func TestLoadExistingConfigRejectsDuplicateKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
	}{
		{name: "top-level", yaml: "cacheSize: 8\ncacheSize: 16\n"},
		{name: "nested", yaml: "log:\n  level: info\n  level: error\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTempConfigDir(t, func(configDir string) {
				files := map[string][]byte{
					ConfigFileName:       []byte(testSQLiteConfig + tc.yaml),
					legacyConfigFileName: []byte(testSQLiteConfig + "jwtSecret: legacy-secret\n"),
				}
				for name, data := range files {
					if err := os.WriteFile(filepath.Join(configDir, name), data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				GlobalConfig = *MakeDefaultConfig()
				want := GlobalConfig

				if err := LoadExistingConfig(); err == nil || !strings.Contains(err.Error(), "already defined") {
					t.Fatalf("LoadExistingConfig() error = %v, want duplicate-key error", err)
				}
				if !reflect.DeepEqual(GlobalConfig, want) {
					t.Fatal("failed load changed the active configuration or fell back to config.yml")
				}
				for name, before := range files {
					after, err := os.ReadFile(filepath.Join(configDir, name))
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(before, after) {
						t.Fatalf("failed load rewrote %s", name)
					}
				}
			})
		})
	}
}

func TestExistingConfigFilePathDefaultsToConfigYaml(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		got := ExistingConfigFilePath()
		want := filepath.Join(configDir, "config.yaml")

		if got != want {
			t.Fatalf("ExistingConfigFilePath() = %q, want %q", got, want)
		}
	})
}

func TestSaveConfigWritesConfigYaml(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		cfg := MakeDefaultConfig()
		cfg.JwtSecret = "saved-yaml"

		if err := SaveConfig(cfg); err != nil {
			t.Fatalf("SaveConfig() error = %v", err)
		}

		if !PathExists(filepath.Join(configDir, "config.yaml")) {
			t.Fatal("SaveConfig() did not create config.yaml")
		}
		if PathExists(filepath.Join(configDir, "config.yml")) {
			t.Fatal("SaveConfig() created legacy config.yml")
		}
	})
}

func TestSaveConfigFailsWhenConfigDirMissing(t *testing.T) {
	oldConfigDir := ConfigDir
	t.Cleanup(func() { ConfigDir = oldConfigDir })

	missingDir := filepath.Join(t.TempDir(), "missing-config-dir")
	ConfigDir = missingDir

	err := SaveConfig(MakeDefaultConfig())
	if err == nil {
		t.Fatal("SaveConfig() succeeded with missing ConfigDir, want error")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SaveConfig() error = %v, want os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(missingDir); !os.IsNotExist(statErr) {
		t.Fatalf("SaveConfig() created missing ConfigDir %s (stat err = %v)", missingDir, statErr)
	}
}

func TestMakeDefaultConfigDefaults(t *testing.T) {
	cfg := MakeDefaultConfig()

	tests := []struct {
		name  string
		check func(t *testing.T, cfg *Config)
	}{
		{
			name: "emby302_disables_insecure_skip_verify",
			check: func(t *testing.T, cfg *Config) {
				if cfg.Emby302.InsecureSkipVerify {
					t.Fatal("Emby302.InsecureSkipVerify = true, want false")
				}
			},
		},
		{
			name: "log_level_and_rotation_defaults",
			check: func(t *testing.T, cfg *Config) {
				if cfg.Log.Level != "info" {
					t.Fatalf("Log.Level = %q, want info", cfg.Log.Level)
				}
				if cfg.Log.App != "logs/app.log" {
					t.Fatalf("Log.App = %q, want logs/app.log", cfg.Log.App)
				}
				if cfg.Log.MaxSizeBytes != logging.DefaultMaxSizeBytes {
					t.Fatalf("Log.MaxSizeBytes = %d, want %d", cfg.Log.MaxSizeBytes, logging.DefaultMaxSizeBytes)
				}
				if cfg.Log.MaxSizeMB != 0 {
					t.Fatalf("Log.MaxSizeMB = %d, want 0", cfg.Log.MaxSizeMB)
				}
				if cfg.Log.MaxBackups != 15 {
					t.Fatalf("Log.MaxBackups = %d, want 15", cfg.Log.MaxBackups)
				}
				if cfg.Log.MaxAgeDays != 7 {
					t.Fatalf("Log.MaxAgeDays = %d, want 7", cfg.Log.MaxAgeDays)
				}
				if cfg.Strm.MinVideoSize != DefaultStrmMinVideoSizeBytes {
					t.Fatalf("Strm.MinVideoSize = %d, want %d", cfg.Strm.MinVideoSize, DefaultStrmMinVideoSizeBytes)
				}
			},
		},
		{
			name: "database_defaults_to_postgres",
			check: func(t *testing.T, cfg *Config) {
				if cfg.Db.Engine != DbEnginePostgres || cfg.Db.SqliteFile == "" || cfg.Db.PostgresType != "" {
					t.Fatalf("default database config = %+v", cfg.Db)
				}
				want := PostgresConfig{
					Host: "localhost", Port: 5432, User: "qms", Password: "qms123456", Database: "qms",
					MaxOpenConns: 25, MaxIdleConns: 25,
				}
				if cfg.Db.PostgresConfig != want {
					t.Fatal("default PostgreSQL connection settings changed")
				}
				if err := cfg.Db.Validate(); err != nil {
					t.Fatalf("default database config is invalid: %v", err)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, cfg)
		})
	}
}

func TestMakeDefaultConfigDoesNotContainAdminCredentials(t *testing.T) {
	cfg := MakeDefaultConfig()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal default config: %v", err)
	}
	text := string(data)
	if strings.Contains(text, "adminUsername") || strings.Contains(text, "adminPassword") {
		t.Fatalf("默认配置不应包含管理员字段: %s", text)
	}
}

func TestInitConfigReadsEmby302InsecureSkipVerify(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		data := []byte(testSQLiteConfig + "jwtSecret: custom-secret\nemby302:\n  insecure_skip_verify: true\n")
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), data, 0644); err != nil {
			t.Fatalf("write test config: %v", err)
		}

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}
		if !GlobalConfig.Emby302.InsecureSkipVerify {
			t.Fatal("Emby302.InsecureSkipVerify = false, want true")
		}
	})
}

func TestEmby302ImagesOriginalConfig(t *testing.T) {
	if MakeDefaultConfig().Emby302.ImagesOriginal {
		t.Fatal("原图模式默认应关闭")
	}
	for _, tt := range []struct {
		name  string
		value string
		want  bool
	}{
		{"missing", "", false},
		{"disabled", "emby302:\n  images_original: false\n", false},
		{"enabled", "emby302:\n  images_original: true\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withTempConfigDir(t, func(configDir string) {
				data := []byte(testSQLiteConfig + "jwtSecret: custom-secret\n" + tt.value)
				if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), data, 0644); err != nil {
					t.Fatal(err)
				}
				if err := InitConfig(); err != nil {
					t.Fatal(err)
				}
				if GlobalConfig.Emby302.ImagesOriginal != tt.want {
					t.Fatalf("ImagesOriginal = %v, want %v", GlobalConfig.Emby302.ImagesOriginal, tt.want)
				}
				legacy := GetLegacyClassAConfig()
				if tt.name == "missing" {
					if legacy.HasEmby302ImagesOriginal {
						t.Fatalf("missing images_original should not set HasEmby302ImagesOriginal")
					}
				} else if !legacy.HasEmby302ImagesOriginal || legacy.Emby302ImagesOriginal != tt.want {
					t.Fatalf("legacy ImagesOriginal = (%v, %v), want (true, %v)", legacy.HasEmby302ImagesOriginal, legacy.Emby302ImagesOriginal, tt.want)
				}
				if err := SaveConfig(&GlobalConfig); err != nil {
					t.Fatal(err)
				}
				saved, err := os.ReadFile(filepath.Join(configDir, "config.yaml"))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(saved), "emby302:") {
					t.Fatalf("SaveConfig() 不应将已入库的 emby302 写回引导 config.yaml:\n%s", string(saved))
				}
				GlobalConfig = Config{}
				if err := InitConfig(); err != nil {
					t.Fatal(err)
				}
				if GlobalConfig.Emby302.ImagesOriginal {
					t.Fatalf("reloaded minimal bootstrap config should default ImagesOriginal to false, got true")
				}
			})
		})
	}
}

func TestInitConfigDefaultsMissingLogLevelToInfo(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		data := []byte(testSQLiteConfig + "jwtSecret: custom-secret\nlog:\n  file: logs/app.log\n")
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), data, 0644); err != nil {
			t.Fatalf("write test config: %v", err)
		}

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}
		if GlobalConfig.Log.Level != "info" {
			t.Fatalf("Log.Level = %q, want info", GlobalConfig.Log.Level)
		}
	})
}

func TestInitConfigNormalizesInvalidLogLevelToInfo(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		data := []byte(testSQLiteConfig + "jwtSecret: custom-secret\nlog:\n  level: verbose\n")
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), data, 0644); err != nil {
			t.Fatalf("write test config: %v", err)
		}

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}
		if GlobalConfig.Log.Level != "info" {
			t.Fatalf("Log.Level = %q, want info", GlobalConfig.Log.Level)
		}
	})
}

func TestInitConfigMigratesLegacyLogFileToApp(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		data := []byte(testSQLiteConfig + "jwtSecret: custom-secret\nlog:\n  file: logs/custom-app.log\n  level: warn\n")
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), data, 0644); err != nil {
			t.Fatalf("write test config: %v", err)
		}

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}
		if GlobalConfig.Log.App != "logs/custom-app.log" {
			t.Fatalf("Log.App = %q, want logs/custom-app.log", GlobalConfig.Log.App)
		}
		if GlobalConfig.Log.Level != "warn" {
			t.Fatalf("Log.Level = %q, want warn", GlobalConfig.Log.Level)
		}
	})
}

func TestInitConfigNormalizesInvalidLogRotationToDefaults(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		data := []byte(testSQLiteConfig + "jwtSecret: custom-secret\nlog:\n  app: logs/app.log\n  maxSizeMB: 0\n  maxBackups: 101\n  maxAgeDays: 366\n")
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), data, 0644); err != nil {
			t.Fatalf("write test config: %v", err)
		}

		if err := InitConfig(); err != nil {
			t.Fatalf("InitConfig() error = %v", err)
		}
		if GlobalConfig.Log.MaxSizeBytes != logging.DefaultMaxSizeBytes || GlobalConfig.Log.MaxBackups != 15 || GlobalConfig.Log.MaxAgeDays != 7 {
			t.Fatalf("日志轮转参数未恢复默认值: %+v", GlobalConfig.Log)
		}
	})
}

func TestNormalizeLogConfigLegacyMaxSizeMBAndOverflow(t *testing.T) {
	cases := []struct {
		name      string
		in        ConfigLog
		wantBytes int64
	}{
		{
			name:      "legacy maxSizeMB converts to bytes",
			in:        ConfigLog{MaxSizeMB: 32},
			wantBytes: 32 * 1024 * 1024,
		},
		{
			name:      "explicit maxSizeBytes overrides legacy maxSizeMB",
			in:        ConfigLog{MaxSizeBytes: 20 * 1024 * 1024, MaxSizeMB: 32},
			wantBytes: 20 * 1024 * 1024,
		},
		{
			name:      "overflowing legacy maxSizeMB falls back to default",
			in:        ConfigLog{MaxSizeMB: int(^uint(0) >> 1)},
			wantBytes: logging.DefaultMaxSizeBytes,
		},
		{
			name:      "legacy maxSizeMB above max falls back to default",
			in:        ConfigLog{MaxSizeMB: 2048},
			wantBytes: logging.DefaultMaxSizeBytes,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.in
			normalizeLogConfig(&cfg)
			if cfg.MaxSizeBytes != tc.wantBytes || cfg.MaxSizeMB != 0 {
				t.Fatalf("normalizeLogConfig(%+v) = %+v, want MaxSizeBytes=%d MaxSizeMB=0", tc.in, cfg, tc.wantBytes)
			}
		})
	}
}

func TestSaveLogSettingPersistsConfigAndUpdatesRuntime(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		GlobalConfig = *MakeDefaultConfig()
		SetGlobalLogLevel(LogLevelInfo)
		if err := SaveConfig(&GlobalConfig); err != nil {
			t.Fatalf("保存初始配置失败: %v", err)
		}

		next := LogSetting{
			Level:        LogLevelWarn,
			MaxSizeBytes: 20 * 1024 * 1024,
			MaxBackups:   5,
			MaxAgeDays:   14,
		}
		if err := SaveLogSetting(next); err != nil {
			t.Fatalf("SaveLogSetting() error = %v", err)
		}

		if ConfiguredLogLevel() != LogLevelWarn {
			t.Fatalf("ConfiguredLogLevel() = %s, want warn", ConfiguredLogLevel().String())
		}
		if GlobalConfig.Log.Level != "warn" || GlobalConfig.Log.MaxSizeBytes != 20*1024*1024 || GlobalConfig.Log.MaxBackups != 5 || GlobalConfig.Log.MaxAgeDays != 14 {
			t.Fatalf("GlobalConfig.Log 未更新: %+v", GlobalConfig.Log)
		}
		saved, err := os.ReadFile(filepath.Join(configDir, "config.yaml"))
		if err != nil {
			t.Fatalf("读取保存后的配置失败: %v", err)
		}
		text := string(saved)
		if !strings.Contains(text, "app: logs/app.log") {
			t.Fatalf("配置文件缺少引导日志路径 app: logs/app.log:\n%s", text)
		}
		for _, stripped := range []string{"level:", "maxSizeBytes:", "maxSizeMB:", "maxBackups:", "maxAgeDays:", "\n    file:"} {
			if strings.Contains(text, stripped) {
				t.Fatalf("极简引导 config.yaml 不应继续写入 %q:\n%s", stripped, text)
			}
		}
	})
}

func TestSaveLogSettingConcurrentIO(t *testing.T) {
	const mib = int64(1024 * 1024)
	withTempConfigDir(t, func(dir string) {
		GlobalConfig = *MakeDefaultConfig()
		if err := SaveLogSetting(LogSetting{Level: LogLevelInfo, MaxSizeBytes: 10 * mib, MaxBackups: 20, MaxAgeDays: 7}); err != nil {
			t.Fatal(err)
		}
		logger := NewLogger("concurrent.log", false, true)
		defer logger.Close()
		logger.RequiredWarnf("initial")
		var workers sync.WaitGroup
		for worker := range 2 {
			workers.Go(func() {
				for i := range 50 {
					n := (i + worker) % 3
					if err := SaveLogSetting(LogSetting{Level: LogLevelInfo, MaxSizeBytes: int64(10+n) * mib, MaxBackups: 20 + n, MaxAgeDays: 7 + n}); err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
		workers.Go(func() {
			for range 400 {
				logger.RequiredWarnf("concurrent record")
			}
		})
		workers.Go(func() {
			for range 1000 {
				c := LogConfigSnapshot()
				runtime := logging.Snapshot()
				if int64(c.MaxBackups)*mib-c.MaxSizeBytes != 10*mib ||
					c.MaxSizeBytes-int64(c.MaxAgeDays)*mib != 3*mib ||
					int64(runtime.MaxBackups)*mib-runtime.MaxSizeBytes != 10*mib ||
					runtime.MaxSizeBytes-int64(runtime.MaxAgeDays)*mib != 3*mib {
					t.Error("mixed configuration snapshot")
					return
				}
				_ = SyncLogDir()
			}
		})
		workers.Wait()
		current := LogConfigSnapshot()
		level, _ := ParseLogLevel(current.Level)
		if got, want := logging.Snapshot(), (logging.Settings{Level: level, MaxSizeBytes: current.MaxSizeBytes, MaxBackups: current.MaxBackups, MaxAgeDays: current.MaxAgeDays}); got != want {
			t.Fatalf("runtime=%+v want %+v", got, want)
		}
		data, err := os.ReadFile(ConfigFilePath())
		if err != nil {
			t.Fatal(err)
		}
		var saved Config
		if err := yaml.Unmarshal(data, &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Log.App != current.App || saved.Log.V115 != current.V115 ||
			saved.Log.OpenList != current.OpenList || saved.Log.TMDB != current.TMDB ||
			saved.Log.BaiduPan != current.BaiduPan || saved.Log.SyncLogDir != current.SyncLogDir {
			t.Fatalf("persisted bootstrap log paths=%+v current=%+v", saved.Log, current)
		}
		if saved.Log.Level != "" || saved.Log.MaxSizeBytes != 0 || saved.Log.MaxSizeMB != 0 || saved.Log.MaxBackups != 0 || saved.Log.MaxAgeDays != 0 {
			t.Fatalf("极简引导 config.yaml 不应持久化 DB 日志策略: %+v", saved.Log)
		}
		records, err := os.ReadFile(filepath.Join(dir, "concurrent.log"))
		if err != nil || strings.Count(string(records), "\n") != 401 {
			t.Fatalf("concurrent records lost: %v", err)
		}
	})
}

func TestEnsureJWTSecretReplacesEmptyAndDefault(t *testing.T) {
	cases := []struct {
		name      string
		secret    string
		wantRenew bool
	}{
		{name: "空值", secret: "", wantRenew: true},
		{name: "公开默认值", secret: DefaultJWTSecret, wantRenew: true},
		{name: "旧公开默认值", secret: "Q115-STRM-JWT-TOKEN-250706", wantRenew: true},
		{name: "自定义值", secret: "custom-secret-value", wantRenew: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withTempConfigDir(t, func(configDir string) {
				GlobalConfig = *MakeDefaultConfig()
				GlobalConfig.JwtSecret = tc.secret

				if err := EnsureJWTSecret(); err != nil {
					t.Fatalf("EnsureJWTSecret() error = %v", err)
				}
				if GlobalConfig.JwtSecret == "" || GlobalConfig.JwtSecret == DefaultJWTSecret {
					t.Fatalf("JwtSecret 未替换为强随机值: %q", GlobalConfig.JwtSecret)
				}
				if !tc.wantRenew && GlobalConfig.JwtSecret != tc.secret {
					t.Fatalf("自定义 JwtSecret 被错误替换: %q", GlobalConfig.JwtSecret)
				}
				if tc.wantRenew && len(GlobalConfig.JwtSecret) < 43 {
					t.Fatalf("JwtSecret 长度过短: %d", len(GlobalConfig.JwtSecret))
				}
			})
		})
	}
}

func withTempConfigDir(t *testing.T, run func(configDir string)) {
	t.Helper()

	oldConfigDir := ConfigDir
	oldGlobalConfig := GlobalConfig
	oldLogLevel := ConfiguredLogLevel()
	t.Cleanup(func() {
		ConfigDir = oldConfigDir
		GlobalConfig = oldGlobalConfig
		SetGlobalLogLevel(oldLogLevel)
		ResetLegacyClassAConfig()
		clearPendingJWTSecret()
	})

	ConfigDir = t.TempDir()
	GlobalConfig = Config{}
	ResetLegacyClassAConfig()
	clearPendingJWTSecret()
	run(ConfigDir)
}

func writeTestConfig(t *testing.T, path, jwtSecret string) {
	t.Helper()

	data := []byte(testSQLiteConfig + "jwtSecret: " + jwtSecret + "\n")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("write test config %s: %v", path, err)
	}
}

func TestDatabaseConfigCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name      string
		engine    DbEngine
		mode      PostgresType
		wantError bool
	}{
		{name: "SQLite", engine: DbEngineSqlite},
		{name: "legacy SQLite embedded field", engine: DbEngineSqlite, mode: PostgresTypeEmbedded},
		{name: "PostgreSQL without mode", engine: DbEnginePostgres},
		{name: "legacy external PostgreSQL", engine: DbEnginePostgres, mode: PostgresTypeExternal},
		{name: "embedded PostgreSQL", engine: DbEnginePostgres, mode: PostgresTypeEmbedded, wantError: true},
		{name: "unknown PostgreSQL mode", engine: DbEnginePostgres, mode: "unknown", wantError: true},
		{name: "unknown engine", engine: "mysql", wantError: true},
		{name: "missing engine", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTempConfigDir(t, func(configDir string) {
				cfg := MakeDefaultConfig()
				cfg.Db.Engine = tc.engine
				cfg.Db.PostgresType = tc.mode
				cfg.Db.PostgresConfig.Host = "localhost"
				cfg.Db.PostgresConfig.User = "postgres"
				cfg.Db.PostgresConfig.Database = "qmediasync"
				before, err := yaml.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(configDir, ConfigFileName)
				if err := os.WriteFile(path, before, 0o600); err != nil {
					t.Fatal(err)
				}
				// 读取新配置不能沿用上一次加载的有效引擎。
				GlobalConfig = *MakeDefaultConfig()
				err = InitConfig()
				if (err != nil) != tc.wantError {
					t.Fatalf("InitConfig() error = %v, wantError %v", err, tc.wantError)
				}
				if tc.wantError {
					if err := SaveConfig(cfg); err == nil {
						t.Fatal("SaveConfig accepted an unsupported database configuration")
					}
					after, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(before, after) {
						t.Fatal("rejected configuration was rewritten or received a new JWT secret")
					}
					return
				}
				if GlobalConfig.Db.Engine != tc.engine {
					t.Fatalf("loaded engine = %q, want %q", GlobalConfig.Db.Engine, tc.engine)
				}
				// InitConfig 仅在内存中补齐 JWT 密钥，不得在数据库迁移提交前覆写原配置文件。
				beforePersist, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before, beforePersist) {
					t.Fatal("InitConfig rewrote config.yaml before EnsureJWTSecret")
				}
				if err := EnsureJWTSecret(); err != nil {
					t.Fatalf("EnsureJWTSecret() error = %v", err)
				}
				after, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(after, []byte("postgresType:")) {
					t.Fatal("newly saved configuration contains the legacy PostgreSQL mode")
				}
				if GlobalConfig.Db.PostgresType != tc.mode {
					t.Fatal("saving mutated the in-memory legacy mode")
				}
				if err := LoadExistingConfig(); err != nil {
					t.Fatalf("reload saved configuration: %v", err)
				}
			})
		})
	}
}

func TestConfigYAMLSemanticsRoundTrip(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		// 主配置升级后仍保留旧布尔、八进制、锚点合并和字符串语义，同时忽略并剥离已废弃的 strm 与 log.web。
		data := []byte(`defaults: &defaults
  httpHost: 127.0.0.1:12333
  cacheSize: 040000000
<<: *defaults
db:
  engine: sqlite
  sqliteFile: "媒体库.db"
log:
  level: warn
  web: logs/web.log
jwtSecret: 'secret: # literal'
trustedOrigins: [https://qms.example.com]
emby302:
  insecure_skip_verify: no
  images_original: yes
strm:
  videoExt: [.mkv, .mp4]
  cron: "0 * * * *"
`)
		path := filepath.Join(configDir, ConfigFileName)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := InitConfig(); err != nil {
			t.Fatal(err)
		}
		if GlobalConfig.HttpHost != "127.0.0.1:12333" ||
			GlobalConfig.Db.SqliteFile != "媒体库.db" || GlobalConfig.JwtSecret != "secret: # literal" ||
			GlobalConfig.Emby302.InsecureSkipVerify || !GlobalConfig.Emby302.ImagesOriginal ||
			!reflect.DeepEqual(GlobalConfig.TrustedOrigins, []string{"https://qms.example.com"}) ||
			GlobalConfig.Log.Level != "warn" || GlobalConfig.Log.Web != "" ||
			!slices.Equal(GlobalConfig.Strm.VideoExt, DefaultStrmVideoExts) {
			t.Fatal("YAML configuration semantics changed")
		}
		legacy := GetLegacyClassAConfig()
		if !legacy.HasCacheSizeBytes ||
			!legacy.HasLogLevel || legacy.LogLevel != "warn" ||
			!legacy.HasTrustedOrigins || !reflect.DeepEqual(legacy.TrustedOrigins, []string{"https://qms.example.com"}) ||
			!legacy.HasEmby302InsecureSkip || legacy.Emby302InsecureSkipVerify ||
			!legacy.HasEmby302ImagesOriginal || !legacy.Emby302ImagesOriginal {
			t.Fatalf("LegacyClassAConfig capture mismatch: %+v", legacy)
		}
		wantHttpHost := GlobalConfig.HttpHost
		wantDb := GlobalConfig.Db
		wantJwt := GlobalConfig.JwtSecret
		if err := SaveConfig(&GlobalConfig); err != nil {
			t.Fatal(err)
		}
		rawSaved, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, stripped := range []string{"strm:", "web:", "cacheSize:", "trustedOrigins:", "emby302:", "level:"} {
			if strings.Contains(string(rawSaved), stripped) {
				t.Fatalf("SaveConfig() 应剥离废弃与已入库字段 %q，实际内容：\n%s", stripped, string(rawSaved))
			}
		}
		GlobalConfig = Config{}
		if err := InitConfig(); err != nil {
			t.Fatal(err)
		}
		if GlobalConfig.HttpHost != wantHttpHost || GlobalConfig.Db != wantDb || GlobalConfig.JwtSecret != wantJwt {
			t.Fatalf("bootstrap fields changed after saving and reloading: got=(%q, %+v, %q)", GlobalConfig.HttpHost, GlobalConfig.Db, GlobalConfig.JwtSecret)
		}
		if GetLegacyClassAConfig().HasAny() {
			t.Fatalf("minimal bootstrap config should have no legacy Class A fields: %+v", GetLegacyClassAConfig())
		}
	})
}

func TestLogBackupDefaultsAndExistingValues(t *testing.T) {
	for _, value := range []int{0, -1, 101, 1, 3, 15, 100} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			withTempConfigDir(t, func(dir string) {
				input := testSQLiteConfig + "log:\n  level: info\n"
				if value != 0 {
					input += fmt.Sprintf("  maxBackups: %d\n", value)
				}
				path := filepath.Join(dir, ConfigFileName)
				if err := os.WriteFile(path, []byte(input), 0600); err != nil {
					t.Fatal(err)
				}
				if err := LoadExistingConfig(); err != nil {
					t.Fatal(err)
				}
				want := value
				if want < 1 || want > 100 {
					want = 15
				}
				if got := LogConfigSnapshot().MaxBackups; got != want {
					t.Fatalf("backup count %d want %d", got, want)
				}
				saved, err := os.ReadFile(path)
				if err != nil || string(saved) != input {
					t.Fatal("loading rewrote user settings")
				}
			})
		})
	}
}
func TestSlowLogSaveDoesNotBlockReadersOrLosePatch(t *testing.T) {
	withTempConfigDir(t, func(dir string) {
		GlobalConfig = *MakeDefaultConfig()
		ApplyGlobalLogRotationConfig()
		oldSave := saveLogConfig
		defer func() { saveLogConfig = oldSave }()
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		saveLogConfig = func(config *Config) error { once.Do(func() { close(entered); <-release }); return SaveConfig(config) }
		firstDone := make(chan error, 1)
		go func() {
			firstDone <- SaveLogSetting(LogSetting{Level: LogLevelInfo, MaxSizeBytes: 20 * 1024 * 1024, MaxBackups: 27, MaxAgeDays: 14})
		}()
		<-entered
		reader := make(chan ConfigLog, 1)
		go func() { reader <- LogConfigSnapshot() }()
		select {
		case snapshot := <-reader:
			if snapshot.MaxBackups != 15 {
				t.Error("uncommitted setting visible")
			}
		case <-time.After(5 * time.Second):
			close(release)
			<-firstDone
			t.Fatal("read blocked by save")
		}
		secondDone := make(chan error, 1)
		go func() { secondDone <- SaveLogLevel(LogLevelWarn) }()
		close(release)
		if err := <-firstDone; err != nil {
			t.Fatal(err)
		}
		if err := <-secondDone; err != nil {
			t.Fatal(err)
		}
		got := LogConfigSnapshot()
		if got.Level != "warn" || got.MaxSizeBytes != 20*1024*1024 || got.MaxBackups != 27 || got.MaxAgeDays != 14 {
			t.Fatalf("stale patch: %+v", got)
		}
	})
}

func TestConfigFNPathesConcurrentAccess(t *testing.T) {
	fnPathMu.RLock()
	oldAccessible := AccessiblePathes
	oldAccessibleSet := accessiblePathesSet
	oldShare := SharePathes
	fnPathMu.RUnlock()
	t.Cleanup(func() {
		fnPathMu.Lock()
		AccessiblePathes = oldAccessible
		accessiblePathesSet = oldAccessibleSet
		SharePathes = oldShare
		fnPathMu.Unlock()
	})

	SetAccessiblePathes("/vol1")
	SetSharePathes("/share1")

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 100 {
				if j%2 == 0 {
					SetAccessiblePathes(fmt.Sprintf("/vol%d", i+1))
					SetSharePathes(fmt.Sprintf("/share%d", i+1))
				} else {
					_ = AccessiblePathesSnapshot()
					_ = SharePathesSnapshot()
					_, _ = FNPathesSnapshot("/fallback", fmt.Sprintf("/share%d", i+1))
				}
			}
		})
	}
	wg.Wait()
}

func TestFNPathesSnapshotFallbackAndExplicitClear(t *testing.T) {
	fnPathMu.RLock()
	oldAccessible := AccessiblePathes
	oldAccessibleSet := accessiblePathesSet
	oldShare := SharePathes
	fnPathMu.RUnlock()
	t.Cleanup(func() {
		fnPathMu.Lock()
		AccessiblePathes = oldAccessible
		accessiblePathesSet = oldAccessibleSet
		SharePathes = oldShare
		fnPathMu.Unlock()
	})

	ResetAccessiblePathesForTest()

	// 未显式设置时应按需回退到启动环境变量 defaultAccessible。
	gotAccessible, gotShare := FNPathesSnapshot("/vol1/startup", "/vol1/share")
	if gotAccessible != "/vol1/startup" || gotShare != "/vol1/share" {
		t.Fatalf("FNPathesSnapshot() = (%q, %q), want (%q, %q)", gotAccessible, gotShare, "/vol1/startup", "/vol1/share")
	}

	// 显式清空后不得被陈旧的 defaultAccessible 重新复活。
	SetAccessiblePathes("")
	gotAccessible, gotShare = FNPathesSnapshot("/vol1/startup", "")
	if gotAccessible != "" || gotShare != "" {
		t.Fatalf("after explicit clear FNPathesSnapshot() = (%q, %q), want empty", gotAccessible, gotShare)
	}
	if snap := AccessiblePathesSnapshot(); snap != "" {
		t.Fatalf("AccessiblePathesSnapshot() = %q, want empty", snap)
	}

	// 从初始状态直接显式清空也不得回退到 defaultAccessible。
	ResetAccessiblePathesForTest()
	SetAccessiblePathes("")
	gotAccessible, _ = FNPathesSnapshot("/vol1/startup", "")
	if gotAccessible != "" {
		t.Fatalf("after initial explicit clear FNPathesSnapshot() = %q, want empty", gotAccessible)
	}

	// 再次显式设置非空值后应返回新值，而非 defaultAccessible。
	SetAccessiblePathes("/vol2/media")
	gotAccessible, _ = FNPathesSnapshot("/vol1/startup", "")
	if gotAccessible != "/vol2/media" {
		t.Fatalf("after explicit set FNPathesSnapshot() = %q, want %q", gotAccessible, "/vol2/media")
	}

	// ResetAccessiblePathesForTest 应干净恢复未设置状态，使回退行为可重新生效。
	ResetAccessiblePathesForTest()
	gotAccessible, _ = FNPathesSnapshot("/vol1/startup", "")
	if gotAccessible != "/vol1/startup" {
		t.Fatalf("after ResetAccessiblePathesForTest FNPathesSnapshot() = %q, want %q", gotAccessible, "/vol1/startup")
	}
}

func TestSaveConfigAtomic0600WritesMinimalBootstrapOnly(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		cfg := MakeDefaultConfig()
		cfg.Db = ConfigDb{Engine: DbEngineSqlite, SqliteFile: "atomic.db"}
		cfg.JwtSecret = "atomic-secret"
		cfg.Log.Level = "warn"
		cfg.Log.MaxSizeBytes = 32 * 1024 * 1024
		cfg.Log.MaxSizeMB = 32
		cfg.Log.MaxBackups = 9
		cfg.Log.MaxAgeDays = 14
		cfg.Log.Web = "logs/web.log"
		cfg.TrustedOrigins = []string{"https://panel.example.com"}
		cfg.Emby302 = ConfigEmby302{InsecureSkipVerify: true, ImagesOriginal: true}
		cfg.Strm = ConfigStrm{
			VideoExt:     []string{".mkv"},
			MetaExt:      []string{".nfo"},
			MinVideoSize: 250 * 1024 * 1024,
			Cron:         "0 * * * *",
		}

		// 先写入只读旧文件，验证原子替换不会遗留临时文件且可覆盖旧配置。
		targetPath := filepath.Join(configDir, ConfigFileName)
		if err := os.WriteFile(targetPath, []byte("legacy"), 0o400); err != nil {
			t.Fatal(err)
		}

		if err := SaveConfig(cfg); err != nil {
			t.Fatalf("SaveConfig() error = %v", err)
		}

		// 不得修改调用方入参。
		if cfg.Log.Web != "logs/web.log" || len(cfg.Strm.VideoExt) != 1 || cfg.Log.Level != "warn" {
			t.Fatalf("SaveConfig mutated caller struct: %+v", cfg)
		}

		entries, err := os.ReadDir(configDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".config-") && strings.HasSuffix(entry.Name(), ".tmp") {
				t.Fatalf("SaveConfig left temp file behind: %s", entry.Name())
			}
		}

		info, err := os.Stat(targetPath)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("config.yaml mode = %o, want 0600", info.Mode().Perm())
		}

		raw, err := os.ReadFile(targetPath)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, excluded := range []string{
			"strm:", "videoExt:", "metaExt:", "minVideoSize:", "web:",
			"level:", "maxSizeBytes:", "maxSizeMB:", "maxBackups:", "maxAgeDays:",
			"trustedOrigins:", "emby302:", "insecure_skip_verify:", "images_original:",
			"cacheSize:", "authServer:", "newAuthServer:", "baiDuPanAppId:", "postgresType:",
		} {
			if strings.Contains(text, excluded) {
				t.Fatalf("SaveConfig wrote excluded field %q:\n%s", excluded, text)
			}
		}
		for _, want := range []string{
			"httpHost:",
			"httpsHost:",
			"engine: sqlite",
			"sqliteFile: atomic.db",
			"jwtSecret: atomic-secret",
			"app: logs/app.log",
			"v115: logs/115.log",
			"openList: logs/openList.log",
			"tmdb: logs/tmdb.log",
			"baiduPan: logs/baidupan.log",
			"syncLogDir: logs/sync",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("SaveConfig dropped bootstrap field %q:\n%s", want, text)
			}
		}
	})
}

func TestLoadExistingConfigLegacyFieldsIgnoredAndProbed(t *testing.T) {
	oldLogger := AppLogger
	t.Cleanup(func() { AppLogger = oldLogger })

	cases := []struct {
		name         string
		yamlExtra    string
		withLog      bool
		wantHasCache bool
		wantHasBaidu bool
	}{
		{
			name:         "缺失 cacheSize 不触发旧缓存字段探测",
			yamlExtra:    "",
			withLog:      true,
			wantHasCache: false,
		},
		{
			name:         "任意旧 cacheSize 仅触发剥离探测且无 AppLogger 不 panic",
			yamlExtra:    "cacheSize: -1\n",
			withLog:      false,
			wantHasCache: true,
		},
		{
			name:         "旧 cacheSize 与 baiDuPanAppId 仅触发旧字段探测且无裁剪告警",
			yamlExtra:    "cacheSize: 33554432\nbaiDuPanAppId: CustomApp\n",
			withLog:      true,
			wantHasCache: true,
			wantHasBaidu: true,
		},
		{
			name:         "旧配置中的 strm 与 log.web 静默忽略",
			yamlExtra:    "log:\n  level: info\n  web: logs/legacy-web.log\nstrm:\n  videoExt: [.avi]\n  minVideoSize: 999\n  cron: \"0 0 * * *\"\n",
			withLog:      true,
			wantHasCache: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withTempConfigDir(t, func(configDir string) {
				var logBuf bytes.Buffer
				if tc.withLog {
					AppLogger = &QLogger{Logger: log.New(&logBuf, "", 0)}
				} else {
					AppLogger = nil
				}
				content := testSQLiteConfig + "jwtSecret: test-secret\n" + tc.yamlExtra
				if err := os.WriteFile(filepath.Join(configDir, ConfigFileName), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := LoadExistingConfig(); err != nil {
					t.Fatalf("LoadExistingConfig() error = %v", err)
				}
				if GetLegacyClassAConfig().HasCacheSizeBytes != tc.wantHasCache {
					t.Fatalf("GetLegacyClassAConfig().HasCacheSizeBytes = %v, want %v", GetLegacyClassAConfig().HasCacheSizeBytes, tc.wantHasCache)
				}
				if GetLegacyClassAConfig().HasBaiduPanAppID != tc.wantHasBaidu {
					t.Fatalf("GetLegacyClassAConfig().HasBaiduPanAppID = %v, want %v", GetLegacyClassAConfig().HasBaiduPanAppID, tc.wantHasBaidu)
				}
				if GlobalConfig.Log.Web != "" {
					t.Fatalf("GlobalConfig.Log.Web = %q, want empty", GlobalConfig.Log.Web)
				}
				if GlobalConfig.Strm.Cron != DefaultStrmCron || GlobalConfig.Strm.MinVideoSize != DefaultStrmMinVideoSizeBytes ||
					!slices.Equal(GlobalConfig.Strm.VideoExt, DefaultStrmVideoExts) || !slices.Equal(GlobalConfig.Strm.MetaExt, DefaultStrmMetaExts) {
					t.Fatalf("GlobalConfig.Strm did not use canonical defaults: %+v", GlobalConfig.Strm)
				}
				hasWarn := strings.Contains(logBuf.String(), "[WARN]")
				if tc.withLog && hasWarn {
					t.Fatalf("unexpected warn log: %q", logBuf.String())
				}
			})
		})
	}
}

func TestResolveConfigFilePathAndTLSCertPair(t *testing.T) {
	oldConfigDir, oldRootDir := ConfigDir, RootDir
	t.Cleanup(func() {
		ConfigDir, RootDir = oldConfigDir, oldRootDir
	})

	t.Run("ResolveConfigFilePath ConfigDir 优先并支持 RootDir/config 回退", func(t *testing.T) {
		root := t.TempDir()
		shareCfg := filepath.Join(root, "share-config")
		rootCfg := filepath.Join(root, "app-root", "config")
		if err := os.MkdirAll(shareCfg, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(rootCfg, 0o755); err != nil {
			t.Fatal(err)
		}
		RootDir = filepath.Join(root, "app-root")
		ConfigDir = shareCfg

		// 两者都不存在时返回 ConfigDir 目标路径。
		if got, want := ResolveConfigFilePath(".env"), filepath.Join(shareCfg, ".env"); got != want {
			t.Fatalf("neither exists: got %q, want %q", got, want)
		}

		// 仅 RootDir/config/.env 存在时回退。
		rootEnv := filepath.Join(rootCfg, ".env")
		if err := os.WriteFile(rootEnv, []byte("A=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := ResolveConfigFilePath(".env"); got != rootEnv {
			t.Fatalf("fallback to RootDir/config: got %q, want %q", got, rootEnv)
		}

		// ConfigDir 中同名目录不视为有效文件。
		shareEnv := filepath.Join(shareCfg, ".env")
		if err := os.MkdirAll(shareEnv, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := ResolveConfigFilePath(".env"); got != rootEnv {
			t.Fatalf("directory should not shadow fallback file: got %q, want %q", got, rootEnv)
		}
		if err := os.Remove(shareEnv); err != nil {
			t.Fatal(err)
		}

		// ConfigDir/.env 存在时优先返回 ConfigDir。
		if err := os.WriteFile(shareEnv, []byte("A=2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := ResolveConfigFilePath(".env"); got != shareEnv {
			t.Fatalf("ConfigDir priority: got %q, want %q", got, shareEnv)
		}

		// ConfigDir 为空时回退到 RootDir/config。
		ConfigDir = ""
		if got := ResolveConfigFilePath(".env"); got != rootEnv {
			t.Fatalf("empty ConfigDir: got %q, want %q", got, rootEnv)
		}
	})

	t.Run("ResolveTLSCertPair 优先同目录成对匹配且绝不跨目录混配", func(t *testing.T) {
		root := t.TempDir()
		shareCfg := filepath.Join(root, "share-config")
		rootDir := filepath.Join(root, "app-root")
		rootCfg := filepath.Join(rootDir, "config")
		for _, dir := range []string{shareCfg, rootCfg} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		ConfigDir = shareCfg
		RootDir = rootDir

		// 仅有 ConfigDir/server.crt 和 RootDir/config/server.key 时绝不混配。
		if err := os.WriteFile(filepath.Join(shareCfg, "server.crt"), []byte("share-crt"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootCfg, "server.key"), []byte("root-key"), 0o600); err != nil {
			t.Fatal(err)
		}
		if crt, key, ok := ResolveTLSCertPair(); ok || crt != "" || key != "" {
			t.Fatalf("cross-dir mixed pair must fail: (%q, %q, %v)", crt, key, ok)
		}

		// 补齐 RootDir/config/server.crt 后，因 ConfigDir 不成对而回退到 RootDir/config 成对证书。
		if err := os.WriteFile(filepath.Join(rootCfg, "server.crt"), []byte("root-crt"), 0o600); err != nil {
			t.Fatal(err)
		}
		crt, key, ok := ResolveTLSCertPair()
		if !ok || crt != filepath.Join(rootCfg, "server.crt") || key != filepath.Join(rootCfg, "server.key") {
			t.Fatalf("fallback pair mismatch: (%q, %q, %v)", crt, key, ok)
		}

		// 补齐 ConfigDir/server.key 后，优先使用 ConfigDir 成对证书。
		if err := os.WriteFile(filepath.Join(shareCfg, "server.key"), []byte("share-key"), 0o600); err != nil {
			t.Fatal(err)
		}
		crt, key, ok = ResolveTLSCertPair()
		if !ok || crt != filepath.Join(shareCfg, "server.crt") || key != filepath.Join(shareCfg, "server.key") {
			t.Fatalf("ConfigDir priority pair mismatch: (%q, %q, %v)", crt, key, ok)
		}
	})
}

func TestBootLogLevelOverride(t *testing.T) {
	oldLogger := AppLogger
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { AppLogger = oldLogger })

	t.Run("有效 QMS_BOOT_LOG_LEVEL 覆盖启动内存日志等级但不写回 config.yaml", func(t *testing.T) {
		withTempConfigDir(t, func(configDir string) {
			t.Setenv(BootLogLevelEnv, "DEBUG")
			// jwtSecret 留空，先验证 InitConfig 仅内存补齐且不写盘，再通过 EnsureJWTSecret 写盘确认不会回写 boot 覆盖等级。
			input := testSQLiteConfig + "log:\n  level: warn\n"
			configPath := filepath.Join(configDir, ConfigFileName)
			if err := os.WriteFile(configPath, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := InitConfig(); err != nil {
				t.Fatalf("InitConfig() error = %v", err)
			}
			if ConfiguredLogLevel() != LogLevelDebug {
				t.Fatalf("ConfiguredLogLevel() = %s, want debug", ConfiguredLogLevel().String())
			}
			if GlobalConfig.Log.Level != "warn" {
				t.Fatalf("GlobalConfig.Log.Level = %q, want warn", GlobalConfig.Log.Level)
			}
			beforePersist, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(beforePersist) != input {
				t.Fatalf("InitConfig() 不应在数据库迁移前覆写原 config.yaml:\n%s", string(beforePersist))
			}
			if err := EnsureJWTSecret(); err != nil {
				t.Fatalf("EnsureJWTSecret() error = %v", err)
			}
			saved, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(saved), "level:") {
				t.Fatalf("极简引导 config.yaml 不应持久化日志等级:\n%s", string(saved))
			}

			// 数据库加载阶段尊重 QMS_BOOT_LOG_LEVEL，且不改写 config.yaml。
			before := append([]byte(nil), saved...)
			ApplyDBLogSettings("error", 25*1024*1024, 8, 12)
			if ConfiguredLogLevel() != LogLevelDebug {
				t.Fatalf("ApplyDBLogSettings should respect QMS_BOOT_LOG_LEVEL=DEBUG, got %s", ConfiguredLogLevel().String())
			}
			if got := LogConfigSnapshot(); got.Level != "error" || got.MaxSizeBytes != 25*1024*1024 || got.MaxBackups != 8 || got.MaxAgeDays != 12 {
				t.Fatalf("ApplyDBLogSettings did not update LogConfigSnapshot: %+v", got)
			}
			after, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("ApplyDBLogSettings rewrote config.yaml")
			}

			// 运行时显式保存仍可切换日志等级。
			ApplyRuntimeLogSettings("error", 25*1024*1024, 8, 12)
			if ConfiguredLogLevel() != LogLevelError {
				t.Fatalf("after ApplyRuntimeLogSettings ConfiguredLogLevel() = %s, want error", ConfiguredLogLevel().String())
			}
			if err := SaveLogLevel(LogLevelWarn); err != nil {
				t.Fatal(err)
			}
			if ConfiguredLogLevel() != LogLevelWarn {
				t.Fatalf("after SaveLogLevel ConfiguredLogLevel() = %s, want warn", ConfiguredLogLevel().String())
			}
		})
	})

	t.Run("无效 QMS_BOOT_LOG_LEVEL 被忽略并保留配置等级", func(t *testing.T) {
		withTempConfigDir(t, func(configDir string) {
			t.Setenv(BootLogLevelEnv, "verbose")
			input := testSQLiteConfig + "jwtSecret: custom-secret\nlog:\n  level: warn\n"
			if err := os.WriteFile(filepath.Join(configDir, ConfigFileName), []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := InitConfig(); err != nil {
				t.Fatalf("InitConfig() error = %v", err)
			}
			if ConfiguredLogLevel() != LogLevelWarn {
				t.Fatalf("ConfiguredLogLevel() = %s, want warn", ConfiguredLogLevel().String())
			}
		})
	})
}

func TestLegacyClassAConfigCapture(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		yamlData := []byte(testSQLiteConfig + `jwtSecret: custom-secret
log:
  level: warn
  maxSizeMB: 32
  maxBackups: 9
  maxAgeDays: 14
trustedOrigins:
  - https://panel.example.com
emby302:
  insecure_skip_verify: true
  images_original: false
cacheSize: 67108864
authServer: https://auth.custom.example
newAuthServer: https://oauth.custom.example
baiDuPanAppId: CustomBaiduApp
`)
		path := filepath.Join(configDir, ConfigFileName)
		if err := os.WriteFile(path, yamlData, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := LoadExistingConfig(); err != nil {
			t.Fatalf("LoadExistingConfig() error = %v", err)
		}
		if GlobalConfig.Log.MaxSizeBytes != 32*1024*1024 || GlobalConfig.Log.MaxSizeMB != 0 {
			t.Fatalf("LoadExistingConfig() did not normalize legacy maxSizeMB to bytes: %+v", GlobalConfig.Log)
		}
		got := GetLegacyClassAConfig()
		if !got.HasAny() || !got.HasEmby302CustomValues() {
			t.Fatalf("expected HasAny && HasEmby302CustomValues, got %+v", got)
		}
		if !got.HasLogLevel || got.LogLevel != "warn" ||
			!got.HasMaxSizeMB || got.LogMaxSizeMB != 32 ||
			!got.HasMaxBackups || got.LogMaxBackups != 9 ||
			!got.HasMaxAgeDays || got.LogMaxAgeDays != 14 ||
			!got.HasTrustedOrigins || !slices.Equal(got.TrustedOrigins, []string{"https://panel.example.com"}) ||
			!got.HasEmby302InsecureSkip || !got.Emby302InsecureSkipVerify ||
			!got.HasEmby302ImagesOriginal || got.Emby302ImagesOriginal ||
			!got.HasCacheSizeBytes ||
			!got.HasAuthServer || !got.HasNewAuthServer || !got.HasBaiduPanAppID {
			t.Fatalf("unexpected captured legacy Class A config: %+v", got)
		}

		// ParseLegacyClassAConfigFromFile 对同一文件返回等价结果。
		parsed, err := ParseLegacyClassAConfigFromFile(path)
		if err != nil {
			t.Fatalf("ParseLegacyClassAConfigFromFile() error = %v", err)
		}
		if !reflect.DeepEqual(parsed, got) {
			t.Fatalf("ParseLegacyClassAConfigFromFile() = %+v, want %+v", parsed, got)
		}

		// 失败的 LoadExistingConfig 不应覆盖已捕获的快照。
		if err := os.WriteFile(path, []byte("db:\n  engine: mysql\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := LoadExistingConfig(); err == nil {
			t.Fatal("expected invalid engine error")
		}
		if !reflect.DeepEqual(GetLegacyClassAConfig(), got) {
			t.Fatalf("failed LoadExistingConfig clobbered LegacyClassAConfig")
		}
	})
}

func TestInitConfigDefersJWTSecretDiskWriteUntilEnsureJWTSecret(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fileName string
		secret   string
	}{
		{name: "config.yaml_empty_secret", fileName: ConfigFileName, secret: ""},
		{name: "config.yaml_default_secret", fileName: ConfigFileName, secret: DefaultJWTSecret},
		{name: "config.yml_empty_secret", fileName: legacyConfigFileName, secret: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTempConfigDir(t, func(configDir string) {
				raw := testSQLiteConfig + "cacheSize: 67108864\n"
				if tc.secret != "" {
					raw += "jwtSecret: " + tc.secret + "\n"
				}
				srcPath := filepath.Join(configDir, tc.fileName)
				if err := os.WriteFile(srcPath, []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}

				if err := InitConfig(); err != nil {
					t.Fatalf("InitConfig() error = %v", err)
				}
				if isWeakJWTSecret(GlobalConfig.JwtSecret) || len(GlobalConfig.JwtSecret) < 43 {
					t.Fatalf("InitConfig() did not hydrate strong in-memory JwtSecret: %q", GlobalConfig.JwtSecret)
				}
				hydrated := GlobalConfig.JwtSecret

				// InitConfig 不得改写原文件，也不得在 config.yml 场景下提前生成 config.yaml。
				afterInit, err := os.ReadFile(srcPath)
				if err != nil || string(afterInit) != raw {
					t.Fatalf("InitConfig() mutated %s on disk before EnsureJWTSecret", tc.fileName)
				}
				if tc.fileName == legacyConfigFileName && PathExists(ConfigFilePath()) {
					t.Fatal("InitConfig() unexpectedly created config.yaml for legacy config.yml before EnsureJWTSecret")
				}

				if err := EnsureJWTSecret(); err != nil {
					t.Fatalf("EnsureJWTSecret() error = %v", err)
				}
				if GlobalConfig.JwtSecret != hydrated {
					t.Fatalf("EnsureJWTSecret() regenerated secret: got %q, want %q", GlobalConfig.JwtSecret, hydrated)
				}
				persisted, err := os.ReadFile(ConfigFilePath())
				if err != nil {
					t.Fatalf("reading persisted config.yaml: %v", err)
				}
				if !strings.Contains(string(persisted), "jwtSecret: "+hydrated) {
					t.Fatalf("persisted config.yaml missing hydrated jwtSecret:\n%s", string(persisted))
				}
				if strings.Contains(string(persisted), "cacheSize:") {
					t.Fatalf("persisted bootstrap config.yaml kept Class A field:\n%s", string(persisted))
				}
				if runtime.GOOS != "windows" {
					info, err := os.Stat(ConfigFilePath())
					if err != nil || info.Mode().Perm() != 0o600 {
						t.Fatalf("persisted config.yaml perm = %v (err=%v), want 0600", info.Mode().Perm(), err)
					}
				}
			})
		})
	}
}
