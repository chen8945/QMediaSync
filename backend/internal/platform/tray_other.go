//go:build !windows

package platform

// MessageBoxInfo 在非 Windows 平台返回平台不支持错误。
func MessageBoxInfo(_, _ string) error {
	return ErrUnsupportedPlatform
}

// MessageBoxError 在非 Windows 平台返回平台不支持错误。
func MessageBoxError(_, _ string) error {
	return ErrUnsupportedPlatform
}

// TrayApp 为非 Windows 平台的系统托盘占位实现。
type TrayApp struct {
	cfg TrayConfig
}

// NewTray 创建系统托盘占位实例。
func NewTray(cfg TrayConfig) *TrayApp {
	return &TrayApp{cfg: cfg}
}

// RunTray 在非 Windows 平台返回平台不支持错误。
func RunTray(cfg TrayConfig) error {
	return NewTray(cfg).Run()
}

// Run 在非 Windows 平台返回平台不支持错误。
func (t *TrayApp) Run() error {
	return ErrUnsupportedPlatform
}

// SetTooltip 在非 Windows 平台返回平台不支持错误。
func (t *TrayApp) SetTooltip(_ string) error {
	return ErrUnsupportedPlatform
}

// Close 在非 Windows 平台为空操作。
func (t *TrayApp) Close() {}
