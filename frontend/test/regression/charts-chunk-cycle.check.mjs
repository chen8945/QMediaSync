import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, resolve } from 'node:path'

const assetsDir = resolve(process.argv[2] ?? 'dist/assets')
const distDir = dirname(assetsDir)
const assetNames = readdirSync(assetsDir)
const jsAssetNames = assetNames.filter((name) => name.endsWith('.js')).sort()
const cssAssetNames = assetNames.filter((name) => name.endsWith('.css')).sort()

// 动态 import 是页面按需加载，不属于静态循环。
const staticImports = (source) => [
  ...new Set(
    [
      ...source.matchAll(/\b(?:import|export)\s*(?:[^'";]*?\bfrom\s*)?["']\.\/([^"']+\.js)["']/g),
    ].map(([, chunkName]) => chunkName),
  ),
]

const sourceCache = new Map()
const readAsset = (assetName) => {
  if (!sourceCache.has(assetName)) {
    sourceCache.set(assetName, readFileSync(resolve(assetsDir, assetName), 'utf8'))
  }
  return sourceCache.get(assetName)
}

const importGraph = new Map(
  jsAssetNames.map((chunkName) => [chunkName, staticImports(readAsset(chunkName))]),
)

// 三色 DFS 全量图检环（覆盖全部 JS 分包，不局限于图表与 vendor）。
const findAnyStaticCycle = () => {
  // 0: 未访问, 1: 当前栈上, 2: 已完成
  const state = new Map()
  const stack = []

  const dfs = (node) => {
    state.set(node, 1)
    stack.push(node)

    for (const next of importGraph.get(node) ?? []) {
      const nextState = state.get(next) ?? 0
      if (nextState === 1) {
        const cycleStart = stack.indexOf(next)
        return [...stack.slice(cycleStart), next]
      }
      if (nextState === 0 && importGraph.has(next)) {
        const cycle = dfs(next)
        if (cycle) {
          return cycle
        }
      }
    }

    stack.pop()
    state.set(node, 2)
    return null
  }

  for (const chunkName of jsAssetNames) {
    if ((state.get(chunkName) ?? 0) === 0) {
      const cycle = dfs(chunkName)
      if (cycle) {
        return cycle
      }
    }
  }

  return null
}

const collectReachable = (startChunk) => {
  const reachable = new Set()
  const pending = [...(importGraph.get(startChunk) ?? [])]

  while (pending.length) {
    const current = pending.pop()
    if (!current || reachable.has(current)) {
      continue
    }
    reachable.add(current)
    for (const next of importGraph.get(current) ?? []) {
      pending.push(next)
    }
  }

  return reachable
}

const parseHtmlTagAttrs = (tag) => {
  const attrs = new Map()
  for (const match of tag.matchAll(/([a-zA-Z0-9:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')/g)) {
    attrs.set(match[1].toLowerCase(), match[2] ?? match[3] ?? '')
  }
  return attrs
}

const toAssetName = (assetUrl) => {
  const cleanUrl = assetUrl.split(/[?#]/)[0]
  const match = /(?:^|\/)assets\/([^/]+)$/.exec(cleanUrl)
  return match ? match[1] : null
}

// 1. 全量 JS 分包图无静态循环依赖
const anyCycle = findAnyStaticCycle()
if (anyCycle) {
  throw new Error(`检测到 JS 分包静态循环依赖：${anyCycle.join(' → ')}`)
}

// 2. 硬断言 vendor-vue 存在、承载 Vue 运行时且不反向依赖 vendor-element-*
const vendorChunks = jsAssetNames.filter((name) => /^vendor-.+\.js$/.test(name))
const vendorVueChunk = vendorChunks.find((name) => /^vendor-vue-.+\.js$/.test(name))
if (!vendorVueChunk) {
  throw new Error('未生成 vendor-vue 分包，Vue 运行时可能被误合入其他分包。')
}

const vendorVueReachable = collectReachable(vendorVueChunk)
const reverseElementImport = [...vendorVueReachable].find((name) =>
  /^vendor-element-.+\.js$/.test(name),
)
if (reverseElementImport) {
  throw new Error(`检测到 vendor-vue 反向依赖：${vendorVueChunk} → ${reverseElementImport}`)
}

const vendorVueSource = readAsset(vendorVueChunk)
if (!vendorVueSource.includes('__v_isRef')) {
  throw new Error(`${vendorVueChunk} 未包含 Vue 响应式运行时（__v_isRef），可能发生分包错位。`)
}

const vendorElementCoreChunk = vendorChunks.find((name) =>
  /^vendor-element-core-.+\.js$/.test(name),
)
if (vendorElementCoreChunk && readAsset(vendorElementCoreChunk).includes('__v_isRef')) {
  throw new Error(`${vendorElementCoreChunk} 意外包含 Vue 运行时（__v_isRef）。`)
}

// 3. 硬断言入口分包及 dist/index.html 首屏清单不静态吞入非首屏重型分包、backup、message-box 或 ElDropdown
const entryChunk = jsAssetNames.find((name) => /^index-.+\.js$/.test(name))
if (!entryChunk) {
  throw new Error('未找到入口分包 index-*.js，无法校验首屏边界。')
}

const backupSourcePattern =
  /\/backup\/status|["'`]X-Restore-Receipt["'`]|\(["'`]backup["'`],\s*\(\)\s*=>/

const entryReachable = collectReachable(entryChunk)
const forbiddenEntryChunk = [...entryReachable].find((name) =>
  /^(?:vendor-(?:element-(?:form|table)|markdown|dompurify|qrcode)|backup|GlobalBackupProgressDialog|message-box)-.+\.js$/.test(
    name,
  ),
)
if (forbiddenEntryChunk) {
  throw new Error(`检测到入口分包静态吞入非首屏分包：${entryChunk} → ${forbiddenEntryChunk}`)
}

const firstScreenChunks = [entryChunk, ...entryReachable]
const forbiddenFirstScreenPatterns = [
  {
    label: 'backup（stores/backup 或 api/backup）',
    pattern: backupSourcePattern,
  },
  {
    label: 'message-box（ElMessageBox）',
    pattern: /name:\s*["'`]ElMessageBox["'`]/,
  },
  {
    label: 'ElDropdown',
    pattern: /name:\s*["'`]ElDropdown(?:Menu)?["'`]/,
  },
]
for (const chunkName of firstScreenChunks) {
  const source = readAsset(chunkName)
  for (const { label, pattern } of forbiddenFirstScreenPatterns) {
    if (pattern.test(source)) {
      throw new Error(`检测到首屏分包静态包含禁入模块 ${label}：${chunkName}`)
    }
  }
}

const indexHtmlPath = resolve(distDir, 'index.html')
if (!existsSync(indexHtmlPath)) {
  throw new Error(`未找到入口页面 ${indexHtmlPath}，无法校验首屏 preload 与样式表清单。`)
}
const indexHtml = readFileSync(indexHtmlPath, 'utf8')
const allowedInitialJsPattern =
  /^(?:index|vendor-(?:vue|router|http|element-core)|app-http|rolldown-runtime)-.+\.js$/
const allowedInitialCssPattern = /^(?:index|vendor-element-core)-.+\.css$/

const htmlModuleScripts = []
for (const [tag] of indexHtml.matchAll(/<script\b[^>]*>/gi)) {
  const attrs = parseHtmlTagAttrs(tag)
  if (attrs.get('type') === 'module' && attrs.has('src')) {
    const assetName = toAssetName(attrs.get('src'))
    if (!assetName) {
      throw new Error(`dist/index.html 声明了非 assets 目录的入口脚本：${attrs.get('src')}`)
    }
    htmlModuleScripts.push(assetName)
  }
}

const htmlPreloadJs = []
const htmlStylesheets = []
for (const [tag] of indexHtml.matchAll(/<link\b[^>]*>/gi)) {
  const attrs = parseHtmlTagAttrs(tag)
  const rel = (attrs.get('rel') ?? '').toLowerCase()
  const href = attrs.get('href') ?? ''
  if (rel === 'modulepreload') {
    const assetName = toAssetName(href)
    if (!assetName) {
      throw new Error(`dist/index.html 声明了非 assets 目录的 modulepreload：${href}`)
    }
    htmlPreloadJs.push(assetName)
  } else if (rel === 'stylesheet') {
    const assetName = toAssetName(href)
    if (!assetName) {
      throw new Error(`dist/index.html 声明了非 assets 目录的 stylesheet：${href}`)
    }
    htmlStylesheets.push(assetName)
  }
}

if (!htmlModuleScripts.includes(entryChunk)) {
  throw new Error(
    `dist/index.html 未声明入口脚本 ${entryChunk}（实际声明：${htmlModuleScripts.join(', ') || '无'}）。`,
  )
}
if (htmlPreloadJs.length === 0) {
  throw new Error('dist/index.html 未解析到任何 modulepreload JS，请检查产物格式。')
}
if (htmlStylesheets.length === 0) {
  throw new Error('dist/index.html 未解析到任何首屏 stylesheet CSS，请检查产物格式。')
}

for (const jsName of [...htmlModuleScripts, ...htmlPreloadJs]) {
  if (!jsAssetNames.includes(jsName)) {
    throw new Error(`dist/index.html 引用了不存在的 JS 产物：${jsName}`)
  }
  if (!allowedInitialJsPattern.test(jsName)) {
    throw new Error(`dist/index.html 首屏清单意外包含非允许 JS 分包：${jsName}`)
  }
}
for (const cssName of htmlStylesheets) {
  if (!cssAssetNames.includes(cssName)) {
    throw new Error(`dist/index.html 引用了不存在的 CSS 产物：${cssName}`)
  }
  if (!allowedInitialCssPattern.test(cssName)) {
    throw new Error(`dist/index.html 首屏清单意外包含非允许 CSS 样式表：${cssName}`)
  }
}

// 4. 硬断言不存在 <100B 的 JS 微碎片/纯转发空桩，或 <100B / 纯空 CSS 碎片
const microJsChunks = jsAssetNames
  .map((name) => ({ name, size: statSync(resolve(assetsDir, name)).size }))
  .filter(
    ({ name, size }) =>
      size < 100 || /^import\s*["']\.\/[^"']+\.js["'];?\s*$/.test(readAsset(name).trim()),
  )
if (microJsChunks.length > 0) {
  throw new Error(
    `检测到 <100B JS 微碎片或空桩：${microJsChunks.map(({ name, size }) => `${name} (${size}B)`).join(', ')}`,
  )
}

const microCssChunks = cssAssetNames
  .map((name) => ({ name, size: statSync(resolve(assetsDir, name)).size }))
  .filter(({ name, size }) => {
    if (size < 100) {
      return true
    }
    const stripped = readAsset(name)
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .trim()
    return stripped.length === 0
  })
if (microCssChunks.length > 0) {
  throw new Error(
    `检测到 <100B 或纯空 CSS 碎片：${microCssChunks.map(({ name, size }) => `${name} (${size}B)`).join(', ')}`,
  )
}

// 5. 硬断言 app-shared 不含备份接口/状态，且 app-shared-table 不静态耦合 app-shared-form
const appSharedChunk = jsAssetNames.find((name) => /^app-shared-(?!form-|table-).+\.js$/.test(name))
if (!appSharedChunk) {
  throw new Error('未找到全局共享分包 app-shared-*.js，无法校验备份隔离。')
}
if (backupSourcePattern.test(readAsset(appSharedChunk))) {
  throw new Error(`检测到全局共享分包意外包含备份代码（/backup/status）：${appSharedChunk}`)
}

const appSharedTableChunk = jsAssetNames.find((name) => /^app-shared-table-.+\.js$/.test(name))
if (appSharedTableChunk) {
  const tableReachable = collectReachable(appSharedTableChunk)
  const coupledFormChunk = [...tableReachable].find((name) => /^app-shared-form-.+\.js$/.test(name))
  if (coupledFormChunk) {
    throw new Error(
      `检测到表格共享分包静态耦合表单分包：${appSharedTableChunk} → ${coupledFormChunk}`,
    )
  }
}

// 6. 硬断言首页 AppHome 不静态拉入非首页重型分包及备份代码；非备份路由不静态依赖 backup
const homeChunk = jsAssetNames.find((name) => /^AppHome-.+\.js$/.test(name))
if (!homeChunk) {
  throw new Error('未找到首页分包 AppHome-*.js，无法校验首页边界。')
}
const homeReachable = collectReachable(homeChunk)
const forbiddenHomeChunk = [...homeReachable].find((name) =>
  /^(?:vendor-(?:element-(?:form|table)|dompurify|markdown|qrcode)|backup|GlobalBackupProgressDialog)-.+\.js$/.test(
    name,
  ),
)
if (forbiddenHomeChunk) {
  throw new Error(`检测到首页静态拉入非首页重包：${homeChunk} → ${forbiddenHomeChunk}`)
}
for (const chunkName of [homeChunk, ...homeReachable]) {
  if (backupSourcePattern.test(readAsset(chunkName))) {
    throw new Error(`检测到首页静态可达闭包包含备份代码：${homeChunk} → ${chunkName}`)
  }
}

for (const routePrefix of ['AppLogin', 'AppDatabaseRepair']) {
  const routeChunk = jsAssetNames.find((name) => name.startsWith(`${routePrefix}-`))
  if (!routeChunk) {
    continue
  }
  const routeReachable = collectReachable(routeChunk)
  const leakedBackupChunk = [...routeReachable].find((name) => /^backup-.+\.js$/.test(name))
  if (leakedBackupChunk) {
    throw new Error(`检测到非备份路由静态拉入 backup 分包：${routeChunk} → ${leakedBackupChunk}`)
  }
  for (const chunkName of [routeChunk, ...routeReachable]) {
    if (backupSourcePattern.test(readAsset(chunkName))) {
      throw new Error(`检测到非备份路由静态可达闭包包含备份代码：${routeChunk} → ${chunkName}`)
    }
  }
}

// eslint-disable-next-line no-console
console.log(
  `构建分包检查通过：已全图检环 ${jsAssetNames.length} 个 JS 分包与 ${cssAssetNames.length} 个 CSS 产物，校验 dist/index.html（${htmlPreloadJs.length + htmlModuleScripts.length} JS + ${htmlStylesheets.length} CSS）、${vendorChunks.length} 个 vendor 分包、app-shared/AppHome 边界隔离与 0 空桩。`,
)
