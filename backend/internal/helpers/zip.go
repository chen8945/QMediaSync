package helpers

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	maxArchiveExtractBytes int64 = 512 * 1024 * 1024
	maxArchiveExtractFiles       = 20000
)

func safeArchiveMode(mode os.FileMode, isDir bool) os.FileMode {
	perm := mode.Perm() & 0o755
	if isDir {
		if perm == 0 {
			return 0o755
		}
		return perm | 0o700
	}
	if perm == 0 {
		return 0o644
	}
	return perm
}

// 解压 .tar.gz 文件
func ExtractTarGz(src, dst string) error {
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstAbs, 0755); err != nil {
		return err
	}

	// 打开源文件
	file, err := os.Open(src)
	if err != nil {
		return err
	}
	defer file.Close()

	// 创建 gzip 读取器
	gzr, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer gzr.Close()

	// 创建 tar 读取器
	tr := tar.NewReader(gzr)

	var totalBytes int64
	var fileCount int

	// 遍历 tar 文件中的每个文件/目录
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break // 文件结束
		}
		if err != nil {
			return err
		}

		fileCount++
		if fileCount > maxArchiveExtractFiles {
			return fmt.Errorf("归档文件数量超出限制（最多 %d 个）", maxArchiveExtractFiles)
		}

		target, err := safeArchiveTarget(dstAbs, header.Name)
		if err != nil {
			return err
		}

		// 根据文件类型处理
		switch header.Typeflag {
		case tar.TypeDir: // 目录
			if err := ensureNoSymlinkInPath(dstAbs, target); err != nil {
				return err
			}
			if err := os.MkdirAll(target, safeArchiveMode(os.FileMode(header.Mode), true)); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA: // 普通文件
			if header.Size < 0 {
				return fmt.Errorf("不安全的归档文件大小：%s", header.Name)
			}
			remaining := maxArchiveExtractBytes - totalBytes
			if header.Size > remaining {
				return fmt.Errorf("归档解压总大小超出限制（最大 %s）", FormatBytes(maxArchiveExtractBytes))
			}
			if err := ensureNoSymlinkInPath(dstAbs, target); err != nil {
				return err
			}
			// 创建目录（如果不存在）
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			if err := ensureNoSymlinkInPath(dstAbs, target); err != nil {
				return err
			}

			// 创建文件
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, safeArchiveMode(os.FileMode(header.Mode), false))
			if err != nil {
				return err
			}

			// 复制文件内容（受剩余配额限制）
			written, copyErr := io.Copy(f, io.LimitReader(tr, remaining+1))
			closeErr := f.Close()
			totalBytes += written
			if copyErr != nil || closeErr != nil {
				_ = os.Remove(target)
				return errors.Join(copyErr, closeErr)
			}
			if totalBytes > maxArchiveExtractBytes {
				_ = os.Remove(target)
				return fmt.Errorf("归档解压总大小超出限制（最大 %s）", FormatBytes(maxArchiveExtractBytes))
			}
		case tar.TypeSymlink, tar.TypeLink: // 拒绝符号链接和硬链接
			return fmt.Errorf("不允许解压不安全的符号链接或硬链接：%s", header.Name)
		default:
			return fmt.Errorf("未知的文件类型：%v in %s", header.Typeflag, header.Name)
		}
	}

	return nil
}

// 创建 .tar.gz 文件
func CreateTarGz(src, dst string) error {
	// 创建目标文件
	file, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer file.Close()

	// 创建 gzip 写入器
	gzw := gzip.NewWriter(file)
	defer gzw.Close()

	// 创建 tar 写入器
	tw := tar.NewWriter(gzw)
	defer tw.Close()

	// 遍历源目录
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// 创建 tar header
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}

		// 修正路径（使用相对路径）
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if relPath == "." {
			return nil // 跳过根目录
		}
		header.Name = relPath

		// 写入 header
		if werr := tw.WriteHeader(header); werr != nil {
			return werr
		}

		// 如果是普通文件，写入内容
		if !info.Mode().IsRegular() {
			return nil
		}

		// 打开文件
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()

		// 复制文件内容
		_, err = io.Copy(tw, f)
		return err
	})
}

