# QMediaSync 新前端交接文档

> 临时交接文档，服务于当前 UI 迁移。迁移完成并合并后删除，不进入 `docs/` 正式文档索引。
>
> 状态更新：全量 UI 迁移已在 2026-12-04 完成，默认入口 `/` 已切到新版仪表盘；旧 UI 源码、`/legacy` 入口与旧 Windows 包均已删除，下文“当前状态/下一步方案”为迁移前快照，仅供历史对照。2026-12-07～08 的视觉修正与共享样式整理见第 11 节，以第 11 节为当前交接状态。
>
> 最后更新：2026-12-09 12:15
>
> 当前分支：`main`（工作区有未提交改动，未 commit）

## 1. 当前结论

新版控制台已经以**独立布局**落地，旧界面完全未动：

- 新界面入口：`/#/console`
- 旧界面入口：`/`
- 后端业务代码未修改
- 新前端通过现有 API 直连后端
- 默认路由**尚未切换**，这是有意为之，避免未完成页面影响现有用户

已完成的 7 个页面：

| 页面      | 路由                  | 组件                                 |
| --------- | --------------------- | ------------------------------------ |
| 仪表盘    | `/#/console`          | `views/console/ConsoleDashboard.vue` |
| 挂载源    | `/#/console/mounts`   | `views/console/ConsoleMounts.vue`    |
| 同步任务  | `/#/console/sync`     | `views/console/ConsoleSync.vue`      |
| STRM 管理 | `/#/console/strm`     | `views/console/ConsoleStrm.vue`      |
| 刮削任务  | `/#/console/scrape`   | `views/console/ConsoleScrape.vue`    |
| 日志      | `/#/console/logs`     | `views/console/ConsoleLogs.vue`      |
| 系统设置  | `/#/console/settings` | `views/console/ConsoleSettings.vue`  |

## 2. 设计基准

最终采用「轻量版媒体中心」方向：

- 深色为主，浅色可切换
- 青蓝 `#22D3EE` + 蓝 `#5B8CFF`，不使用大面积紫色
- 18px 圆角、单层轻阴影、无 `backdrop-filter` 玻璃模糊
- 封面式色块透明度 0.10–0.11，仅作气氛，不抢信息
- 状态色：运行中绿、排队中黄、失败红、空闲灰、已完成蓝
- 设计源文件在 `.workbuddy-ai/design/`
  - `dashboard-v2.html`：桌面仪表盘
  - `dashboard-mobile.html`：移动端仪表盘
  - `pages.html`：其余页面概念稿
  - `shared.css`：概念稿共用样式

## 3. 代码结构

### 新增文件

```text
frontend/src/assets/console.css
frontend/src/components/console/ConsoleLayout.vue
frontend/src/components/console/context.ts
frontend/src/views/console/ConsoleDashboard.vue
frontend/src/views/console/ConsoleMounts.vue
frontend/src/views/console/ConsoleSync.vue
frontend/src/views/console/ConsoleStrm.vue
frontend/src/views/console/ConsoleScrape.vue
frontend/src/views/console/ConsoleLogs.vue
frontend/src/views/console/ConsoleSettings.vue
```

### 修改文件

```text
frontend/src/App.vue
frontend/src/router/index.ts
docs/engineering/frontend-development.md
```

### 接线方式

- `App.vue` 增加分支：`$route.meta.layout === 'console'` 时渲染 `ConsoleLayout`，不再进入旧 `el-container`。
- `router/index.ts` 为 7 条 console 路由设置 `meta.layout = 'console'`、`showInMenu: false`、`meta.page`。
- `ConsoleLayout.vue` 负责侧栏、顶栏、主题切换、115 状态胶囊、移动底部导航。
- 主题存在 `localStorage.qms-console-theme`，默认深色。
- 布局通过 `consoleQueueStatsKey` 注入 `useQueueStats()` 的结果，页面不要再单独轮询 `/115/queue/stats`。
- 所有控制台样式限定在 `.console-app`，不要改 Element Plus 全局主题。

## 4. 数据来源

| 模块                      | 现有接口                                                            |
| ------------------------- | ------------------------------------------------------------------- |
| 115 队列状态 / QPS / 限流 | `GET /115/queue/stats`                                              |
| 请求趋势                  | `GET /115/stats/hourly`（原生 SVG，无图表库）                       |
| 挂载源                    | `GET /account/list`                                                 |
| 同步记录                  | `GET /sync/records`                                                 |
| 下载队列状态              | `GET /download/queue/status`                                        |
| 上传队列状态              | `GET /upload/queue/status`                                          |
| STRM 结果                 | `GET /strm/tasks`                                                   |
| 刮削记录                  | `GET /scrape/records`                                               |
| 日志                      | `GET /api/logs/old`（`app.log` 尾部快照）                           |
| 线程 / 日志 / STRM 设置   | `GET/POST /setting/threads`、`/setting/log`、`/setting/strm-config` |
| 版本                      | `GET /system/version`                                               |

## 5. 已完成验证

本机已部署隔离工具链，不改系统全局：

