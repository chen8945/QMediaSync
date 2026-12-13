package syncstrm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestGenerationBatchConfigBoundary(t *testing.T) {
	account, first := setupStrmGenerationServiceTestDB(t)
	if err := db.Db.Model(first).Update("strm_base_url", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(configsettings.SettingsGlobal).Update("strm_base_url", "http://old-global").Error; err != nil {
		t.Fatal(err)
	}
	second := *first
	second.ID = 0
	second.BaseCid = "second"
	second.LocalPath = t.TempDir()
	second.StrmBaseUrl = "http://old-directory"
	if err := db.Db.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	enqueue := func(path *models.SyncPath, n int) {
		t.Helper()
		_, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{Source: models.StrmGenerationSourceUploadCompleted, TaskType: models.StrmGenerationTaskTypeFile, SyncPathId: path.ID, AccountId: account.ID, FileSize: 1024, Mtime: 1, Sha1: "test-sha", FileId: fmt.Sprint(n), ParentId: path.BaseCid, PickCode: fmt.Sprint(n), Path: "/remote", FileName: fmt.Sprintf("movie%d.mkv", n)})
		if err != nil {
			t.Fatal(err)
		}
	}
	enqueue(first, 1)
	enqueue(first, 2)
	enqueue(&second, 3)
	service := NewStrmGenerationService()
	service.detailByFileID = func(context.Context, *SyncStrm, string) (*SyncFileCache, error) {
		t.Fatal("完整夹具不应请求网盘")
		return nil, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) { return true, nil }
	var urls []string
	original := service.processStrmFile
	service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		urls = append(urls, syncer.Config.StrmBaseUrl)
		if len(urls) == 1 {
			if err := db.Db.Model(configsettings.SettingsGlobal).Update("strm_base_url", "http://new-global").Error; err != nil {
				return err
			}
			if err := db.Db.Model(&second).Update("strm_base_url", "http://new-directory").Error; err != nil {
				return err
			}
		}
		if err := original(syncer, file); err != nil {
			return err
		}
		data, err := os.ReadFile(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath))
		if err != nil {
			return err
		}
		if !strings.HasPrefix(string(data), syncer.Config.StrmBaseUrl) {
			t.Fatalf("STRM 内容未使用本项配置：%s", data)
		}
		return nil
	}
	settingsQueries := 0
	if err := db.Db.Callback().Query().After("gorm:query").Register("count_batch_settings", func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			settingsQueries++
		}
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); err != nil || n != 3 {
		t.Fatalf("first batch: %d %v", n, err)
	}
	if settingsQueries != 1 {
		t.Fatalf("配置查询 = %d，期望每批一次", settingsQueries)
	}
	enqueue(first, 4)
	enqueue(&second, 5)
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); err != nil || n != 2 {
		t.Fatalf("second batch: %d %v", n, err)
	}
	want := "http://old-global,http://old-global,http://old-directory,http://new-global,http://new-directory"
	if strings.Join(urls, ",") != want {
		var tasks []models.StrmGenerationTask
		db.Db.Find(&tasks)
		t.Fatalf("批次配置：%v tasks=%+v", urls, tasks)
	}
	if settingsQueries != 2 {
		t.Fatalf("两批配置查询 = %d", settingsQueries)
	}
}

