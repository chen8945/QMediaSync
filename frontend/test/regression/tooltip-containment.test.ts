// @vitest-environment happy-dom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import { describe, expect, it } from 'vitest'

import { extractRule } from '../support/css'

const readSource = (path: string) => readFileSync(resolve(process.cwd(), path), 'utf8')

describe('长文本 Tooltip 容器约束', () => {
  it('共享记录表统一配置容器内的溢出 Tooltip', () => {
    const source = readSource('src/components/records/ResponsiveRecordTable.vue')

    expect(source).toContain(
      ":tooltip-options=\"{ popperClass: 'qms-contained-tooltip', strategy: 'fixed' }\"",
    )
  })

  it('共享长文本样式保持换行并移除 Element Plus 的旧全局覆盖', () => {
    const source = readSource('src/assets/main.css')
    const tooltipRule = extractRule(source, '.qms-contained-tooltip')

    expect(tooltipRule).toContain('max-width: 90%;')
    expect(tooltipRule).toContain('white-space: pre-line;')
    expect(tooltipRule).toContain('overflow-wrap: anywhere;')
    expect(tooltipRule).not.toContain('box-sizing:')
    expect(source).not.toMatch(
      /\.queue-(?:upload-detail-tooltip|summary-tooltip|status-error-tooltip)/,
    )
  })

  it('目录选择器和文件管理选择不添加路径 Tooltip', () => {
    const treeSource = readSource('src/components/files/TreeNode.vue')
    const selectorSource = readSource('src/components/files/DirectorySelector.vue')

    expect(treeSource).not.toContain('<el-tooltip')
    expect(treeSource).not.toContain('qms-contained-tooltip')
    expect(treeSource).not.toContain('tooltipAppendTo')
    expect(treeSource).not.toContain(':title="node.path || node.name"')
    expect(selectorSource).not.toContain('tooltip-append-to')
    expect(selectorSource).not.toContain('selectorContainer')
  })
})
