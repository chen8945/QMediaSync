package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

// writeHistoricalV74LogicalDir 按指定历史版本（67..74）构建符合逻辑格式 2 校验规范的备份目录与清单。
// rowsByTable 以历史表名为键；未提供的列按列类型自动补齐确定性零值，不在该版本列集合内的键自动剔除。
func writeHistoricalV74LogicalDir(
	t *testing.T,
	conn *gorm.DB,
	version int,
	rowsByTable map[string][]map[string]any,
) (string, *logicalManifest) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tables"), 0700); err != nil {
		t.Fatal(err)
	}
	v74Tables, v74Excluded, err := logicalTablesV74(conn)
	if err != nil {
		t.Fatal(err)
	}
	tables := logicalTablesForSchemaVersion(v74Tables, version)
	excluded := logicalExclusionsForSchemaVersion(v74Excluded, version)

	for i := range tables {
		table := &tables[i]
		rows := rowsByTable[table.Name]
		if table.Name == "migrator" && len(rows) == 0 {
			rows = []map[string]any{{
				"id":           int64(1),
				"created_at":   int64(0),
				"updated_at":   int64(0),
				"version_code": int64(version),
			}}
		}
		var buf bytes.Buffer
		for _, srcRow := range rows {
			encodedRow := make(map[string]any, len(table.Columns))
			for _, col := range table.Columns {
				if val, exists := srcRow[col.Name]; exists {
					encodedRow[col.Name] = val
					continue
				}
				encodedRow[col.Name] = historicalLogicalColumnZeroValue(col)
			}
			line, err := json.Marshal(encodedRow)
			if err != nil {
				t.Fatal(err)
			}
			buf.Write(line)
			buf.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(dir, table.File), buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(buf.Bytes())
		table.RowCount = int64(len(rows))
		table.SHA256 = hex.EncodeToString(sum[:])
	}

	manifest := &logicalManifest{
		ApplicationVersion: "v0.74.0-test",
		FormatVersion:      logicalFormatVersion,
		SchemaVersion:      version,
		SourceEngine:       conn.Dialector.Name(),
		CreatedAt:          time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		TimePrecision:      logicalTimePrecision,
		Tables:             tables,
		Excluded:           excluded,
	}
	writeCompatibilityManifest(t, dir, manifest)
	return dir, manifest
}

func historicalLogicalColumnZeroValue(col logicalColumn) any {
	switch col.Type {
	case "integer", "unsigned_integer":
		return int64(0)
	case "float":
		return float64(0)
	case "boolean":
		return false
	case "timestamp":
		return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	default:
		return ""
	}
}

func TestFrozenV74DescriptorMatchesV74Schema(t *testing.T) {
	registered := models.AllTables
	conn := setupBackupTest(t)
	models.AllTables = registered

	tables, excluded, err := logicalTablesV74(conn)
	if err != nil {
		t.Fatal(err)
	}
	// v74 全量 54 张模型 = 50 张数据表 + 4 张排除表（directory_operations / user_sessions / emby_observed_evidence_indices / emby_item_memberships）
	if len(tables) != 50 {
		t.Fatalf("v74 data table count = %d, want 50", len(tables))
	}
	tableByName := make(map[string]logicalTable, len(tables))
	for _, table := range tables {
		tableByName[table.Name] = table
	}
	for _, wantTable := range []string{
		"migrator", "backup_config", "backup_record", "account", "fnos_proxy_config",
		"emby_config", "jellyfin_config", "emby_media_items", "emby_media_sync_files",
		"emby_libraries", "emby_library_sync_paths", "emby_library_refresh_tasks",
		"emby_index_states", "emby_item_states", "emby_item_evidences",
		"emby_webhook_records", "emby_webhook_targets",
		"db_download_tasks", "db_upload_tasks",
		"meo_w_channel_configs", "server_chan_channel_configs",
	} {
		if _, ok := tableByName[wantTable]; !ok {
			t.Fatalf("frozen v74 descriptor missing table %s", wantTable)
		}
	}
	hasCol := func(tableName, colName string) bool {
		for _, col := range tableByName[tableName].Columns {
			if col.Name == colName {
				return true
			}
		}
		return false
	}
	for _, pair := range [][2]string{
		{"migrator", "version_code"},
		{"settings", "meo_w_name"},
		{"settings", "download_threads"},
		{"server_chan_channel_configs", "sckey"},
		{"emby_config", "emby_url"},
		{"jellyfin_config", "jellyfin_url"},
		{"sync_files", "m_time"},
		{"sync_files", "pick_code"},
		{"sync_files", "openlist_object_id"},
	} {
		if !hasCol(pair[0], pair[1]) {
			t.Fatalf("frozen v74 descriptor missing column %s.%s", pair[0], pair[1])
		}
	}
	excludedTables := make(map[string]bool)
	retiredCols := 0
	for _, ex := range excluded {
		if ex.Column == "" {
			excludedTables[ex.Name] = true
		} else {
			retiredCols++
		}
	}
	for _, name := range []string{"directory_operations", "user_sessions", "emby_observed_evidence_indices", "emby_item_memberships"} {
		if !excludedTables[name] {
			t.Fatalf("frozen v74 descriptor missing excluded table %s", name)
		}
	}
	if retiredCols != 11 {
		t.Fatalf("v74 retired column exclusion count = %d, want 11", retiredCols)
	}
}

func TestRestoreFullV74LogicalArchiveToV75(t *testing.T) {
	testRestoreFullV74LogicalArchiveToV75(t, setupBackupTest)
}

