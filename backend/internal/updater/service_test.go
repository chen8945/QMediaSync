package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/updater/github"
	"qmediasync/internal/validation"
)

type memoryReleaseCache struct {
	mu    sync.Mutex
	items map[string][]byte
}

func newMemoryReleaseCache() *memoryReleaseCache {
	return &memoryReleaseCache{items: make(map[string][]byte)}
}

func (c *memoryReleaseCache) Get(key string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	val, ok := c.items[key]
	if !ok {
		return nil
	}
	cp := make([]byte, len(val))
	copy(cp, val)
	return cp
}

func (c *memoryReleaseCache) Set(key string, value []byte, _ int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]byte, len(value))
	copy(cp, value)
	c.items[key] = cp
	return nil
}

const (
	testOfficialArchiveURL     = "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/QMediaSync_linux_x86_64.tar.gz"
	testOfficialChecksumURL    = "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt"
	testOfficialChecksumSigURL = "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt.sig"
)

func silenceUpdaterLogger(t *testing.T) {
	t.Helper()
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
}

func useTestReleaseSigningKey(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	oldKey := ReleaseSigningPublicKeyHex
	_, priv, pubHex := generateTestEd25519Keypair(t)
	ReleaseSigningPublicKeyHex = pubHex
	t.Cleanup(func() { ReleaseSigningPublicKeyHex = oldKey })
	return priv, pubHex
}

func TestServiceGetLastReleasesFilteringAndCache(t *testing.T) {
	silenceUpdaterLogger(t)

	cache := newMemoryReleaseCache()
	var listCalls atomic.Int32
	published := time.Date(2026, 6, 15, 10, 20, 30, 0, time.UTC)

	svc := NewService(ServiceOptions{
		CurrentVersion: func() string { return "v1.9.0" },
		Cache:          cache,
		ListStableReleases: func(ctx context.Context, limit int) ([]ReleaseInfo, error) {
			listCalls.Add(1)
			return []ReleaseInfo{
				{
					Version:      "v2.0.0",
					ReleaseNotes: "latest notes",
					PublishedAt:  published,
					PageURL:      "https://github.com/chen8945/QMediaSync/releases/tag/v2.0.0",
				},
				{
					Version:      "v1.9.0",
					ReleaseNotes: "current notes",
					PublishedAt:  published.Add(-24 * time.Hour),
					PageURL:      "https://github.com/chen8945/QMediaSync/releases/tag/v1.9.0",
				},
			}, nil
		},
	})

	// 非法渠道必须返回字段校验错误。
	for _, bad := range []string{"gitee", "gitlab"} {
		_, err := svc.GetLastReleases(t.Context(), bad, false)
		if fieldErr, ok := errors.AsType[validation.Error](err); !ok || fieldErr.Field != "channel" {
			t.Fatalf("GetLastReleases(%q) err = %v，期望 channel 字段校验错误", bad, err)
		}
	}

	// 空渠道默认按 github 处理并写入缓存。
	list, err := svc.GetLastReleases(t.Context(), "", false)
	if err != nil {
		t.Fatalf("首次查询版本列表失败：%v", err)
	}
	if len(list) != 2 || !list[0].Latest || list[0].Current || list[1].Latest || !list[1].Current {
		t.Fatalf("版本标记不符合预期：%+v", list)
	}
	if list[0].PublishedAt != published.UTC().UnixMilli() || list[0].Date != "2026-06-15 10:20:30" {
		t.Fatalf("发布时间字段不符合预期：%+v", list[0])
	}
	if listCalls.Load() != 1 {
		t.Fatalf("上游查询次数 = %d，期望 1", listCalls.Load())
	}

	// 非强制刷新应命中缓存且不重复查询上游。
	cached, err := svc.GetLastReleases(t.Context(), "github", false)
	if err != nil {
		t.Fatalf("缓存命中查询失败：%v", err)
	}
	if len(cached) != 2 || listCalls.Load() != 1 {
		t.Fatalf("期望命中缓存（calls=%d）：%+v", listCalls.Load(), cached)
	}

	// 旧缓存缺少 published_at 时应根据 date 自动回填。
	_ = cache.Set(ReleaseCacheKey, []byte(`[{"version":"v1.8.0","date":"2026-05-01 08:00:00","note":"old","url":"https://example.invalid"}]`), 3600)
	backfilled, err := svc.GetLastReleases(t.Context(), "github", false)
	if err != nil {
		t.Fatalf("旧缓存回填失败：%v", err)
	}
	wantMilli := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC).UTC().UnixMilli()
	if len(backfilled) != 1 || backfilled[0].PublishedAt != wantMilli {
		t.Fatalf("回填 published_at 失败：%+v", backfilled)
	}

	// force=true 必须绕过缓存重新查询。
	forced, err := svc.GetLastReleases(t.Context(), "github", true)
	if err != nil || len(forced) != 2 || listCalls.Load() != 2 {
		t.Fatalf("强制刷新失败：len=%d calls=%d err=%v", len(forced), listCalls.Load(), err)
	}

	// 上游失败返回结构化 OperationError 且保留底层原因。
	upstreamErr := errors.New("upstream 502")
	failSvc := NewService(ServiceOptions{
		Cache: newMemoryReleaseCache(),
		ListStableReleases: func(ctx context.Context, limit int) ([]ReleaseInfo, error) {
			return nil, upstreamErr
		},
	})
	_, err = failSvc.GetLastReleases(t.Context(), "github", true)
	opErr, ok := errors.AsType[*OperationError](err)
	if !ok || opErr.Code != ErrCodeReleaseLookupFail || !errors.Is(err, ErrReleaseLookupFailed) || !errors.Is(err, upstreamErr) {
		t.Fatalf("上游错误包装不符合契约：%v", err)
	}
}

func TestServiceProgressTransitionsAndSystemdCompletion(t *testing.T) {
	silenceUpdaterLogger(t)
	useTestReleaseSigningKey(t)

	configDir := t.TempDir()
	rootDir := t.TempDir()

	var (
		phasesMu      sync.Mutex
		phases        []UpdatePhase
		restartCalled atomic.Bool
		archiveSeen   string
	)

	svc := NewService(ServiceOptions{
		ConfigDir:        func() string { return configDir },
		RootDir:          func() string { return rootDir },
		DetectPlatform:   func() PlatformMode { return PlatformSystemd },
		IsDirWritable:    func(string) bool { return true },
		RunsInstalledBin: func(string) bool { return true },
		ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
			return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
				Version:        versionTag,
				DownloadURL:    testOfficialArchiveURL,
				ChecksumURL:    testOfficialChecksumURL,
				ChecksumSigURL: testOfficialChecksumSigURL,
			}, nil
		},
		GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
			return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
		},
		DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
			if err := os.WriteFile(fileName, []byte("archive-bytes"), 0o600); err != nil {
				return err
			}
			callback(50, 100)
			callback(100, 100)
			return nil
		},
		VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
			if checksumURL != testOfficialChecksumURL || checksumSigURL != testOfficialChecksumSigURL {
				return fmt.Errorf("unexpected verify URLs: checksum=%q sig=%q", checksumURL, checksumSigURL)
			}
			return nil
		},
		InstallSystemd: func(archivePath, dstRoot string) error {
			archiveSeen = archivePath
			if dstRoot != rootDir {
				return fmt.Errorf("unexpected rootDir %q", dstRoot)
			}
			return nil
		},
		StopForRestart: func() {
			restartCalled.Store(true)
		},
		OnPhaseChange: func(phase UpdatePhase, progress UpdateProgress) {
			phasesMu.Lock()
			phases = append(phases, phase)
			phasesMu.Unlock()
			// 对外 JSON status 必须始终处于前端契约集合内。
			if !slices.Contains([]string{"idle", "downloading", "install", "completed", "failed", "cancelled"}, progress.Status) {
				t.Errorf("非法对外状态：%q（phase=%s）", progress.Status, phase)
			}
		},
	})

	// 初始状态为空闲。
	if idle := svc.Progress(); idle.Status != string(StatusIdle) || idle.Phase != PhaseIdle || svc.Snapshot() != nil {
		t.Fatalf("初始进度 = %+v snapshot=%+v", idle, svc.Snapshot())
	}

	initialSnap, err := svc.StartUpdate(t.Context(), "v2.0.0", "github")
	if err != nil {
		t.Fatalf("StartUpdate 失败：%v", err)
	}
	if initialSnap.Status != string(StatusDownloading) || initialSnap.Version != "v2.0.0" {
		t.Fatalf("启动返回快照 = %+v", initialSnap)
	}

	svc.Wait()

	phasesMu.Lock()
	gotPhases := slices.Clone(phases)
	phasesMu.Unlock()
	wantPhases := []UpdatePhase{PhaseDownloading, PhaseVerifying, PhaseInstalling, PhaseCompleted}
	if !slices.Equal(gotPhases, wantPhases) {
		t.Fatalf("状态流转 = %v，期望 %v", gotPhases, wantPhases)
	}

	final := svc.Progress()
	if final.Status != string(StatusCompleted) || final.Phase != PhaseCompleted || final.Progress != 100 || final.Downloaded != 100 {
		t.Fatalf("终态快照 = %+v", final)
	}
	if !restartCalled.Load() {
		t.Fatal("systemd 安装完成后必须调用 StopForRestart")
	}
	if archiveSeen == "" {
		t.Fatal("未执行 InstallSystemd")
	}
	if _, err := os.Stat(archiveSeen); !os.IsNotExist(err) {
		t.Fatalf("安装完成后临时更新包未清理：%s (err=%v)", archiveSeen, err)
	}
	// JSON 序列化不能包含未导出的内部 phase 字段。
	encoded, err := json.Marshal(final)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "phase") || strings.Contains(string(encoded), "verifying") {
		t.Fatalf("对外 JSON 不应泄露内部 phase：%s", encoded)
	}
}

