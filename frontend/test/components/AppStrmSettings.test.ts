// @vitest-environment happy-dom
import axios, { AxiosError } from 'axios'
import {
  DOMWrapper,
  enableAutoUnmount,
  flushPromises,
  mount,
  type VueWrapper,
} from '@vue/test-utils'
import { ElFormItem, ElMessage, ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppStrmSettings from '@/views/sync/AppStrmSettings.vue'
import AppSyncDirectoryForm from '@/views/sync/AppSyncDirectoryForm.vue'
import type { PlaybackSettings, StrmDefaultsSettings } from '@/api/systemSettings'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { LONG_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'

vi.mock('vue-router', () => ({
  useRoute: () => ({ params: { id: '12' } }),
  useRouter: () => ({ replace: vi.fn(), back: vi.fn(), push: vi.fn() }),
}))

type Page = 'global' | 'directory'
const listFields = ['video_ext', 'meta_ext', 'exclude_name', 'exclude_name_regex'] as const
type StrmLists = Record<`${(typeof listFields)[number]}_arr`, string[]>

const baseDefaults: StrmDefaultsSettings = {
  video_ext_arr: ['.mkv'],
  min_video_size_bytes: 0,
  meta_ext_arr: ['.nfo'],
  cron: '0 * * * *',
  strm_base_url: 'http://qms.local',
  upload_meta: 0,
  download_meta: 0,
  delete_dir: 0,
  local_proxy: 0,
  exclude_name_arr: [],
  exclude_name_regex_arr: [],
  add_path: 3,
  check_meta_mtime: 0,
}

const basePlayback: PlaybackSettings = {
  local_proxy: 0,
  multi_playback_enabled: 0,
  strm_preload_enabled: 0,
  url_validity_check_enabled: 1,
  url_validity_check_timeout_seconds: 3,
}

const originalWidth = window.innerWidth
const wrappers: VueWrapper[] = []

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() }))
})
afterEach(() => {
  closeSettingsNotification()
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  window.innerWidth = originalWidth
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

function formItemByProp(wrapper: VueWrapper, field: string) {
  const item = wrapper.findAllComponents(ElFormItem).find((item) => item.props('prop') === field)
  expect(item, `${field} 控件应存在`).toBeDefined()
  return item!
}

const preloadItem = (wrapper: VueWrapper) =>
  wrapper
    .findAll('.el-form-item')
    .find((item) => item.find('.el-form-item__label').text() === '启用 STRM 预加载')!

const saveDefaultsButton = (wrapper: VueWrapper) =>
  wrapper.findAll('button').find((button) => button.text() === '保存默认规则')!

const savePlaybackButton = (wrapper: VueWrapper) =>
  wrapper.findAll('button').find((button) => button.text() === '保存播放设置')!

function mountDualCardStrmSettings(options?: {
  defaults?: Partial<StrmDefaultsSettings>
  playback?: Partial<PlaybackSettings>
  failDefaultsLoad?: boolean
  failPlaybackLoad?: boolean
  initialPlaybackRead?: Promise<APIResponse<unknown>>
}) {
  const initialDefaults = { ...baseDefaults, ...options?.defaults }
  const initialPlayback = { ...basePlayback, ...options?.playback }
  const readDefaults = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: initialDefaults,
  })
  if (options?.failDefaultsLoad) {
    readDefaults.mockRejectedValueOnce(new AxiosError('unavailable', 'ERR_NETWORK'))
  }
  const readPlayback = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: initialPlayback,
  })
  if (options?.initialPlaybackRead) {
    readPlayback.mockReturnValueOnce(options.initialPlaybackRead)
  }
  if (options?.failPlaybackLoad) {
    readPlayback.mockRejectedValueOnce(new AxiosError('unavailable', 'ERR_NETWORK'))
  }
  const writeDefaults = vi
    .fn<(body: unknown) => Promise<APIResponse<unknown>>>()
    .mockImplementation(async (body) => ({
      status: 200,
      message: '',
      data: body,
    }))
  const writePlayback = vi
    .fn<(body: unknown) => Promise<APIResponse<unknown>>>()
    .mockImplementation(async (body) => ({
      status: 200,
      message: '',
      data: body,
    }))

  const adapter = vi.fn(async (config) => {
    const url = config.url ?? ''
    const parsedData = config.data ? JSON.parse(config.data) : undefined
    let responseBody: APIResponse<unknown>
    if (config.method === 'post' && url.endsWith('/setting/strm-defaults')) {
      responseBody = await writeDefaults(parsedData)
    } else if (config.method === 'post' && url.endsWith('/setting/playback')) {
      responseBody = await writePlayback(parsedData)
    } else if (url.endsWith('/setting/strm-defaults')) {
      responseBody = await readDefaults()
    } else if (url.endsWith('/setting/playback')) {
      responseBody = await readPlayback()
    } else if (url.endsWith('/cron')) {
      responseBody = { status: 200, message: '', data: [] }
    } else {
      responseBody = { status: 200, message: '', data: null }
    }
    return {
      config,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })

  const wrapper = mount(AppStrmSettings, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: { PageHeader: true },
    },
  })
  wrappers.push(wrapper)

  const saveDefaults = async () => {
    await saveDefaultsButton(wrapper).trigger('click')
    await flushPromises()
  }
  const savePlayback = async () => {
    await savePlaybackButton(wrapper).trigger('click')
    await flushPromises()
  }
  const playbackPayloads = () =>
    adapter.mock.calls
      .filter(([config]) => config.method === 'post' && config.url?.endsWith('/setting/playback'))
      .map(([config]) => JSON.parse(config.data) as PlaybackSettings)
  const defaultsPayloads = () =>
    adapter.mock.calls
      .filter(
        ([config]) => config.method === 'post' && config.url?.endsWith('/setting/strm-defaults'),
      )
      .map(([config]) => JSON.parse(config.data) as StrmDefaultsSettings)

  return {
    wrapper,
    readDefaults,
    readPlayback,
    writeDefaults,
    writePlayback,
    saveDefaults,
    savePlayback,
    playbackPayloads,
    defaultsPayloads,
  }
}

