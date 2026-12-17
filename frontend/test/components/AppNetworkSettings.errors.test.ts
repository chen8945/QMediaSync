// @vitest-environment happy-dom
import axios, { AxiosError, CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage, ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppNetworkSettings from '@/views/settings/tabs/AppNetworkSettings.vue'
import type { NetworkSettings } from '@/api/proxySettings'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { SHORT_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'

const masked = 'http://xxxxx:xxxxx@proxy:8080'
const privateURL = 'http://private-user:private-password@proxy:8080'
const defaultNetworkSettings: NetworkSettings = {
  outbound_proxy_url: masked,
  http_proxy: masked,
  credentials_masked: true,
  github_mirror_url: 'https://mirror.example.com',
  builtin_github_mirror_url: 'https://builtin.example.com',
  active_github_channel: {
    mode: 'custom_mirror',
    label: '自定义加速镜像',
    mirror_url: 'https://mirror.example.com',
    proxy_configured: true,
  },
}

const rejectedRequest = (errorCode: string, status = 403) =>
  new HttpResponseError({
    status,
    data: {
      status,
      error_code: errorCode ?? 'TEST_REQUEST_FAILED',
      message: privateURL,
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
    config: { method: 'post', url: '/api/setting/network/test?token=private-token' },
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

const mountSettings = async (loadError?: unknown, initial: Partial<NetworkSettings> = {}) => {
  const state: NetworkSettings = { ...defaultNetworkSettings, ...initial }
  const getReply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: state,
  })
  if (loadError) getReply.mockRejectedValueOnce(loadError)
  const postReply = vi
    .fn<(url: string, payload: Record<string, unknown>) => Promise<APIResponse<unknown>>>()
    .mockImplementation(async (url, payload) => {
      if (url.endsWith('/setting/network/test')) {
        return {
          status: 200,
          message: '网络连接测试成功',
          data: {
            ...(payload.target === 'proxy' || payload.target === 'all'
              ? { proxy: { success: true, proxy_url: masked } }
              : {}),
            ...(payload.target === 'github_mirror' || payload.target === 'all'
              ? {
                  github_mirror: {
                    success: true,
                    mirror_url: String(payload.github_mirror_url ?? ''),
                    latency_ms: 88,
                  },
                }
              : {}),
          },
        }
      }
      return {
        status: 200,
        message: '网络设置已更新',
        data: {
          ...state,
          outbound_proxy_url: payload.outbound_proxy_url ? masked : '',
          http_proxy: payload.outbound_proxy_url ? masked : '',
          credentials_masked: Boolean(payload.outbound_proxy_url),
          github_mirror_url: String(payload.github_mirror_url ?? ''),
        },
      }
    })
  const adapter = vi.fn(async (config) => {
    const responseBody =
      config.method === 'get'
        ? await getReply()
        : await postReply(config.url ?? '', config.data ? JSON.parse(config.data) : {})
    const response = {
      config,
      status: responseBody.status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
    if (responseBody.status >= 400) {
      throw new AxiosError('Request failed', 'ERR_BAD_RESPONSE', config, {}, response)
    }
    return response
  })
  const wrapper = mount(AppNetworkSettings, {
    attachTo: document.body,
    global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
  })
  await flushPromises()
  const act = async (label: string) => {
    const button = wrapper.findAll('button').find((item) => item.text().trim() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  const proxyInput = () => wrapper.get<HTMLInputElement>('input[aria-label="出站代理地址"]')
  const mirrorInput = () => wrapper.get<HTMLInputElement>('input[aria-label="GitHub 加速镜像地址"]')
  return { wrapper, postReply, getReply, adapter, act, proxyInput, mirrorInput }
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

describe('AppNetworkSettings 网络代理与 GitHub 更新镜像请求反馈', () => {
  it('展示当前更新通道与代理/镜像输入框，支持一键测试代理、测试镜像与全部测试', async () => {
    const { wrapper, postReply, act, proxyInput } = await mountSettings()

    expect(wrapper.text()).toContain('自定义加速镜像')
    expect(wrapper.text()).toContain('https://mirror.example.com/{url}')
    expect(wrapper.get('.builtin-mirror-hint').text()).toContain('https://builtin.example.com')
    await proxyInput().setValue(privateURL)

    postReply.mockResolvedValueOnce({
      status: 200,
      data: { proxy: { success: true, proxy_url: masked } },
      message: '服务器确认测试代理连通',
      warnings: ['测试代理连接仍需检查'],
    })
    await act('测试代理')
    expect(ElNotification.warning).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '代理测试成功',
        message: '服务器确认测试代理连通；测试代理连接仍需检查',
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(proxyInput().element.value).toBe(privateURL)

    await act('测试镜像')
    expect(postReply).toHaveBeenCalledWith(
      expect.stringContaining('/setting/network/test'),
      expect.objectContaining({
        target: 'github_mirror',
        github_mirror_url: 'https://mirror.example.com',
      }),
    )
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '镜像测试成功',
        message: expect.stringContaining('88 ms'),
      }),
    )

    await act('全部测试')
    expect(postReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/setting/network/test'),
      expect.objectContaining({
        target: 'all',
        outbound_proxy_url: privateURL,
        preserve_proxy_credentials: false,
        github_mirror_url: 'https://mirror.example.com',
      }),
    )
    expect(ElNotification.success).toHaveBeenLastCalledWith(
      expect.objectContaining({
        title: '网络测试成功',
      }),
    )
  })

  it('保存应用警告持久展示并应用返回脱敏配置，再次保存后清除警告', async () => {
    const { wrapper, postReply, act, proxyInput } = await mountSettings()
    await proxyInput().setValue(privateURL)
    const warning = '网络设置已保存，但通知渠道刷新失败，请重新保存'
    postReply.mockResolvedValueOnce({
      status: 200,
      message: '网络设置已更新',
      data: defaultNetworkSettings,
      warnings: [warning],
    })
    await act('保存设置')
    expect(ElNotification.warning).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '网络设置已保存，尚未完全生效',
        message: expect.stringContaining(warning),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(proxyInput().element.value).toBe(masked)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    const warningHandle = vi.mocked(ElNotification.warning).mock.results[0]?.value as {
      close: ReturnType<typeof vi.fn>
    }
    await act('保存设置')
    expect(warningHandle.close).toHaveBeenCalledTimes(1)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '网络设置已保存',
        duration: SHORT_SUCCESS_DURATION_MS,
      }),
    )
  })

  it('首次读取失败不能保存默认空配置，重试读取成功后才允许保存', async () => {
    const { wrapper, postReply, act, proxyInput } = await mountSettings(
      rejectedRequest('REQUEST_ORIGIN_INVALID'),
    )
    const save = () =>
      wrapper.findAll('button').find((button) => button.text().trim() === '保存设置')!
    expect(wrapper.get('.proxy-status').text()).toContain('请求被 QMediaSync 拒绝')
    expect(wrapper.get('.proxy-status').text()).toContain('访问地址校验失败')
    expect(wrapper.get('.proxy-status').text()).not.toContain('private')
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(save().attributes('disabled')).toBeDefined()
    await act('保存设置')
    expect(postReply).not.toHaveBeenCalled()

    await act('重试加载')
    expect(wrapper.find('.proxy-status').exists()).toBe(false)
    expect(proxyInput().element.value).toBe(masked)
    expect(save().attributes('disabled')).toBeUndefined()
    await act('保存设置')
    expect(postReply).toHaveBeenCalledTimes(1)
  })

  it('业务失败保留输入且诊断不泄露明文凭据', async () => {
    const { postReply, act, proxyInput } = await mountSettings()
    await proxyInput().setValue(privateURL)
    postReply.mockResolvedValueOnce({
      status: 500,
      message: '网络配置暂时不可写',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('保存设置')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存网络设置失败',
        message: '网络配置暂时不可写',
        duration: 0,
      }),
    )
    expect(proxyInput().element.value).toBe(privateURL)
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it.each([
    ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
    ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
  ])('测试请求被 %s 拒绝不误导检查代理连通性', async (code, message) => {
    const { postReply, act } = await mountSettings()
    postReply.mockRejectedValueOnce(rejectedRequest(code))
    await act('测试代理')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '请求被 QMediaSync 拒绝',
        message: expect.stringContaining(message),
        duration: 0,
      }),
    )
    expect(
      (vi.mocked(ElNotification.error).mock.calls[0]?.[0] as { message?: string })?.message,
    ).not.toMatch(/无法连接|检查网络连接和代理设置|private/)
  })

  it('已核验的代理连接失败展示代理原因', async () => {
    const { postReply, act } = await mountSettings()
    postReply.mockResolvedValueOnce({
      status: 500,
      message: '出站代理连接测试失败',
      data: { proxy: { success: false, proxy_url: masked, error_message: '出站代理连接测试失败' } },
      error_code: 'PROXY_TEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('测试代理')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '代理测试失败',
        message: '出站代理连接测试失败，请检查代理配置和服务状态',
        duration: 0,
      }),
    )
  })

  it.each(['保存设置', '测试代理'])('%s 的取消和已处理认证错误不重复提示', async (action) => {
    const { wrapper, postReply, act } = await mountSettings()
    const handled = rejectedRequest('SESSION_INVALID', 401)
    markAuthInvalidationHandled(handled)
    for (const error of [new CanceledError(), handled]) {
      postReply.mockRejectedValueOnce(error)
      await act(action)
      expect(wrapper.find('.proxy-status').exists()).toBe(false)
      expect(ElNotification.error).not.toHaveBeenCalled()
    }
    expect(console.error).not.toHaveBeenCalled()
  })

  it('主保存按钮使用主题蓝，放弃更改恢复脱敏凭据保留状态与镜像地址', async () => {
    const { wrapper, postReply, act, proxyInput, mirrorInput } = await mountSettings()
    const saveBtn = wrapper.findAll('button').find((button) => button.text().trim() === '保存设置')!
    expect(saveBtn.classes()).toContain('el-button--primary')
    expect(wrapper.find('.qms-action-bar').exists()).toBe(true)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await proxyInput().setValue(privateURL)
    await mirrorInput().setValue('https://other-mirror.example.com/{url}')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    expect(wrapper.find('.proxy-credentials-masked').exists()).toBe(false)

    await act('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(proxyInput().element.value).toBe(masked)
    expect(mirrorInput().element.value).toBe('https://mirror.example.com')
    expect(wrapper.find('.proxy-credentials-masked').exists()).toBe(true)

    await act('测试代理')
    expect(postReply).toHaveBeenCalledWith(
      expect.stringContaining('/setting/network/test'),
      expect.objectContaining({
        target: 'proxy',
        outbound_proxy_url: masked,
        preserve_proxy_credentials: true,
      }),
    )
  })

  it('测试与保存互斥禁用，卸载时关闭通知并丢弃迟到测试响应', async () => {
    const { wrapper, postReply, proxyInput } = await mountSettings()
    const saveBtn = wrapper.findAll('button').find((button) => button.text().trim() === '保存设置')!
    const testBtn = wrapper.findAll('button').find((button) => button.text().trim() === '测试代理')!
    expect(saveBtn.classes()).toContain('el-button--large')
    expect(testBtn.classes()).toContain('el-button--large')

    const pendingTest = createDeferred<APIResponse<unknown>>()
    postReply.mockReturnValueOnce(pendingTest.promise)
    await testBtn.trigger('click')
    await flushPromises()

    expect(testBtn.attributes('disabled')).toBeDefined()
    expect(saveBtn.attributes('disabled')).toBeDefined()
    expect(proxyInput().attributes('disabled')).toBeDefined()
    await saveBtn.trigger('click')
    await flushPromises()
    expect(postReply).toHaveBeenCalledTimes(1)

    wrapper.unmount()
    pendingTest.resolve({
      status: 200,
      message: '迟到测试成功',
      data: { proxy: { success: true, proxy_url: masked } },
    })
    await flushPromises()
    expect(ElNotification.success).not.toHaveBeenCalled()
  })
})
