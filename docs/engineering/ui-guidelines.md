# 前端 UI 与交互规范

> 职责：定义 QMediaSync 前端的视觉底线、去 AI 味审美约束、常见组件选用规则、细节打磨标准、主题/响应式契约、自定义 CSS 安全护栏与公共 `.qms-*` 地标约定。
>
> 权威范围：本文档是前端 UI、交互、文案、动效、主题与公共地标的唯一权威规范；目录归属、ESLint 门禁、HTTP/SSE/KeepAlive 与业务状态不变量见 [前端开发约定](frontend-development.md)。
>
> 修改时机：调整设计令牌体系、组件选型边界、去 AI 味/文案/动效标准、内置主题、自定义 CSS 护栏或公共 `.qms-*` 地标类名时必须同步更新本文档。
>
> 相关代码：`frontend/index.html`、`frontend/src/assets/`、`frontend/src/theme/`、`frontend/src/components/common/`、`frontend/src/components/shell/`、`frontend/src/views/`。

## 设计定位与性能红线

- **克制工具气质**：沿用 Apple HIG Craft 风格，基于 Vue 3 + Element Plus 与 `--qms-*` 语义 Design Token 构建高信噪比、冷静耐看的媒体管理控制台；优先复用仓内既有共享原语与 CSS 变量，不为局部视觉效果引入额外 UI 或重型动画依赖。
- **低配机性能红线**：
  - **零热路径滤镜与重绘动画**：严禁在主画布、滚动列表、表头或弹层上使用持续 `backdrop-filter` 与大面积实时模糊；严禁声明 `transition: all`，严禁对 `box-shadow`、`border-radius`、`width`、`height`、`top`、`left`、`margin`、`padding` 或逐帧 `max-height` 执行过渡动画。
  - **合成层优先与禁止继承变量动画**：动效仅限合成层属性（`transform`、`opacity`）与小范围局部色值（`color`、`background-color`、`border-color`）；禁止在父容器上动画化或逐帧更新可继承 CSS 变量，禁止在 `requestAnimationFrame`/`pointermove`/`scroll` 循环内通过响应式状态驱动连续动画（应直接操作目标元素 `transform`）；SVG 子元素动画作用于 `<g>` 并声明 `transform-box: fill-box; transform-origin: center`；`will-change` 严格收敛到明确豁免项（侧栏 `.el-menu-vertical` 规避 Chromium 位移后 `<svg><path>` 漏绘、移动抽屉与全屏运行日志开合过渡态），禁止常驻滥用。
  - **零读写交错、大列表与离屏控制**：拖拽/Bento 重排与尺寸测量必须先批量读取 DOM 几何、再统一写入样式或走 FLIP（禁止循环交替读写触发强制重排，且不驱动 `scroll` 事件轮询动画）；大表与列表行内浮层统一使用单例虚拟触发（`useVirtualTooltip` + `VirtualCellTooltip`、`FileOperationMenu`）；超过 50 行的非虚拟化长列表优先启用 `content-visibility: auto` 与 `contain-intrinsic-size`；循环微动效（如 `.qms-live-dot`）应在不可见或切入后台页签时暂停。

## 去 AI 味审美底线

1. **按钮按对齐边排序与焦点预算**：
   - 同一卡片、弹窗、表单或工具栏只保留 **1 个**实心高对比 `Primary` 主按钮，其余辅助操作（「选择目录」「刷新」「重试加载」「测试连接」等）必须使用次要（Default/Plain）、幽灵（Text/Link）或危险（Danger）层级，禁止同一区域内多个主按钮抢焦点。
   - **主按钮紧贴对齐锚边、向内由重到轻递减**：
     - 右对齐操作组（弹窗底栏、卡片底栏右侧、操作确认气泡、页头右动作区）：**左轻右重**（取消/次要在左 → 实心主按钮贴紧右缘），禁止主按钮悬在左侧而右侧拖挂次要按钮；若含独立危险操作（如「删除」「解绑」），须通过 `justify-content: space-between` 推至最左隔离。
     - 左对齐操作组（长表单左对齐底栏、卡片左主操作区）：**左重右轻**（主按钮贴紧左缘 → 次要/取消在右）。
     - 移动端窄屏竖排堆叠：**上重下轻**（全宽主按钮置顶 → 次要文本按钮置底）。
2. **禁止单侧彩色粗竖条**：
   - 严禁在提示块、告警卡、卡片分区以及侧栏/列表的 hover 与 active 态左侧使用 `border-left` 彩色粗竖条作装饰性高亮（唯一例外是 `.qms-prose blockquote` 正文 Markdown 引用块）。
   - 提示与分组统一改用全周 `1px` 低对比细边、柔和语义底色面差（`--qms-*-soft` / `--qms-bg-grouped`）与克制的图标或标题字重；导航激活与列表选中改用圆角柔底填充与文字明度提升。
3. **界面文案两步法与去冗余反馈**：
   - **第一步去 AI 味**：删除空转套话（「此外」「值得注意的是」「赋能」「无缝衔接」）、拟人卖萌与感叹号轰炸、名词化长语（「执行删除操作」改为「删除」）、凑数三段式标题与模板化装饰 emoji。
   - **第二步按控件收束**：标题、按钮、标签、表单辅助短语、单句 Toast（`ElMessage`）与空态标题末尾**不加中文句号 `。`**（两句及以上连续正文说明保留句号）；省略号统一使用 `…`（禁止 ASCII `...`），进行中状态文案以 `…` 结尾（如「保存中…」）；按钮写清具体动作或「动词 + 对象」（如「保存设置」「保存账号」「创建文件夹」「删除 3 项」），禁止空泛的「确定」「提交」「确认」及弹窗泛标题「注意」「警告」；错误提示须同时说明客观原因与下一步操作；占位符给格式示例而非复读字段标签；当界面已有即时可见变化时，不重复弹出多余 Toast。
