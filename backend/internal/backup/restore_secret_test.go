package backup

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestRestoreChecksEncryptedSecretsBeforeMaintenance(t *testing.T) {
	for _, format := range []string{"logical", "legacy"} {
		for _, field := range []string{"valid", "empty", "two_factor_secret", "two_factor_pending_secret"} {
			t.Run(format+"/"+field, func(t *testing.T) {
				conn := setupBackupTest(t)
				models.AllTables = []any{&models.User{}}
				if err := conn.AutoMigrate(models.AllTables...); err != nil {
					t.Fatal(err)
				}
				secret, err := helpers.EncryptLocalSecret("original-totp-secret")
				if err != nil {
					t.Fatal(err)
				}
				user := models.User{Username: "restored", Password: "hash", TwoFactorSecret: secret, TwoFactorPendingSecret: secret}
				const invalid = "gcm:invalid-backup-ciphertext"
				switch field {
				case "empty":
					user.TwoFactorSecret, user.TwoFactorPendingSecret = "", ""
				case "two_factor_secret":
					user.TwoFactorSecret = invalid
				case "two_factor_pending_secret":
					user.TwoFactorPendingSecret = invalid
				}
				if err := conn.Create(&user).Error; err != nil {
					t.Fatal(err)
				}
				var archive string
				if format == "logical" {
					archive = logicalArchiveForRestore(t, conn)
				} else {
					encoded, err := json.Marshal(user)
					if err != nil {
						t.Fatal(err)
					}
					var row map[string]any
					if err := json.Unmarshal(encoded, &row); err != nil {
						t.Fatal(err)
					}
					row["two_factor_secret"], row["two_factor_pending_secret"] = user.TwoFactorSecret, user.TwoFactorPendingSecret
					encoded, err = json.Marshal(row)
					if err != nil {
						t.Fatal(err)
					}
					archive = writeBackupArchive(t, map[string]string{"User.json": string(encoded)}, zip.Deflate)
				}
				if err := conn.Model(&user).UpdateColumn("username", "current").Error; err != nil {
					t.Fatal(err)
				}
				maintenanceStarted := false
				beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
					maintenanceStarted = true
					return &restoreMaintenance{database: conn}, nil
				}
				err = Restore(archive)
				result := GetRunningResult()
				invalidSecret := field != "valid" && field != "empty"
				if invalidSecret {
					if !errors.Is(err, ErrRestoreKeyMismatch) || maintenanceStarted || result.RestartRequired || result.RestoreOutcome != "not_started" || result.ErrorCode != "RESTORE_KEY_MISMATCH" {
						t.Fatalf("key preflight did not reject before maintenance: result=%+v err=%v", result, err)
					}
					if strings.Contains(err.Error(), invalid) || strings.Contains(result.ErrorMsg, invalid) || strings.Contains(result.ErrorMsg, secret) {
						t.Fatal("key preflight exposed ciphertext")
					}
				} else if err != nil || !maintenanceStarted || result.RestoreOutcome != "committed" {
					t.Fatalf("valid or absent encrypted secrets blocked: result=%+v err=%v", result, err)
				}
				var got models.User
				if err := conn.First(&got).Error; err != nil {
					t.Fatal(err)
				}
				if invalidSecret && got.Username != "current" || !invalidSecret && got.Username != "restored" {
					t.Fatalf("unexpected database state: %s", got.Username)
				}
			})
		}
	}
}

