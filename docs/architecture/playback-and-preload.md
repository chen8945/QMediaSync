# 播放直链、预加载与多端隔离

> 职责：定义 STRM 直链解析、Emby 302 播放缓存、统一 STRM 播放链接预加载与 115 多端播放副本隔离的行为契约。
>
> 权威范围：本文档维护播放取链、缓存策略、预加载调度与多端副本链路；传输队列与 STRM 文件生成见 [上传和 STRM 后处理](upload-and-strm-processing.md)，配置开关与日志脱敏见 [配置、密钥与日志](../operations/configuration.md)，Emby/API 权限与百度票据隔离见 [认证会话](authentication-sessions.md)。
>
> 修改时机：修改 `DirectLinkService`、Emby 302 取链与缓存、STRM 预加载预算／选择规则、UA 映射或 115 多端播放副本与回收站清理时必须更新本文档。
>
> 相关代码：`backend/internal/proxy/playback/`、`backend/internal/proxy/emby302/`、`backend/internal/proxy/fnos/`、`backend/internal/cloud/v115/openapi/playback.go`、`backend/internal/cloud/baidupan/`、`backend/internal/cloud/openlist/`、`backend/internal/mediautil/ffprobe.go`、`backend/internal/scheduler/cron/`、`backend/internal/web/controllers/open115_playback.go`、`backend/internal/web/controllers/playback_preload.go`、`backend/internal/app/playback_preload.go`、`backend/internal/app/proxies.go`。

## 115 STRM 直链解析

系统在 `backend/internal/proxy/playback/direct_link.go` 提供统一的进程内直链解析服务 `DirectLinkService` 与预加载辅助层（`preload_engine.go`），对外承接 115、百度网盘、OpenList 与本地路径的结构化直链解析（带同键合并、有界缓存与 `5s` 校验宽限窗口）。Emby 302、飞牛代理、媒体预加载以及刮削／媒体提取中的 `mediautil.FFprobe`（直接以 `ffprobe -user_agent ... -headers ... -i <target>` 执行，默认 `30s` 超时并对日志凭据／签名脱敏）均直接调用 `DirectLinkService` 或原生直链，消除对本机 HTTP 端口的自环回（self-loopback）调用。

### 解析分支与跳转规则

