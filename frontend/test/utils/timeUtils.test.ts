import { describe, expect, it } from 'vitest'
import {
  formatDateTime,
  formatDuration,
  formatDurationMs,
  formatRelativeTime,
  formatUpcomingTime,
  formatMaybeUnixDateTime,
  formatUnixDate,
  formatUnixDateTime,
  isWithinRelativeWindow,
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

  it('相对时间默认仅在 7 天窗口内生效，超窗回退绝对日期时间', () => {
    const nowMs = Date.parse('2026-06-28T14:31:43Z')
    const msPerDay = 86_400_000

    expect(formatRelativeTime(nowMs - 30_000, nowMs)).toBe('刚刚')
    expect(formatRelativeTime(nowMs - 5 * 60_000, nowMs)).toBe('5 分钟前')
    expect(formatRelativeTime(nowMs - 6 * msPerDay, nowMs)).toBe('6 天前')
    expect(formatRelativeTime(nowMs - 7 * msPerDay, nowMs)).toBe(
      formatByRuntime(nowMs - 7 * msPerDay),
    )
    expect(formatRelativeTime(nowMs - 10 * msPerDay, nowMs, 14)).toBe('10 天前')

    expect(isWithinRelativeWindow(nowMs - 6 * msPerDay, nowMs)).toBe(true)
    expect(isWithinRelativeWindow(nowMs + 6 * msPerDay, nowMs)).toBe(true)
    expect(isWithinRelativeWindow(nowMs - 7 * msPerDay, nowMs)).toBe(false)
    expect(isWithinRelativeWindow(nowMs + 7 * msPerDay, nowMs)).toBe(false)
    expect(isWithinRelativeWindow(0, nowMs)).toBe(false)
    expect(isWithinRelativeWindow(null, nowMs)).toBe(false)
    expect(isWithinRelativeWindow(undefined, nowMs)).toBe(false)
    expect(isWithinRelativeWindow(nowMs - 2 * msPerDay, nowMs, 0)).toBe(false)
  })

  it('格式化即将运行的未来时间戳，超窗回退绝对日期时间', () => {
    const nowMs = Date.parse('2026-06-28T14:31:43Z')
    const msPerDay = 86_400_000

    expect(formatUpcomingTime(nowMs + 30_000, nowMs)).toBe('1 分钟内')
    expect(formatUpcomingTime(nowMs + 15 * 60_000, nowMs)).toBe('15 分钟后')
    expect(formatUpcomingTime(nowMs + 3 * 3_600_000, nowMs)).toBe('3 小时后')
    expect(formatUpcomingTime(nowMs + 2 * msPerDay, nowMs)).toBe('2 天后')
    expect(formatUpcomingTime(nowMs + 7 * msPerDay, nowMs)).toBe(
      formatByRuntime(nowMs + 7 * msPerDay),
    )
    expect(formatUpcomingTime(nowMs, nowMs)).toBe('即将运行')
    expect(formatUpcomingTime(nowMs - 30_000, nowMs)).toBe('即将运行')
    expect(formatUpcomingTime(nowMs - 120_000, nowMs)).toBe(formatByRuntime(nowMs - 120_000))
    expect(formatUpcomingTime(0, nowMs)).toBe('-')
    expect(formatUpcomingTime(null, nowMs)).toBe('-')
  })

  it('将 0 秒耗时格式化为 0 秒而不是缺失占位符', () => {
    expect(formatDuration(0)).toBe('0 秒')
    expect(formatDuration(-5)).toBe('0 秒')
    expect(formatDuration(60)).toBe('1 分钟')
    expect(formatDuration(65)).toBe('1 分 5 秒')
    expect(formatDuration(3600)).toBe('1 小时')
    expect(formatDuration(3661)).toBe('1 小时 1 分 1 秒')
    expect(formatDuration(86400)).toBe('1 天')
    expect(formatDuration(90061)).toBe('1 天 1 小时 1 分 1 秒')
  })

  it('毫秒耗时与后端 FormatDuration 规则保持一致', () => {
    expect(formatDurationMs(0)).toBe('0 ms')
    expect(formatDurationMs(-10)).toBe('0 ms')
    expect(formatDurationMs(Number.NaN)).toBe('0 ms')
    expect(formatDurationMs(0.4)).toBe('<1 ms')
    expect(formatDurationMs(350)).toBe('350 ms')
    expect(formatDurationMs(999)).toBe('999 ms')
    expect(formatDurationMs(999.4)).toBe('999 ms')
    expect(formatDurationMs(999.6)).toBe('1 秒')
    expect(formatDurationMs(1000)).toBe('1 秒')
    expect(formatDurationMs(1234)).toBe('1.23 秒')
    expect(formatDurationMs(1235)).toBe('1.24 秒')
    expect(formatDurationMs(1500)).toBe('1.5 秒')
    expect(formatDurationMs(59994)).toBe('59.99 秒')
    expect(formatDurationMs(59995)).toBe('1 分钟')
    expect(formatDurationMs(60000)).toBe('1 分钟')
    expect(formatDurationMs(65000)).toBe('1 分 5 秒')
    expect(formatDurationMs(3600000)).toBe('1 小时')
    expect(formatDurationMs(3661000)).toBe('1 小时 1 分 1 秒')
    expect(formatDurationMs(90061500)).toBe('1 天 1 小时 1 分 1 秒')
  })
})