func TestUserAndAccountJSONMarshalRedactsSecrets(t *testing.T) {
	user := models.User{
		BaseModel:              models.BaseModel{ID: 1},
		SingletonKey:           1,
		Username:               "admin",
		Password:               "secret-password-hash",
		TwoFactorEnabled:       true,
		TwoFactorSecret:        "secret-totp",
		TwoFactorPendingSecret: "secret-pending-totp",
	}
	userJSON, err := json.Marshal(user)
	if err != nil {
		t.Fatal(err)
	}
	userText := string(userJSON)
	for _, secret := range []string{"Password", "password", "secret-password-hash", "secret-totp", "secret-pending-totp", "two_factor_secret", "two_factor_pending_secret", "singleton_key"} {
		if strings.Contains(userText, secret) {
			t.Fatalf("User JSON 序列化泄露敏感字段或值 %q: %s", secret, userText)
		}
	}
	if !strings.Contains(userText, `"username":"admin"`) {
		t.Fatalf("User JSON 序列化缺少用户名: %s", userText)
	}

	account := models.Account{
		BaseModel:    models.BaseModel{ID: 2},
		Name:         "openlist-acc",
		SourceType:   models.SourceTypeOpenList,
		Token:        "secret-access-token",
		RefreshToken: "secret-refresh-token",
		UserId:       "100",
		Username:     "openlist-user",
		Password:     "secret-openlist-pass",
		BaseUrl:      "http://127.0.0.1:5244",
	}
	accountJSON, err := json.Marshal(account)
	if err != nil {
		t.Fatal(err)
	}
	accountText := string(accountJSON)
	for _, secret := range []string{`"token"`, `"refresh_token"`, `"password"`, "secret-access-token", "secret-refresh-token", "secret-openlist-pass"} {
		if strings.Contains(accountText, secret) {
			t.Fatalf("Account JSON 序列化泄露敏感字段或值 %q: %s", secret, accountText)
		}
	}
	for _, keep := range []string{`"name":"openlist-acc"`, `"source_type":"openlist"`, `"username":"openlist-user"`, `"base_url":"http://127.0.0.1:5244"`} {
		if !strings.Contains(accountText, keep) {
			t.Fatalf("Account JSON 序列化缺少非敏感字段 %s: %s", keep, accountText)
		}
	}
}

func TestRestoreLegacyV1PreservesUserAndAccountCredentials(t *testing.T) {
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &models.User{}, &models.Account{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}

	passwordHash, err := models.HashUserPassword("legacy-admin-pass")
	if err != nil {
		t.Fatal(err)
	}
	totpSecret, err := helpers.EncryptLocalSecret("JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}

	userRow, err := json.Marshal(map[string]any{
		"id":                 1,
		"username":           "legacy-admin",
		"Password":           passwordHash,
		"two_factor_enabled": true,
		"TwoFactorSecret":    totpSecret,
	})
	if err != nil {
		t.Fatal(err)
	}
	acc1Row, err := json.Marshal(map[string]any{
		"id":                  1,
		"name":                "legacy-115",
		"source_type":         "115",
		"app_id":              "100197849",
		"token":               "v1-access-token",
		"refresh_token":       "v1-refresh-token",
		"token_expiries_time": 1700000000,
		"user_id":             "uid-115",
		"username":            "user-115",
	})
	if err != nil {
		t.Fatal(err)
	}
	acc2Row, err := json.Marshal(map[string]any{
		"id":          2,
		"name":        "legacy-openlist",
		"source_type": "openlist",
		"Token":       "v1-openlist-token",
		"Password":    "v1-openlist-password",
		"user_id":     "uid-openlist",
		"username":    "user-openlist",
		"base_url":    "http://127.0.0.1:5244",
	})
	if err != nil {
		t.Fatal(err)
	}

	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json": `{"id":1,"version_code":67}` + "\n",
		"User.json":     string(userRow) + "\n",
		"Account.json":  string(acc1Row) + "\n" + string(acc2Row) + "\n",
	}, zip.Deflate)

	if err := Restore(archive); err != nil {
		t.Fatalf("恢复旧版 v1 备份失败: %v", err)
	}

	var restoredUser models.User
	if err := conn.First(&restoredUser, 1).Error; err != nil {
		t.Fatal(err)
	}
	if restoredUser.Username != "legacy-admin" || restoredUser.Password != passwordHash || restoredUser.TwoFactorSecret != totpSecret || restoredUser.SingletonKey != 1 {
		t.Fatalf("旧版 User 凭据恢复不完整: %+v", restoredUser)
	}
	if _, err := models.CheckLogin("legacy-admin", "legacy-admin-pass"); err != nil {
		t.Fatalf("恢复后的管理员密码应可用: %v", err)
	}

	var acc1, acc2 models.Account
	if err := conn.First(&acc1, 1).Error; err != nil {
		t.Fatal(err)
	}
	if acc1.Token != "v1-access-token" || acc1.RefreshToken != "v1-refresh-token" || acc1.Username != "user-115" {
		t.Fatalf("旧版 115 账号凭据恢复不完整: %+v", acc1)
	}
	if err := conn.First(&acc2, 2).Error; err != nil {
		t.Fatal(err)
	}
	if acc2.Token != "v1-openlist-token" || acc2.Password != "v1-openlist-password" || acc2.BaseUrl != "http://127.0.0.1:5244" {
		t.Fatalf("旧版 OpenList 账号凭据恢复不完整: %+v", acc2)
	}
}
