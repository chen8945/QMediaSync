package helpers

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"qmediasync/internal/logging"

	"go.yaml.in/yaml/v3"
)

var Version = "0.0.1"
var ReleaseDate = "2025-11-07"

type DbEngine string

const (
	DbEngineSqlite   DbEngine = "sqlite"
	DbEnginePostgres DbEngine = "postgres"
)

type PostgresType string

const (
	PostgresTypeEmbedded PostgresType = "embedded"
	PostgresTypeExternal PostgresType = "external"
)

type ConfigLog struct {
	File       string `yaml:"file,omitempty"` // 兼容旧 log.file，保存新配置时不再推荐使用
	Level      string `yaml:"level"`
	MaxSizeMB  int    `yaml:"maxSizeMB"`
	MaxBackups int    `yaml:"maxBackups"`
	MaxAgeDays int    `yaml:"maxAgeDays"`
	App        string `yaml:"app"`
	V115       string `yaml:"v115"`
	OpenList   string `yaml:"openList"`
	TMDB       string `yaml:"tmdb"`
	BaiduPan   string `yaml:"baiduPan"`
	Web        string `yaml:"web,omitempty"` // 仅兼容旧 YAML 解析，保存时剥离
	SyncLogDir string `yaml:"syncLogDir"`    // 同步任务的日志目录，每个同步任务会生成一个日志文件，文件名为任务 ID
}

type PostgresConfig struct {
	Host         string `yaml:"host"`
	Port         int    `yaml:"port"`
	User         string `yaml:"user"`
	Password     string `yaml:"password"`
	Database     string `yaml:"database"`
	SSL          bool   `yaml:"ssl"`
	MaxOpenConns int    `yaml:"maxOpenConns"`
	MaxIdleConns int    `yaml:"maxIdleConns"`
}

type ConfigDb struct {
	Engine         DbEngine       `yaml:"engine"`                 // 使用的数据库引擎，可选值：sqlite, postgres
	SqliteFile     string         `yaml:"sqliteFile"`             // SQLite 数据库文件路径
	PostgresType   PostgresType   `yaml:"postgresType,omitempty"` // 仅识别旧配置，保存时不再写出
	PostgresConfig PostgresConfig `yaml:"postgresConfig"`         // PostgreSQL 数据库配置
}

// Validate 校验当前支持的数据库配置并拒绝旧内嵌模式。
func (config ConfigDb) Validate() error {
	switch config.Engine {
	case DbEngineSqlite:
		if strings.TrimSpace(config.SqliteFile) == "" {
			return fmt.Errorf("SQLite 数据库文件未配置")
		}
	case DbEnginePostgres:
		switch config.PostgresType {
		case "", PostgresTypeExternal:
		case PostgresTypeEmbedded:
			return fmt.Errorf("此版本已移除内嵌 PostgreSQL 和自动迁移，请先妥善处理旧数据库并配置 SQLite 或 PostgreSQL")
		default:
			return fmt.Errorf("不支持的 PostgreSQL 模式 %q", config.PostgresType)
		}
		pg := config.PostgresConfig
		if strings.TrimSpace(pg.Host) == "" || strings.TrimSpace(pg.User) == "" || strings.TrimSpace(pg.Database) == "" {
			return fmt.Errorf("PostgreSQL 的地址、用户名或数据库名未正确配置")
		}
		if pg.Port < 1 || pg.Port > 65535 {
			return fmt.Errorf("PostgreSQL 端口必须在 1 到 65535 之间")
		}
	default:
		return fmt.Errorf("不支持的数据库引擎 %q，请配置 sqlite 或 postgres", config.Engine)
	}
	return nil
}

type ConfigStrm struct {
	VideoExt     []string `yaml:"videoExt"`
	MinVideoSize int64    `yaml:"minVideoSize"` // 最小视频大小，单位字节
	MetaExt      []string `yaml:"metaExt"`
	Cron         string   `yaml:"cron"` // 定时任务表达式
}

