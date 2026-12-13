package directoryops

import (
	"context"
	"fmt"
	"time"

	"qmediasync/internal/models"
	directoryupload "qmediasync/internal/strm/upload"
)

// ScanItem 保留单条规则的候选数和公开失败说明。
type ScanItem struct {
	RuleID   uint   `json:"rule_id"`
	Accepted int    `json:"accepted"`
	Error    string `json:"error,omitempty"`
}

// ScanResult 保留扫描汇总及已经发现的部分结果。
type ScanResult struct {
	Accepted int        `json:"accepted"`
	Items    []ScanItem `json:"items"`
}

// ScanRules 扫描已启用规则，失败时保留已受理候选。
func ScanRules(ctx context.Context, rules []*models.DirectoryUploadRule) (ScanResult, error) {
	items := make([]ScanItem, 0, len(rules))
	totalAccepted := 0
	var firstErr error
	for _, rule := range rules {
		accepted, scanErr := directoryupload.ScanRuleNow(ctx, rule)
		item := ScanItem{RuleID: rule.ID, Accepted: accepted}
		if scanErr != nil {
			item.Error = "规则扫描失败"
			if firstErr == nil {
				firstErr = scanErr
			}
		}
		totalAccepted += accepted
		items = append(items, item)
	}
	return ScanResult{Accepted: totalAccepted, Items: items}, firstErr
}

func (service *Service) executeDirectoryScan(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
	var rules []*models.DirectoryUploadRule
	err := service.database.WithContext(ctx).
		Model(&models.DirectoryUploadRule{}).
		Where("sync_path_id = ? AND enabled = ?", operation.TargetID, true).
		Order("id ASC").
		Find(&rules).Error
	if err != nil {
		return Result{}, err
	}
	for _, rule := range rules {
		if rule != nil {
			rule.LoadIgnorePatterns()
		}
	}
	if len(rules) == 0 {
		return Result{Message: "目录监控上传未启用", ErrorCode: "DIRECTORY_UPLOAD_DISABLED"}, fmt.Errorf("目录监控未启用")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	data, err := ScanRules(ctx, rules)
	message := fmt.Sprintf("目录监控扫描完成，发现 %d 个候选文件", data.Accepted)
	result := Result{Data: data, Message: message}
	if err != nil {
		result.Message, result.ErrorCode = "目录监控扫描未全部完成，已发现的候选文件继续处理", "DIRECTORY_SCAN_FAILED"
	}
	return result, err
}
