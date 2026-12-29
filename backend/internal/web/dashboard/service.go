package dashboard

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	pathpkg "path"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
)

const (
	recentWindow24hMs       int64 = 24 * 60 * 60 * 1000
	defaultBackupOverdueDay int   = 7
	maxRecentActivities     int   = 10
)

var snapshotUpcomingCronEntries = synccron.SnapshotUpcomingEntries

var validSectionOrder = []string{
	SectionAccounts,
	SectionSync,
	SectionQueues,
	SectionScrape,
	SectionMediaLibrary,
	SectionBackup,
	SectionRecentActivities,
	SectionUpcomingTasks,
	SectionOnboarding,
}

var validSectionSet = map[string]struct{}{
	SectionAccounts:         {},
	SectionSync:             {},
	SectionQueues:           {},
	SectionScrape:           {},
	SectionMediaLibrary:     {},
	SectionBackup:           {},
	SectionRecentActivities: {},
	SectionUpcomingTasks:    {},
	SectionOnboarding:       {},
}

// ParseSections 解析逗号分隔的首页总览子域名列表；空串或纯空白返回 nil 表示聚合全部子域，
// 非空输入存在非法子域名或解析后无有效子域时返回 ErrInvalidDashboardSection。
func ParseSections(raw string) (map[string]bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}

	parts := strings.Split(trimmed, ",")
	result := make(map[string]bool, len(parts))
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if _, ok := validSectionSet[name]; !ok {
			return nil, fmt.Errorf("%w: 包含不支持的子域名称，允许值为 %s", ErrInvalidDashboardSection, strings.Join(validSectionOrder, ", "))
		}
		result[name] = true
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("%w: 请至少指定一个有效的子域名称", ErrInvalidDashboardSection)
	}
	return result, nil
}

// BuildSummary 按各子域独立聚合首页全部 9 个只读总览子块；任一子域查询失败仅将该子块标记为 available=false。
func BuildSummary(ctx context.Context) Summary {
	return GetSummarySections(ctx, nil)
}

// GetSummarySections 按指定子域集合聚合首页只读总览；sections 为 nil 时聚合全部子域，
// 未请求的子域不执行数据库查询并保持 available=false。
func GetSummarySections(ctx context.Context, sections map[string]bool) Summary {
	if ctx == nil {
		ctx = context.Background()
	}
	return buildSummaryWithSections(ctx, db.Db, time.Now(), sections)
}

func buildSummary(ctx context.Context, conn *gorm.DB, now time.Time) Summary {
	return buildSummaryWithSections(ctx, conn, now, nil)
}

func wantSection(sections map[string]bool, name string) bool {
	return sections == nil || sections[name]
}

func buildSummaryWithSections(ctx context.Context, conn *gorm.DB, now time.Time, sections map[string]bool) Summary {
	nowMs := now.UTC().UnixMilli()
	cutoff24h := nowMs - recentWindow24hMs

	summary := Summary{
		Accounts: AccountsSummary{
			BySourceType: defaultSourceTypeCounts(),
		},
		Backup: BackupSummary{
			OverdueDaysThreshold: defaultBackupOverdueDay,
		},
		RecentActivities: RecentActivitiesSummary{
			Items: []RecentActivityItem{},
		},
		UpcomingTasks: UpcomingTasksSummary{
			Items: []UpcomingTaskItem{},
		},
	}

	if conn == nil {
		return summary
	}

	tx := conn.WithContext(ctx)
	if wantSection(sections, SectionAccounts) {
		summary.Accounts = queryAccountsSummary(tx)
	}
	if wantSection(sections, SectionSync) {
		summary.Sync = querySyncSummary(tx, cutoff24h)
	}
	if wantSection(sections, SectionQueues) {
		summary.Queues = queryQueuesSummary(tx)
	}
	if wantSection(sections, SectionScrape) {
		summary.Scrape = queryScrapeSummary(tx, cutoff24h)
	}
	if wantSection(sections, SectionMediaLibrary) {
		summary.MediaLibrary = queryMediaLibrarySummary(tx)
	}
	if wantSection(sections, SectionBackup) {
		summary.Backup = queryBackupSummary(tx, now, nowMs)
	}
	if wantSection(sections, SectionRecentActivities) {
		summary.RecentActivities = queryRecentActivitiesSummary(tx)
	}
	if wantSection(sections, SectionUpcomingTasks) {
		summary.UpcomingTasks = queryUpcomingTasksSummary(tx, now)
	}
	if wantSection(sections, SectionOnboarding) {
		var accountsPtr *AccountsSummary
		if wantSection(sections, SectionAccounts) {
			accountsPtr = &summary.Accounts
		}
		var syncPtr *SyncSummary
		if wantSection(sections, SectionSync) {
			syncPtr = &summary.Sync
		}
		var mediaLibraryPtr *MediaLibrarySummary
		if wantSection(sections, SectionMediaLibrary) {
			mediaLibraryPtr = &summary.MediaLibrary
		}
		summary.Onboarding = queryOnboardingSummary(tx, accountsPtr, syncPtr, mediaLibraryPtr)
	}

	return summary
}

