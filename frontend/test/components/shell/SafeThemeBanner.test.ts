// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElMessage } from 'element-plus'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h, nextTick, onMounted } from 'vue'

import App from '@/App.vue'
import SafeThemeBanner from '@/components/shell/SafeThemeBanner.vue'
import { httpKey } from '@/http/client'
import appRouter from '@/router'
import {
  APPEARANCE_STORAGE_KEY,
  CUSTOM_CSS_STORAGE_KEY,
  USER_CUSTOM_CSS_STYLE_ID,
  initAppearance,
  resetAppearanceForTests,
} from '@/theme/appearance'
import AppAppearanceSettings from '@/views/settings/tabs/AppAppearanceSettings.vue'
import AppSystemOperationsSettings from '@/views/settings/AppSystemOperationsSettings.vue'

const setLocationUrl = (url: string) => {
  window.history.replaceState(null, '', url)
}

const seedCustomCss = (css: string) => {
  localStorage.setItem(
    APPEARANCE_STORAGE_KEY,
    JSON.stringify({
      version: 1,
      theme: 'dark',
      customCssEnabled: true,
    }),
  )
  localStorage.setItem(CUSTOM_CSS_STORAGE_KEY, css)
}

describe('SafeThemeBanner', () => {
  beforeEach(() => {
    localStorage.clear()
    setLocationUrl('/')
    resetAppearanceForTests()
  })

  afterEach(() => {
    vi.restoreAllMocks()
    resetAppearanceForTests()
    localStorage.clear()
    setLocationUrl('/')
  })

  it('非安全模式下不渲染逃生条', () => {
    initAppearance()
    const wrapper = mount(SafeThemeBanner)
    expect(wrapper.find('[role="region"][aria-label="外观安全模式"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('安全模式下展示逃生条，点击「清空并恢复」后清空自定义 CSS 并隐藏', async () => {
    seedCustomCss('* { visibility: hidden !important; }')
    setLocationUrl('/?safe_theme=1')
    initAppearance()

    const wrapper = mount(SafeThemeBanner)
    const banner = wrapper.get('[role="region"][aria-label="外观安全模式"]')
    expect(banner.text()).toContain('安全模式（?safe_theme=1）')

    const clearBtn = banner.findAll('button').find((btn) => btn.text().trim() === '清空并恢复')
    expect(clearBtn).toBeDefined()
    await clearBtn!.trigger('click')
    await nextTick()

    expect(wrapper.find('[role="region"][aria-label="外观安全模式"]').exists()).toBe(false)
    expect(window.location.search).toBe('')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()
    const saved = JSON.parse(localStorage.getItem(APPEARANCE_STORAGE_KEY) || '{}')
    expect(saved.customCss).toBeUndefined()
    expect(saved.customCssEnabled).toBe(false)
    expect(localStorage.getItem(CUSTOM_CSS_STORAGE_KEY)).toBeNull()
    wrapper.unmount()
  })

  it('安全模式下点击「退出安全模式」后恢复自定义 CSS 并隐藏', async () => {
    const customCss = '.qms-card { --qms-brand: #5856d6; }'
    seedCustomCss(customCss)
    setLocationUrl('/?safe_theme=1')
    initAppearance()

    const wrapper = mount(SafeThemeBanner)
    const banner = wrapper.get('[role="region"][aria-label="外观安全模式"]')
    const exitBtn = banner.findAll('button').find((btn) => btn.text().trim() === '退出安全模式')
    expect(exitBtn).toBeDefined()
    await exitBtn!.trigger('click')
    await nextTick()

    expect(wrapper.find('[role="region"][aria-label="外观安全模式"]').exists()).toBe(false)
    expect(window.location.search).toBe('')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(customCss)
    wrapper.unmount()
  })

  it('App 挂载时在 ?safe_theme=1 下展示安全模式逃生条', async () => {
    seedCustomCss('.qms-card { border-radius: 12px; }')
    setLocationUrl('/?safe_theme=1')
    initAppearance()

    const router = createRouter({
      history: createMemoryHistory(),
      routes: appRouter.getRoutes().map((route) => ({
        path: route.path,
        name: route.name,
        meta: route.meta,
        component: { template: '<div />' },
      })),
    })
    await router.push('/')
    await router.isReady()

    const wrapper = mount(App, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: {
          [httpKey]: {},
        },
        stubs: {
          RouterView: { template: '<div />' },
          ElDialog: { template: '<div />' },
        },
      },
    })

    const banner = wrapper.get('[role="region"][aria-label="外观安全模式"]')
    const exitBtn = banner.findAll('button').find((btn) => btn.text().trim() === '退出安全模式')
    await exitBtn!.trigger('click')
    await nextTick()
    expect(wrapper.find('[role="region"][aria-label="外观安全模式"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each(['清空并恢复', '退出安全模式'] as const)(
    '挂载在 Vue Router 中点击「%s」会同步清理 route.query.safe_theme 并保留其他参数与 hash，切换标签不再复活',
    async (buttonLabel) => {
      seedCustomCss('html[data-theme] { --qms-brand: #5856d6; }')
      setLocationUrl('/#/settings/media-library?tab=1&safe_theme=1#jellyfin')
      initAppearance()

      const router = createRouter({
        history: createMemoryHistory(),
        routes: [
          {
            path: '/settings/media-library',
            name: 'settings-media-library',
            component: { template: '<div />' },
          },
        ],
      })
      await router.push('/settings/media-library?tab=1&safe_theme=1#jellyfin')
      await router.isReady()

      const wrapper = mount(SafeThemeBanner, {
        global: { plugins: [router] },
      })

      const banner = wrapper.get('[role="region"][aria-label="外观安全模式"]')
      const targetBtn = banner.findAll('button').find((btn) => btn.text().trim() === buttonLabel)
      expect(targetBtn).toBeDefined()

      await targetBtn!.trigger('click')
      await flushPromises()

      expect(wrapper.find('[role="region"][aria-label="外观安全模式"]').exists()).toBe(false)
      expect(window.location.hash).toBe('#/settings/media-library?tab=1#jellyfin')
      expect(router.currentRoute.value.query).toEqual({ tab: '1' })
      expect(router.currentRoute.value.hash).toBe('#jellyfin')

      // 模拟 AppMediaLibrarySettings 切换标签：沿用当前 route.query，不应复活 safe_theme
      await router.replace({
        path: router.currentRoute.value.path,
        query: router.currentRoute.value.query,
        hash: '#fnos',
      })
      await flushPromises()
      expect(router.currentRoute.value.query.safe_theme).toBeUndefined()
      expect(router.currentRoute.value.query).toEqual({ tab: '1' })
      expect(router.currentRoute.value.hash).toBe('#fnos')
      wrapper.unmount()
    },
  )

  it('在 App 中退出安全模式清理 route.query.safe_theme 不重建非缓存设置页并保留草稿，动态路径参数切换仍正常重建', async () => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    seedCustomCss('html[data-theme] { --qms-brand: #5856d6; }')
    setLocationUrl('/#/settings/appearance?tab=1&safe_theme=1')
    initAppearance()

    let editMountCount = 0
    const EditStub = defineComponent({
      name: 'SyncDirectoryEditStub',
      setup() {
        onMounted(() => {
          editMountCount += 1
        })
        return () => h('div', { 'data-testid': 'edit-stub' }, `mounts:${editMountCount}`)
      },
    })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/appearance',
          name: 'settings-appearance',
          component: AppAppearanceSettings,
          meta: { title: '外观与主题', requiresAuth: true },
        },
        {
          path: '/sync-directory/edit/:id',
          name: 'sync-directory-edit',
          component: EditStub,
          meta: { title: '编辑同步目录', requiresAuth: true },
        },
      ],
    })
    await router.push('/settings/appearance?tab=1&safe_theme=1')
    await router.isReady()

    const wrapper = mount(App, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: { [httpKey]: {} },
        stubs: {
          AppSidebar: { template: '<aside />' },
          AppMobileHeader: { template: '<header />' },
          RealtimeStatusBanner: { template: '<div />' },
          DirectoryOperations: { template: '<div />' },
          ElDialog: { template: '<div />' },
        },
      },
    })
    await flushPromises()

    // 在非缓存的 AppAppearanceSettings 输入未应用草稿，点击页内「退出安全模式」
    const textarea = wrapper.get('textarea')
    const unsavedDraft = '.qms-card { padding: 20px; }'
    await textarea.setValue(unsavedDraft)

    const safeModeCard = wrapper.get('.safe-mode-card')
    const exitBtn = safeModeCard
      .findAll('button')
      .find((btn) => btn.text().trim() === '退出安全模式')
    expect(exitBtn).toBeDefined()
    await exitBtn!.trigger('click')
    await flushPromises()

    expect(wrapper.find('[role="region"][aria-label="外观安全模式"]').exists()).toBe(false)
    expect(router.currentRoute.value.query).toEqual({ tab: '1' })
    expect((wrapper.get('textarea').element as HTMLTextAreaElement).value).toBe(unsavedDraft)

    // 先放弃未保存草稿，再验证动态路径参数切换仍按 routeView.path 重建页面实例
    const discardBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '放弃更改')
    expect(discardBtn).toBeDefined()
    await discardBtn!.trigger('click')
    await flushPromises()

    await router.push('/sync-directory/edit/1')
    await flushPromises()
    expect(editMountCount).toBe(1)

    await router.push('/sync-directory/edit/2')
    await flushPromises()
    expect(editMountCount).toBe(2)

    wrapper.unmount()
  })

  it('在系统运维 #appearance 标签下退出安全模式不重建容器且保留 #appearance 与其他 query', async () => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    seedCustomCss('html[data-theme] { --qms-brand: #5856d6; }')
    setLocationUrl('/#/settings/operations?tab=1&safe_theme=1#appearance')
    initAppearance()

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/operations',
          name: 'settings-operations',
          component: AppSystemOperationsSettings,
          meta: { title: '系统运维', requiresAuth: true },
        },
      ],
    })
    await router.push('/settings/operations?tab=1&safe_theme=1#appearance')
    await router.isReady()

    const wrapper = mount(App, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: { [httpKey]: {} },
        stubs: {
          AppSidebar: { template: '<aside />' },
          AppMobileHeader: { template: '<header />' },
          RealtimeStatusBanner: { template: '<div />' },
          DirectoryOperations: { template: '<div />' },
          ElDialog: { template: '<div />' },
        },
      },
    })
    await flushPromises()

    const textarea = wrapper.get('textarea')
    const unsavedDraft = '.qms-card { padding: 24px; }'
    await textarea.setValue(unsavedDraft)

    const safeModeCard = wrapper.get('.safe-mode-card')
    const exitBtn = safeModeCard
      .findAll('button')
      .find((btn) => btn.text().trim() === '退出安全模式')
    expect(exitBtn).toBeDefined()
    await exitBtn!.trigger('click')
    await flushPromises()

    expect(wrapper.find('[role="region"][aria-label="外观安全模式"]').exists()).toBe(false)
    expect(router.currentRoute.value.query).toEqual({ tab: '1' })
    expect(router.currentRoute.value.hash).toBe('#appearance')
    expect((wrapper.get('textarea').element as HTMLTextAreaElement).value).toBe(unsavedDraft)

    wrapper.unmount()
  })
})
