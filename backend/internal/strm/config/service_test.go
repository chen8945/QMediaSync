package syncconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
	syncscope "qmediasync/internal/syncscope"
)

func TestSaveSyncPathPreservesLiteralRootAcrossReloadAndSettingsChanges(t *testing.T) {
	handle := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := handle.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	parts := []cloudtypes.PathSegment{{FileId: "0"}, {FileId: "ancestor", Name: "Top/Folder"}, {FileId: "root", Name: "Movies\\2026"}}
	command := SaveSyncPathCommand{SyncPath: SyncPathInput{
		SourceType: models.SourceType115, AccountID: account.ID, BaseCid: "root",
		LocalPath: t.TempDir(), RemotePath: models.Raw115RootPath(parts), RootPathParts: parts,
	}}
	var created string
	service := NewService(ServiceOptions{DB: handle, CreateLocalDirectory: func(path string) error { created = path; return nil }})
	result, err := service.Save(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(command.SyncPath.LocalPath, "Top／Folder", "Movies＼2026")
	if filepath.Clean(created) != want || result.SyncPath.RootPathsStr == "" {
		t.Fatalf("未按原始组件创建根：created=%q root=%+v", created, result.SyncPath)
	}
	command.ID, command.SyncPath.RootPathParts = result.SyncPath.ID, nil
	command.SyncPath.EnableCron = true
	if _, err := service.Save(t.Context(), command); err != nil {
		t.Fatal(err)
	}
	var loaded models.SyncPath
	if err := handle.First(&loaded, command.ID).Error; err != nil || !loaded.EnableCron || filepath.Clean(loaded.GetFullLocalPath()) != want {
		t.Fatalf("旧客户端仅修改设置丢失真实根：root=%+v err=%v", loaded, err)
	}
	command.SyncPath.BaseCid, command.SyncPath.RemotePath = "other", "Other"
	if _, err := service.Save(t.Context(), command); err != nil {
		t.Fatal(err)
	}
	if err := handle.First(&loaded, command.ID).Error; err != nil || loaded.RootPathsStr != "" || len(loaded.RootPathParts) != 0 {
		t.Fatalf("更换根后残留旧组件：root=%+v err=%v", loaded, err)
	}
}

func TestSaveSyncPathUpdateRollsBackWhenRuleValidationFails(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	syncPath := &models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, BaseCid: "old-root", LocalPath: "/old/local", RemotePath: "old/remote"}
	if err := testDB.Create(syncPath).Error; err != nil {
		t.Fatalf("创建旧同步目录失败: %v", err)
	}
	service := NewService(ServiceOptions{DB: testDB})

	_, err := service.Save(context.Background(), SaveSyncPathCommand{
		ID: syncPath.ID,
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "new-root",
			LocalPath:  "/new/local",
			RemotePath: "/new/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{Enabled: true, Rules: []DirectoryUploadRuleInput{{
			ClientID:       "invalid-update-rule",
			Enabled:        true,
			MonitorPath:    t.TempDir(),
			RemoteRootPath: "/outside",
			RemoteRootID:   "outside",
		}}},
	})
	if err == nil {
		t.Fatal("更新规则校验失败时应回滚")
	}
	var reloaded models.SyncPath
	if err := testDB.First(&reloaded, syncPath.ID).Error; err != nil {
		t.Fatalf("读取回滚后的同步目录失败: %v", err)
	}
	if reloaded.BaseCid != "old-root" || reloaded.LocalPath != "/old/local" || reloaded.RemotePath != "old/remote" {
		t.Fatalf("回滚后同步目录 = %+v，期望保持旧配置", reloaded)
	}
}

func TestSaveSyncPathValidatesRulesAgainstUpdatedSyncPathState(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	syncPath := &models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, BaseCid: "root", LocalPath: "/old/local", RemotePath: "old/remote"}
	if err := testDB.Create(syncPath).Error; err != nil {
		t.Fatalf("创建旧同步目录失败: %v", err)
	}
	service := NewService(ServiceOptions{DB: testDB})

	result, err := service.Save(context.Background(), SaveSyncPathCommand{
		ID: syncPath.ID,
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "root",
			LocalPath:  "/new/local",
			RemotePath: "/new/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{Enabled: true, Rules: []DirectoryUploadRuleInput{{
			ClientID:       "new-state-rule",
			Enabled:        true,
			MonitorPath:    t.TempDir(),
			RemoteRootPath: "/new/remote/uploads",
			RemoteRootID:   "uploads",
		}}},
	})
	if err != nil {
		t.Fatalf("规则应按事务内新 SyncPath 状态校验: %v", err)
	}
	if strings.TrimPrefix(result.SyncPath.RemotePath, "/") != "new/remote" || len(result.DirectoryUpload.Rules) != 1 {
		t.Fatalf("保存结果 = %+v，期望使用更新后的远端路径", result)
	}
}

func TestSaveSyncPathUpdateRejectsSourceTypeOrAccountChange(t *testing.T) {
	tests := []struct {
		name        string
		sourceType  models.SourceType
		accountID   func(oldAccountID, newAccountID uint) uint
		wantField   string
		wantMessage string
	}{
		{
			name:        "拒绝修改同步来源",
			sourceType:  models.SourceTypeLocal,
			accountID:   func(oldAccountID, _ uint) uint { return oldAccountID },
			wantField:   "source_type",
			wantMessage: "同步来源不能修改",
		},
		{
			name:        "拒绝修改账号",
			sourceType:  models.SourceType115,
			accountID:   func(_, newAccountID uint) uint { return newAccountID },
			wantField:   "account_id",
			wantMessage: "同步账号不能修改",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testDB := setupSyncConfigServiceTest(t)
			oldAccount := &models.Account{SourceType: models.SourceType115, Name: "old-115"}
			newAccount := &models.Account{SourceType: models.SourceType115, Name: "new-115"}
			if err := testDB.Create(oldAccount).Error; err != nil {
				t.Fatalf("创建旧账号失败: %v", err)
			}
			if err := testDB.Create(newAccount).Error; err != nil {
				t.Fatalf("创建新账号失败: %v", err)
			}
			syncPath := &models.SyncPath{
				SourceType: models.SourceType115,
				AccountId:  oldAccount.ID,
				BaseCid:    "root",
				LocalPath:  "/old/local",
				RemotePath: "remote",
			}
			if err := testDB.Create(syncPath).Error; err != nil {
				t.Fatalf("创建同步目录失败: %v", err)
			}
			service := NewService(ServiceOptions{DB: testDB})

			_, err := service.Save(context.Background(), SaveSyncPathCommand{
				ID: syncPath.ID,
				SyncPath: SyncPathInput{
					SourceType: tt.sourceType,
					AccountID:  tt.accountID(oldAccount.ID, newAccount.ID),
					BaseCid:    "root",
					LocalPath:  "/new/local",
					RemotePath: "/new/remote",
				},
				DirectoryUpload: &DirectoryUploadInput{Enabled: false, Rules: []DirectoryUploadRuleInput{}},
			})
			saveErr, ok := errors.AsType[*SaveError](err)
			if !ok {
				t.Fatalf("错误类型 = %T，期望 SaveError", err)
			}
			if saveErr.Code != ErrorCodeInvalidRequest || len(saveErr.FieldErrors) != 1 ||
				saveErr.FieldErrors[0].Field != tt.wantField ||
				!strings.Contains(saveErr.Message, tt.wantMessage) {
				t.Fatalf("错误 = %+v，期望字段 %s 且消息包含 %q", saveErr, tt.wantField, tt.wantMessage)
			}

			var reloaded models.SyncPath
			if err := testDB.First(&reloaded, syncPath.ID).Error; err != nil {
				t.Fatalf("读取同步目录失败: %v", err)
			}
			if reloaded.SourceType != models.SourceType115 || reloaded.AccountId != oldAccount.ID ||
				reloaded.LocalPath != "/old/local" || reloaded.RemotePath != "remote" {
				t.Fatalf("拒绝修改后同步目录 = %+v，期望保持旧来源、账号和路径", reloaded)
			}
		})
	}
}

