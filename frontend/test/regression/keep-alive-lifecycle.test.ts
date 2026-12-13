// @vitest-environment happy-dom
import axios, { AxiosError, type InternalAxiosRequestConfig } from 'axios'
import { enableAutoUnmount, flushPromises, mount, shallowMount } from '@vue/test-utils'
import { ElButton, ElDialog, ElMessage } from 'element-plus'
import { createPinia } from 'pinia'
import { defineComponent, h, KeepAlive, nextTick, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AppFileManager from '@/views/files/AppFileManager.vue'
import AppDownloadQueue from '@/views/queues/AppDownloadQueue.vue'
import AppUploadQueue from '@/views/queues/AppUploadQueue.vue'
import AppScrapeRecords from '@/views/scrape/AppScrapeRecords.vue'
import AppSyncRecords from '@/views/sync/AppSyncRecords.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import { realtimeSupported, useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { httpKey } from '@/http/client'
import { usePageStateStore } from '@/stores/pageState'
import { browseSortOptions } from '../support/browseSort'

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
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((done, fail) => {
    resolve = done
    reject = fail
  })
  return { promise, resolve, reject }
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

const setupClampableMainContent = (el: HTMLElement) => {
  const clientHeight = 400
  let storedScrollTop = 0

  const computeScrollHeight = () => {
    const rowCount = el.querySelectorAll('.scroll-list-row').length
    if (rowCount > 0) {
      return 160 + rowCount * 40
    }
    if (el.querySelector('[data-testid="other-page"]')) {
      return 1200
    }
    return 160
  }

  const clampScrollTop = (value: number) => {
    const maxScrollTop = Math.max(0, computeScrollHeight() - clientHeight)
    if (!Number.isFinite(value)) return 0
    return Math.max(0, Math.min(value, maxScrollTop))
  }

  Object.defineProperties(el, {
    clientHeight: {
      configurable: true,
      get: () => clientHeight,
    },
    scrollHeight: {
      configurable: true,
      get: computeScrollHeight,
    },
    scrollTop: {
      configurable: true,
      get: () => clampScrollTop(storedScrollTop),
      set: (value: number) => {
        storedScrollTop = clampScrollTop(Number(value))
      },
    },
  })
}

const makeSyncRecords = (count = 30) =>
  Array.from({ length: count }, (_, index) => ({
    id: index + 1,
    created_at: 1000 + index,
    finish_at: 1010 + index,
    status: 2,
    sub_status: 0,
    total: 10,
    new_strm: 5,
    new_meta: 0,
    new_upload: 0,
    local_path: `/strm/dir-${index + 1}`,
    remote_path: `/movies/dir-${index + 1}`,
    fail_reason: '',
  }))

const makeScrapeRecords = (count = 30) =>
  Array.from({ length: count }, (_, index) => ({
    id: index + 1,
    status: 'renamed',
    type: 'movie',
    path: `/media/movie-${index + 1}`,
    file_name: `movie-${index + 1}.mkv`,
    media_name: `电影 ${index + 1}`,
    original_name: '',
    year: 2024,
    tmdb_id: 100 + index,
    season_number: -1,
    episode_number: -1,
    failed_reason: '',
    created_at: 0,
    updated_at: 0,
    scanned_at: 0,
    scraped_at: 0,
    renamed_at: 0,
    audio_count: 0,
    subtitle_count: 0,
    resolution: '',
    resolution_level: '',
    is_hdr: false,
    category_name: '',
    new_dest_path: '',
    new_dest_name: '',
    path_is_scraping: false,
    source_full_path: '',
    dest_full_path: '',
    source_type: 'local',
    rename_type: 'move',
    scrape_type: 'tmdb',
  }))

const makeFiles = (count = 30) =>
  Array.from({ length: count }, (_, index) => ({
    id: `file-${index + 1}`,
    name: `movie-${index + 1}.mkv`,
    size: 1024,
    modified_time: 1000 + index,
    is_directory: false,
  }))

const makeIdleQueueRows = (count = 30) =>
  Array.from({ length: count }, (_, index) => ({
    id: index + 1,
    file_name: `task-${index + 1}.mkv`,
    status: 2,
    source: 'strm_sync',
    source_type: '115',
    remote_file_id: `rf-${index + 1}`,
    remote_full_path: `/movies/task-${index + 1}.mkv`,
    local_full_path: `/local/task-${index + 1}.mkv`,
    file_size: 1024,
    uploaded_bytes: 1024,
    progress_percent: 100,
    start_time: 1_700_000_000_000 + index * 1000,
    end_time: 1_700_000_010_000 + index * 1000,
    retry_count: 0,
  }))

const idleQueueStatus = {
  running: true,
  pending: 0,
  processing: 0,
  completed: 30,
  failed: 0,
  cancelled: 0,
  total: 30,
}

const scrollRecordTableStub = defineComponent({
  props: { rows: { type: Array, default: () => [] } },
  setup: (props, { expose }) => {
    expose({ clearSelection: vi.fn(), toggleAllSelection: vi.fn() })
    return () =>
      h(
        'div',
        { class: 'scroll-record-table' },
        (props.rows as Array<{ id: number | string }>).map((row) =>
          h('div', { key: row.id, class: 'scroll-list-row' }, String(row.id)),
        ),
      )
  },
})

const scrollFileTableStub = defineComponent({
  props: { data: { type: Array, default: () => [] } },
  setup: (props, { expose }) => {
    expose({
      clearSelection: vi.fn(),
      toggleRowSelection: vi.fn(),
      toggleAllSelection: vi.fn(),
      doLayout: vi.fn(),
    })
    return () =>
      h(
        'div',
        { class: 'scroll-file-table' },
        (props.data as Array<{ id: string | number; name?: string; file_name?: string }>).map(
          (row) => h('div', { key: row.id, class: 'scroll-list-row' }, row.name ?? row.file_name),
        ),
      )
  },
})

const scrollLifecycleTargets = [
  {
    label: 'AppSyncRecords',
    name: 'AppSyncRecords',
    pageKey: 'sync-records',
    component: AppSyncRecords,
    listUrlSuffix: '/sync/records',
    listPayload: () => ({ records: makeSyncRecords(30), total: 30 }),
    needsAccountSelect: false,
  },
  {
    label: 'AppScrapeRecords',
    name: 'AppScrapeRecords',
    pageKey: 'scrape-records',
    component: AppScrapeRecords,
    listUrlSuffix: '/scrape/records',
    listPayload: () => ({ list: makeScrapeRecords(30), total: 30 }),
    needsAccountSelect: false,
  },
  {
    label: 'AppFileManager',
    name: 'AppFileManager',
    pageKey: 'file-manager',
    component: AppFileManager,
    listUrlSuffix: '/path/files',
    listPayload: () => ({ list: makeFiles(30), total: 30, page: 1, page_size: 50 }),
    needsAccountSelect: true,
  },
  {
    label: 'AppDownloadQueue',
    name: 'AppDownloadQueue',
    pageKey: 'download-queue',
    component: AppDownloadQueue,
    listUrlSuffix: '/download/queue',
    listPayload: () => ({
      list: makeIdleQueueRows(30),
      total: 30,
      downloading: 0,
      queue_status: idleQueueStatus,
    }),
    needsAccountSelect: false,
  },
  {
    label: 'AppUploadQueue',
    name: 'AppUploadQueue',
    pageKey: 'upload-queue',
    component: AppUploadQueue,
    listUrlSuffix: '/upload/queue',
    listPayload: () => ({
      list: makeIdleQueueRows(30),
      total: 30,
      uploading: 0,
      queue_status: idleQueueStatus,
    }),
    needsAccountSelect: false,
  },
] as const

async function mountScrollLifecycleTarget(
  target: (typeof scrollLifecycleTargets)[number],
  options?: { stubs?: Record<string, false> },
) {
  let respondList: () => Promise<unknown> | unknown = target.listPayload
  let listCallCount = 0
  const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
    const url = config.url ?? ''
    let data: unknown
    if (url.endsWith('/account/list')) {
      data = [
        {
          id: 1,
          name: 'media',
          username: '媒体账号',
          user_id: 'u1',
          source_type: '115',
          authorized: true,
          created_at: 1,
        },
      ]
    } else if (url.endsWith('/path/sort-options')) {
      data = browseSortOptions('115', 'files')
    } else if (url.endsWith('/status')) {
      data = idleQueueStatus
    } else if (url.endsWith(target.listUrlSuffix)) {
      listCallCount += 1
      data = await respondList()
    } else {
      data = null
    }
    return {
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: { status: 200, data },
    }
  })

  let unmountedTarget = false

  const OtherNonCachedPage = defineComponent({
    name: 'OtherNonCachedScrollPage',
    setup() {
      return () => h('div', { 'data-testid': 'other-page' }, 'other')
    },
  })

  const EvictorCachedPage = defineComponent({
    name: 'EvictorCachedScrollPage',
    setup() {
      return () => h('div', { 'data-testid': 'other-page' }, 'evictor')
    },
  })

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: { template: '<div />' } }],
  })
  await router.push('/')
  await router.isReady()

  const currentView = ref<'target' | 'other' | 'evictor'>('target')
  const Host = defineComponent({
    setup: () => () =>
      h('div', { class: 'main-content' }, [
        h(KeepAlive, { include: [target.name, 'EvictorCachedScrollPage'], max: 1 }, () =>
          currentView.value === 'target'
            ? h(target.component, {
                onVnodeUnmounted: () => {
                  unmountedTarget = true
                },
              })
            : currentView.value === 'other'
              ? h(OtherNonCachedPage)
              : h(EvictorCachedPage),
        ),
      ]),
  })

  const pinia = createPinia()
  const wrapper = shallowMount(Host, {
    global: {
      plugins: [pinia, router],
      provide: { [httpKey]: axios.create({ adapter }) },
      directives: { loading: {} },
      stubs: {
        PageHeader: { template: '<header><slot name="actions" /></header>' },
        TransferQueueToolbar: { template: '<div />' },
        ResponsivePagination: { template: '<div />' },
        ResponsiveRecordTable: scrollRecordTableStub,
        ElTable: scrollFileTableStub,
        FileAccountSidebar: false,
        KeepAlive: false,
        OtherNonCachedScrollPage: false,
        EvictorCachedScrollPage: false,
        [target.name]: false,
        ...options?.stubs,
      },
    },
  })

  const mainContent = wrapper.get('.main-content').element as HTMLElement
  setupClampableMainContent(mainContent)

  await flushPromises()
  if (target.needsAccountSelect) {
    await wrapper.findAll('.account-item')[0]!.trigger('click')
    await flushPromises()
  }

  return {
    wrapper,
    pinia,
    mainContent,
    currentView,
    setRespondList: (fn: () => Promise<unknown> | unknown) => {
      respondList = fn
    },
    getListCallCount: () => listCallCount,
    isUnmountedTarget: () => unmountedTarget,
  }
}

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
          StatusFilterBar: false,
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

  it.each(scrollLifecycleTargets)(
    '$label 在 KeepAlive :max="1" LRU 淘汰重建且异步列表加载完成后准确恢复 scrollTop',
    async (target) => {
      const { wrapper, pinia, mainContent, currentView, setRespondList, isUnmountedTarget } =
        await mountScrollLifecycleTarget(target)

      expect(wrapper.findAll('.scroll-list-row')).toHaveLength(30)
      const firstInstanceRoot = mainContent.firstElementChild

      mainContent.scrollTop = 640
      expect(mainContent.scrollTop).toBe(640)

      // 先切往非缓存页触发 onDeactivated 保存 scrollTop，再切入另一缓存页触发 :max="1" LRU 淘汰目标页
      currentView.value = 'other'
      await flushPromises()
      expect(wrapper.find('[data-testid="other-page"]').exists()).toBe(true)

      const pageStateStore = usePageStateStore(pinia)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      currentView.value = 'evictor'
      await flushPromises()
      expect(isUnmountedTarget()).toBe(true)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      // 另一页面产生独立滚动偏移
      mainContent.scrollTop = 240
      expect(mainContent.scrollTop).toBe(240)

      // 返回目标页且列表异步请求尚未返回：先清除前序残留偏移，不提前恢复而被钳位为 0
      const pendingList = deferred<unknown>()
      setRespondList(() => pendingList.promise)
      currentView.value = 'target'
      await nextTick()
      await nextTick()
      await flushPromises()

      expect(mainContent.firstElementChild).not.toBe(firstInstanceRoot)
      expect(wrapper.findAll('.scroll-list-row')).toHaveLength(0)
      expect(mainContent.scrollTop).toBe(0)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      // 列表请求返回并完成渲染后，scrollTop 准确恢复到 640
      pendingList.resolve(target.listPayload())
      await flushPromises()

      expect(wrapper.findAll('.scroll-list-row')).toHaveLength(30)
      expect(mainContent.scrollTop).toBe(640)
    },
  )

  it.each(scrollLifecycleTargets)(
    '$label 在 KeepAlive 淘汰重建首刷中途离页丢弃迟到响应后，再次进入仍等待有效快照恢复 scrollTop 至 640',
    async (target) => {
      const {
        wrapper,
        pinia,
        mainContent,
        currentView,
        setRespondList,
        getListCallCount,
        isUnmountedTarget,
      } = await mountScrollLifecycleTarget(target)

      expect(wrapper.findAll('.scroll-list-row')).toHaveLength(30)
      const firstInstanceRoot = mainContent.firstElementChild

      mainContent.scrollTop = 640
      expect(mainContent.scrollTop).toBe(640)

      // a) 切到 other 保存 scrollTop=640 后切到 evictor 触发 LRU 淘汰
      currentView.value = 'other'
      await flushPromises()
      const pageStateStore = usePageStateStore(pinia)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      currentView.value = 'evictor'
      await flushPromises()
      expect(isUnmountedTarget()).toBe(true)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      // b) 重新进入目标页发起延迟请求 #1，在请求 #1 未返回前切走至 other
      const pendingList1 = deferred<unknown>()
      setRespondList(() => pendingList1.promise)
      const callsBeforeReq1 = getListCallCount()
      currentView.value = 'target'
      await nextTick()
      await nextTick()
      await flushPromises()

      expect(mainContent.firstElementChild).not.toBe(firstInstanceRoot)
      expect(getListCallCount()).toBe(callsBeforeReq1 + 1)
      expect(wrapper.findAll('.scroll-list-row')).toHaveLength(0)

      currentView.value = 'other'
      await flushPromises()
      expect(wrapper.find('[data-testid="other-page"]').exists()).toBe(true)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      // c) 在停用态 resolve 请求 #1（被 gate 丢弃）且在 other 页滚动到 240
      mainContent.scrollTop = 240
      expect(mainContent.scrollTop).toBe(240)
      pendingList1.resolve(target.listPayload())
      await flushPromises()

      expect(mainContent.scrollTop).toBe(240)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      // d) 再次切回目标页发起延迟请求 #2：空列表阶段保持 0 且不覆盖已保存 640，待加载渲染完成后恢复 640
      const pendingList2 = deferred<unknown>()
      setRespondList(() => pendingList2.promise)
      const callsBeforeReq2 = getListCallCount()
      currentView.value = 'target'
      await nextTick()
      await nextTick()
      await flushPromises()

      expect(getListCallCount()).toBe(callsBeforeReq2 + 1)
      expect(wrapper.findAll('.scroll-list-row')).toHaveLength(0)
      expect(mainContent.scrollTop).toBe(0)
      expect(pageStateStore.getPageState(target.pageKey).scrollTop).toBe(640)

      pendingList2.resolve(target.listPayload())
      await flushPromises()

      expect(wrapper.findAll('.scroll-list-row')).toHaveLength(30)
      expect(mainContent.scrollTop).toBe(640)
    },
  )

  it('AppSyncRecords 在 KeepAlive LRU 淘汰重建首刷延迟加载期间切换状态筛选，立即清零 scrollTop 且渲染后不再回跳', async () => {
    const syncTarget = scrollLifecycleTargets[0]
    const { wrapper, pinia, mainContent, currentView, setRespondList, isUnmountedTarget } =
      await mountScrollLifecycleTarget(syncTarget, {
        stubs: { StatusFilterBar: false, ElSegmented: false },
      })

    expect(wrapper.findAll('.scroll-list-row')).toHaveLength(30)
    mainContent.scrollTop = 640
    expect(mainContent.scrollTop).toBe(640)

    currentView.value = 'other'
    await flushPromises()
    const pageStateStore = usePageStateStore(pinia)
    expect(pageStateStore.getPageState('sync-records').scrollTop).toBe(640)

    currentView.value = 'evictor'
    await flushPromises()
    expect(isUnmountedTarget()).toBe(true)
    expect(pageStateStore.getPageState('sync-records').scrollTop).toBe(640)

    mainContent.scrollTop = 240
    expect(mainContent.scrollTop).toBe(240)

    const pendingList = deferred<unknown>()
    setRespondList(() => pendingList.promise)
    currentView.value = 'target'
    await nextTick()
    await nextTick()
    await flushPromises()

    expect(wrapper.findAll('.scroll-list-row')).toHaveLength(0)
    expect(mainContent.scrollTop).toBe(0)
    expect(pageStateStore.getPageState('sync-records').scrollTop).toBe(640)

    const failedSegment = wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().trim() === '失败')
    expect(failedSegment).toBeDefined()
    await failedSegment!.get('input').setValue(true)
    await nextTick()

    expect(pageStateStore.getPageState('sync-records').filters.status).toBe('failed')
    expect(pageStateStore.getPageState('sync-records').scrollTop).toBe(0)

    pendingList.resolve({
      records: makeSyncRecords(30).map((item) => ({ ...item, status: 3 })),
      total: 30,
    })
    await flushPromises()

    expect(wrapper.findAll('.scroll-list-row')).toHaveLength(30)
    expect(mainContent.scrollTop).toBe(0)
  })

  it('AppUploadQueue 在 StrmResultsDialog 打开且请求在途时停用，关闭弹窗、复位 loading 并抑制迟到错误提示', async () => {
    const errorSpy = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'error').mockImplementation(() => {})

    let strmResultsResponder: (
      config: InternalAxiosRequestConfig,
    ) => Promise<unknown> | unknown = () => ({
      items: [],
      total: 0,
    })

    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      const url = config.url ?? ''
      let data: unknown
      if (url.endsWith('/status')) {
        data = idleQueueStatus
      } else if (url.endsWith('/upload/queue')) {
        data = {
          list: makeIdleQueueRows(1),
          total: 1,
          uploading: 0,
          queue_status: idleQueueStatus,
        }
      } else if (url.endsWith('/strm/tasks')) {
        data = await strmResultsResponder(config)
      } else {
        data = null
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data },
      }
    })

    const active = ref(true)
    const Host = defineComponent({
      setup: () => () => h(KeepAlive, () => (active.value ? h(AppUploadQueue) : h('div', 'idle'))),
    })

    const wrapper = mount(Host, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: axios.create({ adapter }) },
        directives: { loading: () => {} },
        stubs: {
          TransferQueueToolbar: { template: '<div><slot name="header-actions" /></div>' },
          ElTooltip: true,
          ElTable: tableStub,
          ElTableColumn: true,
          ResponsivePagination: true,
        },
      },
    })

    await flushPromises()

    const pendingResults = deferred<unknown>()
    let strmRequestConfig: InternalAxiosRequestConfig | undefined
    strmResultsResponder = (config) => {
      strmRequestConfig = config
      return pendingResults.promise
    }

    const findButtonByText = (label: string) =>
      wrapper.findAll('button').find((button) => button.text().trim() === label)!
    const findRefreshButton = () =>
      wrapper.findAllComponents(ElButton).find((button) => button.text().trim() === '刷新结果')!

    await findButtonByText('处理结果').trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()

    expect(wrapper.getComponent(ElDialog).props('modelValue')).toBe(true)
    expect(document.body.classList.contains('el-popup-parent--hidden')).toBe(true)
    expect(findRefreshButton().props('loading')).toBe(true)
    expect(strmRequestConfig).toBeDefined()

    // 离开上传队列页：停用后立即关闭弹窗并释放 body 滚动锁
    active.value = false
    await flushPromises()
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()

    expect(document.body.classList.contains('el-popup-parent--hidden')).toBe(false)

    // 迟到的 fetchStrmResults 错误不得在离页后弹出提示
    pendingResults.reject(new AxiosError('network down', 'ERR_NETWORK', strmRequestConfig))
    await flushPromises()
    expect(errorSpy).not.toHaveBeenCalled()

    // 重新激活后弹窗保持关闭且 loading 已复位；再次打开可正常加载新结果
    active.value = true
    await flushPromises()

    expect(wrapper.getComponent(ElDialog).props('modelValue')).toBe(false)
    expect(findRefreshButton().props('loading')).toBe(false)

    strmResultsResponder = () => ({
      items: [
        {
          id: 9,
          task_type: 'file',
          file_name: 'after-reactivate.mkv',
          status: 'completed',
        },
      ],
      total: 1,
    })
    await findButtonByText('处理结果').trigger('click')
    await flushPromises()

    expect(wrapper.getComponent(ElDialog).props('modelValue')).toBe(true)
    expect(findRefreshButton().props('loading')).toBe(false)
    expect(wrapper.text()).toContain('after-reactivate.mkv')

    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(200)
    expect(document.body.classList.contains('el-popup-parent--hidden')).toBe(false)
  })
})
