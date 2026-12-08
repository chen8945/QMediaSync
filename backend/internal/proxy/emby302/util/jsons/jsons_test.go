package jsons_test

import (
	"bytes"
	"encoding/json"
	"log"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"qmediasync/internal/proxy/emby302/util/jsons"
)

func TestFromObjectStructFields(t *testing.T) {
	type Embedded struct{ ID string }
	value := struct {
		Embedded
		Name   string `json:"title"`
		hidden string
		Nested struct{ Count int }
	}{ID: "item", Name: "media", hidden: "private", Nested: struct{ Count int }{Count: 2}}
	want := map[string]any{
		"Embedded": map[string]any{"ID": "item"},
		"Name":     "media",
		"Nested":   map[string]any{"Count": float64(2)},
	}
	for _, input := range []any{value, &value} {
		var got map[string]any
		if err := json.Unmarshal([]byte(jsons.FromObject(input).String()), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("结构体转换必须保留导出字段并跳过私有字段：got=%v, want=%v", got, want)
		}
	}
}

func TestFromObjectMap(t *testing.T) {
	value := map[string]any{
		"Name":         "media",
		"Null":         nil,
		"MediaStreams": []any{map[string]any{"Codec": "hevc", "Index": 0}},
	}
	for _, tt := range []struct {
		name  string
		input any
		want  map[string]any
	}{
		{name: "nested", input: value, want: value},
		{name: "pointer", input: &value, want: value},
		{name: "typed value", input: map[string]string{"Name": "media"}, want: map[string]any{"Name": "media"}},
		{name: "empty", input: map[string]any{}, want: map[string]any{}},
		{name: "nil", input: map[string]any(nil), want: map[string]any{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := jsons.FromObject(tt.input).Struct()
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("map 转换结果不符：got=%v, want=%v", got, tt.want)
			}
		})
	}
	t.Run("non-string key", func(t *testing.T) {
		defer func() {
			if got := recover(); got != "不支持的 map 类型" {
				t.Fatalf("非 string 键必须保持拒绝：panic=%v", got)
			}
		}()
		jsons.FromObject(map[int]string{1: "media"})
	})
}

func TestMarshal(t *testing.T) {
	log.Println(jsons.FromValue("Ambitious"))
	log.Println(jsons.FromValue(true))
	log.Println(jsons.FromValue(23))
	log.Println(jsons.FromValue(3.14159))
	log.Println(jsons.FromValue(nil))

	arr := []any{"Ambitious", true, 23, 3.14159, nil}
	log.Println(jsons.FromArray(arr))

	m := map[string]any{"1": arr}
	log.Println(jsons.FromObject(m))

	arr = append(arr, map[string]any{"Path": "/a/b/c", "Age": 18, "Name": nil})
	log.Println(jsons.FromArray(arr))
}

func TestUnmarshal(t *testing.T) {
	str := `{"Test": null,"MediaSources":[{"Size":1297828216,"SupportsDirectPlay":false,"TranscodingContainer":"ts","Container":"mp4","Name":"(SD_720x480) 1080p HEVC","Protocol":"File","Formats":[],"TranscodingSubProtocol":"hls","SupportsProbing":false,"HasMixedProtocols":false,"RequiresLooping":false,"Id":"bd083e9d70f3b7322f43fcab2a3dea13","Path":"/data/show/Y/院人全年无休计划 (2023)/Season 2/No.Days.Off.All.Year.S02E01.2024.WEB-DL.1080p.H265.AAC-01案：沉默的三面羊Ⅰ（上）.mp4","SupportsDirectStream":false,"RequiresClosing":false,"Bitrate":2270287,"RequiredHttpHeaders":{},"AddApiKeyToDirectStreamUrl":false,"DefaultAudioStreamIndex":1,"IsRemote":false,"SupportsTranscoding":true,"ReadAtNativeFramerate":false,"TranscodingUrl":"/videos/4005/stream?IsPlayback=false&MaxStreamingBitrate=7000000&X-Emby-Client-Version=4.7.13.0&reqformat=json&MediaSourceId=bd083e9d70f3b7322f43fcab2a3dea13&AutoOpenLiveStream=false&X-Emby-Token=20a4b90f62bc43d9a189a36c71784d7b&StartTimeTicks=0&X-Emby-Device-Id=TW96aWxsYS81LjAgKE1hY2ludG9zaDsgSW50ZWwgTWFjIE9TIFggMTBfMTVfNykgQXBwbGVXZWJLaXQvNTM3LjM2IChLSFRNTCwgbGlrZSBHZWNrbykgQ2hyb21lLzExNC4wLjAuMCBTYWZhcmkvNTM3LjM2fDE2ODkxNDkxNjU5NzA1&X-Emby-Client=Emby%20Web&UserId=607606506bab49829edc8e45873f374f&X-Emby-Device-Name=Chrome%20macOS&X-Emby-Language=zh-cn&Static=true&video_preview_format=SD","Type":"Default","IsInfiniteStream":false,"ItemId":"4005","MediaStreams":[{"RealFrameRate":25,"ColorPrimaries":"bt709","IsExternal":false,"ColorTransfer":"bt709","Width":1920,"Protocol":"File","Level":120,"IsAnamorphic":false,"IsInterlaced":false,"IsDefault":true,"AspectRatio":"16:9","TimeBase":"1/90000","IsForced":false,"Language":"und","BitDepth":8,"BitRate":2073001,"SupportsExternalStream":false,"CodecTag":"hev1","AverageFrameRate":25,"ExtendedVideoSubTypeDescription":"None","AttachmentSize":0,"RefFrames":1,"Height":1080,"IsTextSubtitleStream":false,"Codec":"hevc","VideoRange":"SDR","Index":0,"ExtendedVideoType":"None","ColorSpace":"bt709","Type":"Video","IsHearingImpaired":false,"Profile":"Main","PixelFormat":"yuv420p","DisplayTitle":"1080p HEVC","ExtendedVideoSubType":"None"},{"SampleRate":44100,"IsExternal":false,"Protocol":"File","IsInterlaced":false,"IsDefault":true,"TimeBase":"1/44100","Channels":2,"IsForced":false,"Language":"und","BitRate":189588,"SupportsExternalStream":false,"CodecTag":"mp4a","ExtendedVideoSubTypeDescription":"None","AttachmentSize":0,"IsTextSubtitleStream":false,"Codec":"aac","Index":1,"ExtendedVideoType":"None","ChannelLayout":"stereo","Type":"Audio","IsHearingImpaired":false,"Profile":"LC","DisplayTitle":"AAC stereo (默认)","ExtendedVideoSubType":"None"}],"RunTimeTicks":45732640000,"RequiresOpening":false}],"PlaySessionId":"51dcf8dadc4d4b81b52613b88cd4e93f"}`
	item, err := jsons.New(str)
	if err != nil {
		t.Fatal(err)
		return
	}
	log.Println("反序列化成功")

	log.Println("当前 JSON 类型: ", item.Type())
	item.Attr("Test").Set("This val has modified by test program")

	item.Attr("MediaSources").Idx(0).Attr("DefaultAudioStreamIndex").Set("😁")

	log.Println("重新序列化: ", item.String())
}

