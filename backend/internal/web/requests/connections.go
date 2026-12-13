package requests

import (
	"strings"

	"qmediasync/internal/validation"
)

// AccountIDRequest 账号 ID 请求。
type AccountIDRequest struct {
	AccountID uint `json:"account_id" form:"account_id"`
}

// Validate 校验账号 ID 请求。
func (r AccountIDRequest) Validate() error {
	return validation.PositiveID("account_id", r.AccountID)
}

// OAuthURLRequest OAuth 登录地址请求。
type OAuthURLRequest struct {
	AccountID       uint   `json:"account_id" form:"account_id"`
	RedirectURL     string `json:"redirect_url" form:"redirect_url"`
	AuthorizationID string `json:"authorization_id" form:"authorization_id"`
}

// Validate 校验 OAuth 登录地址请求。
func (r OAuthURLRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	if err := validation.HTTPURL("redirect_url", r.RedirectURL, true); err != nil {
		return err
	}
	return validateAuthorizationID(r.AuthorizationID)
}

// OAuthConfirmRequest OAuth 确认请求。
type OAuthConfirmRequest struct {
	AccountID       uint              `json:"account_id" form:"account_id"`
	AuthorizationID string            `json:"authorization_id" form:"authorization_id"`
	Data            string            `json:"data" form:"data"`
	Payload         map[string]string `json:"payload" form:"payload"`
}

// Validate 校验 OAuth 确认请求。
func (r OAuthConfirmRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	if strings.TrimSpace(r.Data) == "" && len(r.Payload) == 0 {
		return validation.New("data", "data 和 payload 不能同时为空")
	}
	return validateAuthorizationID(r.AuthorizationID)
}

// OAuthStatusRequest OAuth 状态请求。
type OAuthStatusRequest struct {
	AccountID       uint   `json:"account_id" form:"account_id"`
	State           string `json:"state" form:"state"`
	AuthorizationID string `json:"authorization_id" form:"authorization_id"`
}

// Validate 校验 OAuth 状态请求。
func (r OAuthStatusRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	if err := validation.Length("state", r.State, 1, 512); err != nil {
		return err
	}
	return validateAuthorizationID(r.AuthorizationID)
}

// QRCodeOpenRequest 获取二维码请求。
type QRCodeOpenRequest struct {
	AccountID       uint   `json:"account_id" form:"account_id"`
	AuthorizationID string `json:"authorization_id" form:"authorization_id"`
}

// Validate 校验获取二维码请求。
func (r QRCodeOpenRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	return validateAuthorizationID(r.AuthorizationID)
}

// QRCodeStatusRequest 二维码状态请求。
type QRCodeStatusRequest struct {
	UID             string `json:"uid" form:"uid"`
	AccountID       uint   `json:"account_id" form:"account_id"`
	AuthorizationID string `json:"authorization_id" form:"authorization_id"`
}

// Validate 校验二维码状态请求。
func (r QRCodeStatusRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	if err := validation.Length("uid", r.UID, 1, 512); err != nil {
		return err
	}
	return validateAuthorizationID(r.AuthorizationID)
}

func validateAuthorizationID(id string) error {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	return validation.Length("authorization_id", id, 1, 128)
}

// CleanRequestStatsRequest 清理请求统计请求。
type CleanRequestStatsRequest struct {
	Days int `json:"days"`
}

// Validate 校验清理请求统计请求。
func (r CleanRequestStatsRequest) Validate() error {
	return validation.RangeInt("days", r.Days, 1, 365)
}
