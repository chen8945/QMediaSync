package emby

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

// 与纯观察历史不同，这些条目都有真实 state→evidence，投影必须由生产重建入口生成。
func seedEmbyStateEvidenceHistory(t *testing.T, token EmbyIndexToken, count int) {
	t.Helper()
	if count == 0 {
		return
	}
	evidence := make([]models.EmbyItemEvidence, 0, count)
	for i := range count {
		id := fmt.Sprint(20000 + i)
		item := models.EmbyMediaItem{ItemId: id, ServerId: token.ServerID, Type: "Episode", SeasonId: "999", SeriesId: "998", Generation: 1}
		evidence = append(evidence, models.EmbyItemEvidence{
			ServerID: token.ServerID, ServerConfigKey: token.ServerConfigKey, ConfigKey: token.ConfigKey,
			ItemID: id, Generation: 1, IdentityKey: "identity-" + id,
			ItemJSON: models.EmbyJSON(item), SourcesJSON: "[]", FilesJSON: "[]", SidecarsJSON: `{"version":2,"exclusive_files":[],"scoped_files":[],"directory_scopes":[]}`,
		})
	}
	if err := db.Db.CreateInBatches(&evidence, 50).Error; err != nil {
		t.Fatal(err)
	}
	states := make([]models.EmbyItemState, 0, count)
	for i, entry := range evidence {
		states = append(states, models.EmbyItemState{
			ServerID: entry.ServerID, ItemID: entry.ItemID, SnapshotID: entry.ID,
			Generation: entry.Generation, IdentityKey: entry.IdentityKey, Revision: token.Revision, Deleted: i%2 == 0,
		})
	}
	if err := db.Db.CreateInBatches(&states, 50).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.RebuildEmbyItemMembership(db.Db); err != nil {
		t.Fatal(err)
	}
}

func TestEmbyItemMembershipHistoryDoesNotScaleReceiptReads(t *testing.T) {
	testEmbyItemMembershipHistoryReads(t, func(t *testing.T) (EmbyIndexToken, models.SyncFile) {
		_, token, file := setupEmbyWebhookModelTest(t)
		return token, file
	})
}

