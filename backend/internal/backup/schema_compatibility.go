package backup

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

const (
	compatBytesPerMiB                     int64 = 1024 * 1024
	compatLegacySettingsMinVideoSizeBytes int64 = 104857600
)

var syncDurationColumns = []string{"net_file_duration_ms", "local_file_duration_ms", "generation_duration_ms", "total_duration_ms"}

func legacyEmbyIdentityColumn() logicalColumn {
	return logicalColumn{Name: "emby_item_id", Type: "unsigned_integer", Bits: 64}
}

// 旧关联只能使用同一备份的媒体身份解释，不能借目标库记录猜测来源。
func adaptEmbyIdentityRestorePlan(plan *restorePlan) error {
	var links, media *restoreTable
	for i := range plan.tables {
		table := &plan.tables[i]
		switch table.schema.Table {
		case "emby_media_sync_files":
			links = table
		case "emby_media_items":
			media = table
		}
	}
	if links != nil && links.rowCount > 0 {
		if media == nil {
			return fmt.Errorf("%w：恢复旧媒体关联时，请同时提供同一备份中的媒体条目表", ErrArchiveInvalid)
		}
		mapping := make(map[int64]string)
		conflicts := make(map[int64]bool)
		if media.readRows != nil {
			if err := media.readRows(func(row map[string]any) error {
				id, ok := row["item_id_int"].(int64)
				if !ok {
					return nil
				}
				itemID, ok := row["item_id"].(string)
				if !ok {
					return nil
				}
				if previous, exists := mapping[id]; exists && previous != itemID {
					conflicts[id] = true
				}
				mapping[id] = itemID
				return nil
			}); err != nil {
				return err
			}
		}
		readRows := links.readRows
		links.readRows = func(consume func(map[string]any) error) error {
			return readRows(func(row map[string]any) error {
				if id, ok := row["emby_item_id"].(int64); ok {
					if conflicts[id] {
						return fmt.Errorf("%w：旧媒体编号 %d 对应多个条目，无法恢复关联", ErrArchiveInvalid, id)
					}
					itemID, exists := mapping[id]
					if !exists {
						itemID = strconv.FormatInt(id, 10)
					}
					row["emby_item_id"] = itemID
				}
				return consume(row)
			})
		}
		if err := links.readRows(func(map[string]any) error { return nil }); err != nil {
			return err
		}
	}
	for i := range plan.tables {
		table := &plan.tables[i]
		if table.schema.Table == "migrator" && table.readRows != nil {
			readRows := table.readRows
			table.readRows = func(consume func(map[string]any) error) error {
				return readRows(func(row map[string]any) error {
					row["version_code"] = int64(71)
					return consume(row)
				})
			}
		}
	}
	return nil
}

func supportsLogicalSchemaVersion(version int) bool {
	return version >= 67 && version <= models.MaxVersionCode
}

// logicalTablesForSchemaVersion 只回退明确新增的表和列，其他清单、行及文件校验保持原样。
func logicalTablesForSchemaVersion(tables []logicalTable, version int) []logicalTable {
	if version < 74 {
		tables = slices.DeleteFunc(tables, func(table logicalTable) bool { return table.Name == "directory_operations" })
	}
	if version < 73 {
		for i := range tables {
			if tables[i].Name == "sync_paths" {
				tables[i].Columns = slices.DeleteFunc(tables[i].Columns, func(column logicalColumn) bool { return column.Name == "root_paths_str" })
			}
			if tables[i].Name == "strm_generation_tasks" {
				tables[i].Columns = slices.DeleteFunc(tables[i].Columns, func(column logicalColumn) bool { return column.Name == "remote_paths_str" })
			}
		}
	}
	if version < 72 {
		for i := range tables {
			if tables[i].Name == "syncs" {
				tables[i].Columns = slices.DeleteFunc(tables[i].Columns, func(column logicalColumn) bool {
					return slices.Contains(syncDurationColumns, column.Name)
				})
			}
		}
	}
	if version < 71 {
		tables = slices.DeleteFunc(tables, func(table logicalTable) bool { return table.Name == "jellyfin_config" })
		for i := range tables {
			tables[i].Columns = slices.DeleteFunc(tables[i].Columns, func(column logicalColumn) bool {
				return slices.Contains(mediaLibraryAddedColumns(tables[i].Name), column.Name)
			})
		}
		for i := range tables {
			if tables[i].Name == "emby_media_sync_files" {
				for j := range tables[i].Columns {
					if tables[i].Columns[j].Name == "emby_item_id" {
						tables[i].Columns[j] = legacyEmbyIdentityColumn()
					}
				}
			}
		}
	}
	if version < 70 {
		for i := range tables {
			if tables[i].Name == "settings" {
				tables[i].Columns = slices.DeleteFunc(tables[i].Columns, func(column logicalColumn) bool {
					return column.Name == "strm_preload_enabled"
				})
			}
		}
	}
	if version < 69 {
		tables = slices.DeleteFunc(tables, func(table logicalTable) bool {
			return table.Name == "fnos_proxy_config"
		})
	}
	if version != 67 {
		return tables
	}
	tables = slices.DeleteFunc(tables, func(table logicalTable) bool {
		return table.Name == "sync_root_evidences"
	})
	for i := range tables {
		if tables[i].Name == "emby_config" {
			tables[i].Columns = slices.DeleteFunc(tables[i].Columns, func(column logicalColumn) bool {
				return column.Name == "path_mappings_json"
			})
		}
	}
	return tables
}

func logicalExclusionsForSchemaVersion(excluded []logicalExclusion, version int) []logicalExclusion {
	if version < 74 {
		excluded = slices.DeleteFunc(excluded, func(item logicalExclusion) bool { return item.Name == "directory_operations" })
	}
	if version < 69 {
		return slices.DeleteFunc(excluded, func(item logicalExclusion) bool {
			return item.Name == "fnos_proxy_config"
		})
	}
	return excluded
}

// adaptSyncDurationRestorePlan 保留旧记录的未知精度，不从秒时间戳补造毫秒耗时。
func adaptSyncDurationRestorePlan(plan *restorePlan) {
	for i := range plan.tables {
		table := &plan.tables[i]
		readRows, name := table.readRows, table.schema.Table
		if (name != "syncs" && name != "migrator") || readRows == nil {
			continue
		}
		table.readRows = func(consume func(map[string]any) error) error {
			return readRows(func(row map[string]any) error {
				if name == "migrator" {
					row["version_code"] = int64(72)
				} else {
					for _, field := range syncDurationColumns {
						row[field] = nil
					}
				}
				return consume(row)
			})
		}
	}
}

// adaptPreloadRestorePlan 只为已验证的旧版本补关闭值，不继承目标机的预加载开关。
func adaptPreloadRestorePlan(plan *restorePlan) {
	for i := range plan.tables {
		table := &plan.tables[i]
		if (table.schema.Table != "settings" && table.schema.Table != "migrator") || table.readRows == nil {
			continue
		}
		readRows, name := table.readRows, table.schema.Table
		table.readRows = func(consume func(map[string]any) error) error {
			return readRows(func(row map[string]any) error {
				if name == "settings" {
					row["strm_preload_enabled"] = int64(0)
				} else {
					row["version_code"] = int64(70)
				}
				return consume(row)
			})
		}
	}
}

// adaptFnosProxyRestorePlan 补空 69 新增的配置表，不保留目标机旧的启用配置。
func adaptFnosProxyRestorePlan(database *gorm.DB, plan *restorePlan) error {
	hasConfig := false
	for i := range plan.tables {
		table := &plan.tables[i]
		switch table.schema.Table {
		case "fnos_proxy_config":
			table.readRows, table.rowCount = nil, 0
			hasConfig = true
		case "migrator":
			if table.readRows != nil {
				readRows := table.readRows
				table.readRows = func(consume func(map[string]any) error) error {
					return readRows(func(row map[string]any) error {
						row["version_code"] = int64(69)
						return consume(row)
					})
				}
			}
		}
	}
	if !hasConfig {
		for _, model := range models.AllTables {
			switch model.(type) {
			case models.FnosProxyConfig, *models.FnosProxyConfig:
				entry, err := newRestoreTable(database, &v74FnosProxyConfig{})
				if err != nil {
					return err
				}
				plan.tables = append(plan.tables, entry)
			}
		}
	}
	return nil
}

// adaptEmbySyncRestorePlan 按已验证的来源版本补齐 67 → 68 的空资料。
// 不推算来源身份、读取时间或目录权限，也不保留目标库与旧包无关的同步根资料。
func adaptEmbySyncRestorePlan(database *gorm.DB, plan *restorePlan) error {
	hasRootEvidence := false
	for i := range plan.tables {
		table := &plan.tables[i]
		switch table.schema.Table {
		case "sync_root_evidences":
			table.readRows, table.rowCount = nil, 0
			hasRootEvidence = true
		case "emby_config", "migrator":
			if table.readRows != nil {
				readRows, name := table.readRows, table.schema.Table
				table.readRows = func(consume func(map[string]any) error) error {
					return readRows(func(row map[string]any) error {
						if name == "emby_config" {
							row["path_mappings_json"] = "[]"
						} else {
							row["version_code"] = int64(68)
						}
						return consume(row)
					})
				}
			}
		}
	}
	if !hasRootEvidence {
		for _, model := range models.AllTables {
			switch model.(type) {
			case models.SyncRootEvidence, *models.SyncRootEvidence:
				entry, err := newRestoreTable(database, model)
				if err != nil {
					return err
				}
				plan.tables = append(plan.tables, entry)
			}
		}
	}
	return nil
}

// mediaLibraryAddedColumns 是 70→71 的新增列，旧清单只能退回这些已知差异。
func mediaLibraryAddedColumns(table string) []string {
	switch table {
	case "emby_config":
		return []string{"enabled"}
	case "db_download_tasks":
		return []string{"media_server_id"}
	case "emby_library_refresh_tasks":
		return []string{"media_server_type", "server_id"}
	case "emby_media_items", "emby_media_sync_files", "emby_libraries", "emby_library_sync_paths", "emby_index_states", "emby_item_states", "emby_item_evidences", "emby_item_memberships", "emby_observed_evidence_indices", "emby_webhook_records":
		return []string{"media_server_type"}
	}
	return nil
}

// adaptMediaLibraryRestorePlan 只为受支持旧包补默认归属，不改冻结 JSON 或摘要。
func adaptMediaLibraryRestorePlan(database *gorm.DB, plan *restorePlan) error {
	hasEmbyConfig := false
	hasJellyfinConfig := false
	for i := range plan.tables {
		table := &plan.tables[i]
		switch table.schema.Table {
		case "emby_config":
			hasEmbyConfig = true
		case "jellyfin_config":
			hasJellyfinConfig = true
		}
		readRows, name := table.readRows, table.schema.Table
		if readRows == nil {
			continue
		}
		table.readRows = func(consume func(map[string]any) error) error {
			return readRows(func(row map[string]any) error {
				if name == "emby_config" {
					row["enabled"], row["enable_media_notification"] = true, int64(1)
				}
				if slices.Contains(mediaLibraryAddedColumns(name), "media_server_type") {
					row["media_server_type"] = string(models.MediaServerEmby)
				}
				return consume(row)
			})
		}
	}
	if !hasEmbyConfig || hasJellyfinConfig {
		return nil
	}
	// 部分旧恢复只有实际恢复 Emby 配置时才初始化新增端，避免修改无关目标配置。
	for _, model := range models.AllTables {
		switch model.(type) {
		case models.MediaServerConfig, *models.MediaServerConfig:
			entry, err := newRestoreTable(database, &v74JellyfinConfig{})
			if err != nil {
				return err
			}
			entry.rowCount = 1
			entry.readRows = func(consume func(map[string]any) error) error {
				return consume(map[string]any{
					"id":                           int64(1),
					"created_at":                   int64(0),
					"updated_at":                   int64(0),
					"enabled":                      false,
					"jellyfin_url":                 "",
					"jellyfin_api_key":             "",
					"enable_delete_netdisk":        int64(0),
					"enable_refresh_library":       int64(0),
					"enable_media_notification":    int64(0),
					"enable_extract_media_info":    int64(0),
					"enable_auth":                  int64(1),
					"sync_enabled":                 int64(0),
					"sync_cron":                    "0 * * * *",
					"last_sync_time":               int64(0),
					"last_full_sync_at":            int64(0),
					"last_incremental_sync_at":     int64(0),
					"last_saved_cursor_at":         int64(0),
					"last_processed_count":         int64(0),
					"last_success_sync_mode":       "",
					"last_error":                   "",
					"is_running":                   false,
					"sync_mode":                    models.EmbySyncModeIdle,
					"started_at":                   int64(0),
					"selected_libraries":           "[]",
					"sync_all_libraries":           int64(1),
					"enable_daily_first_full_sync": int64(1),
					"enable_playback_overview":     int64(0),
					"enable_playback_progress":     int64(0),
					"path_mappings_json":           "[]",
				})
			}
			plan.tables = append(plan.tables, entry)
			return nil
		}
	}
	return nil
}