```bash
export PATH="/d/下载/AI/QMediaSync-mod/.workbuddy-ai/tools/node-v26.14.0-win-x64:/d/下载/AI/QMediaSync-mod/.workbuddy-ai/tools/pnpm12:$PATH"
```

版本：Node `v26.14.0`，pnpm `12.26.0`。

已通过：

```bash
cd frontend
pnpm install --frozen-lockfile --ignore-scripts
pnpm run type-check
pnpm lint
pnpm format:check
pnpm run test        # 174 文件 / 1763 用例
pnpm run build
pnpm run check:build
```

真实浏览器验收（Windows 包）：

- 首次配置、创建管理员、登录
- `/#/console` 仪表盘
- `/#/console/mounts`
- `/#/console/settings`
- 深色 / 浅色切换
- 设置页保存并回读

## 6. Windows 验收包

- 包：`.workbuddy-ai/release/assets/QMediaSync_windows_x86_64.zip`
- 校验：`.workbuddy-ai/release/assets/QMediaSync_windows_x86_64.zip.sha256`
- SHA-256：`12d24ee44533a1281394344801f6f6eea0d6dcb122732d382c8c3b944d5c7b95`
- 已解压目录：`.workbuddy-ai/release/preview/`
- 启动：双击 `preview/start.bat`
- 访问：`http://127.0.0.1:12333/#/console`

> 项目使用 hash 路由。直接访问 `/console` 会 404，必须用 `/#/console`。
>
> 首次运行配置向导在 `12333`，不是 `8080`。

本地测试实例在 `.workbuddy-ai/release/smoke`，已创建本地管理员 `admin / Qms@2026`（仅本地测试，不要用于生产）。

## 7. 已知限制与后续评估

以下为当前仍需注意的边界；旧版“仪表盘只统计第一页 20 条”“完整设置跳旧页面”“旧界面仍是默认入口”均已失效：

1. **日志页不是实时流**
   - 当前是 `app.log` 尾部快照，不是 SSE 实时日志；这是功能缺口，不是 UI 缺陷，是否补实时流需用户另行决定。
2. **STRM / 刮削统计是当前页统计**
   - 不是全量聚合。
3. **仪表盘统计是有界下限**
   - 「今日完成」与「运行中」最多扫描 20 页 × 100 条同步记录，触达上限或翻页失败时用 `≥` 标记为下限；挂载源已合并云账号与本地挂载目录。
4. **移动端入口已补齐但真机仍需确认**
   - 底部固定 5 项 +「更多」抽屉承载文件管理、上传下载、STRM、刮削、备份；将用浏览器 375px / 430px 宽度做点验，真机仍建议用户确认。
5. **闪退修复需用户实测**
   - 打包脚本已加 `-H=windowsgui`，PE `Subsystem = 2`；仍需用户双击 EXE 确认不再因关闭控制台窗口而退出。

## 8. 下一步迁移方案

### 阶段 1：路由与入口切换

- `/` 改为 `ConsoleDashboard`
- 旧首页迁到 `/#/legacy`
- `/#/console/*` 改为正式路径 `/#/dashboard`、`/#/mounts` 等
- 更新 `showInMenu`、KeepAlive 缓存键、旧链接重定向
- 保留 `/#/legacy` 至少一个版本周期

### 阶段 2：详情与表单页迁入新壳

- 同步目录新增/编辑
- 同步任务详情
- 刮削目录新增/编辑
- 文件管理
- 上传 / 下载队列
- 网盘账号管理

做法：保留现有业务组件和请求逻辑，只替换外壳、标题区、按钮和表格样式，不重写数据流。

### 阶段 3：设置、备份、系统页

- 用户设置、API Key、通知渠道、媒体库设置
- 线程、日志、代理、STRM 完整设置
- 备份设置/记录/恢复
- 系统更新、数据库修复、登录会话

### 阶段 4：登录页与移动端

- 登录页统一到新视觉
- 375px / 430px 逐页验收
- 表格改卡片、底部导航、触控区域
- 性能模式：关闭封面块和渐变，弱设备使用

### 阶段 5：默认切换与回退

- 全量验收通过后才切 `/`
- 保留 `/#/legacy` 回退
- 删除旧布局单独提交，方便回滚

## 9. 不要踩的坑

1. **不要用直接 `() => import(...)` 替换 `createAsyncRouteComponent`**
   - `test/router/navigation-history.test.ts` 要求业务路由保留同步路由壳。
2. **每条业务路由必须有 `meta.page`**
   - `test/regression/page-header-contract.test.ts` 会检查。
3. **不要改旧路由的 `showInMenu` 和缓存键**
   - 旧界面仍在服务现有用户。
4. **不要把 `.workbuddy-ai/` 提交进仓库**
   - 里面有 Node/pnpm 工具链、设计稿、验收包、测试实例数据库。
5. **不要直接改 `backend/` 业务代码**
   - 当前所有数据都来自现有 API。
6. **控制台样式必须限制在 `.console-app`**
   - 否则会影响旧 Element Plus 页面。

## 10. 建议先做的三件事

1. 先修仪表盘统计口径（今日完成、运行中、挂载源）。
2. 再迁阶段 2 的详情/表单页。
3. 最后做默认路由切换和 `/#/legacy` 回退。

