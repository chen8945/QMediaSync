package models

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
	"time"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/realtime"
)

type DownloadSource string

const (
	DownloadSourceStrm          DownloadSource = "strm_sync"
	DownloadSourceLocalFile     DownloadSource = "local_file"
	DownloadSourceEmbyMedia     DownloadSource = "emby_media"
	DownloadSourceJellyfinMedia DownloadSource = "jellyfin_media"
)

// DownloadStatus 下载状态
type DownloadStatus int

const (
	DownloadStatusPending     DownloadStatus = iota // 等待中
	DownloadStatusDownloading                       // 下载中
	DownloadStatusCompleted                         // 已完成
	DownloadStatusFailed                            // 失败
	DownloadStatusCancelled                         // 已取消
	DownloadStatusAll         DownloadStatus = -1   // 所有状态
)

// 数据库下载队列
type DbDownloadTask struct {
	BaseModel
	AccountId         uint           `json:"account_id"`
	SyncFileId        uint           `json:"sync_file_id"`                                            // 115 文件 ID
	SyncPathId        uint           `json:"sync_path_id" gorm:"index"`                               // 所属同步目录 ID
	SourceType        SourceType     `json:"source_type"`                                             // 任务来源类型
	RemoteFileId      string         `json:"remote_file_id" gorm:"index:idx_source"`                  // 远端服务返回的稳定文件 ID
	FileName          string         `json:"file_name"`                                               // 文件名，用来显示
	RemotePath        string         `json:"remote_path"`                                             // 远程路径，不含文件名
	RemoteFullPath    string         `json:"remote_full_path"`                                        // 创建任务时确定的远端完整路径，包含文件名
	RemotePickCode    string         `json:"remote_pick_code"`                                        // 115 PickCode
	RemoteSha1        string         `json:"remote_sha1"`                                             // 远端明确返回的 SHA1
	RemoteMd5         string         `json:"remote_md5"`                                              // 远端 MD5 字段；百度为云端哈希，不用于内容校验
	RemoteDownloadUrl string         `json:"-"`                                                       // 下载执行使用的直链或提取地址，不暴露给前端
	MediaServerItemId string         `json:"-" gorm:"column:media_server_item_id;index"`              // 媒体服务器条目提取执行定位，不暴露给前端
	MediaServerID     string         `json:"-"`                                                       // 新媒体提取任务的原服务器身份；旧 URL 任务留空
	LocalSourcePath   string         `json:"-"`                                                       // 本地复制任务源路径，不暴露给前端
	DedupScopeHash    string         `json:"-"`                                                       // 活跃任务去重范围摘要，不暴露给前端
	DedupLocatorHash  string         `json:"-"`                                                       // 活跃任务去重定位摘要，不暴露给前端
	ReplaceBaseline   string         `json:"-"`                                                       // 允许替换的旧文件内容、大小和修改时间
	PublishedSHA256   string         `json:"-"`                                                       // 已校验内容的摘要，用于发布后恢复
	LocalFullPath     string         `json:"local_full_path"`                                         // 本地文件路径，下载到这个位置，仅补缺或按 ReplaceBaseline 替换
	Source            DownloadSource `json:"source" gorm:"index:idx_source"`                          // 下载来源存储值，展示文案由前端映射
	Status            DownloadStatus `json:"status" gorm:"index:idx_status"`                          // 下载状态
	Size              int64          `json:"file_size" gorm:"column:file_size"`                       // 文件大小
	StartTime         int64          `json:"start_time" gorm:"column:started_at"`                     // 开始时间（Unix 毫秒）
	EndTime           int64          `json:"end_time" gorm:"column:ended_at"`                         // 结束时间（Unix 毫秒）
	Error             string         `json:"error" gorm:"column:error_message"`                       // 错误信息
	MTime             int64          `json:"mtime"`                                                   // 文件修改时间（Unix 毫秒），下载完文件后要设置为这个时间
	RetryCount        int            `json:"retry_count" gorm:"default:0"`                            // 已重试次数
	LastRetryTime     int64          `json:"last_retry_time" gorm:"column:last_retried_at;default:0"` // 最近重试时间（Unix 毫秒）
	Account           *Account       `json:"-" gorm:"-"`                                              // 账户信息
}

func (DbDownloadTask) TableName() string {
	return "download_tasks"
}

// ErrActiveDownloadTaskExists 表示已有同目标的待下载或下载中任务。
var ErrActiveDownloadTaskExists = errors.New("任务已存在")

// ActiveDownloadTaskStatuses 返回视为活跃（参与去重约束）的下载任务状态列表。
func ActiveDownloadTaskStatuses() []DownloadStatus {
	return activeDownloadTaskStatuses()
}

func activeDownloadTaskStatuses() []DownloadStatus {
	return []DownloadStatus{
		DownloadStatusPending,
		DownloadStatusDownloading,
	}
}

func terminalDownloadTaskStatuses() []DownloadStatus {
	return []DownloadStatus{
		DownloadStatusCompleted,
		DownloadStatusFailed,
		DownloadStatusCancelled,
	}
}

func activeDownloadTaskExistsError(task *DbDownloadTask) error {
	if task == nil {
		return ErrActiveDownloadTaskExists
	}
	switch task.Status {
	case DownloadStatusPending:
		return fmt.Errorf("%w，状态为待下载", ErrActiveDownloadTaskExists)
	case DownloadStatusDownloading:
		return fmt.Errorf("%w，状态为下载中", ErrActiveDownloadTaskExists)
	default:
		return ErrActiveDownloadTaskExists
	}
}