// ============================================================================
// 第二阶段兼容管道：adaptV74ToV75RestorePlan（v74 规范化计划 -> v75 目标模型计划）
// ============================================================================

type compatMediaServerKeyRewrite struct {
	Kind               models.MediaServerType
	OldServerConfigKey string
	NewServerConfigKey string
	OldConfigKey       string
	NewConfigKey       string
}

type compatAccountInfo struct {
	ID           uint
	SourceType   models.SourceType
	BaseURL      string
	Username     string
	UserID       string
	OldCreatedAt int64
	NewCreatedAt int64
}

type compatSyncPathInfo struct {
	ID                     uint
	AccountID              uint
	SourceType             models.SourceType
	BaseCid                string
	LocalPath              string
	RemotePath             string
	RootPathsStr           string
	DirectoryUploadEnabled bool
	OldCreatedAt           int64
	NewCreatedAt           int64
}

type compatRuleInfo struct {
	ID             uint
	SyncPathID     *uint
	MonitorPath    string
	RemoteRootPath string
}

type compatDirectoryUploadContext struct {
	syncPaths                  map[uint]compatSyncPathInfo
	rulesBySyncPath            map[uint][]compatRuleInfo
	ruleByID                   map[uint]compatRuleInfo
	processedRuleByTask        map[uint]uint
	uploadTaskRuleByID         map[uint]uint
	uploadTaskExactMtimeMsByID map[uint]int64
}

func (c *compatDirectoryUploadContext) resolveUploadTaskRuleID(taskID uint, source string, syncPathID uint, localFullPath, remoteFullPath string) *uint {
	if ruleID, ok := c.processedRuleByTask[taskID]; ok && ruleID > 0 {
		return models.UintPtr(ruleID)
	}
	if source != string(models.UploadSourceDirectoryMonitor) || syncPathID == 0 {
		return nil
	}
	candidates := c.rulesBySyncPath[syncPathID]
	if len(candidates) == 0 {
		return nil
	}
	if len(candidates) == 1 {
		return models.UintPtr(candidates[0].ID)
	}
	normLocal := compatCleanLocalPath(localFullPath)
	normRemote := compatCleanRemotePath(remoteFullPath)
	var bestID uint
	bestScore := -1
	for _, cand := range candidates {
		score := -1
		if normLocal != "" {
			candLocal := compatCleanLocalPath(cand.MonitorPath)
			if candLocal != "" && (normLocal == candLocal || compatIsLocalPathWithin(normLocal, candLocal)) {
				score = 10000 + len(candLocal)
			}
		}
		if score < 0 && normRemote != "" {
			candRemote := compatCleanRemotePath(cand.RemoteRootPath)
			if candRemote != "" && compatIsRemotePathWithin(normRemote, candRemote) {
				score = len(candRemote)
			}
		}
		if score > bestScore {
			bestScore = score
			bestID = cand.ID
		}
	}
	if bestID > 0 {
		return models.UintPtr(bestID)
	}
	return nil
}

