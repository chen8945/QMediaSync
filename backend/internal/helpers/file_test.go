package helpers

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadLinesPreservesLongLinesAndPagePositions(t *testing.T) {
	longLine := "头部" + strings.Repeat("中", 24000) + "尾部"
	for _, tt := range []struct {
		name    string
		newline bool
	}{
		{name: "terminated", newline: true},
		{name: "unterminated_eof"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.log")
			content := "first\n\n" + longLine + "\nlast"
			if tt.newline {
				content += "\n"
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}

			lines, pos, err := ReadLines(path, -1, 2, "forward")
			if err != nil || !slices.Equal(lines, []string{"last", longLine}) || pos != int64(len("first\n\n")) {
				t.Fatalf("forward page: lines=%d pos=%d err=%v", len(lines), pos, err)
			}
			lines, pos, err = ReadLines(path, pos, 2, "forward")
			if err != nil || !slices.Equal(lines, []string{"first"}) || pos != 0 {
				t.Fatalf("older page: lines=%d pos=%d err=%v", len(lines), pos, err)
			}

			lines, pos, err = ReadLines(path, -1, 2, "backward")
			if err != nil || !slices.Equal(lines, []string{"first", ""}) || pos != int64(len("first\n\n")) {
				t.Fatalf("backward page: lines=%d pos=%d err=%v", len(lines), pos, err)
			}
			lines, pos, err = ReadLines(path, pos, 2, "backward")
			if err != nil || !slices.Equal(lines, []string{longLine, "last"}) || pos != int64(len(content)) {
				t.Fatalf("newer page: lines=%d pos=%d err=%v", len(lines), pos, err)
			}
			lines, pos, err = ReadLines(path, pos, 2, "backward")
			if err != nil || len(lines) != 0 || pos != int64(len(content)) {
				t.Fatalf("EOF page: lines=%d pos=%d err=%v", len(lines), pos, err)
			}
		})
	}
}

func TestReadLinesForwardStopsAtEmptyOrBlankFile(t *testing.T) {
	for _, tt := range []struct {
		name    string
		content string
	}{
		{name: "empty"},
		{name: "blank", content: "\n\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.log")
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}
			lines, pos, err := ReadLines(path, -1, 10, "forward")
			if err != nil || len(lines) != 0 || pos != 0 {
				t.Fatalf("empty page must stop: lines=%d pos=%d err=%v", len(lines), pos, err)
			}
		})
	}
}

func TestReadLinesFromFilePreservesPartialEOFAndLeavesHandleOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, []byte("old\npartial"), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	lines, pos, err := ReadLinesFromFile(file, -1, 10, "backward")
	if err != nil || !slices.Equal(lines, []string{"old", "partial"}) || pos != 11 {
		t.Fatalf("已打开文件的静态尾行读取错误: lines=%v pos=%d err=%v", lines, pos, err)
	}
	if _, err := file.Stat(); err != nil {
		t.Fatalf("读取函数不应关闭调用方的文件: %v", err)
	}
}

const (
	testFilePath = "C:\\Users\\qicfa\\Videos\\NarakaBladepoint\\Record\\Naraka-record-20251228-18-13-54.mp4"
)

func TestCalculateFilePartialMD5(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	md5, err := CalculateFilePartialMD5(testFilePath)
	if err != nil {
		t.Fatalf("计算文件部分 MD5 失败: %v", err)
	}

	if md5 == "" {
		t.Error("MD5 值为空")
	}

	t.Logf("文件前256KB MD5: %s", md5)
}

func TestCalculateFileChunkMD5_DefaultChunkSize(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	result, err := CalculateFileChunkMD5(testFilePath, 0)
	if err != nil {
		t.Fatalf("计算文件分片 MD5 失败: %v", err)
	}

	if result.FileMD5 == "" {
		t.Error("文件 MD5 为空")
	}

	if len(result.ChunkMD5s) == 0 {
		t.Error("分片 MD5 数组为空")
	}

	if result.ChunkSize <= 0 {
		t.Error("分片大小无效")
	}

	if result.ChunkCount <= 0 {
		t.Error("分片数量无效")
	}

	if result.ChunkCount != len(result.ChunkMD5s) {
		t.Errorf("分片数量不匹配: ChunkCount=%d, len(ChunkMD5s)=%d", result.ChunkCount, len(result.ChunkMD5s))
	}

	t.Logf("文件 MD5: %s", result.FileMD5)
	t.Logf("分片大小: %d bytes (%.2f MB)", result.ChunkSize, float64(result.ChunkSize)/1024/1024)
	t.Logf("分片数量: %d", result.ChunkCount)
	t.Logf("分片 MD5 数量: %d", len(result.ChunkMD5s))
}

