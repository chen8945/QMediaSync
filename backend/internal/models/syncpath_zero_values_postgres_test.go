//go:build integration

package models

import "testing"

func TestCreateSyncPathPreservesExplicitZeroValuesPostgres(t *testing.T) {
	conn, _ := setupEmbySnapshotPostgres(t)
	assertSyncPathZeroValuePreservation(t, conn)
}