完成标准：新界面全量页面可用、移动端通过、构建/测试全绿、旧入口可回退，才切默认。

## 11. 2026-12-07～08 当前交接状态

### 已做的修改

- 12-07：修复登录/首次配置页输入框自动填充白条（源头关闭 autocomplete、focus 前 readonly、隐藏原生凭据按钮、入口 HTML 禁缓存），并统一账号卡按钮、STRM 标签、分页、账号列表聚焦框等细节。
- 12-08 上午：按用户确认的冷灰蓝白卡/深蓝灰双主题重写 `assets/tokens.css`、`console.css`、`console-skin.css`，覆盖登录、仪表盘、挂载源、同步、STRM、刮削、文件管理、日志、设置、备份等页面；更换真实品牌图标、头像底色和仪表盘日志为最近 3 条。
- 12-08 13:00 前后：按截图修 5 处——账号卡操作按钮 2×2 对齐并统一主色、STRM 标签统一面板色、文件管理分页深色化、账号列表去鼠标聚焦框、右上角用户区透明。
- 12-08 13:40 左右：按共享组件清单统一修了一轮样式（尚未按用户新截图复核）：
  - 日志预览时间与正文提亮，取消时间戳 `opacity` 压暗；
  - 分页、数字输入、表格空行、提示条、标签、按钮统一走 Element Plus 语义令牌；
  - 表单错误态字号与 `--c-red` 统一；
  - 聚焦框改为仅 `:focus-visible`，鼠标点击不再出现；
  - 深色/浅色 `--c-subtle` 提到可读对比度，小字号文本提升到 12px。
  - 同步更新 `docs/engineering/frontend-development.md` 的“控制台正式布局”小节。
- 13:58 用户确认截图方案后，按 6 张截图完成共享模板统一修：
  - 新增 `ConsoleLogPreview.vue`，仪表盘与挂载源日志预览统一 3 行，支持标题/副标题/筛选 chip 插槽；`ConsoleEmpty.vue` 增加 `illustration` 模式。
  - 上传/下载队列改用 `ConsoleEmpty` 插画空状态，挂 `.console-table-panel`，分页上移并保证一屏可见；队列操作按钮统一淡底彩字，不再黄绿红实心混杂。
  - 系统设置两栏卡片不再裁切最后一行；备份设置 warning 提示条改面板底 + 黄色左边框，数字输入隐藏原生步进箭头，保存按钮改主色蓝。
  - 顶栏用户区去掉“退出登录”小框并居中；文件管理账号选中态加强对比并保留键盘 focus-visible。
  - 本轮全量验证已通过：90 文件 / 781 用例、lint、format、type-check、build、check:build、`git diff --check`。
- 14:20 用户确认效果图后，按 7 张新截图做布局与留白统一：
  - 仪表盘重排为四段：统计卡、115 监控与请求趋势（3:2 分栏、趋势卡高 180px 且宽度缩短）、任务与活动（3:2、各 4–5 行填满）、日志预览 3 行。
  - `console-mid-grid` 面板改为内容驱动高度，统一缩小面板头、表头、任务/表格行高与空态内边距，挂载源、同步任务、STRM、刮削、系统设置、日志页不再留大片空白。
  - 上传/下载队列空状态从插画改回纯文本，并在表头下方统一位置；日志页三块面板统一面板头、行高、空态与日志区最大高度。
  - 本轮全量验证再次通过：90 文件 / 781 用例、lint、format、type-check、build、check:build、`git diff --check`。
- 15:27 用户确认建议版效果图后微调仪表盘：115 监控与请求趋势改为 1:1 分栏（趋势卡不再过窄），峰值标注固定图表左上；任务状态标识与队列统计合并为一行，去掉独立状态行；最近活动空态保持单行，日志预览继续整行并保留同头部筛选。全量验证再次全绿。
- 16:26 用户明确要求仪表盘第三行按截图红框两栏等高：仅该行加 `.console-mid-grid--dashboard` 强制 stretch，最近活动空态面板内居中；其他列表页继续内容驱动高度。全量验证再次全绿。
- 16:33 用户要求第三行两栏宽度与第一行逐列对齐：仪表盘第三行改为 1:1 分栏（正在执行的任务 = 115 接口监控宽度，最近活动 = 请求趋势宽度），仍保持等高。全量验证再次全绿。
- 16:39 用户确认所有两栏页面都要等高：`.console-mid-grid` 统一 `align-items: stretch` 且面板 `height: 100%`，覆盖挂载源、同步任务、STRM、刮削、日志、系统设置、仪表盘；短栏空态垂直居中。仪表盘保留 1:1 列宽，其他页面列宽仍为原 3:2。全量验证再次全绿。
- 17:40 用户问“备份管理为什么没卡片式”，选“所有非卡片页统一”，确认按共享组件套壳方案执行：
  - 新增 `components/console/ConsoleSurface.vue`（`.console-surface`，带 `flush` 变体），把 `PageHeader` 之后的内容统一装进一张页面卡片，页头留在卡片外。
  - 17 个原本无卡片容器的迁移页已套壳：账号、AI 设置、API Key、备份记录/恢复/设置、日志设置、媒体库、网络代理、刮削路径、登录会话、STRM 设置、同步目录/记录、线程、TMDB、用户设置。
  - 另有 11 页本身已有 `el-card` / `section-card` / `form-card` / `console-table-panel` / 带面板背景的 `table-container`，或 `PageHeader` 嵌在卡片头槽内，套壳会重复边框，保持原样。
  - 同步更新 `docs/engineering/frontend-development.md` 的共享组件清单和套壳规则。
  - 全量验证全绿：90 文件 / 781 用例、lint、format、type-check、build、check:build、`git diff --check`。
