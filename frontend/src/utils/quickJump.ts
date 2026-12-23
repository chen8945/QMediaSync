import type { RouteRecordNormalized } from 'vue-router'
import type { QuickJumpSettingItem } from '@/utils/quickJumpSettings'

export type QuickJumpCandidateKind = 'page' | 'setting' | 'action'

export type QuickJumpActionId = 'open-runtime-log'

export interface QuickJumpCandidate {
  id: string
  kind: QuickJumpCandidateKind
  path: string
  name: string
  title: string
  parentTitle: string
  description: string
  iconName?: string
  hash?: string
  settingLabel?: string
  actionId?: QuickJumpActionId
  keywords?: readonly string[]
}

export const QUICK_JUMP_ACTIONS: readonly QuickJumpCandidate[] = [
  {
    id: 'action:runtime-log',
    kind: 'action',
    path: '',
    name: 'runtime-log',
    title: '运行日志',
    parentTitle: '全局工具',
    description: '打开实时系统运行日志弹窗',
    iconName: 'Document',
    actionId: 'open-runtime-log',
    keywords: ['log', 'logs', 'app.log', '日志', '实时日志', '查看日志', '运行日志'],
  },
] as const

export interface HighlightSegment {
  text: string
  matched: boolean
}

const isSubsequenceMatch = (text: string, query: string): boolean => {
  if (!query) return true
  let queryIndex = 0
  for (let i = 0; i < text.length && queryIndex < query.length; i += 1) {
    if (text[i] === query[queryIndex]) {
      queryIndex += 1
    }
  }
  return queryIndex === query.length
}

/** 从路由表提取全部可跳转菜单项，自动解析中文标题、图标与 meta.parent 父级分组名。 */
export function buildQuickJumpCandidates(
  routes: readonly RouteRecordNormalized[],
): QuickJumpCandidate[] {
  const menuRoutes = routes.filter((record) => record.meta?.showInMenu === true)
  const titleByName = new Map<string, string>()
  const parentNamesWithChildren = new Set<string>()

  for (const record of menuRoutes) {
    if (typeof record.name === 'string' && typeof record.meta?.title === 'string') {
      titleByName.set(record.name, record.meta.title.trim())
    }
    if (typeof record.meta?.parent === 'string' && record.meta.parent.trim()) {
      parentNamesWithChildren.add(record.meta.parent.trim())
    }
  }

  const seenPaths = new Set<string>()
  const candidates: QuickJumpCandidate[] = []

  for (const record of menuRoutes) {
    const routeName = typeof record.name === 'string' ? record.name : ''
    const isParentRedirectContainer =
      Boolean(record.redirect) && routeName !== '' && parentNamesWithChildren.has(routeName)
    if (isParentRedirectContainer) continue

    const title = typeof record.meta?.title === 'string' ? record.meta.title.trim() : ''
    if (!title || seenPaths.has(record.path)) continue

    seenPaths.add(record.path)
    const parentKey = typeof record.meta?.parent === 'string' ? record.meta.parent.trim() : ''
    const parentTitle = parentKey ? (titleByName.get(parentKey) ?? '') : ''
    const description =
      typeof record.meta?.page?.description === 'string' ? record.meta.page.description.trim() : ''
    const pageIcon = typeof record.meta?.page?.icon === 'string' ? record.meta.page.icon.trim() : ''
    const routeIcon = typeof record.meta?.icon === 'string' ? record.meta.icon.trim() : ''

    candidates.push({
      id: `page:${record.path}`,
      kind: 'page',
      path: record.path,
      name: routeName,
      title,
      parentTitle,
      description,
      iconName: pageIcon || routeIcon || undefined,
    })
  }

  return candidates
}

/** 将声明式设置项索引转换为统一快速跳转候选结构。 */
export function buildQuickJumpSettingCandidates(
  items: readonly QuickJumpSettingItem[],
): QuickJumpCandidate[] {
  return items.map((item) => ({
    id: item.id,
    kind: 'setting',
    path: item.routePath,
    name: item.id,
    title: item.title,
    parentTitle: item.group,
    description: '',
    iconName: 'Setting',
    hash: item.hash,
    settingLabel: item.settingLabel || undefined,
    keywords: item.keywords,
  }))
}

