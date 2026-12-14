package requests

import (
	"path/filepath"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/validation"
)

// OldLogsRequest 读取旧日志请求。
type OldLogsRequest struct {
	Path      string `json:"path" form:"path"`
	FileID    string `json:"file_id" form:"file_id"`
	Pos       int64  `json:"pos" form:"pos"`
	Limit     int    `json:"limit" form:"limit"`
	Direction string `json:"direction" form:"direction"`
}

// Validate 校验读取旧日志请求。
func (r *OldLogsRequest) Validate() error {
	if err := validateLogPath(r.Path); err != nil {
		return err
	}
	if r.Pos < -1 {
		return validation.New("pos", "不能小于 -1")
	}
	if r.Limit == 0 {
		r.Limit = 100
	}
	if err := validation.RangeInt("limit", r.Limit, 1, 1000); err != nil {
		return err
	}
	if r.Direction == "" {
		r.Direction = "forward"
	}
	return validation.OneOfString("direction", r.Direction, []string{"forward", "backward"})
}

// LogFileRequest 日志文件请求。
type LogFileRequest struct {
	Path string `json:"path" form:"path"`
}

// Validate 校验日志文件请求。
func (r LogFileRequest) Validate() error {
	return validateLogPath(r.Path)
}

// CatchUpLogsRequest 按完整行分页补读日志请求。
type CatchUpLogsRequest struct {
	LogFileRequest
	FileID string `form:"file_id" json:"file_id"`
	Cursor int64  `form:"cursor" json:"cursor"`
	Limit  *int   `form:"limit" json:"limit"`
}

// Validate 校验日志补读请求参数。
func (r CatchUpLogsRequest) Validate() error {
	if err := r.LogFileRequest.Validate(); err != nil {
		return err
	}
	if r.Cursor < 0 {
		return validation.New("cursor", "不能小于 0")
	}
	return validation.RangeInt("limit", r.NormalizedLimit(), 1, 1000)
}

// NormalizedLimit 返回生效的补读行数上限，未指定时默认 500。
func (r CatchUpLogsRequest) NormalizedLimit() int {
	if r.Limit == nil {
		return 500
	}
	return *r.Limit
}

func validateLogPath(path string) error {
	if err := validateRelativePath("path", path); err != nil {
		return err
	}
	rawPath := strings.TrimSpace(path)
	if strings.Contains(rawPath, `\`) {
		return validation.New("path", "只能是日志文件名或同步任务日志目录下的日志文件")
	}
	for part := range strings.SplitSeq(rawPath, "/") {
		if part == "." || part == ".." {
			return validation.New("path", "不能包含路径穿越")
		}
	}

	cleaned := filepath.ToSlash(filepath.Clean(rawPath))
	parts := strings.Split(cleaned, "/")
	if len(parts) == 1 {
		return validateLogFileName(parts[0])
	}
	if isLogPathInDir(parts, helpers.SyncLogRelativeDir()) || isLogPathInDir(parts, helpers.LegacySyncLogRelativeDir()) {
		return validateLogFileName(parts[len(parts)-1])
	}
	return validation.New("path", "只能是日志文件名或同步任务日志目录下的日志文件")
}

func isLogPathInDir(parts []string, dir string) bool {
	dir = strings.Trim(strings.TrimSpace(filepath.ToSlash(filepath.Clean(dir))), "/")
	if dir == "" || dir == "." {
		return len(parts) == 1
	}
	dirParts := strings.Split(dir, "/")
	if len(parts) != len(dirParts)+1 {
		return false
	}
	for i, part := range dirParts {
		if parts[i] != part {
			return false
		}
	}
	return true
}

func validateLogFileName(name string) error {
	if name == "" || name == "." || name == ".." {
		return validation.New("path", "日志文件名不合法")
	}
	if strings.ContainsAny(name, `/\`) {
		return validation.New("path", "只能是日志文件名")
	}
	return nil
}
