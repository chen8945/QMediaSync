# 后端开发约定

> 职责：定义 QMediaSync Go 后端的编码规范、并发与日志边界、HTTP 响应契约以及单向无环分层架构红线。
>
> 权威范围：本文档是后端代码组织、Go 语言约定与包依赖边界的唯一权威说明；接口包络见 [API 响应与请求错误](../reference/api-response.md)，输入校验见 [请求校验约定](request-validation.md)。
>
> 修改时机：调整 Go 工具链版本、编码约定、分层拓扑、跨层回调边界或 `.gitignore` 源码放行规则时必须更新本文档。
>
> 相关代码：`backend/go.mod`、`backend/main.go`、`backend/internal/`、`backend/internal/app/architecture_test.go`、`.gitignore`。

## Go 编码约定

- **工具链与模块**：Go 1.27.5（以 `backend/go.mod` 为准），模块名为 `qmediasync`，根目录为 `backend/`。
- **导入与格式**：统一使用 `goimports -local qmediasync -w` 维护 import 分组，不手工调整分组；所有源码采用纯 LF 换行。
- **命名约定**：
  - 所有 Go 标识符使用英文，导出标识符用 `PascalCase`，未导出用 `camelCase`；常见 initialism 使用 `ID`、`URL`、`API`、`HTTP`、`JSON`、`SQL`、`OAuth` 等 Go 约定形式。
  - 接口按职责命名（例如 `Reader`、`Writer`、`Driver`、`StorageDriver`），不使用 `Impl` 后缀；布尔字段优先使用自然状态名（例如 `IsRunning`、`CronEnabled`、`HasRemoteSeasonPath`）。
  - 中文只出现在注释和字符串字面量中，注释约定见 [注释规范](comment-guidelines.md)。
- **错误处理**：
  - `panic` 仅用于不可恢复的启动错误；常规数据库和业务错误按所在模块既有的返回与日志模式处理。
  - **统一使用 Go 1.27 `errors.AsType[T](err)`**：生产与测试代码禁止新增旧式 `errors.As(err, &target)`。SQLite、OSS 等错误码能力接口应显式嵌入 `error`；迁移或包装错误时检查目标类型及自定义 `As(any)` 适配，保留错误链匹配顺序、短路判断、错误码和重试语义。
- **数据模型**：
  - 新增持久化表默认嵌入 `BaseModel`，业务与审计时间戳统一使用 **UTC Unix 毫秒 `int64`**（GORM `autoCreateTime:milli` / `autoUpdateTime:milli`，全局全库 54 表 168 个时间戳列与 `notification_*` 表已统一为 UTC Unix 毫秒）；耗时字段使用 `duration_ms` / `*_duration_ms`（`int64` 毫秒），字节容量／阈值列使用 `*_bytes` / `file_size`（`int64`），跨网盘整秒时间戳对齐使用 `helpers.SameSecondUnixMilli`。外部协议与特定边界保持各自原生单位（JWT `exp` 与 Cookie `MaxAge` 为秒、OAuth `expires_in` 为秒、Emby `MinDateLastSaved` 为 RFC3339、百度增量时间为秒、本地文件防篡改 `local_mtime_ns` 为 `json:"-"` 纳秒）。
  - JSON 标签使用 `snake_case`，GORM 约束通过显式标签声明；数组字段沿用 JSON 切片与 JSON 字符串双存储模式，枚举使用 `string` 类型与常量；模型与迁移契约见 [数据库 schema 与迁移](../reference/database-schema.md)。

## 并发、上下文与脱敏日志

- **上下文与生命周期**：网络请求、长队列任务、目录浏览与外部 API 调用必须接收并响应 `context.Context` 取消；跨层生命周期与钩子装配集中在 `internal/app/bootstrap.go`，严禁低层包反向导入高层包。
- **短锁边界**：SQL 事务与内存互斥锁只保护必要的原子读取或状态切换；网络 I/O、文件传输、外部通知发送、模板渲染与耗时的格式化必须放到锁外执行（如通知发送仅在短锁内读取目标 handler 后锁外发包）。
- **刮削临时目录协调**：目录创建与空目录清理由各目录独立互斥，全局锁只保护条目登记和引用计数，不能包裹磁盘操作；活跃使用者及等待者均保留引用，最后释放后才回收条目。两级锁不嵌套，活跃期间的清理请求延迟到最后使用者退出，保留非空目录与刮削根目录。
- **配置与密钥**：
  - 引导配置 `helpers.GlobalConfig` 仅持久化宿主机监听地址、数据库连接、`jwtSecret` 与引导日志路径，由 `SaveConfig` 以 `0600` 原子写入 `config/config.yaml`。
  - 热生效业务与安全参数由 `configruntime.Current()` / `CurrentAccessSecurity()` 零拷贝读取不可变原子只读快照（发布期已用 `slices.Clip` 冻结切片容量，调用方不得原地修改返回切片元素）；本机敏感密钥保存于 `config/encryption.key`，`.env` 与 TLS 证书遵循 `ConfigDir` 优先、`RootDir/config` 回退，优先级见 [配置、密钥与日志](../operations/configuration.md)。
