# 配置、密钥与日志

> 职责：说明 QMediaSync 的运行配置、第三方密钥、日志和与配置相关的运行时限制。
>
> 权威范围：本文档维护配置文件、端口、密钥优先级、日志和运行参数；浏览器认证见 [认证会话](../architecture/authentication-sessions.md)，反向代理见 [反向代理](reverse-proxy.md)。
>
> 修改时机：修改配置字段、默认值、密钥来源、日志行为、Emby 302 运行选项或运行时监控指标时必须更新本文档和 `docs/examples/config.yaml`。
>
> 相关代码：`backend/internal/helpers/config.go`、`backend/internal/helpers/log_settings.go`、`backend/internal/helpers/logger.go`、`backend/internal/configruntime/`、`backend/internal/proxyhttp/tls_reload.go`、`backend/internal/db/cache.go`、`backend/internal/github/manager.go`、`backend/internal/ai/protocols.go`、`backend/internal/models/settings.go`、`backend/internal/models/media_server_config.go`、`backend/internal/models/configruntime_bridge.go`、`backend/internal/models/settings_runtime.go`、`backend/internal/models/syncpath.go`、`backend/internal/emby302/service.go`、`backend/internal/fnosproxy/service.go`、`backend/main.go`、`backend/internal/app/bootstrap.go`、`docs/examples/config.yaml`。

## 配置文件与默认端口

