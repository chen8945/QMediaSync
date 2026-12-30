package controllers

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/updater"
	"qmediasync/internal/updater/github"
)

const (
	testControllerOfficialArchiveURL     = "https://github.com/chen8945/QMediaSync/releases/download/v0.16.0/QMediaSync_linux_x86_64.tar.gz"
	testControllerOfficialChecksumURL    = "https://github.com/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt"
	testControllerOfficialChecksumSigURL = "https://github.com/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt.sig"
)

func generateControllerTestSigningKey(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv, hex.EncodeToString(pub)
}

func useTestUpdateService(t *testing.T, opts updater.ServiceOptions) *updater.Service {
	t.Helper()
	oldSvc := updater.DefaultService
	svc := updater.NewService(opts)
	updater.DefaultService = svc
	t.Cleanup(func() {
		updater.DefaultService = oldSvc
	})
	return svc
}

func newStubUpdateServiceOptions(t *testing.T) updater.ServiceOptions {
	t.Helper()
	oldKey := updater.ReleaseSigningPublicKeyHex
	oldLogger := helpers.AppLogger
	_, pubHex := generateControllerTestSigningKey(t)
	updater.ReleaseSigningPublicKeyHex = pubHex
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		updater.ReleaseSigningPublicKeyHex = oldKey
		helpers.AppLogger = oldLogger
	})
	configDir := t.TempDir()
	rootDir := t.TempDir()
	return updater.ServiceOptions{
		ConfigDir:        func() string { return configDir },
		RootDir:          func() string { return rootDir },
		DetectPlatform:   func() updater.PlatformMode { return updater.PlatformSystemd },
		IsDirWritable:    func(string) bool { return true },
		RunsInstalledBin: func(string) bool { return true },
		ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *updater.ReleaseInfo, error) {
			return testControllerOfficialArchiveURL, testControllerOfficialChecksumURL, &updater.ReleaseInfo{
				Version:        versionTag,
				DownloadURL:    testControllerOfficialArchiveURL,
				ChecksumURL:    testControllerOfficialChecksumURL,
				ChecksumSigURL: testControllerOfficialChecksumSigURL,
			}, nil
		},
		GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
			return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
		},
		DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
			if err := os.WriteFile(fileName, []byte("archive"), 0o600); err != nil {
				return err
			}
			callback(100, 100)
			return nil
		},
		VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
			return nil
		},
		InstallSystemd: func(archivePath, rootDir string) error { return nil },
		StopForRestart: func() {},
	}
}

func TestUpdateProgressReturnsSnapshotForTerminalStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := useTestUpdateService(t, newStubUpdateServiceOptions(t))
	if _, err := svc.StartUpdate(t.Context(), "v0.16.0", "github"); err != nil {
		t.Fatalf("StartUpdate() error = %v", err)
	}
	svc.Wait()

	req := httptest.NewRequest(http.MethodGet, "/api/update/progress", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	UpdateProgress(c)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP 状态码 = %d，期望 %d", rec.Code, http.StatusOK)
	}
	var body httpapi.APIResponse[updater.UpdateProgress]
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != rec.Code || body.Data.Status != string(updater.StatusCompleted) || body.Data.Progress != 100 {
		t.Fatalf("响应体 = %s，期望包含 completed 终态快照: %v", rec.Body, err)
	}
}

func TestUpdateProgressReturnsIdleWhenNoSnapshot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useTestUpdateService(t, updater.ServiceOptions{})

	req := httptest.NewRequest(http.MethodGet, "/api/update/progress", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	UpdateProgress(c)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP 状态码 = %d，期望 %d", rec.Code, http.StatusOK)
	}
	var body httpapi.APIResponse[updater.UpdateProgress]
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != rec.Code || body.Data.Status != string(updater.StatusIdle) || body.ErrorCode != "" {
		t.Fatalf("响应体 = %s，期望成功查询空闲状态: %v", rec.Body, err)
	}
}

func TestUpdateProgressReturnsFailedTaskWithoutInternalCause(t *testing.T) {
	gin.SetMode(gin.TestMode)
	opts := newStubUpdateServiceOptions(t)
	opts.DownloadAsset = func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
		return errors.New("permission denied: /private/update/QMediaSync")
	}
	svc := useTestUpdateService(t, opts)
	if _, err := svc.StartUpdate(t.Context(), "v0.16.0", "github"); err != nil {
		t.Fatalf("StartUpdate() error = %v", err)
	}
	svc.Wait()

	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/update/progress", nil)
	UpdateProgress(c)

	var body httpapi.APIResponse[updater.UpdateProgress]
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK || body.Status != response.Code || body.Data.Status != string(updater.StatusFailed) || body.Data.ErrorMessage == "" || body.ErrorCode != "" {
		t.Fatalf("failed task must remain a successful snapshot query: %s, %v", response.Body, err)
	}
	if strings.Contains(response.Body.String(), "/private/update") || svc.InternalError() != "permission denied: /private/update/QMediaSync" {
		t.Fatalf("public projection must be safe and preserve internal task state: body=%s internal=%q", response.Body, svc.InternalError())
	}
}

