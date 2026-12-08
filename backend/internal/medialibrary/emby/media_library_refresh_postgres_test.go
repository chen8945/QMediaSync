//go:build integration

package emby

import "testing"

func TestMediaLibraryRefreshScopesPostgres(t *testing.T) {
	conn, _ := setupEmbySnapshotPostgres(t)
	testMediaLibraryRefreshScopes(t, conn)
}
