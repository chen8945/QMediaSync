# 认证与浏览器会话

> 职责：定义首次管理员、浏览器 Cookie 会话、CSRF、API Key、可信来源和本地下载代理的安全边界。
>
> 权威范围：本文档是认证、会话和 API Key 行为的唯一说明；运行配置和密钥来源见 [配置、密钥与日志](../operations/configuration.md)。
>
> 修改时机：修改管理员恢复、登录、注销、会话撤销、两步验证、Cookie、CSRF、可信来源、API Key 或下载代理鉴权时必须更新本文档。
>
> 相关代码：`backend/internal/app/admin_recovery.go`、`backend/internal/app/app.go`、`backend/internal/app/proxies.go`、`backend/internal/app/router.go`、`backend/internal/app/setup.go`、`backend/internal/configruntime/configruntime.go`、`backend/internal/httpapi/client_ip.go`、`backend/internal/models/admin_recovery.go`、`backend/internal/models/users.go`、`backend/internal/models/account.go`、`backend/internal/backup/restore.go`、`backend/internal/playback/proxy_ticket.go`、`backend/internal/controllers/users.go`、`backend/internal/controllers/auth_*.go`、`backend/internal/controllers/csrf.go`、`backend/internal/controllers/api_key.go`、`backend/internal/controllers/auth_middleware.go`、`backend/internal/controllers/download_proxy.go`、`backend/internal/controllers/path.go`、`backend/internal/controllers/system.go`、`backend/internal/emby302/service/emby/auth.go`、`backend/internal/emby302/service/emby/download.go`、`backend/internal/emby302/util/https/web.go`、`backend/internal/emby302/web/cache/cache.go`、`frontend/src/stores/auth.ts`。

## 首次管理员

`config.yaml` 不保存管理员用户名和密码。数据库初始化后如果 `users` 表为空，程序会生成一次性初始化码并写入启动日志。登录页使用初始化码、用户名和密码创建首个管理员；成功后初始化码立即失效。重启且仍未创建管理员时会生成新的初始化码。

用户名去除首尾空白后必须为 3 到 20 个英文或数字字符；密码至少 6 个字符，不能是纯数字或纯字母，修改时不得与当前密码相同。密码使用 bcrypt 成本 `12` 哈希保存，旧成本哈希在下次成功登录后升级。初始化必须在可信网络内完成。

新密码的字母、数字分类采用 Go 标准库的 Unicode 字符表，随工具链升级包含新增字符。登录只检查密码非空，不重新套用新密码复杂度规则，因此字符分类更新不会阻止既有密码登录。

登录失败（包括用户名、密码和 TOTP 不匹配）对客户端统一返回“登录失败”，避免枚举凭据状态。用户名查询与 bcrypt 密码比对在 `credentialSessionMu` 锁外执行，避免慢哈希阻塞并发登录与凭据修改；当用户不存在时执行固定成本的哑哈希比对（`models.CompareDummyPassword`）以减轻时序侧信道差异，通过密码校验后再加锁复核用户快照（用户名、密码哈希、两步验证开关与密钥未变）并完成 TOTP 校验与会话创建。登录限流同时维护两层内存计数（单表上限 4096 条，超限时优先淘汰过期项再按最久未活跃淘汰）：主限流按“客户端 IP + 去除首尾空白并转小写后的用户名”统计，15 分钟窗口内累计 5 次失败后锁定 15 分钟；跨 IP 用户名兜底限流按规范化用户名统计，15 分钟窗口内累计达到 4 倍阈值（至少 20 次）后同样锁定 15 分钟，防止轮换 IP 暴力破解。成功登录会清除当前 `(IP, username)` 与该用户名的失败计数；被锁定时返回 HTTP `429` 和剩余等待秒数。限流状态只保存在当前进程内，多实例部署或进程重启不会共享该状态。

## 本地管理员恢复

