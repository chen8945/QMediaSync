package emby

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"reflect"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

var errEmbyApplyNeedsExclusive = errors.New("媒体服务器旧成员需要排他提交")

const embyApplyCacheKey = "qms:emby-apply-cache"

type embyApplyMembershipRow struct {
	models.EmbyItemMembership
	HasNull bool
}

type embyApplyCache struct {
	noLock             bool
	memberships        map[string]embyApplyMembershipRow
	config             *models.MediaServerConfig
	media              map[string]models.EmbyMediaItem
	states             map[string]models.EmbyItemState
	evidence           map[uint]models.EmbyItemEvidence
	files              map[uint]models.SyncFile
	picks              map[string][]models.SyncFile
	roots              map[uint]models.SyncPath
	rootLoaded         map[uint]bool
	accounts           map[uint]models.Account
	accountLoaded      map[uint]bool
	links              map[string][]models.EmbyMediaSyncFile
	candidates         map[string][]models.SyncFile
	sourceAccounts     map[string][]models.Account
	sourceBases        []string
	sourceBasesLoaded  bool
	rootEvidence       map[uint]models.SyncRootEvidence
	rootEvidenceLoaded map[uint]bool
	validations        []func() error
	candidateUses      map[string]int
	sourceAccountUses  map[string]int
	pickUses           map[string]int
	sourceBaseUses     int
}

func embyApplyCacheFrom(tx *gorm.DB) *embyApplyCache {
	value, ok := tx.Get(embyApplyCacheKey)
	if !ok {
		return nil
	}
	cache, _ := value.(*embyApplyCache)
	return cache
}

func newEmbyApplyCache(config *models.MediaServerConfig) *embyApplyCache {
	return &embyApplyCache{
		config:             config,
		media:              map[string]models.EmbyMediaItem{},
		states:             map[string]models.EmbyItemState{},
		evidence:           map[uint]models.EmbyItemEvidence{},
		files:              map[uint]models.SyncFile{},
		picks:              map[string][]models.SyncFile{},
		roots:              map[uint]models.SyncPath{},
		rootLoaded:         map[uint]bool{},
		accounts:           map[uint]models.Account{},
		accountLoaded:      map[uint]bool{},
		links:              map[string][]models.EmbyMediaSyncFile{},
		candidates:         map[string][]models.SyncFile{},
		sourceAccounts:     map[string][]models.Account{},
		rootEvidence:       map[uint]models.SyncRootEvidence{},
		rootEvidenceLoaded: map[uint]bool{},
		candidateUses:      map[string]int{},
		sourceAccountUses:  map[string]int{},
		pickUses:           map[string]int{},
	}
}

func newEmbyReadCache(config *models.MediaServerConfig) *embyApplyCache {
	cache := newEmbyApplyCache(config)
	cache.noLock = true
	return cache
}