// ConfigEmby302 表示 Emby 302 代理配置。
type ConfigEmby302 struct {
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"` // 是否跳过 Emby 302 出站 HTTPS 证书校验
	ImagesOriginal     bool `yaml:"images_original"`      // 是否请求 Emby 海报、背景等图片的原图
}

type Config struct {
	Log            ConfigLog     `yaml:"log"`
	Db             ConfigDb      `yaml:"db"`
	CacheSize      int           `yaml:"cacheSize"` // 直链与版本查询的内存缓存大小（字节），默认 20 MiB，范围 8–512 MiB
	JwtSecret      string        `yaml:"jwtSecret"`
	HttpHost       string        `yaml:"httpHost"`       // HTTP 主机地址
	HttpsHost      string        `yaml:"httpsHost"`      // HTTPS 主机地址
	TrustedOrigins []string      `yaml:"trustedOrigins"` // 允许携带浏览器登录凭证的跨源前端来源
	Strm           ConfigStrm    `yaml:"strm,omitempty"`
	Emby302        ConfigEmby302 `yaml:"emby302"`
	AuthServer     string        `yaml:"authServer"`
	NewAuthServer  string        `yaml:"newAuthServer"`
	BaiDuPanAppId  string        `yaml:"baiDuPanAppId"`
}

// LegacyClassAConfig 记录读取旧 config.yaml 时捕获的 A 类业务/运维配置及其显式存在标记，
// 仅供 74 -> 75 单版本迁移原子回填数据库使用，运行时配置以数据库与 configruntime 为准。
type LegacyClassAConfig struct {
	LogLevel      string
	HasLogLevel   bool
	LogMaxSizeMB  int
	HasMaxSizeMB  bool
	LogMaxBackups int
	HasMaxBackups bool
	LogMaxAgeDays int
	HasMaxAgeDays bool

	TrustedOrigins    []string
	HasTrustedOrigins bool

	Emby302ImagesOriginal     bool
	HasEmby302ImagesOriginal  bool
	Emby302InsecureSkipVerify bool
	HasEmby302InsecureSkip    bool

	AuthServer       string
	HasAuthServer    bool
	NewAuthServer    string
	HasNewAuthServer bool
	BaiduPanAppID    string
	HasBaiduPanAppID bool

	CacheSizeBytes    int
	HasCacheSizeBytes bool
}

// HasEmby302CustomValues 返回旧 config.yaml 中的 emby302 配置是否存在非默认自定义值。
func (c LegacyClassAConfig) HasEmby302CustomValues() bool {
	return c.Emby302ImagesOriginal || c.Emby302InsecureSkipVerify
}

// HasAny 返回旧 config.yaml 是否显式包含任何 A 类待迁移配置字段。
func (c LegacyClassAConfig) HasAny() bool {
	return c.HasLogLevel || c.HasMaxSizeMB || c.HasMaxBackups || c.HasMaxAgeDays ||
		c.HasTrustedOrigins || c.HasEmby302ImagesOriginal || c.HasEmby302InsecureSkip ||
		c.HasAuthServer || c.HasNewAuthServer || c.HasBaiduPanAppID || c.HasCacheSizeBytes
}

type legacyClassAYAMLProbe struct {
	Log *struct {
		Level      *string `yaml:"level"`
		MaxSizeMB  *int    `yaml:"maxSizeMB"`
		MaxBackups *int    `yaml:"maxBackups"`
		MaxAgeDays *int    `yaml:"maxAgeDays"`
	} `yaml:"log"`
	TrustedOrigins *[]string `yaml:"trustedOrigins"`
	Emby302        *struct {
		InsecureSkipVerify *bool `yaml:"insecure_skip_verify"`
		ImagesOriginal     *bool `yaml:"images_original"`
	} `yaml:"emby302"`
	AuthServer    *string `yaml:"authServer"`
	NewAuthServer *string `yaml:"newAuthServer"`
	BaiDuPanAppId *string `yaml:"baiDuPanAppId"`
	CacheSize     *int    `yaml:"cacheSize"`
}

