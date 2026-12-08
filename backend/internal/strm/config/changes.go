package syncconfig

import (
	"context"
	"reflect"
	"strings"

	"qmediasync/internal/models"
)

func (command SaveSyncPathCommand) writeInput(enabled bool) models.SyncPathWriteInput {
	return models.SyncPathWriteInput{RootPathParts: command.SyncPath.RootPathParts, SourceType: command.SyncPath.SourceType,
		AccountID: command.SyncPath.AccountID, BaseCid: command.SyncPath.BaseCid, LocalPath: command.SyncPath.LocalPath,
		RemotePath: command.SyncPath.RemotePath, EnableCron: command.SyncPath.EnableCron, DirectoryUploadEnabled: enabled,
		CustomConfig: command.SyncPath.CustomConfig, Setting: command.SyncPath.Setting}
}

// 使用保存入口已校验、规范化的快照判断，不重复读取目录配置。
func (service *Service) canSaveImmediately(ctx context.Context, current, next *models.SyncPath, input *DirectoryUploadInput) (bool, error) {
	if !samePosition(current, next) {
		return false, nil
	}
	if input == nil {
		return true, nil
	}
	rules, err := models.GetDirectoryUploadRulesWithDB(service.db.WithContext(ctx), current.ID)
	if err != nil {
		return false, err
	}
	if len(rules) != len(input.Rules) {
		return false, nil
	}
	byID := make(map[uint]*models.DirectoryUploadRule, len(rules))
	for _, rule := range rules {
		byID[rule.ID] = rule
	}
	for _, rule := range input.Rules {
		old := byID[rule.ID]
		if old == nil || old.MonitorPath != strings.TrimSpace(rule.MonitorPath) || old.RemoteRootPath != strings.TrimSpace(rule.RemoteRootPath) || old.RemoteRootId != strings.TrimSpace(rule.RemoteRootID) || old.Recursive != rule.Recursive || old.DeleteSourceAfterSuccess != rule.DeleteSourceAfterSuccess {
			return false, nil
		}
		delete(byID, rule.ID)
	}
	return len(byID) == 0, nil
}

func samePosition(a, b *models.SyncPath) bool {
	return a.SourceType == b.SourceType && a.AccountId == b.AccountId && a.BaseCid == b.BaseCid && a.LocalPath == b.LocalPath && a.RemotePath == b.RemotePath && a.RootPathsStr == b.RootPathsStr
}

func sameSettings(a, b models.SettingStrm) bool {
	// 数组仅用于展示与写入，比较已编码的持久化字段，避免 nil 和空切片误判。
	a.VideoExtArr, b.VideoExtArr = nil, nil
	a.MetaExtArr, b.MetaExtArr = nil, nil
	a.ExcludeNameArr, b.ExcludeNameArr = nil, nil
	a.ExcludeNameRegexArr, b.ExcludeNameRegexArr = nil, nil
	return reflect.DeepEqual(a, b)
}

func sameRules(a, b []*models.DirectoryUploadRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		left, right := *a[i], *b[i]
		left.BaseModel, right.BaseModel = models.BaseModel{}, models.BaseModel{}
		if !reflect.DeepEqual(left, right) {
			return false
		}
	}
	return true
}
