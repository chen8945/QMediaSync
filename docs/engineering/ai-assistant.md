# AI 编码助手工作说明

> 职责：定义 QMediaSync 的 AI 协作边界、修改前文档导航、验证入口与同步规则。
>
> 权威范围：`AGENTS.md` 和 `CLAUDE.md` 是等价兼容入口；本文档是 AI 协作规则的唯一权威说明，具体编码与业务契约见对应专题文档。
>
> 修改时机：调整 AI 协作规范、文档导航映射或跨文档同步要求时必须更新本文档。
>
> 相关代码：`backend/`、`frontend/`、`docs/`、`.github/workflows/`、`scripts/`。

## 协作原则

1. **根治优先、复用收口与聚焦范围**：定位问题须直击根因，在能够彻底根治的前提下做最小必要改动，**拒绝仅做表面止血的临时补丁**；优先复用仓库既有实现或收口为单一真源，避免同类代码或逻辑在多处重复维护。改动始终聚焦当前请求，绝不回滚、覆盖或提交工作区中无关的未提交修改，禁止执行 `git reset --hard` 或未经授权的 `git checkout --`。
2. **大道至简（写前过滤阶梯）**：在满足需求与边界的前提下，用最简单、直接、优雅的方式一次做到位，不把简单问题复杂化，不为假想需求引入多余包装层、过度抽象或新依赖。编写新代码前依次确认：**能否不写或简化 → 仓内已有代码能否直接复用 → 语言标准库或平台原生能力能否解决 → 已有依赖能否解决 → 才编写最精简的新代码**；极简只消除冗余复杂度，**绝不削减输入校验、安全边界、错误处理、并发取消与数据防丢失护栏**。
3. **高内聚、低耦合与单向依赖**：新增或调整逻辑须归属到职责最匹配的模块，严守后端 `internal/` **严格单向无环分层架构（0 包环 / 0 目录环**，`models/` 仅留纯持久化与底层基础依赖，`web/controllers/` 仅作薄 HTTP 绑定与响应映射）及前端 ESLint 分目录门禁；目录数量与层级允许随真实业务演进合理增删调整，但须保持单向无环并同步更新 [后端开发约定](backend-development.md) 与 [仓库结构](repository-structure.md)。遇到跨层或跨模块耦合时按序处理：**① 下沉共享纯值类型/无状态原语**（放入底层基础包如 `cloudkit/types`、`db`、`syncscope`，不为借用 1 个小类型引入整个协议或上层包）→ **② 上提重编排与副作用**（将跨表/热生效/通知/外部 SDK 编排上提到对应服务层）→ **③ 最小纯签名回调注入**（确需下层通知上层时由顶层 `internal/app` 启动装配注册钩子，绝不引入反向依赖）→ **④ 拒绝过度抽象**（仅在存在真实分层越界、多处复用或明确扩展需求时抽象，不为单一实现套无意义接口，不跨网盘强造大统一 VFS）。
4. **重构、多阶段改造与需求边界**：与当前问题同根的重复逻辑可顺手收口根治；未经用户明确要求，不得把与当前任务无关的大范围重构混入功能改动（重构须保持可观察行为、公开接口、错误响应与持久化语义不变并由验证证明）。多阶段大改造须按单阶段边界独立验证并保持独立线性提交。不擅自新增需求外的功能、配置、接口、依赖或交互；发现无关但值得处理的相邻问题仅在最终回复中说明，不直接扩入本次改动。
5. **先读后改、契约一致与歧义澄清**：修改前阅读相关权威文档、实现源码、调用方与现有测试；**高风险跨模块改动须先读权威文档的 `## 不变量` 与 `## 验证方式`**（不存在对应契约时按 [文档治理](documentation-governance.md) 补充）。非关键实现细节遵循所在模块既有错误响应、日志与并发模式；涉及破坏性变更（数据结构/迁移语义、接口契约、删除策略）或存在多种实质方案权衡时，先给出清晰选项与利弊向用户澄清，不擅自替用户拍板。
6. **边界防护与排版约定**：实现新行为时核查空值、零值、无效输入、权限/来源校验、状态冲突、并发取消、外部失败与兼容性边界。中文文案、注释、日志和展示性描述遵循中英文排版习惯，品牌名、产品名与协议名使用官方名称、大小写和空格。
7. **交付红线、文档同步与诚实校验**：修改代码、配置、接口、命令或流程时同步更新权威文档（遵循 [文档治理](documentation-governance.md)）；影响用户可见操作、安装或恢复流程时按 [Wiki 用户手册维护](wiki-maintenance.md) 同步主仓库 `wiki/`（无需更新时在最终回复中说明已检查）。新增或迁移 `backend/internal/**/config/` 或 `logs/` Go 子包后须执行 `git check-ignore -v <新文件路径>` 防止被根 `.gitignore` 静默忽略。**禁止删除正在暴露真实缺陷的测试规避失败**，不得将构建产物检查（`check:build`）伪装为 Vitest 测试；Windows 环境不得硬假设 `rg` / `lychee` CLI 存在，仓内检索统一使用 `git grep` 或 Python 且保持纯 LF；仅报告本轮实测通过的结果，未运行项须说明原因与剩余风险。

