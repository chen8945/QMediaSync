package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-telegram/bot/models"

	"qmediasync/internal/notification"
	"qmediasync/internal/scheduler/taskcontrol"
)

// 传输夹具记录真实 SDK 请求，保护面板复用、分段清理和持久回执之间的边界。
type panelRequest struct {
	method string
	id     int
	response
}

func newPanelClient(t *testing.T, intercept func(http.ResponseWriter, panelRequest) bool) (*client, func() []panelRequest) {
	t.Helper()
	requests := make(chan panelRequest, 256)
	var sequence atomic.Int32
	sequence.Store(100)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		id, _ := strconv.Atoi(r.FormValue("message_id"))
		request := panelRequest{method: filepath.Base(r.URL.Path), id: id, response: response{value: text{body: r.FormValue("text")}}}
		if value := r.FormValue("entities"); value != "" {
			if err := json.Unmarshal([]byte(value), &request.value.entities); err != nil {
				t.Error(err)
			}
		}
		if value := r.FormValue("reply_markup"); value != "" {
			var keyboard models.InlineKeyboardMarkup
			if err := json.Unmarshal([]byte(value), &keyboard); err != nil {
				t.Error(err)
			}
			request.keyboard = &keyboard
		}
		if request.method != "answerCallbackQuery" {
			requests <- request
		}
		if intercept != nil && intercept(w, request) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.method {
		case "sendMessage":
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, sequence.Add(1))
		case "editMessageText":
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, id)
		default:
			io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(remote.Close)
	c, err := newClient("token", "", remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.http.CloseIdleConnections)
	return c, func() []panelRequest {
		var result []panelRequest
		for len(requests) > 0 {
			result = append(result, <-requests)
		}
		return result
	}
}

func TestNavigationEditsPanelsAndPreservesTaskReceipts(t *testing.T) {
	c, take := newPanelClient(t, nil)
	op := &commandOperations{total: 4, receipt: &taskcontrol.Receipt{Accepted: []uint{3}}}
	runtime := NewRuntime(op)
	g := &generation{ctx: t.Context()}
	channel := &Channel{config: notification.TelegramChannelConfig{ChatID: "123"}, owner: t.Context()}
	s := &session{token: "token", current: g, channels: map[*Channel]struct{}{channel: {}}}
	var sequence int64
	dispatch := func(payload string, id int) []panelRequest {
		sequence++
		u := &models.Update{ID: sequence}
		if id == 0 {
			u.Message = &models.Message{Text: "/" + payload, Chat: models.Chat{ID: 123}, Entities: []models.MessageEntity{{Type: models.MessageEntityTypeBotCommand}}}
		} else {
			u.CallbackQuery = &models.CallbackQuery{ID: "q", Data: payload, Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: id, Chat: models.Chat{ID: 123}}}}
		}
		runtime.handle(t.Context(), c.api, u, s, g)
		return take()
	}
	wantOne := func(calls []panelRequest, method string, id int, body string) panelRequest {
		t.Helper()
		if len(calls) != 1 || calls[0].method != method || calls[0].id != id || !strings.Contains(calls[0].value.body, body) {
			t.Fatalf("回复方式、目标或内容错误：%+v", calls)
		}
		return calls[0]
	}
	home := wantOne(dispatch("start", 0), "sendMessage", 0, "欢迎使用")
	keyboard := home.keyboard.(*models.InlineKeyboardMarkup)
	if keyboard.InlineKeyboard[0][0].CallbackData != "nav get_strm_path" || keyboard.InlineKeyboard[1][0].CallbackData != "strm_sync" {
		t.Fatal("导航与任务按钮没有区分")
	}
	paths := wantOne(dispatch("nav get_strm_path #2 #2", 101), "editMessageText", 101, "目录 #3")
	if !strings.Contains(paths.value.body, "目录 #4") || strings.Contains(paths.value.body, "目录 #1") {
		t.Fatal("分页范围改变")
	}
	wantOne(dispatch("nav get_strm_path #2 #2", 101), "editMessageText", 101, "目录 #3")
	wantOne(dispatch("strm_inc #3", 101), "sendMessage", 0, "范围：同步目录 #3")
	if op.submitted != 1 || op.selection != 3 || op.full {
		t.Fatal("目录任务重复执行或范围改变")
	}
	// 回执中的旧式导航开启新面板，保留消息 102 的任务记录。
	wantOne(dispatch("start", 102), "sendMessage", 0, "欢迎使用")
	wantOne(dispatch("nav help", 103), "editMessageText", 103, "操作帮助")
	wantOne(dispatch("nav status", 103), "editMessageText", 103, "系统状态")
	wantOne(dispatch("nav start", 103), "editMessageText", 103, "欢迎使用")
	// 手输命令和旧版本按钮仍然可用，各自创建新的操作入口。
	wantOne(dispatch("status", 101), "sendMessage", 0, "系统状态")
	wantOne(dispatch("help", 0), "sendMessage", 0, "操作帮助")
	op.err = errors.New("内部查询错误")
	failure := wantOne(dispatch("nav get_strm_path #2 #2", 101), "editMessageText", 101, "目录查询失败")
	retry := failure.keyboard.(*models.InlineKeyboardMarkup).InlineKeyboard[0][0].CallbackData
	if retry != "nav get_strm_path #2 #2" {
		t.Fatal("故障重试丢失原参数")
	}
	op.err = nil
	wantOne(dispatch(retry, 101), "editMessageText", 101, "目录 #3")
	// 回调前缀不能把有副作用的命令变成可覆盖历史的导航。
	wantOne(dispatch("nav strm_inc #3", 101), "sendMessage", 0, "范围：同步目录 #3")
	if op.submitted != 2 {
		t.Fatal("每次任务点击应仅提交一次")
	}
	if err := c.send(t.Context(), "123", &notification.Notification{Title: "独立通知", Content: "仍须保留"}); err != nil {
		t.Fatal(err)
	}
	wantOne(take(), "sendMessage", 0, "独立通知")
}

