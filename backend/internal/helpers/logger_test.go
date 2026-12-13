package helpers

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"qmediasync/internal/logging"
)

func useTestLogLevel(t *testing.T, level LogLevel) {
	t.Helper()
	old := ConfiguredLogLevel()
	SetGlobalLogLevel(level)
	t.Cleanup(func() { SetGlobalLogLevel(old) })
}
func TestWarnUnsafeSensitiveLogIfEnabledIgnoresLogLevelFilter(t *testing.T) {
	t.Setenv(UnsafeSensitiveLogEnv, "1")
	useTestLogLevel(t, LogLevelError)

	oldAppLogger := AppLogger
	t.Cleanup(func() {
		AppLogger = oldAppLogger
	})

	var buf bytes.Buffer
	AppLogger = &QLogger{Logger: log.New(&buf, "", 0)}

	WarnUnsafeSensitiveLogIfEnabled()

	got := buf.String()
	if !strings.Contains(got, UnsafeSensitiveLogEnv) {
		t.Fatalf("安全风险提示应忽略 Error 等级过滤并输出，got %q", got)
	}
}

func TestLoggerClosePreventsReopeningDeletedFile(t *testing.T) {
	oldDir := ConfigDir
	ConfigDir = t.TempDir()
	t.Cleanup(func() { ConfigDir = oldDir })
	for _, rotate := range []bool{false, true} {
		t.Run(fmt.Sprint(rotate), func(t *testing.T) {
			name := fmt.Sprintf("closed-%t.log", rotate)
			logger := NewLogger(name, false, rotate)
			logger.Infof("before close")
			logger.Close()
			path := filepath.Join(ConfigDir, name)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			var writers sync.WaitGroup
			for range 4 {
				writers.Go(func() {
					logger.Infof("late background callback")
					logger.Close()
				})
			}
			writers.Wait()
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("closed logger recreated deleted file: %v", err)
			}
		})
	}
}

func TestGlobalLoggersApplySettingsRotateAndClose(t *testing.T) {
	oldDir, oldConfig := ConfigDir, GlobalConfig
	oldLevel := ConfiguredLogLevel()
	old := []*QLogger{AppLogger, V115Log, OpenListLog, TMDBLog, BaiduPanLog}
	defer func() {
		ConfigDir = oldDir
		GlobalConfig = oldConfig
		AppLogger, V115Log, OpenListLog, TMDBLog, BaiduPanLog = old[0], old[1], old[2], old[3], old[4]
		SetGlobalLogLevel(oldLevel)
	}()
	ConfigDir = t.TempDir()
	GlobalConfig = *MakeDefaultConfig()
	slots := []**QLogger{&AppLogger, &V115Log, &OpenListLog, &TMDBLog, &BaiduPanLog}
	names := []string{"app", "115", "openlist", "tmdb", "baidupan"}
	for i, slot := range slots {
		*slot = NewLogger(names[i]+".log", false, true)
		(*slot).Info("initial")
	}
	defer CloseLogger()
	if err := SaveLogSetting(LogSetting{Level: LogLevelInfo, MaxSizeBytes: logging.MinMaxSizeBytes, MaxBackups: 15, MaxAgeDays: 7}); err != nil {
		t.Fatal(err)
	}
	record := strings.Repeat("x", 512*1024)
	for i, slot := range slots {
		(*slot).Info(record)
		(*slot).Info(record)
		matches, _ := filepath.Glob(filepath.Join(ConfigDir, names[i]+"-*.log"))
		if len(matches) == 0 {
			t.Fatalf("%s did not adopt updated size", names[i])
		}
	}
	CloseLogger()
	for i, slot := range slots {
		path := filepath.Join(ConfigDir, names[i]+".log")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		(*slot).Info("late")
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s reopened", names[i])
		}
	}
}
