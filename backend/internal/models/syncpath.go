package models

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	syncscope "qmediasync/internal/syncscope"

	"gorm.io/gorm"
)

type SourceType string

const (
	SourceType115           SourceType = "115"
	SourceTypeLocal         SourceType = "local"
	SourceTypeOpenList      SourceType = "openlist"
	SourceTypeBaiduPan      SourceType = "baidupan"
	SourceTypeJellyfinMedia SourceType = "jellyfin_media"
	SourceTypeEmbyMedia     SourceType = "emby_media" // Emby 媒体信息提取专用
)

func (s SourceType) String() string {
	switch s {
	case SourceType115:
		return "115"
	case SourceTypeLocal:
		return "本地"
	case SourceTypeOpenList:
		return "OpenList"
	case SourceTypeBaiduPan:
		return "百度网盘"
	case SourceTypeJellyfinMedia:
		return "Jellyfin 媒体信息提取"
	case SourceTypeEmbyMedia:
		return "Emby 媒体信息提取"
	default:
		return string(s)
	}
}

type SyncPath struct {
	ScopeLocalRoot string `gorm:"-" json:"-"`
	scopeHeld      []syncscope.Scope
	BaseModel
	SyncPathStrm
	CustomConfig           bool                     `json:"custom_config"`                                // 是否自定义配置
	BaseCid                string                   `json:"base_cid" gorm:"column:remote_root_id;unique"` // 同步源路径的目录 ID
	LocalPath              string                   `json:"local_path"`                                   // 存放 STRM 文件和元数据文件的本地路径
	RemotePath             string                   `json:"remote_path"`                                  // 同步源路径
	RootPathsStr           string                   `json:"-" gorm:"column:root_paths_json;type:text;default:''"`
	RootPathParts          []cloudtypes.PathSegment `json:"root_path_parts,omitempty" gorm:"-"`
	RootLocalPath          string                   `json:"root_local_path,omitempty" gorm:"-"`     // 转换后的本地相对根。
	SourceType             SourceType               `json:"source_type"`                            // 同步源类型，无法编辑
	AccountId              uint                     `json:"account_id"`                             // 对应来源的账号 ID，无法编辑
	EnableCron             bool                     `json:"enable_cron" gorm:"column:cron_enabled"` // 是否启用定时同步
	DirectoryUploadEnabled bool                     `json:"directory_upload_enabled" gorm:"-"`      // 由 directory_upload_rules 动态计算，不再持久化于 sync_paths
	LastSyncAt             int64                    `json:"last_sync_at"`                           // 上次同步时间（Unix 毫秒）
	AccountName            string                   `json:"account_name" gorm:"-"`                  // 账号名，不参与数据库操作，仅供前端使用
	IsFullSync             bool                     `json:"is_full_sync"`                           // 是否全量同步，默认 false
	IsRunning              int                      `json:"is_running" gorm:"-"`                    // 是否正在运行：0 未运行，1 已在队列，2 正在运行
	NextRunAt              int64                    `json:"next_run_at" gorm:"-"`                   // 下次定时执行时间（UTC Unix 毫秒，列表响应现场计算）
}

// StrmSetting 返回同步目录内嵌 STRM 配置对应的 SettingStrm 值副本。
func (sp *SyncPath) StrmSetting() SettingStrm {
	if sp == nil {
		return SettingStrm{}
	}
	return SettingStrm(sp.SyncPathStrm)
}

// SyncPathWriteInput 描述同步目录事务写入字段。
type SyncPathWriteInput struct {
	RootPathParts          []cloudtypes.PathSegment
	SourceType             SourceType
	AccountID              uint
	BaseCid                string
	LocalPath              string
	RemotePath             string
	EnableCron             bool
	DirectoryUploadEnabled bool
	CustomConfig           bool
	Setting                SettingStrm
}

