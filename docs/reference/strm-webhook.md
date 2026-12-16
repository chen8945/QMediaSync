# STRM Webhook 与任务查询

> 职责：定义外部程序提交 STRM 生成／删除 Webhook 任务及查询、取消 STRM 任务的 API、请求字段、幂等哈希与响应契约。
>
> 权威范围：本文档维护 6 个规范 STRM Webhook 与任务接口契约；入队后的多 worker `StrmGenerationPipeline` 见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)，鉴权细节见 [认证会话](../architecture/authentication-sessions.md)。
>
> 修改时机：修改 STRM Webhook 路由、鉴权、请求字段、批量上限、幂等哈希、父子任务、取消或刷新状态契约时同步更新本文档。
>
> 相关代码：`backend/internal/web/controllers/{strm_webhook,strm_results}.go`、`backend/internal/web/requests/{strm_webhook,strm_results}.go`、`backend/internal/strm/sync/{webhook_service,webhook_dedup,strm_task_query}.go`、`backend/internal/models/{strm_generation_task,strm_webhook_request}.go`。

旧单端点 `POST /api/strm/webhook` 与历史字段 `refresh_emby` 已硬切换下线。Webhook 入口仅做校验与持久化入队（零 HTTP N+1、零同步写盘或刷新媒体库），STRM 写入／删除、`sync_files` 更新、元数据下载与媒体刷新均由后台 `StrmGenerationPipeline` 异步完成。

## 入口和鉴权

6 个规范路由挂载于受保护 `/api` 路由组（`JWTAuthMiddleware()`）：

|能力|方法与路径|成功状态|说明|
|---|---|---|---|
|单文件触发|`POST /api/strm/webhook/files`|`202`|提交单个文件的 `upsert` 或 `delete` 任务（支持 `sync_path_id` 或独立 `directory_upload_rule_id`；未绑定同步目录的独立规则不支持 `download_meta=true`，且 `action=delete` 须提供路径/文件名）|
|批量文件触发|`POST /api/strm/webhook/files/batch`|`202`|最多提交 `200` 个文件，生成 `batch_files` 父任务及各 `file`/`file_delete` 子任务|
|目录触发|`POST /api/strm/webhook/directories`|`202`|提交 `directory_scan` 父任务，由 worker 递归扫描并拆分子任务|
|任务列表|`GET /api/strm/tasks`|`200`|分页查询（默认仅返回顶层任务，支持多维筛选）|
|任务详情|`GET /api/strm/tasks/:id`|`200`|查询单条详情、汇总与脱敏错误；支持 `?include_children=true` 与 `?request_id=...`|
|取消任务|`POST /api/strm/tasks/:id/cancel`|`200`|级联取消非终态任务及子任务并中止在途 worker 上下文|

- **鉴权**：支持 **API Key**（推荐 `X-API-Key: qms_xxx`，不可设头时用 `?api_key=`，页面仅展示一次完整密钥、后端存哈希）或 **浏览器登录会话**（Cookie 写请求需同源及 CSRF 校验）；未认证返回 `401`（`AUTHENTICATION_REQUIRED`/`AUTHENTICATION_INVALID`）。

## 处理边界与支持来源

- **支持 4 类来源**：`115`、`baidupan`、`openlist`、`local`（显式指定 `source_type` 或由 `sync_path_id` / `directory_upload_rule_id` 推断）。
- **禁止外部输出路径**：顶层及批量 `items[]` 中任一项 `local_path` 非空即**整批拒绝**为 `400 / INVALID_REQUEST`，输出路径由受管同步目录或独立目录监控规则派生。
- **保留 115 原始空格**：`remote_path`、`path`、`file_name`、`directory_path` 不做 `TrimSpace`，完整保留首尾空格。
- **目标校验与自动匹配**：
  - 同时传入 `sync_path_id` 与 `directory_upload_rule_id` 时，强制校验该规则存在且归属该同步目录（`rule.sync_path_id == sync_path_id`），不一致或不存在返回 `400 / INVALID_REQUEST`，通过则透传 `directory_upload_rule_id`；
  - 仅传未绑定同步目录的独立 `directory_upload_rule_id` 时，若显式指定了 `source_type` 或 `account_id`，强制核验与规则一致（不匹配返回 `400 / INVALID_REQUEST`）；
  - 未传 `sync_path_id`（且单文件未传 `directory_upload_rule_id`）时按 `source_type`/`account_id` 过滤并以远端路径最长前缀匹配（Windows 本地目录按候选 `source_type` 归一化匹配）；零命中、多目录歧义或批量 `items[]` 未落入同一目录均返回 `400 / INVALID_REQUEST`。
