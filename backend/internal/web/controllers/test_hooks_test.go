package controllers

import (
	"os"
	"testing"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	"qmediasync/internal/scrape"
	directoryupload "qmediasync/internal/strm/upload"
	"qmediasync/internal/transfer"
)

func TestMain(m *testing.M) {
	configsettings.RegisterModelHooks()
	emby.RegisterOrchestrationHooks()
	transfer.RegisterHooks()
	scrape.RegisterHooks()
	models.SetDirectoryUploadPureUploadCleanupHook(directoryupload.CleanupSourceAfterPureUploadSuccess)
	os.Exit(m.Run())
}
