<template>
  <div class="sync-records-container" ref="pageContainerRef">
    <PageHeader class="sync-records-page-header" />

    <div class="sync-content">
      <!-- 状态筛选与批量删除控制 -->
      <div class="sync-toolbar qms-card-sm">
        <StatusFilterBar
          v-model="statusFilter"
          :options="syncRecordStatusOptions"
          :is-mobile="isMobileView"
          mobile-mode="select"
          :size="isMobileView ? 'small' : 'default'"
          aria-label="按状态筛选"
          select-prefix="状态"
          class="sync-status-filter"
        />
        <div class="sync-batch-bar">
          <el-button
            class="sync-batch-toggle-btn"
            :type="batchMode ? 'primary' : undefined"
            :plain="batchMode"
            size="small"
            @click="batchMode = !batchMode"
          >
            {{ batchMode ? '完成' : '批量删除' }}
          </el-button>
        </div>
      </div>

      <Transition name="qms-batch-bar">
        <div v-if="batchMode" class="sync-batch-strip" role="region" aria-label="批量删除操作栏">
          <div class="sync-batch-strip__left">
            <span class="sync-batch-count qms-tabular">已选 {{ selectedIds.length }} 条</span>
            <el-button
              v-if="hasDeletableRecords"
              link
              type="primary"
              size="small"
              :disabled="hasActiveDeleteMutation || isQueryRefreshing"
              @click="toggleSelectAllRecords"
            >
              全选
            </el-button>
          </div>
          <div class="sync-batch-strip__actions">
            <InlineConfirmPopover
              :title="`删除选中的 ${selectedIds.length} 条同步记录？`"
              description="仅删除同步历史记录，不影响网盘与本地媒体文件"
              confirm-text="删除记录"
              confirm-type="danger"
              :disabled="selectedIds.length === 0 || hasActiveDeleteMutation || isQueryRefreshing"
              :loading="batchDeleteLoading"
              @confirm="batchDeleteRecords"
            >
              <template #reference>
                <el-button
                  class="qms-btn-tinted-danger"
                  size="small"
                  :disabled="
                    selectedIds.length === 0 || hasActiveDeleteMutation || isQueryRefreshing
                  "
                  :loading="batchDeleteLoading"
                >
                  删除选中
                </el-button>
              </template>
            </InlineConfirmPopover>
          </div>
        </div>
      </Transition>

      <ResponsiveRecordTable
        ref="recordTableRef"
        class="sync-table"
        :rows="filteredSyncRecords"
        :columns="syncRecordColumns"
        :row-key="getSyncRecordRowKey"
        :loading="showInitialLoading"
        :refreshing="isQueryRefreshing"
        :is-mobile="isMobileView"
        :empty-text="statusFilter === 'all' ? '暂无记录' : '当前页无符合条件的同步记录'"
        :expanded-row-keys="pageState.expandedRowKeys"
        :show-selection="batchMode"
        :selectable="isDeletableRecord"
        @selection-change="handleSelectionChange"
        @expand-change="handleExpandChange"
      >
        <template #empty>
          <div class="sync-empty-state">
            <el-empty
              :description="isEmptyFilteredResult ? '当前页无符合条件的同步记录' : '暂无同步记录'"
              :image-size="80"
            >
              <el-button v-if="isEmptyFilteredResult" @click="resetStatusFilter">
                查看全部
              </el-button>
              <el-button v-else type="primary" plain @click="router.push('/sync-directories')">
                前往同步目录
              </el-button>
            </el-empty>
          </div>
        </template>
        <template #expand="{ row }">
          <div class="qms-detail-card sync-detail-card">
            <div class="sync-detail-section sync-detail-metrics">
              <div class="sync-detail-metric">
                <div class="qms-detail-label">状态</div>
                <div class="qms-detail-val">{{ getSyncTaskStatusText(row.status) }}</div>
              </div>
              <div class="sync-detail-metric">
                <div class="qms-detail-label">生成耗时</div>
                <div class="qms-detail-val qms-tabular sync-detail-duration-accent">
                  {{
                    getSyncGenerationDuration(
                      row.start_time,
                      row.end_time,
                      row.generation_duration_ms,
                    )
                  }}
                </div>
              </div>
              <div class="sync-detail-metric">
                <div class="qms-detail-label">总耗时</div>
                <div class="qms-detail-val qms-tabular">
                  {{ getSyncTotalDuration(row.start_time, row.end_time, row) }}
                </div>
              </div>
              <div class="sync-detail-metric">
                <div class="qms-detail-label">文件记录更新</div>
                <div class="qms-detail-val">{{ getSyncLedgerStatusText(row.ledger_status) }}</div>
              </div>
              <template v-if="isMobileView">
                <div class="sync-detail-metric sync-detail-metric--wide">
                  <div class="qms-detail-label">开始时间</div>
                  <div class="qms-detail-val qms-tabular">
                    {{ row.start_time ? formatDateTime(row.start_time) : '-' }}
                  </div>
                </div>
                <div class="sync-detail-metric sync-detail-metric--wide">
                  <div class="qms-detail-label">结束时间</div>
                  <div class="qms-detail-val qms-tabular">
                    {{ row.end_time ? formatDateTime(row.end_time) : '-' }}
                  </div>
                </div>
              </template>
            </div>

            <div class="sync-detail-section sync-detail-summary">
              <div class="sync-detail-field">
                <div class="qms-detail-label">统计</div>
                <div class="qms-detail-val qms-tabular">{{ getSyncStatsSummary(row) }}</div>
              </div>
              <div class="sync-detail-field">
                <div class="qms-detail-label">处理结果</div>
                <div class="qms-detail-val">{{ getSyncScanSummary(row.scan_result) }}</div>
              </div>
              <div class="sync-detail-paths">
                <div class="sync-detail-field">
                  <div class="qms-detail-label">
                    <span>网盘路径</span>
                    <CopyTextButton
                      v-if="row.remote_path"
                      :text="row.remote_path"
                      icon-only
                      aria-label="复制网盘路径"
                    />
                  </div>
                  <div class="qms-detail-val qms-mono">{{ row.remote_path || '-' }}</div>
                </div>
                <div class="sync-detail-field">
                  <div class="qms-detail-label">
                    <span>本地路径</span>
                    <CopyTextButton
                      v-if="row.local_path"
                      :text="row.local_path"
                      icon-only
                      aria-label="复制本地路径"
                    />
                  </div>
                  <div class="qms-detail-val qms-mono">{{ row.local_path || '-' }}</div>
                </div>
              </div>
            </div>

            <div class="sync-detail-section sync-detail-diagnostics">
              <div class="sync-detail-field">
                <div class="qms-detail-label">缺项清理</div>
                <div class="qms-detail-val">{{ getSyncCleanupSummary(row) || '-' }}</div>
              </div>
              <div v-if="row.ledger_error" class="sync-detail-field">
                <div class="qms-detail-label">
                  <span>文件记录更新原因</span>
                  <CopyTextButton
                    :text="row.ledger_error"
                    icon-only
                    aria-label="复制文件记录更新原因"
                  />
                </div>
                <div class="qms-detail-val sync-detail-error">{{ row.ledger_error }}</div>
              </div>
              <div v-if="row.fail_reason" class="sync-detail-field">
                <div class="qms-detail-label">
                  <span>失败原因</span>
                  <CopyTextButton :text="row.fail_reason" icon-only aria-label="复制失败原因" />
                </div>
                <div class="qms-detail-val sync-detail-error">{{ row.fail_reason }}</div>
              </div>
            </div>
          </div>
        </template>
        <template #actions="{ row }">
          <div class="sync-row-actions">
            <el-button
              type="primary"
              size="small"
              link
              :disabled="isQueryRefreshing"
              @click="viewTaskDetail(row.id)"
            >
              <span>详情</span>
            </el-button>
            <InlineConfirmPopover
              v-if="!batchMode && isDeletableRecord(row)"
              :title="`删除同步记录 #${row.id}？`"
              description="仅删除同步历史记录，不影响网盘与本地媒体文件"
              confirm-text="删除记录"
              confirm-type="danger"
              placement="left"
              :disabled="hasActiveDeleteMutation || isQueryRefreshing"
              :loading="deletingRecordId === row.id"
              @confirm="deleteRecord(row.id)"
            >
              <template #reference>
                <el-button
                  type="danger"
                  size="small"
                  link
                  :disabled="hasActiveDeleteMutation || isQueryRefreshing"
                  :loading="deletingRecordId === row.id"
                >
                  <span>删除</span>
                </el-button>
              </template>
            </InlineConfirmPopover>
          </div>
        </template>
        <template #cell-id="{ row }">
          <span class="qms-mono qms-tabular sync-record-id">#{{ row.id }}</span>
        </template>
        <template #cell-status="{ row }">
          <el-tag
            :type="getSyncTaskStatusTagType(row.status)"
            :effect="row.status === 1 ? 'dark' : 'light'"
          >
            {{ getSyncTaskStatusText(row.status) }}
          </el-tag>
        </template>
        <template #cell-sub_status="{ row }">
          <el-tag v-if="row.status === 1" type="primary" size="small" effect="light">
            {{ getSyncTaskSubStatusText(row.sub_status) }}
          </el-tag>
          <span v-else class="sync-sub-status">-</span>
        </template>
        <template #cell-start_time="{ row }">
          <span
            class="qms-tabular"
            :tabindex="row.start_time ? 0 : undefined"
            @mouseenter="showTimeTooltip($event, row.start_time)"
            @mouseleave="hideTimeTooltip($event)"
            @focusin="showTimeTooltip($event, row.start_time)"
            @focusout="hideTimeTooltip($event)"
            >{{ row.start_time ? formatRelativeTime(row.start_time, relativeNowMs) : '-' }}</span
          >
        </template>
        <template #cell-end_time="{ row }">
          <span
            class="qms-tabular"
            :tabindex="row.end_time ? 0 : undefined"
            @mouseenter="showTimeTooltip($event, row.end_time)"
            @mouseleave="hideTimeTooltip($event)"
            @focusin="showTimeTooltip($event, row.end_time)"
            @focusout="hideTimeTooltip($event)"
            >{{ row.end_time ? formatRelativeTime(row.end_time, relativeNowMs) : '-' }}</span
          >
        </template>
        <template #cell-local_path="{ row }">
          <div class="sync-path-cell">
            <span class="sync-path-cell__route qms-mono">
              <span class="sync-path-cell__source">{{ row.remote_path || '-' }}</span>
              <span class="sync-path-cell__arrow" aria-hidden="true">→</span>
              <span class="sync-path-cell__target">{{ row.local_path || '-' }}</span>
            </span>
          </div>
        </template>
      </ResponsiveRecordTable>

      <VirtualCellTooltip
        :visible="Boolean(activeTimeTooltip)"
        :virtual-ref="activeTimeTooltip?.trigger"
        :content="activeTimeTooltip?.data ?? ''"
      />

      <!-- 分页器 -->
      <ResponsivePagination
        v-if="total > 0"
        v-model:current-page="currentPage"
        v-model:page-size="pageSize"
        :total="total"
        :is-mobile="isMobileView"
        @size-change="handleSizeChange"
        @current-change="handleCurrentChange"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import VirtualCellTooltip from '@/components/common/VirtualCellTooltip.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import {
  deleteSyncRecords,
  fetchSyncRecords,
  syncRecordDeleteResult,
  syncRecordPublicMessages,
} from '@/api/syncRecords'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { useDelayedFlag } from '@/composables/useDelayedFlag'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { useOperationContext } from '@/composables/useOperationContext'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { useVirtualTooltip } from '@/composables/useVirtualTooltip'
import { usePageStateStore } from '@/stores/pageState'
import type { RecordColumn } from '@/types/recordTable'
import {
  applySyncRecordEventPatch,
  type SyncRecordEventType,
  type SyncRecordRow as SyncRecord,
  type SyncTaskRecordEventPayload,
} from '@/utils/syncRecordEvents'
import {
  resetSyncTaskEventSequences,
  shouldApplySyncTaskEvent,
} from '@/utils/syncTaskEventSequence'
import { getEmbyRefreshDecision } from '@/utils/syncRefreshDecision'
import {
  getSyncTaskStatusTagType,
  getSyncTaskStatusText,
  getSyncTaskSubStatusText,
  getSyncScanSummary,
  getSyncCleanupText,
  getSyncLedgerStatusText,
  getSyncGenerationDuration,
  getSyncTotalDuration,
  isSyncTaskTerminal,
} from '@/utils/syncTaskStatusUtils'
import { formatDateTime, formatRelativeTime } from '@/utils/timeUtils'
import { consumeWhitelistedStatusQuery } from '@/utils/routeQueryUtils'
import { showOperationResult } from '@/utils/operationFeedback'
import { ElMessage } from 'element-plus'
import {
  computed,
  inject,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  useTemplateRef,
  watch,
} from 'vue'
import { routeLocationKey, useRouter } from 'vue-router'

