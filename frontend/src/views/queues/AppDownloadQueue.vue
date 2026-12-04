<template>
  <div class="download-queue-container">
    <PageHeader class="download-queue-page-header">
      <template #actions>
        <div class="header-actions">
          <div class="queue-control-actions">
            <el-button
              type="info"
              class="queue-neutral-btn"
              :size="queueControlSize"
              @click="refreshQueue"
              :loading="backgroundRefreshing"
              >刷新</el-button
            >
            <el-button
              type="warning"
              class="queue-neutral-btn"
              :size="queueControlSize"
              @click="pauseAllTasks"
              :disabled="isQueueMutationPending || !canPauseAllTasks"
              >全部暂停</el-button
            >
            <el-button
              type="success"
              class="queue-neutral-btn"
              :size="queueControlSize"
              @click="resumeAllTasks"
              :disabled="isQueueMutationPending || !canResumeAllTasks"
              >全部恢复</el-button
            >
          </div>
          <div class="queue-cleanup-actions">
            <el-button
              class="queue-neutral-btn"
              :size="queueControlSize"
              :disabled="isQueueMutationPending"
              @click="retryFailedTasks"
              >重试失败</el-button
            >
            <el-button
              class="queue-neutral-btn"
              :size="queueControlSize"
              :disabled="isQueueMutationPending"
              @click="clearQueue"
              >清空等待</el-button
            >
            <el-button
              type="danger"
              plain
              :size="queueControlSize"
              :disabled="isQueueMutationPending"
              @click="clearSuccessAndFailedTasks"
              >清空完成/失败</el-button
            >
          </div>
        </div>
      </template>
    </PageHeader>

    <div class="queue-toolbar-row qms-card-sm">
      <div class="filter-container">
        <el-select
          v-model="statusFilter"
          :size="queueControlSize"
          placeholder="请选择状态"
          @change="handleStatusChange"
        >
          <el-option label="全部状态" :value="-1"></el-option>
          <el-option label="等待下载" :value="0"></el-option>
          <el-option label="正在下载" :value="1"></el-option>
          <el-option label="下载完成" :value="2"></el-option>
          <el-option label="下载失败" :value="3"></el-option>
          <el-option label="已取消" :value="4"></el-option>
        </el-select>
      </div>

      <div class="queue-stats qms-tabular" role="group" aria-label="下载队列任务统计">
        <span class="queue-stat-item">剩余 {{ remainingTasks }}</span>
        <span class="queue-stat-item">· 排队 {{ queueStatusSnapshot.pending }}</span>
        <span class="queue-stat-item">· 处理中 {{ queueStatusSnapshot.processing }}</span>
      </div>
    </div>
    <section class="qms-card queue-table-shell">
      <el-table
        v-if="isMobileView"
        ref="mobileTableRef"
        :data="queueData"
        style="width: 100%"
        v-loading="initialLoading || queryLoading"
        :show-header="queueData.length > 0"
        empty-text="暂无下载任务"
        :row-key="(row: DownloadTask) => String(row.id)"
        :expand-row-keys="pageState.expandedRowKeys"
        @expand-change="handleExpandChange"
        @row-click="handleQueueRowClick"
        :row-class-name="tableRowClassName"
        :height="tableHeight"
        flexible
        class="queue-table-mobile"
      >
        <el-table-column
          type="expand"
          width="1"
          class-name="queue-expand-carrier"
          label-class-name="queue-expand-carrier"
        >
          <template #default="scope">
            <section
              :id="getDownloadDetailRegionId(scope.row)"
              class="queue-task-details-region"
              role="region"
              :aria-label="`下载任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails :groups="getDownloadDetailGroups(scope.row)" :max-columns="2" />
            </section>
          </template>
        </el-table-column>
        <el-table-column
          width="44"
          align="center"
          class-name="queue-expand-column"
          label-class-name="queue-expand-column"
        >
          <template #default="scope">
            <QueueTaskExpandButton
              :expanded="isDownloadRowExpanded(scope.row)"
              :label="getDownloadExpandButtonLabel(scope.row)"
              :controls="
                isDownloadRowExpanded(scope.row) ? getDownloadDetailRegionId(scope.row) : undefined
              "
              @toggle="toggleDownloadRowExpansion(scope.row)"
            />
          </template>
        </el-table-column>
        <el-table-column prop="speed" label="下载文件">
          <template #default="scope">
            <div class="mobile-task-summary">
              <div class="mobile-task-meta">
                <span class="mobile-task-id"># {{ scope.row.id }}</span>
                <el-tag size="small" effect="plain">{{
                  getDownloadSourceName(scope.row.source)
                }}</el-tag>
                <el-tag size="small" :type="getTaskSourceTypeTagType(scope.row.source_type)">
                  {{ getTaskSourceTypeName(scope.row.source_type) }}
                </el-tag>
                <el-tag size="small" :type="getDownloadStatusTagType(scope.row.status)">
                  {{ getDownloadStatusText(scope.row.status) }}
                </el-tag>
              </div>
              <div class="mobile-task-title-row">
                <span class="mobile-task-file-name">{{ getDownloadTaskName(scope.row) }}</span>
              </div>
              <div class="mobile-task-metrics">文件大小：{{ formatFileSize(scope.row.size) }}</div>
            </div>
          </template>
        </el-table-column>
      </el-table>
      <el-table
        v-else
        ref="desktopTableRef"
        :data="queueData"
        style="width: 100%"
        v-loading="initialLoading || queryLoading"
        empty-text="暂无下载任务"
        :row-key="(row: DownloadTask) => String(row.id)"
        :expand-row-keys="pageState.expandedRowKeys"
        @expand-change="handleExpandChange"
        @row-click="handleQueueRowClick"
        :row-class-name="tableRowClassName"
        :height="tableHeight"
        flexible
        class="queue-table-desktop"
      >
        <el-table-column
          type="expand"
          width="1"
          class-name="queue-expand-carrier"
          label-class-name="queue-expand-carrier"
        >
          <template #default="scope">
            <section
              :id="getDownloadDetailRegionId(scope.row)"
              class="queue-task-details-region"
              role="region"
              :aria-label="`下载任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails :groups="getDownloadDetailGroups(scope.row)" :max-columns="5" />
            </section>
          </template>
        </el-table-column>
        <el-table-column
          width="44"
          align="center"
          class-name="queue-expand-column"
          label-class-name="queue-expand-column"
        >
          <template #default="scope">
            <QueueTaskExpandButton
              :expanded="isDownloadRowExpanded(scope.row)"
              :label="getDownloadExpandButtonLabel(scope.row)"
              :controls="
                isDownloadRowExpanded(scope.row) ? getDownloadDetailRegionId(scope.row) : undefined
              "
              @toggle="toggleDownloadRowExpansion(scope.row)"
            />
          </template>
        </el-table-column>
        <el-table-column label="任务" width="320">
          <template #default="scope">
            <div class="desktop-task-summary">
              <el-tooltip
                :content="getDownloadTaskTooltipContent(scope.row)"
                placement="top"
                popper-class="qms-contained-tooltip"
                append-to="body"
              >
                <div class="desktop-task-summary-text">
                  <span class="desktop-task-file-name">{{ getDownloadTaskName(scope.row) }}</span>
                  <span class="desktop-task-meta">
                    <span class="desktop-task-id"># {{ scope.row.id }}</span> ·
                    <el-tag class="desktop-task-source" size="small" effect="plain">
                      {{ getDownloadSourceName(scope.row.source) }}
                    </el-tag>
                    ·
                    <el-tag
                      class="desktop-task-source-type"
                      size="small"
                      :type="getTaskSourceTypeTagType(scope.row.source_type)"
                    >
                      {{ getTaskSourceTypeName(scope.row.source_type) }}
                    </el-tag>
                  </span>
                </div>
              </el-tooltip>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="status" label="状态" width="104">
          <template #default="scope">
            <div v-if="scope.row.error">
              <el-tooltip
                :content="scope.row.error"
                placement="top"
                popper-class="qms-contained-tooltip"
                append-to="body"
              >
                <el-tag :type="getDownloadStatusTagType(scope.row.status)">
                  <el-icon>
                    <WarningFilled />
                  </el-icon>
                  {{ getDownloadStatusText(scope.row.status) }}
                </el-tag>
              </el-tooltip>
            </div>
            <div v-else>
              <el-tag :type="getDownloadStatusTagType(scope.row.status)">
                {{ getDownloadStatusText(scope.row.status) }}
              </el-tag>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="size" label="大小" width="128">
          <template #default="scope">
            {{ formatFileSize(scope.row.size) }}
          </template>
        </el-table-column>
        <el-table-column label="下载位置" min-width="200">
          <template #default="scope">
            <el-tooltip
              v-if="getDownloadQueueLocationSummary(scope.row)"
              :content="getDownloadQueueLocationSummary(scope.row)"
              placement="top"
              popper-class="qms-contained-tooltip"
              append-to="body"
            >
              <span class="desktop-location-summary">
                <template
                  v-if="
                    scope.row.source_type !== 'local' &&
                    scope.row.source_type !== 'emby_media' &&
                    scope.row.source_type !== 'jellyfin_media' &&
                    scope.row.remote_full_path &&
                    scope.row.local_full_path
                  "
                >
                  {{ scope.row.remote_full_path }}<br />
                  <span class="desktop-location-direction">下载至</span>
                  {{ scope.row.local_full_path }}
                </template>
                <template v-else>{{ getDownloadQueueLocationSummary(scope.row) }}</template>
              </span>
            </el-tooltip>
          </template>
        </el-table-column>
        <el-table-column prop="start_time" label="时间" width="260">
          <template #default="scope">
            <div class="queue-time-summary">
              <span v-if="scope.row.start_time"
                >开始时间：{{ formatDateTime(scope.row.start_time) }}</span
              >
              <span v-if="scope.row.end_time"
                >结束时间：{{ formatDateTime(scope.row.end_time) }}</span
              >
              <span v-if="scope.row.retry_count > 0">重试 {{ scope.row.retry_count }} 次</span>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <ResponsivePagination
      v-model:current-page="currentPage"
      v-model:page-size="pageSize"
      :page-sizes="[10, 20, 50, 100]"
      :total="total"
      :is-mobile="isMobileView"
      @size-change="handleSizeChange"
      @current-change="handleCurrentChange"
    />
  </div>
