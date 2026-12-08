# 账号授权与更换

> 职责：定义云盘账号授权、更换授权的接口、来源边界、短时会话、访问凭证刷新和落库语义。
>
> 权威范围：本文档维护 115 账号更换授权的跨后端、前端和数据库契约、115 与百度网盘访问凭证的定时刷新，以及 OpenList 登录和 Token 回写边界；账号字段和迁移以 [数据库 schema 与迁移](database-schema.md) 为准，通用请求校验以 [请求校验约定](../engineering/request-validation.md) 为准。
>
> 修改时机：修改账号授权入口、`authorization_id` 传递、授权来源兼容性、确认提示、原子更新、访问凭证刷新策略或失败回滚边界时必须更新本文档。
>
> 相关代码：`backend/internal/controllers/account.go`、`backend/internal/controllers/open115.go`、`backend/internal/requests/accounts.go`、`backend/internal/requests/connections.go`、`backend/internal/v115/auth/`、`backend/internal/v115/openapi/`、`backend/internal/synccron/synccron.go`、`backend/internal/models/account.go`、`backend/internal/openlist/`、`frontend/src/views/accounts/AppCloudAccounts.vue`、`frontend/src/components/cloud-auth/`、`frontend/src/composables/useV115DeviceAuthorization.ts`。

自有授权管理接口使用 [公共 JSON 响应契约](api-response.md)。网盘返回的凭据状态与业务码仍由所属客户端解释，不表示 QMediaSync 会话失效。

## 账号关联语义

账号表的 `id` 是本地关联的稳定主键。同步目录、刮削目录、任务历史和同步文件等数据只关联这个 ID；成功更换授权不会创建新账号，也不会迁移或复制这些记录。

