// @vitest-environment happy-dom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { CanceledError } from 'axios'
import {
  ElDialog,
  ElFormItem,
  ElMessage,
  ElMessageBox,
  ElSegmented,
  ElSelect,
  ElSwitch,
  ElTooltip,
} from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard from '@/components/common/EntityCard.vue'
import DirectoryRelationDialog from '@/components/sync/DirectoryRelationDialog.vue'
import AppScrapePathForm from '@/views/scrape/AppScrapePathForm.vue'
import AppScrapePaths from '@/views/scrape/AppScrapePaths.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { formatDateTime } from '@/utils/timeUtils'
import type { ScrapePath } from '@/api/scrapePaths'
import type { APIResponse } from '@/api/types'
import { createDeferred } from '../support/deferred'

const { route, router, realtimeListeners } = vi.hoisted(() => ({
  route: { params: { id: '12' } },
  router: { push: vi.fn(), replace: vi.fn(), back: vi.fn() },
  realtimeListeners: new Map<string, { callback: () => void; onReconnect?: () => void }>(),
}))
vi.mock('vue-router', () => ({
  useRoute: () => route,
  useRouter: () => router,
}))
vi.mock('@/composables/useRealtimeEvents', () => ({
  useRealtimeEvent: vi.fn((event: string, callback: () => void, onReconnect?: () => void) => {
    realtimeListeners.set(event, { callback, onReconnect })
  }),
}))
const wrappers: VueWrapper[] = []
const directory: ScrapePath = {
  id: 12,
  source_type: 'local',
  account_id: 0,
  media_type: 'movie',
  source_path: '/media',
  source_path_id: 'media-id',
  dest_path: '/organized',
  dest_path_id: 'organized-id',
  scrape_type: 'scrape_and_rename',
  rename_type: 'move',
  enable_category: false,
  folder_name_template: '{title} ({year})',
  file_name_template: '{title}',
  delete_keyword: [],
  min_video_size_bytes: 0,
  video_ext_list: ['.mkv'],
  enable_ai: 'off',
  ai_prompt: '',
  exclude_no_image_actor: false,
  force_delete_source_path: false,
  enable_cron: false,
  cron_expression: '0 * * * *',
  cron_description: '每小时',
  enable_fanart_tv: false,
  max_threads: 5,
  is_running: 0,
}
const success = (data: unknown = null): { status: number; data: APIResponse<unknown> } => ({
  status: 200,
  data: { status: 200, data },
})
const failure = (status: number, message = 'internal secret', error_code?: string) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      message,
      error_code: error_code ?? 'TEST_REQUEST_FAILED',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
  })

const createHTTP = (row: ScrapePath = directory) => ({
  get: vi.fn<
    (
      url: string,
      config?: { params?: Record<string, unknown> },
    ) => Promise<ReturnType<typeof success>>
  >(async (url) => {
    if (url.endsWith('/scrape/paths')) return success([{ ...row }])
    if (url.endsWith('/scrape/paths/12')) return success({ ...row })
    if (url.endsWith('/scrape/sync-paths')) return success([8])
    if (url.endsWith('/sync/path-list'))
      return success({ list: [{ id: 8, source_type: '115', remote_path: '/strm' }] })
    return success([])
  }),
  post: vi.fn().mockResolvedValue(success()),
  delete: vi.fn().mockResolvedValue(success()),
})

const mountPage = async (
  component: typeof AppScrapePathForm | typeof AppScrapePaths,
  http = createHTTP(),
) => {
  const wrapper = mount(component, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: http },
      stubs: {
        PageHeader: true,
        PageStats: true,
        DirectorySelector: true,
        MetadataExtInput: true,
        RouterLink: true,
      },
    },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

const clickButton = async (wrapper: VueWrapper, label: string) => {
  const button = wrapper
    .findAll('button')
    .find((button) => button.text() === label || button.attributes('aria-label') === label)
  expect(button, label).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}

const confirmStop = async (wrapper: VueWrapper) => {
  await clickButton(wrapper, '停止刮削')
  const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="停止"]')
  expect(popover, '停止确认气泡').toBeTruthy()
  const confirm = Array.from(popover!.querySelectorAll('button')).find(
    (button) => button.textContent?.trim() === '停止',
  )
  expect(confirm, '确认停止').toBeDefined()
  confirm!.click()
  await flushPromises()
}

const confirmDelete = async (wrapper: VueWrapper) => {
  await clickButton(wrapper, '删除刮削目录')
  const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="删除"]')
  expect(popover, '删除确认气泡').toBeTruthy()
  const confirm = Array.from(popover!.querySelectorAll('button')).find(
    (button) => button.textContent?.trim() === '确定删除',
  )
  expect(confirm, '确定删除').toBeDefined()
  confirm!.click()
  await flushPromises()
}

