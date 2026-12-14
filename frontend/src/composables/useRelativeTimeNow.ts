import { getCurrentScope, onScopeDispose, readonly, ref, type Ref } from 'vue'

const RELATIVE_TIME_TICK_MS = 60_000

const now = ref<number>(Date.now())
const readonlyNow: Readonly<Ref<number>> = readonly(now)

let subscriberCount = 0
let tickTimer: ReturnType<typeof setInterval> | null = null
let visibilityListenerAttached = false

const isDocumentHidden = (): boolean => typeof document !== 'undefined' && document.hidden === true

const stopTimer = () => {
  if (tickTimer !== null) {
    clearInterval(tickTimer)
    tickTimer = null
  }
}

const startTimer = () => {
  if (tickTimer !== null || isDocumentHidden()) {
    return
  }
  tickTimer = setInterval(() => {
    now.value = Date.now()
  }, RELATIVE_TIME_TICK_MS)
}

const handleVisibilityChange = () => {
  if (isDocumentHidden()) {
    stopTimer()
    return
  }
  now.value = Date.now()
  if (subscriberCount > 0) {
    startTimer()
  }
}

const attachVisibilityListener = () => {
  if (visibilityListenerAttached || typeof document === 'undefined') {
    return
  }
  document.addEventListener('visibilitychange', handleVisibilityChange)
  visibilityListenerAttached = true
}

const detachVisibilityListener = () => {
  if (!visibilityListenerAttached || typeof document === 'undefined') {
    return
  }
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  visibilityListenerAttached = false
}

/**
 * 全局共享的分钟级响应式时钟，供所有相对时间文案复用，避免卡片或表格每行各自维护定时器。
 * 页面进入后台（`document.hidden`）时暂停计时，切回可见时立即刷新时间戳并恢复计时；
 * 当所有订阅作用域销毁后自动释放定时器与事件监听。
 */
export function useRelativeTimeNow(): Readonly<Ref<number>> {
  if (subscriberCount === 0) {
    now.value = Date.now()
  }

  if (getCurrentScope()) {
    subscriberCount += 1
    attachVisibilityListener()
    startTimer()

    let disposed = false
    onScopeDispose(() => {
      if (disposed) {
        return
      }
      disposed = true
      subscriberCount = Math.max(0, subscriberCount - 1)
      if (subscriberCount === 0) {
        stopTimer()
        detachVisibilityListener()
      }
    })
  }

  return readonlyNow
}

/** 仅供单元测试重置全局共享时钟状态，避免跨用例残留定时器或订阅计数。 */
export function resetRelativeTimeNowForTest(): void {
  stopTimer()
  detachVisibilityListener()
  subscriberCount = 0
  now.value = Date.now()
}
