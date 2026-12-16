package emby

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

type embyDirectoryTestProvider struct {
	*embyDeleteTestProvider
	root           models.EmbyRemoteFile
	rootAbsent     bool
	rootErr        error
	rootWrites     int
	rootReads      int
	fileReads      int
	listReads      int
	keepRoot       bool
	afterWriteErr  error
	beforeRootSend func()
}

func (p *embyDirectoryTestProvider) SupportsDirectoryDelete() bool { return true }

func (p *embyDirectoryTestProvider) Stat(ctx context.Context, file models.EmbyFrozenFile) (models.EmbyRemoteFile, error) {
	p.fileReads++
	return p.embyDeleteTestProvider.Stat(ctx, file)
}

func (p *embyDirectoryTestProvider) List(ctx context.Context, file models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error) {
	p.listReads++
	return p.embyDeleteTestProvider.List(ctx, file)
}

func (p *embyDirectoryTestProvider) StatDirectory(context.Context, models.EmbyDirectoryScope) (models.EmbyRemoteFile, error) {
	p.rootReads++
	if p.rootErr != nil {
		return models.EmbyRemoteFile{}, p.rootErr
	}
	if p.rootAbsent {
		return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
	}
	return p.root, nil
}

func (p *embyDirectoryTestProvider) DeleteDirectory(ctx context.Context, scope models.EmbyDirectoryScope, guard func() error) (bool, error) {
	remote, err := p.StatDirectory(ctx, scope)
	if err != nil {
		return false, err
	}
	if !embyDirectoryIdentityMatches(scope, remote) {
		return false, ErrEmbyIdentityAmbiguous
	}
	if p.beforeRootSend != nil {
		p.beforeRootSend()
	}
	if err := guard(); err != nil {
		return false, err
	}
	p.rootWrites++
	if !p.keepRoot {
		p.rootAbsent = true
		for id, file := range p.files {
			if models.EmbyRemotePathWithin(scope.Root.SourceType, embyDirectoryFullPath(scope), file.Path) {
				delete(p.files, id)
			}
		}
	}
	return p.afterWriteErr == nil, p.afterWriteErr
}

func setupEmbyDirectoryTest(t *testing.T, itemType string) (models.EmbyDeletionInput, *embyDirectoryTestProvider) {
	t.Helper()
	previous := db.Db
	t.Cleanup(func() { db.Db = previous })
	config, token, file := setupEmbySnapshotModelTest(t)
	if err := db.Db.Model(config).Update("delete_netdisk_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	file.RemoteDirPath, file.ParentId, file.LocalFilePath = "/movies/Work", "work-root", testfs.LocalPath("/strm/movies/Work/movie.strm")
	if err := db.Db.Save(&file).Error; err != nil {
		t.Fatal(err)
	}
	snapshot := snapshotForFile(file)
	itemID := "101"
	if itemType == "Series" || itemType == "Season" {
		snapshot.Item.Type, snapshot.Item.SeasonId, snapshot.Item.SeriesId = "Episode", "200", "300"
		itemID = "200"
		if itemType == "Series" {
			itemID = "300"
		}
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var input models.EmbyDeletionInput
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		var err error
		input, err = CaptureEmbyDeletionTx(tx, models.MediaServerEmby, token.ServerID, itemID, itemType)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(input.Owners) != 1 {
		t.Fatalf("owners=%+v", input.Owners)
	}
	frozen := input.Owners[0].Files[0]
	root := models.EmbyFrozenFile{SourceType: frozen.SourceType, AccountID: frozen.AccountID, AccountIdentity: frozen.AccountIdentity, SyncPathID: frozen.SyncPathID, LocalRoot: frozen.LocalRoot, RemoteRoot: frozen.RemoteRoot, RootFileID: frozen.RootFileID, FileID: "work-root", ParentID: "root", Path: "/movies", FileName: "Work", LocalFilePath: testfs.LocalPath("/strm/movies/Work")}
	scope := models.EmbyDirectoryScope{Root: root, MediaType: itemType, ItemID: itemID, LocalPath: root.LocalFilePath, EvidenceKind: "emby_physical_ancestor", Ancestors: []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: "root", ParentID: "0", Path: "/movies"}}}
	input.CleanupPolicy = models.CurrentEmbyCleanupPolicy()
	input.DirectoryScopes = []models.EmbyDirectoryScope{scope}
	saveEmbyDirectoryTestEvidence(t, &input, []models.EmbyDirectoryScope{scope}, nil)
	provider := &embyDirectoryTestProvider{embyDeleteTestProvider: &embyDeleteTestProvider{files: map[string]models.EmbyRemoteFile{frozen.FileID: embyRemoteFromFrozen(frozen)}}, root: models.EmbyRemoteFile{FileID: root.FileID, ParentID: root.ParentID, Path: root.Path, FileName: root.FileName, IsDir: true}}
	return input, provider
}

