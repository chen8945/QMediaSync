package transfer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"

	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// Upload115LocalFileInfo 保存 115 上传前计算好的本地文件摘要与签名信息。
type Upload115LocalFileInfo struct {
	FileName       string
	FileSize       int64
	LocalMtime     int64
	LocalSignature string
	FileSha1       string
	Preid          string
}

// Upload115TaskResult 保存单次 115 上传执行完成后的远端结果与进度摘要。
type Upload115TaskResult struct {
	UploadResult          models.UploadResult
	ResumeState           models.UploadResumeState
	UploadedBytes         int64
	TotalParts            int
	UploadedParts         int
	CompletedRemoteFileId string
	CompletedPickCode     string
	CompletedParentId     string
	CompletedSha1         string
	RemoteSha1            string
	CompletedSize         int64
	CompletedMtime        int64
	RapidWaitDeferred     bool
}

type rapidWaitScheduler interface {
	now() time.Time
	peekRapidWaitState(taskID uint) (uploadRapidWaitCooldownState, bool)
	scheduleRapidWaitCooldownIf(taskID uint, state uploadRapidWaitCooldownState, allow func() bool) bool
	clearRapidWaitCooldown(taskID uint)
}

// Upload115Runner 定义 115 上传执行器接口，支持在测试中注入受控替身。
type Upload115Runner interface {
	Upload(context.Context, *models.DbUploadTask, *v115open.OpenClient) (Upload115TaskResult, error)
}

// Open115UploadRunner 实现 115 开放平台的远端查重、秒传等待、断点续传与 OSS 分片上传。
type Open115UploadRunner struct{}

type testingCleanup interface {
	Cleanup(func())
}

var currentUpload115Runner Upload115Runner = Open115UploadRunner{}

var get115FileDetailByCid = func(ctx context.Context, client *v115open.OpenClient, fileID string) (*v115open.FileDetail, error) {
	if client == nil {
		return nil, errors.New("115 客户端为空")
	}
	return client.GetFsDetailByCid(ctx, fileID)
}

var upload115MultipartWithResult = func(ctx context.Context, client *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
	if client == nil {
		return v115open.OSSMultipartUploadResult{}, errors.New("115 客户端为空")
	}
	return client.UploadMultipartWithResult(ctx, input)
}

// Get115FileDetailByCid 查询 115 文件详情，保留测试替身入口供上传与收尾复用。
func Get115FileDetailByCid(ctx context.Context, client *v115open.OpenClient, fileID string) (*v115open.FileDetail, error) {
	return get115FileDetailByCid(ctx, client, fileID)
}

// Upload115MultipartWithResult 执行 115 OSS 分片上传，保留测试替身入口供上传逻辑复用。
func Upload115MultipartWithResult(ctx context.Context, client *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
	return upload115MultipartWithResult(ctx, client, input)
}

// ApplyUpload115TaskResult 将 115 上传执行结果回填到上传任务实体及展示字段。
func ApplyUpload115TaskResult(task *models.DbUploadTask, result Upload115TaskResult) {
	if task == nil {
		return
	}
	if result.UploadResult == "" {
		result.UploadResult = models.UploadResultUnknown
	}
	task.UploadResult = result.UploadResult
	if result.ResumeState != "" {
		task.ResumeState = result.ResumeState
	}
	if result.UploadedBytes > 0 {
		task.UploadedBytes = result.UploadedBytes
	}
	task.TotalParts = result.TotalParts
	task.UploadedParts = result.UploadedParts
	task.RemoteFileId = result.CompletedRemoteFileId
	task.RemotePickCode = result.CompletedPickCode
	task.RemoteSha1 = result.RemoteSha1
	if result.CompletedSize > 0 {
		task.FileSize = result.CompletedSize
	}
	task.UploadPhase = ""
	task.ApplyUploadQueueDisplayFields(nil)
}

// SetUpload115RunnerForTesting 临时替换 115 上传执行器，并在测试结束时自动恢复。
func SetUpload115RunnerForTesting(t testingCleanup, runner Upload115Runner) {
	oldRunner := currentUpload115Runner
	currentUpload115Runner = runner
	t.Cleanup(func() {
		currentUpload115Runner = oldRunner
	})
}

// Upload 执行完整的 115 单文件上传流程（查重、检查父目录、会话续传/初始化、秒传等待、OSS 分片与回调校验）。
func (runner Open115UploadRunner) Upload(ctx context.Context, task *models.DbUploadTask, client *v115open.OpenClient) (Upload115TaskResult, error) {
	return runner.uploadWithScheduler(ctx, task, client, nil)
}

func (runner Open115UploadRunner) uploadWithScheduler(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	scheduler rapidWaitScheduler,
) (Upload115TaskResult, error) {
	if task == nil {
		return Upload115TaskResult{}, errors.New("上传任务为空")
	}
	if client == nil {
		return Upload115TaskResult{}, errors.New("115 客户端为空")
	}
	settings := configsettings.GetThreadSettingsSnapshot()
	if taskSettings := task.UploadSettings(); taskSettings != nil {
		settings = *taskSettings
	}
	policy := UploadRapidWaitPolicy(settings)

	// 队列非阻塞秒传等待唤醒快路径：文件 (size, mtime_ms) 与父目录未变时，复用 session 中的 SHA1/preid，
	// 跳过全盘重哈希以及重复的 GetFsDetailByPath/GetFsDetailByCid，直接执行单次 UploadInit 复查。
	if scheduler != nil && task.ID > 0 && db.Db != nil {
		if existing, err := models.GetUploadSessionByUploadTaskId(task.ID); err == nil &&
			existing != nil &&
			existing.Status == models.UploadSessionStatusRapidWaiting &&
			existing.ParentFileId == task.RemotePathId {
			if info, ok := tryReuseRapidWaitingLocalFileInfo(task, existing); ok {
				return runner.resumeDeferredRapidWait(ctx, task, client, existing, info, policy, scheduler)
			}
		}
	}

	info, err := BuildUpload115LocalFileInfo(task.LocalFullPath, task.FileName)
	if err != nil {
		return Upload115TaskResult{}, err
	}
	task.FileName = info.FileName
	task.FileSize = info.FileSize
	task.LocalMtime = info.LocalMtime
	publish115UploadPhase(task, nil, models.UploadPhaseCheckingRemote)

	if result, ok := runner.findExistingRemoteFile(ctx, task, client, info); ok {
		return result, nil
	}

	parentDetail, err := client.GetFsDetailByCid(ctx, task.RemotePathId)
	if err != nil {
		return Upload115TaskResult{}, fmt.Errorf("115 检查父目录 %s 失败：%w", task.RemotePathId, err)
	}
	if parentDetail.FileId == "" {
		return Upload115TaskResult{}, fmt.Errorf("115 检查父目录 %s 失败：返回空文件 ID", task.RemotePathId)
	}

	session, err := prepare115UploadSession(task, info)
	if err != nil {
		return Upload115TaskResult{}, err
	}

	if session.ResumeState == models.UploadResumeStateResumedSession && session.UploadId != "" && session.PickCode != "" {
		resumeResult, resumeErr := client.UploadResume(ctx, session.PickCode, info.FileSize, task.RemotePathId, info.FileSha1)
		if errors.Is(resumeErr, context.Canceled) || errors.Is(resumeErr, context.DeadlineExceeded) {
			return Upload115TaskResult{}, resumeErr
		}
		if resumeErr == nil {
			apply115ResumeResultToSession(session, resumeResult)
			if err := session.Save(); err != nil {
				return Upload115TaskResult{}, fmt.Errorf("保存 115 续传调度信息失败：%w", err)
			}
			return runner.UploadMultipart(ctx, task, client, session, info)
		}
		helpers.V115Log.Warnf("115 续传调度失败，将重新初始化上传任务 %d：错误类型=%T", task.ID, resumeErr)
		mark115SessionRestarted(task, session, resumeErr)
	}

	return runner.uploadByInitWithScheduler(ctx, task, client, session, info, policy, scheduler)
}