</template>

<script setup lang="ts">
import {
  computed,
  nextTick,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  useTemplateRef,
} from 'vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import QueueTaskExpandButton from '@/components/queue/QueueTaskExpandButton.vue'
import QueueTaskDetails from '@/components/queue/QueueTaskDetails.vue'
import { ElMessage, type TableInstance } from 'element-plus'
import { WarningFilled } from '@element-plus/icons-vue'
import {
  fetchDownloadQueue,
  fetchDownloadQueueStatus,
  clearPendingDownloadQueue,
  clearCompletedDownloadQueue,
  retryFailedDownloadQueue,
  pauseDownloadQueue,
  resumeDownloadQueue,
  type DownloadTask,
} from '@/api/downloadQueue'
import { parseHttpError } from '@/http/errors'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useQueueMutationContext } from '@/composables/useQueueMutationContext'
import { useQueueMutations, type QueueSnapshotResult } from '@/composables/useQueueMutations'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { useHttpClient } from '@/http/client'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { usePageStateStore } from '@/stores/pageState'
import { formatFileSize } from '@/utils/fileSizeUtils'
import {
  getDownloadSourceName,
  getTaskSourceTypeName,
  getTaskSourceTypeTagType,
} from '@/utils/taskSourceUtils'
import { formatDateTime } from '@/utils/timeUtils'
import {
  buildDownloadTaskDetailGroups,
  getDownloadStatusTagType,
  getDownloadStatusText,
  getDownloadQueueLocationSummary,
} from '@/utils/queueTaskDetailUtils'
import { useDeviceType } from '@/composables/useDeviceType'
import {
  canPauseQueue,
  canResumeQueue,
  emptyQueueStatusSnapshot,
  hasActiveQueueTasks,
  normalizeQueueStatusSnapshot,
  removePendingQueueRows,
  type QueueStatusSnapshot,
} from '@/utils/queueStatusUtils'