- **路径与定位约束**：远端路径必须在目标同步目录/规则根路径下，禁 `..` 与文件名含路径分隔符；不可单凭 `pick_code` 定位，须至少提供 `remote_path`、`path + file_name` 或 `file_id`（路径型来源 `baidupan`/`openlist`/`local` 允许在 `file_id` 传完整路径；仅传 `file_id` 的 115 `upsert` 任务在入队时零 HTTP N+1，由 worker 执行时补查远端详情）。**未绑定同步目录的独立规则（`sync_path_id = 0`）执行 `action=delete` 时**，因零 `sync_files` 账本且无可靠远端映射，仅凭 115 `file_id`（缺少 `remote_path` 或 `path + file_name`）在入口直接返回 `400 / INVALID_REQUEST`（零外部 I/O、不创建任务与幂等记录）。
- **批量硬限与默认开关**：`MaxStrmWebhookBatchSize = 200`（超限或空数组返回 `400`）；`download_meta` 与 `refresh_media_servers` 默认均为 `false`；执行层严格遵守入队期固化的 `refresh_media_servers` 快照（未绑定规则传 `refresh_media_servers=false` 或省略时绝不被规则默认刷新开关覆盖）；单文件命中未绑定同步目录的独立目录监控规则（`sync_path_id = 0`）时禁止开启 `download_meta=true`（返回 `400 / INVALID_REQUEST`）。

## 请求字段

可选请求头：`Idempotency-Key`（最长 `256` 字符，禁止 `\r`、`\n`、`\x00`）。

### 1. 单文件：`POST /api/strm/webhook/files`