func (runner Open115UploadRunner) findExistingRemoteFile(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	info Upload115LocalFileInfo,
) (Upload115TaskResult, bool) {
	if strings.TrimSpace(task.RemoteFullPath) == "" {
		return Upload115TaskResult{}, false
	}
	detail, err := client.GetFsDetailByPath(ctx, task.RemoteFullPath)
	if err != nil || detail == nil || detail.FileId == "" {
		return Upload115TaskResult{}, false
	}
	if detail.FileName != info.FileName || task.RemotePathId != "" &&
		(len(detail.Paths) == 0 || detail.Paths[len(detail.Paths)-1].FileId != task.RemotePathId) {
		return Upload115TaskResult{}, false
	}
	sameSHA1 := strings.EqualFold(detail.Sha1, info.FileSha1)
	sameSize := detail.FileSizeByte == info.FileSize
	if !sameSHA1 || !sameSize {
		return Upload115TaskResult{}, false
	}
	mtime := helpers.UnixSecondsToMillis(max(detail.ModifiedAt(), 0))
	return Upload115TaskResult{
		UploadResult:          models.UploadResultRemoteExists,
		ResumeState:           models.UploadResumeStateNone,
		UploadedBytes:         info.FileSize,
		CompletedRemoteFileId: detail.FileId,
		CompletedPickCode:     detail.PickCode,
		CompletedParentId:     task.RemotePathId,
		CompletedSha1:         detail.Sha1,
		RemoteSha1:            detail.Sha1,
		CompletedSize:         detail.FileSizeByte,
		CompletedMtime:        mtime,
	}, true
}

func init115WithSecondarySign(
	ctx context.Context,
	client *v115open.OpenClient,
	localFilePath string,
	session *models.UploadSession,
	baseRequest v115open.UploadInitRequest,
) (*v115open.UploadInitResult, error) {
	request := baseRequest
	request.SignKey = ""
	request.SignVal = ""
	initResult, err := client.UploadInit(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("上传初始化失败：%w", err)
	}
	if initResult == nil {
		return nil, errors.New("115 上传初始化返回空结果")
	}
	if initResult.Status == v115open.UploadInitStatusNeedSign {
		signVal, err := v115open.SignValueForRange(localFilePath, initResult.SignCheck)
		if err != nil {
			return nil, initResult.WithLogSecrets(err)
		}
		request.SignKey = initResult.SignKey
		request.SignVal = signVal
		if session != nil {
			session.SignKey = initResult.SignKey
			session.SignValSha1 = signVal
		}
		initResult, err = client.UploadInit(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("上传二次认证失败：%w", err)
		}
		if initResult == nil {
			return nil, errors.New("115 上传二次认证返回空结果")
		}
	}
	return initResult, nil
}

func tryReuseRapidWaitingLocalFileInfo(task *models.DbUploadTask, session *models.UploadSession) (Upload115LocalFileInfo, bool) {
	if task == nil || session == nil || session.FileSha1 == "" || session.Preid == "" || session.LocalMtime <= 0 {
		return Upload115LocalFileInfo{}, false
	}
	fileInfo, err := os.Stat(task.LocalFullPath)
	if err != nil || fileInfo.IsDir() {
		return Upload115LocalFileInfo{}, false
	}
	localMtime := fileInfo.ModTime().UTC().UnixMilli()
	if fileInfo.Size() != session.FileSize || localMtime != session.LocalMtime {
		return Upload115LocalFileInfo{}, false
	}
	fileName := task.FileName
	if strings.TrimSpace(fileName) == "" {
		fileName = fileInfo.Name()
	}
	localSignature := fmt.Sprintf("%d:%d:%s:%s", fileInfo.Size(), localMtime, session.FileSha1, session.Preid)
	if session.LocalSignature != "" && session.LocalSignature != localSignature {
		return Upload115LocalFileInfo{}, false
	}
	return Upload115LocalFileInfo{
		FileName:       fileName,
		FileSize:       fileInfo.Size(),
		LocalMtime:     localMtime,
		LocalSignature: localSignature,
		FileSha1:       session.FileSha1,
		Preid:          session.Preid,
	}, true
}