func TestSaveSyncPathReturnsClientIDsForConflictingRules(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	root := t.TempDir()
	monitorPath := filepath.Join(root, "monitor")
	service := NewService(ServiceOptions{DB: testDB})

	_, err := service.Save(context.Background(), SaveSyncPathCommand{
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "root",
			LocalPath:  filepath.Join(root, "strm"),
			RemotePath: "/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{Enabled: true, Rules: []DirectoryUploadRuleInput{
			{ClientID: "rule-a", Enabled: true, MonitorPath: monitorPath, RemoteRootPath: "/remote/uploads", RemoteRootID: "uploads"},
			{ClientID: "rule-b", Enabled: true, MonitorPath: monitorPath, RemoteRootPath: "/remote/uploads", RemoteRootID: "uploads"},
		}},
	})
	saveErr, ok := errors.AsType[*SaveError](err)
	if !ok {
		t.Fatalf("保存错误 = %v，期望 SaveError", err)
	}
	if saveErr.Code != ErrorCodeRuleConflict {
		t.Fatalf("错误码 = %s，期望 %s", saveErr.Code, ErrorCodeRuleConflict)
	}
	clientIDs := make(map[string]bool, len(saveErr.FieldErrors))
	for _, fieldErr := range saveErr.FieldErrors {
		clientIDs[fieldErr.ClientID] = true
	}
	if !clientIDs["rule-a"] || !clientIDs["rule-b"] {
		t.Fatalf("冲突字段错误 = %+v，期望包含 rule-a 和 rule-b", saveErr.FieldErrors)
	}
}

func TestSaveSyncPathCommitFailureRollsBackAndSkipsDirectoryCreation(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	commitErr := errors.New("commit failed")
	hookCalls := 0
	service := NewService(ServiceOptions{
		DB: testDB,
		RunTransaction: func(ctx context.Context, handle *gorm.DB, fn func(*gorm.DB) error) error {
			return handle.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if err := fn(tx); err != nil {
					return err
				}
				return commitErr
			})
		},
		CreateLocalDirectory: func(string) error { hookCalls++; return nil },
	})

	_, err := service.Save(context.Background(), SaveSyncPathCommand{
		IdempotencyKey:  "commit-failure",
		SyncPath:        SyncPathInput{SourceType: models.SourceType115, AccountID: account.ID, BaseCid: "root", LocalPath: t.TempDir(), RemotePath: "/remote"},
		DirectoryUpload: &DirectoryUploadInput{},
	})
	if !errors.Is(err, commitErr) {
		t.Fatalf("保存错误 = %v，期望 commit failed", err)
	}
	if hookCalls != 0 {
		t.Fatal("commit 失败后不应创建本地目录")
	}
	var total int64
	if err := testDB.Model(&models.SyncPath{}).Count(&total).Error; err != nil {
		t.Fatalf("统计同步目录失败: %v", err)
	}
	if total != 0 {
		t.Fatalf("commit 失败后同步目录数量 = %d，期望 0", total)
	}
}

func TestSaveSyncPathPreservesConfigWhenDirectoryCreationFails(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	service := NewService(ServiceOptions{
		DB:                   testDB,
		CreateLocalDirectory: func(string) error { return errors.New("mkdir failed") },
	})

	result, err := service.Save(context.Background(), SaveSyncPathCommand{
		IdempotencyKey:  "warning-create",
		SyncPath:        SyncPathInput{SourceType: models.SourceType115, AccountID: account.ID, BaseCid: "root", LocalPath: t.TempDir(), RemotePath: "/remote"},
		DirectoryUpload: &DirectoryUploadInput{},
	})
	if err != nil {
		t.Fatalf("数据库保存应成功: %v", err)
	}
	if len(result.Warnings) != 1 {
		t.Fatalf("创建目录失败应保留警告：%v", result.Warnings)
	}
	var saved models.SyncPath
	if err := testDB.First(&saved, result.SyncPath.ID).Error; err != nil {
		t.Fatalf("创建目录失败不应撤销已保存配置：%v", err)
	}
}

func setupSyncConfigServiceTest(t *testing.T) *gorm.DB {
	t.Helper()
	prevDB, prevLogger := db.Db, helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取底层数据库连接失败: %v", err)
	}
	db.Db = testDB
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = prevDB
		helpers.AppLogger = prevLogger
	})
	if err := testDB.AutoMigrate(
		&models.Account{},
		&models.SyncPath{},
		&models.SyncFile{},
		&models.DirectoryUploadRule{},
		&models.DirectoryUploadProcessedFile{},
		&models.DbUploadTask{},
		&models.SyncPathIdempotencyRecord{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	return testDB
}

func TestSaveSyncPathRollsBackCreateWhenDirectoryRuleValidationFails(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	hookCalls := 0
	service := NewService(ServiceOptions{
		DB: testDB,
		CreateLocalDirectory: func(string) error {
			hookCalls++
			return nil
		},
	})

	_, err := service.Save(context.Background(), SaveSyncPathCommand{
		IdempotencyKey: "create-invalid-rule",
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "root",
			LocalPath:  filepath.Join(t.TempDir(), "strm"),
			RemotePath: "/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{
			Enabled: true,
			Rules: []DirectoryUploadRuleInput{{
				ClientID:       "rule-invalid",
				Enabled:        true,
				MonitorPath:    t.TempDir(),
				RemoteRootPath: "/outside",
				RemoteRootID:   "outside",
			}},
		},
	})
	if err == nil {
		t.Fatal("规则校验失败时保存应失败")
	}
	var total int64
	if err := testDB.Model(&models.SyncPath{}).Count(&total).Error; err != nil {
		t.Fatalf("统计同步目录失败: %v", err)
	}
	if total != 0 {
		t.Fatalf("事务回滚后同步目录数量 = %d，期望 0", total)
	}
	if hookCalls != 0 {
		t.Fatalf("事务失败时 commit 后副作用调用次数 = %d，期望 0", hookCalls)
	}
}

func TestSaveSyncPathCreatesAggregateAndLocalDirectoryAfterCommit(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	var created string
	service := NewService(ServiceOptions{
		DB: testDB,
		CreateLocalDirectory: func(path string) error {
			created = path
			var saved models.SyncPath
			return testDB.Where("remote_root_id = ?", "root").First(&saved).Error
		},
	})

	result, err := service.Save(context.Background(), SaveSyncPathCommand{
		IdempotencyKey: "create-success",
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "root",
			LocalPath:  filepath.Join(t.TempDir(), "strm"),
			RemotePath: "/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{
			Enabled: true,
			Rules: []DirectoryUploadRuleInput{{
				ClientID:       "rule-1",
				Enabled:        true,
				MonitorPath:    t.TempDir(),
				RemoteRootPath: "/remote/uploads",
				RemoteRootID:   "uploads",
				Recursive:      true,
			}},
		},
	})
	if err != nil {
		t.Fatalf("保存同步目录聚合失败: %v", err)
	}
	if result.SyncPath.ID == 0 || len(result.DirectoryUpload.Rules) != 1 {
		t.Fatalf("保存结果 = %+v，期望包含 SyncPath 和 1 条规则", result)
	}
	if result.DirectoryUpload.Rules[0].SyncPathIDValue() != result.SyncPath.ID {
		t.Fatalf("规则 sync_path_id = %d，期望 %d", result.DirectoryUpload.Rules[0].SyncPathIDValue(), result.SyncPath.ID)
	}
	if created != result.SyncPath.GetFullLocalPath() || len(result.Warnings) != 0 {
		t.Fatalf("未在提交后创建本地目录：created=%q warnings=%v", created, result.Warnings)
	}
}

