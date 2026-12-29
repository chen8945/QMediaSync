# API 响应与请求错误

> 职责：定义 QMediaSync 自有普通 JSON API 的响应包络、HTTP 状态与机器错误分类、诊断关联与前端消费契约。
>
> 权威范围：本文档是公共响应结构、`APIResponse[T]` 字段与错误分类的唯一契约；输入边界见 [请求校验约定](../engineering/request-validation.md)，具体业务数据结构见各专题文档。
>
> 修改时机：修改公共输出、状态分类、错误字段、`error_code`、诊断规则或前端统一解包时同步更新本文档。
>
> 相关代码：`backend/internal/httpapi/`、`backend/internal/web/{controllers,requests}/`、`backend/internal/proxy/emby302/`、`backend/internal/app/`、`backend/assets/db_config.html`、`frontend/src/api/response.ts`、`frontend/src/constants/http.ts`、`frontend/src/http/{client,envelope,errors,authInterceptor}.ts`。

## 范围与统一包络

自有普通 JSON API（管理接口、版本公告、日志历史、首次数据库向导、自有 STRM Webhook）统一返回 `application/json` 与 `APIResponse[T]`（自定义契约，不使用 `application/problem+json`；不保留历史数值 `code`、裸 JSON 或嵌套错误兼容）。SSE、HTML、静态资源、纯文本日志、文件下载、Range/HEAD、重定向、第三方 Webhook 确认与兼容代理遵循各自协议，透传上游 JSON 时不因含 `code`/`status`/`error_code` 而包裹为管理包络。

|字段|类型|成功|请求失败|
|---|---|---|---|
|`status`|整数|必须，等于真实 HTTP `2xx`|必须，等于真实 HTTP `4xx/5xx`|
|`message`|字符串|可选，安全人类提示|必须，非空安全说明|
|`data`|领域类型|必须，完整保留结果|必须，通常 `null`；明确部分结果除外|
|`error_code`|字符串|省略|必须，稳定机器原因|
|`instance`|URI 引用|省略|必须，本次请求诊断关联标识|
|`field_errors`|数组|省略|存在字段校验错误时返回|
|`warnings`|字符串数组|存在提交后应用警告时返回|省略|

