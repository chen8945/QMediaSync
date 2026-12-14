import axios, { CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import {
  ElInputNumber,
  ElMessage,
  ElNotification,
  ElSelect,
  type NotificationOptions,
} from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Component } from 'vue'
import AppAiSettings from '@/views/scrape/tabs/AppAiSettings.vue'
import AppTmdbSettings from '@/views/scrape/tabs/AppTmdbSettings.vue'
import { closeSettingsNotification } from '@/utils/settingsFeedback'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { createDeferred } from '../support/deferred'

const settings = {
  enable_ai: 'assist' as const,
  ai_protocol: 'openai_chat' as const,
  ai_enable_proxy: false,
  ai_base_url: 'https://ai.example.com',
  ai_api_key: 'ai-secret',
  ai_model_name: 'model',
  ai_prompt: '',
  ai_timeout_seconds: 60,
  tmdb_url: 'https://tmdb.example.com',
  tmdb_image_url: 'https://images.example.com',
  tmdb_enable_proxy: false,
  tmdb_api_key: 'tmdb-secret',
  tmdb_access_token: 'token-secret',
  fanart_api_key: 'fanart-secret',
  tmdb_language: 'zh-CN',
  tmdb_image_language: 'en-US',
}

const mountSettings = async (
  component: Component,
  initial: Record<string, unknown> = settings,
  loadError?: unknown,
  initialRead?: Promise<Record<string, unknown>>,
) => {
  const loadReply = vi.fn<() => Promise<Record<string, unknown>>>().mockResolvedValue(initial)
  if (loadError) loadReply.mockRejectedValueOnce(loadError)
  if (initialRead) loadReply.mockReturnValueOnce(initialRead)
  const reply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: null,
  })
  const adapter = vi.fn(async (config) => {
    const responseBody =
      config.method === 'get'
        ? { status: 200, message: '', data: await loadReply() }
        : await reply()
    return {
      config,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })
  const http = axios.create({ adapter })
  const wrapper = mount(component, {
    global: {
      provide: { [httpKey]: http },
      stubs: {
        PageHeader: true,
        RouterLink: { props: ['to'], template: '<a :href="to"><slot /></a>' },
      },
    },
  })
  await flushPromises()
  const act = async (label: string) => {
    const button = wrapper.findAll('button').find((item) => item.text() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  return { wrapper, reply, loadReply, adapter, act }
}

const formField = (wrapper: VueWrapper, label: string) => {
  const field = wrapper
    .findAll('.el-form-item')
    .find((item) => item.find('.el-form-item__label').text() === label)
  expect(field, `${label} 字段应存在`).toBeDefined()
  return field!
}

const fieldInput = (wrapper: VueWrapper, label: string) => formField(wrapper, label).get('input')

const rejectedRequest = (errorCode: string, status = 403) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      message: 'internal token-secret',
      error_code: errorCode ?? 'TEST_REQUEST_FAILED',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
    config: { method: 'post', url: '/api/scrape/test?api_key=token-secret' },
  })