4. **静态容器零悬停态与选择性状态信号**：
   - 仅真正绑定点击或导航行为的按钮、链接与可交互整行允许添加 `:hover` 反馈与 `cursor: pointer`，外层静态展示卡片（如 `EntityCard`、分组容器）保持静止，不得随鼠标掠过变框或起跳。
   - 列表中的常规正常状态采用低对比中性文字或克制状态点，仅异常、阻塞、告警与待处理项使用醒目语义色；非告警类元信息（如 ID、分类标签、常规说明 Alert）不得借用 `warning` 或 `danger` 语义色。

## 基础规范与可访问性底线

### 排版、截断、数据对齐与国际化

- **明度层级、对比度与均衡折行**：文字收敛为 `--qms-text-primary`、`--qms-text-regular`、`--qms-text-secondary` 与 `--qms-text-muted` 四档语义明度，6 套主题及全部独立强调色组合下常规正文对比度须达到 `>= 4.5:1`，大字号标题、控件边框、图标与焦点环须达到 `>= 3:1`；大字号标题采用较小行高比与轻微负字距，正文保持舒适行高比；页面标题、卡片标题与弹窗标题启用 `text-wrap: balance`，长段说明与 `.qms-prose` 启用 `text-wrap: pretty` 且单行可读宽度控制在 `45–75ch`（约 `62ch`）；提示列表使用悬挂左槽对齐，大字号指标与小号单位同行混排使用 `align-items: baseline`。
- **等宽数字与本地化格式**：所有计数器、时间戳、相对时间、耗时、配额容量、百分比进度、端口号、分页总数与表格数字列强制启用 `font-variant-numeric: tabular-nums`（统一复用 `.qms-tabular`）；多值拼接、数字与日期格式化优先复用 `Intl.ListFormat` / `Intl.NumberFormat` / `Intl.DateTimeFormat`；文件路径、扩展名、Cron 表达式、代码标识符与品牌名标注 `translate="no"`，防止浏览器自动翻译破坏原文。
- **截断策略按信息区分位选用**（Flex 与 Grid 子项截断必设 `min-width: 0; min-height: 0`）：
  - 自然语言标题、摘要、任务名：**尾部截断**（`text-overflow: ellipsis`）。
  - 带扩展名、版本号或哈希尾段的文件名：**中部截断**（保留首部前缀与末尾扩展名/尾段）。
  - 共前缀很长的深层目录路径：**头部截断**（外层 `direction: rtl; text-align: left; text-overflow: ellipsis`，内层包裹 `<bdi dir="ltr">` 防止斜杠与符号按 BiDi 规则翻序），并统一配 Tooltip 展示完整原文。
- **200% 字号缩放与逻辑适配**：按钮、工具栏、设置行与列表项禁止写死窄像素高度并配合 `overflow: hidden` 截断文本，统一采用相对单位与 `min-height` 让容器在 200% 字体放大时仍完整可读；逐步向 `padding-inline` / `margin-inline` 逻辑属性收敛。

### 几何、画布、表面与层级

- **亲密性、同心圆角与防布局偏移（CLS）**：容器内边距须大于内部子项间距，跨语义分组留白为组内间距的 2–3 倍；同级列表项优先通过间距或圆角柔底区分，减少多层套框与冗余分割线；嵌套圆角遵循同心原则（`内圆角 = max(0, 外圆角 - 容器内边距)`）；海报、封面、二维码与动态提示区必须预先声明固定尺寸或 `aspect-ratio`（防止加载/切换时触发误点与 CLS），媒体海报与二维码加 `1px` 中性低透明度内描边防融底。
- **画布、滚动条与滚动链**：`html` 与 `body` 同步声明画布底色（`--qms-bg-canvas`）与对应 `color-scheme`（同步 `<meta name="theme-color">`，原生 `<select>` 显式声明背景/前景色以兼容 Windows 暗色），防止暗色模式橡皮筋回弹或短页底部露出白底；主滚动容器声明 `scrollbar-gutter: stable` 防止短/长页切换左右横跳；弹窗、抽屉、选择树与内部列表统一声明 `overscroll-behavior: contain` 切断滚动链穿透。
- **层级标尺与层叠隔离**：全站所有悬浮、粘性、抽屉、弹层与逃生条严格引用 `tokens.css` 的 `--qms-z-*` 标尺，禁止散落硬编码魔法 `z-index`；带局部角标或定位徽标的卡片使用 `isolation: isolate` 隔离局部层叠；带 `transform` 或独立层叠上下文的卡片在内部弹出菜单时需抬升宿主层级，避免被相邻卡片遮挡。
- **底色、细边框与阴影分工（含暗色抬阶）**：大块区域靠带微色调的中性灰画布/侧栏/表面底色区分，并排卡片与表单控件靠 `1px` 细边（`--qms-hairline` / `--qms-border-subtle`），阴影仅留给浮于内容之上的下拉菜单、Popover、Tooltip 与弹窗；浮层优先将 `1px` 细环合入 `box-shadow`（减少硬边叠加生硬接缝）。深色主题（`dark`、`obsidian-emerald`、`cinema-amber`）中浮层底色须较平铺卡片再高一档明度（`--qms-bg-elevated` / `--el-bg-color-overlay`）并配 `1px` 高透亮边与顶边微亮线，确保暗色下边界清晰不粘连。
- **卡片容器自适应与树引导线**：可复用的卡片网格视情况优先采用 CSS `subgrid` 或容器查询（`container-type: inline-size` + `@container`）实现同行对齐与局部宽度适配；目录树每层缩进与引导线位置由图标宽度与图文间距变量统一推导。

