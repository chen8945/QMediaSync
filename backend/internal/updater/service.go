package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/updater/github"
	"qmediasync/internal/validation"
)

const (
	// DefaultRepoOwner 是官方 GitHub 仓库所有者。
	DefaultRepoOwner = "chen8945"
	// DefaultRepoName 是官方 GitHub 仓库名。
	DefaultRepoName = "QMediaSync"
	// DefaultReleaseChannel 是唯一受支持的在线更新发布渠道。
	DefaultReleaseChannel = "github"
	// ReleaseCacheKey 是最新版本列表在内存缓存中的键名。
	ReleaseCacheKey = "latest_releases"
	// ReleaseCacheTTLSeconds 是最新版本列表缓存有效期（秒）。
	ReleaseCacheTTLSeconds = 3600
	// DefaultReleaseLimit 是默认拉取的最新稳定版数量上限。
	DefaultReleaseLimit = 5

	// PublicFailureMessage 是对外更新进度快照使用的脱敏失败文案。
	PublicFailureMessage = "更新失败，请查看日志后重试"
	// CancelledMessage 是用户主动取消更新时的状态文案。
	CancelledMessage = "用户取消更新"
)

// 错误码常量，与前端及控制器 HTTP API 契约保持一致。
const (
	ErrCodeUnsupported       = "UPDATE_UNSUPPORTED"
	ErrCodeInstallDirUnwrite = "UPDATE_INSTALL_DIRECTORY_UNWRITABLE"
	ErrCodeInProgress        = "UPDATE_IN_PROGRESS"
	ErrCodeNotRunning        = "UPDATE_NOT_RUNNING"
	ErrCodeCannotCancel      = "UPDATE_CANNOT_CANCEL"
	ErrCodeTargetUnavailable = "UPDATE_TARGET_UNAVAILABLE"
	ErrCodeReleaseLookupFail = "UPDATE_RELEASE_LOOKUP_FAILED"
	ErrCodeSourceUnavailable = "UPDATE_SOURCE_UNAVAILABLE"
	ErrCodeChecksumMissing   = "UPDATE_CHECKSUM_MISSING"
	ErrCodeSignatureMissing  = "UPDATE_SIGNATURE_MISSING"
	ErrCodeSigningKeyMissing = "UPDATE_SIGNING_KEY_MISSING"
)

// 编排层哨兵错误，便于调用方使用 errors.Is 判定业务失败类型。
var (
	ErrUnsupportedRuntime   = errors.New("当前运行方式不支持在线更新，请手动下载安装")
	ErrInstallDirUnwritable = errors.New("安装目录不可写，无法在线更新，请手动下载安装")
	ErrUpdateInProgress     = errors.New("正在更新中")
	ErrUpdateNotRunning     = errors.New("未开始更新")
	ErrUpdateCannotCancel   = errors.New("正在安装更新，无法取消")
	ErrReleaseLookupFailed  = errors.New("获取版本信息失败，请稍后重试")
	ErrSourceUnavailable    = errors.New("无法连接 GitHub，请检查网络或代理设置后重试")
	ErrChecksumMissing      = errors.New("该版本未发布校验文件，无法在线更新，请手动下载安装")
	ErrSignatureMissing     = errors.New("该版本未发布签名文件，无法校验发布签名，请手动下载安装")
	ErrSigningKeyMissing    = errors.New("当前构建未内置发布签名公钥，无法执行在线更新，请手动下载安装")
)

// OperationError 描述在线更新编排失败的结构化业务错误。
type OperationError struct {
	HTTPStatus int
	Code       string
	Message    string
	Sentinel   error
	Cause      error
}

// Error 返回面向日志的错误描述。
func (e *OperationError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s：%v", e.Message, e.Cause)
	}
	return e.Message
}

// Unwrap 暴露哨兵错误与底层原因，便于 errors.Is / errors.AsType 匹配。
func (e *OperationError) Unwrap() []error {
	if e == nil {
		return nil
	}
	var errs []error
	if e.Sentinel != nil {
		errs = append(errs, e.Sentinel)
	}
	if e.Cause != nil {
		errs = append(errs, e.Cause)
	}
	return errs
}

// UpdateStatus 表示对外公开的更新进度状态（与前端 UpdateStatus 契约保持一致）。
type UpdateStatus string

const (
	StatusIdle        UpdateStatus = "idle"
	StatusDownloading UpdateStatus = "downloading"
	StatusInstall     UpdateStatus = "install"
	StatusCompleted   UpdateStatus = "completed"
	StatusFailed      UpdateStatus = "failed"
	StatusCancelled   UpdateStatus = "cancelled"
)

// UpdatePhase 表示更新状态机内部的细粒度阶段，不改变对外 JSON status 契约。
type UpdatePhase string

