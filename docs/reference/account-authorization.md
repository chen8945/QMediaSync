# 账号授权与更换

> 职责：定义云盘账号授权、更换授权的接口、来源边界、短时会话、凭证轮换刷新与原子落库契约。
>
> 权威范围：本文档维护 115 账号更换授权（跨前后端与持久化）、115/百度定时刷新及 OpenList 登录与 Token 回写契约；表字段与迁移见 [数据库 schema 与迁移](database-schema.md)，请求校验见 [请求校验约定](../engineering/request-validation.md)。
>
> 修改时机：修改授权入口、`authorization_id` 传递、来源兼容性、原子更新、刷新与失效判死策略或待写补传时同步更新本文档。
>
> 相关代码：`backend/internal/web/controllers/{account,open115,open115_auth_state}.go`、`backend/internal/web/requests/{accounts,connections}.go`、`backend/internal/cloud/{clients,v115/auth,v115/openapi,baidupan,openlist}/`、`backend/internal/cloudkit/types/auth.go`、`backend/internal/scheduler/cron/synccron.go`、`backend/internal/models/account.go`、`frontend/src/api/accounts.ts`、`frontend/src/views/accounts/AppCloudAccounts.vue`、`frontend/src/components/cloud-auth/`、`frontend/src/composables/useV115DeviceAuthorization.ts`。

自有授权管理接口使用 [API 响应包络](api-response.md)；网盘返回凭据异常由所属客户端分类，不代表 QMediaSync 会话失效。

## 账号关联语义

- `accounts.id` 为本地稳定关联主键；同步目录、刮削目录、任务历史与 `sync_files` 均绑定该 `id`，更换授权复用原账号且不迁移关联记录。
- 删除账号前必须在同一短事务中成功核实无关联 `sync_paths` 与 `directory_upload_rules`：存在关联同步目录返回 `409 / ACCOUNT_HAS_SYNC_PATHS`，存在关联独立目录监控规则返回 `409 / ACCOUNT_HAS_DIRECTORY_UPLOAD_RULES`，并保留账号与关联配置；查询或删除失败保留账号且不撤销有效 STRM 预加载作业。
- **同源限定**：更换授权仅允许在原 `source_type` 内进行（当前 UI 覆盖 `115`，可选有效 115 APP ID、内置中转或受支持第三方服务，禁切百度/OpenList/其他）；历史 `115`/`baidupan` 账号保留不带 `authorization_id` 的普通授权/重授权入口；OpenList 使用账密/令牌直连认证；其他不支持来源仅提示「不支持该网盘类型的授权」。
- **唯一性**：更换授权不要求新 `user_id` 等于旧值，但 `name` 与非空 `user_id`（`provider_user_id` 部分唯一索引 `idx_accounts_provider_user_id`）全局唯一；未完成临时账号允许空串，已有账号按 `account_id` 复用而不按 `user_id` 自动合并。

## 准备与取消更换授权

受保护接口 `POST /api/account/authorization/prepare`（返回 `data: { "authorization_id": "...", "expires_in": 600 }`，OAuth/临时会话 `expires_in` 为协议秒数，不含凭据）：

|字段|必填|说明|
|---|---|---|
|`account_id` / `source_type`|是|已存在原账号 ID 及目标来源（须与原账号一致，实际支持 `115`）|
|`auth_source_type` / `auth_provider`|115 必填|如 `built_in_appid` / `built_in_relay` / `third_party_service` / `custom_appid` 与对应 provider（见 `cloudkit/types/auth.go`）|
|`app_id` / `app_id_name` / `custom_app_name`|视来源|目标应用标识、显示名及自定义应用名|
|`confirmed`|是|后端强制校验须为 `true`（不可仅靠前端复选框）|

- 内存短时会话绑定账号 ID、目标来源、创建时间与 `600s` 过期时间；同账号同时仅允许一个未完成会话（重复准备直接拒绝），开始新流程前须先停止并取消旧流程。
- 准备成功后清理同账号不带 `authorization_id` 的旧二维码/OAuth 状态；成功提交后立即消费会话，过期/重启/用户取消均保留原账号不变。
- `POST /api/account/authorization/cancel` 按账号 ID 与会话 ID 清理对应临时状态（含已查用户信息阶段）；最终写库前先 claim 会话并在同一进程锁排队，先取消则不再写库。

