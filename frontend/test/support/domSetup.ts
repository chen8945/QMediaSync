import { disableAutoUnmount } from '@vue/test-utils'
import { afterAll, afterEach, vi } from 'vitest'

// 在 isolate: false 复用 worker 模式下，重置定时器、DOM 残留与 VTU autoUnmount 状态，
// 防止相邻测试文件共享 worker 时互相影响。
afterEach(() => {
  vi.useRealTimers()
  if (typeof document !== 'undefined' && document.body) {
    document.body.innerHTML = ''
    document.body.className = ''
  }
})

afterAll(() => {
  disableAutoUnmount()
})