func saveEmbyDirectoryTestEvidence(t *testing.T, input *models.EmbyDeletionInput, scopes []models.EmbyDirectoryScope, scoped []models.EmbyScopedFile) {
	t.Helper()
	if scoped == nil {
		scoped = []models.EmbyScopedFile{}
	}
	for i := range input.Owners {
		envelope := models.EmbyMetadataEnvelope{Version: 2, ExclusiveFiles: []models.EmbyFrozenFile{}, ScopedFiles: scoped, DirectoryScopes: scopes}
		input.Owners[i].Evidence.SidecarsJSON = models.EmbyJSON(envelope)
		if err := db.Db.Model(&models.EmbyItemEvidence{}).Where("id = ?", input.Owners[i].Evidence.ID).Update("sidecars_json", input.Owners[i].Evidence.SidecarsJSON).Error; err != nil {
			t.Fatal(err)
		}
		// 测试显式改写历史夹具后重新读取自动更新时间，避免跨秒时身份比较失真。
		if err := db.Db.First(&input.Owners[i].Evidence, input.Owners[i].Evidence.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func embyDirectoryPlan(t *testing.T, input models.EmbyDeletionInput, provider *embyDirectoryTestProvider, verifier EmbyDeletionVerifier) models.EmbyDeletionPlan {
	t.Helper()
	plan, err := BuildEmbyDeletionPlan(t.Context(), input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, verifier)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func embyDirectoryTargetsOnly(plan models.EmbyDeletionPlan) []models.EmbyDeletionTarget {
	var targets []models.EmbyDeletionTarget
	for _, target := range plan.Targets {
		if target.Kind == "directory" {
			targets = append(targets, target)
		}
	}
	return targets
}

func TestEmbyDirectoryUnknownContentsAndConstantConfirmation(t *testing.T) {
	for _, itemType := range []string{"Movie", "Season", "Series"} {
		t.Run(itemType, func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, itemType)
			provider.files["unknown-video"] = models.EmbyRemoteFile{FileID: "unknown-video", Path: "/movies/Work", FileName: "other.mp4"}
			provider.files["unknown-attachment"] = models.EmbyRemoteFile{FileID: "unknown-attachment", Path: "/movies/Work/attachment", FileName: "readme.txt"}
			ctx, release, err := BeginEmbyDeletionExecution(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			plan, err := BuildEmbyDeletionPlan(ctx, input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, allowEmbyDeleteTest)
			if err != nil {
				t.Fatal(err)
			}
			targets := embyDirectoryTargetsOnly(plan)
			if len(targets) != 1 || provider.listReads != 0 || provider.rootReads != 1 {
				t.Fatalf("plan=%+v list=%d root=%d", plan, provider.listReads, provider.rootReads)
			}
			if len(targets[0].CoveredKeys) != 1 || len(plan.Targets) != 2 {
				t.Fatalf("unknown contents fabricated individual targets: %+v", plan.Targets)
			}
			prepared := 0
			result := ExecuteEmbyDeletionDirectory(ctx, plan, targets[0], provider, allowEmbyDeleteTest, func() error { prepared++; return nil })
			if result.Outcome != models.EmbyDeletionDeleted || provider.rootWrites != 1 || provider.rootReads != 3 || provider.fileReads != 0 || provider.listReads != 0 || prepared != 1 || len(provider.files) != 0 {
				t.Fatalf("result=%+v provider=%+v prepared=%d", result, provider, prepared)
			}
		})
	}
}

func TestEmbyDirectoryBoundaryPolicyAndPlanningRetainers(t *testing.T) {
	for _, name := range []string{"no historical root", "episode", "video", "sync root", "nested remote root", "nested local root", "cross account", "live user", "failed user query", "known retained user"} {
		t.Run(name, func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, "Movie")
			verify := EmbyDeletionVerifier(allowEmbyDeleteTest)
			switch name {
			case "no historical root":
				saveEmbyDirectoryTestEvidence(t, &input, []models.EmbyDirectoryScope{}, nil)
			case "episode":
				input.ItemType = "Episode"
			case "video":
				input.ItemType = "Video"
			case "sync root":
				input.DirectoryScopes[0].Root.FileID = "root"
				saveEmbyDirectoryTestEvidence(t, &input, input.DirectoryScopes, nil)
			case "nested remote root", "nested local root":
				nested := models.SyncPath{SourceType: input.DirectoryScopes[0].Root.SourceType, AccountId: input.DirectoryScopes[0].Root.AccountID, BaseCid: "nested", RemotePath: "/movies/Work/Nested", LocalPath: testfs.LocalPath("/strm-other")}
				if name == "nested local root" {
					nested.RemotePath, nested.LocalPath = "/elsewhere", testfs.LocalPath("/strm/movies/Work/nested")
				}
				if err := db.Db.Create(&nested).Error; err != nil {
					t.Fatal(err)
				}
			case "cross account":
				input.DirectoryScopes[0].Root.AccountIdentity = "other-account"
			case "live user":
				verify = func(context.Context, models.EmbyDeletionInput, models.EmbyDeletionTarget) error {
					return ErrEmbyDeleteUnverified
				}
			case "failed user query":
				if err := db.Db.Migrator().DropTable(&models.EmbyMediaSyncFile{}); err != nil {
					t.Fatal(err)
				}
			case "known retained user":
				addEmbyDirectoryRetainedUser(t, input, false)
			}
			if name == "sync root" {
				plan, err := BuildEmbyDeletionPlan(t.Context(), input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, verify)
				if err == nil || len(plan.Targets) != 0 || provider.rootWrites != 0 {
					t.Fatalf("invalid historical root entered planning: %+v err=%v", plan, err)
				}
				return
			}
			plan := embyDirectoryPlan(t, input, provider, verify)
			if len(embyDirectoryTargetsOnly(plan)) != 0 || provider.rootWrites != 0 {
				t.Fatalf("unsafe directory accepted: %+v", plan)
			}
		})
	}
}

func addEmbyDirectoryRetainedUser(t *testing.T, input models.EmbyDeletionInput, completed bool) models.EmbyFrozenFile {
	t.Helper()
	file := input.Owners[0].Files[0]
	file.SyncFileID, file.FileID, file.PickCode, file.FileName = 0, "other-file", "other-code", "other.mkv"
	file.LocalFilePath = testfs.LocalPath("/strm/movies/Work/other.strm")
	row := models.SyncFile{SourceType: file.SourceType, AccountId: file.AccountID, SyncPathId: file.SyncPathID, FileId: file.FileID, ParentId: file.ParentID, RemoteDirPath: file.Path, LocalFilePath: file.LocalFilePath, FileName: file.FileName, FileSize: file.FileSize, ContentSHA1: file.SHA1, ModifiedAt: file.MTime, V115PickCode: file.PickCode, IsVideo: true}
	if err := db.Db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	file.SyncFileID = row.ID
	item := models.EmbyMediaItem{ItemId: "999", ItemIdInt: 999, ServerId: input.ServerID, Type: "Movie", Generation: 1, Path: file.LocalFilePath}
	evidence := models.EmbyItemEvidence{ServerID: input.ServerID, ServerConfigKey: input.ServerConfigKey, ItemID: item.ItemId, Generation: 1, ItemJSON: models.EmbyJSON(item), FilesJSON: models.EmbyJSON([]models.EmbyFrozenFile{file}), SidecarsJSON: `{"version":2,"exclusive_files":[],"scoped_files":[],"directory_scopes":[]}`}
	if err := db.Db.Create(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	item.SnapshotID = evidence.ID
	if err := db.Db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	state := models.EmbyItemState{ServerID: input.ServerID, ItemID: item.ItemId, SnapshotID: evidence.ID, Generation: 1, Deleted: completed}
	if err := db.Db.Create(&state).Error; err != nil {
		t.Fatal(err)
	}
	link := models.EmbyMediaSyncFile{EmbyItemId: item.ItemId, SyncFileId: row.ID, SnapshotID: evidence.ID}
	if err := db.Db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	if completed {
		parent := models.EmbyWebhookRecord{BaseModel: models.BaseModel{ID: 999}, MediaServerType: input.MediaServerType, ServerID: input.ServerID, ServerConfigKey: input.ServerConfigKey, ItemID: "999", Status: models.EmbyWebhookDone}
		if err := db.Db.Create(&parent).Error; err != nil {
			t.Fatal(err)
		}
		success := models.EmbyWebhookTarget{RecordID: parent.ID, ServerID: input.ServerID, ServerConfigKey: input.ServerConfigKey, TargetKey: EmbyDeletionFileKey(file), Outcome: models.EmbyDeletionDeleted}
		if err := db.Db.Create(&success).Error; err != nil {
			t.Fatal(err)
		}
	}
	return file
}

func TestEmbyDirectoryCompletedLedgerAndReappearance(t *testing.T) {
	for _, reappeared := range []bool{false, true} {
		t.Run(map[bool]string{false: "old completed member absent", true: "completed member reappears"}[reappeared], func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, "Movie")
			file := addEmbyDirectoryRetainedUser(t, input, true)
			if reappeared {
				provider.files[file.FileID] = embyRemoteFromFrozen(file)
			}
			plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
			if got := len(embyDirectoryTargetsOnly(plan)); got != map[bool]int{false: 1, true: 0}[reappeared] || provider.fileReads != 1 {
				t.Fatalf("directory count=%d read=%d plan=%+v", got, provider.fileReads, plan)
			}
		})
	}
}

