import axios, { AxiosError, CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ElMessage, ElSelect } from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { defineComponent, nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppSyncDirectoryForm from '@/views/sync/AppSyncDirectoryForm.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import type { APIResponse } from '@/api/types'
import { createDeferred } from '../support/deferred'

const directory = {
  id: 12,
  account_id: 1,
  local_path: '/strm',
  base_cid: 'root',
  source_type: '115',
  custom_config: true,
  video_ext_arr: ['.mkv'],
  meta_ext_arr: ['.nfo'],
  exclude_name_arr: [],
  exclude_name_regex_arr: ['^keep$'],
  remote_path: '/remote',
  min_video_size_bytes: -1,
  upload_meta: -1,
  download_meta: -1,
  delete_dir: -1,
  add_path: -1,
  check_meta_mtime: -1,
  cron: '',
  enable_cron: false,
  directory_upload_enabled: false,
  strm_base_url: '',
}
const DialogStub = defineComponent({
  props: { modelValue: Boolean },
  template: '<section v-if="modelValue" role="dialog"><slot /><slot name="footer" /></section>',
})
const SelectorStub = defineComponent({
  name: 'DirectorySelector',
  emits: ['update:modelValue', 'select', 'cancel'],
  template: '<div />',
})
const failure = (code: string, status = 403) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      error_code: code ?? 'TEST_REQUEST_FAILED',
      message: 'private SQL token',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
    config: { method: 'put', url: '/api/sync/paths/12?token=private' },
  })
const mountForm = async (
  edit = true,
  readError?: unknown,
  ruleError?: unknown,
  readDirectory: Record<string, unknown> = directory,
) => {
  const getReply = vi.fn(async (url: string): Promise<unknown> => {
    if (url.endsWith('/version'))
      return { status: 200, data: { version: 'v1', date: '', isWindows: false, isRelease: false } }
    if (url.endsWith('/sync/path/12')) {
      if (readError) throw readError
      return { status: 200, data: readDirectory }
    }
    if (url.endsWith('/directory-uploads')) {
      if (ruleError) throw ruleError
      return { status: 200, data: { items: [], total: 0 } }
    }
    return { status: 200, data: [] }
  })
  const saveReply = vi.fn<() => Promise<APIResponse<unknown>>>().mockResolvedValue({
    status: 200,
    message: '',
    data: {
      sync_path: { id: 12 },
      directory_upload: { enabled: false, rules: [] },
    },
    warnings: [],
  })
  const adapter = vi.fn(async (config) => {
    const responseBody = config.method === 'get' ? await getReply(config.url) : await saveReply()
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
        path: '/sync-directory/add',
        name: 'sync-directory-add',
        component: { template: '<div />' },
      },
      {
        path: '/sync-directory/:id',
        name: 'sync-directory-edit',
        component: { template: '<div />' },
      },
      { path: '/sync-directories', name: 'sync-directories', component: { template: '<div />' } },
      {
        path: '/directory-upload/add',
        name: 'directory-upload-add',
        component: { template: '<div />' },
      },
      {
        path: '/directory-upload/edit/:id',
        name: 'directory-upload-edit',
        component: { template: '<div />' },
      },
    ],
  })
  await router.push(edit ? '/sync-directory/12' : '/sync-directory/add')
  await router.isReady()
  const replace = vi.spyOn(router, 'replace')
  const push = vi.spyOn(router, 'push')
  const wrapper = mount(AppSyncDirectoryForm, {
    attachTo: document.body,
    global: {
      plugins: [router],
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: {
        PageHeader: { template: '<div><slot name="actions" /></div>' },
        DirectorySelector: SelectorStub,
        ElDialog: DialogStub,
      },
    },
  })
  await flushPromises()
  const submit = async () => {
    await wrapper
      .findAll('button')
      .find((item) => item.text() === (edit ? '保存修改' : '确定添加'))!
      .trigger('click')
    await flushPromises()
  }
  return { wrapper, adapter, saveReply, getReply, replace, push, submit }
}
const field = (wrapper: VueWrapper, label: string) =>
  wrapper
    .findAll('.el-form-item')
    .find((item) => item.find('.el-form-item__label').text() === label)!