// adaptV74ToV75RestorePlan 将已归一到 v74 形状的恢复计划一次性流式转换为 v75 表、列与数据语义。
func adaptV74ToV75RestorePlan(database *gorm.DB, plan *restorePlan) error {
	dirCtx := &compatDirectoryUploadContext{
		syncPaths:                  make(map[uint]compatSyncPathInfo),
		rulesBySyncPath:            make(map[uint][]compatRuleInfo),
		ruleByID:                   make(map[uint]compatRuleInfo),
		processedRuleByTask:        make(map[uint]uint),
		uploadTaskRuleByID:         make(map[uint]uint),
		uploadTaskExactMtimeMsByID: make(map[uint]int64),
	}
	webhookRecordTypeByID := make(map[uint]models.MediaServerType)

	var accountInfos []compatAccountInfo
	var embyConfigRows []map[string]any
	var jellyfinConfigRows []map[string]any
	var uploadTasksTable *restoreTable
	var embyItemEvidencesTable *restoreTable
	var embyWebhookRecordsTable *restoreTable
	var notificationRulesTable *restoreTable
	hasDirectoryUploadRulesTable := false
	hasEmbyConfigTable := false
	hasJellyfinConfigTable := false

	// 第一遍轻量化预扫描：收集跨表关联与 Emby 身份升级所需的上下文（account、sync_paths、规则映射、媒体服务器配置、证据、Webhook 类型、通知规则去重）。
	for i := range plan.tables {
		src := &plan.tables[i]
		switch src.schema.Table {
		case "directory_upload_rules":
			hasDirectoryUploadRulesTable = true
		case "emby_config":
			hasEmbyConfigTable = true
		case "jellyfin_config":
			hasJellyfinConfigTable = true
		}
		if src.readRows == nil {
			continue
		}
		switch src.schema.Table {
		case "account":
			if err := src.readRows(func(row map[string]any) error {
				oldCreated, err := compatSignedInt64(row["created_at"], "account.created_at")
				if err != nil {
					return err
				}
				newCreated, err := scaleCompatTimestampMs(row["created_at"], "account.created_at")
				if err != nil {
					return err
				}
				accountInfos = append(accountInfos, compatAccountInfo{
					ID:           compatToUint(row["id"]),
					SourceType:   models.SourceType(compatToString(row["source_type"])),
					BaseURL:      compatToString(row["base_url"]),
					Username:     compatToString(row["username"]),
					UserID:       compatToString(row["user_id"]),
					OldCreatedAt: oldCreated,
					NewCreatedAt: newCreated,
				})
				return nil
			}); err != nil {
				return err
			}
		case "sync_paths":
			if err := src.readRows(func(row map[string]any) error {
				id := compatToUint(row["id"])
				oldCreated, err := compatSignedInt64(row["created_at"], "sync_paths.created_at")
				if err != nil {
					return err
				}
				newCreated, err := scaleCompatTimestampMs(row["created_at"], "sync_paths.created_at")
				if err != nil {
					return err
				}
				enabled := true
				if val, exists := row["directory_upload_enabled"]; exists {
					enabled = compatToBool(val)
				}
				dirCtx.syncPaths[id] = compatSyncPathInfo{
					ID:                     id,
					AccountID:              compatToUint(row["account_id"]),
					SourceType:             models.SourceType(compatToString(row["source_type"])),
					BaseCid:                compatToString(row["base_cid"]),
					LocalPath:              compatToString(row["local_path"]),
					RemotePath:             compatToString(row["remote_path"]),
					RootPathsStr:           compatToString(row["root_paths_str"]),
					DirectoryUploadEnabled: enabled,
					OldCreatedAt:           oldCreated,
					NewCreatedAt:           newCreated,
				}
				return nil
			}); err != nil {
				return err
			}
		case "directory_upload_rules":
			if err := src.readRows(func(row map[string]any) error {
				id := compatToUint(row["id"])
				var spPtr *uint
				if spID := compatToUint(row["sync_path_id"]); spID > 0 {
					spPtr = models.UintPtr(spID)
				}
				info := compatRuleInfo{
					ID:             id,
					SyncPathID:     spPtr,
					MonitorPath:    compatToString(row["monitor_path"]),
					RemoteRootPath: compatToString(row["remote_root_path"]),
				}
				dirCtx.ruleByID[id] = info
				if spPtr != nil {
					dirCtx.rulesBySyncPath[*spPtr] = append(dirCtx.rulesBySyncPath[*spPtr], info)
				}
				return nil
			}); err != nil {
				return err
			}
		case "directory_upload_processed_files":
			if err := src.readRows(func(row map[string]any) error {
				taskID := compatToUint(row["upload_task_id"])
				ruleID := compatToUint(row["rule_id"])
				if taskID > 0 && ruleID > 0 {
					dirCtx.processedRuleByTask[taskID] = ruleID
				}
				return nil
			}); err != nil {
				return err
			}
		case "db_upload_tasks":
			uploadTasksTable = src
		case "emby_config":
			if err := src.readRows(func(row map[string]any) error {
				embyConfigRows = append(embyConfigRows, maps.Clone(row))
				return nil
			}); err != nil {
				return err
			}
		case "jellyfin_config":
			if err := src.readRows(func(row map[string]any) error {
				jellyfinConfigRows = append(jellyfinConfigRows, maps.Clone(row))
				return nil
			}); err != nil {
				return err
			}
		case "emby_item_evidences":
			embyItemEvidencesTable = src
		case "emby_webhook_records":
			embyWebhookRecordsTable = src
			if err := src.readRows(func(row map[string]any) error {
				recID := compatToUint(row["id"])
				kind := models.MediaServerType(compatToString(row["media_server_type"]))
				if kind == "" {
					kind = models.MediaServerEmby
				}
				webhookRecordTypeByID[recID] = kind
				return nil
			}); err != nil {
				return err
			}
		case "notification_rules":
			notificationRulesTable = src
		}
	}

	// 过滤 processedRuleByTask 中已不存在的规则 ID（仅在 directory_upload_rules 参与恢复时校验）。
	if hasDirectoryUploadRulesTable {
		for taskID, ruleID := range dirCtx.processedRuleByTask {
			if _, ok := dirCtx.ruleByID[ruleID]; !ok {
				delete(dirCtx.processedRuleByTask, taskID)
			}
		}
	}
	if uploadTasksTable != nil && uploadTasksTable.readRows != nil {
		needRuleResolve := len(dirCtx.ruleByID) > 0 || len(dirCtx.processedRuleByTask) > 0
		if err := uploadTasksTable.readRows(func(row map[string]any) error {
			taskID := compatToUint(row["id"])
			if taskID == 0 {
				return nil
			}
			if needRuleResolve {
				rulePtr := dirCtx.resolveUploadTaskRuleID(
					taskID,
					compatToString(row["source"]),
					compatToUint(row["sync_path_id"]),
					compatToString(row["local_full_path"]),
					compatToString(row["remote_full_path"]),
				)
				if rulePtr != nil && *rulePtr > 0 {
					dirCtx.uploadTaskRuleByID[taskID] = *rulePtr
				}
			}
			scaledMs, err := scaleCompatTimestampMs(row["local_mtime"], "db_upload_tasks.local_mtime")
			if err != nil {
				return err
			}
			if exactMs, ok := recoverCompatSubsecondMtimeMs(scaledMs, compatToInt64(row["local_mtime_ns"])); ok {
				dirCtx.uploadTaskExactMtimeMsByID[taskID] = exactMs
			}
			return nil
		}); err != nil {
			return err
		}
	}

	// 合并 emby_config + jellyfin_config -> media_server_configs，并按 Gate A Lock B2 计算配置键重写列表。
	// 目标库中已有另一侧配置（preservedMediaConfigs）已是 v75 毫秒时间戳，绝不可再次乘 1000。
	var preservedMediaConfigs []map[string]any
	if hasEmbyConfigTable != hasJellyfinConfigTable {
		plan.needsMediaConfigRefresh = true
		if database != nil && database.Migrator().HasTable("media_server_configs") {
			missingType := models.MediaServerJellyfin
			if !hasEmbyConfigTable {
				missingType = models.MediaServerEmby
			}
			preserved, err := loadExistingMediaServerConfigRows(database, missingType)
			if err != nil {
				return err
			}
			preservedMediaConfigs = preserved
		}
	}
	mergedMediaConfigs, keyRewrites, err := buildCompatMergedMediaServerConfigsWithPreserved(embyConfigRows, jellyfinConfigRows, preservedMediaConfigs)
	if err != nil {
		return err
	}

	oldConfigKeyByKind := make(map[models.MediaServerType]string, len(keyRewrites))
	for _, rw := range keyRewrites {
		if rw.OldConfigKey != "" {
			oldConfigKeyByKind[rw.Kind] = rw.OldConfigKey
		}
	}

	// 构建与 migrator_v75 100% 对称的 Emby v74 冻结证据与身份摘要升级上下文。
	embyUpgradeCtx := models.NewEmbyV74UpgradeContext()
	oldAccountIdentityByID := make(map[uint]string, len(accountInfos))
	newAccountIdentityByID := make(map[uint]string, len(accountInfos))
	for _, acc := range accountInfos {
		oldAcc := models.Account{
			BaseModel:  models.BaseModel{ID: acc.ID, CreatedAt: acc.OldCreatedAt},
			SourceType: acc.SourceType,
			BaseUrl:    acc.BaseURL,
			Username:   acc.Username,
			UserId:     acc.UserID,
		}
		newAcc := oldAcc
		newAcc.CreatedAt = acc.NewCreatedAt
		embyUpgradeCtx.RegisterAccount(oldAcc, newAcc)
		if acc.ID > 0 {
			oldAccountIdentityByID[acc.ID] = models.EmbyAccountIdentity(oldAcc)
			newAccountIdentityByID[acc.ID] = models.EmbyAccountIdentity(newAcc)
		}
	}
	for _, sp := range dirCtx.syncPaths {
		oldAccountID := oldAccountIdentityByID[sp.AccountID]
		newAccountID := newAccountIdentityByID[sp.AccountID]
		if oldAccountID == "" || newAccountID == "" {
			continue
		}
		oldRoot := models.SyncPath{
			BaseModel:    models.BaseModel{ID: sp.ID, CreatedAt: sp.OldCreatedAt},
			SourceType:   sp.SourceType,
			AccountId:    sp.AccountID,
			BaseCid:      sp.BaseCid,
			LocalPath:    sp.LocalPath,
			RemotePath:   sp.RemotePath,
			RootPathsStr: sp.RootPathsStr,
		}
		_ = oldRoot.AfterFind(nil)
		newRoot := oldRoot
		newRoot.CreatedAt = sp.NewCreatedAt
		embyUpgradeCtx.RegisterSyncPath(oldRoot, newRoot, oldAccountID, newAccountID)
	}
	if embyItemEvidencesTable != nil && embyItemEvidencesTable.readRows != nil {
		if err := embyItemEvidencesTable.readRows(func(old map[string]any) error {
			return upgradeCompatEmbyItemEvidenceRow(old, nil, keyRewrites, oldConfigKeyByKind, embyUpgradeCtx)
		}); err != nil {
			return err
		}
	}
	if embyWebhookRecordsTable != nil && embyWebhookRecordsTable.readRows != nil {
		if err := embyWebhookRecordsTable.readRows(func(old map[string]any) error {
			return upgradeCompatEmbyWebhookRecordRow(old, nil, keyRewrites, oldConfigKeyByKind, embyUpgradeCtx)
		}); err != nil {
			return err
		}
	}

	// 预扫描 notification_rules，按 (channel_id, event_type) 去重，保留最新 updated_at（同时间保留最大 id）。
	var keptNotificationRuleIndexes map[int]bool
	if notificationRulesTable != nil && notificationRulesTable.readRows != nil {
		type ruleKey struct {
			channelID uint
			eventType string
		}
		type winner struct {
			index         int
			id            uint
			updatedAtNano int64
		}
		winners := make(map[ruleKey]winner)
		idx := 0
		if err := notificationRulesTable.readRows(func(row map[string]any) error {
			key := ruleKey{
				channelID: compatToUint(row["channel_id"]),
				eventType: compatToString(row["event_type"]),
			}
			id := compatToUint(row["id"])
			updatedAtNano := parseCompatTimestampToUnixNano(row["updated_at"])
			prev, exists := winners[key]
			if !exists || updatedAtNano > prev.updatedAtNano || (updatedAtNano == prev.updatedAtNano && id > prev.id) {
				winners[key] = winner{index: idx, id: id, updatedAtNano: updatedAtNano}
			}
			idx++
			return nil
		}); err != nil {
			return err
		}
		keptNotificationRuleIndexes = make(map[int]bool, len(winners))
		for _, w := range winners {
			keptNotificationRuleIndexes[w.index] = true
		}
	}

	defaultSettings := models.DefaultV75Settings()
	newTables := make([]restoreTable, 0, len(plan.tables))
	emittedMediaServerConfigs := false

	for _, src := range plan.tables {
		oldTableName := src.schema.Table
		if oldTableName == "backup_record" || oldTableName == "backup_records" {
			continue
		}

		if oldTableName == "emby_config" || oldTableName == "jellyfin_config" {
			if emittedMediaServerConfigs {
				continue
			}
			emittedMediaServerConfigs = true
			dstTable, err := newRestoreTable(database, &models.MediaServerConfig{})
			if err != nil {
				return err
			}
			dstTable.rowCount = int64(len(mergedMediaConfigs))
			if len(mergedMediaConfigs) > 0 {
				rowsCopy := mergedMediaConfigs
				dstTable.readRows = func(consume func(map[string]any) error) error {
					for _, item := range rowsCopy {
						if err := consume(maps.Clone(item)); err != nil {
							return err
						}
					}
					return nil
				}
			}
			newTables = append(newTables, dstTable)
			continue
		}

		targetModel := targetV75ModelForV74Table(oldTableName, src.model)
		dstTable, err := newRestoreTable(database, targetModel)
		if err != nil {
			return err
		}
		dstTable.rowCount = src.rowCount
		if oldTableName == "notification_rules" && keptNotificationRuleIndexes != nil {
			dstTable.rowCount = int64(len(keptNotificationRuleIndexes))
		}
		if src.readRows == nil {
			newTables = append(newTables, dstTable)
			continue
		}

		srcReadRows := src.readRows
		dstCols := dstTable.schema.DBNames
		tableName := oldTableName

		switch tableName {
		case "notification_rules":
			kept := keptNotificationRuleIndexes
			dstTable.readRows = func(consume func(map[string]any) error) error {
				rowIndex := 0
				return srcReadRows(func(old map[string]any) error {
					currentIdx := rowIndex
					rowIndex++
					if kept != nil && !kept[currentIdx] {
						return nil
					}
					dst := copyMatchingCompatColumns(old, dstCols)
					createdAt, err := parseCompatTimestampToUnixMilli(old["created_at"], "notification_rules.created_at")
					if err != nil {
						return err
					}
					updatedAt, err := parseCompatTimestampToUnixMilli(old["updated_at"], "notification_rules.updated_at")
					if err != nil {
						return err
					}
					dst["created_at"] = createdAt
					dst["updated_at"] = updatedAt
					return consume(dst)
				})
			}
		default:
			transform := v74ToV75RowTransform(tableName, defaultSettings, dirCtx, keyRewrites, oldConfigKeyByKind, webhookRecordTypeByID, embyUpgradeCtx)
			if transform == nil {
				// 仅测试用自定义模型（不在 v74 业务表清单中）透传原读取闭包。
				dstTable.readRows = srcReadRows
			} else {
				dstTable.readRows = func(consume func(map[string]any) error) error {
					return srcReadRows(func(old map[string]any) error {
						dst := copyMatchingCompatColumns(old, dstCols)
						if err := transform(old, dst); err != nil {
							return err
						}
						return consume(dst)
					})
				}
			}
		}

		newTables = append(newTables, dstTable)
	}

	// 预检阶段即流式验证所有转换闭包，确保时间戳溢出、字节换算溢出或损坏证据 JSON 在进入维护前报错拒绝。
	for _, table := range newTables {
		if table.readRows == nil || table.schema.Table == "media_server_configs" {
			continue
		}
		if err := table.readRows(func(map[string]any) error { return nil }); err != nil {
			return err
		}
	}

	// v66–v74 归档不存在第 54 张表 strm_webhook_requests：
	// 当恢复替换了关联表（strm_generation_tasks/sync_paths/directory_upload_rules/accounts）
	// 或目标库尚未建表（空库恢复）时，按需追加空表以清理旧脏回执并建齐部分唯一索引；
	// 其余无关局部恢复保留目标库现有合法回执。
	hasStrmWebhookRequests := false
	replacesStrmWebhookDependency := false
	for _, table := range newTables {
		switch table.schema.Table {
		case "strm_webhook_requests":
			hasStrmWebhookRequests = true
		case "strm_generation_tasks", "sync_paths", "directory_upload_rules", "accounts":
			replacesStrmWebhookDependency = true
		}
	}
	if !hasStrmWebhookRequests {
		missingTargetTable := database != nil && !database.Migrator().HasTable(&models.StrmWebhookRequest{})
		if replacesStrmWebhookDependency || missingTargetTable {
			for _, model := range models.AllTables {
				switch model.(type) {
				case models.StrmWebhookRequest, *models.StrmWebhookRequest:
					entry, err := newRestoreTable(database, &models.StrmWebhookRequest{})
					if err != nil {
						return err
					}
					newTables = append(newTables, entry)
					goto appendedStrmWebhookRequests
				}
			}
		}
	}
appendedStrmWebhookRequests:

	plan.tables = newTables
	return nil
}

func targetV75ModelForV74Table(v74Table string, fallback any) any {
	switch v74Table {
	case "migrator":
		return &models.Migrator{}
	case "backup_config":
		return &models.BackupConfig{}
	case "api_keys":
		return &models.ApiKey{}
	case "users":
		return &models.User{}
	case "account":
		return &models.Account{}
	case "fnos_proxy_config":
		return &models.FnosProxyConfig{}
	case "settings":
		return &models.Settings{}
	case "syncs":
		return &models.Sync{}
	case "sync_paths":
		return &models.SyncPath{}
	case "sync_files":
		return &models.SyncFile{}
	case "directory_upload_rules":
		return &models.DirectoryUploadRule{}
	case "directory_upload_processed_files":
		return &models.DirectoryUploadProcessedFile{}
	case "scrape_settings":
		return &models.ScrapeSettings{}
	case "scrape_paths":
		return &models.ScrapePath{}
	case "movie_categories":
		return &models.MovieCategory{}
	case "tv_show_categories":
		return &models.TvShowCategory{}
	case "scrape_path_categories":
		return &models.ScrapePathCategory{}
	case "scrape_media_files":
		return &models.ScrapeMediaFile{}
	case "media":
		return &models.Media{}
	case "media_episodes":
		return &models.MediaEpisode{}
	case "scrape_strm_paths":
		return &models.ScrapeStrmPath{}
	case "request_stats":
		return &models.RequestStat{}
	case "emby_media_items":
		return &models.EmbyMediaItem{}
	case "emby_media_sync_files":
		return &models.EmbyMediaSyncFile{}
	case "emby_libraries":
		return &models.EmbyLibrary{}
	case "emby_library_sync_paths":
		return &models.EmbyLibrarySyncPath{}
	case "emby_library_refresh_tasks":
		return &models.EmbyLibraryRefreshTask{}
	case "emby_index_states":
		return &models.EmbyIndexState{}
	case "emby_item_states":
		return &models.EmbyItemState{}
	case "emby_item_evidences":
		return &models.EmbyItemEvidence{}
	case "emby_webhook_records":
		return &models.EmbyWebhookRecord{}
	case "emby_webhook_targets":
		return &models.EmbyWebhookTarget{}
	case "emby_observed_evidence_indices":
		return &models.EmbyObservedEvidenceIndex{}
	case "emby_item_memberships":
		return &models.EmbyItemMembership{}
	case "db_download_tasks":
		return &models.DbDownloadTask{}
	case "db_upload_tasks":
		return &models.DbUploadTask{}
	case "strm_generation_tasks":
		return &models.StrmGenerationTask{}
	case "notification_channels":
		return &models.NotificationChannel{}
	case "telegram_channel_configs":
		return &models.TelegramChannelConfig{}
	case "meo_w_channel_configs":
		return &models.MeoWChannelConfig{}
	case "bark_channel_configs":
		return &models.BarkChannelConfig{}
	case "server_chan_channel_configs":
		return &models.ServerChanChannelConfig{}
	case "custom_webhook_channel_configs":
		return &models.CustomWebhookChannelConfig{}
	case "notification_rules":
		return &models.NotificationRule{}
	default:
		return fallback
	}
}

