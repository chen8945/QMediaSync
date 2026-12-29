package v115open

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/helpers"
)

const (
	UploadInitStatusNeedUpload    = 1
	UploadInitStatusRapidUploaded = 2
	UploadInitStatusSignFailed    = 6
	UploadInitStatusNeedSign      = 7
	UploadInitStatusSignRejected  = 8
)

// UploadInitRequest 是 /open/upload/init 的结构化请求。
type UploadInitRequest struct {
	FileName     string
	FileSize     int64
	ParentFileId string
	FileSha1     string
	Preid        string
	PickCode     string
	TopUpload    string
	SignKey      string
	SignVal      string
}

// UploadInitResult 是 /open/upload/init 或 /open/upload/resume 的调度结果。
type UploadInitResult struct {
	PickCode   string
	Status     int
	FileId     string
	Target     string
	Bucket     string
	Object     string
	SignKey    string
	SignCheck  string
	Callback   UploadResultCallBack
	logSecrets []string
}

// UploadResumeResult 是 /open/upload/resume 的调度结果。
type UploadResumeResult struct {
	PickCode   string
	Target     string
	Version    string
	Bucket     string
	Object     string
	Callback   UploadResultCallBack
	logSecrets []string
}

// WithLogSecrets 为后续二次校验的失败保留本次初始化凭据。
func (result UploadInitResult) WithLogSecrets(err error) error {
	return helpers.WithLogSecrets(err, result.logSecrets...)
}

// WithLogSecrets 为后续续传校验的失败保留本次请求凭据。
func (result UploadResumeResult) WithLogSecrets(err error) error {
	return helpers.WithLogSecrets(err, result.logSecrets...)
}

type uploadScheduleAPIResult struct {
	PickCode  string          `json:"pick_code"`
	Status    int             `json:"status"`
	FileId    string          `json:"file_id"`
	Target    string          `json:"target"`
	Version   string          `json:"version"`
	Bucket    string          `json:"bucket"`
	Object    string          `json:"object"`
	SignKey   string          `json:"sign_key"`
	SignCheck string          `json:"sign_check"`
	Callback  json.RawMessage `json:"callback"`
}

// SignCheckRange 是 115 二次认证要求的闭区间。
type SignCheckRange struct {
	Start int64
	End   int64
}

// OSSCallbackInput 是 OSS complete callback header 的输入。
type OSSCallbackInput struct {
	Callback    string
	CallbackVar string
}

// OSSCallbackHeaders 是 OSS callback header 的 Base64 值。
type OSSCallbackHeaders struct {
	Callback    string
	CallbackVar string
}

// UploadCompleteResult 是 115 callback 成功后的远端文件定位结果。
type UploadCompleteResult struct {
	FileId   string
	PickCode string
	ParentId string
	Sha1     string
	Size     int64
	Mtime    int64
}

// RapidUploadWaitStopReason 表示秒传等待因达到预算上限而结束的原因。
type RapidUploadWaitStopReason string

const (
	RapidUploadWaitStopReasonNone        RapidUploadWaitStopReason = ""
	RapidUploadWaitStopReasonTimeout     RapidUploadWaitStopReason = "timeout"
	RapidUploadWaitStopReasonMaxAttempts RapidUploadWaitStopReason = "max_attempts"

	rapidWaitJitterFraction         = 0.1
	uploadInitRequestTimeoutSeconds = 15
	rapidWaitFinalProbeHeadroomMax  = uploadInitRequestTimeoutSeconds * time.Second
)

// RapidUploadWaitPolicy 是秒传等待策略。
type RapidUploadWaitPolicy struct {
	Enabled     bool
	Timeout     time.Duration // <= 0 表示不限时长
	Interval    time.Duration // 初始等待间隔
	MaxInterval time.Duration // <= 0 或 <= Interval 表示固定间隔；> Interval 表示有界 2x 退避 ±10% 抖动
	MaxAttempts int           // <= 0 表示不限次数（跨重启累计上限）
	MinSize     int64
	ForceSize   int64
	SkipUpload  bool
}

// RapidUploadWaitOutcome 是秒传等待结果。
type RapidUploadWaitOutcome struct {
	Result     *UploadInitResult
	Attempts   int
	TimedOut   bool
	StopReason RapidUploadWaitStopReason
	SkipUpload bool
}

// RapidUploadWaitStepPlan 描述单次秒传等待冷却的计划结果。
type RapidUploadWaitStepPlan struct {
	Wait          bool
	StopReason    RapidUploadWaitStopReason
	SkipUpload    bool
	SleepDuration time.Duration
	IsFinalProbe  bool
}

