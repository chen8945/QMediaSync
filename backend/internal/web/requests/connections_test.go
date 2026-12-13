package requests

import "testing"

func TestConnectionRequestValidate(t *testing.T) {
	t.Run("账号 ID 通过", func(t *testing.T) {
		req := AccountIDRequest{AccountID: 1}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})
}

func TestOAuthRequestValidate(t *testing.T) {
	t.Run("OAuth URL 请求通过", func(t *testing.T) {
		req := OAuthURLRequest{AccountID: 1, RedirectURL: "https://example.com/callback"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("OAuth URL redirect 非法失败", func(t *testing.T) {
		req := OAuthURLRequest{AccountID: 1, RedirectURL: "ftp://example.com"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("OAuth Confirm 缺少 data 和 payload 失败", func(t *testing.T) {
		req := OAuthConfirmRequest{AccountID: 1}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("OAuth Status 通过", func(t *testing.T) {
		req := OAuthStatusRequest{AccountID: 1, State: "state"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})
}

func TestConnectionAuxRequestValidate(t *testing.T) {
	t.Run("清理统计天数超限失败", func(t *testing.T) {
		req := CleanRequestStatsRequest{Days: 366}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
}