type SyncPathScrapePath struct {
	BaseModel
	SyncPathId   uint `json:"sync_path_id" form:"sync_path_id"  gorm:"uniqueIndex:sync_path_id_scrape_path_id"`    // 同步目录 ID
	ScrapePathId uint `json:"scrape_path_id" form:"scrape_path_id" gorm:"uniqueIndex:sync_path_id_scrape_path_id"` // 刮削路径 ID
}

type strmOriginsChangeHook struct{ changed func() }

var strmOriginsChanged atomic.Pointer[strmOriginsChangeHook]

// SetStrmOriginsChangeHook 注册目录来源提交后的失效通知，由应用组合层维护可信来源快照。
func SetStrmOriginsChangeHook(changed func()) {
	if changed == nil {
		strmOriginsChanged.Store(nil)
		return
	}
	strmOriginsChanged.Store(&strmOriginsChangeHook{changed: changed})
}

// NotifyStrmOriginsChanged 仅在目录事务成功且释放范围后调用，不从事务内的 WithDB helper 通知。
func NotifyStrmOriginsChanged() {
	if hook := strmOriginsChanged.Load(); hook != nil {
		hook.changed()
	}
}

func GetStrmSettingDefault() SettingStrm {
	return SettingStrm{
		LocalProxy:          -1,
		StrmBaseUrl:         "",
		Cron:                "",
		MinVideoSizeBytes:   -1,
		AddPath:             -1,
		CheckMetaMtime:      -1,
		UploadMeta:          -1,
		DownloadMeta:        -1,
		DeleteDir:           -1,
		VideoExtArr:         []string{},
		MetaExtArr:          []string{},
		ExcludeNameArr:      []string{},
		ExcludeNameRegexArr: []string{},
		VideoExt:            "",
		MetaExt:             "",
		ExcludeName:         "",
		ExcludeNameRegex:    "[]",
	}
}

func (sp *SyncPath) GetScrapePathIds() []uint {
	var scrapePathIds []uint
	db.Db.Model(&SyncPathScrapePath{}).Where("sync_path_id = ?", sp.ID).Pluck("scrape_path_id", &scrapePathIds)
	return scrapePathIds
}

func (sp *SyncPath) SaveScrapePaths(scrapePathIds []uint) error {
	return db.Db.Transaction(func(tx *gorm.DB) error {
		// 删除旧关联
		if err := tx.Where("sync_path_id = ?", sp.ID).Delete(&SyncPathScrapePath{}).Error; err != nil {
			return err
		}
		if len(scrapePathIds) == 0 {
			return nil
		}
		// 保存关联的刮削路径（按原顺序去重并过滤零值 ID，避免违反唯一索引）
		seen := make(map[uint]struct{}, len(scrapePathIds))
		syncPathScrapePaths := make([]*SyncPathScrapePath, 0, len(scrapePathIds))
		for _, id := range scrapePathIds {
			if id == 0 {
				continue
			}
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			syncPathScrapePaths = append(syncPathScrapePaths, &SyncPathScrapePath{
				SyncPathId:   sp.ID,
				ScrapePathId: id,
			})
		}
		if len(syncPathScrapePaths) == 0 {
			return nil
		}
		return tx.CreateInBatches(syncPathScrapePaths, 500).Error
	})
}

func (sp *SyncPath) GetUploadMeta() int {
	if sp.UploadMeta == -1 {
		return currentStrmDefaultsForSyncPath().UploadMeta
	}
	return sp.UploadMeta
}

func (sp *SyncPath) GetDownloadMeta() int {
	if sp.DownloadMeta == -1 {
		return currentStrmDefaultsForSyncPath().DownloadMeta
	}
	return sp.DownloadMeta
}

func (sp *SyncPath) GetDeleteDir() int {
	if sp.DeleteDir == -1 {
		return currentStrmDefaultsForSyncPath().DeleteDir
	}
	return sp.DeleteDir
}

func (sp *SyncPath) GetMinVideoSizeBytes() int64 {
	if sp.MinVideoSizeBytes < 0 {
		if v := currentStrmDefaultsForSyncPath().MinVideoSizeBytes; v > 0 {
			return v
		}
		return 0
	}
	return sp.MinVideoSizeBytes
}

