# 认证与浏览器会话

> 职责：定义首次管理员、本地管理员恢复、浏览器 Cookie 会话、CSRF、API Key 路由分层、可信代理（`trusted_proxies`）与本地下载代理的安全边界。
>
> 权威范围：本文档是认证、会话、API Key、可信代理模型与 Emby 下载权限的唯一架构权威；运行配置、日志脱敏和密钥来源见 [配置、密钥与日志](../operations/configuration.md)，反向代理部署配置见 [反向代理与 SSE](../operations/reverse-proxy.md)。
>
> 修改时机：修改管理员恢复、登录限流、注销、会话撤销、TOTP、Cookie、CSRF、`trusted_origins`／`trusted_proxies`、API Key 路由权限分层、`/proxy-115` 或 Emby 代理鉴权／下载权限时必须更新本文档。
>
> 相关代码：`backend/internal/app/{admin_recovery*,app,proxies,router,setup}.go`、`backend/internal/config/runtime/configruntime.go`、`backend/internal/httpapi/client_ip.go`、`backend/internal/models/{users,user_session,api_key,account}.go`、`backend/internal/validation/user_credentials.go`、`backend/internal/backup/restore.go`、`backend/internal/proxy/playback/proxy_ticket.go`、`backend/internal/proxy/emby302/{service/emby/{auth,download,media},util/https/web,web/web,web/cache/cache}.go`、`backend/internal/web/controllers/{users,auth_*,csrf,api_key,download_proxy,path,system,user_sessions}.go`、`frontend/src/stores/auth.ts`。

## 首次管理员

`config/config.yaml` 不保存管理员凭据。数据库初始化后若 `users` 表为空，启动阶段生成一次性初始化码输出到启动日志，创建首个管理员后立即失效；重启且仍无管理员时重新生成。

- **用户名与密码校验**：用户名去首尾空白后须为 3–20 位英文或数字；密码至少 6 位、UTF-8 编码长度不超过 72 字节（`validation.MaxUserPasswordBytes = 72`，超限返回 `400 / INVALID_REQUEST` 字段校验错误而非触发 bcrypt 失败），且不得为纯数字或纯字母（修改时不得与当前密码相同），以 bcrypt cost `12` 存储（低成本旧哈希在下次成功登录时升级）。密码分类随 Go 标准库 Unicode 表，登录仅检查非空以兼容存量密码。
- **时序防护与双层登录限流**：登录失败统一返回 `401 / AUTHENTICATION_INVALID`（`message="登录失败"`、`data=null`），绝不区分用户名、密码或 TOTP 错误。用户名查询与 `bcrypt` 比对在 `credentialSessionMu` 锁外执行，用户不存在时运行哑哈希比对（`models.CompareDummyPassword`）均衡耗时，通过后再加锁复核用户快照。进程内维护两层限流表（单表上限 `4096` 条，优先淘汰过期项再 LRU 淘汰）：主限流按 `(客户端 IP, 规范化用户名)` 统计，15 分钟内失败 `5` 次锁定 15 分钟；跨 IP 兜底限流按规范化用户名统计，15 分钟内累计 `4 × 阈值`（至少 `20` 次）锁定 15 分钟。成功登录清除对应计数，锁定返回 HTTP `429` 与剩余秒数。

## 本地管理员恢复

