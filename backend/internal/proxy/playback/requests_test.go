package playback

import "testing"

func TestRemoteFileURLRequestValidate(t *testing.T) {
	t.Run("PickCode 查询通过", func(t *testing.T) {
		req := RemoteFileURLRequest{PickCode: "abc", Force: 1}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("PickCode 为空失败", func(t *testing.T) {
		req := RemoteFileURLRequest{}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("Force 枚举错误失败", func(t *testing.T) {
		req := RemoteFileURLRequest{PickCode: "abc", Force: 2}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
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

func TestOpenListFileURLRequestValidate(t *testing.T) {
	req := OpenListFileURLRequest{AccountID: 1, Path: "/movie.mp4"}
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}