func isActiveDownloadTaskUniqueConstraintError(err error) bool {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "idx_download_tasks_active_target") ||
		strings.Contains(message, activeDownloadTaskUniqueIndexName) ||
		strings.Contains(message, "unique constraint failed: download_tasks.source, download_tasks.source_type, download_tasks.account_id, download_tasks.dedup_scope_hash, download_tasks.dedup_locator_hash") ||
		strings.Contains(message, "unique constraint failed: db_download_tasks.source, db_download_tasks.source_type, db_download_tasks.account_id, db_download_tasks.dedup_scope_hash, db_download_tasks.dedup_locator_hash")
}

// CanRetry 判断下载任务是否还能重试
func (task *DbDownloadTask) CanRetry(maxRetry int) bool {
	return task != nil && task.Status == DownloadStatusFailed && task.RetryCount < maxRetry
}

func publishDownloadQueueChanged(task *DbDownloadTask, reason string) {
	payload := realtime.QueueChangedPayload{Reason: reason}
	if task != nil {
		payload.TaskID = task.ID
		payload.Status = int(task.Status)
		payload.Source = string(task.Source)
	}
	realtime.BroadcastQueueChanged(realtime.EventDownloadQueueChanged, payload)
}

// PrepareDownloadRetry 将下载失败任务重新放回等待中
func (task *DbDownloadTask) PrepareDownloadRetry(maxRetry int) {
	if !task.CanRetry(maxRetry) {
		return
	}
	task.Status = DownloadStatusPending
	task.Error = ""
	task.RetryCount++
	task.LastRetryTime = helpers.NowUnixMilli()
}

func (task *DbDownloadTask) GetAccount() *Account {
	return task.getAccount(context.Background())
}

func (task *DbDownloadTask) getAccount(ctx context.Context) *Account {
	if task.Account != nil {
		return task.Account
	}
	// 通过 AccountId 查询账户，然后判断是什么来源
	account, err := getAccountByIDWithDB(db.Db.WithContext(ctx), task.AccountId)
	if err != nil {
		task.Fail(err)
		return nil
	}
	task.Account = account
	return account
}

func (task *DbDownloadTask) Complete() {
	// 标记为已完成
	task.Status = DownloadStatusCompleted
	task.EndTime = helpers.NowUnixMilli()
	err := db.Db.Save(task).Error
	if err != nil {
		helpers.AppLogger.Warnf("[下载] 标记为已完成失败：%s", err.Error())
		return
	}
	publishDownloadTaskStatusChanged(task)
}

func (task *DbDownloadTask) Fail(err error) {
	// 标记为失败
	task.Status = DownloadStatusFailed
	task.EndTime = helpers.NowUnixMilli()
	task.Error = err.Error()
	err = db.Db.Save(task).Error
	if err != nil {
		helpers.AppLogger.Warnf("[下载] 标记为失败失败：%s", err.Error())
		return
	}
	publishDownloadTaskStatusChanged(task)
}

func (task *DbDownloadTask) Cancel() {
	// 标记为已取消
	task.Status = DownloadStatusCancelled
	task.EndTime = helpers.NowUnixMilli()
	err := db.Db.Save(task).Error
	if err != nil {
		helpers.AppLogger.Warnf("[下载] 标记为已取消失败：%s", err.Error())
		return
	}
	publishDownloadTaskStatusChanged(task)
}

func (task *DbDownloadTask) Downloading() {
	task.Status = DownloadStatusDownloading
	task.StartTime = helpers.NowUnixMilli()
	err := db.Db.Save(task).Error
	if err != nil {
		helpers.AppLogger.Warnf("[下载] 标记为下载中失败：%s", err.Error())
		return
	}
	publishDownloadQueueChanged(task, "status_changed")
}

func publishDownloadTaskStatusChanged(task *DbDownloadTask) {
	if task == nil {
		return
	}
	eventAt := task.EndTime
	if eventAt <= 0 {
		eventAt = helpers.NowUnixMilli()
	}
	enqueueEmbyRefreshDownloadTaskChanged(task.SyncPathId, task.SyncFileId, eventAt)
	publishDownloadQueueChanged(task, "status_changed")
}

// PublishDownloadQueueChanged 广播下载队列变更事件，供 internal/transfer 执行器调用。
func PublishDownloadQueueChanged(task *DbDownloadTask, reason string) {
	publishDownloadQueueChanged(task, reason)
}

// GetAccountContext 按任务 AccountId 加载并缓存账号实体，失败时标记任务失败。
func (task *DbDownloadTask) GetAccountContext(ctx context.Context) *Account {
	return task.getAccount(ctx)
}

// IsMediaLibraryDownload 判断下载任务是否属于媒体服务器信息提取任务。
func (task *DbDownloadTask) IsMediaLibraryDownload() bool {
	return task.isMediaLibraryDownload()
}

// DownloadMediaLibraryInfoContext 执行媒体服务器信息提取任务（委托 internal/emby 钩子）。
func (task *DbDownloadTask) DownloadMediaLibraryInfoContext(ctx context.Context) {
	task.downloadMediaLibraryInfo(ctx)
}