func TestCancelUpdateMarksSnapshotCancelled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	started := make(chan struct{})
	canceled := make(chan struct{})
	opts := newStubUpdateServiceOptions(t)
	opts.DownloadAsset = func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
		close(started)
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	}
	svc := useTestUpdateService(t, opts)
	t.Cleanup(svc.Wait)

	startRec := httptest.NewRecorder()
	startCtx, _ := gin.CreateTestContext(startRec)
	startCtx.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v0.16.0","channel":"github"}`))
	startCtx.Request.Header.Set("Content-Type", "application/json")
	UpdateToVersion(startCtx)
	if startRec.Code != http.StatusAccepted {
		t.Fatalf("UpdateToVersion status = %d body = %s", startRec.Code, startRec.Body)
	}
	<-started

	// 运行中再次触发更新应返回 409 UPDATE_IN_PROGRESS。
	dupRec := httptest.NewRecorder()
	dupCtx, _ := gin.CreateTestContext(dupRec)
	dupCtx.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v0.16.0","channel":"github"}`))
	dupCtx.Request.Header.Set("Content-Type", "application/json")
	UpdateToVersion(dupCtx)
	var dupBody httpapi.APIResponse[any]
	if err := json.Unmarshal(dupRec.Body.Bytes(), &dupBody); err != nil || dupRec.Code != http.StatusConflict || dupBody.ErrorCode != updater.ErrCodeInProgress {
		t.Fatalf("并发更新冲突响应 = %d %s, err=%v", dupRec.Code, dupRec.Body, err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/update/cancel", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	CancelUpdate(c)

	if rec.Code != http.StatusOK {
		t.Fatalf("CancelUpdate status = %d body = %s", rec.Code, rec.Body)
	}
	<-canceled
	svc.Wait()
	info := svc.Snapshot()
	if info == nil || info.Status != string(updater.StatusCancelled) {
		t.Fatalf("取消后状态 = %+v，期望 cancelled", info)
	}
}

func TestCancelUpdateRejectsTaskPastDownload(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("未开始更新", func(t *testing.T) {
		useTestUpdateService(t, updater.ServiceOptions{})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/update/cancel", nil)
		CancelUpdate(c)
		var body httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusConflict || body.Status != rec.Code || body.ErrorCode != updater.ErrCodeNotRunning || body.Instance == "" {
			t.Fatalf("取消拒绝响应不符合状态契约: %s, %v", rec.Body, err)
		}
	})

	t.Run("上一轮已结束", func(t *testing.T) {
		opts := newStubUpdateServiceOptions(t)
		opts.DownloadAsset = func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
			return errors.New("boom")
		}
		svc := useTestUpdateService(t, opts)
		if _, err := svc.StartUpdate(t.Context(), "v0.16.0", "github"); err != nil {
			t.Fatal(err)
		}
		svc.Wait()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/update/cancel", nil)
		CancelUpdate(c)
		var body httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusConflict || body.Status != rec.Code || body.ErrorCode != updater.ErrCodeNotRunning || body.Instance == "" {
			t.Fatalf("取消拒绝响应不符合状态契约: %s, %v", rec.Body, err)
		}
		if info := svc.Snapshot(); info == nil || info.Status != string(updater.StatusFailed) {
			t.Fatalf("取消被拒绝后状态 = %+v，期望保持 failed", info)
		}
	})

	t.Run("安装中", func(t *testing.T) {
		installing := make(chan struct{})
		releaseInstall := make(chan struct{})
		opts := newStubUpdateServiceOptions(t)
		opts.InstallSystemd = func(archivePath, rootDir string) error {
			close(installing)
			<-releaseInstall
			return nil
		}
		svc := useTestUpdateService(t, opts)
		if _, err := svc.StartUpdate(t.Context(), "v0.16.0", "github"); err != nil {
			t.Fatal(err)
		}
		<-installing
		t.Cleanup(func() {
			close(releaseInstall)
			svc.Wait()
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/update/cancel", nil)
		CancelUpdate(c)
		var body httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusConflict || body.Status != rec.Code || body.ErrorCode != updater.ErrCodeCannotCancel || body.Instance == "" {
			t.Fatalf("安装中取消拒绝响应不符合状态契约: %s, %v", rec.Body, err)
		}
		if info := svc.Snapshot(); info == nil || info.Status != string(updater.StatusInstall) {
			t.Fatalf("安装中取消被拒绝后状态 = %+v，期望保持 install", info)
		}
	})

	t.Run("交付后等待重启", func(t *testing.T) {
		opts := newStubUpdateServiceOptions(t)
		opts.DetectPlatform = func() updater.PlatformMode { return updater.PlatformDocker }
		opts.InstallDocker = func(archivePath, rootDir string) error { return nil }
		svc := useTestUpdateService(t, opts)
		if _, err := svc.StartUpdate(t.Context(), "v0.16.0", "github"); err != nil {
			t.Fatal(err)
		}
		svc.Wait()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/update/cancel", nil)
		CancelUpdate(c)
		var body httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusConflict || body.Status != rec.Code || body.ErrorCode != updater.ErrCodeCannotCancel || body.Instance == "" {
			t.Fatalf("交付后取消拒绝响应不符合状态契约: %s, %v", rec.Body, err)
		}
		if !svc.IsRunning() {
			t.Fatal("更新包交付后安装仍在进行，不能接受另一轮更新")
		}
	})
}

func TestUpdateToVersionRejectsInvalidVersionFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := useTestUpdateService(t, newStubUpdateServiceOptions(t))

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"latest","channel":"github"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	UpdateToVersion(c)

	var body httpapi.APIResponse[any]
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" || len(body.FieldErrors) != 1 || body.FieldErrors[0].Field != "version" {
		t.Fatalf("非法版本号响应 = %d %s, err=%v", rec.Code, rec.Body, err)
	}
	if svc.Snapshot() != nil {
		t.Fatalf("版本号校验失败时不应启动更新任务：%+v", svc.Snapshot())
	}
}

func TestSupportsOnlineUpdateRequiresInstallMechanism(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 发布版由独立更新进程安装")
	}
	oldFnOS := helpers.IsFnOS
	t.Cleanup(func() { helpers.IsFnOS = oldFnOS })

	// 测试进程可能本身运行在 systemd 服务或容器中，每个场景都显式设置相关环境变量。
	for _, tc := range []struct {
		name                       string
		docker, marker, invocation string
		fnOS                       bool
		want, wantSystemd          bool
	}{
		{name: "无安装机制的进程"},
		{name: "只有标记但不在 systemd 服务中", marker: "1"},
		{name: "声明在线更新的 systemd 服务", marker: "1", invocation: "test", want: runtime.GOOS == "linux", wantSystemd: runtime.GOOS == "linux"},
		{name: "容器入口脚本", docker: "1", want: true},
		{name: "容器内带标记仍走容器更新", docker: "1", marker: "1", invocation: "test", want: true},
		{name: "飞牛", docker: "1", fnOS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DOCKER", tc.docker)
			t.Setenv("QMS_SYSTEMD_UPDATE", tc.marker)
			t.Setenv("INVOCATION_ID", tc.invocation)
			helpers.IsFnOS = tc.fnOS
			if got := updater.SupportsOnlineUpdate(); got != tc.want {
				t.Fatalf("updater.SupportsOnlineUpdate() = %v，期望 %v", got, tc.want)
			}
			if got := updater.IsSystemdOnlineUpdate(); got != tc.wantSystemd {
				t.Fatalf("updater.IsSystemdOnlineUpdate() = %v，期望 %v", got, tc.wantSystemd)
			}
		})
	}
}

