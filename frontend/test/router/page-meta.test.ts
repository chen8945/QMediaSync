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

  it('收敛后的系统设置、刮削设置与目录监控作为受保护菜单接入，旧路径隐藏于菜单外', () => {
    const operations = router.resolve('/settings/operations')
    expect(operations.name).toBe('settings-operations')
    expect(operations.meta).toMatchObject({
      title: '系统运维',
      requiresAuth: true,
      parent: 'settings',
      showInMenu: true,
    })
    expect(operations.meta.page?.variant).toBe('settings')

    const accountSecurity = router.resolve('/settings/account-security')
    expect(accountSecurity.name).toBe('settings-account-security')
    expect(accountSecurity.meta).toMatchObject({
      title: '账号与安全',
      requiresAuth: true,
      parent: 'settings',
      showInMenu: true,
    })

    const transferProviders = router.resolve('/settings/transfer-providers')
    expect(transferProviders.name).toBe('settings-transfer-providers')
    expect(transferProviders.meta).toMatchObject({
      title: '并发与限流',
      requiresAuth: true,
      parent: 'settings',
      showInMenu: true,
    })

    const updateRoute = router.resolve('/settings/update')
    expect(updateRoute.name).toBe('settings-update')
    expect(updateRoute.meta).toMatchObject({
      title: '版本更新',
      requiresAuth: true,
      parent: 'settings',
      icon: 'Refresh',
      showInMenu: true,
    })
    expect(updateRoute.meta.page?.variant).toBe('management')
    expect(updateRoute.meta.page?.icon).toBe('Refresh')

    const scrapeSettings = router.resolve('/settings/scrape')
    expect(scrapeSettings.name).toBe('settings-scrape')
    expect(scrapeSettings.meta).toMatchObject({
      title: '刮削设置',
      requiresAuth: true,
      parent: 'scrape',
      showInMenu: true,
    })

    const directoryUploads = router.resolve('/directory-uploads')
    expect(directoryUploads.name).toBe('directory-uploads')
    expect(directoryUploads.meta).toMatchObject({
      title: '目录监控',
      requiresAuth: true,
      parent: 'sync',
      showInMenu: true,
    })

    for (const legacyPath of [
      '/settings/appearance',
      '/settings/proxy',
      '/settings/log',
      '/settings/user',
      '/settings/sessions',
      '/settings/api-keys',
      '/settings/threads',
      '/settings/tmdb',
      '/settings/ai',
    ]) {
      expect(router.resolve(legacyPath).meta.showInMenu, legacyPath).toBe(false)
    }
  })
})
