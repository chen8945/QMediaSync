# 工具函数目录

`frontend/src/utils` 存放前端跨组件复用的小工具。当前目录按功能拆分为以下文件。

## clipboard.ts

文本复制辅助：

- `copyText(content)`：优先使用 Clipboard API；不可用、权限不足或非安全上下文失败时回退到 `document.execCommand('copy')`。空文本或两种方式都不可用时返回 `false`。

## csrf.ts

浏览器 Cookie 中 CSRF Token 的读取和请求方法判断：

- `shouldAttachCSRFToken(method)`：仅对 `POST`、`PUT`、`PATCH`、`DELETE` 返回 `true`。
- `getCSRFTokenFromCookie()`：读取并解码 `csrf_token` Cookie；Cookie 不存在时返回空字符串。

该文件由 `frontend/src/http/client.ts` 使用。Cookie、请求头和服务端校验的安全契约见 [认证与浏览器会话](../../../docs/architecture/authentication-sessions.md)。

## httpErrorNotification.ts

HTTP 错误的展示层提示：

- `notifyHttpError(error, label, options)`：调用 `parseHttpError`；`shouldNotify` 为真时以 `label` 输出筛选后的诊断并 `ElMessage.error`，`messagePrefix` 用于显示“操作：原因”，与最终消息相同时不重复拼接。返回解析结果。`http/` 本身不弹窗。

## homeLayoutPrefs.ts

首页 9 张独立卡片的布局偏好持久化、列宽管理与按需总览子域计算：

- `HOME_LAYOUT_STORAGE_KEY`（`qms:home-layout:v1`）、`DEFAULT_HOME_CARD_ORDER`、`HOME_CARD_META`、`HOME_CARD_SPAN_LABELS`、`OnboardingDisplayMode`、`HomeCardSpan`
- `sanitizeHomeLayoutPrefs(raw)`、`loadHomeLayoutPrefs()`、`saveHomeLayoutPrefs(prefs)`、`resetHomeLayoutPrefs(preserveOnboardingMode)`、`isDefaultHomeLayout(prefs)`、`getVisibleHomeCardIds(prefs)`（`isDefaultHomeLayout` 仅检查 9 张卡片配置，重置布局时保留当前 `onboardingMode`）。
- `getHomeCardSpan(prefs, cardId)`：返回卡片在 12 列 Dense Bento 网格下的当前列宽（优先取合法用户自定义 `spans[cardId]`，否则回退 `HOME_CARD_META[cardId].defaultSpan`；保存时自动剔除默认列宽以保持存储精简）。
- `computeRequiredSummarySections(visibleCardIds, onboardingMode)`：按当前可见卡片集合与快速上手展示模式计算 `/api/dashboard/summary` 所需的最小 `sections` 白名单子集（全部总览依赖卡片隐藏且未呼出快速上手时返回空数组以跳过请求）。
- `reorderHomeCardsByVisibleIndex(fullOrder, visibleOrder, fromVisibleIndex, toVisibleIndex)`：在完整卡片顺序中按可见槽位移动卡片。

## cloudAccountUtils.ts

云盘账号和 115 开放平台应用信息展示辅助：

- `CloudAccountAppInfo`
- `isCustomV115App(account)`
- `getV115AppInfoRows(account)`

## deviceUtils.ts

设备类型判断和窗口尺寸变化监听：

- `isMobile()`
- `onDeviceTypeChange(callback)`

`deviceUtils.ts` 是底层工具。Vue 组件需要响应屏幕尺寸变化时，应使用
`frontend/src/composables/useDeviceType.ts`，由 composable 统一管理监听和卸载清理；
不要在组件中直接调用 `onDeviceTypeChange()`。

```typescript
const { isMobile } = useDeviceType()
```

## directoryRunStatusUtils.ts

同步目录与刮削目录运行状态的展示映射：

- `DirectoryRunStatusRow`
- `DirectoryRunStatusTone`
- `getDirectoryRunStatusClass(row)`
- `getDirectoryRunStatusTone(row)`
- `getDirectoryRunStatusText(row)`

