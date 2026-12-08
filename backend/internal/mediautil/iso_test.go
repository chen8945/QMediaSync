package mediautil

import (
	"sync"
	"testing"
)

func TestISOLanguageAndCountryLookup(t *testing.T) {
	if len(Languages) == 0 || len(LanguageMap) == 0 {
		t.Fatal("语言字典未初始化")
	}
	if len(Countries) == 0 || len(CountryMap) == 0 {
		t.Fatal("国家字典未初始化")
	}

	if got := GetLanguageName("zh"); got != "普通话" {
		t.Fatalf("GetLanguageName(zh) = %q，期望 普通话", got)
	}
	if got := GetLanguageName("en"); got != "英语" {
		t.Fatalf("GetLanguageName(en) = %q，期望 英语", got)
	}
	if got := GetLanguageName("unknown-code"); got != "" {
		t.Fatalf("未知语言代码应返回空字符串，实际 %q", got)
	}

	if got := GetCountryName("CN"); got != "中国" {
		t.Fatalf("GetCountryName(CN) = %q，期望 中国", got)
	}
	if got := GetCountryName("US"); got != "美国" {
		t.Fatalf("GetCountryName(US) = %q，期望 美国", got)
	}
	if got := GetCountryName("ZZ"); got != "" {
		t.Fatalf("未知国家代码应返回空字符串，实际 %q", got)
	}

	// 验证并发查询在 -race 下无数据竞争。
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if GetLanguageName("ja") != "日语" {
					t.Errorf("并发查询语言失败")
				}
				if GetCountryName("JP") != "日本" {
					t.Errorf("并发查询国家失败")
				}
			}
		})
	}
	wg.Wait()
}