### 无障碍、键盘、焦点与触控底线

- **唯一标题、语义层级与跳转入口**：每个页面同一时刻只能存在 **1 个**可见 `<h1>`（由 `PageHeader` 输出；`AppMobileHeader` 等壳标题不得与之在移动端同时构成双可见 `<h1>`）；全页标题层级严格遵守 `<h1>` → `<h2>` → `<h3>`，禁止跳级；提供键盘「跳至主内容」入口，可跳转锚点与设置行设置 `scroll-margin-top` 避免被吸顶头遮挡；纯图标按钮必须提供 `aria-label`，纯装饰图标与装饰圆点/项目符号必须标注 `aria-hidden="true"`；动作使用原生 `<button>`、导航使用 `<a href>` / `<RouterLink>`（支持中键/组合键新开），禁止无键盘与角色语义的 `<div>` / `<span>` 替身。
- **键盘焦点、单项停靠与删除后焦点恢复**：全局使用 `:focus-visible`（禁止无替代样式地 `outline: none`，且**不得**在 `@media (pointer: coarse)` 下抹除 `:focus-visible`，以兼容平板外接键盘）；贴边或 `overflow: hidden/auto` 容器内的列表/菜单/抽屉项改用负 `outline-offset` 或预留微内边距防焦点环被裁切；弹窗与自定义弹层打开时须限制 Tab 焦点、支持 `Esc` 逐层关闭并在非跳转关闭时将焦点归还原触发器（短决策/确认弹窗聚焦安全选项或首控件，长内容/日志弹窗聚焦标题防止滚到底部）；Segmented/Tab/工具栏/菜单组采用 Roving Tabindex（组内仅 1 个 `tabindex="0"`，方向键/Home/End 切换）；删除聚焦条目后须按「下一项 → 上一项 → 空态操作/标题」恢复焦点，严禁掉回 `<body>`。
- **触控热区、悬停隔离与无缝热区条**：所有交互控件声明 `touch-action: manipulation`；图标小按钮、关闭按钮与行内工具按钮可通过透明 `::after` 伪元素扩展不可见点击热区（桌面 `>=32px`，触屏 `@media (pointer: coarse)` 与移动端视口 `>=44px`），且相邻扩张热区不得重叠；侧栏、菜单、分段器与筛选芯片条等连续交互带优先保持零死区拼接（间隙放进内边距）并确保 `:hover`/`:active` 不因修改 `font-weight` 或边距推挤邻项；所有 `:hover` 视觉变化在触屏环境下以 `@media (hover: hover)` 隔离；悬停子菜单使用指针安全多边形缓冲（~80–100ms）；不在 Tooltip 内藏关键/唯一信息，也不为 `disabled` 按钮挂 Tooltip；拖拽/滑动手势必须同时提供单击与键盘替代入口（拖拽过程捕获指针并监听 `pointercancel`/`lostpointercapture`/`blur` 彻底清理）；状态表达不得仅靠颜色，必须结合图标、形状或文本。

### 表单、输入、状态与设置行对齐

- **表单提交、输入法与按键守卫**：`<el-form>` 必须真实绑定 `@submit.prevent="<handler>"`，表单内主提交按钮声明 `native-type="submit"`，其余非提交按钮显式声明 `type="button"`；多行文本框支持 `Cmd/Ctrl + Enter` 提交；所有自定义 `@keydown.enter` / `@keyup.enter` 提交或筛选逻辑必须检查输入法组合态（`event.isComposing || event.keyCode === 229`），防止拼音选词回车误提交。
- **校验节奏、防错与宽松输入**：首次输入不提前报错，保持失焦（`blur`）触发校验并在用户修改满足规则后即时消错；提交按钮在请求发起前保持可点（不预先禁用阻断报错），出错时通过 `aria-invalid` 与 `aria-describedby` 关联提示（预留错误行高防提交按钮跳动）并将焦点移至首个错误项；优先宽容归一化常见可修正格式（如前后空白、缺失协议前缀、带空格验证码），绝不阻止粘贴；只读可复制字段（如回调地址、密钥串、路径）使用 `readonly` 而非 `disabled`；校验/请求失败保留全部用户输入并就地提供重试。
- **技术与密钥字段属性**：URL、路径、正则、Cron、请求头、模型名、API Key、令牌、用户名与代码片段输入框必须关闭拼写与自动纠偏（`:spellcheck="false" autocomplete="off" autocapitalize="off" autocorrect="off"`）；非登录页密钥/令牌字段（API Key、Bot Token、Webhook 密钥）不得明文回显或触发浏览器密码填充（使用 `type="password" show-password` 配 `autocomplete="new-password"` 或 `"off"`，只读密钥采用单行掩码条 + 显隐切换 + 一键复制，一次性密钥弹窗关闭时清空内存且禁止绕过确认）；年份、TMDB ID、端口、季/集与验证码等编号类或字符串型数字必须使用 `type="text"` 配合 `inputmode="numeric"`，禁止使用 `type="number"`；`autofocus` 仅限桌面细指针环境（`pointer: fine`）。
- **弹窗护栏、URL 状态与离页保护**：含未保存状态的写入弹窗设置 `:close-on-click-modal="false"`、提交期关闭保护（`useDialogSubmitGuard`）与宽度 Token `--qms-dialog-width-{xs,sm,md,lg,xl}`；独立表单页与脏态设置页（复用 `useSettingsDirty`）须同时拦截路由离开（`onBeforeRouteLeave`）与浏览器关闭/刷新（`beforeunload`）；筛选、排序、标签与分页参数同步到 URL（切页回滚顶部，总条数不超 1 页时隐藏分页，不因某标签数为 0 而隐藏标签）；重拉刷新或请求失败时保留已有列表与结果，严禁先清空为 `[]` 引起页面塌陷。
- **桌面端设置组对齐与语义输入宽度（`src/assets/tokens.css`）**：在 `>=769px` 桌面态下，所有 `SettingRow`（`.qms-setting-row--grid` / `.el-form-item.qms-setting-row`，含输入框、开关、单选、分段与只读信息行，仅排除 `.custom-css-editor` / `.theme-grid` / `.asset-list` / `.asset-editor` 全宽区）统一采用左标签列（桌面 `168px`、平板 `148px`）+ 右控件列两栏对齐；`<=768px` 移动端保持非开关行堆叠与单开关行内右对齐布局不变。设置项输入控件按语义统一使用 `.setting-short-input`（`220px`，Cron 与 2FA 验证码）、`.setting-text-input`（`360px` / 平板 `280px`，账号、密码、密钥、模型与下拉框）、`.setting-url-input`（`480px` / 平板 `360px`，服务地址、代理、镜像与 Webhook URL）、`.setting-wide-input`（`600px`，扩展名标签、正则与多行文本框）及 `.setting-number-input`（`150px`），并在 `<=768px` 统一收敛为 `100%`。