func TestCalculateFileChunkMD5_CustomChunkSize(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	customChunkSize := int64(8 * 1024 * 1024)
	result, err := CalculateFileChunkMD5(testFilePath, customChunkSize)
	if err != nil {
		t.Fatalf("计算文件分片 MD5 失败: %v", err)
	}

	if result.FileMD5 == "" {
		t.Error("文件 MD5 为空")
	}

	if len(result.ChunkMD5s) == 0 {
		t.Error("分片 MD5 数组为空")
	}

	if result.ChunkCount != len(result.ChunkMD5s) {
		t.Errorf("分片数量不匹配: ChunkCount=%d, len(ChunkMD5s)=%d", result.ChunkCount, len(result.ChunkMD5s))
	}

	t.Logf("指定分片大小: %d bytes (%.2f MB)", customChunkSize, float64(customChunkSize)/1024/1024)
	t.Logf("实际分片大小: %d bytes (%.2f MB)", result.ChunkSize, float64(result.ChunkSize)/1024/1024)
	t.Logf("文件 MD5: %s", result.FileMD5)
	t.Logf("分片数量: %d", result.ChunkCount)
}

func TestCalculateFileChunkMD5_SmallFile(t *testing.T) {
	smallFilePath := "F:\\test\\百度\\Media\\电影\\动画电影\\疯狂动物城 (2016)\\poster.jpg"
	if !PathExists(smallFilePath) {
		t.Skipf("小文件不存在: %s", smallFilePath)
	}

	result, err := CalculateFileChunkMD5(smallFilePath, 0)
	if err != nil {
		t.Fatalf("计算文件分片 MD5 失败: %v", err)
	}

	if result.ChunkCount != 1 {
		t.Errorf("小文件应该只有 1 个分片，实际为: %d", result.ChunkCount)
	}

	if len(result.ChunkMD5s) != 1 {
		t.Errorf("小文件应该只有 1 个分片 MD5，实际为: %d", len(result.ChunkMD5s))
	}

	if result.FileMD5 != result.ChunkMD5s[0] {
		t.Error("小文件的文件 MD5 应该等于分片 MD5")
	}

	t.Logf("小文件 MD5: %s", result.FileMD5)
	t.Logf("文件大小: %d bytes", result.ChunkSize)
}

func TestCalculateFileChunkMD5_LargeFile(t *testing.T) {
	largeFilePath := "D:\\path\\to\\large\\file.mkv"
	if !PathExists(largeFilePath) {
		t.Skipf("大文件不存在: %s", largeFilePath)
	}

	fileInfo, err := os.Stat(largeFilePath)
	if err != nil {
		t.Fatalf("获取文件信息失败: %v", err)
	}

	t.Logf("大文件大小: %.2f MB", float64(fileInfo.Size())/1024/1024)

	result, err := CalculateFileChunkMD5(largeFilePath, 0)
	if err != nil {
		t.Fatalf("计算文件分片 MD5 失败: %v", err)
	}

	if result.ChunkCount > MaxChunkCount {
		t.Errorf("分片数量超过最大限制: %d > %d", result.ChunkCount, MaxChunkCount)
	}

	t.Logf("文件 MD5: %s", result.FileMD5)
	t.Logf("分片大小: %.2f MB", float64(result.ChunkSize)/1024/1024)
	t.Logf("分片数量: %d (最大限制: %d)", result.ChunkCount, MaxChunkCount)
}

func TestCalculateFilePartialMD5_SmallFile(t *testing.T) {
	smallFilePath := "D:\\path\\to\\small\\file.txt"
	if !PathExists(smallFilePath) {
		t.Skipf("小文件不存在: %s", smallFilePath)
	}

	fileInfo, err := os.Stat(smallFilePath)
	if err != nil {
		t.Fatalf("获取文件信息失败: %v", err)
	}

	if fileInfo.Size() <= PartialMD5Size {
		t.Logf("文件大小: %d bytes (小于等于256KB)", fileInfo.Size())
	}

	md5, err := CalculateFilePartialMD5(smallFilePath)
	if err != nil {
		t.Fatalf("计算文件部分 MD5 失败: %v", err)
	}

	if md5 == "" {
		t.Error("MD5 值为空")
	}

	t.Logf("小文件 MD5: %s", md5)
}

