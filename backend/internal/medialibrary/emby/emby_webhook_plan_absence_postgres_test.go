//go:build integration

package emby

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"qmediasync/internal/models"
)

type embyInitialAbsentInventoryProvider struct{ *embyDeleteTestProvider }

func (embyInitialAbsentInventoryProvider) List(context.Context, models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error) {
	return nil, errors.New("original parent inventory unavailable")
}

func TestEmbyWebhookPostgresInitialAbsenceIsAtomicAndSurvivesReopen(t *testing.T) {
	conn, schema, _, token, snapshot := setupEmbyWebhookPostgres(t)
	var metadata models.SyncFile
	if err := conn.Where("file_id = ?", "video-1").First(&metadata).Error; err != nil {
		t.Fatal(err)
	}
	metadata.BaseModel = models.BaseModel{}
	metadata.FileId, metadata.FileName, metadata.V115PickCode = "nfo-1", "movie.nfo", ""
	metadata.LocalFilePath = filepath.Join(filepath.Dir(snapshot.Item.Path), metadata.FileName)
	metadata.IsVideo, metadata.IsMeta = false, true
	if err := conn.Create(&metadata).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveEmbyWebhook(t.Context(), embyPostgresEnvelope("library.deleted", "9101")); err != nil {
		t.Fatal(err)
	}
	record := webhookModelClaim(t)
	input := webhookModelInput(t, record)
	provider := embyInitialAbsentInventoryProvider{&embyDeleteTestProvider{}}
	factory := func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }
	plan, err := BuildEmbyDeletionPlan(t.Context(), input, factory)
	if err != nil {
		t.Fatal(err)
	}
	plan, absent, err := ConfirmEmbyDeletionPlanInventory(t.Context(), plan, factory, allowEmbyDeleteTest)
	if err != nil || len(plan.Issues) != 0 || len(plan.Targets) != 2 || len(absent) != 2 {
		t.Fatalf("initial absent video and sidecar were not confirmed: plan=%+v absent=%+v err=%v", plan, absent, err)
	}
	assertEmbyWebhookInitialAbsencePersistence(t, record, plan, absent, func() {
		reopenEmbyWebhookPostgres(t, conn, schema)
	})
}