const http = useHttpClient()
const route = inject(routeLocationKey, null)
const router = useRouter()
const relativeNowMs = useRelativeTimeNow()

type SyncRecordStatusFilter = 'all' | 'running' | 'completed' | 'warning' | 'failed' | 'cancelled'

const SYNC_RECORD_STATUS_QUERY_MAP: Readonly<Record<string, SyncRecordStatusFilter>> = {
  all: 'all',
  running: 'running',
  completed: 'completed',
  warning: 'warning',
  failed: 'failed',
  cancelled: 'cancelled',
}

const syncRecordStatusOptions: Array<{ label: string; value: SyncRecordStatusFilter }> = [
  { label: '全部', value: 'all' },
  { label: '进行中', value: 'running' },
  { label: '已完成', value: 'completed' },
  { label: '部分/不完整', value: 'warning' },
  { label: '失败', value: 'failed' },
  { label: '已取消', value: 'cancelled' },
]

// 数据状态
const pageStateStore = usePageStateStore()
const pageState = pageStateStore.getPageState('sync-records', {
  currentPage: 1,
  pageSize: 20,
  filters: {
    status: 'all',
  },
})
const { hasLoaded, initialLoading, isRefreshing, runRefresh } = useBackgroundRefresh()
const pageContainerRef = useTemplateRef<HTMLElement>('pageContainerRef')
const recordTableRef = useTemplateRef<{
  clearSelection?: () => void
  toggleAllSelection?: () => void
}>('recordTableRef')
usePageScrollRestore({
  pageKey: 'sync-records',
  getScrollContainer: pageContainerRef,
  isReady: () => hasLoaded.value,
})
const syncRecords = ref<SyncRecord[]>([])
const queryLoading = ref(false)
const showInitialLoading = useDelayedFlag(
  () => initialLoading.value || (queryLoading.value && syncRecords.value.length === 0),
)
const isQueryRefreshing = computed(() => queryLoading.value && syncRecords.value.length > 0)
const { isMobile: isMobileView } = useDeviceType()
const statusFilter = computed<SyncRecordStatusFilter>({
  get: () => {
    const value = String(pageState.filters.status ?? 'all')
    return syncRecordStatusOptions.some((option) => option.value === value)
      ? (value as SyncRecordStatusFilter)
      : 'all'
  },
  set: (value) => pageStateStore.setFilter('sync-records', 'status', value),
})