func TestEmbyDirectoryHighestProvenRootAndEscapedSubtree(t *testing.T) {
	input, provider := setupEmbyDirectoryTest(t, "Series")
	child := input.DirectoryScopes[0]
	child.Root.Path, child.Root.FileName, child.Root.FileID, child.Root.ParentID = "/movies/Work", "Season", "season-root", "work-root"
	child.Root.LocalFilePath, child.LocalPath = testfs.LocalPath("/strm/movies/Work/Season"), testfs.LocalPath("/strm/movies/Work/Season")
	child.Ancestors = append(slices.Clone(child.Ancestors), models.EmbyDirectoryAncestor{FileID: "work-root", ParentID: "root", Path: "/movies/Work"})
	input.DirectoryScopes = append([]models.EmbyDirectoryScope{child}, input.DirectoryScopes...)
	saveEmbyDirectoryTestEvidence(t, &input, input.DirectoryScopes, nil)
	plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
	roots := embyDirectoryTargetsOnly(plan)
	if len(roots) != 1 || roots[0].File.FileID != "work-root" {
		t.Fatalf("roots=%+v", roots)
	}
	// 分隔边界和 SQL 通配符都不能扩大子树。
	for _, directory := range []string{"/movies/Work-other", "/movies/Work_%", "/movies/Work/sub", "movies/Work/sub"} {
		row := models.SyncFile{SourceType: providerSource(input), AccountId: input.DirectoryScopes[0].Root.AccountID, RemoteDirPath: directory, FileId: directory, FileName: "extra.mkv"}
		if err := db.Db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	files, err := ListEmbyDirectoryLedgerFiles(t.Context(), *roots[0].Directory)
	if err != nil || len(files) != 3 {
		t.Fatalf("files=%+v err=%v", files, err)
	}
}

func providerSource(input models.EmbyDeletionInput) models.SourceType {
	return input.Owners[0].Files[0].SourceType
}

func TestEmbyDirectoryRecoveryAndLastGuard(t *testing.T) {
	for _, name := range []string{"absent", "moved", "replaced", "read failure", "ambiguous deleted", "root remains", "new nested root", "attempt persistence failure"} {
		t.Run(name, func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, "Movie")
			plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
			roots := embyDirectoryTargetsOnly(plan)
			if len(roots) != 1 {
				t.Fatalf("directory not planned: %+v", plan)
			}
			target := roots[0]
			beforeSend := func() error { return nil }
			want := models.EmbyDeletionUnresolved
			writes := 0
			switch name {
			case "absent":
				provider.rootAbsent = true
				want = models.EmbyDeletionAlreadyAbsent
			case "moved":
				provider.root.Path = "/movies/Elsewhere"
			case "replaced":
				provider.root.FileID = "new-root"
			case "read failure":
				provider.rootErr = errors.New("unavailable")
				want = models.EmbyDeletionFailed
			case "ambiguous deleted":
				provider.afterWriteErr = context.DeadlineExceeded
				want, writes = models.EmbyDeletionFailed, 1
			case "root remains":
				provider.keepRoot = true
				want, writes = models.EmbyDeletionFailed, 1
			case "new nested root":
				provider.beforeRootSend = func() {
					if err := db.Db.Create(&models.SyncPath{SourceType: target.File.SourceType, AccountId: target.File.AccountID, BaseCid: "new-mount", RemotePath: path.Join(embyDirectoryFullPath(*target.Directory), "new"), LocalPath: "/elsewhere"}).Error; err != nil {
						t.Fatal(err)
					}
				}
				want = models.EmbyDeletionFailed
			case "attempt persistence failure":
				beforeSend = func() error { return errors.New("cannot persist attempt") }
				want = models.EmbyDeletionFailed
			}
			result := ExecuteEmbyDeletionDirectory(t.Context(), plan, target, provider, allowEmbyDeleteTest, beforeSend)
			if result.Outcome != want || provider.rootWrites != writes || provider.fileReads != 0 {
				t.Fatalf("result=%+v want=%s writes=%d reads=%d", result, want, provider.rootWrites, provider.fileReads)
			}
			if name == "ambiguous deleted" {
				provider.afterWriteErr = nil
				result = ExecuteEmbyDeletionDirectory(t.Context(), plan, target, provider, allowEmbyDeleteTest, beforeSend)
				if result.Outcome != models.EmbyDeletionAlreadyAbsent || provider.rootWrites != 1 || provider.fileReads != 0 {
					t.Fatalf("uncertain root recovery repeated write or child stat: %+v provider=%+v", result, provider)
				}
			}
		})
	}
}

func TestEmbyDirectoryUncertainRootKnownMemberRecovery(t *testing.T) {
	for _, name := range []string{"original remains", "member absent", "member moved", "member replaced"} {
		t.Run(name, func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, "Movie")
			plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
			target := embyDirectoryTargetsOnly(plan)[0]
			file := input.Owners[0].Files[0]
			switch name {
			case "member absent":
				delete(provider.files, file.FileID)
			case "member moved":
				remote := provider.files[file.FileID]
				remote.Path = "/movies/Elsewhere"
				provider.files[file.FileID] = remote
			case "member replaced":
				remote := provider.files[file.FileID]
				remote.SHA1 = "replacement"
				provider.files[file.FileID] = remote
			}
			result := ExecuteEmbyDeletionDirectory(t.Context(), plan, target, provider, allowEmbyDeleteTest, func() error { return nil }, true)
			if name == "member moved" || name == "member replaced" {
				if result.Outcome != models.EmbyDeletionUnresolved || provider.rootWrites != 0 {
					t.Fatalf("unsafe recovery: %+v provider=%+v", result, provider)
				}
			} else if result.Outcome != models.EmbyDeletionDeleted || provider.rootWrites != 1 {
				t.Fatalf("verified recovery: %+v provider=%+v", result, provider)
			}
			if provider.fileReads != 1 {
				t.Fatalf("known member reads=%d", provider.fileReads)
			}
		})
	}
}

