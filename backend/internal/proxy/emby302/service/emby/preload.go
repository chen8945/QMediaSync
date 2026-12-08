package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/proxy/playback"
)

const (
	preloadBodyLimit      = 2 << 20
	preloadDeviceLimit    = 256
	preloadEvidenceTTL    = 15 * time.Minute
	preloadAssociationTTL = 60 * time.Second
)

// PreloadOptions 由应用组合层注入可信源解析，不从公网参数开启后台用途。
type PreloadOptions struct {
	Instance string
	// TrustedOrigin 仅识别自有接口的失败跳转，不限制第三方候选来源。
	TrustedOrigin         func(*url.URL) bool
	TrustedInternalOrigin func(*url.URL) ([]string, bool)
	Resolve               func(string, string, bool) (string, func(context.Context, *playback.PreloadTask) playback.PreloadResult, bool)
	Account               func(string) playback.PreloadAccount
	Coordinator           *playback.MediaPreloadEngine
	DirectLink            *playback.DirectLinkService
	Enabled               func() (bool, uint64)
}

type embyPreloader struct {
	origin   string
	client   *http.Client
	options  PreloadOptions
	mu       sync.Mutex
	devices  map[string]*preloadDevice
	stopped  atomic.Bool
	stopOnce sync.Once
	serial   atomic.Uint64
	uas      playback.PreloadUAMappings
}

type preloadDevice struct {
	generation            uint64
	seen                  time.Time
	user                  string
	controlUA             string
	controlStarted        uint64
	controlVersion        uint64
	client                string
	playerUA              string
	detail                preloadItem
	detailAt              time.Time
	selected              string
	revision              uint64
	pendingID             string
	pending               preloadPlaybackInfo
	pendingAt             time.Time
	pendingSelected       string
	pendingSequence       uint64
	playing               preloadPlaying
	season                string
	members               map[string]bool
	memberItems           []preloadItem
	membersAt             time.Time
	piDetail              string
	piNext                string
	detailStarted         uint64
	detailResponded       uint64
	detailSourceSequence  uint64
	detailRequested       string
	playbackStarted       uint64
	playbackRequested     string
	progressStarted       uint64
	episodesStarted       uint64
	seasonsStarted        uint64
	episodeList           *preloadEpisodeList
	seasonList            *preloadEpisodeList
	selectionInvalidated  uint64
	pendingStarted        [2]uint64
	pendingLists          [2]*preloadPendingList
	pendingTarget         preloadItem
	pendingParent         string
	pendingTargetSequence uint64 // 选集顺序；补源顺序随条目资料独立记录。
	pendingTargetSelected string
	pendingFirst          bool
}

type preloadRequest struct {
	scope          string
	weakIdentity   bool
	token          string
	user           string
	ua             string
	client         string
	prefix         string
	origin         string
	item           string
	selected       string
	session        string
	generation     uint64
	fromPlayback   bool
	fromEpisodes   bool
	fromSeasons    bool
	fromItems      bool
	enriched       bool
	sequence       uint64
	detailSequence uint64
	controlVersion uint64
	pendingKind    string
	parent         string
	series         string
	pendingPartial bool
}

type preloadItem struct {
	ID                string `json:"Id"`
	Name              any
	SeriesName        any
	IndexNumber       any
	ParentIndexNumber any
	Type              string
	Path              string
	SeriesID          string `json:"SeriesId"`
	SeasonID          string `json:"SeasonId"`
	ParentID          string `json:"ParentId"`
	PartCount         int
	RunTimeTicks      int64
	MediaSources      []preloadSource
	IsFolder          bool
	PlayAccess        string
	IsLive            bool
	IsInfiniteStream  bool
	UserData          *preloadUserData
	metadataAt        time.Time
	sourceSequence    uint64
	pathSequence      uint64
	userDataSequence  uint64
	fetchedKey        string
}

type preloadUserData struct {
	Played                *bool
	PlayCount             *int
	PlaybackPositionTicks *int64
}

type preloadSource struct {
	ID                   string `json:"Id"`
	ItemID               string `json:"ItemId"`
	Path                 string
	Container            string
	RunTimeTicks         int64
	IsInfiniteStream     bool
	SupportsDirectPlay   *bool
	SupportsDirectStream *bool
	MediaStreams         []preloadStream
	pathSequence         uint64
}

type preloadStream struct {
	Type  string
	Codec string
}

type preloadPlaybackInfo struct {
	MediaSources  []preloadSource
	PlaySessionID string `json:"PlaySessionId"`
}

type preloadPlaying struct {
	Item          preloadItem
	Source        preloadSource
	Session       string
	Active        bool
	Paused        bool
	Epoch         uint64
	NextID        string
	PositionTicks int64
	RunTimeTicks  int64
	UA            string
	UASession     string
}

type preloadProgress struct {
	ItemID          string `json:"ItemId"`
	MediaSourceID   string `json:"MediaSourceId"`
	PlaySessionID   string `json:"PlaySessionId"`
	PositionTicks   int64
	RunTimeTicks    int64
	IsPaused        *bool
	PlayMethod      string
	NowPlayingQueue []struct {
		ID string `json:"Id"`
	}
}

func newPreloader(options PreloadOptions, origin string, client *http.Client) *embyPreloader {
	if options.Coordinator == nil {
		options.Coordinator = playback.DefaultPreloader
	}
	if options.Enabled == nil {
		options.Enabled = func() (bool, uint64) {
			v := configsettings.GetPlaybackSettingsSnapshot()
			return v.PreloadEnabled, v.Generation
		}
	}
	matchInternal := func(u *url.URL) ([]string, bool) {
		if u == nil {
			return nil, false
		}
		if options.TrustedInternalOrigin != nil {
			return options.TrustedInternalOrigin(u)
		}
		if options.TrustedOrigin != nil && options.TrustedOrigin(u) {
			prefixes, _ := playback.ConfiguredQMSOriginPrefixes(u)
			return prefixes, true
		}
		return playback.ConfiguredQMSOriginPrefixes(u)
	}
	if options.Resolve == nil && options.DirectLink != nil {
		directSvc := options.DirectLink
		var transport http.RoundTripper
		if client != nil {
			transport = client.Transport
		}
		options.Resolve = func(rawURL, ua string, forceDirect bool) (string, func(context.Context, *playback.PreloadTask) playback.PreloadResult, bool) {
			u, err := url.Parse(rawURL)
			if err == nil {
				if prefixes, ok := matchInternal(u); ok {
					return directSvc.NewPreloadWithPrefixes(rawURL, prefixes, ua, forceDirect)
				}
			}
			return playback.NewExternalPreload(rawURL, ua, transport)
		}
	}
	if options.Account == nil && options.DirectLink != nil {
		directSvc := options.DirectLink
		options.Account = func(rawURL string) playback.PreloadAccount {
			u, err := url.Parse(rawURL)
			if err == nil {
				if prefixes, ok := matchInternal(u); ok {
					return directSvc.PreloadAccountWithPrefixes(rawURL, prefixes)
				}
			}
			return playback.ExternalPreloadAccount(rawURL)
		}
	}
	p := &embyPreloader{options: options, origin: origin, client: client, devices: make(map[string]*preloadDevice)}
	return p
}

