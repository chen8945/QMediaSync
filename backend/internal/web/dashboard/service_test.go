package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupDashboardTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败：%v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatalf("读取底层测试数据库失败：%v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	oldDB, oldLogger := db.Db, helpers.AppLogger
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
		helpers.AppLogger = oldLogger
	})

	if err := conn.AutoMigrate(
		&models.Account{},
		&models.SyncPath{},
		&models.Sync{},
		&models.DbUploadTask{},
		&models.DbDownloadTask{},
		&models.ScrapePath{},
		&models.ScrapeMediaFile{},
		&models.MediaServerConfig{},
		&models.BackupConfig{},
		&models.BackupRecord{},
		&models.Settings{},
	); err != nil {
		t.Fatalf("迁移首页聚合测试表失败：%v", err)
	}
	return conn
}

func TestBuildSummaryEmptyDB(t *testing.T) {
	conn := setupDashboardTestDB(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	summary := buildSummary(context.Background(), conn, now)

	if !summary.Accounts.Available || summary.Accounts.Total != 0 || summary.Accounts.Unauthorized != 0 {
		t.Fatalf("空库 accounts 异常：%+v", summary.Accounts)
	}
	if summary.Accounts.BySourceType["115"] != 0 || summary.Accounts.BySourceType["baidupan"] != 0 || summary.Accounts.BySourceType["openlist"] != 0 {
		t.Fatalf("空库 accounts.by_source_type 异常：%+v", summary.Accounts.BySourceType)
	}
	if !summary.Sync.Available || summary.Sync.Total != 0 || summary.Sync.CronEnabled != 0 || summary.Sync.Failed24h != 0 {
		t.Fatalf("空库 sync 异常：%+v", summary.Sync)
	}
	if !summary.Queues.Available || summary.Queues.UploadActive != 0 || summary.Queues.UploadFailed != 0 || summary.Queues.DownloadActive != 0 || summary.Queues.DownloadFailed != 0 {
		t.Fatalf("空库 queues 异常：%+v", summary.Queues)
	}
	if !summary.Scrape.Available || summary.Scrape.Total != 0 || summary.Scrape.Failed24h != 0 || summary.Scrape.FailedTotal != 0 {
		t.Fatalf("空库 scrape 异常：%+v", summary.Scrape)
	}
	if !summary.MediaLibrary.Available || summary.MediaLibrary.EmbyConfigured || summary.MediaLibrary.JellyfinConfigured || summary.MediaLibrary.EmbyLastSyncAt != 0 || summary.MediaLibrary.JellyfinLastSyncAt != 0 {
		t.Fatalf("空库 media_library 异常：%+v", summary.MediaLibrary)
	}
	if !summary.Backup.Available || summary.Backup.CronEnabled || summary.Backup.LastSuccessAt != 0 || summary.Backup.OverdueDaysThreshold != 7 || summary.Backup.IsOverdue {
		t.Fatalf("空库 backup 异常：%+v", summary.Backup)
	}
	if !summary.RecentActivities.Available || summary.RecentActivities.Items == nil || len(summary.RecentActivities.Items) != 0 {
		t.Fatalf("空库 recent_activities 异常：%+v", summary.RecentActivities)
	}
	if !summary.Onboarding.Available || summary.Onboarding.HasAccount || summary.Onboarding.HasSyncPath || summary.Onboarding.HasStrmOrMediaLibrary || summary.Onboarding.HasCompletedSync || summary.Onboarding.AllDone {
		t.Fatalf("空库 onboarding 异常：%+v", summary.Onboarding)
	}
}

func TestBuildSummaryPopulatedAndZeroCredentialLeakage(t *testing.T) {
	conn := setupDashboardTestDB(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	nowMs := now.UTC().UnixMilli()
	const hourMs = int64(3_600_000)
	const dayMs = int64(24 * 3_600_000)

	const (
		secretAccessToken   = "SECRET_ACCESS_TOKEN_9911"
		secretRefreshToken  = "SECRET_REFRESH_TOKEN_8822"
		secretPassword      = "SECRET_OPENLIST_PASS_7733"
		secretEmbyAPIKey    = "SECRET_EMBY_API_KEY_6644"
		secretJellyfinKey   = "SECRET_JELLYFIN_KEY_5555"
		secretLocalPath     = "/private/host/mnt/secret_local_dir"
		secretBackupPath    = "/private/host/backups/secret_backup_2026.zip"
		secretFailureDetail = "SQL_SECRET_ERROR_DETAIL_4466"
		secretTokenError    = "TOKEN_ERROR_SECRET_3377"
	)

	accounts := []models.Account{
		{Name: "115-ok", SourceType: models.SourceType115, UserId: "u1", Token: secretAccessToken, RefreshToken: secretRefreshToken},
		{Name: "115-empty", SourceType: models.SourceType115, UserId: "u2", Token: ""},
		{Name: "baidu-err", SourceType: models.SourceTypeBaiduPan, UserId: "u3", Token: "bd-tok", TokenFailedReason: secretTokenError},
		{Name: "ol-ok", SourceType: models.SourceTypeOpenList, UserId: "u4", Token: "ol-tok", Password: secretPassword, BaseUrl: "http://127.0.0.1:5244"},
	}
	if err := conn.Create(&accounts).Error; err != nil {
		t.Fatalf("创建测试账号失败：%v", err)
	}

	syncPaths := []models.SyncPath{
		{BaseCid: "cid-1", LocalPath: secretLocalPath, RemotePath: "/Media/Movies", SourceType: models.SourceType115, AccountId: accounts[0].ID, EnableCron: true},
		{BaseCid: "cid-2", LocalPath: secretLocalPath + "/2", RemotePath: "/Media/Shows", SourceType: models.SourceType115, AccountId: accounts[0].ID, EnableCron: false},
	}
	if err := conn.Create(&syncPaths).Error; err != nil {
		t.Fatalf("创建同步目录失败：%v", err)
	}

	syncs := []models.Sync{
		{SyncPathId: syncPaths[0].ID, Status: models.SyncStatusCompleted, FinishAt: nowMs - 2*hourMs, LocalPath: secretLocalPath, RemotePath: "/Media/Movies"},
		{SyncPathId: syncPaths[0].ID, Status: models.SyncStatusFailed, FinishAt: nowMs - 3*hourMs, LocalPath: secretLocalPath, RemotePath: "/Media/Shows", FailReason: secretFailureDetail},
		{SyncPathId: syncPaths[1].ID, Status: models.SyncStatusFailed, FinishAt: nowMs - 48*hourMs, LocalPath: secretLocalPath, RemotePath: "/Media/Old", FailReason: secretFailureDetail},
	}
	if err := conn.Create(&syncs).Error; err != nil {
		t.Fatalf("创建同步记录失败：%v", err)
	}

	uploads := []models.DbUploadTask{
		{Status: models.UploadStatusPending, LocalFullPath: secretLocalPath + "/a.mkv"},
		{Status: models.UploadStatusUploading, LocalFullPath: secretLocalPath + "/b.mkv"},
		{Status: models.UploadStatusRemoteCompletedFinalizing, LocalFullPath: secretLocalPath + "/c.mkv"},
		{Status: models.UploadStatusFailed, FileName: "failed_clip.mkv", LocalFullPath: secretLocalPath + "/d.mkv", Error: secretFailureDetail, EndTime: nowMs - 45*60_000},
		{Status: models.UploadStatusCompleted, FileName: "done_clip.mkv", LocalFullPath: secretLocalPath + "/e.mkv", EndTime: nowMs - 90*60_000},
	}
	if err := conn.Create(&uploads).Error; err != nil {
		t.Fatalf("创建上传任务失败：%v", err)
	}

	downloads := []models.DbDownloadTask{
		{Status: models.DownloadStatusPending, LocalFullPath: secretLocalPath + "/1.srt"},
		{Status: models.DownloadStatusDownloading, LocalFullPath: secretLocalPath + "/2.srt"},
		{Status: models.DownloadStatusFailed, LocalFullPath: secretLocalPath + "/3.srt", Error: secretFailureDetail},
		{Status: models.DownloadStatusCompleted, LocalFullPath: secretLocalPath + "/4.srt"},
	}
	if err := conn.Create(&downloads).Error; err != nil {
		t.Fatalf("创建下载任务失败：%v", err)
	}

	scrapePaths := []models.ScrapePath{
		{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie, SourcePath: secretLocalPath, DestPath: secretLocalPath + "/out", VideoExt: `[".mkv"]`},
		{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow, SourcePath: secretLocalPath + "/tv", DestPath: secretLocalPath + "/tvout", VideoExt: `[".mkv"]`},
	}
	if err := conn.Create(&scrapePaths).Error; err != nil {
		t.Fatalf("创建刮削目录失败：%v", err)
	}

	scrapeFiles := []models.ScrapeMediaFile{
		{ScrapePathId: scrapePaths[0].ID, Name: "Inception", Status: models.ScrapeMediaStatusScrapeFailed, ScrapeTime: nowMs - 4*hourMs, FailedReason: secretFailureDetail},
		{ScrapePathId: scrapePaths[0].ID, Name: "Interstellar", Status: models.ScrapeMediaStatusRenameFailed, RenameTime: nowMs - 5*hourMs, FailedReason: secretFailureDetail},
		{ScrapePathId: scrapePaths[0].ID, Name: "OldFail", Status: models.ScrapeMediaStatusScrapeFailed, ScrapeTime: nowMs - 72*hourMs},
		{ScrapePathId: scrapePaths[1].ID, Name: "Dune", Status: models.ScrapeMediaStatusRenamed, RenameTime: nowMs - 1*hourMs},
	}
	if err := conn.Create(&scrapeFiles).Error; err != nil {
		t.Fatalf("创建刮削记录失败：%v", err)
	}

	mediaConfigs := []models.MediaServerConfig{
		{MediaServerType: models.MediaServerEmby, ServerURL: "http://emby.internal:8096", APIKey: secretEmbyAPIKey, Enabled: true, LastSyncedAt: nowMs - 6*hourMs},
		{MediaServerType: models.MediaServerJellyfin, ServerURL: "http://jellyfin.internal:8096", APIKey: secretJellyfinKey, Enabled: true, LastError: secretFailureDetail},
	}
	if err := conn.Create(&mediaConfigs).Error; err != nil {
		t.Fatalf("创建媒体服务器配置失败：%v", err)
	}

	if err := conn.Create(&models.BackupConfig{BackupEnabled: 1, BackupCron: "0 3 * * *"}).Error; err != nil {
		t.Fatalf("创建备份配置失败：%v", err)
	}
	backupRecords := []models.BackupRecord{
		{Status: models.BackupStatusCompleted, BackupType: models.BackupTypeAuto, FilePath: secretBackupPath, CompletedAt: nowMs - 3*dayMs},
		{Status: models.BackupStatusFailed, BackupType: models.BackupTypeManual, FilePath: secretBackupPath, FailureReason: secretFailureDetail, CompletedAt: nowMs - 30*60_000},
	}
	if err := conn.Create(&backupRecords).Error; err != nil {
		t.Fatalf("创建备份记录失败：%v", err)
	}

	summary := buildSummary(context.Background(), conn, now)

	// 1. accounts
	if !summary.Accounts.Available || summary.Accounts.Total != 4 || summary.Accounts.Unauthorized != 2 {
		t.Fatalf("accounts 聚合异常：%+v", summary.Accounts)
	}
	if summary.Accounts.BySourceType["115"] != 2 || summary.Accounts.BySourceType["baidupan"] != 1 || summary.Accounts.BySourceType["openlist"] != 1 {
		t.Fatalf("accounts.by_source_type 异常：%+v", summary.Accounts.BySourceType)
	}

	// 2. sync
	if !summary.Sync.Available || summary.Sync.Total != 2 || summary.Sync.CronEnabled != 1 || summary.Sync.Failed24h != 1 {
		t.Fatalf("sync 聚合异常：%+v", summary.Sync)
	}

	// 3. queues
	if !summary.Queues.Available || summary.Queues.UploadActive != 3 || summary.Queues.UploadFailed != 1 || summary.Queues.DownloadActive != 2 || summary.Queues.DownloadFailed != 1 {
		t.Fatalf("queues 聚合异常：%+v", summary.Queues)
	}

	// 4. scrape
	if !summary.Scrape.Available || summary.Scrape.Total != 2 || summary.Scrape.Failed24h != 2 || summary.Scrape.FailedTotal != 3 {
		t.Fatalf("scrape 聚合异常：%+v", summary.Scrape)
	}

	// 5. media_library
	if !summary.MediaLibrary.Available || !summary.MediaLibrary.EmbyConfigured || summary.MediaLibrary.EmbyLastSyncAt != nowMs-6*hourMs || summary.MediaLibrary.EmbyLastStatus != "completed" {
		t.Fatalf("emby media_library 聚合异常：%+v", summary.MediaLibrary)
	}
	if !summary.MediaLibrary.JellyfinConfigured || summary.MediaLibrary.JellyfinLastStatus != "failed" {
		t.Fatalf("jellyfin media_library 聚合异常：%+v", summary.MediaLibrary)
	}

	// 6. backup（每日备份阈值 2 天，3 天前成功应判为超期）
	if !summary.Backup.Available || !summary.Backup.CronEnabled || summary.Backup.CronExpression != "0 3 * * *" || summary.Backup.LastSuccessAt != nowMs-3*dayMs || summary.Backup.OverdueDaysThreshold != 2 || !summary.Backup.IsOverdue {
		t.Fatalf("backup 聚合异常：%+v", summary.Backup)
	}

	// 7. recent_activities 按完成时间倒序合并跨子域终态记录
	if !summary.RecentActivities.Available || len(summary.RecentActivities.Items) == 0 {
		t.Fatalf("recent_activities 聚合异常：%+v", summary.RecentActivities)
	}
	for i := 1; i < len(summary.RecentActivities.Items); i++ {
		if summary.RecentActivities.Items[i-1].FinishedAt < summary.RecentActivities.Items[i].FinishedAt {
			t.Fatalf("recent_activities 未按 finished_at 降序排列：%+v", summary.RecentActivities.Items)
		}
	}
	if summary.RecentActivities.Items[0].Kind != "backup" || summary.RecentActivities.Items[0].RoutePath != "/database/backup/records" {
		t.Fatalf("最新活动应为 30 分钟前的手动备份，实际：%+v", summary.RecentActivities.Items[0])
	}

	// 8. onboarding
	if !summary.Onboarding.Available || !summary.Onboarding.HasAccount || !summary.Onboarding.HasSyncPath || !summary.Onboarding.HasStrmOrMediaLibrary || !summary.Onboarding.HasCompletedSync || !summary.Onboarding.AllDone {
		t.Fatalf("onboarding 聚合异常：%+v", summary.Onboarding)
	}

	// 9. 严禁泄露任何凭据、密钥、宿主机路径或原始错误详情
	rawJSON, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("序列化首页总览失败：%v", err)
	}
	payload := string(rawJSON)
	for _, secret := range []string{
		secretAccessToken,
		secretRefreshToken,
		secretPassword,
		secretEmbyAPIKey,
		secretJellyfinKey,
		secretLocalPath,
		secretBackupPath,
		secretFailureDetail,
		secretTokenError,
		"emby.internal",
		"jellyfin.internal",
	} {
		if strings.Contains(payload, secret) {
			t.Fatalf("首页聚合响应泄露敏感内容 %q：%s", secret, payload)
		}
	}
}

func TestBuildSummarySingleSubdomainDegradation(t *testing.T) {
	conn := setupDashboardTestDB(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	if err := conn.Migrator().DropTable(&models.DbUploadTask{}); err != nil {
		t.Fatalf("删除 upload_tasks 失败：%v", err)
	}

	summary := buildSummary(context.Background(), conn, now)
	if summary.Queues.Available {
		t.Fatalf("upload_tasks 缺失时 queues.available 应为 false：%+v", summary.Queues)
	}
	if !summary.Accounts.Available || !summary.Sync.Available || !summary.Scrape.Available ||
		!summary.MediaLibrary.Available || !summary.Backup.Available ||
		!summary.RecentActivities.Available || !summary.Onboarding.Available {
		t.Fatalf("单子域故障不应连带破坏其余子块：%+v", summary)
	}
}

func TestBuildSummaryBackupOverdueThresholdBySchedule(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		cronEnabled bool
		expr        string
		wantDays    int
	}{
		{name: "禁用定时回退默认 7 天", cronEnabled: false, expr: "0 3 * * *", wantDays: 7},
		{name: "无效表达式回退默认 7 天", cronEnabled: true, expr: "invalid-cron", wantDays: 7},
		{name: "每日备份阈值为 2 天", cronEnabled: true, expr: "0 3 * * *", wantDays: 2},
		{name: "每周备份阈值为 8 天", cronEnabled: true, expr: "0 3 * * 0", wantDays: 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := backupOverdueThresholdDays(tc.cronEnabled, tc.expr, now); got != tc.wantDays {
				t.Fatalf("backupOverdueThresholdDays(%v, %q) = %d, want %d", tc.cronEnabled, tc.expr, got, tc.wantDays)
			}
		})
	}
}
