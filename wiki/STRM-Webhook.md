# STRM Webhook：让外部程序触发 STRM 生成

外部程序将视频保存到网盘或本地目录后，可以调用 STRM Webhook，通知 QMediaSync 为指定文件或目录生成、更新或删除本地 STRM，而无需重新扫描整个同步目录。它不会替外部程序上传视频。

当前 STRM Webhook 已支持全部 **4 类来源**：**115 网盘（`115`）、百度网盘（`baidupan`）、OpenList（`openlist`）和本地目录（`local`）**。

> 如果你之前对接过旧版 `POST /api/strm/webhook`，请注意该旧入口已下线并替换为下方按资源拆分的正式接口，刷新字段也统一为 `refresh_media_servers`。

## 接入前准备

1. 网盘来源先按 [账号管理](账号管理.md) 添加并授权对应账号。
2. 按 [生成 STRM](生成-STRM.md) 建立对应的同步目录（单文件也可关联已有 [目录监控](目录监控上传.md) 规则），确认来源范围、本地 STRM 输出目录与 STRM 直连地址配置正确。
3. 确认调用方能访问 QMediaSync 的管理服务地址，例如 `http://qms.example:12333`（不要填 Emby 代理的 `8095` 端口）。
4. 进入「系统设置 → 账号与安全 → API Key」，点击「生成 API Key」，填写便于辨认的名称后生成。复制弹窗中的完整密钥，并确认列表中状态为启用。

完整 API Key 只在创建时显示一次，关闭弹窗后无法再次查看。这里使用的是 **QMediaSync API Key**，不是 Emby／Jellyfin API Key、TMDB API Key 或网盘授权凭据。

本文中的 `qms.example`、`YOUR_QMS_API_KEY`、路径与任务 ID 均为示例，使用时请替换为自己的实际值。

## 接口总览与鉴权

| 方法与路径 | 用途 |
| --- | --- |
| `POST /api/strm/webhook/files` | 触发单个文件生成／更新（`upsert`）或删除（`delete`）STRM |
| `POST /api/strm/webhook/files/batch` | 批量触发多个文件（单次最多 **200** 个文件） |
| `POST /api/strm/webhook/directories` | 触发整个目录及其子目录异步扫描生成 STRM |
| `GET /api/strm/tasks` | 分页查询 STRM 任务列表（支持按状态、来源、目录、请求 ID 等筛选） |
| `GET /api/strm/tasks/:id` | 查询单条任务详情（可选 `?include_children=true` 查看子项汇总与列表） |
| `POST /api/strm/tasks/:id/cancel` | 取消待执行或运行中的 STRM 任务 |

鉴权推荐使用 `X-API-Key: YOUR_QMS_API_KEY` 请求头；调用方无法自定义请求头时，可在 URL 末尾使用 `?api_key=YOUR_QMS_API_KEY` 查询参数。上述接口也允许已登录的浏览器会话访问。

## 最小完整请求：处理单个文件

假设已有同步目录覆盖 `/电影`，视频已保存到 `/电影/示例电影 (2024)/示例电影.mkv`：

```bash
curl --request POST 'http://qms.example:12333/api/strm/webhook/files' \
  --header 'Content-Type: application/json' \
  --header 'X-API-Key: YOUR_QMS_API_KEY' \
  --header 'Idempotency-Key: movie-2024-001' \
  --data-raw '{
    "remote_path": "/电影/示例电影 (2024)/示例电影.mkv",
    "download_meta": true,
    "refresh_media_servers": true
  }'
```

定位文件支持三种写法（三选一，可同时提供以增强校验）：

- `remote_path`：来源侧的完整文件路径（推荐，最直观）。
- `path` + `file_name`：所在目录与文件名分开填写。
- `file_id`：网盘文件 ID（同时指定 `sync_path_id` 时，或 115 独立目录监控规则执行 `upsert` 时可单独定位；对**未绑定同步目录的独立目录监控规则**执行 `action: "delete"` 时，仅传 115 `file_id` 而不提供 `remote_path` 或 `path` + `file_name` 会返回 HTTP `400`；未指定 `sync_path_id` 与规则时也需配合路径自动匹配同步目录）。

