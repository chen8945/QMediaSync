import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { AxiosError, CanceledError } from 'axios'
import { ElMessage } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppDatabaseRepair from '@/views/system/AppDatabaseRepair.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { createDeferred } from '../support/deferred'

const wrappers: VueWrapper[] = []
const failure = (status: number, error_code?: string) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      message: 'SQL secret',
      error_code: error_code ?? 'TEST_REQUEST_FAILED',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
  })
const runRepair = async (post: ReturnType<typeof vi.fn>) => {
  const wrapper = mount(AppDatabaseRepair, {
    global: { provide: { [httpKey]: { post } }, stubs: { PageHeader: true } },
  })
  wrappers.push(wrapper)
  await wrapper.get('button').trigger('click')
  await flushPromises()
  expect(post).toHaveBeenCalledExactlyOnceWith('/api/database/repair')
  expect(wrapper.get('button').text()).toBe('修复数据库')
  return wrapper
}

beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})
afterEach(() => {
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  vi.restoreAllMocks()
})

describe('数据库修复请求', () => {
  it('修复返回的消息与警告进入现有反馈', async () => {
    const message = '服务器确认测试修复请求'
    const warning = '测试修复仍需人工确认'
    await runRepair(
      vi.fn().mockResolvedValue({
        status: 200,
        data: { status: 200, data: null, message, warnings: [warning] },
      }),
    )
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(`${message}；${warning}`)
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('业务失败不误报成功并展示服务端原因', async () => {
    await runRepair(
      vi.fn().mockResolvedValue({
        status: 500,
        data: {
          status: 500,
          message: '修复数据库失败：磁盘空间不足',
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
      }),
    )
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('修复数据库失败：磁盘空间不足')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).toHaveBeenCalledExactlyOnceWith(
      '数据库修复失败：',
      expect.objectContaining({ status: 500 }),
    )
  })
  it.each([
    [
      failure(403, 'CSRF_TOKEN_INVALID'),
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    ],
    [
      failure(403, 'REQUEST_ORIGIN_INVALID'),
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    ],
    [
      new AxiosError('SQL secret', 'ETIMEDOUT', {
        method: 'post',
        url: '/x',
        headers: {},
      } as never),
      '请求超时，操作结果尚未确认。请先检查操作是否已生效，避免重复提交',
    ],
  ])('请求失败使用公共分类且不重发：%s', async (error, message) => {
    await runRepair(vi.fn().mockRejectedValue(error))
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(message)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
  })
  it.each(['cancel', 'handled'])('%s 静默结束', async (kind) => {
    const error = kind === 'cancel' ? new CanceledError() : failure(401)
    if (kind === 'handled') markAuthInvalidationHandled(error)
    await runRepair(vi.fn().mockRejectedValue(error))
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })
  it('合法空数据成功显示修复成功', async () => {
    await runRepair(vi.fn().mockResolvedValue({ status: 200, data: { status: 200, data: null } }))
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('数据库修复成功')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('修复请求在途期间禁止重入，卸载后完成或失败均保持静默', async () => {
    const firstPending = createDeferred<{ status: number; data: { status: number; data: null } }>()
    const post = vi.fn().mockReturnValueOnce(firstPending.promise)
    const wrapper = mount(AppDatabaseRepair, {
      global: { provide: { [httpKey]: { post } }, stubs: { PageHeader: true } },
    })
    wrappers.push(wrapper)

    const button = wrapper.get('button')
    await button.trigger('click')
    expect(post).toHaveBeenCalledTimes(1)
    expect(button.attributes('disabled')).toBeDefined()
    expect(button.text()).toBe('修复中…')

    await button.trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(1)

    firstPending.resolve({ status: 200, data: { status: 200, data: null } })
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('数据库修复成功')
    expect(button.attributes('disabled')).toBeUndefined()
    expect(button.text()).toBe('修复数据库')

    for (const outcome of ['success', 'failure'] as const) {
      vi.mocked(ElMessage.success).mockClear()
      vi.mocked(ElMessage.error).mockClear()
      vi.mocked(console.error).mockClear()
      const unmountPending = createDeferred<unknown>()
      const unmountPost = vi.fn().mockReturnValueOnce(unmountPending.promise)
      const unmountWrapper = mount(AppDatabaseRepair, {
        global: { provide: { [httpKey]: { post: unmountPost } }, stubs: { PageHeader: true } },
      })
      wrappers.push(unmountWrapper)

      await unmountWrapper.get('button').trigger('click')
      unmountWrapper.unmount()
      if (outcome === 'success') {
        unmountPending.resolve({ status: 200, data: { status: 200, data: null } })
      } else {
        unmountPending.resolve({
          status: 500,
          data: {
            status: 500,
            message: '修复失败',
            data: null,
            instance: '/request-errors/ComponentTestFailure0001',
            error_code: 'TEST_REQUEST_FAILED',
          },
        })
      }
      await flushPromises()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    }
  })
})
