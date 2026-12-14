# 请求校验约定

> 职责：定义 HTTP Request DTO、通用校验规则、前后端共享夹具与控制器错误投影边界。
>
> 权威范围：本文档维护跨模块的请求绑定、校验分层与错误映射契约；具体接口字段以对应专题参考文档为准。
>
> 修改时机：调整 `internal/validation` 通用规则、`internal/web/requests` 分工、错误码投影或 `frontend/src/constants/validation.ts` 共享常量与夹具时必须更新本文档。
>
> 相关代码：`backend/internal/validation/`、`backend/internal/web/requests/`、`backend/internal/web/controllers/`、`backend/internal/notification/config/`、`frontend/src/constants/validation.ts`。

## 校验边界与职责分工

QMediaSync 的 HTTP 输入校验分为三层，各层职责严格分离：

1. **通用纯校验层（`internal/validation`，L0）**：无状态跨模块规则，不访问数据库、不依赖 `gin.Context`、不处理业务流程，统一返回 `validation.Error`（格式为 `字段：原因`）。
2. **Request DTO 层（`internal/web/requests`，L12）**：负责 JSON Body / Query 参数绑定、字段必填/范围/枚举/条件规则校验（`Validate()` 及场景化 `ValidateSave()` / `ValidateCreate()` / `ValidateUpdate()`）、输入规范化（暴露 `NormalizedXxx()`）与模型转换（`ToModel()`）。
   - DTO 按业务域组织为 `settings.go`、`accounts.go`、`sync.go`、`scrape_path.go`、`scrape_settings.go`、`directory_upload.go`、`emby.go`、`fnos_proxy.go`、`backup.go`、`database_cleanup.go`、`notification.go`、`users.go`、`connections.go`、`strm_webhook.go`、`strm_results.go`、`emby_webhook.go`、`jellyfin_webhook.go`、`browse_sort.go`（委托 `internal/cloud/browser`），并将通用操作拆分为 `common.go`、`file_ops.go`、`logs.go`、`scrape_ops.go`、`queue.go`。
3. **控制器与应用层（`internal/web/controllers`、`internal/notification/config` 等）**：
   - **`internal/web/controllers/*.go` 严禁出现 Gin `binding:` 标签**；绑定后立即调用 `Validate()`，落库与调用下游只消费 `NormalizedXxx()` 返回值（防止校验后绕过归一化）。
   - 数据库存在性、账号归属、状态冲突及外部服务连通性校验保留在控制器或应用服务层（例如通知配置统一经 `internal/notification/config` 编排读取、校验、事务与应用）。
   - 纯内部 Go 函数与后台任务不额外构造 DTO；`session_id` 路径参数、`app/setup.go` 启动期向导请求、multipart 上传流大小限额及部分无参触发接口保留为受控例外，不得扩大。

### 通用规则速览（`internal/validation`）

| 函数 | 规则与边界 |
| --- | --- |
| `NonBlank` / `Length` | 去除首尾空白后非空；按 rune 计数并拒绝控制字符 |
| `PositiveID` / `OptionalID` / `RangeInt` / `RangeInt64` | `PositiveID` 要求 `1 <= value <= math.MaxInt64`（防止 SQLite 负 `int64` 回绕与 PostgreSQL `pgx` `int64` 溢出）；`OptionalID` 允许 `0` 或 `1..math.MaxInt64`；`RangeInt` / `RangeInt64` 执行整数闭区间检查 |
| `OneOfInt` / `OneOfString` | 显式整数或字符串白名单 |
| `HTTPURL` / `ProxyURL` / `DownloadProxyURL` / `PortInRange` | 三者共用校验顺序（`url.Parse` + 非空 `Host` → 协议白名单 → 显式端口 1–65535）；`ProxyURL` 经 `ProxySchemeSupported`/`ProxySchemeHint` 与 `helpers` 传输层共享白名单 |
| `Cron` | 基于 `robfig/cron/v3` 的 `cron.ParseStandard` 校验 |
| `ExtList` / `RegexList` | 扩展名必须以 `.` 开头且无空白；`RegexList` 限 `≤ 256` 条、单条非空且 `≤ 1024` 字节，保留原文逐项编译并在错误字段带 `[i]` 下标 |

### URL 校验边界

