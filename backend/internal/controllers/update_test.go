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

	"qmediasync/internal/github"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/updater"

	"github.com/gin-gonic/gin"
)

func TestUpdateProgressReturnsSnapshotForTerminalStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldInfo := currentUpdateInfo
	oldCancel := currentUpdateCancel
	t.Cleanup(func() {
		currentUpdateInfo = oldInfo
		currentUpdateCancel = oldCancel
	})

	setCurrentUpdateInfoForTest(&updateInfo{
		Version:    "v0.16.0",
		Progress:   100,
		TotalSize:  100,
		Downloaded: 100,
		Status:     string(updateStatusCompleted),
	})

	req := httptest.NewRequest(http.MethodGet, "/api/update/progress", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	UpdateProgress(c)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP 状态码 = %d，期望 %d", rec.Code, http.StatusOK)
	}
	var body httpapi.APIResponse[updateInfo]
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != rec.Code || body.Data.Status != string(updateStatusCompleted) || body.Data.Progress != 100 {
		t.Fatalf("响应体 = %s，期望包含 completed 终态快照: %v", rec.Body, err)
	}
}

func TestUpdateProgressReturnsIdleWhenNoSnapshot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldInfo := currentUpdateInfo
	oldCancel := currentUpdateCancel
	t.Cleanup(func() {
		currentUpdateInfo = oldInfo
		currentUpdateCancel = oldCancel
	})

	setCurrentUpdateInfoForTest(nil)

	req := httptest.NewRequest(http.MethodGet, "/api/update/progress", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	UpdateProgress(c)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP 状态码 = %d，期望 %d", rec.Code, http.StatusOK)
	}
	var body httpapi.APIResponse[updateInfo]
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != rec.Code || body.Data.Status != string(updateStatusIdle) || body.ErrorCode != "" {
		t.Fatalf("响应体 = %s，期望成功查询空闲状态: %v", rec.Body, err)
	}
}

func TestUpdateProgressReturnsFailedTaskWithoutInternalCause(t *testing.T) {
	oldInfo, oldCancel := currentUpdateInfo, currentUpdateCancel
	t.Cleanup(func() { currentUpdateInfo, currentUpdateCancel = oldInfo, oldCancel })
	setCurrentUpdateInfoForTest(&updateInfo{Status: string(updateStatusFailed), ErrorMessage: "permission denied: /private/update/QMediaSync"})
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/update/progress", nil)
	UpdateProgress(c)
	var body httpapi.APIResponse[updateInfo]
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK || body.Status != response.Code || body.Data.Status != string(updateStatusFailed) || body.Data.ErrorMessage == "" || body.ErrorCode != "" {
		t.Fatalf("failed task must remain a successful snapshot query: %s, %v", response.Body, err)
	}
	if strings.Contains(response.Body.String(), "/private/update") || currentUpdateInfo.ErrorMessage != "permission denied: /private/update/QMediaSync" {
		t.Fatalf("public projection must be safe and preserve internal task state: %s", response.Body)
	}
}

func TestCancelUpdateMarksSnapshotCancelled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldInfo := currentUpdateInfo
	oldCancel := currentUpdateCancel
	t.Cleanup(func() {
		currentUpdateInfo = oldInfo
		currentUpdateCancel = oldCancel
	})

	cancelCalled := false
	currentUpdateMu.Lock()
	currentUpdateInfo = &updateInfo{Version: "v0.16.0", Status: string(updateStatusDownloading)}
	currentUpdateCancel = func() { cancelCalled = true }
	currentUpdateMu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/api/update/cancel", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	CancelUpdate(c)

	if !cancelCalled {
		t.Fatal("取消函数未被调用")
	}
	info := getCurrentUpdateInfoSnapshot()
	if info == nil || info.Status != string(updateStatusCancelled) {
		t.Fatalf("取消后状态 = %+v，期望 cancelled", info)
	}
}

