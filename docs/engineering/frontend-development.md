# 前端开发约定

> 职责：定义 Vue 前端的目录与类型归属、ESLint 架构门禁、HTTP/SSE 生命周期、路由与 KeepAlive 不变量及组件状态契约。
>
> 权威范围：本文档是前端工程架构、ESLint 门禁、状态流转与生命周期的唯一权威出处；UI 视觉、去 AI 味、组件选型、动效、主题与公共 `.qms-*` 地标见 [前端 UI 与交互规范](ui-guidelines.md)，输入范围常量与预检边界见 [请求校验约定](request-validation.md)，SSE 协议见 [实时事件](../architecture/realtime-events.md)。
>
> 修改时机：调整目录归属、ESLint 架构规则、KeepAlive 缓存名单、HTTP/SSE 生命周期或组件状态不变量时必须更新本文档。
>
> 相关代码：`frontend/eslint.config.js`、`frontend/vite.config.ts`、`frontend/src/`、`frontend/test/`。

## 目录与类型归属

`frontend/src/` 与 `frontend/test/` 采用清晰职责分层，不保留兼容副本或仅转发的桶导出：

- **路由页与嵌入 Tab 面板（`src/views/`）**：
  - 28 个路由直达页面位于 `src/views/<domain>/`（`accounts/`、`auth/`、`backup/`、`dashboard/`、`files/`、`queues/`、`scrape/`、`settings/`、`sync/`）。
  - 9 个非路由嵌入 Tab 面板统一位于 `src/views/<domain>/tabs/`（`scrape/tabs/` 2 个 + `settings/tabs/` 7 个，含 `LoginSessions.vue`）。
  - `MediaServerSettings.vue` 与 `FnosProxySettings.vue` 因跨 Emby/Jellyfin 端点参数化复用且与同域子组件强内聚，有意保留在 `src/components/media-library/`。
- **复用组件（`src/components/`）**：
  - `shell/`：应用壳组件（`AppSidebar`、`AppMobileHeader`、`SafeThemeBanner`、`RealtimeStatusBanner`、`DirectoryOperations`、`ThemeQuickPanel`、`GlobalRuntimeLogDialog`、`QuickJumpPalette`；其中 `ThemeQuickPanel`、`GlobalRuntimeLogDialog` 与 `QuickJumpPalette` 在 `App.vue` 内经 `defineAsyncComponent` 按首次触发懒加载，不进入首屏包）。
  - `common/`：不含业务 API、HTTP 或 store 依赖的共享 UI 原语（`PageHeader`、`PageStats`、`StatusFilterBar`、`EntityCard`、`ListStateBlock`、`SettingSection`、`SettingRow`、`SettingsTabShell`、`InlineConfirmPopover`、`CopyTextButton`、`SettingsDirtyBar`、`SettingsFeedbackAlert`、`ComponentErrorBoundary`、`CronPreviewInput`、`ResponsiveActionBar`、`ResponsivePagination`、`ResponsiveIconButton`、`VirtualCellTooltip`、`ThemeSceneArtwork` 等）。
  - 领域组件：`accounts/`、`auth/`、`backup/`、`cloud-auth/`、`dashboard/`、`files/`、`log/`、`media-library/`、`notification/`、`queue/`、`records/`、`scrape/`、`sync/`、`user-settings/`，遵循显式单向 `props` / `emits`。