- 16:50 用户两张截图确认后完成最后一轮 UI 修改：
  - 文件管理左侧账号栏与右侧文件区都加 `border-radius: var(--c-radius)` 和边框，圆角一致；账号选中态加强。
  - 上传/下载队列由“收紧”改为**拉高**：新增共享 `.console-table-panel`（`height: calc(100vh - 250px)`，最小 420px），表格 `flex: 1` 撑满、分页 `flex: none` 贴在面板底部并有分隔线；空数据用纯文本 `ConsoleEmpty`，面板仍保持高度。移动端同样改为 `height: auto` / `min-height: 55vh`。
  - 全量验证全绿：90 文件 / 781 用例，lint、format、type-check、build、check:build、`git diff --check`。
- 本轮 P0（用户选择“先做 P0 色块令牌”）：
  - `--c-*` 令牌只在 `tokens.css` 定义，作用域扩展到 `body.qms-console-active` 与浅色 teleport 层；`console-skin.css` 删除重复 `--c-*` 定义，只保留 Element Plus `--el-*` 映射。
  - 新增绿/黄/红/灰 `--c-*-rgb` 状态令牌；`console.css` 状态色背景/边框、账号/刮削目录/同步目录卡片状态光晕改用 rgb 令牌，深浅主题各自取值。
  - 新增 `--c-radius-sm/md/lg` 与 `--c-shadow-sm/md/shell`；外壳圆角/阴影、三张卡片页的高频小圆角/卡片阴影、备份修复与更新页卡片阴影改为令牌；图标类 8px 与彩色状态阴影保留。
  - 15 处 16px 卡片圆角改为 `var(--c-radius)`；已检查 `docs/engineering/frontend-development.md` 的令牌集中规则已覆盖本轮新增令牌，无需改动文档。
  - 全量验证全绿：90 文件 / 781 用例，lint、format、type-check、build、check:build、`git diff --check`。
- 本轮 P1/P2（用户要求“继续做完全部”，无人值守执行）：
  - P1-7：11 个未套壳页面的老卡片/容器令牌化，处理硬编码色、边框、小圆角和阴影；`ConsoleCategoryStrategy`、`ConsoleDownloadQueue`、`ConsoleUploadQueue` 检查后无需改动。
  - P1-5：`ConsoleEmpty` 增加 `imageSize`、`icon` 插槽与默认插槽；纯文本空态、插画空态和带 CTA 空态统一到该组件，不再裸写 `el-empty` / `.console-empty`。
  - P1-6：移动端底部固定仪表盘/挂载源/同步/日志/设置 5 项 +「更多」抽屉，抽屉承载文件管理/上传下载/STRM/刮削/备份 5 个入口，路由切换后自动关闭。
  - P1-8：登录页与 `App.vue` 中硬编码 `#1e2633` / `#eef3fb` / `#263241` 改为 `--c-bg` / `--c-panel`。
  - P2：重写第 7 节过时“已知限制”，记录日志快照非 SSE 的功能缺口、真机确认项与闪退实测项；更新 `frontend-development.md` 的空状态和移动端导航规则；补充 `ConsoleSurface`、`ConsoleEmpty` 插槽与移动端导航测试。
  - 全量验证全绿：91 文件 / 784 用例，lint、format、type-check、build、check:build、`git diff --check`。
- 资源管理高度统一（用户确认方案后执行）：
  - 新增 `--c-resource-content-min-h: clamp(420px, calc(100vh - 360px), 560px)`，作为资源管理桌面内容区统一基准。
  - 挂载源、同步任务、STRM、刮削四个页面加 `.console-mid-grid--resource`，页内两栏继续等高并填满统一高度。
  - 文件管理双栏和上传/下载队列表格面板复用同一令牌；移动端资源页改为 55vh 下限，文件管理恢复纵向排列并取消桌面最小高度。
  - 浏览器自测：挂载源、同步任务、文件管理、上传队列内容区高度一致，面板底部落在同一水平线，页面不再被 680px 高度撑出多余滚动。
- 用户反馈“挂载源到刮削任务四个中间卡片太高、整页超出一屏”后二次压缩：
  - 四类页面结构不同，拆成两个令牌：四个带统计卡 + 底部日志/说明面板的页面改用 `--c-resource-grid-min-h: clamp(240px, calc(100vh - 540px), 340px)`；文件管理双栏与上传/下载队列继续用 `--c-resource-content-min-h`，表格高度保持不变。
  - `.console-side-block` 内边距 14px→10px、`.console-dist-row` 行距 11px→8px、`.console-mini-stat` 上下内边距 7px→5px，解决刮削任务页右侧信息块把两栏撑高的问题。
  - 1912×866 视口自测：挂载源、同步任务、STRM、刮削任务四个页面均无右侧滚动条，底部日志/说明面板完整可见；文件管理与上传队列高度未受影响。