func testRestoreFullV74LogicalArchiveToV75(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	registered := models.AllTables
	conn := setup(t)
	models.AllTables = registered
	if err := conn.AutoMigrate(registered...); err != nil {
		t.Fatal(err)
	}

	// 写入本机备份历史（必须在恢复后原样保留）、瞬态运行记录（恢复后必须清空）及残留 pre-v75 旧表名（必须在恢复前被安全清理）。
	localHistory := models.BackupRecord{
		BaseModel:     models.BaseModel{ID: 900, CreatedAt: 1700000100000, UpdatedAt: 1700000100000},
		Status:        models.BackupStatusCompleted,
		FilePath:      filepath.Join(BackupDirectory(), "local-keep.zip"),
		CreatedReason: "must survive v74 restore",
	}
	if err := conn.Create(&localHistory).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.UserSession{SessionID: "target-browser", TokenID: "target-token"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.DirectoryOperation{Kind: "test-kind", ResourceKey: "target-res", TargetID: 2, KeyHash: "target-op-key-hash", Status: "pending", Payload: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, lingering := range []string{"account", "emby_config", "jellyfin_config", "emby_media_items", "backup_record"} {
		if err := conn.Exec(`CREATE TABLE "` + lingering + `" (id INTEGER PRIMARY KEY)`).Error; err != nil {
			t.Fatal(err)
		}
	}

	totpSecret, err := helpers.EncryptLocalSecret("JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	passwordHash, err := models.HashUserPassword("v74-admin-pass")
	if err != nil {
		t.Fatal(err)
	}

	// 构造 Gate A Lock B2：Emby id=1 与 Jellyfin id=1 合并后 Jellyfin 将重编号为 id=2。
	const (
		embyURL   = "http://emby.v74.invalid:8096"
		embyKey   = "emby-secret-key"
		jfURL     = "http://jellyfin.v74.invalid:8096"
		jfKey     = "jf-secret-key"
		jfLibs    = `["lib-a","lib-b"]`
		bigIntID  = int64(9007199254740993)
		embySrvID = "emby-srv-1"
		jfSrvID   = "jf-srv-1"
	)
	oldJFServerKey := models.LegacyV74EmbyServerConfigIdentity(1, jfURL, jfKey)
	oldJFConfigKey := models.LegacyV74EmbyConfigIdentity(1, jfURL, jfKey, 1, 0, jfLibs, nil)
	oldEmbyServerKey := models.LegacyV74EmbyServerConfigIdentity(1, embyURL, embyKey)
	oldEmbyConfigKey := models.LegacyV74EmbyConfigIdentity(1, embyURL, embyKey, 1, 1, "[]", nil)

	jfItemJSON := `{"id":1,"item_id":"11111111222233334444555566667777","server_id":"jf-srv-1","type":"Episode","season_id":"jf-s1","series_id":"jf-series-1","generation":3}`
	jfInputJSON := fmt.Sprintf(`{"server_config_key":%q,"config_key":%q,"big_id":%d,"nested":{"server_config_key":%q,"config_key":%q}}`,
		oldJFServerKey, oldJFConfigKey, bigIntID, oldJFServerKey, oldJFConfigKey)
	jfPlanJSON := fmt.Sprintf(`{"input":{"server_config_key":%q,"config_key":%q,"big_id":%d},"targets":[{"key":"t1","server_config_key":%q}]}`,
		oldJFServerKey, oldJFConfigKey, bigIntID, oldJFServerKey)

	t1 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 3, 2, 12, 30, 0, 0, time.UTC)
	t3 := time.Date(2026, 3, 3, 15, 45, 0, 0, time.UTC)

	rows := map[string][]map[string]any{
		"backup_config": {{
			"id": int64(1), "backup_enabled": int64(1), "backup_cron": "0 4 * * *",
			"backup_path": "/legacy/ignored", "backup_retention": int64(14),
			"backup_max_count": int64(20), "backup_compress": int64(1),
		}},
		"backup_record": {{
			"id": int64(5), "status": "completed", "file_path": "/archived-other.zip",
			"backup_duration": int64(12), "is_compressed": int64(1),
		}},
		"users": {{
			"id": int64(1), "singleton_key": int64(1), "username": "v74-admin",
			"password": passwordHash, "two_factor_enabled": true,
			"two_factor_secret": totpSecret, "two_factor_pending_secret": "",
		}},
		"api_keys": {{
			"id": int64(1), "user_id": int64(1), "name": "ci-key",
			"key_hash": models.HashAPIKey("qms_v74_test"), "key_prefix": "qms_v74_",
			"is_active": false,
		}},
		"account": {{
			"id": int64(1), "name": "main-115", "source_type": "115", "app_id": "100197849",
			"app_id_name": "custom-115-app", "token": "tok-115", "refresh_token": "ref-115",
			"token_expiries_time": int64(1800000000), "user_id": "uid-115", "username": "u115",
			"token_failed_reason": "none",
		}},
		"fnos_proxy_config": {{
			"id": int64(1), "enabled": true, "fnos_url": "http://fnos.v74.invalid:8005",
			"path_mappings_json": `[{"fnos_root":"/fnos","local_root":"/local"}]`,
		}},
		"settings": {{
			"id":               int64(1),
			"download_threads": int64(5), "upload_threads": int64(3), "file_detail_threads": int64(4),
			"openlist_qps": int64(6), "openlist_retry": int64(2), "openlist_retry_delay": int64(30),
			"file_list_page_size": int64(500),
			"local_proxy":         int64(1), "strm_base_url": "https://strm.v74.invalid", "cron": "0 2 * * *",
			"min_video_size": int64(104857600), // 历史字节值，v75 恢复时必须原样保留为 104857600 字节
			"video_ext":      `["mkv","mp4"]`, "meta_ext": `["nfo"]`, "exclude_name": `["sample"]`,
			"exclude_name_regex": `["(?i)trailer"]`,
			"upload_meta":        int64(1), "download_meta": int64(1), "delete_dir": int64(0),
			"add_path": int64(2), "check_meta_mtime": int64(1),
			"multi_playback_enabled": int64(1), "strm_preload_enabled": int64(1),
			"use_telegram": int64(1), "telegram_bot_token": "legacy-tg", "telegram_chat_id": "99",
			"meo_w_name": "legacy-meow", "emby_url": "http://old-emby", "emby_api_key": "old-key",
			"http_proxy": "http://proxy.v74.invalid:7890",
		}},
		"syncs": {
			{
				"id": int64(1), "sync_path_id": int64(1), "status": int64(models.SyncStatusPartial),
				"total": int64(88), "finish_at": int64(1700001000), "new_strm": int64(10),
				"new_meta": int64(2), "new_upload": int64(3),
				"net_file_start_at": int64(100), "net_file_finish_at": int64(200),
				"local_file_start_at": int64(201), "local_file_finish_at": int64(250),
				"base_cid": "root-115", "fail_reason": "partial-warn",
				"ledger_status": nil, "ledger_finished_at": nil,
				"scan_result":          `{"succeeded_files":80,"failed_files":1,"skipped_files":7,"failures":[{"kind":"file","path":"/media/115/bad.mkv","file_id":"f-bad","reason":"write failed"}],"cleanup_status":"partial","cleanup_reason":"部分失败"}`,
				"net_file_duration_ms": int64(500), "local_file_duration_ms": nil,
				"generation_duration_ms": int64(120), "total_duration_ms": int64(620),
			},
			{
				"id": int64(2), "sync_path_id": int64(1), "status": int64(models.SyncStatusCompleted),
				"total": int64(10), "finish_at": int64(1700002000), "base_cid": "root-115",
				"ledger_status": nil, "ledger_finished_at": nil,
				"scan_result": `{"succeeded_files":10,"failed_files":0,"skipped_files":0,"failures":[],"cleanup_status":"completed","cleanup_reason":""}`,
			},
			{
				"id": int64(3), "sync_path_id": int64(1), "status": int64(models.SyncStatusCompleted),
				"total": int64(0), "finish_at": int64(1700003000), "base_cid": "root-115",
				"ledger_status": nil, "ledger_finished_at": nil, "scan_result": nil,
			},
		},
		"sync_paths": {
			{
				"id": int64(1), "account_id": int64(1), "source_type": "115", "base_cid": "root-115",
				"local_path": "/strm/115", "remote_path": "/media/115", "root_paths_str": `[{"file_id":"0","file_name":"根目录"},{"file_id":"root-115","file_name":"media/115"}]`,
				"enable_cron": true, "directory_upload_enabled": true, "local_proxy": int64(1),
				"cron": "0 3 * * *", "min_video_size": int64(50), "video_ext": `["mkv"]`,
				"meta_ext": `["nfo"]`, "exclude_name": `[]`, "exclude_name_regex": "",
				"upload_meta": int64(1), "download_meta": int64(1), "delete_dir": int64(1), "add_path": int64(1),
			},
			{
				"id": int64(2), "account_id": int64(1), "source_type": "baidupan", "base_cid": "root-bd",
				"local_path": "/strm/bd", "remote_path": "/media/bd", "enable_cron": false,
				"directory_upload_enabled": false, "min_video_size": int64(-1),
			},
		},
		"sync_files": {
			{
				"id": int64(1), "source_type": "115", "account_id": int64(1), "sync_path_id": int64(1),
				"file_id": "fid-115", "pick_code": "pc-115", "sha1": "sha1-115",
				"m_time": int64(1700001), "path": "/media/115/movies", "file_name": "a.mkv",
				"is_video": true, "uploaded": true,
			},
			{
				"id": int64(2), "source_type": "baidupan", "account_id": int64(1), "sync_path_id": int64(2),
				"file_id": "/media/bd/b.mkv", "pick_code": "bd-fsid-2", "sha1": "bd-md5-2",
				"m_time": int64(1700002), "path": "/media/bd", "file_name": "b.mkv",
			},
			{
				"id": int64(3), "source_type": "openlist", "account_id": int64(1), "sync_path_id": int64(1),
				"file_id": "/ol/c.mkv", "pick_code": "ignored-pick", "sha1": "ignored-sha1",
				"openlist_object_id": "ol-obj-3", "openlist_sha1": "ol-sha1-3", "openlist_md5": "ol-md5-3",
				"m_time": int64(1700003), "path": "/ol", "file_name": "c.mkv",
			},
			{
				"id": int64(4), "source_type": "local", "account_id": int64(0), "sync_path_id": int64(1),
				"file_id": "/local/d.mkv", "pick_code": "junk-pc", "sha1": "junk-sha1",
				"m_time": int64(1700004), "path": "/local", "file_name": "d.mkv",
			},
		},
		"sync_root_evidences": {{
			"id": int64(1), "sync_path_id": int64(1), "source_type": "115", "account_id": int64(1),
			"account_identity": "uid-115", "root_file_id": "root-115", "root_path": "/media/115",
			"ancestors_json": "[]", "observed_at": int64(1700000500),
		}},
		"sync_path_scrape_paths": {{
			"id": int64(1), "sync_path_id": int64(1), "scrape_path_id": int64(1),
		}},
		"sync_path_idempotency_records": {{
			"id": int64(1), "key_hash": "idem-key-1", "sync_path_id": int64(1), "status": "completed",
		}},
		"directory_upload_rules": {
			{"id": int64(1), "sync_path_id": int64(1), "account_id": int64(1), "enabled": true, "monitor_path": "/watch/movies", "remote_root_path": "/media/115", "ignore_patterns_str": `["*.tmp"]`},
			{"id": int64(2), "sync_path_id": int64(2), "account_id": int64(1), "enabled": true, "monitor_path": "/watch/tv", "remote_root_path": "/media/bd"},
			{"id": int64(3), "sync_path_id": int64(0), "account_id": int64(1), "enabled": true, "monitor_path": "/watch/standalone", "remote_root_path": "/standalone"},
		},
		"directory_upload_processed_files": {
			{"id": int64(1), "rule_id": int64(1), "upload_task_id": int64(100), "scope_hash": "sh1", "relative_path": "a.mkv", "source_fingerprint": "fp1"},
		},
		"db_download_tasks": {{
			"id": int64(1), "emby_item_id": "dl-item-1", "size": int64(4096),
			"start_time": int64(1001), "end_time": int64(1009), "error": "dl-err", "last_retry_time": int64(1005),
		}},
		"db_upload_tasks": {
			{
				"id": int64(100), "source": string(models.UploadSourceDirectoryMonitor), "sync_path_id": int64(1),
				"local_full_path": "/watch/movies/a.mkv", "remote_full_path": "/media/115/a.mkv",
				"remote_path_id": "parent-100", "error": "up-err", "start_time": int64(2001), "end_time": int64(2009), "last_retry_time": int64(2005),
			},
			{
				"id": int64(101), "source": string(models.UploadSourceDirectoryMonitor), "sync_path_id": int64(2),
				"local_full_path": "/watch/tv/ep1.mkv", "remote_full_path": "/media/bd/ep1.mkv",
			},
			{
				"id": int64(102), "source": string(models.UploadSourceStrm), "sync_path_id": int64(1),
				"local_full_path": "/strm/115/a.nfo", "remote_full_path": "/media/115/a.nfo",
			},
		},
		"upload_sessions": {{
			"id": int64(1), "upload_task_id": int64(100), "account_id": int64(1),
			"upload_id": "oss-up-1", "uploaded_parts": int64(2),
		}},
		"strm_generation_tasks": {{
			"id": int64(1), "upload_task_id": int64(100), "sync_path_id": int64(1),
			"refresh_emby": true, "remote_paths_str": `[{"file_id":"p1","name":"Movies"}]`,
			"refresh_targets_str": `["lib-1"]`, "last_retry_time": int64(3005),
			"status": string(models.StrmGenerationStatusPending), "request_hash": "req-hash-1",
		}},
		"scrape_settings": {{
			"id": int64(1), "enable_ai": string(models.AiActionEnforce), "ai_timeout": int64(90),
		}},
		"scrape_paths": {{
			"id": int64(1), "deleted_keyword": `["1080p"]`, "video_ext": `["mkv"]`,
			"min_video_file_size": int64(1024), "enable_category": true, "enable_ai": string(models.AiActionAssist),
			"enable_fanart_tv": true, "enable_cron": false, "cron_enabled": int64(1),
			"last_cron_run": "2026-05-01T10:20:30Z", "next_cron_run": "2026-05-02T03:00:00Z",
		}},
		"movie_categories":       {{"id": int64(1), "name": "华语", "genre_ids": "[18]", "language": `["zh"]`}},
		"tv_show_categories":     {{"id": int64(1), "name": "日剧", "genre_ids": "[16]", "countries": `["JP"]`}},
		"scrape_path_categories": {{"id": int64(1), "scrape_path_id": int64(1), "category_id": int64(1), "file_id": "cat-dir-1"}},
		"scrape_media_files": {{
			"id": int64(1), "scrape_path_id": int64(1), "subtitle_file_json": `[{"file_name":"a.srt"}]`,
			"enable_category": true, "video_filename": "film.mkv", "failed_reason": "none",
			"scan_time": int64(11), "scrape_time": int64(12), "rename_time": int64(13),
			"re_scrape_time": int64(14), "is_re_scrape": true, "tv_is_rename": true, "season_is_rename": true,
		}},
		"media": {{
			"id": int64(1), "runtime": int64(135), "original_country_json": `["CN"]`, "num": "ABC-123",
			"video_open_list_sign": "ol-sign-m", "subtitle_file_json": `[{"file_name":"m.srt"}]`,
		}},
		"media_seasons": {{
			"id": int64(1), "scrape_path_id": int64(1), "media_id": int64(1),
			"season_number": int64(1), "season_name": "Season 1",
		}},
		"media_episodes": {{
			"id": int64(1), "video_open_list_sign": "ol-sign-e", "subtitle_file_json": `[{"file_name":"e.srt"}]`,
		}},
		"scrape_strm_paths": {{"id": int64(1), "scrape_path_id": int64(1), "strm_path_id": int64(1)}},
		"request_stats":     {{"id": int64(1), "request_time": int64(1700009999), "duration": int64(345), "method": "GET"}},
		"emby_config": {{
			"id": int64(1), "enabled": true, "emby_url": embyURL, "emby_api_key": embyKey,
			"enable_delete_netdisk": int64(1), "enable_refresh_library": int64(1),
			"enable_media_notification": int64(1), "enable_extract_media_info": int64(0),
			"enable_auth": int64(1), "sync_enabled": int64(1), "sync_all_libraries": int64(1),
			"enable_daily_first_full_sync": int64(1), "enable_playback_overview": int64(1),
			"enable_playback_progress": int64(1), "last_sync_time": int64(1700010000),
			"selected_libraries": "[]", "path_mappings_json": "[]", "sync_cron": "0 * * * *", "sync_mode": "idle",
		}},
		"jellyfin_config": {{
			"id": int64(1), "enabled": true, "jellyfin_url": jfURL, "jellyfin_api_key": jfKey,
			"enable_delete_netdisk": int64(1), "enable_refresh_library": int64(0),
			"enable_media_notification": int64(1), "enable_extract_media_info": int64(1),
			"enable_auth": int64(1), "sync_enabled": int64(1), "sync_all_libraries": int64(0),
			"enable_daily_first_full_sync": int64(0), "enable_playback_overview": int64(0),
			"enable_playback_progress": int64(1), "last_sync_time": int64(1700020000),
			"selected_libraries": jfLibs, "path_mappings_json": "[]", "sync_cron": "*/30 * * * *", "sync_mode": "idle",
		}},
		"emby_media_items": {{
			"id": int64(1), "media_server_type": "jellyfin", "item_id": "11111111222233334444555566667777", "server_id": jfSrvID,
			"date_created_time": int64(5001), "date_modified_time": int64(5002),
		}},
		"emby_media_sync_files": {{
			"id": int64(1), "media_server_type": "jellyfin", "emby_item_id": "11111111222233334444555566667777", "sync_file_id": int64(1),
		}},
		"emby_libraries": {{
			"id": int64(1), "media_server_type": "jellyfin", "name": "TV", "library_id": "lib-a", "sync_path_id": int64(1),
		}},
		"emby_library_sync_paths": {{
			"id": int64(1), "media_server_type": "jellyfin", "library_id": "lib-a", "sync_path_id": int64(1), "library_name": "TV",
		}},
		"emby_library_refresh_tasks": {{
			"id": int64(1), "media_server_type": "jellyfin", "server_id": jfSrvID, "task_key": "k-1",
			"library_id": "lib-a", "library_name": "TV", "sync_path_ids_str": "[1]", "item_ids_str": `["11111111222233334444555566667777"]`,
		}},
		"emby_index_states": {
			{"id": int64(1), "media_server_type": "emby", "server_id": embySrvID, "config_key": oldEmbyConfigKey, "server_config_key": oldEmbyServerKey, "revision": int64(2)},
			{"id": int64(2), "media_server_type": "jellyfin", "server_id": jfSrvID, "config_key": oldJFConfigKey, "server_config_key": oldJFServerKey, "revision": int64(9)},
		},
		"emby_item_evidences": {{
			"id": int64(77), "media_server_type": "jellyfin", "server_id": jfSrvID,
			"config_key": oldJFConfigKey, "server_config_key": oldJFServerKey,
			"item_id": "11111111222233334444555566667777", "generation": int64(3), "identity_key": "ident-1", "evidence_key": "ev-1",
			"item_json": jfItemJSON, "sources_json": "[]", "files_json": "[]", "sidecars_json": "[]",
		}},
		"emby_item_states": {{
			"id": int64(1), "media_server_type": "jellyfin", "server_id": jfSrvID, "item_id": "11111111222233334444555566667777",
			"generation": int64(3), "snapshot_id": int64(77), "identity_key": "ident-1", "deleted": false, "revision": int64(9),
		}},
		"emby_webhook_records": {{
			"id": int64(31), "media_server_type": "jellyfin", "event": "library.deleted",
			"server_id": jfSrvID, "server_config_key": oldJFServerKey,
			"item_id": "11111111222233334444555566667777", "item_type": "Episode", "authorized": true,
			"input_json": jfInputJSON, "plan_json": jfPlanJSON,
			"observation_json": `[{"evidence_id":77,"expected_state_revision":9}]`,
			"status":           "done", "observed_at": int64(1700020001),
		}},
		"emby_webhook_targets": {{
			"id": int64(41), "record_id": int64(31), "target_key": "tk-1",
			"server_id": jfSrvID, "server_config_key": oldJFServerKey,
			"target_json": "{}", "outcome": "deleted",
		}},
		"notification_channels": {{
			"id": int64(1), "channel_type": "serverchan", "channel_name": "SC", "is_enabled": true,
			"created_at": t1.Format(time.RFC3339Nano), "updated_at": t2.Format(time.RFC3339Nano),
		}},
		"telegram_channel_configs": {{
			"id": int64(1), "channel_id": int64(2), "bot_token": "tg-tok", "chat_id": "123",
			"created_at": t1.Format(time.RFC3339Nano), "updated_at": t2.Format(time.RFC3339Nano),
		}},
		"meo_w_channel_configs": {{
			"id": int64(1), "channel_id": int64(3), "nickname": "cat",
			"created_at": t1.Format(time.RFC3339Nano), "updated_at": t2.Format(time.RFC3339Nano),
		}},
		"bark_channel_configs": {{
			"id": int64(1), "channel_id": int64(4), "device_key": "bark-key",
			"created_at": t1.Format(time.RFC3339Nano), "updated_at": t2.Format(time.RFC3339Nano),
		}},
		"server_chan_channel_configs": {{
			"id": int64(1), "channel_id": int64(1), "sckey": "SCT-SECRET-123", "endpoint": "https://sc.ftqq.com",
			"created_at": t1.Format(time.RFC3339Nano), "updated_at": t2.Format(time.RFC3339Nano),
		}},
		"custom_webhook_channel_configs": {{
			"id": int64(1), "channel_id": int64(5), "endpoint": "https://hook.invalid", "method": "POST",
			"created_at": t1.Format(time.RFC3339Nano), "updated_at": t2.Format(time.RFC3339Nano),
		}},
		"notification_rules": {
			// 三条重复规则：(channel_id=1, event_type=sync_finish)，t3 + id=12 胜出（tie-break 最大 id）。
			{"id": int64(10), "channel_id": int64(1), "event_type": "sync_finish", "is_enabled": false, "created_at": t1.Format(time.RFC3339Nano), "updated_at": t2.Format(time.RFC3339Nano)},
			{"id": int64(11), "channel_id": int64(1), "event_type": "sync_finish", "is_enabled": false, "created_at": t1.Format(time.RFC3339Nano), "updated_at": t3.Format(time.RFC3339Nano)},
			{"id": int64(12), "channel_id": int64(1), "event_type": "sync_finish", "is_enabled": true, "created_at": t1.Format(time.RFC3339Nano), "updated_at": t3.Format(time.RFC3339Nano)},
		},
	}

	dir, manifest := writeHistoricalV74LogicalDir(t, conn, 74, rows)
	if len(manifest.Tables) != 50 {
		t.Fatalf("v74 full logical manifest table count = %d, want 50", len(manifest.Tables))
	}
	archive := filepath.Join(t.TempDir(), "v74-full.zip")
	if err := helpers.ZipDir(dir, archive); err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err != nil {
		t.Fatalf("v74 full logical archive restore failed: %v", err)
	}

	// 1. 验证本机 backup_records 完好保留，残留旧表名均被清理。
	var histories []models.BackupRecord
	if err := conn.Order("id").Find(&histories).Error; err != nil || len(histories) != 1 || histories[0].ID != localHistory.ID || histories[0].CreatedReason != localHistory.CreatedReason {
		t.Fatalf("local backup_records was altered: %+v err=%v", histories, err)
	}
	for _, legacyTable := range []string{"account", "emby_config", "jellyfin_config", "emby_media_items", "backup_record"} {
		if conn.Migrator().HasTable(legacyTable) {
			t.Fatalf("lingering pre-v75 table %s was not dropped", legacyTable)
		}
	}

	// 2. 验证 migrator 已推进到 75。
	var migrator models.Migrator
	if err := conn.First(&migrator).Error; err != nil || migrator.SchemaVersion != models.MaxVersionCode {
		t.Fatalf("migrator = %+v err=%v", migrator, err)
	}

	// 3. 验证 media_server_configs 合并与 Gate A Lock B2 六表 + JSON 键重写（保留 64 位整数精度）。
	var embyCfg, jfCfg models.MediaServerConfig
	if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
		t.Fatal(err)
	}
	if embyCfg.ID != 1 || jfCfg.ID != 2 || jfCfg.ServerURL != jfURL || jfCfg.APIKey != jfKey ||
		!jfCfg.Enabled || !jfCfg.SyncEnabled || jfCfg.SyncAllLibraries || !jfCfg.DeleteNetdiskEnabled ||
		jfCfg.ProxyOptionsJSON != "{}" || jfCfg.CustomAssetsJSON != "[]" {
		t.Fatalf("merged media_server_configs mismatch: emby=%+v jf=%+v", embyCfg, jfCfg)
	}
	wantJFServerKey := models.EmbyServerConfigIdentity(&jfCfg)
	wantJFConfigKey := models.EmbyConfigIdentity(&jfCfg)
	if wantJFServerKey == oldJFServerKey || wantJFConfigKey == oldJFConfigKey {
		t.Fatal("expected Jellyfin identity keys to change after id 1 -> 2")
	}

	var idxState models.EmbyIndexState
	if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&idxState).Error; err != nil {
		t.Fatal(err)
	}
	if idxState.ServerConfigKey != wantJFServerKey || idxState.ConfigKey != wantJFConfigKey {
		t.Fatalf("media_server_index_states keys not rewritten: %+v", idxState)
	}
	var embyIdxState models.EmbyIndexState
	if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyIdxState).Error; err != nil {
		t.Fatal(err)
	}
	if embyIdxState.ServerConfigKey != oldEmbyServerKey || embyIdxState.ConfigKey != oldEmbyConfigKey {
		t.Fatalf("Emby index state keys should remain unchanged: %+v", embyIdxState)
	}

	var evidence models.EmbyItemEvidence
	if err := conn.First(&evidence, 77).Error; err != nil {
		t.Fatal(err)
	}
	if evidence.ServerConfigKey != wantJFServerKey || evidence.ConfigKey != wantJFConfigKey {
		t.Fatalf("media_server_item_evidences keys not rewritten: %+v", evidence)
	}

	var whRec models.EmbyWebhookRecord
	if err := conn.First(&whRec, 31).Error; err != nil {
		t.Fatal(err)
	}
	if whRec.ServerConfigKey != wantJFServerKey {
		t.Fatalf("media_server_webhook_records.server_config_key not rewritten: %s", whRec.ServerConfigKey)
	}
	if !strings.Contains(whRec.InputJSON, wantJFServerKey) || !strings.Contains(whRec.InputJSON, wantJFConfigKey) ||
		strings.Contains(whRec.InputJSON, oldJFServerKey) || !strings.Contains(whRec.InputJSON, fmt.Sprint(bigIntID)) {
		t.Fatalf("input_json rewrite failed or corrupted 64-bit int: %s", whRec.InputJSON)
	}
	if !strings.Contains(whRec.PlanJSON, wantJFServerKey) || !strings.Contains(whRec.PlanJSON, wantJFConfigKey) ||
		strings.Contains(whRec.PlanJSON, oldJFServerKey) || !strings.Contains(whRec.PlanJSON, fmt.Sprint(bigIntID)) {
		t.Fatalf("plan_json rewrite failed or corrupted 64-bit int: %s", whRec.PlanJSON)
	}

	var whTarget models.EmbyWebhookTarget
	if err := conn.First(&whTarget, 41).Error; err != nil {
		t.Fatal(err)
	}
	if whTarget.RecordID != 31 || whTarget.ServerConfigKey != wantJFServerKey {
		t.Fatalf("media_server_webhook_targets mismatch: %+v", whTarget)
	}

	var observed []models.EmbyObservedEvidenceIndex
	if err := conn.Find(&observed).Error; err != nil || len(observed) != 1 || observed[0].ServerConfigKey != wantJFServerKey {
		t.Fatalf("rebuilt media_server_observed_evidence_indices mismatch: %+v err=%v", observed, err)
	}
	var memberships []models.EmbyItemMembership
	if err := conn.Find(&memberships).Error; err != nil || len(memberships) != 1 || memberships[0].ServerConfigKey != wantJFServerKey || memberships[0].SnapshotID != 77 {
		t.Fatalf("rebuilt media_server_item_memberships mismatch: %+v err=%v", memberships, err)
	}

	// 4. 验证 Gate A Lock B3 sync_files 四来源去过载。
	var syncFiles []models.SyncFile
	if err := conn.Order("id").Find(&syncFiles).Error; err != nil || len(syncFiles) != 4 {
		t.Fatalf("sync_files count=%d err=%v", len(syncFiles), err)
	}
	if syncFiles[0].RemoteObjectId != "fid-115" || syncFiles[0].V115PickCode != "pc-115" || syncFiles[0].ContentSHA1 != "sha1-115" || syncFiles[0].ContentMD5 != "" || syncFiles[0].RemoteDirPath != "/media/115/movies" || syncFiles[0].ModifiedAt != 1700001000 || !syncFiles[0].IsVideo || !syncFiles[0].Uploaded || syncFiles[0].Processed {
		t.Fatalf("115 sync_file mismatch: %+v", syncFiles[0])
	}
	if syncFiles[1].RemoteObjectId != "bd-fsid-2" || syncFiles[1].V115PickCode != "" || syncFiles[1].ContentSHA1 != "" || syncFiles[1].ContentMD5 != "bd-md5-2" {
		t.Fatalf("baidupan sync_file mismatch: %+v", syncFiles[1])
	}
	if syncFiles[2].RemoteObjectId != "ol-obj-3" || syncFiles[2].V115PickCode != "" || syncFiles[2].ContentSHA1 != "ol-sha1-3" || syncFiles[2].ContentMD5 != "ol-md5-3" {
		t.Fatalf("openlist sync_file mismatch: %+v", syncFiles[2])
	}
	if syncFiles[3].RemoteObjectId != "" || syncFiles[3].V115PickCode != "" || syncFiles[3].ContentSHA1 != "" || syncFiles[3].ContentMD5 != "" {
		t.Fatalf("local sync_file mismatch: %+v", syncFiles[3])
	}

	// 5. 验证 settings 重命名、104857600 字节保留及全部 v75 默认值回填。
	var settings models.Settings
	if err := conn.First(&settings, 1).Error; err != nil {
		t.Fatal(err)
	}
	wantDefaults := models.DefaultV75Settings()
	if settings.DownloadThreads != 5 || settings.FileDetailThreads != 4 || settings.OpenlistRetryDelaySeconds != 30 || settings.HttpProxy != "http://proxy.v74.invalid:7890" ||
		settings.MinVideoSizeBytes != 104857600 || settings.BaiduPanApiQPS != 3 ||
		settings.LogLevel != "info" || settings.LogMaxSizeBytes != 10*1024*1024 || settings.LogMaxBackups != 15 || settings.LogMaxAgeDays != 7 ||
		settings.TrustedProxiesJSON != wantDefaults.TrustedProxiesJSON || settings.GithubMirrorURL != "" ||
		settings.AutoCheckUpdate != wantDefaults.AutoCheckUpdate || settings.AutoUpdate != wantDefaults.AutoUpdate ||
		settings.UpdateCheckCron != wantDefaults.UpdateCheckCron {
		t.Fatalf("settings v74 -> v75 conversion mismatch: %+v", settings)
	}

	// 6. 验证 directory_upload_rules 解耦、禁用继承、sync_path_id=0->NULL 及任务 rule_id 回填。
	var rules []models.DirectoryUploadRule
	if err := conn.Order("id").Find(&rules).Error; err != nil || len(rules) != 3 {
		t.Fatalf("directory_upload_rules count=%d err=%v", len(rules), err)
	}
	if !rules[0].Enabled || rules[0].Name != "movies" || rules[0].SourceType != models.SourceType115 || rules[0].SyncPathId == nil || *rules[0].SyncPathId != 1 || !rules[0].StrmEnabled || !rules[0].RefreshMediaServers || rules[0].StrmUrlPathMode != -1 || rules[0].MinVideoSizeBytes != nil {
		t.Fatalf("rule 1 mismatch: %+v", rules[0])
	}
	if rules[1].Enabled || rules[1].Name != "tv" || rules[1].SourceType != models.SourceTypeBaiduPan {
		t.Fatalf("rule 2 should inherit disabled from sync_path: %+v", rules[1])
	}
	if !rules[2].Enabled || rules[2].Name != "standalone" || rules[2].SyncPathId != nil || rules[2].SourceType != models.SourceType115 {
		t.Fatalf("rule 3 sync_path_id=0 must become NULL: %+v", rules[2])
	}
	var rawRule3SyncPath sql.NullInt64
	if err := conn.Raw("SELECT sync_path_id FROM directory_upload_rules WHERE id = ?", 3).Row().Scan(&rawRule3SyncPath); err != nil || rawRule3SyncPath.Valid {
		t.Fatalf("rule 3 sync_path_id SQL value must be NULL: %+v err=%v", rawRule3SyncPath, err)
	}
	var upTasks []models.DbUploadTask
	if err := conn.Order("id").Find(&upTasks).Error; err != nil || len(upTasks) != 3 {
		t.Fatalf("upload_tasks count=%d err=%v", len(upTasks), err)
	}
	if upTasks[0].DirectoryUploadRuleId == nil || *upTasks[0].DirectoryUploadRuleId != 1 || upTasks[0].RemotePathId != "parent-100" || upTasks[0].RemoteTaskId != "" || upTasks[0].Error != "up-err" || upTasks[0].StartTime != 2001000 || upTasks[0].EndTime != 2009000 || upTasks[0].LastRetryTime != 2005000 {
		t.Fatalf("upload task 100 mismatch: %+v", upTasks[0])
	}
	if upTasks[1].DirectoryUploadRuleId == nil || *upTasks[1].DirectoryUploadRuleId != 2 {
		t.Fatalf("upload task 101 mismatch: %+v", upTasks[1])
	}
	if upTasks[2].DirectoryUploadRuleId != nil {
		t.Fatalf("strm_sync upload task must not receive rule id: %+v", upTasks[2])
	}
	var strmTask models.StrmGenerationTask
	if err := conn.First(&strmTask, 1).Error; err != nil {
		t.Fatal(err)
	}
	if strmTask.DirectoryUploadRuleId == nil || *strmTask.DirectoryUploadRuleId != 1 || !strmTask.RefreshEmby || strmTask.LastRetryTime != 3005000 {
		t.Fatalf("strm_generation_task mismatch: %+v", strmTask)
	}

	// 7. 验证全部 7 张 notification_* 时间戳转 int64 毫秒、sckey -> sc_key、notification_rules 去重。
	var notifChannel models.NotificationChannel
	if err := conn.First(&notifChannel, 1).Error; err != nil || !notifChannel.IsEnabled || notifChannel.CreatedAt != t1.UnixMilli() || notifChannel.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("notification_channels mismatch: %+v err=%v", notifChannel, err)
	}
	var tgCfg models.TelegramChannelConfig
	if err := conn.First(&tgCfg, 1).Error; err != nil || tgCfg.CreatedAt != t1.UnixMilli() || tgCfg.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("telegram_channel_configs mismatch: %+v err=%v", tgCfg, err)
	}
	var meowCfg models.MeoWChannelConfig
	if err := conn.First(&meowCfg, 1).Error; err != nil || meowCfg.CreatedAt != t1.UnixMilli() || meowCfg.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("meo_w_channel_configs mismatch: %+v err=%v", meowCfg, err)
	}
	var barkCfg models.BarkChannelConfig
	if err := conn.First(&barkCfg, 1).Error; err != nil || barkCfg.CreatedAt != t1.UnixMilli() || barkCfg.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("bark_channel_configs mismatch: %+v err=%v", barkCfg, err)
	}
	var sc models.ServerChanChannelConfig
	if err := conn.First(&sc, 1).Error; err != nil || sc.SCKEY != "SCT-SECRET-123" || sc.CreatedAt != t1.UnixMilli() || sc.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("server_chan_channel_configs mismatch: %+v err=%v", sc, err)
	}
	var customHook models.CustomWebhookChannelConfig
	if err := conn.First(&customHook, 1).Error; err != nil || customHook.CreatedAt != t1.UnixMilli() || customHook.UpdatedAt != t2.UnixMilli() {
		t.Fatalf("custom_webhook_channel_configs mismatch: %+v err=%v", customHook, err)
	}
	var notifRules []models.NotificationRule
	if err := conn.Order("id").Find(&notifRules).Error; err != nil || len(notifRules) != 1 || notifRules[0].ID != 12 || !notifRules[0].IsEnabled || notifRules[0].CreatedAt != t1.UnixMilli() || notifRules[0].UpdatedAt != t3.UnixMilli() {
		t.Fatalf("notification_rules dedup mismatch: %+v err=%v", notifRules, err)
	}

	// 8. 验证 scrape_settings / scrape_paths / sync_paths / request_stats / media / accounts / api_keys / users / backup_configs / libraries / refresh_tasks。
	var scrapeCfg models.ScrapeSettings
	if err := conn.First(&scrapeCfg, 1).Error; err != nil || scrapeCfg.EnableAi != models.AiActionEnforce || scrapeCfg.AiTimeoutSeconds != 90 || scrapeCfg.AIProtocol != "openai_chat" || scrapeCfg.AIEnableProxy {
		t.Fatalf("scrape_settings mismatch: %+v err=%v", scrapeCfg, err)
	}
	var scrapePath models.ScrapePath
	if err := conn.First(&scrapePath, 1).Error; err != nil || scrapePath.EnableCron || scrapePath.MinVideoSizeBytes != 1024*1024*1024 || scrapePath.LastCronRunAt != time.Date(2026, 5, 1, 10, 20, 30, 0, time.UTC).UnixMilli() {
		t.Fatalf("scrape_paths mismatch: enable_cron=%v min_bytes=%d last_cron_run_at=%d next_cron_run_at=%d err=%v", scrapePath.EnableCron, scrapePath.MinVideoSizeBytes, scrapePath.LastCronRunAt, scrapePath.NextCronRunAt, err)
	}
	if !conn.Migrator().HasColumn(&models.ScrapePath{}, "min_video_size_bytes") || conn.Migrator().HasColumn(&models.ScrapePath{}, "min_video_size_mb") {
		t.Fatal("scrape_paths 恢复后应使用 min_video_size_bytes 列名")
	}
	var sp1, sp2 models.SyncPath
	if err := conn.First(&sp1, 1).Error; err != nil || sp1.MinVideoSizeBytes != 50*1024*1024 {
		t.Fatalf("sync_paths 1 min_video_size_bytes mismatch: %+v err=%v", sp1, err)
	}
	if err := conn.First(&sp2, 2).Error; err != nil || sp2.MinVideoSizeBytes != -1 {
		t.Fatalf("sync_paths 2 min_video_size_bytes mismatch: %+v err=%v", sp2, err)
	}
	if conn.Migrator().HasColumn(&models.Sync{}, "scan_result") {
		t.Fatal("syncs 恢复后不应残留旧列 scan_result")
	}
	var sync1, sync2, sync3 models.Sync
	if err := conn.First(&sync1, 1).Error; err != nil ||
		sync1.ScanSummary == nil || sync1.ScanSummary.SucceededFiles != 80 || sync1.ScanSummary.FailedFiles != 1 ||
		sync1.ScanSummary.SkippedFiles != 7 || sync1.ScanSummary.CleanupStatus != "partial" ||
		len(sync1.ScanFailureSlice()) != 1 || sync1.ScanFailureSlice()[0].Path != "/media/115/bad.mkv" {
		t.Fatalf("syncs #1 拆列恢复异常：%+v err=%v", sync1, err)
	}
	if err := conn.First(&sync2, 2).Error; err != nil ||
		sync2.ScanSummary == nil || sync2.ScanSummary.SucceededFiles != 10 || sync2.ScanSummary.FailedFiles != 0 ||
		sync2.ScanFailures != nil {
		t.Fatalf("syncs #2 零失败拆列恢复异常：%+v err=%v", sync2, err)
	}
	var rawSync2Failures sql.NullString
	if err := conn.Raw("SELECT scan_failures_json FROM syncs WHERE id = 2").Row().Scan(&rawSync2Failures); err != nil || rawSync2Failures.Valid {
		t.Fatalf("syncs #2 零失败记录 scan_failures_json 应为 SQL NULL：%+v err=%v", rawSync2Failures, err)
	}
	if err := conn.First(&sync3, 3).Error; err != nil || sync3.ScanSummary != nil || sync3.ScanFailures != nil {
		t.Fatalf("syncs #3 NULL 记录恢复异常：%+v err=%v", sync3, err)
	}
	var rawSync3Summary, rawSync3Failures sql.NullString
	if err := conn.Raw("SELECT scan_summary_json, scan_failures_json FROM syncs WHERE id = 3").Row().Scan(&rawSync3Summary, &rawSync3Failures); err != nil || rawSync3Summary.Valid || rawSync3Failures.Valid {
		t.Fatalf("syncs #3 两列均应保持 SQL NULL：summary=%+v failures=%+v err=%v", rawSync3Summary, rawSync3Failures, err)
	}
	var reqStat models.RequestStat
	if err := conn.First(&reqStat, 1).Error; err != nil || reqStat.RequestTime != 1700009999000 || reqStat.Duration != 345 {
		t.Fatalf("request_stats mismatch: %+v err=%v", reqStat, err)
	}
	var mediaRow models.Media
	if err := conn.First(&mediaRow, 1).Error; err != nil || mediaRow.RuntimeMinutes != 135 {
		t.Fatalf("media.runtime_minutes mismatch: %+v err=%v", mediaRow, err)
	}
	var acc models.Account
	if err := conn.First(&acc, 1).Error; err != nil || acc.AppIdName != "custom-115-app" || acc.Token != "tok-115" || acc.UserId != "uid-115" {
		t.Fatalf("accounts mismatch: %+v err=%v", acc, err)
	}
	var apiKey models.ApiKey
	if err := conn.First(&apiKey, 1).Error; err != nil || apiKey.IsActive {
		t.Fatalf("api_keys mismatch: %+v err=%v", apiKey, err)
	}
	var lib models.EmbyLibrary
	if err := conn.First(&lib, 1).Error; err != nil || lib.LocationsJSON != "[]" {
		t.Fatalf("media_server_libraries mismatch: %+v err=%v", lib, err)
	}
	var backupCfg models.BackupConfig
	if err := conn.First(&backupCfg, 1).Error; err != nil || backupCfg.BackupEnabled != 1 || backupCfg.BackupRetention != 14 || backupCfg.BackupMaxCount != 20 {
		t.Fatalf("backup_configs mismatch: %+v err=%v", backupCfg, err)
	}

	// 9. 验证全部 54 张 v75 表存在、全部逻辑备份表的持久化列完整对齐 v75 模型（防漏配 targetV75ModelForV74Table）、
	// 瞬态表已清空，以及其余业务表完整恢复。
	for _, model := range registered {
		if !conn.Migrator().HasTable(model) {
			t.Fatalf("restored v75 schema missing table for %T", model)
		}
	}
	v75LogicalTables, _, err := logicalTables(conn)
	if err != nil {
		t.Fatalf("build logicalTables after v74->v75 restore failed: %v", err)
	}
	for _, table := range v75LogicalTables {
		if err := validateLogicalSourceColumns(conn, table); err != nil {
			t.Fatalf("restored v75 table %s failed logical column validation: %v", table.Name, err)
		}
	}
	var dp models.DirectoryUploadProcessedFile
	if err := conn.First(&dp, 1).Error; err != nil || !conn.Migrator().HasColumn(&models.DirectoryUploadProcessedFile{}, "replaced_remote_file_id") || dp.ReplacedRemoteFileId != "" {
		t.Fatalf("directory_upload_processed_files mismatch after v74 restore: %+v err=%v", dp, err)
	}
	var userSessionsCount, dirOpsCount int64
	if err := conn.Model(&models.UserSession{}).Count(&userSessionsCount).Error; err != nil || userSessionsCount != 0 {
		t.Fatalf("user_sessions must be cleared on restore: count=%d err=%v", userSessionsCount, err)
	}
	if err := conn.Model(&models.DirectoryOperation{}).Count(&dirOpsCount).Error; err != nil || dirOpsCount != 0 {
		t.Fatalf("directory_operations must be cleared on restore: count=%d err=%v", dirOpsCount, err)
	}
	var rootEv models.SyncRootEvidence
	if err := conn.First(&rootEv, 1).Error; err != nil || rootEv.RootFileID != "root-115" {
		t.Fatalf("sync_root_evidences mismatch: %+v err=%v", rootEv, err)
	}
	var spScrape models.SyncPathScrapePath
	if err := conn.First(&spScrape, 1).Error; err != nil || spScrape.SyncPathId != 1 || spScrape.ScrapePathId != 1 {
		t.Fatalf("sync_path_scrape_paths mismatch: %+v err=%v", spScrape, err)
	}
	var idem models.SyncPathIdempotencyRecord
	if err := conn.First(&idem, 1).Error; err != nil || idem.KeyHash != "idem-key-1" {
		t.Fatalf("sync_path_idempotency_records mismatch: %+v err=%v", idem, err)
	}
	var season models.MediaSeason
	if err := conn.First(&season, 1).Error; err != nil || season.SeasonName != "Season 1" {
		t.Fatalf("media_seasons mismatch: %+v err=%v", season, err)
	}
	var upSess models.UploadSession
	if err := conn.First(&upSess, 1).Error; err != nil || upSess.UploadId != "oss-up-1" {
		t.Fatalf("upload_sessions mismatch: %+v err=%v", upSess, err)
	}

	// 10. 验证 RepairSequencesTx 修复自增序列后，后续插入不触发主键冲突且从 MAX(id)+1 递增。
	nextAccount := models.Account{Name: "seq-acc", SourceType: models.SourceType115, UserId: "seq-uid"}
	if err := conn.Create(&nextAccount).Error; err != nil || nextAccount.ID != 2 {
		t.Fatalf("accounts sequence not repaired: %+v err=%v", nextAccount, err)
	}
	nextSyncFile := models.SyncFile{SourceType: models.SourceType115, SyncPathId: 1, FileId: "fid-seq-next", RemoteDirPath: "/seq", FileName: "seq.mkv"}
	if err := conn.Create(&nextSyncFile).Error; err != nil || nextSyncFile.ID != 5 {
		t.Fatalf("sync_files sequence not repaired: %+v err=%v", nextSyncFile, err)
	}
	nextRule := models.DirectoryUploadRule{Name: "seq-next", SourceType: models.SourceType115, MonitorPath: "/watch/seq", RemoteRootPath: "/seq"}
	if err := conn.Create(&nextRule).Error; err != nil || nextRule.ID != 4 {
		t.Fatalf("directory_upload_rules sequence not repaired: %+v err=%v", nextRule, err)
	}
	nextEvidence := models.EmbyItemEvidence{MediaServerType: models.MediaServerEmby, ServerID: embySrvID, ItemID: "seq-item", Generation: 1, EvidenceKey: "ev-seq"}
	if err := conn.Create(&nextEvidence).Error; err != nil || nextEvidence.ID != 78 {
		t.Fatalf("media_server_item_evidences sequence not repaired: %+v err=%v", nextEvidence, err)
	}
	nextNotifRule := models.NotificationRule{ChannelID: 1, EventType: "backup_finish", IsEnabled: true}
	if err := conn.Create(&nextNotifRule).Error; err != nil || nextNotifRule.ID != 13 {
		t.Fatalf("notification_rules sequence not repaired: %+v err=%v", nextNotifRule, err)
	}
}

