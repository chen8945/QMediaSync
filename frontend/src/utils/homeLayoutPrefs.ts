import type { DashboardSummarySection } from '@/api/dashboard'

export const HOME_LAYOUT_STORAGE_KEY = 'qms:home-layout:v1'

export type HomeCardId =
  | 'announcement'
  | 'action-required'
  | 'business-overview'
  | 'v115-monitor'
  | 'v115-chart'
  | 'upcoming-schedules'
  | 'recent-activities'
  | 'version'
  | 'usage-tips'

export type OnboardingDisplayMode = 'auto' | 'shown' | 'dismissed'

export type HomeCardSpan = 4 | 6 | 8 | 12

export const HOME_CARD_SPAN_LABELS: Readonly<Record<HomeCardSpan, string>> = Object.freeze({
  4: '1/3',
  6: '1/2',
  8: '2/3',
  12: '全宽',
})

export interface HomeCardMeta {
  id: HomeCardId
  label: string
  defaultSpan: HomeCardSpan
  allowedSpans: readonly HomeCardSpan[]
  editHint?: string
}

export const DEFAULT_HOME_CARD_ORDER: readonly HomeCardId[] = Object.freeze([
  'announcement',
  'action-required',
  'business-overview',
  'v115-monitor',
  'v115-chart',
  'upcoming-schedules',
  'recent-activities',
  'version',
  'usage-tips',
])

export const HOME_CARD_META: Readonly<Record<HomeCardId, HomeCardMeta>> = Object.freeze({
  announcement: {
    id: 'announcement',
    label: '系统公告',
    defaultSpan: 12,
    allowedSpans: [12],
    editHint: '有公告时显示',
  },
  'action-required': {
    id: 'action-required',
    label: '需要处理',
    defaultSpan: 12,
    allowedSpans: [12],
    editHint: '有异常时自动出现',
  },
  'business-overview': {
    id: 'business-overview',
    label: '业务总览',
    defaultSpan: 12,
    allowedSpans: [8, 12],
  },
  'v115-monitor': {
    id: 'v115-monitor',
    label: '115 接口监控',
    defaultSpan: 4,
    allowedSpans: [4, 6, 8, 12],
  },
  'v115-chart': {
    id: 'v115-chart',
    label: '115 请求趋势',
    defaultSpan: 8,
    allowedSpans: [6, 8, 12],
  },
  'upcoming-schedules': {
    id: 'upcoming-schedules',
    label: '即将运行',
    defaultSpan: 4,
    allowedSpans: [4, 6, 8, 12],
  },
  'recent-activities': {
    id: 'recent-activities',
    label: '最近活动',
    defaultSpan: 8,
    allowedSpans: [6, 8, 12],
  },
  version: {
    id: 'version',
    label: '系统信息',
    defaultSpan: 4,
    allowedSpans: [4, 6, 8, 12],
  },
  'usage-tips': {
    id: 'usage-tips',
    label: '使用提示',
    defaultSpan: 8,
    allowedSpans: [4, 6, 8, 12],
  },
})

export interface HomeLayoutPrefs {
  order: HomeCardId[]
  hidden: HomeCardId[]
  spans: Partial<Record<HomeCardId, HomeCardSpan>>
  onboardingMode: OnboardingDisplayMode
}

const VALID_CARD_ID_SET = new Set<string>(DEFAULT_HOME_CARD_ORDER)
const VALID_ONBOARDING_MODES = new Set<string>(['auto', 'shown', 'dismissed'])

const CARD_SUMMARY_SECTIONS: Readonly<
  Partial<Record<HomeCardId, readonly DashboardSummarySection[]>>
> = Object.freeze({
  'action-required': ['accounts', 'sync', 'queues', 'scrape', 'media_library', 'backup'],
  'business-overview': ['sync', 'queues', 'scrape', 'media_library', 'backup'],
  'recent-activities': ['recent_activities'],
  'upcoming-schedules': ['upcoming_tasks'],
  'v115-monitor': ['accounts'],
  'v115-chart': ['accounts'],
})

