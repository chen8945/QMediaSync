package emby

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

type embyJointTestProvider struct {
	*deletionMatrix
	batches     [][]string
	before      func()
	maxFiles    int
	maxBytes    int
	responseErr error
}

func (p *embyJointTestProvider) BatchLimits() (int, int) {
	if p.maxFiles == 0 {
		return 100, 16 * 1024
	}
	return p.maxFiles, p.maxBytes
}

func (p *embyJointTestProvider) DeleteBatch(ctx context.Context, files []models.EmbyFrozenFile, guard func() error) (bool, error) {
	if p.before != nil {
		p.before()
	}
	if err := guard(); err != nil {
		return false, err
	}
	var batch []string
	for _, file := range files {
		batch = append(batch, file.FileID)
		key := deletionMatrixKey(file.AccountID, file.FileID)
		p.called = append(p.called, key)
		if !p.fail[key] {
			delete(p.remote, key)
		}
	}
	p.batches = append(p.batches, batch)
	return p.responseErr == nil, p.responseErr
}

func setupEmbyJointBatch(t *testing.T) (models.EmbyDeletionPlan, *embyJointTestProvider) {
	t.Helper()
	matrix := setupDeletionMatrix(t, []deletionMatrixVideo{{id: "101", name: "Movie.mkv"}})
	matrix.addFile(t, 1, "nfo", "/movies", "Movie.nfo", false, true, false)
	matrix.addFile(t, 1, "jpg", "/movies", "Movie-poster.jpg", false, true, false)
	matrix.addFile(t, 1, "unknown", "/movies", "notes.txt", false, false, false)
	matrix.observeSidecars(t)
	plan := matrix.plan(t, "101", "Movie")
	if len(plan.Targets) != 3 {
		t.Fatalf("targets=%+v", plan.Targets)
	}
	return plan, &embyJointTestProvider{deletionMatrix: matrix}
}

func TestEmbyJointBatchDeletesVideoAndSidecarsWithOneWrite(t *testing.T) {
	plan, provider := setupEmbyJointBatch(t)
	prepared := 0
	results := ExecuteEmbyDeletionBatch(t.Context(), plan, plan.Targets, provider, allowEmbyDeleteTest, func(targets []models.EmbyDeletionTarget) error {
		prepared++
		if len(targets) != 3 {
			t.Fatalf("prepared=%d", len(targets))
		}
		return nil
	})
	if len(results) != 3 || len(provider.batches) != 1 || len(provider.batches[0]) != 3 || prepared != 1 {
		t.Fatalf("results=%+v batches=%+v prepared=%d", results, provider.batches, prepared)
	}
	for _, result := range results {
		if result.Outcome != models.EmbyDeletionDeleted {
			t.Fatalf("result=%+v", result)
		}
	}
	if _, kept := provider.remote[deletionMatrixKey(1, "unknown")]; !kept {
		t.Fatal("unknown attachment entered file batch")
	}
}

func TestEmbyJointBatchRejectsChangedTargetWithSameKey(t *testing.T) {
	plan, _ := setupEmbyJointBatch(t)
	target := plan.Targets[0]
	target.CoveredBy = "unsaved-directory"
	provider := &releasedEmbyScopeProvider{}
	prepared := 0
	results := ExecuteEmbyDeletionBatch(t.Context(), plan, []models.EmbyDeletionTarget{target}, provider, allowEmbyDeleteTest, func([]models.EmbyDeletionTarget) error {
		prepared++
		return nil
	})
	if len(results) != 1 || results[0].Outcome != models.EmbyDeletionUnresolved || results[0].Reason != ErrEmbyIdentityAmbiguous.Error() {
		t.Fatalf("unsaved target borrowed matching key: %+v", results)
	}
	confirmation := ConfirmEmbyWebhookTargetAbsence(t.Context(), plan, target, provider, allowEmbyDeleteTest)
	if confirmation.Outcome != models.EmbyDeletionUnresolved || confirmation.Reason != ErrEmbyIdentityAmbiguous.Error() {
		t.Fatalf("unsaved target accepted for absence confirmation: %+v", confirmation)
	}
	if prepared != 0 || provider.calls != 0 {
		t.Fatalf("changed target caused external work: prepared=%d provider calls=%d", prepared, provider.calls)
	}
}

