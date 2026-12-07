//go:build integration

package models

import (
	"testing"
)

func TestFnosProxyConfigPostgres(t *testing.T) {
	conn, _ := setupEmbySnapshotPostgres(t)
	testFnosProxyConfigPersistence(t, conn)
}

func TestFnosProxyConfigExtraColumnsPostgres(t *testing.T) {
	conn, _ := setupEmbySnapshotPostgres(t)
	testFnosProxyConfigExtraColumns(t, conn)
}
