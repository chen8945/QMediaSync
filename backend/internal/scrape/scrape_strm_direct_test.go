package scrape

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	syncstrm "qmediasync/internal/strm/sync"
)

func setupScrapeStrmDirectTestDB(t *testing.T) {
	t.Helper()
	setupTemporarySyncRecordTestDB(t)
	sqlDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	previousSettings := configsettings.SettingsGlobal
	configsettings.SettingsGlobal = &models.Settings{
		SettingStrm: models.SettingStrm{
			StrmBaseUrl:       "http://qms.local:12333",
			MinVideoSizeBytes: 100 * 1024 * 1024, // 明确开启非零最小体积，验证刮削 FileSize=0 不会被误跳过。
			AddPath:           2,
			VideoExtArr:       []string{".mkv", ".mp4"},
			MetaExtArr:        []string{".nfo", ".jpg", ".srt"},
		},
	}
	configsettings.SettingsGlobal.SettingStrm = *configsettings.SettingsGlobal.SettingStrm.EncodeArr()
	t.Cleanup(func() { configsettings.SettingsGlobal = previousSettings })

	if err := db.Db.AutoMigrate(
		&models.Account{},
		&models.SyncPath{},
		&models.Sync{},
		&models.SyncFile{},
		&models.ScrapePath{},
		&models.ScrapeStrmPath{},
		&models.Settings{},
		&models.MediaServerConfig{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
		t.Fatalf("创建全局设置失败: %v", err)
	}
}

func TestScrapeMovieStrmDirectUsesSharedCoreAndRefreshes(t *testing.T) {
	setupScrapeStrmDirectTestDB(t)

	account := &models.Account{
		SourceType: models.SourceType115,
		Name:       "115-movie",
		UserId:     "u-115-movie",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}

	localRoot := t.TempDir()
	sp := &models.SyncPath{
		AccountId:    account.ID,
		SourceType:   models.SourceType115,
		LocalPath:    localRoot,
		RemotePath:   "/电影",
		BaseCid:      "root-movie",
		CustomConfig: true,
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl:       "http://qms.local:12333",
			MinVideoSizeBytes: 100 * 1024 * 1024,
			AddPath:           1,
			VideoExtArr:       []string{".mkv", ".mp4"},
			MetaExtArr:        []string{".nfo", ".jpg"},
		},
	}
	sp.SyncPathStrm = *sp.SyncPathStrm.EncodeArr()
	if err := db.Db.Create(sp).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}

	scrapePath := &models.ScrapePath{
		SourceType: models.SourceType115,
		AccountId:  account.ID,
		MediaType:  models.MediaTypeMovie,
		DestPath:   "/电影",
	}
	if err := db.Db.Create(scrapePath).Error; err != nil {
		t.Fatalf("创建刮削目录失败: %v", err)
	}
	if err := db.Db.Create(&models.ScrapeStrmPath{ScrapePathID: scrapePath.ID, StrmPathID: sp.ID}).Error; err != nil {
		t.Fatalf("创建刮削与同步目录关联失败: %v", err)
	}

	// 含首尾空格的 115 目录与文件名，验证经唯一共享 StrmPathResolver + StrmContentBuilder 完整保留语义。
	remoteDir := "/电影/ 科幻 片 "
	videoName := " 星际 穿越 .mkv"
	mediaFile := &models.ScrapeMediaFile{
		ScrapePathId:     scrapePath.ID,
		SourceType:       models.SourceType115,
		NewVideoBaseName: " 星际 穿越 ",
		VideoExt:         ".mkv",
		Media: &models.Media{
			Path:          remoteDir,
			PathId:        "dir-115-space",
			VideoFileName: videoName,
			VideoFileId:   "file-115-1",
			VideoPickCode: "pick-movie-1",
		},
	}

	tmpMeta := filepath.Join(t.TempDir(), "movie.nfo")
	if err := os.WriteFile(tmpMeta, []byte("<movie><title>星际穿越</title></movie>"), 0600); err != nil {
		t.Fatal(err)
	}
	metaFile := uploadFile{
		SourcePath: tmpMeta,
		DestPath:   remoteDir,
		FileName:   " 星际 穿越 .nfo",
	}

	resolver := syncstrm.NewStrmPathResolver(sp.SourceType, sp.RemotePath, sp.LocalPath, sp.RootPathParts)
	expectedStrm, _ := resolver.ResolveLocalPath(remoteDir, videoName, true, nil, "")
	expectedMeta, _ := resolver.ResolveSubtitleOrMetaPath(remoteDir, metaFile.FileName, nil, "")

	var submittedSyncPathID uint
	var submittedTargets []models.EmbyRefreshTarget
	var metaPresentAtRefresh bool
	impl := &movieScrapeImpl{
		ScrapeBase: ScrapeBase{
			scrapePath: scrapePath,
			ctx:        context.Background(),
			refreshCollector: func() *syncstrm.RefreshCollector {
				return syncstrm.NewRefreshCollector(
					syncstrm.WithRefreshTargetResolver(func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
						return []models.EmbyRefreshTarget{{
							MediaServerType:   models.MediaServerEmby,
							ServerID:          "srv-movie",
							TargetType:        models.EmbyRefreshTargetTypeLibrary,
							SyncPathID:        sf.SyncPathId,
							FallbackLibraryId: "lib-movie",
							LocalPath:         sf.LocalFilePath,
						}}, nil
					}),
					syncstrm.WithRefreshTargetSubmitter(func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
						submittedSyncPathID = syncPathID
						submittedTargets = append(submittedTargets, targets...)
						if _, err := os.Stat(filepath.FromSlash(expectedMeta)); err == nil {
							metaPresentAtRefresh = true
						}
						return nil
					}),
				)
			},
		},
	}

	if err := impl.SyncFilesToSTRMPath(mediaFile, []uploadFile{metaFile}); err != nil {
		t.Fatalf("SyncFilesToSTRMPath 失败: %v", err)
	}

	rawStrm, err := os.ReadFile(filepath.FromSlash(expectedStrm))
	if err != nil {
		t.Fatalf("读取生成的 STRM 文件失败: %v", err)
	}
	gotStrm := string(rawStrm)
	if !strings.HasPrefix(gotStrm, "http://qms.local:12333/115/url/video.mkv?") ||
		!strings.Contains(gotStrm, "pickcode=pick-movie-1") ||
		!strings.Contains(gotStrm, "userid=u-115-movie") ||
		!strings.Contains(gotStrm, "path=%2F%E7%94%B5%E5%BD%B1%2F%20%E7%A7%91%E5%B9%BB%20%E7%89%87%20%2F%20%E6%98%9F%E9%99%85%20%E7%A9%BF%E8%B6%8A%20.mkv") {
		t.Fatalf("115 电影 STRM 内容异常: %q", gotStrm)
	}

	gotMeta, err := os.ReadFile(filepath.FromSlash(expectedMeta))
	if err != nil || string(gotMeta) != "<movie><title>星际穿越</title></movie>" {
		t.Fatalf("元数据未正确复制到 STRM 目录: got=%q err=%v", string(gotMeta), err)
	}

	if submittedSyncPathID != sp.ID || len(submittedTargets) != 1 || !metaPresentAtRefresh {
		t.Fatalf("刷新回调异常: syncPathID=%d targets=%+v metaPresentAtRefresh=%v", submittedSyncPathID, submittedTargets, metaPresentAtRefresh)
	}

	// 验证 0 条临时 syncs 记录与 0 条 sync_path_id = 0 的 sync_files 记录。
	var syncCount, zeroSyncFiles, boundSyncFiles int64
	if err := db.Db.Model(&models.Sync{}).Count(&syncCount).Error; err != nil || syncCount != 0 {
		t.Fatalf("不应创建临时 syncs 记录: count=%d err=%v", syncCount, err)
	}
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = 0").Count(&zeroSyncFiles).Error; err != nil || zeroSyncFiles != 0 {
		t.Fatalf("不应写入 sync_path_id=0 的 sync_files: count=%d err=%v", zeroSyncFiles, err)
	}
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = ?", sp.ID).Count(&boundSyncFiles).Error; err != nil || boundSyncFiles != 1 {
		t.Fatalf("绑定同步目录应记录 1 条 sync_files: count=%d err=%v", boundSyncFiles, err)
	}

	// 二次更新 PickCode，验证不会复现旧 Engine D 因 SourceType 为空导致不更新已有 .strm 的缺陷。
	mediaFile.Media.VideoPickCode = "pick-movie-2"
	if err := impl.SyncFilesToSTRMPath(mediaFile, nil); err != nil {
		t.Fatalf("二次 SyncFilesToSTRMPath 失败: %v", err)
	}
	rawStrm2, err := os.ReadFile(filepath.FromSlash(expectedStrm))
	if err != nil || !strings.Contains(string(rawStrm2), "pickcode=pick-movie-2") {
		t.Fatalf("更新 PickCode 后 STRM 未覆盖更新: got=%q err=%v", string(rawStrm2), err)
	}
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = ?", sp.ID).Count(&boundSyncFiles).Error; err != nil || boundSyncFiles != 1 {
		t.Fatalf("更新已有文件不应产生重复 sync_files 行: count=%d err=%v", boundSyncFiles, err)
	}
	if len(submittedTargets) != 2 {
		t.Fatalf("二次覆盖更新应再次触发媒体库刷新: targets=%d", len(submittedTargets))
	}
}