func TestSaveSyncPathReturnsExistingAggregateForSameIdempotencyKey(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	service := NewService(ServiceOptions{DB: testDB})
	command := SaveSyncPathCommand{
		IdempotencyKey: "same-create-key",
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "root",
			LocalPath:  filepath.Join(t.TempDir(), "strm"),
			RemotePath: "/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{Enabled: false, Rules: []DirectoryUploadRuleInput{}},
	}
	first, err := service.Save(context.Background(), command)
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}
	second, err := service.Save(context.Background(), command)
	if err != nil {
		t.Fatalf("相同幂等键重试失败: %v", err)
	}
	if first.SyncPath.ID != second.SyncPath.ID {
		t.Fatalf("幂等重试 SyncPath ID = %d，期望 %d", second.SyncPath.ID, first.SyncPath.ID)
	}
	var total int64
	if err := testDB.Model(&models.SyncPath{}).Count(&total).Error; err != nil {
		t.Fatalf("统计同步目录失败: %v", err)
	}
	if total != 1 {
		t.Fatalf("相同幂等键创建数量 = %d，期望 1", total)
	}
}

func TestSaveSyncPathStoresHashedIdempotencyKey(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	service := NewService(ServiceOptions{DB: testDB})
	idempotencyKey := strings.Repeat("long-key-", 40)
	sum := sha256.Sum256([]byte(idempotencyKey))
	wantHash := hex.EncodeToString(sum[:])
	command := SaveSyncPathCommand{
		IdempotencyKey: idempotencyKey,
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "root",
			LocalPath:  filepath.Join(t.TempDir(), "strm"),
			RemotePath: "/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{Enabled: false, Rules: []DirectoryUploadRuleInput{}},
	}
	first, err := service.Save(context.Background(), command)
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}

	var record models.SyncPathIdempotencyRecord
	if err := testDB.First(&record).Error; err != nil {
		t.Fatalf("读取幂等记录失败: %v", err)
	}
	if record.KeyHash != wantHash || len(record.KeyHash) != 64 {
		t.Fatalf("幂等 key_hash = %q，期望 SHA-256 摘要 %q", record.KeyHash, wantHash)
	}

	second, err := service.Save(context.Background(), command)
	if err != nil {
		t.Fatalf("相同长幂等键重试失败: %v", err)
	}
	if second.SyncPath.ID != first.SyncPath.ID {
		t.Fatalf("长幂等键重试 SyncPath ID = %d，期望 %d", second.SyncPath.ID, first.SyncPath.ID)
	}
}

func TestSaveSyncPathReplaysExistingAggregateForSameIdempotencyKeyWithDifferentPayload(t *testing.T) {
	testDB := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	service := NewService(ServiceOptions{DB: testDB})
	command := SaveSyncPathCommand{
		IdempotencyKey: "same-key-different-payload",
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			BaseCid:    "root",
			LocalPath:  filepath.Join(t.TempDir(), "strm"),
			RemotePath: "/remote",
		},
		DirectoryUpload: &DirectoryUploadInput{Enabled: false, Rules: []DirectoryUploadRuleInput{}},
	}
	first, err := service.Save(context.Background(), command)
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}

	command.SyncPath.RemotePath = "/remote/changed"
	command.SyncPath.LocalPath = filepath.Join(t.TempDir(), "changed")
	second, err := service.Save(context.Background(), command)
	if err != nil {
		t.Fatalf("同一幂等键后续请求应回放已有聚合: %v", err)
	}
	if second.SyncPath.ID != first.SyncPath.ID {
		t.Fatalf("幂等重试 SyncPath ID = %d，期望 %d", second.SyncPath.ID, first.SyncPath.ID)
	}
	if second.SyncPath.RemotePath != first.SyncPath.RemotePath {
		t.Fatalf("幂等重试 RemotePath = %s，期望回放 %s", second.SyncPath.RemotePath, first.SyncPath.RemotePath)
	}
	var total int64
	if err := testDB.Model(&models.SyncPath{}).Count(&total).Error; err != nil {
		t.Fatalf("统计同步目录失败: %v", err)
	}
	if total != 1 {
		t.Fatalf("幂等冲突后同步目录数量 = %d，期望仍为 1", total)
	}
}

func TestSaveSyncPathWaitsForOldAndNewLocations(t *testing.T) {
	for _, rootMode := range []string{"ordinary", "literal_with_parts", "literal_omitted_parts", "literal_replaced_with_ordinary_parts"} {
		for _, holdNew := range []bool{false, true} {
			t.Run(rootMode+"/"+map[bool]string{false: "old", true: "new"}[holdNew], func(t *testing.T) {
				testDB := setupSyncConfigServiceTest(t)
				account := &models.Account{SourceType: models.SourceType115}
				if err := testDB.Create(account).Error; err != nil {
					t.Fatal(err)
				}
				sp := &models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, BaseCid: "old", LocalPath: t.TempDir(), RemotePath: "/old"}
				parts := []cloudtypes.PathSegment{{FileId: sp.BaseCid, Name: "Top/Folder"}}
				if rootMode != "ordinary" {
					sp.RemotePath = models.Raw115RootPath(parts)
					if err := sp.Set115RootPaths(parts); err != nil {
						t.Fatal(err)
					}
				}
				if err := testDB.Create(sp).Error; err != nil {
					t.Fatal(err)
				}
				command := SaveSyncPathCommand{ID: sp.ID, SyncPath: SyncPathInput{
					SourceType: sp.SourceType, AccountID: sp.AccountId, BaseCid: "new", LocalPath: t.TempDir(), RemotePath: "/new",
				}}
				wantLocal := filepath.Join(command.SyncPath.LocalPath, "new")
				if rootMode != "ordinary" {
					command.SyncPath.BaseCid, command.SyncPath.RemotePath = sp.BaseCid, sp.RemotePath
					wantLocal = filepath.Join(command.SyncPath.LocalPath, "Top／Folder")
					if rootMode == "literal_with_parts" {
						command.SyncPath.RootPathParts = parts
					}
					if rootMode == "literal_replaced_with_ordinary_parts" {
						command.SyncPath.RootPathParts = []cloudtypes.PathSegment{{FileId: "ancestor", Name: "Top"}, {FileId: sp.BaseCid, Name: "Folder"}}
						wantLocal = filepath.Join(command.SyncPath.LocalPath, "Top", "Folder")
					}
				}
				heldScope := sp.Scope()
				if holdNew {
					heldScope = syncscope.Scope{LocalPath: wantLocal}
				}
				busy, err := syncscope.Acquire(t.Context(), heldScope)
				if err != nil {
					t.Fatal(err)
				}
				defer busy()
				var created string
				service := NewService(ServiceOptions{DB: testDB, CreateLocalDirectory: func(path string) error {
					created = filepath.Clean(path)
					return nil
				}})
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
				defer cancel()
				if _, err := service.Save(ctx, command); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("保存应等待旧新位置: %v", err)
				}
				var current models.SyncPath
				if err := testDB.First(&current, sp.ID).Error; err != nil || current.RemotePath != sp.RemotePath || current.LocalPath != sp.LocalPath || current.RootPathsStr != sp.RootPathsStr || created != "" {
					t.Fatalf("取消等待后配置应保持不变: %+v, %v", current, err)
				}
				busy()
				result, err := service.Save(t.Context(), command)
				if err != nil || len(result.Warnings) != 0 {
					t.Fatalf("解除忙碌后保存应完成: %+v, %v", result, err)
				}
				if created != wantLocal || filepath.Clean(result.SyncPath.GetFullLocalPath()) != wantLocal {
					t.Fatalf("保存应使用已保护的实际输出位置：created=%q result=%+v", created, result.SyncPath)
				}
			})
		}
	}
}