func TestServiceConcurrentStartRejection(t *testing.T) {
	silenceUpdaterLogger(t)
	useTestReleaseSigningKey(t)

	configDir := t.TempDir()
	rootDir := t.TempDir()
	downloadEntered := make(chan struct{})
	releaseDownload := make(chan struct{})
	var enterOnce sync.Once

	svc := NewService(ServiceOptions{
		ConfigDir:      func() string { return configDir },
		RootDir:        func() string { return rootDir },
		DetectPlatform: func() PlatformMode { return PlatformDocker },
		ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
			return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
				Version:        versionTag,
				ChecksumSigURL: testOfficialChecksumSigURL,
			}, nil
		},
		GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
			return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
		},
		DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
			enterOnce.Do(func() { close(downloadEntered) })
			<-releaseDownload
			return os.WriteFile(fileName, []byte("ok"), 0o600)
		},
		VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
			return nil
		},
		InstallDocker: func(archivePath, rootDir string) error {
			CleanupUpdatePath(archivePath)
			return nil
		},
	})

	const workers = 16
	var (
		wg        sync.WaitGroup
		succeeded atomic.Int32
		conflicts atomic.Int32
	)
	startBarrier := make(chan struct{})
	for range workers {
		wg.Go(func() {
			<-startBarrier
			_, err := svc.StartUpdate(t.Context(), "v2.0.0", "github")
			if err == nil {
				succeeded.Add(1)
				return
			}
			opErr, ok := errors.AsType[*OperationError](err)
			if !ok || !errors.Is(err, ErrUpdateInProgress) || opErr.Code != ErrCodeInProgress || opErr.HTTPStatus != http.StatusConflict {
				t.Errorf("并发拒绝错误不符合预期：%v", err)
				return
			}
			conflicts.Add(1)
		})
	}
	close(startBarrier)
	wg.Wait()

	if succeeded.Load() != 1 || conflicts.Load() != workers-1 {
		t.Fatalf("单飞并发启动结果：succeeded=%d conflicts=%d，期望 1/%d", succeeded.Load(), conflicts.Load(), workers-1)
	}

	<-downloadEntered
	close(releaseDownload)
	svc.Wait()
}

func TestServiceCancelMidDownloadAndMidVerifyAndInstallExclusion(t *testing.T) {
	silenceUpdaterLogger(t)
	useTestReleaseSigningKey(t)

	t.Run("下载中途取消清理部分文件并在退出后释放槽位", func(t *testing.T) {
		configDir := t.TempDir()
		rootDir := t.TempDir()
		downloadStarted := make(chan string, 1)
		allowExit := make(chan struct{})

		svc := NewService(ServiceOptions{
			ConfigDir:      func() string { return configDir },
			RootDir:        func() string { return rootDir },
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
					Version:        versionTag,
					ChecksumSigURL: testOfficialChecksumSigURL,
				}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
			DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
				if err := os.WriteFile(fileName, []byte("partial-data"), 0o600); err != nil {
					return err
				}
				callback(12, 100)
				downloadStarted <- fileName
				<-ctx.Done()
				<-allowExit
				return ctx.Err()
			},
		})

		// 未启动时取消返回 UPDATE_NOT_RUNNING。
		if _, err := svc.CancelUpdate(); !errors.Is(err, ErrUpdateNotRunning) {
			t.Fatalf("空闲时取消期望 ErrUpdateNotRunning，实际：%v", err)
		}

		if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
			t.Fatalf("StartUpdate 失败：%v", err)
		}
		partialPath := <-downloadStarted

		cancelledSnap, err := svc.CancelUpdate()
		if err != nil {
			t.Fatalf("CancelUpdate 失败：%v", err)
		}
		if cancelledSnap.Status != string(StatusCancelled) || cancelledSnap.Phase != PhaseCancelled || cancelledSnap.ErrorMessage != CancelledMessage {
			t.Fatalf("取消快照 = %+v", cancelledSnap)
		}

		// 协程尚未退出前必须继续占用单飞槽位。
		if !svc.IsRunning() {
			t.Fatal("已取消但后台协程未退出时 IsRunning 必须为 true")
		}
		if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); !errors.Is(err, ErrUpdateInProgress) {
			t.Fatalf("后台未退出前重入更新期望 ErrUpdateInProgress，实际：%v", err)
		}

		close(allowExit)
		svc.Wait()

		if svc.IsRunning() {
			t.Fatal("取消协程退出后 IsRunning 应为 false")
		}
		if snap := svc.Progress(); snap.Status != string(StatusCancelled) || snap.Phase != PhaseCancelled {
			t.Fatalf("取消完成后状态不应被覆盖为 failed：%+v", snap)
		}
		if _, err := os.Stat(partialPath); !os.IsNotExist(err) {
			t.Fatalf("取消后残留部分更新包未删除：%s (err=%v)", partialPath, err)
		}
		// 取消结束后再次取消应返回 UPDATE_NOT_RUNNING。
		if _, err := svc.CancelUpdate(); !errors.Is(err, ErrUpdateNotRunning) {
			t.Fatalf("取消结束后再次取消期望 ErrUpdateNotRunning，实际：%v", err)
		}
	})

	t.Run("校验中途取消清理下载包且进入安装后拒绝取消", func(t *testing.T) {
		configDir := t.TempDir()
		rootDir := t.TempDir()
		verifyEntered := make(chan string, 1)

		svc := NewService(ServiceOptions{
			ConfigDir:      func() string { return configDir },
			RootDir:        func() string { return rootDir },
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
					Version:        versionTag,
					ChecksumSigURL: testOfficialChecksumSigURL,
				}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
			DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
				return os.WriteFile(fileName, []byte("complete-archive"), 0o600)
			},
			VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
				verifyEntered <- packagePath
				<-ctx.Done()
				return ctx.Err()
			},
		})

		if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
			t.Fatalf("StartUpdate 失败：%v", err)
		}
		downloadedPath := <-verifyEntered

		if snap := svc.Progress(); snap.Status != string(StatusDownloading) || snap.Phase != PhaseVerifying {
			t.Fatalf("校验阶段快照 = %+v，期望 status=downloading phase=verifying", snap)
		}
		if _, err := svc.CancelUpdate(); err != nil {
			t.Fatalf("校验阶段取消失败：%v", err)
		}
		svc.Wait()

		if _, err := os.Stat(downloadedPath); !os.IsNotExist(err) {
			t.Fatalf("校验阶段取消后更新包未删除：%s (err=%v)", downloadedPath, err)
		}
		if snap := svc.Progress(); snap.Status != string(StatusCancelled) {
			t.Fatalf("校验阶段取消后状态 = %+v，期望 cancelled", snap)
		}
	})

	t.Run("进入安装阶段后拒绝取消", func(t *testing.T) {
		configDir := t.TempDir()
		rootDir := t.TempDir()
		installEntered := make(chan struct{})
		releaseInstall := make(chan struct{})

		svc := NewService(ServiceOptions{
			ConfigDir:      func() string { return configDir },
			RootDir:        func() string { return rootDir },
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
					Version:        versionTag,
					ChecksumSigURL: testOfficialChecksumSigURL,
				}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
			DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
				return os.WriteFile(fileName, []byte("archive"), 0o600)
			},
			VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
				return nil
			},
			InstallDocker: func(archivePath, rootDir string) error {
				close(installEntered)
				<-releaseInstall
				CleanupUpdatePath(archivePath)
				return nil
			},
		})

		if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
			t.Fatalf("StartUpdate 失败：%v", err)
		}
		<-installEntered

		_, err := svc.CancelUpdate()
		opErr, ok := errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrUpdateCannotCancel) || opErr.Code != ErrCodeCannotCancel || opErr.HTTPStatus != http.StatusConflict {
			t.Fatalf("安装中取消错误 = %v，期望 409 UPDATE_CANNOT_CANCEL", err)
		}

		close(releaseInstall)
		svc.Wait()
	})
}

