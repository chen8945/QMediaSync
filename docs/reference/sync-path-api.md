# 同步目录与目录监控 API

> 职责：定义同步目录聚合保存、同步目录删除、关联刮削目录，以及独立目录监控规则（`/api/directory-uploads*`）的 HTTP 契约、幂等、错误和响应。
>
> 权威范围：本文档维护 `/api/sync/paths*`、`/api/sync/path/*` 与 `/api/directory-uploads*` 的 HTTP 契约；同步、上传和 watcher 的运行时行为见 [STRM 同步调度与任务记录](../architecture/sync-orchestration.md) 和 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。
>
> 修改时机：修改同步目录聚合路由、删除处置参数、关联刮削字段、独立目录监控 8 个接口、默认值、验证、幂等、响应、错误码或事务边界时必须更新本文档。
>
> 相关代码：`backend/internal/controllers/sync_config.go`、`backend/internal/controllers/sync.go`、`backend/internal/controllers/directory_upload.go`、`backend/internal/requests/sync.go`、`backend/internal/requests/directory_upload.go`、`backend/internal/strm/config/`、`backend/internal/models/syncpath.go`、`backend/internal/models/directory_upload.go`。

同步目录基础配置通过 `/api/sync/paths`（创建）和 `/api/sync/paths/:id`（更新）保存；目录监控上传规则已升级为独立一等资源，通过 `/api/directory-uploads*` 8 个规范端点管理（支持绑定到同步目录或独立运行，支持 `115`、`baidupan`、`openlist`），聚合接口中的 `directory_upload` 字段保持向后兼容。

## 入口与鉴权

### 同步目录与关联接口

| 动作 | 方法与路径 | 说明 |
| --- | --- | --- |
| 创建同步目录 | `POST /api/sync/paths` | 创建同步目录（可选携带兼容的 `directory_upload` 规则集合）。 |
| 更新同步目录 | `PUT /api/sync/paths/:id` | 更新既有同步目录；`id` 必须是正整数。 |
| 删除同步目录 | `DELETE /api/sync/path/:id?directory_upload_action=detach\|delete` | 删除同步目录并按 `directory_upload_action` 处置已绑定目录监控规则（默认 `detach`）；旧 `POST /api/sync/path-delete` 同步支持该字段。 |
| 查询关联刮削目录 | `GET /api/sync/path/:id/scrape-paths` | 读取同步目录关联的刮削目录 ID 列表。 |
| 更新关联刮削目录 | `POST /api/sync/path/scrape-paths` | 请求体使用规范字段 `{"sync_path_id": 1, "scrape_path_ids": [10, 20]}`（显式空数组清空关联；历史 `id` / `scrape_path_id` 字段已下线）。 |
| 刮削目录反向关联 | `GET/POST /api/scrape/sync-paths` | 从刮削目录侧读取／保存关联的同步目录。 |

### 独立目录监控规则接口（8 个规范端点）

| 动作 | 方法与路径 | 成功状态 | 说明 |
| --- | --- | --- | --- |
| 规则列表 | `GET /api/directory-uploads` | `200 OK` | 支持 `sync_path_id`、`account_id`、`source_type`（`115`/`baidupan`/`openlist`）、`enabled`、`unbound` 筛选；返回 `{items, total}`，每条内嵌 `runtime_status`。 |
| 规则详情 | `GET /api/directory-uploads/:id` | `200 OK` | 返回单条规则配置及其 `runtime_status`。 |
| 创建规则 | `POST /api/directory-uploads` | `201 Created` | 创建绑定（指定 `sync_path_id`）或独立（省略/`null`）规则，返回 `Location: /api/directory-uploads/:id` 并即时热重载 watcher。 |
| 更新规则 | `PUT /api/directory-uploads/:id` | `200 OK` | 更新规则并热重载；监控边界变更时自动取消待清理源文件队列。 |
| 删除规则 | `DELETE /api/directory-uploads/:id` | `200 OK` | 删除规则、关联处理账本并停止运行实例。 |
| 绑定同步目录 | `POST /api/directory-uploads/:id/bind` | `200 OK` | 请求体 `{"sync_path_id": 1}`，校验账号/来源/路径边界后绑定并热重载。 |
| 解绑同步目录 | `POST /api/directory-uploads/:id/unbind` | `200 OK` | 将当前 `SyncPath` 的 STRM / 账号 / 过滤快照回填至规则自身，置 `sync_path_id = NULL`，保留 `v2` 处理账本零重复上传。 |
| 手动触发扫描 | `POST /api/directory-uploads/:id/scan` | `200 OK` | 同步执行单条规则补偿扫描（10 分钟超时），返回 `{rule_id, accepted}`；规则未启用返回 `409 / DIRECTORY_UPLOAD_DISABLED`。 |

