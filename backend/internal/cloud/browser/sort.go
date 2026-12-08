package browser

import (
	"slices"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// SortSelection 表示浏览排序偏好，不使用上游实际排序回显覆盖用户选择。
type SortSelection struct {
	SortBy       string `json:"sort_by"`
	SortOrder    string `json:"sort_order"`
	FoldersFirst *bool  `json:"folders_first,omitempty"`
}

// SortOptions 描述文件或目录浏览可用的排序能力。
type SortOptions struct {
	Fields       []string      `json:"fields"`
	FoldersFirst bool          `json:"folders_first"`
	Default      SortSelection `json:"default"`
}

type sortFieldSpec struct {
	name      string
	parameter string
}

// sortFieldsFor 同时作为能力展示、参数校验和上游字段映射的来源。
func sortFieldsFor(source models.SourceType) []sortFieldSpec {
	switch source {
	case models.SourceType115:
		return []sortFieldSpec{
			{name: "name", parameter: "file_name"},
			{name: "time", parameter: "user_utime"},
			{name: "size", parameter: "file_size"},
			{name: "type", parameter: "file_type"},
			{name: "default"},
		}
	case models.SourceTypeBaiduPan:
		return []sortFieldSpec{
			{name: "name", parameter: "name"},
			{name: "time", parameter: "time"},
			{name: "size", parameter: "size"},
		}
	case models.SourceTypeOpenList:
		return []sortFieldSpec{{name: "default"}}
	case models.SourceTypeLocal:
		return []sortFieldSpec{{name: "name"}, {name: "time"}}
	default:
		return nil
	}
}

// SortOptionsFor 返回指定来源和浏览场景支持的排序能力，不访问远端。
func SortOptionsFor(source models.SourceType, scope string) (SortOptions, error) {
	if scope != "files" && scope != "directories" {
		return SortOptions{}, validation.New("scope", "仅支持 files 或 directories")
	}
	fields := sortFieldsFor(source)
	if len(fields) == 0 || (source == models.SourceTypeLocal && scope == "files") {
		return SortOptions{}, validation.New("source_type", "不支持的浏览来源")
	}
	options := SortOptions{Fields: make([]string, 0, len(fields))}
	for _, field := range fields {
		if scope == "directories" && (field.name == "size" || field.name == "type") {
			continue
		}
		options.Fields = append(options.Fields, field.name)
	}
	options.Default = SortSelection{SortBy: options.Fields[0], SortOrder: "asc"}
	if source == models.SourceType115 && scope == "files" {
		options.FoldersFirst = true
		first := true
		options.Default.FoldersFirst = &first
	}
	return options, nil
}

// ValidateSort 校验显式排序组合；省略排序字段时保留旧调用的默认行为。
func ValidateSort(source models.SourceType, scope, sortBy, sortOrder string, foldersFirst *bool) error {
	options, err := SortOptionsFor(source, scope)
	if err != nil {
		return err
	}
	if sortBy != "" && !slices.Contains(options.Fields, sortBy) {
		return validation.New("sort_by", "当前来源或浏览场景不支持此排序字段")
	}
	if sortOrder != "" && sortOrder != "asc" && sortOrder != "desc" {
		return validation.New("sort_order", "不支持的排序方向")
	}
	// asc 是旧文件列表客户端的占位默认值，跟随网盘时不向上游发送。
	if sortBy == "default" && (sortOrder == "desc" || foldersFirst != nil) {
		return validation.New("sort_by", "跟随网盘时不能指定降序或文件夹置顶")
	}
	if foldersFirst != nil && !options.FoldersFirst {
		return validation.New("folders_first", "当前来源或浏览场景不支持文件夹置顶开关")
	}
	if scope == "directories" && sortBy == "" && sortOrder != "" {
		return validation.New("sort_by", "指定排序方向时必须提供排序字段")
	}
	return nil
}

// SortParameter 返回已支持字段对应的上游排序参数值。
func SortParameter(source models.SourceType, sortBy string) (string, error) {
	for _, field := range sortFieldsFor(source) {
		if field.name == sortBy {
			return field.parameter, nil
		}
	}
	return "", validation.New("sort_by", "当前来源不支持此排序字段")
}

// NormalizeFileSort 为缺省排序字段补齐对应来源的文件浏览默认值。
func NormalizeFileSort(sourceType models.SourceType, sortBy string) string {
	if sortBy != "" {
		return sortBy
	}
	options, err := SortOptionsFor(sourceType, "files")
	if err != nil {
		return sortBy
	}
	return options.Default.SortBy
}

func map115Sort(sortBy string, sortOrder string) (string, string, error) {
	if sortBy == "" {
		sortBy = "name"
	}
	order, err := SortParameter(models.SourceType115, sortBy)
	if err != nil || sortBy == "default" {
		return order, "", err
	}
	asc := "1"
	if sortOrder == "desc" {
		asc = "0"
	}
	return order, asc, nil
}

func mapBaiduSort(sortBy string, sortOrder string) (string, int32, error) {
	if sortBy == "" {
		sortBy = "name"
	}
	order, err := SortParameter(models.SourceTypeBaiduPan, sortBy)
	var desc int32
	if sortOrder == "desc" {
		desc = 1
	}
	return order, desc, err
}

func browse115Options(sortBy, sortOrder string, foldersFirst *bool) (v115open.FileListOptions, error) {
	order, asc, err := map115Sort(sortBy, sortOrder)
	if err != nil {
		return v115open.FileListOptions{}, err
	}
	customOrder := 1
	if sortBy == "default" {
		customOrder = 0
	} else if foldersFirst != nil && !*foldersFirst {
		customOrder = 2
	}
	return v115open.FileListOptions{Order: order, Asc: asc, CustomOrder: &customOrder}, nil
}
