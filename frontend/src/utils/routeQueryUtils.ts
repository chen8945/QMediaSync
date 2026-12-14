import type { LocationQuery, RouteLocationNormalizedLoaded, Router } from 'vue-router'

/**
 * 读取并校验路由 `status` 查询参数；命中白名单时返回对应筛选值，
 * 并立即通过 `router.replace` 剥离 `status` 参数，避免 KeepAlive 缓存页锁死筛选条件。
 */
export function consumeWhitelistedStatusQuery<T>(
  route: RouteLocationNormalizedLoaded | null,
  router: Router | null,
  allowedMap: Readonly<Record<string, T>>,
): T | undefined {
  if (!route) return undefined
  const raw = route.query?.status
  const rawValue = Array.isArray(raw) ? raw[0] : raw
  if (typeof rawValue !== 'string') return undefined

  const normalized = rawValue.trim()
  if (!Object.prototype.hasOwnProperty.call(allowedMap, normalized)) {
    return undefined
  }

  const matched = allowedMap[normalized]
  if (router) {
    const nextQuery: LocationQuery = { ...route.query }
    delete nextQuery.status
    void router.replace({
      path: route.path,
      query: nextQuery,
      hash: route.hash,
    })
  }
  return matched
}