func TestEmbyJointBatchRecoversOnlyUnfinishedMember(t *testing.T) {
	plan, provider := setupEmbyJointBatch(t)
	provider.fail[deletionMatrixKey(1, "file-101")] = true
	provider.responseErr = errors.New("response interrupted after partial deletion")
	results := ExecuteEmbyDeletionBatch(t.Context(), plan, plan.Targets, provider, allowEmbyDeleteTest, func([]models.EmbyDeletionTarget) error { return nil })
	var retry []models.EmbyDeletionTarget
	for _, result := range results {
		index := slices.IndexFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool { return target.Key == result.Key })
		target := plan.Targets[index]
		if target.Kind == "video" {
			if result.Outcome != models.EmbyDeletionFailed {
				t.Fatalf("video=%+v", result)
			}
			retry = append(retry, target)
		} else if result.Outcome != models.EmbyDeletionDeleted {
			t.Fatalf("sidecar=%+v", result)
		}
	}
	clear(provider.fail)
	provider.responseErr = nil
	results = ExecuteEmbyDeletionBatch(t.Context(), plan, retry, provider, allowEmbyDeleteTest, func([]models.EmbyDeletionTarget) error { return nil })
	if len(results) != 1 || results[0].Outcome != models.EmbyDeletionDeleted || len(provider.batches) != 2 || len(provider.batches[1]) != 1 || provider.batches[1][0] != "file-101" {
		t.Fatalf("retry=%+v batches=%+v", results, provider.batches)
	}
}

func TestEmbyJointBatchGuardsAndUnknownUsers(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *models.EmbyDeletionPlan, *embyJointTestProvider)
		before func([]models.EmbyDeletionTarget) error
	}{
		{name: "legacy policy", mutate: func(_ *testing.T, plan *models.EmbyDeletionPlan, _ *embyJointTestProvider) {
			plan.Input.CleanupPolicy = models.EmbyCleanupPolicy{}
		}},
		{name: "new video shares sidecar", mutate: func(t *testing.T, _ *models.EmbyDeletionPlan, p *embyJointTestProvider) {
			p.addFile(t, 1, "new", "/movies", "Movie.mp4", true, false, false)
		}},
		{name: "authorization revoked at send", mutate: func(_ *testing.T, _ *models.EmbyDeletionPlan, p *embyJointTestProvider) {
			p.before = func() {
				db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("delete_netdisk_enabled", false)
			}
		}},
		{name: "attempt write failed", before: func([]models.EmbyDeletionTarget) error { return errors.New("database unavailable") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, provider := setupEmbyJointBatch(t)
			if test.mutate != nil {
				test.mutate(t, &plan, provider)
			}
			before := test.before
			if before == nil {
				before = func([]models.EmbyDeletionTarget) error { return nil }
			}
			results := ExecuteEmbyDeletionBatch(t.Context(), plan, plan.Targets, provider, allowEmbyDeleteTest, before)
			if test.name == "new video shares sidecar" {
				if len(provider.batches) != 1 || !slices.Equal(provider.batches[0], []string{"file-101"}) {
					t.Fatalf("shared sidecars blocked independently authorized video: %+v", provider.batches)
				}
				for _, target := range plan.Targets {
					index := slices.IndexFunc(results, func(result models.EmbyDeletionResult) bool { return result.Key == target.Key })
					if index < 0 || (results[index].Outcome == models.EmbyDeletionDeleted) != (target.Kind == "video") {
						t.Fatalf("shared sidecar result=%+v", results)
					}
				}
				return
			}
			if len(provider.batches) != 0 {
				t.Fatalf("guard allowed delete: %+v", provider.batches)
			}
			for _, result := range results {
				if result.Outcome == models.EmbyDeletionDeleted {
					t.Fatalf("false success=%+v", result)
				}
			}
		})
	}
}