func TestServiceVerificationFailureCleansUpArchiveAndSanitizesError(t *testing.T) {
	silenceUpdaterLogger(t)
	oldKey := ReleaseSigningPublicKeyHex
	t.Cleanup(func() { ReleaseSigningPublicKeyHex = oldKey })

	_, priv, pubHex := generateTestEd25519Keypair(t)
	ReleaseSigningPublicKeyHex = pubHex

	archivePayload := []byte("corrupted-or-tampered-release")
	validPayload := []byte("real-official-release")
	validSum := sha256.Sum256(validPayload)
	archiveName := "QMediaSync_linux_x86_64.tar.gz"
	checksumsBody := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(validSum[:]), archiveName))
	validSig := ed25519.Sign(priv, checksumsBody)

	for _, tc := range []struct {
		name           string
		serveChecksums []byte
		serveSig       []byte
		wantCausePart  string
	}{
		{
			name:           "SHA256不匹配时删除更新包并隐藏内部路径",
			serveChecksums: checksumsBody,
			serveSig:       validSig,
			wantCausePart:  "sha256 不匹配",
		},
		{
			name:           "Ed25519签名篡改时删除更新包并隐藏内部错误",
			serveChecksums: []byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(archivePayload), archiveName)),
			serveSig:       validSig,
			wantCausePart:  "Ed25519 签名验证失败",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configDir := t.TempDir()
			rootDir := t.TempDir()
			var installCalled atomic.Bool

			client := &http.Client{
				Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.String() {
					case testOfficialArchiveURL:
						return &http.Response{
							StatusCode:    http.StatusOK,
							ContentLength: int64(len(archivePayload)),
							Header:        make(http.Header),
							Body:          io.NopCloser(strings.NewReader(string(archivePayload))),
							Request:       req,
						}, nil
					case testOfficialChecksumURL:
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader(string(tc.serveChecksums))),
							Request:    req,
						}, nil
					case testOfficialChecksumSigURL:
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader(string(tc.serveSig))),
							Request:    req,
						}, nil
					default:
						return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
					}
				}),
			}

			svc := NewService(ServiceOptions{
				ConfigDir:      func() string { return configDir },
				RootDir:        func() string { return rootDir },
				DetectPlatform: func() PlatformMode { return PlatformDocker },
				ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
					return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
						Version:        versionTag,
						DownloadURL:    testOfficialArchiveURL,
						ChecksumURL:    testOfficialChecksumURL,
						ChecksumSigURL: testOfficialChecksumSigURL,
					}, nil
				},
				GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
					return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: client}, nil
				},
				InstallDocker: func(archivePath, rootDir string) error {
					installCalled.Store(true)
					return nil
				},
			})

			if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
				t.Fatalf("StartUpdate 失败：%v", err)
			}
			svc.Wait()

			if installCalled.Load() {
				t.Fatal("校验失败的更新包绝不能进入安装阶段")
			}
			expectedArchive := filepath.Join(configDir, "tmp", archiveName)
			if _, err := os.Stat(expectedArchive); !os.IsNotExist(err) {
				t.Fatalf("校验失败后临时更新包未清理：%s (err=%v)", expectedArchive, err)
			}
			snap := svc.Progress()
			if snap.Status != string(StatusFailed) || snap.Phase != PhaseFailed {
				t.Fatalf("校验失败后状态 = %+v，期望 failed", snap)
			}
			if snap.ErrorMessage != PublicFailureMessage {
				t.Fatalf("对外错误文案未脱敏：%q，期望 %q", snap.ErrorMessage, PublicFailureMessage)
			}
			if !strings.Contains(svc.InternalError(), tc.wantCausePart) {
				t.Fatalf("内部诊断错误 = %q，期望包含 %q", svc.InternalError(), tc.wantCausePart)
			}
			if svc.IsRunning() {
				t.Fatal("失败终态后 IsRunning 应为 false，允许重试")
			}
		})
	}
}

func TestServiceHandoffStateWindowsAndDocker(t *testing.T) {
	silenceUpdaterLogger(t)
	useTestReleaseSigningKey(t)

	for _, platform := range []PlatformMode{PlatformWindows, PlatformDocker} {
		t.Run(string(platform), func(t *testing.T) {
			configDir := t.TempDir()
			rootDir := t.TempDir()
			var triggered atomic.Bool

			svc := NewService(ServiceOptions{
				ConfigDir:      func() string { return configDir },
				RootDir:        func() string { return rootDir },
				DetectPlatform: func() PlatformMode { return platform },
				ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
					return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
						Version:        versionTag,
						ChecksumSigURL: testOfficialChecksumSigURL,
					}, nil
				},
				GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
					return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
				},
				DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
					callback(100, 100)
					return os.WriteFile(fileName, []byte("pkg"), 0o600)
				},
				VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
					return nil
				},
				InstallWindows: func(archivePath, cfg string) error {
					CleanupUpdatePath(archivePath)
					return nil
				},
				TriggerWindows: func(cfg string) error {
					triggered.Store(true)
					return nil
				},
				InstallDocker: func(archivePath, dst string) error {
					CleanupUpdatePath(archivePath)
					return nil
				},
			})

			if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
				t.Fatalf("StartUpdate 失败：%v", err)
			}
			svc.Wait()

			if platform == PlatformWindows && !triggered.Load() {
				t.Fatal("Windows 交付后必须触发独立更新进程")
			}
			snap := svc.Progress()
			if snap.Status != string(StatusInstall) || snap.Phase != PhaseHandedOff || snap.Progress != 100 {
				t.Fatalf("交付状态 = %+v，期望 status=install phase=handed_off progress=100", snap)
			}
			if !svc.IsRunning() {
				t.Fatal("交付后在等待重启期间 IsRunning 必须保持 true")
			}
			if _, err := svc.StartUpdate(t.Context(), "v2.0.1", "github"); !errors.Is(err, ErrUpdateInProgress) {
				t.Fatalf("交付后重复启动更新期望 ErrUpdateInProgress，实际：%v", err)
			}
			if _, err := svc.CancelUpdate(); !errors.Is(err, ErrUpdateCannotCancel) {
				t.Fatalf("交付后取消更新期望 ErrUpdateCannotCancel，实际：%v", err)
			}
		})
	}

	t.Run("Windows交付触发进程失败后转入failed并允许重试", func(t *testing.T) {
		configDir := t.TempDir()
		svc := NewService(ServiceOptions{
			ConfigDir:      func() string { return configDir },
			DetectPlatform: func() PlatformMode { return PlatformWindows },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
					Version:        versionTag,
					ChecksumSigURL: testOfficialChecksumSigURL,
				}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
			DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
				return os.WriteFile(fileName, []byte("pkg"), 0o600)
			},
			VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
				return nil
			},
			InstallWindows: func(archivePath, cfg string) error {
				CleanupUpdatePath(archivePath)
				return nil
			},
			TriggerWindows: func(cfg string) error {
				return errors.New("启动更新进程失败")
			},
		})

		if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
			t.Fatalf("StartUpdate 失败：%v", err)
		}
		svc.Wait()

		if snap := svc.Progress(); snap.Status != string(StatusFailed) || snap.ErrorMessage != PublicFailureMessage || svc.IsRunning() {
			t.Fatalf("Windows 触发失败后状态不符合预期：%+v running=%v", snap, svc.IsRunning())
		}
	})
}

