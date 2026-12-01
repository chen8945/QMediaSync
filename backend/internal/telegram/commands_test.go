package telegram

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"

	"qmediasync/internal/synccron"
	"qmediasync/internal/taskcontrol"
)

type commandOperations struct {
	selection uint
	full      bool
	submitted int
	total     int
}

func (o *commandOperations) Submit(_ context.Context, _ synccron.SyncTaskType, id uint, full bool) (taskcontrol.Receipt, error) {
	o.selection = id
	o.full = full
	o.submitted++
	return taskcontrol.Receipt{Accepted: []uint{7}, Rejected: map[uint]string{8: "重复任务"}}, nil
}
func (o *commandOperations) List(_ context.Context, _ synccron.SyncTaskType, offset, size int, _ string) ([]taskcontrol.Path, int64, error) {
	var paths []taskcontrol.Path
	total := o.total
	if total == 0 {
		total = 105
	}
	for i := offset; i < min(offset+size, total); i++ {
		paths = append(paths, taskcontrol.Path{ID: uint(i + 1), Source: strings.Repeat("长路径<>&😀", 10), Target: "/target", MediaType: "movie"})
	}
	return paths, int64(total), nil
}

func TestCommandsPreserveSelectionAndReportActualReceipt(t *testing.T) {
	op := &commandOperations{}
	runtime := NewRuntime(op)
	for _, args := range [][]string{nil, {"#0"}, {"#7"}} {
		replies, err := runtime.command(t.Context(), "strm_sync", args)
		if err != nil || len(replies) != 1 {
			t.Fatal(err)
		}
		if !strings.Contains(replies[0].value.body, "已受理 1 个目录，拒绝 1 个目录") || !op.full {
			t.Fatal(replies)
		}
		if len(args) > 0 && args[0] == "#7" && op.selection != 7 {
			t.Fatal("指定目录丢失")
		}
	}
	before := op.submitted
	for _, args := range [][]string{{"#-1"}, {"#18446744073709551616"}, {"#9223372036854775808"}, {"#1", "#2"}, {"1"}} {
		if _, err := runtime.command(t.Context(), "scrape", args); err != nil {
			t.Fatal(err)
		}
	}
	if op.submitted != before {
		t.Fatal("无效参数产生了副作用")
	}
}

func TestLargePathListsKeepEveryDirectoryAndItsOldButtons(t *testing.T) {
	runtime := NewRuntime(&commandOperations{})
	replies, err := runtime.command(t.Context(), "get_scrape_path", nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, reply := range replies {
		if units(reply.value.body) > 4096 {
			t.Fatal("列表没有按正文分段")
		}
		keyboard := reply.keyboard.(*models.InlineKeyboardMarkup)
		for _, row := range keyboard.InlineKeyboard {
			for _, button := range row {
				seen[button.CallbackData]++
				id := strings.TrimPrefix(button.CallbackData, "scrape ")
				if !strings.Contains(reply.value.body, "ID："+id+"\n") {
					t.Fatal("按钮未跟随对应目录")
				}
			}
		}
	}
	for id := 1; id <= 105; id++ {
		if seen[fmt.Sprintf("scrape #%d", id)] != 1 {
			t.Fatalf("目录 %d 的旧按钮丢失或重复", id)
		}
	}
}

func TestLargeLogicalPageKeepsExistingPageSizeSemantics(t *testing.T) {
	runtime := NewRuntime(&commandOperations{total: 305})
	replies, err := runtime.command(t.Context(), "get_strm_path", []string{"#2", "#150"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, reply := range replies {
		for _, row := range reply.keyboard.(*models.InlineKeyboardMarkup).InlineKeyboard {
			for _, button := range row {
				seen[button.CallbackData] = true
			}
		}
	}
	if len(seen) != 300 {
		t.Fatalf("大页目录数量错误：%d 个按钮", len(seen))
	}
	for id := 151; id <= 300; id++ {
		for _, cmd := range []string{"strm_inc", "strm_sync"} {
			if !seen[fmt.Sprintf("%s #%d", cmd, id)] {
				t.Fatalf("目录 %d 遗漏", id)
			}
		}
	}
}