func defaultSourceTypeCounts() map[string]int64 {
	return map[string]int64{
		string(models.SourceType115):      0,
		string(models.SourceTypeBaiduPan): 0,
		string(models.SourceTypeOpenList): 0,
	}
}

func queryAccountsSummary(tx *gorm.DB) AccountsSummary {
	res := AccountsSummary{
		BySourceType: defaultSourceTypeCounts(),
	}

	type accountGroupRow struct {
		SourceType   string        `gorm:"column:source_type"`
		Total        sql.NullInt64 `gorm:"column:total"`
		Unauthorized sql.NullInt64 `gorm:"column:unauthorized"`
	}
	var rows []accountGroupRow
	err := tx.Model(&models.Account{}).
		Select(
			"source_type, " +
				"COUNT(*) AS total, " +
				"COALESCE(SUM(CASE WHEN access_token IS NULL OR access_token = '' OR (token_error IS NOT NULL AND token_error <> '') THEN 1 ELSE 0 END), 0) AS unauthorized",
		).
		Group("source_type").
		Scan(&rows).Error
	if err != nil {
		logDashboardQueryError("accounts", err)
		return res
	}

	for _, row := range rows {
		count := row.Total.Int64
		res.Total += count
		res.Unauthorized += row.Unauthorized.Int64
		if row.SourceType != "" {
			res.BySourceType[row.SourceType] = count
		}
	}
	res.Available = true
	return res
}

func querySyncSummary(tx *gorm.DB, cutoff24h int64) SyncSummary {
	res := SyncSummary{}

	var pathAgg struct {
		Total       sql.NullInt64 `gorm:"column:total"`
		CronEnabled sql.NullInt64 `gorm:"column:cron_enabled"`
	}
	if err := tx.Model(&models.SyncPath{}).
		Select("COUNT(*) AS total, COALESCE(SUM(CASE WHEN cron_enabled THEN 1 ELSE 0 END), 0) AS cron_enabled").
		Scan(&pathAgg).Error; err != nil {
		logDashboardQueryError("sync.paths", err)
		return res
	}

	var failed24h int64
	if err := tx.Model(&models.Sync{}).
		Where("status = ? AND (COALESCE(finished_at, 0) >= ? OR (COALESCE(finished_at, 0) = 0 AND COALESCE(updated_at, 0) >= ?))", models.SyncStatusFailed, cutoff24h, cutoff24h).
		Count(&failed24h).Error; err != nil {
		logDashboardQueryError("sync.failed_24h", err)
		return res
	}

	running, waiting := synccron.CountQueueTasksByType(synccron.SyncTaskTypeStrm)
	res.Available = true
	res.Total = pathAgg.Total.Int64
	res.CronEnabled = pathAgg.CronEnabled.Int64
	res.Running = running
	res.Waiting = waiting
	res.Failed24h = failed24h
	return res
}

func queryQueuesSummary(tx *gorm.DB) QueuesSummary {
	res := QueuesSummary{}

	type statusCountRow struct {
		Status int           `gorm:"column:status"`
		Count  sql.NullInt64 `gorm:"column:count"`
	}

	var uploadRows []statusCountRow
	uploadStatuses := []models.UploadStatus{
		models.UploadStatusPending,
		models.UploadStatusUploading,
		models.UploadStatusRemoteCompletedPendingFinalize,
		models.UploadStatusRemoteCompletedFinalizing,
		models.UploadStatusFailed,
	}
	if err := tx.Model(&models.DbUploadTask{}).
		Select("status, COUNT(*) AS count").
		Where("status IN ?", uploadStatuses).
		Group("status").
		Scan(&uploadRows).Error; err != nil {
		logDashboardQueryError("queues.upload", err)
		return res
	}

	var downloadRows []statusCountRow
	downloadStatuses := []models.DownloadStatus{
		models.DownloadStatusPending,
		models.DownloadStatusDownloading,
		models.DownloadStatusFailed,
	}
	if err := tx.Model(&models.DbDownloadTask{}).
		Select("status, COUNT(*) AS count").
		Where("status IN ?", downloadStatuses).
		Group("status").
		Scan(&downloadRows).Error; err != nil {
		logDashboardQueryError("queues.download", err)
		return res
	}

	for _, row := range uploadRows {
		if row.Status == int(models.UploadStatusFailed) {
			res.UploadFailed += row.Count.Int64
		} else {
			res.UploadActive += row.Count.Int64
		}
	}
	for _, row := range downloadRows {
		if row.Status == int(models.DownloadStatusFailed) {
			res.DownloadFailed += row.Count.Int64
		} else {
			res.DownloadActive += row.Count.Int64
		}
	}
	res.Available = true
	return res
}

