// @vitest-environment happy-dom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { defineComponent, h, KeepAlive, nextTick, onMounted, ref, shallowRef } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { DashboardSummary } from '@/api/dashboard'
import AppMobileHeader from '@/components/shell/AppMobileHeader.vue'
import {
  mobileHeaderActionsKey,
  provideMobileHeaderTarget,
} from '@/composables/useMobileHeaderTarget'
import { provideQuickJumpTrigger } from '@/composables/useQuickJumpTrigger'
import { httpKey } from '@/http/client'
import { HOME_LAYOUT_STORAGE_KEY, saveHomeLayoutPrefs } from '@/utils/homeLayoutPrefs'
import AppHome from '@/views/dashboard/AppHome.vue'
import { extractMediaBlock, extractRule } from '../support/css'

const {
  disconnect,
  logViewerMounts,
  queueStatsMounts,
  hourlyStatsMounts,
  announcementMounts,
  versionMounts,
  realtimeHandlers,
} = vi.hoisted(() => ({
  disconnect: vi.fn(),
  logViewerMounts: vi.fn(),
  queueStatsMounts: vi.fn(),
  hourlyStatsMounts: vi.fn(),
  announcementMounts: vi.fn(),
  versionMounts: vi.fn(),
  realtimeHandlers: new Map<string, { cb: () => void; onReconnect?: () => void }>(),
}))

vi.mock('@/composables/useRealtimeEvents', async () => {
  const { shallowRef: vueShallowRef } = await import('vue')
  return {
    realtimeConnectionState: vueShallowRef('connected'),
    useRealtimeEvent: (type: string, cb: () => void, onReconnect?: () => void) => {
      realtimeHandlers.set(type, { cb, onReconnect })
      return { unsubscribe: vi.fn() }
    },
  }
})

// defineAsyncComponent 只会对带 __esModule 标记的模块取 default。
vi.mock('@/components/log/AppLogViewer.vue', () => ({
  __esModule: true,
  default: defineComponent({
    name: 'AppLogViewer',
    props: {
      logPath: { type: String, default: '' },
      isRealTime: { type: Boolean, default: false },
      fullscreen: { type: Boolean, default: false },
      height: { type: String, default: '' },
      mobileHeight: { type: String, default: '' },
    },
    setup(props, { expose }) {
      onMounted(() => {
        logViewerMounts({
          logPath: props.logPath,
          isRealTime: props.isRealTime,
          fullscreen: props.fullscreen,
          height: props.height,
          mobileHeight: props.mobileHeight,
        })
      })
      expose({ disconnect })
      return () => h('div', { class: 'log-viewer-double' })
    },
  }),
}))

vi.mock('@/components/dashboard/HourlyStatsChart.vue', () => ({
  __esModule: true,
  default: defineComponent({
    name: 'HourlyStatsChart',
    setup() {
      onMounted(() => {
        hourlyStatsMounts()
      })
      return () => h('div', { class: 'hourly-stats-double' })
    },
  }),
}))

enableAutoUnmount(afterEach)

const makeSummary = (overrides: Partial<DashboardSummary> = {}): DashboardSummary => ({
  accounts: {
    available: true,
    total: 1,
    unauthorized: 0,
    by_source_type: { '115': 1 },
  },
  sync: {
    available: true,
    total: 2,
    running: 0,
    waiting: 0,
    cron_enabled: 1,
    failed_24h: 0,
  },
  queues: {
    available: true,
    upload_active: 0,
    upload_failed: 0,
    download_active: 0,
    download_failed: 0,
  },
  scrape: {
    available: true,
    total: 1,
    running: 0,
    failed_24h: 0,
    failed_total: 0,
  },
  media_library: {
    available: true,
    emby_configured: true,
    emby_sync_enabled: true,
    emby_last_sync_at: Date.now() - 60_000,
    emby_last_status: 'completed',
    jellyfin_configured: false,
    jellyfin_sync_enabled: false,
    jellyfin_last_sync_at: 0,
    jellyfin_last_status: '',
  },
  backup: {
    available: true,
    cron_enabled: true,
    cron_expression: '0 3 * * *',
    last_success_at: Date.now() - 3_600_000,
    overdue_days_threshold: 7,
    is_overdue: false,
  },
  recent_activities: {
    available: true,
    items: [],
  },
  upcoming_tasks: {
    available: true,
    items: [],
  },
  onboarding: {
    available: true,
    has_account: true,
    has_sync_path: true,
    has_strm_or_media_library: true,
    has_completed_sync: true,
    all_done: true,
  },
  ...overrides,
})