// 解压 ZIP 文件
func ExtractZip(src, dst string) error {
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		return err
	}

	// 打开 ZIP 文件
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	var totalBytes int64
	var fileCount int

	// 遍历 ZIP 文件中的每个文件
	for _, f := range r.File {
		fileCount++
		if fileCount > maxArchiveExtractFiles {
			return fmt.Errorf("归档文件数量超出限制（最多 %d 个）", maxArchiveExtractFiles)
		}

		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("不允许解压不安全的符号链接：%s", f.Name)
		}

		// 处理文件路径（防止路径遍历攻击）
		filePath, err := safeArchiveTarget(dstAbs, f.Name)
		if err != nil {
			return err
		}

		if AppLogger != nil {
			AppLogger.Debugf("解压文件：%s", filePath)
		}

		// 处理目录
		if f.FileInfo().IsDir() {
			if err := ensureNoSymlinkInPath(dstAbs, filePath); err != nil {
				return err
			}
			if err := os.MkdirAll(filePath, safeArchiveMode(f.Mode(), true)); err != nil {
				return err
			}
			continue
		}

		remaining := maxArchiveExtractBytes - totalBytes
		if f.UncompressedSize64 > uint64(remaining) {
			return fmt.Errorf("归档解压总大小超出限制（最大 %s）", FormatBytes(maxArchiveExtractBytes))
		}

		if err := ensureNoSymlinkInPath(dstAbs, filePath); err != nil {
			return err
		}
		// 创建目录（如果不存在）
		if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
			return err
		}
		if err := ensureNoSymlinkInPath(dstAbs, filePath); err != nil {
			return err
		}

		// 创建目标文件
		dstFile, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, safeArchiveMode(f.Mode(), false))
		if err != nil {
			return err
		}

		// 打开 ZIP 中的文件
		srcFile, err := f.Open()
		if err != nil {
			dstFile.Close()
			return err
		}

		// 复制文件内容（受剩余配额限制）
		written, copyErr := io.Copy(dstFile, io.LimitReader(srcFile, remaining+1))

		// 关闭文件（即使出错也要关闭）
		closeErr := errors.Join(copyErr, dstFile.Close(), srcFile.Close())
		totalBytes += written
		if closeErr != nil {
			_ = os.Remove(filePath)
			return closeErr
		}
		if totalBytes > maxArchiveExtractBytes {
			_ = os.Remove(filePath)
			return fmt.Errorf("归档解压总大小超出限制（最大 %s）", FormatBytes(maxArchiveExtractBytes))
		}
	}

	return nil
}

func safeArchiveTarget(base, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("不安全的文件路径：%s", name)
	}
	normalized := strings.ReplaceAll(name, "\\", "/")
	if path.IsAbs(normalized) || filepath.IsAbs(name) || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("不安全的文件路径：%s", name)
	}
	cleanName := path.Clean(normalized)
	if cleanName == "." || cleanName == ".." || strings.HasPrefix(cleanName, "../") {
		return "", fmt.Errorf("不安全的文件路径：%s", name)
	}
	target := filepath.Join(base, filepath.FromSlash(cleanName))
	if !isSafePath(base, target) {
		return "", fmt.Errorf("不安全的文件路径：%s", name)
	}
	return target, nil
}

func ensureNoSymlinkInPath(base, target string) error {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("不安全的文件路径：%s", target)
	}

	current := base
	for part := range strings.SplitSeq(rel, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("解压路径包含符号链接：%s", current)
		}
	}
	return nil
}

// 安全检查：确保解压路径在目标目录内
func isSafePath(base, path string) bool {
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return false
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(baseAbs, pathAbs)
	if err != nil {
		return false
	}
	return rel == "." || (!filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

// 将 src 目录内的所有文件打包成 ZIP 文件 dst
func ZipDir(src, dst string) (err error) {
	// 创建目标 ZIP 文件
	file, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()

	// 创建 ZIP 写入器
	w := zip.NewWriter(file)
	defer func() { err = errors.Join(err, w.Close()) }()

	// 遍历源目录
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// 创建 ZIP header
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}

		// 修正路径（使用相对路径）
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if relPath == "." {
			return nil // 跳过根目录
		}
		header.Name = filepath.ToSlash(relPath)
		if info.IsDir() {
			header.Name += "/"
		}

		// 普通文件使用 Deflate 压缩；目录等条目保留默认 Store。
		if info.Mode().IsRegular() {
			header.Method = zip.Deflate
		}

		// 写入 header
		zipFile, err := w.CreateHeader(header)
		if err != nil {
			return err
		}

		// 如果是普通文件，写入内容
		if !info.Mode().IsRegular() {
			return nil
		}

		// 打开文件
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()

		// 复制文件内容
		_, err = io.Copy(zipFile, f)
		return err
	})
}