按 `is_running`（2 运行中 / 1 等待中 / 其他 空闲）返回状态类名、`EntityCard` 色调（`'running' | 'waiting' | 'idle'`）或文本；类名对应的卡片样式由各页面自身定义。

## directoryUploadFormMapper.ts

目录监控上传规则表单（`AppDirectoryUploadForm.vue`）的无状态 `form ↔ DTO` 纯映射与路径边界辅助：

- `DirectoryUploadBindingMode` / `DirectoryUploadFormState` / `DirectoryUploadDirtyInput` / `DirectoryUploadFormBackfill` / `DirectoryUploadSyncPathPatchResult`
- `createDefaultDirectoryUploadFormState()`
- `parseDirectoryUploadJsonStringArray(raw)`
- `normalizeDirectoryUploadRemotePath(value)` / `isDirectoryUploadRemotePathWithin(child, parent)`
- `directoryUploadRuleToFormState(rule)`：将后端规则 DTO 回填为表单初始值与无损 MiB 基线（`min_video_size_bytes: null` 映射为 `-1` 继承语义，非法 JSON 字符串数组安全回退空数组）。
- `resolveSyncPathBindingPatch(form, syncPath, resetRemoteIfOutside)`：绑定同步目录时同步来源／账号／本地目录，并按远端目录归属决定是否重置远端上传目录。
- `normalizeDirectoryUploadFormForDirty(value)` / `buildDirectoryUploadSavePayload(form, options)`：统一脏检查快照与提交 DTO 构造；**`remote_root_path` 严格保留首尾空格**（与后端边界一致），并按绑定／独立模式与 `strm_enabled`/`custom_strm_config` 开关裁剪 STRM 字段。

## directoryUploadRules.ts

目录监控上传规则的页面展示辅助：

- `groupDirectoryUploadRulesBySyncPath(rules)`
- `getEnabledDirectoryUploadRules(rules)`
- `formatDirectoryUploadStatus(rules, masterEnabled, loadFailed)`
- `formatDirectoryUploadPathSummary(rules)`

这些函数只聚合或展示已取得的规则，不校验规则合法性，也不写入后端。规则保存、幂等和错误契约见 [同步目录聚合 API](../../../docs/reference/sync-path-api.md)。

## externalUrl.ts

外部跳转与新窗口打开的 URL 协议白名单校验：

- `parseSafeExternalHttpUrl(rawUrl)`：仅放行合法的 `http:` 与 `https:` 绝对地址并返回规范化 `href`；空串、相对路径、协议相对地址及 `javascript:`、`data:`、`file:`、`ftp:` 等非 HTTP(S) 协议一律返回 `null`。由系统更新手动下载（`useUpdate.ts`）与云盘 OAuth 外部授权跳转／弹窗（`useCloudAccountOAuth.ts`）共用。

## fileIconUtils.ts

文件类型识别和 Element Plus 图标组件映射：

- `getFileType(filename)`
- `getFileIconByName(filename, isDirectory)`

```typescript
const icon = getFileIconByName('movie.mp4')
```

图标函数通过 `components/common/iconRegistry.ts` 返回实际 Vue 组件，可直接交给 `<component :is="icon">`，无需全局注册图标名称。目录判断优先于扩展名；文件夹使用 `Folder`，视频使用 `VideoPlay`，图片使用 `Picture`，NFO 和未知文件使用 `Document`。这些分类只用于展示及现有筛选，不替代网盘的原生类型排序。

支持的视频扩展名：`mp4`、`mkv`、`avi`、`mov`、`wmv`、`flv`、`m4v`、`webm`、`ts`、`rmvb`、`rm`、`3gp`、`mpg`、`mpeg`。

支持的图片扩展名：`jpg`、`jpeg`、`png`、`gif`、`bmp`、`webp`、`svg`、`ico`、`tiff`、`tga`。

