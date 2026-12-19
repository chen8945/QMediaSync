import {
  computed,
  nextTick,
  onActivated,
  onBeforeUnmount,
  onMounted,
  reactive,
  ref,
  watch,
  type ComponentPublicInstance,
  type Ref,
} from 'vue'
import type { HomeCardId, HomeCardSpan } from '@/utils/homeLayoutPrefs'

export const BENTO_MIN_CONTAINER_WIDTH = 820
export const BENTO_GRID_COLUMNS = 12
export const BENTO_ROW_UNIT_PX = 4
export const BENTO_ROW_GAP_PX = 16

export interface HomeBentoCardSpec {
  id: HomeCardId
  span: HomeCardSpan
}

export interface HomeBentoPlacement {
  colStart: number
  span: HomeCardSpan
  rowStart: number
  rowSpan: number
}

interface MeasuredBentoCard extends HomeBentoCardSpec {
  rowSpan: number
  activeIndex: number
}

interface SkylineCandidate {
  colStart: number
  y: number
  gapArea: number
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

const readEntryBlockSize = (entry: ResizeObserverEntry): number | undefined => {
  const borderBox = entry.borderBoxSize
  if (Array.isArray(borderBox) && borderBox[0] && borderBox[0].blockSize > 0) {
    return borderBox[0].blockSize
  }
  return undefined
}

const collectCandidateStarts = (colHeights: readonly number[], span: HomeCardSpan): number[] => {
  const maxStart = BENTO_GRID_COLUMNS - span
  if (maxStart <= 0) return [0]

  const candidates: number[] = [0]
  for (let c = 1; c < maxStart; c += 1) {
    if (colHeights[c - 1]! !== colHeights[c]!) {
      candidates.push(c)
    }
  }
  candidates.push(maxStart)
  return candidates
}

const evaluateCandidate = (
  colHeights: readonly number[],
  span: HomeCardSpan,
  colStart: number,
): SkylineCandidate => {
  let y = 0
  for (let i = colStart; i < colStart + span; i += 1) {
    const colHeight = colHeights[i]!
    if (colHeight > y) y = colHeight
  }
  let gapArea = 0
  for (let i = colStart; i < colStart + span; i += 1) {
    gapArea += y - colHeights[i]!
  }
  return { colStart, y, gapArea }
}

const compareSkylineCandidates = (a: SkylineCandidate, b: SkylineCandidate): number => {
  if (a.y !== b.y) return a.y - b.y
  if (a.gapArea !== b.gapArea) return a.gapArea - b.gapArea
  return a.colStart - b.colStart
}

/**
 * 判断候选位置是否会把一个尚未被切碎的宽平台劈裂，导致后续宽卡无法整块承接。
 * 仅依赖当前列高与后续卡片的静态列宽（不读取后续卡片高度），保证后序卡片异步增高永不反噬前序卡片。
 */
const isHarmfulPlatformSplit = (
  colHeights: readonly number[],
  span: HomeCardSpan,
  candidate: SkylineCandidate,
  activeSpecs: readonly HomeBentoCardSpec[],
  activeIndex: number,
): boolean => {
  if (candidate.gapArea > 0) return false

  let segStart = candidate.colStart
  while (segStart > 0 && colHeights[segStart - 1] === candidate.y) {
    segStart -= 1
  }
  let segEnd = candidate.colStart + span
  while (segEnd < BENTO_GRID_COLUMNS && colHeights[segEnd] === candidate.y) {
    segEnd += 1
  }

  const platformWidth = segEnd - segStart
  if (platformWidth <= span || platformWidth >= BENTO_GRID_COLUMNS) {
    return false
  }

  let leftRem = candidate.colStart - segStart
  let rightRem = segEnd - (candidate.colStart + span)
  const maxRem = Math.max(leftRem, rightRem)

  for (let i = activeIndex + 1; i < activeSpecs.length; i += 1) {
    const nextSpan = activeSpecs[i]!.span
    if (nextSpan >= BENTO_GRID_COLUMNS) break

    // 若原宽平台原本可整块承接该宽卡，而切分后的最大残片已放不下，则视为有害劈裂
    if (nextSpan <= platformWidth && nextSpan > maxRem) {
      return true
    }

    // 后续小卡若可恰好填满残余宽度（如两张 4 列卡拼满 8 列低谷），则不算有害劈裂
    if (nextSpan <= leftRem) {
      leftRem -= nextSpan
    } else if (nextSpan <= rightRem) {
      rightRem -= nextSpan
    }
    if (leftRem === 0 && rightRem === 0) {
      return false
    }
  }

  return false
}

const selectSkylineCandidate = (
  colHeights: readonly number[],
  current: MeasuredBentoCard,
  activeSpecs: readonly HomeBentoCardSpec[],
): SkylineCandidate => {
  const candidates = collectCandidateStarts(colHeights, current.span)
    .map((colStart) => evaluateCandidate(colHeights, current.span, colStart))
    .sort(compareSkylineCandidates)

  const primary = candidates[0]!
  if (
    candidates.length === 1 ||
    !isHarmfulPlatformSplit(colHeights, current.span, primary, activeSpecs, current.activeIndex)
  ) {
    return primary
  }

  const nonSplitting = candidates.find(
    (candidate) =>
      candidate !== primary &&
      candidate.gapArea <= primary.gapArea &&
      !isHarmfulPlatformSplit(
        colHeights,
        current.span,
        candidate,
        activeSpecs,
        current.activeIndex,
      ),
  )

  // 仅当放进宽平台后会把平台顶得比非劈裂轨道更高（无法完整沉入凹槽）时，保留轨道不劈裂；
  // 若非劈裂轨道高出整张卡片以上（primary.y + rowSpan <= nonSplitting.y），允许自然跨轨补位。
  if (nonSplitting && primary.y + current.rowSpan > nonSplitting.y) {
    return nonSplitting
  }
  return primary
}

/**
 * 计算 12 列 Skyline 选位：
 * 优先选最低行高 `y` 与最小接缝落差面积 `gapArea`；
 * 当最低候选会把宽平台劈裂且后续存在依赖该宽度的宽卡、同时当前卡片无法完整沉入该凹槽时，
 * 改选同级非劈裂轨道，兼顾轨道稳定与大高度差自然补位，且前序卡片位置严格不受后序卡片高度变化影响。
 */
export function computeHomeBentoPlacements(
  specs: readonly HomeBentoCardSpec[],
  rowSpans: Readonly<Partial<Record<HomeCardId, number>>>,
  emptySlots: Readonly<Partial<Record<HomeCardId, boolean>>>,
): Partial<Record<HomeCardId, HomeBentoPlacement>> {
  const placements: Partial<Record<HomeCardId, HomeBentoPlacement>> = {}
  const activeSpecs: HomeBentoCardSpec[] = []
  const measured: MeasuredBentoCard[] = []
  const unmeasured: HomeBentoCardSpec[] = []

  for (const spec of specs) {
    const { id } = spec
    if (emptySlots[id]) continue
    const activeIndex = activeSpecs.length
    activeSpecs.push(spec)
    const rowSpan = rowSpans[id]
    if (!rowSpan || rowSpan <= 0) {
      unmeasured.push(spec)
      continue
    }
    measured.push({ ...spec, rowSpan, activeIndex })
  }

  const colHeights = new Array<number>(BENTO_GRID_COLUMNS).fill(0)
  for (const card of measured) {
    const chosen = selectSkylineCandidate(colHeights, card, activeSpecs)
    placements[card.id] = {
      colStart: chosen.colStart,
      span: card.span,
      rowStart: chosen.y,
      rowSpan: card.rowSpan,
    }
    const nextBottom = chosen.y + card.rowSpan
    for (let i = chosen.colStart; i < chosen.colStart + card.span; i += 1) {
      colHeights[i] = nextBottom
    }
  }

  // 尚未测出高度的非空卡片暂落底部安全行，避免被自动流塞进中段 4px 缝隙产生瞬态叠压
  if (unmeasured.length > 0) {
    let safeRow = Math.max(0, ...colHeights)
    for (const { id, span } of unmeasured) {
      placements[id] = {
        colStart: 0,
        span,
        rowStart: safeRow,
        rowSpan: 1,
      }
      safeRow += 1
    }
  }

  return placements
}

/**
 * 基于原生 CSS 12 列网格 + `ResizeObserver` + Skyline 选位的零依赖 Bento 紧密回填布局。
 * 观测每张卡片内容容器 `.home-card-inner`（而非外层网格槽位）以彻底避免行高反馈循环；
 * 优先读取不受 `transform: scale()` 影响的布局盒高度（`borderBoxSize` / `offsetHeight`）；
 * 条件空卡（如无公告/无待处理项）通过直接子节点 `MutationObserver` 感知挂载与卸载，实现真正零高度零占位。
 */
export function useHomeBentoLayout(
  hostRef: Ref<HTMLElement | null>,
  getVisibleCardSpecs: () => readonly HomeBentoCardSpec[],
) {
  const isBentoActive = ref(false)
  const rowSpans = reactive<Partial<Record<HomeCardId, number>>>({})
  const emptySlots = reactive<Partial<Record<HomeCardId, boolean>>>({})

  const innerElements = new Map<HomeCardId, HTMLElement>()
  const elementToCardId = new Map<HTMLElement, HomeCardId>()
  const childObservers = new Map<HomeCardId, MutationObserver>()

  let hostObserver: ResizeObserver | null = null
  let itemObserver: ResizeObserver | null = null
  let observedHost: HTMLElement | null = null

  const readUnscaledHeight = (el: HTMLElement, explicitHeight?: number): number => {
    if (explicitHeight !== undefined && explicitHeight > 0) {
      return explicitHeight
    }
    // 优先使用不受 transform: scale() 影响的 offsetHeight，再回退 getBoundingClientRect（兼容 happy-dom）
    return el.offsetHeight || el.getBoundingClientRect().height
  }

  const measureCard = (cardId: HomeCardId, el: HTMLElement, explicitHeight?: number) => {
    if (el.childElementCount === 0) {
      emptySlots[cardId] = true
      delete rowSpans[cardId]
      return
    }
    const wasEmpty = Boolean(emptySlots[cardId])
    emptySlots[cardId] = false
    const rawHeight = readUnscaledHeight(el, explicitHeight)
    if (rawHeight <= 0) {
      if (wasEmpty) {
        void nextTick(() => {
          const current = innerElements.get(cardId)
          if (current === el) {
            const nextHeight = readUnscaledHeight(el)
            if (nextHeight > 0) {
              rowSpans[cardId] = Math.max(
                1,
                Math.ceil((nextHeight + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX),
              )
            }
          }
        })
      }
      return
    }
    rowSpans[cardId] = Math.max(1, Math.ceil((rawHeight + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX))
  }

  const measureAll = () => {
    for (const [cardId, el] of innerElements.entries()) {
      measureCard(cardId, el)
    }
  }

  const updateHostWidth = (width: number) => {
    // KeepAlive / v-show 隐藏时容器宽度会短暂归零，忽略 0 宽防止切回首帧闪烁
    if (width <= 0) return
    const nextActive = width >= BENTO_MIN_CONTAINER_WIDTH
    if (nextActive && !isBentoActive.value) {
      measureAll()
    }
    isBentoActive.value = nextActive
  }

  const bindHostElement = (host: HTMLElement | null) => {
    if (observedHost === host) return
    if (observedHost) {
      hostObserver?.unobserve(observedHost)
      observedHost = null
    }
    if (!host) return
    observedHost = host
    hostObserver?.observe(host)
    updateHostWidth(host.clientWidth || host.getBoundingClientRect().width)
    measureAll()
  }

  const disconnectChildObserver = (cardId: HomeCardId) => {
    const observer = childObservers.get(cardId)
    if (observer) {
      observer.disconnect()
      childObservers.delete(cardId)
    }
  }

  const setInnerElement = (
    cardId: HomeCardId,
    target: Element | ComponentPublicInstance | null,
  ) => {
    const el = resolveHtmlElement(target)
    const previous = innerElements.get(cardId)
    if (previous === el) return

    if (previous) {
      itemObserver?.unobserve(previous)
      elementToCardId.delete(previous)
      disconnectChildObserver(cardId)
      innerElements.delete(cardId)
    }

    if (!el) {
      delete rowSpans[cardId]
      delete emptySlots[cardId]
      return
    }

    innerElements.set(cardId, el)
    elementToCardId.set(el, cardId)
    itemObserver?.observe(el)

    if (typeof MutationObserver === 'function') {
      const childObserver = new MutationObserver(() => {
        measureCard(cardId, el)
      })
      childObserver.observe(el, { childList: true })
      childObservers.set(cardId, childObserver)
    }

    measureCard(cardId, el)
  }

  const bentoPlacements = computed<Partial<Record<HomeCardId, HomeBentoPlacement>>>(() => {
    if (!isBentoActive.value) return {}
    return computeHomeBentoPlacements(getVisibleCardSpecs(), rowSpans, emptySlots)
  })

  const getSlotBentoStyle = (cardId: HomeCardId): Record<string, string> | undefined => {
    if (!isBentoActive.value || emptySlots[cardId]) return undefined
    const placement = bentoPlacements.value[cardId]
    if (!placement) return undefined
    return {
      gridColumn: `${placement.colStart + 1} / span ${placement.span}`,
      gridRow: `${placement.rowStart + 1} / span ${placement.rowSpan}`,
    }
  }

  onMounted(() => {
    if (typeof ResizeObserver !== 'function') return

    itemObserver = new ResizeObserver((entries) => {
      for (const entry of entries) {
        const el = entry.target as HTMLElement
        const cardId = elementToCardId.get(el)
        if (!cardId) continue
        measureCard(cardId, el, readEntryBlockSize(entry))
      }
    })
    for (const el of innerElements.values()) {
      itemObserver.observe(el)
    }

    hostObserver = new ResizeObserver((entries) => {
      const entry = entries[0]
      if (!entry) return
      updateHostWidth(entry.contentRect.width)
    })

    bindHostElement(hostRef.value)
  })

  watch(
    hostRef,
    (host) => {
      if (!hostObserver) return
      bindHostElement(host)
    },
    { flush: 'post' },
  )

  onActivated(() => {
    const host = hostRef.value
    if (!host) return
    bindHostElement(host)
    updateHostWidth(host.clientWidth || host.getBoundingClientRect().width)
    measureAll()
  })

  onBeforeUnmount(() => {
    hostObserver?.disconnect()
    hostObserver = null
    observedHost = null
    itemObserver?.disconnect()
    itemObserver = null
    for (const observer of childObservers.values()) {
      observer.disconnect()
    }
    childObservers.clear()
    innerElements.clear()
    elementToCardId.clear()
  })

  return {
    isBentoActive,
    rowSpans,
    emptySlots,
    bentoPlacements,
    setInnerElement,
    getSlotBentoStyle,
    measureAll,
  }
}