func TestRestoreLegacyV1UnmanifestedV74ArchiveToV75(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{
		&models.Migrator{}, &models.BackupRecord{}, &models.Account{}, &models.Settings{},
		&models.SyncFile{}, &models.MediaServerConfig{}, &models.EmbyIndexState{},
		&models.ServerChanChannelConfig{}, &models.NotificationRule{},
	}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	keepHistory := models.BackupRecord{BaseModel: models.BaseModel{ID: 777}, Status: models.BackupStatusCompleted, CreatedReason: "local-v1-keep"}
	if err := conn.Create(&keepHistory).Error; err != nil {
		t.Fatal(err)
	}

	oldJFKey := models.LegacyV74EmbyServerConfigIdentity(1, "http://jf.legacy.invalid", "jf-k")
	t1 := time.Date(2026, 4, 1, 8, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	t2 := time.Date(2026, 4, 2, 8, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)

	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json":                `{"id":1,"version_code":74}` + "\n",
		"BackupRecord.json":            `{"id":1,"status":"completed","is_compressed":1}` + "\n",
		"Account.json":                 `{"id":1,"name":"legacy-acc","source_type":"115","token":"tok-1","user_id":"u1","app_id_name":"my-app"}` + "\n",
		"Settings.json":                `{"id":1,"download_threads":4,"min_video_size":104857600,"http_proxy":"http://p:1"}` + "\n",
		"SyncFile.json":                `{"id":1,"source_type":"baidupan","file_id":"/bd/a.mkv","pick_code":"fsid-9","sha1":"md5-9","mtime":1700000,"path":"/bd"}` + "\n",
		"EmbyConfig.json":              `{"id":1,"enabled":true,"emby_url":"http://emby.legacy.invalid","emby_api_key":"e-k","sync_enabled":1}` + "\n",
		"JellyfinConfig.json":          `{"id":1,"enabled":true,"jellyfin_url":"http://jf.legacy.invalid","jellyfin_api_key":"jf-k","sync_enabled":1}` + "\n",
		"EmbyIndexState.json":          fmt.Sprintf(`{"id":1,"media_server_type":"jellyfin","server_id":"s1","server_config_key":%q,"revision":3}`+"\n", oldJFKey),
		"ServerChanChannelConfig.json": fmt.Sprintf(`{"id":1,"channel_id":1,"sc_key":"SCT-V1","CreatedAt":%q,"UpdatedAt":%q}`+"\n", t1, t2),
		"NotificationRule.json": fmt.Sprintf(`{"id":1,"channel_id":1,"event_type":"sync_finish","is_enabled":false,"CreatedAt":%q,"UpdatedAt":%q}`+"\n", t1, t1) +
			fmt.Sprintf(`{"id":2,"channel_id":1,"event_type":"sync_finish","is_enabled":true,"CreatedAt":%q,"UpdatedAt":%q}`+"\n", t1, t2),
	}, zip.Deflate)

	if err := Restore(archive); err != nil {
		t.Fatalf("v1 unmanifested v74 restore failed: %v", err)
	}
	var records []models.BackupRecord
	if err := conn.Find(&records).Error; err != nil || len(records) != 1 || records[0].ID != 777 {
		t.Fatalf("backup_records changed: %+v err=%v", records, err)
	}
	var sf models.SyncFile
	if err := conn.First(&sf, 1).Error; err != nil || sf.RemoteObjectId != "fsid-9" || sf.ContentMD5 != "md5-9" || sf.V115PickCode != "" || sf.RemoteDirPath != "/bd" || sf.ModifiedAt != 1700000000 {
		t.Fatalf("v1 baidupan sync_file mismatch: %+v err=%v", sf, err)
	}
	var st models.Settings
	if err := conn.First(&st, 1).Error; err != nil || st.MinVideoSizeBytes != 104857600 {
		t.Fatalf("v1 settings mismatch: %+v err=%v", st, err)
	}
	var jfCfg models.MediaServerConfig
	if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil || jfCfg.ID != 2 {
		t.Fatalf("v1 jellyfin config mismatch: %+v err=%v", jfCfg, err)
	}
	var idx models.EmbyIndexState
	if err := conn.First(&idx, 1).Error; err != nil || idx.ServerConfigKey != models.EmbyServerConfigIdentity(&jfCfg) {
		t.Fatalf("v1 jellyfin index state key not rewritten: %+v err=%v", idx, err)
	}
	var sc models.ServerChanChannelConfig
	if err := conn.First(&sc, 1).Error; err != nil || sc.SCKEY != "SCT-V1" || sc.CreatedAt != time.Date(2026, 4, 1, 8, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("v1 server_chan mismatch: %+v err=%v", sc, err)
	}
	var rules []models.NotificationRule
	if err := conn.Find(&rules).Error; err != nil || len(rules) != 1 || rules[0].ID != 2 || !rules[0].IsEnabled {
		t.Fatalf("v1 notification_rules dedup mismatch: %+v err=%v", rules, err)
	}
}

func TestRestoreV74KeyMismatchRejectedBeforeMaintenance(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &models.User{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.User{BaseModel: models.BaseModel{ID: 1}, Username: "keep-local", Password: "h"}).Error; err != nil {
		t.Fatal(err)
	}

	dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, map[string][]map[string]any{
		"users": {{
			"id": int64(1), "singleton_key": int64(1), "username": "other-host",
			"password": "h", "two_factor_enabled": true,
			"two_factor_secret": "gcm:wrong-host-ciphertext", "two_factor_pending_secret": "",
		}},
	})
	archive := filepath.Join(t.TempDir(), "v74-key-mismatch.zip")
	if err := helpers.ZipDir(dir, archive); err != nil {
		t.Fatal(err)
	}

	enteredMaintenance := false
	beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
		enteredMaintenance = true
		return &restoreMaintenance{database: conn}, nil
	}
	err := Restore(archive)
	result := GetRunningResult()
	if !errors.Is(err, ErrRestoreKeyMismatch) || enteredMaintenance || result.ErrorCode != "RESTORE_KEY_MISMATCH" || result.RestoreOutcome != "not_started" {
		t.Fatalf("v74 key mismatch must reject before maintenance: err=%v entered=%t result=%+v", err, enteredMaintenance, result)
	}
	var got models.User
	if err := conn.First(&got, 1).Error; err != nil || got.Username != "keep-local" {
		t.Fatalf("target user mutated: %+v err=%v", got, err)
	}
}

