import axios, { CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import {
  ElMessage,
  ElMessageBox,
  ElOption,
  ElSegmented,
  ElSelect,
  ElSwitch,
  ElTooltip,
} from 'element-plus'
import { defineComponent } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppSyncDirectories from '@/views/sync/AppSyncDirectories.vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard from '@/components/common/EntityCard.vue'
import DirectoryRelationDialog from '@/components/sync/DirectoryRelationDialog.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { formatDateTime } from '@/utils/timeUtils'
import type { APIResponse } from '@/api/types'
import { createDeferred } from '../support/deferred'

const events = vi.hoisted(
  () =>
    new Map<
      string,
      { update: (payload: Record<string, unknown>) => void; reconnect?: () => void }
    >(),
)
vi.mock('@/composables/useRealtimeEvents', () => ({
  useRealtimeEvent: (
    name: string,
    update: (payload: Record<string, unknown>) => void,
    reconnect?: () => void,
  ) => events.set(name, { update, reconnect }),
}))
const DialogStub = defineComponent({
  props: {
    modelValue: Boolean,
    closeOnClickModal: Boolean,
    closeOnPressEscape: Boolean,
    showClose: Boolean,
    beforeClose: Function,
  },
  emits: ['update:modelValue'],
  template: '<section v-if="modelValue" role="dialog"><slot /><slot name="footer" /></section>',
})
const rejection = (code: string, status = 403) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      error_code: code ?? 'TEST_REQUEST_FAILED',
      message: 'private token',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
    config: { method: 'post', url: '/api/sync/path/start?token=private' },
  })
const mountDirectories = async (
  running = 0,
  directoryIds = [12],
  options?: {
    customDirectories?: Array<Record<string, unknown>>
    customRules?: Array<Record<string, unknown>>
    renderHeaderActions?: boolean
  },
) => {
  const getReply = vi.fn(async (url: string): Promise<APIResponse<unknown>> => {
    if (url.endsWith('/sync/path-list')) {
      const list =
        options?.customDirectories ??
        directoryIds.map((id) => ({
          id,
          base_cid: 'root',
          local_path: '/strm',
          remote_path: '/remote',
          source_type: '115',
          account_id: 1,
          account_name: 'my-account',
          enable_cron: false,
          directory_upload_enabled: true,
          is_running: running,
        }))
      return {
        status: 200,
        message: '',
        data: {
          list,
          total: list.length,
        },
      }
    }
    if (url.endsWith('/directory-uploads'))
      return {
        status: 200,
        message: '',
        data: {
          items: options?.customRules ?? [
            {
              id: 4,
              sync_path_id: 12,
              enabled: true,
              monitor_path: '/watch',
              remote_root_path: '/remote/upload',
              recursive: true,
            },
          ],
          total: (options?.customRules ?? [1]).length,
        },
      }
    if (url.endsWith('/scrape/paths'))
      return { status: 200, message: '', data: [{ id: 5, source_path: '/scrape' }] }
    return { status: 200, message: '', data: [5] }
  })
  const reply = vi
    .fn<() => Promise<APIResponse<unknown>>>()
    .mockResolvedValue({ status: 200, message: '', data: null })
  const adapter = vi.fn(async (config) => {
    const responseBody = config.method === 'get' ? await getReply(config.url) : await reply()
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
    routes: [{ path: '/', component: { template: '<div />' } }],
  })
  await router.push('/')
  const wrapper = mount(AppSyncDirectories, {
    attachTo: document.body,
    global: {
      plugins: [router],
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: {
        PageHeader: options?.renderHeaderActions
          ? { template: '<div><slot name="actions" /><slot name="stats" /></div>' }
          : true,
        PageStats: true,
        ElDialog: DialogStub,
      },
    },
  })
  await flushPromises()
  const act = async (ariaLabel: string, index = 0) => {
    await wrapper.findAll(`button[aria-label="${ariaLabel}"]`)[index]!.trigger('click')
    await flushPromises()
  }
  const confirmStop = async (index = 0) => {
    await act('停止同步', index)
    const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="停止"]')
    expect(popover, '停止确认气泡').toBeTruthy()
    const confirm = Array.from(popover!.querySelectorAll('button')).find(
      (button) => button.textContent?.trim() === '停止',
    )
    expect(confirm, '确认停止').toBeDefined()
    confirm!.click()
    await flushPromises()
  }
  const confirmDelete = async (index = 0, action?: 'detach' | 'delete') => {
    await act('删除同步目录', index)
    const dialog = wrapper.find('[role="dialog"]')
    if (dialog.exists()) {
      if (action) {
        await dialog.get(`input[value="${action}"]`).setValue(true)
        await flushPromises()
      }
      const confirm = dialog.findAll('button').find((button) => button.text().trim() === '确定删除')
      expect(confirm, '弹窗确定删除按钮').toBeDefined()
      await confirm!.trigger('click')
      await flushPromises()
      return
    }
    const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="删除"]')
    expect(popover, '删除确认气泡').toBeTruthy()
    const confirm = Array.from(popover!.querySelectorAll('button')).find(
      (button) => button.textContent?.trim() === '确定删除',
    )
    expect(confirm, '确定删除').toBeDefined()
    confirm!.click()
    await flushPromises()
  }
  return { wrapper, reply, getReply, adapter, act, confirmStop, confirmDelete }
}

const dialogButton = (wrapper: VueWrapper, label: string) =>
  wrapper
    .get('[role="dialog"]')
    .findAll('button')
    .find((button) => button.text() === label)!

const relationSuccess = (data: unknown = null): APIResponse<unknown> => ({
  status: 200,
  message: '',
  data,
})
const relationFailure = (): APIResponse<unknown> => ({
  status: 500,
  message: '同步目录操作失败，请稍后重试',
  data: null,
  error_code: 'TEST_REQUEST_FAILED',
  instance: '/request-errors/ComponentTestFailure0001',
})
const relationCandidates = (ids = [5, 6, 7]) =>
  relationSuccess(ids.map((id) => ({ id, source_path: `/scrape/${id}` })))