- **类型、常量与测试**：
  - `src/constants/`：`http.ts`（`SERVER_URL`、规范化、`FETCH_ALL_PAGE_SIZE` 与 `HTTP_TIMEOUT_MS`）、`layout.ts`（响应式断点阶梯 `BREAKPOINTS = { xs: 360, sm: 480, md: 768, lg: 1024 }` 与 `MOBILE_BREAKPOINT_PX = 768`）、`validation.ts`（前后端一致的范围/枚举常量）。
  - `src/types/`：仅存放跨层共享的领域类型；API 专用响应类型就近放在 `src/api/`，控件局部类型留在组件旁；`src/api/` 不从 `components/` 导入类型。
  - `frontend/test/`：按 `components/`、`composables/`、`stores/`、`utils/`、`unit/`、`router/`、`regression/`、`support/` 分类维护；Vitest 测试使用 `*.test.ts`，构建产物检查脚本使用 `*.check.mjs`（如 `regression/charts-chunk-cycle.check.mjs`）。`.dockerignore` 忽略 `frontend/test/` 时，`tsconfig.vitest.json` 的 `include` 必须保留 `env.d.ts` 与 `src/**/*.d.ts`，防止 Docker 构建执行 `vue-tsc --build` 报 `TS18003`。
  - `vite.config.ts` 分包与测试配置：移动、重命名或新增共享 API、composable、通用组件或记录/队列组件时，必须同步更新 `vite.config.ts` 中 `app-http`（含首屏与共享层共用的 `constants/http.ts`、`constants/layout.ts`、`utils/timeUtils.ts`、`composables/useQuickJumpTrigger.ts`、`composables/useRuntimeLogDialog.ts` 与轻量响应/错误原语，避免拆出 `<100B` 微碎片）、`app-shared`（含 `ListStateBlock.vue` 与无表单/表格重依赖的共享 composable：`useDelayedFlag`、`useDialogSubmitGuard`、`usePendingKeys`、`useRelativeTimeNow`、`useStatusFilter` 等）、`app-shared-form`（含依赖 `ElSegmented` 的 `SettingsTabShell.vue` 与 `useHashTabs.ts`，严禁合入 `app-shared`）、`app-shared-table`（含依赖 `ElTooltip` 的 `VirtualCellTooltip.vue` 与 `ResponsivePagination.vue`，严禁合入 `app-shared` 或 `app-shared-form`）等手动分包路径正则；`mode === 'test'` 下必须保留 `environments.client.resolve.noExternal: ['element-plus']`，确保 Vitest 5 中 Element Plus 表单校验等 CJS/ESM 互操作正常。

完整目录树见 [仓库结构](repository-structure.md)。

## 架构门禁与工程准则

### ESLint 分目录架构门禁（全仓唯一出处）

`frontend/eslint.config.js` 通过 Flat Config 规则同时拦截静态 `import`、动态 `import()`（含字符串字面量与无插值模板字面量）及 Vue 模板 AST，在 `pnpm lint` 中强制执行以下 **6 条架构门禁**：

1. **禁止直接导入 `axios`**：除 `src/http/client.ts`、`src/http/errors.ts` 与 `src/**/*.d.ts` 外，禁止在 `src/` 值导入或动态导入 `axios`（仅允许 `import type`）；`isAxiosError` 由 `src/http/errors.ts` 统一再导出。
2. **禁止绕过 `useDeviceType` 导入设备监听**：除 `src/composables/useDeviceType.ts` 外，禁止通过 `@/utils/` 或任意相对路径静态导入 `deviceUtils` 的 `onDeviceTypeChange` 或动态导入 `deviceUtils`。
3. **`src/api/` 禁止反向依赖上层**：禁止静态或动态依赖 `components/`、`views/`、`stores/` 及非总线 `composables/`（仅放行零 DOM/Vue 的 `@/composables/useDirectoryOperationsBus`）。
4. **`src/components/common/` 禁止依赖业务/状态层**：共享 UI 原语禁止静态或动态依赖 `api/`、`http/`、`stores/` 或 `views/`。
5. **全仓禁止字符串事件总线**：禁止通过 `new CustomEvent(...)`、`new window.CustomEvent(...)` 或属性中转构造字符串事件总线；跨模块协调统一使用类型化模块或 composable（如 `useDirectoryOperationsBus`、`useBackupDialogSignal`）。
6. **`el-button` 动作图标统一使用 `:icon`（`app/arch-el-button-action-icons` / `qms/no-el-button-child-icon`）**：基于 `vue-eslint-parser` 模板 AST 规则，禁止在 `src/**/*.vue`（除 `src/components/common/ResponsiveIconButton.vue`）的 `<el-button>` 内手写非右置（未带 `el-icon--right` 类名）的 `<el-icon>` 子节点。