// RapidUploadWaitFinalProbeHeadroom 返回总超时上限下为末次 UploadInit 预留的请求时间窗。
func RapidUploadWaitFinalProbeHeadroom(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return 0
	}
	return min(rapidWaitFinalProbeHeadroomMax, timeout/4)
}

// PlanNextRapidUploadWaitStep 基于当前累计次数与剩余预算计算下一次秒传等待冷却计划；
// 供同步 WaitForRapidUpload 与非阻塞队列调度共用，确保两套路径的退避、抖动与预算边界完全一致。
func PlanNextRapidUploadWaitStep(
	policy RapidUploadWaitPolicy,
	totalAttempts int,
	remaining time.Duration,
	hasTimeout bool,
	jitterRatio float64,
) RapidUploadWaitStepPlan {
	if policy.MaxAttempts > 0 && totalAttempts >= policy.MaxAttempts {
		return RapidUploadWaitStepPlan{
			Wait:       false,
			StopReason: RapidUploadWaitStopReasonMaxAttempts,
			SkipUpload: policy.SkipUpload,
		}
	}
	delay := nextRapidWaitDelay(policy, totalAttempts, jitterRatio)
	sleepDuration := delay
	isFinalProbe := false
	if hasTimeout {
		if remaining <= 0 {
			return RapidUploadWaitStepPlan{
				Wait:       false,
				StopReason: RapidUploadWaitStopReasonTimeout,
				SkipUpload: policy.SkipUpload,
			}
		}
		headroom := RapidUploadWaitFinalProbeHeadroom(policy.Timeout)
		// 末次探测预留单次 init 窗口（至多 15s 且不超过总超时的 1/4），既避免默认 1800s 丢掉第 5 次尝试，又防止睡满 0 预算发起无界请求。
		if delay >= remaining-headroom {
			isFinalProbe = true
			sleepDuration = max(0, remaining-headroom)
		}
	}
	return RapidUploadWaitStepPlan{
		Wait:          true,
		SleepDuration: sleepDuration,
		IsFinalProbe:  isFinalProbe,
	}
}

// DefaultRapidWaitJitterRatio 生成 [-1, 1] 对称随机抖动系数，供队列非阻塞等待复用。
func DefaultRapidWaitJitterRatio() float64 {
	return defaultRapidWaitJitterRatio()
}

// InvokeRapidWaitReinit 在可选总预算约束下执行单次秒传重试 init，返回结果、错误及是否由等待总预算触发超时。
func InvokeRapidWaitReinit(
	ctx context.Context,
	remaining time.Duration,
	hasTimeout bool,
	reinit RapidUploadReinitFunc,
) (*UploadInitResult, error, bool) {
	return invokeRapidWaitReinit(ctx, remaining, hasTimeout, reinit)
}

// RapidUploadWaitOptions 提供秒传等待的跨重启已用次数与可观测/测试钩子。
type RapidUploadWaitOptions struct {
	InitialAttempts int
	OnAttempt       func(totalAttempts int)
	Now             func() time.Time
	Sleep           RapidUploadSleepFunc
	JitterRatio     func() float64
}

// RapidUploadReinitFunc 是等待秒传期间重复 init 的函数。
type RapidUploadReinitFunc func(context.Context) (*UploadInitResult, error)

// RapidUploadSleepFunc 是等待秒传期间的 sleep 函数，测试可替换。
type RapidUploadSleepFunc func(context.Context, time.Duration) error

// UploadInit 调用 115 上传初始化接口。
func (c *OpenClient) UploadInit(ctx context.Context, input UploadInitRequest) (*UploadInitResult, error) {
	params := buildUploadInitForm(input)
	url := fmt.Sprintf("%s/open/upload/init", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodPost).setFormData(params)
	respData := &uploadScheduleAPIResult{}
	if _, _, err := c.doAuthRequest(ctx, url, req, MakeRequestConfig(1, 1, uploadInitRequestTimeoutSeconds), respData); err != nil {
		return nil, err
	}
	result, err := respData.toUploadInitResult()
	if err != nil {
		return nil, helpers.WithLogSecrets(err, requestLogSecrets(req)...)
	}
	result.logSecrets = requestLogSecrets(req)
	return result, nil
}

func buildUploadInitForm(input UploadInitRequest) map[string]string {
	topUpload := input.TopUpload
	if topUpload == "" {
		topUpload = "0"
	}
	params := map[string]string{
		"file_name": input.FileName,
		"file_size": strconv.FormatInt(input.FileSize, 10),
		"target":    fmt.Sprintf("U_1_%s", input.ParentFileId),
		"fileid":    input.FileSha1,
		"preid":     input.Preid,
		"topupload": topUpload,
	}
	if input.PickCode != "" {
		params["pick_code"] = input.PickCode
	}
	if input.SignKey != "" && input.SignVal != "" {
		params["sign_key"] = input.SignKey
		params["sign_val"] = input.SignVal
	}
	return params
}