func (sp *SyncPath) GetVideoExt() []string {
	if len(sp.VideoExtArr) == 0 {
		return currentStrmDefaultsForSyncPath().VideoExtArr
	}
	return sp.VideoExtArr
}

func (sp *SyncPath) GetMetaExt() []string {
	if len(sp.MetaExtArr) == 0 {
		return currentStrmDefaultsForSyncPath().MetaExtArr
	}
	return sp.MetaExtArr
}

func (sp *SyncPath) GetExcludeNameArr() []string {
	if len(sp.ExcludeNameArr) == 0 {
		return currentStrmDefaultsForSyncPath().ExcludeNameArr
	}
	return sp.ExcludeNameArr
}

// GetExcludeNameRegexArr 返回自定义正则排除名称，空列表继承全局设置。
func (sp *SyncPath) GetExcludeNameRegexArr() []string {
	if len(sp.ExcludeNameRegexArr) == 0 {
		return currentStrmDefaultsForSyncPath().ExcludeNameRegexArr
	}
	return sp.ExcludeNameRegexArr
}

func (sp *SyncPath) GetAddPath() int {
	if sp.AddPath != -1 {
		return sp.AddPath
	}
	return currentStrmDefaultsForSyncPath().AddPath
}

func (sp *SyncPath) GetCheckMetaMtime() int {
	if sp.CheckMetaMtime == -1 {
		return currentStrmDefaultsForSyncPath().CheckMetaMtime
	}
	return sp.CheckMetaMtime
}

func (sp *SyncPath) GetCron() string {
	if sp.Cron == "" {
		return currentStrmDefaultsForSyncPath().Cron
	}
	return sp.Cron
}

func (sp *SyncPath) GetStrmBaseUrl() string {
	if sp.StrmBaseUrl == "" {
		return currentStrmDefaultsForSyncPath().StrmBaseUrl
	}
	return sp.StrmBaseUrl
}

// CreateSyncPathWithDB 在指定事务中创建同步目录并通过实体获得回填 ID。
// 调用方须在开启事务前申请同步范围。
func CreateSyncPathWithDB(tx *gorm.DB, input SyncPathWriteInput) (*SyncPath, error) {
	if tx == nil {
		return nil, errors.New("数据库连接为空")
	}
	syncPath := &SyncPath{}
	if err := applySyncPathWriteInput(syncPath, input); err != nil {
		return nil, err
	}
	localProxy := syncPath.LocalProxy
	minVideoSizeBytes := syncPath.MinVideoSizeBytes
	uploadMeta := syncPath.UploadMeta
	downloadMeta := syncPath.DownloadMeta
	deleteDir := syncPath.DeleteDir
	checkMetaMtime := syncPath.CheckMetaMtime
	if err := tx.Select("*").Create(syncPath).Error; err != nil {
		return nil, err
	}
	zeroUpdates := make(map[string]any, 6)
	if localProxy == 0 {
		syncPath.LocalProxy = 0
		zeroUpdates["local_proxy_mode"] = 0
	}
	if minVideoSizeBytes == 0 {
		syncPath.MinVideoSizeBytes = 0
		zeroUpdates["min_video_size_bytes"] = int64(0)
	}
	if uploadMeta == 0 {
		syncPath.UploadMeta = 0
		zeroUpdates["missing_meta_upload_mode"] = 0
	}
	if downloadMeta == 0 {
		syncPath.DownloadMeta = 0
		zeroUpdates["download_meta_mode"] = 0
	}
	if deleteDir == 0 {
		syncPath.DeleteDir = 0
		zeroUpdates["prune_empty_dirs_mode"] = 0
	}
	if checkMetaMtime == 0 {
		syncPath.CheckMetaMtime = 0
		zeroUpdates["check_meta_mtime"] = 0
	}
	if len(zeroUpdates) > 0 {
		if err := tx.Model(syncPath).Updates(zeroUpdates).Error; err != nil {
			return nil, err
		}
	}
	return syncPath, nil
}