func queryScrapeSummary(tx *gorm.DB, cutoff24h int64) ScrapeSummary {
	res := ScrapeSummary{}

	var totalPaths int64
	if err := tx.Model(&models.ScrapePath{}).Count(&totalPaths).Error; err != nil {
		logDashboardQueryError("scrape.paths", err)
		return res
	}

	var failedAgg struct {
		FailedTotal sql.NullInt64 `gorm:"column:failed_total"`
		Failed24h   sql.NullInt64 `gorm:"column:failed_24h"`
	}
	failedStatuses := []models.ScrapeMediaStatus{
		models.ScrapeMediaStatusScrapeFailed,
		models.ScrapeMediaStatusRenameFailed,
	}
	err := tx.Model(&models.ScrapeMediaFile{}).
		Select(
			"COUNT(*) AS failed_total, "+
				"COALESCE(SUM(CASE "+
				"WHEN (status = ? AND (COALESCE(scraped_at, 0) >= ? OR (COALESCE(scraped_at, 0) = 0 AND COALESCE(updated_at, 0) >= ?))) "+
				"OR (status = ? AND (COALESCE(renamed_at, 0) >= ? OR (COALESCE(renamed_at, 0) = 0 AND COALESCE(updated_at, 0) >= ?))) "+
				"THEN 1 ELSE 0 END), 0) AS failed_24h",
			models.ScrapeMediaStatusScrapeFailed, cutoff24h, cutoff24h,
			models.ScrapeMediaStatusRenameFailed, cutoff24h, cutoff24h,
		).
		Where("status IN ?", failedStatuses).
		Scan(&failedAgg).Error
	if err != nil {
		logDashboardQueryError("scrape.failed", err)
		return res
	}

	running, _ := synccron.CountQueueTasksByType(synccron.SyncTaskTypeScrape)
	res.Available = true
	res.Total = totalPaths
	res.Running = running
	res.FailedTotal = failedAgg.FailedTotal.Int64
	res.Failed24h = failedAgg.Failed24h.Int64
	return res
}

func queryMediaLibrarySummary(tx *gorm.DB) MediaLibrarySummary {
	res := MediaLibrarySummary{}

	type mediaServerRow struct {
		MediaServerType models.MediaServerType `gorm:"column:media_server_type"`
		Enabled         bool                   `gorm:"column:enabled"`
		SyncEnabled     bool                   `gorm:"column:sync_enabled"`
		HasServerURL    sql.NullInt64          `gorm:"column:has_server_url"`
		HasAPIKey       sql.NullInt64          `gorm:"column:has_api_key"`
		LastSyncedAt    sql.NullInt64          `gorm:"column:last_synced_at"`
		IsRunning       bool                   `gorm:"column:is_running"`
		HasLastError    sql.NullInt64          `gorm:"column:has_last_error"`
	}

	var rows []mediaServerRow
	err := tx.Model(&models.MediaServerConfig{}).
		Select(
			"media_server_type, "+
				"enabled, "+
				"sync_enabled, "+
				"CASE WHEN server_url IS NOT NULL AND TRIM(server_url) <> '' THEN 1 ELSE 0 END AS has_server_url, "+
				"CASE WHEN api_key IS NOT NULL AND TRIM(api_key) <> '' THEN 1 ELSE 0 END AS has_api_key, "+
				"last_synced_at, "+
				"is_running, "+
				"CASE WHEN last_error IS NOT NULL AND TRIM(last_error) <> '' THEN 1 ELSE 0 END AS has_last_error",
		).
		Where("media_server_type IN ?", []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin}).
		Scan(&rows).Error
	if err != nil {
		logDashboardQueryError("media_library", err)
		return res
	}

	for _, row := range rows {
		configured := row.Enabled && row.HasServerURL.Int64 > 0 && row.HasAPIKey.Int64 > 0
		syncEnabled := configured && row.SyncEnabled
		lastSyncAt := int64(0)
		if configured && row.LastSyncedAt.Valid && row.LastSyncedAt.Int64 > 0 {
			lastSyncAt = row.LastSyncedAt.Int64
		}
		lastStatus := resolveMediaServerStatus(configured, row.IsRunning || emby.IsMediaLibrarySyncRunning(row.MediaServerType), row.HasLastError.Int64 > 0, lastSyncAt)

		switch row.MediaServerType {
		case models.MediaServerEmby:
			res.EmbyConfigured = configured
			res.EmbySyncEnabled = syncEnabled
			res.EmbyLastSyncAt = lastSyncAt
			res.EmbyLastStatus = lastStatus
		case models.MediaServerJellyfin:
			res.JellyfinConfigured = configured
			res.JellyfinSyncEnabled = syncEnabled
			res.JellyfinLastSyncAt = lastSyncAt
			res.JellyfinLastStatus = lastStatus
		}
	}

	res.Available = true
	return res
}

