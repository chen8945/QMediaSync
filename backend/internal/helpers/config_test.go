package helpers

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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

func TestMakeDefaultConfigDisablesEmby302InsecureSkipVerify(t *testing.T) {
	cfg := MakeDefaultConfig()
	if cfg.Emby302.InsecureSkipVerify {
		t.Fatal("Emby302.InsecureSkipVerify = true, want false")
	}
}

func TestMakeDefaultConfigLogLevelDefaultsInfo(t *testing.T) {
	cfg := MakeDefaultConfig()
	if cfg.Log.Level != "info" {
		t.Fatalf("Log.Level = %q, want info", cfg.Log.Level)
	}
}

func TestMakeDefaultConfigLogRotationDefaults(t *testing.T) {
	cfg := MakeDefaultConfig()
	if cfg.Log.App != "logs/app.log" {
		t.Fatalf("Log.App = %q, want logs/app.log", cfg.Log.App)
	}
	if cfg.Log.MaxSizeMB != 10 {
		t.Fatalf("Log.MaxSizeMB = %d, want 10", cfg.Log.MaxSizeMB)
	}
	if cfg.Log.MaxBackups != 15 {
		t.Fatalf("Log.MaxBackups = %d, want 15", cfg.Log.MaxBackups)
	}
	if cfg.Log.MaxAgeDays != 7 {
		t.Fatalf("Log.MaxAgeDays = %d, want 7", cfg.Log.MaxAgeDays)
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
				if err := SaveConfig(&GlobalConfig); err != nil {
					t.Fatal(err)
				}
				GlobalConfig = Config{}
				if err := InitConfig(); err != nil {
					t.Fatal(err)
				}
				if GlobalConfig.Emby302.ImagesOriginal != tt.want {
					t.Fatalf("saved ImagesOriginal = %v, want %v", GlobalConfig.Emby302.ImagesOriginal, tt.want)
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
		if GlobalConfig.Log.MaxSizeMB != 10 || GlobalConfig.Log.MaxBackups != 15 || GlobalConfig.Log.MaxAgeDays != 7 {
			t.Fatalf("日志轮转参数未恢复默认值: %+v", GlobalConfig.Log)
		}
	})
}

func TestSaveLogSetting保存配置并更新运行时设置(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		GlobalConfig = *MakeDefaultConfig()
		SetGlobalLogLevel(LogLevelInfo)
		if err := SaveConfig(&GlobalConfig); err != nil {
			t.Fatalf("保存初始配置失败: %v", err)
		}

		next := LogSetting{
			Level:      LogLevelWarn,
			MaxSizeMB:  20,
			MaxBackups: 5,
			MaxAgeDays: 14,
		}
		if err := SaveLogSetting(next); err != nil {
			t.Fatalf("SaveLogSetting() error = %v", err)
		}

		if ConfiguredLogLevel() != LogLevelWarn {
			t.Fatalf("ConfiguredLogLevel() = %s, want warn", ConfiguredLogLevel().String())
		}
		if GlobalConfig.Log.Level != "warn" || GlobalConfig.Log.MaxSizeMB != 20 || GlobalConfig.Log.MaxBackups != 5 || GlobalConfig.Log.MaxAgeDays != 14 {
			t.Fatalf("GlobalConfig.Log 未更新: %+v", GlobalConfig.Log)
		}
		saved, err := os.ReadFile(filepath.Join(configDir, "config.yaml"))
		if err != nil {
			t.Fatalf("读取保存后的配置失败: %v", err)
		}
		text := string(saved)
		for _, want := range []string{"level: warn", "maxSizeMB: 20", "maxBackups: 5", "maxAgeDays: 14", "app: logs/app.log"} {
			if !strings.Contains(text, want) {
				t.Fatalf("配置文件缺少 %q: %s", want, text)
			}
		}
		if strings.Contains(text, "\n    file:") {
			t.Fatalf("保存后的推荐配置不应继续写入 log.file: %s", text)
		}
	})
}