删除账号前必须先成功读取并确认没有关联的同步目录。存在关联目录时保留账号和目录，返回明确的业务冲突；关联查询或删除失败时保留账号，不能把查询失败当成无关联目录，也不撤销有效的 STRM 预加载作业。状态分类见 [公共响应分类](api-response.md#http-状态与错误分类)。

更换授权只允许在原 `source_type` 内进行。当前完整 UI 覆盖 115：115 账号可以选择有效的 115 APP ID、内置中转或受支持的第三方服务，但不能切换为百度网盘、OpenList 或其他来源。115 和百度网盘的已有账号仍保留不带 `authorization_id` 的普通授权/重新授权入口，以兼容历史账号。OpenList 使用账号密码或令牌直接认证，不显示授权入口；其他不支持的来源触发授权时提示“不支持该网盘类型的授权”，不发起请求。

新授权的 `user_id` 不需要等于旧值，但非空 `user_id` 在本地账号表中必须唯一；`name` 也必须唯一。临时账号尚未完成授权时允许使用空值，不会因为空 `name` 或空 `user_id` 互相冲突。已有账号按 `account_id` 复用，不会按 `user_id` 自动合并或迁移。

## 准备更换授权

受保护接口：`POST /api/account/authorization/prepare`。

请求体：

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `account_id` | 是 | 已存在的原账号 ID。 |
| `source_type` | 是 | 目标网盘来源，必须与原账号一致；当前更换流程实际支持 `115`。 |
| `auth_source_type` | 115 必填 | `built_in_appid`、`built_in_relay`、`third_party_service` 或 `custom_appid`。 |
| `auth_provider` | 115 必填 | 与目标来源匹配的 provider，例如 `official_pkce`、`qmediasync`、`moviepilot`、`clouddrive`。 |
| `app_id` | 视来源 | 目标 APP ID；内置中转可以使用其默认值。 |
| `app_id_name` | 视来源 | 目标应用显示名。 |
| `custom_app_name` | 自定义 APP ID 时 | 自定义应用显示名。 |
| `confirmed` | 是 | 必须为 `true`，表示用户已完成风险确认。 |

成功响应的 `data` 只包含短时会话信息，不包含访问凭据：

```json
{
  "authorization_id": "随机字符串",
  "expires_in": 600
}
```

服务端会把账号 ID、已校验的目标来源、创建时间和过期时间保存在内存中。每个账号同时只允许一个未完成的更换会话；重复准备请求会被拒绝，前端开始新的 QR/OAuth 流程前必须先停止并取消旧流程。准备会话成功后，同时清理该账号不带 `authorization_id` 的旧二维码和 OAuth 状态；即使旧请求已经在远端飞行中，最终提交前也会再次检查状态和账号会话，不能在更换流程之后回写。会话默认 600 秒有效，成功原子提交后立即消费；过期、服务重启或用户取消只会使本次流程失效，不会修改原账号。`POST /api/account/authorization/cancel` 可按账号 ID 和会话 ID 取消流程；取消会同时清理对应的 QR/OAuth 临时状态，包含已进入用户信息查询阶段但尚未提交的会话。最终写库前会 claim 会话，取消与提交在同一进程锁上排队，取消先获得锁时不会执行写库。

## 授权流程传递

准备会话成功后，前端把 `authorization_id` 原样传给对应授权流程。后端不信任后续请求中自行修改的应用字段，而是从会话读取目标来源。

115 的 PKCE `code_verifier` 和 115 / 百度中转 OAuth state 内的随机字段使用密码学安全随机源，允许多个请求并发生成。`code_verifier` 保持 64 个字符，state 内的随机字段保持 16 个字符，字符集均为 ASCII 大小写字母和数字。

### QR 授权

- `POST /api/auth/115-qrcode-open` 接收 `account_id` 和可选 `authorization_id`。
- `POST /api/auth/115-qrcode-status` 接收 `account_id`、`uid` 和可选 `authorization_id`。
- 二维码状态绑定账号、二维码 UID 和会话 ID，有效期为 300 秒；轮询请求的会话 ID 必须与生成二维码时一致。
- 前端在等待扫码阶段每 1 秒轮询一次；状态变为已扫码后轮询间隔放宽到 3 秒。已扫码后服务端要串行完成取令牌、查用户信息和写库，降低这一阶段的轮询频率可以减少同期数据库写入竞争。
- 二维码状态过期或取消后会从内存清理；用户关闭二维码弹窗时前端会使飞行中的请求失效并通知后端取消会话。准备新的更换会话会清理旧的普通二维码状态，旧状态的最终提交和会话失效操作互斥。
- 更换流程使用目标 APP ID 创建临时客户端，不提前覆盖旧账号的缓存客户端或数据库字段。页面刷新或关闭时即使卸载通知未送达，重新进入账号页也会读取当前标签页的暂存会话并回收服务端状态。

### OAuth 授权

- `GET /api/115/oauth-url` 接收 `account_id`、`redirect_url` 和可选 `authorization_id`。
- `GET /api/115/oauth-status` 接收 `account_id`、`state` 和可选 `authorization_id`；服务端同时校验 OAuth 状态的账号、provider 和目标会话。
- OAuth 轮询状态一次只允许一个请求 claim；未完成或外部请求失败会释放 claim，拿到令牌后要等原子保存成功才消费 state，避免并发请求重复写入。
- 准备更换授权时会删除同账号旧的无会话 OAuth state；旧轮询即使已拿到令牌，也必须在保存前确认 state 仍存在，并通过无会话提交锁检查账号没有活动的更换会话。
- `POST /api/115/oauth-confirm` 接收 `account_id`、`data` 或 `payload`，并可接收 `authorization_id`。回调中的会话 ID 若存在，必须与请求中的值一致。
- OAuth provider 会把会话 ID 放进受保护的状态或回调参数；前端只回传状态和回调字段，不构造目标来源或令牌。
- Relay/CloudDrive 这类直接跳转 OAuth 在离开页面前会把待处理的账号 ID 和会话 ID 暂存在当前标签页的 `sessionStorage`；返回时只有带回相同会话 ID 的回调才继续确认。无回调、会话 ID 不匹配或确认失败时取消并清理该会话，成功确认后清理暂存值。

不带 `authorization_id` 的请求继续执行新建账号和原有重新授权路径，保持兼容。

## 原子落库

授权控制器先使用目标来源和新令牌请求 115 用户信息。只有用户信息请求成功后，`Account.ReplaceV115Authorization` 才通过一条原子 `UPDATE` 同时更新以下字段：

- `app_id`、`app_id_name`；
- `auth_source_type`、`auth_provider`；
- `token`、`refresh_token`、`token_expiries_time`；
- `user_id`、`username`、`token_failed_reason`。

用户信息校验失败时，诊断脱敏同时采用账号旧凭据和本次目标令牌，不为获取脱敏信息提前写库；安全输出与关联诊断见 [公共响应契约](api-response.md#输出与诊断)。

该更新不修改 `id`、`name` 或任何同步、刮削、任务关联表。更新成功后才刷新按账号 ID 缓存的 115 客户端，并消费 `authorization_id`。目标令牌无效、用户信息请求失败、唯一性冲突、更新失败、取消或超时都会保留旧授权的来源、应用、令牌和用户信息。

账号身份或凭据成功提交、条件刷新／清空或删除后，使该账号旧的 STRM 预加载作业失效，取消待处理工作并阻止迟到链接发布。失败提交或条件守卫不匹配不撤销有效后台。预加载不主动刷新授权，不改变普通播放重试，也不代替下述定时刷新及 Token CAS 规则。

115 共享客户端按账号 ID 复用。授权提交成功后通过 `GetClient` 一次发布 APP ID、access_token 和 refresh_token 的完整凭据；普通业务通过 `GetCachedClient` 复用已有客户端，不用旧账号快照覆盖新凭据。待授权校验使用不进入共享缓存的临时客户端。

115 授权替换不再先查询 `user_id` 再更新目标行，而是依赖 `provider_user_id` 列上的 `idx_accounts_provider_user_id` 部分唯一索引作为并发冲突的最终判定；SQLite 下这条单语句更新没有读快照升级窗口。SQLite 连接池仍固定为一个连接，以串行化其他写事务；连接池边界见 [数据库运维](../operations/database.md)。数据库返回的账号身份唯一性错误会映射为稳定的模型错误，调用方可安全保留旧授权并提示重复账号。

百度网盘 OAuth 也遵循相同的失败保护：先使用新 access token 的临时客户端获取用户信息，再用一条原子 `UPDATE` 同时写入新凭据和 `user_id`/`username`。如果用户 ID 唯一性冲突或更新失败，旧凭据和旧用户信息保持不变。

## 访问凭证定时刷新与失效

115 访问凭证由 `TokenCron` 每 5 分钟检查一次。账号在 `token_expiries_time` 前 30 分钟进入刷新窗口；access_token 过期后只要 refresh_token 仍存在，刷新会一直按 cron 节奏重试，直到成功或 refresh_token 被判定失效。刷新使用账号快照创建的临时客户端，成功后经带重试的条件写库落库并更新共享客户端；落库失败时保留待写记录等待补传（见下文），refresh_token 旋转语义下旧凭据不会被远端旧结果覆盖。

共享客户端的 APP ID、access_token 与 refresh_token 作为不可变整体原子发布。业务请求在入队前读取一次凭据快照，该请求及其重试使用同一 access_token；后续请求可以读取刷新或授权替换后的新凭据。共享客户端的条件刷新与清空必须原子比较旧凭据后替换，不能拆成独立检查和赋值；仅更新令牌时保留当前 APP ID。网络请求不持有客户端缓存锁。

刷新失败按 115 官方错误语义分流：

| 失败类别 | 判定 | 行为 |
| --- | --- | --- |
| 凭证失效 | 业务码 40140116（已解除授权）、40140119（refresh_token 已过期）、40140114/40140115/40140120（格式/签名/校验失败） | 清空数据库与共享客户端凭据，写入 `token_failed_reason`，触发由 `v115open.SetTokenInvalidCallback`（`backend/internal/v115/openapi/auth.go`，在 `backend/internal/app/bootstrap.go` 装配）注册的同步失效回调并发送重新授权通知 |
| 可重试失败 | 网络错误（DNS、超时、连接失败）、40140117（刷新太频繁）、40140121（刷新失败） | 保留数据库与客户端凭据，仅记录日志，等待下一轮 cron 重试 |

- 刷新请求对网络类错误做请求内重试：最多 5 次、间隔 10 秒，让瞬时网络抖动在一轮内消化。
- 40140117 与凭证失效码不做请求内重试，避免对着频控或已死亡的 refresh_token 连续发请求。
- `v115open.IsRefreshTokenDead` 是凭证失效判定的唯一入口，`synccron` 和 `RefreshToken` 共用该判定；只有它返回 true 时才允许清空凭据或触发凭证失效回调。
- 数据库凭据清空仍走 `ClearTokenIfCurrent` / `ClearTokenIfCredentialsMatch` 条件更新，失效回调与定时任务并发时凭据已更新的一方获胜。

### 百度网盘刷新

百度网盘访问凭证由同一 `TokenCron` 检查，账号在 `token_expiries_time` 前 24 小时进入刷新窗口。refresh_token 官方有效期为 10 年，每次刷新返回新的 refresh_token。刷新不直连百度，而是经内置默认授权中转（默认 `https://api.mqfamily.top/baidupan/oauth-url?action=refresh`，不通过数据库或网页配置；如需自定义，可通过环境变量或 `config/.env` 中的 `AUTH_SERVER` 覆盖，同类可选覆盖还包括 115／百度 OAuth 登录中转 `NEW_AUTH_SERVER` 及百度默认应用标识 `BAIDUPAN_APP_ID`，优先级均为 `config/.env` > 进程环境变量 > 内置默认值，refresh_token 加密在 state 参数中传递），本机不持有 App Secret。

百度客户端按账号复用：普通业务通过 `baidupan.GetCachedClient` 复用已有共享客户端，缓存命中时直接返回原实例，不用旧账号快照覆盖已轮换或刚更新的凭据；授权替换提交成功后才通过 `baidupan.NewBaiDuPanClient` 写入新凭据。上传、浏览和同步的每次 HTTP 请求都读取独立的 Token 快照；已持有客户端的后续请求（包括后续上传分片和创建文件）能读取新发布的凭据。缓存命中、直接设置、刷新和清空必须统一原子读写 Token，网络请求不持有缓存锁；条件刷新与清空须原子比较旧 Token 后替换，不能拆成独立检查和赋值，以免覆盖已经更换的凭据。

百度刷新失败按 OAuth 字符串错误码分流（`baidupan.IsRefreshTokenDead` 是唯一判定入口）：

| 失败类别 | 判定 | 行为 |
| --- | --- | --- |
| 凭证失效 | OAuth 错误 `invalid_grant`（Refresh Token 无效或已撤销）、`expired_token`（已过期或已使用） | 清空数据库与共享客户端凭据，写入 `token_failed_reason`，发送重新授权通知 |
| 可重试失败 | 网络错误（含中转不可达）、响应格式异常、`invalid_client` / `invalid_request` 等配置类错误 | 保留数据库与客户端凭据，仅记录日志，等待下一轮 cron 重试 |

- 刷新请求对网络错误和响应格式异常做请求内重试：最多 5 次、间隔 10 秒，单次请求超时 60 秒；OAuth 业务错误不重试。
- 缺少 `access_token` 或 `expires_in` 的响应按格式异常处理，禁止零值凭据写入数据库；中转未返回新 refresh_token 时沿用旧值，避免清空仍有效的凭据。
- 百度网盘接口返回的凭证类 `errno` / `error_code`（`-6`、`110`、`111`、`20016`、`20017`、`31045`）统一归类为 `TokenInvalidError`：它只代表 `access_token` 层面的失效或过期，不影响 `refresh_token`，定时刷新成功后自动恢复，不触发清空凭据或重新授权。

### 轮换结果落库重试与待写补传

115 和百度网盘的 refresh_token 都是单次有效的旋转式令牌：刷新成功的一刻服务端已消费旧 token，新 token 只存在于响应中。刷新成功后的落库失败等同于响应丢失，数据库残留的旧 refresh_token 下一轮会被判死并触发清空重授权。为收窄该窗口：

- 115（队列化）和百度网盘的刷新请求在尚未进入 HTTP 发送阶段（115 排队、限流／速率等待、发送前检查及两端重试退避期间）收到取消时立即返回，不发送或重发请求；一旦进入 HTTP 执行阶段，停机取消不直接中断底层 HTTP 传输，而是均给予独立有界宽限（3 秒，适配 `App.Stop()` 的 5 秒定时任务收尾预算）以收完响应并将已成功解析的新凭据送入首次持久化链路，若远端在宽限内仍无响应则超时中止，避免单次消费型旧凭据在停机收尾阶段丢失或长时间阻塞关停。
- 刷新成功后的条件写库经 `persistTokenWithRetry` 重试：最多 5 次、间隔 10 秒。即使刷新返回后已触发停机取消，仍会保证执行至少一次条件写库（避免已消费旧令牌后的新凭据仅留在内存中随停机丢失），仅在写库失败后的重试等待阶段响应取消。凭据已被并发覆盖（`models.IsTokenCredentialsChanged`，即守卫不匹配）时重试无意义，立即丢弃本轮轮换结果。
- 重试仍失败时，轮换结果（轮换前后凭据快照、来源、有效期）记入 `synccron` 的内存待写表 `pendingTokenPersists`，本轮不再触碰该账号。
- 后续每轮 TokenCron 对存在待写记录的账号优先补写：数据库凭据仍等于轮换前旧值时补写新值并同步共享客户端缓存；等于待写新值时视为已写入（同步客户端后清理记录）；其他情况（如待写期间用户重新授权）丢弃待写记录。补写仍失败时保留待写记录。补写按轮换时刻锚定 `token_expiries_time`，补写延迟不得延长凭证有效期。
- 只要待写记录存在就不得对该账号发起刷新：旧的 refresh_token 已被服务端消费，再刷新只会判死清空。待写记录随账号删除一并清理；账号列表查询失败的本轮不清理任何待写记录。
- 待写表只存在于内存，进程重启即丢失；这是旋转式 refresh_token 无法完全消除的残余风险（与响应在网络传输中丢失同源），重试加补传把暴露窗口压缩到"数据库故障持续整个进程生命周期"。

`models.Account.TryUpdateTokenIfCurrent` 返回具体错误以区分守卫不匹配与写库失败；`UpdateToken` / `UpdateTokenIfCurrent` 的布尔语义与 `persistAccountTokenFields` 的守卫语义保持不变。

## OpenList 登录与 Token 回写

OpenList 登录使用请求开始时的地址、用户名、密码和 Token 快照。登录结果只有在共享客户端仍匹配这份快照时才更新其 Token；保存事件携带同一份预期配置，数据库通过条件更新确认账号来源、地址、用户名、密码和旧 Token 未变后才落库。配置已经更换或账号已经删除时，迟到的结果不能覆盖或重建账号。旧请求仍可使用原地址与自身登录结果完成，但不能改写新配置。

账号创建和编辑先使用独立的临时客户端验证候选凭据及用户信息，验证阶段不更新原账号或共享客户端。编辑保存时还需匹配原授权快照；验证失败、保存失败或原授权已被并发替换时保留现有配置。验证通过后将配置、用户信息与实际使用的 Token 一起保存，再通过 `openlist.NewClient` 更新共享客户端；普通业务通过 `openlist.GetCachedClient` 复用共享客户端，缓存命中时不以调用方快照覆盖现有凭据。最终写库与缓存安装保持同序，避免较早提交的配置最后覆盖缓存。网络请求及同步保存事件都在客户端状态锁之外执行，客户端锁只保护短暂的状态比较和赋值。同配置已有更新的 Token 时，迟到的 `401` 复用新 Token。

临时验证失败时，模型保留原始错误链，并携带候选用户名／密码／Token、用户信息请求开始和结束时的 Token 供调用方脱敏。这同时覆盖密码登录取得的新 Token 和验证请求内再次刷新的 Token；不能只用尚未更新的账号字段或最终 Token 清理日志，也不为取得诊断凭据提前写库。

每个逻辑业务请求最多执行一次认证恢复：远端明确返回业务码 `401` 且配置了用户名和密码时，刷新或复用已更新的 Token，并额外重发一次。这次认证重发不消耗普通 `MaxRetries` 预算；再次返回 `401` 时立即报告“访问凭证刷新后仍被拒绝”，不再登录。登录接口自身的 `401`、缺少登录凭据或刷新失败时直接返回凭据失效错误。网络错误、超时及其他错误仍遵循原来的普通重试预算；预算耗尽时返回实际失败原因，内部认证控制信号不得成为对外错误。

## 前端确认

账号和授权底层请求由 `frontend/src/api/accounts.ts` 集中封装并检查业务结果。页面和 composable 保留原有状态、轮询及取消责任；失败不得提前更新账号或执行授权成功回调。来源、CSRF、认证与传输失败使用 [公共请求错误约定](../engineering/frontend-development.md#api-响应与请求错误)，取消和已统一处理的认证失败不再重复提示，诊断不包含授权凭据。

所有 115 账号卡片都提供“授权/重新授权”和“更换授权”入口，未授权或授权失效的账号也可以直接选择新的有效授权来源。目标选择复用新建账号的应用选择器，因此已废弃 APP ID 不进入新建或更换目标列表；历史账号的普通授权入口仍保留，用于兼容旧来源。提交准备接口前，弹窗必须要求用户勾选确认，并明确说明：

- 原账号 ID、STRM 同步目录、刮削目录和任务历史会继续保留；
- 如果新授权属于其他 115 用户，旧路径或文件 ID 可能不再对应，后续同步和刮削可能失败。

取消、失败和超时只关闭或结束当前授权流程，不把临时目标来源写入账号展示，也不创建第二个账号。QR/OAuth 轮询在页面隐藏时暂停，恢复可见时继续；普通页面卸载、失败或超时会停止后续轮询并取消替换会话。直接跳转 OAuth 为了让正常回调继续，会在重定向期间保留暂存会话，回到页面后再按回调结果取消或消费；QR/OAuth 轮询更换流程在刷新或关闭后重新进入页面时也会按暂存会话回收。启动任一新的授权入口前，前端会先停止并取消已有流程，避免同一账号的旧结果覆盖新授权。

## 不变量

- `account_id` 是更换授权前后相同的本地关联主键。
- 更换目标的 `source_type` 必须与原账号一致；已废弃来源不能作为带 `authorization_id` 的更换目标。
- 后端必须校验 `confirmed=true`；前端复选框不能替代后端校验。
- 新 `user_id` 可以不同，但非空值必须唯一；重复用户 ID 会拒绝本次提交且保留旧授权，不会查询、合并或修改其他账号。
- `name` 和非空 `user_id` 由数据库部分唯一索引最终约束；新建和资料编辑保留模型层预检查以返回明确错误，授权替换直接依赖唯一索引；空值只用于未完成授权的临时账号。
- 同一 OAuth state 和同一授权会话只能成功消费一次。
- 同一账号同时只能有一个未完成的更换会话；新授权入口必须先取消旧 QR/OAuth 流程。
- 更换会话创建成功后，旧的普通二维码状态不能在新授权提交后再次写入账号。
- 更换会话创建成功后，旧的无会话 OAuth state 不能在新授权提交后再次写入账号；无会话旧授权提交必须通过同一账号会话锁。
- 直接跳转 OAuth 的待处理会话在页面返回时必须与回调中的会话 ID 匹配；无回调或失败回调不能留下活动会话。
- 授权结果必须在新令牌和用户信息都验证成功后原子写入；失败不能产生部分授权更新。
- OpenList 登录结果回写内存与数据库时均校验发起时的配置；保存回调不能用重新读取的最新配置替代原快照。
- OpenList 单次认证恢复独立于普通重试预算；同一逻辑请求第二次被拒绝后不得继续刷新，网络重试次数也不得因此增加。
- 网络错误、频控（40140117）和可重试失败（40140121）不得清空凭据、不得触发由 `v115open.SetTokenInvalidCallback` 注册的凭证失效回调，也不得发送重新授权通知。
- 只有 115 明确判定 refresh_token 无法继续使用（40140114/40140115/40140116/40140119/40140120）时才允许清空凭据并通知重新授权。
- 百度网盘仅 OAuth 错误 `invalid_grant` / `expired_token` 允许清空凭据并通知重新授权；中转不可达、响应格式异常和 `invalid_client` 等配置类错误保留凭据等待重试。
- 百度网盘刷新响应缺少有效凭据字段时禁止零值写入数据库；中转未返回新 refresh_token 时沿用旧值。
- 刷新成功后的落库失败不得直接丢弃轮换结果：必须先重试（凭据被并发覆盖除外），仍失败时保留内存待写记录等待下轮补写。
- 存在待写记录的账号不得发起刷新，必须先完成补写或确认凭据已被覆盖后丢弃记录；补写守卫必须使用轮换前的旧凭据。
- 账号列表查询失败时不得清理待写记录；补写的 `token_expiries_time` 必须锚定轮换时刻而不是补写时刻。
- access_token 过期不是清空凭据的条件；只要 refresh_token 仍在，刷新任务必须继续按 cron 节奏重试。
- 授权落库不得因为 SQLite 并发写入返回 `database is locked`；SQLite 连接池必须保持单连接。
- 不带 `authorization_id` 的既有授权请求保持原有行为。
- 历史废弃来源仅禁止新建和带会话的更换目标，不阻断已有账号的无会话普通授权/重新授权入口。

## 验证方式

- 授权随机串：`cd backend && go test -race ./internal/helpers ./internal/v115/openapi`，验证长度、字符集与并发生成；二维码回归让多个请求同时生成 PKCE 校验码，并与共享客户端凭据更新交错。OAuth 和 Webhook 调用方同时运行 `v115auth`、`controllers` 包测试。
- 115 客户端：`cd backend && go test -race ./internal/v115/openapi`，并运行相关 `models`、`controllers` 与 `synccron` 测试。覆盖真实请求队列与凭据更新并发、完整凭据快照、过时条件更新拒绝、临时客户端隔离、旧账号快照不回退凭据，以及清空与恢复后的请求行为。
- 百度客户端：`cd backend && go test -race ./internal/baidupan`，覆盖所有 Token 写入入口与请求并发、过时刷新结果拒绝、条件清空与恢复，以及长上传后续请求读取新 Token；真实上传队列回归见[上传和 STRM 处理](../architecture/upload-and-strm-processing.md#验证方式)。
- OpenList：`cd backend && go test -race ./internal/openlist`，并运行相关 `models` 与 `controllers` 测试。覆盖登录在途和保存回调在途时的配置更换、Token 相同但地址或密码改变、正常刷新落库、候选凭据验证或保存失败、并发编辑与临时客户端隔离，以及并发刷新去重与回调重入。回归位于 `backend/internal/openlist/auth_test.go`、`backend/internal/openlist/client_test.go`、`backend/internal/models/account_openlist_test.go` 和 `backend/internal/models/account_openlist_commit_test.go`。
- 后端：`cd backend && go test ./internal/requests ./internal/v115/auth ./internal/v115/openapi ./internal/baidupan ./internal/models ./internal/controllers ./internal/db`。
- 前端：`cd frontend && pnpm run test`、`pnpm run type-check`、`pnpm run build`、`pnpm run check:build`。
- 契约测试位置：`backend/internal/v115/auth/authorization_state_test.go`、`backend/internal/controllers/account_test.go`、`backend/internal/controllers/open115_auth_state_test.go`、`backend/internal/models/account_test.go`、`backend/internal/v115/openapi/client_test.go`、`backend/internal/v115/openapi/auth_test.go`、`backend/internal/baidupan/refresh_test.go`、`backend/internal/baidupan/errors_test.go`、`backend/internal/synccron/synccron_test.go`、`backend/internal/db/db_test.go`、`frontend/test/components/cloud-auth/V115AuthorizationChangeDialog.test.ts`、`frontend/test/composables/useV115DeviceAuthorization.test.ts`、`frontend/test/utils/v115AuthorizationSession.test.ts`。
- 前端授权生命周期回归：`frontend/test/components/AppCloudAccounts.errors.test.ts` 与 `frontend/test/composables/useV115DeviceAuthorization.test.ts` 覆盖 OAuth／二维码授权会话取消、隐藏页面暂停轮询和卸载清理约定。
- 真实 115 二维码、第三方 OAuth 和跨用户远端路径有效性需要人工使用可撤销测试账号验证；自动化测试不访问真实云盘，也不能证明新用户下旧远端 ID 仍然存在。