func v74ToV75RowTransform(
	v74Table string,
	defaultSettings models.Settings,
	dirCtx *compatDirectoryUploadContext,
	keyRewrites []compatMediaServerKeyRewrite,
	oldConfigKeyByKind map[models.MediaServerType]string,
	webhookRecordTypeByID map[uint]models.MediaServerType,
	embyUpgradeCtx *models.EmbyV74UpgradeContext,
) func(old, dst map[string]any) error {
	switch v74Table {
	case "migrator":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("migrator", old, dst); err != nil {
				return err
			}
			dst["schema_version"] = int64(models.MaxVersionCode)
			return nil
		}
	case "directory_operations":
		return func(old, dst map[string]any) error {
			return scaleCompatBaseModelTimestamps("directory_operations", old, dst)
		}
	case "backup_config":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("backup_config", old, dst); err != nil {
				return err
			}
			dst["enabled"] = compatToInt64(old["backup_enabled"])
			dst["cron_expression"] = compatToString(old["backup_cron"])
			dst["retention_days"] = compatToInt64(old["backup_retention"])
			dst["max_count"] = compatToInt64(old["backup_max_count"])
			return nil
		}
	case "api_keys":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("api_keys", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("api_keys", old, dst, [2]string{"last_used_at", "last_used_at"}); err != nil {
				return err
			}
			dst["enabled"] = compatToBool(old["is_active"])
			return nil
		}
	case "user_sessions":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("user_sessions", old, dst); err != nil {
				return err
			}
			return scaleCompatTimestampColumns("user_sessions", old, dst,
				[2]string{"expires_at", "expires_at"},
				[2]string{"last_seen_at", "last_seen_at"},
				[2]string{"revoked_at", "revoked_at"},
			)
		}
	case "users":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("users", old, dst); err != nil {
				return err
			}
			dst["password_hash"] = compatToString(old["password"])
			if val, exists := dst["singleton_key"]; !exists || val == nil {
				dst["singleton_key"] = int64(1)
			}
			return nil
		}
	case "account":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("account", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("account", old, dst, [2]string{"token_expiries_time", "token_expires_at"}); err != nil {
				return err
			}
			dst["custom_app_name"] = compatToString(old["app_id_name"])
			dst["access_token"] = compatToString(old["token"])
			dst["provider_user_id"] = compatToString(old["user_id"])
			dst["token_error"] = compatToString(old["token_failed_reason"])
			return nil
		}
	case "fnos_proxy_config":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("fnos_proxy_config", old, dst); err != nil {
				return err
			}
			if dst["path_mappings_json"] == nil || compatToString(dst["path_mappings_json"]) == "" {
				dst["path_mappings_json"] = "[]"
			}
			return nil
		}
	case "settings":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("settings", old, dst); err != nil {
				return err
			}
			dst["download_qps"] = compatToInt64(old["download_threads"])
			dst["v115_api_qps"] = compatToInt64(old["file_detail_threads"])
			dst["openlist_retry_delay_seconds"] = compatToInt64(old["openlist_retry_delay"])
			dst["outbound_proxy_url"] = compatToString(old["http_proxy"])
			dst["local_proxy_enabled"] = compatToInt64(old["local_proxy"])
			dst["cron_expression"] = compatToString(old["cron"])

			minVideoSize, err := compatSignedInt64(old["min_video_size"], "settings.min_video_size")
			if err != nil {
				return err
			}
			switch {
			case minVideoSize == compatLegacySettingsMinVideoSizeBytes:
				dst["min_video_size_bytes"] = compatLegacySettingsMinVideoSizeBytes
			case minVideoSize <= 0:
				dst["min_video_size_bytes"] = int64(0)
			default:
				bytesVal, ok := helpers.SafeMultiplyInt64(minVideoSize, compatBytesPerMiB)
				if !ok {
					return fmt.Errorf("%w：settings.min_video_size 字节换算溢出（%d）", ErrArchiveInvalid, minVideoSize)
				}
				dst["min_video_size_bytes"] = bytesVal
			}

			dst["video_exts_json"] = compatToString(old["video_ext"])
			dst["meta_exts_json"] = compatToString(old["meta_ext"])
			dst["exclude_names_json"] = compatToString(old["exclude_name"])
			excludeRegex := compatToString(old["exclude_name_regex"])
			if excludeRegex == "" {
				excludeRegex = "[]"
			}
			dst["exclude_name_regexes_json"] = excludeRegex
			dst["missing_meta_upload_mode"] = compatToInt64(old["upload_meta"])
			dst["download_meta_enabled"] = compatToInt64(old["download_meta"])
			dst["prune_empty_dirs_enabled"] = compatToInt64(old["delete_dir"])
			dst["strm_url_path_mode"] = compatToInt64(old["add_path"])

			logMaxSizeBytes := defaultSettings.LogMaxSizeBytes
			if logMaxSizeBytes <= 0 {
				logMaxSizeBytes = logging.DefaultMaxSizeBytes
			}
			dst["baidupan_api_qps"] = int64(defaultSettings.BaiduPanApiQPS)
			dst["github_mirror_url"] = ""
			dst["log_level"] = defaultSettings.LogLevel
			dst["log_max_size_bytes"] = logMaxSizeBytes
			dst["log_max_backups"] = int64(defaultSettings.LogMaxBackups)
			dst["log_max_age_days"] = int64(defaultSettings.LogMaxAgeDays)
			dst["trusted_origins_json"] = defaultSettings.TrustedOriginsJSON
			dst["trusted_proxies_json"] = defaultSettings.TrustedProxiesJSON
			dst["auto_check_update"] = defaultSettings.AutoCheckUpdate
			dst["auto_update"] = defaultSettings.AutoUpdate
			dst["update_check_cron"] = defaultSettings.UpdateCheckCron
			resolvedTimeout, maxInterval, maxAttempts := models.ResolveLegacyV74RapidWaitSettings(
				int(compatToInt64(old["upload_rapid_wait_enabled"])),
				int(compatToInt64(old["upload_rapid_wait_interval_seconds"])),
				int(compatToInt64(old["upload_rapid_wait_timeout_seconds"])),
			)
			dst["upload_rapid_wait_timeout_seconds"] = int64(resolvedTimeout)
			dst["upload_rapid_wait_max_interval_seconds"] = int64(maxInterval)
			dst["upload_rapid_wait_max_attempts"] = int64(maxAttempts)
			return nil
		}
	case "syncs":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("syncs", old, dst); err != nil {
				return err
			}
			ledgerFinishedAt, err := scaleCompatNullableTimestampMs(old["ledger_finished_at"], "syncs.ledger_finished_at")
			if err != nil {
				return err
			}
			dst["ledger_finished_at"] = ledgerFinishedAt
			if err := scaleCompatTimestampColumns("syncs", old, dst,
				[2]string{"finish_at", "finished_at"},
				[2]string{"net_file_start_at", "remote_scan_started_at"},
				[2]string{"net_file_finish_at", "remote_scan_finished_at"},
				[2]string{"local_file_start_at", "local_diff_started_at"},
				[2]string{"local_file_finish_at", "local_diff_finished_at"},
			); err != nil {
				return err
			}
			dst["total_files"] = compatToInt64(old["total"])
			dst["new_strm_count"] = compatToInt64(old["new_strm"])
			dst["new_meta_count"] = compatToInt64(old["new_meta"])
			dst["new_upload_count"] = compatToInt64(old["new_upload"])
			dst["remote_root_id"] = compatToString(old["base_cid"])
			dst["failure_reason"] = compatToString(old["fail_reason"])
			summaryVal, failuresVal, err := compatSplitLegacySyncScanResult(old["scan_result"])
			if err != nil {
				return err
			}
			dst["scan_summary_json"] = summaryVal
			dst["scan_failures_json"] = failuresVal
			return nil
		}
	case "sync_paths":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("sync_paths", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("sync_paths", old, dst, [2]string{"last_sync_at", "last_sync_at"}); err != nil {
				return err
			}
			minVideoSize, err := compatSignedInt64(old["min_video_size"], "sync_paths.min_video_size")
			if err != nil {
				return err
			}
			if minVideoSize < 0 {
				dst["min_video_size_bytes"] = int64(-1)
			} else {
				bytesVal, ok := helpers.SafeMultiplyInt64(minVideoSize, compatBytesPerMiB)
				if !ok {
					return fmt.Errorf("%w：sync_paths.min_video_size 字节换算溢出（%d）", ErrArchiveInvalid, minVideoSize)
				}
				dst["min_video_size_bytes"] = bytesVal
			}
			dst["remote_root_id"] = compatToString(old["base_cid"])
			dst["root_paths_json"] = compatToString(old["root_paths_str"])
			dst["cron_enabled"] = compatToBool(old["enable_cron"])
			dst["local_proxy_mode"] = compatToInt64(old["local_proxy"])
			dst["cron_expression"] = compatToString(old["cron"])
			dst["video_exts_json"] = compatToString(old["video_ext"])
			dst["meta_exts_json"] = compatToString(old["meta_ext"])
			dst["exclude_names_json"] = compatToString(old["exclude_name"])
			excludeRegex := compatToString(old["exclude_name_regex"])
			if excludeRegex == "" {
				excludeRegex = "[]"
			}
			dst["exclude_name_regexes_json"] = excludeRegex
			dst["missing_meta_upload_mode"] = compatToInt64(old["upload_meta"])
			dst["download_meta_mode"] = compatToInt64(old["download_meta"])
			dst["prune_empty_dirs_mode"] = compatToInt64(old["delete_dir"])
			dst["strm_url_path_mode"] = compatToInt64(old["add_path"])
			return nil
		}
	case "sync_files":
		// Gate A Lock B3 四类来源字段精确去过载。
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("sync_files", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("sync_files", old, dst, [2]string{"m_time", "modified_at"}); err != nil {
				return err
			}
			sourceType := models.SourceType(compatToString(old["source_type"]))
			fileID := compatToString(old["file_id"])
			oldPickCode := compatToString(old["pick_code"])
			oldSHA1 := compatToString(old["sha1"])
			oldOpenlistObjID := compatToString(old["openlist_object_id"])
			oldOpenlistSHA1 := compatToString(old["openlist_sha1"])
			oldOpenlistMD5 := compatToString(old["openlist_md5"])

			dst["remote_dir_path"] = compatToString(old["path"])
			switch sourceType {
			case models.SourceType115:
				dst["remote_object_id"] = fileID
				dst["v115_pick_code"] = oldPickCode
				dst["content_sha1"] = oldSHA1
				dst["content_md5"] = ""
			case models.SourceTypeBaiduPan:
				dst["remote_object_id"] = oldPickCode
				dst["v115_pick_code"] = ""
				dst["content_sha1"] = ""
				dst["content_md5"] = oldSHA1
			case models.SourceTypeOpenList:
				dst["remote_object_id"] = oldOpenlistObjID
				dst["v115_pick_code"] = ""
				dst["content_sha1"] = oldOpenlistSHA1
				dst["content_md5"] = oldOpenlistMD5
			default:
				dst["remote_object_id"] = ""
				dst["v115_pick_code"] = ""
				dst["content_sha1"] = ""
				dst["content_md5"] = ""
			}
			return nil
		}
	case "sync_root_evidences":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("sync_root_evidences", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("sync_root_evidences", old, dst,
				[2]string{"observed_at", "observed_at"},
				[2]string{"invalidated_at", "invalidated_at"},
			); err != nil {
				return err
			}
			dst["account_identity"] = embyUpgradeCtx.MapAccountIdentity(compatToString(dst["account_identity"]))
			return nil
		}
	case "sync_path_scrape_paths":
		return func(old, dst map[string]any) error {
			return scaleCompatBaseModelTimestamps("sync_path_scrape_paths", old, dst)
		}
	case "directory_upload_rules":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("directory_upload_rules", old, dst); err != nil {
				return err
			}
			ruleID := compatToUint(old["id"])
			spID := compatToUint(old["sync_path_id"])
			enabled := compatToBool(old["enabled"])
			var parent *compatSyncPathInfo
			sourceType := models.SourceType115
			if spID == 0 {
				dst["sync_path_id"] = nil
			} else {
				dst["sync_path_id"] = int64(spID)
				if info, ok := dirCtx.syncPaths[spID]; ok {
					parent = &info
					if !info.DirectoryUploadEnabled {
						enabled = false
					}
					if info.SourceType != "" {
						sourceType = info.SourceType
					}
				}
			}
			dst["enabled"] = enabled
			dst["name"] = deriveCompatDirectoryUploadRuleName(ruleID, compatToString(old["monitor_path"]), parent)
			dst["source_type"] = string(sourceType)
			dst["ignore_patterns_json"] = compatToString(old["ignore_patterns_str"])
			dst["strm_enabled"] = true
			dst["local_strm_path"] = ""
			dst["custom_strm_config"] = false
			dst["strm_base_url"] = ""
			dst["strm_url_path_mode"] = int64(-1)
			dst["video_exts_json"] = ""
			dst["meta_exts_json"] = ""
			dst["exclude_names_json"] = ""
			dst["exclude_name_regexes_json"] = "[]"
			dst["min_video_size_bytes"] = nil
			if rawMin, exists := old["min_video_size_mb"]; exists && rawMin != nil {
				minMB, err := compatSignedInt64(rawMin, "directory_upload_rules.min_video_size_mb")
				if err != nil {
					return err
				}
				if minMB >= 0 {
					bytesVal, ok := helpers.SafeMultiplyInt64(minMB, compatBytesPerMiB)
					if !ok {
						return fmt.Errorf("%w：directory_upload_rules.min_video_size_mb 字节换算溢出（%d）", ErrArchiveInvalid, minMB)
					}
					dst["min_video_size_bytes"] = bytesVal
				}
			}
			dst["refresh_media_servers"] = true
			return nil
		}
	case "directory_upload_processed_files":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("directory_upload_processed_files", old, dst); err != nil {
				return err
			}
			dst["replaced_remote_file_id"] = ""
			return scaleCompatTimestampColumns("directory_upload_processed_files", old, dst,
				[2]string{"processed_at", "processed_at"},
				[2]string{"last_seen_at", "last_seen_at"},
			)
		}
	case "sync_path_idempotency_records":
		return func(old, dst map[string]any) error {
			return scaleCompatBaseModelTimestamps("sync_path_idempotency_records", old, dst)
		}
	case "scrape_settings":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("scrape_settings", old, dst); err != nil {
				return err
			}
			aiMode := compatToString(old["enable_ai"])
			if aiMode == "" {
				aiMode = string(models.AiActionAssist)
			}
			dst["ai_mode"] = aiMode
			dst["ai_timeout_seconds"] = compatToInt64(old["ai_timeout"])
			dst["ai_protocol"] = "openai_chat"
			dst["ai_enable_proxy"] = false
			return nil
		}
	case "scrape_paths":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("scrape_paths", old, dst); err != nil {
				return err
			}
			minVideoFileSize, err := compatSignedInt64(old["min_video_file_size"], "scrape_paths.min_video_file_size")
			if err != nil {
				return err
			}
			if minVideoFileSize <= 0 {
				dst["min_video_size_bytes"] = int64(0)
			} else {
				bytesVal, ok := helpers.SafeMultiplyInt64(minVideoFileSize, compatBytesPerMiB)
				if !ok {
					return fmt.Errorf("%w：scrape_paths.min_video_file_size 字节换算溢出（%d）", ErrArchiveInvalid, minVideoFileSize)
				}
				dst["min_video_size_bytes"] = bytesVal
			}
			lastCronRunAt, err := parseCompatTimestampToUnixMilli(old["last_cron_run"], "scrape_paths.last_cron_run")
			if err != nil {
				return err
			}
			nextCronRunAt, err := parseCompatTimestampToUnixMilli(old["next_cron_run"], "scrape_paths.next_cron_run")
			if err != nil {
				return err
			}
			dst["delete_keywords_json"] = compatToString(old["deleted_keyword"])
			dst["video_exts_json"] = compatToString(old["video_ext"])
			dst["category_enabled"] = compatToBool(old["enable_category"])
			dst["ai_mode"] = compatToString(old["enable_ai"])
			dst["fanart_tv_enabled"] = compatToBool(old["enable_fanart_tv"])
			dst["cron_enabled"] = resolveCompatScrapePathCronEnabled(old)
			dst["last_cron_run_at"] = lastCronRunAt
			dst["next_cron_run_at"] = nextCronRunAt
			return nil
		}
	case "movie_categories":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("movie_categories", old, dst); err != nil {
				return err
			}
			dst["genre_ids_json"] = compatToString(old["genre_ids"])
			dst["languages_json"] = compatToString(old["language"])
			return nil
		}
	case "tv_show_categories":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("tv_show_categories", old, dst); err != nil {
				return err
			}
			dst["genre_ids_json"] = compatToString(old["genre_ids"])
			dst["countries_json"] = compatToString(old["countries"])
			return nil
		}
	case "scrape_path_categories":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("scrape_path_categories", old, dst); err != nil {
				return err
			}
			dst["dest_dir_id"] = compatToString(old["file_id"])
			return nil
		}
	case "scrape_media_files":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("scrape_media_files", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("scrape_media_files", old, dst,
				[2]string{"scan_time", "scanned_at"},
				[2]string{"scrape_time", "scraped_at"},
				[2]string{"rename_time", "renamed_at"},
				[2]string{"re_scrape_time", "re_scraped_at"},
			); err != nil {
				return err
			}
			dst["subtitle_files_json"] = compatToString(old["subtitle_file_json"])
			dst["category_enabled"] = compatToBool(old["enable_category"])
			dst["video_file_name"] = compatToString(old["video_filename"])
			dst["failure_reason"] = compatToString(old["failed_reason"])
			dst["re_scrape_needed"] = compatToBool(old["is_re_scrape"])
			dst["tv_renamed"] = compatToBool(old["tv_is_rename"])
			dst["season_renamed"] = compatToBool(old["season_is_rename"])
			return nil
		}
	case "media":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("media", old, dst); err != nil {
				return err
			}
			dst["runtime_minutes"] = compatToInt64(old["runtime"])
			dst["origin_countries_json"] = compatToString(old["original_country_json"])
			dst["catalog_code"] = compatToString(old["num"])
			dst["video_openlist_sign"] = compatToString(old["video_open_list_sign"])
			dst["subtitle_files_json"] = compatToString(old["subtitle_file_json"])
			return nil
		}
	case "media_seasons":
		return func(old, dst map[string]any) error {
			return scaleCompatBaseModelTimestamps("media_seasons", old, dst)
		}
	case "media_episodes":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("media_episodes", old, dst); err != nil {
				return err
			}
			dst["video_openlist_sign"] = compatToString(old["video_open_list_sign"])
			dst["subtitle_files_json"] = compatToString(old["subtitle_file_json"])
			return nil
		}
	case "scrape_strm_paths":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("scrape_strm_paths", old, dst); err != nil {
				return err
			}
			dst["sync_path_id"] = compatToInt64(old["strm_path_id"])
			return nil
		}
	case "request_stats":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("request_stats", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("request_stats", old, dst, [2]string{"request_time", "requested_at"}); err != nil {
				return err
			}
			dst["duration_ms"] = compatToInt64(old["duration"])
			return nil
		}
	case "emby_media_items":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_media_items", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("emby_media_items", old, dst,
				[2]string{"date_created_time", "item_created_at"},
				[2]string{"date_modified_time", "item_modified_at"},
				[2]string{"last_seen_at", "last_seen_at"},
			); err != nil {
				return err
			}
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
			return nil
		}
	case "emby_media_sync_files":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_media_sync_files", old, dst); err != nil {
				return err
			}
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
			// 保留 SQL NULL 身份，不把 NULL 悄悄替换成空字符串。
			if val, exists := old["emby_item_id"]; exists {
				if val == nil {
					dst["item_id"] = nil
				} else {
					dst["item_id"] = compatToString(val)
				}
			}
			return nil
		}
	case "emby_libraries":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_libraries", old, dst); err != nil {
				return err
			}
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
			dst["locations_json"] = "[]"
			return nil
		}
	case "emby_library_sync_paths":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_library_sync_paths", old, dst); err != nil {
				return err
			}
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
			return nil
		}
	case "emby_library_refresh_tasks":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_library_refresh_tasks", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("emby_library_refresh_tasks", old, dst,
				[2]string{"last_event_at", "last_event_at"},
				[2]string{"refresh_after_at", "refresh_after_at"},
				[2]string{"deadline_at", "deadline_at"},
				[2]string{"last_checked_at", "last_checked_at"},
				[2]string{"last_refresh_at", "last_refresh_at"},
			); err != nil {
				return err
			}
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
			if dst["server_id"] == nil {
				dst["server_id"] = ""
			}
			dst["target_name"] = compatToString(old["library_name"])
			syncPathIDs := compatToString(old["sync_path_ids_str"])
			if syncPathIDs == "" {
				syncPathIDs = "[]"
			}
			dst["sync_path_ids_json"] = syncPathIDs
			itemIDs := compatToString(old["item_ids_str"])
			if itemIDs == "" {
				itemIDs = "[]"
			}
			dst["item_ids_json"] = itemIDs
			return nil
		}
	case "emby_index_states":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_index_states", old, dst); err != nil {
				return err
			}
			kind := ensureMediaServerType(dst)
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, true)
			return nil
		}
	case "emby_item_states":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_item_states", old, dst); err != nil {
				return err
			}
			ensureMediaServerType(dst)
			dst["evidence_id"] = compatToInt64(old["snapshot_id"])
			dst["identity_key"] = embyUpgradeCtx.MapIdentityKey(compatToString(dst["identity_key"]))
			return nil
		}
	case "emby_item_evidences":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_item_evidences", old, dst); err != nil {
				return err
			}
			return upgradeCompatEmbyItemEvidenceRow(old, dst, keyRewrites, oldConfigKeyByKind, embyUpgradeCtx)
		}
	case "emby_webhook_records":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_webhook_records", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("emby_webhook_records", old, dst,
				[2]string{"next_attempt_at", "next_attempt_at"},
				[2]string{"observed_at", "observed_at"},
			); err != nil {
				return err
			}
			return upgradeCompatEmbyWebhookRecordRow(old, dst, keyRewrites, oldConfigKeyByKind, embyUpgradeCtx)
		}
	case "emby_webhook_targets":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_webhook_targets", old, dst); err != nil {
				return err
			}
			recordID := compatToUint(old["record_id"])
			dst["webhook_record_id"] = int64(recordID)
			if len(keyRewrites) > 0 {
				if curKey, _ := dst["server_config_key"].(string); curKey != "" {
					if recKind, known := webhookRecordTypeByID[recordID]; known {
						for _, rw := range keyRewrites {
							if rw.Kind == recKind && rw.OldServerConfigKey != rw.NewServerConfigKey && curKey == rw.OldServerConfigKey {
								dst["server_config_key"] = rw.NewServerConfigKey
								break
							}
						}
					} else {
						// 孤立目标行或未附带 webhook_records 的部分归档，按精确旧键匹配重写。
						for _, rw := range keyRewrites {
							if rw.OldServerConfigKey != rw.NewServerConfigKey && curKey == rw.OldServerConfigKey {
								dst["server_config_key"] = rw.NewServerConfigKey
								break
							}
						}
					}
				}
			}
			nextJSON, nextKey, changed, err := embyUpgradeCtx.UpgradeWebhookTargetJSON(
				compatToString(dst["target_json"]),
				compatToString(dst["target_key"]),
			)
			if err != nil {
				return fmt.Errorf("%w：%v", ErrArchiveInvalid, err)
			}
			if changed {
				dst["target_json"] = nextJSON
				dst["target_key"] = nextKey
			}
			return nil
		}
	case "emby_observed_evidence_indices":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_observed_evidence_indices", old, dst); err != nil {
				return err
			}
			kind := ensureMediaServerType(dst)
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, false)
			return nil
		}
	case "emby_item_memberships":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("emby_item_memberships", old, dst); err != nil {
				return err
			}
			kind := ensureMediaServerType(dst)
			dst["evidence_id"] = compatToInt64(old["snapshot_id"])
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, false)
			return nil
		}
	case "db_download_tasks":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("db_download_tasks", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("db_download_tasks", old, dst,
				[2]string{"start_time", "started_at"},
				[2]string{"end_time", "ended_at"},
				[2]string{"m_time", "m_time"},
				[2]string{"last_retry_time", "last_retried_at"},
			); err != nil {
				return err
			}
			dst["media_server_item_id"] = compatToString(old["emby_item_id"])
			dst["file_size"] = compatToInt64(old["size"])
			dst["error_message"] = compatToString(old["error"])
			return nil
		}
	case "db_upload_tasks":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("db_upload_tasks", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("db_upload_tasks", old, dst,
				[2]string{"local_mtime", "local_mtime"},
				[2]string{"rapid_wait_until", "rapid_wait_until"},
				[2]string{"start_time", "started_at"},
				[2]string{"end_time", "ended_at"},
				[2]string{"last_retry_time", "last_retried_at"},
				[2]string{"source_deleted_at", "source_deleted_at"},
			); err != nil {
				return err
			}
			if scaledMs, ok := dst["local_mtime"].(int64); ok {
				if exactMs, ok := recoverCompatSubsecondMtimeMs(scaledMs, compatToInt64(old["local_mtime_ns"])); ok {
					dst["local_mtime"] = exactMs
				}
			}
			dst["directory_upload_rule_id"] = nil
			if taskID := compatToUint(old["id"]); taskID > 0 {
				if ruleID, ok := dirCtx.uploadTaskRuleByID[taskID]; ok && ruleID > 0 {
					dst["directory_upload_rule_id"] = int64(ruleID)
				}
			}
			dst["remote_parent_id"] = compatToString(old["remote_path_id"])
			dst["remote_task_id"] = ""
			dst["error_message"] = compatToString(old["error"])
			return nil
		}
	case "upload_sessions":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("upload_sessions", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("upload_sessions", old, dst,
				[2]string{"local_mtime", "local_mtime"},
				[2]string{"last_init_at", "last_init_at"},
				[2]string{"last_resume_at", "last_resume_at"},
				[2]string{"rapid_wait_until", "rapid_wait_until"},
				[2]string{"last_progress_at", "last_progress_at"},
				[2]string{"upload_started_at", "upload_started_at"},
				[2]string{"completed_at", "completed_at"},
				[2]string{"completed_mtime", "completed_mtime"},
			); err != nil {
				return err
			}
			oldMtimeSec := compatToInt64(old["local_mtime"])
			newMtimeMs, _ := dst["local_mtime"].(int64)
			if oldMtimeSec > 0 && newMtimeMs > 0 {
				if uploadTaskID := compatToUint(old["upload_task_id"]); uploadTaskID > 0 {
					if exactMs, ok := dirCtx.uploadTaskExactMtimeMsByID[uploadTaskID]; ok && (exactMs/1000)*1000 == newMtimeMs {
						newMtimeMs = exactMs
						dst["local_mtime"] = exactMs
					}
				}
				oldFileSize := compatToInt64(old["file_size"])
				fileSHA1 := compatToString(old["file_sha1"])
				preid := compatToString(old["preid"])
				curSig := compatToString(old["local_signature"])
				expectedOldSig := fmt.Sprintf("%d:%d:%s:%s", oldFileSize, oldMtimeSec, fileSHA1, preid)
				if curSig != "" && curSig == expectedOldSig {
					dst["local_signature"] = fmt.Sprintf("%d:%d:%s:%s", oldFileSize, newMtimeMs, fileSHA1, preid)
				}
			}
			return nil
		}
	case "strm_generation_tasks":
		return func(old, dst map[string]any) error {
			if err := scaleCompatBaseModelTimestamps("strm_generation_tasks", old, dst); err != nil {
				return err
			}
			if err := scaleCompatTimestampColumns("strm_generation_tasks", old, dst,
				[2]string{"mtime", "mtime"},
				[2]string{"last_retry_time", "last_retried_at"},
			); err != nil {
				return err
			}
			dst["local_target_dir"] = compatToString(old["local_target_dir"])
			dst["refresh_media_servers"] = compatToBool(old["refresh_emby"])
			dst["remote_paths_json"] = compatToString(old["remote_paths_str"])
			refreshTargets := compatToString(old["refresh_targets_str"])
			if refreshTargets == "" {
				refreshTargets = "[]"
			}
			dst["refresh_targets_json"] = refreshTargets
			dst["request_id"] = ""
			dst["directory_upload_rule_id"] = nil
			if uploadTaskID := compatToUint(old["upload_task_id"]); uploadTaskID > 0 {
				if ruleID, ok := dirCtx.uploadTaskRuleByID[uploadTaskID]; ok && ruleID > 0 {
					dst["directory_upload_rule_id"] = int64(ruleID)
				}
			}
			return nil
		}
	case "notification_channels", "telegram_channel_configs", "meo_w_channel_configs",
		"bark_channel_configs", "custom_webhook_channel_configs":
		return func(old, dst map[string]any) error {
			createdAt, err := parseCompatTimestampToUnixMilli(old["created_at"], v74Table+".created_at")
			if err != nil {
				return err
			}
			updatedAt, err := parseCompatTimestampToUnixMilli(old["updated_at"], v74Table+".updated_at")
			if err != nil {
				return err
			}
			dst["created_at"] = createdAt
			dst["updated_at"] = updatedAt
			return nil
		}
	case "server_chan_channel_configs":
		return func(old, dst map[string]any) error {
			createdAt, err := parseCompatTimestampToUnixMilli(old["created_at"], "server_chan_channel_configs.created_at")
			if err != nil {
				return err
			}
			updatedAt, err := parseCompatTimestampToUnixMilli(old["updated_at"], "server_chan_channel_configs.updated_at")
			if err != nil {
				return err
			}
			dst["created_at"] = createdAt
			dst["updated_at"] = updatedAt
			if val, exists := old["sckey"]; exists {
				dst["sc_key"] = compatToString(val)
			} else if val, exists := old["sc_key"]; exists {
				dst["sc_key"] = compatToString(val)
			}
			return nil
		}
	default:
		return nil
	}
}