const scoreCandidate = (item: QuickJumpCandidate, rawQuery: string): number => {
  const title = item.title.toLowerCase()
  const parent = item.parentTitle.toLowerCase()
  const path = item.hash ? `${item.path}#${item.hash}`.toLowerCase() : item.path.toLowerCase()
  const keywords = (item.keywords ?? []).map((kw) => kw.toLowerCase())
  const settingLabel = (item.settingLabel ?? '').toLowerCase()
  const combined = `${parent} ${title} ${settingLabel} ${keywords.join(' ')} ${path}`
  const tokens = rawQuery.split(/\s+/).filter(Boolean)

  if (tokens.length === 0) return 1

  const tokenMatchesField = (token: string) =>
    title.includes(token) ||
    parent.includes(token) ||
    settingLabel.includes(token) ||
    path.includes(token) ||
    keywords.some((kw) => kw.includes(token))

  const allTokensSubstring = tokens.every(tokenMatchesField)
  if (allTokensSubstring) {
    const kindBoost = item.kind === 'page' ? 3 : 0
    if (title === rawQuery) return 120 + kindBoost
    if (title.startsWith(rawQuery)) return 105 + kindBoost
    if (title.includes(rawQuery)) return 90 + kindBoost
    if (settingLabel === rawQuery) return 88
    if (settingLabel.includes(rawQuery)) return 84
    if (keywords.some((kw) => kw === rawQuery)) return 82
    if (keywords.some((kw) => kw.startsWith(rawQuery))) return 76
    if (keywords.some((kw) => kw.includes(rawQuery))) return 72
    if (parent.includes(rawQuery)) return 65 + kindBoost
    if (path.includes(rawQuery)) return 55 + kindBoost
    return 50 + kindBoost
  }

  const compactQuery = tokens.join('')
  if (isSubsequenceMatch(title, compactQuery)) return 40
  if (isSubsequenceMatch(combined, compactQuery)) return 25
  return 0
}

/** 对候选页面与设置项执行大小写不敏感的子串、关键词与模糊匹配，按相关性排序返回。 */
export function filterQuickJumpCandidates(
  candidates: readonly QuickJumpCandidate[],
  rawQuery: string,
): QuickJumpCandidate[] {
  const normalized = rawQuery.trim().toLowerCase()
  if (!normalized) {
    return [...candidates]
  }

  return candidates
    .map((item, index) => ({ item, index, score: scoreCandidate(item, normalized) }))
    .filter((entry) => entry.score > 0)
    .sort((a, b) => b.score - a.score || a.index - b.index)
    .map((entry) => entry.item)
}

/** 将标题按查询词切分为纯文本片段，用于无 v-html 的高亮渲染。 */
export function splitHighlightSegments(text: string, rawQuery: string): HighlightSegment[] {
  const normalized = rawQuery.trim().toLowerCase()
  if (!normalized || !text) {
    return [{ text, matched: false }]
  }

  const lower = text.toLowerCase()
  const tokens = [
    ...new Set(
      [normalized, ...normalized.split(/\s+/).filter((token) => token.length > 0)].sort(
        (a, b) => b.length - a.length,
      ),
    ),
  ]

  const ranges: Array<[number, number]> = []
  for (const token of tokens) {
    let cursor = 0
    while (cursor < lower.length) {
      const idx = lower.indexOf(token, cursor)
      if (idx === -1) break
      ranges.push([idx, idx + token.length])
      cursor = idx + token.length
    }
    if (ranges.length > 0 && token === normalized) {
      break
    }
  }

  if (ranges.length === 0) {
    return [{ text, matched: false }]
  }

  ranges.sort((a, b) => a[0] - b[0] || b[1] - a[1])
  const merged: Array<[number, number]> = []
  for (const [start, end] of ranges) {
    const last = merged[merged.length - 1]
    if (!last || start > last[1]) {
      merged.push([start, end])
    } else if (end > last[1]) {
      last[1] = end
    }
  }

  const segments: HighlightSegment[] = []
  let pos = 0
  for (const [start, end] of merged) {
    if (start > pos) {
      segments.push({ text: text.slice(pos, start), matched: false })
    }
    segments.push({ text: text.slice(start, end), matched: true })
    pos = end
  }
  if (pos < text.length) {
    segments.push({ text: text.slice(pos), matched: false })
  }
  return segments
}
