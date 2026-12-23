import {
  computed,
  inject,
  nextTick,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  watch,
  type Ref,
} from 'vue'
import { routeLocationKey, routerKey } from 'vue-router'
import type { TableInstance } from 'element-plus'
import type { AxiosInstance } from 'axios'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { useDelayedFlag } from '@/composables/useDelayedFlag'
import { useDeviceType } from '@/composables/useDeviceType'
import { useOperationContext } from '@/composables/useOperationContext'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { useQueueMutations, type QueueSnapshotResult } from '@/composables/useQueueMutations'
import { useRealtimeEvent, type RealtimeEventType } from '@/composables/useRealtimeEvents'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { useVirtualTooltip } from '@/composables/useVirtualTooltip'
import { usePageStateStore } from '@/stores/pageState'
import {
  canPauseQueue,
  canResumeQueue,
  emptyQueueStatusSnapshot,
  hasActiveQueueTasks,
  normalizeQueueStatusSnapshot,
  removePendingQueueRows,
  type QueueStatusSnapshot,
} from '@/utils/queueStatusUtils'
import { consumeWhitelistedStatusQuery } from '@/utils/routeQueryUtils'

export interface TransferQueueTaskBase {
  id: number | string
  status: number
}

export interface TransferQueueListResponse<TTask extends TransferQueueTaskBase> {
  list?: TTask[] | null
  total: number
  queue_status?: unknown
}

export interface UseTransferQueuePageOptions<
  TTask extends TransferQueueTaskBase,
  TListResponse extends TransferQueueListResponse<TTask>,
> {
  pageKey: string
  queueType: 'upload' | 'download'
  taskLabel: string
  fetchList: (
    http: AxiosInstance,
    params: { page: number; page_size: number; status: number },
  ) => Promise<TListResponse>
  fetchStatus: (http: AxiosInstance) => Promise<unknown>
  getActiveCount: (data: TListResponse) => number
  isTaskActive: (task: TTask) => boolean
  listErrorFallback: string
  statusErrorFallback: string
  statusChangedEvent: RealtimeEventType
  queueChangedEvent: RealtimeEventType
  getActiveTable: (isMobile: boolean) => TableInstance | null | undefined
  getScrollContainer: (() => HTMLElement | null) | Readonly<Ref<HTMLElement | null>>
  statusQueryMap?: Readonly<Record<string, number>>
  onQueueChangedPatch?: (data: Record<string, unknown>) => boolean
  shouldRefreshAfterInFlightPatch?: (data: Record<string, unknown>) => boolean
}

export interface QueueTooltipSection {
  label: string
  value: string
}

interface QueueCellTooltipPayload {
  content: string
  sections?: QueueTooltipSection[]
}

export function useTransferQueuePage<
  TTask extends TransferQueueTaskBase,
  TListResponse extends TransferQueueListResponse<TTask>,
