package emby

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

type embyAutoSTRMFixture struct {
	config   models.MediaServerConfig
	account  models.Account
	root     models.SyncPath
	token    EmbyIndexToken
	snapshot EmbyItemSnapshot
	local    string
	reopen   func()
}

func setupEmbyAutoSTRMTest(t *testing.T) *embyAutoSTRMFixture {
	t.Helper()
	return setupEmbyAutoSTRMDatabase(t, setupCleanupSQLite)
}

func setupEmbyAutoSTRMDatabase(t *testing.T, setup cleanupPersistenceDatabase) *embyAutoSTRMFixture {
	t.Helper()
	conn, reopen := setup(t)
	if conn.Dialector.Name() == "sqlite" {
		applyCachedEmbySQLiteSchema(t, conn, "emby_auto_strm", func(tx *gorm.DB) error {
			if err := tx.AutoMigrate(&models.MediaServerConfig{}, &models.Account{}, &models.SyncPath{}, &models.SyncFile{}, &models.SyncRootEvidence{}, &models.Settings{}, &models.EmbyLibrarySyncPath{}); err != nil {
				return err
			}
			return models.MigrateEmbyDeletionSchema(tx)
		})
	} else {
		if err := conn.AutoMigrate(&models.MediaServerConfig{}, &models.Account{}, &models.SyncPath{}, &models.SyncFile{}, &models.SyncRootEvidence{}, &models.Settings{}, &models.EmbyLibrarySyncPath{}); err != nil {
			t.Fatal(err)
		}
		if err := models.MigrateEmbyDeletionSchema(conn); err != nil {
			t.Fatal(err)
		}
	}
	f := &embyAutoSTRMFixture{
		config:  models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: "https://emby.invalid", APIKey: "fixture", SyncEnabled: true, SyncAllLibraries: true, DeleteNetdiskEnabled: true},
		account: models.Account{SourceType: models.SourceType115, UserId: "auto-owner"},
		reopen:  func() { reopen() },
	}
	for _, value := range []any{&f.config, &f.account, &models.Settings{SettingStrm: models.SettingStrm{StrmBaseUrl: "https://qms.test"}}} {
		if err := conn.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	f.root = models.SyncPath{SourceType: models.SourceType115, AccountId: f.account.ID, BaseCid: "root", LocalPath: t.TempDir(), RemotePath: "movies"}
	if err := conn.Create(&f.root).Error; err != nil {
		t.Fatal(err)
	}
	source := models.EmbySnapshotSource{ID: "source-101", ItemID: "101", PickCode: "external", Path: "https://qms.test/115/newurl?userid=auto-owner&pickcode=external&token=private"}
	f.snapshot = EmbyItemSnapshot{
		Item: models.EmbyMediaItem{ItemId: "101", Type: "Episode", SeriesId: "201", SeasonId: "202", ParentIndexNumber: 1,
			Path: "/emby/Show/Season 1/episode.strm", PickCode: source.PickCode, MediaSourcePath: source.Path},
		Sources: []models.EmbySnapshotSource{source}, MembersComplete: true,
	}
	f.local = filepath.Join(f.root.GetFullLocalPath(), "Show", "Season 1", "episode.strm")
	writeEmbyAutoSTRMTestFile(t, f.local, source.Path+"\n")
	var err error
	f.token, err = BeginEmbyIndexRead("server-a", &f.config)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func writeEmbyAutoSTRMTestFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestEmbyAutoSTRMExternalReferencePersistsWithoutLedger(t *testing.T) {
	testEmbyAutoSTRMExternalReferencePersistsWithoutLedger(t, setupCleanupSQLite)
}

func testEmbyAutoSTRMExternalReferencePersistsWithoutLedger(t *testing.T, setup cleanupPersistenceDatabase) {
	t.Helper()
	for _, variant := range []string{"POSIX", "same_path", "Windows", "UNC"} {
		t.Run(variant, func(t *testing.T) {
			f := setupEmbyAutoSTRMDatabase(t, setup)
			switch variant {
			case "same_path":
				f.snapshot.Item.Path = f.local
			case "Windows":
				f.snapshot.Item.Path = `D:\Emby\Show\Season 1\episode.strm`
			case "UNC":
				f.snapshot.Item.Path = `\\NAS\Media\Show\Season 1\episode.strm`
			}
			reads := forbidEmbyObservationHTTP(t)
			collector := EmbyDirectoryEvidenceCollector{}
			season := 1
			roles := []models.EmbyMediaDirectory{{ItemID: "202", MediaType: "Season", LocalPath: "/emby/Show/Season 1", SeasonNumber: &season}}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &f.snapshot, roles); err != nil {
				t.Fatal(err)
			}
			if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{f.snapshot}); err != nil {
				t.Fatal(err)
			}
			evidence, sources, files := readSnapshotSources(t, "101")
			if len(files) != 0 || len(sources) != 1 || sources[0].SyncFileID != 0 {
				t.Fatalf("external STRM invented a ledger binding: sources=%+v files=%+v", sources, files)
			}
			reference := sources[0].Reference
			if reference.LocalPath != f.local || reference.LocalRoot != f.root.GetFullLocalPath() ||
				reference.AutoSyncPathID != f.root.ID || reference.AutoRootIdentity == "" || reference.SyncPathID != 0 {
				t.Fatalf("external path missing or granted structural authority: %+v", reference)
			}
			metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
			if err != nil || len(metadata.DirectoryScopes) != 0 || *reads != 0 {
				t.Fatalf("automatic location created directory authority or HTTP: %+v, reads=%d, err=%v", metadata, *reads, err)
			}
			if strings.Contains(evidence.SourcesJSON, "private") || strings.Contains(evidence.SourcesJSON, "userid") {
				t.Fatal("raw STRM content leaked into the immutable snapshot")
			}
			f.reopen()
			reopened, sources, _ := readSnapshotSources(t, "101")
			if reopened != evidence || sources[0].Reference != reference {
				t.Fatal("reopen changed the frozen automatic path")
			}
			if err := os.Remove(f.local); err != nil {
				t.Fatal(err)
			}
			writeEmbyAutoSTRMTestFile(t, filepath.Join(f.root.GetFullLocalPath(), "episode.strm"), f.snapshot.Sources[0].Path)
			if err := ValidateEmbySTRMReference(t.Context(), &f.config, reference); err != nil {
				t.Fatal("validation must check the frozen location without searching a replacement", err)
			}
			config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby}
			if err := db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&config).Error; err != nil || len(config.PathMappings) != 0 {
				t.Fatal("automatic location changed manual mappings", err)
			}
		})
	}
}

