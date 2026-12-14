// @vitest-environment happy-dom
import { effectScope } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { resetRelativeTimeNowForTest, useRelativeTimeNow } from '@/composables/useRelativeTimeNow'

const setDocumentHidden = (hidden: boolean) => {
  Object.defineProperty(document, 'hidden', {
    configurable: true,
    value: hidden,
  })
}

describe('useRelativeTimeNow', () => {
  const baseTime = Date.UTC(2026, 5, 28, 12, 0, 0)

  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(baseTime)
    setDocumentHidden(false)
    resetRelativeTimeNowForTest()
  })

  afterEach(() => {
    resetRelativeTimeNowForTest()
    setDocumentHidden(false)
    vi.useRealTimers()
  })

  it('多个消费者共享同一个分钟级定时器，销毁全部作用域后自动释放', () => {
    const scopeA = effectScope()
    const scopeB = effectScope()
    const scopeC = effectScope()

    const nowA = scopeA.run(() => useRelativeTimeNow())!
    const nowB = scopeB.run(() => useRelativeTimeNow())!
    const nowC = scopeC.run(() => useRelativeTimeNow())!

    expect(nowA.value).toBe(baseTime)
    expect(nowB.value).toBe(baseTime)
    expect(nowC.value).toBe(baseTime)
    expect(vi.getTimerCount()).toBe(1)

    vi.advanceTimersByTime(60_000)
    expect(nowA.value).toBe(baseTime + 60_000)
    expect(nowB.value).toBe(baseTime + 60_000)
    expect(nowC.value).toBe(baseTime + 60_000)

    scopeA.stop()
    scopeB.stop()
    expect(vi.getTimerCount()).toBe(1)

    vi.advanceTimersByTime(60_000)
    expect(nowC.value).toBe(baseTime + 120_000)

    scopeC.stop()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('页面隐藏时暂停定时器，切回可见时立即刷新并恢复计时', () => {
    const scope = effectScope()
    const now = scope.run(() => useRelativeTimeNow())!

    expect(now.value).toBe(baseTime)
    expect(vi.getTimerCount()).toBe(1)

    setDocumentHidden(true)
    document.dispatchEvent(new Event('visibilitychange'))
    expect(vi.getTimerCount()).toBe(0)

    // 后台经过 5 分钟期间不触发更新
    vi.advanceTimersByTime(5 * 60_000)
    expect(now.value).toBe(baseTime)

    // 切回可见立即同步到当前系统时间并重建唯一定时器
    setDocumentHidden(false)
    document.dispatchEvent(new Event('visibilitychange'))
    expect(now.value).toBe(baseTime + 5 * 60_000)
    expect(vi.getTimerCount()).toBe(1)

    vi.advanceTimersByTime(60_000)
    expect(now.value).toBe(baseTime + 6 * 60_000)

    scope.stop()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('初始隐藏态挂载时不启动定时器，直到页面可见才开始计时', () => {
    setDocumentHidden(true)
    const scope = effectScope()
    const now = scope.run(() => useRelativeTimeNow())!

    expect(now.value).toBe(baseTime)
    expect(vi.getTimerCount()).toBe(0)

    vi.advanceTimersByTime(2 * 60_000)
    expect(now.value).toBe(baseTime)

    setDocumentHidden(false)
    document.dispatchEvent(new Event('visibilitychange'))
    expect(now.value).toBe(baseTime + 2 * 60_000)
    expect(vi.getTimerCount()).toBe(1)

    scope.stop()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('最后一个订阅者销毁后移除 visibilitychange 监听，不再响应可见性事件', () => {
    const removeSpy = vi.spyOn(document, 'removeEventListener')
    const scope = effectScope()
    const now = scope.run(() => useRelativeTimeNow())!

    scope.stop()
    expect(removeSpy).toHaveBeenCalledWith('visibilitychange', expect.any(Function))

    vi.advanceTimersByTime(3 * 60_000)
    setDocumentHidden(false)
    document.dispatchEvent(new Event('visibilitychange'))
    expect(now.value).toBe(baseTime)
    expect(vi.getTimerCount()).toBe(0)
  })
})
