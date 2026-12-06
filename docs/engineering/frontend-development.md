# 前端开发约定

> 职责：定义 Vue 前端的 HTTP 客户端、状态刷新、路由、响应式布局和交互反馈约定。
>
> 权威范围：本文档维护前端实现与协作边界；请求字段和校验见 [请求校验约定](request-validation.md)，SSE 协议见 [实时事件](../architecture/realtime-events.md)，上传和 STRM 状态机见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。
>
> 修改时机：修改页面与类型归属、HTTP 客户端注入、实时刷新策略、路由表结构、路由历史、侧边栏菜单、通用响应式组件、通知渠道热刷新或全局交互约定时必须更新本文档。
>
> 相关代码：`frontend/src/views/`、`frontend/src/components/`、`frontend/src/theme/`、`frontend/src/types/`、`frontend/src/http/`、`frontend/src/api/`、`frontend/src/composables/`、`frontend/src/stores/`、`frontend/src/router/`、`frontend/src/assets/`、`frontend/src/App.vue`、`frontend/src/utils/`、`frontend/eslint.config.js`、`backend/internal/controllers/notification.go`、`backend/internal/notificationmanager/`。

完整同步记录的列表和全局事件使用扫描摘要，详情的任务基本信息／状态流、日志以及结果明细独立加载，覆盖部分完成、扫描不完整及取消。日志共用 `AppLogViewer` 的有界缓冲与历史滚动加载，失败范围通过独立分页请求展示；字段与恢复契约见 [实时事件](../architecture/realtime-events.md)。目录是否可启动按生成终态判断，旧任务后台更新与历史删除不能覆盖新任务的运行态；详情连接／轮询则等待生成终态且后台不再处于 pending/running。列表状态列及展开行使用“状态”，独立详情页使用“任务状态”，结束时间统一使用“结束时间”；这些文案仍对应生成阶段的状态和结束时间。未展开时只在状态列显示主任务状态，不附加后台更新状态；状态列宽为 112px，保留通用单元格边距，桌面和移动端都应完整容纳“扫描不完整”标签。固定生成耗时、文件记录更新结果及总耗时保留在展开行和详情中，后台状态及错误字段分别显示为“文件记录更新”和“文件记录更新原因”。历史未记录和中断的未知终点不推算。历史缺少扫描明细时在展开行和详情中显示“未记录”，不按总数倒推成功／失败数量；业务状态与清理资格见 [同步编排](../architecture/sync-orchestration.md)，实时收敛见 [实时事件](../architecture/realtime-events.md)。

