import { createDeferred as deferred } from '../support/deferred'
import axios, { AxiosError, CanceledError, type InternalAxiosRequestConfig } from 'axios'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { ElMessage, ElMessageBox, type MessageBoxData } from 'element-plus'
import { defineComponent, h, KeepAlive, ref, type PropType } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppDownloadQueue from '@/views/queues/AppDownloadQueue.vue'
import AppUploadQueue from '@/views/queues/AppUploadQueue.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import { httpKey } from '@/http/client'
import { markAuthInvalidationHandled } from '@/http/errors'

const mocks = vi.hoisted(() => ({
  events: new Map<
    string,
    { event: (data: Record<string, unknown>) => void; reconnect?: () => void }
  >(),
}))
vi.mock('@/composables/useRealtimeEvents', () => ({
  useRealtimeEvent: (
    type: string,
    event: (data: Record<string, unknown>) => void,
    reconnect?: () => void,
  ) => {
    mocks.events.set(type, { event, reconnect })
  },
}))

const rows = [
  {
    id: '1',
    file_name: 'pending.mkv',
    status: 0,
    source: 'strm_sync',
    source_type: 'baidu',
    remote_file_id: 'file-1',
    remote_full_path: '/movies/pending.mkv',
  },
  {
    id: '2',
    file_name: 'done.mkv',
    status: 2,
    source: 'strm_sync',
    source_type: 'baidu',
    remote_file_id: 'file-2',
    remote_full_path: '/movies/done.mkv',
  },
]
const queueStatus = {
  running: true,
  pending: 1,
  processing: 0,
  completed: 1,
  failed: 0,
  cancelled: 0,
  total: 2,
}
const listData = () => ({
  list: rows.map((row) => ({ ...row })),
  total: 2,
  queue_status: { ...queueStatus },
})
const ok = (data: unknown = null) => ({ status: 200, data })
interface Reply {
  status: number
  data?: unknown
  message?: string
  error_code?: string
  instance?: string
}
type Handler = (config: InternalAxiosRequestConfig) => Reply | Promise<Reply>
const popoverStub = defineComponent({
  name: 'ElPopover',
  props: {
    visible: { type: Boolean, default: false },
    disabled: { type: Boolean, default: false },
  },
  emits: ['update:visible'],
  setup: (props, { slots, emit }) => {
    return () =>
      h('span', { class: 'el-popover-stub' }, [
        h(
          'span',
          {
            class: 'el-popover-stub__reference',
            onClick: () => {
              if (!props.disabled) emit('update:visible', !props.visible)
            },
          },
          slots.reference?.(),
        ),
        props.visible ? h('div', { class: 'el-popover-stub__content' }, slots.default?.()) : null,
      ])
  },
})

const segmentedStub = defineComponent({
  name: 'ElSegmented',
  props: {
    modelValue: { type: [Number, String, Boolean], default: undefined },
    options: { type: Array, default: () => [] },
  },
  emits: ['update:modelValue', 'change'],
  setup: () => () => h('div', { class: 'el-segmented-stub' }),
})

const tableStub = defineComponent({
  props: { data: { type: Array as PropType<typeof rows>, default: () => [] } },
  setup: (props, { expose }) => {
    expose({ doLayout: () => {} })
    return () =>
      h(
        'div',
        { class: 'queue-rows' },
        props.data.map((row) =>
          h('div', `${row.file_name}:${row.status}:${row.remote_full_path}:${row.remote_file_id}`),
        ),
      )
  },
})

