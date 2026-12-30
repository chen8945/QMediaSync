# STRM 同步调度与任务记录

> 职责：定义保存型同步目录与临时同步的触发、Cron、按 `(SourceType, AccountId)` 来源队列、`sync` 任务记录、后台文件台账、范围锁排队及下游协作边界。
>
> 权威范围：本文档维护完整 STRM 同步编排、扫描完整性、后台账本、范围锁与命令批次契约；文件级 STRM 双管道与上传队列见 [上传和 STRM 后处理](upload-and-strm-processing.md)，播放预加载与多端维护见 [播放直链、预加载与多端隔离](playback-and-preload.md)，媒体库刷新与联动删除见 [媒体库同步](emby-library-sync.md)，聚合写入与目录操作见 [同步目录聚合 API](../reference/sync-path-api.md)，任务机器值见 [任务来源](../reference/task-sources.md)。
>
> 修改时机：修改同步入口、Cron 注册、来源队列、去重、`sync` 状态、扫描完整性保护、后台账本、范围锁或 Telegram/HTTP 命令批次时必须更新本文档。
>
> 相关代码：`backend/internal/app/bootstrap.go`、`backend/internal/web/controllers/sync*.go`、`backend/internal/strm/{config,sync}/`、`backend/internal/scheduler/{cron,directoryops,taskcontrol,telegram}/`、`backend/internal/syncscope/`、`backend/internal/transfer/`、`backend/internal/scrape/`、`backend/internal/providers/ai/`、`backend/internal/medialibrary/emby/`、`backend/internal/models/{sync,syncpath,sync_root_*}.go`。

## 跨层解耦、传输队列与刮削运行时

模块编排严格遵循单向依赖与编译期强类型回调（已彻底移除弱类型事件总线 `helpers/eventbus.go` 与旧 `internal/openai`）：

