# STRM Webhook 与任务查询

> 职责：定义外部程序提交 STRM 生成／删除 Webhook 任务及查询、取消 STRM 任务的 API、字段、响应与幂等边界。
>
> 权威范围：本文档维护 6 个规范 STRM Webhook 与任务管理接口契约；入队后的多 worker 管道与 STRM 处理流程见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)，鉴权规则见 [认证会话](../architecture/authentication-sessions.md)。
>
> 修改时机：修改 STRM Webhook 路由、鉴权、请求字段、批量上限、幂等哈希、父子任务、取消或刷新状态契约时必须更新本文档。
>
> 相关代码：`backend/internal/controllers/strm_webhook.go`、`backend/internal/controllers/strm_results.go`、`backend/internal/requests/strm_webhook.go`、`backend/internal/requests/strm_results.go`、`backend/internal/syncstrm/webhook_service.go`、`backend/internal/models/strm_generation_task.go`。

本文说明外部程序及内部自动化脚本通过规范 REST API 提交 STRM 生成／删除任务、查询任务进度以及取消在途任务的接口契约。旧单端点 `POST /api/strm/webhook` 与历史字段 `refresh_emby` 已硬切换下线。

Webhook 提交入口仅负责参数校验与持久化入队（零 HTTP N+1、零同步写盘、零同步调用媒体服务器），实际 STRM 写入／删除、`SyncFile` 更新、强相关元数据下载及 Emby / Jellyfin 刷新均由后台事件驱动的多 worker `StrmGenerationPipeline` 异步完成。

## 入口和鉴权

6 个规范路由统一挂载于受保护的 `/api` 路由组（`JWTAuthMiddleware()`）：

| 能力 | 方法与路径 | 成功状态 | 说明 |
| --- | --- | --- | --- |
| 单文件触发 | `POST /api/strm/webhook/files` | `202 Accepted` | 提交单个文件的 STRM 生成（`upsert`）或删除（`delete`）任务；支持 `sync_path_id` 或独立 `directory_upload_rule_id`。 |
| 批量文件触发 | `POST /api/strm/webhook/files/batch` | `202 Accepted` | 批量提交最多 `200` 个文件的 STRM 生成／删除任务，自动创建 `batch_files` 父任务及各 `file`/`file_delete` 子任务。 |
| 目录触发 | `POST /api/strm/webhook/directories` | `202 Accepted` | 提交目录扫描父任务（`directory_scan`），由后台 worker 异步递归扫描目录并拆分文件子任务。 |
| 任务列表 | `GET /api/strm/tasks` | `200 OK` | 分页查询 STRM 任务列表（默认只列出顶层任务，支持多维筛选）。 |
| 任务详情 | `GET /api/strm/tasks/:id` | `200 OK` | 查询单条任务详情、子任务状态汇总与脱敏错误信息；支持 `?include_children=true` 与 `?request_id=...`。 |
| 取消任务 | `POST /api/strm/tasks/:id/cancel` | `200 OK` | 取消待执行或运行中的任务及其活跃子任务，并实时中止正在执行的上下文。 |

鉴权方式：

- 同时接受 **API Key**（推荐 `X-API-Key: qms_xxx` 请求头，或仅在无法设置请求头时使用 `?api_key=` 查询参数）与 **浏览器登录会话**（Cookie 会话写请求需同时满足同源与 CSRF 校验）。
- 未提供有效凭据时返回 HTTP `401`（`AUTHENTICATION_REQUIRED` / `AUTHENTICATION_INVALID`），详见 [认证会话](../architecture/authentication-sessions.md)。
- API Key 在 Web 页面「系统设置 → 账号与安全 → API Key」中创建，完整密钥仅在创建响应返回一次，后端仅存储哈希。

## 处理边界与支持来源

- **支持四类存储来源**：`115`、`baidupan`、`openlist`、`local`（可通过 `source_type` 显式限定或由目标 `sync_path_id` / `directory_upload_rule_id` 推断）。
- **禁止外部指定本地输出路径**：顶层及 `items[]` 中的 `local_path` 只要非空即返回 `400 / INVALID_REQUEST`。本地 STRM 输出路径只能由匹配的同步目录或独立目录监控规则计算。
- **严格保留 115 原始空格**：`remote_path`、`path`、`file_name`、`directory_path` 不做 `TrimSpace`，完整保留 115 文件夹与文件名可能存在的首尾空格。
- **同步目录自动匹配**：未提供 `sync_path_id`（且单文件接口未提供 `directory_upload_rule_id`）时，后端按 `source_type` / `account_id` 筛选候选同步目录，并使用远端路径做最长前缀匹配：
  - 未命中任何同步目录 → 返回 `400 / INVALID_REQUEST`。
  - 最长前缀同时命中多个同步目录 → 返回 `400 / INVALID_REQUEST`，调用方须显式提供 `sync_path_id` 或补充 `source_type`/`account_id`。
  - 批量接口未提供 `sync_path_id` 时，所有条目必须匹配到同一个同步目录，否则返回 `400 / INVALID_REQUEST`。