// UpdateSyncPathWithDB 在指定事务中更新同步目录。
// 调用方须在开启事务前申请旧、新范围，并在等待后重新读取目录。
func UpdateSyncPathWithDB(tx *gorm.DB, syncPath *SyncPath, input SyncPathWriteInput) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if syncPath == nil || syncPath.ID == 0 {
		return errors.New("同步目录为空")
	}
	if err := applySyncPathWriteInput(syncPath, input); err != nil {
		return err
	}
	return tx.Model(syncPath).Omit("id", "created_at", "last_sync_at", "is_full_sync").Select("*").Updates(syncPath).Error
}

// PreviewSyncPathUpdate 规范化本次配置，不写入数据库或改变运行状态。
func PreviewSyncPathUpdate(current *SyncPath, input SyncPathWriteInput) (*SyncPath, error) {
	next := *current
	if err := applySyncPathWriteInput(&next, input); err != nil {
		return nil, err
	}
	return &next, nil
}

func applySyncPathWriteInput(syncPath *SyncPath, input SyncPathWriteInput) error {
	if syncPath == nil {
		return errors.New("同步目录为空")
	}
	localPath := input.LocalPath
	remotePath := input.RemotePath
	rootParts := input.RootPathParts
	if len(rootParts) == 0 && syncPath.BaseCid == input.BaseCid && syncPath.RemotePath == input.RemotePath && syncPath.AccountId == input.AccountID && syncPath.SourceType == input.SourceType {
		rootParts = syncPath.RootPathParts
	}
	remotePath = NormalizeSyncRemotePath(input.SourceType, remotePath, rootParts)
	if runtime.GOOS != "windows" {
		localPath = strings.TrimRight(localPath, "/")
		if len(rootParts) == 0 {
			remotePath = strings.Trim(remotePath, "/")
		}
	} else {
		localPath = strings.TrimRight(localPath, "\\")
		if len(rootParts) == 0 {
			remotePath = strings.TrimRight(remotePath, "\\")
		}
	}
	setting := input.Setting
	if input.CustomConfig {
		encoded := setting.EncodeArr()
		if encoded == nil {
			return errors.New("将同步路径设置编码为 JSON 字符串失败")
		}
		setting = *encoded
	} else {
		setting = GetStrmSettingDefault()
	}
	syncPath.SourceType = input.SourceType
	syncPath.AccountId = input.AccountID
	syncPath.BaseCid = input.BaseCid
	syncPath.LocalPath = localPath
	syncPath.RemotePath = remotePath
	if err := syncPath.Set115RootPaths(rootParts); err != nil {
		return err
	}
	syncPath.EnableCron = input.EnableCron
	syncPath.DirectoryUploadEnabled = input.DirectoryUploadEnabled
	syncPath.CustomConfig = input.CustomConfig
	syncPath.SyncPathStrm = SyncPathStrm(setting)
	return nil
}

func (sp *SyncPath) SetIsFullSync(isFullSync bool) error {
	return sp.SetIsFullSyncContext(context.Background(), isFullSync)
}

// SetIsFullSyncContext 在已经取得目录范围后记录执行意图。
func (sp *SyncPath) SetIsFullSyncContext(ctx context.Context, isFullSync bool) error {
	result := db.Db.WithContext(ctx).Model(&SyncPath{}).Where("id = ?", sp.ID).Update("is_full_sync", isFullSync)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	sp.IsFullSync = isFullSync
	return nil
}

// 给同步路径创建一个同步任务
func (sp *SyncPath) CreateSyncTask() *Sync {
	// 新建同步任务
	now := helpers.NowUnixMilli()
	sync := &Sync{
		BaseModel:  BaseModel{CreatedAt: now},
		SyncPathId: sp.ID,
		Status:     SyncStatusPending,
		SubStatus:  SyncSubStatusNone,
		FileOffset: 0,
		Total:      0,
		NewStrm:    0,
		NewMeta:    0,
		LocalPath:  sp.LocalPath,
		RemotePath: sp.RemotePath,
		BaseCid:    sp.BaseCid,
		FailReason: "",
		IsFullSync: sp.IsFullSync,
	}
	// 写入数据库
	if err := db.Db.Save(sync).Error; err != nil {
		helpers.AppLogger.Errorf("创建同步任务失败：%v", err)
		return nil
	}
	return sync
}