func TestCancelUpdateRejectsTaskPastDownload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldInfo := currentUpdateInfo
	oldCancel := currentUpdateCancel
	t.Cleanup(func() {
		currentUpdateInfo = oldInfo
		currentUpdateCancel = oldCancel
	})

	finished := make(chan struct{})
	close(finished)
	for _, tc := range []struct {
		name   string
		status updateStatus
		done   chan struct{}
		code   string
	}{
		{name: "上一轮已结束", status: updateStatusFailed, done: finished, code: "UPDATE_NOT_RUNNING"},
		{name: "安装中", status: updateStatusInstall, done: make(chan struct{}), code: "UPDATE_CANNOT_CANCEL"},
		{name: "安装完成等待重启", status: updateStatusCompleted, done: make(chan struct{}), code: "UPDATE_CANNOT_CANCEL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cancelCalled := false
			currentUpdateMu.Lock()
			currentUpdateInfo = &updateInfo{Version: "v0.16.0", Status: string(tc.status), done: tc.done}
			currentUpdateCancel = func() { cancelCalled = true }
			currentUpdateMu.Unlock()

			req := httptest.NewRequest(http.MethodPost, "/api/update/cancel", nil)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = req

			CancelUpdate(c)

			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusConflict || body.Status != rec.Code || body.ErrorCode != tc.code || body.Instance == "" {
				t.Fatalf("取消拒绝响应不符合状态契约: %s, %v", rec.Body, err)
			}
			if info := getCurrentUpdateInfoSnapshot(); cancelCalled || info.Status != string(tc.status) {
				t.Fatalf("取消被拒绝后状态 = %s，取消函数调用 = %v", info.Status, cancelCalled)
			}
		})
	}
}

func TestBeginUpdateInstallExcludesCancel(t *testing.T) {
	oldInfo := currentUpdateInfo
	oldCancel := currentUpdateCancel
	t.Cleanup(func() {
		currentUpdateInfo = oldInfo
		currentUpdateCancel = oldCancel
	})

	setCurrentUpdateInfoForTest(&updateInfo{Status: string(updateStatusCancelled)})
	if beginUpdateInstall() {
		t.Fatal("已取消的任务不能进入安装")
	}
	if info := getCurrentUpdateInfoSnapshot(); info.Status != string(updateStatusCancelled) {
		t.Fatalf("已取消任务状态 = %s，期望保持 cancelled", info.Status)
	}

	setCurrentUpdateInfoForTest(&updateInfo{Status: string(updateStatusDownloading), TotalSize: 100, done: make(chan struct{})})
	if !beginUpdateInstall() {
		t.Fatal("下载完成且未取消的任务应进入安装")
	}
	if info := getCurrentUpdateInfoSnapshot(); info.Status != string(updateStatusInstall) || info.Downloaded != 100 {
		t.Fatalf("进入安装后状态 = %+v", info)
	}
}

func TestCancelledUpdateStillOccupiesUntilDone(t *testing.T) {
	done := make(chan struct{})
	info := &updateInfo{Status: string(updateStatusCancelled), done: done}

	if !isUpdateTaskRunning(info) {
		t.Fatal("已取消但 goroutine 未退出的更新任务应继续占用更新槽位")
	}

	close(done)
	if isUpdateTaskRunning(info) {
		t.Fatal("done 关闭后更新任务不应继续占用更新槽位")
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
			if got := supportsOnlineUpdate(); got != tc.want {
				t.Fatalf("supportsOnlineUpdate() = %v，期望 %v", got, tc.want)
			}
			if got := isSystemdOnlineUpdate(); got != tc.wantSystemd {
				t.Fatalf("isSystemdOnlineUpdate() = %v，期望 %v", got, tc.wantSystemd)
			}
		})
	}
}

func TestUpdateToVersionRejectsSystemdInstallBeforeDownload(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd 在线更新只在 Linux 上启用")
	}
	gin.SetMode(gin.TestMode)
	oldInfo, oldCancel := currentUpdateInfo, currentUpdateCancel
	oldFnOS, oldRootDir := helpers.IsFnOS, helpers.RootDir
	t.Cleanup(func() {
		currentUpdateInfo, currentUpdateCancel = oldInfo, oldCancel
		helpers.IsFnOS, helpers.RootDir = oldFnOS, oldRootDir
	})
	setCurrentUpdateInfoForTest(nil)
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
			if info := getCurrentUpdateInfoSnapshot(); info != nil {
				t.Fatalf("下载前拒绝时不能创建更新任务：%+v", info)
			}
		})
	}
}

