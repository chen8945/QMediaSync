import { effectScope, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useDelayedFlag } from '@/composables/useDelayedFlag'

describe('useDelayedFlag', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('在 200ms 内结束时不闪烁显示', () => {
    const scope = effectScope()
    const loading = ref(false)
    const visible = scope.run(() => useDelayedFlag(loading))!

    expect(visible.value).toBe(false)

    loading.value = true
    vi.advanceTimersByTime(199)
    expect(visible.value).toBe(false)

    loading.value = false
    vi.advanceTimersByTime(500)
    expect(visible.value).toBe(false)

    scope.stop()
  })

  it('持续达到 200ms 后显示，并在结束后保持至少 300ms 可见', () => {
    const scope = effectScope()
    const loading = ref(false)
    const visible = scope.run(() => useDelayedFlag(loading))!

    loading.value = true
    vi.advanceTimersByTime(199)
    expect(visible.value).toBe(false)

    vi.advanceTimersByTime(1)
    expect(visible.value).toBe(true)

    vi.advanceTimersByTime(50)
    loading.value = false
    expect(visible.value).toBe(true)

    vi.advanceTimersByTime(249)
    expect(visible.value).toBe(true)

    vi.advanceTimersByTime(1)
    expect(visible.value).toBe(false)

    scope.stop()
  })

  it('可见超过 minVisible 后关闭会立即隐藏', () => {
    const scope = effectScope()
    const loading = ref(false)
    const visible = scope.run(() => useDelayedFlag(loading))!

    loading.value = true
    vi.advanceTimersByTime(200)
    expect(visible.value).toBe(true)

    vi.advanceTimersByTime(300)
    loading.value = false
    expect(visible.value).toBe(false)

    scope.stop()
  })

  it('快速来回切换时正确重置延迟与取消隐藏定时器', () => {
    const scope = effectScope()
    const loading = ref(false)
    const visible = scope.run(() => useDelayedFlag(loading))!

    // 延迟期内快速关闭再打开，应重新计算 200ms
    loading.value = true
    vi.advanceTimersByTime(120)
    loading.value = false
    vi.advanceTimersByTime(50)
    loading.value = true
    vi.advanceTimersByTime(150)
    expect(visible.value).toBe(false)
    vi.advanceTimersByTime(50)
    expect(visible.value).toBe(true)

    // 最小可见期内关闭后再次打开，应取消待执行的隐藏
    vi.advanceTimersByTime(50)
    loading.value = false
    vi.advanceTimersByTime(100)
    expect(visible.value).toBe(true)
    loading.value = true
    vi.advanceTimersByTime(500)
    expect(visible.value).toBe(true)

    loading.value = false
    expect(visible.value).toBe(false)

    scope.stop()
  })

  it('作用域销毁时清理未触发的定时器', () => {
    const scope = effectScope()
    const loading = ref(false)
    const visible = scope.run(() => useDelayedFlag(() => loading.value))!

    loading.value = true
    expect(vi.getTimerCount()).toBe(1)

    scope.stop()
    expect(vi.getTimerCount()).toBe(0)

    vi.advanceTimersByTime(1000)
    expect(visible.value).toBe(false)
  })

  it('支持自定义 delay=0 与 minVisible=0', () => {
    const scope = effectScope()
    const loading = ref(true)
    const visible = scope.run(() => useDelayedFlag(loading, { delay: 0, minVisible: 0 }))!

    expect(visible.value).toBe(true)
    loading.value = false
    expect(visible.value).toBe(false)

    scope.stop()
  })
})