func TestEmbyAutoSTRMExternalProviders(t *testing.T) {
	for _, provider := range []models.SourceType{models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
		for _, scenario := range []string{"matched", "wrong_object", "wrong_account"} {
			t.Run(string(provider)+"/"+scenario, func(t *testing.T) {
				f := setupEmbyAutoSTRMTest(t)
				f.account.SourceType, f.root.SourceType = provider, provider
				source := &f.snapshot.Sources[0]
				source.Path = "https://qms.test/baidupan/url/episode.mkv?userid=auto-owner&pickcode=123&token=private"
				source.PickCode = "123"
				if provider == models.SourceTypeOpenList {
					f.account.BaseUrl, f.account.Username = "https://openlist.test/proxy", "auto-owner"
					source.Path = "https://openlist.test/proxy/d/movies/Show/episode.mkv?sign=private"
					source.PickCode = source.Path
				}
				for _, value := range []any{&f.account, &f.root} {
					if err := db.Db.Save(value).Error; err != nil {
						t.Fatal(err)
					}
				}
				f.snapshot.Item.PickCode, f.snapshot.Item.MediaSourcePath = source.PickCode, source.Path
				content := strings.ReplaceAll(source.Path, "private", "rotated")
				switch scenario {
				case "wrong_object":
					content = strings.ReplaceAll(strings.ReplaceAll(content, "pickcode=123", "pickcode=456"), "episode.mkv", "other.mkv")
				case "wrong_account":
					content = strings.ReplaceAll(strings.ReplaceAll(content, "auto-owner", "other-owner"), "openlist.test", "other.test")
				}
				writeEmbyAutoSTRMTestFile(t, f.local, "\ufeff"+content+"\n")
				other := models.Account{SourceType: provider, UserId: "other-owner", BaseUrl: "https://other.test/proxy", Username: "other-owner"}
				if err := db.Db.Create(&other).Error; err != nil {
					t.Fatal(err)
				}
				otherRoot := models.SyncPath{SourceType: provider, AccountId: other.ID, BaseCid: "other-root", LocalPath: t.TempDir(), RemotePath: "movies"}
				if err := db.Db.Create(&otherRoot).Error; err != nil {
					t.Fatal(err)
				}
				writeEmbyAutoSTRMTestFile(t, filepath.Join(otherRoot.GetFullLocalPath(), "Show", "Season 1", "episode.strm"), source.Path)
				reads := forbidEmbyObservationHTTP(t)
				collector := EmbyDirectoryEvidenceCollector{}
				if err := collector.Enrich(t.Context(), models.MediaServerEmby, &f.snapshot, nil); err != nil {
					t.Fatal(err)
				}
				if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{f.snapshot}); err != nil {
					t.Fatal(err)
				}
				evidence, sources, files := readSnapshotSources(t, "101")
				if len(sources) != 1 || len(files) != 0 || sources[0].AccountID != f.account.ID || sources[0].SourceType != provider || *reads != 0 {
					t.Fatalf("external source changed account, acquired a ledger or made HTTP requests: %+v files=%v reads=%d", sources, files, *reads)
				}
				reference := sources[0].Reference
				if scenario == "matched" {
					if reference.LocalPath != f.local || reference.AutoSyncPathID != f.root.ID || reference.SyncPathID != 0 {
						t.Fatalf("confirmed external source lost its own root: %+v", reference)
					}
				} else if reference.LocalPath != "" || reference.AutoSyncPathID != 0 {
					t.Fatalf("mismatched local content acquired a reference: %+v", reference)
				}
				if strings.Contains(evidence.SourcesJSON, "private") || strings.Contains(evidence.SourcesJSON, "rotated") {
					t.Fatal("STRM credentials leaked into the snapshot")
				}
			})
		}
	}
}

