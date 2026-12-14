// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import RealtimeStatusBanner from '@/components/shell/RealtimeStatusBanner.vue'
import {
  realtimeActive,
  realtimeConnectionState,
  realtimeSupported,
} from '@/composables/useRealtimeEvents'

enableAutoUnmount(afterEach)

describe('RealtimeStatusBanner', () => {
  const originalActive = realtimeActive.value
  const originalSupported = realtimeSupported.value
  const originalState = realtimeConnectionState.value

  beforeEach(() => {
    vi.useFakeTimers()
    realtimeActive.value = false
    realtimeSupported.value = true
    realtimeConnectionState.value = 'idle'
  })

  afterEach(() => {
    realtimeActive.value = originalActive
    realtimeSupported.value = originalSupported
    realtimeConnectionState.value = originalState
    vi.useRealTimers()
  })

  it('reconnecting 状态防抖 1500ms 才展示，若期间恢复则不闪烁', async () => {
    const wrapper = mount(RealtimeStatusBanner, {
      global: { plugins: [ElementPlus] },
    })

    realtimeActive.value = true
    realtimeConnectionState.value = 'reconnecting'
    await nextTick()
    expect(wrapper.find('.realtime-status-alert').exists()).toBe(false)

    await vi.advanceTimersByTimeAsync(1499)
    expect(wrapper.find('.realtime-status-alert').exists()).toBe(false)

    // 1500ms 内重连恢复，不展示横幅
    realtimeConnectionState.value = 'connected'
    await nextTick()
    await vi.advanceTimersByTimeAsync(2000)
    expect(wrapper.find('.realtime-status-alert').exists()).toBe(false)

    // 持续 reconnecting 满 1500ms 后展示横幅
    realtimeConnectionState.value = 'reconnecting'
    await nextTick()
    await vi.advanceTimersByTimeAsync(1500)
    expect(wrapper.get('.realtime-status-alert').text()).toContain('正在重新连接')
  })

  it('disconnected 与不支持自动刷新状态立即展示，卸载时清理防抖定时器', async () => {
    const wrapper = mount(RealtimeStatusBanner, {
      global: { plugins: [ElementPlus] },
    })

    realtimeActive.value = true
    realtimeConnectionState.value = 'disconnected'
    await nextTick()
    expect(wrapper.get('.realtime-status-alert').text()).toContain('已断开')

    realtimeSupported.value = false
    await nextTick()
    expect(wrapper.get('.realtime-status-alert').text()).toContain('不支持自动刷新')

    realtimeSupported.value = true
    realtimeConnectionState.value = 'reconnecting'
    await nextTick()
    expect(vi.getTimerCount()).toBe(1)

    wrapper.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })
})