- **强类型跨层回调注册（`app/bootstrap.go:registerCrossLayerHooks()`）**：启动早期集中注册 `configsettings.RegisterModelHooks()`、`models.RegisterNotificationHooks(...)`、`emby.RegisterOrchestrationHooks()`、`transfer.RegisterHooks()`、`scrape.RegisterHooks()`、`models.SetOnAccountSourceChangedHook`、`models.SetDirectoryUploadPureUploadCleanupHook`、`models.SetStrmGenerationEnqueueHook`、`v115open.SetTokenInvalidCallback`、`openlist.SetTokenSaveCallback`、`synccron.SetBackupCronCallback` 及 `syncstrm.SetStrmSyncCompleteCallback`。`models` 与各网盘客户端包对上层零反向依赖。
- **泛型有界传输队列（`internal/transfer/`）**：上传／下载共享 `transfer.Queue[T]`，执行逻辑与 115 收尾契约见 [上传和 STRM 后处理](upload-and-strm-processing.md#上传队列执行)。
- **刮削运行时与 4 协议 AI 客户端（`internal/scrape/` + `internal/providers/ai/`）**：媒体流探测直调 `mediautil.FFprobe`（零本机 HTTP 自环回），整理后生成以 `source=scrape` 入队统一 `StrmGenerationPipeline`；AI 识别支持 `openai_chat`、`openai_responses`、`anthropic_messages` 与 `gemini` 四协议、跟随出站代理热生效、`5–300s` 超时与 `4 MiB` 响应上限。已落库电影刮削记录（`ScrapeMediaFile.ID > 0`）按 `movie_<id>` 隔离临时目录并配合目录级互斥与活跃引用计数（`EnsureMovieTmpDir`／`AcquireMovieTmpDir`）守卫清理，防止同目录多部电影并发刮削互删共享临时目录触发 `ENOENT`（同步兼容清理升级前遗留旧路径空目录）。

## 范围和对象

`sync_paths` 绑定来源类型、账号、远端路径、STRM 本地目录与可继承配置，经 `POST /api/sync/paths`、`PUT /api/sync/paths/:id` 聚合保存（详见 [同步目录聚合 API](../reference/sync-path-api.md)）；`POST /api/sync/manual` 按目标类型分流：目录同步（`is_file=false`）走临时批量同步，创建临时 ID `sync` 记录但不提交媒体库刷新也不触发关联刮削；单文件同步（`is_file=true`）以 `source=manual` 直接入队 `StrmGenerationPipeline` 复用 `GenerateDirect`（不创建 `sync` 记录、不进来源队列、不写 `sync_files`、不触发媒体库刷新与关联刮削）。完整目录同步与文件级 STRM 后处理严格分离：前者创建 `sync` 记录进入来源队列，后者由 `strm_generation_tasks` worker 执行。

### 名称排除、路径规范与扫描完整性边界

| 主题 | 核心契约（详见 [STRM 名称排除](../operations/configuration.md#strm-名称排除)） |
| --- | --- |
| **本轮排除与保护** | 完整同步优先于元数据上传、删除与附属目录补建应用本轮排除规则（父目录命中跳过整子树），被排除项的已有本地 STRM、元数据、空目录及旧账本（含迁目录后仍指旧位置的账本）**必须保留**，计为正常跳过不计失败，且不为排除项补查上传目录或发多余根定位请求。 |
| **百度路径与分页** | 运行时将空或相对百度远端根规范化为 `/` 开头路径（保留目录空格、不改写存储配置）。按原始页长 `50` 翻页（排除后数量不参与分页判断；整 50 项再读空页确认结束），后续页失败或连续完整页身份重复直接报错，保护失败子树并继续独立兄弟目录。 |
| **115 分页、补详与隔离** | 按过滤前页长、唯一文件 ID、远端 Count 与首条身份核验完整性；异常空页／缺页／重复身份暂停本轮视频生成并保护整根缺项清理。原始页完整且身份唯一时，单条异常只隔离自身；缺失父目录仅按需补 `1` 次详情（优先复用预取首文件详情及完整父链），收到 HTTP `401`/授权失效优先保留类型化认证错误并终止本地核对。 |
| **115 名称转换与特殊根** | `/`、`\` 逐组件转为全角；Windows 额外转换 `< > : " | ? *`、控制字符、末尾点／空格并给保留设备名前缀 `_`（POSIX 保持可用字符，不截断路径）。已知特殊根（根或祖先含字面分隔符）保存原始组件并在范围锁、全量扫描及重启单文件生成中使用同一输出根；Windows 同名冲突使用启动期缓存的系统大小写映射（`K` 与 `K` 共存），不可表示或转换后实际撞名仅局部失败保旧目标。 |
| **未知候选与缺项保护** | 未知视频候选按稳定父目录 ID 与去扩展名名称保护（父目录已知护该父目录，父目录未知护跨目录同名，双未知护全根；生成资格与缺项清理资格独立判断，不将保护性暂停计为规则跳过）。 |
| **OpenList／本地扫描边界** | OpenList 分页在首尾保留目录与文件名原始空格，强制校验响应非空、各页 `total` 一致（防中途归零或漂移）、每页条目数完整（兼容单页全量返回）、名称合法且跨页不重名，任何异常报错保护子树并保留本地文件。本地来源扫描按 `os.Stat` 识别符号链接／目录联接并递归同步，同时仅在 `!entry.IsDir() && stat.IsDir()` 且未命中排除规则时沿逻辑祖先链检测自指／互指循环，命中即记录目录失败避免无限递归；目录软链仅允许只读扫描与生成 STRM，本地源侧元数据删除、目录补建与回写上传均经 `syncscope.EnsureLocalPathWithinRoot` 校验真实路径仍严格位于配置的 `SourcePath` 内，越界即拦截并记录失败（持久化同步目录在上传执行阶段复检 `SyncPath.RemotePath`）。 |
| **115 增量目录复用与本地核对证据** | 增量复用同 `(账号, 来源, 同步目录)` 的持久目录路径与父子关系（全量／临时重确认）；若上次需落库同步的 `ledger_status` 非 `completed`（如 `interrupted`/`failed`）则本轮跳过 `historicalPaths` 重建目录位置，同时以 `TypeFile` 位置事实交叉核对 `TypeDir` 并在单文件／Webhook 更新 115 位置时级联清理矛盾父目录及后代 `TypeDir` 缓存。完整预取详情祖先链供同轮复用，进程重启从数据库加载已入账路径。处理“远端缺失时上传”或清理本地时，须先于 `cleanupProtected(dir, true)` 完成当前目录的父目录存在确认（`confirm115LocalUploadParent`），避免受保护子目录导致直属元数据被误删；并依赖本轮完整直接子目录列表（`stdir=1` 仍保留合法文件参与原始校验后过滤、空列表须验证响应父 ID 与位置一致）、旧目录 ID 查询及逐级补查确认缺失（`data=[]`、`{}`、`null` 不作缺失证明；附属目录按 `strm/sync/sync_config_validate.go:uploadDirNames` 白名单且宿主要在原位，不递归重建普通祖先）。远端目录探测不得把认证失败当作目录不存在并继续向上探测或建目录（115／百度／OpenList 均保留原认证错误链，确保本地核对立即停止处理剩余文件）。发现同目录 ID 矛盾位置标整根扫描不完整。 |
| **百度增量移动与保护** | 每日首次全量以服务器当地自然日内已成功完成的全量任务为准；增量按 `has_more` 推进游标，以稳定 `fs_id` 确认移动时先写新路径事实再淘汰精确旧账本（增量缺项不触发缺项清理）。全量扫描发现目录移动但新位置读取失败时，按稳定 `fs_id` 关联并同时保护旧、新子树本地文件与账本（无法界定旧范围时暂停整根缺项清理）。 |

## 触发与 Cron

| 触发入口 | 适用范围 | 结果 |
| --- | --- | --- |
| `POST /api/sync/start` | `enable_cron=true` 且无自定义 Cron 的保存型同步目录 | 将各目录加入对应来源队列 |
| `POST /api/sync/path/start` | 指定保存型同步目录 | 将该目录加入对应来源队列 |
| `POST /api/sync/path/full-start` | 指定保存型同步目录 | 携带全量意图入队；取得目录范围后置 `is_full_sync=true` |
| 全局 STRM Cron | 同 `POST /api/sync/start` | 调用 `StartSyncCron()` 入队，不直接执行同步 |
| 同步目录自定义 Cron | `enable_cron=true` 且 `sync_paths.cron` 非空 | 由 `SyncCron` 独立注册并入队 |
| `POST /api/sync/manual` | 临时目录（`is_file=false`）或单文件（`is_file=true`） | 目录以临时任务进入来源队列；单文件以 `source=manual` 直接入队 `StrmGenerationPipeline` |

普通 Cron 表达式按[服务端运行时区](../operations/deployment.md#部署选择与持久化边界)解释。

- **互斥与代次隔离**：STRM 与刮削均执行全局／自定义 Cron 互斥（配置自定义表达式的目录由自定义 Cron 管理，全局跳过）；保存配置先完整读取校验再按代次发布，未变条目保留下次执行时间，非定时字段修改不推迟 `@every` 计划，应用失败通过 `warnings` 反馈而不回滚已提交数据。
- **任务调度正交性**：媒体库 Cron（`scheduler/cron/media_library.go`）拥有独立的 Emby/Jellyfin 固定 EntryID，普通保存仅重载本端且不取消在途同步；全局整点维护同时清理请求统计并调用 `playback.CleanupStaleScheduled` 执行 115 多端播放维护（不创建 `sync` 记录，关闭开关即跳过，细节见 [115 多端播放链路](playback-and-preload.md#115-多端播放链路)）；媒体刷新与 Webhook 由 [媒体库同步](emby-library-sync.md) 独立执行。

## 按来源队列

```text
HTTP / Cron / Telegram (taskcontrol)
          │
          ▼
按 (source_type, account_id) 的内存同步队列（进程级并发上限 4；单队列容量 50）
          │  去重 (sync_path_id-strm_sync / source_path_id-strm_sync)、容量检查、取消
          ▼
SyncStrm 创建 sync 记录并执行
          ├── 写入 STRM、元数据下载与上传任务
          ├── 发布同步任务 SSE 与同步日志
          └── 前台生成完成后按变化触发 Emby/Jellyfin 刷新与关联刮削
```

- **并发、去重与暂停／取消**：按 `(SourceType, AccountId)` 延迟创建内存队列（无账号回退 `SourceType`），同队列内串行、跨队列并发且受进程级信号量（默认上限 `4`）控制；通道与等待集合容量均为 `50`（进程重启不恢复未执行等待项）。重复入队返回状态冲突（全局批量同步逐项处理不整批失败）；`POST /api/sync/path/stop` 对等待项直接移除、对运行项调用 `SyncStrm.Stop()` 取消 context，最终结果以执行器写入的 `sync` 记录为准（预取 worker 不直接发布终态；失败收尾用独立有界 context 等待进度并落库）。

## `sync` 记录与执行状态

- **状态值与结果模型**：整数状态 `0` 待处理、`1` 进行中、`2` 已完成、`3` 失败、`4` 部分完成、`5` 扫描不完整、`6` 已取消；子状态区分处理网盘文件与本地核对。`scan_summary_json`（热列，保存处理计数与缺项清理摘要，对外 JSON 仍以 `scan_result` 暴露）与 `scan_failures_json`（冷列，仅存在失败时落库，聚合去重后的扫描失败原因，保护诊断脱敏并按唯一目录计数；未知目录文件数不计作失败数，列表与首屏查询绝不读取该列）。
- **目录边界、根定位与作用域暂停**：`SyncStrm` 仅处理目录同步（手动单文件已统一交由 `StrmGenerationPipeline` 处理）；执行器先取得 `syncscope` 范围并完成 115 根定位与范围交接，再按同步目录作用域引用计数（`SuspendScope`）暂停受影响的上传／下载候选并将过滤条件下推至 SQL，不暂停全局传输队列（同步完成／退出后立即释放并唤醒，细节见 [下载队列与共同生命周期](upload-and-strm-processing.md#下载队列与共同生命周期)）。
- **元数据时间与校验规则**：
  - **115 官方时间基准**：外部接口 `upt`/`utime`（仅缺失／零值回退 `uppt`/`ptime`）为协议秒级时间，入库与内部对比统一转为 **UTC Unix 毫秒 `int64`**（本地 `Chtimes` 通过 `time.UnixMilli` 还原）。启用对比且远端严格较新触发下载（本地新且允许上传触发回传，字段见 [115 上传增强](upload-and-strm-processing.md#115-上传增强)）；跨网盘与本地 `mtime` 相等判定统一使用 `helpers.SameSecondUnixMilli` 做整秒对齐，mtime 不同但大小相同且远端有 SHA1 时流式计算本地 SHA1（前后复核大小与精确 `ModTime().UnixNano()` 防哈希期间文件变化），SHA1 相同则免传输仅对齐 mtime。
  - **下载安全发布与去重**：先写同目录临时文件并校验大小与可信摘要（百度列表 `md5` 为云端哈希不参与内容校验；大小 `0` 仅接受空文件；仅补缺发布强制依赖硬链接能力，不支持则失败不退回覆盖）。入队前仅对保存型目录（非零 `sync_path_id`）按 `(source, source_type, account_id, sync_path_id)` 分页预过滤活跃任务；临时同步无 `sync_path_id` 时不能使用同步目录预过滤，交由创建入口以相同来源、账号与 `local_full_path` 作为范围兜底防互阻，并发由下载表部分唯一索引兜底。本地复制写临时文件时算摘要并二次复核源文件与目标身份。
- **本地核对特有保护**：
  - `MemorySyncCache.localPathIndex`、排除路径集合、失效视频映射与空目录父路径记录在 Windows 下统一按大小写折叠键对齐，且驱逐非 owner 记录不误清同路径胜出者；空目录删除始终跳过同步目标根 `TargetPath` 与输出根 `LocalBaseDir`；
  - 上传缺失元数据前必查 `source=strm_sync` 同本地路径活跃上传任务（不缩窄账号／目录范围，DB 失败即止）；
  - 启用“网盘不存在的元数据：上传”且允许清理时，对于已确认远端视频及元数据均缺失的失效 STRM 版本，自动清理同目录仅属于该失效 STRM 的专属 NFO／同名及后缀图片（保留存活版本与共享季海报／`tvshow.nfo`）。
- **提交水位、账本分页与留存清理**：完整成功前台结果与 `last_sync_at` 同事务提交（全量成功清 `is_full_sync`，失败／取消保留该标记给下次重试；启动恢复将遗留待处理／进行中任务标失败并将对应 `is_full_sync` 复位 `false`）。非临时同步目录每轮同步仅执行一次 `sync_files` 账本可读性校验（`ensureSyncLedgerReadable` 单次 `LIMIT 1` 探测，不再逐文件查询 `SELECT id`）；账本按 ID 分页（每页核对提交后逐页清缓存）并遵循 [`local_file_path` 规则](../reference/database-schema.md#sync_files)。`sync` 记录与日志统一按 **7 天**自动留存清理（仅删终态且非在途后台账本记录，含孤儿 `sync_*.log` 扫描），权威规则见 [历史数据自动留存与手动清理](../operations/database.md#历史数据自动留存与手动清理)。

## 生成结果与后台账本

前台生成结束提交结果、数量与 `finish_at`（DB 列 `finished_at`，所有 `syncs` 时间戳均为 UTC Unix 毫秒 `int64`）后立即发送最多一次生成完成通知，随后将 `SyncFile` 差异与 115 同步根祖先链（`sync_root_evidences`）交接后台独立服务 context 异步落库：

- **三状态与耗时**：`ledger_status` 独立维护 `pending`/`running`/`completed`/`failed`/`interrupted`/`not_required`（临时同步与前台失败置 `not_required`；部分完成／扫描不完整仍更新已确认文件并保留失败范围内旧账本），`total_duration_ms` 覆盖从 `created_at` 到生成与后台保存全结束的毫秒耗时（不计异步元数据传输、Emby 扫库与刮削）。后台保存失败不回退 `last_sync_at` 或额外触发全量；重启将遗留 `pending`/`running` 标为 `interrupted`（不补造耗时），停机先止收并在关日志前等待后台最多 `10s`（已退出者留 `5s` 保存终态）。
- **日志与删除临界区**：任务日志等待通知、后台保存与下游提交全结束后才关闭；生成结束后用户即可删除历史（后台仅跳过后续状态事件广播，不重建已删记录，详见 [实时事件](realtime-events.md#日志-tailer-与事件字段)）。
- **115 同步根证据发布**：正常同步根定位的完整祖先链仅在文件账本成功提交后发布新根链（供 [本地文件和目录资料](emby-library-sync.md#本地文件和目录资料) 使用）；响应确认根／祖先身份冲突时立即使旧根失效。

## 相互影响的操作如何排队

完整同步、手动生成、上传后处理、Webhook 与刮削写 STRM 前均经 `internal/syncscope` 在**数据库事务之外**一次申请所需范围保护，避免多步移动死锁：

- **范围与符号链接解析**：判断依据包含同步目录 ID、同 `(来源, 账号)` 远端目录与本地输出路径（含父子目录与不同账号写入同一本地路径；独立刮削另锁实际新旧目标允许同目录不同影片并发；配置非位置与 Cron 开关免范围锁）。本地符号链接／Windows 句柄／目录联接在每次申请保护时实时解析真实路径并保留尾部点／空格前缀（绑定真实根后若子链接指向保护范围外则拒绝写入保旧文件；配置修改／删除遇旧路径断链无法解析时退回全局等待后放行修改／删除，不删除本地文件）。
- **逻辑位置快照与版本号**：完整同步基于进程内逻辑位置版本号复用冷／热 `SyncFile` 位置快照（每页 `≤ 256` 条；仅大小、mtime、签名或 `updated_at` 变化不使快照失效；构建前后及获锁后必核版本号）。同 `(handle.Config, sync_path_id)` 与同版本号的并发冷查询由进程内单飞合并（使用独立查询上下文并在全部等待者取消时中止）；写者推进版本或登记位置写屏障时即时标记并淘汰在途单飞查询，防止过期分页回填缓存。
- **PG 锁序与范围持锁寿命**：等待始于读取旧记录前并持续至后台保存／操作退出（慢通知与下游提交不延锁）；排队可取消且不提前暂停传输队列。PostgreSQL 删除同步目录与文件账本批量写（含仅刷时间批次）必须在修改来源记录前先取得与 [物理快照与身份版本](emby-library-sync.md#物理快照与身份版本) 一致的索引保护顺序（`syncPathPositionTransaction` 在事务内先获取 `LockEmbySourceMutationTx`，再登记进程内位置写屏障并将释放回调延后至事务提交／回滚退出之后，避免多写者等待 DB 锁期间拉长读者阻塞且不暴露未提交中间态）。只读页面、播放请求与媒体库刷新不等待同步。

## 完成后的协作边界

- 完整保存型同步**仅当**新增 STRM 或新增元数据下载任务时，向已启用且允许刷新的 Emby／Jellyfin 提交刷新协调器任务；**仅当**新增 STRM 时经 `syncstrm.SetStrmSyncCompleteCallback` 触发关联刮削路径入队（无新增不触发，临时同步两类均不触发）。
- 目录监控、Webhook、上传后、刮削整理与手动单文件生成统一走 `strm_generation_tasks`，严禁伪造 `sync` 记录或插入来源队列；目录配置修改／删除的异步排队与查询见 [后台目录操作](../reference/sync-path-api.md#后台目录操作)。

## 任务受理与命令批次

HTTP 与 Telegram（`internal/scheduler/telegram/`）共用 `taskcontrol.EnqueueSync/EnqueueScrape`（`internal/scheduler/taskcontrol/`）入队并沿用来源队列去重与容量上限：

- Telegram 的同步目录和刮削目录列表按 ID 升序。
- **命令与全量传递**：Telegram 无参数或 `#0` 选全部分类目录，`#ID` 选单目录，逐项反馈受理与拒绝（状态直读已知来源内存队列，不逐目录轮询）；强制全量意图仅在执行器取得并复核范围后置 `is_full_sync=true`（等待取消或入队拒绝不改标志）。
- **批次跟踪与通知上限**：每项已入队任务拥有独立结果观察句柄（正常／部分／不完整／失败／等待取消／运行取消／队列停止各终结一次；先达的执行终态不被后到取消覆写；运行取消持位至实际退出）。命令批次先登记计数再发任务、提交结束封闭批次，在锁外累加计数并唤醒独立 worker；进程内最多保留 `128` 个待汇总批次（满则拒绝新受理）。批次结束经 `SystemAlert` 串行发送（`15s` 总预算，停机与恢复维护先停准入、排空再取消汇总），Telegram 展示「任务批次已结束」及 6 项独立计数字段（`本次未加入` 对应受理拒绝，不与执行失败合并；不包含批次 ID、模式、范围或耗时）。

## 不变量

- 刮削／同步 Cron 共用统一互斥与代次发布入口，旧计划回调不得在新代次发布后准入；HTTP 与 Cron 只能经来源队列入队，不得绕过队列直跑完整同步。
- 同 `(SourceType, AccountId)` 队列内同目录同任务类型排队或运行期间至多存在 1 个内存任务；全进程并发受共享上限控制；`strm_generation_tasks` 不得伪造 `sync` 记录。
- `is_full_sync` 仅由全量入口在持范围后置 `true`（成功清除、运行失败／取消保留、启动恢复清 `false`）；停止信号不得伪造“已完成”终态。
- 115 元数据对比、下载与时间回写统一以官方修改时间为准；内容相同（SHA1 一致）不因秒级差异重传；哈希期间文件变化立即中止；远端及本地均缺失的失效 STRM 专属元数据不得作为新增回传。
- 单文件生成不得绕过名称与父目录排除；正则按原始大小写匹配，普通名称忽略大小写。

## 验证方式

- **核心同步与 115/百度/OpenList/Local 扫描与清理**：运行 `(cd backend && go test -race ./internal/strm/sync ./internal/strm/config ./internal/syncscope)`，覆盖目录 failure 去重、缺页保护、异常条目隔离、本地元数据回传／失效清理、百度移动保护、名称正则排除与断链配置修正。
- **队列、Cron、任务批次与模型记录**：运行 `(cd backend && go test -race ./internal/scheduler/cron ./internal/scheduler/taskcontrol ./internal/scheduler/directoryops ./internal/scheduler/telegram)` 与 `(cd backend && go test ./internal/models -run 'Test.*(Sync|Delete)')`。
- **驱动详情与前端验证**：按 [验证说明](../engineering/verification.md) 运行 `internal/cloud/v115/openapi`、控制器（`internal/web/controllers/`）及前端同步页 Vitest 回归。
