import { nextTick, onBeforeUnmount, watch } from 'vue'
import { useRoute, useRouter, type RouteLocationNormalizedLoaded, type Router } from 'vue-router'

export const SETTING_HIGHLIGHT_CLASS = 'qms-setting-highlight'
export const SETTING_HIGHLIGHT_DURATION_MS = 2600
export const SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS = 500
const SETTING_LOOKUP_TIMEOUT_MS = 2600
const SETTING_COLLAPSE_SETTLE_TIMEOUT_MS = 380
const SETTING_INTERSECTION_FALLBACK_MS = 700
const SETTING_LAYOUT_RECHECK_DELAY_MS = 260
const SETTING_MUTATION_FALLBACK_INTERVAL_MS = 100

const FOCUSABLE_CONTROL_SELECTOR = [
  'input:not([type="hidden"]):not(:disabled)',
  'textarea:not(:disabled)',
  'select:not(:disabled)',
  'button:not(:disabled)',
  '[role="switch"]:not([aria-disabled="true"])',
  '[role="radio"]:not([aria-disabled="true"])',
  '[tabindex]:not([tabindex="-1"])',
].join(', ')

export interface SettingFocusHandle {
  cancel: () => void
  done: Promise<boolean>
}

interface ActiveSettingFocusState {
  generation: number
  lookupObserver: MutationObserver | null
  lookupRafId: number | null
  lookupRafTimer: ReturnType<typeof setTimeout> | null
  lookupTimeoutTimer: ReturnType<typeof setTimeout> | null
  lookupFallbackIntervalTimer: ReturnType<typeof setInterval> | null
  collapseTransitionEl: HTMLElement | null
  collapseTransitionEndHandler: ((event: TransitionEvent) => void) | null
  collapseTransitionTimer: ReturnType<typeof setTimeout> | null
  settleRafIds: number[]
  intersectionObserver: IntersectionObserver | null
  intersectionFallbackTimer: ReturnType<typeof setTimeout> | null
  layoutRecheckTimer: ReturnType<typeof setTimeout> | null
  highlightTimer: ReturnType<typeof setTimeout> | null
  highlightedEl: HTMLElement | null
  highlightedAnimationEndHandler: ((event: AnimationEvent) => void) | null
  tempTabIndexEl: HTMLElement | null
  tempBlurHandler: (() => void) | null
}

const activeState: ActiveSettingFocusState = {
  generation: 0,
  lookupObserver: null,
  lookupRafId: null,
  lookupRafTimer: null,
  lookupTimeoutTimer: null,
  lookupFallbackIntervalTimer: null,
  collapseTransitionEl: null,
  collapseTransitionEndHandler: null,
  collapseTransitionTimer: null,
  settleRafIds: [],
  intersectionObserver: null,
  intersectionFallbackTimer: null,
  layoutRecheckTimer: null,
  highlightTimer: null,
  highlightedEl: null,
  highlightedAnimationEndHandler: null,
  tempTabIndexEl: null,
  tempBlurHandler: null,
}

const clearTempTabIndex = () => {
  if (activeState.tempTabIndexEl) {
    if (activeState.tempBlurHandler) {
      activeState.tempTabIndexEl.removeEventListener('blur', activeState.tempBlurHandler)
    }
    activeState.tempTabIndexEl.removeAttribute('tabindex')
  }
  activeState.tempTabIndexEl = null
  activeState.tempBlurHandler = null
}

const clearLookupSchedulers = () => {
  if (activeState.lookupObserver) {
    activeState.lookupObserver.disconnect()
    activeState.lookupObserver = null
  }
  if (activeState.lookupRafId !== null) {
    if (typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(activeState.lookupRafId)
    }
    activeState.lookupRafId = null
  }
  if (activeState.lookupRafTimer !== null) {
    clearTimeout(activeState.lookupRafTimer)
    activeState.lookupRafTimer = null
  }
  if (activeState.lookupTimeoutTimer !== null) {
    clearTimeout(activeState.lookupTimeoutTimer)
    activeState.lookupTimeoutTimer = null
  }
  if (activeState.lookupFallbackIntervalTimer !== null) {
    clearInterval(activeState.lookupFallbackIntervalTimer)
    activeState.lookupFallbackIntervalTimer = null
  }
}