func TestEmbyDirectoryAbsentRecoverySkipsListingButKeepsVerification(t *testing.T) {
	for _, reject := range []bool{false, true} {
		name := "confirmed absent"
		if reject {
			name = "live verification rejected"
		}
		t.Run(name, func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, "Movie")
			plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
			target := embyDirectoryTargetsOnly(plan)[0]
			provider.rootAbsent = true
			verified := 0
			verify := func(ctx context.Context, gotInput models.EmbyDeletionInput, got models.EmbyDeletionTarget) error {
				verified++
				if got.Directory != nil || got.File != target.File || got.Key != target.Key || gotInput.ItemID != input.ItemID || !slices.Equal(got.Owners, target.Owners) {
					t.Fatal("absence verification lost original identity or requested a missing inventory")
				}
				if reject {
					return ErrEmbyDeleteUnverified
				}
				return ctx.Err()
			}
			result := ExecuteEmbyDeletionDirectory(t.Context(), plan, target, provider, verify, func() error {
				t.Fatal("absence confirmation reached deletion")
				return nil
			}, true)
			want := models.EmbyDeletionAlreadyAbsent
			if reject {
				want = models.EmbyDeletionUnresolved
			}
			if result.Outcome != want || verified != 1 || provider.listReads != 0 || provider.rootWrites != 0 {
				t.Fatalf("result=%+v verified=%d lists=%d writes=%d", result, verified, provider.listReads, provider.rootWrites)
			}
		})
	}
}

func TestEmbyDirectoryRejectsReleasedBarrierAndForeignCoverage(t *testing.T) {
	for _, name := range []string{"released barrier", "foreign coverage", "missing attempt writer"} {
		t.Run(name, func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, "Movie")
			plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
			target := embyDirectoryTargetsOnly(plan)[0]
			beforeSend := func() error { return nil }
			switch name {
			case "released barrier":
				provider.beforeRootSend = func() {
					if err := db.Db.Model(&models.EmbyItemState{}).Where("item_id = ?", "101").Update("deleted", false).Error; err != nil {
						t.Fatal(err)
					}
				}
			case "foreign coverage":
				foreign := plan.Targets[0]
				foreign.File.Path = "/outside"
				foreign.Key = EmbyDeletionFileKey(foreign.File)
				plan.Targets = append(plan.Targets, foreign)
				target.CoveredKeys = append(target.CoveredKeys, foreign.Key)
				for i := range plan.Targets {
					if plan.Targets[i].Kind == "directory" {
						plan.Targets[i] = target
					}
				}
			case "missing attempt writer":
				beforeSend = nil
			}
			result := ExecuteEmbyDeletionDirectory(t.Context(), plan, target, provider, allowEmbyDeleteTest, beforeSend)
			if result.Outcome == models.EmbyDeletionDeleted || provider.rootWrites != 0 {
				t.Fatalf("unsafe directory write: %+v", result)
			}
		})
	}
}

type embyDirectoryLocationProvider struct {
	*embyDirectoryTestProvider
	locations     map[string]models.EmbyRemoteFile
	locationReads int
	locationErr   error
}

func (p *embyDirectoryLocationProvider) LocateDirectory(_ context.Context, id string) (models.EmbyRemoteFile, error) {
	p.locationReads++
	if p.locationErr != nil {
		return models.EmbyRemoteFile{}, p.locationErr
	}
	remote, ok := p.locations[id]
	if !ok {
		return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
	}
	return remote, nil
}

func TestEmbyDirectoryProtectedRootLocationsAndBoundedReuse(t *testing.T) {
	for _, name := range []string{"outside", "moved inside", "not located", "released scope", "expired reads"} {
		t.Run(name, func(t *testing.T) {
			input, base := setupEmbyDirectoryTest(t, "Movie")
			scope := input.DirectoryScopes[0]
			protected := models.SyncPath{SourceType: scope.Root.SourceType, AccountId: scope.Root.AccountID, BaseCid: "protected", RemotePath: "/elsewhere", LocalPath: "/other-strm"}
			if err := db.Db.Create(&protected).Error; err != nil {
				t.Fatal(err)
			}
			provider := &embyDirectoryLocationProvider{embyDirectoryTestProvider: base, locations: map[string]models.EmbyRemoteFile{"protected": {FileID: "protected", ParentID: "0", Path: "/", FileName: "elsewhere", IsDir: true}}}
			if name == "moved inside" {
				provider.locations["protected"] = models.EmbyRemoteFile{FileID: "protected", ParentID: "work-root", Path: "/movies/Work", FileName: "moved-mount", IsDir: true}
			}
			if name == "not located" {
				provider.locationErr = errors.New("unavailable")
			}
			ctx, invalidate := beginEmbyDirectoryChecks(t.Context())
			defer invalidate()
			plan, err := BuildEmbyDeletionPlan(ctx, input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, allowEmbyDeleteTest)
			if err != nil {
				t.Fatal(err)
			}
			if name == "moved inside" || name == "not located" {
				if len(embyDirectoryTargetsOnly(plan)) != 0 || provider.rootWrites != 0 || provider.locationReads != 1 {
					t.Fatalf("unsafe root plan=%+v provider=%+v", plan, provider)
				}
				return
			}
			if len(embyDirectoryTargetsOnly(plan)) != 1 {
				t.Fatalf("directory not planned: %+v", plan)
			}
			if _, _, err := embyPrepareDirectory(ctx, scope, provider); err != nil || provider.locationReads != 1 || provider.rootReads != 1 {
				t.Fatalf("preflight not reused: %v root=%d known=%d", err, provider.rootReads, provider.locationReads)
			}
			if name == "released scope" {
				invalidate()
				if _, _, err := embyPrepareDirectory(ctx, scope, provider); !errors.Is(err, ErrEmbyDeleteUnverified) {
					t.Fatalf("released read reused: %v", err)
				}
			}
			if name == "expired reads" {
				checks := ctx.Value(embyDirectoryChecksKey{}).(*embyDirectoryChecks)
				checks.mu.Lock()
				for key, read := range checks.reads {
					read.at = read.at.Add(-time.Minute)
					checks.reads[key] = read
				}
				checks.mu.Unlock()
				if _, _, err := embyPrepareDirectory(ctx, scope, provider); err != nil || provider.locationReads != 2 || provider.rootReads != 2 {
					t.Fatalf("expired preflight not refreshed: %v root=%d known=%d", err, provider.rootReads, provider.locationReads)
				}
			}
		})
	}
}

