package backup

import (
	"context"
	"errors"
	"sync"
	"testing"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	notificationmanager "qmediasync/internal/notification/manager"
)

func TestRestoreSettingsDrainTimeoutKeepsMaintenanceAndData(t *testing.T) {
	database, observer := setupRestoreMaintenanceTest(t)
	if err := database.AutoMigrate(&models.MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	configsettings.StartMediaLibrarySettingsRuntime()
	defer configsettings.StopMediaLibrarySettingsRuntime(context.Background())
	applying, release := make(chan struct{}), make(chan struct{})
	finishApply := sync.OnceFunc(func() { close(release) })
	finished := make(chan error, 1)
	var saves sync.WaitGroup
	defer func() { finishApply(); saves.Wait() }()
	saves.Go(func() {
		_, err := configsettings.SaveMediaLibrarySettings(context.Background(), models.MediaServerEmby,
			configsettings.MediaLibrarySettingsChange{Values: models.MediaServerConfig{ServerURL: "http://saved.invalid", APIKey: "key"}}, nil,
			func(context.Context, *models.MediaServerConfig) []string {
				close(applying)
				<-release
				return nil
			})
		finished <- err
	})
	<-applying
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	maintenance, err := beginRestoreMaintenanceRuntime(ctx)
	if maintenance != nil || !errors.Is(err, context.Canceled) || !db.IsMaintenance(database) {
		t.Fatalf("settings drain failure reopened maintenance: permit=%v err=%v", maintenance, err)
	}
	if release, accepted := db.AcquireRuntimeRequest(); accepted {
		release()
		t.Fatal("settings drain failure reopened HTTP admission")
	}
	var item backupTestItem
	if err := observer.First(&item, 1).Error; err != nil || item.Name != "before" {
		t.Fatalf("settings drain failure changed restore data: %+v %v", item, err)
	}
	finishApply()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestRestoreControlStopsBeforeSQLGate(t *testing.T) {
	database, _ := setupRestoreMaintenanceTest(t)
	old := notificationmanager.GlobalEnhancedNotificationManager
	defer func() { notificationmanager.GlobalEnhancedNotificationManager = old }()
	stopped := false
	notificationmanager.GlobalEnhancedNotificationManager = notificationmanager.NewEnhancedNotificationManager(database, nil, notificationmanager.ChannelFactory{StopControl: func(ctx context.Context) error {
		if db.IsMaintenance(database) {
			t.Error("SQL 门禁先于控制停收关闭")
		}
		var item backupTestItem
		if err := database.WithContext(ctx).First(&item, 1).Error; err != nil {
			return err
		}
		stopped = true
		return nil
	}})
	maintenance, err := beginRestoreMaintenanceRuntime(t.Context())
	if err != nil || maintenance == nil || !stopped || !db.IsMaintenance(database) {
		t.Fatalf("维护顺序错误：permit=%v stopped=%v err=%v", maintenance, stopped, err)
	}
}

func TestRestoreControlTimeoutKeepsMaintenance(t *testing.T) {
	database, observer := setupRestoreMaintenanceTest(t)
	old := notificationmanager.GlobalEnhancedNotificationManager
	defer func() { notificationmanager.GlobalEnhancedNotificationManager = old }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	notificationmanager.GlobalEnhancedNotificationManager = notificationmanager.NewEnhancedNotificationManager(database, nil, notificationmanager.ChannelFactory{StopControl: func(ctx context.Context) error { cancel(); return ctx.Err() }})
	pauseTasks = func(context.Context) error { t.Error("控制未排空时继续恢复"); return nil }
	maintenance, err := beginRestoreMaintenanceRuntime(ctx)
	if maintenance != nil || !errors.Is(err, context.Canceled) || !db.IsMaintenance(database) {
		t.Fatalf("超时后错误放行：permit=%v err=%v", maintenance, err)
	}
	if release, accepted := db.AcquireRuntimeRequest(); accepted {
		release()
		t.Fatal("超时后重开 HTTP 入口")
	}
	var item backupTestItem
	if err := observer.First(&item, 1).Error; err != nil || item.Name != "before" {
		t.Fatal("停止失败修改了待恢复数据", err)
	}
}
