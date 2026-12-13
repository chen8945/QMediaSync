package fnosproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/validation"
)

const metadataLimit = 2 << 20

var (
	playbackInfoRoute = regexp.MustCompile(`(?i)^/Items/([^/]+)/PlaybackInfo$`)
	streamRoute       = regexp.MustCompile(`(?i)^/Videos/([^/]+)/(?:stream|original)(?:\.[a-z0-9]+)?$`)
	masterRoute       = regexp.MustCompile(`(?i)^/Videos/([^/]+)/master\.m3u8$`)
	fileRoute         = regexp.MustCompile(`(?i)^/Items/([^/]+)/(?:Download|File)$`)
)

type playbackRoute struct {
	itemID string
	kind   string
}

func parsePlaybackRoute(value string) (playbackRoute, bool) {
	value = upstreamPath(value)
	for _, route := range []struct {
		pattern *regexp.Regexp
		kind    string
	}{{playbackInfoRoute, "info"}, {streamRoute, "stream"}, {masterRoute, "stream"}, {fileRoute, "file"}} {
		if match := route.pattern.FindStringSubmatch(value); len(match) == 2 && safeIdentifier(match[1]) {
			return playbackRoute{itemID: match[1], kind: route.kind}, true
		}
	}
	return playbackRoute{}, false
}

func safeIdentifier(value string) bool {
	if value == "" || len(value) > 256 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '_') {
			return false
		}
	}
	return true
}

func queryValue(query url.Values, key string) (string, bool) {
	var value string
	found := false
	for name, values := range query {
		if !strings.EqualFold(name, key) {
			continue
		}
		if found || len(values) != 1 {
			return "", false
		}
		value, found = values[0], true
	}
	return value, true
}

func credentialFingerprint(r *http.Request) string {
	headers, token, _ := effectiveCredentials(r)
	return fingerprint([]any{headers.Values("X-Emby-Authorization"), headers.Values("Authorization"),
		headers.Values("X-Emby-Token"), headers.Values("X-MediaBrowser-Token"), headers.Values("Cookie"), token})
}

func requestToken(r *http.Request) string {
	_, token, ok := effectiveCredentials(r)
	if !ok {
		return ""
	}
	return token
}

func effectiveCredentials(r *http.Request) (http.Header, string, bool) {
	headers := upstreamHeaders(r.Header)
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return headers, "", false
	}
	selected, ok := queryValue(query, "api_key")
	if !ok {
		return headers, "", false
	}
	authHasToken := make(map[string]bool, 2)
	for _, name := range []string{"X-Emby-Authorization", "Authorization", "X-Emby-Token", "X-MediaBrowser-Token"} {
		values := headers.Values(name)
		if len(values) > 1 {
			return headers, "", false
		}
		if len(values) == 0 {
			continue
		}
		value := values[0]
		token := value
		if name == "X-Emby-Authorization" || name == "Authorization" {
			attributes, valid := playback.EmbyAuthAttributes(value)
			tokens := attributes["token"]
			if !valid || len(tokens) > 1 || len(tokens) == 1 && tokens[0] == "" {
				return headers, "", false
			}
			if len(tokens) == 1 {
				token = tokens[0]
				authHasToken[name] = true
			} else if strings.HasPrefix(strings.ToLower(value), "bearer ") {
				token = strings.TrimSpace(value[len("bearer "):])
			} else {
				token = ""
				if strings.Contains(strings.ToLower(value), "token=") {
					return headers, "", false
				}
			}
		}
		if token != "" {
			if selected != "" && selected != token {
				return headers, "", false
			}
			selected = token
		}
	}
	if strings.ContainsAny(selected, "\"\r\n\\") {
		return headers, "", false
	}
	if selected != "" {
		if current := headers.Get("X-Emby-Authorization"); current != "" {
			if !authHasToken["X-Emby-Authorization"] {
				headers.Set("X-Emby-Authorization", current+`, Token="`+selected+`"`)
			}
		} else if strings.HasPrefix(strings.ToLower(headers.Get("Authorization")), "mediabrowser ") {
			if !authHasToken["Authorization"] {
				headers.Set("Authorization", headers.Get("Authorization")+`, Token="`+selected+`"`)
			}
		} else {
			headers.Set("X-Emby-Authorization", `MediaBrowser Client="QMediaSync", Device="Playback", DeviceId="qms-fnos-proxy", Version="1.0", Token="`+selected+`"`)
		}
	}
	return headers, selected, selected != "" || headers.Get("Cookie") != ""
}

