// @vitest-environment happy-dom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import { describe, expect, it } from 'vitest'

const readSource = (path: string) => readFileSync(resolve(process.cwd(), path), 'utf8')

describe('控制台概览页验收回归', () => {
  it('同步概览页复用权威状态映射，不硬编码部分完成/已取消状态', () => {
    const source = readSource('src/views/console/ConsoleSync.vue')

    expect(source).toContain('getSyncTaskStatusText')
    expect(source).toContain('getSyncTaskStatusTagType')
    expect(source).not.toMatch(/status === 3 \|\| status === 4/)
  })

  it('同步与刮削概览页具备可见错误态和实时刷新订阅', () => {
    const syncSource = readSource('src/views/console/ConsoleSync.vue')
    const scrapeSource = readSource('src/views/console/ConsoleScrape.vue')

    for (const source of [syncSource, scrapeSource]) {
      expect(source).toContain('loadError')
      expect(source).toContain('role="alert"')
      expect(source).toContain('useRealtimeEvent')
      expect(source).toContain('pendingLoad')
    }
    expect(syncSource).toContain('sync_task_updated')
    expect(syncSource).toContain('download_queue_changed')
    expect(scrapeSource).toContain('scraper_item_complete')
  })

  it('实时日志重连信号解析具备异常保护', () => {
    const source = readSource('src/components/log/AppLogViewer.vue')
    const block = source.slice(
      source.indexOf("addEventListener('resync_required'"),
      source.indexOf("addEventListener('resync_required'") + 500,
    )

    expect(block).toContain('JSON.parse')
    expect(block).toContain('try {')
    expect(block).toContain('catch')
  })

  it('刮削概览页详情改为带 name query 的定位入口，记录页据此预填筛选', () => {
    const overview = readSource('src/views/console/ConsoleScrape.vue')
    const records = readSource('src/views/console/ConsoleScrapeRecords.vue')

    expect(overview).toContain('query: {\n              name: record.media_name')
    expect(overview).toContain('>定位</RouterLink')
    expect(records).toContain("import { useRoute } from 'vue-router'")
    expect(records).toContain('route.query.name')
    expect(records).toContain('nameFilter.value = locateName.trim()')
  })

  it('拆包组件正文类用高特异性覆盖，稳定压过 scoped 的 14px', () => {
    const skin = readSource('src/assets/console-skin.css')

    expect(skin).toContain('body.qms-console-active .console-app .qms-page-header__description')
    expect(skin).toContain('body.qms-console-active .console-app .form-help')
    expect(skin).toContain('body.qms-console-active .console-app .switch-label')
    expect(skin).toContain('body.qms-console-active .console-app .node-label')
  })

  it('侧栏二级菜单选中条右边缘与一级菜单对齐', () => {
    const css = readSource('src/assets/console.css')
    const block = css.slice(css.indexOf('.console-nav-sub {'), css.indexOf('.console-nav-sub a {'))

    // 一级行内有 24px 展开按钮 + 2px 右外边距，二级容器右侧需收进 26px。
    expect(block).toContain('margin: 2px 26px 6px 24px')
    expect(block).toMatch(/right.*26px|展开按钮/)
  })

  it('Element Plus 控件字号在页面内与 teleport 层均映射到 --c-font-* 令牌', () => {
    const skin = readSource('src/assets/console-skin.css')
    const fontMappings = [
      '--el-font-size-extra-large: var(--c-font-5)',
      '--el-font-size-large: var(--c-font-4)',
      '--el-font-size-medium: var(--c-font-3)',
      '--el-font-size-base: var(--c-font-2)',
      '--el-font-size-small: var(--c-font-1)',
      '--el-font-size-extra-small: var(--c-font-1)',
    ]

    // 页面内 (.console-app) 与 teleport 层 (body.qms-console-active) 各一份。
    for (const mapping of fontMappings) {
      expect(skin.split(mapping)).toHaveLength(3)
    }
    expect(skin).not.toMatch(/--el-font-size-base:\s*14px/)
  })

  it('资源管理二级页正文类统一到 12px 令牌，不再写死 14px', () => {
    // 正文/信息值/路径/空态描述/弹窗提示/队列统计等，统一到 --c-font-1。
    const bodyClassFixes: Array<[string, string[]]> = [
      [
        'ConsoleSyncDirectories.vue',
        ['.info-value', '.path-value', '.empty-description', '.dialog-tip'],
      ],
      ['ConsoleScrapePathes.vue', ['.info-value', '.empty-description', '.dialog-tip']],
      [
        'ConsoleFileManager.vue',
        [
          '.file-manager-batch-summary',
          '.account-name',
          '.strm-source-info',
          '.strm-store-path',
          '.dialog-tip',
        ],
      ],
      ['ConsoleUploadQueue.vue', ['.queue-stats']],
      ['ConsoleDownloadQueue.vue', ['.queue-stats']],
      ['ConsoleScrapeRecords.vue', ['.episode-label']],
      ['ConsoleSyncTaskDetail.vue', ['.timeline-duration']],
    ]

    for (const [file, classes] of bodyClassFixes) {
      const source = readSource('src/views/console/' + file)
      for (const cls of classes) {
        const at = source.indexOf(cls + ' {')
        expect(at, file + ' 缺少 ' + cls).toBeGreaterThan(-1)
        const block = source.slice(at, source.indexOf('}', at))
        expect(block, file + ' ' + cls + ' 应为正文令牌').toContain('font-size: var(--c-font-1)')
        expect(block, file + ' ' + cls + ' 不应写死 14px').not.toMatch(/font-size:\s*14px/)
      }
    }
  })

  it('刮削路径与挂载源同名字号一致，证明资源管理正文无漏改', () => {
    const sync = readSource('src/views/console/ConsoleSyncDirectories.vue')
    const scrape = readSource('src/views/console/ConsoleScrapePathes.vue')

    const pathBlock = (s: string) => {
      const at = s.indexOf('.path-value {')
      return s.slice(at, s.indexOf('}', at))
    }
    // 两个结构相同的页面，.path-value 必须同为 12px 令牌。
    expect(pathBlock(sync)).toContain('font-size: var(--c-font-1)')
    expect(pathBlock(scrape)).toContain('font-size: 12px')
  })

  it('资源管理二级页标题/统计数字/图标字号保留，不被误降', () => {
    const cases: Array<[string, string, string]> = [
      ['ConsoleSyncDirectories.vue', '.card-path', 'font-size: 15px'],
      ['ConsoleSyncDirectories.vue', '.empty-title', 'font-size: 18px'],
      ['ConsoleFileManager.vue', '.sidebar-header h3', 'font-size: 16px'],
      ['ConsoleSyncTaskDetail.vue', '.step-title', 'font-size: 14px'],
      ['ConsoleScrapeRecords.vue', '.result-title', 'font-size: 15px'],
    ]

    for (const [file, cls, expected] of cases) {
      const source = readSource('src/views/console/' + file)
      const at = source.indexOf(cls + ' {')
      expect(at, file + ' 缺少 ' + cls).toBeGreaterThan(-1)
      const block = source.slice(at, source.indexOf('}', at))
      expect(block, file + ' ' + cls + ' 应保留 ' + expected).toContain(expected)
    }
  })

  it('alert 字号变量在皮肤层双作用域覆盖为 13/12px 令牌', () => {
    const skin = readSource('src/assets/console-skin.css')

    // EP 把 --el-alert-* 定义在 .el-alert 自身，必须直接选中元素才能覆盖。
    const alertVars = [
      '--el-alert-title-font-size: var(--c-font-2)',
      '--el-alert-title-with-description-font-size: var(--c-font-2)',
      '--el-alert-description-font-size: var(--c-font-1)',
    ]
    const at = skin.indexOf('.console-app .el-alert,')
    expect(at).toBeGreaterThan(-1)
    const block = skin.slice(at, skin.indexOf('}', at))
    for (const v of alertVars) {
      expect(block, 'alert 字号变量缺失: ' + v).toContain(v)
    }
    expect(block).toContain('body.qms-console-active .el-alert')
    // 该规则只覆盖字号，不带 background/border，避免盖过 info/warning 配色。
    expect(block).not.toMatch(/background:|border-color:/)
  })

  it('API Key 页 alert 第二行不再写死 13px，统一到正文令牌', () => {
    const apiKeys = readSource('src/views/console/ConsoleApiKeys.vue')
    const at = apiKeys.indexOf('.alert-tip {')
    expect(at).toBeGreaterThan(-1)
    const block = apiKeys.slice(at, apiKeys.indexOf('}', at))
    expect(block).toContain('font-size: var(--c-font-1)')
    expect(block).not.toMatch(/font-size:\s*13px/)
  })

  it('刮削记录表格面板对齐共享规范：大圆角、留白、固定高度、分页贴底居中', () => {
    const records = readSource('src/views/console/ConsoleScrapeRecords.vue')
    const at = records.indexOf('.table-container {')
    const block = records.slice(at, records.indexOf('}', at))

    expect(block).toContain('height: var(--c-resource-content-min-h)')
    expect(block).toContain('min-height: 420px')
    expect(block).toContain('padding: 14px 16px 0')
    expect(block).toContain('border-radius: var(--c-radius)')
    expect(block).not.toContain('border-radius: var(--c-radius-sm)')
    expect(block).toContain('display: flex')
    expect(block).toContain('flex-direction: column')

    // 表格组件传 100% 高度撑满，分页带分隔线贴底（居中由 ResponsivePagination 保证）。
    expect(records).toContain(':height="isMobileView ? undefined : \'100%\'"')
    const pager = records.slice(
      records.indexOf('.table-container :deep(.responsive-pagination)'),
      records.indexOf('}', records.indexOf('.table-container :deep(.responsive-pagination)')),
    )
    expect(pager).toContain('border-top: 1px solid var(--c-border-soft)')
    expect(pager).toContain('flex: none')
  })

  it('浅色主题为低亮度档：面板偏灰蓝非纯白，表面色统一降亮', () => {
    const tokens = readSource('src/assets/tokens.css')
    const lightAt = tokens.indexOf(".console-app[data-theme='light']")
    expect(lightAt).toBeGreaterThan(-1)
    const lightBlock = tokens.slice(lightAt, tokens.indexOf('}', lightAt))

    const lightTokens: Array<[string, string]> = [
      ['--c-bg', '#d9e2ee'],
      ['--c-frame', '#c2cfdf'],
      ['--c-sidebar', '#e5ecf5'],
      ['--c-panel', '#eff4f9'],
      ['--c-panel-2', '#dfe8f2'],
      ['--c-topbar', 'rgba(229, 236, 245, 0.95)'],
      ['--c-text', '#1a2334'],
      ['--c-muted', '#566274'],
    ]
    for (const [name, value] of lightTokens) {
      expect(lightBlock, '浅色 ' + name + ' 应为 ' + value).toContain(name + ': ' + value)
    }

    // 面板不得回到刺眼的纯白，浅色块内不应残留旧的高亮值。
    expect(lightBlock).not.toMatch(/--c-panel:\s*#ffffff/)
    expect(lightBlock).not.toMatch(/--c-bg:\s*#eef3fb/)

    // 深色主题令牌未被误改。
    expect(tokens).toContain('--c-panel: #263241')
    expect(tokens).toContain('--c-bg: #1e2633')
  })

  it('浅色模式主色按钮不被通用按钮背景覆盖成浅底白字', () => {
    const skin = readSource('src/assets/console-skin.css')
    const primaryAt = skin.indexOf('.console-app .el-button--primary {')
    expect(primaryAt).toBeGreaterThan(-1)
    const primaryBlock = skin.slice(primaryAt, skin.indexOf('}', primaryAt))

    // 浅色通用规则特异性更高，主色按钮必须用 !important 锁住实心蓝底与白字。
    expect(primaryBlock).toContain('background: var(--c-accent) !important')
    expect(primaryBlock).toContain('color: var(--c-on-accent) !important')
    expect(skin).toContain('.console-app .el-button--primary:not(.is-plain):hover')

    // 其他变体（success/danger/warning/info）原本已带 !important，不能被回退。
    for (const variant of ['success', 'danger', 'warning', 'info']) {
      const at = skin.indexOf(`.console-app .el-button--${variant}`)
      expect(at).toBeGreaterThan(-1)
      const block = skin.slice(at, skin.indexOf('}', at))
      expect(block, variant + ' 背景应保留 !important').toMatch(/background:.*!important/)
    }
  })

  it('开关列中 button 与占位 div 同宽对齐，不被默认边框撑宽', () => {
    const css = readSource('src/assets/console.css')
    const at = css.indexOf('.console-switch {')
    expect(at).toBeGreaterThan(-1)
    const block = css.slice(at, css.indexOf('}', at))

    // 同一列混用可点击 button 与占位 div，必须抹平 button 的 UA 默认盒模型。
    expect(block).toContain('border: 0')
    expect(block).toContain('padding: 0')
    expect(block).toContain('justify-self: end')
  })

  it('浅色模式不再用高特异性复合规则盖住状态变体', () => {
    const css = readSource('src/assets/console.css')

    // 浅色专用复合选择器 (0,3,0) 会盖住 .throttled / .active (0,2,0)，
    // 让限流黄与激活高亮失效。两个变体必须继续由令牌基础规则自适应。
    expect(css).not.toMatch(/\.console-app\[data-theme='light'\] \.console-api-pill\b/)
    expect(css).not.toMatch(/\.console-app\[data-theme='light'\] \.console-filter-chip\b/)

    const pill = css.slice(
      css.indexOf('.console-api-pill {'),
      css.indexOf('.console-api-pill::before'),
    )
    expect(pill).toContain('rgba(var(--c-green-rgb)')
    const throttled = css.slice(
      css.indexOf('.console-api-pill.throttled'),
      css.indexOf('.console-live'),
    )
    expect(throttled).toContain('rgba(var(--c-yellow-rgb)')

    const activeAt = css.indexOf('.console-filter-chip.active')
    const active = css.slice(activeAt, css.indexOf('}', activeAt))
    expect(active).toContain('background: var(--c-accent-soft)')
  })

  it('保存状态面板不使用日志预览的固定高度，展开清单不被裁切', () => {
    const settings = readSource('src/views/console/ConsoleSettings.vue')
    const panel = settings.slice(
      settings.indexOf('<section class="console-card console-panel'),
      settings.indexOf('保存状态'),
    )
    expect(panel).toContain('console-save-panel')
    expect(panel).not.toContain('console-log-panel')

    const css = readSource('src/assets/console.css')
    const at = css.indexOf('.console-save-panel {')
    expect(at).toBeGreaterThan(-1)
    expect(css.slice(at, css.indexOf('}', at))).toContain('height: auto')
  })
})
