// @vitest-environment happy-dom
import axios from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { defineComponent, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { realtimeSupported } from '@/composables/useRealtimeEvents'
import {
  UPDATE_BADGE_RESUME_CHECK_INTERVAL_MS,
  refreshSharedUpdateStatus,
  resetUpdateBadgeState,
  useUpdateBadge,
} from '@/composables/useUpdateBadge'
import { httpKey } from '@/http/client'
import { useAuthStore } from '@/stores/auth'

enableAutoUnmount(afterEach)

class MockEventSource {
  static readonly CONNECTING = 0
  static readonly OPEN = 1
  static readonly CLOSED = 2
  static instances: MockEventSource[] = []

  url: string
  readyState = MockEventSource.OPEN
  closed = false
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  private listeners = new Map<string, Set<(event: MessageEvent<string>) => void>>()

  constructor(url: string) {
    this.url = url
    MockEventSource.instances.push(this)
  }

  addEventListener(type: string, listener: (event: MessageEvent<string>) => void) {
    const set = this.listeners.get(type) ?? new Set()
    set.add(listener)
    this.listeners.set(type, set)
  }

  removeEventListener(type: string, listener: (event: MessageEvent<string>) => void) {
    this.listeners.get(type)?.delete(listener)
  }

  emit(type: string, data: Record<string, unknown>) {
    const message = new MessageEvent<string>(type, {
      data: JSON.stringify({ event_type: type, timestamp: '2026-12-15T00:00:00Z', data }),
    })
    this.listeners.get(type)?.forEach((listener) => listener(message))
  }

  triggerReconnect() {
    this.onopen?.()
    this.readyState = MockEventSource.CONNECTING
    this.onerror?.()
    this.readyState = MockEventSource.OPEN
    this.onopen?.()
  }

  close() {
    this.closed = true
    this.readyState = MockEventSource.CLOSED
  }
}

describe('useUpdateBadge', () => {
  const originalEventSource = globalThis.EventSource
  const originalRealtimeSupported = realtimeSupported.value

  beforeEach(() => {
    resetUpdateBadgeState()
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-15T05:00:00Z'))
    MockEventSource.instances = []
    vi.stubGlobal('EventSource', MockEventSource)
    realtimeSupported.value = true
  })

  afterEach(() => {
    resetUpdateBadgeState()
    realtimeSupported.value = originalRealtimeSupported
    vi.unstubAllGlobals()
    if (originalEventSource) {
      globalThis.EventSource = originalEventSource
    }
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('登录后初始化摘要、订阅 SSE 更新并在切回前台满 1 小时后克制补查', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/login', name: 'login', component: { template: '<div />' } },
      ],
    })
    await router.push('/')
    await router.isReady()

    let statusCallCount = 0
    let autoCheckEnabled = true
    const adapter = vi.fn(async (config) => {
      statusCallCount += 1
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: {
          status: 200,
          data: {
            auto_check_enabled: autoCheckEnabled,
            has_update: false,
            latest_version: 'v0.15.21',
            current_version: '0.15.21-beta.20261207010815.g7730964',
            is_prerelease_current: true,
            checked_at: Date.now(),
            online_update_supported: true,
            auto_update_eligible: false,
          },
        },
      }
    })
    const http = axios.create({ adapter })

    let api!: ReturnType<typeof useUpdateBadge>
    const Host = defineComponent({
      setup() {
        api = useUpdateBadge()
        return () => h('div')
      },
    })

    const wrapper = mount(Host, {
      global: {
        plugins: [pinia, router],
        provide: { [httpKey]: http },
      },
    })
    await flushPromises()

    // 未登录不请求状态且不建连
    expect(statusCallCount).toBe(0)
    expect(MockEventSource.instances).toHaveLength(0)
    expect(api.hasUpdateBadge.value).toBe(false)

    // 登录后立即初始化摘要与 SSE 监听
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })
    await flushPromises()
    expect(statusCallCount).toBe(1)
    expect(api.hasUpdateBadge.value).toBe(false)
    expect(MockEventSource.instances).toHaveLength(1)

    const source = MockEventSource.instances[0]!
    // 后台 SSE 推送发现新版本立即点亮角标
    source.emit('update_status_changed', {
      auto_check_enabled: true,
      has_update: true,
      latest_version: 'v0.15.22',
      current_version: '0.15.21-beta.20261207010815.g7730964',
      is_prerelease_current: true,
      checked_at: Date.now(),
      online_update_supported: true,
      auto_update_eligible: false,
    })
    await flushPromises()
    expect(api.hasUpdateBadge.value).toBe(true)

    // 未满 1 小时切回前台不发起补查
    let visibility: DocumentVisibilityState = 'visible'
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility)
    vi.advanceTimersByTime(UPDATE_BADGE_RESUME_CHECK_INTERVAL_MS - 1000)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(statusCallCount).toBe(1)

    // 满 1 小时后从后台切回前台触发一次补查
    visibility = 'hidden'
    document.dispatchEvent(new Event('visibilitychange'))
    vi.advanceTimersByTime(2000)
    visibility = 'visible'
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(statusCallCount).toBe(2)

    // 关闭自动检查后切回前台不再触发补查
    autoCheckEnabled = false
    source.emit('update_status_changed', {
      auto_check_enabled: false,
      has_update: false,
      latest_version: 'v0.15.22',
      current_version: '0.15.21-beta.20261207010815.g7730964',
      is_prerelease_current: true,
      checked_at: Date.now(),
      online_update_supported: true,
      auto_update_eligible: false,
    })
    vi.advanceTimersByTime(UPDATE_BADGE_RESUME_CHECK_INTERVAL_MS + 1000)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(statusCallCount).toBe(2)

    // 登出后立即清空状态并取消订阅
    authStore.clearAuth()
    await flushPromises()
    expect(api.hasUpdateBadge.value).toBe(false)
    expect(source.closed).toBe(true)

    wrapper.unmount()
  })

  it('在途 HTTP 响应迟到时不得覆盖 SSE 或外部同步的最新更新角标状态', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()

    let resolveInitialFetch!: () => void
    const adapter = vi.fn(async (config) => {
      await new Promise<void>((resolve) => {
        resolveInitialFetch = resolve
      })
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: {
          status: 200,
          data: {
            auto_check_enabled: true,
            has_update: false,
            latest_version: 'v1.0.0',
            current_version: 'v1.0.0',
            is_prerelease_current: false,
            checked_at: 1700000000000,
            online_update_supported: true,
            auto_update_eligible: true,
          },
        },
      }
    })
    const http = axios.create({ adapter })

    let api!: ReturnType<typeof useUpdateBadge>
    const Host = defineComponent({
      setup() {
        api = useUpdateBadge()
        return () => h('div')
      },
    })

    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })
    const wrapper = mount(Host, {
      global: {
        plugins: [pinia, router],
        provide: { [httpKey]: http },
      },
    })
    await flushPromises()

    // 初始 HTTP 尚未返回时，SSE 推送更新后的新版本状态
    const source = MockEventSource.instances[0]!
    source.emit('update_status_changed', {
      auto_check_enabled: true,
      has_update: true,
      latest_version: 'v1.1.0',
      current_version: 'v1.0.0',
      is_prerelease_current: false,
      checked_at: 1700000005000,
      online_update_supported: true,
      auto_update_eligible: true,
    })
    await flushPromises()
    expect(api.hasUpdateBadge.value).toBe(true)
    expect(api.updateStatus.value?.latest_version).toBe('v1.1.0')

    // 较早发出的 HTTP 响应迟到返回，不得回写覆盖为旧状态
    resolveInitialFetch()
    await flushPromises()
    expect(api.hasUpdateBadge.value).toBe(true)
    expect(api.updateStatus.value?.latest_version).toBe('v1.1.0')

    wrapper.unmount()
  })

  it('强制刷新作废旧在途响应且不支持版本检查的环境不再补查', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()

    let call = 0
    let resolveFirst!: () => void
    const adapter = vi.fn(async (config) => {
      call += 1
      if (call === 1) {
        await new Promise<void>((resolve) => {
          resolveFirst = resolve
        })
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: {
            status: 200,
            data: {
              auto_check_enabled: true,
              has_update: false,
              latest_version: 'v1.0.0',
              current_version: 'v1.0.0',
              is_prerelease_current: false,
              checked_at: 1700000000000,
              online_update_supported: true,
              auto_update_eligible: true,
            },
          },
        }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: {
          status: 200,
          data: {
            auto_check_enabled: false,
            check_supported: false,
            has_update: false,
            latest_version: 'v1.2.0',
            current_version: 'v1.2.0',
            is_prerelease_current: false,
            checked_at: 1700000010000,
            online_update_supported: false,
            auto_update_eligible: false,
          },
        },
      }
    })
    const http = axios.create({ adapter })

    let api!: ReturnType<typeof useUpdateBadge>
    const Host = defineComponent({
      setup() {
        api = useUpdateBadge()
        return () => h('div')
      },
    })

    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })
    const wrapper = mount(Host, {
      global: { plugins: [pinia, router], provide: { [httpKey]: http } },
    })
    await flushPromises()
    expect(call).toBe(1)

    // 非强制并发刷新复用同一在途请求，不重复发出 HTTP 请求
    const deduped = refreshSharedUpdateStatus(http)
    expect(call).toBe(1)

    // 强制刷新后先返回，较早的第一次响应迟到不得覆盖新状态
    await refreshSharedUpdateStatus(http, { force: true })
    expect(call).toBe(2)
    expect(api.updateStatus.value?.latest_version).toBe('v1.2.0')
    expect(api.updateStatus.value?.check_supported).toBe(false)
    expect(api.updateStatus.value?.online_update_supported).toBe(false)

    resolveFirst()
    await deduped
    await flushPromises()
    expect(api.updateStatus.value?.latest_version).toBe('v1.2.0')
    expect(api.updateStatus.value?.check_supported).toBe(false)

    // check_supported=false（飞牛环境）切回前台超过 1 小时或 SSE 重连均不再补查
    const visibility: DocumentVisibilityState = 'visible'
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility)
    vi.advanceTimersByTime(UPDATE_BADGE_RESUME_CHECK_INTERVAL_MS + 1000)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(call).toBe(2)

    const source = MockEventSource.instances.at(-1)
    source?.triggerReconnect()
    await flushPromises()
    expect(call).toBe(2)

    wrapper.unmount()
  })

  it('非飞牛只读部署（online_update_supported=false 但 check_supported=true）切回前台与 SSE 重连仍会补查更新角标', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()

    let call = 0
    const adapter = vi.fn(async (config) => {
      call += 1
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: {
          status: 200,
          data: {
            auto_check_enabled: true,
            check_supported: true,
            has_update: call >= 2,
            latest_version: call >= 2 ? 'v2.0.0' : 'v1.0.0',
            current_version: 'v1.0.0',
            is_prerelease_current: false,
            checked_at: 1700000000000 + call * 1000,
            online_update_supported: false,
            auto_update_eligible: false,
          },
        },
      }
    })
    const http = axios.create({ adapter })

    let api!: ReturnType<typeof useUpdateBadge>
    const Host = defineComponent({
      setup() {
        api = useUpdateBadge()
        return () => h('div')
      },
    })

    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })
    const wrapper = mount(Host, {
      global: { plugins: [pinia, router], provide: { [httpKey]: http } },
    })
    await flushPromises()
    expect(call).toBe(1)
    expect(api.hasUpdateBadge.value).toBe(false)

    // 切回前台满 1 小时应照常补查并点亮新版本角标
    const visibility: DocumentVisibilityState = 'visible'
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility)
    vi.advanceTimersByTime(UPDATE_BADGE_RESUME_CHECK_INTERVAL_MS + 1000)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(call).toBe(2)
    expect(api.hasUpdateBadge.value).toBe(true)

    // SSE 断线重连后也应补查一次状态摘要
    const source = MockEventSource.instances.at(-1)
    source?.triggerReconnect()
    await flushPromises()
    expect(call).toBe(3)

    wrapper.unmount()
  })

  it('同实例并发非强制刷新与跨调用方复用时首个页面卸载均不得静默丢弃有效响应', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()

    let call = 0
    let resolveFirst!: () => void
    let resolveSecond!: () => void
    const adapter = vi.fn(async (config) => {
      call += 1
      const current = call
      await new Promise<void>((resolve) => {
        if (current === 1) resolveFirst = resolve
        else resolveSecond = resolve
      })
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: {
          status: 200,
          data: {
            auto_check_enabled: true,
            has_update: true,
            latest_version: current === 1 ? 'v1.3.0' : 'v1.4.0',
            current_version: 'v1.0.0',
            is_prerelease_current: false,
            checked_at: 1700000000000 + current * 1000,
            online_update_supported: true,
            auto_update_eligible: true,
          },
        },
      }
    })
    const http = axios.create({ adapter })

    let api!: ReturnType<typeof useUpdateBadge>
    const Host = defineComponent({
      setup() {
        api = useUpdateBadge()
        return () => h('div')
      },
    })

    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })
    const wrapper = mount(Host, {
      global: { plugins: [pinia, router], provide: { [httpKey]: http } },
    })
    await flushPromises()
    expect(call).toBe(1)

    // 场景 1：首次在途期间同实例再次非强制刷新（如重连/外部触发），复用在途请求且不得作废落库
    const joinedSameInstance = api.refreshUpdateStatus()
    expect(call).toBe(1)
    resolveFirst()
    await joinedSameInstance
    await flushPromises()
    expect(api.hasUpdateBadge.value).toBe(true)
    expect(api.updateStatus.value?.latest_version).toBe('v1.3.0')

    // 场景 2：页面先发起共享刷新，根壳复用后页面卸载，只要根壳仍活跃仍须落库
    let pageMounted = true
    const pageFetch = refreshSharedUpdateStatus(http, { isActive: () => pageMounted })
    const shellJoined = api.refreshUpdateStatus()
    expect(call).toBe(2)
    pageMounted = false
    resolveSecond()
    await Promise.all([pageFetch, shellJoined])
    await flushPromises()
    expect(api.updateStatus.value?.latest_version).toBe('v1.4.0')

    wrapper.unmount()
  })
})