func resolveMediaServerStatus(configured bool, running bool, hasError bool, lastSyncAt int64) string {
	if !configured {
		return ""
	}
	if running {
		return "running"
	}
	if hasError {
		return "failed"
	}
	if lastSyncAt > 0 {
		return "completed"
	}
	return ""
}

func queryBackupSummary(tx *gorm.DB, now time.Time, nowMs int64) BackupSummary {
	res := BackupSummary{
		OverdueDaysThreshold: defaultBackupOverdueDay,
	}

	type backupConfigRow struct {
		Enabled        int           `gorm:"column:enabled"`
		CronExpression string        `gorm:"column:cron_expression"`
		UpdatedAt      sql.NullInt64 `gorm:"column:updated_at"`
	}
	var configs []backupConfigRow
	if err := tx.Model(&models.BackupConfig{}).
		Select("enabled, cron_expression, updated_at").
		Order("id ASC").
		Limit(1).
		Scan(&configs).Error; err != nil {
		logDashboardQueryError("backup.config", err)
		return res
	}

	var configUpdatedAt int64
	if len(configs) > 0 {
		res.CronEnabled = configs[0].Enabled == 1
		res.CronExpression = strings.TrimSpace(configs[0].CronExpression)
		if configs[0].UpdatedAt.Valid && configs[0].UpdatedAt.Int64 > 0 {
			configUpdatedAt = configs[0].UpdatedAt.Int64
		}
	}

	var lastSuccess struct {
		LastSuccessAt sql.NullInt64 `gorm:"column:last_success_at"`
	}
	if err := tx.Model(&models.BackupRecord{}).
		Select("MAX(CASE WHEN COALESCE(completed_at, 0) > 0 THEN COALESCE(completed_at, 0) ELSE COALESCE(updated_at, 0) END) AS last_success_at").
		Where("status = ?", models.BackupStatusCompleted).
		Scan(&lastSuccess).Error; err != nil {
		logDashboardQueryError("backup.records", err)
		return res
	}
	if lastSuccess.LastSuccessAt.Valid && lastSuccess.LastSuccessAt.Int64 > 0 {
		res.LastSuccessAt = lastSuccess.LastSuccessAt.Int64
	}

	res.OverdueDaysThreshold = backupOverdueThresholdDays(res.CronEnabled, res.CronExpression, now)
	thresholdMs := int64(res.OverdueDaysThreshold) * 24 * 60 * 60 * 1000
	switch {
	case !res.CronEnabled:
		res.IsOverdue = false
	case res.LastSuccessAt > 0:
		res.IsOverdue = nowMs-res.LastSuccessAt > thresholdMs
	case configUpdatedAt > 0:
		res.IsOverdue = nowMs-configUpdatedAt > thresholdMs
	default:
		res.IsOverdue = false
	}

	res.Available = true
	return res
}

func backupOverdueThresholdDays(cronEnabled bool, cronExpr string, now time.Time) int {
	if !cronEnabled {
		return defaultBackupOverdueDay
	}
	expr := strings.TrimSpace(cronExpr)
	if expr == "" {
		return defaultBackupOverdueDay
	}
	schedule, err := cron.ParseStandard(expr)
	if err != nil {
		return defaultBackupOverdueDay
	}
	first := schedule.Next(now)
	if first.IsZero() {
		return defaultBackupOverdueDay
	}
	second := schedule.Next(first)
	if second.IsZero() || !second.After(first) {
		return defaultBackupOverdueDay
	}
	intervalDays := int(math.Ceil(second.Sub(first).Hours() / 24.0))
	if intervalDays < 1 {
		intervalDays = 1
	}
	return intervalDays + 1
}