### 组件与组合式函数准则

- **写法与解引用边界**：统一使用 Vue 3 `<script setup lang="ts">` 与 Composition API。组合式函数接收普通响应式值时使用 `MaybeRefOrGetter` + `toValue()`；接收 axios 实例、回调、SDK client 等可调用对象时必须使用 `MaybeRef` + `unref()`，防止将可调用对象误当作 getter 执行。
- **单根 `v-show` 面板**：由 `v-show` 切换的嵌入 Tab 面板必须保持单一根节点或由宿主（优先复用 `SettingsTabShell` + `useHashTabs`）外包 `<div class="settings-tab-panel">`，防止 Vue 3 多根节点（Fragment）导致 `v-show` 失效与多标签重叠渲染。
- **表单与弹窗安全**：`<el-form>` 统一绑定 `@submit.prevent`；调用 Element Plus `validate()` 时显式捕获校验拒绝（`.catch(() => false)` 或 `try/catch`）；含未保存状态的写入弹窗设置 `:close-on-click-modal="false"` 与提交期关闭保护（可复用 `useDialogSubmitGuard`），宽度统一引用 `--qms-dialog-width-{xs,sm,md,lg,xl}`；外部链接使用 `'noopener,noreferrer'`（需检测拦截的同源下载弹窗使用 `window.open(url, '_blank')` 后置空 `popup.opener = null`）。
- **UI、动效与低配机视觉边界**：视觉底线、去 AI 味、组件选型、合成层动效与低配机克制准则见 [前端 UI 与交互规范](ui-guidelines.md)。

## HTTP 与实时状态生命周期

### HTTP 客户端、响应与设置反馈