// loadEmbyObservedCache 为早期观察事务批量预热 state、当前条目与来源缓存，消除逐条目重复查表。
func loadEmbyObservedCache(tx *gorm.DB, token EmbyIndexToken, snapshots []EmbyItemSnapshot, cache *embyApplyCache) error {
	ids := make([]string, 0, len(snapshots))
	for _, snapshot := range snapshots {
		if _, err := models.ParseMediaLibraryItemID(token.MediaServerType, snapshot.Item.ItemId); err != nil {
			return err
		}
		ids = append(ids, snapshot.Item.ItemId)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 0 {
		states, err := loadEmbyItemStatesByIDTx(tx, token.MediaServerType, token.ServerID, ids)
		if err != nil {
			return err
		}
		for id, state := range states {
			cache.states[id] = state
		}
		var media []models.EmbyMediaItem
		if err := tx.Where("media_server_type = ? AND server_id = ? AND item_id IN ?", token.MediaServerType, token.ServerID, ids).Find(&media).Error; err != nil {
			return err
		}
		for _, row := range media {
			cache.media[row.ItemId] = row
		}
	}
	return loadEmbyApplySources(tx, snapshots, cache)
}

// lockEmbyApplyGuard 不改动通用 checkEmbyToken，普通提交不能升级共享锁。
func lockEmbyApplyGuard(tx *gorm.DB, token EmbyIndexToken, exclusive bool) (*models.MediaServerConfig, error) {
	var state models.EmbyIndexState
	if tx.Dialector.Name() == "postgres" {
		strength := "SHARE"
		if exclusive {
			strength = "UPDATE"
		}
		if err := tx.Clauses(clause.Locking{Strength: strength}).Where("media_server_type = ?", token.MediaServerType).First(&state).Error; err != nil {
			return nil, err
		}
	} else {
		// Begin 已创建 state；RETURNING 同时取得 writer 保护和状态，省去冲突插入及随后 SELECT。
		result := tx.Model(&state).Clauses(clause.Returning{}).Where("media_server_type = ?", token.MediaServerType).UpdateColumn("revision", gorm.Expr("revision + 0"))
		if result.Error != nil {
			return nil, result.Error
		}
		if result.RowsAffected != 1 {
			return nil, ErrEmbySnapshotStale
		}
	}
	if state.ServerID != token.ServerID || state.ConfigKey != token.ConfigKey || state.ServerConfigKey != token.ServerConfigKey || state.Revision != token.Revision {
		return nil, ErrEmbySnapshotStale
	}
	config, err := models.ReadMediaLibraryConfigTx(tx.Clauses(clause.Locking{Strength: "SHARE"}), token.MediaServerType)
	if err != nil {
		return nil, err
	}
	if !config.Enabled || !config.SyncEnabled || models.EmbyConfigIdentity(config) != token.ConfigKey {
		return nil, ErrEmbySnapshotStale
	}
	return config, nil
}

// LoadEmbySnapshotSerialItems 一次读取旧成员边，供执行器保留冲突组的枚举顺序。
func LoadEmbySnapshotSerialItems(ctx context.Context, token EmbyIndexToken) (map[string]bool, error) {
	ids := map[string]bool{}
	err := db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockEmbyApplyGuard(tx, token, false); err != nil {
			return err
		}
		var rows []models.EmbyMediaItem
		if err := tx.Where("media_server_type = ?", token.MediaServerType).Select("item_id", "part_of_item_id", "version_of_item_id").Where("part_of_item_id <> '' OR version_of_item_id <> ''").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			ids[row.ItemId] = true
			if row.PartOfItemID != "" {
				ids[row.PartOfItemID] = true
			}
			if row.VersionOfItemID != "" {
				ids[row.VersionOfItemID] = true
			}
		}
		return nil
	})
	return ids, err
}

func lockEmbyApplyItems(tx *gorm.DB, kind models.MediaServerType, snapshots []EmbyItemSnapshot) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	keys := make([]int64, 0, len(snapshots))
	for _, snapshot := range snapshots {
		// 同端 item_id 唯一；按实际写入的 token 归属加锁，不依赖尚未存在的 state 行。
		sum := sha256.Sum256([]byte("qms:emby:item:" + string(kind) + ":" + snapshot.Item.ItemId))
		keys = append(keys, int64(binary.BigEndian.Uint64(sum[:8])))
	}
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", key).Error; err != nil {
			return err
		}
	}
	return nil
}

