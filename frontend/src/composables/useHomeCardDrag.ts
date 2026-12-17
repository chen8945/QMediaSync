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
const HIT_INSET_MAX_PX = 14
const HIT_INSET_RATIO = 0.1
const REVERSE_SWAP_THRESHOLD_PX = 24
const EDGE_SCROLL_ZONE_PX = 64
const EDGE_SCROLL_MAX_STEP_PX = 14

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

interface FlowRect {
  left: number
  right: number
  top: number
  bottom: number
  width: number
  height: number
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

const isPointInRect = (x: number, y: number, rect: FlowRect, inset = 0): boolean => {
  const mx = Math.min(inset, rect.width * HIT_INSET_RATIO)
  const my = Math.min(inset, rect.height * HIT_INSET_RATIO)
  return x >= rect.left + mx && x <= rect.right - mx && y >= rect.top + my && y <= rect.bottom - my
}

/**
 * 首页 Dense Bento 零空闲开销全向 2D 拖拽与 2D FLIP 排序。
 * 支持任意 2D 方向跨列/跨行拖拽命中目标卡片，命中检测基于扣除 FLIP 过渡后的真实文档流坐标，
 * 非编辑态及未按下手柄时不注册任何 window 指针监听，拖拽或 FLIP 结束后立即清理内联样式。
 */
export function useHomeCardDrag(options: UseHomeCardDragOptions) {
  const draggingId = ref<HomeCardId | null>(null)

  const cardElements = new Map<HomeCardId, HTMLElement>()
  const flipCleanupMap = new Map<HTMLElement, () => void>()

  let activePointerId: number | null = null
  let dragOffsetX = 0
  let dragOffsetY = 0
  let anchorClientX = 0
  let anchorClientY = 0
  let lastPointerClientX = 0
  let lastPointerClientY = 0
  let lastSwapClientX = 0
  let lastSwapClientY = 0
  let lastSwappedTargetId: HomeCardId | null = null
  let listenersBound = false
  let reorderInFlight = false
  let capturedHandleEl: HTMLElement | null = null
  let edgeScrollRafId: number | null = null
  let scrollContainerEl: HTMLElement | null = null

  const stopEdgeScroll = () => {
    if (edgeScrollRafId !== null && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(edgeScrollRafId)
    }
    edgeScrollRafId = null
  }

  const resolveScrollContainer = (el: HTMLElement | undefined): HTMLElement | null => {
    let node = el?.parentElement ?? null
    while (node && node !== document.body && node !== document.documentElement) {
      const style = window.getComputedStyle(node)
      if (/(auto|scroll)/.test(style.overflowY) && node.scrollHeight > node.clientHeight + 2) {
        return node
      }
      node = node.parentElement
    }
    return null
  }

  const computeEdgeScrollDelta = (): number => {
    if (typeof window === 'undefined') return 0
    const container = scrollContainerEl
    const rect = container
      ? container.getBoundingClientRect()
      : { top: 0, bottom: window.innerHeight }
    const distTop = lastPointerClientY - rect.top
    const distBottom = rect.bottom - lastPointerClientY
    if (distTop < EDGE_SCROLL_ZONE_PX && distTop >= -40) {
      const ratio = Math.min(1, Math.max(0, (EDGE_SCROLL_ZONE_PX - distTop) / EDGE_SCROLL_ZONE_PX))
      return -Math.ceil(ratio * EDGE_SCROLL_MAX_STEP_PX)
    }
    if (distBottom < EDGE_SCROLL_ZONE_PX && distBottom >= -40) {
      const ratio = Math.min(
        1,
        Math.max(0, (EDGE_SCROLL_ZONE_PX - distBottom) / EDGE_SCROLL_ZONE_PX),
      )
      return Math.ceil(ratio * EDGE_SCROLL_MAX_STEP_PX)
    }
    return 0
  }

  const runEdgeScrollFrame = () => {
    edgeScrollRafId = null
    const currentId = draggingId.value
    if (!currentId) return
    const delta = computeEdgeScrollDelta()
    if (delta === 0) return

    const container = scrollContainerEl
    const before = container ? container.scrollTop : window.scrollY
    if (container) {
      container.scrollTop += delta
    } else {
      window.scrollBy(0, delta)
    }
    const after = container ? container.scrollTop : window.scrollY
    const scrolled = after - before
    if (scrolled !== 0) {
      anchorClientY -= scrolled
      const draggedEl = cardElements.get(currentId)
      applyDraggedTransform(
        draggedEl,
        lastPointerClientX - anchorClientX,
        lastPointerClientY - anchorClientY,
      )
    }
    if (typeof requestAnimationFrame === 'function') {
      edgeScrollRafId = requestAnimationFrame(runEdgeScrollFrame)
    }
  }

  const syncEdgeScroll = () => {
    if (typeof requestAnimationFrame !== 'function') return
    if (computeEdgeScrollDelta() !== 0) {
      if (edgeScrollRafId === null) {
        edgeScrollRafId = requestAnimationFrame(runEdgeScrollFrame)
      }
    } else {
      stopEdgeScroll()
    }
  }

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
      if (rect.width <= 0 && rect.height <= 0) continue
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
      if (last.width <= 0 && last.height <= 0) continue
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
    if (capturedHandleEl) {
      capturedHandleEl.removeEventListener('lostpointercapture', endDrag)
      if (
        activePointerId !== null &&
        typeof capturedHandleEl.releasePointerCapture === 'function'
      ) {
        try {
          if (capturedHandleEl.hasPointerCapture?.(activePointerId)) {
            capturedHandleEl.releasePointerCapture(activePointerId)
          }
        } catch {
          // 忽略已释放或不支持 pointer capture 的环境
        }
      }
      capturedHandleEl = null
    }
    if (!listenersBound || typeof window === 'undefined') return
    window.removeEventListener('pointermove', handlePointerMove)
    window.removeEventListener('pointerup', handlePointerEnd)
    window.removeEventListener('pointercancel', handlePointerEnd)
    window.removeEventListener('blur', endDrag)
    listenersBound = false
  }