func testEmbyItemMembershipHistoryReads(t *testing.T, setup func(*testing.T) (EmbyIndexToken, models.SyncFile)) {
	baselines := map[string][2]int64{}
	for _, history := range []int{0, 10000} {
		t.Run(fmt.Sprint(history), func(t *testing.T) {
			token, file := setup(t)
			var snapshots []EmbyItemSnapshot
			for _, item := range []models.EmbyMediaItem{
				{ItemId: "101", Type: "Movie"},
				{ItemId: "102", Type: "Video", PartOfItemID: "101"},
				{ItemId: "103", Type: "Movie", VersionOfItemID: "101"},
				{ItemId: "201", Type: "Episode", SeasonId: "200", SeriesId: "300"},
				{ItemId: "202", Type: "Video", PartOfItemID: "201"},
			} {
				snapshot := snapshotForFile(file)
				snapshot.Item.ItemId, snapshot.Item.Type = item.ItemId, item.Type
				snapshot.Item.PartOfItemID, snapshot.Item.VersionOfItemID = item.PartOfItemID, item.VersionOfItemID
				snapshot.Item.SeasonId, snapshot.Item.SeriesId = item.SeasonId, item.SeriesId
				snapshot.Sources[0].ItemID, snapshot.Sources[0].ID = item.ItemId, "source-"+item.ItemId
				snapshot.MembersComplete = false
				snapshots = append(snapshots, snapshot)
			}
			if err := ApplyEmbySnapshots(token, snapshots); err != nil {
				t.Fatal(err)
			}
			seedEmbyStateEvidenceHistory(t, token, history)
			if err := CleanupEmbyLibrarySnapshot(token, "lib", "new-run"); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				kind, id string
				want     []string
			}{
				{"Movie", "101", []string{"101", "102"}},
				{"Episode", "201", []string{"201"}},
				{"Video", "202", []string{"202"}},
				{"Season", "200", []string{"201", "202"}},
				{"Series", "300", []string{"201", "202"}},
			} {
				t.Run(tc.kind, func(t *testing.T) {
					var evidenceRows, membershipRows int64
					type query struct {
						sql  string
						vars []any
					}
					var queries []query
					const callback = "test:membership_receipt_rows"
					if err := db.Db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
						sql := tx.Statement.SQL.String()
						if strings.Contains(sql, "media_server_item_evidences") {
							evidenceRows += tx.RowsAffected
							queries = append(queries, query{sql, slices.Clone(tx.Statement.Vars)})
						}
						if strings.Contains(sql, "media_server_item_memberships") {
							membershipRows += tx.RowsAffected
							queries = append(queries, query{sql, slices.Clone(tx.Statement.Vars)})
						}
					}); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { db.Db.Callback().Query().Remove(callback) })
					envelope := webhookModelEnvelope("library.deleted", file)
					envelope.ItemID, envelope.ItemType = tc.id, tc.kind
					record, err := SaveEmbyWebhook(t.Context(), envelope)
					if err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, owner := range webhookModelInput(t, record).Owners {
						got = append(got, owner.Item.ItemId)
					}
					slices.Sort(got)
					if !slices.Equal(got, tc.want) || evidenceRows != int64(len(tc.want)) {
						t.Fatalf("owners=%v want=%v evidence rows=%d", got, tc.want, evidenceRows)
					}
					counts := [2]int64{evidenceRows, membershipRows}
					if history == 0 {
						baselines[tc.kind] = counts
					} else if counts != baselines[tc.kind] {
						t.Fatalf("unrelated state history scaled receipt reads: rows=%v baseline=%v", counts, baselines[tc.kind])
					}
					if history > 0 && db.Db.Dialector.Name() == "sqlite" {
						for _, query := range queries {
							var plan []struct{ Detail string }
							if err := db.Db.Raw("EXPLAIN QUERY PLAN "+query.sql, query.vars...).Scan(&plan).Error; err != nil {
								t.Fatal(err)
							}
							for _, step := range plan {
								if strings.HasPrefix(step.Detail, "SCAN ") {
									t.Fatalf("receipt scans unrelated history: %s; SQL=%s", step.Detail, query.sql)
								}
								if strings.HasPrefix(step.Detail, "SEARCH e ") && !strings.Contains(step.Detail, "item_id=?") && !strings.Contains(step.Detail, "rowid=?") {
									t.Fatalf("evidence search is not restricted to item or snapshot: %s", step.Detail)
								}
								if strings.HasPrefix(step.Detail, "SEARCH m ") && !strings.Contains(step.Detail, "part_of_item_id=?") && !strings.Contains(step.Detail, "season_id=?") && !strings.Contains(step.Detail, "series_id=?") {
									t.Fatalf("membership search is not restricted to deletion scope: %s", step.Detail)
								}
							}
						}
					}
					t.Logf("history=%d evidence rows=%d membership rows=%d", history, evidenceRows, membershipRows)
				})
			}
		})
	}
}