func TestEmbyAutoSTRMDeletionAfterReopen(t *testing.T) {
	testEmbyAutoSTRMDeletionAfterReopen(t, setupCleanupSQLite)
}

func testEmbyAutoSTRMDeletionAfterReopen(t *testing.T, setup cleanupPersistenceDatabase) {
	t.Helper()
	for _, scenario := range []string{"unchanged", "root_changed"} {
		t.Run(scenario, func(t *testing.T) {
			f := setupEmbyAutoSTRMDatabase(t, setup)
			collector := EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &f.snapshot, nil); err != nil {
				t.Fatal(err)
			}
			if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{f.snapshot}); err != nil {
				t.Fatal(err)
			}
			_, sources, _ := readSnapshotSources(t, "101")
			if len(sources) != 1 || sources[0].Reference.AutoSyncPathID != f.root.ID {
				t.Fatal("automatic reference was not frozen")
			}
			if err := os.Remove(f.local); err != nil {
				t.Fatal(err)
			}
			if _, err := SaveEmbyWebhook(t.Context(), models.EmbyWebhookEnvelope{MediaServerType: models.MediaServerEmby, Event: "library.deleted", ServerID: "server-a", ItemID: "101", ItemType: "Episode", Source: "official"}); err != nil {
				t.Fatal(err)
			}
			record := webhookModelClaim(t)
			input := webhookModelInput(t, record)
			if len(input.Owners) != 1 {
				t.Fatalf("wrong deletion owner count: %d", len(input.Owners))
			}
			source := sources[0]
			file := models.EmbyFrozenFile{ExternalSource: true, SourceType: source.SourceType, AccountID: source.AccountID, AccountIdentity: source.AccountIdentity,
				FileID: "1000", ParentID: "0", Path: "/movies/Show/Season 1", FileName: "episode.mkv", PickCode: source.ObjectID,
				SHA1: "original", MTime: 123, SourceID: source.ID, Reference: source.Reference}
			supplement := models.EmbyDeletionSupplement{Owner: embyOwnerRef(input.Owners[0]), Source: source, File: file, ReadAt: time.Now().UTC()}
			provider := &embyJointTestProvider{deletionMatrix: &deletionMatrix{
				remote: map[string]models.EmbyRemoteFile{deletionMatrixKey(file.AccountID, file.FileID): embyRemoteFromFrozen(file)}, fail: map[string]bool{},
			}}
			plan, err := BuildEmbyDeletionPlanWithSupplements(t.Context(), input, []models.EmbyDeletionSupplement{supplement},
				func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, allowEmbyDeleteTest)
			if err != nil || len(plan.Targets) != 1 || len(plan.Issues) != 0 || len(plan.Input.DirectoryScopes) != 0 {
				t.Fatalf("automatic reference did not create one file-only plan: %+v %v", plan, err)
			}
			if err := SaveEmbyWebhookPlan(t.Context(), record, plan); err != nil {
				t.Fatal(err)
			}
			f.reopen()
			if err := RecoverEmbyWebhookWork(t.Context()); err != nil {
				t.Fatal(err)
			}
			recovered := webhookModelClaim(t)
			restored := models.EmbyDeletionPlan{}
			if err := json.Unmarshal([]byte(recovered.PlanJSON), &restored); err != nil {
				t.Fatal(err)
			}
			if err := restored.Input.BindMediaServerType(recovered.MediaServerType); err != nil {
				t.Fatal(err)
			}
			if recovered.InputJSON != record.InputJSON || recovered.PlanJSON != models.EmbyJSON(plan) {
				t.Fatal("reopen changed frozen input or automatic reference")
			}
			if scenario == "root_changed" {
				if err := db.Db.Model(&f.root).Update("local_path", t.TempDir()).Error; err != nil {
					t.Fatal(err)
				}
			}
			results := ExecuteEmbyDeletionBatch(t.Context(), restored, restored.Targets, provider, allowEmbyDeleteTest,
				func([]models.EmbyDeletionTarget) error { return nil })
			if len(results) != 1 {
				t.Fatalf("unexpected deletion results: %+v", results)
			}
			if scenario == "root_changed" {
				if results[0].Outcome != models.EmbyDeletionUnresolved || len(provider.batches) != 0 {
					t.Fatalf("reopened plan followed a changed root: %+v batches=%v", results, provider.batches)
				}
				return
			}
			if results[0].Outcome != models.EmbyDeletionDeleted || len(provider.batches) != 1 || len(provider.batches[0]) != 1 || provider.batches[0][0] != "1000" {
				t.Fatalf("reopened automatic reference deleted the wrong target: %+v batches=%v", results, provider.batches)
			}
			if err := FinalizeEmbyDeletionPlan(t.Context(), restored, results); err != nil {
				t.Fatal(err)
			}
			assertWebhookCount(t, &models.EmbyMediaItem{}, 0)
			assertWebhookCount(t, &models.SyncFile{}, 0)
		})
	}
}

