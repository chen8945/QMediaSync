package requests

import (
	"qmediasync/internal/cloud/browser"
	"qmediasync/internal/models"
)

// BrowseSortSelection 表示浏览偏好，不使用上游实际排序回显覆盖用户选择。
type BrowseSortSelection = browser.SortSelection

// BrowseSortOptions 是文件或目录浏览可用的排序能力。
type BrowseSortOptions = browser.SortOptions

// BrowseSortOptionsFor 返回当前浏览场景的能力，不访问远端。
func BrowseSortOptionsFor(source models.SourceType, scope string) (BrowseSortOptions, error) {
	return browser.SortOptionsFor(source, scope)
}

// ValidateBrowseSort 检查显式排序组合；省略排序字段保留旧调用的默认行为。
func ValidateBrowseSort(source models.SourceType, scope, sortBy, sortOrder string, foldersFirst *bool) error {
	return browser.ValidateSort(source, scope, sortBy, sortOrder, foldersFirst)
}

// BrowseSortParameter 返回已支持字段对应的上游参数值。
func BrowseSortParameter(source models.SourceType, sortBy string) (string, error) {
	return browser.SortParameter(source, sortBy)
}

// BrowseSortOptionsRequest 查询排序能力。
type BrowseSortOptionsRequest struct {
	SourceType models.SourceType `form:"source_type"`
	Scope      string            `form:"scope"`
}