const (
	PhaseIdle        UpdatePhase = "idle"
	PhaseDownloading UpdatePhase = "downloading"
	PhaseVerifying   UpdatePhase = "verifying"
	PhaseInstalling  UpdatePhase = "installing"
	PhaseHandedOff   UpdatePhase = "handed_off"
	PhaseCompleted   UpdatePhase = "completed"
	PhaseFailed      UpdatePhase = "failed"
	PhaseCancelled   UpdatePhase = "cancelled"
)

// PlatformMode 表示当前运行环境对应的在线更新安装方式。
type PlatformMode string

const (
	PlatformUnsupported PlatformMode = "unsupported"
	PlatformWindows     PlatformMode = "windows"
	PlatformDocker      PlatformMode = "docker"
	PlatformSystemd     PlatformMode = "systemd"
)

// ReleaseVersion 是面向接口与前端展示的精简版本条目。
type ReleaseVersion struct {
	Version     string `json:"version"`
	PublishedAt int64  `json:"published_at"` // 发布时间戳（Unix 毫秒）
	Date        string `json:"date"`
	Note        string `json:"note"`
	URL         string `json:"url"`
	Current     bool   `json:"current"`
	Latest      bool   `json:"latest"`
}

// UpdateProgress 描述对外可安全序列化的更新进度快照。
type UpdateProgress struct {
	Version      string      `json:"version"`
	DownloadURL  string      `json:"downloadURL"`
	Progress     int         `json:"progress"`
	TotalSize    int64       `json:"total_size"`
	Downloaded   int64       `json:"downloaded"`
	Checksum     string      `json:"checksum"`
	Status       string      `json:"status"`
	ErrorMessage string      `json:"error_message,omitempty"`
	Phase        UpdatePhase `json:"-"`
}

// ReleaseCache 定义版本列表缓存所需的最小读写能力。
type ReleaseCache interface {
	Get(key string) []byte
	Set(key string, value []byte, expire int) error
}

// ServiceOptions 配置 updater.Service 的可注入依赖；零值自动使用生产默认实现。
type ServiceOptions struct {
	Owner              string
	Repo               string
	ReleaseLimit       int
	UserAgent          string
	CurrentVersion     func() string
	ConfigDir          func() string
	RootDir            func() string
	BaseContext        func() context.Context
	Cache              ReleaseCache
	GitHubManager      func() *github.Manager
	DetectPlatform     func() PlatformMode
	IsDirWritable      func(dir string) bool
	RunsInstalledBin   func(rootDir string) bool
	ListStableReleases func(ctx context.Context, limit int) ([]ReleaseInfo, error)
	ResolveRelease     func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error)
	GetDownloadAccess  func(ctx context.Context) (*github.GitHubAccess, error)
	DownloadAsset      func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error
	VerifyPackage      func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error
	InstallWindows     func(archivePath, configDir string) error
	TriggerWindows     func(configDir string) error
	InstallDocker      func(archivePath, rootDir string) error
	InstallSystemd     func(archivePath, rootDir string) error
	StopForRestart     func()
	OnPhaseChange      func(phase UpdatePhase, progress UpdateProgress)
}

type updateTask struct {
	version     string
	downloadURL string
	progress    int
	totalSize   int64
	downloaded  int64
	checksum    string
	status      UpdateStatus
	phase       UpdatePhase
	publicErr   string
	internalErr string
	ctx         context.Context
	done        chan struct{}
}

// Service 负责在线更新的版本查询、单飞并发防护、下载校验状态机及平台安装交接。
type Service struct {
	opts ServiceOptions

	mu      sync.RWMutex
	baseCtx context.Context
	current *updateTask
	cancel  context.CancelFunc
}

// DefaultService 是应用共享的默认在线更新编排服务。
var DefaultService = NewService(ServiceOptions{})

// NewService 创建独立的在线更新编排服务实例。
func NewService(opts ServiceOptions) *Service {
	return &Service{
		opts: opts,
	}
}

// SupportsOnlineUpdate 判断当前运行方式是否支持在线下载并替换程序文件；飞牛由应用商店更新。
// Docker 只认入口脚本导出的 DOCKER=1：绕过入口脚本运行的容器没有更新监视器和重启循环。
func SupportsOnlineUpdate() bool {
	return DetectPlatformMode() != PlatformUnsupported
}

// IsSystemdOnlineUpdate 判断当前是否运行在允许在线更新的 systemd 服务中。
func IsSystemdOnlineUpdate() bool {
	return runtime.GOOS == "linux" && os.Getenv("DOCKER") != "1" &&
		os.Getenv("QMS_SYSTEMD_UPDATE") == "1" && os.Getenv("INVOCATION_ID") != ""
}