const http = useHttpClient()

// 数据状态
const pageStateStore = usePageStateStore()
const pageState = pageStateStore.getPageState('download-queue', {
  currentPage: 1,
  pageSize: 20,
  filters: { status: -1 },
})
const { initialLoading, backgroundRefreshing, isRefreshing, runRefresh } = useBackgroundRefresh()
const queueData = ref<DownloadTask[]>([])
const queryLoading = ref(false)
const total = ref(0)
const downloading = ref(0)
const queueStatusSnapshot = ref<QueueStatusSnapshot>(emptyQueueStatusSnapshot())
const remainingTasks = computed(
  () => queueStatusSnapshot.value.pending + queueStatusSnapshot.value.processing,
)
const canPauseAllTasks = computed(() => canPauseQueue(queueStatusSnapshot.value))
const canResumeAllTasks = computed(() => canResumeQueue(queueStatusSnapshot.value))
const { isMobile: isMobileView } = useDeviceType()
const mobileTableRef = useTemplateRef<TableInstance>('mobileTableRef')
const desktopTableRef = useTemplateRef<TableInstance>('desktopTableRef')
const tableHeight = computed(() => (isMobileView.value ? undefined : 'calc(100vh - 300px)'))
const queueControlSize = computed<'small' | 'default'>(() =>
  isMobileView.value ? 'small' : 'default',
)
const currentPage = computed({
  get: () => pageState.currentPage,
  set: (value) => pageStateStore.setPagination('download-queue', value, pageState.pageSize),
})
const pageSize = computed({
  get: () => pageState.pageSize,
  set: (value) => pageStateStore.setPagination('download-queue', pageState.currentPage, value),
})
const statusFilter = computed({
  get: () => Number(pageState.filters.status ?? -1),
  set: (value) => pageStateStore.setFilter('download-queue', 'status', value),
})
const hasActiveQueueWork = computed(
  () =>
    hasActiveQueueTasks(queueStatusSnapshot.value) ||
    downloading.value > 0 ||
    queueData.value.some((task) => task.status <= 1),
)