func queryRecentActivitiesSummary(tx *gorm.DB) RecentActivitiesSummary {
	res := RecentActivitiesSummary{
		Items: []RecentActivityItem{},
	}

	items := make([]RecentActivityItem, 0, maxRecentActivities*3)
	succeededSources := 0

	if syncItems, err := queryRecentSyncActivities(tx); err != nil {
		logDashboardQueryError("recent_activities.sync", err)
	} else {
		succeededSources++
		items = append(items, syncItems...)
	}

	if scrapeItems, err := queryRecentScrapeActivities(tx); err != nil {
		logDashboardQueryError("recent_activities.scrape", err)
	} else {
		succeededSources++
		items = append(items, scrapeItems...)
	}

	if uploadItems, err := queryRecentUploadActivities(tx); err != nil {
		logDashboardQueryError("recent_activities.upload", err)
	} else {
		succeededSources++
		items = append(items, uploadItems...)
	}

	if backupItems, err := queryRecentBackupActivities(tx); err != nil {
		logDashboardQueryError("recent_activities.backup", err)
	} else {
		succeededSources++
		items = append(items, backupItems...)
	}

	if succeededSources == 0 {
		return res
	}

	slices.SortFunc(items, func(a, b RecentActivityItem) int {
		if c := cmp.Compare(b.FinishedAt, a.FinishedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	})
	if len(items) > maxRecentActivities {
		items = items[:maxRecentActivities]
	}

	res.Available = true
	res.Items = items
	return res
}

func queryRecentSyncActivities(tx *gorm.DB) ([]RecentActivityItem, error) {
	type syncRow struct {
		ID         uint              `gorm:"column:id"`
		SyncPathID uint              `gorm:"column:sync_path_id"`
		Status     models.SyncStatus `gorm:"column:status"`
		FinishedAt sql.NullInt64     `gorm:"column:finished_at"`
		UpdatedAt  sql.NullInt64     `gorm:"column:updated_at"`
		RemotePath string            `gorm:"column:remote_path"`
	}
	terminalStatuses := []models.SyncStatus{
		models.SyncStatusCompleted,
		models.SyncStatusFailed,
		models.SyncStatusPartial,
		models.SyncStatusIncomplete,
		models.SyncStatusCancelled,
	}
	var rows []syncRow
	err := tx.Model(&models.Sync{}).
		Select("id, sync_path_id, status, finished_at, updated_at, remote_path").
		Where("status IN ?", terminalStatuses).
		Order("CASE WHEN COALESCE(finished_at, 0) > 0 THEN COALESCE(finished_at, 0) ELSE COALESCE(updated_at, 0) END DESC, id DESC").
		Limit(maxRecentActivities).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	items := make([]RecentActivityItem, 0, len(rows))
	for _, row := range rows {
		finishedAt := row.FinishedAt.Int64
		if finishedAt <= 0 {
			finishedAt = row.UpdatedAt.Int64
		}
		items = append(items, RecentActivityItem{
			ID:         fmt.Sprintf("sync:%d", row.ID),
			Kind:       "sync",
			Title:      safeSyncActivityTitle(row.RemotePath, row.SyncPathID),
			Status:     mapSyncActivityStatus(row.Status),
			FinishedAt: finishedAt,
			RoutePath:  "/sync-records",
		})
	}
	return items, nil
}

func queryRecentScrapeActivities(tx *gorm.DB) ([]RecentActivityItem, error) {
	type scrapeRow struct {
		ID            uint                     `gorm:"column:id"`
		Name          string                   `gorm:"column:name"`
		VideoFilename string                   `gorm:"column:video_file_name"`
		Status        models.ScrapeMediaStatus `gorm:"column:status"`
		ScrapedAt     sql.NullInt64            `gorm:"column:scraped_at"`
		RenamedAt     sql.NullInt64            `gorm:"column:renamed_at"`
		UpdatedAt     sql.NullInt64            `gorm:"column:updated_at"`
	}
	terminalStatuses := []models.ScrapeMediaStatus{
		models.ScrapeMediaStatusScraped,
		models.ScrapeMediaStatusRenamed,
		models.ScrapeMediaStatusScrapeFailed,
		models.ScrapeMediaStatusRenameFailed,
	}
	var rows []scrapeRow
	err := tx.Model(&models.ScrapeMediaFile{}).
		Select("id, name, video_file_name, status, scraped_at, renamed_at, updated_at").
		Where("status IN ?", terminalStatuses).
		Order("CASE WHEN COALESCE(renamed_at, 0) >= COALESCE(scraped_at, 0) AND COALESCE(renamed_at, 0) > 0 THEN COALESCE(renamed_at, 0) WHEN COALESCE(scraped_at, 0) > 0 THEN COALESCE(scraped_at, 0) ELSE COALESCE(updated_at, 0) END DESC, id DESC").
		Limit(maxRecentActivities).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	items := make([]RecentActivityItem, 0, len(rows))
	for _, row := range rows {
		finishedAt := max(row.RenamedAt.Int64, row.ScrapedAt.Int64)
		if finishedAt <= 0 {
			finishedAt = row.UpdatedAt.Int64
		}
		status := "completed"
		if row.Status == models.ScrapeMediaStatusScrapeFailed || row.Status == models.ScrapeMediaStatusRenameFailed {
			status = "failed"
		}
		items = append(items, RecentActivityItem{
			ID:         fmt.Sprintf("scrape:%d", row.ID),
			Kind:       "scrape",
			Title:      safeScrapeActivityTitle(row.Name, row.VideoFilename, row.ID),
			Status:     status,
			FinishedAt: finishedAt,
			RoutePath:  "/scrape-records",
		})
	}
	return items, nil
}

func queryRecentUploadActivities(tx *gorm.DB) ([]RecentActivityItem, error) {
	type uploadRow struct {
		ID        uint                `gorm:"column:id"`
		FileName  string              `gorm:"column:file_name"`
		Status    models.UploadStatus `gorm:"column:status"`
		EndedAt   sql.NullInt64       `gorm:"column:ended_at"`
		UpdatedAt sql.NullInt64       `gorm:"column:updated_at"`
	}
	terminalStatuses := []models.UploadStatus{
		models.UploadStatusCompleted,
		models.UploadStatusFailed,
		models.UploadStatusCancelled,
	}
	var rows []uploadRow
	err := tx.Model(&models.DbUploadTask{}).
		Select("id, file_name, status, ended_at, updated_at").
		Where("status IN ?", terminalStatuses).
		Order("CASE WHEN COALESCE(ended_at, 0) > 0 THEN COALESCE(ended_at, 0) ELSE COALESCE(updated_at, 0) END DESC, id DESC").
		Limit(maxRecentActivities).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	items := make([]RecentActivityItem, 0, len(rows))
	for _, row := range rows {
		finishedAt := row.EndedAt.Int64
		if finishedAt <= 0 {
			finishedAt = row.UpdatedAt.Int64
		}
		items = append(items, RecentActivityItem{
			ID:         fmt.Sprintf("upload:%d", row.ID),
			Kind:       "upload",
			Title:      safeUploadActivityTitle(row.FileName, row.ID),
			Status:     mapUploadActivityStatus(row.Status),
			FinishedAt: finishedAt,
			RoutePath:  "/upload-queue",
		})
	}
	return items, nil
}

func queryRecentBackupActivities(tx *gorm.DB) ([]RecentActivityItem, error) {
	type backupRow struct {
		ID          uint          `gorm:"column:id"`
		BackupType  string        `gorm:"column:backup_type"`
		Status      string        `gorm:"column:status"`
		CompletedAt sql.NullInt64 `gorm:"column:completed_at"`
		UpdatedAt   sql.NullInt64 `gorm:"column:updated_at"`
	}
	terminalStatuses := []string{
		models.BackupStatusCompleted,
		models.BackupStatusFailed,
		models.BackupStatusCancelled,
		models.BackupStatusTimeout,
		models.BackupStatusUnconfirmed,
	}
	var rows []backupRow
	err := tx.Model(&models.BackupRecord{}).
		Select("id, backup_type, status, completed_at, updated_at").
		Where("status IN ?", terminalStatuses).
		Order("CASE WHEN COALESCE(completed_at, 0) > 0 THEN COALESCE(completed_at, 0) ELSE COALESCE(updated_at, 0) END DESC, id DESC").
		Limit(maxRecentActivities).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	items := make([]RecentActivityItem, 0, len(rows))
	for _, row := range rows {
		finishedAt := row.CompletedAt.Int64
		if finishedAt <= 0 {
			finishedAt = row.UpdatedAt.Int64
		}
		title := "手动备份"
		if row.BackupType == models.BackupTypeAuto {
			title = "自动备份"
		}
		items = append(items, RecentActivityItem{
			ID:         fmt.Sprintf("backup:%d", row.ID),
			Kind:       "backup",
			Title:      title,
			Status:     row.Status,
			FinishedAt: finishedAt,
			RoutePath:  "/database/backup/records",
		})
	}
	return items, nil
}

func queryUpcomingTasksSummary(tx *gorm.DB, now time.Time) UpcomingTasksSummary {
	res := UpcomingTasksSummary{
		Items: []UpcomingTaskItem{},
	}

	entries := snapshotUpcomingCronEntries(now)
	if len(entries) == 0 {
		res.Available = true
		return res
	}

	var (
		hasGlobalStrm bool
		syncPathIDs   []uint
		scrapePathIDs []uint
	)
	for _, entry := range entries {
		switch entry.Kind {
		case synccron.UpcomingKindStrmGlobal:
			hasGlobalStrm = true
		case synccron.UpcomingKindStrmPath:
			if entry.TargetID > 0 {
				syncPathIDs = append(syncPathIDs, entry.TargetID)
			}
		case synccron.UpcomingKindScrapePath:
			if entry.TargetID > 0 {
				scrapePathIDs = append(scrapePathIDs, entry.TargetID)
			}
		}
	}

	var globalStrmPathCount int64
	if hasGlobalStrm {
		if err := tx.Model(&models.SyncPath{}).
			Where("cron_enabled = ? AND (cron_expression IS NULL OR TRIM(cron_expression) = '')", true).
			Count(&globalStrmPathCount).Error; err != nil {
			logDashboardQueryError("upcoming_tasks.sync_global", err)
			return res
		}
	}

	syncTitles := make(map[uint]string, len(syncPathIDs))
	if len(syncPathIDs) > 0 {
		type syncPathRow struct {
			ID         uint   `gorm:"column:id"`
			RemotePath string `gorm:"column:remote_path"`
		}
		var rows []syncPathRow
		if err := tx.Model(&models.SyncPath{}).
			Select("id, remote_path").
			Where("id IN ?", syncPathIDs).
			Scan(&rows).Error; err != nil {
			logDashboardQueryError("upcoming_tasks.sync_paths", err)
			return res
		}
		for _, row := range rows {
			syncTitles[row.ID] = safeSyncActivityTitle(row.RemotePath, row.ID)
		}
	}

	scrapeTitles := make(map[uint]string, len(scrapePathIDs))
	if len(scrapePathIDs) > 0 {
		type scrapePathRow struct {
			ID         uint   `gorm:"column:id"`
			SourcePath string `gorm:"column:source_path"`
			DestPath   string `gorm:"column:dest_path"`
		}
		var rows []scrapePathRow
		if err := tx.Model(&models.ScrapePath{}).
			Select("id, source_path, dest_path").
			Where("id IN ?", scrapePathIDs).
			Scan(&rows).Error; err != nil {
			logDashboardQueryError("upcoming_tasks.scrape_paths", err)
			return res
		}
		for _, row := range rows {
			scrapeTitles[row.ID] = safeScrapePathTitle(row.SourcePath, row.DestPath, row.ID)
		}
	}

	items := make([]UpcomingTaskItem, 0, len(entries))
	for _, entry := range entries {
		if entry.NextRunAt.IsZero() {
			continue
		}
		nextMs := entry.NextRunAt.UTC().UnixMilli()
		switch entry.Kind {
		case synccron.UpcomingKindStrmGlobal:
			if globalStrmPathCount <= 0 {
				continue
			}
			items = append(items, UpcomingTaskItem{
				ID:             "sync:global",
				Kind:           "sync",
				Title:          fmt.Sprintf("STRM 全局同步（%d 个目录）", globalStrmPathCount),
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/sync-directories",
			})
		case synccron.UpcomingKindStrmPath:
			title, ok := syncTitles[entry.TargetID]
			if !ok {
				continue
			}
			items = append(items, UpcomingTaskItem{
				ID:             fmt.Sprintf("sync:%d", entry.TargetID),
				Kind:           "sync",
				Title:          "STRM 同步 · " + title,
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/sync-directories",
			})
		case synccron.UpcomingKindScrapePath:
			title, ok := scrapeTitles[entry.TargetID]
			if !ok {
				continue
			}
			items = append(items, UpcomingTaskItem{
				ID:             fmt.Sprintf("scrape:%d", entry.TargetID),
				Kind:           "scrape",
				Title:          "刮削目录 · " + title,
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/scrape-paths",
			})
		case synccron.UpcomingKindMediaLibrary:
			items = append(items, UpcomingTaskItem{
				ID:             fmt.Sprintf("media_library:%s", entry.MediaServer),
				Kind:           "media_library",
				Title:          entry.MediaServer.DisplayName() + " 媒体库同步",
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/settings/media-library#" + string(entry.MediaServer),
			})
		case synccron.UpcomingKindBackup:
			items = append(items, UpcomingTaskItem{
				ID:             "backup:auto",
				Kind:           "backup",
				Title:          "数据库自动备份",
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/database/backup/settings",
			})
		case synccron.UpcomingKindUpdate:
			items = append(items, UpcomingTaskItem{
				ID:             "update:check",
				Kind:           "update",
				Title:          "自动检查更新",
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/update",
			})
		case synccron.UpcomingKindSyncCleanup:
			items = append(items, UpcomingTaskItem{
				ID:             "maintenance:sync-cleanup",
				Kind:           "maintenance",
				Title:          "清理过期同步记录",
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/sync-records",
			})
		case synccron.UpcomingKindDBMaintenance:
			items = append(items, UpcomingTaskItem{
				ID:             "maintenance:db",
				Kind:           "maintenance",
				Title:          "数据库定时维护",
				CronExpression: entry.Expression,
				NextRunAt:      nextMs,
				RoutePath:      "/database/repair",
			})
		}
	}

	slices.SortFunc(items, func(a, b UpcomingTaskItem) int {
		if c := cmp.Compare(a.NextRunAt, b.NextRunAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})

	res.Available = true
	res.Items = items
	return res
}

func safeScrapePathTitle(sourcePath string, destPath string, id uint) string {
	if base := safePathBasename(sourcePath); base != "" {
		return base
	}
	if base := safePathBasename(destPath); base != "" {
		return base
	}
	return fmt.Sprintf("刮削目录 #%d", id)
}

func queryOnboardingSummary(tx *gorm.DB, accounts *AccountsSummary, syncSummary *SyncSummary, mediaLibrary *MediaLibrarySummary) OnboardingSummary {
	res := OnboardingSummary{}

	if accounts != nil {
		if !accounts.Available {
			return OnboardingSummary{}
		}
		res.HasAccount = accounts.Total > 0
	} else {
		var accountIDs []uint
		if err := tx.Model(&models.Account{}).Select("id").Limit(1).Pluck("id", &accountIDs).Error; err != nil {
			logDashboardQueryError("onboarding.accounts", err)
			return OnboardingSummary{}
		}
		res.HasAccount = len(accountIDs) > 0
	}

	if syncSummary != nil {
		if !syncSummary.Available {
			return OnboardingSummary{}
		}
		res.HasSyncPath = syncSummary.Total > 0
	} else {
		var syncPathIDs []uint
		if err := tx.Model(&models.SyncPath{}).Select("id").Limit(1).Pluck("id", &syncPathIDs).Error; err != nil {
			logDashboardQueryError("onboarding.sync_paths", err)
			return OnboardingSummary{}
		}
		res.HasSyncPath = len(syncPathIDs) > 0
	}

	var hasStrmOrMediaLibrary bool
	if mediaLibrary != nil {
		if !mediaLibrary.Available {
			return OnboardingSummary{}
		}
		hasStrmOrMediaLibrary = mediaLibrary.EmbyConfigured || mediaLibrary.JellyfinConfigured
	} else {
		var mediaIDs []uint
		if err := tx.Model(&models.MediaServerConfig{}).
			Select("id").
			Where(
				"media_server_type IN ? AND enabled = ? AND server_url IS NOT NULL AND TRIM(server_url) <> '' AND api_key IS NOT NULL AND TRIM(api_key) <> ''",
				[]models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin},
				true,
			).
			Limit(1).
			Pluck("id", &mediaIDs).Error; err != nil {
			logDashboardQueryError("onboarding.media_library", err)
			return OnboardingSummary{}
		}
		hasStrmOrMediaLibrary = len(mediaIDs) > 0
	}

	if !hasStrmOrMediaLibrary {
		var settingsIDs []uint
		if err := tx.Model(&models.Settings{}).
			Select("id").
			Where("strm_base_url IS NOT NULL AND TRIM(strm_base_url) <> ''").
			Limit(1).
			Pluck("id", &settingsIDs).Error; err != nil {
			logDashboardQueryError("onboarding.settings", err)
			return OnboardingSummary{}
		}
		if len(settingsIDs) > 0 {
			hasStrmOrMediaLibrary = true
		} else {
			var syncPathStrmIDs []uint
			if err := tx.Model(&models.SyncPath{}).
				Select("id").
				Where("strm_base_url IS NOT NULL AND TRIM(strm_base_url) <> ''").
				Limit(1).
				Pluck("id", &syncPathStrmIDs).Error; err != nil {
				logDashboardQueryError("onboarding.sync_path_strm", err)
				return OnboardingSummary{}
			}
			hasStrmOrMediaLibrary = len(syncPathStrmIDs) > 0
		}
	}
	res.HasStrmOrMediaLibrary = hasStrmOrMediaLibrary

	var completedIDs []uint
	if err := tx.Model(&models.Sync{}).
		Select("id").
		Where("status = ?", models.SyncStatusCompleted).
		Limit(1).
		Pluck("id", &completedIDs).Error; err != nil {
		logDashboardQueryError("onboarding.completed_sync", err)
		return OnboardingSummary{}
	}
	res.HasCompletedSync = len(completedIDs) > 0
	res.AllDone = res.HasAccount && res.HasSyncPath && res.HasStrmOrMediaLibrary && res.HasCompletedSync
	res.Available = true
	return res
}

func safeSyncActivityTitle(remotePath string, syncPathID uint) string {
	if base := safePathBasename(remotePath); base != "" {
		return base
	}
	if syncPathID > 0 {
		return fmt.Sprintf("同步目录 #%d", syncPathID)
	}
	return "手动同步"
}

func safeScrapeActivityTitle(name string, videoFilename string, id uint) string {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return trimmed
	}
	if base := safePathBasename(videoFilename); base != "" {
		return base
	}
	return fmt.Sprintf("刮削任务 #%d", id)
}