const clearViewportWatchers = () => {
  if (activeState.settleRafIds.length > 0) {
    if (typeof cancelAnimationFrame === 'function') {
      for (const id of activeState.settleRafIds) {
        cancelAnimationFrame(id)
      }
    }
    activeState.settleRafIds = []
  }
  if (activeState.intersectionObserver) {
    activeState.intersectionObserver.disconnect()
    activeState.intersectionObserver = null
  }
  if (activeState.intersectionFallbackTimer !== null) {
    clearTimeout(activeState.intersectionFallbackTimer)
    activeState.intersectionFallbackTimer = null
  }
}

const clearCollapseTransitionWaiter = () => {
  if (activeState.collapseTransitionTimer !== null) {
    clearTimeout(activeState.collapseTransitionTimer)
    activeState.collapseTransitionTimer = null
  }
  if (activeState.collapseTransitionEl && activeState.collapseTransitionEndHandler) {
    activeState.collapseTransitionEl.removeEventListener(
      'transitionend',
      activeState.collapseTransitionEndHandler,
    )
  }
  activeState.collapseTransitionEl = null
  activeState.collapseTransitionEndHandler = null
}

const clearPendingLookupAndScroll = () => {
  clearLookupSchedulers()
  clearCollapseTransitionWaiter()
  clearViewportWatchers()
}

const clearHighlightEffect = () => {
  if (activeState.layoutRecheckTimer !== null) {
    clearTimeout(activeState.layoutRecheckTimer)
    activeState.layoutRecheckTimer = null
  }
  if (activeState.highlightTimer !== null) {
    clearTimeout(activeState.highlightTimer)
    activeState.highlightTimer = null
  }
  if (activeState.highlightedEl) {
    if (activeState.highlightedAnimationEndHandler) {
      activeState.highlightedEl.removeEventListener(
        'animationend',
        activeState.highlightedAnimationEndHandler,
      )
      activeState.highlightedAnimationEndHandler = null
    }
    activeState.highlightedEl.classList.remove(SETTING_HIGHLIGHT_CLASS)
    activeState.highlightedEl = null
  } else {
    activeState.highlightedAnimationEndHandler = null
  }
}

const clearActiveHighlight = () => {
  clearHighlightEffect()
  clearTempTabIndex()
}

/** 取消当前进行中的设置项定位观察、视口等待与高亮计时器。 */
export function cancelActiveSettingFocus() {
  activeState.generation += 1
  clearPendingLookupAndScroll()
  clearActiveHighlight()
}

const extractSettingQuery = (raw: unknown): string => {
  if (typeof raw === 'string') {
    return raw.trim()
  }
  if (Array.isArray(raw)) {
    for (const item of raw) {
      if (typeof item === 'string' && item.trim()) {
        return item.trim()
      }
    }
  }
  return ''
}

const isSelfHidden = (el: HTMLElement): boolean => {
  if (el.hidden || el.style.display === 'none') {
    return true
  }
  if (typeof window !== 'undefined' && typeof window.getComputedStyle === 'function') {
    const style = window.getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden') {
      return true
    }
  }
  return false
}

const isElementVisible = (el: HTMLElement): boolean => {
  if (!el.isConnected) return false
  let current: HTMLElement | null = el
  while (current) {
    if (current.hidden || current.style.display === 'none') return false
    current = current.parentElement
  }
  if (typeof el.getClientRects === 'function' && el.getClientRects().length > 0) {
    return true
  }
  current = el
  while (current) {
    if (isSelfHidden(current)) return false
    current = current.parentElement
  }
  return true
}

