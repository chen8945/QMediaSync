package config

type Openlist struct {
	// Token 访问 OpenList 接口的密钥, 可在 OpenList 管理后台获取
	Token string `yaml:"token"`
	// Host OpenList 访问地址（如果 OpenList 使用本地代理模式, 该地址必须可公网访问）
	Host string `yaml:"host"`
}

func (a *Openlist) Init() error {
	return nil
}
