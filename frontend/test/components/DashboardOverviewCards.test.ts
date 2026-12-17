// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus, { ElTooltip } from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { DashboardSummary } from '@/api/dashboard'
import ActionRequiredCard from '@/components/dashboard/ActionRequiredCard.vue'
import BusinessOverviewCard from '@/components/dashboard/BusinessOverviewCard.vue'
import OnboardingCard from '@/components/dashboard/OnboardingCard.vue'
import RecentActivitiesCard from '@/components/dashboard/RecentActivitiesCard.vue'
import UpcomingSchedulesCard from '@/components/dashboard/UpcomingSchedulesCard.vue'
import { resetRelativeTimeNowForTest } from '@/composables/useRelativeTimeNow'
import { formatDateTime } from '@/utils/timeUtils'

enableAutoUnmount(afterEach)

const baseSummary = (overrides: Partial<DashboardSummary> = {}): DashboardSummary => ({
  accounts: {
    available: true,
    total: 2,
    unauthorized: 0,
    by_source_type: { '115': 1, openlist: 1 },
  },
  sync: {
    available: true,
    total: 4,
    running: 1,
    waiting: 1,
    cron_enabled: 3,
    failed_24h: 0,
  },
  queues: {
    available: true,
    upload_active: 2,
    upload_failed: 0,
    download_active: 1,
    download_failed: 0,
  },
  scrape: {
    available: true,
    total: 2,
    running: 0,
    failed_24h: 0,
    failed_total: 0,
  },
  media_library: {
    available: true,
    emby_configured: true,
    emby_sync_enabled: true,
    emby_last_sync_at: Date.UTC(2026, 11, 14, 9, 30, 0),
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
    last_success_at: Date.UTC(2026, 11, 14, 3, 0, 0),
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

describe('首页总览子卡片', () => {
  afterEach(() => {
    resetRelativeTimeNowForTest()
    vi.useRealTimers()
  })

  it('OnboardingCard 支持自动收起、跳过引导以及完成后强制呼出查看', async () => {
    const doneWrapper = mount(OnboardingCard, {
      props: { onboarding: baseSummary().onboarding },
      global: { plugins: [ElementPlus] },
    })
    expect(doneWrapper.find('section').exists()).toBe(false)

    // 手动强制呼出时，即使全部 4/4 完成也可展示并点击收起
    const recalledWrapper = mount(OnboardingCard, {
      props: { onboarding: baseSummary().onboarding, forceShow: true },
      global: { plugins: [ElementPlus] },
    })
    expect(recalledWrapper.find('section').exists()).toBe(true)
    expect(recalledWrapper.get('.onboarding-subtitle').text()).toContain('已完成全部 4 步')
    await recalledWrapper.get('.onboarding-dismiss-btn').trigger('click')
    expect(recalledWrapper.emitted('dismiss')).toHaveLength(1)

    const wrapper = mount(OnboardingCard, {
      props: {
        onboarding: {
          available: true,
          has_account: true,
          has_sync_path: false,
          has_strm_or_media_library: false,
          has_completed_sync: false,
          all_done: false,
        },
      },
      global: { plugins: [ElementPlus] },
    })
    expect(wrapper.get('.onboarding-subtitle').text()).toContain('已完成 1 / 4 步')

    const createSyncBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '去创建')!
    await createSyncBtn.trigger('click')
    const configBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '去配置')!
    await configBtn.trigger('click')
    expect(wrapper.emitted('navigate')).toEqual([['/sync-directories'], ['/settings/strm']])

    const skipBtn = wrapper.get('.onboarding-dismiss-btn')
    expect(skipBtn.text().trim()).toBe('跳过引导')
    await skipBtn.trigger('click')
    expect(wrapper.emitted('dismiss')).toHaveLength(1)
  })

  it('ActionRequiredCard 正常浏览无异常时不渲染占位，编辑态展示占位，有异常时以紧凑告警条展示并支持展开跳转与刷新', async () => {
    const healthyWrapper = mount(ActionRequiredCard, {
      props: { summary: baseSummary(), realtimeState: 'connected' },
      global: { plugins: [ElementPlus] },
    })
    expect(healthyWrapper.find('section').exists()).toBe(false)

    const editingHealthyWrapper = mount(ActionRequiredCard, {
      props: { summary: baseSummary(), realtimeState: 'connected', editing: true },
      global: { plugins: [ElementPlus] },
    })
    expect(editingHealthyWrapper.get('section').text()).toContain(
      '需要处理（当前一切正常，有异常时自动出现）',
    )

    // 单项异常渲染单行紧凑条
    const singleIssueWrapper = mount(ActionRequiredCard, {
      props: {
        summary: baseSummary({
          accounts: { available: true, total: 2, unauthorized: 1, by_source_type: { '115': 1 } },
        }),
        realtimeState: 'connected',
      },
      global: { plugins: [ElementPlus] },
    })
    expect(singleIssueWrapper.find('.attention-single-strip').exists()).toBe(true)
    await singleIssueWrapper.get('.attention-action').trigger('click')
    expect(singleIssueWrapper.emitted('navigate')).toEqual([['/accounts?status=unauthorized']])

    // 多项异常默认折叠为紧凑汇总条 + 快捷胶囊，点击「展开详情」查看全部并逐项操作
    const summaryWithIssues = baseSummary({
      accounts: { available: true, total: 2, unauthorized: 1, by_source_type: { '115': 1 } },
      sync: { available: true, total: 2, running: 0, waiting: 0, cron_enabled: 1, failed_24h: 2 },
      scrape: { available: true, total: 1, running: 0, failed_24h: 3, failed_total: 5 },
      queues: {
        available: true,
        upload_active: 0,
        upload_failed: 1,
        download_active: 0,
        download_failed: 2,
      },
      media_library: {
        available: true,
        emby_configured: true,
        emby_sync_enabled: true,
        emby_last_sync_at: 0,
        emby_last_status: 'failed',
        jellyfin_configured: false,
        jellyfin_sync_enabled: false,
        jellyfin_last_sync_at: 0,
        jellyfin_last_status: '',
      },
      backup: {
        available: true,
        cron_enabled: true,
        cron_expression: '0 3 * * *',
        last_success_at: 0,
        overdue_days_threshold: 7,
        is_overdue: true,
      },
    })

    const wrapper = mount(ActionRequiredCard, {
      props: { summary: summaryWithIssues, realtimeState: 'disconnected' },
      global: { plugins: [ElementPlus] },
    })
    expect(wrapper.findAll('.attention-pill')).toHaveLength(8)
    expect(wrapper.findAll('.attention-row')).toHaveLength(0)

    await wrapper.get('.attention-toggle').trigger('click')
    expect(wrapper.findAll('.attention-row')).toHaveLength(8)

    for (const btn of wrapper.findAll('.attention-action')) {
      await btn.trigger('click')
    }

    expect(wrapper.emitted('navigate')).toEqual([
      ['/accounts?status=unauthorized'],
      ['/sync-records?status=failed'],
      ['/scrape-records?status=failed'],
      ['/upload-queue?status=failed'],
      ['/download-queue?status=failed'],
      ['/settings/media-library'],
      ['/database/backup/records'],
    ])
    expect(wrapper.emitted('refresh')).toHaveLength(1)

    // 关闭自动备份与关闭媒体库定时同步后，历史逾期/失败不得再弹出告警
    const disabledWrapper = mount(ActionRequiredCard, {
      props: {
        summary: baseSummary({
          media_library: {
            available: true,
            emby_configured: true,
            emby_sync_enabled: false,
            emby_last_sync_at: 0,
            emby_last_status: 'failed',
            jellyfin_configured: true,
            jellyfin_sync_enabled: false,
            jellyfin_last_sync_at: 0,
            jellyfin_last_status: 'failed',
          },
          backup: {
            available: true,
            cron_enabled: false,
            cron_expression: '0 3 * * *',
            last_success_at: 0,
            overdue_days_threshold: 7,
            is_overdue: true,
          },
        }),
        realtimeState: 'connected',
      },
      global: { plugins: [ElementPlus] },
    })
    expect(disabledWrapper.find('section').exists()).toBe(false)
  })

  it('BusinessOverviewCard 以 5 张独立圆角卡片使用 .qms-value-in 呈现指标，状态文本使用克制徽标并优雅降级不可用子域', async () => {
    const summary = baseSummary({
      scrape: { available: false, total: 0, running: 0, failed_24h: 0, failed_total: 0 },
    })
    const wrapper = mount(BusinessOverviewCard, {
      props: { summary },
      global: { plugins: [ElementPlus] },
    })

    const grid = wrapper.get('section.overview-grid')
    expect(grid.classes()).not.toContain('qms-card-sm')

    const tiles = wrapper.findAll('.overview-tile')
    expect(tiles).toHaveLength(5)
    tiles.forEach((tile) => {
      expect(tile.classes()).toContain('qms-card-sm')
    })
    expect(wrapper.findAll('.tile-value.qms-value-in')).toHaveLength(5)

    // 数值指标使用等宽数字，不可用子域降级，数据库备份状态使用 is-status-text 胶囊
    expect(tiles[0]!.get('.tile-value').classes()).toContain('qms-tabular')
    expect(tiles[2]!.get('.tile-value').classes()).toContain('is-unavailable')
    expect(tiles[2]!.get('.tile-value').classes()).not.toContain('is-status-text')
    expect(tiles[2]!.text()).toContain('暂不可用')

    const backupValue = tiles[4]!.get('.tile-value')
    expect(backupValue.classes()).toContain('is-status-text')
    expect(backupValue.classes()).not.toContain('qms-tabular')
    expect(backupValue.text()).toBe('已开启')

    await tiles[0]!.trigger('click')
    await tiles[4]!.trigger('click')
    expect(wrapper.emitted('navigate')).toEqual([
      ['/sync-directories'],
      ['/database/backup/records'],
    ])
  })

  it('RecentActivitiesCard 默认展示 5 条并支持展开更多/收起，渲染相对时间、绝对时间 title 与终态标签', async () => {
    const nowMs = Date.UTC(2026, 11, 14, 10, 0, 0)
    const finishedAt = nowMs - 15 * 60 * 1000
    vi.useFakeTimers()
    vi.setSystemTime(nowMs)

    const wrapper = mount(RecentActivitiesCard, {
      props: {
        activities: {
          available: true,
          items: [
            {
              id: 101,
              kind: 'sync',
              title: '/电影 -> /strm/movies',
              status: 'incomplete',
              finished_at: finishedAt,
              route_path: '/sync-records/101',
            },
            {
              id: 102,
              kind: 'upload',
              title: 'sample.mkv',
              status: 'timeout',
              finished_at: finishedAt,
              route_path: '',
            },
            {
              id: 103,
              kind: 'backup',
              title: '数据库自动备份',
              status: 'unconfirmed',
              finished_at: finishedAt,
              route_path: '',
            },
            {
              id: 104,
              kind: 'scrape',
              title: '剧集刮削 #1',
              status: 'completed',
              finished_at: finishedAt,
              route_path: '/scrape-records',
            },
            {
              id: 105,
              kind: 'sync',
              title: '/纪录片 -> /strm/docs',
              status: 'completed',
              finished_at: finishedAt,
              route_path: '/sync-records/105',
            },
            {
              id: 106,
              kind: 'sync',
              title: '/动画 -> /strm/anime',
              status: 'completed',
              finished_at: finishedAt,
              route_path: '/sync-records/106',
            },
          ],
        },
      },
      global: { plugins: [ElementPlus] },
    })

    // 默认折叠仅渲染前 5 条，底部提供「展开更多（共 6 条）」按钮
    expect(wrapper.findAll('.activity-row')).toHaveLength(5)
    const toggleBtn = wrapper.get('.activities-toggle-btn')
    expect(toggleBtn.text()).toContain('展开更多（共 6 条）')

    const rows = wrapper.findAll('.activity-row')
    expect(rows[0]!.get('time').text()).toBe('15 分钟前')
    expect(
      wrapper
        .findAllComponents(ElTooltip)
        .some((tooltip) => tooltip.props('content') === formatDateTime(finishedAt)),
    ).toBe(true)
    expect(rows[0]!.text()).toContain('未完成')
    expect(rows[1]!.text()).toContain('已超时')
    expect(rows[2]!.get('.activity-kind.kind-backup').text()).toBe('备份')
    expect(rows[2]!.text()).toContain('待确认')

    await toggleBtn.trigger('click')
    expect(wrapper.findAll('.activity-row')).toHaveLength(6)
    expect(wrapper.get('.activities-toggle-btn').text()).toContain('收起')

    await wrapper.get('.activities-toggle-btn').trigger('click')
    expect(wrapper.findAll('.activity-row')).toHaveLength(5)

    await rows[0]!.trigger('click')
    await rows[1]!.trigger('click')
    await rows[2]!.trigger('click')
    expect(wrapper.emitted('navigate')).toEqual([
      ['/sync-records/101'],
      ['/upload-queue'],
      ['/database/backup/records'],
    ])
  })

  it('UpcomingSchedulesCard 默认展示前 5 项、支持展开收起、渲染倒计时并点击跳转', async () => {
    const nowMs = Date.UTC(2026, 11, 14, 10, 0, 0)
    vi.useFakeTimers()
    vi.setSystemTime(nowMs)

    const items = [
      {
        id: 'sync:1',
        kind: 'sync' as const,
        title: 'STRM 同步 · 电影',
        cron_expression: '0 */2 * * *',
        next_run_at: nowMs + 15 * 60 * 1000,
        route_path: '/sync-directories',
      },
      {
        id: 'media_library:emby',
        kind: 'media_library' as const,
        title: 'Emby 媒体库同步',
        cron_expression: '0 * * * *',
        next_run_at: nowMs + 60 * 60 * 1000,
        route_path: '/settings/media-library#emby',
      },
      {
        id: 'scrape:2',
        kind: 'scrape' as const,
        title: '刮削目录 · 剧集',
        cron_expression: '0 2 * * *',
        next_run_at: nowMs + 2 * 60 * 60 * 1000,
        route_path: '/scrape-paths',
      },
      {
        id: 'backup:auto',
        kind: 'backup' as const,
        title: '数据库自动备份',
        cron_expression: '0 3 * * *',
        next_run_at: nowMs + 3 * 60 * 60 * 1000,
        route_path: '/database/backup/settings',
      },
      {
        id: 'maintenance:db',
        kind: 'maintenance' as const,
        title: '数据库定时维护',
        cron_expression: '0 4 * * *',
        next_run_at: nowMs + 4 * 60 * 60 * 1000,
        route_path: '/database/repair',
      },
      {
        id: 'update:check',
        kind: 'update' as const,
        title: '自动检查更新',
        cron_expression: '0 5 * * *',
        next_run_at: nowMs + 5 * 60 * 60 * 1000,
        route_path: '/update',
      },
    ]

    const wrapper = mount(UpcomingSchedulesCard, {
      props: { schedules: { available: true, items } },
      global: { plugins: [ElementPlus] },
    })

    expect(wrapper.findAll('.schedule-row')).toHaveLength(5)
    expect(wrapper.findAll('.schedule-row')[0]!.get('time').text()).toBe('15 分钟后')
    expect(
      wrapper
        .findAllComponents(ElTooltip)
        .some((tooltip) => tooltip.props('content') === formatDateTime(items[0]!.next_run_at)),
    ).toBe(true)

    await wrapper.findAll('.schedule-row')[1]!.trigger('click')
    expect(wrapper.emitted('navigate')).toEqual([['/settings/media-library#emby']])

    await wrapper.get('.schedules-toggle-btn').trigger('click')
    expect(wrapper.findAll('.schedule-row')).toHaveLength(6)
    expect(wrapper.get('.schedules-toggle-btn').text()).toContain('收起')
  })
})
