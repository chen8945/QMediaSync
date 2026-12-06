// 刮削目录与刮削记录共用的媒体类型与整理方式展示文案映射。

const SCRAPE_MEDIA_TYPE_LABELS: Record<string, string> = {
  movie: '电影',
  tvshow: '电视剧',
  other: '其他',
}

const SCRAPE_RENAME_TYPE_LABELS: Record<string, string> = {
  move: '移动',
  copy: '复制',
  soft_symlink: '软链接',
  hard_symlink: '硬链接',
  same: '不整理',
}

export function getScrapeMediaTypeLabel(mediaType: string): string {
  return SCRAPE_MEDIA_TYPE_LABELS[mediaType] ?? (mediaType || '其他')
}

export function getScrapeRenameTypeLabel(renameType: string): string {
  return SCRAPE_RENAME_TYPE_LABELS[renameType] ?? (renameType || '其他')
}