func TestUpdateToVersionRejectsUnavailableTargetsBeforeDownload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldInfo, oldCancel := currentUpdateInfo, currentUpdateCancel
	oldFnOS, oldRoot, oldLogger := helpers.IsFnOS, helpers.RootDir, helpers.AppLogger
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		currentUpdateInfo, currentUpdateCancel = oldInfo, oldCancel
		helpers.IsFnOS, helpers.RootDir, helpers.AppLogger = oldFnOS, oldRoot, oldLogger
		http.DefaultTransport = oldTransport
		github.UpdateConfig(models.GetHTTPProxy())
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
			setCurrentUpdateInfoForTest(nil)
			github.UpdateConfig("")
			requests := 0
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if req.URL.Host != "api.github.com" || req.URL.Path != "/repos/chen8945/QMediaSync/releases" {
					t.Errorf("target refusal attempted a download: %s", req.URL)
					return nil, errors.New("unexpected download")
				}
				status, body := http.StatusOK, "[]"
				// The manager's connection probe succeeds; the real release query determines the result.
				if requests > 1 {
					if tc.lookupError != nil {
						return nil, tc.lookupError
					}
					body = tc.releases
					if tc.lookupStatus != 0 {
						status = tc.lookupStatus
					}
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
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
			if requests != 2 || getCurrentUpdateInfoSnapshot() != nil {
				t.Errorf("refusal must stop after probe/query without starting an update: requests=%d, task=%+v", requests, getCurrentUpdateInfoSnapshot())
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
	oldInfo := currentUpdateInfo
	oldCancel := currentUpdateCancel
	oldFnOS := helpers.IsFnOS
	t.Cleanup(func() {
		currentUpdateInfo = oldInfo
		currentUpdateCancel = oldCancel
		helpers.IsFnOS = oldFnOS
	})
	setCurrentUpdateInfoForTest(nil)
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
	if info := getCurrentUpdateInfoSnapshot(); info != nil {
		t.Fatalf("不支持的运行方式不能创建更新任务：%+v", info)
	}
}

func TestCleanupUpdatePackageOnDownloadErrorRemovesPartialFile(t *testing.T) {
	updateFilename := filepath.Join(t.TempDir(), "QMediaSync.tar.gz")
	if err := os.WriteFile(updateFilename, []byte("partial"), 0o666); err != nil {
		t.Fatalf("写入临时更新包失败：%v", err)
	}

	cleanupUpdatePackageOnDownloadError(updateFilename)

	if _, err := os.Stat(updateFilename); !os.IsNotExist(err) {
		t.Fatalf("下载失败后临时更新包仍存在，stat err = %v", err)
	}
}

func TestVerifyUpdatePackageChecksSha256(t *testing.T) {
	oldKey := updater.ReleaseSigningPublicKeyHex
	oldLogger := helpers.AppLogger
	updater.ReleaseSigningPublicKeyHex = ""
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, checksums)
	}))
	defer srv.Close()

	if err := updater.VerifyUpdatePackage(context.Background(), "", srv.URL, "", pkg, "", true); err != nil {
		t.Fatalf("expected checksum to match: %v", err)
	}
	checksums = strings.Repeat("0", 64) + "  qmediasync_linux_x86_64.tar.gz\n"
	if err := updater.VerifyUpdatePackage(context.Background(), "", srv.URL, "", pkg, "", true); err == nil {
		t.Fatal("expected mismatch error")
	}
	if err := updater.VerifyUpdatePackage(context.Background(), "", "", "", pkg, "", true); err == nil {
		t.Fatal("expected missing checksum to fail when required")
	}
	if err := updater.VerifyUpdatePackage(context.Background(), "", "", "", pkg, "", false); err != nil {
		t.Fatalf("expected missing checksum to be tolerated: %v", err)
	}
}

func TestGetLastReleaseAndUpdateToVersionRejectNonGitHubChannels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldInfo, oldCancel := currentUpdateInfo, currentUpdateCancel
	oldFnOS, oldRoot := helpers.IsFnOS, helpers.RootDir
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		currentUpdateInfo, currentUpdateCancel = oldInfo, oldCancel
		helpers.IsFnOS, helpers.RootDir = oldFnOS, oldRoot
		http.DefaultTransport = oldTransport
		github.UpdateConfig(models.GetHTTPProxy())
	})
	setCurrentUpdateInfoForTest(nil)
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
		github.GetManager()
		github.UpdateConfig("")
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
	oldInfo, oldCancel := currentUpdateInfo, currentUpdateCancel
	oldFnOS, oldRoot, oldConfig := helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir
	oldLogger, oldKey := helpers.AppLogger, updater.ReleaseSigningPublicKeyHex
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		currentUpdateInfo, currentUpdateCancel = oldInfo, oldCancel
		helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir = oldFnOS, oldRoot, oldConfig
		helpers.AppLogger, updater.ReleaseSigningPublicKeyHex = oldLogger, oldKey
		http.DefaultTransport = oldTransport
		github.UpdateConfig(models.GetHTTPProxy())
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

	_, _, pubHex := func() (ed25519.PublicKey, ed25519.PrivateKey, string) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return pub, priv, hex.EncodeToString(pub)
	}()

	for _, tc := range []struct {
		name      string
		pubKeyHex string
		assets    string
		wantCode  string
	}{
		{
			name:      "镜像渠道缺少checksums.txt在下载前拒绝",
			pubKeyHex: "",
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
			setCurrentUpdateInfoForTest(nil)
			updater.ReleaseSigningPublicKeyHex = tc.pubKeyHex
			github.GetManager()
			github.UpdateConfig("")

			releaseJSON := fmt.Sprintf(`[{"tag_name":"v9.9.9","assets":%s}]`, tc.assets)
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "api.github.com" || req.URL.Host == "github.com" {
					return nil, errors.New("direct github blocked")
				}
				if req.URL.Host == "gh.llkk.cc" && strings.HasSuffix(req.URL.Path, "/https://api.github.com/repos/chen8945/QMediaSync/releases") {
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(releaseJSON)), Request: req}, nil
				}
				if req.URL.Host == "gh.llkk.cc" && strings.HasSuffix(req.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") {
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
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
			if getCurrentUpdateInfoSnapshot() != nil {
				t.Fatal("预检失败后不应启动更新任务")
			}
		})
	}
}

