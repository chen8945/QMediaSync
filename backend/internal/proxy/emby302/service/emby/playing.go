package emby

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/jsons"
	"qmediasync/internal/proxy/emby302/util/logs"
	"qmediasync/internal/proxy/emby302/util/randoms"
	"qmediasync/internal/proxy/emby302/util/strs"

	"github.com/gin-gonic/gin"
)

// PlayingStoppedHelper 拦截停止播放接口, 然后手动请求一次 Progress 接口记录进度
func (upstream *Session) PlayingStoppedHelper(c *gin.Context) {
	// 取出原始请求体信息
	bodyBytes, newBody, err := https.ExtractReqBody(c.Request.Body)
	if upstream.checkErr(c, err) {
		return
	}
	c.Request.Body = newBody
	bodyJson, err := jsons.New(string(bodyBytes))
	if upstream.checkErr(c, err) {
		return
	}

	// 代理原始 Stopped 接口
	upstream.ProxyOrigin(c)

	// 提取 API key
	kType, kName, apiKey := getApiKey(c)

	// 至少播放 5 分钟才记录进度
	positionTicks, ok := bodyJson.Attr("PositionTicks").Int64()
	var minPos int64 = 5 * 60 * 10_000_000
	if !ok || positionTicks < minPos {
		return
	}

	// 发送辅助请求记录播放进度
	itemId, _ := bodyJson.Attr("ItemId").String()
	if itemIdNum, ok := bodyJson.Attr("ItemId").Int(); ok {
		itemId = strconv.Itoa(itemIdNum)
	}
	if strs.AnyEmpty(itemId) {
		return
	}
	body := jsons.NewEmptyObj()
	body.Put("ItemId", jsons.FromValue(itemId))
	body.Put("PlaySessionId", jsons.FromValue(randoms.RandomHex(32)))
	body.Put("PositionTicks", jsons.FromValue(bodyJson.Attr("PositionTicks").Val()))
	upstream.RunAuxiliary(func(ctx context.Context) { upstream.sendPlayingProgress(ctx, kType, kName, apiKey, body) })
}

// PlayingProgressHelper 拦截 Progress 请求, 如果进度报告为 0 则认为是无效请求
func (upstream *Session) PlayingProgressHelper(c *gin.Context) {
	// 取出原始请求体信息
	bodyBytes, newBody, err := https.ExtractReqBody(c.Request.Body)
	if upstream.checkErr(c, err) {
		return
	}
	c.Request.Body = newBody
	bodyJson, err := jsons.New(string(bodyBytes))
	if upstream.checkErr(c, err) {
		return
	}

	if pt, ok := bodyJson.Attr("PositionTicks").Int64(); ok && pt <= 10_000_000 {
		c.Status(http.StatusNoContent)
		return
	}
	upstream.ProxyOrigin(c)
}

// sendPlayingProgress 发送辅助播放进度请求
func (upstream *Session) sendPlayingProgress(ctx context.Context, kType ApiKeyType, kName, apiKey string, body *jsons.Item) {
	if body == nil {
		return
	}

	inner := func(remote string) error {
		header := make(http.Header)
		header.Set("Content-Type", "application/json")
		if kType == Query {
			remote += fmt.Sprintf("?%s=%s", kName, apiKey)
		} else {
			header.Set(kName, apiKey)
		}
		resp, err := https.Post(remote).Client(upstream.Client).Context(ctx).Header(header).Body(io.NopCloser(bytes.NewBuffer([]byte(body.String())))).Do()
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			return fmt.Errorf("源服务器返回错误状态: %v", resp.Status)
		}
		return nil
	}

	logs.Debug("开始发送辅助 Progress 进度记录, 内容: %v", body)
	if err := inner(upstream.Origin + "/emby/Sessions/Playing/Progress"); err != nil {
		logs.Warn("发送辅助 Progress 进度记录失败: %v", err)
		return
	}
	if err := inner(upstream.Origin + "/emby/Sessions/Playing/Stopped"); err != nil {
		logs.Warn("发送辅助 Progress 进度记录失败: %v", err)
		return
	}
	logs.Debug("辅助 Progress 进度记录发送成功")
}