// DetectPlatformMode 识别当前进程的在线更新安装模式。
func DetectPlatformMode() PlatformMode {
	if helpers.IsFnOS {
		return PlatformUnsupported
	}
	if runtime.GOOS == "windows" {
		return PlatformWindows
	}
	if os.Getenv("DOCKER") == "1" {
		return PlatformDocker
	}
	if IsSystemdOnlineUpdate() {
		return PlatformSystemd
	}
	return PlatformUnsupported
}

// RunsInstalledBinary 判断运行中的程序是否为 rootDir 下的 QMediaSync。
func RunsInstalledBinary(rootDir string) bool {
	exe, err := executablePath()
	return err == nil && exe == filepath.Join(rootDir, "QMediaSync")
}

// IsDirWritable 通过创建临时文件判断目录可写，能同时反映权限和只读挂载。
func IsDirWritable(dir string) bool {
	file, err := os.CreateTemp(dir, ".qms-write-check-*")
	if err != nil {
		return false
	}
	name := file.Name()
	_ = file.Close()
	_ = os.Remove(name)
	return true
}

// SetBaseContext 设置后台更新任务继承的生命周期上下文（例如应用停机上下文）。
func (s *Service) SetBaseContext(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.baseCtx = ctx
}

func (s *Service) owner() string {
	if s.opts.Owner != "" {
		return s.opts.Owner
	}
	return DefaultRepoOwner
}

func (s *Service) repo() string {
	if s.opts.Repo != "" {
		return s.opts.Repo
	}
	return DefaultRepoName
}

func (s *Service) releaseLimit() int {
	if s.opts.ReleaseLimit > 0 {
		return s.opts.ReleaseLimit
	}
	return DefaultReleaseLimit
}

func (s *Service) userAgent() string {
	if s.opts.UserAgent != "" {
		return s.opts.UserAgent
	}
	return defaultUpdaterUserAgent
}

func (s *Service) currentVersion() string {
	if s.opts.CurrentVersion != nil {
		return s.opts.CurrentVersion()
	}
	return helpers.Version
}

func (s *Service) configDir() string {
	if s.opts.ConfigDir != nil {
		return s.opts.ConfigDir()
	}
	return helpers.ConfigDir
}

func (s *Service) rootDir() string {
	if s.opts.RootDir != nil {
		return s.opts.RootDir()
	}
	return helpers.RootDir
}

func (s *Service) cache() ReleaseCache {
	if s.opts.Cache != nil {
		return s.opts.Cache
	}
	return db.Cache
}

func (s *Service) githubManager() *github.Manager {
	if s.opts.GitHubManager != nil {
		return s.opts.GitHubManager()
	}
	return github.GetManager()
}

func (s *Service) detectPlatform() PlatformMode {
	if s.opts.DetectPlatform != nil {
		return s.opts.DetectPlatform()
	}
	return DetectPlatformMode()
}

func (s *Service) isDirWritable(dir string) bool {
	if s.opts.IsDirWritable != nil {
		return s.opts.IsDirWritable(dir)
	}
	return IsDirWritable(dir)
}

func (s *Service) runsInstalledBinary(rootDir string) bool {
	if s.opts.RunsInstalledBin != nil {
		return s.opts.RunsInstalledBin(rootDir)
	}
	return RunsInstalledBinary(rootDir)
}

