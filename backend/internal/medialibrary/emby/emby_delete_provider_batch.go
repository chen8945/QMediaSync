package emby

import (
	"context"
	"encoding/json"
	"net/url"
	"path"
	"strings"

	"qmediasync/internal/models"
)

// EmbyDeleteBatchProvider 在一包内处理同账号、同真实父目录的已授权文件。
// 返回值只表示整包响应，调用方必须分别确认并持久化各原目标结果。
type EmbyDeleteBatchProvider interface {
	BatchLimits() (maxFiles, maxBytes int)
	DeleteBatch(context.Context, []models.EmbyFrozenFile, func() error) (bool, error)
}

// EmbyDeleteDirectoryProvider 使用目录原 ID 核验身份与结果，禁止按路径追删。
type EmbyDeleteDirectoryProvider interface {
	SupportsDirectoryDelete() bool
	StatDirectory(context.Context, models.EmbyDirectoryScope) (models.EmbyRemoteFile, error)
	DeleteDirectory(context.Context, models.EmbyDirectoryScope, func() error) (bool, error)
}

// EmbyDeleteBatchPayloadSize 返回实际数组请求体的编码字节数，供提交前分包使用。
func EmbyDeleteBatchPayloadSize(files []models.EmbyFrozenFile) (int, error) {
	if len(files) == 0 {
		return 0, ErrEmbyDeleteUnverified
	}
	first := files[0]
	values := make([]string, 0, len(files))
	for _, file := range files {
		switch first.SourceType {
		case models.SourceType115:
			values = append(values, file.FileID)
		case models.SourceTypeBaiduPan:
			values = append(values, path.Join(embyDeleteDirectory(file.Path), file.FileName))
		case models.SourceTypeOpenList:
			values = append(values, file.FileName)
		default:
			return 0, ErrEmbyDeleteUnsupported
		}
	}
	switch first.SourceType {
	case models.SourceType115:
		return len(url.Values{"file_ids": {strings.Join(values, ",")}, "parent_id": {first.ParentID}}.Encode()), nil
	case models.SourceTypeBaiduPan:
		encoded, err := json.Marshal(values)
		if err != nil {
			return 0, err
		}
		return len(url.Values{"async": {"0"}, "filelist": {string(encoded)}}.Encode()), nil
	default:
		encoded, err := json.Marshal(struct {
			Dir   string   `json:"dir"`
			Names []string `json:"names"`
		}{embyDeleteDirectory(first.Path), values})
		return len(encoded), err
	}
}
