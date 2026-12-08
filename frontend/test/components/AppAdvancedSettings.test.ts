// @vitest-environment happy-dom
import axios, { AxiosError } from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppAdvancedSettings from '@/views/settings/AppAdvancedSettings.vue'
import type { AdvancedSettings } from '@/api/systemSettings'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { SHORT_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'

const defaultAdvanced: AdvancedSettings = {
  cache_size_bytes: 20 * 1024 * 1024,
  cache_size_mb: 20,
  min_cache_size_bytes: 8 * 1024 * 1024,
  max_cache_size_bytes: 512 * 1024 * 1024,
  default_cache_size_bytes: 20 * 1024 * 1024,
  auth_server: 'https://auth.example.com',
  new_auth_server: 'https://auth-v2.example.com',
  baidupan_app_id: 'demo-app-id',
  log_level: 'info',
}

const mountView = async (
  options: {
    embedded?: boolean
    initial?: Partial<AdvancedSettings>
    loadError?: unknown
  } = {},
) => {
  const initialData: AdvancedSettings = { ...defaultAdvanced, ...options.initial }
  const getReply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: initialData,
  })
  if (options.loadError) {
    getReply.mockRejectedValueOnce(options.loadError)
  }
  const postReply = vi
    .fn<(payload: unknown) => Promise<APIResponse<unknown>>>()
    .mockImplementation(async (payload) => {
      const body = payload as { cache_size_mb?: number }
      const nextMB = body.cache_size_mb ?? initialData.cache_size_mb
      return {
        status: 200,
        message: '高级设置已更新',
        data: {
          ...initialData,
          cache_size_mb: nextMB,
          cache_size_bytes: nextMB * 1024 * 1024,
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

  const wrapper = mount(AppAdvancedSettings, {
    props: { embedded: options.embedded ?? false },
    attachTo: document.body,
    global: {
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: {
        PageHeader: { template: '<header><h1>高级参数</h1></header>' },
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

describe('AppAdvancedSettings 内存缓存参数', () => {
  it('展示友好提示文案并仅提交 cache_size_mb，支持恢复默认与放弃更改', async () => {
    const { wrapper, postReply, click } = await mountView({
      embedded: true,
      initial: { cache_size_mb: 64, cache_size_bytes: 64 * 1024 * 1024 },
    })

    expect(wrapper.find('h1').exists()).toBe(false)
    expect(wrapper.text()).toContain(
      '用于直链与版本查询的内存缓存，默认 20 MiB，范围 8–512 MiB，保存即时热生效（免重启）',
    )
    const numberComp = wrapper.getComponent({ name: 'ElInputNumber' })
    expect(numberComp.props('min')).toBe(8)
    expect(numberComp.props('max')).toBe(512)
    expect(numberComp.props('precision')).toBe(0)
    expect(numberComp.props('modelValue')).toBe(64)

    // 修改并放弃更改
    numberComp.vm.$emit('update:modelValue', 128)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    await click('放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(numberComp.props('modelValue')).toBe(64)

    // 恢复默认并保存：只传 cache_size_mb，不覆盖 OAuth/日志字段
    await click('恢复默认')
    expect(numberComp.props('modelValue')).toBe(20)
    await click('保存设置')
    expect(postReply).toHaveBeenCalledExactlyOnceWith({ cache_size_mb: 20 })
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存成功',
        duration: SHORT_SUCCESS_DURATION_MS,
      }),
    )
  })

  it.each([null, undefined, 12.5])('拒绝非法缓存值 %s 不发起请求', async (invalidValue) => {
    const { wrapper, postReply, click } = await mountView()
    const numberComp = wrapper.getComponent({ name: 'ElInputNumber' })
    numberComp.vm.$emit('update:modelValue', invalidValue)
    await flushPromises()

    await click('保存设置')
    expect(postReply).not.toHaveBeenCalled()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存失败',
        message: '内存缓存大小必须是 8 到 512 MiB 之间的整数',
        duration: 0,
      }),
    )
  })

  it.each([
    { raw: 7, clamped: 8 },
    { raw: 513, clamped: 512 },
  ])('越界输入 $raw 自动收敛到合法边界 $clamped MiB', async ({ raw, clamped }) => {
    const { wrapper, postReply, click } = await mountView()
    const numberComp = wrapper.getComponent({ name: 'ElInputNumber' })
    numberComp.vm.$emit('update:modelValue', raw)
    await flushPromises()

    expect(numberComp.props('modelValue')).toBe(clamped)
    await click('保存设置')
    expect(postReply).toHaveBeenCalledExactlyOnceWith({ cache_size_mb: clamped })
  })

  it('首次加载失败禁用保存，关闭错误条仍禁止保存，重新加载成功后恢复', async () => {
    const { wrapper, postReply, click } = await mountView({
      loadError: new AxiosError('offline', 'ERR_NETWORK'),
    })
    const saveBtn = () => wrapper.findAll('button').find((btn) => btn.text().trim() === '保存设置')!

    expect(wrapper.get('.save-status').text()).toContain('加载高级系统参数失败')
    expect(saveBtn().attributes('disabled')).toBeDefined()
    await wrapper.get('.save-status .el-alert__close-btn').trigger('click')
    expect(saveBtn().attributes('disabled')).toBeDefined()

    await click('重新加载')
    expect(saveBtn().attributes('disabled')).toBeUndefined()
    await click('保存设置')
    expect(postReply).toHaveBeenCalledTimes(1)
  })
})