func (result uploadScheduleAPIResult) toUploadInitResult() (*UploadInitResult, error) {
	callback, err := decodeUploadCallback(result.Callback)
	if err != nil {
		return nil, err
	}
	return &UploadInitResult{
		PickCode:  result.PickCode,
		Status:    result.Status,
		FileId:    result.FileId,
		Target:    result.Target,
		Bucket:    result.Bucket,
		Object:    result.Object,
		SignKey:   result.SignKey,
		SignCheck: result.SignCheck,
		Callback:  callback,
	}, nil
}

func (result uploadScheduleAPIResult) toUploadResumeResult() (*UploadResumeResult, error) {
	callback, err := decodeUploadCallback(result.Callback)
	if err != nil {
		return nil, err
	}
	return &UploadResumeResult{
		PickCode: result.PickCode,
		Target:   result.Target,
		Version:  result.Version,
		Bucket:   result.Bucket,
		Object:   result.Object,
		Callback: callback,
	}, nil
}

func decodeUploadCallback(raw json.RawMessage) (UploadResultCallBack, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return UploadResultCallBack{}, nil
	}
	if raw[0] == '[' {
		var callbacks []UploadResultCallBack
		if err := json.Unmarshal(raw, &callbacks); err != nil {
			return UploadResultCallBack{}, fmt.Errorf("解析上传 callback 失败：%w", err)
		}
		if len(callbacks) == 0 {
			return UploadResultCallBack{}, nil
		}
		return callbacks[0], nil
	}
	var callback UploadResultCallBack
	if err := json.Unmarshal(raw, &callback); err != nil {
		return UploadResultCallBack{}, fmt.Errorf("解析上传 callback 失败：%w", err)
	}
	return callback, nil
}

func parseSignCheckRange(value string) (SignCheckRange, error) {
	parts := strings.Split(value, "-")
	if len(parts) != 2 {
		return SignCheckRange{}, fmt.Errorf("sign_check 格式错误：%s", value)
	}
	start, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return SignCheckRange{}, fmt.Errorf("解析 sign_check 起始位置失败：%w", err)
	}
	end, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil {
		return SignCheckRange{}, fmt.Errorf("解析 sign_check 结束位置失败：%w", err)
	}
	if start < 0 || end < start {
		return SignCheckRange{}, fmt.Errorf("sign_check 范围非法：%s", value)
	}
	return SignCheckRange{Start: start, End: end}, nil
}

// BuildOSSCallbackHeaders 构造 OSS complete multipart 所需 callback header。
func BuildOSSCallbackHeaders(input OSSCallbackInput) (OSSCallbackHeaders, error) {
	callbackBytes := bytes.TrimSpace([]byte(input.Callback))
	if len(callbackBytes) == 0 {
		return OSSCallbackHeaders{}, errors.New("callback 为空")
	}
	if !json.Valid(callbackBytes) {
		return OSSCallbackHeaders{}, errors.New("解析 callback 失败：不是合法 JSON")
	}

	callbackVarBytes := bytes.TrimSpace([]byte(input.CallbackVar))
	if len(callbackVarBytes) == 0 {
		callbackVarBytes = []byte("{}")
	}
	if !json.Valid(callbackVarBytes) {
		return OSSCallbackHeaders{}, errors.New("解析 callback_var 失败：不是合法 JSON")
	}
	var callbackVarValue any
	if err := json.Unmarshal(callbackVarBytes, &callbackVarValue); err != nil {
		return OSSCallbackHeaders{}, fmt.Errorf("解析 callback_var 失败：%w", err)
	}
	if _, ok := callbackVarValue.(map[string]any); !ok {
		return OSSCallbackHeaders{}, errors.New("解析 callback_var 失败：不是 JSON 对象")
	}
	var callbackValue any
	if err := json.Unmarshal(callbackBytes, &callbackValue); err != nil {
		return OSSCallbackHeaders{}, fmt.Errorf("解析 callback 失败：%w", err)
	}
	if _, ok := callbackValue.(map[string]any); !ok {
		return OSSCallbackHeaders{}, errors.New("解析 callback 失败：不是 JSON 对象")
	}

	return OSSCallbackHeaders{
		Callback:    base64.StdEncoding.EncodeToString(callbackBytes),
		CallbackVar: base64.StdEncoding.EncodeToString(callbackVarBytes),
	}, nil
}