func upgradeCompatEmbyItemEvidenceRow(
	old, dst map[string]any,
	keyRewrites []compatMediaServerKeyRewrite,
	oldConfigKeyByKind map[models.MediaServerType]string,
	embyUpgradeCtx *models.EmbyV74UpgradeContext,
) error {
	row := dst
	if row == nil {
		row = maps.Clone(old)
	}
	kind := ensureMediaServerType(row)
	oldRowConfigKey := compatToString(old["config_key"])
	applyCompatKeyRewritesToRow(kind, row, keyRewrites, true)
	oldConfigKey := oldRowConfigKey
	if oldConfigKey == "" {
		oldConfigKey = oldConfigKeyByKind[kind]
	}
	ev := models.EmbyItemEvidence{
		MediaServerType: kind,
		ServerID:        compatToString(row["server_id"]),
		ConfigKey:       compatToString(row["config_key"]),
		ServerConfigKey: compatToString(row["server_config_key"]),
		ItemID:          compatToString(row["item_id"]),
		Generation:      compatToInt64(row["generation"]),
		IdentityKey:     compatToString(row["identity_key"]),
		EvidenceKey:     compatToString(row["evidence_key"]),
		ItemJSON:        compatToString(row["item_json"]),
		SourcesJSON:     compatToString(row["sources_json"]),
		FilesJSON:       compatToString(row["files_json"]),
		SidecarsJSON:    compatToString(row["sidecars_json"]),
	}
	changed, err := embyUpgradeCtx.UpgradeItemEvidencePayload(&ev, oldConfigKey)
	if err != nil {
		return fmt.Errorf("%w：%v", ErrArchiveInvalid, err)
	}
	if changed && dst != nil {
		dst["identity_key"] = ev.IdentityKey
		dst["evidence_key"] = ev.EvidenceKey
		dst["item_json"] = ev.ItemJSON
		dst["sources_json"] = ev.SourcesJSON
		dst["files_json"] = ev.FilesJSON
		dst["sidecars_json"] = ev.SidecarsJSON
	}
	return nil
}

