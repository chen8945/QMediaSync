# 上传和 STRM 后处理流程

> 职责：定义泛型有界上传／下载队列、115 OSS 分片与断点续传、目录监控上传、STRM 纯核心双管道生成及源文件清理的状态流转。
>
> 权威范围：本文档维护传输队列、上传增强、目录监控与 STRM 后处理契约；播放直链解析、统一 STRM 预加载与 115 多端播放见 [播放直链、预加载与多端隔离](playback-and-preload.md)，运行参数与日志脱敏见 [配置、密钥与日志](../operations/configuration.md)，外部 Webhook 字段见 [STRM Webhook](../reference/strm-webhook.md)，历史留存清理见 [数据库运维](../operations/database.md#历史数据自动留存与手动清理)。
>
> 修改时机：修改传输队列并发与暂停／停机、115 OSS 上传／秒传等待、目录监控多路复用与稳定队列、STRM 双管道或源文件清理条件时必须更新本文档。
>
> 相关代码：`backend/internal/transfer/`、`backend/internal/strm/upload/`、`backend/internal/strm/sync/`、`backend/internal/cloud/v115/openapi/`、`backend/internal/cloud/baidupan/`、`backend/internal/cloud/openlist/`、`backend/internal/models/dbupload.go`、`backend/internal/models/dbdownload.go`、`backend/internal/models/strm_generation_task.go`、`backend/internal/models/directory_upload*.go`、`backend/internal/web/controllers/directory_upload.go`、`backend/internal/web/controllers/strm_webhook.go`、`backend/internal/scrape/`。

## 上传队列执行

上传与下载队列的并发调度、候选预留和 115 收尾统一封装在 `backend/internal/transfer/` 中，基于泛型有界队列 `transfer.Queue[T]`（`queue.go`）配合执行器（`upload_runner.go`、`download_runner.go`、`upload_115.go`、`upload_finalize.go`）运行，并通过 `transfer.RegisterHooks()` 与数据库模型解耦协作。一个 worker 同步处理单一任务的文件准备、上传和完成收尾；115 秒传等待在队列模式下采用**非阻塞延迟重排**（冷却期间自动退回 `pending` 释放并发名额，不阻塞其他 115 小文件及百度/OpenList 上传任务）。配置入口见 [上传队列并发与网盘速率](../operations/configuration.md#上传队列并发与网盘速率)。

- **条件领取与收尾抢占**：上传普通任务执行前通过数据库条件更新抢占等待态任务；远端完成任务使用 `5 → 6`（`remote_completed_pending_finalize → remote_completed_finalizing`）原子抢占，收尾失败回退 `5`，绝不重新传输文件。
- **限流与参数快照**：上传请求复用网盘全局限流器（上传并发不倍增 115 QPS 额度）；秒传等待和校验参数在操作入口捕获同一不可变快照。
- **多网盘并发与认证恢复**：
  - **百度网盘**：共用按账号缓存客户端与请求级 Token 快照，同账号上传可并发传输；上传响应返回非空 `path` 时强制核验与目标 `remote_full_path` 一致，拒绝因远端冲突触发静默自动重命名后误判完成或删源。
  - **OpenList**：共用按账号缓存客户端并在锁外传输与保存 Token；并发 `401` 按 `(客户端, 地址, 凭据)` 去重刷新（登录接口本身返回业务码 `401` 直接判凭据失效，不再重试）。OpenList 普通网络错误或超时重试预算保持 `0`；仅业务码 `401` 允许 `1` 次认证恢复重发（重新读取完整文件并保留 multipart 文件名、目标路径与原选项），任务退出须等待已触发的刷新与 Token 回写完成，边界见 [账号授权与更换](../reference/account-authorization.md#openlist-登录与-token-回写)。`As-Task: true` 异步上传提交后强制要求返回非空任务 ID 并持久化至 `upload_tasks.remote_task_id`（同源文件目录重扫替代 403/5xx 失败任务时继承既有 `remote_task_id`，暂停或停机恢复时直接续等而不重复 PUT；STRM 来源提交前记录源文件大小与纳秒修改时间，收尾前若本地已变更则跳过 `os.Chtimes` 以免掩盖本地新修改）。若提交响应尚未到达成功终态，全部 `UploadOpenListFile` 来源必须经 `/api/task/upload/info?tid=<id>` 严格核对任务 ID 一致、解析浮点 `progress` 并按上游 `tache` 状态机确认达到成功终态（`state=2`；`state=4/7` 为失败终态、`state=5` 为可重试过渡态）后才标记上传完成、进入 STRM 收尾或删除本地源文件；上游任务失败、取消、长时间无进度停滞、`403` 无权限、`404` 缺失、ID 不一致或缺失任务 ID 均按上传失败处理且绝不删源（明确失败、缺失、停滞超时或 ID 错配时清空 `remote_task_id` 以便重试重传）。对续等或继承历史 `remote_task_id` 收到 `state=2` 的任务，标记成功前必须额外经 `/api/fs/get` 核实目标远端文件实际存在、非目录、大小一致且（若远端返回明确 `SHA1`/`MD5` 且本地文件未变）哈希一致；远端文件已缺失或内容不符时清空 `remote_task_id` 并按上传失败处理以触发后续重传，绝不误删唯一本地源文件。
- **历史任务留存**：`upload_tasks`、`download_tasks`、`upload_sessions` 与 `strm_generation_tasks` 的定时留存与安全保护规则统一由 [历史数据自动留存与手动清理](../operations/database.md#历史数据自动留存与手动清理) 维护；手动清空已完成与失败上传队列（`ClearUploadSuccessAndFailed`）复用同一套待清理源文件（仅已完成有效上传）、待补发 STRM 与活跃 STRM 依赖保护，不提前删除仍需收尾清理的上传任务；手动清空待上传队列（`ClearPendingUploadTasks`）同样保护 `replaced_remote_file_id` 非空的覆盖补传任务，防止清空队列导致远端已删旧文件缺少补传副本。

### 下载队列与共同生命周期

上传与下载队列各在进程内初始化一次，共用 `transfer.Queue[T]` 的名额管理、候选 ID 去重预留、事件即时唤醒、空闲指数退避与暂停引用计数：

| 机制 | 行为边界 |
| --- | --- |
| **候选取领与竞态防护** | 候选查询、限速等待与数据库领取均在共享状态锁外执行；候选预留不等于已执行，最终准入再次核对最新并发上限，再通过数据库条件更新领取。已被清空、取消或被他人领取的任务不会重跑；查询失败不伪装为空队列。 |
| **并发热调容** | 调大并发允许后续候选立即补位；调小并发放行已在途任务，待活跃数降至新上限以下后才接受新任务（已预留或等待速率的候选不得越过新上限）。下载由 `download_threads` 同时控制并发与启动 QPS；保存设置不重建队列实例也不解除暂停。 |
| **暂停与恢复引用计数** | 网页手动暂停与全局挂起（`Suspend`）只撤销尚未准入的候选，在途任务继续完成，仅当全局挂起计数归零且用户仍意图运行时恢复派发（不解除用户手动暂停或数据库维护门禁）。单目录同步采用**作用域暂停引用计数**（`SuspendScope`），按受影响的账号 `account_id`、同步目录 `sync_path_id`（或无账号无目录 ID 时的 `source_type`）登记，并将排除条件下推到候选领取与失败重试的 SQL `WHERE NOT (...)`（防队头阻塞、放行其他账号与媒体提取等无关任务、不修改全局 `running` 状态、不推送全站暂停 SSE，释放时立即唤醒队列）。泛型 `Queue[T]` 为作用域挂起、释放与 `TriggerIdleRetryCheck` 维护单调作用域代次（`scopeEpoch`），在无待派发任务时通过 `SuspendedScopesWithEpoch` + `TryClaimIdleRetry` / `ReleaseIdleRetry` 校验代次一致性，防止 SQL 查询期间释放作用域导致过期快照锁死空闲自动重试。 |
| **优雅停机排空** | `Shutdown(ctx)` 拒绝新任务、取消执行上下文并将取消传递到下载／上传、HTTP、取链与媒体提取，锁外等待在途 worker 真正退出；由本执行者持有且确认取消的进行中任务退回等待态并保留重试预算。超时须明确返回未退出错误，不得先关闭数据库。普通 `Start()` 不会自动解除 `Shutdown`；仅维护回滚恢复等显式路径可在确认排空后调用 `Reopen()` 重建执行上下文并 `Start()` 恢复派发。 |

## 115 上传增强

STRM 元数据回传的根目录识别与层级保留见 [同步记录与执行状态](sync-orchestration.md#sync-记录与执行状态)；所有上传入口在创建任务时写入不可变的 `remote_full_path`（local 模式为受配置源根目录约束的本地目标路径，不作为远端身份展示），`remote_file_id` 在完成前保持空。

### 秒传、OSS 分片与断点续传矩阵

| 阶段／机制 | 核心规则与数据契约 |
| --- | --- |
| **初始化与 `preid`** | 先调用 `/open/upload/init`；`preid` 按 115 规范计算文件前 `128 KiB` 的 SHA1。未命中秒传且开启等待策略时，以 `upload_rapid_wait_interval_seconds`（默认 `60s`）为初始间隔重试 init；当 `upload_rapid_wait_max_interval_seconds`（默认 `900s`）大于初始间隔时启用有界 `2×` 退避并叠加 `±10%` 对称抖动（设为 `0` 或等于初始间隔保持固定间隔不抖动）；由单调时钟计算的 `upload_rapid_wait_timeout_seconds`（默认 `1800s`，`0` 为不限时长；单次重试 init 均受剩余总预算 `context.WithTimeout` 约束，末次探测预留 `min(15s, timeout/4)` 请求窗避免默认 `1800s` 丢失第 5 次探测或睡满 `0` 预算发起无界请求，预算耗尽按超时结束并保留上次有效调度结果，父 `ctx` 取消优先于预算耗尽，剩余预算充足时的单次网络超时仍按接口错误返回）与跨重启累计的 `upload_rapid_wait_max_attempts`（默认 `5` 次，`0` 为不限次数，文件变更重置会话清零）先到先触发（均设为 `0` 不等待）。在 `UploadQueue` 队列调度下，冷却期间先在短锁内原子复核全局开关并登记单调冷却时间与总截止时间（与待收尾退避共用单一唤醒定时器，手动暂停保留冷却进度，仅停机全量清理、清空待上传按存续精准裁剪已删任务（保留覆盖补传任务冷却进度）、仅热关闭秒传等待策略时立即唤醒；停机打断在途探测保留 `rapid_waiting` 会话与 `rapid_wait_until`，重启恢复复用持久化 `rapid_wait_until` 折算剩余预算（已过期零探测立即收口、未过期以 `policy.Timeout` 封顶防壁钟回拨），并按 `last_init_at` 推算本轮剩余冷却避免重启提前消耗重试次数）再经条件更新 `WHERE id = ? AND status = 1` 退回 `pending` 释放并发名额（`upload_sessions.status = rapid_waiting`，展示阶段仍为 `rapid_waiting` 且保留首次 `started_at` 与 `new_session` 续传态）；冷却到期唤醒后若本地 `(size, mtime_ms)` 与父目录未变，直接复用持久化 `FileSha1`/`Preid` 且跳过重复路径与父目录查询（零大文件重复哈希、不放大 115 QPS），超 500 条冷却任务走无水合游标批扫描。`upload_rapid_wait_min_size` 控制进入阈值、`upload_rapid_wait_force_size` 仅覆盖最小大小阈值允许进入等待（进入后遵循统一次数与时长上限），`upload_rapid_wait_skip_upload` 决定等待结束后是否跳过真实上传（若 `replaced_remote_file_id` 非空，即覆盖冲突已删远端旧文件，则无论超时或次数耗尽均强制禁用跳过上传以防远端丢文件）。 |
| **秒传结果补齐** | 官方秒传只保证返回 `file_id`，成功后按 `file_id` 查详情补齐 PickCode、SHA1、大小与官方修改时间（`upt`/`utime` 优先，缺失／零值回退 `uppt`/`ptime`）并记 `upload_result=rapid_upload`。`remote_sha1` 只采信远端详情或完成 callback 返回值（绝不拿本地 SHA1 兜底）。`strm_sync` 上传需以远端官方时间同步本地元数据，详情失败即失败；目录监控上传可用 init 的 `file_id` 兜底入队后由 STRM worker 补齐。 |
| **OSS Multipart 与 `upload_sessions`** | 非秒传使用 OSS multipart 并固定携带 `sequential=1` 使对象完成时产出可供 115 校验的 SHA1。默认 part size 为 `32 MiB`，按 `9999` 分片上限动态放大并向上取整到 `1 MiB`；实时上传速率由 `upload115SpeedSampler` 基于 Go 单调时钟计算（bytes/s，免疫系统壁钟跳变）。首次创建后在 `upload_sessions` 持久化 part size、OSS `upload_id`、本地文件签名（`<file_size>:<local_mtime_ms>:<file_sha1>:<preid>`，毫秒基准）、115 调度字段与进度。 |
| **双层断点续传** | 恢复时先调 115 `/open/upload/resume`（取消／超时退出保留有效断点，不判会话失效），再用 OSS `ListParts` 跳过已完成分片。若本地大小、mtime、SHA1 或快速签名变化，在同一 `upload_sessions` 保存新签名、清空旧调度／`upload_id`／进度并标 `session_expired_restarted` 后同次执行重走 init；若 OSS 报 `NoSuchUpload`/`InvalidUploadId`，清空旧 `upload_id` 与进度标 `session_expired_restarted` 后复用当前 115 调度重建 multipart。 |
| **Callback 透传与 STS 脱敏** | `CompleteMultipartUpload` 必须原样 Base64 编码 115 返回的 `callback`（数组取首项）与 `callback_var` 传给 `x-oss-callback`／`x-oss-callback-var`，由 OSS 展开 `${bucket}`／`${object}`／`${size}`／`${sha1}`／`${x:...}`（后端不得提前展开或注入非 `x:` 字段）。若 `state=false`、缺远端 ID／PickCode 或无法解析则上传失败，错误记入 `upload_sessions.complete_callback_error`，不创建 STRM 任务。当次 STS 凭据仅经私有诊断上下文随错误链保护，日志脱敏见 [日志行为与脱敏](../operations/configuration.md#日志行为与脱敏)。 |

## 目录监控上传

目录监控上传引擎（`backend/internal/strm/upload/`）强制仅支持 **`115`、`baidupan`、`openlist`** 三类账号（规则校验强制要求 `account.source_type == rule.source_type`，拒绝 `local` 等来源）与两种运行模式：

- **绑定模式（`sync_path_id` 非空）**：关联已有同步目录，上传完成后生成 STRM 并更新 `sync_files`；同步目录删除选用 `detach` 时自动复制快照转为独立规则。
- **独立模式（`sync_path_id IS NULL`）**：无需绑定同步目录即可运行——`strm_enabled=false` 时走**纯上传模式**（在 `task.CompleteUpload()` 持久化成功之后，经 `models.InvokeDirectoryUploadPureUploadCleanupHook(task.ID)` 触发 `directoryupload.CleanupSourceAfterPureUploadSuccess` 走统一源文件清理链路）；`strm_enabled=true` 时按规则 `local_strm_path` 与独立 STRM 配置生成 STRM，**零写入 `sync_files`**，并经双轨路径映射触发媒体库刷新。自 schema `75` 起已删除 `sync_paths.directory_upload_enabled` 列，运行时直接加载 `directory_upload_rules.enabled = true`。
- **接口入口**：规范管理接口为 `GET/POST /api/directory-uploads`、`GET/PUT/DELETE /api/directory-uploads/:id`、`POST /api/directory-uploads/:id/{bind,unbind,scan,enabled}` 与按同步目录批量触发扫描 `POST /api/directory-upload/sync-paths/:sync_path_id/scan`（详情见 [同步目录与目录监控 API](../reference/sync-path-api.md#独立目录监控规则接口10-个端点)）。写接口持久化后经按 `ruleID` 单飞合并的零长锁热重载收敛（无全局 `reloadMu` 跨规则阻塞），控制器有界等待 `2s`，遇慢网盘删除或大目录 baseline 时转后台继续收敛并通过响应 `warnings` 提示而不拖垮 HTTP 请求。规则视频最小阈值统一使用 `min_video_size_bytes`（可空 `*int64`，`NULL` 为库内唯一继承哨兵）。

### 共享运行时与监听模式选择

全进程采用零每规则协程泄漏的共享基础设施，防呆拒绝同一同步目录下空关键字段、重复组合、重叠启用监控根及父／子规则嵌套（规则配置、防抖、重载锁外退出与不重建健康规则机制沿用一致比较边界）：

| 组件／模式 | 核心机制与资源边界 |
| --- | --- |
| **`watchMultiplexer`** | 全进程仅维护 **1 个** OS `fsnotify.Watcher` 按监控根前缀多路复用活动规则；去重合并同路径高频事件，由有界异步池（默认 `2` 路）在锁外执行磁盘 I/O。监控根目录被移删时记录异常，恢复并重存同配置可重建。 |
| **`StabilityScheduler` & `StabilityQueue`** | 全局 `2` 路 worker 队列跟踪候选，`os.Stat`／`EvalSymlinks` 全在锁外执行。允许监控目录内 symlink 指向普通文件，但扫描、稳定性检查与入队前均通过 `EvalSymlinks` 复核真实目标仍在 `monitor_path` 内；稳定签名格式 `v1:size:mtime_ns`，固定内置常量 `2s` 检查间隔、`15s` 稳定窗口与连续 `3` 次不变后入队（与 `30s` 轮询间隔同于运行期固化的常量，schema `75` 已移除旧表死列）。 |
| **`scanExecutor`** | 启动查漏（`startup_scan_enabled`）、`30s` polling 与 fsnotify 新目录补偿共用并发上限为 `2` 的执行器，按 `rule_id + clean(root)` 去重合并。 |
| **监控模式（`auto` / `fsnotify` / `polling`）** | `auto` 在 Linux 下先经 mount info 识别 `nfs`/`cifs`/`smb`/`fuse` 并切 `polling`，再通过 `/proc/self/fdinfo` 检查 inotify `max_user_watches`/`max_user_instances` 是否已达（加本规则后）`80%` 阈值，超限则切 `polling`（非 Linux 仅在 fsnotify 初始化失败时回退）；`fsnotify` 强制监听（失败即规则启动失败）；`polling` 维护 `relative_path -> source_fingerprint` 快照每 `30s` 错峰轮询（`startup_scan_enabled=false` 时先建 baseline 不处理存量文件；partial 扫描错误不覆写完整 baseline）。 |

默认忽略隐藏路径、`.part`/`.tmp`/`.download`/`.aria2`/`.torrent` 临时后缀、`@Recycle`/`#recycle`/`.Trash`/`.Trashes` 目录及规则 `ignore_patterns`（不会默认忽略 `.nfo`/`.jpg`/`.png` 等元数据扩展名）。

### 远端冲突、去重保护与账本状态机

1. **三层防重入保护**：
   - **内存 TTL 去重**：fsnotify 候选按 `rule_id + relative_path + source_fingerprint` 做 `recently queued` 缓存；已确认终态按同键做终态缓存，均复用 `processed_cache_ttl_seconds` 减少事件风暴（强制重扫绕过内存缓存）。
   - **持久化账本（`directory_upload_processed_files`）**：`scope_hash` 采用 `v2` 摘要（仅含 `rule_id + account_id + monitor_path + remote_root_path + remote_root_id`，不含 `sync_path_id`，保证绑定／解绑切换零重复上传并兼容 `v1` 回填）。
   - **DB 活跃查询 + 部分唯一索引**：创建上传任务前按调用方 context 检查 `source=directory_monitor + local_full_path + active`（`pending`/`uploading`/`remote_completed_*`）的本地活跃上传，DB 查询失败或取消时必须返回错误停止入队，绝不可将查询失败解释为“无活跃任务”；表级部分唯一索引按 `source + source_type + account_id + 真实目标身份`（115 优先父 ID + 原名，其余按完整路径）兜底防并发重插。
2. **远端同名处理**：先检查同目录同名文件（配置远端根目录、查找、删除与上传统一保留原始首尾字面空格，仅在判空时检查 `strings.TrimSpace` 而不裁剪原值，避免仅含前/后导空格的目录或文件名差异导致 `replace_conflict` 误删无关远端文件；若目标位置存在同名目录则直接报不可重试冲突），在大小一致基础上兼容明确可靠的 `SHA1`/`MD5` 校验，确认一致时创建已完成态任务（`upload_result=remote_exists`）并直接进入 STRM 后处理；无可靠哈希（含百度云端非真实 MD5 与 OpenList 缺失 `hash_info`）或校验不一致时不判相同，统一交由 `overwrite_mode` 决策：`skip_same` 跳过并记 `skipped_existing`、`fail_conflict` 报错停止、`replace_conflict` 先复核规则状态与远端目标无活跃冲突并写账本 `pending_replace`（同步暂存真实 `directory_upload_processed_files.replaced_remote_file_id`，确保删除远端旧文件后、建单前崩溃时，重扫认领账本可还原真实旧文件 ID 供 115 禁用秒传超时跳过，认领推进为 `queued` 或终态时清空账本暂存字段）→ 删除远端旧文件（仅成功后写任务 `upload_tasks.replaced_remote_file_id`）→ 在 `RLockDirectoryUploadCleanup → DB Transaction` 内复核规则快照后创建上传任务并推进为 `queued`（若远端旧文件已在删除期间成功删除后规则被停用、修改或删除，绝不跨远端 HTTP 持锁，亦不静默丢弃补传，而是强制剥离删源权限 `source_cleanup_status=none` 后继续入队替代上传任务以防远端丢副本且不误删本地源；当规则被删除或作用域字段变更时同步脱离规则绑定 `directory_upload_rule_id=NULL` 并清理旧 `pending_replace`，无绑定同步目录时收尾跳过 STRM 直接收敛为 `completed`；远端删除自身使用不受规则取消截断的 `30s` 独立超时，若仍遇极端断网/超时丢回包且同时规则被删除，本地源文件始终保留，按需人工补传，不留孤儿账本）。执行上传前复核当前源文件 fingerprint，变化则取消以防过期上传。

```text
discovery/stability ─▶ [replace_conflict: pending_replace] ─▶ queued (待上传/上传中)
                                                                 │
       ┌── rapid/multipart/remote_exists ────────────────────────┘
       ▼
remote_completed_pending_finalize (5) ◀──(失败回退)── remote_completed_finalizing (6)
                                                             │
       ┌── 写入 upload_tasks 终态并按结果更新账本 ─────────────┘
       ▼
uploaded_pending_strm / remote_exists_pending_strm ──▶ [入队失败: strm_enqueue_failed，下次只重入队]
       │ STRM 任务创建成功
       ▼
终态：uploaded / remote_exists （skipped_after_rapid_wait 不写终态、不生成 STRM）
```

目录监控服务启动时及运行期每 24 小时执行一次账本清理与补偿（先补偿 `cleanup pending + completed STRM` 任务，再清理无效 `queued`/超 30 天 `pending_replace`/孤儿待 STRM 及超 30 天且本地已消失的成功终态或 `failed` 记录；同逻辑接入每日 `04:00` 数据库维护）。

## STRM 统一纯核心、双管道与源文件删除

全系统 STRM 生成收口为**唯一纯核心 + 存储驱动接口 + 双执行管道**（彻底消除多套重复生成代码与临时刮削同步记录清理）：

- **唯一 STRM 纯核心（`backend/internal/strm/sync/core_*.go`）**：
  - `StrmPathResolver`（`core_path_resolver.go`）：统一远端路径规范化、115 原始父链与 Windows/POSIX 本地输出路径计算（名称含字面分隔符／特殊字符转换遵循 [同步编排](sync-orchestration.md#范围和对象)）。
  - `FilterEvaluator`（`core_filter.go`）：统一视频／元数据扩展名、最小体积、精确名称与正则排除评估。
  - `StrmContentBuilder` 与 `StrmWriter`（`core_content_writer.go`）：统一四类来源 STRM 内容构造、base URL 尾斜杠规范化（不回写共享配置）、内容比对与原子写入。
  - `CollisionResolver` 与 `NormalizedPathLockTable`（`core_collision.go`）：统一同名冲突选主（官方修改时间最新优先，相同按 FileID 排序）与平台大小写目标锁。
  - `RefreshCollector`（`core_refresh_collector.go`）：统一变更收集与媒体库刷新目标聚合。
- **最小存储驱动与可选能力接口（`driver_interface.go`）**：`StorageDriver` 仅定义 7 个核心方法（`115`、`baidupan`、`openlist`、`local` 全实现）；按特性拆分 4 个可选接口：`Flat115Scanner`、`IncrementalScanner`（百度）、`PathDetailResolver`（115）与 `DirByPathLister`（115）。
- **双执行管道**：
  - **批量同步管道（Bulk Sync，`SyncStrm`）**：承接保存型与临时同步的全量／增量目录对账、缺项清理及后台 `SyncFile` 更新（见 [同步编排](sync-orchestration.md)）。
  - **事件驱动多 worker 生成管道（`StrmGenerationPipeline`，`generation_pipeline.go` + 外部入队与直写入口 `generation_enqueue.go`）**：承接上传完成、远端已存在、STRM Webhook（含 `upsert`/`delete`）、刮削整理（`source=scrape`）与手动单文件同步（`source=manual`，通过 `local_target_dir` 持久化本地输出根目录并复用 `GenerateDirect`）等文件／批量／目录任务；默认 `2` 路（有界支持 `2–4` 路）worker，入队通过 `models.NotifyStrmGenerationEnqueued()` → `syncstrm.NotifyStrmGenerationQueue` 即时唤醒（保留兜底轮询），支持 `POST /api/strm/tasks/:id/cancel` 实时取消在途任务与子任务（所有涉及父子两行的事务均严格先锁父行再改子行防 PG 并发死锁；取消父任务原子级联取消全部活跃子项，取消 `pending`/`running` 单个子任务在活跃父任务下推进父跳过计数且不重复计入已 `finalizing` 子项）。不创建 `syncs` 记录、不进入按来源同步队列；对未绑定同步目录的独立规则与手动单文件任务**零写入 `sync_files`**（手动单文件同步亦不触发媒体库刷新）。

### 单文件后处理、元数据复制与刷新提交规则

| 场景／阶段 | 关键规则 |
| --- | --- |
| **详情补齐与百度快速路径** | 文件级任务缺名称、路径、父 ID、PickCode、mtime、大小或 115 SHA1 时补齐后写入：115 用 `file_id`；OpenList／百度用创建时的完整远端路径；百度 STRM 基础地址无法解析时按“内容为空”错误路径失败，不写入无效 STRM。**百度新上传快速路径**：同进程内若 `xpan/file/create` 返回非空 `fs_id`、正数 `mtime` 且路径／大小齐全，直接以 `fs_id` 作内部播放定位值（写入兼容定位字段，`SyncFile.file_id` 仍使用完整远端路径）跳过路径补查；重启或重试后仍按路径补详情。历史无完整路径的 `strm_sync` 任务仅在缺失时按新 `file_id` 查一次 115 详情且不回写上传任务。 |
| **同名视频与旧路径安全清理** | 同目标路径存在多视频时先过滤排除项再按 `mtime`/FileID 选 owner（non-owner 仅更新远端记录不写 STRM 也不触发刷新）；115 批内带名称转换目录先行撞名检查并保留原始父链组件，仅必要时按 ID 补查。同文件移动／重命名在释放新路径目标锁后再获取旧路径目标锁（消除双向移动 AB-BA 死锁），按同步目录收窄后的 `LocalBaseDir`/`ScopeLocalRoot` 校验边界，并在**全平台**经 `os.SameFile` 排除同物理文件（大小写不敏感文件系统与硬链接）；随后核对旧路径剩余视频与磁盘内容归属——内容已指向其他文件时保留不删，仍有剩余兄弟视频时原子切换重写为胜出版本，无剩余且归属一致时再删除旧 `.strm`；旧 STRM 清理失败仅记日志，不令任务失败也不回滚 DB 指针。 |
| **入队事务与范围锁** | 上传后 STRM 入队在事务外准备远端详情与会话并等待至多 `30s` 同步范围（持范围到入队结束），随后**在同一数据库事务**使用 `tx` 完成 `strm_generation_tasks` 入队与 `directory_upload_processed_files` 终态更新，遵守 [SQLite 单连接配置](../operations/database.md#引擎与初始化)。 |
| **115 Webhook 小批列表缓存** | 开启元数据下载时按 `(账号, 同步目录, 父目录)` 复用本小批完整父目录列表至多 `5 秒`；遇到可能改写 115 目录或 OSS 上传及请求失败时立即按目录（未知位置按账号）失效，写后确认必取新响应。 |
| **元数据复制与原子发布** | `upload_metadata=true` 的元数据上传完成后先复制本地源文件到 STRM 本地路径（先于源文件清理执行，校验 `source=directory_monitor` 与 fingerprint 且对 symlink 复核仍在监控根内），与下载任务均写入目标同目录临时文件后优先通过**硬链接**（明确不支持如 FAT/exFAT 返回 `EPERM` 时尝试原生不覆盖重命名）发布；两者均不可用直接失败，不退回覆盖写。剧集刮削要求 NFO 必需、海报可选，复用同一份实有文件清单。 |
| **媒体库刷新提交** | 非 Webhook 任务在写入前冻结本端索引已有真实 ServerID，STRM 新增或变更后提交 item 定向刷新（定位不到回退关联媒体库；未绑定同步目录按路径映射与 `locations_json` 匹配媒体库，详见 [媒体库同步](emby-library-sync.md#刷新目标解析)）；Webhook 任务仅当 `refresh_media_servers=true` 且有变化时提交（批量／目录仅在全部子任务成功时由父任务提交一次，详情见 [STRM Webhook](../reference/strm-webhook.md)）。 |

### 过滤与跳过结果

- 文件级、目录展开与 Webhook 后处理统一按配置顺序检查名称排除、正则排除、父目录命中与最小文件大小（同名文件先过滤再选主；命中规则记为“已跳过”及原因，不写 STRM、不下载元数据、不触发刷新与源文件删除）。
- 根目录本身被排除时直接跳过且不枚举子项（总数与跳过数保持 `0`）；父任务分别统计完成、失败与跳过数量：全跳过终态为 `skipped`、完成与跳过混合为 `completed`（仅对实际变化收尾）、任一失败则为 `failed`。参数／权限／远端／DB 错误保留 `failed`。

### 后处理配置何时生效

- `StrmGenerationPipeline` 按批领取待处理与待收尾任务并在执行前统一读取涉及目录或独立规则的生效配置；批内修改全局或目录 STRM 配置从下一批生效。
- **独立文件收尾与 `finalizing`**：独立文件正常生成后直接完成；仅当写入后刷新媒体库提交失败时保存持久目标并进入 `finalizing`（按 `5000ms` 退避只重试未成功端，不重新生成 STRM 或清源）。其余非取消收尾错误将 `running` 标记 `failed` 保留现场。
- **目录删除与上传记录缺失**：关联同步目录已删除时遗留任务记失败并保留已生成文件（不再刷新或清源）；关联上传记录已被清空时，若其余信息足额则继续生成 STRM 并跳过源文件清理，仍依赖上传记录核验的本地元数据任务单独失败。

### 源文件安全清理契约

目录监控规则 `delete_source_after_success` 默认关闭；开启时**必须同时满足全部条件**才删除本地源文件并逐级向上删除空父目录（绝不删除 `monitor_path` 根目录）：

1. 上传任务 `source = directory_monitor`、`source_cleanup_status = pending`、`status = completed` 且 `upload_result` 为 `rapid_upload`、`multipart_uploaded` 或已确认签名的 `remote_exists`（`skipped_after_rapid_wait` 不触发）；上传任务状态变更全部采用带当前状态守卫的定向 `Updates`（严禁整行 `Save` 覆写已取消的 `source_cleanup_status`，且已取消任务不可被在途 worker 复活为完成态；取消、替代失败任务与非删源 STRM 终态及时收敛 `pending → none` 并清理孤儿会话）；远端完成定位校验按来源区分：115 仍要求非空 `remote_file_id` 或 `remote_pick_code`，百度／OpenList 路径型来源在纯上传与 STRM 后源文件清理阶段允许以非空 `remote_full_path` 作为远端完成定位依据。
2. 若规则开启 STRM（`strm_enabled=true`），同一 `upload_task_id` 最新（按 ID）的 STRM 任务须为 `completed` 文件任务且无其它活跃／待收尾关联任务（新任务跳过、失败或取消均不清理）；若规则为纯上传（`strm_enabled=false`），**严格在 `task.CompleteUpload()` 持久化成功之后**触发 `CleanupSourceAfterPureUploadSuccess(task.ID)`（与 STRM 后清理、补偿重试共用单一 `cleanupSourceAfterStrmSuccess` 实现，绝不在写库完成前删源）。
3. **根边界与并发锁序防护**：清理统一持有 `models.RLockDirectoryUploadCleanup()` 重读数据库确认 `pending`、规则处于启用态（`enabled=true`）且启用删源，先对 `monitor_path` 执行 `EvalSymlinks` 并经 `os.OpenRoot(realRoot)` 打开受根目录约束的句柄——先以 `root.Lstat(rel)` 确认中间路径无逃逸并区分类型（常规文件经 `root.Open(rel)` + `f.Stat()` 验 `os.SameFile` 与 `source_fingerprint` 后 `root.Remove(rel)`，防路径/符号链接逃逸并缩小校验与删盘窗口；软链条目经 `EvalSymlinks` 确认真实目标仍在 `realRoot` 内且指纹一致后删除软链本身），空父目录在同一 `root` 内经 `root.Lstat` 确认为真实目录（非软链）后逐级 `root.Remove` 遇 `"."` 即停；删盘完成后立即释放读锁，再执行带 `WHERE source_cleanup_status = 'pending'` 条件的 DB `Updates`。全部规则变更（含停用 `enabled=false`）与删除入口在开启 DB 事务前获取写锁 `models.LockDirectoryUploadCleanupMutation()` 并撤销既有待删源意图（严守 `CleanupMutationLock → DB Transaction` 单调锁序，防 SQLite AB-BA 死锁与校验后删盘竞态）。

清理失败仅更新 `source_cleanup_status` 与 `source_cleanup_error`，绝不回滚远端文件、已完成上传任务或已生成 STRM；服务启动与每 24 小时维护会自动补偿 `cleanup pending + completed` 遗漏项。

## 不变量

- 上传／下载队列的条件领取必须幂等；并发热调容、普通暂停与作用域暂停不得重复执行或打断已准入任务，单目录同步的作用域暂停必须下推 SQL `WHERE NOT (...)` 放行无关账号与媒体提取任务且不触发全站暂停，空闲自动重试抢占必须核对作用域代次未过期；最终停止必须取消并等待实际执行退出，维护回滚仅允许在确认排空后经 `Reopen()` 恢复。
- 断点续传必须同时恢复 115 调度与 OSS 分片 checkpoint；本地文件变更或 OSS 会话失效时同次清理重启，不得伪装续传或复用过期分片；`callback`/`callback_var` 必须原样透传给 OSS，STS 凭据不得泄露至日志。
- 115 上传后的本地时间同步必须使用远端详情官方修改时间；`remote_full_path`、`remote_file_id`、`remote_pick_code`、`remote_sha1` 与执行直链语义互不复用；远端 `remote_exists` 兼容明确可靠的 `SHA1`/`MD5` 校验，无可靠哈希（含百度云端非真实 MD5 与 OpenList 缺失 `hash_info`）时不判相同、统一交由 `overwrite_mode` 决策；纯上传与 STRM 后源文件清理对 115 要求 `remote_file_id` 或 `remote_pick_code`，对百度／OpenList 路径型来源允许以非空 `remote_full_path` 作为远端完成定位依据。
- 文件级 STRM 补齐按驱动能力路由：115 用 `file_id`，百度／OpenList 用完整远端路径（仅同进程具备完整创建响应元数据的百度新上传可跳过补查）。
- 目录监控不得在 fsnotify／扫描协程直接上传；稳定性复核、持久化 `v2` `scope_hash` 账本与数据库部分唯一索引共同保证幂等；STRM 入队与目录账本更新必须在事务外备齐数据后于同一事务内提交。
- 源文件清理（含纯上传模式）必须在 `CompleteUpload` 持久化后经 `os.OpenRoot` 根边界校验与 `RLockDirectoryUploadCleanup` → 条件 DB `Updates` 统一链路执行，在途上传定向更新不得复活已取消的 `source_cleanup_status`，清理失败不得回滚远端或 STRM。

## 验证方式

- **传输队列与多网盘并发**：运行 `(cd backend && go test -race ./internal/transfer ./internal/models ./internal/cloud/baidupan ./internal/cloud/openlist)`，覆盖并发热调容、暂停恢复、作用域挂起代次、纯上传后置清理钩子、定向更新防复活、OpenList `401` 重发及 SQLite 单连接并发隔离。
- **目录监控与 STRM 双管道**：运行 `(cd backend && go test -race ./internal/strm/upload ./internal/strm/sync)`，覆盖多路复用、稳定性检查、`v2 scope_hash`、绑定／解绑与 `os.OpenRoot` 源文件安全清理、规则变更互斥、失效引用、元数据硬链接／不覆盖重命名与 `sync_files` 零写入；修改 PG 行为时在设置隔离 `QMS_TEST_POSTGRES_DSN` 后运行 `(cd backend && go test -tags=integration ./internal/strm/sync)`。
- **刮削与前端联动**：运行 `(cd backend && go test ./internal/scrape)` 覆盖剧集／电影刮削与 STRM 联动；前端目录监控改动按 [验证说明](../engineering/verification.md) 运行对应 Vitest 与静态检查。