func TestEmbyDirectoryScopedSeasonMetadata(t *testing.T) {
	for _, itemType := range []string{"Season", "Series"} {
		t.Run(itemType, func(t *testing.T) {
			input, provider := setupEmbyDirectoryTest(t, itemType)
			season := input.DirectoryScopes[0]
			season.MediaType, season.ItemID = "Season", "200"
			row := models.SyncFile{SourceType: season.Root.SourceType, AccountId: season.Root.AccountID, SyncPathId: season.Root.SyncPathID, FileId: "season-poster", ParentId: "root", RemoteDirPath: "/movies", FileName: "season01-poster.jpg", LocalFilePath: path.Join(season.Root.LocalRoot, "season01-poster.jpg"), FileSize: 25, ModifiedAt: 9, ContentSHA1: "poster-hash", IsMeta: true}
			if err := db.Db.Create(&row).Error; err != nil {
				t.Fatal(err)
			}
			file, err := freezeEmbyFile(db.Db, row, "", row.LocalFilePath)
			if err != nil || file.Reason != "" {
				t.Fatalf("poster=%+v err=%v", file, err)
			}
			scoped := models.EmbyScopedFile{File: file, ScopeType: "Season", ScopeItemID: "200", ScopeDirectoryKey: EmbyDirectoryScopeKey(season)}
			input.ScopedFiles = []models.EmbyScopedFile{scoped}
			scopes := append(slices.Clone(input.DirectoryScopes), season)
			saveEmbyDirectoryTestEvidence(t, &input, scopes, []models.EmbyScopedFile{scoped})
			plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
			index := slices.IndexFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "scoped_metadata" })
			if index < 0 {
				t.Fatalf("missing season artwork: %+v", plan)
			}
			if plan.Targets[index].CoveredBy != "" {
				t.Fatal("external season artwork incorrectly covered by root")
			}
			if err := validateEmbyDeletionTarget(t.Context(), plan, plan.Targets[index]); err != nil {
				t.Fatal(err)
			}
			newUser := models.EmbyMediaItem{ItemId: "988", ItemIdInt: 988, ServerId: input.ServerID, Type: "Episode", SeasonId: "200", SeriesId: "300", SnapshotID: 999, Generation: 1}
			if err := db.Db.Create(&newUser).Error; err != nil {
				t.Fatal(err)
			}
			if err := validateEmbyScopedDeletionTarget(t.Context(), plan, plan.Targets[index]); err == nil {
				t.Fatal("new retained season member lost artwork")
			}
		})
	}
}

func TestListEmbyDirectoryLedgerFilesMultiPageNoSkipsOrDuplicates(t *testing.T) {
	input, _ := setupEmbyDirectoryTest(t, "Movie")
	scope := input.DirectoryScopes[0]
	initial, err := ListEmbyDirectoryLedgerFiles(t.Context(), scope)
	if err != nil {
		t.Fatalf("initial ListEmbyDirectoryLedgerFiles failed: %v", err)
	}
	const extraCount = EmbyDirectoryLedgerPageSize*2 + 150
	batch := make([]models.SyncFile, 0, extraCount+10)
	for i := 1; i <= extraCount; i++ {
		batch = append(batch, models.SyncFile{
			SourceType:    scope.Root.SourceType,
			AccountId:     scope.Root.AccountID,
			SyncPathId:    scope.Root.SyncPathID,
			FileId:        fmt.Sprintf("sub-file-%d", i),
			ParentId:      scope.Root.FileID,
			RemoteDirPath: path.Join(embyDirectoryFullPath(scope), "Extras"),
			FileName:      fmt.Sprintf("extra-%04d.mkv", i),
		})
	}
	// 同级干扰目录不应被子树分页扫入。
	for i := 1; i <= 5; i++ {
		batch = append(batch, models.SyncFile{
			SourceType:    scope.Root.SourceType,
			AccountId:     scope.Root.AccountID,
			SyncPathId:    scope.Root.SyncPathID,
			FileId:        fmt.Sprintf("sibling-file-%d", i),
			ParentId:      "root",
			RemoteDirPath: embyDirectoryFullPath(scope) + "-sibling",
			FileName:      fmt.Sprintf("sibling-%d.mkv", i),
		})
	}
	if err := db.Db.CreateInBatches(&batch, 200).Error; err != nil {
		t.Fatal(err)
	}
	// 删除少量记录制造 ID 空洞。
	if err := db.Db.Where("file_id IN ?", []string{"sub-file-10", "sub-file-500"}).Delete(&models.SyncFile{}).Error; err != nil {
		t.Fatal(err)
	}

	pages := 0
	maxPageLen := 0
	seen := map[uint]bool{}
	if err := ForEachEmbyDirectoryLedgerFilesPage(t.Context(), scope, EmbyDirectoryLedgerPageSize, func(page []models.SyncFile) error {
		pages++
		if len(page) > maxPageLen {
			maxPageLen = len(page)
		}
		for _, row := range page {
			if seen[row.ID] {
				t.Fatalf("duplicate sync_file ID %d across pages", row.ID)
			}
			seen[row.ID] = true
		}
		return nil
	}); err != nil {
		t.Fatalf("ForEachEmbyDirectoryLedgerFilesPage failed: %v", err)
	}
	if pages < 3 || maxPageLen > EmbyDirectoryLedgerPageSize {
		t.Fatalf("pages=%d maxPageLen=%d want >=3 pages bounded by %d", pages, maxPageLen, EmbyDirectoryLedgerPageSize)
	}
	all, err := ListEmbyDirectoryLedgerFiles(t.Context(), scope)
	if err != nil {
		t.Fatalf("ListEmbyDirectoryLedgerFiles failed: %v", err)
	}
	wantTotal := len(initial) + extraCount - 2
	if len(all) != wantTotal || len(seen) != wantTotal {
		t.Fatalf("len(all)=%d len(seen)=%d want=%d", len(all), len(seen), wantTotal)
	}
}

