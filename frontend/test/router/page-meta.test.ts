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
    const home = router.resolve('/')

    expect(home.meta.title).toBe('首页')
    expect(home.meta.page?.title).toBe('控制台')
    expect(home.meta.icon).toBe('House')
    expect(home.meta.page?.icon).toBe('House')
    expect(getPageTitle(home.meta)).toBe('控制台')
  })

  it('业务路由都有可选的页面展示元信息，重定向和登录路由除外', () => {
    for (const route of router.getRoutes()) {
      if (!route.components?.default || route.name === 'login') {
        continue
      }

      expect(route.meta.page, String(route.name)).toBeDefined()
    }
  })

  it('媒体库作为受保护的统一设置菜单接入', () => {
    const fnos = router.resolve('/settings/media-library')
    expect(fnos.name).toBe('settings-media-library')
    expect(fnos.meta).toMatchObject({
      title: '媒体库',
      requiresAuth: true,
      parent: 'settings',
      showInMenu: true,
    })
    expect(fnos.meta.page?.variant).toBe('settings')
    expect(router.resolve('/settings/emby').meta.showInMenu).toBe(false)
  })

  it('外观与主题作为受保护的系统设置子菜单接入', () => {
    const appearance = router.resolve('/settings/appearance')
    expect(appearance.name).toBe('settings-appearance')
    expect(appearance.meta).toMatchObject({
      title: '外观与主题',
      requiresAuth: true,
      parent: 'settings',
      showInMenu: true,
    })
    expect(appearance.meta.page?.variant).toBe('settings')
  })
})