/** 仅当设置行唯一隐藏原因是可见祖先 el-collapse-item 收起时返回其标题按钮；隐藏标签页内元素不展开。 */
const collectCollapseHeaders = (row: HTMLElement): HTMLElement[] | null => {
  if (!row.isConnected) return null
  const headers: HTMLElement[] = []
  let current: HTMLElement | null = row

  while (current) {
    if (isSelfHidden(current)) {
      const parent: HTMLElement | null = current.parentElement
      const item: HTMLElement | null =
        current.classList.contains('el-collapse-item__wrap') &&
        parent?.classList.contains('el-collapse-item')
          ? parent
          : null
      if (!item || item.classList.contains('is-active')) return null
      const header = Array.from(
        item.querySelectorAll<HTMLElement>('.el-collapse-item__header'),
      ).find((el) => el.closest('.el-collapse-item') === item)
      if (
        !header ||
        header.hasAttribute('disabled') ||
        header.getAttribute('aria-disabled') === 'true'
      ) {
        return null
      }
      headers.push(header)
      current = item
      continue
    }
    current = current.parentElement
  }

  return headers.length > 0 ? headers.reverse() : null
}

const findSettingMatch = (
  target: string,
): { visible: HTMLElement | null; collapseHeaders: HTMLElement[] | null } => {
  if (typeof document === 'undefined') return { visible: null, collapseHeaders: null }
  const rows = document.querySelectorAll<HTMLElement>('[data-setting-key], [data-setting-label]')
  let visibleLabel: HTMLElement | null = null
  let hiddenKeyHeaders: HTMLElement[] | null = null
  let hiddenLabelHeaders: HTMLElement[] | null = null

  for (const row of rows) {
    const isKey = row.dataset.settingKey === target
    const isLabel = !isKey && row.dataset.settingLabel === target
    if (!isKey && !isLabel) continue

    if (isElementVisible(row)) {
      if (isKey) return { visible: row, collapseHeaders: null }
      if (!visibleLabel) visibleLabel = row
      continue
    }
    if (isKey && !hiddenKeyHeaders) {
      hiddenKeyHeaders = collectCollapseHeaders(row)
    } else if (isLabel && !hiddenLabelHeaders && !visibleLabel && !hiddenKeyHeaders) {
      hiddenLabelHeaders = collectCollapseHeaders(row)
    }
  }

  return visibleLabel
    ? { visible: visibleLabel, collapseHeaders: null }
    : { visible: null, collapseHeaders: hiddenKeyHeaders ?? hiddenLabelHeaders }
}

const hasActiveHeightTransition = (el: HTMLElement): boolean => {
  if (el.style.maxHeight !== '' || el.style.height !== '' || el.style.overflow === 'hidden') {
    return true
  }
  if (typeof window !== 'undefined' && typeof window.getComputedStyle === 'function') {
    const raw = window.getComputedStyle(el).transitionDuration
    if (raw) {
      return raw.split(',').some((part) => Number.parseFloat(part) > 0)
    }
  }
  return false
}

const findExpandingCollapseWrap = (
  row: HTMLElement,
  expandedHeaders: WeakSet<HTMLElement>,
): HTMLElement | null => {
  if (prefersReducedMotion()) return null
  let current: HTMLElement | null = row.parentElement
  while (current) {
    if (
      current.classList.contains('el-collapse-item__wrap') &&
      current.parentElement?.classList.contains('el-collapse-item')
    ) {
      const item = current.parentElement
      const header = Array.from(
        item.querySelectorAll<HTMLElement>('.el-collapse-item__header'),
      ).find((el) => el.closest('.el-collapse-item') === item)
      if (header && expandedHeaders.has(header) && hasActiveHeightTransition(current)) {
        return current
      }
    }
    current = current.parentElement
  }
  return null
}

const getScrollContainer = (row: HTMLElement): HTMLElement | null => {
  if (typeof document === 'undefined') return null
  const main = document.querySelector<HTMLElement>('.main-content')
  return main && main.contains(row) ? main : null
}

const hasLayoutBox = (el: HTMLElement): boolean => {
  const rect = el.getBoundingClientRect?.()
  return Boolean(rect && (rect.width > 0 || rect.height > 0))
}

