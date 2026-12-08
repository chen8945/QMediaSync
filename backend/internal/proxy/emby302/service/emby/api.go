package emby

import (
	"context"
	"errors"
	"io"
	"net/http"

	"qmediasync/internal/proxy/emby302/model"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/jsons"

	"github.com/gin-gonic/gin"
)

// proxyAndSetRespHeader 代理 Emby 接口
// 返回响应内容, 并将响应头写入 c
//
// 如果请求是失败的响应, 会直接返回客户端, 并在第二个参数中返回 false
func (upstream *Session) proxyAndSetRespHeader(c *gin.Context) (model.HttpRes[*jsons.Item], bool) {
	header := https.SanitizeOutboundHeader(c.Request.Header)
	header.Del("Accept-Encoding")
	res, respHeader := upstream.RawFetch(c.Request.Context(), c.Request.URL.String(), c.Request.Method, header, c.Request.Body)
	if res.Code != http.StatusOK {
		upstream.checkErr(c, errors.New(res.Msg))
		return res, false
	}
	https.CloneHeader(c.Writer, respHeader)
	return res, true
}

// Fetch 请求 Emby API 接口, 使用 map 请求体
func (upstream *Session) Fetch(ctx context.Context, uri, method string, header http.Header, body map[string]any) (model.HttpRes[*jsons.Item], http.Header) {
	return upstream.RawFetch(ctx, uri, method, header, https.MapBody(body))
}

// RawFetch 请求 Emby API 接口, 使用流式请求体
func (upstream *Session) RawFetch(ctx context.Context, uri, method string, header http.Header, body io.ReadCloser) (model.HttpRes[*jsons.Item], http.Header) {
	u := upstream.Origin + uri

	// 构造请求头并发出请求
	header = https.SanitizeOutboundHeader(header)
	if header.Get("Content-Type") == "" {
		header.Set("Content-Type", "application/json;charset=utf-8")
	}

	resp, err := https.Request(method, u).Client(upstream.Client).Context(ctx).Header(header).Body(body).Do()
	if err != nil {
		return model.HttpRes[*jsons.Item]{Code: http.StatusBadRequest, Msg: "请求发送失败: " + err.Error()}, nil
	}
	defer resp.Body.Close()

	// 读取响应
	result, err := jsons.Read(resp.Body)
	if err != nil {
		return model.HttpRes[*jsons.Item]{Code: http.StatusBadRequest, Msg: "解析响应失败: " + err.Error()}, nil
	}
	return model.HttpRes[*jsons.Item]{Code: http.StatusOK, Data: result}, resp.Header
}
