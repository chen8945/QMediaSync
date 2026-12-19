// updater/github_updater.go
package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/updater/github"
)

// ErrReleaseUnavailable 表示已取得发布列表，但指定版本或当前系统的下载文件不存在。
var ErrReleaseUnavailable = errors.New("release target unavailable")

type httpStatusError struct {
	code int
}

func (e httpStatusError) Error() string {
	return fmt.Sprintf("HTTP 状态码：%d", e.code)
}

const (
	defaultMaxReleaseJSONBytes    int64 = 16 * 1024 * 1024  // 16 MiB
	defaultMaxReleaseArchiveBytes int64 = 512 * 1024 * 1024 // 512 MiB
	defaultDownloadIdleTimeout          = 60 * time.Second  // 收到响应头后连续无字节进展的空闲读超时
)

var (
	maxReleaseJSONBytes    = defaultMaxReleaseJSONBytes
	maxReleaseArchiveBytes = defaultMaxReleaseArchiveBytes
	downloadIdleTimeout    = defaultDownloadIdleTimeout
)

// 扩展 GitHubRelease 结构体
type GitHubRelease struct {
	TagName     string  `json:"tag_name"`
	Name        string  `json:"name"`
	Body        string  `json:"body"`
	Draft       bool    `json:"draft"`
	Prerelease  bool    `json:"prerelease"`
	PublishedAt string  `json:"published_at"`
	Assets      []Asset `json:"assets"`
	HTMLURL     string  `json:"html_url"` // 添加 Release 页面 URL
}

// ReleaseInfo 简化的版本信息，用于返回给调用方
type ReleaseInfo struct {
	Version        string    `json:"version"`
	Name           string    `json:"name"`
	ReleaseNotes   string    `json:"release_notes"`
	PublishedAt    time.Time `json:"published_at"`
	IsPrerelease   bool      `json:"is_prerelease"`
	IsDraft        bool      `json:"is_draft"`
	PageURL        string    `json:"page_url"`
	DownloadURL    string    `json:"download_url,omitempty"`
	ChecksumURL    string    `json:"checksum_url,omitempty"`
	ChecksumSigURL string    `json:"checksum_sig_url,omitempty"`
}

// GitHubUpdater 扩展结构体
type GitHubUpdater struct {
	Owner             string
	Repo              string
	CurrentVersion    string
	HTTPClient        *http.Client
	IncludePreRelease bool // 是否包含预发布版本
}

type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	DownloadCount      int    `json:"download_count"`
	ContentType        string `json:"content_type"`
}

// UpdateInfo 更新信息
type UpdateInfo struct {
	LatestVersion  string
	CurrentVersion string
	ReleaseNotes   string
	DownloadURL    string
	Checksum       string
	ChecksumSigURL string
	PublishedAt    time.Time
	HasUpdate      bool
}

