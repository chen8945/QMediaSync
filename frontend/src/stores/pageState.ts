import { defineStore } from 'pinia'
import { ref, watch } from 'vue'

type PageStatePrimitive = string | number | boolean | null

export interface FileManagerBreadcrumbItem {
  id: string
  name: string
  path: string
  is_directory?: boolean
}

export interface FileManagerPageContext {
  selectedAccountId: number | null
  pathItems: FileManagerBreadcrumbItem[]
}

export interface PageState {
  currentPage: number
  pageSize: number
  filters: Record<string, PageStatePrimitive>
  expandedRowKeys: string[]
  scrollTop: number
  fileManager?: FileManagerPageContext
}

type PageStateDefaults = Partial<Omit<PageState, 'filters'>> & {
  filters?: Record<string, PageStatePrimitive>
}

const storageKey = 'qmediasync-page-state'

function createPageStateMap(): Record<string, PageState> {
  return Object.create(null) as Record<string, PageState>
}

function createFilterMap(
  filters: Record<string, PageStatePrimitive> = {},
): Record<string, PageStatePrimitive> {
  const filterMap = Object.create(null) as Record<string, PageStatePrimitive>
  for (const [key, value] of Object.entries(filters)) {
    filterMap[key] = value
  }
  return filterMap
}

