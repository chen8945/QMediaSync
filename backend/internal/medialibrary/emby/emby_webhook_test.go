package emby

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func setupEmbyWebhookModelTest(t *testing.T) (*models.MediaServerConfig, EmbyIndexToken, models.SyncFile) {
	t.Helper()
	config, token, file := setupEmbySnapshotModelTest(t)
	if err := db.Db.Model(config).Update("delete_netdisk_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	return config, token, file
}

func webhookModelEnvelope(event string, file models.SyncFile) models.EmbyWebhookEnvelope {
	return models.EmbyWebhookEnvelope{MediaServerType: models.MediaServerEmby, Event: event, ServerID: "server-a", ItemID: "101", ItemType: "Movie", ItemPath: file.LocalFilePath, Source: "official"}
}
func webhookModelClaim(t *testing.T) models.EmbyWebhookRecord {
	t.Helper()
	record, err := ClaimEmbyWebhook(t.Context(), models.MediaServerEmby, time.Now().UTC().UnixMilli()+10_000)
	if err != nil || record == nil {
		t.Fatalf("claim: %+v %v", record, err)
	}
	return *record
}
func webhookModelInput(t *testing.T, record models.EmbyWebhookRecord) models.EmbyDeletionInput {
	t.Helper()
	var input models.EmbyDeletionInput
	if err := json.Unmarshal([]byte(record.InputJSON), &input); err != nil {
		t.Fatal(err)
	}
	if err := input.BindMediaServerType(record.MediaServerType); err != nil {
		t.Fatal(err)
	}
	return input
}
func webhookModelPlan(t *testing.T, record models.EmbyWebhookRecord) models.EmbyDeletionPlan {
	t.Helper()
	input := webhookModelInput(t, record)
	provider := &embyDeleteTestProvider{files: map[string]models.EmbyRemoteFile{}}
	for _, owner := range input.Owners {
		for _, file := range owner.Files {
			provider.files[file.FileID] = embyRemoteFromFrozen(file)
		}
	}
	plan, err := BuildEmbyDeletionPlan(t.Context(), input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil })
	if err != nil {
		t.Fatal(err)
	}
	return plan
}
func assertWebhookCount(t *testing.T, model any, want int64) {
	t.Helper()
	var count int64
	if err := db.Db.Model(model).Count(&count).Error; err != nil || count != want {
		t.Fatalf("count %T=%d want%d err%v", model, count, want, err)
	}
}

func TestEmbyWebhookReceiptRollbackAndIndependentEvents(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("receipt fail")
	if err := db.Db.Callback().Create().Before("gorm:create").Register("test:webhook_fail", func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_webhook_records" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); !errors.Is(err, injected) {
		t.Fatal(err)
	}
	db.Db.Callback().Create().Remove("test:webhook_fail")
	var state models.EmbyItemState
	db.Db.First(&state)
	if state.Deleted {
		t.Fatal("failed receipt left barrier")
	}
	assertWebhookCount(t, &models.EmbyWebhookRecord{}, 0)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
			t.Fatal(err)
		}
	}
	assertWebhookCount(t, &models.EmbyWebhookRecord{}, 2)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatal("old read accepted", err)
	}
}

func TestEmbyWebhookEarlyObservationAdoptWithoutIndex(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.new", file)); err != nil {
		t.Fatal(err)
	}
	newRecord := webhookModelClaim(t)
	if err := SaveEmbyObservedEvidence(t.Context(), newRecord, token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	assertWebhookCount(t, &models.EmbyItemEvidence{}, 1)
	assertWebhookCount(t, &models.EmbyMediaItem{}, 0)
	assertWebhookCount(t, &models.EmbyMediaSyncFile{}, 0)
	assertWebhookCount(t, &models.EmbyItemState{}, 0)
	deleted, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file))
	if err != nil {
		t.Fatal(err)
	}
	input := webhookModelInput(t, deleted)
	if len(input.Owners) != 1 || len(input.Owners[0].Files) != 1 || input.Owners[0].Files[0].FileID != file.FileId {
		t.Fatalf("observation not adopted: %+v", input)
	}
	assertWebhookCount(t, &models.EmbyMediaItem{}, 0)
	assertWebhookCount(t, &models.EmbyMediaSyncFile{}, 0)
	if err := SaveEmbyObservedEvidence(t.Context(), newRecord, token, []EmbyItemSnapshot{snapshotForFile(file)}); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatal("late observation accepted", err)
	}
}

func TestEmbyWebhookObservationCannotReplaceNewSnapshot(t *testing.T) {
	config, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	var err error
	token, err = BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.modified", file)); err != nil {
		t.Fatal(err)
	}
	observation := webhookModelClaim(t)
	old := snapshotForFile(file)
	old.Item.Name = "old observed"
	if err := SaveEmbyObservedEvidence(t.Context(), observation, token, []EmbyItemSnapshot{old}); err != nil {
		t.Fatal(err)
	}
	current := snapshotForFile(file)
	current.Item.Name = "new snapshot"
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{current}); err != nil {
		t.Fatal(err)
	}
	record, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file))
	if err != nil {
		t.Fatal(err)
	}
	if got := webhookModelInput(t, record).Owners[0].Item.Name; got != "new snapshot" {
		t.Fatal("adopted stale observation", got)
	}
}

