<template>
  <div class="sync-records-container" ref="pageContainerRef">
    <PageHeader class="sync-records-page-header" />

    <div class="sync-content">
      <!-- 状态筛选与批量删除控制 -->
      <div class="sync-toolbar qms-card-sm">
        <div class="status-filter-bar">
          <el-segmented
            v-model="statusFilter"
            :options="syncRecordStatusOptions"
            :size="isMobileView ? 'small' : 'default'"
            aria-label="按状态筛选"
            class="status-filter-segmented"
          />
        </div>
        <div class="sync-batch-bar">
          <el-button
            :type="batchMode ? 'primary' : undefined"
            :plain="batchMode"
            size="small"
            @click="batchMode = !batchMode"
          >
            {{ batchMode ? '完成' : '批量删除' }}
          </el-button>
        </div>
      </div>

      <div v-if="batchMode" class="sync-batch-strip" role="region" aria-label="批量删除操作栏">
        <div class="sync-batch-strip__left">
          <span class="sync-batch-count qms-tabular">已选 {{ selectedIds.length }} 条</span>
          <el-button
            v-if="hasDeletableRecords"
            link
            type="primary"
            size="small"
            :disabled="hasActiveDeleteMutation"
            @click="toggleSelectAllRecords"
          >
            全选
          </el-button>
        </div>
        <div class="sync-batch-strip__actions">
          <InlineConfirmPopover
            :title="`确认删除选中的 ${selectedIds.length} 条同步记录？`"
            description="仅删除同步历史记录，不影响网盘与本地媒体文件。"
            confirm-text="确定删除"
            confirm-type="danger"
            :disabled="selectedIds.length === 0 || hasActiveDeleteMutation"
            :loading="batchDeleteLoading"
            @confirm="batchDeleteRecords"
          >
            <template #reference>
              <el-button
                class="qms-btn-tinted-danger"
                size="small"
                :disabled="selectedIds.length === 0 || hasActiveDeleteMutation"
                :loading="batchDeleteLoading"
              >
                删除选中
              </el-button>
            </template>
          </InlineConfirmPopover>
        </div>
      </div>

      <ResponsiveRecordTable
        ref="recordTableRef"
        class="sync-table"
        :rows="filteredSyncRecords"
        :columns="syncRecordColumns"
        :row-key="getSyncRecordRowKey"
        :loading="initialLoading || queryLoading"
        :is-mobile="isMobileView"
        :empty-text="statusFilter === 'all' ? '暂无记录' : '当前页无符合条件的同步记录'"
        :expanded-row-keys="pageState.expandedRowKeys"
        :detail-columns="3"
        :detail-copyable-keys="syncDetailCopyableKeys"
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
                <div class="sync-detail-metric">
                  <div class="qms-detail-label">开始时间</div>
                  <div class="qms-detail-val qms-tabular">
                    {{ row.start_time ? formatDateTime(row.start_time) : '-' }}
                  </div>
                </div>
                <div class="sync-detail-metric">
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
                  <div class="qms-detail-label">网盘路径</div>
                  <div class="sync-detail-copy-row">
                    <span class="qms-detail-val qms-mono">{{ row.remote_path || '-' }}</span>
                    <CopyTextButton
                      v-if="row.remote_path"
                      :text="row.remote_path"
                      icon-only
                      aria-label="复制网盘路径"
                    />
                  </div>
                </div>
                <div class="sync-detail-field">
                  <div class="qms-detail-label">本地路径</div>
                  <div class="sync-detail-copy-row">
                    <span class="qms-detail-val qms-mono">{{ row.local_path || '-' }}</span>
                    <CopyTextButton
                      v-if="row.local_path"
                      :text="row.local_path"
                      icon-only
                      aria-label="复制本地路径"
                    />
                  </div>
                </div>
              </div>
            </div>

            <div class="sync-detail-section sync-detail-diagnostics">
              <div class="sync-detail-field">
                <div class="qms-detail-label">缺项清理</div>
                <div class="qms-detail-val">{{ getSyncCleanupSummary(row) || '-' }}</div>
              </div>
              <div v-if="row.ledger_error" class="sync-detail-field">
                <div class="qms-detail-label">文件记录更新原因</div>
                <div class="sync-detail-copy-row">
                  <span class="qms-detail-val sync-detail-error">{{ row.ledger_error }}</span>
                  <CopyTextButton
                    :text="row.ledger_error"
                    icon-only
                    aria-label="复制文件记录更新原因"
                  />
                </div>
              </div>
              <div v-if="row.fail_reason" class="sync-detail-field">
                <div class="qms-detail-label">失败原因</div>
                <div class="sync-detail-copy-row">
                  <span class="qms-detail-val sync-detail-error">{{ row.fail_reason }}</span>
                  <CopyTextButton :text="row.fail_reason" icon-only aria-label="复制失败原因" />
                </div>
              </div>
            </div>
          </div>
        </template>
        <template #actions="{ row }">
          <div class="sync-row-actions">
            <el-button type="primary" size="small" link @click="viewTaskDetail(row.id)">
              <span>详情</span>
            </el-button>
            <InlineConfirmPopover
              v-if="!batchMode && isDeletableRecord(row)"
              :title="`确认删除同步记录 #${row.id}？`"
              description="仅删除同步历史记录，不影响网盘与本地媒体文件。"
              confirm-text="确定删除"
              confirm-type="danger"
              placement="left"
              :disabled="hasActiveDeleteMutation"
              :loading="deletingRecordId === row.id"
              @confirm="deleteRecord(row.id)"
            >
              <template #reference>
                <el-button
                  type="danger"
                  size="small"
                  link
                  :disabled="hasActiveDeleteMutation"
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
          <span class="qms-tabular">{{
            row.start_time ? formatDateTime(row.start_time) : '-'
          }}</span>
        </template>
        <template #cell-end_time="{ row }">
          <span class="qms-tabular">{{ row.end_time ? formatDateTime(row.end_time) : '-' }}</span>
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

      <!-- 分页器 -->
      <ResponsivePagination
        v-if="total > 0"
        v-model:current-page="currentPage"
        v-model:page-size="pageSize"
        :total="total"
        :page-sizes="[10, 20, 50, 100]"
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
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import {
  deleteSyncRecords,
  fetchSyncRecords,
  syncRecordDeleteResult,
  syncRecordPublicMessages,
} from '@/api/syncRecords'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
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
import { formatDateTime } from '@/utils/timeUtils'
import { showOperationResult as notifyOperationResult } from '@/utils/operationFeedback'
import { ElMessage } from 'element-plus'
import {
  computed,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  useTemplateRef,
  watch,
} from 'vue'
import { useRouter } from 'vue-router'