func upgradeCompatEmbyWebhookRecordRow(
	old, dst map[string]any,
	keyRewrites []compatMediaServerKeyRewrite,
	oldConfigKeyByKind map[models.MediaServerType]string,
	embyUpgradeCtx *models.EmbyV74UpgradeContext,
) error {
	row := dst
	if row == nil {
		row = maps.Clone(old)
	}
	kind := ensureMediaServerType(row)
	applyCompatKeyRewritesToRow(kind, row, keyRewrites, false)
	for _, rw := range keyRewrites {
		if rw.Kind != kind {
			continue
		}
		if raw := compatToString(row["input_json"]); strings.TrimSpace(raw) != "" {
			updated, changed, err := rewriteCompatJSONConfigKeys(raw, rw)
			if err != nil {
				return fmt.Errorf("%w：重写 webhook input_json 配置键失败：%v", ErrArchiveInvalid, err)
			}
			if changed {
				row["input_json"] = updated
			}
		}
		if raw := compatToString(row["plan_json"]); strings.TrimSpace(raw) != "" {
			updated, changed, err := rewriteCompatJSONConfigKeys(raw, rw)
			if err != nil {
				return fmt.Errorf("%w：重写 webhook plan_json 配置键失败：%v", ErrArchiveInvalid, err)
			}
			if changed {
				row["plan_json"] = updated
			}
		}
	}
	oldConfigKey := oldConfigKeyByKind[kind]
	if raw := compatToString(row["input_json"]); strings.TrimSpace(raw) != "" {
		updated, changed, err := embyUpgradeCtx.UpgradeDeletionInputJSON(raw, oldConfigKey)
		if err != nil {
			return fmt.Errorf("%w：%v", ErrArchiveInvalid, err)
		}
		if changed && dst != nil {
			dst["input_json"] = updated
		}
	}
	if raw := compatToString(row["plan_json"]); strings.TrimSpace(raw) != "" {
		updated, changed, err := embyUpgradeCtx.UpgradeDeletionPlanJSON(raw, oldConfigKey)
		if err != nil {
			return fmt.Errorf("%w：%v", ErrArchiveInvalid, err)
		}
		if changed && dst != nil {
			dst["plan_json"] = updated
		}
	}
	if raw := compatToString(row["observation_json"]); strings.TrimSpace(raw) != "" {
		updated, changed, err := embyUpgradeCtx.UpgradeObservationJSON(raw)
		if err != nil {
			return fmt.Errorf("%w：%v", ErrArchiveInvalid, err)
		}
		if changed && dst != nil {
			dst["observation_json"] = updated
		}
	}
	return nil
}

func buildCompatMergedMediaServerConfigs(embyRows, jellyfinRows []map[string]any) ([]map[string]any, []compatMediaServerKeyRewrite, error) {
	return buildCompatMergedMediaServerConfigsWithPreserved(embyRows, jellyfinRows, nil)
}

