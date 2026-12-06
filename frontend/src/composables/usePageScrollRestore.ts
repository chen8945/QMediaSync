import {
  computed,
  nextTick,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  watch,
  type Ref,
} from 'vue'
import { usePageStateStore } from '@/stores/pageState'

interface UsePageScrollRestoreOptions {
  /** 页面状态存储键，与页面自身 `getPageState` 使用的键一致。 */
  pageKey: string
  /** 返回需要保存 / 恢复滚动位置的滚动容器，或直接传入容器 / 页面根元素 Ref。 */
  getScrollContainer: (() => HTMLElement | null) | Readonly<Ref<HTMLElement | null>>
  /** 返回页面列表内容是否已就绪；未就绪时延迟至就绪后再恢复滚动位置。 */
  isReady?: () => boolean
  /** 返回不存放在 `pageState` 内的本地视图上下文键（如合并视图开关），变化时取消挂起恢复并归零 `scrollTop`。 */
  getExtraContextKey?: () => string
}

/**
 * keep-alive 页面离开时保存滚动位置，重新激活时恢复到离开前的位置。
 *
 * 恢复在 `nextTick` 后执行，等待页面内容重新渲染出实际高度；若传入 `isReady`
 * 且激活时尚未就绪（如被 LRU 淘汰重建后仍在首刷加载），先清零共享容器上的
 * 前序滚动偏移并等待 `isReady()` 为 `true` 后再恢复，避免过早赋值被钳位为 0。
 * 挂起期间仅在当前滚动容器上监听被动 `wheel` / `touchmove` 手势让位，并在分页、
 * 筛选、目录或额外视图上下文切换时自动取消挂起恢复、将 store 中 `scrollTop` 归零。
 * 首刷未完成即停用时保留已保存位置，不以 0 覆盖。
 */
