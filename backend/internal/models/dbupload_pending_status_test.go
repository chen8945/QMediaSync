package models

import (
	"context"
	"errors"
	"slices"
	"testing"

	"qmediasync/internal/db"
)

func TestFindPendingUploadTasksByStatusExcluding(t *testing.T) {
	setupUpload115ProcessedTestDB(t)

	seedTasks := []DbUploadTask{
		{
			BaseModel:      BaseModel{ID: 10},
			Source:         UploadSourceDirectoryMonitor,
			SourceType:     SourceType115,
			AccountId:      1,
			SyncPathId:     101,
			RemoteFullPath: "/media/p0-10.mkv",
			FileName:       "p0-10.mkv",
			Status:         UploadStatusPending,
			FileSize:       1000,
		},
		{
			BaseModel:      BaseModel{ID: 11},
			Source:         UploadSourceDirectoryMonitor,
			SourceType:     SourceType115,
			AccountId:      1,
			SyncPathId:     101,
			RemoteFullPath: "/media/p5-11.mkv",
			FileName:       "p5-11.mkv",
			Status:         UploadStatusRemoteCompletedPendingFinalize,
			FileSize:       1000,
		},
		{
			BaseModel:      BaseModel{ID: 12},
			Source:         UploadSourceDirectoryMonitor,
			SourceType:     SourceType115,
			AccountId:      2,
			SyncPathId:     102,
			RemoteFullPath: "/media/p0-12.mkv",
			FileName:       "p0-12.mkv",
			Status:         UploadStatusPending,
			FileSize:       1000,
		},
		{
			BaseModel:      BaseModel{ID: 13},
			Source:         UploadSourceDirectoryMonitor,
			SourceType:     SourceTypeBaiduPan,
			AccountId:      1,
			SyncPathId:     101,
			RemoteFullPath: "/media/p5-13.mkv",
			FileName:       "p5-13.mkv",
			Status:         UploadStatusRemoteCompletedPendingFinalize,
			FileSize:       1000,
		},
		{
			BaseModel:      BaseModel{ID: 14},
			Source:         UploadSourceDirectoryMonitor,
			SourceType:     SourceType115,
			AccountId:      1,
			SyncPathId:     101,
			RemoteFullPath: "/media/done-14.mkv",
			FileName:       "done-14.mkv",
			Status:         UploadStatusCompleted,
			FileSize:       1000,
		},
		{
			BaseModel:      BaseModel{ID: 15},
			Source:         UploadSourceDirectoryMonitor,
			SourceType:     SourceType115,
			AccountId:      1,
			SyncPathId:     101,
			RemoteFullPath: "/media/p0-15.mkv",
			FileName:       "p0-15.mkv",
			Status:         UploadStatusPending,
			FileSize:       1000,
		},
		{
			BaseModel:      BaseModel{ID: 16},
			Source:         UploadSourceDirectoryMonitor,
			SourceType:     SourceType115,
			AccountId:      1,
			SyncPathId:     101,
			RemoteFullPath: "/media/p5-16.mkv",
			FileName:       "p5-16.mkv",
			Status:         UploadStatusRemoteCompletedPendingFinalize,
			FileSize:       1000,
		},
	}
	if err := db.Db.Create(&seedTasks).Error; err != nil {
		t.Fatalf("seed upload tasks failed: %v", err)
	}
	if err := db.Db.Create(&UploadSession{
		UploadTaskId:  10,
		AccountId:     1,
		FileSize:      1000,
		UploadedBytes: 400,
		TotalParts:    10,
		UploadedParts: 4,
	}).Error; err != nil {
		t.Fatalf("seed upload session failed: %v", err)
	}

	collectIDs := func(tasks []*DbUploadTask) []uint {
		ids := make([]uint, len(tasks))
		for i, task := range tasks {
			ids[i] = task.ID
		}
		return ids
	}

	t.Run("non_positive_limit_returns_nil", func(t *testing.T) {
		for _, limit := range []int{0, -1, -100} {
			got, err := FindPendingUploadTasksByStatusExcluding(int(UploadStatusPending), nil, 0, limit)
			if err != nil || got != nil {
				t.Fatalf("limit=%d: got=(%v, %v), want=(nil, nil)", limit, got, err)
			}
		}
	})

	t.Run("filters_single_status_cursor_and_excluded_ids", func(t *testing.T) {
		page1, err := FindPendingUploadTasksByStatusExcluding(int(UploadStatusPending), nil, 0, 2)
		if err != nil {
			t.Fatalf("page1 query failed: %v", err)
		}
		if got := collectIDs(page1); !slices.Equal(got, []uint{10, 12}) {
			t.Fatalf("page1 IDs = %v, want [10 12]", got)
		}
		if page1[0].UploadedBytes != 400 || page1[0].TotalParts != 10 || page1[0].UploadedParts != 4 {
			t.Fatalf("task 10 was not hydrated from upload_sessions: %+v", page1[0])
		}

		page2, err := FindPendingUploadTasksByStatusExcluding(int(UploadStatusPending), nil, page1[len(page1)-1].ID, 2)
		if err != nil {
			t.Fatalf("page2 query failed: %v", err)
		}
		if got := collectIDs(page2); !slices.Equal(got, []uint{15}) {
			t.Fatalf("page2 IDs = %v, want [15]", got)
		}

		page3, err := FindPendingUploadTasksByStatusExcluding(int(UploadStatusPending), nil, page2[len(page2)-1].ID, 2)
		if err != nil {
			t.Fatalf("page3 query failed: %v", err)
		}
		if len(page3) != 0 {
			t.Fatalf("page3 IDs = %v, want empty", collectIDs(page3))
		}

		status5, err := FindPendingUploadTasksByStatusExcluding(int(UploadStatusRemoteCompletedPendingFinalize), []uint{13}, 11, 10)
		if err != nil {
			t.Fatalf("status5 query failed: %v", err)
		}
		if got := collectIDs(status5); !slices.Equal(got, []uint{16}) {
			t.Fatalf("status5 IDs = %v, want [16]", got)
		}
	})

	t.Run("with_scope_respects_exclusions_and_canceled_ctx", func(t *testing.T) {
		tasks, err := FindPendingUploadTasksByStatusWithScope(
			context.Background(),
			UploadStatusPending,
			[]uint{15},
			0,
			10,
			TransferScopeExclusions{AccountIDs: []uint{2}},
		)
		if err != nil {
			t.Fatalf("scoped status0 query failed: %v", err)
		}
		if got := collectIDs(tasks); !slices.Equal(got, []uint{10}) {
			t.Fatalf("scoped status0 IDs = %v, want [10]", got)
		}

		status5, err := FindPendingUploadTasksByStatusWithScope(
			context.Background(),
			UploadStatusRemoteCompletedPendingFinalize,
			nil,
			0,
			10,
			TransferScopeExclusions{SourceTypes: []SourceType{SourceTypeBaiduPan}},
		)
		if err != nil {
			t.Fatalf("scoped status5 query failed: %v", err)
		}
		if got := collectIDs(status5); !slices.Equal(got, []uint{11, 16}) {
			t.Fatalf("scoped status5 IDs = %v, want [11 16]", got)
		}

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := FindPendingUploadTasksByStatusWithScope(
			canceledCtx,
			UploadStatusPending,
			nil,
			0,
			10,
			TransferScopeExclusions{},
		); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled context error = %v, want context.Canceled", err)
		}
	})
}
