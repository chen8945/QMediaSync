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
const ROW_EXIT_MARGIN_PX = 12

export interface UseHomeCardDragOptions {
  isEditing: MaybeRefOrGetter<boolean>
  getFullOrder: () => readonly HomeCardId[]
  getVisibleIds: () => readonly HomeCardId[]
  onReorder: (nextOrder: HomeCardId[]) => void
}

interface CardPosition {
  left: number
  top: number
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

interface FlowRect {
  left: number
  right: number
  top: number
  bottom: number
  width: number
  height: number
}

const parseTranslateOffsets = (el: HTMLElement): { tx: number; ty: number } => {
  if (typeof window === 'undefined' || typeof window.getComputedStyle !== 'function') {
    return { tx: 0, ty: 0 }
  }
  const transform = window.getComputedStyle(el).transform
  if (!transform || transform === 'none') {
    return { tx: 0, ty: 0 }
  }
  const matrixMatch = /^matrix\(([^)]+)\)$/.exec(transform)
  if (matrixMatch?.[1]) {
    const parts = matrixMatch[1].split(',').map((v) => Number.parseFloat(v.trim()))
    if (parts.length === 6 && Number.isFinite(parts[4]) && Number.isFinite(parts[5])) {
      return { tx: parts[4]!, ty: parts[5]! }
    }
  }
  const matrix3dMatch = /^matrix3d\(([^)]+)\)$/.exec(transform)
  if (matrix3dMatch?.[1]) {
    const parts = matrix3dMatch[1].split(',').map((v) => Number.parseFloat(v.trim()))
    if (parts.length === 16 && Number.isFinite(parts[12]) && Number.isFinite(parts[13])) {
      return { tx: parts[12]!, ty: parts[13]! }
    }
  }
  const translateMatch = /^translate3d\(([^,]+),([^,]+),/.exec(transform)
  if (translateMatch?.[1] && translateMatch[2]) {
    const tx = Number.parseFloat(translateMatch[1])
    const ty = Number.parseFloat(translateMatch[2])
    if (Number.isFinite(tx) && Number.isFinite(ty)) {
      return { tx, ty }
    }
  }
  return { tx: 0, ty: 0 }
}

const isSameHorizontalRow = (
  flowTop: number,
  flowBottom: number,
  siblingRect: FlowRect,
): boolean => {
  const overlap = Math.min(flowBottom, siblingRect.bottom) - Math.max(flowTop, siblingRect.top)
  const minHeight = Math.min(flowBottom - flowTop, siblingRect.height)
  return minHeight > 0 && overlap > minHeight * 0.4
}

/**
 * 首页卡片零空闲开销 2D 拖拽与 2D FLIP 排序。
 * 非编辑态及未按下手柄时不注册任何 window 指针监听，拖拽或 FLIP 结束后立即清理内联 transform 与 will-change。
 */
