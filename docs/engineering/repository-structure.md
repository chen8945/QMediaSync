# 项目结构

> 职责：说明 QMediaSync 仓库顶层目录和构建产物的职责。
>
> 权威范围：本文档维护仓库结构；模块局部职责以代码目录内的 `README.md` 和源码为准。
>
> 修改时机：新增、删除或移动顶层目录、构建产物目录、打包目录或代码内 README 时必须更新本文档。
>
> 相关代码：`backend/`、`frontend/`、`packaging/`、`docker/`、`scripts/`、`.github/`。

```text
qmediasync/
├── backend/
│   ├── main.go                       # 薄入口、构建变量和嵌入资源声明
│   ├── assets/                       # 默认配置、首次配置向导和图标资源
│   │   ├── db_config.html           # 首次配置向导
│   │   └── emby302.yaml             # 编译嵌入的 302 默认配置
│   ├── rsrc_windows_*.syso           # Windows 资源，属于根 main 包
│   ├── go.mod
│   ├── go.sum
│   ├── internal/
│   │   ├── ai/                      # 4 协议通用 AI 识别客户端（openai_chat / openai_responses / anthropic_messages / gemini，已替换旧 internal/openai）
│   │   ├── app/                     # 启动、生命周期、跨层强类型回调注册（bootstrap.go）、路由和代理组装
│   │   ├── backup/                  # 逻辑备份导出、预检、跨引擎恢复与临时文件治理
│   │   ├── baidupan/                # 百度网盘原生客户端（基于 cloudkit）
│   │   ├── cloudkit/                # 云盘 SDK 共用的标准库 HTTP 传输、限幅与账号客户端缓存
│   │   ├── configruntime/           # 数据库热生效运行态配置的原子快照（trusted_origins/trusted_proxies/网络/高级参数）
│   │   ├── controllers/             # HTTP 绑定、DTO 校验、业务调用与结果投影（零 Gin binding: 标签）
│   │   ├── database/                # 统一数据库历史留存自动清理与手动空间整理（CleanupService）
│   │   ├── db/                      # 数据库连接池、维护门禁与 freecache 运行态缓存
│   │   │   ├── database/            # PostgreSQL pgx 连接与序列辅助
│   │   │   └── sqlite/              # 基于 modernc.org/sqlite 的纯 Go GORM SQLite 驱动封装
│   │   ├── directoryops/            # 目录写入准入、持久操作与合并应用
│   │   ├── directoryupload/         # 独立目录监控上传引擎（共享 fsnotify 多路复用、全局稳定性调度、错峰扫描）
│   │   ├── emby/                    # Emby/Jellyfin 编排解耦、分离式快照管线、双轨刷新与联动删除
│   │   ├── emby302/                 # 嵌入的 Emby 302 代理（全量配置与自定义样式/脚本热生效）
│   │   ├── fanart/                  # fanart.tv 刮削图片客户端
│   │   ├── fnosproxy/               # 飞牛影视反代、协议兼容和来源缓存
│   │   ├── github/                  # GitHub 4 级更新通道管理、探测与私有连接池回收
│   │   ├── helpers/                 # 引导配置、路径/加密/脱敏等公共辅助（已移除旧弱类型事件总线）
│   │   ├── httpapi/                 # 自有 JSON 公共响应、纯标准库 SSE 写出、ClientIP/Scheme 与失败诊断
│   │   ├── logging/                 # 日志、脱敏、文件轮转和单后台维护
│   │   ├── logstream/               # 通用与任务日志 fsnotify tailer 及停机排空管理
│   │   ├── medialibrary/
│   │   │   └── client/              # 共用传输与 Emby/Jellyfin 原生协议
│   │   ├── mediautil/               # NFO 解码、语言/国家映射与直连 ffprobe 媒体提取（零 HTTP 自环回）
│   │   ├── models/                  # GORM 实体模型、v75 迁移、数据库修复与持久化查询（零反向依赖上层）
│   │   ├── notification/            # 通知配置类型与共用纯校验
│   │   │   └── config/              # 通知配置写入、事务与应用编排
│   │   ├── notificationmanager/     # 稳定渠道、规则及通用可等待后台
│   │   ├── openlist/                # OpenList 原生客户端（基于 cloudkit）
│   │   ├── platform/                # 纯 Go 跨平台系统信息与运行时能力封装（替代 CGO/Win32 外部库）
│   │   ├── playback/                # 进程内 DirectLinkService、预加载引擎、115 多端副本与百度不透明票据
│   │   ├── proxyhttp/               # 代理连接登记、最终关闭与非 SNI 安全 TLS 证书热重载（CertReloader）
│   │   ├── realtime/                # 全局 SSE 事件分发、同步任务状态流与生命周期关闭
│   │   ├── requests/                # 全量 HTTP Request DTO 与输入校验
│   │   ├── scrape/                  # 刮削扫描、AI/TMDB 识别、重命名整理与回调解耦运行时
│   │   ├── scrapeconfig/            # 刮削保存命令、纯校验与模型转换
│   │   ├── strm/
│   │   │   ├── config/              # 同步目录聚合保存
│   │   │   └── scope/               # 共享范围协调
│   │   ├── synccron/                # 全局与目录定时调度、按来源同步队列
│   │   ├── syncstrm/                # 唯一 STRM 纯核心、StorageDriver、批量同步与多 worker 生成管道及 Webhook 服务
│   │   ├── taskcontrol/             # HTTP/Telegram 共用受理、路径查询和真实批次结果
│   │   ├── telegram/                # Bot 协议、发送快照、共享接收器及控制授权
│   │   ├── testfs/                  # 跨平台测试文件系统夹具辅助
│   │   ├── tmdb/                    # TMDB 刮削客户端
│   │   ├── transfer/                # 泛型有界传输队列 Queue[T] 及上传/下载执行器
│   │   ├── updater/                 # 在线更新、Ed25519 签名验证与安全归档解包
│   │   ├── v115/
│   │   │   ├── auth/                # 115 授权来源和会话
│   │   │   └── openapi/             # 115 API 客户端
│   │   └── validation/              # 无状态跨模块纯输入校验规则
│   ├── tools/
│   │   └── release-sign/            # 发布签名辅助工具（Ed25519 公钥派生与 checksums.txt 签名，支持加密私钥，供 CI 与本地使用）
│   └── web_statics/                  # 运行时 Web UI（生成且忽略）
├── packaging/
│   └── fnos/                        # FPK 模板、两架构资产及共享生命周期脚本
├── frontend/
│   ├── src/
│   │   ├── main.ts                  # 启动、外观初始化、认证 bootstrap 和 HTTP 注入
│   │   ├── App.vue                  # 应用主装配壳、KeepAlive 缓存上限与按需备份弹窗挂载
│   │   ├── theme/                   # 4 套内置主题注册表与自定义 CSS 安全引擎（registry / appearance）
│   │   ├── views/                   # 路由页面，按领域归组
│   │   │   ├── auth/
│   │   │   ├── dashboard/
│   │   │   ├── accounts/
│   │   │   ├── files/
│   │   │   ├── sync/
│   │   │   ├── scrape/
│   │   │   ├── queues/
│   │   │   ├── backup/
│   │   │   ├── settings/
│   │   │   └── system/
│   │   ├── components/              # 共享原语、应用壳与各领域复用子组件
│   │   │   ├── shell/               # 侧边栏、移动顶栏、安全模式逃生条（SafeThemeBanner）、SSE 状态横幅与目录后台操作跟踪
│   │   │   ├── common/              # 无业务请求/store 依赖的共享 UI 原语与通用控件
│   │   │   ├── accounts/            # 云盘账号卡片（AccountCard）与新增/编辑表单弹窗
│   │   │   ├── backup/              # 备份文件列表与按需懒挂载的全局备份/恢复进度弹窗
│   │   │   ├── files/               # 目录选择器、浏览排序、单例操作菜单与文件管理子组件
│   │   │   ├── media-library/       # Emby / Jellyfin / 飞牛影视设置面板与状态组件
│   │   │   ├── notification/        # 通知渠道表单字段与 Webhook 请求头编辑器
│   │   │   ├── queue/               # 传输队列工具栏、统计卡片与任务详情展开组件
│   │   │   ├── scrape/              # 刮削记录详情、重新识别与回滚确认弹窗
│   │   │   ├── sync/                # 双向关联目录弹窗与 STRM 正则/结果弹窗
│   │   │   └── …                    # auth、cloud-auth、dashboard、fnos-proxy、log、records、sync-task、user-settings
│   │   ├── api/                     # 领域请求、响应和 API 专用类型
│   │   ├── http/                    # 唯一客户端、认证和错误解析
│   │   ├── composables/             # 复用状态、设置脏态检测（useSettingsDirty）、生命周期、队列页编排、OAuth 与跨模块轻量总线/信号
│   │   ├── stores/                  # auth、backup 和 pageState
│   │   ├── types/                   # 账号（account.ts）、文件、备份、目录监控、授权等跨层共享类型
│   │   ├── router/                  # 路由表、历史和同步懒加载壳
│   │   ├── utils/                   # 跨组件纯工具与反馈辅助，局部入口见 utils/README.md
│   │   ├── constants/
│   │   ├── const.ts                 # SERVER_URL 等现有常量入口
│   │   └── assets/                  # Design Token（tokens.css）、内置主题样式（themes/）与公共样式
│   ├── test/                        # Vitest 行为/回归测试与构建产物分包检查（*.check.mjs）
│   └── dist/                        # 前端生产构建输出（生成且忽略）
├── docker/                          # Dockerfile、容器入口和更新脚本
├── scripts/
│   ├── release/                     # 发布、打包、changelog 及共享函数
│   ├── install/                     # Linux 裸机安装脚本
│   └── tests/                       # 脚本替身测试，不依赖真实部署
├── docs/                            # 维护者文档，索引为 docs/README.md
├── .github/                         # CI、发布工作流和 issue 表单
├── .changes/                        # 各版本的 GitHub Release 正文
└── cliff.toml                       # 从提交记录生成 changelog
```