func TestUpdateToVersionRejectsSystemdInstallBeforeDownload(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd 在线更新只在 Linux 上启用")
	}
	gin.SetMode(gin.TestMode)
	oldFnOS, oldRootDir := helpers.IsFnOS, helpers.RootDir
	t.Cleanup(func() {
		helpers.IsFnOS, helpers.RootDir = oldFnOS, oldRootDir
	})
	svc := useTestUpdateService(t, updater.ServiceOptions{})
	helpers.IsFnOS = false
	t.Setenv("DOCKER", "")
	t.Setenv("QMS_SYSTEMD_UPDATE", "1")
	t.Setenv("INVOCATION_ID", "test")

	for _, tc := range []struct {
		name, rootDir, code string
		status              int
	}{
		// 以 root 运行测试时权限位无法模拟不可写，改用不存在的目录让临时文件创建失败。
		{name: "安装目录不可写", rootDir: filepath.Join(t.TempDir(), "missing"), code: "UPDATE_INSTALL_DIRECTORY_UNWRITABLE", status: http.StatusInternalServerError},
		// 测试进程是 controllers.test，不是安装目录下的 QMediaSync。
		{name: "运行中的程序不在安装目录", rootDir: t.TempDir(), code: "UPDATE_UNSUPPORTED", status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helpers.RootDir = tc.rootDir
			req := httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v1.0.0","channel":"github"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = req

			UpdateToVersion(c)

			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != tc.status || body.Status != rec.Code || body.ErrorCode != tc.code || body.Instance == "" {
				t.Fatalf("下载前拒绝响应不符合状态契约: %s, %v", rec.Body, err)
			}
			if info := svc.Snapshot(); info != nil {
				t.Fatalf("下载前拒绝时不能创建更新任务：%+v", info)
			}
		})
	}
}

func TestUpdateToVersionRejectsUnavailableTargetsBeforeDownload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS, oldRoot, oldLogger := helpers.IsFnOS, helpers.RootDir, helpers.AppLogger
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		helpers.IsFnOS, helpers.RootDir, helpers.AppLogger = oldFnOS, oldRoot, oldLogger
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(configsettings.GetHTTPProxy(), "")
	})
	helpers.IsFnOS = false
	helpers.RootDir = t.TempDir()
	var diagnostics strings.Builder
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&diagnostics, "", 0)}
	t.Setenv("DOCKER", "1")
	t.Setenv("QMS_SYSTEMD_UPDATE", "")
	t.Setenv("INVOCATION_ID", "")
	github.GetManager()

	for _, tc := range []struct {
		name, releases, code string
		lookupStatus, status int
		lookupError          error
	}{
		{name: "missing version", releases: `[{"tag_name":"v1.0.0","assets":[]}]`, status: http.StatusBadRequest, code: "UPDATE_TARGET_UNAVAILABLE"},
		{name: "no platform asset", releases: `[{"tag_name":"v9.9.9","assets":[{"name":"qmediasync_other-platform.tar.gz","browser_download_url":"https://download.invalid/package"},{"name":"checksums.txt","browser_download_url":"https://download.invalid/checksums"}]}]`, status: http.StatusBadRequest, code: "UPDATE_TARGET_UNAVAILABLE"},
		{name: "release query failed", lookupStatus: http.StatusBadGateway, status: http.StatusInternalServerError, code: "UPDATE_RELEASE_LOOKUP_FAILED"},
		{name: "wrapped query failure with target wording", lookupError: fmt.Errorf("release query: %w", errors.New("未找到版本：v9.9.9")), status: http.StatusInternalServerError, code: "UPDATE_RELEASE_LOOKUP_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diagnostics.Reset()
			svc := useTestUpdateService(t, updater.ServiceOptions{})
			github.UpdateNetworkConfig("", "")
			requests := 0
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				isReleaseLookup := (req.URL.Host == "api.github.com" && req.URL.Path == "/repos/chen8945/QMediaSync/releases") ||
					(req.URL.Host == "gh-proxy.968899.xyz" && strings.HasSuffix(req.URL.Path, "/https://api.github.com/repos/chen8945/QMediaSync/releases"))
				if !isReleaseLookup {
					t.Errorf("target refusal attempted a download: %s", req.URL)
					return nil, errors.New("unexpected download")
				}
				if tc.lookupError != nil {
					return nil, tc.lookupError
				}
				status := http.StatusOK
				if tc.lookupStatus != 0 {
					status = tc.lookupStatus
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.releases)), Request: req}, nil
			})
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v9.9.9","channel":"github"}`))
			c.Request.Header.Set("Content-Type", "application/json")

			UpdateToVersion(c)

			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status || body.Status != rec.Code || body.ErrorCode != tc.code || body.Instance == "" || body.Message == "" {
				t.Errorf("release lookup response = %s (HTTP %d), want %d/%s", rec.Body, rec.Code, tc.status, tc.code)
			}
			if strings.Contains(body.Message, "未找到版本：") || strings.Contains(body.Message, "GitHub API") {
				t.Errorf("public response exposed the lookup cause: %s", body.Message)
			}
			if tc.lookupError != nil && !strings.Contains(diagnostics.String(), tc.lookupError.Error()) {
				t.Error("lookup diagnostic lost the wrapped upstream cause")
			}
			wantRequests := 1
			if tc.lookupError != nil || tc.lookupStatus >= http.StatusInternalServerError {
				wantRequests = 2
			}
			if requests != wantRequests || svc.Snapshot() != nil {
				t.Errorf("refusal must stop after query without starting an update: requests=%d want=%d, task=%+v", requests, wantRequests, svc.Snapshot())
			}
			if entries, err := os.ReadDir(helpers.RootDir); err != nil || len(entries) != 0 {
				t.Errorf("refusal created update files: %v, %v", entries, err)
			}
		})
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", path, err)
	}
	return string(content)
}

