// 时间格式化工具函数

export type MaybeUnixDateTime = number | string | null | undefined
export type MaybeTimeValue = MaybeUnixDateTime

const DATE_TIME_PLACEHOLDER = '-'
const DEFAULT_RELATIVE_MAX_DAYS = 7
const MS_PER_DAY = 86_400_000

const dateTimeFormatterOptions: Intl.DateTimeFormatOptions = {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hour12: false,
}

const normalizeDateTimeParts = (value: string): string =>
  value.trim().replace(/\//g, '-').replace('T', ' ').replace(/Z$/, '')

const formatDateObject = (date: Date): string => {
  if (Number.isNaN(date.getTime())) {
    return DATE_TIME_PLACEHOLDER
  }

  return date.toLocaleString('zh-CN', dateTimeFormatterOptions).replace(/\//g, '-')
}

const parseMaybeTimeValue = (value: MaybeTimeValue): Date | null => {
  if (value === null || value === undefined || value === '') {
    return null
  }

  if (typeof value === 'number') {
    if (!Number.isFinite(value) || value <= 0) {
      return null
    }
    return new Date(value)
  }

  const trimmed = value.trim()
  if (!trimmed) {
    return null
  }

  if (/^\d+$/.test(trimmed)) {
    const timestamp = Number(trimmed)
    return Number.isFinite(timestamp) && timestamp > 0 ? new Date(timestamp) : null
  }

  if (trimmed.includes('T') || /(?:Z|[+-]\d{2}:\d{2})$/.test(trimmed)) {
    return new Date(trimmed)
  }

  const normalized = normalizeLegacyDateTime(trimmed)
  if (normalized === DATE_TIME_PLACEHOLDER) {
    return null
  }

  return new Date(normalized.replace(' ', 'T'))
}

export const normalizeLegacyDateTime = (value: string): string => {
  const normalized = normalizeDateTimeParts(value)
  if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/.test(normalized)) {
    return normalized
  }

  return DATE_TIME_PLACEHOLDER
}

export const formatUnixDateTime = (timestamp: number | null | undefined): string => {
  if (
    timestamp === null ||
    timestamp === undefined ||
    !Number.isFinite(timestamp) ||
    timestamp <= 0
  ) {
    return DATE_TIME_PLACEHOLDER
  }

  return formatDateObject(new Date(timestamp))
}

export const formatMaybeUnixDateTime = (value: MaybeUnixDateTime): string => {
  if (value === null || value === undefined || value === '') {
    return DATE_TIME_PLACEHOLDER
  }

  if (typeof value === 'number') {
    return formatUnixDateTime(value)
  }

  const trimmed = value.trim()
  if (!trimmed) {
    return DATE_TIME_PLACEHOLDER
  }

  if (/^\d+$/.test(trimmed)) {
    return formatUnixDateTime(Number(trimmed))
  }

  if (trimmed.includes('T') || /(?:Z|[+-]\d{2}:\d{2})$/.test(trimmed)) {
    return formatDateObject(new Date(trimmed))
  }

  return normalizeLegacyDateTime(trimmed)
}

export const formatUnixDate = (timestamp: number | null | undefined): string => {
  const date = parseMaybeTimeValue(timestamp)
  if (!date || Number.isNaN(date.getTime())) {
    return DATE_TIME_PLACEHOLDER
  }

  return date
    .toLocaleDateString('zh-CN', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
    })
    .replace(/\//g, '-')
}

export const isWithinRelativeWindow = (
  value: MaybeTimeValue,
  nowMs = Date.now(),
  maxDays = DEFAULT_RELATIVE_MAX_DAYS,
): boolean => {
  const date = parseMaybeTimeValue(value)
  if (!date || Number.isNaN(date.getTime()) || !Number.isFinite(nowMs)) {
    return false
  }
  if (!Number.isFinite(maxDays) || maxDays <= 0) {
    return false
  }

  return Math.abs(nowMs - date.getTime()) < maxDays * MS_PER_DAY
}

export const formatRelativeTime = (
  value: MaybeTimeValue,
  nowMs = Date.now(),
  maxDays = DEFAULT_RELATIVE_MAX_DAYS,
): string => {
  const date = parseMaybeTimeValue(value)
  if (!date || Number.isNaN(date.getTime())) {
    return DATE_TIME_PLACEHOLDER
  }

  const diffMs = nowMs - date.getTime()
  if (!Number.isFinite(diffMs) || diffMs < 0) {
    return formatDateObject(date)
  }

  if (!Number.isFinite(maxDays) || maxDays <= 0 || diffMs >= maxDays * MS_PER_DAY) {
    return formatDateObject(date)
  }

  const diffSeconds = Math.floor(diffMs / 1000)
  if (diffSeconds < 60) {
    return '刚刚'
  }

  const diffMinutes = Math.floor(diffSeconds / 60)
  if (diffMinutes < 60) {
    return `${diffMinutes} 分钟前`
  }

  const diffHours = Math.floor(diffSeconds / 3600)
  if (diffHours < 24) {
    return `${diffHours} 小时前`
  }

  const diffDays = Math.floor(diffSeconds / 86400)
  return `${diffDays} 天前`
}

export const formatUpcomingTime = (
  value: MaybeTimeValue,
  nowMs = Date.now(),
  maxDays = DEFAULT_RELATIVE_MAX_DAYS,
): string => {
  const date = parseMaybeTimeValue(value)
  if (!date || Number.isNaN(date.getTime())) {
    return DATE_TIME_PLACEHOLDER
  }

  const diffMs = date.getTime() - nowMs
  if (!Number.isFinite(diffMs)) {
    return formatDateObject(date)
  }

  if (diffMs <= 0) {
    // 定时节点刚到但列表尚未刷新时，短窗口内显示“即将运行”，避免误显旧时间。
    return diffMs > -60_000 ? '即将运行' : formatDateObject(date)
  }

  if (!Number.isFinite(maxDays) || maxDays <= 0 || diffMs >= maxDays * MS_PER_DAY) {
    return formatDateObject(date)
  }

  const diffSeconds = Math.floor(diffMs / 1000)
  if (diffSeconds < 60) {
    return '1 分钟内'
  }

  const diffMinutes = Math.floor(diffSeconds / 60)
  if (diffMinutes < 60) {
    return `${diffMinutes} 分钟后`
  }

  const diffHours = Math.floor(diffSeconds / 3600)
  if (diffHours < 24) {
    return `${diffHours} 小时后`
  }

  const diffDays = Math.floor(diffSeconds / 86400)
  return `${diffDays} 天后`
}

/**
 * 格式化日期时间戳为可读字符串
 * @param timestamp 时间戳 (UTC Unix 毫秒)
 * @returns 格式化后的日期时间字符串
 */
export const formatDateTime = (timestamp: number): string => {
  return formatUnixDateTime(timestamp)
}

const formatWholeSeconds = (totalSeconds: number): string => {
  if (!Number.isFinite(totalSeconds) || totalSeconds <= 0) return '0 秒'

  const wholeSeconds = Math.floor(totalSeconds)
  if (wholeSeconds <= 0) return '0 秒'

  const days = Math.floor(wholeSeconds / 86400)
  const hours = Math.floor((wholeSeconds % 86400) / 3600)
  const minutes = Math.floor((wholeSeconds % 3600) / 60)
  const secs = wholeSeconds % 60

  if (days === 0 && hours === 0 && minutes > 0 && secs === 0) {
    return `${minutes} 分钟`
  }

  const parts: string[] = []
  if (days > 0) parts.push(`${days} 天`)
  if (hours > 0) parts.push(`${hours} 小时`)
  if (minutes > 0) parts.push(`${minutes} 分`)
  if (secs > 0) parts.push(`${secs} 秒`)
  return parts.join(' ')
}

/**
 * 格式化秒数为可读的时间段
 * @param seconds 秒数
 * @returns 格式化后的时间字符串
 */
export const formatDuration = (seconds: number): string => {
  return formatWholeSeconds(seconds)
}

/**
 * 格式化毫秒耗时，规则与后端 helpers.FormatDuration 保持一致：
 * - <= 0 或非有限数返回 "0 ms"；正值不足 1 ms 返回 "<1 ms"；
 * - 1 ms 至不足 1 秒按四舍五入输出 ms（满 1000 ms 进位到秒）；
 * - 1 秒至不足 1 分钟四舍五入最多保留 2 位小数并去尾零（满 60 秒进位到分钟）；
 * - 满 1 分钟按整秒拆分为 天 / 小时 / 分 / 秒，省略为 0 的段（单独整分钟输出 "N 分钟"）。
 */
export const formatDurationMs = (milliseconds: number): string => {
  if (!Number.isFinite(milliseconds) || milliseconds <= 0) return '0 ms'
  if (milliseconds < 1) return '<1 ms'
  if (milliseconds < 1000) {
    const roundedMs = Math.round(milliseconds)
    return roundedMs < 1000 ? `${roundedMs} ms` : '1 秒'
  }
  if (milliseconds < 60000) {
    const centis = Math.round(milliseconds / 10)
    if (centis >= 6000) return '1 分钟'
    const whole = Math.floor(centis / 100)
    const frac = centis % 100
    if (frac === 0) return `${whole} 秒`
    if (frac % 10 === 0) return `${whole}.${frac / 10} 秒`
    return `${whole}.${String(frac).padStart(2, '0')} 秒`
  }
  return formatWholeSeconds(milliseconds / 1000)
}
