package helpers

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"qmediasync/internal/platform/testfs"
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

func TestReadLinesBackwardClampsNegativeStartPos(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	content := "line1\nline2\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, startPos := range []int64{-1, -2, -100} {
		lines, pos, err := ReadLines(path, startPos, 10, "backward")
		if err != nil {
			t.Fatalf("ReadLines(startPos=%d) error = %v", startPos, err)
		}
		if !slices.Equal(lines, []string{"line1", "line2"}) || pos != int64(len(content)) {
			t.Fatalf("ReadLines(startPos=%d) = (%v, %d), want ([line1 line2], %d)", startPos, lines, pos, len(content))
		}
	}
}

func TestCalculateFilePartialMD5Deterministic(t *testing.T) {
	tmp := t.TempDir()

	t.Run("小于等于256KB时返回全量MD5", func(t *testing.T) {
		data := []byte("small-payload-for-partial-md5")
		p := filepath.Join(tmp, "small.bin")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := CalculateFilePartialMD5(p)
		if err != nil {
			t.Fatalf("CalculateFilePartialMD5 失败：%v", err)
		}
		sum := md5.Sum(data)
		want := hex.EncodeToString(sum[:])
		if got != want {
			t.Fatalf("partial MD5 = %s，want %s", got, want)
		}
	})

	t.Run("大于256KB时仅哈希前256KB", func(t *testing.T) {
		data := make([]byte, PartialMD5Size+4096)
		for i := range data {
			data[i] = byte((i*17 + 3) % 251)
		}
		p := filepath.Join(tmp, "large.bin")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := CalculateFilePartialMD5(p)
		if err != nil {
			t.Fatalf("CalculateFilePartialMD5 失败：%v", err)
		}
		sum := md5.Sum(data[:PartialMD5Size])
		want := hex.EncodeToString(sum[:])
		if got != want {
			t.Fatalf("partial MD5 = %s，want %s", got, want)
		}
	})
}

