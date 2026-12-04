import { readdirSync, readFileSync, statSync } from 'node:fs'
import { resolve } from 'node:path'

const assetsDir = resolve(process.argv[2] ?? 'dist/assets')
const assetNames = readdirSync(assetsDir)
const jsAssetNames = assetNames.filter((name) => name.endsWith('.js'))

// 动态 import 是页面按需加载，不属于静态循环。
const staticImports = (source) => [
  ...new Set(
    [
      ...source.matchAll(/\b(?:import|export)\s*(?:[^'";]*?\bfrom\s*)?["']\.\/([^"']+\.js)["']/g),
    ].map(([, chunkName]) => chunkName),
  ),
]

const sourceCache = new Map()
const readChunk = (chunkName) => {
  if (!sourceCache.has(chunkName)) {
    sourceCache.set(chunkName, readFileSync(resolve(assetsDir, chunkName), 'utf8'))
  }
  return sourceCache.get(chunkName)
}

const importGraph = new Map(
  jsAssetNames.map((chunkName) => [chunkName, staticImports(readChunk(chunkName))]),
)

const findCycleFrom = (startChunk) => {
  const stack = [startChunk]
  const onStack = new Set([startChunk])
  const visited = new Set()

  const dfs = (current) => {
    for (const next of importGraph.get(current) ?? []) {
      if (next === startChunk) {
        return [...stack, next]
      }
      if (onStack.has(next) || visited.has(next)) {
        continue
      }
      onStack.add(next)
      stack.push(next)
      const cycle = dfs(next)
      if (cycle) {
        return cycle
      }
      stack.pop()
      onStack.delete(next)
      visited.add(next)
    }
    return null
  }

  return dfs(startChunk)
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

// 1. 首页图表分包无静态循环依赖
const chartChunk = jsAssetNames.find((name) => /^HourlyStatsChart-.+\.js$/.test(name))
if (chartChunk) {
  const chartCycle = findCycleFrom(chartChunk)
  if (chartCycle) {
    throw new Error(`检测到首页图表分包循环依赖：${chartCycle.join(' → ')}`)
  }
}

// 2. 全量 vendor-* 分包无静态循环依赖
const vendorChunks = jsAssetNames.filter((name) => /^vendor-.+\.js$/.test(name)).sort()
for (const vendorChunk of vendorChunks) {
  const cycle = findCycleFrom(vendorChunk)
  if (cycle) {
    throw new Error(`检测到 vendor 分包循环依赖：${cycle.join(' → ')}`)
  }
}

// 3. 硬断言 vendor-vue 存在、承载 Vue 运行时且不反向依赖 vendor-element-*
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

const vendorVueSource = readChunk(vendorVueChunk)
if (!vendorVueSource.includes('__v_isRef')) {
  throw new Error(`${vendorVueChunk} 未包含 Vue 响应式运行时（__v_isRef），可能发生分包错位。`)
}

const vendorElementCoreChunk = vendorChunks.find((name) =>
  /^vendor-element-core-.+\.js$/.test(name),
)
if (vendorElementCoreChunk && readChunk(vendorElementCoreChunk).includes('__v_isRef')) {
  throw new Error(`${vendorElementCoreChunk} 意外包含 Vue 运行时（__v_isRef）。`)
}

// 4. 硬断言入口分包不静态吞入按需/非首屏重型分包、backup、message-box 或 ElDropdown
const entryChunk = jsAssetNames.find((name) => /^index-.+\.js$/.test(name))
if (!entryChunk) {
  throw new Error('未找到入口分包 index-*.js，无法校验首屏边界。')
}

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
    pattern: /\/backup\/status|["'`]X-Restore-Receipt["'`]|\(["'`]backup["'`],\s*\(\)\s*=>/,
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
  const source = readChunk(chunkName)
  for (const { label, pattern } of forbiddenFirstScreenPatterns) {
    if (pattern.test(source)) {
      throw new Error(`检测到首屏分包静态包含禁入模块 ${label}：${chunkName}`)
    }
  }
}

// 5. 硬断言不存在 <100B 的微碎片或纯转发空桩
const microChunks = jsAssetNames
  .map((name) => ({ name, size: statSync(resolve(assetsDir, name)).size }))
  .filter(
    ({ name, size }) =>
      size < 100 || /^import\s*["']\.\/[^"']+\.js["'];?\s*$/.test(readChunk(name).trim()),
  )
if (microChunks.length > 0) {
  throw new Error(
    `检测到 <100B 微碎片或空桩：${microChunks.map(({ name, size }) => `${name} (${size}B)`).join(', ')}`,
  )
}

// 6. 硬断言首页 AppHome 不静态拉入 vendor-element-form
const homeChunk = jsAssetNames.find((name) => /^AppHome-.+\.js$/.test(name))
if (homeChunk) {
  const homeReachable = collectReachable(homeChunk)
  const formChunk = [...homeReachable].find((name) => /^vendor-element-form-.+\.js$/.test(name))
  if (formChunk) {
    throw new Error(`检测到首页静态拉入表单分包：${homeChunk} → ${formChunk}`)
  }
}

// eslint-disable-next-line no-console
console.log(
  `构建分包检查通过：${chartChunk ? `${chartChunk} 无循环依赖，` : ''}已校验 ${vendorChunks.length} 个 vendor 分包、首屏隔离、0 空桩及首页无表单分包。`,
)