// RevertCancelledDownloadTask 在关闭取消时将下载中或失败任务还原为待下载状态。
func (task *DbDownloadTask) RevertCancelledDownloadTask() {
	if task == nil || (task.Status != DownloadStatusDownloading && task.Status != DownloadStatusFailed) {
		return
	}
	result := db.Db.Model(&DbDownloadTask{}).
		Where("id = ? AND status IN ? AND started_at = ?", task.ID, []DownloadStatus{DownloadStatusDownloading, DownloadStatusFailed}, task.StartTime).
		Updates(map[string]any{"status": DownloadStatusPending, "started_at": 0, "ended_at": 0, "error_message": ""})
	if result.Error != nil {
		helpers.AppLogger.Errorf("保留取消下载的待办失败：%v", result.Error)
		return
	}
	if result.RowsAffected != 0 {
		task.Status, task.StartTime, task.EndTime, task.Error = DownloadStatusPending, 0, 0, ""
		publishDownloadQueueChanged(task, "status_changed")
	}
}

// UpdateDownloadRemoteIdentity 持久化下载过程中补齐的远端身份字段（如 115 pick_code 与 sha1）。
func (task *DbDownloadTask) UpdateDownloadRemoteIdentity(updates map[string]any) error {
	if task == nil || len(updates) == 0 {
		return nil
	}
	return db.Db.Model(task).Updates(updates).Error
}

// ClaimPendingDownloadTask 原子抢占一条待下载任务并推进为下载中状态。
func ClaimPendingDownloadTask(ctx context.Context, task *DbDownloadTask) bool {
	if task == nil {
		return false
	}
	startedAt := helpers.NowUnixMilli()
	result := db.Db.WithContext(ctx).Model(&DbDownloadTask{}).Where("id = ? AND status = ?", task.ID, DownloadStatusPending).
		Updates(map[string]any{"status": DownloadStatusDownloading, "started_at": startedAt})
	if result.Error != nil {
		helpers.AppLogger.Errorf("下载任务领取失败：%v", result.Error)
		return false
	}
	if result.RowsAffected == 0 {
		return false
	}
	task.Status, task.StartTime = DownloadStatusDownloading, startedAt
	publishDownloadQueueChanged(task, "status_changed")
	return true
}

// TransferSuspendScope 描述一次作用域暂停的受影响范围。
// AccountID 与 SyncPathID 非零时各自独立生效（OR 语义）；仅当两者均为零时才按 SourceType 生效。
type TransferSuspendScope struct {
	AccountID  uint
	SyncPathID uint
	SourceType SourceType
}

// IsEmpty 返回当前作用域是否为空（空作用域不拦截任何任务）。
func (s TransferSuspendScope) IsEmpty() bool {
	return s.AccountID == 0 && s.SyncPathID == 0 && s.SourceType == ""
}

// TransferScopeExclusions 描述候选查询需要在 SQL 层排除的暂停作用域集合。
type TransferScopeExclusions struct {
	AccountIDs  []uint
	SyncPathIDs []uint
	SourceTypes []SourceType
}

// IsEmpty 返回排除集合是否为空。
func (e TransferScopeExclusions) IsEmpty() bool {
	return len(e.AccountIDs) == 0 && len(e.SyncPathIDs) == 0 && len(e.SourceTypes) == 0
}

func applyTransferScopeExclusions(query *gorm.DB, exclusions TransferScopeExclusions) *gorm.DB {
	if exclusions.IsEmpty() {
		return query
	}
	var clauses []string
	var args []any
	if len(exclusions.AccountIDs) > 0 {
		clauses = append(clauses, "COALESCE(account_id, 0) IN ?")
		args = append(args, exclusions.AccountIDs)
	}
	if len(exclusions.SyncPathIDs) > 0 {
		clauses = append(clauses, "COALESCE(sync_path_id, 0) IN ?")
		args = append(args, exclusions.SyncPathIDs)
	}
	if len(exclusions.SourceTypes) > 0 {
		clauses = append(clauses, "COALESCE(source_type, '') IN ?")
		args = append(args, exclusions.SourceTypes)
	}
	if len(clauses) == 0 {
		return query
	}
	return query.Where("NOT ("+strings.Join(clauses, " OR ")+")", args...)
}

// CountRunnablePendingDownloadTasks 统计当前可运行的待下载任务数量。
func CountRunnablePendingDownloadTasks(ctx context.Context) (int64, error) {
	return CountRunnablePendingDownloadTasksExcluding(ctx, TransferScopeExclusions{})
}

// CountRunnablePendingDownloadTasksExcluding 统计排除指定暂停作用域后的可运行待下载任务数量。
func CountRunnablePendingDownloadTasksExcluding(ctx context.Context, exclusions TransferScopeExclusions) (int64, error) {
	var total int64
	err := applyTransferScopeExclusions(
		runnableDownloadTaskQuery(db.Db.WithContext(ctx).Model(&DbDownloadTask{})),
		exclusions,
	).Where("status = ?", DownloadStatusPending).
		Count(&total).Error
	return total, err
}

// CountRunnableDownloadingTasks 统计当前可运行的下载中任务数量。
func CountRunnableDownloadingTasks(ctx context.Context) (int64, error) {
	var total int64
	err := runnableDownloadTaskQuery(db.Db.WithContext(ctx).Model(&DbDownloadTask{})).
		Where("status = ?", DownloadStatusDownloading).
		Count(&total).Error
	return total, err
}

// FindRunnablePendingDownloadTasks 按 ID 升序查询可运行的待下载候选任务。
func FindRunnablePendingDownloadTasks(ctx context.Context, limit int, excluded []uint) ([]*DbDownloadTask, error) {
	return FindRunnablePendingDownloadTasksExcluding(ctx, limit, excluded, TransferScopeExclusions{})
}

