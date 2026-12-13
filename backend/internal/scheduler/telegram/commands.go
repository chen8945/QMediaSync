package telegram

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/taskcontrol"
)

// Operations 是命令需要的业务接口，不暴露 Gin 或 Telegram 类型。
type Operations interface {
	// Submit 向共享任务队列提交范围任务，并返回逐目录受理结果。
	Submit(context.Context, synccron.SyncTaskType, uint, bool) (taskcontrol.Receipt, error)
	// List 按查询条件返回目录快照和匹配目录总数。
	List(context.Context, synccron.SyncTaskType, int, int, string) ([]taskcontrol.Path, int64, error)
}
type response struct {
	value    text
	keyboard models.ReplyMarkup
}

func (r *Runtime) handle(ctx context.Context, api *bot.Bot, u *models.Update, s *session, g *generation) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logError(fmt.Errorf("命令处理异常：%v", recovered), s.token)
		}
	}()
	if u == nil || ctx.Err() != nil {
		return
	}
	// 领取先于副作用；失败的反馈不能引起重复受理。
	next := s.offset.Load()
	for int64(u.ID) >= next && !s.offset.CompareAndSwap(next, int64(u.ID)+1) {
		next = s.offset.Load()
	}
	if int64(u.ID) < next {
		return
	}
	var chat int64
	var payload, callback string
	var messageID int
	var editPanel bool
	if u.CallbackQuery != nil {
		q := u.CallbackQuery
		payload = q.Data
		payload, editPanel = strings.CutPrefix(payload, "nav ")
		callback = q.ID
		if q.Message.Message != nil {
			chat = q.Message.Message.Chat.ID
			messageID = q.Message.Message.ID
		} else if q.Message.InaccessibleMessage != nil {
			chat = q.Message.InaccessibleMessage.Chat.ID
			messageID = q.Message.InaccessibleMessage.MessageID
		} else {
			return
		}
	} else if m := u.Message; m != nil {
		if len(m.Entities) == 0 || m.Entities[0].Type != models.MessageEntityTypeBotCommand || m.Entities[0].Offset != 0 || !strings.HasPrefix(m.Text, "/") {
			return
		}
		payload = strings.TrimPrefix(m.Text, "/")
		chat = m.Chat.ID
	} else {
		return
	}
	parts := strings.Fields(payload)
	if len(parts) == 0 {
		return
	}
	cmd := parts[0]
	if base, name, ok := strings.Cut(cmd, "@"); ok {
		if !slices.ContainsFunc(g.usernames, func(username string) bool { return strings.EqualFold(username, name) }) {
			return
		}
		cmd = base
	}
	channel := r.admit(s, g, chat)
	if channel == nil {
		return
	}
	defer r.release(channel)
	commandCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if callback != "" {
		_, err := api.AnswerCallbackQuery(commandCtx, &bot.AnswerCallbackQueryParams{CallbackQueryID: callback})
		logError(err, s.token)
	}
	replies, err := r.command(commandCtx, cmd, parts[1:])
	if err != nil {
		logError(err, s.token)
		if len(replies) == 0 {
			replies = append(replies, response{value: text{body: "操作失败，请稍后重试，或输入 /help 查看帮助"}})
		}
	}
	sender := &client{api: api}
	if isNavigation(cmd) {
		if !editPanel {
			messageID = 0
		}
		logError(s.updatePanel(commandCtx, sender, chat, messageID, replies), s.token)
		return
	}
	for _, reply := range replies {
		if err := sender.sendText(commandCtx, chat, reply.value, reply.keyboard); err != nil {
			logError(err, s.token)
			return
		}
	}
}

func parseIDs(args []string, count int) ([]uint, error) {
	if len(args) > count {
		return nil, fmt.Errorf("参数过多")
	}
	result := make([]uint, len(args))
	for i, arg := range args {
		if !strings.HasPrefix(arg, "#") || len(arg) < 2 {
			return nil, fmt.Errorf("参数格式为 #数字")
		}
		number, err := strconv.ParseUint(arg[1:], 10, strconv.IntSize-1)
		if err != nil {
			return nil, fmt.Errorf("参数须为非负整数")
		}
		result[i] = uint(number)
	}
	return result, nil
}
func button(label, data string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: label, CallbackData: data}
}

type commandDisplay struct {
	name, title, home, example, usage string
}

var commandDisplays = []commandDisplay{
	{"get_strm_path", "同步目录", "查看同步目录", "/get_strm_path", "查看同步目录"},
	{"get_scrape_path", "刮削目录", "查看刮削目录", "/get_scrape_path", "查看全部刮削目录"},
	{"strm_sync", "全量同步", "全部全量同步", "/strm_sync #7", "全量同步目录 #7"},
	{"strm_inc", "增量同步", "全部增量同步", "/strm_inc #7", "增量同步目录 #7"},
	{"scrape", "刮削整理", "全部刮削整理", "/scrape #11", "刮削整理目录 #11"},
	{"status", "系统状态", "查看系统状态", "/status", "查询状态"},
}

func homeNavigation() *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("返回菜单", "start")}}}
}