const matchesSyncRecordStatus = (row: SyncRecord, filter: SyncRecordStatusFilter): boolean => {
  switch (filter) {
    case 'running':
      return row.status === 0 || row.status === 1
    case 'completed':
      return row.status === 2
    case 'warning':
      return row.status === 4 || row.status === 5
    case 'failed':
      return row.status === 3
    case 'cancelled':
      return row.status === 6
    default:
      return true
  }
}

const filteredSyncRecords = computed(() =>
  statusFilter.value === 'all'
    ? syncRecords.value
    : syncRecords.value.filter((row) => matchesSyncRecordStatus(row, statusFilter.value)),
)

const isEmptyFilteredResult = computed(
  () =>
    !initialLoading.value &&
    !queryLoading.value &&
    statusFilter.value !== 'all' &&
    syncRecords.value.length > 0 &&
    filteredSyncRecords.value.length === 0,
)

const resetStatusFilter = () => {
  statusFilter.value = 'all'
}

const hasDeletableRecords = computed(() => filteredSyncRecords.value.some(isDeletableRecord))

const toggleSelectAllRecords = () => {
  recordTableRef.value?.toggleAllSelection?.()
}

const getSyncStatsSummary = (row: SyncRecord) =>
  `总文件 ${row.processed_files}，STRM ${row.created_strm}，元数据：下载 ${row.downloaded_meta} / 上传 ${row.uploaded_meta}，媒体库：${getEmbyRefreshDecision({ createdStrm: row.created_strm, downloadedMeta: row.downloaded_meta, status: row.status }).label}`

