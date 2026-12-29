package v115open

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestParseSignCheckRange(t *testing.T) {
	tests := []struct {
		name      string
		value     string
		wantStart int64
		wantEnd   int64
		wantErr   bool
	}{
		{name: "合法闭区间", value: "0-131071", wantStart: 0, wantEnd: 131071},
		{name: "非法格式", value: "0:131071", wantErr: true},
		{name: "结束位置小于起始位置", value: "100-99", wantErr: true},
		{name: "非数字", value: "a-99", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSignCheckRange(tt.value)
			if tt.wantErr {
				if err == nil {
					t.Fatal("期望解析失败，实际返回 nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("解析 sign_check 失败：%v", err)
			}
			if got.Start != tt.wantStart || got.End != tt.wantEnd {
				t.Fatalf("range = %+v，期望 %d-%d", got, tt.wantStart, tt.wantEnd)
			}
		})
	}
}

func TestBuildOSSCallbackHeaders(t *testing.T) {
	tests := []struct {
		name        string
		callback    string
		callbackVar string
		wantErr     bool
	}{
		{
			name:        "官方 callback 原样编码且不注入非 x 字段",
			callback:    `{"callbackUrl":"http:\/\/uplb.115.com\/3.0\/completeupload.php","callbackBody":"bucket=${bucket}&object=${object}&size=${size}&sha1=${sha1}&pick_code=${x:pick_code}&user_id=${x:user_id}&behavior_type=${x:behavior_type}&source=${x:source}&target=${x:target}&task_uid=${x:task_uid}"}`,
			callbackVar: `{"x:pick_code":"6a4953ee0de1972b7779ee44","x:user_id":"335314319","x:behavior_type":"0","x:source":"100","x:target":"U_1_3465929644904023372","x:task_uid":"335314319"}`,
		},
		{
			name:        "callback 必须是 JSON 对象",
			callback:    `[]`,
			callbackVar: `{}`,
			wantErr:     true,
		},
		{
			name:        "callback_var 必须是 JSON 对象",
			callback:    `{}`,
			callbackVar: `[]`,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headers, err := BuildOSSCallbackHeaders(OSSCallbackInput{
				Callback:    tt.callback,
				CallbackVar: tt.callbackVar,
			})
			if tt.wantErr {
				if err == nil {
					t.Fatal("期望构造 callback header 失败，实际返回 nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("构造 callback header 失败：%v", err)
			}

			callbackBytes, err := base64.StdEncoding.DecodeString(headers.Callback)
			if err != nil {
				t.Fatalf("解码 callback 失败：%v", err)
			}
			if string(callbackBytes) != tt.callback {
				t.Fatalf("callback = %s，期望原样保留 %s", callbackBytes, tt.callback)
			}
			callbackVarBytes, err := base64.StdEncoding.DecodeString(headers.CallbackVar)
			if err != nil {
				t.Fatalf("解码 callback_var 失败：%v", err)
			}
			if string(callbackVarBytes) != tt.callbackVar {
				t.Fatalf("callback_var = %s，期望原样保留 %s", callbackVarBytes, tt.callbackVar)
			}
			callbackVarJSON := decodeBase64JSON(t, headers.CallbackVar)
			for _, key := range []string{"bucket", "object", "size", "sha1"} {
				if _, ok := callbackVarJSON[key]; ok {
					t.Fatalf("callback_var 不应注入 %s：%v", key, callbackVarJSON[key])
				}
			}
		})
	}
}

func TestDecodeUploadCallbackSupportsOfficialArray(t *testing.T) {
	got, err := decodeUploadCallback(json.RawMessage(`[{"callback":"{\"callbackUrl\":\"https://callback.example/upload\"}","callback_var":"{\"x:keep\":\"yes\"}"}]`))
	if err != nil {
		t.Fatalf("解析官方 callback 数组失败：%v", err)
	}
	if got.Callback != `{"callbackUrl":"https://callback.example/upload"}` {
		t.Fatalf("callback = %s", got.Callback)
	}
	if got.CallbackVar != `{"x:keep":"yes"}` {
		t.Fatalf("callback_var = %s", got.CallbackVar)
	}
}

func TestParseCompleteCallbackResult(t *testing.T) {
	tests := []struct {
		name    string
		input   map[string]any
		want    UploadCompleteResult
		wantErr bool
	}{
		{
			name: "合法回调结果",
			input: map[string]any{
				"state":   true,
				"message": "",
				"data": map[string]any{
					"file_id":   "file-1",
					"pick_code": "pick-1",
					"parent_id": "100",
					"sha1":      "SHA1",
					"size":      float64(1024),
					"mtime":     float64(123456),
				},
			},
			want: UploadCompleteResult{
				FileId:   "file-1",
				PickCode: "pick-1",
				ParentId: "100",
				Sha1:     "SHA1",
				Size:     1024,
				Mtime:    123456,
			},
		},
		{
			name: "callback state false 时失败",
			input: map[string]any{
				"state":   false,
				"message": "callback failed",
			},
			wantErr: true,
		},
		{
			name: "callback state 0 时失败",
			input: map[string]any{
				"state":   float64(0),
				"message": "callback failed",
			},
			wantErr: true,
		},
		{
			name: "callback errno 非零时失败",
			input: map[string]any{
				"state": true,
				"errno": float64(20018),
				"error": "callback errno",
			},
			wantErr: true,
		},
		{
			name: "缺少 file_id 时失败",
			input: map[string]any{
				"state":   true,
				"message": "",
				"data": map[string]any{
					"pick_code": "pick-1",
				},
			},
			wantErr: true,
		},
		{
			name: "缺少 pick_code 时失败",
			input: map[string]any{
				"state":   true,
				"message": "",
				"data": map[string]any{
					"file_id": "file-1",
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseCompleteCallbackResult(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatal("期望解析失败，实际返回 nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("解析 complete callback 失败：%v", err)
			}
			if got != tt.want {
				t.Fatalf("结果 = %+v，期望 %+v", got, tt.want)
			}
		})
	}
}

func TestOpenClient_UploadResumeUsesOfficialFields(t *testing.T) {
	transport := newCaptureOpenAPITransport(`{"state":true,"code":0,"data":{"pick_code":"pick-2","target":"U_1_100","version":"1","bucket":"bucket-1","object":"object-1","callback":{"callback":"{}","callback_var":"{}"}}}`)
	client := newTestOpenClient(transport)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	got, err := client.UploadResume(ctx, "pick-1", 5335, "100", "SHA1")
	if err != nil {
		t.Fatalf("调用断点续传失败：%v", err)
	}
	if got.PickCode != "pick-2" || got.Bucket != "bucket-1" || got.Object != "object-1" {
		t.Fatalf("断点续传结果 = %+v", got)
	}

	req := receiveCapturedRequest(t, transport)
	if req.Method != http.MethodPost {
		t.Fatalf("请求方法 = %s，want %s", req.Method, http.MethodPost)
	}
	if gotPath := mustParseURLPath(t, req.URL); gotPath != "/open/upload/resume" {
		t.Fatalf("请求路径 = %s，want /open/upload/resume", gotPath)
	}
	form, err := url.ParseQuery(req.Body)
	if err != nil {
		t.Fatalf("解析请求表单失败：%v", err)
	}
	for key, want := range map[string]string{
		"file_size": "5335",
		"target":    "U_1_100",
		"fileid":    "SHA1",
		"pick_code": "pick-1",
	} {
		if gotValue := form.Get(key); gotValue != want {
			t.Fatalf("form[%s] = %s，期望 %s", key, gotValue, want)
		}
	}
}

func TestOpenClient_UploadResumeReturnsOpenAPIError(t *testing.T) {
	transport := newCaptureOpenAPITransport(`{"state":false,"code":990001,"message":"resume failed","data":{}}`)
	client := newTestOpenClient(transport)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err := client.UploadResume(ctx, "pick-1", 5335, "100", "SHA1")
	if err == nil {
		t.Fatal("期望断点续传返回错误，实际为 nil")
	}
}

func TestWaitForRapidUpload(t *testing.T) {
	first := &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-1"}
	newVirtualClock := func() (func() time.Time, func(context.Context, time.Duration) error, *[]time.Duration) {
		now := time.Unix(1_700_000_000, 0)
		var sleeps []time.Duration
		return func() time.Time { return now }, func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			now = now.Add(d)
			return nil
		}, &sleeps
	}

	t.Run("等待命中秒传", func(t *testing.T) {
		nowFn, sleepFn, _ := newVirtualClock()
		calls := 0
		var observedAttempts []int
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{Enabled: true, Timeout: 2 * time.Second, Interval: time.Second},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				calls++
				if calls == 1 {
					return &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-2"}, nil
				}
				return &UploadInitResult{Status: UploadInitStatusRapidUploaded, FileId: "file-1"}, nil
			},
			RapidUploadWaitOptions{
				Now:   nowFn,
				Sleep: sleepFn,
				OnAttempt: func(totalAttempts int) {
					observedAttempts = append(observedAttempts, totalAttempts)
				},
			},
		)
		if err != nil {
			t.Fatalf("等待秒传失败：%v", err)
		}
		if outcome.Result.FileId != "file-1" || outcome.Attempts != 2 || outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonNone {
			t.Fatalf("等待结果 = %+v", outcome)
		}
		if len(observedAttempts) != 1 || observedAttempts[0] != 1 {
			t.Fatalf("OnAttempt 应仅在继续等待的轮次回调：got=%v，期望 [1]", observedAttempts)
		}
	})

	t.Run("reinit 返回 nil 结果时直接报错且不计次不回调", func(t *testing.T) {
		nowFn, sleepFn, _ := newVirtualClock()
		onAttemptCalls := 0
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{Enabled: true, Timeout: 2 * time.Second, Interval: time.Second},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				return nil, nil
			},
			RapidUploadWaitOptions{
				Now:   nowFn,
				Sleep: sleepFn,
				OnAttempt: func(int) {
					onAttemptCalls++
				},
			},
		)
		if err == nil {
			t.Fatal("reinit 返回 nil 结果时应返回错误")
		}
		if outcome.Attempts != 0 || onAttemptCalls != 0 || outcome.Result != first {
			t.Fatalf("nil 结果不应计次或覆盖结果：outcome=%+v onAttemptCalls=%d", outcome, onAttemptCalls)
		}
	})

	t.Run("小于最小大小且未达强制大小时不等待", func(t *testing.T) {
		nowFn, sleepFn, _ := newVirtualClock()
		calls := 0
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{Enabled: true, Timeout: 2 * time.Second, Interval: time.Second, MinSize: 10 * 1024},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				calls++
				return &UploadInitResult{Status: UploadInitStatusRapidUploaded, FileId: "file-1"}, nil
			},
			RapidUploadWaitOptions{Now: nowFn, Sleep: sleepFn},
		)
		if err != nil {
			t.Fatalf("等待秒传失败：%v", err)
		}
		if calls != 0 || outcome.Result != first || outcome.Attempts != 0 {
			t.Fatalf("不应等待，calls=%d outcome=%+v", calls, outcome)
		}
	})

	t.Run("超时后按配置跳过真实上传", func(t *testing.T) {
		nowFn, sleepFn, _ := newVirtualClock()
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{Enabled: true, Timeout: time.Second, Interval: time.Second, SkipUpload: true},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				return &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-2"}, nil
			},
			RapidUploadWaitOptions{Now: nowFn, Sleep: sleepFn},
		)
		if err != nil {
			t.Fatalf("等待秒传失败：%v", err)
		}
		if !outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonTimeout || !outcome.SkipUpload || outcome.Attempts != 1 {
			t.Fatalf("超时结果 = %+v", outcome)
		}
	})

	t.Run("固定间隔末次休眠预留探测窗且不加抖动", func(t *testing.T) {
		nowFn, sleepFn, sleeps := newVirtualClock()
		var observedBudget time.Duration
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{Enabled: true, Timeout: 1500 * time.Millisecond, Interval: time.Second, MaxInterval: 0},
			1024,
			func(reinitCtx context.Context) (*UploadInitResult, error) {
				if dl, ok := reinitCtx.Deadline(); ok {
					observedBudget = time.Until(dl)
				}
				return &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-2"}, nil
			},
			RapidUploadWaitOptions{
				Now:         nowFn,
				Sleep:       sleepFn,
				JitterRatio: func() float64 { return 1.0 },
			},
		)
		if err != nil {
			t.Fatalf("等待秒传失败：%v", err)
		}
		if !outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonTimeout || outcome.Attempts != 2 {
			t.Fatalf("超时结果 = %+v", outcome)
		}
		if len(*sleeps) != 2 || (*sleeps)[0] != time.Second || (*sleeps)[1] <= 0 || (*sleeps)[1] >= 500*time.Millisecond {
			t.Fatalf("固定间隔应首轮无抖动 1s、末轮裁剪并留出探测窗，sleeps=%v", *sleeps)
		}
		if observedBudget <= 0 {
			t.Fatalf("末次探测应保留正剩余预算，实际=%s", observedBudget)
		}
	})

	t.Run("默认 1800s 与 5 次配置预留末次探测窗不丢第 5 次尝试", func(t *testing.T) {
		now := time.Unix(1_700_000_000, 0)
		start := now
		var sleeps []time.Duration
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{
				Enabled:     true,
				Interval:    60 * time.Second,
				MaxInterval: 900 * time.Second,
				Timeout:     1800 * time.Second,
				MaxAttempts: 5,
			},
			1024,
			func(reinitCtx context.Context) (*UploadInitResult, error) {
				if _, ok := reinitCtx.Deadline(); !ok {
					t.Fatal("有总超时上限时 reinitCtx 必须携带截止时间")
				}
				now = now.Add(500 * time.Millisecond)
				return &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-2"}, nil
			},
			RapidUploadWaitOptions{
				Now: func() time.Time { return now },
				Sleep: func(_ context.Context, d time.Duration) error {
					sleeps = append(sleeps, d)
					now = now.Add(d)
					return nil
				},
				JitterRatio: func() float64 { return 0 },
			},
		)
		if err != nil {
			t.Fatalf("默认配置等待秒传不应失败：%v", err)
		}
		if outcome.Attempts != 5 || !outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonMaxAttempts {
			t.Fatalf("默认配置应完整完成 5 次探测：outcome=%+v sleeps=%v", outcome, sleeps)
		}
		if elapsed := now.Sub(start); elapsed > 1800*time.Second {
			t.Fatalf("总耗时超出 1800s 上限：elapsed=%s", elapsed)
		}
		if len(sleeps) != 5 || sleeps[4] <= 0 || sleeps[4] >= 900*time.Second {
			t.Fatalf("第 5 档应按剩余预算裁剪休眠并留出探测窗：sleeps=%v", sleeps)
		}
	})

	t.Run("慢回包受剩余总预算约束并在耗尽时保留上次有效结果", func(t *testing.T) {
		started := time.Now()
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{
				Enabled:    true,
				Interval:   15 * time.Millisecond,
				Timeout:    60 * time.Millisecond,
				SkipUpload: true,
			},
			1024,
			func(reinitCtx context.Context) (*UploadInitResult, error) {
				<-reinitCtx.Done()
				return nil, reinitCtx.Err()
			},
			RapidUploadWaitOptions{},
		)
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("等待预算耗尽应平稳返回超时结果而非错误：%v", err)
		}
		if !outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonTimeout || !outcome.SkipUpload {
			t.Fatalf("预算耗尽结果异常：%+v", outcome)
		}
		if outcome.Result != first {
			t.Fatalf("预算耗尽时应保留上次有效调度结果：got=%+v want=%+v", outcome.Result, first)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("总等待时间未被预算约束：elapsed=%s", elapsed)
		}
	})

	t.Run("区分父上下文取消与预算充足时的单次网络超时", func(t *testing.T) {
		nowFn, sleepFn, _ := newVirtualClock()

		// 1. 总预算仍充足（1800s），reinit 返回自身网络超时（reinitCtx 未到期）应作为错误返回
		_, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{Enabled: true, Interval: 60 * time.Second, Timeout: 1800 * time.Second, SkipUpload: true},
			1024,
			func(reinitCtx context.Context) (*UploadInitResult, error) {
				if reinitCtx.Err() != nil {
					t.Fatalf("总预算充足时 reinitCtx 不应过期：%v", reinitCtx.Err())
				}
				return nil, fmt.Errorf("单次 HTTP 请求超时：%w", context.DeadlineExceeded)
			},
			RapidUploadWaitOptions{Now: nowFn, Sleep: sleepFn},
		)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("预算充足时的单次网络超时应返回错误，实际 err=%v", err)
		}

		// 2. 父 ctx 主动取消时即使同时触发 reinitCtx 取消也必须返回 context.Canceled（不得误判为正常超时跳过或继续上传）
		parentCtx, cancelParent := context.WithCancel(t.Context())
		outcome, err := WaitForRapidUpload(
			parentCtx,
			first,
			RapidUploadWaitPolicy{Enabled: true, Interval: 10 * time.Millisecond, Timeout: 2 * time.Second, SkipUpload: true},
			1024,
			func(reinitCtx context.Context) (*UploadInitResult, error) {
				cancelParent()
				<-reinitCtx.Done()
				return nil, reinitCtx.Err()
			},
			RapidUploadWaitOptions{Now: nowFn, Sleep: sleepFn},
		)
		if !errors.Is(err, context.Canceled) || outcome.TimedOut {
			t.Fatalf("父 ctx 取消应优先返回 context.Canceled 且不标记 TimedOut：err=%v outcome=%+v", err, outcome)
		}
	})

	t.Run("有界 2x 退避与对称抖动及双上限次数先到", func(t *testing.T) {
		nowFn, sleepFn, sleeps := newVirtualClock()
		// 60s -> 120s -> 240s -> 480s -> 900s，叠加 -10% 抖动：54s, 108s, 216s, 432s, 810s（合计 1620s < 1800s，次数先到）
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{
				Enabled:     true,
				Interval:    60 * time.Second,
				MaxInterval: 900 * time.Second,
				Timeout:     1800 * time.Second,
				MaxAttempts: 5,
				SkipUpload:  true,
			},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				return &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-2"}, nil
			},
			RapidUploadWaitOptions{
				Now:         nowFn,
				Sleep:       sleepFn,
				JitterRatio: func() float64 { return -1.0 },
			},
		)
		if err != nil {
			t.Fatalf("等待秒传失败：%v", err)
		}
		if !outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonMaxAttempts || !outcome.SkipUpload || outcome.Attempts != 5 {
			t.Fatalf("次数先到结果异常：%+v", outcome)
		}
		want := []time.Duration{
			54 * time.Second,
			108 * time.Second,
			216 * time.Second,
			432 * time.Second,
			810 * time.Second,
		}
		if len(*sleeps) != len(want) {
			t.Fatalf("sleep 次数 = %d，期望 %d，sleeps=%v", len(*sleeps), len(want), *sleeps)
		}
		for i := range want {
			if (*sleeps)[i] != want[i] {
				t.Fatalf("第 %d 次 sleep = %s，期望 %s，sleeps=%v", i+1, (*sleeps)[i], want[i], *sleeps)
			}
		}
	})

	t.Run("真实耗时（含限流冷却）触发超时先到不再多发 init", func(t *testing.T) {
		now := time.Unix(1_700_000_000, 0)
		var sleeps []time.Duration
		calls := 0
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{
				Enabled:     true,
				Interval:    60 * time.Second,
				MaxInterval: 900 * time.Second,
				Timeout:     180 * time.Second,
				MaxAttempts: 5,
			},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				calls++
				// 模拟第 1 次 reinit 遭遇 115 限流冷却耗时 130s，加上 60s sleep 已超 180s 超时
				now = now.Add(130 * time.Second)
				return &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-2"}, nil
			},
			RapidUploadWaitOptions{
				Now: func() time.Time { return now },
				Sleep: func(_ context.Context, d time.Duration) error {
					sleeps = append(sleeps, d)
					now = now.Add(d)
					return nil
				},
				JitterRatio: func() float64 { return 0 },
			},
		)
		if err != nil {
			t.Fatalf("等待秒传失败：%v", err)
		}
		if calls != 1 || len(sleeps) != 1 || !outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonTimeout {
			t.Fatalf("真实耗时耗尽超时应立即停止：calls=%d sleeps=%v outcome=%+v", calls, sleeps, outcome)
		}
	})

	t.Run("纯按次数模式与跨重启扣减预算及退避档位接续", func(t *testing.T) {
		nowFn, sleepFn, sleeps := newVirtualClock()
		calls := 0
		// 历史已尝试 2 次，最大 4 次，Timeout=0 -> 仅再执行第 3、4 档（240s, 480s）
		outcome, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{
				Enabled:     true,
				Interval:    60 * time.Second,
				MaxInterval: 900 * time.Second,
				Timeout:     0,
				MaxAttempts: 4,
				SkipUpload:  true,
			},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				calls++
				return &UploadInitResult{Status: UploadInitStatusNeedUpload, PickCode: "pick-2"}, nil
			},
			RapidUploadWaitOptions{
				InitialAttempts: 2,
				Now:             nowFn,
				Sleep:           sleepFn,
				JitterRatio:     func() float64 { return 0 },
			},
		)
		if err != nil {
			t.Fatalf("等待秒传失败：%v", err)
		}
		if calls != 2 || outcome.Attempts != 2 || !outcome.TimedOut || outcome.StopReason != RapidUploadWaitStopReasonMaxAttempts || !outcome.SkipUpload {
			t.Fatalf("跨重启扣减结果异常：calls=%d outcome=%+v", calls, outcome)
		}
		if len(*sleeps) != 2 || (*sleeps)[0] != 240*time.Second || (*sleeps)[1] != 480*time.Second {
			t.Fatalf("退避档位接续异常：sleeps=%v，期望 [4m0s 8m0s]", *sleeps)
		}

		// 若历史次数已达上限，应零 reinit 立即结束等待
		exhaustedCalls := 0
		exhausted, err := WaitForRapidUpload(
			t.Context(),
			first,
			RapidUploadWaitPolicy{Enabled: true, Interval: 60 * time.Second, MaxAttempts: 4, SkipUpload: true},
			1024,
			func(context.Context) (*UploadInitResult, error) {
				exhaustedCalls++
				return &UploadInitResult{Status: UploadInitStatusNeedUpload}, nil
			},
			RapidUploadWaitOptions{InitialAttempts: 4, Now: nowFn, Sleep: sleepFn},
		)
		if err != nil {
			t.Fatalf("已达上限不应返回错误：%v", err)
		}
		if exhaustedCalls != 0 || exhausted.Attempts != 0 || !exhausted.TimedOut || exhausted.StopReason != RapidUploadWaitStopReasonMaxAttempts || !exhausted.SkipUpload {
			t.Fatalf("已达上限应立即结束：calls=%d outcome=%+v", exhaustedCalls, exhausted)
		}
	})

	t.Run("stops immediately on sign statuses 6, 7, 8 without timing out", func(t *testing.T) {
		for _, status := range []int{
			UploadInitStatusSignFailed,
			UploadInitStatusNeedSign,
			UploadInitStatusSignRejected,
		} {
			nowFn, sleepFn, _ := newVirtualClock()
			calls := 0
			outcome, err := WaitForRapidUpload(
				t.Context(),
				first,
				RapidUploadWaitPolicy{Enabled: true, Timeout: 5 * time.Second, Interval: time.Second, SkipUpload: true},
				1024,
				func(context.Context) (*UploadInitResult, error) {
					calls++
					return &UploadInitResult{Status: status, SignKey: "k", SignCheck: "0-1"}, nil
				},
				RapidUploadWaitOptions{Now: nowFn, Sleep: sleepFn},
			)
			if err != nil {
				t.Fatalf("status=%d 不应返回内部错误：%v", status, err)
			}
			if calls != 1 || outcome.Attempts != 1 {
				t.Fatalf("status=%d 应在首次返回后立即停止等待，calls=%d attempts=%d", status, calls, outcome.Attempts)
			}
			if outcome.TimedOut || outcome.SkipUpload {
				t.Fatalf("status=%d 不应标记为超时或跳过上传：%+v", status, outcome)
			}
			if outcome.Result == nil || outcome.Result.Status != status {
				t.Fatalf("status=%d 返回结果异常：%+v", status, outcome.Result)
			}
		}
	})
}

func decodeBase64JSON(t *testing.T, value string) map[string]string {
	t.Helper()

	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("base64 解码失败：%v", err)
	}
	var data map[string]string
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("JSON 解码失败：%v", err)
	}
	return data
}
