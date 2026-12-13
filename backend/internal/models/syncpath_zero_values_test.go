package models

import (
	"path/filepath"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
)

func assertSyncPathZeroValuePreservation(t *testing.T, conn *gorm.DB) {
	t.Helper()
	if err := conn.AutoMigrate(&SyncPath{}, &Account{}, &DirectoryUploadRule{}); err != nil {
		t.Fatalf("auto migrate sync_paths failed: %v", err)
	}

	oldProvider := strmDefaultsProvider.Load()
	SetStrmDefaultsProvider(func() SettingStrm {
		return SettingStrm{
			LocalProxy:        1,
			MinVideoSizeBytes: 100 * 1024 * 1024,
			UploadMeta:        2,
			DownloadMeta:      1,
			DeleteDir:         1,
			AddPath:           3,
			CheckMetaMtime:    1,
		}
	})
	t.Cleanup(func() {
		strmDefaultsProvider.Store(oldProvider)
	})

	t.Run("explicit_all_zero_values_preserved", func(t *testing.T) {
		input := SyncPathWriteInput{
			SourceType:   SourceTypeLocal,
			AccountID:    0,
			BaseCid:      "zero-all-cid",
			LocalPath:    filepath.Join(t.TempDir(), "strm"),
			RemotePath:   "/media/zero",
			CustomConfig: true,
			Setting: SettingStrm{
				LocalProxy:        0,
				MinVideoSizeBytes: 0,
				UploadMeta:        0,
				DownloadMeta:      0,
				DeleteDir:         0,
				AddPath:           1,
				CheckMetaMtime:    0,
			},
		}
		var created *SyncPath
		if err := conn.Transaction(func(tx *gorm.DB) error {
			var err error
			created, err = CreateSyncPathWithDB(tx, input)
			return err
		}); err != nil {
			t.Fatalf("CreateSyncPathWithDB failed: %v", err)
		}

		assertSixZeroFields := func(label string, sp *SyncPath) {
			t.Helper()
			if sp.LocalProxy != 0 {
				t.Errorf("%s: LocalProxy = %d, want 0", label, sp.LocalProxy)
			}
			if sp.MinVideoSizeBytes != 0 {
				t.Errorf("%s: MinVideoSizeBytes = %d, want 0", label, sp.MinVideoSizeBytes)
			}
			if sp.UploadMeta != 0 {
				t.Errorf("%s: UploadMeta = %d, want 0", label, sp.UploadMeta)
			}
			if sp.DownloadMeta != 0 {
				t.Errorf("%s: DownloadMeta = %d, want 0", label, sp.DownloadMeta)
			}
			if sp.DeleteDir != 0 {
				t.Errorf("%s: DeleteDir = %d, want 0", label, sp.DeleteDir)
			}
			if sp.CheckMetaMtime != 0 {
				t.Errorf("%s: CheckMetaMtime = %d, want 0", label, sp.CheckMetaMtime)
			}
			if sp.AddPath != 1 {
				t.Errorf("%s: AddPath = %d, want 1", label, sp.AddPath)
			}
		}

		assertSixZeroFields("in-memory returned struct", created)

		var reloaded SyncPath
		if err := conn.First(&reloaded, created.ID).Error; err != nil {
			t.Fatalf("reload sync_path failed: %v", err)
		}
		assertSixZeroFields("reloaded from DB", &reloaded)

		if reloaded.GetUploadMeta() != 0 {
			t.Errorf("GetUploadMeta() = %d, want 0 (must not inherit global 2)", reloaded.GetUploadMeta())
		}
		if reloaded.GetDownloadMeta() != 0 {
			t.Errorf("GetDownloadMeta() = %d, want 0", reloaded.GetDownloadMeta())
		}
		if reloaded.GetDeleteDir() != 0 {
			t.Errorf("GetDeleteDir() = %d, want 0 (must not inherit global 1)", reloaded.GetDeleteDir())
		}
		if reloaded.GetMinVideoSizeBytes() != 0 {
			t.Errorf("GetMinVideoSizeBytes() = %d, want 0 (must not inherit global 100MiB)", reloaded.GetMinVideoSizeBytes())
		}
		if reloaded.GetCheckMetaMtime() != 0 {
			t.Errorf("GetCheckMetaMtime() = %d, want 0", reloaded.GetCheckMetaMtime())
		}
		if reloaded.GetAddPath() != 1 {
			t.Errorf("GetAddPath() = %d, want 1", reloaded.GetAddPath())
		}
	})

	t.Run("explicit_minus_one_inherits_global", func(t *testing.T) {
		input := SyncPathWriteInput{
			SourceType:   SourceTypeLocal,
			AccountID:    0,
			BaseCid:      "inherit-all-cid",
			LocalPath:    filepath.Join(t.TempDir(), "strm-inherit"),
			RemotePath:   "/media/inherit",
			CustomConfig: false,
		}
		var created *SyncPath
		if err := conn.Transaction(func(tx *gorm.DB) error {
			var err error
			created, err = CreateSyncPathWithDB(tx, input)
			return err
		}); err != nil {
			t.Fatalf("CreateSyncPathWithDB failed: %v", err)
		}

		var reloaded SyncPath
		if err := conn.First(&reloaded, created.ID).Error; err != nil {
			t.Fatalf("reload sync_path failed: %v", err)
		}
		if reloaded.LocalProxy != -1 || reloaded.MinVideoSizeBytes != -1 || reloaded.UploadMeta != -1 ||
			reloaded.DownloadMeta != -1 || reloaded.DeleteDir != -1 || reloaded.CheckMetaMtime != -1 || reloaded.AddPath != -1 {
			t.Fatalf("expected all -1 inheritance columns, got %+v", reloaded.SyncPathStrm)
		}
		if reloaded.GetUploadMeta() != 2 || reloaded.GetDownloadMeta() != 1 || reloaded.GetDeleteDir() != 1 ||
			reloaded.GetMinVideoSizeBytes() != 100*1024*1024 || reloaded.GetCheckMetaMtime() != 1 || reloaded.GetAddPath() != 3 {
			t.Fatalf("expected getters to inherit global defaults, got upload=%d download=%d deleteDir=%d minSize=%d checkMtime=%d addPath=%d",
				reloaded.GetUploadMeta(), reloaded.GetDownloadMeta(), reloaded.GetDeleteDir(),
				reloaded.GetMinVideoSizeBytes(), reloaded.GetCheckMetaMtime(), reloaded.GetAddPath())
		}
	})

	t.Run("mixed_zero_and_inherit_values", func(t *testing.T) {
		input := SyncPathWriteInput{
			SourceType:   SourceTypeLocal,
			AccountID:    0,
			BaseCid:      "mixed-cid",
			LocalPath:    filepath.Join(t.TempDir(), "strm-mixed"),
			RemotePath:   "/media/mixed",
			CustomConfig: true,
			Setting: SettingStrm{
				LocalProxy:        0,
				MinVideoSizeBytes: -1,
				UploadMeta:        0,
				DownloadMeta:      1,
				DeleteDir:         -1,
				AddPath:           2,
				CheckMetaMtime:    0,
			},
		}
		var created *SyncPath
		if err := conn.Transaction(func(tx *gorm.DB) error {
			var err error
			created, err = CreateSyncPathWithDB(tx, input)
			return err
		}); err != nil {
			t.Fatalf("CreateSyncPathWithDB failed: %v", err)
		}

		var reloaded SyncPath
		if err := conn.First(&reloaded, created.ID).Error; err != nil {
			t.Fatalf("reload sync_path failed: %v", err)
		}
		if reloaded.LocalProxy != 0 || reloaded.MinVideoSizeBytes != -1 || reloaded.UploadMeta != 0 ||
			reloaded.DownloadMeta != 1 || reloaded.DeleteDir != -1 || reloaded.AddPath != 2 || reloaded.CheckMetaMtime != 0 {
			t.Fatalf("mixed values mismatch after reload: %+v", reloaded.SyncPathStrm)
		}
	})
}

