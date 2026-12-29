package directoryupload

import (
	"os"
	"testing"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/models"
	"qmediasync/internal/transfer"
)

func TestMain(m *testing.M) {
	configsettings.RegisterModelHooks()
	transfer.RegisterHooks()
	models.SetDirectoryUploadPureUploadCleanupHook(CleanupSourceAfterPureUploadSuccess)
	os.Exit(m.Run())
}