func TestExtractFileChunkToTempDeterministic(t *testing.T) {
	tmp := t.TempDir()
	data := make([]byte, 150*1024+77)
	for i := range data {
		data[i] = byte((i*29 + 11) % 253)
	}
	src := filepath.Join(tmp, "source.bin")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	const chunkSize int64 = 64 * 1024

	for _, tc := range []struct {
		name  string
		index int
		start int64
		end   int64
	}{
		{name: "首分片", index: 0, start: 0, end: chunkSize},
		{name: "尾分片", index: 2, start: 2 * chunkSize, end: int64(len(data))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tempFile, err := ExtractFileChunkToTemp(src, chunkSize, tc.index)
			if err != nil {
				t.Fatalf("ExtractFileChunkToTemp 失败：%v", err)
			}
			t.Cleanup(func() { _ = os.Remove(tempFile) })
			got, err := os.ReadFile(tempFile)
			if err != nil {
				t.Fatalf("读取分片临时文件失败：%v", err)
			}
			if !bytes.Equal(got, data[tc.start:tc.end]) {
				t.Fatalf("分片 %d 内容不匹配：len=%d，want=%d", tc.index, len(got), tc.end-tc.start)
			}
		})
	}

	for _, invalidIdx := range []int{-1, 3, 999} {
		if _, err := ExtractFileChunkToTemp(src, chunkSize, invalidIdx); err == nil {
			t.Fatalf("非法分片序号 %d 应返回错误", invalidIdx)
		}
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

func TestOpenRegularFileInRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	validFile := filepath.Join(root, "sub", "app.log")
	if err := os.MkdirAll(filepath.Dir(validFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validFile, []byte("hello-log"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("valid_relative_and_absolute_paths", func(t *testing.T) {
		for _, target := range []string{"sub/app.log", validFile} {
			f, info, err := OpenRegularFileInRoot(root, target)
			if err != nil {
				t.Fatalf("OpenRegularFileInRoot(%q) err = %v", target, err)
			}
			data, rerr := io.ReadAll(f)
			_ = f.Close()
			if rerr != nil {
				t.Fatalf("ReadAll(%q) err = %v", target, rerr)
			}
			if string(data) != "hello-log" || info.Size() != int64(len("hello-log")) || !info.Mode().IsRegular() {
				t.Fatalf("unexpected file (%q, size=%d, mode=%v)", data, info.Size(), info.Mode())
			}
		}
	})

	t.Run("rejects_traversal_and_outside_paths", func(t *testing.T) {
		for _, target := range []string{
			"../secret.txt",
			"sub/../../secret.txt",
			`..\secret.txt`,
			outsideFile,
			"/etc/passwd",
			"",
			"sub/app.log\x00.txt",
		} {
			f, _, err := OpenRegularFileInRoot(root, target)
			if f != nil {
				_ = f.Close()
			}
			if !errors.Is(err, ErrPathOutsideRoot) {
				t.Fatalf("OpenRegularFileInRoot(%q) err = %v, want ErrPathOutsideRoot", target, err)
			}
		}
	})

	t.Run("rejects_root_dir_itself_and_subdirectories", func(t *testing.T) {
		for _, target := range []string{".", root} {
			f, _, err := OpenRegularFileInRoot(root, target)
			if f != nil {
				_ = f.Close()
			}
			if !errors.Is(err, ErrPathOutsideRoot) {
				t.Fatalf("OpenRegularFileInRoot(root=%q, target=%q) err = %v, want ErrPathOutsideRoot", root, target, err)
			}
		}

		f, _, err := OpenRegularFileInRoot(root, "sub")
		if f != nil {
			_ = f.Close()
		}
		if !errors.Is(err, ErrNotRegularFile) {
			t.Fatalf("OpenRegularFileInRoot(subdir) err = %v, want ErrNotRegularFile", err)
		}
	})

	t.Run("missing_file_returns_not_exist", func(t *testing.T) {
		f, _, err := OpenRegularFileInRoot(root, "sub/missing.log")
		if f != nil {
			_ = f.Close()
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing file err = %v, want os.ErrNotExist", err)
		}
	})

	t.Run("rejects_symlink_leaf", func(t *testing.T) {
		insideLink := filepath.Join(root, "inside-link.log")
		testfs.Symlink(t, validFile, insideLink)
		outsideLink := filepath.Join(root, "outside-link.log")
		testfs.Symlink(t, outsideFile, outsideLink)

		for _, target := range []string{"inside-link.log", "outside-link.log"} {
			f, _, err := OpenRegularFileInRoot(root, target)
			if f != nil {
				_ = f.Close()
			}
			if !errors.Is(err, ErrPathOutsideRoot) {
				t.Fatalf("symlink leaf %q err = %v, want ErrPathOutsideRoot", target, err)
			}
		}
	})

	t.Run("rejects_symlink_parent_dir", func(t *testing.T) {
		outsideDirLink := filepath.Join(root, "linked-outside")
		testfs.Symlink(t, outside, outsideDirLink)
		insideDirLink := filepath.Join(root, "linked-inside")
		testfs.Symlink(t, filepath.Join(root, "sub"), insideDirLink)

		for _, target := range []string{"linked-outside/secret.txt", "linked-inside/app.log"} {
			f, _, err := OpenRegularFileInRoot(root, target)
			if f != nil {
				_ = f.Close()
			}
			if !errors.Is(err, ErrPathOutsideRoot) {
				t.Fatalf("symlink parent %q err = %v, want ErrPathOutsideRoot", target, err)
			}
		}
	})
}

func TestMoveFileOverwritePreservesTargetOnMissingSourceAndSameFile(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "existing.nfo")
	if err := os.WriteFile(dst, []byte("original-content"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 源文件不存在时，overwrite=true 绝不可先删目标文件。
	if err := MoveFile(filepath.Join(dir, "missing.nfo"), dst, true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("源文件不存在应返回 ErrNotExist，got=%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "original-content" {
		t.Fatalf("源文件缺失时既有目标被误删或改写：content=%q err=%v", string(got), err)
	}

	// 2. src 与 dst 指向同一物理文件时，overwrite=true 不得自删。
	if err := MoveFile(dst, dst, true); err != nil {
		t.Fatalf("同路径 MoveFile 不应失败：%v", err)
	}
	got, err = os.ReadFile(dst)
	if err != nil || string(got) != "original-content" {
		t.Fatalf("同路径 MoveFile 破坏了原文件：content=%q err=%v", string(got), err)
	}

	// 3. 正常覆盖移动：替换目标内容并移除源文件。
	src := filepath.Join(dir, "fresh.nfo")
	if err := os.WriteFile(src, []byte("new-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MoveFile(src, dst, true); err != nil {
		t.Fatalf("覆盖移动失败：%v", err)
	}
	got, err = os.ReadFile(dst)
	if err != nil || string(got) != "new-content" {
		t.Fatalf("覆盖移动后目标内容不符：content=%q err=%v", string(got), err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("覆盖移动后源文件应已移除：err=%v", err)
	}
}

func TestMoveFileCrossDeviceCopiesContentPreservesPermAndProtectsTargetOnFailure(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(dst, []byte("old-nfo-content"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 源缺失时跨设备移动失败且保留既有目标与零临时残留。
	if err := moveFileCrossDevice(filepath.Join(dir, "missing.nfo"), dst, 0o644); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("源缺失应返回 ErrNotExist，got=%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "old-nfo-content" {
		t.Fatalf("跨设备失败不应破坏既有目标：content=%q err=%v", string(got), err)
	}

	// 2. 正常跨设备覆盖：完整复制源字节（绝非 0 字节）、替换目标、删除源并保留权限。
	src := filepath.Join(dir, "fresh.nfo")
	payload := strings.Repeat("tmdb-metadata-line\n", 2048)
	if err := os.WriteFile(src, []byte(payload), 0o640); err != nil {
		t.Fatal(err)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := moveFileCrossDevice(src, dst, srcInfo.Mode().Perm()); err != nil {
		t.Fatalf("moveFileCrossDevice 失败：%v", err)
	}
	got, err = os.ReadFile(dst)
	if err != nil || string(got) != payload {
		t.Fatalf("跨设备移动后目标内容长度=%d 期望=%d err=%v", len(got), len(payload), err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("跨设备移动成功后源文件应已移除：err=%v", err)
	}
	if runtime.GOOS != "windows" {
		dstInfo, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if dstInfo.Mode().Perm() != srcInfo.Mode().Perm() {
			t.Fatalf("跨设备移动未保留文件权限：got=%o want=%o", dstInfo.Mode().Perm(), srcInfo.Mode().Perm())
		}
	}
	if leftover, _ := filepath.Glob(filepath.Join(dir, ".qms-move-*.tmp")); len(leftover) != 0 {
		t.Fatalf("不应残留临时文件：%v", leftover)
	}
}
