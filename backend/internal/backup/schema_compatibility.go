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
	"qmediasync/internal/models"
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

type compatSyncPathInfo struct {
	ID                     uint
	SourceType             models.SourceType
	LocalPath              string
	RemotePath             string
	DirectoryUploadEnabled bool
}

type compatRuleInfo struct {
	ID             uint
	SyncPathID     *uint
	MonitorPath    string
	RemoteRootPath string
}

type compatDirectoryUploadContext struct {
	syncPaths           map[uint]compatSyncPathInfo
	rulesBySyncPath     map[uint][]compatRuleInfo
	ruleByID            map[uint]compatRuleInfo
	processedRuleByTask map[uint]uint
	uploadTaskRuleByID  map[uint]uint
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
		syncPaths:           make(map[uint]compatSyncPathInfo),
		rulesBySyncPath:     make(map[uint][]compatRuleInfo),
		ruleByID:            make(map[uint]compatRuleInfo),
		processedRuleByTask: make(map[uint]uint),
		uploadTaskRuleByID:  make(map[uint]uint),
	}
	webhookRecordTypeByID := make(map[uint]models.MediaServerType)

	var embyConfigRows []map[string]any
	var jellyfinConfigRows []map[string]any
	var uploadTasksTable *restoreTable
	var notificationRulesTable *restoreTable
	hasDirectoryUploadRulesTable := false
	hasEmbyConfigTable := false
	hasJellyfinConfigTable := false

	// 第一遍轻量化预扫描：收集跨表关联所需的极小上下文（sync_paths、规则映射、媒体服务器配置、Webhook 类型、通知规则去重）。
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
		case "sync_paths":
			if err := src.readRows(func(row map[string]any) error {
				id := compatToUint(row["id"])
				enabled := true
				if val, exists := row["directory_upload_enabled"]; exists {
					enabled = compatToBool(val)
				}
				dirCtx.syncPaths[id] = compatSyncPathInfo{
					ID:                     id,
					SourceType:             models.SourceType(compatToString(row["source_type"])),
					LocalPath:              compatToString(row["local_path"]),
					RemotePath:             compatToString(row["remote_path"]),
					DirectoryUploadEnabled: enabled,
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
		case "emby_webhook_records":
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
	if uploadTasksTable != nil && (len(dirCtx.ruleByID) > 0 || len(dirCtx.processedRuleByTask) > 0) {
		if err := uploadTasksTable.readRows(func(row map[string]any) error {
			taskID := compatToUint(row["id"])
			if taskID == 0 {
				return nil
			}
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
			return nil
		}); err != nil {
			return err
		}
	}

	// 合并 emby_config + jellyfin_config -> media_server_configs，并按 Gate A Lock B2 计算配置键重写列表。
	var preservedMediaConfigs []map[string]any
	if hasEmbyConfigTable != hasJellyfinConfigTable && database != nil && database.Migrator().HasTable("media_server_configs") {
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
	mergedMediaConfigs, keyRewrites := buildCompatMergedMediaServerConfigsWithPreserved(embyConfigRows, jellyfinConfigRows, preservedMediaConfigs)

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
					dst["created_at"] = parseCompatTimestampToUnix(old["created_at"])
					dst["updated_at"] = parseCompatTimestampToUnix(old["updated_at"])
					return consume(dst)
				})
			}
		default:
			transform := v74ToV75RowTransform(tableName, defaultSettings, dirCtx, keyRewrites, webhookRecordTypeByID)
			if transform == nil {
				// 结构未变更的表（或测试模型），透传原读取闭包。
				dstTable.readRows = srcReadRows
			} else {
				dstTable.readRows = func(consume func(map[string]any) error) error {
					return srcReadRows(func(old map[string]any) error {
						dst := copyMatchingCompatColumns(old, dstCols)
						transform(old, dst)
						return consume(dst)
					})
				}
			}
		}

		newTables = append(newTables, dstTable)
	}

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
	webhookRecordTypeByID map[uint]models.MediaServerType,
) func(old, dst map[string]any) {
	switch v74Table {
	case "migrator":
		return func(_ map[string]any, dst map[string]any) {
			dst["schema_version"] = int64(models.MaxVersionCode)
		}
	case "backup_config":
		return func(old, dst map[string]any) {
			dst["enabled"] = compatToInt64(old["backup_enabled"])
			dst["cron_expression"] = compatToString(old["backup_cron"])
			dst["retention_days"] = compatToInt64(old["backup_retention"])
			dst["max_count"] = compatToInt64(old["backup_max_count"])
		}
	case "api_keys":
		return func(old, dst map[string]any) {
			dst["enabled"] = compatToBool(old["is_active"])
		}
	case "users":
		return func(old, dst map[string]any) {
			dst["password_hash"] = compatToString(old["password"])
			if val, exists := dst["singleton_key"]; !exists || val == nil {
				dst["singleton_key"] = int64(1)
			}
		}
	case "account":
		return func(old, dst map[string]any) {
			dst["custom_app_name"] = compatToString(old["app_id_name"])
			dst["access_token"] = compatToString(old["token"])
			dst["token_expires_at"] = compatToInt64(old["token_expiries_time"])
			dst["provider_user_id"] = compatToString(old["user_id"])
			dst["token_error"] = compatToString(old["token_failed_reason"])
		}
	case "fnos_proxy_config":
		return func(_ map[string]any, dst map[string]any) {
			if dst["path_mappings_json"] == nil || compatToString(dst["path_mappings_json"]) == "" {
				dst["path_mappings_json"] = "[]"
			}
		}
	case "settings":
		return func(old, dst map[string]any) {
			dst["download_qps"] = compatToInt64(old["download_threads"])
			dst["v115_api_qps"] = compatToInt64(old["file_detail_threads"])
			dst["outbound_proxy_url"] = compatToString(old["http_proxy"])
			dst["local_proxy_enabled"] = compatToInt64(old["local_proxy"])
			dst["cron_expression"] = compatToString(old["cron"])
			minVideoSize := compatToInt64(old["min_video_size"])
			if minVideoSize == 104857600 {
				minVideoSize = 100
			}
			dst["min_video_size_mb"] = minVideoSize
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

			dst["baidupan_api_qps"] = int64(defaultSettings.BaiduPanApiQPS)
			dst["github_mirror_url"] = ""
			dst["log_level"] = defaultSettings.LogLevel
			dst["log_max_size_mb"] = int64(defaultSettings.LogMaxSizeMB)
			dst["log_max_backups"] = int64(defaultSettings.LogMaxBackups)
			dst["log_max_age_days"] = int64(defaultSettings.LogMaxAgeDays)
			dst["trusted_origins_json"] = defaultSettings.TrustedOriginsJSON
			dst["trusted_proxies_json"] = defaultSettings.TrustedProxiesJSON
		}
	case "syncs":
		return func(old, dst map[string]any) {
			dst["total_files"] = compatToInt64(old["total"])
			dst["finished_at"] = compatToInt64(old["finish_at"])
			dst["new_strm_count"] = compatToInt64(old["new_strm"])
			dst["new_meta_count"] = compatToInt64(old["new_meta"])
			dst["new_upload_count"] = compatToInt64(old["new_upload"])
			dst["remote_scan_started_at"] = compatToInt64(old["net_file_start_at"])
			dst["remote_scan_finished_at"] = compatToInt64(old["net_file_finish_at"])
			dst["local_diff_started_at"] = compatToInt64(old["local_file_start_at"])
			dst["local_diff_finished_at"] = compatToInt64(old["local_file_finish_at"])
			dst["remote_root_id"] = compatToString(old["base_cid"])
			dst["failure_reason"] = compatToString(old["fail_reason"])
		}
	case "sync_paths":
		return func(old, dst map[string]any) {
			dst["remote_root_id"] = compatToString(old["base_cid"])
			dst["root_paths_json"] = compatToString(old["root_paths_str"])
			dst["cron_enabled"] = compatToBool(old["enable_cron"])
			dst["local_proxy_mode"] = compatToInt64(old["local_proxy"])
			dst["cron_expression"] = compatToString(old["cron"])
			dst["min_video_size_mb"] = compatToInt64(old["min_video_size"])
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
		}
	case "sync_files":
		// Gate A Lock B3 四类来源字段精确去过载。
		return func(old, dst map[string]any) {
			sourceType := models.SourceType(compatToString(old["source_type"]))
			fileID := compatToString(old["file_id"])
			oldPickCode := compatToString(old["pick_code"])
			oldSHA1 := compatToString(old["sha1"])
			oldOpenlistObjID := compatToString(old["openlist_object_id"])
			oldOpenlistSHA1 := compatToString(old["openlist_sha1"])
			oldOpenlistMD5 := compatToString(old["openlist_md5"])

			dst["modified_at"] = compatToInt64(old["m_time"])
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
		}
	case "directory_upload_rules":
		return func(old, dst map[string]any) {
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
			dst["min_video_size_mb"] = nil
			dst["refresh_media_servers"] = true
		}
	case "scrape_settings":
		return func(old, dst map[string]any) {
			aiMode := compatToString(old["enable_ai"])
			if aiMode == "" {
				aiMode = string(models.AiActionAssist)
			}
			dst["ai_mode"] = aiMode
			dst["ai_timeout_seconds"] = compatToInt64(old["ai_timeout"])
			dst["ai_protocol"] = "openai_chat"
			dst["ai_enable_proxy"] = false
		}
	case "scrape_paths":
		return func(old, dst map[string]any) {
			dst["delete_keywords_json"] = compatToString(old["deleted_keyword"])
			dst["video_exts_json"] = compatToString(old["video_ext"])
			dst["min_video_size_mb"] = compatToInt64(old["min_video_file_size"])
			dst["category_enabled"] = compatToBool(old["enable_category"])
			dst["ai_mode"] = compatToString(old["enable_ai"])
			dst["fanart_tv_enabled"] = compatToBool(old["enable_fanart_tv"])
			dst["cron_enabled"] = resolveCompatScrapePathCronEnabled(old)
			dst["last_cron_run_at"] = parseCompatTimestampToUnix(old["last_cron_run"])
			dst["next_cron_run_at"] = parseCompatTimestampToUnix(old["next_cron_run"])
		}
	case "movie_categories":
		return func(old, dst map[string]any) {
			dst["genre_ids_json"] = compatToString(old["genre_ids"])
			dst["languages_json"] = compatToString(old["language"])
		}
	case "tv_show_categories":
		return func(old, dst map[string]any) {
			dst["genre_ids_json"] = compatToString(old["genre_ids"])
			dst["countries_json"] = compatToString(old["countries"])
		}
	case "scrape_path_categories":
		return func(old, dst map[string]any) {
			dst["dest_dir_id"] = compatToString(old["file_id"])
		}
	case "scrape_media_files":
		return func(old, dst map[string]any) {
			dst["subtitle_files_json"] = compatToString(old["subtitle_file_json"])
			dst["category_enabled"] = compatToBool(old["enable_category"])
			dst["video_file_name"] = compatToString(old["video_filename"])
			dst["failure_reason"] = compatToString(old["failed_reason"])
			dst["scanned_at"] = compatToInt64(old["scan_time"])
			dst["scraped_at"] = compatToInt64(old["scrape_time"])
			dst["renamed_at"] = compatToInt64(old["rename_time"])
			dst["re_scraped_at"] = compatToInt64(old["re_scrape_time"])
			dst["re_scrape_needed"] = compatToBool(old["is_re_scrape"])
			dst["tv_renamed"] = compatToBool(old["tv_is_rename"])
			dst["season_renamed"] = compatToBool(old["season_is_rename"])
		}
	case "media":
		return func(old, dst map[string]any) {
			dst["origin_countries_json"] = compatToString(old["original_country_json"])
			dst["catalog_code"] = compatToString(old["num"])
			dst["video_openlist_sign"] = compatToString(old["video_open_list_sign"])
			dst["subtitle_files_json"] = compatToString(old["subtitle_file_json"])
		}
	case "media_episodes":
		return func(old, dst map[string]any) {
			dst["video_openlist_sign"] = compatToString(old["video_open_list_sign"])
			dst["subtitle_files_json"] = compatToString(old["subtitle_file_json"])
		}
	case "scrape_strm_paths":
		return func(old, dst map[string]any) {
			dst["sync_path_id"] = compatToInt64(old["strm_path_id"])
		}
	case "request_stats":
		return func(old, dst map[string]any) {
			dst["requested_at"] = compatToInt64(old["request_time"])
			dst["duration_ms"] = compatToInt64(old["duration"])
		}
	case "emby_media_items":
		return func(old, dst map[string]any) {
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
			dst["item_created_at"] = compatToInt64(old["date_created_time"])
			dst["item_modified_at"] = compatToInt64(old["date_modified_time"])
		}
	case "emby_media_sync_files":
		return func(old, dst map[string]any) {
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
		}
	case "emby_libraries":
		return func(_ map[string]any, dst map[string]any) {
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
			dst["locations_json"] = "[]"
		}
	case "emby_library_sync_paths":
		return func(_ map[string]any, dst map[string]any) {
			if dst["media_server_type"] == nil || compatToString(dst["media_server_type"]) == "" {
				dst["media_server_type"] = string(models.MediaServerEmby)
			}
		}
	case "emby_library_refresh_tasks":
		return func(old, dst map[string]any) {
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
		}
	case "emby_index_states":
		return func(_ map[string]any, dst map[string]any) {
			kind := ensureMediaServerType(dst)
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, true)
		}
	case "emby_item_states":
		return func(old, dst map[string]any) {
			ensureMediaServerType(dst)
			dst["evidence_id"] = compatToInt64(old["snapshot_id"])
		}
	case "emby_item_evidences":
		return func(_ map[string]any, dst map[string]any) {
			kind := ensureMediaServerType(dst)
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, true)
		}
	case "emby_webhook_records":
		return func(_ map[string]any, dst map[string]any) {
			kind := ensureMediaServerType(dst)
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, false)
			for _, rw := range keyRewrites {
				if rw.Kind != kind {
					continue
				}
				if raw, ok := dst["input_json"].(string); ok && raw != "" {
					if updated, changed, err := rewriteCompatJSONConfigKeys(raw, rw); err == nil && changed {
						dst["input_json"] = updated
					}
				}
				if raw, ok := dst["plan_json"].(string); ok && raw != "" {
					if updated, changed, err := rewriteCompatJSONConfigKeys(raw, rw); err == nil && changed {
						dst["plan_json"] = updated
					}
				}
			}
		}
	case "emby_webhook_targets":
		return func(old, dst map[string]any) {
			recordID := compatToUint(old["record_id"])
			dst["webhook_record_id"] = int64(recordID)
			if len(keyRewrites) == 0 {
				return
			}
			curKey, _ := dst["server_config_key"].(string)
			if curKey == "" {
				return
			}
			if recKind, known := webhookRecordTypeByID[recordID]; known {
				for _, rw := range keyRewrites {
					if rw.Kind == recKind && rw.OldServerConfigKey != rw.NewServerConfigKey && curKey == rw.OldServerConfigKey {
						dst["server_config_key"] = rw.NewServerConfigKey
						return
					}
				}
				return
			}
			// 孤立目标行或未附带 webhook_records 的部分归档，按精确旧键匹配重写。
			for _, rw := range keyRewrites {
				if rw.OldServerConfigKey != rw.NewServerConfigKey && curKey == rw.OldServerConfigKey {
					dst["server_config_key"] = rw.NewServerConfigKey
					return
				}
			}
		}
	case "emby_observed_evidence_indices":
		return func(_ map[string]any, dst map[string]any) {
			kind := ensureMediaServerType(dst)
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, false)
		}
	case "emby_item_memberships":
		return func(old, dst map[string]any) {
			kind := ensureMediaServerType(dst)
			dst["evidence_id"] = compatToInt64(old["snapshot_id"])
			applyCompatKeyRewritesToRow(kind, dst, keyRewrites, false)
		}
	case "db_download_tasks":
		return func(old, dst map[string]any) {
			dst["media_server_item_id"] = compatToString(old["emby_item_id"])
			dst["file_size"] = compatToInt64(old["size"])
			dst["started_at"] = compatToInt64(old["start_time"])
			dst["ended_at"] = compatToInt64(old["end_time"])
			dst["error_message"] = compatToString(old["error"])
			dst["last_retried_at"] = compatToInt64(old["last_retry_time"])
		}
	case "db_upload_tasks":
		return func(old, dst map[string]any) {
			dst["directory_upload_rule_id"] = nil
			if taskID := compatToUint(old["id"]); taskID > 0 {
				if ruleID, ok := dirCtx.uploadTaskRuleByID[taskID]; ok && ruleID > 0 {
					dst["directory_upload_rule_id"] = int64(ruleID)
				}
			}
			dst["remote_parent_id"] = compatToString(old["remote_path_id"])
			dst["error_message"] = compatToString(old["error"])
			dst["started_at"] = compatToInt64(old["start_time"])
			dst["ended_at"] = compatToInt64(old["end_time"])
			dst["last_retried_at"] = compatToInt64(old["last_retry_time"])
		}
	case "strm_generation_tasks":
		return func(old, dst map[string]any) {
			dst["local_target_dir"] = compatToString(old["local_target_dir"])
			dst["refresh_media_servers"] = compatToBool(old["refresh_emby"])
			dst["remote_paths_json"] = compatToString(old["remote_paths_str"])
			refreshTargets := compatToString(old["refresh_targets_str"])
			if refreshTargets == "" {
				refreshTargets = "[]"
			}
			dst["refresh_targets_json"] = refreshTargets
			dst["last_retried_at"] = compatToInt64(old["last_retry_time"])
			dst["request_id"] = ""
			dst["directory_upload_rule_id"] = nil
			if uploadTaskID := compatToUint(old["upload_task_id"]); uploadTaskID > 0 {
				if ruleID, ok := dirCtx.uploadTaskRuleByID[uploadTaskID]; ok && ruleID > 0 {
					dst["directory_upload_rule_id"] = int64(ruleID)
				}
			}
		}
	case "notification_channels", "telegram_channel_configs", "meo_w_channel_configs",
		"bark_channel_configs", "custom_webhook_channel_configs":
		return func(old, dst map[string]any) {
			dst["created_at"] = parseCompatTimestampToUnix(old["created_at"])
			dst["updated_at"] = parseCompatTimestampToUnix(old["updated_at"])
		}
	case "server_chan_channel_configs":
		return func(old, dst map[string]any) {
			dst["created_at"] = parseCompatTimestampToUnix(old["created_at"])
			dst["updated_at"] = parseCompatTimestampToUnix(old["updated_at"])
			if val, exists := old["sckey"]; exists {
				dst["sc_key"] = compatToString(val)
			} else if val, exists := old["sc_key"]; exists {
				dst["sc_key"] = compatToString(val)
			}
		}
	default:
		return nil
	}
}

