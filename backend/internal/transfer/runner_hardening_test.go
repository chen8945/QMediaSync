package transfer

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

func TestDownloadMetadataContextEnforcesBoundedLimit(t *testing.T) {
	setupTransferTestDB(t)

	t.Run("exact_size_passes", func(t *testing.T) {
		payload := "0123456789abcdef"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, payload)
		}))
		t.Cleanup(server.Close)

		target := filepath.Join(t.TempDir(), "exact.srt")
		task := &models.DbDownloadTask{
			LocalFullPath: target,
			Size:          int64(len(payload)),
			Status:        models.DownloadStatusDownloading,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		if err := DownloadMetadataContext(t.Context(), task, server.URL, "qms-test"); err != nil {
			t.Fatalf("精确大小下载应成功：%v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != payload {
			t.Fatalf("落盘内容异常：got=%q err=%v", got, err)
		}
	})

	t.Run("size_plus_one_rejected", func(t *testing.T) {
		payload := "0123456789abcdef!"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			_, _ = io.WriteString(w, payload)
		}))
		t.Cleanup(server.Close)

		target := filepath.Join(t.TempDir(), "oversize.srt")
		task := &models.DbDownloadTask{
			LocalFullPath: target,
			Size:          int64(len(payload) - 1),
		}
		if err := DownloadMetadataContext(t.Context(), task, server.URL, "qms-test"); err == nil {
			t.Fatal("超过 task.Size 的响应流应被立即拒绝")
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("超限失败不应落盘目标文件：%v", err)
		}
	})

	t.Run("negative_size_allows_valid_payload_and_falls_back_to_max_download_file_bytes", func(t *testing.T) {
		okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "subtitle-body")
		}))
		t.Cleanup(okServer.Close)

		targetOK := filepath.Join(t.TempDir(), "unknown-size.srt")
		taskOK := &models.DbDownloadTask{
			LocalFullPath: targetOK,
			Size:          -1,
			Status:        models.DownloadStatusDownloading,
		}
		if err := db.Db.Create(taskOK).Error; err != nil {
			t.Fatal(err)
		}
		if err := DownloadMetadataContext(t.Context(), taskOK, okServer.URL, "qms-test"); err != nil {
			t.Fatalf("未知大小（-1）且在默认上限内的下载应成功：%v", err)
		}
		got, err := os.ReadFile(targetOK)
		if err != nil || string(got) != "subtitle-body" {
			t.Fatalf("未知大小下载内容异常：got=%q err=%v", got, err)
		}

		oversizeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(helpers.MaxDownloadFileBytes+1))
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(oversizeServer.Close)

		targetFail := filepath.Join(t.TempDir(), "too-large.srt")
		taskFail := &models.DbDownloadTask{
			LocalFullPath: targetFail,
			Size:          -1,
		}
		if err := DownloadMetadataContext(t.Context(), taskFail, oversizeServer.URL, "qms-test"); err == nil {
			t.Fatal("未知大小（-1）超过 helpers.MaxDownloadFileBytes 时应被拒绝")
		}
		if _, err := os.Stat(targetFail); !os.IsNotExist(err) {
			t.Fatalf("超限下载不应创建目标文件：%v", err)
		}
	})
}

