import { browseSortOptions } from '../support/browseSort'
import axios, { AxiosError, CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus, { ElDropdown, ElMessage, ElMessageBox, type MessageBoxData } from 'element-plus'
import { createPinia } from 'pinia'
import { defineComponent, h, KeepAlive, nextTick, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppFileManager from '@/views/files/AppFileManager.vue'
import AppSyncRecords from '@/views/sync/AppSyncRecords.vue'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import DirectorySelector from '@/components/files/DirectorySelector.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { createDeferred } from '../support/deferred'

vi.mock('@/composables/useRealtimeEvents', () => ({ useRealtimeEvent: vi.fn() }))

const popoverStub = defineComponent({
  name: 'ElPopover',
  props: {
    visible: { type: Boolean, default: false },
    disabled: { type: Boolean, default: false },
  },
  emits: ['update:visible'],
  setup: (props, { slots, emit }) => {
    return () =>
      h('span', { class: 'el-popover-stub' }, [
        h(
          'span',
          {
            class: 'el-popover-stub__reference',
            onClick: () => {
              if (!props.disabled) emit('update:visible', !props.visible)
            },
          },
          slots.reference?.(),
        ),
        props.visible ? h('div', { class: 'el-popover-stub__content' }, slots.default?.()) : null,
      ])
  },
})

const DialogStub = defineComponent({
  props: { modelValue: Boolean, title: String },
  template:
    '<section v-if="modelValue" role="dialog" :aria-label="title"><slot /><slot name="footer" /></section>',
})
const recordTableStub = defineComponent({
  props: ['rows', 'showSelection', 'columns', 'loading', 'refreshing'],
  emits: ['action', 'selectionChange'],
  template: `<div data-testid="sync-record-table" :data-loading="String(Boolean(loading))" :data-refreshing="String(Boolean(refreshing))">
    <div v-for="row in rows" :key="row.id" class="record-row">
      <span>{{ row.remote_path }}</span>
      <slot name="cell-status" :row="row" />
      <slot name="expand" :row="row" />
      <slot name="actions" :row="row" />
    </div>
    <div v-if="rows.length === 0" class="record-empty">
      <slot name="empty" />
    </div>
    <button v-if="showSelection" @click="$emit('selectionChange', rows)">选择全部记录</button>
  </div>`,
})
const expandFieldLabels: Record<string, string> = {
  status: '状态',
  generation_duration: '生成耗时',
  total_duration: '总耗时',
  ledger_status: '文件记录更新',
  stats: '统计',
  ledger_error: '文件记录更新原因',
}
const readExpandField = (wrapper: VueWrapper, key: string) => {
  const label = expandFieldLabels[key] ?? key
  return wrapper
    .findAll('.sync-detail-metric, .sync-detail-field')
    .find((item) => item.get('.qms-detail-label').text().trim() === label)!
    .get('.qms-detail-val')
    .text()
    .trim()
}
const pageStub = defineComponent({
  props: ['total', 'currentPage'],
  emits: ['currentChange'],
  template: '<button @click="$emit(\'currentChange\', 2)">第二页</button>',
})
const envelope = (data: unknown, status = 200, message = '') => ({
  status,
  data,
  message,
  ...(status >= 400
    ? { error_code: 'TEST_REQUEST_FAILED', instance: '/request-errors/ComponentTestFailure0001' }
    : {}),
})
const file = { id: 'file', name: 'movie.mkv', size: 1024, modified_time: 1, is_directory: false }
const filesPage = { list: [file], total: 1, page: 1, page_size: 50 }
const directory = { id: '/strm', name: '目标目录', path: '/strm' }
const record = {
  id: 1,
  created_at: 1000,
  finish_at: 2000,
  status: 2,
  sub_status: 0,
  total: 3,
  new_strm: 2,
  new_meta: 0,
  new_upload: 0,
  local_path: '/strm',
  remote_path: '原记录',
  fail_reason: '',
}
const accounts = [
  {
    id: 1,
    name: '媒体',
    username: '媒体',
    user_id: '1',
    source_type: '115',
    authorized: true,
    created_at: 1,
  },
  {
    id: 2,
    name: '第二账号',
    username: '第二账号',
    user_id: '2',
    source_type: 'openlist',
    authorized: true,
    created_at: 1,
  },
]
const failure = (errorCode: string, status = 403) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      error_code: errorCode ?? 'TEST_REQUEST_FAILED',
      message: 'private SQL token',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
    config: { method: 'post', url: '/api/path/create?token=private' },
  })
const handled401 = () => {
  const error = failure('AUTHENTICATION_REQUIRED', 401)
  markAuthInvalidationHandled(error)
  return error
}
const button = (wrapper: VueWrapper, label: string) =>
  wrapper.findAll('button').find((item) => item.text().trim() === label)!