func TestEmbyDirectoryBlocksPromotionWhenOwnerUnconfirmedOrSupplementUnresolved(t *testing.T) {
	t.Run("unconfirmed_sibling_owner_or_supplement_issue_falls_back_to_file_delete", func(t *testing.T) {
		input, provider := setupEmbyDirectoryTest(t, "Season")
		// 同季新增第 2 个未确认来源的剧集成员（具备有效元数据外壳但无已确认文件）。
		unconfirmedOwner := models.EmbyDeletionOwner{
			Item: models.EmbyMediaItem{
				ItemId:   "102",
				ServerId: input.ServerID,
				Type:     "Episode",
				SeasonId: "200",
				SeriesId: "300",
			},
			Evidence: models.EmbyItemEvidence{
				SourcesJSON:  "[]",
				SidecarsJSON: input.Owners[0].Evidence.SidecarsJSON,
			},
		}
		inputWithUnconfirmed := input
		inputWithUnconfirmed.Owners = append(slices.Clone(input.Owners), unconfirmedOwner)

		plan, err := buildEmbyDeletionPlan(t.Context(), inputWithUnconfirmed, nil, nil, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, allowEmbyDeleteTest)
		if err != nil {
			t.Fatalf("buildEmbyDeletionPlan failed: %v", err)
		}
		if slices.ContainsFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" }) {
			t.Fatalf("存在未确认成员时不得升级为整目录删除：targets=%+v issues=%v", plan.Targets, plan.Issues)
		}
		if !slices.ContainsFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "video" && target.CoveredBy == "" }) {
			t.Fatalf("已确认成员应安全降级回逐文件删除：targets=%+v", plan.Targets)
		}

		// 单成员补查出现 source_unresolved 时（即便已有部分已确认文件）也不得升级为整目录删除。
		extraIssues := []string{"source_unresolved:source_lookup_retries_exhausted:source_1:101"}
		planWithSupplementIssue, err := buildEmbyDeletionPlan(t.Context(), input, nil, extraIssues, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, allowEmbyDeleteTest)
		if err != nil {
			t.Fatalf("buildEmbyDeletionPlan with supplement issue failed: %v", err)
		}
		if slices.ContainsFunc(planWithSupplementIssue.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" }) {
			t.Fatalf("存在 source_unresolved 补查失败时不得升级为整目录删除：targets=%+v issues=%v", planWithSupplementIssue.Targets, planWithSupplementIssue.Issues)
		}
		if !slices.Contains(planWithSupplementIssue.Issues, extraIssues[0]) {
			t.Fatalf("supplement issue 应保留在 plan.Issues 中：%v", planWithSupplementIssue.Issues)
		}

		// candidate_unresolved 同样必须阻断整目录升级，并被 ValidateEmbyDirectoryTarget 拦截。
		validPlan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
		dirIdx := slices.IndexFunc(validPlan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" })
		if dirIdx < 0 {
			t.Fatalf("预期正常计划包含目录目标：%+v", validPlan.Targets)
		}
		validPlan.Issues = append(validPlan.Issues, "candidate_unresolved")
		if err := ValidateEmbyDirectoryTarget(t.Context(), validPlan, validPlan.Targets[dirIdx]); err == nil {
			t.Fatal("存在 candidate_unresolved 时 ValidateEmbyDirectoryTarget 必须拒绝整目录删除")
		}
	})

	t.Run("additional_part_unconfirmed_and_scoped_metadata_with_invalid_video_block_directory", func(t *testing.T) {
		// 1. Movie 的附加分段 Video（PartOfItemID == scope.ItemID）缺少确认文件时，必须阻断 Movie 整目录删除。
		movieInput, movieProvider := setupEmbyDirectoryTest(t, "Movie")
		partOwner := models.EmbyDeletionOwner{
			Item: models.EmbyMediaItem{
				ItemId:       "101-part2",
				ServerId:     movieInput.ServerID,
				Type:         "Video",
				PartOfItemID: movieInput.ItemID,
			},
			Evidence: models.EmbyItemEvidence{
				SourcesJSON:  "[]",
				SidecarsJSON: models.EmbyJSON(models.EmbyMetadataEnvelope{Version: 2, ExclusiveFiles: []models.EmbyFrozenFile{}, ScopedFiles: []models.EmbyScopedFile{}, DirectoryScopes: []models.EmbyDirectoryScope{}}),
			},
		}
		movieInput.Owners = append(slices.Clone(movieInput.Owners), partOwner)
		moviePlan, err := buildEmbyDeletionPlan(t.Context(), movieInput, nil, nil, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return movieProvider, nil }, allowEmbyDeleteTest)
		if err != nil {
			t.Fatalf("buildEmbyDeletionPlan(Movie+Part) failed: %v", err)
		}
		if slices.ContainsFunc(moviePlan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" }) {
			t.Fatalf("附加分段 Video 未确认时不得升级为 Movie 整目录删除：targets=%+v issues=%v", moviePlan.Targets, moviePlan.Issues)
		}

		// 2. Season owner 仅有 scoped_metadata 或带 Reason 的异常视频目标时，不得误判为已确认而整删目录。
		seasonInput, seasonProvider := setupEmbyDirectoryTest(t, "Season")
		seasonScope := seasonInput.DirectoryScopes[0]
		validSeasonPlan := embyDirectoryPlan(t, seasonInput, seasonProvider, allowEmbyDeleteTest)
		dirIdx := slices.IndexFunc(validSeasonPlan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" })
		if dirIdx < 0 {
			t.Fatalf("missing season directory target: %+v", validSeasonPlan.Targets)
		}
		badOwner := models.EmbyDeletionOwner{
			Item: models.EmbyMediaItem{
				ItemId:   "202",
				ServerId: seasonInput.ServerID,
				Type:     "Episode",
				SeasonId: "200",
				SeriesId: "300",
			},
			Evidence: models.EmbyItemEvidence{
				SourcesJSON:  "[]",
				SidecarsJSON: seasonInput.Owners[0].Evidence.SidecarsJSON,
			},
		}
		badOwnerRef := embyOwnerRef(badOwner)
		mutated := validSeasonPlan
		mutated.Input.Owners = append(slices.Clone(validSeasonPlan.Input.Owners), badOwner)
		mutated.Targets = append(slices.Clone(validSeasonPlan.Targets),
			models.EmbyDeletionTarget{Key: "scoped:season-poster", Kind: "scoped_metadata", Owners: []models.EmbyDeletionOwnerRef{badOwnerRef}},
			models.EmbyDeletionTarget{Key: "bad-video-outside", Kind: "video", Owners: []models.EmbyDeletionOwnerRef{badOwnerRef}, Reason: "missing_account"},
		)
		if !embyDirectoryHasUnconfirmedOwners(mutated, seasonScope) {
			t.Fatal("仅有 scoped_metadata 与带 Reason 异常视频目标的 owner 必须被 embyDirectoryHasUnconfirmedOwners 阻断")
		}
	})
}

