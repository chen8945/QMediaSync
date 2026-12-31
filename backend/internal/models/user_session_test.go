package models

import (
	"errors"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupUserSessionTestDB(t *testing.T) *User {
	t.Helper()
	oldDB := db.Db
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb
	t.Cleanup(func() {
		if sqlDB, err := testDb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.Db = oldDB
	})
	if err := db.Db.AutoMigrate(&User{}, &UserSession{}, &ApiKey{}, &BackupRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}

	user := &User{Username: "admin", Password: "hashed"}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	return user
}

func TestUserSessionLifecycle(t *testing.T) {
	user := setupUserSessionTestDB(t)
	expiresAt := time.Now().Add(time.Hour).UTC().UnixMilli()

	session, rawCSRF, err := CreateUserSession(CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "Mozilla/5.0",
		IPAddress: "127.0.0.1",
		ExpiresAt: expiresAt,
	})
	if err != nil {
		t.Fatalf("CreateUserSession() error = %v", err)
	}
	if session.SessionID == "" || session.TokenID == "" || rawCSRF == "" {
		t.Fatalf("session id、token id、csrf token 不应为空: %#v csrf=%q", session, rawCSRF)
	}

	found, err := GetActiveUserSession(session.SessionID, helpers.NowUnixMilli())
	if err != nil {
		t.Fatalf("GetActiveUserSession() error = %v", err)
	}
	if found.UserID != user.ID {
		t.Fatalf("found.UserID = %d, want %d", found.UserID, user.ID)
	}
	if !found.ValidateCSRFToken(rawCSRF) {
		t.Fatalf("ValidateCSRFToken() = false, want true")
	}

	if err := RevokeUserSession(user.ID, session.SessionID, "test"); err != nil {
		t.Fatalf("RevokeUserSession() error = %v", err)
	}
	if _, err := GetActiveUserSession(session.SessionID, helpers.NowUnixMilli()); err == nil {
		t.Fatalf("撤销后的 session 不应仍然有效")
	}
}

func TestListActiveUserSessionsFiltersRevokedAndExpired(t *testing.T) {
	user := setupUserSessionTestDB(t)
	now := helpers.NowUnixMilli()

	active, _, err := CreateUserSession(CreateUserSessionInput{UserID: user.ID, Username: user.Username, ExpiresAt: now + 3_600_000})
	if err != nil {
		t.Fatalf("创建有效 session 失败: %v", err)
	}
	revoked, _, err := CreateUserSession(CreateUserSessionInput{UserID: user.ID, Username: user.Username, ExpiresAt: now + 3_600_000})
	if err != nil {
		t.Fatalf("创建撤销 session 失败: %v", err)
	}
	expired, _, err := CreateUserSession(CreateUserSessionInput{UserID: user.ID, Username: user.Username, ExpiresAt: now - 1})
	if err != nil {
		t.Fatalf("创建过期 session 失败: %v", err)
	}
	if err := RevokeUserSession(user.ID, revoked.SessionID, "test"); err != nil {
		t.Fatalf("撤销 session 失败: %v", err)
	}

	sessions, err := ListActiveUserSessions(user.ID, "", now)
	if err != nil {
		t.Fatalf("ListActiveUserSessions() error = %v", err)
	}
	if len(sessions) != 1 || sessions[0].SessionID != active.SessionID {
		t.Fatalf("sessions = %#v, want only %s; expired=%s", sessions, active.SessionID, expired.SessionID)
	}
}

