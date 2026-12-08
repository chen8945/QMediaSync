package urls_test

import (
	"testing"

	"qmediasync/internal/proxy/emby302/util/urls"
)

func TestIsRemote(t *testing.T) {
	type args struct {
		path string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{name: "rtp", args: args{path: "rtp://1.2.3.4:9999"}, want: true},
		{name: "http", args: args{path: "http://localhost:8095/emby/videos/53507/stream"}, want: true},
		{name: "https", args: args{path: "https://localhost:8095/emby/videos/53507/stream"}, want: true},
		{name: "file-unix", args: args{path: "/usr/local/app/test.mp4"}, want: false},
		{name: "file-windows", args: args{path: `D:\user\local\app\test.mp4`}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := urls.IsRemote(tt.args.path); got != tt.want {
				t.Errorf("IsRemote() = %v, 期望 %v", got, tt.want)
			}
		})
	}
}

func TestUnescape(t *testing.T) {
	type args struct {
		rawUrl string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "1", args: args{rawUrl: "/mnt/openlist/189/Anime/%E5%87%A1%E4%BA%BA%E4%BF%AE%E4%BB%99%E4%BC%A0%20%282020%29/Season%201/S01E002.2160p.WEB-DL.H264.AAC.mp4"}, want: "/mnt/openlist/189/Anime/凡人修仙传 (2020)/Season 1/S01E002.2160p.WEB-DL.H264.AAC.mp4"},
		{name: "2", args: args{rawUrl: "http://openlist:5244/d/%E8%BF%90%E5%8A%A8/%E5%AE%89%E5%B0%8F%E9%9B%A8%E8%B7%B3%E7%BB%B3%E8%AF%BE%20(2021)/%E5%AE%89%E5%B0%8F%E9%9B%A8%E8%B7%B3%E7%BB%B3%E8%AF%BE.S01E04.8000%E6%AC%A1.67%E5%88%86%E9%92%9F.1080p.mp4?sign=uuUXEJ0g5rdD4cGc1ZA-Pk00nhp9Vo0GdMxdGRrKT_c=:0"}, want: "http://openlist:5244/d/运动/安小雨跳绳课 (2021)/安小雨跳绳课.S01E04.8000次.67分钟.1080p.mp4?sign=uuUXEJ0g5rdD4cGc1ZA-Pk00nhp9Vo0GdMxdGRrKT_c=:0"},
		{name: "3", args: args{rawUrl: "突然想爱你 + 留低锁匙 (Live).flac"}, want: "突然想爱你 + 留低锁匙 (Live).flac"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := urls.Unescape(tt.args.rawUrl); got != tt.want {
				t.Errorf("Unescape() = %v, 期望 %v", got, tt.want)
			}
		})
	}
}

func TestUnescapeMediaPath(t *testing.T) {
	for _, tt := range []struct{ name, path, want string }{
		{"HTTP", "http://moviepilot/redirect?name=movie%2001%26%23.mkv", "http://moviepilot/redirect?name=movie%2001%26%23.mkv"},
		{"HTTPS 大小写", "HtTpS://litepan/play/movie%3B01.mkv?sign=a%2fb+z", "HtTpS://litepan/play/movie%3B01.mkv?sign=a%2fb+z"},
		{"Linux", "/media/movie%2001.mkv", "/media/movie 01.mkv"},
		{"Windows", `D:\media\movie%2001.mkv`, `D:\media\movie 01.mkv`},
		{"相对路径", "media/movie%2001.mkv", "media/movie 01.mkv"},
		{"SMB", "smb://nas/media/movie%2001.mkv", "smb://nas/media/movie 01.mkv"},
		{"无效转义", "/media/movie%xx.mkv", "/media/movie%xx.mkv"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := urls.UnescapeMediaPath(tt.path); got != tt.want {
				t.Fatalf("UnescapeMediaPath(%q)=%q, want %q", tt.path, got, tt.want)
			}
		})
	}
}