func TestGenerationConfigInheritanceAndIsolation(t *testing.T) {
	defaults := models.SettingStrm{StrmBaseUrl: "global", DownloadMeta: 1, UploadMeta: 2, DeleteDir: 1, CheckMetaMtime: 1, AddPath: 3, MinVideoSizeBytes: 42 * 1024 * 1024, VideoExtArr: []string{".mkv"}, MetaExtArr: []string{".nfo"}, ExcludeNameArr: []string{"skip"}, ExcludeNameRegexArr: []string{"^skip"}}
	path := &models.SyncPath{SyncPathStrm: models.SyncPathStrm(models.GetStrmSettingDefault()), SourceType: models.SourceTypeOpenList}
	config := configFromSyncPathDefaults(path, defaults)
	if config.StrmBaseUrl != "" || config.MinVideoSizeBytes != 42*1024*1024 || config.EnableDownloadMeta != 1 || !config.DelEmptyLocalDir || config.StrmUrlNeedPath != 3 || config.CheckMetaMtime != 1 || config.NetNotFoundFileAction != 2 {
		t.Fatalf("继承错误：%+v", config)
	}
	path.StrmBaseUrl = "custom"
	path.MinVideoSizeBytes = 0
	path.VideoExtArr = []string{".mp4"}
	custom := configFromSyncPathDefaults(path, defaults)
	if custom.StrmBaseUrl != "custom" || custom.MinVideoSizeBytes != 0 || custom.VideoExt[0] != ".mp4" {
		t.Fatalf("自定义错误：%+v", custom)
	}
	custom.VideoExt[0] = "changed"
	config.MetaExt[0] = "changed"
	if path.VideoExtArr[0] != ".mp4" || defaults.MetaExtArr[0] != ".nfo" {
		t.Fatal("配置数组被共享")
	}
	configs := generationConfigs{{models.SourceType115, 1, 1}: config}
	service := NewStrmGenerationService()
	for _, key := range []generationConfigKey{{models.SourceTypeOpenList, 1, 1}, {models.SourceType115, 2, 1}, {models.SourceType115, 1, 2}} {
		path.SourceType, path.AccountId, path.ID = key.source, key.accountID, key.syncPathID
		if _, err := service.buildGenerationSyncer(path, &models.Account{}, configs); err == nil {
			t.Fatal("不同来源、账号或目录共享了配置")
		}
	}
}

func TestGenerationConfigFinalizingAndCancellation(t *testing.T) {
	_, path := setupStrmGenerationServiceTestDB(t)
	queries := 0
	if err := db.Db.Callback().Query().After("gorm:query").Register("count_config_queries", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatal(err)
	}
	tasks := []*models.StrmGenerationTask{{SyncPathId: path.ID, Status: models.StrmGenerationStatusFinalizing}}
	if _, err := prepareGenerationConfigs(t.Context(), tasks); err != nil || queries != 0 {
		t.Fatalf("finalizing: queries=%d err=%v", queries, err)
	}
	tasks[0].Status = models.StrmGenerationStatusPending
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := prepareGenerationConfigs(ctx, tasks); err != context.Canceled || queries != 0 {
		t.Fatalf("cancel: queries=%d err=%v", queries, err)
	}
	config := SyncStrmConfig{VideoExt: []string{".mkv"}, MetaExt: []string{".nfo"}, ExcludeNames: []string{"skip"}, ExcludeNameRegexes: []string{"^skip"}}
	clone := cloneGenerationConfig(config)
	clone.VideoExt[0], clone.MetaExt[0], clone.ExcludeNames[0], clone.ExcludeNameRegexes[0] = "x", "x", "x", "x"
	if config.VideoExt[0] != ".mkv" || config.MetaExt[0] != ".nfo" || config.ExcludeNames[0] != "skip" || config.ExcludeNameRegexes[0] != "^skip" {
		t.Fatal("不同任务共享可变配置数组")
	}
}

func TestConfigFromDirectoryUploadRuleNonCustomHonorsSizeAndPathMode(t *testing.T) {
	defaults := models.SettingStrm{
		StrmBaseUrl:         "http://global.local:12333",
		MinVideoSizeBytes:   100 * 1024 * 1024,
		AddPath:             1,
		VideoExtArr:         []string{".mkv", ".mp4"},
		MetaExtArr:          []string{".nfo"},
		ExcludeNameArr:      []string{"sample"},
		ExcludeNameRegexArr: []string{"^tmp"},
	}

	var zeroBytes int64
	rule := &models.DirectoryUploadRule{
		SourceType:        models.SourceType115,
		CustomStrmConfig:  false,
		MinVideoSizeBytes: &zeroBytes,
		StrmUrlPathMode:   2,
	}
	cfg := configFromDirectoryUploadRule(rule, defaults)
	if cfg.MinVideoSizeBytes != 0 {
		t.Fatalf("非自定义独立规则 min_video_size_bytes=0 未生效：got=%d want=0", cfg.MinVideoSizeBytes)
	}
	if cfg.StrmUrlNeedPath != 2 {
		t.Fatalf("非自定义独立规则 strm_url_path_mode=2 未生效：got=%d want=2", cfg.StrmUrlNeedPath)
	}
	if cfg.StrmBaseUrl != "http://global.local:12333" || !slices.Equal(cfg.VideoExt, []string{".mkv", ".mp4"}) {
		t.Fatalf("非自定义独立规则未继承其余全局默认值：%+v", cfg)
	}

	// 未显式指定（nil / -1）时继承全局默认。
	var inheritBytes int64 = -1
	inheritRule := &models.DirectoryUploadRule{
		SourceType:        models.SourceType115,
		CustomStrmConfig:  false,
		MinVideoSizeBytes: &inheritBytes,
		StrmUrlPathMode:   -1,
	}
	inherited := configFromDirectoryUploadRule(inheritRule, defaults)
	if inherited.MinVideoSizeBytes != 100*1024*1024 || inherited.StrmUrlNeedPath != 1 {
		t.Fatalf("继承全局默认失败：minSize=%d addPath=%d", inherited.MinVideoSizeBytes, inherited.StrmUrlNeedPath)
	}
}

