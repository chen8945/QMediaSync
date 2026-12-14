package models

import (
	"strings"
	"testing"
)

func TestEmbyProxyOptionsIgnoresAndStripsLegacyLocalMediaRoot(t *testing.T) {
	legacyJSON := `{"insecure_skip_verify":true,"images_original":true,"images_quality":85,"download_strategy":"origin","proxy_error_strategy":"reject","resort_random_items":false,"cache_enable":true,"cache_expired":"12h","local_media_root":"/media"}`

	opts, err := ParseEmbyProxyOptions(legacyJSON)
	if err != nil {
		t.Fatalf("ParseEmbyProxyOptions() error = %v", err)
	}
	want := EmbyProxyOptions{
		InsecureSkipVerify: true,
		ImagesOriginal:     true,
		ImagesQuality:      85,
		DownloadStrategy:   "origin",
		ProxyErrorStrategy: "reject",
		ResortRandomItems:  false,
		CacheEnable:        true,
		CacheExpired:       "12h",
	}
	if opts != want {
		t.Fatalf("ParseEmbyProxyOptions() = %+v, want %+v", opts, want)
	}

	encoded, err := MarshalEmbyProxyOptions(opts)
	if err != nil {
		t.Fatalf("MarshalEmbyProxyOptions() error = %v", err)
	}
	if strings.Contains(encoded, "local_media_root") {
		t.Fatalf("MarshalEmbyProxyOptions() must not emit local_media_root: %s", encoded)
	}
}

func TestMediaServerConfigProxyOptionsRoundTrip(t *testing.T) {
	cfg := &MediaServerConfig{
		MediaServerType:  MediaServerEmby,
		ProxyOptionsJSON: `{"cache_enable":true,"local_media_root":"/srv/media"}`,
	}

	opts, err := cfg.GetProxyOptions()
	if err != nil {
		t.Fatalf("GetProxyOptions() error = %v", err)
	}
	if !opts.CacheEnable || opts.ImagesQuality != 100 || opts.CacheExpired != "1d" {
		t.Fatalf("GetProxyOptions() = %+v, want defaults with CacheEnable=true", opts)
	}

	if err := cfg.SetProxyOptions(opts); err != nil {
		t.Fatalf("SetProxyOptions() error = %v", err)
	}
	if strings.Contains(cfg.ProxyOptionsJSON, "local_media_root") {
		t.Fatalf("SetProxyOptions() emitted stale local_media_root: %s", cfg.ProxyOptionsJSON)
	}
}
