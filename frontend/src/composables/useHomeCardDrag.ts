import {
  nextTick,
  onBeforeUnmount,
  ref,
  toValue,
  watch,
  type ComponentPublicInstance,
  type MaybeRefOrGetter,
} from 'vue'
import { reorderHomeCardsByVisibleIndex, type HomeCardId } from '@/utils/homeLayoutPrefs'

const FLIP_DURATION_MS = 180
const FLIP_EASING = 'cubic-bezier(0.22, 1, 0.36, 1)'
const FLIP_CLEANUP_FALLBACK_MS = 240

export interface UseHomeCardDragOptions {
  isEditing: MaybeRefOrGetter<boolean>
  getFullOrder: () => readonly HomeCardId[]
  getVisibleIds: () => readonly HomeCardId[]
  onReorder: (nextOrder: HomeCardId[]) => void
}

const prefersReducedMotion = (): boolean => {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
    return false
  }
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

const resolveHtmlElement = (
  target: Element | ComponentPublicInstance | null,
): HTMLElement | null => {
  if (!target) return null
  if (target instanceof HTMLElement) return target
  if ('$el' in target && target.$el instanceof HTMLElement) {
    return target.$el
  }
  return null
}

/**
 * 首页卡片零空闲开销拖拽与 FLIP 排序。
 * 非编辑态及未按下手柄时不注册任何 window 指针监听，拖拽或 FLIP 结束后立即清理内联 transform 与 will-change。
 */