type bootstrapConfigLog struct {
	App        string `yaml:"app"`
	V115       string `yaml:"v115"`
	OpenList   string `yaml:"openList"`
	TMDB       string `yaml:"tmdb"`
	BaiduPan   string `yaml:"baiduPan"`
	SyncLogDir string `yaml:"syncLogDir"`
}

type bootstrapConfigFile struct {
	HttpHost  string             `yaml:"httpHost"`
	HttpsHost string             `yaml:"httpsHost"`
	Db        ConfigDb           `yaml:"db"`
	JwtSecret string             `yaml:"jwtSecret"`
	Log       bootstrapConfigLog `yaml:"log"`
}

var (
	legacyClassAMu     sync.RWMutex
	legacyClassAConfig LegacyClassAConfig
)

// GetLegacyClassAConfig 返回最近一次 LoadExistingConfig 读取到的只读旧 A 类配置快照。
func GetLegacyClassAConfig() LegacyClassAConfig {
	legacyClassAMu.RLock()
	defer legacyClassAMu.RUnlock()
	copied := legacyClassAConfig
	copied.TrustedOrigins = slices.Clone(legacyClassAConfig.TrustedOrigins)
	return copied
}

// ResetLegacyClassAConfig 重置内存中的旧 A 类配置快照，供测试清理使用。
func ResetLegacyClassAConfig() {
	legacyClassAMu.Lock()
	legacyClassAConfig = LegacyClassAConfig{}
	legacyClassAMu.Unlock()
}

// ParseLegacyClassAConfigFromFile 只读解析指定配置文件中的旧 A 类配置字段。
func ParseLegacyClassAConfigFromFile(configPath string) (LegacyClassAConfig, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return LegacyClassAConfig{}, fmt.Errorf("读取配置文件失败：%w", err)
	}
	return parseLegacyClassAConfig(data)
}

func parseLegacyClassAConfig(data []byte) (LegacyClassAConfig, error) {
	var probe legacyClassAYAMLProbe
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return LegacyClassAConfig{}, fmt.Errorf("解析配置文件失败：%w", err)
	}
	var captured LegacyClassAConfig
	if probe.Log != nil {
		if probe.Log.Level != nil {
			captured.LogLevel = *probe.Log.Level
			captured.HasLogLevel = true
		}
		if probe.Log.MaxSizeMB != nil {
			captured.LogMaxSizeMB = *probe.Log.MaxSizeMB
			captured.HasMaxSizeMB = true
		}
		if probe.Log.MaxBackups != nil {
			captured.LogMaxBackups = *probe.Log.MaxBackups
			captured.HasMaxBackups = true
		}
		if probe.Log.MaxAgeDays != nil {
			captured.LogMaxAgeDays = *probe.Log.MaxAgeDays
			captured.HasMaxAgeDays = true
		}
	}
	if probe.TrustedOrigins != nil {
		captured.TrustedOrigins = slices.Clone(*probe.TrustedOrigins)
		captured.HasTrustedOrigins = true
	}
	if probe.Emby302 != nil {
		if probe.Emby302.ImagesOriginal != nil {
			captured.Emby302ImagesOriginal = *probe.Emby302.ImagesOriginal
			captured.HasEmby302ImagesOriginal = true
		}
		if probe.Emby302.InsecureSkipVerify != nil {
			captured.Emby302InsecureSkipVerify = *probe.Emby302.InsecureSkipVerify
			captured.HasEmby302InsecureSkip = true
		}
	}
	if probe.AuthServer != nil {
		captured.AuthServer = *probe.AuthServer
		captured.HasAuthServer = true
	}
	if probe.NewAuthServer != nil {
		captured.NewAuthServer = *probe.NewAuthServer
		captured.HasNewAuthServer = true
	}
	if probe.BaiDuPanAppId != nil {
		captured.BaiduPanAppID = *probe.BaiDuPanAppId
		captured.HasBaiduPanAppID = true
	}
	if probe.CacheSize != nil {
		captured.CacheSizeBytes = *probe.CacheSize
		captured.HasCacheSizeBytes = true
	}
	return captured, nil
}

