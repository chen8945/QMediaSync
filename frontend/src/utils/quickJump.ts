import type { RouteRecordNormalized } from 'vue-router'

export interface QuickJumpCandidate {
  path: string
  name: string
  title: string
  parentTitle: string
  description: string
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

/** 从路由表提取全部可跳转菜单项，自动解析中文标题与 meta.parent 父级分组名。 */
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

    candidates.push({
      path: record.path,
      name: routeName,
      title,
      parentTitle,
      description,
    })
  }

  return candidates
}

const scoreCandidate = (item: QuickJumpCandidate, rawQuery: string): number => {
  const title = item.title.toLowerCase()
  const parent = item.parentTitle.toLowerCase()
  const path = item.path.toLowerCase()
  const combined = `${parent} ${title} ${path}`
  const tokens = rawQuery.split(/\s+/).filter(Boolean)

  if (tokens.length === 0) return 1

  const allTokensSubstring = tokens.every(
    (token) => title.includes(token) || parent.includes(token) || path.includes(token),
  )
  if (allTokensSubstring) {
    if (title === rawQuery) return 100
    if (title.startsWith(rawQuery)) return 90
    if (title.includes(rawQuery)) return 80
    if (parent.includes(rawQuery)) return 70
    if (path.includes(rawQuery)) return 60
    return 50
  }

  const compactQuery = tokens.join('')
  if (isSubsequenceMatch(title, compactQuery)) return 40
  if (isSubsequenceMatch(combined, compactQuery)) return 25
  return 0
}

/** 对候选页面执行大小写不敏感的子串与模糊匹配，按相关性排序返回。 */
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