func (runner Open115UploadRunner) resumeDeferredRapidWait(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	session *models.UploadSession,
	info Upload115LocalFileInfo,
	policy v115open.RapidUploadWaitPolicy,
	scheduler rapidWaitScheduler,
) (Upload115TaskResult, error) {
	task.FileName = info.FileName
	task.FileSize = info.FileSize
	task.LocalMtime = info.LocalMtime
	task.ResumeState = session.ResumeState
	task.UploadedBytes = session.UploadedBytes
	task.RapidWaitAttempts = max(session.RapidWaitAttempts, 0)
	task.RapidWaitUntil = session.RapidWaitUntil

	// 若覆盖冲突策略已提前删除远端旧文件，等待结束后必须继续真实上传，禁止跳过导致远端文件丢失。
	if strings.TrimSpace(task.ReplacedRemoteFileId) != "" {
		policy.SkipUpload = false
	}

	baseRequest := v115open.UploadInitRequest{
		FileName:     info.FileName,
		FileSize:     info.FileSize,
		ParentFileId: task.RemotePathId,
		FileSha1:     info.FileSha1,
		Preid:        info.Preid,
		TopUpload:    "0",
	}

	// 热关闭秒传等待或策略不再允许等待时，立即退出冷却进入真实上传（若有有效调度直接分片，否则重新 init）。
	probeNeedUpload := &v115open.UploadInitResult{Status: v115open.UploadInitStatusNeedUpload}
	if !v115open.ShouldWaitForRapidUpload(probeNeedUpload, policy, info.FileSize) {
		if err := clearRapidWaitSessionAndTaskState(task, session); err != nil {
			return Upload115TaskResult{}, err
		}
		if hasUsableMultipartSchedule(session) {
			return runner.UploadMultipart(ctx, task, client, session, info)
		}
		return runner.uploadByInit(ctx, task, client, session, info, policy)
	}

	now := scheduler.now()
	priorState, hasPrior := scheduler.peekRapidWaitState(task.ID)
	hasTimeout := policy.Timeout > 0
	var deadline time.Time
	if hasTimeout {
		if hasPrior && priorState.hasTimeout {
			deadline = priorState.deadline
		} else if session.RapidWaitUntil > 0 {
			// 进程重启后内存无单调状态，按持久化截止时间折算剩余预算（以 policy.Timeout 封顶防壁钟回拨），
			// 已过期直接收口，避免重启后多发探测或在纯时长模式下无限续命。
			persistedRemaining := time.UnixMilli(session.RapidWaitUntil).Sub(now)
			if persistedRemaining <= 0 {
				deadline = now
			} else {
				deadline = now.Add(min(persistedRemaining, policy.Timeout))
			}
		} else {
			deadline = now.Add(policy.Timeout)
		}
	}
	isFinalProbe := hasPrior && priorState.isFinalProbe

	// 唤醒前若已达次数或总时长上限，直接结束等待（跳过或转分片上传）。
	if (policy.MaxAttempts > 0 && task.RapidWaitAttempts >= policy.MaxAttempts) ||
		(hasTimeout && !deadline.After(now)) {
		return runner.finishRapidWaitExhausted(ctx, task, client, session, info, policy)
	}

	// 进程重启后内存无单调冷却状态时，按持久化 last_init_at 与累计次数推算本轮剩余冷却，
	// 避免跳过未满间隔提前消耗秒传重试次数。
	if !hasPrior && session.LastInitAt > 0 {
		nominalStep := v115open.PlanNextRapidUploadWaitStep(policy, max(session.RapidWaitAttempts, 0), 0, false, 0)
		if nominalStep.Wait && nominalStep.SleepDuration > 0 {
			elapsed := max(time.Duration(0), now.Sub(time.UnixMilli(session.LastInitAt)))
			remainingCooldown := nominalStep.SleepDuration - elapsed
			if remainingCooldown > 0 {
				restoreStep := v115open.RapidUploadWaitStepPlan{
					Wait:          true,
					SleepDuration: remainingCooldown,
				}
				if hasTimeout {
					headroom := v115open.RapidUploadWaitFinalProbeHeadroom(policy.Timeout)
					maxSleep := deadline.Sub(now) - headroom
					if maxSleep <= 0 {
						restoreStep.SleepDuration = 0
						isFinalProbe = true
					} else if restoreStep.SleepDuration >= maxSleep {
						restoreStep.SleepDuration = maxSleep
						restoreStep.IsFinalProbe = true
					}
				}
				if restoreStep.SleepDuration > 0 {
					res, deferred, err := deferRapidWaitTask(task, session, scheduler, info.FileSize, deadline, hasTimeout, restoreStep)
					if err != nil || deferred {
						return res, err
					}
					if hasUsableMultipartSchedule(session) {
						return runner.UploadMultipart(ctx, task, client, session, info)
					}
					return runner.uploadByInit(ctx, task, client, session, info, policy)
				}
			}
		}
	}

	var remaining time.Duration
	if hasTimeout {
		remaining = deadline.Sub(now)
	}
	initResult, err, budgetTimedOut := v115open.InvokeRapidWaitReinit(
		ctx,
		remaining,
		hasTimeout,
		func(reinitCtx context.Context) (*v115open.UploadInitResult, error) {
			return init115WithSecondarySign(reinitCtx, client, task.LocalFullPath, session, baseRequest)
		},
	)
	if err != nil {
		// 父 ctx 取消或停机最高优先：保留数据库已持久化的 rapid_waiting 会话与 rapid_wait_until，
		// 避免停机还原为 pending 后重启丢失原有总预算、重算全盘哈希或并发复活已删除会话。
		if ctx.Err() != nil {
			return Upload115TaskResult{}, err
		}
		if budgetTimedOut {
			return runner.finishRapidWaitExhausted(ctx, task, client, session, info, policy)
		}
		session.RapidWaitUntil = 0
		task.RapidWaitUntil = 0
		session.Status = models.UploadSessionStatusFailed
		session.LastError = helpers.SafeLogError(err)
		_ = session.Save()
		persistRapidWaitTaskFields(task)
		return Upload115TaskResult{}, err
	}
	if initResult == nil {
		return Upload115TaskResult{}, errors.New("115 上传初始化返回空结果")
	}

	session.RapidWaitAttempts = max(session.RapidWaitAttempts, 0) + 1
	task.RapidWaitAttempts = session.RapidWaitAttempts
	apply115InitResultToSession(session, initResult)
	session.LastInitAt = scheduler.now().UTC().UnixMilli()

	switch initResult.Status {
	case v115open.UploadInitStatusRapidUploaded:
		if err := clearRapidWaitSessionAndTaskState(task, session); err != nil {
			return Upload115TaskResult{}, err
		}
		return runner.complete115RapidUpload(ctx, task, client, session, info, initResult)
	case v115open.UploadInitStatusNeedUpload:
		if (policy.MaxAttempts > 0 && session.RapidWaitAttempts >= policy.MaxAttempts) ||
			(hasTimeout && (isFinalProbe || !deadline.After(scheduler.now()))) {
			return runner.finishRapidWaitExhausted(ctx, task, client, session, info, policy)
		}
		var nextRemaining time.Duration
		if hasTimeout {
			nextRemaining = deadline.Sub(scheduler.now())
		}
		step := v115open.PlanNextRapidUploadWaitStep(
			policy,
			session.RapidWaitAttempts,
			nextRemaining,
			hasTimeout,
			v115open.DefaultRapidWaitJitterRatio(),
		)
		if !step.Wait {
			return runner.finishRapidWaitExhausted(ctx, task, client, session, info, policy)
		}
		// 复核当前全局快照：先快速避开冗余写库，再在 finalizeMu 锁内原子校验闭合 session.Save 期间的 TOCTOU。
		if !isRapidWaitStillEnabledNow(info.FileSize) {
			if err := clearRapidWaitSessionAndTaskState(task, session); err != nil {
				return Upload115TaskResult{}, err
			}
			return runner.UploadMultipart(ctx, task, client, session, info)
		}
		res, deferred, err := deferRapidWaitTask(task, session, scheduler, info.FileSize, deadline, hasTimeout, step)
		if err != nil || deferred {
			return res, err
		}
		return runner.UploadMultipart(ctx, task, client, session, info)
	default:
		session.RapidWaitUntil = 0
		task.RapidWaitUntil = 0
		persistRapidWaitTaskFields(task)
		return runner.handle115NonUploadInitStatus(session, initResult.Status)
	}
}

func (runner Open115UploadRunner) finishRapidWaitExhausted(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	session *models.UploadSession,
	info Upload115LocalFileInfo,
	policy v115open.RapidUploadWaitPolicy,
) (Upload115TaskResult, error) {
	if err := clearRapidWaitSessionAndTaskState(task, session); err != nil {
		return Upload115TaskResult{}, err
	}
	if policy.SkipUpload && (task == nil || strings.TrimSpace(task.ReplacedRemoteFileId) == "") {
		return Upload115TaskResult{
			UploadResult: models.UploadResultSkippedAfterRapidWait,
			ResumeState:  session.ResumeState,
		}, nil
	}
	if hasUsableMultipartSchedule(session) {
		return runner.UploadMultipart(ctx, task, client, session, info)
	}
	noWaitPolicy := policy
	noWaitPolicy.Enabled = false
	return runner.uploadByInit(ctx, task, client, session, info, noWaitPolicy)
}

func deferRapidWaitTask(
	task *models.DbUploadTask,
	session *models.UploadSession,
	scheduler rapidWaitScheduler,
	fileSize int64,
	deadline time.Time,
	hasTimeout bool,
	step v115open.RapidUploadWaitStepPlan,
) (Upload115TaskResult, bool, error) {
	session.Status = models.UploadSessionStatusRapidWaiting
	if hasTimeout {
		session.RapidWaitUntil = deadline.UTC().UnixMilli()
	} else {
		session.RapidWaitUntil = 0
	}
	if err := session.Save(); err != nil {
		return Upload115TaskResult{}, false, fmt.Errorf("保存秒传等待状态失败：%w", err)
	}
	task.ResumeState = session.ResumeState
	task.UploadedBytes = session.UploadedBytes

	// 在 worker 持 Queue.reserved[task.ID] 期间，经 finalizeMu 短锁内原子复核全局开关并登记冷却，
	// 与 SaveThreadSettings -> WakeUploadRapidWaitTasks 构成线性一致，彻底消除 session.Save 期间热关闭导致的漏唤醒。
	scheduled := scheduler.scheduleRapidWaitCooldownIf(task.ID, uploadRapidWaitCooldownState{
		nextAttemptAt: scheduler.now().Add(step.SleepDuration),
		deadline:      deadline,
		hasTimeout:    hasTimeout,
		isFinalProbe:  step.IsFinalProbe,
	}, func() bool {
		return isRapidWaitStillEnabledNow(fileSize)
	})
	if !scheduled {
		if err := clearRapidWaitSessionAndTaskState(task, session); err != nil {
			return Upload115TaskResult{}, false, err
		}
		return Upload115TaskResult{}, false, nil
	}
	returned, err := task.ReturnToPendingForRapidWait(session.RapidWaitAttempts, session.RapidWaitUntil)
	if err != nil {
		scheduler.clearRapidWaitCooldown(task.ID)
		return Upload115TaskResult{}, false, fmt.Errorf("将秒传等待任务退回待上传队列失败：%w", err)
	}
	if !returned {
		scheduler.clearRapidWaitCooldown(task.ID)
		// 任务在 UploadInit 期间已被并发取消或改态，必须清理刚刚由 session.Save 写回/复活的 rapid_waiting 会话行。
		if db.Db != nil {
			_ = db.Db.Where("upload_task_id = ? AND status = ?", task.ID, models.UploadSessionStatusRapidWaiting).
				Delete(&models.UploadSession{}).Error
		}
		return Upload115TaskResult{RapidWaitDeferred: true}, true, nil
	}
	return Upload115TaskResult{RapidWaitDeferred: true}, true, nil
}