func TestServicePreflightPlatformAndSecurityGuards(t *testing.T) {
	silenceUpdaterLogger(t)
	oldKey := ReleaseSigningPublicKeyHex
	t.Cleanup(func() { ReleaseSigningPublicKeyHex = oldKey })

	t.Run("不支持的运行方式", func(t *testing.T) {
		svc := NewService(ServiceOptions{
			DetectPlatform: func() PlatformMode { return PlatformUnsupported },
		})
		_, err := svc.StartUpdate(t.Context(), "v2.0.0", "github")
		opErr, ok := errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrUnsupportedRuntime) || opErr.Code != ErrCodeUnsupported || opErr.HTTPStatus != http.StatusServiceUnavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("systemd目录不可写与程序路径不匹配", func(t *testing.T) {
		unwritable := NewService(ServiceOptions{
			RootDir:          func() string { return t.TempDir() },
			DetectPlatform:   func() PlatformMode { return PlatformSystemd },
			IsDirWritable:    func(string) bool { return false },
			RunsInstalledBin: func(string) bool { return true },
		})
		_, err := unwritable.StartUpdate(t.Context(), "v2.0.0", "github")
		opErr, ok := errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrInstallDirUnwritable) || opErr.Code != ErrCodeInstallDirUnwrite || opErr.HTTPStatus != http.StatusInternalServerError {
			t.Fatalf("目录不可写错误 = %v", err)
		}

		wrongBin := NewService(ServiceOptions{
			RootDir:          func() string { return t.TempDir() },
			DetectPlatform:   func() PlatformMode { return PlatformSystemd },
			IsDirWritable:    func(string) bool { return true },
			RunsInstalledBin: func(string) bool { return false },
		})
		_, err = wrongBin.StartUpdate(t.Context(), "v2.0.0", "github")
		if !errors.Is(err, ErrUnsupportedRuntime) {
			t.Fatalf("非安装目录运行错误 = %v", err)
		}
	})

	t.Run("统一预检顺序：公钥优先于校验文件优先于签名文件在下载前拒绝", func(t *testing.T) {
		// 1. 无公钥即使同时缺校验和与签名，也先返 UPDATE_SIGNING_KEY_MISSING。
		ReleaseSigningPublicKeyHex = ""
		noKey := NewService(ServiceOptions{
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, "", &ReleaseInfo{Version: versionTag}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeGitHubProxy, Client: &http.Client{}}, nil
			},
		})
		_, err := noKey.StartUpdate(t.Context(), "v2.0.0", "github")
		opErr, ok := errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrSigningKeyMissing) || opErr.Code != ErrCodeSigningKeyMissing || opErr.HTTPStatus != http.StatusBadRequest {
			t.Fatalf("无公钥错误 = %v，期望 400 %s", err, ErrCodeSigningKeyMissing)
		}

		// 2. 有公钥但缺校验文件时返 UPDATE_CHECKSUM_MISSING。
		_, _, pubHex := generateTestEd25519Keypair(t)
		ReleaseSigningPublicKeyHex = pubHex
		missingChecksum := NewService(ServiceOptions{
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, "", &ReleaseInfo{Version: versionTag}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
		})
		_, err = missingChecksum.StartUpdate(t.Context(), "v2.0.0", "github")
		opErr, ok = errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrChecksumMissing) || opErr.Code != ErrCodeChecksumMissing || opErr.HTTPStatus != http.StatusBadRequest {
			t.Fatalf("缺校验错误 = %v，期望 400 %s", err, ErrCodeChecksumMissing)
		}

		// 3. 有公钥与校验文件但缺签名文件时返 UPDATE_SIGNATURE_MISSING。
		missingSig := NewService(ServiceOptions{
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{Version: versionTag}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
		})
		_, err = missingSig.StartUpdate(t.Context(), "v2.0.0", "github")
		opErr, ok = errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrSignatureMissing) || opErr.Code != ErrCodeSignatureMissing || opErr.HTTPStatus != http.StatusBadRequest {
			t.Fatalf("缺签名错误 = %v，期望 400 %s", err, ErrCodeSignatureMissing)
		}
	})

	t.Run("目标版本不存在返回400且下载通道失败按配置区分文案", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = ""
		missingTarget := NewService(ServiceOptions{
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return "", "", nil, fmt.Errorf("未找到版本：%w", ErrReleaseUnavailable)
			},
		})
		_, err := missingTarget.StartUpdate(t.Context(), "v9.9.9", "github")
		opErr, ok := errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrReleaseUnavailable) || opErr.Code != ErrCodeTargetUnavailable || opErr.HTTPStatus != http.StatusBadRequest {
			t.Fatalf("缺版本错误 = %v", err)
		}

		github.UpdateNetworkConfig("", "https://mirror.example.com")
		t.Cleanup(func() { github.UpdateNetworkConfig("", "") })
		mirrorDown := NewService(ServiceOptions{
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{Version: versionTag}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return nil, errors.New("502 bad gateway")
			},
		})
		_, err = mirrorDown.StartUpdate(t.Context(), "v2.0.0", "github")
		opErr, ok = errors.AsType[*OperationError](err)
		if !ok || !errors.Is(err, ErrSourceUnavailable) || opErr.Code != ErrCodeSourceUnavailable || !strings.Contains(opErr.Message, "自定义 GitHub 镜像") {
			t.Fatalf("自定义镜像不可达错误 = %v", err)
		}
	})
}

func TestServiceBaseContextCancelsDownloadOnShutdown(t *testing.T) {
	silenceUpdaterLogger(t)
	useTestReleaseSigningKey(t)

	configDir := t.TempDir()
	appCtx, stopApp := context.WithCancel(t.Context())
	downloadStarted := make(chan string, 1)

	svc := NewService(ServiceOptions{
		ConfigDir:      func() string { return configDir },
		DetectPlatform: func() PlatformMode { return PlatformDocker },
		ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
			return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
				Version:        versionTag,
				ChecksumSigURL: testOfficialChecksumSigURL,
			}, nil
		},
		GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
			return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
		},
		DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
			if err := os.WriteFile(fileName, []byte("partial"), 0o600); err != nil {
				return err
			}
			downloadStarted <- fileName
			<-ctx.Done()
			return ctx.Err()
		},
	})
	svc.SetBaseContext(appCtx)

	if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
		t.Fatalf("StartUpdate 失败：%v", err)
	}
	partial := <-downloadStarted
	stopApp()
	svc.Wait()

	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Fatalf("停机取消下载后未清理临时包：%s (err=%v)", partial, err)
	}
}

