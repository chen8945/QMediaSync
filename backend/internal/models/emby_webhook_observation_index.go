package models

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"gorm.io/gorm"
)

const EmbyObservationBatchSize = 500
const embyObservationBatchSize = EmbyObservationBatchSize

// embyObservedRef 保存 GET 前后的乐观版本，晚到的读不能成为删除授权。
type EmbyObservedRef struct {
	EvidenceID    uint   `json:"evidence_id"`
	StateID       uint   `json:"expected_state_id"`
	StateRevision int64  `json:"expected_state_revision"`
	SnapshotID    uint   `json:"expected_snapshot_id"`
	Generation    int64  `json:"expected_generation"`
	IdentityKey   string `json:"expected_identity_key"`
	Revision      int64  `json:"revision"`
}

// EmbyObservedEvidenceIndex 只定位历史观察候选；授权仍核验原收件引用、不可变证据和当前状态。
// RefIndex 保留每个原始引用的位置，同一条目的多份预期状态不能提前合并。
type EmbyObservedEvidenceIndex struct {
	BaseModel
	MediaServerType MediaServerType `json:"-" gorm:"not null;default:emby;index:idx_emby_observed_item,priority:0;index:idx_emby_observed_part,priority:0;index:idx_emby_observed_season,priority:0;index:idx_emby_observed_series,priority:0"`
	RecordID        uint            `json:"record_id" gorm:"uniqueIndex:idx_emby_observed_ref,priority:1"`
	RefIndex        int             `json:"ref_index" gorm:"uniqueIndex:idx_emby_observed_ref,priority:2"`
	EvidenceID      uint            `json:"evidence_id"`
	ServerID        string          `json:"server_id" gorm:"index:idx_emby_observed_item,priority:1;index:idx_emby_observed_part,priority:1;index:idx_emby_observed_season,priority:1;index:idx_emby_observed_series,priority:1"`
	ServerConfigKey string          `json:"server_config_key" gorm:"index:idx_emby_observed_item,priority:2;index:idx_emby_observed_part,priority:2;index:idx_emby_observed_season,priority:2;index:idx_emby_observed_series,priority:2"`
	ItemID          string          `json:"item_id" gorm:"index:idx_emby_observed_item,priority:3"`
	PartOfItemID    string          `json:"part_of_item_id" gorm:"index:idx_emby_observed_part,priority:3"`
	SeasonID        string          `json:"season_id" gorm:"index:idx_emby_observed_season,priority:3"`
	SeriesID        string          `json:"series_id" gorm:"index:idx_emby_observed_series,priority:3"`
}

func (*EmbyObservedEvidenceIndex) TableName() string {
	return "media_server_observed_evidence_indices"
}

func embyObservedEvidenceItem(evidence EmbyItemEvidence, serverID, serverConfigKey string) (EmbyMediaItem, error) {
	var item EmbyMediaItem
	if evidence.ID == 0 || evidence.ServerID != serverID || evidence.ServerConfigKey != serverConfigKey {
		return item, ErrEmbyIdentityAmbiguous
	}
	if err := json.Unmarshal([]byte(evidence.ItemJSON), &item); err != nil {
		return item, err
	}
	if err := validateEmbyEvidenceItem(evidence, item); err != nil {
		return item, err
	}
	item.MediaServerType = evidence.MediaServerType
	return item, nil
}

func validateEmbyEvidenceItem(evidence EmbyItemEvidence, item EmbyMediaItem) error {
	if item.ItemId != evidence.ItemID || item.ServerId != evidence.ServerID || item.Generation != evidence.Generation {
		return ErrEmbyIdentityAmbiguous
	}
	_, err := parseEmbySnapshotItemID(item.ItemId)
	return err
}

func makeEmbyObservedIndex(record EmbyWebhookRecord, refIndex int, evidence EmbyItemEvidence) (EmbyObservedEvidenceIndex, error) {
	if record.MediaServerType != evidence.MediaServerType {
		return EmbyObservedEvidenceIndex{}, ErrEmbyIdentityAmbiguous
	}
	item, err := embyObservedEvidenceItem(evidence, record.ServerID, record.ServerConfigKey)
	if err != nil {
		return EmbyObservedEvidenceIndex{}, err
	}
	return EmbyObservedEvidenceIndex{
		MediaServerType: record.MediaServerType, RecordID: record.ID, RefIndex: refIndex, EvidenceID: evidence.ID,
		ServerID: record.ServerID, ServerConfigKey: record.ServerConfigKey,
		ItemID: evidence.ItemID, PartOfItemID: item.PartOfItemID, SeasonID: item.SeasonId, SeriesID: item.SeriesId,
	}, nil
}

