package m3u8

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/helpers"
	"qmediasync/internal/proxy/emby302/service/openlist"
	"qmediasync/internal/proxy/emby302/util/bytess"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/logs"
	"qmediasync/internal/proxy/emby302/util/strs"
)

func sanitizeURLForLog(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		if before, _, found := strings.Cut(trimmed, "?"); found {
			trimmed = before
		}
		if before, _, found := strings.Cut(trimmed, "#"); found {
			trimmed = before
		}
		return helpers.SafeLogText(trimmed)
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return helpers.RedactSensitiveLog(parsed.String())
}

// baseCheck 对代理请求参数作基本校验
func baseCheck(c *gin.Context) (ProxyParams, error) {
	if c.Request.Method != http.MethodGet {
		return ProxyParams{}, errors.New("仅支持 GET")
	}

	var params ProxyParams
	if err := c.ShouldBindQuery(&params); err != nil {
		return ProxyParams{}, err
	}

	params.OpenlistPath = openlist.PathDecode(params.OpenlistPath)

	if params.OpenlistPath == "" || params.TemplateId == "" || params.ApiKey == "" {
		return ProxyParams{}, errors.New("参数不足")
	}

	return params, nil
}

// ProxyPlaylist 代理 M3U8 转码地址
func (s *Store) ProxyPlaylist(c *gin.Context) {
	params, err := baseCheck(c)
	if err != nil {
		logs.Error("代理 M3U8 失败: %v", err.Error())
		c.String(http.StatusBadRequest, "代理 M3U8 失败, 请检查日志")
		return
	}

	okContent := func(content string) {
		c.Header("Content-Type", "application/vnd.apple.mpegurl")
		c.String(http.StatusOK, content)
	}

	routePrefix := https.ClientRequestHost(c.Request) + "/videos"
	m3uContent, ok := s.GetPlaylist(c.Request.Context(), params.OpenlistPath, params.TemplateId, true, true, routePrefix, params.ApiKey)
	if ok {
		okContent(m3uContent)
		return
	}

	c.String(http.StatusBadRequest, "获取不到播放列表, 请检查日志")
}

// ProxyTsLink 代理 TS 直链地址
func (s *Store) ProxyTsLink(c *gin.Context) {
	params, err := baseCheck(c)
	if err != nil {
		logs.Error("代理 TS 失败: %v", err)
		c.String(http.StatusBadRequest, "代理 TS 失败, 请检查日志")
		return
	}

	idx, err := strconv.Atoi(params.IdxStr)
	if err != nil || idx < 0 {
		c.String(http.StatusBadRequest, "无效 idx")
		return
	}

	okRedirect := func(link string) {
		logs.Success("重定向 TS: %s", sanitizeURLForLog(link))
		c.Redirect(http.StatusTemporaryRedirect, link)
	}

	tsLink, ok := s.GetTsLink(c.Request.Context(), params.OpenlistPath, params.TemplateId, idx)
	if ok {
		okRedirect(tsLink)
		return
	}

	c.String(http.StatusBadRequest, "获取不到 TS, 请检查日志")
}

// ProxySubtitle 代理字幕请求
func (s *Store) ProxySubtitle(c *gin.Context) {
	params, err := baseCheck(c)
	if err != nil {
		logs.Error("代理字幕失败: %v", err)
		c.String(http.StatusBadRequest, "代理字幕失败, 请检查日志")
		return
	}

	subName := c.Query("sub_name")
	if strs.AnyEmpty(subName) {
		c.String(http.StatusBadRequest, "代理字幕失败, 缺少 sub_name 参数")
		return
	}

	proxySubtitle := func(link string) {
		logs.Debug("代理字幕: %s", sanitizeURLForLog(link))
		resp, err := https.Get(link).Client(s.client).Context(c.Request.Context()).Do()
		if err != nil {
			logs.Error("代理字幕失败: %v", helpers.URLRequestErrorForLog(err))
			c.String(http.StatusInternalServerError, "代理字幕失败, 请检查日志")
			return
		}
		defer resp.Body.Close()
		https.CloneHeader(c.Writer, resp.Header)
		c.Status(resp.StatusCode)

		buf := bytess.CommonFixedBuffer()
		defer buf.PutBack()
		if _, err = io.CopyBuffer(c.Writer, resp.Body, buf.Bytes()); err != nil {
			logs.Error("代理字幕失败: %v", helpers.URLRequestErrorForLog(err))
			c.String(http.StatusInternalServerError, "代理字幕失败, 请检查日志")
			return
		}
	}

	subtitleLink, ok := s.GetSubtitleLink(c.Request.Context(), params.OpenlistPath, params.TemplateId, subName)
	if ok {
		proxySubtitle(subtitleLink)
		return
	}

	c.String(http.StatusBadRequest, "获取不到字幕")
}