func isRapidWaitStillEnabledNow(fileSize int64) bool {
	latestPolicy := UploadRapidWaitPolicy(configsettings.GetThreadSettingsSnapshot())
	return v115open.ShouldWaitForRapidUpload(
		&v115open.UploadInitResult{Status: v115open.UploadInitStatusNeedUpload},
		latestPolicy,
		fileSize,
	)
}

func hasUsableMultipartSchedule(session *models.UploadSession) bool {
	return session != nil &&
		strings.TrimSpace(session.Bucket) != "" &&
		strings.TrimSpace(session.Object) != "" &&
		strings.TrimSpace(session.Callback) != ""
}

func clearRapidWaitSessionAndTaskState(task *models.DbUploadTask, session *models.UploadSession) error {
	session.Status = models.UploadSessionStatusInit
	session.RapidWaitUntil = 0
	if err := session.Save(); err != nil {
		return fmt.Errorf("保存秒传等待结果失败：%w", err)
	}
	if task != nil {
		task.RapidWaitAttempts = session.RapidWaitAttempts
		task.RapidWaitUntil = 0
		task.UploadPhase = ""
		persistRapidWaitTaskFields(task)
	}
	return nil
}

func persistRapidWaitTaskFields(task *models.DbUploadTask) {
	if db.Db == nil || task == nil || task.ID == 0 {
		return
	}
	_ = db.Db.Model(task).Updates(map[string]any{
		"rapid_wait_attempts": task.RapidWaitAttempts,
		"rapid_wait_until":    task.RapidWaitUntil,
	}).Error
}

func (runner Open115UploadRunner) complete115RapidUpload(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	session *models.UploadSession,
	info Upload115LocalFileInfo,
	initResult *v115open.UploadInitResult,
) (Upload115TaskResult, error) {
	complete, err := Build115RapidUploadCompleteResult(ctx, client, task, info, initResult)
	if err != nil {
		session.Status = models.UploadSessionStatusFailed
		session.LastError = helpers.SafeLogError(err)
		_ = session.Save()
		return Upload115TaskResult{}, err
	}
	if err := session.MarkCompleted(complete); err != nil {
		return Upload115TaskResult{}, fmt.Errorf("保存秒传完成状态失败：%w", err)
	}
	return Upload115TaskResult{
		UploadResult:          models.UploadResultRapidUpload,
		ResumeState:           session.ResumeState,
		UploadedBytes:         info.FileSize,
		CompletedRemoteFileId: complete.FileId,
		CompletedPickCode:     complete.PickCode,
		CompletedParentId:     complete.ParentId,
		CompletedSha1:         complete.Sha1,
		RemoteSha1:            complete.RemoteSha1,
		CompletedSize:         complete.Size,
		CompletedMtime:        complete.Mtime,
	}, nil
}

func (runner Open115UploadRunner) handle115NonUploadInitStatus(session *models.UploadSession, status int) (Upload115TaskResult, error) {
	var err error
	switch status {
	case v115open.UploadInitStatusSignFailed:
		err = errors.New("签名验证后失败")
	case v115open.UploadInitStatusSignRejected:
		err = errors.New("签名认证失败")
	default:
		err = fmt.Errorf("未知的 115 上传初始化状态：%d", status)
	}
	session.Status = models.UploadSessionStatusFailed
	session.LastError = err.Error()
	_ = session.Save()
	return Upload115TaskResult{}, err
}

func (runner Open115UploadRunner) uploadByInit(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	session *models.UploadSession,
	info Upload115LocalFileInfo,
	policy v115open.RapidUploadWaitPolicy,
) (Upload115TaskResult, error) {
	return runner.uploadByInitWithScheduler(ctx, task, client, session, info, policy, nil)
}

func (runner Open115UploadRunner) uploadByInitWithScheduler(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	session *models.UploadSession,
	info Upload115LocalFileInfo,
	policy v115open.RapidUploadWaitPolicy,
	scheduler rapidWaitScheduler,
) (Upload115TaskResult, error) {
	baseRequest := v115open.UploadInitRequest{
		FileName:     info.FileName,
		FileSize:     info.FileSize,
		ParentFileId: task.RemotePathId,
		FileSha1:     info.FileSha1,
		Preid:        info.Preid,
		TopUpload:    "0",
	}
	initResult, err := init115WithSecondarySign(ctx, client, task.LocalFullPath, session, baseRequest)
	if err != nil {
		return Upload115TaskResult{}, err
	}
	apply115InitResultToSession(session, initResult)
	if scheduler != nil {
		session.LastInitAt = scheduler.now().UTC().UnixMilli()
	}
	if session.Status == models.UploadSessionStatusRapidWaiting {
		session.Status = models.UploadSessionStatusInit
	}
	if session.RapidWaitUntil != 0 {
		session.RapidWaitUntil = 0
		if task != nil {
			task.RapidWaitUntil = 0
		}
	}
	if err := session.Save(); err != nil {
		return Upload115TaskResult{}, fmt.Errorf("保存 115 初始化调度信息失败：%w", err)
	}

	// 若覆盖冲突策略已提前删除远端旧文件，等待结束后必须继续真实上传，禁止跳过导致远端文件丢失。
	if task != nil && strings.TrimSpace(task.ReplacedRemoteFileId) != "" {
		policy.SkipUpload = false
	}
	if v115open.ShouldWaitForRapidUpload(initResult, policy, info.FileSize) {
		initialAttempts := max(session.RapidWaitAttempts, 0)
		// 队列模式下采用非阻塞延迟重排：仅在首次不命中后登记冷却并退回 pending 释放并发名额。
		if scheduler != nil && task != nil && task.ID > 0 {
			now := scheduler.now()
			hasTimeout := policy.Timeout > 0
			var deadline time.Time
			if hasTimeout {
				deadline = now.Add(policy.Timeout)
			}
			step := v115open.PlanNextRapidUploadWaitStep(
				policy,
				initialAttempts,
				policy.Timeout,
				hasTimeout,
				v115open.DefaultRapidWaitJitterRatio(),
			)
			if !step.Wait {
				if step.SkipUpload && strings.TrimSpace(task.ReplacedRemoteFileId) == "" {
					return Upload115TaskResult{
						UploadResult: models.UploadResultSkippedAfterRapidWait,
						ResumeState:  session.ResumeState,
					}, nil
				}
			} else if isRapidWaitStillEnabledNow(info.FileSize) {
				res, deferred, err := deferRapidWaitTask(task, session, scheduler, info.FileSize, deadline, hasTimeout, step)
				if err != nil || deferred {
					return res, err
				}
			}
		} else {
			alreadyExhausted := policy.MaxAttempts > 0 && initialAttempts >= policy.MaxAttempts
			if !alreadyExhausted {
				session.Status = models.UploadSessionStatusRapidWaiting
				if policy.Timeout > 0 {
					session.RapidWaitUntil = time.Now().Add(policy.Timeout).UTC().UnixMilli()
				} else {
					session.RapidWaitUntil = 0
				}
				if err := session.Save(); err != nil {
					return Upload115TaskResult{}, fmt.Errorf("保存秒传等待状态失败：%w", err)
				}
				publish115UploadPhase(task, session, models.UploadPhaseRapidWaiting)
			}
			outcome, err := v115open.WaitForRapidUpload(ctx, initResult, policy, info.FileSize, func(ctx context.Context) (*v115open.UploadInitResult, error) {
				return init115WithSecondarySign(ctx, client, task.LocalFullPath, session, baseRequest)
			}, v115open.RapidUploadWaitOptions{
				InitialAttempts: initialAttempts,
				OnAttempt: func(totalAttempts int) {
					session.RapidWaitAttempts = totalAttempts
					task.RapidWaitAttempts = totalAttempts
					_ = session.Save()
					publish115UploadPhase(task, session, models.UploadPhaseRapidWaiting)
				},
			})
			session.RapidWaitUntil = 0
			task.RapidWaitUntil = 0
			session.RapidWaitAttempts = initialAttempts + outcome.Attempts
			task.RapidWaitAttempts = session.RapidWaitAttempts
			persistRapidWaitTaskFields(task)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					session.Status = models.UploadSessionStatusInit
				} else {
					session.Status = models.UploadSessionStatusFailed
					session.LastError = helpers.SafeLogError(err)
				}
				_ = session.Save()
				return Upload115TaskResult{}, err
			}
			initResult = outcome.Result
			session.Status = models.UploadSessionStatusInit
			apply115InitResultToSession(session, initResult)
			if err := session.Save(); err != nil {
				return Upload115TaskResult{}, fmt.Errorf("保存秒传等待结果失败：%w", err)
			}
			if outcome.TimedOut && outcome.SkipUpload && (task == nil || strings.TrimSpace(task.ReplacedRemoteFileId) == "") {
				return Upload115TaskResult{
					UploadResult: models.UploadResultSkippedAfterRapidWait,
					ResumeState:  session.ResumeState,
				}, nil
			}
		}
	}

	switch initResult.Status {
	case v115open.UploadInitStatusRapidUploaded:
		return runner.complete115RapidUpload(ctx, task, client, session, info, initResult)
	case v115open.UploadInitStatusNeedUpload:
		return runner.UploadMultipart(ctx, task, client, session, info)
	default:
		return runner.handle115NonUploadInitStatus(session, initResult.Status)
	}
}