- **单一客户端与领域封装**：`src/http/client.ts` 维护唯一 Axios 实例（超时、Cookie、CSRF 与认证并发失效单次处理），`main.ts` 通过类型化 `httpKey` 注入，调用方经 `useHttpClient()` 获取；`src/api/` 仅封装领域请求与响应提取，不添加全局拦截器或全局 `Content-Type`。
- **公共包络与安全错误**：`src/api/response.ts` 校验正文 `status` 与真实 HTTP 状态一致，保留合法零值（`null`、`false`、`0`、`""`、`[]`）与 `SettingsSaveResult` 的 `message`、`warnings`。`src/http/errors.ts` 只做纯错误分类（区分主动取消、`ETIMEDOUT`/`TimeoutError`、网络无响应与机器码如 `DATABASE_MAINTENANCE`），诊断信息仅保留方法、安全路径、状态、机器码与 `instance`，不输出凭据或 URL 查询参数。
- **作用域通知与脏态跟踪**：
  - 设置页保存、测试、提取与回读警告统一由 `utils/settingsFeedback.ts`（`notifySettingsFeedback`）按 `scope` 路由至右上角 `ElNotification`，由 `useScopedSettingsFeedback` 与路由守卫在失活/卸载/切页后自动清理，不触发视口滚动或强抢焦点；`SettingsFeedbackAlert` 仅用于首次加载失败重试提示与外观页实时 CSS 校验提示。
  - 有显式保存流程的设置页统一复用 `useSettingsDirty` 与 `SettingsDirtyBar`（深比较快照、`markSaved`、`discard`，首次读取失败时保持 `isDirty = false` 并禁止覆盖默认配置）。
  - 数据库恢复回执 `restore_receipt` 仅保存在 `stores/backup.ts` 内存闭包中，经 `X-Restore-Receipt` 请求头传递，不写入 URL 或 Web Storage。
  - **后台任务结果轻提示与标签页开关（`utils/taskToastPrefs.ts`、`composables/useTaskResultToasts.ts`、`utils/taskResultNotifier.ts`）**：在已认证且非认证隔离页（`login`/`setup`/`init`）时按需使用偏好开关，可在「外观与主题」的「浏览器任务提示」开关即时保存。开关偏好以固定 3 布尔结构 `{ onFailure, onSuccess, showTabTaskTitle }`（`< 128B` JSON，三项默认均 `false`，带异常降级）存入浏览器 `localStorage['qms:task-toast-prefs:v1']`，严禁将事件流水、去重键或历史列表写入 Web Storage；开启 `onFailure` / `onSuccess` 时同类同结果事件在 `3000ms` 窗口内内存合并并设桶数上限（`<= 64`），flush 后立即清空，登出（`clearAuth()`）、进入隔离路由与卸载时清理全部计时器与桶；`ElNotification` 渲染逻辑经 `utils/taskResultNotifier.ts` 在真正弹出时按需动态加载，不拉入首屏分包。
  - **首页自定义布局与按需总览拉取（`utils/homeLayoutPrefs.ts`、`composables/useHomeBentoLayout.ts`、`composables/useHomeCardDrag.ts`、`components/dashboard/DashboardCard.vue`、`components/dashboard/HomeLayoutEditorBar.vue`、`composables/useDashboardSummary.ts`）**：首页 9 张完全独立的可定制卡片（默认顺序 `announcement`、`action-required`、`business-overview`、`v115-monitor`、`v115-chart`、`upcoming-schedules`、`recent-activities`、`version`、`usage-tips`，115 接口监控与 115 请求趋势拆分为两张独立卡片，无 115 账号时仍折叠为单条轻量提示且零 115 监控请求）的顺序、显隐、每卡列宽（`spans`，仅持久化非默认列宽）与快速上手展示模式（`onboardingMode: 'auto' | 'shown' | 'dismissed'`，支持卡片跳过及在编辑条中随时重新呼出，含 4/4 完成后手动查看；不计入默认布局判断，点击「恢复默认」仅还原 9 张卡片配置并原样保留 `onboardingMode`）以严格白名单结构 `{ order, hidden, spans, onboardingMode }` 存入 `localStorage['qms:home-layout:v1']`。除无外框磁贴的「业务总览」与轻量告警条「需要处理」外，首页标准内容卡片统一使用 `DashboardCard.vue`（输出 `.qms-dashboard-card` 地标，统一桌面 `16px 18px` / 移动 `14px 16px` 内边距、单行 `28px` / 双行 `32px` 两档图标与 `<h2>` 标题，内部使用 `:where(...)` 与 `--qms-dashboard-card-padding*` 变量保持自定义 CSS 无 `!important` 覆盖能力），避免后续新增卡片间距与标题漂移。首页采用 12 列容器查询 Dense Bento 网格（`@container home-flow (min-width: 820px)` 配合 `grid-auto-rows: 4px` 与 `useHomeBentoLayout` 对 `.home-card-inner` 的 `ResizeObserver` / 直接子节点 `MutationObserver` 测算及 12 列 Skyline 选位：优先最低行高与最小接缝落差面积，仅在最低候选会劈裂宽平台且后续存在依赖该宽度的宽卡、同时当前卡无法完整沉入凹槽（`primary.y + rowSpan > alt.y`）时改选非劈裂轨道；判定仅读取后续卡片静态列宽而不依赖其高度，保证前序卡片不受后序卡片异步增高反噬，同时保留大高度差与多张小卡拼满宽低谷时的自然补位），按内容自然高度紧密向上自动补齐（彻底消除高卡展开时的邻列灰块与拉伸白边，条件空卡零高度隐藏），浏览态与编辑态严格所见即所得，编辑态每张支持调宽的卡片可在允许列宽内（`1/3`、`1/2`、`2/3`、`全宽`）自由切换。正常浏览态零编辑开销：不挂载编辑栏（`HomeLayoutEditorBar.vue` 仅在进入编辑态时经 `defineAsyncComponent` 懒加载）、不渲染拖拽手柄与编辑外壳、不绑定窗口指针监听且不常驻 `will-change`；拖拽与排序通过全向 2D 指针命中检测（扣除兄弟卡 FLIP 过渡位移后的真实文档流坐标）+ 原生 2D FLIP 排序（换位时同步校正 `left/top` 锚点，遵循 `prefers-reduced-motion: reduce`），结束即清理全部监听与内联样式。隐藏卡片经 `v-if` 卸载不发任何后台请求；`GET /api/dashboard/summary` 经 `computeRequiredSummarySections()` 传递 `?sections=` 最小子集（`onboardingMode: 'shown'` 始终附带 `onboarding`、`'dismissed'` 不再请求；所有依赖总览的卡片均隐藏时跳过初始请求并暂停 SSE 补读；编辑态重新显示未拉取子域的卡片时自动补读一次）。