func TestTriggerWindowsUpdate(t *testing.T) {
	oldStart, oldStop, oldExe := startUpdateProcess, stopAppForRestart, executablePath
	t.Cleanup(func() {
		startUpdateProcess = oldStart
		stopAppForRestart = oldStop
		executablePath = oldExe
	})

	cfgDir := t.TempDir()
	executablePath = func() (string, error) { return filepath.Join(cfgDir, "QMediaSync.exe"), nil }

	// 缺少 update 目录应报错。
	if err := TriggerWindowsUpdate(cfgDir); err == nil {
		t.Fatal("缺少 update 目录时应返回错误")
	}

	if err := os.Mkdir(filepath.Join(cfgDir, "update"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 子进程启动失败应报错且不触发停机。
	var stopped atomic.Bool
	stopAppForRestart = func() { stopped.Store(true) }
	startUpdateProcess = func(string, string) bool { return false }
	if err := TriggerWindowsUpdate(cfgDir); err == nil {
		t.Fatal("子进程启动失败时应返回错误")
	}
	if stopped.Load() {
		t.Fatal("子进程启动失败时不应调用 StopAppForRestart")
	}

	// 启动成功应调用 StopAppForRestart。
	var gotExe, gotDir string
	startUpdateProcess = func(exe, dir string) bool {
		gotExe, gotDir = exe, dir
		return true
	}
	if err := TriggerWindowsUpdate(cfgDir); err != nil {
		t.Fatalf("TriggerWindowsUpdate 失败：%v", err)
	}
	if gotExe != filepath.Join(cfgDir, "QMediaSync.exe") || gotDir != filepath.Join(cfgDir, "update") || !stopped.Load() {
		t.Fatalf("交付参数或停机标记不符：exe=%q dir=%q stopped=%v", gotExe, gotDir, stopped.Load())
	}
}

// 避免 httptest 未被引用告警的验证用例：验证 Service 与 httptest 下载服务器配合工作。
func TestServiceDownloadsFromHTTPServerWithProgress(t *testing.T) {
	silenceUpdaterLogger(t)
	priv, _ := useTestReleaseSigningKey(t)

	payload := strings.Repeat("Q", 64*1024)
	sum := sha256.Sum256([]byte(payload))
	archiveName := "QMediaSync_linux_x86_64.tar.gz"
	checksums := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)
	sig := ed25519.Sign(priv, []byte(checksums))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/archive":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			_, _ = io.WriteString(w, payload)
		case "/checksums":
			_, _ = io.WriteString(w, checksums)
		case "/checksums.sig":
			_, _ = w.Write(sig)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rewriteClient := &http.Client{
		Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			switch req.URL.String() {
			case testOfficialArchiveURL:
				target := srv.URL + "/archive"
				u, _ := http.NewRequestWithContext(req.Context(), http.MethodGet, target, nil)
				cloned.URL = u.URL
				cloned.Host = u.Host
			case testOfficialChecksumURL:
				target := srv.URL + "/checksums"
				u, _ := http.NewRequestWithContext(req.Context(), http.MethodGet, target, nil)
				cloned.URL = u.URL
				cloned.Host = u.Host
			case testOfficialChecksumSigURL:
				target := srv.URL + "/checksums.sig"
				u, _ := http.NewRequestWithContext(req.Context(), http.MethodGet, target, nil)
				cloned.URL = u.URL
				cloned.Host = u.Host
			}
			return srv.Client().Transport.RoundTrip(cloned)
		}),
	}

	configDir := t.TempDir()
	rootDir := t.TempDir()
	var installedBytes int
	svc := NewService(ServiceOptions{
		ConfigDir:      func() string { return configDir },
		RootDir:        func() string { return rootDir },
		DetectPlatform: func() PlatformMode { return PlatformDocker },
		ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
			return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
				Version:        versionTag,
				ChecksumSigURL: testOfficialChecksumSigURL,
			}, nil
		},
		GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
			return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: rewriteClient}, nil
		},
		InstallDocker: func(archivePath, dst string) error {
			data, err := os.ReadFile(archivePath)
			if err != nil {
				return err
			}
			installedBytes = len(data)
			CleanupUpdatePath(archivePath)
			return nil
		},
	})

	if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
		t.Fatalf("StartUpdate 失败：%v", err)
	}
	svc.Wait()

	if installedBytes != len(payload) {
		t.Fatalf("安装读取字节数 = %d，期望 %d", installedBytes, len(payload))
	}
	if snap := svc.Progress(); snap.Status != string(StatusInstall) || snap.Phase != PhaseHandedOff || snap.Downloaded != int64(len(payload)) {
		t.Fatalf("完成交付快照 = %+v", snap)
	}
}

func TestServiceBaseContextCancellationAtPhaseBoundariesTransitionsToCancelled(t *testing.T) {
	silenceUpdaterLogger(t)
	useTestReleaseSigningKey(t)

	t.Run("下载完成瞬间取消baseCtx在进入校验前转为cancelled", func(t *testing.T) {
		configDir := t.TempDir()
		appCtx, cancelApp := context.WithCancel(t.Context())
		defer cancelApp()

		var (
			phasesMu      sync.Mutex
			phases        []UpdatePhase
			verifyCalled  atomic.Bool
			installCalled atomic.Bool
			archivePath   string
		)
		svc := NewService(ServiceOptions{
			ConfigDir:      func() string { return configDir },
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
					Version:        versionTag,
					ChecksumSigURL: testOfficialChecksumSigURL,
				}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
			DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
				archivePath = fileName
				if err := os.WriteFile(fileName, []byte("pkg"), 0o600); err != nil {
					return err
				}
				callback(100, 100)
				cancelApp()
				return nil
			},
			VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
				verifyCalled.Store(true)
				return nil
			},
			InstallDocker: func(archivePath, dst string) error {
				installCalled.Store(true)
				return nil
			},
			OnPhaseChange: func(phase UpdatePhase, progress UpdateProgress) {
				phasesMu.Lock()
				phases = append(phases, phase)
				phasesMu.Unlock()
			},
		})
		svc.SetBaseContext(appCtx)

		if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
			t.Fatalf("StartUpdate 失败：%v", err)
		}
		svc.Wait()

		if verifyCalled.Load() || installCalled.Load() {
			t.Fatalf("下载边界取消后不应进入校验或安装：verify=%v install=%v", verifyCalled.Load(), installCalled.Load())
		}
		snap := svc.Progress()
		if snap.Status != string(StatusCancelled) || snap.Phase != PhaseCancelled || snap.ErrorMessage != CancelledMessage {
			t.Fatalf("下载边界取消后快照 = %+v，期望 status=cancelled phase=cancelled", snap)
		}
		if svc.IsRunning() {
			t.Fatal("取消结束后 IsRunning 应为 false")
		}
		if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
			t.Fatalf("下载边界取消后临时包未清理：%s (err=%v)", archivePath, err)
		}
		phasesMu.Lock()
		gotPhases := slices.Clone(phases)
		phasesMu.Unlock()
		wantPhases := []UpdatePhase{PhaseDownloading, PhaseCancelled}
		if !slices.Equal(gotPhases, wantPhases) {
			t.Fatalf("状态流转 = %v，期望 %v", gotPhases, wantPhases)
		}
	})

	t.Run("校验完成瞬间取消baseCtx在进入安装前转为cancelled", func(t *testing.T) {
		configDir := t.TempDir()
		appCtx, cancelApp := context.WithCancel(t.Context())
		defer cancelApp()

		var (
			phasesMu      sync.Mutex
			phases        []UpdatePhase
			installCalled atomic.Bool
			archivePath   string
		)
		svc := NewService(ServiceOptions{
			ConfigDir:      func() string { return configDir },
			DetectPlatform: func() PlatformMode { return PlatformDocker },
			ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
				return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
					Version:        versionTag,
					ChecksumSigURL: testOfficialChecksumSigURL,
				}, nil
			},
			GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
				return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
			},
			DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
				archivePath = fileName
				if err := os.WriteFile(fileName, []byte("pkg"), 0o600); err != nil {
					return err
				}
				callback(100, 100)
				return nil
			},
			VerifyPackage: func(ctx context.Context, client *http.Client, checksumURL, checksumSigURL, packagePath, userAgent string) error {
				cancelApp()
				return nil
			},
			InstallDocker: func(archivePath, dst string) error {
				installCalled.Store(true)
				return nil
			},
			OnPhaseChange: func(phase UpdatePhase, progress UpdateProgress) {
				phasesMu.Lock()
				phases = append(phases, phase)
				phasesMu.Unlock()
			},
		})
		svc.SetBaseContext(appCtx)

		if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
			t.Fatalf("StartUpdate 失败：%v", err)
		}
		svc.Wait()

		if installCalled.Load() {
			t.Fatal("校验边界取消后不应进入安装")
		}
		snap := svc.Progress()
		if snap.Status != string(StatusCancelled) || snap.Phase != PhaseCancelled || snap.ErrorMessage != CancelledMessage {
			t.Fatalf("校验边界取消后快照 = %+v，期望 status=cancelled phase=cancelled", snap)
		}
		if svc.IsRunning() {
			t.Fatal("取消结束后 IsRunning 应为 false")
		}
		if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
			t.Fatalf("校验边界取消后临时包未清理：%s (err=%v)", archivePath, err)
		}
		phasesMu.Lock()
		gotPhases := slices.Clone(phases)
		phasesMu.Unlock()
		wantPhases := []UpdatePhase{PhaseDownloading, PhaseVerifying, PhaseCancelled}
		if !slices.Equal(gotPhases, wantPhases) {
			t.Fatalf("状态流转 = %v，期望 %v", gotPhases, wantPhases)
		}
	})
}