## 常见组件选用规则

新增或重构界面控件时，按以下职责边界选型，避免混用交互心智：

| 控件场景 | 优先选用 | 适用边界、语义与禁止事项 |
| --- | --- | --- |
| 短说明 vs 交互浮层 | `el-tooltip` / `VirtualCellTooltip` vs `el-popover` | Tooltip（`role="tooltip"` + `aria-describedby`，需支持 hover 与 `focus` 且移入可保持，符合 WCAG 1.4.13）仅放只读短说明；含按钮、链接、复制操作或输入控件必须用点击触发的 Popover（`aria-haspopup="dialog"` + `aria-expanded` + `aria-controls`），支持 `Esc` 关闭并归还焦点 |
| 弹窗 / 抽屉 / 分栏 / 整页 | `el-dialog` / `el-drawer` / Master–Detail / 独立页 | 破坏性确认、关键短决策与 2–4 字段短表单用居中 `el-dialog`（危险确认默认焦点放「取消」，禁止默认聚焦危险按钮）；需连续快速排查多条记录用左右分栏；宽表偶发只读详情检查器与长属性面板优先贴边 `el-drawer`（保留列表上下文，`<=600px` 表单弹层可走底抽屉）；多节复杂表单或需独立 URL 分享直开整页；渐进披露最多 2 层，禁止弹窗叠弹窗/多层 Drawer |
| 轻量确认 vs 高危确认 | `InlineConfirmPopover` vs `ElMessageBox.confirm` | 高频、行内或卡片级操作确认统一用 `InlineConfirmPopover`（全局禁用 `el-popconfirm`）；删盘、清库、批量破坏性操作用 `ElMessageBox.confirm`（不可逆销毁须二次确认或输入目标名称）；安全可逆动作可直接执行配带「撤销」的非自动销毁 Toast |
| 分段切换 vs 标签页 | `el-segmented`（`SettingsTabShell`） vs 底线 Tabs / `StatusFilterBar` | 2–5 个短标签互斥选项用单行 `el-segmented`（`radiogroup`/`radio` + Roving Tabindex）；超过 5 项或标签较长时改用底线 Tabs（`tablist`/`tab`/`tabpanel` + `aria-selected`）或主选项 +「更多」下拉（`StatusFilterBar`） |
| 即时开关 vs 表单勾选 | `el-switch` vs `el-checkbox` | 拨动后立即持久化生效的系统偏好用 `el-switch`（提交中标 `aria-busy`，失败回滚并以 `aria-live="polite"` 播报）；随底部「保存」按钮统一落库的布尔项与多选列表应遵循提交边界（已有带 `SettingsDirtyBar` 的设置页须清晰提示未保存脏态，新增表单严格区分即时与提交，不混用多处局部保存与全局保存）；不可用选项保持可见并标 `disabled` |
| 单页表单 vs 多步向导 | 分组单页表单 vs Stepper 向导 | 3–8 个相互独立的配置项用单页分组表单；存在明显条件分支或长流程时用多步向导，标清当前/总步数、允许回跳修改且不丢草稿并保持容器高度稳定 |
| 即时回执 vs 通知 vs 行内提示 | `ElMessage` vs `ElNotification` vs `SettingsFeedbackAlert` | 用户主动触发的轻量回执用 `ElMessage`（同屏最多 3 条，同类就地去重，悬停/聚焦/后台时暂停倒计时；含撤销/重试或严重错误时不自动消失）；设置作用域结果与异步推送用 `ElNotification`；加载失败重试、实时表单校验与阻塞提醒放行内 `SettingsFeedbackAlert` 或字段旁；禁止在页面刚打开时弹出阻塞性状态弹窗 |
| 等待态与韧性规则 | 原地 Spinner / 等高 Skeleton / Progress | `0.3–3s` 局部操作在按钮原地切换 Spinner 并锁定按钮宽度（`<300ms` 延迟展示防闪，显示后保持 `>=500ms`）；已知结构首次加载用等高 Skeleton；筛选/翻页刷新保留旧列表并叠加 `.qms-refresh-bar` + `.qms-refresh-dimmed`；`>3s` 可量化任务用确定型进度条配 `tabular-nums`（未知耗时显示已耗时 + 取消，禁止假造 90% 进度）；绝不渲染 `undefined`/`null`/`NaN`/`Invalid Date`，失败计数器绝不伪造为 `0` |
| 空状态三档 | 引导空态 / 区块紧凑空态 / 内联占位 | 整页主画布空态提供布局预期、标题与 1 个清晰主 CTA；常规区块与仪表盘卡片统一采用透底 `<el-empty>`，按需提供次要 CTA。紧凑区块用 `.qms-compact-empty` 收紧组件间距，由 `image-size` 设置插画尺寸，图表区保留 `min-height` 以减小布局偏移；表单内嵌说明、深色终端日志视口与单行横幅保留轻量纯文本占位；加载中不提前显示空态，加载失败应明确提示，并区分首次空白、已清空与筛选无结果（附当前筛选关键词与重置按钮）；空表保持表头框架完整 |
| Badge / Chip / Pill / Tag | 只读状态 / 筛选 / 胶囊入口 / 可删属性 | Badge 只读展示计数或状态（`cursor: default`、无 hover，1 位数正圆、2 位数起延展为胶囊）；Chip 用于可切换筛选（`aria-pressed`）；Pill 为高强调胶囊动作；Tag 承载分类属性并内置独立删除按钮与 `aria-label`（单行超宽可收敛为 `+N`） |
| 定位、转场与列表模式 | `sticky` vs `fixed`；`Context` / `Drill` / `Continuity`；分页与宽表 | 随所属区块吸顶用 `sticky`（祖先不用 `overflow: hidden`，改 `overflow: clip`）；全局常驻用 `fixed`；转场区分同级原位换视图（`Context`）、列表进详情（`Drill`）与卡片展开（`Continuity`）；后台记录/队列/日志一律分页（支持 URL 同步）；窄屏宽表按需冻结首列（滚动后才显接缝影）、转卡片摘要或行展开 |