function createStrmHttp(
  patterns: string[] | undefined = ['^Before$'],
  globalLists: Partial<StrmLists> = {},
) {
  let settings = {
    video_ext_arr: ['.mkv'],
    meta_ext_arr: ['.nfo'],
    exclude_name_arr: ['sample'],
    exclude_name_regex_arr: patterns,
    min_video_size_bytes: 0,
    cron: '0 * * * *',
    strm_base_url: 'http://qms.local',
    upload_meta: 0,
    download_meta: 0,
    delete_dir: 0,
    local_proxy: 0,
    add_path: 3,
    check_meta_mtime: 0,
  }
  let playback: PlaybackSettings = { ...basePlayback }
  const syncSuccess = {
    data: {
      status: 200,
      data: {
        sync_path: { id: 12 },
        directory_upload: null,
      },
      warnings: [],
    },
    status: 200,
  }
  return {
    get: vi.fn(async (url: string) => {
      if (url.endsWith('/version')) {
        return {
          data: {
            status: 200,
            data: { version: 'v1', date: '', isWindows: false, isRelease: false },
          },
          status: 200,
        }
      }
      if (url.endsWith('/setting/cron')) return { data: { status: 200, data: [] }, status: 200 }
      if (url.endsWith('/setting/playback')) {
        return { data: { status: 200, data: playback }, status: 200 }
      }
      if (url.endsWith('/directory-uploads')) {
        return { data: { status: 200, data: { items: [], total: 0 } }, status: 200 }
      }
      if (url.includes('/sync/path/')) {
        return {
          data: {
            status: 200,
            data: {
              ...settings,
              id: 12,
              source_type: 'local',
              account_id: 0,
              base_cid: '/media',
              local_path: '/strm',
              remote_path: '/media',
              custom_config: true,
              enable_cron: false,
            },
          },
          status: 200,
        }
      }
      return { data: { status: 200, data: { ...settings, ...globalLists } }, status: 200 }
    }),
    post: vi.fn(async (url: string, body: Record<string, unknown>) => {
      if (url.endsWith('/setting/playback')) {
        playback = JSON.parse(JSON.stringify(body))
        return { data: { status: 200, data: playback, warnings: [] }, status: 200 }
      }
      settings = JSON.parse(JSON.stringify(body))
      return { data: { status: 200, data: settings, warnings: [] }, status: 200 }
    }),
    put: vi.fn(async (_url: string, body: { sync_path: { setting: typeof settings } }) => {
      settings = JSON.parse(JSON.stringify(body.sync_path.setting))
      return syncSuccess
    }),
  }
}

async function mountStrmPage(page: Page, http: ReturnType<typeof createStrmHttp>, width = 1280) {
  window.innerWidth = width
  const wrapper = mount(page === 'global' ? AppStrmSettings : AppSyncDirectoryForm, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: http },
      stubs: { PageHeader: true, DirectorySelector: true },
    },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

async function savePage(wrapper: VueWrapper, page: Page) {
  const label = page === 'global' ? '保存默认规则' : '保存修改'
  const button = wrapper.findAll('button').find((item) => item.text() === label)
  expect(button, `${label} 按钮应存在`).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}

