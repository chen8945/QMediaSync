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
import type { StrmSettings } from '@/api/systemSettings'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { LONG_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'

vi.mock('vue-router', () => ({
  useRoute: () => ({ params: { id: '12' } }),
  useRouter: () => ({ replace: vi.fn(), back: vi.fn() }),
}))

type Page = 'global' | 'directory'
const listFields = ['video_ext', 'meta_ext', 'exclude_name', 'exclude_name_regex'] as const
type StrmLists = Record<`${(typeof listFields)[number]}_arr`, string[]>

const baseSettings: StrmSettings = {
  video_ext_arr: ['.mkv'],
  min_video_size: 0,
  meta_ext_arr: ['.nfo'],
  cron: '0 * * * *',
  strm_base_url: 'http://qms.local',
  upload_meta: 0,
  download_meta: 0,
  delete_dir: 0,
  strm_preload_enabled: 0,
  multi_playback_enabled: 0,
  local_proxy: 0,
  exclude_name_arr: [],
  exclude_name_regex_arr: [],
  add_path: 3,
  check_meta_mtime: 0,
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

const saveSettingsButton = (wrapper: VueWrapper) =>
  wrapper.findAll('button').find((button) => button.text() === '保存 STRM 配置')!

function mountPreloadSettings(
  initial: Partial<StrmSettings> = baseSettings,
  failLoad = false,
  initialRead?: Promise<APIResponse<unknown>>,
) {
  const read = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: initial,
  })
  if (initialRead) read.mockReturnValueOnce(initialRead)
  if (failLoad) read.mockRejectedValueOnce(new AxiosError('unavailable', 'ERR_NETWORK'))
  const write = vi.fn<() => Promise<APIResponse<null>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: null,
  })
  const adapter = vi.fn(async (config) => {
    const responseBody =
      config.method === 'post'
        ? await write()
        : config.url.endsWith('/cron')
          ? { status: 200, data: [] }
          : await read()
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
  const save = async () => {
    await saveSettingsButton(wrapper).trigger('click')
    await flushPromises()
  }
  const payloads = () =>
    adapter.mock.calls
      .filter(([config]) => config.method === 'post')
      .map(([config]) => JSON.parse(config.data) as StrmSettings)
  return { wrapper, read, write, save, payloads }
}

function createStrmHttp(
  patterns: string[] | undefined = ['^Before$'],
  globalLists: Partial<StrmLists> & { strm_preload_enabled?: 0 | 1 } = {},
) {
  let settings = {
    video_ext_arr: ['.mkv'],
    meta_ext_arr: ['.nfo'],
    exclude_name_arr: ['sample'],
    exclude_name_regex_arr: patterns,
    min_video_size: 0,
    cron: '0 * * * *',
    strm_base_url: 'http://qms.local',
    upload_meta: 0,
    download_meta: 0,
    delete_dir: 0,
    local_proxy: 0,
    add_path: 3,
    check_meta_mtime: 0,
  }
  const success = {
    data: {
      status: 200,
      data: {
        sync_path: { id: 12 },
        directory_upload: { enabled: false, rules: [] },
      },
      warnings: [],
    },
    status: 200,
  }
  return {
    get: vi.fn(async (url: string) => {
      if (url.endsWith('/version'))
        return {
          data: {
            status: 200,
            data: { version: 'v1', date: '', isWindows: false, isRelease: false },
          },
          status: 200,
        }
      if (url.endsWith('/setting/cron')) return { data: { status: 200, data: [] }, status: 200 }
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
    post: vi.fn(async (_url: string, body: typeof settings) => {
      settings = JSON.parse(JSON.stringify(body))
      return success
    }),
    put: vi.fn(async (_url: string, body: { sync_path: { setting: typeof settings } }) => {
      settings = JSON.parse(JSON.stringify(body.sync_path.setting))
      return success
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
  const label = page === 'global' ? '保存 STRM 配置' : '保存修改'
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

describe('115 多端播放配置', () => {
  it.each([0, 1])('本地代理初始值为 %i 时，置灰保留选择并保存原值', async (initialProxy) => {
    const config = {
      ...baseSettings,
      local_proxy: initialProxy,
      multi_playback_enabled: 1,
    }
    const http = {
      get: vi.fn(async (url: string) => ({
        data: { status: 200, data: url.endsWith('/setting/cron') ? [] : config },
        status: 200,
      })),
      post: vi.fn(async () => ({ data: { status: 200, data: null }, status: 200 })),
    }
    const wrapper = mount(AppStrmSettings, {
      attachTo: document.body,
      global: { provide: { [httpKey]: http }, stubs: { PageHeader: true } },
    })
    wrappers.push(wrapper)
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
    const save = saveSettingsButton(wrapper)
    await save.trigger('click')
    await flushPromises()
    expect(http.post).toHaveBeenCalledWith(
      expect.stringContaining('/setting/strm-config'),
      expect.objectContaining({ local_proxy: 1, multi_playback_enabled: 1 }),
      expect.anything(),
    )

    await proxy.get('input[value="0"]').setValue(true)
    expect(enabled.element.disabled).toBe(false)
    expect(enabled.element.checked).toBe(true)
    await multi.get('input[value="0"]').setValue(true)
    await save.trigger('click')
    await flushPromises()
    expect(http.post).toHaveBeenLastCalledWith(
      expect.stringContaining('/setting/strm-config'),
      expect.objectContaining({ local_proxy: 0, multi_playback_enabled: 0 }),
      expect.anything(),
    )
  })
})

describe('STRM 预加载设置', () => {
  it('首次读取前默认关闭并禁止提交，读取成功后显示已保存的选择', async () => {
    const pending = createDeferred<APIResponse<unknown>>()
    const initial: StrmSettings = { ...baseSettings, strm_preload_enabled: 1 }
    const { wrapper, write } = mountPreloadSettings(initial, false, pending.promise)
    await flushPromises()
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="0"]').element.checked).toBe(
      true,
    )
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="1"]').element.disabled).toBe(
      true,
    )
    expect(saveSettingsButton(wrapper).attributes('disabled')).toBeDefined()
    expect(write).not.toHaveBeenCalled()
    pending.resolve({ status: 200, message: '', data: initial })
    await flushPromises()
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="1"]').element.checked).toBe(
      true,
    )
  })

  it('旧响应缺少字段时按关闭显示并提交，不额外请求其他配置', async () => {
    const legacy: Partial<StrmSettings> = { ...baseSettings }
    delete legacy.strm_preload_enabled
    const { wrapper, read, save, payloads } = mountPreloadSettings(legacy)
    await flushPromises()
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="0"]').element.checked).toBe(
      true,
    )
    await save()
    expect(payloads()).toEqual([{ ...baseSettings, strm_preload_enabled: 0 }])
    expect(read).toHaveBeenCalledTimes(1)
  })

  it.each([0, 1] as const)('已保存值为 %i 时可切换并沿用原设置接口保存', async (initial) => {
    const messageSuccess = vi
      .spyOn(ElMessage, 'success')
      .mockImplementation(() => ({ close: vi.fn() }))
    const messageError = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const { wrapper, save, payloads } = mountPreloadSettings({
      ...baseSettings,
      strm_preload_enabled: initial,
    })
    await flushPromises()
    const target = initial === 0 ? 1 : 0
    await preloadItem(wrapper).get(`input[value="${target}"]`).setValue(true)
    await save()
    expect(payloads()).toEqual([{ ...baseSettings, strm_preload_enabled: target }])
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: 'STRM 配置已保存',
        duration: LONG_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.strm-status').exists()).toBe(false)
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).not.toHaveBeenCalled()
    expect(
      preloadItem(wrapper).get<HTMLInputElement>(`input[value="${target}"]`).element.checked,
    ).toBe(true)
  })

  it('保存失败本地化字段错误、保留选择且不自动重发', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const messageSuccess = vi
      .spyOn(ElMessage, 'success')
      .mockImplementation(() => ({ close: vi.fn() }))
    const messageError = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const { wrapper, write, save, payloads } = mountPreloadSettings()
    await flushPromises()
    write.mockResolvedValueOnce({
      status: 500,
      message: 'strm_preload_enabled：不是允许的取值',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await preloadItem(wrapper).get('input[value="1"]').setValue(true)
    await save()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存 STRM 配置失败',
        message: expect.stringContaining('STRM 预加载设置无效'),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    const errorNotice = vi.mocked(ElNotification.error).mock.calls[0]?.[0] as
      { message?: string } | undefined
    expect(errorNotice?.message).not.toContain('strm_preload_enabled')
    expect(wrapper.find('.strm-status').exists()).toBe(false)
    expect(messageError).not.toHaveBeenCalled()
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(preloadItem(wrapper).get<HTMLInputElement>('input[value="1"]').element.checked).toBe(
      true,
    )
    expect(write).toHaveBeenCalledTimes(1)
    expect(payloads()[0]?.strm_preload_enabled).toBe(1)
  })

  it('初次加载失败不能保存，重试成功后可继续操作', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const { wrapper, write, save } = mountPreloadSettings(baseSettings, true)
    await flushPromises()
    await save()
    expect(write).not.toHaveBeenCalled()
    expect(wrapper.get('.strm-status').text()).toContain('加载 STRM 配置失败')
    expect(wrapper.find('.strm-status .el-alert--error').exists()).toBe(true)
    expect(ElNotification.error).not.toHaveBeenCalled()
    await wrapper
      .findAll('button')
      .find((button) => button.text() === '重新加载')!
      .trigger('click')
    await flushPromises()
    expect(wrapper.find('.strm-status').exists()).toBe(false)
    expect(saveSettingsButton(wrapper).attributes('disabled')).toBeUndefined()
    await save()
    expect(write).toHaveBeenCalledTimes(1)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: 'STRM 配置已保存',
        duration: LONG_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
  })

  it('窄屏提供可聚焦的选择和通俗说明，不显示内部参数', async () => {
    window.innerWidth = 390
    const { wrapper } = mountPreloadSettings()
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
  it.each([1280, 375])('目录表单在 %i px 下只导入列表，不继承全局预加载开关', async (width) => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => undefined as never)
    const http = createStrmHttp(undefined, { strm_preload_enabled: 1, video_ext_arr: ['.mp4'] })
    const wrapper = await mountStrmPage('directory', http, width)
    expect(wrapper.text()).not.toContain('启用 STRM 预加载')
    await listButton(formItemByProp(wrapper, 'video_ext'), '导入全局设置').trigger('click')
    await flushPromises()
    expect(listValues(formItemByProp(wrapper, 'video_ext'))).toEqual(['.mkv', '.mp4'])
    await savePage(wrapper, 'directory')
    expect(http.put).toHaveBeenCalledOnce()
    expect(http.put.mock.calls[0]![1].sync_path.setting).not.toHaveProperty('strm_preload_enabled')
    expect(http.put.mock.calls[0]![1].sync_path).not.toHaveProperty('strm_preload_enabled')
  })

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
    // 双次挂载并循环导入四类列表，并行跑全量时 5s 默认超时不够；这里只放宽等待上限。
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
    // 逐项清空要等真实 popconfirm 过渡，并行跑全量时 5s 默认超时不够；这里只放宽等待上限。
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
              title: '保存 STRM 配置失败',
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
            title: 'STRM 配置已保存',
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