const click = async (wrapper: VueWrapper, label: string) => {
  await button(wrapper, label).trigger('click')
  await flushPromises()
}
const confirmSingleDelete = async (wrapper: VueWrapper) => {
  await click(wrapper, '删除')
  expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
  await click(wrapper, '确定删除')
}
const mountPage = async (
  kind: 'files' | 'records' | 'directories' = 'files',
  records = [record],
) => {
  const readReply = vi.fn(
    async (url: string, params?: Record<string, unknown>): Promise<unknown> => {
      if (url.endsWith('/path/sort-options'))
        return envelope(
          browseSortOptions(
            String(params?.source_type),
            params?.scope === 'directories' ? 'directories' : 'files',
          ),
        )
      if (url.endsWith('/account/list')) return envelope(accounts)
      if (url.endsWith('/path/files')) return envelope(filesPage)
      if (url.endsWith('/path/list')) return envelope(params?.parent_id ? [] : [directory])
      return envelope({ records, total: 30 })
    },
  )
  const writeReply = vi.fn(async (): Promise<unknown> => envelope(null))
  const adapter = vi.fn(async (config) => {
    const responseBody =
      config.method === 'get' ? await readReply(config.url, config.params) : await writeReply()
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
  await router.isReady()
  sessionStorage.setItem(
    'qmediasync-page-state',
    JSON.stringify({
      'file-manager': {
        currentPage: 1,
        pageSize: 50,
        filters: { selectedAccountId: 1, currentPath: '', pathItems: '[]' },
        expandedRowKeys: [],
        scrollTop: 0,
      },
    }),
  )
  const wrapper = mount(
    kind === 'files' ? AppFileManager : kind === 'records' ? AppSyncRecords : DirectorySelector,
    {
      props: kind === 'directories' ? { sourceType: 'local' } : {},
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: true,
          ElDialog: DialogStub,
          ElPopover: popoverStub,
          ResponsiveRecordTable: recordTableStub,
          ResponsivePagination: pageStub,
        },
      },
    },
  )
  await flushPromises()
  return { wrapper, adapter, readReply, writeReply }
}
const openCreate = async (wrapper: VueWrapper) => {
  await click(wrapper, '新建文件夹')
  await wrapper.get('input[placeholder="请输入文件夹名称"]').setValue(' 保留名称 ')
}
const fileAction = async (wrapper: VueWrapper, command: string) => {
  await wrapper.get('.file-operation-trigger').trigger('click')
  await flushPromises()
  wrapper.findComponent(ElDropdown).vm.$emit('command', command)
  await flushPromises()
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  sessionStorage.clear()
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as MessageBoxData)
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  vi.restoreAllMocks()
})

describe('file manager HTTP feedback', () => {
  it('keeps the create dialog and name on request failure and allows retry', async () => {
    const { wrapper, writeReply, adapter } = await mountPage()
    expect(wrapper.find('.qms-table').exists()).toBe(true)
    writeReply.mockResolvedValueOnce(envelope(null, 500, '创建目录失败：名称已存在'))
    await openCreate(wrapper)
    await click(wrapper, '确定')
    expect(ElMessage.error).toHaveBeenCalledWith('创建目录失败：名称已存在')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(
      (wrapper.get('input[placeholder="请输入文件夹名称"]').element as HTMLInputElement).value,
    ).toBe(' 保留名称 ')
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/path/files')),
    ).toHaveLength(1)
    await click(wrapper, '确定')
    expect(ElMessage.success).toHaveBeenCalledWith('创建文件夹成功')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it.each(['REQUEST_ORIGIN_INVALID', 'CSRF_TOKEN_INVALID'])(
    'classifies %s without closing create form',
    async (code) => {
      const { wrapper, writeReply } = await mountPage()
      writeReply.mockRejectedValueOnce(failure(code))
      await openCreate(wrapper)
      await click(wrapper, '确定')
      expect(ElMessage.error).toHaveBeenCalledWith(
        expect.stringContaining(code === 'CSRF_TOKEN_INVALID' ? '刷新页面' : '转发配置'),
      )
      expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
    },
  )

  it.each([new CanceledError(), handled401()])(
    'silences cancellation and handled auth failures while retaining create input',
    async (error) => {
      const { wrapper, writeReply } = await mountPage()
      writeReply.mockRejectedValueOnce(error)
      await openCreate(wrapper)
      await click(wrapper, '确定')
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(
        (wrapper.get('input[placeholder="请输入文件夹名称"]').element as HTMLInputElement).value,
      ).toBe(' 保留名称 ')
    },
  )

  it('shows uncertain result on write timeout and does not retry automatically', async () => {
    const { wrapper, writeReply } = await mountPage()
    writeReply.mockRejectedValueOnce(
      new AxiosError('private', 'ETIMEDOUT', { method: 'post', url: '/x', headers: {} } as never),
    )
    await openCreate(wrapper)
    await click(wrapper, '确定')
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('操作结果尚未确认'))
    expect(writeReply).toHaveBeenCalledTimes(1)
  })

  it('rejects deletion failure without refreshing or reporting success', async () => {
    const { wrapper, adapter, writeReply } = await mountPage()
    writeReply.mockResolvedValueOnce(envelope(null, 500, '文件正在使用'))
    await fileAction(wrapper, 'DELETE')
    expect(ElMessage.error).toHaveBeenCalledWith('文件正在使用')
    expect(ElMessage.success).not.toHaveBeenCalled()
    const deletion = adapter.mock.calls.find(([config]) => config.method === 'delete')![0]
    expect(deletion.params).toEqual({ parent_id: '', file_id: 'file', account_id: 1 })
    expect(deletion.data).toBeUndefined()
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/path/files')),
    ).toHaveLength(1)
  })

  it('reports refresh failure as a read failure after successful deletion', async () => {
    const { wrapper, readReply } = await mountPage()
    readReply.mockResolvedValueOnce(envelope(null, 500, '网盘接口限流'))
    await fileAction(wrapper, 'DELETE')
    expect(ElMessage.success).toHaveBeenCalledWith('删除成功')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('加载文件列表失败：网盘接口限流')
    expect(wrapper.text()).toContain('movie.mkv')
  })

  it('submits STRM only once while pending and retains the directory for retry after failure', async () => {
    const { wrapper, writeReply, adapter } = await mountPage()
    const pending = createDeferred<unknown>()
    writeReply.mockReturnValueOnce(pending.promise)
    await fileAction(wrapper, 'STRM_GENERATE')
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')
    await click(wrapper, '选择')
    expect(writeReply).toHaveBeenCalledTimes(1)
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/sync/manual')),
    ).toHaveLength(1)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()

    pending.resolve(envelope(null, 500, '目录未配置'))
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledWith('目录未配置')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(button(wrapper, '选择').attributes('disabled')).toBeUndefined()
    expect(wrapper.text()).toContain('/strm/movie.mkv')
    await click(wrapper, '选择')
    expect(ElMessage.success).toHaveBeenCalledWith('STRM 生成任务已提交')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    const requests = adapter.mock.calls.filter(([config]) => config.url?.endsWith('/sync/manual'))
    expect(requests).toHaveLength(2)
    for (const [config] of requests)
      expect(JSON.parse(config.data)).toEqual({
        path_id: 'file',
        target_path: '/strm',
        account_id: 1,
      })
  })

  it('ignores a stale file-read failure after switching accounts', async () => {
    const { wrapper, readReply } = await mountPage()
    const old = createDeferred<unknown>()
    readReply
      .mockReturnValueOnce(old.promise)
      .mockResolvedValueOnce(envelope(browseSortOptions('openlist')))
      .mockResolvedValueOnce(
        envelope({ ...filesPage, list: [{ ...file, name: 'new-account.mkv' }] }),
      )
    await click(wrapper, '刷新')
    await wrapper.findAll('.account-item')[1]!.trigger('click')
    old.resolve(envelope(null, 500, 'private old read'))
    await flushPromises()
    expect(wrapper.text()).toContain('new-account.mkv')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })
})