type NotificationSpyCall = [Partial<NotificationOptions>]
const spyNotifications = () => ({
  success: vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() })),
  warning: vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() })),
  error: vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() })),
  info: vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() })),
})
let notifications: ReturnType<typeof spyNotifications>

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  notifications = spyNotifications()
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  vi.clearAllTimers()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe.each([
  { name: 'AI', component: AppAiSettings, urlLabel: 'API 接口地址' },
  {
    name: 'TMDB',
    component: AppTmdbSettings,
    urlLabel: 'TMDB 接口地址',
  },
])('$name 设置失败反馈', ({ component, urlLabel }) => {
  it('保存消息透传，提交后的应用警告通过通知展示', async () => {
    const { wrapper, reply, act } = await mountSettings(component)
    const message = '服务器确认已保存测试配置'
    reply.mockResolvedValueOnce({ status: 200, data: null, message })
    await act('保存设置')
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存成功',
      message,
      duration: 3500,
      position: 'top-right',
      showClose: true,
    })
    const successHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const warning = '测试配置已保存，运行应用需要重试'
    reply.mockResolvedValueOnce({ status: 200, data: null, message, warnings: [warning] })
    await act('保存设置')
    expect(successHandle.close).toHaveBeenCalledTimes(1)
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const [warningCall] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(warningCall).toMatchObject({
      title: '设置已保存，尚未完全生效',
      duration: 0,
      position: 'top-right',
      showClose: true,
    })
    expect(warningCall.message).toContain(message)
    expect(warningCall.message).toContain(warning)
  })

  it('连通性测试保留服务端消息和警告，TMDB 仍使用布尔结果判断', async () => {
    const { reply, act } = await mountSettings(component)
    const message = '服务器确认测试连接结果'
    const warning = '测试连接需要人工检查'
    reply.mockResolvedValueOnce({ status: 200, data: true, message, warnings: [warning] })
    await act('测试连通性')
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const [call] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(call).toMatchObject({ duration: 0, position: 'top-right', showClose: true })
    expect(call.message).toContain(message)
    expect(call.message).toContain(warning)
  })

  it('请求失败保留输入，恢复操作按钮，且不显示保存成功', async () => {
    const { wrapper, reply, act } = await mountSettings(component)
    const input = fieldInput(wrapper, urlLabel)
    await input.setValue('https://changed.example.com')
    reply.mockResolvedValueOnce({
      status: 500,
      message: '配置文件不可写',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })

    await act('保存设置')

    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(notifications.success).not.toHaveBeenCalled()
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存失败',
      message: '配置文件不可写',
      duration: 0,
      position: 'top-right',
      showClose: true,
    })
    expect((input.element as HTMLInputElement).value).toBe('https://changed.example.com')
    expect(input.attributes('disabled')).toBeUndefined()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({ method: 'POST', status: 500 }),
    )
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
  })

  it('测试的业务失败即使携带 data:true 也不显示连接成功', async () => {
    const { reply, act } = await mountSettings(component)
    reply.mockResolvedValueOnce({
      status: 500,
      message: '接口地址不可达',
      data: true,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('测试连通性')
    expect(notifications.success).not.toHaveBeenCalled()
    expect(notifications.error).toHaveBeenCalledTimes(1)
    const [call] = notifications.error.mock.calls[0] as NotificationSpyCall
    expect(call).toMatchObject({
      title: '测试失败',
      message: '接口地址不可达',
      duration: 0,
    })
    expect(call.title).not.toContain('连接成功')
    expect(call.title).not.toContain('测试成功')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it.each([
    ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
    ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
  ])('测试请求被 %s 拒绝时展示请求原因，错误通知持久保留', async (code, message) => {
    const { reply, act } = await mountSettings(component)
    reply.mockRejectedValueOnce(rejectedRequest(code))
    await act('测试连通性')

    expect(notifications.error).toHaveBeenCalledTimes(1)
    const [call] = notifications.error.mock.calls[0] as NotificationSpyCall
    expect(call.title).toBe('测试失败')
    expect(call.message).toContain(message)
    expect(call.title).not.toContain('连接失败')
    expect(call.message).not.toContain('网络连接和设置')
    expect(call.duration).toBe(0)
    expect(ElMessage.error).not.toHaveBeenCalled()
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(errorHandle.close).not.toHaveBeenCalled()
  })

  it('读取设置失败只显示内联重试提示条，保留空表单默认值', async () => {
    const { wrapper } = await mountSettings(
      component,
      settings,
      rejectedRequest('REQUEST_ORIGIN_INVALID'),
    )
    expect(wrapper.get('.save-status').text()).toContain('获取设置失败')
    expect(wrapper.get('.save-status').text()).toContain('访问地址校验失败')
    expect((fieldInput(wrapper, urlLabel).element as HTMLInputElement).value).toBe('')
    expect(notifications.error).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('首次读取失败后关闭提示仍不能保存，重试成功后恢复原配置和保存能力', async () => {
    const { wrapper, reply, loadReply, act } = await mountSettings(
      component,
      settings,
      rejectedRequest('REQUEST_ORIGIN_INVALID'),
    )
    const save = wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    expect(save.attributes('disabled')).toBeDefined()
    await act('保存设置')
    expect(reply).not.toHaveBeenCalled()

    await wrapper.get('.save-status .el-alert__close-btn').trigger('click')
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(save.attributes('disabled')).toBeDefined()
    await act('保存设置')
    expect(reply).not.toHaveBeenCalled()

    loadReply.mockRejectedValueOnce(rejectedRequest('CSRF_TOKEN_INVALID'))
    await act('重试加载')
    expect(wrapper.get('.save-status').text()).toContain('请求安全校验失败')
    expect(save.attributes('disabled')).toBeDefined()

    await act('重试加载')
    expect(save.attributes('disabled')).toBeUndefined()
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect((fieldInput(wrapper, urlLabel).element as HTMLInputElement).value).toBe(
      component === AppAiSettings ? settings.ai_base_url : settings.tmdb_url,
    )
    await act('保存设置')
    expect(reply).toHaveBeenCalledTimes(1)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存成功',
      duration: 3500,
    })
  })

  it('首次读取在途时禁止保存默认配置', async () => {
    const pending = createDeferred<typeof settings>()
    const { wrapper, reply, act } = await mountSettings(
      component,
      settings,
      undefined,
      pending.promise,
    )
    const save = wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    expect(save.attributes('disabled')).toBeDefined()
    await act('保存设置')
    expect(reply).not.toHaveBeenCalled()
    pending.resolve(settings)
    await flushPromises()
    expect(save.attributes('disabled')).toBeUndefined()
  })

  it.each(['保存设置', '测试连通性'] as const)(
    '%s 通知关闭后，新错误仍显示且不被旧成功计时器清除',
    async (action) => {
      const { reply, act } = await mountSettings(component)
      reply.mockResolvedValueOnce({ status: 200, message: '', data: true })
      await act(action)
      expect(notifications.success).toHaveBeenCalledTimes(1)
      const [successOptions] = notifications.success.mock.calls[0] as NotificationSpyCall
      successOptions.onClose?.({} as never)

      reply.mockRejectedValueOnce(rejectedRequest('REQUEST_ORIGIN_INVALID'))
      await act(action)
      expect(notifications.error).toHaveBeenCalledTimes(1)
      expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0].message).toContain(
        '访问地址校验失败',
      )
      const firstErrorHandle = notifications.error.mock.results[0]!.value as {
        close: ReturnType<typeof vi.fn>
      }
      await vi.advanceTimersByTimeAsync(6000)
      expect(firstErrorHandle.close).not.toHaveBeenCalled()

      const [firstErrorOptions] = notifications.error.mock.calls[0] as NotificationSpyCall
      firstErrorOptions.onClose?.({} as never)
      reply.mockRejectedValueOnce(rejectedRequest('CSRF_TOKEN_INVALID'))
      await act(action)
      expect(notifications.error).toHaveBeenCalledTimes(2)
      expect((notifications.error.mock.calls[1] as NotificationSpyCall)[0].message).toContain(
        '请求安全校验失败',
      )
    },
  )

  it('保存与测试连通性使用独立 scope，互不覆盖', async () => {
    const { reply, act } = await mountSettings(component)
    await act('保存设置')
    expect(notifications.success).toHaveBeenCalledTimes(1)
    const saveHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }

    reply.mockResolvedValueOnce({ status: 200, message: '', data: true })
    await act('测试连通性')
    expect(notifications.success).toHaveBeenCalledTimes(2)
    expect(saveHandle.close).not.toHaveBeenCalled()
  })

  it.each(['保存设置', '测试连通性'])('取消或已处理的认证失败不在%s时重复提示', async (action) => {
    const { wrapper, reply, act } = await mountSettings(component)
    const handled = rejectedRequest('SESSION_INVALID', 401)
    markAuthInvalidationHandled(handled)
    for (const failure of [new CanceledError(), handled]) {
      reply.mockRejectedValueOnce(failure)
      await act(action)
      expect(wrapper.find('.save-status').exists()).toBe(false)
      expect(notifications.error).not.toHaveBeenCalled()
      expect(notifications.warning).not.toHaveBeenCalled()
      expect(notifications.success).not.toHaveBeenCalled()
    }
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('主保存按钮使用主题蓝、挂载 .qms-action-bar 并接入 SettingsDirtyBar', async () => {
    const { wrapper, act } = await mountSettings(component)
    const saveBtn = wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    const testBtn = wrapper.findAll('button').find((button) => button.text() === '测试连通性')!
    expect(saveBtn.classes()).toContain('el-button--primary')
    expect(saveBtn.classes()).not.toContain('el-button--success')
    expect(testBtn.classes()).not.toContain('el-button--primary')
    expect(wrapper.find('.qms-action-bar').exists()).toBe(true)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    const input = fieldInput(wrapper, urlLabel)
    const originalValue = (input.element as HTMLInputElement).value
    await input.setValue('https://dirty.example.com')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await act('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect((input.element as HTMLInputElement).value).toBe(originalValue)

    await input.setValue('https://dirty.example.com')
    await act('保存设置')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('测试连通性与保存互斥禁用且底栏按钮使用 large 尺寸，卸载时关闭通知', async () => {
    const { wrapper, reply } = await mountSettings(component)
    const saveBtn = wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    const testBtn = wrapper.findAll('button').find((button) => button.text() === '测试连通性')!
    expect(saveBtn.classes()).toContain('el-button--large')
    expect(testBtn.classes()).toContain('el-button--large')

    const pendingTest = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pendingTest.promise)
    await testBtn.trigger('click')
    await flushPromises()
    expect(testBtn.attributes('disabled')).toBeDefined()
    expect(saveBtn.attributes('disabled')).toBeDefined()

    pendingTest.resolve({ status: 200, message: '', data: true })
    await flushPromises()
    expect(notifications.success).toHaveBeenCalledTimes(1)
    const handle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }

    wrapper.unmount()
    expect(handle.close).toHaveBeenCalledTimes(1)
  })

  it('之前保存成功的计时器不会清除新的保存失败提示，且长描述采用 5500ms', async () => {
    const { reply, act } = await mountSettings(component)
    reply.mockResolvedValueOnce({
      status: 200,
      data: null,
      message: '服务器已确认保存超过二十八个字符的长说明文案用于测试延长停留时长',
    })
    await act('保存设置')
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0].duration).toBe(5500)
    const successHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    reply.mockRejectedValueOnce(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    await act('保存设置')
    expect(successHandle.close).toHaveBeenCalledTimes(1)
    expect(notifications.error).toHaveBeenCalledTimes(1)
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(errorHandle.close).not.toHaveBeenCalled()
  })
})

describe('AI 识别设置', () => {
  it('保留模型名称与 API Key 的本地关联校验，保存与测试均内联提示而不发送无效请求', async () => {
    const { wrapper, reply, act } = await mountSettings(AppAiSettings)
    await fieldInput(wrapper, 'API Key').setValue('')
    await act('保存设置')
    expect(reply).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    await vi.waitFor(() =>
      expect(wrapper.get('.el-form-item__error').text()).toContain(
        '如果填写了模型名称，必须填写 API Key',
      ),
    )
    expect((fieldInput(wrapper, '模型名称').element as HTMLInputElement).value).toBe('model')
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(notifications.error).not.toHaveBeenCalled()
    expect(notifications.success).not.toHaveBeenCalled()

    await act('测试连通性')
    expect(reply).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    await vi.waitFor(() =>
      expect(wrapper.get('.el-form-item__error').text()).toContain(
        '如果填写了模型名称，必须填写 API Key',
      ),
    )
  })

  it('业务失败展示字段原因与服务端测试失败原因', async () => {
    const { reply, act } = await mountSettings(AppAiSettings)
    reply.mockResolvedValueOnce({
      status: 500,
      message: 'ai_base_url：只支持 http 或 https',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('保存设置')
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0].message).toContain(
      'AI 接口地址只支持 HTTP 或 HTTPS',
    )
    const saveErrorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }

    reply.mockResolvedValueOnce({
      status: 500,
      message: 'AI 服务返回 401',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('测试连通性')
    expect(notifications.error).toHaveBeenCalledTimes(2)
    expect(saveErrorHandle.close).not.toHaveBeenCalled()
    const [testErrorCall] = notifications.error.mock.calls[1] as NotificationSpyCall
    expect(testErrorCall.title).toBe('测试失败')
    expect(testErrorCall.title).not.toContain('测试成功')
    expect(testErrorCall.message).toContain('AI 服务返回 401')
    expect(ElMessage.error).not.toHaveBeenCalled()
    const testErrorHandle = notifications.error.mock.results[1]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(testErrorHandle.close).not.toHaveBeenCalled()
  })

  it('连接测试与保存都使用当前草稿的全部字段（含协议、代理、提示词与超时）', async () => {
    const { wrapper, adapter, act } = await mountSettings(AppAiSettings)
    await fieldInput(wrapper, '请求超时时间').setValue('9')
    await fieldInput(wrapper, 'API 接口地址').setValue('https://draft.example.com')
    await formField(wrapper, '使用系统代理').get('[role="switch"]').trigger('click')
    await formField(wrapper, '自定义提示词').get('textarea').setValue('仅输出影视标题')
    await act('测试连通性')
    await act('保存设置')
    const requests = adapter.mock.calls
      .map(([config]) => config)
      .filter((config) => config.method === 'post')
    const expectedPayload = {
      enable_ai: 'assist',
      ai_protocol: 'openai_chat',
      ai_enable_proxy: true,
      ai_base_url: 'https://draft.example.com',
      ai_api_key: settings.ai_api_key,
      ai_model_name: settings.ai_model_name,
      ai_prompt: '仅输出影视标题',
      ai_timeout_seconds: 9,
    }
    expect(requests.map((config) => [config.url, JSON.parse(config.data)])).toEqual([
      ['/api/scrape/ai-test', expectedPayload],
      ['/api/scrape/ai-settings', expectedPayload],
    ])
    expect(requests[0].timeout).toBe(120000)
  })

  it('支持 4 种接口协议切换并更新对应地址/模型占位提示', async () => {
    const { wrapper, adapter, act } = await mountSettings(AppAiSettings, {
      ...settings,
      ai_base_url: '',
      ai_api_key: '',
      ai_model_name: '',
    })

    const protocolSelect = formField(wrapper, '接口协议').getComponent(ElSelect)
    expect(fieldInput(wrapper, 'API 接口地址').attributes('placeholder')).toBe(
      'https://api.siliconflow.cn',
    )
    expect(fieldInput(wrapper, '模型名称').attributes('placeholder')).toBe(
      'Qwen/Qwen2.5-7B-Instruct',
    )

    const expectations = [
      ['openai_responses', 'https://api.openai.com', 'gpt-4o-mini'],
      ['anthropic_messages', 'https://api.anthropic.com', 'claude-3-5-haiku-latest'],
      ['gemini', 'https://generativelanguage.googleapis.com', 'gemini-2.5-flash'],
      ['openai_chat', 'https://api.siliconflow.cn', 'Qwen/Qwen2.5-7B-Instruct'],
    ] as const

    for (const [protocol, basePlaceholder, modelPlaceholder] of expectations) {
      protocolSelect.vm.$emit('update:modelValue', protocol)
      await flushPromises()
      expect(fieldInput(wrapper, 'API 接口地址').attributes('placeholder')).toBe(basePlaceholder)
      expect(fieldInput(wrapper, '模型名称').attributes('placeholder')).toBe(modelPlaceholder)
    }

    // 切到 gemini 并填写完整凭据后，保存和测试均提交 gemini 协议
    protocolSelect.vm.$emit('update:modelValue', 'gemini')
    await flushPromises()
    await fieldInput(wrapper, 'API 接口地址').setValue('https://generativelanguage.googleapis.com')
    await fieldInput(wrapper, 'API Key').setValue('gemini-key')
    await fieldInput(wrapper, '模型名称').setValue('gemini-2.5-flash')
    await act('测试连通性')
    await act('保存设置')

    const posts = adapter.mock.calls
      .map(([config]) => config)
      .filter((config) => config.method === 'post')
    expect(posts).toHaveLength(2)
    expect(JSON.parse(posts[0]!.data)).toMatchObject({
      ai_protocol: 'gemini',
      ai_base_url: 'https://generativelanguage.googleapis.com',
      ai_api_key: 'gemini-key',
      ai_model_name: 'gemini-2.5-flash',
    })
    expect(JSON.parse(posts[1]!.data)).toMatchObject({ ai_protocol: 'gemini' })
  })

  it('代理开关提供网络代理快捷链接，超时时间严格对齐 5–300 秒且默认 60 秒', async () => {
    const { wrapper, adapter, act } = await mountSettings(AppAiSettings, {
      ...settings,
      ai_timeout_seconds: 0,
    })

    const proxyRow = formField(wrapper, '使用系统代理')
    expect(proxyRow.get('a').attributes('href')).toBe('/settings/operations#network')

    const timeoutInput = formField(wrapper, '请求超时时间').getComponent(ElInputNumber)
    expect(timeoutInput.props('min')).toBe(5)
    expect(timeoutInput.props('max')).toBe(300)
    expect(timeoutInput.props('precision')).toBe(0)
    expect(timeoutInput.props('modelValue')).toBe(60)

    timeoutInput.vm.$emit('update:modelValue', 300)
    await flushPromises()
    await act('保存设置')
    const post = adapter.mock.calls
      .map(([config]) => config)
      .find((config) => config.method === 'post')!
    expect(JSON.parse(post.data).ai_timeout_seconds).toBe(300)
  })

  it('支持显式清空自定义 ai_prompt 为空字符串并恢复内置默认提示词', async () => {
    const { wrapper, adapter, act } = await mountSettings(AppAiSettings, {
      ...settings,
      ai_prompt: '已有自定义提示词',
    })

    expect(formField(wrapper, '自定义提示词').get('textarea').element.value).toBe(
      '已有自定义提示词',
    )
    await act('恢复默认提示词')
    expect(formField(wrapper, '自定义提示词').get('textarea').element.value).toBe('')
    expect(formField(wrapper, '自定义提示词').text()).toContain('当前将使用内置默认提示词')

    await act('保存设置')
    await act('测试连通性')
    const posts = adapter.mock.calls
      .map(([config]) => config)
      .filter((config) => config.method === 'post')
    expect(posts).toHaveLength(2)
    expect(JSON.parse(posts[0]!.data).ai_prompt).toBe('')
    expect(JSON.parse(posts[1]!.data).ai_prompt).toBe('')
  })

  it('assist + openai_chat 留空凭据可直接通过内置默认配置测试与保存', async () => {
    const { adapter, act } = await mountSettings(AppAiSettings, {
      ...settings,
      enable_ai: 'assist',
      ai_protocol: 'openai_chat',
      ai_base_url: '',
      ai_api_key: '',
      ai_model_name: '',
      ai_prompt: '',
      ai_timeout_seconds: 60,
    })

    await act('测试连通性')
    await act('保存设置')

    const posts = adapter.mock.calls
      .map(([config]) => config)
      .filter((config) => config.method === 'post')
    expect(posts).toHaveLength(2)
    expect(JSON.parse(posts[0]!.data)).toEqual({
      enable_ai: 'assist',
      ai_protocol: 'openai_chat',
      ai_enable_proxy: false,
      ai_base_url: '',
      ai_api_key: '',
      ai_model_name: '',
      ai_prompt: '',
      ai_timeout_seconds: 60,
    })
    expect(notifications.success).toHaveBeenCalledTimes(2)
  })

  it('enforce 模式、非 openai_chat 协议或部分凭据缺失时展示清晰字段错误并阻断无效测试', async () => {
    const { wrapper, reply, act } = await mountSettings(AppAiSettings, {
      ...settings,
      enable_ai: 'assist',
      ai_protocol: 'openai_chat',
      ai_base_url: '',
      ai_api_key: '',
      ai_model_name: '',
    })

    // 1) 切换至强制使用模式，三项留空直接提示字段错误
    await wrapper.get('input[type="radio"][value="enforce"]').setValue()
    await flushPromises()
    await act('测试连通性')
    expect(reply).not.toHaveBeenCalled()
    await vi.waitFor(() => {
      expect(formField(wrapper, 'API 接口地址').text()).toContain(
        '强制使用模式下不支持内置默认配置',
      )
      expect(formField(wrapper, 'API Key').text()).toContain('强制使用模式下不支持内置默认配置')
      expect(formField(wrapper, '模型名称').text()).toContain('强制使用模式下不支持内置默认配置')
    })

    // 2) 切回辅助识别并选择 anthropic_messages，留空凭据提示当前协议不支持内置默认配置
    await wrapper.get('input[type="radio"][value="assist"]').setValue()
    formField(wrapper, '接口协议')
      .getComponent(ElSelect)
      .vm.$emit('update:modelValue', 'anthropic_messages')
    await flushPromises()
    await act('测试连通性')
    expect(reply).not.toHaveBeenCalled()
    await vi.waitFor(() => {
      expect(formField(wrapper, 'API 接口地址').text()).toContain('当前接口协议不支持内置默认配置')
    })

    // 3) 切回 openai_chat 但只填写 API Key（部分凭据），拦截并提示补全地址和模型
    formField(wrapper, '接口协议')
      .getComponent(ElSelect)
      .vm.$emit('update:modelValue', 'openai_chat')
    await flushPromises()
    await fieldInput(wrapper, 'API Key').setValue('only-key')
    await act('测试连通性')
    expect(reply).not.toHaveBeenCalled()
    await vi.waitFor(() => {
      expect(formField(wrapper, 'API 接口地址').text()).toContain('必须同时填写 API 接口地址')
      expect(formField(wrapper, '模型名称').text()).toContain('必须填写模型名称')
    })
  })

  it('服务端返回 400 INVALID_REQUEST field_errors 时在对应字段展示内联错误', async () => {
    const { wrapper, reply, act } = await mountSettings(AppAiSettings)
    reply.mockResolvedValueOnce({
      status: 400,
      message: '请填写 API Key、接口地址和模型名称',
      data: null,
      error_code: 'INVALID_REQUEST',
      field_errors: [
        { field: 'ai_base_url', message: '只支持 http 或 https' },
        { field: 'ai_api_key', message: '必须填写' },
      ],
      instance: '/request-errors/ComponentTestFailure0001',
    })

    await act('测试连通性')
    await vi.waitFor(() => {
      expect(formField(wrapper, 'API 接口地址').text()).toContain('AI 接口地址只支持 HTTP 或 HTTPS')
      expect(formField(wrapper, 'API Key').text()).toContain('请填写 API Key')
    })
    expect(notifications.error).toHaveBeenCalledTimes(1)
  })
})

describe('TMDB 刮削设置', () => {
  it('请求成功但 data:false 表示连接失败，之前测试成功的计时器不清除错误通知', async () => {
    const { reply, act } = await mountSettings(AppTmdbSettings)
    reply.mockResolvedValueOnce({ status: 200, message: '', data: true })
    await act('测试连通性')
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '连接成功',
      duration: 3500,
    })
    const successHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }

    reply.mockResolvedValueOnce({ status: 200, message: '', data: false })
    await act('测试连通性')
    expect(successHandle.close).toHaveBeenCalledTimes(1)
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '连接失败',
      message: 'TMDB 连通性测试失败，请检查设置',
      duration: 0,
    })
    expect(ElMessage.error).not.toHaveBeenCalled()
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(errorHandle.close).not.toHaveBeenCalled()
  })

  it('保留隐藏凭据、语言和 fanart 配置，且不再提交废弃的 local_max_threads 字段', async () => {
    const { wrapper, adapter, act } = await mountSettings(AppTmdbSettings)
    await fieldInput(wrapper, 'TMDB 密钥').setValue('')
    await act('保存设置')
    await act('测试连通性')
    const requests = adapter.mock.calls
      .map(([config]) => config)
      .filter((config) => config.method === 'post')
    const connection = {
      tmdb_url: settings.tmdb_url,
      tmdb_image_url: settings.tmdb_image_url,
      tmdb_enable_proxy: false,
      tmdb_api_key: '',
      tmdb_access_token: 'token-secret',
      tmdb_language: 'zh-CN',
      tmdb_image_language: 'en-US',
    }
    expect(JSON.parse(requests[0].data)).toEqual({
      ...connection,
      fanart_api_key: 'fanart-secret',
    })
    expect(JSON.parse(requests[1].data)).toEqual(connection)
    expect(requests[1].timeout).toBe(20000)
  })
})