func safeUploadActivityTitle(fileName string, id uint) string {
	if base := safePathBasename(fileName); base != "" {
		return base
	}
	return fmt.Sprintf("上传任务 #%d", id)
}

func mapUploadActivityStatus(status models.UploadStatus) string {
	switch status {
	case models.UploadStatusCompleted:
		return "completed"
	case models.UploadStatusFailed:
		return "failed"
	case models.UploadStatusCancelled:
		return "cancelled"
	default:
		return "pending"
	}
}

func safePathBasename(raw string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if cleaned == "" {
		return ""
	}
	base := pathpkg.Base(cleaned)
	if base == "" || base == "." || base == "/" {
		return ""
	}
	return base
}

func mapSyncActivityStatus(status models.SyncStatus) string {
	switch status {
	case models.SyncStatusCompleted:
		return "completed"
	case models.SyncStatusFailed:
		return "failed"
	case models.SyncStatusPartial:
		return "partial"
	case models.SyncStatusIncomplete:
		return "incomplete"
	case models.SyncStatusCancelled:
		return "cancelled"
	case models.SyncStatusInProgress:
		return "running"
	default:
		return "pending"
	}
}

func logDashboardQueryError(domain string, err error) {
	if helpers.AppLogger != nil && err != nil {
		helpers.AppLogger.Warnf("聚合首页总览子域 %s 查询失败：%s", domain, helpers.SafeLogError(err))
	}
}
