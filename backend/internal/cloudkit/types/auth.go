package types

// AuthSourceType 表示 115 账号授权来源类型。
type AuthSourceType string

const (
	SourceTypeBuiltInAppID      AuthSourceType = "built_in_appid"
	SourceTypeBuiltInRelay      AuthSourceType = "built_in_relay"
	SourceTypeThirdPartyService AuthSourceType = "third_party_service"
	SourceTypeCustomAppID       AuthSourceType = "custom_appid"
)

// AuthProvider 表示 115 账号授权提供方标识。
type AuthProvider string

const (
	ProviderOfficialPKCE AuthProvider = "official_pkce"
	ProviderMQFamily     AuthProvider = "mqfamily"
	ProviderQMediaSync   AuthProvider = "qmediasync"
	ProviderMoviePilot   AuthProvider = "moviepilot"
	ProviderOpenList     AuthProvider = "openlist"
	ProviderCloudDrive   AuthProvider = "clouddrive"
)
