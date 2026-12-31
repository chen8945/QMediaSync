package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
)

type client struct {
	api             *bot.Bot
	http            *http.Client
	endpoint, token string
}

func newClient(token, proxy, endpoint string, options ...bot.Option) (*client, error) {
	if token == "" {
		return nil, fmt.Errorf("Telegram Bot Token 为空")
	}
	transport, err := helpers.GetProxyTransport(proxy)
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		transport.Proxy = nil
	}
	transport.ResponseHeaderTimeout = 0
	httpClient := &http.Client{Transport: transport, Timeout: 120 * time.Second}
	if endpoint == "" {
		endpoint = "https://api.telegram.org"
	}
	opts := []bot.Option{bot.WithSkipGetMe(), bot.WithHTTPClient(61*time.Second, httpClient), bot.WithServerURL(endpoint)}
	opts = append(opts, options...)
	api, err := bot.New(token, opts...)
	if err != nil {
		httpClient.CloseIdleConnections()
		return nil, err
	}
	return &client{api: api, http: httpClient, endpoint: endpoint, token: token}, nil
}

func logError(err error, token string) {
	if err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("Telegram 操作失败：%s", helpers.SafeLogError(err, token))
	}
}

func retry(ctx context.Context, send func() error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := send()
		limited, ok := errors.AsType[*bot.TooManyRequestsError](err)
		if !ok {
			return err
		}
		delay := time.Duration(max(1, limited.RetryAfter)) * time.Second
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

type text struct {
	body     string
	entities []models.MessageEntity
}

func units(s string) int { return len(utf16.Encode([]rune(s))) }
func splitText(ctx context.Context, value text, limit int) ([]text, error) {
	var result []text
	start, offset := 0, 0
	for start < len(value.body) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end, count := start, 0
		lineEnd, lineCount, paragraphEnd, paragraphCount := 0, 0, 0, 0
		invalid := false
		for end < len(value.body) {
			r, width := utf8.DecodeRuneInString(value.body[end:])
			length := 1
			if r > 0xffff {
				length = 2
			}
			if count+length > limit {
				break
			}
			invalid = invalid || (r == utf8.RuneError && width == 1)
			count += length
			end += width
			if r == '\n' {
				lineEnd, lineCount = end, count
				if end >= 2 && value.body[end-2] == '\n' {
					paragraphEnd, paragraphCount = end, count
				}
			}
		}
		// 短标题不能独占一段；只有后半段的边界才替代长度切分。
		if end < len(value.body) {
			if paragraphCount >= limit/2 {
				end, count = paragraphEnd, paragraphCount
			} else if lineCount >= limit/2 {
				end, count = lineEnd, lineCount
			}
		}
		part := text{body: value.body[start:end]}
		if invalid {
			part.body = string([]rune(part.body))
		}

		for _, entity := range value.entities {
			a, b := max(entity.Offset, offset), min(entity.Offset+entity.Length, offset+count)
			if a < b {
				entity.Offset = a - offset
				entity.Length = b - a
				part.entities = append(part.entities, entity)
			}
		}
		if strings.TrimSpace(part.body) != "" {
			result = append(result, part)
		}
		start = end
		offset += count
	}
	return result, nil
}

func splitResponses(ctx context.Context, replies []response) ([]response, error) {
	var result []response
	for _, reply := range replies {
		parts, err := splitText(ctx, reply.value, 4096)
		if err != nil {
			return nil, err
		}
		for i, part := range parts {
			piece := response{value: part}
			if i == len(parts)-1 {
				piece.keyboard = reply.keyboard
			}
			result = append(result, piece)
		}
	}
	return result, nil
}

func (c *client) sendMessage(ctx context.Context, chat any, reply response) (int, error) {
	var sent *models.Message
	err := retry(ctx, func() error {
		var err error
		sent, err = c.api.SendMessage(ctx, &bot.SendMessageParams{ChatID: chat, Text: reply.value.body, Entities: reply.value.entities, ReplyMarkup: reply.keyboard})
		return err
	})
	if err != nil {
		return 0, err
	}
	return sent.ID, nil
}

func (c *client) sendText(ctx context.Context, chat any, value text, keyboard models.ReplyMarkup) error {
	parts, err := splitResponses(ctx, []response{{value: value, keyboard: keyboard}})
	if err != nil {
		return err
	}
	for _, part := range parts {
		if _, err := c.sendMessage(ctx, chat, part); err != nil {
			return err
		}
	}
	return nil
}

type sendError struct {
	cause   error
	message string
}

