# 实时事件（SSE）

> 职责：定义全局事件、日志流和同步任务详情的 SSE 协议、快照回放与断线恢复边界。
>
> 权威范围：本文档维护 SSE 消息语义与事件总线契约；代理配置与同源排障见 [反向代理与 SSE](../operations/reverse-proxy.md)，认证与 API Key 见 [认证会话](authentication-sessions.md)，日志轮转与脱敏见 [配置、密钥与日志](../operations/configuration.md#日志行为与脱敏)。
>
> 修改时机：修改 SSE 路由、事件 payload、快照回放、日志 tailer、`stream_epoch:sequence` 或浏览器降级边界时必须更新本文档。
>
> 相关代码：`backend/internal/httpapi/sse.go`、`backend/internal/realtime/`、`backend/internal/logging/stream/`、`backend/internal/web/controllers/{event_stream,log_stream,sync_task_stream}.go`、`frontend/src/composables/{useRealtimeEvents,useSyncTaskStream,useLogBuffer,useLogScroll}.ts`、`frontend/src/components/log/AppLogViewer.vue`。

QMediaSync 使用 Server-Sent Events（SSE）向浏览器单向推送实时状态；写操作仍通过受鉴权与 CSRF 保护的 HTTP API 执行。

## 路由和同源要求

所有实时路由位于 `/api` 鉴权组，浏览器使用同源 Cookie 会话或 API Key 查询参数鉴权（生产同 origin 托管，Vite 开发服务器代理 `/api`，不支持跨 origin Cookie SSE 或额外轮询替代）：

| 路由 | 用途 |
| --- | --- |
| `GET /api/events/stream` | 全局队列、刮削、目录操作、同步记录与版本更新状态事件 |
| `GET /api/logs/stream?path=...&cursor=...&file_id=...` | 指定日志文件的批次增量与恢复提示 |
| `GET /api/logs/catch-up?path=...&cursor=...&file_id=...` | 按完整行分页补读断线缺口（每页 `≤ 500` 条、软预算 `64 KiB`） |
| `GET /api/logs/old?pos=...&direction=...` | 静态历史日志翻页与初始 EOF 快照 |
| `GET /api/logs/view?path=...` / `GET /api/logs/download?path=...` | 在线纯文本预览（`inline`、`nosniff`、`no-store`、Range）与完整文件下载 |
| `GET /api/sync/task?sync_id=...` | 不读取结果 JSON 的任务基本信息 |
| `GET /api/sync/tasks/:id/result` / `failures` | 独立扫描结果摘要与失败分页（默认 `100`、上限 `200` 条） |
| `GET /api/sync/tasks/:id/stream` | 同步任务详情的状态 `snapshot`、`task_patch`、`complete`、`resync_required`、`error` |

每条流响应设 `text/event-stream`、`Cache-Control: no-cache` 与 `X-Accel-Buffering: no`。帧写出统一调用基于 Go 标准库的 `httpapi.WriteSSEEvent` 与 `httpapi.WriteSSEComment`：剥离 `event`/`id` 中的换行与 NUL 字符防止帧注入，先完成 JSON 序列化再整帧写出；建连即写注释帧，此后每 `15s` 发送注释心跳；应用停机时先关闭实时生命周期 `realtime.GlobalLifecycle.Shutdown()` 并排空 `logstream.GlobalManager.Close()`，再关闭 HTTP server。

## 全局业务事件

- **消息结构与收敛语义**：payload 保留 `event_type`、`timestamp`、`data`，语义为**至多一次通知 + HTTP snapshot 最终收敛**。收到结构性事件或原生 `EventSource` 非首次 `open` 时触发页内 HTTP 加载函数收敛（后台重连待页面重新可见后收敛；同步目录与同步记录页面收敛前重置本地 `sequence` 水位以防后端重启后被旧水位丢弃）。
- **局部补丁例外与过期防护**：`upload_queue_changed` 的 `progress`、`phase_changed`（非节流，含显式下发 `0` 以清零前端残留的 `rapid_wait_attempts`/`rapid_wait_until`）与 `source_cleanup_changed`（含 `source_cleanup_status`/`source_cleanup_error`/`source_deleted_at`）原地合并到已有行；同步记录在 HTTP 列表在途期间暂存事件于响应返回后按序合并，旧快照不得将已收到的生成或后台终态退回处理中；目录操作事件 `directory_operation_changed` 只携带已落库 `{id, status}` 并由 [后台目录操作](../reference/sync-path-api.md#后台目录操作) 接口收敛（不携带敏感命令）；版本更新状态事件 `update_status_changed` 推送轻量 `UpdateStatusSummary`（驱动侧栏「新」角标与最近检查时间），前端 `useUpdateBadge` 与 `AppUpdate` 共用 `fetchGeneration` 代次门控，防止更早发出的 `/api/update/status` HTTP 响应迟到覆盖最新 SSE 状态。
- **连接状态机与退避边界**：前端状态为 `idle` → `connecting` → `connected` → `reconnecting` → `disconnected`。仅原生 `error` 进入重连提示；若 `error` 时 `readyState === CLOSED`，立即释放 source 进入 `disconnected` 并等待下一次显式订阅；注销最后一个监听或登出清理关闭全部 source。不支持 `EventSource` 时仅提示手动刷新，不建立全局轮询。前端并发合并与提示规则见 [前端开发约定](../engineering/frontend-development.md#http-客户端响应与设置反馈)。

## 通用日志

通用日志与任务详情共用 `AppLogViewer`，遵循 `file_id + cursor` 严格文件身份一致性协议：

- **初始快照与 `file_id`**：`GET /api/logs/old?pos=-1&direction=forward` 返回从固定终点反向读取的新到旧条目、`pos`、`start_pos`、最后完整换行的 `cursor` 与基于同打开文件句柄的 `file_id`（允许 Windows 共享删除以便查看期间轮转／删除）。静态历史保留无换行尾行（`cursor: 0` 标示未完成尾行）；实时流等待换行补齐后再发布并从完整换行 `cursor` 衔接。
- **身份校验与错误码**：`catch-up` 及带显式 `cursor`／`Last-Event-ID` 的 `stream` 必须携带 `file_id`，缺失、文件替换／截断导致身份不匹配或 `cursor` 非法／越界均返回 `409 / LOG_CURSOR_INVALID`。
- **批次与恢复上限**：`log_batch` 携带 `entries`（旧→新）、末条 `cursor` 与 `file_id`（SSE `id` 即 `cursor`），达到 `100` 条、`64 KiB` 或 `100ms` 即刷出（超长单行完整独占一批）。`CLOSED` 允许 `1` 次重建恢复（未成功 `open` 前再次 `CLOSED` 即停止自动恢复），经 `catch-up` 最多补读 `20` 页（每页 `≤ 500` 条 / `64 KiB`）；持续落后切最新窗口，遇到 `LOG_CURSOR_INVALID`／截断／轮转则丢弃旧分页位置重取快照。
- **前端窗口与只读边界**：前端每 `100ms` 合并发布（上限 `2000` 行 / `~2 MiB`、最多渲染 `200` 行并缓存相邻 `2` 页历史正文、保留可见行锚点；支持按等级跨页筛选），滚动历史、慢请求与失败重试互不覆写阅读位置。具体 UI 交互约定见 [前端开发约定](../engineering/frontend-development.md)。

## 同步任务详情

同步任务状态流使用 `version 2`，仅定义 `snapshot`（`{task, log_path}`，建连先查存在性再注册订阅后重读轻量快照，仅排除冷列 `scan_failures_json` 并保留热列摘要 `scan_summary_json`，对外 JSON 字段仍为 `scan_result`；不存在发 `deleted=true` 的 `complete`）、`task_patch`、`complete`、`resync_required` 与 `error`：

- **回放协议**：进程内保留 `stream_epoch` 与最近 `64` 条 `patch`，`Last-Event-ID` 格式为 `<stream_epoch>:<sequence>`。`epoch` 变化、ID 非法或缓存缺口时由 `snapshot` 携带当前订阅水位回退，后续仅下发更高 `sequence` 的 `patch`。
- **双终态与 `2s` 落盘窗口**：生成与后台账本（`ledger_status`/`ledger_finished_at`/`ledger_error`）均终结后立即推送最终 `task_patch`，保留 **2 秒**日志落盘窗口后发出唯一 `complete`（不参与回放），客户端关闭状态流并补读最终日志快照；终态任务新连接只通过 `snapshot` 收敛。
- **降级轮询边界**：浏览器不支持 SSE 或 `source` 进入 `CLOSED` 后，仅对未终结（生成或后台仍在途）任务每 `5s` 发起非重叠轻量 HTTP 查询；遇到 `401`/`403`/`404`、明确认证／来源／CSRF 拒绝或显式停止／切换卸载时**立即终止降级轮询**且不再重建计时器。

## 日志 tailer 与事件字段

- **`logstream.GlobalManager`（`internal/logging/stream/tailer.go`）**：按绝对路径复用 tailer，默认通过父目录 `fsnotify` 事件即时唤醒读取新行（辅以 `3s` 安全兜底与 `40ms` 轮转宽限），`fsnotify` 不可用时平滑退回 `250ms` 轮询；订阅注册在释放 `Manager.mu` 后执行磁盘补读与等待；停机调用 `Close()` 彻底释放 `fsnotify` 句柄与协程。
- **完整行与边界**：历史、补读与实时 tailer 均按完整行边界推进，正常长行不设 `64 KiB`/`1 MiB` 截断上限；跨次写入的未完成尾行保留至换行到达后投递一次，不因长度触发 `resync_required`。磁盘轮转单次写入上限见 [日志行为与脱敏](../operations/configuration.md#日志行为与脱敏)。
- **同步任务事件顺序与并发临界区（`internal/realtime/sync_task_events.go`）**：
  - 同一任务普通进度每 `~1s` 节流（发布在途跳过并继续累计），强制发布与终态等待旧发布结束且仅在计数（含 `0`）**成功落库后**广播；生成终态后不再广播运行中计数，后台事件读取冻结生成快照。
  - 同一 `sync` 记录的状态发布与历史删除共用短临界区：删除等待已开始的状态发布结束；一旦确认记录已删，后续状态写入不得再广播或重建回放缓存。生成与后台均终结时清理 `sequence` 缓存，列表不得因 `sequence` 重置忽略 `deleted=true` 事件。
  - HTTP 快照、详情流与全局事件共用可空耗时字段 `net_file_duration_ms`、`local_file_duration_ms`、`generation_duration_ms`、`total_duration_ms`（`NULL` 未记录、`0` 为不足 1ms，字段语义见 [数据库 schema](../reference/database-schema.md#syncs)）。

## 不变量

- SSE 只从服务端向浏览器推送状态，写操作必须走受鉴权和 CSRF 保护的 HTTP API；全局事件为至多一次通知，列表一致性由 HTTP snapshot 兜底收敛。
- 同步任务 `patch` 仅在同一 `stream_epoch` 且缓存连续时回放，其他情况回退 `snapshot`；`complete` 不回放；日志恢复仅走 `file_id + cursor` 协议。
- 通用日志与任务流保持完整长行与真实行边界，半行补齐后只投递一次；文件缺失／替换／轮转或慢订阅溢出发送 `resync_required` 或 `409 / LOG_CURSOR_INVALID`。
- 不支持 `EventSource` 或状态流断开不得退化为全局轮询；任务详情仅对未终结任务允许 5s 降级轮询且遇 `401`/`403`/`404` 立即停轮。

## 验证方式

- **控制器与实时总线**：运行 `(cd backend && go test ./internal/web/controllers/ -run 'Test.*(Event|Stream|Log)')` 与 `(cd backend && go test -race ./internal/realtime ./internal/logging/stream)`。
- **长行、编码与跨平台文件标识**：运行 `(cd backend && go test ./internal/helpers ./internal/logging/...)`，详情与压测边界见 [验证说明](../engineering/verification.md)。
- **反代与前端联调**：按 [反向代理与 SSE](../operations/reverse-proxy.md) 验证三个 SSE 路由无缓冲、心跳及时到达及断线重连收敛。