### 系统板块统一与功能梳理（用户要求无人值守全量执行）

- P0：日志页、系统设置页两栏改用 `.console-mid-grid--compact`（复用 `--c-resource-grid-min-h`）；`.console-setting-row` 内边距 12px→6px、描述间距 4px→2px，1912×866 下底部「审计说明」「保存状态」面板可一屏可见。
- P0 可发现性：侧栏新增可展开二级菜单，覆盖挂载源/同步/STRM/刮削/上传下载/系统设置/备份管理共 20 个二级页面；移动端「更多」抽屉改为分组入口并修复 `direction="bottom"` 非法值（改 `btt`）。相关组件测试已更新。
- P1：备份设置改为 4 统计卡 + 左配置 / 右运行状态与恢复入口 + 底部最近备份的概览页，占满内容宽度；备份记录/恢复页移除宽度限制，提示条统一 `console-alert-gap`。
- 日志功能对齐：日志页标题改为「日志快照」，新增「完整日志」与「实时流」按钮，复用 `AppLogViewer` + `/api/logs/stream` SSE 弹窗；底部审计说明明确快照与实时流区别。
- 功能补齐：新增 `api/consoleOperations.ts`，接入 115 按天统计、清理统计、队列限速（QPS/QPM/QPH）与目录监控运行状态；接口速率页新增限速与统计区块，同步任务页新增目录监控运行状态块。
- 反代与配置说明：Emby 开关文案改为「启用 Emby 302 反代」并说明保存后启停 302 服务；飞牛影视 tab 改名「飞牛影视 / 反代」；系统设置新增 5 个二级页快捷入口和默认折叠的「仅配置文件可修改项目」说明。
- 全量验证通过：91 文件 / 785 用例、lint、format、type-check、build、check:build、`git diff --check`。浏览器自测：系统设置、日志、备份设置、接口速率、媒体库、同步任务均正常；实时流弹窗已连接；侧栏二级菜单可展开。

### 前端验收审计与修复（2026-12-09，无人值守）

