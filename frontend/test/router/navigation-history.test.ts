// @vitest-environment happy-dom
import { ElNotification } from 'element-plus'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, describe, expect, it, vi } from 'vitest'

import router from '@/router'
import { useAuthStore } from '@/stores/auth'
import { closeSettingsNotification, notifySettingsFeedback } from '@/utils/settingsFeedback'
import { hasAppBackHistory, navigateBackOrReplace } from '../../src/utils/navigation'

describe('router history behavior', () => {
  afterEach(() => {
    closeSettingsNotification()
    vi.restoreAllMocks()
  })

  it('导航完成后再更新页面标题，取消导航不污染当前标题', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })

    await router.push('/')
    await router.isReady()

    document.title = '初始标题'
    let titleDuringBeforeEach = ''
    const removeObserver = router.beforeEach(() => {
      titleDuringBeforeEach = document.title
      return true
    })

    try {
      await router.push('/sync-records')
    } finally {
      removeObserver()
    }

    expect(titleDuringBeforeEach).toBe('初始标题')
    expect(document.title).toBe('同步记录 - QMediaSync')

    const removeBlocker = router.beforeEach(() => false)
    try {
      await router.push('/settings/update')
    } finally {
      removeBlocker()
    }

    expect(router.currentRoute.value.path).toBe('/sync-records')
    expect(document.title).toBe('同步记录 - QMediaSync')
  })

  it('有应用内上一页时回退，没有上一页时替换到兜底路由', async () => {
    const mockRouter = {
      back: vi.fn(),
      replace: vi.fn().mockResolvedValue(undefined),
    }
    const fallback = { name: 'sync-records' }

    expect(hasAppBackHistory({ back: '/sync-records' })).toBe(true)
    expect(hasAppBackHistory({ back: null })).toBe(false)
    expect(hasAppBackHistory({})).toBe(false)

    await navigateBackOrReplace(mockRouter, fallback, {
      historyState: { back: '/sync-records' },
    })
    expect(mockRouter.back).toHaveBeenCalledTimes(1)
    expect(mockRouter.replace).not.toHaveBeenCalled()

    mockRouter.back.mockClear()

    await navigateBackOrReplace(mockRouter, fallback, {
      historyState: { back: null },
    })
    expect(mockRouter.back).not.toHaveBeenCalled()
    expect(mockRouter.replace).toHaveBeenCalledWith(fallback)
  })

  it('业务路由注册同步路由壳，导航不等待动态导入', () => {
    const pageRoutes = router.getRoutes().filter((route) => route.components?.default)

    expect(pageRoutes.length).toBeGreaterThan(0)
    for (const route of pageRoutes) {
      expect(typeof route.components?.default, String(route.name)).toBe('object')
    }
  })

  it('路由切换完成后自动清理未关闭的设置浮动通知，被取消的导航保留原通知', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })

    await router.push('/settings/proxy')
    await router.isReady()

    const closeMock = vi.fn()
    vi.spyOn(ElNotification, 'error').mockReturnValue({ close: closeMock })
    notifySettingsFeedback(
      { title: '保存失败', type: 'error', description: '持久化错误通知' },
      { scope: 'proxy-settings' },
    )

    const removeBlocker = router.beforeEach(() => false)
    try {
      await router.push('/accounts')
    } finally {
      removeBlocker()
    }
    expect(closeMock).not.toHaveBeenCalled()

    await router.push('/accounts')
    expect(closeMock).toHaveBeenCalledTimes(1)
  })
})