func TestServiceFailUpdateRedactsErrorLogWhilePreservingInternalError(t *testing.T) {
	oldLogger, oldLevel := helpers.AppLogger, helpers.ConfiguredLogLevel()
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})
	useTestReleaseSigningKey(t)

	secret := "updater-fixture-secret-token"
	rawErr := fmt.Errorf("download failed: access_token=%s", secret)
	svc := NewService(ServiceOptions{
		ConfigDir:      func() string { return t.TempDir() },
		DetectPlatform: func() PlatformMode { return PlatformDocker },
		ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
			return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
				Version:        versionTag,
				ChecksumSigURL: testOfficialChecksumSigURL,
			}, nil
		},
		GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
			return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
		},
		DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
			return helpers.WithLogSecrets(rawErr, secret)
		},
	})

	if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
		t.Fatalf("StartUpdate 失败：%v", err)
	}
	svc.Wait()

	if got := logBuf.String(); strings.Contains(got, secret) || !strings.Contains(got, "更新任务失败") {
		t.Fatalf("失败日志未脱敏或缺少上下文：%s", got)
	}
	if got := svc.InternalError(); got != rawErr.Error() {
		t.Fatalf("InternalError = %q，期望保留原始错误 %q", got, rawErr.Error())
	}
}

func TestServiceMandatorySignatureEnforcementAllChannels(t *testing.T) {
	oldKey := ReleaseSigningPublicKeyHex
	oldLogger := helpers.AppLogger
	t.Cleanup(func() {
		ReleaseSigningPublicKeyHex = oldKey
		helpers.AppLogger = oldLogger
	})

	archiveName := "QMediaSync_linux_x86_64.tar.gz"
	archivePayload := []byte("signed-release-archive")
	sum := sha256.Sum256(archivePayload)
	checksumsBody := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName))
	_, priv, pubHex := generateTestEd25519Keypair(t)
	sigBody := ed25519.Sign(priv, checksumsBody)

	newMockReleaseClient := func() *http.Client {
		return &http.Client{
			Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case testOfficialArchiveURL:
					return &http.Response{
						StatusCode:    http.StatusOK,
						ContentLength: int64(len(archivePayload)),
						Header:        make(http.Header),
						Body:          io.NopCloser(bytes.NewReader(archivePayload)),
						Request:       req,
					}, nil
				case testOfficialChecksumURL:
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(bytes.NewReader(checksumsBody)),
						Request:    req,
					}, nil
				case testOfficialChecksumSigURL:
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(bytes.NewReader(sigBody)),
						Request:    req,
					}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				}
			}),
		}
	}

	channels := []struct {
		name           string
		connType       github.ConnectionType
		isCustomMirror bool
	}{
		{name: "直连", connType: github.ConnectionTypeDirect},
		{name: "出站代理", connType: github.ConnectionTypeProxy},
		{name: "内置加速节点", connType: github.ConnectionTypeGitHubProxy, isCustomMirror: false},
		{name: "自定义镜像", connType: github.ConnectionTypeGitHubProxy, isCustomMirror: true},
	}

	t.Run("全通道无嵌入公钥均在下载前拒绝", func(t *testing.T) {
		helpers.AppLogger = nil
		for _, ch := range channels {
			for _, emptyKey := range []string{"", "   \t"} {
				t.Run(ch.name+"/"+fmt.Sprintf("len=%d", len(emptyKey)), func(t *testing.T) {
					ReleaseSigningPublicKeyHex = emptyKey
					var downloadCalled atomic.Bool
					svc := NewService(ServiceOptions{
						ConfigDir:      func() string { return t.TempDir() },
						DetectPlatform: func() PlatformMode { return PlatformDocker },
						ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
							return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
								Version:        versionTag,
								DownloadURL:    testOfficialArchiveURL,
								ChecksumURL:    testOfficialChecksumURL,
								ChecksumSigURL: testOfficialChecksumSigURL,
							}, nil
						},
						GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
							return &github.GitHubAccess{
								Type:           ch.connType,
								IsCustomMirror: ch.isCustomMirror,
								Client:         &http.Client{},
							}, nil
						},
						DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
							downloadCalled.Store(true)
							return nil
						},
					})

					_, err := svc.StartUpdate(t.Context(), "v2.0.0", "github")
					opErr, ok := errors.AsType[*OperationError](err)
					if !ok || !errors.Is(err, ErrSigningKeyMissing) || opErr.Code != ErrCodeSigningKeyMissing || opErr.HTTPStatus != http.StatusBadRequest {
						t.Fatalf("channel=%s 无公钥错误 = %v，期望 400 %s", ch.name, err, ErrCodeSigningKeyMissing)
					}
					if strings.Contains(opErr.Message, "改用直连") {
						t.Fatalf("无公钥提示不应引导降级直连：%q", opErr.Message)
					}
					if downloadCalled.Load() || svc.Snapshot() != nil {
						t.Fatalf("预检拒绝后不应下载或创建任务：downloadCalled=%v snapshot=%+v", downloadCalled.Load(), svc.Snapshot())
					}
				})
			}
		}
	})

	t.Run("全通道嵌入公钥但缺校验或签名文件均在下载前拒绝", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		helpers.AppLogger = nil
		for _, ch := range channels {
			for _, tc := range []struct {
				name        string
				checksumURL string
				sigURL      string
				wantCode    string
				wantErr     error
			}{
				{name: "缺checksums.txt", checksumURL: "", sigURL: testOfficialChecksumSigURL, wantCode: ErrCodeChecksumMissing, wantErr: ErrChecksumMissing},
				{name: "缺checksums.txt.sig", checksumURL: testOfficialChecksumURL, sigURL: "", wantCode: ErrCodeSignatureMissing, wantErr: ErrSignatureMissing},
			} {
				t.Run(ch.name+"/"+tc.name, func(t *testing.T) {
					var downloadCalled atomic.Bool
					svc := NewService(ServiceOptions{
						ConfigDir:      func() string { return t.TempDir() },
						DetectPlatform: func() PlatformMode { return PlatformDocker },
						ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
							return testOfficialArchiveURL, tc.checksumURL, &ReleaseInfo{
								Version:        versionTag,
								DownloadURL:    testOfficialArchiveURL,
								ChecksumURL:    tc.checksumURL,
								ChecksumSigURL: tc.sigURL,
							}, nil
						},
						GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
							return &github.GitHubAccess{
								Type:           ch.connType,
								IsCustomMirror: ch.isCustomMirror,
								Client:         &http.Client{},
							}, nil
						},
						DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
							downloadCalled.Store(true)
							return nil
						},
					})

					_, err := svc.StartUpdate(t.Context(), "v2.0.0", "github")
					opErr, ok := errors.AsType[*OperationError](err)
					if !ok || !errors.Is(err, tc.wantErr) || opErr.Code != tc.wantCode || opErr.HTTPStatus != http.StatusBadRequest {
						t.Fatalf("channel=%s %s 错误 = %v，期望 400 %s", ch.name, tc.name, err, tc.wantCode)
					}
					if downloadCalled.Load() || svc.Snapshot() != nil {
						t.Fatalf("预检拒绝后不应下载或创建任务：downloadCalled=%v snapshot=%+v", downloadCalled.Load(), svc.Snapshot())
					}
				})
			}
		}
	})

	t.Run("全通道嵌入公钥且签名与校验和合法时通过且nil日志不panic", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		helpers.AppLogger = nil
		for _, ch := range channels {
			t.Run(ch.name, func(t *testing.T) {
				var installed atomic.Bool
				svc := NewService(ServiceOptions{
					ConfigDir:      func() string { return t.TempDir() },
					RootDir:        func() string { return t.TempDir() },
					DetectPlatform: func() PlatformMode { return PlatformDocker },
					ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
						return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
							Version:        versionTag,
							DownloadURL:    testOfficialArchiveURL,
							ChecksumURL:    testOfficialChecksumURL,
							ChecksumSigURL: testOfficialChecksumSigURL,
						}, nil
					},
					GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
						return &github.GitHubAccess{
							Type:           ch.connType,
							IsCustomMirror: ch.isCustomMirror,
							Client:         newMockReleaseClient(),
						}, nil
					},
					InstallDocker: func(archivePath, rootDir string) error {
						installed.Store(true)
						CleanupUpdatePath(archivePath)
						return nil
					},
				})

				if _, err := svc.StartUpdate(t.Context(), "v2.0.0", "github"); err != nil {
					t.Fatalf("channel=%s StartUpdate 失败：%v", ch.name, err)
				}
				svc.Wait()

				if !installed.Load() {
					t.Fatalf("channel=%s 合法签名校验应进入安装阶段，内部错误：%q", ch.name, svc.InternalError())
				}
				if snap := svc.Progress(); snap.Status != string(StatusInstall) || snap.Phase != PhaseHandedOff {
					t.Fatalf("完成交付快照 = %+v", snap)
				}
			})
		}
	})
}