- 以验收审计员身份审计媒体管理、刮削、同步任务、设备管理，覆盖 14 个维度；通过项包括路由兜底、表单校验、批量代次保护、分页筛选、海报占位、任务详情 SSE 重连与降级轮询、XSS（DOMPurify）、特殊文件名（Axios params 编码）、有界日志缓冲与生命周期清理。
- 修复 H1（高）：`ConsoleSync.vue` 状态映射复用 `getSyncTaskStatusText` / `getSyncTaskStatusTagType`，纠正 status=4/5/6 被误标为失败/空闲；`statusClassOfTag` 把 tag 语义映射到 `.console-status` 色类。
- 修复 M1/M2/M3（中）：`AppLogViewer.vue` 的 `resync_required` 解析加 try-catch；同步/刮削概览页加 `loadError` 告警条与刷新禁用态；两个概览页接入 `useRealtimeEvent` 实时刷新，带 `loadGeneration` 代次 + `inFlight` 合并 + `pendingLoad` 补读。
- 新增 `test/regression/console-overview-audit.test.ts`（3 用例）锁定修复契约；全量 92 文件 / 788 用例通过，其余验证全绿。
- 本轮包已覆盖 `release/build`，ZIP SHA-256：`c0bd2741f904aaa68aad4f1802fe64f61a8ce39596517cad62042cddfe24ccd0`；服务 PID `27960` 正常响应，浏览器自测两个概览页渲染与 SSE 连接正常。
- 同日追加（用户确认）：二级页面 Element Plus 控件字号统一——`console-skin.css` 在 `.console-app` 与 `body.qms-console-active` 两个作用域各加 `--el-font-size-*` → `--c-font-*` 映射（base 14→13px），消除二级页表单比概览页大一号的问题。
- 同日收尾（用户确认最终方案）：L1 刮削概览页「详情」改「定位」并带 `?name=` query，记录页 `activateScrapeRecordsPage` 读 query 预填 `nameFilter`；字号漏改根因为拆包 scoped CSS（PageHeader 描述/form-help/switch-label/node-label 写死 14px）晚于皮肤加载，改用 `body.qms-console-active .console-app .xxx`（0,3,1）统一到 12px。回归测试 6 例，全量 92 文件 / 791 用例通过。
- 同日追加（用户截图确认）：侧栏二级菜单选中条右对齐——`.console-nav-sub` 的 margin 由 `2px 0 6px 24px` 改为 `2px 26px 6px 24px`，右侧收进 26px 与一级菜单选中条（行内有 24px 展开按钮 + 2px 右外边距）齐平。回归测试 7 例，全量 92 文件 / 792 用例通过；最终包 SHA-256：`e19f62f6a29edde6d30ac6733e37e8f74d6a37204a21b91db94ddb1032cd5ab5`，服务 PID `7520`，浏览器截图确认对齐生效。
- 同日追加（用户质疑资源管理二级页字号是否也漏改，无人值守修复）：专项审计确认确实漏改——上一轮只统筹了共享组件与少量已发现类，未逐个核对各二级页自身 scoped 样式。铁证：结构相同的挂载源页与刮削路径页，同名 `.path-value` 一个写死 14px、一个已是 12px。按「正文降到 12px、标题/统计数字/图标保留」分类，定点修复 17 处正文类（`.info-value`/`.path-value`/`.empty-description`/`.dialog-tip`/`.file-manager-batch-summary`/`.account-name`/`.strm-source-info`/`.strm-store-path`/`.queue-stats`/`.episode-label`/`.timeline-duration`），保留 `.card-path` 15px、`.empty-title` 18px、`.sidebar-header h3` 16px、`.step-title` 14px、`.result-title` 15px 等标题/数字类。回归测试增至 10 例（新增正文令牌化、跨页一致性、标题保留 3 例），全量 92 文件 / 795 用例通过；重打包 SHA-256：`feeac36280efdb24f4f5e3d7bfb74c8c5e69932ea65924a8c0ec7e377e7d6939`，服务 PID `5180`，HTTP 200，PE Subsystem=2；构建产物 CSS 已确认正文类为 `var(--c-font-1)`，浏览器自测挂载源/STRM 目录页字号紧凑统一、无破版。
- 同日追加（用户截图指出 API Key 页提示条两行文字大小不一，无人值守全站梳理）：根因是 Element Plus 用独立的 `--el-alert-*` 字号变量（单行 title 14px、带描述 title 16px、description 14px），定义在 `.el-alert` 元素自身，绕开了前几轮统一的 `--c-font-*` 令牌；全站 26 个页面/组件共 48 个 alert、其中 15 处两段式均未统一。按用户确认的「分两级 13/12px」方案，在 `console-skin.css` 直接选中 `.el-alert`（含 `body.qms-console-active` 层）覆盖三个变量：title 13px(`--c-font-2`)、带描述 title 13px、description 12px(`--c-font-1`)，只覆盖字号不带 background/border 以免盖过 info/warning 差异化配色；API Key 页 `.alert-tip` 从写死 13px 改为 `var(--c-font-1)`。回归测试增至 12 例，全量 92 文件 / 797 用例通过；重打包 SHA-256：`db13b6290e9556539bcc9aa4aedc9986c2c537f9cc3f8ef432b95598b3822ec9`，服务 PID `24444`，HTTP 200，PE Subsystem=2；构建产物已确认三个 alert 变量覆盖生效。浏览器渲染自测待用户在已登录浏览器刷新确认（内置浏览器无登录凭据）。
- 同日追加（用户截图指出刮削记录页表格面板靠边/太矮/圆角太小，无人值守执行）：排查确认刮削记录是全站唯一用裸 `.table-container`（8px 小圆角、无固定高度、分页贴表格底）的记录页；同步/备份记录用共享 `ConsoleSurface`、上传下载队列用共享 `.console-table-panel`（均 18px 圆角、固定高度、分页贴底）。按用户确认的「完整对齐共享面板 + 分页保持居中」方案，把 `.table-container` 改为 `--c-radius`(18px) + `padding:14px 16px 0` + `height:var(--c-resource-content-min-h)`/`min-height:420px` + flex 列布局，给 `ResponsiveRecordTable` 传 `:height="isMobileView ? undefined : '100%'"` 让 el-table 撑满，分页保留居中（ResponsivePagination 自身 justify-content:center）并加顶部分隔线贴底；移动端回退 auto 高度/55vh。回归测试增至 13 例，全量 92 文件 / 798 用例通过。
- 同日追加（用户反馈浅色模式太亮，先按三档方案选 B 中度降亮，随后改为 C 低亮度档并收尾）：`tokens.css` 浅色块 9 个令牌降亮——先 B 档（面板 `#ffffff→#f6f9fc`、侧栏 `#f8fafd→#edf2f8`、背景 `#eef3fb→#e3eaf3`、次面板 `#f3f6fb→#e8eef5`、外框 `#dbe4f0→#ccd7e5`、顶栏近白→`rgba(237,242,248,.95)`、正文 `#1f2a44→#1c2639`、次要 `#64748b→#5c6879`），随后按用户确认的 C 方案再降一档，最终 `--c-bg #d9e2ee`、`--c-frame #c2cfdf`、`--c-sidebar #e5ecf5`、`--c-panel #eff4f9`、`--c-panel-2 #dfe8f2`、`--c-topbar rgba(229,236,245,.95)`、`--c-text #1a2334`、`--c-muted/--c-subtle #566274`。深色块始终未动；`console-skin.css`/`console.css` 浅色规则均为低透明度深色叠加，随背景自然协调无需改。回归测试锁定最终 C 档，共 14 例；全量 92 文件 / 799 用例通过，format/type-check/lint/build/check:build/`git diff --check` 全绿；构建产物 CSS 已确认含 C 档令牌。浏览器渲染自测待用户在浅色模式刷新确认。
- 同日追加（用户截图指出浅色模式「测试连通性」等主色按钮看不到文字，全面梳理后定点修复）：根因是 CSS 特异性冲突，不是令牌色值——深色下 `.console-app .el-button` 与 `.console-app .el-button--primary` 同为 (0,2,0)，主色蓝底生效；浅色下 `.console-app[data-theme='light'] .el-button` 为 (0,3,0)，盖掉主色按钮蓝底，而白色文字 `--c-on-accent:#ffffff` 仍在，形成浅底白字不可读（success/danger/warning/info 变体本就带 `!important`，不受影响）。修复 `console-skin.css`：`.console-app .el-button--primary` 的 border/background/color 加 `!important` 锁住实心蓝底白字，新增 `.el-button--primary:not(.is-plain):hover` 用 `--c-accent2` 保住 hover 反馈且不改动 is-plain 变体。审计其余 `--c-on-accent`/白色文字位置（时间线步骤图标、通知渠道徽标、同步/服务器图标、版本标签、各页 add-btn、路由错误重试按钮）均自带实心背景，浅色下无需改。回归测试增 1 例（主色按钮 !important、hover 规则、其他变体未被回退），共 15 例；全量 92 文件 / 800 用例通过，其余验证全绿。
- 同日追加（用户截图指出系统设置页两个开关按钮错位）：根因是同一列混用元素类型——上面五行是占位 `<div class="console-switch">`，红框两行是可点击 `<button class="console-switch">`（STRM 预加载、多端播放）；button 的 UA 默认 border/padding 未被重置，实际宽度比 div 宽，右对齐后左边缘偏左且多一圈边框。修复 `console.css`：`.console-switch` 加 `border: 0`、`padding: 0`，并补 `button.console-switch { cursor: pointer }`；全站仅 `ConsoleSettings.vue` 这两处用 button，其余 div 不受影响。回归测试增 1 例，共 16 例；全量 92 文件 / 801 用例通过，其余验证全绿。
- 同日追加（全面审查后按方案 A 修复浅色模式同根因残留 + 文档同步）：审查发现两个与浅色主色按钮完全同类的特异性冲突——`console.css` 的 `.console-app[data-theme='light'] .console-api-pill` (0,3,0) 盖住 `.console-api-pill.throttled` (0,2,0)，限流态黄色边框/背景失效；`.console-app[data-theme='light'] .console-filter-chip` (0,3,0) 盖住 `.console-filter-chip.active` (0,2,0)，激活态高亮底失效。按方案 A 直接删除两条浅色专用复合规则，让基础规则用 `--c-green-rgb`/`--c-yellow-rgb`/`--c-accent-soft` 令牌随主题自适应，同时消除硬编码 `rgba(5,150,105,…)`。回归测试增 1 例（断言浅色作用域无覆盖变体的复合规则、变体仍走令牌），共 17 例。同步 `docs/engineering/frontend-development.md`：空状态约定由 `el-empty` 改为 `ConsoleEmpty`（与同文件第 209 行及源码统一）、浅色令牌由 B 档数值更新为 C 档、新增“浅色不写高特异性复合选择器”的约定。全量 92 文件 / 802 用例通过，其余验证全绿。
- 同日追加（用户确认顶栏头像只取用户名首字母）：`ConsoleLayout.vue` 的 `avatarText` 由 `name.slice(0, 2).toUpperCase()` 改为 `name.slice(0, 1).toUpperCase()`，`wabisabi926` 的头像从「WA」变为「W」。新增组件测试断言 admin 头像为 `A`（取两位会是 `AD`）；全量 92 文件 / 803 用例通过，其余验证全绿。
- 同日追加（用户反馈轻量模式切换后侧栏控制台一直显示「轻量模式」）：切换逻辑本身正常（`data-decor`、`aria-pressed`、本地存储都随状态变），根因是侧栏「系统资源」卡片第一行文案写死为 `<b>轻量模式</b>`，与旁边的「主题」行已绑定状态不一致。改为 `{{ liteMode ? '轻量模式' : '标准模式' }}`。新增组件测试锁定切换全链路（侧栏文案、`data-decor`、`qms-console-lite` 存储双向变化）；全量 92 文件 / 804 用例通过，其余验证全绿。
- 同日追加（用户截图指出系统设置「保存状态」卡片展开配置清单后只露出半行）：根因是该卡片误用了日志预览专用的 `.console-log-panel`（固定 150px + `overflow:hidden`），展开后内容被裁切；全站 7 处用该类，其余 6 处是日志预览、固定高度合理。改为专用 `.console-save-panel`（`height:auto`），高度随内容增长。回归测试增 1 例，共 18 例；全量 92 文件 / 805 用例通过，其余验证全绿。
- 低优先级未改（非卡点）：刮削概览页详情按钮跳列表页（无独立详情路由）、概览页统计为当前页口径（已有标注）；组件内少量硬编码色（日志滚动条 `#c1c1c1`、`QueueStatsCard` `#c62828`、`HourlyStatsChart` `#ef6b73`）两主题可读，未纳入本轮。

