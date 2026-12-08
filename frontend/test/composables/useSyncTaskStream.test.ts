// @vitest-environment happy-dom

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApp, nextTick, shallowRef, type App } from 'vue'
import { flushPromises } from '@vue/test-utils'

vi.mock('@/constants/http', () => ({
  SERVER_URL: 'https://api.example.test',
}))

vi.mock('@/api/syncTasks', async (importOriginal) => ({
  ...(await importOriginal<typeof SyncTasksAPI>()),
  fetchSyncTaskResult: vi.fn().mockResolvedValue(null),
}))

beforeEach(() => {
  vi.stubGlobal(
    'fetch',
    vi.fn(() => new Promise<Response>(() => {})),
  )
})

import type * as SyncTasksAPI from '@/api/syncTasks'

import { useSyncTaskStream } from '@/composables/useSyncTaskStream'

const mountedApps: App[] = []

const withSetup = <T>(composable: () => T): T => {
  let result!: T
  const app = createApp({
    setup() {
      result = composable()
      return () => null
    },
  })
  app.mount(document.createElement('div'))
  mountedApps.push(app)
  return result
}

type Listener = (event: MessageEvent<string>) => void

class MockEventSource {
  static instances: MockEventSource[] = []
  static readonly CLOSED = 2
  readyState = 0
  onopen: (() => void) | null = null
  onerror: ((event: Event) => void) | null = null
  private readonly listeners = new Map<string, Set<Listener>>()
  closed = false

  constructor(public readonly url: string) {
    MockEventSource.instances.push(this)
  }

  addEventListener(type: string, listener: Listener) {
    const listeners = this.listeners.get(type) ?? new Set<Listener>()
    listeners.add(listener)
    this.listeners.set(type, listeners)
  }

  removeEventListener(type: string, listener: Listener) {
    this.listeners.get(type)?.delete(listener)
  }

  emit(type: string, data: unknown) {
    const event = { data: JSON.stringify(data) } as MessageEvent<string>
    if (type === 'error') this.onerror?.(event)
    this.listeners.get(type)?.forEach((listener) => listener(event))
  }

  close() {
    this.closed = true
  }
}

const snapshot = {
  task: {
    id: 8,
    sync_path_id: 2,
    created_at: 1,
    updated_at: 1,
    finish_at: 0,
    status: 1,
    sub_status: 1,
    total: 2,
    new_strm: 1,
    new_meta: 0,
    new_upload: 0,
    net_file_start_at: 0,
    net_file_finish_at: 0,
    local_file_start_at: 0,
    local_file_finish_at: 0,
    local_path: '/media',
    remote_path: '/cloud',
    fail_reason: '',
  },
  logs: [{ level: 'info', message: 'start', timestamp: 't', cursor: 12 }],
  log_cursor: 12,
  log_path: 'libs/sync_8.log',
}