func homeReply() response {
	var rows [][]models.InlineKeyboardButton
	for i := 0; i < len(commandDisplays); i += 2 {
		a, b := commandDisplays[i], commandDisplays[i+1]
		rows = append(rows, []models.InlineKeyboardButton{button(a.home, a.name), button(b.home, b.name)})
	}
	return response{value: heading("👋 欢迎使用 QMediaSync Bot", "\n选择目录操作，或直接处理全部目录。\n\n命令与参数：/help"), keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: rows}}
}

func helpReply() response {
	var b messageBuilder
	b.add("操作帮助", models.MessageEntityTypeBold)
	for _, section := range []struct {
		title    string
		commands []commandDisplay
	}{{"选择目录", commandDisplays[:2]}, {"执行任务", commandDisplays[2:5]}} {
		b.add("\n\n", "")
		b.add(section.title, models.MessageEntityTypeBold)
		for _, command := range section.commands {
			b.add("\n", "")
			b.add(command.example, models.MessageEntityTypeCode)
			b.add(" "+command.usage, "")
			if command.name == "get_strm_path" {
				b.add("\n/get_strm_path #2 #20 第 2 页，每页 20 个", "")
			} else if command.name == "get_scrape_path" {
				b.add("\n/get_scrape_path #115 只查看 115 来源", "")
			}
		}
	}
	b.add("\n\n不加目录 ID 或填写 #0：处理全部对应目录。\n全量同步：重新扫描目录中的全部文件。\n增量同步：检查上次同步后的文件变化。\n\n", "")
	b.add("查询状态", models.MessageEntityTypeBold)
	b.add("\n"+commandDisplays[5].example+"\n\n", "")
	b.add("任务结果通知", models.MessageEntityTypeBold)
	b.add("\n机器人先回复任务是否已加入队列。接收任务结束汇总，请在该通知渠道开启「系统警告」。\n\n", "")
	b.add("刮削来源参数", models.MessageEntityTypeBold)
	b.add("\n", "")
	b.add(sourceExamples(), models.MessageEntityTypeCode)
	return response{value: b.text(), keyboard: homeNavigation()}
}

