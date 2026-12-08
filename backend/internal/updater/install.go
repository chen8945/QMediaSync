package updater

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"qmediasync/internal/helpers"
)

// CleanupUpdatePath 清理更新过程中产生的临时文件或目录。
func CleanupUpdatePath(path string) {
	if path == "" {
		return
	}
	if err := os.RemoveAll(path); err != nil {
		helpers.AppLogger.Warnf("清理更新临时文件失败：%v", err)
	}
}

// ValidateReleaseFiles 校验解压后的发布目录是否包含主程序与 web_statics。
func ValidateReleaseFiles(srcDir, binaryName string) error {
	if info, err := os.Stat(filepath.Join(srcDir, binaryName)); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("更新包缺少 %s", binaryName)
	}
	if info, err := os.Stat(filepath.Join(srcDir, "web_statics")); err != nil || !info.IsDir() {
		return errors.New("更新包缺少 web_statics")
	}
	return nil
}

// InstallWindowsUpdate 准备供独立更新进程替换的文件；每次先清理旧内容，失败不保留残缺目录。
func InstallWindowsUpdate(archivePath, configDir string) (err error) {
	stagingDir := filepath.Join(configDir, "update")
	if err := os.RemoveAll(stagingDir); err != nil {
		return fmt.Errorf("清理更新目录失败：%w", err)
	}
	defer func() {
		if err != nil {
			CleanupUpdatePath(stagingDir)
		}
	}()
	if err := os.MkdirAll(stagingDir, 0755); err != nil {
		return fmt.Errorf("创建更新目录失败：%w", err)
	}
	if err := helpers.ExtractZip(archivePath, stagingDir); err != nil {
		return fmt.Errorf("解压更新包失败：%w", err)
	}
	if err := ValidateReleaseFiles(stagingDir, "QMediaSync.exe"); err != nil {
		return err
	}
	CleanupUpdatePath(archivePath)
	return nil
}

// InstallDockerUpdate 在安装目录同一文件系统内写完更新包，再原子改名通知更新监视器。
func InstallDockerUpdate(archivePath, rootDir string) error {
	stagingDir, err := os.MkdirTemp(filepath.Dir(archivePath), "qms-extract-*")
	if err != nil {
		return fmt.Errorf("创建解压目录失败：%w", err)
	}
	defer CleanupUpdatePath(stagingDir)
	if err := helpers.ExtractTarGz(archivePath, stagingDir); err != nil {
		return fmt.Errorf("解压更新包失败：%w", err)
	}
	srcDir := stagingDir
	if entries, err := os.ReadDir(stagingDir); err == nil && len(entries) == 1 && entries[0].IsDir() {
		srcDir = filepath.Join(stagingDir, entries[0].Name())
	}
	if err := ValidateReleaseFiles(srcDir, "QMediaSync"); err != nil {
		return err
	}
	for _, name := range []string{"QMediaSync", "scripts/docker-entrypoint.sh", "scripts/watch_update.sh"} {
		if err := os.Chmod(filepath.Join(srcDir, name), 0755); err != nil {
			return fmt.Errorf("设置 %s 执行权限失败：%w", name, err)
		}
	}
	file, err := os.CreateTemp(rootDir, ".qms-update-*")
	if err != nil {
		return fmt.Errorf("创建更新包失败：%w", err)
	}
	defer CleanupUpdatePath(file.Name())
	cmd := exec.Command("tar", "-czf", "-", "-C", srcDir, "QMediaSync", "web_statics", "scripts")
	cmd.Stdout = file
	if err := errors.Join(cmd.Run(), file.Close()); err != nil {
		return fmt.Errorf("打包更新文件失败：%w", err)
	}
	if err := os.Rename(file.Name(), filepath.Join(rootDir, "qms.update.tar.gz")); err != nil {
		return fmt.Errorf("交付更新包失败：%w", err)
	}
	CleanupUpdatePath(archivePath)
	return nil
}