### 快照、SSE 与轮询不变量

- **权威快照与事件收敛**：分页列表与详情页以 HTTP 响应为权威快照；全局 SSE 事件仅作“可能变化”的至多一次失效通知，触发合并补读，不替代可靠队列。账号授权状态必须读取 `/api/account/list` 返回的 `authorized` 布尔字段，不得通过本地字段推断。
- **请求代次与生命周期清理**：所有异步加载与轮询必须通过 `useActiveRequestGate` / `generation` 令牌与 `AbortController` 隔离过期响应（非组件 store 配合 `onScopeDispose` 或显式停止）；页面切入 `onDeactivated`、`onBeforeUnmount` 或 `document.hidden` 时暂停非必要定时器与在途请求，恢复可见后立即收敛。
- **后台目录操作**：通过 `Prefer: respond-async` 提交，返回 HTTP `202` 时由 `DirectoryOperations.vue` 与 `composables/useDirectoryOperationsBus.ts` 持续追踪终态并静默刷新目录列表（单条 `404` 剔除追踪而不阻塞同批通知）。

## 路由与 KeepAlive 不变量

- **同步懒加载壳与 KeepAlive 名单**：业务路由通过 `router/asyncRoute.ts` 的 `createAsyncRouteComponent` 包装（保持组件名、路由身份与 `ensureCustomCssOrder()` 样式置底，支持经 `options.loadingComponent` 指定专用加载占位——`/login` 使用与登录双栏卡片等高对齐的 `LoginRouteLoading.vue` 消除首屏骨架跳动），禁止把 `defineAsyncComponent()` 直接作为路由 `component`。`App.vue` 通过 `<keep-alive :include="cachedComponentNames" :max="isMobile ? 2 : 3">` 精确缓存以下 **5 个列表页组件**：
  1. `AppUploadQueue`
  2. `AppDownloadQueue`
  3. `AppSyncRecords`
  4. `AppScrapeRecords`
  5. `AppFileManager`
