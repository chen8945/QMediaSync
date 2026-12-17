# Wiki 用户手册维护

> 职责：维护主仓库权威资料与 `wiki/` 用户手册页面的来源映射、编写准则及同步发布契约。
>
> 权威范围：本文档唯一维护 Wiki 来源映射与编写发布规范；具体业务行为仍以对应权威文档与源码为准。
>
> 修改时机：新增、改名或合并 Wiki 页面，调整用户可见操作入口、默认值、安装与恢复流程，或修改同步来源路径时必须更新本文档。
>
> 相关入口：`docs/README.md`、`wiki/Home.md`、`wiki/_Sidebar.md`、`.github/workflows/wiki.yaml`。

## 读者定位与编辑边界

- 主仓库 `docs/` 面向维护者与 AI，记录架构契约、源码边界与验证入口；`wiki/` 面向用户，应确保用户无需跳转开发文档即可在 Wiki 内独立完成安装、配置、使用与排障。
- Wiki 可依据权威文档完整说明字段含义、默认值、步骤与后果，必要外链仅指向第三方官方文档或下载页；**严禁在 Wiki 正文写维护者源码路径、验证命令或隐藏映射注释**（来源映射集中维护在下表）。
- **排障分工**：新写“为什么…… / 没有变化 / 收不到”等症状类排障写入 `wiki/常见问题.md`，与具体功能强绑定的检查表留在对应专题页，同一段排障内容只维护一处并用页面链接互相引用。

## 页面与来源

