package syncstrm

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func captureLocalComparisonLogs(t *testing.T, s *SyncStrm, level helpers.LogLevel) *bytes.Buffer {
	t.Helper()
	previousLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() { helpers.SetGlobalLogLevel(previousLevel) })
	helpers.SetGlobalLogLevel(level)
	var output bytes.Buffer
	s.Logger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
	return &output
}

func nonEmptyLogLines(raw string) []string {
	var lines []string
	for line := range strings.SplitSeq(raw, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestLocalComparisonSummarizesSkippedMetadata(t *testing.T) {
	for _, level := range []helpers.LogLevel{helpers.LogLevelInfo, helpers.LogLevelDebug} {
		for _, enabled := range []int64{0, 1} {
			t.Run(fmt.Sprintf("%s/download=%d", level.Label(), enabled), func(t *testing.T) {
				s := newScanResultTestSync(t)
				output := captureLocalComparisonLogs(t, s, level)
				s.Config.MetaExt = []string{".nfo"}
				s.Config.EnableDownloadMeta = enabled
				s.Config.NetNotFoundFileAction = models.SyncTreeItemMetaActionKeep
				s.Config.DelEmptyLocalDir = false
				for i := range 5 {
					path := filepath.Join(s.TargetPath, "nested", fmt.Sprintf("movie-%d.nfo", i))
					writeScopeFile(t, path)
					if err := s.memSyncCache.Insert(&SyncFileCache{SourceType: models.SourceType115, FileId: fmt.Sprint(i), FileName: filepath.Base(path), Path: "/source/nested", LocalFilePath: filepath.ToSlash(path), IsMeta: true}); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					output.Reset()
					if err := s.compareLocalFilesWithTempTable(); err != nil {
						t.Fatal(err)
					}
					got := output.String()
					for i := range 5 {
						path := filepath.Join(s.TargetPath, "nested", fmt.Sprintf("movie-%d.nfo", i))
						requireScopeFile(t, path, true)
						hasPerFileName := strings.Contains(got, fmt.Sprintf("movie-%d.nfo", i))
						if level == helpers.LogLevelInfo && hasPerFileName {
							t.Fatalf("INFO 不应输出逐文件跳过明细（发现 movie-%d.nfo）：%s", i, got)
						}
						if level == helpers.LogLevelDebug && !hasPerFileName {
							t.Fatalf("DEBUG 应包含逐文件诊断 movie-%d.nfo：%s", i, got)
						}
					}
					if level == helpers.LogLevelInfo {
						infoLines := nonEmptyLogLines(got)
						if len(infoLines) == 0 || len(infoLines) > 3 {
							t.Fatalf("INFO 日志条数应汇总且有界（1..3），实际=%d：%s", len(infoLines), got)
						}
					}
				}
			})
		}
	}
}

func TestLocalCleanupSummarizesNonEmptyDirectories(t *testing.T) {
	for _, level := range []helpers.LogLevel{helpers.LogLevelInfo, helpers.LogLevelDebug} {
		t.Run(level.Label(), func(t *testing.T) {
			s := newScanResultTestSync(t)
			output := captureLocalComparisonLogs(t, s, level)
			var dirs []string
			for _, name := range []string{"nonempty-a", "nonempty-b", "nonempty-c", "empty"} {
				dir := filepath.Join(s.TargetPath, name)
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if name != "empty" {
					writeScopeFile(t, filepath.Join(dir, "keep.txt"))
				}
				dirs = append(dirs, dir)
			}
			dirs = append(dirs, filepath.Join(s.TargetPath, "missing"))
			if err := s.removeEmptyLocalDirs(dirs, nil); err != nil {
				t.Fatal(err)
			}
			got := output.String()
			for i, dir := range dirs[:4] {
				requireScopeFile(t, dir, i < 3)
			}
			if !strings.Contains(got, "[WARN]") || !strings.Contains(got, "empty") {
				t.Fatalf("应保留实际删除目录与缺失目录告警日志：%s", got)
			}
			for _, name := range []string{"nonempty-a", "nonempty-b", "nonempty-c"} {
				hasDirName := strings.Contains(got, name)
				if level == helpers.LogLevelInfo && hasDirName {
					t.Fatalf("INFO 不应逐目录输出保留的非空目录 %q：%s", name, got)
				}
				if level == helpers.LogLevelDebug && !hasDirName {
					t.Fatalf("DEBUG 应包含非空目录明细 %q：%s", name, got)
				}
			}
			if level == helpers.LogLevelInfo {
				infoLines := nonEmptyLogLines(got)
				if len(infoLines) > 4 {
					t.Fatalf("INFO 日志条数应有界（<=4），实际=%d：%s", len(infoLines), got)
				}
			}
		})
	}
}

func TestLocalComparisonLogsCleanupProtectionOnce(t *testing.T) {
	s := newScanResultTestSync(t)
	output := captureLocalComparisonLogs(t, s, helpers.LogLevelInfo)
	const reason = "custom-protection-reason-marker"
	s.skipMissingCleanup(reason)
	for _, name := range []string{"a", "b", "c"} {
		writeScopeFile(t, filepath.Join(s.TargetPath, name, "keep.txt"))
	}
	if err := s.compareLocalFilesWithTempTable(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		requireScopeFile(t, filepath.Join(s.TargetPath, name, "keep.txt"), true)
	}
	got := output.String()
	if strings.Count(got, reason) != 1 {
		t.Fatalf("保护原因应在 INFO 中输出一次，实际=%d：%s", strings.Count(got, reason), got)
	}
	if lines := nonEmptyLogLines(got); len(lines) > 2 {
		t.Fatalf("保护模式 INFO 日志应有界（<=2），实际=%d：%s", len(lines), got)
	}
}

func TestSyncPerFileSkipDiagnosticsAreDebugOnly(t *testing.T) {
	for _, level := range []helpers.LogLevel{helpers.LogLevelInfo, helpers.LogLevelDebug} {
		t.Run(level.Label(), func(t *testing.T) {
			s := newScanResultTestSync(t)
			output := captureLocalComparisonLogs(t, s, level)
			s.TmpSyncPath = true
			s.Config.VideoExt = []string{".mkv"}
			s.Config.MetaExt = []string{".nfo"}
			s.Config.MinVideoSizeBytes = 1 * 1024 * 1024
			s.Config.ExcludeNames = []string{"excluded.mkv"}
			if err := s.processNetFile(&SyncFileCache{SourceType: models.SourceType115, FileId: "file-123", PickCode: "pick-123", FileName: "movie.mkv", Path: "/source"}); err != nil {
				t.Fatal(err)
			}
			if s.ValidFile(&SyncFileCache{FileName: "note.txt"}) || s.ValidFile(&SyncFileCache{FileName: "small.mkv", FileSize: 1}) {
				t.Fatal("类型和大小筛选结果被改变")
			}
			if err := s.processNetFile(&SyncFileCache{FileName: "excluded.mkv", Path: "/source"}); err != nil {
				t.Fatal(err)
			}
			got := output.String()
			if level == helpers.LogLevelInfo {
				if strings.Contains(got, "file-123") || strings.Contains(got, "pick-123") || strings.Contains(got, "excluded.mkv") || strings.Contains(got, "note.txt") || strings.Contains(got, "small.mkv") {
					t.Fatalf("INFO 不应输出逐文件 file_id、pick_code 或跳过文件名：%s", got)
				}
				if lines := nonEmptyLogLines(got); len(lines) > 1 {
					t.Fatalf("INFO 逐文件跳过日志条数应有界，实际=%d：%s", len(lines), got)
				}
			} else {
				for _, token := range []string{"note.txt", "small.mkv", "excluded.mkv"} {
					if !strings.Contains(got, token) {
						t.Errorf("DEBUG 应保留逐文件跳过诊断 %q：%s", token, got)
					}
				}
			}
		})
	}
}
