// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage, ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AppConcurrencySettings from '@/views/settings/AppConcurrencySettings.vue'
import { SERVER_URL } from '@/constants/http'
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

const mountSettings = async (uploadSettings: Record<string, unknown> = {}) => {
  const mergedTransfer = { ...existingSettings, ...uploadSettings }

  const http = {
    get: vi.fn().mockImplementation(async () => ({
      data: { status: 200, data: mergedTransfer },
      status: 200,
    })),
    post: vi.fn().mockImplementation(async (_url: string, payload: Record<string, unknown>) => ({
      data: { status: 200, data: { ...mergedTransfer, ...payload }, message: '' },
      status: 200,
    })),
  }

  const wrapper = mount(AppConcurrencySettings, {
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

describe('AppConcurrencySettings 并发与限流', () => {
  it('使用 /setting/transfer-providers，独立展示百度网盘 QPS 且不再渲染授权中转或百度 AppID 高级设置', async () => {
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
    expect(wrapper.text()).not.toContain('115 授权中转地址')
    expect(wrapper.text()).not.toContain('新版授权中转地址')
    expect(wrapper.text()).not.toContain('百度网盘 AppID')
    expect(wrapper.find('.el-collapse').exists()).toBe(false)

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
    const warning = '并发与限流设置已保存，但应用失败，请重新保存'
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

  it('显示后端保存失败的原因，并允许重新保存', async () => {
    const { wrapper, http, save } = await mountSettings({ upload_threads: 3 })
    http.post.mockResolvedValueOnce({
      data: {
        status: 500,
        message: '更新并发与限流设置失败',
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
        message: expect.stringContaining('更新并发与限流设置失败'),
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