## fileSizeUtils.ts

文件大小格式化与无损字节表单换算：

- `BYTES_PER_KIB` / `BYTES_PER_MIB` / `MAX_SAFE_MIB`
- `formatFileSize(bytes)`：按 1024 进制格式化为 `B`、`KB`、`MB`、`GB`、`TB`、`PB`（四舍五入满 1024 自动进位），无效或负值返回 `'N/A'`。
- `bytesToMiBDisplay(bytes)` / `mibInputToBytes(mib)` / `isExactMiBDisplay(rawBytes)`
- `createLosslessMiBBaseline(rawBytes, options)` / `resolveLosslessBytes(baseline, currentMiB)` / `formatExactBytesHint(baseline)`：所有 MB（1024 进制）输入表单共用，加载保留精确字节基线，未编辑字段原样回传精确字节。

## logLevel.ts

日志等级选项和前端筛选：

- `LogLevelOption`
- `LOG_LEVEL_OPTIONS`
- `DEFAULT_VISIBLE_LOG_LEVELS`
- `isLogLevel(value)`
- `filterLogEntriesByLevels(entries, levels)`

筛选函数返回传入列表中等级被选中的条目；空等级列表返回空数组。

## markdown.ts

懒加载的共享 Markdown 渲染与安全清洗工具（供系统更新说明 `AppUpdate.vue` 与首页系统公告 `AnnouncementCard.vue` 共用）：

- `MarkdownRenderer`
- `loadMarkdownRenderer()`：按需动态导入 `markdown-it`（`html: true, breaks: true, linkify: true`）与 `dompurify`，避免进入首屏主包；在 `DOMPurify` 清洗后统一为 `http(s)` 与协议相对外链（`//host`）补齐 `target="_blank" rel="noopener noreferrer"`，加载失败自动清理缓存以支持重试。

## messageBoxUtils.ts

ElMessageBox 确认弹窗的取消判定：

- `isMessageBoxCancelError(error)`

同时兼容 ElMessageBox 默认 reject 的 `'cancel'` / `'close'` 和消息包含“用户取消操作”的包装错误；调用方据此跳过用户主动取消时的错误提示。

## notificationUtils.ts

通知渠道、事件类型和展示文本辅助：

- `ChannelType`
- `EventType`
- `NotificationChannel`
- `NotificationConfig`
- `NotificationRule`
- `getChannelTypeName(type)`
- `getEventTypeName(type)`
- `WebhookHeaderRow`
- `webhookHeaderRecordToRows(headers)`
- `webhookHeaderRowsToRecord(rows)`

Webhook header 转换会忽略空白键名；相同键名以后出现的行覆盖先前值。

## navigation.ts

应用内路由历史辅助：

- `hasAppBackHistory(historyState)`
- `navigateBackOrReplace(router, fallback)`

`navigateBackOrReplace` 用于详情页和表单页的返回 / 取消操作。它优先使用 Vue Router 写入的 `history.state.back` 判断是否存在应用内上一页；没有上一页时使用 `router.replace(fallback)` 回到兜底列表页，避免直接打开深链后回退到应用外页面。

## oauthCallback.ts

OAuth 回调参数收集：

- `collectOAuthCallbackParams(search, hash)`

该函数会合并普通 query string 和 hash 中的 query 参数。

## operationFeedback.ts

基于公共写入反馈对象 `SettingsSaveResult`（`message` / `warnings`）的统一消息提示辅助：

- `ShowOperationResultOptions`
- `showOperationResult(result, fallbackMessage, options)`

存在非空 `warnings` 时合并服务端 `message`（或按 `includeFallbackWithWarnings` 控制是否回退 `fallbackMessage`，默认 `true`）与警告条目并以 `ElMessage.warning` 提示；无警告时以 `ElMessage.success(serverMessage || fallbackMessage)` 提示。可通过 `ShowOperationResultOptions.duration` 显式覆盖自动关闭毫秒数（省略时沿用 Element Plus 默认时长）。

