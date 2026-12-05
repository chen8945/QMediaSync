import axios from 'axios'
import { createRouter, createMemoryHistory } from 'vue-router'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppMediaLibrarySettings from '@/views/settings/AppMediaLibrarySettings.vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import MediaServerSettings from '@/components/media-library/MediaServerSettings.vue'
import MediaSyncStatus from '@/components/media-library/MediaSyncStatus.vue'
import { httpKey } from '@/http/client'
import { createDeferred } from '../support/deferred'
import type { APIResponse } from '@/api/types'
import { ElMessage, ElNotification, type NotificationOptions } from 'element-plus'
import { copyText } from '@/utils/clipboard'
import { closeSettingsNotification } from '@/utils/settingsFeedback'

vi.mock('@/utils/clipboard', () => ({ copyText: vi.fn() }))

const setup = async (hash = '#emby', existing = true, initialLibraries?: APIResponse<unknown>) => {
  const configs: Record<string, Record<string, unknown>> = {
    emby: {
      enabled: existing,
      emby_url: existing ? 'http://emby:8096' : '',
      emby_api_key: existing ? 'emby-key' : '',
      enable_media_notification: existing ? 1 : 0,
      sync_enabled: 1,
      sync_all_libraries: initialLibraries ? 0 : 1,
    },
    jellyfin: {
      enabled: false,
      jellyfin_url: '',
      jellyfin_api_key: '',
      enable_media_notification: 0,
      sync_enabled: 1,
      sync_all_libraries: initialLibraries ? 0 : 1,
    },
  }
  const saveReply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: { restart_required: false },
    warnings: [],
  })
  const statusReply = vi
    .fn<() => Promise<APIResponse<unknown>>>()
    .mockResolvedValue({ status: 200, message: '', data: { is_running: false } })
  const libraryReply = vi
    .fn<() => Promise<APIResponse<unknown>>>()
    .mockResolvedValue(initialLibraries ?? { status: 200, data: [] })
  const adapter = vi.fn(async (config) => {
    const product = config.url.includes('jellyfin') ? 'jellyfin' : 'emby'
    let data: APIResponse<unknown>
    if (config.method === 'post') {
      data = await saveReply()
      if (data.status === 200 && config.url.endsWith('-config'))
        configs[product] = JSON.parse(config.data)
    } else if (config.url.endsWith('-config'))
      data = { status: 200, message: '', data: { exists: true, config: configs[product] } }
    else if (config.url.endsWith('/fnos-proxy'))
      data = {
        status: 200,
        message: '',
        data: {
          config: { enabled: false, fnos_url: '', path_mappings: [] },
          runtime: { running: false, restart_required: false, last_error: '' },
        },
      }
    else if (config.url.endsWith('/libraries')) data = await libraryReply()
    else if (config.url.endsWith('/sync/status')) data = await statusReply()
    else data = { status: 200, message: '', data: { is_running: false } }
    return {
      config,
      status: (data as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data,
    }
  })
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      {
        path: '/settings/media-library',
        component: AppMediaLibrarySettings,
        meta: { title: '媒体库', requiresAuth: true },
      },
    ],
  })
  await router.push(`/settings/media-library?keep=1${hash}`)
  const wrapper = mount(AppMediaLibrarySettings, {
    global: {
      plugins: [router],
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: { RouterLink: true },
    },
  })
  await flushPromises()
  const panel = (product: string) =>
    wrapper
      .findAllComponents(MediaServerSettings)
      .find((item) => item.props('serverType') === product)!
  const tab = async (label: string) => {
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === label)!
      .get('input')
      .setValue(true)
    await flushPromises()
  }
  return { wrapper, router, configs, adapter, saveReply, statusReply, libraryReply, panel, tab }
}
const act = async (wrapper: VueWrapper, text: string) => {
  await wrapper
    .findAll('button')
    .find((item) => item.text() === text)!
    .trigger('click')
  await flushPromises()
}
const selectSyncMode = async (wrapper: VueWrapper, label: string) => {
  await wrapper
    .findAll('.el-radio')
    .find((radio) => radio.text() === label)!
    .get('input')
    .setValue(true)
  await flushPromises()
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
})