func TestRestoreDynamicParamCappedBatchesWideTables(t *testing.T) {
	// 1. 验证 SQLite / PostgreSQL 批次参数上限公式。
	if got := restoreInsertBatchSize("sqlite", 47); got != 21 {
		t.Fatalf("sqlite 47 cols batch size = %d, want 21", got)
	}
	if got := restoreInsertBatchSize("sqlite", 23); got != 43 {
		t.Fatalf("sqlite 23 cols batch size = %d, want 43", got)
	}
	if got := restoreInsertBatchSize("sqlite", 1200); got != 1 {
		t.Fatalf("sqlite 1200 cols batch size = %d, want 1", got)
	}
	if got := restoreInsertBatchSize("sqlite", 1); got != 500 {
		t.Fatalf("sqlite 1 col batch size = %d, want 500", got)
	}
	if got := restoreInsertBatchSize("postgres", 47); got != 500 {
		t.Fatalf("postgres 47 cols batch size = %d, want 500", got)
	}
	if got := restoreInsertBatchSize("postgres", 200); got != 300 {
		t.Fatalf("postgres 200 cols batch size = %d, want 300", got)
	}

	// 2. 真实宽表多批次导入：120 行 sync_files（3 个 SQLite 批次）+ 30 行 settings（2 个 SQLite 批次）+ 含显式 NULL 的 syncs。
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &models.Settings{}, &models.SyncFile{}, &models.Sync{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}

	const syncFileCount = 120
	const settingsCount = 30
	for i := 1; i <= settingsCount; i++ {
		if err := conn.Create(&models.Settings{
			BaseModel: models.BaseModel{ID: uint(i)},
			SettingStrm: models.SettingStrm{
				StrmBaseUrl: fmt.Sprintf("http://host-%d.invalid", i),
				DeleteDir:   i % 2,
			},
			LogLevel: "info",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= syncFileCount; i++ {
		if err := conn.Create(&models.SyncFile{
			BaseModel:      models.BaseModel{ID: uint(i)},
			SourceType:     models.SourceType115,
			SyncPathId:     1,
			FileId:         fmt.Sprintf("fid-%03d", i),
			V115PickCode:   fmt.Sprintf("pc-%03d", i),
			RemoteObjectId: fmt.Sprintf("fid-%03d", i),
			RemoteDirPath:  "/batch/movies",
			FileName:       fmt.Sprintf("movie-%03d.mkv", i),
			IsVideo:        i%2 == 0,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	dur := int64(77)
	if err := conn.Create(&models.Sync{BaseModel: models.BaseModel{ID: 1}, NetFileDurationMs: &dur}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.Sync{BaseModel: models.BaseModel{ID: 2}, NetFileDurationMs: nil}).Error; err != nil {
		t.Fatal(err)
	}

	archive := logicalArchiveForRestore(t, conn)

	// 清空后验证多批次恢复完整无损（含显式 NULL 和 false）。
	for _, m := range []any{&models.Settings{}, &models.SyncFile{}, &models.Sync{}} {
		if err := conn.Where("1 = 1").Delete(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := Restore(archive); err != nil {
		t.Fatalf("multi-batch wide table restore failed: %v", err)
	}
	var gotSettings int64
	if err := conn.Model(&models.Settings{}).Count(&gotSettings).Error; err != nil || gotSettings != settingsCount {
		t.Fatalf("settings count = %d, want %d (err=%v)", gotSettings, settingsCount, err)
	}
	var gotFiles int64
	if err := conn.Model(&models.SyncFile{}).Count(&gotFiles).Error; err != nil || gotFiles != syncFileCount {
		t.Fatalf("sync_files count = %d, want %d (err=%v)", gotFiles, syncFileCount, err)
	}
	var nullDur sql.NullInt64
	if err := conn.Raw("SELECT net_file_duration_ms FROM syncs WHERE id = 2").Row().Scan(&nullDur); err != nil || nullDur.Valid {
		t.Fatalf("explicit NULL lost across batch insert: %+v err=%v", nullDur, err)
	}

	// 3. 验证后段批次失败时整表原子回滚。
	batchNum := 0
	injected := errors.New("late batch write error")
	if err := conn.Callback().Create().Before("gorm:create").Register("test:late_batch_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_files" {
			batchNum++
			if batchNum == 2 {
				tx.AddError(injected)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&models.SyncFile{}).Where("id = ?", 1).Update("file_name", "must-rollback.mkv").Error; err != nil {
		t.Fatal(err)
	}
	err := Restore(archive)
	if !errors.Is(err, injected) || GetRunningResult().RestoreOutcome != "rolled_back" {
		t.Fatalf("late batch failure did not roll back: err=%v result=%+v", err, GetRunningResult())
	}
	var first models.SyncFile
	if err := conn.First(&first, 1).Error; err != nil || first.FileName != "must-rollback.mkv" {
		t.Fatalf("late batch rollback lost original row: %+v err=%v", first, err)
	}
}

func TestCompatEmptyDirectoryUploadRulesPrunesProcessedRuleByTask(t *testing.T) {
	t.Run("空 directory_upload_rules 表参与恢复时裁剪孤立规则映射", func(t *testing.T) {
		registered := models.AllTables
		conn := setupBackupTest(t)
		models.AllTables = registered
		if err := conn.AutoMigrate(registered...); err != nil {
			t.Fatal(err)
		}

		dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, map[string][]map[string]any{
			"directory_upload_rules": {},
			"directory_upload_processed_files": {{
				"id": int64(1), "rule_id": int64(99), "upload_task_id": int64(100),
				"scope_hash": "sh", "relative_path": "a.mkv", "source_fingerprint": "fp",
			}},
			"db_upload_tasks": {{
				"id": int64(100), "source": string(models.UploadSourceDirectoryMonitor), "sync_path_id": int64(1),
			}},
			"strm_generation_tasks": {{
				"id": int64(1), "upload_task_id": int64(100), "sync_path_id": int64(1), "request_hash": "rh-empty-rules",
			}},
		})
		archive := filepath.Join(t.TempDir(), "empty-rules.zip")
		if err := helpers.ZipDir(dir, archive); err != nil {
			t.Fatal(err)
		}
		if err := Restore(archive); err != nil {
			t.Fatalf("restore failed: %v", err)
		}

		var upTask models.DbUploadTask
		if err := conn.First(&upTask, 100).Error; err != nil {
			t.Fatal(err)
		}
		if upTask.DirectoryUploadRuleId != nil {
			t.Fatalf("orphan processed rule leaked into upload_tasks: %+v", upTask)
		}
		var strmTask models.StrmGenerationTask
		if err := conn.First(&strmTask, 1).Error; err != nil {
			t.Fatal(err)
		}
		if strmTask.DirectoryUploadRuleId != nil {
			t.Fatalf("orphan processed rule leaked into strm_generation_tasks: %+v", strmTask)
		}
	})

	t.Run("缺失 directory_upload_rules 表时不误删已处理规则映射", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{
			&models.Migrator{}, &models.DirectoryUploadProcessedFile{},
			&models.DbUploadTask{}, &models.StrmGenerationTask{},
		}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}

		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":                     `{"id":1,"version_code":74}` + "\n",
			"DirectoryUploadProcessedFile.json": `{"id":1,"rule_id":99,"upload_task_id":100}` + "\n",
			"DbUploadTask.json":                 `{"id":100,"source":"directory_monitor","sync_path_id":1}` + "\n",
			"StrmGenerationTask.json":           `{"id":1,"upload_task_id":100,"sync_path_id":1,"request_hash":"rh-absent-rules"}` + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("partial restore failed: %v", err)
		}

		var upTask models.DbUploadTask
		if err := conn.First(&upTask, 100).Error; err != nil {
			t.Fatal(err)
		}
		if upTask.DirectoryUploadRuleId == nil || *upTask.DirectoryUploadRuleId != 99 {
			t.Fatalf("expected preserved rule_id=99 on upload_tasks when rules table absent, got %+v", upTask)
		}
		var strmTask models.StrmGenerationTask
		if err := conn.First(&strmTask, 1).Error; err != nil {
			t.Fatal(err)
		}
		if strmTask.DirectoryUploadRuleId == nil || *strmTask.DirectoryUploadRuleId != 99 {
			t.Fatalf("expected preserved rule_id=99 on strm_generation_tasks when rules table absent, got %+v", strmTask)
		}
		var dp models.DirectoryUploadProcessedFile
		if err := conn.First(&dp, 1).Error; err != nil || !conn.Migrator().HasColumn(&models.DirectoryUploadProcessedFile{}, "replaced_remote_file_id") || dp.ReplacedRemoteFileId != "" {
			t.Fatalf("expected replaced_remote_file_id column defaulting to empty after v1 partial restore, got %+v err=%v", dp, err)
		}
	})
}

func TestCompatMalformedUploadTaskZeroIDDoesNotLeakToStrmWebhook(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{
		&models.Migrator{}, &models.DirectoryUploadRule{},
		&models.DbUploadTask{}, &models.StrmGenerationTask{},
	}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}

	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json":            `{"id":1,"version_code":74}` + "\n",
		"DirectoryUploadRule.json": `{"id":5,"sync_path_id":1,"enabled":true,"monitor_path":"/watch","remote_root_path":"/remote"}` + "\n",
		"DbUploadTask.json": `{"source":"directory_monitor","sync_path_id":1,"local_full_path":"/watch/a.mkv","remote_full_path":"/remote/a.mkv"}` + "\n" +
			`{"id":10,"source":"directory_monitor","sync_path_id":1,"local_full_path":"/watch/b.mkv","remote_full_path":"/remote/b.mkv"}` + "\n",
		"StrmGenerationTask.json": `{"id":1,"source":"webhook","upload_task_id":0,"sync_path_id":1,"request_hash":"wh-zero"}` + "\n" +
			`{"id":2,"source":"upload","upload_task_id":10,"sync_path_id":1,"request_hash":"wh-linked"}` + "\n",
	}, zip.Deflate)
	if err := Restore(archive); err != nil {
		t.Fatalf("restore failed: %v", err)
	}

	var webhookStrm models.StrmGenerationTask
	if err := conn.First(&webhookStrm, 1).Error; err != nil {
		t.Fatal(err)
	}
	if webhookStrm.DirectoryUploadRuleId != nil {
		t.Fatalf("zero-id upload task leaked rule_id onto webhook strm_generation_tasks: %+v", webhookStrm)
	}
	var linkedStrm models.StrmGenerationTask
	if err := conn.First(&linkedStrm, 2).Error; err != nil {
		t.Fatal(err)
	}
	if linkedStrm.DirectoryUploadRuleId == nil || *linkedStrm.DirectoryUploadRuleId != 5 {
		t.Fatalf("valid linked strm_generation_tasks lost rule_id=5: %+v", linkedStrm)
	}
	var zeroTask models.DbUploadTask
	if err := conn.First(&zeroTask, 0).Error; err != nil {
		t.Fatal(err)
	}
	if zeroTask.DirectoryUploadRuleId != nil {
		t.Fatalf("zero-id upload task must not receive rule_id: %+v", zeroTask)
	}
	var validTask models.DbUploadTask
	if err := conn.First(&validTask, 10).Error; err != nil {
		t.Fatal(err)
	}
	if validTask.DirectoryUploadRuleId == nil || *validTask.DirectoryUploadRuleId != 5 {
		t.Fatalf("valid upload task lost rule_id=5: %+v", validTask)
	}
}

func TestCompatBuildMergedMediaServerConfigsSortsByIDAndWarns(t *testing.T) {
	origLogger := helpers.AppLogger
	t.Cleanup(func() { helpers.AppLogger = origLogger })

	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}

	embyRows := []map[string]any{
		{"id": int64(9), "emby_url": "http://emby-9.invalid", "emby_api_key": "k9"},
		{"id": int64(2), "emby_url": "http://emby-2.invalid", "emby_api_key": "k2"},
	}
	jellyfinRows := []map[string]any{
		{"id": int64(8), "jellyfin_url": "http://jf-8.invalid", "jellyfin_api_key": "j8"},
		{"id": int64(3), "jellyfin_url": "http://jf-3.invalid", "jellyfin_api_key": "j3"},
	}
	merged, _, err := buildCompatMergedMediaServerConfigs(embyRows, jellyfinRows)
	if err != nil {
		t.Fatalf("buildCompatMergedMediaServerConfigs failed: %v", err)
	}
	if len(merged) != 2 {
		t.Fatalf("merged row count = %d, want 2", len(merged))
	}
	if merged[0]["id"] != int64(2) || merged[0]["server_url"] != "http://emby-2.invalid" {
		t.Fatalf("expected lowest emby id=2 selected first, got %+v", merged[0])
	}
	if merged[1]["id"] != int64(3) || merged[1]["server_url"] != "http://jf-3.invalid" {
		t.Fatalf("expected lowest jellyfin id=3 selected first, got %+v", merged[1])
	}
	logOutput := logBuf.String()
	if !strings.Contains(logOutput, "[WARN]") || !strings.Contains(logOutput, "emby_config") || !strings.Contains(logOutput, "jellyfin_config") {
		t.Fatalf("expected WARN log for multi-row emby_config and jellyfin_config, got %q", logOutput)
	}

	// nil logger 与空底层 Logger 不能 panic。
	helpers.AppLogger = nil
	mergedNilLogger, _, err := buildCompatMergedMediaServerConfigs(embyRows, jellyfinRows)
	if err != nil || len(mergedNilLogger) != 2 || mergedNilLogger[0]["id"] != int64(2) || mergedNilLogger[1]["id"] != int64(3) {
		t.Fatalf("unexpected merge with nil AppLogger: %+v err=%v", mergedNilLogger, err)
	}
	helpers.AppLogger = &helpers.QLogger{}
	mergedNilInner, _, err := buildCompatMergedMediaServerConfigs(embyRows, jellyfinRows)
	if err != nil || len(mergedNilInner) != 2 || mergedNilInner[0]["id"] != int64(2) || mergedNilInner[1]["id"] != int64(3) {
		t.Fatalf("unexpected merge with nil inner Logger: %+v err=%v", mergedNilInner, err)
	}
}

func TestDetectLegacyArchiveVersionShortCircuitsMultipleRows(t *testing.T) {
	t.Run("多行 Migrator.json 在第 2 行立即短路报错且不读取后续畸形行", func(t *testing.T) {
		dir := t.TempDir()
		content := `{"id":1,"version_code":74}` + "\n" +
			`{"id":2,"version_code":74}` + "\n" +
			`{broken-trailing-json` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "Migrator.json"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		_, _, _, err := detectLegacyArchiveVersion(dir)
		if !errors.Is(err, ErrArchiveInvalid) || !strings.Contains(err.Error(), "旧备份版本记录必须有且仅有一条") || strings.Contains(err.Error(), "JSON 记录无效") {
			t.Fatalf("expected immediate ErrArchiveInvalid on row 2 without reading broken row 3, got: %v", err)
		}
	})

	t.Run("空 Migrator.json 返回单行校验错误", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "Migrator.json"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		_, _, _, err := detectLegacyArchiveVersion(dir)
		if !errors.Is(err, ErrArchiveInvalid) || !strings.Contains(err.Error(), "旧备份版本记录必须有且仅有一条") {
			t.Fatalf("expected ErrArchiveInvalid for empty Migrator.json, got: %v", err)
		}
	})

	t.Run("Restore 对多行 Migrator.json 在预检阶段拒绝", func(t *testing.T) {
		setupBackupTest(t)
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json": `{"id":1,"version_code":74}` + "\n" + `{"id":2,"version_code":74}` + "\n",
			"Settings.json": `{"id":1}` + "\n",
		}, zip.Deflate)
		err := Restore(archive)
		if !errors.Is(err, ErrArchiveInvalid) || GetRunningResult().RestoreOutcome != "not_started" {
			t.Fatalf("expected preflight ErrArchiveInvalid before maintenance, err=%v result=%+v", err, GetRunningResult())
		}
	})
}

func TestRestoreSettingsIgnoresLegacyOAuthColumns(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &models.Settings{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}

	// 1. normalizeRestoreRow 自动丢弃目标模型不存在的遗留列。
	table, err := newRestoreTable(conn, &models.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	normalized := normalizeRestoreRow(table.schema, map[string]any{
		"id":               int64(1),
		"cache_size_bytes": int64(32 * 1024 * 1024),
		"auth_server":      "https://auth.legacy.invalid",
		"new_auth_server":  "https://oauth.legacy.invalid",
		"baidupan_app_id":  "LegacyApp",
	})
	for _, removedCol := range []string{"auth_server", "new_auth_server", "baidupan_app_id", "cache_size_bytes"} {
		if _, exists := normalized[removedCol]; exists {
			t.Fatalf("normalizeRestoreRow should ignore removed column %q: %+v", removedCol, normalized)
		}
	}

	// 2. 旧无清单 Settings.json 携带 auth_server / new_auth_server / baidupan_app_id / cache_size_bytes 时安全忽略并成功恢复。
	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json": `{"id":1,"schema_version":75}` + "\n",
		"Settings.json": `{"id":1,"cache_size_bytes":33554432,"log_level":"warn","auth_server":"https://auth.legacy.invalid","new_auth_server":"https://oauth.legacy.invalid","baidupan_app_id":"LegacyApp"}` + "\n",
	}, zip.Deflate)
	if err := Restore(archive); err != nil {
		t.Fatalf("Restore with legacy OAuth settings columns failed: %v", err)
	}
	var got models.Settings
	if err := conn.First(&got, 1).Error; err != nil {
		t.Fatalf("load restored settings failed: %v", err)
	}
	if got.LogLevel != "warn" {
		t.Fatalf("restored settings mismatch: %+v", got)
	}
}

func TestCompatStrmGenerationTaskLocalTargetDirRoundTripAndV74Restore(t *testing.T) {
	t.Run("v74旧备份缺少local_target_dir时恢复为空串", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &models.StrmGenerationTask{}}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}

		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":           `{"id":1,"version_code":74}` + "\n",
			"StrmGenerationTask.json": `{"id":1,"source":"webhook","task_type":"file","sync_path_id":1,"account_id":1,"file_id":"f-old","file_name":"old.mkv","status":"completed","request_hash":"rh-v74"}` + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("v74 restore failed: %v", err)
		}

		var restored models.StrmGenerationTask
		if err := conn.First(&restored, 1).Error; err != nil {
			t.Fatal(err)
		}
		if restored.LocalTargetDir != "" || restored.FileName != "old.mkv" {
			t.Fatalf("v74 恢复后 local_target_dir 应默认空串：%+v", restored)
		}
	})

	t.Run("v75备份完整保留manual来源与local_target_dir", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &models.StrmGenerationTask{}}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":           `{"id":1,"schema_version":75}` + "\n",
			"StrmGenerationTask.json": `{"id":7,"source":"manual","task_type":"file","sync_path_id":0,"account_id":3,"local_target_dir":"/strm/manual-out","file_id":"manual-7","path":"/Movies","file_name":"manual.mkv","status":"pending","request_hash":"manual:v75:roundtrip"}` + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}
		var restored models.StrmGenerationTask
		if err := conn.First(&restored, 7).Error; err != nil {
			t.Fatal(err)
		}
		if restored.Source != models.StrmGenerationSourceManual || restored.LocalTargetDir != "/strm/manual-out" || restored.SyncPathId != 0 {
			t.Fatalf("v75 备份恢复后 manual 任务字段异常：%+v", restored)
		}
	})
}

func TestCompatDirectoryUploadProcessedReplacedRemoteFileIDRoundTrip(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &models.DirectoryUploadProcessedFile{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := conn.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: models.MaxVersionCode}).Error; err != nil {
		t.Fatal(err)
	}
	seed := &models.DirectoryUploadProcessedFile{
		RuleId:               3,
		AccountId:            2,
		ScopeHash:            "scope-v75",
		SourceKey:            "src-key-pending-replace",
		RelativePath:         "movie.mkv",
		LocalFullPath:        "/watch/movie.mkv",
		SourceFingerprint:    "v1:1024:999",
		FileSize:             1024,
		Result:               models.DirectoryUploadProcessedResultPendingReplace,
		ReplacedRemoteFileId: "old-115-file-id-999",
		ProcessedAt:          1700000000000,
		LastSeenAt:           1700000000000,
	}
	if err := conn.Create(seed).Error; err != nil {
		t.Fatal(err)
	}

	archivePath := logicalArchiveForRestore(t, conn)
	if err := conn.Where("1 = 1").Delete(&models.DirectoryUploadProcessedFile{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := Restore(archivePath); err != nil {
		t.Fatalf("restore v75 logical backup failed: %v", err)
	}

	var restored models.DirectoryUploadProcessedFile
	if err := conn.Where("source_key = ?", "src-key-pending-replace").First(&restored).Error; err != nil {
		t.Fatalf("query restored processed row failed: %v", err)
	}
	if restored.Result != models.DirectoryUploadProcessedResultPendingReplace ||
		restored.ReplacedRemoteFileId != "old-115-file-id-999" {
		t.Fatalf("v75 导出恢复后 pending_replace.replaced_remote_file_id 丢失：%+v", restored)
	}
}

func TestV74BackupNotificationRuleDedupSubSecondPrecision(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &models.NotificationChannel{}, &models.NotificationRule{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Date(2026, 5, 20, 8, 0, 5, 0, time.UTC)
	createdStr := baseTime.Format(time.RFC3339Nano)
	t900 := baseTime.Add(900 * time.Millisecond).Format(time.RFC3339Nano)
	t100 := baseTime.Add(100 * time.Millisecond).Format(time.RFC3339Nano)
	t500 := baseTime.Add(500*time.Millisecond + 123*time.Nanosecond).Format(time.RFC3339Nano)

	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json":            `{"id":1,"version_code":74}` + "\n",
		"NotificationChannel.json": `{"id":1,"channel_type":"telegram","channel_name":"TG","is_enabled":true,"created_at":"` + createdStr + `","updated_at":"` + createdStr + `"}` + "\n",
		"NotificationRule.json": strings.Join([]string{
			`{"id":1,"channel_id":1,"event_type":"strm_sync_finish","is_enabled":false,"created_at":"` + createdStr + `","updated_at":"` + t900 + `"}`,
			`{"id":2,"channel_id":1,"event_type":"strm_sync_finish","is_enabled":true,"created_at":"` + createdStr + `","updated_at":"` + t100 + `"}`,
			`{"id":3,"channel_id":1,"event_type":"media_scraped","is_enabled":false,"created_at":"` + createdStr + `","updated_at":"` + t500 + `"}`,
			`{"id":4,"channel_id":1,"event_type":"media_scraped","is_enabled":true,"created_at":"` + createdStr + `","updated_at":"` + t500 + `"}`,
		}, "\n") + "\n",
	}, zip.Deflate)

	if err := Restore(archive); err != nil {
		t.Fatalf("v74 备份恢复失败：%v", err)
	}

	var rules []models.NotificationRule
	if err := conn.Order("id ASC").Find(&rules).Error; err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Fatalf("去重后应保留 2 条规则，实际 %d：%+v", len(rules), rules)
	}
	wantCreatedMs := baseTime.UnixMilli()
	wantRule1Ms := baseTime.Add(900 * time.Millisecond).UnixMilli()
	wantRule4Ms := baseTime.Add(500 * time.Millisecond).UnixMilli()
	if rules[0].ID != 1 || rules[0].EventType != "strm_sync_finish" || rules[0].IsEnabled || rules[0].CreatedAt != wantCreatedMs || rules[0].UpdatedAt != wantRule1Ms {
		t.Fatalf("同秒内 .900 应胜过 .100 保留 id=1 并转为 Unix 毫秒落库，实际：%+v (wantUpdatedMs=%d)", rules[0], wantRule1Ms)
	}
	if rules[1].ID != 4 || rules[1].EventType != "media_scraped" || !rules[1].IsEnabled || rules[1].CreatedAt != wantCreatedMs || rules[1].UpdatedAt != wantRule4Ms {
		t.Fatalf("纳秒完全相同时应保留最大 id=4 并转为 Unix 毫秒落库，实际：%+v (wantUpdatedMs=%d)", rules[1], wantRule4Ms)
	}
}

func TestRestoreV74ScrapePathCronEnabledPrecedence(t *testing.T) {
	t.Run("logical_archive", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &models.ScrapePath{}}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, map[string][]map[string]any{
			"scrape_paths": {
				{"id": int64(1), "min_video_file_size": int64(200), "enable_cron": false, "cron_enabled": int64(1)},
				{"id": int64(2), "min_video_file_size": int64(300), "enable_cron": true, "cron_enabled": int64(0)},
				{"id": int64(3), "min_video_file_size": int64(400), "enable_cron": nil, "cron_enabled": int64(1)},
			},
		})
		archive := filepath.Join(t.TempDir(), "v74-scrape-cron.zip")
		if err := helpers.ZipDir(dir, archive); err != nil {
			t.Fatal(err)
		}
		if err := Restore(archive); err != nil {
			t.Fatalf("恢复逻辑 v74 备份失败：%v", err)
		}
		var got []models.ScrapePath
		if err := conn.Order("id ASC").Find(&got).Error; err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("scrape_paths 行数 = %d，期望 3", len(got))
		}
		if got[0].EnableCron || got[0].MinVideoSizeBytes != 200*1024*1024 {
			t.Fatalf("row 1 (enable_cron=false, cron_enabled=1) 应保持关闭：%+v", got[0])
		}
		if !got[1].EnableCron || got[1].MinVideoSizeBytes != 300*1024*1024 {
			t.Fatalf("row 2 (enable_cron=true, cron_enabled=0) 应保持开启：%+v", got[1])
		}
		if !got[2].EnableCron || got[2].MinVideoSizeBytes != 400*1024*1024 {
			t.Fatalf("row 3 (enable_cron=null, cron_enabled=1) 应回退开启：%+v", got[2])
		}
	})

	t.Run("legacy_unmanifested_archive", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &models.ScrapePath{}}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json": `{"id":1,"version_code":74}` + "\n",
			"ScrapePath.json": strings.Join([]string{
				`{"id":1,"min_video_file_size":150,"enable_cron":false,"cron_enabled":1}`,
				`{"id":2,"min_video_file_size":250,"enable_cron":null,"cron_enabled":1}`,
				`{"id":3,"min_video_file_size":350,"cron_enabled":1}`,
			}, "\n") + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("恢复无清单 v74 备份失败：%v", err)
		}
		var got []models.ScrapePath
		if err := conn.Order("id ASC").Find(&got).Error; err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("scrape_paths 行数 = %d，期望 3", len(got))
		}
		if got[0].EnableCron || got[0].MinVideoSizeBytes != 150*1024*1024 {
			t.Fatalf("row 1 (enable_cron=false, cron_enabled=1) 应保持关闭：%+v", got[0])
		}
		if !got[1].EnableCron || got[1].MinVideoSizeBytes != 250*1024*1024 {
			t.Fatalf("row 2 (enable_cron=null, cron_enabled=1) 应回退开启：%+v", got[1])
		}
		if !got[2].EnableCron || got[2].MinVideoSizeBytes != 350*1024*1024 {
			t.Fatalf("row 3 (缺少 enable_cron, cron_enabled=1) 应回退开启：%+v", got[2])
		}
	})
}

func TestRestoreV74PartialMediaServerConfigPreservesMissingSide(t *testing.T) {
	testRestoreV74PartialMediaServerConfigPreservesMissingSide(t, setupBackupTest)
}

