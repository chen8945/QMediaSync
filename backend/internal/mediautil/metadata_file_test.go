package mediautil

import (
	"crypto/md5"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"qmediasync/internal/platform/testfs"
)

func TestMetadataSafeWrite(t *testing.T) {
	for _, mode := range []string{"replace", "empty", "length", "sha1", "md5", "read", "save", "changed", "create_exists", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "movie.nfo")
			if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
				t.Fatal(err)
			}
			oldTime := time.Unix(50, 0)
			if err := os.Chtimes(path, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
			baseline, err := MetadataFingerprint(path)
			if err != nil {
				t.Fatal(err)
			}
			content := "new"
			size := int64(3)
			want := "old"
			if mode == "empty" {
				content = ""
				size = 0
			}
			if mode == "length" {
				size = 4
			}
			if mode == "unknown" {
				size = -1
			}
			sha := fmt.Sprintf("%x", sha1.Sum([]byte(content)))
			md := fmt.Sprintf("%x", md5.Sum([]byte(content)))
			if mode == "sha1" {
				sha = "bad"
			}
			if mode == "md5" {
				md = "bad"
			}
			if mode == "create_exists" {
				baseline = ""
			}
			targetMtime := time.Unix(100, 456_000_000).UTC().UnixMilli()
			err = WriteMetadataFile(path, baseline, size, sha, md, targetMtime, func(w io.Writer) error {
				if _, err := io.WriteString(w, content); err != nil {
					return err
				}
				if mode == "read" {
					return io.ErrUnexpectedEOF
				}
				if mode == "changed" {
					want = "user"
					return os.WriteFile(path, []byte(want), 0644)
				}
				return nil
			}, func(string) error {
				if mode == "save" {
					return errors.New("save failed")
				}
				return nil
			})
			success := mode == "replace" || mode == "empty" || mode == "unknown"
			if success {
				want = content
			}
			if (err == nil) != success {
				t.Fatalf("error=%v success=%v", err, success)
			}
			got, _ := os.ReadFile(path)
			if string(got) != want {
				t.Fatalf("got %q want %q", got, want)
			}
			if success {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if gotMtime := info.ModTime().UTC().UnixMilli(); gotMtime != targetMtime {
					t.Fatalf("mtime=%d want %d", gotMtime, targetMtime)
				}
			} else if mode != "changed" {
				info, _ := os.Stat(path)
				if !info.ModTime().Equal(oldTime) {
					t.Fatal("old mtime changed")
				}
			}
			files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".qms-metadata-*"))
			if len(files) != 0 {
				t.Fatalf("temp files: %v", files)
			}
		})
	}
}

func TestMetadataConcurrentPublish(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprint(replace), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "movie.nfo")
			baseline := ""
			if replace {
				if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
					t.Fatal(err)
				}
				var err error
				baseline, err = MetadataFingerprint(path)
				if err != nil {
					t.Fatal(err)
				}
			}
			ready := make(chan struct{}, 2)
			publish := make(chan struct{})
			results := make(chan error, 2)
			aliasDir := filepath.Join(t.TempDir(), "alias")
			testfs.Symlink(t, filepath.Dir(path), aliasDir)
			for i, content := range []string{"one", "two"} {
				target := path
				if i == 1 {
					target = filepath.Join(aliasDir, filepath.Base(path))
				}
				go func() {
					results <- WriteMetadataFile(target, baseline, 3, "", "", 100_000, func(w io.Writer) error {
						_, err := io.WriteString(w, content)
						return err
					}, func(string) error { ready <- struct{}{}; <-publish; return nil })
				}()
			}
			<-ready
			<-ready
			close(publish)
			first, second := <-results, <-results
			if (first == nil) == (second == nil) {
				t.Fatalf("expected one publisher: %v, %v", first, second)
			}
			got, err := os.ReadFile(path)
			if err != nil || (string(got) != "one" && string(got) != "two") {
				t.Fatalf("content=%q err=%v", got, err)
			}
			files, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".qms-metadata-*"))
			if err != nil || len(files) != 0 {
				t.Fatalf("temporary files=%v err=%v", files, err)
			}
		})
	}
}

func TestMetadataRejectsSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	baseline, err := MetadataFingerprint(target)
	if err != nil {
		t.Fatal(err)
	}
	testfs.Symlink(t, target, link)
	if _, err := MetadataFingerprint(link); err == nil {
		t.Fatal("symlink fingerprint accepted")
	}
	err = WriteMetadataFile(link, baseline, 3, "", "", 100_000, func(w io.Writer) error { _, err := io.WriteString(w, "new"); return err }, nil)
	if err == nil {
		t.Fatal("symlink replacement accepted")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "old" {
		t.Fatalf("target=%q err=%v", got, err)
	}
}

func TestMetadataCopySymlinkSource(t *testing.T) {
	for _, mode := range []string{"copy", "retarget", "replace_file", "change_content", "change_time", "regular_to_link"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			source, link := filepath.Join(dir, "source.nfo"), filepath.Join(dir, "linked.nfo")
			target := filepath.Join(t.TempDir(), "target.nfo")
			for path, content := range map[string]string{source: "new", target: "old"} {
				if err := os.WriteFile(path, []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			mtime := time.Unix(100, 456_000_000)
			if err := os.Chtimes(source, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			testfs.Symlink(t, "source.nfo", link)
			baseline, err := MetadataFingerprint(target)
			if err != nil {
				t.Fatal(err)
			}
			copySource := link
			if mode == "regular_to_link" {
				copySource = source
			}
			err = CopyMetadataFile(copySource, target, baseline, 3, mtime.UTC().UnixMilli(), func(string) error {
				switch mode {
				case "regular_to_link":
					moved := filepath.Join(dir, "moved.nfo")
					if err := os.Rename(source, moved); err != nil {
						return err
					}
					return os.Symlink(moved, source)
				case "retarget", "replace_file":
					replacement := filepath.Join(dir, "replacement.nfo")
					if err := os.WriteFile(replacement, []byte("new"), 0644); err != nil {
						return err
					}
					if err := os.Chtimes(replacement, mtime, mtime); err != nil {
						return err
					}
					if mode == "replace_file" {
						return os.Rename(replacement, source)
					}
					if err := os.Remove(link); err != nil {
						return err
					}
					return os.Symlink(replacement, link)
				case "change_content":
					if err := os.WriteFile(source, []byte("bad"), 0644); err != nil {
						return err
					}
					return os.Chtimes(source, mtime, mtime)
				case "change_time":
					return os.Chtimes(source, mtime.Add(time.Second), mtime.Add(time.Second))
				}
				return nil
			})
			success := mode == "copy"
			if (err == nil) != success {
				t.Fatalf("复制结果：%v，期望成功=%v", err, success)
			}
			want := "old"
			if success {
				want = "new"
			}
			got, err := os.ReadFile(target)
			if err != nil || string(got) != want {
				t.Fatalf("目标内容=%q，错误=%v", got, err)
			}
			if success {
				info, err := os.Stat(target)
				if err != nil {
					t.Fatal(err)
				}
				if gotMtime := info.ModTime().UTC().UnixMilli(); gotMtime != mtime.UTC().UnixMilli() {
					t.Fatalf("目标 mtime=%d，期望 %d", gotMtime, mtime.UTC().UnixMilli())
				}
			}
		})
	}
}

func TestMetadataPublishDifferentTargetsDoNotBlock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockMetadataPublish(filepath.Join(dir, "busy.nfo"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	done := make(chan error, 1)
	go func() {
		done <- WriteMetadataFile(filepath.Join(dir, "other.nfo"), "", 3, "", "", 100_000, func(w io.Writer) error {
			_, err := io.WriteString(w, "new")
			return err
		}, nil)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("independent target blocked by another publisher")
	}
}

func TestWriteMetadataFileRejectsOversizeBeforeExhaustingStream(t *testing.T) {
	target := filepath.Join(t.TempDir(), "subtitle.srt")
	writes := 0
	err := WriteMetadataFile(target, "", 4, "", "", 0, func(w io.Writer) error {
		for range 10 {
			writes++
			if _, werr := w.Write([]byte("abcd")); werr != nil {
				return werr
			}
		}
		return nil
	}, nil)
	if err == nil {
		t.Fatal("期望超限写入报错")
	}
	if writes != 2 {
		t.Fatalf("超限时应在第二次写入立即中止，实际写入次数=%d", writes)
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("超限失败不应发布目标文件，stat err=%v", statErr)
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".qms-metadata-*"))
	if len(files) != 0 {
		t.Fatalf("超限失败后不应遗留临时文件：%v", files)
	}
}
