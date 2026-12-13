package types

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestIsV115PlaybackPath(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		path string
		want bool
	}{
		{name: "根目录", path: "/多端播放", want: true},
		{name: "根目录末尾斜杠", path: "/多端播放/", want: true},
		{name: "副本", path: "/多端播放/movie.mkv", want: true},
		{name: "整个子树", path: "/多端播放/child/movie.mkv", want: true},
		{name: "115 省略首斜杠", path: "多端播放/child", want: true},
		{name: "重复分隔符", path: "//多端播放//child", want: true},
		{name: "路径导航符", path: "/Media/../多端播放/./child", want: true},
		{name: "反斜杠", path: `\多端播放\child`, want: true},
		{name: "离开临时目录", path: "/多端播放/../Media/movie.mkv"},
		{name: "同名非根目录", path: "/Media/多端播放/movie.mkv"},
		{name: "同名前缀", path: "/多端播放备份/movie.mkv"},
		{name: "同名文件前缀", path: "/多端播放.mkv"},
		{name: "空路径尚未补全"},
		{name: "网盘根目录", path: "/"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsV115PlaybackPath(tt.path); got != tt.want {
				t.Fatalf("IsV115PlaybackPath(%q) = %v，期望 %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestPathSegmentUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var segments []PathSegment
	err := json.Unmarshal([]byte(`[{"file_id":0,"file_name":"根目录"},{"file_id":2323423573680609857,"file_name":"多端播放"},{"file_id":"legacy-id","file_name":"旧字符串"}]`), &segments)
	if err != nil {
		t.Fatalf("解析路径分段失败：%v", err)
	}
	if len(segments) != 3 || segments[0].FileId != "0" || segments[1].FileId != "2323423573680609857" || segments[2].FileId != "legacy-id" {
		t.Fatalf("路径分段解析结果错误：%#v", segments)
	}
}

func TestMakeOpenListUrl(t *testing.T) {
	t.Parallel()
	got := MakeOpenListUrl("https://openlist.example/", "sig-123", "/电影/My Movie (2025).mkv")
	want := "https://openlist.example/d/%E7%94%B5%E5%BD%B1/My%20Movie%20%282025%29.mkv?sign=sig-123"
	if got != want {
		t.Fatalf("MakeOpenListUrl() = %q，期望 %q", got, want)
	}
}

func TestDirectoryReadVersion(t *testing.T) {
	before, idle := DirectoryReadVersion(99001, "dir-1")
	if !idle {
		t.Fatalf("初始状态应为空闲")
	}
	finish := BeginDirectoryWrite(99001, "dir-1")
	during, idle := DirectoryReadVersion(99001, "dir-1")
	if idle || during <= before {
		t.Fatalf("写入期间版本应递增且非空闲：before=%d during=%d idle=%v", before, during, idle)
	}
	finish()
	after, idle := DirectoryReadVersion(99001, "dir-1")
	if !idle || after <= during {
		t.Fatalf("写入结束后版本应再次递增且空闲：during=%d after=%d idle=%v", during, after, idle)
	}
}

func TestDirectoryWritesBoundedAndPreservesMonotonicity(t *testing.T) {
	directoryWrites.Lock()
	oldStates := directoryWrites.states
	oldSeq := directoryWrites.sequence
	oldCap := maxDirectoryWriteEntries
	directoryWrites.states = make(map[directoryWriteKey]directoryWriteState)
	directoryWrites.sequence = 0
	maxDirectoryWriteEntries = 4
	directoryWrites.Unlock()
	t.Cleanup(func() {
		directoryWrites.Lock()
		directoryWrites.states = oldStates
		directoryWrites.sequence = oldSeq
		maxDirectoryWriteEntries = oldCap
		directoryWrites.Unlock()
	})

	// 保持一个活动目录，验证淘汰期间不会丢弃 active > 0 的条目。
	finishActive := BeginDirectoryWrite(1, "active-dir")
	activeVersion, activeIdle := DirectoryReadVersion(1, "active-dir")
	if activeIdle || activeVersion == 0 {
		t.Fatalf("活动目录应为非空闲且版本大于 0：version=%d idle=%v", activeVersion, activeIdle)
	}

	seenVersions := make(map[string]uint64)
	for i := range 10 {
		dirID := fmt.Sprintf("dir-%d", i)
		done := BeginDirectoryWrite(1, dirID)
		done()
		ver, idle := DirectoryReadVersion(1, dirID)
		if !idle {
			t.Fatalf("写入结束后 %s 应为空闲", dirID)
		}
		seenVersions[dirID] = ver
	}

	directoryWrites.Lock()
	mapSize := len(directoryWrites.states)
	_, activeStillTracked := directoryWrites.states[directoryWriteKey{accountID: 1, directoryID: "active-dir"}]
	accVersion := directoryWrites.states[directoryWriteKey{accountID: 1, directoryID: ""}].version
	directoryWrites.Unlock()

	if mapSize > 4 {
		t.Fatalf("directoryWrites 大小 = %d，超过上限 4", mapSize)
	}
	if !activeStillTracked {
		t.Fatal("active > 0 的目录条目不应被淘汰")
	}
	if accVersion == 0 {
		t.Fatal("被淘汰的目录代次应折叠到账号级 {accountID, \"\"} 条目")
	}
	for dirID, prevVer := range seenVersions {
		curVer, idle := DirectoryReadVersion(1, dirID)
		if !idle {
			t.Fatalf("已结束目录 %s 应为空闲", dirID)
		}
		if curVer < prevVer {
			t.Fatalf("目录 %s 淘汰后版本回退：got=%d < prev=%d", dirID, curVer, prevVer)
		}
	}

	if curActiveVer, idle := DirectoryReadVersion(1, "active-dir"); idle || curActiveVer < activeVersion {
		t.Fatalf("活动目录状态异常：ver=%d idle=%v", curActiveVer, idle)
	}
	finishActive()
	if finalVer, idle := DirectoryReadVersion(1, "active-dir"); !idle || finalVer <= activeVersion {
		t.Fatalf("活动目录结束后状态异常：ver=%d idle=%v", finalVer, idle)
	}
}
