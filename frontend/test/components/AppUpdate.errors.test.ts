import axios, { CanceledError } from 'axios'
import { createMemoryHistory, createRouter } from 'vue-router'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage, ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppUpdate from '@/views/settings/AppUpdate.vue'
import {
  resetUpdateBadgeState,
  syncUpdateStatusFromExternal,
  useUpdateBadgeState,
} from '@/composables/useUpdateBadge'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { closeSettingsNotification } from '@/utils/settingsFeedback'
import type { APIResponse } from '@/api/types'
import type { UpdateChannelStatus, UpdateSettings, UpdateStatusSummary } from '@/api/update'

const defaultChannelStatus: UpdateChannelStatus = {
  mode: 'direct',
  label: 'GitHub 直连',
  mirror_url: '',
  proxy_configured: false,
}

const defaultStatusSummary: UpdateStatusSummary = {
  auto_check_enabled: true,
  has_update: true,
  latest_version: 'v1.2.3',
  current_version: 'v1.0.0',
  is_prerelease_current: false,
  checked_at: 1700000000000,
  online_update_supported: true,
  auto_update_eligible: true,
}

const defaultUpdateSettings: UpdateSettings = {
  auto_check_update: true,
  auto_update: false,
  update_check_cron: '0 5 * * *',
  online_update_supported: true,
  is_prerelease_current: false,
  auto_update_eligible: true,
}

