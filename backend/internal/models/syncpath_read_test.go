package models

import (
	"context"
	"errors"
	"strings"
	"testing"

	"qmediasync/internal/db"

	"gorm.io/gorm"
)

func TestSyncPathReadsKeepPathsAfterAccountLookupFailure(t *testing.T) {
	setupOpenListAccountTest(t)
	if err := db.Db.AutoMigrate(&SyncPath{}); err != nil {
		t.Fatal(err)
	}
	accounts := []*Account{
		{BaseModel: BaseModel{ID: 1}, Name: "valid-account"},
		{BaseModel: BaseModel{ID: 2}, Name: "unavailable-account"},
	}
	if err := db.Db.Create(accounts).Error; err != nil {
		t.Fatal(err)
	}
	paths := []*SyncPath{
		{BaseModel: BaseModel{ID: 1}, BaseCid: "valid-path", AccountId: 1, EnableCron: true},
		{BaseModel: BaseModel{ID: 2}, BaseCid: "unavailable-path", AccountId: 2, EnableCron: true},
	}
	if err := db.Db.Create(paths).Error; err != nil {
		t.Fatal(err)
	}
	lookupErr := errors.New("fixture account lookup failure")
	if err := db.Db.Callback().Query().After("gorm:query").Register("fixture_account_read_failure", func(tx *gorm.DB) {
		if account, ok := tx.Statement.Dest.(*Account); ok && account.ID == 2 {
			tx.AddError(lookupErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	strict, total, err := GetSyncPathListWithContext(context.Background(), 1, 50, true, "")
	if !errors.Is(err, lookupErr) || total != 2 || len(strict) != 2 {
		t.Fatalf("查询失败应保留目录与原始原因：paths=%+v total=%d err=%v", strict, total, err)
	}
	legacy, legacyTotal := GetSyncPathList(1, 50, true, "")
	for _, got := range [][]*SyncPath{strict, legacy} {
		if len(got) != 2 || got[0].ID != 1 || got[0].AccountName != "valid-account" || got[1].ID != 2 {
			t.Fatalf("一账号失败不应阻断其他同步目录读取：%+v", got)
		}
	}
	if legacyTotal != 2 {
		t.Fatalf("后台查询丢失总数：%d", legacyTotal)
	}
}

func TestGetSyncPathListOrdersByIDAsc(t *testing.T) {
	setupOpenListAccountTest(t)
	if err := db.Db.AutoMigrate(&SyncPath{}, &DirectoryUploadRule{}); err != nil {
		t.Fatal(err)
	}
	for _, sp := range []*SyncPath{
		{BaseModel: BaseModel{ID: 30}, BaseCid: "cid-30", RemotePath: "/30"},
		{BaseModel: BaseModel{ID: 10}, BaseCid: "cid-10", RemotePath: "/10"},
		{BaseModel: BaseModel{ID: 20}, BaseCid: "cid-20", RemotePath: "/20"},
	} {
		if err := db.Db.Create(sp).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Db.Model(&SyncPath{}).Where("id = ?", 10).Update("remote_path", "/10-updated").Error; err != nil {
		t.Fatal(err)
	}

	var sawOrderAsc bool
	const cb = "test:sync_path_order_asc"
	if err := db.Db.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_paths" && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "order by id asc") {
			sawOrderAsc = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cb) })

	got, total, err := GetSyncPathListWithContext(context.Background(), 1, 50, false, "")
	if err != nil {
		t.Fatalf("GetSyncPathListWithContext error = %v", err)
	}
	if total != 3 || len(got) != 3 || got[0].ID != 10 || got[1].ID != 20 || got[2].ID != 30 {
		t.Fatalf("同步目录列表未按 id ASC 返回：total=%d got=%+v", total, got)
	}
	if !sawOrderAsc {
		t.Fatal("GetSyncPathListWithContext 未生成 ORDER BY id ASC 子句")
	}
}