func (p *embyPreloader) stop() {
	p.stopped.Store(true)
	p.stopOnce.Do(func() {
		p.options.Coordinator.CancelInstance(p.options.Instance)
		p.mu.Lock()
		p.devices = make(map[string]*preloadDevice)
		p.mu.Unlock()
		p.uas.Clear()
	})
}

// PreloadObserver 只观察原请求的成功结果，捕获有界副本并原样透传响应。
func (upstream *Session) PreloadObserver() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := upstream.preload
		if p == nil || p.stopped.Load() || p.options.Resolve == nil {
			return
		}
		enabled, generation := p.options.Enabled()
		if !enabled || !p.options.Coordinator.Enabled() {
			return
		}
		kind, item, user, prefix := preloadRoute(c.Request.Method, c.Request.URL.Path)
		if kind == "" {
			return
		}
		request, ok := newPreloadRequest(c.Request, p.origin, p.options.Instance, user, prefix, generation)
		if !ok {
			return
		}
		request.item = item
		if kind == "items" {
			request.fromItems = true
			query := c.Request.URL.Query()
			parent, parentOK := preloadUnique(preloadValues(query, "ParentId"))
			types, typesOK := preloadUnique(preloadValues(query, "IncludeItemTypes"))
			if !parentOK || !typesOK || !validPreloadID(parent) {
				return
			}
			if strings.EqualFold(types, "Season") {
				kind, item, request.item = "seasons", parent, parent
			} else if strings.EqualFold(types, "Episode") {
				kind, item, request.item = "episodes", parent, parent
			} else {
				return
			}
		}
		if kind == "resume" || kind == "nextup" {
			query := c.Request.URL.Query()
			var parentOK, seriesOK bool
			request.parent, parentOK = preloadUnique(preloadValues(query, "ParentId"))
			request.series, seriesOK = preloadUnique(preloadValues(query, "SeriesId"))
			if !parentOK || !seriesOK || request.parent != "" && !validPreloadID(request.parent) || request.series != "" && !validPreloadID(request.series) {
				return
			}
			request.pendingKind = kind
			request.pendingPartial = partialPreloadPendingQuery(query)
		}
		if kind == "stream" {
			query, err := url.ParseQuery(c.Request.URL.RawQuery)
			session, valid := preloadUnique(preloadValues(query, "PlaySessionId"))
			if err != nil || !valid || strings.ContainsAny(session, "\r\n\x00") {
				return
			}
			request.session = session
		}
		if kind == "stop" || kind == "progress" {
			request.sequence = p.serial.Add(1)
		}
		if !p.beginObservation(&request, kind, nil) && kind != "stop" && kind != "progress" {
			return
		}
		var body *preloadRequestBody
		var reported *atomic.Pointer[preloadProgress]
		if c.Request.Body != nil && (kind == "progress" || kind == "start" || kind == "stop" || kind == "playback") {
			body = &preloadRequestBody{ReadCloser: c.Request.Body}
			if kind == "stop" || kind == "progress" {
				reported = new(atomic.Pointer[preloadProgress])
				reportRequest := request
				body.onComplete = func(data []byte) {
					var progress preloadProgress
					if json.Unmarshal(data, &progress) == nil {
						p.beginObservation(&reportRequest, kind, &progress)
						reported.Store(&progress)
					}
				}
			}
			c.Request.Body = body
		}
		writer := &preloadResponseWriter{ResponseWriter: c.Writer, capture: kind == "detail" || kind == "playback" || kind == "episodes" || kind == "seasons" || request.pendingKind != ""}
		c.Writer = writer
		c.Next()
		if !p.valid(request) || writer.failed {
			return
		}
		var progress preloadProgress
		if reported != nil {
			if report := reported.Load(); report != nil {
				progress = *report
			}
		} else if body != nil && body.complete && !body.overflow && !body.failed {
			if json.Unmarshal(body.data.Bytes(), &progress) != nil {
				progress = preloadProgress{}
			}
		}
		if request.selected == "" {
			request.selected = progress.MediaSourceID
		}
		if kind == "detail" && (c.Writer.Status() == http.StatusUnauthorized || c.Writer.Status() == http.StatusForbidden) {
			p.invalidateDetail(request, true)
		}
		if (kind == "start" || kind == "progress" || kind == "stop") && (c.Writer.Status() == http.StatusUnauthorized || c.Writer.Status() == http.StatusForbidden) {
			p.mu.Lock()
			device := p.devices[request.scope]
			if device != nil && device.progressStarted == request.sequence && (kind != "stop" || progress.matchesPlayback(device.playing)) {
				device.playing.Active = false
				device.playing.Epoch++
				p.options.Coordinator.CancelScope(request.scope)
			}
			p.mu.Unlock()
		}
		if c.Writer.Status() < 200 || c.Writer.Status() >= 400 {
			return
		}
		switch kind {
		case "detail", "playback", "episodes", "seasons", "resume", "nextup":
			if c.Writer.Status() != http.StatusOK || writer.overflow {
				return
			}
			data, err := decodePreloadJSON(writer.data.Bytes(), c.Writer.Header())
			if err != nil {
				return
			}
			switch kind {
			case "detail":
				var value preloadItem
				if json.Unmarshal(data, &value) == nil && value.ID == item {
					if validPreloadItem(value) {
						p.observeDetail(request, value)
					} else {
						p.invalidateDetail(request, strings.EqualFold(value.PlayAccess, "None") || value.IsLive || value.IsInfiniteStream)
					}
				}
			case "playback":
				var value preloadPlaybackInfo
				if json.Unmarshal(data, &value) == nil && len(value.MediaSources) <= 32 {
					p.observePlayback(request, value)
				}
			case "seasons":
				p.observeSeasons(request, c.Request.URL.Query(), data)
			case "episodes":
				p.observeSeasonMembers(request, c.Request.URL.Query(), data)
			case "resume", "nextup":
				p.observePending(request, data)
			}
		case "stream":
			if resolved, exists := c.Get(strmResolvedKey); exists && resolved == false {
				return
			}
			status := c.Writer.Status()
			location, err := url.Parse(c.Writer.Header().Get("Location"))
			redirect := status == http.StatusTemporaryRedirect && err == nil && playback.ValidExternalURL(location.String()) && (p.options.TrustedOrigin == nil || !p.options.TrustedOrigin(location))
			if status == http.StatusOK || status == http.StatusPartialContent || redirect {
				p.observeStream(request)
			}
		case "start", "progress", "stop":
			if c.Writer.Status() < 300 && progress.ItemID != "" {
				p.observeProgress(request, progress, kind)
			}
		}
	}
}

