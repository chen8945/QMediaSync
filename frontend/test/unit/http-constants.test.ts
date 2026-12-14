import { describe, expect, it } from 'vitest'
import { FETCH_ALL_PAGE_SIZE, HTTP_TIMEOUT_MS, normalizeServerURL } from '@/constants/http'

describe('normalizeServerURL', () => {
  it('忽略字符串 undefined 并使用回退地址', () => {
    expect(normalizeServerURL('undefined', '/api')).toBe('/api')
  })

  it('保留有效地址并去掉尾部斜杠', () => {
    expect(normalizeServerURL('http://localhost:12333/api/', '/api')).toBe(
      'http://localhost:12333/api',
    )
  })

  it('导出共享分页全量大小与标准超时档位', () => {
    expect(FETCH_ALL_PAGE_SIZE).toBe(9999)
    expect(HTTP_TIMEOUT_MS).toEqual({
      quick: 5_000,
      default: 10_000,
      medium: 20_000,
      slow: 30_000,
      batch: 60_000,
      long: 600_000,
    })
  })
})