func TestScrapeEpisodeStrmDirectAllSourcesZeroTempSyncRecords(t *testing.T) {
	cases := []struct {
		name           string
		sourceType     models.SourceType
		accountUserID  string
		accountBaseURL string
		strmBaseURL    string
		fileID         string
		pickCode       string
		openlistSign   string
		wantContains   []string
	}{
		{
			name:          "115",
			sourceType:    models.SourceType115,
			accountUserID: "u-115-tv",
			strmBaseURL:   "http://qms.local:12333",
			fileID:        "ep-115-file",
			pickCode:      "ep-115-pick",
			wantContains:  []string{"http://qms.local:12333/115/url/video.mkv?", "pickcode=ep-115-pick", "userid=u-115-tv"},
		},
		{
			name:          "baidupan",
			sourceType:    models.SourceTypeBaiduPan,
			accountUserID: "u-bd-tv",
			strmBaseURL:   "http://qms.local:12333",
			fileID:        "/剧集/DemoShow/Season 1/DemoShow - S01E01.mkv",
			pickCode:      "987654321",
			wantContains:  []string{"http://qms.local:12333/baidupan/url/video.mkv?", "pickcode=987654321", "userid=u-bd-tv"},
		},
		{
			name:           "openlist",
			sourceType:     models.SourceTypeOpenList,
			accountBaseURL: "http://openlist.local:5244",
			strmBaseURL:    "http://openlist.local:5244",
			fileID:         "/剧集/DemoShow/Season 1/DemoShow - S01E01.mkv",
			pickCode:       "/剧集/DemoShow/Season 1/DemoShow - S01E01.mkv",
			openlistSign:   "ol-sign-ep1",
			wantContains:   []string{"http://openlist.local:5244/d/", "sign=ol-sign-ep1"},
		},
		{
			name:       "local",
			sourceType: models.SourceTypeLocal,
			fileID:     "/剧集/DemoShow/Season 1/DemoShow - S01E01.mkv",
			pickCode:   "/剧集/DemoShow/Season 1/DemoShow - S01E01.mkv",
			wantContains: []string{
				filepath.FromSlash("/剧集/DemoShow/Season 1/DemoShow - S01E01.mkv"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupScrapeStrmDirectTestDB(t)

			var accountID uint
			if tc.sourceType != models.SourceTypeLocal {
				acc := &models.Account{
					SourceType: tc.sourceType,
					Name:       "acc-" + tc.name,
					UserId:     tc.accountUserID,
					BaseUrl:    tc.accountBaseURL,
				}
				if err := db.Db.Create(acc).Error; err != nil {
					t.Fatalf("创建账号失败: %v", err)
				}
				accountID = acc.ID
			}

			localRoot := t.TempDir()
			sp := &models.SyncPath{
				AccountId:    accountID,
				SourceType:   tc.sourceType,
				LocalPath:    localRoot,
				RemotePath:   "/剧集",
				BaseCid:      "root-tv",
				CustomConfig: true,
				SyncPathStrm: models.SyncPathStrm{
					StrmBaseUrl:       tc.strmBaseURL,
					MinVideoSizeBytes: 50 * 1024 * 1024,
					AddPath:           2,
					VideoExtArr:       []string{".mkv", ".mp4"},
					MetaExtArr:        []string{".nfo", ".jpg"},
				},
			}
			sp.SyncPathStrm = *sp.SyncPathStrm.EncodeArr()
			if err := db.Db.Create(sp).Error; err != nil {
				t.Fatalf("创建同步目录失败: %v", err)
			}

			scrapePath := &models.ScrapePath{
				SourceType: tc.sourceType,
				AccountId:  accountID,
				MediaType:  models.MediaTypeTvShow,
				DestPath:   "/剧集",
			}
			if err := db.Db.Create(scrapePath).Error; err != nil {
				t.Fatalf("创建刮削目录失败: %v", err)
			}
			if err := db.Db.Create(&models.ScrapeStrmPath{ScrapePathID: scrapePath.ID, StrmPathID: sp.ID}).Error; err != nil {
				t.Fatalf("创建目录关联失败: %v", err)
			}

			mediaFile := &models.ScrapeMediaFile{
				ScrapePathId:     scrapePath.ID,
				SourceType:       tc.sourceType,
				DestPath:         "/剧集",
				NewPathName:      "DemoShow",
				SeasonNumber:     1,
				NewSeasonPathId:  "season-dir-1",
				NewVideoBaseName: "DemoShow - S01E01",
				VideoExt:         ".mkv",
				Media: &models.Media{
					Path: "/剧集/DemoShow",
				},
				MediaEpisode: &models.MediaEpisode{
					// 留空 VideoFileName，验证回退到 NewVideoBaseName + VideoExt 正常工作。
					VideoFileId:       tc.fileID,
					VideoPickCode:     tc.pickCode,
					VideoOpenListSign: tc.openlistSign,
				},
			}

			var refreshed uint
			impl := &tvShowScrapeImpl{
				ScrapeBase: ScrapeBase{
					scrapePath: scrapePath,
					ctx:        context.Background(),
					refreshCollector: func() *syncstrm.RefreshCollector {
						return syncstrm.NewRefreshCollector(
							syncstrm.WithRefreshTargetResolver(func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
								return []models.EmbyRefreshTarget{{
									MediaServerType:   models.MediaServerEmby,
									ServerID:          "srv-tv",
									TargetType:        models.EmbyRefreshTargetTypeLibrary,
									SyncPathID:        sf.SyncPathId,
									FallbackLibraryId: "lib-tv",
								}}, nil
							}),
							syncstrm.WithRefreshTargetSubmitter(func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
								if len(targets) > 0 {
									refreshed = syncPathID
								}
								return nil
							}),
						)
					},
				},
			}

			if err := impl.SyncFilesToSTRMPath(mediaFile, nil); err != nil {
				t.Fatalf("剧集 SyncFilesToSTRMPath(%s) 失败: %v", tc.name, err)
			}

			seasonDir := mediaFile.GetDestFullSeasonPath()
			if tc.sourceType != models.SourceTypeLocal {
				seasonDir = filepath.ToSlash(seasonDir)
			}
			resolver := syncstrm.NewStrmPathResolver(sp.SourceType, sp.RemotePath, sp.LocalPath, sp.RootPathParts)
			expectedStrm, _ := resolver.ResolveLocalPath(seasonDir, "DemoShow - S01E01.mkv", true, nil, "")

			raw, err := os.ReadFile(filepath.FromSlash(expectedStrm))
			if err != nil {
				t.Fatalf("读取剧集 STRM 失败（%s）: %v", expectedStrm, err)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("剧集 STRM 内容 = %q，缺少期望片段 %q", string(raw), want)
				}
			}
			if refreshed != sp.ID {
				t.Fatalf("未触发媒体库刷新: got=%d want=%d", refreshed, sp.ID)
			}

			var syncCount, zeroSyncFiles, boundSyncFiles int64
			if err := db.Db.Model(&models.Sync{}).Count(&syncCount).Error; err != nil || syncCount != 0 {
				t.Fatalf("不应创建临时 syncs 记录: count=%d err=%v", syncCount, err)
			}
			if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = 0").Count(&zeroSyncFiles).Error; err != nil || zeroSyncFiles != 0 {
				t.Fatalf("不应写入 sync_path_id=0 的 sync_files: count=%d err=%v", zeroSyncFiles, err)
			}
			if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = ?", sp.ID).Count(&boundSyncFiles).Error; err != nil || boundSyncFiles != 1 {
				t.Fatalf("绑定同步目录应记录 1 条 sync_files: count=%d err=%v", boundSyncFiles, err)
			}
		})
	}
}