// FindRunnablePendingDownloadTasksExcluding 按 ID 升序查询排除指定暂停作用域后的可运行待下载候选任务。
func FindRunnablePendingDownloadTasksExcluding(ctx context.Context, limit int, excluded []uint, exclusions TransferScopeExclusions) ([]*DbDownloadTask, error) {
	var tasks []*DbDownloadTask
	query := applyTransferScopeExclusions(
		runnableDownloadTaskQuery(db.Db.WithContext(ctx).Model(&DbDownloadTask{})),
		exclusions,
	).Where("status = ?", DownloadStatusPending)
	if len(excluded) > 0 {
		query = query.Where("id NOT IN ?", excluded)
	}
	err := query.Order("id ASC").Limit(limit).Find(&tasks).Error
	return tasks, err
}

// RetryFailedDownloadTasksContext 在给定上下文内重试可运行的失败下载任务。
func RetryFailedDownloadTasksContext(ctx context.Context, maxRetry int) error {
	return retryFailedDownloadTasksExcluding(ctx, maxRetry, TransferScopeExclusions{})
}

// RetryFailedDownloadTasksExcluding 在给定上下文内重试排除指定暂停作用域后的可运行失败下载任务。
func RetryFailedDownloadTasksExcluding(ctx context.Context, maxRetry int, exclusions TransferScopeExclusions) error {
	return retryFailedDownloadTasksExcluding(ctx, maxRetry, exclusions)
}

// 执行下载
func (task *DbDownloadTask) Download() { task.DownloadContext(context.Background()) }

// DownloadContext 在最终关闭时取消在途网络；普通暂停不取消它（委托 internal/transfer 执行）。
func (task *DbDownloadTask) DownloadContext(ctx context.Context) {
	if hooks := getTransferHooks(); hooks != nil && hooks.ExecuteDownload != nil {
		hooks.ExecuteDownload(ctx, task)
		return
	}
	task.Fail(errors.New("下载执行器尚未初始化"))
}

// Download115File 执行 115 下载任务（委托 internal/transfer 执行）。
func (task *DbDownloadTask) Download115File(ctx context.Context) {
	if hooks := getTransferHooks(); hooks != nil && hooks.Download115File != nil {
		hooks.Download115File(ctx, task)
		return
	}
	task.Fail(errors.New("下载执行器尚未初始化"))
}

// DownloadOpenListFile 执行 OpenList 下载任务（委托 internal/transfer 执行）。
func (task *DbDownloadTask) DownloadOpenListFile(ctx context.Context) {
	if hooks := getTransferHooks(); hooks != nil && hooks.DownloadOpenListFile != nil {
		hooks.DownloadOpenListFile(ctx, task)
		return
	}
	task.Fail(errors.New("下载执行器尚未初始化"))
}

// DownloadBaiduPanFile 执行百度网盘下载任务（委托 internal/transfer 执行）。
func (task *DbDownloadTask) DownloadBaiduPanFile(ctx context.Context) {
	if hooks := getTransferHooks(); hooks != nil && hooks.DownloadBaiduPanFile != nil {
		hooks.DownloadBaiduPanFile(ctx, task)
		return
	}
	task.Fail(errors.New("下载执行器尚未初始化"))
}

// downloadTaskScope 表示下载任务去重的远端存储范围。
// 相同远端文件可以在不同账号或同步目录中分别下载到各自的本地目标。
type downloadTaskScope struct {
	source        DownloadSource
	sourceType    SourceType
	accountID     uint
	syncPathID    uint
	localFullPath string
}

func newDownloadTaskScope(source DownloadSource, file *SyncFile) downloadTaskScope {
	if file == nil {
		return downloadTaskScope{source: source}
	}
	return downloadTaskScope{
		source:        source,
		sourceType:    file.SourceType,
		accountID:     file.AccountId,
		syncPathID:    file.SyncPathId,
		localFullPath: file.LocalFilePath,
	}
}

func checkDownloadTaskExist(scope downloadTaskScope, remoteFileID string) *DbDownloadTask {
	return checkDownloadTaskExistByColumn(scope, "remote_file_id", remoteFileID)
}

func checkDownloadTaskExistByColumn(scope downloadTaskScope, column string, value string) *DbDownloadTask {
	if value == "" {
		return nil
	}
	var task *DbDownloadTask
	query := db.Db.Model(&DbDownloadTask{}).
		Where("source = ? AND source_type = ? AND account_id = ? AND "+column+" = ?", scope.source, scope.sourceType, scope.accountID, value).
		Where("status IN ?", activeDownloadTaskStatuses())
	if scope.syncPathID > 0 {
		query = query.Where("sync_path_id = ?", scope.syncPathID)
	} else if scope.localFullPath != "" {
		// 临时同步没有持久化的同步目录 ID，使用本地目标保证不同目标不会相互阻塞。
		query = query.Where("sync_path_id = ? AND local_full_path = ?", 0, scope.localFullPath)
	} else {
		query = query.Where("sync_path_id = ?", 0)
	}
	err := query.First(&task).Error
	if err != nil {
		return nil
	}
	return task
}

// SetDownloadTaskDeduplicationKeys 计算并填充下载任务的范围和定位去重哈希。
func SetDownloadTaskDeduplicationKeys(task *DbDownloadTask) {
	setDownloadTaskDeduplicationKeys(task)
}