## 授权流程传递

准备成功后前端原样传递 `authorization_id`，后端仅从服务端会话读取目标来源（不信任后续参数篡改）。115 PKCE `code_verifier`（`64` 字符）及 115/百度 OAuth `state` 随机段（`16` 字符）均用 CSPRNG 生成 ASCII 字母数字，支持并发生成。

- **QR 授权**（`POST /api/auth/115-qrcode-open` 传 `account_id` + 可选 `authorization_id`；`POST /api/auth/115-qrcode-status` 加传 `uid`）：状态绑定账号、UID 与会话 ID，有效期 **`300s`**；前端待扫码 `1s` 轮询、已扫码 `3s` 轮询（降低取令牌+写库并发）。关闭弹窗取消飞行请求与后端会话；更换流程用目标 APP ID 建临时客户端，不预覆缓存/DB。
- **OAuth 授权**（`GET /api/115/oauth-url`、`GET /api/115/oauth-status`、`POST /api/115/oauth-confirm`）：轮询态单请求互斥 claim（外部失败释放，原子写库成功后消费 state）；准备新更换会话会清除无会话旧 state，旧轮询写库前须二次确认 state 仍在且通过无会话锁确认无活动更换会话。直接跳转型 OAuth（Relay/CloudDrive）将待处理账号/会话 ID 暂存当前标签页 `sessionStorage`，仅回调 `authorization_id` 匹配时继续确认，否则取消清理。
- 不带 `authorization_id` 的请求沿用原有建号/重授权路径（废弃 APP ID 仅禁新建及带会话更换，不阻断老账号普通重授权）。

## 原子落库与共享客户端

- **115**：先用临时客户端查得用户信息，再由 `clients.ReplaceV115Authorization` 调用 `Account.PersistV115Authorization` 执行单条原子 `UPDATE` 更新 `app_id`/`custom_app_name`/`auth_source_type`/`auth_provider`/`access_token`/`refresh_token`/`token_expires_at`（UTC Unix 毫秒 `int64`，外部 OAuth `expires_in` 秒换算入库）/`provider_user_id`/`username`/`token_error`（对外 API JSON 仍兼容 `app_id_name`/`token_expiries_time`（同为 UTC Unix 毫秒）/`user_id`/`token_failed_reason`；不改 `id`/`name` 与任何目录/任务绑定，不先查重而由 `idx_accounts_provider_user_id` 最终裁决，SQLite 保持单写连接避免 `database is locked`）。成功后通过 `v115open.GetClient` 整体发布新凭据，并使该账号旧 STRM 预加载作业失效；普通业务用 `GetCachedClient` 复用且绝不以旧快照覆写。校验用户信息失败的诊断日志同时用旧凭据与目标新令牌脱敏（不预写库）。
- **百度网盘**：同样先以临时客户端查用户信息，再通过 `clients.ReplaceBaiDuPanAuthorization` 调用 `Account.PersistBaiDuPanAuthorization` 原子落库并执行 `baidupan.NewBaiDuPanClient` 发布新凭据；冲突或失败时旧凭据与用户信息完整保留。

## 访问凭证定时刷新与失效

`TokenCron` 每 **5 分钟**检查 115（`token_expires_at` 前 **30 分钟**窗口）与百度（前 **24 小时**窗口）账号。`access_token` 过期但 `refresh_token` 仍在时不清空凭据，按 cron 持续重试；刷新请求用账号快照建临时客户端，单次业务逻辑请求（含重试）在入队前读不可变凭据快照，网络 I/O 期间不持缓存锁；条件刷新/清空均原子比较旧凭据，禁止拆分读写。

### 115 刷新分流（唯一判死入口：`v115open.IsRefreshTokenDead`）