func TestEmbyJointBatchGroupsByPhysicalParentAndLimits(t *testing.T) {
	plan, provider := setupEmbyJointBatch(t)
	factory := func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }
	// 不同 SyncPath 但同真实父目录不必拆包。
	plan.Targets[1].File.SyncPathID++
	groups, err := GroupEmbyDeletionTargets(plan.Targets, factory)
	if err != nil || len(groups) != 1 || len(groups[0]) != 3 {
		t.Fatalf("groups=%+v err=%v", groups, err)
	}
	provider.maxFiles, provider.maxBytes = 2, 16*1024
	groups, err = GroupEmbyDeletionTargets(plan.Targets, factory)
	if err != nil || len(groups) != 2 {
		t.Fatalf("count bound groups=%+v err=%v", groups, err)
	}
	provider.maxFiles = 100
	plan.Targets[2].File.ParentID = "another-parent"
	groups, err = GroupEmbyDeletionTargets(plan.Targets, factory)
	if err != nil || len(groups) != 2 {
		t.Fatalf("parent groups=%+v err=%v", groups, err)
	}
	plan.Targets[1].File.AccountID++
	groups, err = GroupEmbyDeletionTargets(plan.Targets, factory)
	if err != nil || len(groups) != 3 {
		t.Fatalf("account groups=%+v err=%v", groups, err)
	}
	single, err := EmbyDeleteBatchPayloadSize([]models.EmbyFrozenFile{plan.Targets[0].File})
	if err != nil {
		t.Fatal(err)
	}
	provider.maxBytes = single - 1
	if _, err := GroupEmbyDeletionTargets(plan.Targets[:1], factory); err == nil {
		t.Fatal("oversize single target accepted")
	}
}

type releasedEmbyScopeProvider struct{ calls int }

func (p *releasedEmbyScopeProvider) Stat(context.Context, models.EmbyFrozenFile) (models.EmbyRemoteFile, error) {
	p.calls++
	return models.EmbyRemoteFile{}, ErrEmbyRemoteFileAbsent
}

func (p *releasedEmbyScopeProvider) List(context.Context, models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error) {
	p.calls++
	return nil, nil
}

func (p *releasedEmbyScopeProvider) Delete(context.Context, models.EmbyFrozenFile, func() error) (bool, error) {
	p.calls++
	return true, nil
}

func TestEmbyJointBatchReleasedScopeCannotReuseExecution(t *testing.T) {
	plan, _ := setupEmbyJointBatch(t)
	ctx, release, err := BeginEmbyDeletionExecution(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("released execution still accepts work")
	}
	provider := &releasedEmbyScopeProvider{}
	verify := func(context.Context, models.EmbyDeletionInput, models.EmbyDeletionTarget) error {
		t.Fatal("released execution reused live verification")
		return nil
	}
	results := ExecuteEmbyDeletionBatch(ctx, plan, plan.Targets, provider, verify, func([]models.EmbyDeletionTarget) error {
		t.Fatal("released execution registered a new attempt")
		return nil
	})
	if provider.calls != 0 || len(results) != len(plan.Targets) {
		t.Fatalf("released execution performed I/O: calls=%d results=%+v", provider.calls, results)
	}
	for _, result := range results {
		if result.Outcome != models.EmbyDeletionFailed {
			t.Fatalf("released batch outcome=%+v", result)
		}
	}
}