function listValues(item: VueWrapper) {
  return item.findAll('.el-tag').map((tag) => {
    const code = tag.find('code')
    return code.exists() ? code.element.textContent : tag.get('.el-tag__content').text()
  })
}

function listButton(item: VueWrapper, label: string) {
  const button = item.findAll('button').find((button) => button.text() === label)
  expect(button, `${label} 按钮应存在`).toBeDefined()
  return button!
}

describe('STRM 设置双卡片与 115 播放设置', () => {
  it('双卡片分别调用 /setting/strm-defaults 与 /setting/playback，并包含 115 播放链接检查', async () => {
    const { wrapper, saveDefaults, savePlayback, defaultsPayloads, playbackPayloads } =
      mountDualCardStrmSettings({
        playback: {
          local_proxy: 0,
          multi_playback_enabled: 1,
          strm_preload_enabled: 1,
          url_validity_check_enabled: 1,
          url_validity_check_timeout_seconds: 5,
        },
      })
    await flushPromises()

    expect(wrapper.text()).toContain('STRM 生成默认规则')
    expect(wrapper.text()).toContain('STRM 播放与加速（全局生效）')
    expect(wrapper.text()).toContain('115 播放链接检查')
    expect(wrapper.text()).toContain('链接检查超时')

    const timeoutInput = formItemByProp(wrapper, 'url_validity_check_timeout_seconds').get('input')
    expect((timeoutInput.element as HTMLInputElement).value).toBe('5')

    await formItemByProp(wrapper, 'url_validity_check_enabled')
      .get('[role="switch"]')
      .trigger('click')
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await savePlayback()
    expect(playbackPayloads()).toEqual([
      {
        local_proxy: 0,
        multi_playback_enabled: 1,
        strm_preload_enabled: 1,
        url_validity_check_enabled: 0,
        url_validity_check_timeout_seconds: 5,
      },
    ])
    expect(defaultsPayloads()).toHaveLength(0)

    await saveDefaults()
    expect(defaultsPayloads()).toHaveLength(1)
    expect(defaultsPayloads()[0]).not.toHaveProperty('local_proxy')
    expect(defaultsPayloads()[0]).not.toHaveProperty('strm_preload_enabled')
  })

  it('STRM 默认最小文件大小支持无损字节往返（1 B / 0.5 MiB / 1.5 MiB）与小数编辑', async () => {
    const { wrapper, saveDefaults, defaultsPayloads } = mountDualCardStrmSettings({
      defaults: { min_video_size_bytes: 1 },
    })
    await flushPromises()

    const sizeItem = formItemByProp(wrapper, 'min_video_size_mib')
    expect(sizeItem.text()).toContain('MiB')
    expect(sizeItem.text()).toContain('1 B')

    // 仅修改无关字段保存，1 B 原样回传
    await formItemByProp(wrapper, 'strm_base_url').get('input').setValue('http://changed.local')
    await saveDefaults()
    expect(defaultsPayloads()[0]?.min_video_size_bytes).toBe(1)

    // 主动输入 0.5 MiB / 1.5 MiB 精确提交字节
    const sizeControl = sizeItem.getComponent({ name: 'ElInputNumber' })
    sizeControl.vm.$emit('update:modelValue', 0.5)
    await flushPromises()
    await saveDefaults()
    expect(defaultsPayloads()[1]?.min_video_size_bytes).toBe(524288)

    sizeControl.vm.$emit('update:modelValue', 1.5)
    await flushPromises()
    await saveDefaults()
    expect(defaultsPayloads()[2]?.min_video_size_bytes).toBe(1572864)
  })

  it('无损基线与脏状态联动：1 B 改为 5 再改回 0 仍保持脏状态可放弃，显式重输 0 触发脏状态', async () => {
    const { wrapper, saveDefaults, defaultsPayloads } = mountDualCardStrmSettings({
      defaults: { min_video_size_bytes: 1 },
    })
    await flushPromises()

    const sizeItem = formItemByProp(wrapper, 'min_video_size_mib')
    const sizeControl = sizeItem.getComponent({ name: 'ElInputNumber' })
    expect(sizeControl.props('modelValue')).toBe(0)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    sizeControl.vm.$emit('update:modelValue', 5)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    sizeControl.vm.$emit('update:modelValue', 0)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    const discardBtn = wrapper
      .findAll('button')
      .find((button) => button.text().trim() === '放弃更改')
    expect(discardBtn).toBeDefined()
    await discardBtn!.trigger('click')
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(sizeItem.text()).toContain('1 B')

    // 放弃后修改无关字段保存，仍无损回传 1 B
    await formItemByProp(wrapper, 'strm_base_url').get('input').setValue('http://preserved.local')
    await saveDefaults()
    expect(defaultsPayloads()[0]?.min_video_size_bytes).toBe(1)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    // 在 displayMiB=0（实际 1 B）上显式重输 0，必须触发脏状态并在保存后写入 0 B
    sizeControl.vm.$emit('update:modelValue', 0)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await saveDefaults()
    expect(defaultsPayloads()[1]?.min_video_size_bytes).toBe(0)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('输入超 4 位小数 0.000001 MiB 保存为 1 B 后回写展示值 0，后续改其他字段仍原样提交 1 B', async () => {
    const { wrapper, saveDefaults, defaultsPayloads } = mountDualCardStrmSettings({
      defaults: { min_video_size_bytes: 0 },
    })
    await flushPromises()

    const sizeItem = formItemByProp(wrapper, 'min_video_size_mib')
    const sizeControl = sizeItem.getComponent({ name: 'ElInputNumber' })

    sizeControl.vm.$emit('update:modelValue', 0.000001)
    await flushPromises()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await saveDefaults()
    expect(defaultsPayloads()[0]?.min_video_size_bytes).toBe(1)
    expect(sizeControl.props('modelValue')).toBe(0)
    expect((sizeItem.get('input').element as HTMLInputElement).value).toBe('0')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(sizeItem.text()).toContain('1 B')

    await formItemByProp(wrapper, 'strm_base_url').get('input').setValue('http://after-sync.local')
    await saveDefaults()
    expect(defaultsPayloads()[1]?.min_video_size_bytes).toBe(1)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it.each([0, 1] as const)(
    '本地代理初始值为 %i 时，115 多端播放置灰保留选择并保存原值',
    async (initialProxy) => {
      const { wrapper, savePlayback, playbackPayloads } = mountDualCardStrmSettings({
        playback: {
          local_proxy: initialProxy,
          multi_playback_enabled: 1,
        },
      })
      await flushPromises()

      const fields = wrapper.findAllComponents(ElFormItem).map((item) => item.props('prop'))
      expect(fields.indexOf('strm_preload_enabled') + 1).toBe(
        fields.indexOf('multi_playback_enabled'),
      )
      expect(fields.indexOf('multi_playback_enabled') + 1).toBe(fields.indexOf('local_proxy'))

      const multi = formItemByProp(wrapper, 'multi_playback_enabled')
      const proxy = formItemByProp(wrapper, 'local_proxy')
      const enabled = multi.get<HTMLInputElement>('input[value="1"]')
      expect(enabled.element.checked).toBe(true)
      expect(enabled.element.disabled).toBe(initialProxy === 1)

      await proxy.get('input[value="1"]').setValue(true)
      expect(enabled.element.disabled).toBe(true)
      expect(enabled.element.checked).toBe(true)
      expect(multi.text()).toContain('115 不会感知多端，此开关自动失效并保留原设置')
      expect(multi.text()).toContain('使用 8095 端口（Emby 代理）播放时仍按本开关执行')
      await savePlayback()
      expect(playbackPayloads().at(-1)).toMatchObject({
        local_proxy: 1,
        multi_playback_enabled: 1,
      })

      await proxy.get('input[value="0"]').setValue(true)
      expect(enabled.element.disabled).toBe(false)
      expect(enabled.element.checked).toBe(true)
      await multi.get('input[value="0"]').setValue(true)
      await savePlayback()
      expect(playbackPayloads().at(-1)).toMatchObject({
        local_proxy: 0,
        multi_playback_enabled: 0,
      })
    },
  )

  it('链接检查超时清空为 null 时在客户端拦截，不提交非法值', async () => {
    const { wrapper, writePlayback, savePlayback } = mountDualCardStrmSettings()
    await flushPromises()

    const timeoutFormItem = formItemByProp(wrapper, 'url_validity_check_timeout_seconds')
    const numberControl = timeoutFormItem.getComponent({ name: 'ElInputNumber' })
    numberControl.vm.$emit('update:modelValue', null)
    await flushPromises()

    await savePlayback()
    expect(writePlayback).not.toHaveBeenCalled()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存播放设置失败',
        message: '链接检查超时必须是 1 到 9 的整数',
        duration: 0,
      }),
    )
  })
})

describe('STRM 预加载设置', () => {
  it('首次读取前默认关闭并禁止提交，读取成功后显示已保存的选择', async () => {
    const pending = createDeferred<APIResponse<unknown>>()
    const initial: PlaybackSettings = { ...basePlayback, strm_preload_enabled: 1 }
    const { wrapper, writePlayback } = mountDualCardStrmSettings({
      playback: initial,
      initialPlaybackRead: pending.promise,
    })
    await flushPromises()
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="0"]').element.checked).toBe(
      true,
    )
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="1"]').element.disabled).toBe(
      true,
    )
    expect(savePlaybackButton(wrapper).attributes('disabled')).toBeDefined()
    expect(writePlayback).not.toHaveBeenCalled()
    pending.resolve({ status: 200, message: '', data: initial })
    await flushPromises()
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="1"]').element.checked).toBe(
      true,
    )
  })

  it.each([0, 1] as const)('已保存值为 %i 时可切换并通过播放接口保存', async (initial) => {
    const messageSuccess = vi
      .spyOn(ElMessage, 'success')
      .mockImplementation(() => ({ close: vi.fn() }))
    const messageError = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const { wrapper, savePlayback, playbackPayloads } = mountDualCardStrmSettings({
      playback: { ...basePlayback, strm_preload_enabled: initial },
    })
    await flushPromises()
    const target = initial === 0 ? 1 : 0
    await preloadItem(wrapper).get(`input[value="${target}"]`).setValue(true)
    await savePlayback()
    expect(playbackPayloads()).toEqual([{ ...basePlayback, strm_preload_enabled: target }])
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '播放设置已保存',
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.playback-status').exists()).toBe(false)
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).not.toHaveBeenCalled()
    expect(
      preloadItem(wrapper).get<HTMLInputElement>(`input[value="${target}"]`).element.checked,
    ).toBe(true)
  })

  it('播放设置保存失败本地化字段错误、保留选择且不自动重发', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const { wrapper, writePlayback, savePlayback, playbackPayloads } = mountDualCardStrmSettings()
    await flushPromises()
    writePlayback.mockResolvedValueOnce({
      status: 500,
      message: 'strm_preload_enabled：不是允许的取值',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await preloadItem(wrapper).get('input[value="1"]').setValue(true)
    await savePlayback()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存播放设置失败',
        message: expect.stringContaining('STRM 预加载设置无效'),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    const errorNotice = vi.mocked(ElNotification.error).mock.calls[0]?.[0] as
      { message?: string } | undefined
    expect(errorNotice?.message).not.toContain('strm_preload_enabled')
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="1"]').element.checked).toBe(
      true,
    )
    expect(writePlayback).toHaveBeenCalledTimes(1)
    expect(playbackPayloads()[0]?.strm_preload_enabled).toBe(1)
  })

  it('播放卡片初次加载失败时仅锁定自身，不影响默认规则卡片，重试成功后恢复保存', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const { wrapper, writeDefaults, writePlayback, saveDefaults, savePlayback } =
      mountDualCardStrmSettings({ failPlaybackLoad: true })
    await flushPromises()

    await savePlayback()
    expect(writePlayback).not.toHaveBeenCalled()
    expect(wrapper.get('.playback-status').text()).toContain('加载播放与加速设置失败')
    expect(savePlaybackButton(wrapper).attributes('disabled')).toBeDefined()

    // 默认规则卡片加载成功，不受影响
    expect(saveDefaultsButton(wrapper).attributes('disabled')).toBeUndefined()
    await saveDefaults()
    expect(writeDefaults).toHaveBeenCalledTimes(1)

    await wrapper
      .findAll('button')
      .find((button) => button.text() === '重新加载')!
      .trigger('click')
    await flushPromises()
    expect(wrapper.find('.playback-status').exists()).toBe(false)
    expect(savePlaybackButton(wrapper).attributes('disabled')).toBeUndefined()
    await savePlayback()
    expect(writePlayback).toHaveBeenCalledTimes(1)
  })

  it('窄屏提供可聚焦的选择和通俗说明，不显示内部参数', async () => {
    window.innerWidth = 390
    const { wrapper } = mountDualCardStrmSettings()
    await flushPromises()
    const item = preloadItem(wrapper)
    expect(wrapper.get('form').classes()).toContain('el-form--label-top')
    const group = item.get('[role="radiogroup"]')
    expect(group.attributes('aria-labelledby')).toBe(item.get('label').attributes('id'))
    const selected = item.get<HTMLInputElement>('input[value="0"]')
    expect(selected.element.tabIndex).toBe(0)
    selected.element.focus()
    expect(document.activeElement).toBe(selected.element)
    expect(item.text()).toContain('减少点击播放和接着看下一集时的等待')
    expect(item.text()).toContain('默认关闭，会增加少量网盘请求')
    expect(item.text()).toContain('部分播放器可能无法使用预加载功能')
    expect(item.text()).not.toMatch(/generation|配额|SQL|UA|锁/)
    await item.get('input[value="1"]').setValue(true)
    expect(item.get<HTMLInputElement>('input[value="1"]').element.checked).toBe(true)
  })
})