- **路径边界与对象定位**：
  - 远端路径必须位于目标同步目录（或目录监控规则）的 `remote_path` / `remote_root_path` 之下，禁止路径穿越（`..`）或文件名含路径分隔符。
  - 仅提供 `pick_code` 无法定位文件，必须提供 `remote_path`、`path + file_name` 或 `file_id` 至少一组。
  - 对路径型来源（`baidupan`、`openlist`、`local`），允许直接将完整远端路径传入 `file_id` 或 `remote_path`。
- **零 HTTP N+1**：三个写入口入队期间不发起远端网盘查询或媒体服务器请求；对只提供 `file_id` 且缺少路径／PickCode 的 115 任务，由后台 worker 在执行阶段补查远端详情。
- **单批上限**：`POST /api/strm/webhook/files/batch` 硬上限 `MaxStrmWebhookBatchSize = 200` 条；超过 `200` 或为空时直接返回 `400 / INVALID_REQUEST`。
- **后处理默认关闭**：`download_meta` 与 `refresh_media_servers` 默认均为 `false`，需显式开启。

## 请求字段

### 1. 单文件：`POST /api/strm/webhook/files`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `sync_path_id` | `uint` | 否 | 同步目录 ID；显式提供时校验与 `source_type` / `account_id` 一致。 |
| `directory_upload_rule_id` | `*uint` | 否 | 目录监控规则 ID（正整数）；可用于触发绑定或独立（`sync_path_id=0`）规则的 STRM 生成。 |
| `source_type` | `string` | 否 | `115`、`baidupan`、`openlist`、`local`。 |
| `account_id` | `uint` | 否 | 账号 ID，用于缩小自动匹配范围或校验归属。 |
| `action` | `string` | 否 | `upsert`（默认，创建 `file` 任务）或 `delete`（创建 `file_delete` 任务删除对应 STRM 及绑定记录）。 |
| `remote_path` | `string` | 条件必填 | 完整远端文件路径（自动拆分为 `path` + `file_name`，保留 115 空格）。 |
| `path` | `string` | 条件必填 | 文件所在远端目录路径；与 `file_name` 组合定位。 |
| `file_name` | `string` | 条件必填 | 文件名；不得含 `/`、`\` 或空字节。 |
| `file_id` | `string` | 条件必填 | 远端文件 ID（115 文件 ID 或路径型来源完整路径）；未提供 `sync_path_id` 时单靠 115 `file_id` 无法自动匹配同步目录。 |
| `pick_code` | `string` | 否 | 115 PickCode 辅助字段，不可单独用于定位。 |
| `parent_id` | `string` | 否 | 父目录 ID。 |
| `file_size` | `int64` | 否 | 文件大小（字节，非负）。 |
| `sha1` | `string` | 否 | 文件 SHA-1。 |
| `mtime` | `int64` | 否 | 文件修改时间戳（非负）。 |
| `download_meta` | `bool` | 否 | 是否下载同名强相关元数据（`base + 扩展名` 及 `base-thumb + 扩展名`），默认 `false`。 |
| `refresh_media_servers` | `bool` | 否 | 是否在产生 STRM 或元数据变更后提交 Emby / Jellyfin 刷新，默认 `false`。 |

可选请求头：`Idempotency-Key`（最长 `256` 字符，禁止含 `\r`、`\n`、`\x00`）。

### 2. 批量文件：`POST /api/strm/webhook/files/batch`

顶层字段：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `sync_path_id` | `uint` | 否 | 同步目录 ID；省略时所有 `items[]` 必须命中同一同步目录。 |
| `source_type` | `string` | 否 | `115`、`baidupan`、`openlist`、`local`。 |
| `account_id` | `uint` | 否 | 账号 ID。 |
| `action` | `string` | 否 | 批量默认动作：`upsert`（默认）或 `delete`；单个 item 可覆写自身 `action`。 |
| `download_meta` | `bool` | 否 | 顶层统一控制是否下载同名元数据，默认 `false`。 |
| `refresh_media_servers` | `bool` | 否 | 顶层统一控制是否刷新媒体服务器，默认 `false`。 |
| `items` | `array` | 是 | 文件条目数组，`1–200` 条；每项字段同单文件的 `action`、`remote_path`、`path`、`file_name`、`file_id`、`pick_code`、`parent_id`、`file_size`、`sha1`、`mtime`。 |

约束：

- `items[]` 内**禁止**设置 `download_meta` 或 `refresh_media_servers`，否则整个请求返回 `400 / INVALID_REQUEST`。
- 当至少有 1 条合法项时返回 `202 Accepted`，单项非法错误记录在 `data.results[i].error` 中，不影响其余合法项入队。
- 当 **全部条目均被校验拒绝** 时，返回 HTTP **`422 Unprocessable Entity`**、`error_code: "STRM_BATCH_ALL_REJECTED"`，并在 `data` 中保留完整的 `WebhookSubmitResult`（含逐项 `results`、`failed_count` 与 `request_id`）。

### 3. 目录触发：`POST /api/strm/webhook/directories`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `sync_path_id` | `uint` | 否 | 同步目录 ID；省略时必须提供 `directory_path` 或 `remote_path`。 |
| `source_type` | `string` | 否 | `115`、`baidupan`、`openlist`、`local`。 |
| `account_id` | `uint` | 否 | 账号 ID。 |
| `directory_id` | `string` | 条件必填 | 远端目录 ID；与 `directory_path` / `remote_path` 至少提供一个。 |
| `directory_path` | `string` | 条件必填 | 远端目录路径（优先于 `remote_path`），必须位于同步目录 `remote_path` 内。 |
| `remote_path` | `string` | 条件必填 | `directory_path` 的兼容字段，未传 `directory_path` 时采用。 |
| `download_meta` | `bool` | 否 | 目录内所有拆分出的文件子任务继承该开关，默认 `false`。 |
| `refresh_media_servers` | `bool` | 否 | 目录内全部子任务完成且有变更后由父任务统一提交一次媒体刷新，默认 `false`。 |

## 幂等、去重与 `Idempotency-Key`

- **活跃状态去重**：`request_hash` 仅对活跃状态（`pending`、`running`、`finalizing`、`waiting_children`）去重。历史任务已进入终态（`completed`、`skipped`、`failed`、`cancelled`）后，相同请求会归档旧哈希并创建新任务。
- **顺序无关批量哈希**：批量请求在去除重复项并按规范化条目键排序后计算 `webhook:batch:v2:<sha256>`，相同条目集合以不同顺序提交仍命中同一活跃批量父任务；批次内重复出现的相同条目会复用到同一个新建子任务 ID 并标记 `reused: true`。
- **单文件与批量交叉复用**：
  - 单文件请求会先检查是否已有同一文件的活跃批量子任务，命中则直接复用该子任务。
  - 批量请求会以单次 SQL 批量查询已有活跃单文件任务（零 DB N+1）；命中项直接复用，若全部条目都复用到既有独立活跃任务则不额外创建空父任务。
- **`Idempotency-Key` 冲突保护**：
  - 传入 `Idempotency-Key` 时，按 `(scope, sync_path_id, Idempotency-Key)` 构造主哈希，同时保留内容哈希作为备选匹配。
  - 若同一个 `Idempotency-Key` 命中已有活跃批量任务，但 `download_meta`、`refresh_media_servers` 或有效条目集合与既有任务不一致，拒绝请求并返回 HTTP **`409 Conflict`**、`error_code: "IDEMPOTENCY_KEY_CONFLICT"`。

## 响应

所有响应均遵循 [公共 JSON 包络](api-response.md)，正文 `status` 与真实 HTTP 状态一致。`instance` 仅用于关联单次请求失败诊断，不替代业务 `data.request_id` 与 `data.task_ids`。

### Webhook 提交成功响应（HTTP `202 Accepted`）

```json
{
  "status": 202,
  "message": "STRM 批量任务已受理",
  "data": {
    "request_id": "strm_a1b2c3d4e5f6g7h8",
    "parent_task_id": 41,
    "task_ids": [42, 43],
    "accepted_count": 2,
    "reused_count": 0,
    "failed_count": 1,
    "results": [
      { "index": 0, "accepted": true, "task_id": 42 },
      { "index": 1, "accepted": true, "task_id": 43 },
      { "index": 2, "accepted": false, "error": "远端路径不在同步远端目录下" }
    ]
  }
}
```

关键字段说明：

- `request_id`：服务端生成的批次／请求标识（`strm_...`）；命中幂等复用时返回原活跃任务的 `request_id`。
- `parent_task_id`：批量或目录扫描父任务 ID；单文件任务或全部复用到独立单任务时省略。
- `task_ids`：本次受理或复用的任务 ID 列表。
- `accepted_count` / `reused_count` / `failed_count`：受理总数（含复用）、复用数、逐项拒绝数。
- `results[]`：与请求项按 `index` 一一对应，包含 `accepted`、`reused`（复用时为 `true`）、`task_id` 与安全校验错误 `error`。

### 批量全部拒绝响应（HTTP `422 Unprocessable Entity`）

```json
{
  "status": 422,
  "message": "批量 STRM 请求全部条目均未通过校验",
  "error_code": "STRM_BATCH_ALL_REJECTED",
  "instance": "/request-errors/...",
  "data": {
    "request_id": "strm_9x8y7z6w5v4u3t2s",
    "task_ids": [],
    "accepted_count": 0,
    "reused_count": 0,
    "failed_count": 1,
    "results": [
      { "index": 0, "accepted": false, "error": "远端路径不在同步远端目录下" }
    ]
  }
}
```

### 错误码汇总

| HTTP 状态 | `error_code` | 说明 |
| --- | --- | --- |
| `400` | `INVALID_REQUEST` | JSON 格式错误、缺少定位字段、`local_path` 非法、批量超 `200`、越界或匹配歧义。 |
| `401` | `AUTHENTICATION_REQUIRED` / `AUTHENTICATION_INVALID` | 缺失或无效的会话／API Key。 |
| `404` | `RESOURCE_NOT_FOUND` | 显式指定的 `sync_path_id` 或 `directory_upload_rule_id` 不存在。 |
| `404` | `STRM_TASK_NOT_FOUND` | 查询或取消的 STRM 任务不存在。 |
| `409` | `IDEMPOTENCY_KEY_CONFLICT` | `Idempotency-Key` 已被不同参数或条目集合的活跃任务占用。 |
| `409` | `STRM_TASK_NOT_CANCELLABLE` | 任务已处于终态（`completed`/`skipped`/`failed`/`cancelled`），无法取消。 |
| `422` | `STRM_BATCH_ALL_REJECTED` | 批量请求全部条目校验失败，`data` 返回逐项拒绝原因。 |
| `500` | `INTERNAL_ERROR` | 数据库或未分类内部错误。 |

## 任务查询与取消

### 1. 分页查询任务列表：`GET /api/strm/tasks`

查询参数（全部可选）：

- 分页：`page`（默认 `1`，`1–1000000`）、`page_size`（默认 `20`，`1–100`）。
- 关联筛选：`id`、`parent_task_id`、`upload_task_id`、`sync_path_id`、`directory_upload_rule_id`、`request_id`（最长 `128` 字符）。
- 枚举筛选：
  - `status`：`pending`、`running`、`finalizing`、`waiting_children`、`completed`、`skipped`、`failed`、`cancelled`。
  - `source`：`upload_completed`、`webhook`、`remote_exists`、`scrape`。
  - `task_type`：`file`、`file_delete`、`batch_files`、`directory_scan`。
  - `source_type`：`115`、`baidupan`、`openlist`、`local`。

说明：未传 `parent_task_id`、`id`、`upload_task_id`、`request_id` 时，默认仅返回顶层任务（`parent_task_id = 0 OR NULL`），按 `id DESC` 排序。

### 2. 查询单条任务详情：`GET /api/strm/tasks/:id`

- 路径参数 `id` 可为正整数任务 ID，或在携带 `?request_id=...` 时传 `0` 按 `request_id` 查找。
- 查询参数 `include_children=true` 时，返回 `children[]` 完整子任务摘要列表；对 `batch_files` 与 `directory_scan` 父任务，响应始终附带 `child_summary`（按 `total/pending/running/finalizing/completed/skipped/failed/cancelled` 汇总）。

任务摘要 `StrmTaskSummary` 安全字段（不暴露 `pick_code`、`request_hash` 等内部字段）：

- 基本与归属：`id`、`parent_task_id`、`upload_task_id`、`sync_path_id`、`directory_upload_rule_id`、`request_id`、`source`、`task_type`、`source_type`、`path`、`file_name`、`directory_path`。
- 状态与诊断：`status`（批量父任务在子任务全部结束前为 `waiting_children`）、`skip_reason`、`error_message`（经 `helpers.RedactSensitiveLog` 脱敏后的失败说明）。
- 进度与变更计数：`total_items`、`accepted_items`、`failed_items`、`skipped_items`、`changed_items`、`new_meta_items`。
- 媒体刷新：`refresh_media_servers` 与计算字段 `refresh_status`：
  - `not_requested`：未请求媒体刷新。
  - `pending`：等待任务执行或汇总完成。
  - `retrying`：处于 `finalizing` 且已有重试计数，等待刷新退避重试。
  - `submitted`：刷新目标已成功提交给媒体服务器调度队列。
  - `no_changes`：任务已完成但未产生 STRM 或元数据变更，无需刷新。
  - `skipped`：任务已跳过、失败或取消，未提交刷新。
- 时间戳：`created_at`、`updated_at`（Unix 秒）。

### 3. 取消任务：`POST /api/strm/tasks/:id/cancel`

- 可取消 `pending`、`running`、`finalizing`、`waiting_children` 状态的任务；对父任务会级联取消全部活跃子任务，并立刻触发 `StrmGenerationPipeline` 取消在途 worker 的 `context.Context`。
- 返回 HTTP `200` 及 `{ "task": StrmTaskSummary, "cancelled_task_ids": [...], "already_cancelled": false }`；任务已处于非可取消终态时返回 `409 / STRM_TASK_NOT_CANCELLABLE`。

## 调用示例

单文件生成（115 / 百度 / OpenList / 本地通用）：

```bash
curl -X POST "http://127.0.0.1:12333/api/strm/webhook/files" \
  -H "Content-Type: application/json" \
  -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" \
  -H "Idempotency-Key: release-2026-001" \
  -d '{
    "sync_path_id": 1,
    "action": "upsert",
    "remote_path": "/Media/Anime/Show/S01E01.mp4",
    "download_meta": true,
    "refresh_media_servers": true
  }'