// 定时器
const refreshTimer = ref<number | null>(null)
const pendingQueueDataRefresh = ref(false)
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
const getDownloadDetailGroups = buildDownloadTaskDetailGroups

const getDownloadTaskName = (task: DownloadTask): string => task.file_name || task.remote_file_id

const getDownloadTaskTooltipContent = (task: DownloadTask): string =>
  [
    getDownloadTaskName(task),
    `${getDownloadSourceName(task.source)} · ${getTaskSourceTypeName(task.source_type)}`,
  ]
    .filter(Boolean)
    .join('\n')

const getDownloadDetailRegionId = (task: DownloadTask): string =>
  `queue-download-task-${encodeURIComponent(String(task.id))}-details`

const isDownloadRowExpanded = (task: DownloadTask): boolean =>
  pageState.expandedRowKeys.includes(String(task.id))

const getDownloadExpandButtonLabel = (task: DownloadTask): string =>
  `${isDownloadRowExpanded(task) ? '收起' : '展开'}下载任务 ${task.id} 详情`

const toggleDownloadRowExpansion = (task: DownloadTask) => {
  const table = isMobileView.value ? mobileTableRef.value : desktopTableRef.value
  table?.toggleRowExpansion(task, !isDownloadRowExpanded(task))
}

const handleQueueRowClick = (row: DownloadTask, _column: unknown, event: Event) => {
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
  toggleDownloadRowExpansion(row)
}

