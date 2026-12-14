// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import QueueStatsCard from '@/components/dashboard/QueueStatsCard.vue'
import VersionManager from '@/components/dashboard/VersionManager.vue'
import { httpKey } from '@/http/client'

enableAutoUnmount(afterEach)

describe('首页状态卡片加载与空态守卫', () => {
  afterEach(() => {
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

    expect(wrapper.find('.empty-state').exists()).toBe(false)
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

    expect(wrapper.find('.empty-state').exists()).toBe(true)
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

    expect(wrapper.find('.empty-state-small').exists()).toBe(false)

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

    expect(wrapper.find('.empty-state-small').exists()).toBe(false)
    expect(wrapper.get('.version-tag').text()).toBe('v1.2.3')
  })
})
