// @vitest-environment happy-dom
import axios, { AxiosError, CanceledError } from 'axios'
import { DOMWrapper, enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppAccessSecuritySettings from '@/views/settings/tabs/AppAccessSecuritySettings.vue'
import type { AccessSecuritySettings } from '@/api/systemSettings'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { SHORT_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'

const defaultProxies = [
  '127.0.0.1/8',
  '::1/128',
  '10.0.0.0/8',
  '172.16.0.0/12',
  '192.168.0.0/16',
  'fc00::/7',
]

const initialState: AccessSecuritySettings = {
  trusted_origins: ['https://qms.example.com'],
  trusted_proxies: [...defaultProxies],
  default_trusted_proxies: [...defaultProxies],
}

const mountView = async (
  options: {
    embedded?: boolean
    initial?: AccessSecuritySettings
    loadError?: unknown
  } = {},
) => {
  const state = options.initial ?? initialState
  const getReply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: state,
  })
  if (options.loadError) {
    getReply.mockRejectedValueOnce(options.loadError)
  }
  const postReply = vi
    .fn<(payload: unknown) => Promise<APIResponse<unknown>>>()
    .mockImplementation(async (payload) => {
      const body = payload as { trusted_origins?: string[]; trusted_proxies?: string[] }
      return {
        status: 200,
        message: '访问安全设置已更新',
        data: {
          trusted_origins: body.trusted_origins ?? state.trusted_origins,
          trusted_proxies: body.trusted_proxies ?? state.trusted_proxies,
          default_trusted_proxies: [...defaultProxies],
        },
      }
    })
  const adapter = vi.fn(async (config) => {
    const responseBody =
      config.method === 'get'
        ? await getReply()
        : await postReply(config.data ? JSON.parse(config.data) : {})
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

  const wrapper = mount(AppAccessSecuritySettings, {
    props: { embedded: options.embedded ?? false },
    attachTo: document.body,
    global: {
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: {
        PageHeader: { template: '<header><h1>访问与代理安全</h1></header>' },
      },
    },
  })
  await flushPromises()

  const click = async (label: string) => {
    const button = wrapper.findAll('button').find((item) => item.text().trim() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }

  return { wrapper, getReply, postReply, adapter, click }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('AppAccessSecuritySettings 访问与代理安全', () => {
  it('加载受信任来源与私网代理说明，支持 embedded 隐藏 PageHeader', async () => {
    const { wrapper, adapter } = await mountView({ embedded: true })
    expect(adapter).toHaveBeenCalledTimes(1)
    expect(adapter.mock.calls[0]?.[0].url).toContain('/setting/access-security')
    expect(wrapper.find('h1').exists()).toBe(false)
    expect(wrapper.text()).toContain('默认已信任本机与局域网/Docker 常见私网代理')
    expect(wrapper.text()).toContain('127.0.0.1/8')
    expect(wrapper.text()).toContain('fc00::/7')

    const originsInput = wrapper.get<HTMLTextAreaElement>('textarea[aria-label="受信任来源列表"]')
    const proxiesInput = wrapper.get<HTMLTextAreaElement>(
      'textarea[aria-label="受信任代理 IP / 网段"]',
    )
    expect(originsInput.element.value).toBe('https://qms.example.com')
    expect(proxiesInput.element.value).toBe(defaultProxies.join('\n'))
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('编辑并保存来源与代理网段，支持恢复默认与就地确认清空', async () => {
    const { wrapper, postReply, click } = await mountView()
    const originsInput = wrapper.get<HTMLTextAreaElement>('textarea[aria-label="受信任来源列表"]')
    const proxiesInput = wrapper.get<HTMLTextAreaElement>(
      'textarea[aria-label="受信任代理 IP / 网段"]',
    )

    await originsInput.setValue('https://media.example.com\n\nhttp://192.168.1.10:12333  ')
    await proxiesInput.setValue('10.0.0.0/8\n203.0.113.10')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await click('保存设置')
    expect(postReply).toHaveBeenCalledWith({
      trusted_origins: ['https://media.example.com', 'http://192.168.1.10:12333'],
      trusted_proxies: ['10.0.0.0/8', '203.0.113.10'],
    })
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存成功',
        duration: SHORT_SUCCESS_DURATION_MS,
      }),
    )

    // 恢复默认私网代理
    await click('恢复默认私网代理')
    expect(proxiesInput.element.value).toBe(defaultProxies.join('\n'))
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    // 通过就地确认气泡清空列表并保存空数组
    await click('清空列表')
    const confirmBtn = new DOMWrapper(document.body)
      .findAll('.qms-inline-confirm button')
      .find((btn) => btn.text().trim() === '确认清空')
    expect(confirmBtn).toBeDefined()
    await confirmBtn!.trigger('click')
    await flushPromises()
    expect(proxiesInput.element.value).toBe('')

    await click('保存设置')
    expect(postReply).toHaveBeenLastCalledWith({
      trusted_origins: ['https://media.example.com', 'http://192.168.1.10:12333'],
      trusted_proxies: [],
    })
  })

  it('前端校验拦截非法来源路径与非法 CIDR 前缀，不发起请求', async () => {
    const { wrapper, postReply, click } = await mountView()
    const originsInput = wrapper.get<HTMLTextAreaElement>('textarea[aria-label="受信任来源列表"]')
    const proxiesInput = wrapper.get<HTMLTextAreaElement>(
      'textarea[aria-label="受信任代理 IP / 网段"]',
    )

    await originsInput.setValue('https://qms.example.com/subpath')
    await click('保存设置')
    expect(postReply).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(wrapper.text()).toContain('不能包含路径'))

    await originsInput.setValue('https://qms.example.com')
    await proxiesInput.setValue('192.168.1.0/99')
    await click('保存设置')
    expect(postReply).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(wrapper.text()).toContain('前缀长度必须在 0 到 32 之间'))
  })

  it('展示后端 field_errors 并保留用户输入', async () => {
    const { wrapper, postReply, click } = await mountView()
    const proxiesInput = wrapper.get<HTMLTextAreaElement>(
      'textarea[aria-label="受信任代理 IP / 网段"]',
    )
    await proxiesInput.setValue('not-an-ip')
    postReply.mockResolvedValueOnce({
      status: 400,
      message: '代理网段格式无效',
      data: null,
      error_code: 'INVALID_REQUEST',
      instance: '/request-errors/AccessSecFieldErr0000001',
      field_errors: [{ field: 'trusted_proxies[0]', message: '不是有效的 IP 或 CIDR' }],
    })

    await click('保存设置')
    await vi.waitFor(() =>
      expect(wrapper.text()).toContain('第 1 条代理网段无效：不是有效的 IP 或 CIDR'),
    )
    expect(proxiesInput.element.value).toBe('not-an-ip')
    expect(ElNotification.error).toHaveBeenCalledTimes(1)
  })

  it('首次加载失败禁用保存并支持重新加载恢复；取消和已处理认证失效保持静默', async () => {
    const { wrapper, postReply, click } = await mountView({
      loadError: new AxiosError('offline', 'ERR_NETWORK'),
    })
    const saveBtn = () => wrapper.findAll('button').find((btn) => btn.text().trim() === '保存设置')!

    expect(wrapper.get('.save-status').text()).toContain('加载访问与代理安全设置失败')
    expect(saveBtn().attributes('disabled')).toBeDefined()
    await wrapper.get('.save-status .el-alert__close-btn').trigger('click')
    expect(saveBtn().attributes('disabled')).toBeDefined()

    await click('重新加载')
    expect(saveBtn().attributes('disabled')).toBeUndefined()
    await click('保存设置')
    expect(postReply).toHaveBeenCalledTimes(1)

    const handled = new HttpResponseError({
      status: 401,
      data: {
        status: 401,
        message: '会话已失效',
        data: null,
        error_code: 'SESSION_INVALID',
        instance: '/request-errors/AccessSecAuth00000000001',
      },
    })
    markAuthInvalidationHandled(handled)
    for (const err of [new CanceledError(), handled]) {
      postReply.mockRejectedValueOnce(err)
      await click('保存设置')
    }
    expect(ElNotification.error).not.toHaveBeenCalled()
  })
})