interface SyncRecordDeleteContextSnapshot {
  contextVersion: number
  mode: 'single' | 'batch'
}

const http = useHttpClient()
const showOperationResult = (
  result: Parameters<typeof notifyOperationResult>[0],
  fallbackMessage: string,
) => notifyOperationResult(result, fallbackMessage, { includeFallbackWithWarnings: false })

const router = useRouter()

type SyncRecordStatusFilter = 'all' | 'running' | 'completed' | 'warning' | 'failed' | 'cancelled'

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
const { initialLoading, isRefreshing, runRefresh } = useBackgroundRefresh()
const pageContainerRef = useTemplateRef<HTMLElement>('pageContainerRef')
const recordTableRef = useTemplateRef<{
  clearSelection?: () => void
  toggleAllSelection?: () => void
}>('recordTableRef')
const getPageScrollContainer = () =>
  pageContainerRef.value?.closest<HTMLElement>('.main-content') ?? pageContainerRef.value
const syncRecords = ref<SyncRecord[]>([])
const queryLoading = ref(false)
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
const deleteOperationContextVersion = ref(0)
const activeDeleteOperationContext = ref<SyncRecordDeleteContextSnapshot | null>(null)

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

const pendingSyncRecordsRefresh = ref(false)
let isPageActive = false
const syncRecordsRequestGate = createActiveRequestGate(() => isPageActive)
const lastSyncRecordEventSequence = new Map<number, number>()
let inFlightSyncRecordEvents: SyncTaskRecordEventPayload[] | null = null

