// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage, ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AppThreadSettings from '@/views/settings/AppThreadSettings.vue'
import { SERVER_URL } from '@/const'
import { httpKey } from '@/http/client'
import { SHORT_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'

const existingSettings = {
  download_threads: 2,
  upload_threads: 1,
  file_detail_threads: 4,
  openlist_qps: 3,
  openlist_retry: 2,
  openlist_retry_delay: 45,
  baidupan_api_qps: 3,
  file_list_page_size: 1000,
  upload_rapid_wait_enabled: 1,
  upload_rapid_wait_timeout_seconds: 120,
  upload_rapid_wait_interval_seconds: 30,
  upload_rapid_wait_min_size: 100 * 1024 * 1024,
  upload_rapid_wait_force_size: 500 * 1024 * 1024,
  upload_rapid_wait_skip_upload: 1,
}

const existingAdvanced = {
  cache_size_bytes: 20 * 1024 * 1024,
  cache_size_mb: 20,
  min_cache_size_bytes: 8 * 1024 * 1024,
  max_cache_size_bytes: 512 * 1024 * 1024,
  default_cache_size_bytes: 20 * 1024 * 1024,
  auth_server: 'https://auth.example.com',
  new_auth_server: 'https://auth-v2.example.com',
  baidupan_app_id: 'initial-app-id',
  log_level: 'info',
}

const mountSettings = async (
  uploadSettings: Record<string, unknown> = {},
  advancedOverrides: Record<string, unknown> = {},
) => {
  const mergedTransfer = { ...existingSettings, ...uploadSettings }
  const mergedAdvanced = { ...existingAdvanced, ...advancedOverrides }

  const http = {
    get: vi.fn().mockImplementation(async (url: string) => {
      if (url.endsWith('/setting/advanced')) {
        return { data: { status: 200, data: mergedAdvanced }, status: 200 }
      }
      return {
        data: { status: 200, data: mergedTransfer },
        status: 200,
      }
    }),
    post: vi.fn().mockImplementation(async (url: string, payload: Record<string, unknown>) => {
      if (url.endsWith('/setting/advanced')) {
        return {
          data: { status: 200, data: { ...mergedAdvanced, ...payload }, message: '高级设置已更新' },
          status: 200,
        }
      }
      return {
        data: { status: 200, data: { ...mergedTransfer, ...payload }, message: '' },
        status: 200,
      }
    }),
  }

  const wrapper = mount(AppThreadSettings, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: http },
      stubs: {
        PageHeader: true,
      },
    },
  })
  await flushPromises()

  const findFormItem = (label: string) => {
    const item = wrapper
      .findAll('.el-form-item')
      .find((entry) => entry.find('.el-form-item__label').text().trim() === label)
    expect(item, `${label} 字段应存在`).toBeDefined()
    return item!
  }

  const input = findFormItem('同时上传任务数量').get('input')
  const clickButton = async (label: string) => {
    const button = wrapper.findAll('button').find((entry) => entry.text().trim() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  const save = () => clickButton('保存设置')
  return { wrapper, http, input, findFormItem, clickButton, save }
}

enableAutoUnmount(afterEach)

beforeEach(() => {
  vi.useFakeTimers()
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
  vi.useRealTimers()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('AppThreadSettings 网盘与传输策略', () => {
  it('使用 /setting/transfer-providers 并移除 115 URL 有效性检查，独立展示百度网盘 QPS', async () => {
    const { wrapper, http, findFormItem, save } = await mountSettings({
      upload_threads: 3,
      baidupan_api_qps: 5,
    })

    expect(http.get).toHaveBeenCalledExactlyOnceWith(`${SERVER_URL}/setting/transfer-providers`)
    expect(wrapper.text()).toContain('通用并发')
    expect(wrapper.text()).toContain('115 网盘')
    expect(wrapper.text()).toContain('OpenList')
    expect(wrapper.text()).toContain('百度网盘')
    expect(wrapper.text()).not.toContain('115 直链缓存有效性检查')
    expect(wrapper.text()).not.toContain('有效性检查总超时')

    const baiduControl = findFormItem('百度网盘接口每秒请求数量').getComponent({
      name: 'ElInputNumber',
    })
    expect(baiduControl.props('modelValue')).toBe(5)
    expect(baiduControl.props('min')).toBe(1)
    expect(baiduControl.props('max')).toBe(10)

    baiduControl.vm.$emit('update:modelValue', 7)
    await flushPromises()
    await save()

    expect(http.post).toHaveBeenCalledWith(
      `${SERVER_URL}/setting/transfer-providers`,
      expect.objectContaining({
        upload_threads: 3,
        baidupan_api_qps: 7,
      }),
      expect.any(Object),
    )
    const sentPayload = http.post.mock.calls[0]?.[1] as Record<string, unknown>
    expect(sentPayload).not.toHaveProperty('url_validity_check_enabled')
    expect(sentPayload).not.toHaveProperty('url_validity_check_timeout_seconds')
  })

  it('已保存的应用警告保持输入且不自动消失，再次保存可重试', async () => {
    const { wrapper, http, input, save } = await mountSettings({ upload_threads: 3 })
    await input.setValue('4')
    const warning = '网盘与传输策略已保存，但应用失败，请重新保存'
    http.post.mockResolvedValueOnce({
      data: {
        status: 200,
        data: { ...existingSettings, upload_threads: 4 },
        warnings: [warning],
      },
      status: 200,
    })
    await save()
    expect(ElNotification.warning).toHaveBeenCalledWith(
      expect.objectContaining({
        title: expect.stringContaining('尚未完全生效'),
        message: expect.stringContaining(warning),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(input.element).toHaveProperty('value', '4')
    const warningHandle = vi.mocked(ElNotification.warning).mock.results[0]?.value as {
      close: ReturnType<typeof vi.fn>
    }
    await vi.advanceTimersByTimeAsync(6000)
    expect(warningHandle.close).not.toHaveBeenCalled()
    await save()
    expect(warningHandle.close).toHaveBeenCalledTimes(1)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存成功',
        duration: SHORT_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it.each([1, 10])('保存边界值 %s，同时保留其他配置', async (value) => {
    const { http, findFormItem, save } = await mountSettings({ upload_threads: 3 })
    findFormItem('同时上传任务数量')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', value)
    await flushPromises()
    await save()

    expect(http.post).toHaveBeenCalledWith(
      `${SERVER_URL}/setting/transfer-providers`,
      {
        ...existingSettings,
        upload_threads: value,
      },
      expect.any(Object),
    )
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存成功',
        duration: SHORT_SUCCESS_DURATION_MS,
      }),
    )
  })

  it.each([null, undefined, 1.5])('保存前拒绝非法上传并发 %s', async (value) => {
    const { http, findFormItem, save } = await mountSettings()
    findFormItem('同时上传任务数量')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', value)
    await flushPromises()
    await save()

    expect(http.post).not.toHaveBeenCalled()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存失败',
        message: '同时上传任务数必须是 1 到 10 的整数',
        duration: 0,
      }),
    )
  })

  it.each([null, undefined, 2.5])('保存前拒绝非法百度网盘 QPS %s', async (value) => {
    const { http, findFormItem, save } = await mountSettings()
    findFormItem('百度网盘接口每秒请求数量')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', value)
    await flushPromises()
    await save()

    expect(http.post).not.toHaveBeenCalled()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存失败',
        message: '百度网盘接口每秒请求数量必须是 1 到 10 的整数',
        duration: 0,
      }),
    )
  })

  it.each([
    { label: '同时上传任务数量', raw: 0, clamped: 1 },
    { label: '同时上传任务数量', raw: 11, clamped: 10 },
    { label: '百度网盘接口每秒请求数量', raw: 0, clamped: 1 },
    { label: '百度网盘接口每秒请求数量', raw: 11, clamped: 10 },
  ])('$label 越界输入 $raw 自动收敛至合法边界 $clamped', async ({ label, raw, clamped }) => {
    const { findFormItem } = await mountSettings()
    const numberControl = findFormItem(label).getComponent({ name: 'ElInputNumber' })
    numberControl.vm.$emit('update:modelValue', raw)
    await flushPromises()
    expect(numberControl.props('modelValue')).toBe(clamped)
  })

  it('展开折叠高级设置时按需读取 /setting/advanced 并仅提交 OAuth 与百度 AppID 字段', async () => {
    const { wrapper, http, save } = await mountSettings()

    // 折叠态不请求 /setting/advanced
    expect(http.get).toHaveBeenCalledTimes(1)

    // 展开后读取高级设置
    await wrapper.get('.transfer-advanced-collapse .el-collapse-item__header').trigger('click')
    await flushPromises()
    expect(http.get).toHaveBeenCalledWith(`${SERVER_URL}/setting/advanced`)

    const authInput = wrapper.get<HTMLInputElement>('input[aria-label="115 授权中转地址"]')
    const newAuthInput = wrapper.get<HTMLInputElement>('input[aria-label="新版授权中转地址"]')
    const appIdInput = wrapper.get<HTMLInputElement>('input[aria-label="百度网盘 AppID"]')
    expect(authInput.element.value).toBe('https://auth.example.com')
    expect(newAuthInput.element.value).toBe('https://auth-v2.example.com')
    expect(appIdInput.element.value).toBe('initial-app-id')

    // 非法 URL 本地拦截不发请求
    await authInput.setValue('ftp://invalid.example.com')
    await save()
    await vi.advanceTimersByTimeAsync(100)
    expect(http.post).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('只支持 HTTP 或 HTTPS')

    // 仅改高级设置时只调用 /setting/advanced，且不传 cache_size_mb / log_level
    await authInput.setValue('https://custom-auth.example.com')
    await appIdInput.setValue('custom-baidu-app-id')
    await save()

    expect(http.post).toHaveBeenCalledExactlyOnceWith(
      `${SERVER_URL}/setting/advanced`,
      {
        auth_server: 'https://custom-auth.example.com',
        new_auth_server: 'https://auth-v2.example.com',
        baidupan_app_id: 'custom-baidu-app-id',
      },
      expect.any(Object),
    )
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('同时修改传输策略与高级设置时若高级设置保存失败，保留已保存传输策略事实与未保存高级草稿', async () => {
    const { wrapper, http, findFormItem, save } = await mountSettings()
    await wrapper.get('.transfer-advanced-collapse .el-collapse-item__header').trigger('click')
    await flushPromises()

    findFormItem('百度网盘接口每秒请求数量')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 6)
    await wrapper.get('input[aria-label="百度网盘 AppID"]').setValue('failed-app-id')

    http.post.mockImplementation(async (url: string, payload: Record<string, unknown>) => {
      if (url.endsWith('/setting/transfer-providers')) {
        return {
          status: 200,
          data: {
            status: 200,
            message: '网盘与传输策略已更新',
            data: { ...existingSettings, ...payload },
          },
        }
      }
      return {
        status: 500,
        data: {
          status: 500,
          message: '高级设置写入失败',
          data: null,
          error_code: 'INTERNAL_ERROR',
          instance: '/request-errors/TransferAdvFail000000001',
        },
      }
    })

    await save()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '部分配置未保存',
        message: expect.stringContaining('网盘与传输策略已更新'),
        duration: 0,
      }),
    )
    expect(
      (vi.mocked(ElNotification.error).mock.calls[0]?.[0] as { message?: string })?.message,
    ).toContain('高级设置写入失败')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    expect(wrapper.get<HTMLInputElement>('input[aria-label="百度网盘 AppID"]').element.value).toBe(
      'failed-app-id',
    )
  })

  it('显示后端保存失败的原因，并允许重新保存', async () => {
    const { wrapper, http, save } = await mountSettings({ upload_threads: 3 })
    http.post.mockResolvedValueOnce({
      data: {
        status: 500,
        message: '更新网盘与传输策略失败',
        data: null,
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
      status: 500,
    })

    await save()

    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存失败',
        message: expect.stringContaining('更新网盘与传输策略失败'),
        duration: 0,
      }),
    )
    expect(
      wrapper
        .findAll('button')
        .find((b) => b.text().trim() === '保存设置')!
        .attributes('disabled'),
    ).toBeUndefined()

    const errorHandle = vi.mocked(ElNotification.error).mock.results[0]?.value as {
      close: ReturnType<typeof vi.fn>
    }
    await save()
    expect(http.post).toHaveBeenCalledTimes(2)
    expect(errorHandle.close).toHaveBeenCalledTimes(1)
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
  })
})
