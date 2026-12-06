// @vitest-environment happy-dom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import axios from 'axios'
import { ElMessage } from 'element-plus'
import { defineComponent, h } from 'vue'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import DirectoryOperations from '@/components/shell/DirectoryOperations.vue'
import {
  fetchDirectoryOperation,
  fetchDirectoryOperations,
  readDirectoryOperationSubmission,
  type DirectoryOperation,
} from '@/api/directoryOperations'
import { useDirectoryOperationRefresh } from '@/composables/useDirectoryOperationRefresh'
import {
  emitDirectoryOperationSubmitted,
  onDirectoryOperationCompleted,
  resetDirectoryOperationsBus,
} from '@/composables/useDirectoryOperationsBus'
import { httpKey } from '@/http/client'
import { HttpResponseError } from '@/http/errors'
import { on as subscribeRealtime, realtimeConnectionState } from '@/composables/useRealtimeEvents'
import { createDeferred } from '../support/deferred'

vi.mock('@/composables/useRealtimeEvents', async () => ({
  realtimeConnectionState: (await import('vue')).ref('disconnected'),
  on: vi.fn(),
}))

vi.mock('@/api/directoryOperations', async (original) => ({
  ...(await original<{
    fetchDirectoryOperation: typeof fetchDirectoryOperation
    fetchDirectoryOperations: typeof fetchDirectoryOperations
  }>()),
  fetchDirectoryOperation: vi.fn(),
  fetchDirectoryOperations: vi.fn(),
}))

const operation = (status: DirectoryOperation['status']): DirectoryOperation => ({
  id: 7,
  kind: 'sync_save',
  target_id: 12,
  status,
  created_at: 1,
  updated_at: 1,
  result: { data: null, message: 'fixture: saved', warnings: [] },
})

const createTestRouter = async (initialPath = '/sync-directories'): Promise<Router> => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/settings/user', name: 'settings-user', component: { template: '<div />' } },
      { path: '/sync-directories', name: 'sync-directories', component: { template: '<div />' } },
      {
        path: '/sync-directory/edit/:id',
        name: 'sync-directory-edit',
        component: { template: '<div />' },
      },
      { path: '/scrape-pathes', name: 'scrape-pathes', component: { template: '<div />' } },
    ],
  })
  await router.push(initialPath)
  await router.isReady()
  return router
}

const setDocumentHidden = (hidden: boolean) => {
  Object.defineProperty(document, 'hidden', { configurable: true, value: hidden })
}

