import { describe, expect, it } from 'vitest'

import router from '@/router'

describe('控制台路由契约', () => {
  it('所有业务页面都有页面元信息且进入控制台外壳', () => {
    const pages = router
      .getRoutes()
      .filter((route) => route.components?.default && route.name !== 'login')

    expect(pages.length).toBeGreaterThan(10)

    for (const route of pages) {
      expect(route.meta.page, String(route.name)).toBeDefined()
      expect(route.meta.layout, String(route.name)).toBe('console')
    }
  })

  it('后端功能对应的二级页面路径均可解析', () => {
    for (const path of [
      '/accounts',
      '/sync-directories',
      '/sync-records',
      '/scrape-pathes',
      '/scrape-records',
      '/file-manager',
      '/upload-queue',
      '/download-queue',
      '/settings/user',
      '/settings/api-keys',
      '/settings/notification',
      '/settings/media-library',
      '/database/backup/settings',
      '/database/repair',
      '/settings/update',
    ]) {
      expect(router.resolve(path).matched.length, path).toBeGreaterThan(0)
    }
  })
})
