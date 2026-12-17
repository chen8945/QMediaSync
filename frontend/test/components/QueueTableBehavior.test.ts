// @vitest-environment happy-dom
import axios, { type InternalAxiosRequestConfig } from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElTooltip } from 'element-plus'
import { createPinia } from 'pinia'
import { nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AppDownloadQueue from '@/views/queues/AppDownloadQueue.vue'
import AppUploadQueue from '@/views/queues/AppUploadQueue.vue'
import { httpKey } from '@/http/client'
import { usePageStateStore } from '@/stores/pageState'

vi.mock('@/composables/useRealtimeEvents', () => ({ useRealtimeEvent: vi.fn() }))

const setViewportWidth = (width: number) => {
  vi.stubGlobal('innerWidth', width)
  window.dispatchEvent(new Event('resize'))
}

const makeRows = (queue: 'upload' | 'download') =>
  queue === 'upload'
    ? [
        {
          id: 1,
          file_name: 'alpha.mkv',
          local_full_path: '/local/alpha.mkv',
          remote_full_path: '/remote/alpha.mkv',
          status: 1,
          source: 'strm_sync',
          source_type: '115',
          file_size: 1024,
          uploaded_bytes: 512,
          progress_percent: 50,
          upload_speed_bytes: 256,
          start_time: 1710000000000,
          end_time: 0,
          retry_count: 0,
        },
        {
          id: 2,
          file_name: 'beta.mkv',
          local_full_path: '/local/beta.mkv',
          remote_full_path: '/remote/beta.mkv',
          status: 2,
          source: 'strm_sync',
          source_type: '115',
          file_size: 2048,
          uploaded_bytes: 2048,
          progress_percent: 100,
          upload_speed_bytes: 0,
          start_time: 1710000000000,
          end_time: 1710000100000,
          retry_count: 0,
        },
      ]
    : [
        {
          id: 1,
          file_name: 'alpha.mkv',
          remote_file_id: 'rf-1',
          remote_full_path: '/remote/alpha.mkv',
          local_full_path: '/local/alpha.mkv',
          status: 1,
          source: 'strm_sync',
          source_type: '115',
          file_size: 1024,
          start_time: 1710000000000,
          end_time: 0,
          retry_count: 0,
        },
        {
          id: 2,
          file_name: 'beta.mkv',
          remote_file_id: 'rf-2',
          remote_full_path: '/remote/beta.mkv',
          local_full_path: '/local/beta.mkv',
          status: 2,
          source: 'strm_sync',
          source_type: '115',
          file_size: 2048,
          start_time: 1710000000000,
          end_time: 1710000100000,
          retry_count: 0,
        },
      ]

const queueStatus = {
  running: true,
  pending: 0,
  processing: 1,
  completed: 1,
  failed: 0,
  cancelled: 0,
  total: 2,
}

enableAutoUnmount(afterEach)

describe.each([
  { component: AppUploadQueue, queue: 'upload' as const, pageKey: 'upload-queue', label: '上传' },
  {
    component: AppDownloadQueue,
    queue: 'download' as const,
    pageKey: 'download-queue',
    label: '下载',
  },
])('$label 队列受控展开与视口行为', ({ component, queue, pageKey, label }) => {
  beforeEach(() => {
    sessionStorage.clear()
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    setViewportWidth(1280)
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  const mountQueue = async () => {
    let currentRows = makeRows(queue)
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        data: config.url?.endsWith('/status')
          ? queueStatus
          : {
              list: currentRows,
              total: currentRows.length,
              uploading: 1,
              downloading: 1,
              queue_status: queueStatus,
            },
      },
    }))
    const pinia = createPinia()
    const wrapper = mount(component, {
      global: {
        plugins: [pinia, ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          QueueTaskDetails: {
            props: ['groups', 'maxColumns'],
            template: '<div class="queue-details-stub" :data-max-columns="maxColumns" />',
          },
        },
      },
    })
    await flushPromises()
    await nextTick()
    return {
      wrapper,
      adapter,
      pinia,
      pageStateStore: usePageStateStore(pinia),
      setRows: (rows: ReturnType<typeof makeRows>) => {
        currentRows = rows
      },
    }
  }

  it('受控读写 expandedRowKeys 并同步展开按钮的 aria-expanded 与 aria-controls', async () => {
    const { wrapper, pageStateStore } = await mountQueue()
    const pageState = pageStateStore.getPageState(pageKey)
    const expectedRegionId = `queue-${queue}-task-1-details`

    expect(pageState.expandedRowKeys).toEqual([])
    const firstExpandButton = () => wrapper.get(`button[aria-label$="${label}任务 1 详情"]`)

    expect(firstExpandButton().attributes('aria-expanded')).toBe('false')
    expect(firstExpandButton().attributes('aria-controls')).toBeUndefined()

    await firstExpandButton().trigger('click')
    await nextTick()

    expect(pageState.expandedRowKeys).toEqual(['1'])
    expect(firstExpandButton().attributes('aria-expanded')).toBe('true')
    expect(firstExpandButton().attributes('aria-controls')).toBe(expectedRegionId)
    expect(wrapper.find(`#${expectedRegionId}`).exists()).toBe(true)

    await firstExpandButton().trigger('click')
    await nextTick()

    expect(pageState.expandedRowKeys).toEqual([])
    expect(firstExpandButton().attributes('aria-expanded')).toBe('false')
    expect(firstExpandButton().attributes('aria-controls')).toBeUndefined()
  })

  it('刷新后自动修剪已从列表中消失的展开行键，保留仍存在的展开行', async () => {
    const { wrapper, pageStateStore, setRows } = await mountQueue()
    const pageState = pageStateStore.getPageState(pageKey)

    await wrapper.get(`button[aria-label$="${label}任务 1 详情"]`).trigger('click')
    await wrapper.get(`button[aria-label$="${label}任务 2 详情"]`).trigger('click')
    await nextTick()
    expect(pageState.expandedRowKeys).toEqual(['1', '2'])

    // 刷新后仅保留任务 2，任务 1 从列表消失
    setRows(makeRows(queue).slice(1))
    const refreshBtn = wrapper.findAll('button').find((button) => button.text() === '刷新')!
    await refreshBtn.trigger('click')
    await flushPromises()
    await nextTick()

    expect(pageState.expandedRowKeys).toEqual(['2'])
    expect(
      wrapper.get(`button[aria-label$="${label}任务 2 详情"]`).attributes('aria-expanded'),
    ).toBe('true')
  })

  it('在桌面与移动视口间切换时不自动展开行，并保留用户受控展开状态', async () => {
    const { wrapper, pageStateStore } = await mountQueue()
    const pageState = pageStateStore.getPageState(pageKey)

    expect(wrapper.find('.queue-table-desktop').exists()).toBe(true)
    expect(pageState.expandedRowKeys).toEqual([])

    // 切到移动端：不自动展开任何行
    setViewportWidth(375)
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()
    expect(wrapper.find('.queue-table-mobile').exists()).toBe(true)
    expect(pageState.expandedRowKeys).toEqual([])

    // 在移动端手动展开第 1 行，再切回桌面端：只保留第 1 行展开，不误展其他行
    await wrapper.get(`button[aria-label$="${label}任务 1 详情"]`).trigger('click')
    await nextTick()
    expect(pageState.expandedRowKeys).toEqual(['1'])

    setViewportWidth(1280)
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()
    expect(wrapper.find('.queue-table-desktop').exists()).toBe(true)
    expect(pageState.expandedRowKeys).toEqual(['1'])
    expect(
      wrapper.get(`button[aria-label$="${label}任务 1 详情"]`).attributes('aria-expanded'),
    ).toBe('true')
    expect(
      wrapper.get(`button[aria-label$="${label}任务 2 详情"]`).attributes('aria-expanded'),
    ).toBe('false')
  })

  it('挂载 .qms-table、即时分段筛选与页面级单例 fixed Tooltip（不在每行挂 el-tooltip）', async () => {
    const { wrapper, adapter } = await mountQueue()

    expect(wrapper.find('.qms-table.queue-table-desktop').exists()).toBe(true)

    // 表格壳体内不挂载任何行级 el-tooltip，全页仅 1 个单例虚拟触发 fixed Tooltip
    expect(wrapper.get('.queue-table-shell').findAllComponents(ElTooltip)).toHaveLength(0)
    const tooltips = wrapper
      .findAllComponents(ElTooltip)
      .filter(
        (tooltip) =>
          tooltip.props('virtualTriggering') === true &&
          tooltip.props('popperClass') === 'qms-contained-tooltip',
      )
    expect(tooltips).toHaveLength(1)
    expect(tooltips[0]!.props('virtualTriggering')).toBe(true)
    expect(tooltips[0]!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(tooltips[0]!.props('popperOptions')).toEqual({
      strategy: 'fixed',
      modifiers: [
        { name: 'preventOverflow', options: { padding: 12 } },
        { name: 'flip', options: { padding: 12 } },
      ],
    })
    expect(tooltips[0]!.props('visible')).toBe(false)

    if (queue === 'upload') {
      const strmResultsTooltip = wrapper
        .findAllComponents(ElTooltip)
        .find(
          (tooltip) => tooltip.props('content') === '查看 STRM 后处理结果（Webhook / 上传触发）',
        )
      expect(strmResultsTooltip).toBeDefined()
      expect(strmResultsTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
      expect(strmResultsTooltip!.props('popperOptions')).toEqual({ strategy: 'fixed' })
    }

    // 悬停任务摘要经意图延时触发单例 Tooltip，移出后关闭
    const summaryTrigger = wrapper.find('.desktop-task-summary-text')
    await summaryTrigger.trigger('mouseenter')
    vi.advanceTimersByTime(260)
    await nextTick()
    expect(tooltips[0]!.props('visible')).toBe(true)
    expect(tooltips[0]!.props('content')).toContain('alpha.mkv')

    await summaryTrigger.trigger('mouseleave')
    await nextTick()
    expect(tooltips[0]!.props('visible')).toBe(false)

    // 宽限期内悬停位置摘要以 0ms 热切换复用同一个单例 Tooltip
    const locationTrigger = wrapper.find('.desktop-location-summary')
    await locationTrigger.trigger('mouseenter')
    await nextTick()
    expect(tooltips[0]!.props('visible')).toBe(true)
    expect(tooltips[0]!.props('content')).toContain('/remote/alpha.mkv')
    await locationTrigger.trigger('mouseleave')
    await nextTick()
    expect(tooltips[0]!.props('visible')).toBe(false)

    // 分段筛选点选后立即带 status 参数请求后端
    const segmented = wrapper.getComponent({ name: 'ElSegmented' })
    const failedOption = wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().includes('失败'))!
    expect(failedOption).toBeDefined()
    await failedOption.get('input').setValue(true)
    await flushPromises()
    expect(segmented.props('modelValue')).toBe(3)
    const lastListCall = adapter.mock.calls
      .filter(([config]) => !config.url?.endsWith('/status'))
      .at(-1)
    expect(lastListCall?.[0].params).toEqual({ page: 1, page_size: 20, status: 3 })

    // 切换到移动端时同样挂载 .qms-table
    setViewportWidth(375)
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()
    expect(wrapper.find('.qms-table.queue-table-mobile').exists()).toBe(true)
  })

  it('桌面端与移动端 .hidden-columns 探测渲染均不挂载幽灵按钮或状态标签', async () => {
    const { wrapper } = await mountQueue()

    expect(wrapper.find('.queue-table-desktop .hidden-columns').exists()).toBe(true)
    expect(wrapper.find('.queue-table-desktop .hidden-columns button').exists()).toBe(false)
    expect(wrapper.find('.queue-table-desktop .hidden-columns .el-tag').exists()).toBe(false)
    expect(wrapper.find('.queue-table-desktop .el-table__body-wrapper button').exists()).toBe(true)
    expect(wrapper.find('.queue-table-desktop .el-table__body-wrapper .el-tag').exists()).toBe(true)

    setViewportWidth(375)
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()

    expect(wrapper.find('.queue-table-mobile .hidden-columns').exists()).toBe(true)
    expect(wrapper.find('.queue-table-mobile .hidden-columns button').exists()).toBe(false)
    expect(wrapper.find('.queue-table-mobile .hidden-columns .el-tag').exists()).toBe(false)
    expect(wrapper.find('.queue-table-mobile .el-table__body-wrapper button').exists()).toBe(true)
    expect(wrapper.find('.queue-table-mobile .el-table__body-wrapper .el-tag').exists()).toBe(true)
  })

  it('悬停行在刷新中被移除时自动清理脱离 DOM 的单例 Tooltip', async () => {
    const { wrapper, setRows } = await mountQueue()
    const singletonTooltip = wrapper
      .findAllComponents(ElTooltip)
      .find(
        (tooltip) =>
          tooltip.props('virtualTriggering') === true &&
          tooltip.props('popperClass') === 'qms-contained-tooltip',
      )!

    const summaryTrigger = wrapper.find('.desktop-task-summary-text')
    await summaryTrigger.trigger('focusin')
    await nextTick()
    expect(singletonTooltip.props('visible')).toBe(true)
    expect(singletonTooltip.props('content')).toContain('alpha.mkv')

    // 刷新后移除第 1 行，且不触发 mouseleave
    setRows(makeRows(queue).slice(1))
    const refreshBtn = wrapper.findAll('button').find((button) => button.text() === '刷新')!
    await refreshBtn.trigger('click')
    await flushPromises()
    await nextTick()

    expect(singletonTooltip.props('visible')).toBe(false)
  })

  it('活跃处理中任务展示 .qms-live-dot，移动端卡片直接展示任务失败原因', async () => {
    const { wrapper, setRows } = await mountQueue()

    expect(wrapper.find('.queue-processing-dot.qms-live-dot').exists()).toBe(true)

    const failedRows = makeRows(queue).map((item, idx) =>
      idx === 0 ? { ...item, status: 3, error: '远端存储空间不足' } : item,
    )
    setRows(failedRows as ReturnType<typeof makeRows>)
    const refreshBtn = wrapper.findAll('button').find((button) => button.text() === '刷新')!
    await refreshBtn.trigger('click')
    await flushPromises()

    setViewportWidth(375)
    await vi.advanceTimersByTimeAsync(200)
    await nextTick()

    expect(wrapper.find('.mobile-task-error').exists()).toBe(true)
    expect(wrapper.get('.mobile-task-error').text()).toContain('远端存储空间不足')
  })

  it('工具栏中性按钮不挂载冲突语义 type 类，桌面表不套旧版整行彩底类', async () => {
    const { wrapper } = await mountQueue()

    const neutralLabels = ['刷新', '全部暂停', '全部恢复', '重试失败', '清空等待']
    for (const btnLabel of neutralLabels) {
      const btn = wrapper.findAll('button').find((item) => item.text().trim() === btnLabel)
      expect(btn, `中性按钮 ${btnLabel}`).toBeDefined()
      expect(btn!.classes()).toContain('queue-neutral-btn')
      expect(btn!.classes()).not.toContain('el-button--info')
      expect(btn!.classes()).not.toContain('el-button--warning')
      expect(btn!.classes()).not.toContain('el-button--success')
      expect(btn!.classes()).not.toContain('el-button--primary')
      expect(btn!.classes()).not.toContain('el-button--danger')
    }

    if (queue === 'upload') {
      const strmResultsBtn = wrapper.get('button[aria-label="查看 STRM 后处理结果"]')
      expect(strmResultsBtn.classes()).toContain('queue-neutral-btn')
      expect(strmResultsBtn.classes()).toContain('is-circle')
      expect(strmResultsBtn.classes()).not.toContain('el-button--info')
      expect(strmResultsBtn.classes()).not.toContain('el-button--warning')
      expect(strmResultsBtn.classes()).not.toContain('el-button--success')
      expect(strmResultsBtn.classes()).not.toContain('el-button--primary')
      expect(strmResultsBtn.classes()).not.toContain('el-button--danger')
    }

    const clearFinishedBtn = wrapper
      .findAll('button')
      .find((item) => item.text().trim() === '清空完成/失败')
    expect(clearFinishedBtn).toBeDefined()
    expect(clearFinishedBtn!.classes()).toContain('qms-btn-tinted-danger')
    expect(clearFinishedBtn!.classes()).not.toContain('is-plain')

    const rows = wrapper.findAll('.queue-table-desktop .el-table__row')
    expect(rows.length).toBeGreaterThan(0)
    for (const rowEl of rows) {
      expect(rowEl.classes()).not.toContain('success-row')
      expect(rowEl.classes()).not.toContain('error-row')
      expect(rowEl.classes()).not.toContain('cancelled-row')
    }
  })

  if (queue === 'upload') {
    it('低频状态下拉选择后取消主分段高亮并正确请求后端，点击主分段切回对应状态', async () => {
      const { wrapper, adapter } = await mountQueue()
      const dropdown = wrapper.getComponent({ name: 'ElDropdown' })
      const segmented = wrapper.getComponent({ name: 'ElSegmented' })

      dropdown.vm.$emit('command', 5)
      await flushPromises()
      await nextTick()

      expect(segmented.props('modelValue')).toBeUndefined()
      expect(wrapper.get('.more-status-trigger').classes()).toContain('is-active')
      expect(wrapper.get('.more-status-trigger').text()).toContain('待后处理')
      expect(
        adapter.mock.calls.filter(([config]) => !config.url?.endsWith('/status')).at(-1)?.[0]
          .params,
      ).toEqual({ page: 1, page_size: 20, status: 5 })

      const allOption = wrapper
        .findAll('.el-segmented__item')
        .find((item) => item.text().trim() === '全部')!
      await allOption.get('input').setValue(true)
      await flushPromises()
      await nextTick()

      expect(segmented.props('modelValue')).toBe(-1)
      expect(wrapper.get('.more-status-trigger').classes()).not.toContain('is-active')
      expect(wrapper.get('.more-status-trigger').text()).toContain('更多状态')
    })
  }
})