func testRestoreV74PartialMediaServerConfigPreservesMissingSide(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()

	const (
		jfCreatedMs  int64 = 1700000123456
		jfUpdatedMs  int64 = 1700000234567
		jfLastSyncMs int64 = 1700000345678
		jfFullSyncMs int64 = 1700000456789
		jfStartedMs  int64 = 1700000567890

		embyCreatedMs  int64 = 1700000623456
		embyUpdatedMs  int64 = 1700000734567
		embyLastSyncMs int64 = 1700000845678
		embyFullSyncMs int64 = 1700000956789
		embyStartedMs  int64 = 1700001067890
	)

	setupTarget := func(t *testing.T) *gorm.DB {
		t.Helper()
		conn := setup(t)
		models.AllTables = []any{
			&models.Migrator{},
			&models.MediaServerConfig{},
			&models.EmbyIndexState{},
		}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		if err := conn.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.Migrator{SchemaVersion: models.MaxVersionCode}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&[]models.MediaServerConfig{
			{
				BaseModel:       models.BaseModel{ID: 1, CreatedAt: jfCreatedMs, UpdatedAt: jfUpdatedMs},
				MediaServerType: models.MediaServerJellyfin,
				ServerURL:       "http://jf.target.invalid",
				APIKey:          "jf-target-key",
				Enabled:         true,
				SyncEnabled:     true,
				LastSyncedAt:    jfLastSyncMs,
				LastFullSyncAt:  jfFullSyncMs,
				StartedAt:       jfStartedMs,
			},
			{
				BaseModel:       models.BaseModel{ID: 2, CreatedAt: embyCreatedMs, UpdatedAt: embyUpdatedMs},
				MediaServerType: models.MediaServerEmby,
				ServerURL:       "http://emby.target.invalid",
				APIKey:          "emby-target-key",
				Enabled:         true,
				LastSyncedAt:    embyLastSyncMs,
				LastFullSyncAt:  embyFullSyncMs,
				StartedAt:       embyStartedMs,
			},
		}).Error; err != nil {
			t.Fatal(err)
		}
		return conn
	}

	t.Run("only_emby_config_preserves_target_jellyfin", func(t *testing.T) {
		conn := setupTarget(t)
		oldEmbyKey := models.LegacyV74EmbyServerConfigIdentity(1, "http://emby.archive.invalid", "emby-archive-key")
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":       `{"id":1,"version_code":74}` + "\n",
			"EmbyConfig.json":     `{"id":1,"created_at":1700000100,"updated_at":1700000200,"last_sync_time":1700000300,"enabled":true,"emby_url":"http://emby.archive.invalid","emby_api_key":"emby-archive-key","sync_enabled":1}` + "\n",
			"EmbyIndexState.json": fmt.Sprintf(`{"id":1,"media_server_type":"emby","server_id":"srv-e","server_config_key":%q,"revision":7}`+"\n", oldEmbyKey),
		}, zip.Deflate)

		if err := Restore(archive); err != nil {
			t.Fatalf("仅含 emby_config 的无清单恢复失败：%v", err)
		}
		var jfCfg, embyCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
			t.Fatalf("目标库 Jellyfin 配置应保留：%v", err)
		}
		if jfCfg.ID != 1 || jfCfg.ServerURL != "http://jf.target.invalid" || jfCfg.APIKey != "jf-target-key" || !jfCfg.Enabled || !jfCfg.SyncEnabled ||
			jfCfg.CreatedAt != jfCreatedMs || jfCfg.UpdatedAt != jfUpdatedMs || jfCfg.LastSyncedAt != jfLastSyncMs || jfCfg.LastFullSyncAt != jfFullSyncMs || jfCfg.StartedAt != jfStartedMs {
			t.Fatalf("目标库 Jellyfin preservedMediaConfigs 被意外篡改或二次放大毫秒时间戳：%+v", jfCfg)
		}
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
			t.Fatalf("归档 Emby 配置应写入：%v", err)
		}
		if embyCfg.ID != 2 || embyCfg.ServerURL != "http://emby.archive.invalid" || embyCfg.APIKey != "emby-archive-key" || !embyCfg.SyncEnabled ||
			embyCfg.CreatedAt != 1700000100000 || embyCfg.UpdatedAt != 1700000200000 || embyCfg.LastSyncedAt != 1700000300000 {
			t.Fatalf("归档 Emby 配置不符或秒转毫秒异常：%+v", embyCfg)
		}
		var idx models.EmbyIndexState
		if err := conn.First(&idx, 1).Error; err != nil || idx.ServerConfigKey != models.EmbyServerConfigIdentity(&embyCfg) {
			t.Fatalf("Emby 主键避让后配置键未同步重写：%+v err=%v", idx, err)
		}
	})

	t.Run("empty_emby_config_clears_emby_and_preserves_target_jellyfin", func(t *testing.T) {
		conn := setupTarget(t)
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":   `{"id":1,"version_code":74}` + "\n",
			"EmbyConfig.json": "",
		}, zip.Deflate)

		if err := Restore(archive); err != nil {
			t.Fatalf("仅含空 emby_config 的无清单恢复失败：%v", err)
		}
		var embyCount int64
		if err := conn.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Count(&embyCount).Error; err != nil || embyCount != 0 {
			t.Fatalf("空 emby_config 应清空 Emby 配置，实际行数=%d err=%v", embyCount, err)
		}
		var jfCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
			t.Fatalf("缺失 jellyfin_config 时应保留目标库 Jellyfin 配置：%v", err)
		}
		if jfCfg.ID != 1 || jfCfg.ServerURL != "http://jf.target.invalid" || jfCfg.APIKey != "jf-target-key" ||
			jfCfg.CreatedAt != jfCreatedMs || jfCfg.UpdatedAt != jfUpdatedMs || jfCfg.LastSyncedAt != jfLastSyncMs {
			t.Fatalf("目标库 Jellyfin preservedMediaConfigs 被意外篡改或二次放大：%+v", jfCfg)
		}
	})

	t.Run("only_jellyfin_config_preserves_target_emby", func(t *testing.T) {
		conn := setupTarget(t)
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":       `{"id":1,"version_code":74}` + "\n",
			"JellyfinConfig.json": `{"id":2,"created_at":1700000400,"updated_at":1700000500,"last_sync_time":1700000600,"enabled":true,"jellyfin_url":"http://jf.archive.invalid","jellyfin_api_key":"jf-archive-key","sync_enabled":1}` + "\n",
		}, zip.Deflate)

		if err := Restore(archive); err != nil {
			t.Fatalf("仅含 jellyfin_config 的无清单恢复失败：%v", err)
		}
		var embyCfg, jfCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
			t.Fatalf("缺失 emby_config 时应保留目标库 Emby 配置：%v", err)
		}
		if embyCfg.ID != 2 || embyCfg.ServerURL != "http://emby.target.invalid" || embyCfg.APIKey != "emby-target-key" ||
			embyCfg.CreatedAt != embyCreatedMs || embyCfg.UpdatedAt != embyUpdatedMs || embyCfg.LastSyncedAt != embyLastSyncMs || embyCfg.LastFullSyncAt != embyFullSyncMs || embyCfg.StartedAt != embyStartedMs {
			t.Fatalf("目标库 Emby preservedMediaConfigs 被意外篡改或二次放大：%+v", embyCfg)
		}
		if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
			t.Fatalf("归档 Jellyfin 配置应写入：%v", err)
		}
		if jfCfg.ID != 3 || jfCfg.ServerURL != "http://jf.archive.invalid" || jfCfg.APIKey != "jf-archive-key" ||
			jfCfg.CreatedAt != 1700000400000 || jfCfg.UpdatedAt != 1700000500000 || jfCfg.LastSyncedAt != 1700000600000 {
			t.Fatalf("归档 Jellyfin 配置不符或秒转毫秒异常：%+v", jfCfg)
		}
	})

	t.Run("both_tables_present_overwrite_both_sides", func(t *testing.T) {
		conn := setupTarget(t)
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":       `{"id":1,"version_code":74}` + "\n",
			"EmbyConfig.json":     `{"id":1,"enabled":true,"emby_url":"http://emby.full.invalid","emby_api_key":"emby-full-key"}` + "\n",
			"JellyfinConfig.json": "",
		}, zip.Deflate)

		if err := Restore(archive); err != nil {
			t.Fatalf("双表完整归档恢复失败：%v", err)
		}
		var all []models.MediaServerConfig
		if err := conn.Order("id ASC").Find(&all).Error; err != nil {
			t.Fatal(err)
		}
		if len(all) != 1 || all[0].MediaServerType != models.MediaServerEmby || all[0].ServerURL != "http://emby.full.invalid" {
			t.Fatalf("双表归档应完全覆盖两端（清空 Jellyfin 并写入新 Emby），实际：%+v", all)
		}
	})
}

func TestRestoreV74EmbyFrozenEvidenceAndIdentityClosure(t *testing.T) {
	testRestoreV74EmbyFrozenEvidenceAndIdentityClosure(t, setupBackupTest)
}

