// @vitest-environment happy-dom
import axios, { type InternalAxiosRequestConfig } from 'axios'
import { enableAutoUnmount, flushPromises, mount, shallowMount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { defineComponent, h, KeepAlive, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AppDownloadQueue from '@/views/queues/AppDownloadQueue.vue'
import AppUploadQueue from '@/views/queues/AppUploadQueue.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import { realtimeSupported, useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { httpKey } from '@/http/client'
import { usePageStateStore } from '@/stores/pageState'

class MockEventSource {
  static readonly CONNECTING = 0
  static readonly OPEN = 1
  static readonly CLOSED = 2
  static instances: MockEventSource[] = []

  url: string
  readyState = MockEventSource.OPEN
  closed = false
  onopen: ((event: Event) => void) | null = null
  onerror: ((event: Event) => void) | null = null
  private listeners = new Map<string, Set<EventListener>>()

  constructor(url: string) {
    this.url = url
    MockEventSource.instances.push(this)
  }

  addEventListener(type: string, listener: EventListener) {
    const set = this.listeners.get(type) ?? new Set<EventListener>()
    set.add(listener)
    this.listeners.set(type, set)
  }

  removeEventListener(type: string, listener: EventListener) {
    this.listeners.get(type)?.delete(listener)
  }

  emit(type: string, payload: unknown) {
    const event = new MessageEvent(type, { data: JSON.stringify(payload) })
    this.listeners.get(type)?.forEach((listener) => listener(event))
  }

  close() {
    this.closed = true
    this.readyState = MockEventSource.CLOSED
  }
}

const deferred = <T>() => {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

const makeActiveQueueRows = () => [
  {
    id: '1',
    file_name: 'active.mkv',
    status: 1,
    source: 'strm_sync',
    source_type: '115',
    remote_file_id: 'rf-1',
    remote_full_path: '/movies/active.mkv',
  },
]

const activeQueueStatus = {
  running: true,
  pending: 0,
  processing: 1,
  completed: 0,
  failed: 0,
  cancelled: 0,
  total: 1,
}

const tableStub = defineComponent({
  props: { data: { type: Array, default: () => [] } },
  setup: (props, { expose }) => {
    expose({ doLayout: vi.fn() })
    return () =>
      h(
        'div',
        { class: 'queue-rows' },
        (props.data as Array<{ file_name?: string }>).map((row) => h('div', row.file_name ?? '')),
      )
  },
})

enableAutoUnmount(afterEach)

describe('KeepAlive 页面生命周期与资源收敛', () => {
  const originalEventSource = globalThis.EventSource
  const originalRealtimeSupported = realtimeSupported.value

  beforeEach(() => {
    sessionStorage.clear()
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    MockEventSource.instances = []
    vi.stubGlobal('EventSource', MockEventSource)
    realtimeSupported.value = true
  })

  afterEach(() => {
    realtimeSupported.value = originalRealtimeSupported
    vi.unstubAllGlobals()
    if (originalEventSource) {
      globalThis.EventSource = originalEventSource
    }
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('useRealtimeEvent 在 KeepAlive 停用时退订 SSE、重新激活时单次恢复、卸载时清理', async () => {
    const received: Record<string, unknown>[] = []
    const CachedSubscriber = defineComponent({
      name: 'CachedSubscriber',
      setup() {
        useRealtimeEvent('upload_queue_changed', (data) => {
          received.push(data)
        })
        return () => h('div', 'subscriber')
      },
    })

    const active = ref(true)
    const Host = defineComponent({
      setup: () => () => h(KeepAlive, () => (active.value ? h(CachedSubscriber) : h('div'))),
    })

    const wrapper = mount(Host)
    await flushPromises()

    expect(MockEventSource.instances).toHaveLength(1)
    expect(MockEventSource.instances[0]!.closed).toBe(false)

    MockEventSource.instances[0]!.emit('upload_queue_changed', {
      event_type: 'upload_queue_changed',
      timestamp: '1',
      data: { reason: 'first' },
    })
    expect(received).toEqual([{ reason: 'first' }])

    // 停用缓存页：关闭 SSE 连接并不再接收事件
    active.value = false
    await flushPromises()
    expect(MockEventSource.instances[0]!.closed).toBe(true)

    // 重新激活：建立新连接且不重复订阅
    active.value = true
    await flushPromises()
    expect(MockEventSource.instances).toHaveLength(2)
    expect(MockEventSource.instances[1]!.closed).toBe(false)

    MockEventSource.instances[1]!.emit('upload_queue_changed', {
      event_type: 'upload_queue_changed',
      timestamp: '2',
      data: { reason: 'second' },
    })
    expect(received).toEqual([{ reason: 'first' }, { reason: 'second' }])

    // 最终卸载：清理连接
    wrapper.unmount()
    expect(MockEventSource.instances[1]!.closed).toBe(true)
  })

  it.each([
    { component: AppUploadQueue, name: 'AppUploadQueue', label: '上传队列' },
    { component: AppDownloadQueue, name: 'AppDownloadQueue', label: '下载队列' },
  ])(
    '$label 在停用时停轮询并忽略过期响应，激活时不重复首刷，卸载后彻底清理',
    async ({ component, name }) => {
      let listResponder: () => Promise<unknown> | unknown = () => ({
        list: makeActiveQueueRows(),
        total: 1,
        uploading: 1,
        downloading: 1,
        queue_status: activeQueueStatus,
      })

      const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
        const data = config.url?.endsWith('/status') ? activeQueueStatus : await listResponder()
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data },
        }
      })

      const visible = ref(true)
      const Host = defineComponent({
        setup: () => () => h(KeepAlive, () => (visible.value ? h(component) : h('div', 'idle'))),
      })

      const wrapper = shallowMount(Host, {
        global: {
          plugins: [createPinia()],
          provide: { [httpKey]: axios.create({ adapter }) },
          stubs: {
            PageHeader: { template: '<header><slot name="actions" /></header>' },
            TransferQueueToolbar: false,
            ElButton: false,
            ElTable: tableStub,
            KeepAlive: false,
            [name]: false,
          },
        },
      })

      await flushPromises()
      // 首次挂载 + 激活共享同一入口，只发 1 次列表 + 1 次状态，不重复首刷
      expect(adapter).toHaveBeenCalledTimes(2)
      expect(wrapper.get('.queue-rows').text()).toContain('active.mkv')

      // 发起一个在途轮询请求，随后在响应返回前停用页面
      const staleList = deferred<unknown>()
      listResponder = () => staleList.promise
      await vi.advanceTimersByTimeAsync(5000)
      expect(adapter).toHaveBeenCalledTimes(3)

      visible.value = false
      await flushPromises()

      // 过期响应返回不得污染页面，且停用期间 5s 定时器停止
      staleList.resolve({
        list: [{ ...makeActiveQueueRows()[0], file_name: 'stale-row.mkv' }],
        total: 1,
        uploading: 1,
        downloading: 1,
        queue_status: activeQueueStatus,
      })
      await flushPromises()
      await vi.advanceTimersByTimeAsync(15000)
      expect(adapter).toHaveBeenCalledTimes(3)

      // 重新激活后恢复刷新与轮询
      listResponder = () => ({
        list: [{ ...makeActiveQueueRows()[0], file_name: 'fresh-row.mkv' }],
        total: 1,
        uploading: 1,
        downloading: 1,
        queue_status: activeQueueStatus,
      })
      visible.value = true
      await flushPromises()
      expect(adapter).toHaveBeenCalledTimes(5)
      expect(wrapper.get('.queue-rows').text()).toContain('fresh-row.mkv')
      expect(wrapper.get('.queue-rows').text()).not.toContain('stale-row.mkv')

      // 卸载后彻底停止定时器与 visibilitychange 监听
      wrapper.unmount()
      await vi.advanceTimersByTimeAsync(15000)
      document.dispatchEvent(new Event('visibilitychange'))
      await flushPromises()
      expect(adapter).toHaveBeenCalledTimes(5)
    },
  )

  it('KeepAlive :max="1" LRU 淘汰后再进入队列页，从 pageState 自动恢复筛选与分页', async () => {
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        data: config.url?.endsWith('/status')
          ? activeQueueStatus
          : {
              list: makeActiveQueueRows(),
              total: 50,
              downloading: 1,
              queue_status: activeQueueStatus,
            },
      },
    }))

    let unmountedOther = false
    const OtherCachedPage = defineComponent({
      name: 'OtherCachedPage',
      setup() {
        return () => h('div', { 'data-testid': 'other-page' }, 'other')
      },
      unmounted() {
        unmountedOther = true
      },
    })

    const currentView = ref<'queue' | 'other'>('queue')
    const Host = defineComponent({
      setup: () => () =>
        h(KeepAlive, { max: 1 }, () =>
          currentView.value === 'queue' ? h(AppDownloadQueue) : h(OtherCachedPage),
        ),
    })

    const pinia = createPinia()
    const wrapper = shallowMount(Host, {
      global: {
        plugins: [pinia],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          TransferQueueToolbar: false,
          ElSegmented: {
            name: 'ElSegmented',
            props: ['modelValue', 'options'],
            emits: ['update:modelValue', 'change'],
            template: '<div />',
          },
          ElButton: false,
          ElTable: tableStub,
          KeepAlive: false,
          AppDownloadQueue: false,
          OtherCachedPage: false,
        },
      },
    })

    await flushPromises()
    const segmented = wrapper.getComponent({ name: 'ElSegmented' })
    segmented.vm.$emit('update:modelValue', 3)
    segmented.vm.$emit('change', 3)
    await flushPromises()
    wrapper.getComponent(ResponsivePagination).vm.$emit('current-change', 2)
    await flushPromises()

    const pageStateStore = usePageStateStore(pinia)
    expect(pageStateStore.getPageState('download-queue')).toMatchObject({
      currentPage: 2,
      filters: { status: 3 },
    })

    // 切到另一页面触发 :max="1" LRU 淘汰 AppDownloadQueue
    const callsBeforeEviction = adapter.mock.calls.length
    currentView.value = 'other'
    await flushPromises()
    expect(wrapper.find('[data-testid="other-page"]').exists()).toBe(true)

    // 被淘汰后后台轮询必须已停止
    await vi.advanceTimersByTimeAsync(15000)
    expect(adapter).toHaveBeenCalledTimes(callsBeforeEviction)

    // 重新进入 AppDownloadQueue：重建实例应从 pageState 恢复第 2 页与 status=3
    currentView.value = 'queue'
    await flushPromises()
    expect(unmountedOther).toBe(true)

    const listCalls = adapter.mock.calls.filter(([config]) =>
      config.url?.endsWith('/download/queue'),
    )
    expect(listCalls.at(-1)![0].params).toEqual({
      page: 2,
      page_size: 20,
      status: 3,
    })
  })
})