func TestPrepareWindowsAndDockerUpdates(t *testing.T) {
	oldRoot, oldConfig := helpers.RootDir, helpers.ConfigDir
	t.Cleanup(func() { helpers.RootDir, helpers.ConfigDir = oldRoot, oldConfig })
	for _, platform := range []string{"windows", "docker"} {
		for _, scenario := range []string{"success", "corrupt", "incomplete", "write failure", "pack failure", "publish failure"} {
			t.Run(platform+"/"+scenario, func(t *testing.T) {
				helpers.RootDir, helpers.ConfigDir = t.TempDir(), t.TempDir()
				archive := filepath.Join(t.TempDir(), "qmediasync_windows_x86_64.zip")
				files := map[string]string{"QMediaSync.exe": "new-binary", "web_statics/index.html": "new-web"}
				if scenario == "incomplete" {
					delete(files, "web_statics/index.html")
				}
				if platform == "windows" {
					f, err := os.Create(archive)
					if err != nil {
						t.Fatal(err)
					}
					zw := zip.NewWriter(f)
					for name, content := range files {
						w, err := zw.Create(name)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := io.WriteString(w, content); err != nil {
							t.Fatal(err)
						}
					}
					if err := errors.Join(zw.Close(), f.Close()); err != nil {
						t.Fatal(err)
					}
				} else {
					linuxFiles := map[string]string{}
					for name, content := range files {
						linuxFiles["qmediasync_linux_x86_64/"+strings.TrimSuffix(name, ".exe")] = content
					}
					linuxFiles["qmediasync_linux_x86_64/scripts/docker-entrypoint.sh"] = "entrypoint"
					linuxFiles["qmediasync_linux_x86_64/scripts/watch_update.sh"] = "watcher"
					archive = writeReleaseArchive(t, linuxFiles)
				}
				if scenario == "corrupt" {
					writeTestFile(t, archive, "corrupt")
				}
				if scenario == "write failure" {
					if platform == "windows" {
						// config 指向普通文件，实际创建解压目录必须失败。
						helpers.ConfigDir = filepath.Join(t.TempDir(), "blocked")
						writeTestFile(t, helpers.ConfigDir, "blocked")
					} else {
						helpers.RootDir = filepath.Join(t.TempDir(), "blocked")
						writeTestFile(t, helpers.RootDir, "blocked")
					}
				}
				if scenario == "pack failure" {
					if platform == "windows" {
						t.Skip("Windows 不重新打包")
					}
					binDir := t.TempDir()
					writeTestFile(t, filepath.Join(binDir, "tar"), "#!/bin/sh\nprintf partial\nexit 1\n")
					if err := os.Chmod(filepath.Join(binDir, "tar"), 0755); err != nil {
						t.Fatal(err)
					}
					t.Setenv("PATH", binDir)
				}
				if scenario == "publish failure" {
					if platform == "windows" {
						t.Skip("Windows 直接准备解压目录")
					}
					if err := os.Mkdir(filepath.Join(helpers.RootDir, "qms.update.tar.gz"), 0755); err != nil {
						t.Fatal(err)
					}
				}
				// 旧临时文件和解压内容不能混入新包。
				if scenario != "write failure" {
					writeTestFile(t, filepath.Join(helpers.RootDir, "qms.update.tar.gz.tmp"), "stale-package")
				}
				if scenario == "success" {
					writeTestFile(t, filepath.Join(helpers.ConfigDir, "update", "stale.js"), "stale")
				}
				var err error
				if platform == "windows" {
					err = updater.InstallWindowsUpdate(archive, helpers.ConfigDir)
				} else {
					err = updater.InstallDockerUpdate(archive, helpers.RootDir)
				}
				if scenario != "success" {
					if err == nil {
						t.Fatal("准备或交付失败必须返回错误")
					}
					if info, statErr := os.Stat(filepath.Join(helpers.RootDir, "qms.update.tar.gz")); statErr == nil && !info.IsDir() {
						t.Fatal("失败不得发布更新包")
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					src := filepath.Join(helpers.ConfigDir, "update")
					binary := "QMediaSync.exe"
					if platform == "docker" {
						binary, src = "QMediaSync", t.TempDir()
						if err := helpers.ExtractTarGz(filepath.Join(helpers.RootDir, "qms.update.tar.gz"), src); err != nil {
							t.Fatal(err)
						}
					}
					if got := readTestFile(t, filepath.Join(src, binary)); got != "new-binary" {
						t.Fatalf("binary = %q", got)
					}
					if got := readTestFile(t, filepath.Join(src, "web_statics", "index.html")); got != "new-web" {
						t.Fatalf("web = %q", got)
					}
					if _, err := os.Stat(filepath.Join(src, "stale.js")); !os.IsNotExist(err) {
						t.Fatal("不应复用残留解压内容")
					}
				}
				if paths, err := filepath.Glob(filepath.Join(helpers.RootDir, ".qms-update-*")); err != nil || len(paths) != 0 {
					t.Fatalf("交付临时文件未清理：%v, %v", paths, err)
				}
			})
		}
	}
}

// writeReleaseArchive 按发布包结构生成 tar.gz：条目名即归档内路径。
func writeReleaseArchive(t *testing.T, files map[string]string) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "QMediaSync_linux_x86_64.tar.gz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	for _, closer := range []io.Closer{tw, gz, file} {
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return archivePath
}

