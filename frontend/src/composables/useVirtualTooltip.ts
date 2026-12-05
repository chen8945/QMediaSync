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
}

/**
 * 管理单例共享虚拟 Tooltip 的触发引用、生命周期清理与断连修剪。
 */
export function useVirtualTooltip<TData = string>(options?: UseVirtualTooltipOptions) {
  const active = shallowRef<VirtualTooltipState<TData> | null>(null)

  const clear = () => {
    active.value = null
  }

  const show = (event: Pick<Event, 'currentTarget'>, data: TData) => {
    const trigger = event.currentTarget as HTMLElement | null
    if (!trigger) {
      clear()
      return
    }
    active.value = { trigger, data }
  }

  const hide = (event?: Pick<Event, 'currentTarget'>) => {
    if (!event || active.value?.trigger === event.currentTarget) {
      clear()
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
