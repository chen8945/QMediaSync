package helpers

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

func isCrossDeviceError(err error) bool {
	return strings.Contains(err.Error(), "invalid cross-device link") ||
		strings.Contains(err.Error(), "cross-device link")
}

func isDiffrentDriver(err error) bool {
	return strings.Contains(err.Error(), "different disk drive")
}

// PathExists checks if a given path exists.
func PathExists(path string) bool {
	_, err := os.Stat(path)
	// fmt.Printf("检查路径是否存在：%s => %+v, %v\n", path, info, err)
	return err == nil || os.IsExist(err)
}

// streamCopyBufferSize 流式文件复制和分片校验共用的 64 KiB 缓冲区大小。
const streamCopyBufferSize = 64 * 1024

// CopyFile 以 64 KiB 流式缓冲复制文件，目标已存在时跳过并保留 0777 媒体文件权限。
func CopyFile(src, dst string) error {
	if PathExists(dst) {
		if AppLogger != nil {
			AppLogger.Debugf("文件已存在，跳过复制：%s", dst)
		}
		return nil
	}

	srcFile, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("打开源文件失败：%w", err)
	}
	defer srcFile.Close()

	dir := filepath.Dir(dst)
	if dir != "." && dir != "" {
		if err := CreateDirWithPerm(dir, 0777); err != nil {
			return fmt.Errorf("创建目标目录失败：%w", err)
		}
	}

	return copyOpenedFileWithMode(srcFile, dst, 0777, nil)
}

func copyFileWithMode(src, dst string, perm os.FileMode, buf []byte) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("打开源文件失败：%w", err)
	}
	defer srcFile.Close()

	return copyOpenedFileWithMode(srcFile, dst, perm, buf)
}

func copyOpenedFileWithMode(srcFile *os.File, dst string, perm os.FileMode, buf []byte) (err error) {
	dstFile, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("写入目标文件失败：%w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = dstFile.Close()
		}
		if err != nil {
			_ = os.Remove(dst)
		}
	}()

	if len(buf) == 0 {
		buf = make([]byte, streamCopyBufferSize)
	}
	if _, err = io.CopyBuffer(dstFile, srcFile, buf); err != nil {
		return fmt.Errorf("复制文件内容失败：%w", err)
	}
	closed = true
	if err = dstFile.Close(); err != nil {
		return fmt.Errorf("关闭目标文件失败：%w", err)
	}
	return nil
}

// 移动文件；覆盖模式下绝不先删除目标再复制，防止源缺失或跨设备复制失败丢失既有目标文件。
func MoveFile(src, dst string, overwrite bool) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if dstInfo, dstErr := os.Stat(dst); dstErr == nil {
		if os.SameFile(srcInfo, dstInfo) {
			return nil
		}
		if !overwrite {
			return nil
		}
	} else if !errors.Is(dstErr, os.ErrNotExist) {
		return dstErr
	}
	// 同文件系统优先使用 os.Rename（POSIX 与 Windows 均原生原子替换已有目标文件）。
	err = os.Rename(src, dst)
	if err == nil {
		return nil
	}
	// 跨设备移动：先流式复制到目标同目录临时文件，保留权限后原子替换目标，最后删除源文件。
	if isCrossDeviceError(err) || isDiffrentDriver(err) {
		return moveFileCrossDevice(src, dst, srcInfo.Mode().Perm())
	}
	return err
}

func moveFileCrossDevice(src, dst string, srcPerm os.FileMode) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	srcClosed := false
	defer func() {
		if !srcClosed {
			_ = srcFile.Close()
		}
	}()

	tmpFile, err := os.CreateTemp(filepath.Dir(dst), ".qms-move-*.tmp")
	if err != nil {
		return fmt.Errorf("创建跨设备移动临时文件失败：%w", err)
	}
	tmpPath := tmpFile.Name()
	tmpClosed := false
	removeTmp := true
	defer func() {
		if !tmpClosed {
			_ = tmpFile.Close()
		}
		if removeTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	buf := make([]byte, streamCopyBufferSize)
	if _, err := io.CopyBuffer(tmpFile, srcFile, buf); err != nil {
		return fmt.Errorf("跨设备复制文件内容失败：%w", err)
	}
	if runtime.GOOS != "windows" && srcPerm != 0 {
		if err := tmpFile.Chmod(srcPerm); err != nil {
			return fmt.Errorf("恢复目标文件权限失败：%w", err)
		}
	}
	if err := tmpFile.Close(); err != nil {
		tmpClosed = true
		return fmt.Errorf("关闭跨设备移动临时文件失败：%w", err)
	}
	tmpClosed = true
	if err := srcFile.Close(); err != nil {
		srcClosed = true
		return fmt.Errorf("关闭源文件失败：%w", err)
	}
	srcClosed = true

	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	removeTmp = false
	return os.Remove(src)
}