func TestEmbyDirectoryBlocksUnmanagedLedgerVideo(t *testing.T) {
	input, provider := setupEmbyDirectoryTest(t, "Movie")
	scope := input.DirectoryScopes[0]
	unmanaged := models.SyncFile{
		SourceType:    scope.Root.SourceType,
		AccountId:     scope.Root.AccountID,
		SyncPathId:    scope.Root.SyncPathID,
		FileId:        "unmanaged-video-fid",
		ParentId:      scope.Root.FileID,
		RemoteDirPath: embyDirectoryFullPath(scope),
		FileName:      "bonus-feature.mkv",
		IsVideo:       true,
	}
	if err := db.Db.Create(&unmanaged).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 规划阶段应阻断目录升级，保留原视频逐文件删除。
	plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
	if slices.ContainsFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" }) {
		t.Fatalf("账本存在未纳入计划的受管视频时不应生成目录目标：%+v", plan.Targets)
	}

	// 2. 即使目录计划先于该视频生成，执行阶段 embyVerifyCompletedDirectoryMembers 也必须拦截且不删目录。
	if err := db.Db.Delete(&unmanaged).Error; err != nil {
		t.Fatal(err)
	}
	planBefore := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
	dirIdx := slices.IndexFunc(planBefore.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" })
	if dirIdx < 0 {
		t.Fatalf("删除未纳管视频后应可生成目录目标：%+v", planBefore.Targets)
	}
	unmanaged.ID = 0
	if err := db.Db.Create(&unmanaged).Error; err != nil {
		t.Fatal(err)
	}
	res := ExecuteEmbyDeletionDirectory(t.Context(), planBefore, planBefore.Targets[dirIdx], provider, allowEmbyDeleteTest, func() error { return nil })
	if res.Outcome != models.EmbyDeletionUnresolved || provider.rootWrites != 0 {
		t.Fatalf("执行期出现未纳管受管视频必须阻断删目录：res=%+v rootWrites=%d", res, provider.rootWrites)
	}

	// 3. 重叠同步根记录的同一物理视频（如无前导斜杠路径 + 亚秒 mtime 差异）不应误拦合法整目录删除。
	if err := db.Db.Where("file_id = ?", "unmanaged-video-fid").Delete(&models.SyncFile{}).Error; err != nil {
		t.Fatal(err)
	}
	orig := input.Owners[0].Files[0]
	overlapping := models.SyncFile{
		SourceType:    orig.SourceType,
		AccountId:     orig.AccountID,
		SyncPathId:    orig.SyncPathID + 99,
		FileId:        orig.FileID,
		ParentId:      orig.ParentID,
		RemoteDirPath: strings.TrimPrefix(orig.Path, "/"),
		FileName:      orig.FileName,
		V115PickCode:  orig.PickCode,
		ContentSHA1:   orig.SHA1,
		FileSize:      orig.FileSize,
		ModifiedAt:    orig.MTime + 50, // 同秒内亚秒差异
		IsVideo:       true,
	}
	if err := db.Db.Create(&overlapping).Error; err != nil {
		t.Fatal(err)
	}
	planOverlap := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
	if !slices.ContainsFunc(planOverlap.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" }) {
		t.Fatalf("重叠同步根记录的同一物理视频不应误拦整目录删除：targets=%+v", planOverlap.Targets)
	}

	// 4. 百度补查来源（FileID 为数字 fsid）与账本行（FileID 为全路径、PickCode 为数字 fsid）应判定为同一物理视频。
	baiduPlanned := models.EmbyFrozenFile{
		SourceType: models.SourceTypeBaiduPan, AccountID: 7, AccountIdentity: "bd-acc",
		FileID: "123456789", ParentID: "/movies/Work", Path: "/movies/Work", FileName: "movie.mkv",
		PickCode: "123456789", SHA1: "AABBCC", FileSize: 1024, MTime: 1700000000000,
	}
	baiduLedger := models.EmbyFrozenFile{
		SourceType: models.SourceTypeBaiduPan, AccountID: 7, AccountIdentity: "bd-acc",
		FileID: "/movies/Work/movie.mkv", ParentID: "", Path: "movies/Work", FileName: "movie.mkv",
		PickCode: "123456789", SHA1: "aabbcc", FileSize: 1024, MTime: 1700000000250,
	}
	if !embyLedgerVideoCoveredByPlan(baiduLedger, []models.EmbyFrozenFile{baiduPlanned}) {
		t.Fatal("百度补查数字 fsid 与账本路径 FileID 应匹配为同一物理视频")
	}
}

