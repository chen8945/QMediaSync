package app

import (
	"os"
	"path/filepath"
	"testing"

	"qmediasync/internal/updater"
)

func TestRunUpdateProcessRejectsMissingArgs(t *testing.T) {
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })

	os.Args = []string{"QMediaSync", "-update"}
	if err := runUpdateProcess(); err == nil {
		t.Fatal("参数不足时 runUpdateProcess 应当返回错误")
	}
}

func TestUpdateProcessUsesUpdaterInstallReleaseFiles(t *testing.T) {
	root, src := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "QMediaSync.exe"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "web_statics"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "QMediaSync.exe"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "web_statics"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := updater.InstallReleaseFiles(src, root, "QMediaSync.exe"); err != nil {
		t.Fatalf("updater.InstallReleaseFiles 失败：%v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "QMediaSync.exe"))
	if err != nil || string(got) != "new" {
		t.Fatalf("QMediaSync.exe = %q, err=%v", got, err)
	}
}
