package clients

import (
	"context"
	"strings"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115auth "qmediasync/internal/cloud/v115/auth"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/models"
)

// Get115Client 获取按账号 ID 共享缓存的 115 开放平台客户端。
func Get115Client(account *models.Account) *v115open.OpenClient {
	return v115open.GetCachedClient(account.ID, account.AppId, account.Token, account.RefreshToken)
}

// GetOpenListClient 获取按账号 ID 共享缓存的 OpenList 客户端。
func GetOpenListClient(account *models.Account) *openlist.Client {
	return openlist.GetCachedClient(account.ID, account.BaseUrl, account.Username, account.Password, account.Token)
}

// GetBaiDuPanClient 获取按账号 ID 共享缓存的百度网盘客户端。
func GetBaiDuPanClient(account *models.Account) *baidupan.Client {
	return baidupan.GetCachedClient(account.ID, account.Token)
}

// EvictAccountClient 从对应网盘 SDK 共享缓存移除指定账号客户端并在锁外关闭空闲 HTTP 连接。
func EvictAccountClient(sourceType models.SourceType, accountID uint) {
	if accountID == 0 {
		return
	}
	switch sourceType {
	case models.SourceType115:
		v115open.EvictClient(accountID)
	case models.SourceTypeBaiduPan:
		baidupan.EvictClient(accountID)
	case models.SourceTypeOpenList:
		openlist.EvictClient(accountID)
	}
}

// V115AuthSource 解析 115 账号当前对应的授权来源描述。
func V115AuthSource(account *models.Account) v115auth.Source {
	if account.AuthSourceType != "" || account.AuthProvider != "" {
		switch account.AuthSourceType {
		case v115auth.SourceTypeBuiltInAppID:
			if source, ok := v115auth.FindSource(v115auth.SourceTypeBuiltInAppID, account.AuthProvider, account.AppId); ok {
				return source
			}
		case v115auth.SourceTypeBuiltInRelay:
			if source, ok := v115auth.FindSource(v115auth.SourceTypeBuiltInRelay, account.AuthProvider, account.AppId); ok {
				return source
			}
		case v115auth.SourceTypeThirdPartyService:
			if source, ok := v115auth.FindSource(v115auth.SourceTypeThirdPartyService, account.AuthProvider, account.AppId); ok {
				return source
			}
		case v115auth.SourceTypeCustomAppID:
			name := strings.TrimSpace(account.AppIdName)
			if name == "" {
				name = v115auth.CustomAppName
			}
			return v115auth.Source{
				SourceType:  v115auth.SourceTypeCustomAppID,
				Provider:    v115auth.ProviderOfficialPKCE,
				AppID:       account.AppId,
				AppName:     name,
				DisplayName: name,
			}
		}
	}
	return v115auth.ResolveAccountSource(account.AppId, account.AppIdName)
}

// GetPathByPathFileIDContext 查询 115 目录实际路径，并随调用方取消请求。
func GetPathByPathFileIDContext(ctx context.Context, account *models.Account, fileId string) (string, error) {
	client := Get115Client(account)
	detail, err := client.GetFsDetailByCid(ctx, fileId)
	if err != nil {
		return "", err
	}
	// 生成完整路径
	baseDir := detail.GetFullPath()
	return baseDir + "/" + detail.FileName, nil
}
