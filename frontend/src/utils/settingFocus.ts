import { nextTick, onBeforeUnmount, watch } from 'vue'
import { useRoute, useRouter, type RouteLocationNormalizedLoaded, type Router } from 'vue-router'

export const SETTING_HIGHLIGHT_CLASS = 'qms-setting-highlight'
export const SETTING_HIGHLIGHT_DURATION_MS = 2600
export const SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS = 500
const SETTING_LOOKUP_INTERVAL_MS = 50
const SETTING_LOOKUP_MAX_RETRIES = 12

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
  retryTimer: ReturnType<typeof setTimeout> | null
  highlightTimer: ReturnType<typeof setTimeout> | null
  highlightedEl: HTMLElement | null
  highlightedAnimationEndHandler: ((event: AnimationEvent) => void) | null
  tempTabIndexEl: HTMLElement | null
  tempBlurHandler: (() => void) | null
}

const activeState: ActiveSettingFocusState = {
  generation: 0,
  retryTimer: null,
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

const clearHighlightEffect = () => {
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

/** 取消当前进行中的设置项定位轮询与高亮计时器。 */
export function cancelActiveSettingFocus() {
  activeState.generation += 1
  if (activeState.retryTimer !== null) {
    clearTimeout(activeState.retryTimer)
    activeState.retryTimer = null
  }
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

const isElementVisible = (el: HTMLElement): boolean => {
  if (!el.isConnected) return false
  let current: HTMLElement | null = el
  while (current) {
    if (current.hidden) return false
    if (current.style.display === 'none') return false
    if (typeof window !== 'undefined' && typeof window.getComputedStyle === 'function') {
      const style = window.getComputedStyle(current)
      if (style.display === 'none' || style.visibility === 'hidden') {
        return false
      }
    }
    current = current.parentElement
  }
  return true
}

const findVisibleSettingRow = (target: string): HTMLElement | null => {
  if (typeof document === 'undefined') return null
  const rows = document.querySelectorAll<HTMLElement>('[data-setting-key], [data-setting-label]')
  let labelMatch: HTMLElement | null = null

  for (const row of rows) {
    if (!isElementVisible(row)) continue
    if (row.dataset.settingKey === target) {
      return row
    }
    if (!labelMatch && row.dataset.settingLabel === target) {
      labelMatch = row
    }
  }

  return labelMatch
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

const applyFocusAndHighlight = (row: HTMLElement, generation: number) => {
  if (generation !== activeState.generation) return

  const prefersReducedMotion =
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches

  row.scrollIntoView?.({
    behavior: prefersReducedMotion ? 'auto' : 'smooth',
    block: 'center',
  })

  clearActiveHighlight()
  row.classList.remove(SETTING_HIGHLIGHT_CLASS)
  // 连续两次跳到同一设置行时触发回流，确保高亮动画重新播放。
  void row.offsetWidth
  row.classList.add(SETTING_HIGHLIGHT_CLASS)
  activeState.highlightedEl = row

  const cleanupHighlight = () => {
    if (generation !== activeState.generation) return
    clearHighlightEffect()
  }

  if (prefersReducedMotion) {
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

  focusRowControl(row)
}

/**
 * 消费 route.query.setting：立即剥离 URL 参数（保留 hash 与其他 query，不触发重建），
 * 等待异步路由或懒挂载标签页渲染出目标 SettingRow 后滚动居中、高亮并聚焦首个可用控件。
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

  const nextQuery = { ...route.query }
  delete nextQuery.setting
  void router
    .replace({
      path: targetPath,
      hash: targetHash,
      query: nextQuery,
    })
    .catch(() => {})

  let settled = false
  let resolveDone!: (found: boolean) => void
  const done = new Promise<boolean>((resolve) => {
    resolveDone = resolve
  })

  const finish = (found: boolean) => {
    if (settled) return
    settled = true
    if (activeState.retryTimer !== null && generation === activeState.generation) {
      clearTimeout(activeState.retryTimer)
      activeState.retryTimer = null
    }
    resolveDone(found)
  }

  const isStale = () => {
    if (generation !== activeState.generation) return true
    const current = router.currentRoute.value
    return current.path !== targetPath || current.hash !== targetHash
  }

  const attempt = (retryCount: number) => {
    if (isStale()) {
      finish(false)
      return
    }

    const row = findVisibleSettingRow(target)
    if (row) {
      applyFocusAndHighlight(row, generation)
      finish(true)
      return
    }

    if (retryCount >= SETTING_LOOKUP_MAX_RETRIES) {
      finish(false)
      return
    }

    activeState.retryTimer = setTimeout(() => {
      activeState.retryTimer = null
      attempt(retryCount + 1)
    }, SETTING_LOOKUP_INTERVAL_MS)
  }

  void nextTick(() => {
    attempt(0)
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
