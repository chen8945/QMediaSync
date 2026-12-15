import type { DashboardSummarySection } from '@/api/dashboard'

export const HOME_LAYOUT_STORAGE_KEY = 'qms:home-layout:v1'

export type HomeCardId =
  | 'announcement'
  | 'action-required'
  | 'business-overview'
  | 'v115-monitor'
  | 'recent-activities'
  | 'upcoming-schedules'
  | 'version'
  | 'usage-tips'

export type OnboardingDisplayMode = 'auto' | 'shown' | 'dismissed'

export type HomeCardSpan = 4 | 6 | 8 | 12

export interface HomeCardMeta {
  id: HomeCardId
  label: string
  editHint?: string
}

export const DEFAULT_HOME_CARD_ORDER: readonly HomeCardId[] = Object.freeze([
  'announcement',
  'action-required',
  'business-overview',
  'v115-monitor',
  'recent-activities',
  'upcoming-schedules',
  'version',
  'usage-tips',
])

export const HOME_CARD_META: Readonly<Record<HomeCardId, HomeCardMeta>> = Object.freeze({
  announcement: {
    id: 'announcement',
    label: '系统公告',
    editHint: '有公告时显示',
  },
  'action-required': {
    id: 'action-required',
    label: '需要处理',
    editHint: '有异常时自动出现',
  },
  'business-overview': {
    id: 'business-overview',
    label: '业务总览',
  },
  'v115-monitor': {
    id: 'v115-monitor',
    label: '115 接口监控',
  },
  'recent-activities': {
    id: 'recent-activities',
    label: '最近活动',
  },
  'upcoming-schedules': {
    id: 'upcoming-schedules',
    label: '即将运行',
  },
  version: {
    id: 'version',
    label: '系统信息',
  },
  'usage-tips': {
    id: 'usage-tips',
    label: '使用提示',
  },
})

export interface HomeLayoutPrefs {
  order: HomeCardId[]
  hidden: HomeCardId[]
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
})

const isHomeCardId = (value: unknown): value is HomeCardId =>
  typeof value === 'string' && VALID_CARD_ID_SET.has(value)

const isOnboardingDisplayMode = (value: unknown): value is OnboardingDisplayMode =>
  typeof value === 'string' && VALID_ONBOARDING_MODES.has(value)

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
    onboardingMode: 'auto',
  }
}

/** 将任意反序列化结果收敛到合法卡片白名单，自动补全新增卡片并去除重复或非法项。 */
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

  const onboardingMode: OnboardingDisplayMode = isOnboardingDisplayMode(record.onboardingMode)
    ? record.onboardingMode
    : 'auto'

  return { order, hidden, onboardingMode }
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

export function resetHomeLayoutPrefs(): HomeLayoutPrefs {
  const defaults = createDefaultHomeLayoutPrefs()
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
  if (prefs.onboardingMode !== 'auto') return false
  if (prefs.hidden.length > 0) return false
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

/**
 * 计算 12 列网格下每张可见卡片的栅格列宽：
 * - 「最近活动」与「即将运行」相邻时按 6 + 6 并排；
 * - 「系统信息」与「使用提示」相邻时按 4 + 8（互换后自动 8 + 4）并排；
 * - 其余卡片及拆开后的卡片自动占满 12 列。
 */
export function computeHomeCardSpans(
  visibleCardIds: readonly HomeCardId[],
): Partial<Record<HomeCardId, HomeCardSpan>> {
  const spans: Partial<Record<HomeCardId, HomeCardSpan>> = {}
  for (const id of visibleCardIds) {
    spans[id] = 12
  }

  const activitiesIndex = visibleCardIds.indexOf('recent-activities')
  const schedulesIndex = visibleCardIds.indexOf('upcoming-schedules')
  if (
    activitiesIndex !== -1 &&
    schedulesIndex !== -1 &&
    Math.abs(activitiesIndex - schedulesIndex) === 1
  ) {
    spans['recent-activities'] = 6
    spans['upcoming-schedules'] = 6
  }

  const versionIndex = visibleCardIds.indexOf('version')
  const tipsIndex = visibleCardIds.indexOf('usage-tips')
  if (versionIndex !== -1 && tipsIndex !== -1 && Math.abs(versionIndex - tipsIndex) === 1) {
    spans.version = 4
    spans['usage-tips'] = 8
  }

  return spans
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