describe('directory selector HTTP feedback', () => {
  it('keeps folder name and selection on create failure', async () => {
    const { wrapper, writeReply } = await mountPage('directories')
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await openCreate(wrapper)
    writeReply.mockResolvedValueOnce(envelope(null, 500, '创建目录失败：名称已存在'))
    await click(wrapper, '确定')
    expect(ElMessage.error).toHaveBeenCalledWith('创建目录失败：名称已存在')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(
      (wrapper.get('input[placeholder="请输入文件夹名称"]').element as HTMLInputElement).value,
    ).toBe(' 保留名称 ')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
  })

  it.each([new CanceledError(), handled401()])(
    'does not replace a cancelled/auth child refresh with a generic error',
    async (error) => {
      const { wrapper, readReply } = await mountPage('directories')
      await wrapper.get('[role="treeitem"]').trigger('click')
      await flushPromises()
      readReply.mockResolvedValueOnce(envelope([directory])).mockRejectedValueOnce(error)
      await click(wrapper, '刷新')
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(wrapper.text()).toContain('目标目录')
    },
  )

  it('classifies child load failure and keeps retry available', async () => {
    const { wrapper, readReply } = await mountPage('directories')
    readReply.mockRejectedValueOnce(new AxiosError('private', 'ERR_NETWORK'))
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('无法获取服务器响应'))
    expect(wrapper.find('[role="treeitem"]').attributes('aria-expanded')).toBe('true')
    expect(wrapper.text()).toContain('重试')
  })
})