## v115AuthorizationSession.ts

115 直接跳转 OAuth 时的当前标签页临时会话：

- `PendingV115Authorization`
- `savePendingV115Authorization(pending)`
- `loadPendingV115Authorization()`
- `clearPendingV115Authorization(authorizationId)`

只保存账号 ID 和授权会话 ID，不保存令牌。页面从第三方授权页返回后，调用方应只继续处理匹配的回调，其他情况取消并清理会话。
完整的账号授权会话和回滚边界见 [账号授权与更换](../../../docs/reference/account-authorization.md)。

## quickJump.ts

全局快速跳转的候选构建、关键词/模糊匹配排序与安全高亮切分：

- `QuickJumpCandidateKind`、`QuickJumpCandidate`、`HighlightSegment`
- `buildQuickJumpCandidates(routes)`：从路由表提取 `meta.showInMenu` 页面候选并解析父级分组与图标名。
- `buildQuickJumpSettingCandidates(items)`：将声明式设置项索引映射为统一跳转候选。
- `filterQuickJumpCandidates(candidates, rawQuery)`：按标题、设置标签、关键词、分组与隐藏路径执行大小写不敏感的精确/前缀/子串/子序列排序。
- `splitHighlightSegments(text, rawQuery)`：将标题切分为纯文本高亮片段，避免使用 `v-html`。

## quickJumpSettings.ts

全局快速跳转可检索的高频设置项声明式索引：

- `QuickJumpSettingItem`、`QUICK_JUMP_SETTINGS`

仅由懒加载的 `components/shell/QuickJumpPalette.vue` 导入，覆盖 STRM、网络代理、日志、外观主题、媒体库、刮削、并发限流、备份、账号安全与通知渠道等设置项，每条均绑定真实 `routePath`、`hash` 与 `SettingRow` 标签，不进入首屏或 `app-shared` 分包。

## settingFocus.ts

设置项深链参数 `?setting=` 的消费、滚动居中、高亮提示与控件聚焦：

- `SETTING_HIGHLIGHT_CLASS`（`qms-setting-highlight`）、`SETTING_HIGHLIGHT_DURATION_MS`（`2600`）、`SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS`（`500`）
- `focusSettingByQuery(router, route)`：通过 `MutationObserver`（`2600ms` 超时兜底）定位可见的 `[data-setting-key]` / `[data-setting-label]` 行（跳过 `v-show` 隐藏标签面板；若目标行仅被当前可见视图内的 `el-collapse-item` 折叠面板收起，则自动展开并等待其高度过渡完成（`transitionend` + `380ms` 兜底，减弱动效模式跳过等待）后再继续定位），双帧布局稳定后居中滚动（尊重 `prefers-reduced-motion`）并聚焦首个可用交互控件（无控件时临时使用 `tabindex="-1"`），经 `IntersectionObserver` 等待入视口后施加 `2600ms` 高亮（含 `260ms` 单次异步撑高校准补滚与 `animationend` + 兜底定时器清理），收尾阶段错峰通过 `router.replace` 剥离 `setting` query（保留 `hash` 与其他参数）。
- `cancelActiveSettingFocus()`、`useSettingFocusOnRoute()`：在 `App.vue` 监听路由变化触发定位，并在再次导航或卸载时清理计时器与临时属性。

## queueStatusUtils.ts

下载和上传队列状态快照的兼容和页面操作辅助：

- `QueueStatusSnapshot`
- `emptyQueueStatusSnapshot()`
- `normalizeQueueStatusSnapshot(value, fallbackRunning)`
- `canPauseQueue(snapshot)`
- `canResumeQueue(snapshot)`
- `hasActiveQueueTasks(snapshot)`
- `QueueRowWithStatus`
- `removePendingQueueRows(rows)`

`normalizeQueueStatusSnapshot` 同时兼容旧的布尔运行状态和对象快照；缺失或非数值计数归零。`removePendingQueueRows` 只移除 `status=0` 的本地行，不请求后端。