func TestCalculateFileChunkMD5_Consistency(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	result1, err := CalculateFileChunkMD5(testFilePath, 0)
	if err != nil {
		t.Fatalf("第一次计算失败: %v", err)
	}

	result2, err := CalculateFileChunkMD5(testFilePath, 0)
	if err != nil {
		t.Fatalf("第二次计算失败: %v", err)
	}

	if result1.FileMD5 != result2.FileMD5 {
		t.Errorf("文件 MD5 不一致: %s != %s", result1.FileMD5, result2.FileMD5)
	}

	if len(result1.ChunkMD5s) != len(result2.ChunkMD5s) {
		t.Errorf("分片数量不一致: %d != %d", len(result1.ChunkMD5s), len(result2.ChunkMD5s))
	}

	for i := 0; i < len(result1.ChunkMD5s); i++ {
		if result1.ChunkMD5s[i] != result2.ChunkMD5s[i] {
			t.Errorf("分片 %d 的 MD5 不一致: %s != %s", i, result1.ChunkMD5s[i], result2.ChunkMD5s[i])
		}
	}

	t.Logf("一致性测试通过，文件 MD5: %s", result1.FileMD5)
}

func TestExtractFileChunkToTemp(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	chunkSize := int64(4 * 1024 * 1024)
	chunkIndex := 0

	tempFile, err := ExtractFileChunkToTemp(testFilePath, chunkSize, chunkIndex)
	if err != nil {
		t.Fatalf("提取文件分片到临时文件失败: %v", err)
	}
	defer os.Remove(tempFile)

	t.Logf("临时文件路径: %s", tempFile)

	if !PathExists(tempFile) {
		t.Error("临时文件不存在")
	}

	fileInfo, err := os.Stat(tempFile)
	if err != nil {
		t.Fatalf("获取临时文件信息失败: %v", err)
	}

	t.Logf("分片大小: %d bytes (%.2f MB)", fileInfo.Size(), float64(fileInfo.Size())/1024/1024)
}

func TestExtractFileChunkToTemp_LastChunk(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	result, err := CalculateFileChunkMD5(testFilePath, 0)
	if err != nil {
		t.Fatalf("获取文件分片信息失败: %v", err)
	}

	if result.ChunkCount < 2 {
		t.Skipf("文件分片数量不足，需要至少 2 个分片，当前: %d", result.ChunkCount)
	}

	chunkIndex := result.ChunkCount - 1
	tempFile, err := ExtractFileChunkToTemp(testFilePath, result.ChunkSize, chunkIndex)
	if err != nil {
		t.Fatalf("提取最后一个分片到临时文件失败: %v", err)
	}
	defer os.Remove(tempFile)

	t.Logf("临时文件路径: %s", tempFile)
	t.Logf("最后一个分片序号: %d", chunkIndex)

	fileInfo, err := os.Stat(tempFile)
	if err != nil {
		t.Fatalf("获取临时文件信息失败: %v", err)
	}

	t.Logf("最后一个分片大小: %d bytes (%.2f MB)", fileInfo.Size(), float64(fileInfo.Size())/1024/1024)
}

func TestExtractFileChunkToTemp_InvalidIndex(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	testCases := []struct {
		name       string
		chunkIndex int
	}{
		{"负数分片序号", -1},
		{"超出范围的分片序号", 999999},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ExtractFileChunkToTemp(testFilePath, 4*1024*1024, tc.chunkIndex)
			if err == nil {
				t.Error("期望返回错误，但返回成功")
			}
			t.Logf("预期错误: %v", err)
		})
	}
}