func TestSaveSyncPathWithUnresolvableOldLocation(t *testing.T) {
	for _, brokenRoot := range []bool{true, false} {
		t.Run(map[bool]string{true: "root", false: "ledger"}[brokenRoot], func(t *testing.T) {
			testDB := setupSyncConfigServiceTest(t)
			account := &models.Account{SourceType: models.SourceType115}
			if err := testDB.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			localFile := filepath.Join(t.TempDir(), "keep.strm")
			if err := os.WriteFile(localFile, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(t.TempDir(), "broken")
			testfs.Symlink(t, filepath.Join(t.TempDir(), "missing"), link)
			sp := &models.SyncPath{SourceType: account.SourceType, AccountId: account.ID, BaseCid: "old", LocalPath: t.TempDir(), RemotePath: "/old"}
			if brokenRoot {
				sp.LocalPath = link
			}
			if err := testDB.Create(sp).Error; err != nil {
				t.Fatal(err)
			}
			file := &models.SyncFile{SyncPathId: sp.ID, SourceType: sp.SourceType, AccountId: sp.AccountId,
				RemoteDirPath: sp.RemotePath, LocalFilePath: localFile}
			if !brokenRoot {
				file.LocalFilePath = filepath.Join(link, "old.strm")
			}
			if err := testDB.Create(file).Error; err != nil {
				t.Fatal(err)
			}
			command := SaveSyncPathCommand{ID: sp.ID, SyncPath: SyncPathInput{
				SourceType: sp.SourceType, AccountID: sp.AccountId, BaseCid: "new", LocalPath: t.TempDir(), RemotePath: "/new",
			}}
			service := NewService(ServiceOptions{DB: testDB, CreateLocalDirectory: func(path string) error { return os.MkdirAll(path, 0755) }})
			busy, err := syncscope.Acquire(t.Context(), syncscope.Scope{SourceType: "baidupan", AccountID: 99, LocalPath: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer busy()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			defer cancel()
			if _, err := service.Save(ctx, command); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("失效旧路径应全局等待且允许取消：%v", err)
			}
			busy()
			invalid := command
			invalid.SyncPath.LocalPath = link
			if _, err := service.Save(t.Context(), invalid); err == nil {
				t.Fatal("新的输出路径失效时仍应拒绝保存")
			}
			var current models.SyncPath
			if err := testDB.First(&current, sp.ID).Error; err != nil || current.LocalPath != sp.LocalPath || current.BaseCid != sp.BaseCid {
				t.Fatalf("取消等待或新路径无效时配置应保留：%+v, %v", current, err)
			}
			result, err := service.Save(t.Context(), command)
			if err != nil {
				t.Fatalf("旧路径无法解析也应允许保存有效新路径：%v", err)
			}
			if len(result.Warnings) != 0 || result.SyncPath.LocalPath != command.SyncPath.LocalPath {
				t.Fatalf("应成功保存新路径：%+v", result)
			}
			if info, err := os.Stat(result.SyncPath.GetFullLocalPath()); err != nil || !info.IsDir() {
				t.Fatalf("应创建新的输出目录：%v", err)
			}
			if err := testDB.First(&models.SyncFile{}, file.ID).Error; err != nil {
				t.Fatalf("修改目录应保留旧账本：%v", err)
			}
			if content, err := os.ReadFile(localFile); err != nil || string(content) != "keep" {
				t.Fatalf("本地文件应保留：%q, %v", content, err)
			}
		})
	}
}

func TestOrdinarySyncSettingsSaveWhileFilesAreBusy(t *testing.T) {
	database := setupSyncConfigServiceTest(t)
	path := &models.SyncPath{SourceType: models.SourceTypeLocal, BaseCid: "busy", LocalPath: t.TempDir(), RemotePath: "media", LastSyncAt: 123, IsFullSync: true}
	if err := database.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	release, err := syncscope.Acquire(t.Context(), path.Scope())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	service := NewService(ServiceOptions{DB: database, CreateLocalDirectory: func(string) error { t.Error("普通保存不应访问文件系统"); return nil }})
	command := SaveSyncPathCommand{ID: path.ID, SyncPath: SyncPathInput{SourceType: path.SourceType, BaseCid: path.BaseCid, LocalPath: path.LocalPath, RemotePath: path.RemotePath, EnableCron: true}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	saved, err := service.Save(ctx, command)
	if err != nil {
		t.Fatalf("普通设置被文件操作阻塞：%v", err)
	}
	if !saved.SyncPath.EnableCron || saved.SyncPath.LastSyncAt != 123 || !saved.SyncPath.IsFullSync {
		t.Fatalf("保存覆盖运行状态：%+v", saved.SyncPath)
	}
	if len(saved.ApplyServices) != 1 || saved.ApplyServices[0] != models.ApplySyncCron {
		t.Fatalf("仅开关 Cron 不应应用监控：%v", saved.ApplyServices)
	}
}

func TestUnchangedSyncSaveSchedulesRuntimeRepair(t *testing.T) {
	for _, custom := range []bool{false, true} {
		name := "default"
		if custom {
			name = "custom"
		}
		t.Run(name, func(t *testing.T) {
			database := setupSyncConfigServiceTest(t)
			account := &models.Account{SourceType: models.SourceType115}
			if err := database.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			setting := models.GetStrmSettingDefault()
			setting.VideoExtArr = []string{".mkv"}
			setting.MetaExtArr = []string{".nfo"}
			command := SaveSyncPathCommand{
				SyncPath:        SyncPathInput{SourceType: models.SourceType115, AccountID: account.ID, BaseCid: "repair", LocalPath: t.TempDir(), RemotePath: "media", CustomConfig: custom, Setting: setting},
				DirectoryUpload: &DirectoryUploadInput{Enabled: true, Rules: []DirectoryUploadRuleInput{{Enabled: true, MonitorPath: t.TempDir(), RemoteRootPath: "media/uploads", RemoteRootID: "uploads", Recursive: true}}},
			}
			service := NewService(ServiceOptions{DB: database})
			first, err := service.Save(t.Context(), command)
			if err != nil {
				t.Fatal(err)
			}
			command.ID = first.SyncPath.ID
			command.DirectoryUpload.Rules[0].ID = first.DirectoryUpload.Rules[0].ID
			saved, err := service.SaveImmediately(t.Context(), command)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(saved.ApplyServices, []string{models.ApplySyncCron, models.ApplyDirectoryUpload}) {
				t.Fatalf("相同配置未登记运行态修复：%v", saved.ApplyServices)
			}
			command.SyncPath.EnableCron = true
			saved, err = service.SaveImmediately(t.Context(), command)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(saved.ApplyServices, []string{models.ApplySyncCron}) {
				t.Fatalf("仅修改 Cron 开关不应重载监控：%v", saved.ApplyServices)
			}
		})
	}
}

func TestConfigWriteDoesNotOverwriteNewRuntimeFields(t *testing.T) {
	database := setupSyncConfigServiceTest(t)
	stale := &models.SyncPath{SourceType: models.SourceTypeLocal, BaseCid: "runtime", LocalPath: t.TempDir(), RemotePath: "media"}
	if err := database.Create(stale).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.Model(stale).Updates(map[string]any{"last_sync_at": 456, "is_full_sync": true}).Error; err != nil {
		t.Fatal(err)
	}
	// 模拟配置读取后同步任务更新运行状态，配置写入仍使用旧快照。
	stale.LastSyncAt, stale.IsFullSync = 0, false
	if err := models.UpdateSyncPathWithDB(database, stale, models.SyncPathWriteInput{SourceType: stale.SourceType, BaseCid: stale.BaseCid, LocalPath: stale.LocalPath, RemotePath: stale.RemotePath, EnableCron: true}); err != nil {
		t.Fatal(err)
	}
	var current models.SyncPath
	if err := database.First(&current, stale.ID).Error; err != nil || current.LastSyncAt != 456 || !current.IsFullSync || !current.EnableCron {
		t.Fatalf("配置写入覆盖运行状态：%+v %v", current, err)
	}
}

func TestSyncSaveClassifiesRuleBoundaries(t *testing.T) {
	database := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115}
	if err := database.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	path := &models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, BaseCid: "root", LocalPath: t.TempDir(), RemotePath: "media"}
	if err := database.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	rule := &models.DirectoryUploadRule{SyncPathId: models.UintPtr(path.ID), AccountId: account.ID, MonitorPath: t.TempDir(), RemoteRootPath: "media/uploads", RemoteRootId: "upload", Recursive: true}
	if err := database.Create(rule).Error; err != nil {
		t.Fatal(err)
	}
	service := NewService(ServiceOptions{DB: database})
	for _, scenario := range []struct {
		name      string
		change    func(*SaveSyncPathCommand)
		immediate bool
	}{
		{"unchanged", func(*SaveSyncPathCommand) {}, true},
		{"ordinary rule setting", func(command *SaveSyncPathCommand) { command.DirectoryUpload.Rules[0].StartupScanEnabled = true }, true},
		{"monitor", func(command *SaveSyncPathCommand) { command.DirectoryUpload.Rules[0].MonitorPath = t.TempDir() }, false},
		{"remote target", func(command *SaveSyncPathCommand) { command.DirectoryUpload.Rules[0].RemoteRootID = "other" }, false},
		{"recursive", func(command *SaveSyncPathCommand) { command.DirectoryUpload.Rules[0].Recursive = false }, false},
		{"cleanup", func(command *SaveSyncPathCommand) { command.DirectoryUpload.Rules[0].DeleteSourceAfterSuccess = true }, false},
		{"remove", func(command *SaveSyncPathCommand) { command.DirectoryUpload.Rules = nil }, false},
		{"root", func(command *SaveSyncPathCommand) { command.SyncPath.BaseCid = "other" }, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			command := SaveSyncPathCommand{ID: path.ID, SyncPath: SyncPathInput{SourceType: path.SourceType, AccountID: path.AccountId, BaseCid: path.BaseCid, LocalPath: path.LocalPath, RemotePath: path.RemotePath}, DirectoryUpload: &DirectoryUploadInput{Rules: []DirectoryUploadRuleInput{{ID: rule.ID, MonitorPath: rule.MonitorPath, RemoteRootPath: rule.RemoteRootPath, RemoteRootID: rule.RemoteRootId, Recursive: true}}}}
			scenario.change(&command)
			_, err := service.SaveImmediately(t.Context(), command)
			if scenario.immediate && err != nil || !scenario.immediate && !errors.Is(err, ErrScopeRequired) {
				t.Fatalf("立即保存期望成功=%v：%v", scenario.immediate, err)
			}
		})
	}
}