// ParseCompleteCallbackResult 校验并解析 OSS complete 后的 115 callback 结果。
func ParseCompleteCallbackResult(result map[string]any) (UploadCompleteResult, error) {
	if result == nil {
		return UploadCompleteResult{}, errors.New("OSS complete callback 结果为空")
	}
	code := int(anyToInt64(result["code"]))
	errno := int(anyToInt64(result["errno"]))
	message := anyToString(result["message"])
	errorText := anyToString(result["error"])
	if rawState, exists := result["state"]; exists && rawState != nil {
		switch stateValue := rawState.(type) {
		case bool:
			if !stateValue {
				return UploadCompleteResult{}, openAPIResponseError(code, errno, message, errorText, "115 callback 返回失败")
			}
		case float64, int, int64, json.Number:
			if anyToInt64(stateValue) == 0 {
				return UploadCompleteResult{}, openAPIResponseError(code, errno, message, errorText, "115 callback 返回失败")
			}
		}
	}
	if code != 0 || errno != 0 {
		return UploadCompleteResult{}, openAPIResponseError(code, errno, message, errorText, "115 callback 返回失败")
	}
	if message != "" {
		return UploadCompleteResult{}, fmt.Errorf("115 callback 返回错误：%s", message)
	}
	data, ok := result["data"].(map[string]any)
	if !ok {
		return UploadCompleteResult{}, errors.New("115 callback 缺少 data")
	}
	complete := UploadCompleteResult{
		FileId:   anyToString(data["file_id"]),
		PickCode: anyToString(data["pick_code"]),
		ParentId: anyToString(data["parent_id"]),
		Sha1:     anyToString(data["sha1"]),
		Size:     anyToInt64(data["size"]),
		Mtime:    anyToInt64(data["mtime"]),
	}
	if complete.FileId == "" {
		return UploadCompleteResult{}, errors.New("115 callback 缺少 file_id")
	}
	if complete.PickCode == "" {
		return UploadCompleteResult{}, errors.New("115 callback 缺少 pick_code")
	}
	return complete, nil
}