func buildCompatMergedMediaServerConfigsWithPreserved(embyRows, jellyfinRows, preservedRows []map[string]any) ([]map[string]any, []compatMediaServerKeyRewrite, error) {
	rows := make([]map[string]any, 0, len(preservedRows)+2)
	var rewrites []compatMediaServerKeyRewrite
	usedIDs := make(map[uint]bool)
	var maxID uint
	for _, preserved := range preservedRows {
		rowCopy := maps.Clone(preserved)
		id := compatToUint(rowCopy["id"])
		if id > 0 {
			usedIDs[id] = true
			if id > maxID {
				maxID = id
			}
		}
		rows = append(rows, rowCopy)
	}

	convert := func(kind models.MediaServerType, tableName string, old map[string]any, urlCol, keyCol string) error {
		createdAt, err := scaleCompatTimestampMs(old["created_at"], tableName+".created_at")
		if err != nil {
			return err
		}
		updatedAt, err := scaleCompatTimestampMs(old["updated_at"], tableName+".updated_at")
		if err != nil {
			return err
		}
		lastSyncedAt, err := scaleCompatTimestampMs(old["last_sync_time"], tableName+".last_sync_time")
		if err != nil {
			return err
		}
		lastFullSyncAt, err := scaleCompatTimestampMs(old["last_full_sync_at"], tableName+".last_full_sync_at")
		if err != nil {
			return err
		}
		lastIncrementalSyncAt, err := scaleCompatTimestampMs(old["last_incremental_sync_at"], tableName+".last_incremental_sync_at")
		if err != nil {
			return err
		}
		lastSavedCursorAt, err := scaleCompatTimestampMs(old["last_saved_cursor_at"], tableName+".last_saved_cursor_at")
		if err != nil {
			return err
		}
		startedAt, err := scaleCompatTimestampMs(old["started_at"], tableName+".started_at")
		if err != nil {
			return err
		}

		oldID := compatToUint(old["id"])
		oldURL := compatToString(old[urlCol])
		oldKey := compatToString(old[keyCol])
		oldSyncEnabledInt := int(compatToInt64(old["sync_enabled"]))
		oldSyncAllInt := int(compatToInt64(old["sync_all_libraries"]))
		oldSelectedLibs := compatToString(old["selected_libraries"])
		oldPathMappingsJSON := compatToString(old["path_mappings_json"])
		if strings.TrimSpace(oldSelectedLibs) == "" {
			oldSelectedLibs = "[]"
		}
		if strings.TrimSpace(oldPathMappingsJSON) == "" {
			oldPathMappingsJSON = "[]"
		}
		mappings, err := models.ParseEmbyPathMappingsJSON(oldPathMappingsJSON)
		if err != nil {
			if helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
				helpers.AppLogger.Warnf("恢复旧 %s 路径映射解析失败，保留原 JSON：%v", kind, err)
			}
			mappings = nil
		}

		newID := oldID
		if newID == 0 || usedIDs[newID] {
			newID = maxID + 1
		}
		usedIDs[newID] = true
		if newID > maxID {
			maxID = newID
		}

		syncCron := compatToString(old["sync_cron"])
		if syncCron == "" {
			syncCron = "0 * * * *"
		}
		syncMode := compatToString(old["sync_mode"])
		if syncMode == "" {
			syncMode = models.EmbySyncModeIdle
		}

		syncEnabledBool := compatToBool(old["sync_enabled"])
		syncAllBool := compatToBool(old["sync_all_libraries"])

		cfg := models.MediaServerConfig{
			BaseModel:         models.BaseModel{ID: newID},
			MediaServerType:   kind,
			ServerURL:         oldURL,
			APIKey:            oldKey,
			SyncEnabled:       syncEnabledBool,
			SyncAllLibraries:  syncAllBool,
			SelectedLibraries: oldSelectedLibs,
			PathMappings:      mappings,
		}
		oldServerKey := models.LegacyV74EmbyServerConfigIdentity(oldID, oldURL, oldKey)
		oldConfigKey := models.LegacyV74EmbyConfigIdentity(oldID, oldURL, oldKey, oldSyncEnabledInt, oldSyncAllInt, oldSelectedLibs, mappings)
		newServerKey := models.EmbyServerConfigIdentity(&cfg)
		newConfigKey := models.EmbyConfigIdentity(&cfg)
		if oldServerKey != newServerKey || oldConfigKey != newConfigKey {
			rewrites = append(rewrites, compatMediaServerKeyRewrite{
				Kind:               kind,
				OldServerConfigKey: oldServerKey,
				NewServerConfigKey: newServerKey,
				OldConfigKey:       oldConfigKey,
				NewConfigKey:       newConfigKey,
			})
		}

		rows = append(rows, map[string]any{
			"id":                            int64(newID),
			"created_at":                    createdAt,
			"updated_at":                    updatedAt,
			"media_server_type":             string(kind),
			"server_url":                    oldURL,
			"api_key":                       oldKey,
			"last_synced_at":                lastSyncedAt,
			"enabled":                       compatToBool(old["enabled"]),
			"sync_enabled":                  syncEnabledBool,
			"sync_all_libraries":            syncAllBool,
			"delete_netdisk_enabled":        compatToBool(old["enable_delete_netdisk"]),
			"refresh_library_enabled":       compatToBool(old["enable_refresh_library"]),
			"media_notification_enabled":    compatToBool(old["enable_media_notification"]),
			"extract_media_info_enabled":    compatToBool(old["enable_extract_media_info"]),
			"webhook_auth_enabled":          compatToBool(old["enable_auth"]),
			"daily_first_full_sync_enabled": compatToBool(old["enable_daily_first_full_sync"]),
			"playback_overview_enabled":     compatToBool(old["enable_playback_overview"]),
			"playback_progress_enabled":     compatToBool(old["enable_playback_progress"]),
			"sync_cron":                     syncCron,
			"last_full_sync_at":             lastFullSyncAt,
			"last_incremental_sync_at":      lastIncrementalSyncAt,
			"last_saved_cursor_at":          lastSavedCursorAt,
			"last_processed_count":          compatToInt64(old["last_processed_count"]),
			"last_success_sync_mode":        compatToString(old["last_success_sync_mode"]),
			"last_error":                    compatToString(old["last_error"]),
			"is_running":                    compatToBool(old["is_running"]),
			"sync_mode":                     syncMode,
			"started_at":                    startedAt,
			"selected_libraries":            oldSelectedLibs,
			"path_mappings_json":            oldPathMappingsJSON,
			"proxy_options_json":            "{}",
			"custom_assets_json":            "[]",
		})
		return nil
	}

	selectFirstByID := func(tableName string, input []map[string]any) map[string]any {
		sorted := slices.Clone(input)
		slices.SortStableFunc(sorted, func(a, b map[string]any) int {
			return cmp.Compare(compatToUint(a["id"]), compatToUint(b["id"]))
		})
		if len(sorted) > 1 && helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
			helpers.AppLogger.Warnf("恢复旧 %s 表存在 %d 条记录，将仅保留 id=%d 的首条记录", tableName, len(sorted), compatToUint(sorted[0]["id"]))
		}
		return sorted[0]
	}

	if len(embyRows) > 0 {
		if err := convert(models.MediaServerEmby, "emby_config", selectFirstByID("emby_config", embyRows), "emby_url", "emby_api_key"); err != nil {
			return nil, nil, err
		}
	}
	if len(jellyfinRows) > 0 {
		if err := convert(models.MediaServerJellyfin, "jellyfin_config", selectFirstByID("jellyfin_config", jellyfinRows), "jellyfin_url", "jellyfin_api_key"); err != nil {
			return nil, nil, err
		}
	}
	return rows, rewrites, nil
}

func loadExistingMediaServerConfigRows(database *gorm.DB, kind models.MediaServerType) ([]map[string]any, error) {
	var existing []models.MediaServerConfig
	if err := database.Session(&gorm.Session{SkipHooks: true}).
		Where("media_server_type = ?", string(kind)).
		Order("id ASC").
		Find(&existing).Error; err != nil {
		return nil, fmt.Errorf("读取目标库现有 %s 配置失败：%w", kind, err)
	}
	rows := make([]map[string]any, 0, len(existing))
	for _, cfg := range existing {
		rows = append(rows, map[string]any{
			"id":                            int64(cfg.ID),
			"created_at":                    cfg.CreatedAt,
			"updated_at":                    cfg.UpdatedAt,
			"media_server_type":             string(cfg.MediaServerType),
			"server_url":                    cfg.ServerURL,
			"api_key":                       cfg.APIKey,
			"last_synced_at":                cfg.LastSyncedAt,
			"enabled":                       cfg.Enabled,
			"sync_enabled":                  cfg.SyncEnabled,
			"sync_all_libraries":            cfg.SyncAllLibraries,
			"delete_netdisk_enabled":        cfg.DeleteNetdiskEnabled,
			"refresh_library_enabled":       cfg.RefreshLibraryEnabled,
			"media_notification_enabled":    cfg.MediaNotificationEnabled,
			"extract_media_info_enabled":    cfg.ExtractMediaInfoEnabled,
			"webhook_auth_enabled":          cfg.WebhookAuthEnabled,
			"daily_first_full_sync_enabled": cfg.DailyFirstFullSyncEnabled,
			"playback_overview_enabled":     cfg.PlaybackOverviewEnabled,
			"playback_progress_enabled":     cfg.PlaybackProgressEnabled,
			"sync_cron":                     cfg.SyncCron,
			"last_full_sync_at":             cfg.LastFullSyncAt,
			"last_incremental_sync_at":      cfg.LastIncrementalSyncAt,
			"last_saved_cursor_at":          cfg.LastSavedCursorAt,
			"last_processed_count":          cfg.LastProcessedCount,
			"last_success_sync_mode":        cfg.LastSuccessSyncMode,
			"last_error":                    cfg.LastError,
			"is_running":                    cfg.IsRunning,
			"sync_mode":                     cfg.SyncMode,
			"started_at":                    cfg.StartedAt,
			"selected_libraries":            cfg.SelectedLibraries,
			"path_mappings_json":            cfg.PathMappingsJSON,
			"proxy_options_json":            normalizeCompatProxyOptionsJSON(cfg.ProxyOptionsJSON),
			"custom_assets_json":            cfg.CustomAssetsJSON,
		})
	}
	return rows, nil
}

func normalizeCompatProxyOptionsJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return raw
	}
	opts, err := models.ParseEmbyProxyOptions(trimmed)
	if err != nil {
		return raw
	}
	encoded, err := models.MarshalEmbyProxyOptions(opts)
	if err != nil {
		return raw
	}
	return encoded
}

// adaptMediaServerProxyOptionsRestorePlan 在恢复 media_server_configs 时清理已移除的代理参数键。
func adaptMediaServerProxyOptionsRestorePlan(plan *restorePlan) {
	if plan == nil {
		return
	}
	for i := range plan.tables {
		table := &plan.tables[i]
		if table.schema.Table != "media_server_configs" || table.readRows == nil {
			continue
		}
		readRows := table.readRows
		table.readRows = func(consume func(map[string]any) error) error {
			return readRows(func(row map[string]any) error {
				if raw, ok := row["proxy_options_json"].(string); ok {
					row["proxy_options_json"] = normalizeCompatProxyOptionsJSON(raw)
				}
				return consume(row)
			})
		}
	}
}

func resolveCompatScrapePathCronEnabled(row map[string]any) bool {
	if raw, ok := row["enable_cron"]; ok && raw != nil {
		return compatToBool(raw)
	}
	return compatToBool(row["cron_enabled"]) || compatToInt64(row["cron_enabled"]) != 0
}

func ensureMediaServerType(dst map[string]any) models.MediaServerType {
	raw := compatToString(dst["media_server_type"])
	if raw == "" {
		raw = string(models.MediaServerEmby)
		dst["media_server_type"] = raw
	}
	return models.MediaServerType(raw)
}

func applyCompatKeyRewritesToRow(kind models.MediaServerType, dst map[string]any, rewrites []compatMediaServerKeyRewrite, includeConfigKey bool) {
	for _, rw := range rewrites {
		if rw.Kind != kind {
			continue
		}
		if rw.OldServerConfigKey != rw.NewServerConfigKey {
			if cur, ok := dst["server_config_key"].(string); ok && cur == rw.OldServerConfigKey {
				dst["server_config_key"] = rw.NewServerConfigKey
			}
		}
		if includeConfigKey && rw.OldConfigKey != rw.NewConfigKey {
			if cur, ok := dst["config_key"].(string); ok && cur == rw.OldConfigKey {
				dst["config_key"] = rw.NewConfigKey
			}
		}
	}
}

func rewriteCompatJSONConfigKeys(raw string, rw compatMediaServerKeyRewrite) (string, bool, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return raw, false, err
	}
	changed := rewriteCompatJSONValueConfigKeys(parsed, rw)
	if !changed {
		return raw, false, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return raw, false, err
	}
	return strings.TrimSuffix(buf.String(), "\n"), true, nil
}

func rewriteCompatJSONValueConfigKeys(v any, rw compatMediaServerKeyRewrite) bool {
	changed := false
	switch node := v.(type) {
	case map[string]any:
		for key, val := range node {
			if strVal, ok := val.(string); ok {
				if key == "server_config_key" && rw.OldServerConfigKey != rw.NewServerConfigKey && strVal == rw.OldServerConfigKey {
					node[key] = rw.NewServerConfigKey
					changed = true
					continue
				}
				if key == "config_key" && rw.OldConfigKey != rw.NewConfigKey && strVal == rw.OldConfigKey {
					node[key] = rw.NewConfigKey
					changed = true
					continue
				}
			}
			if rewriteCompatJSONValueConfigKeys(val, rw) {
				changed = true
			}
		}
	case []any:
		for _, item := range node {
			if rewriteCompatJSONValueConfigKeys(item, rw) {
				changed = true
			}
		}
	}
	return changed
}