// NewGitHubUpdater 创建新的 GitHub 更新器
func NewGitHubUpdater(owner, repo, currentVersion string) *GitHubUpdater {
	return &GitHubUpdater{
		Owner:          owner,
		Repo:           repo,
		CurrentVersion: currentVersion,
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// CheckForUpdate 检查更新（兼容现有代码）
func (g *GitHubUpdater) CheckForUpdate() (*UpdateInfo, error) {
	releases, err := g.GetLatestReleases(1) // 只获取最新的一个版本
	if err != nil {
		return nil, fmt.Errorf("获取最新 Release 失败：%w", err)
	}

	if len(releases) == 0 {
		return nil, fmt.Errorf("未找到 Release")
	}

	latestRelease := releases[0]

	if _, ok := parseVersionInfo(g.CurrentVersion); !ok {
		return nil, fmt.Errorf("当前版本号无效：%s", g.CurrentVersion)
	}
	if _, ok := parseVersionInfo(latestRelease.Version); !ok {
		return nil, fmt.Errorf("最新版本号无效：%s", latestRelease.Version)
	}

	hasUpdate := IsUpgradeAvailable(g.CurrentVersion, latestRelease.Version)

	// 获取完整的 release 信息来查找资源文件
	fullReleases, err := g.getReleases()
	if err != nil {
		return nil, err
	}

	var downloadURL, checksum, checksumSigURL string
	for _, release := range fullReleases {
		if release.TagName == latestRelease.Version {
			downloadURL, checksum, checksumSigURL = g.findMatchingAsset(release.Assets)
			break
		}
	}

	return &UpdateInfo{
		LatestVersion:  latestRelease.Version,
		CurrentVersion: g.CurrentVersion,
		ReleaseNotes:   latestRelease.ReleaseNotes,
		DownloadURL:    downloadURL,
		Checksum:       checksum,
		ChecksumSigURL: checksumSigURL,
		PublishedAt:    latestRelease.PublishedAt,
		HasUpdate:      hasUpdate,
	}, nil
}

// getReleases 获取所有 Release
func (g *GitHubUpdater) getReleases() ([]GitHubRelease, error) {
	return g.getReleasesContext(context.Background())
}

// getReleasesContext 使用 GitHub API 专用客户端获取所有 Release 元数据。
func (g *GitHubUpdater) getReleasesContext(ctx context.Context) ([]GitHubRelease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	apiUrl := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases", g.Owner, g.Repo)

	// 元数据查询走 API 客户端（api.github.com），与资产下载镜像通道分离探测。
	githubManager := github.GetManager()
	client, err := githubManager.GetAPIClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取 GitHub API 客户端失败：%w", err)
	}

	// 使用管理器返回的客户端发起请求
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiUrl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", g.Repo+"-updater")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API 返回状态码：%d", resp.StatusCode)
	}
	if resp.ContentLength > maxReleaseJSONBytes {
		return nil, fmt.Errorf("GitHub Release 响应体大小超出限制（%s）", helpers.FormatBytesExceed(resp.ContentLength, maxReleaseJSONBytes))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseJSONBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取 GitHub Release 响应失败：%w", err)
	}
	if int64(len(body)) > maxReleaseJSONBytes {
		return nil, fmt.Errorf("GitHub Release 响应体大小超出限制（超过 %s）", helpers.FormatBytes(maxReleaseJSONBytes))
	}

	var releases []GitHubRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return nil, err
	}

	return releases, nil
}

// findMatchingAsset 查找匹配的资源文件
func (g *GitHubUpdater) findMatchingAsset(assets []Asset) (string, string, string) {
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	if goarch == "amd64" {
		goarch = "x86_64"
	}
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	filename := fmt.Sprintf("qmediasync_%s_%s%s", goos, goarch, ext)
	helpers.AppLogger.Debugf("查找资源文件：%s", filename)
	var downloadURL, checksumURL, checksumSigURL string

	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		// 查找匹配的二进制文件（要求完整扩展名后缀，避免误匹配 .sig/.sha256 等附属文件）
		helpers.AppLogger.Debugf("匹配资源：%s => %s", name, filename)
		if downloadURL == "" && strings.Contains(name, filename) && strings.HasSuffix(name, ext) {
			downloadURL = asset.BrowserDownloadURL
		}
		if name == ChecksumsAssetName {
			checksumURL = asset.BrowserDownloadURL
		}
		if name == ChecksumsSignatureAssetName {
			checksumSigURL = asset.BrowserDownloadURL
		}
	}

	return downloadURL, checksumURL, checksumSigURL
}

// GetLatestReleases 获取最新的 release 版本。
func (g *GitHubUpdater) GetLatestReleases(limit int) ([]ReleaseInfo, error) {
	return g.GetLatestReleasesContext(context.Background(), limit)
}

// GetLatestReleasesContext 使用指定上下文获取最新的 release 版本。
func (g *GitHubUpdater) GetLatestReleasesContext(ctx context.Context, limit int) ([]ReleaseInfo, error) {
	return g.listReleasesContext(ctx, limit, g.IncludePreRelease)
}

// GetLatestStableReleases 只获取稳定版本。
func (g *GitHubUpdater) GetLatestStableReleases(limit int) ([]ReleaseInfo, error) {
	return g.GetLatestStableReleasesContext(context.Background(), limit)
}

// GetLatestStableReleasesContext 使用指定上下文只获取稳定版本，且不修改接收者字段。
func (g *GitHubUpdater) GetLatestStableReleasesContext(ctx context.Context, limit int) ([]ReleaseInfo, error) {
	return g.listReleasesContext(ctx, limit, false)
}