func TestEmbyItemMembershipFollowsSnapshotAndHistoricalDetach(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%t", blocked), func(t *testing.T) {
			config, token, file := setupEmbyWebhookModelTest(t)
			parent := snapshotForFile(file)
			part := snapshotForFile(file)
			part.Item.ItemId, part.Item.Type, part.Item.PartOfItemID = "102", "Video", "101"
			part.Sources[0].ItemID, part.MembersComplete = "102", false
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent, part}); err != nil {
				t.Fatal(err)
			}
			var before models.EmbyItemMembership
			if err := db.Db.Where("item_id = ?", "102").First(&before).Error; err != nil {
				t.Fatal(err)
			}
			if blocked {
				if err := db.Db.Transaction(func(tx *gorm.DB) error {
					_, err := RegisterEmbyDeletionTx(tx, models.MediaServerEmby, token.ServerID, []string{"102"})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				var err error
				token, err = BeginEmbyIndexRead(token.ServerID, config)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{parent}); err != nil {
				t.Fatal(err)
			}
			var after models.EmbyItemMembership
			if err := db.Db.Where("item_id = ?", "102").First(&after).Error; err != nil {
				t.Fatal(err)
			}
			if blocked && after != before || !blocked && (after.PartOfItemID != "" || after.SnapshotID == before.SnapshotID) {
				t.Fatalf("membership projection disagrees with historical detach: before=%+v after=%+v", before, after)
			}
			var input models.EmbyDeletionInput
			if err := db.Db.Transaction(func(tx *gorm.DB) error {
				var err error
				input, err = CaptureEmbyDeletionTx(tx, models.MediaServerEmby, token.ServerID, "101", "Movie")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			want := 1
			if blocked {
				want++
			}
			if len(input.Owners) != want {
				t.Fatalf("capture lost historical member protection: owners=%+v", input.Owners)
			}
		})
	}
}

func TestEmbyItemMembershipWriteFailureRollsBackSnapshotAndReceipt(t *testing.T) {
	for _, writer := range []string{"apply", "adopt", "detach"} {
		t.Run(writer, func(t *testing.T) {
			config, token, file := setupEmbyWebhookModelTest(t)
			snapshot := snapshotForFile(file)
			if writer == "detach" {
				part := snapshotForFile(file)
				part.Item.ItemId, part.Item.Type, part.Item.PartOfItemID = "102", "Video", "101"
				part.Sources[0].ItemID, part.MembersComplete = "102", false
				if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot, part}); err != nil {
					t.Fatal(err)
				}
			} else if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
				t.Fatal(err)
			}
			snapshot.Item.Name = "new observation"
			if writer == "adopt" {
				var err error
				token, err = BeginEmbyIndexRead(token.ServerID, config)
				if err != nil {
					t.Fatal(err)
				}
				saveEmbyMembershipObservation(t, token, snapshot)
			}
			before := readEmbyMembershipTables(t)
			injected := errors.New("injected membership failure")
			const callback = "test:membership_write_failure"
			if err := db.Db.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "media_server_item_memberships" {
					row, ok := tx.Statement.Dest.(*models.EmbyItemMembership)
					if writer != "detach" || ok && row.ItemID == "102" {
						tx.AddError(injected)
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Db.Callback().Create().Remove(callback) })
			var err error
			if writer == "adopt" {
				_, err = SaveEmbyWebhook(t.Context(), webhookModelEnvelope("library.deleted", file))
			} else {
				err = ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot})
			}
			if !errors.Is(err, injected) {
				t.Fatalf("projection write failure ignored: %v", err)
			}
			if after := readEmbyMembershipTables(t); !reflect.DeepEqual(before, after) {
				t.Fatal("projection failure partially committed state, evidence, index, links or receipt")
			}
		})
	}
}

func readEmbyMembershipTables(t *testing.T) []any {
	t.Helper()
	var states []models.EmbyItemState
	var evidence []models.EmbyItemEvidence
	var index []models.EmbyMediaItem
	var links []models.EmbyMediaSyncFile
	var membership []models.EmbyItemMembership
	var records []models.EmbyWebhookRecord
	rows := []any{&states, &evidence, &index, &links, &membership, &records}
	for _, dest := range rows {
		if err := db.Db.Order("id").Find(dest).Error; err != nil {
			t.Fatal(err)
		}
	}
	return rows
}