- **滚动与状态持久化**：上述 5 个列表页通过 `usePageScrollRestore` 联动 `hasLoaded` 与 `stores/pageState.ts`（含原型污染防护与 `sessionStorage` 去重写入）；`stores/auth.ts` 的 `clearAuth()` 必须同步清空内存与 `sessionStorage` 页面状态、清零标签页活跃任务计数、清理后台任务结果提示的内存合并缓冲区并停止非恢复态备份弹窗，防止跨账号残留。
- **视图键、路由过渡与历史兼容性**：4 个多标签设置页（`settings-account-security`、`settings-media-library`、`settings-operations`、`settings-scrape`）与上述 5 个 KeepAlive 列表页通过 `getRouteViewKey` 以稳定 `route.name` 为视图 key，其余页面使用 `routeView.path`（而非 `fullPath`），防止剥离 `?safe_theme=1` 等 query 时重建页面丢失草稿。`App.vue` 在 `ComponentErrorBoundary` 内以 `<Transition name="qms-page" @leave="(_el, done) => done()">` 包裹 `<keep-alive>`，仅做纯 `opacity` 入场淡入（严禁对路由根节点施加 `transform` 以免破坏后代 `fixed`/`sticky` 定位）并同步卸载旧页（零双页重叠闪烁，零延迟影响 `onActivated` 与 `usePageScrollRestore`）；`RouteLoading` 保持 `delay: 0` 立即挂载并通过 CSS `150ms` 延迟淡入抑制快速切页闪烁。已发布正式路由移动/改名须保留无 `meta.showInMenu` 的 `redirect`（如 `v0.15.21` 已发布的 `/settings/update` 保留隐藏重定向至 `/update` 并透传 query；历史过渡锚点 `#update` 不再保留）；路由表末尾必须保留 `/:pathMatch(.*)*` 回首页兜底以维持 `requiresAuth` 守卫；页面标题统一收口至 `utils/documentTitle.ts`（`setRouteDocumentTitle` / `setActiveTaskTitleCount` / `syncDocumentTitle`），路由基准标题仅在 `router.afterEach` 导航完成后更新；`useGlobalTaskActivity` 仅当 `showTabTaskTitle` 开启且处于已认证非隔离页时才订阅标题相关 SSE 事件并叠加 `(N) <状态> · <页面> - QMediaSync` 前缀，关闭开关、登出或切入隔离页时立即取消该模块 SSE 订阅并复原干净标题；返回/取消使用 `navigateBackOrReplace`，表单保存成功直接 `replace`。
- **全局快速跳转与设置项检索（`composables/useQuickJumpShortcut.ts`、`composables/useQuickJumpTrigger.ts`、`utils/quickJump.ts`、`utils/quickJumpSettings.ts`、`utils/settingFocus.ts`、`components/shell/QuickJumpPalette.vue`）**：仅在已认证且非认证隔离页响应 `Ctrl+K` / `Cmd+K`（焦点位于 `input`、`textarea`、`select` 或 `[contenteditable]` 时不劫持输入），同时由 `App.vue` 经纯 Vue `InjectionKey`（`provideQuickJumpTrigger`）向桌面 `PageHeader` 右侧动作区搜索胶囊与移动端 `AppMobileHeader` 搜索按钮提供入口；弹层与声明式设置项索引 `utils/quickJumpSettings.ts` 均经 `defineAsyncComponent` 懒加载，严禁进入首屏入口或 `app-shared`。弹层基于 `router.getRoutes()` 的 `meta.showInMenu`/`meta.parent` 与设置项索引支持标题/分组/关键词/路径匹配（界面不暴露原始路径文本，高亮片段纯文本渲染零 `v-html`）、`↑`/`↓` 循环、`Enter` 跳转与 `Esc`/`Ctrl+K`/遮罩关闭并恢复原焦点；选中设置项后携带 `hash` 与 `?setting=<label>` 跳转，由 `utils/settingFocus.ts`（`useSettingFocusOnRoute`）通过 `MutationObserver` 事件驱动（`2600ms` 超时兜底）跳过 `v-show` 隐藏标签面板并定位可见 `SettingRow`（`data-setting-key` / `data-setting-label`；若目标仅被当前可见视图内的 `<el-collapse-item>` 折叠面板收起，则自动展开并等待其高度过渡完成（`transitionend` + `380ms` 兜底，减弱动效模式跳过等待）后再继续定位），经双帧布局稳定后居中滚动（遵守 `prefers-reduced-motion`）并聚焦首个可用交互控件，由 `IntersectionObserver` 等待目标进入视口后再施加 `2600ms` 的 `.qms-setting-highlight` 平滑淡出高亮（正常模式监听 `animationend` 清理并配 `500ms` 兜底定时器、同时于 `260ms` 后执行单次异步撑高校准补滚，减弱动效模式按 `2600ms` 定时清理），并在收尾阶段通过 `router.replace` 错峰剥离 `setting` 参数（保留 `hash` 与其他 query，不触发重建）。
- **KeepAlive 白名单 `route.query` 消费**：从首页提醒或外部入口经 `route.query`（如 `?status=failed`、`?status=unauthorized`）跳入目标列表页时，仅接受白名单内合法筛选值；在 `onMounted` 与 `onActivated` 中均须执行消费逻辑，命中后应用筛选、将分页重置为 `currentPage = 1` 并触发数据加载，随后立即通过 `router.replace` 剥离已消费的 query 参数。因 `getRouteViewKey` 按 `route.name` 生成视图 key，剥离 query 不会重建页面，同时避免后续再次激活页面时把用户手动切换的筛选条件锁死在旧 query 上。
- **菜单归属与侧栏护栏**：一级菜单仅作 `redirect` 容器，子菜单归属以 `meta.parent` 为唯一来源（`版本更新` 路由 `/update`、`name: 'update'` 无 `meta.parent`，作为独立一级菜单位于「系统设置」之后）；侧栏顶部品牌区提供纯图标调色板外观速选入口（零依赖原生气泡），侧栏底部「使用帮助」上方常驻「运行日志」入口（移动端同步在 `AppMobileHeader` 用户菜单中提供，且可在 `Ctrl+K` / `Cmd+K` 面板检索唤起），点击打开按需懒加载的 `GlobalRuntimeLogDialog`（关闭、切入认证隔离页或 `clearAuth()` 登出时自动关闭并断开 SSE 流）；`App.vue` 维持薄装配壳（不静态导入 `stores/backup.ts`、`api/backup.ts`、`ElDropdown` 或 `ElMessageBox`），并挂载 `useUpdateBadge()`（初始化拉取 `/api/update/status`、订阅 SSE `update_status_changed` 并在切回前台满 `1h` 且开启自动检查时补查，无前端轮询定时器）将 `hasUpdate` 传入 `AppSidebar.vue` 渲染柔和绿色「新」胶囊角标（`.qms-menu-badge`）；`.el-menu-vertical` 必须保留 `will-change: transform` 以规避 Chromium 子菜单位移后 `<svg><path>` 漏绘缺陷；移动端抽屉仅在打开/关闭过渡态启用 `will-change: transform`，开关通过 `:inert` 与 `focusNavigation()`/`focusMenuToggle()` 隔离并恢复焦点。