var GlobalConfig Config

var RootDir string
var ConfigDir string

var SharePathes string
var AccessiblePathes string
var fnPathMu sync.RWMutex

// SetAccessiblePathes 线程安全地设置飞牛有权限访问的目录列表。
func SetAccessiblePathes(paths string) {
	fnPathMu.Lock()
	defer fnPathMu.Unlock()
	AccessiblePathes = paths
}

// AccessiblePathesSnapshot 线程安全地获取飞牛有权限访问的目录列表。
func AccessiblePathesSnapshot() string {
	fnPathMu.RLock()
	defer fnPathMu.RUnlock()
	return AccessiblePathes
}

// SetSharePathes 线程安全地设置飞牛共享目录列表。
func SetSharePathes(paths string) {
	fnPathMu.Lock()
	defer fnPathMu.Unlock()
	SharePathes = paths
}

// SharePathesSnapshot 线程安全地获取飞牛共享目录列表。
func SharePathesSnapshot() string {
	fnPathMu.RLock()
	defer fnPathMu.RUnlock()
	return SharePathes
}

// FNPathesSnapshot 在读写锁保护下按需初始化并返回飞牛可访问目录与共享目录快照。
func FNPathesSnapshot(defaultAccessible, share string) (string, string) {
	fnPathMu.Lock()
	defer fnPathMu.Unlock()
	if AccessiblePathes == "" && defaultAccessible != "" {
		AccessiblePathes = defaultAccessible
	}
	SharePathes = share
	return AccessiblePathes, SharePathes
}

var IsFnOS bool
var IsRelease bool
var DEFAULT_TMDB_ACCESS_TOKEN = ""
var DEFAULT_TMDB_API_KEY = ""
var DEFAULT_SC_API_KEY = ""
var OAuthRelayEncryptionKey = "" // 生效值：网盘 OAuth 中转共享 AES 密钥，环境变量优先于 ldflags 注入
var DEFAULT_FANART_API_KEY = ""  // 默认基线：环境变量 > ldflags

const (
	ConfigFileName            = "config.yaml"
	legacyConfigFileName      = "config.yml"
	DefaultJWTSecret          = "QMediaSync-JWT-TOKEN-250706"
	legacyDefaultJWTSecret    = "Q115-STRM-JWT-TOKEN-250706"
	DefaultCacheSizeBytes     = 20 * 1024 * 1024
	MinCacheSizeBytes         = 8 * 1024 * 1024
	MaxCacheSizeBytes         = 512 * 1024 * 1024
	DefaultAuthServer         = "https://api.mqfamily.top"
	DefaultNewAuthServer      = "https://oauth.qmediasync.cn"
	DefaultBaiduPanAppID      = "QMediaSync"
	DefaultStrmCron           = "30 * * * *"
	DefaultStrmMinVideoSizeMB = 100
	defaultLogMaxSizeMB       = logging.DefaultMaxSizeMB
	defaultLogMaxBackups      = logging.DefaultMaxBackups
	defaultLogMaxAgeDays      = logging.DefaultMaxAgeDays
)

var (
	// DefaultStrmVideoExts 定义 STRM 识别的默认视频扩展名列表。
	DefaultStrmVideoExts = []string{".mp4", ".mkv", ".avi", ".mov", ".wmv", ".flv", ".webm", ".m4v", ".3gp", ".ts"}
	// DefaultStrmMetaExts 定义 STRM 识别的默认元数据扩展名列表。
	DefaultStrmMetaExts = []string{".jpg", ".jpeg", ".png", ".webp", ".nfo", ".srt", ".ass", ".svg", ".sup", ".lrc"}
)

var (
	configSaveMu     sync.Mutex
	jwtSecretMu      sync.Mutex
	pendingJWTSecret string
)