## queueTaskDetailUtils.ts

下载和上传队列的详情展示辅助：

- `QueueTaskDetailField`、`QueueTaskDetailColumns`、`QueueTaskDetailGroup`
- `DownloadQueueTaskDetailInput`、`UploadQueueTaskDetailInput`
- `buildDownloadTaskDetailGroups(task)`
- `buildUploadTaskDetailGroups(task)`
- `getQueuePathDirectory(fullPath)`、`getQueueRemotePathSummary(remoteFullPath)`、`getDownloadQueueLocationSummary(task)`、`getUploadQueueLocationSummary(task)`、`getDownloadQueueLocationTooltipSections(task)`、`getUploadQueueLocationTooltipSections(task)`
- `getDownloadStatusText(status)`、`getDownloadStatusTagType(status)`、`getUploadStatusText(status)`、`getUploadStatusTagType(status)`
- `getUploadStageSummaryLabel(task)`、`getUploadStageResultTagType(task)`、`getUploadIncrementalHint(task)`
- `getUploadTransportDetailSummary(task)`

这些函数只把接口已返回的队列字段组织为摘要或展开详情，且省略不适用或空值字段；不修改队列状态、请求、SSE payload 或本地列表。`getQueueRemotePathSummary` 仅接受远端完整路径，历史记录缺失时返回明确的未知路径文案，不会把文件 ID 回退显示为路径。下载与上传摘要函数都会排除不应作为远端身份展示的字段；本地复制上传以“复制至”明确展示本地目标。展开详情使用轻量的纵向标签布局，并按分组独立指定列数：基本信息紧凑排列，上传传输信息优先并列展示大小、阶段和结果，文件信息中的路径独占整行，执行时间包含开始、结束和可计算的耗时。上传信息优先并列展示断点续传、源文件清理和相对监控根目录。上传传输详情 Tooltip 会同时包含续传、分片、目录监控源文件清理信息和实际存在的完整失败原因。

详情将远端目录路径、远端完整路径、远端文件 ID 和 PickCode 分别展示。文件 ID、PickCode、SHA1 / MD5 和覆盖旧文件 ID 只在来源语义成立且值非空时显示；OpenList 可展示可用对象 ID 和明确的哈希，local 与 Emby 不展示远端身份，下载直链和其他隐藏执行字段绝不进入摘要或详情。

## scrapeOptionLabels.ts

刮削目录与刮削记录共用的媒体类型与整理方式展示文案映射：

- `getScrapeMediaTypeLabel(mediaType)`：`movie` → `电影`、`tvshow` → `电视剧`、`other` → `其他`，未知非空值回退原值，空值回退 `其他`。
- `getScrapeRenameTypeLabel(renameType)`：`move` → `移动`、`copy` → `复制`、`soft_symlink` → `软链接`、`hard_symlink` → `硬链接`、`same` → `不整理`，未知非空值回退原值，空值回退 `其他`。

## settingsFeedback.ts

设置页与操作结果的右上角浮动通知辅助（基于 Element Plus `ElNotification`）：

- `SettingsFeedback`、`SettingsNotificationOptions`、`SettingsSaveFeedbackOptions`
- `buildSettingsSaveFeedback(result, options)`：将 `SettingsSaveResult`（`message` / `warnings`）构造为 `SettingsFeedback`；存在非空 `warnings` 时返回 `type: 'warning'`（标题默认 `'设置已保存，尚未完全生效'`，可由 `warningTitle` 覆盖），以 `；` 拼接服务端 `message`（按 `includeFallbackWithWarnings` 决定是否回退 `fallbackMessage`，默认 `false`）与 `warnings`；无警告时返回 `type: 'success'`，描述优先取服务端非空 `message`，缺省回退 `fallbackMessage`。
- `SHORT_SUCCESS_DURATION_MS`（`3500`）、`LONG_SUCCESS_DURATION_MS`（`5500`）、`LONG_DESCRIPTION_THRESHOLD`（`28`）
- `notifySettingsFeedback(feedback, options)`：在右上角（`position: 'top-right'`、`showClose: true`）展示通知；移动端（`<=768px`）自动避让 `.qms-mobile-header`，桌面端保留默认顶部偏移 `4`。若传入 `options.scope` 且同域旧通知仍在显示，先安全关闭旧通知再打开新通知。`warning` 与 `error` 默认持久显示（`duration: 0`），`success` 与 `info` 按裁剪后描述长度自动取 `3500ms`（`< 28` 字符）或 `5500ms`（`>= 28` 字符），也支持通过 `options.duration` 显式覆盖。
- `closeSettingsNotification(scope)`：关闭并清理指定 `scope` 的受追踪通知；省略参数时关闭并清空全部受追踪通知。

