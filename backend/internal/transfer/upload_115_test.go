package transfer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"gorm.io/gorm"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type upload115StubTransport func(*http.Request) (*http.Response, error)

func (fn upload115StubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestUpload115RemoteExistsRequiresTargetIdentity(t *testing.T) {
	for _, tt := range []struct {
		name, fileName, parentID, remoteName, remoteParent string
		wantExists                                         bool
	}{
		{"ordinary", "movie.nfo", "1", "movie.nfo", "1", true},
		{"literal_slash", "A/B.nfo", "1", "A/B.nfo", "1", true},
		{"literal_backslash", `A\B.nfo`, "1", `A\B.nfo`, "1", true},
		{"nested_file_at_same_path", "A/B.nfo", "1", "B.nfo", "2", false},
		{"same_name_other_parent", "movie.nfo", "1", "movie.nfo", "2", false},
		{"other_name_same_parent", "A/B.nfo", "1", "B.nfo", "1", false},
		{"missing_parent_identity", "movie.nfo", "1", "movie.nfo", "", false},
		{"root", "movie.nfo", "0", "movie.nfo", "0", true},
		{"legacy_path_only", "movie.nfo", "", "movie.nfo", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupTransferTestDB(t)
			local := filepath.Join(t.TempDir(), helpers.Local115Name(tt.fileName))
			if err := os.WriteFile(local, []byte("same metadata"), 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := BuildUpload115LocalFileInfo(local, tt.fileName)
			if err != nil {
				t.Fatal(err)
			}
			parentPath := "/Media"
			if tt.parentID == "0" {
				parentPath = "/"
			}
			task := &models.DbUploadTask{
				Source:         models.UploadSourceStrm,
				SourceType:     models.SourceType115,
				AccountId:      1,
				FileName:       tt.fileName,
				LocalFullPath:  local,
				RemotePathId:   tt.parentID,
				RemoteFullPath: helpers.Join115RemotePath(parentPath, tt.fileName),
				Status:         models.UploadStatusPending,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			detail := v115open.FileDetail{
				FileId:       "existing-file",
				FileName:     tt.remoteName,
				PickCode:     "existing-pick",
				Sha1:         info.FileSha1,
				FileSizeByte: info.FileSize,
				Utime:        "123",
				FileCategory: v115open.TypeFile,
			}
			if tt.remoteParent != "" {
				detail.Paths = []v115open.FileDetailPath{{FileId: "0"}}
				if tt.remoteParent != "0" {
					detail.Paths = append(detail.Paths, v115open.FileDetailPath{FileId: "1", Name: "Media"})
					if tt.remoteParent == "2" {
						detail.Paths = append(detail.Paths, v115open.FileDetailPath{FileId: "2", Name: "A"})
					}
				}
			}
			calls := 0
			client := v115open.NewClient(1, "", "test-token", "")
			client.SetTransport(upload115StubTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				if err := request.ParseForm(); err != nil {
					return nil, err
				}
				var response any
				switch {
				case request.URL.Path == "/open/folder/get_info" && request.Method == http.MethodPost:
					if request.Form.Get("path") != strings.ReplaceAll(task.RemoteFullPath, "\\", "/") {
						return nil, fmt.Errorf("路径查询不符合 SDK 的路径表示：%q", request.Form.Get("path"))
					}
					response = map[string]any{"state": true, "code": 0, "data": detail}
				case request.URL.Path == "/open/folder/get_info" && request.Form.Get("file_id") == tt.parentID:
					response = map[string]any{"state": true, "code": 0, "data": v115open.FileDetail{FileId: tt.parentID}}
				case request.URL.Path == "/open/upload/init":
					if request.Form.Get("file_name") != tt.fileName || request.Form.Get("target") != "U_1_"+tt.parentID {
						return nil, fmt.Errorf("实际上传目标被改写：%v", request.Form)
					}
					response = map[string]any{"state": true, "code": 0, "data": map[string]any{
						"status": v115open.UploadInitStatusRapidUploaded, "file_id": "uploaded-file", "pick_code": "uploaded-pick",
					}}
				case request.URL.Path == "/open/folder/get_info" && request.Form.Get("file_id") == "uploaded-file":
					completed := detail
					completed.FileId, completed.FileName, completed.PickCode = "uploaded-file", tt.fileName, "uploaded-pick"
					completed.Paths = []v115open.FileDetailPath{{FileId: "0"}, {FileId: tt.parentID, Name: "Media"}}
					response = map[string]any{"state": true, "code": 0, "data": completed}
				default:
					return nil, fmt.Errorf("不应增加网盘请求：%s %s", request.Method, request.URL.Path)
				}
				body, err := json.Marshal(response)
				if err != nil {
					return nil, err
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(body)),
					Request:    request,
				}, nil
			}))
			result, err := (Open115UploadRunner{}).Upload(t.Context(), task, client)
			if err != nil {
				t.Fatal(err)
			}
			wantResult, wantID, wantCalls := models.UploadResultRapidUpload, "uploaded-file", 4
			if tt.wantExists {
				wantResult, wantID, wantCalls = models.UploadResultRemoteExists, "existing-file", 1
			}
			if result.UploadResult != wantResult || result.CompletedRemoteFileId != wantID || result.CompletedParentId != tt.parentID || calls != wantCalls {
				t.Fatalf("上传身份或请求数错误：result=%+v calls=%d，期望 %s/%s/%d", result, calls, wantResult, wantID, wantCalls)
			}
		})
	}
}