## 细节打磨规则

- **频率预算与可打断非对称过渡**：高频（`>100次/日`）与键盘唤起动作（如 `QuickJumpPalette`、右键菜单）打开时应做到瞬时响应（`0ms` 或极短微过渡），标准交互反馈控制在 `<=300ms`；浮层遵循「进场从容（`180–240ms --qms-ease-out`）、退场干脆（`100–150ms` 同样使用强 `--qms-ease-out` 配更小位移，禁止慢起步 `ease-in`）」；锚定浮层（下拉/Popover/Tooltip）设置贴近触发边的 `transform-origin`、位移 `6–12px`、缩放起点 `0.95–0.98`（绝不 `scale(0)`）；共享过渡优先使用 CSS `transition` 保证随时可打断，退场开始即刻设 `pointer-events: none` 防遮挡点击，状态变更在点击当下同步生效（绝不依赖 `transitionend` 且禁止以锁变量阻断连点）；弹窗关闭时立即使在途读取结果失效，退场期间保留原有内容或加载占位的布局；入场 `@keyframes` 只声明 `from` 与 `both` 使终态不依赖动画；默认初始挂载状态不播放入场动画；路由切换 `<Transition name="qms-page">` 仅做纯 `opacity` 淡入，严禁对路由根节点施加 `transform`；新增复杂动效需在开发者工具放慢至 10–25% 逐帧排查。
- **全屏运行日志**：使用 `el-dialog` 与 `100dvh`，全屏窗体直角、无描边和阴影，内部保留日志卡片分组。窄屏保持紧凑的筛选和工具栏，图标按钮通过透明命中区扩大点击范围。采用透明遮罩配合窗体短距轻浮入（`200ms` 淡入 + 底部 `12px` 强减速上浮、退场 `130ms` 淡出 + 向下 `8px` 轻落，容器裁剪防位移期闪出滚动条）及系统减弱动效规则。关闭时立即停止日志订阅和在途读取，保留当前正文或加载占位至退场结束，重开启动独立会话。全屏日志视口隔离滚动链，任务详情内嵌日志在滚动边界交还给页面。
- **减弱动画、降透明与高对比度适配**：在 `@media (prefers-reduced-motion: reduce)` 下移除位移、缩放、弹跳与重排过渡，保留短时原地淡入及 `.el-icon.is-loading` / `.qms-spin` / `.el-loading-spinner .path` 的慢速旋转，持续传达后台进行中反馈（同时兼容纯 JS 动效如统计折线入场检测）；按需适配 `prefers-reduced-transparency` 与 `prefers-contrast: more`。
- **深浅主题同步切换**：`setTheme()` 在支持且未开启减弱动画时使用 `document.startViewTransition` 整屏统一过渡（支持点击原点圆形扩散），抓屏前同步挂载 `qms-theme-switching` 禁过渡并于 `finished` 结束释放，同时对 `::view-transition*` 声明 `pointer-events: none !important`；`setAccent()` 仅变更局部品牌强调色，直接瞬切并自动中止在途主题过渡，避免连续点选强调色被整屏快照吞点；不支持 View Transitions 的浏览器在同步修改 `data-theme` 与 `.dark` 时临时禁用全页组件 `transition` 并在单帧后移除，防止各元素过渡时长不一产生半明半暗错位帧。
- **零抖动微交互与意图延时**：
  - 按钮按压仅对可用状态生效（`:not(:disabled):active`），提供克制 `scale(0.96–0.97)` 反馈（极小圆形工具按钮不超过 `0.92`），开关旋钮位移与按压缩放均走合成层 `transform`；按钮光学内边距区分纯文字与含图标侧（SVG 侧收窄少许补偿内留白，播放/箭头图标作 `1.5–2px` 光学偏移）。
  - 「保存 / 保存中… / 已保存」「复制 / 已复制」等动态文案按钮采用 `inline-grid` 叠放各状态文本并隐藏非激活占位（如 `CopyTextButton`）或固定等宽 `min-width`，切换图标可使用同框固定尺寸交叉缩放淡变。
  - 步进器加减键（达上下限时禁用并支持长按/方向键微调）、分段控件、标签项、导航按钮与可连点行禁止 `user-select` 防连点误选，同时保持正文、路径、编号与日志可自由选中复制。
  - 虚拟表格 Tooltip（`useVirtualTooltip`）采用意图感知悬停延时：首次冷启动约 `250–300ms` 防掠过闪烁，同表相邻单元格热切换 `0ms` 跟随，离开留约 `200ms` 宽限期，并支持键盘聚焦触发。
