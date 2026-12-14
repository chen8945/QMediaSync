package requests

import (
	"errors"
	"strings"
	"testing"

	"qmediasync/internal/validation"
)

func TestUserSettingsRequestValidate(t *testing.T) {
	tests := []struct {
		name      string
		req       ChangeUserCredentialRequest
		wantErr   bool
		wantField string
	}{
		{name: "只修改用户名通过", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password"}},
		{name: "修改用户名和密码通过", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "secret1"}},
		{name: "携带可选 TOTP 通过", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "secret1", TOTPCode: "123456"}},
		{name: "当前密码缺失失败", req: ChangeUserCredentialRequest{Username: "admin", NewPassword: "secret1"}, wantErr: true, wantField: "current_password"},
		{name: "当前密码仅空白失败", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "   ", NewPassword: "secret1"}, wantErr: true, wantField: "current_password"},
		{name: "用户名为空失败", req: ChangeUserCredentialRequest{Username: " ", CurrentPassword: "old-password"}, wantErr: true, wantField: "username"},
		{name: "用户名过短失败", req: ChangeUserCredentialRequest{Username: "ab", CurrentPassword: "old-password"}, wantErr: true, wantField: "username"},
		{name: "用户名过长失败", req: ChangeUserCredentialRequest{Username: "abcdefghijklmnopqrstu", CurrentPassword: "old-password"}, wantErr: true, wantField: "username"},
		{name: "中文用户名失败", req: ChangeUserCredentialRequest{Username: "管理员", CurrentPassword: "old-password"}, wantErr: true, wantField: "username"},
		{name: "符号用户名失败", req: ChangeUserCredentialRequest{Username: "admin_user", CurrentPassword: "old-password"}, wantErr: true, wantField: "username"},
		{name: "密码过短失败", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "12345"}, wantErr: true, wantField: "new_password"},
		{name: "纯数字密码失败", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "123456"}, wantErr: true, wantField: "new_password"},
		{name: "纯字母密码失败", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "secret"}, wantErr: true, wantField: "new_password"},
		{name: "新增 Unicode 字母仍拒绝纯字母密码", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "\u1c89\u1c89\u1c89\u1c89\u1c89\u1c89"}, wantErr: true, wantField: "new_password"},
		{name: "新增 Unicode 数字仍拒绝纯数字密码", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "\U00011bf0\U00011bf1\U00011bf2\U00011bf3\U00011bf4\U00011bf5"}, wantErr: true, wantField: "new_password"},
		{name: "Unicode 字母数字混合密码通过", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: "\u1c89\u1c89\u1c89\U00011bf0\U00011bf1\U00011bf2"}},
		{name: "72字节密码通过", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: strings.Repeat("a", 71) + "1"}},
		{name: "73字节ASCII密码失败", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: strings.Repeat("a", 72) + "1"}, wantErr: true, wantField: "new_password"},
		{name: "76字节中文混合密码失败", req: ChangeUserCredentialRequest{Username: "admin", CurrentPassword: "old-password", NewPassword: strings.Repeat("密", 25) + "1"}, wantErr: true, wantField: "new_password"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantField != "" {
				fieldErr, ok := errors.AsType[validation.Error](err)
				if !ok || fieldErr.Field != tt.wantField {
					t.Fatalf("Validate() field error = %#v, want field %q", err, tt.wantField)
				}
			}
		})
	}
}

func TestLoginRequestValidate(t *testing.T) {
	tests := []struct {
		name    string
		req     LoginRequest
		wantErr bool
	}{
		{name: "用户名和密码通过", req: LoginRequest{Username: "admin", Password: "secret"}},
		{name: "用户名会去除空白后校验", req: LoginRequest{Username: " admin ", Password: "secret"}},
		{name: "兼容旧版两字符用户名", req: LoginRequest{Username: "ab", Password: "secret"}},
		{name: "兼容旧版短密码", req: LoginRequest{Username: "admin", Password: "12345"}},
		{name: "Unicode 分类更新不拦截旧密码登录", req: LoginRequest{Username: "admin", Password: "\u1c89\u1c89\u1c89\u1c89\u1c89\u1c89"}},
		{name: "登录允许二十字符用户名", req: LoginRequest{Username: "abcdefghijklmnopqrst", Password: "secret"}},
		{name: "登录保留用户名长度上限", req: LoginRequest{Username: "abcdefghijklmnopqrstu", Password: "secret"}, wantErr: true},
		{name: "密码只校验非空", req: LoginRequest{Username: "admin", Password: " "}},
		{name: "用户名为空失败", req: LoginRequest{Username: " ", Password: "secret"}, wantErr: true},
		{name: "密码为空失败", req: LoginRequest{Username: "admin", Password: ""}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestEnableTwoFactorRequestValidate(t *testing.T) {
	tests := []struct {
		name      string
		req       EnableTwoFactorRequest
		wantErr   bool
		wantField string
	}{
		{name: "当前密码和验证码通过", req: EnableTwoFactorRequest{CurrentPassword: "secret", TOTPCode: "123456"}},
		{name: "当前密码缺失失败", req: EnableTwoFactorRequest{TOTPCode: "123456"}, wantErr: true, wantField: "current_password"},
		{name: "当前密码仅空白失败", req: EnableTwoFactorRequest{CurrentPassword: " ", TOTPCode: "123456"}, wantErr: true, wantField: "current_password"},
		{name: "验证码为空失败", req: EnableTwoFactorRequest{CurrentPassword: "secret", TOTPCode: " "}, wantErr: true, wantField: "totp_code"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantField != "" {
				fieldErr, ok := errors.AsType[validation.Error](err)
				if !ok || fieldErr.Field != tt.wantField {
					t.Fatalf("Validate() field error = %#v, want field %q", err, tt.wantField)
				}
			}
		})
	}
}

func TestDisableTwoFactorRequestValidate(t *testing.T) {
	tests := []struct {
		name    string
		req     DisableTwoFactorRequest
		wantErr bool
	}{
		{name: "密码和验证码通过", req: DisableTwoFactorRequest{Password: "secret", TOTPCode: "123456"}},
		{name: "密码为空失败", req: DisableTwoFactorRequest{Password: "", TOTPCode: "123456"}, wantErr: true},
		{name: "验证码为空失败", req: DisableTwoFactorRequest{Password: "secret", TOTPCode: " "}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