const patchSyncRecordFromEvent = (raw: Record<string, unknown>, eventType: SyncRecordEventType) => {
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

const syncDetailCopyableKeys = ['fail_reason', 'ledger_error', 'local_path', 'remote_path']

const syncRecordColumns: RecordColumn<SyncRecord>[] = [
  { key: 'id', label: '任务 ID', priority: 'primary', width: 88, align: 'center' },
  {
    key: 'status',
    label: '状态',
    priority: 'primary',
    width: 112,
    align: 'center',
    detailField: {
      key: 'status',
      label: '状态',
      value: (row) => getSyncTaskStatusText(row.status),
    },
  },
  { key: 'sub_status', label: '子状态', priority: 'secondary', minWidth: 112 },
  {
    key: 'start_time',
    label: '开始时间',
    priority: 'secondary',
    minWidth: 168,
    detailField: {
      key: 'start_time',
      label: '开始时间',
      value: (row) => (row.start_time ? formatDateTime(row.start_time) : '-'),
    },
  },
  {
    key: 'end_time',
    label: '结束时间',
    priority: 'secondary',
    minWidth: 168,
    detailField: {
      key: 'end_time',
      label: '结束时间',
      value: (row) => (row.end_time ? formatDateTime(row.end_time) : '-'),
    },
  },
  {
    key: 'local_path',
    label: '同步路径',
    priority: 'primary',
    minWidth: 260,
    detailField: {
      key: 'local_path',
      label: '本地路径',
      value: (row) => row.local_path,
      span: 3,
      isLongText: true,
    },
  },
  {
    key: 'remote_path',
    label: '网盘路径',
    priority: 'detail',
    detailField: {
      key: 'remote_path',
      label: '网盘路径',
      value: (row) => row.remote_path,
      span: 3,
      isLongText: true,
    },
  },
  {
    key: 'stats',
    label: '统计',
    priority: 'detail',
    detailField: {
      key: 'stats',
      label: '统计',
      value: (row) => getSyncStatsSummary(row),
      span: 3,
    },
  },
  {
    key: 'scan_result',
    label: '处理结果',
    priority: 'detail',
    detailField: {
      key: 'scan_result',
      label: '处理结果',
      value: (row) => getSyncScanSummary(row.scan_result),
      span: 3,
    },
  },
  {
    key: 'ledger_status',
    label: '文件记录更新',
    priority: 'detail',
    detailField: {
      key: 'ledger_status',
      label: '文件记录更新',
      value: (row) => getSyncLedgerStatusText(row.ledger_status),
    },
  },
  {
    key: 'generation_duration',
    label: '生成耗时',
    priority: 'detail',
    detailField: {
      key: 'generation_duration',
      label: '生成耗时',
      value: (row) =>
        getSyncGenerationDuration(row.start_time, row.end_time, row.generation_duration_ms),
    },
  },
  {
    key: 'total_duration',
    label: '总耗时',
    priority: 'detail',
    detailField: {
      key: 'total_duration',
      label: '总耗时',
      value: (row) => getSyncTotalDuration(row.start_time, row.end_time, row),
    },
  },
  {
    key: 'ledger_error',
    label: '文件记录更新原因',
    priority: 'detail',
    detailField: {
      key: 'ledger_error',
      label: '文件记录更新原因',
      value: (row) => row.ledger_error || '-',
      span: 3,
      isLongText: true,
    },
  },
  {
    key: 'cleanup',
    label: '缺项清理',
    priority: 'detail',
    detailField: {
      key: 'cleanup',
      label: '缺项清理',
      value: (row) => getSyncCleanupSummary(row),
      span: 3,
      isLongText: true,
    },
  },
  {
    key: 'fail_reason',
    label: '失败原因',
    priority: 'detail',
    detailField: {
      key: 'fail_reason',
      label: '失败原因',
      value: (row) => row.fail_reason || '-',
      span: 3,
      isLongText: true,
    },
  },
]

const handleExpandChange = (row: SyncRecord, expandedRows: SyncRecord[]) => {
  pageStateStore.setExpandedRowKeys(
    'sync-records',
    expandedRows.map((item) => String(item.id)),
  )
}

function invalidateDeleteOperationContext() {
  deleteOperationContextVersion.value += 1
  activeDeleteOperationContext.value = null
  deleteLoading.value = false
  deletingRecordId.value = null
  batchDeleteLoading.value = false
}

function startDeleteOperationContext(
  mode: SyncRecordDeleteContextSnapshot['mode'],
): SyncRecordDeleteContextSnapshot {
  invalidateDeleteOperationContext()
  const snapshot = {
    contextVersion: deleteOperationContextVersion.value,
    mode,
  }
  activeDeleteOperationContext.value = snapshot
  return snapshot
}

function isDeleteOperationContextCurrent(
  snapshot: SyncRecordDeleteContextSnapshot | null,
  mode?: SyncRecordDeleteContextSnapshot['mode'],
): snapshot is SyncRecordDeleteContextSnapshot {
  return (
    isPageActive &&
    !!snapshot &&
    !!activeDeleteOperationContext.value &&
    activeDeleteOperationContext.value.contextVersion === snapshot.contextVersion &&
    snapshot.contextVersion === deleteOperationContextVersion.value &&
    (mode === undefined || snapshot.mode === mode)
  )
}

function finishDeleteOperationContext(
  snapshot: SyncRecordDeleteContextSnapshot,
  mode: SyncRecordDeleteContextSnapshot['mode'],
) {
  if (isDeleteOperationContextCurrent(snapshot, mode)) {
    activeDeleteOperationContext.value = null
  }
}

function clearSelectedRecords() {
  selectedIds.value = []
  recordTableRef.value?.clearSelection?.()
}

function clearSyncRecordsForQuerySwitch() {
  queryLoading.value = true
  syncRecordsRequestGate.invalidate()
  invalidateDeleteOperationContext()
  syncRecords.value = []
  total.value = 0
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
const loadSyncRecords = async () => {
  if (!isPageActive) {
    finishSyncRecordsQuerySwitchLoading()
    return
  }

  const requestId = syncRecordsRequestGate.next()

  if (isRefreshing.value) {
    pendingSyncRecordsRefresh.value = true
    return
  }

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
          return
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
            total: data.total || 0,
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
        total.value = data.total || 0
      } catch (error) {
        if (!syncRecordsRequestGate.isCurrent(requestId)) {
          return
        }
        reportSyncRecordError(error, '加载同步记录失败', true)
      }
    })
  } finally {
    inFlightSyncRecordEvents = null
    if (pendingSyncRecordsRefresh.value && isPageActive) {
      pendingSyncRecordsRefresh.value = false
      await loadSyncRecords()
    }
    finishSyncRecordsQuerySwitchLoading()
  }
}