func (e *sendError) Error() string { return e.message }
func (e *sendError) Unwrap() error { return e.cause }
func (c *client) send(ctx context.Context, chat string, n *notification.Notification) (result error) {
	defer func() {
		if result != nil {
			result = &sendError{cause: result, message: helpers.SafeLogError(result, c.token)}
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	value := render(n)
	if n.Image != "" {
		caption := value
		if units(value.body) > 1024 {
			caption = text{}
		}
		err := retry(ctx, func() error {
			if strings.HasPrefix(n.Image, "https://") || strings.HasPrefix(n.Image, "http://") {
				_, err := c.api.SendPhoto(ctx, &bot.SendPhotoParams{ChatID: chat, Photo: &models.InputFileString{Data: n.Image}, Caption: caption.body, CaptionEntities: caption.entities})
				return err
			}
			return c.upload(ctx, chat, n.Image, caption)
		})
		if err == nil && caption.body != "" {
			return nil
		}
		if err != nil {
			_, local := errors.AsType[*photoSourceError](err)
			if ctx.Err() != nil || (!errors.Is(err, bot.ErrorBadRequest) && !local) {
				return err
			}
		}
	}
	return c.sendText(ctx, chat, value, nil)
}

// photoSourceError 只标记请求发出前的文件错误，传输途中读错仍属投递结果未知。
type photoSourceError struct{ cause error }

func (e *photoSourceError) Error() string { return e.cause.Error() }
func (e *photoSourceError) Unwrap() error { return e.cause }

// upload 将本地图片直接流式写入 sendPhoto 请求。
func (c *client) upload(ctx context.Context, chat, path string, caption text) error {
	info, err := os.Stat(path)
	if err != nil {
		return &photoSourceError{cause: err}
	}
	if !info.Mode().IsRegular() {
		return &photoSourceError{cause: &os.PathError{Op: "upload", Path: path, Err: fmt.Errorf("图片必须是普通文件")}}
	}
	file, err := os.Open(path)
	if err != nil {
		return &photoSourceError{cause: err}
	}
	defer file.Close()

	var envelope bytes.Buffer
	form := multipart.NewWriter(&envelope)
	if err := form.WriteField("chat_id", chat); err != nil {
		return err
	}
	if caption.body != "" {
		if err := form.WriteField("caption", caption.body); err != nil {
			return err
		}
	}
	if len(caption.entities) > 0 {
		data, _ := json.Marshal(caption.entities)
		if err := form.WriteField("caption_entities", string(data)); err != nil {
			return err
		}
	}
	if _, err := form.CreateFormFile("photo", filepath.Base(path)); err != nil {
		return err
	}
	photoOffset := envelope.Len()
	if err := form.Close(); err != nil {
		return err
	}
	data := envelope.Bytes()
	body := struct {
		io.Reader
		io.Closer
	}{
		Reader: io.MultiReader(bytes.NewReader(data[:photoOffset]), file, bytes.NewReader(data[photoOffset:])),
		Closer: file,
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/bot"+c.token+"/sendPhoto", body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	stop := context.AfterFunc(ctx, func() { _ = file.Close() })
	defer stop()
	response, err := c.http.Do(request)
	if err != nil {
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		return err
	}
	return decodeResponse(response, nil)
}

// SDK 会在调用处理器前推进确认，这里的 offset 由共享会话决定。
func (c *client) getUpdates(ctx context.Context, offset int64) ([]json.RawMessage, error) {
	form := url.Values{"offset": {strconv.FormatInt(offset, 10)}, "timeout": {"60"}, "limit": {"100"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/bot"+c.token+"/getUpdates", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	var updates []json.RawMessage
	err = decodeResponse(response, &updates)
	return updates, err
}

const maxTelegramResponseBytes = 8 << 20

func decodeResponse(response *http.Response, destination any) error {
	defer response.Body.Close()
	var result struct {
		OK          bool            `json:"ok"`
		Code        int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxTelegramResponseBytes+1))
	if err != nil {
		return fmt.Errorf("读取 Telegram 响应失败：%w", err)
	}
	if len(body) > maxTelegramResponseBytes {
		return fmt.Errorf("读取 Telegram 响应失败：响应体超过 %s 上限", helpers.FormatBytes(maxTelegramResponseBytes))
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("读取 Telegram 响应失败：%w", err)
	}
	if result.OK {
		if destination != nil {
			return json.Unmarshal(result.Result, destination)
		}
		return nil
	}
	if result.Code == 429 {
		return &bot.TooManyRequestsError{Message: result.Description, RetryAfter: result.Parameters.RetryAfter}
	}
	switch result.Code {
	case 400:
		return fmt.Errorf("%w: %s", bot.ErrorBadRequest, result.Description)
	case 401:
		return fmt.Errorf("%w: %s", bot.ErrorUnauthorized, result.Description)
	case 403:
		return fmt.Errorf("%w: %s", bot.ErrorForbidden, result.Description)
	case 409:
		return fmt.Errorf("%w: %s", bot.ErrorConflict, result.Description)
	}
	return fmt.Errorf("Telegram 请求失败 (%d)：%s", result.Code, result.Description)
}

// TestNotification 只发送测试消息，不登记控制权限和接收器。
func TestNotification(ctx context.Context, config *notification.TelegramChannelConfig, proxy string, n *notification.Notification) error {
	c, err := newClient(config.BotToken, proxy, "")
	if err != nil {
		return err
	}
	defer c.http.CloseIdleConnections()
	return c.send(ctx, config.ChatID, n)
}