// 获取完整的本地路径
func (sp *SyncPath) GetFullLocalPath() string {
	if sp.SourceType == SourceTypeLocal {
		return sp.LocalPath
	}
	if sp.SourceType == SourceType115 {
		if sp.RootLocalPath != "" {
			return filepath.Join(sp.LocalPath, sp.RootLocalPath)
		}
		return filepath.Join(sp.LocalPath, helpers.Local115Path(sp.RemotePath))
	}
	return filepath.Join(sp.LocalPath, sp.RemotePath)
}

func (sp *SyncPath) ParseVideoAndMetaExt() {
	if decoded := sp.SyncPathStrm.DecodeArr(false); decoded != nil {
		sp.SyncPathStrm = *decoded
	}
}

func (sp *SyncPath) UpdateLastSync() error {
	finishedAt := helpers.NowUnixMilli()
	if err := updateSyncPathField(sp.ID, "last_sync_at", finishedAt); err != nil {
		return err
	}
	sp.LastSyncAt = finishedAt
	return nil
}

func (sp *SyncPath) ToggleCron() error {
	if err := updateSyncPathField(sp.ID, "cron_enabled", !sp.EnableCron); err != nil {
		return err
	}
	sp.EnableCron = !sp.EnableCron
	return nil
}

func updateSyncPathField(id uint, column string, value any) error {
	result := db.Db.Model(&SyncPath{}).Where("id = ?", id).Update(column, value)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (sp *SyncPath) IsValidVideoExt(name string) bool {
	ext := filepath.Ext(name)
	ext = strings.ToLower(ext)
	if slices.Contains(sp.GetVideoExt(), ext) {
		return true
	}
	// return ext == ".strm"
	return false
}

func (sp *SyncPath) IsValidMetaExt(name string) bool {
	ext := filepath.Ext(name)
	ext = strings.ToLower(ext)
	return slices.Contains(sp.GetMetaExt(), ext)
}

func (sp *SyncPath) MakeFullLocalPath(pid, name string) string {
	if sp.IsValidVideoExt(name) {
		// 视频文件要转成 STRM 文件
		ext := filepath.Ext(name)
		baseName := strings.TrimSuffix(name, ext)
		// if ext == ".iso" {
		// 	name = name + ".strm"
		// } else {
		name = baseName + ".strm"
		// }
	}
	switch sp.SourceType {
	case SourceType115:
		return filepath.Join(sp.LocalPath, sp.RemotePath, pid, name)
	case SourceTypeOpenList:
		return filepath.Join(sp.LocalPath, pid, name)
	case SourceTypeLocal:
		return filepath.Join(sp.LocalPath, pid, name)
	}
	return ""
}

// DeleteSyncPathById 删除同步目录及其记录，保留已有调用方式。
func DeleteSyncPathById(id uint) bool {
	return DeleteSyncPathByID(context.Background(), id) == nil
}

// DeleteSyncPathByID 等待文件处理结束后删除同步目录，不删除本地文件。
func DeleteSyncPathByID(ctx context.Context, id uint) error {
	return DeleteSyncPathWithCommit(ctx, id, nil)
}

// DeleteSyncPathWithCommit 将删除与后台操作检查点一同提交。
func DeleteSyncPathWithCommit(ctx context.Context, id uint, committed func(*gorm.DB) error) error {
	return DeleteSyncPathWithDirectoryUploadActionWithDB(ctx, db.Db, id, DirectoryUploadDeleteActionDelete, committed)
}

func hydrateSyncPathDirectoryUploadEnabled(ctx context.Context, syncPaths ...*SyncPath) {
	if len(syncPaths) == 0 || db.Db == nil {
		return
	}
	ids := make([]uint, 0, len(syncPaths))
	for _, sp := range syncPaths {
		if sp != nil && sp.ID != 0 {
			ids = append(ids, sp.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	var enabledIDs []uint
	if err := db.Db.WithContext(ctx).
		Model(&DirectoryUploadRule{}).
		Distinct("sync_path_id").
		Where("sync_path_id IN ? AND enabled = ?", ids, true).
		Pluck("sync_path_id", &enabledIDs).Error; err != nil {
		return
	}
	enabledSet := make(map[uint]bool, len(enabledIDs))
	for _, id := range enabledIDs {
		enabledSet[id] = true
	}
	for _, sp := range syncPaths {
		if sp != nil {
			sp.DirectoryUploadEnabled = enabledSet[sp.ID]
		}
	}
}

// GetSyncPathByID 读取同步目录并保留数据库错误。
func GetSyncPathByID(ctx context.Context, id uint) (*SyncPath, error) {
	var syncPath SyncPath
	if err := db.Db.WithContext(ctx).First(&syncPath, id).Error; err != nil {
		return nil, err
	}
	syncPath.ParseVideoAndMetaExt()
	hydrateSyncPathDirectoryUploadEnabled(ctx, &syncPath)
	return &syncPath, nil
}

// 根据 ID 获取同步路径。
func GetSyncPathById(id uint) *SyncPath {
	syncPath, err := GetSyncPathByID(context.Background(), id)
	if err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("读取同步路径失败：%v", err)
	}
	return syncPath
}

// 查询同步路径列表
func GetSyncPathList(page, pageSize int, enableCron bool, sourceType SourceType) ([]*SyncPath, int64) {
	paths, total, err := GetSyncPathListWithContext(context.Background(), page, pageSize, enableCron, sourceType)
	if err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("读取同步路径列表失败：%v", err)
	}
	return paths, total
}

// GetSyncPathListWithContext 分页读取同步目录并保留数据库错误。
func GetSyncPathListWithContext(ctx context.Context, page, pageSize int, enableCron bool, sourceType SourceType) ([]*SyncPath, int64, error) {
	var syncPaths []*SyncPath
	var total int64

	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 50
	}

	offset := (page - 1) * pageSize
	query := db.Db.WithContext(ctx).Model(&SyncPath{})
	if enableCron {
		query.Where("cron_enabled = ?", enableCron)
	}
	if sourceType != "" {
		query.Where("source_type = ?", sourceType)
	}
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if err := query.Offset(offset).Limit(pageSize).Order("id DESC").Find(&syncPaths).Error; err != nil {
		return nil, 0, err
	}
	hydrateSyncPathDirectoryUploadEnabled(ctx, syncPaths...)
	accountCache := make(map[uint]*Account)
	var accountErr error
	for _, syncPath := range syncPaths {
		// syncPath.ParseVideoAndMetaExt()
		if syncPath.AccountId == 0 {
			continue
		}
		if account, ok := accountCache[syncPath.AccountId]; ok {
			syncPath.AccountName = account.Name
			// helpers.AppLogger.Infof("从缓存获取账号成功：%s", account.Name)
			continue
		}
		account, err := getAccountByIDWithDB(db.Db.WithContext(ctx), syncPath.AccountId)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			accountErr = errors.Join(accountErr, err)
			continue
		}
		accountCache[syncPath.AccountId] = account
		syncPath.AccountName = account.Name
		if account.Name == "" {
			syncPath.AccountName = account.Username
		}
		syncPath.ParseVideoAndMetaExt()
		// helpers.AppLogger.Infof("获取账号成功：%s", account.Name)
	}
	// // 清空 accountCache
	// accountCache = nil
	return syncPaths, total, accountErr
}

// 根据账号 ID 获取同步路径列表
func GetAllSyncPathByAccountId(accountId uint) ([]SyncPath, error) {
	var syncPaths []SyncPath
	err := db.Db.Where("account_id = ?", accountId).Find(&syncPaths).Error
	return syncPaths, err
}