- 主配置为 `config/config.yaml`，兼容旧 `config.yml`。首次启动缺少主配置时会启动配置向导，当前可选择 SQLite 或 PostgreSQL，保存后以原子 `0600` 权限生成最小化引导 `config/config.yaml`。
- 引导配置文件仅持久化启动期必需项：`httpHost`、`httpsHost`、`db.*`（仅保存 `engine`、`sqliteFile`、`postgresConfig`）、`jwtSecret` 和日志文件路径（`log.app`、`log.v115`、`log.openList`、`log.tmdb`、`log.baiduPan`、`log.syncLogDir`）。已迁移至数据库的运行设置和历史废弃字段在写入时自动剥离。
- 原位于 YAML 中的运行与业务配置（日志等级与轮转策略、`cacheSize`、`trustedOrigins`）以及 `emby302.*` 和磁盘 `custom-js/`、`custom-css/` 已迁入数据库 `settings` 与 `media_server_configs`（`74 → 75` 升级事务内自动导入，提交后再尽力将 `config.yaml` 原子重写为 `0600` 最小引导格式；只读文件系统写回失败仅记录警告，运行时以数据库和 `configruntime` 快照为准）。旧版本 `strm.*`、`log.web`、`authServer`、`newAuthServer` 与 `baiDuPanAppId` 加载时一律忽略（STRM 全局默认值由程序内置常量提供；OAuth 中转地址与百度网盘应用 ID 默认使用程序内置常量，如需自定义可通过环境变量或 `config/.env` 覆盖），并在升级收敛或保存引导配置时剥离。
- Web 默认端口：HTTP `12333`、HTTPS `12332`；Emby 302 代理默认端口：HTTP `8095`、HTTPS `8094`。
- 完整引导字段示例见 [config.yaml](../examples/config.yaml)。示例仅说明引导结构，运行时以实际 `config/config.yaml` 与数据库配置为准。
- 默认数据库配置为 PostgreSQL。使用 PostgreSQL 时，应单独部署 PostgreSQL 15 及以上，并填写 `db.postgresConfig`；应用二进制和 Docker 镜像均不携带或启动 PostgreSQL 服务。
- 新配置不再写入 `db.postgresType`。加载旧 PostgreSQL 配置时仍识别 `external` 或缺省值，显式 `embedded` 或未知模式会被拒绝；保存引导配置时自动移除该字段。旧库和未完成迁移包的处理边界见 [数据库运维](database.md#旧内嵌数据库)。
- 数据库连接信息只从主配置读取，旧 `DB_HOST`、`DB_PORT`、`DB_USER`、`DB_PASSWORD`、`DB_NAME`、`DB_SSLMODE` 环境变量不再作为数据库配置入口。
- 数据库引擎、备份恢复和修复操作见 [数据库运维](database.md)；表、版本和迁移语义见 [数据库 schema 与迁移](../reference/database-schema.md)。

fnOS 原生包同样使用上述通用生成和保存逻辑，安装脚本不生成或覆盖业务 YAML，`log`、`jwtSecret` 和本机加密密钥不另设平台默认值。主配置、SQLite、日志和密钥使用应用共享目录下的 `config/`；已有共享配置优先，旧目录冲突保留并报告，见 [fnOS 部署](deployment.md#飞牛-fpk)。程序根目录的 `config/` 还含平台权限和资源声明，不能整体软链接到共享目录；`.env` 与 HTTPS 证书（`server.crt` / `server.key`）通过 `helpers.ResolveConfigFilePath(".env")` 与 `helpers.ResolveTLSCertPair()` 统一按 `ConfigDir` 优先、`RootDir/config` 回退的顺序查找，且证书与私钥绝不跨目录混配。

主配置和内嵌 Emby 302 配置统一使用 `go.yaml.in/yaml/v3`。主配置中解码到布尔字段的 `yes` / `no`、八进制数字、锚点合并和保存后回读保持兼容；非法合并键返回解析错误。

同一映射内的重复键会被拒绝，包括嵌套字段；不再采用旧主配置解析器的“后值覆盖”行为。遇到重复键时按错误行号修正配置，再启动程序；解析失败不会自动覆盖原文件，也不会退回读取旧 `config.yml`。正常配置无需预先改写，程序下次保存时使用 v3 默认的 4 空格缩进。

管理员恢复使用二进制参数 `--reset-admin-password` 或 `--delete-admin --yes`，可通过 `--config-dir` 指定已有配置目录；这些参数不能写入长期运行的服务配置，不新增 YAML 字段。恢复只读取配置，不补写默认 JWT 密钥或本机加密密钥。操作命令和 Compose 自动识别规则见 [管理员恢复](deployment.md#管理员恢复)。

## 网页设置与应用边界

全部业务、安全、日志、代理、Emby 302、AI 与高级运行配置均已持久化到数据库并实现 **100% 免重启热生效**。成功保存并完成本地应用后，后续请求或任务在当前进程立即使用新配置，并随数据库逻辑备份一并导出和恢复。已进入的同步、刮削、上传和 Emby HTTP 流／WebSocket 保留各自进入时的快照；HLS 后续分片属于新的请求。保存不会自动重写已生成的 STRM、文件名或图片地址。

### 数据库热生效配置汇总

| 配置域 | 数据库表与列 | 网页位置与接口 | 默认值／范围与热生效行为 |
| --- | --- | --- | --- |
| 日志设置 | `settings.{log_level, log_max_size_mb, log_max_backups, log_max_age_days}` | 系统设置 → 系统运维 → 日志设置（`GET/POST /api/setting/log`） | 默认 `info`／`10` MB／`15` 份／`7` 天；连库前使用默认并受只读启动环境变量 `QMS_BOOT_LOG_LEVEL` 临时覆盖，保存后经 `helpers.ApplyRuntimeLogSettings` 立即热发布 |
| 访问与代理 | `settings.{trusted_origins_json, trusted_proxies_json}` | 系统设置 → 账号与安全 → 访问与代理（`GET/POST /api/setting/access-security`） | `trusted_proxies` 默认回环 + RFC1918／ULA 私网段（显式 `[]` 禁用代理头信任）；请求期由 `httpapi.ClientIP`/`RequestScheme`/`IsHTTPS` 无锁读取 `configruntime` 预解析前缀 |
| 网络代理与更新镜像 | `settings.{outbound_proxy_url, github_mirror_url}` | 系统设置 → 系统运维 → 网络代理（`GET/POST /api/setting/network`、`POST /api/setting/network/test`） | 出站代理支持 `http`/`https`/`socks5`/`socks5h`；`github_mirror_url` 支持前缀或 `{url}` 模板，保存即清缓存并热更新 GitHub 4 级更新通道、百度／OpenList 与通知代理 |
| Emby 302 运行参数与自定义资源 | `media_server_configs.{proxy_options_json, custom_assets_json}`（`media_server_type='emby'`） | 系统设置 → 媒体库 → Emby → 高级设置（`GET/POST /api/setting/emby-config`） | `proxy_options`（9 项参数，含 `insecure_skip_verify`、`images_original`、`images_quality`、`download_strategy`、`proxy_error_strategy`、`resort_random_items`、`cache_enable`、`cache_expired`、`local_media_root`）与 `custom_assets`（`inline`/`url`、上限 64 条／单条 512 KiB／总计 2 MiB）全部经 `emby302.Service.Apply()` 热生效 |
| 传输并发与网盘策略 | `settings.{download_qps, upload_threads, v115_api_qps, openlist_qps, openlist_retry, openlist_retry_delay, baidupan_api_qps, file_list_page_size, upload_rapid_wait_*}` | 系统设置 → 并发与限流（`GET/POST /api/setting/transfer-providers`） | 含 `baidupan_api_qps`（默认 `3`，范围 `1`–`10`）、`upload_threads`（默认 `1`，范围 `1`–`10`）、`v115_api_qps`（`2`–`10`）等，保存立即更新对应队列与限流器 |
| STRM 默认规则与播放加速 | `settings.*`（STRM 字段 + `local_proxy_enabled`、`multi_playback_enabled`、`strm_preload_enabled`、`url_validity_check_*`） | STRM 同步 → STRM 设置（`GET/POST /api/setting/strm-defaults`、`GET/POST /api/setting/playback`） | 双卡片拆分「STRM 生成默认规则」与「STRM 播放与加速」（含 115 播放链接检查）；保存即更新 `configruntime`、播放快照与 Cron |
| 高级参数与内存缓存 | `settings.{cache_size_bytes, log_level}` | 系统设置 → 系统运维 → 高级参数（`GET/POST /api/setting/advanced`） | `cache_size_bytes` 默认 `20 MiB`、范围 `8–512 MiB`，保存即触发 `db.Cache.Resize()` 温迁移未过期条目热生效；支持热更新运行期 `log_level` |
| 刮削与 AI 多协议 | `scrape_settings.*`（含 `ai_protocol`、`ai_enable_proxy`、`ai_timeout_seconds`） | 刮削整理 → 刮削设置（`/api/scrape/tmdb`、`/api/scrape/ai-settings`） | 支持 4 种通用 AI 协议（`openai_chat`、`openai_responses`、`anthropic_messages`、`gemini`）与出站代理开关，单次任务／测试按快照热生效 |

### 已有 HTTPS 监听的 TLS 证书热重载

主站 HTTPS（`12332`）、Emby 302 HTTPS（`8094`）和飞牛影视反代 HTTPS（`9006`）三端统一接入 `internal/proxyhttp/tls_reload.go` 的共享 `CertReloader`：

- 证书路径统一由 `helpers.ResolveTLSCertPair()` 按 `helpers.ConfigDir` 优先、`helpers.RootDir/config` 回退的顺序查找成对的 `server.crt` 与 `server.key`（绝不跨目录混配），彻底消除飞牛环境下三端路径不一致问题。
- 三端均通过 `tls.Config.GetCertificate` 动态提供证书且保持 `tls.Config.Certificates == nil`（主站调用 `ListenAndServeTLS("", "")`），确保无 SNI（如纯 IP 访问）客户端同样走热重载路径。
- `CertReloader` 默认按 5 秒最小节流间隔检查证书与私钥文件的 `mtime` 与大小；检测到 `acme.sh`/`certbot` 或挂载卷续期变更后原子加载并切换新证书。若续期瞬间遇到半写入或损坏 PEM，保留上一份有效证书继续服务并记录 `WARN` 日志，无需重启。

### 必须重启的最小边界

除上述全量热生效设置和已有 HTTPS 端口证书续期外，仅以下 5 类场景需要重启进程：

1. **最小引导 `config/config.yaml` 变更**：修改宿主机监听地址（`httpHost`、`httpsHost`）、数据库连接信息与连接池（`db.*`）、`jwtSecret` 或引导日志文件路径。
2. **本机密钥 `config/encryption.key` 变更**：启动期绑定数据库内 TOTP 密文，运行期不支持热替换。
3. **首次从无到有启用 HTTPS 监听**：进程启动时若未找到成对 `server.crt`/`server.key`，不会开启 `12332`/`8094`/`9006` HTTPS 监听端口；首次放入证书需重启开启监听（此后证书续期均免重启热重载）。
4. **进程环境与启动参数变更**：修改 `.env`、环境变量（如 `QMS_BOOT_LOG_LEVEL`）或 CLI 参数。
5. **破坏性数据库运维切换**：执行数据库备份恢复（进入维护并置 `restart_required: true`）或 `POST /api/database/delete-all-table` 全库清空（进入独占维护、清空内存状态与会话 Cookie 并返回 `restart_required: true`）。

### 保存与发布的不变量

数据库提交前沿请求上下文处理取消，提交失败时保留旧有效配置；提交成功后，即使浏览器取消也完成对应发布与本地应用。本地应用失败保留已保存值并返回成功包络的顶层警告，可重新保存相同设置重试；字段结构见 [公共响应契约](../reference/api-response.md)。配置回读失败与保存、应用结果分别处理。恢复维护等待已接受的设置命令及应用完成后再替换数据库，具体顺序见[恢复边界](database.md#恢复与风险边界)。

## 内存缓存容量

- 直链、播放与版本查询使用的进程内内存缓存容量持久化在数据库 `settings.cache_size_bytes`，默认 `20 MiB`（`20971520` 字节），合法范围为 `8 MiB`（`8388608` 字节）到 `512 MiB`（`536870912` 字节）；`<= 0` 时回落到 `20 MiB`，越界正数在初始化与快照生成时自动裁剪并记录警告。
- 从 v74 升级时，旧 `config.yaml` 中的 `cacheSize` 会原子回填至 `settings.cache_size_bytes`，随后从引导配置文件中剥离。
- 启动时在数据库连接、`Migrate()` 与 `models.LoadSettings()` 完成后，才调用 `db.InitCacheWithSize(configruntime.Current().Advanced.CacheSizeBytes)` 初始化缓存（而不是仅在读 YAML 后按 `helpers.GlobalConfig.CacheSize` 初始化）。
- 网页维护入口为 **系统设置 → 系统运维 → 高级参数**（`GET/POST /api/setting/advanced`，仅浏览器会话可访问，支持 `cache_size_bytes` 或 `cache_size_mb`）。底层 `db.Cache` 通过 `atomic.Pointer[cacheState]` 封装实例，保存时经 `models.UpdateAdvancedSettings()` 校验 `[8 MiB, 512 MiB]` 范围、持久化并更新 `configruntime` 快照，随后调用 `db.Cache.Resize(sizeBytes)` 在互斥保护下按旧缓存迭代器逐条温迁移未过期条目及其原始 16 字节 MD5 键（不重复哈希、保留剩余 TTL）并原子切换，100% 免重启热生效。

### 验证方式

设置保存、后续行为、并发发布及恢复许可运行[网页设置应用验证](../engineering/verification.md#网页设置应用验证)。

## 飞牛影视反代

「系统设置 → 媒体库 → 飞牛影视」只配置启用开关、独立飞牛上游和 STRM 根映射，保存在数据库，不向 YAML 或环境变量增加同名字段。默认关闭，保存后立即应用飞牛模块，无需重启主站；配置变化会中断本模块当前播放和 WebSocket，健康同配置重复保存不中断。不使用时无需调整原有 Emby302、同步、刮削或取链配置。

HTTP `9005`、HTTPS `9006` 固定，主机部分继承主站对应监听地址。主站与飞牛反代、Emby 302 统一通过 `helpers.ResolveTLSCertPair()` 按 `ConfigDir` 优先、`RootDir/config` 回退查找成对的 `server.crt` 与 `server.key`（不跨目录混配），缺任一文件仅 HTTP，HTTPS 错误不停止 HTTP。已开启 HTTPS `9006` 监听后，磁盘证书续期经共享 `proxyhttp.CertReloader` 自动热重载，无需重启；仅首次从无到有新增证书开启 HTTPS 监听时需要重启，不新增自动证书管理或跳过上游证书验证选项。具体设置、应用失败重试和部署统一见 [飞牛影视反代运维](fnos-proxy.md)，接口与缓存规则见 [飞牛影视反代 API](../reference/fnos-proxy-api.md)。

## STRM 列表与继承

视频最小体积、全局定时同步表达式及默认扩展名由网页「STRM 同步 → STRM 设置」保存到数据库 `settings`；同步目录可另设自定义规则。旧版主配置中的 `strm.*`（包含 `strm.minVideoSize`、`strm.cron`、`strm.videoExt`、`strm.metaExt`）加载时会被一律忽略并由程序内置默认值填充（并在保存引导文件时剥离），不能通过修改 `config.yaml` 调整网页或程序默认值。扩展名列表的回退规则如下：

全局 STRM 设置和同步目录自定义设置管理视频扩展名、元数据扩展名、排除名称和正则排除名称四个列表。目录中每个列表独立决定是否继承：非空列表覆盖相应全局列表，空列表继承相应全局列表。

目录表单的“导入全局设置”保留当前条目，按全局列表顺序追加尚未包含的条目。扩展名和普通排除名称按不区分大小写去重；正则只对完全相同的原文去重，不裁剪空白、改变大小写或拆分表达式。导入是一次性合并，保存非空列表后不再随全局变化；清空并保存可恢复继承。

全局和目录表单均为每个列表提供“清空”，确认后只修改当前表单中的相应列表及其输入草稿，点击页面保存才会持久化。

| 清空位置 | 保存后的效果 |
| --- | --- |
| 目录自定义的任一列表 | 恢复继承相应全局列表 |
| 全局视频或元数据扩展名 | 使用程序内置默认值（`helpers.DefaultStrmVideoExts` / `helpers.DefaultStrmMetaExts`） |
| 全局排除名称或正则排除名称 | 不启用对应类型的排除规则 |

全局扩展名清空后仍识别默认扩展名，不表示关闭视频或元数据识别。重新打开全局设置时显示生效的默认列表；数据库中的空列表仍保留，保存失败不会替换内存中的旧设置。

## STRM 名称排除

STRM 名称排除保存于数据库，由全局 STRM 设置和同步目录自定义设置管理，不增加 `config.yaml` 或环境变量字段。

| 设置 | 匹配方式 | 大小写 |
| --- | --- | --- |
| 排除名称 | 完整匹配名称，保留原有行为 | 不区分大小写 |
| 正则排除名称 | Go `regexp` 语法，默认部分匹配；使用 `^…$` 限定完整名称 | 默认区分，使用 `(?i)` 忽略 |

完整同步、网盘文件管理手动生成、上传后处理和 Webhook 以文件名（包含扩展名）及路径中的各级目录名为匹配对象；两类规则任意一项命中即排除，目录命中时排除其下内容。正则不跨路径分隔符匹配，表达式和待匹配名称都保留原始大小写。输入采用原始表达式，例如 `(?i)^extras$`，不使用 JavaScript 的 `/abc/i` 包装格式。

完整 STRM 同步中，排除规则优先于缺失元数据的处理选项及附属目录上传白名单，命中后正常跳过。已有本地文件及同步记录的保护、目录查询和已排队任务的边界见 [同步调度](../architecture/sync-orchestration.md#范围和对象)。

两类排除规则都为空时，不按名称排除文件或目录，但 115 多端播放保留目录仍会跳过。普通名称列表为空时，只检查正则；正则始终匹配原始名称。115 同步、单文件生成和本地保护复用已取得的目录组件：排除 `extras` 不会误排除单个名为 `Extras/Movies` 的目录，实际 `Extras` 目录及其后代仍按规则排除；不为名称匹配补查目录。

两类列表的继承和编辑规则见 [STRM 列表与继承](#strm-列表与继承)。网盘文件管理的手动生成直接使用全局配置，单文件生成同样检查文件名和父目录。每次创建同步器时编译正则。完整同步保留本轮配置；上传和 Webhook 后处理的修改从下一小批生效，见 [后处理配置何时生效](../architecture/upload-and-strm-processing.md#后处理配置何时生效)。

规则通过现有保存接口由后端最终校验，正则原文落库。字段及升级行为见 [数据库 schema 与迁移](../reference/database-schema.md)，目录保存契约见 [同步目录聚合 API](../reference/sync-path-api.md)。

前端每次按 Enter 或点击“添加”加入一条完整正则，不按逗号或分号拆分，也不裁剪首尾空格。“常用正则示例”可展开查看：

| 表达式 | 用途 |
| --- | --- |
| `sample` | 排除名称中包含小写 sample 的文件或目录 |
| `(?i)(sample\|trailer)` | 排除名称中包含 sample 或 trailer 的内容，忽略大小写 |
| `(?i)^extras$` | 完整匹配 extras 名称，忽略大小写 |
| `(?i)^sample\.[^.]+$` | 匹配 sample 加扩展名，忽略大小写 |
| `^\.` | 匹配以点开头的名称 |

浏览器会预检格式并提示明确不兼容的语法；遇到无法可靠预检的 Go 语法时允许添加，保存时再由服务器判断。前后端校验的具体边界见 [请求校验约定](../engineering/request-validation.md#strm-正则预检)。

## 上传队列并发与网盘速率

「系统设置 → 并发与限流」（`GET/POST /api/setting/transfer-providers`，兼容旧别名 `/api/setting/threads`）统一管理下载／上传并发与各网盘接口请求策略：

- **同时上传任务数**：保存为数据库 `settings.upload_threads`，默认 `1`，允许 `1` 到 `10` 的整数。它控制同时处理的上传任务数；文件准备、秒传等待、传输和完成处理都占用一个名额，不是每秒请求数，也不单独增加上传缓冲区配置。
- **百度网盘接口 QPS**：保存为数据库 `settings.baidupan_api_qps`（API 字段 `baidupan_api_qps`），默认 `3`，允许 `1` 到 `10` 的整数；保存后立即调用 `baidupan.SetAPIRateLimit` 热生效。
- **115 接口 QPS 与分页**：`file_detail_threads`（库列 `v115_api_qps`，`2`–`10`）与 `file_list_page_size`（`100`–`1150`）；历史 `POST /api/115/queue/rate-limit` 已下线，速率配置统一收口在本接口。
- **OpenList 并发与重试**：`openlist_qps`（`2`–`10`，同时执行的请求数）、`openlist_retry`（`1`–`10`）、`openlist_retry_delay`（`30`–`3600` 秒）。

保存后按[网页设置的应用边界](#网页设置与应用边界)更新后续派发，无需等待整批队列结束：

- 增加数量时，后续任务可以使用新增名额。
- 减少数量时，在途任务继续完成；实际并发降到新限制以下后才补入新任务，因此短时间内可能仍高于新值。
- 队列已暂停时，保存不会恢复队列；手动恢复后使用新数量。

多个上传任务继续复用现有网盘客户端和限速机制；115 请求共用全局请求队列，上传并发数不会倍增其 QPS。下载并发和请求速率仍由 `settings.download_qps`（API 字段 `download_threads`）同时控制；保存线程组任一字段不会重建队列或解除暂停。领取、收尾和暂停边界见 [上传队列执行](../architecture/upload-and-strm-processing.md#上传队列执行)。

## 115 运行参数

- 首页「115 接口监控」的请求数、QPS、QPM、QPH、平均响应时间和限流次数来自 `request_stats` 表，重启后仍按时间窗口聚合展示。
- 115 请求完成后只把统计记录放入有界内存队列，由固定 worker 每最多 32 条或每 500 毫秒批量写入 `request_stats`；队列容量为 2048，写入压力过高时会丢弃非关键统计并在关闭时记录丢弃数量，不阻塞 API、同步、上传或 Emby worker。统计展示因此属于尽力而为，数据库关闭前会尽量刷完已接收记录。
- 「系统设置 → 并发与限流」保存 `file_detail_threads` 后会立即更新进程内 115 请求队列；换算后的 QPS、QPM、QPH 对后续请求生效，不需要重启服务。正在处理或已经入队的请求不保证继续使用旧配置。
- 当前是否限流、等待时间和剩余时间来自进程内 115 请求队列管理器。限流暂停时长为 1 分钟，重启后恢复为未限流。
- 秒传等待策略保存于 `settings`，由 `upload_rapid_wait_interval_seconds`、`upload_rapid_wait_timeout_seconds`、`upload_rapid_wait_min_size`、`upload_rapid_wait_force_size` 和 `upload_rapid_wait_skip_upload` 控制。间隔只控制重试频率，超时字段才是最大等待上限。
- 115 直链缓存有效性检查已归位到「STRM 同步 → STRM 设置」的「STRM 播放与加速」卡片（`GET/POST /api/setting/playback`，兼容旧接口），保存于 `settings`，默认开启，默认总超时为 3 秒、范围为 1 到 9 秒。它只影响缓存 URL 的 HEAD 检查；百度网盘和 OpenList 不使用这套机制。
- 上传协议、目录监控、断点续传、远端已存在和 STRM 后处理的状态边界见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。

## STRM 预加载

在「STRM 同步 → STRM 设置」的「STRM 播放与加速」卡片开启“启用 STRM 预加载”并保存，可提前准备播放链接，减少点击播放和接着看下一集时的等待。开关默认关闭，位于“启用 115 多端播放”上方；「系统设置 → 媒体库 → 飞牛影视」提供到同一设置的跳转，不另存一份开关。

该设置是全局数据库字段 `settings.strm_preload_enabled`，只接受 `0`／`1`，不增加 YAML、环境变量或同步目录覆盖。规范接口为 `GET/POST /api/setting/playback`（旧别名 `GET/POST /api/setting/strm-config` 继续兼容）；旧客户端省略或传 `null` 时保留原值，显式 `0` 关闭。保存成功立即生效，无需重新生成 STRM 或重启；关闭会取消待处理和在途预加载，已经有效的缓存仍可用于正常播放。

必须通过 QMediaSync 的 Emby 302 或飞牛反代入口访问。电影、单集详情只准备当前项；剧集／季页只选择一集，可靠进度临近结束时可准备下一集或明确的下一分段。普通电影不找下一部。快切详情会合并请求；首次访问也会尝试准备，缺少可靠来源或权限时跳过。更换播放器可能无法复用已准备的链接，实际播放继续按原流程取链。开启后会增加少量网盘请求，不承诺固定提速或所有客户端有效。精确触发、节流、重试与支持边界统一见 [预加载契约](../architecture/upload-and-strm-processing.md#strm-播放链接预加载)。

支持 QMediaSync 自有 115／百度取链接口，以及其他程序生成的 HTTP(S) STRM；OpenList 等第三方服务按通用跳转解析处理，无需逐个适配或补填 QMediaSync 专用参数。Docker 内网地址也可使用，前提是 QMediaSync 能访问该服务。第三方预加载会以小范围 GET 跟随到最终视频服务，提前准备的结果与正式播放共用，并按完整 UA 隔离；不会下载完整视频。当前用户已授权的明确播放源即可参与，不要求提前探测媒体信息或先播放一次。仅有本地路径且无法通过现有安全流程确认链接时仍跳过。

## 115 多端播放

「STRM 同步 → STRM 设置」的“启用 115 多端播放”保存为全局数据库字段 `settings.multi_playback_enabled`，默认关闭，不增加 YAML、环境变量或同步目录覆盖配置。开关位于“启用本地代理播放”上方。

开启本地代理后，多端播放开关置灰并保留、提交原值；关闭本地代理后恢复编辑。后端根据实际请求模式智能跳过：`local_proxy=1 && force=0` 是代理请求，不复制；内置 Emby 302 使用的 `force=1` 仍为直链，按已保存的多端播放开关判定。因此置灰不表示强制直链请求也被关闭。

不同 UA 的直链请求需要时会在对应 115 账号的 `/多端播放/qms-<随机操作标识>` 子目录复制文件，以副本获取独立链接；根目录固定，不提供位置设置。相同 UA、相同模式继续复用缓存。关闭功能后，已生成的链接按原期限继续使用，已安排的播放后延迟清理继续执行；后续每小时播放维护停止，暂停根目录定位、目录枚举、回收站扫描和失败清理重试。历史残留在重新开启后的下一次整点维护中处理，已开始的维护不因中途关闭开关而取消。

需要副本隔离时，失败会保留已播放端的链接并结束本次取链，不回退原文件。每份副本最多取链两次；明确确认副本不存在时，可重建一次，仍受原 10 秒总预算限制。副本隔离不保证增加网盘允许的下载连接数，具体失败与清理边界见下述架构契约。

槽位依据 URL 缓存期限和在途请求推断，不检测真实设备或播放会话。操作结束后延迟清理整个子目录，异常残留由功能开启时的每小时维护回收；归属已核验的回收站操作目录也会在维护时永久删除，不按缓存到期判断播放结束。程序不在启动时清空根目录，也不清空整个账号回收站。该目录子树从 115 同步、手动 STRM 生成及刮削中排除。完整分配、清理条件和失败边界见 [115 多端播放链路](../architecture/upload-and-strm-processing.md#115-多端播放链路)。

## 媒体服务器连接

“系统设置 → 媒体库”在 `/settings/media-library` 提供 Emby、Jellyfin、飞牛影视三个标签。旧 `/settings/emby`、`/settings/jellyfin` 和 `/settings/fnos-proxy` 分别转到对应标签并保留查询参数。Emby 与 Jellyfin 各连接一台服务器，统一保存到 `media_server_configs`（按 `media_server_type=emby|jellyfin` 唯一隔离），可以同时启用；原有 `/api/setting/emby-config` 与 `/api/setting/jellyfin-config` 读取与保存接口继续按兼容字段映射工作；飞牛反代配置保持独立表 `fnos_proxy_configs`。

两端总开关 `enabled` 新配置默认关闭；关闭保留连接、功能与表单草稿，阻止本端后续同步、刷新、Webhook 业务和提取，另一端继续工作。执行按钮使用本端已保存的设置；总开关关闭时仍可查询媒体库来准备配置。升级已有 Emby 配置时总开关与媒体通知开启，其余原连接和功能设置保留，Jellyfin 不继承。原来在 Emby 地址填入 Jellyfin 的用户需手动改到 Jellyfin 标签，不能继续用它作为 Emby 代理上游。

| 设置 | API／数据库字段 | 行为 |
| --- | --- | --- |
| 地址／密钥 | Emby：`emby_url`／`emby_api_key`；Jellyfin：`jellyfin_url`／`jellyfin_api_key` | 必须可从 QMediaSync 访问，可包含反向代理子路径；密钥在对应媒体服务器创建 |
| 启用本端 | `enabled` | 控制本端全部媒体业务准入，不清空配置 |
| 发送媒体通知 | `enable_media_notification` | 只控制本端向已有通知渠道发送媒体事件 |
| 入库后提取媒体信息 | `enable_extract_media_info` | 只控制新增媒体自动入队；手动提取及已入队任务仍可按总开关与权限执行 |
| 同步后刷新媒体库 | `enable_refresh_library` | 成功的 STRM／元数据变化提交本端刷新，先同步条目建立关联 |
| 启用媒体同步 | `sync_enabled` | 控制本端定时与手动条目同步；手动全量还需总开关启用并通过单独按钮启动 |
| 媒体库范围／周期 | `sync_all_libraries`、`selected_libraries`、`sync_cron`、`enable_daily_first_full_sync` | 分别保存；选库限制本地索引扫描，不限制手动提取的全媒体库扫描 |
| Webhook 认证 | `enable_auth` | 默认启用，使用 QMediaSync API Key；它与媒体服务器 API Key 不同 |

两端保存使用各自配置接口，只做本地校验，允许服务器暂不可用时离线保存。省略字段、显式零值与读取／保存响应契约见 [请求约定](../engineering/request-validation.md#媒体服务器配置与提取)。提交后的应用警告和配置回读失败分别提示，同设置再次保存可重试应用；Emby 代理的请求和连接边界见[独立配置与入口](../architecture/emby-library-sync.md#独立配置与入口)，Jellyfin 不提供代理设置。

关闭 Emby 总开关并成功保存后，本端预加载不再接纳候选，并撤销待执行和在途作业。重新开启只允许新的请求准备播放链接，关闭前的迟到响应不能恢复旧作业；飞牛预加载不受影响。Emby 代理启用仍要求本端启用并填写地址与 API Key。

Jellyfin 支持本地索引、静态多版本／分段、刷新、官方插件通知、主动提取和具有真实历史证据的联动删除。页面和播放使用 Jellyfin 自身地址，不提供 302、视频／字幕或页面代理。两端路径不同仍按下节映射规则；插件配置见 [Jellyfin 设置](../../wiki/Jellyfin-设置.md)，接口、产品识别与删除边界见 [媒体库同步](../architecture/emby-library-sync.md)。

## Emby 外部 STRM 路径映射

QMediaSync 在本端 Emby 或 Jellyfin 条目同步时自动确认 STRM 的路径对应。下列历史 `emby_root` 字段名也用于 Jellyfin，含义是该端媒体服务器的根。QMediaSync 生成和外部程序生成的 STRM 使用同一套路径规则：先确认文件来源，再按完整路径组件核对相对位置，允许两端的挂载前缀不同。单个条目即可保存自身的对应关系，无需先收集多个样本。

已有可靠文件关联时，使用记录中的本地路径和同步根计算对应；无文件关联时，只在同来源、同账号的已知 STRM 同步根下尝试有限的候选相对路径，读取候选 STRM 并核对播放来源。不会递归扫描磁盘、访问播放 URL 或调用网盘接口。没有可访问的候选文件、来源不符或存在无法排除的冲突时，保留未确认状态，不能把网盘视频路径当作 STRM 挂载位置。

“系统设置 → 媒体库 → Emby／Jellyfin”暂不显示手工 STRM 映射。已有手工配置继续生效并优先于自动推导；普通设置保存保留这些配置。自动结果保存在条目快照中，不写入手工配置数组。

两端配置使用各自 `GET/POST /api/setting/{emby|jellyfin}-config`，API 字段为 `path_mappings` 数组，分别保存为 `media_server_configs` 中对应媒体类型记录的 `path_mappings_json`。每项包含：

| 字段 | 用途 |
| --- | --- |
| `emby_root` | 本端媒体服务器实际看到的 STRM 根目录，支持 POSIX、Windows 盘符和 UNC 绝对路径 |
| `local_root` | 同一批 STRM 在 QMediaSync 所在机器／容器中的可访问根，必须符合本机绝对路径规则 |
| `sync_path_id` | 可选；显式声明本端媒体根与所选网盘同步根保持相对媒体目录结构，省略或 `0` 只做本地访问映射 |

保存接口省略或传 `null` 保留原映射，传 `[]` 清空。根路径不能包含 `.`、`..` 或控制字符，Emby 根不能重复或互相覆盖；不能用普通字符串前缀匹配跨目录。选择同步目录时校验目录存在、来源受支持、对应账号存在、账号来源与同步目录来源一致且主体可确认；账号与远端根从现有同步目录取得，不另行配置。

例如已知本地同步根为 `/strm/电影`，文件记录为 `/strm/电影/示例电影/示例电影.strm`，Emby 使用 `/media/电影/示例电影/示例电影.strm`，程序可由共同相对路径 `示例电影/示例电影.strm` 得出 `/media/电影 → /strm/电影`。外部 STRM 在已知根中被唯一定位并核对来源后，同样可以自动确认。通过兼容接口提供手工映射时，填写两端目录前缀；`sync_path_id` 只在相对媒体目录结构确实与所选同步根一致时提供。

自动定位使用的本地根与网盘目录归属分别记录。找到实际 STRM 只解决文件访问位置，不能据此给未绑定来源增加整目录删除能力；播放 URL 替换规则也不能替代文件系统路径对应。

调整挂载、同步目录或手工映射后，应重新执行本端条目同步，保存新的对应关系。旧通知继续核对原快照中的路径、根和账号，不会按后来发现的路径补删。原 STRM 仍在或挂载根不可访问时保留网盘目标。行为与删除边界见 [Emby 外部来源](../architecture/emby-library-sync.md#外部-strm-来源和路径映射)。

## Emby 302 下载与本地媒体

Emby 302 的运行参数已全部迁入数据库 `media_server_configs.proxy_options_json`（`media_server_type='emby'`），通过网页「系统设置 → 媒体库 → Emby → 高级设置」或 `GET/POST /api/setting/emby-config` 的 `proxy_options` 字段管理，保存后经 `emby302.Service.Apply()` 立即热生效，无需重启或重新构建。编译嵌入的 `backend/assets/emby302.yaml` 仅作为默认基线模板。

| `proxy_options.download_strategy` | 行为 |
| --- | --- |
| `direct`（默认） | 检查当前请求的 Emby 下载权限后，远程 STRM 返回直链跳转，本地或代理资源回源下载 |
| `origin` | 原下载请求交给 Emby 处理 |
| `403` | 禁用普通下载和同步下载接口，返回 HTTP 403 |

`proxy_options.proxy_error_strategy` 默认为 `origin`（可选 `origin` / `reject`）；`proxy_options.resort_random_items` 默认 `true`。权限、同步下载及缓存边界见[Emby 代理下载权限](../architecture/authentication-sessions.md#emby-代理下载权限)。

`proxy_options.local_media_root` 默认为 `/`。代理直接识别 Linux 绝对路径、Windows 盘符、网络共享及 SMB；该字段仅补充本地路径前缀识别，不是容器挂载或 STRM 路径映射。播放与 STRM 解析规则见[115 STRM 直链解析](../architecture/upload-and-strm-processing.md#115-strm-直链解析)。

## Emby 302 缓存

Emby 302 响应缓存开关（`proxy_options.cache_enable`，默认 `false`）与默认过期时间（`proxy_options.cache_expired`，默认 `1d`，支持正整数加 `s`/`m`/`h`/`d`、最长 `365d`）同样保存在 `media_server_configs.proxy_options_json` 中，保存后立即调用 `cache.Store.SetDefaultExpiry` 并重建路由热生效。

开启缓存后，通用响应使用 `cache_expired`，直链响应最多缓存 10 分钟。115 直链还受签名提前 5 分钟的安全期限约束，期限无法确认或取链失败时不缓存；命中不会延长期限。UA 隔离、失败回退和到期边界见 [115 STRM 直链解析](../architecture/upload-and-strm-processing.md#115-strm-直链解析)。

随机列表 `/Users/{id}/Items/with_limit?SortBy=Random` 的响应缓存 3 小时，并供后续随机重排复用。首次回源保持流式转发；读取上游响应体或向客户端写入失败时，部分内容不会进入响应缓存或 `UserItems` 缓存空间，也不会在已开始的响应后再次回源拼接内容。后续请求可重新回源，成功传输的完整响应仍按原有策略缓存。

## Emby 302 回源连接

通用 HTTP 回源转发（`ProxyRequest` / `ProxyPass`）随客户端取消中止请求，包括后续重定向和响应体读取，减少关闭播放或离开页面后的无效传输。独立 API 查询、后台加载和直链解析仍保留各自原有的请求生命周期。

Emby 302 自带的 OpenList JSON API 单次请求总上限为 30 秒，覆盖重定向和响应体读取；调用方取消或设置更短的截止时间时提前结束。该上限是固定内部策略，只约束单次 API 请求，串行查找多个根目录可能累计等待更久；视频流和下载不受此上限限制。QMediaSync 主业务的 OpenList 客户端独立管理超时。

Emby 通用回源仅在请求错误与客户端上下文均为主动取消时记录 `DEBUG`“客户端已取消 Emby 请求：接口=…”；仅保留请求路径，不输出查询参数或“代理请求失败”的错误包装。超时、网络错误和其他响应读写失败仍记录 `ERROR`“代理异常”。错误包装保留原始错误链，避免把正常取消误记为故障。

通用回源转发取消、读取上游响应体失败或向客户端写入失败时，不缓存已收到的部分响应；字幕的 30 天缓存同样遵守此条件。后续相同请求会重新回源，完整响应仍按原有策略缓存。

Emby 客户端访问内置 `socket` / `embywebsocket` 入口时，WebSocket 直接连接配置的 Emby 地址，不使用 `HTTP_PROXY` / `HTTPS_PROXY` 等系统代理环境变量。此行为无需开关，避免内网 Emby 的长连接被系统代理接管。

## Emby 302 出站 HTTPS

出站证书信任默认使用系统根证书。Windows 上若进程环境中的 `SSL_CERT_FILE` 或 `SSL_CERT_DIR` 非空，Go 1.27 会改用指定的磁盘证书来源，路径无效不会回退 Windows 证书库；不需要自定义信任库时应移除这些变量。升级后须在目标 Windows 环境验证 Emby、网盘及更新源的 HTTPS 连接。

Emby 302 代理访问 Emby、OpenList、m3u8 和下载资源时默认校验证书，并复用模块拥有的 HTTP 连接池。`proxy_options.insecure_skip_verify` 持久化在数据库 `media_server_configs.proxy_options_json`（由旧版 `config.yaml` 的 `emby302.insecure_skip_verify` 在 `74 → 75` 升级时自动导入），通过「系统设置 → 媒体库 → Emby → 高级设置」修改后立即热生效：开关变更时 `emby302.Service.Apply()` 会原子重建新的 `http.Client` 与 `m3u8.Store`、更新 `Service.Transport()` 供预加载使用，并在旧会话排空后安全回收旧连接池。

启用 `insecure_skip_verify` 后，出站 HTTPS 请求会接受无法验证的证书，程序会写入风险提示日志。该模式存在中间人攻击风险，不适合公网或长期生产环境。

## Emby 302 图片与自定义脚本

`media_server_configs.proxy_options_json` 中的 `images_original` 默认 `false`（由旧版 `config.yaml` 的 `emby302.images_original` 在 `74 → 75` 升级时迁入，不再写入引导 `config.yaml`），与 `images_quality`（范围 `1`–`100`，默认 `100`）均可在「系统设置 → 媒体库 → Emby → 高级设置」在线调整并保存即热生效。关闭 `images_original` 时保留客户端请求的图片尺寸、格式等参数，仅按 `images_quality` 覆盖质量；默认质量 `100` 不等于原图模式。

开启 `images_original` 后，海报、背景等图片请求会移除缩放、质量、格式、模糊、背景色及服务端播放标记叠加参数，不区分参数名大小写。裁剪和增强先清理所有大小写别名，再显式设置唯一的 `CropWhitespace=false`、`EnableImageEnhancers=false`，避免 Emby 的默认行为重新开启 Logo/Art 裁剪或图片增强。选图 `index`、版本 `tag`、认证及其他参数保留。这样可请求更清晰的原图，但图片流量、加载时间和客户端内存占用可能增加；Emby 服务端叠加的已播放标记、进度或未播放数量也不会再随图片生成。

自定义 JS／CSS 资产已全部迁入 `media_server_configs.custom_assets_json`（`74 → 75` 迁移自动扫描导入旧磁盘 `custom-js/` 与 `custom-css/` 目录），通过「系统设置 → 媒体库 → Emby → 高级设置」或 `GET/POST /api/setting/emby-config` 的 `custom_assets` 数组在线管理：

- 每项显式区分 `asset_type`（`js` / `css`）、`kind`（`inline` 内联代码 / `url` 外部 `http(s)` 链接）、`name`（最长 128 字符）、`content` 与 `enabled` 开关；全局上限为 64 项、单条内容最大 512 KiB、总计最大 2 MiB。
- 保存时 `emby302.Service.Apply()` 构建新的 `emby.CustomAssetsStore` 并原子替换，即时生效且自动纳入数据库逻辑备份，不再依赖本地 `custom-js/`、`custom-css/` 磁盘目录。
- 注入页面的自定义脚本在全局 `ApiClient` 存在且非 `null` 后执行；未就绪时每 100 毫秒检查一次，就绪后每个脚本执行一次。各脚本保留独立作用域，同步执行异常写入浏览器控制台，不阻断其他脚本。该条件不代表用户已登录或所有插件已加载。

## 出站代理与 GitHub 更新镜像

系统出站代理与 GitHub 更新加速镜像统一在 **系统设置 → 系统运维 → 网络代理** 管理，对应规范接口 `GET/POST /api/setting/network` 与 `POST /api/setting/network/test`（旧版 `/api/setting/http-proxy` 与 `/api/setting/test-http-proxy` 继续作为兼容别名保留，写接口与测试接口均仅限浏览器会话）：

- **系统出站代理**：保存在 `settings.outbound_proxy_url`（API 支持 `outbound_proxy_url` 并兼容 `http_proxy`），支持 `http`、`https`、`socks5` 和 `socks5h`，可带 `用户名:密码@` 凭据。不读取环境变量。
- **GitHub 更新加速镜像**：保存在 `settings.github_mirror_url`，留空时自动按优先级决策。支持基础路径（如 `https://mirror.example.com` 或 `https://mirror.example.com/`）及 `{url}` 模板，强制要求 `http`/`https` 且拒绝 userinfo 与路径穿越；`github.Manager` 仅对官方 GitHub HTTPS 域名（`github.com`、`api.github.com`、`objects.githubusercontent.com`、`release-assets.githubusercontent.com`）执行 URL 重写。
- **GitHub 4 级通道优先级**：① 用户自定义 `github_mirror_url`（非空时优先使用；不可达则记录 `WARN` 并显式报错，不静默回退） → ② 系统出站代理 `outbound_proxy_url`（已配置且不可达时报错提示，不擅自裸连） → ③ 直连 GitHub → ④ 内置加速节点 `https://gh.llkk.cc` 最后兜底（仅在既未配自定义镜像也未配出站代理、且直连失败时触发）。当前生效通道可通过 `GET /api/update/channel` 查询。

保存代理时必须维护以下不变量：

- 刮削、代理与当前线程组由同一有限写入入口依序提交和发布。写入使用局部副本，数据库成功后再发布完整快照；GORM 回写待保存模型不能改变读者正在使用的配置。
- 新刮削、搜索和连接测试按各自入口捕获代理与有效参数，TMDB／Fanart 客户端不读取可变全局代理或密钥。清空代理或关闭 TMDB 代理后，新客户端使用不带该代理的连接池；旧任务保留已捕获配置。
- GitHub 访问管理器和稳定通知管理器的本地应用随同一次成功提交完成；通知代理重载保留命令登记并退役旧后台。Telegram 渠道仍使用原机器人时，重载或禁用后启用保留已处理的更新游标，回复尚未完成时也不会重新执行已处理命令；更换机器人采用独立游标。应用错误沿[网页设置的应用边界](#网页设置与应用边界)返回，不能掩盖为已经生效。

GitHub 连接探测结束后释放本次创建的私有连接池中的空闲连接；代理配置变更、显式清缓存或缓存过期重新探测时，也回收旧私有池的空闲连接。共享的默认连接池和正在进行的请求不受影响；重新探测失败时仍保留旧缓存客户端，供既有缓存回退接口使用。

`GET /api/setting/network` 与旧兼容接口 `GET /api/setting/http-proxy` 一律回传脱敏地址，不回传明文凭据，任何 JWT 或 API Key 持有者都读不到代理密码。响应额外带 `credentials_masked` 字段（规范接口 `GET /api/setting/network` 返回布尔值 `true` / `false`，旧兼容接口 `GET /api/setting/http-proxy` 返回字符串 `"1"` / `"0"`），前端据此提示输入框里的 `xxxxx` 是占位串。

这带来一个必须成对维护的回环：前端把回传值直接载入输入框，并在尚未编辑脱敏值时自动提交 `preserve_proxy_credentials=true`；一旦用户编辑输入框则提交 `false`。保存和测试接口只有在提交地址与当前已存地址的端点一致时，才以该标志保留当前用户名和密码。端点由协议和 `host:port`（不区分大小写）组成，User 信息、路径和查询参数不参与比较；协议、主机或端口改变时忽略保留标志，绝不把已存凭据转发给新端点。因此 `xxxxx` 始终可以作为真实凭据保存，不再从最终字符串猜测用户意图。为兼容未升级的前端，缺少该字段时仍按旧的脱敏字符串回传规则处理；新的 API 调用方必须显式提交该字段。

代理地址写日志或回传接口前的脱敏要求见下一节。

Web 端代理请求由 `api/proxySettings.ts` 封装。保存成功后仍读取脱敏配置更新表单；回读失败单独显示加载失败，不显示包含刚输入凭据的成功说明。请求在 QMediaSync 来源或 CSRF 校验阶段被拒绝时，提示访问配置或安全校验原因，不误报为出站代理连接失败。

## Telegram 通知与控制

现有 Bot Token、Chat ID、渠道开关和事件规则继续有效，无需迁移数据库。`internal/telegram` 使用 go-telegram/bot；应用装配任务操作与渠道工厂，通知管理器保持稳定，只拥有渠道、规则和通用后台接口。

同一 Token 的启用渠道共享一条长轮询，Chat ID 决定控制授权；同 Token、同 Chat 的重复渠道只执行一次命令，各渠道的通知规则仍各自投递。数值 Chat ID 按数值比较；`@username` 可以作为发送目标，不能据此授予控制权限。测试通知只发送消息，不登记权限、设置菜单或启动轮询。

`/start` 显示简洁首页，两列按钮依次为「查看同步目录／查看刮削目录」「全部全量同步／全部增量同步」「全部刮削整理／查看系统状态」。目录按钮先展示列表，任务按钮直接提交对应范围任务。`/help` 提供完整命令与参数，原有命令和回调继续有效：`/strm_sync` 全量同步、`/strm_inc` 增量同步、`/scrape` 刮削整理，省略目录 ID 或填 `#0` 处理全部对应目录，`#ID` 只处理该目录；全量入口统一排在增量前。

首页、帮助、状态、目录筛选、翻页、刷新与查询重试在当前操作面板中更新正文和按钮，连续浏览不逐次新增消息。任务按钮仍只提交一次并单独发送详细回执，保留原目录面板；刮削完成、批次结束等通知继续独立发送。手动输入命令、旧版本按钮，以及回执中的导航创建新回复，保留已有任务记录。面板导航在内部回调中附加 `nav ` 前缀，原命令、参数和任务按钮协议保持兼容。

多段面板复用已有消息，只补发增加的分段并删除本组多余分段，不按消息 ID 范围清理聊天，也不删除任务回执或通知。组内消息 ID 由同 Token 的串行接收器在内存中维护，重配可复用，最多保留最近 32 组；每组还保留最近 32 个已移除分段的 ID，使收缩或重建前已排队的导航回调继续更新当前面板，避免重复新增菜单。旧 ID 关联按会话隔离并随面板一起淘汰。进程重启或历史淘汰后，只能更新旧面板中被点击的分段，不推测其他历史消息的归属。内容未变化视为成功；仅 Telegram 明确报告消息不存在或无法编辑时重建面板，实体错误、网络失败和结果未知不盲目补发。部分发送或清理失败保留成功发送和仍可复用分段的 ID，后续导航仍可复用或清理；删除受 Telegram 权限和时限限制，失败只记录错误，不重复提交任务。

同步目录使用 `/get_strm_path #页码 #每页数量`，默认第 1 页、每页 20 个，参数填 `#0` 使用默认值；上一页、下一页和刷新保留页大小，导航只在逻辑页末尾出现一次。大页在内部按每次最多 100 条读取，不改变请求范围。`/get_scrape_path` 继续读取全部刮削目录，可用一个来源参数 `#115`、`#baidupan`、`#openlist`、`#local`、`#emby_media` 或 `#jellyfin_media` 筛选，刷新保留来源。无配置、来源无匹配、页码越界与查询失败分别反馈；查询失败只提供只读重试。目录保留完整路径和 ID，来源、媒体类型显示为可读名称，「配置更新」为目录配置时间，零值显示「暂无记录」，不是最后执行时间。

任务回执按操作、范围、「已加入队列」「本次未加入」和逐目录原因展示，加入队列不代表执行成功；提交中断时仅统计已确认结果，并说明其余结果未知，不自动重提任务。`/status` 只报告控制与目录查询结果、目录数量和查询时间，不表示所有外部服务健康。接收任务结束汇总需在该通知渠道开启「系统警告」，六类结果含义见[任务受理与命令批次](../architecture/sync-orchestration.md#任务受理与命令批次)。

Telegram 的刮削完成通知将完成标题和媒体名称分别加粗，按类型、季集（剧集）、类别、分辨率和时间分行展示并统一字段图标；海报沿用已有图片。电影和电视剧都使用刮削结果已保存的 `Media.Year`，正年份显示为「名称（年份）」，缺失时只显示名称。常规 TMDB 流程中分别来自电影上映日期和整剧首播日期，NFO 等原有来源沿用原刮削流程；通知不补查 TMDB、不从文件名或日期重算年份。刮削和命令批次结果以进程内只读快照传给 Telegram；原始标题、正文、元数据和通知 JSON 保持兼容，其他渠道与自定义 Webhook 模板继续消费原字段。缺少快照或其他通知类型沿用通用排版。

重载、停用后启用保留同 Token 的内存领取游标；换 Token 独立计算，所有关联渠道删除后释放原状态。共享接收器串行拉取并处理每批更新，只以应用领取游标发起下一次 `getUpdates` 确认；重载取消时尚未领取的更新留给新代次，不在应用处理前提前确认。游标不跨进程持久化，不能保证崩溃前后的命令恰好执行一次。代理变化先取消并排空旧接收器，再启动新代次；初始化和重建等待位于后台，不占通知登记锁。准备失败保留旧的有效配置，规则重载不重建接收器。

初始化、回复和轮询随拥有者取消；初始化预算 10 秒，命令查询、受理和直接回复共用 5 秒预算，轮询向 Telegram 请求等待 60 秒并留网络余量。同一 Bot 的同步处理器可能等待前一条慢命令至该预算结束，其他 Bot 独立推进。停止先撤销准入，再等待已进入的操作；超时如实返回，恢复维护继续保留数据库门禁。

发送客户端复用连接，每次通知的分段、429 重试和确定性图片失败回退共用原 15 秒预算及调用方剩余时间。普通发送不逐条调用 `getMe`。代理变更后，在途发送保留旧快照，结束后回收其空闲连接。空代理继续遵循 Telegram 的环境代理行为；显式无效代理不会回退直连。

动态文本通过实体格式保留标题和元数据的加粗，不执行动态字段中的 HTML。正文优先在段落或字段边界分段，超长单段按 UTF-16 长度兜底，避免短标题独占一段；分段保留完整内容和跨段实体，遍历期间检查取消。纯空白分段不单独发送，操作按钮附在最后实际发送的文本段。长题注发送图片后续发完整文本。URL 图片交由 Telegram 获取，本地普通文件通过小型流式 `sendPhoto` 适配器上传；发送返回前文件和管道已完成消费或关闭。400 图片拒绝或本地文件错误可回退文本；取消、超时、权限错误和结果未知不盲目补发。429 遵循 `retry_after`，受总预算约束。

多渠道通知分发采用并发扇出（`sync.WaitGroup.Go`），单渠道发送受独立的 15 秒超时（`notificationHTTPTimeout`）保护，慢渠道不会阻塞其他渠道；全部渠道结束后通过 `errors.Join` 聚合失败错误返回（异步入队另由 4 个后台 worker 消费容量 256 的有界队列）。批次汇总的任务结果与拥塞处理见[任务受理与命令批次](../architecture/sync-orchestration.md#任务受理与命令批次)。

## 刮削服务配置

TMDB 与 Fanart 网页字段一次提交；运行时仅发布已提交的完整配置。每次刮削任务、搜索和连接测试各自捕获有效配置并拥有独立客户端，任务内复用，结束后释放私有连接池。语言、图片地址、API 地址、密钥和关联代理来自同一快照；TMDB 服务配额由各客户端共用，不因创建新任务重置。

AI 识别由 `internal/ai` 统一封装，持久化在 `scrape_settings`，网页入口为 **刮削整理 → 刮削设置**（TMDB／Fanart 与 AI 识别双 Tab 同页管理）：

- **四协议适配（`ai_protocol`）**：支持 `openai_chat`（默认，OpenAI Chat Completions 兼容）、`openai_responses`（OpenAI Responses API）、`anthropic_messages`（Anthropic Messages API）和 `gemini`（Google Gemini `generateContent` API）。
- **出站代理开关（`ai_enable_proxy`）**：开启后复用系统出站代理（`settings.outbound_proxy_url`），关闭则直连。
- **超时控制（`ai_timeout` / 库列 `ai_timeout_seconds`）**：单次请求总等待预算默认 `60` 秒、允许范围 `5`–`300` 秒；底层响应头等待不会提前缩短该预算。目录中的提示词也用于本次 AI 识别请求。
- **连接测试（`POST /api/scrape/ai-test`）**：使用当前草稿及其超时，不发布草稿或改变业务客户端；当模式非 `enforce`、协议为 `openai_chat` 且 `ai_api_key`/`ai_base_url`/`ai_model_name` 均留空时，允许使用内置 SiliconFlow 默认配置完成测试。

AI 连接测试遇到可识别的上游等待超时时返回 HTTP `504`，其他测试失败沿用原分类。四协议客户端均从上游错误响应提取安全摘要，不直接打印完整错误正文。关联诊断仍通过当前草稿的 API Key 脱敏，响应使用安全提示；具体错误码见 [公共响应契约](../reference/api-response.md#http-状态与错误分类)。

密钥为空时仍按[第三方密钥优先级](#第三方密钥与本机敏感数据)回退。已有文件的后续处理边界见[网页设置与应用边界](#网页设置与应用边界)。

## 日志行为与脱敏

日志文件路径保存在引导配置文件 `config/config.yaml` 的 `log` 中（默认相对于配置目录），而日志等级与轮转策略已由 `settings` 表持久化管理：

| 类别 | 配置字段 / 持久化位置 | 默认值 | 说明 |
| --- | --- | --- | --- |
| 启动环境变量 | `QMS_BOOT_LOG_LEVEL` | 空（不覆盖） | 仅启动期内存覆盖，不写入 `config.yaml` 或 `settings`；数据库加载后保留覆盖，直到进程内显式保存 `/api/setting/log` 为止；非法值通过 `RequiredWarnf` 记录启动必达告警并忽略 |
| 运行设置（DB） | `settings.log_level` | `info` | 可选 `debug`、`info`、`warn`、`error`；`74 → 75` 自动迁入旧 YAML `log.level` |
| 运行设置（DB） | `settings.log_max_size_mb` | `10` | 单个轮转日志最大大小，单位 MB，范围 `1` 到 `1024` |
| 运行设置（DB） | `settings.log_max_backups` | `15` | 每个日志的轮转备份数，范围 `1` 到 `100` |
| 运行设置（DB） | `settings.log_max_age_days` | `7` | 轮转备份最长保留天数，范围 `1` 到 `365` |
| 引导路径（YAML） | `log.app` | `logs/app.log` | 主程序日志 |
| 引导路径（YAML） | `log.v115` | `logs/115.log` | 115 请求和队列日志 |
| 引导路径（YAML） | `log.openList` | `logs/openList.log` | OpenList 日志 |
| 引导路径（YAML） | `log.tmdb` | `logs/tmdb.log` | TMDB 日志 |
| 引导路径（YAML） | `log.baiduPan` | `logs/baidupan.log` | 百度网盘日志 |
| 引导路径（YAML） | `log.syncLogDir` | `logs/sync` | 同步任务独立日志目录 |

历史 `log.file` 仍可读取；当 `log.app` 为空且 `log.file` 有值时使用旧路径，新保存引导配置统一写 `log.app`，并剥离历史上废弃的 `log.web` 字段。`GET /api/setting/log` 优先从 `configruntime` 读取当前快照；`POST /api/setting/log` 持久化到数据库 `settings` 并立即通过 `helpers.ApplyRuntimeLogSettings` 热生效，不再写回 `config.yaml`。数据库加载阶段调用 `helpers.ApplyDBLogSettings` 应用持久策略，并尊重未解除的 `QMS_BOOT_LOG_LEVEL` 启动覆盖。网页保留“保留备份数”和“保留天数”名称。

全局日志在下一条记录会超过大小上限时轮转，达到上限恰好相等时继续保留当前文件；`MB` 按 MiB（1024² 字节）计算。当前文件始终追加写入，不按日切割，首页和预览仍读取当前文件。备份按 UTC 文件名时间和数量清理，达到任一上限会删除较早的日志；天数从轮转时计算，当前文件可以包含更早的正文。压缩不重置保留时间。维护后的数量是保留目标，磁盘故障或维护积压期间可能暂时超数。

应用启动后检查一次备份；轮转、设置更新会唤醒维护，运行期间另每 24 小时检查一次，低流量时过期备份会在下一次维护中清理。停机、慢 I/O 或文件占用可能延迟清理。只压缩和删除精确匹配的普通备份，不处理活动文件、符号链接、同步日志或相似前缀文件。自定义文件扩展名沿用相同的压缩和保留规则，压缩后在原扩展名后附加 `.gz`。压缩完成后才发布 `.gz`，失败保留源文件并在后续维护重试；原文件和已有 `.gz` 冲突时保守保留，之后按正常规则清理。旧时间戳备份继续识别，仅同毫秒名称碰撞时增加数字后缀；旧版本不认识这些少量后缀备份，回退时可能需要人工清理。

`internal/logging` 独立负责等级、脱敏、文件和维护，`helpers.QLogger` 保留原调用入口；应用装配五类全局日志并管理维护的启停，同路径共用文件所有权。正文同步写入，每文件单独串行；配置通过完整快照生效，不重建 writer。每次删除前读取最新保留设置，调大数量或天数后，尚未开始的删除按新设置判断；已开始的删除无法撤回。目录扫描、gzip 和删除由一个可停止的后台任务处理，不占用活动文件锁；网页日志设置经配置写锁串行持久化到数据库 `settings.log_*` 后热发布至日志引擎与 `configruntime` 快照（不再写回 `config.yaml`），读取快照无锁或仅用短锁。停止维护会等待已进入的文件 I/O 实际返回，普通文件操作无法通过 context 强制取消。

Linux 等 POSIX 平台的轮转日志默认以 `0600` 创建，轮转后的当前文件继承轮转前的权限，创建时仍受进程 `umask` 约束；追加已有文件不修改权限。同步任务日志沿用原有创建规则，Windows 继续使用目录继承的访问控制。

同步任务日志不轮转，随创建时间超过 7 天的同步记录每日清理；删除失败的孤立文件会在后续每日清理中重试，具体边界见[同步记录](../architecture/sync-orchestration.md)。Windows 的写入、日志流和预览／下载句柄均允许共享删除，以支持查看期间轮转及删除。`QLogger` 在写入前脱敏 `api_key`、Token、Cookie、密码、STS 密钥等常见敏感字段，脱敏值统一显示为 `******`。

未传入显式秘密值且正文不含敏感字段候选词时，脱敏先通过字符串预筛原样返回；其余情况继续执行原有脱敏规则。预筛保持大小写匹配和输出语义，显式秘密值的无字段名回显仍受保护。

普通 115／OpenList SDK 请求在 `INFO` 保留方法、接口、账号及已知 HTTP／业务状态；逻辑请求最终失败时记录一次含具体脱敏原因的 `ERROR` 摘要，错误类型只作补充。OpenList 接口定位包含实际来源和配置中的路径前缀。重试恢复成功不记最终失败，取消使用 `DEBUG`。未收到响应时 HTTP 为 `0`；业务字段缺失、为 `null`、未读取或无法解析时显示 `unknown`，实际解析到的零码仍显示 `0`。播放、预加载和删除核验继续使用各自的诊断规则。

开启 `DEBUG` 后，普通 SDK 成功和失败请求均可查看参数、适用的请求体及解析前已取得的原响应。正文在执行边界各记录一次，保留未知字段、数值、空值和业务文字；JSON 表示与原始字节、表单、multipart 参数分别标明，不读取上传文件内容或消费发送流。明确 HTTP 拒绝等原分支没有读取正文时说明“未读取”，读取失败时说明已有正文不完整。`SensitiveDebugText` 在原文本上先脱敏，再引用为单行日志，不默认截断为 4K／16K；脱敏只改日志副本，原请求、返回数据、错误链和重试语义保持。

默认正文保护密码、账号／会话 Token、Cookie、API Key、STS secret 和 URL 认证 userinfo；`token`、兼容字段 `AccessKeySecrett` 同样遮蔽，空字符串、`null` 和缺失字段保持原状。实际请求使用的旧／新 Token 和 STS 凭据随局部诊断上下文传递，覆盖无键名以及 HTML／非 HTML 的标准 JSON 转义回显。有效 JSON 的显式秘密替换按完整转义单元匹配编码后的凭据，仅作用于字符串值，不用裸值切开反斜杠或 Unicode 转义；保留键、数字、布尔、`null`、重复字段及非秘密部分的原表示，不重新解包编码。普通文本仍保护已知凭据的裸回显；显式秘密值不足 6 个 Unicode 字符时只按明确凭据字段遮蔽。用户名、路径、文件名、账号／任务／文件 ID、ETag 和校验值保留。普通 `INFO`／`ERROR` 原因始终脱敏，错误中任意 HTTP(S) URL 仍折叠为来源，详细接口参数在所属 SDK 的 `DEBUG` 查看。

普通 SDK 的 `DEBUG` 明确保留文件签名直链及文件访问签名参数，例如 115 CDN 地址的 `t/u/c/f`、OpenList 的 `raw_url/sign`，无需开启 unsafe；账号凭据仍遮蔽。这一规则不扩大普通 `INFO`／`ERROR`、播放或预加载的完整地址输出范围。日志读者在链接有效且访问条件满足时可能访问文件，分享日志前应检查相关链接。

OSS multipart 的成功摘要保留已有 ETag、MD5／CRC64、请求及上传标识和分片进度，详细参数、返回及 callback 放在 `DEBUG`，不展开媒体字节。SDK 失败及后台的独立本地／下载／解析错误、任务最终结论保留具体安全原因；重复 SDK 错误的过程日志保留操作和任务／文件上下文。上传、刮削和同步的持久化失败字段保持原语义。

SDK 正文默认写入 `115.log`／`openList.log`，这两个 logger 不同时写控制台；`app.log` 和同步任务日志默认同时写控制台，fnOS 关闭 QLogger 控制台输出。等级全局共享，改为 `debug` 也会放行应用和同步任务已有的 DEBUG 日志。等级前缀由 QLogger 添加，业务格式字符串不再手写 `[INFO]`／`[ERROR]` 等前缀。

STRM 本地文件对比继续保留逐文件 DEBUG 和缓存结构体详情；“本地 STRM 已对应网盘文件，跳过处理”使用 DEBUG，默认 INFO 不逐条输出已匹配文件的跳过记录。跨模块协作已由原异步事件总线迁移为强类型回调（见 [STRM 同步调度与任务记录](../architecture/sync-orchestration.md)）。媒体库刷新请求的成功日志见 [媒体库刷新](../architecture/emby-library-sync.md#链路-a通知媒体服务器刷新)。

本地对比开始时，空目录删除关闭及缺项清理保护原因各说明一次。非空目录保留、因关闭元数据下载或配置为保留而跳过元数据的逐项明细使用 DEBUG，INFO 在相应收尾位置汇总本次实际观察到的数量；没有命中时不输出零条目汇总，中断时的数量也只代表已经处理的部分。逐文件的本地／网盘对照路径和文件 ID 使用 DEBUG，不输出 PickCode；文件类型／最低大小筛选以及排除规则命中仍保留 INFO。115 名称转换成功只在发生时以 INFO 汇总，原名和本地目标的逐项对照使用 DEBUG；转换后实际撞名以 WARN 记录相关文件 ID、路径和保留动作。名称成功兼容不作为失败或跳过，不重复输出 WARN 与 ERROR。必要数据库错误、授权失效等任务无法继续的错误保留 ERROR。

历史、实时和任务快照按完整行读取，正常记录不受原 64 KiB／1 MiB 单行限制；分页条数、方向和游标保持原契约，详见 [实时事件](../architecture/realtime-events.md#日志-tailer-与事件字段)。完整长行会增加读取内存与传输量。实际单次轮转写入仍受数据库 `settings.log_max_size_mb`（API 字段 `maxSizeMB`）限制，长度包含时间、等级、引用转义和换行；超限整条拒绝，或其他写入错误发生时，直接向 stderr 输出含文件、实际字节数、上限和原因的短告警，不附正文。该告警不受 QLogger 等级或控制台开关过滤，也不自动分片或改变业务结果。被拒绝的正文没有保存，下载不能补回；调整已有上限后重新复现。同步任务日志不使用轮转上限。

查询媒体库同步状态时，“获取 Emby／Jellyfin 同步状态，最后同步时间”按实际产品展示，使用 `DEBUG` 等级；需要观察轮询记录时可通过网页日志设置将 `settings.log_level` 设为 `debug`（或在启动期设置 `QMS_BOOT_LOG_LEVEL=debug`）。品牌展示使用官方名称，内部类型值、API 路径和配置键保持原样。

联动删除准备日志在 `INFO` 说明正在核验待删除文件；复用已有来源记录、补齐文件信息及本轮详情／目录结果复用等过程放在 `DEBUG`。身份冲突、查询失败和保留原因继续使用原有结果日志，不因降低准备过程的级别隐藏实际未完成情况。

Emby／Jellyfin 媒体通知日志把名称放在前面，ItemId 放在括号内，例如 `记忆管理局 S01E04（ItemId ...）`；整季使用 `剧名 S01`。完成状态区分条目同步与删除处理，删除处理完成不等于每个云盘对象都已删除，实际结果见同一通知的逐文件或目录结果行。缺少剧名或季号时使用本次已保存的可靠资料补足，不为日志增加查询。

115 播放日志在首次取链、缓存失效后刷新、取得副本直链并成功发布时，向主程序日志集中写入一次原始取链接口地址与最终直链，同时标注从直链路径解码的文件名、账号、原始 PickCode、取链来源、实际模式和 UA。地址记录使用到达 115 接口的请求 URL；副本操作在身份核验完成后另记原始和副本 PickCode。缓存命中和内置 Emby 入口跳转只输出文件名、UA 及对应结果，避免各层重复长地址，不额外维护日志去重缓存。

115 缓存检查日志明确标注 HEAD；检查开始和关闭检查的信息为 `DEBUG`，检查结果为 `INFO`。内置 Emby 跳转日志记录取链接口状态、发给播放器的跳转状态和目标域名；未取得响应时接口状态为 `0`。取链和 HEAD 请求失败日志会移除错误中回显的 URL，损坏的 `Location` 只记录解析失败，保留普通超时和连接错误。这些结果只表示取链、检查或跳转环节成功，不代表实际播放成功。直链解析边界见 [115 STRM 直链解析](../architecture/upload-and-strm-processing.md#115-strm-直链解析)。

正式播放采用 Emby 第三方直链缓存、Emby 外层媒体流跳转缓存或飞牛第三方直链缓存时，记录一条 `INFO`“播放请求命中缓存”，包含入口、缓存类型、已有地址可提取的文件名和本次有效 UA。飞牛原生请求在响应确实完成改写后记录，同一次响应有多个播放质量时只记录一次；取消、停止、未改写及下载等非媒体流响应不记为播放缓存命中。日志不新增查询、不回显完整签名地址，也不区分缓存来自预加载、上次播放还是并发取链。115／百度既有缓存命中文案保持原样，后台发现已有缓存仍按下面的 `DEBUG` 规则处理。

STRM 预加载沿用主程序日志和全局等级：`INFO` 仅在设置保存成功且开关实际变化时记录“STRM 预加载已开启”或“STRM 预加载已关闭”；实际取链并写入缓存成功时使用“预加载完成”，说明入口、触发场景、最终目标、网盘或第三方来源和后台执行耗时，不附任务编号、账号编号或尝试次数。触发场景区分电影详情、单集详情、剧集／季页待播集、播放接近结束及下一分段。目标优先使用已有资料中的名称和季集编号，缺失时显示条目编号；缺少名称不影响预加载，后台执行耗时不包含防抖和排队。单集资料齐全时，详情与列表预加载统一显示为“剧名 S01E01”，缺少有效季集号时保留单集名。复用现有缓存不记为新取链成功。缓存不可用、实际写入失败，以及已过期或剩余可缓存时间不足一秒的链接都不输出“预加载完成”；分别说明内存缓存不可用、剩余缓存期限不足一秒或未能写入缓存，不能误报为取消或地址格式错误。

`DEBUG` 说明候选替换、缓存复用、具体跳过／等待／撤销原因及一次受限重试，按需附任务编号和已知账号、尝试次数。原因使用直接说明结果的文案，区分“没有查到待播单集”“无法确认待播单集属于当前剧集或季”“未能从媒体服务器获取资料”和播放地址缺失；不能将查询失败写成“没有下一集”，也不重复输出一条无原因的“已跳过”。受限重试说明等待时间和下次触发条件，不暗示到点自动重试。`WARN` 记录网盘受限、授权失效及最终取链失败，说明冷却或播放时的正常回退；首次可重试失败使用 `DEBUG`。`ERROR` 只用于后台自身无法继续工作的异常。HTTP 状态和业务码仅在已知且有诊断意义时显示，注明来自媒体服务器还是网盘，不输出未知零值，也不补造成功状态码。预加载失败不等于播放失败，实际点击播放仍按普通流程处理。默认等级不逐详情或心跳输出，同候选同原因不反复记录，账号冷却只在进入时警告。

后台取链跳过普通播放的完整地址／原始响应日志。目标名称只复用现有响应或本轮原有补查结果，经控制字符清理、限长和引用后输出；不为了日志补 SQL、网络或文件读取。所有等级均不输出凭据、完整 STRM／签名 URL、原生正文或未经处理的外部错误。日志格式化和写入位于队列、配置、槽位和后台同键锁之外，继续复用现有有界状态。上述普通播放日志的既有输出规则不因预加载而改变。

同步任务遍历本地文件时，正常的文件存在性对比和“无需处理”的原因使用 `DEBUG` 级别；实际删除本地 STRM、上传或重新下载元数据等动作使用 `INFO` 级别。对比命中远端文件时，`DEBUG` 日志会以带字段名的完整 `SyncFileCache` 结构输出，便于排查文件 ID、路径、大小、时间和来源等信息；未命中时只输出本地路径和不存在结论。普通 `QLogger` 格式化日志的脱敏基于键值对匹配；SDK 正文入口另外遮蔽 HTTP(S) URL userinfo。凡是可能带凭据的代理 URL，仍须在调用点用 `validation.RedactProxyURL`（入参为原始字符串）或 `validation.RedactParsedProxyURL`（入参为已解析的 `*url.URL`）处理后再写日志或回传接口，保留 opaque 等代理地址的既有契约。

不要使用标准库的 `url.URL.Redacted()`：它只替换密码，用户名仍是明文（企业代理常带域账号，形如 `http://DOMAIN\jsmith:pw@proxy.corp:8080`）；并且它对缺少 `//` 的 opaque 地址（形如 `socks5:user:secret@host:1080`）完全不生效，会把密码原样输出。上面两个函数同时遮蔽用户名和密码，覆盖 opaque 地址，并在 `url.Parse` 失败时返回占位符而不是原串。

`url.Parse` 失败时也不能直接外抛 `url.Error`，它的 `Error()` 会渲染成 `parse "<整个原始地址>"`，等于把凭据原样写进日志或接口响应，统一用 `validation.ProxyParseError` 剥掉原串。

这三个函数放在 `internal/validation`（纯 stdlib 叶子包）而不是 `helpers`：`helpers/net.go` 已导入 `internal/github`，`github` 无法反向引用 `helpers`。需要脱敏代理地址的包一律引用 `validation`，不得再复制一份实现。

`GET /api/setting/notification/channels/telegram/{id}` 回传的 `config.proxy_url` 同样脱敏：该字段由历史迁移从旧 `settings.http_proxy`（v75 现为 `settings.outbound_proxy_url`）复制而来，可能带凭据。凡是把含 `proxy_url` 的配置结构体整体写进响应的接口都要先脱敏。

`QMS_UNSAFE_SENSITIVE_LOG=1` 仅让敏感 DEBUG 输出跳过脱敏，不是查看完整正文的前提，也不解除普通 INFO／ERROR 的掩码或播放／预加载排除。它可能写出 API Key、Token、Cookie 或密码，只供本地临时调试，相关日志不可分享。`backend/assets/emby302.yaml` 默认关闭 ANSI 颜色，避免控制字符进入日志。

管理员恢复结果写入现有应用日志，成功记录不受日志等级过滤；新密码始终直接交付给终端或 Windows 系统窗口，不进入应用日志。Compose 恢复脚本还会关闭临时容器的 Docker 日志驱动。完整凭据交付契约见 [认证会话](../architecture/authentication-sessions.md#本地管理员恢复)。

## 第三方密钥与本机敏感数据

- 115 开放平台 APP ID、TMDB API Key / Access Token、AI API Key（支持 OpenAI / Anthropic / Gemini 协议）和 fanart.tv API Key 可以在 Web 设置中配置。
- 默认密钥也可由 `backend/main.go` 的变量、ldflags 或环境变量 / `config/.env` 注入。`FANART_API_KEY`、`TMDB_API_KEY`、`TMDB_ACCESS_TOKEN` 和 `SC_API_KEY` 的优先级是 Web UI > 环境变量 / `config/.env` > ldflags；`config/.env` 覆盖真实环境变量。
- `.env` 与成对 TLS 证书（`server.crt` / `server.key`）通过 `helpers.ResolveConfigFilePath(".env")` 与 `helpers.ResolveTLSCertPair()` 统一按 `helpers.ConfigDir` 优先、`helpers.RootDir/config` 回退的顺序查找，且证书与私钥绝不跨目录混配。Docker 和普通发布包中两者通常对应同一配置位置；飞牛共享配置目录不同时，放置于共享 `config/.env`（优先）或根目录 `config/.env`（回退）均可生效。加载在 `getDataAndConfigDir()` 确定最终 `ConfigDir` 后执行；飞牛仍可优先通过网页设置可配置的第三方密钥。
- `SC_API_KEY` 用于 AI 识别默认密钥回退，不是 Server酱通知密钥；Server酱的 `SCKEY` 在通知渠道中配置。
- 两步验证等本机敏感数据使用首次启动自动生成的 `config/encryption.key`。`jwtSecret` 为空或仍为公开默认值时会生成 32 字节随机密钥并写回配置；修改它会使现有登录 Cookie 失效。
- 数据库 ZIP 不包含配置文件或 `encryption.key`。迁移须保留整个原 `config/`，在启动前安装原密钥；备份恢复不重新加密 TOTP，缺失原密钥不能由数据库备份补回。迁移和重启步骤见[数据库运维](database.md#备份)。
- OAuth 中转使用 `OAUTH_RELAY_ENCRYPTION_KEY`，可由 `main.OAuthRelayEncryptionKey` ldflags 或环境变量 / `config/.env` 注入，环境变量优先。
- OAuth 中转地址与百度网盘默认应用标识默认使用程序内置常量（`AUTH_SERVER` 默认 `https://api.mqfamily.top`、`NEW_AUTH_SERVER` 默认 `https://oauth.qmediasync.cn`、`BAIDUPAN_APP_ID` 默认 `QMediaSync`）；如需对接自建中转或自定义应用，可通过环境变量或 `config/.env` 覆盖（优先级与 `OAUTH_RELAY_ENCRYPTION_KEY` 一致：`config/.env` > 进程环境变量 > 内置默认值，留空时回退默认值，修改后需重启进程生效）。

浏览器 Cookie、CSRF、初始化管理员、API Key 和可信来源等安全契约见 [认证会话](../architecture/authentication-sessions.md)。