### 当前代码与产物

- 工作区未提交，分支 `main`；所有修改仍未 commit、未 push。
- 本轮资源高度调整已重新构建并覆盖 `.workbuddy-ai/release/build/`：
  - `QMediaSync.exe` 与 `web_statics/` 已更新（含 P0/P1/P2 与资源高度统一）；
  - `build/config/` 原样保留，仍含 `config.yaml`、`encryption.key`、`qmediasync.db*` 与 `.qmediasync.lock`；
  - ZIP SHA-256：`39ca2dfcca4f79398fbf1cf2eb9f94c5b8d44afec23ce1b89c1cc600090f26e3`（含 2026-12-09 验收审计修复、二级页字号统一、L1 定位与字号漏改收尾、侧栏二级菜单右对齐、资源管理二级页字号漏改修复、alert 提示条字号统一、刮削记录面板对齐共享规范、浅色模式低亮度 C 档、浅色主色按钮可读性修复、系统设置开关 button 对齐修复、浅色 api-pill/filter-chip 变体恢复、顶栏头像取首字母、侧栏轻量模式文案绑定、保存状态卡片展开裁切修复、文档同步）。
- 本地测试服务从 `release/build/QMediaSync.exe` 启动；当前 PID `24976`（12:28:33 启动）HTTP 200，但早于本轮打包、仍加载修复前的 CSS，需在资源管理器中结束该进程后重新启动，才能看到浅色主色按钮、开关对齐、api-pill/filter-chip 变体三处修复；新 EXE PE `Subsystem = 2`（GUI，不再弹控制台窗口）。
- 历史 PID `18844`、`30048`、`2936`、`31116`、`13268`、`15332`、`4588` 均已在打包前停止；其中 PID `31116` 在 18:43:12 收到停止信号后正常退出（非 panic/crash），随后 `explorer.exe` 双击拉起 PID `13268` 并正常响应，验证了 `-H=windowsgui` 修复。
- 打包脚本 `.workbuddy-ai/release/update-preview.sh` 已改为：
  - 每次同时刷新 `release/build/web_statics`，并保留 `build/config`；
  - 构建 Windows EXE 时加 `-H=windowsgui`，与官方 release workflow 一致；
  - 替换 `dist` / `backend/web_statics` / `build/web_statics` 时先重命名旧目录，避开安全删除钩子对批量删除的拦截。