func loadEmbyApplyItems(tx *gorm.DB, token EmbyIndexToken, snapshots []EmbyItemSnapshot, cache *embyApplyCache) error {
	ids := make([]string, 0, len(snapshots))
	for _, snapshot := range snapshots {
		_, err := models.ParseEmbySnapshotItemID(snapshot.Item.ItemId)
		if err != nil {
			return err
		}
		ids = append(ids, snapshot.Item.ItemId)
	}
	if len(ids) == 0 {
		return nil
	}
	if tx.Dialector.Name() == "sqlite" {
		// 多 ID 的成员查询拆成等值条件，避免 ORDER BY 选择全服务器扫描。
		queries := make([]*gorm.DB, 0, 3*len(ids))
		for _, id := range ids {
			queries = append(queries,
				tx.Where("media_server_type = ? AND item_id = ?", token.MediaServerType, id),
				tx.Where("media_server_type = ? AND server_id = ? AND part_of_item_id = ?", token.MediaServerType, token.ServerID, id),
				tx.Where("media_server_type = ? AND server_id = ? AND version_of_item_id = ?", token.MediaServerType, token.ServerID, id))
		}
		for _, query := range queries {
			var media []models.EmbyMediaItem
			if err := query.Order("id").Find(&media).Error; err != nil {
				return err
			}
			for _, row := range media {
				cache.media[row.ItemId] = row
			}
		}
	} else {
		var media []models.EmbyMediaItem
		if err := tx.Where("media_server_type = ? AND (item_id IN ? OR (server_id = ? AND (part_of_item_id IN ? OR version_of_item_id IN ?)))", token.MediaServerType, ids, token.ServerID, ids, ids).Order("id").Find(&media).Error; err != nil {
			return err
		}
		for _, row := range media {
			cache.media[row.ItemId] = row
		}
	}
	if tx.Dialector.Name() == "sqlite" || tx.Dialector.Name() == "postgres" {
		// 预读位于索引保护和条目锁内；NULL 记录仍必须修复，不能当作相同投影。
		var memberships []embyApplyMembershipRow
		if err := tx.Model(&models.EmbyItemMembership{}).
			Select("media_server_item_memberships.*, (server_config_key IS NULL OR evidence_id IS NULL OR item_type IS NULL OR part_of_item_id IS NULL OR season_id IS NULL OR series_id IS NULL) AS has_null").
			Where("media_server_type = ? AND server_id = ? AND item_id IN ?", token.MediaServerType, token.ServerID, ids).Find(&memberships).Error; err != nil {
			return err
		}
		cache.memberships = make(map[string]embyApplyMembershipRow, len(memberships))
		for _, row := range memberships {
			cache.memberships[row.ItemID] = row
		}
	}
	states, err := loadEmbyItemStatesByIDTx(tx, token.MediaServerType, token.ServerID, ids)
	if err != nil {
		return err
	}
	evidenceIDs := []uint{}
	for id, state := range states {
		cache.states[id] = state
		if state.SnapshotID != 0 {
			evidenceIDs = append(evidenceIDs, state.SnapshotID)
		}
	}
	if len(evidenceIDs) > 0 {
		var evidence []models.EmbyItemEvidence
		if err := tx.Where("id IN ?", evidenceIDs).Find(&evidence).Error; err != nil {
			return err
		}
		for _, row := range evidence {
			cache.evidence[row.ID] = row
		}
		for _, id := range evidenceIDs {
			if _, ok := cache.evidence[id]; !ok {
				return gorm.ErrRecordNotFound
			}
		}
	}
	var links []models.EmbyMediaSyncFile
	if err := tx.Where("media_server_type = ? AND item_id IN ?", token.MediaServerType, ids).Order("id").Find(&links).Error; err != nil {
		return err
	}
	for _, link := range links {
		cache.links[link.EmbyItemId] = append(cache.links[link.EmbyItemId], link)
	}
	return nil
}