describe('sync records HTTP feedback', () => {
  it('rejects single deletion business failure without reporting success', async () => {
    const { wrapper, writeReply, readReply } = await mountPage('records')
    writeReply.mockResolvedValueOnce(envelope(null, 500, '记录不存在'))
    await confirmSingleDelete(wrapper)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('记录不存在')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(readReply).toHaveBeenCalledTimes(1)
  })

  it('行内单条删除经 InlineConfirmPopover 支持取消、Esc 与在途防重入', async () => {
    const { wrapper, writeReply } = await mountPage('records')

    // 取消按钮关闭气泡，不发删除请求
    await click(wrapper, '删除')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    await click(wrapper, '取消')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(writeReply).not.toHaveBeenCalled()

    // Esc 关闭气泡，不发删除请求
    await click(wrapper, '删除')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(writeReply).not.toHaveBeenCalled()

    // 确认后在途期间禁用删除按钮并阻止重入
    const pendingDelete = createDeferred<unknown>()
    writeReply.mockReturnValueOnce(pendingDelete.promise)
    await confirmSingleDelete(wrapper)
    expect(writeReply).toHaveBeenCalledTimes(1)
    expect(button(wrapper, '删除').attributes('disabled')).toBeDefined()
    await button(wrapper, '删除').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(writeReply).toHaveBeenCalledTimes(1)

    pendingDelete.resolve(envelope(null))
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledWith('删除成功')
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
  })

  it('removes confirmed deletions, keeps failed selection and reports partial cleanup safely', async () => {
    const remaining = { ...record, id: 2, remote_path: '未删除记录' }
    const { wrapper, writeReply, readReply, adapter } = await mountPage('records', [
      record,
      remaining,
    ])
    expect(wrapper.get('.sync-batch-bar').text()).toContain('批量删除')
    expect(wrapper.find('.sync-batch-strip').exists()).toBe(false)
    await click(wrapper, '批量删除')
    expect(wrapper.get('.sync-batch-bar').text()).toContain('完成')
    expect(wrapper.get('.sync-batch-count').text()).toBe('已选 0 条')
    await click(wrapper, '选择全部记录')
    expect(wrapper.get('.sync-batch-count').text()).toBe('已选 2 条')
    writeReply.mockResolvedValueOnce(
      envelope(
        { deleted_ids: [1], failures: [{ id: 2, reason: 'private log path' }] },
        500,
        '部分同步记录删除失败',
      ),
    )
    readReply.mockResolvedValueOnce(envelope({ records: [remaining], total: 29 }))
    await click(wrapper, '删除选中')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    await click(wrapper, '确定删除')
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '已删除 1 条同步记录；部分同步记录删除失败',
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.text()).not.toContain('原记录')
    expect(wrapper.text()).toContain('未删除记录')
    expect(JSON.stringify(vi.mocked(ElMessage.error).mock.calls)).not.toContain('private')
    expect(readReply).toHaveBeenCalledTimes(2)
    expect(writeReply).toHaveBeenCalledTimes(1)
    expect(wrapper.get('.sync-batch-count').text()).toBe('已选 1 条')
    expect(button(wrapper, '删除选中').attributes('disabled')).toBeUndefined()
    const request = adapter.mock.calls.find(([config]) => config.method === 'post')![0]
    expect(request.timeout).toBe(60000)
    expect(request.headers.get('Content-Type')).toBe('application/json')
    await click(wrapper, '删除选中')
    await click(wrapper, '确定删除')
    expect(ElMessage.success).toHaveBeenCalledWith('批量删除成功')
    expect(wrapper.get('.sync-batch-count').text()).toBe('已选 0 条')
    expect(button(wrapper, '删除选中').attributes('disabled')).toBeDefined()
  })

  it('分段控件零请求即时按状态过滤当前页记录，空筛选提供查看全部复位且批量删除支持取消', async () => {
    const rows = [
      { ...record, id: 1, status: 1, remote_path: '运行中目录' },
      { ...record, id: 2, status: 2, remote_path: '已完成目录' },
      { ...record, id: 3, status: 3, remote_path: '失败目录' },
      { ...record, id: 4, status: 5, remote_path: '扫描不完整目录' },
    ]
    const { wrapper, readReply, writeReply } = await mountPage('records', rows)

    expect(wrapper.find('.sync-table').exists()).toBe(true)
    expect(wrapper.find('.sync-table').classes()).not.toContain('qms-table')
    expect(readReply).toHaveBeenCalledTimes(1)
    expect(wrapper.findAll('.record-row')).toHaveLength(4)

    const clickSegment = async (label: string) => {
      const item = wrapper.findAll('.el-segmented__item').find((el) => el.text().trim() === label)
      expect(item, `分段选项 ${label}`).toBeDefined()
      await item!.get('input').setValue(true)
      await nextTick()
    }

    await clickSegment('进行中')
    expect(wrapper.findAll('.record-row')).toHaveLength(1)
    expect(wrapper.text()).toContain('运行中目录')

    await clickSegment('失败')
    expect(wrapper.findAll('.record-row')).toHaveLength(1)
    expect(wrapper.text()).toContain('失败目录')

    await clickSegment('部分/不完整')
    expect(wrapper.findAll('.record-row')).toHaveLength(1)
    expect(wrapper.text()).toContain('扫描不完整目录')

    // 切到无匹配记录的筛选时展示空筛选说明与「查看全部」复位按钮
    await clickSegment('已取消')
    expect(wrapper.findAll('.record-row')).toHaveLength(0)
    expect(wrapper.get('.record-empty').text()).toContain('当前页无符合条件的同步记录')
    await click(wrapper, '查看全部')
    expect(wrapper.findAll('.record-row')).toHaveLength(4)
    expect(readReply).toHaveBeenCalledTimes(1)

    // 批量删除使用 InlineConfirmPopover，取消与 Esc 均不发送删除请求
    await click(wrapper, '批量删除')
    await click(wrapper, '选择全部记录')
    await click(wrapper, '删除选中')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    await click(wrapper, '取消')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(writeReply).not.toHaveBeenCalled()
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
  })

  it.each([new CanceledError(), handled401()])(
    'silences cancellation and handled 401 during deletion',
    async (error) => {
      const { wrapper, writeReply } = await mountPage('records')
      writeReply.mockRejectedValueOnce(error)
      await confirmSingleDelete(wrapper)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
    },
  )

  it('reports successful deletion separately from a failed snapshot reload', async () => {
    const { wrapper, readReply } = await mountPage('records')
    readReply.mockResolvedValueOnce(envelope(null, 500, '数据库繁忙'))
    await confirmSingleDelete(wrapper)
    expect(ElMessage.success).toHaveBeenCalledWith('删除成功')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('加载同步记录失败：数据库繁忙')
    expect(wrapper.text()).toContain('原记录')
  })

  it('ignores stale read failure when a newer page is pending', async () => {
    const { wrapper, readReply } = await mountPage('records')
    const old = createDeferred<unknown>()
    readReply
      .mockReturnValueOnce(old.promise)
      .mockResolvedValueOnce(
        envelope({ records: [{ ...record, remote_path: '新页面' }], total: 30 }),
      )
    await confirmSingleDelete(wrapper)
    await click(wrapper, '第二页')
    old.resolve(envelope(null, 500, 'private old SQL'))
    await flushPromises()
    await nextTick()
    expect(wrapper.text()).toContain('新页面')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('翻页期间保留旧行进入降暗态、立即清空勾选并阻止旧行删除，返回后原子替换', async () => {
    const { wrapper, readReply, writeReply } = await mountPage('records')
    await click(wrapper, '批量删除')
    await click(wrapper, '选择全部记录')
    expect(wrapper.get('.sync-batch-count').text()).toBe('已选 1 条')

    const pageTwo = createDeferred<unknown>()
    readReply.mockReturnValueOnce(pageTwo.promise)
    await click(wrapper, '第二页')

    expect(wrapper.get('[data-testid="sync-record-table"]').attributes('data-refreshing')).toBe(
      'true',
    )
    expect(wrapper.text()).toContain('原记录')
    expect(wrapper.get('.sync-batch-count').text()).toBe('已选 0 条')
    expect(button(wrapper, '删除选中').attributes('disabled')).toBeDefined()
    expect(writeReply).not.toHaveBeenCalled()

    pageTwo.resolve(
      envelope({ records: [{ ...record, id: 2, remote_path: '第二页记录' }], total: 30 }),
    )
    await flushPromises()
    expect(wrapper.get('[data-testid="sync-record-table"]').attributes('data-refreshing')).toBe(
      'false',
    )
    expect(wrapper.text()).toContain('第二页记录')
    expect(wrapper.text()).not.toContain('原记录')
  })

  it('真实表格批量删除后刷新失败仍通过 clearSelection 清理内部勾选态，后续不复活已删行', async () => {
    const row1 = { ...record, id: 1, remote_path: '目录 1' }
    const row2 = { ...record, id: 2, remote_path: '目录 2' }
    const readReply = vi
      .fn()
      .mockResolvedValueOnce(envelope({ records: [row1, row2], total: 2 }))
      .mockResolvedValueOnce(envelope(null, 500, '刷新失败'))
      .mockResolvedValueOnce(envelope({ records: [], total: 0 }))
    const writeReply = vi.fn().mockResolvedValue(envelope(null))
    const adapter = vi.fn(async (config) => {
      const body = config.method === 'get' ? await readReply() : await writeReply()
      return {
        config,
        status: (body as { status: number }).status,
        statusText: 'OK',
        headers: {},
        data: body,
      }
    })
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()

    const wrapper = mount(AppSyncRecords, {
      attachTo: document.body,
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: true,
          ElPopover: popoverStub,
          ResponsivePagination: pageStub,
        },
      },
    })
    await flushPromises()

    expect(wrapper.get('.el-table').classes()).toContain('qms-table')

    await click(wrapper, '批量删除')
    const checkboxes = () => wrapper.findAll('.el-table__body-wrapper .el-checkbox__original')
    await checkboxes()[0]!.setValue(true)
    await flushPromises()

    await click(wrapper, '删除选中')
    await click(wrapper, '确定删除')
    // 批量删除成功但随后的列表刷新失败，row1 仍保留在当前表格，但内部勾选态必须已清空
    expect((checkboxes()[0]!.element as HTMLInputElement).checked).toBe(false)

    // 仅勾选 row2 再次批量删除，不得把 row1 一起静默提交
    await checkboxes()[1]!.setValue(true)
    await flushPromises()
    await click(wrapper, '删除选中')
    await click(wrapper, '确定删除')

    const deleteBodies = adapter.mock.calls
      .filter(([config]) => config.method === 'post')
      .map(([config]) => JSON.parse(config.data as string))
    expect(deleteBodies).toEqual([{ ids: [1] }, { ids: [2] }])
  })
})