func TestEmbyDirectoryLiveSameNameIdentityChangeBlocksFirstAttempt(t *testing.T) {
	setupRealVerifierEnv := func(t *testing.T) (models.EmbyDeletionInput, *embyDirectoryTestProvider, models.EmbyDeletionPlan, int) {
		t.Helper()
		previous := db.Db
		t.Cleanup(func() { db.Db = previous })
		config, token, file := setupEmbySnapshotModelTest(t)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch strings.TrimPrefix(r.URL.Path, "/emby") {
			case "/System/Ping":
				_, _ = fmt.Fprint(w, `"Emby Server"`)
			case "/System/Info/Public":
				_, _ = fmt.Fprintf(w, `{"Id":%q,"ServerName":"Emby"}`, token.ServerID)
			case "/Items":
				_, _ = fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
			case "/Users":
				_, _ = fmt.Fprint(w, `[{"Id":"u1","Policy":{"EnableAllFolders":true}}]`)
			case "/Library/VirtualFolders":
				_, _ = fmt.Fprint(w, `[]`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)

		config.DeleteNetdiskEnabled = true
		config.ServerURL = server.URL
		if err := db.Db.Save(config).Error; err != nil {
			t.Fatal(err)
		}
		var err error
		token, err = BeginEmbyIndexRead(token.ServerID, config)
		if err != nil {
			t.Fatal(err)
		}

		baseDir := t.TempDir()
		var sp models.SyncPath
		if err := db.Db.First(&sp, file.SyncPathId).Error; err != nil {
			t.Fatal(err)
		}
		sp.LocalPath = baseDir
		if err := db.Db.Save(&sp).Error; err != nil {
			t.Fatal(err)
		}
		localRoot := sp.GetFullLocalPath()
		workLocal := filepath.Join(localRoot, "Work")
		if err := os.MkdirAll(workLocal, 0o755); err != nil {
			t.Fatal(err)
		}
		strmPath := filepath.Join(workLocal, "movie.strm")
		file.RemoteDirPath, file.ParentId, file.LocalFilePath = "/movies/Work", "work-root", strmPath
		if err := db.Db.Save(&file).Error; err != nil {
			t.Fatal(err)
		}
		snapshot := snapshotForFile(file)
		if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
			t.Fatal(err)
		}
		var input models.EmbyDeletionInput
		if err := db.Db.Transaction(func(tx *gorm.DB) error {
			var err error
			input, err = CaptureEmbyDeletionTx(tx, models.MediaServerEmby, token.ServerID, "101", "Movie")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		frozen := input.Owners[0].Files[0]
		root := models.EmbyFrozenFile{
			SourceType: frozen.SourceType, AccountID: frozen.AccountID, AccountIdentity: frozen.AccountIdentity,
			SyncPathID: frozen.SyncPathID, LocalRoot: frozen.LocalRoot, RemoteRoot: frozen.RemoteRoot, RootFileID: frozen.RootFileID,
			FileID: "work-root", ParentID: "root", Path: "/movies", FileName: "Work", LocalFilePath: workLocal,
		}
		scope := models.EmbyDirectoryScope{
			Root: root, MediaType: "Movie", ItemID: "101", LocalPath: workLocal, EvidenceKind: "emby_physical_ancestor",
			Ancestors: []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: "root", ParentID: "0", Path: "/movies"}},
		}
		input.CleanupPolicy = models.CurrentEmbyCleanupPolicy()
		input.DirectoryScopes = []models.EmbyDirectoryScope{scope}
		saveEmbyDirectoryTestEvidence(t, &input, []models.EmbyDirectoryScope{scope}, nil)
		provider := &embyDirectoryTestProvider{
			embyDeleteTestProvider: &embyDeleteTestProvider{files: map[string]models.EmbyRemoteFile{frozen.FileID: embyRemoteFromFrozen(frozen)}},
			root:                   models.EmbyRemoteFile{FileID: root.FileID, ParentID: root.ParentID, Path: root.Path, FileName: root.FileName, IsDir: true},
		}

		plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
		dirIdx := slices.IndexFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" })
		if dirIdx < 0 {
			t.Fatalf("missing directory target: %+v", plan.Targets)
		}
		return input, provider, plan, dirIdx
	}

	t.Run("replaced_same_name_video_blocks_first_attempt_without_extra_stat", func(t *testing.T) {
		input, provider, plan, dirIdx := setupRealVerifierEnv(t)
		orig := input.Owners[0].Files[0]
		// 模拟同名文件被替换为新的 FileID/PickCode（不在存活 Emby 快照中，且 Emby 连接与本地 STRM 核验全部正常通过）。
		provider.files = map[string]models.EmbyRemoteFile{
			"replaced-fid": {
				FileID:   "replaced-fid",
				PickCode: "replaced-pk",
				ParentID: orig.ParentID,
				Path:     orig.Path,
				FileName: orig.FileName,
				FileSize: orig.FileSize,
				MTime:    orig.MTime,
				SHA1:     "different-sha1",
			},
		}
		provider.listReads = 0
		provider.fileReads = 0
		provider.rootWrites = 0

		execCtx, release, err := BeginEmbyDeletionExecution(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		res := ExecuteEmbyDeletionDirectory(newEmbyDeletionVerificationContext(execCtx), plan, plan.Targets[dirIdx], provider, verifyEmbyDeletion, func() error { return nil })
		if res.Outcome != models.EmbyDeletionUnresolved || provider.rootWrites != 0 {
			t.Fatalf("首轮执行发现同名受管文件身份变更必须阻断删目录：res=%+v rootWrites=%d", res, provider.rootWrites)
		}
		if !strings.Contains(res.Reason, "同名受管文件身份已变更") {
			t.Fatalf("阻断原因必须来自同名受管文件身份核验而非网络/前置失败：reason=%q", res.Reason)
		}
		if provider.listReads == 0 {
			t.Fatalf("必须真实调用目录清单核验，实际 listReads=%d", provider.listReads)
		}
		if provider.fileReads != 0 {
			t.Fatalf("复用目录列表核验不应增加逐文件 Stat 请求，实际 fileReads=%d", provider.fileReads)
		}
	})

	t.Run("matching_same_name_video_succeeds_with_real_verifier", func(t *testing.T) {
		_, provider, plan, dirIdx := setupRealVerifierEnv(t)
		provider.listReads = 0
		provider.fileReads = 0
		provider.rootWrites = 0

		execCtx, release, err := BeginEmbyDeletionExecution(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		res := ExecuteEmbyDeletionDirectory(newEmbyDeletionVerificationContext(execCtx), plan, plan.Targets[dirIdx], provider, verifyEmbyDeletion, func() error { return nil })
		if res.Outcome != models.EmbyDeletionDeleted || provider.rootWrites != 1 {
			t.Fatalf("同名受管文件身份一致时应正常删除目录：res=%+v rootWrites=%d", res, provider.rootWrites)
		}
		if provider.listReads == 0 || provider.fileReads != 0 {
			t.Fatalf("应仅通过目录清单核验而不发逐文件 Stat：listReads=%d fileReads=%d", provider.listReads, provider.fileReads)
		}
	})

	t.Run("115_same_name_two_expected_versions_still_allowed", func(t *testing.T) {
		input, provider := setupEmbyDirectoryTest(t, "Movie")
		plan := embyDirectoryPlan(t, input, provider, allowEmbyDeleteTest)
		dirIdx := slices.IndexFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Kind == "directory" })
		if dirIdx < 0 {
			t.Fatalf("missing directory target: %+v", plan.Targets)
		}
		orig := input.Owners[0].Files[0]
		second := orig
		second.FileID = "second-version-fid"
		second.PickCode = "second-version-pk"
		second.SHA1 = "second-version-sha1"
		provider.files[second.FileID] = embyRemoteFromFrozen(second)

		expected := []models.EmbyFrozenFile{orig, second}
		if err := verifyEmbyDirectoryLiveItems(WithEmbyDirectoryProvider(t.Context(), provider), *plan.Targets[dirIdx].Directory, nil, expected...); err != nil {
			t.Fatalf("同目录两个均在本次删除计划中的同名受管版本不应被误判拦截：%v", err)
		}
		// 若目录中又出现第 3 个同名异身份文件，则必须拦截。
		third := orig
		third.FileID = "third-unexpected-fid"
		third.PickCode = "third-unexpected-pk"
		third.SHA1 = "third-unexpected-sha1"
		provider.files[third.FileID] = embyRemoteFromFrozen(third)
		if err := verifyEmbyDirectoryLiveItems(WithEmbyDirectoryProvider(t.Context(), provider), *plan.Targets[dirIdx].Directory, nil, expected...); err == nil {
			t.Fatal("同目录出现计划外的第 3 个同名异身份文件必须阻断")
		}
	})
}
