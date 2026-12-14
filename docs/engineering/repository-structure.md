# 项目结构

> 职责：说明 QMediaSync 仓库顶层目录、后端分层目录布局、前端源码与测试结构与构建产物职责。
>
> 权威范围：本文档维护仓库目录映射；包级开发规范见 [后端开发约定](backend-development.md) 与 [前端开发约定](frontend-development.md#目录与类型归属)，局部约束见目录内 `README.md`。
>
> 修改时机：新增、删除或迁移后端顶层目录、前端源码/测试目录、打包目录或构建产物路径时必须更新本文档。
>
> 相关代码：`backend/`、`frontend/`、`packaging/`、`docker/`、`scripts/`、`.github/`。

## 仓库目录树

```text
qmediasync/
├── backend/
│   ├── main.go                       # 薄入口、构建变量与嵌入资源声明
│   ├── assets/                       # 默认配置模板、首次配置向导（db_config.html）与图标
│   ├── rsrc_windows_*.syso           # Windows 资源（属于根 main 包）
│   ├── go.mod / go.sum
│   ├── internal/                     # 26 个生产顶层目录（严格 L0 → L13 单向无环）+ perftest/（仅 //go:build perf）
│   │   ├── app/                      # [L13] 启动装配、跨层回调注入（bootstrap.go）、路由与停服控制
│   │   ├── web/                      # [L12] controllers/（HTTP/SSE 入口）、dashboard/（首页只读聚合服务）、requests/（DTO 校验）
│   │   ├── backup/                   # [L11] 逻辑备份导出、预检、跨引擎恢复与停服编排
│   │   ├── scheduler/                # [L10] cron/、directoryops/、taskcontrol/、telegram/
│   │   ├── scrape/                   # [L9]  刮削编排与 scan/、rename/、config/
│   │   ├── proxy/                    # [L8]  http/（TLS 热重载）、playback/（直链与预加载）、emby302/、fnos/
│   │   ├── strm/                     # [L8]  config/（聚合保存）、sync/（STRM 核心生成）、upload/（目录监控上传）
│   │   ├── httpapi/                  # [L7]  统一 JSON 包络、纯标准库 SSE 写出、ClientIP/CIDR 与诊断
│   │   ├── transfer/                 # [L7]  泛型有界上传/下载队列与执行器
│   │   ├── config/                   # [L6]  runtime/（运行态原子快照）、settings/（配置热生效编排）
│   │   ├── medialibrary/             # [L6]  client/（Emby/Jellyfin 原生协议）、emby/（同步/快照/删除/通知）
│   │   ├── cloud/                    # [L5]  v115/{auth,openapi}、baidupan/、openlist/、clients/、browser/
│   │   ├── database/                 # [L5]  cleanup/（历史清理）、migration/（迁移与结构修复）
│   │   ├── models/                   # [L4]  纯持久化 GORM 实体与基础查询（仅依赖 L0–L3）
│   │   ├── notification/             # [L3]  root（校验/类型）、config/（配置事务）、manager/（渠道调度）
│   │   ├── providers/                # [L3]  ai/（4 协议识别）、tmdb/、fanart/
│   │   ├── updater/                  # [L3]  root（Ed25519 在线更新）、github/（4 级镜像通道管理）
│   │   ├── cloudkit/                 # [L2]  共享 net/http 客户端/重试与通用网盘值类型 types/
│   │   ├── db/                       # [L2]  连接池、固定容量内存缓存、维护门禁、database/（pgx）、sqlite/（modernc）
│   │   ├── helpers/                  # [L1]  引导配置、路径/加密/脱敏与跨平台重启辅助
│   │   ├── mediautil/                # [L1]  NFO 解码与直连 ffprobe 元数据提取
│   │   ├── logging/                  # [L0]  脱敏/轮转/归档日志核心与 stream/（fsnotify 日志流）
│   │   ├── platform/                 # [L0]  跨平台 OS/托盘/文件锁封装与 testfs/ 测试夹具
│   │   ├── realtime/                 # [L0]  进程内全局 SSE 事件总线与任务状态流
│   │   ├── syncscope/                # [L0]  零依赖路径/账号并发范围锁
│   │   ├── validation/               # [L0]  无状态跨模块输入校验规则与共享夹具 testdata/
│   │   └── perftest/                 # [perf] 仅 //go:build perf 压测指标收集与 perfdb/ 数据库夹具（不参与生产构建）
│   ├── tools/
│   │   └── release-sign/             # Ed25519 公钥派生与校验和签名辅助工具
│   └── web_statics/                  # 运行时 Web UI 静态资源（生成且忽略）
├── frontend/
│   ├── src/
│   │   ├── main.ts / App.vue         # 启动 bootstrap、外观初始化、KeepAlive 壳与全局弹窗懒挂载
│   │   ├── views/                    # 28 个路由直达页 + 9 个嵌入 Tab 面板（views/<domain>/tabs/）
│   │   │   ├── accounts/             # 网盘账号管理
│   │   │   ├── auth/                 # 登录与首次管理员设置
│   │   │   ├── backup/               # 备份设置、备份记录、备份恢复与数据库修复
│   │   │   ├── dashboard/            # 控制台首页
│   │   │   ├── files/                # 网盘文件管理
│   │   │   ├── queues/               # 上传队列与下载队列
│   │   │   ├── scrape/               # 刮削目录、记录、分类策略、设置（tabs/: AI / TMDB）
│   │   │   ├── settings/             # 账号安全/媒体库/并发限流/通知/系统运维/更新（tabs/: 7 个子面板）
│   │   │   └── sync/                 # 同步目录、同步记录、任务详情、目录监控与 STRM 设置
│   │   ├── components/               # shell/、common/ 共享原语与各领域组件
│   │   ├── api/ / http/              # 领域接口封装与唯一 Axios 客户端/包络解析
│   │   ├── composables/ / stores/    # 组合式状态与 auth/backup/pageState Store
│   │   ├── types/ / constants/       # 跨层领域类型与常量（http.ts、validation.ts）
│   │   ├── router/ / theme/          # 路由表/同步懒加载壳与 4 主题/自定义 CSS 安全引擎
│   │   └── utils/ / assets/          # 通用工具（局部见 utils/README.md）与 Design Token/主题样式
│   ├── test/                         # components/、composables/、stores/、utils/、unit/、router/、regression/、support/
│   └── dist/                         # 前端生产构建输出（生成且忽略）
├── packaging/fnos/                   # 飞牛 FPK 模板、双架构声明与生命周期脚本（见 packaging/fnos/README.md）
├── docker/                           # Dockerfile、容器入口与更新脚本
├── scripts/                          # perf/ 压测调度脚本、release/、install/ 脚本与 tests/ 单元测试
├── docs/                             # 维护者权威文档（索引：docs/README.md）
├── wiki/                             # 面向用户的手册源文件（发布同步至 GitHub Wiki）
└── .github/                          # CI、Beta/正式发布与 Wiki 同步工作流
```

> 完整单向无环分层拓扑约束、`.gitignore` 放行规则与 Go 编码规范见 [后端开发约定](backend-development.md#分层架构与依赖边界)。

- **构建与运行产物**：`frontend/dist` 为前端构建输出，发布与容器构建将其复制为 `backend/web_statics` 供后端嵌入或运行时挂载；`config/`、`data/`、`logs/`、`backend/config/`、`backend/update/` 属于运行时目录，均不纳入源码。
- **局部 README**：`backend/internal/medialibrary/client/README.md`、`backend/internal/web/controllers/testdata/emby-webhook/README.md`、`frontend/src/utils/README.md`、`packaging/fnos/README.md`、`scripts/perf/README.md` 维护对应目录的局部约定。

## 原项目地址

本仓库基于以下原项目合并修改而来：

- 后端：[qicfan/qmediasync](https://github.com/qicfan/qmediasync)
- 前端：[qicfan/q115-strm-frontend](https://github.com/qicfan/q115-strm-frontend)
- Wiki：[qicfan/qmediasync/wiki](https://github.com/qicfan/qmediasync/wiki)
