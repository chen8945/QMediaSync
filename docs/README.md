# 文档索引

本目录存放面向维护者和 AI 的正式文档。先按改动职责或高频专题定位唯一权威文档，再阅读相关实现、调用方和测试。

正式文档优先记录稳定概念、边界、流程、表格和路径；具体实现以源码和对应链接为准。AI 协作导航见 [AI 编码助手工作说明](engineering/ai-assistant.md)，文档分层、去重与迁移规则见 [文档治理](engineering/documentation-governance.md)。

## 按专题速查唯一权威文档

遵循“一题一主文档”原则，高频专题直达唯一权威位置：

| 专题 / 高频关键词 | 唯一权威文档 | 覆盖边界 |
| --- | --- | --- |
| AI 协作入口与改动导航 | [AI 编码助手工作说明](engineering/ai-assistant.md) | 硬规则、改动范围到权威文档映射、验证入口 |
| 认证、Cookie/CSRF、API Key 分层、**可信代理**（`trusted_proxies`）、TOTP、`/proxy-115` 票据与下载权限 | [认证与浏览器会话](architecture/authentication-sessions.md) | 安全模型与 [可信来源、可信代理与下载代理](architecture/authentication-sessions.md#可信来源可信代理与下载代理)；反代部署见 [反向代理与 SSE](operations/reverse-proxy.md) |
| SSE 全局事件、日志流（`file_id + cursor`）、任务流回放与 `fsnotify` tailer | [实时事件（SSE）](architecture/realtime-events.md) | SSE 协议、断线补读与 5s 降级；代理防缓冲见 [反向代理与 SSE](operations/reverse-proxy.md) |
| 泛型上传/下载队列（`transfer.Queue[T]`）、115 OSS 分片续传、**目录监控上传**、STRM 双管道与源文件清理 | [上传和 STRM 后处理流程](architecture/upload-and-strm-processing.md) | [目录监控上传](architecture/upload-and-strm-processing.md#目录监控上传) 运行态与 STRM 文件生成；队列机器值见 [任务来源枚举](reference/task-sources.md) |
| `DirectLinkService` 直链解析、Emby 302 缓存、**STRM 预加载**与 **115 多端播放**副本隔离 | [播放直链、预加载与多端隔离](architecture/playback-and-preload.md) | [STRM 播放链接预加载](architecture/playback-and-preload.md#strm-播放链接预加载) 预算/UA 隔离与 [115 多端播放链路](architecture/playback-and-preload.md#115-多端播放链路) |
| 同步目录 Cron、按来源队列、`sync` 记录、扫描完整性、后台账本、`syncscope` 锁与 Telegram 批次 | [STRM 同步调度与任务记录](architecture/sync-orchestration.md) | 完整同步编排；目录管理接口见 [同步目录与目录监控 API](reference/sync-path-api.md) |
| Emby / Jellyfin 独立配置、分离式快照、刷新（链路 A）、条目同步（链路 B）、Webhook 与联动删除 | [媒体库同步](architecture/emby-library-sync.md) | 双端媒体服务器隔离、外部 STRM 路径推导与删盘授权边界 |
| Go 编码规范、`errors.AsType[T]`、**后端单向无环分层架构（DAG 零环）**与 `.gitignore` 源码放行 | [后端开发约定](engineering/backend-development.md) | [分层架构与依赖边界](engineering/backend-development.md#分层架构与依赖边界)；全仓目录树见 [项目结构](engineering/repository-structure.md) |
| Vue 3 目录归属、ESLint 6 条门禁、KeepAlive 5 页、HTTP/SSE 与状态不变量 | [前端开发约定](engineering/frontend-development.md) | [架构门禁与工程准则](engineering/frontend-development.md#架构门禁与工程准则) 及浏览器态生命周期 |
| UI 规范、去 AI 味、组件选型、细节打磨、6 主题与强调色、自定义 CSS 护栏、`.qms-*` 地标 | [前端 UI 与交互规范](engineering/ui-guidelines.md) | [设计定位与性能红线](engineering/ui-guidelines.md#设计定位与性能红线) 与 [主题与自定义 CSS 安全护栏](engineering/ui-guidelines.md#主题与自定义-css-安全护栏) |
| Request DTO、`Validate()`、零 `binding:`、URL/Cron 边界与 **STRM 正则预检**共享夹具 | [请求校验约定](engineering/request-validation.md) | 输入校验分层、错误投影与 [STRM 正则预检](engineering/request-validation.md#strm-正则预检) |
| 分层最小验证、Go `-race`/PG 集成、Vitest/`check:build`、跨平台夹具与 CI 门禁对照 | [验证说明](engineering/verification.md) | 改动范围到最小验证命令与 [文档验证](engineering/verification.md#文档验证) |
| 引导 YAML、`/api/setting/*` 6 域热生效、`CertReloader`、**GitHub 4 级镜像**、**AI 多协议**、Emby 302 参数与脱敏日志 | [配置、密钥与日志](operations/configuration.md) | [出站代理与 GitHub 更新镜像](operations/configuration.md#出站代理与-github-更新镜像)、[刮削服务配置](operations/configuration.md#刮削服务配置)（**AI 多协议**）与 [TLS 证书热重载](operations/configuration.md#已有-https-监听的-tls-证书热重载) |
| Docker/二进制/systemd/FPK 部署、在线更新运行态、恢复重启交接与离线管理员恢复 | [部署与持久化](operations/deployment.md) | [在线更新运行态](operations/deployment.md#在线更新运行态唯一权威契约) 与 [管理员恢复](operations/deployment.md#管理员恢复) |
| SQLite/PG 引擎门禁、修复、清库（`delete-all-table`）、**历史留存清理**与逻辑备份恢复 | [数据库运维](operations/database.md) | [历史数据自动留存与手动清理](operations/database.md#历史数据自动留存与手动清理) 与备份维护门禁 |
| 54 张持久化表结构、索引、UTC Unix 毫秒时间策略、枚举、`v66–v75` 备份格式与 `v35 → v75` 迁移历史 | [数据库 schema 与迁移](reference/database-schema.md) | 持久化 schema 与版本演进唯一参考 |
| 飞牛影视反代固定端口（`9005`/`9006`）、路径映射、接管/回退与时长校正 | [飞牛影视反代运维](operations/fnos-proxy.md) | 部署/端口/映射运维；接口、接管判定与来源缓存见 [飞牛影视反代 API](reference/fnos-proxy-api.md) |
| CI/Beta/Feature/Release 流水线、`git-cliff`、`release.sh`、Ed25519 签名与双架构 FPK | [发布流程](operations/release.md) | CI 构建发布与签名密钥配置；Wiki 发布映射见 [Wiki 用户手册维护](engineering/wiki-maintenance.md) |
| 自有 JSON `APIResponse[T]`、HTTP 状态与机器错误码、诊断关联与前端解包 | [API 响应与请求错误](reference/api-response.md) | 公共响应契约与错误分类 |
| 115 更换授权会话、QR/OAuth 传递、115/百度旋转令牌刷新判死与 OpenList 回写 | [账号授权与更换](reference/account-authorization.md) | 云盘账号授权、原子落库与待写补传 |
| 同步目录聚合、`directory_upload`（`/api/directory-uploads*`）与后台目录操作；外部 STRM Webhook | [同步目录与目录监控 API](reference/sync-path-api.md) | 同步/监控/目录操作 HTTP 契约；6 个规范 Webhook 见 [STRM Webhook 与任务查询](reference/strm-webhook.md) |
| 刮削命名模板渲染/回退、三层路径安全、「其他」类型 NFO 解析；任务 `source`/`task_type` 枚举 | [刮削命名模板与其他类型 NFO 契约](reference/scrape-rename-templates.md) | 模板渲染与 NFO 契约；下载/上传/同步/STRM 机器值见 [任务来源枚举](reference/task-sources.md) |

## 架构契约

- [认证与浏览器会话](architecture/authentication-sessions.md)：首次管理员、本地管理员恢复、TOTP 两步验证、浏览器 Cookie/CSRF、API Key 与 83 条高危路由分层、可信来源与可信代理（`trusted_proxies`）、`/proxy-115` 不透明票据、Emby 302 fail-closed 鉴权及下载权限边界。
- [实时事件（SSE）](architecture/realtime-events.md)：`/api/events/stream`、通用日志（`file_id + cursor`）与同步任务详情流（`stream_epoch:sequence`）的 SSE 协议、快照回放、`2s` 落盘窗口、5s 降级边界及 `fsnotify` 日志 tailer。
- [上传和 STRM 后处理流程](architecture/upload-and-strm-processing.md)：泛型有界上传／下载队列（`transfer.Queue[T]`）、115 秒传等待与 OSS 分片双层断点续传、目录监控上传（`115`/`baidupan`/`openlist` 绑定与独立模式）、STRM 纯核心双管道生成及源文件安全清理。
- [播放直链、预加载与多端隔离](architecture/playback-and-preload.md)：进程内 `DirectLinkService` 直链解析、Emby 302 播放缓存与 HEAD 检查、统一 STRM 播放链接预加载（触发信号、60s 关联、预算冷却与 72h UA 映射）及 115 `/多端播放` 副本隔离与回收站维护。
- [STRM 同步调度与任务记录](architecture/sync-orchestration.md)：跨层强类型回调、保存型与临时同步触发、Cron 互斥、按 `(SourceType, AccountId)` 来源队列、`sync` 记录与扫描完整性保护、后台文件台账、`syncscope` 范围锁及 Telegram/HTTP 命令批次。
- [媒体库同步](architecture/emby-library-sync.md)：Emby 与 Jellyfin 独立配置隔离、分离式快照管线、刷新协调器（链路 A）、条目同步与身份快照（链路 B）、Webhook 持久处理、外部 STRM 路径推导及基于历史证据的联动删除边界。

## 工程维护

- [AI 编码助手工作说明](engineering/ai-assistant.md)：完整 AI 协作与解耦原则、后端单向无环分层架构与前端门禁入口、改动范围到权威文档导航及验证入口。
- [文档治理](engineering/documentation-governance.md)：正式文档分层职责、防反弹红线、唯一权威去重原则、元信息模板及迁移维护流程。
- [Wiki 用户手册维护](engineering/wiki-maintenance.md)：主仓库权威文档与 `wiki/` 用户手册页面的来源映射、编写准则及 `main` 分支自动同步发布契约。
- [后端开发约定](engineering/backend-development.md)：Go 1.27.3 编码规范、`errors.AsType[T]`、`goimports -local qmediasync`、并发短锁与脱敏日志、`httpapi` 输出契约、后端单向无环分层架构（DAG 零环）及 `.gitignore` 源码放行红线。
- [前端开发约定](engineering/frontend-development.md)：Vue 3 目录与类型归属（28 路由页 + 9 嵌入 Tab）、ESLint 6 条架构门禁、唯一 Axios 客户端与作用域反馈、`KeepAlive` 5 页缓存及组件状态不变量。
- [前端 UI 与交互规范](engineering/ui-guidelines.md)：Apple HIG Craft 视觉底线、去 AI 味审美约束、常见组件选型边界、低开销细节打磨、6 套内置主题与独立强调色、自定义 CSS 6 道安全护栏与公共 `.qms-*` 地标约定。
- [项目结构](engineering/repository-structure.md)：仓库顶层目录、后端分层目录快照、前端源码与测试结构、构建与运行时产物职责及局部 `README.md` 索引。
- [开发调试](engineering/local-development.md)：本地前后端开发服务启动、Vite 同源 `/api` 与跨源调试配置、生产构建及退出方式。
- [请求校验约定](engineering/request-validation.md)：通用纯校验（`internal/validation`）、Request DTO 与控制器零 `binding:` 分层、URL/Cron 边界、错误码投影及前后端共享 STRM 正则预检夹具。
- [注释规范](engineering/comment-guidelines.md)：Go、Vue/TypeScript 与验证代码的中文注释原则、信息密度及安全脱敏约束。
- [验证说明](engineering/verification.md)：分层最小验证原则、改动范围到最小命令速查表、跨平台夹具 4 条黄金规则及 `.github/workflows/ci.yaml` 门禁对照。

## 运行维护

- [部署与持久化](operations/deployment.md)：Docker、发布二进制／systemd 与飞牛 FPK 部署边界、默认端口、在线更新运行态（Windows/Docker/systemd 与 Ed25519 验签）、首次配置／恢复后重启交接及离线管理员恢复命令。
- [配置、密钥与日志](operations/configuration.md)：最小引导 `config/config.yaml`、`/api/setting/*` 6 域热生效总表、`CertReloader` TLS 证书热重载、GitHub 4 级更新镜像、AI 多协议、Emby 302 运行参数、日志轮转与强脱敏及第三方密钥优先级。
- [反向代理与 SSE](operations/reverse-proxy.md)：管理站同源部署、三条 SSE 路由无缓冲代理、浏览器侧 HTTP/2、NGINX/Caddy 转发头与 `trusted_proxies` 配合及 `REQUEST_ORIGIN_INVALID` 排因边界。
- [飞牛影视反代运维](operations/fnos-proxy.md)：飞牛影视反代固定端口（`9005`/`9006`）、配置热应用与重建边界、`fnos_root → local_root` 路径映射、容器端口／外部独立反代约束及来源缓存与备份边界。
- [数据库运维](operations/database.md)：SQLite（`modernc.org/sqlite`）与 PostgreSQL（`pgx`）引擎门禁、旧内嵌数据库拒绝边界、结构修复、`delete-all-table` 清库、5 类历史数据自动留存清理及逻辑备份恢复。
- [发布流程](operations/release.md)：`ci.yaml`、`beta.yaml`、`feature.yaml`、`release.yaml` 与 `wiki.yaml` 流水线、工具链基线、`git-cliff` 与 `release.sh` 本地发版、Ed25519 发布签名密钥配置及双架构 FPK 打包。

## 参考资料

- [API 响应与请求错误](reference/api-response.md)：自有普通 JSON API `APIResponse[T]` 包络、HTTP 状态与机器错误分类、`/api/setting/*` 6 域契约收口、`/request-errors/*` 诊断关联及前端分层解包。
- [数据库 schema 与迁移](reference/database-schema.md)：全量 54 张持久化表结构、索引、UTC Unix 毫秒 `int64` 时间策略、稳定存储枚举、`v66–v75` 逻辑备份数据契约及 `v35 → v75` 重点迁移历史。
- [刮削命名模板与其他类型 NFO 契约](reference/scrape-rename-templates.md)：旧语法与 Pongo2 v6 模板渲染、空值回退、三层路径安全、NFO `dateadded` 格式及「其他」类型仅整理 NFO 解析契约。
- [账号授权与更换](reference/account-authorization.md)：115 更换授权短时会话、QR/OAuth 传递与原子落库、115/百度旋转令牌定时刷新判死与内存待写补传及 OpenList 登录与 Token 回写契约。
- [同步目录与目录监控 API](reference/sync-path-api.md)：同步目录聚合保存／删除、关联刮削目录、列表动态 `next_run_at` 与刮削聚合统计、首页只读聚合 `GET /api/dashboard/summary`、独立目录监控 `/api/directory-uploads*` 9 个规范端点、原子幂等及后台目录操作异步契约。
- [STRM Webhook 与任务查询](reference/strm-webhook.md)：外部程序通过 6 个规范路由提交、查询和取消 STRM 任务的 API、请求字段、批量 `200` 项上限、`Idempotency-Key` 哈希及逐项 `422` 响应契约。
- [飞牛影视反代 API](reference/fnos-proxy-api.md)：`/api/setting/fnos-proxy` 字段与运行状态、Emby 兼容与飞牛 0.9.8 原生网页播放接管／回退、兼容条目时长校正、预加载观察与来源缓存契约。
- [任务来源枚举](reference/task-sources.md)：下载、上传、同步队列与 `strm_generation_tasks` 的稳定机器值、前端展示映射及 `v43/v60` 迁移边界。
- [完整配置示例](examples/config.yaml)：`config/config.yaml` 的最小引导配置项和注释（业务、代理及日志策略见数据库与网页设置）。
- [变更日志](../CHANGELOG.md)：历史版本的功能、修复和性能变更。

## 代码内文档

- [媒体服务器客户端](../backend/internal/medialibrary/client/README.md)：`embyclientrestgo` 原生 Emby/Jellyfin 客户端连接、产品探测、分页完整性与提取校验约定。
- [Emby Webhook 捕获夹具](../backend/internal/web/controllers/testdata/emby-webhook/README.md)：脱敏抓包 Webhook 夹具的来源、保留语义与校验说明。
- [工具函数目录](../frontend/src/utils/README.md)：`frontend/src/utils` 下跨组件复用工具的功能、SSE/队列/正则辅助与兼容规则说明。
- [fnOS 原生包](../packaging/fnos/README.md)：飞牛 FPK 双架构模板、生命周期脚本控制锁、共享 `config/` 边界与本地隔离测试入口。
- [性能测试调度器](../scripts/perf/README.md)：`scripts/perf/run_perf.py` 统一调度 27 个 `//go:build perf` 压测场景与 `microbench` 微基准的参数、套件、输出汇总与安全隔离说明。
