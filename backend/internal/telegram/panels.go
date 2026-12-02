package telegram

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

type panel struct {
	chatID     int64
	messageIDs []int
	retiredIDs []int
}

func isNavigation(command string) bool {
	switch command {
	case "start", "help", "status", "get_strm_path", "get_scrape_path":
		return true
	}
	return false
}

func panelKeyboard(markup models.ReplyMarkup) models.ReplyMarkup {
	if markup == nil {
		// 编辑省略 reply_markup 会保留旧按钮，分段移动后需明确清空。
		return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{}}
	}
	keyboard, ok := markup.(*models.InlineKeyboardMarkup)
	if !ok {
		return markup
	}
	updated := &models.InlineKeyboardMarkup{}
	for _, row := range keyboard.InlineKeyboard {
		buttons := slices.Clone(row)
		for i := range buttons {
			command := strings.Fields(buttons[i].CallbackData)
			if len(command) > 0 && isNavigation(command[0]) {
				buttons[i].CallbackData = "nav " + buttons[i].CallbackData
			}
		}
		updated.InlineKeyboard = append(updated.InlineKeyboard, buttons)
	}
	return updated
}

func (s *session) updatePanel(ctx context.Context, c *client, chat int64, messageID int, replies []response) error {
	parts, err := splitResponses(ctx, replies)
	if err != nil {
		return err
	}
	for i := range parts {
		parts[i].keyboard = panelKeyboard(parts[i].keyboard)
	}
	current := &panel{chatID: chat}
	if messageID > 0 {
		current.messageIDs = []int{messageID}
		for i, saved := range s.panels {
			if saved.chatID == chat && (slices.Contains(saved.messageIDs, messageID) || slices.Contains(saved.retiredIDs, messageID)) {
				current = saved
				s.panels = slices.Delete(s.panels, i, i+1)
				break
			}
		}
	}
	s.panels = append(s.panels, current)
	// shortcut: 仅保留最近 32 组；重启或淘汰后仅更新被点击分段，需要跨重启清理时再持久化。
	if len(s.panels) > 32 {
		s.panels = slices.Delete(s.panels, 0, 1)
	}
	previous := slices.Clone(current.messageIDs)
	for i, part := range parts {
		if i >= len(previous) {
			if err := current.append(ctx, c, part); err != nil {
				return err
			}
			continue
		}
		err := retry(ctx, func() error {
			_, err := c.api.EditMessageText(ctx, &bot.EditMessageTextParams{ChatID: chat, MessageID: previous[i], Text: part.value.body, Entities: part.value.entities, ReplyMarkup: part.keyboard})
			return err
		})
		if err == nil || (errors.Is(err, bot.ErrorBadRequest) && strings.Contains(err.Error(), "message is not modified")) {
			continue
		}
		if !errors.Is(err, bot.ErrorBadRequest) || (!strings.Contains(err.Error(), "message to edit not found") && !strings.Contains(err.Error(), "message can't be edited")) {
			return err
		}
		current.retire(previous[i])
		// 确定不能编辑才重建整组，避免补发中间分段后正文顺序颠倒。
		for _, replacement := range parts {
			if err := current.append(ctx, c, replacement); err != nil {
				return err
			}
		}
		return current.remove(ctx, c, previous)
	}
	if len(previous) > len(parts) {
		return current.remove(ctx, c, previous[len(parts):])
	}
	return nil
}

func (p *panel) append(ctx context.Context, c *client, part response) error {
	id, err := c.sendMessage(ctx, p.chatID, part)
	if err == nil {
		p.messageIDs = append(p.messageIDs, id)
	}
	return err
}

func (p *panel) remove(ctx context.Context, c *client, ids []int) error {
	for _, id := range ids {
		err := retry(ctx, func() error {
			_, err := c.api.DeleteMessage(ctx, &bot.DeleteMessageParams{ChatID: p.chatID, MessageID: id})
			return err
		})
		if err != nil && (!errors.Is(err, bot.ErrorBadRequest) || !strings.Contains(err.Error(), "message to delete not found")) {
			return err
		}
		p.retire(id)
	}
	return nil
}

func (p *panel) retire(id int) {
	p.messageIDs = slices.DeleteFunc(p.messageIDs, func(saved int) bool { return saved == id })
	// 已移除分段仍可能携带排队中的点击，保留最近 32 个 ID 供回调定位。
	if !slices.Contains(p.retiredIDs, id) {
		p.retiredIDs = append(p.retiredIDs, id)
		if len(p.retiredIDs) > 32 {
			p.retiredIDs = slices.Delete(p.retiredIDs, 0, len(p.retiredIDs)-32)
		}
	}
}