describe('同步记录后台状态', () => {
  it('HTTP 刷新、后台事件和重连保留生成结果并更新总耗时', async () => {
    vi.mocked(useRealtimeEvent).mockClear()
    const { wrapper, readReply } = await mountPage('records')
    const field = (key: string) => readExpandField(wrapper, key)
    expect(field('generation_duration')).toBe('1 秒')
    expect(field('ledger_status')).toBe('未记录')
    expect(field('total_duration')).toBe('未记录')
    const handlers = vi.mocked(useRealtimeEvent).mock.calls
    const reconnect = handlers.find(([name]) => name === 'sync_task_created')![2]!
    const update = handlers.find(([name]) => name === 'sync_task_updated')![1]
    const pending = {
      ...record,
      ledger_status: 'pending',
      generation_duration_ms: 123,
      total_duration_ms: null,
    }
    readReply.mockResolvedValueOnce(envelope({ records: [pending], total: 1 }))
    reconnect()
    await flushPromises()
    expect(wrapper.text()).toContain('等待后台更新记录')
    expect(field('generation_duration')).toBe('123 ms')
    expect(field('total_duration')).toBe('统计中')
    update({
      sync_id: 1,
      sequence: 1,
      status: 1,
      total: 0,
      new_strm: 0,
      finish_at: 0,
      ledger_status: 'failed',
      ledger_finished_at: 10,
      ledger_error: '写入失败',
      generation_duration_ms: 999,
      total_duration_ms: 1234,
    })
    await flushPromises()
    expect(field('status')).toBe('已完成')
    expect(field('stats')).toContain('STRM 2')
    expect(field('generation_duration')).toBe('123 ms')
    expect(field('total_duration')).toBe('1.23 秒')
    expect(field('ledger_error')).toBe('写入失败')
    const failed = {
      ...pending,
      total_duration_ms: 1234,
      ledger_status: 'failed',
      ledger_finished_at: 10,
      ledger_error: '写入失败',
    }
    readReply.mockResolvedValueOnce(envelope({ records: [failed], total: 1 }))
    reconnect()
    await flushPromises()
    expect(field('generation_duration')).toBe('123 ms')
    expect(field('total_duration')).toBe('1.23 秒')
    expect(wrapper.text()).toContain('记录更新失败')
  })
})