const isRowInViewport = (row: HTMLElement, root: HTMLElement | null): boolean => {
  if (!hasLayoutBox(row)) return true
  const rect = row.getBoundingClientRect()
  const bounds = root
    ? root.getBoundingClientRect()
    : { top: 0, bottom: typeof window !== 'undefined' ? window.innerHeight || 0 : 0 }
  return rect.bottom > bounds.top + 8 && rect.top < bounds.bottom - 8
}

const isInteractiveEnabled = (el: HTMLElement): boolean => {
  if (el.hasAttribute('disabled')) return false
  if (el.getAttribute('aria-disabled') === 'true') return false
  if (el.closest('[aria-disabled="true"]')) return false
  return isElementVisible(el)
}

const focusRowControl = (row: HTMLElement) => {
  const candidates = row.querySelectorAll<HTMLElement>(FOCUSABLE_CONTROL_SELECTOR)
  for (const candidate of candidates) {
    if (isInteractiveEnabled(candidate) && typeof candidate.focus === 'function') {
      candidate.focus({ preventScroll: true })
      return
    }
  }

  // 行内无可用交互控件时临时赋予程序化焦点，确保键盘与读屏用户可感知落点。
  clearTempTabIndex()
  if (!row.hasAttribute('tabindex')) {
    row.setAttribute('tabindex', '-1')
    const onBlur = () => {
      clearTempTabIndex()
    }
    row.addEventListener('blur', onBlur, { once: true })
    activeState.tempTabIndexEl = row
    activeState.tempBlurHandler = onBlur
  }
  if (typeof row.focus === 'function') {
    row.focus({ preventScroll: true })
  }
}

const waitTwoFrames = (callback: () => void) => {
  if (typeof requestAnimationFrame !== 'function') {
    callback()
    return
  }
  const firstId = requestAnimationFrame(() => {
    const secondId = requestAnimationFrame(() => {
      activeState.settleRafIds = []
      callback()
    })
    activeState.settleRafIds = [secondId]
  })
  activeState.settleRafIds = [firstId]
}

const prefersReducedMotion = (): boolean =>
  typeof window !== 'undefined' &&
  typeof window.matchMedia === 'function' &&
  window.matchMedia('(prefers-reduced-motion: reduce)').matches

/**
 * 消费 route.query.setting：通过 MutationObserver 事件驱动等待异步路由或懒挂载标签页渲染出目标
 * SettingRow（跳过 v-show 隐藏标签面板；若目标仅被可见祖先 el-collapse-item 收起，则自动展开后继续定位），
 * 双帧布局稳定后滚动居中，经 IntersectionObserver 在进入视口后点亮高亮（含单次异步撑高校准与聚焦），
 * 并在收尾阶段通过 router.replace 错峰剥离 setting 参数。
 */