func buildCompatMergedMediaServerConfigs(embyRows, jellyfinRows []map[string]any) ([]map[string]any, []compatMediaServerKeyRewrite) {
	return buildCompatMergedMediaServerConfigsWithPreserved(embyRows, jellyfinRows, nil)
}

func buildCompatMergedMediaServerConfigsWithPreserved(embyRows, jellyfinRows, preservedRows []map[string]any) ([]map[string]any, []compatMediaServerKeyRewrite) {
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

	convert := func(kind models.MediaServerType, old map[string]any, urlCol, keyCol string) {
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
			"created_at":                    compatToInt64(old["created_at"]),
			"updated_at":                    compatToInt64(old["updated_at"]),
			"media_server_type":             string(kind),
			"server_url":                    oldURL,
			"api_key":                       oldKey,
			"last_synced_at":                compatToInt64(old["last_sync_time"]),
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
			"last_full_sync_at":             compatToInt64(old["last_full_sync_at"]),
			"last_incremental_sync_at":      compatToInt64(old["last_incremental_sync_at"]),
			"last_saved_cursor_at":          compatToInt64(old["last_saved_cursor_at"]),
			"last_processed_count":          compatToInt64(old["last_processed_count"]),
			"last_success_sync_mode":        compatToString(old["last_success_sync_mode"]),
			"last_error":                    compatToString(old["last_error"]),
			"is_running":                    compatToBool(old["is_running"]),
			"sync_mode":                     syncMode,
			"started_at":                    compatToInt64(old["started_at"]),
			"selected_libraries":            oldSelectedLibs,
			"path_mappings_json":            oldPathMappingsJSON,
			"proxy_options_json":            "{}",
			"custom_assets_json":            "[]",
		})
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
		convert(models.MediaServerEmby, selectFirstByID("emby_config", embyRows), "emby_url", "emby_api_key")
	}
	if len(jellyfinRows) > 0 {
		convert(models.MediaServerJellyfin, selectFirstByID("jellyfin_config", jellyfinRows), "jellyfin_url", "jellyfin_api_key")
	}
	return rows, rewrites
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
			"proxy_options_json":            cfg.ProxyOptionsJSON,
			"custom_assets_json":            cfg.CustomAssetsJSON,
		})
	}
	return rows, nil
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
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return ""
	}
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

func parseCompatTimestampToUnix(v any) int64 {
	switch val := v.(type) {
	case nil:
		return 0
	case int64:
		return val
	case int:
		return int64(val)
	case uint64:
		return int64(val)
	case uint:
		return int64(val)
	case float64:
		return int64(val)
	case time.Time:
		if val.IsZero() || val.Year() <= 1 || val.Unix() < 0 {
			return 0
		}
		return val.Unix()
	case []byte:
		return parseCompatTimestampStringToUnix(string(val))
	case string:
		return parseCompatTimestampStringToUnix(val)
	default:
		return 0
	}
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

func parseCompatTimestampStringToUnix(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if t, ok := parseCompatTimeLayout(s); ok {
		return t.Unix()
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