  const endDrag = () => {
    stopEdgeScroll()
    unbindWindowListeners()
    scrollContainerEl = null
    const currentId = draggingId.value
    if (currentId) {
      const el = cardElements.get(currentId)
      if (el) {
        el.style.transform = ''
        el.style.willChange = ''
      }
    }
    draggingId.value = null
    dragOffsetX = 0
    dragOffsetY = 0
    activePointerId = null
    lastSwappedTargetId = null
    reorderInFlight = false
  }

  const applyDraggedTransform = (el: HTMLElement | undefined, x: number, y: number) => {
    dragOffsetX = x
    dragOffsetY = y
    if (el) {
      el.style.transform = `translate3d(${x}px, ${y}px, 0)`
      el.style.willChange = 'transform'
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

  const swapWhileDragging = async (
    cardId: HomeCardId,
    targetId: HomeCardId,
    fromVisibleIndex: number,
    toVisibleIndex: number,
  ) => {
    const visibleIds = options.getVisibleIds()
    const draggedEl = cardElements.get(cardId)
    const oldRect = draggedEl ? draggedEl.getBoundingClientRect() : null
    const oldFlowLeft = oldRect ? oldRect.left - dragOffsetX : null
    const oldFlowTop = oldRect ? oldRect.top - dragOffsetY : null
    const firstRects = captureRects(visibleIds, cardId)
    const nextOrder = reorderHomeCardsByVisibleIndex(
      options.getFullOrder(),
      visibleIds,
      fromVisibleIndex,
      toVisibleIndex,
    )

    lastSwappedTargetId = targetId
    lastSwapClientX = lastPointerClientX
    lastSwapClientY = lastPointerClientY
    reorderInFlight = true
    try {
      options.onReorder(nextOrder)
      await nextTick()
      if (draggingId.value === cardId && draggedEl && oldFlowLeft !== null && oldFlowTop !== null) {
        const nextRect = draggedEl.getBoundingClientRect()
        const newFlowLeft = nextRect.left - dragOffsetX
        const newFlowTop = nextRect.top - dragOffsetY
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
    syncEdgeScroll()

    if (reorderInFlight || !draggedEl) return

    const visibleIds = options.getVisibleIds()
    const currentIndex = visibleIds.indexOf(currentId)
    if (currentIndex === -1) return

    if (lastSwappedTargetId) {
      const guardedEl = cardElements.get(lastSwappedTargetId)
      if (!guardedEl) {
        lastSwappedTargetId = null
      } else {
        const guardedRect = getSiblingFlowRect(guardedEl)
        if (!isPointInRect(event.clientX, event.clientY, guardedRect, 0)) {
          lastSwappedTargetId = null
        } else {
          const draggedRect = draggedEl.getBoundingClientRect()
          const draggedFlowCenterX = draggedRect.left - dragOffsetX + draggedRect.width / 2
          const draggedFlowCenterY = draggedRect.top - dragOffsetY + draggedRect.height / 2
          const guardCenterX = guardedRect.left + guardedRect.width / 2
          const guardCenterY = guardedRect.top + guardedRect.height / 2
          const relX = draggedFlowCenterX - guardCenterX
          const relY = draggedFlowCenterY - guardCenterY
          const reversedPastThreshold =
            Math.abs(relX) >= Math.abs(relY)
              ? relX > 0
                ? event.clientX <
                  Math.min(guardCenterX, lastSwapClientX) - REVERSE_SWAP_THRESHOLD_PX
                : event.clientX >
                  Math.max(guardCenterX, lastSwapClientX) + REVERSE_SWAP_THRESHOLD_PX
              : relY > 0
                ? event.clientY <
                  Math.min(guardCenterY, lastSwapClientY) - REVERSE_SWAP_THRESHOLD_PX
                : event.clientY >
                  Math.max(guardCenterY, lastSwapClientY) + REVERSE_SWAP_THRESHOLD_PX
          if (reversedPastThreshold) {
            lastSwappedTargetId = null
          }
        }
      }
    }

    // 按真实文档流矩形命中指针落点，天然支持 Dense Bento 中任意方向跨列/跨行自由换位。
    for (let targetIndex = 0; targetIndex < visibleIds.length; targetIndex++) {
      const targetId = visibleIds[targetIndex]
      if (!targetId || targetId === currentId || targetId === lastSwappedTargetId) continue
      const targetEl = cardElements.get(targetId)
      if (!targetEl) continue
      const targetRect = getSiblingFlowRect(targetEl)
      if (targetRect.width <= 0 || targetRect.height <= 0) continue
      if (isPointInRect(event.clientX, event.clientY, targetRect, HIT_INSET_MAX_PX)) {
        void swapWhileDragging(currentId, targetId, currentIndex, targetIndex)
        return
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
    dragOffsetX = 0
    dragOffsetY = 0
    activePointerId = event.pointerId
    anchorClientX = event.clientX
    anchorClientY = event.clientY
    lastPointerClientX = event.clientX
    lastPointerClientY = event.clientY
    lastSwappedTargetId = null
    scrollContainerEl =
      typeof window !== 'undefined' ? resolveScrollContainer(cardElements.get(cardId)) : null

    const handleEl = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
    if (handleEl && typeof handleEl.setPointerCapture === 'function') {
      try {
        handleEl.setPointerCapture(event.pointerId)
        handleEl.addEventListener('lostpointercapture', endDrag)
        capturedHandleEl = handleEl
      } catch {
        // 忽略合成指针事件或不支持捕获的浏览器
      }
    }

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
  }
}