>(options: UseTransferQueuePageOptions<TTask, TListResponse>) {
  const http = useHttpClient()
  const route = inject(routeLocationKey, null)
  const router = inject(routerKey, null)
  const pageStateStore = usePageStateStore()
  const pageState = pageStateStore.getPageState(options.pageKey, {
    currentPage: 1,
    pageSize: 20,
    filters: { status: -1 },
  })
  const { hasLoaded, initialLoading, backgroundRefreshing, isRefreshing, runRefresh } =
    useBackgroundRefresh()
  usePageScrollRestore({
    pageKey: options.pageKey,
    getScrollContainer: options.getScrollContainer,
    isReady: () => hasLoaded.value,
  })
  const queueData = ref<TTask[]>([]) as Ref<TTask[]>
  const queryLoading = ref(false)
  const isInitialMaskPending = computed(
    () => initialLoading.value || (queryLoading.value && queueData.value.length === 0),
  )
  const showInitialLoading = useDelayedFlag(isInitialMaskPending)
  const isQueryRefreshing = computed(() => queryLoading.value && queueData.value.length > 0)
  const total = ref(0)
  const activeCount = ref(0)
  const queueStatusSnapshot = ref<QueueStatusSnapshot>(emptyQueueStatusSnapshot())

  const remainingTasks = computed(
    () => queueStatusSnapshot.value.pending + queueStatusSnapshot.value.processing,
  )
  const canPauseAllTasks = computed(() => canPauseQueue(queueStatusSnapshot.value))
  const canResumeAllTasks = computed(() => canResumeQueue(queueStatusSnapshot.value))
  const { isMobile: isMobileView } = useDeviceType()
  const queueControlSize = computed<'small' | 'default'>(() =>
    isMobileView.value ? 'small' : 'default',
  )

  const currentPage = computed({
    get: () => pageState.currentPage,
    set: (value) => pageStateStore.setPagination(options.pageKey, value, pageState.pageSize),
  })
  const pageSize = computed({
    get: () => pageState.pageSize,
    set: (value) => pageStateStore.setPagination(options.pageKey, pageState.currentPage, value),
  })
  const statusFilter = computed({
    get: () => Number(pageState.filters.status ?? -1),
    set: (value) => pageStateStore.setFilter(options.pageKey, 'status', value),
  })
  const hasActiveQueueWork = computed(
    () =>
      hasActiveQueueTasks(queueStatusSnapshot.value) ||
      activeCount.value > 0 ||
      queueData.value.some(options.isTaskActive),
  )

  const refreshTimer = ref<number | null>(null)
  const pendingQueueDataRefresh = ref(false)
  let queueDataRefreshPromise: Promise<QueueSnapshotResult> | null = null
  let isPageActive = false
  const queueDataRequestGate = useActiveRequestGate({ isActive: () => isPageActive })
  const queueStatusRequestGate = useActiveRequestGate({ isActive: () => isPageActive })
  const {
    start: startQueueMutationContext,
    isCurrent: isQueueMutationContextCurrent,
    finish: finishQueueMutationContext,
  } = useOperationContext({ isActive: () => isPageActive })

  const {
    active: virtualCellTooltip,
    show: showVirtualTooltip,
    hide: hideCellTooltip,
    clear: clearCellTooltip,
  } = useVirtualTooltip<QueueCellTooltipPayload>({
    clearOn: [isMobileView, currentPage, pageSize, statusFilter],
    pruneOn: queueData,
  })

  const activeCellTooltip = computed<{
    trigger: HTMLElement
    content: string
    sections?: QueueTooltipSection[]
  } | null>(() =>
    virtualCellTooltip.value
      ? {
          trigger: virtualCellTooltip.value.trigger,
          content: virtualCellTooltip.value.data.content,
          sections: virtualCellTooltip.value.data.sections,
        }
      : null,
  )

  const showCellTooltip = (event: Event, content: string, sections?: QueueTooltipSection[]) => {
    if (isQueryRefreshing.value) {
      clearCellTooltip()
      return
    }
    const normalized = content.trim()
    if (!normalized) {
      clearCellTooltip()
      return
    }
    showVirtualTooltip(event, {
      content: normalized,
      sections: sections && sections.length > 0 ? sections : undefined,
    })
  }

  const getDetailRegionId = (task: TTask): string =>
    `queue-${options.queueType}-task-${encodeURIComponent(String(task.id))}-details`

  const isRowExpanded = (task: TTask): boolean =>
    pageState.expandedRowKeys.includes(String(task.id))

  const getQueueRowClassName = ({ row }: { row: TTask }): string =>
    isRowExpanded(row) ? 'queue-row--expanded' : ''

  const getExpandButtonLabel = (task: TTask): string =>
    `${isRowExpanded(task) ? '收起' : '展开'}${options.taskLabel} ${task.id} 详情`

  const toggleRowExpansion = (task: TTask) => {
    if (isQueryRefreshing.value) {
      return
    }
    options.getActiveTable(isMobileView.value)?.toggleRowExpansion(task, !isRowExpanded(task))
  }

  const handleQueueRowClick = (row: TTask, _column: unknown, event: Event) => {
    if (isQueryRefreshing.value) {
      return
    }
    const target = event?.target as HTMLElement | null
    if (
      target?.closest(
        'button, a, input, textarea, select, label, .el-button, .el-checkbox, .el-switch, .el-select',
      )
    ) {
      return
    }
    if (typeof window !== 'undefined' && window.getSelection?.()?.toString()) {
      return
    }
    toggleRowExpansion(row)
  }

  const handleExpandChange = (_row: TTask, expandedRows: TTask[]) => {
    pageStateStore.setExpandedRowKeys(
      options.pageKey,
      expandedRows.map((item) => String(item.id)),
    )
  }

  const pruneExpandedRowsAfterLoad = () => {
    pageStateStore.setExpandedRowKeys(
      options.pageKey,
      retainExistingKeys(pageState.expandedRowKeys, queueData.value, (row) => row.id),
    )
  }

  const removeQueueRowByTaskId = (taskId: string | number | undefined): boolean => {
    if (taskId === undefined) {
      return false
    }
    const beforeCount = queueData.value.length
    queueData.value = queueData.value.filter((task) => String(task.id) !== String(taskId))
    const removed = beforeCount - queueData.value.length
    if (removed > 0) {
      total.value = Math.max(0, total.value - removed)
      pruneExpandedRowsAfterLoad()
      clearCellTooltip()
      return true
    }
    return false
  }

  const startAutoRefresh = () => {
    if (refreshTimer.value || !hasActiveQueueWork.value || document.hidden) {
      return
    }

    refreshTimer.value = window.setInterval(() => {
      if (!document.hidden && hasActiveQueueWork.value) {
        void loadQueueData()
      }
      if (!hasActiveQueueWork.value) {
        stopAutoRefresh()
      }
    }, 5000)
  }

  const stopAutoRefresh = () => {
    if (refreshTimer.value) {
      clearInterval(refreshTimer.value)
      refreshTimer.value = null
    }
  }

  const syncAutoRefresh = () => {
    if (hasActiveQueueWork.value) {
      startAutoRefresh()
    } else {
      stopAutoRefresh()
    }
  }

  const loadQueueData = async (allowPageClamp = true): Promise<QueueSnapshotResult> => {
    if (!isPageActive) {
      return { status: 'stale' }
    }

    if (isRefreshing.value) {
      pendingQueueDataRefresh.value = true
      return queueDataRefreshPromise ?? { status: 'stale' }
    }

    const requestId = queueDataRequestGate.next()

    const refreshPromise = (async () => {
      let loaded: QueueSnapshotResult = { status: 'stale' }
      let clampReload = false
      try {
        await runRefresh<boolean>(async () => {
          try {
            const requestedPage = currentPage.value
            const requestedPageSize = Math.max(1, pageSize.value)
            const data = await options.fetchList(http, {
              page: requestedPage,
              page_size: requestedPageSize,
              status: statusFilter.value,
            })

            if (!queueDataRequestGate.isCurrent(requestId)) {
              loaded = { status: 'stale' }
              return false
            }

            if (data.total <= 0) {
              if (currentPage.value > 1) {
                currentPage.value = 1
              }
            } else if (allowPageClamp && (requestedPage - 1) * requestedPageSize >= data.total) {
              const clampedPage = Math.max(1, Math.ceil(data.total / requestedPageSize))
              if (clampedPage !== currentPage.value) {
                currentPage.value = clampedPage
                clampReload = true
                loaded = { status: 'stale' }
                return false
              }
            }

            const rows = data.list || []
            queueData.value = mergeStableList(queueData.value, rows, (row) => row.id)
            total.value = data.total
            activeCount.value = options.getActiveCount(data)
            queueStatusSnapshot.value = normalizeQueueStatusSnapshot(
              data.queue_status,
              queueStatusSnapshot.value.running,
            )
            pruneExpandedRowsAfterLoad()
            syncAutoRefresh()
            queryLoading.value = false
            loaded = { status: 'loaded' }
            return true
          } catch (error) {
            if (!queueDataRequestGate.isCurrent(requestId)) {
              loaded = { status: 'stale' }
              return false
            }
            // 操作后的刷新由协调器报告，避免先报加载失败再重复报快照失败。
            const parsed = isReloadingQueueSnapshot.value
              ? parseHttpError(error, {
                  fallbackMessage: options.listErrorFallback,
                })
              : notifyHttpError(error, options.listErrorFallback, {
                  fallbackMessage: options.listErrorFallback,
                })
            queryLoading.value = false
            loaded = { status: 'failed', error: parsed }
            return false
          }
        })
      } finally {
        if ((pendingQueueDataRefresh.value || clampReload) && isPageActive) {
          const shouldAllowClamp = pendingQueueDataRefresh.value
          pendingQueueDataRefresh.value = false
          loaded = await loadQueueData(shouldAllowClamp)
        }
        queryLoading.value = false
      }
      return loaded
    })()
    queueDataRefreshPromise = refreshPromise
    try {
      return await refreshPromise
    } finally {
      if (queueDataRefreshPromise === refreshPromise) queueDataRefreshPromise = null
    }
  }

  const refreshQueue = () => {
    void loadQueueData()
  }

  const loadQueueStatus = async (): Promise<QueueSnapshotResult> => {
    const requestId = queueStatusRequestGate.next()

    try {
      const data = await options.fetchStatus(http)

      if (!queueStatusRequestGate.isCurrent(requestId)) {
        return { status: 'stale' }
      }

      queueStatusSnapshot.value = normalizeQueueStatusSnapshot(
        data,
        queueStatusSnapshot.value.running,
      )
      return { status: 'loaded' }
    } catch (error) {
      if (!queueStatusRequestGate.isCurrent(requestId)) {
        return { status: 'stale' }
      }
      const parsed = parseHttpError(error, {
        fallbackMessage: options.statusErrorFallback,
      })
      if (parsed.shouldNotify && !isReloadingQueueSnapshot.value) {
        console.error(options.statusErrorFallback, parsed.diagnostics)
      }
      return { status: 'failed', error: parsed }
    }
  }

  const {
    isQueueMutationPending,
    isReloadingQueueSnapshot,
    clearQueue: runClearQueue,
    runMutation,
  } = useQueueMutations({
    reloadQueue: () => {
      queueDataRequestGate.invalidate()
      return loadQueueData()
    },
    reloadQueueStatus: loadQueueStatus,
    isContextCurrent: isQueueMutationContextCurrent,
    startContext: startQueueMutationContext,
    finishContext: finishQueueMutationContext,
    onClearPendingSuccess: () => {
      const beforeCount = queueData.value.length
      queueData.value = removePendingQueueRows(queueData.value)
      const removedCount = beforeCount - queueData.value.length
      total.value = Math.max(0, total.value - removedCount)
      queueStatusSnapshot.value = {
        ...queueStatusSnapshot.value,
        pending: 0,
        total: Math.max(0, queueStatusSnapshot.value.total - removedCount),
      }
    },
  })

  const handleSizeChange = (val: number) => {
    pageSize.value = val
    currentPage.value = 1
    clearCellTooltip()
    queryLoading.value = true
    queueDataRequestGate.invalidate()
    void loadQueueData()
  }

  const handleCurrentChange = (val: number) => {
    currentPage.value = val
    clearCellTooltip()
    queryLoading.value = true
    queueDataRequestGate.invalidate()
    void loadQueueData()
  }

  const handleStatusChange = (val: number) => {
    statusFilter.value = val
    currentPage.value = 1
    clearCellTooltip()
    queryLoading.value = true
    queueDataRequestGate.invalidate()
    void loadQueueData()
  }

  const applyRouteStatusQuery = (): boolean => {
    if (!options.statusQueryMap) return false
    const matched = consumeWhitelistedStatusQuery(route, router, options.statusQueryMap)
    if (matched === undefined) return false
    statusFilter.value = matched
    currentPage.value = 1
    clearCellTooltip()
    return true
  }

  const activateQueuePage = () => {
    if (isPageActive) {
      return
    }
    applyRouteStatusQuery()
    isPageActive = true
    void loadQueueData()
    void loadQueueStatus()
    startAutoRefresh()
  }

  watch(
    () => route?.query?.status,
    () => {
      if (!isPageActive) return
      if (applyRouteStatusQuery()) {
        queryLoading.value = true
        queueDataRequestGate.invalidate()
        void loadQueueData()
      }
    },
  )

  const deactivateQueuePage = () => {
    if (!isPageActive) {
      return
    }
    isPageActive = false
    queryLoading.value = false
    pendingQueueDataRefresh.value = false
    stopAutoRefresh()
  }

  useRealtimeEvent(
    options.statusChangedEvent,
    (data) => {
      if (typeof data.running === 'boolean') {
        queueStatusSnapshot.value = {
          ...queueStatusSnapshot.value,
          running: data.running,
        }
      }
      if (isPageActive && !document.hidden) {
        void loadQueueData()
      }
    },
    () => {
      if (isPageActive && !document.hidden) void loadQueueData()
    },
  )

  useRealtimeEvent(options.queueChangedEvent, (data) => {
    if (!isPageActive || document.hidden) {
      return
    }
    if (options.onQueueChangedPatch?.(data)) {
      if (isRefreshing.value && options.shouldRefreshAfterInFlightPatch?.(data)) {
        pendingQueueDataRefresh.value = true
      }
      syncAutoRefresh()
      return
    }
    void loadQueueData()
  })

  const handleQueueVisibilityChange = () => {
    if (!isPageActive || document.hidden) {
      stopAutoRefresh()
      return
    }
    if (hasActiveQueueWork.value) startAutoRefresh()
    void loadQueueData()
  }

  onMounted(() => {
    document.addEventListener('visibilitychange', handleQueueVisibilityChange)
    activateQueuePage()
  })

  onActivated(() => {
    activateQueuePage()
    if (queueData.value.length > 0) {
      pageStateStore.pruneExpandedRowKeys(
        options.pageKey,
        queueData.value.map((row) => String(row.id)),
      )
    }
    nextTick(() => {
      options.getActiveTable(isMobileView.value)?.doLayout()
    })
  })

  onDeactivated(deactivateQueuePage)

  onUnmounted(() => {
    document.removeEventListener('visibilitychange', handleQueueVisibilityChange)
    isPageActive = false
    queryLoading.value = false
    pendingQueueDataRefresh.value = false
    stopAutoRefresh()
  })

  return {
    http,
    pageState,
    initialLoading,
    backgroundRefreshing,
    queryLoading,
    showInitialLoading,
    isQueryRefreshing,
    queueData,
    total,
    queueStatusSnapshot,
    remainingTasks,
    canPauseAllTasks,
    canResumeAllTasks,
    isMobileView,
    queueControlSize,
    currentPage,
    pageSize,
    statusFilter,
    isQueueMutationPending,
    activeCellTooltip,
    showCellTooltip,
    hideCellTooltip,
    clearCellTooltip,
    getDetailRegionId,
    isRowExpanded,
    getQueueRowClassName,
    getExpandButtonLabel,
    toggleRowExpansion,
    handleQueueRowClick,
    handleExpandChange,
    removeQueueRowByTaskId,
    refreshQueue,
    runClearQueue,
    runMutation,
    handleSizeChange,
    handleCurrentChange,
    handleStatusChange,
  }
}