func TestDownloadRunnerSanitizesErrorsBeforePersistingAndBroadcasting(t *testing.T) {
	setupTransferTestDB(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)

	secretSign := "secret-signature-987654"
	secretToken := "ol-secret-token-abcdef"
	account := &models.Account{
		SourceType: models.SourceTypeOpenList,
		Name:       "openlist-sanitize",
		BaseUrl:    server.URL,
		Token:      secretToken,
		Password:   "ol-secret-pass",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	task := &models.DbDownloadTask{
		AccountId:         account.ID,
		Source:            models.DownloadSourceStrm,
		SourceType:        models.SourceTypeOpenList,
		Status:            models.DownloadStatusDownloading,
		LocalFullPath:     filepath.Join(t.TempDir(), "movie.nfo"),
		RemoteDownloadUrl: server.URL + "/d/movie.nfo?sign=" + secretSign + "&token=" + secretToken,
		Size:              -1,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	DownloadOpenListFile(t.Context(), task)

	var stored models.DbDownloadTask
	if err := db.Db.First(&stored, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.DownloadStatusFailed {
		t.Fatalf("下载失败后状态=%s，期望 failed", stored.Status.String())
	}
	if strings.Contains(stored.Error, secretSign) || strings.Contains(stored.Error, secretToken) {
		t.Fatalf("持久化错误信息泄露了签名或 Token：%q", stored.Error)
	}
}

func TestUpload115SanitizesSessionLastError(t *testing.T) {
	setupUpload115ProcessedTestDB(t)

	task := &models.DbUploadTask{
		Source:        models.UploadSourceStrm,
		SourceType:    models.SourceType115,
		LocalFullPath: filepath.Join(t.TempDir(), "a.mkv"),
		FileName:      "a.mkv",
		Status:        models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	session := &models.UploadSession{
		UploadTaskId: task.ID,
		Status:       models.UploadSessionStatusMultipart,
	}
	if err := session.Save(); err != nil {
		t.Fatal(err)
	}

	secret := "sts-temp-secret-xyz987"
	cause := helpers.WithLogSecrets(fmt.Errorf("oss request failed: access_token=%s key=%s", "tok-leak-123", secret), secret)
	mark115SessionRestarted(task, session, cause)

	var stored models.UploadSession
	if err := db.Db.First(&stored, session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.LastError == "" {
		t.Fatal("预期写入脱敏后的 session.LastError")
	}
	if strings.Contains(stored.LastError, secret) || strings.Contains(stored.LastError, "tok-leak-123") {
		t.Fatalf("session.LastError 泄露了敏感凭据：%q", stored.LastError)
	}
}

func TestUpload115RapidWaitGuardAndClearsRapidWaitUntil(t *testing.T) {
	t.Run("does_not_enter_rapid_waiting_when_below_min_size", func(t *testing.T) {
		initResult := &v115open.UploadInitResult{Status: v115open.UploadInitStatusNeedUpload}
		policy := v115open.RapidUploadWaitPolicy{
			Enabled:  true,
			Timeout:  30 * time.Second,
			Interval: 5 * time.Second,
			MinSize:  1024,
		}
		if v115open.ShouldWaitForRapidUpload(initResult, policy, 100) {
			t.Fatal("文件小于 MinSize 且未达 ForceSize 时不应进入 rapid_waiting")
		}
		policy.ForceSize = 100
		if !v115open.ShouldWaitForRapidUpload(initResult, policy, 100) {
			t.Fatal("文件达到 ForceSize 时应允许进入 rapid_waiting")
		}
		if v115open.ShouldWaitForRapidUpload(initResult, v115open.RapidUploadWaitPolicy{Enabled: true, Timeout: 0, MaxAttempts: 0, Interval: 5 * time.Second}, 2048) {
			t.Fatal("Timeout <= 0 且 MaxAttempts <= 0 时不应进入 rapid_waiting")
		}
		if !v115open.ShouldWaitForRapidUpload(initResult, v115open.RapidUploadWaitPolicy{Enabled: true, Timeout: 0, MaxAttempts: 3, Interval: 5 * time.Second}, 2048) {
			t.Fatal("纯按次数模式（Timeout == 0 且 MaxAttempts > 0）应允许进入 rapid_waiting")
		}
	})

	t.Run("clears_rapid_wait_until_on_timeout_skip_and_cancel", func(t *testing.T) {
		for _, mode := range []string{"timeout_skip", "cancel"} {
			t.Run(mode, func(t *testing.T) {
				setupUpload115ProcessedTestDB(t)

				localFile := filepath.Join(t.TempDir(), "movie.mkv")
				if err := os.WriteFile(localFile, []byte("rapid-wait-payload"), 0o644); err != nil {
					t.Fatal(err)
				}
				info, err := BuildUpload115LocalFileInfo(localFile, "movie.mkv")
				if err != nil {
					t.Fatal(err)
				}
				task := &models.DbUploadTask{
					Source:        models.UploadSourceDirectoryMonitor,
					SourceType:    models.SourceType115,
					LocalFullPath: localFile,
					RemotePathId:  "cid-root",
					FileName:      "movie.mkv",
					FileSize:      info.FileSize,
					Status:        models.UploadStatusUploading,
				}
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatal(err)
				}
				session := &models.UploadSession{
					UploadTaskId: task.ID,
					Status:       models.UploadSessionStatusInit,
				}
				if err := session.Save(); err != nil {
					t.Fatal(err)
				}

				var initCalls atomic.Int32
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				client := v115open.NewClient(9, "", "test-token", "")
				client.SetTransport(upload115StubTransport(func(r *http.Request) (*http.Response, error) {
					call := initCalls.Add(1)
					if mode == "cancel" && call >= 1 {
						cancel()
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"state":true,"data":{"status":1,"pick_code":"pc-1","bucket":"b","object":"o","target":"U_1_0"}}`)),
						Request:    r,
					}, nil
				}))

				policy := v115open.RapidUploadWaitPolicy{
					Enabled:    true,
					Timeout:    15 * time.Millisecond,
					Interval:   15 * time.Millisecond,
					MinSize:    0,
					SkipUpload: true,
				}
				runner := Open115UploadRunner{}
				res, err := runner.uploadByInit(ctx, task, client, session, info, policy)
				if mode == "timeout_skip" {
					if err != nil || res.UploadResult != models.UploadResultSkippedAfterRapidWait {
						t.Fatalf("期望超时跳过：res=%+v err=%v", res, err)
					}
				} else if err == nil {
					t.Fatal("取消上下文时应返回错误")
				}

				var storedSession models.UploadSession
				if err := db.Db.First(&storedSession, session.ID).Error; err != nil {
					t.Fatal(err)
				}
				var storedTask models.DbUploadTask
				if err := db.Db.First(&storedTask, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if session.RapidWaitUntil != 0 || storedSession.RapidWaitUntil != 0 {
					t.Fatalf("退出秒传等待后 session.RapidWaitUntil 应清零：mem=%d db=%d", session.RapidWaitUntil, storedSession.RapidWaitUntil)
				}
				if task.RapidWaitUntil != 0 || storedTask.RapidWaitUntil != 0 {
					t.Fatalf("退出秒传等待后 task.RapidWaitUntil 应清零：mem=%d db=%d", task.RapidWaitUntil, storedTask.RapidWaitUntil)
				}
			})
		}
	})

	t.Run("counts_attempts_across_restart_in_attempt_only_mode_and_publishes_live_phase_events", func(t *testing.T) {
		setupUpload115ProcessedTestDB(t)

		localFile := filepath.Join(t.TempDir(), "movie.mkv")
		if err := os.WriteFile(localFile, []byte("rapid-wait-restart-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := BuildUpload115LocalFileInfo(localFile, "movie.mkv")
		if err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:        models.UploadSourceDirectoryMonitor,
			SourceType:    models.SourceType115,
			LocalFullPath: localFile,
			RemotePathId:  "cid-root",
			FileName:      "movie.mkv",
			FileSize:      info.FileSize,
			Status:        models.UploadStatusUploading,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		session := &models.UploadSession{
			UploadTaskId:      task.ID,
			Status:            models.UploadSessionStatusRapidWaiting,
			RapidWaitAttempts: 1, // 模拟重启前已完成 1 次等待重试
		}
		if err := session.Save(); err != nil {
			t.Fatal(err)
		}

		events, unsubscribe := realtime.GlobalEventHub.Subscribe(16)
		defer unsubscribe()

		var initCalls atomic.Int32
		var observedMidDBAttempts int
		client := v115open.NewClient(9, "", "test-token", "")
		client.SetTransport(upload115StubTransport(func(r *http.Request) (*http.Response, error) {
			call := initCalls.Add(1)
			if call == 3 {
				// 第 2 次等待重试前，确认第 1 次重试后的 OnAttempt 已把累计次数 2 实时落盘。
				var midTask models.DbUploadTask
				if dbErr := db.Db.First(&midTask, task.ID).Error; dbErr == nil {
					observedMidDBAttempts = midTask.RapidWaitAttempts
				}
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"state":true,"data":{"status":1,"pick_code":"pc-1","bucket":"b","object":"o","target":"U_1_0"}}`)),
				Request:    r,
			}, nil
		}))

		// 纯按次数模式（Timeout=0, MaxAttempts=3），历史已试 1 次，本次仅应多发 2 次 reinit（含入场共 3 次）并跳过上传，且 RapidWaitUntil 保持 0。
		policy := v115open.RapidUploadWaitPolicy{
			Enabled:     true,
			Timeout:     0,
			Interval:    5 * time.Millisecond,
			MaxAttempts: 3,
			SkipUpload:  true,
		}
		runner := Open115UploadRunner{}
		res, err := runner.uploadByInit(t.Context(), task, client, session, info, policy)
		if err != nil || res.UploadResult != models.UploadResultSkippedAfterRapidWait {
			t.Fatalf("期望跨重启扣减后达最大次数跳过：res=%+v err=%v", res, err)
		}
		if got := initCalls.Load(); got != 3 {
			t.Fatalf("init 调用次数 = %d，期望 3（1 次入场 + 2 次剩余预算重试）", got)
		}
		if observedMidDBAttempts != 2 {
			t.Fatalf("等待中途实时落盘 rapid_wait_attempts = %d，期望 2", observedMidDBAttempts)
		}
		var sawPhaseWithMidAttempt bool
		for len(events) > 0 {
			ev := <-events
			if payload, ok := ev.Data.(realtime.QueueChangedPayload); ok &&
				payload.TaskID == task.ID &&
				payload.Reason == "phase_changed" &&
				payload.UploadPhase == models.UploadPhaseRapidWaiting &&
				payload.RapidWaitAttempts != nil && *payload.RapidWaitAttempts == 2 &&
				payload.RapidWaitUntil != nil && *payload.RapidWaitUntil == 0 {
				sawPhaseWithMidAttempt = true
			}
		}
		if !sawPhaseWithMidAttempt {
			t.Fatal("未收到非节流 phase_changed 事件携带实时 rapid_wait_attempts=2 与 rapid_wait_until=0")
		}
		var storedTask models.DbUploadTask
		if err := db.Db.First(&storedTask, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if storedTask.RapidWaitAttempts != 3 || storedTask.RapidWaitUntil != 0 {
			t.Fatalf("任务等待状态异常：attempts=%d until=%d，期望 3 / 0", storedTask.RapidWaitAttempts, storedTask.RapidWaitUntil)
		}
		var storedSession models.UploadSession
		if err := db.Db.First(&storedSession, session.ID).Error; err != nil {
			t.Fatal(err)
		}
		if storedSession.Status == models.UploadSessionStatusRapidWaiting {
			t.Fatalf("退出秒传等待后 session.Status 不应残留 rapid_waiting：%s", storedSession.Status)
		}
	})

	t.Run("replace_conflict_forces_upload_when_max_attempts_exhausted_and_resets_session_on_error_or_cancel", func(t *testing.T) {
		setupUpload115ProcessedTestDB(t)

		localFile := filepath.Join(t.TempDir(), "conflict.mkv")
		if err := os.WriteFile(localFile, []byte("replace-conflict-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := BuildUpload115LocalFileInfo(localFile, "conflict.mkv")
		if err != nil {
			t.Fatal(err)
		}

		// 1. 覆盖冲突已删远端旧文件且历史次数已达上限（alreadyExhausted）：绝不跳过上传，也不重复 init，直接进入真实分片上传取 token。
		task := &models.DbUploadTask{
			Source:               models.UploadSourceDirectoryMonitor,
			SourceType:           models.SourceType115,
			LocalFullPath:        localFile,
			RemotePathId:         "cid-root",
			ReplacedRemoteFileId: "old-remote-file-id",
			FileName:             "conflict.mkv",
			FileSize:             info.FileSize,
			Status:               models.UploadStatusUploading,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		session := &models.UploadSession{
			UploadTaskId:      task.ID,
			Status:            models.UploadSessionStatusInit,
			RapidWaitAttempts: 5,
		}
		if err := session.Save(); err != nil {
			t.Fatal(err)
		}
		var conflictInitCalls, tokenCalls atomic.Int32
		client := v115open.NewClient(9, "", "test-token", "")
		client.SetTransport(upload115StubTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/open/upload/init":
				conflictInitCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"state":true,"data":{"status":1,"pick_code":"pc-1","bucket":"b","object":"o","target":"U_1_0"}}`)),
					Request:    r,
				}, nil
			case "/open/upload/get_token":
				tokenCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"state":false,"code":500,"message":"stop_at_real_upload"}`)),
					Request:    r,
				}, nil
			default:
				return nil, fmt.Errorf("意外请求：%s", r.URL.Path)
			}
		}))

		res, err := (Open115UploadRunner{}).uploadByInit(t.Context(), task, client, session, info, v115open.RapidUploadWaitPolicy{
			Enabled:     true,
			Timeout:     0,
			Interval:    5 * time.Millisecond,
			MaxAttempts: 5,
			SkipUpload:  true,
		})
		if err == nil || tokenCalls.Load() != 1 || conflictInitCalls.Load() != 1 || res.UploadResult == models.UploadResultSkippedAfterRapidWait {
			t.Fatalf("覆盖冲突达最大次数应零重试直接进入真实上传：initCalls=%d tokenCalls=%d res=%+v err=%v",
				conflictInitCalls.Load(), tokenCalls.Load(), res, err)
		}

		// 2. 等待期间非取消错误应将 session.Status 置为 failed，避免列表误水合为「等待秒传」。
		failTask := &models.DbUploadTask{
			Source:        models.UploadSourceDirectoryMonitor,
			SourceType:    models.SourceType115,
			LocalFullPath: localFile,
			RemotePathId:  "cid-root",
			FileName:      "fail.mkv",
			FileSize:      info.FileSize,
			Status:        models.UploadStatusUploading,
		}
		if err := db.Db.Create(failTask).Error; err != nil {
			t.Fatal(err)
		}
		failSession := &models.UploadSession{UploadTaskId: failTask.ID, Status: models.UploadSessionStatusInit}
		if err := failSession.Save(); err != nil {
			t.Fatal(err)
		}
		var failCalls atomic.Int32
		failClient := v115open.NewClient(9, "", "test-token", "")
		failClient.SetTransport(upload115StubTransport(func(r *http.Request) (*http.Response, error) {
			if failCalls.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"state":true,"data":{"status":1,"pick_code":"pc-1","bucket":"b","object":"o","target":"U_1_0"}}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"state":false,"code":403,"message":"forbidden"}`)),
				Request:    r,
			}, nil
		}))
		_, err = (Open115UploadRunner{}).uploadByInit(t.Context(), failTask, failClient, failSession, info, v115open.RapidUploadWaitPolicy{
			Enabled:     true,
			Timeout:     5 * time.Second,
			Interval:    5 * time.Millisecond,
			MaxAttempts: 3,
		})
		if err == nil {
			t.Fatal("等待期间上游返回 403 应返回错误")
		}
		if failSession.Status != models.UploadSessionStatusFailed {
			t.Fatalf("非取消错误后 session.Status = %s，期望 failed", failSession.Status)
		}

		// 3. 等待期间收到签名拒绝（status=8，WaitForRapidUpload 无错返回）也必须将 session.Status 置为 failed，不残留 rapid_waiting。
		signTask := &models.DbUploadTask{
			Source:        models.UploadSourceDirectoryMonitor,
			SourceType:    models.SourceType115,
			LocalFullPath: localFile,
			RemotePathId:  "cid-root",
			FileName:      "sign-reject.mkv",
			FileSize:      info.FileSize,
			Status:        models.UploadStatusUploading,
		}
		if err := db.Db.Create(signTask).Error; err != nil {
			t.Fatal(err)
		}
		signSession := &models.UploadSession{UploadTaskId: signTask.ID, Status: models.UploadSessionStatusInit}
		if err := signSession.Save(); err != nil {
			t.Fatal(err)
		}
		var signCalls atomic.Int32
		signClient := v115open.NewClient(9, "", "test-token", "")
		signClient.SetTransport(upload115StubTransport(func(r *http.Request) (*http.Response, error) {
			if signCalls.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"state":true,"data":{"status":1,"pick_code":"pc-1","bucket":"b","object":"o","target":"U_1_0"}}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"state":true,"data":{"status":8}}`)),
				Request:    r,
			}, nil
		}))
		_, err = (Open115UploadRunner{}).uploadByInit(t.Context(), signTask, signClient, signSession, info, v115open.RapidUploadWaitPolicy{
			Enabled:     true,
			Timeout:     5 * time.Second,
			Interval:    5 * time.Millisecond,
			MaxAttempts: 3,
		})
		if err == nil {
			t.Fatal("等待期间收到签名拒绝应返回错误")
		}
		var storedSignSession models.UploadSession
		if err := db.Db.First(&storedSignSession, signSession.ID).Error; err != nil {
			t.Fatal(err)
		}
		if storedSignSession.Status != models.UploadSessionStatusFailed {
			t.Fatalf("签名拒绝后 session.Status = %s，期望 failed", storedSignSession.Status)
		}
	})
}