func TestExtractFileChunkToTemp_MultipleChunks(t *testing.T) {
	if !PathExists(testFilePath) {
		t.Skipf("测试文件不存在: %s", testFilePath)
	}

	result, err := CalculateFileChunkMD5(testFilePath, 0)
	if err != nil {
		t.Fatalf("获取文件分片信息失败: %v", err)
	}

	maxChunks := min(result.ChunkCount, 5)
	tempFiles := make([]string, 0, maxChunks)

	defer func() {
		for _, tempFile := range tempFiles {
			os.Remove(tempFile)
		}
	}()

	for i := range maxChunks {
		tempFile, err := ExtractFileChunkToTemp(testFilePath, result.ChunkSize, i)
		if err != nil {
			t.Fatalf("提取分片%d到临时文件失败: %v", i, err)
		}

		tempFiles = append(tempFiles, tempFile)
		fileInfo, _ := os.Stat(tempFile)
		t.Logf("分片%d: %s, 大小: %.2f MB", i, tempFile, float64(fileInfo.Size())/1024/1024)
	}
}

func TestSanitizePathSegments(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		expected string
	}{
		{name: "正常多层级", path: "某演员/ABC-123", expected: "某演员/ABC-123"},
		{name: "首层级为空", path: "/ABC-123", expected: "ABC-123"},
		{name: "末层级为空", path: "某演员/", expected: "某演员"},
		{name: "层级只有空白", path: "某演员/   /ABC-123", expected: "某演员/ABC-123"},
		{name: "层级为当前目录", path: "./ABC-123", expected: "ABC-123"},
		{name: "层级为上级目录", path: "某演员/../ABC-123", expected: "某演员/ABC-123"},
		{name: "全部为上级目录", path: "../..", expected: ""},
		{name: "反斜杠上级目录", path: `..\..\outside`, expected: "outside"},
		{name: "反斜杠多层级", path: `某演员\ABC-123`, expected: "某演员/ABC-123"},
		{name: "混合分隔符穿越", path: `../某演员\..\ABC-123`, expected: "某演员/ABC-123"},
		{name: "绝对路径", path: "/etc/passwd", expected: "etc/passwd"},
		{name: "去掉首尾空白", path: "  某演员 / ABC-123  ", expected: "某演员/ABC-123"},
		{name: "全部为空", path: "/", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if result := SanitizePathSegments(tt.path); result != tt.expected {
				t.Errorf("清理 '%s' 失败\n期望: %s\n实际: %s", tt.path, tt.expected, result)
			}
		})
	}
}

func TestEnsureWithinDir(t *testing.T) {
	tests := []struct {
		name        string
		baseDir     string
		fullPath    string
		expectError bool
	}{
		{name: "子目录", baseDir: "/dest", fullPath: "/dest/影片 (2024)", expectError: false},
		{name: "多级子目录", baseDir: "/dest", fullPath: "/dest/华语电影/影片 (2024)", expectError: false},
		{name: "根目录本身", baseDir: "/dest", fullPath: "/dest", expectError: false},
		{name: "根目录末尾带分隔符", baseDir: "/dest/", fullPath: "/dest/影片", expectError: false},
		{name: "跨出根目录", baseDir: "/dest", fullPath: "/dest/../outside", expectError: true},
		{name: "完全不同的根目录", baseDir: "/dest", fullPath: "/outside/影片", expectError: true},
		{name: "同前缀的兄弟目录", baseDir: "/dest", fullPath: "/destination/影片", expectError: true},
		{name: "根目录为空时跳过校验", baseDir: "", fullPath: "/outside/影片", expectError: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := EnsureWithinDir(tt.baseDir, tt.fullPath)
			if tt.expectError && err == nil {
				t.Errorf("期望校验失败，实际通过：base=%s path=%s", tt.baseDir, tt.fullPath)
			}
			if !tt.expectError && err != nil {
				t.Errorf("期望校验通过，实际失败：base=%s path=%s，错误：%v", tt.baseDir, tt.fullPath, err)
			}
		})
	}
}