const getSyncCleanupSummary = (row: SyncRecord) =>
  [getSyncCleanupText(row.scan_result?.cleanup_status), row.scan_result?.cleanup_reason]
    .filter(Boolean)
    .join('：')

// 批量删除相关状态
const batchMode = ref(false)
const selectedIds = ref<number[]>([])

// 删除 loading 状态
const deleteLoading = ref(false)
const deletingRecordId = ref<number | null>(null)
const batchDeleteLoading = ref(false)
const hasActiveDeleteMutation = computed(() => deleteLoading.value || batchDeleteLoading.value)

// 分页相关
const currentPage = computed({
  get: () => pageState.currentPage,
  set: (value) => pageStateStore.setPagination('sync-records', value, pageState.pageSize),
})
const pageSize = computed({
  get: () => pageState.pageSize,
  set: (value) => pageStateStore.setPagination('sync-records', pageState.currentPage, value),
})
const total = ref(0)

const {
  active: activeTimeTooltip,
  show: showVirtualTimeTooltip,
  hide: hideTimeTooltip,
  clear: clearTimeTooltip,
} = useVirtualTooltip<string>({
  clearOn: [isMobileView, currentPage, pageSize, statusFilter],
  pruneOn: syncRecords,
})

const showTimeTooltip = (event: Event, timestamp: number | null | undefined) => {
  if (!timestamp || isQueryRefreshing.value) {
    clearTimeTooltip()
    return
  }
  showVirtualTimeTooltip(event, formatDateTime(timestamp))
}

