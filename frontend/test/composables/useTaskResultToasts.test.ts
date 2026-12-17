// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { defineComponent, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { realtimeSupported } from '@/composables/useRealtimeEvents'
import {
  classifyTerminalTaskEvent,
  TASK_TOAST_COALESCE_WINDOW_MS,
  useTaskResultToasts,
  type TaskToastNotifier,
} from '@/composables/useTaskResultToasts'
import { useAuthStore } from '@/stores/auth'
import type { TaskResultNotificationPayload } from '@/utils/taskResultNotifier'
import {
  DEFAULT_TASK_TOAST_PREFS,
  reloadTaskToastPrefs,
  saveTaskToastPrefs,
  TASK_TOAST_PREFS_STORAGE_KEY,
  useTaskToastPrefs,
} from '@/utils/taskToastPrefs'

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

const createTestRouter = async (initialPath = '/') => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/login', name: 'login', component: { template: '<div />' } },
      { path: '/setup', name: 'setup', component: { template: '<div />' } },
      { path: '/init', name: 'init', component: { template: '<div />' } },
      { path: '/sync-records', name: 'sync-records', component: { template: '<div />' } },
      { path: '/scrape-records', name: 'scrape-records', component: { template: '<div />' } },
      { path: '/sync-directories', name: 'sync-directories', component: { template: '<div />' } },
      { path: '/upload-queue', name: 'upload-queue', component: { template: '<div />' } },
      { path: '/download-queue', name: 'download-queue', component: { template: '<div />' } },
    ],
  })
  await router.push(initialPath)
  await router.isReady()
  return router
}