describe('目录操作结果', () => {
  let wrapper: VueWrapper | undefined
  let unsubscribeMocks: ReturnType<typeof vi.fn>[] = []

  beforeEach(() => {
    realtimeConnectionState.value = 'disconnected'
    setDocumentHidden(false)
    resetDirectoryOperationsBus()
    unsubscribeMocks = []
    vi.useFakeTimers()
    vi.mocked(fetchDirectoryOperation).mockReset()
    vi.mocked(fetchDirectoryOperations).mockReset()
    vi.mocked(subscribeRealtime)
      .mockReset()
      .mockImplementation(() => {
        const unsub = vi.fn()
        unsubscribeMocks.push(unsub)
        return unsub
      })
  })

  afterEach(() => {
    wrapper?.unmount()
    wrapper = undefined
    setDocumentHidden(false)
    resetDirectoryOperationsBus()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  const show = async (initialPath = '/sync-directories') => {
    const router = await createTestRouter(initialPath)
    wrapper = mount(DirectoryOperations, {
      global: {
        plugins: [router],
        provide: { [httpKey as symbol]: axios.create() },
        stubs: { ElButton: true },
      },
    })
    return { wrapper, router }
  }

  it('静态非目录路由且无待追踪操作时不建立 SSE 订阅也不查询记录', async () => {
    await show('/settings/user')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(60000)
    expect(subscribeRealtime).not.toHaveBeenCalled()
    expect(fetchDirectoryOperations).not.toHaveBeenCalled()
  })

  it('进入目录路由按需订阅 SSE，离开且无未完成操作时自动退订释放连接', async () => {
    vi.mocked(fetchDirectoryOperations).mockResolvedValue([])
    const { router } = await show('/settings/user')
    await flushPromises()
    expect(subscribeRealtime).not.toHaveBeenCalled()

    await router.push('/sync-directories')
    await flushPromises()
    expect(subscribeRealtime).toHaveBeenCalledTimes(1)
    expect(subscribeRealtime).toHaveBeenCalledWith(
      'directory_operation_changed',
      expect.any(Function),
    )
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)

    await router.push('/settings/user')
    await flushPromises()
    expect(unsubscribeMocks[0]).toHaveBeenCalledOnce()
    await vi.advanceTimersByTimeAsync(60000)
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)
  })

  it('入口和结果隐藏时仍跟踪处理中操作，最终结果到达后静默刷新目录', async () => {
    vi.mocked(fetchDirectoryOperations)
      .mockResolvedValueOnce([operation('running')])
      .mockResolvedValue([operation('completed')])
    const success = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const completed = vi.fn()
    const unsubscribeCompleted = onDirectoryOperationCompleted(completed)
    try {
      await show('/sync-directories')
      await flushPromises()
      expect(wrapper!.text()).toContain('正在处理')
      expect(wrapper!.get('details').isVisible()).toBe(false)
      expect(success).not.toHaveBeenCalled()
      await vi.advanceTimersByTimeAsync(2000)
      await flushPromises()
      expect(wrapper!.text()).toContain('已完成')
      expect(wrapper!.get('details').isVisible()).toBe(false)
      expect(success).not.toHaveBeenCalled()
      expect(completed).toHaveBeenCalledOnce()
    } finally {
      unsubscribeCompleted()
    }
  })

  it('提交操作后跨路由仍跟踪完成、通过总线通知目录页刷新并在终态后释放 SSE', async () => {
    realtimeConnectionState.value = 'connected'
    vi.mocked(fetchDirectoryOperations)
      .mockResolvedValueOnce([operation('running')])
      .mockResolvedValue([operation('completed')])
    const refreshSpy = vi.fn()
    const router = await createTestRouter('/settings/user')
    const Host = defineComponent({
      setup() {
        useDirectoryOperationRefresh(refreshSpy)
        return () => h(DirectoryOperations)
      },
    })
    wrapper = mount(Host, {
      global: {
        plugins: [router],
        provide: { [httpKey as symbol]: axios.create() },
        stubs: { ElButton: true },
      },
    })
    await flushPromises()
    expect(subscribeRealtime).not.toHaveBeenCalled()

    const submission = readDirectoryOperationSubmission({
      status: 202,
      data: {
        status: 202,
        message: 'fixture: accepted',
        data: { operation: operation('pending') },
      },
    })
    expect(submission?.submitted).toBe(true)
    await flushPromises()
    expect(subscribeRealtime).toHaveBeenCalledTimes(1)
    expect(unsubscribeMocks[0]).not.toHaveBeenCalled()

    await router.push('/')
    await flushPromises()
    expect(unsubscribeMocks[0]).not.toHaveBeenCalled()

    const listener = vi.mocked(subscribeRealtime).mock.calls.at(-1)![1]
    listener({ id: 7, status: 'completed' })
    await flushPromises()
    expect(refreshSpy).toHaveBeenCalledOnce()
    expect(unsubscribeMocks[0]).toHaveBeenCalledOnce()
  })

  it('快速完成的操作即使没有读到处理中状态，也会跟踪失败结果但不展示', async () => {
    const failed = operation('failed')
    failed.result.message = 'fixture: invalid directory'
    vi.mocked(fetchDirectoryOperations).mockResolvedValueOnce([]).mockResolvedValue([failed])
    const failure = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    await show('/sync-directories')
    await flushPromises()
    emitDirectoryOperationSubmitted(7)
    await flushPromises()
    expect(wrapper!.text()).toContain('处理失败')
    expect(wrapper!.text()).toContain('fixture: invalid directory')
    expect(wrapper!.get('details').isVisible()).toBe(false)
    expect(failure).not.toHaveBeenCalled()
  })

  it.each(['completed', 'failed'] as const)(
    '已跟踪操作退出最近结果列表后，仍补读 %s 结果并刷新目录',
    async (status) => {
      realtimeConnectionState.value = 'connected'
      const recent = Array.from({ length: 20 }, (_, index) => ({
        ...operation('completed'),
        id: index + 100,
      }))
      vi.mocked(fetchDirectoryOperations)
        .mockResolvedValueOnce([operation('running')])
        .mockResolvedValue(recent)
      vi.mocked(fetchDirectoryOperation).mockResolvedValue(operation(status))
      const notify = vi
        .spyOn(ElMessage, status === 'completed' ? 'success' : 'error')
        .mockImplementation(() => ({ close: vi.fn() }))
      const completed = vi.fn()
      const unsubscribeCompleted = onDirectoryOperationCompleted(completed)
      try {
        await show('/sync-directories')
        await flushPromises()
        const listener = vi.mocked(subscribeRealtime).mock.calls.at(-1)![1]
        listener({ id: 7, status })
        await flushPromises()
        expect(fetchDirectoryOperation).toHaveBeenCalledWith(
          expect.anything(),
          7,
          expect.any(AbortSignal),
        )
        expect(notify).not.toHaveBeenCalled()
        expect(completed).toHaveBeenCalledOnce()
        expect(wrapper!.findAll('li')).toHaveLength(21)
      } finally {
        unsubscribeCompleted()
      }
    },
  )

  it('实时连接正常时不轮询，收到操作事件再查询结果', async () => {
    realtimeConnectionState.value = 'connected'
    vi.mocked(fetchDirectoryOperations).mockResolvedValue([operation('running')])
    await show('/sync-directories')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(60000)
    expect(fetchDirectoryOperations).toHaveBeenCalledOnce()
    const listener = vi.mocked(subscribeRealtime).mock.calls.at(-1)![1]
    listener({ id: 7, status: 'running' })
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)
  })

  it('页面隐藏时暂停轮询，切回可见后立即恢复刷新', async () => {
    vi.mocked(fetchDirectoryOperations).mockResolvedValue([operation('running')])
    await show('/sync-directories')
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)

    setDocumentHidden(true)
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(60000)
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)

    setDocumentHidden(false)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)

    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(3)
  })

  it('查询期间收到终态事件后仍补读，避免旧快照覆盖完成结果', async () => {
    realtimeConnectionState.value = 'connected'
    const first = createDeferred<DirectoryOperation[]>()
    vi.mocked(fetchDirectoryOperations)
      .mockReturnValueOnce(first.promise)
      .mockResolvedValue([operation('completed')])
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    await show('/sync-directories')
    const listener = vi.mocked(subscribeRealtime).mock.calls.at(-1)![1]
    listener({ id: 7, status: 'completed' })
    first.resolve([operation('running')])
    await flushPromises()
    await vi.advanceTimersByTimeAsync(0)
    await flushPromises()
    expect(wrapper!.text()).toContain('已完成')
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)
  })

  it('离开页面取消查询，迟到结果不弹提示也不再轮询', async () => {
    const delayed = createDeferred<DirectoryOperation[]>()
    vi.mocked(fetchDirectoryOperations).mockReturnValue(delayed.promise)
    const success = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    await show('/sync-directories')
    const signal = vi.mocked(fetchDirectoryOperations).mock.calls[0]![1]
    wrapper!.unmount()
    wrapper = undefined
    expect(signal?.aborted).toBe(true)
    expect(unsubscribeMocks[0]).toHaveBeenCalledOnce()
    delayed.resolve([operation('completed')])
    await flushPromises()
    await vi.advanceTimersByTimeAsync(60000)
    expect(fetchDirectoryOperations).toHaveBeenCalledOnce()
    expect(success).not.toHaveBeenCalled()
  })

  it('路由快速切离再返回时，已中止旧请求的 finally 不得清空新请求的并发锁与中止句柄', async () => {
    realtimeConnectionState.value = 'connected'
    const createControllable = () => {
      let resolve!: (value: DirectoryOperation[]) => void
      let reject!: (reason?: unknown) => void
      const promise = new Promise<DirectoryOperation[]>((res, rej) => {
        resolve = res
        reject = rej
      })
      return { promise, resolve, reject }
    }
    const first = createControllable()
    const second = createControllable()
    const third = createControllable()
    vi.mocked(fetchDirectoryOperations)
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise)
      .mockReturnValueOnce(third.promise)
      .mockResolvedValue([])

    const { router } = await show('/sync-directories')
    const firstSignal = vi.mocked(fetchDirectoryOperations).mock.calls[0]![1]
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)

    // 切离目录页中止请求 #1（Promise 尚未落地），随即迅速切回发起请求 #2
    await router.push('/settings/user')
    expect(firstSignal?.aborted).toBe(true)

    await router.push('/sync-directories')
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)
    const secondSignal = vi.mocked(fetchDirectoryOperations).mock.calls[1]![1]
    expect(secondSignal?.aborted).toBe(false)

    // 请求 #1 的 abort reject 异步进入 finally，不能清空请求 #2 的 controller
    first.reject(new DOMException('The operation was aborted.', 'AbortError'))
    await flushPromises()

    // 请求 #2 仍在途时收到新事件应被合并到 refreshAgain，而不是并发发起第 3 个请求
    const listener = vi.mocked(subscribeRealtime).mock.calls.at(-1)![1]
    listener({ id: 7, status: 'running' })
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)

    // 再次切离目录页必须能直接中止请求 #2，证明 #2 的中止句柄未被 #1 的 finally 清空
    await router.push('/settings/user')
    expect(secondSignal?.aborted).toBe(true)
    second.reject(new DOMException('The operation was aborted.', 'AbortError'))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(0)
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)

    // 再次返回后并发互斥与合并补读仍正常工作
    await router.push('/sync-directories')
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(3)
    const latestListener = vi.mocked(subscribeRealtime).mock.calls.at(-1)![1]
    latestListener({ id: 7, status: 'completed' })
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(3)

    third.resolve([])
    await flushPromises()
    await vi.advanceTimersByTimeAsync(0)
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(4)
  })

  it('单条缺失 ID 返回 404 时从追踪集合剔除，不阻塞其它操作完成通知也不永久占用轮询和 SSE', async () => {
    realtimeConnectionState.value = 'connected'
    const notFoundError = new HttpResponseError({
      status: 404,
      data: {
        status: 404,
        data: null,
        message: '记录不存在',
        error_code: 'NOT_FOUND',
        instance: '/request-errors/notfound0000000000000001',
      },
    })
    const completedOp: DirectoryOperation = {
      ...operation('completed'),
      id: 8,
    }
    vi.mocked(fetchDirectoryOperations).mockResolvedValue([])
    vi.mocked(fetchDirectoryOperation).mockImplementation(async (_http, id) => {
      if (id === 7) throw notFoundError
      return completedOp
    })

    const completed = vi.fn()
    const unsubscribeCompleted = onDirectoryOperationCompleted(completed)
    try {
      await show('/settings/user')
      await flushPromises()
      expect(subscribeRealtime).not.toHaveBeenCalled()

      emitDirectoryOperationSubmitted(7)
      emitDirectoryOperationSubmitted(8)
      await flushPromises()
      await vi.advanceTimersByTimeAsync(0)
      await flushPromises()

      // 7 返回 404 被剔除，8 正常完成并触发目录刷新；非目录页无剩余追踪任务后立即退订 SSE
      expect(completed).toHaveBeenCalledOnce()
      expect(unsubscribeMocks[0]).toHaveBeenCalledOnce()
      expect(wrapper!.find('[role="alert"]').exists()).toBe(false)

      // 后续切回目录路由刷新，不再重复查询已剔除的 404 ID
      vi.mocked(fetchDirectoryOperation).mockClear()
      await vi.advanceTimersByTimeAsync(60000)
      expect(fetchDirectoryOperation).not.toHaveBeenCalled()
    } finally {
      unsubscribeCompleted()
    }
  })

  it('同批次存在 404 与 500 时，仅剔除 404 ID 并保留 500 ID 继续追踪', async () => {
    const notFoundError = new HttpResponseError({
      status: 404,
      data: {
        status: 404,
        data: null,
        message: '记录不存在',
        error_code: 'NOT_FOUND',
        instance: '/request-errors/notfound0000000000000002',
      },
    })
    const serverError = new HttpResponseError({
      status: 500,
      data: {
        status: 500,
        data: null,
        message: '服务暂不可用',
        error_code: 'INTERNAL_ERROR',
        instance: '/request-errors/servererr000000000000001',
      },
    })
    const runningOp9: DirectoryOperation = { ...operation('running'), id: 9 }
    const completedOp9: DirectoryOperation = { ...operation('completed'), id: 9 }

    vi.mocked(fetchDirectoryOperations)
      .mockResolvedValueOnce([operation('running'), runningOp9])
      .mockResolvedValue([])
    vi.mocked(fetchDirectoryOperation)
      .mockImplementationOnce(async (_http, id) => {
        if (id === 7) throw notFoundError
        throw serverError
      })
      .mockImplementationOnce(async (_http, id) => {
        if (id === 7) throw notFoundError
        throw serverError
      })
      .mockResolvedValue(completedOp9)

    await show('/sync-directories')
    await flushPromises()

    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper!.get('[role="alert"]').text()).toContain('服务暂不可用')

    // 下一轮仅补查未剔除的 9，不再查询已 404 的 7
    vi.mocked(fetchDirectoryOperation).mockClear()
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(fetchDirectoryOperation).toHaveBeenCalledTimes(1)
    expect(fetchDirectoryOperation).toHaveBeenCalledWith(
      expect.anything(),
      9,
      expect.any(AbortSignal),
    )
    expect(wrapper!.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper!.text()).toContain('已完成')
  })

  it('SSE 已连接但存在追踪任务时，快照或单条补查遇到瞬态 500 仍重试并在恢复终态后停止轮询', async () => {
    realtimeConnectionState.value = 'connected'
    const serverError = new HttpResponseError({
      status: 500,
      data: {
        status: 500,
        data: null,
        message: '服务暂不可用',
        error_code: 'INTERNAL_ERROR',
        instance: '/request-errors/servererr000000000000002',
      },
    })

    // 场景 A：刚提交任务后整表查询遇到 500，2 秒后自动重试并拿到终态
    vi.mocked(fetchDirectoryOperations)
      .mockRejectedValueOnce(serverError)
      .mockResolvedValueOnce([operation('completed')])

    const completed = vi.fn()
    const unsubscribeCompleted = onDirectoryOperationCompleted(completed)
    try {
      await show('/settings/user')
      await flushPromises()
      emitDirectoryOperationSubmitted(7)
      await flushPromises()
      expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)
      expect(wrapper!.get('[role="alert"]').text()).toContain('服务暂不可用')

      await vi.advanceTimersByTimeAsync(2000)
      await flushPromises()
      expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)
      expect(completed).toHaveBeenCalledOnce()
      expect(wrapper!.find('[role="alert"]').exists()).toBe(false)
      expect(unsubscribeMocks[0]).toHaveBeenCalledOnce()

      await vi.advanceTimersByTimeAsync(60000)
      expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)
    } finally {
      unsubscribeCompleted()
    }

    // 场景 B：目录页已有运行中操作，收到事件后单条补查遇到 500，2 秒后重试恢复终态并停止轮询
    wrapper!.unmount()
    wrapper = undefined
    vi.mocked(fetchDirectoryOperations).mockReset()
    vi.mocked(fetchDirectoryOperation).mockReset()
    vi.mocked(fetchDirectoryOperations)
      .mockResolvedValueOnce([operation('running')])
      .mockResolvedValue([])
    vi.mocked(fetchDirectoryOperation)
      .mockRejectedValueOnce(serverError)
      .mockResolvedValueOnce(operation('completed'))

    const completed2 = vi.fn()
    const unsubscribeCompleted2 = onDirectoryOperationCompleted(completed2)
    try {
      await show('/sync-directories')
      await flushPromises()
      expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)

      const listener = vi.mocked(subscribeRealtime).mock.calls.at(-1)![1]
      listener({ id: 7, status: 'completed' })
      await flushPromises()
      expect(fetchDirectoryOperation).toHaveBeenCalledTimes(1)
      expect(wrapper!.get('[role="alert"]').text()).toContain('服务暂不可用')

      await vi.advanceTimersByTimeAsync(2000)
      await flushPromises()
      expect(fetchDirectoryOperation).toHaveBeenCalledTimes(2)
      expect(completed2).toHaveBeenCalledOnce()
      expect(wrapper!.find('[role="alert"]').exists()).toBe(false)

      await vi.advanceTimersByTimeAsync(60000)
      expect(fetchDirectoryOperations).toHaveBeenCalledTimes(3)
    } finally {
      unsubscribeCompleted2()
    }
  })

  it('SSE 已连接且存在追踪任务时，遇到 403 鉴权失败不安排重试定时器', async () => {
    realtimeConnectionState.value = 'connected'
    const forbiddenError = new HttpResponseError({
      status: 403,
      data: {
        status: 403,
        data: null,
        message: '无权限访问',
        error_code: 'FORBIDDEN',
        instance: '/request-errors/forbidden000000000000001',
      },
    })
    vi.mocked(fetchDirectoryOperations).mockRejectedValueOnce(forbiddenError)

    await show('/settings/user')
    await flushPromises()
    emitDirectoryOperationSubmitted(7)
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(60000)
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(1)
  })
})