const pendingSyncRecordsRefresh = ref(false)
let isPageActive = false
const syncRecordsRequestGate = useActiveRequestGate({ isActive: () => isPageActive })
const deleteOperationContext = useOperationContext<{ mode: 'single' | 'batch' }>({
  isActive: () => isPageActive,
  onInvalidate: () => {
    deleteLoading.value = false
    deletingRecordId.value = null
    batchDeleteLoading.value = false
  },
})
const lastSyncRecordEventSequence = new Map<number, number>()
let inFlightSyncRecordEvents: SyncTaskRecordEventPayload[] | null = null

const patchSyncRecordFromEvent = (raw: Record<string, unknown>, eventType: SyncRecordEventType) => {
  if (!isPageActive) {
    return
  }
  const payload = raw as unknown as SyncTaskRecordEventPayload
  if (!payload.sync_id) {
    return
  }

  if (
    !shouldApplySyncTaskEvent(
      lastSyncRecordEventSequence,
      payload.sync_id,
      payload.sequence,
      payload.deleted === true,
    )
  ) {
    return
  }

  const result = applySyncRecordEventPatch({
    records: syncRecords.value,
    total: total.value,
    currentPage: currentPage.value,
    pageSize: pageSize.value,
    eventType,
    payload,
  })
  syncRecords.value = result.records
  total.value = result.total
  if (eventType === 'sync_task_updated' && !payload.deleted) {
    inFlightSyncRecordEvents?.push(payload)
  }
  // 结构变化仍需补读；普通状态事件在当前请求返回后合并，不触发额外请求。
  if (
    result.refreshNeeded ||
    (isRefreshing.value && (eventType !== 'sync_task_updated' || payload.deleted))
  ) {
    void loadSyncRecords()
  }
}

const onLegacySyncEvent = () => {
  void loadSyncRecords()
}

// 全局实时事件监听
useRealtimeEvent(
  'sync_task_created',
  (data) => patchSyncRecordFromEvent(data, 'sync_task_created'),
  () => {
    resetSyncTaskEventSequences(lastSyncRecordEventSequence)
    if (isPageActive) void loadSyncRecords()
  },
)
useRealtimeEvent('sync_task_updated', (data) => patchSyncRecordFromEvent(data, 'sync_task_updated'))
useRealtimeEvent('sync_task_deleted', (data) => patchSyncRecordFromEvent(data, 'sync_task_deleted'))
useRealtimeEvent('strm_sync_task_start', onLegacySyncEvent)
useRealtimeEvent('strm_sync_task_complete', onLegacySyncEvent)

const syncRecordColumns: RecordColumn<SyncRecord>[] = [
  { key: 'id', label: '任务 ID', priority: 'primary', width: 88, align: 'center' },
  { key: 'status', label: '状态', priority: 'primary', width: 112, align: 'center' },
  { key: 'sub_status', label: '子状态', priority: 'secondary', minWidth: 112 },
  { key: 'start_time', label: '开始时间', priority: 'secondary', minWidth: 168 },
  { key: 'end_time', label: '结束时间', priority: 'secondary', minWidth: 168 },
  { key: 'local_path', label: '同步路径', priority: 'primary', minWidth: 260 },
]

const handleExpandChange = (row: SyncRecord, expandedRows: SyncRecord[]) => {
  pageStateStore.setExpandedRowKeys(
    'sync-records',
    expandedRows.map((item) => String(item.id)),
  )
}

function clearSelectedRecords() {
  selectedIds.value = []
  recordTableRef.value?.clearSelection?.()
}

function prepareSyncRecordsForQuerySwitch() {
  queryLoading.value = true
  syncRecordsRequestGate.invalidate()
  deleteOperationContext.invalidate()
  clearSelectedRecords()
  pageStateStore.setExpandedRowKeys('sync-records', [])
}

