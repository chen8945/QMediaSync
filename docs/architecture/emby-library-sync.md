# 媒体库同步

> 职责：定义 Emby 与 Jellyfin 的独立配置隔离、刷新协调器（链路 A）、条目同步与身份快照（链路 B）、Webhook 持久处理及联动删除边界。
>
> 权威范围：本文档维护双端媒体服务器的配置边界、刷新调度、条目索引与联动删除契约；配置与路径字段见 [配置、密钥与日志](../operations/configuration.md#媒体服务器连接)，时间字段与表结构见 [数据库 schema 与迁移](../reference/database-schema.md)，Cron 校验见 [请求校验约定](../engineering/request-validation.md#cron-表达式边界)。
>
> 修改时机：修改媒体服务器配置隔离、刷新目标解析与聚合、分页流式同步、Webhook 持久接收、联动删除范围或运行状态接口时必须更新本文档。
>
> 相关代码：`backend/internal/medialibrary/client/`、`backend/internal/medialibrary/emby/`、`backend/internal/proxy/emby302/`、`backend/internal/config/settings/media_library.go`、`backend/internal/scheduler/cron/media_library.go`、`backend/internal/models/media_server_config.go`、`backend/internal/models/media_library*.go`、`backend/internal/models/emby_*.go`、`backend/internal/web/controllers/emby*.go`、`backend/internal/web/requests/{emby*,jellyfin_webhook}.go`、`frontend/src/components/media-library/`。

## 独立配置与入口

「系统设置 → 媒体库」包含 Emby、Jellyfin 与飞牛影视三个标签。Emby 与 Jellyfin 各可配置一台服务器并同时启用，统一保存在 `media_server_configs`（按 `media_server_type=emby|jellyfin` 唯一隔离），业务沿用共用 `media_server_*` 表并以 `media_server_type` 严格隔离（来源存储类型与媒体服务器类型相互独立）。

- **开关语义与边界**：新配置 `enabled` 默认关闭；关闭总开关保留配置并阻止本端新同步、刷新、Webhook 业务与媒体提取，另一端不受影响。`enable_media_notification` 仅控制本端向通知渠道发送媒体事件，不阻断索引、提取或已授权删除；`enable_extract_media_info` 仅控制新增媒体自动入队，不阻止手动提取或已入队任务。
- **快照与窄查询**：每轮业务必须读取并传递显式 `media_server_type` 快照，禁止从默认 Emby 或当前 UI 标签推断归属；双端允许存在相同远端 item/library ID 而互不覆盖索引、水位或证据。刷新／提取前置窄查询仅读开关与连接等必要列，不解码路径映射，但索引提交的配置摘要必须完整读取配置并核对规范化路径映射，严禁套用窄查询。
- **失败提取重试隔离**：下载队列空闲重试只核对本端总开关、来源、连接完整性、去重与重试上限，不访问远端媒体服务器；远端 `ServerID` 与用户权限在执行入口复核，关闭端保留任务且不消耗重试次数。单端 DB 查询失败按失败返回，不伪装未配置。
- **状态收尾**：全量、增量与单项同步准备期遇连接失败或配置变化时，必须按显式类型收尾本端运行状态（拒绝空或非法类型），保留 `last_error` 且不推进成功水位；失败的索引令牌不授予提交资格。保存允许离线操作，提交前失败保旧值，提交后应用警告与回读失败分别展示，同配置重存可重试应用；请求与字段契约见 [请求校验约定](../engineering/request-validation.md#业务域校验入口)。

### Emby 代理的配置与生命周期

Emby 302 模块（`backend/internal/proxy/emby302/`）独立拥有监听与连接会话，Jellyfin 配置绝不接入该模块：

- **零重启会话发布与热生效**：首次启用须本端 `enabled=true` 且 URL、API Key 完整（本地监听不等待远端探测，绑定失败以警告返回）；后续配置变化经 `emby302.Service.Apply()` 发布完整新会话（同配置重复保存不重建会话）。`proxy_options` 与 `custom_assets` 已全部迁入 `media_server_configs` 并随 `Apply()` 零重启热生效，HTTPS 证书续期由 `CertReloader` 自动热重载（仅首次新增证书开启 HTTPS 需重启，见 [配置、密钥与日志](../operations/configuration.md#数据库热生效配置汇总)）。
- **请求会话隔离与停机**：HTTP 请求与 WebSocket 握手在入口捕获当次会话（HLS 后续分片属于新请求）；关闭总开关后新请求返回 `503`，已接受 HTTP 流与 WebSocket 保留原连接，授权与缓存严格限于原会话内。`Service.Stop(ctx)` 先拒绝新准入、关闭监听与升级连接，等待请求、预加载、缓存与 `m3u8.Store` 后台实际退出后再释放连接池；恢复维护许可覆盖 HTTP 与设置命令（WebSocket 升级后释放数据库许可并保留会话引用）。

### 编排解耦与分离式快照管线

媒体库编排、刷新调度、删盘 Provider、受管 STRM 探测与媒体提取整体位于 `backend/internal/medialibrary/emby/`，启动时通过 `orchestration_hooks.go:RegisterOrchestrationHooks()` 向 `models` 注册强类型回调消除循环依赖。全量／增量条目同步在 PostgreSQL 上采用 `sync_pipeline_decoupled.go` 中的准备／提交分离管线（`runEmbySnapshotDecoupledPipeline`：`3` 个准备 worker + `3` 个提交 worker、就绪容量 `8`、最大在途 `24` 项、每批最多合并 `4` 组），由协调者独占顺序、去重与前后屏障，确保取消时不丢失已提交计数。

## Jellyfin 适用范围

Jellyfin 使用独立标签与原生管理接口，支持选库、手动／Cron 全量及增量本地索引、静态多版本、服务器已识别分段、路径映射、同步后刷新、官方 Webhook 插件事件、媒体通知、主动提取与基于真实历史证据的联动删除；页面和播放直连 Jellyfin 自身，**不提供** Emby 302、视频／字幕代理、JS/CSS 注入或代理观察预加载。

| 维度 | 协议与实现边界（`backend/internal/medialibrary/client/`） |
| --- | --- |
| **产品探测与隔离** | 仅判别产品请求 `/System/Ping`（支持 Emby 纯文本与 Jellyfin JSON 字符串），需真实 `ServerID` 时请求 `/System/Info/Public`；保留反代子路径，仅明确 `404` 尝试 Emby 前缀。探测失败保留未确认诊断且不缓存失败（未知产品沿用原 Emby 协议；明确为另一产品则拒绝执行本端业务）。并发探测合并中发起者取消不拖累等待者。 |
| **认证与分页查询** | 使用原生管理路由与 `Authorization: MediaBrowser … Token="..."`。Items 请求 `DateCreated,ParentId,Path,MediaSources`，按 `DateCreated,SortName` 排序；增量使用 `MinDateLastSaved`（UTC RFC3339）与 `600_000ms` 重叠窗口（游标按 UTC Unix 毫秒存扫描起始时间）。总数变化、重复身份、提前空页或组不完整时不推进游标、不清旧。 |
| **UUID、版本组与逻辑集合过滤** | Jellyfin UUID 在分页去重前规范化为 32 位小写非零值；静态 `MediaSources[].Id` 经来源与归属核对补入，分组按规范化 GUID 取稳定根（不按标题合并），分段用 `AdditionalParts`。自动排除 `CollectionType=boxsets` 与 Jellyfin 播放列表集合（`Type=ManualPlaylistsFolder` 或 `CollectionType=playlists`），不按名称过滤普通库；若返回完整空库表（非错误／缺字段），清理本端 `media_server_libraries` 与关联（另一端保留）。 |
| **受管 STRM 补读与 Windows 兼容** | 本地 STRM 来源先有界补读有权限用户的同一条目详情，仍无 URL 时受限复用已有同步文件与可信根读取本地 STRM 核对来源（不访问播放 URL 或网盘）；Windows 账本与有限根回退在单次查询内去重兼容原始、原生与正斜杠路径。受管 STRM 读取或身份校验失败时不提交该组；删除前存活核验同样拒绝无法恢复来源的受管条目。 |
| **隐藏版本与原生刷新** | 隐藏版本通过全部媒体库权限用户查询 `Items/{id}?UserId=...` 补详情，以主项核验成员。原生 `POST /Items/{id}/Refresh` 固定发送 `MetadataRefreshMode=Default`、`ImageRefreshMode=Default`，不发 Emby `Fields`/`Recursive` 或强制覆盖元数据。 |

## 两条链路

Emby 与 Jellyfin 共用“刷新（链路 A）”与“索引同步（链路 B）”两条严格正交的链路，互不混用或串联成单次长任务。

### 链路 A：通知媒体服务器刷新

由 QMediaSync 通知已开启 `enabled` 且 `enable_refresh_library=true` 的媒体服务器刷新指定 item 或重新扫描关联媒体库。请求被接受后以 `INFO` 记录产品类型、目标 ID 与名称（不输出 URL／密钥）。

#### 当前有效入口

| 入口 | 上游触发方式 | 提交条件 | 提交函数（`emby` 包） |
| --- | --- | --- | --- |
| 常规 STRM 同步 | 全局同步、单目录同步、115 全量同步、全局／目录自定义 Cron、Telegram `/strm_inc` 与 `/strm_sync` | 非临时同步目录成功完成，且新增 STRM 或新增元数据下载任务 | `RequestMediaLibraryRefreshTargets(...)` |
| 上传后 STRM 生成 | 目录监控上传完成、STRM 上传完成或远端已存在 | 非 Webhook 文件任务的 STRM 实际新增或更新 | `RequestMediaLibraryRefreshTargets(...)` |
| STRM Webhook | `POST /api/strm/webhook/{files,files/batch,directories}` | 显式 `refresh_media_servers=true` 且存在 STRM 变化或新增元数据下载（批量／目录需全部子任务成功） | `RequestMediaLibraryRefreshTargets(...)` |
| 独立目录监控／未绑定路径 | 未绑定同步目录（`sync_path_id = 0`）的独立规则、未绑定 Webhook 或刮削输出 | 开启刷新且产生 STRM 变化，按路径映射与 `locations_json` 命中媒体库 | `RequestMediaLibraryRefreshByLocalPaths(...)` |

- **关键提交语义**：`new_meta` 仅代表元数据下载任务已入队，协调器自动等待这些下载完成后再刷新；非 Webhook 任务与请求刷新的 Webhook 任务均在写入变化前先解析并冻结真实 `ServerID`（已有可靠本端索引身份时允许媒体服务暂时离线入队；写入后提交失败保存原目标进入 `finalizing` 按端重试，只重提未成功端避免反复推迟健康端 10 秒防抖）。缺少 `ServerID` 的旧任务、跨连接变化均取消而不补造身份。

#### 当前不是刷新入口的功能

- 两端 `/api/{emby|jellyfin}/sync/start`、条目同步 Cron 与 `/{emby|jellyfin}/webhook` 属于链路 B（只维护本地索引，不调用刷新）。
- 前端无独立“立即刷新媒体库”按钮或接口；旧版直接刷新辅助函数已从代码库移除；`refresh_library` 仅作状态常量保留，协调器不写入 `media_server_configs.sync_mode`。

#### 统一运行流程

上游任务确认变化 → `ResolveMediaLibraryRefreshTargets` 分别解析两端目标（item 优先，库兜底）→ `RequestMediaLibraryRefreshTargets` 按 `(media_server_type, server_id, task_key)` 写入／合并 `media_server_refresh_tasks`（`pending`，`refresh_after_at = last_event_at + 10s`，`deadline_at = 首次事件 + 6h`）→ 全局最近到期 timer（辅以 `60s` ticker 兜底）唤醒协调器 → 事务内聚合达到阈值的库级任务 → 检查同步与下载稳定性后原子流转 `pending → refreshing → completed|failed`（或超时 `cancelled`）。

#### 刷新目标解析

所有解析共同遵循**绝不回退全站盲刷**底线：

- **Track 1（已绑定同步目录，`sync_path_id > 0`）**：按 `sync_file_id` / PickCode 查 `media_server_item_sync_files` 与 `media_server_items`（Movie/Video/Episode 刷自身）；同季新增剧集按同目录最新 50 条 sibling Episode 向上解析 Season 其次 Series（使用 `Recursive=true`）；未命中再经 `models.MapLocalPathToRemote` 查本地路径索引或（仅 Emby）`/Items?Path=...` 兜底。进入库级回退时，携带具体本地路径（`LocalPath`/`LocalPaths`）的目标无论 `media_server_library_sync_paths` 是否为空，均优先预读本端 `media_server_libraries` 在内存中按 `path_mappings` + `locations_json` 最长路径段前缀精准定库并仅刷新命中库（避免单同步目录挂多媒体库时部分关联漏刷或全关联误刷无关库）；仅当无具体路径（整目录通用回退）或路径前缀未命中时，再回退展开同步目录关联的全部媒体库，仍未定库则输出 `WARN` 提示并安全跳过。
- **Track 2（未绑定同步目录，`sync_path_id == 0`）**：经 `MapLocalPathToRemote` 反转出媒体服务器视角路径 `lookupPath` → 查本地路径索引（及 Emby `FindItemByPath`）→ 未命中具体 item 时按 `media_server_libraries.locations_json`（由媒体库列表及同步从 `VirtualFolders` 自动同步）最长前缀匹配 `library:<library_id>` → **Tier 3 安全跳过**：均未命中则记录日志跳过，绝不盲刷全站。
- **两类 `unresolved` 区分**：完全无法定位 item 时展开为同步目录关联的全部 `library:<library_id>`（库级回退优先于阈值统计）；已定位 `item_id` 但无法确认唯一所属媒体库时保持 `fallback_library_id` 为空，不参与任何媒体库阈值聚合，也不从同批其他 item 猜测归属。

#### 媒体库级 pending 聚合

聚合阈值固定为 `10` 个同一 `library_id` 滚动防抖窗口（`group_refresh_after_at = max(组内 pending item.refresh_after_at)`）内的唯一 pending item：

- **事务内优先级**：先取消过期任务；已有精确 `pending` `library:<id>` 任务则吸收同库 item（无论数量）；无库级任务且未过防抖窗时同步组级最大 `refresh_after_at`；防抖到期后 `< 10` 个保留逐 item 刷新，`>= 10` 个创建／更新库级任务并将被覆盖 item 标为 `cancelled`（保留审计原因，仅在即将吸收／转换前复用本地索引复核 hint，不发 HTTP；`refreshing` 期间不吸收新 item）。
- **并发策略**：PostgreSQL 在刷新任务控制面短事务入口统一获取事务级咨询锁 `pg_advisory_xact_lock`（事务结束自动释放），配合原子 `UPDATE ... WHERE` 条件更新消除跨任务死锁（并防止旧检查覆盖新事件）；SQLite 仍使用进程级刷新写锁配合短事务，该写锁以单进程写入同一 SQLite 文件为前提，多进程部署必须迁移 PostgreSQL。

| 典型输入 | 聚合结果 |
| --- | --- |
| 8 或 9 个同库 item | 保持 item 刷新 |
| 10 或 11 个同库 item | 合并为 1 个 `library:<id>` 刷新 |
| 9 个 `lib-a` item + `lib-a` fallback | 仅保留 `library:lib-a` |
| 9 个 `lib-a` item + `lib-b` fallback | `library:lib-b` + 9 个 `lib-a` item |
| 9 个 `lib-a` item + 无库归属 unresolved item | 9 个 `lib-a` item + 1 个 unresolved item（不计入阈值） |
| 同步目录同时关联 `lib-a`、`lib-b` 的通用 fallback | 分别创建两个 library 任务 |

#### 协调器等待和调度

- **就绪条件**：`status == 'pending'`、超过 `10s` 防抖窗口、等待范围（任务自身 `sync_path_ids` + 解析后关联到同媒体库的其他同步目录）内无排队／运行中的 STRM 同步任务，且无 `pending`/`downloading`/可自动重试的失败下载任务。具备明确 `item_ids` 或 `library_id` 的未绑定刷新任务（`sync_path_id == 0`）允许入队并参与就绪判定，但不会绕过同端同库关联的已绑定同步目录（`media_server_library_sync_paths`）的同步及活跃下载等待，仅当该媒体库无关联活跃同步／下载时才直接就绪（既无 `sync_path_ids` 又无明确 `item_ids`/`library_id` 的空任务仍拒绝）。
- **下载联动与边界**：下载任务终结时同步记录真实完成时间戳 `eventAt` 进入 `5s` 内存合批队列（单一路径无异步回灌），合批冲刷时按 `eventAt` 单调推进受影响待刷新任务的 `last_event_at` 与 `refresh_after_at = eventAt + 10s`（不覆盖更晚事件，避免因 5s 合批额外多推防抖）；下载队列清空归零时主动唤醒协调器立即冲刷合批；用户清空待下载任务时同步取消受影响目录的 `pending` 刷新任务（暂停／重试不取消）。超 `6h` `deadline_at` 自动标 `cancelled`（关闭总开关不暂停绝对截止时间）；服务重启时遗留 `refreshing` 任务恢复为 `pending` 重入 10 秒防抖；停机时各分支在处理下一条前退出，在途请求按原规则收尾。

#### 执行和失败回退

`item` 刷新（Emby：`POST /emby/Items/{itemId}/Refresh?Recursive=<bool>`）失败后复核本端索引与按需请求 Ancestors，仅当解析出唯一确定媒体库时回退 `library` 刷新；仍不确定则保持 `failed`。链路 A 不拉取媒体条目、不写入 `media_server_items`、不建立 `SyncFile` 关联。

### 链路 B：同步媒体条目到本地

从 Emby／Jellyfin 拉取媒体条目写入本地索引，用于建立 `media_server_items`、`media_server_item_sync_files` 关联与不可变删除证据，**不调用**媒体库刷新接口、不等待 STRM 生成。前端展示状态包括 `idle`（空闲）、`full`（全量同步）、`incremental`（增量同步）、`webhook`（Webhook 单条同步）与预留 `refresh_library`。推荐模式为 **Webhook 实时单条 + 定时增量兜底 + 低频全量校验**。

#### 分页流式处理

- 全量与增量共用 `Limit=100` 流式分页，不把全库聚合成单一大内存切片。
- **SQLite**：2 个准备 worker + 1 个有序提交方（在途 `≤ 4` 组，单批最多 `4` 组）。
- **PostgreSQL**：`runEmbySnapshotDecoupledPipeline` 解耦 `3` 个准备 + `3` 个提交 worker（就绪队列 `8`，在途上限 `24` 组，每批最多合并 `4` 组且凑批最多等 `1ms`）；仅独立普通组可并行提交，含旧成员或本轮版本／分段复杂组保留前后屏障与输入顺序；单批失败整体回滚并收齐其余已成功提交结果，失败库不清旧、不推进水位。
- 本轮内按父项、季剧身份与真实父路径合并共享 `30 秒` 祖先观察（命中不续期），**不在数据库事务内发 HTTP**，不再对单 item 固定 sleep。

#### 本地文件和目录资料

普通全量、增量、单条与 Webhook 早期观察只读本地索引与必要 STRM，完成日志输出 `网盘查询 0 次`（115 同步根与根外祖先由 [STRM 同步后台账本](sync-orchestration.md#生成结果与后台账本) 保存）。

- 缺失同步根资料时复用当前有效快照的祖先资料（允许 [Windows 普通分隔符差异](../reference/database-schema.md#sync_files)）；Emby 全量来源、STRM 路径与 Movie／Season／Series 物理目录角色独立保存（Jellyfin 省略电影物理父文件夹时由已关联受管 `SyncFile` 提供 `jellyfin_managed_movie` 电影父目录角色）。
- 每批事务内重新核对当前根链与目录（按稳定 ID 查移动／改名，按原父路径与名称查同名替换），SQLite 分离读取后合并，PG 使用长路径 HASH 索引；冷启动空库验收（STRM 入库 → 重启 → Emby 同步）必须完整构筑文件、目录、附件与季海报证据。

#### 外部 STRM 来源和路径映射

- **来源与自动路径推导**：保留真实来源类型、账号主体与对象键；由已确认的本地存放根 + STRM 路径计算相对位置并与媒体服务器路径逐组件对比，唯一确认仅差挂载前缀时为该条目保存映射（不写入手工配置，无文件关联时仅在同来源账号已知根下有界尝试读取有限候选 STRM）。`path_mappings` 手工规则优先于自动推导。
- **删除前按需补全与失败隔离**：已有完整身份不新增请求；缺少物理身份的选中来源按需补查（115 优先用 FileID，或凭可信账号+PickCode 走 `downurl → get_info`；百度按 `fs_id`；OpenList 交叉核验详情与清单）。临时定位失败享有最多 `4` 次处理机会（前 3 次按退避重试不存残缺计划，第 4 次保存健康目标并按来源保留冲突／缺证原因单独继续，服务器／原快照／取消错误仍中止整轮）。

#### 物理快照与身份版本

- 拉取 `Path`、`MediaSources`、`PartCount` 及季／剧字段；`PartCount > 1` 补查 `/Videos/{id}/AdditionalParts`（失败保留旧关系）；物理枚举不按名称或 TMDB ID 合并版本，多 `ItemId` 来源各自查询绑定。
- 每轮先校验 `/System/Info/Public` 实例 ID 获取持久版本；四个索引入口（全量、增量、单条及兼容入口）共用同一提交事务、配置范围核对与数据库锁（`LockEmbyIndexStateTx` 稳态直接以单条 `SELECT ... FOR UPDATE` 锁定 `media_server_index_states`，SQLite 单连接池直接 `SELECT`，仅记录缺失时才走 `INSERT ... ON CONFLICT DO NOTHING` 后重读，消除 PG 无效 `revision + 0` 写入引起的 WAL 与死元组膨胀；PG 普通组用共享保护 + 有序条目锁，遇旧成员回滚转排他；PG 同步目录删除与账本批量写事务修改来源前必须先取同一索引排他保护防死锁；SQLite 用 `UPDATE ... RETURNING`）。连接或有效选库变更清空成功水位（仅通知开关变化不清游标）。
- 仅在内容变化时写库；PG／SQLite 批提交预读 `media_server_item_memberships` 一致则跳过，否则条件 UPSERT；全量清旧仅移除当前索引关联，**保留**不可变 `media_server_item_states` / `media_server_item_evidences` 及带删除屏障的成员历史关联，选库变化绝不构成删除白名单。

#### 手动全量同步

`POST /api/{emby|jellyfin}/sync/start` 受理返回 `202`（`data={status:"submitted", media_server_type}`；未配置 `404 / MEDIA_LIBRARY_NOT_CONFIGURED`、未就绪 `409 / MEDIA_LIBRARY_SYNC_UNAVAILABLE`、运行中 `409 / MEDIA_LIBRARY_SYNC_RUNNING`；库列表 bridge 故障返回 `502`/`504`）：

1. 生成 `sync_run_id`，按所选媒体库分页拉取 item 并写入 `last_seen_sync_run`／`last_seen_at`；
2. 单库完整成功后仅清理该库 `last_seen_sync_run != 当前批次` 的旧条目；
3. 全部所选库实际扫描成功后推进 `last_full_sync_at` 并单调推进 `last_saved_cursor_at`；任一所选库缺失（未实际扫描）、分页矛盾或失败则不推进水位，成功库保留结果、失败库不清旧。

#### 定时同步

两端各有独立固定 Cron EntryID，仅在本端 `enabled && sync_enabled` 时注册（默认 `0 * * * *`）；普通保存仅重载本端 Cron，不干扰另一端或其他全局任务。`enable_daily_first_full_sync=1` 时按服务器本地时区判断当天是否已成功全量（失败不推进 `last_full_sync_at`，下次定时继续试全量），其余时间跑增量；兼容请求省略该字段时保留原值。

#### 定时增量同步

调用 `/emby/Items`（或 Jellyfin 原生路由）携带 `MinDateLastSaved = max(0, last_saved_cursor_at - 600_000ms)`（由 `buildMinDateLastSaved` 转为 UTC RFC3339 发送）、`SortBy=DateLastSaved,SortOrder=Descending`、`Limit=100`；本轮开始记录 `scan_started_at = helpers.NowUnixMilli()`（UTC Unix 毫秒 `int64`），内部按 item ID 去重，仅当全部库成功时单调推进 `last_saved_cursor_at = scan_started_at`（因响应不返回 `DateLastSaved`，绝不取末条时间推进游标）。空集合不触发任何删除。

> 注：`v74 → v75` 迁移及 `v74` 逻辑备份恢复会同步升级冻结证据 JSON（`media_server_item_evidences`、`media_server_webhook_records`、`media_server_webhook_targets` 内的时间戳与字节阈值）并重算 `identity_key`、`evidence_key` 等身份摘要（见 [数据库 schema 与迁移](../reference/database-schema.md#迁移与初始化)）。

#### Webhook 单条同步

收到新增／修改事件后调用 `GET /emby/Items?Ids=<itemId>&Fields=...`（需用户态字段用 `/Users/{UserId}/Items/{itemId}`；避免单独依赖部分服务端会 404 的 `/Items/{itemId}`）。仅当返回 Movie、Video 或 Episode 时解析 `/Items/{itemId}/Ancestors` 与 `/Library/VirtualFolders` 定位真实媒体库（绝不拿 Episode `ParentId` 当库 ID），校验 `selected_libraries` 后连同版本／分段快照写入本地索引；复用父收件 `ServerID` 与配置快照，不推进增量游标，同步忙返回可识别 `ErrEmbySyncBusy`（区别于远端不存在）。

#### Jellyfin 官方插件事件

`POST /jellyfin/webhook` 接收官方插件 v21/v22 的 Send All Properties JSON（`Content-Type: application/json`，支持合法 JSON 的 `text/plain` 兼容，认证用 QMS `X-API-Key`，大小与入站限制见 [请求校验约定](../engineering/request-validation.md#业务域校验入口)）：

| 官方 `NotificationType` | 内部事件 | 行为边界 |
| --- | --- | --- |
| `ItemAdded` | `library.new` | 本端查真实详情维护索引；按分项自动提取并发送新增通知 |
| `ItemDeleted` | `library.deleted` | 接收事务按当时权限冻结，基于本端历史证据构建删除计划 |
| `PlaybackStart` / `PlaybackStop` | `playback.start` / `playback.stop` | 本端播放状态通知（两端通知缓冲区、图片／详情缓存与去重完全隔离） |

插件正文无原始 `Path`/`ParentId` 时禁止伪造路径或合成 `deep.delete`；无历史证据的删除事件不授权网盘删除。工作日志以 `名称（ItemId ...）` 格式呈现（整季 `剧名 S01`、单集 `剧名 S01E06`、特别篇 `S00`），缺失名称仅从本次收件冻结输入补足（不查当前索引／远端）并明确区分“条目同步已完成”与“删除处理已完成”。

#### 入库通知时间

电影入库时间取详情 `DateCreated`；剧集合并通知按当批新增单集 ID 批量查询（每批 `≤ 100` 个 ID、总等待 `≤ 30s`）取当批最大 `DateCreated`（不用整剧创建时间）。缺失／零值／失败时依次回退该条 `library.new` 的 `Date` → 接收时刻，统一转换为服务端运行时区按 `YYYY-MM-DD HH:mm:ss` 展示。

#### Webhook 持久接收与后台处理

- **Webhook 通知配置与 `LibraryIds`**：Emby 界面按库名选库；直接配置 Emby 通知 API 时，`LibraryIds` 必须填媒体库 **Guid**，不可填 QMediaSync 索引中的数字 Item ID。
- **双分支有界队列与接收原子性**：`POST /emby/webhook` 与 `POST /jellyfin/webhook` 校验鉴权、体积、类型与关键字段后落库并原子登记删除屏障（兼容 `application/json`、`X-API-Key`/`api_key`；不以 `ItemId` 或 `Date` 永久去重，靠物理代际防重删；不接收 `multipart/form-data`）。对缺少或无效 API Key、配置未完成、总开关关闭、请求体读取/解析失败等拒绝或忽略路径，统一输出脱敏 `WARN`/`ERROR` 日志（绝不打印密钥明文），并按来源 IP 与原因码在 `60s` 窗口内做有界节流聚合，防止高频错误刷屏。后台由 `StartWebhookWorker()` 启动 Emby／Jellyfin 两条独立分支（互不阻塞，关闭总开关保留待办并暂停调度；停机与数据库恢复前排空退出）。
- **批量认领、同批去重合并与锁外预热**：`ClaimEmbyWebhooks` 在单事务内按同类型、同优先级批量认领（同步类 `library.new`/`library.modified` 上限 `64` 条且未观察 `observed_at = 0` 优先，删除类上限 `8` 条，同步与删除不混批）。同步批 `processSyncBatch` 按 `ItemID` 同批去重合并，批量拉取详情（每批 `50`）、`VirtualFolders`、共享 `embyAncestorCache` 与本地目录／刮削预热（`preloadBatch`）全程在事务外完成且不持 DB 锁；先单次只读批量检查删除屏障（`loadEmbyDeletedBarrierItemIDs`，每批 `500`），仅确有屏障时触发准入事务；随后将无重叠条目按至多 `32` 组切分为单事务批提交（`commitEmbyWebhookSyncBatch` 持单次 `media_server_index_states` 行锁并复用 `embyApplyCache`，遇条目级错误降级逐组提交），同步忙／未选库批量保存早期观察（`saveEmbyObservedEvidenceBatch`）并按终态分组批量收口（`FinishEmbyWebhooks`）。删除批预查历史已确认物理代际（`FindEmbyWebhookSuccesses`，每批 `500`）消除执行循环 N+1 查询，当同服务器同配置同代际的全部视频、冻结旁车与季级元数据均已确认删除且定向确认原条目已消失时直接快速短路完成（0 次网盘读/写请求，绝不重删）；混合部分重试中若存在待删的依赖旁车/季级元数据或待重试整目录，则按已知稳定 ID（`Stat`）确认复用视频确已缺失（防原位恢复、改名与移入子目录）后再推进；循环内复用只读校验缓存，并将索引清理与收件终态合并单事务提交。
- **早期观察与删除采用**：新增／修改事件先试取详情并保存不可变观察（同时核对读取前证据水位防并发旧观察覆盖新状态）；删除收件仅在条目原状态未变时采用最新有效观察（按不可变证据 ID 排序；若最新有效观察明确移至另一季／剧或分段主项则从本次候选剔除），并在同一事务内将匹配快照／代际与冻结文件更新索引、不从当前账本补造身份。官方缓冲删除到达时条目已消失且无历史身份则保留 `unresolved`。
- **单条与批量共用规则**：同步收件无论一条还是多条，均通过同一批处理入口执行；测试复用该入口，以 HTTP 夹具控制远端失败、暂停和取消，不在生产 worker 中保留测试专用同步分支。事件校验、错误重试分类与观察提交核心统一维护；直接调用早期观察保存接口时保留认领，worker 按批处理结果释放认领。快照应用、只保存观察与删除收尾仍保留各自的身份、水位、关联存活和事务边界，不因复用而扩大写入或删除范围。
- **重试、持久化退避、账号冲突复核与诊断日志**：同步忙保持待办不耗次数；网络处理上限 `4` 次（逐目标独立保存结果，已成功目标绝不重发）。保存结果瞬时失败时由 `persistWebhook` 采用 **±20% 抖动指数退避（`200ms` 起步、上限 `15s`）** 仅重试写库并响应取消，**绝不重发网盘写请求**；不可仅凭 provider 返回错误判定账号冲突，必须经数据库复核原账号，若账号仍一致或复核失败则仍返回原错误（确认账号缺失或主体变更后才保留该目标为 `unresolved` 并继续其余健康目标）。115 返回 `990019` 保持延迟重试并重试前复核身份；删除专用详情确认 `430004`/`231011` 标“确认目标已不存在”。批次结果日志由 `logEmbyWebhookBatchResults` 统一汇总：目录与文件失败均输出脱敏 `Emby 删除诊断`（WARN，含账号、目录/文件 ID 与已发送次数）与 `115 删除诊断`（ERROR）并逐条打印 `INFO`；复用整目录成功仅输出 1 条目录汇总 `INFO`（附已覆盖文件数，成员明细降为 `DEBUG`）；文件模式成功 `≤ 10` 个逐条 `INFO`，`> 10` 个合并 1 条汇总 `INFO`（明细降为 `DEBUG`）；剧集删除通知缓冲内部状态记 `DEBUG`。
- **跨批暂缓旁车与特殊兼容**：同批视频与专属旁车同核验；若依赖视频待跨批后处理则先内存暂缓旁车（不增重试额度），待相关视频全部确认已删／缺失后再按父目录与批预算重核删除。接收时未开启联动删除的事件即使后续开启开关也不补删（仅核验连接与原条目消失后清理本端索引）。`deep.delete` 仅作辅助证据：带 `PickCode` 的候选仅按各文件独有路径（`LocalFilePath`、网盘路径、`source.Path`）核对冲突，防多来源共享条目路径或 `Reference.EmbyPath` 误报冲突；无 `PickCode` 的路径经 `EmbyPathMapping.ResolveRemotePath` 与 `NormalizeEmbyMappingPath`（兼容 Windows 盘符与 UNC 路径）核对 `DirectoryScopes`、条目级路径及 `Reference.EmbyPath`；单完整 `Mount Paths` 需历史核对，多行不拆，`ambiguous_multiline_mount_paths`/`unsupported_deep_description`/`unsupported_mount_path`/`invalid_source_query` 作为非阻断格式提示，不阻止完整历史证据收尾、本端索引清理或重复通知短路（`candidate_identity_conflict`/`candidate_history_invalid` 在收件阶段即拒绝入队为 `unresolved`，`conflicting_pickcode_candidates` 仍阻断快速短路、本端索引自动清理与完成态收口并保留 `unresolved`）。Jellyfin 删除主项后若附加 Video 残留，仅当同删除输入内主项确认消失、同一路径、`PartOfItemID` 吻合、无存活共享且受管原 STRM 不存在时方予清理。因查询故障残留的删除屏障由后续全量／增量（每页 100 条）或单条同步按实时成员关系核验解除。

#### 精确文件联动删除

两端保护严格限于本端（另一端索引或历史不参与授权）。执行分为 **接收事务冻结 → 构建计划 → 执行 → 条件收尾** 四步：

- **文件级成员范围**：Movie 为主项及确认 `AdditionalParts`（不动其他版本）；Episode 为 `part1` 及明确专属旁车（保留其他 part）；Video 为自身；Season／Series 按保存的真实成员 ID 收集文件和确认分段（不凭目录名推断）。
- **旁车归属（干净优先）与范围锁**：旁车按扩展名（字幕为不限语言的点边界前缀）与最长视频 stem 归属（精确同名优先于较短前缀，同 stem 不同容器保留，任一归属视频存活则整体保留；通用 `poster.jpg`/`folder.jpg`/`tvshow.nfo`/`season.nfo` 不随文件授权，季海报需历史季归属）。文件模式下基于单次缓存父目录清单，优先复用已冻结的历史旁车身份（若历史记录已显式标 `Reason` 阻断则严格跳过）；若存在未入库或更新过的专属旁车且具备可核验网盘物理身份，也一并随视频合入同批删除，不再产生阻塞性 `sidecar_history_unconfirmed`/`sidecar_identity_changed` 错误。执行前经 `emby.EmbyDeletionScopesForInput(input, savedPlan)` 窄化 `syncscope` 范围（仅无法定位时退回全局），不在事务内等待锁或发 HTTP。三个来源统一根相对路径与绝对路径比对；最终发送守卫（`FinalGuard` / `BeforeSend`）在进入网盘写入队列回调时执行纯本地校验（**0 次 Emby HTTP**，合并同批 `SyncFile` 与物理使用者查询为至多 2 次批量 SQL 并加 `5s` DB 超时，同时复核 `<1ms` 本地 `.strm`/目录存在性、删除屏障与 `60s` 有效窗）。逐目标返回 `deleted`/`already_absent`/`unresolved`/`failed`，仅全部目标完成且快照代际未变时清理 owner 关联（`SyncFile` 与本地 STRM 留待完整 STRM 对账收敛）。

#### 已采纳的目录清理策略

新收件冻结清理政策 `v2`（要求已建立删除前 STRM 账本与媒体索引，不升级旧通知），同一持锁轮次复用定向 Emby 存活核验（完成后最多复用 `60 秒`；不再执行全库分页拉取与全表 `SyncFile` 分页扫描）：

| 删除操作 | 目录清理边界 |
| --- | --- |
| **Movie 最后版本／独占目录** | 具备可信作品／版本目录归属且无明确保留成员时整目录删除（含陌生文件／未关联视频）；仍有其他版本共用目录时退回批量删除选定视频及专属旁车。 |
| **Episode / 独立 Video** | 严格限于 Episode `part1`／Video 及专属旁车，**绝不**自动提升为季／剧整目录删除。 |
| **Season** | 确认整季删除且无保留成员时整删季目录并清理有历史身份的剧根本季海报；存在其他季／共享成员的混放目录退回明确文件，保留剧根与共享文件。 |
| **Series** | 确认整剧删除且无保留成员时直接删除最高可信剧目录（不再逐子项发请求，不继续上溯分类目录）。 |

- **最高可信剧根与定向排他检查**：必须从正常同步／早期观察的真实父链（或 `jellyfin_managed_movie`、已完成重命名的刮削输出目录；百度刮削回退额外要求历史 `VideoPickCode` `fsid` 匹配）正向选取，绝不凭目录名或“无其他关联”反推，并基于当前已同步配置保护全部同步根及其祖先（不再对无关 `SyncPath` 根发云端探测）。排他检查由本地索引共享/保留成员查询（`embyCheckDirectoryRetainers` 按每页 500 行遍历子树受管视频检查重叠 `SyncPath` 与跨本地目录路径 + `findEmbyLocalProtectedOwners` 含百度 `fs_id` 与 OpenList `/d/` URL 匹配）、定向 Emby ID 核验（`GetDeletionVerificationItems(ctx, ids)`）、本地目录残留媒体检查（`embyLocalDirectoryNoRemainingMedia`）及对 Season/Series 的单次 `Limit=1` 子项探测（`HasChildItemsForDeletion`，非 200/404 均 Fail-Closed）组成。凡归属该目录范围的任一 owner 缺少已确认视频目标、存在带 `Reason` 的异常目标、补查未解决（`source_unresolved:`）或存在未释放的保留成员，一律安全降级为逐文件批量删除并输出明确 `INFO` 降级原因；`candidate_unresolved` 与同 `SyncPath` 下未入账的花絮/附属视频不再阻断已证实目录的整目录删除。
- **批预算与 O(1) 确认**：文件批量目标以 `100` 项／`16 KiB` 编码体积为单批预算（按来源、账号与真实父目录分包，接受非原子部分成功按身份逐项保存，不重发未确认批）；跨网盘与本地 `mtime`／文件时间戳核对统一通过 `helpers.SameSecondUnixMilli` 做整秒对齐。单文件显式删除成功直接收口（0 次删后查云端）；多文件批量显式删除成功仅发 1 次父目录 `List`（`O(1)` 替代 `O(N)` 逐文件 `Stat`）识别非原子部分残留（若删后清单罕见不可用则回退按稳定 ID `Stat` 确认，不将残留误记成功）；未过发送守卫阻断时直接返回且不发云端查询（60s 预检超时或 115 目录并发忙通过 `ErrEmbyDeleteTransient` 归为 `failed` 自动重试）；仅在已发请求返回错误/超时（冷路径）时核查现状（单文件 1 次 `Stat`，多文件先 `List` 识别残留并对列表中消失项补 `Stat` 区分真删除与已移出目录）。115／百度整目录删除仅做 **1 次** 删前 `StatDirectory`（结果缓存复用至 `DeleteDirectory`，百度通过单次批量 `filemetas` 同时核验目标目录与全部祖先 `fs_id`），显式成功即直接收口覆盖记录已知成员（0 次删后 `StatDirectory`，仅错误/超时时兜底 1 次 `StatDirectory`）；首次构建计划若父目录清单不可取，115／百度允许对所有已知冻结稳定 ID 做只读缺失核验，全部明确缺失才保存 `already_absent`（OpenList 保持待核验）。任何查询受并发、时效窗口或写入失效影响均拒绝发送且不自动重放。

## 同步运行状态

`GET /api/{emby|jellyfin}/sync/status` 返回 HTTP `200` 快照（未配置也是正常查询 `exists=false`；DB 异常返回 `500 / INTERNAL_ERROR`）：核心字段含 `is_running`、`sync_mode`、`started_at`、`last_sync_time`、`last_success_sync_mode`、`last_full_sync_at`、`last_incremental_sync_at`、`last_saved_cursor_at`、`last_processed_count`、`last_error` 与 `total_items`（所有时间字段均为 UTC Unix 毫秒 `int64`，`0` 表示未设置）。前端经 `api/mediaLibrary.ts` 与 `useMediaLibrarySyncStatus` 管理状态与防过期覆盖；`last_error` 不透传原始底层堆栈。

“提取媒体信息”扫描本端全部媒体库（不受选库与自动入库开关限制），每端同时只运行一轮（`202 submitted` / `409 MEDIA_LIBRARY_UNAVAILABLE` / `500`），为缺失流信息的条目按 `source=emby_media|jellyfin_media` 入队下载（持久化 `media_server_item_id`、`media_server_id`，仅允许同端同实例轮换地址／密钥，须 HTTP `200` 合法 JSON 无 `ErrorCode` 且具主流 codec 方标完成）。程序启动迁移后自动重置遗留 `is_running=true` 并写明 `last_error`（不改写历史成功时间与游标）。

## 不变量

- Emby 网页连接应用只影响后续请求；旧 HTTP／WebSocket 保留其会话，授权与缓存绝不跨配置复用；共享状态锁不跨 SQL、网络、流式转发或停机等待。
- 刷新媒体库（链路 A）与索引同步（链路 B）完全正交，入口、状态与任务不得混用；生产链路禁止直接绕过协调器调用立即刷新。
- 配置、索引、同步水位、刷新任务与删除证据必须按显式 `media_server_type` 隔离，禁止缺失或猜测类型；同类型原 `ServerID` 不匹配时绝不向新实例重放旧提取、刷新或删除。
- 新配置默认关闭；关闭通知只停发送；入库自动提取开关不得阻止手动提取。
- 刷新必须 item 优先、证据不足再回退关联库，无可靠证据或未匹配任何已知媒体库时保持 `unresolved` 或安全跳过，**绝不触发全站盲刷**；非 Webhook 任务仅在 STRM 实际变化后请求刷新，Webhook 仅在显式 `refresh_media_servers=true` 且全部子任务成功有变化时提交。
- 联动删除授权仅限本端历史证据与新鲜存活核验，且单次破坏性写入前必须复核身份；持久结果写库失败只做有限退避重试写库，绝不重发网盘删除请求。

## 验证方式

- **核心链路、并发与两引擎验证**：运行 `(cd backend && go test -race ./internal/medialibrary/client ./internal/medialibrary/emby ./internal/proxy/emby302/... ./internal/web/controllers -run 'Test.*(Emby|Jellyfin|MediaLibrary|Webhook|Refresh)')`，PG 隔离与两万条对照压测说明见 [验证说明](../engineering/verification.md#改动范围与最小验证)。
- **设置热应用与前端检查**：设置应用验证运行 `(cd backend && go test -race ./internal/config/settings ./internal/proxy/emby302)`；前端改动按 [验证说明](../engineering/verification.md) 执行对应 Vitest 与静态检查。
- **模型／索引变更**：若同步修改 `media_server_*` 字段或派生索引重建逻辑，运行 `(cd backend && go test ./internal/models ./internal/database/migration)` 并核对 [数据库 schema 与迁移](../reference/database-schema.md)。