func loadEmbyApplySources(tx *gorm.DB, snapshots []EmbyItemSnapshot, cache *embyApplyCache) error {
	codes, roots, accounts := []string{}, []uint{}, []uint{}
	evidenceRoots := []uint{}
	for _, snapshot := range snapshots {
		for _, source := range snapshot.Sources {
			if source.PickCode != "" {
				_, _, _, hasAccountHint := embySourceAccountHint(source)
				if hasAccountHint || !strings.Contains(source.Path, "/d/") {
					codes = append(codes, source.PickCode)
				}
			}
		}
		for _, scope := range snapshot.DirectoryScopes {
			evidenceRoots = append(evidenceRoots, scope.Root.SyncPathID)
			roots = append(roots, scope.Root.SyncPathID)
		}
	}
	slices.Sort(codes)
	codes = slices.Compact(codes)
	if len(codes) > 0 {
		query := tx
		if !cache.noLock {
			query = query.Clauses(clause.Locking{Strength: "SHARE"})
		}
		query = query.Where("(source_type = ? AND v115_pick_code IN ?) OR (source_type = ? AND remote_object_id IN ?)", models.SourceType115, codes, models.SourceTypeBaiduPan, codes).Order("id").Session(&gorm.Session{})
		files, err := embyApplyFileCandidates(tx, "group-picks:"+models.EmbyJSON(codes), query)
		if err != nil {
			return err
		}
		addEmbyRangeValidation(tx, cache, func() bool {
			return slices.ContainsFunc(codes, func(code string) bool { return cache.pickUses[code] > 1 })
		}, query, files)
		for _, code := range codes {
			cache.picks[code] = nil
		}
		for _, file := range files {
			cache.files[file.ID] = file
			if lookupKey := models.SyncFileLookupKey(file); lookupKey != "" {
				cache.picks[lookupKey] = append(cache.picks[lookupKey], file)
			}
			roots = append(roots, file.SyncPathId)
			accounts = append(accounts, file.AccountId)
		}
	}
	slices.Sort(roots)
	roots = slices.Compact(roots)
	if len(roots) > 0 {
		var rows []models.SyncPath
		rootQuery := tx
		if !cache.noLock {
			rootQuery = rootQuery.Clauses(clause.Locking{Strength: "SHARE"})
		}
		if err := rootQuery.Where("id IN ?", roots).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		for _, id := range roots {
			cache.rootLoaded[id] = true
		}
		for _, row := range rows {
			cache.roots[row.ID] = row
			accounts = append(accounts, row.AccountId)
		}
	}
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	if len(accounts) > 0 {
		var rows []models.Account
		accountQuery := tx
		if !cache.noLock {
			accountQuery = accountQuery.Clauses(clause.Locking{Strength: "SHARE"})
		}
		if err := accountQuery.Where("id IN ?", accounts).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		for _, id := range accounts {
			cache.accountLoaded[id] = true
		}
		for _, row := range rows {
			cache.accounts[row.ID] = row
		}
	}
	slices.Sort(evidenceRoots)
	evidenceRoots = slices.Compact(evidenceRoots)
	_, err := loadEmbyRootEvidenceBatchTx(tx, evidenceRoots)
	return err
}

func loadEmbyRootEvidenceBatchTx(tx *gorm.DB, syncPathIDs []uint) (map[uint]models.SyncRootEvidence, error) {
	result := make(map[uint]models.SyncRootEvidence, len(syncPathIDs))
	cache := embyApplyCacheFrom(tx)
	requestedIDs := syncPathIDs
	if cache != nil {
		syncPathIDs = make([]uint, 0, len(requestedIDs))
		for _, id := range requestedIDs {
			if cache.rootEvidenceLoaded[id] {
				if row, ok := cache.rootEvidence[id]; ok {
					result[id] = row
				}
			} else {
				syncPathIDs = append(syncPathIDs, id)
			}
		}
		if !cache.noLock {
			tx = tx.Clauses(clause.Locking{Strength: "SHARE"}).Session(&gorm.Session{})
		}
	}
	if len(syncPathIDs) > 0 {
		loaded, err := models.LoadSyncRootEvidenceBatchTx(tx, syncPathIDs)
		if err != nil {
			return nil, err
		}
		for id, row := range loaded {
			result[id] = row
		}
	}
	if cache != nil {
		for _, id := range requestedIDs {
			cache.rootEvidenceLoaded[id] = true
		}
		for id, row := range result {
			cache.rootEvidence[id] = row
		}
	}
	return result, nil
}

func loadEmbyApplyCachedRow[T any](tx *gorm.DB, cache *embyApplyCache, loaded map[uint]bool, items map[uint]T, id uint) (T, error) {
	var row T
	if cache != nil && loaded[id] {
		if existing, ok := items[id]; ok {
			return existing, nil
		}
		return row, gorm.ErrRecordNotFound
	}
	query := tx
	if cache != nil && !cache.noLock {
		query = query.Clauses(clause.Locking{Strength: "SHARE"})
	}
	err := query.First(&row, id).Error
	if cache != nil && (err == nil || errors.Is(err, gorm.ErrRecordNotFound)) {
		loaded[id] = true
		if err == nil {
			items[id] = row
		}
	}
	return row, err
}

func loadEmbyApplyRoot(tx *gorm.DB, id uint) (models.SyncPath, error) {
	cache := embyApplyCacheFrom(tx)
	if cache == nil {
		return loadEmbyApplyCachedRow[models.SyncPath](tx, nil, nil, nil, id)
	}
	return loadEmbyApplyCachedRow(tx, cache, cache.rootLoaded, cache.roots, id)
}