func setDownloadTaskDeduplicationKeys(task *DbDownloadTask) {
	if task == nil {
		return
	}

	scope := fmt.Sprintf("sync_path:%d", task.SyncPathId)
	if task.SyncPathId == 0 && task.LocalFullPath != "" {
		scope = "local_full_path:" + task.LocalFullPath
	}

	var locator string
	switch task.SourceType {
	case SourceTypeOpenList:
		if task.RemoteFileId != "" {
			locator = "remote_file_id:" + task.RemoteFileId
		} else {
			locator = "remote_download_url:" + task.RemoteDownloadUrl
		}
	case SourceTypeLocal:
		locator = "local_source_path:" + task.LocalSourcePath
	case SourceTypeEmbyMedia, SourceTypeJellyfinMedia:
		if task.MediaServerID != "" {
			scope = "media_server_id:" + task.MediaServerID
			locator = "media_item_id:" + task.MediaServerItemId
		} else {
			locator = "remote_download_url:" + task.RemoteDownloadUrl
		}
	default:
		locator = "remote_file_id:" + task.RemoteFileId
	}
	if locator == "remote_file_id:" || locator == "remote_download_url:" || locator == "local_source_path:" {
		task.DedupScopeHash = ""
		task.DedupLocatorHash = ""
		return
	}

	scopeHash := sha256.Sum256([]byte(scope))
	locatorHash := sha256.Sum256([]byte(locator))
	task.DedupScopeHash = hex.EncodeToString(scopeHash[:])
	task.DedupLocatorHash = hex.EncodeToString(locatorHash[:])
}

func findActiveDownloadTaskByDeduplicationKeys(task *DbDownloadTask) *DbDownloadTask {
	if task == nil {
		return nil
	}
	setDownloadTaskDeduplicationKeys(task)
	if task.DedupScopeHash == "" || task.DedupLocatorHash == "" {
		return nil
	}

	var existing DbDownloadTask
	err := db.Db.Model(&DbDownloadTask{}).
		Where("source = ? AND source_type = ? AND account_id = ? AND dedup_scope_hash = ? AND dedup_locator_hash = ?", task.Source, task.SourceType, task.AccountId, task.DedupScopeHash, task.DedupLocatorHash).
		Where("status IN ?", activeDownloadTaskStatuses()).
		First(&existing).Error
	if err != nil {
		return nil
	}
	return &existing
}

// createDownloadTaskWithDB 创建下载任务，并将数据库层的活跃目标唯一约束转换为业务错误。
func createDownloadTaskWithDB(tx *gorm.DB, task *DbDownloadTask) error {
	setDownloadTaskDeduplicationKeys(task)
	if err := tx.Create(task).Error; err != nil {
		if isActiveDownloadTaskUniqueConstraintError(err) {
			return ErrActiveDownloadTaskExists
		}
		return err
	}
	return nil
}

// 添加任务
func AddDownloadTaskFromSyncFile(file *SyncFile, replaceBaseline ...string) error {
	source := DownloadSourceStrm
	switch file.SourceType {
	case SourceTypeLocal:
		source = DownloadSourceLocalFile
	}
	scope := newDownloadTaskScope(source, file)

	// 先在当前远端存储范围内检查是否存在。稳定文件 ID 缺失时，OpenList 和本地复制任务使用仅供执行的定位值去重。
	uniqueRemoteID := file.FileId
	openlistDownloadURL := ""
	localSourcePath := ""
	switch file.SourceType {
	case SourceType115:
		if uniqueRemoteID == "" {
			uniqueRemoteID = file.RemoteObjectId
		}
	case SourceTypeOpenList:
		uniqueRemoteID = file.RemoteObjectId
		if account := file.GetAccount(); account != nil && account.BaseUrl != "" && file.FileId != "" {
			openlistDownloadURL = cloudtypes.MakeOpenListUrl(account.BaseUrl, file.OpenlistSign, file.FileId)
		} else if strings.HasPrefix(file.V115PickCode, "http://") || strings.HasPrefix(file.V115PickCode, "https://") {
			openlistDownloadURL = file.V115PickCode
		}
	case SourceTypeBaiduPan:
		uniqueRemoteID = file.RemoteObjectId
	case SourceTypeLocal:
		localSourcePath = file.FileId
		if localSourcePath == "" {
			localSourcePath = file.V115PickCode
		}
	}
	var existing *DbDownloadTask
	switch file.SourceType {
	case SourceTypeOpenList:
		if uniqueRemoteID != "" {
			existing = checkDownloadTaskExist(scope, uniqueRemoteID)
		} else {
			existing = checkDownloadTaskExistByColumn(scope, "remote_download_url", openlistDownloadURL)
		}
	case SourceTypeLocal:
		existing = checkDownloadTaskExistByColumn(scope, "local_source_path", localSourcePath)
	default:
		existing = checkDownloadTaskExist(scope, uniqueRemoteID)
	}
	if task := existing; task != nil {
		return activeDownloadTaskExistsError(task)
	}
	// 不回填 file.SyncPath：下载任务不读它，而临时同步任务的 sync_path_id 没有对应行，
	// 每个文件都会多查一次库并打出「同步路径不存在」错误日志。上传侧同理。
	// 插入新纪录
	task := &DbDownloadTask{
		AccountId:      file.AccountId,
		SyncFileId:     file.ID,
		SyncPathId:     file.SyncPathId,
		RemoteFileId:   uniqueRemoteID,
		FileName:       file.FileName,
		RemotePath:     file.RemoteDirPath,
		RemoteFullPath: remoteFullPath(file.RemoteDirPath, file.FileName),
		LocalFullPath:  file.LocalFilePath,
		Source:         DownloadSource(source),
		Status:         DownloadStatusPending,
		Size:           file.FileSize,
		SourceType:     file.SourceType,
		MTime:          file.ModifiedAt,
	}
	if len(replaceBaseline) > 0 {
		task.ReplaceBaseline = replaceBaseline[0]
	}
	if file.SourceType == SourceType115 {
		if file.RemoteDirPath != "" && file.FileName != "" {
			task.RemoteFullPath = helpers.Join115RemotePath(file.RemoteDirPath, file.FileName)
		}
		task.RemotePickCode = file.V115PickCode
		task.RemoteSha1 = file.ContentSHA1
	}
	if file.SourceType == SourceTypeBaiduPan {
		task.RemotePickCode = ""
		task.RemoteSha1 = ""
		task.RemoteMd5 = file.ContentMD5
	}
	if file.SourceType == SourceTypeOpenList {
		task.RemoteDownloadUrl = openlistDownloadURL
		task.RemoteFileId = file.RemoteObjectId
		task.RemotePickCode = ""
		task.RemoteSha1 = file.ContentSHA1
		task.RemoteMd5 = file.ContentMD5
	}
	if file.SourceType == SourceTypeLocal {
		task.RemoteFileId = ""
		task.RemotePickCode = ""
		task.RemoteSha1 = ""
		task.RemoteMd5 = ""
		task.RemotePath = ""
		task.RemoteFullPath = ""
		task.LocalSourcePath = localSourcePath
	}
	err := createDownloadTaskWithDB(db.Db, task)
	if errors.Is(err, ErrActiveDownloadTaskExists) {
		return activeDownloadTaskExistsError(findActiveDownloadTaskByDeduplicationKeys(task))
	}
	if err == nil {
		publishDownloadQueueChanged(task, "created")
		signalGlobalDownloadQueue()
	}
	return err
}

