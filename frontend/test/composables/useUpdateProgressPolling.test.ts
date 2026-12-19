import { createDeferred as deferred } from '../support/deferred'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { AxiosError, CanceledError } from 'axios'
import { ElMessage } from 'element-plus'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { isUpdateRunningStatus, isUpdateTerminalStatus, useUpdate } from '@/composables/useUpdate'

const { getMock, postMock } = vi.hoisted(() => ({
  getMock: vi.fn(),
  postMock: vi.fn(),
}))

vi.mock('@/http/client', () => ({
  useHttpClient: () => ({ get: getMock, post: postMock }),
}))

const terminalStatuses = ['completed', 'failed', 'cancelled'] as const
enableAutoUnmount(afterEach)

beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'info').mockImplementation(() => ({ close: vi.fn() }))
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.clearAllTimers()
  vi.useRealTimers()
})

describe('useUpdate 进度状态分类', () => {
  it.each(terminalStatuses)('把 %s 识别为终态', (status) => {
    expect(isUpdateTerminalStatus(status)).toBe(true)
  })

  it.each(['downloading', 'install'])('把 %s 识别为进行态', (status) => {
    expect(isUpdateRunningStatus(status)).toBe(true)
  })

  it('终态不属于进行态', () => {
    expect(isUpdateRunningStatus('completed')).toBe(false)
    expect(isUpdateRunningStatus('failed')).toBe(false)
    expect(isUpdateRunningStatus('cancelled')).toBe(false)
  })

  it('取消后忽略仍在途的旧进度响应', async () => {
    vi.useFakeTimers()
    const progressRequest = deferred<{
      status: number
      data: { status: number; data: { status: string; progress: number } }
    }>()
    getMock.mockImplementation((url: string) => {
      if (url.includes('/update/last'))
        return Promise.resolve({ status: 200, data: { status: 200, data: [] } })
      return progressRequest.promise
    })
    postMock.mockResolvedValue({ status: 200, data: { data: null, status: 200 } })

    let update!: ReturnType<typeof useUpdate>
    const wrapper = mount(
      defineComponent({
        setup() {
          update = useUpdate()
          return () => null
        },
      }),
    )
    await flushPromises()

    const start = update.updateToVersion('v-next')
    await flushPromises()
    const cancel = update.cancelUpdate()
    await cancel
    progressRequest.resolve({
      status: 200,
      data: { status: 200, data: { status: 'completed', progress: 100 } },
    })
    await start
    await flushPromises()

    expect(update.showUpdateCompleteDialog.value).toBe(false)
    expect(update.isUpdating.value).toBe(false)
    wrapper.unmount()
  })
})

const mountUpdate = async (initialProgressError?: unknown) => {
  vi.useFakeTimers()
  Object.defineProperty(document, 'hidden', { configurable: true, value: false })
  vi.spyOn(console, 'error').mockImplementation(() => {})
  getMock.mockImplementation((url: string) =>
    initialProgressError && !url.includes('/update/last')
      ? Promise.reject(initialProgressError)
      : Promise.resolve({
          status: 200,
          data: {
            status: 200,
            data: url.includes('/update/last') ? [] : { status: '', progress: 0 },
          },
        }),
  )
  postMock.mockResolvedValue({ status: 200, data: { status: 200, data: null } })
  let update!: ReturnType<typeof useUpdate>
  const wrapper = mount(
    defineComponent({
      setup() {
        update = useUpdate()
        return () => null
      },
    }),
  )
  await flushPromises()
  return { update, wrapper }
}