func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// ResolveConfigFilePath 按 ConfigDir 优先、RootDir/config 回退的顺序解析配置文件路径。
func ResolveConfigFilePath(filename string) string {
	if ConfigDir != "" {
		candidate := filepath.Join(ConfigDir, filename)
		if regularFileExists(candidate) {
			return candidate
		}
	}
	if RootDir != "" {
		fallback := filepath.Join(RootDir, "config", filename)
		if regularFileExists(fallback) {
			return fallback
		}
	}
	if ConfigDir != "" {
		return filepath.Join(ConfigDir, filename)
	}
	if RootDir != "" {
		return filepath.Join(RootDir, "config", filename)
	}
	return filename
}

func certPairInDir(dir string) (string, string, bool) {
	if dir == "" {
		return "", "", false
	}
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if regularFileExists(certFile) && regularFileExists(keyFile) {
		return certFile, keyFile, true
	}
	return "", "", false
}

// ResolveTLSCertPair 按 ConfigDir 优先、RootDir/config 回退解析成对的 TLS 证书与私钥路径，不跨目录混配。
func ResolveTLSCertPair() (certFile, keyFile string, ok bool) {
	if cert, key, ok := certPairInDir(ConfigDir); ok {
		return cert, key, true
	}
	if RootDir != "" {
		if cert, key, ok := certPairInDir(filepath.Join(RootDir, "config")); ok {
			return cert, key, true
		}
	}
	return "", "", false
}

func ConfigFilePath() string {
	return filepath.Join(ConfigDir, ConfigFileName)
}

func ExistingConfigFilePath() string {
	configPath := ConfigFilePath()
	if PathExists(configPath) {
		return configPath
	}
	legacyConfigPath := filepath.Join(ConfigDir, legacyConfigFileName)
	if PathExists(legacyConfigPath) {
		return legacyConfigPath
	}
	return configPath
}

func HasConfigFile() bool {
	return PathExists(ConfigFilePath()) || PathExists(filepath.Join(ConfigDir, legacyConfigFileName))
}

// InitConfig 加载配置文件并在内存中补齐缺失或默认的 JWT 密钥，不提前写回磁盘。
// 数据库启动并完成迁移提交后，应调用 EnsureJWTSecret 将自动生成的密钥持久化到引导 config.yaml。
func InitConfig() error {
	if err := LoadExistingConfig(); err != nil {
		return err
	}
	return EnsureJWTSecretInMemory()
}

// LoadExistingConfig 读取已有配置并补齐内存默认值，不生成密钥或写回配置文件。
func LoadExistingConfig() error {
	configPath := ExistingConfigFilePath()
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败：%w", err)
	}
	// 从配置文件加载
	var config Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("解析配置文件失败：%w", err)
	}
	if err := config.Db.Validate(); err != nil {
		return err
	}
	captured, err := parseLegacyClassAConfig(data)
	if err != nil {
		return err
	}
	legacyClassAMu.Lock()
	legacyClassAConfig = captured
	legacyClassAMu.Unlock()
	clearPendingJWTSecret()

	GlobalConfig = config
	// 忽略旧 YAML 中的 strm.* 与 log.web，内存默认值由程序内置常量提供。
	GlobalConfig.Strm = ConfigStrm{
		VideoExt:     slices.Clone(DefaultStrmVideoExts),
		MetaExt:      slices.Clone(DefaultStrmMetaExts),
		MinVideoSize: DefaultStrmMinVideoSizeMB,
		Cron:         DefaultStrmCron,
	}
	GlobalConfig.CacheSize = normalizeCacheSize(GlobalConfig.CacheSize)
	if GlobalConfig.AuthServer == "" {
		GlobalConfig.AuthServer = DefaultAuthServer
	}
	if GlobalConfig.NewAuthServer == "" {
		GlobalConfig.NewAuthServer = DefaultNewAuthServer
	}
	if strings.TrimSpace(GlobalConfig.BaiDuPanAppId) == "" {
		GlobalConfig.BaiDuPanAppId = DefaultBaiduPanAppID
	}
	normalizeLogConfig(&GlobalConfig.Log)
	publishLogConfig(GlobalConfig.Log)
	ApplyBootLogLevelOverride()
	return nil
}