func TestEmbyAutoSTRMRejectsUnknownOrConflictingCandidates(t *testing.T) {
	for _, scenario := range []string{"wrong_account", "wrong_object", "wrong_origin", "unknown_account", "duplicate", "outside_root", "different_tree"} {
		t.Run(scenario, func(t *testing.T) {
			f := setupEmbyAutoSTRMTest(t)
			content := f.snapshot.Sources[0].Path
			switch scenario {
			case "wrong_account":
				writeEmbyAutoSTRMTestFile(t, f.local, strings.Replace(content, "auto-owner", "other-owner", 1))
			case "wrong_object":
				writeEmbyAutoSTRMTestFile(t, f.local, strings.Replace(content, "pickcode=external", "pickcode=other", 1))
			case "wrong_origin":
				writeEmbyAutoSTRMTestFile(t, f.local, strings.Replace(content, "qms.test", "foreign.test", 1))
			case "unknown_account":
				f.snapshot.Sources[0].Path = strings.Replace(content, "auto-owner", "unknown", 1)
				writeEmbyAutoSTRMTestFile(t, f.local, f.snapshot.Sources[0].Path)
			case "duplicate":
				writeEmbyAutoSTRMTestFile(t, filepath.Join(f.root.GetFullLocalPath(), "episode.strm"), content)
			case "outside_root", "different_tree":
				if err := os.Remove(f.local); err != nil {
					t.Fatal(err)
				}
				destination := filepath.Join(f.root.GetFullLocalPath(), "Unrelated", "episode.strm")
				if scenario == "outside_root" {
					destination = filepath.Join(f.root.GetFullLocalPath()+"-copy", "Show", "Season 1", "episode.strm")
				}
				writeEmbyAutoSTRMTestFile(t, destination, content)
			}
			collector := EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &f.snapshot, nil); err != nil {
				t.Fatal(err)
			}
			if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{f.snapshot}); err != nil {
				t.Fatal(err)
			}
			_, sources, files := readSnapshotSources(t, "101")
			if len(files) != 0 || len(sources) != 1 || sources[0].Reference.LocalPath != "" || sources[0].Reference.AutoSyncPathID != 0 {
				t.Fatalf("unknown or conflicting STRM acquired a path: %+v", sources)
			}
		})
	}
}

