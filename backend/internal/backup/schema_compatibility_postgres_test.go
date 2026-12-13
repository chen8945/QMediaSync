//go:build integration

package backup

import (
	"testing"

	"gorm.io/gorm"
)

func TestRestoreEmbySyncSchemaCompatibilityPostgres(t *testing.T) {
	testRestoreEmbySyncSchemaCompatibility(t, setupHistoryRestorePostgres)
}

func TestRestoreLegacyRootEvidenceDependenciesPostgres(t *testing.T) {
	testRestoreLegacyRootEvidenceDependencies(t, setupHistoryRestorePostgres)
}

func TestRestoreHistoricalFieldCompatibilityPostgres(t *testing.T) {
	cases := []struct {
		name string
		run  func(*testing.T, func(*testing.T) *gorm.DB)
	}{
		{"preload_schema", runPreloadSchemaCompatibility},
		{"sync_duration", runSyncDurationBackupCompatibility},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, setupHistoryRestorePostgres)
		})
	}
}
