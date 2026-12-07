package v115open

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"qmediasync/internal/cloudkit"
)

// OpenAPIError 保留 115 开放平台返回的原始错误信息，并实现 cloudkit.UpstreamError。
type OpenAPIError struct {
	Code       int
	Message    string
	HTTPStatus int
	RetryAfter time.Duration
}

var _ cloudkit.UpstreamError = (*OpenAPIError)(nil)

func isRateLimitCode(code int) bool {
	switch code {
	case REQUEST_MAX_LIMIT_CODE, REQUEST_RATE_LIMIT_CODE, REFRESH_TOO_FREQUENT, 590075:
		return true
	}
	return false
}

func rateLimitCodeFromResp(resp *RespBaseBool[json.RawMessage]) int {
	if resp == nil {
		return 0
	}
	if isRateLimitCode(resp.Code) {
		return resp.Code
	}
	if isRateLimitCode(resp.Errno) {
		return resp.Errno
	}
	return 0
}

func NewOpenAPIError(code int, message string) *OpenAPIError {
	if message == "" {
		message = "未知错误"
	}
	return &OpenAPIError{Code: code, Message: message}
}

func NewOpenAPIResponseError(code int, errno int, message string, errorText string, fallback string) error {
	if code == 0 {
		code = errno
	}
	if message == "" {
		message = errorText
	}
	if code == 0 && message == "" {
		return fmt.Errorf("%s", fallback)
	}
	return NewOpenAPIError(code, message)
}

func (e *OpenAPIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == 0 {
		return fmt.Sprintf("115 接口错误：%s", e.Message)
	}
	return fmt.Sprintf("115 接口错误（%d）：%s", e.Code, e.Message)
}

// HTTPStatusCode 返回上游响应的 HTTP 状态码。
func (e *OpenAPIError) HTTPStatusCode() int {
	if e == nil {
		return 0
	}
	return e.HTTPStatus
}

// UpstreamCode 返回 115 开放平台业务错误码。
func (e *OpenAPIError) UpstreamCode() int {
	if e == nil {
		return 0
	}
	return e.Code
}

// IsRateLimited 判断该错误是否属于 115 限流响应。
func (e *OpenAPIError) IsRateLimited() bool {
	if e == nil {
		return false
	}
	if e.HTTPStatus == http.StatusTooManyRequests {
		return true
	}
	return isRateLimitCode(e.Code)
}

// RetryAfterDuration 返回上游 Retry-After 解析后的退避等待时间。
func (e *OpenAPIError) RetryAfterDuration() time.Duration {
	if e == nil {
		return 0
	}
	return e.RetryAfter
}

// isRetryableOpenAPIError 判断普通 SDK 请求失败是否值得在重试额度内重试。
// 明确业务拒绝、认证/权限错误、4xx 及响应体超限立即短路；
// 网络/传输错误、解析失败、502/503/504（及无业务码的 5xx）和明确可重试的 40140121 允许重试。
// 限流错误由调用方按限流分支单独决定是否冷却后重试。
func isRetryableOpenAPIError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, cloudkit.ErrResponseTooLarge) {
		return false
	}
	if apiErr, ok := errors.AsType[*OpenAPIError](err); ok {
		if apiErr.IsRateLimited() {
			return false
		}
		if apiErr.Code == TOKEN_REFRESH_FAIL {
			return true
		}
		switch apiErr.HTTPStatus {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		if apiErr.HTTPStatus >= http.StatusInternalServerError && apiErr.Code == 0 {
			return true
		}
		return false
	}
	return true
}