func TestConfigFromBoundDirectoryUploadRuleOverridesSyncPathDefaults(t *testing.T) {
	defaults := models.SettingStrm{
		StrmBaseUrl:         "http://global.local:12333",
		MinVideoSizeBytes:   5 * 1024 * 1024,
		AddPath:             1,
		VideoExtArr:         []string{".mkv"},
		MetaExtArr:          []string{".nfo"},
		ExcludeNameArr:      []string{"global-skip"},
		ExcludeNameRegexArr: []string{"^global"},
	}
	syncPath := &models.SyncPath{
		SourceType:   models.SourceType115,
		CustomConfig: true,
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl:         "http://syncpath.local:12333",
			MinVideoSizeBytes:   10 * 1024 * 1024,
			AddPath:             1,
			DownloadMeta:        1,
			UploadMeta:          1,
			DeleteDir:           0,
			CheckMetaMtime:      1,
			VideoExtArr:         []string{".mkv", ".mp4"},
			MetaExtArr:          []string{".nfo"},
			ExcludeNameArr:      []string{"sample"},
			ExcludeNameRegexArr: []string{"^tmp"},
		},
	}

	var size50MiB int64 = 50 * 1024 * 1024
	// 1. CustomStrmConfig=false 时仍应用显式 MinVideoSizeBytes，其余字段继承 SyncPath。
	sizeOnlyRule := &models.DirectoryUploadRule{
		CustomStrmConfig:       false,
		MinVideoSizeBytes:      &size50MiB,
		StrmBaseURL:            "http://should-ignore.local",
		StrmUrlPathMode:        3,
		VideoExtsJSON:          `[".ts"]`,
		MetaExtsJSON:           `[".srt"]`,
		ExcludeNamesJSON:       `["trailer"]`,
		ExcludeNameRegexesJSON: `["^preview"]`,
	}
	sizeOnlyCfg := configFromBoundDirectoryUploadRule(syncPath, sizeOnlyRule, defaults)
	if sizeOnlyCfg.MinVideoSizeBytes != size50MiB {
		t.Fatalf("绑定规则 min_video_size_bytes=50MiB 未覆盖 SyncPath：got=%d", sizeOnlyCfg.MinVideoSizeBytes)
	}
	if sizeOnlyCfg.StrmBaseUrl != "http://syncpath.local:12333" || sizeOnlyCfg.StrmUrlNeedPath != 1 ||
		!slices.Equal(sizeOnlyCfg.VideoExt, []string{".mkv", ".mp4"}) ||
		!slices.Equal(sizeOnlyCfg.MetaExt, []string{".nfo"}) ||
		!slices.Equal(sizeOnlyCfg.ExcludeNames, []string{"sample"}) ||
		!slices.Equal(sizeOnlyCfg.ExcludeNameRegexes, []string{"^tmp"}) {
		t.Fatalf("非自定义绑定规则误覆盖了其他 STRM 字段：%+v", sizeOnlyCfg)
	}

	// 2. CustomStrmConfig=true 时应用规则级全部显式 STRM 覆盖字段且不修改 SyncPath 原数组。
	customRule := &models.DirectoryUploadRule{
		CustomStrmConfig:       true,
		MinVideoSizeBytes:      &size50MiB,
		StrmBaseURL:            "http://rule-custom.local:9999",
		StrmUrlPathMode:        3,
		VideoExtsJSON:          `[".ts",".m2ts"]`,
		MetaExtsJSON:           `[".srt",".ass"]`,
		ExcludeNamesJSON:       `["trailer"]`,
		ExcludeNameRegexesJSON: `["^preview"]`,
	}
	customCfg := configFromBoundDirectoryUploadRule(syncPath, customRule, defaults)
	if customCfg.MinVideoSizeBytes != size50MiB ||
		customCfg.StrmBaseUrl != "http://rule-custom.local:9999" ||
		customCfg.StrmUrlNeedPath != 3 ||
		!slices.Equal(customCfg.VideoExt, []string{".ts", ".m2ts"}) ||
		!slices.Equal(customCfg.MetaExt, []string{".srt", ".ass"}) ||
		!slices.Equal(customCfg.ExcludeNames, []string{"trailer"}) ||
		!slices.Equal(customCfg.ExcludeNameRegexes, []string{"^preview"}) {
		t.Fatalf("自定义绑定规则未完整覆盖 STRM 配置：%+v", customCfg)
	}
	if !slices.Equal(syncPath.VideoExtArr, []string{".mkv", ".mp4"}) {
		t.Fatal("规则覆盖修改了 SyncPath 原切片")
	}

	// 3. CustomStrmConfig=true 但字段留空 / -1 / nil 时回退继承 SyncPath 默认。
	emptyCustom := &models.DirectoryUploadRule{
		CustomStrmConfig: true,
		StrmUrlPathMode:  -1,
	}
	fallbackCfg := configFromBoundDirectoryUploadRule(syncPath, emptyCustom, defaults)
	if fallbackCfg.MinVideoSizeBytes != 10*1024*1024 || fallbackCfg.StrmBaseUrl != "http://syncpath.local:12333" || fallbackCfg.StrmUrlNeedPath != 1 {
		t.Fatalf("空自定义绑定规则未回退 SyncPath 默认值：%+v", fallbackCfg)
	}
}

