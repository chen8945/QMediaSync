# 同步目录聚合 API

> 职责：定义同步目录及其目录监控上传最终规则集合的创建、更新、幂等、错误和响应契约。
>
> 权威范围：本文档维护 `POST /api/sync/paths` 与 `PUT /api/sync/paths/:id` 的 HTTP 契约；同步、上传和 watcher 的运行时行为见 [STRM 同步调度与任务记录](../architecture/sync-orchestration.md) 和 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。
>
> 修改时机：修改聚合路由、请求字段、默认值、验证、幂等、响应、错误码或事务边界时必须更新本文档。
>
> 相关代码：`backend/internal/controllers/sync_config.go`、`backend/internal/requests/sync.go`、`backend/internal/strm/config/`、`backend/internal/models/syncpath.go`、`backend/internal/models/directory_upload.go`、`backend/internal/controllers/sync_directory_upload_test.go`。

同步目录基础配置、目录监控上传总开关和最终规则集合通过同一个聚合接口保存。旧的同步目录创建 / 更新和规则独立写接口不再提供。

## 入口与鉴权

| 动作 | 方法与路径 | 说明 |
| --- | --- | --- |
| 创建 | `POST /api/sync/paths` | 创建同步目录和最终规则集合。 |
| 更新 | `PUT /api/sync/paths/:id` | 更新既有同步目录和最终规则集合；`id` 必须是正整数。 |

接口位于受保护的 `/api` 路由组。浏览器 Cookie 会话需同时通过 CSRF 校验；API Key 调用可使用 `X-API-Key` 或 `api_key` 查询参数。认证边界见 [认证与浏览器会话](../architecture/authentication-sessions.md)。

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

`directory_upload` 是 115 同步目录的最终规则集合。字段存在时，`enabled` 和 `rules` 都必须出现；`rules` 可以是空数组。每次保存以提交的数组为准：未提交的既有规则会被删除。

若 115 同步目录省略或传入 `null`，服务端会按 `enabled=false`、空规则集合保存，因此更新调用方若要保留既有目录监控配置，必须先读取并随请求回传完整规则集合。非 115 来源只能省略该对象，或提交 `enabled=false` 且空规则数组。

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

- 创建和更新只能通过聚合接口保存；基础配置与目录监控规则不得分开写入。
- 更新不得改写同步来源或账号；规则归属只由当前同步目录派生。
- 提交的规则数组是最终集合，不得把未成功加载规则误传为空数组。
- 只有 115 同步目录可以启用目录监控上传；总开关和至少一条规则自身开关必须同时开启才会运行。
- 创建幂等只保存摘要并只保护 `POST /api/sync/paths`；调用方超时重试必须复用同一个 `Idempotency-Key`。

## 验证方式

- 修改接口或聚合保存逻辑后，运行 `(cd backend && go test ./internal/controllers/ -run 'Test(Create|Update)SyncPathAggregate')`。
- 修改事务、幂等、准入或应用合并后，运行 `(cd backend && go test ./internal/directoryops/ ./internal/strm/config/)` 与 `(cd backend && go test ./internal/models/ -run TestMigrateVersion59AddsSyncPathIdempotencyTableAndEmbyTaskKey)`。
- 修改前端表单或字段定位后，运行 `(cd frontend && pnpm run type-check)`。
- 前端 API、保存流程和组件回归随 `(cd frontend && pnpm run test)` 执行，覆盖真实请求失败、来源／CSRF、字段定位、成功警告、失败保留输入、幂等键复用，以及详情或关联读取失败不提交默认空值。