describe('taskToastPrefs 与 useTaskResultToasts', () => {
  const originalEventSource = globalThis.EventSource
  const originalRealtimeSupported = realtimeSupported.value

  beforeEach(() => {
    localStorage.clear()
    reloadTaskToastPrefs()
    vi.useFakeTimers()
    MockEventSource.instances = []
    vi.stubGlobal('EventSource', MockEventSource)
    realtimeSupported.value = true
  })

  afterEach(() => {
    localStorage.clear()
    reloadTaskToastPrefs()
    realtimeSupported.value = originalRealtimeSupported
    vi.unstubAllGlobals()
    if (originalEventSource) {
      globalThis.EventSource = originalEventSource
    }
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('偏好仅保存固定布尔开关结构（<128B），默认均关闭且异常存储自动降级为内存态', () => {
    expect(DEFAULT_TASK_TOAST_PREFS).toEqual({
      onFailure: false,
      onSuccess: false,
      showTabTaskTitle: false,
    })
    expect(useTaskToastPrefs().prefs.value).toEqual(DEFAULT_TASK_TOAST_PREFS)

    saveTaskToastPrefs({ onFailure: true, onSuccess: true, showTabTaskTitle: true })
    const raw = localStorage.getItem(TASK_TOAST_PREFS_STORAGE_KEY)
    expect(raw).not.toBeNull()
    expect(raw!.length).toBeLessThan(128)
    expect(JSON.parse(raw!)).toEqual({
      onFailure: true,
      onSuccess: true,
      showTabTaskTitle: true,
    })

    // 写入脏字段时重新读取必须剔除非白名单键
    localStorage.setItem(
      TASK_TOAST_PREFS_STORAGE_KEY,
      JSON.stringify({
        onFailure: true,
        onSuccess: false,
        showTabTaskTitle: true,
        history: ['bad'],
        dedupIds: [1, 2],
      }),
    )
    const sanitized = reloadTaskToastPrefs()
    expect(sanitized).toEqual({ onFailure: true, onSuccess: false, showTabTaskTitle: true })
    expect(Object.keys(sanitized).sort()).toEqual(['onFailure', 'onSuccess', 'showTabTaskTitle'])

    // localStorage 抛出 SecurityError 时优雅降级
    const originalLocalStorage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    try {
      Object.defineProperty(globalThis, 'localStorage', {
        configurable: true,
        get() {
          throw new DOMException('blocked', 'SecurityError')
        },
      })
      expect(reloadTaskToastPrefs()).toEqual(DEFAULT_TASK_TOAST_PREFS)
      expect(saveTaskToastPrefs({ onSuccess: true })).toEqual({
        onFailure: false,
        onSuccess: true,
        showTabTaskTitle: false,
      })
    } finally {
      if (originalLocalStorage) {
        Object.defineProperty(globalThis, 'localStorage', originalLocalStorage)
      }
    }
  })

  it('按真实后端载荷准确分类终态、忽略取消与非终态事件', () => {
    expect(
      classifyTerminalTaskEvent('strm_sync_task_complete', {
        task_id: 1,
        sync_id: 10,
        success: false,
        status: 3,
      }),
    ).toMatchObject({ kind: 'sync', outcome: 'failure', route: '/sync-records?status=failed' })

    // 已取消不触发失败或成功提示
    expect(
      classifyTerminalTaskEvent('strm_sync_task_complete', {
        task_id: 1,
        sync_id: 11,
        success: false,
        status: 6,
      }),
    ).toBeNull()

    // 部分完成 / 扫描不完整（无论 success 为 true 还是 false）按异常入口跳往 warning 筛选
    expect(
      classifyTerminalTaskEvent('strm_sync_task_complete', {
        task_id: 1,
        sync_id: 12,
        success: true,
        status: 4,
      }),
    ).toMatchObject({ kind: 'sync', outcome: 'failure', route: '/sync-records?status=warning' })
    expect(
      classifyTerminalTaskEvent('strm_sync_task_complete', {
        task_id: 1,
        sync_id: 13,
        success: false,
        status: 4,
      }),
    ).toMatchObject({ kind: 'sync', outcome: 'failure', route: '/sync-records?status=warning' })
    expect(
      classifyTerminalTaskEvent('strm_sync_task_complete', {
        task_id: 1,
        sync_id: 14,
        success: false,
        status: 5,
      }),
    ).toMatchObject({ kind: 'sync', outcome: 'failure', route: '/sync-records?status=warning' })

    expect(
      classifyTerminalTaskEvent('scraper_task_complete', { task_id: 5, success: false }),
    ).toMatchObject({ kind: 'scrape', outcome: 'failure', route: '/scrape-records?status=failed' })

    expect(
      classifyTerminalTaskEvent('directory_operation_changed', { id: 9, status: 'running' }),
    ).toBeNull()
    expect(
      classifyTerminalTaskEvent('directory_operation_changed', { id: 9, status: 'failed' }),
    ).toMatchObject({ kind: 'directory_op', outcome: 'failure', route: '/sync-directories' })

    // 队列进度事件忽略，仅终态 status_changed 触发
    expect(
      classifyTerminalTaskEvent('upload_queue_changed', {
        task_id: 20,
        status: 1,
        reason: 'progress',
      }),
    ).toBeNull()
    expect(
      classifyTerminalTaskEvent('upload_queue_changed', {
        task_id: 20,
        status: 3,
        reason: 'status_changed',
      }),
    ).toMatchObject({ kind: 'upload', outcome: 'failure', route: '/upload-queue?status=failed' })
  })

  it('3 秒窗口合并同类失败结果、去重重复 ID、flush 后清空并支持点击查看跳转', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })

    const router = await createTestRouter('/')
    const notified: TaskResultNotificationPayload[] = []
    const notifier: TaskToastNotifier = (payload) => {
      notified.push(payload)
    }

    let api!: ReturnType<typeof useTaskResultToasts>
    const Host = defineComponent({
      setup() {
        api = useTaskResultToasts({ notifier })
        return () => h('div')
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia, router] } })
    await flushPromises()
    const coalesceSource = MockEventSource.instances[0]!

    // 默认失败提示与成功提示均关闭时不入桶
    coalesceSource.emit('strm_sync_task_complete', {
      task_id: 99,
      sync_id: 199,
      success: false,
      status: 3,
    })
    expect(api.getPendingBucketCount()).toBe(0)

    useTaskToastPrefs().setOnFailure(true)

    // 3 条不同同步失败 + 1 条重复 sync_id + 1 条成功（默认关闭）
    coalesceSource.emit('strm_sync_task_complete', {
      task_id: 1,
      sync_id: 101,
      success: false,
      status: 3,
    })
    coalesceSource.emit('strm_sync_task_complete', {
      task_id: 2,
      sync_id: 102,
      success: false,
      status: 3,
    })
    coalesceSource.emit('strm_sync_task_complete', {
      task_id: 2,
      sync_id: 102,
      success: false,
      status: 3,
    })
    coalesceSource.emit('strm_sync_task_complete', {
      task_id: 3,
      sync_id: 103,
      success: false,
      status: 3,
    })
    coalesceSource.emit('strm_sync_task_complete', {
      task_id: 4,
      sync_id: 104,
      success: true,
      status: 2,
    })

    expect(api.getPendingBucketCount()).toBe(1)
    expect(notified).toHaveLength(0)

    // 2999ms 尚未 flush
    await vi.advanceTimersByTimeAsync(TASK_TOAST_COALESCE_WINDOW_MS - 1)
    expect(notified).toHaveLength(0)

    // 到达 3000ms 立即 flush 并清空桶
    await vi.advanceTimersByTimeAsync(1)
    expect(api.getPendingBucketCount()).toBe(0)
    expect(notified).toHaveLength(1)
    expect(notified[0]).toMatchObject({
      title: '后台任务异常',
      message: '3 个同步任务失败',
      outcome: 'failure',
      actionLabel: '查看',
    })

    // 点击查看跳转目标筛选页
    notified[0]!.onAction?.()
    await flushPromises()
    expect(router.currentRoute.value.fullPath).toBe('/sync-records?status=failed')

    // 严禁写入事件流水到 localStorage
    expect(localStorage.getItem(TASK_TOAST_PREFS_STORAGE_KEY)).toBe(
      JSON.stringify({ onFailure: true, onSuccess: false, showTabTaskTitle: false }),
    )

    // 开启成功提示后接收成功事件
    useTaskToastPrefs().setOnSuccess(true)
    coalesceSource.emit('scraper_task_complete', { task_id: 8, success: true })
    await vi.advanceTimersByTimeAsync(TASK_TOAST_COALESCE_WINDOW_MS)
    expect(notified).toHaveLength(2)
    expect(notified[1]).toMatchObject({
      title: '后台任务完成',
      message: '刮削任务已完成',
      outcome: 'success',
    })

    wrapper.unmount()
  })

  it('强制限制合并桶上限并在登出、隔离路由与卸载时彻底清理定时器', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })

    const router = await createTestRouter('/')
    const notified: TaskResultNotificationPayload[] = []

    let api!: ReturnType<typeof useTaskResultToasts>
    const Host = defineComponent({
      setup() {
        api = useTaskResultToasts({
          maxBuckets: 2,
          notifier: (payload) => {
            notified.push(payload)
          },
        })
        return () => h('div')
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia, router] } })
    await flushPromises()
    useTaskToastPrefs().setOnFailure(true)
    const bucketSource = MockEventSource.instances[0]!

    // 连续进入 3 个不同桶，超上限后淘汰最早的桶（sync）
    bucketSource.emit('strm_sync_task_complete', {
      task_id: 1,
      sync_id: 1,
      success: false,
      status: 3,
    })
    bucketSource.emit('scraper_task_complete', { task_id: 2, success: false })
    bucketSource.emit('directory_operation_changed', { id: 3, status: 'failed' })
    expect(api.getPendingBucketCount()).toBe(2)

    await vi.advanceTimersByTimeAsync(TASK_TOAST_COALESCE_WINDOW_MS)
    expect(notified.map((item) => item.message)).toEqual(['刮削任务失败', '目录操作失败'])

    // 登出 clearAuth() 必须立即清空在途桶与计时器，不再触发通知
    notified.length = 0
    bucketSource.emit('strm_sync_task_complete', {
      task_id: 9,
      sync_id: 9,
      success: false,
      status: 3,
    })
    expect(api.getPendingBucketCount()).toBe(1)
    authStore.clearAuth()
    await flushPromises()
    expect(api.getPendingBucketCount()).toBe(0)
    await vi.advanceTimersByTimeAsync(TASK_TOAST_COALESCE_WINDOW_MS * 2)
    expect(notified).toHaveLength(0)

    // 隔离路由（login/setup/init）保持静默且不建立 SSE
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf-2' })
    for (const isolatedPath of ['/login', '/setup', '/init']) {
      await router.push(isolatedPath)
      await flushPromises()
      expect(MockEventSource.instances.at(-1)?.closed).toBe(true)
    }

    // 回到正常路由入队后卸载组件，计时器必须被清理不泄漏
    await router.push('/')
    await flushPromises()
    const activeSource = MockEventSource.instances.at(-1)!
    activeSource.emit('upload_queue_changed', { task_id: 50, status: 3, reason: 'status_changed' })
    expect(api.getPendingBucketCount()).toBe(1)

    wrapper.unmount()
    expect(api.getPendingBucketCount()).toBe(0)
    await vi.advanceTimersByTimeAsync(TASK_TOAST_COALESCE_WINDOW_MS * 2)
    expect(notified).toHaveLength(0)
  })

  it('懒加载通知模块失败不泄漏未处理拒绝，且登出后晚到的分包不会在登录页弹出提示', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })

    const router = await createTestRouter('/')
    const shown: TaskResultNotificationPayload[] = []
    let attempt = 0
    let resolveSlowLoader!: (mod: { showTaskResultNotification: TaskToastNotifier }) => void

    const loadNotifier = vi.fn(() => {
      attempt += 1
      if (attempt === 1) {
        return Promise.reject(new Error('chunk load failed'))
      }
      return new Promise<{ showTaskResultNotification: TaskToastNotifier }>((resolve) => {
        resolveSlowLoader = resolve
      })
    })

    const Host = defineComponent({
      setup() {
        useTaskResultToasts({ loadNotifier })
        return () => h('div')
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia, router] } })
    await flushPromises()
    useTaskToastPrefs().setOnFailure(true)
    const loaderSource = MockEventSource.instances[0]!

    // 首次加载失败应静默降级且不阻断下一次加载重试
    loaderSource.emit('scraper_task_complete', { task_id: 1, success: false })
    await vi.advanceTimersByTimeAsync(TASK_TOAST_COALESCE_WINDOW_MS)
    await flushPromises()
    expect(loadNotifier).toHaveBeenCalledTimes(1)
    expect(shown).toHaveLength(0)

    // 第二次开始加载后在返回前登出，晚到的分包绝不可再弹窗
    loaderSource.emit('scraper_task_complete', { task_id: 2, success: false })
    await vi.advanceTimersByTimeAsync(TASK_TOAST_COALESCE_WINDOW_MS)
    expect(loadNotifier).toHaveBeenCalledTimes(2)

    authStore.clearAuth()
    await router.push('/login')
    await flushPromises()

    resolveSlowLoader({
      showTaskResultNotification: (payload) => {
        shown.push(payload)
      },
    })
    await flushPromises()
    expect(shown).toHaveLength(0)

    wrapper.unmount()
  })
})
