# 飞牛影视反代 API

> 职责：定义飞牛影视反代的配置 API、运行状态、兼容与原生播放接管／回退、兼容条目时长校正、预加载观察与来源缓存契约。
>
> 权威范围：本文档维护接口契约、接管判定与跨模块不变量；部署、证书与端口运维见 [飞牛影视反代运维](../operations/fnos-proxy.md)，持久化表结构见 [`fnos_proxy_configs`](database-schema.md#fnos_proxy_configs)，预加载通用预算、排队与重试见 [播放直链与预加载](../architecture/playback-and-preload.md#strm-播放链接预加载)。
>
> 修改时机：修改配置字段、运行状态、鉴权、接管路由、来源缓存、预加载观察或内部转交规则时同步更新本文档。
>
> 相关代码：`backend/internal/web/controllers/{fnos_proxy,download_proxy}.go`、`backend/internal/web/requests/fnos_proxy.go`、`backend/internal/models/fnos_proxy_config.go`、`backend/internal/proxy/{fnos,emby302,http,playback}/`、`backend/internal/app/proxies.go`、`backend/internal/backup/`、`frontend/src/api/fnosProxy.ts`、`frontend/src/components/media-library/FnosProxySettings.vue`。

## 管理入口和鉴权

主站提供以下配置接口，统一使用 QMediaSync 管理 API 认证与浏览器写入保护（不接受飞牛登录态替代），独立飞牛反代端口不挂载主站管理 API：

```http
GET /api/setting/fnos-proxy
POST /api/setting/fnos-proxy
Content-Type: application/json
```

- `GET` 允许浏览器会话（JWT Cookie）或 API Key 访问，仅读取当前配置与进程运行状态，不主动创建默认记录。
- `POST` 叠加 `RequireSessionAuthMiddleware`，仅允许浏览器登录会话写入并受 CSRF 校验保护（API Key 调用返回 `403 / FORBIDDEN`，见 [认证与浏览器会话](../architecture/authentication-sessions.md)）。
- `POST` 先原子保存单实例配置再调用服务 `Apply`，返回 `data.config` 与实际 `data.runtime`（普通保存无需重启 QMediaSync）；`GET` 与成功 `POST` 均返回 `Cache-Control: no-store, private`。

## 保存字段

```json
{
  "enabled": true,
  "fnos_url": "http://fnos-video:8005",
  "path_mappings": [
    { "fnos_root": "/vol1/media/strm", "local_root": "/media/strm" }
  ]
}
```

|字段|语义与校验|
|---|---|
|`enabled`|默认 `false`；关闭时不启动飞牛监听器或专用后台任务，但仍校验保留的非空 `fnos_url` 与映射|
|`fnos_url`|飞牛影视根地址；启用时必填 HTTP(S) 地址，禁止账号密码、路径、查询参数或 Fragment；保存时去首尾空白与末尾 `/`，拒绝指向本反代或主站/Emby302 的回环配置|
|`path_mappings`|全量替换数组，最多 `64` 条（`[]` 清空；不含 `sync_path_id`，不关联 Emby 删除权限）；损坏的已有映射 JSON 报错而不按默认值覆盖|
|`path_mappings[].fnos_root`|飞牛实际看到的 STRM 绝对根目录（支持 POSIX、Windows 盘符与 UNC 路径；按路径组件匹配而非字符串前缀；禁止重复或重叠）|
|`path_mappings[].local_root`|QMediaSync 运行系统可访问的绝对根目录（Docker 中为容器内路径；禁 `.`、`..` 或控制字符）|

- 保存接口为整份全量提交（布尔 `false` 与 `[]` 须实际入库）；请求体限 **`128 KiB`**（超限返回 HTTP `413`，不影响视频流）。
- 监听器固定使用 HTTP **`9005`**、HTTPS **`9006`**（不可自定义端口、HTTPS 开关或证书字段）；启动与保存共用保留端口校验，绝不占用主站或 Emby302 已配置端口。

## 响应与运行状态

遵循 [API 响应包络](api-response.md)，保存成功为 HTTP `200`：

```json
{
  "status": 200,
  "message": "飞牛影视反代配置已保存并生效",
  "data": {
    "config": {
      "enabled": true,
      "fnos_url": "http://fnos-video:8005",
      "path_mappings": []
    },
    "runtime": {
      "running": true,
      "listen_port": 9005,
      "https_enabled": false,
      "https_port": 0,
      "restart_required": false,
      "last_error": ""
    }
  }
}
```

|运行字段|含义|
|---|---|
|`running`|当前实例 HTTP 已运行（不是启用开关；HTTPS 单独失败时仍可为 `true`）|
|`listen_port` / `https_port`|实际提供的 HTTP / HTTPS 端口；未监听时为 `0`|
|`https_enabled`|是否实际提供 HTTPS（不可由证书文件存在或页面协议推断）|
|`restart_required`|已保存配置与当前运行实例是否不一致（前端提示「未应用／再次保存」，非普通保存需重启标志）|
|`last_error`|脱敏的实例启动或运行错误（不含凭据、私钥和证书内容）|

- **保存与应用分离**：绑定/字段校验错返回 `400`；DB 读写失败返回 `500`（不改变运行服务）。DB 提交成功但 `Apply` 失败仍返回 `200` + 已保存 `config`、真实 `runtime` 与顶层 `warnings`（「已保存但未完全应用」）。新实例校验与传输构造先于停止旧实例（进入切换后失败不自动回退旧配置，需结合 `restart_required`/`last_error` 修正重试）。
- **监听器与热重载**：启用后固定监听 HTTP `9005`，当主站证书和私钥两文件均存在时自动尝试监听 HTTPS `9006`。证书无效或 HTTPS 绑定失败时保持 HTTP 运行并在 `last_error` 报告（仅 HTTP 绑定失败使飞牛模块停止；均不影响主站与 Emby302）。同健康配置重复保存不重建实例；启停、上游或映射变化仅重建飞牛模块、中断本模块流/WS 并清空来源缓存。已开启 `9006` 监听时替换磁盘 `server.crt`/`server.key` 经共享 `proxyhttp.CertReloader` 自动热重载（仅从纯 HTTP 首次新增证书启用 HTTPS 时需重启）。`Apply` 受数据库恢复维护门禁约束。

## 播放接管与回退

除下表接管入口与兼容条目时长校正外，普通页面、API、图片、字幕内容、非 STRM 视频和 WebSocket 升级连接均原样透传（原生网页接管适配飞牛影视 0.9.8 / 服务版本 0.8.43 已知响应）：

|入口|行为|
|---|---|
|`[/emby]/Items/{id}/PlaybackInfo` GET／POST|仅改写已经安全定位并解析成功的 STRM 媒体源，保留其余媒体源和未知字段；成功改写后强制设置 `Cache-Control: no-store, private`|
|`[/emby]/Videos/{id}/stream`、`original` 及兼容后缀|核验当前用户和准确 `MediaSourceId` 后尝试接管|
|`master.m3u8`|仅接管已确认的目标 STRM，不劫持所有 HLS|
|`[/emby]/Items/{id}/Download`、`File` GET／HEAD|沿用权限、媒体源和路径核验，并额外尊重用户的 `EnableContentDownloading=false` 禁止下载策略|
|`POST /v/api/v1/stream`|原生请求先交飞牛验签授权；确认本次 STRM 源后内部取链或复用第三方预加载缓存改写直接播放 URL|

### 兼容协议检验、外挂字幕与内部转交

- **路由前缀与 ID 保留**：已知兼容路由（含 `/Shows/{id}/Seasons`、`/Shows/{id}/Episodes`）规范化 `/emby` 前缀并保留查询参数（不给所有原生 API 与静态资源加前缀）。飞牛 0.9.8 中 `ItemID` 与 `MediaSourceId` 可能不同：GET `PlaybackInfo` 与取流保留客户端准确 `MediaSourceId`；条目查询 `200` 空对象不视为授权成功；POST `PlaybackInfo` 落入 SPA 返回 HTML 时保留原响应，不改 GET 重试也不合成播放信息。
- **回退条件与请求检查**：当前用户被禁用、禁播或强制远程转码时不改写直放能力并交回上游。GET/POST `PlaybackInfo` 与取流入口均检查查询参数 `PlayMethod=Transcode`、`static=false`、`EnableDirectPlay`、`EnableDirectStream`（忽略大小写；出现 `false`、空值、非法值、重复或大小写冲突时一律保留上游响应与转码能力）。POST `PlaybackInfo` 额外复用有界原始体缓冲检查顶层同名 JSON 字段（非布尔、重复或非空白非唯一 JSON 对象均透传，不改动发往飞牛的字节或未知字段）。成功改写后强制 `Cache-Control: no-store, private`，回退保持上游缓存头。
- **外挂字幕补齐**：成功接管的 STRM 源缺少 `DeliveryUrl` 且有唯一有效 Token 与 32 位非负整数索引时，补齐 `/Videos/{itemID}/{sourceID}/Subtitles/{index}/0/Stream.{format}?api_key=...`（设 `DeliveryMethod=External`、`SupportsExternalStream=true` 与匹配格式文本标记；支持 `srt`/SubRip、`ass`/`ssa`、`vtt`/WebVTT、`sup`/PGS，其中 `sup` 不标文本）。已有非空地址、内嵌字幕、未知格式或未接管源保留原值；字幕内容仍由飞牛提供，不新增字幕代理。
- **STRM 安全定位与本地读取**：已授权第三方 HTTP(S) 源可直接使用。需读取本地 `.strm` 时 `path_mappings` 优先，其次仅读已知 `SyncPath` 输出根中同绝对路径或唯一可信身份候选（复用已存原始组件与 115 字面分隔符；不增加 SQL/网盘请求、禁仅凭同名/路径相似猜测）。Windows 下合法正斜杠/混合分隔符路径先校验原始组件，并在既无身份条件或无身份候选时兜底规范化临时副本直接定位（不改变既有成功顺序，且读取错误或身份冲突不重试其他位置）。受限打开防穿越与符号链接逃逸、上限 **`64 KiB`** 核对前后文件身份。STRM 单行 HTTP(S) URL 可去一层成对 `"..."`、`'` 或 `` ` `` 包裹（不匹配/嵌套/多地址均拒绝）。
- **内部取链转交与代理**：确认归属本实例的 STRM 清除飞牛认证头与 Cookie 后，内部转交既有 `/115/url/...`、`/115/newurl`、`/baidupan/url/...`、`/openlist/url`（保留 UA、取链缓存与多端决策；传播请求 `context` 以支持取消/超限中止 OpenList 重试与百度缓存锁等待，百度取消不回填缓存；相对 `/proxy-115` 复用原安全校验）。主站保持 GET 路由而 `backend/internal/app/proxies.go` 为飞牛内部转交单独分发 GET/HEAD 至共享 `controllers.Proxy115`（转交前仅短校验恢复维护许可并立即释放，不持覆盖整个视频流的 DB 维护锁；契约见 [下载代理](../architecture/authentication-sessions.md#api-key路由权限分层可信代理与下载代理)）。115 缓存 HEAD 检查亦继承请求 `context`，取消不删除有效缓存（见 [115 STRM 直链解析](../architecture/playback-and-preload.md#115-strm-直链解析)）。第三方 HTTP(S) 源优先复用规范化源 URL + 完整 UA 预加载缓存（同键后台已启动仅等 10s 原预算剩余时间）；命中实际改写跳转或直链时记录 `INFO`（脱敏边界见 [日志行为与脱敏](../operations/configuration.md#日志行为与脱敏)）。

### 兼容条目时长

- `GET [/emby]/Items/{id}`、`/Users/{uid}/Items/{id}`、`/Items`、`/Users/{uid}/Items`、`/Shows/{series}/Episodes` 的 `200` JSON 响应，读取与解压各限 **`2 MiB`**、列表最多 **`256`** 项、回源与读取共用 **`30s`** 元数据期限。
- 仅在电影/单集含唯一合法 STRM 源且该源已有非空视频编码与正整数 `RunTimeTicks`（不超过 24 小时）时对齐条目级 `RunTimeTicks`（独立于预加载开关；保留媒体源、大整数精度与列表顺序；成功移除旧压缩/校验头并设 `no-store, private`）。未探测占位时长、多源、父级、HTML、空对象、超限或原生时长接口原样保留。

### 原生网页播放

- **`POST /v/api/v1/stream`**：原样透传请求体、原生 `Authorization` 与 `authx` 签名（禁自造签名或代登录），回源+读体+内部取链共用 **`30s`** 超时。仅处理 HTTP `200` 且 `code=0` 的 JSON 响应。
- **识别条件**：`file_stream` 有 GUID/`.strm` 路径/`type=1`/`can_play=1`/无 `play_error`、`video_stream.media_guid` 匹配且为视频、`cloud_storage_info` 为未禁用的 STRM 来源（`cloud_storage_type=9001`）。仅处理 `direct_link_qualities[]` 中非 M3U8 且与本次已授权源一致的 URL。
- **取链与改写**：归属本实例经内部 GET 读取重定向（仅采纳 HTTP(S) 或确切 `/proxy-115`，优先用响应中唯一合法播放 UA 缺省取入站 UA）；第三方 HTTP(S) 源命中规范化源 URL + 完整 UA 共享预加载缓存（同键在途仅等 10s 原预算剩余时间，未命中不前台新建解析且原响应保持字节不变，有效播放 UA 仍可按可靠身份关联学习）。改写仅替换 `direct_link_qualities[].url`（保留字幕/转码选项/未知字段、禁公共缓存、移去失效压缩/校验头；超 `2 MiB`、停服或恢复维护期间不改写）。
- **进度与零时长限制**：`POST /v/api/v1/play/record` 与 `/play/info` 原样透传；飞牛网页对 `duration=0` 媒资会以 `min(ts, item.duration)` 归零恢复位置，生产反代不改写进度/时长或注入脚本。

### 兼容列表查询（飞牛 0.9.8 实机约束）

```text
/Users/{userID}/Items?ParentId={libraryID}&Fields=Path,MediaSources&Limit=20&StartIndex=0
/Shows/{seriesID}/Seasons?UserId={userID}&Fields=Path,MediaSources&Limit=20&StartIndex=0
/Shows/{seriesID}/Episodes?UserId={userID}&SeasonId={seasonID}&Fields=Path,MediaSources&Limit=20&StartIndex=0
```

- 必须传 `ParentId`、非空 `Fields` 与正 `Limit`（缺 `Limit` 可致 `TotalRecordCount>0` 但 `Items=[]`，缺 `Fields` 可返回 `400`）；剧集/季须逐层查询（以剧/季做通用 `Items` 的 `ParentId` 可返回空），反代不自行补页大小或全局递归。

## 预加载观察与限制

STRM 预加载受全局 `settings.strm_preload_enabled` 控制（预算、账户并发、动态窗口、错误冷却与接手规则见 [STRM 播放链接预加载](../architecture/playback-and-preload.md#strm-播放链接预加载)）：

- **自然观察与时限**：自然资料保留 **`60s`**（不延长候选/执行期限）；观察只读有界响应快照与已核验源，不改请求字节、状态码或权限。兼容详情（`Items/{id}`、`PlaybackInfo`）、`Shows/{series}/Episodes`、`Sessions/Playing`/`Progress`/`Stopped` 与原生 `GET /v/api/v1/item/{logicalID}`、`POST /v/api/v1/play/info` 在开始时登记请求序号与完整控制 UA；控制 UA 版本变化即清旧映射关联与短期资料，旧响应不覆盖新序号。最新详情返回 `401`/`403` 或原生返回 `can_play=0`/非空 `play_error` 时撤销详情准备并清关联资料。
- **兼容选源与续播逻辑**：有用户路径时显式 `UserId` 须唯一且一致，用户改变撤销旧准备；多可用源未明确选源（含合法 STRM 与本地视频共存）撤销按单源提交的任务与在途签名。剧集/季仅从已观察且合法排序的 `Episodes`（拒绝倒序、`StartItemId`/`AdjacentTo` 或未知排序）选中唯一未播完续播项（`UserData.PlaybackPositionTicks>0`、`Played=false`）或同季直接后继（须有可靠未暂停且时长匹配的 `Sessions/Playing`/`Progress`）；多项歧义、跨季不明或零时长时跳过。同一播放中的 `Range` 请求不重置播放状态或断开已确认的实际 UA。
- **单季有限列表补查**：当前剧集未见分集列表、已有本轮成功取流与可靠未暂停进度且可确认用户/剧/季时，预算内仅补查一次 `Shows/{series}/Episodes`（`Limit=64`、`IndexNumber` 升序；满 64 项、空列表或歧义跳过，入队成功才消耗代次机会；签名瞬时失败在 `30s` 冷却后至 `URLCacheTTL` 内有合格进度时允许复用结果重试 1 次而不重查）。`Playing` 入口按有界请求体区分代次，明确暂停/转码即撤销后继；仅当 `Stopped` 匹配当前 `ItemId`/`MediaSourceId`/`PlaySessionId` 时清资料，自动连播迟到的上一集停止不扰动新播放。
- **原生观察与 UA 学习**：原生 `TV/Season` 借 `item_guid` 关联选中单集（季页辅助父 TV GET 须同时满足父子关系、当前序号、控制 UA 与同 Host HTTP(S) 季页 Referer）；`video_guid` 允许省略（存在须合法）。轻量 UA 映射按实例、用户/会话、设备（无 `DeviceId` 仅按 Cookie + 完整 UA，禁以 IP/NAT 冒充）、模式与完整控制 UA（区分大小写/空格/版本）隔离，**`72h`** 闲置过期；原生 `/play/record`、原生 `episode/list`/`stream/list`、零时长或未观察真实取流时不触发下一集。
- **全局失效联动**：`Apply`、停服、账号/设置失效、同步目录来源变更提交与数据库维护立即撤销旧预加载并阻止在途签名发布。

## 来源缓存

- 飞牛实例独立持有，容量上限 **`256`** 条，写入后固定 **`24h`** 过期，命中不续期、仅更新 LRU 淘汰时间戳（不落库/不备份、不共用 Emby302 缓存）。
- 缓存键隔离运行配置、允许根、当前飞牛凭据单向指纹、条目 ID 与媒体源（绝不存明文凭据、权限结果、整份播放信息、视频正文或最终签名 CDN URL）。每次接管仍复核当前权限并受限打开本地 STRM 核对文件身份、大小与纳秒 `mtime`（异常或变化即失效重读）。

## 不变量

- **默认关闭与模块隔离**：默认关闭不改变既有 Emby302（`backend/internal/proxy/emby302/`）、同步、刮削和取链行为；停服释放 HTTP/HTTPS、WebSocket、来源缓存与实例连接池，飞牛实例失败或重启不终止主站或 Emby302。
- **双端身份与 Cookie 隔离**：配置管理使用 QMediaSync 会话，播放使用当前用户的飞牛身份（不保存管理员万能凭据或以缓存绕过权限）；QMediaSync 认证与 CSRF Cookie 绝不发往飞牛，飞牛响应也不能覆盖保留 Cookie（含 WS 升级）。
- **传输与恢复维护门禁**：飞牛回源使用实例独有直连传输并默认校验上游 HTTPS 证书（不继承系统代理或 Emby 跳过证书验证选项）；独立端口遵守数据库恢复维护门禁，仅在短解析窗口持有许可（不持整个视频流的维护锁），维护开始后旧实例不得再用来源缓存，恢复完成仍须重启。
- **脱敏日志与展示优先级**：日志复用脱敏出口，不输出密码、Token、Cookie、私钥或完整签名 URL；原生预加载剧名优先 `tv_title` 兼容 `series_title`（展示字段不参与来源身份或准入）。

## 验证方式

- **后端回归**（对新模块与并发路径加 `-race`，覆盖代理透传、前缀、不同条目/媒体源 ID、禁播/禁下载策略、POST SPA 回退、HEAD/Range、取消、来源缓存、维护与停服）：

```bash
(cd backend && go test -race ./internal/proxy/fnos ./internal/proxy/playback ./internal/proxy/http ./internal/app ./internal/web/controllers ./internal/web/requests ./internal/models ./internal/backup)
```

- **分项回归覆盖重点**（由 `backend/internal/proxy/fnos/` 与 `backend/internal/app/` 包内测试覆盖）：
  - **兼容元数据与字幕**：验证独立条目/源 ID、字幕 `/0/`、Token 编码、文本/图形标记、保留已有/内嵌/未知字幕、2 MiB/256 项/大整数精度及关闭预加载仍校时。
  - **`PlaybackInfo` 与 `Seasons/Episodes`**：验证 GET/POST 禁用与歧义标记者保留上游转码、POST 原样字节透传、`no-store, private` 缓存头及带 `/emby` 前缀与完整查询串。
  - **115 缓存 HEAD、百度与 TLS**：真实控制器 + 受控慢响应验证 `context` 取消不误删有效缓存且单次 `Apply` 取消旧流；临时证书验证缺任一证书仅 HTTP、HTTPS 失败不拖垮 HTTP 与 WS 释放（不提交私钥）；SQLite/PostgreSQL 核对 `74→75` 在线升级、修复及 `v66–v75` 备份恢复兼容（`Apply` 不可绕过恢复维护门禁）。
  - **保存与应用分离**：DB 失败不改运行；DB 成功而 `Apply` 失败返回 `200` + `warnings` + 真实 `runtime`；健康同配置不打断在途流，映射/上游变更重建实例并清来源缓存。
- **前端与实机核验**：运行 `(cd frontend && pnpm run test && pnpm run type-check && pnpm run build)`，由 `frontend/test/unit/` 与 `frontend/test/components/` 覆盖 API 解析、首次加载失败禁写默认值、保存失败保输入及实际状态展示（见 [验证说明](../engineering/verification.md)）；真实飞牛客户端仍须人工逐项复核登录、兼容/原生 STRM、拖动、字幕与外网地址。