- 形如 `http://:8096`、`http://:1080` 的本机简写 `Host` 非空且 `Hostname()` 为空，Go 可正常出站拨号，前后端均必须放行；仅拒绝空 `Host`（如 `socks5://`、`localhost:1080`）与越界显式端口（`0` 或 `>65535` 须返回端口专属提示）。
- `helpers.createProxyTransport` 必须整体调用 `validation.ProxyURL`（复用同一协议白名单、Host 与端口校验及错误文案），避免“测试代理”与真实出站产生校验漂移（例如拒绝 `socks5://h:99999` 等端口越界地址）。

### Cron 表达式边界

- 仅支持标准 5 位 Cron（`分 时 日 月 周`，如 `0 * * * *`、`*/10 * * * *`）与 `robfig/cron` 描述符（`@hourly`、`@daily`、`@midnight`、`@weekly`、`@monthly`、`@yearly`、`@annually`、`@every 1h30m`）；不支持 6 位秒级 Cron 或 Quartz `?`/`L`/`W`/`#` 语法。Emby 条目同步默认值为 `0 * * * *`。

### 批量 ID 请求上限

- `requests.MaxBatchIDCount = 10000` 限制单次批量 ID 列表条目数，覆盖 `IDListRequest`、`IDCSVRequest`、`SaveRelScrapePathRequest` 与 `SaveScrapeStrmPathRequest`；超出上限时校验失败并返回 `400`（`error_code="INVALID_REQUEST"`）。

## 错误码映射与响应边界

- 绑定失败与 `Validate()` 返回的 `validation.Error` 经 `httpapi.InvalidRequest` 投影为 HTTP `400`、`error_code="INVALID_REQUEST"` 与结构化 `field_errors`；JSON 语法/字段类型错误由绑定层拒绝，不放宽必填或零值语义（`is_enabled=false`、`is_active=false` 为合法显式值）。
- 文件/备份上传或外部 Webhook 请求体超限返回 HTTP `413`（如 `BACKUP_ARCHIVE_LIMIT`、Emby/Jellyfin Webhook `4 MiB` 上限）；可识别的上游连接测试超时返回 `504 / UPSTREAM_TIMEOUT`；任务互斥冲突返回 `409`（如 `TASK_ALREADY_EXISTS`、`CLEANUP_IN_PROGRESS`、`LOG_CURSOR_INVALID`）。
- 授权、下载代理与 Webhook 入站校验失败前均须先脱敏已知凭据，完整包络、状态码与诊断字段见 [API 响应与请求错误](../reference/api-response.md)。

## 跨端校验边界与共享夹具

- **前端校验常量唯一来源**：`frontend/src/constants/validation.ts` 维护与后端对齐的范围与枚举常量（`THREAD_LIMITS`、`DEFAULT_BAIDUPAN_API_QPS`、`RAPID_WAIT_LIMITS`、`BACKUP_LIMITS`、`BACKUP_DEFAULT_CRON`、`BACKUP_MAX_UPLOAD_BYTES`、`LOG_ROTATION_LIMITS`、`EMBY_ADVANCED_LIMITS`、`SCRAPE_THREAD_LIMITS`、`AI_TIMEOUT_LIMITS`、`STRM_CUSTOM_OPTIONS`、`HTTP_URL_PATTERN`、`CRON_DEFAULTS`、`PROXY_SCHEMES`、`PROXY_PORT_RANGE` 与派生的提示文案），配合 `frontend/src/utils/formValidation.ts` 的 `validateIntegerRange` 复用整数区间表单规则。前端校验仅用于即时反馈，绝不替代后端校验。
- **代理 URL 前端对齐**：前端 `validateProxyUrl` 按“空白与控制字符 → 格式 → 协议白名单 → 端口范围”手写切分校验，不直接依赖 `new URL()` 宽容解析，保持与 `validation.ProxyURL` 一致且放行 `scheme://:port`。

### STRM 正则预检

- **STRM 正则前后端共享测试夹具**：跨端正则语法预检契约由唯一共享夹具 `backend/internal/validation/testdata/strm_regex_cases.json` 锚定，后端 `internal/validation/rules_test.go` 与前端 `frontend/test/utils/strmRegex.test.ts` 同时消费。前端 `strmRegex.ts` 仅做临时副本语法预检（适配 `i/m/s/U`、`\A`、`\z`、`\Q...\E` 等并拦截前后向断言/反向引用等不支持语法），绝不改写用户输入；最终合法性仍以后端 Go `regexp` 为准。