日志工具栏使用拆分式“查看日志”按钮，主操作打开完整纯文本，下拉选择下载；任务结束后保留清空显示。失败明细沿用 `ResponsivePagination` 的小屏布局，每页仍为 100 条，翻页失败保留成功页并重试失败页；文件身份、历史重读与请求失效边界见 [实时事件](../architecture/realtime-events.md#通用日志)。

同步时间线、生成耗时和总耗时优先使用已记录的毫秒值：不足 1 毫秒显示 `<1 ms`，不足 1 秒显示整数毫秒，1 秒至不足 60 秒显示最多两位秒小数并向下截断、去掉尾零；满 60 秒沿用时分秒显示并向下取整到秒。历史毫秒字段缺失或 NULL 时保留原秒级显示，不将其伪装成毫秒精度。开始和结束时间仍显示到秒。

## 目录与类型归属

- 路由页面位于 `src/views/`，按 auth、dashboard、accounts、files、sync、scrape、queues、backup、settings、system 归组。`router/index.ts` 显式懒加载页面；同步包装组件名、路由身份和 KeepAlive 缓存键共同保持页面状态，不能仅因移动文件而改名或改为直接挂载异步组件。
- 复用组件位于 `src/components/` 的现有领域目录：`shell/` 承载应用壳组件（`AppSidebar.vue`、`AppMobileHeader.vue`、`SafeThemeBanner.vue`、`RealtimeStatusBanner.vue`、`DirectoryOperations.vue`）；`common/` 放不含领域请求、HTTP 与 store 依赖的共享 UI 原语与通用控件（例如 `PageHeader`、`PageStats`、`EntityCard`、`SettingSection`、`SettingRow`、`InlineConfirmPopover`、`CopyTextButton`、`SettingsDirtyBar`、`SettingsFeedbackAlert`、`ComponentErrorBoundary`、`CronPreviewInput`、`ResponsiveActionBar`、`ResponsivePagination` 等）；大视图的功能段与弹窗拆入对应领域目录（如 `accounts/`、`backup/`、`files/`、`notification/`、`queue/`、`scrape/`、`sync/`），采用显式单向 props/emits。跨目录引用沿用 `@/` 别名，不建立兼容副本或仅转发的桶导出。首页图表和日志查看器继续按需加载，请求趋势使用原生 SVG，不引入图表引擎；文件名、递归组件名和 scoped 样式保持对应。
- `types/` 只放跨层共享的领域类型：云盘账号、文件浏览、备份、目录监控规则和 115 授权分别使用 `account.ts`、`files.ts`、`backup.ts`、`directoryUpload.ts`、`v115Auth.ts`；其他已有流和记录类型保留。API 专用响应类型就近放在 `api/`；展示配置和控件专用类型留在对应组件旁。API 不从 `components/` 导入共享授权类型。
- 页面内部的表单、弹窗和局部状态仍由当前页面或拆分出的领域子组件协调；`App.vue` 收敛为纯应用装配壳，根节点包裹 `<el-config-provider :locale="zhCn">`（按需引入 `element-plus/es/locale/lang/zh-cn` 统一全站分页与 Element Plus 组件中文文案，不引入额外重型分包），不再静态或动态导入 `stores/backup.ts`、`api/backup.ts`、`ElDropdown` 或 `ElMessageBox`；`<el-main>` 在移动端抽屉展开时绑定 `:inert="isMobile && isMenuOpen"` 防止焦点穿透，并用轻量 `<ComponentErrorBoundary>`（基于 `onErrorCaptured`）包裹 `<router-view>` 插槽提供内联「重试 / 返回首页」恢复 UI。侧边栏“使用帮助”渲染在 `<el-menu router>` 之外的原生 `<button type="button">` 避免触发多余路由导航，退出入口使用门框+箭头内联 SVG 与零依赖原生就地确认气泡（`role="alertdialog"`、`14px` 圆角、`--qms-shadow-pop`，不引入 `InlineConfirmPopover`／`ElPopover`，支持 `:logging-out` 防重入锁、取消／`Escape`／外部 `pointerdown` 及抽屉与路由切换自动收起）；移动顶栏用户菜单使用原生轻量弹层（脱离 `ElDropdown` / `@floating-ui`，不将 `role="alertdialog"` 嵌套在 `role="menu"` 内，取消与 `Escape` 恢复焦点至 `.user-btn` 并随路由切换自动关闭）并在弹层内提供两段式原地退出确认，`App.vue` 透传 `:logging-out="authStore.isLoggingOut"` 并在确认后直接调用 `authStore.logoutWithServer(http)`；全局备份/恢复进度弹窗 `components/backup/GlobalBackupProgressDialog.vue` 通过零依赖信号模块 `composables/useBackupDialogSignal.ts` 与 `defineAsyncComponent` 按需懒挂载。全站主视图（含首页、媒体库、表单、同步记录、同步任务详情与备份记录等）由 `App.vue` 内的 `.qms-main-inner`（位于 `<AppMobileHeader v-if="isMobile" />` 之下，包裹 `<RealtimeStatusBanner />`、`<DirectoryOperations />` 与 `<router-view>`）统一以 `max-width: var(--qms-page-max-width, 1440px); margin: 0 auto;` 居中，移除页面级外层 `max-width` 覆盖及 `--qms-settings-max-width`，全屏运行日志弹窗通过 `.el-dialog.is-fullscreen.log-dialog` 与 `AppLogViewer` 的 `flex: 1 1 auto; min-height: 0` 链路自适应撑满正文，防止底部 `.log-info` 状态栏被裁切；`AnnouncementCard` 在 DOMPurify 清洗后规范化后端富文本中的内联黑字、白底与超大字号，并将红／橙警示色映射为 `--qms-danger`／`--qms-warning` 语义类以保障暗色可读；`HourlyStatsChart` 将请求／限流汇总收敛至副标题、图例与圆形刷新按钮整合至页头右侧、柱条与折线使用渐变填充，并在底部保持单行固定最小高度（`min-height: 40px`、0 CLS、`.chart-detail` 统一 `12px / line-height: 1.4` 居中对齐）与「已锁定 · 再点取消」提示及键盘／rAF 交互契约；使用提示卡片（`.qms-usage-tips`）序号 `1` 与 `2–5` 采用等大 `20×20` 圆形徽章（无 `tabular-nums` 偏置，2–5 补 `--qms-bg-surface` 与 `--qms-border-default` 描边）。新增页面遵循上述归属，职责提取按实际消费和状态边界决定，不预建空目录或为每个函数增加 composable。
- `test/` 按现有测试分类维护，不必镜像页面目录。移动源码时同步 import、mock 和源码契约读取路径，保留行为断言；不新增只检查迁移完成或旧路径不存在的测试。

实际目录树见 [仓库结构](repository-structure.md)。

### 架构门禁与工程准则

- **零依赖 ESLint 分目录架构门禁（`frontend/eslint.config.js`）**（以下导入边界同时拦截静态导入与动态 `ImportExpression`，含字符串字面量与无插值模板字面量；各作用域的 `no-restricted-syntax` 按目录显式叠加组合，防止覆盖通用约束）：
  - 除 `src/http/client.ts`、`src/http/errors.ts` 与类型声明文件外，禁止在 `src/` 直接值导入或动态导入 `axios`（仅允许 `import type`）；`isAxiosError` 由 `src/http/errors.ts` 统一再导出供 `api/backup.ts` 等调用方复用；
  - 除 `src/composables/useDeviceType.ts` 外，禁止通过 `@/utils/`、同级 `./`（如 `./utils/deviceUtils`）或任意多段相对路径（`../`）静态导入 `utils/deviceUtils.ts` 的 `onDeviceTypeChange` 或动态导入 `deviceUtils`；
  - `src/api/` 禁止通过 `@/` 或相对路径静态或动态反向依赖 `components/`、`views/`、`stores/` 及非总线 `composables/`（仅放行零 DOM/Vue 的 `composables/useDirectoryOperationsBus`）；
  - `src/components/common/` 共享原语禁止通过 `@/` 或相对路径静态或动态依赖 `api/`、`http/`、`stores/` 或 `views/`；
  - 全仓禁止通过 `new CustomEvent(...)`、`new window.CustomEvent(...)` 或计算属性中转构造字符串事件总线，跨模块通信统一使用类型化事件模块或 composable。
- **前端工程与 AX 准则**：
  1. **单一信息源**：跨层类型归属 `src/types/`，通用写入反馈与格式化收口至 `src/utils/`（如 `operationFeedback.ts`、`timeUtils.ts`），不在多页复制局部定义；
  2. **显式单向数据流**：拆分后的领域子组件通过 props 接收数据、通过 emits 上报意图，禁止子组件直接修改 prop；
  3. **请求代次与生命周期收敛**：异步加载与轮询使用 `useActiveRequestGate`（暴露 `isActive()` 并在 `onDeactivated`／`onBeforeUnmount` 自动使在途请求失效、`onActivated` 恢复活跃；`createActiveRequestGate` 仅作为底层辅助与单元测试缝隙，`stores/backup.ts` 等非组件 store 使用 `pollingGeneration` 等代次计数配合 `onScopeDispose` 清理）／generation 令牌与 `AbortController` 隔离过期响应，跨异步操作使用 `useOperationContext`，Cron 下次执行时间预览与同步／刮削目录双向关联弹窗分别收口至 `useCronPreview` 与 `useDirectoryRelationDialog`，作用域设置通知与大表格单例虚拟提示分别通过 `useScopedSettingsFeedback` 与 `useVirtualTooltip` 在失活、卸载或上下文变更时自动清理或失效，并清理定时器、监听与飞行请求；
  4. **零魔法事件与无隐式副作用**：跨模块协调通过类型化 composable 或轻量信号模块完成（如 `useDirectoryOperationsBus`、`useBackupDialogSignal`），不依赖全局字符串事件；
  5. **按需隔离与首屏最小化**：非首屏重型弹窗、图表与按需 Element Plus 运行时模块保持异步拆包，`vite.config.ts` 的 `elementPlusRuntimeImportPlugin` 在非测试构建中为重写的 `ElMessage` / `ElMessageBox` / `ElNotification` 自动补齐 `style/css` 导入（并将 `notification` 并入 `vendor-element-feedback` 异步分包，避免拖入首屏主包）；
  6. **低配机渲染克制**：大表行内浮层采用单例共享实例，避免热路径 `backdrop-filter`、`transition: all`、`transition: box-shadow` 或逐帧 `max-height` 动画，所有动效遵守 `prefers-reduced-motion: reduce`；
  7. **契约优先验证**：测试与注释保护公开行为、安全护栏与状态不变量，不固化易碎样式数值或内部实现细节。

## 媒体库设置

`/settings/media-library` 是唯一菜单入口，通过共享 `PageHeader #actions` 右侧 `el-segmented` 在 `#emby`、`#jellyfin`、`#fnos` 之间切换（由 `App.vue` `.qms-main-inner` 统一采用 `--qms-page-max-width: 1440px` 居中，不设页面级 `max-width` 覆盖或叠加内层 `860px` 限宽）；未知 hash 回到 Emby。旧 Emby/Jellyfin/飞牛设置路径重定向到对应标签并保留 query。切标签使用 `router.replace`，本页在 App.vue 使用稳定路由缓存键，不按 hash 重建整个页面；三个子面板使用 `v-if="visited.has(...)" v-show="activeTab === ..."` 首次懒挂载并保活，切换端点不销毁未保存草稿。

Emby 和 Jellyfin 各挂载一个 `MediaServerSettings` 实例，首次访问时加载，之后保留各自草稿与已保存配置；飞牛使用 `FnosProxySettings`。`api/mediaLibrary.ts` 封装固定产品接口和保存结果，`MediaWebhookSettings` 只维护通知设置与插件指导，`MediaSyncStatus` 只接状态和动作（头部接入 `SettingSection #actions`）。三端设置子面板与全站纯表单配置页（`AppStrmSettings`、`AppThreadSettings`、`AppTmdbSettings`、`AppAiSettings`、`AppLogSettings`、`AppProxySettings`、`AppBackupSettings`、`AppUserSettings` + `TwoFactorSettings`、`AppAppearanceSettings`）统一复用 `SettingSection` + `SettingRow` + `ResponsiveActionBar(embedded)`（末卡内嵌底栏、消除双卡嵌套；配置页数字步进器统一 `controls-position="right"` 紧凑宽度与单位）。`useMediaLibrarySyncStatus` 独立管理轮询、请求合并、失活令牌、可见性和卸载清理。

隐藏标签暂停状态轮询，在途有效保存仍归本端完成；重新激活只补读状态，不覆盖草稿。卸载后旧加载、保存和状态回调不得回写或创建 timer。保存成功的 `warnings` 通过作用域通知展示，前端不消费兼容字段 `restart_required`，提交后应用警告与后续回读失败分别以独立作用域通知说明，不能写成数据库保存失败。Jellyfin 不展示代理、脚本或预加载设置；飞牛保留本端运行状态和保存后立即应用的语义。

同步状态查询错误显示在同步状态区，使用既有状态请求的错误结果，不覆盖保存结果或应用警告；查询恢复只清除自身错误。配置回读失败仍单独说明，后台状态变化不滚动保存反馈。开始保存、提取或启动同步时使此前的选库请求失效，旧响应不得覆盖本次操作反馈；保存后重新发出的选库请求仍按配置回读结果处理。

选库 API 返回领域结果 `{ libraries, warnings }`，成功清单仍更新选项，清理已删除库记录的警告显示在现有反馈区。保存后的刷新将警告追加到已保存说明和原应用警告；没有新警告时保留原反馈。选项和警告共同受选库请求门控保护，迟到或卸载后的响应不得回写。

115 特殊同步根选择透传目录接口的 `root_path_parts`，实际存放目录预览使用服务端 `local_relative_path`／保存后返回的 `root_local_path`。更换来源、账号或根时同步清除旧组件；前端不复制文件系统名称转换，也不补查网盘详情。

## 组件和请求边界

- Vue 代码使用 Composition API 和 `<script setup lang="ts">`。组件、页面和 composable 的通用类型约定见 [AI 编码助手工作说明](ai-assistant.md#前端约定)。
- `frontend/src/http/client.ts` 维护唯一 Axios 实例的超时、Cookie 凭据、CSRF 请求头和认证失效处理。`main.ts` 负责配置该实例并通过类型化 `httpKey` 提供给应用；组件和 composable 通过 `useHttpClient()` 取得实例，不使用 Axios 静态对象、字符串注入键或可选链绕过未初始化错误。
- 目录保存、删除、监控扫描和相关定时开关通过领域 API 的 `Prefer: respond-async` 提交，沿用普通提交请求超时；满足立即保存条件时返回普通成功响应，需要后台协调时 HTTP `202` 表示已提交。同步和刮削目录表单在后台受理后提示「已保存」，复用现有 `ElMessage.success` 默认绿色成功样式，默认 3 秒自动关闭；这是展示文案；普通响应表示配置已提交，`202` 表示已受理，运行配置应用均在后台处理。同步响应保留服务端成功文案及原有「编辑／添加成功」回退，请求错误和警告保留原有展示。删除、监控扫描及定时开关仍显示受理提示。公共「目录操作」组件位于 `components/shell/DirectoryOperations.vue`，通过零依赖类型化总线 `composables/useDirectoryOperationsBus.ts` 接收提交并通知终态刷新；组件暂时隐藏入口、展示面板及完成、警告和失败提示，仅在目录相关路由或存在未终态/刚提交操作时按需订阅全局 SSE `directory_operation_changed`，并在 `document.hidden` 时暂停轮询与后台刷新、恢复可见后立即收敛，单条状态补查遇到 `404` 时从追踪集合剔除而不阻塞同批完成通知或永久保持轮询，确认终态后静默刷新目录列表，离开页面只取消未完成查询。提交结果未确认时不自动重发，完整契约见 [后台目录操作](../reference/sync-path-api.md#后台目录操作)。
- 业务领域请求封装放在 `frontend/src/api/`；不要在其中加入 Axios 拦截器或全局客户端配置。不要为客户端设置全局 `Content-Type: application/json`：对象请求由 Axios 序列化，上传请求保留自己的 `multipart/form-data` 配置。
- 需要响应窗口尺寸变化的组件使用 `useDeviceType()`，由 composable 统一注册和清理监听。`frontend/src/utils/README.md` 只说明 `deviceUtils.ts` 和其他工具自身的局部 API。
- 分页页面使用 `components/common/ResponsivePagination.vue` 承担布局和事件透传；页面自身保留页码、每页数量和数据加载状态。
- 记录列表页面复用 `components/records/ResponsiveRecordTable.vue`：组件在内层 `<el-table>` 直接内置公开地标类 `.qms-table`（调用方不得重复传入 `class="qms-table"` 透传到外层卡片容器），支持 `#actions`、`#expand` 与 `#empty` 自定义插槽及 `detailCopyableKeys` 详情一键复制，操作列 `#default="{ row, $index }"` 通过 `$index >= 0` 守卫防止 Element Plus `ElTableColumn` 探测渲染在 `.hidden-columns` 中挂载 `row={}` 的幽灵按钮，行点击展开同时忽略 `.qms-inline-confirm`；并通过 `defineExpose({ clearSelection, toggleAllSelection })` 暴露原生表格选区清理与全选切换方法；接入 `useStableList`（`mergeStableList` 原地复用行对象引用）且开启多选的页面，在批量操作完成、切换筛选／分页或退出批量模式清空选中态时，必须同步调用表格 ref 的 `clearSelection()`，防止 `el-table` 内部缓存的旧行引用在后续勾选时被静默复活。
- 接口速率页的“同时上传任务数”复用现有设置读写接口，输入范围来自 `THREAD_LIMITS`，保存前再次检查整数和范围；清空或非法输入不能直接提交。保存后的并发变化和暂停语义见 [上传队列并发](../operations/configuration.md#上传队列并发)。
- STRM 全局设置和同步目录的桌面 / 移动表单共用 `StrmRegexInput.vue`。正则输入、说明与示例由该组件维护，不能复用会裁剪空格和拆分分隔符的扩展名输入；预检与保存错误边界见 [STRM 正则预检](request-validation.md#strm-正则预检)。
- `MetadataExtInput.vue` 与 `StrmRegexInput.vue` 统一使用“已有标签 + 添加”入口，点击后展开并聚焦当前控件的输入框；添加成功后清空并收起，校验失败保留输入和错误提示。输入框使用 Element Plus 默认尺寸，桌面最大宽度为 `680px`，移动端占满可用宽度；标签统一间距与内边距，长内容允许换行，正则保留等宽字体和原始空白。匹配与继承含义常驻，正则语法细节及示例使用原生 `details` 折叠；列表编辑方式不改变各自的解析和保存语义。
- 两个标签输入通过可选的 `clearable` 属性和 `actions` 插槽提供局部操作，`disabled` 同时约束添加、删除和清空。STRM 表单使用小尺寸 `primary/plain` 导入按钮和 `danger/plain` 清空按钮，沿用标签区域的换行与间距；草稿展开时操作仍可达。清空使用就地确认，取消保留草稿，确认后清空当前列表与草稿并恢复添加入口焦点；导入和清空均由页面保存后生效。其他调用方不启用 `clearable` 时保持原交互；业务语义见 [STRM 列表与继承](../operations/configuration.md#strm-列表与继承)。

### API 响应与请求错误

| 位置 | 职责 |
| --- | --- |
| `http/` | Axios 配置、Cookie / CSRF、认证失效处理，以及纯错误分类、安全文案和诊断信息解析。 |
| `api/` | 接收现有 `AxiosInstance`，封装领域接口、参数和响应类型、专用超时，以及领域数据或操作反馈提取。 |
| composable / store | 加载状态、轮询、取消、会话状态和操作时序。 |
| 页面及展示辅助 | 操作名称、表单交互和成功／失败提示。 |

`api/response.ts` 验证公共包络和正文 `status` 与真实 HTTP 状态一致，完整保留成功的 `data/message/warnings`。领域查询继续提取业务数据，需要反馈的操作保留消息和警告。`null`、`false`、`0`、空字符串和空数组按领域契约保留，不能通过真假判断成功。所有自有普通 JSON API 共用 [公共响应契约](../reference/api-response.md)，不保留通知专用数值码或嵌套请求错误兼容；字段错误和应用警告均从顶层读取。

已有操作反馈的写入接口复用 `SettingsSaveResult` 传递消息与警告；响应还包含配置、运行状态或任务回执时，保留原领域数据并附带这两项元信息，不能在 API 层只取 `data` 后丢弃反馈。页面继续使用原提示条或消息提示，优先显示服务端非空 `message`，缺省时使用操作级回退，应用警告显示在同一反馈中。STRM 等需要说明后续生效时机的操作仍保留其领域说明。

页面连续执行多个写入时，后续请求失败的原反馈应同时保留已经确认保存的事实、警告和后续请求的安全错误。例如 OpenList 连接配置保存后账号备注冲突，保留已保存说明及表单输入，由用户核对后重试。

`http/errors.ts` 只解析错误，不直接弹窗；需要“记录诊断并弹出错误提示”的页面使用展示层 `utils/httpErrorNotification.ts` 的 `notifyHttpError()`，它在 `shouldNotify` 为真时输出诊断并调用 `ElMessage.error`，返回解析结果供调用方继续使用。分类优先排除取消与超时；Axios 实例开启 `transitional.clarifyTimeoutError`，只有 `ETIMEDOUT` 与 fetch 的 `TimeoutError`（含读取正文阶段）归为超时，浏览器中止产生的 `ECONNABORTED` 不冒充超时；只有明确的请求传输失败才属于无响应，普通程序异常不能因缺少 `response` 被归为网络问题。已知顶层机器码用于区分来源、CSRF、认证和恢复回执失败；未知机器码按真实 HTTP 状态回退，不按任意文案猜测。诊断只输出筛选后的方法、安全路径、状态、机器码和安全实例标识。

合法自有错误包络默认显示安全的非空 `message`（包括 HTTP `5xx`），领域 API 的 `publicMessages` 仅保留字段名本地化等实际改写；空消息使用操作级回退说明。服务端拼接上游错误时复用 `helpers.RedactSensitiveLog`，必要时传入已知密钥，清理路径或原文中的凭据回显。程序异常、传输错误、HTML 和非包络网关错误使用公共安全回退；原始错误响应保留供领域读取已受理／删除等部分结果，不直接整段展示。成功消息优先取服务端非空文案，缺少时用操作级回退，不新增全局成功弹窗。

- 来源失败引导检查访问域名、协议和端口的转发配置，不能把其他 `403` 都归为来源问题；部署排查见 [浏览器写入请求被拒绝](../operations/reverse-proxy.md#浏览器写入请求被拒绝)。
- CSRF 失败提示刷新页面后重试，持续失败时再重新登录；无响应提示检查网络、服务状态或访问配置，不直接认定断网。
- `DATABASE_MAINTENANCE` 使用明确的恢复维护提示，引导等待恢复结束并重启服务；登录与会话查询同样适用，不归为通用服务器处理失败，也不引导仅刷新页面解除维护。
- 写入超时表示结果未确认，应先检查操作是否生效；不自动重发写入请求。`404` 与 `405` 分别表示资源／接口不存在和请求方式不受支持，不直接断言版本不一致。
- `429` 从有效的 `Retry-After` 响应头读取等待秒数，不解析产品文案；缺少有效等待秒数时，合法自有错误包络可使用安全说明，其他响应使用通用限流提示。不能直接显示 Axios 英文异常、HTML 错误页或程序内部异常。
- 登录凭据失败固定显示“登录失败”，不透传账号、密码或验证码的具体原因。认证 API 和 store 保留 `skipAuthInvalidation` 及登录后的 Cookie 确认流程，匿名会话查询仍是正常结果，详见 [认证与浏览器会话](../architecture/authentication-sessions.md#浏览器会话与-csrf)。
- 认证拦截器对同一轮并发失效只清理、提示和跳转一次；已处理的失败须保留可识别标记及原 HTTP 信息，页面不再重复提示。主动取消也不提示失败。
- 页面保留失败时的输入，不执行成功回调或成功跳转。同一次失败只选一种展示方式；已有错误提示条时优先复用，普通列表操作可使用消息提示。
- 诊断输出只允许筛选后的请求方法、接口路径、HTTP 状态、机器错误码和已验证的安全 `instance`，不输出完整异常、响应体、请求体、Cookie、Token 或 URL 查询参数及片段。

刮削设置、记录和目录请求分别由 `api/scrapeSettings.ts`、`api/scrapeRecords.ts`、`api/scrapePaths.ts` 管理。保存、删除、重新识别、启停及关联操作均在确认业务成功后更新成功状态或导航；请求失败保留输入。AI / TMDB 设置首次读取失败使用页面内 `SettingsFeedbackAlert` 重试提示条，保存与连通性测试分别通过独立 scope 的 `ElNotification` 展示，失败与警告通知持久保留到下一次同域操作或用户关闭，较早的成功通知定时关闭不会清除之后的错误。TMDB 连接测试的成功响应 `data=false` 表示第三方连接测试失败，不能与请求在 QMediaSync 来源或 CSRF 校验阶段被拒绝混为一谈。

刮削记录导出沿用浏览器通过 `window.open(url, '_blank')` 打开下载地址的方式（不传 `'noopener,noreferrer'`，以免按 HTML 规范返回 `null` 误判弹窗拦截），并在打开后置空 `popup.opener = null`；公共 Axios 错误层不能捕获该下载的 HTTP 失败；打开地址失败不能直接提示为网络故障；`window.open` 返回空值时说明下载窗口被浏览器阻止，不提示导出成功。

刮削目录编辑须在详情成功读取后才允许保存；加载失败保留页面内说明和重新加载入口。关联同步目录窗口必须同时读到候选目录和当前绑定后才允许保存，不能把读取失败视为空绑定。关闭窗口或切换目录后，旧读取和保存结果不得修改新窗口的选择、提示或可见状态。

刮削目录收到连续实时事件时合并状态刷新请求，避免每个媒体项完成都发起并发查询；连续后台读取失败最多提示一次，成功读取后才允许提示下一轮故障。读取失败保留已有快照，页面停用或卸载后旧请求不得回写状态、弹出错误或继续补发请求。

账号查询、增删改和云盘授权的底层请求统一放在 `api/accounts.ts`。二维码授权和 APP ID 搜索的响应式状态、轮询、取消及旧请求保护继续由原 composable 管理；请求封装不能改变授权会话传递或页面生命周期。账号新增在请求开始前锁定提交按钮，完成后释放；无法取得响应时通过公共解析处理，不能直接读取不存在的错误响应。账号及授权失败不得记录请求体、OAuth 参数或其他凭据；业务状态语义见 [账号授权与更换](../reference/account-authorization.md)。

账号状态查询的结果、错误提示和加载状态只属于发起请求的当前账号行。列表刷新、删除或页面卸载后，旧请求不得通过原数组下标访问新列表；同一账号的新请求开始后，旧请求也不能覆盖其状态或结束其加载提示。用户手动检查失败正常提示，后台批量检查保持静默。

APP ID 搜索结果及分页位置必须归属于同一关键词。新关键词查询失败时不得继续用旧结果的偏移量加载新关键词；同一关键词的分页失败则保留已加载结果，允许重试当前页。`V115AppIdSelect` 不向 `<el-select>` 绑定 `:loading`（避免搜索与「加载更多」期间下拉列表塌陷为单行加载占位），而是在下拉 `#header`（`.v115-select-header`）左侧保留检索提示、右侧在加载期间常驻非塌陷状态文案（`搜索中…` / `加载中…`，消费 `--qms-text-secondary` 与 `--qms-brand`）；`#footer` 的「加载更多」按钮保留自身 `:loading` 并通过 `@mousedown.prevent` 阻止点击抢夺输入框焦点；关键词搜索在途期间（`loading && keyword && remoteOptions.length === 0`）通过 `settledOptions` / `renderedOptions` 保留上一组已结算选项并叠加 `.is-refreshing` 柔淡状态，待请求结算（`!loading`）后立即切回精确 `selectOptions`，确保失败或空结果时仍按既有契约清理过期选项并就地展示安全错误。

Emby/Jellyfin、出站代理、用户与安全设置、通知渠道分别通过对应领域 API 读取和保存；STRM、线程、日志和 Cron 预览由 `api/systemSettings.ts` 封装。设置保存失败保留输入，复用作用域通知更新当前域提示，不再重复弹出相同错误；来源或 CSRF 拒绝不得归为第三方连接测试失败。保存成功后的回读失败须在独立 `:readback` 作用域通知说明加载或刷新失败，不得被随后写入的成功说明覆盖或覆盖已有的应用警告；代理的应用警告保留，回读失败另行显示；线程组的应用警告不被成功提示清除计时器删除。刮削目录的保存、定时开关和删除显示已提交后的应用警告，不回滚已保存开关。每个媒体服务器面板的保存（含回读）、提取媒体信息与启动条目同步共用本端主通知域 `media-library:${serverType}`（回读失败另归 `media-library:${serverType}:readback`），任一请求在途时禁用另外两类操作，避免后到的成功说明覆盖另一操作的失败。通知规则开关按行内渠道 ID 提交，因此规则窗口切换渠道时先清空旧规则，只接受当前窗口代次的读取结果，关闭后重开同一渠道也会使旧结果失效；读取失败时不得保留其他渠道的规则。用户凭据、两步验证和设备撤销的成功行为见 [认证与浏览器会话](../architecture/authentication-sessions.md)。

媒体库（Emby／Jellyfin 与飞牛影视）、接口速率、STRM、日志、用户与安全（含 `TwoFactorSettings` `user-settings:2fa` 作用域）、备份设置、TMDB、AI 和代理等全部 10 个设置视图的保存、连通性测试、媒体信息提取、条目同步启动以及保存后回读／选库告警与失败反馈，统一通过 `utils/settingsFeedback.ts` 的 `notifySettingsFeedback`（并经 `buildSettingsSaveFeedback` 统一把 `SettingsSaveResult` 构造为成功／警告反馈）路由到右上角 Apple 风格 `ElNotification` 浮动通知（由 `tokens.css` 的 `:root .el-notification` 与 `.qms-settings-notification--*` 提供不透明 `--qms-bg-surface` 衬底、语义边框与 `<=768px` 响应式宽度，移动端通知自动避让 `.qms-mobile-header`）：支持按 `scope` 替换同域旧通知，并在发起新操作时（位于客户端表单校验通过之后）调用 `closeSettingsNotification` 清理同域及关联 `:readback` 过期通知，并在视图失活／卸载（经 `useScopedSettingsFeedback` 绑定组件挂载与 KeepAlive 激活生命周期自动关闭并拦截过期通知）、媒体库标签切换（`MediaServerSettings` 与 `FnosProxySettings` 通过各自 `watch` 在标签失活时关闭当前通知，但不阻断在途保存完成后的反馈）与路由完成跳转后（经零依赖 `settingsFeedbackRegistry`）同步关闭未决通知；`success` 与 `info` 按裁剪后描述长度自动采用 3.5 秒（`< 28` 字符）或 5.5 秒（`>= 28` 字符）关闭，`warning` 与 `error` 默认持久停留（`duration: 0`），全程不触发视口滚动也不转移焦点（已移除 `composables/useFeedbackScroll.ts`、`autoReveal` 与强制 `scrollIntoView`）。`components/common/SettingsFeedbackAlert.vue` 仅保留用于首次配置读取失败的页面内持久重试提示条及 `AppAppearanceSettings` 的实时自定义 CSS 校验／性能警示（纯展示型持久错误／警告提示条，无自动关闭计时器；未显式传 `role` 时 `error` 默认 `alert`、其余默认 `status`）。使用 `ElMessage` 的页面不接入此行为。

有显式保存流程的设置页统一使用 `composables/useSettingsDirty.ts` 与 `components/common/SettingsDirtyBar.vue` 跟踪未保存更改：`useSettingsDirty` 在加载成功与保存成功后通过 `markSaved()` 拍下深拷贝基线，用深比较（`isSettingsValueEqual`）计算 `isDirty` 与 `hasSnapshot`；快照为空时 `isDirty` 恒为 `false`，避免加载中或首次加载失败误报。支持 `normalize` 归一化比较、`reset()` 清空基线及 `discard()`（或自定义 `restore`）把基线深拷贝写回表单；保存请求前通过 `cloneSettingsValue` 拍下提交快照并在保存成功后立即 `markSaved(savedSnapshot)`，防止保存期间修改草稿或后续回读失败导致脏状态错乱。`SettingsDirtyBar` 在 `dirty` 为真时吸底展示「放弃更改 / 保存设置」，采用 `--qms-brand-border`、`--qms-shadow-pop` 与 `<Transition>` 进出场过渡（遵守 `prefers-reduced-motion: reduce`），保存按钮使用 `type="primary"` 并遵守首次加载失败禁保存契约。

STRM 设置、媒体库（Emby／Jellyfin）、备份设置、同步目录表单与刮削目录表单 5 处 Cron 表达式输入统一复用 `components/common/CronPreviewInput.vue`，收口输入框、常用示例（采用 `components.css` 共享 CSS Grid 原语 `.qms-code-example-list.qms-code-example-list--with-action` 对齐列宽、移除说明前的 `- ` 前缀并附带 `CopyTextButton`）与下 5 次执行时间预览；组件提供 `update:modelValue` / `blur` / `change` 事件及 `#input`（供备份设置嵌入 `CronSelector`）与 `#help` 插槽，其中前 4 处下次执行时间预览统一收口至 `composables/useCronPreview.ts` 管理防抖、`useActiveRequestGate` 请求代次隔离、错误解析与失活／卸载清理，刮削目录表单仍调用 `validateScrapePathCron` 展示 Cron 描述。同一共享列表原语 `.qms-code-example-list` 同时复用于 `StrmRegexInput.vue` 正则语法示例与 `NotificationChannelFormFields.vue` 的 Webhook 变量／格式示例，`AppDatabaseRepair.vue` 报错示例行同步在桌面端以定宽左列对齐错误代码胶囊、窄屏回落换行。

AI、TMDB、代理、媒体库、线程、日志和 STRM 配置首次读取失败时禁止保存默认值，并提供重新加载入口；仅在读取成功后允许保存，关闭错误提示不能解除保存限制。已有配置保存后的回读失败不撤销此前的加载成功状态，保留用户输入和后续手动保存能力。AI / TMDB 保存和连接测试的浮动通知支持关闭，之后的新错误仍须正常显示。 AI 保存与连接测试复用当前草稿参数，测试携带当前 `ai_timeout`，不另维护缺少超时的测试载荷。

两端配置回读与媒体库查询分别处理：配置读取成功即可保存，仅在启用同步且选择部分媒体库时读取媒体库列表（关闭同步时使在途选库请求失效并重置 Cron 预览）；媒体库失败保留“已保存”的上下文。同步状态轮询连续失败只提示一次，成功后复位并继续跟踪任务。媒体库和 STRM 的 Cron 错误显示在字段下方，不覆盖保存或同步提示；输入变化立即废弃旧结果，STRM 在停止输入 300 毫秒后查询。

飞牛影视位于「系统设置 → 媒体库 → 飞牛影视」，复用媒体库共享 `PageHeader`、现有 `ResponsiveActionBar`、表单和按钮样式，启用项使用「启用反代」。运行状态位于 `PageHeader` 后、表单前，只显示状态标记和必要的错误／未应用提示，不展示连接示例、“已保存配置”行或地址说明灰字。保存结果通过右上角 `ElNotification`（`fnos-proxy` 作用域）展示，复用其他设置页统一通知模式；首次读取失败仍保留页面内提示条。`api/fnosProxy.ts` 只保存 `enabled`、`fnos_url` 与 `path_mappings`，不提供自定义端口或 HTTPS 开关。首次读取失败禁止默认值写回，保存失败保留输入；保存响应同时返回配置与实际运行状态。数据库已保存但应用失败仍为成功响应加警告，页面显示警告，提示处理原因后再次保存；不得误报数据库保存失败或要求普通保存后重启。遗留 `restart_required` 只表示配置未应用，状态按 `runtime` 展示。进入和保存后读取，不新增 SSE 或轮询。映射复用本地 `DirectorySelector`，只回填当前行，取消、删行或过期选择结果不得修改其他行；飞牛端路径仍手填。配置变化会中断本模块播放及 WebSocket，应在表单说明中告知；同配置健康保存不中断。接口与状态语义见 [飞牛影视反代 API](../reference/fnos-proxy-api.md)。

同步目录的查询、聚合保存、启停、关联与目录监控扫描由 `api/syncPaths.ts` 封装。字段错误保留字段名和规则 `client_id`，保存成功的警告仍按成功后的补偿信息展示；未知内部原因使用安全说明。列表、监控规则及状态读取只接受当前页面和当前列表代次的结果；连续后台状态刷新失败只提示一次。详情或关联读取失败时不得用默认空值覆盖原配置。创建超时或幂等冲突后的手动重试继续使用原幂等键，规则见 [同步目录聚合 API](../reference/sync-path-api.md)。

同步目录的关联刮削窗口与刮削目录的关联同步窗口统一复用 `composables/useDirectoryRelationDialog.ts`，均必须同时读到候选目录和当前绑定后才允许保存，失败时提供重试。读取与保存结果只能作用于发起请求的那次窗口；关闭、切换目录、失活或卸载后，旧响应不得覆盖新选择、解除保存限制、清除新请求的加载状态或关闭新窗口。

下载和上传队列分别通过 `api/downloadQueue.ts` 与 `api/uploadQueue.ts` 访问 HTTP 接口。写入成功后刷新失败只说明快照未刷新，不把已完成的操作误报为失败；同一刷新失败只提示一次。取消和已处理的认证失效保持静默，刷新继续遵循原有请求合并、分页、筛选和生命周期约束。

`GET /api/version` 使用公共响应包络；`api/systemInfo.ts` 解包后校验 `data.version` 并返回版本对象，页面继续保留原有平台判断与版本展示。

文件列表、目录选择、创建与删除、删除 / 移动 / 复制（批量与单个）、单个重命名和手动 STRM 生成（单个与批量）通过 `api/files.ts` 请求；同步记录通过 `api/syncRecords.ts` 请求。参数位置、专用超时、分页和过期请求保护保持原接口约定。文件管理的批量操作由工具栏“批量操作”开关进入，选择范围限当前页，切换账号、切换目录、翻页、刷新、退出批量或切换桌面 / 移动布局时清空选择；布局切换同时关闭尚未提交的批量确认和目标弹窗，已提交请求继续处理返回结果；批量请求按 `{ parent_id, file_ids, account_id }` 提交，移动 / 复制另带 `target_parent_id`，所有操作沿用页面既有代次保护，防止执行期间切换上下文后误操作新目录。移动和复制同时提供单个入口，由行内操作菜单发起，`file_ids` 传单元素并复用相同接口与目标目录弹窗，单项操作成功后的自动刷新保留当前页仍存在的批量选择，已消失条目的选择必须清除，不能留下可继续提交的隐藏选择。网盘删除 / 移动 / 复制的同名冲突不覆盖，由网盘服务端处理；重命名只支持单个条目，在行内操作菜单中发起；请求成功后才关闭输入弹窗，失败保留新名称以便修正重试，提交期间拒绝重复确认和关闭，取消不发出请求。115 文件列表的目录与文件顺序沿用网盘接口返回，百度网盘与 OpenList 同样不额外重排；刮削整理与生成 ED2K 功能未实装，行内入口已隐藏，实装后恢复。移动 / 复制弹窗另提供账号根目录入口，115 提交 `"0"`，百度网盘和 OpenList 提交 `"/"`，不改变共享目录选择器的根目录限制。OpenList 后台任务只提示已提交，并引导到 OpenList 查看最终结果，完成后点击刷新更新文件列表；响应契约见 [请求校验约定](request-validation.md)。移动端行内按钮允许换行，换行后左对齐并保持行列间距。目标目录弹窗的来源类型和账号在打开时快照，关闭后保持不变，避免触发目录选择器以空 `source_type` 重新加载。手动 STRM 提交期间拒绝重复提交，失败时保留已选目标，成功后才关闭选择器；批量 STRM 生成复用同一个目标目录弹窗并快照提交列表，对每个选中项顺序调用现有手动同步接口（不新增批量端点），提交期间切换目录或账号即中止剩余提交，全部成功提示提交数量，部分成功汇总成功与失败数量后关闭弹窗，全部失败保留弹窗和已选目标以便重试；目录选择器其他调用方沿用原有选择后重置行为。

新建文件夹及单个或批量移动 / 复制提交期间，弹窗的关闭按钮、Esc、取消按钮及目录选择器内操作（经 `:submitting` 禁用）均不能关闭弹窗或清除操作上下文；响应返回后仍须显示结果、按原规则清理选择并刷新列表。切换账号、目录或离开页面继续沿用上下文失效保护。

文件管理继续使用普通 `el-table` 与现有分页，采用 Finder 风格通栏 `hairline` 布局（左侧 `FileAccountSidebar` 宽 `236px`，仅在账号存在 `token_failed_reason`、`authorized === false` 或 `deprecated` 异常态时于次行右侧展示 `授权失败` / `未授权` / `已停用`，健康已授权账号不显示冗余状态文字，文件／文件夹图标套 `30px` 圆角柔光底块，面包屑上级使用 `--qms-brand` 与 `›` 分隔，工具栏 `.file-manager-toolbar-actions` 在「批量选择」、`BrowseSortControl` 与「刷新 / 新建文件夹」操作组之间使用 `1px × 16px` `--qms-hairline` `.toolbar-divider` 分隔并在 `<=768px` 移动端隐藏，批量条 `FileBatchBar` 通栏嵌入 `--qms-brand-soft` 浅蓝条并使用 `.qms-btn-tinted-danger` 删除钮）。桌面和移动端的原生选择列常驻，退出批量时收窄并隐藏内部控件，使勾选框不可点击或键盘聚焦；不能通过插入／删除首列切换批量模式，否则 Element Plus 的单元格索引变化会重建图标和菜单。退出后晚到的非空选择事件须同时清空原生表格，避免延迟全选恢复隐藏选择。行内操作按钮采用中性默认样式（将品牌蓝留给「新建文件夹」），操作菜单采用整表唯一的单例共享 `FileOperationMenu`（`components/files/FileOperationMenu.vue`，`12px` 圆角、`DELETE` 项着 `--qms-danger` 警示红、虚拟引用触发、桌面端同步接入 `@row-contextmenu` 通过 `openAtPoint` 坐标定位并在菜单顶部单行截断展示当前条目名，展开时监听 `Escape` 与外部 `pointerdown`、关闭或卸载时清理），避免 200／500 行场景为每行挂载独立 `ElDropdown` / popper 实例，同时接收稳定行对象向父组件派发操作事件并复用上下文保护；文件夹名称使用原生按钮支持桌面与移动端单击／轻点直接进入目录（保留行双击），移动端表格支持整行轻点展开（忽略按钮、复选框与文字拖选），面包屑末尾当前目录标记 `aria-current="page"` 且点击不重复刷新。批量开关（工具栏「批量选择 / 完成」切换钮）本身不发列表请求；该优化避免重建与浮层膨胀，但普通表格仍渲染当前页全部行，200／500 条时仍有布局成本。

文件管理在非根目录的表格上方提供共用的“返回上级目录”导航行，使用返回图标及原生按钮，桌面、触摸和键盘均可操作；空目录也保留入口，根目录隐藏，列表加载／刷新期间禁用。导航复用面包屑祖先链，每次只返回一级并回到第一页，沿用切换目录时的选择清理和过期请求保护。导航行独立于文件列表数据，不计入总数和分页，也不参与排序、勾选或任何文件操作。

批量删除、单个或批量移动 / 复制请求发出后失败，页面保留原错误提示、清空旧选择并强制重新读取操作目录，避免部分生效后的旧条目仍可直接重试；移动 / 复制同时关闭目标弹窗，须重新选择后才能提交。刷新失败另提示列表加载失败，前端不自动重发写入。复制不会移除源条目，源目录刷新不能证明复制是否完成，重试前仍须核对目标目录或 OpenList 任务结果。取消确认或提交前上下文失效不触发刷新；请求发出后切换账号、目录或离开页面，旧请求不得刷新或清空新上下文的选择。

备份恢复与系统更新分别由 `api/backup.ts`、`api/update.ts` 封装。请求失败不得启动成功后的轮询或关闭输入，取消更新失败不得停掉进度查询。取消接口只作用于仍在下载的更新任务；上一轮已结束、新任务尚未换入时返回“未开始更新”，不改写旧终态，也不使随后确认的启动失效。下载完成进入安装与取消在同一把锁内判定，进入安装后返回“正在安装更新，无法取消”，页面也只在下载中显示取消按钮。不支持在线更新的运行方式在发起在线更新时即返回“当前运行方式不支持在线更新，请手动下载安装”，支持范围见 [部署与持久化](../operations/deployment.md#发布二进制与-systemd)。备份下载须识别以 Blob 接收的 JSON 错误响应，不能把错误体当成 ZIP 下载；更新初始化查询返回 HTTP `200`、`data.status=idle`，表示尚无任务；更新过程中重启导致状态丢失时，只有实际运行版本等于目标版本才提示完成；确认版本不匹配时提示“更新未生效”，再按原流程停止轮询并刷新版本列表。备份或恢复进度的重试提示统一说明“查询进度失败”，重试耗尽后通过公共错误分类显示具体原因并在弹窗底部提供“重新查询”（备份任务同时提供“关闭”，不再自动刷新页面）；备份任务遇 `401` 或 `authStore.clearAuth()`（经 `useBackupDialogSignal`）时自动停止轮询并关闭弹窗，恢复任务保持弹窗以便核对结果与重启。后台环境及更新状态查询失败只记录诊断，用户可见的版本列表读取仍提示错误。任务进度中的内部错误使用安全说明，原响应保留在领域数据中；备份与恢复的运行限制见 [数据库运维](../operations/database.md)。

更新启动、取消请求的操作身份与进度轮询代次分开维护。页面隐藏和恢复可以暂停、重建轮询，但不能使同一写入请求的成功或失败结果失效，进入完成倒计时弹窗或延迟复位窗口后切回标签页也不得重启轮询；新一轮更新、已确认终态或页面卸载才使旧写入结果失效。外部更新下载链接须经 `http:`／`https:` 协议白名单校验后以 `'noopener,noreferrer'` 打开。备份与恢复只有明确成功终态才提示完成，运行标记变为 false 本身不代表成功；状态字段及未知结果处理见 [备份和恢复状态](../operations/database.md#备份和恢复状态)。

数据库恢复启动响应中的 `restore_receipt` 只保存在备份 store 的内存闭包，通过 `X-Restore-Receipt` 请求头读取本轮状态及在结束后请求重启，不进入 URL、日志或 Web Storage。两类请求使用独立的认证失效处理，避免服务端清空会话后丢失恢复结果。恢复终态弹窗保留原结果；`restart_required` 且 `restart_supported` 为真时提供“重启服务”，否则提示外部手动重启。重启请求不自动重发，准备失败可由用户重试；响应丢失时先只读核验是否已接受。等待重启期间，只有原回执查询返回 `401` 且错误码为 `RESTORE_RECEIPT_INVALID` 才确认新进程已上线，普通代理 `401` 不能作为依据。随后引导重新登录，保留原恢复成功或失败结论；服务上线不能替代恢复结果。页面可见性切换和等待超时不得丢失回执，超时允许再次检查。失败文案不能在提交结果不确定时声称一定回滚。

备份／恢复失败只直接展示已知领域错误码对应的安全说明；未知任务错误仍用安全回退。恢复结果按 `restore_outcome` 追加“未修改／已回滚／已提交／结果不确定”，缺失或未知值不推断回滚；查询失败和重启上线不能覆盖原结果。HTTP `413` 上传拒绝保留已选文件，不触发认证清理。字段定义见[备份和恢复状态](../operations/database.md#备份和恢复状态)。

API Key、刮削分类、数据库修复与首页统计同样通过各自领域 API 提取成功结果。API Key 开关保存失败时恢复操作前的状态，后续列表刷新失败保留已有列表；分类保存失败保留编辑内容。公告从公共包络提取数组，统计读取保持原有缓存、退避和空值语义；原本静默的后台读取不新增弹窗。

日志历史和不支持 SSE 时的同步任务读取保留原生 `fetch`，在取得 HTTP 状态与 JSON 响应后复用公共错误分类。只有 `fetch` 传输调用的异常可归为无响应；成功响应的 JSON 解析异常保留 HTTP 状态及请求路径，不是网络故障，HTML 错误页仍按 HTTP 状态反馈。日志下载仍由浏览器打开 URL，前端只能确认下载已发起，不能捕获该下载的 HTTP 结果。实时连接机制见 [实时事件](../architecture/realtime-events.md)。

### 目录浏览排序与偏好

`DirectorySelector` 与文件管理共用 `BrowseSortControl` 和 `useBrowseSort`。排序能力从只读接口取得并按来源／场景复用；默认选择、参数和上游行为的唯一契约见 [请求校验约定](request-validation.md#文件与目录浏览排序)。来源只有默认顺序时显示说明，不渲染无意义的下拉框；仅目录场景不显示大小、类型和置顶开关。

共享排序字段和方向框使用紧凑宽度，移动端进一步收窄并保留完整选中文案。目录选择器的刷新按钮与排序框统一小尺寸；移动端面包屑单独一行，排序与刷新放在同一操作区，空间不足时恢复默认按钮可换行，刷新仍与首行排序框对齐。

无有效偏好时，115 名称升序且文件管理置顶开启，百度名称升序，OpenList 跟随服务端，本地目录名称自然升序。名称／类型方向显示升序、降序，不承诺远端的字母或自然数比较规则；时间显示旧到新／新到旧，大小显示小到大／大到小。切换字段时名称／类型初选升序，时间／大小初选降序；恢复偏好使用保存的完整组合。跟随网盘时隐藏方向和置顶控件，实际响应回显不能改变这一用户意图。

排序在 `localStorage` 中按登录用户、`files|directories` 场景、来源、账号隔离；本地账号标识固定为零。所有目录选择入口共用目录场景偏好，不按路径保存。组件先恢复并校验偏好，再发首次列表请求；只有当前上下文成功应用的选择才保存，失败回滚到上次有效选择。损坏或不支持的旧值回到能力默认，存储不可用时使用内存；恢复默认仅作用于当前上下文。`pageState` 的会话状态不再重复保存排序字段。

远程列表只触发带参数的重新读取，不使用前端比较器或二次目录分组。本地使用一个原生 `Intl.Collator` 对完整当前层目录自然排序，修改时间按 Unix 秒数值排序，同值按名称和路径确定次序；未知时间始终排后，不递归统计目录大小。

改变排序清空文件管理旧页选择及尚未提交的操作上下文，并回到第一页；目录树保留有效临时选择及祖先链，其他节点缓存重建，不自动提交路径。快速切换排序、账号、根目录及卸载时，使旧请求的成功、失败和结束状态失效。新建成功后重新读取父目录，不能直接追加到有序数组末尾；创建成功但刷新失败分别反馈，避免重复创建。布局切换沿用已有批量操作保护。文件类型图标使用真实 Vue 组件，显示规则见 [文件图标工具](../../frontend/src/utils/README.md#fileiconutilsts)。

## HTTP 快照、SSE 与轮询

- 分页列表和详情页的 HTTP 响应是当前状态的权威快照。全局 SSE 事件是“列表可能变化”的至多一次通知；收到结构性事件或原生重连后，按当前页和筛选条件重新拉取快照，不把事件当作可靠消息队列。
- 同步记录列表直接合并普通状态事件，并在 HTTP 返回时保留请求期间收到的新状态；结构变化才使在途快照失效并合并补读。不能让旧 HTTP 响应覆盖较新的生成或后台结果。具体顺序与去重规则见[实时事件](../architecture/realtime-events.md#全局业务事件)。
- 下载、上传队列顶部统一显示“剩余 · 排队 · 处理中”，复用已有 `queue_status`：排队取 `pending`，处理中取 `processing`，剩余为两者之和。统计覆盖整个队列，不随分页或状态筛选变化；完成、失败和取消任务不计入剩余，重试回到等待状态后重新计入。下载处理中包含已预取的任务，上传处理中包含等待及正在执行完成处理的任务，因此不能将该数字等同于正在传输的文件数。统计沿用现有快照和刷新链路，不新增请求。
- `/api/account/list` 返回账号是否可用的 `authorized` 布尔值；前端必须使用该字段判断授权状态，不得通过 `token` 是否为空推断状态。账号列表不返回原始访问 Token，凭据只在后端存储和实际请求链路中使用。
- OpenList 编辑时，同认证方式可以留空敏感字段以复用后端已保存的凭据；切换认证方式必须填写目标方式所需凭据，前端只向更新接口提交当前认证方式的字段。
- `/api/115/appids` 的内置应用目录中，`pinned` 只表示无搜索词时固定在前面，`deprecated` 表示仅为兼容历史账号保留且不出现在新建账号目录或搜索结果中；搜索结果允许包含未弃用的置顶应用，前端按 `app_id` 去重。
- SSE 连接反馈必须区分首次 `connecting` 与原生错误后的 `reconnecting`；首次建连不展示断线告警，只有 `reconnecting` 才显示重连提示。具体状态语义见[实时事件](../architecture/realtime-events.md)。
- 上传与下载队列共用 `composables/useTransferQueuePage.ts`（分页/筛选状态代理、请求合并与 `useActiveRequestGate`、操作上下文 `useOperationContext`、`setInterval` + `visibilitychange` 自动刷新、KeepAlive 生命周期与 `usePageScrollRestore` 滚动位置恢复、受控 `expandedRowKeys` 管理）及 `components/queue/TransferQueueToolbar.vue`，保留各自路由页面。队列操作（刷新／全部暂停／全部恢复／重试失败／清空等待／清空完成/失败）统一以 `size="small"` 收口于下方 `qms-card-sm` 工具栏（`PageHeader #actions` 仅上传队列保留「处理结果」），统计胶囊按剩余／排队（`--qms-warning`）／上传中·下载中（`--qms-brand`）语义着色；筛选严格保留后端整型 `status` 契约，上传队列主分段精简为 5 项高频态并配紧邻右侧「更多状态」下拉（低频态选中时取消主分段高亮），下载队列精简为 6 项短文案。桌面表取消固定 `:height` 死留白并在 `total === 0` 时隐藏分页，展开行由 `QueueTaskDetails.vue` 收敛为单张 `.qms-detail-card`（内部以 `--qms-hairline` 分隔三区，标题与次级路径／ID／时间统一使用 `--qms-text-secondary` 满足 4 主题 AA）。上传队列的 `upload_queue_changed` 进度和源文件清理 patch 是显式保留的现有例外：只对当前页已有任务局部合并展示字段；创建、清理、重试和其他结构性变化仍重新加载快照。修改该例外时，同时检查 `AppUploadQueue.vue`、`useTransferQueuePage.ts`、`uploadQueueDisplayUtils.ts` 和上传 / STRM 架构文档。
- 长任务优先使用现有事件流；HTTP 状态接口用于首次加载、手动刷新和断线恢复。需要最终收敛的活动队列即使 SSE 已连接，也必须保留低频 HTTP 权威快照兜底；SSE 事件可立即触发刷新，但同一页面的快照请求必须通过 request gate 合并，禁止并发请求。115 OAuth、二维码授权等短生命周期外部流程沿用各自轮询，不并入通用队列事件。
- 所有活动任务轮询都必须遵循页面生命周期：页面隐藏时暂停非必要 timer 和请求，恢复可见时立即进行一次快照收敛；轮询必须防止 in-flight 请求重叠。媒体库、更新和备份/恢复轮询要以 generation 或等价失活令牌保护异步回调，页面卸载、停用、取消或任务终态后，飞行请求不得写回状态或重新创建 timer。备份 store 虽无组件卸载钩子，也必须在显式停止和新一轮 generation 后使旧回调失效。
- 115 更换授权必须先通过账号授权准备接口取得短时 `authorization_id`，再把它传入二维码、OAuth 地址、状态轮询和回调确认；普通新建或重新授权请求不带该字段时保持旧流程。更换弹窗必须由用户明确勾选风险确认，授权成功后重新加载账号快照，取消、失败和超时不得把临时目标写入列表。
- 授权取消必须同时使前端运行号、后端临时会话和 QR/OAuth 状态失效。新增轮询必须在页面隐藏时暂停，避免请求重叠，并在卸载时清理定时器和事件监听；若定时器回调会等待 HTTP 请求完成，卸载还必须使该回调失效，避免飞行中请求完成后重新创建轮询。直接跳转 OAuth 不得在页面离开时抢先取消正常回调所需的更换会话，应将账号 ID 和 `authorization_id` 暂存于当前标签页，返回后按回调 ID 判断：匹配则继续确认，不匹配、无回调或失败则取消并清理。
- 所有 115 账号都显示普通“授权/重新授权”和“更换授权”入口；已废弃来源不能作为新建或更换目标，但历史账号仍可通过普通入口恢复授权。

## 路由表结构与侧边栏菜单

- 侧边栏一级菜单由 `meta.showInMenu` 为 `true` 且没有 `meta.parent` 的路由生成，子菜单由 `meta.parent` 指向该一级菜单的 `name` 生成。一级菜单只做导航容器，不注册自己的页面组件，必须用 `redirect` 指向其首个子页面；例如 `/settings` 重定向到 `/settings/user`、`/database` 重定向到 `/database/backup/settings`。
- `meta.parent` 是归属关系的唯一来源，不得用路径前缀推断归属。路由路径与所属一级菜单可以不一致，例如 `/settings/strm` 归属 `sync`，`/settings/tmdb`、`/settings/ai` 和 `/settings/category-strategy` 归属 `scrape`。
- 侧边栏展开状态按 `route.meta.parent` 解析出一级菜单的 `path` 后再展开。Element Plus 的 `el-menu` 只在初始化时读取一次 `default-openeds` 且不监听该 prop，因此该 prop 只负责首屏展开；SPA 内跳转到 `showInMenu` 为 `false` 的详情页或表单页时，必须通过菜单实例的 `open()` 补上展开，不能只依赖计算属性。
- 详情页和表单页即使 `showInMenu` 为 `false`，也要设置 `meta.parent`，否则进入这些页面时所属一级菜单不会展开。
- 侧边栏为滚动和展开性能覆盖了 Element Plus 的默认过渡，覆盖必须用 `.el-aside` 限定，`el-main` 内的 `el-collapse` 仍使用原生折叠动画。菜单项和子菜单标题不得重新引入基于 `background-color` 的悬停过渡。桌面端收紧 `el-menu` 缩进与行高（`--el-menu-base-level-padding: 11px`、`--el-menu-item-height: 36px`、`--el-menu-sub-item-height: 34px`），二级子菜单采用 `13px` 纯文字缩进而不渲染冗余子图标。
- 滚轮滚动期间由 `is-menu-scrolling` 关闭菜单的 `pointer-events`，避免指针静止时每帧重算 hover 触发重绘；触摸和拖动滚动条不触发 `wheel`，不进入该状态。
- 子菜单展开和收起不使用 Element Plus 的 `max-height` 折叠动画（逐帧触发布局），改为高度一次性到位、由 `opacity` 和 `transform` 提供过渡；收起用 `transition-delay` 把高度塌陷推迟到动画结束，该延迟必须与收起动画时长取自同一个自定义属性，两者不一致会出现淡出被裁断或塌陷前空等。时长只影响合成器插值帧数，不增加布局和重绘成本，可按观感调整。`prefers-reduced-motion: reduce` 下必须同时关闭 `animation` 和 `transition`，只关 `animation` 会保留收起延迟。
- 侧边栏动效以 144Hz 显示器（帧预算 6.94ms）为基准。Element Plus 原生折叠动画实测展开和收起的中位帧时间约 180ms 和 167ms（约 6fps），高度一次性到位后回到 6.9ms 满帧；`contain: paint` 和菜单容器的 `flex` 取值实测均无影响，不要以性能为由改动它们。`text-rendering: optimizeLegibility` 实测同样无影响，且现代浏览器默认就开启 kerning 和常用连字（`font-kerning` 初始值 `auto`、`font-variant-ligatures` 初始值 `normal`），该声明在本项目是空操作，已从 `base.css` 移除。正文与代码分别使用 `tokens.css` 定义的系统字体栈 `--qms-font-sans`（`-apple-system`、`BlinkMacSystemFont`、`SF Pro Display`、`SF Pro Text`、`PingFang SC`、`Hiragino Sans GB`、`Microsoft YaHei`、`Segoe UI`、`sans-serif`）和 `--qms-font-mono`（`ui-monospace`、`SF Mono`、`Cascadia Mono`、`JetBrains Mono`、`Menlo`、`Consolas`、`monospace`），Element Plus 通过 `--el-font-family` 继承正文字体栈；字距与常用连字由浏览器默认开启，不需要再声明 `optimizeLegibility`。
- 帧时间无法自动化验证（`frontend/test/regression/sidebar-menu-motion.test.ts` 只对滚动态的进入和退出做行为断言，动效本身仍只锁源码契约），调整侧边栏动效后需人工复核：开启绘制闪烁时滚轮滚动菜单不应持续闪绿，用 `requestAnimationFrame` 采样展开和收起的中位帧间隔应接近显示器刷新周期。测量须在页面保持焦点、没有浏览器扩展注入的窗口进行并丢弃起始若干帧，否则 rAF 起始延迟会产生刷新周期整数倍的假尖峰。
- `.el-menu-vertical` 上的 `will-change: transform` 是 Chromium 绘制缺陷的规避手段，不是性能优化，不能删。上方子菜单展开使菜单项整体位移后，图标 `<svg>` 内 `<path>` 的绘制会被持续跳过：元素盒、背景和 outline 都正常绘制，计算样式、几何、命名空间和 `d` 均正常，hover 或改背景色这类普通重绘修不好，只有改变页面缩放才恢复；`--disable-gpu` 和 Firefox 下均不复现。把菜单提升为独立合成层可稳定规避，该规则若在后续 Chromium 版本失效，备选为 `.el-aside .el-icon { backface-visibility: hidden }`。

## 路由与浏览器历史

- 重命名或移动已发布的路由路径时，必须保留旧路径的 `redirect` 记录，保证书签、浏览器历史和外部链接继续可用；旧路径记录不设置 `meta`，因此不会进入侧边栏菜单。
- 路由表末尾必须保留 `/:pathMatch(.*)*` 兜底记录并重定向到首页。没有兜底记录时，未知路径匹配不到任何记录，`to.meta.requiresAuth` 为 `undefined` 会让鉴权守卫整体失效，页面只剩布局和空白正文；重定向到首页可以让首页的 `requiresAuth` 继续触发守卫，未登录时仍然跳转登录页。
- 页面标题只在 Vue Router 成功完成导航后更新，避免把目标页标题写入上一条浏览器历史记录。
- 业务页面保留按需加载时，使用 `router/asyncRoute.ts` 的同步路由壳：导航应先完成并显示目标页标题、加载中指示和骨架占位，再由壳内部加载页面模块；不得把 `defineAsyncComponent()` 返回值直接注册为路由 `component`。路由壳名称必须保持原页面组件名，确保 KeepAlive 包含名单不变。
- 主布局 `<keep-alive :include="cachedComponentNames" :max="isMobile ? 2 : 3">` 限制同时常驻内存的缓存页面数，同时保留 `/settings/media-library` 的稳定缓存键；非缓存路由组件键使用 `routeView.path`（而非 `routeView.fullPath`），保留动态参数切换时的实例重建，避免仅变更查询参数（如剥离 `?safe_theme=1`）导致在编辑页面被重建并丢失未保存草稿。`stores/pageState.ts` 保留 `Object.create(null)` 原型污染防护与损坏数据容错，支持通过结构化字段 `fileManager`（兼容旧 `filters` 持久化）保存文件管理器的已选账号与面包屑路径，且在序列化内容未变化时跳过 `sessionStorage` 写入、空态时只移除存储键不回写 `"{}"`。`AppFileManager` 在 LRU 淘汰重建后自动恢复已选账号、嵌套面包屑和分页并加载原目录；若原已选账号已不存在则清空路径与分页（并将 `scrollTop` 重置为 `0`）且不发起无效 `/path/files` 请求。`usePageScrollRestore` 将 `AppSyncRecords`、`AppScrapeRecords`、`AppFileManager` 以及经 `useTransferQueuePage` 接入的 `AppDownloadQueue`、`AppUploadQueue` 共 5 个 KeepAlive 列表页的滚动位置恢复与 `hasLoaded` 联动（`hasLoaded` 仅在有效列表快照实际写入后才标记就绪，被请求门控丢弃的迟到响应或失败请求不得提前标记空列表就绪；通过 `pageStateStore.peekPageState` 只读访问并在 `onBeforeUnmount` 抑制卸载回写）：未淘汰缓存页在激活后立即恢复，被 LRU 淘汰重建的页面在首次列表加载渲染完成后再恢复（加载完成前先清零共享容器前序偏移，首刷挂起期间通过容器上的被动 `wheel`／`touchmove` 手势让位，加载完成前离页时保留原位置；基于 `pageState` 中的分页、筛选、文件管理账号与路径及可选额外本地上下文变化自动取消挂起恢复并归零 store `scrollTop`，且不在已加载态强改 DOM 滚动位置）。`stores/auth.ts` 的 `clearAuth()` 在退出或认证失效时通过 `clearPageStateStorage()` 与 `usePageStateStore().clearAllStates()` 同步清空内存态与 `sessionStorage` 页面状态，并通过 `notifyBackupAuthCleared()` 停止并关闭非恢复态备份进度弹窗，避免跨账号残留。
- 登录成功、退出、认证失效和鉴权守卫跳转使用 `router.replace` 或带 `replace: true` 的重定向，避免登录页、失效页或被拦截页滞留在历史栈。
- 详情页和表单页的“返回 / 取消”使用 `navigateBackOrReplace(router, fallback)`：存在应用内上一页时回退，直接打开深链或没有上一页时替换到兜底列表页。
- 表单保存成功后直接 `replace` 到列表页，不复用“返回 / 取消”逻辑。

### 页面头部、标题元信息与加载态

- 路由 `meta.title` 是菜单标题和浏览器标题的兼容字段；页面展示身份使用可选的 `meta.page`，字段包括 `title`、`description`、`icon` 和有限的 `variant`（`management`、`compact`、`settings`、`detail`）。页面展示标题缺失时回退到 `meta.title`，不得把菜单标题假定为页面展示标题。
- 页面视图使用 `components/common/PageHeader.vue` 呈现页面级身份，全站 30 个接入 `PageHeader` 的路由视图（28 个视图直出 + 2 个队列页经 `TransferQueueToolbar` 渲染）统一保留路由图标展示（含 `AppHome` 与 `AppSyncTaskDetail`，不再通过 `icon=""` 隐藏页头图标）。页面头部是透明、轻量的内容身份区，不使用灰色底色、渐变、阴影或卡片边框；页面业务操作通过 `actions` slot 传入，默认位于头部右侧，返回类操作可以使用 `actions-position="start"` 放在标题左侧。需要在标题区域下方展示的统计通过 `stats` slot 传入并保持左对齐，不放入 actions 区域；管理列表页的统计也必须沿用这一位置。请求、loading、disabled、确认和统计计算仍由页面视图负责，不提升到 `App.vue`。首页 `QueueStatsCard` 保持 `.rate-strip` 与 `.highlight-grid` 原有标签／数值上下顺序不变，并将 `.highlight-card` 统一居中对齐（`text-align: center`）与上方速率条保持对称；系统更新页（`AppUpdate`）当前版本卡片不再渲染重复的 `BrandLogoMark`（`.current-version-logo`），使版本信息与下方配置区块左缘对齐。媒体库（`AppMediaLibrarySettings`）与分类策略（`AppCategoryStrategy`）通过共享页面头部右侧 `#actions` 的 `el-segmented` 切换子视图，保留单一页面级 `h1`；备份恢复（`AppBackupRestore`）在卡片顶部使用 `el-segmented`（透传 `:disabled="restoreDisabled"`），上传卡片内使用轻量辅助段落 `.upload-retention-note`（`--qms-text-secondary`，替代嵌套 `el-alert`），备份记录（`AppBackupRecords`）直接渲染表格（全站已无 `<el-tabs>`）。数据库修复使用共享页面头部，修复说明和操作保留在内容卡片中；同步任务详情（`AppSyncTaskDetail`）同样在顶层使用共享页面头部并拆分独立 `.qms-card` 区块（由 `.qms-main-inner` 统一限宽 `--qms-page-max-width`，时间线当前步实心圆使用 `var(--qms-brand-solid, var(--qms-brand))` 配 `--qms-on-brand`）。文件管理器使用共享页面头部，账号栏、记录详情和分类卡片等内容分区标题不迁移为页面头部。
- 页面级统计卡片统一使用 `components/common/PageStats.vue`，页面视图只提供统计项的图标、值、标签和语义色调。共享组件桌面端采用 `max-width: 820px` 的 4 列紧凑网格（`repeat(4, minmax(0, 196px))`）配合 `1px solid var(--qms-border-subtle)` 描边与 `700` 字重数值（`cron` 项使用 `--qms-accent-soft`／`--qms-accent`），`max-width: 1024px` 以下切换为两列紧凑网格（`max-width: 492px`／`240px`，`768px` 以下为全宽 `1fr`）；新增管理页不得复制 `stats-bar`、`stat-item` 等局部统计样式。全站主视图统一由 `App.vue` 的 `.qms-main-inner` 以 `max-width: var(--qms-page-max-width, 1440px)` 居中，已移除 `--qms-settings-max-width: 1120px` 及各页面级外层 `max-width` 覆盖（含媒体库、各类配置／目录表单、同步记录、同步任务详情与备份记录），也不再叠加内层 `860px`／`960px` 收窄。同步目录、刮削目录、云盘账号与通知渠道管理页采用 `repeat(auto-fill, minmax(420px, 1fr))` 卡片网格（`<=768px` 为 `1fr`），分类策略页采用 `repeat(auto-fill, minmax(340px, 1fr))`；同步目录、刮削目录与账号卡片（`AccountCard`）桌面端 `.info-value-group` `max-width` 为 `76%`（`<=480px` 保持 `100%`）。
- `PageHeader` 是页面内容视图的唯一页面级 `h1` 来源，页面正文不得再添加同级页面标题；页面主标题统一采用桌面端 `20px`、移动端 `17px`（副标题分别为 `12.5px` / `12px`），页头文案保持精简紧凑、避免挤压操作区，图标为装饰内容时必须隐藏于无障碍树。桌面端显示共享头部身份，移动端由 `AppMobileHeader.vue` 顶部栏提供默认页面标题，并默认隐藏 `PageHeader` 的 identity；需要在移动端保留完整页面主副标题的页面显式使用 `show-identity-on-mobile`，例如首页。首页移动端的 identity 和 actions 均水平居中，形成连续的标题与操作区。带 `actions` 或 `stats` 时仍保留必要的操作或统计区域，不能为了隐藏重复标题而一并隐藏这些内容。移动端顶部标题继续使用菜单兼容字段 `meta.title`，页面展示标题允许换行，不得挤压顶部栏的菜单和用户入口。管理列表页的统计必须通过 `stats` slot 放在标题区域左侧，并在移动端继续显示。
- actions 的桌面端布局默认保持在头部右侧并与页面身份区垂直居中；`actions-position="start"` 的返回类操作不下移，移动端统一恢复为 `0`。次级表单与详情子页（`AppSyncDirectoryForm`、`AppScrapePathForm`、`AppSyncTaskDetail`）统一使用 `actions-position="start" actions-layout="stacked"` 配合左对齐 `size="small" link` 返回按钮（由 `PageHeader.vue` 的 `.qms-page-header--actions-layout-stacked .qms-page-header__actions :deep(.el-button.is-link)` 清除左右内边距、`height: auto`、`font-size: 13px` 使其与标题及卡片左缘齐平），不要通过页面专用 class 单独改变同类页面的按钮位置；同步目录表单内 `DirectoryUploadRulesEditor` 的分段标题复用与 `AppSyncDirectoryForm` 一致的顶分割线 `.form-section-title`（不再使用 `<el-divider>`）。
- `router/asyncRoute.ts` 的同步路由壳和 `RouteLoading` / `RouteLoadError` 只表示页面模块加载。桌面端加载/失败态可以显示标题占位，移动端隐藏重复的页面级标题，但保留 `role="status"` / `aria-live` / `aria-busy` 或错误告警、可键盘操作的重试按钮。页面 API 数据加载继续由页面或数据组件负责，不与路由模块加载态合并。
- 路由加载动画和页面头部动效必须在 `prefers-reduced-motion: reduce` 下关闭；新增或迁移页面头部后应检查 320px/480px 窄屏、键盘焦点、长标题换行和页面操作可达性。

## 通知渠道配置生效

- 渠道基本字段、类型配置和默认规则属于一次事务。`notification/config` 编排创建、更新、开关、规则和删除，并在提交后完成本地应用；控制器投影结果，应用失败返回成功响应加安全警告，可重存重试。接口形状见[公共响应契约](../reference/api-response.md)。
- `api/notificationSettings.ts` 单处解析写入结果，页面共用完成反馈；应用警告显示为警告，不回滚已保存开关。列表回读失败单独显示，不能覆盖应用警告或变成保存失败。
- 通知管理器在进程内保持稳定，代理变化重载渠道并保留 Telegram 命令。发送只在短锁内取得目标，网络发送在锁外；本次发送保留已取得的 handler，后续发送使用新登记。
- 渠道及该渠道的启用规则在同一事务内读取，事务结束后构造未激活候选，再一起发布；任一查询或构造失败都保留原渠道与规则。单渠道和全局规则重载均拒绝较早准备的结果，已退役后台不能复活；单独更新规则保留渠道 handler。
- Telegram 的共享运行模块在后台完成初始化、菜单设置和长轮询，不在保存请求内探测远端健康；同 Token 多渠道、控制授权与停止语义见[Telegram 通知与控制](../operations/configuration.md#telegram-通知与控制)。测试通知不启动接收器，沿测试结果与日志检查实际送达。


## 设计 Token、多主题与自定义 CSS

- 全局视觉变量统一定义在 `src/assets/tokens.css`（`--qms-*` 语义 Design Token 及 Element Plus 变量映射，含统一 `--qms-page-max-width: 1440px`，已移除 `--qms-settings-max-width`），各主题覆写位于 `src/assets/themes/`（`dark.css`、`starlight.css`、`midnight-titanium.css`），页面与共享组件消费 `--qms-*` 与 `--el-*` Token，避免散落硬编码色值。圆角采用 4 档同心体系：`--qms-radius-card`（`18px`，别名 `--qms-radius-xl`，用于主卡片与弹窗）、`--qms-radius-inner`（`12px`，别名 `--qms-radius-lg`，用于内嵌分组、统计子卡与表格容器）、`--qms-radius-control`（`10px`，别名 `--qms-radius-md`，用于按钮、输入框、分段控件与菜单项）、`--qms-radius-pill`（`999px`，用于状态胶囊、开关与进度条）。
- **实心控件反色、浅底与禁用态对比度约束**：`tokens.css` 与各主题文件通过 `--qms-on-{brand,success,warning,danger,info}` 拆分文本强调色与实心控件反色文字（浅色主题为 `#ffffff`，`midnight-titanium` 等亮主色暗色主题为深色反色文字），并同步补齐 `--el-color-{primary,success,warning,danger,error,info}` 的 `-light-3`／`-light-5`／`-dark-2` 映射；午夜深邃主题（`dark.css`）进一步拆分 `--qms-brand`（`#52a6ff`，供暗底文本与图标）与 `--qms-brand-solid`（`#0066d6`／悬停 `#0a6fe8`／按下 `#0055b3`／禁用 `#2c568a`，配 `--qms-on-brand: #ffffff` 供实心主按钮、分页激活项、暗色实心标签、复选框、单选圆点、`RouteLoadError` 重试按钮及同步详情当前步徽章等实心品牌色元素使用，其他主题默认回退 `--qms-brand`）。在 `:root` 层级统一覆写实心 `.el-button--*`（含 `.is-plain` 悬停／按下态、`.is-link` 悬停态及 `:not(.queue-neutral-btn):not(.qms-btn-tinted-danger)` 防御）、`.el-segmented__item.is-selected`、`.el-tag--dark`、`.el-pagination.is-background .el-pager li.is-active`、`.el-checkbox` 勾选图标和 `.el-radio` 选中圆点色。无硬框柔红危险按钮 `.qms-btn-tinted-danger` 以不透明 `var(--qms-bg-surface)` 为衬底叠绘 `linear-gradient(var(--qms-danger-soft), var(--qms-danger-soft))`（悬停／键盘聚焦叠 `var(--qms-danger-border)` 配 `--qms-danger-hover`，按压切实心 `--qms-danger` 配 `--qms-on-danger`），确保叠于 `--qms-brand-soft` 批量条等任意背景时 4 主题均保持 ≥ 5.26:1。暗色主题通过独立的 `--qms-*-disabled-text` 解耦 `plain`/`text`/`link`/`dashed` 禁用按钮与 `.el-link` 禁用文字色，避免复用实心禁用底色 `--qms-*-muted` 导致禁用态亮于启用态；所有可读正文文本（含表格次级路径、ID、时间戳与详情分组标题）统一消费 `--qms-text-secondary` 及以上层级（`--qms-text-muted` 仅用于纯装饰分隔符、空占位符与禁用图标），各主题核心与新增控件均保持 ≥ 4.5:1（WCAG 2.1 AA）。
- **Element Plus Apple 化控件与浮层样式契约（`tokens.css`）**：
  - `el-switch`：恢复 iOS 绿 `--qms-switch-on`／`--qms-switch-off`、`42×24px` 轨道与 `20px` 带微影旋钮，过渡收紧至 `160ms`（仅过渡 `border-color`/`background-color`/`left`/`transform`，不写 `box-shadow` 过渡）；
  - `el-checkbox`：在 `:root .el-checkbox` 显式声明 `--el-checkbox-border-radius: 5px` 与 `16×16px` 尺寸，避免 `--el-border-radius-small: 8px` 将复选框误伤为圆点；
  - `el-segmented` 与全局 Apple 化 `el-radio-button`：`el-segmented` 使用凹槽轨道 `--qms-bg-track`（`padding: 3px`）配浮起卡片滑块 `--qms-segmented-thumb`（浅色／星光取 `--qms-bg-surface`，暗色主题取独立高对比浮起色）与 `--qms-text-primary`；`:root .el-radio-group:has(> .el-radio-button)` 全局复刻同款凹槽轨道 + 浮起滑块（支持窄屏换行、保留 `[role="radiogroup"]` 与 `aria-labelledby` 语义，禁用降透明且零阴影过渡），保证 4 主题选中、未选中与悬停态对比度均 ≥ 4.5:1；
  - `el-input-number`：统一同心圆角 `--qms-radius-control`、`--qms-hairline` 分割线与 `tabular-nums` 等宽数字，设置页统一 `controls-position="right"`，并在 `tokens.css` 统一管理 `.qms-setting-row` 下 `.setting-text-input`（`340px`）、`.setting-number-control`／`.setting-number-input`（`150px`）与 `.field-unit`（`min-width: 40px`）定宽对齐，防止不同单位宽度导致控件横向错位；
  - `SettingSection` / `SettingRow` 与 `ResponsiveActionBar(embedded)`：`SettingSection.vue` 提供外置灰色分组标题 `.qms-setting-group__title` + `.qms-card` 内容卡；`SettingRow.vue` 在 `<el-form>` 内或传入 `prop`/`rules`/`error`/`required` 时以 `<el-form-item :label="label" label-width="">` 为 CSS Grid 行宿主（`.el-form-item__content { display: contents }`），完整保留 `.el-form-item__label` 精确文案、`aria-labelledby`、`formRef.validate()`、`scroll-to-error` 及静态流式 `.el-form-item__error`（零重叠），缺省 `required: undefined` 不覆盖表单规则，支持 `layout="inline" | "stacked"`、`danger` 与 `#extra` 全宽说明槽；`ResponsiveActionBar.vue` 的 `embedded` 模式以顶 `1px solid var(--qms-hairline)`、透明无影底栏内嵌至末张 `SettingSection`，彻底消除双卡套娃；
  - `el-tag`（非 `.is-plain`）：统一 `999px` 全圆角无边框胶囊（`border-color: transparent`）；
  - `el-button` 与表单输入：`small` 按钮高度 `28px`，并同步将 `:root .el-select--small .el-select__wrapper`（`min-height: 28px; padding: 2px 8px; font-size: 12.5px`）与 `:root .el-input--small .el-input__wrapper`（`min-height: 28px`）及同心圆角对齐 `.el-button--small`；默认中性按钮悬停保持中性灰、实心主按钮带轻顶高光；`.el-input__wrapper.is-focus` / `.el-select__wrapper.is-focused` / `.el-textarea__inner:focus` 提供 `3px` `--qms-brand-soft` 静态柔光聚焦环（禁用 `box-shadow` 过渡），且统一全局 `:is(button, a, select, input, textarea, [tabindex]):focus-visible` 对内部输入与选择框包装器排除 `:not(.el-input__inner):not(.el-textarea__inner):not(.el-select__input):not(.el-select__wrapper)`，避免 `<el-select>` 等组件自带 `tabindex` 触发内置矩形焦点框与蓝色柔光聚焦环叠加；
  - `el-card`、`el-dialog`、`el-popover.el-popper`、`el-message-box`、`el-alert`、`el-message`、`el-notification`：统一大圆角（卡片／弹窗／确认盒 `18px`，气泡／通知卡片 `14px`，提示条／Toast `12px`）、`--qms-border-subtle`／语义边框与 `--qms-shadow-pop` 柔影；`el-message:not(.is-plain)` 与 `:root .el-notification.qms-settings-notification--*` 叠绘不透明 `background-color: var(--qms-bg-surface)` 与语义浅底／边框，保证全部内置主题下 100% 不透底且保留语义色调；
  - `.qms-table`：表头统一 `--qms-bg-subtle` 与 `12px / 600` `--qms-text-secondary`，数据单元格 `11px 0` / `13px` / `--qms-text-primary`（单元格内边距 `0 12px`），末行去底线，`.el-table__expand-icon` 统一 `28px` 透明圆形 hover 底与展开旋转 90° `--qms-brand` 高亮；队列桌面表不再使用固定 `110px` 行高、固定 `:height` 或整行语义彩底；
  - 微交互按压：`.qms-card-interactive` 与 `.account-item` 在局部 `transition` 中显式并入 `transform 80ms ease` 防止覆盖全局按压过渡，大卡片 `:active` 收至 `scale(0.99)`，30px 圆形工具按钮（`.qms-card-tool`、移动顶栏圆钮、图表刷新钮）统一 `scale(0.92)`。
- 首屏零 FOUC：`frontend/index.html` `<head>` 内联同步脚本在首绘前读取 `localStorage['qms:appearance:v1']`（存储受限或 JSON 损坏时独立容错，不阻断后续主题与安全模式处理），解析 `system`（`matchMedia('(prefers-color-scheme: dark)')`）及 search / hash 查询（兼容尾随 `#` 片段）中的 `?safe_theme=1`（或 `safe_theme=true`），立即在 `<html>` 上写入 `data-theme`、`.dark`、`style.colorScheme` 与 `data-safe-theme="1"`，避免暗色或其他主题刷新时先闪白再切色；受限运行环境异常会被静默忽略。
- `src/theme/registry.ts` 维护 4 套内置主题：`light`（晴空浅色，默认）、`dark`（午夜深邃）、`starlight`（星光暖瓷）、`midnight-titanium`（钛蓝深海），其缩略图与色板品牌色与实际生效 Token 保持一致，并支持 `system` 跟随系统深浅色；外观设置入口位于 `/settings/appearance`（`AppAppearanceSettings.vue`，开启「跟随系统外观」时匹配主题卡显示「跟随系统」徽章，校验失败／性能提示仅通过 `SettingsFeedbackAlert` 展示而不重复弹出 `ElMessage`）。
- `src/theme/appearance.ts` 在启动阶段初始化外观状态并同步 `<html data-theme>`、`.dark` 类与 `color-scheme`，通过可替换的 `AppearanceStorageAdapter` 默认持久化至 `localStorage`（键名 `qms:appearance:v1`，存储受限时静默降级内存态）。自定义 CSS 强制执行 6 道安全护栏：
  1. 严格通过 `styleEl.textContent` 纯文本注入 `<style id="qms-user-custom-css">`，免疫 HTML 与脚本逃逸；
  2. UTF-8 体积上限 `32 KB`（`MAX_CUSTOM_CSS_BYTES = 32768`），超限拒绝应用；
  3. 禁止 `@import`，防止阻塞页面加载或触发外部请求；
  4. 检测到外部 `url(http/https/...)`、`backdrop-filter` 或通配符 `* { transition... }` 时提示内网与低配机性能警告；
  5. 登录、首次初始化及未就绪路由（`login`、`setup`、`init`）强制物理隔离并移除注入节点；
  6. 支持 URL 参数 `?safe_theme=1`（或 `safe_theme=true`，兼容 search 与 hash 查询及尾随片段，并在路由切换与 `hashchange` 时同步检测）进入安全模式（设置 `data-safe-theme="1"` 并停用自定义 CSS），由 `components/shell/SafeThemeBanner.vue` 以固定高对比内联样式渲染顶部逃生条，并与 `AppAppearanceSettings.vue` 共用 `composables/useAppearance.ts` 导出的 `useSafeThemeActions()`：退出或清空时通过 `history.replaceState` 剥离 URL 参数并同步经 Vue Router `router.replace` 清理 `route.query.safe_theme`（在 `/login` 路由同时剥离 `route.query.redirect` 中的 `safe_theme`，不触发当前非缓存页面重建）；路由懒加载壳 `createAsyncRouteComponent` 在异步页面模块解析后调用 `ensureCustomCssOrder()` 将 `#qms-user-custom-css` 重新置底，避免首访懒加载样式表覆盖同权重自定义 CSS。
- **公开 CSS 地标与页面定位契约**（供用户自定义 CSS 与稳定测试定位，重构不得改名）：
  - 稳定语义地标类名：`.qms-shell`（应用外壳）、`.qms-sidebar` / `.qms-sidebar-brand` / `.qms-sidebar-user`（侧边栏及品牌与用户区）、`.qms-main`（主内容区） / `.qms-main-inner`（统一 1440px 居中容器）、`.qms-mobile-header`（移动顶栏）、`.qms-page-header`（共享页头）、`.qms-page-stats`（页面统计条）、`.qms-usage-tips`（首页使用提示卡）、`.qms-card` / `.qms-card-sm`（主/次卡片）、`.qms-card-status-bar`（实体卡片顶部状态条）、`.qms-setting-group` / `.qms-setting-row`（设置分组与设置行）、`.qms-table`（队列、记录、文件、备份、API Key、通知规则与会话表格，统一挂在 `<el-table>` 节点上，`ResponsiveRecordTable` 已内置）、`.qms-action-bar`（`ResponsiveActionBar` 根节点）、`.qms-log-viewer`（`AppLogViewer` 根节点）；
  - 页面级定位钩子：`.qms-main` 固定挂载 `data-qms-page="<route.name>"`，支持按页面精确覆写样式。

## 交互和响应式布局

- 页面内容中的局部 `v-loading` 遮罩由 `assets/components.css` 统一限制在移动导航背景遮罩和侧边栏之下，同时继续阻止加载区域内的操作；全屏加载与模态对话框保留 Element Plus 的层级。不得通过隔离整个 `.main-content` 的层叠上下文修复局部遮罩，否则就地挂载的对话框会落到侧边栏下方。
- `App.vue` 的 `.main-content` 是页面 shell 的统一留白边界：桌面、平板和常规移动端保持一致的顶部留白，窄屏仅按同一规则适度收紧；移动端顶部栏（`AppMobileHeader.vue`，`position: sticky; top: 0; z-index: 20`，左右菜单与用户按钮采用 `30px` 圆形触控热区）的负 `margin-top` 必须精确抵消当前 shell 的顶部 `padding`，并同步抵消对应的水平 padding，避免顶部栏改变页面内容起始位置。当前约定是桌面端使用 `24px 28px`（上下 `24px`、左右 `28px`），平板端（`769px`–`1024px`）使用 `18px`，常规移动端（`max-width: 768px`）使用 `12px`，`max-width: 480px` 窄屏使用 `10px`；`AppMobileHeader.vue` 的负 `margin` 分别为 `-12px` 与 `-10px`。
- 短屏横屏紧凑规则（`assets/main.css` 与 `AppMobileHeader.vue`）只适用于 `max-width: 768px` 的移动端，并同时满足 `max-height: 500px` 和横屏条件；此时 shell 与顶部栏按 `8px` 对齐，顶部栏使用 `-8px` 的负偏移（其中 `.mobile-header` 规则位于 `AppMobileHeader.vue` 以匹配作用域优先级，`.qms-shell .main-content` 位于 `assets/main.css`）。不得让该规则影响桌面或平板，也不要在其他页面单独复制一套顶部栏偏移。
- 页面四周留白只由 `.main-content` 提供单层 shell 留白：页面根容器（含 `.main-content-container`）不再叠加内边距，也不使用负 `margin` 突破 shell；需要更宽的内容区时调整页面自身布局，不为单页复制 shell 抵消规则。
- `#app` 锁定视口高度（`100vh` / `100dvh`、`overflow: hidden`），因此登录与首次初始化布局 `.login-layout` 独立承担纵向滚动（`overflow-y: auto`），`AppLogin.vue` 的 `.login-container` 使用 `min-height: 100%` 配合卡片 `margin: auto` 安全居中，避免矮屏、横屏、软键盘弹出或显示 `SafeThemeBanner` 时顶部被裁切或提交按钮不可达。无独立移动卡片视图的宽表格（如 `AppApiKeys`、`LoginSessions`）在移动端取消操作列 `fixed="right"`，避免固定列挤占窄屏数据区。

### 长内容 Tooltip

- 全局 `<el-tooltip>`（Element Plus 默认 `effect="dark"`，渲染为 `.el-popper.is-dark`）已由 `tokens.css` 统一为全主题 Apple HIG 浮层样式（`--qms-bg-surface`、`--qms-text-primary`、`--qms-border-default`、`--qms-shadow-pop`、`--qms-radius-control` 圆角、`5px 10px` 内边距与对应箭头边框），同时保持菜单、下拉框和气泡确认等 `.el-popper.is-light` 浮层不变。页面级长路径、长错误原因和帮助说明在此基础上叠加 `.el-popper.qms-contained-tooltip`，补充 `max-width: min(460px, calc(100vw - 24px))`、`8px 12px` 内边距、`1.55` 行高与换行／连续路径断行，并结合 Popper `preventOverflow`/`flip`（`padding: 12`）防止视口溢出；需要稳定目标的组件通过 `append-to="body"` 挂载，必须局部挂载的组件使用已挂载的 `HTMLElement` 引用，不使用尚未插入 `document` 的页面根节点选择器。
- 共享 `ResponsiveRecordTable` 的表格溢出 Tooltip 通过 `tooltip-options` 统一使用 `qms-contained-tooltip` 和 `strategy: 'fixed'`，不得覆盖为 `absolute`，避免弹出层被表格 wrapper 裁剪。上传队列、下载队列与刮削记录等大表禁止逐行挂载独立 `<el-tooltip>`，统一使用页面级单例虚拟触发 `<el-tooltip>` 与 `useVirtualTooltip` 并设置 `:popper-options="{ strategy: 'fixed' }"`（通过 `clearOn`／`pruneOn` 及生命周期钩子在监听上下文变化、触发元素脱离 DOM、失活和卸载时自动清理）。
- 目录选择器和网盘文件管理中的目录选择树不添加路径 Tooltip；当前目录位置由面包屑展示，不使用原生 `title` 或全局容器选择器。
- 短按钮、卡片工具与 ID 等简短 `<el-tooltip>` 统一依赖默认 `effect="dark"` 继承上述 `.el-popper.is-dark` Apple HIG 质感，模板不再冗余书写 `effect="dark"` 或叠加 `qms-contained-tooltip`，也不全局覆写 `.el-popper.is-light` 浮层。

- 设置页和表单的保存类主操作（含 `SettingsDirtyBar` 的保存按钮）统一使用主题品牌色 `type="primary"`；启动和恢复等正向动作使用 `success`；暂停、停止（含同步／刮削目录卡片停止按钮）、重试、恢复备份和数据库修复等有风险但非删除动作使用 `warning`；删除、清空和撤销使用 `danger` 并保留确认步骤；测试、搜索、生成和添加等中性主动作使用 `primary`。保留三处视觉降噪例外：传输队列工具栏（`TransferQueueToolbar.vue`）的刷新、全部暂停、全部恢复、重试失败、清空等待及上传队列页头「处理结果」均采用无冲突语义 `type` 的纯中性按钮（`.queue-neutral-btn`，禁用态使用 `--qms-text-secondary`／`--qms-border-default`，仅「清空完成/失败」使用无硬框柔红 `.qms-btn-tinted-danger`，危险／风险确认仍在对应确认气泡或弹窗中保持语义色）；刮削记录顶栏（`AppScrapeRecords.vue`）的全局操作收口至 `PageHeader #actions`（清除失败／导出等采用中性默认按钮，清空记录采用 `type="danger" plain`），选中项批量条（`.scrape-batch-bar`）的「删除所选记录」与同步记录／文件管理批量条统一采用 `.qms-btn-tinted-danger`，仅筛选保留 `primary` 主层级；日志工具栏（`LogActionToolbar.vue`）的「清空」（仅清当前显示缓冲）与拆分式「查看日志」按钮采用默认中性样式，保持连接（`primary`）／断开（`danger`）的视觉主次。
- **确认交互分级**：高频或卡片级就地确认（如同步／刮削目录卡片删除与停止、云盘账号与通知渠道卡片删除、同步记录单条与批量删除、队列「重试失败」与「清空完成/失败」、刮削记录「删除所选记录」「重新整理所选」与「清除失败记录」、API Key 删除、登录设备撤销、STRM 正则与元数据扩展名清空、115 OAuth／百度网盘外链授权跳转确认）统一使用就地气泡 `components/common/InlineConfirmPopover.vue`（全仓不再使用 `el-popconfirm`，内置 `:popper-options="{ strategy: 'fixed' }"` 防止滚动或固定列表格裁切，支持取消按钮、`Escape` 键与禁用／在途 `loading` 互斥锁，并在 `onDeactivated` 与 `onUnmounted` 时关闭气泡并解绑全局 `keydown` 监听，防止 KeepAlive 缓存页切走后残留幽灵浮层或拦截其他页面快捷键）；应用壳层退出登录使用零依赖原生就地确认气泡（`AppSidebar.vue` / `AppMobileHeader.vue`，守住首屏不引入 `ElPopover`/`ElMessageBox` 红线）；不可撤销或高危批量破坏性操作（如删除网盘文件、清空等待队列、清空刮削记录双确认、删除分类策略、恢复数据库）保留强确认弹窗 `ElMessageBox.confirm`。
- **即时状态分段筛选**：同步目录、刮削目录、云盘账号、同步记录、刮削记录与上传／下载队列的状态筛选统一使用 Element Plus `<el-segmented>`（外包横向防溢出容器 `.status-filter-bar`，消费 `--qms-bg-track`/`--qms-bg-hover` Token）。刮削记录与上传／下载队列复用既有后端状态筛选参数；同步目录、刮削目录、云盘账号与同步记录在客户端零请求即时过滤，列表非空但筛选结果为空时给出空筛选提示与「查看全部」复位入口。
- **管理卡片工具、防重入与表单弹窗保护**：`EntityCard`（云盘账号、同步目录、刮削目录，恢复 `.qms-card` 柔影与顶高光、顶部 3px 渐变 `--qms-status-*-bar`、无头底硬线与透明脚栏）以及通知渠道、分类策略等管理卡片底部的次级辅助工具统一使用无框 `--qms-bg-grouped` `30px` 中性圆形 `.qms-card-tool` 按钮（按下 `scale(0.92)`，危险操作附加 `.qms-card-tool--danger`）；`CopyTextButton` 的 `iconOnly` 模式默认 `--qms-text-muted`（输入框前置/后置后缀槽使用 `--qms-text-secondary`）、悬停／聚焦切换 `--qms-brand` 并透传 `:title` 原生提示（用于同步／刮削目录源路径、Cron 示例、媒体库 Webhook 链接、两步验证密钥与 API Key），非操作性示例 URL（如 STRM 示例 URL）不重复挂载复制按钮；详情区（`QueueTaskDetails`、`RecordDetailDescriptions`、`ScrapeRecordDetailDialog`、`AppSyncRecords`、`AppSyncTaskDetail`）的图标型 `CopyTextButton` 均紧邻字段标签渲染（`inline-flex` + `gap: 4px`，不置于值行最右端），`SyncTaskFailures` 失败条目采用 `justify-content: flex-start; gap: 6px;` 与 `.scan-failure-text { flex: 0 1 auto; min-width: 0; }` 使复制图标紧随文本；同步目录区分 `startingMode: 'full' | 'inc' | null` 避免全量与增量按钮双转圈；目录启停、定时开关、删除、渠道测试、分类保存／删除、API Key 删除和账号授权等交互加 in-flight 防重入早退与 `:loading`；媒体服务器 API Key 输入框提供 `show-password` 显隐切换；含未保存编辑态的表单弹窗、授权弹窗与回滚确认弹窗显式设置 `:close-on-click-modal="false"`，涉及异步提交或识别的写入弹窗（如 `FileCreateDirDialog`、`FileTargetDialog`、`FileStrmTargetDialog`、`DirectoryRelationDialog`、`AccountFormDialog`、`V115AuthorizationChangeDialog`、`AppApiKeys` 创建弹窗、`ScrapeReScrapeDialog`、`AppNotificationChannels` 创建／编辑弹窗）在提交／处理在途期间同步通过 `:before-close`、`:close-on-press-escape="!loading"`、禁用关闭与取消按钮及请求上下文代次保护阻断关闭与跨实例误关；表单 `<el-form>` 统一绑定 `@submit.prevent` 拦截原生回车刷新，外部新窗口打开 `window.open(..., '_blank', 'noopener,noreferrer')` 统一附加 `noopener,noreferrer`（同源下载弹窗需检测拦截时使用 `window.open(url, '_blank')` 并在打开后置空 `popup.opener = null`）；固定右侧操作列的表格（`ResponsiveRecordTable`、`AppApiKeys`、`LoginSessions`）插槽使用 `v-if="$index >= 0"` 拦截幽灵探测挂载；异步提交处理器调用 Element Plus `validate()` 时统一使用 `.catch(() => false)` 或独立的 `try { await formRef.value.validate() } catch { return }` 捕获校验拒绝，避免校验失败对象上抛为未捕获拒绝或误报请求失败；位于 `<el-form-item label>` 之外的独立输入框与 `<el-switch>` 必须提供清晰的 `aria-label`。
- 设置页底部主操作使用 `size="large"`；工具栏使用默认尺寸；表格行内操作使用 `size="small"`、`link` 或 `text`。普通动作按钮优先使用 Element Plus 的 `:icon` 属性；下拉箭头、后缀状态图标等非主动作图标可以使用手写 `<el-icon class="el-icon--right">`。
- 已使用页面内状态提示（例如底部 `el-alert`）或右上角 `ElNotification` 展示操作结果时，不再额外弹出成功 `ElMessage` toast；校验失败、复制和独立列表操作等短生命周期反馈可以使用 `ElMessage`。页面级静态提示条直接放置于页面画布（如 `AppStrmSettings` 底部的 STRM Webhook `el-alert.webhook-warning` 不再套外层 `.qms-card`），卡片内辅助说明使用轻量段落（如 `AppBackupRestore` 的 `.upload-retention-note`，`--qms-text-secondary`），仅设置行内高危警示（如 `MediaServerSettings`「删除时联动删除网盘文件」`#extra`）使用浅底左边框警示块 `<div role="note" class="danger-callout">`（`--qms-warning-soft` 背景、`3px solid var(--qms-warning)` 左边框与 `--qms-text-regular` 正文），避免卡片内嵌套 `el-alert` 造成盒中盒。
- 空状态统一使用 `el-empty`，`image-size` 按容器层级取三级：页面级列表空态用 80，卡片内组件（图表、统计卡）用 60，小内嵌信息块用 40；新增页面按所在层级取值，不引入新的尺寸。
- 弹窗宽度按场景使用 `min(<N>px, calc(100vw - 32px))`（简单表单弹窗桌面端宽度不超过 `500px`，同类新增和编辑弹窗复用相同规则），同时由 `tokens.css` 全局声明 `.el-dialog:not(.is-fullscreen) { max-width: calc(100vw - 32px); }` 兜底防止窄屏水平溢出。字段较多时，弹窗最大高度为 `calc(100dvh - 32px)`，只让正文区域滚动。运行时返回的状态或错误文本按最坏长度布局，可换行、允许连续 URL 断行，并在内容区内滚动。
- 移动端表单标签置于控件上方；二维码授权短状态文本居中并使用 Element Plus 语义色，只有 `failed` 的长错误文本左对齐且可滚动。页面局部操作区使用带页面前缀的语义化类名，避免通用类命中全局样式后破坏 Flex 对齐。
- 共享目录选择器中，点击目录行或按 Enter / Space 只更新临时选择并展开 / 收起，底部“选择”按钮才提交给调用方；展开和重试等嵌套控件的键盘事件不得冒泡到目录行。每个子目录 `group` 必须是拥有其展开状态的 `treeitem` 的后代，子节点键盘事件也不得冒泡并激活父节点。空目录成功加载后缓存为叶子节点，加载失败必须显示可重试状态，不能把失败当成空目录。
- 目录选择器的子目录加载同样使用节点级递增请求序号。新建文件夹成功后必须使该父节点较早发出的列表请求失效，再按当前排序重新读取父目录，避免旧响应覆盖创建后的列表；叶子节点不设置 `aria-expanded`，只对可展开或尚未确认是否为空的目录设置该状态。
- 目录选择器使用面包屑和刷新按钮提供位置反馈，不增加搜索、收藏或最近目录等额外导航；面包屑使用 muted `›` 分隔符与 `--qms-brand` 按钮（`.selector-toolbar-actions` 垂直居中对齐），点击已加载的面包屑祖先目录只切换临时选择并展开该目录，仍需点击底部“选择”提交。`.tree-container` 采用 `--qms-bg-grouped`、`1px solid var(--qms-border-subtle)` 与 `--qms-radius-inner` Apple 分组容器；`TreeNode` 采用 Finder 紧凑行（`34px` 行高、`24×24` 展开槽、`--qms-bg-hover` 悬停、`--qms-bg-active` + `--qms-brand` 选中态与尾随 `<Check />` 选中勾）及暖色 `24×24` `.folder-badge`（未选中 `--qms-warning-soft`/`--qms-warning`，选中切换 `--qms-brand-solid`/`--qms-on-brand`），且 `DirectorySelector.vue` 与 `TreeNode.vue` 始终保持零原生 `title` 属性与零 `<el-tooltip>`。底部操作区采用 macOS 分栏布局（左侧 `新建文件夹` 带 `FolderAdd` 图标，右侧 `.footer-actions-right` 收纳 `取消` 与主操作 `选择`，`<=768px` 移动端垂直堆叠并由右侧按钮等宽占满），不重复展示当前路径。长路径允许面包屑换行，不能裁切末尾的当前目录。刷新只重建当前临时选择的祖先链：目录仍存在则保留选择，缺失则回退最近可选父目录；若父级是不可提交的根目录，清空临时选择并提示重新选择。树区域要在 `100dvh` 可视高度内滚动；加载遮罩挂在树的非滚动容器上，底部操作区保持可达。
- 本地目录选择器复用 `fetchIsFnOS()`，仅在确认原生 fnOS 时补充应用设置中的目录授权说明；Windows、普通 Linux、Docker 和网盘目录不显示，也不新增应用内授权入口。环境识别与目录加载独立，识别失败只隐藏补充说明，不改写目录错误；切换来源或卸载后旧识别结果不得回写。原生 fnOS 的版本更新页说明应用中心与手动 FPK 两种来源，继续隐藏网页在线安装入口，首次配置自动启动不改变这一限制。
- 当调用方以 `rootPath` 表示受限目录范围时，身份型目录源还必须传递对应的 `rootId`；选择器的初始加载和刷新都用该 ID 作为 `parent_id`，确保面包屑显示的范围与实际可选范围一致。
- 当受限根目录为空且没有临时选择时，可将已知的 `rootId` / `rootPath` 仅作为“新建文件夹”的父目录；根目录不应成为树节点或“选择”按钮可提交的值。
- 目录源类型、账号、`rootId` 或 `rootPath` 变化会使之前的根目录请求失效；选择器只接受最新一次根目录加载的成功、失败和结束状态，避免旧响应覆盖新的受限目录树。根目录加载或刷新校验期间，底部“选择”、新建入口和已打开新建弹窗的确认按钮必须禁用；新建请求进行期间也不得启动刷新，避免刷新候选树覆盖创建结果。在未渲染的受限根目录下新建成功时，同样使此前根目录请求失效，并按当前排序重新读取根目录；失败不得使创建操作被误报为失败。

### 目录表单回填与选项联动

- 刮削目录和同步目录的来源、账号变更只响应用户切换事件。编辑详情回填不得触发目录清理；桌面与移动布局调用相同的页面内处理函数。
- 新增时切换来源清空旧账号及关联目录；切换账号清空该账号所属的目录。目录 ID、显示路径、目录选择器临时上下文与派生的 STRM 路径同步失效，独立有效的本地输出路径保留。115 账号变化还需清空目录监控规则的远程目标，保留有效的本地监控配置；切到不支持目录监控上传的来源时清空规则。
- 刮削目录的媒体类型在编辑时由实际选择控件禁用，两端行为一致。新增时整理方式默认未选择，需要整理时必须手动选择；来源变化保留仍合法的选择，清空不再支持的选择。切到仅刮削时保留页面中的选择，提交时才转换为接口要求的 `same`；切回整理时沿用仍合法的选择。已有目录编辑时回显合法配置。
- 联动清理后沿用现有字段校验与请求错误提示，避免重复弹窗。命名模板的默认值与编辑回填规则见 [刮削命名模板](../reference/scrape-rename-templates.md#配置表单)。

## 验证方式

- 修改 Vue 组件、composable、HTTP 客户端或路由后，按 [验证说明](verification.md) 选择相应的前端验证。
- 改动接口字段、校验提示或状态枚举时，同时检查 [请求校验约定](request-validation.md)、相应架构契约和前端表单 / 展示映射。
