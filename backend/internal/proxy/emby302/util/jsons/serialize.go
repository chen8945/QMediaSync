package jsons

import (
	"bytes"
	"encoding/json"
	"sync"
)

// Struct 将 Item 转换为结构体对象
func (i *Item) Struct() any {
	if i == nil {
		return nil
	}
	switch i.jType {
	case JsonTypeVal:
		return i.val
	case JsonTypeObj:
		m := make(map[string]any, len(i.obj))
		for key, value := range i.obj {
			m[key] = value.Struct()
		}
		return m
	case JsonTypeArr:
		a := make([]any, len(i.arr))
		for idx, value := range i.arr {
			a[idx] = value.Struct()
		}
		return a
	default:
		return "null"
	}
}

// bufPool JSON 序列化时复用缓冲区
var bufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

func (i *Item) MarshalJSON() ([]byte, error) {
	if i == nil {
		return []byte("null"), nil
	}
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)

	var err error
	switch i.jType {
	case JsonTypeVal:
		err = enc.Encode(i.val)
	case JsonTypeObj:
		err = enc.Encode(i.obj)
	case JsonTypeArr:
		err = enc.Encode(i.arr)
	default:
		return []byte("null"), nil
	}
	if err != nil {
		return nil, err
	}
	// 返回独立副本，避免调用方或递归序列化与 bufPool 缓冲区产生别名竞争。
	return append([]byte(nil), bytes.TrimSpace(buf.Bytes())...), nil
}

// Bytes 将 Item 转换为字节切片
func (i *Item) Bytes() []byte {
	if i == nil {
		return []byte("null")
	}
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(i); err != nil {
		return nil
	}
	return append([]byte(nil), buf.Bytes()...)
}

// String 将 Item 转换为 JSON 字符串
func (i *Item) String() string {
	if i == nil {
		return "null"
	}
	return string(i.Bytes())
}