func (g *GitHubUpdater) listReleasesContext(ctx context.Context, limit int, includePreRelease bool) ([]ReleaseInfo, error) {
	releases, err := g.getReleasesContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取 Release 列表失败：%w", err)
	}

	// 过滤和排序版本
	filteredReleases := g.filterAndSortReleasesWithPreRelease(releases, limit, includePreRelease)

	// 转换为简化格式
	result := make([]ReleaseInfo, 0, len(filteredReleases))
	for _, release := range filteredReleases {
		publishedAt, _ := time.Parse(time.RFC3339, release.PublishedAt)
		downloadURL, checksumURL, checksumSigURL := g.findMatchingAsset(release.Assets)

		result = append(result, ReleaseInfo{
			Version:        release.TagName,
			Name:           release.Name,
			ReleaseNotes:   release.Body,
			PublishedAt:    publishedAt,
			IsPrerelease:   release.Prerelease,
			IsDraft:        release.Draft,
			PageURL:        release.HTMLURL,
			DownloadURL:    downloadURL,
			ChecksumURL:    checksumURL,
			ChecksumSigURL: checksumSigURL,
		})
	}

	return result, nil
}

// filterAndSortReleases 过滤和排序 Release。
func (g *GitHubUpdater) filterAndSortReleases(releases []GitHubRelease, limit int) []GitHubRelease {
	return g.filterAndSortReleasesWithPreRelease(releases, limit, g.IncludePreRelease)
}

func (g *GitHubUpdater) filterAndSortReleasesWithPreRelease(releases []GitHubRelease, limit int, includePreRelease bool) []GitHubRelease {
	filtered := make([]GitHubRelease, 0, len(releases))

	for _, release := range releases {
		// 跳过草稿
		if release.Draft {
			continue
		}

		// 根据设置决定是否包含预发布版本（同步校验 tag 预发布标识，防止 GitHub 漏勾 Pre-release 遮蔽正式版）
		if !includePreRelease && (release.Prerelease || IsPrereleaseVersion(release.TagName)) {
			continue
		}

		filtered = append(filtered, release)
	}

	// 优先按语义版本号降序排序（同核心版本正式版在预发布前），再以发布时间降序兜底。
	slices.SortStableFunc(filtered, func(a, b GitHubRelease) int {
		infoA, okA := parseVersionInfo(a.TagName)
		infoB, okB := parseVersionInfo(b.TagName)
		if okA && okB {
			if cmpCore := compareSegmentSlices(infoB.segments, infoA.segments); cmpCore != 0 {
				return cmpCore
			}
			if infoA.isPrerelease != infoB.isPrerelease {
				if infoA.isPrerelease {
					return 1
				}
				return -1
			}
			if cmpVer := infoB.ver.Compare(infoA.ver); cmpVer != 0 {
				return cmpVer
			}
		} else if okA != okB {
			if okA {
				return -1
			}
			return 1
		}
		timeA, _ := time.Parse(time.RFC3339, a.PublishedAt)
		timeB, _ := time.Parse(time.RFC3339, b.PublishedAt)
		if timeA.After(timeB) {
			return -1
		}
		if timeB.After(timeA) {
			return 1
		}
		return 0
	})

	// 限制返回数量
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}

	return filtered
}

// GetReleaseDownloadURL 根据版本号获取下载链接。
func (g *GitHubUpdater) GetReleaseDownloadURL(versionTag string) (string, string, *ReleaseInfo, error) {
	return g.GetReleaseDownloadURLContext(context.Background(), versionTag)
}