func testRestoreV74EmbyFrozenEvidenceAndIdentityClosure(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	registered := models.AllTables
	conn := setup(t)
	models.AllTables = registered
	if err := conn.AutoMigrate(registered...); err != nil {
		t.Fatal(err)
	}

	const (
		accCreatedSec    int64 = 1700000100
		accUpdatedSec    int64 = 1700000101
		rootCreatedSec   int64 = 1700000200
		rootUpdatedSec   int64 = 1700000201
		rootEvCreatedSec int64 = 1700000250
		rootEvObsSec     int64 = 1700000260
		videoCreatedSec  int64 = 1700000300
		videoMtimeSec    int64 = 1700000310
		nfoCreatedSec    int64 = 1700000320
		nfoMtimeSec      int64 = 1700000330
		posterCreatedSec int64 = 1700000340
		posterMtimeSec   int64 = 1700000350
		dirCreatedSec    int64 = 1700000290
		dirMtimeSec      int64 = 1700000295
		itemCreatedSec   int64 = 1700000400
		evCreatedSec     int64 = 1700000410
		evUpdatedSec     int64 = 1700000411
		linkCreatedSec   int64 = 1700000420
		linkUpdatedSec   int64 = 1700000421
		ledgerDoneSec    int64 = 1700000777
		uploadMtimeSec   int64 = 1700000800
		uploadMtimeNs    int64 = 1700000800987654321
		bigIntPrecision  int64 = 9007199254740993
	)

	oldAcc := models.Account{
		BaseModel:  models.BaseModel{ID: 1, CreatedAt: accCreatedSec, UpdatedAt: accUpdatedSec},
		SourceType: models.SourceType115,
		UserId:     "uid-115-restore",
	}
	oldAccIdentity := models.EmbyAccountIdentity(oldAcc)

	rootParts := []cloudtypes.PathSegment{
		{FileId: "0", Name: "根目录"},
		{FileId: "cid-ambig-restore", Name: "4K/Movies"},
	}
	oldRoot := models.SyncPath{
		BaseModel:  models.BaseModel{ID: 1, CreatedAt: rootCreatedSec, UpdatedAt: rootUpdatedSec},
		SourceType: models.SourceType115,
		AccountId:  1,
		BaseCid:    "cid-ambig-restore",
		LocalPath:  "/strm/restore-root1",
		RemotePath: models.Raw115RootPath(rootParts),
	}
	if err := oldRoot.Set115RootPaths(rootParts); err != nil {
		t.Fatal(err)
	}
	if oldRoot.RootPathsStr == "" || oldRoot.GetFullLocalPath() == filepath.Join(oldRoot.LocalPath, helpers.Local115Path(oldRoot.RemotePath)) {
		t.Fatalf("测试前置失败：115 歧义根目录必须生成独立的 RootLocalPath：%+v", oldRoot)
	}
	oldAutoRootIdentity := models.EmbyAutoRootIdentity(oldRoot, oldAccIdentity)

	fullLocalRoot := oldRoot.GetFullLocalPath()
	videoLocalPath := filepath.Join(fullLocalRoot, "Feature", "movie.strm")
	nfoLocalPath := filepath.Join(fullLocalRoot, "Feature", "movie.nfo")
	posterLocalPath := filepath.Join(fullLocalRoot, "Feature", "poster.jpg")
	dirLocalPath := filepath.Join(fullLocalRoot, "Feature")
	remoteFeatureDir := oldRoot.RemotePath + "/Feature"

	embyMappings := []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: fullLocalRoot, SyncPathID: 1}}
	jfMappings := []models.EmbyPathMapping{{EmbyRoot: "/jf", LocalRoot: fullLocalRoot, SyncPathID: 1}}
	const (
		embyURL = "http://emby.restore-closure.invalid:8096"
		embyKey = "emby-restore-key"
		jfURL   = "http://jf.restore-closure.invalid:8096"
		jfKey   = "jf-restore-key"
		jfLibs  = `["lib-jf"]`
	)
	oldEmbyServerKey := models.LegacyV74EmbyServerConfigIdentity(1, embyURL, embyKey)
	oldEmbyConfigKey := models.LegacyV74EmbyConfigIdentity(1, embyURL, embyKey, 1, 1, "[]", embyMappings)
	oldJFServerKey := models.LegacyV74EmbyServerConfigIdentity(1, jfURL, jfKey)
	oldJFConfigKey := models.LegacyV74EmbyConfigIdentity(1, jfURL, jfKey, 1, 0, jfLibs, jfMappings)

	type serverSeed struct {
		kind           models.MediaServerType
		serverID       string
		oldServerKey   string
		oldConfigKey   string
		itemID         string
		embyPath       string
		evID           uint
		stateID        uint
		recordID       uint
		fileTargetID   uint
		dirTargetID    uint
		oldIdentityKey string
		oldEvidenceKey string
	}
	seeds := []serverSeed{
		{
			kind: models.MediaServerEmby, serverID: "srv-emby-restore",
			oldServerKey: oldEmbyServerKey, oldConfigKey: oldEmbyConfigKey,
			itemID: "1001", embyPath: "/emby/Feature/movie.strm",
			evID: 10, stateID: 10, recordID: 10, fileTargetID: 101, dirTargetID: 102,
		},
		{
			kind: models.MediaServerJellyfin, serverID: "srv-jf-restore",
			oldServerKey: oldJFServerKey, oldConfigKey: oldJFConfigKey,
			itemID: "11111111222233334444555566667777", embyPath: "/jf/Feature/movie.strm",
			evID: 20, stateID: 20, recordID: 20, fileTargetID: 201, dirTargetID: 202,
		},
	}

	var evidenceRows, stateRows, recordRows, targetRows []map[string]any
	for i := range seeds {
		s := &seeds[i]
		ref := models.EmbySTRMReference{
			EmbyPath: s.embyPath, LocalPath: videoLocalPath, LocalRoot: fullLocalRoot,
			SyncPathID: 1, AutoSyncPathID: 1, AutoRootIdentity: oldAutoRootIdentity,
		}
		videoFrozen := models.EmbyFrozenFile{
			SyncFileID: 1, SyncPathID: 1, SourceType: models.SourceType115, AccountID: 1,
			AccountIdentity: oldAccIdentity, LocalRoot: fullLocalRoot, RemoteRoot: oldRoot.RemotePath, RootFileID: oldRoot.BaseCid,
			FileID: "fid-video", ParentID: "fid-feature-dir", FileName: "movie.mkv", Path: remoteFeatureDir, LocalFilePath: videoLocalPath,
			PickCode: "pc-video", SHA1: "sha1-video", FileSize: bigIntPrecision, MTime: videoMtimeSec, FileCreatedAt: videoCreatedSec,
			SourceID: "src-1", Reference: ref,
		}
		nfoFrozen := models.EmbyFrozenFile{
			SyncFileID: 2, SyncPathID: 1, SourceType: models.SourceType115, AccountID: 1,
			AccountIdentity: oldAccIdentity, LocalRoot: fullLocalRoot, RemoteRoot: oldRoot.RemotePath, RootFileID: oldRoot.BaseCid,
			FileID: "fid-nfo", ParentID: "fid-feature-dir", FileName: "movie.nfo", Path: remoteFeatureDir, LocalFilePath: nfoLocalPath,
			PickCode: "pc-nfo", SHA1: "sha1-nfo", FileSize: 2048, MTime: nfoMtimeSec, FileCreatedAt: nfoCreatedSec,
		}
		posterFrozen := models.EmbyFrozenFile{
			SyncFileID: 3, SyncPathID: 1, SourceType: models.SourceType115, AccountID: 1,
			AccountIdentity: oldAccIdentity, LocalRoot: fullLocalRoot, RemoteRoot: oldRoot.RemotePath, RootFileID: oldRoot.BaseCid,
			FileID: "fid-poster", ParentID: "fid-feature-dir", FileName: "poster.jpg", Path: remoteFeatureDir, LocalFilePath: posterLocalPath,
			PickCode: "pc-poster", SHA1: "sha1-poster", FileSize: 4096, MTime: posterMtimeSec, FileCreatedAt: posterCreatedSec,
		}
		dirFrozen := models.EmbyFrozenFile{
			SyncPathID: 1, SourceType: models.SourceType115, AccountID: 1,
			AccountIdentity: oldAccIdentity, LocalRoot: fullLocalRoot, RemoteRoot: oldRoot.RemotePath, RootFileID: oldRoot.BaseCid,
			FileID: "fid-feature-dir", ParentID: oldRoot.BaseCid, FileName: "Feature", Path: oldRoot.RemotePath, LocalFilePath: dirLocalPath,
			MTime: dirMtimeSec, FileCreatedAt: dirCreatedSec,
		}
		scope := models.EmbyDirectoryScope{
			Root: dirFrozen, MediaType: "Movie", ItemID: s.itemID, LocalPath: dirLocalPath, EvidenceKind: "qms_scrape_output",
		}
		oldScopeKey := models.EmbyDirectoryScopeKey(scope)
		meta := models.EmbyMetadataEnvelope{
			Version:         2,
			DirectoryScopes: []models.EmbyDirectoryScope{scope},
			ExclusiveFiles:  []models.EmbyFrozenFile{nfoFrozen},
			ScopedFiles:     []models.EmbyScopedFile{{File: posterFrozen, ScopeDirectoryKey: oldScopeKey}},
		}
		sources := []models.EmbySnapshotSource{{
			ID: "src-1", ItemID: s.itemID, Path: s.embyPath, PickCode: "pc-video",
			SourceType: models.SourceType115, AccountID: 1, AccountIdentity: oldAccIdentity,
			ObjectKind: "file_id", ObjectID: "fid-video", SyncFileID: 1, Reference: ref,
		}}
		item := models.EmbyMediaItem{
			BaseModel: models.BaseModel{ID: s.evID, CreatedAt: itemCreatedSec, UpdatedAt: itemCreatedSec + 1},
			ItemId:    s.itemID, ItemIdInt: bigIntPrecision, ServerId: s.serverID, Name: "Restore Closure Movie",
			Type: "Movie", Path: s.embyPath, DateCreated: "2026-05-01T00:00:00Z",
			DateCreatedTime: itemCreatedSec + 2, DateModifiedTime: itemCreatedSec + 3, LastSeenAt: itemCreatedSec + 4,
			SnapshotID: s.evID, Generation: bigIntPrecision,
		}
		itemJSON := models.EmbyJSON(item)
		sourcesJSON := models.EmbyJSON(sources)
		filesJSON := models.EmbyJSON([]models.EmbyFrozenFile{videoFrozen})
		sidecarsJSON := models.EmbyJSON(meta)

		s.oldIdentityKey = models.EmbySnapshotIdentityKey(item, []models.EmbyFrozenFile{videoFrozen}, sources)
		s.oldEvidenceKey = models.EmbyEvidenceKey(s.oldConfigKey, itemJSON, sourcesJSON, filesJSON, sidecarsJSON)

		evidenceRows = append(evidenceRows, map[string]any{
			"id": int64(s.evID), "created_at": evCreatedSec, "updated_at": evUpdatedSec,
			"media_server_type": string(s.kind), "server_id": s.serverID,
			"config_key": s.oldConfigKey, "server_config_key": s.oldServerKey,
			"item_id": s.itemID, "generation": bigIntPrecision,
			"identity_key": s.oldIdentityKey, "evidence_key": s.oldEvidenceKey,
			"item_json": itemJSON, "sources_json": sourcesJSON, "files_json": filesJSON, "sidecars_json": sidecarsJSON,
		})
		stateRows = append(stateRows, map[string]any{
			"id": int64(s.stateID), "created_at": evCreatedSec, "updated_at": evUpdatedSec,
			"media_server_type": string(s.kind), "server_id": s.serverID, "item_id": s.itemID,
			"generation": bigIntPrecision, "snapshot_id": int64(s.evID), "identity_key": s.oldIdentityKey,
			"deleted": false, "revision": int64(5),
		})

		frozenEv := models.EmbyItemEvidence{
			BaseModel: models.BaseModel{ID: s.evID, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
			ServerID:  s.serverID, ConfigKey: s.oldConfigKey, ServerConfigKey: s.oldServerKey,
			ItemID: s.itemID, Generation: bigIntPrecision, IdentityKey: s.oldIdentityKey, EvidenceKey: s.oldEvidenceKey,
			ItemJSON: itemJSON, SourcesJSON: sourcesJSON, FilesJSON: filesJSON, SidecarsJSON: sidecarsJSON,
		}
		ownerRef := models.EmbyDeletionOwnerRef{ItemID: s.itemID, SnapshotID: s.evID, Generation: bigIntPrecision}
		oldVideoKey := models.EmbyDeletionFileKey(videoFrozen)
		oldDirKey := "directory:" + oldScopeKey

		input := models.EmbyDeletionInput{
			ServerID: s.serverID, ServerConfigKey: s.oldServerKey, ItemID: s.itemID, ItemType: "Movie", Authorized: true,
			Owners: []models.EmbyDeletionOwner{{
				Item: item, Evidence: frozenEv, Files: []models.EmbyFrozenFile{videoFrozen},
				Links: []models.EmbyMediaSyncFile{{
					BaseModel:  models.BaseModel{ID: s.evID, CreatedAt: linkCreatedSec, UpdatedAt: linkUpdatedSec},
					SyncPathId: 1, EmbyItemId: s.itemID, SyncFileId: 1, SnapshotID: s.evID, SourceID: "src-1",
				}},
			}},
			DirectoryScopes: []models.EmbyDirectoryScope{scope},
			Sidecars:        []models.EmbyFrozenFile{nfoFrozen},
			ScopedFiles:     []models.EmbyScopedFile{{File: posterFrozen, ScopeDirectoryKey: oldScopeKey}},
			CandidateKeys:   []string{oldVideoKey},
		}
		fileTarget := models.EmbyDeletionTarget{
			Key: oldVideoKey, Kind: "video", File: videoFrozen, Owners: []models.EmbyDeletionOwnerRef{ownerRef}, CoveredBy: oldDirKey,
		}
		dirTarget := models.EmbyDeletionTarget{
			Key: oldDirKey, Kind: "directory", File: dirFrozen, Directory: &scope, Owners: []models.EmbyDeletionOwnerRef{ownerRef}, CoveredKeys: []string{oldVideoKey},
		}
		plan := models.EmbyDeletionPlan{
			Input: input,
			Supplements: []models.EmbyDeletionSupplement{{
				Owner: ownerRef, Source: sources[0], File: videoFrozen,
				ReadAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
			}},
			Targets: []models.EmbyDeletionTarget{fileTarget, dirTarget},
		}
		obsJSON := models.EmbyJSON([]models.EmbyObservedRef{{
			EvidenceID: s.evID, IdentityKey: s.oldIdentityKey, StateRevision: 5,
		}})

		recordRows = append(recordRows, map[string]any{
			"id": int64(s.recordID), "created_at": evCreatedSec, "updated_at": evUpdatedSec,
			"media_server_type": string(s.kind), "event": "library.deleted", "server_id": s.serverID,
			"server_config_key": s.oldServerKey, "item_id": s.itemID, "item_type": "Movie", "authorized": true,
			"input_json": models.EmbyJSON(input), "plan_json": models.EmbyJSON(plan), "observation_json": obsJSON,
			"status": string(models.EmbyWebhookPending), "observed_at": evCreatedSec + 5,
		})
		targetRows = append(targetRows,
			map[string]any{
				"id": int64(s.fileTargetID), "created_at": evCreatedSec, "updated_at": evUpdatedSec,
				"record_id": int64(s.recordID), "target_key": oldVideoKey,
				"server_id": s.serverID, "server_config_key": s.oldServerKey,
				"target_json": models.EmbyJSON(fileTarget), "outcome": string(models.EmbyDeletionUnresolved),
			},
			map[string]any{
				"id": int64(s.dirTargetID), "created_at": evCreatedSec, "updated_at": evUpdatedSec,
				"record_id": int64(s.recordID), "target_key": oldDirKey,
				"server_id": s.serverID, "server_config_key": s.oldServerKey,
				"target_json": models.EmbyJSON(dirTarget), "outcome": string(models.EmbyDeletionUnresolved),
			},
		)
	}

	rows := map[string][]map[string]any{
		"account": {{
			"id": int64(1), "created_at": accCreatedSec, "updated_at": accUpdatedSec,
			"name": "115-restore", "source_type": "115", "user_id": "uid-115-restore", "token": "tok",
		}},
		"settings": {{
			"id": int64(1), "created_at": accCreatedSec, "updated_at": accUpdatedSec, "min_video_size": int64(104857600),
		}},
		"sync_paths": {{
			"id": int64(1), "created_at": rootCreatedSec, "updated_at": rootUpdatedSec,
			"account_id": int64(1), "source_type": "115", "base_cid": oldRoot.BaseCid,
			"local_path": oldRoot.LocalPath, "remote_path": oldRoot.RemotePath, "root_paths_str": oldRoot.RootPathsStr,
			"min_video_size": int64(-1),
		}},
		"syncs": {
			{
				"id": int64(1), "created_at": accCreatedSec, "updated_at": accUpdatedSec, "sync_path_id": int64(1),
				"ledger_status": nil, "ledger_finished_at": nil, "scan_result": nil,
				"net_file_duration_ms": int64(550), "local_file_duration_ms": int64(320),
				"generation_duration_ms": int64(180), "total_duration_ms": int64(1050),
			},
			{
				"id": int64(2), "created_at": accCreatedSec, "updated_at": accUpdatedSec, "sync_path_id": int64(1),
				"ledger_status": nil, "ledger_finished_at": ledgerDoneSec, "scan_result": nil,
				"net_file_duration_ms": int64(550),
			},
		},
		"sync_files": {
			{
				"id": int64(1), "created_at": videoCreatedSec, "updated_at": videoCreatedSec,
				"source_type": "115", "account_id": int64(1), "sync_path_id": int64(1),
				"file_id": "fid-video", "parent_id": "fid-feature-dir", "file_name": "movie.mkv",
				"file_size": bigIntPrecision, "pick_code": "pc-video", "sha1": "sha1-video",
				"m_time": videoMtimeSec, "path": remoteFeatureDir, "local_file_path": videoLocalPath, "is_video": true,
			},
			{
				"id": int64(2), "created_at": nfoCreatedSec, "updated_at": nfoCreatedSec,
				"source_type": "115", "account_id": int64(1), "sync_path_id": int64(1),
				"file_id": "fid-nfo", "parent_id": "fid-feature-dir", "file_name": "movie.nfo",
				"file_size": int64(2048), "pick_code": "pc-nfo", "sha1": "sha1-nfo",
				"m_time": nfoMtimeSec, "path": remoteFeatureDir, "local_file_path": nfoLocalPath, "is_meta": true,
			},
			{
				"id": int64(3), "created_at": posterCreatedSec, "updated_at": posterCreatedSec,
				"source_type": "115", "account_id": int64(1), "sync_path_id": int64(1),
				"file_id": "fid-poster", "parent_id": "fid-feature-dir", "file_name": "poster.jpg",
				"file_size": int64(4096), "pick_code": "pc-poster", "sha1": "sha1-poster",
				"m_time": posterMtimeSec, "path": remoteFeatureDir, "local_file_path": posterLocalPath, "is_meta": true,
			},
		},
		"sync_root_evidences": {{
			"id": int64(1), "created_at": rootEvCreatedSec, "updated_at": rootEvCreatedSec,
			"sync_path_id": int64(1), "source_type": "115", "account_id": int64(1),
			"account_identity": oldAccIdentity, "root_file_id": oldRoot.BaseCid, "root_path": oldRoot.RemotePath,
			"ancestors_json": "[]", "observed_at": rootEvObsSec,
		}},
		"db_upload_tasks": {{
			"id": int64(1), "created_at": accCreatedSec, "updated_at": accUpdatedSec,
			"account_id": int64(1), "sync_path_id": int64(1), "source_type": "115", "source": string(models.UploadSourceStrm),
			"local_mtime": uploadMtimeSec, "local_mtime_ns": uploadMtimeNs,
		}},
		"upload_sessions": {{
			"id": int64(1), "created_at": accCreatedSec, "updated_at": accUpdatedSec,
			"upload_task_id": int64(1), "account_id": int64(1), "upload_id": "up-sess-1",
			"file_size": int64(4096), "local_mtime": uploadMtimeSec, "file_sha1": "sha1hex", "preid": "pre123",
			"local_signature": "4096:1700000800:sha1hex:pre123",
		}},
		"emby_config": {{
			"id": int64(1), "created_at": int64(100), "updated_at": int64(101),
			"enabled": true, "emby_url": embyURL, "emby_api_key": embyKey,
			"sync_enabled": int64(1), "sync_all_libraries": int64(1), "selected_libraries": "[]",
			"path_mappings_json": models.EmbyJSON(embyMappings), "sync_cron": "0 * * * *", "sync_mode": "idle",
		}},
		"jellyfin_config": {{
			"id": int64(1), "created_at": int64(110), "updated_at": int64(111),
			"enabled": true, "jellyfin_url": jfURL, "jellyfin_api_key": jfKey,
			"sync_enabled": int64(1), "sync_all_libraries": int64(0), "selected_libraries": jfLibs,
			"path_mappings_json": models.EmbyJSON(jfMappings), "sync_cron": "*/30 * * * *", "sync_mode": "idle",
		}},
		"emby_item_evidences":  evidenceRows,
		"emby_item_states":     stateRows,
		"emby_webhook_records": recordRows,
		"emby_webhook_targets": targetRows,
	}

	dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, rows)
	archive := filepath.Join(t.TempDir(), "v74-emby-closure.zip")
	if err := helpers.ZipDir(dir, archive); err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err != nil {
		t.Fatalf("v74 Emby 冻结证据备份恢复失败：%v", err)
	}

	// 验证 accounts / sync_paths / sync_root_evidences / syncs / upload_tasks / upload_sessions。
	var newAcc models.Account
	if err := conn.First(&newAcc, 1).Error; err != nil || newAcc.CreatedAt != accCreatedSec*1000 {
		t.Fatalf("accounts 恢复异常：%+v err=%v", newAcc, err)
	}
	newAccIdentity := models.EmbyAccountIdentity(newAcc)
	var newRoot models.SyncPath
	if err := conn.First(&newRoot, 1).Error; err != nil || newRoot.CreatedAt != rootCreatedSec*1000 {
		t.Fatalf("sync_paths 恢复异常：%+v err=%v", newRoot, err)
	}
	newAutoRootIdentity := models.EmbyAutoRootIdentity(newRoot, newAccIdentity)
	var newRootEv models.SyncRootEvidence
	if err := conn.First(&newRootEv, 1).Error; err != nil || newRootEv.AccountIdentity != newAccIdentity || newRootEv.ObservedAt != rootEvObsSec*1000 {
		t.Fatalf("sync_root_evidences 恢复身份未升级：%+v want=%s err=%v", newRootEv, newAccIdentity, err)
	}
	var sync1, sync2 models.Sync
	if err := conn.First(&sync1, 1).Error; err != nil || sync1.LedgerFinishedAt != nil || sync1.NetFileDurationMs == nil || *sync1.NetFileDurationMs != 550 {
		t.Fatalf("syncs #1 恢复异常：%+v err=%v", sync1, err)
	}
	if err := conn.First(&sync2, 2).Error; err != nil || sync2.LedgerFinishedAt == nil || *sync2.LedgerFinishedAt != ledgerDoneSec*1000 {
		t.Fatalf("syncs #2 ledger_finished_at 恢复异常：%+v err=%v", sync2, err)
	}
	var upTask models.DbUploadTask
	if err := conn.First(&upTask, 1).Error; err != nil || upTask.LocalMtime != 1700000800987 || upTask.LocalMtimeNs != uploadMtimeNs {
		t.Fatalf("upload_tasks 恢复异常：%+v err=%v", upTask, err)
	}
	var upSess models.UploadSession
	if err := conn.First(&upSess, 1).Error; err != nil || upSess.LocalMtime != 1700000800987 || upSess.LocalSignature != "4096:1700000800987:sha1hex:pre123" {
		t.Fatalf("upload_sessions local_signature 恢复异常：%+v err=%v", upSess, err)
	}

	var sf1, sf2, sf3 models.SyncFile
	if err := conn.First(&sf1, 1).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.First(&sf2, 2).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.First(&sf3, 3).Error; err != nil {
		t.Fatal(err)
	}

	sameFrozenEvidence := func(current, frozen models.EmbyItemEvidence, kind models.MediaServerType) bool {
		if kind.Validate() != nil || current.MediaServerType != kind {
			return false
		}
		frozen.MediaServerType = kind
		return current == frozen
	}

	for _, s := range seeds {
		var cfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", s.kind).First(&cfg).Error; err != nil {
			t.Fatal(err)
		}
		wantServerKey := models.EmbyServerConfigIdentity(&cfg)
		wantConfigKey := models.EmbyConfigIdentity(&cfg)

		var ev models.EmbyItemEvidence
		if err := conn.First(&ev, s.evID).Error; err != nil {
			t.Fatal(err)
		}
		if ev.CreatedAt != evCreatedSec*1000 || ev.UpdatedAt != evUpdatedSec*1000 ||
			ev.ServerConfigKey != wantServerKey || ev.ConfigKey != wantConfigKey {
			t.Fatalf("%s restored evidence columns mismatch: %+v", s.kind, ev)
		}

		var evItem models.EmbyMediaItem
		if err := json.Unmarshal([]byte(ev.ItemJSON), &evItem); err != nil || evItem.ItemIdInt != bigIntPrecision || evItem.Generation != bigIntPrecision {
			t.Fatalf("%s restored evidence item_json mismatch: %+v err=%v", s.kind, evItem, err)
		}
		var evSources []models.EmbySnapshotSource
		if err := json.Unmarshal([]byte(ev.SourcesJSON), &evSources); err != nil || len(evSources) != 1 ||
			evSources[0].AccountIdentity != newAccIdentity || evSources[0].Reference.AutoRootIdentity != newAutoRootIdentity {
			t.Fatalf("%s restored evidence sources_json mismatch: %+v err=%v", s.kind, evSources, err)
		}
		var evFiles []models.EmbyFrozenFile
		if err := json.Unmarshal([]byte(ev.FilesJSON), &evFiles); err != nil || len(evFiles) != 1 || !models.EmbyFrozenMatchesLedger(evFiles[0], sf1) {
			t.Fatalf("%s restored evidence files_json failed EmbyFrozenMatchesLedger: %+v err=%v", s.kind, evFiles, err)
		}
		var evMeta models.EmbyMetadataEnvelope
		if err := json.Unmarshal([]byte(ev.SidecarsJSON), &evMeta); err != nil || evMeta.Version != 2 ||
			len(evMeta.DirectoryScopes) != 1 || len(evMeta.ExclusiveFiles) != 1 || len(evMeta.ScopedFiles) != 1 ||
			!models.EmbyFrozenMatchesLedger(evMeta.ExclusiveFiles[0], sf2) || !models.EmbyFrozenMatchesLedger(evMeta.ScopedFiles[0].File, sf3) {
			t.Fatalf("%s restored evidence sidecars_json v2 mismatch: %+v err=%v", s.kind, evMeta, err)
		}
		newScopeKey := models.EmbyDirectoryScopeKey(evMeta.DirectoryScopes[0])
		if evMeta.ScopedFiles[0].ScopeDirectoryKey != newScopeKey {
			t.Fatalf("%s restored sidecars scoped_file scope_directory_key mismatch", s.kind)
		}

		wantIdentityKey := models.EmbySnapshotIdentityKey(evItem, evFiles, evSources)
		wantEvidenceKey := models.EmbyEvidenceKey(ev.ConfigKey, ev.ItemJSON, ev.SourcesJSON, ev.FilesJSON, ev.SidecarsJSON)
		if ev.IdentityKey == s.oldIdentityKey || ev.IdentityKey != wantIdentityKey || ev.EvidenceKey == s.oldEvidenceKey || ev.EvidenceKey != wantEvidenceKey {
			t.Fatalf("%s restored evidence digest mismatch: identity=%s/%s evidence=%s/%s", s.kind, ev.IdentityKey, wantIdentityKey, ev.EvidenceKey, wantEvidenceKey)
		}

		var state models.EmbyItemState
		if err := conn.First(&state, s.stateID).Error; err != nil || state.IdentityKey != wantIdentityKey {
			t.Fatalf("%s restored item_state identity_key mismatch: %+v err=%v", s.kind, state, err)
		}

		var rec models.EmbyWebhookRecord
		if err := conn.First(&rec, s.recordID).Error; err != nil || rec.ServerConfigKey != wantServerKey || rec.ObservedAt != (evCreatedSec+5)*1000 {
			t.Fatalf("%s restored webhook_record mismatch: %+v err=%v", s.kind, rec, err)
		}
		var obsRefs []models.EmbyObservedRef
		if err := json.Unmarshal([]byte(rec.ObservationJSON), &obsRefs); err != nil || len(obsRefs) != 1 || obsRefs[0].IdentityKey != wantIdentityKey {
			t.Fatalf("%s restored observation_json mismatch: %+v err=%v", s.kind, obsRefs, err)
		}

		var gotInput models.EmbyDeletionInput
		if err := json.Unmarshal([]byte(rec.InputJSON), &gotInput); err != nil {
			t.Fatal(err)
		}
		if err := gotInput.BindMediaServerType(s.kind); err != nil {
			t.Fatal(err)
		}
		if len(gotInput.Owners) != 1 || !sameFrozenEvidence(ev, gotInput.Owners[0].Evidence, s.kind) {
			t.Fatalf("%s restored input_json frozen evidence != db evidence (sameEmbyFrozenEvidence failed):\ndb=%+v\nfrozen=%+v", s.kind, ev, gotInput.Owners[0].Evidence)
		}

		wantVideoTargetKey := models.EmbyDeletionFileKey(evFiles[0])
		wantDirTargetKey := "directory:" + newScopeKey
		var gotPlan models.EmbyDeletionPlan
		if err := json.Unmarshal([]byte(rec.PlanJSON), &gotPlan); err != nil {
			t.Fatal(err)
		}
		if err := gotPlan.Input.BindMediaServerType(s.kind); err != nil {
			t.Fatal(err)
		}
		if len(gotPlan.Input.Owners) != 1 || !sameFrozenEvidence(ev, gotPlan.Input.Owners[0].Evidence, s.kind) {
			t.Fatalf("%s restored plan_json frozen evidence != db evidence", s.kind)
		}
		if len(gotPlan.Targets) != 2 ||
			gotPlan.Targets[0].Key != wantVideoTargetKey || gotPlan.Targets[0].CoveredBy != wantDirTargetKey ||
			gotPlan.Targets[1].Key != wantDirTargetKey || len(gotPlan.Targets[1].CoveredKeys) != 1 || gotPlan.Targets[1].CoveredKeys[0] != wantVideoTargetKey {
			t.Fatalf("%s restored plan_json targets covered_keys/covered_by mismatch: %+v", s.kind, gotPlan.Targets)
		}

		var dbFileTgt, dbDirTgt models.EmbyWebhookTarget
		if err := conn.First(&dbFileTgt, s.fileTargetID).Error; err != nil || dbFileTgt.TargetKey != wantVideoTargetKey || dbFileTgt.ServerConfigKey != wantServerKey {
			t.Fatalf("%s restored file webhook_target mismatch: %+v err=%v", s.kind, dbFileTgt, err)
		}
		if err := conn.First(&dbDirTgt, s.dirTargetID).Error; err != nil || dbDirTgt.TargetKey != wantDirTargetKey || dbDirTgt.ServerConfigKey != wantServerKey {
			t.Fatalf("%s restored dir webhook_target mismatch: %+v err=%v", s.kind, dbDirTgt, err)
		}
	}

	var observedCount, memberCount int64
	if err := conn.Model(&models.EmbyObservedEvidenceIndex{}).Count(&observedCount).Error; err != nil || observedCount != 2 {
		t.Fatalf("rebuilt observed evidence indices count=%d err=%v, want 2", observedCount, err)
	}
	if err := conn.Model(&models.EmbyItemMembership{}).Count(&memberCount).Error; err != nil || memberCount != 2 {
		t.Fatalf("rebuilt item memberships count=%d err=%v, want 2", memberCount, err)
	}
}

func TestRestoreV74PreflightRejectsOverflowAndCorruptJSON(t *testing.T) {
	testRestoreV74PreflightRejectsOverflowAndCorruptJSON(t, setupBackupTest)
}

func testRestoreV74PreflightRejectsOverflowAndCorruptJSON(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()

	const (
		posOverflowSec int64 = 9223372036854776
		negOverflowSec int64 = -9223372036854776
		overflowMiB    int64 = 8796093022208
	)

	cases := []struct {
		name string
		rows map[string][]map[string]any
	}{
		{
			name: "timestamp_positive_overflow",
			rows: map[string][]map[string]any{
				"sync_files": {{"id": int64(1), "source_type": "115", "file_id": "f1", "m_time": posOverflowSec}},
			},
		},
		{
			name: "timestamp_negative_overflow",
			rows: map[string][]map[string]any{
				"syncs": {{"id": int64(1), "finish_at": negOverflowSec, "ledger_status": nil, "ledger_finished_at": nil, "scan_result": nil}},
			},
		},
		{
			name: "settings_size_overflow",
			rows: map[string][]map[string]any{
				"settings": {{"id": int64(1), "min_video_size": overflowMiB}},
			},
		},
		{
			name: "sync_paths_size_overflow",
			rows: map[string][]map[string]any{
				"sync_paths": {{"id": int64(1), "base_cid": "c1", "source_type": "115", "min_video_size": overflowMiB}},
			},
		},
		{
			name: "scrape_paths_size_overflow",
			rows: map[string][]map[string]any{
				"scrape_paths": {{"id": int64(1), "min_video_file_size": overflowMiB}},
			},
		},
		{
			name: "corrupt_sync_scan_result_json",
			rows: map[string][]map[string]any{
				"syncs": {{"id": int64(1), "ledger_status": nil, "ledger_finished_at": nil, "scan_result": "{broken-scan-result"}},
			},
		},
		{
			name: "corrupt_evidence_files_json",
			rows: map[string][]map[string]any{
				"emby_item_evidences": {{
					"id": int64(1), "media_server_type": "emby", "server_id": "s1", "item_id": "101",
					"item_json": `{"item_id":"101"}`, "sources_json": "[]", "files_json": "{broken-files", "sidecars_json": "{}",
				}},
			},
		},
		{
			name: "corrupt_evidence_sidecars_json",
			rows: map[string][]map[string]any{
				"emby_item_evidences": {{
					"id": int64(1), "media_server_type": "emby", "server_id": "s1", "item_id": "101",
					"item_json": `{"item_id":"101"}`, "sources_json": "[]", "files_json": "[]", "sidecars_json": "{broken-sidecars",
				}},
			},
		},
		{
			name: "corrupt_webhook_input_json",
			rows: map[string][]map[string]any{
				"emby_webhook_records": {{
					"id": int64(1), "media_server_type": "emby", "server_id": "s1", "item_id": "101",
					"input_json": "{broken-input", "plan_json": "", "observation_json": "",
				}},
			},
		},
		{
			name: "corrupt_webhook_plan_json",
			rows: map[string][]map[string]any{
				"emby_webhook_records": {{
					"id": int64(1), "media_server_type": "emby", "server_id": "s1", "item_id": "101",
					"input_json": "", "plan_json": "{broken-plan", "observation_json": "",
				}},
			},
		},
		{
			name: "corrupt_webhook_target_json",
			rows: map[string][]map[string]any{
				"emby_webhook_targets": {{
					"id": int64(1), "record_id": int64(1), "target_key": "tk-1", "server_id": "s1",
					"target_json": "{broken-target", "outcome": "unresolved",
				}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			registered := models.AllTables
			conn := setup(t)
			models.AllTables = registered
			if err := conn.AutoMigrate(registered...); err != nil {
				t.Fatal(err)
			}
			if err := conn.Create(&models.Account{
				BaseModel:  models.BaseModel{ID: 1},
				Name:       "target-anchor",
				SourceType: models.SourceType115,
				UserId:     "target-anchor-uid",
			}).Error; err != nil {
				t.Fatal(err)
			}

			dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, tc.rows)
			archive := filepath.Join(t.TempDir(), "v74-invalid-"+tc.name+".zip")
			if err := helpers.ZipDir(dir, archive); err != nil {
				t.Fatal(err)
			}

			enteredMaintenance := false
			beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
				enteredMaintenance = true
				return &restoreMaintenance{database: conn}, nil
			}

			err := Restore(archive)
			result := GetRunningResult()
			if !errors.Is(err, ErrArchiveInvalid) || enteredMaintenance || result.RestoreOutcome != "not_started" {
				t.Fatalf("case %s expected preflight ErrArchiveInvalid with not_started before maintenance: err=%v entered=%t result=%+v",
					tc.name, err, enteredMaintenance, result)
			}

			var anchor models.Account
			if err := conn.First(&anchor, 1).Error; err != nil || anchor.Name != "target-anchor" {
				t.Fatalf("target DB anchor row mutated on preflight rejection: %+v err=%v", anchor, err)
			}
		})
	}
}

func TestRestoreV74UploadSubsecondMtimeRecovery(t *testing.T) {
	testRestoreV74UploadSubsecondMtimeRecovery(t, setupBackupTest)
}

