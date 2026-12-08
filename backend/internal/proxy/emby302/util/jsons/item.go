package jsons

import (
	"errors"
	"math/rand"
	"slices"
)

// JsonType JSON 属性值类型
type JsonType string

const (
	JsonTypeVal JsonType = "val"
	JsonTypeObj JsonType = "obj"
	JsonTypeArr JsonType = "arr"
)

// ErrBreakRange 停止遍历数组或对象
var ErrBreakRange = errors.New("停止遍历数组或对象")

// Item 表示一个 JSON 数据项
type Item struct {

	// val 普通值: string, bool, int, float64, <null>
	val any

	// obj 对象值
	obj map[string]*Item

	// arr 数组值
	arr []*Item

	// jType 当前数据项类型
	jType JsonType
}

// Type 获取 JSON 项类型
func (i *Item) Type() JsonType {
	if i == nil {
		return ""
	}
	return i.jType
}

// Put 为对象设置键值对
func (i *Item) Put(key string, value *Item) {
	if i == nil || i.jType != JsonTypeObj || value == nil {
		return
	}
	if i.obj == nil {
		i.obj = make(map[string]*Item)
	}
	i.obj[key] = value
}

// Attr 获取对象属性的某个键值
func (i *Item) Attr(key string) *TempItem {
	ti := &TempItem{item: i}
	return ti.Attr(key)
}

// RangeObj 遍历对象
func (i *Item) RangeObj(callback func(key string, value *Item) error) error {
	if i == nil || i.jType != JsonTypeObj || callback == nil {
		return nil
	}
	for k, v := range i.obj {
		ck, cv := k, v
		if err := callback(ck, cv); err == ErrBreakRange {
			return nil
		} else if err != nil {
			return err
		}
	}
	return nil
}

// DelKey 删除对象中的指定键
func (i *Item) DelKey(key string) {
	if i == nil || i.jType != JsonTypeObj {
		return
	}
	delete(i.obj, key)
}

// Append 向数组添加元素
func (i *Item) Append(values ...*Item) {
	if i == nil || i.jType != JsonTypeArr || len(values) == 0 {
		return
	}
	for _, value := range values {
		if value == nil {
			continue
		}
		i.arr = append(i.arr, value)
	}
}

// ValuesArr 获取数组中的所有值
func (i *Item) ValuesArr() []*Item {
	if i == nil {
		return nil
	}
	return i.arr
}

// Idx 获取数组属性的指定索引值
func (i *Item) Idx(index int) *TempItem {
	ti := &TempItem{item: i}
	return ti.Idx(index)
}

// PutIdx 设置数组指定索引的 Item
func (i *Item) PutIdx(index int, newItem *Item) {
	if i == nil || i.jType != JsonTypeArr || newItem == nil || index < 0 {
		return
	}

	if index < len(i.arr) {
		i.arr[index] = newItem
		return
	}

	padding := make([]*Item, index-len(i.arr))
	i.arr = slices.Concat(i.arr, padding)
	i.arr = append(i.arr, newItem)
}

// RangeArr 遍历数组
func (i *Item) RangeArr(callback func(index int, value *Item) error) error {
	if i == nil || i.jType != JsonTypeArr || callback == nil {
		return nil
	}
	for idx, v := range i.arr {
		ci, cv := idx, v
		if err := callback(ci, cv); err == ErrBreakRange {
			return nil
		} else if err != nil {
			return err
		}
	}
	return nil
}

// FindIdx 在数组中查找符合条件的属性的索引
//
// 查找不到符合条件的属性时, 返回 -1
func (i *Item) FindIdx(filterFunc func(val *Item) bool) int {
	idx := -1
	if i == nil || i.jType != JsonTypeArr || filterFunc == nil {
		return idx
	}
	i.RangeArr(func(index int, value *Item) error {
		if filterFunc(value) {
			idx = index
			return ErrBreakRange
		}
		return nil
	})
	return idx
}

// Filter 过滤数组元素, 返回一个新的 Item 对象
//
// 如果 i 不为数组, 返回空数组 Item 对象
func (i *Item) Filter(filterFunc func(val *Item) bool) *Item {
	res := NewEmptyArr()
	if i == nil || i.jType != JsonTypeArr || filterFunc == nil {
		return res
	}
	i.RangeArr(func(_ int, value *Item) error {
		if filterFunc(value) {
			res.Append(value)
		}
		return nil
	})
	return res
}

// Map 将数组中的元素按照指定规则映射之后返回一个新数组
func (i *Item) Map(mapFunc func(val *Item) any) []any {
	if i == nil || i.jType != JsonTypeArr || mapFunc == nil {
		return nil
	}
	res := make([]any, 0)
	i.RangeArr(func(_ int, value *Item) error {
		res = append(res, mapFunc(value))
		return nil
	})
	return res
}

// Shuffle 打乱数组, 只有当前 Item 是数组类型时才生效
func (i *Item) Shuffle() {
	if i == nil || i.jType != JsonTypeArr {
		return
	}
	rand.Shuffle(i.Len(), func(j, k int) {
		i.arr[j], i.arr[k] = i.arr[k], i.arr[j]
	})
}

// DelIdx 删除数组元素
func (i *Item) DelIdx(index int) {
	if i == nil || i.jType != JsonTypeArr {
		return
	}
	if index < 0 || index >= len(i.arr) {
		return
	}
	i.arr = append(i.arr[:index], i.arr[index+1:]...)
}

// Len 返回子项个数
//
//	如果 Type 为 obj 或 arr, 返回子项个数
//	如果 Type 为 val, 返回 0
func (i *Item) Len() int {
	if i == nil {
		return 0
	}
	switch i.jType {
	case JsonTypeObj:
		return len(i.obj)
	case JsonTypeArr:
		return len(i.arr)
	default:
		return 0
	}
}

// Empty 返回当前项是否为空
//
//	如果 Type 为 obj, 值为 {}, 返回 true
//	如果 Type 为 arr, 值为 [], 返回 true
//	如果 Type 为 val, 值为 nil 或 "", 返回 true
//	其余情况, 返回 false
func (i *Item) Empty() bool {
	if i == nil {
		return true
	}
	switch i.jType {
	case JsonTypeArr:
		return len(i.arr) == 0
	case JsonTypeObj:
		return len(i.obj) == 0
	default:
		if i.val == nil {
			return true
		}
		if v, ok := i.val.(string); ok {
			return v == ""
		}
		return false
	}
}

// Ti 将当前对象转换为 TempItem 对象
func (i *Item) Ti() *TempItem {
	return &TempItem{item: i}
}