// RemoteFullPath 拼接远端目录与文件名。
func RemoteFullPath(remotePath string, fileName string) string {
	return remoteFullPath(remotePath, fileName)
}

func remoteFullPath(remotePath string, fileName string) string {
	if remotePath == "" || fileName == "" {
		return ""
	}
	return path.Join(remotePath, fileName)
}

func GetPendingDownloadTasks(limit int) []*DbDownloadTask {
	var tasks []*DbDownloadTask
	runnableDownloadTaskQuery(db.Db.Model(&DbDownloadTask{})).
		Where("status = ?", DownloadStatusPending).
		Limit(limit).
		Order("id ASC").
		Find(&tasks)
	return tasks
}

func GetDownloadingCount(ctx context.Context) (int64, error) {
	var count int64
	err := db.Db.WithContext(ctx).Model(&DbDownloadTask{}).
		Where("status = ?", DownloadStatusDownloading).
		Count(&count).Error
	return count, err
}

// RetryFailedDownloadTasks 重试失败的下载任务
func RetryFailedDownloadTasks(maxRetry int) error {
	return retryFailedDownloadTasksExcluding(context.Background(), maxRetry, TransferScopeExclusions{})
}

func retryFailedDownloadTasksExcluding(ctx context.Context, maxRetry int, exclusions TransferScopeExclusions) error {
	var failedTasks []DbDownloadTask
	if err := applyTransferScopeExclusions(
		runnableDownloadTaskQuery(db.Db.WithContext(ctx).Model(&DbDownloadTask{})),
		exclusions,
	).
		Where("status = ? AND retry_count < ?", DownloadStatusFailed, maxRetry).
		Find(&failedTasks).Error; err != nil {
		helpers.AppLogger.Errorf("查询待重试下载任务失败：%v", err)
		return err
	}

	retried, skipped := 0, 0
	for i := range failedTasks {
		task := &failedTasks[i]
		query := db.Db.WithContext(ctx).Model(&DbDownloadTask{}).
			Where("id = ? AND status = ? AND retry_count < ?", task.ID, DownloadStatusFailed, maxRetry)
		if task.isMediaLibraryDownload() {
			// 调度只检查本地条件，远端实例与权限留在执行入口核验。
			kind, err := mediaLibraryDownloadKind(task)
			if err != nil || task.MediaServerItemId == "" {
				skipped++
				continue
			}
			query = query.Where("EXISTS (SELECT 1 FROM media_server_configs WHERE media_server_type = ? AND enabled = ? AND server_url <> '' AND api_key <> '')", kind, true)
		}
		setDownloadTaskDeduplicationKeys(task)
		updateData := map[string]any{
			"status":          DownloadStatusPending,
			"error_message":   "",
			"retry_count":     gorm.Expr("retry_count + 1"),
			"last_retried_at": helpers.NowUnixMilli(),
		}
		if task.DedupScopeHash != "" && task.DedupLocatorHash != "" {
			updateData["dedup_scope_hash"] = task.DedupScopeHash
			updateData["dedup_locator_hash"] = task.DedupLocatorHash
			query = query.Where(`NOT EXISTS (
				SELECT 1 FROM download_tasks
				WHERE source = ? AND source_type = ? AND account_id = ? AND dedup_scope_hash = ? AND dedup_locator_hash = ? AND status IN ?
			)`, task.Source, task.SourceType, task.AccountId, task.DedupScopeHash, task.DedupLocatorHash, activeDownloadTaskStatuses())
		}
		result := query.Updates(updateData)
		if result.Error != nil {
			if isActiveDownloadTaskUniqueConstraintError(result.Error) {
				skipped++
				continue
			}
			helpers.AppLogger.Errorf("重试失败的下载任务 %d 失败：%v", task.ID, result.Error)
			return result.Error
		}
		if result.RowsAffected == 0 {
			skipped++
			continue
		}
		retried++
	}
	helpers.AppLogger.Infof("重试失败的下载任务完成：成功 %d 个，因活跃同目标或状态变化跳过 %d 个", retried, skipped)
	publishDownloadQueueChanged(nil, "retry_failed")
	if retried > 0 {
		signalGlobalDownloadQueue()
	}
	return nil
}