func (inst *instance) metadata(r *http.Request, endpoint string) (map[string]any, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	target := *inst.upstream
	target.Path, target.RawPath = endpoint, ""
	query := url.Values{"Fields": {"Path,MediaSources"}}
	if token := requestToken(r); token != "" {
		query.Set("api_key", token)
	}
	target.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, false
	}
	var valid bool
	request.Header, _, valid = effectiveCredentials(r)
	if !valid {
		return nil, false
	}
	request.Header.Del("Range")
	request.Header.Del("If-Range")
	request.Header.Del("Content-Length")
	request.Header.Del("Content-Type")
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		request.Header.Del(name)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Encoding", "identity")
	client := &http.Client{Transport: inst.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return nil, false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, false
	}
	encoded, err := io.ReadAll(io.LimitReader(response.Body, metadataLimit+1))
	if err != nil || len(encoded) > metadataLimit {
		return nil, false
	}
	body, ok := decodeMetadata(encoded, response.Header.Get("Content-Encoding"))
	if !ok {
		return nil, false
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil || payload == nil {
		return nil, false
	}
	return payload, true
}

func (inst *instance) authorizedSources(r *http.Request, itemID, kind string) ([]Source, bool) {
	user, ok := inst.metadata(r, "/Users/Me")
	if !ok || !allowsDirectPlayback(user, kind) {
		return nil, false
	}
	userID := stringField(user, "Id")
	if !safeIdentifier(userID) {
		return nil, false
	}
	item, ok := inst.metadata(r, "/Users/"+userID+"/Items/"+itemID)
	if !ok || stringField(item, "Id") != itemID {
		return nil, false
	}
	return itemSources(itemID, item), true
}

func (inst *instance) authorizedSource(r *http.Request, itemID string) (Source, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !allowsDirectRequest(query) {
		return Source{}, false
	}
	requested, valid := queryValue(query, "MediaSourceId")
	if !valid {
		return Source{}, false
	}
	route, _ := parsePlaybackRoute(r.URL.Path)
	sources, authorized := inst.authorizedSources(r, itemID, route.kind)
	if !authorized {
		return Source{}, false
	}
	if requested == "" {
		if len(sources) != 1 {
			return Source{}, false
		}
		return sources[0], true
	}
	for _, source := range sources {
		if source.ID == requested {
			return source, true
		}
	}
	return Source{}, false
}

func allowsDirectPlayback(user map[string]any, kind string) bool {
	policy, _ := user["Policy"].(map[string]any)
	for name, wanted := range map[string]bool{"IsDisabled": false, "EnableMediaPlayback": true, "ForceRemoteSourceTranscoding": false} {
		if value, present := policy[name].(bool); present && value != wanted {
			return false
		}
	}
	if kind == "file" {
		if enabled, present := policy["EnableContentDownloading"].(bool); present && !enabled {
			return false
		}
	}
	return true
}

func itemSources(itemID string, item map[string]any) []Source {
	media, _ := item["MediaSources"].([]any)
	if len(media) > sourceCacheCapacity {
		return nil
	}
	var sources []Source
	seen := make(map[string]bool)
	for _, raw := range media {
		value, ok := raw.(map[string]any)
		if !ok {
			return nil
		}
		id, mediaPath := stringField(value, "Id"), stringField(value, "Path")
		if !safeIdentifier(id) || seen[id] || mediaPath == "" {
			return nil
		}
		seen[id] = true
		source := Source{ItemID: itemID, ID: id, Path: mediaPath}
		if parsed, err := url.Parse(mediaPath); err == nil && parsed.Host != "" && len(media) == 1 {
			itemPath := stringField(item, "Path")
			if strings.HasSuffix(strings.ToLower(itemPath), ".strm") {
				source.Path, source.URL = itemPath, mediaPath
			}
		}
		sources = append(sources, source)
	}
	return sources
}

func stringField(value map[string]any, key string) string {
	for name, raw := range value {
		if strings.EqualFold(name, key) {
			result, _ := raw.(string)
			return result
		}
	}
	return ""
}

func decodeMetadata(encoded []byte, encoding string) ([]byte, bool) {
	decoded, err := playback.DecodePreloadMetadata(encoded, "", encoding, metadataLimit, false)
	return decoded, err == nil
}