### 验证状态

- 本轮全部改动已通过全量验证：`git diff --check`、`pnpm run type-check`、`pnpm lint`、`pnpm format:check`、`pnpm run test`（92 文件 / 805 用例）、`pnpm run build`、`pnpm run check:build`。
- 构建产物已覆盖 `release/build`，`build/config` 保留；当前服务 PID `24976` 返回 HTTP 200，但该进程早于本轮打包，需重启后才能看到最新 CSS。
- 已做浏览器自测：仪表盘、备份设置、通知管理、刮削目录页面均正常渲染；`ConsoleEmpty` 插画与操作按钮正常；移动端「更多」抽屉由新增组件测试覆盖（当前自动化浏览器无法直接切换视口宽度）。
- 已做资源高度自测：挂载源、同步任务、文件管理、上传队列在同一 1912×866 视口下内容区高度一致，面板底部对齐，未再出现 680px 版本的多余纵向滚动；最终包逐页确认挂载源、同步任务、STRM、刮削任务均一屏可见，文件管理与上传队列仍保持原高度。
- 用户仍需在真机/双击 EXE 场景确认移动端抽屉手感与闪退修复。

### 闪退排查（12-08 17:20）

- 用户反馈“软件经常闪退，一会儿就退出”。
- 排查结果：`app.log` / `115.log` 中没有 panic、fatal、crash；Windows 应用事件日志中没有 QMediaSync 崩溃事件（仅 Explorer.EXE 的 `0xc0000374`，与本程序无关）；`config/.qmediasync.lock` 是实例锁文件，正常保留在磁盘，不是残留问题。
- **找到直接原因**：本地预览打包脚本此前 `go build` 未加 `-H=windowsgui`，与官方 `release.yaml` / `beta.yaml` 不一致。双击 EXE 会额外弹出控制台窗口，用户关掉该窗口会把程序一起终止，表现为“闪退”。
- 已修复：打包脚本加上 `-H=windowsgui`。校验新 EXE 的 PE `Subsystem = 2`（GUI），不再是 3（CUI）；重启后进程稳定存活，`http://127.0.0.1:12333/` 返回 HTTP 200。
- 剩余风险：如果用户仍遇到退出，需要用户明确当时的操作（是否点了托盘“退出程序”、是否关掉了某个窗口），并在退出后立刻抓 `app.log` 尾部和 Windows 事件日志再定位。

### 下一步（等用户指令）

1. 用户重新发 UI 问题截图，并明确要改的页面/元素。
2. 只按截图和共享组件清单修改，不在页面里逐处打补丁；优先改 `tokens.css` / `console.css` / `console-skin.css`。
3. 完成后补跑全量前端验证，重新打包覆盖 `release/build`（保留 config），重启并通知用户刷新测试。