func TestEmbyAutoSTRMPreparationCannotBindChangedObjects(t *testing.T) {
	for _, scenario := range []string{"local_root", "remote_root", "root_generation", "account", "content", "file_moved", "new_ledger", "explicit_mapping"} {
		t.Run(scenario, func(t *testing.T) {
			f := setupEmbyAutoSTRMTest(t)
			collector := EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &f.snapshot, nil); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "local_root":
				f.root.LocalPath = t.TempDir()
			case "remote_root":
				f.root.BaseCid = "replaced-root"
			case "root_generation":
				f.root.CreatedAt++
			case "account":
				if err := db.Db.Model(&f.account).Update("provider_user_id", "replacement").Error; err != nil {
					t.Fatal(err)
				}
			case "content":
				writeEmbyAutoSTRMTestFile(t, f.local, strings.Replace(f.snapshot.Sources[0].Path, "pickcode=external", "pickcode=new", 1))
			case "file_moved":
				if err := os.Rename(f.local, filepath.Join(f.root.GetFullLocalPath(), "episode.strm")); err != nil {
					t.Fatal(err)
				}
			case "new_ledger":
				file := models.SyncFile{SyncPathId: f.root.ID, AccountId: f.account.ID, SourceType: models.SourceType115,
					FileId: "new", V115PickCode: "external", RemoteDirPath: "movies/Show/Season 1", FileName: "episode.mkv",
					LocalFilePath: f.local, ContentSHA1: "known", ModifiedAt: 1, IsVideo: true}
				if err := db.Db.Create(&file).Error; err != nil {
					t.Fatal(err)
				}
			case "explicit_mapping":
				if err := db.Db.Model(&f.config).Update("path_mappings_json", models.EmbyJSON([]models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: t.TempDir()}})).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Db.Save(&f.root).Error; err != nil {
				t.Fatal(err)
			}
			if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{f.snapshot}); !errors.Is(err, ErrEmbySnapshotStale) {
				t.Fatalf("prepared reference accepted %s: %v", scenario, err)
			}
			var count int64
			if err := db.Db.Model(&models.EmbyItemEvidence{}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("stale group left evidence: count=%d err=%v", count, err)
			}
		})
	}
}

func TestEmbyAutoSTRMReferenceChecksOnlyRelevantCurrentIdentity(t *testing.T) {
	for _, scenario := range []string{"cron", "same_principal_token", "root_generation", "account_generation", "explicit_mapping", "unrelated_mapping", "query_error", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			f := setupEmbyAutoSTRMTest(t)
			reference := embyAutoSTRMReference(f.snapshot.Item.Path, f.local, f.root, models.EmbyAccountIdentity(f.account))
			ctx := t.Context()
			queryError := errors.New("injected root read failure")
			switch scenario {
			case "cron":
				f.root.EnableCron = !f.root.EnableCron
			case "same_principal_token":
				f.account.Token = "renewed"
			case "root_generation":
				f.root.CreatedAt++
			case "account_generation":
				f.account.CreatedAt++
			case "explicit_mapping":
				f.config.PathMappings = []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: f.root.GetFullLocalPath()}}
			case "unrelated_mapping":
				f.config.PathMappings = []models.EmbyPathMapping{{EmbyRoot: "/unrelated", LocalRoot: t.TempDir()}}
			case "query_error":
				if err := db.Db.Callback().Query().Before("gorm:query").Register("test:auto_reference_query", func(tx *gorm.DB) {
					if tx.Statement.Table == "sync_paths" {
						tx.AddError(queryError)
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Db.Callback().Query().Remove("test:auto_reference_query") })
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			for _, value := range []any{&f.root, &f.account} {
				if err := db.Db.Save(value).Error; err != nil {
					t.Fatal(err)
				}
			}
			err := ValidateEmbySTRMReference(ctx, &f.config, reference)
			switch scenario {
			case "cron", "same_principal_token", "unrelated_mapping":
				if err != nil {
					t.Fatal("unrelated settings invalidated the original path", err)
				}
			case "query_error":
				if !errors.Is(err, queryError) {
					t.Fatal("database failure was hidden as a mapping conflict", err)
				}
			case "cancelled":
				if !errors.Is(err, context.Canceled) {
					t.Fatal("reference query ignored cancellation", err)
				}
			default:
				if !errors.Is(err, ErrEmbySnapshotStale) {
					t.Fatal("changed root or mapping reused old reference", err)
				}
			}
		})
	}
}

func TestEmbyAutoSTRMReadRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	for _, scenario := range []string{"file_symlink", "directory_symlink", "root_symlink", "directory", "oversized"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			local := filepath.Join(root, "inside", "file.strm")
			if err := os.MkdirAll(filepath.Dir(local), 0700); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			writeEmbyAutoSTRMTestFile(t, filepath.Join(outside, "file.strm"), "source")
			switch scenario {
			case "file_symlink":
				testfs.Symlink(t, filepath.Join(outside, "file.strm"), local)
			case "directory_symlink":
				if err := os.Remove(filepath.Dir(local)); err != nil {
					t.Fatal(err)
				}
				testfs.Symlink(t, outside, filepath.Dir(local))
			case "root_symlink":
				root = filepath.Join(root, "link")
				testfs.Symlink(t, outside, root)
				local = filepath.Join(root, "file.strm")
			case "directory":
				if err := os.Mkdir(local, 0700); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				writeEmbyAutoSTRMTestFile(t, local, strings.Repeat("x", embyAutoSTRMMaxBytes+1))
			}
			relative, err := filepath.Rel(root, local)
			if err != nil {
				t.Fatal(err)
			}
			reference := models.EmbySTRMReference{EmbyPath: "/emby/" + filepath.ToSlash(relative), LocalRoot: root, LocalPath: local}
			if _, _, err := readEmbyAutoSTRM(reference); err == nil {
				t.Fatal("unreadable or unsafe candidate accepted")
			}
		})
	}
}

func TestEmbyAutoSTRMOldReferenceDoesNotAcquireNewAuthority(t *testing.T) {
	f := setupEmbyAutoSTRMTest(t)
	var reference models.EmbySTRMReference
	if err := json.Unmarshal([]byte(`{"emby_path":"/emby/Show/Season 1/episode.strm"}`), &reference); err != nil {
		t.Fatal(err)
	}
	if err := ValidateEmbySTRMReference(t.Context(), &f.config, reference); !errors.Is(err, ErrEmbyDeleteUnverified) {
		t.Fatal("old unresolved evidence silently acquired an automatic mapping", err)
	}
}

func TestEmbyAutoSTRMMissingRootCannotBeIgnored(t *testing.T) {
	f := setupEmbyAutoSTRMTest(t)
	missing := models.SyncPath{SourceType: f.root.SourceType, AccountId: f.root.AccountId,
		BaseCid: "other-root", LocalPath: filepath.Join(t.TempDir(), "unmounted"), RemotePath: "movies"}
	if err := db.Db.Create(&missing).Error; err != nil {
		t.Fatal(err)
	}
	collector := EmbyDirectoryEvidenceCollector{}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &f.snapshot, nil); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{f.snapshot}); err != nil {
		t.Fatal(err)
	}
	_, sources, _ := readSnapshotSources(t, "101")
	if len(sources) != 1 || sources[0].Reference.LocalRoot != "" || sources[0].Reference.Reason != "strm_candidate_unreadable" {
		t.Fatalf("missing mount was treated as absent candidates: %+v", sources)
	}
}

func TestEmbyAutoSTRMExplicitRulesNeverFallBackToAutomatic(t *testing.T) {
	for _, scenario := range []string{"configured", "invalid", "overlapping"} {
		t.Run(scenario, func(t *testing.T) {
			f := setupEmbyAutoSTRMTest(t)
			f.config.PathMappings = []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: t.TempDir()}}
			switch scenario {
			case "invalid":
				f.config.PathMappings[0].LocalRoot = "relative"
			case "overlapping":
				f.config.PathMappings = append(f.config.PathMappings, models.EmbyPathMapping{EmbyRoot: "/emby/Show", LocalRoot: t.TempDir()})
			}
			f.config.PathMappingsJSON = models.EmbyJSON(f.config.PathMappings)
			if err := db.Db.Save(&f.config).Error; err != nil {
				t.Fatal(err)
			}
			var err error
			f.token, err = BeginEmbyIndexRead("server-a", &f.config)
			if err != nil {
				t.Fatal(err)
			}
			collector := EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &f.snapshot, nil); err != nil {
				t.Fatal(err)
			}
			if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{f.snapshot}); err != nil {
				t.Fatal(err)
			}
			_, sources, _ := readSnapshotSources(t, "101")
			if len(sources) != 1 || sources[0].Reference.AutoSyncPathID != 0 || len(collector.strmRoots) != 0 {
				t.Fatalf("explicit rule triggered automatic discovery: %+v", sources)
			}
			if scenario == "configured" && sources[0].Reference.LocalRoot != f.config.PathMappings[0].LocalRoot ||
				scenario != "configured" && sources[0].Reference.Reason == "" {
				t.Fatalf("explicit mapping or conflict was ignored: %+v", sources[0].Reference)
			}
		})
	}
}