func (s *Service) baseContextLocked() context.Context {
	if s.baseCtx != nil {
		return s.baseCtx
	}
	if s.opts.BaseContext != nil {
		if ctx := s.opts.BaseContext(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

// ActiveChannelStatus 返回当前生效的 GitHub 更新通道状态。
func (s *Service) ActiveChannelStatus() github.ChannelStatus {
	return s.githubManager().ActiveChannelStatus()
}

// GetLastReleases 获取过滤后的最新稳定版本列表，支持内存缓存与强制刷新。
func (s *Service) GetLastReleases(ctx context.Context, channel string, force bool) ([]ReleaseVersion, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalizedChannel := strings.TrimSpace(channel)
	if normalizedChannel == "" {
		normalizedChannel = DefaultReleaseChannel
	}
	if err := validation.OneOfString("channel", normalizedChannel, []string{DefaultReleaseChannel}); err != nil {
		return nil, err
	}

	cache := s.cache()
	if !force && cache != nil {
		if cached := cache.Get(ReleaseCacheKey); cached != nil {
			helpers.AppLogger.Debugf("使用缓存的最新版本列表（channel：%s）", normalizedChannel)
			var versionList []ReleaseVersion
			if err := json.Unmarshal(cached, &versionList); err == nil {
				fillCachedPublishedAt(versionList)
				if versionList == nil {
					versionList = []ReleaseVersion{}
				}
				return versionList, nil
			} else {
				helpers.AppLogger.Warnf("解析缓存的最新版本列表失败：%v", err)
			}
		}
	}

	var (
		releases []ReleaseInfo
		err      error
	)
	if s.opts.ListStableReleases != nil {
		releases, err = s.opts.ListStableReleases(ctx, s.releaseLimit())
	} else {
		ghUpdater := NewGitHubUpdater(s.owner(), s.repo(), s.currentVersion())
		ghUpdater.IncludePreRelease = false
		releases, err = ghUpdater.GetLatestStableReleasesContext(ctx, s.releaseLimit())
	}
	if err != nil {
		return nil, &OperationError{
			HTTPStatus: http.StatusInternalServerError,
			Code:       ErrCodeReleaseLookupFail,
			Message:    "获取最新版本失败，请稍后重试",
			Sentinel:   ErrReleaseLookupFailed,
			Cause:      err,
		}
	}

	if len(releases) == 0 {
		helpers.AppLogger.Infof("未找到最新版本")
		return []ReleaseVersion{}, nil
	}

	currentVer := s.currentVersion()
	helpers.AppLogger.Infof("找到 %s/%s 的 %d 个最新版本（channel：%s）", s.owner(), s.repo(), len(releases), normalizedChannel)
	versionList := make([]ReleaseVersion, 0, len(releases))
	for i, release := range releases {
		versionList = append(versionList, ReleaseVersion{
			Version:     release.Version,
			PublishedAt: release.PublishedAt.UTC().UnixMilli(),
			Date:        release.PublishedAt.Format("2006-01-02 15:04:05"),
			Note:        release.ReleaseNotes,
			URL:         release.PageURL,
			Current:     release.Version == currentVer,
			Latest:      i == 0,
		})
	}
	if cache != nil {
		if encoded, marshalErr := json.Marshal(versionList); marshalErr == nil && encoded != nil {
			_ = cache.Set(ReleaseCacheKey, encoded, ReleaseCacheTTLSeconds)
		}
	}
	return versionList, nil
}

func fillCachedPublishedAt(versionList []ReleaseVersion) {
	for i := range versionList {
		if versionList[i].PublishedAt != 0 || versionList[i].Date == "" {
			continue
		}
		publishedAt, err := time.Parse("2006-01-02 15:04:05", versionList[i].Date)
		if err != nil {
			continue
		}
		versionList[i].PublishedAt = publishedAt.UTC().UnixMilli()
	}
}

// PreflightOnlineUpdate 检查当前运行环境、目录可写性及是否存在运行中的更新任务。
func (s *Service) PreflightOnlineUpdate() error {
	_, err := s.preflightPlatform()
	if err != nil {
		return err
	}
	if s.IsRunning() {
		return &OperationError{
			HTTPStatus: http.StatusConflict,
			Code:       ErrCodeInProgress,
			Message:    ErrUpdateInProgress.Error(),
			Sentinel:   ErrUpdateInProgress,
		}
	}
	return nil
}

func (s *Service) preflightPlatform() (PlatformMode, error) {
	platform := s.detectPlatform()
	if platform == PlatformUnsupported {
		return platform, &OperationError{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       ErrCodeUnsupported,
			Message:    ErrUnsupportedRuntime.Error(),
			Sentinel:   ErrUnsupportedRuntime,
		}
	}
	if platform == PlatformSystemd {
		rootDir := s.rootDir()
		if !s.isDirWritable(rootDir) {
			return platform, &OperationError{
				HTTPStatus: http.StatusInternalServerError,
				Code:       ErrCodeInstallDirUnwrite,
				Message:    ErrInstallDirUnwritable.Error(),
				Sentinel:   ErrInstallDirUnwritable,
			}
		}
		if !s.runsInstalledBinary(rootDir) {
			return platform, &OperationError{
				HTTPStatus: http.StatusServiceUnavailable,
				Code:       ErrCodeUnsupported,
				Message:    ErrUnsupportedRuntime.Error(),
				Sentinel:   ErrUnsupportedRuntime,
			}
		}
	}
	return platform, nil
}

// StartUpdate 校验运行环境、目标版本、校验签名要求和下载通道，并以单飞方式启动后台更新任务。
func (s *Service) StartUpdate(ctx context.Context, versionTag, channel string) (*UpdateProgress, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	platform, err := s.preflightPlatform()
	if err != nil {
		return nil, err
	}
	if s.IsRunning() {
		return nil, &OperationError{
			HTTPStatus: http.StatusConflict,
			Code:       ErrCodeInProgress,
			Message:    ErrUpdateInProgress.Error(),
			Sentinel:   ErrUpdateInProgress,
		}
	}

	normalizedChannel := strings.TrimSpace(channel)
	if normalizedChannel == "" {
		normalizedChannel = DefaultReleaseChannel
	}
	if err := validation.OneOfString("channel", normalizedChannel, []string{DefaultReleaseChannel}); err != nil {
		return nil, err
	}
	versionTag = strings.TrimSpace(versionTag)
	if err := validation.NonBlank("version", versionTag); err != nil {
		return nil, err
	}

	var (
		downloadURL string
		checksumURL string
		releaseInfo *ReleaseInfo
	)
	if s.opts.ResolveRelease != nil {
		downloadURL, checksumURL, releaseInfo, err = s.opts.ResolveRelease(ctx, versionTag)
	} else {
		ghUpdater := NewGitHubUpdater(s.owner(), s.repo(), s.currentVersion())
		downloadURL, checksumURL, releaseInfo, err = ghUpdater.GetReleaseDownloadURLContext(ctx, versionTag)
	}
	if err != nil {
		if errors.Is(err, ErrReleaseUnavailable) {
			return nil, &OperationError{
				HTTPStatus: http.StatusBadRequest,
				Code:       ErrCodeTargetUnavailable,
				Message:    "指定版本不存在或未发布适合当前系统的下载文件，请选择其他版本",
				Sentinel:   ErrReleaseUnavailable,
				Cause:      err,
			}
		}
		return nil, &OperationError{
			HTTPStatus: http.StatusInternalServerError,
			Code:       ErrCodeReleaseLookupFail,
			Message:    ErrReleaseLookupFailed.Error(),
			Sentinel:   ErrReleaseLookupFailed,
			Cause:      err,
		}
	}

	var checksumSigURL string
	if releaseInfo != nil {
		checksumSigURL = releaseInfo.ChecksumSigURL
	}
	archiveName, err := OfficialAssetFileName(downloadURL)
	if err != nil {
		return nil, &OperationError{
			HTTPStatus: http.StatusInternalServerError,
			Code:       ErrCodeReleaseLookupFail,
			Message:    ErrReleaseLookupFailed.Error(),
			Sentinel:   ErrReleaseLookupFailed,
			Cause:      err,
		}
	}
	if checksumURL != "" {
		if err := ValidateOfficialReleaseURL(checksumURL); err != nil {
			return nil, &OperationError{
				HTTPStatus: http.StatusInternalServerError,
				Code:       ErrCodeReleaseLookupFail,
				Message:    ErrReleaseLookupFailed.Error(),
				Sentinel:   ErrReleaseLookupFailed,
				Cause:      err,
			}
		}
	}
	if checksumSigURL != "" {
		if err := ValidateOfficialReleaseURL(checksumSigURL); err != nil {
			return nil, &OperationError{
				HTTPStatus: http.StatusInternalServerError,
				Code:       ErrCodeReleaseLookupFail,
				Message:    ErrReleaseLookupFailed.Error(),
				Sentinel:   ErrReleaseLookupFailed,
				Cause:      err,
			}
		}
	}

	var downloadAccess *github.GitHubAccess
	if s.opts.GetDownloadAccess != nil {
		downloadAccess, err = s.opts.GetDownloadAccess(ctx)
	} else {
		downloadAccess, err = s.githubManager().GetDownloadAccess(ctx)
	}
	if err != nil || downloadAccess == nil {
		if err == nil {
			err = errors.New("下载通道返回空配置")
		}
		msg := ErrSourceUnavailable.Error()
		if mgr := s.githubManager(); mgr != nil {
			if mgr.CustomMirrorURL() != "" {
				msg = "无法连接自定义 GitHub 镜像，请检查自定义 GitHub 镜像地址设置后重试"
			} else if mgr.HTTPProxy() != "" {
				msg = "无法通过出站代理连接 GitHub，请检查代理设置后重试"
			}
		}
		return nil, &OperationError{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       ErrCodeSourceUnavailable,
			Message:    msg,
			Sentinel:   ErrSourceUnavailable,
			Cause:      err,
		}
	}

	downloadClient := downloadAccess.Client
	if strings.TrimSpace(ReleaseSigningPublicKeyHex) == "" {
		return nil, &OperationError{
			HTTPStatus: http.StatusBadRequest,
			Code:       ErrCodeSigningKeyMissing,
			Message:    ErrSigningKeyMissing.Error(),
			Sentinel:   ErrSigningKeyMissing,
		}
	}
	if checksumURL == "" {
		return nil, &OperationError{
			HTTPStatus: http.StatusBadRequest,
			Code:       ErrCodeChecksumMissing,
			Message:    ErrChecksumMissing.Error(),
			Sentinel:   ErrChecksumMissing,
		}
	}
	if checksumSigURL == "" {
		return nil, &OperationError{
			HTTPStatus: http.StatusBadRequest,
			Code:       ErrCodeSignatureMissing,
			Message:    ErrSignatureMissing.Error(),
			Sentinel:   ErrSignatureMissing,
		}
	}

	s.mu.Lock()
	if isTaskRunningLocked(s.current) {
		s.mu.Unlock()
		return nil, &OperationError{
			HTTPStatus: http.StatusConflict,
			Code:       ErrCodeInProgress,
			Message:    ErrUpdateInProgress.Error(),
			Sentinel:   ErrUpdateInProgress,
		}
	}
	taskCtx, cancel := context.WithCancel(s.baseContextLocked())
	task := &updateTask{
		version:     versionTag,
		downloadURL: downloadURL,
		status:      StatusDownloading,
		phase:       PhaseDownloading,
		ctx:         taskCtx,
		done:        make(chan struct{}),
	}
	s.current = task
	s.cancel = cancel
	snapshot := publicSnapshotLocked(task)
	s.mu.Unlock()

	s.notifyPhase(PhaseDownloading, snapshot)

	go s.runUpdateTask(task, cancel, updateTaskParams{
		platform:       platform,
		archiveName:    archiveName,
		downloadURL:    downloadURL,
		checksumURL:    checksumURL,
		checksumSigURL: checksumSigURL,
		downloadClient: downloadClient,
		configDir:      s.configDir(),
		rootDir:        s.rootDir(),
		userAgent:      s.userAgent(),
	})

	return &snapshot, nil
}

type updateTaskParams struct {
	platform       PlatformMode
	archiveName    string
	downloadURL    string
	checksumURL    string
	checksumSigURL string
	downloadClient *http.Client
	configDir      string
	rootDir        string
	userAgent      string
}

func (s *Service) runUpdateTask(task *updateTask, cancel context.CancelFunc, params updateTaskParams) {
	defer func() {
		s.clearCancelIfCurrent(task)
		cancel()
		close(task.done)
	}()

	tmpDir := filepath.Join(params.configDir, "tmp")
	updateFilename := filepath.Join(tmpDir, params.archiveName)

	failUpdate := func(err error) {
		helpers.AppLogger.Errorf("更新任务失败：%s", helpers.SafeLogError(err))
		cleanupDownloadPackage(updateFilename)

		s.mu.Lock()
		var (
			changed bool
			snap    UpdateProgress
		)
		if task.status != StatusCancelled {
			task.status = StatusFailed
			task.phase = PhaseFailed
			task.internalErr = err.Error()
			snap = publicSnapshotLocked(task)
			changed = true
		}
		s.mu.Unlock()
		if changed {
			s.notifyPhase(PhaseFailed, snap)
		}
	}

	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		failUpdate(err)
		return
	}
	if err := os.Remove(updateFilename); err != nil && !os.IsNotExist(err) {
		failUpdate(fmt.Errorf("清理旧更新包失败：%w", err))
		return
	}

	downloadFn := DownloadReleaseAssetWithClient
	if s.opts.DownloadAsset != nil {
		downloadFn = s.opts.DownloadAsset
	}
	err := downloadFn(task.ctx, params.downloadClient, params.downloadURL, updateFilename, params.userAgent, func(bytesRead, totalBytes int64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if task.status != StatusDownloading {
			return
		}
		if totalBytes > 0 {
			pct := int(float64(bytesRead) / float64(totalBytes) * 100)
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			task.progress = pct
		}
		task.totalSize = totalBytes
		task.downloaded = bytesRead
	})
	if err != nil {
		failUpdate(err)
		return
	}

	if !s.beginVerifying(task) {
		cleanupDownloadPackage(updateFilename)
		helpers.AppLogger.Infof("更新已取消，删除下载的文件：%s", updateFilename)
		return
	}

	verifyFn := VerifyUpdatePackageWithClient
	if s.opts.VerifyPackage != nil {
		verifyFn = s.opts.VerifyPackage
	}
	if err := verifyFn(task.ctx, params.downloadClient, params.checksumURL, params.checksumSigURL, updateFilename, params.userAgent); err != nil {
		failUpdate(err)
		return
	}

	// 取消先于安装时删除下载的文件；进入安装后取消接口不再接受请求。
	if !s.beginInstall(task) {
		cleanupDownloadPackage(updateFilename)
		helpers.AppLogger.Infof("更新已取消，删除下载的文件：%s", updateFilename)
		return
	}

	switch params.platform {
	case PlatformSystemd:
		installFn := InstallSystemdUpdate
		if s.opts.InstallSystemd != nil {
			installFn = s.opts.InstallSystemd
		}
		installErr := installFn(updateFilename, params.rootDir)
		CleanupUpdatePath(updateFilename)
		if installErr != nil {
			failUpdate(installErr)
			return
		}
		s.mu.Lock()
		task.status = StatusCompleted
		task.phase = PhaseCompleted
		task.progress = 100
		snap := publicSnapshotLocked(task)
		s.mu.Unlock()
		s.notifyPhase(PhaseCompleted, snap)

		helpers.AppLogger.Infof("更新文件已替换，即将退出并由 systemd 启动新版本")
		if s.opts.StopForRestart != nil {
			s.opts.StopForRestart()
		} else {
			stopAppForRestart()
		}
		return

	case PlatformWindows:
		installFn := InstallWindowsUpdate
		if s.opts.InstallWindows != nil {
			installFn = s.opts.InstallWindows
		}
		installErr := installFn(updateFilename, params.configDir)
		if installErr == nil {
			triggerFn := TriggerWindowsUpdate
			if s.opts.TriggerWindows != nil {
				triggerFn = s.opts.TriggerWindows
			}
			installErr = triggerFn(params.configDir)
		}
		if installErr != nil {
			failUpdate(installErr)
			return
		}

	case PlatformDocker:
		installFn := InstallDockerUpdate
		if s.opts.InstallDocker != nil {
			installFn = s.opts.InstallDocker
		}
		if installErr := installFn(updateFilename, params.rootDir); installErr != nil {
			failUpdate(installErr)
			return
		}

	default:
		failUpdate(ErrUnsupportedRuntime)
		return
	}

	// Windows / Docker 交付后对外仍保持 install 状态，内部阶段标记为 handed_off；前端在进程重启后核对实际版本。
	s.mu.Lock()
	task.phase = PhaseHandedOff
	snap := publicSnapshotLocked(task)
	s.mu.Unlock()
	s.notifyPhase(PhaseHandedOff, snap)
}

func (s *Service) beginVerifying(task *updateTask) bool {
	s.mu.Lock()
	if task.status == StatusCancelled || task.ctx.Err() != nil {
		var (
			notify bool
			snap   UpdateProgress
		)
		if task.status != StatusCancelled {
			task.status = StatusCancelled
			task.phase = PhaseCancelled
			task.publicErr = CancelledMessage
			if s.current == task {
				s.cancel = nil
			}
			snap = publicSnapshotLocked(task)
			notify = true
		}
		s.mu.Unlock()
		if notify {
			s.notifyPhase(PhaseCancelled, snap)
		}
		return false
	}
	task.phase = PhaseVerifying
	snap := publicSnapshotLocked(task)
	s.mu.Unlock()
	s.notifyPhase(PhaseVerifying, snap)
	return true
}

func (s *Service) beginInstall(task *updateTask) bool {
	s.mu.Lock()
	if task.status == StatusCancelled || task.ctx.Err() != nil {
		var (
			notify bool
			snap   UpdateProgress
		)
		if task.status != StatusCancelled {
			task.status = StatusCancelled
			task.phase = PhaseCancelled
			task.publicErr = CancelledMessage
			if s.current == task {
				s.cancel = nil
			}
			snap = publicSnapshotLocked(task)
			notify = true
		}
		s.mu.Unlock()
		if notify {
			s.notifyPhase(PhaseCancelled, snap)
		}
		return false
	}
	task.status = StatusInstall
	task.phase = PhaseInstalling
	task.progress = 100
	if task.totalSize > 0 {
		task.downloaded = task.totalSize
	}
	if s.current == task {
		s.cancel = nil
	}
	snap := publicSnapshotLocked(task)
	s.mu.Unlock()
	s.notifyPhase(PhaseInstalling, snap)
	return true
}

func (s *Service) clearCancelIfCurrent(task *updateTask) {
	s.mu.Lock()
	if s.current == task {
		s.cancel = nil
	}
	s.mu.Unlock()
}

func (s *Service) notifyPhase(phase UpdatePhase, snap UpdateProgress) {
	if s.opts.OnPhaseChange != nil {
		s.opts.OnPhaseChange(phase, snap)
	}
}

// Progress 返回当前对外安全的更新进度快照；尚未开始过更新时返回 idle 快照。
func (s *Service) Progress() UpdateProgress {
	if snap := s.Snapshot(); snap != nil {
		return *snap
	}
	return UpdateProgress{
		Status: string(StatusIdle),
		Phase:  PhaseIdle,
	}
}

// Snapshot 返回当前更新任务的公开快照；从未启动过更新时返回 nil。
func (s *Service) Snapshot() *UpdateProgress {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.current == nil {
		return nil
	}
	snap := publicSnapshotLocked(s.current)
	return &snap
}

// InternalError 返回当前任务保留的内部错误详情，供诊断日志和测试使用（不直接暴露给公网接口）。
func (s *Service) InternalError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.current == nil {
		return ""
	}
	return s.current.internalErr
}

// IsRunning 判断当前是否有未完成（含已取消尚未退出或已交付待重启）的更新任务。
func (s *Service) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return isTaskRunningLocked(s.current)
}

