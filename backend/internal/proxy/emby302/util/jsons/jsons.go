package jsons

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"reflect"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/proxy/emby302/util/strs"
)

const maxJSONReadBytes = 32 << 20 // 32 MiB

// NewEmptyObj 初始化一个对象类型的 JSON 数据
func NewEmptyObj() *Item {
	return &Item{obj: make(map[string]*Item), jType: JsonTypeObj}
}

// NewEmptyArr 初始化一个数组类型的 JSON 数据
func NewEmptyArr() *Item {
	return &Item{arr: make([]*Item, 0), jType: JsonTypeArr}
}

// FromObject 根据对象初始化 JSON 数据
func FromObject(obj any) *Item {
	if obj == nil {
		return FromValue(nil)
	}

	v := reflect.ValueOf(obj)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return FromValue(nil)
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct && v.Kind() != reflect.Map {
		return FromValue(obj)
	}

	item := NewEmptyObj()
	if v.Kind() == reflect.Struct {
		for fieldType := range v.Type().Fields() {
			fieldVal := v.FieldByIndex(fieldType.Index)
			if !fieldVal.CanInterface() {
				continue
			}
			item.Put(fieldType.Name, FromValue(fieldVal.Interface()))
		}
	}

	if v.Kind() == reflect.Map {
		if v.Type().Key() != reflect.TypeFor[string]() {
			panic("不支持的 map 类型")
		}
		for iter := v.MapRange(); iter.Next(); {
			item.Put(iter.Key().String(), FromValue(iter.Value().Interface()))
		}
	}
	return item
}

// FromArray 根据数组初始化 JSON 数据
func FromArray(arr any) *Item {
	if arr == nil {
		return FromValue(nil)
	}

	v := reflect.ValueOf(arr)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return FromValue(nil)
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Array && v.Kind() != reflect.Slice {
		return FromValue(arr)
	}

	item := NewEmptyArr()
	for i := 0; i < v.Len(); i++ {
		field := v.Index(i)
		if !field.CanInterface() {
			continue
		}
		item.Append(FromValue(field.Interface()))
	}
	return item
}

// FromValue 根据指定普通值初始化 JSON 数据, 如果是数组或对象类型也会自动转化
func FromValue(val any) *Item {
	item := &Item{jType: JsonTypeVal}
	if val == nil {
		return item
	}

	if newVal, ok := val.(*Item); ok {
		if newVal == nil {
			return item
		}
		return newVal
	}

	rv := reflect.ValueOf(val)
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return item
	}

	t := rv.Type()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Float64, reflect.Int64, reflect.String:
		item.val = val
		return item
	case reflect.Struct, reflect.Map:
		return FromObject(val)
	case reflect.Array, reflect.Slice:
		return FromArray(val)
	default:
		log.Panicf("无效的数据类型, kind: %v, name: %v", t.Kind(), t.Name())
		return nil
	}
}

// New 从 JSON 字符串中初始化为 Item 对象
func New(rawJson string) (*Item, error) {
	if strs.AnyEmpty(rawJson) || rawJson == "null" {
		return FromValue(nil), nil
	}

	var v any
	decoder := json.NewDecoder(strings.NewReader(rawJson))
	decoder.UseNumber()
	if err := decoder.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("不支持的字符串: %s", rawJson)
	}
	return itemFromDecoded(v), nil
}

// Read 从流中读取 JSON 数据并转换为对象
func Read(reader io.Reader) (*Item, error) {
	if reader == nil {
		return nil, errors.New("reader 为空")
	}

	data, err := io.ReadAll(io.LimitReader(reader, maxJSONReadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取 reader 数据失败: %v", err)
	}
	if len(data) > maxJSONReadBytes {
		return nil, fmt.Errorf("JSON 数据超过最大限制（%s）", helpers.FormatBytes(maxJSONReadBytes))
	}
	return New(string(data))
}

func itemFromDecoded(val any) *Item {
	switch v := val.(type) {
	case nil:
		return &Item{jType: JsonTypeVal}
	case map[string]any:
		obj := make(map[string]*Item, len(v))
		for k, child := range v {
			obj[k] = itemFromDecoded(child)
		}
		return &Item{obj: obj, jType: JsonTypeObj}
	case []any:
		arr := make([]*Item, len(v))
		for idx, child := range v {
			arr[idx] = itemFromDecoded(child)
		}
		return &Item{arr: arr, jType: JsonTypeArr}
	default:
		return &Item{val: v, jType: JsonTypeVal}
	}
}