func loadEmbyApplyAccount(tx *gorm.DB, id uint) (models.Account, error) {
	cache := embyApplyCacheFrom(tx)
	if cache == nil {
		return loadEmbyApplyCachedRow[models.Account](tx, nil, nil, nil, id)
	}
	return loadEmbyApplyCachedRow(tx, cache, cache.accountLoaded, cache.accounts, id)
}

func addEmbyRangeValidation[T any](tx *gorm.DB, cache *embyApplyCache, isRepeated func() bool, query *gorm.DB, expected []T) {
	if cache.noLock {
		return
	}
	snapshot := slices.Clone(expected)
	cache.validations = append(cache.validations, func() error {
		// SQLite writer 保护覆盖整个事务；范围不会被并发 writer 改写。
		if tx.Dialector.Name() == "sqlite" || !isRepeated() {
			return nil
		}
		var current []T
		if err := query.Find(&current).Error; err != nil {
			return err
		}
		if len(current) != len(snapshot) || len(current) > 0 && !reflect.DeepEqual(current, snapshot) {
			return ErrEmbySnapshotStale
		}
		return nil
	})
}

func embyApplyFileCandidates(tx *gorm.DB, key string, query *gorm.DB) ([]models.SyncFile, error) {
	cache := embyApplyCacheFrom(tx)
	if cache != nil {
		if rows, ok := cache.candidates[key]; ok {
			cache.candidateUses[key]++
			return append([]models.SyncFile(nil), rows...), nil
		}
		if !cache.noLock {
			query = query.Clauses(clause.Locking{Strength: "SHARE"})
		}
		query = query.Session(&gorm.Session{})
	}
	var rows []models.SyncFile
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	if cache != nil {
		cache.candidates[key] = append([]models.SyncFile(nil), rows...)
		cache.candidateUses[key] = 1
		for _, row := range rows {
			cache.files[row.ID] = row
		}
		addEmbyRangeValidation(tx, cache, func() bool { return cache.candidateUses[key] >= 2 }, query, rows)
	}
	return rows, nil
}

func applyEmbyProjection(tx *gorm.DB, item *models.EmbyMediaItem, existing models.EmbyMediaItem) error {
	if existing.ID == 0 {
		return tx.Create(item).Error
	}
	item.ID, item.CreatedAt = existing.ID, existing.CreatedAt
	updateSyncRun := item.LastSeenSyncRun != ""
	if !updateSyncRun {
		item.LastSeenSyncRun = existing.LastSeenSyncRun
	}
	before, after := existing, *item
	before.BaseModel, after.BaseModel = models.BaseModel{}, models.BaseModel{}
	if reflect.DeepEqual(before, after) {
		item.UpdatedAt = existing.UpdatedAt
		return nil
	}
	fields := make([]string, 0, 4)
	if existing.ItemIdInt != item.ItemIdInt {
		fields = append(fields, "item_id_int")
	}
	if existing.ServerId != item.ServerId {
		fields = append(fields, "server_id")
	}
	if existing.Name != item.Name {
		fields = append(fields, "name")
	}
	if existing.Type != item.Type {
		fields = append(fields, "type")
	}
	if existing.ParentId != item.ParentId {
		fields = append(fields, "parent_id")
	}
	if existing.SeriesId != item.SeriesId {
		fields = append(fields, "series_id")
	}
	if existing.SeriesName != item.SeriesName {
		fields = append(fields, "series_name")
	}
	if existing.SeasonId != item.SeasonId {
		fields = append(fields, "season_id")
	}
	if existing.SeasonName != item.SeasonName {
		fields = append(fields, "season_name")
	}
	if existing.LibraryId != item.LibraryId {
		fields = append(fields, "library_id")
	}
	if existing.Path != item.Path {
		fields = append(fields, "path")
	}
	if existing.PickCode != item.PickCode {
		fields = append(fields, "pick_code")
	}
	if existing.MediaSourcePath != item.MediaSourcePath {
		fields = append(fields, "media_source_path")
	}
	if existing.IndexNumber != item.IndexNumber {
		fields = append(fields, "index_number")
	}
	if existing.ParentIndexNumber != item.ParentIndexNumber {
		fields = append(fields, "parent_index_number")
	}
	if existing.ProductionYear != item.ProductionYear {
		fields = append(fields, "production_year")
	}
	if existing.PremiereDate != item.PremiereDate {
		fields = append(fields, "premiere_date")
	}
	if existing.DateCreated != item.DateCreated {
		fields = append(fields, "date_created")
	}
	if existing.DateCreatedTime != item.DateCreatedTime {
		fields = append(fields, "item_created_at")
	}
	if existing.DateModified != item.DateModified {
		fields = append(fields, "date_modified")
	}
	if existing.DateModifiedTime != item.DateModifiedTime {
		fields = append(fields, "item_modified_at")
	}
	if existing.IsFolder != item.IsFolder {
		fields = append(fields, "is_folder")
	}
	if existing.LastSeenAt != item.LastSeenAt {
		fields = append(fields, "last_seen_at")
	}
	if existing.PartCount != item.PartCount {
		fields = append(fields, "part_count")
	}
	if existing.PartOfItemID != item.PartOfItemID {
		fields = append(fields, "part_of_item_id")
	}
	if existing.VersionOfItemID != item.VersionOfItemID {
		fields = append(fields, "version_of_item_id")
	}
	if existing.SnapshotID != item.SnapshotID {
		fields = append(fields, "snapshot_id")
	}
	if existing.Generation != item.Generation {
		fields = append(fields, "generation")
	}
	if updateSyncRun && existing.LastSeenSyncRun != item.LastSeenSyncRun {
		fields = append(fields, "last_seen_sync_run")
	}
	return tx.Model(&existing).Select(fields).Updates(item).Error
}