func (r *Runtime) command(ctx context.Context, cmd string, args []string) ([]response, error) {
	one := func(reply response, err error) ([]response, error) { return []response{reply}, err }
	if cmd == "start" {
		return one(homeReply(), nil)
	}
	if cmd == "help" {
		return one(helpReply(), nil)
	}
	if r.operations == nil {
		return one(response{value: heading("任务服务尚未就绪", "请稍后重试。"), keyboard: homeNavigation()}, nil)
	}
	if cmd == "status" {
		_, syncCount, err := r.operations.List(ctx, synccron.SyncTaskTypeStrm, 0, 1, "")
		var scrapeCount int64
		if err == nil {
			_, scrapeCount, err = r.operations.List(ctx, synccron.SyncTaskTypeScrape, 0, 1, "")
		}
		if err != nil {
			return one(response{value: heading("状态查询失败", "\n暂时无法读取目录状态，请稍后重试。"), keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("重新查询状态", "status"), button("返回菜单", "start")}}}}, err)
		}
		return one(response{value: heading("📊 系统状态", fmt.Sprintf("\n控制与目录查询：可用\n同步目录：%d 个\n刮削目录：%d 个\n查询时间：%s", syncCount, scrapeCount, time.Now().Format("2006-01-02 15:04:05"))), keyboard: homeNavigation()}, nil)
	}

	switch cmd {
	case "strm_sync", "strm_inc", "scrape":
		kind, list, scope := synccron.SyncTaskTypeStrm, "get_strm_path", "同步目录"
		if cmd == "scrape" {
			kind, list, scope = synccron.SyncTaskTypeScrape, "get_scrape_path", "刮削目录"
		}
		var display commandDisplay
		for _, item := range commandDisplays {
			if item.name == cmd {
				display = item
				break
			}
		}
		ids, err := parseIDs(args, 1)
		if err != nil {
			return one(response{value: heading("参数格式不正确", "\n单个目录："+display.example+"\n全部目录：/"+cmd+"\n\n目录 ID 前需要加 #，且只能填写一个非负整数。"), keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("查看"+scope, list), button("查看操作帮助", "help")}}}}, nil)
		}
		var id uint
		if len(ids) > 0 {
			id = ids[0]
		}
		if id == 0 {
			scope = "全部" + scope
		} else {
			scope = fmt.Sprintf("%s #%d", scope, id)
		}
		receipt, err := r.operations.Submit(ctx, kind, id, cmd == "strm_sync")
		reply := receiptReply(display.title, scope, receipt, err)
		if err == nil && len(receipt.Accepted) == 0 {
			reply.keyboard = &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("查看"+displayScope(kind), list), button("返回菜单", "start")}}}
		}
		return one(reply, err)
	case "get_strm_path", "get_scrape_path":
		kind := synccron.SyncTaskTypeStrm
		page, size, source := 1, 20, ""
		if cmd == "get_strm_path" {
			ids, err := parseIDs(args, 2)
			if err != nil {
				return one(response{value: heading("参数格式不正确", "\n示例：/get_strm_path #2 #20\n表示第 2 页，每页 20 个目录。\n页码和数量须为非负整数，省略或填 #0 时使用默认值。"), keyboard: homeNavigation()}, nil)
			}
			if len(ids) > 0 && ids[0] > 0 {
				page = int(ids[0])
			}
			if len(ids) > 1 && ids[1] > 0 {
				size = int(ids[1])
			}
		} else {
			kind = synccron.SyncTaskTypeScrape
			if len(args) > 0 {
				source = strings.TrimPrefix(args[0], "#")
			}
			if len(args) > 1 || (len(args) == 1 && (!strings.HasPrefix(args[0], "#") || sourceName(source) == "")) {
				return one(response{value: heading("来源类型不正确", "\n可用参数：\n"+sourceExamples()+"\n\n示例：/get_scrape_path #115"), keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("查看全部目录", cmd), button("查看操作帮助", "help")}}}}, nil)
			}
		}
		if page > int(^uint(0)>>1)/size {
			return one(response{value: heading("页码或每页数量过大", "请缩小页码或数量后重试。"), keyboard: homeNavigation()}, nil)
		}
		refresh := fmt.Sprintf("%s #%d #%d", cmd, page, size)
		if kind == synccron.SyncTaskTypeScrape {
			refresh = cmd
			if source != "" {
				refresh += " #" + source
			}
		}
		offset, remaining := (page-1)*size, size
		var replies []response
		var total int64
		for {
			var paths []taskcontrol.Path
			err := ctx.Err()
			if err == nil {
				limit := min(100, remaining)
				if kind == synccron.SyncTaskTypeScrape {
					limit = 100
				}
				paths, total, err = r.operations.List(ctx, kind, offset, limit, source)
				if err == nil {
					err = ctx.Err()
				}
			}
			if err != nil {
				body := "\n暂时无法读取" + displayScope(kind) + "，请稍后重试。"
				if len(replies) > 0 {
					body += "\n以上仅为已读取的部分目录。"
				}
				replies = append(replies, response{value: heading("目录查询失败", body), keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("重新查看目录", refresh), button("返回菜单", "start")}}}})
				return replies, err
			}
			replies = append(replies, pathReplies(paths, total, page, kind)...)
			offset += len(paths)
			remaining -= len(paths)
			if len(paths) == 0 || int64(offset) >= total || (kind == synccron.SyncTaskTypeStrm && remaining == 0) {
				break
			}
		}
		var rows [][]models.InlineKeyboardButton
		if kind == synccron.SyncTaskTypeStrm {
			var paging []models.InlineKeyboardButton
			if page > 1 && total > 0 {
				paging = append(paging, button("上一页", fmt.Sprintf("%s #%d #%d", cmd, page-1, size)))
			}
			if int64(offset) < total && page < int(^uint(0)>>1)/size {
				paging = append(paging, button("下一页", fmt.Sprintf("%s #%d #%d", cmd, page+1, size)))
			}
			if len(paging) > 0 {
				rows = append(rows, paging)
			}
		}
		rows = append(rows, []models.InlineKeyboardButton{button("刷新列表", refresh), button("返回菜单", "start")})
		if len(replies) == 0 {
			body := fmt.Sprintf("第 %d 页 · 共 %d 个目录\n\n当前页没有目录，请返回上一页。", page, total)
			if total == 0 {
				body = "共 0 个目录\n\n尚未配置" + displayScope(kind) + "。\n请先在网页中添加目录。"
				if source != "" {
					body = "共 0 个目录\n\n当前来源没有刮削目录，可查看全部目录。"
					rows = append([][]models.InlineKeyboardButton{{button("查看全部目录", cmd)}}, rows...)
				}
			} else if kind == synccron.SyncTaskTypeStrm {
				rows[0] = append(rows[0], button("返回首页", fmt.Sprintf("%s #1 #%d", cmd, size)))
			}
			replies = append(replies, response{value: heading("📋 "+displayScope(kind), body)})
		}
		last := &replies[len(replies)-1]
		keyboard, _ := last.keyboard.(*models.InlineKeyboardMarkup)
		if keyboard == nil {
			keyboard = &models.InlineKeyboardMarkup{}
		}
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, rows...)
		last.keyboard = keyboard
		return replies, nil
	}
	return one(response{value: text{body: "❓ 未知命令，输入 /help 查看帮助"}, keyboard: homeNavigation()}, nil)
}

func displayScope(kind synccron.SyncTaskType) string {
	if kind == synccron.SyncTaskTypeScrape {
		return "刮削目录"
	}
	return "同步目录"
}

func setMenu(ctx context.Context, api *bot.Bot) error {
	commands := make([]models.BotCommand, 0, len(commandDisplays)+1)
	for _, command := range commandDisplays {
		commands = append(commands, models.BotCommand{Command: command.name, Description: command.home})
	}
	commands = append(commands, models.BotCommand{Command: "help", Description: "查看操作帮助"})
	_, err := api.SetMyCommands(ctx, &bot.SetMyCommandsParams{Scope: &models.BotCommandScopeAllPrivateChats{}, Commands: commands})
	return err
}
