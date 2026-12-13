package emby

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestMediaLibraryRefreshStopRetainsRemainingBatch(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		for _, phase := range []string{"identity_failure", "refresh_success"} {
			t.Run(string(kind)+"/"+phase, func(t *testing.T) {
				oldDB, oldActive := db.Db, models.IsStrmSyncTaskActiveFunc
				t.Cleanup(func() { db.Db, models.IsStrmSyncTaskActiveFunc = oldDB, oldActive })
				setupEmbyRefreshTestDB(t)
				entered, release := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				var offline atomic.Bool
				offline.Store(phase == "identity_failure")
				var identityCalls, refreshCalls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
						if identityCalls.Add(1) == 1 && phase == "identity_failure" {
							close(entered)
							<-release
						}
						if offline.Load() {
							http.Error(w, "offline", http.StatusServiceUnavailable)
							return
						}
						fmt.Fprintf(w, `{"Id":"original-server","ProductName":%q}`, kind.DisplayName()+" Server")
						return
					}
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Refresh") {
						if refreshCalls.Add(1) == 1 && phase == "refresh_success" {
							close(entered)
							<-release
						}
						w.WriteHeader(http.StatusNoContent)
						return
					}
					http.NotFound(w, r)
				}))
				t.Cleanup(server.Close)
				t.Cleanup(func() {
					releaseOnce.Do(func() { close(release) })
					StopRefreshCoordinator()
				})
				if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", false).Error; err != nil {
					t.Fatal(err)
				}
				if kind == models.MediaServerJellyfin {
					if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, ServerURL: server.URL, APIKey: "key", RefreshLibraryEnabled: true}).Error; err != nil {
						t.Fatal(err)
					}
				} else if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Updates(map[string]any{"enabled": true, "server_url": server.URL}).Error; err != nil {
					t.Fatal(err)
				}
				tasks := make([]*models.EmbyLibraryRefreshTask, 0, 2)
				for _, id := range []string{"11111111111111111111111111111111", "22222222222222222222222222222222"} {
					task := models.NewPendingEmbyLibraryRefreshTask(id, id, []uint{10}, helpers.NowUnixMilli()-20_000, models.EmbyRefreshTarget{MediaServerType: kind, ServerID: "original-server"})
					if err := db.Db.Create(task).Error; err != nil {
						t.Fatal(err)
					}
					tasks = append(tasks, task)
				}
				if err := db.Db.Model(tasks[0]).UpdateColumn("updated_at", helpers.NowUnixMilli()-2_000).Error; err != nil {
					t.Fatal(err)
				}
				InitRefreshCoordinator()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("first refresh did not enter remote request")
				}
				stop := refreshCoordinatorStopChan()
				stopped := make(chan struct{})
				go func() {
					StopRefreshCoordinator()
					close(stopped)
				}()
				select {
				case <-stop:
				case <-time.After(5 * time.Second):
					t.Fatal("stop signal was not closed")
				}
				releaseOnce.Do(func() { close(release) })
				select {
				case <-stopped:
				case <-time.After(5 * time.Second):
					t.Fatal("coordinator did not stop after in-flight request finished")
				}
				if (phase == "identity_failure" && identityCalls.Load() != 1) || (phase == "refresh_success" && refreshCalls.Load() != 1) {
					t.Fatalf("stop started subsequent batch requests: identity=%d refresh=%d", identityCalls.Load(), refreshCalls.Load())
				}
				if err := db.Db.First(tasks[1], tasks[1].ID).Error; err != nil {
					t.Fatal(err)
				}
				if tasks[1].Status != models.EmbyLibraryRefreshStatusPending || tasks[1].LastCheckedAt != 0 {
					t.Fatalf("stop consumed unstarted task: %+v", tasks[1])
				}
				offline.Store(false)
				InitRefreshCoordinator()
				TriggerRefreshCheck()
				deadline := time.After(5 * time.Second)
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for tasks[1].Status != models.EmbyLibraryRefreshStatusCompleted {
					select {
					case <-deadline:
						t.Fatal("restart did not execute remaining refresh")
					case <-ticker.C:
						if err := db.Db.First(tasks[1], tasks[1].ID).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				StopRefreshCoordinator()
				if refreshCalls.Load() != 2 {
					t.Fatalf("restart lost or repeated refresh: calls=%d", refreshCalls.Load())
				}
			})
		}
	}
}