func (p *embyPreloader) valid(request preloadRequest) bool {
	enabled, generation := p.options.Enabled()
	return !p.stopped.Load() && enabled && generation == request.generation
}

var preloadIDPattern = regexp.MustCompile(`^(?:[0-9]+|[0-9a-fA-F]{32}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)

func validPreloadID(value string) bool {
	return len(value) <= 64 && preloadIDPattern.MatchString(value)
}

func preloadRoute(method, path string) (kind, item, user, prefix string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) > 0 && strings.EqualFold(parts[0], "emby") {
		prefix, parts = "/emby", parts[1:]
	}
	if method == http.MethodGet {
		if len(parts) == 3 && strings.EqualFold(parts[0], "Shows") && strings.EqualFold(parts[2], "Seasons") && validPreloadID(parts[1]) {
			return "seasons", parts[1], "", prefix
		}
		if len(parts) == 1 && strings.EqualFold(parts[0], "Items") {
			return "items", "", "", prefix
		}
		if len(parts) == 3 && strings.EqualFold(parts[0], "Users") && strings.EqualFold(parts[2], "Items") && validPreloadID(parts[1]) {
			return "items", "", parts[1], prefix
		}
		if len(parts) == 4 && strings.EqualFold(parts[0], "Users") && strings.EqualFold(parts[2], "Items") && strings.EqualFold(parts[3], "Resume") && validPreloadID(parts[1]) {
			return "resume", "", parts[1], prefix
		}
		if len(parts) == 2 && strings.EqualFold(parts[0], "Shows") && strings.EqualFold(parts[1], "NextUp") {
			return "nextup", "", "", prefix
		}
		if len(parts) == 4 && strings.EqualFold(parts[0], "Users") && strings.EqualFold(parts[2], "Items") && validPreloadID(parts[1]) && validPreloadID(parts[3]) {
			return "detail", parts[3], parts[1], prefix
		}
		if len(parts) == 2 && strings.EqualFold(parts[0], "Items") && validPreloadID(parts[1]) {
			return "detail", parts[1], "", prefix
		}
		if len(parts) == 3 && strings.EqualFold(parts[0], "Shows") && strings.EqualFold(parts[2], "Episodes") && validPreloadID(parts[1]) {
			return "episodes", parts[1], "", prefix
		}
		if len(parts) == 3 && strings.EqualFold(parts[0], "Videos") && validPreloadID(parts[1]) && (strings.EqualFold(parts[2], "stream") || strings.EqualFold(parts[2], "stream.mkv") || strings.EqualFold(parts[2], "stream.mp4") || strings.EqualFold(parts[2], "universal")) {
			return "stream", parts[1], "", prefix
		}
	}
	if (method == http.MethodGet || method == http.MethodPost) && len(parts) == 3 && strings.EqualFold(parts[0], "Items") && strings.EqualFold(parts[2], "PlaybackInfo") && validPreloadID(parts[1]) {
		return "playback", parts[1], "", prefix
	}
	if method == http.MethodPost && len(parts) >= 2 && len(parts) <= 3 && strings.EqualFold(parts[0], "Sessions") && strings.EqualFold(parts[1], "Playing") {
		if len(parts) == 2 {
			return "start", "", "", prefix
		}
		if strings.EqualFold(parts[2], "Progress") || strings.EqualFold(parts[2], "Stopped") {
			if strings.EqualFold(parts[2], "Stopped") {
				return "stop", "", "", prefix
			}
			return "progress", "", "", prefix
		}
	}
	return "", "", "", ""
}

func preloadUnique(values []string) (string, bool) {
	var result string
	for _, value := range values {
		if value == "" || len(value) > 4096 || (result != "" && value != result) {
			return "", false
		}
		result = value
	}
	return result, true
}

func preloadValues(query url.Values, names ...string) []string {
	var result []string
	for key, values := range query {
		for _, name := range names {
			if strings.EqualFold(key, name) {
				result = append(result, values...)
			}
		}
	}
	return result
}

func deletePreloadValues(query url.Values, name string) {
	for key := range query {
		if strings.EqualFold(key, name) {
			delete(query, key)
		}
	}
}

func newPreloadRequest(request *http.Request, origin, instance, pathUser, prefix string, generation uint64) (preloadRequest, bool) {
	if origin == "" {
		return preloadRequest{}, false
	}
	q, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return preloadRequest{}, false
	}
	tokens := preloadValues(q, "api_key", "X-Emby-Token")
	devices := preloadValues(q, "DeviceId", "X-Emby-Device-Id")
	clients := preloadValues(q, "X-Emby-Client")
	users := preloadValues(q, "UserId")
	if pathUser != "" {
		users = append(users, pathUser)
	}
	for _, header := range []string{"X-Emby-Token", "X-MediaBrowser-Token"} {
		tokens = append(tokens, request.Header.Values(header)...)
	}
	devices = append(devices, request.Header.Values("X-Emby-Device-Id")...)
	clients = append(clients, request.Header.Values("X-Emby-Client")...)
	for _, header := range []string{HeaderAuthName, HeaderFullAuthName} {
		for _, value := range request.Header.Values(header) {
			attributes, valid := playback.EmbyAuthAttributes(value)
			if !valid {
				return preloadRequest{}, false
			}
			tokens = append(tokens, attributes["token"]...)
			devices = append(devices, attributes["deviceid"]...)
			clients = append(clients, attributes["client"]...)
		}
	}
	token, tokenOK := preloadUnique(tokens)
	device, deviceOK := preloadUnique(devices)
	client, clientOK := preloadUnique(clients)
	user, userOK := preloadUnique(users)
	selected, selectedOK := preloadUnique(preloadValues(q, "MediaSourceId"))
	ua := request.UserAgent()
	if !tokenOK || token == "" || !deviceOK || len(device) > 256 || !clientOK || len(client) > 256 || !userOK || (user != "" && !validPreloadID(user)) || !selectedOK || len(selected) > 256 || len(ua) > 2048 || device == "" && ua == "" {
		return preloadRequest{}, false
	}
	for _, value := range []string{token, device, client, ua} {
		if strings.IndexFunc(value, func(c rune) bool { return c < 0x20 || c == 0x7f }) >= 0 {
			return preloadRequest{}, false
		}
	}
	scope := preloadHash(instance, origin, token, device)
	if device == "" {
		// shortcut: 无设备标识时只按本次完整 UA 隔离，不跨次学习播放器 UA。
		scope = preloadHash(instance, origin, token, "missing-device", ua)
	}
	return preloadRequest{
		scope: scope, weakIdentity: device == "", token: token, user: user,
		ua: ua, client: client, prefix: prefix, origin: origin, selected: selected, generation: generation,
	}, true
}

func preloadHash(values ...string) string {
	return playback.PreloadHash(values...)
}

func (p *embyPreloader) deviceLocked(request preloadRequest) *preloadDevice {
	if !p.valid(request) {
		return nil
	}
	now := time.Now()
	playback.SweepPreloadDeviceMap(p.devices, now, preloadEvidenceTTL, func(value *preloadDevice, now time.Time, ttl time.Duration) bool {
		return now.Sub(value.seen) > ttl || value.generation != request.generation
	})
	device := p.devices[request.scope]
	if device == nil {
		if len(p.devices) >= preloadDeviceLimit {
			return nil
		}
		device = &preloadDevice{generation: request.generation}
		p.devices[request.scope] = device
	}
	if request.user != "" && device.user != "" && device.user != request.user {
		return nil
	}
	if request.user != "" {
		device.user = request.user
	}
	device.seen = now
	return device
}

func (p *embyPreloader) beginObservation(request *preloadRequest, kind string, report *preloadProgress) bool {
	if request.sequence == 0 {
		request.sequence = p.serial.Add(1)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	device := p.deviceLocked(*request)
	if device == nil {
		return false
	}
	if !request.weakIdentity && request.ua == device.controlUA && device.user != "" {
		p.uas.Lookup(preloadUAKey(*request, device), request.generation)
	}
	if kind == "detail" || kind == "playback" || kind == "episodes" || kind == "seasons" || request.pendingKind != "" {
		if request.sequence < device.controlStarted {
			return false
		}
		controlChanged := device.controlUA != "" && device.controlUA != request.ua || (device.client != "" && request.client != "" && device.client != request.client)
		if controlChanged {
			device.controlVersion++
			device.playerUA = ""
			device.pending, device.pendingID, device.pendingSelected = preloadPlaybackInfo{}, "", ""
			device.members, device.season = nil, ""
			device.memberItems = nil
			device.pendingLists = [2]*preloadPendingList{}
			device.episodeList, device.seasonList = nil, nil
			device.pendingTarget, device.pendingParent = preloadItem{}, ""
			device.pendingFirst = false
			device.detail.Path, device.detail.MediaSources, device.selected = "", nil, ""
			device.playing.Active = false
			device.playing.Epoch++
			p.options.Coordinator.CancelDetail(request.scope)
			p.options.Coordinator.CancelNext(request.scope)
		}
		device.controlUA, device.controlStarted = request.ua, request.sequence
		if request.client != "" {
			device.client = request.client
		}
	}
	request.controlVersion = device.controlVersion
	if request.pendingKind != "" {
		request.user = device.user
		device.pendingStarted[pendingListIndex(request.pendingKind)] = request.sequence
		return true
	}
	if kind == "detail" {
		if request.sequence < device.detailStarted {
			return false
		}
		selected, known := selectPreloadSource(device.detail, device.selected)
		selectionChanged := request.selected != "" && (!known || request.selected != selected.ID)
		if device.detailRequested != request.item || selectionChanged {
			p.options.Coordinator.CancelDetail(request.scope)
		}
		device.detailStarted, device.detailRequested = request.sequence, request.item
	} else if kind == "playback" {
		if request.sequence < device.playbackStarted {
			return false
		}
		device.playbackStarted, device.playbackRequested = request.sequence, request.item
	} else if kind == "seasons" {
		if request.sequence < device.seasonsStarted {
			return false
		}
		device.seasonsStarted = request.sequence
	} else if kind == "episodes" {
		if request.sequence < device.episodesStarted {
			return false
		}
		device.episodesStarted = request.sequence
	} else {
		if request.sequence < device.progressStarted {
			return false
		}
		// 报告正文沿原流程读取；已知播放先核对关联，未知播放仍保留入口围栏。
		invalidating := kind == "stop" || report != nil && (report.IsPaused != nil && *report.IsPaused || strings.EqualFold(report.PlayMethod, "Transcode"))
		if (kind == "stop" || kind == "progress") && device.playing.Item.ID != "" {
			if report == nil || !validPreloadID(report.ItemID) || !report.matchesPlayback(device.playing) {
				return false
			}
		}
		device.progressStarted = request.sequence
		if report != nil && validPreloadID(report.ItemID) && (kind == "stop" || kind == "progress") && invalidating {
			device.playing.Epoch++
			p.options.Coordinator.CancelNext(request.scope)
		}
		if kind == "stream" {
			p.options.Coordinator.TakeoverScope(request.scope)
		}
	}
	return true
}

func currentPreloadObservation(device *preloadDevice, request preloadRequest, item string) bool {
	if device == nil || device.detailRequested != item || request.controlVersion != device.controlVersion || !preloadControlMatches(device, request) {
		return false
	}
	if request.fromPlayback {
		if request.detailSequence != device.detailStarted || time.Since(device.detailAt) > preloadAssociationTTL {
			return false
		}
		if request.pendingKind != "" {
			return device.detailResponded == device.detailStarted && request.sequence == device.pendingStarted[pendingListIndex(request.pendingKind)]
		}
		if request.fromSeasons {
			return device.detailResponded == device.detailStarted && request.sequence == device.seasonsStarted
		}
		if request.fromEpisodes {
			return device.detailResponded == device.detailStarted && request.sequence == device.episodesStarted
		}
		// 同条目刷新在途仍可更新资料，提交时另行核对详情已响应。
		return device.detail.ID == item && (request.sequence == 0 || request.sequence == device.playbackStarted)
	}
	return request.sequence == device.detailStarted
}

func preloadControlMatches(device *preloadDevice, request preloadRequest) bool {
	return request.ua == device.controlUA && (request.client == "" || device.client == "" || request.client == device.client)
}

func (p *embyPreloader) observeDetail(request preloadRequest, item preloadItem) {
	if !request.fromPlayback {
		item = sequencePreloadItem(item, request.sequence)
	}
	p.mu.Lock()
	device := p.deviceLocked(request)
	if device == nil || device.user == "" || !currentPreloadObservation(device, request, item.ID) {
		p.mu.Unlock()
		return
	}
	if request.sequence < device.selectionInvalidated {
		item.UserData = nil
		item.userDataSequence = device.selectionInvalidated
	}
	watch := item.UserData
	changed := device.detail.ID != item.ID
	previous := device.detail
	previousSelected := device.selected
	oldSource, oldSourceOK := selectPreloadSource(previous, previousSelected)
	oldLink, oldLinkOK := selectPreloadLinkSource(previous, previousSelected)
	if !request.fromPlayback {
		device.detailAt = time.Now()
		device.detailResponded = request.sequence
	} else {
		// 补源响应只补资料，身份已在请求开始时核对当前完整控制版本。
		request.ua, request.client = device.controlUA, device.client
	}
	if changed {
		device.revision++
		device.selected = ""
		device.pendingTarget, device.pendingParent = preloadItem{}, ""
		device.pendingFirst = false
	}
	if !changed {
		if request.sequence < device.detailSourceSequence {
			previous.MediaSources = fillPreloadSources(previous.MediaSources, item.MediaSources, item.ID)
			item = mergePreloadItem(previous, item)
			request.selected = device.selected
		} else {
			item = mergePreloadItem(item, previous)
			item.MediaSources = fillPreloadSources(item.MediaSources, previous.MediaSources, item.ID)
		}
	}
	if changed || request.sequence > device.detailSourceSequence {
		device.detailSourceSequence = request.sequence
	}
	if device.pendingID == item.ID && device.pendingSequence == device.playbackStarted && time.Since(device.pendingAt) <= preloadAssociationTTL {
		if device.pendingSequence > device.detailSourceSequence {
			item.Path = ""
			item.MediaSources = fillPreloadSources(device.pending.MediaSources, item.MediaSources, item.ID)
			device.detailSourceSequence = device.pendingSequence
			if device.pendingSelected != "" {
				request.selected = device.pendingSelected
			}
		} else {
			item.MediaSources = fillPreloadSources(item.MediaSources, device.pending.MediaSources, item.ID)
		}
		if request.selected == "" {
			_, pendingSelected := selectPreloadSource(item, device.pendingSelected)
			if pendingSelected {
				request.selected = device.pendingSelected
			}
		}
	}
	if request.selected != "" {
		device.selected = request.selected
	}
	newSource, newSourceOK := selectPreloadSource(item, device.selected)
	sourceChanged := !changed && oldSourceOK && newSourceOK && oldSource.Path != "" && newSource.Path != "" && (oldSource.ID != newSource.ID || oldSource.Path != newSource.Path)
	selectionChanged := !changed && previousSelected != device.selected
	newLink, newLinkOK := selectPreloadLinkSource(item, device.selected)
	linkIDChanged := oldLinkOK && newLinkOK && oldLink.Path != "" && newLink.Path != "" &&
		oldLink.ID != "" && newLink.ID != "" && oldLink.ID != newLink.ID
	linkChanged := !changed && (pendingSourceChanged(previous, item, previousSelected, device.selected) || linkIDChanged)
	invalidate := changed || linkChanged || (!changed && oldLinkOK && !newLinkOK)
	if linkChanged || (selectionChanged && previousSelected != "") {
		device.revision++
	}
	playInvalid := !changed && device.playing.Active && device.playing.Item.ID == item.ID && (sourceChanged || (selectionChanged && previousSelected != "") || (oldSourceOK && !newSourceOK))
	if playInvalid {
		device.playing.Active = false
		device.playing.Epoch++
	}
	if !request.fromPlayback && item.Type == "Season" && watch != nil && watch.Played != nil && *watch.Played {
		series := item.SeriesID
		if series == "" {
			series = item.ParentID
		}
		season := item
		season.UserData = watch
		list := &preloadEpisodeList{series: series, items: []preloadItem{season}, at: time.Now(), sequence: request.sequence}
		invalidate = device.observeSeasonSelection(list, item) || invalidate
	}
	item.sourceSequence = device.detailSourceSequence
	device.detail = item
	metadata := &preloadPendingList{items: []preloadItem{item}}
	device.mergePreloadMetadata(metadata)
	request.user = device.user
	request.selected = device.selected
	ua := p.preloadPlayerUA(request, device)
	revision := device.revision
	members := device.members
	if device.season != item.ID || time.Since(device.membersAt) > preloadAssociationTTL {
		members = nil
	}
	if playInvalid {
		p.options.Coordinator.CancelScope(request.scope)
	} else if invalidate {
		p.options.Coordinator.CancelDetail(request.scope)
	}
	detailReady := device.detailResponded == device.detailStarted
	p.mu.Unlock()
	enriched := request.enriched || (!changed && (selectionChanged || preloadHashSources(item.MediaSources) != preloadHashSources(previous.MediaSources)))
	if !detailReady || ua == "" || (item.Type != "Movie" && item.Type != "Episode" && item.Type != "Series" && item.Type != "Season") {
		return
	}
	p.submit(request, item, ua, revision, playback.PreloadDetail, "", members, enriched)
}

func (p *embyPreloader) invalidateDetail(request preloadRequest, permission bool) {
	p.mu.Lock()
	device := p.devices[request.scope]
	if device == nil || (request.user != "" && device.user != "" && request.user != device.user) || (request.sequence != 0 && !currentPreloadObservation(device, request, request.item)) {
		p.mu.Unlock()
		return
	}
	device.detail, device.pending = preloadItem{}, preloadPlaybackInfo{}
	device.pendingID, device.pendingSelected, device.selected = "", "", ""
	device.revision++
	if permission {
		device.episodeList, device.seasonList = nil, nil
		if device.playbackRequested == request.item {
			device.playbackStarted = max(device.playbackStarted, request.sequence)
		}
		// 保留其它候选；同条目的旧列表响应不能恢复被拒绝的来源。
		metadata := &preloadPendingList{items: []preloadItem{{
			ID: request.item, PlayAccess: "None", sourceSequence: request.sequence,
			MediaSources: []preloadSource{},
		}}}
		device.mergePreloadMetadata(metadata)
		device.playing.Active = false
		device.playing.Epoch++
	}
	if permission {
		p.options.Coordinator.CancelScope(request.scope)
	} else {
		p.options.Coordinator.CancelDetail(request.scope)
	}
	p.mu.Unlock()
}

func preloadUAKey(request preloadRequest, device *preloadDevice) string {
	if request.weakIdentity {
		return ""
	}
	return preloadHash(request.scope, device.user, device.client, device.controlUA, "emby-force-direct")
}

func (p *embyPreloader) preloadPlayerUA(request preloadRequest, device *preloadDevice) string {
	if !request.weakIdentity {
		if ua := p.uas.Lookup(preloadUAKey(request, device), request.generation); ua != "" {
			return ua
		}
	}
	return device.controlUA
}

func (p *embyPreloader) observePlayback(request preloadRequest, info preloadPlaybackInfo) {
	info.MediaSources = sequencePreloadItem(preloadItem{MediaSources: info.MediaSources}, request.sequence).MediaSources
	p.mu.Lock()
	device := p.deviceLocked(request)
	if device == nil || request.sequence != device.playbackStarted || request.controlVersion != device.controlVersion || !preloadControlMatches(device, request) {
		p.mu.Unlock()
		return
	}
	device.pendingID, device.pending, device.pendingAt, device.pendingSelected = request.item, info, time.Now(), request.selected
	device.pendingSequence = request.sequence
	if current := device.playing; current.Active && current.Item.ID == request.item && device.detail.ID != request.item {
		source, known := selectPreloadSource(actualPreloadItem(device, request), request.selected)
		if !known || source.ID != current.Source.ID || source.Path != current.Source.Path {
			device.playing.Active = false
			device.playing.Epoch++
			p.options.Coordinator.CancelNext(request.scope)
		}
	}
	if (device.detail.Type == "Series" || device.detail.Type == "Season") && device.pendingParent == device.detail.ID && device.pendingTarget.ID == request.item && device.detailRequested == device.detail.ID && time.Since(device.detailAt) <= preloadAssociationTTL {
		old := device.pendingTarget
		previousSelected := device.pendingTargetSelected
		nextSelected := previousSelected
		current := old
		if request.sequence >= old.sourceSequence {
			nextSelected = request.selected
			current.Path = ""
			current.metadataAt = device.pendingAt
			current.sourceSequence = request.sequence
			additions := old.MediaSources
			if time.Since(old.metadataAt) > preloadAssociationTTL {
				additions = nil
			}
			current.MediaSources = fillPreloadSources(info.MediaSources, additions, current.ID)
		} else {
			current.MediaSources = fillPreloadSources(old.MediaSources, info.MediaSources, current.ID)
		}
		if pendingSourceChanged(old, current, previousSelected, nextSelected) {
			device.revision++
			p.options.Coordinator.CancelDetail(request.scope)
		}
		device.pendingTarget, device.pendingTargetSelected = current, nextSelected
		if time.Since(current.metadataAt) <= preloadAssociationTTL {
			metadata := &preloadPendingList{items: []preloadItem{current}}
			device.mergePreloadMetadata(metadata)
		}
		parent := device.detail
		request.item, request.selected, request.detailSequence = parent.ID, "", device.detailStarted
		request.fromPlayback, request.enriched = true, true
		detailReady := device.detailResponded == device.detailStarted
		p.mu.Unlock()
		if detailReady {
			p.observeDetail(request, parent)
		}
		return
	}
	if device.detail.ID != request.item || device.detailRequested != request.item || time.Since(device.detailAt) > preloadAssociationTTL {
		p.mu.Unlock()
		return
	}
	item := device.detail
	request.detailSequence = device.detailStarted
	if request.sequence < device.detailSourceSequence {
		item.MediaSources = fillPreloadSources(item.MediaSources, info.MediaSources, item.ID)
		request.selected = device.selected
	} else {
		item.Path = ""
		item.MediaSources = fillPreloadSources(info.MediaSources, item.MediaSources, item.ID)
	}
	p.mu.Unlock()
	request.fromPlayback = true
	p.observeDetail(request, item)
}

func (p *embyPreloader) observeStream(request preloadRequest) {
	p.observeActualPlayback(request, request.session, true)
}

func actualPreloadItem(device *preloadDevice, request preloadRequest) preloadItem {
	item := preloadItem{ID: request.item}
	if device.playing.Item.ID == request.item && device.playing.Active {
		item = device.playing.Item
	}
	if device.detail.ID == request.item {
		item = device.detail
	}
	if device.pendingID == request.item && device.pendingSequence == device.playbackStarted && time.Since(device.pendingAt) <= preloadAssociationTTL {
		if device.detail.ID != request.item || device.pendingSequence >= device.detailResponded {
			item.MediaSources = fillPreloadSources(device.pending.MediaSources, item.MediaSources, item.ID)
		} else {
			item.MediaSources = fillPreloadSources(item.MediaSources, device.pending.MediaSources, item.ID)
		}
	}
	return item
}

func (p *embyPreloader) observeActualPlayback(request preloadRequest, session string, stream bool) {
	p.mu.Lock()
	device := p.deviceLocked(request)
	if device == nil || request.sequence != device.progressStarted || request.sequence < device.controlStarted {
		p.mu.Unlock()
		return
	}
	item := actualPreloadItem(device, request)
	source, ok := selectPreloadSource(item, request.selected)
	ua := ""
	if stream {
		ua = request.ua
	} else if current := device.playing; current.Active && current.Item.ID == request.item && current.Source.ID == source.ID && current.Source.Path == source.Path && (current.UASession == "" || session == "" || current.UASession == session) {
		ua = current.UA
	}
	p.mu.Unlock()
	if !ok || stream && ua == "" || !playback.ValidExternalURL(source.Path) {
		return
	}
	identity := ""
	if ua != "" {
		var supported bool
		identity, _, supported = p.options.Resolve(source.Path, ua, true)
		if !supported {
			return
		}
	}
	p.mu.Lock()
	device = p.devices[request.scope]
	if !p.valid(request) || device == nil || device.generation != request.generation || request.sequence != device.progressStarted || request.sequence < device.controlStarted {
		p.mu.Unlock()
		return
	}
	item = actualPreloadItem(device, request)
	fresh, valid := selectPreloadSource(item, request.selected)
	if !valid || fresh.ID != source.ID || fresh.Path != source.Path {
		p.mu.Unlock()
		return
	}
	if !stream {
		p.options.Coordinator.TakeoverScope(request.scope)
	}
	current := device.playing
	if !stream && session == "" && ua != "" {
		session = current.UASession
	}
	sameSource := current.Active && current.Item.ID == request.item && current.Source.ID == source.ID && current.Source.Path == source.Path
	previousSession := current.Session
	changed := !current.Active || current.Item.ID != request.item || current.Source.ID != source.ID || current.Source.Path != source.Path || (current.Session != "" && session != "" && current.Session != session) || (stream && device.playerUA != ua)
	if changed {
		current = preloadPlaying{Epoch: current.Epoch + 1}
	}
	learned := false
	if stream {
		device.playerUA = ua
		if device.controlUA != "" && time.Since(device.detailAt) <= preloadAssociationTTL {
			learned = p.uas.Remember(preloadUAKey(request, device), ua, request.generation)
		}
	}
	current.Item, current.Source, current.Active, current.Paused = item, source, true, false
	current.UA = ua
	if stream {
		current.UASession = session
		if sameSource {
			// 同源 Range 不能替换已确认的开始会话，待匹配的开始报告关联实际 UA。
			current.Session = previousSession
		}
	} else if ua != "" && session != "" {
		current.UASession = session
	}
	if session != "" && (!stream || current.Session == "") {
		current.Session = session
	}
	device.playing = current
	if changed {
		device.invalidatePreloadSelection(request.sequence)
		p.options.Coordinator.TakeoverNext(request.scope)
	}
	p.options.Coordinator.Takeover(identity)
	p.mu.Unlock()
	if learned && helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("已更新预加载使用的播放 UA，入口=Emby，scope=%s", request.scope[:12])
	}
}

func (progress preloadProgress) matchesPlayback(current preloadPlaying) bool {
	session := current.Session
	if current.UA != "" && current.UASession != "" {
		session = current.UASession
	}
	return current.Item.ID == "" || progress.ItemID == current.Item.ID &&
		(progress.MediaSourceID == "" || current.Source.ID == "" || progress.MediaSourceID == current.Source.ID) &&
		(progress.PlaySessionID == "" || session == "" || progress.PlaySessionID == session)
}

func (p *embyPreloader) observeProgress(request preloadRequest, progress preloadProgress, kind string) {
	if !validPreloadID(progress.ItemID) {
		return
	}
	denied := strings.Contains(progress.MediaSourceID, MediaSourceIdSegment) || strings.EqualFold(progress.PlayMethod, "Transcode")
	if kind == "start" && !denied && (progress.IsPaused == nil || !*progress.IsPaused) {
		request.item, request.selected = progress.ItemID, progress.MediaSourceID
		p.observeActualPlayback(request, progress.PlaySessionID, false)
		return
	}
	p.mu.Lock()
	device := p.deviceLocked(request)
	if device == nil || request.sequence != device.progressStarted {
		p.mu.Unlock()
		return
	}
	if kind == "stop" && !progress.matchesPlayback(device.playing) {
		p.mu.Unlock()
		return
	}
	if kind == "stop" {
		device.invalidatePreloadSelection(request.sequence)
	}
	if denied && (device.detail.ID == progress.ItemID || device.playing.Item.ID == progress.ItemID) && (device.playing.Session == "" || progress.PlaySessionID == "" || device.playing.Session == progress.PlaySessionID) {
		device.playing.Active = false
		device.playing.Epoch++
		if device.detail.ID == progress.ItemID {
			device.detail, device.pending = preloadItem{}, preloadPlaybackInfo{}
			device.pendingID, device.pendingSelected, device.selected = "", "", ""
			device.revision++
		}
		p.options.Coordinator.CancelScope(request.scope)
		p.mu.Unlock()
		return
	}
	if kind == "stop" || denied || (progress.IsPaused != nil && *progress.IsPaused) {
		if device.playing.Item.ID != progress.ItemID || (progress.PlaySessionID != "" && device.playing.Session != "" && progress.PlaySessionID != device.playing.Session) || (!denied && progress.MediaSourceID != "" && device.playing.Source.ID != progress.MediaSourceID) {
			p.options.Coordinator.CancelNext(request.scope)
			p.mu.Unlock()
			return
		}
		device.playing.Active = kind != "stop" && !denied && device.playing.Active
		device.playing.Paused = true
		device.playing.Epoch++
		p.options.Coordinator.CancelScope(request.scope)
		p.mu.Unlock()
		return
	}
	current := device.playing
	if !current.Active || current.Item.ID != progress.ItemID || (progress.MediaSourceID != "" && progress.MediaSourceID != current.Source.ID) || (current.Session != "" && progress.PlaySessionID != "" && current.Session != progress.PlaySessionID) ||
		current.UASession != "" && (current.Session != "" && current.UASession != current.Session || progress.PlaySessionID != "" && current.UASession != progress.PlaySessionID) ||
		progress.IsPaused == nil || *progress.IsPaused || device.user == "" {
		p.options.Coordinator.CancelNext(request.scope)
		p.mu.Unlock()
		return
	}
	if current.Session == "" && progress.PlaySessionID != "" {
		current.Session = progress.PlaySessionID
	}
	if current.UA != "" && current.UASession == "" && progress.PlaySessionID != "" {
		current.UASession = progress.PlaySessionID
	}
	current.PositionTicks = progress.PositionTicks
	current.Paused = false
	current.RunTimeTicks = progress.RunTimeTicks
	current.NextID = ""
	for index, queued := range progress.NowPlayingQueue {
		if queued.ID == current.Item.ID && index+1 < len(progress.NowPlayingQueue) && validPreloadID(progress.NowPlayingQueue[index+1].ID) {
			current.NextID = progress.NowPlayingQueue[index+1].ID
			break
		}
	}
	device.playing = current
	request.user = device.user
	request.selected = current.Source.ID
	ua := current.UA
	p.mu.Unlock()
	if ua == "" || (current.Item.Type != "" && current.Item.Type != "Episode" && !(current.Item.Type == "Movie" && current.Item.PartCount > 1) && !(current.Item.Type == "Video" && current.Item.ParentID != "")) {
		p.cancelNext(request, current.Epoch)
		return
	}
	duration := current.Source.RunTimeTicks
	if duration <= 0 {
		duration = current.RunTimeTicks
	}
	if duration <= 0 && len(current.Item.MediaSources) == 1 {
		duration = current.Item.RunTimeTicks
	}
	if !playback.ShouldPreloadNext(preloadTicks(duration), preloadTicks(current.PositionTicks)) || current.PositionTicks < 0 {
		p.cancelNext(request, current.Epoch)
		return
	}
	association := strconv.FormatUint(current.Epoch, 10) + ":" + current.Session + ":" + current.Source.ID
	p.submit(request, current.Item, ua, current.Epoch, playback.PreloadNext, association, nil, false, current.NextID)
}

func (p *embyPreloader) cancelNext(request preloadRequest, epoch uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	device := p.devices[request.scope]
	if device != nil && request.sequence == device.progressStarted && device.playing.Epoch == epoch {
		p.options.Coordinator.CancelNext(request.scope)
	}
}

func preloadTicks(ticks int64) time.Duration {
	return playback.PreloadTicksToDuration(ticks, 0)
}

func mergePreloadDisplay(value, old preloadItem) preloadItem {
	if value.Name == nil || value.Name == "" {
		value.Name = old.Name
	}
	if value.SeriesName == nil || value.SeriesName == "" {
		value.SeriesName = old.SeriesName
	}
	if value.IndexNumber == nil {
		value.IndexNumber = old.IndexNumber
	}
	if value.ParentIndexNumber == nil {
		value.ParentIndexNumber = old.ParentIndexNumber
	}
	return value
}

func mergePreloadItem(value, old preloadItem) preloadItem {
	value = mergePreloadDisplay(value, old)
	if value.metadataAt.IsZero() {
		value.metadataAt = old.metadataAt
	}
	if value.Type == "" {
		value.Type = old.Type
	}
	if value.MediaSources == nil && (value.Path == "" || old.pathSequence > value.pathSequence) {
		value.Path = old.Path
		value.pathSequence = old.pathSequence
	}
	if value.SeriesID == "" {
		value.SeriesID = old.SeriesID
	}
	if value.SeasonID == "" {
		value.SeasonID = old.SeasonID
	}
	if value.ParentID == "" {
		value.ParentID = old.ParentID
	}
	if old.userDataSequence > value.userDataSequence || value.UserData == nil && old.userDataSequence == value.userDataSequence {
		value.UserData = old.UserData
		value.userDataSequence = old.userDataSequence
	}
	if value.fetchedKey == "" {
		value.fetchedKey = old.fetchedKey
	}
	if value.PartCount == 0 {
		value.PartCount = old.PartCount
	}
	if value.RunTimeTicks == 0 {
		value.RunTimeTicks = old.RunTimeTicks
	}
	if value.MediaSources == nil {
		value.MediaSources = old.MediaSources
	}
	return value
}

func mergePreloadSources(current, additions []preloadSource, itemID string) []preloadSource {
	result := append([]preloadSource(nil), current...)
	for _, source := range additions {
		if source.ItemID != "" && source.ItemID != itemID || !eligiblePreloadSource(source) {
			continue
		}
		found := false
		for index, existing := range result {
			if existing.ID == source.ID {
				if existing.Path == "" || source.pathSequence > existing.pathSequence {
					existing.Path = source.Path
					existing.pathSequence = source.pathSequence
				}
				if existing.RunTimeTicks == 0 {
					existing.RunTimeTicks = source.RunTimeTicks
				}
				if existing.Container == "" {
					existing.Container = source.Container
				}
				if len(existing.MediaStreams) == 0 {
					existing.MediaStreams = source.MediaStreams
				}
				if existing.SupportsDirectPlay == nil {
					existing.SupportsDirectPlay = source.SupportsDirectPlay
				}
				if existing.SupportsDirectStream == nil {
					existing.SupportsDirectStream = source.SupportsDirectStream
				}
				result[index], found = existing, true
				break
			}
		}
		if !found {
			result = append(result, source)
		}
	}
	return result
}

// 源成员沿用当前清单；地址按真实响应顺序合并，其余字段只补缺。
func fillPreloadSources(current, additions []preloadSource, itemID string) []preloadSource {
	if current == nil {
		return slices.Clone(additions)
	}
	if len(current) == 0 {
		return current
	}
	result := mergePreloadSources(current, additions, itemID)
	return result[:len(current)]
}

func preloadHashSources(sources []preloadSource) string {
	data, _ := json.Marshal(sources)
	return preloadHash(string(data))
}

func validPreloadItem(value preloadItem) bool {
	return validPreloadID(value.ID) && !strings.EqualFold(value.PlayAccess, "None") && !value.IsLive && !value.IsInfiniteStream && (!value.IsFolder || value.Type == "Series" || value.Type == "Season") && (value.Type == "Movie" || value.Type == "Episode" || value.Type == "Series" || value.Type == "Season" || value.Type == "Video") && len(value.MediaSources) <= 32 && len(value.Path) <= 16<<10
}

func validPreloadSources(sources []preloadSource, item string) bool {
	if len(sources) == 0 || len(sources) > 32 {
		return false
	}
	seen := make(map[string]bool, len(sources))
	for _, source := range sources {
		if source.ID == "" || len(source.ID) > 256 || seen[source.ID] || (source.ItemID != "" && source.ItemID != item) || len(source.Path) > 16<<10 || len(source.Container) > 64 || len(source.MediaStreams) > 128 {
			return false
		}
		for _, stream := range source.MediaStreams {
			if len(stream.Type) > 64 || len(stream.Codec) > 64 {
				return false
			}
		}
		seen[source.ID] = true
	}
	return true
}

func selectPreloadSource(item preloadItem, selected string) (preloadSource, bool) {
	if !validPreloadSources(item.MediaSources, item.ID) {
		return preloadSource{}, false
	}
	for _, source := range item.MediaSources {
		if selected != "" && source.ID == selected && eligiblePreloadSource(source) {
			return source, true
		}
	}
	if selected == "" {
		var eligible preloadSource
		count := 0
		for _, source := range item.MediaSources {
			if eligiblePreloadSource(source) {
				eligible, count = source, count+1
			}
		}
		if count == 1 {
			return eligible, true
		}
	}
	return preloadSource{}, false
}

func eligiblePreloadSource(source preloadSource) bool {
	denied := source.SupportsDirectPlay != nil && !*source.SupportsDirectPlay && source.SupportsDirectStream != nil && !*source.SupportsDirectStream
	return !denied && !source.IsInfiniteStream && !strings.Contains(source.ID, MediaSourceIdSegment)
}

type preloadRequestBody struct {
	io.ReadCloser
	data       bytes.Buffer
	complete   bool
	overflow   bool
	failed     bool
	onComplete func([]byte)
}

func (b *preloadRequestBody) Read(value []byte) (int, error) {
	n, err := b.ReadCloser.Read(value)
	b.failed = b.failed || err != nil && err != io.EOF
	if !b.overflow && !b.failed {
		if b.data.Len()+n > 64<<10 {
			b.overflow = true
			b.data.Reset()
		} else {
			_, _ = b.data.Write(value[:n])
		}
	}
	if err == io.EOF && !b.complete {
		b.complete = true
		if b.onComplete != nil && !b.overflow && !b.failed {
			b.onComplete(b.data.Bytes())
		}
	}
	return n, err
}

type preloadResponseWriter struct {
	gin.ResponseWriter
	capture  bool
	data     bytes.Buffer
	overflow bool
	failed   bool
}

func (w *preloadResponseWriter) Write(value []byte) (int, error) {
	n, err := w.ResponseWriter.Write(value)
	w.failed = w.failed || err != nil
	if w.capture && !w.overflow {
		if w.data.Len()+n > preloadBodyLimit {
			w.overflow = true
			w.data.Reset()
		} else {
			_, _ = w.data.Write(value[:n])
		}
	}
	return n, err
}

func (w *preloadResponseWriter) WriteString(value string) (int, error) { return w.Write([]byte(value)) }

func preloadItemTitle(item preloadItem) string {
	title, _ := item.Name.(string)
	series, _ := item.SeriesName.(string)
	season, hasSeason := preloadIndex(item.ParentIndexNumber)
	episode, hasEpisode := preloadIndex(item.IndexNumber)
	return playback.FormatPreloadTitle(title, series, season, episode, item.Type == "Episode" && hasSeason && hasEpisode)
}