const createMockHttp = (summaryData: DashboardSummary = makeSummary()) => ({
  get: vi.fn().mockResolvedValue({
    status: 200,
    data: { status: 200, data: summaryData },
  }),
})

const mountHome = (http = createMockHttp()) =>
  mount(AppHome, {
    attachTo: document.body,
    global: {
      plugins: [ElementPlus],
      provide: {
        [httpKey]: http,
      },
      stubs: {
        // 保留真实 Transition，让 ElDialog 关闭时正常触发生命周期钩子 beforeLeave/afterLeave。
        transition: false,
        PageHeader: { template: '<header><slot name="actions" /></header>' },
        AnnouncementCard: defineComponent({
          name: 'AnnouncementCard',
          setup() {
            onMounted(() => {
              announcementMounts()
            })
            return () => h('div', { class: 'announcement-double' })
          },
        }),
        QueueStatsCard: defineComponent({
          name: 'QueueStatsCard',
          setup() {
            onMounted(() => {
              queueStatsMounts()
            })
            return () => h('div', { class: 'queue-stats-double' })
          },
        }),
        VersionManager: defineComponent({
          name: 'VersionManager',
          setup() {
            onMounted(() => {
              versionMounts()
            })
            return () => h('div', { class: 'version-double' })
          },
        }),
      },
    },
  })

