import type {
  CustomAssetItem,
  EmbyDownloadStrategy,
  EmbyProxyErrorStrategy,
  EmbyProxyOptions,
} from '@/api/mediaLibrary'
import { EMBY_ADVANCED_LIMITS, PROXY_PORT_RANGE } from '@/constants/validation'

export const MAX_CUSTOM_ASSET_COUNT = EMBY_ADVANCED_LIMITS.maxCustomAssetCount
export const MAX_CUSTOM_ASSET_NAME_LENGTH = EMBY_ADVANCED_LIMITS.maxCustomAssetNameLength
export const MAX_CUSTOM_ASSET_ITEM_BYTES = EMBY_ADVANCED_LIMITS.maxCustomAssetItemBytes
export const MAX_CUSTOM_ASSET_TOTAL_BYTES = EMBY_ADVANCED_LIMITS.maxCustomAssetTotalBytes
export const MAX_PROXY_CACHE_DAYS = EMBY_ADVANCED_LIMITS.maxProxyCacheDays

export const DEFAULT_EMBY_PROXY_OPTIONS: Readonly<EmbyProxyOptions> = {
  insecure_skip_verify: false,
  images_original: false,
  images_quality: EMBY_ADVANCED_LIMITS.imagesQuality.default,
  download_strategy: 'direct',
  proxy_error_strategy: 'origin',
  resort_random_items: true,
  cache_enable: false,
  cache_expired: '1d',
  local_media_root: '/',
}

export const EMBY_DOWNLOAD_STRATEGY_OPTIONS: ReadonlyArray<{
  value: EmbyDownloadStrategy
  label: string
}> = [
  { value: 'direct', label: '直链重定向' },
  { value: 'origin', label: '回源 Emby' },
  { value: '403', label: '禁止下载（403）' },
]

export const EMBY_PROXY_ERROR_STRATEGY_OPTIONS: ReadonlyArray<{
  value: EmbyProxyErrorStrategy
  label: string
}> = [
  { value: 'origin', label: '回源 Emby' },
  { value: 'reject', label: '拒绝请求' },
]

export const EMBY_CACHE_EXPIRED_PRESETS = ['12h', '24h', '1d', '7d'] as const

const textEncoder = new TextEncoder()

export const getUtf8ByteLength = (value: string): number => textEncoder.encode(value).length

export const normalizeEmbyProxyOptions = (
  raw?: Partial<EmbyProxyOptions> | null,
): EmbyProxyOptions => ({
  insecure_skip_verify: Boolean(
    raw?.insecure_skip_verify ?? DEFAULT_EMBY_PROXY_OPTIONS.insecure_skip_verify,
  ),
  images_original: Boolean(raw?.images_original ?? DEFAULT_EMBY_PROXY_OPTIONS.images_original),
  images_quality:
    typeof raw?.images_quality === 'number' &&
    Number.isFinite(raw.images_quality) &&
    raw.images_quality > 0
      ? Math.round(raw.images_quality)
      : DEFAULT_EMBY_PROXY_OPTIONS.images_quality,
  download_strategy:
    raw?.download_strategy === 'direct' ||
    raw?.download_strategy === 'origin' ||
    raw?.download_strategy === '403'
      ? raw.download_strategy
      : DEFAULT_EMBY_PROXY_OPTIONS.download_strategy,
  proxy_error_strategy:
    raw?.proxy_error_strategy === 'origin' || raw?.proxy_error_strategy === 'reject'
      ? raw.proxy_error_strategy
      : DEFAULT_EMBY_PROXY_OPTIONS.proxy_error_strategy,
  resort_random_items: Boolean(
    raw?.resort_random_items ?? DEFAULT_EMBY_PROXY_OPTIONS.resort_random_items,
  ),
  cache_enable: Boolean(raw?.cache_enable ?? DEFAULT_EMBY_PROXY_OPTIONS.cache_enable),
  cache_expired:
    typeof raw?.cache_expired === 'string' && raw.cache_expired.trim() !== ''
      ? raw.cache_expired.trim()
      : DEFAULT_EMBY_PROXY_OPTIONS.cache_expired,
  local_media_root:
    typeof raw?.local_media_root === 'string' && raw.local_media_root.trim() !== ''
      ? raw.local_media_root.trim()
      : DEFAULT_EMBY_PROXY_OPTIONS.local_media_root,
})