// normalizeQueuePagination 校验队列分页参数，防止偏移乘法溢出、超尾页无效查询与无界切片预分配。
func normalizeQueuePagination(page, pageSize int, total int64) (offset64 int64, prealloc int, ok bool) {
	if pageSize <= 0 || total <= 0 {
		return 0, 0, false
	}
	offset64, mulOK := helpers.SafeMultiplyInt64(int64(max(1, page)-1), int64(pageSize))
	if !mulOK || offset64 > int64(math.MaxInt) || offset64 >= total {
		return 0, 0, false
	}
	return offset64, int(min(int64(pageSize), total-offset64)), true
}

// withConsistentReadTx 在单读快照内执行多语句只读查询：
// PostgreSQL 使用 REPEATABLE READ READ ONLY 零写锁固定快照，SQLite 使用只读延迟事务保持单连接快照一致。
func withConsistentReadTx(ctx context.Context, conn *gorm.DB, fn func(tx *gorm.DB) error) error {
	if conn == nil {
		return errors.New("数据库连接为空")
	}
	if isPostgresDB(conn) {
		return conn.WithContext(ctx).Transaction(fn, &sql.TxOptions{
			Isolation: sql.LevelRepeatableRead,
			ReadOnly:  true,
		})
	}
	return conn.WithContext(ctx).Transaction(fn)
}

// 查询下载队列任务列表
func GetDownloadTaskList(ctx context.Context, status DownloadStatus, page, pageSize int) ([]*DbDownloadTask, int64, error) {
	var (
		tasks []*DbDownloadTask
		total int64
	)
	err := withConsistentReadTx(ctx, db.Db, func(tx *gorm.DB) error {
		if status >= 0 {
			if err := tx.Model(&DbDownloadTask{}).Where("status = ?", status).Count(&total).Error; err != nil {
				return err
			}
			offset64, prealloc, ok := normalizeQueuePagination(page, pageSize, total)
			if !ok {
				tasks = []*DbDownloadTask{}
				return nil
			}
			tasks = make([]*DbDownloadTask, 0, prealloc)
			return tx.Model(&DbDownloadTask{}).
				Where("status = ?", status).
				Order("id DESC").
				Limit(pageSize).
				Offset(int(offset64)).
				Find(&tasks).Error
		}

		if err := tx.Model(&DbDownloadTask{}).Count(&total).Error; err != nil {
			return err
		}
		offset64, prealloc, ok := normalizeQueuePagination(page, pageSize, total)
		if !ok {
			tasks = []*DbDownloadTask{}
			return nil
		}

		activeStatuses := []DownloadStatus{DownloadStatusDownloading}
		var activeTotal int64
		if err := tx.Model(&DbDownloadTask{}).
			Where("status IN ?", activeStatuses).
			Count(&activeTotal).Error; err != nil {
			return err
		}

		tasks = make([]*DbDownloadTask, 0, prealloc)
		if offset64 < activeTotal {
			var activeTasks []*DbDownloadTask
			if err := tx.Model(&DbDownloadTask{}).
				Where("status IN ?", activeStatuses).
				Order("id DESC").
				Limit(pageSize).
				Offset(int(offset64)).
				Find(&activeTasks).Error; err != nil {
				return err
			}
			tasks = append(tasks, activeTasks...)
		}

		if len(tasks) < pageSize {
			need := pageSize - len(tasks)
			restOffset := int(max(int64(0), offset64-activeTotal))
			var restTasks []*DbDownloadTask
			if err := tx.Model(&DbDownloadTask{}).
				Where("status NOT IN ?", activeStatuses).
				Order("id DESC").
				Limit(need).
				Offset(restOffset).
				Find(&restTasks).Error; err != nil {
				return err
			}
			tasks = append(tasks, restTasks...)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return tasks, total, nil
}

func getPendingDownloadTaskSyncPathIdsWithDB(tx *gorm.DB) ([]uint, error) {
	type syncPathIDRow struct {
		SyncPathId uint
	}
	var rows []syncPathIDRow
	err := tx.Model(&DbDownloadTask{}).
		Select("DISTINCT COALESCE(NULLIF(download_tasks.sync_path_id, 0), sync_files.sync_path_id) AS sync_path_id").
		Joins("LEFT JOIN sync_files ON sync_files.id = download_tasks.sync_file_id").
		Where("download_tasks.status = ?", DownloadStatusPending).
		Where("COALESCE(NULLIF(download_tasks.sync_path_id, 0), sync_files.sync_path_id) > 0").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(rows))
	for _, row := range rows {
		if row.SyncPathId > 0 {
			ids = append(ids, row.SyncPathId)
		}
	}
	return mergeSyncPathIds(ids, nil), nil
}

func getPendingDownloadTaskSyncPathIds() ([]uint, error) {
	return getPendingDownloadTaskSyncPathIdsWithDB(db.Db)
}

func ClearDownloadPendingTasks() error {
	err := withEmbyRefreshTaskMutationTx(db.Db, func(tx *gorm.DB) error {
		syncPathIds, err := getPendingDownloadTaskSyncPathIdsWithDB(tx)
		if err != nil {
			helpers.AppLogger.Errorf("查询待清空下载任务关联同步目录失败：%v", err)
			return err
		}

		if err := tx.Model(&DbDownloadTask{}).
			Where("status = ?", DownloadStatusPending).
			Delete(&DbDownloadTask{}).Error; err != nil {
			helpers.AppLogger.Errorf("清除待下载任务失败：%v", err)
			return err
		}

		if err := cancelPendingEmbyLibraryRefreshTasksBySyncPathIdsWithDB(tx, syncPathIds, "用户清空等待下载任务，取消同步后的媒体库刷新"); err != nil {
			helpers.AppLogger.Errorf("取消待刷新媒体库任务失败：%v", err)
			return err
		}

		return nil
	})
	if err != nil {
		return err
	}
	publishDownloadQueueChanged(nil, "clear_pending")
	TriggerEmbyLibraryRefreshCheck()
	return nil
}

// ClearExpiredDownloadTasksWithDB 删除指定截止时间之前的终态下载任务，优先按结束时间判断，绝不删除待下载或下载中任务。
func ClearExpiredDownloadTasksWithDB(conn *gorm.DB, cutoff int64) (int64, error) {
	if conn == nil {
		return 0, errors.New("数据库连接为空")
	}
	result := conn.Model(&DbDownloadTask{}).
		Where("status IN ? AND (CASE WHEN ended_at > 0 THEN ended_at ELSE created_at END) < ?", terminalDownloadTaskStatuses(), cutoff).
		Delete(&DbDownloadTask{})
	return result.RowsAffected, result.Error
}

func ClearExpireDownloadTasks() error {
	_, err := ClearExpiredDownloadTasksWithDB(db.Db, time.Now().AddDate(0, 0, -7).UTC().UnixMilli())
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("清除 7 天前的终态下载任务失败：%v", err)
		}
		return err
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("已清除 7 天前的终态下载任务")
	}
	return nil
}