export function useHomeCardDrag(options: UseHomeCardDragOptions) {
  const draggingId = ref<HomeCardId | null>(null)
  const dragOffsetX = ref(0)
  const dragOffsetY = ref(0)

  const cardElements = new Map<HomeCardId, HTMLElement>()
  const flipCleanupMap = new Map<HTMLElement, () => void>()

  let activePointerId: number | null = null
  let anchorClientX = 0
  let anchorClientY = 0
  let lastPointerClientX = 0
  let lastPointerClientY = 0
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
  ): Map<HomeCardId, CardPosition> => {
    const rects = new Map<HomeCardId, CardPosition>()
    for (const id of ids) {
      if (id === excludeId) continue
      const el = cardElements.get(id)
      if (!el) continue
      clearElementFlip(el)
      const rect = el.getBoundingClientRect()
      rects.set(id, { left: rect.left, top: rect.top })
    }
    return rects
  }

  const playFlipAnimations = (firstRects: Map<HomeCardId, CardPosition>) => {
    if (prefersReducedMotion() || firstRects.size === 0) {
      return
    }

    const moving: Array<{ el: HTMLElement; deltaX: number; deltaY: number }> = []
    for (const [id, first] of firstRects.entries()) {
      const el = cardElements.get(id)
      if (!el) continue
      const last = el.getBoundingClientRect()
      const deltaX = first.left - last.left
      const deltaY = first.top - last.top
      if (Math.abs(deltaX) < 1 && Math.abs(deltaY) < 1) continue
      moving.push({ el, deltaX, deltaY })
    }

    if (moving.length === 0) {
      return
    }

    for (const { el, deltaX, deltaY } of moving) {
      el.style.willChange = 'transform'
      el.style.transition = 'none'
      el.style.transform = `translate3d(${deltaX}px, ${deltaY}px, 0)`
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
    window.removeEventListener('blur', endDrag)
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
    dragOffsetX.value = 0
    dragOffsetY.value = 0
    activePointerId = null
    reorderInFlight = false
  }

  const applyDraggedTransform = (el: HTMLElement | undefined, x: number, y: number) => {
    dragOffsetX.value = x
    dragOffsetY.value = y
    if (el) {
      el.style.transform = `translate3d(${x}px, ${y}px, 0)`
      el.style.willChange = 'transform'
    }
  }

  const swapWhileDragging = async (
    cardId: HomeCardId,
    fromVisibleIndex: number,
    toVisibleIndex: number,
  ) => {
    const visibleIds = options.getVisibleIds()
    const draggedEl = cardElements.get(cardId)
    const oldRect = draggedEl ? draggedEl.getBoundingClientRect() : null
    const oldFlowLeft = oldRect ? oldRect.left - dragOffsetX.value : null
    const oldFlowTop = oldRect ? oldRect.top - dragOffsetY.value : null
    const firstRects = captureRects(visibleIds, cardId)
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
      if (
        draggingId.value === cardId &&
        draggedEl &&
        oldFlowLeft !== null &&
        oldFlowTop !== null
      ) {
        const nextRect = draggedEl.getBoundingClientRect()
        const newFlowLeft = nextRect.left - dragOffsetX.value
        const newFlowTop = nextRect.top - dragOffsetY.value
        anchorClientX += newFlowLeft - oldFlowLeft
        anchorClientY += newFlowTop - oldFlowTop
        applyDraggedTransform(
          draggedEl,
          lastPointerClientX - anchorClientX,
          lastPointerClientY - anchorClientY,
        )
      }
      playFlipAnimations(firstRects)
    } finally {
      reorderInFlight = false
    }
  }

  const getSiblingFlowRect = (el: HTMLElement): FlowRect => {
    const rect = el.getBoundingClientRect()
    if (!flipCleanupMap.has(el)) {
      return {
        left: rect.left,
        right: rect.right,
        top: rect.top,
        bottom: rect.bottom,
        width: rect.width,
        height: rect.height,
      }
    }
    const { tx, ty } = parseTranslateOffsets(el)
    return {
      left: rect.left - tx,
      right: rect.right - tx,
      top: rect.top - ty,
      bottom: rect.bottom - ty,
      width: rect.width,
      height: rect.height,
    }
  }

  const handlePointerMove = (event: PointerEvent) => {
    const currentId = draggingId.value
    if (!currentId || event.pointerId !== activePointerId) return
    if (event.pointerType === 'mouse' && event.buttons === 0) {
      endDrag()
      return
    }

    lastPointerClientX = event.clientX
    lastPointerClientY = event.clientY
    const draggedEl = cardElements.get(currentId)
    applyDraggedTransform(draggedEl, event.clientX - anchorClientX, event.clientY - anchorClientY)

    if (reorderInFlight || !draggedEl) return

    const visibleIds = options.getVisibleIds()
    const currentIndex = visibleIds.indexOf(currentId)
    if (currentIndex === -1) return

    const draggedRect = draggedEl.getBoundingClientRect()
    const draggedCenterX = draggedRect.left + draggedRect.width / 2
    const draggedCenterY = draggedRect.top + draggedRect.height / 2
    const flowTop = draggedRect.top - dragOffsetY.value
    const flowBottom = draggedRect.bottom - dragOffsetY.value

    if (currentIndex > 0) {
      const prevId = visibleIds[currentIndex - 1]
      const prevEl = prevId ? cardElements.get(prevId) : undefined
      if (prevEl) {
        const prevRect = getSiblingFlowRect(prevEl)
        const sameRow = isSameHorizontalRow(flowTop, flowBottom, prevRect)
        const rowTop = Math.min(flowTop, prevRect.top)
        const rowBottom = Math.max(flowBottom, prevRect.bottom)
        const withinRowBand =
          draggedCenterY >= rowTop - ROW_EXIT_MARGIN_PX &&
          draggedCenterY <= rowBottom + ROW_EXIT_MARGIN_PX
        const shouldSwapPrev = sameRow
          ? (withinRowBand && draggedCenterX < prevRect.left + prevRect.width / 2) ||
            (dragOffsetY.value < -ROW_EXIT_MARGIN_PX &&
              draggedCenterY < rowTop - ROW_EXIT_MARGIN_PX)
          : draggedCenterY < prevRect.top + prevRect.height / 2
        if (shouldSwapPrev) {
          void swapWhileDragging(currentId, currentIndex, currentIndex - 1)
          return
        }
      }
    }

    if (currentIndex < visibleIds.length - 1) {
      const nextId = visibleIds[currentIndex + 1]
      const nextEl = nextId ? cardElements.get(nextId) : undefined
      if (nextEl) {
        const nextRect = getSiblingFlowRect(nextEl)
        const sameRow = isSameHorizontalRow(flowTop, flowBottom, nextRect)
        const rowTop = Math.min(flowTop, nextRect.top)
        const rowBottom = Math.max(flowBottom, nextRect.bottom)
        const withinRowBand =
          draggedCenterY >= rowTop - ROW_EXIT_MARGIN_PX &&
          draggedCenterY <= rowBottom + ROW_EXIT_MARGIN_PX
        const shouldSwapNext = sameRow
          ? (withinRowBand && draggedCenterX > nextRect.left + nextRect.width / 2) ||
            (dragOffsetY.value > ROW_EXIT_MARGIN_PX &&
              draggedCenterY > rowBottom + ROW_EXIT_MARGIN_PX)
          : draggedCenterY > nextRect.top + nextRect.height / 2
        if (shouldSwapNext) {
          void swapWhileDragging(currentId, currentIndex, currentIndex + 1)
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
    dragOffsetX.value = 0
    dragOffsetY.value = 0
    activePointerId = event.pointerId
    anchorClientX = event.clientX
    anchorClientY = event.clientY
    lastPointerClientX = event.clientX
    lastPointerClientY = event.clientY

    if (typeof window !== 'undefined') {
      window.addEventListener('pointermove', handlePointerMove, { passive: true })
      window.addEventListener('pointerup', handlePointerEnd)
      window.addEventListener('pointercancel', handlePointerEnd)
      window.addEventListener('blur', endDrag)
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

    const firstRects = captureRects(visibleIds)
    const nextOrder = reorderHomeCardsByVisibleIndex(
      options.getFullOrder(),
      visibleIds,
      fromIndex,
      toIndex,
    )
    options.onReorder(nextOrder)
    await nextTick()
    playFlipAnimations(firstRects)
  }

  const getDragCardStyle = (cardId: HomeCardId): Record<string, string> | undefined => {
    if (draggingId.value !== cardId) return undefined
    return {
      transform: `translate3d(${dragOffsetX.value}px, ${dragOffsetY.value}px, 0)`,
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