- **日志与脱敏**：
  - 日志底层位于 `internal/logging`，业务沿用 `helpers.QLogger`（`AppLogger`、`V115Log`、`OpenListLog`、`BaiduPanLog`、`TMDBLog`）；可用级别为 `Infof`、`Warnf`、`Errorf`、`Debugf`、`Fatalf`、`RequiredWarnf`。
  - 业务侧容量与体积日志统一使用 `helpers.FormatBytes`（按 1024 进制展示 `B` 至 `PB`，最多保留两位小数并去除尾零）；真实大小双值比较使用 `helpers.FormatBytesExceed`（超限时舍入同值自动补超出差值）或 `helpers.FormatBytesBelow`（低于下限时舍入同值自动补差值），`LimitReader(r, limit+1)` 等截断超限提示只展示上限，避免出现相同数值的比较。`internal/logging`（L0）与 `internal/mediautil`（L1）不越界依赖 `helpers`，底层超限报错保持简洁文案，精确字节数仅在 `stderr` 或 `DEBUG` 日志中记录。
  - 业务侧面向人工阅读的耗时、重试等待与限流提示统一使用 `helpers.FormatDuration`（毫秒值使用薄封装 `helpers.FormatDurationMs`，与前端 `formatDuration`/`formatDurationMs` 对齐）：`<= 0` 返回 `0 毫秒`，正值不足 1 毫秒返回 `<1 毫秒`，亚秒四舍五入输出毫秒，秒级四舍五入最多保留两位小数并去尾零（满 60 秒进位），满 1 分钟拆分为 `天 / 小时 / 分 / 秒` 并省略零段（单独整分钟输出 `N 分钟`）。带单位的结构化诊断字段（如 `耗时_ms=%d`、`queue_wait_ms=%d`）、协议头（`Retry-After`）、JSON/DB/SSE 数值字段、配置范围校验报错与媒体进度时间码保持原有固定单位。
  - 普通日志与错误投影必须经 `helpers.RedactSensitiveLog`、`helpers.SafeLogText`、`helpers.WithLogSecrets`、`helpers.SafeLogError` 清理已知密钥及 `token`/`cookie`/`authorization`/`password` 等字段，严禁在日志或错误中回显原始凭据与鉴权查询参数。

## HTTP 响应与请求契约

- 自有普通 JSON API 统一通过 `internal/httpapi` 写出 `APIResponse[T]`，正文 `status` 与真实 HTTP 状态码一致；SSE、文件下载、Range/HEAD、重定向及第三方协议保留原生出口。
- 响应包络、机器错误码与诊断规则见 [API 响应与请求错误](../reference/api-response.md)。
- 查询参数使用 `c.ShouldBindQuery(&req)` + `form` 标签，JSON Body 使用 `c.ShouldBindJSON(&req)` + `json` 标签，路径参数使用 `c.Param("id")` 或 `requests.ParsePositiveIDRequest`；`internal/web/controllers/` 保持零 Gin `binding:` 标签，绑定后立即调用 DTO 的 `Validate()` 并仅消费 `NormalizedXxx()` 返回值，详规见 [请求校验约定](request-validation.md)。

## 分层架构与依赖边界

`backend/internal/` 遵循**严格单向无环（DAG）分层架构**（0 包级循环依赖、0 顶层目录级循环依赖，允许高层单向依赖低层，同层目录零横向跨目录依赖），由 [`backend/internal/app/architecture_test.go`](../../backend/internal/app/architecture_test.go) 中的 `TestBackendArchitectureBoundaries` 在 `go test ./...` 与 CI 中自动校验。下表为**现行顶层目录与拓扑层级快照**；后续随业务演进允许按需增删目录或调整层级，只要仍保持单向无环与下述架构红线，并同步更新 `architecture_test.go`、本表与 [仓库结构](repository-structure.md) 即可。