func TestEmbyWebhookClaimRetryRecoveryAndImmutablePlan(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
		t.Fatal(err)
	}
	first := webhookModelClaim(t)
	plan := webhookModelPlan(t, first)
	if err := SaveEmbyWebhookBatchResults(t.Context(), first, "", []models.EmbyDeletionResult{{Key: plan.Targets[0].Key, Outcome: models.EmbyDeletionDeleted}}); err == nil {
		t.Fatal("result without plan accepted")
	}
	if err := SaveEmbyWebhookPlan(t.Context(), first, plan); err != nil {
		t.Fatal(err)
	}
	forged := plan
	forged.Input.Authorized = false
	if err := SaveEmbyWebhookPlan(t.Context(), first, forged); err == nil {
		t.Fatal("immutable input replaced")
	}
	beforeTargets, err := LoadEmbyWebhookTargets(t.Context(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	changedTarget := plan.Targets[0]
	changedTarget.CoveredBy = "unsaved-directory"
	if attempt, err := BeginEmbyWebhookAttempt(t.Context(), first, []models.EmbyDeletionTarget{changedTarget}); attempt != "" || !errors.Is(err, ErrEmbyIdentityAmbiguous) {
		t.Fatalf("same key authorized a changed target: attempt=%q err=%v", attempt, err)
	}
	afterTargets, err := LoadEmbyWebhookTargets(t.Context(), first.ID)
	if err != nil || !slices.Equal(beforeTargets, afterTargets) {
		t.Fatalf("rejected target changed stored attempts or identity: before=%+v after=%+v err=%v", beforeTargets, afterTargets, err)
	}
	attempt, err := BeginEmbyWebhookAttempt(t.Context(), first, plan.Targets)
	if err != nil {
		t.Fatal(err)
	}
	result := models.EmbyDeletionResult{Key: plan.Targets[0].Key, Outcome: models.EmbyDeletionFailed, Reason: "request outcome unknown"}
	if err := SaveEmbyWebhookBatchResults(t.Context(), first, attempt, []models.EmbyDeletionResult{result}); err != nil {
		t.Fatal(err)
	}
	if err := RecoverEmbyWebhookWork(t.Context()); err != nil {
		t.Fatal(err)
	}
	recovered := webhookModelClaim(t)
	if recovered.ClaimToken == first.ClaimToken || recovered.PlanJSON == "" {
		t.Fatal("recovery lost plan or retained old claim")
	}
	if err := FinishEmbyWebhook(t.Context(), first, models.EmbyWebhookDone, "", 0, false); !errors.Is(err, ErrEmbyWebhookClaimLost) {
		t.Fatal("stale claimant won", err)
	}
	targets, err := LoadEmbyWebhookTargets(t.Context(), recovered.ID)
	if err != nil || len(targets) != 1 || targets[0].Attempts != 1 || targets[0].Outcome != models.EmbyDeletionFailed {
		t.Fatalf("results lost %+v %v", targets, err)
	}
	result.Outcome = models.EmbyDeletionDeleted
	if err := SaveEmbyWebhookBatchResults(t.Context(), first, attempt, []models.EmbyDeletionResult{result}); !errors.Is(err, ErrEmbyWebhookClaimLost) {
		t.Fatal("stale claimant saved a batch result", err)
	}
	if _, err := BeginEmbyWebhookAttempt(t.Context(), first, plan.Targets); !errors.Is(err, ErrEmbyWebhookClaimLost) {
		t.Fatal("stale claimant registered another send", err)
	}
	attempt, err = BeginEmbyWebhookAttempt(t.Context(), recovered, plan.Targets)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveEmbyWebhookBatchResults(t.Context(), recovered, attempt, []models.EmbyDeletionResult{result}); err != nil {
		t.Fatal(err)
	}
	result.Outcome = models.EmbyDeletionFailed
	if err := SaveEmbyWebhookBatchResults(t.Context(), recovered, attempt, []models.EmbyDeletionResult{result}); err != nil {
		t.Fatal(err)
	}
	targets, _ = LoadEmbyWebhookTargets(t.Context(), recovered.ID)
	if targets[0].Outcome != models.EmbyDeletionDeleted || targets[0].Attempts != 2 {
		t.Fatal("success overwritten")
	}
	if err := FinishEmbyWebhook(t.Context(), recovered, models.EmbyWebhookRetry, "busy", 0, false); err != nil {
		t.Fatal(err)
	}
	next := webhookModelClaim(t)
	if next.Attempts != 0 {
		t.Fatal("busy consumed attempts")
	}
	reused, err := FindEmbyWebhookSuccess(t.Context(), next, plan.Targets[0])
	if err != nil || reused == nil {
		t.Fatal("success not reused", err)
	}
	changed := plan.Targets[0]
	changed.File.SHA1 = "replacement"
	changed.Key = EmbyDeletionFileKey(changed.File)
	if result, err := FindEmbyWebhookSuccess(t.Context(), next, changed); err != nil || result != nil {
		t.Fatal("new physical generation reused", err)
	}
}

func TestEmbyWebhookPlanRejectsUnsupportedFrozenInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*models.EmbyDeletionInput)
	}{
		{name: "missing_policy", mutate: func(input *models.EmbyDeletionInput) { input.CleanupPolicy = models.EmbyCleanupPolicy{} }},
		{name: "old_policy", mutate: func(input *models.EmbyDeletionInput) { input.CleanupPolicy.Version = 1 }},
		{name: "unknown_policy", mutate: func(input *models.EmbyDeletionInput) { input.CleanupPolicy.Version = 3 }},
		{name: "old_metadata_array", mutate: func(input *models.EmbyDeletionInput) { input.Owners[0].Evidence.SidecarsJSON = "[]" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, token, file := setupEmbyWebhookModelTest(t)
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
				t.Fatal(err)
			}
			if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
				t.Fatal(err)
			}
			record := webhookModelClaim(t)
			plan := webhookModelPlan(t, record)
			tc.mutate(&plan.Input)
			record.InputJSON = models.EmbyJSON(plan.Input)
			if err := db.Db.Model(&record).Update("input_json", record.InputJSON).Error; err != nil {
				t.Fatal(err)
			}
			if err := SaveEmbyWebhookPlan(t.Context(), record, plan); err == nil {
				t.Fatal("unsupported frozen input was saved as a runnable plan")
			}
			var saved models.EmbyWebhookRecord
			if err := db.Db.First(&saved, record.ID).Error; err != nil {
				t.Fatal(err)
			}
			if saved.PlanJSON != "" || saved.InputJSON != record.InputJSON {
				t.Fatal("rejection rewrote frozen data or saved a partial plan")
			}
			assertWebhookCount(t, &models.EmbyWebhookTarget{}, 0)
		})
	}
}