忘记密码或无法完成两步验证时，由拥有主机与配置目录访问权限的维护者在停服状态下执行本地恢复命令（操作方法见 [部署与持久化](../operations/deployment.md#管理员恢复)）。恢复不新增 Web/HTTP 接口，不依赖旧密码、TOTP 验证码或本机 `encryption.key`。

| 模式 | 认证数据变更 | 保留数据 |
| --- | --- | --- |
| 重置密码（`--reset-admin-password`） | `crypto/rand` 生成 24 位 ASCII 随机新密码；关闭 TOTP 并清空生效／待确认密钥；撤销管理员全部未撤销浏览器会话（保留审计） | 管理员 ID、用户名、QMediaSync API Key 及全部业务数据 |
| 删除管理员（`--delete-admin --yes`） | 删除唯一管理员，清空全部 `user_sessions` 与 `api_keys`（含历史孤立密钥，防 Webhook 残留校验） | 云盘账号、同步记录与业务配置（不恢复出厂设置） |

- **约束边界**：在单一事务内原子提交，仅连接已有 SQLite（`mode=rw`）或 PostgreSQL（校验 `migrator.schema_version == 75` 且 `users.password_hash` 存在，拒绝存在 `backups/migrate.zip` 或多／零管理员实例；旧内嵌状态边界见 [数据库运维](../operations/database.md#旧内嵌数据库)）。正常进程与恢复进程经配置目录 `.qmediasync.lock` 互斥，该锁由操作系统在文件关闭或进程退出时自动释放，**严禁手动删除正在使用的锁文件**（否则其他进程可能锁住不同 inode），跨目录／跨主机仍须人为确保停服，且执行离线恢复前必须停掉包含尚未支持该锁的旧版本在内的所有共享实例；新密码直接交付终端或系统弹窗（不落盘应用日志），收尾忽略普通中断信号。

## TOTP 两步验证

`POST /api/login` 仅在用户同时满足 `two_factor_enabled=true` 且存在有效加密密钥时核验 `totp_code`。

- **并发锁序与二次验证**：`POST /api/user/change`、`POST /api/user/two-factor/{setup,enable,disable}` 与登录会话创建共享 `credentialSessionMu` 串行提交，耗时 `bcrypt` 核验与哈希预计算一律在锁外执行，进锁后复核会话有效且凭据快照未变（失效会话返回 `401 / SESSION_INVALID` 并清 Cookie，不误记限流）。
- **90 秒单次重放防护**：`helpers.ConsumeTOTPCode` 在保留 `30s ± 1` 时间步时钟偏移容错的同时，在进程内记录每个用户已消费的时间步并维持 **90 秒**防重放窗口（写入时同步清理已过期条目），阻止同一验证码在窗口内被重复提交。
- **端点契约**：`POST /api/user/change` 须验 `current_password`（及已启用 TOTP 时的 `totp_code`）；已启用 TOTP 时再调 `setup`/`enable` 返回 `409 / TWO_FACTOR_ALREADY_ENABLED`；`setup` 使用 `config/encryption.key` 加密保存待确认密钥并仅本次返回明文 `otpauth_url`；`enable`/`disable` 均须核验当前密码与有效 `totp_code`（启用／关闭 TOTP 仅撤销其他设备，保留当前会话；若启用／关闭 TOTP 或 `POST /api/user/sessions/revoke-others` 撤销其他会话失败，接口须返回 `500 / INTERNAL_ERROR`）。待确认密钥不用于登录；Web 端不提供恢复码或绕过 2FA 的备用登录方式，无法登录时须走上述本地管理员恢复；`config/encryption.key` 丢失后已加密的 TOTP 等凭据不可解密，不得在文档或代码中假定可恢复（迁移与备份恢复预检契约见 [数据库运维](../operations/database.md#备份)）。

## 浏览器会话与 CSRF

- **Cookie 与双重提交防护**：登录签发 `auth_token`（`HttpOnly`、`Path=/`、`SameSite=Lax`、Host-only，HTTPS 下自动带 `Secure`）；`csrf_token` Cookie 供前端读取并在非安全方法（`POST`/`PUT`/`PATCH`/`DELETE`）通过 `X-CSRF-Token` 提交，服务端结合来源校验、`subtle.ConstantTimeCompare` 与会话内 CSRF 哈希验证（失败返回 `403`）。
- **会话与状态管理**：`user_sessions`（`expires_at`、`last_seen_at`、`revoked_at`）与 `api_keys`（`last_used_at` 等）等持久化时间及对外设备／密钥接口时间字段均存 **UTC Unix 毫秒 `int64`**（协议边界按各自规范换算：JWT `exp` 依 RFC 7519 签发为秒级 `NumericDate`，HTTP Cookie `MaxAge` 为秒）。`user_sessions` 控制有效性，改密／改名同事务撤销全部会话并清当前 Cookie；已撤销会话保留审计但从设备列表隐藏（当前设备置顶，其余按活跃时间倒序）。`GET /api/session` 无有效认证时固定返回 `200` 与 `data.authenticated=false`（`Cache-Control: no-store, private`），数据库异常返回 `5xx`。401 时前端清理状态并跳转登录而不重复调 `logout`。
- **恢复与清库隔离**：恢复启动返回的随机 `restore_receipt` 仅存前端内存并经 `X-Restore-Receipt` 授权查询状态与调用 `POST /api/backup/restart`（无效回执返回 `401 / RESTORE_RECEIPT_INVALID`，维护期业务与 `/api/session` 统一返回 `503 / DATABASE_MAINTENANCE`）；数据库恢复事务清空 `user_sessions` 且忽略归档会话。`POST /api/database/delete-all-table` 由独占维护门禁排空后台后删表并就地清理进程态与会话 Cookie，详情见 [数据库运维](../operations/database.md#修复与清库)。

## 请求错误码

认证与安全失败通过 [公共响应包络](../reference/api-response.md) 的顶层 `error_code` 区分，HTTP `401` 由对应认证拥有者设置私有 `WWW-Authenticate` challenge（`QMediaSyncSession`、`QMediaSyncApiKey`、`QMediaSyncRestoreReceipt`）：

| 错误码 | HTTP | 语义边界 |
| --- | --- | --- |
| `AUTHENTICATION_REQUIRED` | 401 | 受保护路由（含 STRM Webhook）缺少会话凭证或 API Key |
| `AUTHENTICATION_INVALID` | 401 | 登录凭据失败（固定“登录失败”），或 JWT/API Key 无效、对应用户不存在 |
| `SESSION_INVALID` | 401 | 会话不存在、已撤销、已过期或用户不匹配 |
| `REQUEST_ORIGIN_INVALID` | 403 | 请求来源缺失、格式无效或未命中同源／`trusted_origins` |
| `CSRF_TOKEN_INVALID` | 403 | CSRF 请求头、Cookie 或会话哈希校验失败 |
| `FORBIDDEN` | 403 | API Key 访问仅限浏览器会话的高危路由、`/proxy-115` 目标不合法或票据无效、非飞牛／非环回调用 `UpdateFNPath` |
| `CURRENT_PASSWORD_INVALID` | 400 | 改密或启用 TOTP 时当前密码错误或凭据已并发变更 |
| `TWO_FACTOR_CODE_REQUIRED` / `TWO_FACTOR_CODE_INVALID` | 400 | 已启用 TOTP 缺验证码或验证码错误 |
| `TWO_FACTOR_ALREADY_ENABLED` | 409 | 已启用 TOTP 时重复调用 `setup`／`enable` |

受保护请求查库故障返回 `500`（不清除有效会话），上游网盘故障不冒充本系统认证失败。

## API Key、路由权限分层、可信代理与下载代理

### API Key 与浏览器会话路由分层

- **API Key 校验边界**：接受 `X-API-Key` 或 `?api_key=`，免除 CSRF；`JWTAuthMiddleware()` 校验 `key_hash` 后同步核验归属用户仍存在。创建时生成 `qms_` + 24 位随机串，仅创建响应返回一次明文，库内仅存 SHA-256 `key_hash` 与前 8 位 `key_prefix`。`/emby/webhook` 与 `/jellyfin/webhook` 保留查询参数兼容媒体服务器插件；`/api/strm/webhook/*` 与 `/api/strm/tasks*` 走主 `/api` 认证分组。鉴权通过后按 `(apiKeyID, keyHash)` 在进程内以 `30s` 时间窗节流异步刷新 `last_used_at`（首次立即异步写入，`30s` 内跳过重复 `UPDATE`，缓存上限 `1024` 项，满容先淘汰过期项再清空防无界增长，对齐浏览器会话 `last_seen_at` 的 `60s` 节流策略）。
- **83 条高危路由隔离**：在 `JWTAuthMiddleware()` 之上叠加 `RequireSessionAuthMiddleware()`，API Key 访问一律返回 `403 / FORBIDDEN`（`Cache-Control: no-store, private`）；手动同步触发 `POST /api/sync/manual` 及只读状态查询（如 `GET /api/account/list`、`GET /api/115/status`、`GET /api/baidupan/status` 等）留在 `/api` 组，继续允许 API Key 自动化调用：
  - **退出与登录设备（4 条）**：`POST /api/logout`、`GET /api/user/sessions`、`DELETE /api/user/sessions/:session_id`、`POST /api/user/sessions/revoke-others`。
  - **凭据与两步验证（5 条）**：`POST /api/user/change`、`GET /api/user/two-factor/status`、`POST /api/user/two-factor/{setup,enable,disable}`。
  - **API Key 管理（4 条）**：`POST/GET /api/api-keys`（列表按 ID 升序）、`PUT /api/api-keys/:id/status`、`DELETE /api/api-keys/:id`。
  - **安全、媒体库、代理与日志写配置（11 条）**：`GET/POST /api/setting/{access-security,emby-config,jellyfin-config,network}`、`POST /api/setting/{fnos-proxy,network/test,log}`（注：不含明文凭据的脱敏读取如 `GET /api/setting/log`、`GET /api/setting/fnos-proxy` 及列表／状态读取仍按各自路由边界开放）。
  - **云盘账号管理与 QR/OAuth 授权（13 条）**：`POST /api/account/{add,update,openlist,delete,authorization/prepare,authorization/cancel}`、`POST /api/auth/115-qrcode-{open,status}`、`GET /api/115/oauth-{url,status}`、`POST /api/{115,baidupan}/oauth-confirm`、`GET /api/baidupan/oauth-url`（不含凭据的 `GET /api/account/list`、`GET /api/115/{status,appids}` 与 `GET /api/baidupan/status` 等只读路由仍允许 API Key 访问）。
  - **通知渠道凭据与管理（18 条）**：`POST/PUT /api/setting/notification/channels/{telegram,meow,bark,serverchan,webhook}`、`GET /api/setting/notification/channels/{telegram,meow,bark,serverchan,webhook}/:id`、`POST /api/setting/notification/channels/{status,test}`、`DELETE /api/setting/notification/channels/:id`（不含凭据的渠道列表 `GET /api/setting/notification/channels` 与通知规则 `GET/PUT /api/setting/notification/rules` 仍允许 API Key 访问）。
  - **刮削凭据与连接测试（6 条）**：`GET/POST /api/scrape/{tmdb,ai-settings}`、`POST /api/scrape/{tmdb-test,ai-test}`。
  - **数据库维护与危险操作（3 条）**：`POST /api/database/{delete-all-table,cleanup,repair}`。
  - **备份恢复（11 条）**：`GET /api/backup/{list,files,records/:id,download/:id,config,status}`、`POST /api/backup/{create,restore,upload-restore}`、`PUT /api/backup/config`、`DELETE /api/backup/records/:id`（`POST /api/backup/restart` 走独立恢复回执中间件）。
  - **在线更新（8 条）**：`GET /api/update/{last,channel,progress,status}`、`GET/POST /api/setting/update`、`POST /api/update/{to-version,cancel}`。

### 可信来源、可信代理与下载代理

- **可信来源（`trusted_origins`）**：非发布构建（`!helpers.IsRelease`）默认放行 Vite 开发源 `localhost:5173`／`127.0.0.1:5173`／`[::1]:5173`；发布构建默认仅同源，跨源须经 `POST /api/setting/access-security` 显式配置精确 `scheme://host[:port]`（写入 `settings.trusted_origins_json` 并热发布至 `configruntime`）。主站统一设置响应头 `X-Content-Type-Options: nosniff`、`X-Frame-Options: SAMEORIGIN` 与 `Referrer-Policy: same-origin`。
- **`trusted_proxies` 信任代理模型（唯一架构契约）**：
  - 全仓 **5 处** Gin 路由装配点（主站 `app/app.go` 与 `app/router.go`、飞牛分发 `app/proxies.go`、首次向导 `app/setup.go`、内嵌 Emby 302 `proxy/emby302/web/web.go`）在启动期统一调用 `r.SetTrustedProxies(nil)`，严禁运行期调用非线程安全的 `gin.Engine.SetTrustedProxies`。
  - 客户端 IP（限流、会话记录）与外部协议识别（Secure Cookie、同源判定）统一由 `httpapi.ClientIP`、`httpapi.RequestScheme`、`httpapi.IsHTTPS` 无锁读取 `configruntime` 预解析的 `[]netip.Prefix`。仅当 TCP 直连 `RemoteAddr` 命中受信任代理网段时，才从右向左解析 `X-Forwarded-For`（跳过受信任代理链，未命中回退 `X-Real-IP`）并采信 `X-Forwarded-Proto`；未命中时一律忽略转发头，直接使用 `RemoteAddr` 与实际 TLS 状态。同源校验始终对比实际请求 `Host`（不用 `X-Forwarded-Host` 替代）。
  - 默认包含回环与 RFC1918／ULA 私网段（`127.0.0.1/8`、`::1/128`、`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`fc00::/7`），经 `POST /api/setting/access-security` 保存为 `settings.trusted_proxies_json` 即时热生效（显式保存 `[]` 完全禁用代理头信任）。反向代理部署细节见 [反向代理与 SSE](../operations/reverse-proxy.md)。
- **敏感模型序列化**：`User.Password` 与 `Account.{Token,RefreshToken,Password}` 标记 `json:"-"`，不参与普通 API 响应序列化；`CreateTmpAccount` 返回不含敏感字段的独立 DTO。
- **`/proxy-115` 与百度不透明票据（`ProxyTicketStore`）**：仅放行 115 CDN 与百度网盘下载域名，要求 `url` 与服务端 `ticket` 二选一互斥（同缺／同传返回 `400`，无效／过期返回 `403`）。百度 302 重定向通过 `playback.ProxyTicketStore`（`internal/proxy/playback/proxy_ticket.go`，容量上限 `4096`、64 位十六进制随机票据、按直链剩余 TTL 自动过期淘汰）签发 `ticket` 并跳转 `/proxy-115?baidupan=1&ticket=...`，绝不在 `Location` 或日志暴露 `access_token`。首跳及每次重定向均执行同一白名单校验；仅转发 `Range`/`Referer` 与对应网盘 UA，**首跳及后续重定向均剥离或禁止发送 QMS Cookie**，响应剥离 `Set-Cookie`/`Set-Cookie2` 与逐跳头并固定设 `X-Content-Type-Options: nosniff`、`Content-Security-Policy: sandbox`；设置 `60s` `ResponseHeaderTimeout` 且 GET/HEAD 均传递请求 `context`（HEAD 直发上游 HEAD，不下载视频 Body）。
- **飞牛目录授权入口（`UpdateFNPath`）**：仅允许 `helpers.IsFnOS` 且直连 `RemoteAddr` 为环回地址（`net.SplitHostPort` + `IsLoopback()`，不走 `ClientIP()`）调用；对路径做 POSIX `path.Clean` 并拒绝空值、`.`、`/`、非绝对路径、含 `\` 或 NUL 及 `/dev`、`/usr`、`/etc`、`/var`、`/bin`、`/lib`、`/proc`、`/run`、`/boot`、`/sbin`、`/sys`、`/srv`、`/lib64` 及其子路径。

## Emby 302 鉴权与凭据隔离

- **Fail-closed 鉴权中间件（`ApiKeyChecker`）**：公开路由（`needCheck == false`）直接放行；受保护路由缺 `apiKey` 返回 `401`。已验证凭据缓存在有界内存（10 分钟 TTL、上限 `4096`）；缓存未命中请求 Emby `/emby/Auth/Keys`（响应体读取上限 `1 MiB`），仅 `2xx`/`403` 放行入缓存、`401` 返回 `401`，其余错误、超时或超限一律 fail-closed 返回 `502`。
- **缓存键、请求体上限与内部头剥离**：响应缓存键不区分大小写忽略 `Cookie`、`X-API-Key`、`X-CSRF-Token` 与 `X-Restore-Receipt` 查询参数和请求头；请求体读取上限 `8 MiB`（`MaxExtractReqBodyBytes`），超限无损回写拼接流（`newBody != nil` 时恢复 `c.Request.Body`）并跳过缓存。`respCacheWriter` 在写响应边界统一捕获并剥离内部 `X-Cache-*` 头（`X-Cache-Expired`、`X-Cache-Space`、`X-Cache-Space-Key`）。
- **出站与响应 Cookie 隔离**：Emby 302 普通代理、回源与 WebSocket 转发基于克隆请求头出站，剥离 QMS 会话 Cookie（`auth_token`、`csrf_token`）与保留头（`X-API-Key`、`X-CSRF-Token`、`X-Restore-Receipt`）；上游响应（含 WebSocket `ModifyResponse`）剥离上述 QMS 保留 `Set-Cookie`。

## Emby 代理下载权限

`proxy_options.download_strategy=direct`（策略配置见 [配置、密钥与日志](../operations/configuration.md#emby-302-运行参数与连接策略)）时：

1. 普通 `/Items/{id}/Download` 每次均使用当前请求用户的 Emby 凭据查询 `/Items?Ids={id}&Fields=CanDownload&Limit=1`（不传客户端 `UserId`，不借用 QMS 管理密钥），仅 HTTP `200` 匹配条目且 `CanDownload=true` 方放行（`401` 未授权、`403` 无权限、`404` 不存在、查询故障或字段缺失返回 `502` 停止）。
2. 权限核验**先于响应缓存与 STRM 取链**且不缓存权限结果；权限撤销后即时拦截新下载请求（已发出的网盘直链有效期内仍受签名 TTL 约束）。
3. `/Sync/JobItems/{id}/File` 按解码规范化路径识别（防尾斜杠／重复斜杠／查询串绕过，回源保留原 `RequestURI`），经 Targets/Ready 映射真实 `ItemId`／`MediaSourceId` 后执行同一权限检查，通过后跳转普通下载接口（不跳播放接口、不读写跳转缓存）；HEAD 执行真实权限校验而非固定返回成功。本地／代理资源直接流式回源并支持 Range/HEAD，远程 STRM 携带下载客户端 UA 取链，直链签名边界见 [115 STRM 直链解析](playback-and-preload.md#115-strm-直链解析)。

## 不变量

- 浏览器认证以 HttpOnly Cookie 与服务端 `user_sessions` 为准；登录失败不区分账号、密码或 TOTP 错误，限流同时保留 `(IP, 规范化用户名)` 主表与跨 IP 兜底表。
- API Key 的 `last_used_at` 和会话的 `last_seen_at` 异步写回使用提交任务时捕获的数据库连接。API Key 写回错误由认证层使用同一时点捕获的日志器记录。
- 凭据变更须撤销所有浏览器会话；改密与本地重置保留 API Key，删除管理员必须清理全部 API Key；耗时 `bcrypt` 计算不得阻塞 `credentialSessionMu`；TOTP 验证码须受 90 秒单次重放窗口约束；高危 83 条路由必须经 `RequireSessionAuthMiddleware()` 拦截 API Key。
- 全部 5 处 Gin 路由装配点在启动期必须设置 `SetTrustedProxies(nil)`；IP 与协议解析只能经 `httpapi` 读取 `configruntime` 预解析的 `trusted_proxies` 前缀，非受信任直连来源的转发头一律忽略。
- 未认证 `/api/session` 必须返回 `200` 与 `authenticated=false`；API Key 明文只在创建响应出现一次；`User.Password` 与 `Account.{Token,RefreshToken,Password}` 不进入普通 JSON 序列化。
- QMS 浏览器会话 Cookie 绝不经 `/proxy-115` 或 Emby 302 出站转发，上游亦不得覆盖 QMS Cookie；Emby 302 鉴权必须 fail-closed，百度 302 重定向必须签发 `ProxyTicketStore` 不透明票据，Emby `direct` 下载绝不绕过实时 `CanDownload` 校验。

## 验证方式

- **下载代理与不透明票据**：运行 `(cd backend && go test -race ./internal/web/controllers ./internal/proxy/playback)`，覆盖 `/proxy-115` 域名白名单、重定向校验、QMS Cookie 隔离、百度 `ProxyTicketStore` 不透明票据签发与过期淘汰；Emby 代理下载完整验证命令见 [改动范围与最小验证](../engineering/verification.md#改动范围与最小验证)。
- **认证、CSRF、路由分层、可信代理与恢复**：运行 `(cd backend && go test -race ./internal/httpapi ./internal/config/runtime ./internal/helpers ./internal/web/controllers ./internal/app)`，覆盖登录限流、时序防护、浏览器会话与 CSRF 双重提交、TOTP 90 秒单次重放防护、83 条 `sessionAPI` 路由分层、`trusted_proxies` / `trusted_origins` 解析、飞牛 `UpdateFNPath` 环回与路径约束及本地管理员离线恢复契约。
- **Emby 302 鉴权隔离与旧备份兼容**：运行 `(cd backend && go test ./internal/proxy/emby302/service/emby ./internal/proxy/emby302/web/cache ./internal/proxy/emby302/util/https ./internal/backup)`；前端认证改动按 [验证说明](../engineering/verification.md) 执行定向检查，HTTPS 反代下须人工核验 `Set-Cookie` 与 `X-Forwarded-*` 行为。