func WriteJsonFile(filePath string, data any) error {
	jsonData, jsonErr := json.Marshal(data)
	if jsonErr != nil {
		return jsonErr
	}
	return os.WriteFile(filePath, jsonData, 0666)
}

func ReadJsonFile(filePath string, data any) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	return decoder.Decode(data)
}

// 如果文件存在则备份文件，保留 3 个旧版本的文件
// 如果备份文件超过 3 个，则删除最旧的文件直到留下 3 个备份文件
// 如果文件不存在直接返回
func CheckAndBackupFile(filePath string, maxBackupCount int) {
	if !PathExists(filePath) {
		return
	}
	// 备份文件
	for i := maxBackupCount; i > 0; i-- {
		oldPath := fmt.Sprintf("%s.bak.%d", filePath, i)
		newPath := fmt.Sprintf("%s.bak.%d", filePath, i+1)
		if PathExists(oldPath) {
			os.Rename(oldPath, newPath)
		}
	}
	os.Rename(filePath, fmt.Sprintf("%s.bak.1", filePath))
	// 删除多余的备份文件
	for i := maxBackupCount + 1; i > 0; i-- {
		oldPath := fmt.Sprintf("%s.bak.%d", filePath, i)
		if PathExists(oldPath) {
			os.Remove(oldPath)
		}
	}
}

func CreateTempDir() string {
	dir, err := os.MkdirTemp("", "test_")
	if err != nil {
		panic(err)
	}
	return dir
}

func RemoveTempDir(dir string) {
	os.RemoveAll(dir)
}

func ReadFileContent(filepath string) string {
	content, err := os.ReadFile(filepath)
	if err != nil {
		if AppLogger != nil {
			AppLogger.Warnf("读取文件内容失败：%s => %v", filepath, err)
		}
		return ""
	}
	return string(content)
}

func IsRunningInDocker() bool {
	// 检查环境变量
	if env := os.Getenv("DOCKER"); env == "1" {
		return true
	}

	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}

	// 检查 cgroup
	if content, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		if strings.Contains(string(content), "docker") {
			return true
		}
	}

	return false
}

// MoveDir 将 src 下的文件移动到 dst，exclude 指定需要保留的相对路径。
func MoveDir(src, dst string, exclude ...string) error {
	// 检查源目录是否存在
	if !PathExists(src) {
		return fmt.Errorf("源目录不存在：%s", src)
	}

	// 创建目标目录
	err := os.MkdirAll(dst, 0766)
	if err != nil {
		return fmt.Errorf("创建目标目录失败：%v", err)
	}

	// 遍历源目录下的所有文件和子目录
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// 跳过源目录本身
		if path == src {
			return nil
		}

		// 计算相对路径
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if slices.Contains(exclude, relPath) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		// 计算目标路径
		dstPath := filepath.Join(dst, relPath)

		// 如果是目录，创建对应的目标目录
		if info.IsDir() {
			return os.MkdirAll(dstPath, 0766)
		}

		// 如果是文件，移动到目标位置
		return MoveFile(path, dstPath, true)
	})
}

// CleanFileName 清理文件名中的非法字符
func CleanFileName(name string) string {
	// Windows 文件系统非法字符
	illegalChars := regexp.MustCompile(`[<>:"/\\|?*]`)

	// 替换非法字符为下划线
	cleaned := illegalChars.ReplaceAllString(name, "_")

	// 移除开头和结尾的点号和空格（Windows 不允许）
	cleaned = strings.Trim(cleaned, ". ")

	// 如果清理后为空，返回默认名称
	if cleaned == "" {
		return "unnamed_file"
	}

	return cleaned
}