- **高频业务体验打磨**：
  - 深层目录面包屑（`AppFileManager`、`DirectorySelector`）超过 4 级时保留根目录与末三级、折叠中间路径为可展开菜单，窄屏直接退化为「返回上级」；末级当前目录标 `aria-current="page"` 且不为可点按钮。
  - 文件操作与右键菜单（`FileOperationMenu`）支持视口边界自动翻转与动态切原点，常规操作与底部高危「删除」分组隔离，不可用操作归类并说明原因，快捷键右对齐；可滑动容器支持滚动感知边缘渐隐（到达端点即消除）。
  - 长表单（刮削目录、同步目录、目录监控、高级并发策略）将低频高级选项收进渐进披露折叠区，主操作外露（1–2 个高频行内操作直接可见）。
  - 首页 Bento 卡片拖拽态提供明确双层抬升影与非拖拽邻卡轻度退让，并在指针贴近视口上下缘时提供渐进自动滚屏；实时日志（`AppLogViewer`）利用纯 CSS `overflow-anchor` 在底部自动跟读并支持上滑翻阅自动解锁。
  - 7 天内近期时间与下次运行时间统一通过共享分钟时钟（`useRelativeTimeNow`）渲染相对时间，并用统一样式 Tooltip（`strategy: 'fixed'` + `.qms-contained-tooltip`）展示完整绝对时间，禁止用延迟较高的原生 `title` 替代。

## 主题与自定义 CSS 安全护栏

- **Design Token 与内置主题**：`src/assets/tokens.css` 集中定义 `--qms-*` Token 与 Element Plus 变量桥接，包含明暗/反色对比度 Token（`--qms-on-*`、`--qms-brand-solid*`、`--qms-*-disabled-text`、`--qms-bg-elevated`、`--qms-scrim`、`--qms-qr-fg/bg`）、字号与圆角 Token（含 `--qms-font-size-nav`、`--qms-radius-xs/sm/popover`）、主题人格结构与静态材质 Token（`--qms-card-shape`、`--qms-tile-shape`、`--qms-tile-icon-shape`、`--qms-border-width`、`--qms-card-border-color`、`--qms-font-display`、`--qms-font-metric`、`--qms-canvas-art`、`--qms-tile-bg/rim`、`--qms-nav-active-*`）、5 档弹窗宽度（`--qms-dialog-width-{xs,sm,md,lg,xl}`）、动效时长与缓动（`--qms-duration-{instant,fast,base,slow}`、`--qms-ease-{out,in,in-out}`）、全局层级标尺（`--qms-z-{sticky,local-loading,header,header-popover,drawer-scrim,drawer,sidebar-popover,quick-jump,safe-banner}`）及布局限宽 `--qms-page-max-width`。`src/assets/themes/` 与 `src/theme/registry.ts` 提供 6 套具差异化几何/字族/材质特征的内置主题（3 浅：`light` 晴空浅色、`starlight` 星光暖瓷、`studio-paper` 素笺石墨；3 深：`dark` 午夜深邃、`obsidian-emerald` 墨玉森绿、`cinema-amber` 暗房琥珀）、6 档独立强调色（`theme` 跟随主题、`blue`、`emerald`、`amber`、`rose`、`graphite`，经 `data-accent` 与 `:where()` 等权覆写品牌色与品牌图标，不压制用户自定义 CSS）及 `system` 跟随系统外观与日夜偏好配对记忆（`lightTheme` / `darkTheme`）；外观设置页提供桌面 3 列明暗上下配对（平板与移动端 2 列左右配对，移动端收敛为居中纯景图与精简双层文案）纯 CSS + 轻量 SVG（`ThemeSceneArtwork.vue`）主题画廊，登录页桌面端提供内置主题双栏居中图案展板、移动端收敛为清爽单卡 + 底部紧凑主题点（仍保持认证页对自定义 CSS 的物理隔离）；侧栏顶部品牌区使用纯图标调色板触发钮，`ThemeQuickPanel.vue` 通过 `Teleport` 脱离侧栏容器（桌面 `transform-origin: top left` 向右浮层展开、移动端底部弹层）提供快捷切换，并与 `QuickJumpPalette` 及运行日志弹窗保持互斥。`frontend/index.html` 声明 `viewport-fit=cover`，并通过内联同步脚本在首绘前读取 `localStorage['qms:appearance:v1']` 与 `?safe_theme=1` 写入 `<html data-theme>` / `data-accent` / `.dark` 与 `colorScheme`（同步 `<meta name="theme-color">`），防止首屏 FOUC。
- **响应式断点与移动端适配**：全站媒体查询固定使用 `360px` / `480px` / `768px` / `1024px` 阶梯（保留 `min-width: 769px` 桌面态）；JS 侧统一消费 `src/constants/layout.ts` 导出的 `BREAKPOINTS` 与 `MOBILE_BREAKPOINT_PX`（仍经 `useDeviceType` 订阅）；满屏与可滚动首屏容器成对声明 `100vh` 与 `100svh`（避免地址栏收起引发整屏重排跳动），仅固定全屏/贴边浮层与弹窗使用 `100dvh`；移动端顶栏、主内容区、侧栏抽屉与吸底操作条统一适配 `env(safe-area-inset-*)` 与 `overscroll-behavior: contain`，移动端常规输入框维持 `>= 16px` 字体防止 iOS Safari 聚焦自动放大。
- **自定义 CSS 6 道安全护栏（`src/theme/appearance.ts`）**：
  1. 仅通过 `styleEl.textContent` 纯文本注入 `<style id="qms-user-custom-css">`，免疫 HTML/脚本逃逸；
  2. UTF-8 体积硬上限 `128 KB`（`MAX_CUSTOM_CSS_BYTES = 131072`），并与轻配置分离为独立存储键 `qms:appearance:custom-css:v1`（主题与启用标记仍保留在 `qms:appearance:v1`）；
  3. 禁止 `@import`，防止阻塞与外联加载；
  4. 检测到外部 `url(...)`、超大内联 `data:` URI、`backdrop-filter` 或通配符 `* { transition... }` 时提示内网与低配机性能告警；
  5. `login`、`setup`、`init` 路由强制物理隔离并移除注入节点；
  6. 支持 URL 参数 `?safe_theme=1`（或 `safe_theme=true`）激活安全模式（`data-safe-theme="1"` + `SafeThemeBanner.vue` 顶部高对比逃生条），退出或清空时经 `useSafeThemeActions()` 同步清理地址栏与路由 query 而不重建未缓存草稿；异步路由加载完成后自动调用 `ensureCustomCssOrder()` 保持自定义样式处于层叠末尾。
