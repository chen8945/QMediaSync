// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, Fragment, h, KeepAlive, ref, type VNode } from 'vue'
import StrmResultsDialog from '@/components/sync/StrmResultsDialog.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import { notifyHttpError } from '@/utils/httpErrorNotification'

const get = vi.fn()
vi.mock('@/http/client', () => ({ useHttpClient: () => ({ get }) }))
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
    vi.mocked(notifyHttpError).mockReset()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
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
          ElDialog: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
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
      expect(wrapper.find('[data-title="STRM 处理结果"]').exists()).toBe(true)
      expect(wrapper.find('.strm-results-dialog__table-wrap').exists()).toBe(true)
      expect(wrapper.find('.qms-table').exists()).toBe(true)
      expect(wrapper.get('.strm-results-dialog__id').text()).toBe('#5')
      expect(wrapper.get('.strm-results-dialog__id').classes()).toContain('qms-mono')
      expect(wrapper.get('.el-tag').attributes('data-type')).toBe('success')
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ sync_path_id: 8, page_size: 20 }),
      })
      expect(wrapper.text()).toContain('完成 1，失败 0，跳过 1')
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
      expect(wrapper.text()).toContain('总计 未记录，完成 未记录，失败 未记录，跳过 未记录')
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
            ElDialog: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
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
            ElDialog: { props: ['title'], template: '<div :data-title="title"><slot /></div>' },
            ResponsivePagination: true,
          },
        },
      })
      await flushPromises()

      expect(wrapper.findComponent(ResponsivePagination).props('isMobile')).toBe(false)
      expect(wrapper.find('.hidden-columns').exists()).toBe(true)
      expect(wrapper.findAll('.hidden-columns button')).toHaveLength(0)
      expect(wrapper.findAll('.hidden-columns .strm-results-dialog__children-btn')).toHaveLength(0)
      expect(wrapper.findAll('.hidden-columns .el-tag')).toHaveLength(0)
      expect(wrapper.get('.hidden-columns').text().trim()).toBe('')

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
          ElDialog: {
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

      expect(wrapper.get('[data-title="STRM 处理结果"]').attributes('data-visible')).toBe('true')
      expect(findRefreshButton().attributes('data-loading')).toBe('true')

      active.value = false
      await flushPromises()
      expect(onUpdateVisible).toHaveBeenCalledExactlyOnceWith(false)

      rejectPending(new Error('late failure'))
      await flushPromises()
      expect(notifyHttpError).not.toHaveBeenCalled()

      active.value = true
      await flushPromises()
      expect(wrapper.get('[data-title="STRM 处理结果"]').attributes('data-visible')).toBe('false')
      expect(findRefreshButton().attributes('data-loading')).toBe('false')

      get.mockResolvedValueOnce({
        status: 200,
        data: { status: 200, data: { items: rows, total: 1 } },
      })
      visible.value = true
      await flushPromises()
      expect(wrapper.get('[data-title="STRM 处理结果"]').attributes('data-visible')).toBe('true')
      expect(findRefreshButton().attributes('data-loading')).toBe('false')
      expect(get).toHaveBeenLastCalledWith('/api/strm/tasks', {
        params: expect.objectContaining({ upload_task_id: 12 }),
      })
    } finally {
      wrapper.unmount()
    }
  })
})
