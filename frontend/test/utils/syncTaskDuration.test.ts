import { describe, expect, it } from 'vitest'
import {
  formatSyncDuration,
  getSyncGenerationDuration,
  getSyncTotalDuration,
} from '@/utils/syncTaskStatusUtils'

describe('同步耗时状态映射', () => {
  it('优先使用显式毫秒耗时，缺失时基于毫秒时间戳差值计算', () => {
    expect(formatSyncDuration(1000, 123)).toBe('123 ms')
    expect(formatSyncDuration(0, 0)).toBe('0 ms')
    expect(formatSyncDuration(0, null)).toBe('0 ms')
    expect(formatSyncDuration(350, null)).toBe('350 ms')
    expect(getSyncGenerationDuration(10_000, 10_000, 123)).toBe('123 ms')
    expect(getSyncGenerationDuration(10_000, 10_350)).toBe('350 ms')
    expect(getSyncGenerationDuration(10_000, 11_000)).toBe('1 秒')
    expect(getSyncGenerationDuration(10_000, 0, null)).toBe('统计中')
  })

  it('后台终点未确认时不显示完整总耗时', () => {
    expect(
      getSyncTotalDuration(10_000, 10_000, { ledger_status: 'running', total_duration_ms: null }),
    ).toBe('统计中')
    expect(
      getSyncTotalDuration(10_000, 10_000, {
        ledger_status: 'interrupted',
        ledger_finished_at: null,
        total_duration_ms: null,
      }),
    ).toBe('未完整统计')
    expect(
      getSyncTotalDuration(10_000, 10_000, { ledger_status: 'not_required', total_duration_ms: 0 }),
    ).toBe('0 ms')
    expect(
      getSyncTotalDuration(10_000, 11_000, {
        ledger_status: 'completed',
        ledger_finished_at: 11_000,
        total_duration_ms: 1234,
      }),
    ).toBe('1.23 秒')
  })
})
