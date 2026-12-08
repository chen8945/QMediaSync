package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	EmbyDeleteListPageSize      = 1000
	embyDeleteListPageSize      = EmbyDeleteListPageSize
	EmbyDeleteBatchMaxFiles     = 100
	embyDeleteBatchMaxFiles     = EmbyDeleteBatchMaxFiles
	EmbyDeleteBatchMaxBytes     = 16 * 1024
	embyDeleteBatchMaxBytes     = EmbyDeleteBatchMaxBytes
	EmbyDeletePreflightValidity = 30 * time.Second
	embyDeletePreflightValidity = EmbyDeletePreflightValidity
)

// NewEmbyDeleteProvider 按原账号获取当前凭据；账号不存在或主体已变更时拒绝执行。
// 具体云盘删盘执行器由 internal/emby 注册提供，models 仅保留兼容委托桥。
func NewEmbyDeleteProvider(file EmbyFrozenFile) (EmbyDeleteProvider, error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.NewDeleteProvider != nil {
		return hooks.NewDeleteProvider(file)
	}
	return nil, ErrEmbyDeleteUnsupported
}

// EmbyDeleteBasename 校验远端文件/目录名是否安全且不含路径分隔符或空字符。
func EmbyDeleteBasename(name string) bool {
	return embyDeleteBasename(name)
}

func embyDeleteBasename(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00")
}

// EmbyDeleteDirectory 规范化远端目录为以 "/" 开头。
func EmbyDeleteDirectory(directory string) string {
	return embyDeleteDirectory(directory)
}

func embyDeleteDirectory(directory string) string {
	if directory == "" || directory == "." {
		return "/"
	}
	return "/" + strings.TrimPrefix(directory, "/")
}

// EmbyRemoteDirectory 规范化并校验远端目录路径。
func EmbyRemoteDirectory(directory string) (string, bool) {
	return embyRemoteDirectory(directory)
}

// EmbyRemoteDirectoriesMatch 判断两个远端目录在目标来源语义下是否表示同一目录。
func EmbyRemoteDirectoriesMatch(source SourceType, left, right string) bool {
	return embyRemoteDirectoriesMatch(source, left, right)
}

// SanitizeEmbyEvidencePath 脱敏证据中的敏感播放/签名路径。
func SanitizeEmbyEvidencePath(value string) string {
	return sanitizeEmbyEvidencePath(value)
}

// EmbyProviderFileMatches 核对远端实时对象是否与冻结文件身份一致。
func EmbyProviderFileMatches(file EmbyFrozenFile, current EmbyRemoteFile) bool {
	return embyProviderFileMatches(file, current)
}

func embyProviderFileMatches(file EmbyFrozenFile, current EmbyRemoteFile) bool {
	if current.IsDir || embyFrozenPhysicalID(file) == "" || embyFrozenPhysicalID(file) != current.FileID || file.FileName != current.FileName || !embyRemoteDirectoriesMatch(file.SourceType, file.Path, current.Path) || file.FileSize != current.FileSize {
		return false
	}
	if file.ParentID != "" && file.ParentID != current.ParentID {
		return false
	}
	if file.SourceType == SourceTypeOpenList && file.OpenlistObjectID == "" && file.OpenlistSHA1 == "" && file.OpenlistMD5 == "" {
		return false
	}
	if file.SHA1 == "" && file.OpenlistSHA1 == "" && file.OpenlistMD5 == "" && file.MTime == 0 {
		return false
	}
	if file.SourceType != SourceTypeBaiduPan && file.SourceType != SourceTypeOpenList && file.PickCode != "" && file.PickCode != current.PickCode {
		return false
	}
	if file.OpenlistObjectID != "" && file.OpenlistObjectID != current.OpenlistObjectID {
		return false
	}
	for _, pair := range [][2]string{{file.SHA1, current.SHA1}, {file.OpenlistSHA1, current.OpenlistSHA1}, {file.OpenlistMD5, current.OpenlistMD5}} {
		if pair[0] != "" && !strings.EqualFold(pair[0], pair[1]) {
			return false
		}
	}
	return file.MTime == 0 || file.MTime == current.MTime
}

// EmbyDeleteProviderError 统一屏蔽上游响应中的敏感凭据并保留取消/超时错误语义。
func EmbyDeleteProviderError(operation string, err error) error {
	return embyDeleteProviderError(operation, err)
}

// 不把含凭据的请求 URL 或上游任意响应文案写进持久删除结果。
func embyDeleteProviderError(operation string, err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s：%w", operation, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s：%w", operation, context.DeadlineExceeded)
	}
	return fmt.Errorf("%s失败，远端结果未确认", operation)
}
