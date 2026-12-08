package baidupan

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

func ensureBaiduPanTestLoggers() {
	if helpers.BaiduPanLog == nil {
		helpers.BaiduPanLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
}

func TestIsTokenErrno(t *testing.T) {
	tokenErrnos := []int64{
		errnoTokenAuthFail,
		errnoOpenAPITokenInvalid,
		errnoOpenAPITokenExpired,
		errnoTokenExpired,
		errnoTokenInvalid,
		errnoTokenVerifyFail,
	}
	for _, errno := range tokenErrnos {
		if !isTokenErrno(errno) {
			t.Fatalf("errno %d 应识别为访问凭证错误", errno)
		}
	}
	for _, errno := range []int64{0, 2, -3, 20012, 20013, 31034} {
		if isTokenErrno(errno) {
			t.Fatalf("errno %d 不应识别为访问凭证错误", errno)
		}
	}
}

func TestHandleErrorClassifiesTokenErrno(t *testing.T) {
	ensureBaiduPanTestLoggers()
	tests := []struct {
		name      string
		body      string
		errno     int64
		wantToken bool
	}{
		{name: "身份验证失败", body: `{"errno":-6}`, errno: -6, wantToken: true},
		{name: "OpenAPI access_token 无效", body: `{"errno":110,"errmsg":"Access token invalid"}`, errno: 110, wantToken: true},
		{name: "OpenAPI access_token 已过期", body: `{"errno":111,"errmsg":"Access token expired"}`, errno: 111, wantToken: true},
		{name: "PCS error_code 111 已过期", body: `{"error_code":111,"error_msg":"Access token expired"}`, errno: 111, wantToken: true},
		{name: "access_token 已过期", body: `{"errno":20016}`, errno: 20016, wantToken: true},
		{name: "access_token 无效", body: `{"errno":20017}`, errno: 20017, wantToken: true},
		{name: "access_token 验证未通过", body: `{"errno":31045}`, errno: 31045, wantToken: true},
		{name: "参数错误", body: `{"errno":2}`, errno: 2, wantToken: false},
		{name: "频控错误", body: `{"errno":31034}`, errno: 31034, wantToken: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &Client{}
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tt.body)),
				Header:     make(http.Header),
				Request:    &http.Request{Method: http.MethodGet, URL: &url.URL{}},
			}
			err := client.handleError(nil, resp, nil)
			if err == nil {
				t.Fatal("非零 errno 应返回错误")
			}
			tokenErr, isToken := errors.AsType[*TokenInvalidError](err)
			if isToken != tt.wantToken {
				t.Fatalf("errno %d 的凭证错误判定 = %v，期望 %v（错误：%v）", tt.errno, isToken, tt.wantToken, err)
			}
			if tt.wantToken && tokenErr.Errno != tt.errno {
				t.Fatalf("TokenInvalidError 应保留原始 errno %d，实际 %d", tt.errno, tokenErr.Errno)
			}
			if tt.wantToken && tokenErr.Detail == "" {
				t.Fatal("TokenInvalidError 应携带错误描述")
			}
		})
	}
}

