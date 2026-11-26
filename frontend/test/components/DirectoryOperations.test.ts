// @vitest-environment happy-dom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import axios from 'axios'
import { ElMessage } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import DirectoryOperations from '@/components/common/DirectoryOperations.vue'
import {
  fetchDirectoryOperation,
  fetchDirectoryOperations,
  type DirectoryOperation,
} from '@/api/directoryOperations'
import { httpKey } from '@/http/client'
import { realtimeConnectionState, useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { createDeferred } from '../support/deferred'

vi.mock('@/composables/useRealtimeEvents', async () => ({
  realtimeConnectionState: (await import('vue')).ref('disconnected'),
  useRealtimeEvent: vi.fn(),
}))

vi.mock('@/api/directoryOperations', async (original) => ({
  ...(await original<{ fetchDirectoryOperations: typeof fetchDirectoryOperations }>()),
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

describe('目录操作结果', () => {
  let wrapper: VueWrapper | undefined
  beforeEach(() => {
    realtimeConnectionState.value = 'disconnected'
    vi.useFakeTimers()
    vi.mocked(fetchDirectoryOperation).mockReset()
    vi.mocked(fetchDirectoryOperations).mockReset()
  })
  afterEach(() => {
    wrapper?.unmount()
    wrapper = undefined
    vi.useRealTimers()
    vi.restoreAllMocks()
  })
  const show = () =>
    mount(DirectoryOperations, {
      global: { provide: { [httpKey as symbol]: axios.create() }, stubs: { ElButton: true } },
    })

  it('入口和结果隐藏时仍跟踪处理中操作，最终结果到达后静默刷新目录', async () => {
    vi.mocked(fetchDirectoryOperations)
      .mockResolvedValueOnce([operation('running')])
      .mockResolvedValue([operation('completed')])
    const success = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const completed = vi.fn()
    window.addEventListener('directory-operation-completed', completed)
    try {
      wrapper = show()
      await flushPromises()
      expect(wrapper.text()).toContain('正在处理')
      expect(wrapper.get('details').isVisible()).toBe(false)
      expect(success).not.toHaveBeenCalled()
      await vi.advanceTimersByTimeAsync(2000)
      await flushPromises()
      expect(wrapper.text()).toContain('已完成')
      expect(wrapper.get('details').isVisible()).toBe(false)
      expect(success).not.toHaveBeenCalled()
      expect(completed).toHaveBeenCalledOnce()
    } finally {
      window.removeEventListener('directory-operation-completed', completed)
    }
  })

  it('快速完成的操作即使没有读到处理中状态，也会跟踪失败结果但不展示', async () => {
    const failed = operation('failed')
    failed.result.message = 'fixture: invalid directory'
    vi.mocked(fetchDirectoryOperations).mockResolvedValueOnce([]).mockResolvedValue([failed])
    const failure = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    wrapper = show()
    await flushPromises()
    window.dispatchEvent(new CustomEvent('directory-operation-submitted', { detail: 7 }))
    await flushPromises()
    expect(wrapper.text()).toContain('处理失败')
    expect(wrapper.text()).toContain('fixture: invalid directory')
    expect(wrapper.get('details').isVisible()).toBe(false)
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
      window.addEventListener('directory-operation-completed', completed)
      try {
        wrapper = show()
        await flushPromises()
        const listener = vi.mocked(useRealtimeEvent).mock.calls.at(-1)![1]
        listener({ id: 7, status })
        await flushPromises()
        expect(fetchDirectoryOperation).toHaveBeenCalledWith(
          expect.anything(),
          7,
          expect.any(AbortSignal),
        )
        expect(notify).not.toHaveBeenCalled()
        expect(completed).toHaveBeenCalledOnce()
        expect(wrapper.findAll('li')).toHaveLength(21)
      } finally {
        window.removeEventListener('directory-operation-completed', completed)
      }
    },
  )

  it('实时连接正常时不轮询，收到操作事件再查询结果', async () => {
    realtimeConnectionState.value = 'connected'
    vi.mocked(fetchDirectoryOperations).mockResolvedValue([operation('running')])
    wrapper = show()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(60000)
    expect(fetchDirectoryOperations).toHaveBeenCalledOnce()
    const listener = vi.mocked(useRealtimeEvent).mock.calls.at(-1)![1]
    listener({ id: 7, status: 'running' })
    await flushPromises()
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)
  })

  it('查询期间收到终态事件后仍补读，避免旧快照覆盖完成结果', async () => {
    realtimeConnectionState.value = 'connected'
    const first = createDeferred<DirectoryOperation[]>()
    vi.mocked(fetchDirectoryOperations)
      .mockReturnValueOnce(first.promise)
      .mockResolvedValue([operation('completed')])
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    wrapper = show()
    const listener = vi.mocked(useRealtimeEvent).mock.calls.at(-1)![1]
    listener({ id: 7, status: 'completed' })
    first.resolve([operation('running')])
    await flushPromises()
    await vi.advanceTimersByTimeAsync(0)
    await flushPromises()
    expect(wrapper.text()).toContain('已完成')
    expect(fetchDirectoryOperations).toHaveBeenCalledTimes(2)
  })

  it('离开页面取消查询，迟到结果不弹提示也不再轮询', async () => {
    const delayed = createDeferred<DirectoryOperation[]>()
    vi.mocked(fetchDirectoryOperations).mockReturnValue(delayed.promise)
    const success = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    wrapper = show()
    const signal = vi.mocked(fetchDirectoryOperations).mock.calls[0]![1]
    wrapper.unmount()
    wrapper = undefined
    expect(signal?.aborted).toBe(true)
    delayed.resolve([operation('completed')])
    await flushPromises()
    await vi.advanceTimersByTimeAsync(60000)
    expect(fetchDirectoryOperations).toHaveBeenCalledOnce()
    expect(success).not.toHaveBeenCalled()
  })
})