func allowsDirectRequest(query url.Values) bool {
	for name := range query {
		if !strings.EqualFold(name, "EnableDirectPlay") && !strings.EqualFold(name, "EnableDirectStream") {
			continue
		}
		enabled, valid := queryValue(query, name)
		if !valid || !strings.EqualFold(enabled, "true") {
			return false
		}
	}
	static, validStatic := queryValue(query, "static")
	method, validMethod := queryValue(query, "PlayMethod")
	return validStatic && validMethod && !strings.EqualFold(static, "false") && !strings.EqualFold(method, "Transcode")
}

func allowsDirectPlaybackInfoBody(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return true
	}
	if r.GetBody == nil {
		return false
	}
	body, err := r.GetBody()
	if err != nil {
		return false
	}
	defer body.Close()
	decoder := json.NewDecoder(body)
	opening, err := decoder.Token()
	if err == io.EOF {
		return true
	}
	if err != nil || opening != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, 2)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return false
		}
		name := strings.ToLower(key.(string))
		if name != "enabledirectplay" && name != "enabledirectstream" {
			continue
		}
		if seen[name] || string(value) != "true" {
			return false
		}
		seen[name] = true
	}
	if closing, err := decoder.Token(); err != nil || closing != json.Delim('}') {
		return false
	}
	return decoder.Decode(new(json.RawMessage)) == io.EOF
}

func (inst *instance) rewritePlaybackInfo(response *http.Response, itemID string) error {
	query, err := url.ParseQuery(response.Request.URL.RawQuery)
	if err != nil || !allowsDirectRequest(query) || !allowsDirectPlaybackInfoBody(response.Request) {
		return nil
	}
	encoded, err := io.ReadAll(io.LimitReader(response.Body, metadataLimit+1))
	if err != nil {
		return err
	}
	if len(encoded) > metadataLimit {
		response.Body = &replayBody{Reader: io.MultiReader(bytes.NewReader(encoded), response.Body), Closer: response.Body}
		return nil
	}
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(encoded))
	body, ok := decodeMetadata(encoded, response.Header.Get("Content-Encoding"))
	if !ok {
		return nil
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}
	media, _ := payload["MediaSources"].([]any)
	if len(media) == 0 || len(media) > sourceCacheCapacity {
		return nil
	}
	release, admitted := db.AcquireRuntimeRequest()
	if !admitted {
		return nil
	}
	defer release()
	authorized, ok := inst.authorizedSources(response.Request, itemID, "info")
	if !ok {
		return nil
	}
	changed := false
	observedSources := itemSources(itemID, payload)
	for index, raw := range media {
		value, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id := stringField(value, "Id")
		for _, source := range authorized {
			if source.ID != id || stringField(value, "Path") != source.Path && stringField(value, "Path") != source.URL {
				continue
			}
			if _, ok := inst.resolveSource(response.Request.Context(), response.Request, source); !ok {
				continue
			}
			if len(observedSources) == len(media) {
				observedSources[index] = source
			}
			query := url.Values{"MediaSourceId": {source.ID}, "static": {"true"}}
			if token := requestToken(response.Request); token != "" {
				query.Set("api_key", token)
			}
			value["DirectStreamUrl"] = "/Videos/" + itemID + "/stream?" + query.Encode()
			value["SupportsDirectPlay"], value["SupportsDirectStream"], value["SupportsTranscoding"] = true, true, false
			value["Protocol"], value["IsRemote"] = "Http", true
			rewriteExternalSubtitles(value, itemID, requestToken(response.Request))
			for _, field := range []string{"TranscodingUrl", "TranscodingSubProtocol", "TranscodingContainer"} {
				delete(value, field)
			}
			changed = true
		}
	}
	inst.observeCompatibleSource(response.Request, itemID, observedSources, payload)
	if !changed {
		return nil
	}
	rewritten, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	setMetadataBody(response, rewritten)
	return nil
}

