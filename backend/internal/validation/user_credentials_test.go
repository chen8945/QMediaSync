package validation

import (
	"errors"
	"strings"
	"testing"
)

func TestUserPasswordByteLengthLimit(t *testing.T) {
	tests := []struct {
		name        string
		password    string
		wantErr     bool
		wantMessage string
	}{
		{
			name:     "72_ascii_bytes_passes",
			password: strings.Repeat("a", 71) + "1",
		},
		{
			name:        "73_ascii_bytes_fails",
			password:    strings.Repeat("a", 72) + "1",
			wantErr:     true,
			wantMessage: "长度不能超过 72 字节",
		},
		{
			name:     "72_utf8_bytes_cjk_and_digits_passes",
			password: strings.Repeat("密", 23) + "123",
		},
		{
			name:     "72_utf8_bytes_cjk_and_punct_passes",
			password: strings.Repeat("密", 23) + "！",
		},
		{
			name:        "72_utf8_bytes_pure_cjk_hits_letter_rule_not_byte_limit",
			password:    strings.Repeat("密", 24),
			wantErr:     true,
			wantMessage: "不能是纯数字或纯字母",
		},
		{
			name:        "73_utf8_bytes_24_cjk_plus_digit_fails",
			password:    strings.Repeat("密", 24) + "1",
			wantErr:     true,
			wantMessage: "长度不能超过 72 字节",
		},
		{
			name:        "76_utf8_bytes_25_cjk_plus_digit_fails",
			password:    strings.Repeat("密", 25) + "1",
			wantErr:     true,
			wantMessage: "长度不能超过 72 字节",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := UserPassword("password", tc.password)
			if (err != nil) != tc.wantErr {
				t.Fatalf("UserPassword(len=%d bytes) error = %v, wantErr %v", len(tc.password), err, tc.wantErr)
			}
			if !tc.wantErr {
				return
			}
			fieldErr, ok := errors.AsType[Error](err)
			if !ok || fieldErr.Field != "password" || fieldErr.Message != tc.wantMessage {
				t.Fatalf("UserPassword() error = %#v, want field=%q message=%q", err, "password", tc.wantMessage)
			}
		})
	}
}

func TestLoginCredentialsAllowsOver72BytePassword(t *testing.T) {
	overlongASCII := strings.Repeat("a", 72) + "1"
	overlongCJK := strings.Repeat("密", 25) + "1"
	for _, password := range []string{overlongASCII, overlongCJK} {
		if err := LoginCredentials("username", "admin", "password", password); err != nil {
			t.Fatalf("LoginCredentials() should not reject over-72-byte password (len=%d): %v", len(password), err)
		}
	}
}