func TestSaveLogSettingConcurrentIO(t *testing.T) {
	withTempConfigDir(t, func(dir string) {
		GlobalConfig = *MakeDefaultConfig()
		if err := SaveLogSetting(LogSetting{Level: LogLevelInfo, MaxSizeMB: 10, MaxBackups: 20, MaxAgeDays: 7}); err != nil {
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
					if err := SaveLogSetting(LogSetting{Level: LogLevelInfo, MaxSizeMB: 10 + n, MaxBackups: 20 + n, MaxAgeDays: 7 + n}); err != nil {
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
				if c.MaxBackups-c.MaxSizeMB != 10 || c.MaxSizeMB-c.MaxAgeDays != 3 || runtime.MaxBackups-runtime.MaxSizeMB != 10 || runtime.MaxSizeMB-runtime.MaxAgeDays != 3 {
					t.Error("mixed configuration snapshot")
					return
				}
				_ = SyncLogDir()
			}
		})
		workers.Wait()
		current := LogConfigSnapshot()
		level, _ := ParseLogLevel(current.Level)
		if got, want := logging.Snapshot(), (logging.Settings{Level: level, MaxSizeMB: current.MaxSizeMB, MaxBackups: current.MaxBackups, MaxAgeDays: current.MaxAgeDays}); got != want {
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
		if saved.Log != current {
			t.Fatalf("persisted=%+v current=%+v", saved.Log, current)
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
	})

	ConfigDir = t.TempDir()
	GlobalConfig = Config{}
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

func TestDefaultDatabaseConfigUsesPostgres(t *testing.T) {
	cfg := MakeDefaultConfig()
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
}

func TestConfigYAMLSemanticsRoundTrip(t *testing.T) {
	withTempConfigDir(t, func(configDir string) {
		// 主配置升级后仍保留旧布尔、八进制、锚点合并和字符串语义。
		data := []byte(`defaults: &defaults
  httpHost: 127.0.0.1:12333
  cacheSize: 010
<<: *defaults
db:
  engine: sqlite
  sqliteFile: "媒体库.db"
jwtSecret: 'secret: # literal'
trustedOrigins: [https://qms.example.com]
emby302:
  insecure_skip_verify: no
  images_original: yes
strm:
  videoExt: [.mkv, .mp4]
`)
		path := filepath.Join(configDir, ConfigFileName)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := InitConfig(); err != nil {
			t.Fatal(err)
		}
		if GlobalConfig.HttpHost != "127.0.0.1:12333" || GlobalConfig.CacheSize != 8 ||
			GlobalConfig.Db.SqliteFile != "媒体库.db" || GlobalConfig.JwtSecret != "secret: # literal" ||
			GlobalConfig.Emby302.InsecureSkipVerify || !GlobalConfig.Emby302.ImagesOriginal ||
			!reflect.DeepEqual(GlobalConfig.TrustedOrigins, []string{"https://qms.example.com"}) ||
			!reflect.DeepEqual(GlobalConfig.Strm.VideoExt, []string{".mkv", ".mp4"}) {
			t.Fatal("YAML configuration semantics changed")
		}
		want := GlobalConfig
		if err := SaveConfig(&GlobalConfig); err != nil {
			t.Fatal(err)
		}
		GlobalConfig = Config{}
		if err := InitConfig(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(GlobalConfig, want) {
			t.Fatal("configuration values changed after saving and reloading")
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
			firstDone <- SaveLogSetting(LogSetting{Level: LogLevelInfo, MaxSizeMB: 20, MaxBackups: 27, MaxAgeDays: 14})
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
		if got.Level != "warn" || got.MaxSizeMB != 20 || got.MaxBackups != 27 || got.MaxAgeDays != 14 {
			t.Fatalf("stale patch: %+v", got)
		}
	})
}

func TestConfigFNPathesConcurrentAccess(t *testing.T) {
	oldAccessible := AccessiblePathesSnapshot()
	oldShare := SharePathesSnapshot()
	t.Cleanup(func() {
		SetAccessiblePathes(oldAccessible)
		SetSharePathes(oldShare)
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
