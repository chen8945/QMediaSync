package playback

import "testing"

func TestFileURLRequestsValidate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		validate func() error
		wantErr  bool
	}{
		{
			name:     "remote_pickcode_valid",
			validate: (RemoteFileURLRequest{PickCode: "abc", Force: 1}).Validate,
		},
		{
			name:     "remote_pickcode_empty",
			validate: (RemoteFileURLRequest{}).Validate,
			wantErr:  true,
		},
		{
			name:     "remote_force_invalid",
			validate: (RemoteFileURLRequest{PickCode: "abc", Force: 2}).Validate,
			wantErr:  true,
		},
		{
			name:     "openlist_valid",
			validate: (OpenListFileURLRequest{AccountID: 1, Path: "/movie.mp4"}).Validate,
		},
		{
			name:     "openlist_missing_account",
			validate: (OpenListFileURLRequest{Path: "/movie.mp4"}).Validate,
			wantErr:  true,
		},
		{
			name:     "openlist_missing_path",
			validate: (OpenListFileURLRequest{AccountID: 1}).Validate,
			wantErr:  true,
		},
		{
			name:     "openlist_blank_path",
			validate: (OpenListFileURLRequest{AccountID: 1, Path: "   "}).Validate,
			wantErr:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate() error = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
		})
	}
}

func TestProxy115RequestValidate(t *testing.T) {
	t.Run("115 CDN URL 通过", func(t *testing.T) {
		req := Proxy115Request{URL: "https://cdn.115cdn.net/file.mp4"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("未知域名失败", func(t *testing.T) {
		req := Proxy115Request{URL: "https://example.com/file.mp4"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("合法 ticket 通过且互斥", func(t *testing.T) {
		ticket := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		if _, err := ParseProxy115Query("baidupan=1&ticket=" + ticket); err != nil {
			t.Fatalf("ParseProxy115Query(ticket) error = %v", err)
		}
		if _, err := ParseProxy115Query("url=https%3A%2F%2Fcdn.115cdn.net%2Fa.mp4&ticket=" + ticket); err == nil {
			t.Fatal("同时传 url 和 ticket 应被拒绝")
		}
		if _, err := ParseProxy115Query("ticket=short"); err == nil {
			t.Fatal("非法短 ticket 应被拒绝")
		}
	})
}