// GetReleaseDownloadURLContext 使用指定上下文根据版本号获取官方发布下载链接。
func (g *GitHubUpdater) GetReleaseDownloadURLContext(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
	// 获取所有 Release
	releases, err := g.getReleasesContext(ctx)
	if err != nil {
		return "", "", nil, fmt.Errorf("获取 Release 列表失败：%w", err)
	}
	helpers.AppLogger.Debugf("获取到 %d 个 Release", len(releases))
	// 查找指定版本
	var targetRelease *GitHubRelease
	for i := range releases {
		helpers.AppLogger.Debugf("检查版本：%s", releases[i].TagName)
		if releases[i].TagName == versionTag {
			targetRelease = &releases[i]
			break
		}
	}

	if targetRelease == nil {
		return "", "", nil, fmt.Errorf("未找到版本 %s：%w", versionTag, ErrReleaseUnavailable)
	}

	// 查找匹配的资产文件
	downloadURL, checksumURL, checksumSigURL := g.findMatchingAsset(targetRelease.Assets)

	if downloadURL == "" {
		return "", "", nil, fmt.Errorf("未找到适合当前系统的下载文件：%w", ErrReleaseUnavailable)
	}
	if err := ValidateOfficialReleaseURL(downloadURL); err != nil {
		return "", "", nil, fmt.Errorf("发布包下载地址不安全：%w", err)
	}
	if checksumURL != "" {
		if err := ValidateOfficialReleaseURL(checksumURL); err != nil {
			return "", "", nil, fmt.Errorf("校验文件下载地址不安全：%w", err)
		}
	}
	if checksumSigURL != "" {
		if err := ValidateOfficialReleaseURL(checksumSigURL); err != nil {
			return "", "", nil, fmt.Errorf("签名文件下载地址不安全：%w", err)
		}
	}

	// 解析发布时间
	publishedAt, _ := time.Parse(time.RFC3339, targetRelease.PublishedAt)

	// 创建 ReleaseInfo
	releaseInfo := &ReleaseInfo{
		Version:        targetRelease.TagName,
		Name:           targetRelease.Name,
		ReleaseNotes:   targetRelease.Body,
		PublishedAt:    publishedAt,
		IsPrerelease:   targetRelease.Prerelease,
		IsDraft:        targetRelease.Draft,
		PageURL:        targetRelease.HTMLURL,
		DownloadURL:    downloadURL,
		ChecksumURL:    checksumURL,
		ChecksumSigURL: checksumSigURL,
	}

	return downloadURL, checksumURL, releaseInfo, nil
}

// DownloadReleaseAsset 使用 GitHub 下载通道客户端下载官方发布资产到指定路径。
func DownloadReleaseAsset(ctx context.Context, downloadURL, fileName, userAgent string, callback func(bytesRead int64, totalBytes int64)) error {
	if err := ValidateOfficialReleaseURL(downloadURL); err != nil {
		return fmt.Errorf("发布包下载地址不安全：%w", err)
	}
	client, err := github.GetManager().GetDownloadClient(ctx)
	if err != nil {
		return fmt.Errorf("获取 GitHub 下载客户端失败：%w", err)
	}
	return DownloadReleaseAssetWithClient(ctx, client, downloadURL, fileName, userAgent, callback)
}