// ReadLines 从指定位置读取完整行，forward 向文件头取历史行，backward 向文件尾读取。
// forward 返回最新行在前，backward 返回较早行在前。
// 返回：读取到的行，新的读取位置，错误信息
func ReadLines(filename string, startPos int64, maxLines int, direction string) ([]string, int64, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	return ReadLinesFromFile(file, startPos, maxLines, direction)
}

// ReadLinesFromFile 从已打开的文件读取，调用方负责关闭文件。
func ReadLinesFromFile(file *os.File, startPos int64, maxLines int, direction string) ([]string, int64, error) {
	stat, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if direction == "backward" {
		return readLinesBackward(file, stat.Size(), startPos, maxLines)
	}
	return readLinesForward(file, stat.Size(), startPos, maxLines)
}

// 向后读取
func readLinesBackward(file *os.File, fileSize, startPos int64, maxLines int) ([]string, int64, error) {

	// 如果起始位置超过文件大小，返回空结果
	if startPos >= fileSize {
		return []string{}, fileSize, nil
	}
	if startPos < 0 {
		startPos = 0
	}

	// 设置读取起始位置
	_, err := file.Seek(startPos, io.SeekStart)
	if err != nil {
		return nil, 0, err
	}

	lines := make([]string, 0, maxLines)
	reader := bufio.NewReader(file)
	var bytesRead int64

	for len(lines) < maxLines {
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return nil, 0, err
		}
		if len(line) == 0 {
			break
		}
		bytesRead += int64(len(line))
		lines = append(lines, strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"))
		if err == io.EOF {
			break
		}
	}

	newPosition := min(startPos+bytesRead, fileSize)

	return lines, newPosition, nil
}

// 向前读取
func readLinesForward(file *os.File, fileSize, startPos int64, maxLines int) ([]string, int64, error) {

	// 如果起始位置是文件末尾，或者超过文件大小，则从文件末尾开始
	if startPos < 0 || startPos > fileSize {
		startPos = fileSize
	}

	lines := make([]string, 0, maxLines)
	const bufferSize = 64 * 1024 // 64 KB 缓冲区
	buf := make([]byte, bufferSize)

	currentPos := startPos
	lineEnd := startPos
	newPosition := startPos

	for currentPos > 0 && len(lines) < maxLines {
		// 计算本次读取的大小
		readSize := min(currentPos, int64(bufferSize))

		// 计算读取位置
		readPos := currentPos - readSize

		// 读取数据块
		n, err := file.ReadAt(buf[:readSize], readPos)
		if err != nil && err != io.EOF {
			return nil, 0, err
		}

		// 在缓冲区中从后往前扫描行
		scanPos := n
		for scanPos > 0 && len(lines) < maxLines {
			// 查找上一个换行符
			newlinePos := bytes.LastIndexByte(buf[:scanPos], '\n')

			if newlinePos == -1 && readPos > 0 {
				// 保留 lineEnd，找到前一个块中的行首后再读取整行。
				break
			}

			lineStart := readPos + int64(newlinePos+1)
			if lineStart < lineEnd {
				var line string
				if lineEnd <= readPos+int64(n) {
					line = string(buf[lineStart-readPos : lineEnd-readPos])
				} else {
					data := make([]byte, lineEnd-lineStart)
					if _, err := file.ReadAt(data, lineStart); err != nil {
						return nil, 0, err
					}
					line = string(data)
				}
				lines = append(lines, line)
			}
			newPosition = lineStart
			if newlinePos == -1 {
				break
			}

			lineEnd = readPos + int64(newlinePos)
			scanPos = newlinePos
		}

		currentPos = readPos

		// 如果当前块没有找到足够的行，继续向前读取
		if len(lines) >= maxLines {
			break
		}
	}
	if currentPos == 0 && len(lines) < maxLines {
		newPosition = 0
	}
	return lines, newPosition, nil
}

// CreateDirWithPerm 创建文件夹并设置权限
func CreateDirWithPerm(dirPath string, perm os.FileMode) error {
	// 创建目录
	if err := os.MkdirAll(dirPath, perm); err != nil {
		return fmt.Errorf("创建目录 %s 失败：%v", dirPath, err)
	}
	return nil
}