func logConfigWarn(format string, args ...any) {
	if AppLogger != nil && AppLogger.Logger != nil {
		AppLogger.Warnf(format, args...)
		return
	}
	log.Printf("WARN: "+format, args...)
}

func normalizeCacheSize(size int) int {
	if size <= 0 {
		if size < 0 {
			logConfigWarn("配置的 cacheSize=%d 无效，已回退到默认值 %d 字节", size, DefaultCacheSizeBytes)
		}
		return DefaultCacheSizeBytes
	}
	if size < MinCacheSizeBytes {
		logConfigWarn("配置的 cacheSize=%d 小于下限 %d 字节，已调整为 %d 字节", size, MinCacheSizeBytes, MinCacheSizeBytes)
		return MinCacheSizeBytes
	}
	if size > MaxCacheSizeBytes {
		logConfigWarn("配置的 cacheSize=%d 超过上限 %d 字节，已调整为 %d 字节", size, MaxCacheSizeBytes, MaxCacheSizeBytes)
		return MaxCacheSizeBytes
	}
	return size
}

func generateRandomJWTSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成 JWT 密钥失败：%w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func isWeakJWTSecret(secret string) bool {
	return secret == "" || secret == DefaultJWTSecret || secret == legacyDefaultJWTSecret
}

func clearPendingJWTSecret() {
	jwtSecretMu.Lock()
	pendingJWTSecret = ""
	jwtSecretMu.Unlock()
}

// EnsureJWTSecretInMemory 当内存中的 jwtSecret 为空或为公开默认值时生成强随机密钥，
// 但不立即写回配置文件，避免在数据库迁移前覆盖包含旧 A 类业务字段的磁盘配置。
func EnsureJWTSecretInMemory() error {
	if !isWeakJWTSecret(GlobalConfig.JwtSecret) {
		return nil
	}
	secret, err := generateRandomJWTSecret()
	if err != nil {
		return err
	}
	GlobalConfig.JwtSecret = secret
	jwtSecretMu.Lock()
	pendingJWTSecret = secret
	jwtSecretMu.Unlock()
	return nil
}

// EnsureJWTSecret 确保存在强随机 JWT 密钥并将其原子持久化到 0600 引导 config.yaml。
func EnsureJWTSecret() error {
	if err := EnsureJWTSecretInMemory(); err != nil {
		return err
	}
	jwtSecretMu.Lock()
	needPersist := pendingJWTSecret != "" && pendingJWTSecret == GlobalConfig.JwtSecret
	if pendingJWTSecret != "" && pendingJWTSecret != GlobalConfig.JwtSecret {
		pendingJWTSecret = ""
	}
	jwtSecretMu.Unlock()
	if !needPersist {
		return nil
	}
	if err := SaveConfig(&GlobalConfig); err != nil {
		return fmt.Errorf("保存自动生成的 JWT 密钥失败：%w", err)
	}
	if AppLogger != nil && AppLogger.Logger != nil {
		AppLogger.Warnf("检测到 jwtSecret 为空或为公开默认值，已自动生成强随机密钥并写回配置")
	}
	return nil
}

func LoadEnvFromFile(envPath string) error {
	f, err := os.Open(envPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Printf("环境变量配置文件不存在：%s\n", envPath)
			return nil
		}
		return err
	}
	defer f.Close()
	fmt.Printf("已加载环境变量配置文件：%s\n", envPath)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		if key == "" {
			continue
		}
		value := line[idx+1:]
		os.Setenv(key, value)
		// fmt.Printf("Loaded env: %s=%s\n", key, value)
	}

	return scanner.Err()
}

func loadYaml(configPath string, cfg any) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败：%w", err)
	}

	if err := yaml.Unmarshal(data, cfg); err != nil {
		return fmt.Errorf("解析配置文件失败：%w", err)
	}

	return nil
}