describe('STRM 直连地址校验', () => {
  it('无效地址在客户端拦截，不提交保存，且不误清已有通知', async () => {
    const http = createStrmHttp()
    const wrapper = await mountStrmPage('global', http)
    http.post.mockRejectedValueOnce(new AxiosError('unavailable', 'ERR_NETWORK'))
    await savePage(wrapper, 'global')
    expect(ElNotification.error).toHaveBeenCalledTimes(1)
    const errorHandle = vi.mocked(ElNotification.error).mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }

    await formItemByProp(wrapper, 'strm_base_url').get('input').setValue('ftp://qms.local')
    await savePage(wrapper, 'global')
    await vi.waitFor(() => expect(wrapper.text()).toContain('请输入有效的 HTTP 或 HTTPS 地址'))
    expect(http.post).toHaveBeenCalledTimes(1)
    expect(errorHandle.close).not.toHaveBeenCalled()

    wrapper.unmount()
    expect(errorHandle.close).toHaveBeenCalledTimes(1)
  })
})

describe('STRM 列表导入与清空', () => {
  it.each([1280, 375])(
    '目录表单在 %i px 下只导入默认规则列表，不继承全局预加载开关',
    async (width) => {
      vi.spyOn(ElMessage, 'success').mockImplementation(() => undefined as never)
      const http = createStrmHttp(undefined, { video_ext_arr: ['.mp4'] })
      const wrapper = await mountStrmPage('directory', http, width)
      expect(wrapper.text()).not.toContain('启用 STRM 预加载')
      await listButton(formItemByProp(wrapper, 'video_ext'), '导入全局设置').trigger('click')
      await flushPromises()
      expect(listValues(formItemByProp(wrapper, 'video_ext'))).toEqual(['.mkv', '.mp4'])
      await savePage(wrapper, 'directory')
      expect(http.put).toHaveBeenCalledOnce()
      expect(http.put.mock.calls[0]![1].sync_path.setting).not.toHaveProperty(
        'strm_preload_enabled',
      )
      expect(http.put.mock.calls[0]![1].sync_path).not.toHaveProperty('strm_preload_enabled')
    },
  )

  it.each([1280, 375])(
    '目录表单在 %i px 下合并四类全局列表，重复导入不增加重复项',
    async (width) => {
      vi.spyOn(ElMessage, 'success').mockImplementation(() => undefined as never)
      const pattern = '  (?i)Sample{1,3},Trailer;\\D+  '
      const globalLists: StrmLists = {
        video_ext_arr: ['.MKV', '.mp4', '.avi', '.AVI'],
        meta_ext_arr: ['.NFO', '.srt', '.ass', '.ASS'],
        exclude_name_arr: ['SAMPLE', 'trailer', 'Extras', 'extras'],
        exclude_name_regex_arr: ['^Before$', '^before$', '\\D+', '\\d+', pattern, pattern, ' '],
      }
      const http = createStrmHttp(undefined, globalLists)
      const wrapper = await mountStrmPage('directory', http, width)
      const cases = [
        { field: 'video_ext', draft: 'MP4', expected: ['.mkv', '.MP4', '.avi'] },
        { field: 'meta_ext', draft: 'SRT', expected: ['.nfo', '.SRT', '.ass'] },
        { field: 'exclude_name', draft: 'Trailer', expected: ['sample', 'Trailer', 'Extras'] },
        {
          field: 'exclude_name_regex',
          draft: '\\D+',
          expected: ['^Before$', '\\D+', '^before$', '\\d+', pattern, ' '],
        },
      ]
      expect(wrapper.text()).toContain('保存后生效')
      expect(wrapper.text()).toContain('填写后覆盖全局列表')
      for (const { field, draft, expected } of cases) {
        const item = formItemByProp(wrapper, field)
        await listButton(item, '+ 添加').trigger('click')
        await item.get('input').setValue(draft)
        await item.get('input').trigger('keydown', { key: 'Enter' })
        for (let attempt = 0; attempt < 2; attempt++) {
          await listButton(item, '导入全局设置').trigger('click')
          await flushPromises()
          expect(listValues(item)).toEqual(expected)
        }
      }
      expect(http.post).not.toHaveBeenCalled()
      expect(http.put).not.toHaveBeenCalled()
      await savePage(wrapper, 'directory')
      expect(http.put).toHaveBeenCalledOnce()
      expect(http.put.mock.calls[0]![1].sync_path.setting).toMatchObject(
        Object.fromEntries(cases.map(({ field, expected }) => [`${field}_arr`, expected])),
      )
      wrappers.pop()!.unmount()
      const reloaded = await mountStrmPage('directory', http, width)
      for (const { field, expected } of cases) {
        expect(listValues(formItemByProp(reloaded, field))).toEqual(expected)
      }
    },
    15_000,
  )

  it.each([
    { page: 'global' as const, width: 1280 },
    { page: 'global' as const, width: 375 },
    { page: 'directory' as const, width: 1280 },
    { page: 'directory' as const, width: 375 },
  ])(
    '$page 在 $width px 下逐项清空，保存前不写入服务器',
    async ({ page, width }) => {
      vi.spyOn(ElMessage, 'success').mockImplementation(() => undefined as never)
      const http = createStrmHttp()
      const wrapper = await mountStrmPage(page, http, width)
      const items = listFields.map((field) =>
        formItemByProp(wrapper, page === 'global' ? `${field}_arr` : field),
      )
      const expected = items.map(listValues)
      for (let index = 0; index < items.length; index++) {
        const item = items[index]!
        await listButton(item, '清空').trigger('click')
        const popups = () =>
          new DOMWrapper(document.body)
            .findAll('.qms-inline-confirm, .el-popconfirm')
            .filter((popup) => popup.isVisible())
        await vi.waitFor(() => expect(popups()).toHaveLength(1))
        const popup = popups()[0]!
        await popup
          .findAll('button')
          .find((button) => button.text() === '清空')!
          .trigger('click')
        await flushPromises()
        await vi.waitFor(() => expect(popup.isVisible()).toBe(false))
        expected[index] = []
        expect(items.map(listValues)).toEqual(expected)
        expect(listButton(item, '清空').element.disabled).toBe(true)
      }
      expect(http.post).not.toHaveBeenCalled()
      expect(http.put).not.toHaveBeenCalled()
      await savePage(wrapper, page)
      const request = page === 'global' ? http.post : http.put
      expect(request).toHaveBeenCalledOnce()
      const payload =
        page === 'global'
          ? http.post.mock.calls[0]![1]
          : http.put.mock.calls[0]![1].sync_path.setting
      expect(payload).toMatchObject(
        Object.fromEntries(listFields.map((field) => [`${field}_arr`, []])),
      )
      if (page === 'directory') {
        wrappers.pop()!.unmount()
        const reloaded = await mountStrmPage(page, http, width)
        for (const field of listFields) {
          expect(listValues(formItemByProp(reloaded, field))).toEqual([])
        }
        expect(reloaded.text()).toContain('列表为空时继承全局设置')
      } else {
        expect(wrapper.text()).toContain('列表为空并保存后使用配置默认扩展名')
      }
    },
    15_000,
  )

  it('导入期间禁用编辑和保存，请求失败或全局列表为空时保留当前内容', async () => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => undefined as never)
    const error = vi.spyOn(ElMessage, 'error').mockImplementation(() => undefined as never)
    const http = createStrmHttp(undefined, { video_ext_arr: [] })
    const wrapper = await mountStrmPage('directory', http)
    const item = formItemByProp(wrapper, 'video_ext')
    let rejectImport!: (reason: Error) => void
    http.get.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectImport = reject
        }),
    )
    await listButton(item, '导入全局设置').trigger('click')
    expect(listButton(item, '+ 添加').element.disabled).toBe(true)
    expect(listButton(item, '清空').element.disabled).toBe(true)
    expect(listButton(wrapper, '保存修改').element.disabled).toBe(true)
    await listButton(wrapper, '保存修改').trigger('click')
    expect(http.put).not.toHaveBeenCalled()
    rejectImport(new Error('network unavailable'))
    await flushPromises()
    expect(error).toHaveBeenCalledWith('获取全局 STRM 设置失败')
    expect(listValues(item)).toEqual(['.mkv'])
    expect(listButton(item, '清空').element.disabled).toBe(false)
    expect(listButton(wrapper, '保存修改').element.disabled).toBe(false)
    await listButton(item, '导入全局设置').trigger('click')
    await flushPromises()
    expect(listValues(item)).toEqual(['.mkv'])
    expect(http.put).not.toHaveBeenCalled()
  })
})