// WriteFileWithPerm 写入文件并设置权限
func WriteFileWithPerm(filePath string, content []byte, perm os.FileMode) error {
	// 先检查路径是否有文件夹，如果有则先创建文件夹
	dir := filepath.Dir(filePath)
	if dir != "." && dir != "" {
		if err := CreateDirWithPerm(dir, perm); err != nil {
			return fmt.Errorf("创建目录失败：%v", err)
		}
	}
	// 写入文件
	err := os.WriteFile(filePath, content, perm)
	if err != nil {
		return fmt.Errorf("写入文件失败：%v", err)
	}
	return nil
}

// CopyDir 将 srcDir 下的所有文件以 64 KiB 流式缓冲复制到 dstDir 下。
func CopyDir(srcDir, dstDir string) error {
	// 创建目标目录
	err := os.MkdirAll(dstDir, 0755)
	if err != nil {
		return fmt.Errorf("创建目标目录失败：%v", err)
	}

	buf := make([]byte, streamCopyBufferSize)

	// 遍历源目录
	return filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// 计算相对路径
		relPath, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}

		destPath := filepath.Join(dstDir, relPath)

		if info.IsDir() {
			// 创建子目录
			return os.MkdirAll(destPath, info.Mode())
		}
		return copyFileWithMode(path, destPath, info.Mode(), buf)
	})
}

type FileChunkMD5Result struct {
	FileMD5          string   `json:"file_md5"`
	ChunkMD5s        []string `json:"chunk_md5s"`
	ChunkSize        int64    `json:"chunk_size"`
	ChunkCount       int      `json:"chunk_count"`
	FileSize         int64    `json:"file_size"`
	ChunkMD5sJsonStr string   `json:"chunk_md5s_json_str"`
}

const (
	DefaultChunkSize = 4 * 1024 * 1024
	MaxChunkCount    = 1024
)

func CalculateFileChunkMD5(filePath string, chunkSize int64) (*FileChunkMD5Result, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("打开文件失败：%v", err)
	}
	defer file.Close()

	fileInfo, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("获取文件信息失败：%v", err)
	}
	fileSize := fileInfo.Size()

	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}

	buf := make([]byte, streamCopyBufferSize)

	if fileSize <= chunkSize {
		hash := md5.New()
		if _, err := io.CopyBuffer(hash, file, buf); err != nil {
			return nil, fmt.Errorf("计算文件 MD5 失败：%v", err)
		}
		fileMD5 := hex.EncodeToString(hash.Sum(nil))
		return &FileChunkMD5Result{
			FileMD5:    fileMD5,
			ChunkMD5s:  []string{fileMD5},
			ChunkSize:  fileSize,
			ChunkCount: 1,
			FileSize:   fileSize,
		}, nil
	}

	expectedChunks := int((fileSize + chunkSize - 1) / chunkSize)
	if expectedChunks > MaxChunkCount {
		chunkSize = (fileSize + int64(MaxChunkCount) - 1) / int64(MaxChunkCount)
	}

	chunkMD5s := make([]string, 0, min(expectedChunks, MaxChunkCount))
	fileHash := md5.New()
	position := int64(0)

	for position < fileSize {
		readSize := min(fileSize-position, chunkSize)
		chunkHash := md5.New()
		n, err := io.CopyBuffer(io.MultiWriter(fileHash, chunkHash), io.LimitReader(file, readSize), buf)
		if err != nil {
			return nil, fmt.Errorf("读取文件分片失败：%v", err)
		}
		if n == 0 {
			break
		}

		chunkMD5s = append(chunkMD5s, hex.EncodeToString(chunkHash.Sum(nil)))
		position += n
	}

	return &FileChunkMD5Result{
		FileMD5:    hex.EncodeToString(fileHash.Sum(nil)),
		ChunkMD5s:  chunkMD5s,
		ChunkSize:  chunkSize,
		ChunkCount: len(chunkMD5s),
		FileSize:   fileSize,
	}, nil
}

const (
	PartialMD5Size = 256 * 1024
)