describe('useSyncTaskStream', () => {
  const scanResult = {
    succeeded_files: 2,
    failed_files: 1,
    skipped_files: 3,
    failures: [{ kind: 'directory', path: '/cloud/locked', reason: '读取失败' }],
    cleanup_status: 'partial',
    cleanup_reason: '保留无法完整读取的目录',
  }

  it.each([4, 5, 6])('新终态 %s 的结果在事件和刷新快照中一致', async (status) => {
    const durations = {
      net_file_duration_ms: 123,
      local_file_duration_ms: 0,
      generation_duration_ms: 234,
      total_duration_ms: 345,
    }
    vi.stubGlobal('EventSource', MockEventSource)
    const stream = withSetup(() => useSyncTaskStream(8))
    const source = MockEventSource.instances[0]
    source.emit('snapshot', { type: 'snapshot', data: snapshot })
    source.emit('complete', {
      type: 'complete',
      data: { sync_id: 8, status, finish_at: 100, scan_result: scanResult, ...durations },
    })
    expect(stream.task.value?.scan_result).toEqual(scanResult)
    expect(stream.task.value?.status).toBe(status)
    expect(stream.task.value).toMatchObject(durations)
    expect(stream.terminal.value).toBe(true)
    expect(source.closed).toBe(true)

    const refreshed = withSetup(() => useSyncTaskStream(8))
    const refreshedSource = MockEventSource.instances[1]
    refreshedSource.emit('snapshot', {
      type: 'snapshot',
      data: {
        ...snapshot,
        task: { ...snapshot.task, status, finish_at: 100, scan_result: scanResult, ...durations },
      },
    })
    expect(refreshed.task.value).toEqual(stream.task.value)
    expect(refreshedSource.closed).toBe(true)
  })

  it.each([4, 5, 6])('HTTP 降级收到终态 %s 后停止轮询并保留结果', async (status) => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', undefined)
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: vi.fn().mockResolvedValue({
        status: 200,
        data: { ...snapshot.task, status, finish_at: 100, scan_result: scanResult },
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const stream = withSetup(() => useSyncTaskStream(8))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(15000)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(stream.terminal.value).toBe(true)
    expect(stream.task.value?.scan_result).toEqual(scanResult)
  })

  it.each(['pending', 'running'])(
    '生成终态快照的后台 %s 保持连接，最终日志后由 complete 关闭',
    (ledgerStatus) => {
      vi.stubGlobal('EventSource', MockEventSource)
      const stream = withSetup(() => useSyncTaskStream(8))
      const source = MockEventSource.instances[0]
      source.emit('snapshot', {
        type: 'snapshot',
        data: {
          ...snapshot,
          task: {
            ...snapshot.task,
            status: 2,
            finish_at: 100,
            ledger_status: ledgerStatus,
            generation_duration_ms: 123,
            net_file_duration_ms: 100,
            local_file_duration_ms: 0,
          },
        },
      })
      expect(source.closed).toBe(false)
      expect(stream.terminal.value).toBe(false)
      source.emit('task_patch', {
        type: 'task_patch',
        data: {
          sync_id: 8,
          status: 1,
          total: 0,
          new_strm: 0,
          finish_at: 0,
          ledger_status: 'failed',
          ledger_finished_at: 108,
          ledger_error: '写入失败',
          generation_duration_ms: 999,
          total_duration_ms: 1234,
        },
      })
      expect(stream.task.value).toMatchObject({
        status: 2,
        total: 2,
        new_strm: 1,
        finish_at: 100,
        ledger_status: 'failed',
        ledger_finished_at: 108,
        ledger_error: '写入失败',
        generation_duration_ms: 123,
        net_file_duration_ms: 100,
        local_file_duration_ms: 0,
        total_duration_ms: 1234,
      })
      expect(source.closed).toBe(false)
      source.emit('complete', { type: 'complete', data: { sync_id: 8, ledger_status: 'failed' } })
      expect(stream.terminal.value).toBe(true)
      expect(source.closed).toBe(true)
    },
  )

  it.each(['completed', 'failed', 'interrupted', 'not_required', null])(
    '后台 %s 的重连快照结束订阅并保留生成计数',
    (ledgerStatus) => {
      vi.stubGlobal('EventSource', MockEventSource)
      const stream = withSetup(() => useSyncTaskStream(8))
      const source = MockEventSource.instances[0]
      source.emit('snapshot', { type: 'snapshot', data: snapshot })
      source.onerror?.(new Event('error'))
      source.emit('snapshot', {
        type: 'snapshot',
        data: {
          ...snapshot,
          task: {
            ...snapshot.task,
            status: 2,
            finish_at: 100,
            ledger_status: ledgerStatus,
            ledger_finished_at: null,
          },
        },
      })
      expect(stream.task.value?.new_strm).toBe(1)
      expect(stream.task.value?.ledger_status).toBe(ledgerStatus)
      expect(stream.terminal.value).toBe(true)
      expect(source.closed).toBe(true)
    },
  )

  it('HTTP 降级在生成完成后持续读取后台，失败保留快照，后台结束停止', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', undefined)
    const generated = { ...snapshot.task, status: 2, finish_at: 100 }
    const reply = (data: unknown) => new Response(JSON.stringify({ status: 200, data }))
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(reply({ ...generated, ledger_status: 'pending' }))
      .mockResolvedValueOnce(new Response('{}', { status: 503 }))
      .mockResolvedValueOnce(reply({ ...generated, ledger_status: 'running' }))
      .mockResolvedValueOnce(
        reply({
          ...generated,
          ledger_status: 'failed',
          ledger_finished_at: 108,
          ledger_error: '写入失败',
        }),
      )
    vi.stubGlobal('fetch', fetchMock)
    const stream = withSetup(() => useSyncTaskStream(8))
    await flushPromises()
    expect(stream.terminal.value).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(stream.task.value?.ledger_status).toBe('pending')
    expect(stream.errorMessage.value).not.toBe('')
    await vi.advanceTimersByTimeAsync(5000)
    expect(stream.task.value?.ledger_status).toBe('running')
    expect(stream.errorMessage.value).toBe('')
    await vi.advanceTimersByTimeAsync(15000)
    expect(fetchMock).toHaveBeenCalledTimes(4)
    expect(stream.task.value).toMatchObject({
      ...generated,
      ledger_status: 'failed',
      ledger_finished_at: 108,
      ledger_error: '写入失败',
    })
    expect(stream.terminal.value).toBe(true)
    expect(vi.getTimerCount()).toBe(0)
  })

  afterEach(() => {
    mountedApps.splice(0).forEach((app) => app.unmount())
    vi.unstubAllGlobals()
    vi.useRealTimers()
    MockEventSource.instances = []
  })

  it('首屏 HTTP 在状态流尚未返回时也能显示任务', async () => {
    vi.stubGlobal('EventSource', MockEventSource)
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response(
          JSON.stringify({
            status: 200,
            data: { ...snapshot.task, log_path: 'sync/sync_8.log' },
          }),
        ),
      ),
    )
    const stream = withSetup(() => useSyncTaskStream(8))
    await flushPromises()
    expect(stream.task.value?.id).toBe(8)
    expect(stream.loading.value).toBe(false)
    expect(stream.logPath.value).toBe('sync/sync_8.log')
  })

  it('较晚的旧 HTTP 快照及过期 patch 不覆盖较新任务状态', async () => {
    vi.stubGlobal('EventSource', MockEventSource)
    let resolve!: (response: Response) => void
    vi.stubGlobal(
      'fetch',
      vi.fn(
        () =>
          new Promise<Response>((done) => {
            resolve = done
          }),
      ),
    )
    const stream = withSetup(() => useSyncTaskStream(8))
    const source = MockEventSource.instances[0]
    source.emit('snapshot', { type: 'snapshot', sequence: 4, data: snapshot })
    source.emit('task_patch', { type: 'task_patch', sequence: 6, data: { sync_id: 8, total: 20 } })
    source.emit('task_patch', { type: 'task_patch', sequence: 5, data: { sync_id: 8, total: 10 } })
    resolve(new Response(JSON.stringify({ status: 200, data: snapshot.task })))
    await flushPromises()
    expect(stream.task.value?.total).toBe(20)
  })

  it('applies task snapshots and patches independently of logs', async () => {
    vi.stubGlobal('EventSource', MockEventSource)
    const syncId = shallowRef(8)
    const stream = withSetup(() => useSyncTaskStream(syncId))
    await nextTick()
    const source = MockEventSource.instances[0]

    expect(source.url).toBe('/api/sync/tasks/8/stream')
    expect(stream.connectionState.value).toBe('connecting')
    source.onopen?.()
    expect(stream.connectionState.value).toBe('connected')
    source.emit('snapshot', { type: 'snapshot', version: 1, sync_id: 8, data: snapshot })
    source.emit('task_patch', {
      type: 'task_patch',
      version: 1,
      sync_id: 8,
      data: { sync_id: 8, status: 1, sub_status: 2, total: 2, net_file_start_at: 101 },
    })

    await nextTick()
    expect(stream.task.value?.sub_status).toBe(2)
    expect(stream.task.value?.net_file_start_at).toBe(101)
    expect(stream.connected.value).toBe(true)
  })

  it('enters reconnecting only after a native EventSource error', async () => {
    vi.stubGlobal('EventSource', MockEventSource)
    const stream = withSetup(() => useSyncTaskStream(8))
    await nextTick()
    const source = MockEventSource.instances[0]

    expect(stream.connectionState.value).toBe('connecting')
    source.onerror?.(new Event('error'))

    expect(stream.connectionState.value).toBe('reconnecting')
    expect(stream.connected.value).toBe(false)
  })

  it('浏览器放弃重连（CLOSED）后关闭流并改用 HTTP 降级轮询', async () => {
    vi.stubGlobal('EventSource', MockEventSource)
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: vi.fn().mockResolvedValue({ status: 200, data: { ...snapshot.task } }),
    })
    vi.stubGlobal('fetch', fetchMock)
    const stream = withSetup(() => useSyncTaskStream(8))
    await nextTick()
    const source = MockEventSource.instances[0]

    source.readyState = MockEventSource.CLOSED
    source.onerror?.(new Event('error'))
    await flushPromises()

    expect(source.closed).toBe(true)
    expect(stream.connectionState.value).toBe('idle')
    expect(fetchMock).toHaveBeenCalledWith('/api/sync/task?sync_id=8', {
      credentials: 'include',
      signal: expect.any(AbortSignal),
    })
    expect(stream.task.value?.id).toBe(8)
  })

  it('首屏请求在途时 CLOSED 仍继续轮询，取消的旧响应不能回写', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', MockEventSource)
    let resolveInitial!: (response: Response) => void
    const fetchMock = vi
      .fn()
      .mockImplementationOnce(() => new Promise<Response>((resolve) => (resolveInitial = resolve)))
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, total: 20 } })),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, status: 2 } })),
      )
    vi.stubGlobal('fetch', fetchMock)
    const stream = withSetup(() => useSyncTaskStream(8))
    const initialSignal = fetchMock.mock.calls[0]![1].signal as AbortSignal
    const source = MockEventSource.instances[0]!
    source.readyState = MockEventSource.CLOSED
    source.onerror?.(new Event('error'))
    await flushPromises()

    expect(initialSignal.aborted).toBe(true)
    expect(stream.task.value?.total).toBe(20)
    resolveInitial(
      new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, status: 2 } })),
    )
    await flushPromises()
    expect(stream.task.value?.status).toBe(1)
    expect(stream.task.value?.total).toBe(20)

    await vi.advanceTimersByTimeAsync(15000)
    expect(fetchMock).toHaveBeenCalledTimes(3)
    expect(stream.terminal.value).toBe(true)
    expect(vi.getTimerCount()).toBe(0)
  })

  it.each([401, 403, 404])('CLOSED 后首次 HTTP %s 不再创建降级轮询', async (status) => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', MockEventSource)
    const fetchMock = vi
      .fn()
      .mockImplementationOnce(() => new Promise<Response>(() => {}))
      .mockResolvedValue(new Response('{}', { status }))
    vi.stubGlobal('fetch', fetchMock)
    const stream = withSetup(() => useSyncTaskStream(8))
    const source = MockEventSource.instances[0]
    source.emit('snapshot', { type: 'snapshot', version: 1, sync_id: 8, data: snapshot })
    source.readyState = MockEventSource.CLOSED
    source.onerror?.(new Event('error'))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(15000)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(stream.task.value?.id).toBe(8)
    expect(stream.unsupported.value).toBe(false)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('closes terminal sources and ignores callbacks from a replaced source', async () => {
    vi.stubGlobal('EventSource', MockEventSource)
    const syncId = shallowRef(8)
    const stream = withSetup(() => useSyncTaskStream(syncId))
    await nextTick()
    const source = MockEventSource.instances[0]

    syncId.value = 9
    await nextTick()
    const replacement = MockEventSource.instances[1]
    source.emit('snapshot', { type: 'snapshot', version: 1, sync_id: 8, data: snapshot })
    replacement.emit('snapshot', {
      type: 'snapshot',
      version: 1,
      sync_id: 9,
      data: { ...snapshot, task: { ...snapshot.task, id: 9 } },
    })
    replacement.emit('complete', {
      type: 'complete',
      version: 1,
      sync_id: 9,
      data: { sync_id: 9, status: 2 },
    })

    await nextTick()
    expect(source.closed).toBe(true)
    expect(stream.task.value?.id).toBe(9)
    expect(replacement.closed).toBe(true)
    expect(stream.terminal.value).toBe(true)
  })

  it('falls back to running-task HTTP polling when EventSource is unsupported', async () => {
    vi.stubGlobal('EventSource', undefined)
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: vi.fn().mockResolvedValue({ status: 200, data: { ...snapshot.task } }),
    })
    vi.stubGlobal('fetch', fetchMock)

    const stream = withSetup(() => useSyncTaskStream(8))
    await nextTick()
    await flushPromises()

    expect(MockEventSource.instances).toHaveLength(0)
    expect(stream.unsupported.value).toBe(true)
    expect(stream.task.value?.id).toBe(8)
    expect(fetchMock).toHaveBeenCalledWith('/api/sync/task?sync_id=8', {
      credentials: 'include',
      signal: expect.any(AbortSignal),
    })
  })

  it('keeps the stream connected for a server-sent business error', async () => {
    vi.stubGlobal('EventSource', MockEventSource)
    const stream = withSetup(() => useSyncTaskStream(8))
    await nextTick()
    const source = MockEventSource.instances[0]

    source.onopen?.()
    source.emit('error', {
      type: 'error',
      version: 1,
      sync_id: 8,
      data: { reason: 'tailer failed' },
    })
    await nextTick()

    expect(stream.connected.value).toBe(true)
    expect(stream.errorMessage.value).toBe('同步任务实时流返回错误')
  })

  it('降级查询业务失败不把错误包络写入任务', async () => {
    vi.stubGlobal('EventSource', undefined)
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response(
          JSON.stringify({
            error_code: 'INVALID_REQUEST',
            instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
            status: 400,
            message: '同步任务读取失败，请稍后重试',
            data: null,
          }),
          { status: 400 },
        ),
      ),
    )
    const stream = withSetup(() => useSyncTaskStream(8))
    await flushPromises()
    expect(stream.task.value).toBeNull()
    expect(stream.loading.value).toBe(false)
    expect(stream.errorMessage.value).toBe('同步任务读取失败，请稍后重试')
    expect(MockEventSource.instances).toHaveLength(0)
  })

  it('降级轮询失败保留已有快照，后续成功清除错误', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', undefined)
    const fetch = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ status: 200, data: snapshot.task })))
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            data: null,
            message: '请求未完成',
            error_code: 'INVALID_REQUEST',
            instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
            status: 400,
          }),
          {
            status: 503,
          },
        ),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, status: 2 } })),
      )
    vi.stubGlobal('fetch', fetch)
    const stream = withSetup(() => useSyncTaskStream(8))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    expect(stream.task.value?.id).toBe(8)
    expect(stream.task.value?.status).toBe(1)
    expect(stream.errorMessage.value).toContain('服务器处理请求失败')
    await vi.advanceTimersByTimeAsync(5000)
    expect(stream.terminal.value).toBe(true)
    expect(stream.errorMessage.value).toBe('')
    expect(vi.getTimerCount()).toBe(0)
  })

  it.each(['unsupported', 'closed'])(
    '%s 模式停止后，飞行请求不能回写或重建定时器',
    async (mode) => {
      vi.useFakeTimers()
      vi.stubGlobal('EventSource', mode === 'closed' ? MockEventSource : undefined)
      let resolve!: (value: Response) => void
      vi.stubGlobal(
        'fetch',
        vi.fn(
          () =>
            new Promise((done) => {
              resolve = done
            }),
        ),
      )
      const stream = withSetup(() => useSyncTaskStream(8))
      if (mode === 'closed') {
        const source = MockEventSource.instances[0]!
        source.readyState = MockEventSource.CLOSED
        source.onerror?.(new Event('error'))
      }
      stream.disconnect()
      resolve(new Response(JSON.stringify({ status: 200, data: snapshot.task })))
      await flushPromises()
      expect(stream.task.value).toBeNull()
      expect(vi.getTimerCount()).toBe(0)
    },
  )

  it('降级请求未结束时不重叠发起下一轮读取', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', undefined)
    let resolve!: (value: Response) => void
    const fetch = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ status: 200, data: snapshot.task })))
      .mockImplementation(
        () =>
          new Promise((done) => {
            resolve = done
          }),
      )
    vi.stubGlobal('fetch', fetch)
    const stream = withSetup(() => useSyncTaskStream(8))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(15000)
    expect(fetch).toHaveBeenCalledTimes(2)
    resolve(new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, status: 2 } })))
    await flushPromises()
    expect(stream.terminal.value).toBe(true)
    expect(vi.getTimerCount()).toBe(0)
  })

  it.each([
    ['unsupported', '503'],
    ['unsupported', 'network'],
    ['closed', '503'],
    ['closed', 'network'],
  ] as const)(
    '%s 模式下首包遇到 %s 瞬时错误且 task 为空时仍调度轮询，服务恢复后收敛',
    async (mode, failureKind) => {
      vi.useFakeTimers()
      vi.stubGlobal('EventSource', mode === 'closed' ? MockEventSource : undefined)
      const fetchMock = vi.fn()
      if (mode === 'closed') {
        // 首屏并行请求在 CLOSED 时会被取消
        fetchMock.mockImplementationOnce(() => new Promise<Response>(() => {}))
      }
      if (failureKind === '503') {
        fetchMock.mockResolvedValueOnce(new Response('{}', { status: 503 }))
      } else {
        fetchMock.mockRejectedValueOnce(new TypeError('Failed to fetch'))
      }
      fetchMock
        .mockResolvedValueOnce(
          new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, total: 10 } })),
        )
        .mockResolvedValueOnce(
          new Response(
            JSON.stringify({ status: 200, data: { ...snapshot.task, status: 2, total: 10 } }),
          ),
        )
      vi.stubGlobal('fetch', fetchMock)

      const stream = withSetup(() => useSyncTaskStream(8))
      if (mode === 'closed') {
        const source = MockEventSource.instances[0]!
        source.readyState = MockEventSource.CLOSED
        source.onerror?.(new Event('error'))
      }
      await flushPromises()

      expect(stream.task.value).toBeNull()
      expect(stream.loading.value).toBe(false)
      expect(stream.errorMessage.value).not.toBe('')
      expect(vi.getTimerCount()).toBe(1)

      await vi.advanceTimersByTimeAsync(5000)
      expect(stream.task.value?.total).toBe(10)
      expect(stream.errorMessage.value).toBe('')
      expect(stream.terminal.value).toBe(false)

      await vi.advanceTimersByTimeAsync(5000)
      expect(stream.terminal.value).toBe(true)
      expect(vi.getTimerCount()).toBe(0)
    },
  )

  it.each([401, 403, 404])(
    'unsupported 模式 task 为空且首次 HTTP %s 时不再创建降级轮询',
    async (status) => {
      vi.useFakeTimers()
      vi.stubGlobal('EventSource', undefined)
      const fetchMock = vi.fn().mockResolvedValue(new Response('{}', { status }))
      vi.stubGlobal('fetch', fetchMock)

      const stream = withSetup(() => useSyncTaskStream(8))
      await flushPromises()
      await vi.advanceTimersByTimeAsync(15000)

      expect(fetchMock).toHaveBeenCalledTimes(1)
      expect(stream.task.value).toBeNull()
      expect(stream.errorMessage.value).not.toBe('')
      expect(vi.getTimerCount()).toBe(0)
    },
  )

  it('首屏 HTTP 返回终态时关闭并行 SSE，且后续 onerror 不重启轮询或切入重连态', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', MockEventSource)
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          status: 200,
          data: { ...snapshot.task, status: 2, finish_at: 100, ledger_status: 'completed' },
        }),
      ),
    )
    vi.stubGlobal('fetch', fetchMock)

    const stream = withSetup(() => useSyncTaskStream(8))
    const source = MockEventSource.instances[0]!
    await flushPromises()

    expect(stream.terminal.value).toBe(true)
    expect(source.closed).toBe(true)
    expect(stream.connectionState.value).toBe('idle')

    source.readyState = MockEventSource.CLOSED
    source.onerror?.(new Event('error'))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(15000)

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(stream.connectionState.value).toBe('idle')
    expect(vi.getTimerCount()).toBe(0)
  })

  it('降级轮询在页面隐藏时暂停，恢复可见后立即拉取并重启轮询，disconnect 后清理监听', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', undefined)
    let hidden = false
    Object.defineProperty(document, 'hidden', {
      configurable: true,
      get: () => hidden,
    })

    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, total: 1 } })),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, total: 2 } })),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 200, data: { ...snapshot.task, total: 3 } })),
      )
    vi.stubGlobal('fetch', fetchMock)

    try {
      const stream = withSetup(() => useSyncTaskStream(8))
      await flushPromises()
      expect(fetchMock).toHaveBeenCalledTimes(1)
      expect(vi.getTimerCount()).toBe(1)

      hidden = true
      document.dispatchEvent(new Event('visibilitychange'))
      expect(vi.getTimerCount()).toBe(0)
      await vi.advanceTimersByTimeAsync(15000)
      expect(fetchMock).toHaveBeenCalledTimes(1)

      hidden = false
      document.dispatchEvent(new Event('visibilitychange'))
      await flushPromises()
      expect(fetchMock).toHaveBeenCalledTimes(2)
      expect(stream.task.value?.total).toBe(2)
      expect(vi.getTimerCount()).toBe(1)

      await vi.advanceTimersByTimeAsync(5000)
      expect(fetchMock).toHaveBeenCalledTimes(3)
      expect(stream.task.value?.total).toBe(3)

      stream.disconnect()
      expect(vi.getTimerCount()).toBe(0)
      hidden = true
      document.dispatchEvent(new Event('visibilitychange'))
      hidden = false
      document.dispatchEvent(new Event('visibilitychange'))
      await flushPromises()
      expect(fetchMock).toHaveBeenCalledTimes(3)
    } finally {
      Object.defineProperty(document, 'hidden', {
        configurable: true,
        get: () => false,
      })
    }
  })
})