describe('媒体库标签与独立表单', () => {
  it.each(['emby', 'jellyfin'] as const)('%s 初次选库展示列表和清理警告', async (serverType) => {
    const warning = '媒体库列表已更新，部分清理尚未完成'
    const { panel } = await setup(`#${serverType}`, true, {
      status: 200,
      data: [{ library_id: 'movies', name: '当前电影库' }],
      warnings: [warning],
    })
    const settings = panel(serverType)
    expect(settings.get('.library-checkbox').text()).toBe('当前电影库')
    expect(settings.find('.emby-status-alert').exists()).toBe(false)
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const [call] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(call).toMatchObject({ position: 'top-right', duration: 0, showClose: true })
    expect(call.title).toContain('清理未完成')
    expect(call.message).toContain(warning)
    expect(call.message).not.toContain('已保存')
  })

  it.each(
    (['emby', 'jellyfin'] as const).flatMap((serverType) =>
      [[], ['通知应用尚待完成']].map((saveWarnings) => ({ serverType, saveWarnings })),
    ),
  )(
    '$serverType 保存后追加清理警告并保留保存反馈 $saveWarnings',
    async ({ serverType, saveWarnings }) => {
      const { panel, saveReply, libraryReply } = await setup(`#${serverType}`, true, {
        status: 200,
        data: null,
      })
      const settings = panel(serverType)
      const message = '本轮配置已保存'
      const cleanupWarning = '媒体库列表已更新，部分清理尚未完成'
      expect(settings.find('.emby-status-alert').exists()).toBe(false)
      expect(notifications.success).not.toHaveBeenCalled()
      expect(notifications.warning).not.toHaveBeenCalled()
      saveReply.mockResolvedValueOnce({ status: 200, data: null, message, warnings: saveWarnings })
      libraryReply.mockResolvedValue({
        status: 200,
        data: [{ library_id: 'movies', name: '当前电影库' }],
        warnings: [cleanupWarning],
      })
      await act(settings, '保存设置')
      const [call] = notifications.warning.mock.calls.at(-1) as NotificationSpyCall
      expect(call).toMatchObject({
        title: '配置已保存，媒体库清理未完成',
        position: 'top-right',
        duration: 0,
        showClose: true,
      })
      expect(call.message).toContain(message)
      expect(call.message).toContain(cleanupWarning)
      for (const warning of saveWarnings) expect(call.message).toContain(warning)
      expect(notifications.error).not.toHaveBeenCalled()
      expect(settings.find('.emby-status-alert').exists()).toBe(false)
      expect(settings.get('.library-checkbox').text()).toBe('当前电影库')

      const warningCountBeforeSwitch = notifications.warning.mock.calls.length
      const warningHandle = notifications.warning.mock.results.at(-1)!.value as {
        close: ReturnType<typeof vi.fn>
      }
      libraryReply.mockResolvedValue({ status: 200, data: [] })
      await selectSyncMode(settings, '全部媒体库')
      await selectSyncMode(settings, '指定媒体库')
      expect(settings.findAll('.library-checkbox')).toHaveLength(0)
      expect(notifications.warning).toHaveBeenCalledTimes(warningCountBeforeSwitch)
      expect(warningHandle.close).not.toHaveBeenCalled()
    },
  )

  it('保存前的迟到选库警告不能覆盖新列表和保存警告', async () => {
    const { panel, saveReply, libraryReply } = await setup()
    const settings = panel('emby')
    const pending = createDeferred<APIResponse<unknown>>()
    libraryReply.mockReturnValueOnce(pending.promise)
    await selectSyncMode(settings, '指定媒体库')
    saveReply.mockResolvedValueOnce({
      status: 200,
      data: null,
      message: '本轮配置已保存',
      warnings: ['通知应用尚待完成'],
    })
    libraryReply.mockResolvedValue({
      status: 200,
      data: [{ library_id: 'current', name: '当前媒体库' }],
    })
    await act(settings, '保存设置')
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const warningHandle = notifications.warning.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const [call] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(call.message).toContain('本轮配置已保存')
    expect(call.message).toContain('通知应用尚待完成')
    pending.resolve({
      status: 200,
      data: [{ library_id: 'old', name: '过期媒体库' }],
      warnings: ['过期清理警告'],
    })
    await flushPromises()
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    expect(warningHandle.close).not.toHaveBeenCalled()
    expect(settings.get('.library-checkbox').text()).toBe('当前媒体库')
    expect(settings.text()).not.toContain('过期')
  })

  it('选库请求之后开始提取时，迟到警告不能覆盖提取反馈', async () => {
    const { panel, saveReply, libraryReply } = await setup()
    const settings = panel('emby')
    const pending = createDeferred<APIResponse<unknown>>()
    libraryReply.mockReturnValueOnce(pending.promise)
    await selectSyncMode(settings, '指定媒体库')
    saveReply.mockResolvedValueOnce({
      status: 202,
      data: null,
      message: '本轮提取已受理',
      warnings: ['提取稍后完成'],
    })
    await act(settings, '提取媒体信息')
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const warningHandle = notifications.warning.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const [call] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(call).toMatchObject({ title: '触发提取媒体信息成功', duration: 0 })
    expect(call.message).toContain('本轮提取已受理')
    expect(call.message).toContain('提取稍后完成')
    pending.resolve({
      status: 200,
      data: [{ library_id: 'old', name: '过期媒体库' }],
      warnings: ['过期清理警告'],
    })
    await flushPromises()
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    expect(warningHandle.close).not.toHaveBeenCalled()
  })

  it('首次访问才挂载，切换保留各端草稿、开关与 query，不重读配置', async () => {
    const { wrapper, router, panel, tab, adapter } = await setup()
    expect(wrapper.findAllComponents(MediaServerSettings)).toHaveLength(1)
    await panel('emby').get('input[aria-label="Emby API Key"]').setValue('emby-draft')
    await tab('Jellyfin')
    expect(router.currentRoute.value.hash).toBe('#jellyfin')
    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(panel('jellyfin').get('input[aria-label="Jellyfin API Key"]').element).toHaveProperty(
      'value',
      '',
    )
    expect(panel('jellyfin').text()).not.toContain('302')
    expect(panel('jellyfin').text()).not.toContain('Emby')
    await panel('jellyfin').get('input[aria-label="Jellyfin API Key"]').setValue('jelly-draft')
    await tab('Emby')
    expect(panel('emby').get('input[aria-label="Emby API Key"]').element).toHaveProperty(
      'value',
      'emby-draft',
    )
    await tab('Jellyfin')
    expect(panel('jellyfin').get('input[aria-label="Jellyfin API Key"]').element).toHaveProperty(
      'value',
      'jelly-draft',
    )
    expect(
      adapter.mock.calls.filter(
        ([config]) => config.method === 'get' && config.url.endsWith('-config'),
      ),
    ).toHaveLength(2)
    await tab('飞牛影视')
    expect(wrapper.find('[aria-label="飞牛影视运行状态"]').exists()).toBe(true)
    expect(wrapper.findAllComponents(MediaServerSettings)).toHaveLength(2)
  })

  it('隐藏期间保存正常收尾，保留应用警告和待重启，回读失败独立显示，原值可重试', async () => {
    const { panel, tab, saveReply, adapter } = await setup()
    const pending = createDeferred<APIResponse<unknown>>()
    saveReply.mockReturnValueOnce(pending.promise)
    await act(panel('emby'), '保存设置')
    await tab('Jellyfin')
    await panel('jellyfin').get('input[aria-label="Jellyfin API Key"]').setValue('independent')
    // Fail only the committed save's readback, without touching the other panel.
    adapter.mockRejectedValueOnce(new Error('read unavailable'))
    pending.resolve({
      status: 200,
      message: '配置已保存',
      data: { restart_required: false },
      warnings: ['代理未应用，请重新保存'],
    })
    await flushPromises()
    await tab('Emby')
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const [warningCall] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(warningCall).toMatchObject({ title: '配置已保存，尚未完全生效', duration: 0 })
    expect(warningCall.message).toContain('代理未应用，请重新保存')
    expect(notifications.error).toHaveBeenCalledTimes(1)
    const [errorCall] = notifications.error.mock.calls[0] as NotificationSpyCall
    expect(errorCall).toMatchObject({ duration: 0 })
    expect(errorCall.title).toContain('已保存，但刷新失败')
    const warningHandle = notifications.warning.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const errorHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    expect(warningHandle.close).not.toHaveBeenCalled()
    const save = panel('emby')
      .findAll('button')
      .find((item) => item.text() === '保存设置')!
    expect(save.attributes('disabled')).toBeUndefined()
    await act(panel('emby'), '保存设置')
    expect(saveReply).toHaveBeenCalledTimes(2)
    expect(warningHandle.close).toHaveBeenCalledTimes(1)
    expect(errorHandle.close).toHaveBeenCalledTimes(1)
    expect(notifications.success).toHaveBeenCalledTimes(1)
    expect((notifications.success.mock.calls[0] as NotificationSpyCall)[0].title).toBe('保存成功')
    await tab('Jellyfin')
    expect(panel('jellyfin').get('input[aria-label="Jellyfin API Key"]').element).toHaveProperty(
      'value',
      'independent',
    )
  })

  it('迟到的同步状态错误与保存应用警告和回读错误分别展示，恢复只清状态错误', async () => {
    const { panel, tab, saveReply, statusReply, adapter } = await setup()
    const emby = panel('emby')
    const saved = createDeferred<APIResponse<unknown>>()
    const status = createDeferred<void>()
    saveReply.mockReturnValueOnce(saved.promise)
    statusReply.mockImplementationOnce(async () => {
      await status.promise
      throw new axios.AxiosError('private-status-key', 'ERR_NETWORK')
    })
    await act(emby, '保存设置')
    adapter.mockRejectedValueOnce(new axios.AxiosError('private-readback-key', 'ERR_NETWORK'))
    saved.resolve({
      status: 200,
      message: '配置已保存',
      data: { restart_required: false },
      warnings: ['代理未应用，请重新保存'],
    })
    await flushPromises()
    expect(statusReply).toHaveBeenCalledTimes(2)
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    expect((notifications.warning.mock.calls[0] as NotificationSpyCall)[0].message).toContain(
      '代理未应用，请重新保存',
    )
    const save = emby.findAll('button').find((item) => item.text() === '保存设置')!
    expect(save.attributes('disabled')).toBeUndefined()

    status.resolve()
    await flushPromises()
    const [saveCall] = notifications.warning.mock.calls[0] as NotificationSpyCall
    const [readbackCall] = notifications.error.mock.calls[0] as NotificationSpyCall
    const warningHandle = notifications.warning.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    const readbackHandle = notifications.error.mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }
    expect(saveCall.title).toContain('配置已保存，尚未完全生效')
    expect(saveCall.message).toContain('代理未应用，请重新保存')
    expect(readbackCall.title).toContain('配置已保存，但刷新失败')
    expect(warningHandle.close).not.toHaveBeenCalled()
    const sync = emby.getComponent(MediaSyncStatus)
    expect(sync.get('[role="alert"]').text()).toContain('查询 Emby 同步状态失败')
    expect(sync.get('[role="alert"]').text()).toContain('无法获取服务器响应')
    expect(emby.text()).not.toContain('private-')
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private-')

    await tab('Jellyfin')
    await tab('Emby')
    expect(sync.find('[role="alert"]').exists()).toBe(false)
    expect(warningHandle.close).not.toHaveBeenCalled()
    expect(readbackHandle.close).not.toHaveBeenCalled()
  })

  it('服务端新默认关闭，显式启用与关闭分别提交，禁用保留连接和分项设置', async () => {
    const { panel, tab, configs, adapter } = await setup('#jellyfin', false)
    const jelly = panel('jellyfin')
    expect(jelly.get('input[aria-label="启用 Jellyfin"]').element).toHaveProperty('checked', false)
    expect(jelly.get('input[aria-label="发送媒体通知"]').element).toHaveProperty('checked', false)
    await jelly.get('input[aria-label="Jellyfin 服务器地址"]').setValue('http://jellyfin:8096/base')
    await jelly.get('input[aria-label="Jellyfin API Key"]').setValue('jelly-key')
    await jelly.get('input[aria-label="启用 Jellyfin"]').setValue(true)
    await jelly.get('input[aria-label="发送媒体通知"]').setValue(true)
    await act(jelly, '保存设置')
    expect(configs.jellyfin).toMatchObject({
      enabled: true,
      enable_media_notification: 1,
      jellyfin_url: 'http://jellyfin:8096/base',
      jellyfin_api_key: 'jelly-key',
    })
    expect(configs.jellyfin).not.toHaveProperty('emby_url')
    expect(configs.jellyfin).not.toHaveProperty('path_mappings')
    await jelly.get('input[aria-label="启用 Jellyfin"]').setValue(false)
    await jelly.get('input[aria-label="发送媒体通知"]').setValue(false)
    await act(jelly, '保存设置')
    expect(configs.jellyfin).toMatchObject({
      enabled: false,
      enable_media_notification: 0,
      jellyfin_api_key: 'jelly-key',
      sync_enabled: 1,
    })
    expect(
      jelly
        .findAll('button')
        .find((item) => item.text() === '提取媒体信息')!
        .attributes('disabled'),
    ).toBeDefined()
    await tab('Emby')
    expect(panel('emby').get('input[aria-label="Emby API Key"]').element).toHaveProperty(
      'value',
      '',
    )
    expect(adapter.mock.calls.every(([config]) => !/proxy|capabilit|probe/.test(config.url))).toBe(
      true,
    )
  })

  it('产品错配按服务端原因反馈，未知产品不加客户端门禁，操作使用已保存配置', async () => {
    const { panel, saveReply, adapter } = await setup()
    await panel('emby').get('input[aria-label="Emby 服务器地址"]').setValue('http://unsaved:8096')
    saveReply.mockResolvedValueOnce({
      status: 500,
      message: '连接的是 Jellyfin，请手动调整服务器配置',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await act(panel('emby'), '提取媒体信息')
    expect(notifications.error).toHaveBeenCalledTimes(1)
    expect((notifications.error.mock.calls[0] as NotificationSpyCall)[0].message).toContain(
      '请手动调整服务器配置',
    )
    expect(adapter.mock.calls.at(-1)?.[0].data).toBeUndefined()
    const message = '服务器受理测试媒体提取'
    const warning = '测试媒体提取尚待完成'
    saveReply.mockResolvedValueOnce({ status: 202, data: null, message, warnings: [warning] })
    await act(panel('emby'), '提取媒体信息')
    expect(notifications.warning).toHaveBeenCalledTimes(1)
    const [warningCall] = notifications.warning.mock.calls[0] as NotificationSpyCall
    expect(warningCall.message).toContain(message)
    expect(warningCall.message).toContain(warning)
    expect(warningCall.duration).toBe(0)
    expect(panel('emby').get('input[aria-label="Emby 服务器地址"]').element).toHaveProperty(
      'value',
      'http://unsaved:8096',
    )
  })

  it('通知链接绑定本端，页面卸载后复制结果不弹出迟到提示', async () => {
    const { panel, wrapper } = await setup('#jellyfin')
    const pending = createDeferred<boolean>()
    vi.mocked(copyText).mockReturnValueOnce(pending.promise)
    const success = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    await panel('jellyfin').get('button[aria-label="复制通知链接"]').trigger('click')
    await flushPromises()
    expect(copyText).toHaveBeenCalledWith(`${window.location.origin}/jellyfin/webhook`)
    wrapper.unmount()
    pending.resolve(true)
    await flushPromises()
    expect(success).not.toHaveBeenCalled()
  })

  it('深链与无效 hash 正确定位，状态显示模式/格式化时间并隐藏内部错误', async () => {
    const { router, wrapper } = await setup('#unknown')
    expect(wrapper.get('.el-segmented__item.is-selected').text()).toBe('Emby')
    await router.replace('/settings/media-library#jellyfin')
    await flushPromises()
    expect(wrapper.get('.el-segmented__item.is-selected').text()).toBe('Jellyfin')
    const sync = mount(MediaSyncStatus, {
      props: {
        productName: 'Jellyfin',
        starting: false,
        disabled: false,
        syncInfo: {
          is_running: true,
          sync_mode: 'refresh_library',
          last_sync_time: 1700000000,
          last_success_sync_mode: 'incremental',
          last_error: 'GET http://secret?api_key=private-key failed',
        },
        isSyncRunning: true,
      },
    })
    expect(sync.text()).toContain('刷新 Jellyfin 媒体库')
    expect(sync.text()).toContain('增量同步 Jellyfin 条目')
    expect(sync.text()).not.toContain('1700000000')
    expect(sync.text()).not.toContain('private-key')
    expect(sync.get('button').attributes('disabled')).toBeDefined()
  })

  it('Webhook 配置分区采用静态卡片容器，不启用 hover 阴影过渡', async () => {
    const { panel } = await setup('#emby')
    const webhookCard = panel('emby').get('.webhook-section .qms-card')
    expect(webhookCard.classes()).not.toContain('is-hover-shadow')
    expect(
      panel('emby')
        .findAllComponents({ name: 'ElCard' })
        .every((card) => card.props('shadow') !== 'hover'),
    ).toBe(true)
  })

  it('API Key 输入框使用密码遮掩与可见切换，通知链接复用 CopyTextButton', async () => {
    const { panel } = await setup('#emby')
    const emby = panel('emby')
    const apiKeyInput = emby.get('input[aria-label="Emby API Key"]')
    expect(apiKeyInput.attributes('type')).toBe('password')

    vi.mocked(copyText).mockResolvedValueOnce(true)
    const success = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const copyComp = emby.findComponent(CopyTextButton)
    expect(copyComp.exists()).toBe(true)
    expect(copyComp.props('text')).toBe(`${window.location.origin}/emby/webhook`)
    await emby.get('button[aria-label="复制通知链接"]').trigger('click')
    await flushPromises()
    expect(success).toHaveBeenCalledWith('Webhook 链接已复制到剪贴板')
    expect(copyComp.get('button').classes()).toContain('is-icon-only')
    expect(copyComp.get('button').classes()).toContain('is-copied')
    expect(copyComp.get('button').attributes('title')).toBe('复制通知链接')
    expect(copyComp.get('button').attributes('aria-label')).toBe('复制通知链接')
  })
})