func replaceEmbyLinks(tx *gorm.DB, item *models.EmbyMediaItem, files []models.EmbyFrozenFile, cache *embyApplyCache) error {
	desired := make([]models.EmbyMediaSyncFile, 0, len(files))
	for _, file := range files {
		current, ok := cache.files[file.SyncFileID]
		if !ok {
			if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&current, file.SyncFileID).Error; err != nil {
				return err
			}
			cache.files[current.ID] = current
		}
		desired = append(desired, models.EmbyMediaSyncFile{MediaServerType: item.MediaServerType, EmbyItemId: item.ItemId, SyncFileId: file.SyncFileID, SyncPathId: file.SyncPathID, PickCode: models.SyncFileLookupKey(current), SnapshotID: item.SnapshotID, SourceID: file.SourceID})
	}
	current := cache.links[item.ItemId]
	sortLinks := func(rows []models.EmbyMediaSyncFile) {
		slices.SortFunc(rows, func(a, b models.EmbyMediaSyncFile) int {
			if a.SyncFileId < b.SyncFileId {
				return -1
			}
			if a.SyncFileId > b.SyncFileId {
				return 1
			}
			if a.SourceID < b.SourceID {
				return -1
			}
			if a.SourceID > b.SourceID {
				return 1
			}
			return 0
		})
	}
	old := append([]models.EmbyMediaSyncFile(nil), current...)
	for i := range old {
		old[i].BaseModel = models.BaseModel{}
	}
	sortLinks(old)
	sortLinks(desired)
	if len(old) == len(desired) && slices.Equal(old, desired) {
		return nil
	}
	if len(current) > 0 {
		if err := tx.Where("media_server_type = ? AND item_id = ?", item.MediaServerType, item.ItemId).Delete(&models.EmbyMediaSyncFile{}).Error; err != nil {
			return err
		}
	}
	if len(desired) > 0 {
		if err := tx.Create(&desired).Error; err != nil {
			return err
		}
	}
	cache.links[item.ItemId] = desired
	return nil
}

