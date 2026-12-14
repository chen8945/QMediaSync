package requests

import (
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// SaveRelScrapePathRequest 保存同步路径和刮削路径关联请求。
type SaveRelScrapePathRequest struct {
	SyncPathID    uint   `json:"sync_path_id" form:"sync_path_id"`
	ScrapePathIDs []uint `json:"scrape_path_ids" form:"scrape_path_ids"`
}

// Validate 校验同步路径和刮削路径关联请求。
func (r SaveRelScrapePathRequest) Validate() error {
	if err := validation.PositiveID("sync_path_id", r.SyncPathID); err != nil {
		return err
	}
	return validateIDItems("scrape_path_ids", r.ScrapePathIDs)
}

// NormalizedScrapePathIDs 返回去重后的刮削路径 ID 列表。
func (r SaveRelScrapePathRequest) NormalizedScrapePathIDs() []uint {
	if len(r.ScrapePathIDs) == 0 {
		return []uint{}
	}
	return IDListRequest{IDs: r.ScrapePathIDs}.NormalizedIDs()
}

// GetScrapeStrmPathsRequest 查询刮削路径关联同步目录请求。
type GetScrapeStrmPathsRequest struct {
	ScrapePathID uint `json:"scrape_path_id" form:"scrape_path_id"`
}

// Validate 校验刮削路径关联同步目录查询请求。
func (r GetScrapeStrmPathsRequest) Validate() error {
	return validation.PositiveID("scrape_path_id", r.ScrapePathID)
}

// ScrapeRecordsRequest 刮削记录分页查询请求。
type ScrapeRecordsRequest struct {
	Page     int    `form:"page" json:"page"`
	PageSize int    `form:"page_size" json:"page_size"`
	Type     string `form:"type" json:"type"`
	Status   string `form:"status" json:"status"`
	Name     string `form:"name" json:"name"`
}

// Validate 校验并规范化刮削记录分页查询请求。
func (r *ScrapeRecordsRequest) Validate() error {
	if r.Page == 0 {
		r.Page = 1
	}
	if err := validation.RangeInt("page", r.Page, 1, 1<<30); err != nil {
		return err
	}
	if r.PageSize == 0 {
		r.PageSize = 100
	}
	return validation.RangeInt("page_size", r.PageSize, 1, 1<<30)
}

// SaveScrapeStrmPathRequest 保存刮削路径关联的 STRM 路径请求。
type SaveScrapeStrmPathRequest struct {
	ScrapePathID uint   `json:"scrape_path_id" form:"scrape_path_id"`
	SyncPathIDs  []uint `json:"sync_path_ids" form:"sync_path_ids"`
}

// Validate 校验刮削路径关联的 STRM 路径请求。
func (r SaveScrapeStrmPathRequest) Validate() error {
	if err := validation.PositiveID("scrape_path_id", r.ScrapePathID); err != nil {
		return err
	}
	return validateIDItems("sync_path_ids", r.SyncPathIDs)
}

// NormalizedSyncPathIDs 返回去重后的同步目录 ID 列表。
func (r SaveScrapeStrmPathRequest) NormalizedSyncPathIDs() []uint {
	if len(r.SyncPathIDs) == 0 {
		return []uint{}
	}
	return IDListRequest{IDs: r.SyncPathIDs}.NormalizedIDs()
}

// RescrapeRequest 重新刮削请求。
type RescrapeRequest struct {
	ID      uint   `json:"id" form:"id"`
	Name    string `json:"name" form:"name"`
	Year    int    `json:"year" form:"year"`
	TmdbID  int64  `json:"tmdb_id" form:"tmdb_id"`
	Season  int    `json:"season" form:"season"`
	Episode int    `json:"episode" form:"episode"`
}

// Validate 校验重新刮削请求。
func (r RescrapeRequest) Validate() error {
	if err := validation.PositiveID("id", r.ID); err != nil {
		return err
	}
	if r.Year != 0 {
		return validation.RangeInt("year", r.Year, 1900, 2100)
	}
	return nil
}

// TmpImageRequest 临时图片请求。
type TmpImageRequest struct {
	Path      string           `json:"path" form:"path"`
	MediaType models.MediaType `json:"type" form:"type"`
}

// Validate 校验临时图片请求。
func (r TmpImageRequest) Validate() error {
	if err := validateRelativePath("path", r.Path); err != nil {
		return err
	}
	return validation.OneOfString("type", string(r.MediaType), []string{
		string(models.MediaTypeMovie),
		string(models.MediaTypeTvShow),
	})
}
