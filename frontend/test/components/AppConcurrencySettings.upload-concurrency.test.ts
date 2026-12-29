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
  openlist_retry_delay_seconds: 45,
  baidupan_api_qps: 3,
  file_list_page_size: 1000,
  upload_rapid_wait_enabled: 1,
  upload_rapid_wait_timeout_seconds: 1800,
  upload_rapid_wait_interval_seconds: 60,
  upload_rapid_wait_max_interval_seconds: 900,
  upload_rapid_wait_max_attempts: 5,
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
        message: '同时上传任务数必须是整数',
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
        message: '百度网盘接口每秒请求数量必须是整数',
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

  it.each([
    { minBytes: 1, forceBytes: 524288, expectedMinDisplay: 0, expectedForceDisplay: 0.5 },
    { minBytes: 524288, forceBytes: 1572864, expectedMinDisplay: 0.5, expectedForceDisplay: 1.5 },
    { minBytes: 1572864, forceBytes: 1, expectedMinDisplay: 1.5, expectedForceDisplay: 0 },
  ])(
    '无损往返：加载 min=$minBytes B / force=$forceBytes B 后仅改并发数保存，精确字节原样回传',
    async ({ minBytes, forceBytes, expectedMinDisplay, expectedForceDisplay }) => {
      const { wrapper, http, findFormItem, save } = await mountSettings({
        upload_threads: 1,
        upload_rapid_wait_min_size: minBytes,
        upload_rapid_wait_force_size: forceBytes,
      })

      const minControl = findFormItem('最小等待文件大小').getComponent({ name: 'ElInputNumber' })
      const forceControl = findFormItem('强制等待文件大小').getComponent({ name: 'ElInputNumber' })
      expect(minControl.props('modelValue')).toBe(expectedMinDisplay)
      expect(forceControl.props('modelValue')).toBe(expectedForceDisplay)
      expect(wrapper.text()).toContain('MB')

      findFormItem('同时上传任务数量')
        .getComponent({ name: 'ElInputNumber' })
        .vm.$emit('update:modelValue', 4)
      await flushPromises()
      await save()

      expect(http.post).toHaveBeenCalledWith(
        `${SERVER_URL}/setting/transfer-providers`,
        expect.objectContaining({
          upload_threads: 4,
          upload_rapid_wait_min_size: minBytes,
          upload_rapid_wait_force_size: forceBytes,
        }),
        expect.any(Object),
      )
    },
  )

  it('主动编辑 0.5 / 1.5 MiB 精确换算为字节，放弃更改后仍保留原始 1 B 精度', async () => {
    const { http, findFormItem, clickButton, save } = await mountSettings({
      upload_threads: 1,
      upload_rapid_wait_min_size: 1,
      upload_rapid_wait_force_size: 1572864,
    })

    const minControl = findFormItem('最小等待文件大小').getComponent({ name: 'ElInputNumber' })
    const forceControl = findFormItem('强制等待文件大小').getComponent({ name: 'ElInputNumber' })

    // 修改后点击“放弃更改”，恢复原始 1 B 基线，再改无关字段保存仍保持 1 B
    minControl.vm.$emit('update:modelValue', 2)
    await flushPromises()
    await clickButton('放弃更改')
    findFormItem('同时上传任务数量')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 3)
    await flushPromises()
    await save()
    expect(http.post.mock.calls[0]?.[1]).toMatchObject({
      upload_threads: 3,
      upload_rapid_wait_min_size: 1,
      upload_rapid_wait_force_size: 1572864,
    })

    // 主动输入小数 MiB 后精确换算为字节
    minControl.vm.$emit('update:modelValue', 0.5)
    forceControl.vm.$emit('update:modelValue', 1.5)
    await flushPromises()
    await save()
    expect(http.post.mock.calls[1]?.[1]).toMatchObject({
      upload_rapid_wait_min_size: 524288,
      upload_rapid_wait_force_size: 1572864,
    })
  })

  it('无损基线与脏状态联动：改为 5 再改回 0/1 仍保持脏状态可放弃，显式重输 0 也触发脏状态', async () => {
    const { wrapper, http, findFormItem, clickButton, save } = await mountSettings({
      upload_threads: 1,
      upload_rapid_wait_min_size: 1,
      upload_rapid_wait_force_size: 1048577,
    })

    const minControl = findFormItem('最小等待文件大小').getComponent({ name: 'ElInputNumber' })
    const forceControl = findFormItem('强制等待文件大小').getComponent({ name: 'ElInputNumber' })

    expect(minControl.props('modelValue')).toBe(0)
    expect(forceControl.props('modelValue')).toBe(1)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    // 1 B（displayMiB=0）改为 5 再改回 0：待提交字节从 1 B 变为 0 B，必须保持脏状态且允许放弃
    minControl.vm.$emit('update:modelValue', 5)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    minControl.vm.$emit('update:modelValue', 0)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await clickButton('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(findFormItem('最小等待文件大小').text()).toContain('1 B')

    // 1,048,577 B（displayMiB=1）改为 5 再改回 1：同样保持脏状态且放弃后恢复精确字节
    forceControl.vm.$emit('update:modelValue', 5)
    await flushPromises()
    forceControl.vm.$emit('update:modelValue', 1)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await clickButton('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    // 放弃后再修改无关字段保存，原始 1 B 与 1,048,577 B 必须完整保留
    findFormItem('同时上传任务数量')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 3)
    await flushPromises()
    await save()
    expect(http.post.mock.calls[0]?.[1]).toMatchObject({
      upload_threads: 3,
      upload_rapid_wait_min_size: 1,
      upload_rapid_wait_force_size: 1048577,
    })
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    // 在 displayMiB=0（实际 1 B）上显式重输 0，触发脏状态并在保存时提交 0 B
    minControl.vm.$emit('update:modelValue', 0)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await save()
    expect(http.post.mock.calls[1]?.[1]).toMatchObject({
      upload_rapid_wait_min_size: 0,
      upload_rapid_wait_force_size: 1048577,
    })
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('校验最大等待间隔不能小于初始等待间隔，合法退避与次数上限可正常保存并实时展示生效摘要', async () => {
    const { wrapper, http, findFormItem, save } = await mountSettings({
      upload_rapid_wait_skip_upload: 0,
    })

    expect(wrapper.get('.rapid-wait-summary').text()).toBe(
      '当前生效：从 1 分钟起逐步拉长至 15 分钟重试，最多 5 次或 30 分钟（先到为准），未命中则正常上传',
    )

    // 固定间隔（maxInterval=0）+ 仅时长上限 + 跳过上传
    findFormItem('最大等待间隔')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 0)
    findFormItem('最大等待次数')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 0)
    findFormItem('等待结束后跳过真实上传')
      .getComponent({ name: 'ElSwitch' })
      .vm.$emit('update:modelValue', true)
    await flushPromises()
    expect(wrapper.get('.rapid-wait-summary').classes()).not.toContain('is-warning')
    expect(wrapper.get('.rapid-wait-summary').text()).toBe(
      '当前生效：每 1 分钟固定重试一次，最多等待 30 分钟，未命中则跳过上传',
    )

    // 固定间隔（maxInterval === interval）+ 仅次数上限 + 正常上传
    findFormItem('最大等待间隔')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 60)
    findFormItem('等待超时')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 0)
    findFormItem('最大等待次数')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 4)
    findFormItem('等待结束后跳过真实上传')
      .getComponent({ name: 'ElSwitch' })
      .vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(wrapper.get('.rapid-wait-summary').text()).toBe(
      '当前生效：每 1 分钟固定重试一次，最多重试 4 次，未命中则正常上传',
    )

    // 异常空值触发告警摘要
    findFormItem('初始等待间隔')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', null)
    await flushPromises()
    expect(wrapper.get('.rapid-wait-summary').classes()).toContain('is-warning')
    expect(wrapper.get('.rapid-wait-summary').text()).toBe('当前生效：请填写有效的初始等待间隔')

    findFormItem('初始等待间隔')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 60)
    findFormItem('最大等待间隔')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 30)
    await flushPromises()
    expect(wrapper.get('.rapid-wait-summary').classes()).toContain('is-warning')
    expect(wrapper.get('.rapid-wait-summary').text()).toBe(
      '当前生效：最大等待间隔不能小于初始等待间隔',
    )
    await save()
    expect(http.post).not.toHaveBeenCalled()
    expect(ElNotification.error).toHaveBeenLastCalledWith(
      expect.objectContaining({
        title: '保存失败',
        message: '最大等待间隔不能小于初始等待间隔',
      }),
    )

    findFormItem('最大等待间隔')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 0)
    findFormItem('等待超时')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 0)
    findFormItem('最大等待次数')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 0)
    await flushPromises()
    expect(wrapper.get('.rapid-wait-summary').classes()).toContain('is-warning')
    expect(wrapper.get('.rapid-wait-summary').text()).toBe(
      '当前生效：等待超时与最大次数均为 0，不会进入秒传等待',
    )

    findFormItem('最大等待间隔')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 600)
    findFormItem('等待超时')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 1800)
    findFormItem('最大等待次数')
      .getComponent({ name: 'ElInputNumber' })
      .vm.$emit('update:modelValue', 8)
    await flushPromises()
    expect(wrapper.get('.rapid-wait-summary').classes()).not.toContain('is-warning')
    expect(wrapper.get('.rapid-wait-summary').text()).toBe(
      '当前生效：从 1 分钟起逐步拉长至 10 分钟重试，最多 8 次或 30 分钟（先到为准），未命中则正常上传',
    )
    await save()
    expect(http.post).toHaveBeenCalledTimes(1)
    expect(http.post.mock.calls[0]?.[1]).toMatchObject({
      upload_rapid_wait_interval_seconds: 60,
      upload_rapid_wait_max_interval_seconds: 600,
      upload_rapid_wait_max_attempts: 8,
    })
  })
})