func TestPanelGroupsGrowAndShrinkWithoutDeletingOtherMessages(t *testing.T) {
	c, take := newPanelClient(t, nil)
	s := &session{}
	if err := s.updatePanel(t.Context(), c, 123, 0, []response{homeReply()}); err != nil {
		t.Fatal(err)
	}
	take()
	long := heading("长目录 😀", strings.Repeat("😀", 2500))
	last := response{value: text{body: "目录 #7"}, keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("全量同步 #7", "strm_sync #7"), button("下一页", "get_strm_path #2 #1")}}}}
	if err := s.updatePanel(t.Context(), c, 123, 101, []response{{value: long, keyboard: homeNavigation()}, last}); err != nil {
		t.Fatal(err)
	}
	calls := take()
	if len(calls) != 3 || calls[0].method != "editMessageText" || calls[0].id != 101 || calls[1].method != "sendMessage" || calls[2].method != "sendMessage" {
		t.Fatalf("增长应复用已有分段并只补差额：%+v", calls)
	}
	var joined strings.Builder
	for i, call := range calls {
		if i < 2 {
			joined.WriteString(call.value.body)
		}
		for _, entity := range call.value.entities {
			if entity.Offset < 0 || entity.Length <= 0 || entity.Offset+entity.Length > units(call.value.body) {
				t.Fatal("分段实体超出正文")
			}
		}
	}
	if joined.String() != long.body {
		t.Fatal("超长正文丢失")
	}
	if keyboard := calls[0].keyboard.(*models.InlineKeyboardMarkup); keyboard.InlineKeyboard == nil || len(keyboard.InlineKeyboard) != 0 {
		t.Fatal("原首段按钮没有明确清空")
	}
	if calls[1].keyboard.(*models.InlineKeyboardMarkup).InlineKeyboard[0][0].CallbackData != "nav start" {
		t.Fatal("分段末尾导航丢失")
	}
	buttons := calls[2].keyboard.(*models.InlineKeyboardMarkup).InlineKeyboard[0]
	if buttons[0].CallbackData != "strm_sync #7" || buttons[1].CallbackData != "nav get_strm_path #2 #1" {
		t.Fatal("目录操作或分页参数改变")
	}
	if err := c.send(t.Context(), "123", &notification.Notification{Title: "应保留的通知"}); err != nil {
		t.Fatal(err)
	}
	take() // 消息 104 属于通知，不属于操作面板。
	// 另一会话即使引用相同数字 ID，也不能关联到本会话的多段面板。
	if err := s.updatePanel(t.Context(), c, 456, 101, []response{homeReply()}); err != nil {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 1 || calls[0].method != "editMessageText" || calls[0].id != 101 {
		t.Fatal("不能改写或删除其他会话的分段", calls)
	}
	if err := s.updatePanel(t.Context(), c, 123, 103, []response{helpReply()}); err != nil {
		t.Fatal(err)
	}
	calls = take()
	if len(calls) != 3 || calls[0].method != "editMessageText" || calls[0].id != 101 || calls[1].method != "deleteMessage" || calls[1].id != 102 || calls[2].method != "deleteMessage" || calls[2].id != 103 {
		t.Fatalf("收缩只能删除本组多余分段：%+v", calls)
	}
	if err := s.updatePanel(t.Context(), c, 456, 103, []response{homeReply()}); err != nil {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 1 || calls[0].method != "editMessageText" || calls[0].id != 103 {
		t.Fatal("已移除分段的关联不能跨会话复用", calls)
	}
}

func TestMissingMiddlePanelMessageRebuildsInReadingOrder(t *testing.T) {
	var missing atomic.Bool
	c, take := newPanelClient(t, func(w http.ResponseWriter, request panelRequest) bool {
		if !missing.Load() || request.id != 102 || (request.method != "editMessageText" && request.method != "deleteMessage") {
			return false
		}
		operation := "edit"
		if request.method == "deleteMessage" {
			operation = "delete"
		}
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"ok":false,"error_code":400,"description":"message to %s not found"}`, operation)
		return true
	})
	s := &session{}
	if err := s.updatePanel(t.Context(), c, 123, 0, []response{homeReply(), helpReply(), homeReply()}); err != nil {
		t.Fatal(err)
	}
	take()
	missing.Store(true)
	if err := s.updatePanel(t.Context(), c, 123, 103, []response{helpReply(), homeReply()}); err != nil {
		t.Fatal(err)
	}
	calls := take()
	wantMethods := []string{"editMessageText", "editMessageText", "sendMessage", "sendMessage", "deleteMessage", "deleteMessage", "deleteMessage"}
	wantIDs := []int{101, 102, 0, 0, 101, 102, 103}
	if len(calls) != len(wantMethods) {
		t.Fatal(calls)
	}
	for i, call := range calls {
		if call.method != wantMethods[i] || call.id != wantIDs[i] {
			t.Fatal("不能仅补发缺失的中间分段", calls)
		}
	}
	if !strings.Contains(calls[2].value.body, "操作帮助") || !strings.Contains(calls[3].value.body, "欢迎使用") {
		t.Fatal("重建后阅读顺序颠倒")
	}
	if err := s.updatePanel(t.Context(), c, 123, 105, []response{homeReply()}); err != nil {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 2 || calls[0].id != 104 || calls[1].id != 105 || calls[1].method != "deleteMessage" {
		t.Fatal("重建后仍关联旧消息", calls)
	}
	if err := s.updatePanel(t.Context(), c, 123, 103, []response{helpReply()}); err != nil {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 1 || calls[0].method != "editMessageText" || calls[0].id != 104 {
		t.Fatal("重建前已排队的旧回调应复用新面板", calls)
	}
}

func TestPanelEditFailuresOnlyRebuildForKnownUnavailableMessages(t *testing.T) {
	for _, test := range []struct {
		name, description string
		code              int
		rebuild, failed   bool
	}{
		{"内容未变化", "message is not modified", 400, false, false},
		{"消息已删除", "message to edit not found", 400, true, false},
		{"消息无法编辑", "message can't be edited", 400, true, false},
		{"实体错误", "can't parse entities", 400, false, true},
		{"结果未知", "internal server error", 500, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, take := newPanelClient(t, func(w http.ResponseWriter, request panelRequest) bool {
				if request.method != "editMessageText" && request.method != "deleteMessage" {
					return false
				}
				code, description := test.code, test.description
				if request.method == "deleteMessage" {
					code, description = 400, "message to delete not found"
				}
				w.WriteHeader(code)
				json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": code, "description": description})
				return true
			})
			s := &session{}
			err := s.updatePanel(t.Context(), c, 123, 77, []response{helpReply()})
			if (err != nil) != test.failed {
				t.Fatal(err)
			}
			calls := take()
			want := []string{"editMessageText"}
			if test.rebuild {
				want = append(want, "sendMessage", "deleteMessage")
			}
			var methods []string
			for _, call := range calls {
				methods = append(methods, call.method)
			}
			if !slices.Equal(methods, want) {
				t.Fatal("编辑错误导致额外发送或丢失回退", methods)
			}
		})
	}
}

func TestPanelPartialSendAndCleanupCanBeRetriedWithoutOrphans(t *testing.T) {
	var fail atomic.Bool
	var sends atomic.Int32
	c, take := newPanelClient(t, func(w http.ResponseWriter, request panelRequest) bool {
		if request.method == "sendMessage" && sends.Add(1) == 3 && fail.Load() {
			w.WriteHeader(500)
			io.WriteString(w, `{"ok":false,"error_code":500,"description":"unknown delivery"}`)
			return true
		}
		if request.method == "deleteMessage" && request.id == 102 && fail.Load() {
			w.WriteHeader(403)
			io.WriteString(w, `{"ok":false,"error_code":403,"description":"forbidden"}`)
			return true
		}
		return false
	})
	s := &session{}
	if err := s.updatePanel(t.Context(), c, 123, 0, []response{homeReply()}); err != nil {
		t.Fatal(err)
	}
	take()
	fail.Store(true)
	parts := []response{homeReply(), helpReply(), {value: text{body: "第三段"}, keyboard: homeNavigation()}}
	if err := s.updatePanel(t.Context(), c, 123, 101, parts); err == nil {
		t.Fatal("未知发送结果应停止，不自动补发")
	}
	if calls := take(); len(calls) != 3 {
		t.Fatal("失败发送被重复执行", calls)
	}
	// 已成功新增的消息 102 需要保留在组内；收缩清理失败后仍可再次清理。
	if err := s.updatePanel(t.Context(), c, 123, 102, []response{homeReply()}); err == nil {
		t.Fatal("清理失败应保留错误")
	}
	take()
	fail.Store(false)
	if err := s.updatePanel(t.Context(), c, 123, 101, []response{helpReply()}); err != nil {
		t.Fatal(err)
	}
	calls := take()
	if len(calls) != 2 || calls[0].method != "editMessageText" || calls[0].id != 101 || calls[1].method != "deleteMessage" || calls[1].id != 102 {
		t.Fatal("部分成功后丢失已发送消息，导致孤立分段", calls)
	}
}

func TestPanelRateLimitCancellationStopsWithoutNewMessages(t *testing.T) {
	entered := make(chan struct{})
	c, take := newPanelClient(t, func(w http.ResponseWriter, request panelRequest) bool {
		if request.method != "editMessageText" {
			return false
		}
		w.WriteHeader(429)
		io.WriteString(w, `{"ok":false,"error_code":429,"description":"limited","parameters":{"retry_after":3600}}`)
		close(entered)
		return true
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		s := &session{}
		finished <- s.updatePanel(ctx, c, 123, 77, []response{homeReply()})
	}()
	await(t, entered)
	cancel()
	if err := await(t, finished); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 1 || calls[0].method != "editMessageText" {
		t.Fatal("取消后重发或补发消息", calls)
	}
}

func TestOldPanelButtonsStillWorkAfterBoundedHistoryIsEvicted(t *testing.T) {
	c, take := newPanelClient(t, nil)
	s := &session{}
	for range 40 {
		if err := s.updatePanel(t.Context(), c, 123, 0, []response{homeReply()}); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.panels) > 32 {
		t.Fatal("历史操作面板无限积累")
	}
	take()
	if err := s.updatePanel(t.Context(), c, 123, 101, []response{helpReply()}); err != nil {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 1 || calls[0].method != "editMessageText" || calls[0].id != 101 {
		t.Fatal("已淘汰的旧面板应只更新被点击消息", calls)
	}
}

func TestQueuedNavigationAfterPanelShrinksReusesCurrentMenu(t *testing.T) {
	var deleted atomic.Bool
	c, take := newPanelClient(t, func(w http.ResponseWriter, request panelRequest) bool {
		if request.id != 102 {
			return false
		}
		operation := ""
		if request.method == "editMessageText" && deleted.Load() {
			operation = "edit"
		}
		if request.method == "deleteMessage" && deleted.Swap(true) {
			operation = "delete"
		}
		if operation == "" {
			return false
		}
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"ok":false,"error_code":400,"description":"message to %s not found"}`, operation)
		return true
	})
	runtime := NewRuntime(&commandOperations{total: 21})
	g := &generation{ctx: t.Context()}
	channel := &Channel{config: notification.TelegramChannelConfig{ChatID: "123"}, owner: t.Context()}
	s := &session{token: "token", current: g, channels: map[*Channel]struct{}{channel: {}}}
	replies, err := runtime.command(t.Context(), "get_strm_path", []string{"#1", "#21"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.updatePanel(t.Context(), c, 123, 0, replies); err != nil {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 2 {
		t.Fatal("应展示两段目录列表", calls)
	}
	// 两次点击都在末段被删除前到达，接收器随后按顺序处理。
	for sequence := int64(1); sequence <= 2; sequence++ {
		u := &models.Update{ID: sequence, CallbackQuery: &models.CallbackQuery{ID: strconv.FormatInt(sequence, 10), Data: "nav start", Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 102, Chat: models.Chat{ID: 123}}}}}
		runtime.handle(t.Context(), c.api, u, s, g)
		calls := take()
		wantCount := 1
		if sequence == 1 {
			wantCount = 2
		}
		if len(calls) != wantCount || calls[0].method != "editMessageText" || calls[0].id != 101 {
			t.Fatalf("第 %d 次回调应复用原菜单：%+v", sequence, calls)
		}
		if sequence == 1 && (calls[1].method != "deleteMessage" || calls[1].id != 102) {
			t.Fatal("第一次返回菜单应清理末段", calls)
		}
	}
}

func TestRetiredPanelMessageHistoryStaysBounded(t *testing.T) {
	c, take := newPanelClient(t, nil)
	s := &session{}
	if err := s.updatePanel(t.Context(), c, 123, 0, []response{homeReply()}); err != nil {
		t.Fatal(err)
	}
	take()
	lastID := 0
	for range 40 {
		if err := s.updatePanel(t.Context(), c, 123, 101, []response{homeReply(), helpReply()}); err != nil {
			t.Fatal(err)
		}
		lastID = s.panels[0].messageIDs[1]
		if err := s.updatePanel(t.Context(), c, 123, lastID, []response{homeReply()}); err != nil {
			t.Fatal(err)
		}
		take()
	}
	if len(s.panels[0].retiredIDs) > 32 {
		t.Fatal("已移除分段的历史无限积累")
	}
	if err := s.updatePanel(t.Context(), c, 123, lastID, []response{helpReply()}); err != nil {
		t.Fatal(err)
	}
	if calls := take(); len(calls) != 1 || calls[0].method != "editMessageText" || calls[0].id != 101 {
		t.Fatal("最近移除分段的旧回调失去面板关联", calls)
	}
}
