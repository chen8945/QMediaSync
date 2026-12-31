# 配置、密钥与日志

> 职责：说明 QMediaSync 的引导配置、`/api/setting/*` 6 域热生效总表、TLS 证书热重载（`CertReloader`）、GitHub 4 级更新镜像、Emby 302 运行参数、日志轮转脱敏及第三方密钥优先级。
>
> 权威范围：本文档是运行配置总表、`CertReloader`、GitHub 4 级镜像、Emby 302 参数、日志策略与第三方密钥的唯一运维权威；`trusted_proxies` 信任代理模型与认证会话见 [认证会话](../architecture/authentication-sessions.md)，反向代理配置见 [反向代理与 SSE](reverse-proxy.md)。
>
> 修改时机：修改引导 YAML、`/api/setting/*` 配置字段、热生效机制、`CertReloader`、GitHub 镜像优先级、Emby 302 参数、日志脱敏／轮转或密钥覆盖变量时必须更新本文档与 `docs/examples/config.yaml`。
>
> 相关代码：`backend/internal/helpers/{config,log_settings,logger}.go`、`backend/internal/config/{runtime/configruntime,settings/*}.go`、`backend/internal/proxy/http/tls_reload.go`、`backend/internal/db/cache.go`、`backend/internal/updater/github/manager.go`、`backend/internal/providers/ai/protocols.go`、`backend/internal/logging/`、`backend/internal/validation/proxy_redact.go`、`backend/internal/proxy/{emby302,fnos}/`、`backend/internal/scheduler/telegram/`、`backend/internal/web/controllers/`、`docs/examples/config.yaml`。

## 配置文件与默认端口

