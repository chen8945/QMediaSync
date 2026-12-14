import axios, { AxiosError, CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ElMessage, ElNotification, type NotificationOptions } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import MediaServerSettings from '@/components/media-library/MediaServerSettings.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { closeSettingsNotification } from '@/utils/settingsFeedback'
import type { APIResponse } from '@/api/types'
import { createDeferred } from '../support/deferred'

const settings = {
  enabled: true,
  emby_url: 'http://emby:8096',
  emby_api_key: 'private-key',
  sync_enabled: 1,
  sync_cron: '0 * * * *',
  selected_libraries: '["movies"]',
}
const rejectedRequest = (errorCode: string, status = 403) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      error_code: errorCode ?? 'TEST_REQUEST_FAILED',
      message: 'internal private-key',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
    config: { method: 'post', url: '/api/setting/emby/parse?api_key=private-key' },
  })
const mountSettings = async (
  configError?: unknown,
  syncError = '',
  config: (typeof settings & { sync_all_libraries?: number }) | null = settings,
  libraryError?: unknown,
) => {
  const getReply = vi.fn(async (url: string): Promise<APIResponse<unknown>> => {
    if (url.endsWith('/setting/emby-config')) {
      if (configError) throw configError
      return { status: 200, message: '', data: { exists: config !== null, config } }
    }
    if (url.endsWith('/emby/libraries')) {
      if (libraryError) throw libraryError
      return { status: 200, message: '', data: [] }
    }
    if (url.endsWith('/setting/cron')) return { status: 200, message: '', data: [] }
    return {
      status: 200,
      message: '',
      data: { is_running: false, sync_enabled: 1, total_items: 0, last_error: syncError },
    }
  })
  const reply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: { restart_required: false },
    warnings: [],
  })
  const adapter = vi.fn(async (config) => {
    const responseBody = config.method === 'get' ? await getReply(config.url) : await reply()
    return {
      config,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })
  const wrapper = mount(MediaServerSettings, {
    props: { serverType: 'emby', active: true },
    attachTo: document.body,
    global: {
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: { PageHeader: true, RouterLink: true },
    },
  })
  await flushPromises()
  const act = async (label: string) => {
    const button = wrapper.findAll('button').find((item) => item.text() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  return { wrapper, reply, getReply, adapter, act }
}
const input = (wrapper: VueWrapper, label: string) =>
  wrapper
    .findAll('.el-form-item')
    .find((item) => item.find('.el-form-item__label').text() === label)!
    .get('input')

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
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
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
  document.body.innerHTML = ''
})