func CalculateFilePartialMD5(filePath string) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("打开文件失败：%v", err)
	}
	defer file.Close()

	fileInfo, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("获取文件信息失败：%v", err)
	}
	fileSize := fileInfo.Size()

	hash := md5.New()

	if fileSize <= PartialMD5Size {
		if _, err := io.Copy(hash, file); err != nil {
			return "", fmt.Errorf("计算文件 MD5 失败：%v", err)
		}
	} else {
		buf := make([]byte, PartialMD5Size)
		n, err := file.Read(buf)
		if err != nil && err != io.EOF {
			return "", fmt.Errorf("读取文件失败：%v", err)
		}
		hash.Write(buf[:n])
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

func ExtractFileChunkToTemp(filePath string, chunkSize int64, chunkIndex int) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("打开文件失败：%v", err)
	}
	defer file.Close()

	fileInfo, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("获取文件信息失败：%v", err)
	}
	fileSize := fileInfo.Size()

	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}

	if chunkIndex < 0 {
		return "", fmt.Errorf("分片序号无效：%d", chunkIndex)
	}

	offset := int64(chunkIndex) * chunkSize
	if offset >= fileSize {
		return "", fmt.Errorf("分片序号超出文件范围：%d", chunkIndex)
	}

	remaining := fileSize - offset
	readSize := min(remaining, chunkSize)

	buf := make([]byte, readSize)
	n, err := file.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return "", fmt.Errorf("读取文件分片失败：%v", err)
	}

	tempFile, err := os.CreateTemp("", "chunk_*")
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败：%v", err)
	}
	defer tempFile.Close()

	if _, err := tempFile.Write(buf[:n]); err != nil {
		os.Remove(tempFile.Name())
		return "", fmt.Errorf("写入临时文件失败：%v", err)
	}

	return tempFile.Name(), nil
}

func IsDirEmpty(dirPath string) bool {
	dir, err := os.Open(dirPath)
	if err != nil {
		return false
	}
	defer dir.Close()

	// 读取目录下的所有文件
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return false
	}

	// 如果目录下没有文件或子目录，返回 true
	return len(names) == 0
}

// SanitizePathSegments 把外部输入收敛为安全的相对路径。
// 按 / 和 \ 逐层去掉首尾空白，丢弃空层级以及 . 和 .. 层级，返回以 / 分隔的相对路径。
// 命名模板渲染结果、二级分类名等会参与目标路径拼接的值必须先经过这里，
// 避免绝对路径、反斜杠和 .. 片段跨出目标根目录。
func SanitizePathSegments(path string) string {
	segments := strings.FieldsFunc(path, func(r rune) bool {
		return r == '/' || r == '\\'
	})
	cleaned := make([]string, 0, len(segments))
	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		if segment == "" || segment == "." || segment == ".." {
			continue
		}
		cleaned = append(cleaned, segment)
	}
	return strings.Join(cleaned, "/")
}

