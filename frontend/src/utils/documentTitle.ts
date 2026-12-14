const APP_TITLE_SUFFIX = 'QMediaSync'
const DEFAULT_ACTIVE_TASK_LABEL = '运行中'
const AUTH_ISOLATED_ROUTE_NAMES = new Set(['login', 'setup', 'init'])

let routeBaseTitle = ''
let activeTaskCount = 0
let activeTaskLabel = DEFAULT_ACTIVE_TASK_LABEL

const formatBaseTitle = (title: string): string => {
  const trimmed = title.trim()
  if (!trimmed) return APP_TITLE_SUFFIX
  if (trimmed === APP_TITLE_SUFFIX || trimmed.endsWith(` - ${APP_TITLE_SUFFIX}`)) {
    return trimmed
  }
  return `${trimmed} - ${APP_TITLE_SUFFIX}`
}

const normalizeCount = (count: number): number => {
  if (!Number.isFinite(count) || count <= 0) return 0
  return Math.floor(count)
}

/** 判断路由名是否属于认证隔离页（登录、初始化等）。 */
export function isAuthIsolatedRoute(routeName: unknown): boolean {
  return typeof routeName === 'string' && AUTH_ISOLATED_ROUTE_NAMES.has(routeName)
}

/** 根据当前路由基准标题与活跃任务数计算并同步浏览器标签页标题。 */
export function syncDocumentTitle(): string {
  const base = routeBaseTitle || APP_TITLE_SUFFIX
  const nextTitle = activeTaskCount > 0 ? `(${activeTaskCount}) ${activeTaskLabel} · ${base}` : base
  if (typeof document !== 'undefined') {
    document.title = nextTitle
  }
  return nextTitle
}

/** 仅在导航完成后更新路由基准标题并同步标签页标题。 */
export function setRouteDocumentTitle(baseTitle: string): string {
  const trimmed = baseTitle.trim()
  if (!trimmed) {
    return typeof document !== 'undefined' ? document.title : APP_TITLE_SUFFIX
  }
  routeBaseTitle = formatBaseTitle(trimmed)
  return syncDocumentTitle()
}

/** 更新全局活跃后台任务数量与状态标签，并同步标签页标题。 */
export function setActiveTaskTitleCount(count: number, label?: string): string {
  const prevCount = activeTaskCount
  const nextCount = normalizeCount(count)
  const nextLabel =
    nextCount > 0 ? label?.trim() || DEFAULT_ACTIVE_TASK_LABEL : DEFAULT_ACTIVE_TASK_LABEL

  activeTaskCount = nextCount
  activeTaskLabel = nextLabel

  // 尚未由路由初始化且计数本就为 0 时不改写 document.title，避免无关场景覆盖默认标题。
  if (prevCount === 0 && nextCount === 0 && !routeBaseTitle) {
    return typeof document !== 'undefined' ? document.title : APP_TITLE_SUFFIX
  }
  return syncDocumentTitle()
}

/** 在登出或进入认证隔离页时清零任务计数并恢复当前路由标题。 */
export function clearActiveTaskTitleCount(): void {
  const hadActive = activeTaskCount > 0
  activeTaskCount = 0
  activeTaskLabel = DEFAULT_ACTIVE_TASK_LABEL
  if (hadActive) {
    syncDocumentTitle()
  }
}

/** 重置标题管理器全部内存状态，用于测试隔离或会话彻底清理。 */
export function resetDocumentTitleState(options?: { sync?: boolean }): void {
  routeBaseTitle = ''
  activeTaskCount = 0
  activeTaskLabel = DEFAULT_ACTIVE_TASK_LABEL
  if (options?.sync) {
    syncDocumentTitle()
  }
}