## UI、主题与公共地标入口

Design Token、6 套内置主题、独立强调色、响应式断点、自定义 CSS 6 道安全护栏（`frontend/index.html`、`src/assets/tokens.css`、`src/assets/themes/`、`src/theme/appearance.ts`）见 [前端 UI 与交互规范 · 主题与自定义 CSS 安全护栏](ui-guidelines.md#主题与自定义-css-安全护栏)；所有禁止擅自改名的 `.qms-*` 公共语义地标类名与属性钩子见 [公共样式地标约定](ui-guidelines.md#公共样式地标约定)。

## 关键交互与组件不变量

- **Element Plus 固定列探测幽灵节点防护**：带固定操作列的 `ElTable`（如 `ResponsiveRecordTable`、`AppApiKeys`、`LoginSessions`、`StrmResultsDialog`）插槽必须通过 `$index >= 0` 拦截 `.hidden-columns` 探测渲染幽灵节点。
- **文件管理常驻选择列与晚到事件**：`AppFileManager` 桌面与移动端原生选择列必须常驻（退出批量仅收窄隐藏内部控件），严禁增删首列切换批量模式以免重建单元格与图标/菜单；退出批量后晚到的非空全选/选择事件须同步清空原生表格。
- **批量写入失败保护**：批量删除、单个或批量移动/复制发出后失败时，保留原错误提示、清空旧选择并强制重读操作目录，同时关闭移动/复制目标弹窗，前端绝不自动重发写入请求；切换账号、目录或离页后旧请求不得污染新上下文。
- **遮罩层叠与浮层定位**：正文局部 `v-loading`（`.main-content .el-loading-mask:not(.is-fullscreen)`）层级须低于移动抽屉遮罩与侧栏，且不得为 `.main-content` 引入隔离层叠上下文；表格、菜单及确认浮层 Tooltip 统一使用 `strategy: 'fixed'`（配 `.qms-contained-tooltip`），严禁改为 `absolute` 导致被滚动容器裁切。
- **菜单动态展开同步**：`el-menu` 仅在初始化读取一次 `default-openeds` 且不监听该 prop；SPA 内跳转至 `meta.showInMenu: false` 的详情或表单子页时，必须按 `meta.parent` 调用菜单实例 `open()` 补足展开。
- **超时与认证错误边界**：Axios 实例开启 `transitional.clarifyTimeoutError`，`http/errors.ts` 仅将 `ETIMEDOUT` 与 `TimeoutError` 归为超时，浏览器中止产生的 `ECONNABORTED` 不冒充超时；写入超时不自动重发；登录凭据失败固定显示「登录失败」而不透传具体原因。
- **目录关联与设置状态隔离**：关联目录弹窗（`useDirectoryRelationDialog`）须同时读到候选目录与当前绑定后才允许保存，编辑详情回填不得触发来源/账号联动清理；通知规则切渠道或重开先清空旧列表，仅接受当前窗口代次结果且失败不残留他渠道规则；备份下载须识别以 `Blob` 接收的 JSON 错误响应而非保存为 ZIP。
- **账号行隔离、更新核验与目录选择器**：账号状态检查结果、错误与 loading 只归属发起请求的当前账号 ID，刷新/删除后旧响应严禁按原数组下标回写；在线更新重启丢失进度时只有实测运行版本等于目标版本才提示完成；`DirectorySelector` 根目录读取失败禁止视为空目录，受限根目录不可作为树节点或「选择」提交值，`TreeNode` 叶子节点禁止设置 `aria-expanded`。
- **时间精度、共享相对时钟与无损字节换算（`utils/timeUtils.ts`、`composables/useRelativeTimeNow.ts`、`utils/fileSizeUtils.ts`）**：所有业务与审计时间戳按后端返回的 **UTC Unix 毫秒 `int64`** 直接以 `new Date(ms)` 本地格式化（`0` 视为未设置，严禁再做 `* 1000`）；7 天内的近期时间与下次定时运行时间分别使用 `formatRelativeTime` / `formatUpcomingTime`（可配合 `isWithinRelativeWindow` 判定窗口）渲染相对文案，并在 Tooltip（固定 `strategy: 'fixed'` + `.qms-contained-tooltip`，大表复用 `VirtualCellTooltip`）中展示完整绝对时间，超窗自动回退绝对时间；所有相对时间统一订阅 `useRelativeTimeNow()` 全局共享分钟级时钟（单一定时器按订阅计数启停、`document.hidden` 时暂停并在恢复可见后立即刷新、作用域销毁经 `onScopeDispose` 释放），严禁按卡片或表格行各自创建定时器；耗时展示统一经 `formatDurationMs` / `formatSyncDuration` 优先渲染毫秒（`queueTaskDetailUtils.ts` 同用 `formatDurationMs`）。所有视频大小阈值与日志上限表单统一通过 `createLosslessMiBBaseline` / `resolveLosslessBytes` 执行 **Byte ↔ MB（1024 进制）无损表单往返**（回显保留精确字节基线，未编辑字段回传原精确字节），文件与配额标签统一按 1024 进制展示为 `B`/`KB`/`MB`/`GB`/`TB`/`PB`。

## 验证方式

- 修改组件、composable、HTTP 客户端或路由后，按 [验证说明](verification.md) 运行对应的 `pnpm lint`、`pnpm format:check`、定向 Vitest 与 `pnpm run type-check`（涉及路由/分包/入口时运行 `pnpm run build && pnpm run check:build`）。
- 调整请求字段、范围常量或校验提示时，同步检查 [请求校验约定](request-validation.md) 与 `frontend/src/constants/validation.ts`。