func testRestoreV74UploadSubsecondMtimeRecovery(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	registered := models.AllTables
	conn := setup(t)
	models.AllTables = registered
	if err := conn.AutoMigrate(registered...); err != nil {
		t.Fatal(err)
	}

	const (
		v74Sec         int64 = 1700000100
		baseMtimeSec   int64 = 1700000800
		subsecMtimeNs  int64 = 1700000800456789000
		wantExactMs    int64 = 1700000800456
		diffSecMtimeNs int64 = 1700000801456789000
		fileSize       int64 = 1024
	)
	sourceFingerprint := models.BuildDirectoryUploadSourceFingerprint(fileSize, subsecMtimeNs)

	rows := map[string][]map[string]any{
		"migrator": {{
			"id": int64(1), "created_at": v74Sec, "updated_at": v74Sec, "version_code": int64(74),
		}},
		"account": {{
			"id": int64(1), "created_at": v74Sec, "updated_at": v74Sec,
			"name": "acc-subsec", "source_type": "115", "user_id": "uid-subsec",
		}},
		"db_upload_tasks": {
			{
				"id": int64(1), "created_at": v74Sec, "updated_at": v74Sec,
				"account_id": int64(1), "source_type": "115", "source": string(models.UploadSourceDirectoryMonitor),
				"local_full_path": "/watch/movie.nfo", "remote_full_path": "/media/movie.nfo", "file_name": "movie.nfo",
				"file_size": fileSize, "local_mtime": baseMtimeSec, "local_mtime_ns": subsecMtimeNs,
				"source_fingerprint": sourceFingerprint,
			},
			{
				"id": int64(2), "created_at": v74Sec, "updated_at": v74Sec,
				"account_id": int64(1), "source_type": "115", "source": string(models.UploadSourceDirectoryMonitor),
				"local_full_path": "/watch/zero_sess.mkv", "remote_full_path": "/media/zero_sess.mkv", "file_name": "zero_sess.mkv",
				"file_size": fileSize, "local_mtime": baseMtimeSec, "local_mtime_ns": subsecMtimeNs,
			},
			{
				"id": int64(3), "created_at": v74Sec, "updated_at": v74Sec,
				"account_id": int64(1), "source_type": "115", "source": string(models.UploadSourceDirectoryMonitor),
				"local_full_path": "/watch/diff_sec.mkv", "remote_full_path": "/media/diff_sec.mkv", "file_name": "diff_sec.mkv",
				"file_size": fileSize, "local_mtime": baseMtimeSec, "local_mtime_ns": diffSecMtimeNs,
			},
		},
		"upload_sessions": {
			{
				"id": int64(1), "created_at": v74Sec, "updated_at": v74Sec,
				"upload_task_id": int64(1), "account_id": int64(1), "upload_id": "up-subsec-1",
				"file_size": fileSize, "local_mtime": baseMtimeSec, "file_sha1": "aabbcc112233", "preid": "pre456",
				"local_signature": "1024:1700000800:aabbcc112233:pre456",
			},
			{
				"id": int64(2), "created_at": v74Sec, "updated_at": v74Sec,
				"upload_task_id": int64(2), "account_id": int64(1), "upload_id": "up-zero-2",
				"file_size": fileSize, "local_mtime": int64(0), "file_sha1": "zero1122", "preid": "pre0",
				"local_signature": "1024:1700000800:zero1122:pre0",
			},
			{
				"id": int64(3), "created_at": v74Sec, "updated_at": v74Sec,
				"upload_task_id": int64(3), "account_id": int64(1), "upload_id": "up-diff-3",
				"file_size": fileSize, "local_mtime": baseMtimeSec, "file_sha1": "diff1122", "preid": "prediff",
				"local_signature": "1024:1700000800:diff1122:prediff",
			},
		},
	}

	dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, rows)
	archive := filepath.Join(t.TempDir(), "v74-upload-subsec-recovery.zip")
	if err := helpers.ZipDir(dir, archive); err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err != nil {
		t.Fatalf("v74 亚秒恢复测试归档恢复失败：%v", err)
	}

	var task1 models.DbUploadTask
	if err := conn.First(&task1, 1).Error; err != nil || task1.LocalMtime != wantExactMs || task1.LocalMtimeNs != subsecMtimeNs || task1.SourceFingerprint != sourceFingerprint {
		t.Fatalf("upload_tasks #1 恢复异常：%+v err=%v", task1, err)
	}
	var sess1 models.UploadSession
	wantSess1Sig := "1024:1700000800456:aabbcc112233:pre456"
	if err := conn.First(&sess1, 1).Error; err != nil || sess1.LocalMtime != wantExactMs || sess1.LocalSignature != wantSess1Sig {
		t.Fatalf("upload_sessions #1 恢复异常：%+v err=%v", sess1, err)
	}
	var sess2 models.UploadSession
	if err := conn.First(&sess2, 2).Error; err != nil || sess2.LocalMtime != 0 || sess2.LocalSignature != "1024:1700000800:zero1122:pre0" {
		t.Fatalf("upload_sessions #2 local_mtime=0 边界签名被错误改写：%+v err=%v", sess2, err)
	}
	var task3 models.DbUploadTask
	if err := conn.First(&task3, 3).Error; err != nil || task3.LocalMtime != baseMtimeSec*1000 || task3.LocalMtimeNs != diffSecMtimeNs {
		t.Fatalf("upload_tasks #3 跨秒 local_mtime_ns 不应覆盖整秒放大值：%+v err=%v", task3, err)
	}
	var sess3 models.UploadSession
	if err := conn.First(&sess3, 3).Error; err != nil || sess3.LocalMtime != baseMtimeSec*1000 || sess3.LocalSignature != "1024:1700000800000:diff1122:prediff" {
		t.Fatalf("upload_sessions #3 跨秒不应误改：%+v err=%v", sess3, err)
	}
}

func TestRestoreStrmWebhookRequestsCompatibility(t *testing.T) {
	testRestoreStrmWebhookRequestsCompatibility(t, setupBackupTest)
}

func testRestoreStrmWebhookRequestsCompatibility(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()

	assertPartialUniqueIndexBehavior := func(t *testing.T, conn *gorm.DB) {
		t.Helper()
		if !conn.Migrator().HasTable(&models.StrmWebhookRequest{}) {
			t.Fatal("strm_webhook_requests 表不存在")
		}
		if !conn.Migrator().HasIndex(&models.StrmWebhookRequest{}, "idx_strm_webhook_requests_idem_hash") {
			t.Fatal("strm_webhook_requests 缺少部分唯一索引 idx_strm_webhook_requests_idem_hash")
		}
		// 两条空 idempotency_hash 记录必须允许并存（部分唯一索引 WHERE idempotency_hash <> ''）。
		for i := range 2 {
			rec := models.StrmWebhookRequest{
				RequestId:       fmt.Sprintf("empty-idem-%d", i+1),
				IdempotencyHash: "",
				Scope:           "single",
				TaskIdsJson:     "[]",
			}
			if err := conn.Create(&rec).Error; err != nil {
				t.Fatalf("空 idempotency_hash 记录 #%d 应允许插入：%v", i+1, err)
			}
		}
		// 两条相同非空 idempotency_hash 记录必须被唯一索引拒绝。
		first := models.StrmWebhookRequest{
			RequestId:       "dup-idem-1",
			IdempotencyHash: "unique-idem-hash-check",
			Scope:           "single",
			TaskIdsJson:     "[]",
		}
		if err := conn.Create(&first).Error; err != nil {
			t.Fatalf("首条非空 idempotency_hash 插入失败：%v", err)
		}
		second := models.StrmWebhookRequest{
			RequestId:       "dup-idem-2",
			IdempotencyHash: "unique-idem-hash-check",
			Scope:           "single",
			TaskIdsJson:     "[]",
		}
		if err := conn.Create(&second).Error; err == nil {
			t.Fatal("重复非空 idempotency_hash 应被 idx_strm_webhook_requests_idem_hash 拒绝")
		}
	}

	t.Run("v74_full_restore_clears_stale_receipts_and_prevents_collision", func(t *testing.T) {
		registered := models.AllTables
		conn := setup(t)
		models.AllTables = registered
		if err := conn.AutoMigrate(registered...); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.StrmGenerationTask{
			BaseModel:   models.BaseModel{ID: 1},
			SyncPathId:  1,
			AccountId:   1,
			Status:      models.StrmGenerationStatusPending,
			RequestHash: "target-stale-task",
		}).Error; err != nil {
			t.Fatal(err)
		}
		staleReceipt := models.StrmWebhookRequest{
			RequestId:       "stale-req-1",
			IdempotencyHash: "idem-collision-hash",
			Scope:           "single",
			SyncPathId:      1,
			AccountId:       1,
			ParentTaskId:    1,
			TaskIdsJson:     "[1]",
		}
		if err := conn.Create(&staleReceipt).Error; err != nil {
			t.Fatal(err)
		}

		dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, map[string][]map[string]any{
			"strm_generation_tasks": {{
				"id": int64(1), "sync_path_id": int64(1), "account_id": int64(1),
				"status": string(models.StrmGenerationStatusPending), "request_hash": "restored-v74-task",
			}},
		})
		archive := filepath.Join(t.TempDir(), "v74-full-webhook-clear.zip")
		if err := helpers.ZipDir(dir, archive); err != nil {
			t.Fatal(err)
		}
		if err := Restore(archive); err != nil {
			t.Fatalf("v74 全量恢复失败：%v", err)
		}

		var count int64
		if err := conn.Model(&models.StrmWebhookRequest{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("v74 全量恢复后旧 strm_webhook_requests 脏回执未清空：count=%d err=%v", count, err)
		}
		// 恢复后的新任务 ID=1 不应与旧幂等键发生碰撞，且后续同幂等键绑定应正常复用。
		bound, reused, err := models.BindStrmWebhookRequest(conn, &models.StrmWebhookRequest{
			RequestId:       "fresh-req-1",
			IdempotencyHash: "idem-collision-hash",
			Scope:           "single",
			SyncPathId:      1,
			AccountId:       1,
			ParentTaskId:    1,
			TaskIdsJson:     "[1]",
		})
		if err != nil || reused || bound == nil || bound.RequestId != "fresh-req-1" {
			t.Fatalf("恢复后首次绑定旧幂等键不应碰撞：bound=%+v reused=%t err=%v", bound, reused, err)
		}
		dup, reused, err := models.BindStrmWebhookRequest(conn, &models.StrmWebhookRequest{
			RequestId:       "fresh-req-2",
			IdempotencyHash: "idem-collision-hash",
			Scope:           "single",
			SyncPathId:      1,
			AccountId:       1,
			ParentTaskId:    1,
			TaskIdsJson:     "[1]",
		})
		if err != nil || !reused || dup == nil || dup.RequestId != "fresh-req-1" {
			t.Fatalf("部分唯一索引未按预期复用活跃幂等键：dup=%+v reused=%t err=%v", dup, reused, err)
		}
		assertPartialUniqueIndexBehavior(t, conn)
	})

	for _, archiveKind := range []string{"v74_full_logical", "v74_partial_settings"} {
		t.Run("empty_db_"+archiveKind, func(t *testing.T) {
			registered := models.AllTables
			conn := setup(t)
			models.AllTables = registered
			// 清理 setupBackupTest 预建的辅助表，模拟未执行 InitDB 的全新空库。
			for _, tbl := range []any{&backupTestItem{}, &backupOtherTestItem{}, &models.BackupRecord{}, &models.BackupConfig{}, &models.Migrator{}, &models.StrmWebhookRequest{}} {
				if conn.Migrator().HasTable(tbl) {
					if err := conn.Migrator().DropTable(tbl); err != nil {
						t.Fatal(err)
					}
				}
			}
			if conn.Migrator().HasTable(&models.StrmWebhookRequest{}) {
				t.Fatal("前置条件失败：空库不应存在 strm_webhook_requests")
			}

			var archive string
			if archiveKind == "v74_full_logical" {
				dir, _ := writeHistoricalV74LogicalDir(t, conn, 74, map[string][]map[string]any{})
				archive = filepath.Join(t.TempDir(), "v74-empty-db.zip")
				if err := helpers.ZipDir(dir, archive); err != nil {
					t.Fatal(err)
				}
			} else {
				models.AllTables = []any{&models.Migrator{}, &models.Settings{}, &models.StrmWebhookRequest{}}
				archive = writeBackupArchive(t, map[string]string{
					"Migrator.json": `{"id":1,"version_code":74}` + "\n",
					"Settings.json": `{"id":1,"strm_base_url":"http://empty.invalid"}` + "\n",
				}, zip.Deflate)
			}

			if err := Restore(archive); err != nil {
				t.Fatalf("向空库恢复 %s 失败：%v", archiveKind, err)
			}
			var mig models.Migrator
			if err := conn.First(&mig).Error; err != nil || mig.SchemaVersion != models.MaxVersionCode {
				t.Fatalf("空库恢复后版本未推进到 %d：%+v err=%v", models.MaxVersionCode, mig, err)
			}
			assertPartialUniqueIndexBehavior(t, conn)
		})
	}

	t.Run("v74_unrelated_partial_restore_preserves_existing_receipts", func(t *testing.T) {
		registered := models.AllTables
		conn := setup(t)
		models.AllTables = registered
		if err := conn.AutoMigrate(registered...); err != nil {
			t.Fatal(err)
		}
		validReceipt := models.StrmWebhookRequest{
			RequestId:       "keep-valid-req",
			IdempotencyHash: "keep-valid-idem",
			Scope:           "single",
			SyncPathId:      9,
			AccountId:       3,
			ParentTaskId:    88,
			TaskIdsJson:     "[88]",
			SnapshotJson:    `{"ok":true}`,
		}
		if err := conn.Create(&validReceipt).Error; err != nil {
			t.Fatal(err)
		}
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json": `{"id":1,"version_code":74}` + "\n",
			"Settings.json": `{"id":1,"strm_base_url":"http://settings-only.invalid"}` + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("无关局部 v74 恢复失败：%v", err)
		}
		var got models.StrmWebhookRequest
		if err := conn.Where("request_id = ?", "keep-valid-req").First(&got).Error; err != nil {
			t.Fatalf("无关局部 v74 恢复不应清空既有合法回执：%v", err)
		}
		if got.IdempotencyHash != validReceipt.IdempotencyHash || got.ParentTaskId != 88 || got.SnapshotJson != `{"ok":true}` {
			t.Fatalf("既有合法回执被意外修改：%+v", got)
		}
	})

	for _, dep := range []struct {
		name  string
		files map[string]string
	}{
		{
			name: "strm_generation_tasks",
			files: map[string]string{
				"Migrator.json":           `{"id":1,"version_code":74}` + "\n",
				"StrmGenerationTask.json": `{"id":1,"status":"pending","request_hash":"r1"}` + "\n",
			},
		},
		{
			name: "sync_paths",
			files: map[string]string{
				"Migrator.json":         `{"id":1,"version_code":74}` + "\n",
				"SyncPath.json":         `{"id":1,"account_id":1,"source_type":"115","base_cid":"root"}` + "\n",
				"SyncRootEvidence.json": "",
			},
		},
		{
			name: "directory_upload_rules",
			files: map[string]string{
				"Migrator.json":            `{"id":1,"version_code":74}` + "\n",
				"DirectoryUploadRule.json": `{"id":1,"sync_path_id":0,"account_id":1,"monitor_path":"/watch","remote_root_path":"/media"}` + "\n",
			},
		},
		{
			name: "accounts",
			files: map[string]string{
				"Migrator.json":         `{"id":1,"version_code":74}` + "\n",
				"Account.json":          `{"id":1,"name":"acc-1","source_type":"115","user_id":"u-1"}` + "\n",
				"SyncRootEvidence.json": "",
			},
		},
	} {
		t.Run("v74_partial_replacing_"+dep.name+"_clears_stale_receipts", func(t *testing.T) {
			registered := models.AllTables
			conn := setup(t)
			models.AllTables = registered
			if err := conn.AutoMigrate(registered...); err != nil {
				t.Fatal(err)
			}
			if err := conn.Create(&models.StrmWebhookRequest{
				RequestId:       "stale-" + dep.name,
				IdempotencyHash: "stale-idem-" + dep.name,
				Scope:           "single",
				TaskIdsJson:     "[1]",
			}).Error; err != nil {
				t.Fatal(err)
			}
			archive := writeBackupArchive(t, dep.files, zip.Deflate)
			if err := Restore(archive); err != nil {
				t.Fatalf("v74 局部替换 %s 恢复失败：%v", dep.name, err)
			}
			var count int64
			if err := conn.Model(&models.StrmWebhookRequest{}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("v74 局部替换 %s 后未清空旧回执：count=%d err=%v", dep.name, count, err)
			}
			if !conn.Migrator().HasIndex(&models.StrmWebhookRequest{}, "idx_strm_webhook_requests_idem_hash") {
				t.Fatalf("v74 局部替换 %s 后缺少部分唯一索引", dep.name)
			}
		})
	}

	for _, dep := range []struct {
		name  string
		files map[string]string
	}{
		{
			name: "strm_generation_tasks",
			files: map[string]string{
				"Migrator.json":           `{"id":1,"schema_version":75}` + "\n",
				"StrmGenerationTask.json": `{"id":1,"status":"pending","request_hash":"v75-r1"}` + "\n",
			},
		},
		{
			name: "sync_paths",
			files: map[string]string{
				"Migrator.json":         `{"id":1,"schema_version":75}` + "\n",
				"SyncPath.json":         `{"id":1,"account_id":1,"source_type":"115","remote_root_id":"root"}` + "\n",
				"SyncRootEvidence.json": "",
			},
		},
		{
			name: "directory_upload_rules",
			files: map[string]string{
				"Migrator.json":            `{"id":1,"schema_version":75}` + "\n",
				"DirectoryUploadRule.json": `{"id":1,"account_id":1,"source_type":"115","monitor_path":"/watch","remote_root_path":"/media"}` + "\n",
			},
		},
		{
			name: "accounts",
			files: map[string]string{
				"Migrator.json":         `{"id":1,"schema_version":75}` + "\n",
				"Account.json":          `{"id":1,"name":"acc-v75","source_type":"115","provider_user_id":"u-v75"}` + "\n",
				"SyncRootEvidence.json": "",
			},
		},
	} {
		for _, stage := range []string{"preflight", "after_maintenance"} {
			t.Run("legacy_v75_missing_webhook_requests_"+dep.name+"_"+stage, func(t *testing.T) {
				registered := models.AllTables
				conn := setup(t)
				models.AllTables = registered
				if err := conn.AutoMigrate(registered...); err != nil {
					t.Fatal(err)
				}
				existingReceipt := models.StrmWebhookRequest{
					RequestId:       "v75-existing-req",
					IdempotencyHash: "v75-existing-idem",
					Scope:           "single",
					ParentTaskId:    99,
					TaskIdsJson:     "[99]",
				}
				if stage == "preflight" {
					if err := conn.Create(&existingReceipt).Error; err != nil {
						t.Fatal(err)
					}
				} else {
					if err := conn.Migrator().DropTable(&models.StrmWebhookRequest{}); err != nil {
						t.Fatal(err)
					}
				}

				entered := false
				beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
					entered = true
					if stage == "after_maintenance" {
						if err := conn.AutoMigrate(&models.StrmWebhookRequest{}); err != nil {
							return nil, err
						}
						if err := conn.Create(&existingReceipt).Error; err != nil {
							return nil, err
						}
					}
					return &restoreMaintenance{database: conn}, nil
				}

				archive := writeBackupArchive(t, dep.files, zip.Deflate)
				err := Restore(archive)
				if !errors.Is(err, ErrArchiveUnsupported) || !strings.Contains(err.Error(), "strm_webhook_requests") {
					t.Fatalf("v75 无清单局部归档缺少 StrmWebhookRequest.json 应报 ErrArchiveUnsupported，实际：%v", err)
				}
				wantOutcome := "not_started"
				if stage == "after_maintenance" {
					wantOutcome = "rolled_back"
				}
				if entered != (stage == "after_maintenance") || GetRunningResult().RestoreOutcome != wantOutcome {
					t.Fatalf("依赖检查触发边界错误：entered=%t result=%+v", entered, GetRunningResult())
				}
				var kept models.StrmWebhookRequest
				if err := conn.Where("request_id = ?", "v75-existing-req").First(&kept).Error; err != nil {
					t.Fatalf("拒绝恢复后目标回执应完好保留：%v", err)
				}
			})
		}
	}

	t.Run("legacy_v75_with_webhook_requests_restores_intact", func(t *testing.T) {
		registered := models.AllTables
		conn := setup(t)
		models.AllTables = registered
		if err := conn.AutoMigrate(registered...); err != nil {
			t.Fatal(err)
		}
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":           `{"id":1,"schema_version":75}` + "\n",
			"StrmGenerationTask.json": `{"id":5,"status":"pending","request_hash":"v75-ok"}` + "\n",
			"StrmWebhookRequest.json": `{"id":8,"request_id":"v75-legacy-req","idempotency_hash":"v75-legacy-idem","scope":"single","parent_task_id":5,"task_ids_json":"[5]"}` + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("携带 StrmWebhookRequest.json 的 v75 无清单归档应恢复成功：%v", err)
		}
		var got models.StrmWebhookRequest
		if err := conn.First(&got, 8).Error; err != nil || got.RequestId != "v75-legacy-req" || got.ParentTaskId != 5 {
			t.Fatalf("v75 无清单恢复回执不符：%+v err=%v", got, err)
		}
	})

	t.Run("legacy_v75_unrelated_partial_preserves_existing_receipts", func(t *testing.T) {
		registered := models.AllTables
		conn := setup(t)
		models.AllTables = registered
		if err := conn.AutoMigrate(registered...); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.StrmWebhookRequest{
			RequestId:       "v75-keep-unrelated",
			IdempotencyHash: "v75-keep-unrelated-idem",
			Scope:           "single",
			ParentTaskId:    77,
			TaskIdsJson:     "[77]",
		}).Error; err != nil {
			t.Fatal(err)
		}
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json": `{"id":1,"schema_version":75}` + "\n",
			"Settings.json": `{"id":1,"strm_base_url":"http://v75-settings.invalid"}` + "\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("v75 无清单无关局部恢复失败：%v", err)
		}
		var kept models.StrmWebhookRequest
		if err := conn.Where("request_id = ?", "v75-keep-unrelated").First(&kept).Error; err != nil || kept.ParentTaskId != 77 {
			t.Fatalf("v75 无清单无关局部恢复不应破坏既有回执：%+v err=%v", kept, err)
		}
	})

	t.Run("v75_native_backup_restores_webhook_requests_intact", func(t *testing.T) {
		registered := models.AllTables
		conn := setup(t)
		models.AllTables = registered
		if err := conn.AutoMigrate(registered...); err != nil {
			t.Fatal(err)
		}
		if err := conn.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: models.MaxVersionCode}).Error; err != nil {
			t.Fatal(err)
		}
		ruleID := uint(7)
		rec1 := models.StrmWebhookRequest{
			BaseModel:             models.BaseModel{ID: 11, CreatedAt: 1700001000123, UpdatedAt: 1700002000456},
			RequestId:             "native-req-1",
			IdempotencyHash:       "native-idem-hash-1",
			Scope:                 "batch",
			SyncPathId:            3,
			DirectoryUploadRuleId: &ruleID,
			AccountId:             5,
			DownloadMeta:          true,
			RefreshEmby:           true,
			ContentHash:           "content-sha-1",
			ParentTaskId:          101,
			TaskIdsJson:           "[101,102]",
			SnapshotJson:          `{"accepted":2}`,
		}
		rec2 := models.StrmWebhookRequest{
			BaseModel:       models.BaseModel{ID: 12, CreatedAt: 1700003000123, UpdatedAt: 1700004000456},
			RequestId:       "native-req-2",
			IdempotencyHash: "",
			Scope:           "single",
			ParentTaskId:    103,
			TaskIdsJson:     "[103]",
			SnapshotJson:    `{"accepted":1}`,
		}
		if err := conn.Create(&rec1).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&rec2).Error; err != nil {
			t.Fatal(err)
		}

		archive := logicalArchiveForRestore(t, conn)
		if err := conn.Where("1 = 1").Delete(&models.StrmWebhookRequest{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := Restore(archive); err != nil {
			t.Fatalf("v75 原生清单备份恢复失败：%v", err)
		}
		var rows []models.StrmWebhookRequest
		if err := conn.Order("id ASC").Find(&rows).Error; err != nil || len(rows) != 2 {
			t.Fatalf("v75 原生备份恢复后 strm_webhook_requests 行数不符：len=%d err=%v", len(rows), err)
		}
		if rows[0].ID != 11 || rows[0].RequestId != "native-req-1" || rows[0].IdempotencyHash != "native-idem-hash-1" ||
			rows[0].DirectoryUploadRuleId == nil || *rows[0].DirectoryUploadRuleId != ruleID ||
			!rows[0].DownloadMeta || !rows[0].RefreshEmby || rows[0].ContentHash != "content-sha-1" ||
			rows[0].ParentTaskId != 101 || rows[0].TaskIdsJson != "[101,102]" || rows[0].SnapshotJson != `{"accepted":2}` ||
			rows[0].CreatedAt != 1700001000123 || rows[0].UpdatedAt != 1700002000456 {
			t.Fatalf("v75 原生备份恢复首条回执字段不符：%+v", rows[0])
		}
		if rows[1].ID != 12 || rows[1].RequestId != "native-req-2" || rows[1].IdempotencyHash != "" || rows[1].ParentTaskId != 103 {
			t.Fatalf("v75 原生备份恢复次条回执字段不符：%+v", rows[1])
		}
		assertPartialUniqueIndexBehavior(t, conn)
	})
}