describe('useUpdate 请求失败', () => {
  const switchVisibility = () => {
    Object.defineProperty(document, 'hidden', { configurable: true, value: true })
    document.dispatchEvent(new Event('visibilitychange'))
    Object.defineProperty(document, 'hidden', { configurable: true, value: false })
    document.dispatchEvent(new Event('visibilitychange'))
  }
  const originFailure = () =>
    new HttpResponseError({
      status: 403,
      data: {
        message: '请求未完成',
        instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
        status: 403,
        error_code: 'REQUEST_ORIGIN_INVALID',
        data: null,
      },
    })

  it('后台更新状态失败只记诊断，版本列表读取失败仍向用户提示', async () => {
    const { update } = await mountUpdate(originFailure())
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).toHaveBeenCalledExactlyOnceWith(
      '检查更新状态失败',
      expect.objectContaining({ status: 403 }),
    )
    getMock.mockRejectedValueOnce(originFailure())
    await update.loadUpdateList(true)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      expect.stringContaining('访问地址校验失败'),
    )
  })

  it.each(['v-next', 'v-old'])(
    '进程重启后用当前版本 %s 核验目标，不能仅凭旧 install 状态报成功',
    async (version) => {
      const { update } = await mountUpdate()
      getMock.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { status: 'install', progress: 100 } },
      })
      await update.updateToVersion('v-next')
      await flushPromises()
      getMock.mockImplementation(async (url: string) => {
        if (url.includes('/update/last')) return { status: 200, data: { status: 200, data: [] } }
        return url.endsWith('/version')
          ? {
              status: 200,
              data: { status: 200, data: { version, date: '', isWindows: false, isRelease: true } },
            }
          : { status: 200, data: { status: 200, data: { status: 'idle' } } }
      })
      await vi.advanceTimersByTimeAsync(1000)
      expect(getMock).toHaveBeenCalledWith('/api/version')
      expect(update.showUpdateCompleteDialog.value).toBe(version === 'v-next')
      getMock.mockClear()
      await vi.advanceTimersByTimeAsync(2100)
      expect(update.showUpdateCompleteDialog.value).toBe(version === 'v-next')
      expect(getMock.mock.calls.some(([url]) => url === '/api/update/progress')).toBe(false)
      if (version === 'v-next') {
        expect(ElMessage.error).not.toHaveBeenCalled()
        expect(update.updateProgress.value.status).toBe('completed')
        expect(update.countdown.value).toBe(28)
      } else {
        expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
          '更新未生效，请查看服务日志或手动下载安装',
        )
        expect(update.isUpdating.value).toBe(false)
        expect(ElMessage.success).not.toHaveBeenCalled()
      }
    },
  )

  it.each(['success', 'failure'])('启动请求在途切换标签页后仍处理 %s 结果', async (outcome) => {
    const { update, wrapper } = await mountUpdate()
    const pending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(pending.promise)
    getMock.mockClear()
    getMock.mockResolvedValue({
      status: 200,
      data: { status: 200, data: { status: 'downloading', progress: 37 } },
    })

    const start = update.updateToVersion('v-next')
    switchVisibility()
    await flushPromises()
    expect(getMock).not.toHaveBeenCalled()
    if (outcome === 'success') pending.resolve({ status: 200, data: { status: 200, data: null } })
    else pending.reject(originFailure())
    await start
    await flushPromises()

    expect(postMock).toHaveBeenCalledTimes(1)
    if (outcome === 'success') {
      expect(update.isUpdating.value).toBe(true)
      expect(update.updateProgress.value.progress).toBe(37)
      expect(getMock).toHaveBeenCalledExactlyOnceWith('/api/update/progress')
    } else {
      expect(update.isUpdating.value).toBe(false)
      expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
        expect.stringContaining('访问地址校验失败'),
      )
      expect(getMock).not.toHaveBeenCalled()
    }
    wrapper.unmount()
  })

  it.each(['success', 'failure'])('取消请求在途切换标签页后仍处理 %s 结果', async (outcome) => {
    const { update, wrapper } = await mountUpdate()
    getMock.mockResolvedValue({
      status: 200,
      data: { status: 200, data: { status: 'downloading', progress: 37 } },
    })
    await update.updateToVersion('v-next')
    await flushPromises()
    const pending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(pending.promise)
    const cancel = update.cancelUpdate()
    switchVisibility()
    await flushPromises()
    if (outcome === 'success') pending.resolve({ status: 200, data: { status: 200, data: null } })
    else pending.reject(originFailure())
    await cancel
    if (outcome === 'success') {
      expect(update.isUpdating.value).toBe(false)
      expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('已取消更新')
    } else {
      expect(update.isUpdating.value).toBe(true)
      expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
        expect.stringContaining('访问地址校验失败'),
      )
    }
    wrapper.unmount()
  })

  it.each(['success', 'failure'])('新任务启动后丢弃旧启动请求的 %s 结果', async (outcome) => {
    const { update, wrapper } = await mountUpdate()
    const pending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(pending.promise)
    const oldStart = update.updateToVersion('old')
    await update.updateToVersion('new')
    await flushPromises()
    getMock.mockClear()
    if (outcome === 'success') pending.resolve({ status: 200, data: { status: 200, data: null } })
    else pending.reject(originFailure())
    await oldStart
    expect(update.updatingVersion.value).toBe('new')
    expect(update.isUpdating.value).toBe(true)
    expect(getMock).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it.each([
    ['start', 'success'],
    ['start', 'failure'],
    ['cancel', 'success'],
    ['cancel', 'failure'],
  ])('卸载后丢弃在途 %s 请求的 %s 结果', async (action, outcome) => {
    const { update, wrapper } = await mountUpdate()
    if (action === 'cancel') await update.updateToVersion('v-next')
    const pending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(pending.promise)
    const request = action === 'start' ? update.updateToVersion('v-next') : update.cancelUpdate()
    wrapper.unmount()
    getMock.mockClear()
    if (outcome === 'success') pending.resolve({ status: 200, data: { status: 200, data: null } })
    else pending.reject(originFailure())
    await request
    await vi.advanceTimersByTimeAsync(3000)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(getMock).not.toHaveBeenCalled()
  })

  it('启动尚未返回时取消失败，仍接收原启动请求的成功结果', async () => {
    const { update, wrapper } = await mountUpdate()
    const pending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(pending.promise)
    const start = update.updateToVersion('v-next')
    postMock.mockRejectedValueOnce(originFailure())
    await update.cancelUpdate()
    getMock.mockClear()
    getMock.mockResolvedValue({
      status: 200,
      data: { status: 200, data: { status: 'downloading', progress: 37 } },
    })
    pending.resolve({ status: 200, data: { status: 200, data: null } })
    await start
    await flushPromises()
    expect(update.isUpdating.value).toBe(true)
    expect(update.updateProgress.value.progress).toBe(37)
    expect(getMock).toHaveBeenCalledExactlyOnceWith('/api/update/progress')
    wrapper.unmount()
  })

  it('进度已确认完成时，晚到的取消结果不覆盖完成通知', async () => {
    const { update, wrapper } = await mountUpdate()
    await update.updateToVersion('v-next')
    await flushPromises()
    const pending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(pending.promise)
    const cancel = update.cancelUpdate()
    getMock.mockResolvedValue({
      status: 200,
      data: { status: 200, data: { status: 'completed', progress: 100 } },
    })
    await vi.advanceTimersByTimeAsync(1000)
    pending.resolve({ status: 200, data: { status: 200, data: null } })
    await cancel
    expect(update.showUpdateCompleteDialog.value).toBe(true)
    expect(ElMessage.success).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('启动业务失败不创建轮询', async () => {
    const { update, wrapper } = await mountUpdate()
    getMock.mockClear()
    postMock.mockResolvedValueOnce({
      status: 400,
      data: {
        error_code: 'INVALID_REQUEST',
        instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
        status: 400,
        message: '更新操作失败，请稍后重试',
        data: null,
      },
    })
    await update.updateToVersion('v-next')
    await vi.advanceTimersByTimeAsync(3000)
    expect(update.isUpdating.value).toBe(false)
    expect(getMock).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('更新操作失败，请稍后重试')
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
    wrapper.unmount()
  })

  it.each(['business', 'timeout', 'csrf', 'cancel', 'handled'])(
    '取消请求 %s 不停轮询、不报成功或刷新版本列表',
    async (kind) => {
      const { update, wrapper } = await mountUpdate()
      await update.updateToVersion('v-next')
      await flushPromises()
      getMock.mockClear()
      if (kind === 'business')
        postMock.mockResolvedValueOnce({
          status: 400,
          data: {
            error_code: 'INVALID_REQUEST',
            instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
            status: 400,
            message: '更新操作失败，请稍后重试',
            data: null,
          },
        })
      else if (kind === 'timeout')
        postMock.mockRejectedValueOnce(new AxiosError('secret', 'ETIMEDOUT'))
      else if (kind === 'cancel') postMock.mockRejectedValueOnce(new CanceledError())
      else {
        const error = new HttpResponseError({
          status: kind === 'handled' ? 401 : 403,
          data: {
            data: null,
            message: '请求未完成',
            instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
            status: kind === 'handled' ? 401 : 403,
            error_code: kind === 'handled' ? 'SESSION_INVALID' : 'CSRF_TOKEN_INVALID',
          },
        })
        if (kind === 'handled') markAuthInvalidationHandled(error)
        postMock.mockRejectedValueOnce(error)
      }
      await update.cancelUpdate()
      expect(update.isUpdating.value).toBe(true)
      expect(update.updatingVersion.value).toBe('v-next')
      expect(ElMessage.success).not.toHaveBeenCalled()
      if (kind === 'cancel' || kind === 'handled') expect(ElMessage.error).not.toHaveBeenCalled()
      else expect(ElMessage.error).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(1100)
      expect(getMock).toHaveBeenCalledWith('/api/update/progress')
      expect(getMock.mock.calls.some(([url]) => url.includes('/update/last'))).toBe(false)
      wrapper.unmount()
    },
  )

  it('失败终态不透传下载内部错误，卸载后不执行延迟刷新', async () => {
    const { update, wrapper } = await mountUpdate()
    getMock.mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        data: { status: 'failed', error_message: 'secret http://private/?token=secret' },
      },
    })
    await update.updateToVersion('v-next')
    await flushPromises()
    expect(update.isUpdating.value).toBe(false)
    expect(ElMessage.error).toHaveBeenCalledWith({
      message: '更新失败，请稍后重试或手动下载最新版本',
      duration: 5000,
    })
    wrapper.unmount()
    getMock.mockClear()
    await vi.advanceTimersByTimeAsync(2000)
    expect(getMock).not.toHaveBeenCalled()
  })

  it.each([
    '无法连接自定义 GitHub 镜像，请检查自定义 GitHub 镜像地址设置后重试',
    '无法通过出站代理连接 GitHub，请检查代理设置后重试',
  ])('失败终态对已知安全的通道原因透传展示：%s', async (safeReason) => {
    const { update, wrapper } = await mountUpdate()
    getMock.mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        data: { status: 'failed', error_message: safeReason },
      },
    })
    await update.updateToVersion('v-next')
    await flushPromises()
    expect(update.isUpdating.value).toBe(false)
    expect(ElMessage.error).toHaveBeenCalledWith({
      message: safeReason,
      duration: 5000,
    })
    wrapper.unmount()
  })

  it('业务失败后的延迟重置不覆盖新任务', async () => {
    const { update, wrapper } = await mountUpdate()
    getMock.mockResolvedValueOnce({
      status: 400,
      data: {
        status: 400,
        data: null,
        message: '测试拒绝更新',
        error_code: 'INVALID_REQUEST',
        instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
      },
    })
    await update.updateToVersion('old')
    await flushPromises()
    await update.updateToVersion('new')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(2000)
    expect(update.updatingVersion.value).toBe('new')
    expect(update.isUpdating.value).toBe(true)
    wrapper.unmount()
  })

  it.each(['completed', 'idle-matched'] as const)(
    '进入完成倒计时弹窗（%s）后切出并切回标签页，不重启轮询、不重置倒计时也不关闭弹窗',
    async (mode) => {
      const { update, wrapper } = await mountUpdate()
      if (mode === 'completed') {
        getMock.mockImplementation(async (url: string) => {
          if (url.includes('/update/last')) return { status: 200, data: { status: 200, data: [] } }
          return {
            status: 200,
            data: { status: 200, data: { status: 'completed', progress: 100 } },
          }
        })
      } else {
        getMock.mockImplementation(async (url: string) => {
          if (url.includes('/update/last')) return { status: 200, data: { status: 200, data: [] } }
          if (url.endsWith('/version')) {
            return {
              status: 200,
              data: {
                status: 200,
                data: { version: 'v-next', date: '', isWindows: false, isRelease: true },
              },
            }
          }
          return { status: 200, data: { status: 200, data: { status: 'idle', progress: 100 } } }
        })
      }

      await update.updateToVersion('v-next')
      await flushPromises()
      expect(update.showUpdateCompleteDialog.value).toBe(true)
      expect(update.countdown.value).toBe(30)

      await vi.advanceTimersByTimeAsync(5000)
      expect(update.countdown.value).toBe(25)

      // 模拟后端重启后接口返回 idle 且版本暂未切到目标值，切标签页返回不得重启轮询或触发错误
      getMock.mockClear()
      getMock.mockImplementation(async (url: string) => {
        if (url.endsWith('/version')) {
          return {
            status: 200,
            data: {
              status: 200,
              data: { version: 'v-old', date: '', isWindows: false, isRelease: true },
            },
          }
        }
        return { status: 200, data: { status: 200, data: { status: 'idle', progress: 0 } } }
      })

      switchVisibility()
      await flushPromises()
      await vi.advanceTimersByTimeAsync(3000)
      await flushPromises()

      expect(getMock).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(update.showUpdateCompleteDialog.value).toBe(true)
      expect(update.countdown.value).toBe(22)
      wrapper.unmount()
    },
  )

  it('业务失败 2 秒延迟重置窗口内切出再切回标签页，不重启轮询且按期完成复位与刷新', async () => {
    const { update, wrapper } = await mountUpdate()
    getMock.mockResolvedValueOnce({
      status: 400,
      data: {
        status: 400,
        data: null,
        message: '测试拒绝更新',
        error_code: 'INVALID_REQUEST',
        instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
      },
    })
    await update.updateToVersion('v-next')
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('测试拒绝更新')
    expect(update.isUpdating.value).toBe(true)

    getMock.mockClear()
    getMock.mockResolvedValue({ status: 200, data: { status: 200, data: [] } })

    // 1 秒处切走并切回：既不重启 /api/update/progress 轮询，也不取消 2 秒后的复位
    await vi.advanceTimersByTimeAsync(1000)
    switchVisibility()
    await flushPromises()
    expect(getMock).not.toHaveBeenCalled()
    expect(update.isUpdating.value).toBe(true)

    await vi.advanceTimersByTimeAsync(1000)
    await flushPromises()
    expect(update.isUpdating.value).toBe(false)
    expect(update.updatingVersion.value).toBe('')
    expect(getMock.mock.calls.some(([url]) => String(url).includes('/update/progress'))).toBe(false)
    expect(getMock.mock.calls.some(([url]) => String(url).includes('/update/last'))).toBe(true)
    wrapper.unmount()
  })

  it('手动下载严格校验 http/https 协议并附带 noopener,noreferrer，拒绝危险协议与非法链接', async () => {
    const { update, wrapper } = await mountUpdate()
    const openSpy = vi.spyOn(window, 'open').mockReturnValue(null)
    const baseInfo = { version: 'v1.2.3', date: '', note: '', url: '' }

    expect(
      update.handleDownloadClick({ ...baseInfo, url: 'https://github.com/org/repo/releases' }),
    ).toBe(true)
    expect(openSpy).toHaveBeenLastCalledWith(
      'https://github.com/org/repo/releases',
      '_blank',
      'noopener,noreferrer',
    )

    expect(
      update.handleDownloadClick({ ...baseInfo, url: 'http://mirror.example.test/a.zip' }),
    ).toBe(true)
    expect(openSpy).toHaveBeenLastCalledWith(
      'http://mirror.example.test/a.zip',
      '_blank',
      'noopener,noreferrer',
    )

    openSpy.mockClear()
    for (const badUrl of [
      '',
      '   ',
      'javascript:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      'file:///etc/passwd',
      'ftp://example.test/a.zip',
      '//evil.example.test/payload.zip',
      'not-a-valid-url',
    ]) {
      expect(update.handleDownloadClick({ ...baseInfo, url: badUrl })).toBe(false)
    }
    expect(openSpy).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('并发刷新版本列表时，较早返回的旧响应不覆盖新列表且不提前结束 loading', async () => {
    const { update, wrapper } = await mountUpdate()
    const firstList = deferred<{
      status: number
      data: {
        status: number
        data: Array<{ version: string; date: string; note: string; url: string }>
      }
    }>()
    const secondList = deferred<{
      status: number
      data: {
        status: number
        data: Array<{ version: string; date: string; note: string; url: string }>
      }
    }>()

    getMock.mockReturnValueOnce(firstList.promise).mockReturnValueOnce(secondList.promise)

    const p1 = update.loadUpdateList(true)
    const p2 = update.loadUpdateList(true)
    expect(update.updateLoading.value).toBe(true)

    secondList.resolve({
      status: 200,
      data: {
        status: 200,
        data: [{ version: 'v2.0.0', date: '', note: 'new', url: 'https://example.test/2.zip' }],
      },
    })
    await p2
    expect(update.updateLoading.value).toBe(false)
    expect(update.updateList.value.map((item) => item.version)).toEqual(['v2.0.0'])

    firstList.resolve({
      status: 200,
      data: {
        status: 200,
        data: [{ version: 'v1.0.0', date: '', note: 'old', url: 'https://example.test/1.zip' }],
      },
    })
    await p1
    expect(update.updateList.value.map((item) => item.version)).toEqual(['v2.0.0'])
    expect(update.updateLoading.value).toBe(false)

    wrapper.unmount()
  })

  it('startingUpdate 跟踪启动请求在途态，cancelling 互斥阻止并发重复取消并在失败后释放', async () => {
    const { update, wrapper } = await mountUpdate()
    const startPending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(startPending.promise)

    const startPromise = update.updateToVersion('v-next')
    expect(update.startingUpdate.value).toBe(true)
    startPending.resolve({ status: 200, data: { status: 200, data: null } })
    await startPromise
    await flushPromises()
    expect(update.startingUpdate.value).toBe(false)

    postMock.mockClear()
    const cancelPending = deferred<{ status: number; data: { status: number; data: null } }>()
    postMock.mockReturnValueOnce(cancelPending.promise)

    const firstCancel = update.cancelUpdate()
    expect(update.cancelling.value).toBe(true)
    const duplicateCancel = update.cancelUpdate()
    await duplicateCancel
    expect(postMock).toHaveBeenCalledTimes(1)

    cancelPending.reject(originFailure())
    await firstCancel
    expect(update.cancelling.value).toBe(false)
    expect(update.isUpdating.value).toBe(true)

    wrapper.unmount()
  })

  it.each(['cancelled', 'failed'] as const)(
    'v1 取消在途时轮询先观察到 %s 复位，启动 v2 不残留 cancelling 锁定且 v1 晚到 finally 不解除 v2 取消锁',
    async (terminalStatus) => {
      const { update, wrapper } = await mountUpdate()
      getMock.mockResolvedValue({
        status: 200,
        data: { status: 200, data: { status: 'downloading', progress: 20 } },
      })
      await update.updateToVersion('v1')
      await flushPromises()

      const v1CancelPending = deferred<{ status: number; data: { status: number; data: null } }>()
      postMock.mockReturnValueOnce(v1CancelPending.promise)
      const v1Cancel = update.cancelUpdate()
      expect(update.cancelling.value).toBe(true)

      getMock.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { status: terminalStatus, progress: 20 } },
      })
      await vi.advanceTimersByTimeAsync(1000)
      await flushPromises()
      expect(update.isUpdating.value).toBe(false)
      expect(update.cancelling.value).toBe(false)

      await update.updateToVersion('v2')
      await flushPromises()
      expect(update.isUpdating.value).toBe(true)
      expect(update.updatingVersion.value).toBe('v2')
      expect(update.cancelling.value).toBe(false)

      postMock.mockClear()
      vi.mocked(ElMessage.error).mockClear()
      vi.mocked(ElMessage.success).mockClear()
      const v2CancelPending = deferred<{ status: number; data: { status: number; data: null } }>()
      postMock.mockReturnValueOnce(v2CancelPending.promise)
      const v2Cancel = update.cancelUpdate()
      expect(update.cancelling.value).toBe(true)
      expect(postMock).toHaveBeenCalledTimes(1)

      if (terminalStatus === 'cancelled') {
        v1CancelPending.resolve({ status: 200, data: { status: 200, data: null } })
      } else {
        v1CancelPending.reject(originFailure())
      }
      await v1Cancel
      await flushPromises()

      expect(update.isUpdating.value).toBe(true)
      expect(update.updatingVersion.value).toBe('v2')
      expect(update.cancelling.value).toBe(true)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()

      await update.cancelUpdate()
      expect(postMock).toHaveBeenCalledTimes(1)

      v2CancelPending.resolve({ status: 200, data: { status: 200, data: null } })
      await v2Cancel
      expect(update.isUpdating.value).toBe(false)
      expect(update.cancelling.value).toBe(false)
      expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('已取消更新')

      wrapper.unmount()
    },
  )

  it.each([
    ['idle-mismatch', 'success'],
    ['idle-mismatch', 'failure'],
    ['application-error', 'success'],
    ['application-error', 'failure'],
  ] as const)(
    '延迟重置错误分支（%s）发生时立即失效在途取消（%s），不弹出冲突提示也不覆盖 2 秒复位',
    async (branch, cancelOutcome) => {
      const { update, wrapper } = await mountUpdate()
      getMock.mockResolvedValue({
        status: 200,
        data: { status: 200, data: { status: 'downloading', progress: 40 } },
      })
      await update.updateToVersion('v-next')
      await flushPromises()
      expect(update.isUpdating.value).toBe(true)
      expect(update.updateProgress.value.status).toBe('downloading')

      const cancelPending = deferred<{ status: number; data: { status: number; data: null } }>()
      postMock.mockReturnValueOnce(cancelPending.promise)
      const cancelPromise = update.cancelUpdate()
      expect(update.cancelling.value).toBe(true)

      getMock.mockImplementation(async (url: string) => {
        if (url.includes('/update/last')) return { status: 200, data: { status: 200, data: [] } }
        if (branch === 'idle-mismatch') {
          return url.endsWith('/version')
            ? {
                status: 200,
                data: {
                  status: 200,
                  data: { version: 'v-old', date: '', isWindows: false, isRelease: true },
                },
              }
            : { status: 200, data: { status: 200, data: { status: 'idle', progress: 40 } } }
        }
        return {
          status: 400,
          data: {
            status: 400,
            data: null,
            message: '更新状态查询被拒绝',
            error_code: 'INVALID_REQUEST',
            instance: '/request-errors/aaaaaaaaaaaaaaaaaaaaaaaa',
          },
        }
      })

      await vi.advanceTimersByTimeAsync(1000)
      await flushPromises()

      expect(update.cancelling.value).toBe(false)
      expect(update.isUpdating.value).toBe(true)
      expect(update.updatingVersion.value).toBe('v-next')
      if (branch === 'application-error') {
        expect(update.updateProgress.value.status).toBe('')
        expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('更新状态查询被拒绝')
      } else {
        expect(update.updateProgress.value.status).toBe('idle')
        expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
          '更新未生效，请查看服务日志或手动下载安装',
        )
      }

      getMock.mockClear()
      await vi.advanceTimersByTimeAsync(500)
      if (cancelOutcome === 'success') {
        cancelPending.resolve({ status: 200, data: { status: 200, data: null } })
      } else {
        cancelPending.reject(originFailure())
      }
      await cancelPromise
      await flushPromises()

      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).toHaveBeenCalledTimes(1)
      expect(update.isUpdating.value).toBe(true)
      expect(update.cancelling.value).toBe(false)

      await vi.advanceTimersByTimeAsync(1000)
      await flushPromises()
      expect(update.isUpdating.value).toBe(true)
      expect(getMock).not.toHaveBeenCalled()

      await vi.advanceTimersByTimeAsync(500)
      await flushPromises()
      expect(update.isUpdating.value).toBe(false)
      expect(update.updatingVersion.value).toBe('')
      expect(getMock.mock.calls.some(([url]) => String(url).includes('/update/progress'))).toBe(
        false,
      )
      expect(getMock.mock.calls.some(([url]) => String(url).includes('/update/last'))).toBe(true)

      wrapper.unmount()
    },
  )
})
