package telegram

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"qmediasync/internal/synccron"
	"qmediasync/internal/taskcontrol"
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
	if u.CallbackQuery != nil {
		q := u.CallbackQuery
		payload = q.Data
		callback = q.ID
		if q.Message.Message != nil {
			chat = q.Message.Message.Chat.ID
		} else if q.Message.InaccessibleMessage != nil {
			chat = q.Message.InaccessibleMessage.Chat.ID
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
		replies = append(replies, response{value: text{body: "操作失败，请检查参数或稍后重试"}})
	}
	sender := &client{api: api}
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
func (r *Runtime) command(ctx context.Context, cmd string, args []string) ([]response, error) {
	plain := func(value string) []response { return []response{{value: text{body: value}}} }
	if cmd == "start" || cmd == "help" {
		return []response{{value: text{body: "👋 欢迎使用 QMediaSync Bot\n\n/status 查看运行状态\n/strm_sync 全量 STRM 同步\n/strm_inc 增量 STRM 同步\n/scrape 刮削整理\n/get_strm_path #页码 #每页数量 查看同步目录\n/get_scrape_path #来源类型 查看刮削目录\n\n同步和刮削命令默认处理全部对应目录。例如，/scrape 处理全部刮削目录，/scrape #1 只处理 ID 为 1 的目录。\n\n全量同步：重新扫描目录中的全部文件。\n增量同步：检查上次同步后的文件变化。\n\n机器人会先回复任务加入队列的情况。要接收任务结束后的结果通知，请在该通知渠道开启「系统警告」。", entities: []models.MessageEntity{{Type: models.MessageEntityTypeBold, Offset: 3, Length: units("欢迎使用 QMediaSync Bot")}}}, keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button("🚀 全量同步", "strm_sync"), button("🔄 增量同步", "strm_inc"), button("🎬 刮削任务", "scrape")}, {button("📋 同步路径", "get_strm_path"), button("🧹 刮削路径", "get_scrape_path"), button("📊 系统状态", "status")}}}}}, nil
	}
	if r.operations == nil {
		return plain("任务服务尚未就绪"), nil
	}
	if cmd == "status" {
		_, syncCount, err := r.operations.List(ctx, synccron.SyncTaskTypeStrm, 0, 1, "")
		if err != nil {
			return nil, err
		}
		_, scrapeCount, err := r.operations.List(ctx, synccron.SyncTaskTypeScrape, 0, 1, "")
		if err != nil {
			return nil, err
		}
		return plain(fmt.Sprintf("📊 控制与目录查询可用\n同步目录：%d，刮削目录：%d\n时间：%s", syncCount, scrapeCount, time.Now().Format("2006-01-02 15:04:05"))), nil
	}
	switch cmd {
	case "strm_sync", "strm_inc", "scrape":
		ids, err := parseIDs(args, 1)
		if err != nil {
			return plain("参数格式：/" + cmd + " #目录ID；不加参数受理全部目录"), nil
		}
		var id uint
		if len(ids) > 0 {
			id = ids[0]
		}
		kind := synccron.SyncTaskTypeStrm
		if cmd == "scrape" {
			kind = synccron.SyncTaskTypeScrape
		}
		receipt, err := r.operations.Submit(ctx, kind, id, cmd == "strm_sync")
		var b strings.Builder
		fmt.Fprintf(&b, "已受理 %d 个目录，拒绝 %d 个目录", len(receipt.Accepted), len(receipt.Rejected))
		rejected := make([]uint, 0, len(receipt.Rejected))
		for id := range receipt.Rejected {
			rejected = append(rejected, id)
		}
		sort.Slice(rejected, func(i, j int) bool { return rejected[i] < rejected[j] })
		for _, id := range rejected {
			fmt.Fprintf(&b, "\n#%d：%s", id, receipt.Rejected[id])
		}
		return plain(b.String()), err
	case "get_strm_path", "get_scrape_path":
		kind := synccron.SyncTaskTypeStrm
		page, size, source := 1, 20, ""
		if cmd == "get_strm_path" {
			ids, err := parseIDs(args, 2)
			if err != nil {
				return plain("参数格式：/get_strm_path #页码 #每页数量"), nil
			}
			if len(ids) > 0 && ids[0] > 0 {
				page = int(ids[0])
			}
			if len(ids) > 1 && ids[1] > 0 {
				size = int(ids[1])
			}
		} else {
			kind = synccron.SyncTaskTypeScrape
			size = 50
			if len(args) > 1 {
				return plain("参数格式：/get_scrape_path #来源类型"), nil
			}
			if len(args) > 0 {
				if !strings.HasPrefix(args[0], "#") {
					return plain("来源参数必须以 # 开头"), nil
				}
				source = strings.TrimPrefix(args[0], "#")
				if !slices.Contains([]string{"115", "baidupan", "openlist", "local", "emby_media", "jellyfin_media"}, source) {
					return plain("未知来源类型"), nil
				}
			}
		}
		if page > int(^uint(0)>>1)/size {
			return plain("页码或每页数量过大"), nil
		}
		offset, remaining := (page-1)*size, size
		var replies []response
		for {
			limit := min(100, remaining)
			if kind == synccron.SyncTaskTypeScrape {
				limit = 100
			}
			paths, total, err := r.operations.List(ctx, kind, offset, limit, source)
			if err != nil {
				return replies, err
			}
			replies = append(replies, pathReplies(paths, total, page, kind)...)
			offset += len(paths)
			remaining -= len(paths)
			if len(paths) == 0 || int64(offset) >= total || (kind == synccron.SyncTaskTypeStrm && remaining == 0) {
				break
			}
		}

		return replies, nil
	}
	return plain("❓ 未知命令，输入 /help 查看帮助"), nil
}