## 技术栈与规范入口

- **后端（Go 1.27.5 / Gin / GORM，模块 `qmediasync`）**：位于 `backend/`，`internal/` 采用**严格单向无环分层架构（0 包环 / 0 目录环）**，由 `internal/app` 组装生命周期与路由，支持 SQLite（`modernc.org/sqlite`）与 PostgreSQL（默认）。Go 编码约定、`errors.AsType[T]`、`goimports -local qmediasync`、分层依赖红线、脱敏日志与配置优先级见 [后端开发约定](backend-development.md#分层架构与依赖边界)。
- **前端（Vue 3 / Vite / TypeScript）**：位于 `frontend/`，采用 `<script setup lang="ts">`、ESLint 分目录架构门禁、唯一 Axios 客户端与 KeepAlive 5 列表页缓存，构建产物经 `web_statics` 提供服务。工程规范与 ESLint 门禁见 [前端开发约定](frontend-development.md)，UI 视觉、交互、组件选型、动效与主题规范见 [前端 UI 与交互规范](ui-guidelines.md)。
- **代码注释与仓库布局**：注释边界见 [注释规范](comment-guidelines.md)，顶层目录职责见 [仓库结构](repository-structure.md)，本地运行方式见 [开发调试](local-development.md)。

## 修改前的文档导航

先从 [文档索引](../README.md) 定位专题，再按改动范围阅读并同步对应文档：

| 改动范围 | 必读与必更新的权威文档 |
| --- | --- |
| Go 包边界、后端编码约定、模型与跨层装配 | [后端开发约定](backend-development.md)、[仓库结构](repository-structure.md) |
| 请求 DTO、输入校验、响应包络、错误分类 | [请求校验约定](request-validation.md)、[API 响应与请求错误](../reference/api-response.md) |
| 配置字段、密钥优先级、日志脱敏与部署恢复 | [配置、密钥与日志](../operations/configuration.md)、[部署与持久化](../operations/deployment.md)、[认证与浏览器会话](../architecture/authentication-sessions.md)、[示例引导配置](../examples/config.yaml) |
| 数据模型、索引、迁移、备份恢复与历史清理 | [数据库 schema 与迁移](../reference/database-schema.md)、[数据库运维](../operations/database.md) |
| SSE、快照、事件回放、日志流或任务流 | [实时事件](../architecture/realtime-events.md)、[反向代理](../operations/reverse-proxy.md) |
| Vue 组件、ESLint 门禁、HTTP/SSE 消费、UI 规范与主题 | [前端开发约定](frontend-development.md)、[前端 UI 与交互规范](ui-guidelines.md)、[验证说明](verification.md) |
| 同步目录、Cron 调度、任务受理与 `sync` 记录 | [STRM 同步调度与任务记录](../architecture/sync-orchestration.md)、[同步目录与目录监控 API](../reference/sync-path-api.md) |
| 网盘账号、OAuth 授权、Token 刷新与客户端缓存 | [账号授权、刷新与关联语义](../reference/account-authorization.md) |
| 上传队列、目录监控、STRM 生成与 Webhook | [上传和 STRM 后处理流程](../architecture/upload-and-strm-processing.md)、[STRM Webhook 与任务查询](../reference/strm-webhook.md) |
| 播放直链、Emby 302 缓存、统一预加载与多端播放 | [播放与预加载](../architecture/playback-and-preload.md)、[飞牛影视反代运维](../operations/fnos-proxy.md)、[飞牛影视反代 API](../reference/fnos-proxy-api.md) |
| Emby/Jellyfin 同步、快照、联动删除与媒体库通知 | [媒体库同步](../architecture/emby-library-sync.md) |
| 任务来源枚举与刮削命名模板 | [任务来源枚举](../reference/task-sources.md)、[刮削命名模板](../reference/scrape-rename-templates.md) |
| 发布流程、CI 门禁、Docker 与 FPK 打包 | [发布流程](../operations/release.md)、[验证说明](verification.md) |
| 用户手册与 Wiki 导航 | [Wiki 用户手册维护](wiki-maintenance.md)、[文档治理](documentation-governance.md) |

## 验证方式

- 按 [验证说明](verification.md) 的「改动范围与最小验证」选择定向 Go 测试、Vitest、Lint、类型检查或构建产物检查；开发与多阶段过程中按改动范围运行定向最小验证，不在中间环节盲跑冗余全量套件，大改动收尾再做全量回归；纯文档改动仅运行 `git diff --check` 与离线相对链接/锚点检查，不强行触发代码构建。