function finishSyncRecordsQuerySwitchLoading() {
  if (!isRefreshing.value && !pendingSyncRecordsRefresh.value) {
    queryLoading.value = false
  }
}

const reportSyncRecordError = (error: unknown, fallbackMessage: string, isRead = false) => {
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage,
    publicMessages: syncRecordPublicMessages,
    messagePrefix: isRead ? fallbackMessage : undefined,
  })
}

// 加载同步记录
const loadSyncRecords = async (options?: { allowPageClamp?: boolean }) => {
  const allowPageClamp = options?.allowPageClamp ?? true
  if (!isPageActive) {
    finishSyncRecordsQuerySwitchLoading()
    return
  }

  if (isRefreshing.value) {
    // 重入调用由结构变化、删除、重连或分页触发（普通状态事件不进入此路径），需先使在途旧快照失效再合并补读
    syncRecordsRequestGate.invalidate()
    pendingSyncRecordsRefresh.value = true
    return
  }

  const requestId = syncRecordsRequestGate.next()

  let clampedReloadNeeded = false
  const requestEvents: SyncTaskRecordEventPayload[] = []
  inFlightSyncRecordEvents = requestEvents
  try {
    await runRefresh(async () => {
      try {
        const data = await fetchSyncRecords(http, {
          page: currentPage.value,
          page_size: pageSize.value,
        })

        if (!syncRecordsRequestGate.isCurrent(requestId)) {
          return false
        }

        const nextTotal = data.total || 0
        if (nextTotal === 0 && currentPage.value > 1) {
          currentPage.value = 1
        } else if (
          allowPageClamp &&
          nextTotal > 0 &&
          (currentPage.value - 1) * pageSize.value >= nextTotal
        ) {
          const clampedPage = Math.max(1, Math.ceil(nextTotal / pageSize.value))
          if (clampedPage !== currentPage.value) {
            currentPage.value = clampedPage
            total.value = nextTotal
            clampedReloadNeeded = true
            return false
          }
        }

        let rows: SyncRecord[] = (data.records || []).map((item) => ({
          id: item.id,
          start_time: item.created_at,
          end_time: item.finish_at,
          status: item.status as SyncRecord['status'],
          sub_status: item.sub_status as 0 | 1 | 2 | 3 | 4,
          processed_files: item.total,
          created_strm: item.new_strm,
          downloaded_meta: item.new_meta || 0,
          uploaded_meta: item.new_upload || 0,
          local_path: item.local_path || '',
          remote_path: item.remote_path || '',
          fail_reason: item.fail_reason || '',
          scan_result: item.scan_result,
          ledger_status: item.ledger_status,
          ledger_finished_at: item.ledger_finished_at,
          ledger_error: item.ledger_error,
          generation_duration_ms: item.generation_duration_ms,
          total_duration_ms: item.total_duration_ms,
        }))

        for (const payload of requestEvents) {
          rows = applySyncRecordEventPatch({
            records: rows,
            total: nextTotal,
            currentPage: currentPage.value,
            pageSize: pageSize.value,
            eventType: 'sync_task_updated',
            payload,
          }).records
        }
        syncRecords.value = mergeStableList(syncRecords.value, rows, (row) => row.id)
        pageStateStore.setExpandedRowKeys(
          'sync-records',
          retainExistingKeys(pageState.expandedRowKeys, syncRecords.value, (row) => row.id),
        )
        total.value = nextTotal
        return true
      } catch (error) {
        if (!syncRecordsRequestGate.isCurrent(requestId)) {
          return false
        }
        reportSyncRecordError(error, '加载同步记录失败', true)
        return false
      }
    })
  } finally {
    inFlightSyncRecordEvents = null
    if (pendingSyncRecordsRefresh.value && isPageActive) {
      pendingSyncRecordsRefresh.value = false
      await loadSyncRecords({ allowPageClamp: !clampedReloadNeeded })
    } else if (clampedReloadNeeded && isPageActive) {
      await loadSyncRecords({ allowPageClamp: false })
    }
    finishSyncRecordsQuerySwitchLoading()
  }
}

// 查看任务详情
const viewTaskDetail = (taskId: number) => {
  if (isQueryRefreshing.value) return
  router.push({
    name: 'sync-task-detail',
    params: { id: taskId.toString() },
  })
}

const getSyncRecordRowKey = (row: SyncRecord) => row.id

