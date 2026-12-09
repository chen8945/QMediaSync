import { describe, expect, it } from 'vitest'

import router from '@/router'
import { getPageDescription, getPageIcon, getPageTitle, getPageVariant } from '@/router/pageMeta'

describe('页面展示元信息', () => {
  it('优先使用 page.title，空标题回退到 meta.title', () => {
    expect(getPageTitle({ title: '菜单标题', page: { title: '页面标题' } })).toBe('页面标题')
    expect(getPageTitle({ title: '菜单标题', page: { title: '   ' } })).toBe('菜单标题')
    expect(getPageTitle({ title: '菜单标题' })).toBe('菜单标题')
  })

  it('只从 page 元信息读取说明、图标和变体', () => {
    expect(getPageDescription({ title: '页面', page: { description: '说明', icon: 'User' } })).toBe(
      '说明',
    )
    expect(getPageIcon({ title: '页面', page: { icon: 'Film' } })).toBe('Film')
    expect(getPageVariant({ title: '页面' })).toBe('settings')
  })

  it('允许菜单标题、浏览器标题和页面展示标题分层', () => {
    const mounts = router.resolve('/mounts')

    expect(mounts.meta.title).toBe('挂载源')
    expect(mounts.meta.page?.title).toBe('挂载源')
    expect(mounts.meta.icon).toBe('Cloudy')
    expect(mounts.meta.page?.icon).toBe('Cloudy')
    expect(getPageTitle(mounts.meta)).toBe('挂载源')
  })

  it('系统设置作为受保护的新控制台页面接入', () => {
    const settings = router.resolve('/settings/overview')
    expect(settings.name).toBe('console-settings')
    expect(settings.meta).toMatchObject({
      title: '系统设置',
      requiresAuth: true,
      layout: 'console',
    })
    expect(settings.meta.page?.variant).toBe('settings')
  })
})