func TestServiceBackgroundCheckSingleflightCooldownAndBetaAutoUpdateGuard(t *testing.T) {
	silenceUpdaterLogger(t)

	t.Run("后台补查单飞_1小时间隔_失败冷却保留旧结果", func(t *testing.T) {
		clockNow := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return clockNow
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			clockNow = clockNow.Add(d)
			clockMu.Unlock()
		}

		var upstreamCalls atomic.Int32
		var shouldFail atomic.Bool
		var statusEvents atomic.Int32
		gate := make(chan struct{})
		entered := make(chan struct{}, 4)

		svc := NewService(ServiceOptions{
			CurrentVersion: func() string { return "0.15.21-beta.20261207010815.g7730964" },
			DetectPlatform: func() PlatformMode { return PlatformSystemd },
			Now:            nowFn,
			ListStableReleases: func(ctx context.Context, limit int) ([]ReleaseInfo, error) {
				callIdx := upstreamCalls.Add(1)
				if callIdx == 1 {
					select {
					case entered <- struct{}{}:
					default:
					}
					<-gate
				}
				if shouldFail.Load() {
					return nil, errors.New("mock network error")
				}
				return []ReleaseInfo{
					{
						Version:     "v0.15.21",
						PublishedAt: clockNow,
						PageURL:     "https://github.com/chen8945/QMediaSync/releases/tag/v0.15.21",
					},
				}, nil
			},
		})
		svc.SetOnStatusChanged(func(summary UpdateStatusSummary) {
			statusEvents.Add(1)
		})

		// 关闭自动检查时不触发请求
		if svc.MaybeTriggerBackgroundCheck(false) {
			t.Fatal("自动检查关闭时不应触发后台补查")
		}
		if upstreamCalls.Load() != 0 {
			t.Fatalf("期望 0 次上游请求，实际 %d", upstreamCalls.Load())
		}

		// 并发触发单飞补查仅发出 1 次上游请求
		if !svc.MaybeTriggerBackgroundCheck(true) {
			t.Fatal("首次开启自动检查应触发后台补查")
		}
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("首次后台补查未进入上游请求")
		}
		if svc.MaybeTriggerBackgroundCheck(true) {
			t.Fatal("在途补查期间应被单飞拦截")
		}
		close(gate)
		svc.Wait()

		if upstreamCalls.Load() != 1 || statusEvents.Load() != 1 {
			t.Fatalf("单飞统计异常：calls=%d events=%d", upstreamCalls.Load(), statusEvents.Load())
		}
		summary := svc.StatusSummary(true)
		if summary.HasUpdate || !summary.IsPrereleaseCurrent || summary.AutoUpdateEligible {
			t.Fatalf("同基线测试版面对 v0.15.21 状态异常：%+v", summary)
		}

		// 1 小时内不重复补查
		advance(50 * time.Minute)
		if svc.MaybeTriggerBackgroundCheck(true) {
			t.Fatal("距离上次成功检查不足 1 小时不应补查")
		}

		// 超过 1 小时后触发，若失败应保留上次结果并进入 30 分钟冷却
		advance(20 * time.Minute)
		shouldFail.Store(true)
		if !svc.MaybeTriggerBackgroundCheck(true) {
			t.Fatal("超过 1 小时后应允许发起补查")
		}
		svc.Wait()
		if upstreamCalls.Load() != 2 {
			t.Fatalf("期望第 2 次补查执行，calls=%d", upstreamCalls.Load())
		}
		if afterFail := svc.StatusSummary(true); afterFail.LatestVersion != "v0.15.21" {
			t.Fatalf("失败后应保留上次成功摘要版本，实际：%q", afterFail.LatestVersion)
		}

		advance(10 * time.Minute)
		if svc.MaybeTriggerBackgroundCheck(true) {
			t.Fatal("失败冷却期内不应重复补查")
		}

		// 超过 30 分钟冷却后可重试并切回成功
		advance(25 * time.Minute)
		shouldFail.Store(false)
		if !svc.MaybeTriggerBackgroundCheck(true) {
			t.Fatal("失败冷却结束后应允许再次补查")
		}
		svc.Wait()
		if upstreamCalls.Load() != 3 {
			t.Fatalf("期望冷却后执行第 3 次补查，calls=%d", upstreamCalls.Load())
		}
	})

	t.Run("定时检查与无人值守自动更新严格门禁", func(t *testing.T) {
		_, pubHex := useTestReleaseSigningKey(t)
		_ = pubHex

		makeSvc := func(currentVer string, platform PlatformMode, busy bool, installCount *atomic.Int32) *Service {
			rootDir := t.TempDir()
			return NewService(ServiceOptions{
				CurrentVersion:   func() string { return currentVer },
				ConfigDir:        func() string { return t.TempDir() },
				RootDir:          func() string { return rootDir },
				DetectPlatform:   func() PlatformMode { return platform },
				IsDirWritable:    func(string) bool { return true },
				RunsInstalledBin: func(string) bool { return true },
				ListStableReleases: func(ctx context.Context, limit int) ([]ReleaseInfo, error) {
					return []ReleaseInfo{
						{
							Version:        "v2.0.0",
							PublishedAt:    time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC),
							DownloadURL:    testOfficialArchiveURL,
							ChecksumURL:    testOfficialChecksumURL,
							ChecksumSigURL: testOfficialChecksumSigURL,
						},
					}, nil
				},
				ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
					return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
						Version:        versionTag,
						DownloadURL:    testOfficialArchiveURL,
						ChecksumURL:    testOfficialChecksumURL,
						ChecksumSigURL: testOfficialChecksumSigURL,
					}, nil
				},
				GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
					installCount.Add(1)
					return nil, errors.New("stop before real download")
				},
			})
		}

		cases := []struct {
			name       string
			currentVer string
			platform   PlatformMode
			autoCheck  bool
			autoUpdate bool
			busy       bool
			wantAuto   bool
		}{
			{name: "Beta测试版跳过自动更新只点亮摘要", currentVer: "0.15.21-beta.20261207010815.g7730964", platform: PlatformSystemd, autoCheck: true, autoUpdate: true, wantAuto: false},
			{name: "关闭自动更新仅检查不安装", currentVer: "v1.0.0", platform: PlatformSystemd, autoCheck: true, autoUpdate: false, wantAuto: false},
			{name: "关闭自动检查不执行", currentVer: "v1.0.0", platform: PlatformSystemd, autoCheck: false, autoUpdate: true, wantAuto: false},
			{name: "系统繁忙跳过本轮自动更新", currentVer: "v1.0.0", platform: PlatformSystemd, autoCheck: true, autoUpdate: true, busy: true, wantAuto: false},
			{name: "不支持在线安装的环境跳过自动更新", currentVer: "v1.0.0", platform: PlatformUnsupported, autoCheck: true, autoUpdate: true, wantAuto: false},
			{name: "满足全部条件时正式版触发自动更新", currentVer: "v1.0.0", platform: PlatformSystemd, autoCheck: true, autoUpdate: true, wantAuto: true},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var startCalls atomic.Int32
				svc := makeSvc(tc.currentVer, tc.platform, tc.busy, &startCalls)
				svc.RunScheduledCheckAndAutoUpdate(t.Context(), func() (bool, bool) {
					return tc.autoCheck, tc.autoUpdate
				}, func() (bool, string) {
					if tc.busy {
						return true, "同步队列繁忙"
					}
					return false, ""
				})
				svc.Wait()
				got := startCalls.Load() > 0
				if got != tc.wantAuto {
					t.Fatalf("触发自动更新 = %v, want %v (summary=%+v)", got, tc.wantAuto, svc.StatusSummary(tc.autoCheck))
				}
			})
		}

		t.Run("systemd目录不可写时StatusSummary与CanOnlineUpdate保持一致且停机后不再启动更新", func(t *testing.T) {
			readOnlySvc := NewService(ServiceOptions{
				CurrentVersion:   func() string { return "v1.0.0" },
				DetectPlatform:   func() PlatformMode { return PlatformSystemd },
				IsDirWritable:    func(string) bool { return false },
				RunsInstalledBin: func(string) bool { return true },
			})
			sum := readOnlySvc.StatusSummary(true)
			if sum.OnlineUpdateSupported || sum.AutoUpdateEligible {
				t.Fatalf("不可写 systemd 环境 StatusSummary 应报告不支持在线更新：%+v", sum)
			}
			if !sum.CheckSupported || !sum.AutoCheckEnabled {
				t.Fatalf("不可写 systemd 非飞牛环境仍应支持版本检查与自动检查角标：%+v", sum)
			}

			oldFnOS := helpers.IsFnOS
			helpers.IsFnOS = true
			fnosSum := readOnlySvc.StatusSummary(true)
			helpers.IsFnOS = oldFnOS
			if fnosSum.CheckSupported || fnosSum.AutoCheckEnabled || fnosSum.OnlineUpdateSupported {
				t.Fatalf("飞牛环境 StatusSummary 应同时关闭版本检查、自动检查与在线安装：%+v", fnosSum)
			}

			baseCtx, baseCancel := context.WithCancel(t.Context())
			baseCancel()
			var startCalls atomic.Int32
			stoppedSvc := NewService(ServiceOptions{
				CurrentVersion:   func() string { return "v1.0.0" },
				BaseContext:      func() context.Context { return baseCtx },
				DetectPlatform:   func() PlatformMode { return PlatformSystemd },
				IsDirWritable:    func(string) bool { return true },
				RunsInstalledBin: func(string) bool { return true },
				ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
					return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
						Version:        versionTag,
						DownloadURL:    testOfficialArchiveURL,
						ChecksumURL:    testOfficialChecksumURL,
						ChecksumSigURL: testOfficialChecksumSigURL,
					}, nil
				},
				GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
					return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
				},
				DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
					startCalls.Add(1)
					return nil
				},
			})
			if _, err := stoppedSvc.StartUpdate(t.Context(), "v2.0.0", "github"); !errors.Is(err, context.Canceled) {
				t.Fatalf("BaseContext 已取消时 StartUpdate err = %v, want context.Canceled", err)
			}
			stoppedSvc.RunScheduledCheckAndAutoUpdate(t.Context(), func() (bool, bool) { return true, true }, nil)
			stoppedSvc.Wait()
			if startCalls.Load() != 0 {
				t.Fatalf("停机后不应触发后台下载，calls=%d", startCalls.Load())
			}
		})

		t.Run("定时拉取期间关闭自动更新不触发安装且并发定时调用单飞不重入", func(t *testing.T) {
			var autoUpdateOn atomic.Bool
			autoUpdateOn.Store(true)
			var listCalls atomic.Int32
			var startCalls atomic.Int32
			entered := make(chan struct{}, 2)
			release := make(chan struct{})

			svc := NewService(ServiceOptions{
				CurrentVersion:   func() string { return "v1.0.0" },
				ConfigDir:        func() string { return t.TempDir() },
				RootDir:          func() string { return t.TempDir() },
				DetectPlatform:   func() PlatformMode { return PlatformSystemd },
				IsDirWritable:    func(string) bool { return true },
				RunsInstalledBin: func(string) bool { return true },
				ListStableReleases: func(ctx context.Context, limit int) ([]ReleaseInfo, error) {
					listCalls.Add(1)
					entered <- struct{}{}
					<-release
					return []ReleaseInfo{
						{
							Version:        "v2.0.0",
							PublishedAt:    time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC),
							DownloadURL:    testOfficialArchiveURL,
							ChecksumURL:    testOfficialChecksumURL,
							ChecksumSigURL: testOfficialChecksumSigURL,
						},
					}, nil
				},
				ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
					return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
						Version:        versionTag,
						DownloadURL:    testOfficialArchiveURL,
						ChecksumURL:    testOfficialChecksumURL,
						ChecksumSigURL: testOfficialChecksumSigURL,
					}, nil
				},
				GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
					startCalls.Add(1)
					return nil, errors.New("stop before real download")
				},
			})

			policy := func() (bool, bool) {
				return true, autoUpdateOn.Load()
			}

			done := make(chan struct{})
			go func() {
				svc.RunScheduledCheckAndAutoUpdate(t.Context(), policy, nil)
				close(done)
			}()

			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("定时检查未进入 ListStableReleases")
			}

			// 并发重入必须被无锁单飞立即拦截，不发起第二次上游请求。
			svc.RunScheduledCheckAndAutoUpdate(t.Context(), policy, nil)
			// 模拟用户在拉取期间关闭自动更新，放行后不得触发 StartUpdate。
			autoUpdateOn.Store(false)
			close(release)
			<-done
			svc.Wait()

			if listCalls.Load() != 1 {
				t.Fatalf("并发定时检查应单飞仅调用 1 次，实际 %d 次", listCalls.Load())
			}
			if startCalls.Load() != 0 {
				t.Fatalf("拉取期间关闭自动更新后不得触发 StartUpdate，实际 %d 次", startCalls.Load())
			}
		})

		t.Run("StartUpdate网络预检期间关闭自动更新或系统变忙则中止启动下载", func(t *testing.T) {
			for _, tc := range []struct {
				name        string
				disableAuto bool
				turnBusy    bool
			}{
				{name: "预检期间关闭自动更新", disableAuto: true},
				{name: "预检期间系统变忙", turnBusy: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var autoUpdateOn atomic.Bool
					autoUpdateOn.Store(true)
					var systemBusy atomic.Bool
					var downloadCalls atomic.Int32

					svc := NewService(ServiceOptions{
						CurrentVersion:   func() string { return "v1.0.0" },
						ConfigDir:        func() string { return t.TempDir() },
						RootDir:          func() string { return t.TempDir() },
						DetectPlatform:   func() PlatformMode { return PlatformSystemd },
						IsDirWritable:    func(string) bool { return true },
						RunsInstalledBin: func(string) bool { return true },
						ListStableReleases: func(ctx context.Context, limit int) ([]ReleaseInfo, error) {
							return []ReleaseInfo{
								{
									Version:        "v2.0.0",
									PublishedAt:    time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC),
									DownloadURL:    testOfficialArchiveURL,
									ChecksumURL:    testOfficialChecksumURL,
									ChecksumSigURL: testOfficialChecksumSigURL,
								},
							}, nil
						},
						ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *ReleaseInfo, error) {
							return testOfficialArchiveURL, testOfficialChecksumURL, &ReleaseInfo{
								Version:        versionTag,
								DownloadURL:    testOfficialArchiveURL,
								ChecksumURL:    testOfficialChecksumURL,
								ChecksumSigURL: testOfficialChecksumSigURL,
							}, nil
						},
						GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
							if tc.disableAuto {
								autoUpdateOn.Store(false)
							}
							if tc.turnBusy {
								systemBusy.Store(true)
							}
							return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
						},
						DownloadAsset: func(ctx context.Context, client *http.Client, downloadURL, fileName, userAgent string, callback func(bytesRead, totalBytes int64)) error {
							downloadCalls.Add(1)
							return nil
						},
					})

					svc.RunScheduledCheckAndAutoUpdate(
						t.Context(),
						func() (bool, bool) { return true, autoUpdateOn.Load() },
						func() (bool, string) {
							if systemBusy.Load() {
								return true, "自动备份启动"
							}
							return false, ""
						},
					)
					svc.Wait()
					if downloadCalls.Load() != 0 {
						t.Fatalf("预检期间条件变更不得启动后台下载，downloadCalls=%d", downloadCalls.Load())
					}
				})
			}
		})
	})
}