|字段|类型|必填|说明|
|---|---|---|---|
|`sync_path_id` / `directory_upload_rule_id`|`uint` / `*uint`|否|目标同步目录 ID 或独立目录监控规则 ID（双传时校验规则存在且归属该 `sync_path_id` 并透传规则 ID；未绑定独立规则校验显式 `source_type`/`account_id` 一致性且不支持 `download_meta=true`）|
|`source_type` / `account_id`|`string` / `uint`|否|限定 `115`/`baidupan`/`openlist`/`local` 或账号，辅助自动匹配并校验与目标目录/独立规则一致|
|`action`|`string`|否|`upsert`（默认 `file`）或 `delete`（`file_delete`；未绑定独立规则 `delete` 必须提供 `remote_path` 或 `path + file_name`）|
|`remote_path` / `path`+`file_name` / `file_id`|`string`|条件|至少提供一组定位（保留 115 空格；`file_name` 禁 `/`、`\`、空字节；缺 `sync_path_id` 时单靠 115 `file_id` 无法自动匹配；未绑定独立规则 `action=delete` 仅传 115 `file_id` 缺路径/文件名返回 `400 / INVALID_REQUEST`）|
|`pick_code` / `parent_id` / `sha1`|`string`|否|115 PickCode（不可独立定位）、父目录 ID、文件 SHA-1|
|`file_size` / `mtime`|`int64`|否|非负字节数、非负修改时间戳（UTC Unix 毫秒 `int64`）|
|`download_meta` / `refresh_media_servers`|`bool`|否|同名/缩略图元数据下载、变更后提交媒体刷新（默认均 `false`；未绑定同步目录的独立规则开启 `download_meta=true` 返回 `400 / INVALID_REQUEST`）|

### 2. 批量文件：`POST /api/strm/webhook/files/batch`

- 顶层含 `sync_path_id`、`source_type`、`account_id`、`action`（默认 `upsert`，可被单项覆盖）、`download_meta`、`refresh_media_servers`（均默认 `false`）及必填 `items`（`1–200` 项；项内支持上述定位/动作/属性字段，**严禁**在 `items[]` 设置 `local_path`、`download_meta` 或 `refresh_media_servers`，否则整批返回 `400 / INVALID_REQUEST`）。
- 至少 1 项合法时返回 `202`（单项路径/定位/动作及负数 `file_size`/`mtime` 等错误逐项记于 `data.results[i].error`，不连带拒绝整批）；**全部拒绝**时返回 HTTP **`422`** + `error_code: "STRM_BATCH_ALL_REJECTED"`，并在 `data` 保留逐项 `results`、`failed_count` 与 `request_id`。

### 3. 目录触发：`POST /api/strm/webhook/directories`

|字段|类型|必填|说明|
|---|---|---|---|
|`sync_path_id` / `source_type` / `account_id`|`uint` / `string` / `uint`|否|省略 `sync_path_id` 时须传 `directory_path` 或 `remote_path`|
|`directory_id` / `directory_path` / `remote_path`|`string`|条件|至少其一（`directory_path` 优先于 `remote_path`，必须在目标同步远端目录下）|
|`download_meta` / `refresh_media_servers`|`bool`|否|子任务继承 `download_meta`；全部子任务成功且有变更时由父任务统一提交刷新（任一子任务失败则不提交）|

## 幂等、去重与 `Idempotency-Key`

- **内容哈希与请求映射分层**：`strm_generation_tasks.request_hash` 始终只存储**内容哈希**（仅在活跃期 `pending`/`running`/`finalizing`/`waiting_children` 去重，终态后同请求会归档旧哈希并新建）；`Idempotency-Key` 绑定关系与全复用批次映射独立持久化在 [`strm_webhook_requests`](database-schema.md#strm_webhook_requests)（通过部分唯一索引 `idx_strm_webhook_requests_idem_hash` 保证并发原子性，不改写原任务的 `request_hash`）。
- **顺序无关批量哈希**：去重并按规范化条目键排序后生成 `webhook:batch:v2:<sha256>`，不同提交顺序命中同一活跃父任务；批次内重复条目复用到同一新建子任务 ID 并标 `reused: true`。
- **分字段条目标识**：规范化条目键采用分字段长度前缀摘要编码（`action`/`file_id`/`pick_code`/`path`/`file_name`），避免路径或文件名含 `|` 等分隔字符时发生子任务碰撞；同一 `(path, file_name)` 或 `file_id` 下 `pick_code` 不同时视为不同替换条目（既不在批次内折叠去重，也不从既有活跃批次/快照中静默回放旧版本），且在批次内容哈希 `webhook:batch:v2:<sha256>` 中保持可区分，复用同一活跃 `Idempotency-Key` 时触发 `409 / IDEMPOTENCY_KEY_CONFLICT`。
- **内容复用与 `Idempotency-Key` 原子绑定**：
  - 单文件请求先校验 `Idempotency-Key` 活跃绑定；未命中时仅无规则请求（未传 `directory_upload_rule_id`）优先复用已有活跃无规则批量子任务，携带已绑定 `directory_upload_rule_id` 的单文件请求不复用无规则批量子任务，而是按规则作用域内容哈希入队或复用对应规则任务（保留规则级自定义 STRM 覆写与过滤规则）；
  - 批量请求先校验 `Idempotency-Key` 活跃绑定，再查活跃批量父任务，最后以单次 SQL 查询既有活跃独立单文件任务（零 DB N+1）；
  - 单文件（含无规则请求复用活跃批量子任务）、批量（含复用父任务与全复用既有单任务）与目录接口在内容复用时，若请求携带新的 `Idempotency-Key`，事务内均原子向 `strm_webhook_requests` 绑定该键与规范内容摘要；活跃期同键异参（目标/动作/路径或目录定位/`download_meta`/`refresh_media_servers`/条目集合含 `pick_code`）必返 **`409 / IDEMPOTENCY_KEY_CONFLICT`**，关联任务全部进入终态后下次请求自动释放旧键绑定并允许重新绑定。
- **全复用既有单任务批次（无空父任务）**：当批量提交的所有条目都命中既有活跃独立单文件任务时，**不向 `strm_generation_tasks` 创建空 `batch_files` 父任务**（响应省略 `parent_task_id`）。仅当全复用批次实际只关联单一带非空 `request_id` 的既有任务时沿用该 `request_id`（无新 `Idempotency-Key` 时不写额外记录，带 `Idempotency-Key` 时同步写入 `strm_webhook_requests` 绑定记录）；若复用到多条独立任务或包含 `request_id` 为空的非 Webhook 任务，则在 `strm_webhook_requests` 持久化虚拟批次映射（`scope="batch"`、`parent_task_id = 0`、`task_ids_json` 存去重关联任务 ID、`snapshot_json` 存规范条目快照），后续相同活跃集合的无键重复提交复用同一虚拟 `request_id`。

## 响应

统一遵循 [API 响应包络](api-response.md)；`instance` 仅作请求诊断关联，不替代业务 `data.request_id` 与 `data.task_ids`：

```json
// 202 Accepted（批量示例）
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

