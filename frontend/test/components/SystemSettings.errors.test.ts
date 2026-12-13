import axios, { AxiosError, AxiosHeaders, CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ElMessage, ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Component } from 'vue'
import AppStrmSettings from '@/views/sync/AppStrmSettings.vue'
import AppConcurrencySettings from '@/views/settings/AppConcurrencySettings.vue'
import AppLogSettings from '@/views/settings/tabs/AppLogSettings.vue'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import {
  LONG_SUCCESS_DURATION_MS,
  SHORT_SUCCESS_DURATION_MS,
  closeSettingsNotification,
} from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'

const strmDefaultsSettings = {
  video_ext_arr: ['.mkv'],
  min_video_size_bytes: 0,
  meta_ext_arr: ['.nfo'],
  cron: '0 2 * * *',
  strm_base_url: 'http://qms.local',
  upload_meta: 0,
  download_meta: 1,
  delete_dir: 0,
  local_proxy: 0,
  exclude_name_arr: [],
  exclude_name_regex_arr: [String.raw`\p{UnknownClass}`],
  add_path: 3,
  check_meta_mtime: 0,
}
const playbackSettings = {
  local_proxy: 0,
  multi_playback_enabled: 1,
  strm_preload_enabled: 0,
  url_validity_check_enabled: 1,
  url_validity_check_timeout_seconds: 8,
}
const threadSettings = {
  download_threads: 2,
  upload_threads: 3,
  file_detail_threads: 4,
  openlist_qps: 3,
  openlist_retry: 2,
  openlist_retry_delay_seconds: 45,
  baidupan_api_qps: 3,
  file_list_page_size: 1000,
  upload_rapid_wait_enabled: 0,
  upload_rapid_wait_timeout_seconds: 0,
  upload_rapid_wait_interval_seconds: 60,
  upload_rapid_wait_min_size: 0,
  upload_rapid_wait_force_size: 0,
  upload_rapid_wait_skip_upload: 0,
}
const logSettings = {
  level: 'debug',
  levels: ['debug', 'info', 'warn', 'error'],
  max_size_bytes: 20 * 1024 * 1024,
  max_backups: 5,
  max_age_days: 10,
}
const pages = [
  {
    name: 'STRM 默认规则',
    component: AppStrmSettings,
    endpoint: '/setting/strm-defaults',
    settings: strmDefaultsSettings,
    field: 'STRM 直连地址',
    initialValue: strmDefaultsSettings.strm_base_url,
    changed: 'http://changed.local',
    action: '保存默认规则',
    status: '.strm-status',
    successDurationWithMessage: LONG_SUCCESS_DURATION_MS,
    successDurationWithoutMessage: LONG_SUCCESS_DURATION_MS,
  },
  {
    name: 'STRM 播放设置',
    component: AppStrmSettings,
    endpoint: '/setting/playback',
    settings: playbackSettings,
    field: '链接检查超时',
    initialValue: String(playbackSettings.url_validity_check_timeout_seconds),
    changed: '5',
    action: '保存播放设置',
    status: '.playback-status',
    successDurationWithMessage: LONG_SUCCESS_DURATION_MS,
    successDurationWithoutMessage: SHORT_SUCCESS_DURATION_MS,
  },
  {
    name: '并发与限流',
    component: AppConcurrencySettings,
    endpoint: '/setting/transfer-providers',
    settings: threadSettings,
    field: '同时上传任务数量',
    initialValue: String(threadSettings.upload_threads),
    changed: '4',
    action: '保存设置',
    status: '.save-status',
    successDurationWithMessage: SHORT_SUCCESS_DURATION_MS,
    successDurationWithoutMessage: SHORT_SUCCESS_DURATION_MS,
  },
  {
    name: '日志',
    component: AppLogSettings,
    endpoint: '/setting/log',
    settings: logSettings,
    field: '单文件最大大小',
    initialValue: String(logSettings.max_size_bytes / (1024 * 1024)),
    changed: '30',
    action: '保存设置',
    status: '.save-status',
    successDurationWithMessage: SHORT_SUCCESS_DURATION_MS,
    successDurationWithoutMessage: SHORT_SUCCESS_DURATION_MS,
  },
]