| 层级 | 顶层目录 | 核心职责 |
| --- | --- | --- |
| `L0` | `logging`、`platform`、`realtime`、`syncscope`、`validation` | 日志与流、跨平台 OS/testfs、SSE 事件总线、路径并发范围锁、纯校验规则 |
| `L1` | `helpers`、`mediautil` | 引导配置/加密/路径/重启辅助、NFO 与直连 ffprobe 提取 |
| `L2` | `cloudkit`、`db` | 共享 `net/http` 客户端与网盘值类型 `types/`、连接池/固定容量内存缓存/维护门禁/`sqlite/` |
| `L3` | `notification`、`providers`、`updater` | 通知配置事务与管理器、AI/TMDB/Fanart 客户端、Ed25519 在线更新与 GitHub 镜像 |
| `L4` | `models` | 纯持久化 GORM 实体与基础查询原语 |
| `L5` | `cloud`、`database` | 云盘 SDK/账号工厂/`browser` 浏览引擎、历史清理与数据库迁移/修复 |
| `L6` | `config`、`medialibrary` | 运行态配置原子快照与热生效编排、Emby/Jellyfin 原生客户端与同步通知引擎 |
| `L7` | `httpapi`、`transfer` | 统一响应包络/SSE 写出/`ClientIP`、泛型有界上传/下载队列 |
| `L8` | `proxy`、`strm` | HTTP TLS 热重载/播放预加载/Emby302/飞牛反代、STRM 核心同步与目录监控上传 |
| `L9` | `scrape` | 刮削扫描、AI/TMDB 识别、重命名整理与配置校验 |
| `L10` | `scheduler` | Cron 调度、目录操作队列、任务受理与 Telegram Bot 控制 |
| `L11` | `backup` | 逻辑备份导出、预检、跨引擎恢复与停服编排 |
| `L12` | `web` | HTTP/SSE 控制器（`controllers/`）、首页只读聚合服务（`dashboard/`）与 Request DTO 校验（`requests/`） |
| `L13` | `app` | 启动装配、跨层回调注入（`bootstrap.go`）、路由与生命周期控制 |

### 不可逾越的架构红线

以下第 1–3、5–7 条的依赖与路径边界及 `internal/perftest` 隔离均已由 `TestBackendArchitectureBoundaries`（纯 Go `go/parser` 解析，覆盖全平台构建文件）自动守护（第 4 条设计语义与第 8 条 `.gitignore` 放行仍需人工与 `git check-ignore` 核查），修改时仍须严格遵守：

1. **严格单向无环**：严禁低层包导入高层包或形成同层交叉依赖；跨层状态更新或事件通知必须通过 `app/bootstrap.go` 注册强类型回调注入。
2. **`models/` 依赖纯化**：`internal/models` 仅允许导入 `L0–L3` 中至多 10 个基础/值类型包（`cloudkit/types`、`db`、`helpers`、`logging`、`mediautil`、`notification`、`providers/tmdb`、`realtime`、`syncscope`、`validation`），**严禁引入任何 `L5+` 依赖**，也不得横向拆分为 `models/sync`、`models/emby` 等子包。测试若需借助 `internal/database/migration` 等上层夹具，必须使用外部测试包 `package models_test`，严禁在 `package models` 内部反向 `import` 上层包导致测试环。
3. **`internal/db/sqlite` 隔离**：该子包承接纯 Go `modernc.org/sqlite` GORM 方言，生产代码**仅限 `internal/db/` 内部导入**，其他包不得直接依赖。
4. **不造跨网盘通用 VFS**：`internal/cloud/` 仅归拢底层协议 SDK（`v115/*`、`baidupan`、`openlist`）、账号客户端工厂（`clients/`）与文件浏览引擎（`browser/`）；各业务域适配器（`strm/sync/driver_*`、`scrape/{scan,rename}`、`transfer`、`medialibrary/emby`、`proxy/playback`）留在各自业务目录，不合并进 `cloud/`。
5. **`cloud/browser/` 零 Web 依赖**：仅提供纯浏览/排序/LRU 批缓存服务逻辑与自有查询类型，禁止导入 `gin`、`httpapi` 或 `web/requests`。
6. **通知与控制解耦**：`web/controllers → notification/config → db / notification / notification/manager`（`notification/config` 位于 `L3`，严禁反向导入 `L4` `models`）；`scheduler/telegram` 通过任务接口调用 `scheduler/taskcontrol`，不依赖 `web/controllers`；`notification/manager` 不导入 `telegram`、`taskcontrol` 或 `models`。
7. **固定根路径稳定**：`internal/helpers`、`internal/models`、`internal/db`、`internal/updater`（发布 `-ldflags -X` 注入目标）、`internal/httpapi` 与 `internal/app` 根路径保持不变，避免破坏构建注入与高扇入依赖。
8. **`.gitignore` 源码子包放行**：根 `.gitignore` 忽略运行时 `config/` 与 `logs/` 目录；若新增或迁移名为 `config` 或 `logs` 的 Go 源码子包，必须在 `.gitignore` 显式补充 `!path/` 与 `!path/*.go` 放行规则，避免源码被 Git 静默忽略。新增 `backend/internal/**/config/` 或 `logs/` 子包目录后，应执行 `git check-ignore -v <新文件路径>` 实测验证未命中忽略规则。