const fillNewForm = async (wrapper: VueWrapper) => {
  const source = wrapper.findComponent(ElSelect)
  source.vm.$emit('update:modelValue', 'local')
  source.vm.$emit('change', 'local')
  await nextTick()
  for (const [label, path] of [
    ['来源路径', '/remote'],
    ['目标路径', '/strm'],
  ]) {
    await field(wrapper, label!).get('button').trigger('click')
    const selector = wrapper.findComponent(SelectorStub)
    selector.vm.$emit('update:modelValue', { id: path, path, name: path })
    await nextTick()
    selector.vm.$emit('select')
    await nextTick()
  }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => vi.restoreAllMocks())

describe('同步目录表单错误行为', () => {
  it('重载和重新选择特殊根时保留组件，预览使用服务端本地路径', async () => {
    const rootParts = [{ file_id: 'root', file_name: 'Movies/A' }]
    const { wrapper, adapter, submit } = await mountForm(true, undefined, undefined, {
      ...directory,
      remote_path: 'Movies/A',
      root_path_parts: rootParts,
      root_local_path: 'Movies／A',
    })
    expect((field(wrapper, 'STRM 存放目录').get('input').element as HTMLInputElement).value).toBe(
      '/strm/Movies／A',
    )
    await submit()
    let writes = adapter.mock.calls.filter(([config]) => config.method === 'put')
    expect(JSON.parse(writes.at(-1)![0].data).sync_path.root_path_parts).toEqual(rootParts)

    await field(wrapper, '来源路径').get('button').trigger('click')
    const selector = wrapper.findComponent(SelectorStub)
    selector.vm.$emit('update:modelValue', {
      id: 'next',
      name: 'Next\\2026',
      path: 'Next\\2026',
      root_path_parts: [{ file_id: 'next', file_name: 'Next\\2026' }],
      local_relative_path: 'Next＼2026',
    })
    await nextTick()
    selector.vm.$emit('select')
    await nextTick()
    expect((field(wrapper, 'STRM 存放目录').get('input').element as HTMLInputElement).value).toBe(
      '/strm/Next＼2026',
    )
    await submit()
    writes = adapter.mock.calls.filter(([config]) => config.method === 'put')
    expect(JSON.parse(writes.at(-1)![0].data).sync_path.root_path_parts).toEqual([
      { file_id: 'next', file_name: 'Next\\2026' },
    ])
  })

  it('业务失败保留输入、显示安全字段错误且不导航', async () => {
    const { wrapper, saveReply, replace, submit } = await mountForm()
    saveReply.mockResolvedValueOnce({
      status: 400,
      message: '参数校验失败',
      data: null,
      error_code: 'INVALID_REQUEST',
      instance: '/request-errors/ComponentTestFailure0001',
      field_errors: [
        { field: 'exclude_name_regex_arr[0]', message: '正则表达式无效：private token' },
      ],
    })
    await submit()
    expect(saveReply).toHaveBeenCalledOnce()
    await vi.waitFor(() => expect(wrapper.text()).toContain('第 1 条：正则表达式无效'))
    expect(wrapper.text()).not.toContain('private')
    expect((field(wrapper, '目标路径').get('input').element as HTMLInputElement).value).toBe(
      '/strm',
    )
    expect(ElMessage.error).toHaveBeenCalledWith('参数校验失败')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it.each([
    ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
    ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
  ])('%s 正确显示且不跳转', async (code, text) => {
    const { saveReply, submit, replace } = await mountForm()
    saveReply.mockRejectedValueOnce(failure(code))
    await submit()
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining(text))
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
  })

  it('取消、已处理 401 不提示、不导航', async () => {
    const { saveReply, submit, replace } = await mountForm()
    const handled = failure('SESSION_INVALID', 401)
    markAuthInvalidationHandled(handled)
    for (const error of [new CanceledError(), handled]) {
      saveReply.mockRejectedValueOnce(error)
      await submit()
    }
    expect(saveReply).toHaveBeenCalledTimes(2)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('新增超时及幂等冲突不自动重试或换键；成功保留警告并导航', async () => {
    const { wrapper, saveReply, adapter, submit, replace } = await mountForm(false)
    await fillNewForm(wrapper)
    saveReply.mockRejectedValueOnce(new AxiosError('private', 'ETIMEDOUT'))
    await submit()
    expect(saveReply).toHaveBeenCalledTimes(1)
    expect(replace).not.toHaveBeenCalled()
    saveReply.mockResolvedValueOnce({
      status: 409,
      message: '相同幂等键的创建请求正在处理',
      error_code: 'IDEMPOTENCY_CONFLICT',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await submit()
    expect(saveReply).toHaveBeenCalledTimes(2)
    expect(replace).not.toHaveBeenCalled()
    saveReply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: {
        sync_path: { id: 12 },
        directory_upload: { enabled: false, rules: [] },
      },
      warnings: ['同步目录已保存，但重载定时同步任务失败'],
    })
    await submit()
    const writes = adapter.mock.calls.filter(([config]) => config.method === 'post')
    expect(writes).toHaveLength(3)
    expect(new Set(writes.map(([config]) => config.headers.get('Idempotency-Key'))).size).toBe(1)
    expect(writes[0]![0].headers.get('Idempotency-Key')).toBeTruthy()
    expect(ElMessage.warning).toHaveBeenCalledWith('同步目录已保存，但重载定时同步任务失败')
    expect(ElMessage.success).toHaveBeenCalledOnce()
    expect(replace).toHaveBeenCalledWith({ name: 'sync-directories' })
  })

  it('已绑定目录监控读取失败展示独立重试入口且不阻塞同步目录保存，重试后可展示并快捷操作', async () => {
    const loadedRule = {
      id: 7,
      sync_path_id: 12,
      account_id: 1,
      name: '电影下载监控',
      source_type: '115',
      enabled: true,
      monitor_path: '/watch',
      remote_root_path: '/remote',
      remote_root_id: 'root',
      recursive: true,
      watch_mode: 'auto',
      upload_metadata: false,
      startup_scan_enabled: true,
      processed_cache_ttl_seconds: 600,
      delete_source_after_success: false,
      overwrite_mode: 'skip_same',
      ignore_patterns: [],
    }
    const { wrapper, getReply, saveReply, push, submit, adapter } = await mountForm(
      true,
      undefined,
      failure('REQUEST_ORIGIN_INVALID'),
    )
    const saveBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '保存修改')!
    const retryBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '重新加载')!
    expect(wrapper.find('.bound-uploads-card').exists()).toBe(true)
    expect(wrapper.find('.qms-settings-feedback-alert').exists()).toBe(true)
    expect(wrapper.get('.qms-settings-feedback-alert').text()).toContain('加载已绑定目录监控失败')
    expect(wrapper.get('.qms-settings-feedback-alert').text()).toContain('访问地址校验失败')
    expect(retryBtn).toBeDefined()
    expect(saveBtn.attributes('disabled')).toBeUndefined()

    // 点击重新加载成功后展示已绑定规则，并支持编辑、新建并绑定与解绑
    getReply.mockResolvedValueOnce({ status: 200, data: { items: [loadedRule], total: 1 } })
    await retryBtn.trigger('click')
    await flushPromises()

    expect(wrapper.find('.qms-settings-feedback-alert').exists()).toBe(false)
    expect(wrapper.get('.bound-uploads-card').text()).toContain('电影下载监控')
    expect(wrapper.get('.bound-uploads-card').text()).toContain('/watch')

    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '新建并绑定')!
      .trigger('click')
    expect(push).toHaveBeenCalledWith({
      name: 'directory-upload-add',
      query: { sync_path_id: '12' },
    })

    await wrapper
      .get('.bound-uploads-card')
      .findAll('button')
      .find((btn) => btn.text().trim() === '编辑')!
      .trigger('click')
    expect(push).toHaveBeenCalledWith({
      name: 'directory-upload-edit',
      params: { id: 7 },
    })

    // 解绑已绑定规则
    saveReply.mockResolvedValueOnce({
      status: 200,
      message: '已解绑为独立监控规则',
      data: { ...loadedRule, sync_path_id: null },
      warnings: [],
    })
    await wrapper
      .get('.bound-uploads-card')
      .findAll('button')
      .find((btn) => btn.text().trim() === '解绑')!
      .trigger('click')
    await flushPromises()
    const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="解绑"]')
    expect(popover).toBeTruthy()
    Array.from(popover!.querySelectorAll('button'))
      .find((btn) => btn.textContent?.trim() === '确定解绑')!
      .click()
    await flushPromises()
    expect(
      adapter.mock.calls.some(
        ([config]) => config.method === 'post' && config.url === '/api/directory-uploads/7/unbind',
      ),
    ).toBe(true)
    expect(wrapper.get('.bound-uploads-card').text()).not.toContain('电影下载监控')

    // 保存同步目录时 directory_upload 始终提交 null
    await submit()
    const write = adapter.mock.calls.find(([config]) => config.method === 'put')![0]
    expect(JSON.parse(write.data).directory_upload).toBeNull()
  })

  it('轻量绑定弹窗可加载兼容的独立规则并提交绑定', async () => {
    const unboundRule = {
      id: 9,
      sync_path_id: null,
      account_id: 1,
      name: '独立下载目录',
      source_type: '115',
      enabled: true,
      monitor_path: '/dl/movies',
      remote_root_path: '/remote/movies',
      remote_root_id: 'cid-9',
      recursive: true,
      watch_mode: 'auto',
      upload_metadata: false,
      startup_scan_enabled: true,
      processed_cache_ttl_seconds: 600,
      delete_source_after_success: false,
      overwrite_mode: 'skip_same',
      ignore_patterns: [],
    }
    const { wrapper, getReply, saveReply, adapter } = await mountForm(true)
    getReply.mockResolvedValueOnce({ status: 200, data: { items: [unboundRule], total: 1 } })
    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '绑定已有独立规则')!
      .trigger('click')
    await flushPromises()

    const dialog = wrapper.get('[role="dialog"]')
    const select = dialog.getComponent(ElSelect)
    select.vm.$emit('update:modelValue', 9)
    await nextTick()

    saveReply.mockResolvedValueOnce({
      status: 200,
      message: '已绑定到同步目录',
      data: { ...unboundRule, sync_path_id: 12 },
      warnings: [],
    })
    getReply.mockResolvedValueOnce({
      status: 200,
      data: { items: [{ ...unboundRule, sync_path_id: 12 }], total: 1 },
    })
    await dialog
      .findAll('button')
      .find((btn) => btn.text().trim() === '确定绑定')!
      .trigger('click')
    await flushPromises()

    const bindCall = adapter.mock.calls.find(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads/9/bind',
    )
    expect(bindCall).toBeDefined()
    expect(JSON.parse(bindCall![0].data)).toEqual({ sync_path_id: 12 })
    expect(wrapper.get('.bound-uploads-card').text()).toContain('独立下载目录')
  })

  it('详情读取取消保留页面且不提示、不导航', async () => {
    const { replace } = await mountForm(true, new CanceledError())
    expect(replace).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('Cron 预览保留参数，安全校验失败不误报为表达式错误', async () => {
    const { wrapper, getReply, adapter } = await mountForm()
    const cron = field(wrapper, '定时同步表达式').get('input')
    getReply.mockResolvedValueOnce({ status: 200, data: ['2026-08-01 00:00:00'] })
    await cron!.setValue('0 0 * * *')
    await cron!.trigger('blur')
    await flushPromises()
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('2026-08-01 00:00:00')

    getReply.mockRejectedValueOnce(failure('CSRF_TOKEN_INVALID'))
    await cron!.setValue('  @daily  ')
    await cron!.trigger('blur')
    await flushPromises()
    expect(adapter.mock.calls.at(-1)![0].params).toEqual({ cron: '  @daily  ' })
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('请求安全校验失败'))
  })
  it('导入全局设置失败保留已有扩展名，不显示导入成功', async () => {
    const { wrapper, getReply } = await mountForm()
    getReply.mockRejectedValueOnce(failure('REQUEST_ORIGIN_INVALID'))
    await wrapper
      .findAll('button')
      .find((item) => item.text() === '导入全局设置')!
      .trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('.mkv')
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('访问地址校验失败'))
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('提交保存前先执行表单校验，必填目录未填写时不发起保存请求', async () => {
    const { saveReply, submit, replace } = await mountForm(false)
    await submit()
    expect(saveReply).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
  })

  it('返回按钮文案统一为“返回同步目录”，Cron 预览受请求代次与卸载守卫保护', async () => {
    const { wrapper, getReply } = await mountForm()
    expect(wrapper.text()).toContain('返回同步目录')
    expect(wrapper.text()).not.toContain('返回 STRM 同步目录')

    const cron = field(wrapper, '定时同步表达式').get('input')
    const staleSuccess = createDeferred<unknown>()
    const latestSuccess = createDeferred<unknown>()
    getReply.mockReturnValueOnce(staleSuccess.promise).mockReturnValueOnce(latestSuccess.promise)

    await cron.setValue('0 1 * * *')
    await cron.trigger('blur')
    await cron.setValue('0 2 * * *')
    await cron.trigger('blur')

    latestSuccess.resolve({ status: 200, data: ['2026-08-02 02:00:00'] })
    await flushPromises()
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('2026-08-02 02:00:00')

    // 旧请求晚到不覆写当前 Cron 预览
    staleSuccess.resolve({ status: 200, data: ['2099-01-01 01:00:00'] })
    await flushPromises()
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('2026-08-02 02:00:00')
    expect(wrapper.text()).not.toContain('2099-01-01 01:00:00')

    // 清空输入使在途请求失效
    const clearedPending = createDeferred<void>()
    getReply.mockImplementationOnce(async () => {
      await clearedPending.promise
      throw new AxiosError('stale clear failure', 'ERR_NETWORK')
    })
    await cron.setValue('0 3 * * *')
    await cron.trigger('blur')
    await cron.setValue('')
    clearedPending.resolve()
    await flushPromises()
    expect(wrapper.find('.qms-cron-preview__times').exists()).toBe(false)
    expect(ElMessage.error).not.toHaveBeenCalled()

    // 卸载时使在途请求失效，不弹过期错误提示
    const unmountPending = createDeferred<void>()
    getReply.mockImplementationOnce(async () => {
      await unmountPending.promise
      throw new AxiosError('late unmount failure', 'ERR_NETWORK')
    })
    await cron.setValue('0 4 * * *')
    await cron.trigger('blur')
    wrapper.unmount()
    unmountPending.resolve()
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it.each(['success', 'failure'] as const)(
    '保存期间卸载页面后，%s 响应不再触发提示或 router.replace 跳转',
    async (outcome) => {
      const { wrapper, saveReply, replace, submit } = await mountForm()
      const pending = createDeferred<APIResponse<unknown>>()
      saveReply.mockReturnValueOnce(pending.promise)

      await submit()
      wrapper.unmount()

      if (outcome === 'success') {
        pending.resolve({
          status: 200,
          message: '',
          data: {
            sync_path: { id: 12 },
            directory_upload: { enabled: false, rules: [] },
          },
          warnings: ['不应弹出的警告'],
        })
      } else {
        pending.resolve({
          status: 500,
          message: '不应弹出的失败',
          data: null,
          error_code: 'TEST_REQUEST_FAILED',
          instance: '/request-errors/ComponentTestFailure0001',
        })
      }
      await flushPromises()

      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(replace).not.toHaveBeenCalled()
    },
  )

  it.each(['directory', 'rules'] as const)(
    '加载 %s 期间卸载页面后失败不弹出错误提示',
    async (stage) => {
      const pending = createDeferred<unknown>()
      const getReply = vi.fn(async (url: string): Promise<unknown> => {
        if (url.endsWith('/version'))
          return {
            status: 200,
            data: { version: 'v1', date: '', isWindows: false, isRelease: false },
          }
        if (url.endsWith('/sync/path/12')) {
          return stage === 'directory' ? pending.promise : { status: 200, data: directory }
        }
        if (url.endsWith('/directory-uploads')) {
          return stage === 'rules'
            ? pending.promise
            : { status: 200, data: { items: [], total: 0 } }
        }
        return { status: 200, data: [] }
      })
      const adapter = vi.fn(async (config) => {
        const responseBody = await getReply(config.url)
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
          { path: '/sync-directory/:id', component: { template: '<div />' } },
          {
            path: '/sync-directories',
            name: 'sync-directories',
            component: { template: '<div />' },
          },
        ],
      })
      await router.push('/sync-directory/12')
      await router.isReady()
      const wrapper = mount(AppSyncDirectoryForm, {
        global: {
          plugins: [router],
          provide: { [httpKey]: axios.create({ adapter }) },
          stubs: { PageHeader: true, DirectorySelector: SelectorStub, ElDialog: DialogStub },
        },
      })
      await flushPromises()

      wrapper.unmount()
      pending.resolve({
        status: 403,
        message: '请求来源无效',
        error_code: 'REQUEST_ORIGIN_INVALID',
        data: null,
        instance: '/request-errors/ComponentTestFailure0001',
      })
      await flushPromises()

      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it('快速切换同步源类型时账号列表不混用、不重复，且忽略过期失败与卸载后响应', async () => {
    const first = createDeferred<unknown>()
    const second = createDeferred<unknown>()
    const third = createDeferred<unknown>()
    let accountCall = 0
    const getReply = vi.fn(async (url: string): Promise<unknown> => {
      if (url.endsWith('/version'))
        return {
          status: 200,
          data: { version: 'v1', date: '', isWindows: false, isRelease: false },
        }
      if (url.endsWith('/account/list')) {
        accountCall += 1
        if (accountCall === 1) return first.promise
        if (accountCall === 2) return second.promise
        return third.promise
      }
      return { status: 200, data: [] }
    })
    const adapter = vi.fn(async (config) => {
      const responseBody = await getReply(config.url)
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
        { path: '/sync-directory/add', component: { template: '<div />' } },
        { path: '/sync-directories', name: 'sync-directories', component: { template: '<div />' } },
      ],
    })
    await router.push('/sync-directory/add')
    await router.isReady()
    const wrapper = mount(AppSyncDirectoryForm, {
      global: {
        plugins: [router],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: { PageHeader: true, DirectorySelector: SelectorStub, ElDialog: DialogStub },
      },
    })
    await flushPromises()

    const sourceSelect = field(wrapper, '同步源类型').findComponent(ElSelect)
    const switchSource = async (type: string) => {
      sourceSelect.vm.$emit('update:modelValue', type)
      sourceSelect.vm.$emit('change', type)
      await nextTick()
    }

    // 快速切换 115 -> openlist -> 115，旧请求乱序返回或失败均不得污染当前账号列表
    await switchSource('115')
    await switchSource('openlist')
    await switchSource('115')

    third.resolve({
      status: 200,
      data: [
        { id: 1, name: '115 最新账号', source_type: '115' },
        { id: 2, name: 'OpenList 账号', source_type: 'openlist' },
      ],
    })
    await flushPromises()

    // 较早的 openlist 请求失败和较早的 115 请求晚到都不应覆盖或重复插入
    second.resolve({
      status: 403,
      message: '请求来源无效',
      error_code: 'REQUEST_ORIGIN_INVALID',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    })
    first.resolve({
      status: 200,
      data: [
        { id: 1, name: '115 最新账号', source_type: '115' },
        { id: 9, name: '115 旧账号', source_type: '115' },
      ],
    })
    await flushPromises()

    const accountSelect = field(wrapper, '网盘账号').findComponent(ElSelect)
    expect(accountSelect.props('loading')).toBe(false)
    const optionValues = accountSelect
      .findAllComponents({ name: 'ElOption' })
      .map((opt) => ({ label: opt.props('label'), value: opt.props('value') }))
    expect(optionValues).toEqual([{ label: '115 最新账号', value: 1 }])
    expect(ElMessage.error).not.toHaveBeenCalled()

    // 卸载后在途账号查询失败保持静默
    accountCall = 0
    const unmountPending = createDeferred<unknown>()
    getReply.mockImplementationOnce(async () => unmountPending.promise)
    await switchSource('openlist')
    wrapper.unmount()
    unmountPending.resolve({
      status: 403,
      message: '请求来源无效',
      error_code: 'REQUEST_ORIGIN_INVALID',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('编辑模式首帧即识别编辑态并并行加载版本与目录详情，版本晚到后同步更新路径格式', async () => {
    const versionPending = createDeferred<unknown>()
    const dirPending = createDeferred<unknown>()
    const requestedUrls: string[] = []
    const adapter = vi.fn(async (config) => {
      requestedUrls.push(config.url)
      let responseBody: unknown = { status: 200, data: { list: [] } }
      if (config.url.endsWith('/version')) responseBody = await versionPending.promise
      else if (config.url.endsWith('/sync/path/12')) responseBody = await dirPending.promise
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
        { path: '/sync-directory/:id', component: { template: '<div />' } },
        { path: '/sync-directories', name: 'sync-directories', component: { template: '<div />' } },
      ],
    })
    await router.push('/sync-directory/12')
    await router.isReady()

    const wrapper = mount(AppSyncDirectoryForm, {
      global: {
        plugins: [router],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: { PageHeader: true, DirectorySelector: SelectorStub, ElDialog: DialogStub },
      },
    })
    await nextTick()

    // 首帧即处于编辑模式，不闪现新增专用字段，且并行发起 /version 与 /sync/path/12
    expect(wrapper.text()).not.toContain('同步源类型')
    const saveBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '保存修改')!
    expect(saveBtn).toBeDefined()
    expect(saveBtn.attributes('disabled')).toBeDefined()
    expect(requestedUrls.some((url) => url.endsWith('/version'))).toBe(true)
    expect(requestedUrls.some((url) => url.endsWith('/sync/path/12'))).toBe(true)

    dirPending.resolve({ status: 200, data: { ...directory, local_path: 'D:\\strm' } })
    await flushPromises()
    expect((field(wrapper, 'STRM 存放目录').get('input').element as HTMLInputElement).value).toBe(
      'D:\\strm//remote',
    )

    versionPending.resolve({
      status: 200,
      data: { version: 'v1', date: '', isWindows: true, isRelease: false },
    })
    await flushPromises()
    expect((field(wrapper, 'STRM 存放目录').get('input').element as HTMLInputElement).value).toBe(
      'D:\\strm\\remote',
    )
    expect(saveBtn.attributes('disabled')).toBeUndefined()
  })

  it('编辑详情加载失败锁定表单并展示页面内重试按钮，重试成功后解锁并可保存', async () => {
    const { wrapper, getReply, saveReply, submit } = await mountForm(
      true,
      failure('REQUEST_ORIGIN_INVALID'),
    )
    const saveBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '保存修改')!
    expect(wrapper.get('.el-alert--error').text()).toContain('访问地址校验失败')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(saveBtn.attributes('disabled')).toBeDefined()
    expect(field(wrapper, '来源路径').get('button').attributes('disabled')).toBeDefined()
    expect(
      field(wrapper, '自定义设置').get('input[role="switch"]').attributes('disabled'),
    ).toBeDefined()

    // 点击重新加载目录后恢复正常
    getReply.mockResolvedValueOnce({ status: 200, data: directory })
    const retryBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '重新加载目录')!
    expect(retryBtn.attributes('disabled')).toBeUndefined()
    await retryBtn.trigger('click')
    await flushPromises()

    expect(wrapper.find('.el-alert--error').exists()).toBe(false)
    expect(saveBtn.attributes('disabled')).toBeUndefined()
    expect(field(wrapper, '来源路径').get('button').attributes('disabled')).toBeUndefined()
    await submit()
    expect(saveReply).toHaveBeenCalledOnce()
  })

  it('关闭下载元数据会联动重置已选的上传/删除元数据策略，且改选字段或重提时清理旧服务端字段错误', async () => {
    const { wrapper, saveReply, submit, adapter } = await mountForm(true, undefined, undefined, {
      ...directory,
      download_meta: 1,
      upload_meta: 2,
    })

    // 切换 download_meta 为 0（否）后，upload_meta 从 2（删除）重置为 0（保留）
    const downloadRadioGroup = field(wrapper, '下载元数据').findComponent({ name: 'ElRadioGroup' })
    downloadRadioGroup.vm.$emit('update:modelValue', 0)
    downloadRadioGroup.vm.$emit('change', 0)
    await nextTick()
    const uploadRadioGroup = field(wrapper, '网盘不存在的元数据').findComponent({
      name: 'ElRadioGroup',
    })
    expect(uploadRadioGroup.props('modelValue')).toBe(0)

    // 服务端字段错误在重新选择目标目录后立即清除
    saveReply.mockResolvedValueOnce({
      status: 400,
      message: '参数校验失败',
      data: null,
      error_code: 'INVALID_REQUEST',
      instance: '/request-errors/ComponentTestFailure0001',
      field_errors: [{ field: 'local_path', message: '不能为空' }],
    })
    await submit()
    await vi.waitFor(() => expect(field(wrapper, '目标路径').text()).toContain('不能为空'))

    await field(wrapper, '目标路径').get('button').trigger('click')
    const selector = wrapper.findComponent(SelectorStub)
    selector.vm.$emit('update:modelValue', { id: '/strm-next', path: '/strm-next', name: 'strm' })
    await nextTick()
    selector.vm.$emit('select')
    await nextTick()
    expect(field(wrapper, '目标路径').text()).not.toContain('不能为空')

    await submit()
    const putRequest = adapter.mock.calls.filter(([config]) => config.method === 'put').at(-1)![0]
    expect(JSON.parse(putRequest.data).sync_path.setting.download_meta).toBe(0)
    expect(JSON.parse(putRequest.data).sync_path.setting.upload_meta).toBe(0)
  })

  it('最小视频文件大小完整保留 -1 继承、1 B 无损往返与 0.5 MiB 小数换算', async () => {
    const { wrapper, submit, adapter } = await mountForm(true, undefined, undefined, {
      ...directory,
      min_video_size_bytes: 1,
    })

    const sizeField = field(wrapper, '最小视频文件大小')
    expect(sizeField.text()).toContain('MiB')
    expect(sizeField.text()).toContain('1 B')
    await submit()
    const firstPut = adapter.mock.calls.filter(([config]) => config.method === 'put').at(-1)![0]
    expect(JSON.parse(firstPut.data).sync_path.setting.min_video_size_bytes).toBe(1)

    const sizeControl = sizeField.getComponent({ name: 'ElInputNumber' })
    sizeControl.vm.$emit('update:modelValue', 0.5)
    await nextTick()
    await submit()
    const secondPut = adapter.mock.calls.filter(([config]) => config.method === 'put').at(-1)![0]
    expect(JSON.parse(secondPut.data).sync_path.setting.min_video_size_bytes).toBe(524288)

    sizeControl.vm.$emit('update:modelValue', -1)
    await nextTick()
    await submit()
    const thirdPut = adapter.mock.calls.filter(([config]) => config.method === 'put').at(-1)![0]
    expect(JSON.parse(thirdPut.data).sync_path.setting.min_video_size_bytes).toBe(-1)
  })

  it('无响应网络错误复用幂等键，4xx/5xx 失败响应或修改表单后立即轮换幂等键', async () => {
    const { wrapper, saveReply, adapter, submit, replace } = await mountForm(false)
    await fillNewForm(wrapper)

    // 1. 无 HTTP 响应的网络错误：服务端可能已受理，重试必须复用同一幂等键
    saveReply.mockRejectedValueOnce(new AxiosError('network down', 'ERR_NETWORK'))
    await submit()
    saveReply.mockResolvedValueOnce({
      status: 400,
      message: '目标路径参数无效',
      error_code: 'INVALID_REQUEST',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await submit()

    // 2. 收到确定性 4xx 响应后立即轮换新键，下次重试不得重放旧键
    saveReply.mockResolvedValueOnce({
      status: 500,
      message: '数据库保存失败',
      error_code: 'DATABASE_SAVE_FAILED',
      data: null,
      instance: '/request-errors/ComponentTestFailure0002',
    })
    await submit()

    // 3. 收到确定性 5xx 响应后立即轮换新键，接着发生无响应超时仍复用该新键
    saveReply.mockRejectedValueOnce(new AxiosError('timeout', 'ETIMEDOUT'))
    await submit()
    saveReply.mockRejectedValueOnce(new AxiosError('network down again', 'ERR_NETWORK'))
    await submit()

    // 4. 修改表单后即使上一次是无响应错误，也必须生成全新幂等键
    await field(wrapper, '目标路径').get('button').trigger('click')
    const selector = wrapper.findComponent(SelectorStub)
    selector.vm.$emit('update:modelValue', { id: '/strm-edited', path: '/strm-edited', name: 's' })
    await nextTick()
    selector.vm.$emit('select')
    await nextTick()

    saveReply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: {
        sync_path: { id: 12 },
        directory_upload: { enabled: false, rules: [] },
      },
    })
    await submit()

    const keys = adapter.mock.calls
      .filter(([config]) => config.method === 'post')
      .map(([config]) => config.headers.get('Idempotency-Key') as string)
    expect(keys).toHaveLength(6)
    expect(keys.every(Boolean)).toBe(true)
    // 无响应网络错误后重试复用 key[0]
    expect(keys[1]).toBe(keys[0])
    // 400 失败后立即轮换
    expect(keys[2]).not.toBe(keys[1])
    // 500 失败后立即轮换
    expect(keys[3]).not.toBe(keys[2])
    // ETIMEDOUT 后未改表单重试复用 key[3]
    expect(keys[4]).toBe(keys[3])
    // 编辑表单后即使上一次无响应，也轮换为新键
    expect(keys[5]).not.toBe(keys[4])
    expect(new Set([keys[0], keys[2], keys[3], keys[5]]).size).toBe(4)
    expect(replace).toHaveBeenCalledWith({ name: 'sync-directories' })
  })

  it('新建与编辑模式仅在用户修改表单后展示未保存提示，加载失败保持干净，保存成功后清除提示', async () => {
    // 1. 新建模式：初始无脏态提示，修改后出现，保存前不拦截，保存成功清除
    const created = await mountForm(false)
    expect(created.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
    await fillNewForm(created.wrapper)
    const createdHint = created.wrapper.find('.qms-form-footer__dirty-hint')
    expect(createdHint.exists()).toBe(true)
    expect(createdHint.attributes('aria-live')).toBe('polite')
    expect(createdHint.text()).toContain('有未保存的修改')
    await created.submit()
    expect(created.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)

    // 2. 编辑模式：详情回填完成后不误报脏态，修改字段后显示，改回原值后消失
    const edited = await mountForm(true)
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
    const cronInput = field(edited.wrapper, '定时同步表达式').get('input')
    await cronInput.setValue('0 3 * * *')
    await nextTick()
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(true)
    await cronInput.setValue('')
    await nextTick()
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)

    // 3. 编辑模式加载失败时保持干净（不误报脏态）
    const failed = await mountForm(true, failure('REQUEST_ORIGIN_INVALID'))
    expect(failed.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
  })
})