本地写入位置始终由匹配到的同步目录或目录监控规则计算，**禁止在请求中传入 `local_path`**，否则请求会被直接拒绝（HTTP `400`）。

### 删除单个文件的本地 STRM

只需在单文件或批量请求中传入 `"action": "delete"`（不填默认为 `"upsert"`）：

```json
{
  "action": "delete",
  "remote_path": "/电影/示例电影 (2024)/示例电影.mkv",
  "refresh_media_servers": true
}
```

## 收到成功响应后还要做什么

请求受理成功返回 HTTP `202`，例如：

```json
{
  "status": 202,
  "message": "STRM 任务已受理",
  "data": {
    "request_id": "strm_example_request",
    "task_ids": [123],
    "accepted_count": 1,
    "reused_count": 0,
    "failed_count": 0,
    "results": [
      {
        "index": 0,
        "accepted": true,
        "task_id": 123
      }
    ]
  }
}
```

HTTP `202` 表示任务已受理入队（或复用了仍在处理中的相同任务，`reused_count` 会记录复用条数），后台随后会异步执行校验、写入 STRM、下载元数据与媒体库刷新。保存 `task_ids`（批量任务还可保存 `parent_task_id`）与 `request_id`，便于后续查询终态或核对日志。

网页端可在「STRM 同步 → 同步目录」「STRM 同步 → 目录监控」或「上传下载 → 上传队列」页头点击「处理结果」查看任务状态、跳过原因、子项统计与媒体库刷新结果。

## 批量文件与目录触发示例

### 批量文件（`POST /api/strm/webhook/files/batch`）

单次最多提交 **200** 个文件。`local_path` 禁止传入，且 `download_meta` 和 `refresh_media_servers` 必须写在请求最外层，统一控制整批文件；若在请求顶层或任意 `items[]` 项中传入 `local_path`，或者将 `download_meta`／`refresh_media_servers` 写入任意 `items[]` 项，都会直接拒绝整批请求并返回 HTTP `400`。每个条目也可单独设置 `"action": "upsert"` 或 `"delete"`，未设置时继承外层 `action`。

```bash
curl --request POST 'http://qms.example:12333/api/strm/webhook/files/batch' \
  --header 'Content-Type: application/json' \
  --header 'X-API-Key: YOUR_QMS_API_KEY' \
  --data-raw '{
    "source_type": "115",
    "download_meta": true,
    "refresh_media_servers": true,
    "items": [
      { "remote_path": "/电视剧/示例剧/Season 1/示例剧 - S01E01.mkv" },
      { "remote_path": "/电视剧/示例剧/Season 1/示例剧 - S01E02.mkv" }
    ]
  }'
```

批量响应会返回 `parent_task_id`、`task_ids` 及按原始 `index` 排序的逐项 `results`：部分条目校验失败时，合法条目仍会正常受理；若全部条目均未通过校验，则返回 HTTP `422`（`error_code=STRM_BATCH_ALL_REJECTED`）并在 `data.results` 中列出每条失败原因。

### 目录扫描（`POST /api/strm/webhook/directories`）

用于触发一个目录及其子目录的异步扫描，传入 `directory_path`、`remote_path` 或（配合 `sync_path_id` 时的）`directory_id`：

```bash
curl --request POST 'http://qms.example:12333/api/strm/webhook/directories' \
  --header 'Content-Type: application/json' \
  --header 'X-API-Key: YOUR_QMS_API_KEY' \
  --data-raw '{
    "directory_path": "/电视剧/示例剧/Season 1",
    "download_meta": true,
    "refresh_media_servers": true
  }'
```

## 目标同步目录匹配与常用定位字段