|类别|判定依据|行为|
|---|---|---|
|凭证失效|业务码 `40140116`（已解绑）、`40140119`（refresh_token 过期）、`40140114`/`40140115`/`40140120`（签名/格式/校验失败）|以 `ClearTokenIfCurrent` / `ClearTokenIfCredentialsMatch` 清空 DB 与共享客户端并写 `token_error`，触发 `v115open.SetTokenInvalidCallback`（由 `bootstrap.go` 接 `clients.HandleV115TokenInvalid`）与重授权通知|
|可重试失败|网络错误、频控 `40140117`、一般失败 `TOKEN_REFRESH_FAIL`（`40140121`）|保留 DB 与客户端凭据等待下轮 cron；其中网络错误与 `TOKEN_REFRESH_FAIL`（`40140121`）均做请求内最多 5 次×10 秒重试（频控 `40140117` 与失效码不做请求内重试）|

### 百度网盘刷新分流（唯一判死入口：`baidupan.IsRefreshTokenDead`）

- **授权中转与环境变量覆盖**：刷新经默认授权中转（默认 `https://api.mqfamily.top/baidupan/oauth-url?action=refresh`，加密 `refresh_token` 于 `state`，本机不存 App Secret）；**v75 已移除 DB 配置列 `auth_server`/`new_auth_server`/`baidupan_app_id`**，如需覆盖仅支持 `config/.env` > 进程环境变量 > 内置默认值 覆盖 `AUTH_SERVER`、`NEW_AUTH_SERVER`、`BAIDUPAN_APP_ID`。
- **客户端复用**：普通业务走 `baidupan.GetCachedClient`（命中使用原实例、绝不以旧快照覆写）；授权替换走 `baidupan.NewBaiDuPanClient`；每次 HTTP 请求读独立 Token 快照。
- **错误分流**：OAuth `invalid_grant` / `expired_token` 触发清空与重授权通知；网络错误（含中转不可达）、响应缺 `access_token`/`expires_in`（禁写零值；缺失新 `refresh_token` 时沿用旧值）与 `invalid_client`/`invalid_request` 保留凭据等待下轮（仅网络/格式异常请求内最多 5 次×10s、单次超时 60s）。业务接口 `errno`/`error_code` `-6`/`110`/`111`/`20016`/`20017`/`31045` 统一归为 `TokenInvalidError`（仅 `access_token` 失效，不清空 `refresh_token`）。

### 旋转令牌落库重试与待写补传

115 与百度 `refresh_token` 为单次有效旋转令牌，一旦刷新响应成功服务端即作废旧令牌：

- 尚未发出 HTTP 请求前（排队/退避/限流）收到取消立即退出；进入 HTTP 阶段遇停机取消则给 **3 秒**有界宽限收完响应后立即执行至少 1 次条件写库（防止已消费旧令牌的新凭据随内存丢失），仅在后续退避响应取消。
- 条件写库经 `persistTokenWithRetry` 最多重试 **5 次×10 秒**；若 `models.IsTokenCredentialsChanged`（守卫不匹配，已被并发替换）则立刻丢弃。
- 重试仍失败时将轮换前后快照与过期时间写入 `scheduler/cron` 内存表 `pendingTokenPersists`（本轮及后续未补写完前**禁止再次刷新**该账号）；后续每轮 `TokenCron` 优先补写——DB 仍等于旧值则以原轮换锚定的 `token_expires_at`（不延长有效期）补写并同步客户端；已等于新值则同步客户端后移除待写；并发重授权则丢弃。查询账号列表失败时不清理待写记录。进程重启会丢失内存待写表（与网络传输丢失响应同属残余风险）。

## OpenList 登录与 Token 回写

