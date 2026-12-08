package types

import (
	"encoding/json"
	"fmt"

	"qmediasync/internal/helpers"
)

// FileType 表示云盘/本地条目的统一文件类型（"0" 为文件夹，"1" 为文件）。
type FileType string

const (
	TypeFile FileType = "1"
	TypeDir  FileType = "0"
)

// PathSegment 表示网盘目录路径中的单段节点（兼容 ID 的字符串与官方数字 JSON 形态）。
type PathSegment struct {
	FileId string `json:"file_id"`
	Name   string `json:"file_name"`
}

// UnmarshalJSON 兼容详情父目录 ID 的字符串和官方数字形态，不经浮点数转换。
func (p *PathSegment) UnmarshalJSON(data []byte) error {
	var raw struct {
		FileID json.RawMessage `json:"file_id"`
		Name   string          `json:"file_name"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var id string
	if len(raw.FileID) > 0 {
		if err := json.Unmarshal(raw.FileID, &id); err != nil {
			var number json.Number
			if err := json.Unmarshal(raw.FileID, &number); err != nil {
				return fmt.Errorf("解析父目录 ID 失败：%w", err)
			}
			id = number.String()
		}
	}
	p.FileId, p.Name = id, raw.Name
	return nil
}

// DefaultUserAgent 是 QMediaSync 对外 HTTP 与网盘直链请求的默认 User-Agent。
var DefaultUserAgent = fmt.Sprintf("QMediaSync-GoClient/%s", helpers.Version)
