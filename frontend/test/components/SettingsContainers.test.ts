// @vitest-environment happy-dom
import axios from 'axios'
import { createMemoryHistory, createRouter } from 'vue-router'
import { createPinia } from 'pinia'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { httpKey } from '@/http/client'
import AppAccountSecuritySettings from '@/views/settings/AppAccountSecuritySettings.vue'
import AppSystemOperationsSettings from '@/views/settings/AppSystemOperationsSettings.vue'
import AppScrapeSettings from '@/views/scrape/AppScrapeSettings.vue'

enableAutoUnmount(afterEach)

const createStubHttp = () =>
  axios.create({
    adapter: vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: { status: 200, data: null },
    })),
  })

describe('收敛后的设置标签容器（单 h1、懒挂载、hash 与 query 保留）', () => {
  it('账号与安全容器支持 #security/#sessions/#api-keys/#access 切换并保持单一 h1', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/account-security',
          name: 'settings-account-security',
          component: AppAccountSecuritySettings,
          meta: { title: '账号与安全', requiresAuth: true },
        },
      ],
    })
    await router.push('/settings/account-security?keep=1#unknown')
    await router.isReady()

    const wrapper = mount(AppAccountSecuritySettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: createStubHttp() },
        stubs: {
          AppUserSettings: { template: '<div data-panel="security" />' },
          LoginSessions: { template: '<div data-panel="sessions" />' },
          AppApiKeys: { template: '<div data-panel="api-keys" />' },
          AppAccessSecuritySettings: { template: '<div data-panel="access" />' },
        },
      },
    })
    await flushPromises()

    expect(wrapper.findAll('h1')).toHaveLength(1)
    expect(wrapper.find('[data-panel="security"]').exists()).toBe(true)
    expect(wrapper.find('[data-panel="sessions"]').exists()).toBe(false)

    for (const [label, hash, panel] of [
      ['登录设备', '#sessions', 'sessions'],
      ['API Key', '#api-keys', 'api-keys'],
      ['访问与代理', '#access', 'access'],
    ] as const) {
      await wrapper
        .findAll('.el-segmented__item')
        .find((item) => item.text() === label)!
        .get('input')
        .setValue(true)
      await flushPromises()
      expect(router.currentRoute.value.hash).toBe(hash)
      expect(router.currentRoute.value.query).toEqual({ keep: '1' })
      expect(wrapper.find(`[data-panel="${panel}"]`).exists()).toBe(true)
      expect(wrapper.findAll('h1')).toHaveLength(1)
      const panels = wrapper.findAll('.settings-tab-panel')
      const visiblePanels = panels.filter(
        (item) => (item.element as HTMLElement).style.display !== 'none',
      )
      expect(visiblePanels).toHaveLength(1)
      expect(visiblePanels[0]!.find(`[data-panel="${panel}"]`).exists()).toBe(true)
    }
  })

  it('账号与安全访问含弹窗的 API Key 标签并切回其他标签后，仅当前面板可见且旧面板 display: none', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/account-security',
          name: 'settings-account-security',
          component: AppAccountSecuritySettings,
          meta: { title: '账号与安全', requiresAuth: true },
        },
      ],
    })
    await router.push('/settings/account-security#api-keys')
    await router.isReady()

    const http = axios.create({
      adapter: vi.fn(async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: config.url?.endsWith('/api-keys') ? [] : null },
      })),
    })

    const wrapper = mount(AppAccountSecuritySettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: http },
        stubs: {
          AppUserSettings: { template: '<div data-panel="security" />' },
          LoginSessions: { template: '<div data-panel="sessions" />' },
          AppAccessSecuritySettings: { template: '<div data-panel="access" />' },
        },
      },
    })
    await flushPromises()

    expect(wrapper.find('.api-keys-container').exists()).toBe(true)
    const apiKeysPanel = wrapper.get('.settings-tab-panel')
    expect((apiKeysPanel.element as HTMLElement).style.display).not.toBe('none')

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '密码与验证')!
      .get('input')
      .setValue(true)
    await flushPromises()

    const panels = wrapper.findAll('.settings-tab-panel')
    expect(panels).toHaveLength(2)
    const visiblePanels = panels.filter(
      (item) => (item.element as HTMLElement).style.display !== 'none',
    )
    expect(visiblePanels).toHaveLength(1)
    expect(visiblePanels[0]!.find('[data-panel="security"]').exists()).toBe(true)
    const hiddenApiKeysPanel = panels.find((item) => item.find('.api-keys-container').exists())!
    expect((hiddenApiKeysPanel.element as HTMLElement).style.display).toBe('none')
  })

  it('系统运维容器支持 #network/#log/#appearance/#advanced 切换并保留 ?safe_theme=1，#update 重定向至 /settings/update', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/operations',
          name: 'settings-operations',
          component: AppSystemOperationsSettings,
          meta: { title: '系统运维', requiresAuth: true },
        },
        {
          path: '/settings/update',
          name: 'settings-update',
          component: { template: '<div data-page="update" />' },
          meta: { title: '版本更新', requiresAuth: true },
        },
      ],
    })
    await router.push('/settings/operations?safe_theme=1#appearance')
    await router.isReady()

    const wrapper = mount(AppSystemOperationsSettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: createStubHttp() },
        stubs: {
          AppNetworkSettings: { template: '<div data-panel="network" />' },
          AppLogSettings: { template: '<div data-panel="log" />' },
          AppAppearanceSettings: { template: '<div data-panel="appearance" />' },
          AppAdvancedSettings: { template: '<div data-panel="advanced" />' },
        },
      },
    })
    await flushPromises()

    expect(wrapper.findAll('h1')).toHaveLength(1)
    expect(wrapper.findAll('.el-segmented__item').map((item) => item.text())).toEqual([
      '网络代理',
      '日志设置',
      '外观主题',
      '高级参数',
    ])
    expect(wrapper.find('[data-panel="appearance"]').exists()).toBe(true)
    expect(wrapper.find('[data-panel="network"]').exists()).toBe(false)

    for (const [label, hash, panel] of [
      ['网络代理', '#network', 'network'],
      ['日志设置', '#log', 'log'],
      ['高级参数', '#advanced', 'advanced'],
    ] as const) {
      await wrapper
        .findAll('.el-segmented__item')
        .find((item) => item.text() === label)!
        .get('input')
        .setValue(true)
      await flushPromises()
      expect(router.currentRoute.value.hash).toBe(hash)
      expect(router.currentRoute.value.query).toEqual({ safe_theme: '1' })
      expect(wrapper.find(`[data-panel="${panel}"]`).exists()).toBe(true)
      expect(wrapper.findAll('h1')).toHaveLength(1)
      const panels = wrapper.findAll('.settings-tab-panel')
      const visiblePanels = panels.filter(
        (item) => (item.element as HTMLElement).style.display !== 'none',
      )
      expect(visiblePanels).toHaveLength(1)
      expect(visiblePanels[0]!.find(`[data-panel="${panel}"]`).exists()).toBe(true)
    }

    await router.replace('/settings/operations?safe_theme=1#update')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/settings/update')
    expect(router.currentRoute.value.query).toEqual({ safe_theme: '1' })
  })

  it('刮削设置容器支持 #tmdb/#ai 切换并保持单一 h1', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/scrape',
          name: 'settings-scrape',
          component: AppScrapeSettings,
          meta: { title: '刮削设置', requiresAuth: true },
        },
      ],
    })
    await router.push('/settings/scrape?keep=2#ai')
    await router.isReady()

    const wrapper = mount(AppScrapeSettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: createStubHttp() },
        stubs: {
          AppTmdbSettings: { template: '<div data-panel="tmdb" />' },
          AppAiSettings: { template: '<div data-panel="ai" />' },
        },
      },
    })
    await flushPromises()

    expect(wrapper.findAll('h1')).toHaveLength(1)
    expect(wrapper.find('[data-panel="ai"]').exists()).toBe(true)
    expect(wrapper.find('[data-panel="tmdb"]').exists()).toBe(false)

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === 'TMDB / 刮削源')!
      .get('input')
      .setValue(true)
    await flushPromises()
    expect(router.currentRoute.value.hash).toBe('#tmdb')
    expect(router.currentRoute.value.query).toEqual({ keep: '2' })
    expect(wrapper.find('[data-panel="tmdb"]').exists()).toBe(true)
    expect(wrapper.findAll('h1')).toHaveLength(1)
  })
})