func TestImmediateSaveRechecksPositionBeforeCommit(t *testing.T) {
	database := setupSyncConfigServiceTest(t)
	path := &models.SyncPath{SourceType: models.SourceTypeLocal, BaseCid: "race", LocalPath: t.TempDir(), RemotePath: "media"}
	if err := database.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	moved := t.TempDir()
	service := NewService(ServiceOptions{DB: database, RunTransaction: func(ctx context.Context, handle *gorm.DB, run func(*gorm.DB) error) error {
		if err := handle.Model(path).Update("local_path", moved).Error; err != nil {
			return err
		}
		return handle.WithContext(ctx).Transaction(run)
	}})
	command := SaveSyncPathCommand{ID: path.ID, SyncPath: SyncPathInput{SourceType: path.SourceType, BaseCid: path.BaseCid, LocalPath: path.LocalPath, RemotePath: path.RemotePath, EnableCron: true}}
	if _, err := service.SaveImmediately(t.Context(), command); !errors.Is(err, ErrScopeRequired) {
		t.Fatalf("位置变动后仍走立即提交：%v", err)
	}
	var current models.SyncPath
	if err := database.First(&current, path.ID).Error; err != nil || current.EnableCron || current.LocalPath != moved {
		t.Fatalf("提交核对失败却仍写入：%+v %v", current, err)
	}
}

