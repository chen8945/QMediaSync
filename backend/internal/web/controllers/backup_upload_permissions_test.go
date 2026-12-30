package controllers

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/backup"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func TestUploadBackupRejectsSymlinkDirectory(t *testing.T) {
	previousDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = previousDir })
	if err := os.Mkdir(filepath.Join(helpers.ConfigDir, "backups"), 0755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	testfs.Symlink(t, outside, filepath.Join(helpers.ConfigDir, "backups", "temp"))
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, err := form.CreateFormFile("file", "backup.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("uploaded data")); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/upload", UploadAndRestore)
	request := httptest.NewRequest(http.MethodPost, "/upload", &body)
	request.Header.Set("Content-Type", form.FormDataContentType())
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var result httpapi.APIResponse[any]
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || result.Status != response.Code || result.ErrorCode != "BACKUP_UPLOAD_FAILED" || result.Instance == "" {
		t.Fatalf("unsafe upload directory accepted: %s", response.Body)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("upload wrote outside the managed directory: %v", err)
	}
}

func TestUploadBackupCreatesPrivateArchive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	setupControllerTestDB(t, &models.User{}, &models.ApiKey{}, &models.Migrator{})
	previousDir, previousTables, previousLogger := helpers.ConfigDir, models.AllTables, helpers.AppLogger
	previousStartRestore := startUploadedRestoreWithReceipt
	helpers.ConfigDir = t.TempDir()
	models.AllTables = []any{models.User{}, models.ApiKey{}, models.Migrator{}}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		startUploadedRestoreWithReceipt = previousStartRestore
		helpers.ConfigDir, models.AllTables, helpers.AppLogger = previousDir, previousTables, previousLogger
	})

	var uploaded string
	var uploadedMode os.FileMode
	var uploadedContent []byte
	var captureErr error
	startUploadedRestoreWithReceipt = func(tempPath string) (string, error) {
		uploaded = tempPath
		if info, err := os.Stat(tempPath); err != nil {
			captureErr = fmt.Errorf("stat uploaded archive: %w", err)
		} else {
			uploadedMode = info.Mode().Perm()
		}
		if captureErr == nil {
			data, err := os.ReadFile(tempPath)
			if err != nil {
				captureErr = fmt.Errorf("read uploaded archive: %w", err)
			} else {
				uploadedContent = data
			}
		}
		return previousStartRestore(tempPath)
	}

	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			_, statErr := os.Stat(uploaded)
			if !backup.IsRunning() && (uploaded == "" || os.IsNotExist(statErr)) {
				break
			}
			if time.Now().After(deadline) {
				t.Error("uploaded restore did not finish cleanup")
				break
			}
			time.Sleep(time.Millisecond)
		}
		if uploaded != "" {
			result := backup.GetRunningResult()
			if result.Status != models.BackupStatusFailed || result.RestartRequired {
				t.Errorf("test archive must finish preflight without maintenance: %+v", result)
			}
		}
	})
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for name, content := range map[string]string{
		"User.json":     "{\"id\":1,\"username\":\"backup-admin\",\"password\":\"hash\"}\n",
		"Migrator.json": fmt.Sprintf("{\"id\":1,\"version_code\":%d}\n", models.MaxVersionCode),
	} {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(entry, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, err := form.CreateFormFile("file", "backup.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(archive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/upload", func(c *gin.Context) { uploadAndRestore(c, int64(archive.Len())) })
	request := httptest.NewRequest(http.MethodPost, "/upload", &body)
	request.Header.Set("Content-Type", form.FormDataContentType())
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var result httpapi.APIResponse[map[string]string]
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusAccepted || result.Status != response.Code || result.Data["restore_receipt"] == "" {
		t.Fatalf("upload was not accepted: %s", response.Body)
	}
	if captureErr != nil {
		t.Fatal(captureErr)
	}
	expectedTempDir := filepath.Join(helpers.ConfigDir, "backups", "temp")
	if uploaded == "" || filepath.Dir(uploaded) != expectedTempDir || filepath.Ext(uploaded) != ".zip" {
		t.Fatalf("unexpected uploaded archive path: %q", uploaded)
	}
	if uploadedMode != 0600 {
		t.Fatalf("uploaded archive mode must be 0600: %v", uploadedMode)
	}
	if !bytes.Equal(uploadedContent, archive.Bytes()) {
		t.Fatalf("uploaded archive changed")
	}
	// 缺少 ApiKey 关联表的旧包在预检阶段失败，不会进入永久维护，并在清理阶段删除临时上传文件。
}
