package helpers

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qmediasync/internal/platform/testfs"
)

func TestZipDirCompressesAndRestoresFiles(t *testing.T) {
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "nested"), 0750); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"nested/items.json": strings.Repeat("{\"name\":\"媒体条目\",\"type\":\"Movie\"}\n", 100),
		"empty.json":        "",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0640); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(t.TempDir(), "backup.zip")
	if err := ZipDir(src, dst); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	if len(archive.File) != 3 {
		t.Fatalf("entries=%d, want 3", len(archive.File))
	}
	for _, entry := range archive.File {
		wantMethod := uint16(zip.Deflate)
		if entry.FileInfo().IsDir() {
			wantMethod = zip.Store
		}
		if entry.Method != wantMethod {
			t.Fatalf("%s method=%d, want %d", entry.Name, entry.Method, wantMethod)
		}
		if entry.UncompressedSize64 > 0 && entry.CompressedSize64 >= entry.UncompressedSize64 {
			t.Fatalf("JSON Lines 未压缩：%s", entry.Name)
		}
	}
	restored := t.TempDir()
	if err := ExtractZip(dst, restored); err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(restored, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s restored content differs, error=%v", name, err)
		}
	}
}

func TestZipDirPreservesExistingDestination(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "backup.zip")
	if err := os.WriteFile(dst, []byte("existing backup"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ZipDir(t.TempDir(), dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination must be rejected: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "existing backup" {
		t.Fatalf("existing archive changed: %v", err)
	}
}

type testTarEntry struct {
	name     string
	typeflag byte
	linkname string
	body     string
}

func writeTestTarGz(t *testing.T, entries ...testTarEntry) string {
	t.Helper()

	archivePath := filepath.Join(t.TempDir(), "archive.tar.gz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("创建测试归档失败: %v", err)
	}
	defer file.Close()

	gzipWriter := gzip.NewWriter(file)
	defer gzipWriter.Close()

	tarWriter := tar.NewWriter(gzipWriter)
	defer tarWriter.Close()

	for _, entry := range entries {
		mode := int64(0644)
		if entry.typeflag == tar.TypeDir {
			mode = 0755
		}
		header := &tar.Header{
			Name:     entry.name,
			Typeflag: entry.typeflag,
			Mode:     mode,
			Linkname: entry.linkname,
			Size:     int64(len(entry.body)),
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatalf("写入 tar header 失败: %v", err)
		}
		if entry.body != "" {
			if _, err := tarWriter.Write([]byte(entry.body)); err != nil {
				t.Fatalf("写入 tar 内容失败: %v", err)
			}
		}
	}

	return archivePath
}

func TestExtractTarGzExtractsRegularFiles(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "dst")
	archivePath := writeTestTarGz(t,
		testTarEntry{name: "qms", typeflag: tar.TypeDir},
		testTarEntry{name: "qms/QMediaSync", typeflag: tar.TypeReg, body: "binary"},
	)

	if err := ExtractTarGz(archivePath, dst); err != nil {
		t.Fatalf("解压普通文件失败: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dst, "qms", "QMediaSync"))
	if err != nil {
		t.Fatalf("读取解压文件失败: %v", err)
	}
	if string(content) != "binary" {
		t.Fatalf("解压文件内容 = %q，期望 binary", string(content))
	}
}

func TestExtractTarGzRejectsPathTraversal(t *testing.T) {
	testCases := []struct {
		name      string
		entryName string
	}{
		{name: "上级目录", entryName: "../evil.txt"},
		{name: "绝对路径", entryName: "/tmp/qms-evil.txt"},
		{name: "反斜杠上级目录", entryName: `..\evil.txt`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			dst := filepath.Join(tempDir, "dst")
			outside := filepath.Join(tempDir, "evil.txt")
			archivePath := writeTestTarGz(t, testTarEntry{
				name:     tc.entryName,
				typeflag: tar.TypeReg,
				body:     "evil",
			})

			err := ExtractTarGz(archivePath, dst)
			if err == nil || !strings.Contains(err.Error(), "不安全") {
				t.Fatalf("期望拒绝不安全路径，实际错误: %v", err)
			}
			if _, statErr := os.Stat(outside); !os.IsNotExist(statErr) {
				t.Fatalf("不应在目标目录外写入文件，stat error: %v", statErr)
			}
		})
	}
}

func TestExtractTarGzRejectsEscapingSymlink(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "dst")
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatalf("创建解压目录失败: %v", err)
	}
	archivePath := writeTestTarGz(t, testTarEntry{
		name:     "link",
		typeflag: tar.TypeSymlink,
		linkname: "../../outside",
	})

	err := ExtractTarGz(archivePath, dst)
	if err == nil || !strings.Contains(err.Error(), "不安全") {
		t.Fatalf("期望拒绝不安全符号链接，实际错误: %v", err)
	}
}

func TestExtractTarGzRejectsWriteThroughExistingSymlink(t *testing.T) {
	tempDir := t.TempDir()
	dst := filepath.Join(tempDir, "dst")
	outside := filepath.Join(tempDir, "outside")
	if err := os.MkdirAll(outside, 0755); err != nil {
		t.Fatalf("创建目标目录外测试目录失败: %v", err)
	}
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatalf("创建解压目录失败: %v", err)
	}
	testfs.Symlink(t, outside, filepath.Join(dst, "link"))

	archivePath := writeTestTarGz(t, testTarEntry{
		name:     "link/evil.txt",
		typeflag: tar.TypeReg,
		body:     "evil",
	})

	err := ExtractTarGz(archivePath, dst)
	if err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("期望拒绝经过符号链接组件写入，实际错误: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(outside, "evil.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("不应通过符号链接写入目标目录外，stat error: %v", statErr)
	}
}