func TestEmbyJointBatchVerificationIncludesAllScopedMetadata(t *testing.T) {
	video := models.EmbyDeletionTarget{Kind: "video", File: models.EmbyFrozenFile{FileID: "video"}}
	first := models.EmbyDeletionTarget{Kind: "scoped_metadata", File: models.EmbyFrozenFile{FileID: "first-season-poster"}}
	second := models.EmbyDeletionTarget{Kind: "scoped_metadata", File: models.EmbyFrozenFile{FileID: "second-season-poster"}}
	for _, targets := range [][]models.EmbyDeletionTarget{{video, first, second}, {first, video, second}} {
		merged := embyDeletionBatchTarget(targets)
		if !slices.Equal(merged.ScopedMetadata, []models.EmbyFrozenFile{first.File, second.File}) {
			t.Fatalf("aggregate lost a season scope: %+v", merged.ScopedMetadata)
		}
		if strings.Contains(models.EmbyJSON(merged), "ScopedMetadata") || strings.Contains(models.EmbyJSON(merged), "second-season-poster") {
			t.Fatal("runtime verification members expanded a frozen target")
		}
	}
}

func TestEmbyDeletionNarrowScopeAllowsDisjointPathsAndSerializesConflicts(t *testing.T) {
	root := t.TempDir()
	const syncPathID uint = 77
	movieAInput := models.EmbyDeletionInput{
		Owners: []models.EmbyDeletionOwner{{
			Files: []models.EmbyFrozenFile{{
				SyncPathID:    syncPathID,
				SourceType:    models.SourceType115,
				AccountID:     1,
				Path:          "/movies/MovieA",
				FileName:      "MovieA.mkv",
				LocalFilePath: filepath.Join(root, "movies", "MovieA", "MovieA.strm"),
			}},
		}},
		DirectoryScopes: []models.EmbyDirectoryScope{{
			LocalPath: filepath.Join(root, "movies", "MovieA"),
			Root: models.EmbyFrozenFile{
				SyncPathID: syncPathID,
				SourceType: models.SourceType115,
				AccountID:  1,
				Path:       "/movies",
				FileName:   "MovieA",
			},
		}},
	}
	movieBInput := models.EmbyDeletionInput{
		Owners: []models.EmbyDeletionOwner{{
			Files: []models.EmbyFrozenFile{{
				SyncPathID:    syncPathID,
				SourceType:    models.SourceType115,
				AccountID:     1,
				Path:          "/movies/MovieB",
				FileName:      "MovieB.mkv",
				LocalFilePath: filepath.Join(root, "movies", "MovieB", "MovieB.strm"),
			}},
		}},
	}

	scopesA := EmbyDeletionScopesForInput(movieAInput, nil)
	scopesB := EmbyDeletionScopesForInput(movieBInput, nil)

	// 1. 同一 SyncPath 内互不重叠的两部电影必须能够并发执行，互不阻塞。
	_, releaseA, err := BeginEmbyDeletionExecution(t.Context(), scopesA...)
	if err != nil {
		t.Fatalf("acquire A: %v", err)
	}
	defer releaseA()

	concurrentDone := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		ctxB, cancelB := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancelB()
		_, releaseB, err := BeginEmbyDeletionExecution(ctxB, scopesB...)
		if err == nil {
			releaseB()
		}
		concurrentDone <- err
	})
	if err := <-concurrentDone; err != nil {
		t.Fatalf("disjoint deletion in same SyncPath was needlessly blocked: %v", err)
	}
	wg.Wait()

	// 2. 与 MovieA 同路径或子树内文件的 STRM 写入必须串行等待。
	childConflictCtx, cancelChild := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancelChild()
	if rel, err := syncscope.Acquire(childConflictCtx,
		syncscope.Scope{SyncPathID: syncPathID, SharedConfig: true},
		syncscope.Scope{SourceType: string(models.SourceType115), AccountID: 1, RemotePath: "/movies/MovieA/sub.srt", LocalPath: filepath.Join(root, "movies", "MovieA", "sub.srt")},
	); !errors.Is(err, context.DeadlineExceeded) {
		if rel != nil {
			rel()
		}
		t.Fatalf("conflicting child path inside deleted directory did not block: err=%v", err)
	}

	// 3. 同一 SyncPath 的整根同步/配置变更（SharedConfig=false）必须与正在进行的删除串行。
	rootSyncCtx, cancelRoot := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancelRoot()
	if rel, err := syncscope.Acquire(rootSyncCtx, syncscope.Scope{
		SyncPathID: syncPathID,
		SourceType: string(models.SourceType115),
		AccountID:  1,
		RemotePath: "/movies",
		LocalPath:  filepath.Join(root, "movies"),
	}); !errors.Is(err, context.DeadlineExceeded) {
		if rel != nil {
			rel()
		}
		t.Fatalf("full sync on same SyncPath did not serialize with deletion: err=%v", err)
	}

	// 4. 释放 A 后，此前冲突的子路径和整根操作应立即获得锁。
	releaseA()
	afterCtx, cancelAfter := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancelAfter()
	relAfter, err := syncscope.Acquire(afterCtx,
		syncscope.Scope{SyncPathID: syncPathID, SharedConfig: true},
		syncscope.Scope{SourceType: string(models.SourceType115), AccountID: 1, RemotePath: "/movies/MovieA/MovieA.mkv", LocalPath: filepath.Join(root, "movies", "MovieA", "MovieA.strm")},
	)
	if err != nil {
		t.Fatalf("conflicting path remained blocked after release: %v", err)
	}
	relAfter()

	// 5. 外部来源尚无远端路径时按账号隔离，不阻塞其他账号的并发任务。
	externalInput := models.EmbyDeletionInput{
		Owners: []models.EmbyDeletionOwner{{
			Evidence: models.EmbyItemEvidence{
				SourcesJSON: `[{"source_type":"115","account_id":10,"account_identity":"acc-10","object_kind":"pickcode","object_id":"pc10"}]`,
			},
		}},
	}
	extScopes := EmbyDeletionScopesForInput(externalInput, nil)
	_, releaseExt, err := BeginEmbyDeletionExecution(t.Context(), extScopes...)
	if err != nil {
		t.Fatalf("acquire external scope: %v", err)
	}
	defer releaseExt()

	otherAccountCtx, cancelOther := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancelOther()
	relOther, err := syncscope.Acquire(otherAccountCtx, syncscope.Scope{
		SourceType: string(models.SourceType115),
		AccountID:  20,
		RemotePath: "/other/movie.mkv",
		LocalPath:  filepath.Join(root, "other", "movie.strm"),
	})
	if err != nil {
		t.Fatalf("unsupplemented external source blocked unrelated account: %v", err)
	}
	relOther()
}