// IsRefreshTokenDead 判断刷新访问凭证返回的错误是否表示 refresh_token 已无法继续使用。
// 仅 115 明确判定 refresh_token 无效、过期或校验失败时返回 true；
// 网络错误和可重试的业务失败（如频控、40140121）返回 false，调用方应保留凭据等待下次刷新。
func IsRefreshTokenDead(err error) bool {
	if err == nil {
		return false
	}
	apiErr, ok := errors.AsType[*OpenAPIError](err)
	if !ok {
		return false
	}
	switch apiErr.Code {
	case REFRESH_TOKEN_FORMAT_INVALID, REFRESH_TOKEN_SIGN_INVALID, REFRESH_TOKEN_INVALID, REFRESH_TOKEN_EXPIRED, REFRESH_TOKEN_CHECK_FAILED:
		return true
	}
	return false
}

// ErrDownloadURLNotReady 表示成功响应暂未包含可用下载地址。
var ErrDownloadURLNotReady = errors.New("115 下载地址尚未就绪")

// ErrEmptyPathDetail 表示路径查询成功但返回空数组，不能据此确认目录已删除。
var ErrEmptyPathDetail = errors.New("115 未返回目录详情")

// ErrPlaybackRequestNotSent 表示播放请求在发送 HTTP 前已退出，远端操作尚未执行。
var ErrPlaybackRequestNotSent = errors.New("115 播放请求未发送")

func playbackResponseError(status int, resp *RespBaseBool[json.RawMessage]) *OpenAPIError {
	code := 0
	if resp != nil {
		code = resp.Code
		if code == 0 {
			code = resp.Errno
		}
	}
	// 不把远端消息拼入播放日志，消息可能回显访问凭据或带签名的 URL。
	message := "115 播放接口请求失败"
	switch code {
	case 70004, 31004:
		message = "115 文件尚未上传完整"
	case 231011:
		message = "115 文件已删除"
	case 430004:
		message = "115 文件（夹）不存在或已删除"
	case 590075:
		message = "115 操作过于频繁"
	case 91005:
		message = "115 空间不足，无法复制文件"
	case 50003, 50015:
		message = "115 文件提取码不存在或已删除"
	}
	return &OpenAPIError{Code: code, HTTPStatus: status, Message: message}
}

// IsRateLimited 根据 HTTP 状态和已知 115 错误码判断限流。
func IsRateLimited(err error) bool {
	apiErr, ok := errors.AsType[*OpenAPIError](err)
	if !ok {
		return false
	}
	return apiErr.IsRateLimited()
}

// IsAlreadyDeleted 判断目标是否已被 115 明确标记为不存在或已删除，供清理幂等收敛。
func IsAlreadyDeleted(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	apiErr, ok := errors.AsType[*OpenAPIError](err)
	if !ok || (apiErr.HTTPStatus != 0 &&
		(apiErr.HTTPStatus < http.StatusOK || apiErr.HTTPStatus >= http.StatusMultipleChoices)) {
		return false
	}
	return apiErr.Code == 231011 || apiErr.Code == 430004
}

// IsPlaybackRetryable 判断副本取链是否值得在播放总时限内短暂重试。
// 未知业务错误、授权错误、限流和调用方取消均不在此处重试。
func IsPlaybackRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || IsRateLimited(err) {
		return false
	}
	if errors.Is(err, ErrDownloadURLNotReady) {
		return true
	}
	if apiErr, ok := errors.AsType[*OpenAPIError](err); ok {
		if apiErr.HTTPStatus == http.StatusUnauthorized || apiErr.HTTPStatus == http.StatusForbidden {
			return false
		}
		if apiErr.Code == 70004 || apiErr.Code == 31004 {
			return true
		}
		if apiErr.Code != 0 {
			return false
		}
		return apiErr.HTTPStatus == http.StatusRequestTimeout || apiErr.HTTPStatus >= http.StatusInternalServerError
	}
	_, ok := errors.AsType[net.Error](err)
	return ok
}

// IsDeletionBusy 判断 115 是否仍在执行上一项删除操作。
func IsDeletionBusy(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	apiErr, ok := errors.AsType[*OpenAPIError](err)
	return ok && apiErr.Code == 990019 && (apiErr.HTTPStatus == 0 || (apiErr.HTTPStatus >= 200 && apiErr.HTTPStatus < 300))
}