const setup = async (
  platformError?: unknown,
  fnos = false,
  progressStatus = 'downloading',
  channelStatus:
    UpdateChannelStatus | ((running: boolean) => UpdateChannelStatus) = defaultChannelStatus,
  withRouter = false,
) => {
  const reply = vi
    .fn<() => Promise<APIResponse<unknown>>>()
    .mockResolvedValue({ status: 200, message: '', data: null })
  let running = false
  const adapter = vi.fn(async (config) => {
    let data: unknown
    if (config.method === 'post') {
      data = await reply()
      if (config.url.endsWith('/to-version') && (data as APIResponse<unknown>).status === 200)
        running = true
    } else if (config.url.endsWith('/version')) {
      data = {
        status: 200,
        data: { version: 'v1.0.0', date: '', isWindows: false, isRelease: true },
      }
    } else if (config.url.endsWith('/is-fn-os')) {
      if (platformError) throw platformError
      data = { status: 200, data: fnos }
    } else if (config.url.endsWith('/update/channel')) {
      data = {
        status: 200,
        data: typeof channelStatus === 'function' ? channelStatus(running) : channelStatus,
      }
    } else if (config.url.endsWith('/update/status')) {
      data = { status: 200, data: defaultStatusSummary }
    } else if (config.url.endsWith('/setting/update')) {
      data = { status: 200, data: defaultUpdateSettings }
    } else if (config.url.includes('/setting/cron')) {
      data = { status: 200, data: ['2026-12-16 05:00:00'] }
    } else if (config.url.includes('/update/last')) {
      data = {
        status: 200,
        data: [
          {
            version: 'v1.2.3',
            date: '',
            note: 'Release',
            url: 'https://example.test/update.zip',
            has_update: true,
          },
        ],
      }
    } else {
      data = running
        ? {
            status: 200,
            data: { status: progressStatus, progress: 10, total_size: 100, downloaded: 10 },
          }
        : { status: 200, data: { status: 'idle', progress: 0, total_size: 0, downloaded: 0 } }
    }
    return {
      config,
      status: (data as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data,
    }
  })
  const router = withRouter
    ? createRouter({
        history: createMemoryHistory(),
        routes: [
          { path: '/update', component: { template: '<div />' } },
          { path: '/settings/operations', component: { template: '<div />' } },
        ],
      })
    : undefined
  if (router) {
    await router.push('/update')
    await router.isReady()
  }
  const wrapper = mount(AppUpdate, {
    global: {
      plugins: router ? [router] : [],
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: { PageHeader: true },
    },
  })
  await flushPromises()
  const click = async (label: string) => {
    const button = wrapper.findAll('button').find((button) => button.text().trim() === label)
    expect(button, label).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  return { wrapper, reply, adapter, click, router }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  resetUpdateBadgeState()
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
  Object.defineProperty(document, 'hidden', { configurable: true, value: false })
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  resetUpdateBadgeState()
  vi.clearAllTimers()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('更新页面请求反馈', () => {
  it.each([false, true])('取消已受理使用服务端反馈，警告=%s 不报告完全成功', async (warn) => {
    const { wrapper, reply, click } = await setup()
    await click('在线更新')
    const message = '服务器确认取消测试更新任务'
    const warning = '测试更新取消需要人工确认'
    reply.mockResolvedValueOnce({
      status: 200,
      data: null,
      message,
      warnings: warn ? [warning] : [],
    })
    await click('取消下载')
    expect(wrapper.find('.update-progress').exists()).toBe(false)
    if (warn) {
      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(`${message}；${warning}`)
      expect(ElMessage.success).not.toHaveBeenCalled()
    } else expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith(message)
  })

  it('初始化无更新任务保持静默，启动业务失败不开始进度轮询', async () => {
    const { wrapper, reply, adapter, click } = await setup()
    expect(ElMessage.error).not.toHaveBeenCalled()
    reply.mockResolvedValueOnce({
      status: 500,
      message: '更新操作失败，请稍后重试',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    adapter.mockClear()
    await click('在线更新')
    await vi.advanceTimersByTimeAsync(2500)
    expect(adapter.mock.calls).toHaveLength(1)
    expect(wrapper.find('.update-progress').exists()).toBe(false)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('更新操作失败，请稍后重试')
    expect(wrapper.text()).toContain('v1.2.3')
  })

  it('取消业务失败保留运行进度与取消按钮，手动下载保持原链接', async () => {
    const { wrapper, reply, click } = await setup()
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    await click('手动下载')
    expect(open).toHaveBeenCalledWith(
      'https://example.test/update.zip',
      '_blank',
      'noopener,noreferrer',
    )
    await click('在线更新')
    reply.mockResolvedValueOnce({
      status: 500,
      message: '更新操作失败，请稍后重试',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await click('取消下载')
    expect(wrapper.get('.update-progress').text()).toContain('下载中')
    expect(wrapper.get('.update-progress').text()).toContain('取消')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('更新操作失败，请稍后重试')
  })

  it('进入安装阶段后不再提供取消', async () => {
    const { wrapper, click } = await setup(undefined, false, 'install')
    await click('在线更新')
    expect(wrapper.get('.update-progress').text()).toContain('安装中')
    expect(wrapper.get('.update-progress').text()).not.toContain('取消')
  })

  it.each([
    ['在线更新', '当前运行方式不支持在线更新，请手动下载安装'],
    ['在线更新', '安装目录不可写，无法在线更新，请手动下载安装'],
    ['在线更新', '该版本未发布校验文件，无法在线更新，请手动下载安装'],
    ['取消下载', '正在安装更新，无法取消'],
  ])('%s被拒绝时展示后端说明：%s', async (action, message) => {
    const { reply, click } = await setup()
    if (action === '取消下载') await click('在线更新')
    reply.mockResolvedValueOnce({
      status: 500,
      message,
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await click(action)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(message)
  })

  it.each(['business', 'cancel', 'handled'])(
    '飞牛环境检测 %s 保持静默且保留平台回退',
    async (kind) => {
      const error =
        kind === 'cancel'
          ? new CanceledError()
          : new HttpResponseError({
              status: kind === 'handled' ? 401 : 500,
              data: {
                status: kind === 'handled' ? 401 : 500,
                message: '更新操作失败，请稍后重试',
                data: null,
                error_code: 'TEST_REQUEST_FAILED',
                instance: '/request-errors/ComponentTestFailure0001',
              },
            })
      if (kind === 'handled') markAuthInvalidationHandled(error)
      const { wrapper } = await setup(error)
      expect(wrapper.text()).toContain('可用版本')
      expect(ElMessage.error).not.toHaveBeenCalled()
      if (kind === 'business') expect(console.error).toHaveBeenCalledOnce()
      else expect(console.error).not.toHaveBeenCalled()
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
    },
  )

  it('原生 fnOS 显示应用中心和手动 FPK 更新说明，保持在线安装关闭', async () => {
    const { wrapper, adapter } = await setup(undefined, true)
    expect(wrapper.text()).toContain('请在飞牛应用中心更新 QMediaSync')
    expect(wrapper.text()).toContain('手动安装的版本，请按发布说明下载对应的 FPK 更新')
    expect(wrapper.text()).not.toContain('可用版本')
    expect(wrapper.findAll('button').some((button) => button.text() === '在线更新')).toBe(false)
    expect(adapter.mock.calls.some(([config]) => config.url.endsWith('/to-version'))).toBe(false)
  })

  it('版本列表刷新时按版本号保持用户已展开的折叠项，不重置回首项', async () => {
    let releases = [
      { version: 'v1.2.3', date: '', note: 'Release 1.2.3', url: 'https://example.test/123.zip' },
      { version: 'v1.2.2', date: '', note: 'Release 1.2.2', url: 'https://example.test/122.zip' },
    ]
    const adapter = vi.fn(async (config) => {
      let data: unknown
      if (config.url.endsWith('/version')) {
        data = {
          status: 200,
          data: { version: 'v1.0.0', date: '', isWindows: false, isRelease: true },
        }
      } else if (config.url.endsWith('/is-fn-os')) {
        data = { status: 200, data: false }
      } else if (config.url.endsWith('/update/channel')) {
        data = { status: 200, data: defaultChannelStatus }
      } else if (config.url.endsWith('/update/status')) {
        data = { status: 200, data: defaultStatusSummary }
      } else if (config.url.endsWith('/setting/update')) {
        data = { status: 200, data: defaultUpdateSettings }
      } else if (config.url.includes('/setting/cron')) {
        data = { status: 200, data: ['2026-12-16 05:00:00'] }
      } else if (config.url.includes('/update/last')) {
        data = { status: 200, data: releases }
      } else {
        data = { status: 200, data: { status: 'idle', progress: 0, total_size: 0, downloaded: 0 } }
      }
      return { config, status: 200, statusText: 'OK', headers: {}, data }
    })

    const wrapper = mount(AppUpdate, {
      global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
    })
    await flushPromises()

    const activeVersions = () =>
      wrapper
        .findAll('.el-collapse-item.is-active')
        .map((item) => item.find('.el-collapse-item__header').text())

    // 首次加载默认展开首个版本
    expect(activeVersions().some((text) => text.includes('v1.2.3'))).toBe(true)

    // 用户收起 v1.2.3 并展开 v1.2.2
    const headers = wrapper.findAll('.el-collapse-item__header')
    await headers[0]!.trigger('click')
    await headers[1]!.trigger('click')
    await flushPromises()
    expect(activeVersions().some((text) => text.includes('v1.2.2'))).toBe(true)
    expect(activeVersions().some((text) => text.includes('v1.2.3'))).toBe(false)

    // 刷新列表并前置插入新版本 v1.2.4，用户选中的 v1.2.2 仍保持展开
    releases = [
      { version: 'v1.2.4', date: '', note: 'Release 1.2.4', url: 'https://example.test/124.zip' },
      ...releases,
    ]
    const refreshButton = wrapper.findAll('button').find((btn) => btn.text().trim() === '检查更新')
    expect(refreshButton).toBeDefined()
    await refreshButton!.trigger('click')
    await flushPromises()

    expect(activeVersions().some((text) => text.includes('v1.2.2'))).toBe(true)
    expect(activeVersions().some((text) => text.includes('v1.2.4'))).toBe(false)
  })

  it('仅保留 GitHub 更新渠道并展示顶部更新通道横幅，支持跳转至网络代理设置', async () => {
    const { wrapper, click, router } = await setup(
      undefined,
      false,
      'downloading',
      {
        mode: 'custom_mirror',
        label: '自定义加速镜像',
        mirror_url: 'https://mirror.example.com',
        proxy_configured: false,
      },
      true,
    )
    expect(wrapper.find('.el-segmented').exists()).toBe(false)
    const banner = wrapper.get('[aria-label="当前下载通道"]')
    expect(banner.text()).toContain('自定义加速镜像')
    expect(banner.text()).toContain('https://mirror.example.com')

    await click('前往网络代理调整')
    expect(router!.currentRoute.value.fullPath).toBe('/settings/operations#network')
  })

  it('启动请求在途隐藏取消按钮，取消请求在途锁定按钮并拦截重复点击', async () => {
    const { wrapper, reply, adapter } = await setup()
    let resolveStart!: (value: APIResponse<unknown>) => void
    let resolveCancel!: (value: APIResponse<unknown>) => void
    reply
      .mockReturnValueOnce(
        new Promise((resolve) => {
          resolveStart = resolve
        }),
      )
      .mockReturnValueOnce(
        new Promise((resolve) => {
          resolveCancel = resolve
        }),
      )

    const startBtn = wrapper.findAll('button').find((button) => button.text() === '在线更新')!
    await startBtn.trigger('click')
    await flushPromises()
    expect(wrapper.find('.update-progress').exists()).toBe(true)
    expect(wrapper.findAll('button').some((button) => button.text() === '取消下载')).toBe(false)

    resolveStart({ status: 200, message: '', data: null })
    await flushPromises()
    const cancelBtn = () =>
      wrapper.findAll('button').find((button) => button.text() === '取消下载')!
    expect(cancelBtn()).toBeDefined()
    expect(cancelBtn().attributes('disabled')).toBeUndefined()

    await cancelBtn().trigger('click')
    await flushPromises()
    expect(cancelBtn().classes()).toContain('is-loading')
    expect(cancelBtn().attributes('disabled')).toBeDefined()
    await cancelBtn().trigger('click')
    await flushPromises()
    expect(adapter.mock.calls.filter(([c]) => c.url.endsWith('/cancel'))).toHaveLength(1)

    resolveCancel({ status: 200, message: '已取消', data: null })
    await flushPromises()
    expect(wrapper.find('.update-progress').exists()).toBe(false)
  })

  it('版本和可用更新列表首次加载中不闪烁空态，加载结束后空列表才展示 el-empty', async () => {
    let resolveVersion!: (value: unknown) => void
    let resolveUpdates!: (value: unknown) => void
    const adapter = vi.fn(async (config) => {
      if (config.url.endsWith('/version')) {
        const data = await new Promise((resolve) => {
          resolveVersion = resolve
        })
        return { config, status: 200, statusText: 'OK', headers: {}, data }
      }
      if (config.url.endsWith('/is-fn-os')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: false },
        }
      }
      if (config.url.endsWith('/update/channel')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultChannelStatus },
        }
      }
      if (config.url.endsWith('/update/status')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultStatusSummary },
        }
      }
      if (config.url.endsWith('/setting/update')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultUpdateSettings },
        }
      }
      if (config.url.includes('/setting/cron')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: ['2026-12-16 05:00:00'] },
        }
      }
      if (config.url.includes('/update/last')) {
        const data = await new Promise((resolve) => {
          resolveUpdates = resolve
        })
        return { config, status: 200, statusText: 'OK', headers: {}, data }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: { status: 'idle', progress: 0, total_size: 0, downloaded: 0 } },
      }
    })

    const wrapper = mount(AppUpdate, {
      global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
    })
    await flushPromises()

    expect(wrapper.find('.el-empty').exists()).toBe(false)

    resolveVersion({ status: 200, data: null })
    resolveUpdates({ status: 200, data: [] })
    await flushPromises()

    expect(wrapper.findAll('.el-empty')).toHaveLength(2)
  })

  it('更新设置支持联动禁用、保存提交，并在测试版面对同基线正式版时不误报发现新版本', async () => {
    vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
    let savedPayload: unknown
    const adapter = vi.fn(async (config) => {
      if (config.method === 'post' && config.url.endsWith('/setting/update')) {
        savedPayload = JSON.parse(String(config.data))
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: {
            status: 200,
            message: '更新设置已保存',
            data: {
              ...defaultUpdateSettings,
              ...(savedPayload as Record<string, unknown>),
              is_prerelease_current: true,
              auto_update_eligible: false,
            },
          },
        }
      }
      let data: unknown
      if (config.url.endsWith('/version')) {
        data = {
          status: 200,
          data: {
            version: '0.15.21-beta.20261207010815.g7730964',
            date: '',
            isWindows: false,
            isRelease: false,
          },
        }
      } else if (config.url.endsWith('/is-fn-os')) {
        data = { status: 200, data: false }
      } else if (config.url.endsWith('/update/channel')) {
        data = { status: 200, data: defaultChannelStatus }
      } else if (config.url.endsWith('/update/status')) {
        data = {
          status: 200,
          data: {
            ...defaultStatusSummary,
            has_update: false,
            latest_version: 'v0.15.21',
            current_version: '0.15.21-beta.20261207010815.g7730964',
            is_prerelease_current: true,
            auto_update_eligible: false,
          },
        }
      } else if (config.url.endsWith('/setting/update')) {
        data = {
          status: 200,
          data: {
            ...defaultUpdateSettings,
            is_prerelease_current: true,
            auto_update_eligible: false,
          },
        }
      } else if (config.url.includes('/setting/cron')) {
        data = { status: 200, data: ['2026-12-16 05:00:00'] }
      } else if (config.url.includes('/update/last')) {
        data = {
          status: 200,
          data: [
            {
              version: 'v0.15.21',
              date: '',
              note: 'Stable',
              url: 'https://example.test/v0.15.21.zip',
              latest: true,
              current: false,
              has_update: false,
            },
          ],
        }
      } else {
        data = { status: 200, data: { status: 'idle', progress: 0, total_size: 0, downloaded: 0 } }
      }
      return { config, status: 200, statusText: 'OK', headers: {}, data }
    })

    const wrapper = mount(AppUpdate, {
      global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('测试版')
    expect(wrapper.text()).not.toContain('发现新版本')

    // 更新设置位于可用版本下方且默认收起，折叠标题展示策略摘要
    const updateSectionEl = wrapper.get('.update-section').element
    const settingsSectionEl = wrapper.get('.update-settings-section').element
    expect(
      Boolean(
        updateSectionEl.compareDocumentPosition(settingsSectionEl) &
        Node.DOCUMENT_POSITION_FOLLOWING,
      ),
    ).toBe(true)
    expect(wrapper.find('.update-settings-collapse .el-collapse-item.is-active').exists()).toBe(
      false,
    )
    expect(wrapper.get('.update-settings-collapse .el-collapse-item__header').text()).toContain(
      '自动检查：已开启（0 5 * * *）· 自动更新：已关闭',
    )

    // 展开更新设置后再调整并保存
    await wrapper.get('.update-settings-collapse .el-collapse-item__header').trigger('click')
    await flushPromises()
    expect(wrapper.find('.update-settings-collapse .el-collapse-item.is-active').exists()).toBe(
      true,
    )

    const autoCheckSwitch = wrapper.get('[aria-label="自动检查更新"]')
    const autoUpdateSwitch = wrapper.get('[aria-label="自动更新"]')
    await autoUpdateSwitch.trigger('click')
    await flushPromises()

    const cronInput = wrapper.get('.qms-cron-preview input')
    await cronInput.setValue(' 30 6 * * * ')
    const saveBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '保存更新设置')!
    await saveBtn.trigger('click')
    await flushPromises()
    expect(savedPayload).toEqual({
      auto_check_update: true,
      auto_update: true,
      update_check_cron: '30 6 * * *',
    })

    // 关闭自动检查更新应联动禁用并关闭自动更新；即使 Cron 框为空或已改坏仍允许保存关闭
    await cronInput.setValue('   ')
    await autoCheckSwitch.trigger('click')
    await flushPromises()
    expect(autoUpdateSwitch.attributes('disabled')).toBeDefined()
    await saveBtn.trigger('click')
    await flushPromises()
    expect(savedPayload).toEqual({
      auto_check_update: false,
      auto_update: false,
    })
  })

  it('飞牛环境确认前不闪现更新区块且确认后不请求更新设置、通道、状态、列表与进度接口', async () => {
    let resolveFnOS!: (val: boolean) => void
    const requestedUrls: string[] = []
    const adapter = vi.fn(async (config) => {
      requestedUrls.push(config.url)
      if (config.url.endsWith('/is-fn-os')) {
        const fnos = await new Promise<boolean>((resolve) => {
          resolveFnOS = resolve
        })
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: fnos },
        }
      }
      if (config.url.endsWith('/version')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: {
            status: 200,
            data: { version: 'v1.0.0', date: '', isWindows: false, isRelease: true },
          },
        }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: { status: 'idle', progress: 0, total_size: 0, downloaded: 0 } },
      }
    })

    const wrapper = mount(AppUpdate, {
      global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
    })
    await flushPromises()

    // 检测完成前不得闪现设置卡片、通道条、检查更新按钮与可用版本区
    expect(wrapper.find('.update-settings-section').exists()).toBe(false)
    expect(wrapper.find('.update-channel-banner').exists()).toBe(false)
    expect(wrapper.find('.current-version-actions').exists()).toBe(false)
    expect(wrapper.find('.update-section').exists()).toBe(false)

    resolveFnOS(true)
    await flushPromises()

    expect(wrapper.find('.update-settings-section').exists()).toBe(false)
    expect(wrapper.find('.update-channel-banner').exists()).toBe(false)
    expect(wrapper.find('.current-version-actions').exists()).toBe(false)
    expect(wrapper.find('.fnos-tip').exists()).toBe(true)
    expect(requestedUrls.some((url) => url.endsWith('/setting/update'))).toBe(false)
    expect(requestedUrls.some((url) => url.endsWith('/update/channel'))).toBe(false)
    expect(requestedUrls.some((url) => url.endsWith('/update/status'))).toBe(false)
    expect(requestedUrls.some((url) => url.includes('/update/last'))).toBe(false)
    expect(requestedUrls.some((url) => url.includes('/update/progress'))).toBe(false)
  })

  it('更新页面迟到的 /update/status 响应不得覆盖期间到达的更新状态', async () => {
    let resolvePageStatus!: () => void
    const adapter = vi.fn(async (config) => {
      if (config.url.endsWith('/update/status')) {
        await new Promise<void>((resolve) => {
          resolvePageStatus = resolve
        })
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: {
            status: 200,
            data: {
              ...defaultStatusSummary,
              has_update: false,
              latest_version: 'v1.0.0',
              checked_at: 1700000000000,
            },
          },
        }
      }
      if (config.url.endsWith('/is-fn-os')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: false },
        }
      }
      if (config.url.endsWith('/version')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: {
            status: 200,
            data: { version: 'v1.0.0', date: '', isWindows: false, isRelease: true },
          },
        }
      }
      if (config.url.endsWith('/update/channel')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultChannelStatus },
        }
      }
      if (config.url.endsWith('/setting/update')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultUpdateSettings },
        }
      }
      if (config.url.includes('/setting/cron')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: ['2026-12-16 05:00:00'] },
        }
      }
      if (config.url.includes('/update/last')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: [] },
        }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: { status: 'idle', progress: 0, total_size: 0, downloaded: 0 } },
      }
    })

    mount(AppUpdate, {
      global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
    })
    await flushPromises()

    // 页面 /update/status 在途期间，SSE 推送较新状态
    syncUpdateStatusFromExternal({
      ...defaultStatusSummary,
      has_update: true,
      latest_version: 'v1.9.9',
      checked_at: 1700000099000,
    })
    await flushPromises()

    // 较早发出的页面 HTTP 响应返回，不得回写覆盖为旧状态
    resolvePageStatus()
    await flushPromises()
    const { updateStatus, hasUpdateBadge } = useUpdateBadgeState()
    expect(hasUpdateBadge.value).toBe(true)
    expect(updateStatus.value?.latest_version).toBe('v1.9.9')
    expect(updateStatus.value?.checked_at).toBe(1700000099000)
  })

  it('更新设置首次加载失败时禁用保存并提供重试加载', async () => {
    let settingsFail = true
    const adapter = vi.fn(async (config) => {
      if (config.url.endsWith('/setting/update')) {
        if (settingsFail) {
          return {
            config,
            status: 500,
            statusText: 'Error',
            headers: {},
            data: { status: 500, message: '读取设置失败', data: null },
          }
        }
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultUpdateSettings },
        }
      }
      if (config.url.includes('/setting/cron')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: ['2026-12-16 05:00:00'] },
        }
      }
      if (config.url.endsWith('/version')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: {
            status: 200,
            data: { version: 'v1.0.0', date: '', isWindows: false, isRelease: true },
          },
        }
      }
      if (config.url.endsWith('/is-fn-os')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: false },
        }
      }
      if (config.url.endsWith('/update/channel')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultChannelStatus },
        }
      }
      if (config.url.endsWith('/update/status')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: defaultStatusSummary },
        }
      }
      if (config.url.includes('/update/last')) {
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: [] },
        }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: { status: 'idle', progress: 0, total_size: 0, downloaded: 0 } },
      }
    })

    const wrapper = mount(AppUpdate, {
      global: { provide: { [httpKey]: axios.create({ adapter }) }, stubs: { PageHeader: true } },
    })
    await flushPromises()

    // 首次加载失败时自动展开更新设置面板以便展示错误与重试按钮
    expect(wrapper.find('.update-settings-collapse .el-collapse-item.is-active').exists()).toBe(
      true,
    )
    const saveBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '保存更新设置')!
    expect(saveBtn.attributes('disabled')).toBeDefined()
    const retryBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '重试加载')!
    expect(retryBtn).toBeDefined()

    settingsFail = false
    await retryBtn.trigger('click')
    await flushPromises()
    expect(saveBtn.attributes('disabled')).toBeUndefined()
  })

  it('下载首次收到数据时刷新一次通道标签，后续进度轮询不重复请求', async () => {
    const { wrapper, adapter, click } = await setup(undefined, false, 'downloading', (running) =>
      running
        ? {
            mode: 'builtin_mirror',
            label: '内置加速节点',
            mirror_url: 'https://gh-proxy.968899.xyz',
            proxy_configured: false,
          }
        : defaultChannelStatus,
    )
    const countChannelReads = () =>
      adapter.mock.calls.filter(([cfg]) => cfg.url.endsWith('/update/channel')).length
    expect(countChannelReads()).toBe(1)

    await click('在线更新')
    expect(countChannelReads()).toBe(2)
    expect(wrapper.get('[aria-label="当前下载通道"]').text()).toContain('内置加速节点')

    // 后续多次进度轮询不得重复刷新通道。
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(countChannelReads()).toBe(2)
  })
})