func TestCreateSyncPathPreservesExplicitZeroValuesSQLite(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "syncpath-zero.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	oldDB := db.Db
	db.Db = conn
	t.Cleanup(func() {
		db.Db = oldDB
		_ = sqlDB.Close()
	})

	assertSyncPathZeroValuePreservation(t, conn)
}

func TestSaveDirectoryUploadRuleCreatePreservesExplicitFalseValues(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "dir-upload-zero.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	oldDB := db.Db
	db.Db = conn
	t.Cleanup(func() {
		db.Db = oldDB
		_ = sqlDB.Close()
	})
	if err := conn.AutoMigrate(&Account{}, &SyncPath{}, &DirectoryUploadRule{}); err != nil {
		t.Fatal(err)
	}

	account := &Account{Name: "acct-115", SourceType: SourceType115}
	if err := conn.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	monitorDir := filepath.Join(t.TempDir(), "monitor")
	strmDir := filepath.Join(t.TempDir(), "strm")
	rule := &DirectoryUploadRule{
		Name:                     "explicit-false-rule",
		Enabled:                  false,
		AccountId:                account.ID,
		SourceType:               SourceType115,
		MonitorPath:              monitorDir,
		LocalStrmPath:            strmDir,
		RemoteRootPath:           "/Movies",
		RemoteRootId:             "cid-movies",
		StrmEnabled:              false,
		RefreshMediaServers:      false,
		UploadMetadata:           false,
		DeleteSourceAfterSuccess: false,
	}
	if err := SaveDirectoryUploadRule(rule); err != nil {
		t.Fatalf("SaveDirectoryUploadRule failed: %v", err)
	}
	if rule.ID == 0 {
		t.Fatal("expected rule ID to be populated")
	}
	if rule.Enabled || rule.StrmEnabled || rule.RefreshMediaServers {
		t.Fatalf("in-memory rule lost explicit false values: enabled=%v strm=%v refresh=%v",
			rule.Enabled, rule.StrmEnabled, rule.RefreshMediaServers)
	}

	var reloaded DirectoryUploadRule
	if err := conn.First(&reloaded, rule.ID).Error; err != nil {
		t.Fatalf("reload rule failed: %v", err)
	}
	if reloaded.Enabled || reloaded.StrmEnabled || reloaded.RefreshMediaServers {
		t.Fatalf("reloaded rule lost explicit false values: enabled=%v strm=%v refresh=%v",
			reloaded.Enabled, reloaded.StrmEnabled, reloaded.RefreshMediaServers)
	}
}
