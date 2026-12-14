// @vitest-environment happy-dom
import axios from 'axios'
import { createMemoryHistory, createRouter } from 'vue-router'
import { createPinia } from 'pinia'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElNotification } from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { httpKey } from '@/http/client'
import { closeSettingsNotification } from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'
import AppAccountSecuritySettings from '@/views/settings/AppAccountSecuritySettings.vue'
import AppSystemOperationsSettings from '@/views/settings/AppSystemOperationsSettings.vue'
import AppScrapeSettings from '@/views/scrape/AppScrapeSettings.vue'

enableAutoUnmount(afterEach)
afterEach(() => {
  closeSettingsNotification()
  vi.restoreAllMocks()
})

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

    expect(wrapper.find('.qms-settings-tab-shell').exists()).toBe(true)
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

  it('系统运维容器支持 #network/#log/#appearance 切换并保留 ?safe_theme=1，#update 重定向至 /settings/update', async () => {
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
        },
      },
    })
    await flushPromises()

    expect(wrapper.findAll('h1')).toHaveLength(1)
    expect(wrapper.findAll('.el-segmented__item').map((item) => item.text())).toEqual([
      '网络代理',
      '日志设置',
      '外观主题',
    ])
    expect(wrapper.find('[data-panel="appearance"]').exists()).toBe(true)
    expect(wrapper.find('[data-panel="network"]').exists()).toBe(false)

    for (const [label, hash, panel] of [
      ['网络代理', '#network', 'network'],
      ['日志设置', '#log', 'log'],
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

  it('系统运维直接访问 #update 时抑制面板挂载并保留 query 跳转至 /settings/update', async () => {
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
    await router.push('/settings/operations?safe_theme=1#update')
    await router.isReady()

    const networkMounted = vi.fn()
    const wrapper = mount(AppSystemOperationsSettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: createStubHttp() },
        stubs: {
          AppNetworkSettings: {
            mounted: networkMounted,
            template: '<div data-panel="network" />',
          },
          AppLogSettings: { template: '<div data-panel="log" />' },
          AppAppearanceSettings: { template: '<div data-panel="appearance" />' },
        },
      },
    })
    await flushPromises()

    expect(networkMounted).not.toHaveBeenCalled()
    expect(wrapper.find('[data-panel="network"]').exists()).toBe(false)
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

  it('系统运维 v-show 切换标签时关闭旧标签通知并拦截非激活标签的在途保存通知', async () => {
    const closeSpies: Array<ReturnType<typeof vi.fn>> = []
    vi.spyOn(ElNotification, 'success').mockImplementation(() => {
      const close = vi.fn()
      closeSpies.push(close)
      return { close }
    })

    const logData = {
      level: 'info',
      max_size_bytes: 10 * 1024 * 1024,
      max_backups: 15,
      max_age_days: 7,
    }
    const deferredSave = createDeferred<{
      status: number
      data: typeof logData
      message: string
    }>()
    let logSaveCount = 0
    const http = axios.create({
      adapter: vi.fn(async (config) => {
        if (config.url?.endsWith('/setting/log') && config.method === 'get') {
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: { status: 200, data: logData, message: '' },
          }
        }
        if (config.url?.endsWith('/setting/log') && config.method === 'post') {
          logSaveCount += 1
          const body =
            logSaveCount === 1
              ? { status: 200, data: logData, message: '日志设置已保存' }
              : await deferredSave.promise
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: body,
          }
        }
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: null, message: '' },
        }
      }),
    })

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
    await router.push('/settings/operations#log')
    await router.isReady()

    const wrapper = mount(AppSystemOperationsSettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: http },
        stubs: {
          AppNetworkSettings: { template: '<div data-panel="network" />' },
          AppAppearanceSettings: { template: '<div data-panel="appearance" />' },
        },
      },
    })
    await flushPromises()

    const saveButton = () =>
      wrapper.findAll('button').find((btn) => btn.text().trim() === '保存设置')!

    // 1. 在日志标签保存弹出通知，切到外观标签后应自动关闭旧通知
    await saveButton().trigger('click')
    await flushPromises()
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
    expect(closeSpies[0]).not.toHaveBeenCalled()

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '外观主题')!
      .get('input')
      .setValue(true)
    await flushPromises()
    expect(closeSpies[0]).toHaveBeenCalledTimes(1)

    // 2. 切回日志标签发起保存，在途期间切到外观标签，保存返回后不得在外观标签泄漏通知
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '日志设置')!
      .get('input')
      .setValue(true)
    await flushPromises()

    await saveButton().trigger('click')
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '外观主题')!
      .get('input')
      .setValue(true)
    await flushPromises()

    deferredSave.resolve({ status: 200, data: logData, message: '迟到保存成功' })
    await flushPromises()
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
  })

  it('账号与安全容器为嵌入标签传递 active 状态，失活时关闭并拦截在途通知', async () => {
    const closeSpies: Array<ReturnType<typeof vi.fn>> = []
    vi.spyOn(ElNotification, 'success').mockImplementation(() => {
      const close = vi.fn()
      closeSpies.push(close)
      return { close }
    })

    const accessData = {
      trusted_origins: ['https://example.com'],
      trusted_proxies: ['127.0.0.1/8'],
      default_trusted_proxies: ['127.0.0.1/8'],
    }
    const deferredSave = createDeferred<{
      status: number
      data: typeof accessData
      message: string
    }>()
    let saveCount = 0
    const http = axios.create({
      adapter: vi.fn(async (config) => {
        if (config.url?.endsWith('/setting/access-security') && config.method === 'get') {
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: { status: 200, data: accessData, message: '' },
          }
        }
        if (config.url?.endsWith('/setting/access-security') && config.method === 'post') {
          saveCount += 1
          const body =
            saveCount === 1
              ? { status: 200, data: accessData, message: '访问与代理配置已保存' }
              : await deferredSave.promise
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: body,
          }
        }
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: null, message: '' },
        }
      }),
    })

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
    await router.push('/settings/account-security#access')
    await router.isReady()

    const wrapper = mount(AppAccountSecuritySettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: http },
        stubs: {
          AppUserSettings: { template: '<div data-panel="security" />' },
          LoginSessions: { template: '<div data-panel="sessions" />' },
          AppApiKeys: { template: '<div data-panel="api-keys" />' },
        },
      },
    })
    await flushPromises()

    const saveButton = () =>
      wrapper.findAll('button').find((btn) => btn.text().trim() === '保存设置')!

    await saveButton().trigger('click')
    await flushPromises()
    expect(ElNotification.success).toHaveBeenCalledTimes(1)

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '密码与验证')!
      .get('input')
      .setValue(true)
    await flushPromises()
    expect(closeSpies[0]).toHaveBeenCalledTimes(1)

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '访问与代理')!
      .get('input')
      .setValue(true)
    await flushPromises()

    await saveButton().trigger('click')
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '密码与验证')!
      .get('input')
      .setValue(true)
    await flushPromises()

    deferredSave.resolve({ status: 200, data: accessData, message: '迟到保存成功' })
    await flushPromises()
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
  })

  it('账号与安全切走标签期间在途启用两步验证仍完成敏感字段清理与父子状态同步，且不跨标签弹窗', async () => {
    vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))

    let twoFactorEnabled = false
    const deferredEnable = createDeferred<{
      status: number
      data: null
      message: string
    }>()
    const http = axios.create({
      adapter: vi.fn(async (config) => {
        if (config.url?.endsWith('/user/info') && config.method === 'get') {
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: { status: 200, data: { id: 1, username: 'admin' }, message: '' },
          }
        }
        if (config.url?.endsWith('/user/two-factor/status') && config.method === 'get') {
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: { status: 200, data: { enabled: twoFactorEnabled }, message: '' },
          }
        }
        if (config.url?.endsWith('/user/two-factor/setup') && config.method === 'post') {
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: {
              status: 200,
              data: {
                secret: 'SECRETBASE32KEY',
                otpauth_url: 'otpauth://totp/QMediaSync:admin?secret=SECRETBASE32KEY',
              },
              message: '',
            },
          }
        }
        if (config.url?.endsWith('/user/two-factor/enable') && config.method === 'post') {
          const body = await deferredEnable.promise
          twoFactorEnabled = true
          return {
            config,
            status: 200,
            statusText: 'OK',
            headers: {},
            data: body,
          }
        }
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: null, message: '' },
        }
      }),
    })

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
    await router.push('/settings/account-security#security')
    await router.isReady()

    const wrapper = mount(AppAccountSecuritySettings, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: http },
        stubs: {
          LoginSessions: { template: '<div data-panel="sessions" />' },
          AppApiKeys: { template: '<div data-panel="api-keys" />' },
          AppAccessSecuritySettings: { template: '<div data-panel="access" />' },
        },
      },
    })
    await flushPromises()

    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '生成配置')!
      .trigger('click')
    await vi.waitFor(() =>
      expect(wrapper.find('input[aria-label="两步验证密钥"]').exists()).toBe(true),
    )

    const twoFactorBlock = wrapper.get('.two-factor-block')
    expect(
      (twoFactorBlock.get('input[aria-label="两步验证密钥"]').element as HTMLInputElement).value,
    ).toBe('SECRETBASE32KEY')
    await twoFactorBlock.get('input[aria-label="当前密码"]').setValue('AdminPass123!')
    await twoFactorBlock.get('input[aria-label="动态验证码"]').setValue('123456')

    await twoFactorBlock
      .findAll('button')
      .find((btn) => btn.text().trim() === '启用两步验证')!
      .trigger('click')
    await flushPromises()

    // 在途期间切换到登录设备标签
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '登录设备')!
      .get('input')
      .setValue(true)
    await flushPromises()

    deferredEnable.resolve({ status: 200, data: null, message: '两步验证已启用' })
    await flushPromises()

    // 停留在登录设备标签时不得弹出通知
    expect(ElNotification.success).not.toHaveBeenCalled()
    expect(ElNotification.warning).not.toHaveBeenCalled()
    expect(ElNotification.error).not.toHaveBeenCalled()

    // 切回密码与验证标签后：已同步为启用态，密钥与密码表单已清理，父组件 AppUserSettings 也显示动态验证码输入框
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === '密码与验证')!
      .get('input')
      .setValue(true)
    await flushPromises()

    expect(wrapper.find('input[aria-label="两步验证密钥"]').exists()).toBe(false)
    expect(wrapper.find('button').exists()).toBe(true)
    expect(wrapper.findAll('button').some((btn) => btn.text().trim() === '关闭两步验证')).toBe(true)
    expect(wrapper.get('.user-settings-container').text()).toContain('动态验证码')
    expect(ElNotification.success).not.toHaveBeenCalled()
  })
})