- **单层布局留白与外部链接边界**：页面四周留白仅由单一 `.main-content` 提供（页面根容器不叠加边距）；`PageHeader` 为全站唯一页面级 `<h1>` 来源；外部链接统一使用 `'noopener,noreferrer'`（需检测拦截的同源下载弹窗使用 `window.open(url, '_blank')` 后置空 `popup.opener = null`）。

## 公共样式地标约定

以下公开语义 `.qms-*` 类名与属性钩子用于主题样式及用户自定义 CSS 定位，重构或升级组件时**不得擅自改名**：

| 分类 | 稳定地标类名 / 属性 | 归属组件 / 位置 |
| --- | --- | --- |
| 应用壳与导航 | `.qms-shell`、`.qms-sidebar`、`.qms-sidebar-brand`、`.qms-sidebar-user`、`.qms-mobile-header` | `App.vue`、`AppSidebar.vue`、`AppMobileHeader.vue` |
| 主内容与页面定位 | `.qms-main-shell`、`.qms-main`、`data-qms-page="<route.name>"`、`.qms-main-inner`、`.qms-login-showcase`、`.qms-login-stage` | `App.vue`、`AppLogin.vue` |
| 页头与统计提示 | `.qms-page-header`、`.qms-page-stats`、`.qms-usage-tips` | `PageHeader.vue`、`PageStats.vue`、`AppHome.vue` |
| 卡片与设置组 | `.qms-card`、`.qms-card-sm`、`.qms-dashboard-card`、`.qms-card-status-bar`、`.qms-card-tool`、`.qms-card-grid`、`.qms-entity-card__*`、`.qms-status-pill`、`.qms-setting-group`、`.qms-setting-row`、`.qms-settings-tab-shell`、`.settings-tab-panel` | `assets/components.css`、`DashboardCard.vue`、`EntityCard.vue`、`SettingSection.vue`、`SettingRow.vue`、`SettingsTabShell.vue` |
| 表单、描述与列表态 | `.qms-descriptions`、`.qms-form-card`、`.qms-form-section-title`、`.qms-form-footer`、`.qms-dir-selector`、`.qms-settings-save-status`、`.qms-settings-section-body`、`.qms-list-state`、`.setting-short-input`、`.setting-text-input`、`.setting-url-input`、`.setting-wide-input`、`.setting-number-input` | `assets/tokens.css`、`assets/components.css`、`ListStateBlock.vue` |
| 表格与工具组件 | `.qms-table`、`.qms-action-bar`、`.qms-log-viewer`、`.qms-code-example-list`、`.qms-segmented--natural`、`.qms-refresh-bar`、`.qms-refresh-dimmed` | `ResponsiveRecordTable.vue`、`ResponsiveActionBar.vue`、`AppLogViewer.vue`、`StatusFilterBar.vue`、`assets/components.css` |
| 动效、按钮与浮层提示 | `.qms-spin`、`.qms-value-in`、`.qms-live-dot`、`.qms-setting-highlight`、`.qms-btn-tinted-danger`、`.qms-btn-stack-reset`、`.qms-contained-tooltip`、`.qms-settings-notification--*` | `assets/tokens.css`、`assets/components.css`、`utils/settingsFeedback.ts`、`utils/settingFocus.ts` |

## 验收检查清单

每次前端 UI 改动或走查须逐项核对以下条目：

