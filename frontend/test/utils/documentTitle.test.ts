// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { defineComponent, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { useGlobalTaskActivity } from '@/composables/useGlobalTaskActivity'
import { realtimeSupported } from '@/composables/useRealtimeEvents'
import { useAuthStore } from '@/stores/auth'
import {
  clearActiveTaskTitleCount,
  isAuthIsolatedRoute,
  resetDocumentTitleState,
  setActiveTaskTitleCount,
  setRouteDocumentTitle,
  syncDocumentTitle,
} from '@/utils/documentTitle'
import { reloadTaskToastPrefs, saveTaskToastPrefs } from '@/utils/taskToastPrefs'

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
      data: JSON.stringify({ event_type: type, timestamp: '2026-12-14T00:00:00Z', data }),
    })
    this.listeners.get(type)?.forEach((listener) => listener(message))
  }

  close() {
    this.closed = true
    this.readyState = MockEventSource.CLOSED
  }
}

describe('documentTitle 统一标题管理', () => {
  const originalEventSource = globalThis.EventSource
  const originalRealtimeSupported = realtimeSupported.value

  beforeEach(() => {
    localStorage.clear()
    reloadTaskToastPrefs()
    resetDocumentTitleState()
    document.title = 'QMediaSync'
    MockEventSource.instances = []
    vi.stubGlobal('EventSource', MockEventSource)
    realtimeSupported.value = true
  })

  afterEach(() => {
    localStorage.clear()
    reloadTaskToastPrefs()
    resetDocumentTitleState()
    realtimeSupported.value = originalRealtimeSupported
    vi.unstubAllGlobals()
    if (originalEventSource) {
      globalThis.EventSource = originalEventSource
    }
    vi.restoreAllMocks()
  })

  it('按路由基准标题与活跃任务数统一格式化 document.title', () => {
    expect(setRouteDocumentTitle('首页')).toBe('首页 - QMediaSync')
    expect(document.title).toBe('首页 - QMediaSync')

    // 已有后缀不重复拼接
    expect(setRouteDocumentTitle('首页 - QMediaSync')).toBe('首页 - QMediaSync')

    expect(setActiveTaskTitleCount(2)).toBe('(2) 运行中 · 首页 - QMediaSync')
    expect(document.title).toBe('(2) 运行中 · 首页 - QMediaSync')

    expect(setActiveTaskTitleCount(3, '同步中')).toBe('(3) 同步中 · 首页 - QMediaSync')
    expect(document.title).toBe('(3) 同步中 · 首页 - QMediaSync')

    // 切换路由时保留当前活跃任务前缀
    expect(setRouteDocumentTitle('同步记录')).toBe('(3) 同步中 · 同步记录 - QMediaSync')
    expect(document.title).toBe('(3) 同步中 · 同步记录 - QMediaSync')

    // 归零与非法值统一恢复干净路由标题
    expect(setActiveTaskTitleCount(0)).toBe('同步记录 - QMediaSync')
    expect(setActiveTaskTitleCount(-5)).toBe('同步记录 - QMediaSync')
    expect(setActiveTaskTitleCount(Number.NaN)).toBe('同步记录 - QMediaSync')
    expect(document.title).toBe('同步记录 - QMediaSync')
  })

  it('clearActiveTaskTitleCount 在未初始化且无活跃任务时不覆盖外部 document.title', () => {
    document.title = '自定义初始标题'
    clearActiveTaskTitleCount()
    expect(document.title).toBe('自定义初始标题')

    setRouteDocumentTitle('控制台')
    setActiveTaskTitleCount(1, '刮削中')
    expect(document.title).toBe('(1) 刮削中 · 控制台 - QMediaSync')

    clearActiveTaskTitleCount()
    expect(document.title).toBe('控制台 - QMediaSync')
    expect(syncDocumentTitle()).toBe('控制台 - QMediaSync')
  })

  it('准确识别认证隔离路由名', () => {
    expect(isAuthIsolatedRoute('login')).toBe(true)
    expect(isAuthIsolatedRoute('setup')).toBe(true)
    expect(isAuthIsolatedRoute('init')).toBe(true)
    expect(isAuthIsolatedRoute('home')).toBe(false)
    expect(isAuthIsolatedRoute(undefined)).toBe(false)
  })

  it('useGlobalTaskActivity 在已认证工作区按实时事件更新标签标题并在登出/隔离路由清零', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/login', name: 'login', component: { template: '<div />' } },
        { path: '/setup', name: 'setup', component: { template: '<div />' } },
      ],
    })
    await router.push('/')
    await router.isReady()
    setRouteDocumentTitle('首页')

    const Host = defineComponent({
      setup() {
        useGlobalTaskActivity()
        return () => h('div')
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia, router] } })
    await flushPromises()

    // 未登录不建立 SSE 订阅
    expect(MockEventSource.instances).toHaveLength(0)

    // 默认关闭标签页任务显示：登录后也不订阅 SSE 标题统计
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })
    await flushPromises()
    expect(MockEventSource.instances).toHaveLength(0)
    expect(document.title).toBe('首页 - QMediaSync')

    // 开启开关后建立订阅并同步标题
    saveTaskToastPrefs({ showTabTaskTitle: true })
    await flushPromises()
    expect(MockEventSource.instances).toHaveLength(1)

    const source = MockEventSource.instances[0]!

    source.emit('strm_sync_task_start', { task_id: 101, sync_id: 201 })
    expect(document.title).toBe('(1) 同步中 · 首页 - QMediaSync')

    source.emit('scraper_task_start', { task_id: 11, path_name: '/media' })
    expect(document.title).toBe('(2) 运行中 · 首页 - QMediaSync')

    // 关闭开关后立即取消标题订阅并恢复干净标题
    saveTaskToastPrefs({ showTabTaskTitle: false })
    await flushPromises()
    expect(document.title).toBe('首页 - QMediaSync')
    expect(source.closed).toBe(true)

    // 重新开启开关继续追踪
    saveTaskToastPrefs({ showTabTaskTitle: true })
    await flushPromises()
    const activeSource = MockEventSource.instances.at(-1)!

    activeSource.emit('strm_sync_task_start', { task_id: 101, sync_id: 201 })
    expect(document.title).toBe('(1) 同步中 · 首页 - QMediaSync')

    activeSource.emit('scraper_task_start', { task_id: 11, path_name: '/media' })
    expect(document.title).toBe('(2) 运行中 · 首页 - QMediaSync')

    activeSource.emit('upload_queue_status_changed', { running: true })
    expect(document.title).toBe('(3) 运行中 · 首页 - QMediaSync')

    activeSource.emit('directory_operation_changed', { id: 88, status: 'running' })
    expect(document.title).toBe('(4) 运行中 · 首页 - QMediaSync')

    activeSource.emit('strm_sync_task_complete', {
      task_id: 101,
      sync_id: 201,
      success: true,
      status: 2,
    })
    activeSource.emit('scraper_task_complete', { task_id: 11, success: true })
    activeSource.emit('directory_operation_changed', { id: 88, status: 'completed' })
    expect(document.title).toBe('(1) 上传中 · 首页 - QMediaSync')

    // 登出清理立即复原标题并断开订阅
    authStore.clearAuth()
    await flushPromises()
    expect(document.title).toBe('首页 - QMediaSync')
    expect(activeSource.closed).toBe(true)

    // 重新登录并进入隔离路由 setup 时不订阅、不展示计数
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf-2' })
    await router.push('/setup')
    await flushPromises()
    expect(MockEventSource.instances.at(-1)?.closed).toBe(true)

    wrapper.unmount()
  })

  it('SSE 进入 reconnecting/disconnected 时立即清零陈旧计数，且重复/乱序/异常 ID 不卡死或变负', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()
    setRouteDocumentTitle('首页')

    const Host = defineComponent({
      setup() {
        useGlobalTaskActivity()
        return () => h('div')
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia, router] } })
    saveTaskToastPrefs({ showTabTaskTitle: true })
    await flushPromises()
    const source = MockEventSource.instances[0]!

    // 乱序 complete、重复 start、空/NaN ID 均不导致计数为负或虚增
    source.emit('strm_sync_task_complete', { task_id: 999, success: true })
    expect(document.title).toBe('首页 - QMediaSync')

    source.emit('strm_sync_task_start', { task_id: '  ' })
    source.emit('strm_sync_task_start', { task_id: Number.NaN })
    source.emit('directory_operation_changed', { id: '   ', status: 'running' })
    source.emit('directory_operation_changed', { id: Number.POSITIVE_INFINITY, status: 'running' })
    expect(document.title).toBe('(1) 同步中 · 首页 - QMediaSync')

    source.emit('strm_sync_task_complete', {})
    expect(document.title).toBe('首页 - QMediaSync')

    // 重复同一 task_id 的 start 不重复累加
    source.emit('strm_sync_task_start', { task_id: 7 })
    source.emit('strm_sync_task_start', { task_id: 7 })
    expect(document.title).toBe('(1) 同步中 · 首页 - QMediaSync')

    // 模拟后台标签页下 SSE 进入 reconnecting，必须立即清零陈旧标题计数
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    source.readyState = MockEventSource.CONNECTING
    source.onerror?.()
    await flushPromises()
    expect(document.title).toBe('首页 - QMediaSync')

    // 恢复活跃后模拟 SSE CLOSED 进入 disconnected，同样必须立即清零
    source.readyState = MockEventSource.OPEN
    source.onopen?.()
    source.emit('scraper_task_start', { task_id: 42 })
    expect(document.title).toBe('(1) 刮削中 · 首页 - QMediaSync')

    source.readyState = MockEventSource.CLOSED
    source.onerror?.()
    await flushPromises()
    expect(document.title).toBe('首页 - QMediaSync')

    wrapper.unmount()
  })
})
