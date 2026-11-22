package models

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"qmediasync/internal/helpers"
	v115open "qmediasync/internal/v115/openapi"

	"gorm.io/gorm"
)

// NormalizeSyncRemotePath 在保留原始根组件后沿用普通路径的规范化规则。
func NormalizeSyncRemotePath(source SourceType, remotePath string, parts []v115open.FileDetailPath) string {
	if len(parts) > 0 {
		return Raw115RootPath(parts)
	}
	if source != SourceTypeLocal {
		remotePath = strings.ReplaceAll(remotePath, "\\", "/")
		remotePath = strings.TrimPrefix(remotePath, "/")
		return filepath.ToSlash(filepath.Clean(remotePath))
	}
	if runtime.GOOS != "windows" && !strings.HasPrefix(remotePath, "/") {
		return "/" + remotePath
	}
	return remotePath
}

// Validate115RootPaths 校验已知根的原始组件，路径字符串只用于核对展示位置。
func Validate115RootPaths(parts []v115open.FileDetailPath, rootID, remote string) error {
	if len(parts) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(parts))
	for i, part := range parts {
		if part.FileId == "" || seen[part.FileId] || part.FileId == "0" && i != 0 {
			return fmt.Errorf("同步根目录组件身份不完整或重复")
		}
		seen[part.FileId] = true
		if part.FileId != "0" && (part.Name == "" || part.Name == "." || part.Name == ".." || strings.ContainsRune(part.Name, 0)) {
			return fmt.Errorf("同步根目录组件名称无效：directory_id=%q，name=%q", part.FileId, part.Name)
		}
	}
	if parts[len(parts)-1].FileId != rootID || strings.TrimPrefix(Raw115RootPath(parts), "/") != strings.TrimPrefix(remote, "/") {
		return fmt.Errorf("同步根目录组件与入口 ID 或路径不匹配")
	}
	return nil
}

// Raw115RootPath 保留组件里的原始字符。
func Raw115RootPath(parts []v115open.FileDetailPath) string {
	value := ""
	for _, part := range parts {
		if part.FileId != "0" {
			value = helpers.Join115RemotePath(value, part.Name)
		}
	}
	if value == "" {
		return "/"
	}
	return value
}

// Set115RootPaths 只持久化有分隔符歧义的根，普通目录沿用既有路径快路。
func (sp *SyncPath) Set115RootPaths(parts []v115open.FileDetailPath) error {
	sp.RootPathsStr, sp.RootPathParts, sp.RootLocalPath = "", nil, ""
	if len(parts) == 0 {
		return nil
	}
	if sp.SourceType != SourceType115 {
		return fmt.Errorf("只有 115 同步根支持原始目录组件")
	}
	if err := Validate115RootPaths(parts, sp.BaseCid, sp.RemotePath); err != nil {
		return err
	}
	ambiguous := false
	for _, part := range parts {
		ambiguous = ambiguous || part.FileId != "0" && strings.ContainsAny(part.Name, "/\\")
	}
	if !ambiguous {
		return nil
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	sp.RootPathsStr, sp.RootPathParts = string(raw), parts
	for _, part := range parts {
		if part.FileId != "0" {
			sp.RootLocalPath = filepath.Join(sp.RootLocalPath, helpers.Local115Name(part.Name))
		}
	}
	sp.RootLocalPath = filepath.ToSlash(sp.RootLocalPath)
	return nil
}

func (sp *SyncPath) AfterFind(_ *gorm.DB) error {
	if sp.RootPathsStr == "" {
		sp.RootPathParts, sp.RootLocalPath = nil, ""
		return nil
	}
	var parts []v115open.FileDetailPath
	if err := json.Unmarshal([]byte(sp.RootPathsStr), &parts); err != nil {
		return fmt.Errorf("读取同步根目录组件失败：%w", err)
	}
	return sp.Set115RootPaths(parts)
}

func Same115RootNames(left, right []v115open.FileDetailPath) bool {
	if len(left) > 0 && left[0].FileId == "0" {
		left = left[1:]
	}
	if len(right) > 0 && right[0].FileId == "0" {
		right = right[1:]
	}
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i].Name != right[i].Name {
			return false
		}
	}
	return true
}

func rootEvidenceParts(nodes []EmbyDirectoryAncestor) []v115open.FileDetailPath {
	parts := make([]v115open.FileDetailPath, 0, len(nodes))
	for _, node := range nodes {
		name := node.Name
		if name == "" && node.FileID != "0" {
			name = path.Base(node.Path)
		}
		parts = append(parts, v115open.FileDetailPath{FileId: node.FileID, Name: name})
	}
	return parts
}