func TestDownloadRunnerUnknownSourceFailsTask(t *testing.T) {
	setupTransferTestDB(t)

	t.Run("unknown_task_source", func(t *testing.T) {
		task := &models.DbDownloadTask{
			Source:        models.DownloadSource("unknown_source"),
			Status:        models.DownloadStatusDownloading,
			LocalFullPath: filepath.Join(t.TempDir(), "x.nfo"),
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		ExecuteDownloadTask(t.Context(), task)

		var stored models.DbDownloadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.DownloadStatusFailed {
			t.Fatalf("未知 task.Source 应标记 failed，实际=%s", stored.Status.String())
		}
	})

	t.Run("unknown_account_source_type", func(t *testing.T) {
		account := &models.Account{
			SourceType: models.SourceType("unknown_cloud"),
			Name:       "unknown-cloud",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		task := &models.DbDownloadTask{
			AccountId:     account.ID,
			Source:        models.DownloadSourceStrm,
			SourceType:    models.SourceType("unknown_cloud"),
			Status:        models.DownloadStatusDownloading,
			LocalFullPath: filepath.Join(t.TempDir(), "y.nfo"),
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		ExecuteDownloadTask(t.Context(), task)

		var stored models.DbDownloadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.DownloadStatusFailed {
			t.Fatalf("未知 account.SourceType 应标记 failed，实际=%s", stored.Status.String())
		}
	})
}

type blockingCancelUpload115Runner struct {
	started chan struct{}
}

func (r *blockingCancelUpload115Runner) Upload(ctx context.Context, _ *models.DbUploadTask, _ *v115open.OpenClient) (Upload115TaskResult, error) {
	close(r.started)
	<-ctx.Done()
	return Upload115TaskResult{}, ctx.Err()
}

func TestCancelDownloadAndUploadSkipFailedSSEFlash(t *testing.T) {
	t.Run("download_cancel_skips_failed_and_redundant_downloading_sse", func(t *testing.T) {
		setupTransferTestDB(t)

		requested := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(requested)
			<-r.Context().Done()
		}))
		t.Cleanup(server.Close)

		account := &models.Account{SourceType: models.SourceTypeOpenList, Name: "ol-cancel", BaseUrl: server.URL}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		task := &models.DbDownloadTask{
			AccountId:         account.ID,
			Source:            models.DownloadSourceStrm,
			SourceType:        models.SourceTypeOpenList,
			Status:            models.DownloadStatusPending,
			LocalFullPath:     filepath.Join(t.TempDir(), "cancel.nfo"),
			RemoteDownloadUrl: server.URL,
			Size:              -1,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		if !models.ClaimPendingDownloadTask(t.Context(), task) {
			t.Fatal("领取待下载任务失败")
		}

		events, unsubscribe := realtime.GlobalEventHub.Subscribe(32)
		defer unsubscribe()

		var mu sync.Mutex
		var seenStatuses []models.DownloadStatus
		collectorDone := make(chan struct{})
		go func() {
			defer close(collectorDone)
			for ev := range events {
				if ev.EventType != realtime.EventDownloadQueueChanged {
					continue
				}
				if payload, ok := ev.Data.(realtime.QueueChangedPayload); ok && payload.TaskID == task.ID {
					mu.Lock()
					seenStatuses = append(seenStatuses, models.DownloadStatus(payload.Status))
					mu.Unlock()
				}
			}
		}()

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			ExecuteDownloadTask(ctx, task)
		}()

		select {
		case <-requested:
		case <-time.After(3 * time.Second):
			t.Fatal("下载未发起请求")
		}
		cancel()
		<-done
		unsubscribe()
		<-collectorDone

		var stored models.DbDownloadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.DownloadStatusPending || stored.Error != "" {
			t.Fatalf("取消下载应回退 pending 且清空错误：status=%s err=%q", stored.Status.String(), stored.Error)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, st := range seenStatuses {
			if st == models.DownloadStatusFailed {
				t.Fatalf("停机取消下载不应闪烁 failed SSE，收到状态序列=%v", seenStatuses)
			}
			if st == models.DownloadStatusDownloading {
				t.Fatalf("领取后不应重复广播 downloading SSE，收到状态序列=%v", seenStatuses)
			}
		}
	})

	t.Run("upload_cancel_skips_failed_sse", func(t *testing.T) {
		setupTransferTestDB(t)

		account := &models.Account{SourceType: models.SourceType115, Name: "115-cancel"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		localFile := filepath.Join(t.TempDir(), "movie.mkv")
		if err := os.WriteFile(localFile, []byte("upload-cancel"), 0o644); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			AccountId:     account.ID,
			Source:        models.UploadSourceStrm,
			SourceType:    models.SourceType115,
			LocalFullPath: localFile,
			FileName:      "movie.mkv",
			Status:        models.UploadStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		runner := &blockingCancelUpload115Runner{started: make(chan struct{})}
		SetUpload115RunnerForTesting(t, runner)

		events, unsubscribe := realtime.GlobalEventHub.Subscribe(32)
		defer unsubscribe()

		var mu sync.Mutex
		var seenStatuses []models.UploadStatus
		collectorDone := make(chan struct{})
		go func() {
			defer close(collectorDone)
			for ev := range events {
				if ev.EventType != realtime.EventUploadQueueChanged {
					continue
				}
				if payload, ok := ev.Data.(realtime.QueueChangedPayload); ok && payload.TaskID == task.ID {
					mu.Lock()
					seenStatuses = append(seenStatuses, models.UploadStatus(payload.Status))
					mu.Unlock()
				}
			}
		}()

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			ExecuteUploadTask(ctx, task)
		}()

		select {
		case <-runner.started:
		case <-time.After(3 * time.Second):
			t.Fatal("上传未进入 runner")
		}
		cancel()
		<-done
		unsubscribe()
		<-collectorDone

		var stored models.DbUploadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.UploadStatusPending || stored.Error != "" {
			t.Fatalf("取消上传应回退 pending 且清空错误：status=%s err=%q", stored.Status.String(), stored.Error)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, st := range seenStatuses {
			if st == models.UploadStatusFailed {
				t.Fatalf("停机取消上传不应闪烁 failed SSE，收到状态序列=%v", seenStatuses)
			}
		}
	})
}