enableAutoUnmount(afterEach)
beforeEach(() => {
  sessionStorage.clear()
  vi.useFakeTimers()
  vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
  vi.spyOn(console, 'error').mockImplementation(() => {})
  vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as MessageBoxData)
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  mocks.events.clear()
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

const failure =
  (kind: string): Handler =>
  (config) => {
    if (kind === 'network' || kind === 'timeout') {
      throw new AxiosError(
        'secret token from transport',
        kind === 'network' ? 'ERR_NETWORK' : 'ETIMEDOUT',
        config,
      )
    }
    if (kind === 'cancel') throw new CanceledError('secret', config)
    if (kind === '401') {
      const error = new AxiosError('secret', 'ERR_BAD_REQUEST', config, undefined, {
        status: 401,
        statusText: '',
        headers: {},
        config,
        data: {
          status: 401,
          message: 'secret',
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
      })
      markAuthInvalidationHandled(error)
      throw error
    }
    return {
      status: kind === 'origin' || kind === 'csrf' ? 403 : 409,
      message:
        kind === 'business' ? '队列正忙' : 'secret token and https://private.test/?token=secret',
      error_code:
        kind === 'origin'
          ? 'REQUEST_ORIGIN_INVALID'
          : kind === 'csrf'
            ? 'CSRF_TOKEN_INVALID'
            : 'TEST_REQUEST_FAILED',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    }
  }

describe.each([
  { component: AppDownloadQueue, queue: 'download', label: '下载' },
  { component: AppUploadQueue, queue: 'upload', label: '上传' },
])('$label 队列真实 API 交互', ({ component, queue, label }) => {
  const setup = (cached = false, initialListHandler?: Handler) => {
    const handlers: { list: Handler; status: Handler; write: Handler } = {
      list: initialListHandler ?? (() => ok(listData())),
      status: () => ok(queueStatus),
      write: () => ok(),
    }
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      const handler =
        config.method === 'post'
          ? handlers.write
          : config.url?.endsWith('/status')
            ? handlers.status
            : handlers.list
      const responseBody = await handler(config)
      return {
        config,
        status: (responseBody as { status: number }).status,
        statusText: '',
        headers: {},
        data: responseBody,
      }
    })
    const visible = ref(true)
    const host = defineComponent({
      setup: () => () => h(KeepAlive, () => (visible.value ? h(component) : h('div'))),
    })
    const wrapper = shallowMount(cached ? host : component, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          TransferQueueToolbar: false,
          StatusFilterBar: false,
          InlineConfirmPopover: false,
          ElPopover: popoverStub,
          ElSegmented: segmentedStub,
          ElButton: false,
          ElTable: tableStub,
          KeepAlive: false,
          ...(cached ? { AppDownloadQueue: false, AppUploadQueue: false } : {}),
        },
      },
    })
    const button = (name: string) =>
      wrapper.findAll('button').find((item) => item.text().trim() === name)!
    const confirmInlineAction = async (triggerLabel: string, confirmLabel: string) => {
      await button(triggerLabel).trigger('click')
      await flushPromises()
      await button(confirmLabel).trigger('click')
      await flushPromises()
    }
    const calls = (method: string) =>
      adapter.mock.calls.filter(([config]) => config.method === method)
    return { wrapper, handlers, adapter, button, confirmInlineAction, calls, visible }
  }

  it.each([
    ['origin', '域名、协议和端口'],
    ['csrf', '刷新页面'],
    ['business', '队列正忙'],
    ['network', '无法获取服务器响应'],
    ['timeout', '操作结果尚未确认'],
  ])(
    '%s mutation failure keeps rows and does not refresh or report success',
    async (kind, message) => {
      const state = setup()
      await flushPromises()
      const before = state.wrapper.get('.queue-rows').text()
      state.handlers.write = failure(kind)
      await state.button('清空等待').trigger('click')
      await flushPromises()
      expect(state.wrapper.get('.queue-rows').text()).toBe(before)
      expect(state.calls('post')).toHaveLength(1)
      expect(state.calls('get')).toHaveLength(2)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(expect.stringContaining(message))
      expect(state.button('清空等待').attributes('disabled')).toBeUndefined()
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
      expect(JSON.stringify(vi.mocked(ElMessage.error).mock.calls)).not.toContain('secret')
    },
  )

  it('exposes verified business reasons and keeps retry failure distinct from success', async () => {
    const state = setup()
    await flushPromises()
    state.handlers.write = () => ({
      status: 400,
      message: `重试失败的${label}任务失败`,
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await state.confirmInlineAction('重试失败', '重试')
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      `重试失败任务时出错：重试失败的${label}任务失败`,
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(state.calls('get')).toHaveLength(2)
  })

  it.each(['cancel', '401'])('silences %s on mutation and both snapshot stages', async (kind) => {
    for (const stage of ['write', 'list', 'status'] as const) {
      const state = setup()
      await flushPromises()
      state.handlers[stage] = failure(kind)
      await state.button('清空等待').trigger('click')
      await flushPromises()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(state.button('清空等待').attributes('disabled')).toBeUndefined()
      if (stage === 'write') expect(state.calls('get')).toHaveLength(2)
      state.wrapper.unmount()
    }
    expect(console.error).not.toHaveBeenCalled()
  })

  it.each(['list', 'status'])(
    'reports a failed %s refresh once after a successful clear',
    async (stage) => {
      const state = setup()
      await flushPromises()
      state.handlers[stage as 'list' | 'status'] = failure('network')
      await state.button('清空等待').trigger('click')
      await flushPromises()
      expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('队列已清空')
      expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
        expect.stringMatching(/操作已成功，但刷新队列快照失败.*无法获取服务器响应/),
      )
      expect(state.calls('post')).toHaveLength(1)
      expect(state.button('清空等待').attributes('disabled')).toBeUndefined()
      if (stage === 'list') {
        expect(state.wrapper.get('.queue-rows').text()).not.toContain('pending.mkv')
        expect(state.wrapper.get('.queue-rows').text()).toContain('done.mkv')
        expect(state.wrapper.getComponent(ResponsivePagination).props('total')).toBe(1)
      }
    },
  )

  it('treats an request failure during refresh as a snapshot failure', async () => {
    const state = setup()
    await flushPromises()
    state.handlers.list = failure('business')
    await state.button('全部暂停').trigger('click')
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('已暂停所有任务')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '操作已成功，但刷新队列快照失败，请手动刷新。',
    )
    expect(state.wrapper.get('.queue-rows').text()).toContain('pending.mkv')
  })

  it('preserves filters and rows on ordinary refresh failure with classified feedback', async () => {
    const state = setup()
    await flushPromises()
    const before = state.wrapper.get('.queue-rows').text()
    state.handlers.list = failure('csrf')
    const segmented = state.wrapper.getComponent({ name: 'ElSegmented' })
    segmented.vm.$emit('update:modelValue', 3)
    segmented.vm.$emit('change', 3)
    await flushPromises()
    expect(state.wrapper.get('.queue-rows').text()).toBe(before)
    expect(state.wrapper.getComponent({ name: 'ElSegmented' }).props('modelValue')).toBe(3)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(expect.stringContaining('刷新页面'))
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('coalesces in-flight changes and applies only the latest filtered snapshot', async () => {
    const state = setup()
    await flushPromises()
    const old = deferred<Reply>()
    state.handlers.list = () => old.promise
    await state.button('刷新').trigger('click')
    const segmented = state.wrapper.getComponent({ name: 'ElSegmented' })
    segmented.vm.$emit('update:modelValue', 3)
    segmented.vm.$emit('change', 3)
    state.wrapper.getComponent(ResponsivePagination).vm.$emit('current-change', 2)
    await flushPromises()
    expect(state.calls('get')).toHaveLength(3)
    state.handlers.list = () =>
      ok({ ...listData(), list: [{ ...rows[1], file_name: 'latest.mkv' }], total: 21 })
    old.resolve({
      status: 400,
      message: 'secret obsolete failure',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    expect(state.calls('get')).toHaveLength(4)
    expect(state.adapter.mock.calls.at(-1)![0].params).toEqual({
      page: 2,
      page_size: 20,
      status: 3,
    })
    expect(state.wrapper.get('.queue-rows').text()).toContain('latest.mkv')
    expect(state.wrapper.get('.queue-rows').text()).not.toContain('pending.mkv')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('shares an existing refresh with mutation reload and reports the final error once', async () => {
    const state = setup()
    await flushPromises()
    const old = deferred<Reply>()
    state.handlers.list = () => old.promise
    await state.button('刷新').trigger('click')
    await state.button('清空等待').trigger('click')
    await flushPromises()
    expect(state.button('清空等待').attributes('disabled')).toBeDefined()
    state.handlers.list = failure('network')
    old.resolve(ok(listData()))
    await flushPromises()
    expect(state.calls('get')).toHaveLength(4)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      expect.stringContaining('操作已成功，但刷新队列快照失败'),
    )
    expect(ElMessage.success).toHaveBeenCalledOnce()
    expect(state.button('清空等待').attributes('disabled')).toBeUndefined()
  })

  it('ignores deferred mutation success after cached page deactivation', async () => {
    const state = setup(true)
    await flushPromises()
    expect(state.wrapper.get('.queue-rows').text()).toContain('pending.mkv')
    const response = deferred<Reply>()
    state.handlers.write = () => response.promise
    await state.button('清空等待').trigger('click')
    await flushPromises()
    state.visible.value = false
    await flushPromises()
    response.resolve(ok())
    await flushPromises()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(state.calls('get')).toHaveLength(2)
    state.visible.value = true
    await flushPromises()
    expect(state.calls('get')).toHaveLength(4)
    expect(state.button('清空等待').attributes('disabled')).toBeUndefined()
  })

  it('reports the current page refresh after a previous mutation context was deactivated', async () => {
    const state = setup(true)
    await flushPromises()
    const old = deferred<Reply>()
    state.handlers.list = () => old.promise
    await state.button('清空等待').trigger('click')
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('队列已清空')
    state.visible.value = false
    await flushPromises()
    state.visible.value = true
    await flushPromises()
    state.handlers.list = failure('network')
    old.resolve(ok(listData()))
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '无法获取服务器响应，请检查网络连接、服务状态或访问配置',
    )
    expect(state.calls('get')).toHaveLength(5)
    expect(state.button('清空等待').attributes('disabled')).toBeUndefined()
  })

  it.each([
    ['全部暂停', 'stop', '已暂停所有任务', null],
    ['全部恢复', 'start', '已恢复所有任务', null],
    ['清空等待', 'clear-pending', '队列已清空', null],
    ['清空完成/失败', 'clear-success-failed', '队列已清空', '清空'],
    [
      '重试失败',
      'retry-failed',
      queue === 'upload' ? '已开始重试所有失败任务' : '失败任务已重新加入队列',
      '重试',
    ],
  ])(
    '%s keeps its endpoint, success message and authoritative refresh',
    async (name, endpoint, message, inlineConfirmLabel) => {
      const state = setup()
      if (name === '全部恢复') {
        state.handlers.list = () =>
          ok({ ...listData(), queue_status: { ...queueStatus, running: false } })
        state.handlers.status = () => ok(false)
      }
      await flushPromises()
      if (name === '全部恢复') {
        await state.button('刷新').trigger('click')
        await flushPromises()
      }
      const before = state.calls('get').length
      if (inlineConfirmLabel) {
        await state.confirmInlineAction(name, inlineConfirmLabel)
        expect(ElMessageBox.confirm).not.toHaveBeenCalled()
      } else {
        await state.button(name).trigger('click')
        await flushPromises()
        if (endpoint === 'clear-pending') {
          expect(ElMessageBox.confirm).toHaveBeenCalledOnce()
        }
      }
      expect(state.calls('post')).toHaveLength(1)
      expect(state.calls('post')[0]![0].url).toBe(`/api/${queue}/queue/${endpoint}`)
      expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith(message)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(state.calls('get')).toHaveLength(before + (endpoint === 'clear-pending' ? 2 : 1))
    },
  )

  it('清空完成/失败与重试失败通过 InlineConfirmPopover 取消或 Esc 关闭时不发请求', async () => {
    const state = setup()
    await flushPromises()

    await state.button('清空完成/失败').trigger('click')
    await flushPromises()
    expect(state.wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    await state.button('取消').trigger('click')
    await flushPromises()
    expect(state.wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(state.calls('post')).toHaveLength(0)

    await state.button('重试失败').trigger('click')
    await flushPromises()
    expect(state.wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(state.wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(state.calls('post')).toHaveLength(0)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
  })

  it('retains the visible-page fallback and realtime snapshot triggers', async () => {
    const state = setup()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(state.calls('get')).toHaveLength(3)
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(10000)
    expect(state.calls('get')).toHaveLength(3)
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(state.calls('get')).toHaveLength(4)
    mocks.events.get(`${queue}_queue_changed`)!.event({ reason: 'created' })
    await flushPromises()
    expect(state.calls('get')).toHaveLength(5)
    mocks.events.get(`${queue}_queue_status_changed`)!.reconnect!()
    await flushPromises()
    expect(state.calls('get')).toHaveLength(6)
    state.wrapper.unmount()
    await vi.advanceTimersByTimeAsync(10000)
    expect(state.calls('get')).toHaveLength(6)
  })

  it('隐藏标签页收到 statusChangedEvent 或重连通知时不发快照请求也不重建轮询', async () => {
    const state = setup()
    await flushPromises()
    const baselineGets = state.calls('get').length

    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    document.dispatchEvent(new Event('visibilitychange'))

    mocks.events.get(`${queue}_queue_status_changed`)!.event({ running: false })
    mocks.events.get(`${queue}_queue_status_changed`)!.reconnect!()
    await flushPromises()
    expect(state.calls('get')).toHaveLength(baselineGets)

    await vi.advanceTimersByTimeAsync(10000)
    expect(state.calls('get')).toHaveLength(baselineGets)
  })

  it('高频 SSE 到达时合并补读且不丢弃在途 HTTP 快照，首刷遮罩可正常解除', async () => {
    const firstSnapshot = deferred<Reply>()
    const followUpSnapshot = deferred<Reply>()
    let listCallCount = 0
    const state = setup(false, () => {
      listCallCount += 1
      return listCallCount === 1 ? firstSnapshot.promise : followUpSnapshot.promise
    })
    const isInitialOverlayVisible = () => {
      const mask = state.wrapper.find('.el-loading-mask')
      return mask.exists() && mask.isVisible()
    }
    const toolbar = () => state.wrapper.getComponent({ name: 'TransferQueueToolbar' })
    const flushLoadingState = async () => {
      await flushPromises()
      await vi.advanceTimersByTimeAsync(400)
      await flushPromises()
    }

    // 首刷在途：200ms 内抑制加载遮罩闪烁，超过 200ms 后展示首屏加载遮罩，不进入后台刷新态
    await flushPromises()
    expect(listCallCount).toBe(1)
    expect(isInitialOverlayVisible()).toBe(false)
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()
    expect(isInitialOverlayVisible()).toBe(true)
    expect(toolbar().props('backgroundRefreshing')).toBe(false)

    // 首刷在途期间连续到达多条结构性 SSE 与状态事件：不能废弃 firstSnapshot，也不并发新请求
    mocks.events.get(`${queue}_queue_changed`)!.event({ reason: 'created' })
    mocks.events.get(`${queue}_queue_changed`)!.event({ reason: 'updated' })
    mocks.events.get(`${queue}_queue_status_changed`)!.event({ running: true })
    await flushPromises()
    expect(listCallCount).toBe(1)

    firstSnapshot.resolve(
      ok({
        ...listData(),
        list: [{ ...rows[0], file_name: 'in-flight-applied.mkv' }],
        total: 1,
      }),
    )
    await flushLoadingState()

    // 首刷快照必须先被立即应用并解除首屏遮罩，合并后的补读走后台静默刷新
    expect(state.wrapper.get('.queue-rows').text()).toContain('in-flight-applied.mkv')
    expect(isInitialOverlayVisible()).toBe(false)
    expect(toolbar().props('backgroundRefreshing')).toBe(true)
    expect(listCallCount).toBe(2)

    followUpSnapshot.resolve(
      ok({
        ...listData(),
        list: [{ ...rows[1], file_name: 'converged.mkv' }],
        total: 1,
      }),
    )
    await flushLoadingState()
    expect(state.wrapper.get('.queue-rows').text()).toContain('converged.mkv')
    expect(isInitialOverlayVisible()).toBe(false)
    expect(toolbar().props('backgroundRefreshing')).toBe(false)
  })

  it('total 缩小时钳位页码并单次重载目标页（防死循环），total 归零后复位到第 1 页', async () => {
    const state = setup()
    state.handlers.list = () => ok({ ...listData(), total: 50 })
    await flushPromises()

    state.wrapper.getComponent(ResponsivePagination).vm.$emit('current-change', 3)
    await flushPromises()
    expect(state.adapter.mock.calls.at(-1)![0].params).toEqual({
      page: 3,
      page_size: 20,
      status: -1,
    })

    // 列表总数从 50 缩至 25：第 3 页溢出 -> 钳位到第 2 页并单次重载；
    // 若重载响应再次返回更小 total（10），防死循环保护应停止继续自动重载。
    const listCallsBeforeClamp = state.adapter.mock.calls.filter(([config]) =>
      config.url?.endsWith(`/${queue}/queue`),
    ).length
    let clampReplyIndex = 0
    state.handlers.list = () => {
      clampReplyIndex += 1
      if (clampReplyIndex === 1) {
        return ok({ ...listData(), list: [], total: 25 })
      }
      return ok({ ...listData(), list: [{ ...rows[1], file_name: 'clamped.mkv' }], total: 10 })
    }
    await state.button('刷新').trigger('click')
    await flushPromises()

    const listCallsAfterClamp = state.adapter.mock.calls.filter(([config]) =>
      config.url?.endsWith(`/${queue}/queue`),
    )
    expect(listCallsAfterClamp).toHaveLength(listCallsBeforeClamp + 2)
    expect(listCallsAfterClamp.at(-2)![0].params).toEqual({
      page: 3,
      page_size: 20,
      status: -1,
    })
    expect(listCallsAfterClamp.at(-1)![0].params).toEqual({
      page: 2,
      page_size: 20,
      status: -1,
    })
    expect(state.wrapper.get('.queue-rows').text()).toContain('clamped.mkv')

    // total 归零时复位 currentPage 到 1 且不额外补发请求，后续有新任务时从第 1 页读取
    const listCallsBeforeEmpty = listCallsAfterClamp.length
    state.handlers.list = () => ok({ ...listData(), list: [], total: 0 })
    await state.button('刷新').trigger('click')
    await flushPromises()
    expect(
      state.adapter.mock.calls.filter(([config]) => config.url?.endsWith(`/${queue}/queue`)),
    ).toHaveLength(listCallsBeforeEmpty + 1)
    expect(state.wrapper.findComponent(ResponsivePagination).exists()).toBe(false)

    state.handlers.list = () =>
      ok({ ...listData(), list: [{ ...rows[0], file_name: 'new-item.mkv' }], total: 1 })
    await state.button('刷新').trigger('click')
    await flushPromises()
    const lastListCall = state.adapter.mock.calls
      .filter(([config]) => config.url?.endsWith(`/${queue}/queue`))
      .at(-1)!
    expect(lastListCall[0].params).toEqual({
      page: 1,
      page_size: 20,
      status: -1,
    })
    expect(state.wrapper.get('.queue-rows').text()).toContain('new-item.mkv')
  })

  it('首屏加载失败或停用丢弃后保持未就绪态，重试期间仍显示首屏加载遮罩', async () => {
    let initialResponder: Handler = failure('network')
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      const responseBody = config.url?.endsWith('/status')
        ? ok(queueStatus)
        : await initialResponder(config)
      return {
        config,
        status: (responseBody as { status: number }).status,
        statusText: '',
        headers: {},
        data: responseBody,
      }
    })
    const visible = ref(true)
    const host = defineComponent({
      setup: () => () => h(KeepAlive, () => (visible.value ? h(component) : h('div'))),
    })
    const wrapper = shallowMount(host, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          TransferQueueToolbar: false,
          StatusFilterBar: false,
          InlineConfirmPopover: false,
          ElPopover: popoverStub,
          ElSegmented: segmentedStub,
          ElButton: false,
          ElTable: tableStub,
          KeepAlive: false,
          AppDownloadQueue: false,
          AppUploadQueue: false,
        },
      },
    })
    const findRefresh = () =>
      wrapper.findAll('button').find((item) => item.text().trim() === '刷新')!
    const isInitialOverlayVisible = () => {
      const mask = wrapper.find('.el-loading-mask')
      return mask.exists() && mask.isVisible()
    }
    const toolbar = () => wrapper.getComponent({ name: 'TransferQueueToolbar' })

    const flushLoadingState = async () => {
      await flushPromises()
      await vi.advanceTimersByTimeAsync(400)
      await flushPromises()
    }

    await flushLoadingState()
    expect(isInitialOverlayVisible()).toBe(false)
    expect(toolbar().props('backgroundRefreshing')).toBe(false)

    // 重试挂起：由于首屏失败未置 hasLoaded = true，点击刷新在延迟后仍显示首屏遮罩而非后台静默刷新
    const retryPending = deferred<Reply>()
    initialResponder = () => retryPending.promise
    await findRefresh().trigger('click')
    expect(isInitialOverlayVisible()).toBe(false)
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()
    expect(isInitialOverlayVisible()).toBe(true)
    expect(toolbar().props('backgroundRefreshing')).toBe(false)

    // 在途期间失活并将迟到响应作为 stale 丢弃，重新激活仍应显示首屏加载遮罩
    visible.value = false
    await flushPromises()
    retryPending.resolve(ok(listData()))
    await flushLoadingState()

    const reactivatedPending = deferred<Reply>()
    initialResponder = () => reactivatedPending.promise
    visible.value = true
    await flushPromises()
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()
    expect(isInitialOverlayVisible()).toBe(true)
    expect(toolbar().props('backgroundRefreshing')).toBe(false)

    reactivatedPending.resolve(ok(listData()))
    await flushLoadingState()
    expect(isInitialOverlayVisible()).toBe(false)
    expect(toolbar().props('backgroundRefreshing')).toBe(false)

    // 有效快照应用后，再次刷新走后台静默刷新，不再开启首屏遮罩
    const bgPending = deferred<Reply>()
    initialResponder = () => bgPending.promise
    await findRefresh().trigger('click')
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()
    expect(isInitialOverlayVisible()).toBe(false)
    expect(toolbar().props('backgroundRefreshing')).toBe(true)
    bgPending.resolve(ok(listData()))
    await flushLoadingState()
    expect(toolbar().props('backgroundRefreshing')).toBe(false)
  })

  it('有旧行时切换筛选/分页展示顶部 2px 进度条与表体降暗，不盖全表遮罩并在返回后原子替换', async () => {
    const state = setup()
    await flushPromises()

    const nextPage = deferred<Reply>()
    state.handlers.list = () => nextPage.promise
    const segmented = state.wrapper.getComponent({ name: 'ElSegmented' })
    segmented.vm.$emit('update:modelValue', 3)
    segmented.vm.$emit('change', 3)
    await flushPromises()

    expect(state.wrapper.find('.qms-refresh-bar').exists()).toBe(true)
    expect(state.wrapper.find('.qms-refresh-dimmed').exists()).toBe(true)
    expect(state.wrapper.get('.queue-rows').text()).toContain('pending.mkv')
    await vi.advanceTimersByTimeAsync(250)
    await flushPromises()
    const mask = state.wrapper.find('.el-loading-mask')
    expect(mask.exists() && mask.isVisible()).toBe(false)

    nextPage.resolve(
      ok({
        ...listData(),
        list: [{ ...rows[1], file_name: 'failed-only.mkv', status: 3 }],
        total: 1,
      }),
    )
    await flushPromises()
    expect(state.wrapper.find('.qms-refresh-bar').exists()).toBe(false)
    expect(state.wrapper.find('.qms-refresh-dimmed').exists()).toBe(false)
    expect(state.wrapper.get('.queue-rows').text()).toContain('failed-only.mkv')
    expect(state.wrapper.get('.queue-rows').text()).not.toContain('pending.mkv')
  })

  if (queue === 'upload') {
    it('仅 progress、phase_changed 与 source_cleanup_changed 走局部合并，其他原因触发权威快照刷新', async () => {
      const state = setup()
      await flushPromises()
      const baselineGets = state.calls('get').length

      // progress 事件：局部合并进度与状态，不发额外列表请求
      mocks.events.get('upload_queue_changed')!.event({
        reason: 'progress',
        task_id: '1',
        status: 1,
        progress_percent: 55,
      })
      await flushPromises()
      expect(state.calls('get')).toHaveLength(baselineGets)
      expect(state.wrapper.get('.queue-rows').text()).toContain('pending.mkv:1:')

      // phase_changed 事件：非节流局部合并阶段与显式 0 清零等待字段，不发额外列表请求
      mocks.events.get('upload_queue_changed')!.event({
        reason: 'phase_changed',
        task_id: '1',
        upload_phase: 'rapid_waiting',
        rapid_wait_attempts: 0,
        rapid_wait_until: 0,
      })
      await flushPromises()
      expect(state.calls('get')).toHaveLength(baselineGets)

      // source_cleanup_changed 事件：局部合并源文件清理字段，不发额外列表请求
      mocks.events.get('upload_queue_changed')!.event({
        reason: 'source_cleanup_changed',
        task_id: '1',
        source_deleted_at: 1700000000,
      })
      await flushPromises()
      expect(state.calls('get')).toHaveLength(baselineGets)

      // 其他原因即使携带局部字段，也必须触发权威快照刷新
      mocks.events.get('upload_queue_changed')!.event({
        reason: 'completed',
        task_id: '1',
        status: 2,
        progress_percent: 100,
      })
      await flushPromises()
      expect(state.calls('get')).toHaveLength(baselineGets + 1)
    })

    it('在途 HTTP 快照返回时不被旧 progress SSE 回退或误删，且不触发额外请求', async () => {
      const state = setup()
      await flushPromises()

      const pendingSnapshot = deferred<Reply>()
      state.handlers.list = () => pendingSnapshot.promise
      const getsBefore = state.calls('get').length

      // 切换筛选到已完成（status=2），在 HTTP 快照返回前收到较早的 progress SSE（status=1）
      const segmented = state.wrapper.getComponent({ name: 'ElSegmented' })
      segmented.vm.$emit('update:modelValue', 2)
      segmented.vm.$emit('change', 2)
      await flushPromises()
      expect(state.calls('get')).toHaveLength(getsBefore + 1)

      mocks.events.get('upload_queue_changed')!.event({
        reason: 'progress',
        task_id: '1',
        status: 1,
        progress_percent: 60,
        source_cleanup_status: 'pending',
        source_deleted_at: 0,
      })
      await flushPromises()

      // 权威终态 HTTP 快照返回：不应被旧 progress patch 回退或因 statusFilter=2 误删行，也不应额外补发请求
      pendingSnapshot.resolve(
        ok({
          ...listData(),
          list: [
            {
              ...rows[0],
              status: 2,
              progress_percent: 100,
              source_cleanup_status: 'completed',
              source_deleted_at: 1700001234,
            },
          ],
          total: 1,
          queue_status: { ...queueStatus, pending: 0, processing: 0, completed: 2 },
        }),
      )
      await flushPromises()

      expect(state.calls('get')).toHaveLength(getsBefore + 1)
      const renderedRows = state.wrapper.getComponent(tableStub).props('data') as Array<
        Record<string, unknown>
      >
      expect(renderedRows).toHaveLength(1)
      expect(renderedRows[0]).toMatchObject({
        id: '1',
        status: 2,
        progress_percent: 100,
        source_cleanup_status: 'completed',
        source_deleted_at: 1700001234,
      })
    })

    it('在途 HTTP 期间收到 source_cleanup_changed 时合并触发单次权威补读并收敛到 completed', async () => {
      const state = setup()
      await flushPromises()

      const firstSnapshot = deferred<Reply>()
      const followUpSnapshot = deferred<Reply>()
      let listCallIndex = 0
      state.handlers.list = () => {
        listCallIndex += 1
        return listCallIndex === 1 ? firstSnapshot.promise : followUpSnapshot.promise
      }
      const getsBefore = state.calls('get').length

      // 结构性 completed 事件触发快照拉取（模拟服务端此时读库仍为 source_cleanup_status='pending'）
      mocks.events.get('upload_queue_changed')!.event({
        reason: 'completed',
        task_id: '1',
        status: 2,
      })
      await flushPromises()
      expect(state.calls('get')).toHaveLength(getsBefore + 1)

      // HTTP 在途期间收到 source_cleanup_changed（多次也只合并为一次权威补读）
      mocks.events.get('upload_queue_changed')!.event({
        reason: 'source_cleanup_changed',
        task_id: '1',
        source_cleanup_status: 'completed',
        source_deleted_at: 1700001234,
      })
      mocks.events.get('upload_queue_changed')!.event({
        reason: 'source_cleanup_changed',
        task_id: '1',
        source_cleanup_status: 'completed',
        source_deleted_at: 1700001234,
      })
      await flushPromises()
      expect(state.calls('get')).toHaveLength(getsBefore + 1)

      // 较旧快照返回 pending，随后自动发起单次合并补读
      firstSnapshot.resolve(
        ok({
          ...listData(),
          list: [
            {
              ...rows[0],
              status: 2,
              progress_percent: 100,
              source_cleanup_status: 'pending',
              source_deleted_at: 0,
            },
            rows[1],
          ],
          queue_status: { ...queueStatus, pending: 0, processing: 0, completed: 2 },
        }),
      )
      await flushPromises()
      expect(state.calls('get')).toHaveLength(getsBefore + 2)

      followUpSnapshot.resolve(
        ok({
          ...listData(),
          list: [
            {
              ...rows[0],
              status: 2,
              progress_percent: 100,
              source_cleanup_status: 'completed',
              source_deleted_at: 1700001234,
            },
            rows[1],
          ],
          queue_status: { ...queueStatus, pending: 0, processing: 0, completed: 2 },
        }),
      )
      await flushPromises()

      expect(state.calls('get')).toHaveLength(getsBefore + 2)
      const renderedRows = state.wrapper.getComponent(tableStub).props('data') as Array<
        Record<string, unknown>
      >
      expect(renderedRows[0]).toMatchObject({
        id: '1',
        status: 2,
        progress_percent: 100,
        source_cleanup_status: 'completed',
        source_deleted_at: 1700001234,
      })
    })
  }
})