| 字段 | 说明 |
| --- | --- |
| `sync_path_id` | 可选，目标同步目录编号（即「同步目录」卡片左上角 `#` 后的数字）。多账号存在相同路径或自动匹配有歧义时，建议显式指定 |
| `directory_upload_rule_id` | 可选（仅单文件接口），指向「目录监控」规则编号（支持绑定或未绑定同步目录的规则）。若同时传入 `sync_path_id`、`source_type` 或 `account_id`，必须与该规则实际关联的同步目录、来源和账号一致，否则返回 HTTP `400`；未绑定同步目录的独立规则不支持 `download_meta: true`（传入会返回 HTTP `400`） |
| `source_type` | 可选，限定来源类型：`115`、`baidupan`、`openlist` 或 `local` |
| `account_id` | 可选，多网盘账号时用于限定具体账号 |
| `file_id` / `pick_code` / `parent_id` / `file_size` / `sha1` / `mtime` | 可选补充字段，通常省略即可；`file_size` 为非负字节数、`mtime` 为 UTC Unix 毫秒整数（`int64`）；仅提供 `pick_code` 无法定位文件 |

未填写 `sync_path_id` 时，系统会自动匹配覆盖目标路径且**路径最具体**的同步目录；如果找不到匹配目录，或有多个同样具体的同步目录产生歧义，请补建同步目录或显式传入 `sync_path_id`（或 `source_type` + `account_id`）。批量请求中所有条目需归属同一个同步目录，跨目录请拆分请求。

## 两个后续处理开关

`download_meta` 和 `refresh_media_servers` 都是布尔值，**默认均为 `false`**，需要时显式传 `true`。

- **`download_meta`（补充同名元数据）**：仅下载与当前视频强相关的本地缺失元数据（视频同名及 `-thumb` 后缀，例如 `示例电影.nfo`、`示例电影.srt`、`示例电影-thumb.jpg`），下载任务进入「上传下载 → 下载队列」。不会下载同目录其他海报或删除／上传本地元数据。注意：**未绑定同步目录的独立目录监控规则**不支持 `download_meta: true`，传入时会直接返回 HTTP `400`。
- **`refresh_media_servers`（提交媒体库刷新）**：仅在 STRM 实际变更或新增元数据下载任务时，向已启用的 Emby／Jellyfin 提交刷新（未绑定同步目录的独立目录监控规则同样严格遵循本次请求传入的 `refresh_media_servers` 开关，默认 `false`，不会沿用规则自身的刷新开关）。请先在「系统设置 → 媒体库」对应标签启用服务器与「同步后刷新媒体库」，并完成一次全量同步（详见 [Emby 媒体库同步](Emby-媒体库同步.md) 与 [Jellyfin 设置](Jellyfin-设置.md)）。批量和目录任务在全部子项完成或跳过后统一提交刷新；若有子项失败则不提交整批刷新。

## 幂等、重试与防重

- **显式幂等键**：推荐在请求头传入 `Idempotency-Key`（最长 256 字符，不能包含换行或控制字符）。网络超时重试时携带相同 `Idempotency-Key`，系统会自动复用仍在活跃期的任务；但如果把同一 `Idempotency-Key` 复用到**参数不同**的活跃任务，将返回 HTTP `409`（`IDEMPOTENCY_KEY_CONFLICT`）。
- **内容自动防重**：即使未传 `Idempotency-Key`，相同目标与开关的请求在 `pending`、`running`、`waiting_children` 或 `finalizing` 阶段重复到达时也会自动复用已有任务（批量请求不受 `items[]` 顺序影响）。
- **失败后重投**：任务已结束（`completed`、`skipped`、`failed` 或 `cancelled`）后，再次提交相同请求会创建新任务。失败时请先排查路径、账号授权、过滤规则或目录权限再重新提交。

## 查询任务进度与取消任务

### 1. 查询单条任务详情（`GET /api/strm/tasks/:id`）

```bash
curl 'http://qms.example:12333/api/strm/tasks/123?include_children=true' \
  --header 'X-API-Key: YOUR_QMS_API_KEY'
```

- 加上 `?include_children=true` 时，批量或目录扫描父任务会一并返回 `child_summary`（各状态子项计数）和 `children` 子任务列表。
- 也支持用 `GET /api/strm/tasks/0?request_id=你的request_id` 按提交时返回的 `request_id` 反查。

### 2. 分页查询任务列表（`GET /api/strm/tasks`）

```bash
curl 'http://qms.example:12333/api/strm/tasks?source_type=115&status=failed&page=1&page_size=20' \
  --header 'X-API-Key: YOUR_QMS_API_KEY'
```