| 场景 | 路由／路径识别 | 核心处理 | 失败与回退 |
| --- | --- | --- | --- |
| 本地与共享媒体 | Linux 绝对路径、Windows 盘符、UNC／双正斜杠、大小写不敏感 `smb://` 及 `local_media_root` 前缀 | 保留 Emby 播放与转码能力，流请求沿 `/original` 回源，不把共享路径当 HTTP 直链交给播放器；NFS STRM 先读文件内容再解析，`/original` 直接回源 | 回源策略遵循 `proxy_error_strategy` |
| 自有 115 接口 | 按 HTTP(S) URL 实际路径识别 `/115/newurl` 与 `/115/url/*filename`（不用 query 子串判断，不要求 STRM 内网域名与播放器一致） | 固定设置 `force=1` 并携带当前客户端 UA 单次请求取链接口，校验跳转状态与绝对 HTTP(S) `Location` 后关闭响应体，直接向播放器返回 `307` 跳转；签名直链原样传递，不跟随 GET 视频 | 网络失败、非跳转响应或 `Location` 缺失／无效时，记录真实原因并回退到带 `force=1` 的原取链接口地址（回退地址不写入外层缓存，播放器跟随时仍受多端隔离判定）；115 单 `pickcode` 返回多个文件时拒绝响应 |
| 百度与 OpenList | `/baidupan/url/*filename`、`/openlist/url` | 百度直链重定向通过 `playback.ProxyTicketStore` 签发不透明 `ticket` 跳转 `/proxy-115?baidupan=1&ticket=...`；OpenList 解析后按直链或代理返回 | 权限与票据隔离见 [认证会话](authentication-sessions.md#可信来源可信代理与下载代理) |
| 第三方 HTTP(S) STRM | 非 QMediaSync 自有接口且非本地路径的其他合法 HTTP(S) URL | 普通播放先查第三方共享缓存，命中即复用；未命中按需解析多级重定向 | 解析失败不写入缓存；预加载与普通播放共用外部解析命名空间 |

### 缓存键、有效期与 HEAD 校验

- **确定性缓存键**：启用内置 Emby 缓存时，公共缓存键包含请求方法、URL、请求体及未被忽略的请求头，使用带字段边界的确定性编码计算摘要；仅对参数名与请求头名排序，保留 UA、参数值、请求体字节及多值头边界和顺序（使用 URL 副本计算，不改写实际请求）。忽略参数规则生效，不同 UA 不得共享签名链接。
- **有效期与安全窗口**：
  - STRM 解析层通过 `Expired` 向缓存层传递绝对 Unix 毫秒（`-1` 表示不缓存；无覆盖值才用默认 TTL）。
  - 自有 115 接口返回直链及第三方解析结果中域名为 `115cdn.net` 或其子域的直链，必须具有唯一、可解析且未进入安全窗口的签名 `t`，缓存截止时间取 `min(当前时间 + 10 分钟, t − 5 分钟)`（例如剩余 6 分钟签名最多缓存约 1 分钟）；`t` 缺失、无效、已进入安全窗口或取链失败时不缓存。
  - 其他成功解析的第三方服务保留 `10 分钟` 上限，不将同名查询参数误解释为 115 签名。
  - 写入时、排队后保存时及普通缓存／缓存空间读取时均立即判期并拒绝过期响应，命中不续期；定时清理仅回收内存。缓存响应先取不可变快照再入队，后台不持有 Gin 请求上下文。
- **HEAD 有效性检查**：只对命中的 115 缓存 URL 发起不跟随重定向的 HEAD 检查（百度与 OpenList 不使用），继承入站请求 `context`、配置总超时（`1–9` 秒，默认 `3` 秒）与原取链 UA。请求取消或期限到达时停止检查，不把取消当作链接失效，不因此删缓存、重取链或返回跳转；飞牛内部转交沿用同一边界，实例切换可取消在途检查。

取链、跳转或 HEAD 检查成功仅代表获取阶段完成，不代表播放器已成功读取或解码视频；日志字段与脱敏规则见 [日志行为与脱敏](../operations/configuration.md#日志行为与脱敏)。

## STRM 播放链接预加载

开启全局 [STRM 预加载](../operations/configuration.md#strm-预加载) 后，Emby 302（`internal/proxy/emby302/service/emby/preload*.go`）与飞牛反代（`internal/proxy/fnos/preload.go`）在后台观察有效详情与播放进度，预先解析一项播放链接并写入取链缓存；关闭时不新增预加载查询，正常播放按需取链流程不受影响。

- **边界**：只准备播放链接并写入缓存，不创建、删除或维护 115 多端副本，不下载完整视频；QMediaSync 自有 115／百度接口沿用原有取链（不向 CDN 发 GET／HEAD），第三方 HTTP(S) STRM 使用 `GET` + `Range: bytes=0-0` 解析跳转链（不向取链服务或 CDN 转发 Emby／飞牛的 `Authorization`、`Cookie`、`authx`）。
- **可信来源与独立目录监控规则接入**：飞牛反代的输出根／已知来源（`app/proxies.go` 的 `fnosOutputRoots`、`fnosKnownOrigins`）与播放预加载可信来源（`app/playback_preload.go` 的 `refreshPreloadOrigins`）除扫描 `sync_paths` 外，同样纳入已启用（`enabled = true`）独立 `DirectoryUploadRule` 的 `LocalStrmPath` 与 `StrmBaseURL`；独立规则增删改提交释放锁后触发 `NotifyStrmOriginsChanged()`，及时刷新来源表并撤销旧代次预加载作业。
- **`emby302` `LoadCacheItems` 详情改写边界**：`proxy/emby302/service/emby/playbackinfo.go` 的 `LoadCacheItems` 有意保留对 Emby 本端 `Items/{id}` 响应的 `PlaybackInfo` / `MediaSources` 改写兼容性（不因关闭视频预览开关而提前早退），以保障依赖详情页内联 `MediaSources` 的 Emby 客户端零回归；该路径仅请求本地／局域网 Emby 服务，绝不触发任何网盘 API 调用。

### 触发信号、选集规则与关联窗口

| 观察信号 | 识别路由／条件 | 候选选择与触发边界 |
| --- | --- | --- |
| 电影／单集详情 | Emby：`GET [/emby]/Users/{uid}/Items/{id}`、`GET [/emby]/Items/{id}`；飞牛：兼容详情或原生详情 | 仅准备当前电影或单集；同设备详情停留约 `2 秒` 防抖后处理，快切保留最后一项。列表、图片、内部元数据及孤立 `PlaybackInfo` 探测不单独触发进入详情。 |
| 剧集／季详情 | 同上详情路由 | 优先复用 `60 秒` 内同身份自然 `Items/Resume` 或已有明确 `Shows/NextUp`（已得 NextUp 时不再查 Resume）；缺失时先查以当前剧集／季为 `ParentId` 的 `Users/{uid}/Items/Resume`，空结果或 404/405 再查指定 `SeriesId` 的 `NextUp`。仍无候选时回退查 `Shows/{series}/Seasons` 首个未看正片季的 `Episodes?IsPlayed=false&Limit=1`（确认整剧无正片季后才选特别篇）。**不得**按集号 `+1` 猜测或批量取链。 |
| 可靠播放进度 | 当前未暂停、存在可信时长 `D`、源与播放关联，且 `0 < 剩余时间 ≤ W` | 仅准备一个明确后继：单集复用同身份新鲜列表／`StartItemId=<当前集>&Limit=2` 跨季核对锚点；普通电影不查下一部，仅明确分段电影查 `AdditionalParts`。提前窗口 `W = min(D/2, max(180s, min(600s, D×10%)))`（60/90/120 分钟片长分别提前约 6/9/10 分钟；未知类型条目只在进入窗口后补一次普通详情）。 |

### 资料关联、请求顺序与并发优先级

- **60 秒自然资料关联窗口**：同一反代实例、认证身份／设备、控制版本（配置／同步目录变更递增代际，新代际不继承旧映射或旧资料）与条目下，自然详情、`PlaybackInfo` 与列表响应在 `60 秒` 内双向关联复用（各响应按自身获取时间判期，命中不续期）；资料齐全即可执行，不等待窗口结束。
- **严格请求开始顺序与失效规则**：
  - 响应合并与选集均按请求发起顺序核对：较新自然响应或显式空清单／权限拒绝覆盖旧补查；普通资料、`PlaybackInfo` 与季归属补查只可按同源 ID 补齐省略字段，不得恢复已被明确清空或拒绝的源／权限，也不得抬高待播选集顺序。Emby 合并多版本且无明确选源时，保留其他 `ItemId` 作为多版本证据（`selectPreloadLinkSource`），禁止先过滤成伪唯一源再预加载。
  - 被动观察 `Sessions/Playing`／`Progress`（复用原流程至多 `64 KiB` 已读取副本）绑定 `PlaySessionId`（可选，冲突／非法则跳过观察）与实际取流 UA；完整读到匹配当前播放的暂停 `Progress` 或 `Stopped` 时立即撤销旧后继，迟到旧进度／停止或内部停止补报不得取消新播放或恢复旧关联。
- **身份解析与缺少 DeviceId 降级**：兼容 `Authorization`／`X-Emby-Authorization` 的 `Emby`/`MediaBrowser`（支持带引号／无引号、大小写不敏感、`DeviceId` 不透明字符串、`defaultPreloadUAMaxLen = 8192`），多处提供身份冲突即跳过观察。缺少 `DeviceId` 时按 `(实例, 认证Token, 完整请求UA)` 临时作用域关联，不读写跨次 UA 映射，不使用 IP 或全局最近播放器配对。
- **72 小时轻量 UA 映射**：仅在可靠关联的真实取链成功后写入／续期（取链失败回退重定向不得更新映射），按 `(实例, 用户/会话, 设备, 模式, 完整控制端UA)` 隔离，`72 小时` 未活动过期，容器上限 `256` 项（LRU 淘汰）。实际播放永远以本次请求真实 UA 查缓存或取链，预测值不得覆盖真实请求或跨 UA 借用缓存。

### 队列预算、重试与失败冷却

| 维度 | 限制／策略 |
| --- | --- |
| **并发与排队** | 队列容量 `32` 项、复合状态表上限 `256` 项；最多并发执行 `2` 个已确认不同身份的作业（QMS 自有来源按 `provider + UID` 或本地账号 ID；第三方按完整 `origin = scheme://host:port`），同账号／同 `origin` 串行且两次取链起始至少间隔 `10 秒`；同队列内当前详情优先于下一项。 |
| **等待与执行期限** | 防抖与配额等待最多保留候选 `15 秒`；每轮开始执行后共用 `10 秒` 预算；所有元数据／列表 HTTP 响应编码体与解压体均限制 `2 MiB`。 |
| **元数据 GET 预算** | 普通电影／单集详情、后继及飞牛默认每候选最多 `2` 次实际 HTTP（仅前两次均成功且明确再取一层即可完成时，可显式申请一次 `FinalMetadataGET` 达 `3` 次；已有完整媒体信息仅缺地址时允许 `1` 次条件 `PlaybackInfo` 补查，占总额度）。Emby 剧集／季详情分支独立上限 `7` 次元数据 HTTP（包含选集、归属、补全、条件 `PlaybackInfo` 与唯一一次瞬时重试）。连接错误或 `502`/`503`/`504` 允许退避 `400ms` 重试 `1` 次（`PlaybackInfo` 不重试）。 |
| **网盘／第三方解析与冷却** | 每轮只调用 `1` 次网盘签名（第三方 HTTP(S) `10 秒` 内至多跟随 `10` 次重定向，支持 `303` 与相对 `Location`，每跳关闭 body 且只认 `200`/`206` 非 HTML/JSON 错误页）。明确瞬时故障冷却 `30 秒` 且须收到新的合格用户信号才给第 `2` 轮机会（不自动定时重试）；限流／授权异常（如 `429`/`401`/`403`）对该账号／`origin` 冷却至少 `10 分钟`（或更长 `Retry-After`）。 |
| **与普通播放冲突收敛** | 真实播放早于后台签名时撤销同身份等待作业并走普通流程；同键后台签名已开始时，普通播放复用同键锁等待该轮 `10 秒` 剩余预算（若发起者主动取消导致中断，等待方可在各自 `15 秒` 总期限内重合并取链）；后台成功写入缓存前重新核对剩余 TTL `≥ 1s`，写入成功才标记完成。 |

### 各来源 UA 与缓存命名空间矩阵

| 来源／模式 | 详情期 UA 选择 | 后继期 UA 选择 | 共享缓存与隔离边界 |
| --- | --- | --- | --- |
| `115 direct` | 优先有效 `72h` 设备映射，否则当前请求合法 UA | 当前播放会话确认的实际有效 UA | 写入 115 URL 原缓存（`mode + effectiveUA`）；Emby `force=1` 恒走 direct，不受全局本地代理改成固定 UA；后台预加载必须使用固定凭据 `NewPlaybackClient`、`bypass=false` 与零 SDK 内层重试（禁用默认重试普通客户端），且后台取锁不等待（`source_busy` 即跳过、不为预加载建副本） |
| `115 proxy` | 固定 `v115open.DEFAULTUA` | 固定 `v115open.DEFAULTUA` | 与普通播放共用 `mode + effectiveUA` 缓存键 |
| `baidu` | 传入有效 UA | 当前播放会话确认的实际有效 UA | 复用百度元数据取链与原缓存（禁止重定向／Cookie／重试，响应限 `64 KiB` 且禁压缩，校验下载域名后附加 Token）；媒体代理用 `pan.baidu.com`，不套用 115 签名 UA 规则 |
| 第三方 HTTP(S) | 优先有效 `72h` 设备映射，否则当前请求合法 UA | 当前播放会话确认的实际有效 UA | 与普通播放共用 `db.Cache` 外部命名空间（规范化原 URL + 完整有效 UA 隔离），保留 115 CDN `t - 5m` 约束，不套用 QMS 参数或副本槽位 |

### 展示解码与规范化缓存键边界

Emby 代理在向客户端最终输出 `PlaybackInfo`、单项详情、普通列表与 `Latest` JSON（仅限已声明完整 `Content-Length` 且一次性写出的响应，分块／未知长度流透传）时，对 HTTP(S) 的 `Path` 与 `MediaSources[].Path` 执行**展示层**单次百分号解码（保留合法字面 `+` 与非法转义），而内部详情补全、响应缓存、预加载观察与换源比较始终保留**规范化后的原始编码 URL**（保留有效转义及大小写、保留字符、参数顺序、重复项与空参数，仅补齐裸空格和非 ASCII 字节），避免解码丢失参数边界或签名。

## 115 多端播放链路

开启全局 [115 多端播放](../operations/configuration.md#115-多端播放)（且当前请求实际为 `direct` 模式，即未走 `local_proxy=1 && force=0` 代理模式）时，同一 115 原文件在不同 UA 并发取链时通过隔离副本获取独立直链；同一 UA、同一模式继续共享原有直链缓存。

### 槽位预留、副本复制与 10 秒预算

- **原文件查询与缓存键**：优先从同账号 115 `SyncFile` 读取原文件 `file_id`、SHA1 与大小（索引不存在直接返回 `404 / RESOURCE_NOT_FOUND`，DB 故障返回 `500 / INTERNAL_ERROR`；有 `file_id` 时可补查详情，缺失可靠 `file_id` 禁止拿 PickCode 当 `file_id` 并停止隔离取链）。直链写回原始 PickCode + `mode` + `effectiveUA` 缓存键，期限取 `min(50 分钟, t − 5 分钟)`（`t` 缺失时用 50 分钟）。
- **原子槽位预留**：槽位元数据按 `(AccountID, 115 UID, 原始 PickCode)` 独立保存在进程内 `map`（不依赖 `freecache` 淘汰状态）。同键锁合并同 UA 请求；原文件 miss 在短锁内同时检查活跃槽位与在途预留并登记当前预留，所有网络操作在锁外执行；缓存写入成功后预留转为活跃槽位，失败或取消时撤销当前预留且**绝不降级回原文件取链**（保留其他 UA 的已有槽位与直链）。
- **临时操作目录与复制核验**：
  1. 固定临时根目录为 `/多端播放`（整个子树从同步、路径补全、缓存路径、手动 STRM 与刮削扫描中排除；单文件后处理对该子树显式报错），根目录定位缓存按 `(AccountID, 115 UID)` 隔离，仅在按路径查询及必要完整分页确认缺失后才创建；发现根目录外部移动则使匹配旧 ID 的缓存失效并在下次取链重定位。
  2. 每次隔离复制新建 `qms-<32位小写十六进制>` 子目录并调用 `Copy`（显式 `nodupli=0`；`data=[]` 合法）。随后列出该操作目录（显式指定排序且 `custom_order=1`），仅接受唯一文件且严格核对完整路径、父目录 ID、文件类型、独立 FileID/PickCode、SHA1 与大小（禁止按“最新文件”猜测）。
  3. Copy 因传输中断或响应损坏结果不明时，若仍在 `10 秒` 总预算内，可等待 `100ms` 后至多重查 `1` 次目录列表确认是否已有唯一合法副本（禁止在结果不明时盲目重发 Copy；队列确认未发送、明确业务／授权／限流拒绝、`4xx` 除 `408` 外或预算耗尽均直接退出）。
- **10 秒总预算与最多两次副本**：
  - 从决定复制起计算 `10 秒` 总预算（涵盖索引查询、根目录定位、排队、HTTP、列表重查、退避与允许的重建）。
  - 每份核验副本首次立即取链，遇可重试未就绪状态（`70004`、`31004`、无效/缺失/进入安全窗口的 URL；`fta=1` 仅辅助观测不否决重试）可在 `0.5 秒` 后至多重试 `1` 次（不叠加 SDK 内层重试）。
  - 两轮取链仍失败时，按副本 `file_id` 查详情，仅当成功 HTTP 响应明确返回 `231011` 或 `430004` 确认副本已不存在时，才在剩余预算内允许重建第 `2` 份副本（上限 **2 份副本 × 每份最多 2 次取链**，共享首轮 `10 秒` 预算）。

### 延迟清理、每小时维护与回收站清除

- **操作后延迟清理**：确认创建 `qms-*` 目录后立即登记清理责任；无论复制或取链是否成功，在尝试结束 `5 秒` 后执行独立清理（`10 秒` 独立预算，不继承播放器取消，关闭开关不撤销已安排清理）。删除前核验目录类型、随机名称与原父 ID（有本进程创建记录时允许随祖先根目录移动后清理，自身改名或换父仍拒删）；收到 `231011`/`430004` 视为已删除并释放记录。
- **每小时维护（`CleanupStaleScheduled`）**：每账号 `1 分钟` 总预算（单批删除 `≤ 10 秒`），入口读取多端播放开关，关闭时跳过整轮维护（无新删除脏标记且距上次全量回收站扫描 `< 6 小时` 时跳过回收站扫描）。开启时依次执行：
  1. **待重试操作记录**：使用原账号凭据重试，与延迟清理互斥抢占；
  2. **固定根残留回收**：仅回收 `/多端播放` 下严格匹配 `qms-<32hex>`、时间可信且已超过 `1 小时` 的非活跃目录（先完整分页收集再删）；
  3. **回收站永久删除**：仅当每页 `≤ 200` 条完整收集且总数／唯一性无矛盾时，按每批最多 `1150` 个 ID 发送非空 `tid` 删除同时满足 `qms-<32hex>`、`type=2`（目录）、`status=0`（非还原中）、`cid == 本轮核验的 /多端播放 根目录 ID`、`parent_name` 一致且 `0 < dtime ≤ now` 的条目；根目录变化、缺失或分页不完整即停止。`DeleteRecycle`/`RestoreRecycle` 均拒绝空 ID 集合、非法 ID 与超限批次，始终发送非空 `tid` 不暴露隐式清空，且 `rb_pass=1` 不直接作为禁止指定删除的条件。

## 不变量

- 播放、预加载与媒体探测必须经进程内 `DirectLinkService` 或原生直链入口调用，不得通过本地 HTTP 自环回取链。
- Emby 外层缓存与第三方预加载缓存必须严格按完整有效 UA 隔离，不得混用不同 UA 签名链接、不得超过 `min(10 分钟, t − 5 分钟)`（115 多端缓存为 `min(50 分钟, t − 5 分钟)`），不得缓存失效或回退地址，命中不续期。
- 预加载不得创建、删除或维护多端副本，不得将 `PlaybackInfo`／详情补查用于扩大或替换较新自然响应的明确授权与源清单；`finalized`/完成日志只能在缓存写入真正成功且剩余有效期限 `≥ 1 秒` 时触发。
- 多端播放只能在原始缓存键下发布已核验副本的直链；原子槽位判定与预留必须于锁内完成且网络操作在锁外执行；隔离失败**绝不**降级回原文件取链，重建严格受限于 `2 份副本 × 2 次取链` 与首轮 `10 秒` 总预算。
- 回收站永久删除必须逐项匹配本轮核验的固定 `/多端播放` 根 ID、严格 `qms-<32hex>` 命名、`type=2`、`status=0` 与可信 `dtime`，完成全部分页核对后才发送非空 `tid` 删除。

## 验证方式

- **直链解析、缓存与 HEAD 检查**：运行 `(cd backend && go test -race ./internal/proxy/playback/... ./internal/proxy/emby302/service/emby ./internal/proxy/emby302/web/cache ./internal/proxy/emby302/util/https ./internal/web/controllers -run 'Test.*(115|DirectLink|Playback|Preload|Proxy115|Cache|ProxyPass|ProxyRequest)')`。
- **预加载引擎与适配层**：运行 `(cd backend && go test -race ./internal/proxy/playback ./internal/proxy/emby302/service/emby ./internal/proxy/fnos ./internal/web/controllers -run 'Test.*Preload')`。
- **115 多端播放与回收站维护**：运行 `(cd backend && go test -race ./internal/proxy/playback ./internal/cloud/v115/openapi ./internal/scheduler/cron ./internal/strm/sync ./internal/scrape/scan)`；多端副本、Copy 补救、根目录移动与回收站删除均由本地 HTTP 替身覆盖，真实网盘多端并发和 CDN 播放须使用授权测试账号单独验收。