## settingsFeedbackRegistry.ts

零依赖设置通知清理注册表（供 `router/index.ts` 等首屏模块在路由切换时同步关闭已挂载通知，而不将 `ElNotification` 拉入首屏主包）：

- `registerSettingsFeedbackCloser(close)`：注册通知清理回调并返回注销函数。
- `closeRegisteredSettingsNotifications()`：调用所有已注册的通知清理回调。

## sourceTypeUtils.ts

同步来源类型展示配置：

- `sourceTypeOptions`
- `sourceTypeTagMap`
- `sourceTypeMap`

当前启用的来源类型包括 `115`、`baidupan`、`openlist`、`local`。

完整存储来源类型和任务队列的展示差异见 [任务来源](../../../docs/reference/task-sources.md)。

## strmRegex.ts

STRM 正则输入的语法预检：

- `StrmRegexPrecheck`
- `precheckStrmRegex(pattern)`：返回可阻止添加的 `error`，或表示需交后端判断的 `notice`；不执行匹配，也不返回改写后的表达式。
- `strmRegexListError(patterns)`：预检整个列表，返回第一条错误及面向用户的序号；空列表合法。

原生 `RegExp` 只编译临时适配副本。语法兼容和后端最终校验边界见 [STRM 正则预检](../../../docs/engineering/request-validation.md#strm-正则预检)。

## syncRecordEvents.ts

同步记录全局 SSE 事件的本地列表 patch：

- `SyncRecordEventType`
- `SyncRecordRow`
- `SyncTaskRecordEventPayload`
- `applySyncRecordEventPatch(options)`

更新和删除当前页已有记录时直接 patch；新建记录只在第一页插入。其他页收到新建事件时以 `refreshNeeded=true` 要求调用方重新获取 HTTP 快照。SSE 的至多一次通知和快照收敛语义见 [实时事件](../../../docs/architecture/realtime-events.md)。

## syncTaskEventSequence.ts

同步任务事件的本地 sequence 水位控制：

- `shouldApplySyncTaskEvent(sequences, syncID, sequence, deleted)`
- `resetSyncTaskEventSequences(sequences)`

删除事件总会被接受并清除该任务水位；HTTP 快照重新收敛前必须清空水位，避免服务端 sequence 重置后丢弃新事件。

## syncTaskStatusUtils.ts

同步任务状态与子状态的展示映射：

- `isSyncTaskTerminal(status)`、`isSyncTaskStreamTerminal(task)`
- `getSyncLedgerStatusText(status)`
- `getSyncTaskStatusTagType(status)`
- `getSyncTaskStatusText(status)`
- `getSyncTaskSubStatusText(subStatus)`
- `getSyncScanSummary(scanResult)`、`getSyncCleanupText(status)`
- `formatSyncDuration(seconds, milliseconds)`：优先显示毫秒，缺失时保留秒级历史显示。
- `getSyncGenerationDuration(start, finish, milliseconds)`、`getSyncTotalDuration(start, finish, ledger)`：保持生成结束后固定、后台在途统计中和未知终点不推算的显示边界。

状态机器值（0 待开始 / 1 运行中 / 2 已完成 / 3 失败）与子状态的稳定展示见 [任务来源](../../../docs/reference/task-sources.md)。

## syncRefreshDecision.ts

同步任务完成后是否提交媒体服务器刷新的展示决策：

- `SyncRefreshDecisionInput`
- `SyncRefreshDecisionTagType`
- `SyncRefreshDecision`
- `getEmbyRefreshDecision(input)`

该函数根据同步结果中的新增 STRM 数、下载元数据数和任务状态派生展示状态。前端只展示是否存在媒体库刷新相关变更，不声明后端已提交刷新任务；实际刷新还需要后端满足对应媒体服务器已启用和同步目录已关联媒体库等条件。

## taskSourceUtils.ts

任务来源、同步队列任务类型和来源类型展示映射：

- `getDownloadSourceName(source)`
- `getUploadSourceName(source)`
- `getSyncTaskTypeName(taskType)`
- `getTaskSourceTypeName(type)`

稳定机器值、队列 API / SSE 暴露和迁移边界见 [任务来源枚举](../../../docs/reference/task-sources.md)。

`getSyncTaskTypeName` 保留 `directory_monitor` 的展示映射，但当前后端同步调度任务类型只有 `strm_sync` 和 `scrape_organize`；不要据此把 `directory_monitor` 当作同步调度器可入队的任务类型。

## syncDirectoryFormMapper.ts

同步目录表单（`AppSyncDirectoryForm.vue`）的无状态 `form ↔ DTO` 纯映射与派生计算辅助：

- `SyncDirectoryFormState` / `SyncDirectoryFormBackfill`
- `createDefaultSyncDirectoryFormState()`
- `syncPathToFormState(directory)`：将 `SyncPath` DTO 拷贝回填为表单状态、`selectedDirPath`、`selectedRootLocalPath` 及无损 MiB 基线（`-1` 继承全局设置，数组与 `root_path_parts` 独立拷贝避免回写源对象）。
- `normalizeSyncDirectoryFormForDirty(value)` / `buildSaveSyncPathPayload(form, options)`：统一脏检查快照与 `SaveSyncPathPayload` 构造；`remote_path` 保留原始首尾空格。
- `calculateSyncDirectoryStrmPath(options)`：按来源类型（本地 / 115 `root_local_path` / 其他云盘）与宿主系统（Windows / POSIX）计算 STRM 输出路径预览。
- `mapSyncPathFieldError(field, message)`：将后端字段错误（含 `exclude_name_regex_arr[n]`、`remote_path`、`min_video_size_bytes`）映射为表单字段名与展示文案。

## uploadQueueDisplayUtils.ts

上传队列展示辅助：

- `UploadQueueDisplayTask`
- `UploadQueuePatch`
- `UploadTaskDetailRow`
- `getUploadPhaseLabel(task)`
- `getUploadResultLabel(task)`
- `getUploadStageOrResultLabel(task)`
- `getUploadProgressPercent(task)`
- `formatByteRate(bytesPerSecond)`
- `getUploadedSizeLabel(task)`
- `getResumeStateLabel(resumeState)`
- `getSourceCleanupStatusLabel(cleanupStatus)`
- `getUploadTaskDetailRows(task)`
- `applyUploadQueuePatch(rows, patch)`：合并上传进度、分片、断点续传和目录监控源文件清理状态 patch（包括 `source_deleted_at`）。`source_cleanup_error` 可能是空字符串，用于清空前端已有的失败原因，不要用 truthy 判断跳过。

后端返回的 `upload_phase`、`upload_result` 和 `source_cleanup_status` 保持机器值，前端在这里统一映射为用户可读文案；例如上传状态 `5` 对应的 `remote_completed_pending_finalize` 显示为“等待完成处理”，状态 `6` 对应的 `remote_completed_finalizing` 显示为“正在完成处理”。不要把展示文案回写到接口字段或数据库字段。

完成态中 `uploaded_bytes=0` 可能表示后端未跟踪字节数，后端快照中的 `progress_percent=0` 也可能只是同一未知值的序列化结果；前端因此保持完整文件大小和 100% 进度的兼容回退。`skipped_after_rapid_wait` 是明确的例外：它表示秒传等待结束（超时或达到最大尝试次数）后按配置跳过真实上传，进度和已上传大小固定显示为零，不能按完成态回退为完整上传。

## timeUtils.ts

时间格式化辅助。业务与审计时间戳统一使用后端返回的 UTC Unix 毫秒（`0` 表示未设置），在前端直接 `new Date(ms)` 并按浏览器本地环境格式化；日志字符串保持原始日志格式，不强制转换。耗时统一使用毫秒（`duration_ms`、`*_duration_ms`、`elapsed_ms`）。

完整时间字段策略见 [`docs/reference/database-schema.md`](../../../docs/reference/database-schema.md#时间字段策略)，Emby 同步状态字段说明见 [`docs/architecture/emby-library-sync.md`](../../../docs/architecture/emby-library-sync.md)。

- `MaybeUnixDateTime`
- `MaybeTimeValue`
- `normalizeLegacyDateTime(value)`
- `formatUnixDateTime(timestamp)`
- `formatMaybeUnixDateTime(value)`
- `formatUnixDate(timestamp)`
- `isWithinRelativeWindow(value, nowMs, maxDays)`：判断时间戳是否在相对时间展示窗口内（默认 `7` 天）。
- `formatRelativeTime(value, nowMs, maxDays)`：窗口内（默认 `7` 天）显示“刚刚 / N 分钟前 / N 小时前 / N 天前”，超窗或未来时间回退为完整本地日期时间。
- `formatUpcomingTime(value, nowMs, maxDays)`：用于定时任务下次运行时间；窗口内（默认 `7` 天）显示“1 分钟内 / N 分钟后 / N 小时后 / N 天后”，刚到点短窗口显示“即将运行”，超窗回退为完整本地日期时间。
- `formatDateTime(timestamp)`：UTC Unix 毫秒格式化为本地日期时间的规范出口。
- `formatDuration(seconds)`：整秒时长格式化，按 `天 / 小时 / 分 / 秒` 省略零段（单独整分钟显示 `N 分钟`），`<= 0` 或非有限数返回 `0 秒`。
- `formatDurationMs(milliseconds)`：毫秒耗时显示，与后端 `helpers.FormatDuration` 对齐：`<= 0` 或非有限数返回 `0 ms`，正值不足 1 ms 返回 `<1 ms`，亚秒四舍五入输出 `ms`，秒级四舍五入最多保留两位小数并去尾零（满 60 秒进位），满一分钟后按整秒展示 `天 / 小时 / 分 / 秒`（单独整分钟显示 `N 分钟`）。

兼容规则：

- UTC Unix 毫秒数字直接按毫秒处理，展示为本地日期时间。
- RFC3339 UTC 字符串按浏览器本地时区展示。
- 旧无时区 `date` 字符串只作为兼容回退；新接口不要继续新增这种字段。
- 空值、`0` 和非法值返回 `-`，业务组件可按场景转换为“未同步”等文案。

## userCredentials.ts

用户名、密码和 Element Plus 表单规则辅助：

- `userCredentialLimits`
- `CredentialTextRule`
- `getTextLength(value)`
- `getUtf8ByteLength(value)`
- `createUsernameRule(label)`
- `createPasswordRule(label)`
- `createLoginUsernameRule(label)`
- `createLoginPasswordRule(label)`
- `validateUsername(username, label)`
- `validatePassword(password, label)`
- `createElementCredentialRule(rule)`

创建 / 修改用户名要求 3–20 个字符且只含英文和数字；密码至少 6 个字符且 UTF-8 长度不超过 72 字节，不能是纯数字或纯字母。登录表单只执行非空和用户名最大长度检查，不能用它替代创建或修改时的规则。服务端绑定和校验边界见 [请求校验约定](../../../docs/engineering/request-validation.md)。