describe('MediaServerSettings Emby 设置请求反馈', () => {
  it('尚未配置时同步默认关闭，首次保存不擅自开启', async () => {
    const { wrapper, adapter, act } = await mountSettings(undefined, '', null)
    expect(input(wrapper, '启用同步').element).toHaveProperty('checked', false)
    await act('保存设置')
    const post = adapter.mock.calls.find(([config]) => config.method === 'post')![0]
    expect(JSON.parse(post.data)).toMatchObject({ enabled: false, sync_enabled: 0 })
    expect(wrapper.find('.emby-status-alert').exists()).toBe(false)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存成功',
      duration: 3500,
      position: 'top-right',
      showClose: true,
    })
  })

  it('首次读取失败不能保存默认配置，重试读取成功后才允许保存', async () => {
    const { wrapper, reply, getReply, act } = await mountSettings(
      rejectedRequest('REQUEST_ORIGIN_INVALID'),
    )
    const save = () => wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    expect(save().attributes('disabled')).toBeDefined()
    expect(wrapper.get('.emby-status-alert').text()).toContain('请求被 QMediaSync 拒绝')
    expect(notifications.error).not.toHaveBeenCalled()
    await act('保存设置')
    expect(reply).not.toHaveBeenCalled()
    getReply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: { exists: true, config: settings },
    })
    await act('重试加载')
    expect(wrapper.find('.emby-status-alert').exists()).toBe(false)
    expect((input(wrapper, 'Emby 服务器地址').element as HTMLInputElement).value).toBe(
      settings.emby_url,
    )
    expect(save().attributes('disabled')).toBeUndefined()
    await act('保存设置')
    expect(reply).toHaveBeenCalledTimes(1)
    expect(notifications.success).toHaveBeenCalledTimes(1)
  })

  it('业务失败保留输入和选择，只显示一次具体原因', async () => {
    const { wrapper, reply, act, adapter } = await mountSettings()
    await input(wrapper, 'Emby 服务器地址').setValue('http://changed:8096')
    await input(wrapper, 'Emby API Key').setValue('private-new-key')
    reply.mockResolvedValueOnce({
      status: 500,
      message: 'Emby 配置暂时不可写',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('保存设置')
    expect(wrapper.find('.emby-status-alert').exists()).toBe(false)
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存 Emby 配置失败',
      message: 'Emby 配置暂时不可写',
      duration: 0,
      position: 'top-right',
      showClose: true,
    })
    expect(notifications.success).not.toHaveBeenCalled()
    expect((input(wrapper, 'Emby 服务器地址').element as HTMLInputElement).value).toBe(
      'http://changed:8096',
    )
    expect((input(wrapper, 'Emby API Key').element as HTMLInputElement).value).toBe(
      'private-new-key',
    )
    const payload = JSON.parse(
      adapter.mock.calls.find(([config]) => config.method === 'post')![0].data,
    )
    expect(payload.selected_libraries).toBe('["movies"]')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(errorHandle.close).not.toHaveBeenCalled()
  })

  it.each([
    ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
    ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
  ])('提取请求被 %s 拒绝时不会误报 Emby 连通性', async (code, message) => {
    const { reply, act } = await mountSettings()
    reply.mockRejectedValueOnce(rejectedRequest(code))
    await act('提取媒体信息')
    expect(notifications.error).toHaveBeenCalledTimes(1)
    const [call] = notifications.error.mock.calls[0] as NotificationSpyCall
    expect(call.title).toBe('请求被 QMediaSync 拒绝')
    expect(call.message).toContain(message)
    expect(call.message).not.toMatch(/无法连接|网络错误|提取媒体信息成功/)
    expect(call.duration).toBe(0)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('加载配置失败使用安全错误条，保存后的回读失败保留编辑值', async () => {
    const { wrapper, getReply, reply, act } = await mountSettings()
    await input(wrapper, 'Emby 服务器地址').setValue('http://changed:8096')
    getReply.mockRejectedValueOnce(new AxiosError('private-key', 'ERR_NETWORK'))
    await act('保存设置')
    expect(notifications.success).toHaveBeenCalledTimes(1)
    const successHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: 'Emby 配置已保存，但刷新失败',
      duration: 0,
    })
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0].message).toContain(
      '无法获取服务器响应',
    )
    expect(successHandle.close).not.toHaveBeenCalled()
    const readbackHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    expect((input(wrapper, 'Emby 服务器地址').element as HTMLInputElement).value).toBe(
      'http://changed:8096',
    )
    expect(ElMessage.error).not.toHaveBeenCalled()
    await act('保存设置')
    expect(reply).toHaveBeenCalledTimes(2)
    expect(successHandle.close).toHaveBeenCalledTimes(1)
    expect(readbackHandle.close).toHaveBeenCalledTimes(1)
    expect(notifications.success).toHaveBeenCalledTimes(2)
  })

  it('同步全部媒体库时，初始加载和保存均不请求媒体库', async () => {
    const { getReply, act } = await mountSettings()
    await act('保存设置')
    expect(getReply.mock.calls.some(([url]) => url.endsWith('/emby/libraries'))).toBe(false)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0].title).toBe('保存成功')
  })

  it('首次读取配置成功但媒体库失败时允许保存，提示不能声称已保存', async () => {
    const { wrapper } = await mountSettings(
      undefined,
      '',
      { ...settings, sync_all_libraries: 0 },
      new AxiosError('unavailable', 'ERR_NETWORK'),
    )
    expect(wrapper.find('.emby-status-alert').exists()).toBe(false)
    expect(notifications.error).toHaveBeenCalledTimes(1)
    const [call] = notifications.error.mock.calls[0] as NotificationSpyCall
    expect(call.title).toContain('无法获取 Emby 媒体库')
    expect(call.title).not.toContain('已保存')
    expect(call.message).not.toContain('已保存')
    expect(
      wrapper
        .findAll('button')
        .find((button) => button.text() === '保存设置')!
        .attributes('disabled'),
    ).toBeUndefined()
  })

  it('保存后媒体库刷新失败保留已保存上下文，不覆盖成保存成功', async () => {
    const config = { ...settings, sync_all_libraries: 0 }
    const { getReply, act } = await mountSettings(undefined, '', config)
    getReply.mockImplementation(async (url: string) => {
      if (url.endsWith('/emby/libraries')) throw new AxiosError('private-key', 'ERR_NETWORK')
      return { status: 200, message: '', data: { exists: true, config } }
    })
    await act('保存设置')
    expect(notifications.success).toHaveBeenCalledTimes(1)
    const successHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    expect(notifications.error).toHaveBeenCalledTimes(1)
    const [errorCall] = notifications.error.mock.calls[0] as NotificationSpyCall
    expect(errorCall.title).toContain('Emby 配置已保存，但无法获取媒体库')
    expect(errorCall.title).not.toContain('保存成功')
    expect(errorCall.duration).toBe(0)
    expect(successHandle.close).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(errorHandle.close).not.toHaveBeenCalled()
  })

  it('保存前的选库请求失败不能覆盖已提交配置的应用警告', async () => {
    const { wrapper, getReply, reply, act } = await mountSettings()
    const libraries = createDeferred<void>()
    getReply.mockImplementationOnce(async () => {
      await libraries.promise
      throw new AxiosError('private-library-key', 'ERR_NETWORK')
    })
    await wrapper
      .findAll('.el-radio-button')
      .find((radio) => radio.text() === '指定媒体库')!
      .get('input')
      .setValue(true)
    await flushPromises()
    const readback = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(readback.promise)
    reply.mockResolvedValueOnce({
      status: 200,
      message: '配置已保存',
      data: { restart_required: false },
      warnings: ['代理未应用，请重新保存'],
    })
    await act('保存设置')
    libraries.resolve()
    await flushPromises()
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const warningHandle = notifications.warning.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const [duringReadback] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(duringReadback.title).toContain('配置已保存，尚未完全生效')
    expect(duringReadback.message).toContain('代理未应用，请重新保存')
    readback.resolve({
      status: 200,
      message: '',
      data: { exists: true, config: { ...settings, sync_all_libraries: 0 } },
    })
    await flushPromises()
    expect(notifications.error).not.toHaveBeenCalled()
    expect(warningHandle.close).not.toHaveBeenCalled()
  })

  it.each(['REQUEST_ORIGIN_INVALID', 'CSRF_TOKEN_INVALID'])(
    '保存后回读被 %s 拒绝仍说明配置已保存',
    async (code) => {
      const { getReply, act } = await mountSettings()
      getReply.mockRejectedValueOnce(rejectedRequest(code))
      await act('保存设置')
      expect(notifications.error).toHaveBeenCalledTimes(1)
      const [call] = notifications.error.mock.calls[0] as NotificationSpyCall
      expect(call.title).toContain('Emby 配置已保存，但刷新失败')
      expect(call.message).toContain('请求被 QMediaSync 拒绝')
      expect(call.message).toContain('校验失败')
    },
  )

  it('首次加载失败可见且不透传内部异常', async () => {
    const { wrapper } = await mountSettings(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    expect(wrapper.get('.emby-status-alert').text()).toContain('请求被 QMediaSync 拒绝')
    expect(wrapper.get('.emby-status-alert').text()).toContain('访问地址校验失败')
    expect(notifications.error).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it.each(['保存设置', '提取媒体信息', '启动全量同步'])(
    '%s 取消或已处理认证错误不提示',
    async (action) => {
      const { wrapper, reply, act } = await mountSettings()
      const handled = rejectedRequest('SESSION_INVALID', 401)
      markAuthInvalidationHandled(handled)
      for (const error of [new CanceledError(), handled]) {
        reply.mockRejectedValueOnce(error)
        await act(action)
        expect(wrapper.find('.emby-status-alert').exists()).toBe(false)
        expect(notifications.error).not.toHaveBeenCalled()
        expect(notifications.warning).not.toHaveBeenCalled()
        expect(notifications.success).not.toHaveBeenCalled()
      }
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it('启动业务失败不发起状态刷新或轮询，并展示固定原因', async () => {
    const { reply, getReply, act } = await mountSettings()
    const readsBeforeStart = getReply.mock.calls.length
    reply.mockResolvedValueOnce({
      status: 500,
      message: '已有 Emby 条目同步任务正在运行，请稍后再试',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('启动全量同步')
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      duration: 0,
      message: '已有 Emby 条目同步任务正在运行，请稍后再试',
    })
    expect(notifications.success).not.toHaveBeenCalled()
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(errorHandle.close).not.toHaveBeenCalled()
    expect(getReply).toHaveBeenCalledTimes(readsBeforeStart)
  })

  it('保存请求在途时禁用启动同步，避免保存结果覆盖同步反馈', async () => {
    const { wrapper, reply, act } = await mountSettings()
    const sync = () => wrapper.findAll('button').find((button) => button.text() === '启动全量同步')!
    const pending = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pending.promise)
    await act('保存设置')
    expect(sync().attributes('disabled')).toBeDefined()
    pending.resolve({ status: 200, message: '', data: { restart_required: false }, warnings: [] })
    await flushPromises()
    expect(sync().attributes('disabled')).toBeUndefined()
  })

  it('同步启动请求在途时禁用保存与提取，避免其结果覆盖同步反馈', async () => {
    const { wrapper, reply, act } = await mountSettings()
    const button = (label: string) =>
      wrapper.findAll('button').find((item) => item.text() === label)!
    const pending = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pending.promise)
    await act('启动全量同步')
    expect(button('保存设置').attributes('disabled')).toBeDefined()
    expect(button('提取媒体信息').attributes('disabled')).toBeDefined()
    pending.resolve({ status: 200, message: '', data: { restart_required: false }, warnings: [] })
    await flushPromises()
    expect(button('保存设置').attributes('disabled')).toBeUndefined()
    expect(button('提取媒体信息').attributes('disabled')).toBeUndefined()
  })

  it('Cron 保留 trim 参数，来源拒绝不误报表达式格式', async () => {
    const { wrapper, adapter, getReply } = await mountSettings()
    getReply.mockRejectedValueOnce(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    const cron = input(wrapper, '同步时间')
    await cron.setValue('  0 * * * *  ')
    await cron.trigger('blur')
    await flushPromises()
    expect(adapter.mock.calls.at(-1)?.[0].params).toEqual({ cron: '0 * * * *' })
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.get('.el-form-item__error').text()).toContain('访问地址校验失败')
    expect(wrapper.find('.emby-status-alert').exists()).toBe(false)
    expect(notifications.error).not.toHaveBeenCalled()
    expect(notifications.success).not.toHaveBeenCalled()
    expect(wrapper.get('.el-form-item__error').text()).not.toContain('请检查表达式格式')
  })

  it('Cron 失焦读取失败保留操作反馈，编辑和清空立即丢弃旧响应', async () => {
    const { wrapper, reply, getReply, act } = await mountSettings()
    reply.mockResolvedValueOnce({
      status: 500,
      message: 'Emby 配置暂时不可写',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act('保存设置')
    expect(notifications.error).toHaveBeenCalledTimes(1)
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const cron = input(wrapper, '同步时间')
    const old = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(old.promise)
    await cron.setValue('0 2 * * *')
    await cron.trigger('blur')
    await flushPromises()
    await cron.setValue('0 3 * * *')
    getReply.mockRejectedValueOnce(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    await cron.trigger('blur')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.get('.el-form-item__error').text()).toContain('访问地址校验失败')
    old.resolve({ status: 200, message: '', data: ['2030-01-01'] })
    await flushPromises()
    expect(wrapper.get('.el-form-item__error').text()).toContain('访问地址校验失败')
    expect(wrapper.text()).not.toContain('2030-01-01')
    const pending = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(pending.promise)
    await cron.trigger('blur')
    await flushPromises()
    await cron.setValue('')
    pending.resolve({
      status: 500,
      message: '过期查询失败',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.find('.el-form-item__error').exists()).toBe(false)
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect(errorHandle.close).not.toHaveBeenCalled()
  })

  it('同步错误卡片不渲染后台异常中的 URL 和凭据', async () => {
    const { wrapper } = await mountSettings(undefined, 'GET http://emby?api_key=private-key failed')
    expect(wrapper.get('.error-card').text()).toContain('上次同步失败，请查看服务日志')
    expect(wrapper.get('.error-card').text()).not.toContain('private-key')
  })

  it('保存按钮为主题蓝，CronPreviewInput 展示下次执行时间，SettingsDirtyBar 正确跟踪与放弃更改', async () => {
    const failed = await mountSettings(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    expect(failed.wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    const { wrapper, getReply, act } = await mountSettings()
    const saveButton = wrapper.findAll('button').find((btn) => btn.text() === '保存设置')!
    expect(saveButton.classes()).toContain('el-button--primary')
    expect(saveButton.classes()).not.toContain('el-button--success')
    const extractButton = wrapper.findAll('button').find((btn) => btn.text() === '提取媒体信息')!
    expect(extractButton.classes()).not.toContain('el-button--primary')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    getReply.mockResolvedValueOnce({ status: 200, message: '', data: ['2026-08-01 02:00:00'] })
    const cron = input(wrapper, '同步时间')
    await cron.setValue('0 2 * * *')
    await cron.trigger('blur')
    await flushPromises()
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('2026-08-01 02:00:00')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await act('放弃更改')
    expect((cron.element as HTMLInputElement).value).toBe('0 * * * *')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await input(wrapper, 'Emby API Key').setValue('updated-key')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    await act('保存设置')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('初次读取失败保持内联重试条，提取、同步与保存通过右上角通知展示且不触发视口滚动', async () => {
    const scroll = vi.spyOn(HTMLElement.prototype, 'scrollIntoView').mockImplementation(() => {})
    const failed = await mountSettings(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    expect(failed.wrapper.find('.emby-status-alert').exists()).toBe(true)
    expect(scroll).not.toHaveBeenCalled()

    const { act } = await mountSettings()
    await act('提取媒体信息')
    await act('启动全量同步')
    await act('保存设置')
    expect(scroll).not.toHaveBeenCalled()
    expect(notifications.success).toHaveBeenCalledTimes(3)
    for (const [call] of notifications.success.mock.calls as NotificationSpyCall[]) {
      expect(call).toMatchObject({ position: 'top-right', showClose: true, duration: 3500 })
    }
  })

  it('取消勾选媒体库后再重新勾选不因数组顺序变化触发假 dirty', async () => {
    const libraries = [
      { library_id: 'lib-a', name: '电影' },
      { library_id: 'lib-b', name: '剧集' },
    ]
    const config = {
      ...settings,
      sync_all_libraries: 0,
      selected_libraries: '["lib-a","lib-b"]',
    }
    const getReply = vi.fn(async (url: string): Promise<APIResponse<unknown>> => {
      if (url.endsWith('/setting/emby-config'))
        return { status: 200, message: '', data: { exists: true, config } }
      if (url.endsWith('/emby/libraries')) return { status: 200, message: '', data: libraries }
      if (url.endsWith('/setting/cron')) return { status: 200, message: '', data: [] }
      return {
        status: 200,
        message: '',
        data: { is_running: false, sync_enabled: 1, total_items: 0, last_error: '' },
      }
    })
    const adapter = vi.fn(async (req) => {
      const responseBody = await getReply(req.url)
      return {
        config: req,
        status: responseBody.status,
        statusText: 'OK',
        headers: {},
        data: responseBody,
      }
    })
    const wrapper = mount(MediaServerSettings, {
      props: { serverType: 'emby', active: true },
      attachTo: document.body,
      global: {
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: { PageHeader: true, RouterLink: true },
      },
    })
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    const movieCheckbox = wrapper
      .findAll('.library-checkbox')
      .find((item) => item.text().trim() === '电影')!
      .get('input[type="checkbox"]')
    await movieCheckbox.setValue(false)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await movieCheckbox.setValue(true)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('首次加载失败与同步启动在途期间锁定同步配置子控件，重试加载按钮仍可用', async () => {
    const failed = await mountSettings(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    const retryBtn = failed.wrapper.findAll('button').find((btn) => btn.text() === '重试加载')!
    expect(retryBtn.attributes('disabled')).toBeUndefined()
    for (const label of [
      '入库后提取媒体信息',
      '启用同步',
      '同步时间',
      '每日首次全量同步',
      '同步后刷新媒体库',
      '删除时联动删除网盘文件',
    ]) {
      expect(
        input(failed.wrapper, label).attributes('disabled'),
        `${label} 加载失败应禁用`,
      ).toBeDefined()
    }

    const { wrapper, reply, act } = await mountSettings()
    const pendingSync = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pendingSync.promise)
    await act('启动全量同步')
    for (const label of [
      '入库后提取媒体信息',
      '启用同步',
      '同步时间',
      '每日首次全量同步',
      '同步后刷新媒体库',
      '删除时联动删除网盘文件',
    ]) {
      expect(
        input(wrapper, label).attributes('disabled'),
        `${label} 启动同步期间应禁用`,
      ).toBeDefined()
    }

    pendingSync.resolve({ status: 200, message: '', data: null, warnings: [] })
    await flushPromises()
    for (const label of [
      '入库后提取媒体信息',
      '启用同步',
      '同步时间',
      '每日首次全量同步',
      '同步后刷新媒体库',
      '删除时联动删除网盘文件',
    ]) {
      expect(
        input(wrapper, label).attributes('disabled'),
        `${label} 启动完成后应恢复`,
      ).toBeUndefined()
    }
  })

  it('关闭同步时即使已选指定媒体库，加载、保存与放弃更改均不请求媒体库；开启后按需加载、关闭时作废在途选库', async () => {
    const offlineConfig = {
      ...settings,
      sync_enabled: 0,
      sync_all_libraries: 0,
    }
    const { wrapper, getReply, act } = await mountSettings(
      undefined,
      '',
      offlineConfig,
      new AxiosError('server offline', 'ERR_NETWORK'),
    )
    const libraryCalls = () =>
      getReply.mock.calls.filter(([url]) => url.endsWith('/emby/libraries'))

    // 初始加载不请求媒体库、不弹出错误
    expect(libraryCalls()).toHaveLength(0)
    expect(notifications.error).not.toHaveBeenCalled()

    // 停用同步状态下保存也不请求媒体库
    await act('保存设置')
    expect(libraryCalls()).toHaveLength(0)
    expect(notifications.error).not.toHaveBeenCalled()
    expect(notifications.success).toHaveBeenCalledTimes(1)

    // 修改其他字段后放弃更改也不请求媒体库
    await input(wrapper, 'Emby API Key').setValue('draft-key')
    await act('放弃更改')
    expect(libraryCalls()).toHaveLength(0)

    // 切换开启同步时，因 sync_all_libraries === 0 应按需触发选库；立即关闭则作废在途选库请求
    const pendingLibraries = createDeferred<APIResponse<unknown>>()
    getReply.mockImplementation(async (url: string) => {
      if (url.endsWith('/emby/libraries')) return pendingLibraries.promise
      if (url.endsWith('/setting/emby-config'))
        return { status: 200, message: '', data: { exists: true, config: offlineConfig } }
      return { status: 200, message: '', data: { is_running: false } }
    })

    const syncSwitch = wrapper
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text() === '启用同步')!
      .get('.el-switch')
    await syncSwitch.trigger('click')
    await flushPromises()
    expect(libraryCalls()).toHaveLength(1)

    // 切回关闭同步：使在途选库失效
    await syncSwitch.trigger('click')
    await flushPromises()
    pendingLibraries.resolve({
      status: 500,
      message: '已失效的选库失败',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    expect(notifications.error).not.toHaveBeenCalled()
  })

  it('关闭同步时立即清除 Cron 预览错误，且在途 Cron 失败不再回写到禁用行', async () => {
    const { wrapper, getReply } = await mountSettings()
    const syncSwitch = wrapper
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text() === '启用同步')!
      .get('.el-switch')
    const cron = input(wrapper, '同步时间')

    // 先触发一次同步失败并显示错误，随后关闭同步应立即清空错误
    getReply.mockRejectedValueOnce(rejectedRequest('REQUEST_ORIGIN_INVALID'))
    await cron.setValue('bad-cron')
    await cron.trigger('blur')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.get('.el-form-item__error').text()).toContain('访问地址校验失败')

    await syncSwitch.trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.find('.el-form-item__error').exists()).toBe(false)

    // 重新开启同步发起在途 Cron 校验，响应前再次关闭同步，迟到失败不得回写
    await syncSwitch.trigger('click')
    await flushPromises()
    const pendingCron = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(pendingCron.promise)
    await cron.trigger('blur')
    await flushPromises()

    await syncSwitch.trigger('click')
    await flushPromises()
    pendingCron.resolve({
      status: 500,
      message: '过期 Cron 错误',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.find('.el-form-item__error').exists()).toBe(false)
  })

  it('保存返回高级设置 field_errors 时自动展开并回填内联错误', async () => {
    const { wrapper, reply, act } = await mountSettings()
    reply.mockResolvedValueOnce({
      status: 400,
      message: '请求参数校验失败',
      data: null,
      error_code: 'VALIDATION_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
      field_errors: [
        { field: 'proxy_options', message: '缓存时长超出上限' },
        { field: 'custom_assets', message: '自定义资源超限' },
      ],
    } as APIResponse<unknown>)

    expect(wrapper.find('.emby-advanced-collapse .el-collapse-item.is-active').exists()).toBe(false)
    await act('保存设置')
    expect(wrapper.find('.emby-advanced-collapse .el-collapse-item.is-active').exists()).toBe(true)
    expect(wrapper.text()).toContain('缓存时长超出上限')
    expect(wrapper.text()).toContain('自定义资源超限')
  })

  it('同步进行中时 MediaSyncStatus 复用全局 qms-spin 指示图标', async () => {
    const adapter = vi.fn(async (config) => {
      const data: APIResponse<unknown> = config.url.endsWith('/setting/emby-config')
        ? { status: 200, message: '', data: { exists: true, config: settings } }
        : {
            status: 200,
            message: '',
            data: { is_running: true, sync_mode: 'full', sync_enabled: 1, total_items: 12 },
          }
      return { config, status: 200, statusText: 'OK', headers: {}, data }
    })
    const wrapper = mount(MediaServerSettings, {
      props: { serverType: 'emby', active: true },
      attachTo: document.body,
      global: {
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: { PageHeader: true, RouterLink: true },
      },
    })
    await flushPromises()
    expect(wrapper.find('.sync-progress .qms-spin').exists()).toBe(true)
  })
})
