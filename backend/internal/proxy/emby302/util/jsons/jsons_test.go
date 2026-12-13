package jsons_test

import (
	"bytes"
	"encoding/json"
	"reflect"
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