忘记密码或无法完成两步验证时，由拥有部署主机和配置目录访问权限的维护者执行本地恢复命令；操作方法见 [部署与持久化](../operations/deployment.md#管理员恢复)。恢复不新增 Web 页面、HTTP 接口或数据库字段，也不依赖旧密码、TOTP 验证码或旧密钥能否解密。

| 操作 | 认证数据变更 | 保留的数据 |
| --- | --- | --- |
| 重置密码 | 生成随机新密码；关闭两步验证并清空生效、待确认密钥；撤销管理员全部未撤销的浏览器会话，保留既有撤销审计 | 管理员 ID、用户名、QMediaSync API Key，以及全部业务数据 |
| 删除管理员 | 删除唯一管理员，并清理全部浏览器会话和 QMediaSync API Key，包括历史孤立密钥 | 云盘账号、同步记录和业务配置；不执行恢复出厂设置 |

每种操作的认证变更都在一个事务中提交，失败回滚且不交付新密码。新密码复用 `crypto/rand` 随机值生成能力和现有密码校验、bcrypt 哈希规则，当前生成 24 位 ASCII 密码。恢复必须确认数据库中恰好有一名管理员，不把单例约束键误当作管理员 ID；缺失认证表、无管理员或存在多个管理员时拒绝执行，不自动迁移或修复。

删除管理员必须显式清理 API Key，因为部分 Webhook 直接校验密钥，不会再次查询管理员。恢复进程不生成初始化码；下次正常启动时重新生成初始化码并启用现有创建管理员流程。重置密码后应使用原用户名和新密码登录，并重新启用两步验证。

恢复仅连接已有 SQLite 或PostgreSQL 数据库，不创建数据库、不启动配置向导、schema 升级或后台任务，也不生成 JWT 密钥和本机加密密钥。存在 `backups/migrate.zip` 时拒绝恢复，避免在旧数据尚未处理完整的状态下修改认证信息。当前版本已移除内嵌数据库和旧库自动迁移能力；旧状态的处理边界见 [数据库运维](../operations/database.md#旧内嵌数据库)。

正常进程和恢复进程通过配置目录下的 `.qmediasync.lock` 互斥；锁由操作系统在文件关闭或进程退出时释放，不能手动删除正在使用的锁文件。正常启动必须先锁定目标配置目录，再执行 Windows 或飞牛旧目录迁移；迁移还须锁定源目录，源、目标的锁文件均保留原位。该锁保护共享同一配置目录的进程，不能代替跨主机、跨配置目录的数据库协调。执行恢复前必须停止所有连接同一数据库的 QMediaSync 实例，包括尚未支持该锁的旧版本。

应用日志只记录结果、管理员 ID、会话和两步验证清理情况、API Key 是否保留，不记录新密码；连接错误也不得泄露数据库密码或完整连接 URI。事务提交后，新密码通过终端或 Windows 原生窗口交付；Compose 恢复脚本关闭临时容器的日志驱动，结果只在脚本内存中暂存并于停启结束后展示。恢复成功但服务启动失败时，仍须交付新密码并单独报告启动错误；收尾阶段忽略普通中断信号，避免已提交的结果丢失。关闭输出后不能从应用日志找回密码，需要时重新执行重置。

## TOTP 两步验证

两步验证采用基于时间的一次性密码（TOTP）。`POST /api/login` 始终接收 `totp_code`；只有用户同时满足 `two_factor_enabled=true` 且存在有效加密密钥时，密码校验成功后才要求该验证码。

- `POST /api/user/change`、`POST /api/user/two-factor/setup`、`POST /api/user/two-factor/enable` 与 `POST /api/user/two-factor/disable` 在单进程内与登录会话创建共享 `credentialSessionMu` 串行提交，但耗时的 `bcrypt` 密码核验与新密码哈希预计算统一放在 `credentialSessionMu` 锁外执行，避免慢哈希阻塞并发登录与管理操作；进入短锁后重新核验当前浏览器会话仍然有效且用户凭据快照（密码哈希、两步验证状态与密钥）未发生并发变化，若锁外比对失败前会话已被并发撤销则返回 `401`（`SESSION_INVALID`）并清理 Cookie，不误记限流失败。
- `POST /api/user/change` 必须提供 `current_password` 进行二次验证，当用户已启用两步验证时还必须提供 `totp_code`（缺失返回 HTTP `400` 与 `TWO_FACTOR_CODE_REQUIRED`，验证码错误返回 HTTP `400` 与 `TWO_FACTOR_CODE_INVALID`，当前密码错误返回 HTTP `400` 与 `CURRENT_PASSWORD_INVALID`）；凭据二次验证与登录共用防爆破限流。
- 若用户已启用两步验证，再次调用 `POST /api/user/two-factor/setup` 或 `POST /api/user/two-factor/enable` 返回 HTTP `409` 和 `TWO_FACTOR_ALREADY_ENABLED`，必须先经密码与验证码关闭后才能重新配置。
- `POST /api/user/two-factor/setup` 为当前用户生成新的密钥和 `otpauth_url`，将密钥以本机 `config/encryption.key` 加密后保存为待确认值；明文只在这次响应中返回。
- `POST /api/user/two-factor/enable` 必须同时提供 `current_password`（错误返回 HTTP `400` 与 `CURRENT_PASSWORD_INVALID`）和待确认密钥对应的有效 `totp_code` 确认，同样接入防爆破限流，随后将待确认密钥转为生效密钥并清空待确认值。
- `POST /api/user/two-factor/disable` 必须同时提供当前密码和当前有效验证码，成功后清空生效与待确认密钥。
- 启用或关闭两步验证会撤销其他浏览器会话，保留执行操作的当前会话；若撤销其他会话失败，接口返回 HTTP `500`（`INTERNAL_ERROR`）。Web 端不提供恢复码或绕过两步验证的备用登录方式，无法登录时使用上述本地管理员恢复。

两步验证密钥是实例本地敏感数据，不能写入日志、API Key、环境变量或数据库明文列。丢失 `config/encryption.key` 会使已加密的密钥无法解密，不能通过文档或代码假定为可恢复。

数据库备份保留生效和待确认的 TOTP 密文，以及 API Key 的哈希和启用状态。迁移须另外保留原 `config/`，使目标实例使用原 `encryption.key`；不改变 TOTP 原密钥，原验证器可继续使用。新包和无清单旧包的恢复预检都验证非空 TOTP 密文能否用当前已加载密钥解密，失败在修改数据库前拒绝；预检不创建或加载新密钥，也不暴露密文。备份恢复不做重新加密，具体流程见[数据库运维](../operations/database.md#备份)。

## 浏览器会话与 CSRF

- 登录使用 `auth_token` HttpOnly Cookie，不在 Web Storage 保存 JWT。Cookie 使用 `Path=/`、`SameSite=Lax` 和 Host-only 范围；HTTPS 使用 `Secure`。
- `csrf_token` Cookie 可由前端读取；`POST`、`PUT`、`PATCH`、`DELETE` 通过 `X-CSRF-Token` 发送，服务端同时校验请求来源、使用 `subtle.ConstantTimeCompare` 常量时间比对请求头与 Cookie 令牌，并校验 session 中的 CSRF 哈希。
- `user_sessions` 控制会话有效性。退出、用户名或密码修改、两步验证变更和登录设备撤销都会更新该表；修改用户名或密码时在同一事务撤销全部浏览器会话并清除当前 Cookie；两步验证变更只撤销其他设备，保留当前会话。
- 单进程下登录会话创建、凭据修改及两步验证变更（`setup`、`enable`、`disable`）串行处理，并在操作前核验当前会话有效，避免旧凭据或已撤销会话继续改变认证状态。多实例共享数据库时需要跨实例锁或凭据版本机制。
- 已撤销会话保留审计，不显示在设备列表。当前设备排首位，其他设备按最后活跃时间倒序。
- 主动退出调用 `POST /api/logout` 撤销服务端会话；业务请求收到 `401` 时前端只清理状态、关闭实时连接并跳转登录，不再次调用 logout。CSRF 失败返回 `403`。
- 浏览器会话不进入新数据库备份；恢复在数据事务内清空目标 `user_sessions`，并忽略旧归档中的会话文件。恢复成功后所有浏览器重新登录，不能因缺少会话文件而保留目标旧会话。

`GET /api/session` 是会话状态查询。无 Cookie、无效或过期 JWT、已撤销会话均返回 `200` 和 `data.authenticated=false`；有效会话返回用户、会话和 CSRF 数据，始终设置 `Cache-Control: no-store, private`。内部故障返回 `5xx`，不得伪装匿名状态。登录成功后前端先调用该接口确认 Cookie；只有明确返回未认证时才提示 Cookie 问题。

前端认证请求由 `api/auth.ts` 封装，初始化、会话恢复和退出的状态流程仍由页面或 store 管理。登录凭据失败采用固定文案；来源、CSRF、限流和传输故障按 [前端错误处理约定](../engineering/frontend-development.md#api-响应与请求错误) 分类。业务请求认证失效后，拦截器标记本轮已处理的错误，页面不得重复提示；登录与会话查询保留独立的认证失效策略。

恢复启动时向已鉴权客户端返回本轮随机 `restore_receipt`，通过 `X-Restore-Receipt` 请求头授权读取对应恢复状态，以及本轮结束后请求重启应用。重启使用 `POST /api/backup/restart`，同时检查可信来源、恢复终态、需要重启及当前平台支持；重复请求不重复执行，准备失败允许重试。该回执不恢复登录权限，不写入 URL、Web Storage 或日志，服务重启后失效；无效回执返回 `401` 和 `RESTORE_RECEIPT_INVALID`。客户端状态查询和重启请求使用独立的认证失效处理，不因旧会话清空而丢失恢复结果。普通业务接口仍使用原鉴权，并在维护期间拒绝访问。

恢复进入维护后，登录及 `/api/session` 同样以 HTTP `503` 和 `DATABASE_MAINTENANCE` 拒绝请求，前端应明确提示等待恢复完成并重启服务。刷新浏览器不解除维护，还会丢失仅存内存的回执。结果页的“检查服务状态”只做读取：确认旧回执失效后，还要确认会话状态接口成功响应，才允许重新登录；普通代理 `401` 或仍返回维护错误不能当作服务已就绪。操作流程见 [备份和恢复状态](../operations/database.md#备份和恢复状态)。

`POST /api/database/delete-all-table`（仅限浏览器会话）采用类似的独占维护收尾契约：进入前校验 `db.IsMaintenance` 并通过进程内原子互斥防并发重入，使用 `context.WithoutCancel` 隔离客户端断连，在 30 秒排空预算内先停止后台任务与设置写入运行期，再通过 `db.BeginMaintenance` 锁存数据库独占维护门禁并清空全部业务表；随后执行不可逆进程态清理（停止保活、`configruntime.Reset()`、`db.Cache.Clear()`、原地重置 `models.ResetRuntimeSettingsState()`、清空网盘文件缓存、`realtime.GlobalLifecycle.Shutdown()` 并清除当前浏览器会话 Cookie），且在成功与维护态响应中均返回 `restart_required: true`，要求重启应用并重新初始化。

当前用户资料、两步验证和登录设备请求由 `api/userSettings.ts` 封装。只有业务成功后才能清空已提交的敏感输入、切换两步验证状态或刷新撤销后的设备列表；凭据修改响应的 `data=true` 才触发本地会话清理和重新登录。失败保留输入，来源、CSRF 和传输错误使用公共分类；取消和已处理的认证失效不重复提示。两步验证关闭失败不区分密码和验证码原因，登录接口的统一失败契约不变。

## 请求错误码

认证请求失败通过 [公共响应包络](../reference/api-response.md) 的顶层 `error_code` 区分原因，正文 `status` 与真实 HTTP 状态一致，并返回安全说明及诊断实例。

| 错误码 | 含义 |
| --- | --- |
| `AUTHENTICATION_REQUIRED` | 受保护操作（含 STRM Webhook）缺少登录凭证、API Key 或认证上下文。 |
| `AUTHENTICATION_INVALID` | 登录凭据失败，或受保护操作（含 STRM Webhook）的 JWT/API Key 无效、对应用户不存在。 |
| `SESSION_INVALID` | 会话不存在、已撤销、已过期或与用户不一致，不进一步区分具体原因。 |
| `REQUEST_ORIGIN_INVALID` | 来源缺失、格式无效或不在允许范围内，不能仅据此断言反向代理是唯一原因。 |
| `CSRF_TOKEN_INVALID` | CSRF 请求头、Cookie 或会话哈希校验失败。 |
| `FORBIDDEN` | 明确的禁止访问分支，包括使用 API Key 访问仅限浏览器会话的高危管理路由、`/proxy-115` 拒绝非 115／百度网盘链接或无效票据，以及非飞牛／非本机环回调用飞牛目录更新接口。 |
| `CURRENT_PASSWORD_INVALID` | 凭据修改或启用两步验证时提供的 `current_password` 不匹配或凭据状态已并发变化（HTTP `400`）。 |
| `TWO_FACTOR_CODE_REQUIRED` | 已启用两步验证的用户修改凭据时未提供 `totp_code`（HTTP `400`）。 |
| `TWO_FACTOR_CODE_INVALID` | 修改凭据或启用两步验证时提供的 `totp_code` 无效（HTTP `400`）。 |
| `TWO_FACTOR_ALREADY_ENABLED` | 两步验证已启用时再次调用 `setup` 或 `enable`（HTTP `409`）。 |

来源和 CSRF 拒绝返回 HTTP `403`。常规登录凭据失败统一返回 HTTP `401`、`AUTHENTICATION_INVALID`、`message="登录失败"` 和 `data=null`；不得通过任何字段区分账号不存在、密码错误或 TOTP 错误。请求格式或字段校验失败为 `400`，登录限流保留 `429` 和等待提示。登录 API 的 `skipAuthInvalidation` 继续保护已有会话。

受保护请求的会话、API Key 或用户查询发生数据库故障时返回 HTTP `500`，不作为认证失效、不清除有效会话；上游网盘凭据失败同样不能冒充本系统认证失败。匿名会话查询仍是 HTTP `200` 的正常结果，不带请求错误码。来源白名单、API Key 的 CSRF 豁免和 Cookie 安全属性保持。

HTTP `401` 由实际认证拥有者设置 `WWW-Authenticate`：Cookie 会话使用 `QMediaSyncSession realm="QMediaSync"`，API Key 使用 `QMediaSyncApiKey realm="QMediaSync"`，恢复回执使用 `QMediaSyncRestoreReceipt realm="QMediaSyncRestore"`。这些私有 challenge 描述现有输入机制，不新增 Basic/Bearer 登录方式。恢复回执失效只进入回执流程，不清除网页会话；认证、会话和敏感管理结果使用 private/no-store 缓存策略。

## API Key、路由权限分层、可信代理与下载代理

前端 API Key 管理通过领域 API 校验业务成功后再展示新建密钥或刷新列表。创建失败保留输入，状态写入失败恢复操作前的开关值；异常提示与诊断不包含密钥，取消和已处理的认证失效不重复提示。

### API Key 与浏览器会话路由分层

- API Key 接受 `X-API-Key` 或 `?api_key=`，不需要 CSRF；`JWTAuthMiddleware()` 在校验 `key_hash` 后会同步核验归属用户仍存在。`/emby/webhook` 与 `/jellyfin/webhook` 保留查询参数兼容只能配置 URL 的媒体服务器插件；`/api/strm/webhook/*` 与 `/api/strm/tasks*` 统一归口主 `/api` 认证分组。
- 创建时生成 `qms_` 前缀加 24 位随机字符的完整密钥，只在创建响应中返回一次。数据库只保存 SHA256 `key_hash`、前 8 位 `key_prefix`、状态和时间字段，不保存明文。
- 高危账号、安全边界、核心运维、备份与更新路由在 `JWTAuthMiddleware()` 之上叠加 `RequireSessionAuthMiddleware()`，仅允许浏览器登录会话（`authMethodSession`）访问；使用 API Key 访问一律返回 HTTP `403`、`FORBIDDEN` 且附带 `Cache-Control: no-store, private`。当前受保护的 43 条高危路由如下：
  - **退出与登录设备（4 条）**：`POST /api/logout`、`GET /api/user/sessions`、`DELETE /api/user/sessions/:session_id`、`POST /api/user/sessions/revoke-others`。
  - **凭据与两步验证（5 条）**：`POST /api/user/change`、`GET /api/user/two-factor/status`、`POST /api/user/two-factor/setup`、`POST /api/user/two-factor/enable`、`POST /api/user/two-factor/disable`。
  - **API Key 管理（4 条）**：`POST /api/api-keys`、`GET /api/api-keys`、`PUT /api/api-keys/:id/status`、`DELETE /api/api-keys/:id`。
  - **高危安全、媒体库与代理配置（11 条）**：`GET/POST /api/setting/access-security`、`GET/POST /api/setting/advanced`、`POST /api/setting/emby-config`、`POST /api/setting/jellyfin-config`、`POST /api/setting/fnos-proxy`、`POST /api/setting/network`、`POST /api/setting/network/test`、`POST /api/setting/http-proxy`、`POST /api/setting/test-http-proxy`。
  - **数据库维护与危险操作（3 条）**：`POST /api/database/delete-all-table`、`POST /api/database/cleanup`、`POST /api/database/repair`。
  - **备份与恢复管理（11 条）**：`GET /api/backup/list`、`GET /api/backup/files`、`GET /api/backup/records/:id`、`POST /api/backup/create`、`DELETE /api/backup/records/:id`、`POST /api/backup/restore`、`POST /api/backup/upload-restore`、`GET /api/backup/download/:id`、`GET /api/backup/config`、`PUT /api/backup/config`、`GET /api/backup/status`（`POST /api/backup/restart` 使用独立恢复回执鉴权）。
  - **在线更新（5 条）**：`GET /api/update/last`、`GET /api/update/channel`、`POST /api/update/to-version`、`GET /api/update/progress`、`POST /api/update/cancel`。
- API Key 可继续用于 Webhook、STRM 任务、同步目录、目录监控、刮削整理、上传／下载队列及常规配置只读查询等自动化接口。

### 可信来源、可信代理与下载代理

- CORS 和 CSRF 共享可信来源判断。仅在非发布构建（`!helpers.IsRelease`）默认允许 Vite 开发源 `http://localhost:5173`、`http://127.0.0.1:5173` 和 `http://[::1]:5173`；发布构建默认只允许同源，跨源部署必须通过网页「系统设置 → 账号与安全 → 访问与代理」（`POST /api/setting/access-security`）显式配置精确的 `scheme://host[:port]`（持久化在数据库 `settings.trusted_origins_json` 并原子发布至 `configruntime`，保存即时生效）。
- 启动期在全部 5 个 Gin 路由装配点（主站 `app.go` 与 `router.go`、飞牛播放分发 `proxies.go`、首次配置向导 `setup.go` 与内嵌 Emby 302 `emby302/web/web.go`）统一调用 `r.SetTrustedProxies(nil)`，严禁运行期调用非线程安全的 `gin.Engine.SetTrustedProxies`。客户端 IP 解析（登录与二次验证限流、会话 IP 记录）和外部协议识别（Secure Cookie、同源判断）统一由 `httpapi.ClientIP`、`httpapi.RequestScheme`、`httpapi.IsHTTPS` 从 `configruntime` 无锁读取预解析的 `[]netip.Prefix` 匹配器：仅当直连对端 `RemoteAddr` 命中受信任代理网段时，才从右向左解析 `X-Forwarded-For`（跳过受信任代理，未命中时回退 `X-Real-IP`）并采信 `X-Forwarded-Proto`。
- 受信任代理持久化在 `settings.trusted_proxies_json`，默认包含回环与 RFC1918／ULA 私网段（`127.0.0.1/8`、`::1/128`、`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`fc00::/7`），默认兼容绝大多数本机、局域网与 Docker 反代而阻止公网客户端直接伪造转发头；通过 `POST /api/setting/access-security` 显式保存空数组 `[]` 可完全禁用代理头信任。反向代理必须保留原始 `Host`，详细部署配置见 [反向代理与 SSE](../operations/reverse-proxy.md)。
- 主站路由中间件统一设置轻量安全响应头：`X-Content-Type-Options: nosniff`、`X-Frame-Options: SAMEORIGIN` 与 `Referrer-Policy: same-origin`。
- 用户与账号模型中的敏感凭据字段（`User.Password` 及 `Account.Token`、`Account.RefreshToken`、`Account.Password`）均标记 `json:"-"`，不在普通 JSON 响应中序列化；`CreateTmpAccount` 返回不含上述敏感字段的独立 DTO。旧版 v1 数据库备份恢复仍按数据库列名、JSON 名和结构体字段名回退解码这些字段，以兼容历史备份归档。
- `/proxy-115` 仅允许 115 CDN 和百度网盘下载域名，支持互斥的 `url` 或短时效服务端不透明 `ticket`（同时提供或同时缺失返回 `400`，票据格式无效、缺失或过期返回 `403`）；百度 302 播放重定向由 `playback.ProxyTicketStore`（`internal/playback/proxy_ticket.go`，有界容量 4096、64 位十六进制随机票据、按直链剩余 TTL 自动过期淘汰）签发 `ticket` 并跳转 `/proxy-115?baidupan=1&ticket=...`，彻底避免将 `access_token` 暴露在 `Location`、客户端 URL 或反代日志中。初始目标和每次重定向目标都执行同一白名单校验。
- 共享下载代理只转发客户端的 `Range`、`Referer`，并设置对应网盘的 UA；首跳和后续重定向均不转发浏览器 `Cookie`，包括 `auth_token`、`csrf_token` 及其他会话凭据。上游响应剥离 `Set-Cookie`、`Set-Cookie2` 与逐跳头（`Connection`、`Keep-Alive`、`Proxy-Authenticate`、`Proxy-Authorization`、`TE`、`Trailer`、`Transfer-Encoding`、`Upgrade`），并固定设置 `X-Content-Type-Options: nosniff` 与 `Content-Security-Policy: sandbox`。
- 共享 `Proxy115` 保持 GET 流式转发；内部以 HEAD 调用时向网盘仍发 HEAD，只返回状态和响应头，不读取或发送视频 Body。传输层设置 60 秒响应头超时（`ResponseHeaderTimeout`）而不对整段流式传输施加总超时，同时两种方法都传播请求 context，使客户端取消与服务停止能取消出站连接，不把 HEAD 转成整段 GET 后丢弃内容。主站 `/proxy-115` 的既有 GET 路由不变，飞牛 GET／HEAD 由应用入口局部分发，仍执行相同 URL 和逐跳重定向校验；维护准入与短许可边界见 [飞牛内部转交](../reference/fnos-proxy-api.md#播放接管与回退)。
- 尚未取得上游响应时，下载代理按实际错误链区分等待超时和其他失败，见 [公共响应分类](../reference/api-response.md#http-状态与错误分类)；失败的 HEAD 同样只写状态和响应头并保留诊断关联。
- `UpdateFNPath` 仅允许飞牛环境（`helpers.IsFnOS`）且 `RemoteAddr` 为环回地址（`net.SplitHostPort` 配合 `IsLoopback()`，不使用 `ClientIP()`）的本机调用，否则返回 `403`。输入路径执行 POSIX `path.Clean` 并进行严格目录前缀边界校验（拒绝空值、`.`、`/`、非绝对路径、含 `\` 或 NUL，以及 `/dev`、`/usr`、`/etc`、`/var`、`/bin`、`/lib`、`/proc`、`/run`、`/boot`、`/sbin`、`/sys`、`/srv`、`/lib64` 本身或其子路径），随后在 `RWMutex` 保护下更新 `AccessiblePathes`／`SharePathes`。

## Emby 302 鉴权与凭据隔离

- **Fail-closed 鉴权中间件（`ApiKeyChecker`）**：先匹配 URI 判断是否为公开路由，公开路由（`needCheck` 为 `false`）直接放行；受保护路由若缺少 `apiKey` 直接返回 `401`。已验证凭据使用有界内存缓存（10 分钟 TTL、上限 4096 条）；缓存未命中时向 Emby `/emby/Auth/Keys` 核验，读取上游响应体上限为 1 MiB。仅当上游返回 `2xx` 或 `403` 时放行并写入缓存；上游返回 `401` 时返回 `401`；上游请求失败、读取异常、响应体超限或返回其他状态码时一律 fail-closed 返回 `502`。
- **缓存键、请求体上限与内部头剥离**：`emby302` 响应缓存计算键时，不区分大小写地忽略 `Cookie`、`X-API-Key`、`X-CSRF-Token` 与 `X-Restore-Receipt` 查询参数和请求头，防止 QMS 会话或管理凭据参与或污染缓存键；缓存键计算及 `https.ExtractReqBody` 最多读取 8 MiB（`MaxExtractReqBodyBytes`）请求体，超过上限时将已读前缀与原始流无损拼接恢复（`service/emby/media.go` 始终在 `newBody != nil` 时回写 `c.Request.Body`），并跳过缓存。`respCacheWriter` 在首次写响应头/正文及响应结束的传输边界统一捕获并剥离内部 `X-Cache-*` 控制头（`X-Cache-Expired`、`X-Cache-Space`、`X-Cache-Space-Key`），覆盖可缓存、禁用缓存与跳过缓存路径，避免内部缓存控制头泄露给客户端。
- **出站与上游响应凭据隔离**：`emby302` 向 Emby 发起普通请求、回源及 WebSocket 转发时基于克隆请求头出站（不修改原入站请求头），剥离 QMS 会话 Cookie（`auth_token`、`csrf_token`，保留其他 Cookie）与保留头（`X-API-Key`、`X-CSRF-Token`、`X-Restore-Receipt`）；上游返回头（含 WebSocket `ModifyResponse`）剥离 QMS 保留的 `Set-Cookie`（`auth_token`、`csrf_token`）。

## Emby 代理下载权限

`direct` 策略下，普通 `/Items/{id}/Download` 每次都使用当前请求的 Emby 凭据查询 `/Items?Ids={id}&Fields=CanDownload&Limit=1`，不携带客户端指定的 `UserId`，不使用 QMediaSync 配置的 Emby 管理密钥代替用户凭据。只有 HTTP 200、返回匹配条目且明确 `CanDownload=true` 才允许继续。认证失败返回 401，无权限返回 403，条目不存在返回 404；查询失败、响应异常或权限字段缺失返回 502，停止处理。策略取值与默认值见[配置](../operations/configuration.md#emby-302-下载与本地媒体)。

权限检查先于响应缓存和 STRM 取链，权限结果不缓存。撤销权限后，新的下载请求即使已有直链响应缓存也必须拒绝；已经发出的网盘直链无法即时撤销，其可用期限由网盘签名决定。

`/Sync/JobItems/{id}/File` 用于客户端离线同步文件传输，`id` 是同步任务项 ID。代理在下载中间件中通过 Targets／Ready 映射真实媒体 ItemId 和 MediaSourceId，再进行同样的下载权限检查，成功后跳转普通下载接口，不跳转播放接口。同步入口不读取或写入跳转缓存，映射失败或权限无法确认时停止处理，不走通用异常回源。下载按解码、规范化后的路径识别，尾斜杠、重复斜杠及查询参数不能绕过同步授权或改派普通下载路由；回源保留原始 RequestURI。下载 HEAD 执行实际下载处理，不返回未经处理的固定成功状态。此处以当前凭据对真实媒体的下载权限作为放行依据，不增加任务所有者限制；原生同步文件接口的 HEAD 成功不能作为下载权限或任务归属的证明。

权限通过后，本地文件或本地代理资源直接将原下载请求回源给 Emby，保留 Range、HEAD 和原生响应；文件内容不缓冲到响应缓存。远程 STRM 继续携带下载客户端 UA 取链，115 签名与 UA 的边界见[115 STRM 直链解析](upload-and-strm-processing.md#115-strm-直链解析)。

## 不变量

- 浏览器认证只使用 HttpOnly Cookie，会话状态以服务端 `user_sessions` 为准；前端状态不能替代鉴权。
- 登录失败不得向客户端区分用户名、密码或 TOTP 错误；进程内限流除主限流 `(客户端 IP, 规范化用户名)` 外，还保留跨 IP 规范化用户名兜底限流。
- 凭据变更必须撤销所有浏览器会话；普通改密和本地重置保留 API Key，删除管理员恢复必须清理全部 QMediaSync API Key。
- 待确认的 TOTP 密钥不得用于登录；Web 端修改凭据（`POST /api/user/change`）、启用（`enable`）和关闭（`disable`）两步验证都必须完成当前密码（及条件 TOTP）二次验证，且耗时 `bcrypt` 计算不得在 `credentialSessionMu` 锁内执行，亦不得泄露 TOTP 密钥。本地恢复仅在停服并持有配置目录锁时清空两步验证。
- 高危账号、安全配置、数据库运维、备份与在线更新路由必须经由 `RequireSessionAuthMiddleware()` 拦截 API Key，仅允许浏览器会话执行。
- 全部 Gin 路由引擎在启动期必须设置 `SetTrustedProxies(nil)`；客户端 IP 与 HTTPS 协议识别只能经 `httpapi.ClientIP`、`httpapi.RequestScheme`、`httpapi.IsHTTPS` 读取 `configruntime` 原子发布的受信任代理前缀，非受信任直连来源的转发头一律忽略。
- `POST /api/database/delete-all-table` 必须经独占维护门禁并清空内存运行态、缓存与会话 Cookie，且始终返回 `restart_required: true`。
- 恢复的多项认证变更必须原子提交，新密码不得进入日志；恢复失败不得返回未提交的凭据。
- 未认证的 `/api/session` 是正常匿名状态，必须返回 `200` 与 `authenticated=false`，不能返回伪造的认证错误。
- API Key 明文只能在创建响应出现一次，日志和数据库不得保存完整值。
- 跨源部署必须显式配置可信来源，SSE 不作为跨源 Cookie 通道。
- 浏览器 Cookie 只用于 QMediaSync 会话鉴权，不能经下载代理或 Emby 302 代理发送给网盘、CDN 或上游 Emby；Emby 302 上游响应也不得覆盖 QMS 会话 Cookie。
- 受保护的 Emby 302 路由鉴权必须 fail-closed，上游异常或响应超限时拒绝放行；百度 302 播放重定向必须通过 `playback.ProxyTicketStore` 签发不透明票据，不得在 `Location` 或代理 URL 中暴露 `access_token`。
- `UpdateFNPath` 仅接受飞牛环境下的本机环回 `RemoteAddr` 调用并严格拦截系统目录前缀；`User.Password` 与 `Account.{Token,RefreshToken,Password}` 不参与普通 API JSON 序列化。
- Emby `direct` 下载不得通过响应缓存、同步到播放的跳转或权限检查失败后的回源绕过真实媒体的下载权限。

## 验证方式

- Emby 普通／同步下载、权限撤销与流式回源运行[Emby 代理下载验证](../engineering/verification.md#emby-代理下载验证)。
- 运行 `(cd backend && go test -race ./internal/controllers -run '^TestProxy115')` 与 `(cd backend && go test ./internal/playback -run 'TestProxyTicket')`，覆盖 115、百度网盘首跳及同域、跨允许域重定向的 Cookie 隔离与响应头剥离，以及不透明代理票据容量、TTL 与互斥校验。
- 运行 `(cd backend && go test ./internal/httpapi ./internal/configruntime)` 与 `(cd backend && go test ./internal/controllers/ -run 'Test.*(Login|Session|Auth|CSRF|APIKey|Credential|TwoFactor|RateLimiter|UpdateFNPath|CreateTmpAccount|RequireSession|DeleteAll)')`、`(cd backend && go test ./internal/helpers/ -run TestTOTP)` 覆盖认证、会话、CSRF、API Key 权限分层、受信任代理网段解析、两步验证并发与 `409`/撤销错误传播、锁外 `bcrypt`、限流、清库维护门禁、飞牛目录更新边界与敏感 DTO 脱敏场景。
- 运行 `(cd backend && go test ./internal/emby302/service/emby ./internal/emby302/web/cache ./internal/emby302/util/https ./internal/backup)`，覆盖 Emby 302 fail-closed 鉴权、缓存边界、出站与响应 Cookie 隔离以及旧版备份秘密字段兼容恢复。
- 管理员恢复的 SQLite、PostgreSQL、命令入口及 Compose 脚本验证命令见 [验证说明](../engineering/verification.md#管理员恢复验证)，覆盖事务回滚、损坏旧凭据、非固定管理员 ID、认证清理和业务数据保留。
- 运行 `(cd frontend && pnpm lint)`、`(cd frontend && pnpm run type-check)` 检查前端认证调用改动。
- 代理或 Cookie 部署改动在 HTTPS 测试环境检查 `Set-Cookie`、`X-Forwarded-Proto`、受信任代理网段和可信来源行为；真实域名与证书配置无法在单元测试中覆盖时，在变更说明中记录。