func TestInstallSystemdUpdateReplacesReleaseFiles(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "QMediaSync"), "old-binary")
	writeTestFile(t, filepath.Join(root, "web_statics", "index.html"), "old-web")
	writeTestFile(t, filepath.Join(root, "web_statics", "stale.js"), "stale")
	writeTestFile(t, filepath.Join(root, "scripts", "custom.sh"), "keep")
	writeTestFile(t, filepath.Join(root, "config", "config.yaml"), "keep")
	archive := writeReleaseArchive(t, map[string]string{
		"QMediaSync_linux_x86_64/QMediaSync":                   "new-binary",
		"QMediaSync_linux_x86_64/web_statics/index.html":       "new-web",
		"QMediaSync_linux_x86_64/scripts/docker-entrypoint.sh": "docker-only",
	})

	if err := updater.InstallSystemdUpdate(archive, root); err != nil {
		t.Fatalf("安装更新失败：%v", err)
	}

	for path, want := range map[string]string{
		"QMediaSync":                 "new-binary",
		"web_statics/index.html":     "new-web",
		"old/QMediaSync":             "old-binary",
		"old/web_statics/index.html": "old-web",
		"scripts/custom.sh":          "keep",
		"config/config.yaml":         "keep",
	} {
		if got := readTestFile(t, filepath.Join(root, path)); got != want {
			t.Fatalf("%s = %q，期望 %q", path, got, want)
		}
	}
	// 可执行位只在支持的平台断言；Windows 没有 POSIX 权限位。
	if info, err := os.Stat(filepath.Join(root, "QMediaSync")); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0) {
		t.Fatalf("新程序必须可执行：%v %v", info, err)
	}
	for _, path := range []string{"web_statics/stale.js", "scripts/docker-entrypoint.sh", "update"} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s 不应存在，stat err = %v", path, err)
		}
	}
}

func TestInstallReleaseFilesKeepsOldVersionOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		withoutWeb bool
		binaryName string
	}{
		{name: "Linux 更新包不完整", withoutWeb: true, binaryName: "QMediaSync"},
		{name: "Windows 更新包不完整", withoutWeb: true, binaryName: "QMediaSync.exe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, src := t.TempDir(), t.TempDir()
			writeTestFile(t, filepath.Join(root, tc.binaryName), "old-binary")
			writeTestFile(t, filepath.Join(root, "web_statics", "index.html"), "old-web")
			writeTestFile(t, filepath.Join(src, tc.binaryName), "new-binary")

			if err := updater.InstallReleaseFiles(src, root, tc.binaryName); err == nil {
				t.Fatal("安装失败时必须返回错误")
			}

			if got := readTestFile(t, filepath.Join(root, tc.binaryName)); got != "old-binary" {
				t.Fatalf("QMediaSync = %q，期望恢复旧版本", got)
			}
			if got := readTestFile(t, filepath.Join(root, "web_statics", "index.html")); got != "old-web" {
				t.Fatalf("web_statics/index.html = %q，期望恢复旧版本", got)
			}
		})
	}
}

func TestUpdateToVersionRejectsUnsupportedRuntime(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS := helpers.IsFnOS
	t.Cleanup(func() {
		helpers.IsFnOS = oldFnOS
	})
	svc := useTestUpdateService(t, updater.ServiceOptions{})
	// 飞牛在任何宿主平台上都不支持在线更新，使结果不依赖测试机是否运行在 Docker 中。
	helpers.IsFnOS = true

	req := httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v1.0.0","channel":"github"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	UpdateToVersion(c)

	var body httpapi.APIResponse[any]
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusServiceUnavailable || body.Status != rec.Code || body.ErrorCode != "UPDATE_UNSUPPORTED" || body.Instance == "" {
		t.Fatalf("响应体 = %s，期望拒绝不支持的运行方式: %v", rec.Body, err)
	}
	if info := svc.Snapshot(); info != nil {
		t.Fatalf("不支持的运行方式不能创建更新任务：%+v", info)
	}
}

func TestVerifyUpdatePackageChecksSha256(t *testing.T) {
	oldKey := updater.ReleaseSigningPublicKeyHex
	oldLogger := helpers.AppLogger
	priv, pubHex := generateControllerTestSigningKey(t)
	updater.ReleaseSigningPublicKeyHex = pubHex
	helpers.AppLogger = nil
	t.Cleanup(func() {
		updater.ReleaseSigningPublicKeyHex = oldKey
		helpers.AppLogger = oldLogger
	})

	pkg := filepath.Join(t.TempDir(), "qmediasync_linux_x86_64.tar.gz")
	if err := os.WriteFile(pkg, []byte("package"), 0644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("package"))
	checksums := hex.EncodeToString(sum[:]) + "  qmediasync_linux_x86_64.tar.gz\n"
	sig := ed25519.Sign(priv, []byte(checksums))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = io.WriteString(w, checksums)
		case "/checksums.txt.sig":
			_, _ = w.Write(sig)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if err := updater.VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, ""); err != nil {
		t.Fatalf("expected signed checksum to match: %v", err)
	}
	checksums = strings.Repeat("0", 64) + "  qmediasync_linux_x86_64.tar.gz\n"
	sig = ed25519.Sign(priv, []byte(checksums))
	if err := updater.VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, ""); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}
	if err := updater.VerifyUpdatePackage(context.Background(), "", "", srv.URL+"/checksums.txt.sig", pkg, ""); !errors.Is(err, updater.ErrChecksumMissing) {
		t.Fatalf("expected ErrChecksumMissing, got: %v", err)
	}
	if err := updater.VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", "", pkg, ""); !errors.Is(err, updater.ErrSignatureMissing) {
		t.Fatalf("expected ErrSignatureMissing, got: %v", err)
	}
	updater.ReleaseSigningPublicKeyHex = ""
	if err := updater.VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, ""); !errors.Is(err, updater.ErrSigningKeyMissing) {
		t.Fatalf("expected ErrSigningKeyMissing, got: %v", err)
	}
}