func TestRestoreV74PartialMediaServerConfigConcurrentMutation(t *testing.T) {
	testRestoreV74PartialMediaServerConfigConcurrentMutation(t, setupBackupTest)
}

func testRestoreV74PartialMediaServerConfigConcurrentMutation(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()

	setupTarget := func(t *testing.T) *gorm.DB {
		t.Helper()
		conn := setup(t)
		models.AllTables = []any{
			&models.Migrator{},
			&models.MediaServerConfig{},
			&models.EmbyIndexState{},
			&models.EmbyItemEvidence{},
			&models.EmbyWebhookRecord{},
			&models.EmbyWebhookTarget{},
		}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		if err := conn.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: models.MaxVersionCode}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&[]models.MediaServerConfig{
			{
				BaseModel:       models.BaseModel{ID: 1, CreatedAt: 1700000100000, UpdatedAt: 1700000100000},
				MediaServerType: models.MediaServerJellyfin,
				ServerURL:       "http://jf.before.invalid",
				APIKey:          "jf-before-key",
				Enabled:         false,
				SyncEnabled:     false,
			},
			{
				BaseModel:       models.BaseModel{ID: 2, CreatedAt: 1700000200000, UpdatedAt: 1700000200000},
				MediaServerType: models.MediaServerEmby,
				ServerURL:       "http://emby.before.invalid",
				APIKey:          "emby-before-key",
				Enabled:         true,
				SyncEnabled:     true,
			},
		}).Error; err != nil {
			t.Fatal(err)
		}
		return conn
	}

	t.Run("emby_only_recomputes_id_avoidance_and_key_rewrites_after_concurrent_jellyfin_update", func(t *testing.T) {
		conn := setupTarget(t)
		const (
			embyURL       = "http://emby.archive.invalid:8096"
			embyKey       = "emby-archive-key"
			jfNewCreated  = int64(1700001111222)
			jfNewUpdated  = int64(1700002222333)
			jfNewLastSync = int64(1700003333444)
		)
		oldEmbyServerKey := models.LegacyV74EmbyServerConfigIdentity(3, embyURL, embyKey)
		oldEmbyConfigKey := models.LegacyV74EmbyConfigIdentity(3, embyURL, embyKey, 1, 1, "[]", nil)
		embyInputJSON := fmt.Sprintf(`{"server_config_key":%q,"config_key":%q}`, oldEmbyServerKey, oldEmbyConfigKey)
		embyPlanJSON := fmt.Sprintf(`{"input":{"server_config_key":%q,"config_key":%q}}`, oldEmbyServerKey, oldEmbyConfigKey)

		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json": `{"id":1,"version_code":74}` + "\n",
			"EmbyConfig.json": fmt.Sprintf(
				`{"id":3,"created_at":1700000500,"updated_at":1700000600,"enabled":true,"emby_url":%q,"emby_api_key":%q,"sync_enabled":1,"sync_all_libraries":1,"selected_libraries":"[]","path_mappings_json":"[]"}`+"\n",
				embyURL, embyKey,
			),
			"EmbyIndexState.json": fmt.Sprintf(
				`{"id":1,"media_server_type":"emby","server_id":"srv-e","server_config_key":%q,"config_key":%q,"revision":5}`+"\n",
				oldEmbyServerKey, oldEmbyConfigKey,
			),
			"EmbyItemEvidence.json": fmt.Sprintf(
				`{"id":10,"media_server_type":"emby","server_id":"srv-e","server_config_key":%q,"config_key":%q,"item_id":"item-1","generation":1,"identity_key":"id-k1","evidence_key":"ev-k1","item_json":"{}","sources_json":"[]","files_json":"[]","sidecars_json":"[]"}`+"\n",
				oldEmbyServerKey, oldEmbyConfigKey,
			),
			"EmbyWebhookRecord.json": fmt.Sprintf(
				`{"id":20,"media_server_type":"emby","event":"library.deleted","server_id":"srv-e","server_config_key":%q,"item_id":"item-1","item_type":"Movie","authorized":true,"input_json":%q,"plan_json":%q,"observation_json":"[]","status":"done"}`+"\n",
				oldEmbyServerKey, embyInputJSON, embyPlanJSON,
			),
			"EmbyWebhookTarget.json": fmt.Sprintf(
				`{"id":30,"record_id":20,"target_key":"tk-e1","server_id":"srv-e","server_config_key":%q,"target_json":"{}","outcome":"deleted"}`+"\n",
				oldEmbyServerKey,
			),
		}, zip.Deflate)

		// 模拟预检通过后、进入维护门禁前并发写入：Jellyfin 被更新并换用新 ID=3（与归档 Emby id=3 冲突）。
		beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
			if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).Delete(&models.MediaServerConfig{}).Error; err != nil {
				return nil, err
			}
			if err := conn.Create(&models.MediaServerConfig{
				BaseModel:       models.BaseModel{ID: 3, CreatedAt: jfNewCreated, UpdatedAt: jfNewUpdated},
				MediaServerType: models.MediaServerJellyfin,
				ServerURL:       "http://jf.concurrent.invalid:8096",
				APIKey:          "jf-concurrent-key",
				Enabled:         true,
				SyncEnabled:     true,
				LastSyncedAt:    jfNewLastSync,
			}).Error; err != nil {
				return nil, err
			}
			return &restoreMaintenance{database: conn}, nil
		}

		if err := Restore(archive); err != nil {
			t.Fatalf("并发修改另一侧配置后的单侧 Emby 恢复失败：%v", err)
		}

		var jfCfg, embyCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
			t.Fatalf("并发提交的 Jellyfin 配置丢失：%v", err)
		}
		if jfCfg.ID != 3 || jfCfg.ServerURL != "http://jf.concurrent.invalid:8096" || jfCfg.APIKey != "jf-concurrent-key" ||
			!jfCfg.Enabled || !jfCfg.SyncEnabled || jfCfg.CreatedAt != jfNewCreated || jfCfg.UpdatedAt != jfNewUpdated || jfCfg.LastSyncedAt != jfNewLastSync {
			t.Fatalf("恢复覆盖了预检后并发提交的 Jellyfin 配置：%+v", jfCfg)
		}
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
			t.Fatalf("归档 Emby 配置丢失：%v", err)
		}
		if embyCfg.ID != 4 || embyCfg.ServerURL != embyURL || embyCfg.APIKey != embyKey {
			t.Fatalf("Emby 未避让并发更新后的 Jellyfin ID=3：%+v", embyCfg)
		}

		wantEmbyServerKey := models.EmbyServerConfigIdentity(&embyCfg)
		wantEmbyConfigKey := models.EmbyConfigIdentity(&embyCfg)
		if wantEmbyServerKey == oldEmbyServerKey || wantEmbyConfigKey == oldEmbyConfigKey {
			t.Fatal("预期 Emby ID 3 -> 4 后配置键发生变化")
		}
		var idx models.EmbyIndexState
		if err := conn.First(&idx, 1).Error; err != nil || idx.ServerConfigKey != wantEmbyServerKey || idx.ConfigKey != wantEmbyConfigKey {
			t.Fatalf("media_server_index_states 键未按重算结果重写：%+v err=%v", idx, err)
		}
		var ev models.EmbyItemEvidence
		if err := conn.First(&ev, 10).Error; err != nil || ev.ServerConfigKey != wantEmbyServerKey || ev.ConfigKey != wantEmbyConfigKey {
			t.Fatalf("media_server_item_evidences 键未按重算结果重写：%+v err=%v", ev, err)
		}
		var rec models.EmbyWebhookRecord
		if err := conn.First(&rec, 20).Error; err != nil || rec.ServerConfigKey != wantEmbyServerKey ||
			!strings.Contains(rec.InputJSON, wantEmbyServerKey) || !strings.Contains(rec.InputJSON, wantEmbyConfigKey) ||
			!strings.Contains(rec.PlanJSON, wantEmbyServerKey) || !strings.Contains(rec.PlanJSON, wantEmbyConfigKey) {
			t.Fatalf("media_server_webhook_records 键未按重算结果重写：%+v err=%v", rec, err)
		}
		var target models.EmbyWebhookTarget
		if err := conn.First(&target, 30).Error; err != nil || target.ServerConfigKey != wantEmbyServerKey {
			t.Fatalf("media_server_webhook_targets 键未按重算结果重写：%+v err=%v", target, err)
		}
	})

	t.Run("jellyfin_only_refreshes_concurrently_modified_emby", func(t *testing.T) {
		conn := setupTarget(t)
		const (
			jfURL = "http://jf.archive.invalid:8096"
			jfKey = "jf-archive-key"
		)
		oldJFServerKey := models.LegacyV74EmbyServerConfigIdentity(5, jfURL, jfKey)
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json": `{"id":1,"version_code":74}` + "\n",
			"JellyfinConfig.json": fmt.Sprintf(
				`{"id":5,"created_at":1700000700,"updated_at":1700000800,"enabled":true,"jellyfin_url":%q,"jellyfin_api_key":%q,"sync_enabled":1}`+"\n",
				jfURL, jfKey,
			),
			"EmbyIndexState.json": fmt.Sprintf(
				`{"id":2,"media_server_type":"jellyfin","server_id":"srv-jf","server_config_key":%q,"revision":3}`+"\n",
				oldJFServerKey,
			),
		}, zip.Deflate)

		beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
			if err := conn.Where("media_server_type = ?", models.MediaServerEmby).Delete(&models.MediaServerConfig{}).Error; err != nil {
				return nil, err
			}
			if err := conn.Create(&models.MediaServerConfig{
				BaseModel:       models.BaseModel{ID: 5, CreatedAt: 1700005555000, UpdatedAt: 1700006666000},
				MediaServerType: models.MediaServerEmby,
				ServerURL:       "http://emby.concurrent.invalid:8096",
				APIKey:          "emby-concurrent-key",
				Enabled:         true,
			}).Error; err != nil {
				return nil, err
			}
			return &restoreMaintenance{database: conn}, nil
		}

		if err := Restore(archive); err != nil {
			t.Fatalf("单侧 Jellyfin 恢复失败：%v", err)
		}
		var embyCfg, jfCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
			t.Fatal(err)
		}
		if embyCfg.ID != 5 || embyCfg.ServerURL != "http://emby.concurrent.invalid:8096" || embyCfg.APIKey != "emby-concurrent-key" {
			t.Fatalf("并发修改的 Emby 配置被覆盖：%+v", embyCfg)
		}
		if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
			t.Fatal(err)
		}
		if jfCfg.ID != 6 || jfCfg.ServerURL != jfURL {
			t.Fatalf("Jellyfin 未避让并发更新后的 Emby ID=5：%+v", jfCfg)
		}
		var idx models.EmbyIndexState
		if err := conn.First(&idx, 2).Error; err != nil || idx.ServerConfigKey != models.EmbyServerConfigIdentity(&jfCfg) {
			t.Fatalf("Jellyfin 索引状态配置键未同步重写：%+v err=%v", idx, err)
		}
	})

	t.Run("empty_single_side_config_preserves_concurrently_updated_other_side", func(t *testing.T) {
		conn := setupTarget(t)
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":   `{"id":1,"version_code":74}` + "\n",
			"EmbyConfig.json": "",
		}, zip.Deflate)

		beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
			if err := conn.Model(&models.MediaServerConfig{}).
				Where("media_server_type = ?", models.MediaServerJellyfin).
				Updates(map[string]any{
					"server_url": "http://jf.empty-side-concurrent.invalid",
					"api_key":    "jf-empty-side-key",
					"enabled":    true,
				}).Error; err != nil {
				return nil, err
			}
			return &restoreMaintenance{database: conn}, nil
		}

		if err := Restore(archive); err != nil {
			t.Fatalf("空 Emby 配置单侧恢复失败：%v", err)
		}
		var embyCount int64
		if err := conn.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Count(&embyCount).Error; err != nil || embyCount != 0 {
			t.Fatalf("空 Emby 配置应清空 Emby，count=%d err=%v", embyCount, err)
		}
		var jfCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
			t.Fatal(err)
		}
		if jfCfg.ServerURL != "http://jf.empty-side-concurrent.invalid" || jfCfg.APIKey != "jf-empty-side-key" || !jfCfg.Enabled {
			t.Fatalf("空单侧恢复覆盖了并发修改的 Jellyfin 配置：%+v", jfCfg)
		}
	})

	t.Run("rolls_back_cleanly_preserving_concurrently_committed_config_on_tx_failure", func(t *testing.T) {
		conn := setupTarget(t)
		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":       `{"id":1,"version_code":74}` + "\n",
			"EmbyConfig.json":     `{"id":3,"enabled":true,"emby_url":"http://emby.fail.invalid","emby_api_key":"emby-fail-key"}` + "\n",
			"EmbyIndexState.json": `{"id":1,"media_server_type":"emby","server_id":"srv-e","revision":1}` + "\n",
		}, zip.Deflate)

		injected := errors.New("injected single-side restore tx failure")
		beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
			if err := conn.Model(&models.MediaServerConfig{}).
				Where("media_server_type = ?", models.MediaServerJellyfin).
				Updates(map[string]any{
					"server_url": "http://jf.rollback-keep.invalid",
					"api_key":    "jf-rollback-key",
				}).Error; err != nil {
				return nil, err
			}
			if err := conn.Callback().Create().Before("gorm:create").Register("test:single_side_tx_fail", func(tx *gorm.DB) {
				if tx.Statement.Table == "media_server_index_states" {
					tx.AddError(injected)
				}
			}); err != nil {
				return nil, err
			}
			return &restoreMaintenance{database: conn}, nil
		}

		err := Restore(archive)
		if !errors.Is(err, injected) || GetRunningResult().RestoreOutcome != "rolled_back" {
			t.Fatalf("预期事务失败完整回滚：err=%v result=%+v", err, GetRunningResult())
		}
		var jfCfg, embyCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil || jfCfg.ServerURL != "http://jf.rollback-keep.invalid" {
			t.Fatalf("回滚后并发提交的 Jellyfin 配置被破坏：%+v err=%v", jfCfg, err)
		}
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil || embyCfg.ServerURL != "http://emby.before.invalid" {
			t.Fatalf("回滚后原 Emby 配置被破坏：%+v err=%v", embyCfg, err)
		}
	})
}

func TestRestoreV74PartialMediaServerConfigRefreshUnderRealMaintenanceGate(t *testing.T) {
	setupBackupTest(t)
	file := filepath.Join(t.TempDir(), "media-refresh-maint.db")
	database := db.InitSqlite3(file)
	db.Db = database
	models.AllTables = []any{
		&models.Migrator{},
		&models.MediaServerConfig{},
		&models.EmbyIndexState{},
		&models.UserSession{},
	}
	if err := database.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: models.MaxVersionCode}).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&models.MediaServerConfig{
		BaseModel:       models.BaseModel{ID: 1, CreatedAt: 1700000100000, UpdatedAt: 1700000100000},
		MediaServerType: models.MediaServerJellyfin,
		ServerURL:       "http://jf.initial.invalid",
		APIKey:          "jf-initial-key",
		Enabled:         false,
	}).Error; err != nil {
		t.Fatal(err)
	}

	observer, err := gorm.Open(sqlite.Open(file), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	oldLifecycle := realtime.GlobalLifecycle
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	oldStop := stopWebhookWorker
	stopWebhookWorker = func(context.Context) error { return nil }
	pauseTasks = func(ctx context.Context) error { return stopWebhookWorker(ctx) }
	beginRestoreMaintenance = beginRestoreMaintenanceRuntime
	t.Cleanup(func() {
		if pool, err := database.DB(); err == nil {
			_ = pool.Close()
		}
		if pool, err := observer.DB(); err == nil {
			_ = pool.Close()
		}
		realtime.GlobalLifecycle = oldLifecycle
		stopWebhookWorker = oldStop
		db.ResetRuntimeRequestsForTest()
	})

	const (
		embyURL = "http://emby.archive-maint.invalid"
		embyKey = "emby-archive-maint-key"
	)
	oldEmbyServerKey := models.LegacyV74EmbyServerConfigIdentity(2, embyURL, embyKey)
	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json":       `{"id":1,"version_code":74}` + "\n",
		"EmbyConfig.json":     fmt.Sprintf(`{"id":2,"enabled":true,"emby_url":%q,"emby_api_key":%q}`+"\n", embyURL, embyKey),
		"EmbyIndexState.json": fmt.Sprintf(`{"id":1,"media_server_type":"emby","server_id":"srv-e","server_config_key":%q,"revision":1}`+"\n", oldEmbyServerKey),
	}, zip.Deflate)

	// 在真实维护门禁激活前，通过已准入 HTTP 租约与独立事务模拟预检后的在途写入（Jellyfin 迁移为 ID=2）。
	releaseReq, admitted := db.AcquireRuntimeRequest()
	if !admitted {
		t.Fatal("AcquireRuntimeRequest() 失败")
	}
	origBeginMaint := beginRestoreMaintenance
	beginRestoreMaintenance = func(ctx context.Context) (*restoreMaintenance, error) {
		if err := database.Where("media_server_type = ?", models.MediaServerJellyfin).Delete(&models.MediaServerConfig{}).Error; err != nil {
			releaseReq()
			return nil, err
		}
		if err := database.Create(&models.MediaServerConfig{
			BaseModel:       models.BaseModel{ID: 2, CreatedAt: 1700009000111, UpdatedAt: 1700009000222},
			MediaServerType: models.MediaServerJellyfin,
			ServerURL:       "http://jf.inflight.invalid",
			APIKey:          "jf-inflight-key",
			Enabled:         true,
		}).Error; err != nil {
			releaseReq()
			return nil, err
		}
		releaseReq()
		return origBeginMaint(ctx)
	}

	if err := Restore(archive); err != nil {
		t.Fatalf("真实维护门禁下的单侧媒体配置刷新恢复失败：%v", err)
	}
	if !db.IsMaintenance(database) {
		t.Fatal("恢复后应保持真实维护门禁")
	}
	var jfCfg, embyCfg models.MediaServerConfig
	if err := observer.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
		t.Fatal(err)
	}
	if jfCfg.ID != 2 || jfCfg.ServerURL != "http://jf.inflight.invalid" || !jfCfg.Enabled {
		t.Fatalf("真实维护门禁下未保留在途提交的 Jellyfin 配置：%+v", jfCfg)
	}
	if err := observer.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
		t.Fatal(err)
	}
	if embyCfg.ID != 3 || embyCfg.ServerURL != embyURL {
		t.Fatalf("真实维护门禁下 Emby 未避让 ID=2：%+v", embyCfg)
	}
	var idx models.EmbyIndexState
	if err := observer.First(&idx, 1).Error; err != nil || idx.ServerConfigKey != models.EmbyServerConfigIdentity(&embyCfg) {
		t.Fatalf("真实维护门禁下 Emby 键未重写：%+v err=%v", idx, err)
	}
}
