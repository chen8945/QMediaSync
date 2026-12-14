// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { DashboardSummary } from '@/api/dashboard'
import ActionRequiredCard from '@/components/dashboard/ActionRequiredCard.vue'
import BusinessOverviewCard from '@/components/dashboard/BusinessOverviewCard.vue'
import OnboardingCard from '@/components/dashboard/OnboardingCard.vue'
import RecentActivitiesCard from '@/components/dashboard/RecentActivitiesCard.vue'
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
    emby_last_sync_at: Date.UTC(2026, 11, 14, 9, 30, 0),
    emby_last_status: 'completed',
    jellyfin_configured: false,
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

  it('OnboardingCard 仅在未全部完成时展示并可跳转各步骤目标页', async () => {
    const doneWrapper = mount(OnboardingCard, {
      props: { onboarding: baseSummary().onboarding },
      global: { plugins: [ElementPlus] },
    })
    expect(doneWrapper.find('section').exists()).toBe(false)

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
  })

  it('ActionRequiredCard 无异常时折叠为单行「一切正常」，有异常时逐项跳转并支持断连刷新', async () => {
    const healthyWrapper = mount(ActionRequiredCard, {
      props: { summary: baseSummary(), realtimeState: 'connected' },
      global: { plugins: [ElementPlus] },
    })
    expect(healthyWrapper.get('.healthy-title').text()).toBe('一切正常')
    expect(healthyWrapper.findAll('.attention-row')).toHaveLength(0)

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
        emby_last_sync_at: 0,
        emby_last_status: 'failed',
        jellyfin_configured: false,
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
  })

  it('BusinessOverviewCard 使用 .qms-value-in 呈现指标，并优雅降级不可用子域', async () => {
    const summary = baseSummary({
      scrape: { available: false, total: 0, running: 0, failed_24h: 0, failed_total: 0 },
    })
    const wrapper = mount(BusinessOverviewCard, {
      props: { summary },
      global: { plugins: [ElementPlus] },
    })

    const tiles = wrapper.findAll('.overview-tile')
    expect(tiles).toHaveLength(5)
    expect(wrapper.findAll('.tile-value.qms-value-in')).toHaveLength(5)
    expect(tiles[2]?.text()).toContain('暂不可用')

    await tiles[0]!.trigger('click')
    await tiles[4]!.trigger('click')
    expect(wrapper.emitted('navigate')).toEqual([
      ['/sync-directories'],
      ['/database/backup/records'],
    ])
  })

  it('RecentActivitiesCard 渲染终态活动相对时间与绝对时间 title，覆盖备份类型与终态标签', async () => {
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
          ],
        },
      },
      global: { plugins: [ElementPlus] },
    })

    const rows = wrapper.findAll('.activity-row')
    expect(rows).toHaveLength(3)
    expect(rows[0]!.get('time').text()).toBe('15 分钟前')
    expect(rows[0]!.get('time').attributes('title')).toBe(formatDateTime(finishedAt))
    expect(rows[0]!.text()).toContain('未完成')
    expect(rows[1]!.text()).toContain('已超时')
    expect(rows[2]!.get('.activity-kind.kind-backup').text()).toBe('备份')
    expect(rows[2]!.text()).toContain('待确认')

    await rows[0]!.trigger('click')
    await rows[1]!.trigger('click')
    await rows[2]!.trigger('click')
    expect(wrapper.emitted('navigate')).toEqual([
      ['/sync-records/101'],
      ['/upload-queue'],
      ['/database/backup/records'],
    ])
  })
})