// 查看任务详情
const viewTaskDetail = (taskId: number) => {
  router.push({
    name: 'sync-task-detail',
    params: { id: taskId.toString() },
  })
}

const getSyncRecordRowKey = (row: SyncRecord) => row.id

// 分页大小改变
const handleSizeChange = (newSize: number) => {
  pageStateStore.setPagination('sync-records', 1, newSize)
  clearSyncRecordsForQuerySwitch()
  loadSyncRecords()
}

// 当前页改变
const handleCurrentChange = (newPage: number) => {
  pageStateStore.setPagination('sync-records', newPage, pageState.pageSize)
  clearSyncRecordsForQuerySwitch()
  loadSyncRecords()
}

const activateSyncRecordsPage = () => {
  if (isPageActive) {
    return
  }
  isPageActive = true
  loadSyncRecords()
}

const deactivateSyncRecordsPage = () => {
  if (!isPageActive) {
    return
  }
  isPageActive = false
  pendingSyncRecordsRefresh.value = false
  queryLoading.value = false
  syncRecordsRequestGate.invalidate()
  invalidateDeleteOperationContext()
}

// 页面生命周期
onMounted(activateSyncRecordsPage)

onActivated(activateSyncRecordsPage)

usePageScrollRestore({
  pageKey: 'sync-records',
  getScrollContainer: getPageScrollContainer,
})