- **`field_errors`**：每项含 `field`、`message` 及可选 `client_id`（用于定位暂存规则）；空 `field_errors`、`warnings` 省略。绑定后由领域/DTO 校验定位字段（[校验约定](../engineering/request-validation.md#错误码映射与响应边界)）；`nullable` 布尔传 `false` 仍为合法输入。
- **合法空值**：`data=null/false/0/""/[]` 均为合法结果，严禁以真假判成败；机器分支只依据真实 HTTP 状态、已知 `error_code` 与领域结构。

```json
// 200 成功示例
{ "status": 200, "message": "设置已保存", "data": { "enabled": true }, "warnings": ["设置已保存，但本地应用未完成"] }
// 400 字段错误示例
{ "status": 400, "message": "同步源目录不能为空", "data": null, "error_code": "INVALID_REQUEST", "instance": "/request-errors/7A7wstj6PbJMv1NyF0hMxb4r", "field_errors": [{ "field": "sync_path.base_cid", "message": "不能为空" }] }
```

## HTTP 状态与领域错误分类

HTTP 状态与正文 `status` 一致。`httpapi` 通过 Go 错误链匹配 sentinel/领域错误决定状态与 `error_code`（不按控制器名或文案推断；DB 故障与资源不存在分离；上游网盘失效不映射为系统会话失效）：

|状态|通用使用条件|
|---|---|
|`200`|查询成功、同步/保存完成或正常空闲（删除可返回 `data=null`）|
|`201`|创建资源成功（有地址时设 `Location`；幂等创建按契约重放）|
|`202`|异步任务已持久受理，返回任务标识/状态，完成由任务系统确认|
|`400`|绑定、格式、参数或输入校验失败（保留 `field_errors`）|
|`401`|QMediaSync 会话、API Key 或恢复回执无效（写 `WWW-Authenticate`）|
|`403`|权限不足、来源拒绝、CSRF 拒绝或浏览器会话独占路由拒绝 API Key|
|`404`|本地资源或自有接口不存在|
|`405`|路径存在但方法不支持（返回 `Allow`）|
|`409`|状态冲突、幂等请求在途或任务重复入队|
|`413`|超过请求或上传体积限制|
|`422`|格式合法但批量条目全被领域规则拒绝（如 `STRM_BATCH_ALL_REJECTED`）|
|`429`|命中限流策略（保留等待信息）|
|`500`|数据库或内部故障（未知错误用安全通用说明）|
|`502/504`|作为网关/代理时上游响应无效（`502`）或超时（`504`）|
|`503`|临时不可用、恢复维护或服务未就绪|

典型领域错误映射与边界约束：

|场景|状态 / `error_code`|处理与边界约束|
|---|---|---|
|默认 API 请求体超限|413 / `REQUEST_TOO_LARGE`|主站与首次配置向导 `/api/*` 默认限制请求体不超过 `16 MiB`（`/api/backup/upload-restore` 豁免并沿用备份归档专用上限）；`httpapi` 自动将 `*http.MaxBytesError` 提升为 `413 / REQUEST_TOO_LARGE`|
|高风险浏览器会话独占路由|403 / `FORBIDDEN`|共 83 条浏览器独占路由拒绝 API Key（[认证分层](../architecture/authentication-sessions.md#api-key-与浏览器会话路由分层)）|
|文件浏览来源排序校验|`400 / INVALID_REQUEST`|保留原 `field_errors`，不因后续访问网盘改判上游失败（[输入校验](../engineering/request-validation.md#业务域校验入口)）|
|日志 cursor / `file_id` 失效|`409 / LOG_CURSOR_INVALID`|补读/订阅缺 `file_id` 或身份不符返回 `409`，前端重拉文件快照（[实时事件](../architecture/realtime-events.md#通用日志)）|
|在线更新查询与触发|`400 / UPDATE_TARGET_UNAVAILABLE`、`400 / UPDATE_SIGNING_KEY_MISSING`、`400 / UPDATE_CHECKSUM_MISSING`、`400 / UPDATE_SIGNATURE_MISSING`、`500 / UPDATE_RELEASE_LOOKUP_FAILED`|目标版本缺包、缺内置签名公钥或缺校验/签名文件均返回 `400`；拉取发布失败返回 `500`；不支持方式与源不可达返回 `503`（[部署说明](../operations/deployment.md#在线更新运行态唯一权威契约)）|
|AI 识别连接测试|`504 / UPSTREAM_TIMEOUT`、`500 / AI_TEST_FAILED`|错误链判超时为 `504`，其余 `500`；日志保留 `error.message`/HTTP 状态并用草稿 API Key 脱敏|
|115 直链与重新刮削|`400 / UPSTREAM_CREDENTIALS_INVALID`、`504 / UPSTREAM_TIMEOUT`、`502 / UPSTREAM_ERROR`|SDK 保留原始错误链并用当前凭据脱敏；本地配置/DB 故障仍返回 `500 / INTERNAL_ERROR`|
|共享下载代理|`504 / UPSTREAM_TIMEOUT`、`502 / DOWNLOAD_PROXY_FAILED`|取得响应前判超时或失败（请求取消归后者）；已得上游状态/Range/HEAD 原样透传|
|多端播放副本取链|`404 / RESOURCE_NOT_FOUND`、`500 / INTERNAL_ERROR`|先查本地原文件索引不走网盘；SDK 错误归上游分类，取消/预算耗尽不回退原文件（[多端播放](../architecture/playback-and-preload.md#115-多端播放链路)）|
|同步/刮削重复入队|`409 / TASK_ALREADY_EXISTS`|任务已排队或运行中保留原任务；未知入队错误返回 `500 / INTERNAL_ERROR`|
|删除仍有关联目录或监控规则的账号|`409 / ACCOUNT_HAS_SYNC_PATHS`、`409 / ACCOUNT_HAS_DIRECTORY_UPLOAD_RULES`|同一短事务核实关联 `sync_paths` 与 `directory_upload_rules`，存在任一关联时保留账号与配置（[账号关联语义](account-authorization.md#账号关联语义)）；查询/删库故障返回 `500 / INTERNAL_ERROR`|
|通知规则引用失效渠道|`404 / NOTIFICATION_CHANNEL_NOT_FOUND`|不写入规则；渠道与规则并发见 [`notification_rules`](database-schema.md#notification_rules)|
|数据库清理受阻|`503 / DATABASE_MAINTENANCE`、`409 / CLEANUP_IN_PROGRESS`|维护窗口由中间件先拦 `503`；在途冲突或 `AcquireOperation` 遇维护门禁返回 `409`（[数据库运维](../operations/database.md#历史数据自动留存与手动清理)）|
|STRM Webhook 批量与取消|`422 / STRM_BATCH_ALL_REJECTED`、`409 / IDEMPOTENCY_KEY_CONFLICT`、`409 / STRM_TASK_NOT_CANCELLABLE`|`422` 在 `data` 保留逐项 `results`（见 [STRM Webhook](strm-webhook.md)）|

## 规范接口域与契约收口

1. **6 组 `/api/setting/*` 分域设置接口**（写入均实时落库热生效，外加通知渠道 `/api/setting/notification/*`，见 [数据库热生效配置汇总](../operations/configuration.md#数据库热生效配置汇总)）：
   - **日志设置**：`GET/POST /api/setting/log`（写仅会话）：日志级别、单文件大小、保留份数与天数。
   - **访问与代理**：`GET/POST /api/setting/access-security`（仅会话）：`trusted_origins` 与 `trusted_proxies`。
   - **网络代理与更新镜像**：`GET/POST /api/setting/network`、`POST /api/setting/network/test`（读写与测试均仅会话；已移除旧 `/api/setting/{http-proxy,test-http-proxy}`）：`outbound_proxy_url` 与自定义 `github_mirror_url`。
   - **媒体服务器与代理**：`GET/POST /api/setting/emby-config`、`GET/POST /api/setting/jellyfin-config`（读写均仅会话）、`GET/POST /api/setting/fnos-proxy`（写仅会话）：媒体库与反代配置；`emby-config` 内嵌 `proxy_options`/`custom_assets` 即时热应用至 Emby 302。
   - **传输并发与网盘速率**：`GET/POST /api/setting/transfer-providers`：传输并发、115／百度（`baidupan_api_qps`）／OpenList（含 `openlist_retry_delay_seconds`）QPS 与秒传等待（已移除旧 `POST /api/115/queue/rate-limit` 及旧 `/api/setting/{threads,strm-config}`）。
   - **STRM 默认与播放加速**：`GET/POST /api/setting/strm-defaults`、`GET/POST /api/setting/playback`：STRM 默认生成规则（含 `min_video_size_bytes`）与全局播放、本地代理、多端播放、预加载及直链校验策略。
2. **目录监控与同步／刮削规范**：独立目录监控使用 9 个 `/api/directory-uploads*` 规范路由与按同步目录批量扫描 `POST /api/directory-upload/sync-paths/:sync_path_id/scan`，删除同步目录使用 `DELETE /api/sync/path/:id?directory_upload_action=detach|delete`（见 [同步目录与目录监控 API](sync-path-api.md)）；刮削路径规范路由 `/api/scrape/paths`、`/api/scrape/paths/:id`、`/api/scrape/paths/{start,stop,toggle-cron}` 与 `/api/scrape/sync-paths`；分页及批量参数统一 snake_case（`page_size`、`scrape_path_ids`）。
3. **时间戳与更新通道**：全局持久化及接口时间戳（含 `NotificationRule` 的 `created_at`/`updated_at`、`/api/version` 的 `build_time` 等）统一采用 **UTC Unix 毫秒 `int64`**（外部协议边界如 JWT `exp` 秒、Cookie `MaxAge` 秒、OAuth `expires_in` 秒、Emby `MinDateLastSaved` RFC3339 与 `RealtimeEvent.timestamp` 等按各自协议保留）；`GET /api/update/channel`（仅会话）返回 `{mode, label, mirror_url, proxy_configured}`（`mode` 为 `custom_mirror`/`proxy`/`direct`/`builtin_mirror`）。

## 任务反馈、输出与诊断

- **任务与应用反馈**：异步操作 `202` 仅表持久受理（见 [后台目录操作](sync-path-api.md#后台目录操作)）；查询失败任务仍返回 HTTP `200`（失败保留于 `data.status`/`data.error_code`）；提交后本地应用失败返回成功 + 顶层 `warnings`（不自动回滚/重提）；部分受理/部分失败在错误包络保留 `data.accepted/items` 或 `data.deleted_ids/failures`（不透传内部对象）；STRM `request_id`/`task_ids`/`results` 不被 `instance` 替代。
- **集中写出与响应流安全**：`internal/httpapi` 在写头前序列化 JSON，编码失败且可写时返回安全 `500`；已发送部分内容或原生流/下载出错不追加第二段 JSON（仍可补写诊断日志）；`HEAD` 仅提交状态与响应头；`OPTIONS` 经 CORS 握手后终止链条。
- **诊断关联（`/request-errors/<24 位随机标识>`）**：不提供公开查询接口、不接收客户端自定义 `instance`；仅记录方法、安全路径、状态、`error_code` 与脱敏内部原因，绝不转储 Query/Request/Response/Cookie/Token（日志脱敏规则见 [日志行为与脱敏](../operations/configuration.md#日志行为与脱敏)）。
- 请求上下文已取消且错误链匹配 `context.Canceled` 时，API 失败诊断按 `INFO` 记录，即使响应写出同时失败。此分类仅用于日志级别，诊断仍记录接口选择的 HTTP 状态和 `error_code`。内部取消、超时及其他故障继续按常规错误规则分级。
- **Panic 恢复与跨端脱敏**：普通 JSON API 恢复器将 panic 类型、描述与 goroutine 调用栈放入内部 Cause 记一次 `ERROR` 关联同一 `instance`（不进公开正文）；非 JSON 请求（非 `/api/*`、原生流或 `HEAD`）同样由恢复器捕获并调用 `c.Abort()`，经 `AppLogger` 记录脱敏 Cause（未初始化时回退标准日志），并在响应尚未写出时返回 `500`。115 QR/OAuth 失败诊断同时使用账号旧凭据与本次新 Token 脱敏；OpenList 验证失败通过 `OpenListVerificationError` 附带候选及刷新过程中出现的 `Secrets` 交由公共诊断脱敏（不猜旧缓存）。诊断沿用 QLogger 等级过滤（拒绝 `Info`、故障 `Error`、`Debug` 补充细节）；首次建库向导早于 AppLogger 时回退标准启动日志。

## 前端消费、不变量与验证

- **分层消费**（`http → api → composable/store → 页面`）：公共层校验包络与 HTTP 状态一致性（完整保留成功 `data/message/warnings`）；失败分支保留原始错误响应供读取部分结果，合法包络的安全 `message`（含 `5xx`）可直接提示，非包络错误用安全回退（见 [前端 HTTP 边界](../engineering/frontend-development.md#http-与实时状态生命周期)）。
- **核心不变量**：正文 `status` 恒等于 HTTP 状态；成功/部分结果不丢失；错误、任务失败与提交后警告分离；登录与内部故障不误清系统会话；原生协议不被改写。
- **验证**：由 `internal/httpapi`、核心控制器真实 Gin 路由（CORS/404/405/原生流）、前端 `envelope`/`errors` 与向导 fetch 用例覆盖，执行命令见 [验证说明](../engineering/verification.md)。
