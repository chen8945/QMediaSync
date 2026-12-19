// @vitest-environment happy-dom
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it } from 'vitest'

import router from '@/router'
import { useAuthStore } from '@/stores/auth'

const signIn = () => {
  const authStore = useAuthStore()
  authStore.login({
    user: { id: '1', username: 'tester' },
    csrfToken: 'csrf-token',
  })
  return authStore
}

const signOut = () => {
  const authStore = useAuthStore()
  authStore.clearAuth()
  return authStore
}

describe('旧路径重定向与未知路径兜底', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
  })

  it('旧路径 /proxy 重定向到 /settings/operations#network 并保留 query 与标题', async () => {
    signIn()

    await router.push('/proxy?keep=1')

    expect(router.currentRoute.value.name).toBe('settings-operations')
    expect(router.currentRoute.value.path).toBe('/settings/operations')
    expect(router.currentRoute.value.hash).toBe('#network')
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(document.title).toBe('系统运维 - QMediaSync')
  })

  it('旧路径 /settings/database-repair 重定向到 /database/repair 并更新页面标题', async () => {
    signIn()

    await router.push('/settings/database-repair?keep=1')

    expect(router.currentRoute.value.name).toBe('database-repair')
    expect(router.currentRoute.value.path).toBe('/database/repair')
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(document.title).toBe('数据库修复 - QMediaSync')
  })

  it.each([
    ['emby', 'emby'],
    ['jellyfin', 'jellyfin'],
    ['fnos-proxy', 'fnos'],
  ])('旧媒体库 %s 路径定位 %s 标签并保留 query', async (path, hash) => {
    signIn()
    await router.push(`/settings/${path}?keep=1`)
    expect(router.currentRoute.value.name).toBe('settings-media-library')
    expect(router.currentRoute.value.hash).toBe(`#${hash}`)
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(document.title).toBe('媒体库 - QMediaSync')
  })

  it.each([
    ['user', 'security'],
    ['sessions', 'sessions'],
    ['api-keys', 'api-keys'],
  ])('旧账号安全 %s 路径定位 #%s 标签并保留 query', async (segment, hash) => {
    signIn()
    await router.push(`/settings/${segment}?keep=1`)
    expect(router.currentRoute.value.name).toBe('settings-account-security')
    expect(router.currentRoute.value.path).toBe('/settings/account-security')
    expect(router.currentRoute.value.hash).toBe(`#${hash}`)
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(document.title).toBe('账号与安全 - QMediaSync')
  })

  it.each([
    ['proxy', 'network'],
    ['log', 'log'],
    ['appearance', 'appearance'],
  ])('旧运维 %s 路径定位 #%s 标签并保留 ?safe_theme=1 等 query', async (segment, hash) => {
    signIn()
    await router.push(`/settings/${segment}?safe_theme=1&tab=1`)
    expect(router.currentRoute.value.name).toBe('settings-operations')
    expect(router.currentRoute.value.path).toBe('/settings/operations')
    expect(router.currentRoute.value.hash).toBe(`#${hash}`)
    expect(router.currentRoute.value.query).toEqual({ safe_theme: '1', tab: '1' })
    expect(document.title).toBe('系统运维 - QMediaSync')
  })

  it('正式历史路径 /settings/update 重定向到 /update 并保留 query 与标题', async () => {
    signIn()
    await router.push('/settings/update?keep=1')
    expect(router.currentRoute.value.name).toBe('update')
    expect(router.currentRoute.value.path).toBe('/update')
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(document.title).toBe('版本更新 - QMediaSync')
  })

  it.each([
    ['tmdb', 'tmdb'],
    ['ai', 'ai'],
  ])('旧刮削设置 %s 路径定位 #%s 标签并保留 query', async (segment, hash) => {
    signIn()
    await router.push(`/settings/${segment}?keep=1`)
    expect(router.currentRoute.value.name).toBe('settings-scrape')
    expect(router.currentRoute.value.path).toBe('/settings/scrape')
    expect(router.currentRoute.value.hash).toBe(`#${hash}`)
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(document.title).toBe('刮削设置 - QMediaSync')
  })

  it('旧路径 /settings/threads 与 /scrape-pathes 重定向到规范路径并保留 query', async () => {
    signIn()

    await router.push('/settings/threads?keep=1')
    expect(router.currentRoute.value.name).toBe('settings-transfer-providers')
    expect(router.currentRoute.value.path).toBe('/settings/transfer-providers')
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })

    await router.push('/scrape-pathes?keep=2#list')
    expect(router.currentRoute.value.name).toBe('scrape-paths')
    expect(router.currentRoute.value.path).toBe('/scrape-paths')
    expect(router.currentRoute.value.query).toEqual({ keep: '2' })
    expect(router.currentRoute.value.hash).toBe('#list')
  })

  it('系统设置菜单包含 5 个二级菜单，版本更新作为独立一级菜单且 STRM 同步按既定顺序排列', () => {
    const settingsChildren = router.options.routes
      .filter((route) => route.meta?.parent === 'settings' && route.meta?.showInMenu)
      .map((route) => route.name)
    expect(settingsChildren).toEqual([
      'settings-account-security',
      'settings-media-library',
      'settings-transfer-providers',
      'settings-notification',
      'settings-operations',
    ])

    const topMenus = router.options.routes
      .filter((route) => !route.meta?.parent && route.meta?.showInMenu)
      .map((route) => route.name)
    expect(topMenus.at(-1)).toBe('update')

    const syncChildren = router.options.routes
      .filter((route) => route.meta?.parent === 'sync' && route.meta?.showInMenu)
      .map((route) => route.name)
    expect(syncChildren).toEqual([
      'sync-directories',
      'sync-records',
      'directory-uploads',
      'settings-strm',
    ])
  })

  it('未知路径命中兜底路由，已登录时回到仪表盘而不是空白页', async () => {
    signIn()

    await router.push('/settings/does-not-exist')

    expect(router.currentRoute.value.name).toBe('home')
    expect(router.currentRoute.value.matched.length).toBeGreaterThan(0)
    expect(document.title).toBe('仪表盘 - QMediaSync')
  })

  it('未登录访问未知路径时鉴权守卫仍然生效，不会绕过跳转到登录页', async () => {
    signOut()

    await router.push('/proxy')
    expect(router.currentRoute.value.name).toBe('login')

    await router.push('/totally-unknown/deep/path')
    expect(router.currentRoute.value.name).toBe('login')
  })

  it('兜底路由能解析任意深层未知路径，不会出现无匹配记录', () => {
    const resolved = router.resolve('/unknown/deep/path')

    expect(resolved.matched.length).toBeGreaterThan(0)
  })
})