func TestStopEmbyLibraryRefreshCoordinatorCancelsStalledHTTP(t *testing.T) {
	for _, stage := range []string{"identity", "refresh"} {
		t.Run(stage, func(t *testing.T) {
			oldDB, oldActive := db.Db, models.IsStrmSyncTaskActiveFunc
			t.Cleanup(func() { db.Db, models.IsStrmSyncTaskActiveFunc = oldDB, oldActive })
			setupEmbyRefreshTestDB(t)

			entered, requestCancelled := make(chan struct{}), make(chan struct{})
			var enteredOnce sync.Once
			var unblockRefresh atomic.Bool
			var completedRefresh atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/System/Ping") {
					fmt.Fprint(w, "Emby Server")
					return
				}
				if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
					if stage == "identity" && !unblockRefresh.Load() {
						enteredOnce.Do(func() { close(entered) })
						<-r.Context().Done()
						close(requestCancelled)
						return
					}
					fmt.Fprint(w, `{"Id":"original-server","ProductName":"Emby Server"}`)
					return
				}
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Refresh") {
					if unblockRefresh.Load() {
						completedRefresh.Add(1)
						w.WriteHeader(http.StatusNoContent)
						return
					}
					enteredOnce.Do(func() { close(entered) })
					<-r.Context().Done()
					close(requestCancelled)
					return
				}
				http.NotFound(w, r)
			}))
			t.Cleanup(server.Close)
			t.Cleanup(StopRefreshCoordinator)

			if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Updates(map[string]any{"enabled": true, "server_url": server.URL}).Error; err != nil {
				t.Fatal(err)
			}
			task := models.NewPendingEmbyLibraryRefreshTask("lib-1", "Movies", []uint{10}, helpers.NowUnixMilli()-20_000, models.EmbyRefreshTarget{MediaServerType: models.MediaServerEmby, ServerID: "original-server"})
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}

			InitRefreshCoordinator()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("stalled refresh request did not start")
			}

			started := time.Now()
			StopRefreshCoordinator()
			if elapsed := time.Since(started); elapsed >= 2*time.Second {
				t.Fatalf("StopEmbyLibraryRefreshCoordinator() blocked on HTTP timeout: %v", elapsed)
			}
			select {
			case <-requestCancelled:
			case <-time.After(time.Second):
				t.Fatal("StopEmbyLibraryRefreshCoordinator() did not cancel in-flight HTTP request")
			}

			var stoppedTask models.EmbyLibraryRefreshTask
			if err := db.Db.First(&stoppedTask, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if stage == "refresh" {
				if stoppedTask.Status != models.EmbyLibraryRefreshStatusRefreshing {
					t.Fatalf("canceled in-flight refresh status = %q, want %q", stoppedTask.Status, models.EmbyLibraryRefreshStatusRefreshing)
				}
				unblockRefresh.Store(true)
				InitRefreshCoordinator()
				if err := db.Db.First(&stoppedTask, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if stoppedTask.Status != models.EmbyLibraryRefreshStatusPending {
					t.Fatalf("restarted coordinator did not reset refreshing task to pending: %+v", stoppedTask)
				}
				if err := db.Db.Model(&stoppedTask).Update("refresh_after_at", helpers.NowUnixMilli()-1).Error; err != nil {
					t.Fatal(err)
				}
				TriggerRefreshCheck()
				deadline := time.After(5 * time.Second)
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for stoppedTask.Status != models.EmbyLibraryRefreshStatusCompleted {
					select {
					case <-deadline:
						t.Fatalf("recovered refresh task did not complete: %+v", stoppedTask)
					case <-ticker.C:
						if err := db.Db.First(&stoppedTask, task.ID).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				if completedRefresh.Load() != 1 {
					t.Fatalf("recovered refresh request count = %d, want 1", completedRefresh.Load())
				}
				StopRefreshCoordinator()
			} else if stoppedTask.Status != models.EmbyLibraryRefreshStatusPending {
				t.Fatalf("canceled identity check status = %q, want %q", stoppedTask.Status, models.EmbyLibraryRefreshStatusPending)
			}
		})
	}
}