export function focusSettingByQuery(
  router: Router,
  route: RouteLocationNormalizedLoaded,
): SettingFocusHandle | null {
  const target = extractSettingQuery(route.query.setting)
  if (!target) return null

  cancelActiveSettingFocus()
  const generation = activeState.generation
  const targetPath = route.path
  const targetHash = route.hash

  let settled = false
  let resolveDone!: (found: boolean) => void
  const done = new Promise<boolean>((resolve) => {
    resolveDone = resolve
  })

  const isStale = () => {
    if (generation !== activeState.generation) return true
    const current = router.currentRoute.value
    return current.path !== targetPath || current.hash !== targetHash
  }

  const stripSettingQuery = () => {
    const current = router.currentRoute.value
    if (
      current.path !== targetPath ||
      current.hash !== targetHash ||
      extractSettingQuery(current.query.setting) !== target
    ) {
      return
    }
    const nextQuery = { ...current.query }
    delete nextQuery.setting
    void router
      .replace({
        path: targetPath,
        hash: targetHash,
        query: nextQuery,
      })
      .catch(() => {})
  }

  const finish = (found: boolean) => {
    if (settled) return
    settled = true
    if (generation === activeState.generation) {
      clearPendingLookupAndScroll()
    }
    stripSettingQuery()
    resolveDone(found)
  }

  const startHighlight = (row: HTMLElement, scheduleRecheck: boolean) => {
    if (isStale()) return

    const reducedMotion = prefersReducedMotion()
    clearHighlightEffect()
    row.classList.remove(SETTING_HIGHLIGHT_CLASS)
    // 连续两次跳到同一设置行时触发回流，确保高亮动画重新播放。
    void row.offsetWidth
    row.classList.add(SETTING_HIGHLIGHT_CLASS)
    activeState.highlightedEl = row

    const cleanupHighlight = () => {
      if (generation !== activeState.generation) return
      clearHighlightEffect()
    }

    if (reducedMotion) {
      activeState.highlightTimer = setTimeout(cleanupHighlight, SETTING_HIGHLIGHT_DURATION_MS)
    } else {
      const onAnimationEnd = (event: AnimationEvent) => {
        if (event.target !== row || event.animationName !== SETTING_HIGHLIGHT_CLASS) return
        cleanupHighlight()
      }
      row.addEventListener('animationend', onAnimationEnd)
      activeState.highlightedAnimationEndHandler = onAnimationEnd
      activeState.highlightTimer = setTimeout(
        cleanupHighlight,
        SETTING_HIGHLIGHT_DURATION_MS + SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS,
      )
    }

    if (scheduleRecheck && !reducedMotion && hasLayoutBox(row)) {
      activeState.layoutRecheckTimer = setTimeout(() => {
        activeState.layoutRecheckTimer = null
        if (isStale() || !isElementVisible(row)) return
        if (!isRowInViewport(row, getScrollContainer(row))) {
          row.scrollIntoView?.({ behavior: 'smooth', block: 'center' })
          startHighlight(row, false)
        }
      }, SETTING_LAYOUT_RECHECK_DELAY_MS)
    }
  }

  const expandedHeaders = new WeakSet<HTMLElement>()

  const settleAndApply = (row: HTMLElement) => {
    clearLookupSchedulers()

    const applyFocusAfterSettle = () => {
      waitTwoFrames(() => {
        if (isStale() || !isElementVisible(row)) {
          finish(false)
          return
        }

        const reducedMotion = prefersReducedMotion()
        row.scrollIntoView?.({
          behavior: reducedMotion ? 'auto' : 'smooth',
          block: 'center',
        })
        focusRowControl(row)

        const scrollContainer = getScrollContainer(row)
        if (
          reducedMotion ||
          isRowInViewport(row, scrollContainer) ||
          typeof IntersectionObserver !== 'function'
        ) {
          startHighlight(row, true)
          finish(true)
          return
        }

        let activated = false
        const activateWhenVisible = () => {
          if (activated) return
          activated = true
          if (activeState.intersectionObserver) {
            activeState.intersectionObserver.disconnect()
            activeState.intersectionObserver = null
          }
          if (activeState.intersectionFallbackTimer !== null) {
            clearTimeout(activeState.intersectionFallbackTimer)
            activeState.intersectionFallbackTimer = null
          }
          if (isStale() || !isElementVisible(row)) {
            finish(false)
            return
          }
          startHighlight(row, true)
          finish(true)
        }

        const observer = new IntersectionObserver(
          (entries) => {
            if (entries.some((entry) => entry.isIntersecting)) {
              activateWhenVisible()
            }
          },
          { root: scrollContainer, threshold: 0.15 },
        )
        activeState.intersectionObserver = observer
        observer.observe(row)

        activeState.intersectionFallbackTimer = setTimeout(() => {
          activeState.intersectionFallbackTimer = null
          activateWhenVisible()
        }, SETTING_INTERSECTION_FALLBACK_MS)
      })
    }

    const collapseWrap = findExpandingCollapseWrap(row, expandedHeaders)
    if (!collapseWrap) {
      applyFocusAfterSettle()
      return
    }

    // 等待自动展开的折叠面板完成高度过渡，再一次性平滑滚动与聚焦，避免二段下拉顿挫。
    let resumed = false
    const resumeAfterCollapse = () => {
      if (resumed) return
      resumed = true
      clearCollapseTransitionWaiter()
      if (isStale() || !isElementVisible(row)) {
        finish(false)
        return
      }
      applyFocusAfterSettle()
    }
    const onTransitionEnd = (event: TransitionEvent) => {
      if (
        event.target === collapseWrap &&
        (event.propertyName === 'max-height' || event.propertyName === 'height')
      ) {
        resumeAfterCollapse()
      }
    }
    collapseWrap.addEventListener('transitionend', onTransitionEnd)
    activeState.collapseTransitionEl = collapseWrap
    activeState.collapseTransitionEndHandler = onTransitionEnd
    activeState.collapseTransitionTimer = setTimeout(
      resumeAfterCollapse,
      SETTING_COLLAPSE_SETTLE_TIMEOUT_MS,
    )
  }

  const tryLocateRow = (): boolean => {
    if (isStale()) {
      finish(false)
      return true
    }
    const { visible, collapseHeaders } = findSettingMatch(target)
    if (visible) {
      settleAndApply(visible)
      return true
    }
    if (collapseHeaders) {
      let expanded = false
      for (const header of collapseHeaders) {
        if (expandedHeaders.has(header)) continue
        expandedHeaders.add(header)
        header.click()
        expanded = true
      }
      if (expanded) {
        const revealed = findSettingMatch(target).visible
        if (revealed) {
          settleAndApply(revealed)
          return true
        }
      }
    }
    return false
  }

  const startLookupObservers = () => {
    if (tryLocateRow()) return

    const scheduleLookupCheck = () => {
      if (isStale()) {
        finish(false)
        return
      }
      if (activeState.lookupRafId !== null || activeState.lookupRafTimer !== null) return

      if (typeof requestAnimationFrame === 'function') {
        activeState.lookupRafId = requestAnimationFrame(() => {
          activeState.lookupRafId = null
          tryLocateRow()
        })
      } else {
        activeState.lookupRafTimer = setTimeout(() => {
          activeState.lookupRafTimer = null
          tryLocateRow()
        }, 16)
      }
    }

    const observeTarget =
      typeof document !== 'undefined'
        ? (document.querySelector<HTMLElement>('.main-content') ?? document.body)
        : null

    if (observeTarget && typeof MutationObserver === 'function') {
      const observer = new MutationObserver(() => {
        scheduleLookupCheck()
      })
      observer.observe(observeTarget, {
        childList: true,
        subtree: true,
        attributes: true,
        attributeFilter: ['style', 'hidden', 'class'],
      })
      activeState.lookupObserver = observer
    } else {
      activeState.lookupFallbackIntervalTimer = setInterval(() => {
        tryLocateRow()
      }, SETTING_MUTATION_FALLBACK_INTERVAL_MS)
    }

    activeState.lookupTimeoutTimer = setTimeout(() => {
      activeState.lookupTimeoutTimer = null
      if (!tryLocateRow()) {
        finish(false)
      }
    }, SETTING_LOOKUP_TIMEOUT_MS)
  }

  void nextTick(() => {
    if (isStale()) {
      finish(false)
      return
    }
    startLookupObservers()
  })

  return {
    cancel: () => {
      if (generation === activeState.generation) {
        cancelActiveSettingFocus()
      }
      finish(false)
    },
    done,
  }
}

/** 在应用根组件监听路由 query.setting 变化并执行定位高亮，组件卸载时自动清理。 */
export function useSettingFocusOnRoute() {
  const route = useRoute()
  const router = useRouter()

  watch(
    () => [route.fullPath, route.query.setting] as const,
    ([, setting]) => {
      if (extractSettingQuery(setting)) {
        focusSettingByQuery(router, route)
      }
    },
    { immediate: true },
  )

  onBeforeUnmount(() => {
    cancelActiveSettingFocus()
  })
}