func rewriteExternalSubtitles(source map[string]any, itemID, token string) {
	if strings.TrimSpace(token) == "" {
		return
	}
	streams, _ := source["MediaStreams"].([]any)
	for _, raw := range streams {
		stream, ok := raw.(map[string]any)
		if !ok || stringField(stream, "Type") != "Subtitle" || stream["IsExternal"] != true || stringField(stream, "DeliveryUrl") != "" {
			continue
		}
		index, valid := stream["Index"].(float64)
		if !valid || !(index >= 0 && index <= 1<<31-1) || index != float64(int64(index)) {
			continue
		}
		format, text := strings.ToLower(strings.TrimSpace(stringField(stream, "Codec"))), true
		switch format {
		case "subrip", "srt":
			format = "srt"
		case "webvtt", "vtt":
			format = "vtt"
		case "ass", "ssa":
		case "pgssub", "pgs", "hdmv_pgs_subtitle", "sup":
			format, text = "sup", false
		default:
			continue
		}
		stream["DeliveryUrl"] = "/Videos/" + itemID + "/" + stringField(source, "Id") + "/Subtitles/" + strconv.FormatInt(int64(index), 10) + "/0/Stream." + format + "?" + url.Values{"api_key": {token}}.Encode()
		stream["DeliveryMethod"], stream["SupportsExternalStream"], stream["IsTextSubtitleStream"] = "External", true, text
	}
}

func setMetadataBody(response *http.Response, body []byte) {
	response.Body = io.NopCloser(bytes.NewReader(body))
	response.ContentLength = int64(len(body))
	response.Header.Set("Content-Length", strconv.Itoa(len(body)))
	response.Header.Set("Content-Type", "application/json; charset=utf-8")
	response.Header.Set("Cache-Control", "no-store, private")
	for _, header := range []string{"Content-Encoding", "ETag", "Content-MD5", "Digest", "Accept-Ranges"} {
		response.Header.Del(header)
	}
}

type replayBody struct {
	io.Reader
	io.Closer
}

func (inst *instance) internalURL(ctx context.Context, raw string) (*url.URL, bool) {
	target, _ := inst.classifyInternalURL(ctx, raw)
	return target, target != nil
}

// 已配置的自有端点即使参数不合法，也不能降级到第三方取链。
func (inst *instance) classifyInternalURL(ctx context.Context, raw string) (*url.URL, bool) {
	target, err := url.Parse(raw)
	if err != nil || target.User != nil || target.Opaque != "" || target.Fragment != "" ||
		(target.Scheme != "http" && target.Scheme != "https") || inst.service.options.KnownOrigins == nil {
		return nil, false
	}
	origins, err := inst.service.options.KnownOrigins(ctx)
	if err != nil {
		return nil, true
	}
	targetOrigin := playback.ExternalPreloadAccount(raw)
	for _, rawOrigin := range origins {
		origin, err := url.Parse(rawOrigin)
		if err != nil || targetOrigin.Provider == "" || playback.ExternalPreloadAccount(rawOrigin) != targetOrigin {
			continue
		}
		for _, prefix := range []string{strings.TrimRight(origin.Path, "/"), ""} {
			owned := false
			for _, candidate := range []string{target.Path, path.Clean(target.Path)} {
				endpoint, matched := strings.CutPrefix(candidate, prefix)
				if matched && internalEndpointPath(path.Clean(endpoint)) {
					owned = true
					break
				}
			}
			if !owned {
				continue
			}
			endpoint, matched := strings.CutPrefix(target.Path, prefix)
			if !matched || target.RawPath != "" || !validInternalEndpoint(endpoint, target.RawQuery) {
				return nil, true
			}
			copy := *target
			copy.Path, copy.RawPath = endpoint, ""
			return &copy, true
		}
	}
	return nil, false
}

func internalEndpointPath(endpoint string) bool {
	return endpoint == "/openlist/url" || endpoint == "/115/newurl" || endpoint == "/115/url" || endpoint == "/baidupan/url" ||
		strings.HasPrefix(endpoint, "/115/url/") || strings.HasPrefix(endpoint, "/baidupan/url/")
}

func validInternalEndpoint(endpoint, rawQuery string) bool {
	if path.Clean(endpoint) != endpoint || strings.ContainsAny(endpoint, "\\\x00") {
		return false
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return false
	}
	for _, values := range query {
		if len(values) != 1 {
			return false
		}
	}
	if endpoint == "/openlist/url" {
		accountID, err := strconv.ParseUint(query.Get("account_id"), 10, 32)
		if err != nil {
			return false
		}
		request := playback.OpenListFileURLRequest{AccountID: uint(accountID), Path: query.Get("path")}
		return request.Validate() == nil
	}
	if endpoint != "/115/newurl" &&
		!(strings.HasPrefix(endpoint, "/115/url/") && len(endpoint) > len("/115/url/")) &&
		!(strings.HasPrefix(endpoint, "/baidupan/url/") && len(endpoint) > len("/baidupan/url/")) {
		return false
	}
	force := 0
	if raw := query.Get("force"); raw != "" {
		force, err = strconv.Atoi(raw)
		if err != nil {
			return false
		}
	}
	request := playback.RemoteFileURLRequest{UserID: query.Get("userid"), PickCode: query.Get("pickcode"), Force: force}
	return request.Validate() == nil
}