func TestHandleErrorPreservesOtherAPIInfo(t *testing.T) {
	ensureBaiduPanTestLoggers()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"errno":0,"info":{"errno":-9}}`)),
		Request:    &http.Request{Method: http.MethodGet, URL: &url.URL{RawQuery: "method=uinfo"}},
	}
	if err := (&Client{}).handleError(nil, resp, struct{}{}); err != nil {
		t.Fatalf("其他接口的 info 不应按文件操作结果解析：%v", err)
	}
}

func TestHandleErrorClassifiesNon2xxResponses(t *testing.T) {
	ensureBaiduPanTestLoggers()

	t.Run("PCS_HTTP_401_400_error_code_111_returns_TokenInvalidError", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			status     int
			body       string
			wantDetail string
		}{
			{
				name:       "401 with error_msg",
				status:     http.StatusUnauthorized,
				body:       `{"error_code":111,"error_msg":"Access token expired"}`,
				wantDetail: "Access token expired",
			},
			{
				name:       "400 ErrorMap fallback",
				status:     http.StatusBadRequest,
				body:       `{"error_code":111}`,
				wantDetail: ErrorMap[111],
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := &http.Response{
					StatusCode: tc.status,
					Body:       io.NopCloser(strings.NewReader(tc.body)),
					Header:     make(http.Header),
					Request:    &http.Request{Method: http.MethodPost, URL: &url.URL{}},
				}
				err := (&Client{}).handleError(nil, resp, nil)
				tokenErr, ok := errors.AsType[*TokenInvalidError](err)
				if !ok || tokenErr.Errno != 111 || tokenErr.Detail != tc.wantDetail {
					t.Fatalf("期望 *TokenInvalidError{Errno:111, Detail:%q}，实际：%T (%v)", tc.wantDetail, err, err)
				}
			})
		}
	})

	t.Run("HTTP_403_400_error_code_31034_returns_rate_limited_APIError", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  int
			body    string
			wantMsg string
		}{
			{
				name:    "403 ErrorMap fallback",
				status:  http.StatusForbidden,
				body:    `{"error_code":31034}`,
				wantMsg: ErrorMap[31034],
			},
			{
				name:    "400 with error_msg",
				status:  http.StatusBadRequest,
				body:    `{"error_code":31034,"error_msg":"hit rate limit"}`,
				wantMsg: "hit rate limit",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := &http.Response{
					StatusCode: tc.status,
					Body:       io.NopCloser(strings.NewReader(tc.body)),
					Header:     http.Header{"Retry-After": {"15"}},
					Request:    &http.Request{Method: http.MethodGet, URL: &url.URL{}},
				}
				err := (&Client{}).handleError(nil, resp, nil)
				apiErr, ok := errors.AsType[*APIError](err)
				if !ok {
					t.Fatalf("期望 *APIError，实际：%T (%v)", err, err)
				}
				if !apiErr.IsRateLimited() || apiErr.HTTPStatusCode() != tc.status || apiErr.UpstreamCode() != 31034 || apiErr.Message != tc.wantMsg {
					t.Fatalf("APIError 分类不符：%+v", apiErr)
				}
				upErr, ok := errors.AsType[cloudkit.UpstreamError](err)
				if !ok || !upErr.IsRateLimited() || upErr.RetryAfterDuration() != 15*time.Second {
					t.Fatalf("UpstreamError 接口行为不符：%+v", upErr)
				}
			})
		}
	})

	t.Run("HTTP_502_HTML_returns_APIError_implementing_UpstreamError", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusBadGateway,
			Body:       io.NopCloser(strings.NewReader(`<html><body>502 Bad Gateway</body></html>`)),
			Header:     http.Header{"Retry-After": {"5"}},
			Request:    &http.Request{Method: http.MethodGet, URL: &url.URL{}},
		}
		err := (&Client{}).handleError(nil, resp, nil)
		apiErr, ok := errors.AsType[*APIError](err)
		if !ok {
			t.Fatalf("HTTP 502 期望 *APIError，实际：%T (%v)", err, err)
		}
		if apiErr.Error() != "百度网盘 HTTP 状态异常：502" {
			t.Fatalf("HTTP 502 错误文案被改变：%q", apiErr.Error())
		}
		upErr, ok := errors.AsType[cloudkit.UpstreamError](err)
		if !ok || upErr.HTTPStatusCode() != http.StatusBadGateway || upErr.UpstreamCode() != 0 || upErr.IsRateLimited() || upErr.RetryAfterDuration() != 5*time.Second {
			t.Fatalf("HTTP 502 UpstreamError 字段不符：status=%d code=%d limited=%v retryAfter=%v",
				upErr.HTTPStatusCode(), upErr.UpstreamCode(), upErr.IsRateLimited(), upErr.RetryAfterDuration())
		}
	})
}