func TestResolveScrapeStrmTargetsEnforcesRemoteAndLocalRootBoundaries(t *testing.T) {
	sp := &models.SyncPath{
		SourceType: models.SourceType115,
		RemotePath: "/电影",
		LocalPath:  t.TempDir(),
	}
	// 远端视频越出 syncPath.RemotePath 必须被拒绝。
	if _, _, _, err := resolveScrapeStrmTargets(sp, &syncstrm.SyncFileCache{
		SourceType: models.SourceType115,
		Path:       "/其他目录",
		FileName:   "escape.mkv",
		IsVideo:    true,
	}, nil); err == nil {
		t.Fatal("越出远端根目录的视频路径必须被拒绝")
	}
	// 文件名含 ../ 路径穿越必须被拒绝。
	if _, _, _, err := resolveScrapeStrmTargets(sp, &syncstrm.SyncFileCache{
		SourceType: models.SourceType115,
		Path:       "/电影",
		FileName:   "../其他目录/escape.mkv",
		IsVideo:    true,
	}, nil); err == nil {
		t.Fatal("文件名路径穿越必须被拒绝")
	}
	// 元数据越出远端根目录必须被拒绝。
	if _, _, _, err := resolveScrapeStrmTargets(sp, &syncstrm.SyncFileCache{
		SourceType: models.SourceType115,
		Path:       "/电影/Demo",
		FileName:   "ok.mkv",
		IsVideo:    true,
	}, []uploadFile{{DestPath: "/其他目录", FileName: "escape.nfo"}}); err == nil {
		t.Fatal("越出远端根目录的元数据路径必须被拒绝")
	}
}
