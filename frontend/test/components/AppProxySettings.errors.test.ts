import axios, { AxiosError, CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage, ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppProxySettings from '@/views/settings/AppProxySettings.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import type { APIResponse } from '@/api/types'
import { SHORT_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'

const masked = 'http://xxxxx:xxxxx@proxy:8080'
const privateURL = 'http://private-user:private-password@proxy:8080'
const rejectedRequest = (errorCode: string, status = 403) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      error_code: errorCode ?? 'TEST_REQUEST_FAILED',
      message: privateURL,
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
    config: { method: 'post', url: '/api/setting/test-http-proxy?token=private-token' },
  })
const createDeferred = <T>() => {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}
const mountSettings = async (loadError?: unknown) => {
  const getReply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: { http_proxy: masked, credentials_masked: '1' },
  })
  if (loadError) getReply.mockRejectedValueOnce(loadError)
  const reply = vi
    .fn<() => Promise<APIResponse<unknown> & { warnings?: string[] }>>()
    .mockResolvedValue({ status: 200, message: '', data: null })
  const adapter = vi.fn(async (config) => {
    const responseBody = config.method === 'get' ? await getReply() : await reply()
    return {
      config,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })
  const wrapper = mount(AppProxySettings, {
    attachTo: document.body,
    global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
  })
  await flushPromises()
  const act = async (label: string) => {
    await wrapper
      .findAll('button')
      .find((item) => item.text() === label)!
      .trigger('click')
    await flushPromises()
  }
  return { wrapper, reply, getReply, adapter, act }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('代理设置请求反馈', () => {
  it('连接测试保留服务端消息和警告，不改变待保存的代理配置', async () => {
    const { wrapper, reply, act } = await mountSettings()
    const message = '服务器确认测试代理连通'
    const warning = '测试代理连接仍需检查'
    await wrapper.get('input').setValue(privateURL)
    reply.mockResolvedValueOnce({ status: 200, data: null, message, warnings: [warning] })
    await act('测试')
    expect(ElNotification.warning).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '代理测试成功',
        message: `${message}；${warning}`,
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.proxy-status').exists()).toBe(false)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.get('input').element).toHaveProperty('value', privateURL)
  })

  it.each(['success', 'failure'])(
    '保存应用警告在 %s 回读后仍保留，刷新失败单独显示',
    async (readback) => {
      const { wrapper, reply, getReply, act } = await mountSettings()
      await wrapper.get('input').setValue(privateURL)
      const warning = '代理设置已保存，但通知渠道刷新失败，请重新保存'
      reply.mockResolvedValueOnce({ status: 200, message: '', data: null, warnings: [warning] })
      if (readback === 'failure')
        getReply.mockRejectedValueOnce(new AxiosError(privateURL, 'ERR_NETWORK'))
      await act('保存')
      expect(ElNotification.warning).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '代理设置已保存，尚未完全生效',
          message: warning,
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      const warningHandle = vi.mocked(ElNotification.warning).mock.results[0]?.value as {
        close: ReturnType<typeof vi.fn>
      }
      if (readback === 'failure') {
        expect(ElNotification.error).toHaveBeenCalledWith(
          expect.objectContaining({
            title: '代理设置已保存，但刷新失败',
            duration: 0,
            position: 'top-right',
            showClose: true,
          }),
        )
        expect(warningHandle.close).not.toHaveBeenCalled()
        expect(wrapper.get('input').element).toHaveProperty('value', privateURL)
      } else {
        expect(ElNotification.error).not.toHaveBeenCalled()
        expect(ElNotification.success).not.toHaveBeenCalled()
        expect(wrapper.get('input').element).toHaveProperty('value', masked)
      }
      expect(
        JSON.stringify([
          ...vi.mocked(ElNotification.warning).mock.calls,
          ...vi.mocked(ElNotification.error).mock.calls,
        ]),
      ).not.toContain('private')
      const errorHandle = vi.mocked(ElNotification.error).mock.results[0]?.value as
        { close: ReturnType<typeof vi.fn> } | undefined
      await act('保存')
      expect(warningHandle.close).toHaveBeenCalledTimes(1)
      if (readback === 'failure') {
        expect(errorHandle?.close).toHaveBeenCalledTimes(1)
      }
      expect(ElNotification.success).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '代理设置已保存',
          duration: SHORT_SUCCESS_DURATION_MS,
          position: 'top-right',
          showClose: true,
        }),
      )
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
    },
  )

  it('首次读取失败不能保存默认空配置，重试读取成功后才允许保存', async () => {
    const { wrapper, reply, act } = await mountSettings(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    const save = () => wrapper.findAll('button').find((button) => button.text() === '保存')!
    expect(wrapper.get('.proxy-status').text()).toContain('访问地址校验失败')
    expect(wrapper.find('.proxy-status .el-alert--error').exists()).toBe(true)
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(save().attributes('disabled')).toBeDefined()
    await act('保存')
    expect(reply).not.toHaveBeenCalled()
    await act('重试加载')
    expect(wrapper.find('.proxy-status').exists()).toBe(false)
    expect((wrapper.get('input').element as HTMLInputElement).value).toBe(masked)
    expect(save().attributes('disabled')).toBeUndefined()
    await act('保存')
    expect(reply).toHaveBeenCalledTimes(1)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '代理设置已保存',
        duration: SHORT_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
  })

  it('业务失败不回读、不报成功，输入与诊断安全边界保留', async () => {
    const { wrapper, reply, getReply, act } = await mountSettings()
    await wrapper.get('input').setValue(privateURL)
    reply.mockResolvedValueOnce({
      status: 500,
      message: '代理配置暂时不可写',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('保存')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存代理设置失败',
        message: expect.stringContaining('代理配置暂时不可写'),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    const errorNotice = vi.mocked(ElNotification.error).mock.calls[0]?.[0] as
      { title?: string; message?: string } | undefined
    expect(`${errorNotice?.title ?? ''} ${errorNotice?.message ?? ''}`).not.toMatch(
      /private|已保存/,
    )
    expect(ElNotification.success).not.toHaveBeenCalled()
    expect((wrapper.get('input').element as HTMLInputElement).value).toBe(privateURL)
    expect(getReply).toHaveBeenCalledTimes(1)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it.each(['transport', 'business', 'empty'])(
    '保存后 %s 回读失败不会被成功说明覆盖或泄露输入凭据',
    async (failure) => {
      const { wrapper, getReply, act } = await mountSettings()
      await wrapper.get('input').setValue(privateURL)
      if (failure === 'transport')
        getReply.mockRejectedValueOnce(new AxiosError(privateURL, 'ERR_NETWORK'))
      else
        getReply.mockResolvedValueOnce({
          status: failure === 'business' ? 500 : 200,
          message: '代理配置暂时不可读',
          data: null,
          ...(failure === 'business'
            ? {
                error_code: 'TEST_REQUEST_FAILED',
                instance: '/request-errors/ComponentTestFailure0001',
              }
            : {}),
        })
      await act('保存')
      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '代理设置已保存，但刷新失败',
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      const errorNotice = vi.mocked(ElNotification.error).mock.calls[0]?.[0] as
        { title?: string; message?: string } | undefined
      expect(errorNotice?.message).not.toMatch(/private|已设置代理服务器/)
      if (failure === 'business') expect(errorNotice?.message).toContain('代理配置暂时不可读')
      expect(ElNotification.success).not.toHaveBeenCalled()
      expect((wrapper.get('input').element as HTMLInputElement).value).toBe(privateURL)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
      const errorHandle = vi.mocked(ElNotification.error).mock.results[0]?.value as {
        close: ReturnType<typeof vi.fn>
      }
      await act('保存')
      expect(errorHandle.close).toHaveBeenCalledTimes(1)
      expect(ElNotification.success).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '代理设置已保存',
          duration: SHORT_SUCCESS_DURATION_MS,
          position: 'top-right',
          showClose: true,
        }),
      )
    },
  )

  it('保存成功后使用脱敏回读并恢复凭据保留标记', async () => {
    const { wrapper, adapter, act } = await mountSettings()
    await wrapper.get('input').setValue(`  ${privateURL}  `)
    await act('保存')
    expect((wrapper.get('input').element as HTMLInputElement).value).toBe(masked)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '代理设置已保存',
        duration: SHORT_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(
      (vi.mocked(ElNotification.success).mock.calls[0]?.[0] as { message?: string })?.message,
    ).not.toContain('private')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(
      JSON.parse(adapter.mock.calls.find(([config]) => config.method === 'post')![0].data),
    ).toEqual({ http_proxy: privateURL, preserve_proxy_credentials: false })
    await act('测试')
    expect(JSON.parse(adapter.mock.calls.at(-1)?.[0].data)).toEqual({
      http_proxy: masked,
      preserve_proxy_credentials: true,
    })
  })

  it.each([
    ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
    ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
  ])('测试请求被 %s 拒绝不误导检查代理连通性', async (code, message) => {
    const { reply, act } = await mountSettings()
    reply.mockRejectedValueOnce(rejectedRequest(code))
    await act('测试')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '请求被 QMediaSync 拒绝',
        message: expect.stringContaining(message),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(
      (vi.mocked(ElNotification.error).mock.calls[0]?.[0] as { message?: string })?.message,
    ).not.toMatch(/无法连接|检查网络连接和代理设置|private/)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('已核验的连接失败仍展示代理原因', async () => {
    const { reply, act } = await mountSettings()
    reply.mockResolvedValueOnce({
      status: 500,
      message: '出站代理连接测试失败',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('测试')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '代理测试失败',
        message: expect.stringContaining('出站代理连接测试失败，请检查代理配置和服务状态'),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it.each(['保存', '测试'])('%s 的取消和已处理认证错误不重复提示', async (action) => {
    const { wrapper, reply, act } = await mountSettings()
    const handled = rejectedRequest('SESSION_INVALID', 401)
    markAuthInvalidationHandled(handled)
    for (const error of [new CanceledError(), handled]) {
      reply.mockRejectedValueOnce(error)
      await act(action)
      expect(wrapper.find('.proxy-status').exists()).toBe(false)
      expect(ElNotification.error).not.toHaveBeenCalled()
    }
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('初始读取失败显示安全原因', async () => {
    const { wrapper } = await mountSettings(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    expect(wrapper.get('.proxy-status').text()).toContain('请求被 QMediaSync 拒绝')
    expect(wrapper.get('.proxy-status').text()).toContain('访问地址校验失败')
    expect(wrapper.get('.proxy-status').text()).not.toContain('private')
    expect(wrapper.find('.proxy-status .el-alert--error').exists()).toBe(true)
    expect(ElNotification.error).not.toHaveBeenCalled()
  })

  it('主保存按钮使用主题蓝、挂载 .qms-action-bar，放弃更改恢复脱敏凭据保留状态', async () => {
    const { wrapper, adapter, act } = await mountSettings()
    const saveBtn = wrapper.findAll('button').find((button) => button.text() === '保存')!
    const testBtn = wrapper.findAll('button').find((button) => button.text() === '测试')!
    expect(saveBtn.classes()).toContain('el-button--primary')
    expect(saveBtn.classes()).not.toContain('el-button--success')
    expect(testBtn.classes()).not.toContain('el-button--primary')
    expect(wrapper.find('.qms-action-bar').exists()).toBe(true)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await wrapper.get('input').setValue(privateURL)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    expect(wrapper.find('.proxy-credentials-masked').exists()).toBe(false)

    await act('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect((wrapper.get('input').element as HTMLInputElement).value).toBe(masked)
    expect(wrapper.find('.proxy-credentials-masked').exists()).toBe(true)

    await act('测试')
    expect(JSON.parse(adapter.mock.calls.at(-1)?.[0].data)).toEqual({
      http_proxy: masked,
      preserve_proxy_credentials: true,
    })
  })

  it('保存成功但回读失败时清空脏状态，再次编辑后放弃更改恢复已保存值', async () => {
    const { wrapper, getReply, act } = await mountSettings()
    await wrapper.get('input').setValue(privateURL)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    getReply.mockRejectedValueOnce(new AxiosError(privateURL, 'ERR_NETWORK'))
    await act('保存')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '代理设置已保存，但刷新失败',
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await wrapper.get('input').setValue('http://draft:8080')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    await act('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect((wrapper.get('input').element as HTMLInputElement).value).toBe(privateURL)
  })

  it.each(['REQUEST_ORIGIN_INVALID', 'CSRF_TOKEN_INVALID'])(
    '保存后回读被 %s 拒绝仍说明代理已保存',
    async (code) => {
      const { getReply, act } = await mountSettings()
      getReply.mockRejectedValueOnce(rejectedRequest(code))
      await act('保存')
      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '代理设置已保存，但刷新失败',
          message: expect.stringContaining('请求被 QMediaSync 拒绝'),
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      expect(
        (vi.mocked(ElNotification.error).mock.calls[0]?.[0] as { message?: string })?.message,
      ).toContain('校验失败')
    },
  )

  it('测试与保存互斥禁用且底栏按钮使用 large 尺寸，卸载时关闭通知并丢弃迟到测试响应', async () => {
    const { wrapper, reply } = await mountSettings()
    const saveBtn = wrapper.findAll('button').find((button) => button.text() === '保存')!
    const testBtn = wrapper.findAll('button').find((button) => button.text() === '测试')!
    expect(saveBtn.classes()).toContain('el-button--large')
    expect(testBtn.classes()).toContain('el-button--large')

    const pendingTest = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pendingTest.promise)
    await testBtn.trigger('click')
    await flushPromises()

    expect(testBtn.attributes('disabled')).toBeDefined()
    expect(saveBtn.attributes('disabled')).toBeDefined()
    expect(wrapper.get('input').attributes('disabled')).toBeDefined()
    await saveBtn.trigger('click')
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(1)

    wrapper.unmount()
    pendingTest.resolve({ status: 200, message: '迟到测试成功', data: null })
    await flushPromises()
    expect(ElNotification.success).not.toHaveBeenCalled()
  })
})