接口均位于受保护的 `/api` 路由组。浏览器 Cookie 会话需同时通过 CSRF 校验；API Key 调用可使用 `X-API-Key` 或 `api_key` 查询参数。认证边界见 [认证与浏览器会话](../architecture/authentication-sessions.md)。

创建和更新均可携带 `Idempotency-Key` 请求头。目录操作按种类、目标目录和 key 摘要复用受理记录；创建另外保留聚合事务内的创建幂等记录。

## 请求体

请求体必须是 JSON 对象，包含 `sync_path`，可选包含 `directory_upload`：

```json
{
  "sync_path": {
    "source_type": "115",
    "account_id": 12,
    "base_cid": "0",
    "local_path": "/media/strm",
    "remote_path": "/Media",
    "enable_cron": true,
    "custom_config": false
  },
  "directory_upload": {
    "enabled": true,
    "rules": [
      {
        "client_id": "new-rule-1",
        "enabled": true,
        "monitor_path": "/media/incoming",
        "remote_root_path": "/Media/Incoming",
        "remote_root_id": "123456",
        "recursive": true,
        "watch_mode": "auto",
        "startup_scan_enabled": true,
        "processed_cache_ttl_seconds": 600,
        "overwrite_mode": "skip_same"
      }
    ]
  }
}
```

### `sync_path`

| 字段 | 必填 | 规则 |
| --- | --- | --- |
| `source_type` | 是 | 仅允许 `115`、`local`、`openlist`、`baidupan`。 |
| `account_id` | 非本地来源必填 | 必须指向同一 `source_type` 的已有账号；本地来源不需要。 |
| `base_cid` | 是 | 同步源根目录 ID，不能为空。 |
| `local_path` | 是 | STRM / 元数据输出根目录，不能为空。 |
| `remote_path` | 是 | 同步源路径，不能为空。应用层保留旧根组件后再规范化：普通非本地来源统一分隔符、移除前导 `/` 并清理路径；有原始组件的 115 根保留其拼接值。 |
| `root_path_parts` | 否 | 115 特殊根的完整原始组件，元素为 `{file_id, file_name}`，包含根自身，可包含网盘根 `0`。来自目录浏览／创建响应；末节点 ID 和原始拼接路径须匹配 `base_cid`、`remote_path`。普通根省略。 |
| `enable_cron` | 否 | 是否启用定时同步，省略为 `false`。 |
| `custom_config` | 否 | 是否使用同步目录自定义 STRM 配置，省略为 `false`。 |
| `setting` | `custom_config=true` 时使用 | 嵌套 STRM 配置；非零嵌套配置优先于兼容的顶层同名字段。 |
| `directory_upload_enabled` | 否，不应使用 | 聚合接口忽略该字段，最终总开关只由 `directory_upload.enabled` 决定。 |

更新时，路径参数 `id` 是唯一的记录标识；请求中的 `source_type` 和 `account_id` 必须与既有同步目录相同，不能借更新接口改写同步来源或账号。

`custom_config=true` 时，`setting`（或兼容的顶层 STRM 字段）使用以下约束：

| 字段 | 允许值或约束 |
| --- | --- |
| `local_proxy` | `-1` 继承全局、`0` 关闭、`1` 开启。 |
| `strm_base_url` | 空值或合法 `http` / `https` URL。 |
| `cron` | 空值或标准 5 段 Cron / 项目支持的描述符。 |
| `min_video_size` | 不小于 `-1`，单位字节。 |
| `video_ext_arr`、`meta_ext_arr` | 空数组或以 `.` 开头、不含空白字符的扩展名数组。 |
| `exclude_name_arr` | 完整匹配的排除名称数组，不区分大小写。 |
| `exclude_name_regex_arr` | 正则排除名称数组，每项必须是非空且能由 Go `regexp` 编译的原始表达式；不转小写或裁剪，错误包含字段和规则序号。 |
| `upload_meta` | `-1`、`0`、`1`、`2`。 |
| `download_meta`、`delete_dir`、`check_meta_mtime` | `-1`、`0`、`1`。 |
| `add_path` | `-1`、`1`、`2`、`3`。 |