func TestSaveSyncPathNilDirectoryUploadPreservesBoundRulesAcrossSources(t *testing.T) {
	sources := []struct {
		name         string
		sourceType   models.SourceType
		baseCid      string
		remotePath   string
		remoteRoot1  string
		remoteRoot2  string
		remoteRootID string
	}{
		{
			name:         "115",
			sourceType:   models.SourceType115,
			baseCid:      "cid-root-115",
			remotePath:   "media",
			remoteRoot1:  "/media/uploads-1",
			remoteRoot2:  "/media/uploads-2",
			remoteRootID: "cid-upload-1",
		},
		{
			name:        "baidupan",
			sourceType:  models.SourceTypeBaiduPan,
			baseCid:     "/apps/media",
			remotePath:  "apps/media",
			remoteRoot1: "/apps/media/uploads-1",
			remoteRoot2: "/apps/media/uploads-2",
		},
		{
			name:        "openlist",
			sourceType:  models.SourceTypeOpenList,
			baseCid:     "/alist/media",
			remotePath:  "alist/media",
			remoteRoot1: "/alist/media/uploads-1",
			remoteRoot2: "/alist/media/uploads-2",
		},
	}

	for _, tc := range sources {
		t.Run(tc.name, func(t *testing.T) {
			database := setupSyncConfigServiceTest(t)
			account := &models.Account{SourceType: tc.sourceType, Name: tc.name + "-account"}
			if err := database.Create(account).Error; err != nil {
				t.Fatalf("创建账号失败: %v", err)
			}
			oldLocal := t.TempDir()
			syncPath := &models.SyncPath{
				SourceType: tc.sourceType,
				AccountId:  account.ID,
				BaseCid:    tc.baseCid,
				LocalPath:  oldLocal,
				RemotePath: tc.remotePath,
			}
			if err := database.Create(syncPath).Error; err != nil {
				t.Fatalf("创建同步目录失败: %v", err)
			}
			enabledRule := &models.DirectoryUploadRule{
				SyncPathId:               models.UintPtr(syncPath.ID),
				AccountId:                account.ID,
				Name:                     "启用规则",
				SourceType:               tc.sourceType,
				Enabled:                  true,
				MonitorPath:              t.TempDir(),
				RemoteRootPath:           tc.remoteRoot1,
				RemoteRootId:             tc.remoteRootID,
				Recursive:                true,
				WatchMode:                models.DirectoryUploadWatchModePolling,
				ProcessedCacheTTLSeconds: 600,
				StrmEnabled:              true,
				LocalStrmPath:            oldLocal,
			}
			disabledRule := &models.DirectoryUploadRule{
				SyncPathId:               models.UintPtr(syncPath.ID),
				AccountId:                account.ID,
				Name:                     "停用规则",
				SourceType:               tc.sourceType,
				Enabled:                  false,
				MonitorPath:              t.TempDir(),
				RemoteRootPath:           tc.remoteRoot2,
				RemoteRootId:             tc.remoteRootID,
				Recursive:                true,
				WatchMode:                models.DirectoryUploadWatchModePolling,
				ProcessedCacheTTLSeconds: 600,
				StrmEnabled:              true,
				LocalStrmPath:            oldLocal,
			}
			for _, rule := range []*models.DirectoryUploadRule{enabledRule, disabledRule} {
				if err := database.Select("*").Create(rule).Error; err != nil {
					t.Fatalf("创建绑定规则失败: %v", err)
				}
			}
			// GORM 对布尔 false 字段可能应用 default:true，显式更新确保 disabledRule.Enabled=false。
			if err := database.Model(disabledRule).Update("enabled", false).Error; err != nil {
				t.Fatalf("设置停用规则失败: %v", err)
			}
			processedRows := []*models.DirectoryUploadProcessedFile{
				{
					RuleId:            enabledRule.ID,
					SyncPathId:        syncPath.ID,
					AccountId:         account.ID,
					ScopeHash:         "scope-1-" + tc.name,
					SourceKey:         "key-1-" + tc.name,
					RelativePath:      "movie1.mkv",
					LocalFullPath:     filepath.Join(enabledRule.MonitorPath, "movie1.mkv"),
					SourceFingerprint: "v1:100:1",
					FileSize:          100,
					Result:            models.DirectoryUploadProcessedResultUploaded,
				},
				{
					RuleId:            disabledRule.ID,
					SyncPathId:        syncPath.ID,
					AccountId:         account.ID,
					ScopeHash:         "scope-2-" + tc.name,
					SourceKey:         "key-2-" + tc.name,
					RelativePath:      "movie2.mkv",
					LocalFullPath:     filepath.Join(disabledRule.MonitorPath, "movie2.mkv"),
					SourceFingerprint: "v1:200:2",
					FileSize:          200,
					Result:            models.DirectoryUploadProcessedResultUploaded,
				},
			}
			for _, row := range processedRows {
				if err := database.Create(row).Error; err != nil {
					t.Fatalf("创建已处理账本失败: %v", err)
				}
			}

			service := NewService(ServiceOptions{DB: database})

			// 1. 仅更新普通配置（directory_upload == nil，位置不变）：可走立即保存，保留全部绑定规则与账本。
			cmd := SaveSyncPathCommand{
				ID: syncPath.ID,
				SyncPath: SyncPathInput{
					SourceType: tc.sourceType,
					AccountID:  account.ID,
					BaseCid:    tc.baseCid,
					LocalPath:  oldLocal,
					RemotePath: tc.remotePath,
					EnableCron: true,
				},
				DirectoryUpload: nil,
			}
			res, err := service.SaveImmediately(t.Context(), cmd)
			if err != nil {
				t.Fatalf("普通更新不应触发范围等待或失败: %v", err)
			}
			if !res.SyncPath.EnableCron || !res.SyncPath.DirectoryUploadEnabled || !res.DirectoryUpload.Enabled {
				t.Fatalf("应保留 directory_upload_enabled=true：syncPath=%+v dirUpload=%+v", res.SyncPath, res.DirectoryUpload)
			}
			if len(res.DirectoryUpload.Rules) != 2 {
				t.Fatalf("保留规则数量 = %d，期望 2", len(res.DirectoryUpload.Rules))
			}
			if !slices.Equal(res.ApplyServices, []string{models.ApplySyncCron}) {
				t.Fatalf("仅改 Cron 不应多余重载目录监控：apply=%v", res.ApplyServices)
			}

			var ruleCount, processedCount int64
			if err := database.Model(&models.DirectoryUploadRule{}).Where("sync_path_id = ?", syncPath.ID).Count(&ruleCount).Error; err != nil || ruleCount != 2 {
				t.Fatalf("规则被意外删除：count=%d err=%v", ruleCount, err)
			}
			if err := database.Model(&models.DirectoryUploadProcessedFile{}).Where("sync_path_id = ?", syncPath.ID).Count(&processedCount).Error; err != nil || processedCount != 2 {
				t.Fatalf("已处理账本被意外删除：count=%d err=%v", processedCount, err)
			}

			// 2. 修改 LocalPath（directory_upload == nil）：需范围协调，校验并同步规则 LocalStrmPath 快照且不删规则/账本，触发 ApplyDirectoryUpload。
			newLocal := t.TempDir()
			cmd.SyncPath.LocalPath = newLocal
			if _, err := service.SaveImmediately(t.Context(), cmd); !errors.Is(err, ErrScopeRequired) {
				t.Fatalf("修改 LocalPath 应返回 ErrScopeRequired，实际: %v", err)
			}
			movedRes, err := service.Save(t.Context(), cmd)
			if err != nil {
				t.Fatalf("修改 LocalPath 应保存成功并同步规则快照: %v", err)
			}
			if movedRes.SyncPath.LocalPath != newLocal || !movedRes.SyncPath.DirectoryUploadEnabled || !movedRes.DirectoryUpload.Enabled {
				t.Fatalf("移动本地路径后状态异常：syncPath=%+v dirUpload=%+v", movedRes.SyncPath, movedRes.DirectoryUpload)
			}
			if !slices.Contains(movedRes.ApplyServices, models.ApplyDirectoryUpload) {
				t.Fatalf("修改位置且存在绑定规则时必须通知 ApplyDirectoryUpload：apply=%v", movedRes.ApplyServices)
			}
			var syncedRules []*models.DirectoryUploadRule
			if err := database.Where("sync_path_id = ?", syncPath.ID).Order("id ASC").Find(&syncedRules).Error; err != nil {
				t.Fatalf("查询同步后规则失败: %v", err)
			}
			if len(syncedRules) != 2 {
				t.Fatalf("修改 LocalPath 后规则数量 = %d，期望 2", len(syncedRules))
			}
			for _, r := range syncedRules {
				if r.LocalStrmPath != newLocal || r.SourceType != tc.sourceType || r.AccountId != account.ID {
					t.Fatalf("规则快照未同步：rule=%+v wantLocal=%q wantSource=%s wantAccount=%d", r, newLocal, tc.sourceType, account.ID)
				}
			}
			if err := database.Model(&models.DirectoryUploadProcessedFile{}).Where("sync_path_id = ?", syncPath.ID).Count(&processedCount).Error; err != nil || processedCount != 2 {
				t.Fatalf("修改 LocalPath 后已处理账本被删除：count=%d err=%v", processedCount, err)
			}

			// 3. 当同步目录 RemotePath 变更导致既有绑定规则越界时，拒绝保存并回滚事务。
			badCmd := cmd
			badCmd.SyncPath.RemotePath = "/completely-other-root"
			if _, err := service.Save(t.Context(), badCmd); err == nil {
				t.Fatal("既有绑定规则越界时应拒绝保存")
			} else if saveErr, ok := errors.AsType[*SaveError](err); !ok || saveErr.Code != ErrorCodeRuleBoundary {
				t.Fatalf("错误码 = %v，期望 %s", err, ErrorCodeRuleBoundary)
			}
			var afterRollback models.SyncPath
			if err := database.First(&afterRollback, syncPath.ID).Error; err != nil || afterRollback.RemotePath != movedRes.SyncPath.RemotePath {
				t.Fatalf("越界回滚后同步目录被破坏：%+v err=%v", afterRollback, err)
			}

			// 4. 全部绑定规则停用时，directory_upload == nil 应推导出 DirectoryUploadEnabled=false 且保留规则。
			if err := database.Model(enabledRule).Update("enabled", false).Error; err != nil {
				t.Fatalf("停用规则失败: %v", err)
			}
			disabledRes, err := service.Save(t.Context(), cmd)
			if err != nil {
				t.Fatalf("全停用规则保存失败: %v", err)
			}
			if disabledRes.SyncPath.DirectoryUploadEnabled || disabledRes.DirectoryUpload.Enabled || len(disabledRes.DirectoryUpload.Rules) != 2 {
				t.Fatalf("全停用规则应推导 enabled=false 且保留 2 条规则：syncPath=%+v dirUpload=%+v", disabledRes.SyncPath, disabledRes.DirectoryUpload)
			}
		})
	}
}

