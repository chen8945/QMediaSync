import axios, { AxiosError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ElForm, ElNotification, type NotificationOptions } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import FnosProxySettings from '@/components/media-library/FnosProxySettings.vue'
import type { FnosProxySettings as FnosProxySettingsData } from '@/api/fnosProxy'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { closeSettingsNotification } from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'

const settings = (): FnosProxySettingsData => ({
  config: {
    enabled: false,
    fnos_url: '',
    path_mappings: [],
  },
  runtime: {
    running: false,
    listen_port: 0,
    https_enabled: false,
    https_port: 0,
    restart_required: false,
    last_error: '',
  },
})
const button = (wrapper: VueWrapper, label: string) =>
  wrapper.findAll('button').find((entry) => entry.text() === label)!

const mountSettings = async (initial = settings(), failLoad = false) => {
  const read = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: initial,
  })
  if (failLoad) read.mockRejectedValueOnce(new AxiosError('unavailable', 'ERR_NETWORK'))
  const write = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: initial,
  })
  const adapter = vi.fn(async (config) => {
    const responseBody = config.method === 'post' ? await write() : await read()
    return {
      config,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      {
        path: '/',
        component: { template: '<div />' },
        meta: { title: '飞牛影视', requiresAuth: false, page: { variant: 'settings' } },
      },
      { path: '/settings/strm', component: { template: '<div />' } },
    ],
  })
  await router.push('/')
  await router.isReady()
  const wrapper = mount(FnosProxySettings, {
    attachTo: document.body,
    global: { provide: { [httpKey]: axios.create({ adapter }) }, plugins: [router] },
  })
  await flushPromises()
  const save = async () => {
    await button(wrapper, '保存设置').trigger('click')
    await flushPromises()
  }
  return { wrapper, read, write, adapter, save, router }
}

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
  notifications = spyNotifications()
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('FnosProxySettings 飞牛影视反代设置', () => {
  it('保存消息与应用警告路由至右上角通知，保留已保存的配置', async () => {
    const data = settings()
    const { wrapper, write, save } = await mountSettings(data)
    const message = '服务器确认已保存飞牛测试配置'
    write.mockResolvedValueOnce({ status: 200, data, message })
    await save()
    expect(wrapper.find('.settings-feedback').exists()).toBe(false)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存成功',
      message,
      duration: 3500,
      position: 'top-right',
      showClose: true,
    })
    const firstHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const warning = '测试代理应用需要重试'
    write.mockResolvedValueOnce({ status: 200, data, message, warnings: [warning] })
    await save()
    expect(firstHandle.close).toHaveBeenCalledTimes(1)
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const [warningCall] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(warningCall).toMatchObject({
      title: '设置未完全应用',
      duration: 0,
      position: 'top-right',
      showClose: true,
    })
    expect(warningCall.message).toContain(message)
    expect(warningCall.message).toContain(warning)
  })

  it('预加载仅引导到 STRM 设置，不增加独立开关、请求或保存字段', async () => {
    const { wrapper, router, adapter, write } = await mountSettings()
    expect(wrapper.text()).toContain('想减少播放等待？可前往 STRM 设置开启预加载')
    expect(wrapper.findAll('[role="switch"]')).toHaveLength(1)
    const link = wrapper.get('a[href="/settings/strm"]')
    expect(link.text()).toBe('STRM 设置')
    expect(link.attributes('tabindex')).not.toBe('-1')
    await link.trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/settings/strm')
    expect(adapter).toHaveBeenCalledTimes(1)
    expect(write).not.toHaveBeenCalled()
  })

  it('默认关闭且首次读取失败禁止编辑和保存，重试后可保存', async () => {
    const { wrapper, write, save } = await mountSettings(settings(), true)
    expect(button(wrapper, '保存设置').attributes('disabled')).toBeDefined()
    expect(console.error).toHaveBeenCalledWith('读取设置失败', expect.any(Object))
    expect(button(wrapper, '重试加载').classes()).toContain('el-button--large')
    expect(button(wrapper, '重试加载').attributes('disabled')).toBeUndefined()
    expect(wrapper.get('input[aria-label="飞牛影视地址"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('.settings-feedback').text()).toContain('读取设置失败')
    expect(
      wrapper
        .get('form')
        .element.compareDocumentPosition(wrapper.get('.settings-feedback').element) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    expect(notifications.error).not.toHaveBeenCalled()
    await wrapper.get('.settings-feedback .el-alert__close-btn').trigger('click')
    expect(wrapper.find('.settings-feedback').exists()).toBe(false)
    expect(button(wrapper, '保存设置').attributes('disabled')).toBeDefined()
    await save()
    expect(write).not.toHaveBeenCalled()
    await button(wrapper, '重试加载').trigger('click')
    await flushPromises()
    expect(button(wrapper, '保存设置').attributes('disabled')).toBeUndefined()
    expect(wrapper.find('input[aria-label="HTTP 端口"]').exists()).toBe(false)
    expect(wrapper.find('input[aria-label="HTTPS 端口"]').exists()).toBe(false)
    expect(wrapper.findAll('.el-switch')).toHaveLength(1)
    expect(wrapper.get('[role="switch"]').attributes('aria-label')).toBe('启用反代')
    await save()
    expect(write).toHaveBeenCalledTimes(1)
    expect(notifications.success).toHaveBeenCalledTimes(1)
  })

  it('保存后更新运行状态，只提交三个配置字段，保存按钮不附带说明面板', async () => {
    const current = settings()
    Object.assign(current.config, { id: 1, created_at: 123, updated_at: 123 })
    const saved = settings()
    saved.config = {
      ...saved.config,
      enabled: true,
      fnos_url: 'http://fnos:8005',
    }
    saved.runtime = { ...saved.runtime, running: true, listen_port: 9005 }
    const { wrapper, write, adapter, read, save } = await mountSettings(current)
    const scroll = vi.spyOn(HTMLElement.prototype, 'scrollIntoView').mockImplementation(() => {})
    write.mockResolvedValueOnce({ status: 200, message: '', data: saved })
    await wrapper.findAll('.el-switch')[0]!.trigger('click')
    await wrapper.get('input[aria-label="飞牛影视地址"]').setValue('http://fnos:8005')
    await save()
    expect(write).toHaveBeenCalledTimes(1)
    expect(
      JSON.parse(adapter.mock.calls.find(([config]) => config.method === 'post')![0].data),
    ).toEqual(saved.config)
    expect(read).toHaveBeenCalledTimes(1)
    expect(scroll).not.toHaveBeenCalled()
    expect(wrapper.find('.settings-feedback').exists()).toBe(false)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存成功',
      message: '设置已保存并应用',
      duration: 3500,
      position: 'top-right',
      showClose: true,
    })
    expect(wrapper.get('.runtime-status').text()).toBe('运行中')
    expect(wrapper.find('.restart-notice').exists()).toBe(false)
    const actions = wrapper.get('.fnos-save-actions')
    expect(wrapper.get('.fnos-status .runtime-status').text()).toBe('运行中')
    expect(
      wrapper.get('.fnos-status').element.compareDocumentPosition(wrapper.get('form').element) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    expect(wrapper.text()).not.toContain('连接地址示例')
    expect(wrapper.text()).not.toContain('已保存配置')
    expect(button(wrapper, '保存设置').classes()).toEqual(
      expect.arrayContaining(['el-button--primary', 'el-button--large']),
    )
    expect(wrapper.find('.responsive-action-bar.qms-action-bar').exists()).toBe(true)
    expect(actions.text()).toBe('保存设置')
    expect(wrapper.text()).not.toContain('修改设置可能中断当前飞牛播放连接')
    expect(wrapper.text()).toContain('在飞牛影视网页和支持 Emby 连接方式的播放器中播放 STRM 媒体')
    expect(wrapper.text()).not.toContain('重启')
  })

  it('已启用时地址无效不能提交，保留填写内容供修正', async () => {
    const current = settings()
    current.config = {
      ...current.config,
      enabled: true,
      fnos_url: 'http://fnos:8005',
    }
    const { wrapper, write, save } = await mountSettings(current)
    await wrapper.get('input[aria-label="飞牛影视地址"]').setValue('fnos:8005')
    await save()
    expect(write).not.toHaveBeenCalled()
    await expect.poll(() => wrapper.text()).toContain('请输入飞牛影视完整服务地址')
    expect(
      (wrapper.get('input[aria-label="飞牛影视地址"]').element as HTMLInputElement).value,
    ).toBe('fnos:8005')
    await wrapper.get('input[aria-label="飞牛影视地址"]').setValue('http://fnos:8005')
    await save()
    expect(write).toHaveBeenCalledTimes(1)
  })

  it('已保存但 HTTPS 应用失败时，弹出持久警告并更新顶部状态，再次保存可恢复', async () => {
    const current = settings()
    current.config = {
      ...current.config,
      enabled: true,
      fnos_url: 'http://fnos:8005',
    }
    current.runtime = {
      ...current.runtime,
      running: true,
      listen_port: 9005,
      restart_required: true,
      last_error: 'HTTPS 证书无效',
    }
    const { wrapper, write, read, save } = await mountSettings()
    write.mockResolvedValueOnce({ status: 200, message: '已保存但未能完全应用', data: current })
    await wrapper.find('.el-switch').trigger('click')
    await wrapper.get('input[aria-label="飞牛影视地址"]').setValue('http://fnos:8005')
    await save()
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const [warningCall] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(warningCall).toMatchObject({
      title: '设置未完全应用',
      duration: 0,
      position: 'top-right',
      showClose: true,
    })
    expect(warningCall.message).toContain('已保存但未能完全应用')
    expect(warningCall.message).toContain('设置已保存，请检查运行状态后重新保存')
    const warningHandle = notifications.warning.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    expect(wrapper.get('.runtime-status').text()).toBe('运行异常')
    expect(wrapper.get('.runtime-error').text()).toContain('HTTPS 证书无效')
    expect(
      (wrapper.get('input[aria-label="飞牛影视地址"]').element as HTMLInputElement).value,
    ).toBe('http://fnos:8005')
    expect(wrapper.text()).not.toContain('重启')
    const recovered = structuredClone(current)
    recovered.runtime = {
      ...recovered.runtime,
      https_enabled: true,
      https_port: 9006,
      restart_required: false,
      last_error: '',
    }
    write.mockResolvedValueOnce({ status: 200, message: '', data: recovered })
    await save()
    expect(warningHandle.close).toHaveBeenCalledTimes(1)
    expect(wrapper.get('.runtime-status').text()).toBe('运行中')
    expect(wrapper.find('.runtime-error').exists()).toBe(false)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存成功',
      message: '设置已保存并应用',
      duration: 3500,
    })
    expect(read).toHaveBeenCalledTimes(1)
    expect(write).toHaveBeenCalledTimes(2)
  })

  it('顶部状态只显示实际运行结果，启用失败时说明原因', async () => {
    const current = settings()
    current.runtime = {
      ...current.runtime,
      running: true,
      listen_port: 9005,
      https_enabled: true,
      https_port: 9006,
    }
    const running = await mountSettings(current)
    expect(running.wrapper.get('.runtime-status').text()).toBe('运行中')
    expect(running.wrapper.text()).not.toContain('连接地址示例')
    const failed = settings()
    failed.runtime.last_error = 'HTTP 端口 9005 已被占用'
    const { wrapper } = await mountSettings(failed)
    expect(wrapper.get('.runtime-status').text()).toBe('未能启用')
    expect(wrapper.text()).toContain('HTTP 端口 9005 已被占用')
    expect(
      wrapper.get('.fnos-status').element.compareDocumentPosition(wrapper.get('form').element) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
  })

  it('保存业务失败保留输入和映射，不显示成功、不回读', async () => {
    const current = settings()
    current.config.path_mappings = [{ fnos_root: '/vol1/strm', local_root: '/media/strm' }]
    const { wrapper, write, read, save } = await mountSettings(current)
    write.mockResolvedValueOnce({
      status: 500,
      message: '设置暂时无法保存',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await wrapper.get('input[aria-label="飞牛影视地址"]').setValue('http://new-fnos:8005')
    await save()
    expect(wrapper.find('.settings-feedback').exists()).toBe(false)
    expect(notifications.success).not.toHaveBeenCalled()
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title: '保存失败',
      message: '设置暂时无法保存',
      duration: 0,
      position: 'top-right',
      showClose: true,
    })
    expect(
      (wrapper.get('input[aria-label="飞牛影视地址"]').element as HTMLInputElement).value,
    ).toBe('http://new-fnos:8005')
    expect(
      (
        wrapper.get('input[aria-label="映射 1 QMediaSync 中的 STRM 文件夹"]')
          .element as HTMLInputElement
      ).value,
    ).toBe('/media/strm')
    expect(console.error).toHaveBeenCalledWith('保存失败', expect.objectContaining({ status: 500 }))
    expect(read).toHaveBeenCalledTimes(1)
  })

  it('尚未保存的开关不冒充实际启用状态', async () => {
    const { wrapper, write } = await mountSettings()
    await wrapper.get('[role="switch"]').trigger('click')
    expect(wrapper.get('.runtime-status').text()).toBe('未启用')
    expect(write).not.toHaveBeenCalled()
  })

  it.each([
    ['保存成功', 'success', 3500],
    ['设置未完全应用', 'warning', 0],
    ['保存失败', 'error', 0],
  ] as const)('%s 统一通过右上角通知展示且不触发视口滚动', async (title, level, duration) => {
    const { wrapper, write, save } = await mountSettings()
    const result = settings()
    if (title === '设置未完全应用') result.runtime.last_error = 'HTTPS 证书无效'
    write.mockResolvedValueOnce(
      title === '保存失败'
        ? {
            status: 500,
            message: '设置暂时无法保存',
            data: null,
            error_code: 'TEST_REQUEST_FAILED',
            instance: '/request-errors/ComponentTestFailure0001',
          }
        : { status: 200, message: '', data: result },
    )
    const scroll = vi.spyOn(HTMLElement.prototype, 'scrollIntoView').mockImplementation(() => {})
    await save()
    expect(scroll).not.toHaveBeenCalled()
    expect(wrapper.find('.settings-feedback').exists()).toBe(false)
    expect(notifications[level]).toHaveBeenCalledTimes(1)
    expect((notifications[level].mock.calls[0] as NotificationSpyCall)[0]).toMatchObject({
      title,
      duration,
      position: 'top-right',
      showClose: true,
    })
  })

  it('提交期间锁定表单和映射，重复保存不重复请求', async () => {
    const { wrapper, write, save } = await mountSettings()
    const pending = createDeferred<APIResponse<unknown>>()
    write.mockReturnValueOnce(pending.promise)
    await save()
    expect(write).toHaveBeenCalledTimes(1)
    expect(button(wrapper, '添加路径映射').attributes('disabled')).toBeDefined()
    expect(wrapper.get('input[aria-label="飞牛影视地址"]').attributes('disabled')).toBeDefined()
    await save()
    expect(write).toHaveBeenCalledTimes(1)
    pending.resolve({ status: 200, message: '', data: settings() })
    await flushPromises()
    expect(button(wrapper, '添加路径映射').attributes('disabled')).toBeUndefined()
    expect(wrapper.get('input[aria-label="飞牛影视地址"]').attributes('disabled')).toBeUndefined()
  })

  it('表单校验完成前卸载页面，不再提交保存请求', async () => {
    const { wrapper, write } = await mountSettings()
    wrapper.get('form').element.dispatchEvent(new Event('submit', { cancelable: true }))
    wrapper.unmount()
    await flushPromises()
    expect(write).not.toHaveBeenCalled()
  })

  it('修改配置显示未保存吸底条，放弃更改恢复原值，保存后清零；加载失败不误报且不滚动', async () => {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (
      this: HTMLElement,
    ) {
      return DOMRect.fromRect({
        y: this.classList.contains('settings-feedback') ? window.innerHeight + 40 : 0,
        width: 400,
        height: 80,
      })
    })
    const scroll = vi.spyOn(HTMLElement.prototype, 'scrollIntoView').mockImplementation(() => {})
    const failed = await mountSettings(settings(), true)
    expect(failed.wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(scroll).not.toHaveBeenCalled()
    scroll.mockRestore()

    const initial = settings()
    initial.config = {
      enabled: true,
      fnos_url: 'http://fnos:8005',
      path_mappings: [{ fnos_root: '/vol1/strm', local_root: '/media/strm' }],
    }
    const { wrapper, write, save } = await mountSettings(initial)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    const urlInput = wrapper.get('input[aria-label="飞牛影视地址"]')
    await urlInput.setValue('http://fnos-changed:8005')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await button(wrapper, '放弃更改').trigger('click')
    await flushPromises()
    expect((urlInput.element as HTMLInputElement).value).toBe('http://fnos:8005')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await urlInput.setValue('http://fnos-saved:8005')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    const saved = structuredClone(initial)
    saved.config.fnos_url = 'http://fnos-saved:8005'
    write.mockResolvedValueOnce({ status: 200, message: '', data: saved })
    await save()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('标签切为非激活或组件卸载时清理已打开的通知', async () => {
    const { wrapper, save } = await mountSettings()
    await save()
    expect(notifications.success).toHaveBeenCalledTimes(1)
    const firstHandle = notifications.success.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    await wrapper.setProps({ active: false })
    expect(firstHandle.close).toHaveBeenCalledTimes(1)

    await wrapper.setProps({ active: true })
    await save()
    const secondHandle = notifications.success.mock.results[1]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    wrapper.unmount()
    expect(secondHandle.close).toHaveBeenCalledTimes(1)
  })

  it('移动端表单切换 label-width 为 auto 并启用 scroll-to-error', async () => {
    const setViewport = async (width: number) => {
      vi.stubGlobal('innerWidth', width)
      window.dispatchEvent(new Event('resize'))
      await flushPromises()
    }

    try {
      await setViewport(1280)
      const { wrapper } = await mountSettings()
      const form = wrapper.getComponent(ElForm)
      expect(form.props('labelWidth')).toBe(180)
      expect(form.props('labelPosition')).toBe('left')
      expect(form.props('scrollToError')).toBe(true)

      await setViewport(390)
      expect(form.props('labelWidth')).toBe('auto')
      expect(form.props('labelPosition')).toBe('top')
    } finally {
      vi.unstubAllGlobals()
      window.dispatchEvent(new Event('resize'))
    }
  })
})