```

批量文件（最多 200 条，支持混合 `upsert` / `delete`）：

```bash
curl -X POST "http://127.0.0.1:12333/api/strm/webhook/files/batch" \
  -H "Content-Type: application/json" \
  -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" \
  -H "Idempotency-Key: batch-2026-001" \
  -d '{
    "sync_path_id": 1,
    "download_meta": true,
    "refresh_media_servers": true,
    "items": [
      { "remote_path": "/Media/Anime/Show/S01E01.mp4" },
      { "action": "delete", "remote_path": "/Media/Anime/Show/S01E01.old.mp4" }
    ]
  }'
```

目录触发与任务查询／取消：

```bash
curl -X POST "http://127.0.0.1:12333/api/strm/webhook/directories" \
  -H "Content-Type: application/json" \
  -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" \
  -d '{
    "sync_path_id": 1,
    "directory_path": "/Media/Anime/Show",
    "download_meta": true,
    "refresh_media_servers": true
  }'

curl -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" \
  "http://127.0.0.1:12333/api/strm/tasks/41?include_children=true"

curl -X POST -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" \
  "http://127.0.0.1:12333/api/strm/tasks/41/cancel"
```

## 不变量

- 禁止通过请求中的 `local_path` 控制服务端本地写入路径；所有输出路径均由受管同步目录或独立目录监控规则派生。
- Webhook HTTP 入口只做校验与入队，不得在请求内同步执行网盘详情查询、STRM 写入或媒体服务器刷新。
- `POST /api/strm/webhook/files/batch` 单批硬上限为 `200`，且全部条目校验失败必须返回 `422 / STRM_BATCH_ALL_REJECTED`（不得返回 `200`/`202` 掩盖整批拒绝）。
- 批量幂等哈希必须顺序无关；同 `Idempotency-Key` 携带不同参数或条目集合命中活跃任务时必须返回 `409 / IDEMPOTENCY_KEY_CONFLICT`。
- 任务摘要与详情响应不得暴露 `pick_code`、`request_hash` 或未脱敏的原始内部错误。
- `refresh_media_servers=false` 时不提交任何媒体服务器刷新；为 `true` 且批量／目录扫描任一子任务失败时，父任务失败且不提交父累计刷新集合。

## 验证方式

- 修改 Webhook 入口、批量幂等、任务列表／详情或取消逻辑后，运行 `(cd backend && go test ./internal/controllers/ -run 'TestStrm(Webhook|Tasks|Cancel)' ./internal/syncstrm/ -run 'Test(Webhook|StrmGenerationPipeline)')`。
- 修改路由鉴权后，运行 `(cd backend && go test ./internal/app/ -run 'TestRouter|TestAPIKey')`。