// SaveConfig 原子写入最小化引导配置文件并强制使用 0600 权限，
// 仅持久化宿主机监听地址、数据库连接、JWT 密钥与引导日志路径。
func SaveConfig(config *Config) error {
	if config == nil {
		return errors.New("配置不能为空")
	}
	if err := config.Db.Validate(); err != nil {
		return err
	}
	logCopy := config.Log
	normalizeLogConfig(&logCopy)
	dbCopy := config.Db
	dbCopy.PostgresType = ""
	bootstrap := bootstrapConfigFile{
		HttpHost:  config.HttpHost,
		HttpsHost: config.HttpsHost,
		Db:        dbCopy,
		JwtSecret: config.JwtSecret,
		Log: bootstrapConfigLog{
			App:        logCopy.App,
			V115:       logCopy.V115,
			OpenList:   logCopy.OpenList,
			TMDB:       logCopy.TMDB,
			BaiduPan:   logCopy.BaiduPan,
			SyncLogDir: logCopy.SyncLogDir,
		},
	}
	configPath := ConfigFilePath()
	configData, err := yaml.Marshal(&bootstrap)
	if err != nil {
		return err
	}

	configSaveMu.Lock()
	defer configSaveMu.Unlock()
	if err := writeFileAtomic0600(configPath, configData); err != nil {
		return err
	}
	jwtSecretMu.Lock()
	if pendingJWTSecret != "" && config.JwtSecret == pendingJWTSecret {
		pendingJWTSecret = ""
	}
	jwtSecretMu.Unlock()
	return nil
}

func writeFileAtomic0600(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	tmpFile, err := os.CreateTemp(dir, ".config-*.yaml.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	closed := false
	defer func() {
		if !closed {
			_ = tmpFile.Close()
		}
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		return err
	}
	closed = true
	if err := tmpFile.Close(); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		if runtime.GOOS != "windows" {
			return err
		}
		if _, statErr := os.Stat(targetPath); statErr != nil {
			return err
		}
		if chmodErr := os.Chmod(targetPath, 0o600); chmodErr != nil {
			return err
		}
		if retryErr := os.Rename(tmpPath, targetPath); retryErr != nil {
			return retryErr
		}
	}
	cleanup = false
	if err := os.Chmod(targetPath, 0o600); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if dirHandle, err := os.Open(dir); err == nil {
			_ = dirHandle.Sync()
			_ = dirHandle.Close()
		}
	}
	return nil
}

func MakeDefaultConfig() *Config {
	return &Config{
		Log: ConfigLog{
			Level:      LogLevelInfo.String(),
			MaxSizeMB:  defaultLogMaxSizeMB,
			MaxBackups: defaultLogMaxBackups,
			MaxAgeDays: defaultLogMaxAgeDays,
			App:        "logs/app.log",
			V115:       "logs/115.log",
			OpenList:   "logs/openList.log",
			TMDB:       "logs/tmdb.log",
			BaiduPan:   "logs/baidupan.log",
			SyncLogDir: "logs/sync",
		},
		Db: ConfigDb{
			Engine:     DbEnginePostgres,
			SqliteFile: "qmediasync.db",
			PostgresConfig: PostgresConfig{
				Host:         "localhost",
				Port:         5432,
				User:         "qms",
				Password:     "qms123456",
				Database:     "qms",
				MaxOpenConns: 25,
				MaxIdleConns: 25,
			},
		},
		CacheSize:      DefaultCacheSizeBytes,
		JwtSecret:      DefaultJWTSecret,
		HttpHost:       ":12333",
		HttpsHost:      ":12332",
		TrustedOrigins: []string{},
		AuthServer:     DefaultAuthServer,
		NewAuthServer:  DefaultNewAuthServer,
		BaiDuPanAppId:  DefaultBaiduPanAppID,
		Strm: ConfigStrm{
			VideoExt:     slices.Clone(DefaultStrmVideoExts),
			MetaExt:      slices.Clone(DefaultStrmMetaExts),
			MinVideoSize: DefaultStrmMinVideoSizeMB,
			Cron:         DefaultStrmCron,
		},
		Emby302: ConfigEmby302{
			InsecureSkipVerify: false,
			ImagesOriginal:     false,
		},
	}
}
