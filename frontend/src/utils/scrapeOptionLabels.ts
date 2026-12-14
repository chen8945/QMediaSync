// 刮削目录与刮削记录共用的媒体类型、刮削模式、整理方式与状态展示映射。

export type ScrapeTagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

const SCRAPE_MEDIA_TYPE_LABELS: Record<string, string> = {
  movie: '电影',
  tvshow: '电视剧',
  other: '其他',
}

const SCRAPE_MEDIA_TYPE_TAG_TYPES: Record<string, ScrapeTagType> = {
  movie: 'primary',
  tvshow: 'success',
}

const SCRAPE_TYPE_LABELS: Record<string, string> = {
  only_scrape: '仅刮削',
  scrape_and_rename: '刮削和整理',
  only_rename: '仅整理',
}

const SCRAPE_RENAME_TYPE_LABELS: Record<string, string> = {
  move: '移动',
  copy: '复制',
  soft_symlink: '软链接',
  hard_symlink: '硬链接',
  same: '不整理',
}

const SCRAPE_RENAME_TYPE_TAG_TYPES: Record<string, ScrapeTagType> = {
  move: 'warning',
  copy: 'primary',
  hard_symlink: 'success',
  soft_symlink: 'info',
}

const SCRAPE_STATUS_LABELS: Record<string, string> = {
  scanned: '未刮削',
  scraping: '刮削中',
  scraped: '已刮削',
  scrape_failed: '刮削失败',
  renaming: '整理中',
  renamed: '已整理',
  rename_failed: '整理失败',
  rollbacking: '回滚中',
}

const SCRAPE_STATUS_TAG_TYPES: Record<string, ScrapeTagType> = {
  scanned: 'info',
  scraping: 'info',
  scraped: 'primary',
  scrape_failed: 'danger',
  renaming: 'primary',
  renamed: 'success',
  rename_failed: 'danger',
  rollbacking: 'danger',
}

export function getScrapeMediaTypeLabel(mediaType: string): string {
  return SCRAPE_MEDIA_TYPE_LABELS[mediaType] ?? (mediaType || '其他')
}

export function getScrapeMediaTypeTagType(mediaType: string): ScrapeTagType {
  return SCRAPE_MEDIA_TYPE_TAG_TYPES[mediaType] ?? 'info'
}

export function getScrapeTypeLabel(scrapeType: string): string {
  return SCRAPE_TYPE_LABELS[scrapeType] ?? scrapeType
}

export function getScrapeRenameTypeLabel(renameType: string): string {
  return SCRAPE_RENAME_TYPE_LABELS[renameType] ?? (renameType || '其他')
}

export function getScrapeRenameTypeTagType(renameType: string): ScrapeTagType {
  return SCRAPE_RENAME_TYPE_TAG_TYPES[renameType] ?? 'info'
}

export function getScrapeStatusLabel(status: string): string {
  return SCRAPE_STATUS_LABELS[status] ?? '未知'
}

export function getScrapeStatusTagType(status: string): ScrapeTagType {
  return SCRAPE_STATUS_TAG_TYPES[status] ?? 'info'
}