支持组合筛选参数：`page`、`page_size`（1–100）、`id`、`parent_task_id`、`upload_task_id`、`sync_path_id`、`directory_upload_rule_id`、`request_id`、`status`、`source`、`task_type`、`source_type`。未指定 `id`、`parent_task_id`、`upload_task_id` 或 `request_id` 时默认只返回顶层任务（传入 `request_id` 时会返回该请求关联的任务，包括批量复用既有单文件任务的场景）。

常见任务 `status` 含义：

| `status` | 含义 |
| --- | --- |
| `pending` | 等待后台处理 |
| `running` | 正在生成、删除或扫描目录 |
| `waiting_children` | 等待批量或目录扫描下的全部子项结束 |
| `finalizing` | 正在收尾（如提交媒体库刷新） |
| `completed` | 任务已完成；元数据下载或媒体库刷新仍可能在对应队列中继续 |
| `skipped` | 命中过滤规则被跳过，可查看 `skip_reason` |
| `failed` | 处理失败，查看 `error_message` 与应用日志排查 |
| `cancelled` | 已取消 |

### 3. 取消任务（`POST /api/strm/tasks/:id/cancel`）

```bash
curl --request POST 'http://qms.example:12333/api/strm/tasks/123/cancel' \
  --header 'X-API-Key: YOUR_QMS_API_KEY'
```

可取消尚未进入终态的单个任务，或连同未结束子项一起取消父任务；任务已结束时返回 HTTP `409`（`STRM_TASK_NOT_CANCELLABLE`）。

## 常见错误排查

| 现象 | 检查方法 |
| --- | --- |
| HTTP `401` | 检查是否传入 QMediaSync API Key，以及密钥在「系统设置 → 账号与安全 → API Key」中是否有效且已启用 |
| HTTP `400` | 查看响应 `message` 与 `field_errors`：常见原因有缺少路径定位字段、未绑定独立规则执行 `delete` 时仅传入 115 `file_id`、未绑定独立规则传入 `download_meta: true`、批量超过 200 条、在顶层或 `items[]` 传入了禁止的 `local_path`、将请求级开关放进了 `items[]`、显式指定的 `sync_path_id`／`directory_upload_rule_id`／`source_type`／`account_id` 不一致，或无法唯一匹配同步目录 |
| HTTP `404` | 检查请求路径是否正确（旧路径 `/api/strm/webhook` 已移除）、目标 `sync_path_id`／`directory_upload_rule_id` 或任务 ID 是否存在 |
| HTTP `409` | `IDEMPOTENCY_KEY_CONFLICT` 表示同一 `Idempotency-Key` 用于了参数不同的活跃任务；`STRM_TASK_NOT_CANCELLABLE` 表示任务已结束无法取消 |
| HTTP `422` | 批量请求全部条目校验失败（`STRM_BATCH_ALL_REJECTED`），按 `data.results` 逐项修正 |
| HTTP `500` | 查看应用日志，排查数据库或服务故障 |
| 已受理（`202`）但任务最终 `failed` 或 `skipped` | 调用 `GET /api/strm/tasks/:id` 或在网页「处理结果」中查看 `skip_reason` 与 `error_message`；确认网盘账号授权有效、文件真实存在且未被最小体积／扩展名／排除规则过滤 |
| 已生成 STRM 但媒体服务器未刷新 | 确认传了 `"refresh_media_servers": true`、Emby／Jellyfin 已启用并开启「同步后刷新媒体库」、已完成一次媒体库全量同步，且批量任务没有子项失败 |

## 与其他 Webhook 的区别

| 功能 | 消息方向 | 用途 |
| --- | --- | --- |
| 本页的 STRM Webhook | 外部程序 → QMediaSync | 通知指定文件或目录生成、更新或删除 STRM |
| [Emby 通知配置](Emby-通知配置.md) | Emby → QMediaSync | 接收媒体添加、移除、播放等事件 |
| [Jellyfin 官方插件通知](Jellyfin-设置.md#媒体和播放通知) | Jellyfin → QMediaSync | 接收媒体添加、移除、播放等事件 |
| [通知渠道](任务与通知.md)中的自定义 Webhook | QMediaSync → 接收服务 | 向用户或其他服务发送通知消息 |

这些接口的地址、字段和用途各不相同，不能互相替代。