func writeTestZip(t *testing.T, entries ...struct {
	name string
	mode os.FileMode
	body string
}) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "archive.zip")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("创建测试 zip 失败: %v", err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	for _, entry := range entries {
		h := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		if entry.mode != 0 {
			h.SetMode(entry.mode)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("写入 zip header 失败: %v", err)
		}
		if entry.body != "" {
			if _, err := w.Write([]byte(entry.body)); err != nil {
				t.Fatalf("写入 zip 内容失败: %v", err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 zip writer 失败: %v", err)
	}
	return archivePath
}

func TestExtractTarGzRejectsAllSymlinksAndHardLinks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		typeflag byte
	}{
		{name: "目录内符号链接", typeflag: tar.TypeSymlink},
		{name: "硬链接", typeflag: tar.TypeLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "dst")
			archivePath := writeTestTarGz(t,
				testTarEntry{name: "target.txt", typeflag: tar.TypeReg, body: "ok"},
				testTarEntry{name: "link", typeflag: tc.typeflag, linkname: "target.txt"},
			)
			err := ExtractTarGz(archivePath, dst)
			if err == nil || !strings.Contains(err.Error(), "不允许") || !strings.Contains(err.Error(), "符号链接") {
				t.Fatalf("期望拒绝 %s，实际错误: %v", tc.name, err)
			}
		})
	}
}

func TestExtractZipRejectsSymlinks(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "dst")
	archivePath := writeTestZip(t, struct {
		name string
		mode os.FileMode
		body string
	}{
		name: "evil-link",
		mode: os.ModeSymlink | 0o777,
		body: "../../outside",
	})
	err := ExtractZip(archivePath, dst)
	if err == nil || !strings.Contains(err.Error(), "不允许") || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("期望拒绝 zip 符号链接，实际错误: %v", err)
	}
}

func TestExtractArchiveEnforcesFileCountAndTotalSizeLimits(t *testing.T) {
	t.Run("TarGz大小限制", func(t *testing.T) {
		oldLimit := maxArchiveExtractBytes
		maxArchiveExtractBytes = 10
		t.Cleanup(func() { maxArchiveExtractBytes = oldLimit })

		dst := filepath.Join(t.TempDir(), "dst")
		archivePath := writeTestTarGz(t, testTarEntry{
			name:     "big.txt",
			typeflag: tar.TypeReg,
			body:     strings.Repeat("a", 11),
		})
		if err := ExtractTarGz(archivePath, dst); err == nil || !strings.Contains(err.Error(), "超出限制") {
			t.Fatalf("期望拒绝超限 tar.gz，实际错误: %v", err)
		}
	})

	t.Run("TarGz数量限制", func(t *testing.T) {
		oldCount := maxArchiveExtractFiles
		maxArchiveExtractFiles = 2
		t.Cleanup(func() { maxArchiveExtractFiles = oldCount })

		dst := filepath.Join(t.TempDir(), "dst")
		archivePath := writeTestTarGz(t,
			testTarEntry{name: "a.txt", typeflag: tar.TypeReg, body: "a"},
			testTarEntry{name: "b.txt", typeflag: tar.TypeReg, body: "b"},
			testTarEntry{name: "c.txt", typeflag: tar.TypeReg, body: "c"},
		)
		if err := ExtractTarGz(archivePath, dst); err == nil || !strings.Contains(err.Error(), "超出限制") {
			t.Fatalf("期望拒绝超文件数 tar.gz，实际错误: %v", err)
		}
	})

	t.Run("Zip大小限制", func(t *testing.T) {
		oldLimit := maxArchiveExtractBytes
		maxArchiveExtractBytes = 10
		t.Cleanup(func() { maxArchiveExtractBytes = oldLimit })

		dst := filepath.Join(t.TempDir(), "dst")
		archivePath := writeTestZip(t, struct {
			name string
			mode os.FileMode
			body string
		}{name: "big.txt", mode: 0o644, body: strings.Repeat("b", 11)})
		if err := ExtractZip(archivePath, dst); err == nil || !strings.Contains(err.Error(), "超出限制") {
			t.Fatalf("期望拒绝超限 zip，实际错误: %v", err)
		}
	})

	t.Run("Zip数量限制", func(t *testing.T) {
		oldCount := maxArchiveExtractFiles
		maxArchiveExtractFiles = 2
		t.Cleanup(func() { maxArchiveExtractFiles = oldCount })

		dst := filepath.Join(t.TempDir(), "dst")
		var entries []struct {
			name string
			mode os.FileMode
			body string
		}
		for i := range 3 {
			entries = append(entries, struct {
				name string
				mode os.FileMode
				body string
			}{name: fmt.Sprintf("f%d.txt", i), mode: 0o644, body: "x"})
		}
		archivePath := writeTestZip(t, entries...)
		if err := ExtractZip(archivePath, dst); err == nil || !strings.Contains(err.Error(), "超出限制") {
			t.Fatalf("期望拒绝超文件数 zip，实际错误: %v", err)
		}
	})
}

func TestSafeArchiveModeStripsDangerousBits(t *testing.T) {
	if got := safeArchiveMode(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0o777, false); got != 0o755 {
		t.Fatalf("file safeArchiveMode = %o, want 0755", got)
	}
	if got := safeArchiveMode(os.ModeSetgid|0o777, true); got != 0o755 {
		t.Fatalf("dir safeArchiveMode = %o, want 0755", got)
	}
	if got := safeArchiveMode(0, false); got != 0o644 {
		t.Fatalf("zero file safeArchiveMode = %o, want 0644", got)
	}
	if got := safeArchiveMode(0, true); got != 0o755 {
		t.Fatalf("zero dir safeArchiveMode = %o, want 0755", got)
	}
}