func TestEmbyAutoSTRMManagedSamePathKeepsLegacyGeneration(t *testing.T) {
	previous := db.Db
	t.Cleanup(func() { db.Db = previous })
	_, token, file := setupEmbySnapshotModelTest(t)
	snapshot := snapshotForFile(file)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	before, _, files := readSnapshotSources(t, "101")
	if len(files) != 1 || files[0].Reference != (models.EmbySTRMReference{}) {
		t.Fatal("unchanged managed path no longer has its legacy representation")
	}
	if err := db.Db.Model(&models.SyncPath{}).Where("id = ?", file.SyncPathId).Update("cron_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	after, _, _ := readSnapshotSources(t, "101")
	if before != after {
		t.Fatal("ordinary unchanged sync manufactured a new evidence or generation")
	}
}

func TestEmbyAutoSTRMManagedPreparationRejectsRootChanges(t *testing.T) {
	previous := db.Db
	t.Cleanup(func() { db.Db = previous })
	_, token, file := setupEmbySnapshotModelTest(t)
	snapshot := snapshotForFile(file)
	snapshot.Item.Type, snapshot.Item.Path = "Video", "/emby/movie.strm"
	collector := EmbyDirectoryEvidenceCollector{}
	if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, nil); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.cleanupFiles) != 1 || snapshot.cleanupFiles[0].Reference.AutoSyncPathID == 0 {
		t.Fatal("managed reference was not prepared")
	}
	if err := db.Db.Model(&models.SyncPath{}).Where("id = ?", file.SyncPathId).Update("remote_root_id", "replacement").Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatal("prepared path was rebound to a changed root", err)
	}
}

func TestJellyfinManagedSTRMSourceRecovery(t *testing.T) {
	for _, mode := range []string{"recovered", "explicit-many-roots", "same-path-many-roots", "native", "wrong-account", "wrong-code", "unmanaged", "mapping-conflict"} {
		t.Run(mode, func(t *testing.T) {
			f := setupEmbyAutoSTRMTest(t)
			file := models.SyncFile{SyncPathId: f.root.ID, SourceType: f.account.SourceType, AccountId: f.account.ID, FileId: "video-id", ParentId: "season-root", V115PickCode: "external", IsVideo: true, RemoteDirPath: "movies/Show/Season 1", FileName: "episode.mkv", LocalFilePath: f.local}
			if mode != "unmanaged" {
				if err := db.Db.Create(&file).Error; err != nil {
					t.Fatal(err)
				}
			}
			snapshot := f.snapshot
			snapshot.Item.MediaServerType = models.MediaServerJellyfin
			if mode == "same-path-many-roots" {
				snapshot.Item.Path = f.local
			}
			snapshot.Sources = append([]models.EmbySnapshotSource(nil), snapshot.Sources...)
			snapshot.Item.PickCode = ""
			snapshot.Item.MediaSourcePath = snapshot.Item.Path
			snapshot.Sources[0].Path = snapshot.Item.Path
			snapshot.Sources[0].PickCode = ""
			if mode == "native" {
				snapshot.Sources[0] = f.snapshot.Sources[0]
				snapshot.Item.MediaSourcePath = snapshot.Sources[0].Path
			}
			content := f.snapshot.Sources[0].Path
			if mode == "wrong-account" {
				content = strings.ReplaceAll(content, "auto-owner", "another-owner")
			}
			if mode == "wrong-code" {
				content = strings.ReplaceAll(content, "external", "other")
			}
			writeEmbyAutoSTRMTestFile(t, f.local, content)
			collector := EmbyDirectoryEvidenceCollector{pathConfig: &models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin}}
			if mode == "explicit-many-roots" {
				collector.pathConfig.PathMappings = []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: f.root.GetFullLocalPath()}}
			}
			if mode == "explicit-many-roots" || mode == "same-path-many-roots" {
				unrelated := make([]models.SyncPath, embyAutoSTRMMaxCandidates+1)
				for i := range unrelated {
					unrelated[i] = models.SyncPath{SourceType: f.root.SourceType, AccountId: f.account.ID, LocalPath: "/unused", RemotePath: "unrelated", BaseCid: "unrelated-" + strconv.Itoa(i)}
				}
				if err := db.Db.Create(&unrelated).Error; err != nil {
					t.Fatal(err)
				}
			}
			if mode == "mapping-conflict" {
				collector.pathConfig.PathMappings = []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: t.TempDir()}}
			}
			if _, err := collector.RecoverJellyfinSTRMSources(t.Context(), &snapshot); err != nil {
				t.Fatal(err)
			}
			want := mode == "recovered" || mode == "explicit-many-roots" || mode == "same-path-many-roots" || mode == "native"
			if (snapshot.Sources[0].PickCode == "external") != want {
				t.Fatalf("source=%+v", snapshot.Sources[0])
			}
			if want && mode != "native" {
				snapshot.pathConfig = collector.pathConfig
				files, err := resolveEmbySnapshotFiles(db.Db, snapshot)
				if err != nil || len(files) != 1 || files[0].SyncFileID != file.ID {
					t.Fatalf("files=%+v err=%v", files, err)
				}
			}
		})
	}
}