func (inst *instance) resolveInternalDirectLink(ctx context.Context, r *http.Request, target *url.URL) (playback.ResolvedLink, bool, error) {
	if inst.service.options.DirectLink == nil || target == nil {
		return playback.ResolvedLink{}, false, nil
	}
	req, ok := playback.ParseInternalDirectLinkURL(target.String())
	if !ok {
		return playback.ResolvedLink{}, false, nil
	}
	req.UserAgent = r.UserAgent()
	req.OriginURL = target.String()
	link, err := inst.service.options.DirectLink.Resolve(ctx, req)
	return link, true, err
}

func (inst *instance) directLinkRedirectLocation(link playback.ResolvedLink) (string, error) {
	if !link.NeedsProxy {
		return link.URL, nil
	}
	if link.SourceType == models.SourceTypeBaiduPan {
		ttl := time.Until(link.ExpiresAt)
		if ttl <= 0 {
			ttl = 30 * time.Second
		}
		ticket, err := playback.DefaultProxyTickets.Issue(link.URL, true, ttl)
		if err != nil {
			return "", err
		}
		return "/proxy-115?baidupan=1&ticket=" + url.QueryEscape(ticket), nil
	}
	return "/proxy-115?url=" + url.QueryEscape(link.URL), nil
}

func (inst *instance) serveResolved(w http.ResponseWriter, r *http.Request, resolved sourceRecord) {
	target, internal := inst.classifyInternalURL(r.Context(), resolved.url)
	if target != nil && inst.service.options.DirectLink != nil {
		if link, handled, err := inst.resolveInternalDirectLink(r.Context(), r, target); handled {
			if err != nil {
				status := http.StatusBadGateway
				switch {
				case errors.Is(err, playback.ErrDirectLinkAccountNotFound), errors.Is(err, playback.ErrDirectLinkFileNotFound):
					status = http.StatusNotFound
				case errors.Is(err, context.DeadlineExceeded):
					status = http.StatusGatewayTimeout
				case errors.Is(err, context.Canceled):
					status = http.StatusServiceUnavailable
				}
				http.Error(w, "获取播放直链失败", status)
				return
			}
			location, err := inst.directLinkRedirectLocation(link)
			if err != nil {
				http.Error(w, "签发代理票据失败", http.StatusInternalServerError)
				return
			}
			if link.FromCache && r.Context().Err() == nil && inst.ctx.Err() == nil {
				helpers.LogPlaybackCacheHit("飞牛", playback.DirectLinkCacheLabel(link.SourceType), link.URL, link.UserAgent)
			}
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
			return
		}
	}
	if target != nil && inst.service.options.MainHandler != nil {
		cloned := r.Clone(r.Context())
		cloned.URL = target
		cloned.RequestURI = target.RequestURI()
		cloned.Host = target.Host
		cloned.Header = playbackHeaders(r.Header)
		cloned.Body, cloned.GetBody, cloned.ContentLength = nil, nil, 0
		if r.Method == http.MethodHead {
			cloned.Method = http.MethodGet
			inst.service.options.MainHandler.ServeHTTP(&headWriter{ResponseWriter: w}, cloned)
		} else {
			inst.service.options.MainHandler.ServeHTTP(w, cloned)
		}
		return
	}
	location := resolved.url
	if !internal {
		inst.takeoverExternal(resolved.url, r.UserAgent())
		if cached, ok := playback.WaitExternalLink(r.Context(), resolved.url, r.UserAgent()); ok {
			location = cached.URL
			if r.Context().Err() == nil && inst.ctx.Err() == nil {
				helpers.LogPlaybackCacheHit("飞牛", "第三方直链", cached.URL, r.UserAgent())
			}
		}
	}
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusTemporaryRedirect)
}

func (inst *instance) takeoverExternal(raw, ua string) {
	if inst.service.options.Preloader != nil {
		inst.service.options.Preloader.Takeover(playback.ExternalLinkIdentity(raw, ua))
	}
}

func playbackHeaders(source http.Header) http.Header {
	result := make(http.Header)
	for _, name := range []string{"User-Agent", "Range", "If-Range", "If-None-Match", "If-Modified-Since", "Accept", "Accept-Language"} {
		for _, value := range source.Values(name) {
			result.Add(name, value)
		}
	}
	return result
}

