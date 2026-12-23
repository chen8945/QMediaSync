// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus, { ElMessage } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, Fragment, h, KeepAlive, ref, type VNode } from 'vue'
import StrmResultsDialog from '@/components/sync/StrmResultsDialog.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import { notifyHttpError } from '@/utils/httpErrorNotification'

const get = vi.fn()
const post = vi.fn()
vi.mock('@/http/client', () => ({ useHttpClient: () => ({ get, post }) }))
vi.mock('@/utils/httpErrorNotification', () => ({ notifyHttpError: vi.fn() }))
const rows = [
  {
    id: 5,
    task_type: 'directory_scan',
    directory_path: '/movies',
    status: 'completed',
    total_items: 2,
    accepted_items: 1,
    failed_items: 0,
    skipped_items: 1,
  },
]

describe('STRM 后处理结果', () => {
  enableAutoUnmount(afterEach)

  beforeEach(() => {
    get.mockReset()
    post.mockReset()
    vi.mocked(notifyHttpError).mockReset()
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    document.body.innerHTML = ''
  })

  it('按目录读取结果，展示独立计数并能查看跳过子项', async () => {
    get.mockResolvedValueOnce({
      status: 200,
      data: { status: 200, data: { items: rows, total: 1 } },
    })
    const wrapper = mount(StrmResultsDialog, {
      props: { modelValue: true, syncPathId: 8 },
      global: {
        directives: { loading: () => {} },
        stubs: {
          ElDrawer: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
          ElButton: { template: '<button><slot /></button>' },
          ElTag: {
            props: ['type'],
            template: '<span class="el-tag" :data-type="type"><slot /></span>',
          },
          ElTable: defineComponent({
            props: ['data'],
            setup(props, { slots }) {
              const flattenColumns = (nodes: VNode[] = []): VNode[] =>
                nodes.flatMap((node) =>
                  node.type === Fragment && Array.isArray(node.children)
                    ? flattenColumns(node.children as VNode[])
                    : typeof node.type === 'symbol'
                      ? []
                      : [node],
                )
              return () =>
                h(
                  'div',
                  (props.data as unknown[]).flatMap((row, index) =>
                    flattenColumns(slots.default?.() ?? []).map((vnode) =>
                      h(
                        vnode.type as object,
                        {},
                        {
                          default: () =>
                            vnode.children &&
                            typeof vnode.children === 'object' &&
                            'default' in vnode.children
                              ? (vnode.children.default as (p: unknown) => unknown)({
                                  row,
                                  $index: index,
                                })
                              : '',
                        },
                      ),
                    ),
                  ),
                )
            },
          }),
          ElTableColumn: { template: '<div><slot /></div>' },
          ResponsivePagination: true,
        },
      },
    })
    try {
      await flushPromises()
      expect(wrapper.find('[data-title="STRM 后处理结果"]').exists()).toBe(true)
      const tipText = wrapper.get('.strm-results-dialog__tip').text()
      expect(tipText).toContain('Webhook')
      expect(tipText).toContain('目录监控上传')
      expect(tipText).toContain('上传队列')
      expect(tipText).toContain('同步记录')
      expect(wrapper.find('.strm-results-dialog__table-wrap').exists()).toBe(true)
      expect(wrapper.find('.qms-table').exists()).toBe(true)
      expect(wrapper.get('.strm-results-dialog__id').text()).toBe('#5')
      expect(wrapper.get('.strm-results-dialog__id').classes()).toContain('qms-mono')
      expect(wrapper.get('.el-tag').attributes('data-type')).toBe('success')
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ sync_path_id: 8, page_size: 20 }),
      })
      expect(wrapper.text()).toMatch(/完成 1.*失败 0.*跳过 1/)
      get.mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          data: {
            items: [
              {
                id: 6,
                task_type: 'file',
                file_name: 'sample.mkv',
                status: 'skipped',
                skip_reason: '视频文件小于最小大小要求',
              },
            ],
            total: 1,
          },
        },
      })
      await wrapper
        .findAll('button')
        .find((button) => button.text() === '查看子项')!
        .trigger('click')
      await flushPromises()
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ parent_task_id: 5 }),
      })
      expect(wrapper.text()).toContain('已跳过')
      expect(wrapper.get('.el-tag').attributes('data-type')).toBe('warning')
      expect(wrapper.get('.strm-results-dialog__skip-reason').text()).toBe(
        '视频文件小于最小大小要求',
      )
      get.mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          data: { items: [{ id: 6, task_type: 'directory_scan', status: 'future' }], total: 1 },
        },
      })
      await wrapper
        .findAll('button')
        .find((button) => button.text() === '刷新结果')!
        .trigger('click')
      await flushPromises()
      expect(wrapper.text()).toContain('未知状态（future）')
      for (const label of ['总计', '完成', '失败', '跳过']) {
        expect(wrapper.text()).toContain(`${label} 未记录`)
      }
      get.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: [], total: 0 } },
      })
      await wrapper
        .findAll('button')
        .find((button) => button.text() === '返回任务列表')!
        .trigger('click')
      await flushPromises()
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ sync_path_id: 8, parent_task_id: undefined }),
      })
    } finally {
      wrapper.unmount()
    }
  })

  it('向 ResponsivePagination 透传响应式 isMobile，移动端真实 ElTable 隐藏表头并渲染摘要行与子项操作', async () => {
    let wrapper: VueWrapper | undefined
    try {
      vi.stubGlobal('innerWidth', 390)
      window.dispatchEvent(new Event('resize'))
      get.mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          data: {
            items: [
              ...rows,
              {
                id: 9,
                task_type: 'file',
                file_name: 'clip.mkv',
                status: 'skipped',
                skip_reason: '视频过小',
              },
            ],
            total: 2,
          },
        },
      })

      wrapper = mount(StrmResultsDialog, {
        props: { modelValue: true, syncPathId: 8 },
        global: {
          plugins: [ElementPlus],
          stubs: {
            ElDrawer: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
            ResponsivePagination: true,
          },
        },
      })
      await flushPromises()

      expect(wrapper.find('.strm-results-dialog').exists()).toBe(true)
      expect(wrapper.find('.strm-results-dialog__toolbar').exists()).toBe(true)
      expect(wrapper.findComponent(ResponsivePagination).props('isMobile')).toBe(true)
      expect(wrapper.find('.el-table__header-wrapper').exists()).toBe(false)

      const mobileRows = wrapper.findAll('.strm-results-dialog__mobile-row')
      expect(mobileRows).toHaveLength(2)
      expect(mobileRows[0]!.text()).toContain('#5')
      expect(mobileRows[0]!.text()).toContain('/movies')
      expect(mobileRows[0]!.text()).toContain('总计 2 · 完成 1 · 失败 0 · 跳过 1')
      expect(mobileRows[1]!.text()).toContain('clip.mkv')
      expect(mobileRows[1]!.text()).toContain('跳过原因：视频过小')

      get.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: [], total: 0 } },
      })
      await mobileRows[0]!.get('.strm-results-dialog__mobile-children-btn').trigger('click')
      await flushPromises()
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ parent_task_id: 5 }),
      })

      vi.stubGlobal('innerWidth', 1200)
      window.dispatchEvent(new Event('resize'))
      await flushPromises()
      expect(wrapper.findComponent(ResponsivePagination).props('isMobile')).toBe(false)
    } finally {
      wrapper?.unmount()
      vi.unstubAllGlobals()
    }
  })

  it('桌面端真实 ElTable 不在 .hidden-columns 挂载幽灵按钮与状态标签，可见行正常渲染查看子项与文件占位', async () => {
    let wrapper: VueWrapper | undefined
    try {
      vi.stubGlobal('innerWidth', 1200)
      window.dispatchEvent(new Event('resize'))
      get.mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          data: {
            items: [
              ...rows,
              {
                id: 9,
                task_type: 'file',
                file_name: 'clip.mkv',
                status: 'skipped',
                skip_reason: '视频过小',
              },
            ],
            total: 2,
          },
        },
      })

      wrapper = mount(StrmResultsDialog, {
        props: { modelValue: true, syncPathId: 8 },
        global: {
          plugins: [ElementPlus],
          stubs: {
            ElDrawer: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
            ResponsivePagination: true,
          },
        },
      })
      await flushPromises()

      expect(wrapper.findComponent(ResponsivePagination).props('isMobile')).toBe(false)
      const hidden = wrapper.get('.hidden-columns')
      expect(hidden.find('button, .el-tag').exists()).toBe(false)
      expect(hidden.text()).toBe('')

      const visibleRows = wrapper.findAll('.el-table__body-wrapper .el-table__row')
      expect(visibleRows).toHaveLength(2)
      expect(wrapper.findAll('.el-table__body-wrapper .el-tag')).toHaveLength(2)

      const dirStatsCell = visibleRows[0]!.findAll('td').at(-1)!
      expect(dirStatsCell.find('.strm-results-dialog__children-btn').text().trim()).toBe('查看子项')

      const fileStatsCell = visibleRows[1]!.findAll('td').at(-1)!
      expect(fileStatsCell.find('.strm-results-dialog__children-btn').exists()).toBe(false)
      expect(fileStatsCell.text().trim()).toBe('—')
    } finally {
      wrapper?.unmount()
      vi.unstubAllGlobals()
    }
  })

  it('KeepAlive 停用时自身关闭弹窗、复位 loading 并抑制在途失败提示，重激活后可正常重载', async () => {
    let rejectPending!: (reason?: unknown) => void
    const pending = new Promise<never>((_resolve, reject) => {
      rejectPending = reject
    })
    get.mockReturnValueOnce(pending)

    const active = ref(true)
    const visible = ref(true)
    const onUpdateVisible = vi.fn((value: boolean) => {
      visible.value = value
    })
    const Host = defineComponent({
      setup: () => () =>
        h(KeepAlive, () =>
          active.value
            ? h(StrmResultsDialog, {
                modelValue: visible.value,
                'onUpdate:modelValue': onUpdateVisible,
                uploadTaskId: 12,
              })
            : h('div', 'idle'),
        ),
    })

    const wrapper = mount(Host, {
      global: {
        directives: { loading: () => {} },
        stubs: {
          ElDrawer: {
            props: ['modelValue', 'title'],
            template:
              '<div :data-visible="String(Boolean(modelValue))" :data-title="title"><slot /></div>',
          },
          ElButton: {
            props: ['loading'],
            template: '<button :data-loading="String(Boolean(loading))"><slot /></button>',
          },
          ElTag: true,
          ElTable: { template: '<div class="qms-table" />' },
          ElTableColumn: true,
          ResponsivePagination: true,
        },
      },
    })
    try {
      await flushPromises()

      const findRefreshButton = () =>
        wrapper.findAll('button').find((button) => button.text() === '刷新结果')!

      expect(wrapper.get('[data-title="STRM 后处理结果"]').attributes('data-visible')).toBe('true')
      expect(findRefreshButton().attributes('data-loading')).toBe('true')

      active.value = false
      await flushPromises()
      expect(onUpdateVisible).toHaveBeenCalledExactlyOnceWith(false)

      rejectPending(new Error('late failure'))
      await flushPromises()
      expect(notifyHttpError).not.toHaveBeenCalled()

      active.value = true
      await flushPromises()
      expect(wrapper.get('[data-title="STRM 后处理结果"]').attributes('data-visible')).toBe('false')
      expect(findRefreshButton().attributes('data-loading')).toBe('false')

      get.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 1 } },
      })
      visible.value = true
      await flushPromises()
      expect(wrapper.get('[data-title="STRM 后处理结果"]').attributes('data-visible')).toBe('true')
      expect(findRefreshButton().attributes('data-loading')).toBe('false')
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ upload_task_id: 12 }),
      })
    } finally {
      wrapper.unmount()
    }
  })

  it('展示来源类型、脱敏错误、变更计数、媒体库刷新状态，并支持取消进行中任务', async () => {
    vi.stubGlobal('innerWidth', 1200)
    window.dispatchEvent(new Event('resize'))
    get.mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        data: {
          items: [
            {
              id: 21,
              task_type: 'file',
              source_type: '115',
              file_name: 'movie.mkv',
              status: 'failed',
              error_message: '网盘文件不存在或已移动',
              changed_items: 0,
              new_meta_items: 0,
              refresh_status: 'skipped',
            },
            {
              id: 22,
              task_type: 'batch_files',
              source_type: 'baidupan',
              directory_path: '/movies',
              status: 'running',
              total_items: 5,
              accepted_items: 3,
              failed_items: 0,
              skipped_items: 0,
              changed_items: 2,
              new_meta_items: 1,
              refresh_status: 'pending',
            },
            {
              id: 23,
              task_type: 'file',
              source_type: 'openlist',
              file_name: 'episode.mkv',
              status: 'completed',
              changed_items: 1,
              new_meta_items: 2,
              refresh_status: 'submitted',
            },
          ],
          total: 3,
        },
      },
    })

    const wrapper = mount(StrmResultsDialog, {
      attachTo: document.body,
      props: { modelValue: true, directoryUploadRuleId: 17 },
      global: {
        plugins: [ElementPlus],
        stubs: {
          ElDrawer: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
          ResponsivePagination: true,
        },
      },
    })
    try {
      await flushPromises()
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ directory_upload_rule_id: 17 }),
      })
      expect(wrapper.text()).toContain('115 网盘')
      expect(wrapper.text()).toContain('百度网盘')
      expect(wrapper.text()).toContain('OpenList')
      expect(wrapper.text()).toContain('网盘文件不存在或已移动')
      expect(wrapper.text()).toMatch(/变更 2.*新增元数据 1/)
      expect(wrapper.text()).toMatch(/变更 1.*新增元数据 2/)
      expect(wrapper.text()).toContain('待刷新')
      expect(wrapper.text()).toContain('已提交刷新')
      expect(wrapper.text()).toContain('已跳过')

      // 只有进行中/等待中任务 #22 渲染取消按钮，失败 #21 与已完成 #23 不渲染
      const cancelButtons = wrapper.findAll(
        '.el-table__body-wrapper .strm-results-dialog__cancel-btn',
      )
      expect(cancelButtons).toHaveLength(1)

      post.mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          message: 'STRM 任务已取消',
          data: {
            task: { id: 22, status: 'cancelled' },
            cancelled_task_ids: [22],
            already_cancelled: false,
          },
        },
      })
      get.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: [], total: 0 } },
      })

      await cancelButtons[0]!.trigger('click')
      await flushPromises()
      const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="取消"]')
      expect(popover).toBeTruthy()
      Array.from(popover!.querySelectorAll('button'))
        .find((button) => button.textContent?.trim() === '取消任务')!
        .click()
      await flushPromises()

      expect(post).toHaveBeenCalledExactlyOnceWith('/api/strm/tasks/22/cancel')
      expect(ElMessage.success).toHaveBeenCalledWith('STRM 任务已取消')
      expect(get).toHaveBeenCalledTimes(2)
    } finally {
      wrapper.unmount()
    }
  })

  it('file_delete 按叶子任务渲染且支持 row.path 回退，finalizing 支持取消，并对齐全部刷新状态文案', async () => {
    vi.stubGlobal('innerWidth', 1200)
    window.dispatchEvent(new Event('resize'))
    get.mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        data: {
          items: [
            {
              id: 31,
              task_type: 'file_delete',
              source_type: '115',
              file_name: '',
              directory_path: '',
              path: '/movies/removed.mkv',
              status: 'completed',
              refresh_status: 'not_requested',
            },
            {
              id: 32,
              task_type: 'file_delete',
              source_type: 'openlist',
              file_name: '',
              directory_path: '',
              path: '/shows/ep01.mkv',
              status: 'finalizing',
              refresh_status: 'retrying',
            },
            {
              id: 33,
              task_type: 'file',
              source_type: 'baidupan',
              file_name: 'unchanged.mkv',
              directory_path: '',
              status: 'completed',
              refresh_status: 'no_changes',
            },
          ],
          total: 3,
        },
      },
    })

    const wrapper = mount(StrmResultsDialog, {
      attachTo: document.body,
      props: { modelValue: true, syncPathId: 9 },
      global: {
        plugins: [ElementPlus],
        stubs: {
          ElDrawer: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
          ResponsivePagination: true,
        },
      },
    })
    try {
      await flushPromises()

      const visibleRows = wrapper.findAll('.el-table__body-wrapper .el-table__row')
      expect(visibleRows).toHaveLength(3)

      // file_delete 行按叶子任务展示：不显示批量总计与查看子项按钮，目标回退到 row.path
      expect(visibleRows[0]!.text()).toContain('/movies/removed.mkv')
      expect(visibleRows[0]!.text()).toContain('未启用刷新')
      expect(visibleRows[0]!.text()).not.toContain('总计')
      expect(visibleRows[0]!.find('.strm-results-dialog__children-btn').exists()).toBe(false)
      expect(visibleRows[0]!.findAll('td').at(-1)!.text().trim()).toBe('—')

      // finalizing 状态支持取消任务，并展示刷新重试中与 row.path 回退
      expect(visibleRows[1]!.text()).toContain('/shows/ep01.mkv')
      expect(visibleRows[1]!.text()).toContain('正在完成处理')
      expect(visibleRows[1]!.text()).toContain('刷新重试中')
      expect(visibleRows[1]!.text()).not.toContain('总计')
      expect(visibleRows[1]!.find('.strm-results-dialog__children-btn').exists()).toBe(false)
      const cancelButtons = wrapper.findAll(
        '.el-table__body-wrapper .strm-results-dialog__cancel-btn',
      )
      expect(cancelButtons).toHaveLength(1)

      // no_changes 状态展示“无变更”
      expect(visibleRows[2]!.text()).toContain('无变更')

      post.mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          message: 'STRM 任务已取消',
          data: {
            task: { id: 32, status: 'cancelled' },
            cancelled_task_ids: [32],
            already_cancelled: false,
          },
        },
      })
      get.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: [], total: 0 } },
      })

      await cancelButtons[0]!.trigger('click')
      await flushPromises()
      const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="取消"]')
      expect(popover).toBeTruthy()
      Array.from(popover!.querySelectorAll('button'))
        .find((button) => button.textContent?.trim() === '取消任务')!
        .click()
      await flushPromises()

      expect(post).toHaveBeenCalledExactlyOnceWith('/api/strm/tasks/32/cancel')
      expect(ElMessage.success).toHaveBeenCalledWith('STRM 任务已取消')
    } finally {
      wrapper.unmount()
    }
  })

  it('移动端 file_delete 行同样按叶子任务渲染并回退展示 row.path', async () => {
    vi.stubGlobal('innerWidth', 390)
    window.dispatchEvent(new Event('resize'))
    get.mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        data: {
          items: [
            {
              id: 41,
              task_type: 'file_delete',
              source_type: '115',
              file_name: '',
              directory_path: '',
              path: '/movies/mobile-delete.mkv',
              status: 'finalizing',
              refresh_status: 'retrying',
            },
          ],
          total: 1,
        },
      },
    })

    const wrapper = mount(StrmResultsDialog, {
      props: { modelValue: true, syncPathId: 9 },
      global: {
        plugins: [ElementPlus],
        stubs: {
          ElDrawer: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
          ResponsivePagination: true,
        },
      },
    })
    try {
      await flushPromises()
      const mobileRow = wrapper.get('.strm-results-dialog__mobile-row')
      expect(mobileRow.text()).toContain('/movies/mobile-delete.mkv')
      expect(mobileRow.text()).toContain('刷新重试中')
      expect(mobileRow.text()).not.toContain('总计')
      expect(mobileRow.find('.strm-results-dialog__mobile-children-btn').exists()).toBe(false)
      expect(mobileRow.find('.strm-results-dialog__cancel-btn').exists()).toBe(true)
    } finally {
      wrapper.unmount()
    }
  })

  it('为表格绑定 row-key="id" 并在取消在途期间阻止关闭', async () => {
    let resolveCancel!: (value: unknown) => void
    const cancelPending = new Promise((resolve) => {
      resolveCancel = resolve
    })
    get.mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        data: {
          items: [
            {
              id: 51,
              task_type: 'file',
              file_name: 'pending.mkv',
              status: 'running',
            },
          ],
          total: 1,
        },
      },
    })
    post.mockReturnValueOnce(cancelPending)

    const wrapper = mount(StrmResultsDialog, {
      attachTo: document.body,
      props: { modelValue: true, syncPathId: 9 },
      global: {
        plugins: [ElementPlus],
        stubs: {
          ElDrawer: {
            name: 'ElDrawer',
            props: ['title', 'closeOnClickModal', 'closeOnPressEscape', 'showClose', 'beforeClose'],
            template:
              '<div data-testid="strm-dialog" :data-show-close="String(showClose)"><slot /></div>',
          },
          ResponsivePagination: true,
        },
      },
    })
    try {
      await flushPromises()
      const dialog = wrapper.getComponent({ name: 'ElDrawer' })
      expect(wrapper.getComponent({ name: 'ElTable' }).props('rowKey')).toBe('id')

      await wrapper.get('.el-table__body-wrapper .strm-results-dialog__cancel-btn').trigger('click')
      await flushPromises()
      const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="取消"]')!
      Array.from(popover.querySelectorAll('button'))
        .find((button) => button.textContent?.trim() === '取消任务')!
        .click()
      await flushPromises()

      expect(dialog.props('showClose')).toBe(false)
      expect(dialog.props('closeOnPressEscape')).toBe(false)
      const doneSpy = vi.fn()
      ;(dialog.props('beforeClose') as (done: () => void) => void)(doneSpy)
      expect(doneSpy).not.toHaveBeenCalled()

      get.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: [], total: 0 } },
      })
      resolveCancel({
        status: 200,
        data: {
          status: 200,
          message: 'STRM 任务已取消',
          data: {
            task: { id: 51, status: 'cancelled' },
            cancelled_task_ids: [51],
            already_cancelled: false,
          },
        },
      })
      await flushPromises()

      expect(dialog.props('showClose')).toBe(true)
      ;(dialog.props('beforeClose') as (done: () => void) => void)(doneSpy)
      expect(doneSpy).toHaveBeenCalledOnce()
    } finally {
      wrapper.unmount()
    }
  })

  it('查看子项与翻页失败时保持原范围和页码一致，重开抽屉时先清空旧总数', async () => {
    let resolveReopen!: (value: unknown) => void
    const reopenPending = new Promise((resolve) => {
      resolveReopen = resolve
    })
    get
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })
      .mockRejectedValueOnce(new Error('children failed'))
      .mockRejectedValueOnce(new Error('page 2 failed'))
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })
      .mockReturnValueOnce(reopenPending)

    const wrapper = mount(StrmResultsDialog, {
      props: { modelValue: true, syncPathId: 8 },
      global: {
        plugins: [ElementPlus],
        stubs: { ElDrawer: { name: 'ElDrawer', template: '<div><slot /></div>' } },
      },
    })
    try {
      await flushPromises()
      expect(wrapper.get('.el-pager li.is-active').text()).toBe('1')

      // 查看子项失败不提前切换标题与范围
      await wrapper
        .get('.el-table__body-wrapper .strm-results-dialog__children-btn')
        .trigger('click')
      await flushPromises()
      expect(wrapper.find('.strm-results-dialog__scope').exists()).toBe(false)
      expect(wrapper.get('.el-table__body-wrapper .strm-results-dialog__id').text()).toBe('#5')

      // 翻页失败保持第 1 页高亮，刷新仍请求第 1 页
      await wrapper
        .findAll('.el-pager li')
        .find((item) => item.text() === '2')!
        .trigger('click')
      await flushPromises()
      expect(wrapper.get('.el-pager li.is-active').text()).toBe('1')

      await wrapper
        .findAll('button')
        .find((button) => button.text() === '刷新结果')!
        .trigger('click')
      await flushPromises()
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ page: 1, page_size: 20 }),
      })

      // 关闭并重开抽屉时，在首屏响应返回前清空旧总数，不保留旧的 80 条分页状态
      await wrapper.setProps({ modelValue: false })
      await wrapper.setProps({ modelValue: true })
      await flushPromises()
      expect(wrapper.getComponent(ResponsivePagination).props('total')).toBe(0)
      expect(wrapper.get('.btn-next').attributes('disabled')).toBeDefined()

      resolveReopen({
        status: 200,
        data: { status: 200, data: { items: rows, total: 5 } },
      })
      await flushPromises()
      expect(wrapper.getComponent(ResponsivePagination).props('total')).toBe(5)
    } finally {
      wrapper.unmount()
    }
  })

  it('切换每页条数失败或被翻页打断时回退下拉框，末页改条数仅发一次第 1 页请求', async () => {
    let resolveStaleResize!: (value: unknown) => void
    const staleResizePending = new Promise((resolve) => {
      resolveStaleResize = resolve
    })
    get
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })
      .mockRejectedValueOnce(new Error('resize failed'))
      .mockReturnValueOnce(staleResizePending)
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })

    const wrapper = mount(StrmResultsDialog, {
      props: { modelValue: true, syncPathId: 8 },
      global: {
        plugins: [ElementPlus],
        stubs: { ElDrawer: { name: 'ElDrawer', template: '<div><slot /></div>' } },
      },
    })
    try {
      await flushPromises()

      // 1) 改条数失败后下拉框回退为 20
      wrapper.getComponent({ name: 'ElSelect' }).vm.$emit('change', 50)
      await flushPromises()
      expect(wrapper.getComponent({ name: 'ElSelect' }).props('modelValue')).toBe(20)

      // 2) 再次选 50 在途期间直接点第 2 页：按 20 条请求第 2 页且下拉框回退为 20
      wrapper.getComponent({ name: 'ElSelect' }).vm.$emit('change', 50)
      await wrapper
        .findAll('.el-pager li')
        .find((item) => item.text() === '2')!
        .trigger('click')
      await flushPromises()
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ page: 2, page_size: 20 }),
      })
      expect(wrapper.get('.el-pager li.is-active').text()).toBe('2')
      expect(wrapper.getComponent({ name: 'ElSelect' }).props('modelValue')).toBe(20)
      resolveStaleResize({ status: 200, data: { status: 200, data: { items: rows, total: 80 } } })
      await flushPromises()

      // 3) 切到第 4 页后改每页 50 条：仅发 1 次第 1 页请求并同步新条数
      await wrapper
        .findAll('.el-pager li')
        .find((item) => item.text() === '4')!
        .trigger('click')
      await flushPromises()
      expect(wrapper.get('.el-pager li.is-active').text()).toBe('4')

      get.mockClear()
      wrapper.getComponent({ name: 'ElSelect' }).vm.$emit('change', 50)
      await flushPromises()
      expect(get).toHaveBeenCalledTimes(1)
      expect(get).toHaveBeenCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ page: 1, page_size: 50 }),
      })
      expect(wrapper.get('.el-pager li.is-active').text()).toBe('1')
      expect(wrapper.getComponent({ name: 'ElSelect' }).props('modelValue')).toBe(50)
    } finally {
      wrapper.unmount()
    }
  })

  it('KeepAlive 停用打断在途改条数后，重激活重开抽屉时下拉框回退到实际条数', async () => {
    const active = ref(true)
    const visible = ref(true)
    get
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })
      .mockReturnValueOnce(new Promise(() => {}))
      .mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 80 } },
      })

    const Host = defineComponent({
      setup: () => () =>
        h(KeepAlive, () =>
          active.value
            ? h(StrmResultsDialog, {
                modelValue: visible.value,
                'onUpdate:modelValue': (value: boolean) => {
                  visible.value = value
                },
                syncPathId: 8,
              })
            : h('div', 'idle'),
        ),
    })

    const wrapper = mount(Host, {
      global: {
        plugins: [ElementPlus],
        stubs: { ElDrawer: { name: 'ElDrawer', template: '<div><slot /></div>' } },
      },
    })
    try {
      await flushPromises()
      wrapper.getComponent({ name: 'ElSelect' }).vm.$emit('change', 50)
      active.value = false
      await flushPromises()

      active.value = true
      await flushPromises()
      visible.value = true
      await flushPromises()

      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ page: 1, page_size: 20 }),
      })
      expect(wrapper.getComponent({ name: 'ElSelect' }).props('modelValue')).toBe(20)
    } finally {
      wrapper.unmount()
    }
  })

  it('取消任务完成时若已有在途翻页，自动刷新沿用目标页码而不回退到第 1 页', async () => {
    let resolveCancel!: (value: unknown) => void
    const cancelPending = new Promise((resolve) => {
      resolveCancel = resolve
    })
    let resolvePage2!: (value: unknown) => void
    const page2Pending = new Promise((resolve) => {
      resolvePage2 = resolve
    })
    get
      .mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          data: {
            items: [
              {
                id: 51,
                task_type: 'file',
                file_name: 'pending.mkv',
                status: 'running',
              },
            ],
            total: 40,
          },
        },
      })
      .mockReturnValueOnce(page2Pending)
      .mockResolvedValueOnce({
        status: 200,
        data: {
          status: 200,
          data: {
            items: [
              {
                id: 72,
                task_type: 'file',
                file_name: 'page2.mkv',
                status: 'completed',
              },
            ],
            total: 40,
          },
        },
      })
    post.mockReturnValueOnce(cancelPending)

    const wrapper = mount(StrmResultsDialog, {
      attachTo: document.body,
      props: { modelValue: true, syncPathId: 9 },
      global: {
        plugins: [ElementPlus],
        stubs: {
          ElDrawer: {
            name: 'ElDrawer',
            template: '<div><slot /></div>',
          },
        },
      },
    })
    try {
      await flushPromises()
      await wrapper.get('.el-table__body-wrapper .strm-results-dialog__cancel-btn').trigger('click')
      await flushPromises()
      const popover = document.body.querySelector('.qms-inline-confirm[aria-label*="取消"]')!
      Array.from(popover.querySelectorAll('button'))
        .find((button) => button.textContent?.trim() === '取消任务')!
        .click()
      await flushPromises()

      const page2 = wrapper.findAll('.el-pager li').find((item) => item.text() === '2')!
      await page2.trigger('click')
      await flushPromises()

      resolveCancel({
        status: 200,
        data: {
          status: 200,
          message: 'STRM 任务已取消',
          data: {
            task: { id: 51, status: 'cancelled' },
            cancelled_task_ids: [51],
            already_cancelled: false,
          },
        },
      })
      await flushPromises()

      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ page: 2, page_size: 20 }),
      })
      expect(wrapper.get('.el-pager li.is-active').text()).toBe('2')
      expect(wrapper.get('.el-table__body-wrapper .strm-results-dialog__id').text()).toBe('#72')

      resolvePage2({
        status: 200,
        data: { status: 200, data: { items: rows, total: 40 } },
      })
      await flushPromises()
      expect(wrapper.get('.el-table__body-wrapper .strm-results-dialog__id').text()).toBe('#72')
    } finally {
      wrapper.unmount()
    }
  })
})