export const isValidEmbyCacheDuration = (raw: string): boolean => {
  const trimmed = raw.trim()
  const match = /^([1-9]\d*)([smhd])$/.exec(trimmed)
  if (!match) return false
  const value = Number(match[1])
  if (!Number.isSafeInteger(value) || value <= 0) return false
  switch (match[2]) {
    case 's':
      return value <= MAX_PROXY_CACHE_DAYS * 86400
    case 'm':
      return value <= MAX_PROXY_CACHE_DAYS * 1440
    case 'h':
      return value <= MAX_PROXY_CACHE_DAYS * 24
    case 'd':
      return value <= MAX_PROXY_CACHE_DAYS
    default:
      return false
  }
}

export const validateEmbyProxyOptions = (opts: EmbyProxyOptions): string | null => {
  if (
    typeof opts.images_quality !== 'number' ||
    !Number.isInteger(opts.images_quality) ||
    opts.images_quality < EMBY_ADVANCED_LIMITS.imagesQuality.min ||
    opts.images_quality > EMBY_ADVANCED_LIMITS.imagesQuality.max
  ) {
    return `图片质量必须是 ${EMBY_ADVANCED_LIMITS.imagesQuality.min} 到 ${EMBY_ADVANCED_LIMITS.imagesQuality.max} 之间的整数`
  }
  if (!['direct', 'origin', '403'].includes(opts.download_strategy)) {
    return '请选择有效的下载请求策略'
  }
  if (!['origin', 'reject'].includes(opts.proxy_error_strategy)) {
    return '请选择有效的代理异常处理策略'
  }
  if (!isValidEmbyCacheDuration(opts.cache_expired)) {
    return `缓存有效时长格式无效，仅支持正整数加 s / m / h / d 单位（最长 ${MAX_PROXY_CACHE_DAYS} 天），如 12h、1d、7d`
  }
  return null
}

export const validateCustomAssetItem = (item: CustomAssetItem): string | null => {
  const name = item.name.trim()
  if (!name) {
    return '自定义资源名称不能为空'
  }
  if (Array.from(name).length > MAX_CUSTOM_ASSET_NAME_LENGTH) {
    return `自定义资源名称长度不能超过 ${MAX_CUSTOM_ASSET_NAME_LENGTH} 个字符`
  }
  if (item.kind !== 'inline' && item.kind !== 'url') {
    return '请选择有效的加载方式'
  }
  if (item.asset_type !== 'js' && item.asset_type !== 'css') {
    return '请选择有效的资源格式'
  }
  const trimmedContent = item.content.trim()
  if (!trimmedContent) {
    return item.kind === 'url' ? '请输入外部资源链接' : '请输入自定义代码内容'
  }
  if (getUtf8ByteLength(item.content) > MAX_CUSTOM_ASSET_ITEM_BYTES) {
    return `单个自定义资源内容不能超过 ${MAX_CUSTOM_ASSET_ITEM_BYTES / 1024} KiB`
  }
  if (item.kind === 'url') {
    if (/\s/.test(trimmedContent)) {
      return '外部链接不能包含空白字符'
    }
    const schemeMatch = /^([a-z][a-z\d+.-]*):\/\//i.exec(trimmedContent)
    if (!schemeMatch || !['http', 'https'].includes(schemeMatch[1]!.toLowerCase())) {
      return '外部链接类型的自定义资源必须是有效的 http:// 或 https:// URL'
    }
    try {
      const parsed = new URL(trimmedContent)
      if (!parsed.hostname) {
        return '外部链接类型的自定义资源必须是有效的 http:// 或 https:// URL'
      }
      if (parsed.port) {
        const port = Number(parsed.port)
        if (!Number.isInteger(port) || port < PROXY_PORT_RANGE.min || port > PROXY_PORT_RANGE.max) {
          return `外部链接端口必须在 ${PROXY_PORT_RANGE.min}-${PROXY_PORT_RANGE.max} 之间`
        }
      }
    } catch {
      return '外部链接类型的自定义资源必须是有效的 http:// 或 https:// URL'
    }
  }
  return null
}

export const validateCustomAssets = (items: readonly CustomAssetItem[]): string | null => {
  if (items.length > MAX_CUSTOM_ASSET_COUNT) {
    return `自定义资源数量不能超过 ${MAX_CUSTOM_ASSET_COUNT} 项`
  }
  let totalBytes = 0
  for (let index = 0; index < items.length; index += 1) {
    const item = items[index]!
    const itemError = validateCustomAssetItem(item)
    if (itemError) {
      return `第 ${index + 1} 项自定义资源无效：${itemError}`
    }
    totalBytes += getUtf8ByteLength(item.content)
    if (totalBytes > MAX_CUSTOM_ASSET_TOTAL_BYTES) {
      return `自定义资源总大小不能超过 ${MAX_CUSTOM_ASSET_TOTAL_BYTES / (1024 * 1024)} MiB`
    }
  }
  return null
}