func TestGetLastReleaseAndUpdateToVersionRejectNonGitHubChannels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS, oldRoot := helpers.IsFnOS, helpers.RootDir
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		helpers.IsFnOS, helpers.RootDir = oldFnOS, oldRoot
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(configsettings.GetHTTPProxy(), "")
	})
	useTestUpdateService(t, updater.ServiceOptions{})
	helpers.IsFnOS = false
	helpers.RootDir = t.TempDir()
	t.Setenv("DOCKER", "1")
	t.Setenv("QMS_SYSTEMD_UPDATE", "")
	t.Setenv("INVOCATION_ID", "")

	for _, badChannel := range []string{"gitee", "custom", "gitlab"} {
		t.Run("GetLastRelease/"+badChannel, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/update/last?force=1&channel="+badChannel, nil)
			GetLastRelease(c)

			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("GetLastRelease(%q) = %d %s, err=%v", badChannel, rec.Code, rec.Body, err)
			}
		})

		t.Run("UpdateToVersion/"+badChannel, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(fmt.Sprintf(`{"version":"v1.0.0","channel":%q}`, badChannel)))
			c.Request.Header.Set("Content-Type", "application/json")
			UpdateToVersion(c)

			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest || body.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("UpdateToVersion(%q) = %d %s, err=%v", badChannel, rec.Code, rec.Body, err)
			}
		})
	}

	t.Run("GetLastRelease 默认空渠道按 github 处理并保持 JSON 数组响应格式", func(t *testing.T) {
		github.UpdateNetworkConfig("", "")
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
		})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/update/last?force=1", nil)
		GetLastRelease(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("默认渠道应返回 200，实际 %d %s", rec.Code, rec.Body)
		}
		var raw struct {
			Status int             `json:"status"`
			Data   json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("解析响应失败：%v", err)
		}
		if trimmed := strings.TrimSpace(string(raw.Data)); !strings.HasPrefix(trimmed, "[") {
			t.Fatalf("GET /api/update/last 的 data 必须保持 JSON 数组，实际：%s", trimmed)
		}
	})
}

func TestUpdateToVersionMirrorPreflightAndSignatureRequirement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS, oldRoot, oldConfig := helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir
	oldLogger, oldKey := helpers.AppLogger, updater.ReleaseSigningPublicKeyHex
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir = oldFnOS, oldRoot, oldConfig
		helpers.AppLogger, updater.ReleaseSigningPublicKeyHex = oldLogger, oldKey
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(configsettings.GetHTTPProxy(), "")
	})

	helpers.IsFnOS = false
	helpers.RootDir = t.TempDir()
	helpers.ConfigDir = t.TempDir()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Setenv("DOCKER", "1")
	t.Setenv("QMS_SYSTEMD_UPDATE", "")
	t.Setenv("INVOCATION_ID", "")

	goarch := runtime.GOARCH
	if goarch == "amd64" {
		goarch = "x86_64"
	}
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	assetName := fmt.Sprintf("QMediaSync_%s_%s%s", runtime.GOOS, goarch, ext)

	_, pubHex := generateControllerTestSigningKey(t)
	fullAssets := fmt.Sprintf(
		`[{"name":%q,"browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/%s"},{"name":"checksums.txt","browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/checksums.txt"},{"name":"checksums.txt.sig","browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/checksums.txt.sig"}]`,
		assetName, assetName,
	)

	for _, tc := range []struct {
		name         string
		directGitHub bool
		pubKeyHex    string
		assets       string
		wantCode     string
	}{
		{
			name:      "镜像渠道无内置公钥在下载前拒绝",
			pubKeyHex: "",
			assets:    fullAssets,
			wantCode:  "UPDATE_SIGNING_KEY_MISSING",
		},
		{
			name:         "直连渠道无内置公钥同样在下载前拒绝",
			directGitHub: true,
			pubKeyHex:    "",
			assets:       fullAssets,
			wantCode:     "UPDATE_SIGNING_KEY_MISSING",
		},
		{
			name:      "嵌入公钥时缺少checksums.txt在下载前拒绝",
			pubKeyHex: pubHex,
			assets:    fmt.Sprintf(`[{"name":%q,"browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/%s"}]`, assetName, assetName),
			wantCode:  "UPDATE_CHECKSUM_MISSING",
		},
		{
			name:      "嵌入公钥时缺少checksums.txt.sig在下载前拒绝",
			pubKeyHex: pubHex,
			assets:    fmt.Sprintf(`[{"name":%q,"browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/%s"},{"name":"checksums.txt","browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/checksums.txt"}]`, assetName, assetName),
			wantCode:  "UPDATE_SIGNATURE_MISSING",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := useTestUpdateService(t, updater.ServiceOptions{})
			updater.ReleaseSigningPublicKeyHex = tc.pubKeyHex
			github.UpdateNetworkConfig("", "")

			releaseJSON := fmt.Sprintf(`[{"tag_name":"v9.9.9","assets":%s}]`, tc.assets)
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if tc.directGitHub {
					if req.URL.Host == "api.github.com" && req.URL.Path == "/repos/chen8945/QMediaSync/releases" {
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(releaseJSON)), Request: req}, nil
					}
					if req.URL.Host == "github.com" && req.URL.Path == "/chen8945/QMediaSync/releases/latest/download/checksums.txt" {
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
					}
				} else {
					if req.URL.Host == "api.github.com" || req.URL.Host == "github.com" {
						return nil, errors.New("direct github blocked")
					}
					if req.URL.Host == "gh-proxy.968899.xyz" && strings.HasSuffix(req.URL.Path, "/https://api.github.com/repos/chen8945/QMediaSync/releases") {
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(releaseJSON)), Request: req}, nil
					}
					if req.URL.Host == "gh-proxy.968899.xyz" && strings.HasSuffix(req.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") {
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
					}
				}
				t.Errorf("预检拒绝前不应发起资源下载：%s", req.URL)
				return nil, errors.New("unexpected download")
			})

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v9.9.9","channel":"github"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			UpdateToVersion(c)

			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest || body.ErrorCode != tc.wantCode {
				t.Fatalf("响应 = %d %s, err=%v, wantErrorCode=%s", rec.Code, rec.Body, err, tc.wantCode)
			}
			if svc.Snapshot() != nil {
				t.Fatal("预检失败后不应启动更新任务")
			}
		})
	}
}

