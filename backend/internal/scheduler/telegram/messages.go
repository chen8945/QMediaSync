package telegram

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"

	"qmediasync/internal/notification"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/taskcontrol"
)

type messageBuilder struct {
	strings.Builder
	entities []models.MessageEntity
	length   int
}

func (b *messageBuilder) add(value string, kind models.MessageEntityType) {
	length := units(value)
	if kind != "" && length > 0 {
		b.entities = append(b.entities, models.MessageEntity{Type: kind, Offset: b.length, Length: length})
	}
	b.WriteString(value)
	b.length += length
}

func (b *messageBuilder) text() text { return text{body: b.String(), entities: b.entities} }

func heading(title, body string) text {
	var b messageBuilder
	b.add(title, models.MessageEntityTypeBold)
	b.add("\n"+body, "")
	return b.text()
}

func mediaTypeName(value string) string {
	switch value {
	case "movie":
		return "电影"
	case "tvshow":
		return "电视剧"
	case "other":
		return "其他"
	default:
		return value
	}
}

var sourceTypes = []struct{ value, name string }{
	{"115", "115"}, {"baidupan", "百度网盘"}, {"openlist", "OpenList"}, {"local", "本地"}, {"emby_media", "Emby 媒体库"}, {"jellyfin_media", "Jellyfin 媒体库"},
}

func sourceName(value string) string {
	for _, source := range sourceTypes {
		if source.value == value {
			return source.name
		}
	}
	return ""
}

func sourceExamples() string {
	var b strings.Builder
	for i, source := range sourceTypes {
		if i == 4 {
			b.WriteByte('\n')
		} else if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString("#" + source.value)
	}
	return b.String()
}

func render(n *notification.Notification) text {
	var b messageBuilder
	switch {
	case n.Type == notification.ScrapeFinished && n.ScrapeResult != nil:
		result := n.ScrapeResult
		name := result.Name
		if result.Year > 0 {
			name = fmt.Sprintf("%s（%d）", name, result.Year)
		}
		b.add("✅ 刮削整理完成", models.MessageEntityTypeBold)
		b.add("\n", "")
		b.add(name, models.MessageEntityTypeBold)
		b.add("\n\n📊 类型："+mediaTypeName(result.MediaType), "")
		if result.Episodes != "" {
			b.add("\n📺 季集："+result.Episodes, "")
		}
		b.add(fmt.Sprintf("\n🏷️ 类别：%s\n🖥️ 分辨率：%s\n⏰ 时间：%s", result.Category, result.Resolution, n.Timestamp.Format("2006-01-02 15:04:05")), "")
	case n.Type == notification.SystemAlert && n.BatchResult != nil:
		r := n.BatchResult
		b.add("🏁 任务批次已结束", models.MessageEntityTypeBold)
		b.add(fmt.Sprintf("\n任务类型：%s\n\n成功：%d\n失败：%d\n部分完成：%d\n扫描不完整：%d\n取消：%d\n本次未加入：%d", r.TaskName, r.Succeeded, r.Failed, r.Partial, r.Incomplete, r.Cancelled, r.Rejected), "")
	default:
		b.add(n.Title, models.MessageEntityTypeBold)
		b.add("\n"+n.Content+"\n", "")
	}
	keys := make([]string, 0, len(n.Metadata))
	for key := range n.Metadata {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > 0 && !strings.HasSuffix(b.String(), "\n") {
		b.add("\n", "")
	}
	for _, key := range keys {
		b.add(key+":", models.MessageEntityTypeBold)
		b.add(fmt.Sprintf(" %v\n", n.Metadata[key]), "")
	}
	return b.text()
}

func receiptReply(operation, scope string, receipt taskcontrol.Receipt, err error) response {
	var body strings.Builder
	fmt.Fprintf(&body, "范围：%s\n\n", scope)
	if err != nil {
		body.WriteString("已确认结果：\n")
	}
	fmt.Fprintf(&body, "已加入队列：%d 个目录\n本次未加入：%d 个目录", len(receipt.Accepted), len(receipt.Rejected))
	rejected := make([]uint, 0, len(receipt.Rejected))
	for id := range receipt.Rejected {
		rejected = append(rejected, id)
	}
	sort.Slice(rejected, func(i, j int) bool { return rejected[i] < rejected[j] })
	for i, id := range rejected {
		if i == 0 {
			body.WriteByte('\n')
		}
		fmt.Fprintf(&body, "\n#%d：%s", id, receipt.Rejected[id])
	}
	if err != nil {
		body.WriteString("\n\n任务提交中断，以上仅为已确认结果；其余目录的加入情况尚未确认。请先查看目录状态，避免重复提交。")
	}
	return response{value: heading("📥 "+operation, body.String()), keyboard: homeNavigation()}
}

func pathReplies(paths []taskcontrol.Path, total int64, page int, kind synccron.SyncTaskType) []response {
	name := displayScope(kind)
	header := heading("📋 "+name, fmt.Sprintf("第 %d 页 · 共 %d 个目录\n", page, total))
	var replies []response
	var b messageBuilder
	var rows [][]models.InlineKeyboardButton
	reset := func() {
		b = messageBuilder{}
		b.add(header.body, "")
		b.entities = append(b.entities, header.entities...)
		rows = nil
	}
	flush := func() {
		replies = append(replies, response{value: b.text(), keyboard: &models.InlineKeyboardMarkup{InlineKeyboard: rows}})
		reset()
	}
	reset()
	for _, path := range paths {
		status := "⏸️ 空闲"
		if path.Status == synccron.TaskStatusRunning {
			status = "🔄 运行中"
		} else if path.Status == synccron.TaskStatusWaiting {
			status = "⏳ 等待中"
		}
		source := path.SourceType
		if name := sourceName(source); name != "" {
			source = name
		}
		updated := "暂无记录"
		if path.UpdatedAt > 0 {
			updated = time.UnixMilli(path.UpdatedAt).Format("2006-01-02 15:04")
		}
		var entry messageBuilder
		entry.add("\n", "")
		entry.add(fmt.Sprintf("目录 #%d", path.ID), models.MessageEntityTypeBold)
		entry.add(fmt.Sprintf("\n来源：%s\n状态：%s\n原始路径：", source, status), "")
		entry.add(path.Source, models.MessageEntityTypeCode)
		entry.add("\n目标路径：", "")
		entry.add(path.Target, models.MessageEntityTypeCode)
		entry.add("\n配置更新："+updated+"\n", "")
		if path.MediaType != "" {
			entry.add("媒体类型："+mediaTypeName(path.MediaType)+"\n", "")
		}
		if len(rows) > 0 && (b.length+entry.length > 3500 || len(rows) >= 20) {
			flush()
		}
		for _, entity := range entry.entities {
			entity.Offset += b.length
			b.entities = append(b.entities, entity)
		}
		b.add(entry.String(), "")
		if kind == synccron.SyncTaskTypeStrm {
			rows = append(rows, []models.InlineKeyboardButton{button(fmt.Sprintf("全量同步 #%d", path.ID), fmt.Sprintf("strm_sync #%d", path.ID)), button(fmt.Sprintf("增量同步 #%d", path.ID), fmt.Sprintf("strm_inc #%d", path.ID))})
		} else {
			rows = append(rows, []models.InlineKeyboardButton{button(fmt.Sprintf("执行刮削 #%d", path.ID), fmt.Sprintf("scrape #%d", path.ID))})
		}
	}
	if len(rows) > 0 {
		flush()
	}
	return replies
}
