package models_test

import (
	"os"
	"testing"

	"qmediasync/internal/transfer"
)

func TestMain(m *testing.M) {
	transfer.RegisterHooks()
	os.Exit(m.Run())
}
