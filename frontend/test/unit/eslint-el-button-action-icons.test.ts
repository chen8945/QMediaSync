// @vitest-environment node
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

import { ESLint } from 'eslint'
import { describe, expect, it } from 'vitest'

const frontendRoot = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
const eslint = new ESLint({ cwd: frontendRoot })

async function lintButtonRule(template: string, relativePath = 'src/views/DemoButtonRule.vue') {
  const source = `<script setup lang="ts">\n</script>\n<template>\n${template}\n</template>\n`
  const [result] = await eslint.lintText(source, {
    filePath: resolve(frontendRoot, relativePath),
  })
  return (result?.messages ?? []).filter(
    (message) => message.ruleId === 'qms/no-el-button-child-icon',
  )
}

describe('ESLint AST 门禁：qms/no-el-button-child-icon', () => {
  it('拦截 el-button 内手写非右置 el-icon（含 PascalCase、嵌套与条件类名）', async () => {
    const invalidTemplates = [
      '<el-button><el-icon><Plus /></el-icon>保存</el-button>',
      '<ElButton><ElIcon><Plus /></ElIcon>保存</ElButton>',
      '<el-button><span><el-icon><Plus /></el-icon></span>保存</el-button>',
      '<el-button><el-icon class="info-icon"><Plus /></el-icon>保存</el-button>',
      '<el-button><el-icon class="my-el-icon--right-fake"><Plus /></el-icon>保存</el-button>',
      '<el-button><el-icon :class="{ \'el-icon--right\': isRight }"><Plus /></el-icon>保存</el-button>',
      '<el-button><el-icon :class="`el-icon--right${suffix}`"><Plus /></el-icon>保存</el-button>',
    ]

    for (const template of invalidTemplates) {
      const violations = await lintButtonRule(template)
      expect(violations, template).toHaveLength(1)
      expect(violations[0]?.severity, template).toBe(2)
    }
  }, 15_000)

  it('放行 :icon、右置 el-icon--right、按钮外图标、注释及白名单组件', async () => {
    const validTemplates = [
      '<el-button :icon="Plus">保存</el-button>',
      '<el-button>操作 <el-icon class="el-icon--right"><ArrowDown /></el-icon></el-button>',
      '<el-button><el-icon class="el-icon--right more-status-caret"><ArrowDown /></el-icon></el-button>',
      '<el-button><el-icon :class="[\'el-icon--right\', { rotated: open }]"><ArrowDown /></el-icon></el-button>',
      '<el-button><el-icon :class="`el-icon--right ${extra}`"><ArrowDown /></el-icon></el-button>',
      '<el-button><el-icon :class="{ \'el-icon--right\': true }"><ArrowDown /></el-icon></el-button>',
      '<div><el-icon><Plus /></el-icon></div>',
      '<!-- <el-button><el-icon><Plus /></el-icon>保存</el-button> -->',
    ]

    for (const template of validTemplates) {
      const violations = await lintButtonRule(template)
      expect(violations, template).toEqual([])
    }

    const exempted = await lintButtonRule(
      '<el-button><el-icon><Plus /></el-icon>保存</el-button>',
      'src/components/common/ResponsiveIconButton.vue',
    )
    expect(exempted).toEqual([])
  })
})
