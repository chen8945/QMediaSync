package platform

import (
	"fmt"
	"os"
)

// PublishFileNoReplace 优先通过硬链接非覆盖发布文件；仅在底层文件系统不支持硬链接时回退到原生非覆盖重命名。
func PublishFileNoReplace(source, target string) error {
	linkErr := os.Link(source, target)
	if linkErr == nil || !LinkUnsupported(source, linkErr) {
		return linkErr
	}
	if err := RenameNoReplace(source, target); err != nil {
		return fmt.Errorf("无法非覆盖发布（硬链接失败：%v；原生非覆盖重命名失败）：%w", linkErr, err)
	}
	return nil
}