func TestEmbyDeletionNarrowScopeIncludesBothReferenceAndFileLocalPaths(t *testing.T) {
	root := t.TempDir()
	refLocal := filepath.Join(root, "ref", "MovieA.strm")
	fileLocal := filepath.Join(root, "file", "MovieA.strm")

	input := models.EmbyDeletionInput{
		Owners: []models.EmbyDeletionOwner{{
			Files: []models.EmbyFrozenFile{{
				SyncPathID:    88,
				SourceType:    models.SourceType115,
				AccountID:     1,
				Path:          "/movies/MovieA",
				FileName:      "MovieA.mkv",
				LocalFilePath: fileLocal,
				Reference:     models.EmbySTRMReference{LocalPath: refLocal},
			}},
		}},
	}
	scopes := EmbyDeletionScopesForInput(input, nil)
	_, release, err := BeginEmbyDeletionExecution(t.Context(), scopes...)
	if err != nil {
		t.Fatalf("acquire scopes: %v", err)
	}
	defer release()

	for _, protectedPath := range []string{refLocal, fileLocal} {
		conflictCtx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		rel, err := syncscope.Acquire(conflictCtx, syncscope.Scope{LocalPath: protectedPath})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			if rel != nil {
				rel()
			}
			t.Fatalf("路径 %s 未被删除范围保护：err=%v", protectedPath, err)
		}
	}
}
