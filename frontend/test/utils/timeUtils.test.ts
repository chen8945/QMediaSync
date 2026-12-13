import { describe, expect, it } from 'vitest'
import {
  formatDateTime,
  formatDuration,
  formatDurationMs,
  formatRelativeTime,
  formatMaybeUnixDateTime,
  formatUnixDate,
  formatUnixDateTime,
  normalizeLegacyDateTime,
} from '@/utils/timeUtils'

const formatByRuntime = (timestampMs: number): string =>
  new Date(timestampMs)
    .toLocaleString('zh-CN', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    })
    .replace(/\//g, '-')

describe('timeUtils', () => {
  it('优先把 UTC Unix 毫秒格式化为浏览器本地日期时间', () => {
    const timestampMs = 1782634303000

    expect(formatUnixDateTime(timestampMs)).toBe(formatByRuntime(timestampMs))
    expect(formatDateTime(timestampMs)).toBe(formatByRuntime(timestampMs))
    expect(formatMaybeUnixDateTime(timestampMs)).toBe(formatByRuntime(timestampMs))
    expect(formatMaybeUnixDateTime(String(timestampMs))).toBe(formatByRuntime(timestampMs))
  })

  it('兼容 RFC3339 UTC 字符串并按浏览器本地时间显示', () => {
    const rfc3339 = '2026-06-28T13:31:43Z'
    const timestampMs = Date.parse(rfc3339)

    expect(formatMaybeUnixDateTime(rfc3339)).toBe(formatByRuntime(timestampMs))
  })

  it('兼容旧无时区 date 字符串', () => {
    expect(formatMaybeUnixDateTime('2026-06-28 13:34:38')).toBe('2026-06-28 13:34:38')
    expect(normalizeLegacyDateTime('2026/06/28 13:34:38')).toBe('2026-06-28 13:34:38')
  })

  it('空值和非法值返回占位符', () => {
    expect(formatMaybeUnixDateTime(0)).toBe('-')
    expect(formatMaybeUnixDateTime(-1)).toBe('-')
    expect(formatMaybeUnixDateTime('-1')).toBe('-')
    expect(formatMaybeUnixDateTime(null)).toBe('-')
    expect(formatMaybeUnixDateTime(undefined)).toBe('-')
    expect(formatMaybeUnixDateTime('not a date')).toBe('-')
    expect(formatUnixDateTime(-1)).toBe('-')
    expect(formatUnixDateTime(Number.NaN)).toBe('-')
    expect(formatDateTime(-1)).toBe('-')
  })

  it('格式化 UTC Unix 毫秒日期', () => {
    const timestampMs = Date.parse('2026-06-28T13:31:43Z')

    expect(formatUnixDate(timestampMs)).toMatch(/^2026-06-(28|29)$/)
    expect(formatUnixDate(0)).toBe('-')
    expect(formatUnixDate(-1)).toBe('-')
  })

  it('格式化毫秒相对时间', () => {
    const nowMs = Date.parse('2026-06-28T14:31:43Z')
    const oneHourAgo = nowMs - 3600 * 1000
    const future = nowMs + 60 * 1000

    expect(formatRelativeTime(oneHourAgo, nowMs)).toBe('1 小时前')
    expect(formatRelativeTime(future, nowMs)).toBe(formatByRuntime(future))
    expect(formatRelativeTime(0, nowMs)).toBe('-')
    expect(formatRelativeTime(-1, nowMs)).toBe('-')
    expect(formatRelativeTime('-1', nowMs)).toBe('-')
    expect(formatRelativeTime(null, nowMs)).toBe('-')
    expect(formatRelativeTime('not a date', nowMs)).toBe('-')
  })

  it('将 0 秒耗时格式化为 0 秒而不是缺失占位符', () => {
    expect(formatDuration(0)).toBe('0 秒')
    expect(formatDuration(-5)).toBe('0 秒')
    expect(formatDuration(65)).toBe('1 分 5 秒')
    expect(formatDuration(3661)).toBe('1 小时 1 分 1 秒')
  })

  it('不足 1 秒的毫秒耗时展示毫秒而不是 0 秒，满 1 秒起优雅展示', () => {
    expect(formatDurationMs(0)).toBe('<1 ms')
    expect(formatDurationMs(-10)).toBe('<1 ms')
    expect(formatDurationMs(Number.NaN)).toBe('<1 ms')
    expect(formatDurationMs(350)).toBe('350 ms')
    expect(formatDurationMs(999)).toBe('999 ms')
    expect(formatDurationMs(999.4)).toBe('999 ms')
    expect(formatDurationMs(999.6)).toBe('1 秒')
    expect(formatDurationMs(1000)).toBe('1 秒')
    expect(formatDurationMs(1500)).toBe('1.5 秒')
    expect(formatDurationMs(59999.6)).toBe('1 分')
    expect(formatDurationMs(65000)).toBe('1 分 5 秒')
    expect(formatDurationMs(3661000)).toBe('1 小时 1 分 1 秒')
  })
})
