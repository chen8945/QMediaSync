import { nextTick, onBeforeUnmount, onDeactivated, shallowRef, watch, type WatchSource } from 'vue'

export interface VirtualTooltipState<TData> {
  trigger: HTMLElement
  data: TData
}

export interface UseVirtualTooltipOptions {
  /** 监听源变化时立即清空当前虚拟 Tooltip。 */
  clearOn?: WatchSource<unknown> | WatchSource<unknown>[]
  /** 监听源变化后于下一帧检查触发元素是否已脱离 DOM，已脱离则自动清空。 */
  pruneOn?: WatchSource<unknown> | WatchSource<unknown>[]
  /** 指针首次悬停冷启动延时（毫秒），默认 260ms；同表热切换与键盘聚焦为 0ms。 */
  openDelayMs?: number
  /** 指针移出后的热切换宽限窗口（毫秒），默认 200ms。 */
  warmGraceMs?: number
}

type VirtualTooltipTriggerEvent = Pick<Event, 'currentTarget'> & { type?: string }

/**
 * 管理单例共享虚拟 Tooltip 的意图延时触发、生命周期清理与断连修剪。
 */
export function useVirtualTooltip<TData = string>(options?: UseVirtualTooltipOptions) {
  const active = shallowRef<VirtualTooltipState<TData> | null>(null)
  const openDelayMs = options?.openDelayMs ?? 260
  const warmGraceMs = options?.warmGraceMs ?? 200

  let openTimer: ReturnType<typeof setTimeout> | null = null
  let graceTimer: ReturnType<typeof setTimeout> | null = null
  let warm = false

  const cancelOpenTimer = () => {
    if (openTimer !== null) {
      clearTimeout(openTimer)
      openTimer = null
    }
  }

  const cancelGraceTimer = () => {
    if (graceTimer !== null) {
      clearTimeout(graceTimer)
      graceTimer = null
    }
  }

  const clear = () => {
    cancelOpenTimer()
    cancelGraceTimer()
    warm = false
    active.value = null
  }

  const show = (event: VirtualTooltipTriggerEvent, data: TData) => {
    const trigger = event.currentTarget as HTMLElement | null
    if (!trigger) {
      clear()
      return
    }
    cancelOpenTimer()
    cancelGraceTimer()

    const isPointerHover = event.type === 'mouseenter' || event.type === 'pointerenter'
    if (!isPointerHover || openDelayMs <= 0 || active.value !== null || warm) {
      warm = true
      active.value = { trigger, data }
      return
    }

    const wasConnected = trigger.isConnected
    openTimer = setTimeout(() => {
      openTimer = null
      if (wasConnected && !trigger.isConnected) return
      warm = true
      active.value = { trigger, data }
    }, openDelayMs)
  }

  const hide = (event?: VirtualTooltipTriggerEvent) => {
    cancelOpenTimer()
    if (!event || active.value?.trigger === event.currentTarget) {
      const wasOpen = active.value !== null
      active.value = null
      if (wasOpen && warmGraceMs > 0) {
        cancelGraceTimer()
        warm = true
        graceTimer = setTimeout(() => {
          graceTimer = null
          warm = false
        }, warmGraceMs)
      } else {
        cancelGraceTimer()
        warm = false
      }
    }
  }

  const pruneIfDetached = () => {
    if (!active.value) {
      return
    }
    void nextTick(() => {
      if (active.value && !active.value.trigger.isConnected) {
        clear()
      }
    })
  }

  const watchSources = (
    sources: WatchSource<unknown> | WatchSource<unknown>[] | undefined,
    callback: () => void,
    flush?: 'pre' | 'post' | 'sync',
  ) => {
    if (!sources) {
      return
    }
    if (Array.isArray(sources)) {
      if (sources.length > 0) {
        watch(sources, callback, { flush })
      }
      return
    }
    watch(sources, callback, { flush })
  }

  watchSources(options?.clearOn, clear, 'sync')
  watchSources(options?.pruneOn, pruneIfDetached)

  onDeactivated(clear)
  onBeforeUnmount(clear)

  return {
    active,
    show,
    hide,
    clear,
    pruneIfDetached,
  }
}