func TestJellyfinManagedSTRMRecoveryFailurePreservesBoundSnapshot(t *testing.T) {
	for _, mode := range []string{"unreadable", "wrong-account", "wrong-code"} {
		t.Run(mode, func(t *testing.T) {
			f := setupEmbyAutoSTRMTest(t)
			config := f.config
			config.ID = 0
			config.MediaServerType = models.MediaServerJellyfin
			if err := db.Db.Create(&config).Error; err != nil {
				t.Fatal(err)
			}
			token, err := BeginEmbyIndexRead("jellyfin-server", &config)
			if err != nil {
				t.Fatal(err)
			}
			file := models.SyncFile{SyncPathId: f.root.ID, SourceType: f.account.SourceType, AccountId: f.account.ID, FileId: "video-id", ParentId: "season-root", V115PickCode: "external", IsVideo: true, RemoteDirPath: "movies/Show/Season 1", FileName: "episode.mkv", LocalFilePath: f.local}
			if err := db.Db.Create(&file).Error; err != nil {
				t.Fatal(err)
			}
			native := f.snapshot
			native.Item.MediaServerType = models.MediaServerJellyfin
			native.Item.ItemId = "a1111111111111111111111111111111"
			native.Item.SeriesId = "b2222222222222222222222222222222"
			native.Item.SeasonId = "c3333333333333333333333333333333"
			native.Item.PickCode = ""
			native.Item.MediaSourcePath = native.Item.Path
			native.Sources = []models.EmbySnapshotSource{{ID: native.Item.ItemId, ItemID: native.Item.ItemId, Path: native.Item.Path}}
			index := func() error {
				snapshot := native
				snapshot.Sources = append([]models.EmbySnapshotSource(nil), native.Sources...)
				collector := EmbyDirectoryEvidenceCollector{pathConfig: &config}
				if err := collector.Enrich(t.Context(), models.MediaServerJellyfin, &snapshot, nil); err != nil {
					return err
				}
				return ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot})
			}
			if err := index(); err != nil {
				t.Fatal(err)
			}
			var before models.EmbyMediaItem
			if err := db.Db.Where("media_server_type = ? AND item_id = ?", models.MediaServerJellyfin, native.Item.ItemId).First(&before).Error; err != nil || before.PickCode != "external" {
				t.Fatalf("first binding=%+v err=%v", before, err)
			}
			if mode == "unreadable" {
				if err := os.Remove(f.local); err != nil {
					t.Fatal(err)
				}
			} else {
				content := f.snapshot.Sources[0].Path
				if mode == "wrong-account" {
					content = strings.ReplaceAll(content, "auto-owner", "another-owner")
				} else {
					content = strings.ReplaceAll(content, "external", "another-code")
				}
				writeEmbyAutoSTRMTestFile(t, f.local, content)
			}
			err = index()
			var after models.EmbyMediaItem
			if readErr := db.Db.Where("media_server_type = ? AND item_id = ?", models.MediaServerJellyfin, native.Item.ItemId).First(&after).Error; readErr != nil {
				t.Fatal(readErr)
			}
			var links int64
			if readErr := db.Db.Model(&models.EmbyMediaSyncFile{}).Where("media_server_type = ? AND item_id = ? AND sync_file_id = ?", models.MediaServerJellyfin, before.ItemId, file.ID).Count(&links).Error; readErr != nil {
				t.Fatal(readErr)
			}
			if err == nil || after.PickCode != before.PickCode || after.MediaSourcePath != before.MediaSourcePath || after.SnapshotID != before.SnapshotID || after.Generation != before.Generation || links != 1 {
				t.Fatalf("failed recovery replaced bound snapshot: err=%v before=%+v after=%+v links=%d", err, before, after, links)
			}
			native.Sources[0].Path, native.Sources[0].PickCode = f.snapshot.Sources[0].Path, "external"
			native.Item.MediaSourcePath, native.Item.PickCode = native.Sources[0].Path, "external"
			if err := index(); err != nil {
				t.Fatalf("native source did not bypass failed local fallback: %v", err)
			}
		})
	}
}
