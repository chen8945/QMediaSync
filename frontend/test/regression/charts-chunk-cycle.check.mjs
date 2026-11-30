import { readdirSync, readFileSync } from 'node:fs'
import { resolve } from 'node:path'

const assetsDir = resolve(process.argv[2] ?? 'dist/assets')
const assetNames = readdirSync(assetsDir)
const chartChunk = assetNames.find((name) => /^HourlyStatsChart-.+\.js$/.test(name))

if (!chartChunk) {
  // eslint-disable-next-line no-console
  console.log('未生成独立首页图表分包。')
  process.exit(0)
}

// 动态 import 是页面按需加载，不属于静态循环。
const staticImports = (source) =>
  [...source.matchAll(/\b(?:import|export)\s*(?:[^'";]*?\bfrom\s*)?["']\.\/([^"']+\.js)["']/g)].map(
    ([, chunkName]) => chunkName,
  )
const importedChunks = staticImports(readFileSync(resolve(assetsDir, chartChunk), 'utf8'))

for (const importedChunk of importedChunks) {
  const importedPath = resolve(assetsDir, importedChunk)
  const importedSource = readFileSync(importedPath, 'utf8')

  if (staticImports(importedSource).includes(chartChunk)) {
    throw new Error(`检测到循环依赖：${chartChunk} ↔ ${importedChunk}`)
  }
}

// eslint-disable-next-line no-console
console.log('首页图表分包不存在直接静态循环依赖。')