func TestGetUpdateChannelStatusAllModes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(configsettings.GetHTTPProxy(), "")
	})

	callHandler := func(t *testing.T) (httpapi.APIResponse[github.ChannelStatus], string) {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/update/channel", nil)
		GetUpdateChannel(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("GetUpdateChannel HTTP = %d, body = %s", rec.Code, rec.Body)
		}
		var body httpapi.APIResponse[github.ChannelStatus]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("解析 GetUpdateChannel 响应失败：%v", err)
		}
		if body.Status != http.StatusOK {
			t.Fatalf("body.Status = %d, want 200", body.Status)
		}
		return body, rec.Body.String()
	}

	t.Run("直连模式", func(t *testing.T) {
		github.UpdateNetworkConfig("", "")
		body, _ := callHandler(t)
		if body.Data.Mode != github.ChannelModeDirect || body.Data.Label != "直连 GitHub" || body.Data.MirrorURL != "" || body.Data.ProxyConfigured {
			t.Fatalf("direct status = %+v", body.Data)
		}
	})

	t.Run("自定义镜像模式并去除查询参数敏感信息", func(t *testing.T) {
		github.UpdateNetworkConfig("", "https://mirror.example.com/proxy?token=supersecret&url={url}")
		body, raw := callHandler(t)
		if body.Data.Mode != github.ChannelModeCustomMirror || body.Data.Label != "使用自定义镜像" || body.Data.MirrorURL != "https://mirror.example.com/proxy" || body.Data.ProxyConfigured {
			t.Fatalf("custom_mirror status = %+v", body.Data)
		}
		if strings.Contains(raw, "supersecret") {
			t.Fatalf("响应体泄露查询敏感参数：%s", raw)
		}
	})

	t.Run("出站代理模式且不泄露凭据", func(t *testing.T) {
		github.UpdateNetworkConfig("http://alice:proxysecret@127.0.0.1:7890", "")
		body, raw := callHandler(t)
		if body.Data.Mode != github.ChannelModeProxy || body.Data.Label != "使用系统代理" || body.Data.MirrorURL != "" || !body.Data.ProxyConfigured {
			t.Fatalf("proxy status = %+v", body.Data)
		}
		if strings.Contains(raw, "proxysecret") || strings.Contains(raw, "alice") {
			t.Fatalf("响应体泄露代理凭据：%s", raw)
		}
	})

	t.Run("直连失败回退内置加速节点", func(t *testing.T) {
		github.UpdateNetworkConfig("", "")
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "github.com" {
				return nil, errors.New("direct blocked")
			}
			if req.URL.Host == "gh-proxy.968899.xyz" && strings.HasSuffix(req.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			return nil, errors.New("unexpected host: " + req.URL.Host)
		})
		dlClient, err := github.GetManager().GetDownloadClient(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadClient 失败：%v", err)
		}
		resp, err := dlClient.Get("https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt")
		if err != nil {
			t.Fatalf("下载请求应回退内置节点：%v", err)
		}
		resp.Body.Close()
		body, _ := callHandler(t)
		if body.Data.Mode != github.ChannelModeBuiltinMirror || body.Data.Label != "内置加速节点" || body.Data.MirrorURL != github.GithubProxyURL || body.Data.ProxyConfigured {
			t.Fatalf("builtin_mirror status = %+v", body.Data)
		}
	})
}

func TestUpdateToVersionCustomMirrorHardFailAndDownloadOnlySplit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS, oldRoot, oldConfig := helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir
	oldLogger, oldKey := helpers.AppLogger, updater.ReleaseSigningPublicKeyHex
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir = oldFnOS, oldRoot, oldConfig
		helpers.AppLogger, updater.ReleaseSigningPublicKeyHex = oldLogger, oldKey
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(configsettings.GetHTTPProxy(), "")
	})

	helpers.IsFnOS = false
	helpers.RootDir = t.TempDir()
	helpers.ConfigDir = t.TempDir()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	updater.ReleaseSigningPublicKeyHex = ""
	t.Setenv("DOCKER", "1")
	t.Setenv("QMS_SYSTEMD_UPDATE", "")
	t.Setenv("INVOCATION_ID", "")

	goarch := runtime.GOARCH
	if goarch == "amd64" {
		goarch = "x86_64"
	}
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	assetName := fmt.Sprintf("QMediaSync_%s_%s%s", runtime.GOOS, goarch, ext)
	releaseWithoutChecksums := fmt.Sprintf(`[{"tag_name":"v9.9.9","assets":[{"name":%q,"browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/%s"}]}]`, assetName, assetName)

	t.Run("自定义镜像不可达时在后台下载阶段明确报错且绝不静默回退", func(t *testing.T) {
		_, pubHex := generateControllerTestSigningKey(t)
		updater.ReleaseSigningPublicKeyHex = pubHex
		done := make(chan updater.UpdateProgress, 1)
		svc := useTestUpdateService(t, updater.ServiceOptions{
			OnPhaseChange: func(phase updater.UpdatePhase, progress updater.UpdateProgress) {
				if phase == updater.PhaseFailed {
					select {
					case done <- progress:
					default:
					}
				}
			},
		})
		brokenMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer brokenMirror.Close()

		fullRelease := fmt.Sprintf(
			`[{"tag_name":"v9.9.9","assets":[{"name":%q,"browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/%s"},{"name":"checksums.txt","browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/checksums.txt"},{"name":"checksums.txt.sig","browser_download_url":"https://github.com/chen8945/QMediaSync/releases/download/v9.9.9/checksums.txt.sig"}]}]`,
			assetName, assetName,
		)
		github.UpdateNetworkConfig("", brokenMirror.URL)
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Host {
			case "api.github.com":
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(fullRelease)), Request: req}, nil
			case "github.com", "gh-proxy.968899.xyz":
				t.Errorf("自定义镜像不可达时不应回退直连或内置镜像：%s", req.URL)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			default:
				return oldTransport.RoundTrip(req)
			}
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v9.9.9","channel":"github"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		UpdateToVersion(c)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("响应 = %d %s，期望 202", rec.Code, rec.Body)
		}

		select {
		case failedSnap := <-done:
			if failedSnap.ErrorMessage != updater.CustomMirrorFailureMessage {
				t.Fatalf("ErrorMessage = %q，期望 %q", failedSnap.ErrorMessage, updater.CustomMirrorFailureMessage)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("等待自定义镜像下载失败超时")
		}
		if snap := svc.Snapshot(); snap == nil || snap.Status != string(updater.StatusFailed) || snap.ErrorMessage != updater.CustomMirrorFailureMessage {
			t.Fatalf("最终快照 = %+v", snap)
		}
	})

	t.Run("仅支持下载的自定义镜像与直连API分离探测并在缺校验文件时拒绝", func(t *testing.T) {
		_, pubHex := generateControllerTestSigningKey(t)
		updater.ReleaseSigningPublicKeyHex = pubHex
		svc := useTestUpdateService(t, updater.ServiceOptions{})
		downloadOnlyMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "api.github.com") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") {
				w.WriteHeader(http.StatusOK)
				return
			}
			t.Errorf("预检拒绝前不应下载发布包：%s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer downloadOnlyMirror.Close()

		github.UpdateNetworkConfig("", downloadOnlyMirror.URL)
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(releaseWithoutChecksums)), Request: req}, nil
			}
			if req.URL.Host == "github.com" || req.URL.Host == "gh-proxy.968899.xyz" {
				t.Errorf("自定义镜像生效时不应直接访问 %s", req.URL)
				return nil, errors.New("unexpected fallback")
			}
			return oldTransport.RoundTrip(req)
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/update/to-version", strings.NewReader(`{"version":"v9.9.9","channel":"github"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		UpdateToVersion(c)

		var body httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest || body.ErrorCode != "UPDATE_CHECKSUM_MISSING" {
			t.Fatalf("响应 = %d %s, err=%v", rec.Code, rec.Body, err)
		}
		if svc.Snapshot() != nil {
			t.Fatal("镜像预检缺少 checksums.txt 时不应启动更新任务")
		}
	})
}

func TestUpdateStatusAndSettingsEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldSettings := configsettings.SettingsGlobal
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		configsettings.SettingsGlobal = oldSettings
		configruntime.Reset()
		helpers.AppLogger = oldLogger
	})

	setupControllerTestDB(t, &models.Settings{})
	def := models.DefaultV75Settings()
	if err := db.Db.Create(&def).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.LoadSettings()

	opts := newStubUpdateServiceOptions(t)
	opts.CurrentVersion = func() string { return "0.15.21-beta.20261207010815.g7730964" }
	opts.ListStableReleases = func(ctx context.Context, limit int) ([]updater.ReleaseInfo, error) {
		return []updater.ReleaseInfo{{Version: "v0.15.21"}}, nil
	}
	svc := useTestUpdateService(t, opts)
	_, _ = svc.GetLastReleases(t.Context(), "github", true)

	r := gin.New()
	r.GET("/api/update/status", GetUpdateStatus)
	r.GET("/api/setting/update", GetUpdateSettings)
	r.POST("/api/setting/update", UpdateUpdateSettings)

	t.Run("GetUpdateStatus_Beta面对同基线正式版不误报has_update", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/update/status", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP = %d body=%s", rec.Code, rec.Body.String())
		}
		var resp httpapi.APIResponse[updater.UpdateStatusSummary]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.HasUpdate || !resp.Data.IsPrereleaseCurrent || resp.Data.AutoUpdateEligible || !resp.Data.OnlineUpdateSupported {
			t.Fatalf("Beta 状态摘要异常：%+v", resp.Data)
		}
	})

	t.Run("UpdateSettings读写与Cron校验", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/setting/update", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET HTTP = %d body=%s", rec.Code, rec.Body.String())
		}
		var getResp httpapi.APIResponse[UpdateSettingsResponse]
		if err := json.Unmarshal(rec.Body.Bytes(), &getResp); err != nil {
			t.Fatal(err)
		}
		if !getResp.Data.AutoCheckUpdate || getResp.Data.AutoUpdate || getResp.Data.UpdateCheckCron != models.DefaultUpdateCheckCron {
			t.Fatalf("默认更新设置响应异常：%+v", getResp.Data)
		}

		badReq := httptest.NewRequest(http.MethodPost, "/api/setting/update", strings.NewReader(`{"auto_check_update":true,"auto_update":false,"update_check_cron":"invalid-cron"}`))
		badReq.Header.Set("Content-Type", "application/json")
		badRec := httptest.NewRecorder()
		r.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("非法 cron 应返回 400，实际 %d body=%s", badRec.Code, badRec.Body.String())
		}

		goodReq := httptest.NewRequest(http.MethodPost, "/api/setting/update", strings.NewReader(`{"auto_check_update":true,"auto_update":true,"update_check_cron":"15 6 * * *"}`))
		goodReq.Header.Set("Content-Type", "application/json")
		goodRec := httptest.NewRecorder()
		r.ServeHTTP(goodRec, goodReq)
		if goodRec.Code != http.StatusOK {
			t.Fatalf("保存更新设置失败 %d body=%s", goodRec.Code, goodRec.Body.String())
		}
		var saveResp httpapi.APIResponse[UpdateSettingsResponse]
		if err := json.Unmarshal(goodRec.Body.Bytes(), &saveResp); err != nil {
			t.Fatal(err)
		}
		if !saveResp.Data.AutoCheckUpdate || !saveResp.Data.AutoUpdate || saveResp.Data.UpdateCheckCron != "15 6 * * *" {
			t.Fatalf("保存响应异常：%+v", saveResp.Data)
		}
		_ = synccron.UpdateAutoUpdateCron()
	})

	t.Run("不支持在线更新的环境允许检查并拒绝自动更新", func(t *testing.T) {
		unsupportedOpts := newStubUpdateServiceOptions(t)
		unsupportedOpts.DetectPlatform = func() updater.PlatformMode { return updater.PlatformUnsupported }
		useTestUpdateService(t, unsupportedOpts)

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/setting/update", nil))
		var getResp httpapi.APIResponse[UpdateSettingsResponse]
		if err := json.Unmarshal(rec.Body.Bytes(), &getResp); err != nil {
			t.Fatal(err)
		}
		if getResp.Data.OnlineUpdateSupported || getResp.Data.AutoUpdate || getResp.Data.AutoUpdateEligible {
			t.Fatalf("不支持环境不应报告可自动更新：%+v", getResp.Data)
		}

		badReq := httptest.NewRequest(http.MethodPost, "/api/setting/update", strings.NewReader(`{"auto_check_update":true,"auto_update":true,"update_check_cron":"0 5 * * *"}`))
		badReq.Header.Set("Content-Type", "application/json")
		badRec := httptest.NewRecorder()
		r.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("不支持环境开启 auto_update 应返回 400，实际 %d body=%s", badRec.Code, badRec.Body.String())
		}
	})
}
