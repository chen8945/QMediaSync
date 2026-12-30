import { disableAutoUnmount } from '@vue/test-utils'
import { afterAll, afterEach, vi } from 'vitest'

const DEFAULT_DESKTOP_INNER_WIDTH =
  typeof window !== 'undefined' && window.innerWidth > 768 ? window.innerWidth : 1024

const resetViewportWidth = () => {
  if (typeof window === 'undefined') return
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    writable: true,
    value: DEFAULT_DESKTOP_INNER_WIDTH,
  })
  window.dispatchEvent(new Event('resize'))
}

// 在 isolate: false 复用 worker 模式下，重置定时器、全局 stub、视口宽度、DOM 残留与 VTU autoUnmount 状态，
// 防止相邻测试文件共享 worker 时互相影响。
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  resetViewportWidth()
  if (typeof document !== 'undefined' && document.body) {
    document.body.innerHTML = ''
    document.body.className = ''
  }
})

afterAll(() => {
  vi.unstubAllGlobals()
  resetViewportWidth()
  disableAutoUnmount()
})
