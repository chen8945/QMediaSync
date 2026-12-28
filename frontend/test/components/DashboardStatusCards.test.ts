// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import QueueStatsCard from '@/components/dashboard/QueueStatsCard.vue'
import VersionManager from '@/components/dashboard/VersionManager.vue'
import { resetRelativeTimeNowForTest } from '@/composables/useRelativeTimeNow'
import { httpKey } from '@/http/client'
import { formatDateTime } from '@/utils/timeUtils'

enableAutoUnmount(afterEach)

describe('首页状态卡片加载与空态守卫', () => {
  afterEach(() => {
    resetRelativeTimeNowForTest()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('QueueStatsCard 加载中不闪烁空态，就绪后展示在线脉冲点与限流告警', async () => {
    let resolveStats!: (value: unknown) => void
    const get = vi.fn(
      () =>
        new Promise((resolve) => {
          resolveStats = resolve
        }),
    )

    const wrapper = mount(QueueStatsCard, {
      global: {
        provide: { [httpKey]: { get } },
        directives: { loading: () => undefined },
      },
    })
    await nextTick()

    expect(wrapper.find('.el-empty').exists()).toBe(false)
    expect(wrapper.find('.status-badge').exists()).toBe(false)

    resolveStats({
      status: 200,
      data: {
        status: 200,
        data: {
          is_throttled: true,
          throttle_wait_time: '30s',
          throttled_elapsed_time: '10s',
          throttled_remaining_time: '20s',
          qps_count: 4,
          qpm_count: 120,
          qph_count: 1800,
          avg_response_time_ms: 145.6,
          throttled_count: 2,
        },
      },
    })
    await flushPromises()

    expect(wrapper.find('.status-badge.status-warning .status-dot.qms-live-dot').exists()).toBe(
      true,
    )
    expect(wrapper.get('.status-badge').text()).toContain('限流中')
    expect(wrapper.find('.throttle-warning').exists()).toBe(true)
  })

  it('QueueStatsCard 返回空数据时展示空态占位', async () => {
    const get = vi.fn().mockResolvedValue({
      status: 200,
      data: { status: 200, data: null },
    })
    const wrapper = mount(QueueStatsCard, {
      global: {
        provide: { [httpKey]: { get } },
        directives: { loading: () => undefined },
      },
    })
    await flushPromises()

    expect(wrapper.find('.el-empty').exists()).toBe(true)
    expect(wrapper.get('.el-empty').text()).toContain('暂无接口统计数据')
  })

  it('VersionManager 加载中抑制空态，加载完成后渲染版本与构建时间', async () => {
    let resolveVersion!: (value: unknown) => void
    const get = vi.fn(
      () =>
        new Promise((resolve) => {
          resolveVersion = resolve
        }),
    )

    const wrapper = mount(VersionManager, {
      global: {
        provide: { [httpKey]: { get } },
        directives: { loading: () => undefined },
      },
    })

    expect(wrapper.find('.el-empty').exists()).toBe(false)

    resolveVersion({
      status: 200,
      data: {
        status: 200,
        data: {
          version: 'v1.2.3',
          build_time: 1795996800000,
        },
      },
    })
    await flushPromises()

    expect(wrapper.find('.el-empty').exists()).toBe(false)
    expect(wrapper.find('.system-info-list').exists()).toBe(true)
    expect(wrapper.get('.version-tag').text()).toBe('v1.2.3')
    expect(wrapper.get('.info-row--action').text()).toContain('前往版本更新')
  })

  it('QueueStatsCard 非限流态展示 UTC Unix 毫秒的上次限流相对时间与绝对时间提示', async () => {
    const nowMs = Date.UTC(2026, 11, 14, 10, 0, 0)
    const lastThrottleMs = nowMs - 2 * 60 * 60 * 1000
    vi.useFakeTimers()
    vi.setSystemTime(nowMs)

    const get = vi.fn().mockResolvedValue({
      status: 200,
      data: {
        status: 200,
        data: {
          is_throttled: false,
          last_throttle_time: lastThrottleMs,
          throttle_wait_time: '',
          throttled_elapsed_time: '',
          throttled_remaining_time: '',
          qps_count: 1,
          qpm_count: 20,
          qph_count: 300,
          avg_response_time_ms: 88.5,
          throttled_count: 1,
        },
      },
    })

    const wrapper = mount(QueueStatsCard, {
      global: {
        provide: { [httpKey]: { get } },
        directives: { loading: () => undefined },
      },
    })
    await flushPromises()

    const hint = wrapper.get('.last-throttle-hint')
    expect(hint.text()).toContain('上次限流：')
    expect(hint.text()).toContain('2 小时前')
    expect(
      wrapper
        .findAllComponents({ name: 'ElTooltip' })
        .some((tooltip) => tooltip.props('content') === formatDateTime(lastThrottleMs)),
    ).toBe(true)
    expect(hint.attributes('aria-label')).toBe(`上次限流：${formatDateTime(lastThrottleMs)}`)
  })

  it.each([
    { label: '低于 qps_limit 时不警示', qps_limit: 5, qps_count: 4, expectedWarning: false },
    { label: '达到 qps_limit 时触发警示', qps_limit: 5, qps_count: 5, expectedWarning: true },
    {
      label: '缺省 qps_limit 且低于默认阈值 3 时不警示',
      qps_limit: undefined,
      qps_count: 2,
      expectedWarning: false,
    },
    {
      label: '缺省 qps_limit 且达到默认阈值 3 时触发警示',
      qps_limit: undefined,
      qps_count: 3,
      expectedWarning: true,
    },
    {
      label: '无效 qps_limit=0 且低于默认阈值 3 时不警示',
      qps_limit: 0,
      qps_count: 2,
      expectedWarning: false,
    },
    {
      label: '无效 qps_limit=0 且达到默认阈值 3 时触发警示',
      qps_limit: 0,
      qps_count: 3,
      expectedWarning: true,
    },
  ])(
    'QueueStatsCard 按 qps_limit 联动变色：$label',
    async ({ qps_limit, qps_count, expectedWarning }) => {
      const get = vi.fn().mockResolvedValue({
        status: 200,
        data: {
          status: 200,
          data: {
            is_throttled: false,
            last_throttle_time: null,
            throttle_wait_time: '',
            throttled_elapsed_time: '',
            throttled_remaining_time: '',
            qps_count,
            ...(qps_limit !== undefined ? { qps_limit } : {}),
            qpm_count: 20,
            qph_count: 300,
            avg_response_time_ms: 88.5,
            throttled_count: 0,
          },
        },
      })

      const wrapper = mount(QueueStatsCard, {
        global: {
          provide: { [httpKey]: { get } },
          directives: { loading: () => undefined },
        },
      })
      await flushPromises()

      const qpsCell = wrapper.findAll('.rate-cell')[0]!
      expect(qpsCell.classes().includes('is-warning')).toBe(expectedWarning)
      const badge = qpsCell.find('.rate-warn-badge')
      expect(badge.exists()).toBe(expectedWarning)
      if (expectedWarning) {
        expect(badge.text()).toBe('偏高')
      }
    },
  )
})