## 业务域校验入口

各业务域的精确字段、状态机与入站兼容性规则由对应权威文档唯一维护：

- **同步目录聚合、目录监控与后台操作**：[同步目录与目录监控 API](../reference/sync-path-api.md)
- **文件/目录浏览排序与共享缓存（`internal/cloud/browser`）**：[文件浏览排序、共享缓存与写操作安全](../reference/sync-path-api.md#文件浏览排序共享缓存与写操作安全) 与 [API 响应与请求错误](../reference/api-response.md)
- **115 OSS 上传分片、目录监控上传与 STRM 处理**：[上传和 STRM 后处理流程](../architecture/upload-and-strm-processing.md)
- **播放直链、`/proxy-115` 域名白名单与 302 代理边界**：[播放与预加载](../architecture/playback-and-preload.md) 与 [认证与浏览器会话](../architecture/authentication-sessions.md)
- **STRM Webhook 入站与任务管理**：[STRM Webhook 与任务查询](../reference/strm-webhook.md)
- **Emby / Jellyfin 独立配置、提取与 Webhook 入站**：[媒体库同步](../architecture/emby-library-sync.md)
- **账号授权更换与 OpenList 凭据校验**：[账号授权与更换](../reference/account-authorization.md)
- **逻辑备份列表、恢复互斥与风险边界**：[数据库运维](../operations/database.md)
- **刮削命名模板与路径穿越防护**：[刮削命名模板与其他类型 NFO](../reference/scrape-rename-templates.md)

### 关键入站与解析安全边界

- **Emby / Jellyfin Webhook 严格解析**：`requests.ParseEmbyWebhook` 与 `requests.ParseJellyfinWebhook` 限制请求体 `4 MiB`、合法 UTF-8 与 UTF-16 代理项、最大 **64 层**嵌套，拒绝重复 JSON 键（含大小写折叠重复）与尾随多份 JSON；Emby `Item.Path` 保留字面空格与换行（仅拒 NUL，且增强描述正文不得覆盖 JSON 文件路径），两入口均严禁原始请求体落日志（URL 凭据、查询参数与片段不进入持久收件记录）。
- **备份恢复请求互斥与路径隔离**：`BackupRestoreRequest` 要求正数 `record_id` 与非空 `file_name` 严格二选一（同填或同缺均拒）；`file_name` 仅允许备份目录根层 `.zip` 文件名，拒绝绝对路径、路径分隔符（`/`、`\`）、路径穿越（`..`）、Windows 盘符（`:`）及 NUL 字节。
- **孤儿刮削记录降级与 DB 错误区分**：`GET /api/scrape/records` 遇到所属 `scrape_paths` 已缺失（`gorm.ErrRecordNotFound`）的孤儿记录时，保留完整非空列表项并将 `source_type`、`rename_type`、`scrape_type` 置空、`path_is_scraping` / `path_is_renaming` 置 `false`；若读取目录遇到真实数据库故障则必须返回 `500 / INTERNAL_ERROR`，不得当作孤儿记录退化返空。

## 不变量

- 前端校验只用于即时反馈，不能代替后端 DTO、控制器或业务层校验。
- `internal/web/controllers` 严禁引入 Gin `binding:` 标签；所有规范化后的字段在落库或外调时必须通过 `NormalizedXxx()` 读取。
- 外部 `form` / `json` 字段名与兼容性规则不得因重构 DTO 擅自变更；增改范围或枚举时必须同步更新 `frontend/src/constants/validation.ts` 与共享夹具。

## 验证方式

- 修改通用规则或 Request DTO 时，按改动范围运行定向测试：
  `(cd backend && go test -count=1 ./internal/validation ./internal/web/requests ./internal/web/controllers)`
- 修改前后端共享校验常量、代理校验或 STRM 正则夹具时，同时运行前端验证：
  `(cd frontend && pnpm lint && pnpm exec vitest run test/utils/strmRegex.test.ts test/components/StrmRegexInput.test.ts test/components/AppNetworkSettings.proxy-url-validation.test.ts && pnpm run type-check)`