func TestCopyFileAndCopyDirStreaming(t *testing.T) {
	t.Run("CopyFile streams multi-buffer content, skips existing, and cleans up error", func(t *testing.T) {
		tmp := t.TempDir()
		src := filepath.Join(tmp, "media.bin")
		// 大于 64 KiB 以覆盖多轮 io.CopyBuffer。
		payload := bytes.Repeat([]byte("QMS-MEDIA-BLOCK-"), 9000)
		if err := os.WriteFile(src, payload, 0o644); err != nil {
			t.Fatal(err)
		}

		dst := filepath.Join(tmp, "nested", "dir", "media.bin")
		if err := CopyFile(src, dst); err != nil {
			t.Fatalf("CopyFile failed: %v", err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("copied content mismatch: err=%v len=%d", err, len(got))
		}

		// 目标已存在时跳过而不覆盖。
		if err := os.WriteFile(dst, []byte("keep-existing"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := CopyFile(src, dst); err != nil {
			t.Fatalf("CopyFile skip failed: %v", err)
		}
		got, _ = os.ReadFile(dst)
		if string(got) != "keep-existing" {
			t.Fatalf("existing dst was overwritten: %q", got)
		}

		// 源文件不存在时报错且不创建空目标目录。
		missingDst := filepath.Join(tmp, "should-not-create", "missing.bin")
		if err := CopyFile(filepath.Join(tmp, "nonexistent.bin"), missingDst); err == nil {
			t.Fatal("expected error for missing src")
		}
		if PathExists(filepath.Dir(missingDst)) {
			t.Fatal("destination directory should not be created when src fails to open")
		}
	})

	t.Run("CopyDir recursively copies nested files with streaming", func(t *testing.T) {
		tmp := t.TempDir()
		srcDir := filepath.Join(tmp, "src")
		subDir := filepath.Join(srcDir, "season1")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		data1 := bytes.Repeat([]byte("A"), 150000)
		data2 := []byte("episode nfo")
		if err := os.WriteFile(filepath.Join(srcDir, "root.bin"), data1, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "ep01.nfo"), data2, 0o644); err != nil {
			t.Fatal(err)
		}

		dstDir := filepath.Join(tmp, "dst")
		if err := CopyDir(srcDir, dstDir); err != nil {
			t.Fatalf("CopyDir failed: %v", err)
		}
		got1, err := os.ReadFile(filepath.Join(dstDir, "root.bin"))
		if err != nil || !bytes.Equal(got1, data1) {
			t.Fatalf("root.bin mismatch: err=%v len=%d", err, len(got1))
		}
		got2, err := os.ReadFile(filepath.Join(dstDir, "season1", "ep01.nfo"))
		if err != nil || !bytes.Equal(got2, data2) {
			t.Fatalf("ep01.nfo mismatch: err=%v got=%q", err, got2)
		}
	})
}

func TestCalculateFileChunkMD5StreamingDeterministic(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "chunks.bin")
	// 200 KiB 测试数据，配合 70 KiB 分片跨越 64 KiB 流式缓冲区，验证边界与全量 MD5。
	content := make([]byte, 200*1024+123)
	for i := range content {
		content[i] = byte((i*31 + 7) % 251)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}

	const chunkSize int64 = 70 * 1024
	res, err := CalculateFileChunkMD5(path, chunkSize)
	if err != nil {
		t.Fatalf("CalculateFileChunkMD5 failed: %v", err)
	}

	fullSum := md5.Sum(content)
	wantFileMD5 := hex.EncodeToString(fullSum[:])
	if res.FileMD5 != wantFileMD5 {
		t.Fatalf("FileMD5=%s, want %s", res.FileMD5, wantFileMD5)
	}
	if res.FileSize != int64(len(content)) || res.ChunkSize != chunkSize || res.ChunkCount != 3 {
		t.Fatalf("unexpected metadata: %+v", res)
	}

	for idx, gotChunk := range res.ChunkMD5s {
		start := int64(idx) * chunkSize
		end := min(start+chunkSize, int64(len(content)))
		sum := md5.Sum(content[start:end])
		wantChunk := hex.EncodeToString(sum[:])
		if gotChunk != wantChunk {
			t.Fatalf("chunk %d MD5=%s, want %s", idx, gotChunk, wantChunk)
		}
	}

	// 验证超过 MaxChunkCount 时自动扩大分片大小且保持 FileMD5 正确。
	resScaled, err := CalculateFileChunkMD5(path, 100)
	if err != nil {
		t.Fatalf("CalculateFileChunkMD5 scaled failed: %v", err)
	}
	if resScaled.FileMD5 != wantFileMD5 {
		t.Fatalf("scaled FileMD5=%s, want %s", resScaled.FileMD5, wantFileMD5)
	}
	if resScaled.ChunkCount > MaxChunkCount {
		t.Fatalf("ChunkCount=%d exceeded MaxChunkCount=%d", resScaled.ChunkCount, MaxChunkCount)
	}
}