// Build115RapidUploadCompleteResult 补全 115 秒传完成后的远端详情（含 mtime/sha1），非 STRM 同步场景允许兜底。
func Build115RapidUploadCompleteResult(
	ctx context.Context,
	client *v115open.OpenClient,
	task *models.DbUploadTask,
	info Upload115LocalFileInfo,
	initResult *v115open.UploadInitResult,
) (models.UploadSessionCompleteResult, error) {
	if initResult == nil || strings.TrimSpace(initResult.FileId) == "" {
		return models.UploadSessionCompleteResult{}, errors.New("115 秒传成功但返回空文件 ID")
	}
	fallback := fallback115RapidUploadCompleteResult(task, info, initResult)
	detail, err := Get115FileDetailByCid(ctx, client, initResult.FileId)
	if err != nil {
		if !rapidUploadRequiresRemoteDetail(task) {
			helpers.V115Log.Warnf("查询秒传文件详情失败，使用 init 返回兜底：file_id=%s, 错误类型=%T", initResult.FileId, err)
			return fallback, nil
		}
		return models.UploadSessionCompleteResult{}, fmt.Errorf("查询秒传文件详情失败：%w", err)
	}
	if detail == nil || strings.TrimSpace(detail.FileId) == "" {
		if !rapidUploadRequiresRemoteDetail(task) {
			helpers.V115Log.Warnf("查询秒传文件详情返回空文件 ID，使用 init 返回兜底：file_id=%s", initResult.FileId)
			return fallback, nil
		}
		return models.UploadSessionCompleteResult{}, errors.New("查询秒传文件详情失败：返回空文件 ID")
	}
	pickCode := strings.TrimSpace(detail.PickCode)
	if pickCode == "" {
		pickCode = fallback.PickCode
	}
	remoteSha1 := strings.TrimSpace(detail.Sha1)
	sha1 := remoteSha1
	if sha1 == "" {
		sha1 = fallback.Sha1
	}
	size := detail.FileSizeByte
	if size == 0 {
		size = fallback.Size
	}
	mtime := helpers.UnixSecondsToMillis(max(detail.ModifiedAt(), 0))
	return models.UploadSessionCompleteResult{
		FileId:     strings.TrimSpace(detail.FileId),
		PickCode:   pickCode,
		ParentId:   fallback.ParentId,
		Sha1:       sha1,
		RemoteSha1: remoteSha1,
		Size:       size,
		Mtime:      mtime,
	}, nil
}

func fallback115RapidUploadCompleteResult(task *models.DbUploadTask, info Upload115LocalFileInfo, initResult *v115open.UploadInitResult) models.UploadSessionCompleteResult {
	parentID := ""
	if task != nil {
		parentID = task.RemotePathId
	}
	result := models.UploadSessionCompleteResult{
		ParentId: parentID,
		Sha1:     info.FileSha1,
		Size:     info.FileSize,
	}
	if initResult != nil {
		result.FileId = strings.TrimSpace(initResult.FileId)
		result.PickCode = strings.TrimSpace(initResult.PickCode)
	}
	return result
}

func rapidUploadRequiresRemoteDetail(task *models.DbUploadTask) bool {
	return task != nil && task.Source == models.UploadSourceStrm
}

