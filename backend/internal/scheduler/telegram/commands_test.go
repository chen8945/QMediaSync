package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"

	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/taskcontrol"
)

type commandOperations struct {
	selection uint
	full      bool
	submitted int
	total     int
	kind      synccron.SyncTaskType
	receipt   *taskcontrol.Receipt
	err       error
	empty     bool
	source    string
	queries   int
}

func (o *commandOperations) Submit(_ context.Context, kind synccron.SyncTaskType, id uint, full bool) (taskcontrol.Receipt, error) {
	o.selection = id
	o.full = full
	o.kind = kind
	o.submitted++
	if o.receipt != nil {
		return *o.receipt, o.err
	}
	return taskcontrol.Receipt{Accepted: []uint{7}, Rejected: map[uint]string{8: "重复任务"}}, nil
}
func (o *commandOperations) List(_ context.Context, _ synccron.SyncTaskType, offset, size int, source string) ([]taskcontrol.Path, int64, error) {
	o.queries++
	o.source = source
	if size > 100 {
		return nil, 0, errors.New("单次查询超过 100 条")
	}
	if o.empty || o.err != nil {
		return nil, 0, o.err
	}
	var paths []taskcontrol.Path
	total := o.total
	if total == 0 {
		total = 105
	}
	for i := offset; i < min(offset+size, total); i++ {
		paths = append(paths, taskcontrol.Path{ID: uint(i + 1), Source: strings.Repeat("长路径<>&😀", 10), Target: "/target", SourceType: "local", MediaType: "tvshow"})
	}
	return paths, int64(total), nil
}