1. **焦点与按钮排序**：同一操作区仅 1 个实心 `Primary` 按钮；右对齐底栏左轻右重，左对齐底栏左重右轻，独立危险动作推左隔离。
2. **零装饰噪音**：常规提示块、卡片分区与菜单激活态无 `border-left` 彩色粗竖条；静态卡片无 hover 变色或光标暗示；状态徽标仅标注异常/待处理项，中性元信息不借用警示色。
3. **文案规范**：无模型腔套话与装饰 emoji；按钮均为具体动词或动宾短语；标题、按钮、标签、单句 Toast 与空态标题末尾无中文句号 `。`；统一使用 `…` 且不重复同屏已见 Toast。
4. **排版、截断与国际化**：标题 `text-wrap: balance`、数字 `tabular-nums`、Flex/Grid 截断有 `min-width: 0; min-height: 0`；文件名与深层路径保留关键尾段并配 Tooltip 原文；技术标识符标 `translate="no"`。
5. **画布、几何与层级**：`html` 底色与 `color-scheme` 匹配主题、`scrollbar-gutter: stable`、`overscroll-behavior: contain`、同心圆角自洽、全站无散落魔法 `z-index`、暗色浮层明度高于底层卡片且带柔光细环。
6. **无障碍与键盘**：单页仅 1 个可见 `<h1>` 且标题不跳级；图标按钮有 `aria-label`、装饰图标有 `aria-hidden="true"`；键盘 `Tab`/方向键可达且 `:focus-visible` 不被裁切（含触屏平板）；弹窗/弹层锁焦点、`Esc` 关闭并归还焦点；删项后焦点合理顺延。
7. **表单与输入法**：`<el-form @submit.prevent="handler">` 与 `native-type="submit"` 完整接线、失焦校验且改对即时消错；回车提交守卫 `isComposing || keyCode === 229`；编号类输入用 `type="text" + inputmode="numeric"`；技术字段禁拼写自动纠正、密钥字段禁明文且设 `autocomplete="off"`/`"new-password"`；失败保留输入，脏态表单守卫路由离开与关闭。
8. **触控热区**：`touch-action: manipulation`；图标按钮热区在桌面 `>=32px`、触屏 `>=44px`（不重叠）；非触发 hover 限 `@media (hover: hover)`；可连点控件禁选文字，正文/路径/日志可选复制；拖拽手势必配点击与键盘替代。
9. **组件选型**：Tooltip 仅只读（非禁用触发且支持聚焦）、交互入 Popover；高频确认用 `InlineConfirmPopover`、高危用 `ElMessageBox`；2–5 项用 Segmented、超量换 Tabs/更多；Switch 与 Checkbox 生效时机不混淆；只读检查器优先贴边抽屉。
10. **加载、状态与空态**：不渲染 `undefined`/`null`/`NaN` 与失败伪造 `0`；刷新失败不清空旧列表；结构已知首载用骨架（`<300ms` 防闪）；空态区分未加载/初态/筛选无结果并提供 CTA；可量化进度禁用假 90% 动画。
11. **动效与低配机**：无热路径 `backdrop-filter`、无 `transition: all` / `box-shadow` / `border-radius` / 布局属性过渡及继承变量动画；可打断、非对称强 `ease-out` 退场（`100–150ms`），点击即切态且关弹层立置 `pointer-events: none`；`prefers-reduced-motion: reduce` 禁用大幅动效并保留加载旋转。
12. **主题与自定义 CSS**：6 套内置主题及全部独立强调色组合对比度达 WCAG AA（正文 `>=4.5:1`，边框/图标 `>=3:1`），切换无错位闪屏；自定义 CSS 6 道安全护栏与 `?safe_theme=1` 正常工作；公共 `.qms-*` 地标类名与属性保持向后兼容。
13. **响应式**：在 `360px`、`480px`、`768px`、`1024px` 与 `1440px` 视口及 200% 字体缩放下无横向溢出、无双滚动条冲突，首屏用 `100svh`、弹窗贴合 `100dvh` 与安全区。

## 不变量

- 自定义 CSS 的 **6 道安全护栏**（`textContent` 注入、`128 KB` 上限与双键拆分、禁 `@import`、性能警告、认证页物理隔离、`?safe_theme=1` 逃生与层叠置底）不可削弱。
- 公共 `.qms-*` 地标类名与 `data-qms-page` 属性契约不可在无迁移方案时擅自改名。
- 每个页面同一时刻仅允许 1 个可见 `<h1>` 且标题层级不可跳级；路由切换 `<Transition name="qms-page">` 严禁对根节点施加 `transform`。
- 全局禁用 `el-popconfirm`；大表行内浮层仅使用单例虚拟触发，严禁热路径 `backdrop-filter`、`transition: all` 与继承 CSS 变量逐帧动画。
- `prefers-reduced-motion: reduce` 下必须保留加载旋转反馈（`.el-icon.is-loading` / `.qms-spin` / `.el-loading-spinner .path`）。

## 验证方式

- 修改样式、主题、组件或交互行为后，按 [验证说明](verification.md) 运行前端检查：`pnpm lint`、`pnpm format:check`、对应范围的 Vitest 用例与 `pnpm run type-check`（涉及入口、分包或路由时追加 `pnpm run build && pnpm run check:build`）。
- 手工视觉与交互核查：纯键盘 `Tab` / `Shift+Tab` / 方向键 / `Esc` 焦点流、删除后焦点恢复与中文输入法组合态回车；6 套内置主题（`light` / `dark` / `starlight` / `obsidian-emerald` / `studio-paper` / `cinema-amber`）、独立强调色、侧栏外观速选气泡 + `?safe_theme=1`；系统开启 `prefers-reduced-motion: reduce` 与 Slow 4G/无缓存 CLS 验证；`360px` / `768px` / `1440px` 视口、200% 缩放与触屏态下热区及滚动检查。
