import { describe, expect, it } from 'vitest'
import {
  getScrapeMediaTypeLabel,
  getScrapeMediaTypeTagType,
  getScrapeRenameTypeLabel,
  getScrapeRenameTypeTagType,
  getScrapeStatusLabel,
  getScrapeStatusTagType,
  getScrapeTypeLabel,
} from '@/utils/scrapeOptionLabels'

describe('scrapeOptionLabels', () => {
  it('正确映射媒体类型文案与标签色', () => {
    expect(getScrapeMediaTypeLabel('movie')).toBe('电影')
    expect(getScrapeMediaTypeLabel('tvshow')).toBe('电视剧')
    expect(getScrapeMediaTypeLabel('other')).toBe('其他')
    expect(getScrapeMediaTypeLabel('')).toBe('其他')
    expect(getScrapeMediaTypeLabel('custom')).toBe('custom')

    expect(getScrapeMediaTypeTagType('movie')).toBe('primary')
    expect(getScrapeMediaTypeTagType('tvshow')).toBe('success')
    expect(getScrapeMediaTypeTagType('other')).toBe('info')
  })

  it('正确映射刮削模式与整理方式文案和标签色', () => {
    expect(getScrapeTypeLabel('only_scrape')).toBe('仅刮削')
    expect(getScrapeTypeLabel('scrape_and_rename')).toBe('刮削和整理')
    expect(getScrapeTypeLabel('only_rename')).toBe('仅整理')
    expect(getScrapeTypeLabel('unknown_mode')).toBe('unknown_mode')

    expect(getScrapeRenameTypeLabel('move')).toBe('移动')
    expect(getScrapeRenameTypeLabel('copy')).toBe('复制')
    expect(getScrapeRenameTypeLabel('soft_symlink')).toBe('软链接')
    expect(getScrapeRenameTypeLabel('hard_symlink')).toBe('硬链接')
    expect(getScrapeRenameTypeLabel('same')).toBe('不整理')

    expect(getScrapeRenameTypeTagType('move')).toBe('warning')
    expect(getScrapeRenameTypeTagType('copy')).toBe('primary')
    expect(getScrapeRenameTypeTagType('hard_symlink')).toBe('success')
    expect(getScrapeRenameTypeTagType('soft_symlink')).toBe('info')
    expect(getScrapeRenameTypeTagType('same')).toBe('info')
  })

  it('正确映射刮削记录状态文案与标签色', () => {
    expect(getScrapeStatusLabel('scanned')).toBe('未刮削')
    expect(getScrapeStatusLabel('scraping')).toBe('刮削中')
    expect(getScrapeStatusLabel('scraped')).toBe('已刮削')
    expect(getScrapeStatusLabel('scrape_failed')).toBe('刮削失败')
    expect(getScrapeStatusLabel('renaming')).toBe('整理中')
    expect(getScrapeStatusLabel('renamed')).toBe('已整理')
    expect(getScrapeStatusLabel('rename_failed')).toBe('整理失败')
    expect(getScrapeStatusLabel('rollbacking')).toBe('回滚中')
    expect(getScrapeStatusLabel('unexpected')).toBe('未知')

    expect(getScrapeStatusTagType('scanned')).toBe('info')
    expect(getScrapeStatusTagType('scraped')).toBe('primary')
    expect(getScrapeStatusTagType('renamed')).toBe('success')
    expect(getScrapeStatusTagType('scrape_failed')).toBe('danger')
    expect(getScrapeStatusTagType('rollbacking')).toBe('danger')
    expect(getScrapeStatusTagType('unexpected')).toBe('info')
  })
})