// InstallSystemdUpdate 把更新包解压到安装目录下的 update/ 再替换程序文件；解压目录与目标在同一文件系统，
// 可以直接改名。无论成败都会删除解压目录。
func InstallSystemdUpdate(archivePath, rootDir string) error {
	stagingDir := filepath.Join(rootDir, "update")
	if err := os.RemoveAll(stagingDir); err != nil {
		return fmt.Errorf("清理更新目录失败：%w", err)
	}
	defer CleanupUpdatePath(stagingDir)
	if err := helpers.ExtractTarGz(archivePath, stagingDir); err != nil {
		return fmt.Errorf("解压更新包失败：%w", err)
	}
	// 发布包内有一层 QMediaSync_linux_<arch>/ 目录。
	srcDir := stagingDir
	if entries, err := os.ReadDir(stagingDir); err == nil && len(entries) == 1 && entries[0].IsDir() {
		srcDir = filepath.Join(stagingDir, entries[0].Name())
	}
	return InstallReleaseFiles(srcDir, rootDir, "QMediaSync")
}

// renameInstallPath 供测试注入替换中途的失败。
var renameInstallPath = os.Rename

var (
	startUpdateProcess = helpers.StartNewProcess
	stopAppForRestart  = helpers.StopAppForRestart
	executablePath     = os.Executable
)

// TriggerWindowsUpdate 启动独立的 Windows 更新子进程并触发当前进程优雅停机。
func TriggerWindowsUpdate(configDir string) error {
	exePath, err := executablePath()
	if err != nil {
		return fmt.Errorf("获取程序路径失败：%w", err)
	}
	updateDir := filepath.Join(configDir, "update")
	if !helpers.PathExists(updateDir) {
		return fmt.Errorf("更新目录不存在：%s", updateDir)
	}
	if !startUpdateProcess(exePath, updateDir) {
		return errors.New("启动更新进程失败")
	}
	stopAppForRestart()
	return nil
}

// InstallReleaseFiles 替换程序和 web_statics/，旧文件移到 rootDir/old/；任一步失败都恢复已处理的条目。
// binaryName 由 Windows 或 systemd 更新入口指定；scripts/ 仅供 Docker 使用。
func InstallReleaseFiles(srcDir, rootDir, binaryName string) (err error) {
	if err := ValidateReleaseFiles(srcDir, binaryName); err != nil {
		return err
	}
	binary := filepath.Join(srcDir, binaryName)
	if err := os.Chmod(binary, 0755); err != nil {
		return fmt.Errorf("设置 %s 执行权限失败：%w", binaryName, err)
	}
	backupDir := filepath.Join(rootDir, "old")
	if err := os.RemoveAll(backupDir); err != nil {
		return fmt.Errorf("清理旧版本备份失败：%w", err)
	}
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return fmt.Errorf("创建旧版本备份目录失败：%w", err)
	}
	// moved 中的条目原文件已移入备份目录（或原本不存在），回滚时目标位置只可能是新文件或空。
	var moved []string
	defer func() {
		if err == nil {
			return
		}
		for _, m := range slices.Backward(moved) {
			dst := filepath.Join(rootDir, m)
			backup := filepath.Join(backupDir, m)
			if removeErr := os.RemoveAll(dst); removeErr != nil {
				err = errors.Join(err, fmt.Errorf("回滚时删除新版本 %s 失败：%w", m, removeErr))
				continue
			}
			if _, statErr := os.Lstat(backup); statErr != nil {
				continue
			}
			if restoreErr := os.Rename(backup, dst); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("回滚时恢复 %s 失败：%w", m, restoreErr))
			}
		}
	}()
	for _, name := range []string{binaryName, "web_statics"} {
		dst := filepath.Join(rootDir, name)
		if err := renameInstallPath(dst, filepath.Join(backupDir, name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("备份 %s 失败：%w", name, err)
		}
		moved = append(moved, name)
		if err := renameInstallPath(filepath.Join(srcDir, name), dst); err != nil {
			return fmt.Errorf("替换 %s 失败：%w", name, err)
		}
	}
	return nil
}