func TestHandedOffUpdateRemainsRunning(t *testing.T) {
	done := make(chan struct{})
	close(done)
	if !isUpdateTaskRunning(&updateInfo{Status: string(updateStatusInstall), done: done}) {
		t.Fatal("更新包交付后安装仍在进行，不能接受另一轮更新")
	}
}

func TestTriggerUpdateReportsStartFailure(t *testing.T) {
	oldConfig, oldStart := helpers.ConfigDir, startUpdateProcess
	t.Cleanup(func() { helpers.ConfigDir, startUpdateProcess = oldConfig, oldStart })
	helpers.ConfigDir = t.TempDir()
	if err := os.Mkdir(filepath.Join(helpers.ConfigDir, "update"), 0755); err != nil {
		t.Fatal(err)
	}
	startUpdateProcess = func(string, string) bool { return false }
	if err := triggerUpdate(); err == nil {
		t.Fatal("更新进程启动失败必须传回调用方")
	}
}

func TestGetUpdateChannelStatusAllModes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(models.GetHTTPProxy(), "")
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
			if req.URL.Host == "gh.llkk.cc" && strings.HasSuffix(req.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			return nil, errors.New("unexpected host: " + req.URL.Host)
		})
		if _, err := github.GetManager().GetDownloadClient(t.Context()); err != nil {
			t.Fatalf("GetDownloadClient 应回退内置节点：%v", err)
		}
		body, _ := callHandler(t)
		if body.Data.Mode != github.ChannelModeBuiltinMirror || body.Data.Label != "内置加速节点" || body.Data.MirrorURL != github.GithubProxyURL || body.Data.ProxyConfigured {
			t.Fatalf("builtin_mirror status = %+v", body.Data)
		}
	})
}

func TestUpdateToVersionCustomMirrorHardFailAndDownloadOnlySplit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldInfo, oldCancel := currentUpdateInfo, currentUpdateCancel
	oldFnOS, oldRoot, oldConfig := helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir
	oldLogger, oldKey := helpers.AppLogger, updater.ReleaseSigningPublicKeyHex
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		currentUpdateInfo, currentUpdateCancel = oldInfo, oldCancel
		helpers.IsFnOS, helpers.RootDir, helpers.ConfigDir = oldFnOS, oldRoot, oldConfig
		helpers.AppLogger, updater.ReleaseSigningPublicKeyHex = oldLogger, oldKey
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(models.GetHTTPProxy(), "")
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

	t.Run("自定义镜像不可达时直接返回503且绝不静默回退", func(t *testing.T) {
		setCurrentUpdateInfoForTest(nil)
		brokenMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer brokenMirror.Close()

		github.UpdateNetworkConfig("", brokenMirror.URL)
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Host {
			case "api.github.com":
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(releaseWithoutChecksums)), Request: req}, nil
			case "github.com", "gh.llkk.cc":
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

		var body httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusServiceUnavailable || body.ErrorCode != "UPDATE_SOURCE_UNAVAILABLE" {
			t.Fatalf("响应 = %d %s, err=%v", rec.Code, rec.Body, err)
		}
		if !strings.Contains(body.Message, "自定义 GitHub 镜像") {
			t.Fatalf("期望提示检查自定义镜像设置，实际：%q", body.Message)
		}
		if getCurrentUpdateInfoSnapshot() != nil {
			t.Fatal("下载通道不可用时不应创建更新任务")
		}
	})

	t.Run("仅支持下载的自定义镜像与直连API分离探测并在缺校验文件时拒绝", func(t *testing.T) {
		setCurrentUpdateInfoForTest(nil)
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
			if req.URL.Host == "github.com" || req.URL.Host == "gh.llkk.cc" {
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
		if getCurrentUpdateInfoSnapshot() != nil {
			t.Fatal("镜像预检缺少 checksums.txt 时不应启动更新任务")
		}
	})
}