func saveEmbyApplyMembership(tx *gorm.DB, state models.EmbyItemState, evidence models.EmbyItemEvidence, item *models.EmbyMediaItem) error {
	row, err := models.MakeEmbyItemMembershipFromItem(state, evidence, item)
	if err != nil {
		return err
	}
	cache := embyApplyCacheFrom(tx)
	if cache != nil && cache.memberships != nil {
		if current, ok := cache.memberships[row.ItemID]; ok && !current.HasNull {
			previous, next := current.EmbyItemMembership, row
			previous.BaseModel, next.BaseModel = models.BaseModel{}, models.BaseModel{}
			if previous == next {
				return nil
			}
		}
	}
	columns := []string{"server_config_key", "evidence_id", "item_type", "part_of_item_id", "season_id", "series_id"}
	conditions := make([]clause.Expression, 0, len(columns))
	for _, name := range columns {
		conditions = append(conditions, clause.Expr{SQL: "? IS DISTINCT FROM ?", Vars: []any{clause.Column{Table: "media_server_item_memberships", Name: name}, clause.Column{Table: "excluded", Name: name}}})
	}
	err = tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "media_server_type"}, {Name: "server_id"}, {Name: "item_id"}}, DoUpdates: clause.AssignmentColumns(append(columns, "updated_at")), Where: clause.Where{Exprs: []clause.Expression{clause.Or(conditions...)}}}).Create(&row).Error
	if err == nil && cache != nil && cache.memberships != nil {
		cache.memberships[row.ItemID] = embyApplyMembershipRow{EmbyItemMembership: row}
	}
	return err
}

func saveEmbyApplyLibraryRelations(tx *gorm.DB, snapshots []EmbyItemSnapshot, cache *embyApplyCache) error {
	relations := map[string]models.EmbyLibrarySyncPath{}
	for _, snapshot := range snapshots {
		if snapshot.Item.LibraryId != "" {
			for _, file := range cache.links[snapshot.Item.ItemId] {
				row := models.EmbyLibrarySyncPath{MediaServerType: snapshot.Item.MediaServerType, LibraryId: snapshot.Item.LibraryId, SyncPathId: file.SyncPathId, LibraryName: snapshot.LibraryName}
				relations[models.EmbyJSON([]any{row.LibraryId, row.SyncPathId})] = row
			}
		}
	}
	// SQLite writer 或 PG 行共享锁保证已存在关联在本事务内不被删除。
	if len(relations) > 0 {
		predicates := make([]string, 0, len(relations))
		args := make([]any, 0, 2*len(relations))
		for _, row := range relations {
			predicates = append(predicates, "(library_id = ? AND sync_path_id = ?)")
			args = append(args, row.LibraryId, row.SyncPathId)
		}
		var existing []models.EmbyLibrarySyncPath
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("media_server_type = ?", cache.config.MediaServerType).Select("library_id", "sync_path_id").Where(strings.Join(predicates, " OR "), args...).Find(&existing).Error; err != nil {
			return err
		}
		for _, row := range existing {
			delete(relations, models.EmbyJSON([]any{row.LibraryId, row.SyncPathId}))
		}
	}
	rows := make([]models.EmbyLibrarySyncPath, 0, len(relations))
	for _, row := range relations {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b models.EmbyLibrarySyncPath) int {
		if a.LibraryId < b.LibraryId {
			return -1
		}
		if a.LibraryId > b.LibraryId {
			return 1
		}
		if a.SyncPathId < b.SyncPathId {
			return -1
		}
		if a.SyncPathId > b.SyncPathId {
			return 1
		}
		return 0
	})
	if len(rows) == 0 {
		return nil
	}
	// 单次批量冲突插入，所有组使用同一顺序，避免多根相反顺序的唯一键等待环。
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
}

func loadEmbyApplySourceAccounts(tx *gorm.DB, sourceType models.SourceType, userID string) ([]models.Account, error) {
	cache := embyApplyCacheFrom(tx)
	key := models.EmbyJSON([]any{sourceType, userID})
	if cache != nil {
		if rows, ok := cache.sourceAccounts[key]; ok {
			cache.sourceAccountUses[key]++
			return rows, nil
		}
		if !cache.noLock {
			tx = tx.Clauses(clause.Locking{Strength: "SHARE"}).Session(&gorm.Session{})
		}
	}
	query := tx.Where("source_type = ? AND provider_user_id = ?", sourceType, userID).Order("id").Limit(2).Session(&gorm.Session{})
	var rows []models.Account
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	if cache != nil {
		cache.sourceAccounts[key] = rows
		cache.sourceAccountUses[key] = 1
		for _, row := range rows {
			cache.accountLoaded[row.ID], cache.accounts[row.ID] = true, row
		}
		addEmbyRangeValidation(tx, cache, func() bool { return cache.sourceAccountUses[key] >= 2 }, query, rows)
	}
	return rows, nil
}