export function useHomeCardDrag(options: UseHomeCardDragOptions) {
  const draggingId = ref<HomeCardId | null>(null)
  const dragOffsetY = ref(0)

  const cardElements = new Map<HomeCardId, HTMLElement>()
  const flipCleanupMap = new Map<HTMLElement, () => void>()

  let activePointerId: number | null = null
  let anchorClientY = 0
  let listenersBound = false
  let reorderInFlight = false

  const clearElementFlip = (el: HTMLElement) => {
    const cleanup = flipCleanupMap.get(el)
    if (cleanup) {
      cleanup()
      flipCleanupMap.delete(el)
    }
  }

  const clearAllFlipAnimations = () => {
    for (const cleanup of flipCleanupMap.values()) {
      cleanup()
    }
    flipCleanupMap.clear()
  }

  const setCardElement = (cardId: HomeCardId, target: Element | ComponentPublicInstance | null) => {
    const el = resolveHtmlElement(target)
    if (el) {
      cardElements.set(cardId, el)
      return
    }
    const previous = cardElements.get(cardId)
    if (previous) {
      clearElementFlip(previous)
      cardElements.delete(cardId)
    }
  }

  const captureRects = (
    ids: readonly HomeCardId[],
    excludeId?: HomeCardId | null,
  ): Map<HomeCardId, number> => {
    const tops = new Map<HomeCardId, number>()
    for (const id of ids) {
      if (id === excludeId) continue
      const el = cardElements.get(id)
      if (!el) continue
      clearElementFlip(el)
      tops.set(id, el.getBoundingClientRect().top)
    }
    return tops
  }

  const playFlipAnimations = (firstTops: Map<HomeCardId, number>) => {
    if (prefersReducedMotion() || firstTops.size === 0) {
      return
    }

    const moving: Array<{ el: HTMLElement; deltaY: number }> = []
    for (const [id, firstTop] of firstTops.entries()) {
      const el = cardElements.get(id)
      if (!el) continue
      const lastTop = el.getBoundingClientRect().top
      const deltaY = firstTop - lastTop
      if (Math.abs(deltaY) < 1) continue
      moving.push({ el, deltaY })
    }

    if (moving.length === 0) {
      return
    }

    for (const { el, deltaY } of moving) {
      el.style.willChange = 'transform'
      el.style.transition = 'none'
      el.style.transform = `translate3d(0, ${deltaY}px, 0)`
    }

    // 读取一次布局确保初始偏移生效，再切入目标过渡。
    void moving[0]?.el.getBoundingClientRect()

    for (const { el } of moving) {
      const finish = () => {
        el.removeEventListener('transitionend', onTransitionEnd)
        clearTimeout(fallbackTimer)
        el.style.transition = ''
        el.style.transform = ''
        el.style.willChange = ''
        flipCleanupMap.delete(el)
      }
      const onTransitionEnd = (event: TransitionEvent) => {
        if (event.target === el && event.propertyName === 'transform') {
          finish()
        }
      }
      const fallbackTimer = setTimeout(finish, FLIP_CLEANUP_FALLBACK_MS)
      el.addEventListener('transitionend', onTransitionEnd)
      flipCleanupMap.set(el, finish)
      el.style.transition = `transform ${FLIP_DURATION_MS}ms ${FLIP_EASING}`
      el.style.transform = 'translate3d(0, 0, 0)'
    }
  }

  const unbindWindowListeners = () => {
    if (!listenersBound || typeof window === 'undefined') return
    window.removeEventListener('pointermove', handlePointerMove)
    window.removeEventListener('pointerup', handlePointerEnd)
    window.removeEventListener('pointercancel', handlePointerEnd)
    listenersBound = false
  }

  const endDrag = () => {
    unbindWindowListeners()
    const currentId = draggingId.value
    if (currentId) {
      const el = cardElements.get(currentId)
      if (el) {
        el.style.transform = ''
        el.style.willChange = ''
      }
    }
    draggingId.value = null
    dragOffsetY.value = 0
    activePointerId = null
    reorderInFlight = false
  }

  const swapWhileDragging = async (
    cardId: HomeCardId,
    fromVisibleIndex: number,
    toVisibleIndex: number,
    pointerClientY: number,
  ) => {
    const visibleIds = options.getVisibleIds()
    const draggedEl = cardElements.get(cardId)
    const oldFlowTop = draggedEl ? draggedEl.getBoundingClientRect().top - dragOffsetY.value : null
    const firstTops = captureRects(visibleIds, cardId)
    const nextOrder = reorderHomeCardsByVisibleIndex(
      options.getFullOrder(),
      visibleIds,
      fromVisibleIndex,
      toVisibleIndex,
    )

    reorderInFlight = true
    try {
      options.onReorder(nextOrder)
      await nextTick()
      if (draggingId.value === cardId && draggedEl && oldFlowTop !== null) {
        const newFlowTop = draggedEl.getBoundingClientRect().top - dragOffsetY.value
        anchorClientY += newFlowTop - oldFlowTop
        dragOffsetY.value = pointerClientY - anchorClientY
      }
      playFlipAnimations(firstTops)
    } finally {
      reorderInFlight = false
    }
  }

  const handlePointerMove = (event: PointerEvent) => {
    const currentId = draggingId.value
    if (!currentId || event.pointerId !== activePointerId) return

    const nextOffset = event.clientY - anchorClientY
    dragOffsetY.value = nextOffset

    if (reorderInFlight) return

    const visibleIds = options.getVisibleIds()
    const currentIndex = visibleIds.indexOf(currentId)
    const draggedEl = cardElements.get(currentId)
    if (currentIndex === -1 || !draggedEl) return

    const draggedRect = draggedEl.getBoundingClientRect()
    const draggedCenterY = draggedRect.top + draggedRect.height / 2

    if (currentIndex > 0) {
      const prevId = visibleIds[currentIndex - 1]
      const prevEl = prevId ? cardElements.get(prevId) : undefined
      if (prevEl) {
        const prevRect = prevEl.getBoundingClientRect()
        if (draggedCenterY < prevRect.top + prevRect.height / 2) {
          void swapWhileDragging(currentId, currentIndex, currentIndex - 1, event.clientY)
          return
        }
      }
    }

    if (currentIndex < visibleIds.length - 1) {
      const nextId = visibleIds[currentIndex + 1]
      const nextEl = nextId ? cardElements.get(nextId) : undefined
      if (nextEl) {
        const nextRect = nextEl.getBoundingClientRect()
        if (draggedCenterY > nextRect.top + nextRect.height / 2) {
          void swapWhileDragging(currentId, currentIndex, currentIndex + 1, event.clientY)
        }
      }
    }
  }

  const handlePointerEnd = (event: PointerEvent) => {
    if (activePointerId !== null && event.pointerId !== activePointerId) return
    endDrag()
  }

  const onHandlePointerDown = (cardId: HomeCardId, event: PointerEvent) => {
    if (!toValue(options.isEditing)) return
    if (event.pointerType === 'mouse' && event.button !== 0) return

    event.preventDefault()
    endDrag()
    clearAllFlipAnimations()

    draggingId.value = cardId
    dragOffsetY.value = 0
    activePointerId = event.pointerId
    anchorClientY = event.clientY

    if (typeof window !== 'undefined') {
      window.addEventListener('pointermove', handlePointerMove, { passive: true })
      window.addEventListener('pointerup', handlePointerEnd)
      window.addEventListener('pointercancel', handlePointerEnd)
      listenersBound = true
    }
  }

  const moveCard = async (cardId: HomeCardId, direction: -1 | 1) => {
    if (!toValue(options.isEditing)) return
    const visibleIds = options.getVisibleIds()
    const fromIndex = visibleIds.indexOf(cardId)
    const toIndex = fromIndex + direction
    if (fromIndex === -1 || toIndex < 0 || toIndex >= visibleIds.length) {
      return
    }

    const firstTops = captureRects(visibleIds)
    const nextOrder = reorderHomeCardsByVisibleIndex(
      options.getFullOrder(),
      visibleIds,
      fromIndex,
      toIndex,
    )
    options.onReorder(nextOrder)
    await nextTick()
    playFlipAnimations(firstTops)
  }

  const getDragCardStyle = (cardId: HomeCardId): Record<string, string> | undefined => {
    if (draggingId.value !== cardId) return undefined
    return {
      transform: `translate3d(0, ${dragOffsetY.value}px, 0)`,
      willChange: 'transform',
    }
  }

  watch(
    () => toValue(options.isEditing),
    (editing) => {
      if (!editing) {
        endDrag()
        clearAllFlipAnimations()
      }
    },
  )

  onBeforeUnmount(() => {
    endDrag()
    clearAllFlipAnimations()
    cardElements.clear()
  })

  return {
    draggingId,
    setCardElement,
    onHandlePointerDown,
    moveCard,
    getDragCardStyle,
  }
}