const isHomeCardId = (value: unknown): value is HomeCardId =>
  typeof value === 'string' && VALID_CARD_ID_SET.has(value)

const isOnboardingDisplayMode = (value: unknown): value is OnboardingDisplayMode =>
  typeof value === 'string' && VALID_ONBOARDING_MODES.has(value)

const isAllowedSpanForCard = (cardId: HomeCardId, value: unknown): value is HomeCardSpan =>
  typeof value === 'number' && HOME_CARD_META[cardId].allowedSpans.includes(value as HomeCardSpan)

const safeGetLocalStorage = (): Storage | null => {
  if (typeof globalThis === 'undefined') return null
  try {
    return globalThis.localStorage ?? null
  } catch {
    return null
  }
}

export function createDefaultHomeLayoutPrefs(): HomeLayoutPrefs {
  return {
    order: [...DEFAULT_HOME_CARD_ORDER],
    hidden: [],
    spans: {},
    onboardingMode: 'auto',
  }
}

/** 将任意反序列化结果收敛到合法卡片白名单，自动补全新增卡片并校验每张卡片的允许列宽。 */
export function sanitizeHomeLayoutPrefs(raw: unknown): HomeLayoutPrefs {
  if (typeof raw !== 'object' || raw === null) {
    return createDefaultHomeLayoutPrefs()
  }

  const record = raw as Record<string, unknown>
  const order: HomeCardId[] = []
  const seenOrder = new Set<HomeCardId>()

  if (Array.isArray(record.order)) {
    for (const item of record.order) {
      if (isHomeCardId(item) && !seenOrder.has(item)) {
        seenOrder.add(item)
        order.push(item)
      }
    }
  }

  for (const id of DEFAULT_HOME_CARD_ORDER) {
    if (!seenOrder.has(id)) {
      seenOrder.add(id)
      order.push(id)
    }
  }

  const hidden: HomeCardId[] = []
  const seenHidden = new Set<HomeCardId>()
  if (Array.isArray(record.hidden)) {
    for (const item of record.hidden) {
      if (isHomeCardId(item) && !seenHidden.has(item)) {
        seenHidden.add(item)
        hidden.push(item)
      }
    }
  }

  const spans: Partial<Record<HomeCardId, HomeCardSpan>> = {}
  if (typeof record.spans === 'object' && record.spans !== null && !Array.isArray(record.spans)) {
    for (const [key, value] of Object.entries(record.spans as Record<string, unknown>)) {
      if (
        isHomeCardId(key) &&
        isAllowedSpanForCard(key, value) &&
        value !== HOME_CARD_META[key].defaultSpan
      ) {
        spans[key] = value
      }
    }
  }

  const onboardingMode: OnboardingDisplayMode = isOnboardingDisplayMode(record.onboardingMode)
    ? record.onboardingMode
    : 'auto'

  return { order, hidden, spans, onboardingMode }
}

export function loadHomeLayoutPrefs(): HomeLayoutPrefs {
  const storage = safeGetLocalStorage()
  if (!storage) {
    return createDefaultHomeLayoutPrefs()
  }
  try {
    const raw = storage.getItem(HOME_LAYOUT_STORAGE_KEY)
    if (!raw) {
      return createDefaultHomeLayoutPrefs()
    }
    return sanitizeHomeLayoutPrefs(JSON.parse(raw))
  } catch {
    return createDefaultHomeLayoutPrefs()
  }
}

export function saveHomeLayoutPrefs(prefs: HomeLayoutPrefs): HomeLayoutPrefs {
  const normalized = sanitizeHomeLayoutPrefs(prefs)
  const storage = safeGetLocalStorage()
  if (storage) {
    try {
      storage.setItem(HOME_LAYOUT_STORAGE_KEY, JSON.stringify(normalized))
    } catch {
      // 存储受限或隐私模式时静默降级为内存态，不阻断交互。
    }
  }
  return normalized
}