// 分页大小改变
const handleSizeChange = (newSize: number) => {
  pageStateStore.setPagination('sync-records', 1, newSize)
  prepareSyncRecordsForQuerySwitch()
  loadSyncRecords()
}

// 当前页改变
const handleCurrentChange = (newPage: number) => {
  pageStateStore.setPagination('sync-records', newPage, pageState.pageSize)
  prepareSyncRecordsForQuerySwitch()
  loadSyncRecords()
}

const applyRouteStatusQuery = (): boolean => {
  const matched = consumeWhitelistedStatusQuery(route, router, SYNC_RECORD_STATUS_QUERY_MAP)
  if (matched === undefined) return false
  statusFilter.value = matched
  pageStateStore.setPagination('sync-records', 1, pageState.pageSize)
  clearSelectedRecords()
  pageStateStore.setExpandedRowKeys('sync-records', [])
  return true
}

const activateSyncRecordsPage = () => {
  if (isPageActive) {
    return
  }
  applyRouteStatusQuery()
  isPageActive = true
  loadSyncRecords()
}

watch(
  () => route?.query?.status,
  () => {
    if (!isPageActive) return
    if (applyRouteStatusQuery()) {
      prepareSyncRecordsForQuerySwitch()
      void loadSyncRecords()
    }
  },
)

const deactivateSyncRecordsPage = () => {
  if (!isPageActive) {
    return
  }
  isPageActive = false
  pendingSyncRecordsRefresh.value = false
  queryLoading.value = false
}

// 页面生命周期
onMounted(activateSyncRecordsPage)

onActivated(activateSyncRecordsPage)

onDeactivated(deactivateSyncRecordsPage)

onUnmounted(() => {
  isPageActive = false
  pendingSyncRecordsRefresh.value = false
  queryLoading.value = false
})

// 只有已经终结的生成任务允许删除。
const isDeletableRecord = (row: SyncRecord) => isSyncTaskTerminal(row.status)

// 单条删除（经行内 InlineConfirmPopover 确认）
const reportDeleteFailure = async (error: unknown, fallbackMessage: string) => {
  const failure = parseHttpError(error, {
    fallbackMessage,
    publicMessages: syncRecordPublicMessages,
  })
  if (!failure.shouldNotify) return
  const partial = syncRecordDeleteResult(failure)
  if (!partial) {
    reportSyncRecordError(error, fallbackMessage)
    return
  }
  const deletedIds = new Set(partial.deleted_ids)
  syncRecords.value = syncRecords.value.filter((record) => !deletedIds.has(record.id))
  selectedIds.value = selectedIds.value.filter((id) => !deletedIds.has(id))
  total.value = Math.max(0, total.value - deletedIds.size)
  console.error(fallbackMessage, failure.diagnostics)
  ElMessage.error(`已删除 ${deletedIds.size} 条同步记录；${failure.message}`)
  await loadSyncRecords()
}

const deleteRecord = async (id: number) => {
  if (hasActiveDeleteMutation.value || isQueryRefreshing.value) return
  const operationContext = deleteOperationContext.start({ mode: 'single' })

  try {
    deleteLoading.value = true
    deletingRecordId.value = id
    const result = await deleteSyncRecords(http, [id])
    if (!deleteOperationContext.isCurrent(operationContext, (c) => c.mode === 'single')) {
      return
    }

    showOperationResult(result, '删除成功', { includeFallbackWithWarnings: false })
    await loadSyncRecords()
  } catch (error) {
    if (!deleteOperationContext.isCurrent(operationContext, (c) => c.mode === 'single')) {
      return
    }
    await reportDeleteFailure(error, '删除失败')
  } finally {
    if (deleteOperationContext.isCurrent(operationContext, (c) => c.mode === 'single')) {
      deleteLoading.value = false
      deletingRecordId.value = null
      deleteOperationContext.finish(operationContext, (c) => c.mode === 'single')
    }
  }
}

// 批量删除
const batchDeleteRecords = async () => {
  if (hasActiveDeleteMutation.value || isQueryRefreshing.value || selectedIds.value.length === 0)
    return

  const ids = [...selectedIds.value]
  const operationContext = deleteOperationContext.start({ mode: 'batch' })

  try {
    batchDeleteLoading.value = true
    const result = await deleteSyncRecords(http, ids, { batch: true })
    if (!deleteOperationContext.isCurrent(operationContext, (c) => c.mode === 'batch')) {
      return
    }

    showOperationResult(result, '批量删除成功', { includeFallbackWithWarnings: false })
    clearSelectedRecords()
    await loadSyncRecords()
  } catch (error) {
    if (!deleteOperationContext.isCurrent(operationContext, (c) => c.mode === 'batch')) {
      return
    }
    await reportDeleteFailure(error, '批量删除失败')
  } finally {
    if (deleteOperationContext.isCurrent(operationContext, (c) => c.mode === 'batch')) {
      batchDeleteLoading.value = false
      deleteOperationContext.finish(operationContext, (c) => c.mode === 'batch')
    }
  }
}

