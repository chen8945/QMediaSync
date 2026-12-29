package requests

import (
	"time"

	"qmediasync/internal/validation"
)

// QueueListRequest 队列分页请求。
type QueueListRequest struct {
	Status int `json:"status" form:"status"`
	PaginationRequest
}

// Validate 校验队列分页请求。
func (r *QueueListRequest) Validate() error {
	return r.PaginationRequest.Normalize(100)
}

// ManualSyncRequest 手动同步请求。
type ManualSyncRequest struct {
	PathID     string `form:"path_id" json:"path_id"`
	Path       string `form:"path" json:"path"`
	TargetPath string `form:"target_path" json:"target_path"`
	IsFile     bool   `form:"is_file" json:"is_file"`
	AccountID  uint   `form:"account_id" json:"account_id"`
}

// Validate 校验手动同步请求。
func (r ManualSyncRequest) Validate() error {
	if err := validation.NonBlank("path_id", r.PathID); err != nil {
		return err
	}
	if err := validation.NonBlank("target_path", r.TargetPath); err != nil {
		return err
	}
	return validation.PositiveID("account_id", r.AccountID)
}

// QueueStatsRequest 队列统计请求。
type QueueStatsRequest struct {
	TimeWindow int64  `json:"time_window" form:"time_window"`
	StartDate  string `json:"start_date" form:"start_date"`
	EndDate    string `json:"end_date" form:"end_date"`
}

// Validate 校验队列统计请求。
func (r *QueueStatsRequest) Validate() error {
	if r.TimeWindow == 0 {
		r.TimeWindow = 3600
	}
	if err := validation.RangeInt64("time_window", r.TimeWindow, 60, 604800); err != nil {
		return err
	}
	if r.StartDate == "" && r.EndDate == "" {
		return nil
	}
	startDate, err := time.Parse("2006-01-02", r.StartDate)
	if err != nil {
		return validation.New("start_date", "格式必须是 YYYY-MM-DD")
	}
	endDate, err := time.Parse("2006-01-02", r.EndDate)
	if err != nil {
		return validation.New("end_date", "格式必须是 YYYY-MM-DD")
	}
	if startDate.After(endDate) {
		return validation.New("start_date", "不能晚于结束日期")
	}
	if endDate.After(startDate.AddDate(0, 0, 31)) {
		return validation.New("end_date", "日期范围不能超过 31 天")
	}
	return nil
}

// RequestStatsRequest 请求趋势查询，支持固定窗口或显式日期。
type RequestStatsRequest struct {
	QueueStatsRequest
	Range string `form:"range"`
}

// ValidateRange 校验当前接口支持的固定窗口。
func (r RequestStatsRequest) ValidateRange(allowed string) error {
	if r.Range == "" {
		return nil
	}
	if r.Range != allowed {
		return validation.New("range", "仅支持 "+allowed)
	}
	if r.StartDate != "" || r.EndDate != "" {
		return validation.New("range", "不能与显式日期同时使用")
	}
	return nil
}
