import { nextTick, onActivated, onDeactivated, onUnmounted, watch } from 'vue'
import { usePageStateStore } from '@/stores/pageState'

interface UsePageScrollRestoreOptions {
  /** 页面状态存储键，与页面自身 `getPageState` 使用的键一致。 */
  pageKey: string
  /** 返回需要保存 / 恢复滚动位置的滚动容器。 */
  getScrollContainer: () => HTMLElement | null
  /** 返回页面列表内容是否已就绪；未就绪时延迟至就绪后再恢复滚动位置。 */
  isReady?: () => boolean
}

/**
 * keep-alive 页面离开时保存滚动位置，重新激活时恢复到离开前的位置。
 *
 * 恢复在 `nextTick` 后执行，等待页面内容重新渲染出实际高度；若传入 `isReady`
 * 且激活时尚未就绪（如被 LRU 淘汰重建后仍在首刷加载），先清零共享容器上的
 * 前序滚动偏移并等待 `isReady()` 为 `true` 后再恢复，避免过早赋值被钳位为 0。
 * 首刷未完成即停用时保留已保存位置，不以 0 覆盖。
 */
export function usePageScrollRestore(options: UsePageScrollRestoreOptions) {
  const pageStateStore = usePageStateStore()
  const isReady = options.isReady ?? (() => true)

  let isActive = false
  let pendingRestore = false
  let restoreGeneration = 0
  // KeepAlive 触发 onDeactivated 前会先把页面 DOM 移入离屏存储容器，
  // 此时再调用 closest('.main-content') 会丢失外层滚动容器，需在激活期间缓存引用。
  let activeScrollContainer: HTMLElement | null = null

  const applyScrollTop = (generation: number, targetTop: number) => {
    nextTick(() => {
      if (!isActive || generation !== restoreGeneration) {
        return
      }
      const scrollContainer = options.getScrollContainer()
      if (scrollContainer) {
        activeScrollContainer = scrollContainer
        scrollContainer.scrollTop = targetTop
      }
    })
  }

  const cancelPendingRestore = () => {
    pendingRestore = false
    restoreGeneration += 1
  }

  watch(
    isReady,
    (ready) => {
      if (!ready || !isActive || !pendingRestore) {
        return
      }
      pendingRestore = false
      const generation = ++restoreGeneration
      const targetTop = pageStateStore.getPageState(options.pageKey).scrollTop
      applyScrollTop(generation, targetTop)
    },
    { flush: 'post' },
  )

  onActivated(() => {
    isActive = true
    activeScrollContainer = options.getScrollContainer()
    const generation = ++restoreGeneration
    const targetTop = pageStateStore.getPageState(options.pageKey).scrollTop
    if (targetTop > 0 && !isReady()) {
      pendingRestore = true
      applyScrollTop(generation, 0)
      return
    }
    pendingRestore = false
    applyScrollTop(generation, targetTop)
  })

  onDeactivated(() => {
    const shouldPreservePending = pendingRestore
    isActive = false
    pendingRestore = false
    restoreGeneration += 1
    const scrollContainer = activeScrollContainer ?? options.getScrollContainer()
    activeScrollContainer = null
    if (!shouldPreservePending) {
      pageStateStore.setScrollTop(options.pageKey, scrollContainer?.scrollTop || 0)
    }
  })

  onUnmounted(() => {
    isActive = false
    pendingRestore = false
    restoreGeneration += 1
    activeScrollContainer = null
  })

  return {
    cancelPendingRestore,
  }
}