func TestEmbyWebhookAuthorizationSnapshotAndSurvival(t *testing.T) {
	config, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	db.Db.Model(config).Update("delete_netdisk_enabled", false)
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
		t.Fatal(err)
	}
	record := webhookModelClaim(t)
	db.Db.Model(config).Update("delete_netdisk_enabled", true)
	if record.Authorized || webhookModelInput(t, record).Authorized {
		t.Fatal("receipt authorization elevated")
	}
	if err := AdmitEmbyWebhookSurvivors(t.Context(), record, []string{"101"}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatal("pre-admission read accepted", err)
	}
	assertWebhookCount(t, &models.EmbyMediaItem{}, 1)
	if err := FinalizeEmbyWebhookLocal(t.Context(), record, []string{"101"}); err != nil {
		t.Fatal(err)
	}
	assertWebhookCount(t, &models.EmbyMediaItem{}, 1)
}

func TestEmbyWebhookObservedNewPriorityAndRunningFollowup(t *testing.T) {
	_, _, file := setupEmbyWebhookModelTest(t)
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.new", file)); err != nil {
		t.Fatal(err)
	}
	first := webhookModelClaim(t)
	if first.Event != "library.new" {
		t.Fatal("early observation delayed")
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.new", file)); err != nil {
		t.Fatal(err)
	}
	second := webhookModelClaim(t)
	if second.ID == first.ID || second.Event != "library.new" {
		t.Fatal("new event during running lost")
	}
	if err := MarkEmbyWebhookObserved(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := FinishEmbyWebhook(t.Context(), first, models.EmbyWebhookRetry, "busy", 0, false); err != nil {
		t.Fatal(err)
	}
	next := webhookModelClaim(t)
	if next.Event != "library.deleted" {
		t.Fatal("observed busy sync starved deletion")
	}
}

func TestEmbyWebhookSidecarsUseOnlyPredatingEvidence(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "historical", true: "replaced before receipt"}[replace], func(t *testing.T) {
			_, token, file := setupEmbyWebhookModelTest(t)
			meta := file
			meta.BaseModel = models.BaseModel{}
			meta.FileId = "meta-old"
			meta.FileName = "movie.nfo"
			meta.LocalFilePath = strings.TrimSuffix(file.LocalFilePath, ".strm") + ".nfo"
			meta.IsVideo = false
			meta.IsMeta = true
			meta.V115PickCode = "meta"
			if err := db.Db.Create(&meta).Error; err != nil {
				t.Fatal(err)
			}
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
				t.Fatal(err)
			}
			if replace {
				if err := db.Db.Model(&meta).Updates(map[string]any{"file_id": "meta-new", "content_sha1": "new-sha"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			record, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file))
			if err != nil {
				t.Fatal(err)
			}
			input := webhookModelInput(t, record)
			if len(input.Sidecars) != 1 || input.Sidecars[0].FileID != "meta-old" {
				t.Fatal("receipt manufactured history", input.Sidecars)
			}
			remote := embyRemoteFromFrozen(input.Sidecars[0])
			if replace {
				remote.FileID = "meta-new"
				remote.SHA1 = "new-sha"
			}
			video := input.Owners[0].Files[0]
			provider := &embyDeleteTestProvider{files: map[string]models.EmbyRemoteFile{video.FileID: embyRemoteFromFrozen(video), remote.FileID: remote}}
			plan, err := BuildEmbyDeletionPlan(t.Context(), input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil })
			if err != nil {
				t.Fatal(err)
			}
			// 干净优先策略：更新/替换过的专属旁车具备可靠物理身份时随视频一并纳入清理，不产生阻塞性 issue。
			if len(plan.Targets) != 2 || len(plan.Issues) != 0 {
				t.Fatalf("targets=%d issues=%v want 2 targets and 0 issues", len(plan.Targets), plan.Issues)
			}
			// 若快照阶段已显式标 Reason 禁止删除该旁车，选项 B 绝不得绕过提权删除。
			blockedInput := input
			blockedInput.Sidecars = slices.Clone(input.Sidecars)
			blockedInput.Sidecars[0].Reason = "explicit_block"
			blockedPlan, err := BuildEmbyDeletionPlan(t.Context(), blockedInput, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil })
			if err != nil {
				t.Fatal(err)
			}
			if len(blockedPlan.Targets) != 1 {
				t.Fatalf("带 Reason 阻断的旁车被选项 B 绕过: %+v", blockedPlan.Targets)
			}
		})
	}
}