// UploadMultipart 执行 OSS 分片上传、失效 checkpoint 重试与 115 业务 callback 校验。
func (runner Open115UploadRunner) UploadMultipart(
	ctx context.Context,
	task *models.DbUploadTask,
	client *v115open.OpenClient,
	session *models.UploadSession,
	info Upload115LocalFileInfo,
) (Upload115TaskResult, error) {
	session.Status = models.UploadSessionStatusMultipart
	if err := session.Save(); err != nil {
		return Upload115TaskResult{}, fmt.Errorf("保存 multipart 状态失败：%w", err)
	}
	publish115UploadPhase(task, session, models.UploadPhaseMultipartUploading)

	speedSampler := newUpload115SpeedSampler(session.UploadedBytes)
	ossResult, err := Upload115MultipartWithResult(ctx, client, v115open.UploadMultipartInput{
		ParentID:    session.ParentFileId,
		Bucket:      session.Bucket,
		Object:      session.Object,
		Callback:    session.Callback,
		CallbackVar: session.CallbackVar,
		FilePath:    task.LocalFullPath,
		FileSize:    info.FileSize,
		UploadId:    session.UploadId,
		PartSize:    session.PartSize,
		OnProgress: func(progress v115open.OSSMultipartProgress) {
			save115UploadProgress(task, session, progress, speedSampler)
		},
	})
	if err != nil &&
		IsOSSCheckpointInvalidError(err) &&
		session.ResumeState == models.UploadResumeStateResumedSession &&
		strings.TrimSpace(session.UploadId) != "" {
		helpers.V115Log.Warnf("OSS multipart checkpoint 失效，清空 upload_id 后重新开始上传任务 %d：错误类型=%T", task.ID, err)
		mark115SessionRestarted(task, session, err)
		publish115UploadPhase(task, session, models.UploadPhaseMultipartUploading)
		speedSampler = newUpload115SpeedSampler(0)
		ossResult, err = Upload115MultipartWithResult(ctx, client, v115open.UploadMultipartInput{
			ParentID:    session.ParentFileId,
			Bucket:      session.Bucket,
			Object:      session.Object,
			Callback:    session.Callback,
			CallbackVar: session.CallbackVar,
			FilePath:    task.LocalFullPath,
			FileSize:    info.FileSize,
			OnProgress: func(progress v115open.OSSMultipartProgress) {
				save115UploadProgress(task, session, progress, speedSampler)
			},
		})
	}
	if err != nil {
		session.Status = models.UploadSessionStatusFailed
		session.LastError = helpers.SafeLogError(err)
		_ = session.Save()
		return Upload115TaskResult{}, err
	}

	session.Status = models.UploadSessionStatusCompleting
	session.UploadId = ossResult.UploadId
	session.PartSize = ossResult.PartSize
	session.TotalParts = ossResult.TotalParts
	session.UploadedBytes = ossResult.UploadedBytes
	session.UploadedParts = ossResult.UploadedParts
	if err := session.Save(); err != nil {
		return Upload115TaskResult{}, fmt.Errorf("保存 multipart 完成前状态失败：%w", err)
	}
	publish115UploadPhase(task, session, models.UploadPhaseCompleting)

	completeResult, err := v115open.ParseCompleteCallbackResult(ossResult.CallbackResult)
	if err != nil {
		err = ossResult.WithLogSecrets(err)
		helpers.V115Log.Errorf("115 callback 业务校验失败：task_id=%d，bucket=%s，object_id=%s，upload_id=%s，uploaded_parts=%d，total_parts=%d，uploaded_bytes=%d，原因=%q，错误类型=%T",
			task.ID,
			session.Bucket,
			session.Object,
			ossResult.UploadId,
			ossResult.UploadedParts,
			ossResult.TotalParts,
			ossResult.UploadedBytes,
			helpers.SafeLogError(err),
			err,
		)
		_ = session.MarkCompleteCallbackFailed(err)
		return Upload115TaskResult{}, err
	}
	completedMtime := helpers.UnixSecondsToMillis(max(completeResult.Mtime, 0))
	if err := session.MarkCompleted(models.UploadSessionCompleteResult{
		FileId:     completeResult.FileId,
		PickCode:   completeResult.PickCode,
		ParentId:   completeResult.ParentId,
		Sha1:       completeResult.Sha1,
		RemoteSha1: completeResult.Sha1,
		Size:       completeResult.Size,
		Mtime:      completedMtime,
	}); err != nil {
		return Upload115TaskResult{}, fmt.Errorf("保存上传完成状态失败：%w", err)
	}
	return Upload115TaskResult{
		UploadResult:          models.UploadResultMultipartUploaded,
		ResumeState:           session.ResumeState,
		UploadedBytes:         ossResult.UploadedBytes,
		TotalParts:            ossResult.TotalParts,
		UploadedParts:         ossResult.UploadedParts,
		CompletedRemoteFileId: completeResult.FileId,
		CompletedPickCode:     completeResult.PickCode,
		CompletedParentId:     completeResult.ParentId,
		CompletedSha1:         completeResult.Sha1,
		RemoteSha1:            completeResult.Sha1,
		CompletedSize:         completeResult.Size,
		CompletedMtime:        completedMtime,
	}, nil
}

// IsOSSCheckpointInvalidError 判断错误链中首个 OSS 服务端错误是否为 upload_id 失效。
func IsOSSCheckpointInvalidError(err error) bool {
	if err == nil {
		return false
	}
	if ossServiceError, ok := errors.AsType[interface {
		error
		ErrorCode() string
	}](err); ok {
		switch ossServiceError.ErrorCode() {
		case "NoSuchUpload", "InvalidUploadId":
			return true
		}
	}
	return false
}

// BuildUpload115LocalFileInfo 计算本地文件大小、修改时间、全量 SHA1 及前 128 KiB preid。
func BuildUpload115LocalFileInfo(filePath string, preferredFileName string) (Upload115LocalFileInfo, error) {
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		return Upload115LocalFileInfo{}, fmt.Errorf("获取文件信息失败：%w", err)
	}
	fileName := preferredFileName
	if strings.TrimSpace(fileName) == "" {
		fileName = fileInfo.Name()
	}
	fileSha1, err := helpers.FileSHA1(filePath)
	if err != nil {
		return Upload115LocalFileInfo{}, fmt.Errorf("计算文件 SHA1 失败：%w", err)
	}
	preid, err := helpers.FileSHA1Partial(filePath, 0, 128*1024-1)
	if err != nil {
		return Upload115LocalFileInfo{}, fmt.Errorf("计算文件前 128 KB SHA1 失败：%w", err)
	}
	localMtime := fileInfo.ModTime().UTC().UnixMilli()
	localSignature := fmt.Sprintf("%d:%d:%s:%s", fileInfo.Size(), localMtime, fileSha1, preid)
	return Upload115LocalFileInfo{
		FileName:       fileName,
		FileSize:       fileInfo.Size(),
		LocalMtime:     localMtime,
		LocalSignature: localSignature,
		FileSha1:       fileSha1,
		Preid:          preid,
	}, nil
}

// UploadRapidWaitPolicy 将线程与秒传等待设置转换为 115 SDK 秒传等待策略。
func UploadRapidWaitPolicy(settings models.SettingThreadAndRapidWait) v115open.RapidUploadWaitPolicy {
	intervalSeconds := settings.UploadRapidWaitIntervalSeconds
	if intervalSeconds <= 0 {
		intervalSeconds = models.DefaultUploadRapidWaitIntervalSeconds
	}
	return v115open.RapidUploadWaitPolicy{
		Enabled:     settings.UploadRapidWaitEnabled == 1,
		Timeout:     time.Duration(max(settings.UploadRapidWaitTimeoutSeconds, 0)) * time.Second,
		Interval:    time.Duration(intervalSeconds) * time.Second,
		MaxInterval: time.Duration(max(settings.UploadRapidWaitMaxIntervalSeconds, 0)) * time.Second,
		MaxAttempts: max(settings.UploadRapidWaitMaxAttempts, 0),
		MinSize:     settings.UploadRapidWaitMinSize,
		ForceSize:   settings.UploadRapidWaitForceSize,
		SkipUpload:  settings.UploadRapidWaitSkipUpload == 1,
	}
}