func copyMatchingCompatColumns(oldRow map[string]any, targetCols []string) map[string]any {
	dst := make(map[string]any, len(targetCols))
	for _, col := range targetCols {
		if val, exists := oldRow[col]; exists {
			dst[col] = val
		}
	}
	return dst
}

func deriveCompatDirectoryUploadRuleName(ruleID uint, monitorPath string, parent *compatSyncPathInfo) string {
	cleanPathBase := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return ""
		}
		normalized := strings.TrimRight(strings.ReplaceAll(trimmed, "\\", "/"), "/")
		if normalized == "" {
			return ""
		}
		base := pathpkg.Base(normalized)
		if base == "" || base == "." || base == "/" {
			return ""
		}
		return base
	}
	if base := cleanPathBase(monitorPath); base != "" {
		return base
	}
	if parent != nil {
		if base := cleanPathBase(parent.RemotePath); base != "" {
			return base
		}
		if base := cleanPathBase(parent.LocalPath); base != "" {
			return base
		}
	}
	return fmt.Sprintf("监控规则-%d", ruleID)
}

func compatCleanLocalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", string(filepath.Separator))
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func compatIsLocalPathWithin(path, monitorPath string) bool {
	if path == "" || monitorPath == "" || path == monitorPath {
		return false
	}
	rel, err := filepath.Rel(monitorPath, path)
	if err != nil {
		return false
	}
	return rel != "." &&
		rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(rel)
}

func compatCleanRemotePath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return pathpkg.Clean(p)
}

func compatIsRemotePathWithin(remotePath, basePath string) bool {
	if basePath == "/" {
		return strings.HasPrefix(remotePath, "/")
	}
	return remotePath == basePath || strings.HasPrefix(remotePath, basePath+"/")
}

func compatToString(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case []byte:
		return string(val)
	default:
		return fmt.Sprint(val)
	}
}

func compatToInt64(v any) int64 {
	switch val := v.(type) {
	case nil:
		return 0
	case int64:
		return val
	case int:
		return int64(val)
	case int32:
		return int64(val)
	case int16:
		return int64(val)
	case int8:
		return int64(val)
	case uint64:
		return int64(val)
	case uint:
		return int64(val)
	case uint32:
		return int64(val)
	case uint16:
		return int64(val)
	case uint8:
		return int64(val)
	case float64:
		return int64(val)
	case float32:
		return int64(val)
	case bool:
		if val {
			return 1
		}
		return 0
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
		return n
	case []byte:
		n, _ := strconv.ParseInt(strings.TrimSpace(string(val)), 10, 64)
		return n
	default:
		return 0
	}
}

func compatToUint(v any) uint {
	n := compatToInt64(v)
	if n < 0 {
		return 0
	}
	return uint(n)
}

func compatToBool(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case int64:
		return val != 0
	case int:
		return val != 0
	case int32:
		return val != 0
	case int16:
		return val != 0
	case int8:
		return val != 0
	case uint64:
		return val != 0
	case uint:
		return val != 0
	case float64:
		return val != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(val))
		return s == "1" || s == "true" || s == "t" || s == "yes"
	case []byte:
		s := strings.ToLower(strings.TrimSpace(string(val)))
		return s == "1" || s == "true" || s == "t" || s == "yes"
	default:
		return false
	}
}

func compatSignedInt64(v any, fieldName string) (int64, error) {
	switch val := v.(type) {
	case nil:
		return 0, nil
	case int64:
		return val, nil
	case int:
		return int64(val), nil
	case int32:
		return int64(val), nil
	case int16:
		return int64(val), nil
	case int8:
		return int64(val), nil
	case uint64:
		if val > math.MaxInt64 {
			return 0, fmt.Errorf("%w：%s 整数超出 int64 范围（%d）", ErrArchiveInvalid, fieldName, val)
		}
		return int64(val), nil
	case uint:
		if uint64(val) > math.MaxInt64 {
			return 0, fmt.Errorf("%w：%s 整数超出 int64 范围（%d）", ErrArchiveInvalid, fieldName, val)
		}
		return int64(val), nil
	case uint32:
		return int64(val), nil
	case uint16:
		return int64(val), nil
	case uint8:
		return int64(val), nil
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) || val >= float64(math.MaxInt64) || val < float64(math.MinInt64) {
			return 0, fmt.Errorf("%w：%s 数值超出 int64 范围", ErrArchiveInvalid, fieldName)
		}
		return int64(val), nil
	case float32:
		f64 := float64(val)
		if math.IsNaN(f64) || math.IsInf(f64, 0) || f64 >= float64(math.MaxInt64) || f64 < float64(math.MinInt64) {
			return 0, fmt.Errorf("%w：%s 数值超出 int64 范围", ErrArchiveInvalid, fieldName)
		}
		return int64(f64), nil
	case bool:
		if val {
			return 1, nil
		}
		return 0, nil
	case string:
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return 0, nil
		}
		n, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w：%s 整数格式无效（%q）", ErrArchiveInvalid, fieldName, val)
		}
		return n, nil
	case []byte:
		trimmed := strings.TrimSpace(string(val))
		if trimmed == "" {
			return 0, nil
		}
		n, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w：%s 整数格式无效（%q）", ErrArchiveInvalid, fieldName, string(val))
		}
		return n, nil
	default:
		return 0, nil
	}
}

func scaleCompatTimestampMs(raw any, fieldName string) (int64, error) {
	if raw == nil {
		return 0, nil
	}
	sec, err := compatSignedInt64(raw, fieldName)
	if err != nil {
		return 0, err
	}
	if sec == 0 {
		return 0, nil
	}
	ms, ok := helpers.SafeMultiplyInt64(sec, 1000)
	if !ok {
		return 0, fmt.Errorf("%w：%s 时间戳秒转毫秒溢出（%d）", ErrArchiveInvalid, fieldName, sec)
	}
	return ms, nil
}

func scaleCompatNullableTimestampMs(raw any, fieldName string) (any, error) {
	if raw == nil {
		return nil, nil
	}
	return scaleCompatTimestampMs(raw, fieldName)
}

func compatSplitLegacySyncScanResult(raw any) (any, any, error) {
	if raw == nil {
		return nil, nil, nil
	}
	var rawStr string
	switch v := raw.(type) {
	case string:
		rawStr = v
	case []byte:
		rawStr = string(v)
	case map[string]any, *realtime.SyncScanResult, realtime.SyncScanResult:
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, nil, fmt.Errorf("%w：syncs.scan_result 编码失败：%v", ErrArchiveInvalid, err)
		}
		rawStr = string(encoded)
	default:
		return nil, nil, fmt.Errorf("%w：syncs.scan_result 类型不支持（%T）", ErrArchiveInvalid, raw)
	}
	summaryJSON, failuresJSON, err := models.SplitLegacySyncScanResultJSON(&rawStr)
	if err != nil {
		return nil, nil, fmt.Errorf("%w：syncs.scan_result 无效：%v", ErrArchiveInvalid, err)
	}
	var summaryVal, failuresVal any
	if summaryJSON != nil {
		summaryVal = *summaryJSON
	}
	if failuresJSON != nil {
		failuresVal = *failuresJSON
	}
	return summaryVal, failuresVal, nil
}

func scaleCompatBaseModelTimestamps(tableName string, old, dst map[string]any) error {
	return scaleCompatTimestampColumns(tableName, old, dst,
		[2]string{"created_at", "created_at"},
		[2]string{"updated_at", "updated_at"},
	)
}

func scaleCompatTimestampColumns(tableName string, old, dst map[string]any, pairs ...[2]string) error {
	for _, pair := range pairs {
		ms, err := scaleCompatTimestampMs(old[pair[0]], tableName+"."+pair[0])
		if err != nil {
			return err
		}
		dst[pair[1]] = ms
	}
	return nil
}

// recoverCompatSubsecondMtimeMs 与 migrator_v75.recoverV74UploadSubsecondMtimeFromNS 保持 100% 语义对称：
// 仅当 local_mtime_ns 与已放大毫秒值属于同一整秒且含非零亚秒毫秒时，返回精确毫秒值。
func recoverCompatSubsecondMtimeMs(scaledMs, localMtimeNs int64) (int64, bool) {
	if scaledMs <= 0 || localMtimeNs <= 0 {
		return 0, false
	}
	nsTime := time.Unix(0, localMtimeNs).UTC()
	if nsTime.Unix()*1000 != scaledMs {
		return 0, false
	}
	exactMs := nsTime.UnixMilli()
	if exactMs == scaledMs {
		return 0, false
	}
	return exactMs, true
}

func parseCompatTimestampToUnixMilli(v any, fieldName string) (int64, error) {
	switch val := v.(type) {
	case nil:
		return 0, nil
	case int64, int, int32, int16, int8, uint64, uint, uint32, uint16, uint8, float64, float32:
		return scaleCompatTimestampMs(val, fieldName)
	case time.Time:
		if val.IsZero() || val.Year() <= 1 || val.Unix() < 0 {
			return 0, nil
		}
		return val.UTC().UnixMilli(), nil
	case []byte:
		return parseCompatTimestampStringToUnixMilli(string(val), fieldName)
	case string:
		return parseCompatTimestampStringToUnixMilli(val, fieldName)
	default:
		return 0, nil
	}
}

func parseCompatTimestampStringToUnixMilli(raw string, fieldName string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n == 0 {
			return 0, nil
		}
		ms, ok := helpers.SafeMultiplyInt64(n, 1000)
		if !ok {
			return 0, fmt.Errorf("%w：%s 时间戳秒转毫秒溢出（%d）", ErrArchiveInvalid, fieldName, n)
		}
		return ms, nil
	}
	if isCompatDecimalIntString(s) {
		return 0, fmt.Errorf("%w：%s 时间戳超出 int64 范围（%q）", ErrArchiveInvalid, fieldName, s)
	}
	if t, ok := parseCompatTimeLayout(s); ok {
		return t.UTC().UnixMilli(), nil
	}
	return 0, nil
}

func isCompatDecimalIntString(s string) bool {
	if s == "" {
		return false
	}
	start := 0
	if s[0] == '+' || s[0] == '-' {
		start = 1
	}
	if start >= len(s) {
		return false
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compatUnixSecondsToNano(sec int64) int64 {
	if sec <= 0 {
		return 0
	}
	if sec > math.MaxInt64/int64(time.Second) {
		return math.MaxInt64
	}
	return sec * int64(time.Second)
}

func parseCompatTimestampToUnixNano(v any) int64 {
	switch val := v.(type) {
	case nil:
		return 0
	case int64:
		return compatUnixSecondsToNano(val)
	case int:
		return compatUnixSecondsToNano(int64(val))
	case uint64:
		if val > math.MaxInt64 {
			return math.MaxInt64
		}
		return compatUnixSecondsToNano(int64(val))
	case uint:
		return compatUnixSecondsToNano(int64(val))
	case float64:
		return compatUnixSecondsToNano(int64(val))
	case time.Time:
		if val.IsZero() || val.Year() <= 1 || val.Unix() < 0 {
			return 0
		}
		return val.UnixNano()
	case []byte:
		return parseCompatTimestampStringToUnixNano(string(val))
	case string:
		return parseCompatTimestampStringToUnixNano(val)
	default:
		return 0
	}
}

func parseCompatTimestampStringToUnixNano(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return compatUnixSecondsToNano(n)
	}
	if t, ok := parseCompatTimeLayout(s); ok {
		return t.UnixNano()
	}
	return 0
}

func parseCompatTimeLayout(s string) (time.Time, bool) {
	tzLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05.999999999 +0000 UTC",
		"2006-01-02 15:04:05 +0000 UTC",
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
	}
	for _, layout := range tzLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			if t.IsZero() || t.Year() <= 1 || t.Unix() < 0 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	localLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			if t.IsZero() || t.Year() <= 1 || t.Unix() < 0 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	return time.Time{}, false
}
