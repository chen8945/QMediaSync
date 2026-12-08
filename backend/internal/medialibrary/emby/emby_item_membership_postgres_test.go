//go:build integration

package emby

import (
	"testing"

	"qmediasync/internal/models"
)

func TestEmbyItemMembershipPostgresHistoryDoesNotScaleReceiptReads(t *testing.T) {
	testEmbyItemMembershipHistoryReads(t, func(t *testing.T) (EmbyIndexToken, models.SyncFile) {
		conn, _, _, token, _ := setupEmbyWebhookPostgres(t)
		var file models.SyncFile
		if err := conn.First(&file).Error; err != nil {
			t.Fatal(err)
		}
		return token, file
	})
}