describe('首页总览、自定义布局与运行日志弹窗', () => {
  beforeEach(() => {
    window.localStorage.clear()
    realtimeHandlers.clear()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
  })

  afterEach(() => {
    disconnect.mockClear()
    logViewerMounts.mockClear()
    queueStatsMounts.mockClear()
    hourlyStatsMounts.mockClear()
    announcementMounts.mockClear()
    versionMounts.mockClear()
    document.body.innerHTML = ''
    vi.useRealTimers()
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('仅在打开弹窗时挂载日志查看器，关闭弹窗时断开实时日志连接并卸载', async () => {
    const warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      const wrapper = mountHome()
      await flushPromises()

      expect(logViewerMounts).not.toHaveBeenCalled()
      expect(document.body.querySelector('.log-viewer-double')).toBeNull()

      const openButton = wrapper.findAll('button').find((button) => button.text() === '运行日志')
      expect(openButton).toBeTruthy()
      await openButton?.trigger('click')
      await flushPromises()

      expect(logViewerMounts).toHaveBeenCalledExactlyOnceWith({
        logPath: 'app.log',
        isRealTime: true,
        fullscreen: true,
        height: '',
        mobileHeight: '',
      })
      expect(document.body.querySelector('.log-viewer-double')).not.toBeNull()
      expect(disconnect).not.toHaveBeenCalled()

      const closeButton = document.body.querySelector<HTMLButtonElement>('.el-dialog__headerbtn')
      expect(closeButton).not.toBeNull()
      closeButton?.click()
      await flushPromises()

      expect(disconnect).toHaveBeenCalledTimes(1)

      // 等待 ElDialog 退出过渡完成（afterLeave 同步 v-model=false），确认仅弹窗开启时挂载日志组件。
      await new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      )
      await flushPromises()
      expect(document.body.querySelector('.log-viewer-double')).toBeNull()
      expect(warnSpy).not.toHaveBeenCalled()
    } finally {
      warnSpy.mockRestore()
    }
  })

  it('使用提示卡片保留稳定 .qms-usage-tips 地标、默认展开且不再渲染收起或关闭按钮', async () => {
    const wrapper = mountHome()
    await flushPromises()

    const tipsCard = wrapper.get('section.qms-usage-tips[aria-label="使用提示"]')
    const badges = tipsCard.findAll('.notice-number')
    expect(badges.map((badge) => badge.text())).toEqual(['1', '2', '3', '4', '5'])
    badges.forEach((badge) => {
      expect(badge.classes()).not.toContain('qms-tabular')
    })

    expect(tipsCard.find('.notice-list').exists()).toBe(true)
    expect(tipsCard.findAll('button')).toHaveLength(0)
    expect(wrapper.text()).not.toContain('不再显示')
    expect(wrapper.text()).not.toContain('重新显示使用提示')
  })

  it('首屏按可见卡片携带 sections 参数仅发一次 /dashboard/summary，无 115 账号时折叠 115 监控且支持手动展开与收起', async () => {
    const http = createMockHttp(
      makeSummary({
        accounts: {
          available: true,
          total: 1,
          unauthorized: 0,
          by_source_type: { openlist: 1 },
        },
        onboarding: {
          available: true,
          has_account: true,
          has_sync_path: false,
          has_strm_or_media_library: false,
          has_completed_sync: false,
          all_done: false,
        },
      }),
    )

    const wrapper = mountHome(http)
    await flushPromises()

    expect(http.get).toHaveBeenCalledTimes(1)
    expect(http.get.mock.calls[0]?.[0]).toBe('/api/dashboard/summary')
    expect(http.get.mock.calls[0]?.[1]).toMatchObject({
      params: {
        sections:
          'accounts,backup,media_library,onboarding,queues,recent_activities,scrape,sync,upcoming_tasks',
      },
    })
    expect(wrapper.find('[aria-label="快速上手清单"]').exists()).toBe(true)
    expect(wrapper.find('.v115-collapsed-notice').exists()).toBe(true)
    expect(queueStatsMounts).not.toHaveBeenCalled()
    expect(hourlyStatsMounts).not.toHaveBeenCalled()

    const expandBtn = wrapper
      .get('.v115-collapsed-notice')
      .findAll('button')
      .find((btn) => btn.text().trim() === '展开查看')!
    await expandBtn.trigger('click')
    await flushPromises()

    expect(wrapper.find('.v115-collapsed-notice').exists()).toBe(false)
    expect(queueStatsMounts).toHaveBeenCalledTimes(1)
    expect(hourlyStatsMounts).toHaveBeenCalledTimes(1)

    const collapseBtn = wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '收起 115 监控')!
    await collapseBtn.trigger('click')
    await flushPromises()
    expect(wrapper.find('.v115-collapsed-notice').exists()).toBe(true)
  })

  it('隐藏全部依赖接口的卡片时发 0 次请求且暂停 SSE 补读，隐藏单张卡片时精准裁剪 sections 并在重新显示时补读', async () => {
    vi.useFakeTimers()
    saveHomeLayoutPrefs({
      order: [
        'announcement',
        'action-required',
        'business-overview',
        'v115-monitor',
        'v115-chart',
        'upcoming-schedules',
        'recent-activities',
        'version',
        'usage-tips',
      ],
      hidden: [
        'announcement',
        'action-required',
        'business-overview',
        'v115-monitor',
        'v115-chart',
        'upcoming-schedules',
        'recent-activities',
        'version',
      ],
      spans: {},
      onboardingMode: 'auto',
    })

    const zeroHttp = createMockHttp()
    const zeroWrapper = mountHome(zeroHttp)
    await flushPromises()

    expect(zeroHttp.get).not.toHaveBeenCalled()
    expect(announcementMounts).not.toHaveBeenCalled()
    expect(versionMounts).not.toHaveBeenCalled()
    expect(queueStatsMounts).not.toHaveBeenCalled()
    expect(hourlyStatsMounts).not.toHaveBeenCalled()

    realtimeHandlers.get('strm_sync_task_complete')?.cb()
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(zeroHttp.get).not.toHaveBeenCalled()
    zeroWrapper.unmount()
    vi.useRealTimers()

    // 仅隐藏「最近活动」时，初始请求不带 recent_activities；编辑态重新显示后自动补读一次
    saveHomeLayoutPrefs({
      order: [
        'announcement',
        'action-required',
        'business-overview',
        'v115-monitor',
        'v115-chart',
        'upcoming-schedules',
        'recent-activities',
        'version',
        'usage-tips',
      ],
      hidden: ['recent-activities'],
      spans: {},
      onboardingMode: 'auto',
    })

    const partialHttp = createMockHttp()
    const partialWrapper = mountHome(partialHttp)
    await flushPromises()

    expect(partialHttp.get).toHaveBeenCalledTimes(1)
    expect(partialHttp.get.mock.calls[0]?.[1]).toMatchObject({
      params: {
        sections: 'accounts,backup,media_library,onboarding,queues,scrape,sync,upcoming_tasks',
      },
    })

    const editBtn = partialWrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '自定义布局')!
    await editBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()

    const recentChip = partialWrapper
      .findAll('.editor-card-chip')
      .find((btn) => btn.text().includes('最近活动'))!
    await recentChip.trigger('click')
    await flushPromises()

    expect(partialHttp.get).toHaveBeenCalledTimes(2)
    expect(partialHttp.get.mock.calls[1]?.[1]).toMatchObject({
      params: {
        sections:
          'accounts,backup,media_library,onboarding,queues,recent_activities,scrape,sync,upcoming_tasks',
      },
    })
  })

  it('非编辑态零编辑 DOM 与零指针监听，编辑态支持上下排序、显隐切换、持久化、恢复默认并清理指针监听', async () => {
    const addListenerSpy = vi.spyOn(window, 'addEventListener')
    const removeListenerSpy = vi.spyOn(window, 'removeEventListener')
    const wrapper = mountHome()
    await flushPromises()

    // 正常浏览态零编辑外壳、零拖拽手柄、零编辑条、零 pointermove 监听
    expect(wrapper.find('.home-layout-editor-bar').exists()).toBe(false)
    expect(wrapper.find('.home-card-chrome').exists()).toBe(false)
    expect(wrapper.find('.home-drag-handle').exists()).toBe(false)
    expect(addListenerSpy.mock.calls.some(([type]) => type === 'pointermove')).toBe(false)

    const editBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '自定义布局')!
    await editBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()

    expect(wrapper.find('.home-layout-editor-bar').exists()).toBe(true)
    expect(wrapper.findAll('.home-card-chrome')).toHaveLength(9)
    // 仅进入编辑态但未按下拖拽手柄时，仍不绑定 window pointermove 监听
    expect(addListenerSpy.mock.calls.some(([type]) => type === 'pointermove')).toBe(false)

    // 按下拖拽手柄才绑定 window pointermove/pointerup，松开后立即解绑
    const firstHandle = wrapper.get('.home-drag-handle')
    await firstHandle.trigger('pointerdown', {
      pointerId: 1,
      pointerType: 'mouse',
      button: 0,
      clientY: 100,
    })
    expect(addListenerSpy.mock.calls.some(([type]) => type === 'pointermove')).toBe(true)
    expect(wrapper.find('.home-card-slot.is-dragging').exists()).toBe(true)

    window.dispatchEvent(new PointerEvent('pointerup', { pointerId: 1 }))
    await nextTick()
    expect(removeListenerSpy.mock.calls.some(([type]) => type === 'pointermove')).toBe(true)
    expect(wrapper.find('.home-card-slot.is-dragging').exists()).toBe(false)

    // 点击「下移 系统公告」调整顺序并持久化到 localStorage
    const moveDownAnnouncement = wrapper.get('button[aria-label="下移 系统公告"]')
    await moveDownAnnouncement.trigger('click')
    await nextTick()

    const renderedOrder = wrapper
      .findAll('.home-card-slot')
      .map((slot) => slot.attributes('data-home-card-id'))
    expect(renderedOrder.slice(0, 2)).toEqual(['action-required', 'announcement'])

    const persisted = JSON.parse(window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY) || '{}')
    expect(persisted.order.slice(0, 2)).toEqual(['action-required', 'announcement'])

    // 点击「恢复默认」恢复顺序并清空持久化
    const resetBtn = wrapper
      .get('.home-layout-editor-bar')
      .findAll('button')
      .find((btn) => btn.text().trim() === '恢复默认')!
    await resetBtn.trigger('click')
    await nextTick()
    expect(window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY)).toBeNull()
    expect(
      wrapper.findAll('.home-card-slot').map((slot) => slot.attributes('data-home-card-id'))[0],
    ).toBe('announcement')

    // 点击「完成」退出编辑态，编辑条与手柄全部卸载
    const doneBtn = wrapper
      .get('.home-layout-editor-bar')
      .findAll('button')
      .find((btn) => btn.text().trim() === '完成')!
    await doneBtn.trigger('click')
    await nextTick()
    expect(wrapper.find('.home-layout-editor-bar').exists()).toBe(false)
    expect(wrapper.find('.home-card-chrome').exists()).toBe(false)
  })

  it('SSE 终态事件触发防抖失效补读，页面隐藏时暂停并在恢复可见后补读一次', async () => {
    vi.useFakeTimers()
    const http = createMockHttp()
    mountHome(http)
    await flushPromises()
    expect(http.get).toHaveBeenCalledTimes(1)

    realtimeHandlers.get('strm_sync_task_complete')?.cb()
    realtimeHandlers.get('scraper_task_complete')?.cb()
    realtimeHandlers.get('upload_queue_status_changed')?.cb()
    await vi.advanceTimersByTimeAsync(1200)
    await flushPromises()
    expect(http.get).toHaveBeenCalledTimes(2)

    // 防抖窗口内切后台，应保留待补读标记并在恢复可见后补读一次
    realtimeHandlers.get('strm_sync_task_complete')?.cb()
    await vi.advanceTimersByTimeAsync(500)
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()
    expect(http.get).toHaveBeenCalledTimes(2)

    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(http.get).toHaveBeenCalledTimes(3)
  })

  it('默认采用 9 卡独立 12 列 Dense Bento 排版，支持编辑态自定义卡片宽度持久化及快速上手跳过/重呼出', async () => {
    const wrapper = mountHome()
    await flushPromises()

    const host = wrapper.get('.home-cards-host')
    const flow = host.get('.home-cards-flow')
    const renderedOrder = flow
      .findAll('.home-card-slot')
      .map((slot) => slot.attributes('data-home-card-id'))
    expect(renderedOrder).toEqual([
      'announcement',
      'action-required',
      'business-overview',
      'v115-monitor',
      'v115-chart',
      'upcoming-schedules',
      'recent-activities',
      'version',
      'usage-tips',
    ])

    // 浏览态默认宽度：115 监控 4 + 趋势 8，即将运行 4 + 最近活动 8，系统信息 4 + 使用提示 8
    expect(flow.get('[data-home-card-id="v115-monitor"]').classes()).toContain('is-span-4')
    expect(flow.get('[data-home-card-id="v115-chart"]').classes()).toContain('is-span-8')
    expect(flow.get('[data-home-card-id="upcoming-schedules"]').classes()).toContain('is-span-4')
    expect(flow.get('[data-home-card-id="recent-activities"]').classes()).toContain('is-span-8')
    expect(flow.get('[data-home-card-id="version"]').classes()).toContain('is-span-4')
    expect(flow.get('[data-home-card-id="usage-tips"]').classes()).toContain('is-span-8')

    // 全部 4/4 完成时默认不显示快速上手；进入编辑态后支持独立切换宽度并实时预览与持久化
    expect(wrapper.find('[aria-label="快速上手清单"]').exists()).toBe(false)
    const editBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '自定义布局')!
    await editBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()

    // 固定全宽的公告与待处理卡片不展示宽度切换器，可调宽卡片展示宽度胶囊
    expect(
      flow.get('[data-home-card-id="announcement"]').find('.home-span-switcher').exists(),
    ).toBe(false)
    const versionSlot = flow.get('[data-home-card-id="version"]')
    expect(versionSlot.find('.home-span-switcher').exists()).toBe(true)

    const halfWidthBtn = versionSlot
      .findAll('.home-span-option')
      .find((btn) => btn.text().trim() === '1/2')!
    await halfWidthBtn.trigger('click')
    await nextTick()

    expect(versionSlot.classes()).toContain('is-span-6')
    const persisted = JSON.parse(window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY) || '{}')
    expect(persisted.spans).toEqual({ version: 6 })

    // 完成后仍可在编辑条中手动呼出快速上手，再点击卡片收起
    const onboardingChip = wrapper
      .findAll('.editor-card-chip')
      .find((btn) => btn.text().includes('快速上手'))!
    await onboardingChip.trigger('click')
    await flushPromises()
    expect(wrapper.find('[aria-label="快速上手清单"]').exists()).toBe(true)

    await wrapper.get('.onboarding-dismiss-btn').trigger('click')
    await flushPromises()
    expect(wrapper.find('[aria-label="快速上手清单"]').exists()).toBe(false)

    // 已跳过快速上手后点击「恢复默认」，仅重置 9 张卡片列宽与顺序，不重新弹出快速上手
    const resetBtn = wrapper
      .get('.home-layout-editor-bar')
      .findAll('button')
      .find((btn) => btn.text().trim() === '恢复默认')!
    await resetBtn.trigger('click')
    await flushPromises()
    expect(versionSlot.classes()).toContain('is-span-4')
    expect(wrapper.find('[aria-label="快速上手清单"]').exists()).toBe(false)
    expect(
      JSON.parse(window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY) || '{}').onboardingMode,
    ).toBe('dismissed')

    const appHomeVue = readFileSync(
      resolve(__dirname, '../../src/views/dashboard/AppHome.vue'),
      'utf8',
    )
    const hostRule = extractRule(appHomeVue, '.home-cards-host')
    const flowRule = extractRule(appHomeVue, '.home-cards-flow')
    const wideBlock = extractMediaBlock(appHomeVue, '@container home-flow (min-width: 820px)')
    expect(hostRule).toContain('container-type: inline-size')
    expect(hostRule).toContain('container-name: home-flow')
    expect(flowRule).not.toContain('container-name')
    expect(wideBlock).toContain('grid-template-columns: repeat(12, minmax(0, 1fr))')
    expect(wideBlock).toContain('grid-auto-flow: dense')
    expect(wideBlock).toContain('grid-auto-rows: 4px')
    expect(wideBlock).toContain('grid-column: span 6')
    expect(wideBlock).toContain('grid-column: span 4')
    expect(wideBlock).toContain('grid-column: span 8')
    expect(wideBlock).toContain('.home-span-switcher')
  })

  it('部分加载 summary（未拉取 accounts）后在编辑态重新启用 115 卡片，在 accounts 补读完成前不得提前挂载 115 监控发请求', async () => {
    saveHomeLayoutPrefs({
      order: [
        'announcement',
        'action-required',
        'business-overview',
        'v115-monitor',
        'v115-chart',
        'upcoming-schedules',
        'recent-activities',
        'version',
        'usage-tips',
      ],
      hidden: ['action-required', 'v115-monitor', 'v115-chart'],
      spans: {},
      onboardingMode: 'dismissed',
    })

    let resolveSecondSummary!: (val: unknown) => void
    const http = {
      get: vi
        .fn()
        .mockResolvedValueOnce({
          status: 200,
          data: {
            status: 200,
            data: makeSummary({
              accounts: {
                available: false,
                total: 0,
                unauthorized: 0,
                by_source_type: {},
              },
            }),
          },
        })
        .mockImplementationOnce(
          () =>
            new Promise((resolve) => {
              resolveSecondSummary = resolve
            }),
        ),
    }

    const wrapper = mountHome(http)
    await flushPromises()
    expect(http.get).toHaveBeenCalledTimes(1)
    expect(queueStatsMounts).not.toHaveBeenCalled()
    expect(hourlyStatsMounts).not.toHaveBeenCalled()

    const editBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '自定义布局')!
    await editBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()

    const v115Chip = wrapper
      .findAll('.editor-card-chip')
      .find((btn) => btn.text().includes('115 接口监控'))!
    await v115Chip.trigger('click')
    await nextTick()

    // 补读 accounts 仍在途时，不应提前挂载 QueueStatsCard 发出 115 请求
    expect(http.get).toHaveBeenCalledTimes(2)
    expect(queueStatsMounts).not.toHaveBeenCalled()

    // 返回无 115 账号结果后，依然保持零 115 监控请求
    resolveSecondSummary({
      status: 200,
      data: {
        status: 200,
        data: makeSummary({
          accounts: {
            available: true,
            total: 1,
            unauthorized: 0,
            by_source_type: { openlist: 1 },
          },
        }),
      },
    })
    await flushPromises()
    expect(queueStatsMounts).not.toHaveBeenCalled()
  })

  it('移动端通过顶栏动作槽传送纯图标布局与日志按钮、移除独立移动工具条且卸载时自动清理', async () => {
    const slotEl = document.createElement('div')
    slotEl.className = 'mobile-header-actions'
    document.body.appendChild(slotEl)
    const targetRef = shallowRef<HTMLElement | null>(slotEl)

    try {
      vi.stubGlobal('innerWidth', 375)
      const wrapper = mount(AppHome, {
        attachTo: document.body,
        global: {
          plugins: [ElementPlus],
          provide: {
            [httpKey]: createMockHttp(),
            [mobileHeaderActionsKey]: targetRef,
          },
          stubs: {
            transition: false,
            PageHeader: { template: '<header><slot name="actions" /></header>' },
            AnnouncementCard: true,
            QueueStatsCard: true,
            VersionManager: true,
          },
        },
      })
      await flushPromises()

      // 移动端不再在 PageHeader 内重复渲染桌面按钮，也不再渲染突兀的独立移动工具条
      expect(wrapper.findAll('button').some((button) => button.text().includes('运行日志'))).toBe(
        false,
      )
      expect(wrapper.find('.home-mobile-toolbar').exists()).toBe(false)

      const teleportedButtons = slotEl.querySelectorAll<HTMLButtonElement>(
        'button.qms-mobile-header-action',
      )
      expect(teleportedButtons).toHaveLength(2)

      const layoutBtn = teleportedButtons[0]!
      const logBtn = teleportedButtons[1]!
      expect(layoutBtn.classList.contains('qms-mobile-header-action--icon-only')).toBe(true)
      expect(layoutBtn.classList.contains('is-active')).toBe(false)
      expect(layoutBtn.getAttribute('aria-label')).toBe('自定义布局')
      expect(layoutBtn.getAttribute('aria-pressed')).toBe('false')
      expect(layoutBtn.textContent?.trim()).toBe('')
      expect(layoutBtn.querySelector<HTMLElement>('.el-icon')?.style.fontSize).toBe('15px')

      expect(logBtn.classList.contains('qms-mobile-header-action--icon-only')).toBe(true)
      expect(logBtn.getAttribute('aria-label')).toBe('运行日志')
      expect(logBtn.textContent?.trim()).toBe('')
      expect(logBtn.querySelector<HTMLElement>('.el-icon')?.style.fontSize).toBe('15px')

      // 点击布局图标进入编辑态：高亮主色并切换为完成布局状态
      layoutBtn.click()
      await vi.dynamicImportSettled()
      await flushPromises()
      expect(layoutBtn.classList.contains('is-active')).toBe(true)
      expect(layoutBtn.getAttribute('aria-label')).toBe('完成布局')
      expect(layoutBtn.getAttribute('aria-pressed')).toBe('true')
      expect(wrapper.find('.home-layout-editor-bar').exists()).toBe(true)

      layoutBtn.click()
      await flushPromises()
      expect(layoutBtn.classList.contains('is-active')).toBe(false)
      expect(layoutBtn.getAttribute('aria-label')).toBe('自定义布局')
      expect(wrapper.find('.home-layout-editor-bar').exists()).toBe(false)

      logBtn.click()
      await flushPromises()
      expect(logViewerMounts).toHaveBeenCalledTimes(1)

      wrapper.unmount()
      await flushPromises()
      expect(slotEl.querySelectorAll('button.qms-mobile-header-action')).toHaveLength(0)
    } finally {
      slotEl.remove()
      vi.unstubAllGlobals()
    }
  })

  it('集成真实 PageHeader、AppMobileHeader 与 KeepAlive：隐藏移动端空页头、顶栏图标排序一致且支持缓存切换与视口回退', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/',
          component: { template: '<div />' },
          meta: { title: '首页', requiresAuth: false },
        },
      ],
    })
    await router.push('/')
    await router.isReady()

    const active = ref<'home' | 'other'>('home')
    const showMobileHeader = ref(true)
    const quickJumpEnabled = ref(true)
    const OtherPage = defineComponent({
      name: 'OtherPage',
      template: '<div class="other-page">其他页面</div>',
    })

    const ShellHost = defineComponent({
      components: { AppMobileHeader, AppHome, OtherPage, KeepAlive },
      setup() {
        provideMobileHeaderTarget()
        provideQuickJumpTrigger(vi.fn(), quickJumpEnabled)
        return { active, showMobileHeader }
      },
      template: `
        <div>
          <AppMobileHeader
            v-if="showMobileHeader"
            title="首页"
            username="admin"
            :is-menu-open="false"
          />
          <KeepAlive>
            <AppHome v-if="active === 'home'" />
            <OtherPage v-else />
          </KeepAlive>
        </div>
      `,
    })

    try {
      vi.stubGlobal('innerWidth', 375)
      const wrapper = mount(ShellHost, {
        attachTo: document.body,
        global: {
          plugins: [router, ElementPlus],
          provide: {
            [httpKey]: createMockHttp(),
          },
          stubs: {
            transition: false,
            AnnouncementCard: true,
            QueueStatsCard: true,
            VersionManager: true,
          },
        },
      })
      await flushPromises()

      // 移动端挂载完成后，按钮传送到 AppMobileHeader 且真实 PageHeader 同步去掉 with-aside / with-actions
      const pageHeader = wrapper.get('[data-testid="page-header"]')
      expect(pageHeader.classes()).not.toContain('qms-page-header--with-aside')
      expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')
      const rightButtons = wrapper
        .findAll('.right-section button')
        .map((btn) => btn.attributes('aria-label'))
      expect(rightButtons).toEqual(['快速跳转与设置搜索', '自定义布局', '运行日志', '打开用户菜单'])

      // KeepAlive 切走时清理顶栏传送按钮（仅保留搜索按钮），切回时自动恢复
      active.value = 'other'
      await nextTick()
      await flushPromises()
      expect(
        wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action'),
      ).toHaveLength(1)

      active.value = 'home'
      await nextTick()
      await flushPromises()
      expect(
        wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action'),
      ).toHaveLength(3)

      // 切回桌面端（AppMobileHeader 卸载并清零 target）时回退至 PageHeader #actions
      vi.stubGlobal('innerWidth', 1280)
      window.dispatchEvent(new Event('resize'))
      showMobileHeader.value = false
      await nextTick()
      await flushPromises()

      const desktopHeader = wrapper.get('[data-testid="page-header"]')
      expect(desktopHeader.classes()).toContain('qms-page-header--with-aside')
      expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
      expect(desktopHeader.find('.home-log-button').exists()).toBe(true)

      // 再次缩窄到移动端，PageHeader 恢复隐藏 actions 类并重新传送到 AppMobileHeader
      vi.stubGlobal('innerWidth', 375)
      window.dispatchEvent(new Event('resize'))
      showMobileHeader.value = true
      await nextTick()
      await flushPromises()

      expect(wrapper.get('[data-testid="page-header"]').classes()).not.toContain(
        'qms-page-header--with-aside',
      )
      expect(
        wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action'),
      ).toHaveLength(3)
    } finally {
      vi.unstubAllGlobals()
    }
  })
})