func TestSaveSyncPathExplicitEmptyDirectoryUploadStillClearsRules(t *testing.T) {
	database := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := database.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	localDir := t.TempDir()
	syncPath := &models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, BaseCid: "root", LocalPath: localDir, RemotePath: "media"}
	if err := database.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}
	rule := &models.DirectoryUploadRule{
		SyncPathId: models.UintPtr(syncPath.ID), AccountId: account.ID, SourceType: models.SourceType115,
		Enabled: true, MonitorPath: t.TempDir(), RemoteRootPath: "/media/uploads", RemoteRootId: "up-1", LocalStrmPath: localDir,
	}
	if err := database.Create(rule).Error; err != nil {
		t.Fatal(err)
	}
	service := NewService(ServiceOptions{DB: database})
	res, err := service.Save(t.Context(), SaveSyncPathCommand{
		ID: syncPath.ID,
		SyncPath: SyncPathInput{
			SourceType: models.SourceType115, AccountID: account.ID, BaseCid: "root", LocalPath: localDir, RemotePath: "media",
		},
		DirectoryUpload: &DirectoryUploadInput{Enabled: false, Rules: []DirectoryUploadRuleInput{}},
	})
	if err != nil {
		t.Fatalf("显式清空规则失败: %v", err)
	}
	if res.SyncPath.DirectoryUploadEnabled || res.DirectoryUpload.Enabled || len(res.DirectoryUpload.Rules) != 0 {
		t.Fatalf("显式清空规则后应返回空规则集合：%+v", res)
	}
	var count int64
	if err := database.Model(&models.DirectoryUploadRule{}).Where("sync_path_id = ?", syncPath.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("显式清空后数据库仍残留规则：count=%d err=%v", count, err)
	}
}

func TestBoundRuleSourceTypeBackfillAndRemoteRootIDValidation(t *testing.T) {
	t.Run("SaveSyncPath位置更新保留百度与OpenList旧绑定规则并回填SourceType", func(t *testing.T) {
		sources := []struct {
			name       string
			sourceType models.SourceType
			baseCid    string
			remotePath string
			remoteRoot string
		}{
			{
				name:       "baidupan",
				sourceType: models.SourceTypeBaiduPan,
				baseCid:    "/apps/media",
				remotePath: "apps/media",
				remoteRoot: "/apps/media/uploads",
			},
			{
				name:       "openlist",
				sourceType: models.SourceTypeOpenList,
				baseCid:    "/alist/media",
				remotePath: "alist/media",
				remoteRoot: "/alist/media/uploads",
			},
		}

		for _, tc := range sources {
			t.Run(tc.name, func(t *testing.T) {
				database := setupSyncConfigServiceTest(t)
				account := &models.Account{SourceType: tc.sourceType, Name: tc.name + "-account"}
				if err := database.Create(account).Error; err != nil {
					t.Fatal(err)
				}
				oldLocal := t.TempDir()
				syncPath := &models.SyncPath{
					SourceType: tc.sourceType,
					AccountId:  account.ID,
					BaseCid:    tc.baseCid,
					LocalPath:  oldLocal,
					RemotePath: tc.remotePath,
				}
				if err := database.Create(syncPath).Error; err != nil {
					t.Fatal(err)
				}
				// 模拟历史绑定规则：初始 SourceType == "" 且 RemoteRootId == ""。
				legacyRule := &models.DirectoryUploadRule{
					SyncPathId:               models.UintPtr(syncPath.ID),
					AccountId:                account.ID,
					SourceType:               "",
					Enabled:                  true,
					MonitorPath:              t.TempDir(),
					RemoteRootPath:           tc.remoteRoot,
					RemoteRootId:             "",
					Recursive:                true,
					WatchMode:                models.DirectoryUploadWatchModePolling,
					ProcessedCacheTTLSeconds: 600,
					StrmEnabled:              true,
					LocalStrmPath:            oldLocal,
				}
				if err := database.Select("*").Create(legacyRule).Error; err != nil {
					t.Fatal(err)
				}

				service := NewService(ServiceOptions{DB: database})
				newLocal := t.TempDir()
				res, err := service.Save(t.Context(), SaveSyncPathCommand{
					ID: syncPath.ID,
					SyncPath: SyncPathInput{
						SourceType: tc.sourceType,
						AccountID:  account.ID,
						BaseCid:    tc.baseCid,
						LocalPath:  newLocal,
						RemotePath: tc.remotePath,
					},
					DirectoryUpload: nil,
				})
				if err != nil {
					t.Fatalf("%s 绑定规则位置更新应校验通过: %v", tc.name, err)
				}
				if len(res.DirectoryUpload.Rules) != 1 {
					t.Fatalf("规则数量 = %d，期望 1", len(res.DirectoryUpload.Rules))
				}
				got := res.DirectoryUpload.Rules[0]
				if got.SourceType != tc.sourceType || got.RemoteRootId != "" || got.LocalStrmPath != newLocal {
					t.Fatalf("更新后规则异常：got=%+v wantSource=%s wantLocal=%q", got, tc.sourceType, newLocal)
				}
			})
		}
	})

	t.Run("buildRulesWithDB补齐SourceType并按来源校验RemoteRootId", func(t *testing.T) {
		tests := []struct {
			name         string
			sourceType   models.SourceType
			remotePath   string
			remoteRoot   string
			remoteRootID string
			wantErr      bool
		}{
			{
				name:         "百度网盘允许空RemoteRootId并补齐SourceType",
				sourceType:   models.SourceTypeBaiduPan,
				remotePath:   "/apps/media",
				remoteRoot:   "/apps/media/uploads",
				remoteRootID: "",
				wantErr:      false,
			},
			{
				name:         "OpenList允许空RemoteRootId并补齐SourceType",
				sourceType:   models.SourceTypeOpenList,
				remotePath:   "/alist/media",
				remoteRoot:   "/alist/media/uploads",
				remoteRootID: "",
				wantErr:      false,
			},
			{
				name:         "115空RemoteRootId严格拒绝",
				sourceType:   models.SourceType115,
				remotePath:   "/remote",
				remoteRoot:   "/remote/uploads",
				remoteRootID: "",
				wantErr:      true,
			},
			{
				name:         "115非空RemoteRootId通过并补齐SourceType",
				sourceType:   models.SourceType115,
				remotePath:   "/remote",
				remoteRoot:   "/remote/uploads",
				remoteRootID: "cid-uploads",
				wantErr:      false,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				database := setupSyncConfigServiceTest(t)
				syncPath := &models.SyncPath{
					SourceType: tt.sourceType,
					AccountId:  7,
					BaseCid:    "root",
					LocalPath:  t.TempDir(),
					RemotePath: tt.remotePath,
				}
				if err := database.Create(syncPath).Error; err != nil {
					t.Fatal(err)
				}

				rules, err := buildRulesWithDB(database, syncPath, []DirectoryUploadRuleInput{{
					ClientID:       "rule-1",
					Enabled:        true,
					MonitorPath:    t.TempDir(),
					RemoteRootPath: tt.remoteRoot,
					RemoteRootID:   tt.remoteRootID,
					Recursive:      true,
				}})
				if tt.wantErr {
					saveErr, ok := errors.AsType[*SaveError](err)
					if !ok || saveErr.Code != ErrorCodeRuleBoundary {
						t.Fatalf("期望返回 %s，实际 err=%v", ErrorCodeRuleBoundary, err)
					}
					if len(saveErr.FieldErrors) != 1 || saveErr.FieldErrors[0].Field != "remote_root_id" {
						t.Fatalf("期望定位 remote_root_id，实际 field_errors=%+v", saveErr.FieldErrors)
					}
					return
				}
				if err != nil {
					t.Fatalf("buildRulesWithDB 不应报错: %v", err)
				}
				if len(rules) != 1 || rules[0].SourceType != tt.sourceType {
					t.Fatalf("规则应补齐 SourceType=%s，实际=%+v", tt.sourceType, rules)
				}
			})
		}
	})
}

