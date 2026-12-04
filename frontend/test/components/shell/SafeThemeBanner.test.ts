// @vitest-environment happy-dom
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { nextTick } from 'vue'

import App from '@/App.vue'
import SafeThemeBanner from '@/components/shell/SafeThemeBanner.vue'
import { httpKey } from '@/http/client'
import appRouter from '@/router'
import {
  APPEARANCE_STORAGE_KEY,
  USER_CUSTOM_CSS_STYLE_ID,
  initAppearance,
  resetAppearanceForTests,
} from '@/theme/appearance'

const setLocationUrl = (url: string) => {
  window.history.replaceState(null, '', url)
}

const seedCustomCss = (css: string) => {
  localStorage.setItem(
    APPEARANCE_STORAGE_KEY,
    JSON.stringify({
      version: 1,
      theme: 'dark',
      customCss: css,
      customCssEnabled: true,
    }),
  )
}

describe('SafeThemeBanner', () => {
  beforeEach(() => {
    localStorage.clear()
    setLocationUrl('/')
    resetAppearanceForTests()
  })

  afterEach(() => {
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
    expect(saved.customCss).toBe('')
    expect(saved.customCssEnabled).toBe(false)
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
})