// WaitForRapidUpload 在真实上传前按策略重复 init 等待秒传。
func WaitForRapidUpload(
	ctx context.Context,
	firstResult *UploadInitResult,
	policy RapidUploadWaitPolicy,
	fileSize int64,
	reinit RapidUploadReinitFunc,
	opts RapidUploadWaitOptions,
) (RapidUploadWaitOutcome, error) {
	outcome := RapidUploadWaitOutcome{Result: firstResult}
	if !ShouldWaitForRapidUpload(firstResult, policy, fileSize) {
		return outcome, nil
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := opts.Sleep
	if sleepFn == nil {
		sleepFn = sleepWithTimer
	}
	jitterFn := opts.JitterRatio
	if jitterFn == nil {
		jitterFn = defaultRapidWaitJitterRatio
	}
	initialAttempts := max(opts.InitialAttempts, 0)
	if policy.MaxAttempts > 0 && initialAttempts >= policy.MaxAttempts {
		outcome.TimedOut = true
		outcome.StopReason = RapidUploadWaitStopReasonMaxAttempts
		outcome.SkipUpload = policy.SkipUpload
		return outcome, nil
	}

	hasTimeout := policy.Timeout > 0
	var deadline time.Time
	if hasTimeout {
		deadline = nowFn().Add(policy.Timeout)
	}

	for {
		totalAttempts := initialAttempts + outcome.Attempts
		var remaining time.Duration
		if hasTimeout {
			remaining = deadline.Sub(nowFn())
		}
		step := PlanNextRapidUploadWaitStep(policy, totalAttempts, remaining, hasTimeout, jitterFn())
		if !step.Wait {
			outcome.TimedOut = true
			outcome.StopReason = step.StopReason
			outcome.SkipUpload = step.SkipUpload
			return outcome, nil
		}
		sleepDuration := step.SleepDuration
		isFinalProbe := step.IsFinalProbe

		if sleepDuration > 0 {
			if err := sleepFn(ctx, sleepDuration); err != nil {
				return outcome, err
			}
		}

		var reinitBudget time.Duration
		if hasTimeout {
			reinitBudget = deadline.Sub(nowFn())
			if reinitBudget <= 0 {
				outcome.TimedOut = true
				outcome.StopReason = RapidUploadWaitStopReasonTimeout
				outcome.SkipUpload = policy.SkipUpload
				return outcome, nil
			}
		}

		result, err, budgetTimedOut := invokeRapidWaitReinit(ctx, reinitBudget, hasTimeout, reinit)
		if err != nil {
			// 父 ctx 取消或停机优先于等待总预算耗尽，防止取消瞬间踩到超时边界被误判为正常超时继续上传。
			if ctx.Err() != nil {
				return outcome, err
			}
			if budgetTimedOut {
				outcome.TimedOut = true
				outcome.StopReason = RapidUploadWaitStopReasonTimeout
				outcome.SkipUpload = policy.SkipUpload
				return outcome, nil
			}
			return outcome, err
		}
		if result == nil {
			return outcome, errors.New("115 上传初始化返回空结果")
		}
		outcome.Result = result
		outcome.Attempts++
		switch result.Status {
		case UploadInitStatusRapidUploaded:
			return outcome, nil
		case UploadInitStatusNeedUpload:
			nextTotal := initialAttempts + outcome.Attempts
			if policy.MaxAttempts > 0 && nextTotal >= policy.MaxAttempts {
				outcome.TimedOut = true
				outcome.StopReason = RapidUploadWaitStopReasonMaxAttempts
				outcome.SkipUpload = policy.SkipUpload
				return outcome, nil
			}
			if hasTimeout && (isFinalProbe || deadline.Sub(nowFn()) <= 0) {
				outcome.TimedOut = true
				outcome.StopReason = RapidUploadWaitStopReasonTimeout
				outcome.SkipUpload = policy.SkipUpload
				return outcome, nil
			}
			if opts.OnAttempt != nil {
				opts.OnAttempt(nextTotal)
			}
			continue
		case UploadInitStatusSignFailed, UploadInitStatusNeedSign, UploadInitStatusSignRejected:
			return outcome, nil
		default:
			return outcome, nil
		}
	}
}

func invokeRapidWaitReinit(
	ctx context.Context,
	remaining time.Duration,
	hasTimeout bool,
	reinit RapidUploadReinitFunc,
) (*UploadInitResult, error, bool) {
	if !hasTimeout {
		result, err := reinit(ctx)
		return result, err, false
	}
	reinitCtx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	result, err := reinit(reinitCtx)
	if err != nil {
		return nil, err, reinitCtx.Err() != nil
	}
	return result, nil, false
}

// ShouldWaitForRapidUpload 判断初始化结果在当前策略与文件大小下是否应进入秒传等待。
func ShouldWaitForRapidUpload(result *UploadInitResult, policy RapidUploadWaitPolicy, fileSize int64) bool {
	if result == nil || result.Status != UploadInitStatusNeedUpload {
		return false
	}
	if !policy.Enabled || policy.Interval <= 0 {
		return false
	}
	if policy.Timeout <= 0 && policy.MaxAttempts <= 0 {
		return false
	}
	forceWait := policy.ForceSize > 0 && fileSize >= policy.ForceSize
	if !forceWait && policy.MinSize > 0 && fileSize < policy.MinSize {
		return false
	}
	return true
}

func defaultRapidWaitJitterRatio() float64 {
	return rand.Float64()*2 - 1
}

func nextRapidWaitDelay(
	policy RapidUploadWaitPolicy,
	attemptIndex int,
	jitterRatio float64,
) time.Duration {
	delay := policy.Interval
	if policy.MaxInterval > policy.Interval {
		base := policy.Interval
		for range max(attemptIndex, 0) {
			if base >= policy.MaxInterval/2 {
				base = policy.MaxInterval
				break
			}
			base *= 2
		}
		clampedJitter := max(-1.0, min(1.0, jitterRatio))
		delay = time.Duration(math.Round(float64(base) * (1.0 + rapidWaitJitterFraction*clampedJitter)))
		// 生产配置下限保底 1s（Interval=1s 时首档不低于 1s），同时兼容毫秒级单测间隔。
		minDelay := min(time.Second, policy.Interval)
		delay = max(minDelay, min(policy.MaxInterval, delay))
	}
	return delay
}

func sleepWithTimer(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// SignValueForRange 按 115 sign_check 闭区间计算二次认证签名。
func SignValueForRange(filePath string, signCheck string) (string, error) {
	return signValueForRange(filePath, signCheck)
}

func signValueForRange(filePath string, signCheck string) (string, error) {
	signRange, err := parseSignCheckRange(signCheck)
	if err != nil {
		return "", err
	}
	return helpers.FileSHA1Partial(filePath, signRange.Start, signRange.End)
}

func anyToString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	default:
		return ""
	}
}

func anyToInt64(value any) int64 {
	switch v := value.(type) {
	case json.Number:
		i, _ := v.Int64()
		return i
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case string:
		i, _ := strconv.ParseInt(v, 10, 64)
		return i
	default:
		return 0
	}
}
