import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'vitest'

test('全仓 el-button 动作图标统一使用 :icon，不手写非右置 el-icon', () => {
  const __dirname = dirname(fileURLToPath(import.meta.url))
  const frontendRoot = resolve(__dirname, '../..')

  const listVueFiles = (relativeDir) => {
    const dir = resolve(frontendRoot, relativeDir)
    return readdirSync(dir).flatMap((entry) => {
      const absolutePath = resolve(dir, entry)
      const relativePath = `${relativeDir}/${entry}`
      if (statSync(absolutePath).isDirectory()) return listVueFiles(relativePath)
      return entry.endsWith('.vue') ? [relativePath] : []
    })
  }

  for (const sourcePath of listVueFiles('src')) {
    if (sourcePath.endsWith('ResponsiveIconButton.vue')) continue

    const source = readFileSync(resolve(frontendRoot, sourcePath), 'utf8').replace(
      /<!--[\s\S]*?-->/g,
      '',
    )
    for (const match of source.matchAll(/<el-button\b(?![^>]*\/>)\s*[\s\S]*?<\/el-button\s*>/g)) {
      if (!/<el-icon\b/.test(match[0])) continue

      const onlyRightSuffixIcons = [...match[0].matchAll(/<el-icon\b([^>]*)>/g)].every(
        ([, attributes]) => /\bclass=["'][^"']*\bel-icon--right\b/.test(attributes),
      )
      const line = source.slice(0, match.index).split('\n').length
      assert.ok(
        onlyRightSuffixIcons,
        `${sourcePath}:${line} should use Element Plus :icon for button action icons`,
      )
    }
  }
})