// 处理多选变化
const handleSelectionChange = (selection: SyncRecord[]) => {
  if (isQueryRefreshing.value && selection.length > 0) {
    clearSelectedRecords()
    return
  }
  selectedIds.value = selection.map((r) => r.id)
}

// 切换批量模式时清空选择
watch(batchMode, (val) => {
  if (!val) clearSelectedRecords()
})

// 状态筛选变化时清空选中态并同步清理内部表格选区，避免隐藏行在切回后静默复活
watch(statusFilter, () => {
  if (selectedIds.value.length > 0) {
    clearSelectedRecords()
  }
})
</script>

<style scoped>
.sync-records-container {
  width: 100%;
  display: flex;
  flex-direction: column;
  padding: 0;
  box-sizing: border-box;
}

.sync-records-container :deep(.sync-records-page-header) {
  margin-bottom: 14px;
}

.sync-content {
  margin-top: 0;
}

.sync-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px 16px;
  padding: 10px 16px;
  margin-bottom: 14px;
}

.sync-status-filter {
  flex: 1 1 auto;
  min-width: 0;
  max-width: 100%;
}

.sync-batch-bar {
  flex-shrink: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.sync-batch-toggle-btn {
  min-width: 74px;
}

.sync-batch-strip {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px 16px;
  padding: 10px 16px;
  margin-bottom: 12px;
  border-radius: var(--qms-radius-inner);
  background: var(--qms-brand-soft);
  border: 1px solid var(--qms-brand-border);
}

.sync-batch-strip__left,
.sync-batch-strip__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
}

.sync-batch-count {
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 500;
  white-space: nowrap;
}

.sync-empty-state {
  padding: 12px 0;
}

.sync-detail-card {
  display: flex;
  flex-direction: column;
  gap: 0;
  min-width: 0;
}

.sync-detail-card .qms-detail-label {
  font-size: var(--qms-font-size-micro, 12px);
}

.sync-detail-card .qms-detail-val {
  font-size: var(--qms-font-size-sub, 13px);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.sync-detail-section + .sync-detail-section {
  margin-top: 12px;
  padding-top: 12px;
  border-top: 1px solid var(--qms-hairline);
}

.sync-detail-metrics {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px 16px;
}

.sync-detail-summary,
.sync-detail-diagnostics {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.sync-detail-paths {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px 16px;
}

.sync-detail-metric,
.sync-detail-field {
  min-width: 0;
}

.sync-detail-duration-accent {
  color: var(--qms-brand);
  font-weight: 600;
}

.qms-detail-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.sync-detail-error {
  color: var(--qms-danger);
}

.sync-row-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 6px;
  min-width: 0;
}

.sync-row-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.sync-record-id {
  color: var(--qms-text-primary);
  font-weight: 600;
}

.sync-table {
  width: 100%;
  margin-bottom: 16px;
}

.sync-path-cell {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.sync-path-cell__route {
  display: block;
  width: 100%;
  min-width: 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  white-space: normal;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.sync-path-cell__source {
  color: var(--qms-text-secondary);
}

.sync-path-cell__arrow {
  margin: 0 6px;
  color: var(--qms-text-muted);
}

.sync-path-cell__target {
  color: var(--qms-text-primary);
}

.sync-sub-status {
  color: var(--qms-text-muted);
}

/* 移动端适配 */
@media (max-width: 768px) {
  .sync-toolbar {
    flex-wrap: nowrap;
    padding: 8px 12px;
    gap: 8px;
  }

  .sync-status-filter {
    flex: 1 1 0;
  }

  .sync-batch-strip {
    padding: 8px 12px;
  }

  .sync-detail-metrics {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px 12px;
  }

  .sync-detail-metric--wide {
    grid-column: 1 / -1;
  }

  .sync-detail-paths {
    grid-template-columns: minmax(0, 1fr);
    gap: 8px;
  }
}

@media (max-width: 360px) {
  .sync-detail-metrics {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