func TestDirectoryUploadRuleGenerationOverridesEndToEnd(t *testing.T) {
	configruntime.Reset()
	t.Cleanup(configruntime.Reset)
	account, syncPath := setupPipelineConcurrentTestDB(t)
	if err := db.Db.Model(configsettings.SettingsGlobal).Updates(map[string]any{
		"min_video_size_bytes": 100 * 1024 * 1024,
		"strm_url_path_mode":   1,
		"strm_base_url":        "http://global.local:12333",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(syncPath).Updates(map[string]any{
		"min_video_size_bytes": 0,
		"strm_url_path_mode":   1,
		"strm_base_url":        "http://syncpath.local:12333",
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 独立（未绑定）规则：custom_strm_config=false, min_video_size_bytes=0, strm_url_path_mode=2。
	unboundOut := t.TempDir()
	var zeroBytes int64
	unboundRule := &models.DirectoryUploadRule{
		AccountId:           account.ID,
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      "/remote/unbound",
		RemoteRootId:        "cid-unbound",
		StrmEnabled:         true,
		LocalStrmPath:       unboundOut,
		CustomStrmConfig:    false,
		MinVideoSizeBytes:   &zeroBytes,
		StrmUrlPathMode:     2,
		RefreshMediaServers: false,
	}
	if err := db.Db.Select("*").Create(unboundRule).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(unboundRule).Updates(map[string]any{
		"custom_strm_config":    false,
		"refresh_media_servers": false,
	}).Error; err != nil {
		t.Fatal(err)
	}

	service := NewStrmGenerationService()
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	unboundRes, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceUploadCompleted,
			TaskType:              models.StrmGenerationTaskTypeFile,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(unboundRule.ID),
			AccountId:             account.ID,
			FileId:                "unbound-1",
			ParentId:              "cid-unbound",
			PickCode:              "pick-unbound-1",
			Path:                  "/remote/unbound/sub",
			FileName:              "small.mkv",
			FileSize:              1024, // 远小于全局 100 MiB，但规则 min_video_size_bytes=0 应放行
			Sha1:                  "sha-unbound-1",
			Mtime:                 1700005000_000,
		},
	})
	if err != nil || unboundRes.SkipReason != "" || !unboundRes.Changed {
		t.Fatalf("未绑定规则 min_video_size_bytes=0 未放行小视频：res=%+v err=%v", unboundRes, err)
	}
	unboundStrmBytes, err := os.ReadFile(filepath.Join(unboundOut, "remote", "unbound", "sub", "small.strm"))
	if err != nil {
		t.Fatalf("读取未绑定 STRM 文件失败：%v", err)
	}
	unboundContent := strings.TrimSpace(string(unboundStrmBytes))
	if !strings.Contains(unboundContent, "path=small.mkv") || strings.Contains(unboundContent, "sub") {
		t.Fatalf("未绑定规则 strm_url_path_mode=2 未生效：content=%q", unboundContent)
	}

	// 2. 绑定规则：min_video_size_bytes=50MiB 过滤 10 MiB 视频；custom_strm_config=true 覆盖 StrmBaseURL 与 StrmUrlPathMode=3。
	var size50MiB int64 = 50 * 1024 * 1024
	boundRule := &models.DirectoryUploadRule{
		SyncPathId:          models.UintPtr(syncPath.ID),
		AccountId:           account.ID,
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      "/remote",
		RemoteRootId:        "root-115",
		StrmEnabled:         true,
		LocalStrmPath:       syncPath.LocalPath,
		CustomStrmConfig:    true,
		StrmBaseURL:         "http://rule-override.local:9999",
		StrmUrlPathMode:     3,
		MinVideoSizeBytes:   &size50MiB,
		RefreshMediaServers: false,
	}
	if err := db.Db.Select("*").Create(boundRule).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(boundRule).Update("refresh_media_servers", false).Error; err != nil {
		t.Fatal(err)
	}

	// 2a. 10 MiB 视频被绑定规则 min_video_size_bytes=50MiB 跳过（即使 SyncPath 的 min_video_size_bytes=0）。
	skippedRes, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceUploadCompleted,
			TaskType:              models.StrmGenerationTaskTypeFile,
			SyncPathId:            syncPath.ID,
			DirectoryUploadRuleId: models.UintPtr(boundRule.ID),
			AccountId:             account.ID,
			FileId:                "bound-small-1",
			ParentId:              "root-115",
			PickCode:              "pick-bound-small",
			Path:                  "/remote",
			FileName:              "too_small.mkv",
			FileSize:              10 * 1024 * 1024,
			Sha1:                  "sha-bound-small",
			Mtime:                 1700005001_000,
		},
	})
	if err != nil || skippedRes.SkipReason == "" {
		t.Fatalf("绑定规则 min_video_size_bytes=50MiB 应跳过 10MiB 视频：res=%+v err=%v", skippedRes, err)
	}

	// 2b. 60 MiB 视频通过门槛，生成的 STRM 使用绑定规则自定义 StrmBaseURL 与 StrmUrlPathMode=3。
	okRes, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceUploadCompleted,
			TaskType:              models.StrmGenerationTaskTypeFile,
			SyncPathId:            syncPath.ID,
			DirectoryUploadRuleId: models.UintPtr(boundRule.ID),
			AccountId:             account.ID,
			FileId:                "bound-big-1",
			ParentId:              "root-115",
			PickCode:              "pick-bound-big",
			Path:                  "/remote/movies",
			FileName:              "big_movie.mkv",
			FileSize:              60 * 1024 * 1024,
			Sha1:                  "sha-bound-big",
			Mtime:                 1700005002_000,
		},
	})
	if err != nil || okRes.SkipReason != "" || !okRes.Changed || okRes.SyncFile == nil {
		t.Fatalf("绑定规则 60MiB 视频生成失败：res=%+v err=%v", okRes, err)
	}
	boundStrmBytes, err := os.ReadFile(okRes.SyncFile.LocalFilePath)
	if err != nil {
		t.Fatalf("读取绑定 STRM 文件失败：%v", err)
	}
	boundContent := strings.TrimSpace(string(boundStrmBytes))
	if !strings.HasPrefix(boundContent, "http://rule-override.local:9999/") || strings.Contains(boundContent, "big_movie.mkv") {
		t.Fatalf("绑定规则自定义 StrmBaseURL/StrmUrlPathMode=3 未生效：content=%q", boundContent)
	}

	// 2c. GenerateDirect 同时传 SyncPathID 与 DirectoryUploadRuleID 时同样叠加绑定规则覆盖项。
	directRes, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID:            syncPath.ID,
		DirectoryUploadRuleID: models.UintPtr(boundRule.ID),
		File: &SyncFileCache{
			FileId:   "direct-bound-1",
			ParentId: "root-115",
			PickCode: "pick-direct-bound",
			Path:     "/remote/movies",
			FileName: "direct_big.mkv",
			FileSize: 60 * 1024 * 1024,
			Sha1:     "sha-direct-bound",
			MTime:    1700005003_000,
		},
	})
	if err != nil || directRes.Skipped || !strings.HasPrefix(directRes.StrmContent, "http://rule-override.local:9999/") || strings.Contains(directRes.StrmContent, "direct_big.mkv") {
		t.Fatalf("GenerateDirect 未叠加绑定规则覆盖项：res=%+v err=%v", directRes, err)
	}
}

