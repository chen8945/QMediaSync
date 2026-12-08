//go:build integration

package syncstrm

import "testing"

func Test115WindowsCaseInsensitiveNameConflictsPostgres(t *testing.T) {
	test115WindowsCaseInsensitiveNameConflicts(t, setupGenerationRetryPostgresTestDB)
}
