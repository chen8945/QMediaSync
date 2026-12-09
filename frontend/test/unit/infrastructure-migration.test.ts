import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

import { describe, expect, it } from 'vitest'

const resolveSource = (path: string) => fileURLToPath(new URL(path, import.meta.url))
const readSource = (path: string) => readFileSync(resolveSource(path), 'utf8')

const removedViewDirectories = [
  '../../src/views/dashboard',
  '../../src/views/accounts',
  '../../src/views/backup',
  '../../src/views/files',
  '../../src/views/queues',
  '../../src/views/scrape',
  '../../src/views/settings',
  '../../src/views/sync',
  '../../src/views/system',
]

describe('基础设施迁移', () => {
  it('路由通过 HTTP 客户端模块使用默认客户端', () => {
    const source = readSource('../../src/router/index.ts')

    expect(source).toContain("from '@/http/client'")
    expect(source).not.toContain("from 'axios'")
  })

  it('旧 UI 视图目录已全部移除', () => {
    for (const path of removedViewDirectories) {
      expect(existsSync(resolveSource(path)), path).toBe(false)
    }
  })
})