// CancelUpdate 在下载或校验阶段取消当前更新任务；已进入安装/交接或未运行时返回状态冲突错误。
func (s *Service) CancelUpdate() (*UpdateProgress, error) {
	s.mu.Lock()
	cancel := s.cancel
	if !isTaskRunningLocked(s.current) {
		s.mu.Unlock()
		return nil, &OperationError{
			HTTPStatus: http.StatusConflict,
			Code:       ErrCodeNotRunning,
			Message:    ErrUpdateNotRunning.Error(),
			Sentinel:   ErrUpdateNotRunning,
		}
	}
	if status := s.current.status; status != StatusDownloading && status != StatusCancelled {
		s.mu.Unlock()
		return nil, &OperationError{
			HTTPStatus: http.StatusConflict,
			Code:       ErrCodeCannotCancel,
			Message:    ErrUpdateCannotCancel.Error(),
			Sentinel:   ErrUpdateCannotCancel,
		}
	}
	s.current.status = StatusCancelled
	s.current.phase = PhaseCancelled
	s.current.publicErr = CancelledMessage
	s.cancel = nil
	snap := publicSnapshotLocked(s.current)
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.notifyPhase(PhaseCancelled, snap)
	return &snap, nil
}

// Wait 等待当前更新任务后台协程退出；若当前无任务则立即返回。
func (s *Service) Wait() {
	_ = s.WaitContext(context.Background())
}