根包向 `internal/app` 传入构建默认值和嵌入资源，应用组装调用现有业务模块；业务模块不反向依赖 app。同一供应商下的子目录仍是独立 Go 包，现有包名保留。`models`、`helpers`、`syncstrm` 等业务职责仍以当前实现为准。

普通 JSON 由 `httpapi` 统一写出，协议边界见 [公共响应契约](../reference/api-response.md)。通知配置的依赖方向为 `controllers → notification/config → models/notificationmanager`；应用服务不依赖 HTTP DTO、Gin 或包络，模型和 manager 不反向依赖 config。共用纯校验归 notification 根包，事务与后台生命周期仍由原拥有者维护。

认证/CORS、下载代理和系统入口分别位于同一 controllers 包的 `auth_middleware.go`、`download_proxy.go` 和 `system.go`；按文件职责定位，函数和路由身份保持。

fnOS 模板和生命周期脚本的局部约束见 [原生包说明](../../packaging/fnos/README.md)，二进制与前端只在临时目录组包。

前端生产构建会输出到 `frontend/dist`。发布包、Docker 镜像和运行目录仍使用 `web_statics` 作为 Web UI 静态资源目录，后端从程序根目录下的 `web_statics` 提供 Web UI。

前端页面、组件和类型的归属及引用边界见 [前端开发约定](frontend-development.md#目录与类型归属)。

`config/`、`data/`、`logs/`、`backend/config/`、`backend/update/` 和上述生成目录属于运行时、本地构建或发布产物，均不作为源码或正式文档入口。

## 原项目地址

本仓库基于以下原项目合并修改而来：

- 后端：[qicfan/qmediasync](https://github.com/qicfan/qmediasync)
- 前端：[qicfan/q115-strm-frontend](https://github.com/qicfan/q115-strm-frontend)
- Wiki：[qicfan/qmediasync/wiki](https://github.com/qicfan/qmediasync/wiki)

Telegram SDK 类型只在 `telegram` 中出现；HTTP 与 Telegram 的任务受理共用 `taskcontrol`，目录执行与结果仍归 `synccron`。`telegram` 通过注入的任务操作接口访问 `taskcontrol` 的业务数据类型，不依赖 controllers；manager 不导入 telegram、taskcontrol 或 models。app 装配具体实现，models 只对已装配通知实例应用配置。运行契约见[Telegram 通知与控制](../operations/configuration.md#telegram-通知与控制)。