// DownloadReleaseAssetWithClient 使用给定下载客户端（为 nil 时通过 github.Manager 获取）下载官方发布资产。
func DownloadReleaseAssetWithClient(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead int64, totalBytes int64)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ValidateOfficialReleaseURL(downloadURL); err != nil {
		return fmt.Errorf("发布包下载地址不安全：%w", err)
	}
	if client == nil {
		var err error
		client, err = github.GetManager().GetDownloadClient(ctx)
		if err != nil {
			return fmt.Errorf("获取 GitHub 下载客户端失败：%w", err)
		}
	}
	if userAgent == "" {
		userAgent = defaultUpdaterUserAgent
	}

	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()

	req, err := http.NewRequestWithContext(readCtx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return fmt.Errorf("创建下载请求失败：%w", err)
	}
	req.Header.Set("User-Agent", userAgent)

	// 浅拷贝客户端并取消固定总超时，避免大体积发布包在慢链路下被 30 秒截断；改由调用方 ctx 与下方无进展空闲超时控制生命周期。
	streamClient := *client
	streamClient.Timeout = 0

	resp, err := streamClient.Do(req)
	if err != nil {
		return fmt.Errorf("下载发布资产失败：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载发布资产失败：%w", httpStatusError{code: resp.StatusCode})
	}
	if resp.ContentLength > maxReleaseArchiveBytes {
		return fmt.Errorf("更新包大小超出限制（%s）", helpers.FormatBytesExceed(resp.ContentLength, maxReleaseArchiveBytes))
	}

	if err := os.MkdirAll(filepath.Dir(fileName), 0o700); err != nil {
		return fmt.Errorf("创建更新临时目录失败：%w", err)
	}
	file, err := os.OpenFile(fileName, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("创建更新包文件失败：%w", err)
	}
	cleanupFile := true
	defer func() {
		_ = file.Close()
		if cleanupFile {
			_ = os.Remove(fileName)
		}
	}()

	totalBytes := resp.ContentLength
	var bytesRead int64
	limitedBody := io.LimitReader(resp.Body, maxReleaseArchiveBytes+1)
	buffer := make([]byte, 32*1024)
	lastProgressUpdate := time.Now()

	var (
		idleTimedOut atomic.Bool
		idleTimer    *time.Timer
	)
	idleTimeout := downloadIdleTimeout
	if idleTimeout > 0 {
		idleTimer = time.AfterFunc(idleTimeout, func() {
			idleTimedOut.Store(true)
			cancelRead()
		})
		defer idleTimer.Stop()
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		n, rerr := limitedBody.Read(buffer)
		if n > 0 {
			if idleTimer != nil {
				idleTimer.Reset(idleTimeout)
			}
			if bytesRead+int64(n) > maxReleaseArchiveBytes {
				return fmt.Errorf("更新包大小超出限制（超过 %s）", helpers.FormatBytes(maxReleaseArchiveBytes))
			}
			if _, werr := file.Write(buffer[:n]); werr != nil {
				return fmt.Errorf("写入更新包失败：%w", werr)
			}
			bytesRead += int64(n)
			now := time.Now()
			if callback != nil && (now.Sub(lastProgressUpdate) > 500*time.Millisecond || (totalBytes > 0 && bytesRead == totalBytes)) {
				callback(bytesRead, totalBytes)
				lastProgressUpdate = now
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			if idleTimedOut.Load() && ctx.Err() == nil {
				return fmt.Errorf("下载更新包超时（连续 %s 未收到数据）", helpers.FormatDuration(idleTimeout))
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("读取更新包数据失败：%w", rerr)
		}
	}
	if callback != nil {
		callback(bytesRead, totalBytes)
	}
	if err := file.Chmod(0o600); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("设置更新包文件权限失败：%v", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("关闭更新包文件失败：%w", err)
	}
	cleanupFile = false
	return nil
}

func fetchBoundedVerificationAssetWithClient(ctx context.Context, client *http.Client, assetURL, userAgent string, maxBytes int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ValidateOfficialReleaseURL(assetURL); err != nil {
		return nil, fmt.Errorf("校验资源下载地址不安全：%w", err)
	}
	if client == nil {
		var err error
		client, err = github.GetManager().GetDownloadClient(ctx)
		if err != nil {
			return nil, fmt.Errorf("获取 GitHub 下载客户端失败：%w", err)
		}
	}
	if userAgent == "" {
		userAgent = defaultUpdaterUserAgent
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败：%w", err)
	}
	req.Header.Set("User-Agent", userAgent)

	fetchClient := *client
	fetchClient.Timeout = verificationAssetFetchTimeout

	resp, err := fetchClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError{code: resp.StatusCode}
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("校验文件大小超出限制（%s）", helpers.FormatBytesExceed(resp.ContentLength, maxBytes))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("校验文件大小超出限制（超过 %s）", helpers.FormatBytes(maxBytes))
	}
	return data, nil
}

// VerifyUpdatePackageWithDownloadClient 通过 github.Manager.GetDownloadAccess 一次性获取并固定下载通道客户端，
// 强制完成 checksums.txt 与 checksums.txt.sig 的 Ed25519 验签与 SHA-256 校验。
func VerifyUpdatePackageWithDownloadClient(ctx context.Context, checksumURL, checksumSigURL, packagePath, userAgent string) error {
	return VerifyUpdatePackageWithClient(ctx, nil, checksumURL, checksumSigURL, packagePath, userAgent)
}

// VerifyUpdatePackageWithClient 使用给定下载客户端（为 nil 时通过 github.Manager.GetDownloadAccess 一次性获取并固定客户端）
// 强制校验更新包 Ed25519 签名与 SHA-256，确保校验文件与签名文件始终来自同一通道。
func VerifyUpdatePackageWithClient(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
	if strings.TrimSpace(ReleaseSigningPublicKeyHex) == "" {
		return ErrSigningKeyMissing
	}
	if checksumURL == "" {
		return ErrChecksumMissing
	}
	if checksumSigURL == "" {
		return ErrSignatureMissing
	}
	if userAgent == "" {
		userAgent = defaultUpdaterUserAgent
	}
	if client == nil {
		access, err := github.GetManager().GetDownloadAccess(ctx)
		if err != nil {
			return fmt.Errorf("获取 GitHub 下载客户端失败：%w", err)
		}
		if access == nil || access.Client == nil {
			return errors.New("获取 GitHub 下载客户端失败：下载通道返回空客户端")
		}
		client = access.Client
	}
	return verifyUpdatePackageWithFetcher(ctx, func(ctx context.Context, assetURL string, maxBytes int64) ([]byte, error) {
		return fetchBoundedVerificationAssetWithClient(ctx, client, assetURL, userAgent, maxBytes)
	}, checksumURL, checksumSigURL, packagePath)
}