func setMenu(ctx context.Context, api *bot.Bot) error {
	_, err := api.SetMyCommands(ctx, &bot.SetMyCommandsParams{Scope: &models.BotCommandScopeAllPrivateChats{}, Commands: []models.BotCommand{{Command: "strm_sync", Description: "🚀 执行 STRM 全量同步"}, {Command: "strm_inc", Description: "🔄 执行 STRM 增量同步"}, {Command: "scrape", Description: "🎬 执行刮削任务"}, {Command: "get_strm_path", Description: "📋 查看 STRM 同步路径"}, {Command: "get_scrape_path", Description: "🧹 查看刮削路径"}, {Command: "help", Description: "📋 显示功能操作指南"}, {Command: "status", Description: "📊 查看系统运行状态"}}})
	return err
}

func pathReplies(paths []taskcontrol.Path, total int64, page int, kind synccron.SyncTaskType) []response {
	header := fmt.Sprintf("📋 %s目录列表\n第 %d 页，共 %d 条记录\n", kind.DisplayName(), page, total)
	var replies []response
	body := header
	var rows [][]models.InlineKeyboardButton
	flush := func() {
		replies = append(replies, response{value: text{body: body}, keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: rows}})
		body = header
		rows = nil
	}
	for _, path := range paths {
		status := "⏸️ 空闲"
		if path.Status == synccron.TaskStatusRunning {
			status = "🔄 运行中"
		} else if path.Status == synccron.TaskStatusWaiting {
			status = "⏳ 等待中"
		}
		entry := fmt.Sprintf("\nID：#%d\n原始路径：%s\n目标路径：%s\n状态：%s\n来源：%s\n最后更新：%s\n", path.ID, path.Source, path.Target, status, path.SourceType, time.Unix(path.UpdatedAt, 0).Format("2006-01-02 15:04"))
		if path.MediaType != "" {
			entry += "媒体类型：" + path.MediaType + "\n"
		}
		if len(rows) > 0 && (units(body)+units(entry) > 3500 || len(rows) >= 20) {
			flush()
		}
		body += entry
		if kind == synccron.SyncTaskTypeStrm {
			rows = append(rows, []models.InlineKeyboardButton{button(fmt.Sprintf("#%d（增量同步）", path.ID), fmt.Sprintf("strm_inc #%d", path.ID)), button(fmt.Sprintf("#%d（全量同步）", path.ID), fmt.Sprintf("strm_sync #%d", path.ID))})
		} else {
			rows = append(rows, []models.InlineKeyboardButton{button(fmt.Sprintf("#%d（执行刮削）", path.ID), fmt.Sprintf("scrape #%d", path.ID))})
		}
	}
	if len(rows) > 0 || len(replies) == 0 {
		flush()
	}
	return replies
}