export function usePageScrollRestore(options: UsePageScrollRestoreOptions) {
  const pageStateStore = usePageStateStore()
  const isReady = options.isReady ?? (() => true)

  let isActive = false
  let isUnmounting = false
  const activeRef = ref(false)
  let pendingRestore = false
  let restoreGeneration = 0
  // KeepAlive 触发 onDeactivated 前会先把页面 DOM 移入离屏存储容器，
  // 此时再调用 closest('.main-content') 会丢失外层滚动容器，需在激活期间缓存引用。
  let activeScrollContainer: HTMLElement | null = null
  let gestureTarget: HTMLElement | null = null

  const resolveScrollContainer = (): HTMLElement | null => {
    const source = options.getScrollContainer
    if (typeof source === 'function') {
      return source()
    }
    const element = source.value
    return element?.closest<HTMLElement>('.main-content') ?? element ?? null
  }

  const unbindGestureListeners = () => {
    if (!gestureTarget) {
      return
    }
    gestureTarget.removeEventListener('wheel', handleUserScrollGesture)
    gestureTarget.removeEventListener('touchmove', handleUserScrollGesture)
    gestureTarget = null
  }

  const cancelPendingRestore = () => {
    pendingRestore = false
    restoreGeneration += 1
    unbindGestureListeners()
  }

  function handleUserScrollGesture() {
    cancelPendingRestore()
  }

  const bindGestureListeners = (container: HTMLElement | null) => {
    if (gestureTarget === container) {
      return
    }
    unbindGestureListeners()
    if (!container) {
      return
    }
    gestureTarget = container
    // 绝不监听原生 scroll 事件，避免容器高度钳位或骨架塌陷误取消挂起恢复。
    container.addEventListener('wheel', handleUserScrollGesture, { passive: true })
    container.addEventListener('touchmove', handleUserScrollGesture, { passive: true })
  }

  const applyScrollTop = (generation: number, targetTop: number) => {
    nextTick(() => {
      if (!isActive || generation !== restoreGeneration) {
        return
      }
      const scrollContainer = resolveScrollContainer()
      if (scrollContainer) {
        activeScrollContainer = scrollContainer
        if (pendingRestore && gestureTarget !== scrollContainer) {
          bindGestureListeners(scrollContainer)
        }
        scrollContainer.scrollTop = targetTop
      }
      if (!pendingRestore) {
        unbindGestureListeners()
      }
    })
  }

  // 仅追踪决定页面内容上下文的字段，明确排除 scrollTop 与 expandedRowKeys。
  const contextKey = computed(() => {
    if (!activeRef.value) {
      return null
    }
    const state = pageStateStore.peekPageState(options.pageKey)
    if (!state) {
      return null
    }
    const sortedFilters = Object.entries(state.filters).sort(([a], [b]) =>
      a < b ? -1 : a > b ? 1 : 0,
    )
    const fileManager = state.fileManager
      ? {
          selectedAccountId: state.fileManager.selectedAccountId,
          pathItems: state.fileManager.pathItems.map((item) => ({
            id: item.id,
            path: item.path,
          })),
        }
      : null
    return JSON.stringify({
      currentPage: state.currentPage,
      pageSize: state.pageSize,
      filters: sortedFilters,
      fileManager,
      extra: options.getExtraContextKey?.() ?? '',
    })
  })

  watch(
    contextKey,
    (nextKey, prevKey) => {
      if (!isActive || prevKey === null) {
        return
      }
      if (nextKey === null) {
        cancelPendingRestore()
        return
      }
      if (nextKey !== prevKey) {
        cancelPendingRestore()
        pageStateStore.setScrollTop(options.pageKey, 0)
      }
    },
    { flush: 'sync' },
  )

  watch(
    isReady,
    (ready) => {
      if (!ready || !isActive || !pendingRestore) {
        return
      }
      pendingRestore = false
      const generation = ++restoreGeneration
      const targetTop = pageStateStore.peekPageState(options.pageKey)?.scrollTop ?? 0
      applyScrollTop(generation, targetTop)
    },
    { flush: 'post' },
  )

  watch(
    resolveScrollContainer,
    (container) => {
      if (!isActive) {
        return
      }
      if (!container) {
        unbindGestureListeners()
        return
      }
      activeScrollContainer = container
      if (pendingRestore) {
        bindGestureListeners(container)
      }
    },
    { flush: 'post' },
  )

  const activateScrollRestore = (forceIfContainerChanged = false) => {
    const nextContainer = resolveScrollContainer()
    if (isActive && (!forceIfContainerChanged || activeScrollContainer === nextContainer)) {
      return
    }
    isUnmounting = false
    isActive = true
    activeRef.value = true
    unbindGestureListeners()
    activeScrollContainer = nextContainer
    const generation = ++restoreGeneration
    const targetTop = pageStateStore.peekPageState(options.pageKey)?.scrollTop ?? 0
    if (targetTop > 0 && !isReady()) {
      pendingRestore = true
      if (activeScrollContainer) {
        activeScrollContainer.scrollTop = 0
      }
      bindGestureListeners(activeScrollContainer)
      applyScrollTop(generation, 0)
      return
    }
    pendingRestore = false
    applyScrollTop(generation, targetTop)
  }

  onMounted(() => activateScrollRestore(false))
  onActivated(() => activateScrollRestore(true))

  onBeforeUnmount(() => {
    isUnmounting = true
  })

  onDeactivated(() => {
    const shouldPreservePending = pendingRestore
    isActive = false
    activeRef.value = false
    pendingRestore = false
    restoreGeneration += 1
    unbindGestureListeners()
    const scrollContainer = activeScrollContainer ?? resolveScrollContainer()
    activeScrollContainer = null
    if (!shouldPreservePending && !isUnmounting && pageStateStore.peekPageState(options.pageKey)) {
      pageStateStore.setScrollTop(options.pageKey, scrollContainer?.scrollTop || 0)
    }
  })

  onUnmounted(() => {
    isActive = false
    activeRef.value = false
    pendingRestore = false
    restoreGeneration += 1
    unbindGestureListeners()
    activeScrollContainer = null
  })

  return {
    cancelPendingRestore,
  }
}