- `request_id` 复用时返回原活跃任务标识；`parent_task_id` 在单文件或全复用既有单任务时省略；`results[]` 按 `index` 对应返回 `accepted`、`reused`（复用时为 `true`）、`task_id` 或安全 `error`；全拒时返回 `422 / STRM_BATCH_ALL_REJECTED` 并附同结构 `data`。

|HTTP 状态|`error_code`|说明|
|---|---|---|
|`400`|`INVALID_REQUEST`|JSON 错误、缺定位字段、非法 `local_path`（含批量 `items[].local_path` 整批拒绝）、超 `200` 条、越界、双 ID 归属或来源/账号不一致、未绑定规则开 `download_meta=true` 或仅凭 115 `file_id` 删除、或匹配歧义|
|`401`|`AUTHENTICATION_REQUIRED` / `AUTHENTICATION_INVALID`|缺失或无效的会话／API Key|
|`404`|`RESOURCE_NOT_FOUND` / `STRM_TASK_NOT_FOUND`|指定同步目录/规则不存在，或目标 STRM 任务不存在|
|`409`|`IDEMPOTENCY_KEY_CONFLICT` / `STRM_TASK_NOT_CANCELLABLE`|`Idempotency-Key` 冲突，或任务已终态不可取消|
|`422`|`STRM_BATCH_ALL_REJECTED`|批量全被校验拒绝（`data` 含逐项失败明细）|
|`500`|`INTERNAL_ERROR`|数据库或内部异常|

## 任务查询与取消

1. **列表 `GET /api/strm/tasks`**：支持 `page`（默认 `1`，`1–1000000`）、`page_size`（默认 `20`，`1–100`）、关联筛选（`id`/`parent_task_id`/`upload_task_id`/`sync_path_id`/`directory_upload_rule_id`/`request_id`≤128字符）、状态（8态：`pending`/`running`/`finalizing`/`waiting_children`/`completed`/`skipped`/`failed`/`cancelled`）、来源/类型/存储后端（`source`/`task_type`/`source_type`）。未传 `parent_task_id`/`id`/`upload_task_id`/`request_id` 时默认仅查顶层任务，按 `id DESC` 排序；传入 `?request_id=...` 时除直接匹配 `strm_generation_tasks.request_id` 外，若在 `strm_webhook_requests` 命中全复用批次映射（`parent_task_id = 0`），也会同时返回 `task_ids_json` 对应的全部既有任务。
2. **详情 `GET /api/strm/tasks/:id`**：支持正整数 `id`，或 `0?request_id=...`；`include_children=true` 返回 `children[]`；父任务默认带 `child_summary`（8态计数）。当通过 `0?request_id=...` 查询全复用批次的虚拟 `request_id` 时，回退读取 `strm_webhook_requests` 并聚合各关联子任务实时生成 `id=0`、`task_type="batch_files"` 的汇总详情（含 8 态聚合状态、`child_summary`、`refresh_status` 与可选 `children[]`）。`StrmTaskSummary` 暴露 `id`、`parent_task_id`、`upload_task_id`、`sync_path_id`、`directory_upload_rule_id`、`request_id`、`source`、`task_type`、`source_type`、`path`、`file_name`、`directory_path`、`status`、`skip_reason`、`error_message`（`helpers.RedactSensitiveLog` 脱敏）、进度计数（`total_items`/`accepted_items`/`failed_items`/`skipped_items`/`changed_items`/`new_meta_items`）、`refresh_media_servers`、`refresh_status`（`not_requested`/`pending`/`retrying`/`submitted`/`no_changes`/`skipped`）及 `created_at`/`updated_at`（UTC Unix 毫秒 `int64`），**不暴露 `pick_code`、`request_hash`**。
3. **取消 `POST /api/strm/tasks/:id/cancel`**：可取消 4 种非终态，级联取消子任务并实时取消 worker `context.Context`，返回 `200` `{task, cancelled_task_ids, already_cancelled}`；终态返回 `409 / STRM_TASK_NOT_CANCELLABLE`。