func TestEmbyItemMembershipReusedItemMatchesJSON(t *testing.T) {
	for _, test := range []struct {
		name    string
		item    models.EmbyMediaItem
		mutate  func(*models.EmbyItemState, *models.EmbyItemEvidence, *models.EmbyMediaItem)
		wantErr bool
	}{
		{name: "movie zero values", item: models.EmbyMediaItem{Type: "Movie"}},
		{name: "video part", item: models.EmbyMediaItem{Type: "Video", PartOfItemID: "100"}},
		{name: "episode membership", item: models.EmbyMediaItem{Type: "Episode", SeasonId: "200", SeriesId: "300", Name: "剧集"}},
		{name: "invalid UTF-8 uses JSON normalization", item: models.EmbyMediaItem{Type: "Episode", SeasonId: "bad\xff"}},
		{name: "state mismatch", wantErr: true, mutate: func(state *models.EmbyItemState, _ *models.EmbyItemEvidence, _ *models.EmbyMediaItem) {
			state.SnapshotID++
		}},
		{name: "zero evidence", wantErr: true, mutate: func(state *models.EmbyItemState, evidence *models.EmbyItemEvidence, _ *models.EmbyMediaItem) {
			state.SnapshotID, evidence.ID = 0, 0
		}},
		{name: "item server mismatch", wantErr: true, mutate: func(_ *models.EmbyItemState, _ *models.EmbyItemEvidence, item *models.EmbyMediaItem) {
			item.ServerId = "other"
		}},
		{name: "item generation mismatch", wantErr: true, mutate: func(_ *models.EmbyItemState, _ *models.EmbyItemEvidence, item *models.EmbyMediaItem) {
			item.Generation++
		}},
		{name: "GUID identity", mutate: func(state *models.EmbyItemState, evidence *models.EmbyItemEvidence, item *models.EmbyMediaItem) {
			state.ItemID, evidence.ItemID, item.ItemId = "aaaaaaaa111122223333444444444444", "aaaaaaaa111122223333444444444444", "aaaaaaaa111122223333444444444444"
		}},
		{name: "zero GUID remains invalid", wantErr: true, mutate: func(state *models.EmbyItemState, evidence *models.EmbyItemEvidence, item *models.EmbyMediaItem) {
			state.ItemID, evidence.ItemID, item.ItemId = "00000000000000000000000000000000", "00000000000000000000000000000000", "00000000000000000000000000000000"
		}},
		{name: "invalid item ID", wantErr: true, mutate: func(state *models.EmbyItemState, evidence *models.EmbyItemEvidence, item *models.EmbyMediaItem) {
			state.ItemID, evidence.ItemID, item.ItemId = "invalid", "invalid", "invalid"
		}},
		{name: "invalid server UTF-8 remains rejected", wantErr: true, mutate: func(state *models.EmbyItemState, evidence *models.EmbyItemEvidence, item *models.EmbyMediaItem) {
			state.ServerID, evidence.ServerID, item.ServerId = "bad\xff", "bad\xff", "bad\xff"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := test.item
			item.ItemId, item.ServerId, item.Generation = "101", "server-a", 2
			evidence := models.EmbyItemEvidence{BaseModel: models.BaseModel{ID: 7}, ItemID: item.ItemId, ServerID: item.ServerId, ServerConfigKey: "connection", Generation: item.Generation, IdentityKey: "identity"}
			state := models.EmbyItemState{ItemID: item.ItemId, ServerID: item.ServerId, SnapshotID: evidence.ID, Generation: item.Generation, IdentityKey: evidence.IdentityKey}
			if test.mutate != nil {
				test.mutate(&state, &evidence, &item)
			}
			evidence.ItemJSON = models.EmbyJSON(item)
			decoded, decodeErr := models.MakeEmbyItemMembershipFromItem(state, evidence, nil)
			reused, reuseErr := models.MakeEmbyItemMembershipFromItem(state, evidence, &item)
			if (decodeErr != nil) != test.wantErr || (reuseErr != nil) != test.wantErr {
				t.Fatalf("want error=%t: JSON=%v reused=%v", test.wantErr, decodeErr, reuseErr)
			}
			if !test.wantErr && decoded != reused {
				t.Fatalf("reused projection differs from saved JSON: decoded=%+v reused=%+v", decoded, reused)
			}
			if !test.wantErr {
				evidence.ItemJSON = "{"
				if _, err := models.MakeEmbyItemMembershipFromItem(state, evidence, nil); err == nil {
					t.Fatal("JSON fallback accepted corrupt evidence")
				}
			}
		})
	}
}
