//go:build integration

package backup

import "testing"

// TestRestoreFullV74LogicalArchiveToV75Postgres 在真实 PostgreSQL 实例中验证全量 50 张 v74 表恢复到 v75。
func TestRestoreFullV74LogicalArchiveToV75Postgres(t *testing.T) {
	testRestoreFullV74LogicalArchiveToV75(t, setupHistoryRestorePostgres)
}

func TestRestoreV74PartialMediaServerConfigPreservesMissingSidePostgres(t *testing.T) {
	testRestoreV74PartialMediaServerConfigPreservesMissingSide(t, setupHistoryRestorePostgres)
}

func TestRestoreV74EmbyFrozenEvidenceAndIdentityClosurePostgres(t *testing.T) {
	testRestoreV74EmbyFrozenEvidenceAndIdentityClosure(t, setupHistoryRestorePostgres)
}

func TestRestoreV74PreflightRejectsOverflowAndCorruptJSONPostgres(t *testing.T) {
	testRestoreV74PreflightRejectsOverflowAndCorruptJSON(t, setupHistoryRestorePostgres)
}

func TestRestoreV74UploadSubsecondMtimeRecoveryPostgres(t *testing.T) {
	testRestoreV74UploadSubsecondMtimeRecovery(t, setupHistoryRestorePostgres)
}