describe('同步记录 HTTP 快照与实时事件交错', () => {
  const snapshot = (ledger_status: string, ledger_finished_at?: number) =>
    envelope({ records: [{ ...record, ledger_status, ledger_finished_at }], total: 30 })
  const mountRecords = async () => {
    vi.mocked(useRealtimeEvent).mockClear()
    const page = await mountPage('records')
    const handlers = vi.mocked(useRealtimeEvent).mock.calls
    const refresh = handlers.find(([name]) => name === 'strm_sync_task_start')![1]
    const update = handlers.find(([name]) => name === 'sync_task_updated')![1]
    const patch = (ledger_status: string, sequence: number) =>
      update({
        ...record,
        sync_id: record.id,
        sync_path_id: 2,
        sequence,
        ledger_status,
        ledger_finished_at: ledger_status === 'running' ? null : 10_000,
        ledger_error: ledger_status === 'failed' ? '事务写入失败' : '',
      })
    return {
      ...page,
      refresh: () => refresh({}),
      patch,
      field: (key: string) => readExpandField(page.wrapper, key),
    }
  }

  it.each([
    ['completed', '记录更新完成'],
    ['failed', '记录更新失败'],
  ])('旧快照合并 %s 事件并保留终态，不补读', async (status, label) => {
    const { readReply, refresh, patch, field } = await mountRecords()
    const old = createDeferred<unknown>()
    readReply.mockReturnValueOnce(old.promise)
    refresh()
    patch(status, 1)
    await flushPromises()
    expect(field('ledger_status')).toBe(label)
    expect(field('generation_duration')).toBe('1 秒')
    expect(field('total_duration')).toBe('9 秒')
    expect(readReply).toHaveBeenCalledTimes(2)

    old.resolve(snapshot('running'))
    await flushPromises()
    expect(field('ledger_status')).toBe(label)
    expect(field('total_duration')).toBe('9 秒')
    if (status === 'failed') expect(field('ledger_error')).toBe('事务写入失败')
    expect(readReply).toHaveBeenCalledTimes(2)
  })

  it('在途请求收到多个有效事件后合并快照，不补读', async () => {
    const { readReply, refresh, patch, field } = await mountRecords()
    const old = createDeferred<unknown>()
    readReply.mockReturnValueOnce(old.promise).mockResolvedValueOnce(snapshot('completed', 10_000))
    refresh()
    patch('running', 1)
    patch('running', 2)
    patch('completed', 3)
    await flushPromises()
    expect(readReply).toHaveBeenCalledTimes(2)
    expect(field('ledger_status')).toBe('记录更新完成')

    old.resolve(snapshot('running'))
    await flushPromises()
    expect(field('ledger_status')).toBe('记录更新完成')
    expect(readReply).toHaveBeenCalledTimes(2)
  })

  it('普通生成进度连续到达时只合并状态，旧 HTTP 响应不回退生成终态', async () => {
    const { readReply, refresh, field } = await mountRecords()
    const update = vi
      .mocked(useRealtimeEvent)
      .mock.calls.find(([name]) => name === 'sync_task_updated')![1]
    readReply.mockResolvedValueOnce(envelope({ records: [{ ...record, status: 1 }], total: 1 }))
    refresh()
    await flushPromises()
    const old = createDeferred<unknown>()
    readReply.mockClear().mockReturnValueOnce(old.promise)
    refresh()
    for (let sequence = 1; sequence <= 6; sequence++) {
      update({
        sync_id: 1,
        sequence,
        status: sequence === 6 ? 2 : 1,
        sub_status: 0,
        total: sequence,
        new_strm: sequence,
        finish_at: sequence === 6 ? 10_000 : 0,
        created_at: 1000,
      })
      await flushPromises()
    }
    old.resolve(envelope({ records: [{ ...record, status: 1, new_strm: 0 }], total: 1 }))
    await flushPromises()
    expect(field('status')).toBe('已完成')
    expect(field('stats')).toContain('STRM 6')
    expect(readReply).toHaveBeenCalledTimes(1)
  })

  it('在途请求的多个结构变化合并一次必要补读', async () => {
    const { readReply, refresh, field } = await mountRecords()
    const deleted = vi
      .mocked(useRealtimeEvent)
      .mock.calls.find(([name]) => name === 'sync_task_deleted')![1]
    const old = createDeferred<unknown>()
    readReply.mockReturnValueOnce(old.promise).mockResolvedValueOnce(snapshot('completed', 10_000))
    refresh()
    deleted({ sync_id: 50, deleted: true })
    deleted({ sync_id: 51, deleted: true })
    old.resolve(snapshot('running'))
    await flushPromises()
    expect(readReply).toHaveBeenCalledTimes(3)
    expect(field('ledger_status')).toBe('记录更新完成')
  })

  it('在途刷新期间 SSE 删除当前页记录使旧快照失效，补读失败时不复活已删除行或回退旧总数', async () => {
    const { wrapper, readReply, refresh } = await mountRecords()
    const deleted = vi
      .mocked(useRealtimeEvent)
      .mock.calls.find(([name]) => name === 'sync_task_deleted')![1]
    expect(wrapper.text()).toContain('原记录')
    expect(wrapper.getComponent(pageStub).props('total')).toBe(30)

    const old = createDeferred<unknown>()
    readReply
      .mockReturnValueOnce(old.promise)
      .mockResolvedValueOnce(envelope(null, 500, '补读失败'))
    refresh()
    deleted({ sync_id: record.id, deleted: true })
    await flushPromises()
    expect(wrapper.text()).not.toContain('原记录')
    expect(wrapper.getComponent(pageStub).props('total')).toBe(29)

    old.resolve(envelope({ records: [record], total: 30 }))
    await flushPromises()
    expect(readReply).toHaveBeenCalledTimes(3)
    expect(wrapper.text()).not.toContain('原记录')
    expect(wrapper.getComponent(pageStub).props('total')).toBe(29)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('加载同步记录失败：补读失败')
  })

  it('重复或旧序号事件不覆盖终态，也不使当前快照失效或补读', async () => {
    const { readReply, refresh, patch, field } = await mountRecords()
    patch('completed', 3)
    const current = createDeferred<unknown>()
    readReply.mockReturnValueOnce(current.promise)
    refresh()
    patch('failed', 3)
    patch('running', 2)
    await flushPromises()
    expect(field('ledger_status')).toBe('记录更新完成')

    current.resolve(snapshot('completed', 11_000))
    await flushPromises()
    expect(field('total_duration')).toBe('10 秒')
    expect(readReply).toHaveBeenCalledTimes(2)
  })

  it('没有在途请求时直接应用普通事件，不额外读取列表', async () => {
    const { readReply, patch, field } = await mountRecords()
    patch('running', 1)
    await flushPromises()
    expect(field('ledger_status')).toBe('后台更新记录中')
    patch('completed', 2)
    await flushPromises()
    expect(field('ledger_status')).toBe('记录更新完成')
    expect(readReply).toHaveBeenCalledTimes(1)
  })

  it('读取失败只提示一次并保留请求期间的事件结果，不补读', async () => {
    const { readReply, refresh, patch, field } = await mountRecords()
    const old = createDeferred<unknown>()
    readReply.mockReturnValueOnce(old.promise)
    refresh()
    patch('completed', 1)
    old.resolve(envelope(null, 500, '数据库繁忙'))
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('加载同步记录失败：数据库繁忙')
    expect(field('ledger_status')).toBe('记录更新完成')
    expect(readReply).toHaveBeenCalledTimes(2)
  })

  it('查询切换的补读使用新页码，不恢复旧页记录', async () => {
    const { wrapper, readReply, refresh, patch } = await mountRecords()
    const old = createDeferred<unknown>()
    readReply
      .mockReturnValueOnce(old.promise)
      .mockResolvedValueOnce(
        envelope({ records: [{ ...record, id: 2, remote_path: '第二页记录' }], total: 30 }),
      )
    refresh()
    patch('completed', 1)
    await click(wrapper, '第二页')
    old.resolve(snapshot('running'))
    await flushPromises()
    expect(wrapper.text()).toContain('第二页记录')
    expect(wrapper.text()).not.toContain('原记录')
    expect(readReply).toHaveBeenCalledTimes(3)
    expect(readReply.mock.lastCall?.[1]).toEqual({ page: 2, page_size: 20 })
  })

  it('卸载后不补读，也不显示旧请求错误', async () => {
    const { wrapper, readReply, refresh, patch } = await mountRecords()
    const old = createDeferred<unknown>()
    readReply.mockReturnValueOnce(old.promise)
    refresh()
    patch('completed', 1)
    wrapper.unmount()
    old.resolve(envelope(null, 500, '旧快照失败'))
    await flushPromises()
    expect(readReply).toHaveBeenCalledTimes(2)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('当前页越界时回退到末页并只补读一次，总数为 0 时复位至第一页不重复请求', async () => {
    sessionStorage.setItem(
      'qmediasync-page-state',
      JSON.stringify({
        'sync-records': {
          currentPage: 3,
          pageSize: 20,
          filters: { status: 'all' },
          expandedRowKeys: [],
          scrollTop: 0,
        },
      }),
    )
    const requestedPages: number[] = []
    const readReply = vi.fn(async (_url: string, params?: Record<string, unknown>) => {
      const page = Number(params?.page ?? 1)
      requestedPages.push(page)
      if (requestedPages.length === 1) {
        return envelope({ records: [], total: 25 })
      }
      if (requestedPages.length === 2) {
        return envelope({
          records: [{ ...record, id: 21, remote_path: '回退后的第二页记录' }],
          total: 25,
        })
      }
      return envelope({ records: [], total: 0 })
    })
    const adapter = vi.fn(async (config) => {
      const body = await readReply(config.url, config.params)
      return {
        config,
        status: (body as { status: number }).status,
        statusText: 'OK',
        headers: {},
        data: body,
      }
    })
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()
    vi.mocked(useRealtimeEvent).mockClear()

    const wrapper = mount(AppSyncRecords, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: true,
          ElDialog: DialogStub,
          ElPopover: popoverStub,
          ResponsiveRecordTable: recordTableStub,
          ResponsivePagination: pageStub,
        },
      },
    })
    await flushPromises()

    expect(requestedPages).toEqual([3, 2])
    expect(wrapper.text()).toContain('回退后的第二页记录')
    expect(wrapper.getComponent(pageStub).props('currentPage')).toBe(2)

    // 总数归零时将当前页复位到 1，不再发起多余请求
    const legacyRefresh = vi
      .mocked(useRealtimeEvent)
      .mock.calls.find(([name]) => name === 'strm_sync_task_complete')![1]
    legacyRefresh({})
    await flushPromises()
    expect(requestedPages).toEqual([3, 2, 2])
    const savedState = JSON.parse(sessionStorage.getItem('qmediasync-page-state') || '{}')
    expect(savedState['sync-records'].currentPage).toBe(1)
  })

  it('KeepAlive 停用期间忽略 sync_task_updated，重新激活时拉取最新列表状态', async () => {
    const initialRecord = {
      ...record,
      ledger_status: 'running',
      ledger_finished_at: null,
      remote_path: '停用前记录',
    }
    const activationReload = createDeferred<unknown>()
    const readReply = vi
      .fn()
      .mockResolvedValueOnce(envelope({ records: [initialRecord], total: 1 }))
      .mockReturnValueOnce(activationReload.promise)
    const adapter = vi.fn(async (config) => {
      const body =
        config.method === 'get' ? await readReply(config.url, config.params) : envelope(null)
      return {
        config,
        status: (body as { status: number }).status,
        statusText: 'OK',
        headers: {},
        data: body,
      }
    })
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', component: { template: '<div />' } }],
    })
    await router.push('/')
    await router.isReady()
    vi.mocked(useRealtimeEvent).mockClear()

    const active = ref(true)
    const Host = defineComponent({
      setup: () => () => h(KeepAlive, () => (active.value ? h(AppSyncRecords) : h('div', 'idle'))),
    })

    const wrapper = mount(Host, {
      global: {
        plugins: [createPinia(), router],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: true,
          ElDialog: DialogStub,
          ElPopover: popoverStub,
          ResponsiveRecordTable: recordTableStub,
          ResponsivePagination: pageStub,
        },
      },
    })
    await flushPromises()

    expect(readReply).toHaveBeenCalledTimes(1)
    expect(readExpandField(wrapper, 'ledger_status')).toBe('后台更新记录中')

    const update = vi
      .mocked(useRealtimeEvent)
      .mock.calls.find(([name]) => name === 'sync_task_updated')![1]

    // 停用缓存页：isPageActive 置为 false
    active.value = false
    await flushPromises()
    await nextTick()

    // 停用期间收到 sync_task_updated 必须被忽略（既不改动缓存状态，也不触发列表补读或污染序号）
    update({
      ...initialRecord,
      sync_id: initialRecord.id,
      sequence: 1,
      status: 3,
      new_strm: 99,
      ledger_status: 'failed',
      ledger_finished_at: 10,
      ledger_error: '停用期间事件应被忽略',
    })
    await flushPromises()
    expect(readReply).toHaveBeenCalledTimes(1)

    // 重新激活：触发一次新快照拉取；响应未返回前缓存行仍保留停用前状态，未被停用期间事件改写
    active.value = true
    await flushPromises()
    await nextTick()

    expect(readReply).toHaveBeenCalledTimes(2)
    expect(readExpandField(wrapper, 'ledger_status')).toBe('后台更新记录中')
    expect(wrapper.text()).not.toContain('停用期间事件应被忽略')

    // 激活刷新返回后渲染服务端最新状态
    activationReload.resolve(
      envelope({
        records: [
          {
            ...initialRecord,
            remote_path: '激活刷新后记录',
            ledger_status: 'completed',
            ledger_finished_at: 12,
          },
        ],
        total: 1,
      }),
    )
    await flushPromises()

    expect(wrapper.text()).toContain('激活刷新后记录')
    expect(readExpandField(wrapper, 'ledger_status')).toBe('记录更新完成')
  })
})