func prepare115UploadSession(task *models.DbUploadTask, info Upload115LocalFileInfo) (*models.UploadSession, error) {
	if task == nil {
		return nil, errors.New("上传任务为空")
	}
	signature := models.UploadSessionLocalSignature{
		FileSize:       info.FileSize,
		LocalMtime:     info.LocalMtime,
		FileSha1:       info.FileSha1,
		LocalSignature: info.LocalSignature,
	}
	session, err := models.GetUploadSessionByUploadTaskId(task.ID)
	if err == nil {
		if validateErr := session.ValidateLocalFile(signature); validateErr != nil {
			if tryUpgradeLegacySecondPrecisionSession(session, info) {
				if err := session.Save(); err != nil {
					return nil, fmt.Errorf("升级旧 115 上传会话签名失败：%w", err)
				}
				helpers.V115Log.Infof("已将旧整秒精度 115 上传会话升级为毫秒签名并继续续传：task_id=%d", task.ID)
			} else {
				helpers.V115Log.Warnf("本地文件签名变化，废弃 115 上传 checkpoint 并重新初始化：task_id=%d, reason=%v", task.ID, validateErr)
				if err := restart115SessionForChangedLocalFile(task, session, info, validateErr); err != nil {
					return nil, err
				}
				return session, nil
			}
		}
		if session.ResumeState == models.UploadResumeStateSessionExpiredRestarted &&
			session.Status == models.UploadSessionStatusInit &&
			strings.TrimSpace(session.UploadId) == "" {
			task.ResumeState = models.UploadResumeStateSessionExpiredRestarted
			task.UploadedBytes = 0
			task.RapidWaitAttempts = session.RapidWaitAttempts
			task.RapidWaitUntil = session.RapidWaitUntil
			_ = db.Db.Model(task).Updates(map[string]any{
				"resume_state":        task.ResumeState,
				"uploaded_bytes":      task.UploadedBytes,
				"rapid_wait_attempts": task.RapidWaitAttempts,
				"rapid_wait_until":    task.RapidWaitUntil,
			}).Error
			return session, nil
		}
		if session.Status == models.UploadSessionStatusRapidWaiting && strings.TrimSpace(session.UploadId) == "" {
			// 秒传等待期间尚未进入分片上传，保留既有 ResumeState（如 new_session），避免误标为断点续传。
			task.ResumeState = session.ResumeState
			task.UploadedBytes = session.UploadedBytes
			task.RapidWaitAttempts = session.RapidWaitAttempts
			task.RapidWaitUntil = session.RapidWaitUntil
			return session, nil
		}
		session.ResumeState = models.UploadResumeStateResumedSession
		session.LastResumeAt = helpers.NowUnixMilli()
		if err := session.Save(); err != nil {
			return nil, fmt.Errorf("保存续传会话状态失败：%w", err)
		}
		task.ResumeState = session.ResumeState
		task.UploadedBytes = session.UploadedBytes
		task.RapidWaitAttempts = session.RapidWaitAttempts
		task.RapidWaitUntil = session.RapidWaitUntil
		_ = db.Db.Model(task).Updates(map[string]any{
			"resume_state":        task.ResumeState,
			"uploaded_bytes":      task.UploadedBytes,
			"rapid_wait_attempts": task.RapidWaitAttempts,
			"rapid_wait_until":    task.RapidWaitUntil,
		}).Error
		return session, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	session = &models.UploadSession{
		UploadTaskId:   task.ID,
		AccountId:      task.AccountId,
		LocalFullPath:  task.LocalFullPath,
		FileName:       info.FileName,
		FileSize:       info.FileSize,
		LocalMtime:     info.LocalMtime,
		LocalSignature: info.LocalSignature,
		FileSha1:       info.FileSha1,
		Preid:          info.Preid,
		ParentFileId:   task.RemotePathId,
		Target:         fmt.Sprintf("U_1_%s", task.RemotePathId),
		Status:         models.UploadSessionStatusInit,
		ResumeState:    models.UploadResumeStateNewSession,
		LastInitAt:     helpers.NowUnixMilli(),
	}
	if err := session.Save(); err != nil {
		return nil, fmt.Errorf("保存新上传会话失败：%w", err)
	}
	task.ResumeState = session.ResumeState
	task.UploadedBytes = 0
	_ = db.Db.Model(task).Updates(map[string]any{
		"resume_state":   task.ResumeState,
		"uploaded_bytes": task.UploadedBytes,
		"file_size":      info.FileSize,
		"file_name":      info.FileName,
	}).Error
	return session, nil
}

// tryUpgradeLegacySecondPrecisionSession 兼容从 v74 迁移而来、缺少纳秒基准（末三位为 000）的 115 续传会话：
// 仅当大小、全量 SHA1、前 128 KiB 摘要、同秒整千毫秒及旧签名串全部一致时，一次性原地升级为精确毫秒基准。
func tryUpgradeLegacySecondPrecisionSession(session *models.UploadSession, info Upload115LocalFileInfo) bool {
	if session == nil || session.LocalMtime <= 0 || session.LocalMtime%1000 != 0 || session.LocalMtime == info.LocalMtime {
		return false
	}
	if session.FileSize != info.FileSize ||
		session.FileSha1 == "" || session.FileSha1 != info.FileSha1 ||
		session.Preid == "" || session.Preid != info.Preid ||
		!helpers.SameSecondUnixMilli(session.LocalMtime, info.LocalMtime) {
		return false
	}
	expectedLegacySig := fmt.Sprintf("%d:%d:%s:%s", session.FileSize, session.LocalMtime, session.FileSha1, session.Preid)
	if session.LocalSignature != expectedLegacySig {
		return false
	}
	session.LocalMtime = info.LocalMtime
	session.LocalSignature = info.LocalSignature
	return true
}

func restart115SessionForChangedLocalFile(task *models.DbUploadTask, session *models.UploadSession, info Upload115LocalFileInfo, cause error) error {
	if task == nil || session == nil {
		return errors.New("上传任务或会话为空")
	}

	now := helpers.NowUnixMilli()
	session.AccountId = task.AccountId
	session.LocalFullPath = task.LocalFullPath
	session.FileName = info.FileName
	session.FileSize = info.FileSize
	session.LocalMtime = info.LocalMtime
	session.LocalSignature = info.LocalSignature
	session.FileSha1 = info.FileSha1
	session.Preid = info.Preid
	session.ParentFileId = task.RemotePathId
	session.Target = fmt.Sprintf("U_1_%s", task.RemotePathId)
	session.FileId = ""
	session.PickCode = ""
	session.SignKey = ""
	session.SignRangeStart = 0
	session.SignRangeEnd = 0
	session.SignValSha1 = ""
	session.LastInitAt = now
	session.LastResumeAt = 0
	session.Callback = ""
	session.CallbackVar = ""
	session.Bucket = ""
	session.Object = ""
	session.Endpoint = ""
	session.Region = ""
	session.UploadId = ""
	session.PartSize = 0
	session.TotalParts = 0
	session.UploadedBytes = 0
	session.UploadedParts = 0
	session.LastPartNumber = 0
	session.LastPartEtag = ""
	session.Status = models.UploadSessionStatusInit
	session.ResumeState = models.UploadResumeStateSessionExpiredRestarted
	session.RapidWaitUntil = 0
	session.RapidWaitAttempts = 0
	session.RetryCount = 0
	session.LastError = fmt.Sprintf("本地文件已变化，已废弃旧断点续传 checkpoint：%s", helpers.SafeLogError(cause))
	session.LastProgressAt = 0
	session.UploadStartedAt = 0
	session.CompletedAt = 0
	session.CompleteCallbackState = ""
	session.CompleteCallbackError = ""
	session.CompletedFileId = ""
	session.CompletedPickCode = ""
	session.CompletedParentId = ""
	session.CompletedSha1 = ""
	session.CompletedSize = 0
	session.CompletedMtime = 0
	if err := session.Save(); err != nil {
		return fmt.Errorf("重建上传会话失败：%w", err)
	}

	task.FileName = info.FileName
	task.FileSize = info.FileSize
	task.LocalMtime = info.LocalMtime
	task.ResumeState = models.UploadResumeStateSessionExpiredRestarted
	task.UploadedBytes = 0
	task.RapidWaitAttempts = 0
	task.RapidWaitUntil = 0
	if err := db.Db.Model(task).Updates(map[string]any{
		"file_name":           task.FileName,
		"file_size":           task.FileSize,
		"local_mtime":         task.LocalMtime,
		"resume_state":        task.ResumeState,
		"uploaded_bytes":      task.UploadedBytes,
		"rapid_wait_attempts": task.RapidWaitAttempts,
		"rapid_wait_until":    task.RapidWaitUntil,
	}).Error; err != nil {
		return fmt.Errorf("保存重建上传会话任务状态失败：%w", err)
	}
	return nil
}

func apply115InitResultToSession(session *models.UploadSession, result *v115open.UploadInitResult) {
	if session == nil || result == nil {
		return
	}
	session.PickCode = result.PickCode
	session.FileId = result.FileId
	session.Target = result.Target
	session.Bucket = result.Bucket
	session.Object = result.Object
	session.SignKey = result.SignKey
	session.Callback = result.Callback.Callback
	session.CallbackVar = result.Callback.CallbackVar
	session.LastInitAt = helpers.NowUnixMilli()
}

func apply115ResumeResultToSession(session *models.UploadSession, result *v115open.UploadResumeResult) {
	if session == nil || result == nil {
		return
	}
	session.PickCode = result.PickCode
	session.Target = result.Target
	session.Bucket = result.Bucket
	session.Object = result.Object
	session.Callback = result.Callback.Callback
	session.CallbackVar = result.Callback.CallbackVar
	session.LastResumeAt = helpers.NowUnixMilli()
}

func mark115SessionRestarted(task *models.DbUploadTask, session *models.UploadSession, cause error) {
	if session == nil {
		return
	}
	session.ResumeState = models.UploadResumeStateSessionExpiredRestarted
	session.Status = models.UploadSessionStatusInit
	session.UploadId = ""
	session.PartSize = 0
	session.TotalParts = 0
	session.UploadedBytes = 0
	session.UploadedParts = 0
	session.LastPartNumber = 0
	session.LastPartEtag = ""
	session.LastProgressAt = 0
	session.LastError = helpers.SafeLogError(cause)
	if err := session.Save(); err != nil {
		helpers.AppLogger.Warnf("[上传] 保存重新初始化 session 状态失败：%s", err.Error())
	}
	task.ResumeState = models.UploadResumeStateSessionExpiredRestarted
	task.UploadedBytes = 0
	task.UploadSpeedBytes = 0
	if err := db.Db.Model(task).Updates(map[string]any{
		"resume_state":   task.ResumeState,
		"uploaded_bytes": task.UploadedBytes,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存重新初始化任务状态失败：%s", err.Error())
	}
}

const minUploadSpeedSampleDuration = time.Millisecond

// upload115SpeedSampler 在单次分片上传执行进程内使用 Go 单调时钟计算实时速率（bytes/s），
// 消除整秒 Unix() 截断造成的同秒归零与墙钟跳变抖动。
type upload115SpeedSampler struct {
	initialized  bool
	lastSampleAt time.Time
	lastBytes    int64
	lastSpeed    int64
}

func newUpload115SpeedSampler(initialBytes int64) *upload115SpeedSampler {
	return newUpload115SpeedSamplerAt(time.Now(), initialBytes)
}

func newUpload115SpeedSamplerAt(now time.Time, initialBytes int64) *upload115SpeedSampler {
	if initialBytes < 0 {
		initialBytes = 0
	}
	return &upload115SpeedSampler{
		initialized:  !now.IsZero(),
		lastSampleAt: now,
		lastBytes:    initialBytes,
	}
}

func (s *upload115SpeedSampler) resetAt(now time.Time, uploadedBytes int64) {
	if s == nil {
		return
	}
	if uploadedBytes < 0 {
		uploadedBytes = 0
	}
	s.initialized = !now.IsZero()
	s.lastSampleAt = now
	s.lastBytes = uploadedBytes
	s.lastSpeed = 0
}

func (s *upload115SpeedSampler) Sample(uploadedBytes int64, resumed bool) int64 {
	return s.sampleAt(time.Now(), uploadedBytes, resumed)
}

func (s *upload115SpeedSampler) sampleAt(now time.Time, uploadedBytes int64, resumed bool) int64 {
	if s == nil {
		return 0
	}
	if uploadedBytes < 0 {
		uploadedBytes = 0
	}
	if resumed || !s.initialized || s.lastSampleAt.IsZero() {
		s.resetAt(now, uploadedBytes)
		return 0
	}
	deltaBytes := uploadedBytes - s.lastBytes
	if uploadedBytes == 0 || deltaBytes < 0 {
		// 进度归零（如初始 0 字节 checkpoint）或负增量（重启会话）时重建单调时钟基线。
		s.resetAt(now, uploadedBytes)
		return 0
	}
	if deltaBytes == 0 {
		return 0
	}
	elapsed := now.Sub(s.lastSampleAt)
	if elapsed < minUploadSpeedSampleDuration {
		// 零除保护与极短采样间隔防毛刺：保留既有基线等待累计达到有效窗口。
		return s.lastSpeed
	}
	speedFloat := float64(deltaBytes) / elapsed.Seconds()
	s.lastSampleAt = now
	s.lastBytes = uploadedBytes
	if math.IsNaN(speedFloat) || math.IsInf(speedFloat, 0) || speedFloat <= 0 {
		s.lastSpeed = 0
		return 0
	}
	if speedFloat >= float64(math.MaxInt64) {
		s.lastSpeed = math.MaxInt64
		return math.MaxInt64
	}
	s.lastSpeed = int64(speedFloat)
	return s.lastSpeed
}

func save115UploadProgress(task *models.DbUploadTask, session *models.UploadSession, progress v115open.OSSMultipartProgress, speedSampler *upload115SpeedSampler) {
	if task == nil || session == nil {
		return
	}
	// 先推进采样基线（尤其 Resumed=true 重置基线），避免 session.Save() 瞬时失败提前返回导致下次非 resumed 回调计算虚高速度。
	speed := speedSampler.Sample(progress.UploadedBytes, progress.Resumed)
	session.UploadId = progress.UploadId
	session.PartSize = progress.PartSize
	session.TotalParts = progress.TotalParts
	session.UploadedBytes = progress.UploadedBytes
	session.UploadedParts = progress.UploadedParts
	session.LastPartNumber = progress.LastPartNumber
	session.LastPartEtag = progress.LastPartEtag
	session.LastProgressAt = helpers.NowUnixMilli()
	session.Status = models.UploadSessionStatusMultipart
	if err := session.Save(); err != nil {
		helpers.AppLogger.Warnf("[上传] 保存 115 上传进度失败：%s", err.Error())
		return
	}

	task.UploadedBytes = progress.UploadedBytes
	task.ResumeState = session.ResumeState
	task.UploadSpeedBytes = speed
	task.UploadPhase = models.UploadPhaseMultipartUploading
	task.TotalParts = progress.TotalParts
	task.UploadedParts = progress.UploadedParts
	task.RapidWaitAttempts = session.RapidWaitAttempts
	task.RapidWaitUntil = session.RapidWaitUntil
	if err := db.Db.Model(task).Updates(map[string]any{
		"uploaded_bytes":      task.UploadedBytes,
		"resume_state":        task.ResumeState,
		"rapid_wait_attempts": task.RapidWaitAttempts,
		"rapid_wait_until":    task.RapidWaitUntil,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存上传任务进度失败：%s", err.Error())
	}
	models.PublishUploadQueueChanged(task, "progress")
}

func publish115UploadPhase(task *models.DbUploadTask, session *models.UploadSession, phase string) {
	if task == nil {
		return
	}
	task.UploadPhase = phase
	if session != nil {
		task.ResumeState = session.ResumeState
		task.UploadedBytes = session.UploadedBytes
		task.RapidWaitAttempts = session.RapidWaitAttempts
		task.RapidWaitUntil = session.RapidWaitUntil
		task.TotalParts = session.TotalParts
		task.UploadedParts = session.UploadedParts
	}
	if db.Db != nil && task.ID > 0 {
		_ = db.Db.Model(task).Updates(map[string]any{
			"resume_state":        task.ResumeState,
			"uploaded_bytes":      task.UploadedBytes,
			"rapid_wait_attempts": task.RapidWaitAttempts,
			"rapid_wait_until":    task.RapidWaitUntil,
			"file_size":           task.FileSize,
			"file_name":           task.FileName,
		}).Error
	}
	models.PublishUploadQueueChanged(task, "phase_changed")
}