- 登录使用发起时的 `(baseURL, username, password, token)` 快照；仅当共享客户端与 DB（通过 `PersistOpenListUpdateIfCurrent` / `PersistOpenListTokenIfCurrent` 及 `clients.HandleOpenListTokenSaveSync`）仍匹配该快照时写回，配置变更或账号删除后的迟到结果不覆盖或复活账号（旧请求在自身连接完成）。
- 新建/编辑用独立临时客户端验证候选凭据（验证失败保留错误链，并将候选 `Username`、`Password`、`Token` 及用户信息请求前后的 Token 一并写入 `OpenListVerificationError.Secrets` 交由公共诊断脱敏，不提前写库、不以旧字段猜测）。提交后与 `openlist.NewClient` 同序安装共享缓存（锁外执行网络请求与同步保存事件，客户端锁仅保护短暂状态比较与赋值），普通业务走 `openlist.GetCachedClient`（不以调用方快照覆盖现有凭据）；同配置已有更新 Token 时，迟到的 `401` 直接复用新 Token。
- 单次逻辑业务请求最多触发 **1 次独立认证恢复**：远端明确返回业务码 `401` 且配置了用户名密码时刷新或复用已更新 Token 并重发，不消耗普通 `MaxRetries` 预算；再次 `401` 直报「访问凭证刷新后仍被拒绝」（登录接口自身 `401`、缺凭据或刷新失败直接返回凭证失效错误）；网络/超时等其他错误按原重试预算耗尽后返回真实原因，内部控制信号不外泄。

## 前端确认、核心不变量与验证

- **前端约束**（`frontend/src/api/accounts.ts`、`AppCloudAccounts.vue`、`cloud-auth/`、`useV115DeviceAuthorization.ts`）：统一由 [前端 HTTP 边界](../engineering/frontend-development.md#http-与实时状态生命周期) 处理来源、CSRF、认证与传输错误（取消与已统一处理认证不再重复提示）。发起更换前弹窗必须勾选确认：保留原账号 ID、STRM 同步目录、刮削目录与任务历史；并提示若新授权归属其他 115 用户则旧路径或文件 ID 可能失效。失败/取消/超时不修改账号展示且不新建第二个账号；QR/OAuth 轮询在页面隐藏暂停、可见恢复，卸载/失败/超时立即停止并通知后端取消；直接跳转 OAuth 借助当前标签页 `sessionStorage` 在返回回调时核对并消费/取消 `authorization_id`，刷新或关闭重进亦会回收暂存会话；启动新授权前必须先中止旧流程。
- **不变量摘要**：
  - `account_id` 在更换前后恒定；`source_type` 不可跨源切换；废弃来源仅禁新建及带 `authorization_id` 更换，不阻断已有账号无会话普通重授权；后端强制校验 `confirmed=true`。
  - `name` 与非空 `user_id` 由唯一索引最终约束（新建/编辑保留模型预检查，更换依赖 `idx_accounts_provider_user_id`）；同账号同时至多 1 个未完成更换会话，创建后旧无会话 QR/OAuth 状态不可再写入。
  - SQLite 连接池保持单连接以串行写事务；`models.Account.TryUpdateTokenIfCurrent` 区分守卫不匹配与写库错误，`UpdateToken`/`UpdateTokenIfCurrent` 与 `persistAccountTokenFields` 守卫语义保持一致。
  - `IsRefreshTokenDead` 之外的瞬时错误、限流（115 `40140117`）与百度 `access_token` 失效码严禁清空凭据或发重授权通知。
- **验证命令**（真实云盘扫码、第三方 OAuth 与跨账号路径有效性需可撤销测试号人工复核；命令边界见 [验证说明](../engineering/verification.md)）：

```bash
(cd backend && go test -race ./internal/helpers ./internal/cloud/v115/openapi ./internal/cloud/baidupan ./internal/cloud/openlist)
(cd backend && go test ./internal/web/requests ./internal/cloud/v115/auth ./internal/cloud/clients ./internal/models ./internal/web/controllers ./internal/scheduler/cron ./internal/db)
(cd frontend && pnpm run test && pnpm run type-check && pnpm run build && pnpm run check:build)
```

> 契约覆盖范围：上述后端包与前端 `frontend/test/`（`components/`、`composables/`、`utils/`）共同覆盖 115 更换授权短时会话、并发/取消互斥、原子落库、旋转令牌刷新判死与待写补传、OpenList 登录回写脱敏及前端确认与会话回收边界。