## 调用示例

```bash
# 单文件（通用 4 来源）
curl -X POST "http://127.0.0.1:12333/api/strm/webhook/files" -H "Content-Type: application/json" \
  -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" -H "Idempotency-Key: release-2026-001" \
  -d '{"sync_path_id":1,"action":"upsert","remote_path":"/Media/Show/S01E01.mp4","download_meta":true,"refresh_media_servers":true}'

# 批量（<=200，混合 upsert/delete）
curl -X POST "http://127.0.0.1:12333/api/strm/webhook/files/batch" -H "Content-Type: application/json" \
  -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" -H "Idempotency-Key: batch-2026-001" \
  -d '{"sync_path_id":1,"download_meta":true,"refresh_media_servers":true,"items":[{"remote_path":"/Media/Show/S01E01.mp4"},{"action":"delete","remote_path":"/Media/Show/old.mp4"}]}'

# 目录触发、详情与取消
curl -X POST "http://127.0.0.1:12333/api/strm/webhook/directories" -H "Content-Type: application/json" \
  -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" -d '{"sync_path_id":1,"directory_path":"/Media/Show","download_meta":true,"refresh_media_servers":true}'
curl -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" "http://127.0.0.1:12333/api/strm/tasks/41?include_children=true"
curl -X POST -H "X-API-Key: qms_xxxxxxxxxxxxxxxxxxxxxxxx" "http://127.0.0.1:12333/api/strm/tasks/41/cancel"
```

## 不变量与验证

- 禁止请求控制服务端 `local_path`（含批量 `items[].local_path` 整批 `400`）；入口零同步外部 I/O；未绑定独立规则拒绝 `download_meta=true` 及仅凭 115 `file_id` 删除（均返 `400`），且校验显式 `source_type`/`account_id` 与双传 `sync_path_id`/`directory_upload_rule_id` 归属；批量硬上限 `200` 且全拒必回 `422`；幂等哈希顺序无关且批量条目标识计入 `pick_code`（同路径或同 `file_id` 不同 `pick_code` 不折叠、不跨批回放且复用同一活跃 `Idempotency-Key` 返 `409`）；携带已绑定 `directory_upload_rule_id` 的单文件请求不复用无规则批量子任务；详情不泄 `pick_code`/`request_hash`/未脱敏内部错误；`refresh_media_servers=false`（含未绑定规则）或任一批量/目录子任务失败时不触发媒体刷新；列表传 `request_id` 豁免仅查顶层任务限制。
- **验证**（命令边界见 [验证说明](../engineering/verification.md)）：

```bash
(cd backend && go test -race ./internal/web/requests ./internal/web/controllers ./internal/strm/sync ./internal/app)
```

> 契约覆盖范围：覆盖单文件／批量／目录 Webhook 路由鉴权与请求体校验、未绑定独立规则 `download_meta`/`action=delete` 与双 ID 归属约束、批量 `items[].local_path` 整批拒绝与 `422` 全拒明细、`Idempotency-Key` 原子绑定与全复用虚拟批次、`refresh_media_servers` 快照执行及列表 `request_id` 豁免查询。
