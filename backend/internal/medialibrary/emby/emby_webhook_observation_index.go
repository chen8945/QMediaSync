package emby

import (
	"encoding/json"
	"maps"
	"slices"

	"gorm.io/gorm"

	"qmediasync/internal/models"
)

func embyObservationScopeID(item models.EmbyMediaItem, itemType string) string {
	switch itemType {
	case "Movie":
		return item.PartOfItemID
	case "Season":
		return item.SeasonId
	case "Series":
		return item.SeriesId
	default:
		return ""
	}
}

func embyObservedIndexQuery(tx *gorm.DB, record models.EmbyWebhookRecord) *gorm.DB {
	return tx.Model(&models.EmbyObservedEvidenceIndex{}).Table("media_server_observed_evidence_indices AS o").
		Joins("JOIN media_server_webhook_records AS r ON r.media_server_type = o.media_server_type AND r.id = o.record_id AND r.server_id = o.server_id AND r.server_config_key = o.server_config_key").
		Where("o.media_server_type = ? AND o.server_id = ? AND o.server_config_key = ? AND r.observed_at > 0 AND r.observation_json <> ''", record.MediaServerType, record.ServerID, record.ServerConfigKey)
}

func embyObservedCandidateIDsTx(tx *gorm.DB, record models.EmbyWebhookRecord) ([]string, error) {
	candidates := map[string]bool{record.ItemID: true}
	var scopeColumn string
	switch record.ItemType {
	case "Movie":
		scopeColumn = "o.part_of_item_id"
	case "Season":
		scopeColumn = "o.season_id"
	case "Series":
		scopeColumn = "o.series_id"
	default:
		return []string{record.ItemID}, nil
	}
	var historicalIDs []string
	if err := embyObservedIndexQuery(tx, record).Where(scopeColumn+" = ?", record.ItemID).
		Distinct("o.item_id").Pluck("o.item_id", &historicalIDs).Error; err != nil {
		return nil, err
	}
	for _, id := range historicalIDs {
		candidates[id] = true
	}
	// 普通同步的旧成员也可能只有一份已移出的观察；查询 state 的持久成员投影，
	// 并纳入历史观察父项的当前分段，不读取无关条目的 JSON。
	currentIDs, err := models.EmbyStateEvidenceCandidateIDsTx(tx, record.MediaServerType, record.ServerID, record.ServerConfigKey, record.ItemID, record.ItemType, historicalIDs)
	if err != nil {
		return nil, err
	}
	for _, id := range currentIDs {
		candidates[id] = true
	}
	return slices.Sorted(maps.Keys(candidates)), nil
}

type embyObservedBatch struct {
	refs     []models.EmbyObservedRef
	evidence map[uint]models.EmbyItemEvidence
	states   map[string]models.EmbyItemState
}

func loadEmbyObservedBatchTx(tx *gorm.DB, record models.EmbyWebhookRecord) (embyObservedBatch, error) {
	result := embyObservedBatch{states: map[string]models.EmbyItemState{}}
	itemIDs, err := embyObservedCandidateIDsTx(tx, record)
	if err != nil {
		return result, err
	}
	var indexed []models.EmbyObservedEvidenceIndex
	recordIDs, evidenceIDs := map[uint]bool{}, map[uint]bool{}
	for ids := range slices.Chunk(itemIDs, models.EmbyObservationBatchSize) {
		var rows []models.EmbyObservedEvidenceIndex
		// 找到 item 后取其全部归属下的引用，才能看见较新的移出观察。
		if err := embyObservedIndexQuery(tx, record).Select("o.*").Where("o.item_id IN ?", ids).Find(&rows).Error; err != nil {
			return result, err
		}
		for _, row := range rows {
			recordIDs[row.RecordID], evidenceIDs[row.EvidenceID] = true, true
		}
		indexed = append(indexed, rows...)
	}
	if len(indexed) == 0 {
		return result, nil
	}
	refsByRecord := map[uint][]models.EmbyObservedRef{}
	for ids := range slices.Chunk(slices.Sorted(maps.Keys(recordIDs)), models.EmbyObservationBatchSize) {
		var records []models.EmbyWebhookRecord
		if err := tx.Select("id", "media_server_type", "server_id", "server_config_key", "observed_at", "observation_json").Where("id IN ?", ids).Find(&records).Error; err != nil {
			return result, err
		}
		for _, observed := range records {
			if observed.MediaServerType != record.MediaServerType || observed.ServerID != record.ServerID || observed.ServerConfigKey != record.ServerConfigKey || observed.ObservedAt <= 0 {
				return result, ErrEmbyIdentityAmbiguous
			}
			var refs []models.EmbyObservedRef
			if err := json.Unmarshal([]byte(observed.ObservationJSON), &refs); err != nil {
				return result, err
			}
			refsByRecord[observed.ID] = refs
		}
	}
	result.evidence, err = models.LoadEmbyObservedEvidenceTx(tx, slices.Sorted(maps.Keys(evidenceIDs)))
	if err != nil {
		return result, err
	}
	observedItemIDs := map[string]bool{}
	for _, row := range indexed {
		refs := refsByRecord[row.RecordID]
		if row.RefIndex < 0 || row.RefIndex >= len(refs) || refs[row.RefIndex].EvidenceID != row.EvidenceID {
			return result, ErrEmbyIdentityAmbiguous
		}
		evidence, ok := result.evidence[row.EvidenceID]
		if !ok {
			return result, gorm.ErrRecordNotFound
		}
		if evidence.MediaServerType != record.MediaServerType || evidence.ItemID != row.ItemID || evidence.ServerID != record.ServerID || evidence.ServerConfigKey != record.ServerConfigKey {
			return result, ErrEmbyIdentityAmbiguous
		}
		result.refs = append(result.refs, refs[row.RefIndex])
		observedItemIDs[row.ItemID] = true
	}
	for ids := range slices.Chunk(slices.Sorted(maps.Keys(observedItemIDs)), models.EmbyObservationBatchSize) {
		var states []models.EmbyItemState
		if err := tx.Where("media_server_type = ? AND server_id = ? AND item_id IN ?", record.MediaServerType, record.ServerID, ids).Find(&states).Error; err != nil {
			return result, err
		}
		for _, state := range states {
			result.states[state.ItemID] = state
		}
	}
	return result, nil
}
