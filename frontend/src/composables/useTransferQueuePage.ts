import {
  computed,
  nextTick,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  shallowRef,
  watch,
  type Ref,
} from 'vue'
import { ElMessage, type TableInstance } from 'element-plus'
import type { AxiosInstance } from 'axios'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { useDeviceType } from '@/composables/useDeviceType'
import { useQueueMutationContext } from '@/composables/useQueueMutationContext'
import { useQueueMutations, type QueueSnapshotResult } from '@/composables/useQueueMutations'
import { useRealtimeEvent, type RealtimeEventType } from '@/composables/useRealtimeEvents'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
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
  onQueueChangedPatch?: (data: Record<string, unknown>) => boolean
}

export function useTransferQueuePage<
  TTask extends TransferQueueTaskBase,
  TListResponse extends TransferQueueListResponse<TTask>,
>(options: UseTransferQueuePageOptions<TTask, TListResponse>) {
  const http = useHttpClient()
  const pageStateStore = usePageStateStore()
  const pageState = pageStateStore.getPageState(options.pageKey, {
    currentPage: 1,
    pageSize: 20,
    filters: { status: -1 },
  })
  const { initialLoading, backgroundRefreshing, isRefreshing, runRefresh } = useBackgroundRefresh()
  const queueData = ref<TTask[]>([]) as Ref<TTask[]>
  const queryLoading = ref(false)
  const total = ref(0)
  const activeCount = ref(0)
  const queueStatusSnapshot = ref<QueueStatusSnapshot>(emptyQueueStatusSnapshot())

  const remainingTasks = computed(
    () => queueStatusSnapshot.value.pending + queueStatusSnapshot.value.processing,
  )
  const canPauseAllTasks = computed(() => canPauseQueue(queueStatusSnapshot.value))
  const canResumeAllTasks = computed(() => canResumeQueue(queueStatusSnapshot.value))
  const { isMobile: isMobileView } = useDeviceType()
  const tableHeight = computed(() => (isMobileView.value ? undefined : 'calc(100vh - 300px)'))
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
  const activeCellTooltip = shallowRef<{ trigger: HTMLElement; content: string } | null>(null)
  let queueDataRefreshPromise: Promise<QueueSnapshotResult> | null = null
  let isPageActive = false
  const queueDataRequestGate = createActiveRequestGate(() => isPageActive)
  const queueStatusRequestGate = createActiveRequestGate(() => isPageActive)
  const {
    invalidateQueueMutationContext,
    startQueueMutationContext,
    isQueueMutationContextCurrent,
    finishQueueMutationContext,
  } = useQueueMutationContext({ isPageActive: () => isPageActive })

  const clearCellTooltip = () => {
    activeCellTooltip.value = null
  }

  const pruneDetachedCellTooltip = () => {
    if (!activeCellTooltip.value) {
      return
    }
    void nextTick(() => {
      if (activeCellTooltip.value && !activeCellTooltip.value.trigger.isConnected) {
        clearCellTooltip()
      }
    })
  }

  const showCellTooltip = (event: MouseEvent, content: string) => {
    const trigger = event.currentTarget as HTMLElement | null
    const normalized = content.trim()
    if (!trigger || !normalized) {
      activeCellTooltip.value = null
      return
    }
    activeCellTooltip.value = { trigger, content: normalized }
  }

  const hideCellTooltip = (event: MouseEvent) => {
    if (activeCellTooltip.value?.trigger === event.currentTarget) {
      activeCellTooltip.value = null
    }
  }

  watch(isMobileView, clearCellTooltip)

  const getDetailRegionId = (task: TTask): string =>
    `queue-${options.queueType}-task-${encodeURIComponent(String(task.id))}-details`

  const isRowExpanded = (task: TTask): boolean =>
    pageState.expandedRowKeys.includes(String(task.id))

  const getExpandButtonLabel = (task: TTask): string =>
    `${isRowExpanded(task) ? '收起' : '展开'}${options.taskLabel} ${task.id} 详情`

  const toggleRowExpansion = (task: TTask) => {
    options.getActiveTable(isMobileView.value)?.toggleRowExpansion(task, !isRowExpanded(task))
  }

  const handleQueueRowClick = (row: TTask, _column: unknown, event: Event) => {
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

  const tableRowClassName = ({ row }: { row: TTask }) => {
    switch (row.status) {
      case 2:
        return 'success-row'
      case 3:
        return 'error-row'
      case 4:
        return 'cancelled-row'
      default:
        return ''
    }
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
    if (refreshTimer.value || !hasActiveQueueWork.value) {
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

  const loadQueueData = async (): Promise<QueueSnapshotResult> => {
    if (!isPageActive) {
      return { status: 'stale' }
    }

    const requestId = queueDataRequestGate.next()

    if (isRefreshing.value) {
      pendingQueueDataRefresh.value = true
      return queueDataRefreshPromise ?? { status: 'stale' }
    }

    const refreshPromise = (async () => {
      let loaded: QueueSnapshotResult = { status: 'stale' }
      try {
        const result = await runRefresh<QueueSnapshotResult>(async () => {
          try {
            const data = await options.fetchList(http, {
              page: currentPage.value,
              page_size: pageSize.value,
              status: statusFilter.value,
            })

            if (!queueDataRequestGate.isCurrent(requestId)) {
              return { status: 'stale' }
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
            pruneDetachedCellTooltip()
            syncAutoRefresh()
            return { status: 'loaded' }
          } catch (error) {
            if (!queueDataRequestGate.isCurrent(requestId)) {
              return { status: 'stale' }
            }
            const parsed = parseHttpError(error, {
              fallbackMessage: options.listErrorFallback,
            })
            // 操作后的刷新由协调器报告，避免先报加载失败再重复报快照失败。
            if (parsed.shouldNotify && !isReloadingQueueSnapshot.value) {
              console.error(options.listErrorFallback, parsed.diagnostics)
              ElMessage.error(parsed.message)
            }
            return { status: 'failed', error: parsed }
          }
        })
        loaded = result ?? { status: 'stale' }
      } finally {
        if (pendingQueueDataRefresh.value && isPageActive) {
          pendingQueueDataRefresh.value = false
          loaded = await loadQueueData()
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
    reloadQueue: loadQueueData,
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
      pruneDetachedCellTooltip()
    },
  })

  const handleSizeChange = (val: number) => {
    clearCellTooltip()
    pageSize.value = val
    currentPage.value = 1
    queryLoading.value = true
    void loadQueueData()
  }

  const handleCurrentChange = (val: number) => {
    clearCellTooltip()
    currentPage.value = val
    queryLoading.value = true
    void loadQueueData()
  }

  const handleStatusChange = (val: number) => {
    clearCellTooltip()
    statusFilter.value = val
    currentPage.value = 1
    queryLoading.value = true
    void loadQueueData()
  }

  const activateQueuePage = () => {
    if (isPageActive) {
      return
    }
    isPageActive = true
    void loadQueueData()
    void loadQueueStatus()
    startAutoRefresh()
  }

  const deactivateQueuePage = () => {
    if (!isPageActive) {
      return
    }
    isPageActive = false
    clearCellTooltip()
    queryLoading.value = false
    pendingQueueDataRefresh.value = false
    queueDataRequestGate.invalidate()
    queueStatusRequestGate.invalidate()
    invalidateQueueMutationContext()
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
      if (isPageActive) {
        void loadQueueData()
      }
    },
    () => {
      if (isPageActive) void loadQueueData()
    },
  )

  useRealtimeEvent(options.queueChangedEvent, (data) => {
    if (!isPageActive || document.hidden) {
      return
    }
    if (options.onQueueChangedPatch?.(data)) {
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
    clearCellTooltip()
    queryLoading.value = false
    pendingQueueDataRefresh.value = false
    queueDataRequestGate.invalidate()
    queueStatusRequestGate.invalidate()
    invalidateQueueMutationContext()
    stopAutoRefresh()
  })

  return {
    http,
    pageState,
    initialLoading,
    backgroundRefreshing,
    queryLoading,
    queueData,
    total,
    queueStatusSnapshot,
    remainingTasks,
    canPauseAllTasks,
    canResumeAllTasks,
    isMobileView,
    tableHeight,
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
    getExpandButtonLabel,
    toggleRowExpansion,
    handleQueueRowClick,
    tableRowClassName,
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