var fnosFallbackProxyTransport = newFnosFallbackProxyTransport()

func newFnosFallbackProxyTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		cloned := base.Clone()
		cloned.Proxy = nil
		cloned.ResponseHeaderTimeout = 60 * time.Second
		return cloned
	}
	return &http.Transport{
		Proxy:                 nil,
		ResponseHeaderTimeout: 60 * time.Second,
	}
}

func (inst *instance) forwardProxy(w http.ResponseWriter, r *http.Request) {
	proxyReq, err := playback.ParseProxy115Query(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "播放代理地址无效", http.StatusBadRequest)
		return
	}
	if inst.service.options.MainHandler != nil {
		cloned := r.Clone(r.Context())
		cloned.Header = playbackHeaders(r.Header)
		inst.service.options.MainHandler.ServeHTTP(w, cloned)
		return
	}
	if proxyReq.Ticket != "" {
		entry, ok := playback.DefaultProxyTickets.Resolve(proxyReq.Ticket)
		if !ok {
			http.Error(w, "代理票据无效或已过期", http.StatusForbidden)
			return
		}
		inst.streamProxyTarget(w, r, entry.Target, entry.BaiduPan)
		return
	}
	if proxyReq.URL != "" {
		inst.streamProxyTarget(w, r, proxyReq.URL, proxyReq.BaiduPan != "")
		return
	}
	http.NotFound(w, r)
}

func (inst *instance) streamProxyTarget(w http.ResponseWriter, r *http.Request, target string, isBaiduPan bool) {
	if err := validation.DownloadProxyURL("url", target); err != nil {
		http.Error(w, "只允许反代 115 或百度网盘下载链接", http.StatusForbidden)
		return
	}
	method := http.MethodGet
	if r.Method == http.MethodHead {
		method = http.MethodHead
	}
	req, err := http.NewRequestWithContext(r.Context(), method, target, nil)
	if err != nil {
		http.Error(w, "代理请求无效", http.StatusBadRequest)
		return
	}
	for _, name := range []string{"Range", "Referer"} {
		for _, value := range r.Header.Values(name) {
			req.Header.Add(name, value)
		}
	}
	if isBaiduPan {
		req.Header.Set("User-Agent", "pan.baidu.com")
	} else {
		req.Header.Set("User-Agent", cloudtypes.DefaultUserAgent)
	}
	var transport http.RoundTripper = inst.transport
	if inst.transport == nil {
		transport = fnosFallbackProxyTransport
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("重定向次数过多")
			}
			if err := validation.DownloadProxyURL("url", nextReq.URL.String()); err != nil {
				return fmt.Errorf("拒绝重定向到非 115/百度网盘下载链接：%w", err)
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		status := http.StatusBadGateway
		if !errors.Is(err, context.Canceled) {
			if timeout, ok := errors.AsType[net.Error](errors.Unwrap(err)); errors.Is(err, context.DeadlineExceeded) || (ok && timeout.Timeout()) {
				status = http.StatusGatewayTimeout
			}
		}
		http.Error(w, "反代请求失败", status)
		return
	}
	defer resp.Body.Close()
	for k, values := range resp.Header {
		switch strings.ToLower(k) {
		case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
			"te", "trailer", "transfer-encoding", "upgrade", "set-cookie", "set-cookie2":
			continue
		}
		for _, v := range values {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.WriteHeader(resp.StatusCode)
	if method == http.MethodHead {
		return
	}
	if _, copyErr := io.Copy(w, resp.Body); copyErr != nil && helpers.AppLogger != nil {
		host := ""
		if parsedTarget, parseErr := url.Parse(target); parseErr == nil {
			host = parsedTarget.Hostname()
		}
		if errors.Is(copyErr, context.Canceled) || r.Context().Err() != nil {
			helpers.AppLogger.Debugf("[飞牛影视反代] 反代网盘下载流传输已取消：host=%s，原因=%s", host, helpers.SafeLogError(copyErr))
		} else {
			helpers.AppLogger.Warnf("[飞牛影视反代] 反代网盘下载流传输失败：host=%s，原因=%s", host, helpers.SafeLogError(copyErr))
		}
	}
}

type headWriter struct{ http.ResponseWriter }

func (w *headWriter) Write(body []byte) (int, error) { return len(body), nil }
