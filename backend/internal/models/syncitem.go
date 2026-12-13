package models

import (
	"path/filepath"
	"strings"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"

	"gorm.io/gorm"
)

type SyncTreeItemMetaAction int

const (
	SyncTreeItemMetaActionKeep   SyncTreeItemMetaAction = iota // 保留元数据
	SyncTreeItemMetaActionUpload                               // 上传元数据
	SyncTreeItemMetaActionDelete                               // 删除元数据
)

type SyncFile struct {
	BaseModel
	SourceType     SourceType          `json:"source_type"`
	AccountId      uint                `json:"account_id"`
	SyncPathId     uint                `json:"sync_path_id" gorm:"index:sync_path_id"`
	FileId         string              `json:"file_id" gorm:"index:file_id"`
	ParentId       string              `json:"parent_id"`
	FileName       string              `json:"file_name"`
	FileSize       int64               `json:"file_size"`
	FileType       cloudtypes.FileType `json:"file_type"`
	V115PickCode   string              `json:"pick_code" gorm:"column:v115_pick_code;index:idx_sync_files_v115_pick_code"`
	RemoteObjectId string              `json:"remote_object_id" gorm:"column:remote_object_id;index:idx_sync_files_remote_object_id"`
	ContentSHA1    string              `json:"sha1" gorm:"column:content_sha1"`
	ContentMD5     string              `json:"content_md5" gorm:"column:content_md5"`
	ModifiedAt     int64               `json:"mtime" gorm:"column:modified_at"`                                         // 最后修改时间（Unix 毫秒）
	LocalFilePath  string              `json:"local_file_path" gorm:"index:local_file_path"`                            // 本地文件路径；Windows 普通路径保存时统一使用 /
	RemoteDirPath  string              `json:"path" gorm:"column:remote_dir_path;index:idx_sync_files_remote_dir_path"` // 远端父目录绝对路径，不包含 FileName
	SyncPath       *SyncPath           `json:"-" gorm:"-"`                                                              // 关联的同步路径
	Sync           *Sync               `json:"-" gorm:"-"`                                                              // 关联的同步项
	Account        *Account            `json:"-" gorm:"-"`                                                              // 关联的账号
	IsVideo        bool                `json:"is_video"`
	IsMeta         bool                `json:"is_meta"`
	OpenlistSign   string              `json:"openlist_sign"` // OpenList 会返回 sign，用于生成 OpenList 文件链接
	Uploaded       bool                `json:"uploaded"`      // 是否上传完成，未上传完成的记录不触发删除
	ThumbUrl       string              `json:"thumb_url"`     // 缩略图 URL
	Processed      bool                `json:"processed"`     // 是否已处理
}

// SyncFileLocalPathForWrite 仅统一正常保存账本时的 Windows 分隔符。
func SyncFileLocalPathForWrite(value string) string {
	if filepath.Separator != '\\' {
		return value
	}
	slash := filepath.ToSlash(value)
	if strings.HasPrefix(slash, "//?/") || strings.HasPrefix(slash, "//./") || strings.HasPrefix(slash, "/??/") {
		return value
	}
	leading := 0
	for leading < len(slash) && slash[leading] == '/' {
		leading++
	}
	if !strings.Contains(slash[leading:], "//") {
		return slash
	}
	var result strings.Builder
	result.Grow(len(slash))
	result.WriteString(slash[:leading])
	for i := leading; i < len(slash); i++ {
		if slash[i] == '/' && i > leading && slash[i-1] == '/' {
			continue
		}
		result.WriteByte(slash[i])
	}
	return result.String()
}

// SameSyncFileLocalPath 只供逻辑位置与目录资料复用比较，不证明物理身份或删除授权。
func SameSyncFileLocalPath(a, b string) bool {
	return sameSyncFileLocalPath(a, b)
}

// sameSyncFileLocalPath 只供逻辑位置与目录资料复用比较，不证明物理身份或删除授权。
func sameSyncFileLocalPath(a, b string) bool {
	return a == b || filepath.Separator == '\\' && SyncFileLocalPathForWrite(a) == SyncFileLocalPathForWrite(b)
}

func (sf *SyncFile) GetAccount() *Account {
	if sf.Account == nil {
		// 优先用行上持久化的 AccountId：SyncPath 是运行时可选的关联，临时同步任务不会回填
		accountId := sf.AccountId
		if accountId == 0 && sf.SyncPath != nil {
			accountId = sf.SyncPath.AccountId
		}
		if accountId == 0 {
			return nil
		}
		sf.Account, _ = GetAccountById(accountId)
	}
	return sf.Account
}

func GetSyncFileById(id uint) *SyncFile {
	if id == 0 {
		return nil
	}
	var db115File *SyncFile
	err := db.Db.Model(&SyncFile{}).Where("id = ?", id).First(&db115File).Error
	if err != nil {
		return nil
	}
	return db115File
}

// Get115FileByPickCode 按 115 专有 pick_code 查询同步文件记录。
func Get115FileByPickCode(pickCode string) (*SyncFile, error) {
	if pickCode == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var file SyncFile
	err := db.Db.Model(&SyncFile{}).Where("source_type = ? AND v115_pick_code = ?", SourceType115, pickCode).First(&file).Error
	if err != nil {
		return nil, err
	}
	return &file, nil
}

// GetBaiduPanFileByFsID 按百度网盘 fs_id（remote_object_id）查询同步文件记录。
func GetBaiduPanFileByFsID(fsID string) (*SyncFile, error) {
	if fsID == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var file SyncFile
	err := db.Db.Model(&SyncFile{}).Where("source_type = ? AND remote_object_id = ?", SourceTypeBaiduPan, fsID).First(&file).Error
	if err != nil {
		return nil, err
	}
	return &file, nil
}

func GetFilesBySyncPathId(syncPathId uint, offset, limit int) ([]*SyncFile, error) {
	var syncFiles []*SyncFile
	err := db.Db.Model(&SyncFile{}).Where("sync_path_id = ?", syncPathId).Offset(offset).Limit(limit).Find(&syncFiles).Error
	if err != nil {
		return nil, err
	}
	return syncFiles, nil
}