// EnsureWithinDir 校验 fullPath 仍位于 baseDir 内，用于落盘前的最终防线。
// baseDir 为空表示调用方没有根目录约束，跳过校验。
func EnsureWithinDir(baseDir, fullPath string) error {
	if baseDir == "" {
		return nil
	}
	base := filepath.Clean(baseDir)
	target := filepath.Clean(fullPath)
	if target == base {
		return nil
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return fmt.Errorf("无法计算 %s 相对 %s 的路径：%v", fullPath, baseDir, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("检测到路径遍历风险：%s 不在 %s 内", fullPath, baseDir)
	}
	return nil
}

// SafeJoin 安全地连接基础路径和用户输入的路径
func SafeJoin(baseDir, userInput string) (string, error) {
	// 清理用户输入
	cleanInput := filepath.Clean(userInput)

	// 移除开头的路径分隔符
	cleanInput = strings.TrimPrefix(cleanInput, string(filepath.Separator))

	// 如果是 Windows，也处理反斜杠
	if filepath.Separator == '\\' {
		cleanInput = strings.TrimPrefix(cleanInput, "/")
	}

	// 连接路径
	fullPath := filepath.Join(baseDir, cleanInput)

	// 验证最终路径是否仍在基础目录内
	if !strings.HasPrefix(fullPath, filepath.Clean(baseDir)+string(filepath.Separator)) &&
		fullPath != filepath.Clean(baseDir) {
		return "", fmt.Errorf("检测到路径遍历风险：%s", userInput)
	}

	return fullPath, nil
}

var (
	// ErrPathOutsideRoot 表示目标路径不合法、尝试越出根目录或包含符号链接。
	ErrPathOutsideRoot = errors.New("路径超出允许目录边界或包含符号链接")
	// ErrNotRegularFile 表示目标存在但不是普通文件（例如目录或特殊文件）。
	ErrNotRegularFile = errors.New("目标不是普通文件")
)

// OpenRegularFileInRoot 以 os.OpenRoot 约束在 rootDir 内打开普通文件。
// 函数会先规范化 rootDir，拒绝根目录本身、路径穿越、叶子及任意中间目录符号链接，
// 校验目标为普通文件并核对打开前后文件身份一致，最后关闭 os.Root 后返回已打开的文件与元信息。
func OpenRegularFileInRoot(rootDir, targetPath string) (*os.File, os.FileInfo, error) {
	rootDir = strings.TrimSpace(rootDir)
	targetPath = strings.TrimSpace(targetPath)
	if rootDir == "" {
		return nil, nil, fmt.Errorf("%w：根目录不能为空", ErrPathOutsideRoot)
	}
	if targetPath == "" || strings.ContainsRune(targetPath, 0) {
		return nil, nil, fmt.Errorf("%w：目标路径无效", ErrPathOutsideRoot)
	}

	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, nil, err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, nil, err
	}
	rootStat, err := os.Lstat(realRoot)
	if err != nil {
		return nil, nil, err
	}
	if !rootStat.IsDir() || rootStat.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, nil, fmt.Errorf("%w：根目录不是有效目录", ErrPathOutsideRoot)
	}

	rel, err := resolveRelativePathInRoot(absRoot, realRoot, targetPath)
	if err != nil {
		return nil, nil, err
	}

	root, err := os.OpenRoot(realRoot)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	parts := strings.Split(rel, string(filepath.Separator))
	current := ""
	var leafInfo os.FileInfo
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, nil, fmt.Errorf("%w：目标路径片段无效", ErrPathOutsideRoot)
		}
		if i == 0 {
			current = part
		} else {
			current = filepath.Join(current, part)
		}
		info, lerr := root.Lstat(current)
		if lerr != nil {
			return nil, nil, lerr
		}
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return nil, nil, fmt.Errorf("%w：禁止通过符号链接访问", ErrPathOutsideRoot)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return nil, nil, fmt.Errorf("%w：中间路径不是目录", ErrPathOutsideRoot)
		}
		leafInfo = info
	}
	if leafInfo == nil || !leafInfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%w：仅允许打开普通文件", ErrNotRegularFile)
	}

	file, err := root.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	openedInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !openedInfo.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w：仅允许打开普通文件", ErrNotRegularFile)
	}
	if !os.SameFile(leafInfo, openedInfo) {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w：文件在打开期间发生替换", ErrPathOutsideRoot)
	}
	return file, openedInfo, nil
}

func resolveRelativePathInRoot(absRoot, realRoot, targetPath string) (string, error) {
	// 拒绝任何显式 ".." 片段，防止借助符号链接或混合分隔符绕过词法折叠。
	for part := range strings.FieldsFuncSeq(targetPath, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return "", fmt.Errorf("%w：目标路径不能包含上级目录引用", ErrPathOutsideRoot)
		}
	}

	var rel string
	if filepath.IsAbs(targetPath) {
		cleanTarget := filepath.Clean(targetPath)
		var err error
		rel, err = filepath.Rel(absRoot, cleanTarget)
		if err != nil || !filepath.IsLocal(rel) {
			rel, err = filepath.Rel(realRoot, cleanTarget)
			if err != nil || !filepath.IsLocal(rel) {
				return "", fmt.Errorf("%w：目标路径不在根目录内", ErrPathOutsideRoot)
			}
		}
	} else {
		if strings.HasPrefix(targetPath, "/") || strings.HasPrefix(targetPath, `\`) {
			return "", fmt.Errorf("%w：目标路径不能以路径分隔符开头", ErrPathOutsideRoot)
		}
		rel = filepath.Clean(filepath.FromSlash(targetPath))
		if !filepath.IsLocal(rel) {
			return "", fmt.Errorf("%w：目标路径超出根目录边界", ErrPathOutsideRoot)
		}
	}

	if rel == "" || rel == "." {
		return "", fmt.Errorf("%w：不允许直接访问根目录本身", ErrPathOutsideRoot)
	}
	return rel, nil
}