func TestCommandsPreserveSelectionAndReportActualReceipt(t *testing.T) {
	op := &commandOperations{}
	runtime := NewRuntime(op)
	for _, cmd := range []string{"strm_sync", "strm_inc", "scrape"} {
		for _, args := range [][]string{nil, {"#0"}, {"#7"}} {
			replies, err := runtime.command(t.Context(), cmd, args)
			if err != nil || len(replies) != 1 {
				t.Fatal(err)
			}
			if !strings.Contains(replies[0].value.body, "已加入队列：1 个目录\n本次未加入：1 个目录") || !strings.Contains(replies[0].value.body, "#8：重复任务") || op.full != (cmd == "strm_sync") {
				t.Fatal(replies)
			}
			if len(args) > 0 && args[0] == "#7" && op.selection != 7 {
				t.Fatal("指定目录丢失")
			}
			if (len(args) == 0 || args[0] == "#0") && (op.selection != 0 || !strings.Contains(replies[0].value.body, "范围：全部")) {
				t.Fatal("全部目录语义丢失")
			}
			if (op.kind == synccron.SyncTaskTypeScrape) != (cmd == "scrape") {
				t.Fatal("任务类型改变")
			}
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
	queries := op.queries
	for _, test := range []struct {
		cmd  string
		args []string
	}{
		{"get_strm_path", []string{"#-1"}}, {"get_strm_path", []string{"#9223372036854775807", "#2"}},
		{"get_scrape_path", []string{"#unknown"}}, {"get_scrape_path", []string{"local"}}, {"get_scrape_path", []string{"#local", "#115"}},
	} {
		if _, err := runtime.command(t.Context(), test.cmd, test.args); err != nil {
			t.Fatal(err)
		}
	}
	if op.queries != queries || op.submitted != before {
		t.Fatal("无效目录参数查询了数据库或提交任务")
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
		if !strings.Contains(reply.value.body, "来源：本地") || !strings.Contains(reply.value.body, "媒体类型：电视剧") || !strings.Contains(reply.value.body, "配置更新：暂无记录") || strings.Contains(reply.value.body, "1970") {
			t.Fatal("目录字段语义错误", reply.value.body)
		}
		for _, row := range keyboard.InlineKeyboard {
			for _, button := range row {
				if !strings.HasPrefix(button.CallbackData, "scrape #") {
					continue
				}
				seen[button.CallbackData]++
				id := strings.TrimPrefix(button.CallbackData, "scrape ")
				if !strings.Contains(reply.value.body, "目录 "+id+"\n") {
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

// 第二个内部页等待取消，保护大逻辑页的部分结果和共享查询预算。
type blockedListOperations struct {
	commandOperations
	entered chan struct{}
}

func (o *blockedListOperations) List(ctx context.Context, kind synccron.SyncTaskType, offset, size int, source string) ([]taskcontrol.Path, int64, error) {
	if offset == 0 {
		return o.commandOperations.List(ctx, kind, offset, size, source)
	}
	close(o.entered)
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

func TestDirectoryQueryCancellationKeepsPartialPageAndDoesNotSubmit(t *testing.T) {
	op := &blockedListOperations{commandOperations: commandOperations{total: 205}, entered: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		replies []response
		err     error
	}
	done := make(chan result, 1)
	go func() {
		replies, err := NewRuntime(op).command(ctx, "get_strm_path", []string{"#1", "#150"})
		done <- result{replies, err}
	}()
	await(t, op.entered)
	cancel()
	got := await(t, done)
	if !errors.Is(got.err, context.Canceled) || len(got.replies) < 2 || !strings.Contains(got.replies[len(got.replies)-1].value.body, "部分目录") || op.submitted != 0 {
		t.Fatal("取消没有保留部分查询或错误地重提任务", got)
	}
	buttons := replyButtons(got.replies)
	if buttons["get_strm_path #1 #150"] != 1 || buttons["strm_sync #100"] != 1 || buttons["strm_sync #101"] != 0 {
		t.Fatal("中断后的已知范围或只读重试不正确", buttons)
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
			if len(row) > 0 && strings.HasPrefix(row[0].CallbackData, "strm_") {
				if len(row) != 2 || !strings.HasPrefix(row[0].CallbackData, "strm_sync #") || row[1].CallbackData != strings.Replace(row[0].CallbackData, "strm_sync", "strm_inc", 1) {
					t.Fatal("同目录的全量、增量按钮顺序或范围错误", row)
				}
			}
			for _, button := range row {
				if strings.HasPrefix(button.CallbackData, "strm_") {
					seen[button.CallbackData] = true
				}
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

func replyButtons(replies []response) map[string]int {
	buttons := map[string]int{}
	for _, reply := range replies {
		if keyboard, ok := reply.keyboard.(*models.InlineKeyboardMarkup); ok {
			for _, row := range keyboard.InlineKeyboard {
				for _, button := range row {
					buttons[button.CallbackData]++
				}
			}
		}
	}
	return buttons
}

func TestHomeAndHelpKeepTaskScopeAndCommandOrder(t *testing.T) {
	runtime := NewRuntime(nil)
	replies, err := runtime.command(t.Context(), "start", nil)
	if err != nil || len(replies) != 1 {
		t.Fatal(replies, err)
	}
	home := replies[0]
	if len(home.value.entities) == 0 || home.value.entities[0].Offset != 0 || home.value.entities[0].Length != units("👋 欢迎使用 QMediaSync Bot") {
		t.Fatal("欢迎语没有整行加粗")
	}
	keyboard := home.keyboard.(*models.InlineKeyboardMarkup)
	want := [][]string{{"get_strm_path", "get_scrape_path"}, {"strm_sync", "strm_inc"}, {"scrape", "status"}}
	if len(keyboard.InlineKeyboard) != len(want) {
		t.Fatal("首页行数改变")
	}
	for i, row := range keyboard.InlineKeyboard {
		if len(row) != 2 {
			t.Fatal("首页应为两列")
		}
		for j, button := range row {
			if len([]rune(button.Text)) != 6 || button.CallbackData != want[i][j] {
				t.Fatal("按钮范围、顺序或六字布局不符", button)
			}
		}
	}
	help, err := runtime.command(t.Context(), "help", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := help[0].value.body
	for _, command := range []string{"/strm_sync #7", "/strm_inc #7", "/scrape #11", "/get_strm_path #2 #20", "/get_scrape_path #115", "/status", "#0", "系统警告", "#emby_media", "#jellyfin_media"} {
		if !strings.Contains(body, command) {
			t.Fatalf("帮助遗漏有效用法 %s", command)
		}
	}
	if strings.Index(body, "/strm_sync") > strings.Index(body, "/strm_inc") {
		t.Fatal("帮助中的全量未排在增量前")
	}
}

func TestDirectoryNavigationPreservesQueryAndNeverSubmits(t *testing.T) {
	for _, test := range []struct {
		name, command, source, contains string
		args                            []string
		total                           int
		empty, failed                   bool
		want, absent                    []string
	}{
		{name: "首页", command: "get_strm_path", args: []string{"#1", "#2"}, total: 5, want: []string{"get_strm_path #2 #2", "get_strm_path #1 #2"}, absent: []string{"get_strm_path #0 #2"}},
		{name: "中页", command: "get_strm_path", args: []string{"#2", "#2"}, total: 5, want: []string{"get_strm_path #1 #2", "get_strm_path #2 #2", "get_strm_path #3 #2"}},
		{name: "末页", command: "get_strm_path", args: []string{"#3", "#2"}, total: 5, want: []string{"get_strm_path #2 #2", "get_strm_path #3 #2"}, absent: []string{"get_strm_path #4 #2"}},
		{name: "越界", command: "get_strm_path", args: []string{"#4", "#2"}, total: 5, contains: "当前页没有目录", want: []string{"get_strm_path #3 #2", "get_strm_path #1 #2"}},
		{name: "未配置", command: "get_strm_path", empty: true, contains: "尚未配置同步目录", want: []string{"get_strm_path #1 #20"}, absent: []string{"get_strm_path #2 #20"}},
		{name: "刮削全部", command: "get_scrape_path", total: 205, want: []string{"get_scrape_path"}},
		{name: "刮削筛选", command: "get_scrape_path", args: []string{"#local"}, total: 3, source: "local", want: []string{"get_scrape_path #local"}},
		{name: "筛选无结果", command: "get_scrape_path", args: []string{"#115"}, source: "115", empty: true, contains: "当前来源没有刮削目录", want: []string{"get_scrape_path #115", "get_scrape_path"}},
		{name: "查询失败", command: "get_strm_path", args: []string{"#2", "#7"}, failed: true, contains: "目录查询失败", want: []string{"get_strm_path #2 #7"}},
		{name: "筛选查询失败", command: "get_scrape_path", args: []string{"#openlist"}, source: "openlist", failed: true, contains: "目录查询失败", want: []string{"get_scrape_path #openlist"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := &commandOperations{total: test.total, empty: test.empty}
			if test.failed {
				op.err = errors.New("database credentials must not leak")
			}
			runtime := NewRuntime(op)
			replies, err := runtime.command(t.Context(), test.command, test.args)
			if (err != nil) != test.failed || len(replies) == 0 || op.source != test.source {
				t.Fatal(replies, err, op.source)
			}
			buttons := replyButtons(replies)
			for _, callback := range append(test.want, "start") {
				if buttons[callback] != 1 {
					t.Fatal("导航丢失或在逻辑页中重复", callback, buttons)
				}
			}
			for _, callback := range test.absent {
				if buttons[callback] != 0 {
					t.Fatal("无效页导航", callback)
				}
			}
			last := replies[len(replies)-1]
			if !strings.Contains(last.value.body, test.contains) || strings.Contains(last.value.body, "credentials") {
				t.Fatal("空状态、错误反馈或敏感错误不符", last)
			}
			for callback := range buttons {
				if callback == "start" || strings.HasPrefix(callback, "get_") {
					parts := strings.Fields(callback)
					if _, err := runtime.command(t.Context(), parts[0], parts[1:]); err != nil && !test.failed {
						t.Fatal("导航生成了无效命令", callback, err)
					}
				}
			}
			if op.submitted != 0 {
				t.Fatal("只读导航提交了任务")
			}
		})
	}
}

func TestReceiptKeepsConfirmedResultsOnInterruptedSubmission(t *testing.T) {
	for _, test := range []struct {
		name    string
		receipt taskcontrol.Receipt
		err     error
	}{
		{"全部加入", taskcontrol.Receipt{Accepted: []uint{7, 8}}, nil},
		{"全部拒绝", taskcontrol.Receipt{Rejected: map[uint]string{8: "任务已存在"}}, nil},
		{"部分结果后中断", taskcontrol.Receipt{Accepted: []uint{7}, Rejected: map[uint]string{8: "队列已满"}}, errors.New("secret database error")},
		{"尚无结果时失败", taskcontrol.Receipt{}, errors.New("secret database error")},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := &commandOperations{receipt: &test.receipt, err: test.err}
			replies, err := NewRuntime(op).command(t.Context(), "strm_inc", nil)
			if !errors.Is(err, test.err) || len(replies) != 1 || op.submitted != 1 {
				t.Fatal(replies, err, op.submitted)
			}
			body := replies[0].value.body
			for _, count := range []string{fmt.Sprintf("已加入队列：%d 个目录", len(test.receipt.Accepted)), fmt.Sprintf("本次未加入：%d 个目录", len(test.receipt.Rejected))} {
				if !strings.Contains(body, count) {
					t.Fatal("已确认结果丢失", body)
				}
			}
			if test.err != nil && (!strings.Contains(body, "尚未确认") || strings.Contains(body, "secret")) {
				t.Fatal("中断反馈没有区分未知结果或泄露底层错误", body)
			}
			for command := range replyButtons(replies) {
				if strings.HasPrefix(command, "strm_") || strings.HasPrefix(command, "scrape") {
					t.Fatal("提交失败出现自动重试任务入口")
				}
			}
		})
	}
}

type emptyPageScrapeOps struct {
	commandOperations
}

func (o *emptyPageScrapeOps) List(_ context.Context, _ synccron.SyncTaskType, _, _ int, _ string) ([]taskcontrol.Path, int64, error) {
	return nil, 5, nil
}

func TestScrapeEmptyPageDoesNotEmitStrmReturnHomeButton(t *testing.T) {
	op := &emptyPageScrapeOps{}
	replies, err := NewRuntime(op).command(t.Context(), "scrape_list", nil)
	if err != nil {
		t.Fatal(err)
	}
	for cmd := range replyButtons(replies) {
		if strings.Contains(cmd, "#1 #") {
			t.Fatalf("刮削空页不应生成 STRM 分页返回首页按钮：%s", cmd)
		}
	}
}