describe('STRM 排除规则保存与读回', () => {
  it.each([
    { page: 'global' as const, width: 1280 },
    { page: 'global' as const, width: 375 },
    { page: 'directory' as const, width: 1280 },
    { page: 'directory' as const, width: 375 },
  ])('$page 在 $width px 下按原文保存并读回', async ({ page, width }) => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => undefined as never)
    const http = createStrmHttp()
    const wrapper = await mountStrmPage(page, http, width)
    const pattern = String.raw`  (?i)Sample{1,3},Trailer;\D+  `
    expect(wrapper.find('input[aria-label="正则排除名称"]').exists()).toBe(false)
    await wrapper
      .get('.strm-regex-input')
      .findAll('button')
      .find((button) => button.text() === '+ 添加')!
      .trigger('click')
    const input = wrapper.get('input[aria-label="正则排除名称"]')
    await input.setValue(pattern)
    await input.trigger('keydown', { key: 'Enter' })
    expect(wrapper.find('input[aria-label="正则排除名称"]').exists()).toBe(false)
    await savePage(wrapper, page)

    const request = page === 'global' ? http.post : http.put
    expect(request).toHaveBeenCalledOnce()
    expect(http.get.mock.calls.every(([url]) => !url.includes('regex'))).toBe(true)
    wrappers.pop()!.unmount()
    const reloaded = await mountStrmPage(page, http, width)
    expect(reloaded.findAll('.el-tag code').map((tag) => tag.element.textContent)).toEqual([
      '^Before$',
      pattern,
    ])
    expect(reloaded.text()).toContain('排除名称')
    expect(reloaded.text()).toContain('不区分大小写')
  })

  it.each(['global', 'directory'] as const)('%s 保存前预检已加载的规则', async (page) => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.spyOn(ElMessage, 'error').mockImplementation(() => undefined as never)
    const http = createStrmHttp(['sample', '(?=trailer)'])
    const wrapper = await mountStrmPage(page, http)
    await savePage(wrapper, page)

    expect(http.post).not.toHaveBeenCalled()
    expect(http.put).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(wrapper.text()).toContain('第 2 条'))
    expect(wrapper.text()).toContain('前后向断言')
  })

  it.each(['global', 'directory'] as const)(
    '%s 展示后端最终校验失败原因并保留规则',
    async (page) => {
      vi.spyOn(console, 'error').mockImplementation(() => {})
      vi.spyOn(ElMessage, 'error').mockImplementation(() => undefined as never)
      const pattern = String.raw`\p{UnknownClass}`
      const http = createStrmHttp([pattern])
      const error = {
        response: {
          status: 400,
          data: {
            status: 400,
            message: 'exclude_name_regex_arr[0]：正则表达式无效',
            data: null,
            instance: '/request-errors/ComponentTestFailure0001',
            error_code: 'INVALID_REQUEST',
            field_errors: [{ field: 'exclude_name_regex_arr[0]', message: '未知字符类' }],
          },
        },
      }
      http.post.mockRejectedValueOnce(error)
      http.put.mockRejectedValueOnce(error)
      const wrapper = await mountStrmPage(page, http)
      await savePage(wrapper, page)

      expect(page === 'global' ? http.post : http.put).toHaveBeenCalledOnce()
      expect(wrapper.get('.el-tag code').element.textContent).toBe(pattern)
      if (page === 'global') {
        await vi.waitFor(() =>
          expect(ElNotification.error).toHaveBeenCalledWith(
            expect.objectContaining({
              title: '保存 STRM 默认规则失败',
              message: expect.stringContaining('正则表达式无效'),
              duration: 0,
              position: 'top-right',
              showClose: true,
            }),
          ),
        )
        const errorNotice = vi.mocked(ElNotification.error).mock.calls[0]?.[0] as
          { message?: string } | undefined
        expect(errorNotice?.message).not.toContain('检查网络连接')
        expect(ElMessage.error).not.toHaveBeenCalled()
      } else {
        await vi.waitFor(() => expect(wrapper.text()).toContain('第 1 条：正则表达式无效'))
        expect(wrapper.text()).not.toContain('检查网络连接')
      }
      await wrapper.get('.strm-regex-input .el-tag__close').trigger('click')
      await savePage(wrapper, page)
      expect(page === 'global' ? http.post : http.put).toHaveBeenCalledTimes(2)
      if (page === 'global') {
        expect(ElNotification.success).toHaveBeenCalledWith(
          expect.objectContaining({
            title: 'STRM 默认规则已保存',
            duration: LONG_SUCCESS_DURATION_MS,
            position: 'top-right',
            showClose: true,
          }),
        )
      }
      wrappers.pop()!.unmount()
      const reloaded = await mountStrmPage(page, http)
      expect(reloaded.findAll('.el-tag code')).toHaveLength(0)
    },
  )
})