func TestOpenListStrmBaseURLDoesNotInheritGlobalDefault(t *testing.T) {
	defaults := models.SettingStrm{
		StrmBaseUrl: "http://qms-proxy.local:12333",
		AddPath:     1,
	}

	// 1. 未绑定 OpenList 目录监控规则留空 StrmBaseURL 时，不继承全局 115/百度 StrmBaseUrl。
	for _, custom := range []bool{false, true} {
		blankRule := &models.DirectoryUploadRule{
			SourceType:       models.SourceTypeOpenList,
			CustomStrmConfig: custom,
			StrmBaseURL:      "   ",
		}
		cfg := configFromDirectoryUploadRule(blankRule, defaults)
		if cfg.StrmBaseUrl != "" {
			t.Fatalf("custom=%v OpenList 规则留空 StrmBaseURL 不应继承全局地址：got=%q", custom, cfg.StrmBaseUrl)
		}
		account := &models.Account{SourceType: models.SourceTypeOpenList, BaseUrl: "https://openlist.example.com"}
		content, err := NewStrmContentBuilder(models.SourceTypeOpenList, cfg.StrmBaseUrl, cfg.StrmUrlNeedPath, account).Build(&SyncFileCache{
			SourceType: models.SourceTypeOpenList,
			ParentId:   "/Movies",
			FileName:   "film.mkv",
		})
		if err != nil || !strings.HasPrefix(content, "https://openlist.example.com/d/") {
			t.Fatalf("custom=%v OpenList 应回退至账号 BaseUrl：content=%q err=%v", custom, content, err)
		}
	}

	// 2. 未绑定 OpenList 规则显式配置 StrmBaseURL 时保留裁剪后的自定义值。
	customRule := &models.DirectoryUploadRule{
		SourceType:       models.SourceTypeOpenList,
		CustomStrmConfig: true,
		StrmBaseURL:      "  https://cdn.openlist.local  ",
	}
	customCfg := configFromDirectoryUploadRule(customRule, defaults)
	if customCfg.StrmBaseUrl != "https://cdn.openlist.local" {
		t.Fatalf("OpenList 显式 StrmBaseURL 未生效：got=%q", customCfg.StrmBaseUrl)
	}

	// 3. 手动/临时 OpenList 目录同步（NewSyncStrmByPath）不继承全局 StrmBaseUrl。
	configruntime.Reset()
	t.Cleanup(configruntime.Reset)
	setupStrmExclusionTestDB(t)
	if err := db.Db.Model(configsettings.SettingsGlobal).Update("strm_base_url", "http://qms-proxy.local:12333").Error; err != nil {
		t.Fatal(err)
	}
	configsettings.LoadSettings()
	openListAccount := &models.Account{
		ID:         99,
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    "https://openlist.example.com",
	}
	s := NewSyncStrmByPath(openListAccount, "/Movies", "/Movies", t.TempDir(), false)
	if s == nil {
		t.Fatal("NewSyncStrmByPath 返回 nil")
	}
	t.Cleanup(func() {
		s.Cancel()
		if s.ownsLogger {
			s.Logger.Close()
		}
	})
	if s.Config.StrmBaseUrl != "" {
		t.Fatalf("手动 OpenList 同步不应继承全局 StrmBaseUrl：got=%q", s.Config.StrmBaseUrl)
	}
	content := s.SyncDriver.MakeStrmContent(&SyncFileCache{
		SourceType: models.SourceTypeOpenList,
		ParentId:   "/Movies",
		FileName:   "film.mkv",
	})
	if !strings.HasPrefix(content, "https://openlist.example.com/d/") {
		t.Fatalf("手动 OpenList 同步 STRM 未回退账号 BaseUrl：content=%q", content)
	}
}