const mountSettings = async (
  component: Component,
  endpoint: string,
  settings: object,
  loadError?: unknown,
  loadBody?: APIResponse<unknown>,
) => {
  const reply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: settings,
  })
  const cronReply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: ['2026-09-21 02:00:00'],
  })
  const configReply = vi
    .fn<() => Promise<APIResponse<unknown>>>()
    .mockResolvedValue(loadBody ?? { status: 200, message: '', data: settings })
  if (loadError) configReply.mockRejectedValueOnce(loadError)
  const adapter = vi.fn(async (config) => {
    const url = config.url ?? ''
    let responseBody: APIResponse<unknown>
    if (config.method === 'post' && url.endsWith(endpoint)) {
      responseBody = await reply()
    } else if (url.endsWith('/cron')) {
      responseBody = await cronReply()
    } else if (url.endsWith(endpoint)) {
      responseBody = await configReply()
    } else if (url.endsWith('/setting/strm-defaults')) {
      responseBody = { status: 200, message: '', data: strmDefaultsSettings }
    } else if (url.endsWith('/setting/playback')) {
      responseBody = { status: 200, message: '', data: playbackSettings }
    } else {
      throw new Error(`Unexpected request: ${String(config.method)} ${url}`)
    }
    return {
      config,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })
  const wrapper = mount(component, {
    global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
  })
  await flushPromises()
  const act = async (label: string) => {
    const button = wrapper.findAll('button').find((item) => item.text() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  return { wrapper, reply, cronReply, configReply, adapter, act }
}

const fieldInput = (wrapper: VueWrapper, label: string) => {
  const field = wrapper
    .findAll('.el-form-item')
    .find((item) => item.find('.el-form-item__label').text() === label)
  expect(field, `${label} 字段应存在`).toBeDefined()
  return field!.get('input')
}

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
    config: { method: 'post', url: '/api/setting/test?token=token-secret#fragment' },
  })

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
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
  vi.clearAllTimers()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe.each(pages)(
  '$name 设置失败反馈',
  ({
    component,
    endpoint,
    settings,
    field,
    initialValue,
    changed,
    action,
    status,
    successDurationWithMessage,
    successDurationWithoutMessage,
  }) => {
    it('保存消息透传，提交后的应用警告进入右上角通知', async () => {
      const { wrapper, reply, act } = await mountSettings(component, endpoint, settings)
      const message = '服务器确认已保存测试配置'
      reply.mockResolvedValueOnce({ status: 200, data: settings, message })
      await act(action)
      expect(ElNotification.success).toHaveBeenCalledWith(
        expect.objectContaining({
          message: expect.stringContaining(message),
          duration: successDurationWithMessage,
          position: 'top-right',
          showClose: true,
        }),
      )
      expect(wrapper.find(status).exists()).toBe(false)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()

      const successHandle = vi.mocked(ElNotification.success).mock.results[0]?.value as {
        close: ReturnType<typeof vi.fn>
      }
      const warning = '测试配置已保存，运行应用需要重试'
      reply.mockResolvedValueOnce({ status: 200, data: settings, message, warnings: [warning] })
      await act(action)
      expect(successHandle.close).toHaveBeenCalledTimes(1)
      expect(ElNotification.warning).toHaveBeenCalledWith(
        expect.objectContaining({
          message: expect.stringContaining(warning),
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      const warningNotice = vi.mocked(ElNotification.warning).mock.calls[0]?.[0] as
        { message?: string } | undefined
      expect(warningNotice?.message).toContain(message)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
    })

    it('请求失败保留输入且不显示成功，日志只含安全诊断', async () => {
      const { wrapper, reply, act } = await mountSettings(component, endpoint, settings)
      const input = fieldInput(wrapper, field)
      await input.setValue(changed)
      reply.mockResolvedValueOnce({
        status: 500,
        message: '配置暂时不可写，请稍后重试',
        data: settings,
        error_code: 'TEST_REQUEST_FAILED',
        instance: '/request-errors/ComponentTestFailure0001',
      })

      await act(action)

      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          title: expect.stringContaining('失败'),
          message: expect.stringContaining('配置暂时不可写，请稍后重试'),
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      const errorNotice = vi.mocked(ElNotification.error).mock.calls[0]?.[0] as
        { title?: string; message?: string } | undefined
      expect(`${errorNotice?.title ?? ''} ${errorNotice?.message ?? ''}`).not.toMatch(
        /保存成功|已保存/,
      )
      expect(wrapper.find(status).exists()).toBe(false)
      expect((input.element as HTMLInputElement).value).toBe(changed)
      expect(input.attributes('disabled')).toBeUndefined()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(console.error).toHaveBeenCalledWith(
        expect.any(String),
        expect.objectContaining({ method: 'POST', status: 500 }),
      )
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
    })

    it.each([
      ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
      ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
    ])('保存被 %s 拒绝时展示可关闭右上角错误通知', async (code, message) => {
      const { wrapper, reply, act } = await mountSettings(component, endpoint, settings)
      reply.mockRejectedValueOnce(rejectedRequest(code))
      await act(action)
      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          message: expect.stringContaining(message),
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      expect(wrapper.find(status).exists()).toBe(false)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('token-secret')
    })

    it('读取业务失败不会写入失败响应附带的配置', async () => {
      const { wrapper, configReply, adapter } = await mountSettings(
        component,
        endpoint,
        settings,
        undefined,
        {
          status: 500,
          message: '配置暂时不可读，请稍后重试',
          data: settings,
          error_code: 'TEST_REQUEST_FAILED',
          instance: '/request-errors/ComponentTestFailure0001',
        },
      )
      expect(wrapper.get(status).text()).toContain('失败')
      expect(wrapper.find(`${status} .el-alert--error`).exists()).toBe(true)
      expect((fieldInput(wrapper, field).element as HTMLInputElement).value).not.toBe(initialValue)
      expect(wrapper.get(status).text()).toContain('配置暂时不可读，请稍后重试')
      expect(ElNotification.error).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(configReply).toHaveBeenCalledTimes(1)
      if (component !== AppStrmSettings) {
        expect(adapter).toHaveBeenCalledTimes(1)
      }
    })

    it('首次读取失败后编辑及关闭提示仍不能保存，重载成功才允许写入', async () => {
      const { wrapper, reply, act } = await mountSettings(
        component,
        endpoint,
        settings,
        new AxiosError('unavailable', 'ERR_NETWORK'),
      )
      const save = () => wrapper.findAll('button').find((button) => button.text() === action)!
      await fieldInput(wrapper, field).setValue(changed)
      await wrapper.get(`${status} .el-alert__close-btn`).trigger('click')
      expect(wrapper.find(status).exists()).toBe(false)
      expect(save().attributes('disabled')).toBeDefined()
      wrapper
        .findAllComponents({ name: 'ElButton' })
        .find((button) => button.text() === action)!
        .vm.$emit('click', new MouseEvent('click'))
      await flushPromises()
      expect(reply).not.toHaveBeenCalled()
      await act('重新加载')
      expect(save().attributes('disabled')).toBeUndefined()
      await act(action)
      expect(reply).toHaveBeenCalledTimes(1)
      expect(ElNotification.success).toHaveBeenCalledTimes(1)
    })

    it('取消和已处理认证失效在保存及读取时保持静默', async () => {
      const { wrapper, reply, act } = await mountSettings(component, endpoint, settings)
      const handled = rejectedRequest('SESSION_INVALID', 401)
      markAuthInvalidationHandled(handled)
      for (const failure of [new CanceledError(), handled]) {
        reply.mockRejectedValueOnce(failure)
        await act(action)
        expect(wrapper.find(status).exists()).toBe(false)
        expect(ElNotification.error).not.toHaveBeenCalled()
        const loaded = await mountSettings(component, endpoint, settings, failure)
        expect(loaded.wrapper.find(status).exists()).toBe(false)
        expect(ElNotification.error).not.toHaveBeenCalled()
      }
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    }, 15000)

    it('写入超时提示结果未确认，不自动重发', async () => {
      const { reply, act } = await mountSettings(component, endpoint, settings)
      reply.mockRejectedValueOnce(
        new AxiosError('timeout secret', 'ETIMEDOUT', {
          method: 'post',
          headers: new AxiosHeaders(),
        }),
      )
      await act(action)
      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          message: expect.stringContaining('操作结果尚未确认'),
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(reply).toHaveBeenCalledTimes(1)
    })

    it('主保存按钮使用主题蓝、挂载 .qms-action-bar 并接入 SettingsDirtyBar', async () => {
      const { wrapper, act } = await mountSettings(component, endpoint, settings)
      const saveBtn = wrapper.findAll('button').find((button) => button.text() === action)!
      expect(saveBtn.classes()).toContain('el-button--primary')
      expect(saveBtn.classes()).not.toContain('el-button--success')
      expect(wrapper.find('.qms-action-bar').exists()).toBe(true)
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

      const input = fieldInput(wrapper, field)
      const originalValue = (input.element as HTMLInputElement).value
      await input.setValue(changed)
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

      await act('放弃更改')
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
      expect((input.element as HTMLInputElement).value).toBe(originalValue)

      await input.setValue(changed)
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
      await act(action)
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    })

    it('新失败通知替换先前成功通知且持续保留不自动关闭', async () => {
      const { reply, act } = await mountSettings(component, endpoint, settings)
      await act(action)
      expect(ElNotification.success).toHaveBeenCalledWith(
        expect.objectContaining({
          duration: successDurationWithoutMessage,
          position: 'top-right',
          showClose: true,
        }),
      )
      const successHandle = vi.mocked(ElNotification.success).mock.results[0]?.value as {
        close: ReturnType<typeof vi.fn>
      }
      reply.mockRejectedValueOnce(rejectedRequest('REQUEST_ORIGIN_INVALID'))
      await act(action)
      expect(successHandle.close).toHaveBeenCalledTimes(1)
      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          message: expect.stringContaining('访问地址校验失败'),
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      const errorHandle = vi.mocked(ElNotification.error).mock.results[0]?.value as {
        close: ReturnType<typeof vi.fn>
      }
      await vi.advanceTimersByTimeAsync(6000)
      expect(errorHandle.close).not.toHaveBeenCalled()
    })
  },
)

describe('STRM 校验与 Cron', () => {
  it('后端正则校验显示安全规则位置，保留原文，不公开内部细节', async () => {
    const { wrapper, reply, act } = await mountSettings(
      AppStrmSettings,
      '/setting/strm-defaults',
      strmDefaultsSettings,
    )
    reply.mockRejectedValueOnce(
      new HttpResponseError({
        status: 400,
        data: {
          status: 400,
          message: '正则表达式无效',
          field_errors: [{ field: 'exclude_name_regex_arr[0]', message: '正则表达式无效' }],
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
      }),
    )
    await act('保存默认规则')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存 STRM 默认规则失败',
        message: expect.stringContaining('正则排除名称第 1 条：正则表达式无效'),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.strm-status').exists()).toBe(false)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(wrapper.get('.strm-regex-input .el-tag code').element.textContent).toBe(
      strmDefaultsSettings.exclude_name_regex_arr[0],
    )
    expect(wrapper.text()).not.toContain('secret')
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
  })

  it('Cron 业务失败清除旧执行时间，在字段显示原因并保留保存反馈', async () => {
    const { wrapper, cronReply, act } = await mountSettings(
      AppStrmSettings,
      '/setting/strm-defaults',
      strmDefaultsSettings,
    )
    expect(wrapper.text()).toContain('2026-09-21 02:00:00')
    await act('保存默认规则')
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: 'STRM 默认规则已保存',
        duration: LONG_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    const successHandle = vi.mocked(ElNotification.success).mock.results[0]?.value as {
      close: ReturnType<typeof vi.fn>
    }
    cronReply.mockResolvedValue({
      status: 500,
      message: 'cron：仅支持 5 位 cron 表达式或 robfig 描述符',
      data: ['2030-01-01'],
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await fieldInput(wrapper, '定时同步表达式').setValue('bad cron')
    await vi.advanceTimersByTimeAsync(300)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.text()).not.toContain('2026-09-21 02:00:00')
    expect(wrapper.text()).not.toContain('2030-01-01')
    expect(wrapper.get('.el-form-item__error').text()).toContain(
      '仅支持 5 位 Cron 表达式或 robfig 描述符',
    )
    expect(successHandle.close).not.toHaveBeenCalled()
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('快速输入只查询最后一次，编辑和清空立即丢弃旧 Cron 响应', async () => {
    const { wrapper, cronReply } = await mountSettings(
      AppStrmSettings,
      '/setting/strm-defaults',
      strmDefaultsSettings,
    )
    expect(wrapper.find('.qms-cron-preview__times').exists()).toBe(true)
    const cron = fieldInput(wrapper, '定时同步表达式')
    const staleSuccess = createDeferred<APIResponse<unknown>>()
    cronReply.mockReturnValueOnce(staleSuccess.promise)
    await cron.setValue('0 3 * * *')
    await vi.advanceTimersByTimeAsync(300)
    const staleFailure = createDeferred<APIResponse<unknown>>()
    cronReply.mockReturnValueOnce(staleFailure.promise)
    await cron.setValue('0 4 * * *')
    staleSuccess.resolve({ status: 200, message: '', data: ['过期时间'] })
    await flushPromises()
    expect(wrapper.text()).not.toContain('过期时间')
    await vi.advanceTimersByTimeAsync(100)
    await cron.setValue('0 5 * * *')
    await vi.advanceTimersByTimeAsync(299)
    expect(cronReply).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1)
    expect(cronReply).toHaveBeenCalledTimes(3)
    await cron.setValue('')
    staleFailure.resolve({
      status: 500,
      message: '过期查询失败',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    await vi.advanceTimersByTimeAsync(300)
    expect(cronReply).toHaveBeenCalledTimes(3)
    expect(wrapper.find('.qms-cron-preview__times').exists()).toBe(false)
    expect(wrapper.find('.strm-status').exists()).toBe(false)
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })
})

describe('日志生效配置', () => {
  it('成功保存后按返回值回读配置并维持原有数字规范化', async () => {
    const { wrapper, reply, act } = await mountSettings(AppLogSettings, '/setting/log', logSettings)
    const input = fieldInput(wrapper, '单文件最大大小')
    await input.setValue('30')
    reply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: {
        level: 'warn',
        max_size_bytes: 25 * 1024 * 1024,
        max_backups: 8,
        max_age_days: 20,
      },
    })
    await act('保存设置')
    expect((input.element as HTMLInputElement).value).toBe('25')
    expect((fieldInput(wrapper, '保留备份数').element as HTMLInputElement).value).toBe('8')
    expect((fieldInput(wrapper, '保留天数').element as HTMLInputElement).value).toBe('20')
    expect(wrapper.get('.el-radio-button.is-active input').attributes('value')).toBe('warn')
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存成功',
        duration: SHORT_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('日志单文件大小使用 snake_case max_size_bytes 并对非整 MiB 值实现无损往返', async () => {
    const exactBytes = 1048577 // 1 MiB + 1 B
    const { wrapper, adapter, reply, act } = await mountSettings(AppLogSettings, '/setting/log', {
      ...logSettings,
      max_size_bytes: exactBytes,
    })

    // 仅修改保留备份数保存，max_size_bytes 原样回传 1048577
    await fieldInput(wrapper, '保留备份数').setValue('9')
    reply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: {
        level: 'debug',
        max_size_bytes: exactBytes,
        max_backups: 9,
        max_age_days: 10,
      },
    })
    await act('保存设置')

    const firstPost = adapter.mock.calls.find(([config]) => config.method === 'post')![0]
    expect(JSON.parse(firstPost.data)).toEqual({
      level: 'debug',
      max_size_bytes: exactBytes,
      max_backups: 9,
      max_age_days: 10,
    })

    // 主动输入 1.5 MiB -> 提交 1572864 Bytes
    const sizeControl = wrapper
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text() === '单文件最大大小')!
      .getComponent({ name: 'ElInputNumber' })
    sizeControl.vm.$emit('update:modelValue', 1.5)
    await flushPromises()
    reply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: {
        level: 'debug',
        max_size_bytes: 1572864,
        max_backups: 9,
        max_age_days: 10,
      },
    })
    await act('保存设置')
    const secondPost = adapter.mock.calls.filter(([config]) => config.method === 'post').at(-1)![0]
    expect(JSON.parse(secondPost.data).max_size_bytes).toBe(1572864)
  })

  it('日志单文件大小无损基线与脏状态联动：1,048,577 B 改 5 再改回 1 仍可放弃，显式重输 1 触发脏状态', async () => {
    const exactBytes = 1048577 // 1 MiB + 1 B，displayMiB = 1
    const { wrapper, adapter, reply, act } = await mountSettings(AppLogSettings, '/setting/log', {
      ...logSettings,
      max_size_bytes: exactBytes,
    })

    const sizeItem = wrapper
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text() === '单文件最大大小')!
    const sizeControl = sizeItem.getComponent({ name: 'ElInputNumber' })
    expect(sizeControl.props('modelValue')).toBe(1)
    expect(sizeControl.props('precision')).toBeUndefined()
    const backupsControl = wrapper
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text() === '保留备份数')!
      .getComponent({ name: 'ElInputNumber' })
    const ageDaysControl = wrapper
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text() === '保留天数')!
      .getComponent({ name: 'ElInputNumber' })
    expect(backupsControl.props('precision')).toBe(0)
    expect(ageDaysControl.props('precision')).toBe(0)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    // 改为 5 再改回 1：待提交字节变为 1,048,576 B，必须仍为脏状态且可放弃
    sizeControl.vm.$emit('update:modelValue', 5)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    sizeControl.vm.$emit('update:modelValue', 1)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await act('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    // 放弃后修改保留备份数并保存，max_size_bytes 原样回传 1,048,577
    await fieldInput(wrapper, '保留备份数').setValue('8')
    reply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: {
        level: 'debug',
        max_size_bytes: exactBytes,
        max_backups: 8,
        max_age_days: 10,
      },
    })
    await act('保存设置')
    const firstPost = adapter.mock.calls.filter(([config]) => config.method === 'post').at(-1)![0]
    expect(JSON.parse(firstPost.data).max_size_bytes).toBe(exactBytes)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    // 在 displayMiB=1（实际 1,048,577 B）上显式重输 1，触发脏状态并提交 1,048,576 B
    sizeControl.vm.$emit('update:modelValue', 1)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    reply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: {
        level: 'debug',
        max_size_bytes: 1048576,
        max_backups: 8,
        max_age_days: 10,
      },
    })
    await act('保存设置')
    const secondPost = adapter.mock.calls.filter(([config]) => config.method === 'post').at(-1)![0]
    expect(JSON.parse(secondPost.data).max_size_bytes).toBe(1048576)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })
})