- **最小引导 `config/config.yaml`**：兼容读取旧 `config.yml`，统一使用 `go.yaml.in/yaml/v3` 解析并**严格拒绝重复键**（解析失败不覆写原文件、不退回 `config.yml`）。首次启动缺主配置时进入配置向导，原子以 `0600` 生成最小引导文件，仅持久化：`httpHost`、`httpsHost`、`db.*`（`engine`、`sqliteFile`、`postgresConfig`）、`jwtSecret` 与日志文件路径（`log.{app,v115,openList,tmdb,baiduPan,syncLogDir}`）。
- **已剥离／移除的旧字段**：原 YAML 运行业务项（`log.level`/`maxSizeMB` 等、`trustedOrigins`、`emby302.*` 与磁盘 `custom-js/`/`custom-css/`）在 `74 → 75` 迁移入库后自动从 `config.yaml` 剥离；旧版 `cacheSize`、`strm.*`、`log.web`、已移除的 `authServer`/`newAuthServer`/`baiDuPanAppId` 及旧 `DB_*` 环境变量加载时不入库并在写入引导配置时剥离清除（内存缓存容量固定内置 `20 MiB`，OAuth 中转地址与百度 AppID 改用内置常量，后者可选通过 `.env`／环境变量覆盖，见下方 [第三方密钥与本机敏感数据](#第三方密钥与本机敏感数据)）。
- **默认端口与数据库连接**：Web 默认 HTTP `12333` / HTTPS `12332`（非 Release 开发构建中主站与飞牛反代读取的 `httpsHost` 固定为 `localhost:12332`）；Emby 302 默认 HTTP `8095` / HTTPS `8094`；飞牛反代固定 HTTP `9005` / HTTPS `9006`。默认数据库引擎为 PostgreSQL（需外置 PostgreSQL 15+；新配置不再写 `db.postgresType`，显式 `embedded` 拒绝启动，详见 [数据库运维](database.md#旧内嵌数据库)）；完整引导样例见 [config.yaml](../examples/config.yaml)。
- **fnOS 配置目录与离线恢复**：fnOS 原生包共享目录 `config/` 存放主配置、SQLite、日志与加密密钥（不得整体软链接根目录 `config/`）；`.env` 与 `server.crt`/`server.key` 统一通过 `helpers.ResolveConfigFilePath(".env")` 与 `helpers.ResolveTLSCertPair()` 按 `ConfigDir` 优先、`RootDir/config` 回退顺序查找且不跨目录混配。管理员离线恢复参数 `--reset-admin-password` / `--delete-admin --yes`（可选 `--config-dir`）见 [管理员恢复](deployment.md#管理员恢复)。

## 网页设置与应用边界

除启动引导配置与少数必须重启的边界外，全部业务、安全、代理、日志与媒体服务器配置均持久化在数据库并实现 **100% 免重启热生效**：成功保存并发布快照后，后续请求／任务立即采用新配置（已在途同步、刮削、上传及 Emby HTTP/WebSocket 保留各自进入时快照；HLS 后续分片属于新请求）；保存不自动重写已生成的 STRM 或图片地址。

### 数据库热生效配置汇总

下表覆盖全部 `/api/setting/*` **6 个设置域**（外加位于刮削页面的 `/api/scrape/*` 设置、通知渠道 `/api/setting/notification/*` 与版本更新页 `/api/setting/update`）：

| 设置域 | 持久化表与列 | 接口入口（均含相应网页设置入口） | 默认值、范围与热生效行为 |
| --- | --- | --- | --- |
| 1. 日志设置 | `settings.{log_level, log_max_size_bytes, log_max_backups, log_max_age_days}` | `GET/POST /api/setting/log`（`{level, max_size_bytes, max_backups, max_age_days}`；写接口仅浏览器会话） | 默认 `info` / `10485760`（`10 MiB`，范围 `1–1024 MiB`）/ `15` 份 / `7` 天；连库前受 `QMS_BOOT_LOG_LEVEL` 临时覆盖，保存调 `helpers.ApplyRuntimeLogSettings` 立即热发布 |
| 2. 访问与代理 | `settings.{trusted_origins_json, trusted_proxies_json}` | `GET/POST /api/setting/access-security`（仅浏览器会话） | `trusted_proxies` 默认回环 + RFC1918/ULA 私网段（显式 `[]` 禁用），模型与解析规则见 [认证会话](../architecture/authentication-sessions.md#可信来源可信代理与下载代理) |
| 3. 网络代理与更新镜像 | `settings.{outbound_proxy_url, github_mirror_url}` | `GET/POST /api/setting/network`、`POST /api/setting/network/test`（读写与测试均仅浏览器会话） | 代理支持 `http`/`https`/`socks5`/`socks5h`，仅服务 GitHub 更新、TMDB/Fanart、AI 与通知渠道（115／百度网盘／OpenList 与网盘元数据下载一律直连且显式 `Proxy: nil` 隔离环境变量）；镜像支持前缀或 `{url}` 模板，保存即清探测缓存并热更新 |
| 4. 媒体服务器与代理 | `media_server_configs.*`（`proxy_options_json`、`custom_assets_json`、`path_mappings_json`）；`fnos_proxy_configs.*` | `GET/POST /api/setting/{emby-config,jellyfin-config}`（读写均仅浏览器会话）、`GET/POST /api/setting/fnos-proxy`（写接口仅浏览器会话） | Emby/Jellyfin 双端独立；Emby 302 `proxy_options` 与 `custom_assets` 经 `emby302.Service.Apply()` 热生效；飞牛反代保存即时重应用（不重启主站／Emby） |
| 5. 传输并发与网盘速率 | `settings.{download_qps, upload_threads, v115_api_qps, openlist_*, baidupan_api_qps, file_list_page_size, upload_rapid_wait_*}` | `GET/POST /api/setting/transfer-providers` | 控制下载并发与 QPS、上传并发（`1–10`）、115 QPS（`2–10`）与分页（`100–1150`）、OpenList 并发／重试（`openlist_retry_delay_seconds`）、百度 QPS（`1–10`，调 `baidupan.SetAPIRateLimit`）与秒传等待 |
| 6. STRM 默认与播放加速 | `settings.*`（`min_video_size_bytes` 默认 `104857600` 即 `100 MiB` 等 STRM 默认规则、扩展名、排除项 + `local_proxy_enabled`、`multi_playback_enabled`、`strm_preload_enabled`、`url_validity_check_*`） | `GET/POST /api/setting/strm-defaults`、`GET/POST /api/setting/playback` | 保存更新 `configruntime`、播放原子快照与全局 Cron；多端播放、预加载与 115 链接 HEAD 检查（`1–9s`，默认 `3s`）即时切换 |
| 补充：版本更新策略 | `settings.{auto_check_update, auto_update, update_check_cron}` | `GET/POST /api/setting/update`、`GET /api/update/status` | 默认 `true` / `false` / `0 5 * * *`；关闭自动检查联动关闭自动更新；保存热更新全局更新检查 Cron，触发 SSE `update_status_changed` 并由定时回调执行系统空闲门禁下的无人值守升级 |
| 补充：刮削与 AI 多协议 | `scrape_settings.*`（`ai_protocol`、`ai_enable_proxy`、`ai_timeout_seconds` 等） | `/api/scrape/tmdb`、`/api/scrape/ai-settings`、`POST /api/scrape/ai-test` | 支持 `openai_chat`/`openai_responses`/`anthropic_messages`/`gemini` 四协议与出站代理开关，单次任务／测试按快照热生效 |

### 已有 HTTPS 监听的 TLS 证书热重载

主站 HTTPS（`12332`）、Emby 302 HTTPS（`8094`）和飞牛反代 HTTPS（`9006`）三端统一接入 `backend/internal/proxy/http/tls_reload.go` 的共享 `CertReloader`（**唯一权威描述**）：

- **成对查找**：启动与构造时统一由 `helpers.ResolveTLSCertPair()` 按 `ConfigDir` 优先、`RootDir/config` 回退查找成对 `server.crt` 与 `server.key`（不跨目录混配）。
- **无 SNI 与节流重载**：三端均设置 `tls.Config.GetCertificate` 回调并保持 `Certificates == nil`（主站 `ListenAndServeTLS("", "")`），保障无 SNI 客户端（如纯 IP 访问）同样命中热重载；默认每 `5 秒`（`DefaultCertCheckInterval`）节流检查一次文件 `mtime` 与大小，检测到 `acme.sh`/`certbot` 或挂载卷续期即原子加载切换；半写入或损坏 PEM 时保留上一份有效证书继续服务并记 `WARN` 日志，无需重启。

### 必须重启的最小边界

仅以下 5 类场景需要重启进程：

1. 修改引导 `config/config.yaml`（监听地址、数据库连接信息与连接池、`jwtSecret` 或引导日志文件路径）；
2. 更换本机 `config/encryption.key`；
3. 首次从无到有放入 `server.crt`/`server.key` 开启 HTTPS 监听（此后证书续期免重启热重载）；
4. 修改 `.env`、启动环境变量（如 `QMS_BOOT_LOG_LEVEL`）或 CLI 参数；
5. 执行数据库备份恢复或 `POST /api/database/delete-all-table`（返回 `restart_required: true`）。

### 保存与发布的不变量

写库提交前沿请求上下文处理取消，失败保旧值；提交成功后即使客户端断开也完成内部快照发布与本地应用（应用失败保留已存 DB 值并在响应返回顶层 `warnings`，同配置重存可重试；恢复维护等待在途命令应用完成后再换库，见 [数据库运维](database.md#恢复与风险边界)）。

## 内存缓存容量

- 进程内内存缓存容量固定内置为 `20 MiB`（`db.DefaultCacheSizeBytes = 20 * 1024 * 1024`），不提供数据库列、环境变量覆盖或 HTTP 配置接口，也不写回本地 `config.yaml`。
- 启动期在 `Migrate()` 与 `LoadSettings()` 完成后通过 `db.InitCache()` 以固定 `20 MiB` 初始化 `db.Cache`；`74 → 75` 升级仅只读探测旧 `config.yaml` 中的 `cacheSize` 以触发剥离收敛。

## 飞牛影视反代

「系统设置 → 媒体库 → 飞牛影视」配置启用开关、飞牛上游与路径映射，保存在数据库 `fnos_proxy_configs`，默认关闭。保存即时应用飞牛模块（变化时中断该模块当前播放与 WebSocket、清空来源缓存；健康同配置重存不中断），不重启主站或 Emby 302。端口固定 HTTP `9005`、HTTPS `9006`（继承主站监听主机并接入上述 `ResolveTLSCertPair()` 与 `CertReloader`，上游 HTTPS 默认校验证书），部署与接管契约见 [飞牛影视反代运维](fnos-proxy.md) 与 [飞牛影视反代 API](../reference/fnos-proxy-api.md)。

## STRM 列表与继承

全局 STRM 默认规则与同步目录自定义配置均保存于数据库（旧 YAML `strm.*` 一律忽略并剥离）。同步目录的视频扩展名、元数据扩展名、排除名称与正则排除名称四个列表各自独立：**非空覆盖全局，空列表继承全局**；全局视频／元数据扩展名清空后运行时回退内置默认（`helpers.DefaultStrmVideoExts` / `helpers.DefaultStrmMetaExts`），全局排除清空后停用。目录表单“导入全局设置”为一次性去重合并（扩展名／普通排除不区分大小写，正则按完全相同原文去重）。

## STRM 名称排除

两类排除规则保存于数据库，均以文件名（含扩展名）及各级父目录名为匹配对象（目录命中排除整子树，不跨路径分隔符匹配；正则不支持 `/abc/i` 字面包装，改用 `(?i)` 标志）。115 同步基于已取得的真实父链组件逐级匹配（如 `Extras/Movies` 单组件目录不被 `extras` 误排）：

| 规则类型 | 匹配方式 | 大小写 | 常用示例 |
| --- | --- | --- | --- |
| 排除名称 | 完整名称精确匹配 | 不区分大小写 | `extras`、`sample` |
| 正则排除名称 | Go `regexp`（默认部分匹配，`^...$` 限全称） | 默认区分大小写（`(?i)` 忽略） | `(?i)(sample|trailer)`、`(?i)^extras$`、`(?i)^sample\.[^.]+$`、`^\.` |

规则边界与前后端预检见 [同步编排](../architecture/sync-orchestration.md#范围和对象)、[后处理配置何时生效](../architecture/upload-and-strm-processing.md#后处理配置何时生效) 及 [请求校验约定](../engineering/request-validation.md#跨端校验边界与共享夹具)。

## 上传队列并发与网盘速率

「系统设置 → 并发与限流」（`GET/POST /api/setting/transfer-providers`）集中管理传输并发与限流参数：

- `upload_threads`（`1–10`，默认 `1`，控制同时执行的完整上传任务数，不倍增 115 QPS）、`download_threads`（`settings.download_qps`，同时控制下载并发与启动 QPS）、`file_detail_threads`（`settings.v115_api_qps`，`2–10`）、`file_list_page_size`（`100–1150`）、`baidupan_api_qps`（`1–10`，默认 `3`，热调 `baidupan.SetAPIRateLimit`）、`openlist_qps`（`2–10`）、`openlist_retry`（`1–10`）、`openlist_retry_delay_seconds`（`30–3600s`，默认 `60s`）及秒传等待策略。
- 调大并发立即补位；调小并发待在途任务自然结束降至新上限后才放行新候选；队列暂停状态不因保存参数自动恢复。队列执行边界见 [上传队列执行](../architecture/upload-and-strm-processing.md#上传队列执行)。

## 115 运行参数

- **接口监控统计**：`GET /api/115/queue/stats` 的实时 `qps_count` 直接读取进程内 100ms 环形时间桶、`qps_limit` 取自当前 `QueueExecutor` 配置，QPM/QPH 与长窗口统计及趋势图仍来自 `request_stats` 表；115 请求完成后经容量 `2048` 内存有界队列由固定 worker 每 `256` 条或 `500ms` 批量落库（不返回 `RETURNING id`；PG 在单短事务内设 `SET LOCAL synchronous_commit = off` 并经 `unnest(...)` 批量写入，SQLite 执行多行 `VALUES` 插入；超负荷仅丢非关键统计并记录丢弃数，不阻塞主链路），关闭前尽量刷盘。
- **请求趋势**：统计时区取自[服务端运行环境](deployment.md#部署选择与持久化边界)。`GET /api/115/stats/hourly?range=24h` 返回最近 24 个按 UTC 整点对齐的一小时分组，包含当前分组，查询截至当前时刻。`hour_ts` 为 UTC Unix 毫秒，`hour_local` 为带 UTC 偏移的 RFC 3339 起始时间，小时图用其本地日期和时分显示。`GET /api/115/stats/daily?range=7d` 返回今天及前六个自然日，首日从当天第一个有效时刻开始，末日统计至当前时刻。显式日期范围以服务端时区首日起点及末日次日起点作为半开区间。固定窗口有记录时补齐缺失分组，请求和限流计数为 `0`，平均响应时长为 `null`。图表用淡虚线连接单个空档两侧的真实响应点，虚线下方留白，连续空档及首尾空档直接留白。固定窗口总数由同一批分组汇总，完全无记录时返回空列表。小时和日趋势的聚合及计数查询沿用 HTTP 请求上下文，客户端取消时可退出连接等待或中断在途查询。
- **进程内限流与秒传策略**：保存 `file_detail_threads` 即时更新进程内 115 队列 QPS/QPM/QPH 并立即唤醒限流等待者（多并发请求经 FIFO 单队首闸门串行检查三层令牌桶，避免并发回滚浪费令牌）；触发限流后暂停 `1 分钟`（重启复位）。秒传等待由 `upload_rapid_wait_{enabled,interval_seconds,max_interval_seconds,timeout_seconds,max_attempts,min_size,force_size,skip_upload}` 控制（默认关闭，子字段默认 `60s` 初始间隔、`900s` 最大退避间隔、`1800s` 超时、`5` 次最大尝试；`max_interval_seconds=0` 或等于初始间隔为固定间隔，`max_attempts` 与 `timeout_seconds` 先到先触发）。
- **115 直链有效性检查**：在 `GET/POST /api/setting/playback` 管理 `url_validity_check_enabled`（默认开启）与 `url_validity_check_timeout_seconds`（`1–9s`，默认 `3s`），仅对命中的 115 缓存 URL 发起 HEAD 检查。

## STRM 预加载

全局字段 `settings.strm_preload_enabled`（`0`/`1`，默认关闭）在 `GET/POST /api/setting/playback` 管理（飞牛设置页仅作跳转不另存副本；省略或传 `null` 保留原值）。开启后 Emby 302 与飞牛反代在有效详情与播放进度观察期预先准备一条播放链接（涵盖自有 115／百度接口及第三方 HTTP(S) STRM，后者以小范围 GET 跟随跳转并按完整 UA 隔离），关闭即时取消待处理与在途预加载；完整触发与预算契约见 [STRM 播放链接预加载](../architecture/playback-and-preload.md#strm-播放链接预加载)。

## 115 多端播放

全局字段 `settings.multi_playback_enabled`（默认关闭）同样在 `GET/POST /api/setting/playback` 管理。开启 `local_proxy` 时前端多端播放开关置灰并保留原值，但后端仅对实际走代理（`local_proxy=1 && force=0`）的请求跳过多端隔离；Emby 302 发起的 `force=1` 请求仍属直链并按已保存开关判定。多端副本在各 115 账号 `/多端播放/qms-<32hex>` 下创建（该目录从同步、手动 STRM 与刮削中排除），关闭后停止每小时维护并保留已发直链及延迟清理；完整链路见 [115 多端播放链路](../architecture/playback-and-preload.md#115-多端播放链路)。

## 媒体服务器连接

「系统设置 → 媒体库」（`/settings/media-library`，旧路由重定向并保留参数）提供 Emby、Jellyfin 与飞牛影视三标签。Emby 与 Jellyfin 各可启用一台并统一保存到 `media_server_configs`（`media_server_type=emby|jellyfin` 隔离），沿用 `GET/POST /api/setting/{emby|jellyfin}-config`；新配置 `enabled` 默认关闭（关开关仅停新业务准入并撤销本端预加载，另一端不受影响，仍可只读查媒体库）。

| 字段／设置 | API／DB 字段 | 职责边界 |
| --- | --- | --- |
| 连接地址与密钥 | `emby_url`/`emby_api_key`、`jellyfin_url`/`jellyfin_api_key` | 须从 QMediaSync 可达（支持反代子路径）；允许离线保存 |
| 媒体库总开关 | `enabled` | 控制本端同步、刷新、Webhook 与提取准入 |
| 媒体通知／自动提取／同步后刷新 | `enable_media_notification`、`enable_extract_media_info`、`enable_refresh_library` | 分别控制通知发送、入库自动提取（不挡手动提取）与 STRM 变更刷新 |
| 条目同步与选库 | `sync_enabled`、`sync_all_libraries`、`selected_libraries`、`sync_cron`、`enable_daily_first_full_sync` | 仅限本端条目索引范围（不限手动提取或删除授权） |
| Webhook 认证 | `enable_auth` | 默认开启，校验 QMediaSync API Key（非媒体服务器 API Key） |

接口省略字段语义见 [请求校验约定](../engineering/request-validation.md#业务域校验入口)，双端同步与删除边界见 [媒体库同步](../architecture/emby-library-sync.md)。

## Emby 外部 STRM 路径映射

QMediaSync 在条目录同步期间自动从已确认 STRM 存放根计算相对路径对比组件确定对应关系（不写回手工配置、不给未绑定来源增加整目录删除权限）。手工 `path_mappings` 通过 `GET/POST /api/setting/{emby-config,jellyfin-config}` 保存在 `media_server_configs.path_mappings_json`（每项含 `emby_root`、`local_root` 与可选 `sync_path_id`；省略或 `null` 保留，传 `[]` 清空），优先级高于自动推导；`emby_root` 不得重复／互相覆盖且校验真实绝对路径与账号主体（`sync_path_id=0` 只做本地访问映射）。详情见 [外部 STRM 来源和路径映射](../architecture/emby-library-sync.md#外部-strm-来源和路径映射)。

## Emby 302 运行参数与连接策略

Emby 302 全部运行选项（`proxy_options`）与自定义 JS/CSS（`custom_assets`）均持久化在 `media_server_configs`（`media_server_type='emby'`，不再写入 `config.yaml`；内嵌 `backend/assets/emby302.yaml` 仅作默认模板），通过 **系统设置 → 媒体库 → Emby → 高级设置**（`GET/POST /api/setting/emby-config`）修改后经 `emby302.Service.Apply()` **零重启热生效**：

| 参数／能力 | 字段／默认值 | 运行策略与安全边界 |
| --- | --- | --- |
| 下载策略 | `proxy_options.download_strategy`（默认 `direct`，可选 `origin`/`403`） | `direct` 对远程 STRM 先核验实时 `CanDownload` 再返回直链（权限规则见 [Emby 代理下载权限](../architecture/authentication-sessions.md#emby-代理下载权限)）；`origin` 回源；`403` 禁用普通与同步下载 |
| 代理异常与随机重排 | `proxy_options.proxy_error_strategy`（默认 `origin`，可选 `reject`）、`resort_random_items`（默认 `true`） | 控制回源失败处置与随机列表二次重排 |
| 响应缓存 | `proxy_options.cache_enable`（默认 `false`）、`cache_expired`（默认 `1d`，支持 `s`/`m`/`h`/`d` 至 `365d`） | 直链响应上限 `10 分钟`（115 另受 `t - 5m` 约束）、随机列表 `3 小时`、字幕 `30 天`；读取／写入失败或取消不写部分响应到缓存 |
| 回源与 WebSocket | `ProxyRequest`/`ProxyPass`、`socket`/`embywebsocket` | 回源随客户端取消立即中止（主动取消记 `DEBUG`）；内置 OpenList API 单次限 `30s`；WebSocket 直连 Emby 地址，不走 `HTTP_PROXY`/`HTTPS_PROXY` 环境变量 |
| 出站 TLS 信任 | `proxy_options.insecure_skip_verify`（默认 `false`） | 默认校验证书；Windows Go 1.27 下若 `SSL_CERT_FILE`/`SSL_CERT_DIR` 非空，路径无效时**不会回退** Windows 系统证书库，无需自定义信任库时必须移除变量。开启后原子重建连接池与 `m3u8.Store`（仅建议排障，公网有 MITM 风险） |
| 图片原图与质量 | `proxy_options.images_original`（默认 `false`）、`images_quality`（`1–100`，默认 `100`） | 关闭时保留客户端尺寸／格式并覆盖质量；开启后剥离缩放／质量／裁剪／增强／叠加标记参数并强制 `CropWhitespace=false` & `EnableImageEnhancers=false` |
| 自定义 JS/CSS | `custom_assets` 数组（每项含 `asset_type`、`kind`、`name`、`content`、`enabled`） | 上限 `64` 项、单条 `≤ 512 KiB`、总计 `≤ 2 MiB`；保存原子替换 `CustomAssetsStore` 并纳入逻辑备份；JS 在全局 `ApiClient` 就绪后独立作用域运行一次 |

## 出站代理与 GitHub 更新镜像

系统出站代理与 GitHub 更新加速镜像统一在 **系统设置 → 系统运维 → 网络代理**（`GET/POST /api/setting/network`、`POST /api/setting/network/test` 读写与测试均仅限浏览器会话）管理：

- **出站代理（`settings.outbound_proxy_url`）**：支持 `http`/`https`/`socks5`/`socks5h`（可带 `user:pass@`），不读取系统环境变量。`outbound_proxy_url` **仅**服务于 **GitHub 更新**、**TMDB/Fanart**（受 `tmdb_enable_proxy` 开关控制）、**AI 识别**（受 `ai_enable_proxy` 开关控制）与**通知渠道**（Telegram／MeoW／Bark／Server酱／自定义 Webhook）；**115、百度网盘与 OpenList（含各自 OAuth 刷新与网盘旁车元数据下载）一律直连且显式设置 `Proxy: nil`**，绝不被容器或系统 `HTTP_PROXY`/`HTTPS_PROXY` 环境变量劫持。保存按顺序写库后发布完整快照：新刮削／搜索／测试按入口捕获独立客户端，GitHub 访问管理器与通知管理器同步重载（探测／重载结束释放旧私有空闲池，失败仍保留旧缓存客户端）。
- **GitHub 4 级更新通道优先级（唯一权威说明）**：`github.Manager` 通过 `atomic.Pointer` 无锁不可变快照维护常驻连接池（保存配置即原子切换并在锁外回收旧空闲连接），确定性通道（Tier 1/2）零预探测直接复用常驻客户端；未配置约束时各候选通道走完完整重定向链并保留直连首包独立预算（`5s` 建连 / `5s` TLS / `8s` 响应头，整体首包上限 `10s`，不影响已建立的大文件流读取），切入兜底后按**固定 10 分钟窗口**（不滑动续期）记忆偏好，且单次下载与验签会话在最终 `2xx` 成功后锁定同一胜出通道：
  1. **用户自定义镜像（`settings.github_mirror_url`）**：非空时下载通道优先使用（支持基础路径或 `{url}` 模板，要求 `http`/`https` 且禁 userinfo 与路径穿越；`github.Manager` 仅重写官方 GitHub HTTPS 域名 `github.com`/`api.github.com`/`raw.githubusercontent.com`/`objects.githubusercontent.com`/`release-assets.githubusercontent.com`）；非法或不可达时记录 `WARN` 并显式报错（在线更新进度安全透传脱敏原因），**绝不静默回退**。同时配置出站代理时，Release API 走代理、安装包下载走自定义镜像；仅配置自定义镜像且直连 API 失败时，API 按需依次尝试自定义镜像与内置加速节点（避免仅支持资产下载的镜像阻塞版本检查）。
  2. **系统出站代理（`settings.outbound_proxy_url`）**：已配置且无自定义镜像时走代理；不可达记录 `WARN` 并明确报错（在线更新进度安全透传脱敏原因），不擅自直连。
  3. **直连 GitHub**：前两级均未配置时优先直连。
  4. **内置加速节点兜底（`https://gh-proxy.968899.xyz`）**：下载通道仅在既未配自定义镜像也未配出站代理、且真实请求直连失败时自动切换并按固定 10 分钟窗口记忆；API 通道在未配出站代理且直连（以及已配自定义镜像）均不可用时回退内置节点。生效下载通道由 `GET /api/update/channel` 查询（仅依据下载配置与下载偏好，超过 10 分钟固定窗口自动复位为直连）。系统公告（`GET /api/announce`）同样经 `github.Manager` 下载通道拉取 `raw.githubusercontent.com/chen8945/QMediaSync/announcements/desc.json`，并在服务端提供 `15 分钟` 内存缓存、`ETag` 304 续期、并发单飞与失败保旧降级（短退避 `1 分钟`）。
- **凭据脱敏与回环保护**：读取接口始终脱敏返回地址并附 `credentials_masked`（布尔 `true`/`false`）；前端载入未改时提交 `preserve_proxy_credentials=true`（仅当新旧地址协议 + `host:port` 一致时保留库内原密码；改端点则忽略标志防止凭据发往新主机）。`frontend/src/api/proxySettings.ts` 回读失败不输出含明文凭据提示。

## Telegram 通知与控制

基于 `internal/scheduler/telegram/`（`go-telegram/bot`），由应用注入任务操作与渠道工厂，通知管理器（`internal/notification/manager/`）保持通道生命周期与规则隔离：

- **授权与轮询**：同 Token 启用渠道共享一条长轮询；Chat ID 数值比较决定控制权限（`@username` 仅可发送不可控制；同 Token+Chat 重复渠道只执行一次命令）。重载或停用重启用保留同 Token 内存领取游标（不跨进程持久化，在消费前不提前 ack `getUpdates`），代理变化先停旧轮询再起新代次。
- **命令与面板协议**：支持 `/start`、`/help`、`/strm_sync`、`/strm_inc`、`/scrape`（无参数或 `#0` 选全部分类目录，`#ID` 选单目录）、`/get_strm_path #页码 #每页数量`（默认 1 页 20 条）、`/get_scrape_path [#来源]` 与 `/status`。操作面板采用 `nav ` 回调前缀原位编辑复用分段（内存维护最近 32 组及每组 32 个旧分段 ID；仅确认消息不存在／不可编辑时重建），任务提交单独返回结果回执并在批次结束后通过 `SystemAlert` 汇总（见 [任务受理与命令批次](../architecture/sync-orchestration.md#任务受理与命令批次)）。
- **超时与并发扇出**：初始化预算 `10s`、命令与直接回复 `5s`、长轮询 `60s`；多渠道发送采用并发扇出（`sync.WaitGroup.Go` + `errors.Join`，异步队列 4 worker / 容量 256），单渠道总超时 `15s`（`notificationHTTPTimeout`）含分段、429 `retry_after` 与图片回退文本。本地图片由 HTTP 请求流式读取，发送取消时返回上下文错误。刮削完成通知使用已保存 `Media.Year`，不执行动态 HTML 或补查 TMDB。

## 刮削服务配置

TMDB 与 Fanart 字段同页原子提交并在每次刮削／搜索／测试独立捕获连接池（结束后释放）。AI 识别（`internal/providers/ai/`）持久化于 `scrape_settings`，支持 `openai_chat`（默认）、`openai_responses`、`anthropic_messages` 与 `gemini` 4 种协议、`ai_enable_proxy` 跟随系统出站代理及 `ai_timeout_seconds`（`5–300s`，默认 `60s`）超时；`POST /api/scrape/ai-test` 仅使用当前草稿（非 `enforce` 模式且 `openai_chat` 三项全空时允许回退内置 SiliconFlow 默认测试；上游超时返回 `504`）且错误摘要经草稿 API Key 脱敏。

## 日志行为与脱敏

### 引导路径、数据库策略与轮转契约

| 配置项 | 载体与字段 | 默认值 / 范围 | 行为与轮转契约 |
| --- | --- | --- | --- |
| 启动覆盖 | `QMS_BOOT_LOG_LEVEL`（环境变量） | 空（不覆盖） | 仅启动期内存覆盖日志等级并优先于库值，直至进程内保存 `/api/setting/log` 解除；非法值 `RequiredWarnf` 告警忽略 |
| 运行等级 | `settings.log_level` | `info`（`debug`/`info`/`warn`/`error`） | 经 `GET/POST /api/setting/log` 热生效；`helpers.ApplyRuntimeLogSettings` 不回写 YAML |
| 轮转容量／份数／天数 | `settings.{log_max_size_bytes, log_max_backups, log_max_age_days}`（`/api/setting/log` 使用 `max_size_bytes`、`max_backups`、`max_age_days`） | `10485760`（`10 MiB`，范围 `1–1024 MiB`）/ `15` 份（`1–100`）/ `7` 天（`1–365`） | 仅全局日志按精确字节（`1024²` 倍数，表单通过 Byte ↔ MiB 无损往返）于下条超限时轮转并后台维护（仅压缩/删除精确匹配的普通备份文件，不处理活动文件、符号链接、同步日志或相似前缀文件；先完成压缩再发布 `.gz`，失败保留源文件，POSIX 默认 `0600`）；同步任务日志不轮转（按 7 天清理） |
| 引导路径 | `config.yaml` `log.*` | `logs/{app,115,openList,tmdb,baidupan}.log`、`logs/sync` | 兼容旧 `log.file` 回退 `log.app`；`log.syncLogDir` 经 `helpers.SyncLogDir()` 强制限制在 `logs/` 目录下（越界回退 `logs/sync`）。单次写入超 `log_max_size_bytes` 或写入异常向 `stderr` 输出短告警并丢弃该条（不自动分片）；Windows 打开句柄均允许共享删除 |

### 子系统输出、等级分工与脱敏规则

- **文件归属与控制台**：`app.log` 与同步任务日志默认同时输出控制台（fnOS 禁用 QLogger 控制台输出）；`115.log`、`openList.log`、`tmdb.log`、`baidupan.log` 默认仅写各自日志文件；格式串勿手写 `[INFO]`/`[ERROR]`（由 `QLogger` 统一加前缀）；`backend/assets/emby302.yaml` 默认 `disable-color: true`。
- **等级分工原则**：
  - `INFO`：关键状态迁移、汇总数量（如名称转换汇总、115 首次取链／失效刷新／副本发布集中输出一次原链接与直链、Emby/飞牛播放命中缓存、预加载开关变更与实际写入成功“预加载完成”）。
  - `DEBUG`：逐文件本地对比／`SyncFileCache` 详情、缓存命中／HEAD 开始、媒体库状态轮询、预加载跳过／冷却／重试细节、剧集删除缓冲过程及 SDK 完整请求／响应体。
  - `WARN` / `ERROR`：撞名保留、代理／证书热重载降级、预加载风控冷却、`Emby 删除诊断` 记 `WARN`；`115 删除诊断`、DB／授权无法继续与后台自身故障记 `ERROR`。
- **强脱敏契约（`internal/logging` + `internal/validation/proxy_redact.go`）**：
  - **常规与 JSON 脱敏**：写入前统一遮蔽 `api_key`、Token、Cookie、密码、STS secret、URL userinfo 与历史兼容字段 `AccessKeySecrett` 为 `******`（先快速预筛无候选词直出；传入显式秘密值 ≥6 Unicode 字符时在 JSON 字符串完整转义单元及普通文本内遮蔽）。HTTP(S) 错误中 URL 折叠为来源；115/OpenList SDK 普通 `DEBUG` 例外保留签名直链查询参数（如 `t/u/c/f`、`raw_url/sign`），账号凭据仍严格遮蔽（不可公开分享 DEBUG 日志）。
  - **代理 URL 必须用 `validation` 脱敏**：禁止调用 stdlib `url.URL.Redacted()`（其不遮用户名且对 `socks5:user:pw@host:port` 等 opaque URL 完全失效）或外抛裸 `url.Error`（含原始 URL）。须统一使用 `validation.RedactProxyURL`、`validation.RedactParsedProxyURL` 与 `validation.ProxyParseError`；`GET /api/setting/notification/channels/telegram/{id}` 等含 `proxy_url` 的响应同样强制脱敏。
  - **调试环境变量与恢复隔离**：`QMS_UNSAFE_SENSITIVE_LOG=1` 仅跳过敏感 DEBUG 正文脱敏，**绝不**解除普通 `INFO`/`ERROR`、播放／预加载及恢复新密码的脱敏保护；管理员恢复新密码仅交付终端／弹窗，绝不入应用日志。

## 第三方密钥与本机敏感数据

- **第三方 API 密钥优先级**：`FANART_API_KEY`、`TMDB_API_KEY`、`TMDB_ACCESS_TOKEN` 与 `SC_API_KEY`（用于 AI 默认测试，非 Server酱 `SCKEY`）遵循 **Web UI（DB）> `config/.env` > 进程环境变量 > ldflags**。
- **OAuth 中转与百度默认 AppID 覆盖**：`OAUTH_RELAY_ENCRYPTION_KEY` 由 `config/.env` / 环境变量覆盖 `main.OAuthRelayEncryptionKey`；`AUTH_SERVER`（默认 `https://api.mqfamily.top`）、`NEW_AUTH_SERVER`（默认 `https://oauth.qmediasync.cn`）与 `BAIDUPAN_APP_ID`（默认 `QMediaSync`）已移出 DB 与 YAML，按 **`config/.env` > 进程环境变量 > 内置默认值** 解析（留空回退默认，修改需重启）。
- **`.env` 与本机加密密钥**：`helpers.ResolveConfigFilePath(".env")` 按 `ConfigDir` 优先、`RootDir/config` 回退加载（在确定 `ConfigDir` 后执行）。`config/encryption.key` 首次启动按实例随机生成保护 TOTP 等敏感数据；`jwtSecret` 为空或为旧默认值时自动生成 32 字节随机串回写 YAML。数据库 ZIP 不打包配置文件与 `encryption.key`，迁移须随库完整拷贝原 `config/`（见 [数据库运维](database.md#备份)）。

## 不变量

- 最小引导 `config/config.yaml` 仅承载启动必需项并严格拒绝重复 YAML 键；全部业务配置经数据库 `/api/setting/*` 6 域热生效且保存写库提交后必须完成内部快照发布与本地应用。
- `outbound_proxy_url` 仅作用于 GitHub 更新、TMDB/Fanart、AI 与通知渠道；115／百度网盘／OpenList 及其 OAuth 刷新和网盘元数据下载必须保持直连且显式 `Proxy: nil` 隔离环境变量；自定义镜像与已配代理不可达时严禁静默降级直连。
- `.env` 与 TLS `server.crt`/`server.key` 必须遵守 `ConfigDir` 优先、`RootDir/config` 回退且证书私钥绝不跨目录混配；`CertReloader` 重载损坏或半写入 PEM 时必须保留上一份有效证书。
- 日志与代理 URL 必须统一走 `internal/logging` 与 `internal/validation` 强脱敏（禁用裸 `url.URL.Redacted()` 或裸 `url.Error` 外抛）；`QMS_UNSAFE_SENSITIVE_LOG=1` 绝不解除 `INFO`/`ERROR`、播放预加载与管理员恢复密码的脱敏保护。

## 验证方式

- 按 [验证说明](../engineering/verification.md) 运行配置、证书重载、脱敏日志、GitHub 通道与代理测试：`(cd backend && go test -race ./internal/helpers ./internal/config/... ./internal/logging/... ./internal/validation ./internal/proxy/http ./internal/updater/github)`；涉及设置控制器与前端表单时同步运行对应 `./internal/web/...` 与前端 Vitest／Lint 检查。
