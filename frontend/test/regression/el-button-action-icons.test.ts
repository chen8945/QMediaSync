import { readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

describe('全仓 el-button 动作图标规范', () => {
  it('全仓 el-button 动作图标统一使用 :icon，不手写非右置 el-icon', () => {
    const currentDir = dirname(fileURLToPath(import.meta.url))
    const frontendRoot = resolve(currentDir, '../..')

    const listVueFiles = (relativeDir: string): string[] => {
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
        expect(
          onlyRightSuffixIcons,
          `${sourcePath}:${line} should use Element Plus :icon for button action icons`,
        ).toBe(true)
      }
    }
  })
})
