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

/**
 * 格式化秒数为可读的时间段
 * @param seconds 秒数
 * @returns 格式化后的时间字符串
 */
export const formatDuration = (seconds: number): string => {
  if (!seconds || !Number.isFinite(seconds) || seconds <= 0) return '0 秒'

  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  const secs = Math.floor(seconds % 60)

  const parts: string[] = []
  if (hours > 0) parts.push(`${hours} 小时`)
  if (minutes > 0) parts.push(`${minutes} 分`)
  if (secs > 0 || parts.length === 0) parts.push(`${secs} 秒`)

  return parts.join(' ')
}

/** 格式化毫秒耗时，不足 1 秒显示毫秒，满 1 分钟后显示整秒的时分秒。 */
export const formatDurationMs = (milliseconds: number): string => {
  if (!Number.isFinite(milliseconds) || milliseconds < 1) return '<1 ms'
  const roundedMs = Math.round(milliseconds)
  if (roundedMs < 1000) return `${roundedMs} ms`
  if (roundedMs < 60000) return `${Math.floor(roundedMs / 10) / 100} 秒`
  return formatDuration(roundedMs / 1000)
}