// WaitContext 等待当前更新任务后台协程退出，或在 ctx 取消时提前返回。
func (s *Service) WaitContext(ctx context.Context) error {
	s.mu.RLock()
	var done <-chan struct{}
	if s.current != nil {
		done = s.current.done
	}
	s.mu.RUnlock()
	if done == nil {
		return nil
	}
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func isTaskRunningLocked(task *updateTask) bool {
	if task == nil {
		return false
	}
	if task.status == StatusInstall {
		return true
	}
	if task.done == nil {
		return !isTerminalStatus(task.status)
	}
	select {
	case <-task.done:
		return false
	default:
		return true
	}
}

func isTerminalStatus(status UpdateStatus) bool {
	return status == StatusCompleted || status == StatusFailed || status == StatusCancelled
}

func publicSnapshotLocked(task *updateTask) UpdateProgress {
	if task == nil {
		return UpdateProgress{
			Status: string(StatusIdle),
			Phase:  PhaseIdle,
		}
	}
	errMsg := task.publicErr
	if task.status == StatusFailed && (task.internalErr != "" || errMsg != "") {
		errMsg = PublicFailureMessage
	}
	return UpdateProgress{
		Version:      task.version,
		DownloadURL:  task.downloadURL,
		Progress:     task.progress,
		TotalSize:    task.totalSize,
		Downloaded:   task.downloaded,
		Checksum:     task.checksum,
		Status:       string(task.status),
		ErrorMessage: errMsg,
		Phase:        task.phase,
	}
}

func cleanupDownloadPackage(updateFilename string) {
	if updateFilename == "" {
		return
	}
	if err := os.Remove(updateFilename); err != nil && !os.IsNotExist(err) {
		helpers.AppLogger.Errorf("删除下载失败的临时更新包失败：%v", err)
	}
}

// GetLastReleases 使用默认服务获取最新稳定版本列表。
func GetLastReleases(ctx context.Context, channel string, force bool) ([]ReleaseVersion, error) {
	return DefaultService.GetLastReleases(ctx, channel, force)
}

// ActiveChannelStatus 使用默认服务返回当前生效的 GitHub 更新通道状态。
func ActiveChannelStatus() github.ChannelStatus {
	return DefaultService.ActiveChannelStatus()
}

// PreflightOnlineUpdate 使用默认服务预检运行环境与并发更新状态。
func PreflightOnlineUpdate() error {
	return DefaultService.PreflightOnlineUpdate()
}

// StartUpdate 使用默认服务启动指定版本的在线更新任务。
func StartUpdate(ctx context.Context, versionTag, channel string) (*UpdateProgress, error) {
	return DefaultService.StartUpdate(ctx, versionTag, channel)
}

// CurrentProgress 使用默认服务返回当前对外安全的更新进度快照（空闲时为 idle）。
func CurrentProgress() UpdateProgress {
	return DefaultService.Progress()
}

// CurrentProgressSnapshot 使用默认服务返回当前更新快照（尚未启动过更新时为 nil）。
func CurrentProgressSnapshot() *UpdateProgress {
	return DefaultService.Snapshot()
}

// IsUpdateRunning 使用默认服务判断当前是否有正在进行的更新任务。
func IsUpdateRunning() bool {
	return DefaultService.IsRunning()
}

// CancelUpdate 使用默认服务取消正在下载或校验中的更新任务。
func CancelUpdate() (*UpdateProgress, error) {
	return DefaultService.CancelUpdate()
}