func ClearDownloadSuccessAndFailed() error {
	err := db.Db.Model(&DbDownloadTask{}).
		Where("status IN ?", []DownloadStatus{DownloadStatusCompleted, DownloadStatusFailed}).
		Delete(&DbDownloadTask{}).Error
	if err != nil {
		helpers.AppLogger.Errorf("清除待下载任务失败：%v", err)
		return err
	}
	publishDownloadQueueChanged(nil, "clear_success_failed")
	return err
}

func UpdateDownloadingToPending() error {
	// 把所有下载中的记录改为待下载
	err := db.Db.Model(&DbDownloadTask{}).
		Where("status = ?", DownloadStatusDownloading).
		Update("status", DownloadStatusPending).Error
	if err != nil {
		helpers.AppLogger.Errorf("更新下载中的任务为待下载失败：%v", err)
		return err
	} else {
		helpers.AppLogger.Debugf("更新下载中的任务为待下载成功")
	}
	return err
}

// DefaultQueueRetryMax 是下载/上传队列默认的自动重试次数上限。
const DefaultQueueRetryMax = 1

// String 返回下载状态的字符串表示。
func (s DownloadStatus) String() string {
	switch s {
	case DownloadStatusPending:
		return "待下载"
	case DownloadStatusDownloading:
		return "下载中"
	case DownloadStatusCompleted:
		return "已完成"
	case DownloadStatusFailed:
		return "失败"
	case DownloadStatusCancelled:
		return "已取消"
	default:
		return "未知"
	}
}

func signalGlobalDownloadQueue() {
	if hooks := getTransferHooks(); hooks != nil && hooks.SignalDownloadQueue != nil {
		hooks.SignalDownloadQueue()
	}
}

// TriggerMediaLibraryDownloadCheck 重新检查启用端的失败提取任务。
func TriggerMediaLibraryDownloadCheck() {
	if hooks := getTransferHooks(); hooks != nil && hooks.TriggerMediaLibraryDownload != nil {
		hooks.TriggerMediaLibraryDownload()
	}
}

// RestartGlobalDownloadQueue 恢复全局下载派发。
func RestartGlobalDownloadQueue() {
	if hooks := getTransferHooks(); hooks != nil && hooks.RestartDownloadQueue != nil {
		hooks.RestartDownloadQueue()
	}
}

// UpdateGlobalDownloadQueueConcurrency 更新下载上限。
func UpdateGlobalDownloadQueueConcurrency(limit int) {
	if hooks := getTransferHooks(); hooks != nil && hooks.UpdateDownloadConcurrency != nil {
		hooks.UpdateDownloadConcurrency(limit)
	}
}

// GetGlobalDownloadQueueConcurrency 返回下载上限。
func GetGlobalDownloadQueueConcurrency() int {
	if hooks := getTransferHooks(); hooks != nil && hooks.HasDefaultDownloadQueue != nil && hooks.HasDefaultDownloadQueue() && hooks.GetDownloadConcurrency != nil {
		return hooks.GetDownloadConcurrency()
	}
	return 0
}