func TestListActiveUserSessionsSortsCurrentSessionFirst(t *testing.T) {
	user := setupUserSessionTestDB(t)
	now := helpers.NowUnixMilli()
	current, _, err := CreateUserSession(CreateUserSessionInput{UserID: user.ID, Username: user.Username, ExpiresAt: now + 3_600_000})
	if err != nil {
		t.Fatalf("创建当前 session 失败: %v", err)
	}
	other, _, err := CreateUserSession(CreateUserSessionInput{UserID: user.ID, Username: user.Username, ExpiresAt: now + 3_600_000})
	if err != nil {
		t.Fatalf("创建其他 session 失败: %v", err)
	}
	if err := db.Db.Model(other).Update("last_seen_at", now+60_000).Error; err != nil {
		t.Fatalf("设置其他 session 最后活跃时间失败: %v", err)
	}

	withCurrent, err := ListActiveUserSessions(user.ID, current.SessionID, now)
	if err != nil {
		t.Fatalf("查询带当前 session 的活动会话失败: %v", err)
	}
	if len(withCurrent) != 2 || withCurrent[0].SessionID != current.SessionID {
		t.Fatalf("带当前 session 的列表 = %#v，期望当前会话 %s 置顶", withCurrent, current.SessionID)
	}

	withoutCurrent, err := ListActiveUserSessions(user.ID, "", now)
	if err != nil {
		t.Fatalf("查询不带当前 session 的活动会话失败: %v", err)
	}
	if len(withoutCurrent) != 2 || withoutCurrent[0].SessionID != other.SessionID {
		t.Fatalf("不带当前 session 的列表 = %#v，期望最后活跃的会话 %s 置顶", withoutCurrent, other.SessionID)
	}
}

func TestUpdateUserSessionCSRFHashDoesNotReactivateRevokedSession(t *testing.T) {
	user := setupUserSessionTestDB(t)
	session, _, err := CreateUserSession(CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		ExpiresAt: time.Now().Add(time.Hour).UTC().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	staleSession := *session
	if err := RevokeAllUserSessions(user.ID, "credential_changed"); err != nil {
		t.Fatalf("撤销会话失败: %v", err)
	}
	staleSession.CSRFTokenHash = HashSessionSecret("replacement-token")
	if err := UpdateUserSessionCSRFHash(&staleSession); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("保存陈旧会话 error = %v，期望 gorm.ErrRecordNotFound", err)
	}
	if _, err := GetActiveUserSession(session.SessionID, helpers.NowUnixMilli()); err == nil {
		t.Fatal("保存陈旧会话不应重新激活已撤销会话")
	}
}