func TestIsOSSCheckpointInvalidError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "无错误"},
		{name: "错误文本不能代替错误码", err: errors.New("NoSuchUpload")},
		{name: "空错误码", err: &oss.ServiceError{}},
		{name: "上传不存在", err: &oss.ServiceError{Code: "NoSuchUpload"}, want: true},
		{name: "上传 ID 无效", err: &oss.ServiceError{Code: "InvalidUploadId"}, want: true},
		{name: "其他错误码", err: &oss.ServiceError{Code: "AccessDenied"}},
		{name: "包装错误", err: fmt.Errorf("upload: %w", &oss.ServiceError{Code: "NoSuchUpload"}), want: true},
		{name: "组合错误", err: errors.Join(errors.New("other"), &oss.ServiceError{Code: "InvalidUploadId"}), want: true},
		{name: "首个匹配错误优先", err: errors.Join(&oss.ServiceError{Code: "AccessDenied"}, &oss.ServiceError{Code: "NoSuchUpload"})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsOSSCheckpointInvalidError(tt.err); got != tt.want {
				t.Fatalf("IsOSSCheckpointInvalidError(%v) = %v，期望 %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestBuild115RapidUploadCompleteResult(t *testing.T) {
	setupTransferTestDB(t)
	newDetailClient := func(handler func(*http.Request) (*http.Response, error)) *v115open.OpenClient {
		c := v115open.NewClient(9, "", "test-token", "")
		c.SetTransport(upload115StubTransport(handler))
		return c
	}

	t.Run("fills_remote_mtime", func(t *testing.T) {
		client := newDetailClient(func(r *http.Request) (*http.Response, error) {
			body := `{"state":true,"code":0,"data":{"file_id":"file-rapid","pick_code":"pick-detail","sha1":"sha1-detail","size_byte":2048,"ptime":"123456"}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		})
		got, err := Build115RapidUploadCompleteResult(
			t.Context(),
			client,
			&models.DbUploadTask{RemotePathId: "parent-1"},
			Upload115LocalFileInfo{FileSha1: "sha1-local", FileSize: 1024},
			&v115open.UploadInitResult{Status: v115open.UploadInitStatusRapidUploaded, FileId: "file-rapid", PickCode: "pick-init"},
		)
		if err != nil {
			t.Fatalf("构造秒传完成结果失败: %v", err)
		}
		if got.FileId != "file-rapid" || got.PickCode != "pick-detail" || got.ParentId != "parent-1" ||
			got.Sha1 != "sha1-detail" || got.RemoteSha1 != "sha1-detail" || got.Size != 2048 || got.Mtime != 123_456_000 {
			t.Fatalf("秒传完成结果 = %+v，期望补齐远端详情和毫秒 mtime", got)
		}
	})

	t.Run("falls_back_for_directory_monitor", func(t *testing.T) {
		client := newDetailClient(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"state":false,"code":990001,"message":"temporary error"}`)),
				Request:    r,
			}, nil
		})
		got, err := Build115RapidUploadCompleteResult(
			t.Context(),
			client,
			&models.DbUploadTask{Source: models.UploadSourceDirectoryMonitor, RemotePathId: "parent-1"},
			Upload115LocalFileInfo{FileSha1: "sha1-local", FileSize: 1024},
			&v115open.UploadInitResult{Status: v115open.UploadInitStatusRapidUploaded, FileId: "file-rapid", PickCode: "pick-init"},
		)
		if err != nil {
			t.Fatalf("目录监控秒传详情查询失败时应使用 init 返回兜底: %v", err)
		}
		if got.FileId != "file-rapid" || got.PickCode != "pick-init" || got.ParentId != "parent-1" ||
			got.Sha1 != "sha1-local" || got.RemoteSha1 != "" || got.Size != 1024 || got.Mtime != 0 {
			t.Fatalf("兜底秒传完成结果 = %+v", got)
		}
	})

	t.Run("requires_detail_for_strm_sync", func(t *testing.T) {
		client := newDetailClient(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"state":false,"code":990001,"message":"temporary error"}`)),
				Request:    r,
			}, nil
		})
		_, err := Build115RapidUploadCompleteResult(
			t.Context(),
			client,
			&models.DbUploadTask{Source: models.UploadSourceStrm, RemotePathId: "parent-1"},
			Upload115LocalFileInfo{FileSha1: "sha1-local", FileSize: 1024},
			&v115open.UploadInitResult{Status: v115open.UploadInitStatusRapidUploaded, FileId: "file-rapid", PickCode: "pick-init"},
		)
		if err == nil {
			t.Fatal("STRM 同步秒传详情查询失败时应返回错误，避免本地 mtime 不同步")
		}
	})
}

type staticUpload115Runner struct {
	result Upload115TaskResult
	err    error
}

func (r staticUpload115Runner) Upload(_ context.Context, _ *models.DbUploadTask, _ *v115open.OpenClient) (Upload115TaskResult, error) {
	return r.result, r.err
}

func TestExecuteUploadTaskPureUploadAndUnboundStrm(t *testing.T) {
	t.Run("pure_upload_deletes_source_with_zero_strm_task", func(t *testing.T) {
		setupTransferTestDB(t)
		account := &models.Account{Name: "115-pure", SourceType: models.SourceType115}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		watchRoot := t.TempDir()
		nestedDir := filepath.Join(watchRoot, "Show", "Season 01")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sourceFile := filepath.Join(nestedDir, "ep01.mkv")
		if err := os.WriteFile(sourceFile, []byte("pure-video"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(sourceFile)
		if err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceType115,
			Enabled:                  true,
			MonitorPath:              watchRoot,
			RemoteRootPath:           "/remote/pure",
			RemoteRootId:             "cid-pure",
			Recursive:                true,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		rel := "Show/Season 01/ep01.mkv"
		scopeHash := models.BuildDirectoryUploadScopeHash(rule)
		fp := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			AccountId:             account.ID,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			SourceType:            models.SourceType115,
			LocalFullPath:         sourceFile,
			RelativePath:          rel,
			SourceFingerprint:     fp,
			RemoteFullPath:        "/remote/pure/" + rel,
			RemotePathId:          "cid-s01",
			FileName:              "ep01.mkv",
			FileSize:              info.Size(),
			LocalMtime:            info.ModTime().UTC().UnixMilli(),
			LocalMtimeNs:          info.ModTime().UnixNano(),
			Status:                models.UploadStatusPending,
			SourceCleanupStatus:   models.UploadSourceCleanupStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		processed := &models.DirectoryUploadProcessedFile{
			RuleId:            rule.ID,
			AccountId:         account.ID,
			ScopeHash:         scopeHash,
			SourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, rel),
			RelativePath:      rel,
			LocalFullPath:     sourceFile,
			SourceFingerprint: fp,
			FileSize:          info.Size(),
			LocalMtimeNs:      info.ModTime().UnixNano(),
			Result:            models.DirectoryUploadProcessedResultQueued,
			UploadTaskId:      task.ID,
		}
		if err := db.Db.Create(processed).Error; err != nil {
			t.Fatal(err)
		}

		SetUpload115RunnerForTesting(t, staticUpload115Runner{result: Upload115TaskResult{
			UploadResult:          models.UploadResultMultipartUploaded,
			CompletedRemoteFileId: "file-pure",
			CompletedPickCode:     "pick-pure",
			CompletedSize:         info.Size(),
			UploadedBytes:         info.Size(),
		}})

		var hookCalled []uint
		var statusAtHook models.UploadStatus
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			hookCalled = append(hookCalled, uploadTaskID)
			var stored models.DbUploadTask
			if err := db.Db.First(&stored, uploadTaskID).Error; err != nil {
				return err
			}
			statusAtHook = stored.Status
			return nil
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		ExecuteUploadTask(t.Context(), task)

		var strmCount int64
		if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&strmCount).Error; err != nil {
			t.Fatal(err)
		}
		if strmCount != 0 {
			t.Fatalf("纯上传模式不应生成 StrmGenerationTask，实际=%d", strmCount)
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotProcessed.Result != models.DirectoryUploadProcessedResultUploaded {
			t.Fatalf("processed.result=%s，期望 %s", gotProcessed.Result, models.DirectoryUploadProcessedResultUploaded)
		}
		if len(hookCalled) != 1 || hookCalled[0] != task.ID {
			t.Fatalf("纯上传清理钩子调用异常：calls=%v want=[%d]", hookCalled, task.ID)
		}
		if statusAtHook != models.UploadStatusCompleted {
			t.Fatalf("纯上传清理钩子触发时任务尚未持久化完成：status=%s", statusAtHook.String())
		}
	})

	t.Run("unbound_strm_enqueues_zero_sync_path_id_and_notifies", func(t *testing.T) {
		setupTransferTestDB(t)
		account := &models.Account{Name: "115-unbound", SourceType: models.SourceType115}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		watchRoot := t.TempDir()
		sourceFile := filepath.Join(watchRoot, "movie.mkv")
		if err := os.WriteFile(sourceFile, []byte("unbound-video"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(sourceFile)
		if err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			AccountId:           account.ID,
			SourceType:          models.SourceType115,
			Enabled:             true,
			MonitorPath:         watchRoot,
			RemoteRootPath:      "/remote/unbound",
			RemoteRootId:        "cid-unbound",
			StrmEnabled:         true,
			LocalStrmPath:       t.TempDir(),
			StrmBaseURL:         "http://127.0.0.1:12333",
			RefreshMediaServers: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		scopeHash := models.BuildDirectoryUploadScopeHash(rule)
		fp := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			AccountId:             account.ID,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			SourceType:            models.SourceType115,
			LocalFullPath:         sourceFile,
			RelativePath:          "movie.mkv",
			SourceFingerprint:     fp,
			RemoteFullPath:        "/remote/unbound/movie.mkv",
			RemotePathId:          "cid-unbound",
			FileName:              "movie.mkv",
			FileSize:              info.Size(),
			LocalMtime:            info.ModTime().UTC().UnixMilli(),
			LocalMtimeNs:          info.ModTime().UnixNano(),
			Status:                models.UploadStatusPending,
			SourceCleanupStatus:   models.UploadSourceCleanupStatusNone,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		processed := &models.DirectoryUploadProcessedFile{
			RuleId:            rule.ID,
			AccountId:         account.ID,
			ScopeHash:         scopeHash,
			SourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv"),
			RelativePath:      "movie.mkv",
			LocalFullPath:     sourceFile,
			SourceFingerprint: fp,
			FileSize:          info.Size(),
			LocalMtimeNs:      info.ModTime().UnixNano(),
			Result:            models.DirectoryUploadProcessedResultQueued,
			UploadTaskId:      task.ID,
		}
		if err := db.Db.Create(processed).Error; err != nil {
			t.Fatal(err)
		}

		SetUpload115RunnerForTesting(t, staticUpload115Runner{result: Upload115TaskResult{
			UploadResult:          models.UploadResultMultipartUploaded,
			CompletedRemoteFileId: "file-ub-1",
			CompletedPickCode:     "pick-ub-1",
			CompletedSize:         info.Size(),
			UploadedBytes:         info.Size(),
		}})

		var notified bool
		models.SetStrmGenerationEnqueueHook(func() { notified = true })
		t.Cleanup(func() { models.SetStrmGenerationEnqueueHook(nil) })

		ExecuteUploadTask(t.Context(), task)

		var strmTasks []models.StrmGenerationTask
		if err := db.Db.Where("upload_task_id = ?", task.ID).Find(&strmTasks).Error; err != nil {
			t.Fatal(err)
		}
		if len(strmTasks) != 1 {
			t.Fatalf("期望入队 1 条未绑定 STRM 任务，实际=%d", len(strmTasks))
		}
		st := strmTasks[0]
		if st.SyncPathId != 0 || st.DirectoryUploadRuleId == nil || *st.DirectoryUploadRuleId != rule.ID || !st.RefreshEmby || !notified {
			t.Fatalf("未绑定 STRM 任务或唤醒异常：task=%+v notified=%v", st, notified)
		}
	})
}

func TestUpload115SpeedSamplerMonotonicSubSecondAndProtections(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	const twoMiB = int64(2 * 1024 * 1024)
	const tenMiBPerSec = int64(10 * 1024 * 1024)

	t.Run("sub_second_chunk_speed_accurate", func(t *testing.T) {
		sampler := newUpload115SpeedSamplerAt(base, 0)
		// 200ms 完成 2 MiB 分片 -> ~10 MiB/s，不再同秒归零。
		got := sampler.sampleAt(base.Add(200*time.Millisecond), twoMiB, false)
		if got < tenMiBPerSec-1024 || got > tenMiBPerSec+1024 {
			t.Fatalf("亚秒分片速度 = %d B/s，期望约 %d B/s (10 MiB/s)", got, tenMiBPerSec)
		}
		// 同一秒内再过 200ms 完成下一个 2 MiB 分片仍准确输出 ~10 MiB/s。
		got2 := sampler.sampleAt(base.Add(400*time.Millisecond), 2*twoMiB, false)
		if got2 < tenMiBPerSec-1024 || got2 > tenMiBPerSec+1024 {
			t.Fatalf("同秒连续分片速度 = %d B/s，期望约 %d B/s", got2, tenMiBPerSec)
		}
	})

	t.Run("resumed_rebuilds_baseline_and_outputs_zero", func(t *testing.T) {
		sampler := newUpload115SpeedSamplerAt(base, 0)
		if got := sampler.sampleAt(base.Add(100*time.Millisecond), 10*twoMiB, true); got != 0 {
			t.Fatalf("Resumed=true 速度 = %d，期望重建基线输出 0", got)
		}
		// 续传基线之后 200ms 再上传 2 MiB，仅按增量计算 ~10 MiB/s，不得包含历史已传字节。
		got := sampler.sampleAt(base.Add(300*time.Millisecond), 11*twoMiB, false)
		if got < tenMiBPerSec-1024 || got > tenMiBPerSec+1024 {
			t.Fatalf("续传后增量速度 = %d B/s，期望约 %d B/s", got, tenMiBPerSec)
		}
	})

	t.Run("negative_delta_and_zero_interval_protection", func(t *testing.T) {
		sampler := newUpload115SpeedSamplerAt(base, 0)
		first := sampler.sampleAt(base.Add(200*time.Millisecond), twoMiB, false)
		if first <= 0 {
			t.Fatalf("首次有效采样速度 = %d，期望 > 0", first)
		}
		// 零间隔与亚毫秒间隔：不除零、不重置基线，返回上一次有效速度。
		if got := sampler.sampleAt(base.Add(200*time.Millisecond), twoMiB+512*1024, false); got != first {
			t.Fatalf("零间隔采样速度 = %d，期望保持上一次速度 %d", got, first)
		}
		if got := sampler.sampleAt(base.Add(200*time.Millisecond+500*time.Microsecond), twoMiB+1024*1024, false); got != first {
			t.Fatalf("亚毫秒间隔采样速度 = %d，期望保持上一次速度 %d", got, first)
		}
		// 到达 200ms 有效窗口后按保留的基线累计字节计算：累计 +2 MiB / 200ms = ~10 MiB/s。
		afterShort := sampler.sampleAt(base.Add(400*time.Millisecond), 2*twoMiB, false)
		if afterShort < tenMiBPerSec-1024 || afterShort > tenMiBPerSec+1024 {
			t.Fatalf("极短间隔后累积窗口速度 = %d B/s，期望约 %d B/s", afterShort, tenMiBPerSec)
		}
		// 零增量返回 0。
		if got := sampler.sampleAt(base.Add(600*time.Millisecond), 2*twoMiB, false); got != 0 {
			t.Fatalf("零增量速度 = %d，期望 0", got)
		}
		// 负增量（如重启会话进度回退）重建基线并返回 0。
		if got := sampler.sampleAt(base.Add(800*time.Millisecond), 512*1024, false); got != 0 {
			t.Fatalf("负增量速度 = %d，期望重建基线输出 0", got)
		}
		// 负增量后以 512 KiB 为新基线继续计算：+1 MiB / 200ms = ~5 MiB/s。
		afterReset := sampler.sampleAt(base.Add(time.Second), 512*1024+1024*1024, false)
		const fiveMiBPerSec = int64(5 * 1024 * 1024)
		if afterReset < fiveMiBPerSec-1024 || afterReset > fiveMiBPerSec+1024 {
			t.Fatalf("负增量重建基线后速度 = %d B/s，期望约 %d B/s", afterReset, fiveMiBPerSec)
		}
		// nil 保护。
		var nilSampler *upload115SpeedSampler
		if got := nilSampler.sampleAt(base, twoMiB, false); got != 0 {
			t.Fatalf("nil sampler 速度 = %d，期望 0", got)
		}
	})
}

func TestBuildUpload115LocalFileInfoUsesMillisecondLocalSignature(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "sample.mkv")
	payload := []byte("millisecond-signature-payload")
	if err := os.WriteFile(filePath, payload, 0o600); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	targetTime := time.UnixMilli(1_700_000_123_456).UTC()
	if err := os.Chtimes(filePath, targetTime, targetTime); err != nil {
		t.Fatalf("设置测试文件 mtime 失败: %v", err)
	}
	stat, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取测试文件信息失败: %v", err)
	}
	wantMtimeMs := stat.ModTime().UTC().UnixMilli()
	if wantMtimeMs < 1_000_000_000_000 {
		t.Fatalf("stat mtime_ms = %d，期望 13 位 Unix 毫秒", wantMtimeMs)
	}

	info, err := BuildUpload115LocalFileInfo(filePath, "")
	if err != nil {
		t.Fatalf("BuildUpload115LocalFileInfo() error = %v", err)
	}
	if info.LocalMtime != wantMtimeMs {
		t.Fatalf("LocalMtime = %d，期望 %d", info.LocalMtime, wantMtimeMs)
	}
	wantSig := fmt.Sprintf("%d:%d:%s:%s", int64(len(payload)), wantMtimeMs, info.FileSha1, info.Preid)
	if info.LocalSignature != wantSig {
		t.Fatalf("LocalSignature = %q，期望毫秒格式 %q", info.LocalSignature, wantSig)
	}
}

func TestUpload115SaveProgressUpdatesSpeedSamplerBeforeSessionSaveFailure(t *testing.T) {
	setupTransferTestDB(t)

	task := &models.DbUploadTask{
		Source:        models.UploadSourceDirectoryMonitor,
		SourceType:    models.SourceType115,
		AccountId:     1,
		FileName:      "resumed.mkv",
		LocalFullPath: "/watch/resumed.mkv",
		FileSize:      120 * 1024 * 1024,
		Status:        models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	session := &models.UploadSession{
		UploadTaskId: task.ID,
		AccountId:    1,
		Status:       models.UploadSessionStatusMultipart,
		ResumeState:  models.UploadResumeStateResumedSession,
		UploadId:     "upload-resume-err",
	}
	if err := session.Save(); err != nil {
		t.Fatalf("创建上传会话失败: %v", err)
	}

	const callbackName = "test:fail_first_upload_session_save"
	failedOnce := false
	if err := db.Db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if !failedOnce && tx.Statement != nil && tx.Statement.Table == "upload_sessions" {
			failedOnce = true
			tx.AddError(errors.New("transient upload_sessions write failure"))
		}
	}); err != nil {
		t.Fatalf("注册 GORM 回调失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Db.Callback().Update().Remove(callbackName)
	})

	const resumedBytes = int64(100 * 1024 * 1024)
	const nextChunkBytes = int64(2 * 1024 * 1024)
	sampler := newUpload115SpeedSamplerAt(time.Now().Add(-500*time.Millisecond), 0)

	// 首次 Resumed=true 回调恰好遇到 session.Save() 瞬时写失败提前返回，sampler 基线必须仍已重置为 resumedBytes。
	save115UploadProgress(task, session, v115open.OSSMultipartProgress{
		UploadId:      "upload-resume-err",
		PartSize:      nextChunkBytes,
		TotalParts:    60,
		UploadedBytes: resumedBytes,
		UploadedParts: 50,
		Resumed:       true,
	}, sampler)

	if !failedOnce {
		t.Fatal("期望首次 session.Save() 触发注入的瞬时失败")
	}
	if sampler.lastBytes != resumedBytes {
		t.Fatalf("session.Save() 失败后 sampler.lastBytes = %d，期望已重置为续传字节 %d", sampler.lastBytes, resumedBytes)
	}

	// 将采样基准前移 500ms 后触发下一次非 resumed 回调：仅计算 +2 MiB / 0.5s ≈ 4 MiB/s，不得把 100 MiB 历史字节算成 ~204 MiB/s。
	sampler.lastSampleAt = time.Now().Add(-500 * time.Millisecond)
	save115UploadProgress(task, session, v115open.OSSMultipartProgress{
		UploadId:      "upload-resume-err",
		PartSize:      nextChunkBytes,
		TotalParts:    60,
		UploadedBytes: resumedBytes + nextChunkBytes,
		UploadedParts: 51,
		Resumed:       false,
	}, sampler)

	const maxExpectedSpeed = int64(20 * 1024 * 1024) // 20 MiB/s 上限，远低于虚高值 ~204 MiB/s
	if task.UploadSpeedBytes <= 0 || task.UploadSpeedBytes > maxExpectedSpeed {
		t.Fatalf("续传写失败恢复后的上传速度 = %d B/s，期望落在 (0, %d] B/s（约 4 MiB/s），禁止计入历史续传字节", task.UploadSpeedBytes, maxExpectedSpeed)
	}
}

func TestUpload115RapidWaitReinitDoesNotResendStaleSignCredentials(t *testing.T) {
	setupTransferTestDB(t)
	localPath := filepath.Join(t.TempDir(), "movie.mkv")
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	if err := os.WriteFile(localPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := BuildUpload115LocalFileInfo(localPath, "movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	wantInitialSignVal, err := v115open.SignValueForRange(localPath, "0-15")
	if err != nil {
		t.Fatal(err)
	}

	task := &models.DbUploadTask{
		Source:         models.UploadSourceDirectoryMonitor,
		SourceType:     models.SourceType115,
		AccountId:      901,
		FileName:       info.FileName,
		LocalFullPath:  localPath,
		RemotePathId:   "parent-901",
		RemoteFullPath: "/remote/movie.mkv",
		Status:         models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	session := &models.UploadSession{
		UploadTaskId: task.ID,
		AccountId:    task.AccountId,
		ParentFileId: task.RemotePathId,
		Status:       models.UploadSessionStatusInit,
	}
	if err := session.Save(); err != nil {
		t.Fatal(err)
	}

	initCalls := 0
	client := v115open.NewClient(901, "", "test-token", "")
	client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		var resp any
		switch req.URL.Path {
		case "/open/upload/init":
			initCalls++
			signKey := req.Form.Get("sign_key")
			signVal := req.Form.Get("sign_val")
			switch initCalls {
			case 1:
				if signKey != "" || signVal != "" {
					return nil, fmt.Errorf("首次 init 不应携带签名：sign_key=%q sign_val=%q", signKey, signVal)
				}
				resp = map[string]any{
					"state": true,
					"code":  0,
					"data": map[string]any{
						"status":     v115open.UploadInitStatusNeedSign,
						"sign_key":   "initial-sign-key",
						"sign_check": "0-15",
					},
				}
			case 2:
				if signKey != "initial-sign-key" || signVal != wantInitialSignVal {
					return nil, fmt.Errorf("首次二次认证签名不匹配：sign_key=%q sign_val=%q want=%q", signKey, signVal, wantInitialSignVal)
				}
				resp = map[string]any{
					"state": true,
					"code":  0,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "wait-pick",
						"bucket":    "bucket-1",
						"object":    "object-1",
					},
				}
			case 3:
				if signKey != "" || signVal != "" {
					return nil, fmt.Errorf("秒传等待 re-init 不得重发旧 sign_key/sign_val：sign_key=%q sign_val=%q", signKey, signVal)
				}
				resp = map[string]any{
					"state": true,
					"code":  0,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusRapidUploaded,
						"file_id":   "rapid-file-1",
						"pick_code": "rapid-pick-1",
					},
				}
			default:
				return nil, fmt.Errorf("意外的多余 init 调用：%d", initCalls)
			}
		case "/open/folder/get_info":
			resp = map[string]any{
				"state": true,
				"code":  0,
				"data": v115open.FileDetail{
					FileId:       "rapid-file-1",
					PickCode:     "rapid-pick-1",
					Sha1:         info.FileSha1,
					FileSizeByte: info.FileSize,
					Utime:        "1700000000",
				},
			}
		default:
			return nil, fmt.Errorf("意外的请求：%s %s", req.Method, req.URL.Path)
		}
		body, err := json.Marshal(resp)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    req,
		}, nil
	}))

	policy := v115open.RapidUploadWaitPolicy{
		Enabled:  true,
		Timeout:  500 * time.Millisecond,
		Interval: 10 * time.Millisecond,
	}
	result, err := (Open115UploadRunner{}).uploadByInit(t.Context(), task, client, session, info, policy)
	if err != nil {
		t.Fatalf("uploadByInit 失败: %v", err)
	}
	if initCalls != 3 {
		t.Fatalf("init 调用次数 = %d，期望 3", initCalls)
	}
	if result.UploadResult != models.UploadResultRapidUpload || result.CompletedRemoteFileId != "rapid-file-1" || result.CompletedPickCode != "rapid-pick-1" {
		t.Fatalf("秒传结果异常: %+v", result)
	}
}

func TestUpload115RapidWaitReinitHandlesNeedSignAndFinishesRapidUpload(t *testing.T) {
	setupTransferTestDB(t)
	localPath := filepath.Join(t.TempDir(), "movie_wait_sign.mkv")
	payload := []byte("abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-extra-bytes")
	if err := os.WriteFile(localPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := BuildUpload115LocalFileInfo(localPath, "movie_wait_sign.mkv")
	if err != nil {
		t.Fatal(err)
	}
	wantWaitSignVal, err := v115open.SignValueForRange(localPath, "10-41")
	if err != nil {
		t.Fatal(err)
	}

	task := &models.DbUploadTask{
		Source:         models.UploadSourceDirectoryMonitor,
		SourceType:     models.SourceType115,
		AccountId:      902,
		FileName:       info.FileName,
		LocalFullPath:  localPath,
		RemotePathId:   "parent-902",
		RemoteFullPath: "/remote/movie_wait_sign.mkv",
		Status:         models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	session := &models.UploadSession{
		UploadTaskId: task.ID,
		AccountId:    task.AccountId,
		ParentFileId: task.RemotePathId,
		Status:       models.UploadSessionStatusInit,
	}
	if err := session.Save(); err != nil {
		t.Fatal(err)
	}

	initCalls := 0
	client := v115open.NewClient(902, "", "test-token", "")
	client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		var resp any
		switch req.URL.Path {
		case "/open/upload/init":
			initCalls++
			signKey := req.Form.Get("sign_key")
			signVal := req.Form.Get("sign_val")
			switch initCalls {
			case 1:
				if signKey != "" || signVal != "" {
					return nil, fmt.Errorf("首次 init 不应携带签名：sign_key=%q sign_val=%q", signKey, signVal)
				}
				resp = map[string]any{
					"state": true,
					"code":  0,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusNeedUpload,
						"pick_code": "wait-pick-2",
						"bucket":    "bucket-2",
						"object":    "object-2",
					},
				}
			case 2:
				if signKey != "" || signVal != "" {
					return nil, fmt.Errorf("等待期间首次 re-init 不应携带旧签名：sign_key=%q sign_val=%q", signKey, signVal)
				}
				resp = map[string]any{
					"state": true,
					"code":  0,
					"data": map[string]any{
						"status":     v115open.UploadInitStatusNeedSign,
						"sign_key":   "wait-sign-key",
						"sign_check": "10-41",
					},
				}
			case 3:
				if signKey != "wait-sign-key" || signVal != wantWaitSignVal {
					return nil, fmt.Errorf("等待期间二次认证签名不匹配：sign_key=%q sign_val=%q want=%q", signKey, signVal, wantWaitSignVal)
				}
				resp = map[string]any{
					"state": true,
					"code":  0,
					"data": map[string]any{
						"status":    v115open.UploadInitStatusRapidUploaded,
						"file_id":   "rapid-file-2",
						"pick_code": "rapid-pick-2",
					},
				}
			default:
				return nil, fmt.Errorf("意外的多余 init 调用：%d", initCalls)
			}
		case "/open/folder/get_info":
			resp = map[string]any{
				"state": true,
				"code":  0,
				"data": v115open.FileDetail{
					FileId:       "rapid-file-2",
					PickCode:     "rapid-pick-2",
					Sha1:         info.FileSha1,
					FileSizeByte: info.FileSize,
					Utime:        "1700000100",
				},
			}
		default:
			return nil, fmt.Errorf("意外的请求：%s %s", req.Method, req.URL.Path)
		}
		body, err := json.Marshal(resp)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    req,
		}, nil
	}))

	policy := v115open.RapidUploadWaitPolicy{
		Enabled:  true,
		Timeout:  500 * time.Millisecond,
		Interval: 10 * time.Millisecond,
	}
	result, err := (Open115UploadRunner{}).uploadByInit(t.Context(), task, client, session, info, policy)
	if err != nil {
		t.Fatalf("秒传等待遇到 status=7 二次认证应成功完成秒传，实际错误: %v", err)
	}
	if initCalls != 3 {
		t.Fatalf("init 调用次数 = %d，期望 3", initCalls)
	}
	if result.UploadResult != models.UploadResultRapidUpload || result.CompletedRemoteFileId != "rapid-file-2" || result.CompletedPickCode != "rapid-pick-2" {
		t.Fatalf("秒传结果异常: %+v", result)
	}
}

func TestUpload115ReplaceConflictOverridesSkipUploadAfterRapidWaitTimeout(t *testing.T) {
	setupTransferTestDB(t)
	localPath := filepath.Join(t.TempDir(), "replaced.mkv")
	if err := os.WriteFile(localPath, []byte("replaced-115-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := BuildUpload115LocalFileInfo(localPath, "replaced.mkv")
	if err != nil {
		t.Fatal(err)
	}
	task := &models.DbUploadTask{
		Source:               models.UploadSourceDirectoryMonitor,
		SourceType:           models.SourceType115,
		AccountId:            903,
		FileName:             info.FileName,
		LocalFullPath:        localPath,
		RemotePathId:         "parent-903",
		RemoteFullPath:       "/remote/replaced.mkv",
		ReplacedRemoteFileId: "deleted-old-remote-id",
		Status:               models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	session := &models.UploadSession{
		UploadTaskId: task.ID,
		AccountId:    task.AccountId,
		ParentFileId: task.RemotePathId,
		Status:       models.UploadSessionStatusInit,
	}
	if err := session.Save(); err != nil {
		t.Fatal(err)
	}

	var tokenCalls int
	client := v115open.NewClient(903, "", "test-token", "")
	client.SetTransport(upload115StubTransport(func(req *http.Request) (*http.Response, error) {
		var resp any
		switch req.URL.Path {
		case "/open/upload/init":
			resp = map[string]any{
				"state": true,
				"code":  0,
				"data": map[string]any{
					"status":    v115open.UploadInitStatusNeedUpload,
					"pick_code": "pick-903",
					"bucket":    "bucket-903",
					"object":    "object-903",
				},
			}
		case "/open/upload/get_token":
			tokenCalls++
			// 到达真实 OSS 分片上传阶段即证明未跳过上传，返回可控错误结束用例。
			resp = map[string]any{"state": false, "code": 500, "message": "stop_at_real_upload"}
		default:
			return nil, fmt.Errorf("意外请求：%s %s", req.Method, req.URL.Path)
		}
		body, err := json.Marshal(resp)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    req,
		}, nil
	}))

	policy := v115open.RapidUploadWaitPolicy{
		Enabled:    true,
		SkipUpload: true,
		Timeout:    25 * time.Millisecond,
		Interval:   10 * time.Millisecond,
	}
	result, err := (Open115UploadRunner{}).uploadByInit(t.Context(), task, client, session, info, policy)
	if result.UploadResult == models.UploadResultSkippedAfterRapidWait {
		t.Fatal("已删除远端旧文件的覆盖任务严禁在秒传超时后跳过上传")
	}
	if err == nil || tokenCalls == 0 {
		t.Fatalf("期望继续进入真实 OSS 上传获取凭证，tokenCalls=%d err=%v result=%+v", tokenCalls, err, result)
	}
}

func TestPrepare115UploadSessionUpgradesLegacySecondPrecisionSignature(t *testing.T) {
	setupTransferTestDB(t)
	localPath := filepath.Join(t.TempDir(), "legacy-movie.mkv")
	if err := os.WriteFile(localPath, []byte("unchanged content for legacy checkpoint"), 0o600); err != nil {
		t.Fatal(err)
	}
	subsecondTime := time.Date(2026, 6, 15, 12, 30, 45, 456_000_000, time.UTC)
	if err := os.Chtimes(localPath, subsecondTime, subsecondTime); err != nil {
		t.Fatal(err)
	}
	info, err := BuildUpload115LocalFileInfo(localPath, "legacy-movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if info.LocalMtime%1000 == 0 {
		t.Skip("当前文件系统不支持亚秒 mtime 精度")
	}

	task := &models.DbUploadTask{
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceType115,
		AccountId:      904,
		FileName:       info.FileName,
		LocalFullPath:  localPath,
		RemotePathId:   "parent-904",
		RemoteFullPath: "/remote/legacy-movie.mkv",
		Status:         models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	legacySecMs := (info.LocalMtime / 1000) * 1000
	legacySig := fmt.Sprintf("%d:%d:%s:%s", info.FileSize, legacySecMs, info.FileSha1, info.Preid)
	origSession := &models.UploadSession{
		UploadTaskId:   task.ID,
		AccountId:      task.AccountId,
		LocalFullPath:  localPath,
		FileName:       info.FileName,
		FileSize:       info.FileSize,
		LocalMtime:     legacySecMs,
		LocalSignature: legacySig,
		FileSha1:       info.FileSha1,
		Preid:          info.Preid,
		ParentFileId:   task.RemotePathId,
		UploadId:       "oss-upload-id-904",
		UploadedBytes:  1024,
		UploadedParts:  1,
		Status:         models.UploadSessionStatusMultipart,
	}
	if err := origSession.Save(); err != nil {
		t.Fatal(err)
	}

	resumed, err := prepare115UploadSession(task, info)
	if err != nil {
		t.Fatalf("prepare115UploadSession 失败：%v", err)
	}
	if resumed.UploadId != "oss-upload-id-904" || resumed.UploadedParts != 1 || resumed.ResumeState != models.UploadResumeStateResumedSession {
		t.Fatalf("应保留已有 OSS 断点继续续传：%+v", resumed)
	}
	if resumed.LocalMtime != info.LocalMtime || resumed.LocalSignature != info.LocalSignature {
		t.Fatalf("会话签名未升级为精确毫秒：mtime=%d want=%d sig=%s", resumed.LocalMtime, info.LocalMtime, resumed.LocalSignature)
	}

	// 同秒但内容已变更（SHA1 不同）时仍必须废弃断点，绝不能误复用。
	if err := os.WriteFile(localPath, []byte("MUTATED!! content for legacy checkpoint"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(localPath, subsecondTime, subsecondTime); err != nil {
		t.Fatal(err)
	}
	mutatedInfo, err := BuildUpload115LocalFileInfo(localPath, "legacy-movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if tryUpgradeLegacySecondPrecisionSession(&models.UploadSession{
		FileSize:       info.FileSize,
		LocalMtime:     legacySecMs,
		LocalSignature: legacySig,
		FileSha1:       info.FileSha1,
		Preid:          info.Preid,
	}, mutatedInfo) {
		t.Fatal("文件内容变化时严禁兼容升级旧整秒签名")
	}
}
