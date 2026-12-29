package syncstrm

import (
	"os"
	"testing"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/transfer"
)

func TestMain(m *testing.M) {
	configsettings.RegisterModelHooks()
	transfer.RegisterHooks()
	os.Exit(m.Run())
}
