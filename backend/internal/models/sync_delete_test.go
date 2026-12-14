package models

import (
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupSyncDeleteTestDB(t *testing.T) {
	t.Helper()

	originalDb := db.Db
	originalConfigDir := helpers.ConfigDir
	originalGlobalConfig := helpers.GlobalConfig
	originalLogger := helpers.AppLogger
	t.Cleanup(func() {
		db.Db = originalDb
		helpers.ConfigDir = originalConfigDir
		helpers.GlobalConfig = originalGlobalConfig
		helpers.AppLogger = originalLogger
	})

	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb
	if err := db.Db.AutoMigrate(&Sync{}, &SyncPath{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
}

func TestDeleteSyncRecordByIdOnlyDeletesFinishedRecords(t *testing.T) {
	tests := []struct {
		name       string
		status     SyncStatus
		wantDelete bool
		wantErr    error
	}{
		{name: "待处理记录不能删除", status: SyncStatusPending, wantErr: ErrSyncRecordNotDeletable},
		{name: "进行中记录不能删除", status: SyncStatusInProgress, wantErr: ErrSyncRecordNotDeletable},
		{name: "已完成记录可以删除", status: SyncStatusCompleted, wantDelete: true},
		{name: "失败记录可以删除", status: SyncStatusFailed, wantDelete: true},
		{name: "部分完成记录可以删除", status: SyncStatusPartial, wantDelete: true},
		{name: "不完整记录可以删除", status: SyncStatusIncomplete, wantDelete: true},
		{name: "取消记录可以删除", status: SyncStatusCancelled, wantDelete: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupSyncDeleteTestDB(t)
			sync := &Sync{SyncPathId: 1, Status: tt.status, LocalPath: "/local", RemotePath: "/remote"}
			if err := db.Db.Create(sync).Error; err != nil {
				t.Fatalf("创建同步记录失败: %v", err)
			}

			err := DeleteSyncRecordById(sync.ID)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("DeleteSyncRecordById() error = %v，期望匹配 %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("DeleteSyncRecordById() error = %v，期望 nil", err)
			}

			var count int64
			if err := db.Db.Model(&Sync{}).Where("id = ?", sync.ID).Count(&count).Error; err != nil {
				t.Fatalf("统计同步记录失败: %v", err)
			}
			if tt.wantDelete && count != 0 {
				t.Fatalf("同步记录未删除，count = %d", count)
			}
			if !tt.wantDelete && count != 1 {
				t.Fatalf("同步记录不应删除，count = %d", count)
			}
		})
	}
}

func TestDeleteSyncRecordByIdReturnsErrorWhenMissing(t *testing.T) {
	setupSyncDeleteTestDB(t)

	err := DeleteSyncRecordById(404)
	if !errors.Is(err, ErrSyncRecordNotFound) {
		t.Fatalf("DeleteSyncRecordById() error = %v，期望匹配 %v", err, ErrSyncRecordNotFound)
	}
}

func TestDeleteTemporarySyncRecordByIdDeletesPendingRecord(t *testing.T) {
	setupSyncDeleteTestDB(t)
	sync := &Sync{SyncPathId: 1, Status: SyncStatusPending, LocalPath: "/local", RemotePath: "/remote"}
	if err := db.Db.Create(sync).Error; err != nil {
		t.Fatalf("创建同步记录失败: %v", err)
	}

	if err := DeleteTemporarySyncRecordById(sync.ID); err != nil {
		t.Fatalf("DeleteTemporarySyncRecordById() error = %v，期望 nil", err)
	}

	var count int64
	if err := db.Db.Model(&Sync{}).Where("id = ?", sync.ID).Count(&count).Error; err != nil {
		t.Fatalf("统计同步记录失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("临时同步记录未删除，count = %d", count)
	}
}

func TestClearExpiredSyncRecordsOnlyDeletesExpiredTerminalRecords(t *testing.T) {
	setupSyncDeleteTestDB(t)
	expiredAt := time.Now().AddDate(0, 0, -8).UTC().UnixMilli()
	recentAt := time.Now().AddDate(0, 0, -2).UTC().UnixMilli()

	expiredPending := &Sync{BaseModel: BaseModel{CreatedAt: expiredAt}, SyncPathId: 1, Status: SyncStatusPending, LocalPath: "/local", RemotePath: "/remote/pending"}
	expiredInProgress := &Sync{BaseModel: BaseModel{CreatedAt: expiredAt}, SyncPathId: 1, Status: SyncStatusInProgress, LocalPath: "/local", RemotePath: "/remote/in-progress"}
	expiredCompleted := &Sync{BaseModel: BaseModel{CreatedAt: expiredAt}, SyncPathId: 1, Status: SyncStatusCompleted, LocalPath: "/local", RemotePath: "/remote/completed"}
	expiredFailed := &Sync{BaseModel: BaseModel{CreatedAt: expiredAt}, SyncPathId: 1, Status: SyncStatusFailed, LocalPath: "/local", RemotePath: "/remote/failed"}
	expiredCancelled := &Sync{BaseModel: BaseModel{CreatedAt: expiredAt}, SyncPathId: 1, Status: SyncStatusCancelled, LocalPath: "/local", RemotePath: "/remote/cancelled"}
	recentCompleted := &Sync{BaseModel: BaseModel{CreatedAt: recentAt}, SyncPathId: 1, Status: SyncStatusCompleted, LocalPath: "/local", RemotePath: "/remote/recent"}

	for _, record := range []*Sync{
		expiredPending,
		expiredInProgress,
		expiredCompleted,
		expiredFailed,
		expiredCancelled,
		recentCompleted,
	} {
		if err := db.Db.Create(record).Error; err != nil {
			t.Fatalf("创建同步记录失败: %v", err)
		}
	}

	ClearExpiredSyncRecords(7)

	var remaining []Sync
	if err := db.Db.Order("id ASC").Find(&remaining).Error; err != nil {
		t.Fatalf("查询剩余同步记录失败: %v", err)
	}
	gotIDs := make(map[uint]bool, len(remaining))
	for _, record := range remaining {
		gotIDs[record.ID] = true
	}
	for _, kept := range []*Sync{expiredPending, expiredInProgress, recentCompleted} {
		if !gotIDs[kept.ID] {
			t.Fatalf("期望保留同步记录 ID=%d (status=%d)，实际已被误删", kept.ID, kept.Status)
		}
	}
	for _, deleted := range []*Sync{expiredCompleted, expiredFailed, expiredCancelled} {
		if gotIDs[deleted.ID] {
			t.Fatalf("期望清理过期终态同步记录 ID=%d (status=%d)，实际仍存在", deleted.ID, deleted.Status)
		}
	}
	if len(remaining) != 3 {
		t.Fatalf("剩余同步记录数量 = %d，期望 3", len(remaining))
	}
}

func TestGetSyncByIDReturnsRecordWhenSyncPathMissing(t *testing.T) {
	setupSyncDeleteTestDB(t)
	sync := &Sync{SyncPathId: 99, Status: SyncStatusCompleted, LocalPath: "/local", RemotePath: "/remote"}
	if err := db.Db.Create(sync).Error; err != nil {
		t.Fatalf("创建同步记录失败: %v", err)
	}

	got, err := GetSyncByID(sync.ID)
	if err != nil {
		t.Fatalf("GetSyncByID() error = %v，期望 nil", err)
	}
	if got == nil {
		t.Fatal("GetSyncByID() 返回 nil")
	}
	if got.ID != sync.ID {
		t.Fatalf("GetSyncByID().ID = %d，期望 %d", got.ID, sync.ID)
	}
}