func loadEmbyObservedEvidenceTx(tx *gorm.DB, ids []uint) (map[uint]EmbyItemEvidence, error) {
	result := make(map[uint]EmbyItemEvidence, len(ids))
	for batch := range slices.Chunk(ids, embyObservationBatchSize) {
		var rows []EmbyItemEvidence
		if err := tx.Select("id", "media_server_type", "server_id", "server_config_key", "item_id", "generation", "identity_key", "item_json").Where("id IN ?", batch).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			result[row.ID] = row
		}
	}
	return result, nil
}

// RebuildEmbyObservedEvidenceIndex 在维护事务内由原收件和证据重建派生索引，不补造删除证据。
// 恢复备份须在同一事务中替换原表并重建派生表；失败时原表和旧索引一并回滚。
func RebuildEmbyObservedEvidenceIndex(conn *gorm.DB) error {
	return conn.Transaction(func(tx *gorm.DB) error {
		// 与正常观察保存共用索引版本写锁；空库不创建虚构的服务器状态。
		if err := tx.Model(&EmbyIndexState{}).Where("media_server_type IN ?", []MediaServerType{MediaServerEmby, MediaServerJellyfin}).UpdateColumn("revision", gorm.Expr("revision + 0")).Error; err != nil {
			return err
		}
		if err := tx.AutoMigrate(&EmbyObservedEvidenceIndex{}); err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&EmbyObservedEvidenceIndex{}).Error; err != nil {
			return err
		}
		var afterID uint
		for {
			var records []EmbyWebhookRecord
			if err := tx.Select("id", "media_server_type", "server_id", "server_config_key", "observation_json").
				Where("id > ? AND observed_at > 0 AND observation_json <> ''", afterID).
				Order("id").Limit(100).Find(&records).Error; err != nil {
				return err
			}
			if len(records) == 0 {
				return nil
			}
			refsByRecord := make(map[uint][]EmbyObservedRef, len(records))
			evidenceIDs := map[uint]bool{}
			for _, record := range records {
				var refs []EmbyObservedRef
				if err := json.Unmarshal([]byte(record.ObservationJSON), &refs); err != nil {
					return fmt.Errorf("解析媒体服务器观察 %d: %w", record.ID, err)
				}
				refsByRecord[record.ID] = refs
				for _, ref := range refs {
					evidenceIDs[ref.EvidenceID] = true
				}
			}
			evidence, err := loadEmbyObservedEvidenceTx(tx, slices.Sorted(maps.Keys(evidenceIDs)))
			if err != nil {
				return err
			}
			var rows []EmbyObservedEvidenceIndex
			for _, record := range records {
				for position, ref := range refsByRecord[record.ID] {
					entry, ok := evidence[ref.EvidenceID]
					if !ok {
						return fmt.Errorf("媒体服务器观察 %d 缺少证据 %d: %w", record.ID, ref.EvidenceID, gorm.ErrRecordNotFound)
					}
					row, err := makeEmbyObservedIndex(record, position, entry)
					if err != nil {
						return fmt.Errorf("重建媒体服务器观察 %d: %w", record.ID, err)
					}
					rows = append(rows, row)
				}
			}
			if len(rows) > 0 {
				if err := tx.CreateInBatches(&rows, 50).Error; err != nil {
					return err
				}
			}
			afterID = records[len(records)-1].ID
		}
	})
}

// EmbyObservedEvidenceItem 校验并解码单条观察证据中的媒体条目。
func EmbyObservedEvidenceItem(evidence EmbyItemEvidence, serverID, serverConfigKey string) (EmbyMediaItem, error) {
	return embyObservedEvidenceItem(evidence, serverID, serverConfigKey)
}

// ValidateEmbyEvidenceItem 校验媒体条目与不可变证据的一致性。
func ValidateEmbyEvidenceItem(evidence EmbyItemEvidence, item EmbyMediaItem) error {
	return validateEmbyEvidenceItem(evidence, item)
}

// MakeEmbyObservedIndex 构造早期观察派生索引行。
func MakeEmbyObservedIndex(record EmbyWebhookRecord, refIndex int, evidence EmbyItemEvidence) (EmbyObservedEvidenceIndex, error) {
	return makeEmbyObservedIndex(record, refIndex, evidence)
}

// LoadEmbyObservedEvidenceTx 批量加载观察证据基础字段。
func LoadEmbyObservedEvidenceTx(tx *gorm.DB, ids []uint) (map[uint]EmbyItemEvidence, error) {
	return loadEmbyObservedEvidenceTx(tx, ids)
}