// 表格行类名
const tableRowClassName = ({ row }: { row: DownloadTask }) => {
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

const handleExpandChange = (row: DownloadTask, expandedRows: DownloadTask[]) => {
  pageStateStore.setExpandedRowKeys(
    'download-queue',
    expandedRows.map((item) => String(item.id)),
  )
}

const pruneExpandedRowsAfterLoad = () => {
  pageStateStore.setExpandedRowKeys(
    'download-queue',
    retainExistingKeys(pageState.expandedRowKeys, queueData.value, (row) => row.id),
  )
}

// 加载队列数据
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
          const data = await fetchDownloadQueue(http, {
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
          downloading.value = data.downloading || 0
          queueStatusSnapshot.value = normalizeQueueStatusSnapshot(
            data.queue_status,
            queueStatusSnapshot.value.running,
          )
          pruneExpandedRowsAfterLoad()
          if (hasActiveQueueWork.value) {
            startAutoRefresh()
          } else {
            stopAutoRefresh()
          }
          return { status: 'loaded' }
        } catch (error) {
          if (!queueDataRequestGate.isCurrent(requestId)) {
            return { status: 'stale' }
          }
          const parsed = parseHttpError(error, {
            fallbackMessage: '获取下载队列数据失败',
          })
          // 操作后的刷新由协调器报告，避免先报加载失败再重复报快照失败。
          if (parsed.shouldNotify && !isReloadingQueueSnapshot.value) {
            console.error('获取下载队列数据失败', parsed.diagnostics)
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

// 刷新队列
const refreshQueue = () => {
  loadQueueData()
}

// 获取队列状态
const loadQueueStatus = async (): Promise<QueueSnapshotResult> => {
  const requestId = queueStatusRequestGate.next()

  try {
    const data = await fetchDownloadQueueStatus(http)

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
      fallbackMessage: '获取下载队列状态失败',
    })
    if (parsed.shouldNotify && !isReloadingQueueSnapshot.value) {
      console.error('获取下载队列状态失败', parsed.diagnostics)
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
  },
})

const clearQueue = async () =>
  runClearQueue({
    execute: () => clearPendingDownloadQueue(http),
    confirm: { message: '只能清空所有等待下载的数据，此操作不可恢复，是否继续？' },
    successMessage: '队列已清空',
    requestErrorMessage: '清空队列失败',
  })

const clearSuccessAndFailedTasks = () =>
  runMutation({
    execute: () => clearCompletedDownloadQueue(http),
    confirm: { message: '只能清空所有已完成和失败的数据，此操作不可恢复，是否继续？' },
    successMessage: '队列已清空',
    requestErrorMessage: '清空队列失败',
  })

const retryFailedTasks = () =>
  runMutation({
    execute: () => retryFailedDownloadQueue(http),
    confirm: { message: '是否重试所有失败任务？' },
    successMessage: '失败任务已重新加入队列',
    requestErrorMessage: '重试失败任务时出错',
  })

const pauseAllTasks = () =>
  runMutation({
    execute: () => pauseDownloadQueue(http),
    successMessage: '已暂停所有任务',
    requestErrorMessage: '暂停所有任务失败',
  })

const resumeAllTasks = () =>
  runMutation({
    execute: () => resumeDownloadQueue(http),
    successMessage: '已恢复所有任务',
    requestErrorMessage: '恢复所有任务失败',
  })

// 处理每页数量变更
const handleSizeChange = (val: number) => {
  pageSize.value = val
  currentPage.value = 1
  queryLoading.value = true
  loadQueueData()
}

// 处理当前页变更
const handleCurrentChange = (val: number) => {
  currentPage.value = val
  queryLoading.value = true
  loadQueueData()
}

// 处理状态筛选变更
const handleStatusChange = (val: number) => {
  statusFilter.value = val
  currentPage.value = 1
  queryLoading.value = true
  loadQueueData()
}

// 启动定时刷新
const startAutoRefresh = () => {
  if (refreshTimer.value || !hasActiveQueueWork.value) {
    return
  }

  refreshTimer.value = window.setInterval(() => {
    if (!document.hidden && hasActiveQueueWork.value) {
      loadQueueData()
    }
    if (!hasActiveQueueWork.value) {
      stopAutoRefresh()
    }
  }, 5000)
}

// 停止定时刷新
const stopAutoRefresh = () => {
  if (refreshTimer.value) {
    clearInterval(refreshTimer.value)
    refreshTimer.value = null
  }
}

const activateQueuePage = () => {
  if (isPageActive) {
    return
  }
  isPageActive = true
  loadQueueData()
  loadQueueStatus()
  startAutoRefresh()
}

const deactivateQueuePage = () => {
  if (!isPageActive) {
    return
  }
  isPageActive = false
  queryLoading.value = false
  pendingQueueDataRefresh.value = false
  queueDataRequestGate.invalidate()
  queueStatusRequestGate.invalidate()
  invalidateQueueMutationContext()
  stopAutoRefresh()
}

useRealtimeEvent(
  'download_queue_status_changed',
  (data) => {
    if (typeof data.running === 'boolean') {
      queueStatusSnapshot.value = {
        ...queueStatusSnapshot.value,
        running: data.running,
      }
    }
    if (isPageActive) {
      loadQueueData()
    }
  },
  () => {
    if (isPageActive) void loadQueueData()
  },
)

useRealtimeEvent('download_queue_changed', () => {
  if (isPageActive && !document.hidden) {
    loadQueueData()
  }
})

const handleQueueVisibilityChange = () => {
  if (!isPageActive || document.hidden) {
    stopAutoRefresh()
    return
  }
  if (hasActiveQueueWork.value) startAutoRefresh()
  void loadQueueData()
}

// 页面生命周期
onMounted(() => {
  document.addEventListener('visibilitychange', handleQueueVisibilityChange)
  activateQueuePage()
})

onActivated(activateQueuePage)

onActivated(() => {
  if (queueData.value.length > 0) {
    pageStateStore.pruneExpandedRowKeys(
      'download-queue',
      queueData.value.map((row) => String(row.id)),
    )
  }
  nextTick(() => {
    const table = isMobileView.value ? mobileTableRef.value : desktopTableRef.value
    table?.doLayout()
  })
})

onDeactivated(deactivateQueuePage)

onUnmounted(() => {
  document.removeEventListener('visibilitychange', handleQueueVisibilityChange)
  isPageActive = false
  queryLoading.value = false
  pendingQueueDataRefresh.value = false
  queueDataRequestGate.invalidate()
  queueStatusRequestGate.invalidate()
  invalidateQueueMutationContext()
  stopAutoRefresh()
})
</script>

<style scoped>
.download-queue-container {
  position: relative;
  width: 100%;
  padding: 0;
  box-sizing: border-box;
}

.download-queue-container :deep(.download-queue-page-header) {
  margin-bottom: 14px;
}

.header-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-start;
  align-items: center;
  gap: 8px;
}

.queue-control-actions,
.queue-cleanup-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.header-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.queue-neutral-btn.el-button {
  --el-button-bg-color: var(--qms-bg-surface);
  --el-button-border-color: var(--qms-border-default);
  --el-button-text-color: var(--qms-text-primary);
  --el-button-hover-bg-color: var(--qms-bg-grouped);
  --el-button-hover-border-color: var(--qms-border-strong);
  --el-button-hover-text-color: var(--qms-text-primary);
  --el-button-active-bg-color: var(--qms-bg-track);
  --el-button-active-border-color: var(--qms-border-strong);
  --el-button-active-text-color: var(--qms-text-primary);
  --el-button-disabled-bg-color: var(--qms-bg-subtle);
  --el-button-disabled-border-color: var(--qms-border-subtle);
  --el-button-disabled-text-color: var(--qms-text-muted);
}

.queue-toolbar-row {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  gap: 12px 16px;
  align-items: center;
  padding: 12px 16px;
  margin-bottom: 14px;
}

.queue-stats {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  border-radius: var(--qms-radius-control);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-secondary);
  flex-wrap: wrap;
  font-size: 13px;
  font-variant-numeric: tabular-nums;
}

