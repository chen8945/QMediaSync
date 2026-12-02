package notification

import (
	"encoding/json"
	"testing"
	"time"
)

func TestResultSnapshotsDoNotChangeNotificationJSON(t *testing.T) {
	n := Notification{ID: "original", Type: ScrapeFinished, Title: "原始标题", Content: "原始正文", Metadata: map[string]any{"html": true}, Timestamp: time.Unix(123, 0), Priority: NormalPriority, Image: "poster.jpg"}
	before, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	n.ScrapeResult = &ScrapeResult{Name: "快照名称", Year: 2026}
	n.BatchResult = &BatchResult{TaskName: "任务", Succeeded: 1}
	after, err := json.Marshal(n)
	if err != nil || string(after) != string(before) {
		t.Fatalf("结果快照改变了外部 JSON：%s，%v", after, err)
	}
}