describe('并发与限流数值校验', () => {
  it('整型步进器声明 precision=0、字节 MiB 输入支持小数，清空任意数值字段时阻止提交 null 并保留脏状态', async () => {
    const fullThreadSettings = {
      ...threadSettings,
      upload_rapid_wait_enabled: 1,
      upload_rapid_wait_timeout_seconds: 120,
      upload_rapid_wait_interval_seconds: 30,
      upload_rapid_wait_min_size: 100 * 1024 * 1024,
      upload_rapid_wait_force_size: 500 * 1024 * 1024,
      upload_rapid_wait_skip_upload: 0,
    }
    const { wrapper, reply, act } = await mountSettings(
      AppConcurrencySettings,
      '/setting/transfer-providers',
      fullThreadSettings,
    )

    const numberInputs = wrapper.findAllComponents({ name: 'ElInputNumber' })
    expect(numberInputs).toHaveLength(12)
    expect(numberInputs.filter((control) => control.props('precision') === 0)).toHaveLength(10)

    const cases = [
      {
        label: '百度网盘接口每秒请求数量',
        expectedError: '百度网盘接口每秒请求数量必须是 1 到 10 的整数',
      },
      { label: '最小等待文件大小', expectedError: '最小等待文件大小必须是大于等于 0 的有效数字' },
      { label: '等待间隔', expectedError: '等待间隔必须是 1 到 3600 的整数' },
      { label: '等待超时', expectedError: '等待超时必须是 0 到 86400 的整数' },
      { label: '同时下载任务数量', expectedError: '同时下载任务数量必须是 1 到 10 的整数' },
      {
        label: '文件列表每页查询数量',
        expectedError: '文件列表每页查询数量必须是 100 到 1150 的整数',
      },
    ] as const

    for (const { label, expectedError } of cases) {
      const formItem = wrapper
        .findAll('.el-form-item')
        .find((item) => item.find('.el-form-item__label').text() === label)!
      const numberControl = formItem.getComponent({ name: 'ElInputNumber' })
      numberControl.vm.$emit('update:modelValue', null)
      await flushPromises()
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

      await act('保存设置')
      expect(reply).not.toHaveBeenCalled()
      expect(ElNotification.success).not.toHaveBeenCalled()
      expect(ElNotification.error).toHaveBeenLastCalledWith(
        expect.objectContaining({
          title: '保存失败',
          message: expectedError,
          duration: 0,
        }),
      )
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

      await act('放弃更改')
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    }
  })
})