.queue-stat-item {
  white-space: nowrap;
}

.filter-container {
  width: 136px;
}

.queue-table-shell {
  overflow: hidden;
}

.queue-task-details-region {
  padding: 10px 16px 14px;
  background: var(--qms-bg-grouped);
}

.desktop-task-summary {
  min-width: 0;
}

.desktop-task-summary :deep(.el-tooltip__trigger) {
  display: block;
  flex: 1 1 0;
  min-width: 0;
}

.desktop-task-summary-text {
  flex: 1 1 0;
  min-width: 0;
}

.desktop-task-file-name {
  display: -webkit-box;
  overflow: hidden;
  font-weight: 500;
  color: var(--qms-text-primary);
  line-height: 1.4;
  overflow-wrap: anywhere;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
}

.desktop-task-meta,
.queue-time-summary span {
  display: block;
  overflow: hidden;
  line-height: 1.4;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.desktop-task-source,
.desktop-task-source-type {
  vertical-align: baseline;
}

.desktop-location-summary {
  display: -webkit-box;
  overflow: hidden;
  white-space: pre-line;
  line-height: 1.4;
  overflow-wrap: anywhere;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 3;
}

.desktop-location-direction {
  color: var(--el-text-color-secondary);
}

.queue-time-summary {
  min-width: 0;
  font-variant-numeric: tabular-nums;
  color: var(--qms-text-secondary);
}

.mobile-task-summary {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}

.mobile-task-title-row,
.mobile-task-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.mobile-task-file-name {
  flex: 1 1 0;
  min-width: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  color: var(--qms-text-primary);
}

.mobile-task-id,
.desktop-task-id {
  color: var(--qms-brand);
  font-family: var(--qms-font-mono);
  font-variant-numeric: tabular-nums;
}

.mobile-task-metrics {
  color: var(--qms-text-secondary);
  font-variant-numeric: tabular-nums;
}

:deep(.queue-expand-carrier) {
  width: 1px !important;
  min-width: 1px !important;
  max-width: 1px !important;
  padding: 0 !important;
}

:deep(.queue-expand-carrier .cell) {
  display: none;
}

:deep(.queue-expand-column .cell) {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  padding: 0;
}

:deep(.queue-table-desktop .el-table__body tr > td.el-table__cell) {
  height: 110px;
}

:deep(.queue-table-desktop .el-table__row),
:deep(.queue-table-mobile .el-table__row) {
  cursor: pointer;
}

:deep(.el-table__expanded-cell) {
  padding: 0;
  background: var(--qms-bg-grouped);
}

/* 表格行样式 */
:deep(.success-row) {
  background-color: var(--qms-success-soft);
}

:deep(.error-row) {
  background-color: var(--qms-danger-soft);
}

:deep(.cancelled-row) {
  background-color: var(--qms-bg-subtle);
}

/* 移动端适配 */
@media (max-width: 768px) {
  .header-actions {
    width: 100%;
    align-self: stretch;
    display: grid;
    justify-content: stretch;
    align-items: stretch;
    gap: 6px;
  }

  .queue-control-actions,
  .queue-cleanup-actions {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    width: 100%;
    gap: 6px;
  }

  .queue-control-actions :deep(.el-button),
  .queue-cleanup-actions :deep(.el-button) {
    width: 100%;
    min-width: 0;
  }

  .queue-toolbar-row {
    gap: 8px;
    padding: 10px 12px;
  }

  .filter-container {
    width: 120px;
  }

  .queue-stats {
    padding: 5px 10px;
    font-size: 12px;
  }

  .queue-task-details-region {
    padding: 8px 10px 12px;
  }

  :deep(.el-table) {
    font-size: 12px;
  }

  :deep(.el-table th) {
    padding: 8px 0;
  }

  :deep(.el-table td) {
    padding: 6px 0;
  }
}
</style>