beforeEach(() => {
  route.params.id = '12'
  realtimeListeners.clear()
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})
afterEach(() => {
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe.each([
  ['表单', AppScrapePathForm],
  ['列表', AppScrapePaths],
] as const)('刮削目录%s账号加载', (_label, component) => {
  it('账号来源校验失败显示配置说明并保留目录内容', async () => {
    if (component === AppScrapePathForm) route.params.id = ''
    const http = createHTTP({ ...directory, source_type: '115' })
    const get = http.get.getMockImplementation()!
    http.get.mockImplementation((url) =>
      url.endsWith('/account/list')
        ? Promise.reject(failure(403, 'secret token', 'REQUEST_ORIGIN_INVALID'))
        : get(url),
    )
    const wrapper = await mountPage(component, http)
    expect(wrapper.text()).toContain(component === AppScrapePathForm ? '来源类型' : '/media')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    )
    expect(console.error).toHaveBeenCalledExactlyOnceWith(
      '加载账号列表失败：',
      expect.objectContaining({
        status: 403,
        errorCode: 'REQUEST_ORIGIN_INVALID',
      }),
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('取消账号查询不显示失败', async () => {
    if (component === AppScrapePathForm) route.params.id = ''
    const http = createHTTP({ ...directory, source_type: '115' })
    const get = http.get.getMockImplementation()!
    http.get.mockImplementation((url) =>
      url.endsWith('/account/list') ? Promise.reject(new CanceledError()) : get(url),
    )
    await mountPage(component, http)
    expect(http.get.mock.calls.some(([url]) => url.endsWith('/account/list'))).toBe(true)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })
})

describe('刮削目录表单', () => {
  it('详情读取失败时禁止保存，重试成功后才能编辑原目录', async () => {
    const http = createHTTP()
    http.get.mockRejectedValueOnce(failure(403, '请求来源无效', 'REQUEST_ORIGIN_INVALID'))
    const wrapper = await mountPage(AppScrapePathForm, http)
    const save = wrapper.findAll('button').find((button) => button.text() === '保存修改')!
    expect(save.attributes('disabled')).toBeDefined()
    await save.trigger('click')
    expect(http.post).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('访问地址校验失败')
    expect(ElMessage.error).not.toHaveBeenCalled()

    await clickButton(wrapper, '重新加载目录')
    expect(save.attributes('disabled')).toBeUndefined()
    expect(wrapper.text()).not.toContain('访问地址校验失败')
    await save.trigger('click')
    await flushPromises()
    expect(http.post).toHaveBeenCalledWith(
      '/api/scrape/paths',
      expect.objectContaining({ id: 12, source_path: '/media' }),
      expect.any(Object),
    )
  })

  it('详情读取在途时不能提交默认表单', async () => {
    const pending = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP()
    http.get.mockReturnValueOnce(pending.promise)
    const wrapper = await mountPage(AppScrapePathForm, http)
    const save = wrapper.findAll('button').find((button) => button.text() === '保存修改')!
    expect(save.attributes('disabled')).toBeDefined()
    pending.resolve(success(directory))
    await flushPromises()
    expect(save.attributes('disabled')).toBeUndefined()
    expect(http.post).not.toHaveBeenCalled()
  })

  it.each([
    [failure(400, 'source_path：不能为空'), '来源目录不能为空'],
    [failure(400, '目录已被占用'), '目录已被占用'],
    [
      failure(403, '请求来源无效', 'REQUEST_ORIGIN_INVALID'),
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    ],
    [
      failure(403, '请求安全校验失败', 'CSRF_TOKEN_INVALID'),
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    ],
  ])('保存失败保留输入且不跳转：%s', async (error, message) => {
    const http = createHTTP()
    http.post.mockRejectedValue(error)
    const wrapper = await mountPage(AppScrapePathForm, http)
    const item = wrapper
      .findAllComponents(ElFormItem)
      .find((item) => item.props('prop') === 'file_name_template')!
    await item.get('input').setValue('keep {title}')
    await clickButton(wrapper, '保存修改')

    expect(http.post).toHaveBeenCalledTimes(1)
    expect(http.post).toHaveBeenCalledWith(
      '/api/scrape/paths',
      expect.objectContaining({ id: 12, file_name_template: 'keep {title}', max_threads: 5 }),
      expect.any(Object),
    )
    expect(http.post.mock.calls[0]![1]).not.toHaveProperty('source_type')
    expect(item.get<HTMLInputElement>('input').element.value).toBe('keep {title}')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(message)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(router.replace).not.toHaveBeenCalled()
    expect(router.back).not.toHaveBeenCalled()
    expect(console.error).toHaveBeenCalledWith(
      '编辑刮削目录失败',
      expect.objectContaining({ status: error.response.status }),
    )
  })

  it('请求失败不执行保存后的跳转', async () => {
    const http = createHTTP()
    http.post.mockResolvedValue({
      status: 500,
      data: {
        status: 500,
        message: '目录已被占用',
        data: null,
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
    })
    const wrapper = await mountPage(AppScrapePathForm, http)
    await clickButton(wrapper, '保存修改')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('目录已被占用')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(router.replace).not.toHaveBeenCalled()
  })

  it('合法空响应保存成功后返回列表', async () => {
    const wrapper = await mountPage(AppScrapePathForm)
    await clickButton(wrapper, '保存修改')
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('编辑刮削目录成功')
    expect(router.replace).toHaveBeenCalledExactlyOnceWith({ name: 'scrape-paths' })
  })

  it('目录已保存但定时应用失败仍返回列表，保留本次 AI 提示词和定时设置', async () => {
    const http = createHTTP({ ...directory, enable_ai: 'assist' })
    const warning = '设置已保存，但定时任务应用失败，请重新保存重试'
    http.post.mockResolvedValue({
      status: 200,
      data: { status: 200, data: null, message: '服务器确认已保存测试目录', warnings: [warning] },
    })
    const wrapper = await mountPage(AppScrapePathForm, http)
    const fields = wrapper.findAllComponents(ElFormItem)
    const prompt = fields.find((item) => item.props('prop') === 'ai_prompt')!.get('textarea')
    await prompt.setValue(' 保留自定义提示词 ')
    await fields
      .find((item) => item.props('prop') === 'enable_cron')!
      .get('[role="switch"]')
      .trigger('click')
    await clickButton(wrapper, '保存修改')

    expect(http.post).toHaveBeenCalledWith(
      '/api/scrape/paths',
      expect.objectContaining({
        id: 12,
        enable_ai: 'assist',
        ai_prompt: ' 保留自定义提示词 ',
        enable_cron: true,
        cron_expression: directory.cron_expression,
      }),
      expect.any(Object),
    )
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(
      `服务器确认已保存测试目录；${warning}`,
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(router.replace).toHaveBeenCalledExactlyOnceWith({ name: 'scrape-paths' })
  })

  it('Cron 验证保留修剪规则，安全校验失败不覆盖已输入表达式或描述', async () => {
    const http = createHTTP({ ...directory, enable_cron: true })
    http.post.mockRejectedValue(failure(403, '请求安全校验失败', 'CSRF_TOKEN_INVALID'))
    const wrapper = await mountPage(AppScrapePathForm, http)
    const item = wrapper
      .findAllComponents(ElFormItem)
      .find((item) => item.props('prop') === 'cron_expression')!
    await item.get('input').setValue(' 0 3 * * * ')
    await flushPromises()

    expect(http.post).toHaveBeenCalledExactlyOnceWith('/api/cron/validate', {
      cron_expression: '0 3 * * *',
    })
    expect(item.get<HTMLInputElement>('input').element.value).toBe(' 0 3 * * * ')
    expect(wrapper.get('.cron-description').text()).toBe('每小时')
    expect(ElMessage.warning).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    )
  })

  it.each(['cancel', 'handled'])('保存请求 %s 静默结束且不跳转', async (kind) => {
    const error = kind === 'cancel' ? new CanceledError() : failure(401)
    if (kind === 'handled') markAuthInvalidationHandled(error)
    const http = createHTTP()
    http.post.mockRejectedValue(error)
    const wrapper = await mountPage(AppScrapePathForm, http)
    await clickButton(wrapper, '保存修改')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
    expect(router.replace).not.toHaveBeenCalled()
  })
})

describe('刮削目录实时刷新', () => {
  const emitItems = (count = 1) => {
    const listener = realtimeListeners.get('scraper_item_complete')
    expect(listener).toBeDefined()
    for (let index = 0; index < count; index += 1) listener!.callback()
  }
  const reconnect = () => {
    const callback = realtimeListeners.get('scraper_task_start')?.onReconnect
    expect(callback).toBeDefined()
    callback!()
  }
  const pathReadCount = (http: ReturnType<typeof createHTTP>) =>
    http.get.mock.calls.filter(([url]) => url.endsWith('/scrape/paths')).length

  it('密集事件只保留一个待刷新请求，重连的全量读取优先于状态刷新', async () => {
    const first = createDeferred<ReturnType<typeof success>>()
    const second = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP()
    const wrapper = await mountPage(AppScrapePaths, http)
    http.get.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)

    emitItems(20)
    reconnect()
    realtimeListeners.get('scraper_task_complete')!.callback()
    realtimeListeners.get('scraper_task_start')!.callback()
    expect(pathReadCount(http)).toBe(2)
    first.resolve(success([{ ...directory, is_running: 2 }]))
    await flushPromises()
    expect(pathReadCount(http)).toBe(3)
    expect(wrapper.text()).toContain('停止')

    second.resolve(success([{ ...directory, source_path: '/latest', is_running: 0 }]))
    await flushPromises()
    expect(wrapper.text()).toContain('/latest')
    expect(wrapper.text()).not.toContain('/media')
    expect(pathReadCount(http)).toBe(3)
  })

  it('首次快照在途时也合并事件，快照成功后补一次状态读取', async () => {
    const first = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP()
    http.get.mockReturnValueOnce(first.promise)
    const wrapper = await mountPage(AppScrapePaths, http)
    emitItems(20)
    expect(pathReadCount(http)).toBe(1)
    first.resolve(success([{ ...directory, is_running: 2 }]))
    await flushPromises()
    expect(pathReadCount(http)).toBe(2)
    expect(wrapper.text()).toContain('/media')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('连续状态和快照读取失败只提示一次并保留目录，恢复后新故障再次提示', async () => {
    const http = createHTTP()
    const wrapper = await mountPage(AppScrapePaths, http)
    const get = http.get.getMockImplementation()!
    http.get.mockRejectedValue(failure(403, '请求安全校验失败', 'CSRF_TOKEN_INVALID'))
    emitItems(20)
    await flushPromises()
    reconnect()
    await flushPromises()
    emitItems()
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledTimes(1)
    expect(console.error).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('/media')

    http.get.mockImplementation(get)
    emitItems()
    await flushPromises()
    http.get.mockRejectedValue(failure(403, '请求来源无效', 'REQUEST_ORIGIN_INVALID'))
    emitItems()
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledTimes(2)
    expect(ElMessage.error).toHaveBeenLastCalledWith(
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    )
    expect(wrapper.text()).toContain('/media')
  })

  it.each(['cancelled', 'handled'])('后台读取 %s 静默，不占用下一次故障提示', async (kind) => {
    const http = createHTTP()
    const wrapper = await mountPage(AppScrapePaths, http)
    const error = kind === 'cancelled' ? new CanceledError() : failure(401)
    if (kind === 'handled') markAuthInvalidationHandled(error)
    http.get.mockRejectedValueOnce(error)
    emitItems()
    await flushPromises()
    expect(wrapper.text()).toContain('/media')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()

    http.get.mockRejectedValueOnce(failure(400, '目录状态读取失败'))
    emitItems()
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('目录状态读取失败')
  })

  it.each(['success', 'failure'])(
    '卸载后旧读取 %s 不更新页面、不提示或补发刷新',
    async (result) => {
      const pending = createDeferred<ReturnType<typeof success>>()
      const http = createHTTP()
      const wrapper = await mountPage(AppScrapePaths, http)
      http.get.mockReturnValueOnce(pending.promise)
      emitItems(20)
      const readsBeforeUnmount = pathReadCount(http)
      wrapper.unmount()
      if (result === 'success') pending.resolve(success([{ ...directory, is_running: 2 }]))
      else
        pending.resolve({
          status: 500,
          data: {
            status: 500,
            data: null,
            message: '请求处理失败',
            instance: '/request-errors/ComponentTestFailure0001',
            error_code: 'TEST_REQUEST_FAILED',
          },
        })
      await flushPromises()
      emitItems()
      reconnect()
      await flushPromises()
      expect(pathReadCount(http)).toBe(readsBeforeUnmount)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )
})

describe('刮削目录列表', () => {
  it.each([
    [0, '启动刮削', 'start'],
    [2, '停止刮削', 'stop'],
  ] as const)('状态 %s 操作的业务失败不误报成功', async (is_running, label, action) => {
    const http = createHTTP({ ...directory, is_running })
    http.post.mockResolvedValue({
      status: 500,
      data: {
        status: 500,
        message: '任务状态冲突',
        data: null,
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
    })
    const wrapper = await mountPage(AppScrapePaths, http)
    if (action === 'stop') await confirmStop(wrapper)
    else await clickButton(wrapper, label)
    expect(http.post).toHaveBeenCalledExactlyOnceWith(`/api/scrape/paths/${action}`, { id: 12 })
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('任务状态冲突')
    expect(wrapper.get(`button[aria-label="${label}"]`).classes()).not.toContain('is-loading')
  })

  it.each(['button', 'escape'] as const)(
    '停止刮削使用就地气泡确认，通过 %s 取消不发送请求且不弹 ElMessageBox',
    async (mode) => {
      const confirmSpy = vi.spyOn(ElMessageBox, 'confirm')
      const http = createHTTP({ ...directory, is_running: 2 })
      const wrapper = await mountPage(AppScrapePaths, http)
      await clickButton(wrapper, '停止刮削')
      if (mode === 'button') {
        const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="停止"]')
        expect(popover, '停止确认气泡').toBeTruthy()
        const cancel = Array.from(popover!.querySelectorAll('button')).find(
          (button) => button.textContent?.trim() === '取消',
        )!
        cancel.click()
      } else {
        window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      }
      await flushPromises()
      expect(confirmSpy).not.toHaveBeenCalled()
      expect(http.post).not.toHaveBeenCalled()
    },
  )

  it('toggleCron 与启动/停止在途时显示 loading 并防止重入重复请求', async () => {
    const cronDeferred = createDeferred<ReturnType<typeof success>>()
    const startDeferred = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP({ ...directory, enable_cron: false, is_running: 0 })
    http.post.mockImplementation((url) =>
      url.endsWith('/toggle-cron') ? cronDeferred.promise : startDeferred.promise,
    )
    const wrapper = await mountPage(AppScrapePaths, http)

    const cronSwitch = wrapper.getComponent(ElSwitch)
    await cronSwitch.get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(cronSwitch.props('loading')).toBe(true)
    await cronSwitch.get('[role="switch"]').trigger('click')
    cronSwitch.vm.$emit('change', false)
    await flushPromises()
    expect(http.post.mock.calls.filter(([url]) => url.endsWith('/toggle-cron'))).toHaveLength(1)
    cronDeferred.resolve(success())
    await flushPromises()
    expect(cronSwitch.props('loading')).toBe(false)

    const startBtn = wrapper.get('button[aria-label="启动刮削"]')
    await startBtn.trigger('click')
    await flushPromises()
    expect(startBtn.classes()).toContain('is-loading')
    await startBtn.trigger('click')
    await flushPromises()
    expect(http.post.mock.calls.filter(([url]) => url.endsWith('/start'))).toHaveLength(1)
    startDeferred.resolve(success())
    await flushPromises()
    expect(startBtn.classes()).not.toContain('is-loading')
  })

  it('停止刮削在途时显示 loading 并防止重入', async () => {
    const stopDeferred = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP({ ...directory, is_running: 2 })
    http.post.mockReturnValue(stopDeferred.promise)
    const wrapper = await mountPage(AppScrapePaths, http)

    await confirmStop(wrapper)
    const stopBtn = wrapper.get('button[aria-label="停止刮削"]')
    expect(stopBtn.classes()).toContain('is-loading')
    await stopBtn.trigger('click')
    await flushPromises()
    expect(http.post).toHaveBeenCalledTimes(1)
    stopDeferred.resolve(success())
    await flushPromises()
    expect(stopBtn.classes()).not.toContain('is-loading')
  })

  it('卡片辅助工具按钮统一为中性圆形按钮', async () => {
    const http = createHTTP({ ...directory, source_type: '115' })
    const wrapper = await mountPage(AppScrapePaths, http)
    const editBtn = wrapper.get('button[aria-label="编辑刮削目录"]')
    const relationBtn = wrapper.get('button[aria-label="关联同步目录"]')
    const deleteBtn = wrapper.get('button[aria-label="删除刮削目录"]')
    expect(editBtn.classes()).toContain('qms-card-tool')
    expect(editBtn.classes()).toContain('is-circle')
    expect(relationBtn.classes()).toContain('qms-card-tool')
    expect(deleteBtn.classes()).toContain('qms-card-tool')
    expect(deleteBtn.classes()).toContain('qms-card-tool--danger')
  })

  it('删除失败保留目录且不刷新列表', async () => {
    const confirmSpy = vi.spyOn(ElMessageBox, 'confirm')
    const http = createHTTP()
    http.delete.mockResolvedValue({
      status: 500,
      data: {
        status: 500,
        data: null,
        message: '请求处理失败',
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
    })
    const wrapper = await mountPage(AppScrapePaths, http)
    await confirmDelete(wrapper)
    expect(confirmSpy).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('/media')
    expect(http.get).toHaveBeenCalledTimes(2)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('请求处理失败')
  })

  it.each(['button', 'escape'] as const)(
    '删除刮削目录使用就地气泡确认，通过 %s 取消不发送请求且不弹 ElMessageBox',
    async (mode) => {
      const confirmSpy = vi.spyOn(ElMessageBox, 'confirm')
      const http = createHTTP()
      const wrapper = await mountPage(AppScrapePaths, http)
      await clickButton(wrapper, '删除刮削目录')
      const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="删除"]')
      expect(popover, '删除确认气泡').toBeTruthy()
      if (mode === 'button') {
        const cancel = Array.from(popover!.querySelectorAll('button')).find(
          (button) => button.textContent?.trim() === '取消',
        )!
        cancel.click()
      } else {
        window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      }
      await flushPromises()
      expect(confirmSpy).not.toHaveBeenCalled()
      expect(http.delete).not.toHaveBeenCalled()
    },
  )

  it('删除刮削目录在途时显示 loading、禁用按钮并防止重入', async () => {
    const deleteDeferred = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP()
    http.delete.mockReturnValueOnce(deleteDeferred.promise)
    const wrapper = await mountPage(AppScrapePaths, http)

    await confirmDelete(wrapper)
    const deleteBtn = wrapper.get('button[aria-label="删除刮削目录"]')
    expect(deleteBtn.classes()).toContain('is-loading')
    expect(deleteBtn.attributes('disabled')).toBeDefined()
    await deleteBtn.trigger('click')
    await flushPromises()
    expect(http.delete).toHaveBeenCalledTimes(1)

    deleteDeferred.resolve(success())
    await flushPromises()
    expect(deleteBtn.classes()).not.toContain('is-loading')
  })

  it('删除已提交的应用警告与后续列表读取失败分别报告', async () => {
    const confirmSpy = vi.spyOn(ElMessageBox, 'confirm')
    const http = createHTTP()
    const wrapper = await mountPage(AppScrapePaths, http)
    const warning = '目录已删除，但定时任务应用失败，请重试'
    http.delete.mockResolvedValueOnce({
      status: 200,
      data: { status: 200, data: null, warnings: [warning] },
    })
    http.get.mockRejectedValueOnce(failure(400, '目录列表读取失败'))
    await confirmDelete(wrapper)

    expect(confirmSpy).not.toHaveBeenCalled()
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(warning)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('目录列表读取失败')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('/media')
  })

  it.each([false, true])('定时开关从 %s 保存后应用失败仍保持已提交值', async (enabled) => {
    const http = createHTTP({ ...directory, enable_cron: enabled })
    const wrapper = await mountPage(AppScrapePaths, http)
    const warning = '设置已保存，但定时任务应用失败，请重新保存重试'
    http.post.mockResolvedValueOnce({
      status: 200,
      data: { status: 200, data: null, warnings: [warning] },
    })
    await wrapper.get('[role="switch"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe(String(!enabled))
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(warning)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('定时任务切换失败回退开关', async () => {
    const http = createHTTP()
    http.post.mockRejectedValue(failure(403, '请求安全校验失败', 'CSRF_TOKEN_INVALID'))
    const wrapper = await mountPage(AppScrapePaths, http)
    await wrapper.get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('false')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    )
  })

  it('关联保存失败保持弹窗和已选目录', async () => {
    const http = createHTTP({ ...directory, source_type: '115' })
    http.post.mockResolvedValue({
      status: 500,
      data: {
        status: 500,
        data: null,
        message: '请求处理失败',
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
    })
    const wrapper = await mountPage(AppScrapePaths, http)
    await clickButton(wrapper, '关联同步目录')
    const dialog = wrapper.findComponent(ElDialog)
    await clickButton(dialog, '保存关联')
    expect(http.post).toHaveBeenCalledExactlyOnceWith('/api/scrape/sync-paths', {
      scrape_path_id: 12,
      sync_path_ids: [8],
    })
    expect(dialog.props('modelValue')).toBe(true)
    expect(wrapper.findComponent(ElSelect).props('modelValue')).toEqual([8])
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('请求处理失败')
  })

  it('关联候选目录查询保留来源参数并按公共策略提示失败', async () => {
    const http = createHTTP({ ...directory, source_type: '115' })
    const get = http.get.getMockImplementation()!
    http.get.mockImplementation((url) =>
      url.endsWith('/sync/path-list')
        ? Promise.reject(failure(403, 'internal secret', 'REQUEST_ORIGIN_INVALID'))
        : get(url),
    )
    const wrapper = await mountPage(AppScrapePaths, http)
    await clickButton(wrapper, '关联同步目录')

    expect(http.get).toHaveBeenCalledWith('/api/sync/path-list', {
      params: { page: 1, page_size: 9999, source_type: '115' },
    })
    expect(wrapper.findComponent(ElDialog).props('modelValue')).toBe(true)
    expect(wrapper.findComponent(ElSelect).props('modelValue')).toEqual([])
    expect(wrapper.findComponent(ElDialog).text()).toContain(
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    )
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it.each(['/sync/path-list', '/scrape/sync-paths'])(
    '%s 仍在加载时禁止提交未知关联',
    async (endpoint) => {
      const pending = createDeferred<ReturnType<typeof success>>()
      const http = createHTTP({ ...directory, source_type: '115' })
      const get = http.get.getMockImplementation()!
      http.get.mockImplementation((url, config) =>
        url.endsWith(endpoint) ? pending.promise : get(url, config),
      )
      const wrapper = await mountPage(AppScrapePaths, http)
      await clickButton(wrapper, '关联同步目录')
      const dialog = wrapper.findComponent(ElDialog)
      const confirm = dialog.findAll('button').find((button) => button.text() === '保存关联')!
      expect(confirm.attributes('disabled')).toBeDefined()
      expect(dialog.findComponent(ElSelect).props('disabled')).toBe(true)
      await confirm.trigger('click')
      expect(http.post).not.toHaveBeenCalled()
      pending.resolve(endpoint === '/sync/path-list' ? success({ list: [] }) : success([8]))
      await flushPromises()
      expect(confirm.attributes('disabled')).toBeUndefined()
    },
  )

  it.each(['/sync/path-list', '/scrape/sync-paths'])(
    '%s 加载失败禁止保存，重新加载成功后允许明确清空关联',
    async (endpoint) => {
      let failed = true
      const http = createHTTP({ ...directory, source_type: '115' })
      const get = http.get.getMockImplementation()!
      http.get.mockImplementation((url, config) =>
        failed && url.endsWith(endpoint)
          ? Promise.reject(failure(403, '请求安全校验失败', 'CSRF_TOKEN_INVALID'))
          : get(url, config),
      )
      const wrapper = await mountPage(AppScrapePaths, http)
      await clickButton(wrapper, '关联同步目录')
      const dialog = wrapper.findComponent(ElDialog)
      expect(dialog.text()).toContain('请求安全校验失败')
      const confirm = dialog.findAll('button').find((button) => button.text() === '保存关联')!
      expect(confirm.attributes('disabled')).toBeDefined()
      await confirm.trigger('click')
      expect(http.post).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()

      failed = false
      await clickButton(dialog, '重新加载')
      expect(confirm.attributes('disabled')).toBeUndefined()
      expect(dialog.text()).not.toContain('请求安全校验失败')
      expect(dialog.findComponent(ElSelect).props('modelValue')).toEqual([8])
      dialog.findComponent(ElSelect).vm.$emit('update:modelValue', [])
      await flushPromises()
      await clickButton(dialog, '保存关联')
      expect(http.post).toHaveBeenCalledExactlyOnceWith('/api/scrape/sync-paths', {
        scrape_path_id: 12,
        sync_path_ids: [],
      })
    },
  )

  it.each(['success', 'failure'])(
    '关闭后打开另一目录，旧关联查询 %s 不能覆盖新选择或提示',
    async (result) => {
      const pending = createDeferred<ReturnType<typeof success>>()
      const http = createHTTP({ ...directory, source_type: '115' })
      const get = http.get.getMockImplementation()!
      http.get.mockImplementation((url, config) => {
        if (url.endsWith('/scrape/paths'))
          return Promise.resolve(
            success([
              { ...directory, source_type: '115' },
              { ...directory, id: 13, source_type: '115' },
            ]),
          )
        if (url.endsWith('/scrape/sync-paths'))
          return config?.params?.scrape_path_id === 12
            ? pending.promise
            : Promise.resolve(success([9]))
        return get(url, config)
      })
      const wrapper = await mountPage(AppScrapePaths, http)
      const openButtons = wrapper
        .findAll('button')
        .filter((button) => button.attributes('aria-label') === '关联同步目录')
      await openButtons[0]!.trigger('click')
      await flushPromises()
      const dialog = wrapper.findComponent(ElDialog)
      await clickButton(dialog, '取消')
      await openButtons[1]!.trigger('click')
      await flushPromises()
      expect(dialog.findComponent(ElSelect).props('modelValue')).toEqual([9])
      if (result === 'success') pending.resolve(success([8]))
      else
        pending.resolve({
          status: 403,
          data: {
            status: 403,
            data: null,
            message: '请求处理失败',
            instance: '/request-errors/ComponentTestFailure0001',
            error_code: 'CSRF_TOKEN_INVALID',
          },
        } as ReturnType<typeof success>)
      await flushPromises()
      expect(dialog.findComponent(ElSelect).props('modelValue')).toEqual([9])
      expect(dialog.text()).not.toContain('请求安全校验失败')
      expect(ElMessage.error).not.toHaveBeenCalled()
      await clickButton(dialog, '保存关联')
      expect(http.post).toHaveBeenCalledExactlyOnceWith('/api/scrape/sync-paths', {
        scrape_path_id: 13,
        sync_path_ids: [9],
      })
    },
  )

  it('关闭后旧保存成功不能关闭重开的关联窗口', async () => {
    const pending = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP({ ...directory, source_type: '115' })
    http.post.mockReturnValueOnce(pending.promise)
    const wrapper = await mountPage(AppScrapePaths, http)
    await clickButton(wrapper, '关联同步目录')
    const dialog = wrapper.findComponent(ElDialog)
    await clickButton(dialog, '保存关联')
    wrapper.getComponent(DirectoryRelationDialog).vm.$emit('update:modelValue', false)
    await flushPromises()
    await clickButton(wrapper, '关联同步目录')
    pending.resolve(success())
    await flushPromises()
    expect(dialog.props('modelValue')).toBe(true)
    expect(dialog.findComponent(ElSelect).props('modelValue')).toEqual([8])
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('旧候选加载完成不能解除新窗口的加载门禁或覆盖候选', async () => {
    const first = createDeferred<ReturnType<typeof success>>()
    const second = createDeferred<ReturnType<typeof success>>()
    let calls = 0
    const http = createHTTP({ ...directory, source_type: '115' })
    const get = http.get.getMockImplementation()!
    http.get.mockImplementation((url, config) => {
      if (url.endsWith('/sync/path-list')) return ++calls === 1 ? first.promise : second.promise
      return get(url, config)
    })
    const wrapper = await mountPage(AppScrapePaths, http)
    await clickButton(wrapper, '关联同步目录')
    const dialog = wrapper.findComponent(ElDialog)
    await clickButton(dialog, '取消')
    await clickButton(wrapper, '关联同步目录')
    first.resolve(success({ list: [{ id: 7, source_type: '115', remote_path: '/old' }] }))
    await flushPromises()
    const confirm = dialog.findAll('button').find((button) => button.text() === '保存关联')!
    expect(confirm.attributes('disabled')).toBeDefined()
    expect(dialog.findComponent(ElSelect).props('loading')).toBe(true)
    expect(dialog.findComponent(ElSelect).text()).not.toContain('/old')

    second.resolve(success({ list: [{ id: 8, source_type: '115', remote_path: '/current' }] }))
    await flushPromises()
    expect(confirm.attributes('disabled')).toBeUndefined()
    expect(dialog.findComponent(ElSelect).text()).toContain('/current')
    expect(dialog.findComponent(ElSelect).text()).not.toContain('/old')
  })

  it.each(['cancelled', 'handled'])('关联读取 %s 静默且不能把未知绑定保存为空', async (kind) => {
    const error = kind === 'cancelled' ? new CanceledError() : failure(401)
    if (kind === 'handled') markAuthInvalidationHandled(error)
    const http = createHTTP({ ...directory, source_type: '115' })
    const get = http.get.getMockImplementation()!
    http.get.mockImplementation((url, config) =>
      url.endsWith('/scrape/sync-paths') ? Promise.reject(error) : get(url, config),
    )
    const wrapper = await mountPage(AppScrapePaths, http)
    await clickButton(wrapper, '关联同步目录')
    const dialog = wrapper.findComponent(ElDialog)
    const confirm = dialog.findAll('button').find((button) => button.text() === '保存关联')!
    expect(confirm.attributes('disabled')).toBeDefined()
    await confirm.trigger('click')
    expect(http.post).not.toHaveBeenCalled()
    expect(dialog.find('.el-alert--error').exists()).toBe(false)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('卸载后迟到的关联读取失败不显示错误', async () => {
    const pending = createDeferred<ReturnType<typeof success>>()
    const http = createHTTP({ ...directory, source_type: '115' })
    const get = http.get.getMockImplementation()!
    http.get.mockImplementation((url, config) =>
      url.endsWith('/scrape/sync-paths') ? pending.promise : get(url, config),
    )
    const wrapper = await mountPage(AppScrapePaths, http)
    await clickButton(wrapper, '关联同步目录')
    wrapper.unmount()
    pending.resolve({
      status: 500,
      data: {
        status: 500,
        data: null,
        message: '请求处理失败',
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
    })
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('停止触发按钮使用 warning 语义、独立定时开关具备可访问名称且关联弹窗标题统一为关联同步目录', async () => {
    const http = createHTTP({ ...directory, source_type: '115', is_running: 2 })
    const wrapper = await mountPage(AppScrapePaths, http)
    expect(wrapper.get('button[aria-label="停止刮削"]').classes()).toContain('el-button--warning')
    expect(wrapper.getComponent(ElSwitch).props('ariaLabel')).toBe('定时任务')
    expect(wrapper.find('input[role="switch"][aria-label="定时任务"]').exists()).toBe(true)

    await clickButton(wrapper, '关联同步目录')
    const dialog = wrapper.findComponent(ElDialog)
    expect(dialog.props('title')).toBe('关联同步目录')
    expect(dialog.props('width')).toBe('var(--qms-dialog-width-md)')
  })

  it('已有刮削目录刷新在途时不追加底部加载卡片', async () => {
    const http = createHTTP()
    const wrapper = await mountPage(AppScrapePaths, http)
    const pendingReload = createDeferred<ReturnType<typeof success>>()
    http.get.mockReturnValueOnce(pendingReload.promise)

    realtimeListeners.get('scraper_task_start')?.onReconnect?.()
    await flushPromises()
    expect(wrapper.findAll('.path-card')).toHaveLength(1)
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(false)

    pendingReload.resolve(success([{ ...directory }]))
    await flushPromises()
  })

  it('状态分段筛选零后端请求即时过滤，支持空筛选复位与源路径一键复制', async () => {
    const rows: ScrapePath[] = [
      { ...directory, id: 21, source_path: '/media/running', is_running: 2, enable_cron: false },
      { ...directory, id: 22, source_path: '/media/idle-cron', is_running: 0, enable_cron: true },
    ]
    const http = createHTTP()
    const baseGet = http.get.getMockImplementation()!
    http.get.mockImplementation((url, config) =>
      url.endsWith('/scrape/paths') ? Promise.resolve(success(rows)) : baseGet(url, config),
    )

    const wrapper = await mountPage(AppScrapePaths, http)
    const initialReads = http.get.mock.calls.length
    expect(wrapper.findAll('.path-card')).toHaveLength(2)

    const sourceCopyBtns = wrapper
      .findAllComponents(CopyTextButton)
      .filter((btn) => btn.props('ariaLabel') === '复制源路径')
    expect(sourceCopyBtns.map((btn) => btn.props('text'))).toEqual([
      '/media/running',
      '/media/idle-cron',
    ])

    const segmented = wrapper.getComponent(ElSegmented)
    segmented.vm.$emit('update:modelValue', 'running')
    await flushPromises()
    expect(http.get).toHaveBeenCalledTimes(initialReads)
    expect(wrapper.findAll('.path-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('/media/running')
    expect(wrapper.text()).not.toContain('/media/idle-cron')

    segmented.vm.$emit('update:modelValue', 'waiting')
    await flushPromises()
    expect(wrapper.findAll('.path-card')).toHaveLength(0)
    expect(wrapper.text()).toContain('当前状态下暂无刮削目录')
    await clickButton(wrapper, '查看全部')
    expect(wrapper.findAll('.path-card')).toHaveLength(2)

    segmented.vm.$emit('update:modelValue', 'cron')
    await flushPromises()
    expect(wrapper.findAll('.path-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('/media/idle-cron')
    expect(http.get).toHaveBeenCalledTimes(initialReads)
  })

  it.each(['success', 'failure'])(
    '卸载后删除、启停与定时切换 %s 均不弹窗或补发刷新',
    async (kind) => {
      const deletePending = createDeferred<void>()
      const startPending = createDeferred<void>()
      const cronPending = createDeferred<void>()
      const http = createHTTP({ ...directory, enable_cron: false, is_running: 0 })
      http.delete.mockImplementationOnce(async () => {
        await deletePending.promise
        if (kind === 'failure') throw failure(500, 'late delete error')
        return success()
      })
      http.post.mockImplementation(async (url) => {
        if (url.endsWith('/toggle-cron')) {
          await cronPending.promise
          if (kind === 'failure') throw failure(500, 'late cron error')
          return success()
        }
        await startPending.promise
        if (kind === 'failure') throw failure(500, 'late start error')
        return success()
      })
      const wrapper = await mountPage(AppScrapePaths, http)
      const readsBeforeActions = http.get.mock.calls.length

      await confirmDelete(wrapper)
      await wrapper.get('button[aria-label="启动刮削"]').trigger('click')
      await wrapper.get('[role="switch"]').trigger('click')
      await flushPromises()

      wrapper.unmount()
      deletePending.resolve()
      startPending.resolve()
      cronPending.resolve()
      await flushPromises()

      expect(http.get).toHaveBeenCalledTimes(readsBeforeActions)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it('卸载后停止任务与账号列表迟到失败均保持静默', async () => {
    const accountsPending = createDeferred<void>()
    const stopPending = createDeferred<void>()
    const http = createHTTP({ ...directory, is_running: 2 })
    const baseGet = http.get.getMockImplementation()!
    http.get.mockImplementation(async (url, config) => {
      if (url.endsWith('/account/list')) {
        await accountsPending.promise
        throw failure(500, 'late account error')
      }
      return baseGet(url, config)
    })
    http.post.mockImplementationOnce(async () => {
      await stopPending.promise
      throw failure(500, 'late stop error')
    })
    const wrapper = await mountPage(AppScrapePaths, http)

    await confirmStop(wrapper)
    wrapper.unmount()
    accountsPending.resolve()
    stopPending.resolve()
    await flushPromises()

    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('列表全量刷新替换行对象后仍保留按 ID 索引的定时切换锁并在失败时回滚当前行，仅刮削整理方式显示不整理', async () => {
    const cronDeferred = createDeferred<void>()
    const http = createHTTP({
      ...directory,
      scrape_type: 'only_scrape',
      rename_type: 'same',
      enable_cron: false,
    })
    http.post.mockImplementationOnce(async () => {
      await cronDeferred.promise
      throw failure(500, '切换定时任务失败')
    })
    const wrapper = await mountPage(AppScrapePaths, http)

    expect(wrapper.text()).toContain('不整理')

    const cronSwitch = () => wrapper.getComponent(ElSwitch)
    await cronSwitch().get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(cronSwitch().props('loading')).toBe(true)

    // 并发全量快照刷新替换行对象（模拟重连返回最新快照且 enable_cron 仍为 true/新对象）
    http.get.mockResolvedValueOnce(
      success([
        {
          ...directory,
          scrape_type: 'only_scrape',
          rename_type: 'same',
          enable_cron: true,
        },
      ]),
    )
    realtimeListeners.get('scraper_task_start')?.onReconnect?.()
    await flushPromises()

    // 行级锁应按 ID 保持，不因列表刷新而丢失或允许重复提交
    expect(cronSwitch().props('loading')).toBe(true)
    await cronSwitch().get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(http.post.mock.calls.filter(([url]) => url.endsWith('/toggle-cron'))).toHaveLength(1)

    // 失败时按 ID 定位当前列表行回滚开关并释放锁
    cronDeferred.resolve()
    await flushPromises()
    expect(cronSwitch().props('loading')).toBe(false)
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('false')
  })

  it('展示下次运行与上次刮削相对时间、成功/失败统计及绝对时间提示，未刮削显示尚未刮削', async () => {
    const now = Date.now()
    const lastScrapeAt = now - 3 * 3_600_000
    const nextRunAt = now + 2 * 3_600_000
    const fallbackCronRunAt = now + 30 * 60_000
    const rows: ScrapePath[] = [
      {
        ...directory,
        id: 31,
        source_path: '/media/scraped',
        enable_cron: true,
        next_run_at: nextRunAt,
        last_scrape_at: lastScrapeAt,
        scrape_success_count: 18,
        scrape_failed_count: 2,
      },
      {
        ...directory,
        id: 32,
        source_path: '/media/fallback-cron',
        enable_cron: true,
        next_cron_run_at: fallbackCronRunAt,
        last_scrape_at: 0,
      },
      {
        ...directory,
        id: 33,
        source_path: '/media/cron-off',
        enable_cron: false,
        next_run_at: nextRunAt,
        last_scrape_at: 0,
      },
    ]
    const http = createHTTP()
    const baseGet = http.get.getMockImplementation()!
    http.get.mockImplementation((url, config) =>
      url.endsWith('/scrape/paths') ? Promise.resolve(success(rows)) : baseGet(url, config),
    )

    const wrapper = await mountPage(AppScrapePaths, http)
    const cards = wrapper.findAllComponents(EntityCard)
    expect(cards).toHaveLength(3)

    expect(cards[0]!.text()).toContain('下次运行')
    expect(cards[0]!.text()).toContain('小时后')
    expect(cards[0]!.text()).toContain('上次刮削')
    expect(cards[0]!.text()).toContain('3 小时前')
    expect(cards[0]!.text()).toContain('完成 18 · 失败 2')

    const firstTooltips = cards[0]!.findAllComponents(ElTooltip)
    const nextTooltip = firstTooltips.find((t) => t.props('content') === formatDateTime(nextRunAt))
    const lastTooltip = firstTooltips.find(
      (t) => t.props('content') === formatDateTime(lastScrapeAt),
    )
    expect(nextTooltip).toBeDefined()
    expect(nextTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(nextTooltip!.props('popperOptions')).toMatchObject({ strategy: 'fixed' })
    expect(lastTooltip).toBeDefined()
    expect(lastTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(lastTooltip!.props('popperOptions')).toMatchObject({ strategy: 'fixed' })

    expect(cards[1]!.text()).toContain('下次运行')
    expect(cards[1]!.text()).toContain('分钟后')
    expect(cards[1]!.text()).toContain('尚未刮削')

    expect(cards[2]!.text()).not.toContain('下次运行')
    expect(cards[2]!.text()).toContain('尚未刮削')
  })
})