func TestMap(t *testing.T) {
	item := jsons.FromArray([]any{1, 2, 1, 3, 8})
	res := item.Map(func(val *jsons.Item) any { return "😄" + strconv.Itoa(val.Ti().Val().(int)) })
	log.Println("转换完成后的数组: ", res)
}

func TestNativeUnmarshal(t *testing.T) {
	str := `"aaa"`
	var dest string
	if err := json.Unmarshal([]byte(str), &dest); err != nil {
		t.Fatal(err)
		return
	}
	log.Println(dest)

}

func TestNativeMarshal(t *testing.T) {
	str := `aaa`
	if res, err := json.Marshal(str); err != nil {
		t.Fatal(err)
		return
	} else {
		log.Println(string(res))
	}
}

func TestReadRejectsOverCap(t *testing.T) {
	const capBytes = 32 << 20
	oversized := strings.NewReader(`{"data":"` + strings.Repeat("a", capBytes) + `"}`)
	if _, err := jsons.Read(oversized); err == nil {
		t.Fatal("Read() 应拒绝超过 32 MiB 的响应体")
	}

	valid := strings.NewReader(`{"ok":true,"count":42}`)
	item, err := jsons.Read(valid)
	if err != nil {
		t.Fatalf("Read() 合法输入失败: %v", err)
	}
	if ok, validBool := item.Attr("ok").Bool(); !validBool || !ok {
		t.Fatalf("Read() 解析结果错误: %v", item)
	}
}

func TestMarshalJSONConcurrentNoAliasingRace(t *testing.T) {
	item, err := jsons.New(`{"Items":[{"Id":"1","Name":"movie","MediaStreams":[{"Index":0,"Codec":"hevc"}]},{"Id":"2","Name":"show"}],"Total":2}`)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 50 {
				raw, err := json.Marshal(item)
				if err != nil {
					t.Errorf("MarshalJSON error: %v", err)
					return
				}
				if !json.Valid(raw) {
					t.Errorf("invalid JSON output: %q", raw)
					return
				}
				rawCopy := bytes.Clone(raw)
				raw[0] = 'X'
				raw2 := item.Bytes()
				if !bytes.Equal(bytes.TrimSpace(raw2), rawCopy) {
					t.Errorf("Bytes() 与 MarshalJSON() 不一致")
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestItemNilGuards(t *testing.T) {
	var nilItem *jsons.Item
	if nilItem.Type() != "" || nilItem.Len() != 0 || !nilItem.Empty() || nilItem.ValuesArr() != nil || nilItem.Struct() != nil {
		t.Fatal("nil *Item 方法返回值异常")
	}
	nilItem.Put("k", jsons.FromValue("v"))
	nilItem.DelKey("k")
	nilItem.Append(jsons.FromValue("v"))
	nilItem.PutIdx(0, jsons.FromValue("v"))
	nilItem.DelIdx(0)
	nilItem.Shuffle()
	if encoded, err := nilItem.MarshalJSON(); err != nil || string(encoded) != "null" {
		t.Fatalf("nil *Item MarshalJSON = %q, %v", encoded, err)
	}
	if nilItem.String() != "null" {
		t.Fatalf("nil *Item String = %q", nilItem.String())
	}
	if _, ok := nilItem.Attr("a").Idx(0).Done(); ok {
		t.Fatal("nil *Item Attr/Idx 不应返回有效值")
	}
	var nilPtr *struct{ Name string }
	if v := jsons.FromValue(nilPtr); !v.Empty() {
		t.Fatalf("nil 结构体指针应转换空值: %v", v)
	}
}