function hasOwnPageState(states: Record<string, PageState>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(states, key)
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function isPageStatePrimitive(value: unknown): value is PageStatePrimitive {
  return (
    typeof value === 'string' ||
    typeof value === 'number' ||
    typeof value === 'boolean' ||
    value === null
  )
}

function isValidAccountId(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
}

function normalizeFileManagerBreadcrumbItem(value: unknown): FileManagerBreadcrumbItem | null {
  if (!isRecord(value) || typeof value.name !== 'string') {
    return null
  }

  const id =
    typeof value.id === 'string'
      ? value.id
      : typeof value.id === 'number' && Number.isFinite(value.id)
        ? String(value.id)
        : ''
  const path = typeof value.path === 'string' ? value.path : value.name

  return {
    id,
    name: value.name,
    path,
    is_directory: typeof value.is_directory === 'boolean' ? value.is_directory : true,
  }
}

function normalizeFileManagerContext(value: unknown): FileManagerPageContext | undefined {
  if (!isRecord(value)) {
    return undefined
  }

  const selectedAccountId = isValidAccountId(value.selectedAccountId)
    ? value.selectedAccountId
    : null
  const pathItems = Array.isArray(value.pathItems)
    ? value.pathItems
        .map((item) => normalizeFileManagerBreadcrumbItem(item))
        .filter((item): item is FileManagerBreadcrumbItem => item !== null)
    : []

  return {
    selectedAccountId,
    pathItems,
  }
}

function isSameFileManagerContext(
  current: FileManagerPageContext | undefined,
  next: FileManagerPageContext,
): boolean {
  if (!current || current.selectedAccountId !== next.selectedAccountId) {
    return false
  }
  if (current.pathItems.length !== next.pathItems.length) {
    return false
  }
  return current.pathItems.every((item, index) => {
    const other = next.pathItems[index]
    return (
      item.id === other.id &&
      item.name === other.name &&
      item.path === other.path &&
      item.is_directory === other.is_directory
    )
  })
}

function createPageState(defaults: PageStateDefaults = {}): PageState {
  const state: PageState = {
    currentPage: defaults.currentPage ?? 1,
    pageSize: defaults.pageSize ?? 20,
    filters: createFilterMap(defaults.filters),
    expandedRowKeys: [...(defaults.expandedRowKeys ?? [])],
    scrollTop: defaults.scrollTop ?? 0,
  }
  if (defaults.fileManager !== undefined) {
    state.fileManager = normalizeFileManagerContext(defaults.fileManager) ?? {
      selectedAccountId: null,
      pathItems: [],
    }
  }
  return state
}

function safeGetSessionStorage(): Storage | null {
  try {
    return globalThis.sessionStorage ?? null
  } catch {
    return null
  }
}

export function clearPageStateStorage(): void {
  const storage = safeGetSessionStorage()
  if (!storage) {
    return
  }

  try {
    storage.removeItem(storageKey)
  } catch {
    // 页面状态缓存为 best-effort，storage 异常时降级为内存态。
  }
}

function normalizePageState(value: unknown): PageState | null {
  if (!isRecord(value)) {
    return null
  }

  const filters = createFilterMap()
  if (isRecord(value.filters)) {
    for (const [key, filterValue] of Object.entries(value.filters)) {
      if (isPageStatePrimitive(filterValue)) {
        filters[key] = filterValue
      }
    }
  }

  const fileManager = normalizeFileManagerContext(value.fileManager)

  return createPageState({
    currentPage: typeof value.currentPage === 'number' ? value.currentPage : undefined,
    pageSize: typeof value.pageSize === 'number' ? value.pageSize : undefined,
    filters,
    expandedRowKeys: Array.isArray(value.expandedRowKeys)
      ? value.expandedRowKeys.filter((rowKey): rowKey is string => typeof rowKey === 'string')
      : undefined,
    scrollTop: typeof value.scrollTop === 'number' ? value.scrollTop : undefined,
    ...(fileManager ? { fileManager } : {}),
  })
}

function normalizeStoredStates(value: unknown): Record<string, PageState> {
  if (!isRecord(value)) {
    return createPageStateMap()
  }

  const states = createPageStateMap()
  for (const [key, stateValue] of Object.entries(value)) {
    const state = normalizePageState(stateValue)
    if (state) {
      states[key] = state
    }
  }
  return states
}

function readStoredStates(): Record<string, PageState> {
  const storage = safeGetSessionStorage()
  if (!storage) {
    return createPageStateMap()
  }

  try {
    const rawValue = storage.getItem(storageKey)
    if (!rawValue) {
      return createPageStateMap()
    }
    return normalizeStoredStates(JSON.parse(rawValue))
  } catch {
    clearPageStateStorage()
    return createPageStateMap()
  }
}

export const usePageStateStore = defineStore('page-state', () => {
  const initialStates = readStoredStates()
  const states = ref<Record<string, PageState>>(initialStates)
  let lastSerialized = Object.keys(initialStates).length > 0 ? JSON.stringify(initialStates) : ''

  const peekPageState = (key: string): PageState | undefined =>
    hasOwnPageState(states.value, key) ? states.value[key] : undefined

  const getPageState = (key: string, defaults: PageStateDefaults = {}) => {
    if (!hasOwnPageState(states.value, key)) {
      states.value[key] = createPageState(defaults)
    }
    return states.value[key]
  }

  const setPagination = (key: string, currentPage: number, pageSize: number) => {
    const state = getPageState(key)
    if (state.currentPage === currentPage && state.pageSize === pageSize) {
      return
    }
    state.currentPage = currentPage
    state.pageSize = pageSize
  }

  const setFilter = (key: string, name: string, value: PageStatePrimitive) => {
    const state = getPageState(key)
    if (
      Object.prototype.hasOwnProperty.call(state.filters, name) &&
      state.filters[name] === value
    ) {
      return
    }
    state.filters[name] = value
  }

  const setExpandedRowKeys = (key: string, rowKeys: string[]) => {
    const state = getPageState(key)
    const nextKeys = [...new Set(rowKeys)]
    if (
      state.expandedRowKeys.length === nextKeys.length &&
      state.expandedRowKeys.every((rowKey, index) => rowKey === nextKeys[index])
    ) {
      return
    }
    state.expandedRowKeys = nextKeys
  }

  const pruneExpandedRowKeys = (key: string, existingRowKeys: string[]) => {
    const existing = new Set(existingRowKeys)
    const state = getPageState(key)
    const nextKeys = state.expandedRowKeys.filter((rowKey) => existing.has(rowKey))
    if (nextKeys.length === state.expandedRowKeys.length) {
      return
    }
    state.expandedRowKeys = nextKeys
  }

  const setScrollTop = (key: string, scrollTop: number) => {
    const state = getPageState(key)
    if (state.scrollTop === scrollTop) {
      return
    }
    state.scrollTop = scrollTop
  }

  const setFileManagerContext = (key: string, context: FileManagerPageContext) => {
    const state = getPageState(key)
    const normalized = normalizeFileManagerContext(context) ?? {
      selectedAccountId: null,
      pathItems: [],
    }
    if (isSameFileManagerContext(state.fileManager, normalized)) {
      return
    }
    state.fileManager = normalized
  }

  const clearAllStates = () => {
    states.value = createPageStateMap()
    lastSerialized = ''
    clearPageStateStorage()
  }

  watch(
    states,
    (value) => {
      if (Object.keys(value).length === 0) {
        if (lastSerialized !== '') {
          lastSerialized = ''
          clearPageStateStorage()
        }
        return
      }

      const serialized = JSON.stringify(value)
      if (serialized === lastSerialized) {
        return
      }

      const storage = safeGetSessionStorage()
      if (!storage) {
        return
      }

      try {
        storage.setItem(storageKey, serialized)
        lastSerialized = serialized
      } catch {
        // 页面状态缓存写入失败不应影响页面状态更新。
      }
    },
    { deep: true },
  )

  return {
    peekPageState,
    getPageState,
    setPagination,
    setFilter,
    setExpandedRowKeys,
    pruneExpandedRowKeys,
    setScrollTop,
    setFileManagerContext,
    clearAllStates,
  }
})