onDeactivated(deactivateSyncRecordsPage)

onUnmounted(() => {
  isPageActive = false
  pendingSyncRecordsRefresh.value = false
  queryLoading.value = false
  syncRecordsRequestGate.invalidate()
  invalidateDeleteOperationContext()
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
  if (hasActiveDeleteMutation.value) return
  const operationContext = startDeleteOperationContext('single')

  try {
    if (!isDeleteOperationContextCurrent(operationContext, 'single')) {
      return
    }

    deleteLoading.value = true
    deletingRecordId.value = id
    const result = await deleteSyncRecords(http, [id])
    if (!isDeleteOperationContextCurrent(operationContext, 'single')) {
      return
    }

    showOperationResult(result, '删除成功')
    await loadSyncRecords()
  } catch (error) {
    if (!isDeleteOperationContextCurrent(operationContext, 'single')) {
      return
    }
    await reportDeleteFailure(error, '删除失败')
  } finally {
    if (isDeleteOperationContextCurrent(operationContext, 'single')) {
      deleteLoading.value = false
      deletingRecordId.value = null
      finishDeleteOperationContext(operationContext, 'single')
    }
  }
}

// 批量删除
const batchDeleteRecords = async () => {
  if (hasActiveDeleteMutation.value || selectedIds.value.length === 0) return

  const ids = [...selectedIds.value]
  const operationContext = startDeleteOperationContext('batch')

  try {
    if (!isDeleteOperationContextCurrent(operationContext, 'batch')) {
      return
    }

    batchDeleteLoading.value = true
    const result = await deleteSyncRecords(http, ids, { batch: true })
    if (!isDeleteOperationContextCurrent(operationContext, 'batch')) {
      return
    }

    showOperationResult(result, '批量删除成功')
    clearSelectedRecords()
    await loadSyncRecords()
  } catch (error) {
    if (!isDeleteOperationContextCurrent(operationContext, 'batch')) {
      return
    }
    await reportDeleteFailure(error, '批量删除失败')
  } finally {
    if (isDeleteOperationContextCurrent(operationContext, 'batch')) {
      batchDeleteLoading.value = false
      finishDeleteOperationContext(operationContext, 'batch')
    }
  }
}

// 处理多选变化
const handleSelectionChange = (selection: SyncRecord[]) => {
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
  max-width: none;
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

.status-filter-bar {
  flex: 1 1 auto;
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: thin;
}

.sync-batch-bar {
  flex-shrink: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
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
  font-size: 13px;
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

.sync-detail-copy-row {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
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
  min-width: 0;
  font-size: 12.5px;
  overflow-wrap: anywhere;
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
    padding: 10px 12px;
    gap: 8px;
  }

  .sync-batch-strip {
    padding: 8px 12px;
  }

  .sync-detail-metrics,
  .sync-detail-paths {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .sync-row-actions {
    justify-content: center;
  }

  .status-filter-bar {
    flex: 1 1 100%;
    width: 100%;
  }

  .sync-table :deep(.record-table) {
    font-size: 12px;
  }
}
</style>