| Wiki 文件 | 权威资料与实现入口 | 需要同步的内容 |
| --- | --- | --- |
| `Home.md`、`快速开始.md`、`_Sidebar.md` | [部署](../operations/deployment.md)、[同步调度](../architecture/sync-orchestration.md)、[Emby 同步](../architecture/emby-library-sync.md)、[前端路由](../../frontend/src/router/index.ts) | 支持范围、首次使用顺序、页面入口与导航 |
| `Docker安装.md` | [部署](../operations/deployment.md)、[配置](../operations/configuration.md)、[容器脚本](../../docker/) | 镜像、挂载、数据库网络、运行身份、初始化 |
| `Linux-安装使用.md` | [部署](../operations/deployment.md)、[发布](../operations/release.md)、[安装脚本](../../scripts/install/) | 发布包目录、启动、systemd、自启、日志 |
| `Windows-安装使用.md` | [部署](../operations/deployment.md)、[发布](../operations/release.md)、[程序入口](../../backend/main.go)、[重启实现](../../backend/internal/helpers/restart.go) | 架构选择、解压运行、托盘、首次配置后重启与初始化码 |
| `飞牛安装.md` | [部署](../operations/deployment.md)、[配置](../operations/configuration.md)、[发布](../operations/release.md)、[fnOS 模板](../../packaging/fnos/)、[程序入口](../../backend/main.go) | FPK 架构与附件名、网页数据库配置、自动启动与初始化码、目录授权、保留数据重装与手动重启边界 |
| `数据库的选择.md` | [数据库运维](../operations/database.md)、[数据库实现](../../backend/internal/db/) | SQLite / PostgreSQL 的适用条件与切换方式 |
| `配置文件.md` | [配置](../operations/configuration.md)、[示例](../examples/config.yaml)、[加载实现](../../backend/internal/helpers/config.go) | 文件与网页设置的分工、实际生效值、端口与密钥 |
| `备份与恢复.md` | [数据库运维](../operations/database.md)、[schema 与备份格式](../reference/database-schema.md)、[备份实现](../../backend/internal/backup/) | 备份范围、保留策略、跨引擎恢复、密钥、维护状态与重启 |
| `管理员与密码恢复.md` | [认证会话](../architecture/authentication-sessions.md)、[管理员恢复](../operations/deployment.md#管理员恢复)、[恢复脚本](../../scripts/recover-admin.sh) | 初始化、密码与两步验证、恢复命令及影响 |
| `更新与旧版迁移.md` | [部署](../operations/deployment.md)、[旧内嵌数据库](../operations/database.md#旧内嵌数据库)、[发布](../operations/release.md) | 各部署方式更新、fnOS 应用中心与手动 FPK、校验文件用途、版本兼容、旧库迁出与回退准备 |
| `反向代理配置.md` | [反向代理](../operations/reverse-proxy.md)、[认证会话](../architecture/authentication-sessions.md) | NGINX / Caddy、HTTPS、可信来源、SSE、转发与验证 |
| `账号管理.md` | [账号授权与更换](../reference/account-authorization.md)、[认证会话](../architecture/authentication-sessions.md)、[账号页面](../../frontend/src/views/accounts/AppCloudAccounts.vue) | 添加账号、授权失效、重新授权与更换账号的区别 |
| `生成-STRM.md` | [同步调度](../architecture/sync-orchestration.md)、[同步目录 API](../reference/sync-path-api.md)、[配置](../operations/configuration.md)、[上传与 STRM](../architecture/upload-and-strm-processing.md)、[播放与预加载](../architecture/playback-and-preload.md) | 来源差异、路径、全量 / 增量、定时、过滤、关联刮削；预加载开关、触发时机与支持范围 |
| `目录监控上传.md` | [上传与 STRM](../architecture/upload-and-strm-processing.md)、[同步目录 API](../reference/sync-path-api.md)、[目录监控实现](../../backend/internal/strm/upload/) | 支持来源、监控规则、上传后生成、同名处理与源文件清理 |
| `STRM-Webhook.md` | [STRM Webhook](../reference/strm-webhook.md)、[上传与 STRM](../architecture/upload-and-strm-processing.md)、[认证会话](../architecture/authentication-sessions.md) | 入口、API Key、请求示例、路径、幂等、异步结果与错误处理 |
| `任务与通知.md` | [任务来源](../reference/task-sources.md)、[同步调度](../architecture/sync-orchestration.md)、[上传与 STRM](../architecture/upload-and-strm-processing.md)、[通知实现](../../backend/internal/notification/manager/) | 任务状态、生成与后台处理、队列操作、通知渠道及规则、保存后警告 |
| `刮削指南.md` | [模板与 NFO](../reference/scrape-rename-templates.md)、[同步调度](../architecture/sync-orchestration.md)、[刮削实现](../../backend/internal/scrape/) | 模式、目录、定时、线程、重新识别与重新整理 |
| `整理文件（夹）模板可用变量.md` | [模板与 NFO](../reference/scrape-rename-templates.md)、[模板变量实现](../../backend/internal/models/scrapemedia.go) | 可用变量、两种语法、空值、补零、转义和命名示例 |
| `Jellyfin-设置.md` | [媒体库同步](../architecture/emby-library-sync.md)、[媒体设置](../../frontend/src/components/media-library/MediaServerSettings.vue)、[Webhook 设置](../../frontend/src/components/media-library/MediaWebhookSettings.vue) | 独立连接与总开关、选库/同步、提取、官方插件通知、删除前置及无代理范围 |
| `Emby-媒体库同步.md` | [Emby 同步](../architecture/emby-library-sync.md)、[Emby 设置](../../frontend/src/components/media-library/MediaServerSettings.vue) | 扫描媒体库、条目同步、选库、定时与进度的区别 |
| `Emby-媒体信息提取.md` | [Emby 同步](../architecture/emby-library-sync.md)、[Emby 实现](../../backend/internal/medialibrary/emby/) | 手动与通知触发、API Key、插件配合与结果检查 |
| `Emby-通知配置.md` | [Emby 同步](../architecture/emby-library-sync.md)、[认证会话](../architecture/authentication-sessions.md) | Webhook 地址、鉴权、事件选择和通知转发 |
| `Emby-联动删除网盘文件.md` | [Emby 同步](../architecture/emby-library-sync.md)、[路径映射配置](../operations/configuration.md#emby-外部-strm-路径映射)、[上传与 STRM](../architecture/upload-and-strm-processing.md)、[Emby 实现](../../backend/internal/medialibrary/emby/) | 开启步骤、支持来源、STRM 存放与挂载要求、删除范围、结果查看与排障 |
| `Emby外网302.md`、`Emby-无法播放问题的排查步骤.md` | [播放与预加载](../architecture/playback-and-preload.md)、[上传与 STRM](../architecture/upload-and-strm-processing.md)、[配置](../operations/configuration.md)、[302 代理](../../backend/internal/proxy/emby302/)、[控制器](../../backend/internal/web/controllers/) | 三类地址、来源差异、代理与直链、预加载入口、客户端和网络排障 |
| `飞牛影视反代.md` | [飞牛影视反代运维](../operations/fnos-proxy.md)、[飞牛影视反代 API](../reference/fnos-proxy-api.md)、[播放与预加载](../architecture/playback-and-preload.md)、[飞牛配置页面](../../frontend/src/components/media-library/FnosProxySettings.vue)、[反代实现](../../backend/internal/proxy/fnos/) | 「飞牛影视」入口、默认关闭、保存立即应用、根目录对应、容器端口映射、恢复重启边界、共用预加载开关及限制、客户端排障 |
| `文件权限相关问题.md` | [部署](../operations/deployment.md)、[容器入口](../../docker/entrypoint.sh)、[安装脚本](../../scripts/install/)、[fnOS 模板](../../packaging/fnos/)、[目录选择器](../../frontend/src/components/files/DirectorySelector.vue) | 实际运行身份、目录读写、容器挂载、原生 fnOS 授权与 Docker 区别、密钥保护 |
| `常见问题.md` | 本表对应专题权威资料与 Wiki 操作页、[前端开发约定](frontend-development.md)、[前端 UI 与交互规范](ui-guidelines.md)、[外观引擎](../../frontend/src/theme/appearance.ts) | 按现象排查步骤、外观主题与 `?safe_theme=1` 安全恢复；专题页保留操作清单 |

## 编写规则与非必要不改原则

- **非必要不修改 Wiki**：内部实现、代码重构、错误码细分或验证记录只留 `docs/`；仅当用户操作、配置选择、界面文案、限制或恢复流程变化时才同步对应 Wiki 页。
- **操作清晰一致**：按「什么时候需要 → 准备什么 → 怎么操作 → 怎样确认成功 → 出错后怎么办」组织长流程；明确区分网盘源目录、QMediaSync 可见目录、宿主机目录与 Emby 可见目录；界面名、配置项与错误码以当前源码为准，中文与英文/数字间加空格。
- **Wiki 链接格式与文件名稳定**：编辑已有 Wiki 文件优先保留原文件名，避免破坏外部收藏链接；`wiki/` 源文件统一使用普通 Markdown 链接（例如 `[快速开始](快速开始.md)` 以单反引号包裹，避免旧式 `[[页面名]]`），便于仓内校验；发布时 Action 会去除页面链接的 `.md` 后缀，文件名保留 `.md`。
- **不作超出实现的承诺与精简原则**：不承诺“绝不会限流”“只换镜像即可迁移”等超出实现和运行环境的保证；删除无助于当前操作的防御性说明（避免反复解释“什么不能证明什么”），不以更换句式的方式保留，必要提醒直接说明应做什么及实际后果。

## 同步与自动发布契约

- 主仓库 `wiki/` 是唯一编辑来源，不得直接在 GitHub 线上编辑 Wiki（发布流程会执行 `git push -f`，线上未回收修改会被覆盖）。
- `dev` 分支不自动发布；`main` 分支变更 `wiki/**` 或 `.github/workflows/wiki.yaml` 时自动串行触发，也可在 `main` 手动触发。发布前由 CI 的 Lychee 检查 `wiki/` 链接、图片与标题锚点（本地自查按 [文档验证](verification.md#文档验证) 执行）。
- 工作流使用 `Andrew-Chen-Wang/github-wiki-action`（启用 `preprocess`、`strategy: clone`、`disable-empty-commits`）；转换发生在临时 Wiki 检出中，绝不向主仓库 `wiki/` 反向写回。发布 job 仅使用 `contents: write` 与自带 `GITHUB_TOKEN`，不配置 PAT（提交身份为 `github-actions[bot]`）；提交标题取最近一次修改 `wiki/` 的提交标题，发布后应在 GitHub Wiki 抽查首页、侧栏与页面跳转渲染结果。
