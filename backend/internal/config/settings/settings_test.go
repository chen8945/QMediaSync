package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"reflect"
	"sync"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestSyncPathRegexInheritanceViaConfigRuntime(t *testing.T) {
	originalSettings := SettingsGlobal
	t.Cleanup(func() {
		SettingsGlobal = originalSettings
		configruntime.Reset()
	})
	RegisterModelHooks()
	SettingsGlobal = &models.Settings{
		SettingStrm: models.SettingStrm{
			ExcludeNameRegexArr: []string{"(?i)global"},
		},
	}
	PublishSettingsSnapshot(*SettingsGlobal)
	path := &models.SyncPath{CustomConfig: true, SyncPathStrm: models.SyncPathStrm(models.GetStrmSettingDefault())}
	if got := path.GetExcludeNameRegexArr(); !reflect.DeepEqual(got, []string{"(?i)global"}) {
		t.Fatalf("空自定义列表应继承全局，实际为 %q", got)
	}
	path.ExcludeNameRegexArr = []string{"^Custom$"}
	if got := path.GetExcludeNameRegexArr(); !reflect.DeepEqual(got, []string{"^Custom$"}) {
		t.Fatalf("非空自定义列表应覆盖全局，实际为 %q", got)
	}
}

func TestStrmSnapshotOwnsMutableLists(t *testing.T) {
	s := &models.Settings{
		MultiPlaybackEnabled: 1,
		SettingStrm: models.SettingStrm{
			VideoExtArr:         []string{".mkv"},
			MetaExtArr:          []string{".nfo"},
			ExcludeNameArr:      []string{"sample"},
			ExcludeNameRegexArr: []string{"^sample$"},
		},
	}
	snapshot, enabled := StrmSnapshotOf(s)
	if enabled != 1 {
		t.Fatal("快照未保留多端播放开关")
	}
	for _, pair := range []struct{ snapshot, original []string }{
		{snapshot.VideoExtArr, s.VideoExtArr},
		{snapshot.MetaExtArr, s.MetaExtArr},
		{snapshot.ExcludeNameArr, s.ExcludeNameArr},
		{snapshot.ExcludeNameRegexArr, s.ExcludeNameRegexArr},
	} {
		original := pair.original[0]
		pair.snapshot[0] = "changed"
		if pair.original[0] != original {
			t.Fatal("快照列表不能与运行时设置共用可变存储")
		}
	}
}

func TestPlaybackSettingsConcurrentSaveReloadAndSnapshot(t *testing.T) {
	originalDB, originalSettings, originalLogger := db.Db, SettingsGlobal, helpers.AppLogger
	originalPlayback := playbackSettings.Load()
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		db.Db, SettingsGlobal, helpers.AppLogger = originalDB, originalSettings, originalLogger
		playbackSettings.Store(originalPlayback)
		_ = sqlDB.Close()
	})
	db.Db = testDB
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	if err := db.Db.AutoMigrate(&models.Settings{}); err != nil {
		t.Fatal(err)
	}
	SettingsGlobal = &models.Settings{}
	if err := db.Db.Create(SettingsGlobal).Error; err != nil {
		t.Fatal(err)
	}
	config := func(enabled int) models.SettingStrm {
		return models.SettingStrm{
			LocalProxy: enabled, Cron: fmt.Sprintf("%d * * * *", enabled), StrmBaseUrl: "http://qms.local",
			VideoExtArr: []string{".mkv"}, MetaExtArr: []string{".nfo"},
			ExcludeNameArr: []string{fmt.Sprint(enabled)}, ExcludeNameRegexArr: []string{fmt.Sprintf("^%d$", enabled)},
		}
	}
	if !UpdateStrm(config(0), 0) {
		t.Fatal("初始化 STRM 设置失败")
	}
	LoadSettings()
	if err := StartSettingsRuntime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = StopSettingsRuntime(context.Background()) })
	// 拒绝线程更新，以覆盖其全结构复制和失败解锁，不启动无关下载队列。
	if err := db.Db.Exec(`CREATE TRIGGER fail_threads BEFORE UPDATE OF upload_threads ON settings BEGIN SELECT RAISE(ABORT, 'test write failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errs := make(chan error, 5)
	var workers sync.WaitGroup
	workers.Go(func() {
		<-start
		for i := range 80 {
			flag := i % 2
			if !UpdateStrm(config(flag), flag, &flag) {
				errs <- fmt.Errorf("第 %d 次保存失败", i)
				return
			}
		}
	})
	workers.Go(func() {
		<-start
		for range 80 {
			LoadSettings()
		}
	})
	workers.Go(func() {
		<-start
		for range 40 {
			if _, err := SaveThreadSettings(context.Background(), ThreadSettingsUpdate{}); err == nil {
				errs <- fmt.Errorf("线程写入失败不应返回成功")
				return
			}
		}
	})
	for range 2 {
		workers.Go(func() {
			<-start
			for range 400 {
				current := GetPlaybackSettingsSnapshot()
				if current.Generation == 0 || (current.LocalProxy == 1) != current.MultiPlaybackEnabled || current.MultiPlaybackEnabled != current.PreloadEnabled {
					errs <- fmt.Errorf("播放快照混合了不同代际：%+v", current)
					return
				}
				proxy, enabled := GetPlaybackSettings()
				if (proxy == 1) != enabled {
					errs <- fmt.Errorf("播放配置混合了不同次发布：proxy=%d, enabled=%t", proxy, enabled)
					return
				}
				strm, flag := StrmSnapshot()
				if strm.LocalProxy != flag || strm.Cron != fmt.Sprintf("%d * * * *", flag) ||
					len(strm.ExcludeNameArr) != 1 || strm.ExcludeNameArr[0] != fmt.Sprint(flag) {
					errs <- fmt.Errorf("STRM 快照混合了不同次发布")
					return
				}
				if _, err := json.Marshal(strm.ToMap(false, true)); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	close(start)
	workers.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	proxy, enabled := GetPlaybackSettings()
	if proxy != 1 || !enabled {
		t.Fatal("并发重载覆盖了最后一次成功保存")
	}
}