`custom_config=false` 时，服务端存储继承全局配置的默认值；调用方不应依赖传入的自定义字段被保留。

视频扩展名、元数据扩展名和两类排除列表分别继承：自定义列表非空时覆盖相应全局列表，为空时继承相应全局列表。前端“导入全局设置”只在表单中合并条目，保存接口仍按提交的数组整体替换；编辑语义见 [STRM 列表与继承](../operations/configuration.md#strm-列表与继承)。精确名称与正则命中任意一项都会排除，名称、大小写与父目录语义见 [STRM 名称排除](../operations/configuration.md#strm-名称排除)。

### `directory_upload`

`directory_upload` 是同步目录聚合接口中可选的兼容规则集合字段（独立多网盘规则管理请使用 `/api/directory-uploads*`）。显式传入非空 `directory_upload` 对象时，`enabled` 和 `rules` 都必须出现（`rules` 可以为空数组 `[]`），服务端以提交的数组替换该同步目录已绑定的规则集合：未出现在提交数组中的既有绑定规则会被删除，传入 `{"enabled": false, "rules": []}` 可清空绑定规则。

在更新同步目录（`PUT /api/sync/paths/:id`）时，若**省略 `directory_upload` 或传入 `null`**，服务端会**原样保留**该同步目录已绑定的全部目录监控规则，不会删除或禁用既有规则；只有显式传入非空 `directory_upload` 对象时才会替换或清空绑定规则（新建同步目录 `POST /api/sync/paths` 时省略或传 `null` 表示不附带绑定规则）。非 115 来源通过聚合接口只能省略该字段、传 `null`，或提交 `enabled=false` 且空规则数组（百度网盘与 OpenList 的目录监控规则请通过 `/api/directory-uploads*` 管理）。

| 规则字段 | 必填 | 规则 / 默认值 |
| --- | --- | --- |
| `client_id` | 否 | 仅用于将错误定位到前端暂存规则，不会持久化。 |
| `id` | 否 | 大于 `0` 时必须属于当前同步目录；省略或 `0` 表示新建。 |
| `enabled` | 否 | 单条规则开关，默认 `true`。总开关开启时至少要有一条启用规则。 |
| `monitor_path` | 是 | 本地监控目录，不能为空。 |
| `remote_root_path` / `remote_root_id` | 是 | 远端根路径和目录 ID 都不能为空，且必须位于同步目录远端路径下。 |
| `recursive` | 否 | 是否递归监控，默认 `true`。 |
| `upload_metadata` | 否 | 是否上传当前同步目录识别的元数据扩展名，默认 `false`。 |
| `watch_mode` | 否 | `auto`、`fsnotify` 或 `polling`，默认 `auto`。 |
| `startup_scan_enabled` | 否 | 是否在启动时补偿扫描，默认 `true`。 |
| `processed_cache_ttl_seconds` | 否 | 内存去重 TTL，非正值时使用 `600` 秒。 |
| `delete_source_after_success` | 否 | 上传和 STRM 生成成功后是否删除源文件，默认 `false`。 |
| `ignore_patterns` | 否 | 忽略规则数组。 |
| `overwrite_mode` | 否 | `skip_same`、`fail_conflict` 或 `replace_conflict`，默认 `skip_same`。 |

规则中的 `sync_path_id` 与 `account_id` 即使传入也不会用于写入；服务端从 `sync_path` 派生归属。完全相同的 `monitor_path + remote_root_path + remote_root_id` 会被拒绝；两个启用规则的监控目录不能重复或在递归监控时互相嵌套。

### 独立目录监控规则请求体（`POST /api/directory-uploads` / `PUT /api/directory-uploads/:id`）

| 字段 | 类型 | 必填 | 规则 / 默认值 |
| --- | --- | --- | --- |
| `sync_path_id` | `*uint` | 否 | 正整数表示绑定到同步目录；省略或 `null` 表示独立规则（不得传 `0`）。 |
| `account_id` | `uint` | 独立规则必填 | 上传账号 ID；绑定模式下从目标 `SyncPath` 校验/继承。 |
| `name` | `string` | 否 | 规则名称。 |
| `source_type` | `string` | 否 | 仅允许 `115`、`baidupan`、`openlist`；绑定模式下与 `SyncPath` 一致。 |
| `enabled` | `*bool` | 否 | 是否启用，默认 `true`。 |
| `monitor_path` | `string` | 是 | 本地监控目录，不能为空。 |
| `remote_root_path` / `remote_root_id` | `string` | 路径必填 | 远端上传根目录路径与目录 ID（115 需提供有效目录 ID）；绑定模式下须位于 `SyncPath.remote_path` 之下。 |
| `recursive` | `*bool` | 否 | 是否递归监控子目录，默认 `true`。 |
| `upload_metadata` | `*bool` | 否 | 是否上传元数据扩展名文件，默认 `false`。 |
| `watch_mode` | `string` | 否 | `auto`（默认）、`fsnotify`、`polling`。 |
| `startup_scan_enabled` | `*bool` | 否 | 是否启动查漏，默认 `true`。 |
| `processed_cache_ttl_seconds` | `int` | 否 | 非负整数，内存去重 TTL（默认 `600` 秒）。 |
| `delete_source_after_success` | `*bool` | 否 | 上传（及启用 STRM 时 STRM 生成）成功后是否删除本地源文件，默认 `false`。 |
| `ignore_patterns` | `[]string` | 否 | 忽略规则数组。 |
| `overwrite_mode` | `string` | 否 | `skip_same`（默认）、`fail_conflict`、`replace_conflict`。 |
| `strm_enabled` | `*bool` | 否 | 上传完成后是否生成 STRM，默认 `true`；设为 `false` 时走纯上传模式（不创建 STRM 任务，上传成功后可直接触发源文件清理）。 |
| `local_strm_path` | `string` | 独立且开启 STRM 时必填 | 独立规则输出本地 STRM 根目录（不写入 `sync_files`）。 |
| `custom_strm_config` | `*bool` | 否 | 是否覆盖全局 STRM 生成配置，默认 `false`。 |
| `strm_base_url` / `strm_url_path_mode` | `string` / `*int` | 否 | 合法 `http`/`https` URL；路径模式 `-1`（继承）、`1`、`2`、`3`。 |
| `video_exts` / `meta_exts` / `exclude_names` / `exclude_name_regexes` | `[]string` | 否 | 数组形式（或对应 `*_json` JSON 字符串数组），留空继承同步目录或全局配置。 |
| `min_video_size_mb` | `*int` | 否 | 最小视频大小（单位 MB，`null` 或 `-1` 继承全局配置，不得小于 `-1`）。 |
| `refresh_media_servers` | `*bool` | 否 | STRM 变更后是否触发 Emby / Jellyfin 定向刷新，默认 `true`。 |

规则列表 `GET /api/directory-uploads` 校验约束：`sync_path_id` 与 `unbound=true` 不能同时传入；返回中每条规则内嵌当前运行的 `runtime_status`。错误码包括 `400 / INVALID_REQUEST`、`404 / DIRECTORY_UPLOAD_RULE_NOT_FOUND`、`404 / RESOURCE_NOT_FOUND`、`409 / DIRECTORY_UPLOAD_DISABLED`、`500 / DIRECTORY_SCAN_FAILED`。

### 删除同步目录时的规则处置（`directory_upload_action`）

调用 `DELETE /api/sync/path/:id?directory_upload_action=detach|delete`（或兼容 `POST /api/sync/path-delete` 请求体中的 `directory_upload_action`）时：

- `detach`（默认，空值自动归一化为 `detach`）：先将该 `SyncPath` 的 STRM 配置与目录快照复制到所有已绑定的目录监控规则上，再将规则 `sync_path_id` 置为 `NULL` 转为独立规则，保留规则配置和 `v2` 处理账本，避免后续重复上传或误删规则。
- `delete`：同事务级联删除该同步目录关联的目录监控规则、处理账本并取消待清理源文件状态，随后热停止对应 watcher 实例。
- 传入除 `detach`/`delete` 以外的值返回 `400 / INVALID_REQUEST`。

## 原子性与幂等

基础配置、目录监控总开关、最终规则集合、业务结果检查点及必要的运行配置应用待办在一个数据库事务中保存。任一规则、账号校验或待办写入失败时，整个聚合回滚。每次业务保存独立提交，只合并后续运行配置应用；配置更新不回写同步任务维护的运行状态和同步时间。

目录浏览与创建响应仅对含字面分隔符的 115 根附带 `root_path_parts` 和 `local_relative_path`；同步目录读取／保存响应返回 `root_path_parts` 和 `root_local_path`。表单透传组件，使用服务端的相对本地根预览实际存放目录，不增加详情请求。HTTP 入口传入原始路径；旧客户端省略组件、根 ID 和原始路径均未改变时，应用层先保留已有组件，再规范化路径、计算实际新输出位置并申请范围。等待期间配置变化时重新计算；更换根时清除旧组件，显式提供普通目录组件仍可以清除旧特殊组件。快路径与后台路径使用相同的字段规范化与聚合事务；立即保存复用准入判定时读取和规范化的配置快照，事务内仍重新核对当前位置。不在普通保存中解析文件系统范围或查询网盘。

已有同步目录仅修改非位置配置、且目录监控规则的数量、监控路径、上传目标、递归和源文件清理边界均未变化时，无需等待文件任务，在请求内完成短事务。创建、位置或上述规则边界变化时，后台先等待会操作相同位置的任务结束，再开始事务。修改路径时同时保护旧位置、新位置以及旧文件记录仍指向的位置，等待后重新读取当前配置。旧输出根或旧文件记录的本地路径无法解析时，改为全局等待，允许将失效配置修正为有效路径；新输出路径仍须通过解析，数据库错误仍返回失败。已持久受理的业务不绑定浏览器请求；同步调用的请求取消只停止等待结果。目录创建完成后释放范围，运行配置由独立待办应用；具体规则见[同步操作排队](../architecture/sync-orchestration.md#相互影响的操作如何排队)。

创建请求的 `Idempotency-Key` 会先去除首尾空白并保存 SHA-256 摘要到 `sync_path_idempotency_records`：

- 相同 key 已完成时，返回原先创建的聚合，不创建新同步目录。
- 相同 key 仍在处理时，返回 HTTP `409` 和 `IDEMPOTENCY_CONFLICT`。
- 原始 key 不入库；聚合创建幂等与目录操作的请求重放分别负责创建和写入受理。

前端在同一次创建流程中保留幂等键。请求超时或收到 `IDEMPOTENCY_CONFLICT` 时，不自动重发请求或更换 key；用户确认状态后手动重试仍使用原 key，避免在原请求完成后重复创建。

需要位置协调的保存仍在提交后创建本地目录，失败保留已提交配置并返回 `warnings`。同步 Cron、刮削 Cron 和目录监控的应用统一由持久待办独立执行，配置保存服务不直接重载运行服务。失败保留待办并自动重试，重启后继续；读取应用覆盖集合、领取待办或实际应用失败均记录安全日志并退避重试，退避可随服务停止取消，且不占共享状态锁或数据库事务。保存响应无需等待服务退出或重载，不把运行应用失败当成业务保存失败。

每组应用开始前固定本轮覆盖的待办编号，再读取最新数据库配置；成功只完成这些记录，应用期间新增的保存留给下一轮。未变化的 Cron 保留下次执行时间，健康且配置未变化的监控保留实例及待稳定文件；重存相同配置可以恢复异常运行态。只改 Cron 不无条件重载目录监控。

相同设置按持久化字段比较，不因展示数组的 `nil` 与空切片差异漏登记恢复应用。

同步目录新建、STRM 地址或目录路径修改、删除成功后，提交完成并释放位置保护再通知更新可信 STRM 来源，同时撤销 Emby 和飞牛的旧预加载；失败保存和幂等创建重放不发此通知。只改定时等无关配置不撤销。不能从尚未提交的事务发布来源变化，正常播放仍走原流程。来源范围与后台失效见 [预加载契约](../architecture/upload-and-strm-processing.md#strm-播放链接预加载)。

## 后台目录操作

页面对同步目录保存、删除、目录监控扫描，以及刮削目录保存使用 `Prefer: respond-async`。两个目录列表的定时开关和刮削目录删除也使用该方式，避免越过此前已排队的保存。同一目录存在更早尚未提交的写入时，后续写入继续排队；更早写入已提交、仅剩应用时，后续普通配置可立即保存。不同目录独立处理；重叠文件位置继续由原有范围等待保护。开关请求可携带 `enabled` 布尔值保留用户选择，省略时保留原切换语义。

提交入口先校验请求格式，并在同目录准入内决定立即保存或后台排队。同步／刮削 Cron 开关、普通同步设置及非 115 刮削保存满足顺序条件时立即提交，返回原有 `200`（同步创建完成为 `201`）成功结构。同步新建、位置或监控边界变化、115 刮削路径查询、删除和扫描继续返回 `202`、`Preference-Applied: respond-async` 及查询 `Location`，正文 `data.operation` 保留操作身份。`202` 仅表示已持久受理。

未带 Prefer 的写入调用方仍等待业务执行结果并返回普通成功／错误结构，运行服务应用统一在后台继续。请求取消只停止当前等待，已受理业务仍由服务负责；未请求后台执行的监控扫描保留随请求取消的同步扫描。前端两类保存响应沿用既有简洁文案与样式，见 [前端反馈约定](../engineering/frontend-development.md#组件和请求边界)。

待办成功落库后，立即保存和后台保存均使用目录操作服务生命周期；服务停止中断的立即保存保留待办及已提交检查点，重启后继续处理。

- `GET /api/directory-operations` 返回 `data.items`：全部未完成操作及最近更新的 20 项终态记录，按更新时间倒序，同秒按编号倒序。
- `GET /api/directory-operations/:id` 返回单项操作。两者使用原有认证与维护门禁。
- 状态为 `pending`、`running`、`completed`、`failed`。`result` 保留 `data`、安全 `message`、可选 `warnings/error_code/field_errors`。查询失败任务本身仍是成功查询，不能把任务错误提升为查询 HTTP 错误。扫描失败的 `result.data` 仍保留已受理候选数及逐规则结果。
- 这些后台提交均可携带 `Idempotency-Key`，页面同一次保存的网络重试复用原 key，按操作种类、目标目录和 key 摘要复用原记录（创建按种类和 key）；仍兼容既有记录的摘要；同 key 不会额外创建操作。同步目录创建内部仍保留原创建幂等保护。失败后修改或重新应用应作为新操作提交。

待办在浏览器请求返回前落库；页面关闭不取消已经受理的操作。执行前以 `pending` 状态为条件认领待办，过期的调度快照不重复启动业务。停止应用会取消未完成等待，重启后继续。保存、删除、开关的业务写入与结果检查点在同一事务提交，恢复时只登记基于当前配置的必要服务应用，不用旧保存快照重建目录，也不重复创建或切换。内部应用待办不出现在公开操作列表和单项查询中；业务 `completed` 表示写入完成，运行应用允许稍后完成。扫描恢复后可重新查漏，沿用现有文件去重。完成或失败记录保留七天，未完成操作不会按时间清理。待办仅属于当前实例，不导出到数据库备份；数据库恢复会清空目标实例的待办和结果，避免旧操作在恢复数据上继续执行。

页面的「目录操作」入口、面板及结果提示暂时隐藏；组件仍跟踪处理结果，确认终态后静默刷新相关目录列表。已提交或此前未完成的操作退出最近结果列表时，页面通过单项接口补读结果，确认终态后再结束跟踪。进入页面会重新查询记录；正常使用现有全局 SSE 的 `directory_operation_changed` 事件触发读取，不进行定时轮询。断开时处理中每两秒查询，空闲时每三十秒查询；首次连接及重连后重新读取快照，卸载只取消结果查询。普通参数错误仍在提交前反馈，后台业务错误及本地目录创建警告保留在操作结果中；运行配置应用失败保留在内部待办并记录安全日志，自动重试，不增加前端状态面板。

## 响应与错误

创建成功返回 HTTP `201` 和资源 `Location`；相同幂等键重放原创建成功响应，仍为 `201`。更新成功返回 `200`。创建示例：

```json
{
  "status": 201,
  "message": "添加同步目录成功",
  "data": {
    "sync_path": {},
    "directory_upload": {
      "enabled": true,
      "rules": []
    }
  }
}
```

更新成功时 `message` 为「保存同步目录成功」。顶层 `warnings` 说明事务已成功、但本地目录创建未完成；运行服务应用另由持久待办负责，不阻塞成功响应。

成功与请求错误统一使用 [公共响应包络](api-response.md)。请求失败原因从真实 HTTP 状态、顶层 `error_code` 和条件性 `field_errors` 读取，`instance` 用于诊断关联：

| HTTP 状态 | `error_code` | 说明 |
| --- | --- | --- |
| `400` | `INVALID_REQUEST` | 请求格式、基础字段、来源不可变或枚举校验失败。 |
| `400` | `ACCOUNT_SOURCE_INVALID` | 账号不存在，或账号类型与同步来源不一致。 |
| `400` | `DIRECTORY_UPLOAD_RULE_OWNERSHIP` | 提交的既有规则不属于当前同步目录。 |
| `400` | `DIRECTORY_UPLOAD_RULE_BOUNDARY` | 目录规则超出同步目录边界或缺少必要根目录信息。 |
| `400` | `DIRECTORY_UPLOAD_RULE_CONFLICT` | 规则重复、重叠或总开关启用但没有启用规则。 |
| `404` | `SYNC_PATH_NOT_FOUND` | 更新目标不存在。 |
| `409` | `IDEMPOTENCY_CONFLICT` | 相同创建幂等键仍在处理。 |
| `500` | `DATABASE_SAVE_FAILED` | 数据库或未分类保存错误。 |

字段定位和 `client_id` 的公共结构见 [字段契约](api-response.md#范围与包络)；基础字段错误没有规则 `client_id`。

前端领域 API 保留原始错误响应，保存逻辑通过公共解析器读取顶层错误和字段定位。可展示的字段原因使用核验后的固定文案，未知原因回退为安全说明，同时保留 `field` 和 `client_id` 的定位。保存成功仍返回聚合和警告；警告不得改判为保存失败，也不得丢失条目。

## 不变量

- 同步目录创建与更新通过 `/api/sync/paths` 与 `/api/sync/paths/:id` 保存；更新不得改写同步来源或账号。
- 独立目录监控规则通过 `/api/directory-uploads*` 管理，支持 `115`、`baidupan`、`openlist` 绑定模式与独立模式（`sync_path_id = NULL`）；规则解绑或同步目录按 `detach` 删除时，必须复制配置快照并依托不含 `sync_path_id` 的 `v2 scope_hash` 保持零重复上传。
- 使用聚合接口携带 `directory_upload` 字段保存时，提交的规则数组仍是最终集合，不得把未成功加载规则误传为空数组。
- `POST /api/sync/path/scrape-paths` 只接受规范字段 `sync_path_id` 与 `scrape_path_ids`，非法元素返回 `400 / INVALID_REQUEST`。
- 创建幂等只保存摘要并只保护 `POST /api/sync/paths`；调用方超时重试必须复用同一个 `Idempotency-Key`。

## 验证方式

- 修改同步目录聚合、删除处置或关联刮削逻辑后，运行 `(cd backend && go test ./internal/controllers/ -run 'Test(Create|Update)SyncPathAggregate|TestSaveRelScrapePath|TestDeleteSyncPath')`。
- 修改独立目录监控 API 或规则模型后，运行 `(cd backend && go test ./internal/directoryupload/)` 和 `(cd backend && go test ./internal/controllers/ ./internal/models/ -run 'TestDirectoryUpload')`。
- 修改事务、幂等、准入或应用合并后，运行 `(cd backend && go test ./internal/directoryops/ ./internal/strm/config/)`。
- 修改前端表单或字段定位后，运行 `(cd frontend && pnpm run type-check)` 与 `(cd frontend && pnpm run test)`。