func TestSaveSyncPathNon115EmptyDirectoryUploadPreservesBoundRulesAndLedger(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sourceType models.SourceType
		baseCid    string
		remotePath string
		remoteRoot string
	}{
		{
			name:       "baidupan",
			sourceType: models.SourceTypeBaiduPan,
			baseCid:    "/apps/media",
			remotePath: "apps/media",
			remoteRoot: "/apps/media/uploads",
		},
		{
			name:       "openlist",
			sourceType: models.SourceTypeOpenList,
			baseCid:    "/alist/media",
			remotePath: "alist/media",
			remoteRoot: "/alist/media/uploads",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := setupSyncConfigServiceTest(t)
			account := &models.Account{SourceType: tc.sourceType, Name: tc.name}
			if err := database.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			localDir := t.TempDir()
			syncPath := &models.SyncPath{
				SourceType: tc.sourceType,
				AccountId:  account.ID,
				BaseCid:    tc.baseCid,
				LocalPath:  localDir,
				RemotePath: tc.remotePath,
			}
			if err := database.Create(syncPath).Error; err != nil {
				t.Fatal(err)
			}
			rule := &models.DirectoryUploadRule{
				SyncPathId:     models.UintPtr(syncPath.ID),
				AccountId:      account.ID,
				SourceType:     tc.sourceType,
				Enabled:        true,
				MonitorPath:    t.TempDir(),
				RemoteRootPath: tc.remoteRoot,
				LocalStrmPath:  localDir,
				StrmEnabled:    true,
			}
			if err := database.Select("*").Create(rule).Error; err != nil {
				t.Fatal(err)
			}
			ledger := &models.DirectoryUploadProcessedFile{
				RuleId:        rule.ID,
				ScopeHash:     "scope-" + tc.name,
				RelativePath:  "movie.mkv",
				LocalFullPath: filepath.Join(rule.MonitorPath, "movie.mkv"),
				Result:        models.DirectoryUploadProcessedResultUploaded,
			}
			if err := database.Create(ledger).Error; err != nil {
				t.Fatal(err)
			}

			service := NewService(ServiceOptions{DB: database})
			res, err := service.Save(t.Context(), SaveSyncPathCommand{
				ID: syncPath.ID,
				SyncPath: SyncPathInput{
					SourceType: tc.sourceType,
					AccountID:  account.ID,
					BaseCid:    tc.baseCid,
					LocalPath:  localDir,
					RemotePath: tc.remotePath,
					EnableCron: true,
				},
				DirectoryUpload: &DirectoryUploadInput{Enabled: false, Rules: []DirectoryUploadRuleInput{}},
			})
			if err != nil {
				t.Fatalf("非 115 传空 directory_upload 更新同步目录失败：%v", err)
			}
			if !res.DirectoryUpload.Enabled || len(res.DirectoryUpload.Rules) != 1 || res.DirectoryUpload.Rules[0].ID != rule.ID {
				t.Fatalf("非 115 空 directory_upload 不应清空既有绑定规则：%+v", res.DirectoryUpload)
			}
			var ruleCount, ledgerCount int64
			database.Model(&models.DirectoryUploadRule{}).Where("id = ?", rule.ID).Count(&ruleCount)
			database.Model(&models.DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&ledgerCount)
			if ruleCount != 1 || ledgerCount != 1 {
				t.Fatalf("既有绑定规则与账本必须完整保留：rules=%d ledger=%d", ruleCount, ledgerCount)
			}
		})
	}
}

func TestSaveSyncPathAcquiresCleanupMutationLockBeforeTransaction(t *testing.T) {
	database := setupSyncConfigServiceTest(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := database.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	localDir := t.TempDir()
	syncPath := &models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  account.ID,
		BaseCid:    "root",
		LocalPath:  localDir,
		RemotePath: "media",
	}
	if err := database.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}
	rule := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                account.ID,
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              t.TempDir(),
		RemoteRootPath:           "/media/uploads",
		RemoteRootId:             "up-1",
		LocalStrmPath:            localDir,
		DeleteSourceAfterSuccess: true,
	}
	if err := database.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	// 先持有清理读锁：Save 必须在开启 DB 事务前被阻塞，直到读锁释放后才能进入事务。
	releaseRLock := models.RLockDirectoryUploadCleanup()
	txEntered := make(chan struct{})
	service := NewService(ServiceOptions{
		DB: database,
		RunTransaction: func(ctx context.Context, handle *gorm.DB, fn func(*gorm.DB) error) error {
			close(txEntered)
			return handle.WithContext(ctx).Transaction(fn)
		},
	})

	done := make(chan error, 1)
	go func() {
		_, err := service.Save(t.Context(), SaveSyncPathCommand{
			ID: syncPath.ID,
			SyncPath: SyncPathInput{
				SourceType: models.SourceType115,
				AccountID:  account.ID,
				BaseCid:    "root",
				LocalPath:  localDir,
				RemotePath: "media",
			},
			DirectoryUpload: &DirectoryUploadInput{
				Enabled: true,
				Rules: []DirectoryUploadRuleInput{{
					ID:                       rule.ID,
					Enabled:                  true,
					MonitorPath:              rule.MonitorPath,
					RemoteRootPath:           rule.RemoteRootPath,
					RemoteRootID:             rule.RemoteRootId,
					DeleteSourceAfterSuccess: false,
				}},
			},
		})
		done <- err
	}()

	select {
	case <-txEntered:
		releaseRLock()
		t.Fatal("Save 在清理读锁释放前进入了 DB 事务，违反 CleanupMutationLock -> Transaction 锁序")
	case <-time.After(80 * time.Millisecond):
	}

	releaseRLock()
	select {
	case <-txEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("释放清理读锁后 Save 未进入事务")
	}
	if err := <-done; err != nil {
		t.Fatalf("Save 失败：%v", err)
	}
}