func TestSameMillisecondQueriesUseDeterministicIDTieBreaker(t *testing.T) {
	user := setupUserSessionTestDB(t)
	const sameTsMs = int64(1_800_000_000_123)

	// 1. UserSession：同毫秒 last_seen_at 按 id DESC 确定排序（含带/不带 currentSessionID 两条分支）。
	s1 := &UserSession{SessionID: "sess-1", TokenID: "tok-1", UserID: user.ID, Username: user.Username, CSRFTokenHash: "h1", ExpiresAt: sameTsMs + 60_000, LastSeenAt: sameTsMs}
	s2 := &UserSession{SessionID: "sess-2", TokenID: "tok-2", UserID: user.ID, Username: user.Username, CSRFTokenHash: "h2", ExpiresAt: sameTsMs + 60_000, LastSeenAt: sameTsMs}
	s3 := &UserSession{SessionID: "sess-3", TokenID: "tok-3", UserID: user.ID, Username: user.Username, CSRFTokenHash: "h3", ExpiresAt: sameTsMs + 60_000, LastSeenAt: sameTsMs}
	for _, s := range []*UserSession{s1, s2, s3} {
		if err := db.Db.Create(s).Error; err != nil {
			t.Fatalf("创建会话失败: %v", err)
		}
	}
	gotSessions, err := ListActiveUserSessions(user.ID, "", sameTsMs)
	if err != nil {
		t.Fatalf("ListActiveUserSessions() error = %v", err)
	}
	if len(gotSessions) != 3 || gotSessions[0].ID != s3.ID || gotSessions[1].ID != s2.ID || gotSessions[2].ID != s1.ID {
		t.Fatalf("同毫秒会话排序 = [%d %d %d]，期望按 id DESC [%d %d %d]",
			gotSessions[0].ID, gotSessions[1].ID, gotSessions[2].ID, s3.ID, s2.ID, s1.ID)
	}
	gotWithCurrent, err := ListActiveUserSessions(user.ID, s1.SessionID, sameTsMs)
	if err != nil {
		t.Fatalf("ListActiveUserSessions(current) error = %v", err)
	}
	if len(gotWithCurrent) != 3 || gotWithCurrent[0].ID != s1.ID || gotWithCurrent[1].ID != s3.ID || gotWithCurrent[2].ID != s2.ID {
		t.Fatalf("同毫秒带 current 会话排序异常: %+v", gotWithCurrent)
	}

	// 2. API Key 按 ID 升序，创建时间不参与排序。
	k1 := &ApiKey{BaseModel: BaseModel{CreatedAt: sameTsMs, UpdatedAt: sameTsMs}, UserID: user.ID, Name: "k1", KeyHash: "hash-1", KeyPrefix: "qms_1111", IsActive: true}
	k2 := &ApiKey{BaseModel: BaseModel{CreatedAt: sameTsMs + 1, UpdatedAt: sameTsMs}, UserID: user.ID, Name: "k2", KeyHash: "hash-2", KeyPrefix: "qms_2222", IsActive: true}
	k3 := &ApiKey{BaseModel: BaseModel{CreatedAt: sameTsMs - 1, UpdatedAt: sameTsMs}, UserID: user.ID, Name: "k3", KeyHash: "hash-3", KeyPrefix: "qms_3333", IsActive: true}
	for _, k := range []*ApiKey{k1, k2, k3} {
		if err := db.Db.Create(k).Error; err != nil {
			t.Fatalf("创建 API Key 失败: %v", err)
		}
	}
	gotKeys, err := GetAPIKeysByUserID(user.ID)
	if err != nil {
		t.Fatalf("GetAPIKeysByUserID() error = %v", err)
	}
	gotKeyIDs := make([]uint, len(gotKeys))
	for i, key := range gotKeys {
		gotKeyIDs[i] = key.ID
	}
	if want := []uint{k1.ID, k2.ID, k3.ID}; !slices.Equal(gotKeyIDs, want) {
		t.Fatalf("API Key 排序异常: got=%v want=%v", gotKeyIDs, want)
	}

	// 3. BackupRecord：同毫秒 created_at 按 id DESC 确定排序，且包含 duration_ms 不含 4 个已删死列。
	for _, deadCol := range []string{"task_id", "compressed", "database_size", "compression_ratio"} {
		if db.Db.Migrator().HasColumn(&BackupRecord{}, deadCol) {
			t.Fatalf("backup_records 不应再包含已删除死列 %q", deadCol)
		}
	}
	if !db.Db.Migrator().HasColumn(&BackupRecord{}, "duration_ms") {
		t.Fatal("backup_records 缺少 duration_ms 列")
	}
	b1 := &BackupRecord{BaseModel: BaseModel{CreatedAt: sameTsMs, UpdatedAt: sameTsMs}, Status: BackupStatusCompleted, BackupType: BackupTypeManual, DurationMs: 120}
	b2 := &BackupRecord{BaseModel: BaseModel{CreatedAt: sameTsMs, UpdatedAt: sameTsMs}, Status: BackupStatusCompleted, BackupType: BackupTypeManual, DurationMs: 250}
	b3 := &BackupRecord{BaseModel: BaseModel{CreatedAt: sameTsMs, UpdatedAt: sameTsMs}, Status: BackupStatusCompleted, BackupType: BackupTypeManual, DurationMs: 380}
	for _, b := range []*BackupRecord{b1, b2, b3} {
		if err := db.Db.Create(b).Error; err != nil {
			t.Fatalf("创建备份记录失败: %v", err)
		}
	}
	svc := &BackupService{db: db.Db}
	gotBackups, total, err := svc.GetBackupRecords(1, 10, "all")
	if err != nil {
		t.Fatalf("GetBackupRecords() error = %v", err)
	}
	if total != 3 || len(gotBackups) != 3 || gotBackups[0].ID != b3.ID || gotBackups[1].ID != b2.ID || gotBackups[2].ID != b1.ID {
		t.Fatalf("同毫秒备份记录排序异常: total=%d got=%+v", total, gotBackups)
	}
}