func TestEmbyWebhookRejectsMalformedSidecarEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sidecars string
	}{
		{name: "empty"},
		{name: "whitespace", sidecars: " \n\t"},
		{name: "invalid_json", sidecars: "{"},
		{name: "legacy_empty_array", sidecars: `[]`},
		{name: "legacy_file_array", sidecars: `[{"file_id":"sidecar-1"}]`},
		{name: "unversioned_object", sidecars: `{"file_id":"not-an-envelope"}`},
		{name: "unsupported_version", sidecars: `{"version":1,"exclusive_files":[],"scoped_files":[],"directory_scopes":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, token, file := setupEmbyWebhookModelTest(t)
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
				t.Fatal(err)
			}
			var before models.EmbyItemState
			if err := db.Db.First(&before).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Model(&models.EmbyItemEvidence{}).Where("id > 0").Update("sidecars_json", tc.sidecars).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err == nil {
				t.Fatal("malformed sidecar evidence authorized deletion")
			}
			assertWebhookCount(t, &models.EmbyWebhookRecord{}, 0)
			assertWebhookCount(t, &models.EmbyWebhookTarget{}, 0)
			assertWebhookCount(t, &models.EmbyMediaItem{}, 1)
			assertWebhookCount(t, &models.EmbyMediaSyncFile{}, 1)
			var after models.EmbyItemState
			if err := db.Db.First(&after, before.ID).Error; err != nil || after != before {
				t.Fatalf("rejected receipt changed item state: before=%+v after=%+v err=%v", before, after, err)
			}
		})
	}
}

func TestEmbyWebhookPlanFailureAndBackupLimitRollback(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	envelope := webhookModelEnvelope("library.deleted", file)
	envelope.DeepMountPaths = strings.Repeat("x", models.EmbyWebhookMaxStoredBytes)
	if _, err := SaveEmbyWebhook(t.Context(), envelope); err == nil {
		t.Fatal("oversized receipt saved")
	}
	assertWebhookCount(t, &models.EmbyWebhookRecord{}, 0)
	var state models.EmbyItemState
	db.Db.First(&state)
	if state.Deleted {
		t.Fatal("oversize left barrier")
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
		t.Fatal(err)
	}
	record := webhookModelClaim(t)
	plan := webhookModelPlan(t, record)
	injected := errors.New("target fail")
	db.Db.Callback().Create().Before("gorm:create").Register("test:target_fail", func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_webhook_targets" {
			tx.AddError(injected)
		}
	})
	t.Cleanup(func() { db.Db.Callback().Create().Remove("test:target_fail") })
	if err := SaveEmbyWebhookPlan(t.Context(), record, plan); !errors.Is(err, injected) {
		t.Fatal(err)
	}
	assertWebhookCount(t, &models.EmbyWebhookTarget{}, 0)
	var saved models.EmbyWebhookRecord
	db.Db.First(&saved, record.ID)
	if saved.PlanJSON != "" {
		t.Fatal("partial plan persisted")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := FinishEmbyWebhook(cancelled, record, models.EmbyWebhookDone, "", 0, false); err == nil {
		t.Fatal("cancelled storage succeeded")
	}
}

func TestEmbyWebhookDeepCandidatesNeverExpandConfirmedScope(t *testing.T) {
	for _, tc := range []struct {
		name       string
		candidate  models.EmbyWebhookCandidate
		wantStatus string
		confirmed  bool
		issue      string
	}{
		{name: "known pickcode", candidate: models.EmbyWebhookCandidate{PickCode: "p1"}, wantStatus: models.EmbyWebhookPending, confirmed: true},
		{name: "unknown part", candidate: models.EmbyWebhookCandidate{Path: "/unverified/other.mkv"}, wantStatus: models.EmbyWebhookPending, issue: "candidate_unresolved"},
		{name: "known path wrong identity", candidate: models.EmbyWebhookCandidate{PickCode: "other"}, wantStatus: models.EmbyWebhookUnresolved, issue: "candidate_identity_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, token, file := setupEmbyWebhookModelTest(t)
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
				t.Fatal(err)
			}
			if tc.name == "known path wrong identity" {
				tc.candidate.Path = file.LocalFilePath
			}
			envelope := webhookModelEnvelope("deep.delete", file)
			envelope.Candidates = []models.EmbyWebhookCandidate{tc.candidate}
			record, err := SaveEmbyWebhook(t.Context(), envelope)
			if err != nil {
				t.Fatal(err)
			}
			input := webhookModelInput(t, record)
			if record.Status != tc.wantStatus || len(input.Owners) != 1 || len(input.Owners[0].Files) != 1 {
				t.Fatalf("scope/status changed: %+v %+v", record, input)
			}
			if tc.confirmed && len(input.CandidateKeys) != 1 {
				t.Fatal("independent known identity not recognized")
			}
			if tc.issue != "" && !slices.Contains(input.Issues, tc.issue) {
				t.Fatal("missing diagnostic", input.Issues)
			}
		})
	}
	t.Run("directory_scope_mount_path_matches_without_unresolved", func(t *testing.T) {
		input := models.EmbyDeletionInput{
			Owners: []models.EmbyDeletionOwner{{
				Evidence: models.EmbyItemEvidence{SourcesJSON: "[]"},
				Files: []models.EmbyFrozenFile{{
					LocalFilePath: "/strm/shows/WitchHat/S01E01.strm",
					Path:          "/shows/WitchHat",
					FileName:      "S01E01.mkv",
					Reference:     models.EmbySTRMReference{EmbyRoot: "/media/shows", LocalRoot: "/strm/shows", EmbyPath: "/media/shows/WitchHat/S01E01.strm"},
				}, {
					LocalFilePath: "/strm/shows/WitchHat/S01E02.strm",
					Path:          "/shows/WitchHat",
					FileName:      "S01E02.mkv",
					Reference:     models.EmbySTRMReference{EmbyRoot: `\\nas\media\shows`, LocalRoot: "/strm/shows", EmbyPath: `\\nas\media\shows\WitchHat\S01E02.strm`},
				}},
			}},
			DirectoryScopes: []models.EmbyDirectoryScope{{
				LocalPath: "/strm/shows/WitchHat",
				Root:      models.EmbyFrozenFile{Path: "/shows", FileName: "WitchHat", LocalFilePath: "/strm/shows/WitchHat"},
			}},
		}
		for _, mountPath := range []string{"/strm/shows/WitchHat", "/shows/WitchHat", "/media/shows/WitchHat/", "/media/shows/WitchHat/S01E01.strm", `\\NAS\Media\Shows\WitchHat\`} {
			got := input
			if !matchEmbyWebhookCandidates(&got, []models.EmbyWebhookCandidate{{Path: mountPath}}) || len(got.Issues) != 0 {
				t.Fatalf("mountPath=%q 应匹配已知目录或容器路径，不应产生 issue: %v", mountPath, got.Issues)
			}
		}
	})
	t.Run("multi_source_item_path_does_not_false_conflict", func(t *testing.T) {
		sharedEmbyPath := "/media/movies/Demo/main.strm"
		input := models.EmbyDeletionInput{
			Owners: []models.EmbyDeletionOwner{{
				Item:     models.EmbyMediaItem{Path: sharedEmbyPath},
				Evidence: models.EmbyItemEvidence{SourcesJSON: "[]"},
				Files: []models.EmbyFrozenFile{
					{LocalFilePath: "/strm/movies/Demo/main.strm", Path: "/movies/Demo", FileName: "main.mkv", PickCode: "p1", Reference: models.EmbySTRMReference{EmbyPath: sharedEmbyPath}},
					{LocalFilePath: "/strm/movies/Demo/alt.strm", Path: "/movies/Demo", FileName: "alt.mkv", PickCode: "p2", Reference: models.EmbySTRMReference{EmbyPath: sharedEmbyPath}},
				},
			}},
		}
		if !matchEmbyWebhookCandidates(&input, []models.EmbyWebhookCandidate{{Path: sharedEmbyPath, PickCode: "p1"}}) || len(input.Issues) != 0 {
			t.Fatalf("多来源共享 EmbyPath 且主文件 PickCode 匹配时不应误报冲突: issues=%v", input.Issues)
		}
	})
}

func TestEmbyWebhookPayloadAndResultRedactCredentials(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	envelope := webhookModelEnvelope("deep.delete", file)
	secret := "https://user:password@example.test/get?pickcode=p1&token=secret-token#fragment"
	envelope.Candidates = []models.EmbyWebhookCandidate{{Path: secret, PickCode: "p1"}}
	envelope.DeepMountPaths = secret
	record, err := SaveEmbyWebhook(t.Context(), envelope)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"password", "secret-token", "fragment"} {
		if strings.Contains(record.PayloadJSON, value) {
			t.Fatal("credential persisted", value)
		}
	}
	record = webhookModelClaim(t)
	plan := webhookModelPlan(t, record)
	if err := SaveEmbyWebhookPlan(t.Context(), record, plan); err != nil {
		t.Fatal(err)
	}
	attempt, err := BeginEmbyWebhookAttempt(t.Context(), record, plan.Targets)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveEmbyWebhookBatchResults(t.Context(), record, attempt, []models.EmbyDeletionResult{{Key: plan.Targets[0].Key, Outcome: models.EmbyDeletionFailed, Reason: "GET " + secret}}); err != nil {
		t.Fatal(err)
	}
	targets, err := LoadEmbyWebhookTargets(t.Context(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(targets[0].Reason, "password") || strings.Contains(targets[0].Reason, "secret-token") {
		t.Fatal("error leaked credentials")
	}
}

func TestEmbyWebhookNameSanitizationAndDisplayLabel(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	envelope := webhookModelEnvelope("deep.delete", file)
	envelope.ItemName = "Movie\nhttps://user:password@example.test/x" + strings.Repeat("长", 260)
	envelope.SeriesName = "Show\ttitle"
	season, episode := 2, 5
	envelope.ParentIndexNumber, envelope.IndexNumber = &season, &episode
	record, err := SaveEmbyWebhook(t.Context(), envelope)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"password", `\n`, `\t`} {
		if strings.Contains(record.PayloadJSON, value) {
			t.Fatalf("名称未脱敏：%q 仍包含 %q", record.PayloadJSON, value)
		}
	}
	var stored models.EmbyWebhookEnvelope
	if err := json.Unmarshal([]byte(record.PayloadJSON), &stored); err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(stored.ItemName) != 200 || !strings.HasPrefix(stored.ItemName, "Moviehttps://example.test/x") {
		t.Fatalf("条目名称未按控制字符剔除并截断：%q", stored.ItemName)
	}
	if stored.SeriesName != "Showtitle" {
		t.Fatalf("剧名控制字符未剔除：%q", stored.SeriesName)
	}
	if label := stored.DisplayLabel(); label != "Showtitle S02E05" {
		t.Fatalf("日志标签错误：%q", label)
	}
	for _, tc := range []struct {
		envelope models.EmbyWebhookEnvelope
		want     string
	}{
		{models.EmbyWebhookEnvelope{SeriesName: "Show", IndexNumber: &episode}, "Show E05"},
		{models.EmbyWebhookEnvelope{SeriesName: "Show", ParentIndexNumber: &season}, "Show S02"},
		{models.EmbyWebhookEnvelope{ItemType: "Season", SeriesName: "Show", IndexNumber: &season}, "Show S02"},
		{models.EmbyWebhookEnvelope{ItemType: "Season", SeriesName: "Show", ParentIndexNumber: &season}, "Show S02"},
		{models.EmbyWebhookEnvelope{ItemType: "Season", ItemName: "可靠季名", SeriesName: "Show"}, "Show 可靠季名"},
		{models.EmbyWebhookEnvelope{ItemType: "Season", ItemName: "可靠季名"}, "可靠季名"},
		{models.EmbyWebhookEnvelope{ItemName: "Movie"}, "Movie"},
		{models.EmbyWebhookEnvelope{}, ""},
	} {
		if got := tc.envelope.DisplayLabel(); got != tc.want {
			t.Fatalf("DisplayLabel(%+v)=%q want %q", tc.envelope, got, tc.want)
		}
	}
}

func TestEmbyWebhookSeasonLabelPrefersNativeIndexAndKeepsSpecials(t *testing.T) {
	one, zero, largeEpisode := 1, 0, 111
	for _, tc := range []struct {
		name     string
		envelope models.EmbyWebhookEnvelope
		want     string
	}{
		{"native_season", models.EmbyWebhookEnvelope{ItemType: "Season", SeriesName: "Show", IndexNumber: &one, ParentIndexNumber: &zero}, "Show S01"},
		{"special_season", models.EmbyWebhookEnvelope{ItemType: "Season", SeriesName: "Show", IndexNumber: &zero}, "Show S00"},
		{"special_episode", models.EmbyWebhookEnvelope{ItemType: "Episode", SeriesName: "Show", IndexNumber: &largeEpisode, ParentIndexNumber: &zero}, "Show S00E111"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.envelope.DisplayLabel(); got != tc.want {
				t.Fatalf("DisplayLabel(%+v)=%q want %q", tc.envelope, got, tc.want)
			}
		})
	}
}

func TestEmbyWebhookSuccessDoesNotReuseBaiduReplacement(t *testing.T) {
	_, _, _ = setupEmbyWebhookModelTest(t)
	file := models.EmbyFrozenFile{SourceType: models.SourceTypeBaiduPan, AccountID: 7, AccountIdentity: "baidu-user", FileID: "/movies/movie.mkv", Path: "/movies", FileName: "movie.mkv", PickCode: "old-fs-id", FileSize: 1024, MTime: 1234}
	record := models.EmbyWebhookRecord{ServerID: "server-a", ServerConfigKey: "connection", Authorized: true}
	prior := models.EmbyWebhookTarget{RecordID: 1, ServerID: record.ServerID, ServerConfigKey: record.ServerConfigKey, TargetKey: EmbyDeletionFileKey(file), Outcome: models.EmbyDeletionDeleted}
	if err := db.Db.Create(&prior).Error; err != nil {
		t.Fatal(err)
	}
	file.PickCode = "new-fs-id"
	target := models.EmbyDeletionTarget{Key: EmbyDeletionFileKey(file), File: file}
	if result, err := FindEmbyWebhookSuccess(t.Context(), record, target); err != nil || result != nil {
		t.Fatalf("replacement reused old fs_id success: %+v, %v", result, err)
	}
}

func TestEmbyWebhookIndependentObservationsSurviveOtherItemDeletion(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	for _, id := range []string{"101", "102"} {
		envelope := webhookModelEnvelope("library.new", file)
		envelope.ItemID = id
		if _, err := SaveEmbyWebhook(t.Context(), envelope); err != nil {
			t.Fatal(err)
		}
		snapshot := snapshotForFile(file)
		snapshot.Item.ItemId = id
		for i := range snapshot.Sources {
			snapshot.Sources[i].ItemID = id
		}
		if err := SaveEmbyObservedEvidence(t.Context(), webhookModelClaim(t), token, []EmbyItemSnapshot{snapshot}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"101", "102"} {
		envelope := webhookModelEnvelope("library.deleted", file)
		envelope.ItemID = id
		record, err := SaveEmbyWebhook(t.Context(), envelope)
		if err != nil {
			t.Fatal(err)
		}
		input := webhookModelInput(t, record)
		if len(input.Owners) != 1 || input.Owners[0].Item.ItemId != id {
			t.Fatalf("unrelated deletion discarded %s observation: %+v", id, input)
		}
	}
	assertWebhookCount(t, &models.EmbyMediaItem{}, 0)
	assertWebhookCount(t, &models.EmbyMediaSyncFile{}, 0)
}

func TestEmbyWebhookObservationCannotCrossSameItemBarrierAdmission(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.new", file)); err != nil {
		t.Fatal(err)
	}
	if err := SaveEmbyObservedEvidence(t.Context(), webhookModelClaim(t), token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		revision, err := RegisterEmbyDeletionTx(tx, models.MediaServerEmby, "server-a", []string{"101"})
		if err != nil {
			return err
		}
		return AdmitEmbyItemGenerationTx(tx, models.MediaServerEmby, "server-a", "101", revision)
	}); err != nil {
		t.Fatal(err)
	}
	record, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file))
	if err != nil {
		t.Fatal(err)
	}
	if input := webhookModelInput(t, record); len(input.Owners) != 0 {
		t.Fatalf("old observation crossed same-item lifecycle barrier: %+v", input)
	}
}

func TestEmbyWebhookObservationCannotCrossExistingStateBarrierAdmission(t *testing.T) {
	config, token, file := setupEmbyWebhookModelTest(t)
	snapshot := snapshotForFile(file)
	snapshot.Item.Name = "current snapshot"
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	beforeGET, err := BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.modified", file)); err != nil {
		t.Fatal(err)
	}
	snapshot.Item.Name = "observation before lifecycle barrier"
	if err := SaveEmbyObservedEvidence(t.Context(), webhookModelClaim(t), beforeGET, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		revision, err := RegisterEmbyDeletionTx(tx, models.MediaServerEmby, "server-a", []string{"101"})
		if err != nil {
			return err
		}
		return AdmitEmbyItemGenerationTx(tx, models.MediaServerEmby, "server-a", "101", revision)
	}); err != nil {
		t.Fatal(err)
	}
	record, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file))
	if err != nil {
		t.Fatal(err)
	}
	input := webhookModelInput(t, record)
	if len(input.Owners) != 1 || input.Owners[0].Item.Name != "current snapshot" {
		t.Fatalf("observation crossed barrier despite unchanged row/snapshot/generation: %+v", input)
	}
}

func TestEmbyWebhookLocalFinalizationIsExplicitAndConditional(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mutate    func(*testing.T, models.EmbyWebhookRecord)
		ids       []string
		wantError bool
		wantItems int64
	}{
		{name: "authorized protected old item", ids: []string{"101"}, wantItems: 0},
		{name: "no implicit scope", wantItems: 1},
		{name: "unknown ID", ids: []string{"102"}, wantError: true, wantItems: 1},
		{name: "later barrier", ids: []string{"101"}, wantItems: 1, mutate: func(t *testing.T, _ models.EmbyWebhookRecord) {
			if err := db.Db.Transaction(func(tx *gorm.DB) error {
				_, err := RegisterEmbyDeletionTx(tx, models.MediaServerEmby, "server-a", []string{"101"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "restored evidence collision", ids: []string{"101"}, wantError: true, wantItems: 1, mutate: func(t *testing.T, _ models.EmbyWebhookRecord) {
			if err := db.Db.Model(&models.EmbyItemEvidence{}).Where("id > 0").Update("identity_key", "restored-other-object").Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "server replaced at same URL", ids: []string{"101"}, wantError: true, wantItems: 1, mutate: func(t *testing.T, _ models.EmbyWebhookRecord) {
			if err := db.Db.Model(&models.EmbyIndexState{}).Where("id = 1").Update("server_id", "server-b").Error; err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, token, file := setupEmbyWebhookModelTest(t)
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
				t.Fatal(err)
			}
			if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
				t.Fatal(err)
			}
			record := webhookModelClaim(t)
			if tc.mutate != nil {
				tc.mutate(t, record)
			}
			if err := FinalizeEmbyWebhookLocal(t.Context(), record, tc.ids); (err != nil) != tc.wantError {
				t.Fatalf("error=%v wantError=%v", err, tc.wantError)
			}
			assertWebhookCount(t, &models.EmbyMediaItem{}, tc.wantItems)
			assertWebhookCount(t, &models.EmbyMediaSyncFile{}, tc.wantItems)
			assertWebhookCount(t, &models.EmbyItemEvidence{}, 1)
			assertWebhookCount(t, &models.SyncFile{}, 1)
		})
	}
}

func TestEmbyWebhookOversizeDiagnosticsRemainBackupSafe(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
		t.Fatal(err)
	}
	record := webhookModelClaim(t)
	plan := webhookModelPlan(t, record)
	if err := SaveEmbyWebhookPlan(t.Context(), record, plan); err != nil {
		t.Fatal(err)
	}
	reason := strings.Repeat("错误\n", 2<<20)
	attempt, err := BeginEmbyWebhookAttempt(t.Context(), record, plan.Targets)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveEmbyWebhookBatchResults(t.Context(), record, attempt, []models.EmbyDeletionResult{{Key: plan.Targets[0].Key, Outcome: models.EmbyDeletionFailed, Reason: reason}}); err != nil {
		t.Fatal(err)
	}
	if err := FinishEmbyWebhook(t.Context(), record, models.EmbyWebhookUnresolved, reason, 0, true); err != nil {
		t.Fatal(err)
	}
	var saved models.EmbyWebhookRecord
	if err := db.Db.First(&saved, record.ID).Error; err != nil {
		t.Fatal(err)
	}
	targets, err := LoadEmbyWebhookTargets(t.Context(), record.ID)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%+v err=%v", targets, err)
	}
	for _, value := range []string{saved.Reason, targets[0].Reason} {
		if len(value) > 4096 || !utf8.ValidString(value) || !strings.HasSuffix(value, "…") {
			t.Fatalf("unbounded or invalid diagnostic: bytes=%d", len(value))
		}
	}
	for _, value := range []any{saved, targets[0]} {
		encoded, err := json.Marshal(value)
		if err != nil || len(encoded) >= 16<<20 {
			t.Fatalf("backup JSONL limit exceeded: bytes=%d err=%v", len(encoded), err)
		}
	}
}

func TestEmbyWebhookObservationAdoptionRollsBackWithReceipt(t *testing.T) {
	_, token, file := setupEmbyWebhookModelTest(t)
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.new", file)); err != nil {
		t.Fatal(err)
	}
	if err := SaveEmbyObservedEvidence(t.Context(), webhookModelClaim(t), token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("receipt failure after adoption")
	if err := db.Db.Callback().Create().Before("gorm:create").Register("test:adoption_receipt_fail", func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_webhook_records" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Create().Remove("test:adoption_receipt_fail") })
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); !errors.Is(err, injected) {
		t.Fatal(err)
	}
	assertWebhookCount(t, &models.EmbyItemState{}, 0)
	assertWebhookCount(t, &models.EmbyItemEvidence{}, 1)
	assertWebhookCount(t, &models.EmbyMediaItem{}, 0)
	assertWebhookCount(t, &models.EmbyMediaSyncFile{}, 0)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal("rolled-back receipt invalidated token", err)
	}
}

func TestEmbyWebhookSavedSuccessCannotFinalizeReadmittedOrRestoredIdentity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mutate    func(*testing.T, models.EmbyWebhookRecord)
		wantError bool
	}{
		{name: "readmitted surviving item", mutate: func(t *testing.T, record models.EmbyWebhookRecord) {
			if err := AdmitEmbyWebhookSurvivors(t.Context(), record, []string{"101"}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "restored evidence has same row ID and generation", wantError: true, mutate: func(t *testing.T, _ models.EmbyWebhookRecord) {
			if err := db.Db.Model(&models.EmbyItemEvidence{}).Where("id > 0").Update("identity_key", "another-restored-identity").Error; err != nil {
				t.Fatal(err)
			}
		}},
		{name: "connection changed before next sync", wantError: true, mutate: func(t *testing.T, _ models.EmbyWebhookRecord) {
			if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", "https://another-emby.invalid").Error; err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, token, file := setupEmbyWebhookModelTest(t)
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
				t.Fatal(err)
			}
			if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file)); err != nil {
				t.Fatal(err)
			}
			record := webhookModelClaim(t)
			plan := webhookModelPlan(t, record)
			if err := SaveEmbyWebhookPlan(t.Context(), record, plan); err != nil {
				t.Fatal(err)
			}
			attempt, err := BeginEmbyWebhookAttempt(t.Context(), record, plan.Targets)
			if err != nil {
				t.Fatal(err)
			}
			result := models.EmbyDeletionResult{Key: plan.Targets[0].Key, Outcome: models.EmbyDeletionDeleted}
			if err := SaveEmbyWebhookBatchResults(t.Context(), record, attempt, []models.EmbyDeletionResult{result}); err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, record)
			if err := FinalizeEmbyDeletionPlan(t.Context(), plan, []models.EmbyDeletionResult{result}); (err != nil) != tc.wantError {
				t.Fatalf("err=%v wantError=%v", err, tc.wantError)
			}
			assertWebhookCount(t, &models.EmbyMediaItem{}, 1)
			assertWebhookCount(t, &models.EmbyMediaSyncFile{}, 1)
		})
	}
}

func TestRegisterEmbyDeletionTargetsSyncsWebhookDeletionRevisionOnRetry(t *testing.T) {
	_, token, file1 := setupEmbyWebhookModelTest(t)
	file2 := file1
	file2.ID = 0
	file2.FileId = "f-102"
	file2.V115PickCode = "pk-102"
	file2.FileName = "ep02.mkv"
	file2.LocalFilePath = filepath.Join(filepath.Dir(file1.LocalFilePath), "ep02.strm")
	if err := db.Db.Create(&file2).Error; err != nil {
		t.Fatal(err)
	}
	snap1 := snapshotForFile(file1)
	snap1.Item.ItemId = "101"
	snap1.Item.Type = "Episode"
	snap1.Item.ParentId = "201"
	snap1.Item.SeasonId = "201"
	snap1.Item.SeriesId = "200"
	snap2 := snapshotForFile(file2)
	snap2.Item.ItemId = "102"
	snap2.Item.Type = "Episode"
	snap2.Item.ParentId = "201"
	snap2.Item.SeasonId = "201"
	snap2.Item.SeriesId = "200"
	snap2.Sources[0].ID = "source-102"
	snap2.Sources[0].ItemID = "102"
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snap1, snap2}); err != nil {
		t.Fatal(err)
	}
	env := webhookModelEnvelope("library.deleted", file1)
	env.ItemID = "201"
	env.ItemType = "Season"
	env.ItemPath = ""
	if _, err := SaveEmbyWebhook(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	record := webhookModelClaim(t)
	initialRev := record.DeletionRevision
	plan := webhookModelPlan(t, record)
	if len(plan.Targets) < 2 {
		t.Fatalf("期望 2 个视频目标，实际=%d", len(plan.Targets))
	}
	if err := SaveEmbyWebhookPlan(t.Context(), record, plan); err != nil {
		t.Fatal(err)
	}

	// 第 1 轮：ep1(101) 被检出存活并由 AdmitEmbyWebhookSurvivors 释放屏障（Deleted=false），ep2(102) 保持 Deleted=true@R1。
	if err := AdmitEmbyWebhookSurvivors(t.Context(), record, []string{"101"}); err != nil {
		t.Fatalf("第 1 轮放行存活条目失败：%v", err)
	}

	// 第 2 轮重试：重新登记 ep1 目标屏障，必须同步更新 record.DeletionRevision 并将仍处于 R1 的 ep2 一并提升到 R2。
	var ep1Target models.EmbyDeletionTarget
	for _, target := range plan.Targets {
		if len(target.Owners) > 0 && target.Owners[0].ItemID == "101" {
			ep1Target = target
			break
		}
	}
	retryCtx := withEmbyDeletionWebhookRecord(t.Context(), record)
	if err := registerEmbyDeletionTargets(retryCtx, plan, []models.EmbyDeletionTarget{ep1Target}); err != nil {
		t.Fatalf("第 2 轮 registerEmbyDeletionTargets 失败：%v", err)
	}

	var updatedRecord models.EmbyWebhookRecord
	if err := db.Db.First(&updatedRecord, record.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedRecord.DeletionRevision <= initialRev {
		t.Fatalf("重试刷新屏障后 record.DeletionRevision 应推进：before=%d after=%d", initialRev, updatedRecord.DeletionRevision)
	}

	// 第 2 轮中 ep1 再次检出存活时 AdmitEmbyWebhookSurvivors 必须成功（不再因 Revision 不匹配返回 ErrEmbySnapshotStale）。
	if err := AdmitEmbyWebhookSurvivors(t.Context(), record, []string{"101"}); err != nil {
		t.Fatalf("第 2 轮 AdmitEmbyWebhookSurvivors 不应卡死在 ErrEmbySnapshotStale：%v", err)
	}
	// 同时处于 R2 的 ep2 仍可被 FinalizeEmbyWebhookLocal 正常清理（未因主记录版本漂移而跳过）。
	if err := FinalizeEmbyWebhookLocal(t.Context(), record, []string{"102"}); err != nil {
		t.Fatalf("第 2 轮 FinalizeEmbyWebhookLocal(102) 失败：%v", err)
	}
	var count102 int64
	if err := db.Db.Model(&models.EmbyMediaItem{}).Where("item_id = ?", "102").Count(&count102).Error; err != nil {
		t.Fatal(err)
	}
	if count102 != 0 {
		t.Fatalf("同步提升 Revision 后 ep2(102) 应已被 FinalizeEmbyWebhookLocal 清理，剩余=%d", count102)
	}
}

func TestEmbyWebhookObservationRejectsSnapshotCommittedDuringRead(t *testing.T) {
	config, token, file := setupEmbyWebhookModelTest(t)
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshotForFile(file)}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.modified", file)); err != nil {
		t.Fatal(err)
	}
	record := webhookModelClaim(t)
	beforeGET, err := BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	// 同一 STRM 路径换成新物理文件，另一同步在旧 GET 返回前已经提交。
	replacement := file
	replacement.BaseModel = models.BaseModel{}
	replacement.FileId, replacement.V115PickCode = "new-object", "new-pickcode"
	if err := db.Db.Create(&replacement).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(beforeGET, []EmbyItemSnapshot{snapshotForFile(replacement)}); err != nil {
		t.Fatal(err)
	}
	if err := SaveEmbyObservedEvidence(t.Context(), record, beforeGET, []EmbyItemSnapshot{snapshotForFile(file)}); !errors.Is(err, ErrEmbySnapshotStale) {
		t.Fatalf("old GET became trusted evidence after newer item commit: %v", err)
	}
	deleted, err := SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file))
	if err != nil {
		t.Fatal(err)
	}
	input := webhookModelInput(t, deleted)
	if len(input.Owners) != 1 || len(input.Owners[0].Files) != 1 || input.Owners[0].Files[0].FileID != "new-object" {
		t.Fatalf("new snapshot was replaced: %+v", input)
	}
}