export function resetHomeLayoutPrefs(
  preserveOnboardingMode?: OnboardingDisplayMode,
): HomeLayoutPrefs {
  const defaults = createDefaultHomeLayoutPrefs()
  if (
    preserveOnboardingMode &&
    isOnboardingDisplayMode(preserveOnboardingMode) &&
    preserveOnboardingMode !== 'auto'
  ) {
    defaults.onboardingMode = preserveOnboardingMode
    return saveHomeLayoutPrefs(defaults)
  }
  const storage = safeGetLocalStorage()
  if (storage) {
    try {
      storage.removeItem(HOME_LAYOUT_STORAGE_KEY)
    } catch {
      // 存储受限时忽略异常。
    }
  }
  return defaults
}

export function isDefaultHomeLayout(prefs: HomeLayoutPrefs): boolean {
  if (prefs.hidden.length > 0) return false
  if (Object.keys(prefs.spans).length > 0) return false
  if (prefs.order.length !== DEFAULT_HOME_CARD_ORDER.length) return false
  return prefs.order.every((id, index) => id === DEFAULT_HOME_CARD_ORDER[index])
}

export function getVisibleHomeCardIds(prefs: HomeLayoutPrefs): HomeCardId[] {
  if (prefs.hidden.length === 0) {
    return [...prefs.order]
  }
  const hiddenSet = new Set<HomeCardId>(prefs.hidden)
  return prefs.order.filter((id) => !hiddenSet.has(id))
}

/** 返回指定卡片在 12 列 Dense Bento 网格中的当前生效列宽。 */
export function getHomeCardSpan(
  prefs: Pick<HomeLayoutPrefs, 'spans'>,
  cardId: HomeCardId,
): HomeCardSpan {
  const custom = prefs.spans[cardId]
  if (isAllowedSpanForCard(cardId, custom)) {
    return custom
  }
  return HOME_CARD_META[cardId].defaultSpan
}

/**
 * 按当前可见卡片集合与快速上手展示模式计算 /api/dashboard/summary 所需的最小 sections 子集。
 * 手动呼出快速上手时始终附带 onboarding，主动跳过时不请求 onboarding，隐藏全部总览卡片时跳过请求。
 */
export function computeRequiredSummarySections(
  visibleCardIds: readonly HomeCardId[],
  onboardingMode: OnboardingDisplayMode = 'auto',
): DashboardSummarySection[] {
  const sections = new Set<DashboardSummarySection>()
  let includeOnboarding = onboardingMode === 'shown'

  for (const cardId of visibleCardIds) {
    const required = CARD_SUMMARY_SECTIONS[cardId]
    if (required) {
      for (const section of required) {
        sections.add(section)
      }
    }
    if (
      onboardingMode === 'auto' &&
      (cardId === 'action-required' || cardId === 'business-overview')
    ) {
      includeOnboarding = true
    }
  }

  if (includeOnboarding) {
    sections.add('onboarding')
  }

  return [...sections].sort()
}

/** 在完整卡片顺序中按可见槽位移动目标卡片，跨过隐藏卡片时仍保持一次移动一个可见位置。 */
export function reorderHomeCardsByVisibleIndex(
  fullOrder: readonly HomeCardId[],
  visibleOrder: readonly HomeCardId[],
  fromVisibleIndex: number,
  toVisibleIndex: number,
): HomeCardId[] {
  if (
    fromVisibleIndex === toVisibleIndex ||
    fromVisibleIndex < 0 ||
    toVisibleIndex < 0 ||
    fromVisibleIndex >= visibleOrder.length ||
    toVisibleIndex >= visibleOrder.length
  ) {
    return [...fullOrder]
  }

  const movedId = visibleOrder[fromVisibleIndex]
  const targetId = visibleOrder[toVisibleIndex]
  if (!movedId || !targetId) {
    return [...fullOrder]
  }

  const next = fullOrder.filter((id) => id !== movedId)
  const targetIndex = next.indexOf(targetId)
  if (targetIndex === -1) {
    return [...fullOrder]
  }

  const insertIndex = fromVisibleIndex < toVisibleIndex ? targetIndex + 1 : targetIndex
  next.splice(insertIndex, 0, movedId)
  return next
}