enableAutoUnmount(afterEach)
beforeEach(() => {
  events.clear()
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessageBox, 'confirm')
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('同步目录列表请求行为', () => {
  it.each(['增量同步', '全量同步'])(
    '%s 的受理反馈保留 message/warnings 和排队状态',
    async (action) => {
      const { wrapper, reply, act } = await mountDirectories()
      const message = '服务器已受理测试同步请求'
      const warning = '测试同步请求尚待处理'
      reply.mockResolvedValueOnce({
        status: 202,
        data: { is_running: 1 },
        message,
        warnings: [warning],
      })
      await act(action)
      expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('waiting')
      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(`${message}；${warning}`)
      expect(ElMessage.success).not.toHaveBeenCalled()
    },
  )

  it.each(['增量同步', '全量同步', '删除同步目录'])(
    '%s 业务失败不改变卡片、不刷新或报成功',
    async (action) => {
      const { wrapper, reply, getReply, act, confirmDelete } = await mountDirectories()
      reply.mockResolvedValueOnce({
        status: 500,
        message: '同步目录操作失败，请稍后重试',
        data: { is_running: 2, accepted: 1 },
        error_code: 'TEST_REQUEST_FAILED',
        instance: '/request-errors/ComponentTestFailure0001',
      })
      const reads = getReply.mock.calls.length
      if (action === '删除同步目录') await confirmDelete()
      else await act(action)
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
      expect(reply).toHaveBeenCalledOnce()
      expect(wrapper.find('.directory-card').exists()).toBe(true)
      expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('idle')
      expect(getReply).toHaveBeenCalledTimes(reads)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).toHaveBeenCalledOnce()
      expect(JSON.stringify(vi.mocked(ElMessage.error).mock.calls)).not.toContain('private')
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
    },
  )

  it('目录监控扫描部分加入时报告数量与安全失败信息，不重发或显示成功', async () => {
    const { wrapper, reply, getReply, act } = await mountDirectories()
    reply.mockResolvedValueOnce({
      status: 500,
      data: {
        accepted: 1,
        items: [
          { rule_id: 1, accepted: 1 },
          { rule_id: 2, accepted: 0, error: '规则扫描失败' },
        ],
      },
      message: '目录监控扫描未全部完成',
      error_code: 'DIRECTORY_UPLOAD_SCAN_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    const reads = getReply.mock.calls.length
    await act('目录监控扫描')
    expect(reply).toHaveBeenCalledTimes(1)
    expect(getReply).toHaveBeenCalledTimes(reads)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '已加入 1 个候选文件；目录监控扫描未全部完成',
    )
    expect(wrapper.find('.directory-card').exists()).toBe(true)
  })

  it.each(['success', 'failure'])('新列表开始后忽略旧列表的 %s 结果', async (outcome) => {
    const { wrapper, getReply } = await mountDirectories()
    const original = getReply.getMockImplementation()!
    const old = createDeferred<APIResponse<unknown>>()
    const current = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(old.promise).mockReturnValueOnce(current.promise)
    const reload = events.get('sync_task_created')!.reconnect!
    reload()
    reload()
    current.resolve(await original('/api/sync/path-list'))
    await flushPromises()
    const reads = getReply.mock.calls.length
    old.resolve(outcome === 'success' ? relationSuccess({ list: [], total: 0 }) : relationFailure())
    await flushPromises()
    expect(wrapper.find('.directory-card').exists()).toBe(true)
    expect(getReply).toHaveBeenCalledTimes(reads)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('新列表的上传规则不会被旧规则请求失败清空或改为失败状态', async () => {
    const { wrapper, getReply } = await mountDirectories()
    const original = getReply.getMockImplementation()!
    const oldRules = createDeferred<APIResponse<unknown>>()
    getReply
      .mockResolvedValueOnce(await original('/api/sync/path-list'))
      .mockReturnValueOnce(oldRules.promise)
    const reload = events.get('sync_task_created')!.reconnect!
    reload()
    await flushPromises()
    reload()
    await flushPromises()
    oldRules.resolve(relationFailure())
    await flushPromises()
    expect(wrapper.text()).toContain('/watch')
    expect(wrapper.text()).not.toContain('加载失败')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('列表替换后旧状态读取不回写新列表，卸载后失败不提示', async () => {
    const { wrapper, getReply } = await mountDirectories()
    const oldStatus = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(oldStatus.promise)
    const refreshStatus = events.get('strm_sync_task_start')!.update
    refreshStatus({})
    events.get('sync_task_created')!.reconnect!()
    await flushPromises()
    oldStatus.resolve(relationSuccess({ list: [{ id: 12, is_running: 2 }], total: 1 }))
    await flushPromises()
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('idle')
    const lateStatus = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(lateStatus.promise)
    refreshStatus({})
    wrapper.unmount()
    lateStatus.resolve(relationFailure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('后台状态事件合并读取，连续失败只提示一次，成功后重新允许提示', async () => {
    const { getReply } = await mountDirectories()
    const original = getReply.getMockImplementation()!
    const first = createDeferred<APIResponse<unknown>>()
    getReply.mockClear()
    getReply.mockReturnValueOnce(first.promise).mockResolvedValueOnce(relationFailure())
    const refreshStatus = events.get('strm_sync_task_start')!.update
    refreshStatus({})
    refreshStatus({})
    refreshStatus({})
    await flushPromises()
    expect(getReply).toHaveBeenCalledTimes(1)
    first.resolve(relationFailure())
    await flushPromises()
    expect(getReply).toHaveBeenCalledTimes(2)
    expect(ElMessage.error).toHaveBeenCalledTimes(1)
    getReply.mockResolvedValueOnce(await original('/api/sync/path-list'))
    refreshStatus({})
    await flushPromises()
    getReply.mockResolvedValueOnce(relationFailure())
    refreshStatus({})
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledTimes(2)
  })

  it('成功启动应用服务端运行状态；停止失败保持运行状态', async () => {
    const { wrapper, reply, act, confirmStop } = await mountDirectories()
    reply.mockResolvedValueOnce({ status: 200, message: '', data: { is_running: 2 } })
    await act('增量同步')
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('running')
    vi.mocked(ElMessage.success).mockClear()
    reply.mockRejectedValueOnce(rejection('REQUEST_ORIGIN_INVALID'))
    await confirmStop()
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('running')
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('访问地址校验失败'))
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('定时开关安全校验失败回滚开关并展示真实原因', async () => {
    const { wrapper, reply } = await mountDirectories()
    reply.mockRejectedValueOnce(rejection('CSRF_TOKEN_INVALID'))
    await wrapper.get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('false')
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('请求安全校验失败'))
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it.each(['增量同步', '删除同步目录', '目录监控扫描'])(
    '%s 的取消和已处理 401 静默',
    async (action) => {
      const { reply, act, confirmDelete } = await mountDirectories()
      const handled = rejection('SESSION_INVALID', 401)
      markAuthInvalidationHandled(handled)
      for (const error of [new CanceledError(), handled]) {
        reply.mockRejectedValueOnce(error)
        if (action === '删除同步目录') await confirmDelete()
        else await act(action)
      }
      expect(reply).toHaveBeenCalledTimes(2)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it('关联保存失败保留选择和对话框，候选查询保留 local 参数', async () => {
    const { wrapper, reply, adapter, act } = await mountDirectories()
    await act('关联刮削目录')
    expect(wrapper.findComponent(ElSelect).props('modelValue')).toEqual([5])
    reply.mockRejectedValueOnce(rejection('CSRF_TOKEN_INVALID'))
    await wrapper
      .get('[role="dialog"]')
      .findAll('button')
      .find((item) => item.text() === '保存关联')!
      .trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(wrapper.findComponent(ElSelect).props('modelValue')).toEqual([5])
    expect(
      adapter.mock.calls.find(([config]) => config.url.endsWith('/scrape/paths'))![0].params,
    ).toEqual({ source_type: 'local' })
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('请求安全校验失败'))
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('已有关联读取失败阻止保存空集合', async () => {
    const { wrapper, getReply, reply, act } = await mountDirectories()
    getReply
      .mockResolvedValueOnce({ status: 200, message: '', data: [] })
      .mockRejectedValueOnce(rejection('REQUEST_ORIGIN_INVALID'))
    await act('关联刮削目录')
    const confirm = wrapper
      .get('[role="dialog"]')
      .findAll('button')
      .find((item) => item.text() === '保存关联')!
    expect(confirm.attributes('disabled')).toBeDefined()
    await confirm.trigger('click')
    expect(reply).not.toHaveBeenCalled()
  })

  it('重连刷新失败保留原目录，旧任务事件不会覆盖较新状态', async () => {
    const { wrapper, getReply } = await mountDirectories()
    const update = events.get('sync_task_updated')!.update
    update({ sync_path_id: 12, sync_id: 1, sequence: 2, is_running: 2, event_time: 10 })
    update({ sync_path_id: 12, sync_id: 1, sequence: 1, is_running: 0, event_time: 9 })
    await flushPromises()
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('running')
    getReply.mockRejectedValueOnce(rejection('REQUEST_ORIGIN_INVALID'))
    events.get('sync_task_created')!.reconnect!()
    await flushPromises()
    expect(wrapper.find('.directory-card').exists()).toBe(true)
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('running')
  })
  it('停止响应成功只表示请求已受理，等待实时状态确认停止', async () => {
    const { wrapper, confirmStop } = await mountDirectories(2)
    await confirmStop()
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(ElMessage.success).toHaveBeenCalledWith('已请求停止同步任务')
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('running')
    events
      .get('sync_task_updated')!
      .update({ sync_path_id: 12, sync_id: 1, sequence: 1, is_running: 0 })
    await flushPromises()
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('idle')
  })

  it.each(['button', 'escape'] as const)(
    '停止同步使用就地气泡确认，通过 %s 取消不发送请求且不弹 ElMessageBox',
    async (mode) => {
      const { reply, act } = await mountDirectories(2)
      await act('停止同步')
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
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
      expect(reply).not.toHaveBeenCalled()
    },
  )

  it('状态分段筛选零后端请求即时过滤，且筛后操作作用到正确目录', async () => {
    const { wrapper, getReply, reply, adapter, act } = await mountDirectories(0, [], {
      customDirectories: [
        {
          id: 101,
          base_cid: 'cid-1',
          local_path: '/strm/a',
          remote_path: '/remote/running',
          source_type: '115',
          account_id: 1,
          account_name: 'acc',
          enable_cron: false,
          directory_upload_enabled: false,
          is_running: 2,
        },
        {
          id: 102,
          base_cid: 'cid-2',
          local_path: '/strm/b',
          remote_path: '/remote/idle-cron',
          source_type: '115',
          account_id: 1,
          account_name: 'acc',
          enable_cron: true,
          directory_upload_enabled: false,
          is_running: 0,
        },
      ],
    })
    const initialReads = getReply.mock.calls.length
    expect(wrapper.findAll('.directory-card')).toHaveLength(2)

    const segmented = wrapper.getComponent(ElSegmented)
    segmented.vm.$emit('update:modelValue', 'running')
    await flushPromises()
    expect(getReply).toHaveBeenCalledTimes(initialReads)
    expect(wrapper.findAll('.directory-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('/remote/running')
    expect(wrapper.text()).not.toContain('/remote/idle-cron')

    segmented.vm.$emit('update:modelValue', 'waiting')
    await flushPromises()
    expect(wrapper.findAll('.directory-card')).toHaveLength(0)
    expect(wrapper.text()).toContain('当前状态下暂无同步目录')
    const resetBtn = wrapper.findAll('button').find((button) => button.text() === '查看全部')!
    await resetBtn.trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.directory-card')).toHaveLength(2)

    segmented.vm.$emit('update:modelValue', 'cron')
    await flushPromises()
    expect(wrapper.findAll('.directory-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('/remote/idle-cron')

    // 筛后列表第 0 项对应原始列表 ID=102，点击增量同步应正确提交 ID=102 并只更新该行。
    reply.mockResolvedValueOnce({ status: 200, message: '', data: { is_running: 1 } })
    await act('增量同步')
    const startWrite = adapter.mock.calls.find(([config]) =>
      config.url.endsWith('/sync/path/start'),
    )!
    expect(JSON.parse(startWrite[0].data)).toEqual({ id: 102 })
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('waiting')
    expect(getReply).toHaveBeenCalledTimes(initialReads)
  })

  it('toggleCron 与启动/停止在途时显示 loading 并防止重入重复提交', async () => {
    const cronDeferred = createDeferred<APIResponse<unknown>>()
    const startDeferred = createDeferred<APIResponse<unknown>>()
    const { wrapper, reply } = await mountDirectories()

    reply.mockReturnValueOnce(cronDeferred.promise)
    const cronSwitch = wrapper.getComponent(ElSwitch)
    await cronSwitch.get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(cronSwitch.props('loading')).toBe(true)
    await cronSwitch.get('[role="switch"]').trigger('click')
    cronSwitch.vm.$emit('change', false)
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(1)
    cronDeferred.resolve({ status: 200, message: '', data: null })
    await flushPromises()
    expect(cronSwitch.props('loading')).toBe(false)

    reply.mockReturnValueOnce(startDeferred.promise)
    const incBtn = wrapper.get('button[aria-label="增量同步"]')
    const fullBtn = wrapper.get('button[aria-label="全量同步"]')
    await incBtn.trigger('click')
    await flushPromises()
    expect(incBtn.classes()).toContain('is-loading')
    expect(fullBtn.classes()).not.toContain('is-loading')
    expect(fullBtn.attributes('disabled')).toBeDefined()
    await fullBtn.trigger('click')
    await incBtn.trigger('click')
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(2)
    startDeferred.resolve({ status: 200, message: '', data: { is_running: 0 } })
    await flushPromises()
    expect(incBtn.classes()).not.toContain('is-loading')
    expect(fullBtn.attributes('disabled')).toBeUndefined()

    const fullDeferred = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(fullDeferred.promise)
    await fullBtn.trigger('click')
    await flushPromises()
    expect(fullBtn.classes()).toContain('is-loading')
    expect(incBtn.classes()).not.toContain('is-loading')
    expect(incBtn.attributes('disabled')).toBeDefined()
    await incBtn.trigger('click')
    await fullBtn.trigger('click')
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(3)
    fullDeferred.resolve({ status: 200, message: '', data: { is_running: 0 } })
    await flushPromises()
    expect(fullBtn.classes()).not.toContain('is-loading')
    expect(incBtn.attributes('disabled')).toBeUndefined()
  })

  it('停止同步在途时显示 loading 并防止重入', async () => {
    const stopDeferred = createDeferred<APIResponse<unknown>>()
    const { wrapper, reply, confirmStop } = await mountDirectories(2)
    reply.mockReturnValueOnce(stopDeferred.promise)
    await confirmStop()
    const stopBtn = wrapper.get('button[aria-label="停止同步"]')
    expect(stopBtn.classes()).toContain('is-loading')
    await stopBtn.trigger('click')
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(1)
    stopDeferred.resolve({ status: 200, message: '', data: null })
    await flushPromises()
    expect(stopBtn.classes()).not.toContain('is-loading')
  })

  it.each(['button', 'escape'] as const)(
    '无关联目录监控规则时删除同步目录使用就地气泡确认，通过 %s 取消不发送请求且不弹 ElMessageBox',
    async (mode) => {
      const { reply, act } = await mountDirectories(0, [12], { customRules: [] })
      await act('删除同步目录')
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
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
      expect(reply).not.toHaveBeenCalled()
    },
  )

  it.each([
    ['detach', '转为独立监控（推荐）'],
    ['delete', '一并删除关联规则'],
  ] as const)(
    '存在已绑定目录监控规则时删除弹窗可选择 %s（%s）并透传 directory_upload_action',
    async (action, label) => {
      const { wrapper, adapter, act, confirmDelete } = await mountDirectories()
      await act('删除同步目录')
      const dialog = wrapper.get('[role="dialog"]')
      expect(dialog.text()).toContain('转为独立监控（推荐）')
      expect(dialog.text()).toContain('一并删除关联规则')
      expect(dialog.text()).toContain(label)
      expect((dialog.get('input[value="detach"]').element as HTMLInputElement).checked).toBe(true)

      await dialog
        .findAll('button')
        .find((button) => button.text().trim() === '取消')!
        .trigger('click')
      await flushPromises()
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)

      await confirmDelete(0, action)
      const deleteCall = adapter.mock.calls.find(([config]) => config.method === 'delete')
      expect(deleteCall).toBeDefined()
      expect(deleteCall![0].url).toBe('/api/sync/path/12')
      expect(deleteCall![0].params).toEqual({ directory_upload_action: action })
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    },
  )

  it('删除同步目录在途时显示 loading、禁用按钮并防止重入', async () => {
    const deleteDeferred = createDeferred<APIResponse<unknown>>()
    const { wrapper, reply, confirmDelete } = await mountDirectories()
    reply.mockReturnValueOnce(deleteDeferred.promise)
    await confirmDelete()
    const deleteBtn = wrapper.get('button[aria-label="删除同步目录"]')
    expect(deleteBtn.classes()).toContain('is-loading')
    expect(deleteBtn.attributes('disabled')).toBeDefined()
    await deleteBtn.trigger('click')
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(1)
    deleteDeferred.resolve({ status: 200, message: '', data: null })
    await flushPromises()
    expect(deleteBtn.classes()).not.toContain('is-loading')
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
  })

  it('远端路径与监控目录提供 CopyTextButton，且辅助工具按钮为中性圆形按钮', async () => {
    const { wrapper } = await mountDirectories(0, [12], {
      customRules: [
        {
          id: 4,
          sync_path_id: 12,
          enabled: true,
          monitor_path: '/watch/a',
          remote_root_path: '/remote/a',
          recursive: true,
        },
        {
          id: 5,
          sync_path_id: 12,
          enabled: true,
          monitor_path: '/watch/b',
          remote_root_path: '/remote/b',
          recursive: true,
        },
      ],
    })
    const copyButtons = wrapper.findAllComponents(CopyTextButton)
    const remoteCopy = copyButtons.find((btn) => btn.props('ariaLabel') === '复制远端路径')
    const monitorCopy = copyButtons.find((btn) => btn.props('ariaLabel') === '复制监控目录')
    expect(remoteCopy?.props('text')).toBe('/remote')
    expect(monitorCopy?.props('text')).toBe('/watch/a\n/watch/b')

    for (const label of ['目录监控扫描', '编辑同步目录', '关联刮削目录', '删除同步目录']) {
      const btn = wrapper.get(`button[aria-label="${label}"]`)
      expect(btn.classes()).toContain('qms-card-tool')
      expect(btn.classes()).toContain('is-circle')
    }
    expect(wrapper.get('button[aria-label="删除同步目录"]').classes()).toContain(
      'qms-card-tool--danger',
    )
  })

  it.each(['running', 'completed', 'failed', 'interrupted'])(
    '旧任务后台 %s 不覆盖 HTTP 读到的新任务运行态或抬高事件水位',
    async (ledgerStatus) => {
      const { wrapper } = await mountDirectories(2)
      const update = events.get('sync_task_updated')!.update
      update({
        sync_path_id: 12,
        sync_id: 1,
        sequence: 20,
        status: 2,
        ledger_status: ledgerStatus,
        event_time: 100,
      })
      await flushPromises()
      expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('running')
      update({
        sync_path_id: 12,
        sync_id: 2,
        sequence: 2,
        status: 2,
        ledger_status: 'pending',
        event_time: 99,
      })
      await flushPromises()
      expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('idle')
    },
  )

  it('删除旧记录通过当前目录状态收敛，不清除新任务运行展示', async () => {
    const { wrapper, getReply } = await mountDirectories(2)
    getReply.mockResolvedValueOnce(relationSuccess({ list: [{ id: 12, is_running: 2 }], total: 1 }))
    events.get('sync_task_deleted')!.update({
      sync_path_id: 12,
      sync_id: 1,
      sequence: 1,
      deleted: true,
      ledger_status: 'completed',
    })
    await flushPromises()
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('running')
  })

  it.each([4, 5, 6])('新终态 %s 恢复目录的可启动状态', async (status) => {
    const { wrapper } = await mountDirectories(2)
    events.get('sync_task_updated')!.update({ sync_path_id: 12, sync_id: 1, sequence: 1, status })
    await flushPromises()
    expect(wrapper.getComponent(EntityCard).props('statusTone')).toBe('idle')
    expect(wrapper.find('button[aria-label="停止同步"]').exists()).toBe(false)
  })

  it.each(['delete', 'fullStart', 'start', 'stop', 'scan', 'cron'] as const)(
    '页面卸载后在途 %s 操作不再提示或刷新列表',
    async (action) => {
      const pending = createDeferred<APIResponse<unknown>>()
      const { wrapper, reply, getReply, act, confirmDelete, confirmStop } = await mountDirectories(
        action === 'stop' ? 2 : 0,
      )
      const readsBefore = getReply.mock.calls.length
      reply.mockReturnValueOnce(pending.promise)

      if (action === 'delete') await confirmDelete()
      else if (action === 'fullStart') await act('全量同步')
      else if (action === 'start') await act('增量同步')
      else if (action === 'stop') await confirmStop()
      else if (action === 'scan') await act('目录监控扫描')
      else {
        await wrapper.get('[role="switch"]').trigger('click')
        await flushPromises()
      }

      wrapper.unmount()
      pending.resolve(action === 'cron' ? relationFailure() : relationSuccess({ is_running: 2 }))
      await flushPromises()

      expect(getReply).toHaveBeenCalledTimes(readsBefore)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it('updatePathesStatus 携带分页参数以更新超过 20 条的目录运行状态', async () => {
    const { wrapper, getReply, adapter } = await mountDirectories(0, [1, 25])
    expect(wrapper.findAllComponents(EntityCard)).toHaveLength(2)

    getReply.mockResolvedValueOnce(
      relationSuccess({
        list: [
          { id: 1, is_running: 0 },
          { id: 25, is_running: 2 },
        ],
        total: 25,
      }),
    )
    events.get('strm_sync_task_start')!.update({})
    await flushPromises()

    const statusCalls = adapter.mock.calls.filter(([config]) =>
      config.url?.endsWith('/sync/path-list'),
    )
    expect(statusCalls.at(-1)?.[0].params).toEqual({ page: 1, page_size: 9999 })
    expect(wrapper.findAllComponents(EntityCard)[1]!.props('statusTone')).toBe('running')
  })

  it.each(['start', 'sse-is-running', 'sse-status'] as const)(
    '在途 updatePathesStatus 旧快照在 %s 更新目录 B 运行态后被废弃，并补发一次刷新收敛目录 A',
    async (source) => {
      const { wrapper, getReply, reply, act } = await mountDirectories(0, [12, 13])
      const readsBefore = getReply.mock.calls.length
      const staleStatus = createDeferred<APIResponse<unknown>>()
      const followUpStatus = createDeferred<APIResponse<unknown>>()
      getReply.mockReturnValueOnce(staleStatus.promise).mockReturnValueOnce(followUpStatus.promise)

      // 触发在途的 updatePathesStatus 快照请求（例如目录 A 的传统事件）
      events.get('strm_sync_task_start')!.update({})
      await flushPromises()
      expect(getReply).toHaveBeenCalledTimes(readsBefore + 1)

      const expectedBRunning = source === 'start' ? 1 : 2
      const expectedBTone = source === 'start' ? 'waiting' : 'running'
      if (source === 'start') {
        reply.mockResolvedValueOnce({ status: 200, message: '', data: { is_running: 1 } })
        await act('增量同步', 1)
      } else if (source === 'sse-is-running') {
        events
          .get('sync_task_updated')!
          .update({ sync_path_id: 13, sync_id: 1, sequence: 1, is_running: 2 })
        await flushPromises()
      } else {
        events
          .get('sync_task_updated')!
          .update({ sync_path_id: 13, sync_id: 1, sequence: 1, status: 1 })
        await flushPromises()
      }
      expect(wrapper.findAllComponents(EntityCard)[1]!.props('statusTone')).toBe(expectedBTone)

      // 晚到的旧快照携带 is_running=0 不得覆盖目录 B，同时 finally 补发一次状态刷新
      staleStatus.resolve(
        relationSuccess({
          list: [
            { id: 12, is_running: 0 },
            { id: 13, is_running: 0 },
          ],
          total: 2,
        }),
      )
      await flushPromises()
      expect(wrapper.findAllComponents(EntityCard)[1]!.props('statusTone')).toBe(expectedBTone)
      expect(getReply).toHaveBeenCalledTimes(readsBefore + 2)

      // 补发快照返回后收敛目录 A 的最新运行态，目录 B 保持不回退
      followUpStatus.resolve(
        relationSuccess({
          list: [
            { id: 12, is_running: 2 },
            { id: 13, is_running: expectedBRunning },
          ],
          total: 2,
        }),
      )
      await flushPromises()
      expect(wrapper.findAllComponents(EntityCard)[0]!.props('statusTone')).toBe('running')
      expect(wrapper.findAllComponents(EntityCard)[1]!.props('statusTone')).toBe(expectedBTone)
      expect(getReply).toHaveBeenCalledTimes(readsBefore + 2)
    },
  )

  it('在途 updatePathesStatus 收到无状态变化的进度事件时，不废弃请求也不触发多余补读', async () => {
    const { wrapper, getReply } = await mountDirectories(0, [], {
      customDirectories: [
        {
          id: 12,
          base_cid: 'cid-12',
          local_path: '/strm/a',
          remote_path: '/remote/a',
          source_type: '115',
          account_id: 1,
          account_name: 'acc',
          enable_cron: false,
          directory_upload_enabled: false,
          is_running: 0,
        },
        {
          id: 13,
          base_cid: 'cid-13',
          local_path: '/strm/b',
          remote_path: '/remote/b',
          source_type: '115',
          account_id: 1,
          account_name: 'acc',
          enable_cron: false,
          directory_upload_enabled: false,
          is_running: 2,
        },
      ],
    })
    const readsBefore = getReply.mock.calls.length
    const inFlightStatus = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(inFlightStatus.promise)

    events.get('strm_sync_task_start')!.update({})
    await flushPromises()
    expect(getReply).toHaveBeenCalledTimes(readsBefore + 1)

    // 目录 13 已处于运行中（is_running=2），连续进度事件不会改变运行态
    const update = events.get('sync_task_updated')!.update
    update({ sync_path_id: 13, sync_id: 2, sequence: 1, status: 1 })
    update({ sync_path_id: 13, sync_id: 2, sequence: 2, is_running: 2 })
    await flushPromises()

    // 在途快照正常落盘更新目录 12，且不触发额外请求
    inFlightStatus.resolve(
      relationSuccess({
        list: [
          { id: 12, is_running: 2 },
          { id: 13, is_running: 2 },
        ],
        total: 2,
      }),
    )
    await flushPromises()
    expect(wrapper.findAllComponents(EntityCard)[0]!.props('statusTone')).toBe('running')
    expect(wrapper.findAllComponents(EntityCard)[1]!.props('statusTone')).toBe('running')
    expect(getReply).toHaveBeenCalledTimes(readsBefore + 1)
  })

  it('loadDirectories 清除待补发的状态刷新标记，被取代的在途状态请求结束时不额外请求', async () => {
    const { wrapper, getReply } = await mountDirectories(0, [12, 13])
    const originalGet = getReply.getMockImplementation()!
    const staleStatus = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(staleStatus.promise)

    // 先触发在途状态刷新，再由目录 13 的状态变化挂起 statusRefreshPending
    events.get('strm_sync_task_start')!.update({})
    await flushPromises()
    events
      .get('sync_task_updated')!
      .update({ sync_path_id: 13, sync_id: 1, sequence: 1, is_running: 2 })
    await flushPromises()

    // 全量刷新返回最新列表并清除 statusRefreshPending
    getReply.mockImplementationOnce(async () =>
      relationSuccess({
        list: [
          {
            id: 12,
            base_cid: 'root',
            local_path: '/strm',
            remote_path: '/remote',
            source_type: '115',
            account_id: 1,
            account_name: 'my-account',
            enable_cron: false,
            directory_upload_enabled: true,
            is_running: 2,
          },
          {
            id: 13,
            base_cid: 'root',
            local_path: '/strm',
            remote_path: '/remote',
            source_type: '115',
            account_id: 1,
            account_name: 'my-account',
            enable_cron: false,
            directory_upload_enabled: true,
            is_running: 2,
          },
        ],
        total: 2,
      }),
    )
    getReply.mockImplementationOnce((url) => originalGet(url))
    events.get('sync_task_created')!.reconnect!()
    await flushPromises()

    const readsAfterLoad = getReply.mock.calls.length
    staleStatus.resolve(
      relationSuccess({
        list: [
          { id: 12, is_running: 0 },
          { id: 13, is_running: 0 },
        ],
        total: 2,
      }),
    )
    await flushPromises()

    expect(wrapper.findAllComponents(EntityCard)[0]!.props('statusTone')).toBe('running')
    expect(wrapper.findAllComponents(EntityCard)[1]!.props('statusTone')).toBe('running')
    expect(getReply).toHaveBeenCalledTimes(readsAfterLoad)
  })

  it('toggleCron 在途期间列表刷新保留 ID 锁并防重入，失败时回滚刷新后的当前行', async () => {
    const cronDeferred = createDeferred<APIResponse<unknown>>()
    const { wrapper, getReply, reply } = await mountDirectories(0, [12])
    const originalGet = getReply.getMockImplementation()!

    reply.mockReturnValueOnce(cronDeferred.promise)
    await wrapper.getComponent(ElSwitch).get('[role="switch"]').trigger('click')
    await flushPromises()
    expect(wrapper.getComponent(ElSwitch).props('loading')).toBe(true)
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('true')

    // 列表全量刷新替换为新行对象（模拟新行仍显示 enable_cron=true）
    getReply.mockImplementationOnce(async () => ({
      status: 200,
      message: '',
      data: {
        list: [
          {
            id: 12,
            base_cid: 'root',
            local_path: '/strm',
            remote_path: '/remote',
            source_type: '115',
            account_id: 1,
            account_name: 'my-account',
            enable_cron: true,
            directory_upload_enabled: true,
            is_running: 0,
          },
        ],
        total: 1,
      },
    }))
    getReply.mockImplementationOnce((url) => originalGet(url))
    events.get('sync_task_created')!.reconnect!()
    await flushPromises()

    // 刷新后的新卡片仍保留 loading 锁并阻止重入
    const refreshedSwitch = wrapper.getComponent(ElSwitch)
    expect(refreshedSwitch.props('loading')).toBe(true)
    refreshedSwitch.vm.$emit('change', false)
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(1)

    // 切换失败后回滚刷新后的实时行对象并释放锁
    cronDeferred.resolve(relationFailure())
    await flushPromises()
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('false')
    expect(wrapper.getComponent(ElSwitch).props('loading')).toBe(false)
    expect(ElMessage.error).toHaveBeenCalledWith('同步目录操作失败，请稍后重试')
  })

  it.each(['start', 'stop', 'delete'] as const)(
    '列表刷新替换行对象期间，%s 在途锁按 ID 保留并继续防重入',
    async (action) => {
      const pending = createDeferred<APIResponse<unknown>>()
      const { wrapper, reply, act, confirmStop, confirmDelete } = await mountDirectories(
        action === 'stop' ? 2 : 0,
        [12],
      )
      reply.mockReturnValueOnce(pending.promise)

      if (action === 'start') await act('全量同步')
      else if (action === 'stop') await confirmStop()
      else await confirmDelete()
      expect(reply).toHaveBeenCalledTimes(1)

      // 触发列表全量刷新，替换 directories 数组中的所有行对象
      events.get('sync_task_created')!.reconnect!()
      await flushPromises()

      if (action === 'start') {
        const fullBtn = wrapper.get('button[aria-label="全量同步"]')
        const incBtn = wrapper.get('button[aria-label="增量同步"]')
        expect(fullBtn.classes()).toContain('is-loading')
        expect(incBtn.attributes('disabled')).toBeDefined()
        await fullBtn.trigger('click')
        await incBtn.trigger('click')
      } else if (action === 'stop') {
        const stopBtn = wrapper.get('button[aria-label="停止同步"]')
        expect(stopBtn.classes()).toContain('is-loading')
        await stopBtn.trigger('click')
      } else {
        const deleteBtn = wrapper.get('button[aria-label="删除同步目录"]')
        expect(deleteBtn.classes()).toContain('is-loading')
        expect(deleteBtn.attributes('disabled')).toBeDefined()
        await deleteBtn.trigger('click')
      }
      await flushPromises()
      expect(reply).toHaveBeenCalledTimes(1)

      pending.resolve(
        action === 'start'
          ? { status: 200, message: '', data: { is_running: 0 } }
          : { status: 200, message: '', data: null },
      )
      await flushPromises()

      if (action === 'start') {
        expect(wrapper.get('button[aria-label="全量同步"]').classes()).not.toContain('is-loading')
        expect(wrapper.get('button[aria-label="增量同步"]').attributes('disabled')).toBeUndefined()
      } else if (action === 'stop') {
        expect(wrapper.get('button[aria-label="停止同步"]').classes()).not.toContain('is-loading')
      } else {
        expect(wrapper.get('button[aria-label="删除同步目录"]').classes()).not.toContain(
          'is-loading',
        )
        expect(
          wrapper.get('button[aria-label="删除同步目录"]').attributes('disabled'),
        ).toBeUndefined()
      }
    },
  )

  it('目录监控扫描在途期间刷新列表与规则仍按目录 ID 保留锁，结束后释放', async () => {
    const pending = createDeferred<APIResponse<unknown>>()
    const { wrapper, getReply, reply, act } = await mountDirectories(0, [12])
    const ruleReads = () =>
      getReply.mock.calls.filter(([url]) => url.endsWith('/directory-uploads')).length
    const ruleReadsBefore = ruleReads()
    reply.mockReturnValueOnce(pending.promise)

    await act('目录监控扫描')
    expect(reply).toHaveBeenCalledTimes(1)
    expect(wrapper.get('button[aria-label="目录监控扫描"]').classes()).toContain('is-loading')

    // 触发全量列表与规则刷新，替换目录与目录监控规则对象
    events.get('sync_task_created')!.reconnect!()
    await flushPromises()
    expect(ruleReads()).toBe(ruleReadsBefore + 1)

    const scanBtn = wrapper.get('button[aria-label="目录监控扫描"]')
    expect(scanBtn.classes()).toContain('is-loading')
    expect(scanBtn.attributes('disabled')).toBeDefined()
    await scanBtn.trigger('click')
    wrapper
      .findAllComponents({ name: 'ElButton' })
      .find((btn) => btn.attributes('aria-label') === '目录监控扫描')!
      .vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(reply).toHaveBeenCalledTimes(1)

    pending.resolve({ status: 200, message: '', data: { accepted: 2 } })
    await flushPromises()
    expect(wrapper.get('button[aria-label="目录监控扫描"]').classes()).not.toContain('is-loading')
    expect(wrapper.get('button[aria-label="目录监控扫描"]').attributes('disabled')).toBeUndefined()

    await act('目录监控扫描')
    expect(reply).toHaveBeenCalledTimes(2)
  })
})

describe('同步目录关联窗口请求归属', () => {
  it.each(['候选目录', '已有绑定'])(
    '%s 读取失败后禁止保存，重试必须等待两份数据都成功',
    async (failedRead) => {
      const { wrapper, getReply, reply, adapter, act } = await mountDirectories()
      getReply.mockImplementation(async (url) =>
        url.endsWith('/scrape/paths')
          ? failedRead === '候选目录'
            ? relationFailure()
            : relationCandidates()
          : failedRead === '已有绑定'
            ? relationFailure()
            : relationSuccess([5]),
      )
      await act('关联刮削目录')
      expect(dialogButton(wrapper, '保存关联').attributes('disabled')).toBeDefined()
      expect(wrapper.getComponent(ElSelect).props('disabled')).toBe(true)
      expect(wrapper.get('[role="dialog"]').text()).toContain('同步目录操作失败，请稍后重试')
      expect(wrapper.text()).not.toContain('private')
      await dialogButton(wrapper, '保存关联').trigger('click')
      expect(reply).not.toHaveBeenCalled()

      const candidates = createDeferred<APIResponse<unknown>>()
      const bindings = createDeferred<APIResponse<unknown>>()
      getReply.mockImplementation((url) =>
        url.endsWith('/scrape/paths') ? candidates.promise : bindings.promise,
      )
      await dialogButton(wrapper, '重新加载').trigger('click')
      candidates.resolve(relationCandidates())
      await flushPromises()
      expect(wrapper.getComponent(ElSelect).props('loading')).toBe(true)
      expect(dialogButton(wrapper, '保存关联').attributes('disabled')).toBeDefined()
      bindings.resolve(relationSuccess([6]))
      await flushPromises()
      expect(wrapper.getComponent(ElSelect).props('modelValue')).toEqual([6])
      expect(wrapper.getComponent(ElSelect).props('loading')).toBe(false)
      expect(dialogButton(wrapper, '保存关联').attributes('disabled')).toBeUndefined()
      await dialogButton(wrapper, '保存关联').trigger('click')
      await flushPromises()
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
      const write = adapter.mock.calls.find(([config]) => config.method === 'post')![0]
      expect(write.url).toMatch(/\/sync\/path\/scrape-paths$/)
      expect(JSON.parse(write.data)).toEqual({ sync_path_id: 12, scrape_path_ids: [6] })
      expect(ElMessage.success).toHaveBeenCalledOnce()
    },
  )

  it.each([
    ['成功', '加载中'],
    ['失败', '加载中'],
    ['成功', '已加载'],
    ['失败', '已加载'],
    ['成功', '加载失败'],
    ['失败', '加载失败'],
  ])('A 绑定读取%s不能改变 B 的%s状态', async (oldResult, currentState) => {
    const { wrapper, getReply, reply, act } = await mountDirectories(0, [12, 13])
    const oldBindings = createDeferred<APIResponse<unknown>>()
    const newBindings = createDeferred<APIResponse<unknown>>()
    getReply.mockImplementation(async (url) => {
      if (url.endsWith('/scrape/paths')) return relationCandidates()
      return url.includes('/12/') ? oldBindings.promise : newBindings.promise
    })
    await act('关联刮削目录')
    await dialogButton(wrapper, '取消').trigger('click')
    await act('关联刮削目录', 1)
    if (currentState !== '加载中') {
      newBindings.resolve(currentState === '已加载' ? relationSuccess([6]) : relationFailure())
      await flushPromises()
    }
    if (currentState === '已加载') {
      wrapper.getComponent(ElSelect).vm.$emit('update:modelValue', [7])
      await flushPromises()
    }
    const currentText = wrapper.get('[role="dialog"]').text()
    vi.mocked(ElMessage.error).mockClear()
    vi.mocked(console.error).mockClear()
    oldBindings.resolve(oldResult === '成功' ? relationSuccess([5]) : relationFailure())
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toBe(currentText)
    expect(wrapper.getComponent(ElSelect).props('modelValue')).toEqual(
      currentState === '已加载' ? [7] : [],
    )
    expect(wrapper.getComponent(ElSelect).props('loading')).toBe(currentState === '加载中')
    expect(dialogButton(wrapper, '保存关联').attributes('disabled') !== undefined).toBe(
      currentState !== '已加载',
    )
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
    if (currentState !== '已加载') {
      await dialogButton(wrapper, '保存关联').trigger('click')
      expect(reply).not.toHaveBeenCalled()
    }
    if (currentState === '加载中') {
      newBindings.resolve(relationSuccess([6]))
      await flushPromises()
      expect(wrapper.getComponent(ElSelect).props('modelValue')).toEqual([6])
      expect(dialogButton(wrapper, '保存关联').attributes('disabled')).toBeUndefined()
    }
  })

  it.each(['成功', '失败'])('A 候选读取%s不能覆盖 B 的候选和选择', async (oldResult) => {
    const { wrapper, getReply, act } = await mountDirectories(0, [12, 13])
    const oldCandidates = createDeferred<APIResponse<unknown>>()
    let candidateReads = 0
    getReply.mockImplementation(async (url) => {
      if (url.endsWith('/scrape/paths')) {
        candidateReads += 1
        return candidateReads === 1 ? oldCandidates.promise : relationCandidates([6, 7])
      }
      return relationSuccess(url.includes('/12/') ? [5] : [6])
    })
    await act('关联刮削目录')
    await dialogButton(wrapper, '取消').trigger('click')
    await act('关联刮削目录', 1)
    const reads = getReply.mock.calls.length
    oldCandidates.resolve(oldResult === '成功' ? relationCandidates([5]) : relationFailure())
    await flushPromises()
    expect(wrapper.getComponent(ElSelect).props('modelValue')).toEqual([6])
    expect(wrapper.findAllComponents(ElOption).map((option) => option.props('value'))).toEqual([
      6, 7,
    ])
    expect(getReply).toHaveBeenCalledTimes(reads)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it.each(['同一目录重开', '直接切换目录'])('%s使旧绑定读取失效', async (transition) => {
    const { wrapper, getReply, act } = await mountDirectories(0, [12, 13])
    const oldBindings = createDeferred<APIResponse<unknown>>()
    let bindingReads = 0
    getReply.mockImplementation(async (url) => {
      if (url.endsWith('/scrape/paths')) return relationCandidates()
      bindingReads += 1
      return bindingReads === 1 ? oldBindings.promise : relationSuccess([6])
    })
    await act('关联刮削目录')
    if (transition === '同一目录重开') {
      wrapper.getComponent(DialogStub).vm.$emit('update:modelValue', false)
    }
    await act('关联刮削目录', transition === '同一目录重开' ? 0 : 1)
    expect(wrapper.getComponent(ElSelect).props('modelValue')).toEqual([6])
    oldBindings.resolve(relationSuccess([5]))
    await flushPromises()
    expect(wrapper.getComponent(ElSelect).props('modelValue')).toEqual([6])
    expect(dialogButton(wrapper, '保存关联').attributes('disabled')).toBeUndefined()
  })

  it.each([
    ['关闭', '成功'],
    ['关闭', '失败'],
    ['卸载', '成功'],
    ['卸载', '失败'],
  ])('%s后旧候选读取%s不再读取绑定或提示', async (lifecycle, oldResult) => {
    const { wrapper, getReply, act } = await mountDirectories()
    const candidates = createDeferred<APIResponse<unknown>>()
    getReply.mockImplementation(async (url) =>
      url.endsWith('/scrape/paths') ? candidates.promise : relationSuccess([5]),
    )
    await act('关联刮削目录')
    if (lifecycle === '关闭') await dialogButton(wrapper, '取消').trigger('click')
    else wrapper.unmount()
    const reads = getReply.mock.calls.length
    candidates.resolve(oldResult === '成功' ? relationCandidates() : relationFailure())
    await flushPromises()
    expect(getReply).toHaveBeenCalledTimes(reads)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it.each([
    ['成功', false],
    ['失败', false],
    ['成功', true],
    ['失败', true],
  ])('A 保存%s不影响 B 窗口或新保存（新保存在途：%s）', async (oldResult, newSaving) => {
    const { wrapper, getReply, reply, adapter, act } = await mountDirectories(0, [12, 13])
    getReply.mockImplementation(async (url) =>
      url.endsWith('/scrape/paths')
        ? relationCandidates()
        : relationSuccess(url.includes('/12/') ? [5] : [6]),
    )
    const oldSave = createDeferred<APIResponse<unknown>>()
    const newSave = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(oldSave.promise).mockReturnValueOnce(newSave.promise)
    await act('关联刮削目录')
    await dialogButton(wrapper, '保存关联').trigger('click')
    await flushPromises()
    expect(reply).toHaveBeenCalledOnce()
    wrapper.getComponent(DirectoryRelationDialog).vm.$emit('update:modelValue', false)
    await flushPromises()
    await act('关联刮削目录', 1)
    expect(dialogButton(wrapper, '保存关联').classes()).not.toContain('is-loading')
    wrapper.getComponent(ElSelect).vm.$emit('update:modelValue', [7])
    await flushPromises()
    if (newSaving) {
      await dialogButton(wrapper, '保存关联').trigger('click')
      await flushPromises()
      expect(reply).toHaveBeenCalledTimes(2)
    }
    oldSave.resolve(oldResult === '成功' ? relationSuccess() : relationFailure())
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(wrapper.getComponent(ElSelect).props('modelValue')).toEqual([7])
    expect(dialogButton(wrapper, '保存关联').classes().includes('is-loading')).toBe(newSaving)
    expect(wrapper.getComponent(ElSelect).props('disabled')).toBe(newSaving)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
    if (!newSaving) {
      await dialogButton(wrapper, '保存关联').trigger('click')
      await flushPromises()
    }
    const writes = adapter.mock.calls
      .filter(([config]) => config.method === 'post')
      .map(([config]) => JSON.parse(config.data))
    expect(writes).toEqual([
      { sync_path_id: 12, scrape_path_ids: [5] },
      { sync_path_id: 13, scrape_path_ids: [7] },
    ])
    newSave.resolve(relationSuccess())
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(ElMessage.success).toHaveBeenCalledOnce()
  })

  it('同一窗口连续确认只提交一次', async () => {
    const { wrapper, reply, act } = await mountDirectories()
    const save = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValue(save.promise)
    await act('关联刮削目录')
    const confirm = dialogButton(wrapper, '保存关联')
    await Promise.all([confirm.trigger('click'), confirm.trigger('click')])
    await flushPromises()
    expect(reply).toHaveBeenCalledOnce()
    save.resolve(relationSuccess())
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(ElMessage.success).toHaveBeenCalledOnce()
  })

  it.each(['成功', '失败'])('卸载后旧保存%s保持静默', async (oldResult) => {
    const { wrapper, reply, act } = await mountDirectories()
    const save = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(save.promise)
    await act('关联刮削目录')
    await dialogButton(wrapper, '保存关联').trigger('click')
    await flushPromises()
    wrapper.unmount()
    save.resolve(oldResult === '成功' ? relationSuccess() : relationFailure())
    await flushPromises()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('停止触发按钮使用 warning 语义、独立定时开关具备可访问名称且关联弹窗使用响应式宽度', async () => {
    const { wrapper, act } = await mountDirectories(2)
    expect(wrapper.get('button[aria-label="停止同步"]').classes()).toContain('el-button--warning')
    expect(wrapper.getComponent(ElSwitch).props('ariaLabel')).toBe('定时同步')
    expect(wrapper.find('input[role="switch"][aria-label="定时同步"]').exists()).toBe(true)
    const contentTooltips = wrapper
      .findAllComponents(ElTooltip)
      .filter((tooltip) => typeof tooltip.props('content') === 'string' && tooltip.props('content'))
    expect(contentTooltips.length).toBeGreaterThan(0)
    for (const tooltip of contentTooltips) {
      expect(tooltip.props('popperClass')).toBe('qms-contained-tooltip')
      expect(tooltip.props('popperOptions')).toMatchObject({ strategy: 'fixed' })
    }
    await act('关联刮削目录')
    const dialog = wrapper.getComponent(DialogStub)
    expect(dialog.attributes('width')).toBe('var(--qms-dialog-width-md)')
    const relationSelect = wrapper.getComponent(ElSelect)
    expect(relationSelect.props('collapseTags')).toBe(true)
    expect(relationSelect.props('collapseTagsTooltip')).toBe(true)
  })

  it('已有目录刷新在途时不追加底部加载卡片', async () => {
    const { wrapper, getReply } = await mountDirectories()
    const pendingReload = createDeferred<APIResponse<unknown>>()
    getReply.mockReturnValueOnce(pendingReload.promise)

    events.get('sync_task_created')!.reconnect!()
    await flushPromises()
    expect(wrapper.findAll('.directory-card')).toHaveLength(1)
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(false)

    pendingReload.resolve(relationSuccess({ list: [], total: 0 }))
    await flushPromises()
  })

  it('保存关联期间锁定弹窗关闭方式，结束后恢复可关闭', async () => {
    const { wrapper, reply, act } = await mountDirectories()
    const save = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(save.promise)

    await act('关联刮削目录')
    const dialog = wrapper.getComponent(DialogStub)
    expect(dialog.props('closeOnClickModal')).toBe(false)
    expect(dialog.props('closeOnPressEscape')).toBe(true)
    expect(dialog.props('showClose')).toBe(true)

    await dialogButton(wrapper, '保存关联').trigger('click')
    await flushPromises()

    expect(dialog.props('closeOnPressEscape')).toBe(false)
    expect(dialog.props('showClose')).toBe(false)
    expect(dialogButton(wrapper, '取消').attributes('disabled')).toBeDefined()
    const done = vi.fn()
    ;(dialog.props('beforeClose') as (fn: () => void) => void)(done)
    expect(done).not.toHaveBeenCalled()
    await dialogButton(wrapper, '取消').trigger('click')
    dialog.vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)

    save.resolve(relationFailure())
    await flushPromises()
    expect(dialog.props('closeOnPressEscape')).toBe(true)
    expect(dialog.props('showClose')).toBe(true)
    expect(dialogButton(wrapper, '取消').attributes('disabled')).toBeUndefined()
    ;(dialog.props('beforeClose') as (fn: () => void) => void)(done)
    expect(done).toHaveBeenCalledOnce()
    await dialogButton(wrapper, '取消').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('未同步目录的最后同步时间展示从未同步，已同步目录展示格式化时间', async () => {
    const syncedAt = Date.UTC(2026, 2, 15, 12, 0, 0)
    const { wrapper } = await mountDirectories(0, [], {
      customDirectories: [
        {
          id: 101,
          base_cid: 'root-a',
          local_path: '/strm-a',
          remote_path: '/remote-a',
          source_type: '115',
          account_id: 1,
          account_name: 'my-account',
          enable_cron: false,
          directory_upload_enabled: false,
          is_running: 0,
          created_at: syncedAt,
          last_sync_at: 0,
        },
        {
          id: 102,
          base_cid: 'root-b',
          local_path: '/strm-b',
          remote_path: '/remote-b',
          source_type: '115',
          account_id: 1,
          account_name: 'my-account',
          enable_cron: false,
          directory_upload_enabled: false,
          is_running: 0,
          created_at: syncedAt,
          last_sync_at: syncedAt,
        },
      ],
      customRules: [],
    })

    const cards = wrapper.findAllComponents(EntityCard)
    expect(cards).toHaveLength(2)
    expect(cards[0]!.text()).toContain('最后同步')
    expect(cards[0]!.text()).toContain('从未同步')
    expect(cards[1]!.text()).toContain('最后同步')
    expect(cards[1]!.text()).not.toContain('从未同步')
    expect(cards[1]!.text()).toContain(formatDateTime(syncedAt))
  })

  it('开启定时同步且存在 next_run_at 时展示下次运行，关闭时隐藏，近期最后同步展示相对时间与绝对时间提示', async () => {
    const now = Date.now()
    const recentSyncAt = now - 2 * 3_600_000
    const nextRunAt = now + 45 * 60_000
    const { wrapper } = await mountDirectories(0, [], {
      customDirectories: [
        {
          id: 201,
          base_cid: 'root-cron-on',
          local_path: '/strm-on',
          remote_path: '/remote-on',
          source_type: '115',
          account_id: 1,
          account_name: 'my-account',
          enable_cron: true,
          next_run_at: nextRunAt,
          directory_upload_enabled: false,
          is_running: 0,
          created_at: recentSyncAt,
          last_sync_at: recentSyncAt,
        },
        {
          id: 202,
          base_cid: 'root-cron-off',
          local_path: '/strm-off',
          remote_path: '/remote-off',
          source_type: '115',
          account_id: 1,
          account_name: 'my-account',
          enable_cron: false,
          next_run_at: nextRunAt,
          directory_upload_enabled: false,
          is_running: 0,
          created_at: recentSyncAt,
          last_sync_at: 0,
        },
      ],
      customRules: [],
    })

    const cards = wrapper.findAllComponents(EntityCard)
    expect(cards).toHaveLength(2)

    expect(cards[0]!.text()).toContain('最后同步')
    expect(cards[0]!.text()).toContain('2 小时前')
    expect(cards[0]!.text()).toContain('下次运行')
    expect(cards[0]!.text()).toContain('分钟后')

    const cardTooltips = cards[0]!.findAllComponents(ElTooltip)
    const syncTooltip = cardTooltips.find(
      (t) => t.props('content') === formatDateTime(recentSyncAt),
    )
    const nextRunTooltip = cardTooltips.find(
      (t) => t.props('content') === formatDateTime(nextRunAt),
    )
    expect(syncTooltip).toBeDefined()
    expect(syncTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(syncTooltip!.props('popperOptions')).toMatchObject({ strategy: 'fixed' })
    expect(nextRunTooltip).toBeDefined()
    expect(nextRunTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(nextRunTooltip!.props('popperOptions')).toMatchObject({ strategy: 'fixed' })

    expect(cards[1]!.text()).not.toContain('下次运行')
    expect(cards[1]!.text()).toContain('从未同步')
  })

  it('页头后处理结果入口为圆形图标按钮并附带 fixed 容器约束 Tooltip', async () => {
    const { wrapper } = await mountDirectories(0, [12], { renderHeaderActions: true })
    const strmResultsBtn = wrapper.get('button[aria-label="查看 STRM 后处理结果"]')
    expect(strmResultsBtn.classes()).toContain('is-circle')

    const strmResultsTooltip = wrapper
      .findAllComponents(ElTooltip)
      .find((t) => t.props('content') === '查看 STRM 后处理结果（Webhook / 上传触发）')
    expect(strmResultsTooltip).toBeDefined()
    expect(strmResultsTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(strmResultsTooltip!.props('popperOptions')).toMatchObject({ strategy: 'fixed' })
  })
})
