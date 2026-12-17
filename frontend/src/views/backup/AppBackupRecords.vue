<template>
  <div class="backup-records-container">
    <PageHeader>
      <template #actions>
        <div class="action-section">
          <el-button
            type="primary"
            :size="isMobile ? 'small' : 'default'"
            :icon="Upload"
            :loading="backupStarting"
            :disabled="backupStore.isRunning || backupStore.restartRequired"
            @click="startManualBackup"
          >
            <span>手动备份</span>
          </el-button>
          <span
            v-if="backupStore.isRunning"
            class="backup-progress-label"
            role="status"
            aria-live="polite"
          >
            备份正在进行中…
          </span>
        </div>
      </template>
    </PageHeader>

    <el-alert
      title="当前备份与恢复功能仍在完善，建议同时使用外部方式备份重要数据"
      type="warning"
      :closable="false"
      class="backup-notice-alert"
    />

    <StatusFilterBar
      v-model="statusFilter"
      :options="backupStatusFilterOptions"
      :is-mobile="isMobile"
      mobile-mode="select"
      :size="isMobile ? 'small' : 'default'"
      aria-label="按备份状态筛选"
      select-prefix="状态"
      class="backup-status-filter"
    />

    <ResponsiveRecordTable
      :rows="filteredBackupRecords"
      :columns="backupRecordColumns"
      :row-key="getBackupRecordRowKey"
      :loading="recordsLoading && backupRecords.length === 0"
      :refreshing="recordsLoading && backupRecords.length > 0"
      :is-mobile="isMobile"
      :empty-text="statusFilter === 'all' ? '暂无备份记录' : '当前页无符合条件的备份记录'"
      show-all-details
      :detail-columns="3"
      :detail-copyable-keys="backupDetailCopyableKeys"
    >
      <template #empty>
        <el-empty
          :description="isEmptyFilteredResult ? '当前页无符合条件的备份记录' : '暂无备份记录'"
          :image-size="80"
        >
          <el-button v-if="isEmptyFilteredResult" @click="statusFilter = 'all'">查看全部</el-button>
          <el-button
            v-else
            type="primary"
            :icon="Upload"
            :loading="backupStarting"
            :disabled="backupStore.isRunning || backupStore.restartRequired"
            @click="startManualBackup"
          >
            手动备份
          </el-button>
        </el-empty>
      </template>
      <template #actions="{ row }">
        <div class="record-actions">
          <el-button
            v-if="row.file_status === 'available'"
            type="primary"
            size="small"
            link
            :disabled="downloadingIds.has(row.id)"
            :loading="downloadingIds.has(row.id)"
            @click="downloadBackup(row.id, getFilenameFromPath(row.file_path))"
          >
            <span>下载</span>
          </el-button>
          <el-button
            v-if="row.file_status === 'available'"
            type="warning"
            size="small"
            link
            :disabled="restoringBackup || backupStore.isRunning || backupStore.restartRequired"
            @click="handleRestoreBackup(row)"
          >
            <span>恢复</span>
          </el-button>
          <InlineConfirmPopover
            title="确定要删除此备份记录吗？"
            description="当前备份目录内关联的文件也将删除"
            confirm-text="删除"
            confirm-type="danger"
            :placement="isMobile ? 'top-end' : 'left'"
            :disabled="deletingIds.has(row.id)"
            :loading="deletingIds.has(row.id)"
            @confirm="deleteBackupRecord(row.id)"
          >
            <template #reference>
              <el-button
                type="danger"
                size="small"
                link
                :disabled="deletingIds.has(row.id)"
                :loading="deletingIds.has(row.id)"
              >
                <span>删除</span>
              </el-button>
            </template>
          </InlineConfirmPopover>
        </div>
      </template>
      <template #cell-id="{ row }">
        <span class="qms-mono qms-tabular backup-record-id">#{{ row.id }}</span>
      </template>
      <template #cell-status="{ row }">
        <el-tag :type="getStatusTagType(row.status)" size="small">
          {{ getStatusText(row.status) }}
        </el-tag>
      </template>
      <template #cell-backup_type="{ row }">
        <el-tag :type="row.backup_type === 'manual' ? 'primary' : 'info'" size="small">
          {{ row.backup_type === 'manual' ? '手动' : '自动' }}
        </el-tag>
      </template>
      <template #cell-created_at="{ row }">
        <span
          class="qms-tabular"
          tabindex="0"
          @mouseenter="showTimeTooltip($event, row.created_at)"
          @mouseleave="hideTimeTooltip($event)"
          @focusin="showTimeTooltip($event, row.created_at)"
          @focusout="hideTimeTooltip($event)"
          >{{ formatRelativeTime(row.created_at, relativeNowMs) }}</span
        >
      </template>
      <template #cell-file_status="{ row }">
        <el-tag :type="row.file_status === 'available' ? 'info' : 'warning'" size="small">
          {{ getFileStatusText(row.file_status) }}
        </el-tag>
      </template>
      <template #cell-file_path="{ row }">
        <span class="qms-mono backup-file-path">{{ row.file_path || '-' }}</span>
      </template>
    </ResponsiveRecordTable>

    <VirtualCellTooltip
      :visible="Boolean(activeTimeTooltip)"
      :virtual-ref="activeTimeTooltip?.trigger"
      :content="activeTimeTooltip?.data ?? ''"
    />

    <ResponsivePagination
      v-if="totalRecords > 0"
      v-model:current-page="currentPage"
      v-model:page-size="pageSize"
      :total="totalRecords"
      :is-mobile="isMobile"
      @current-change="loadBackupRecords"
      @size-change="handlePageSizeChange"
    />
  </div>
</template>

<script setup lang="ts">
import {
  computed,
  inject,
  ref,
  onActivated,
  onDeactivated,
  onMounted,
  onBeforeUnmount,
  watch,
} from 'vue'
import { routeLocationKey, routerKey } from 'vue-router'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import VirtualCellTooltip from '@/components/common/VirtualCellTooltip.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { useVirtualTooltip } from '@/composables/useVirtualTooltip'
import { Upload } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { useHttpClient } from '@/http/client'
import * as backupAPI from '@/api/backup'
import { confirmDatabaseRestore } from '@/components/backup/backupRestoreConfirm'
import { useBackupStore } from '@/stores/backup'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import type { BackupRecordListItem, BackupStatus } from '@/types/backup'
import type { RecordColumn } from '@/types/recordTable'
import { triggerBlobDownload } from '@/utils/fileDownload'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { consumeWhitelistedStatusQuery } from '@/utils/routeQueryUtils'
import { formatDateTime, formatDurationMs, formatRelativeTime } from '@/utils/timeUtils'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'

type BackupStatusFilter = 'all' | 'completed' | 'failed' | 'running'

const BACKUP_STATUS_QUERY_MAP: Readonly<Record<string, BackupStatusFilter>> = {
  all: 'all',
  completed: 'completed',
  failed: 'failed',
  running: 'running',
}

const backupStatusFilterOptions: Array<{ label: string; value: BackupStatusFilter }> = [
  { label: '全部', value: 'all' },
  { label: '成功', value: 'completed' },
  { label: '失败', value: 'failed' },
  { label: '进行中', value: 'running' },
]

const http = useHttpClient()
const route = inject(routeLocationKey, null)
const router = inject(routerKey, null)
const relativeNowMs = useRelativeTimeNow()
const showBackupOperationResult = (
  result: Parameters<typeof showOperationResult>[0],
  fallbackMessage: string,
) => showOperationResult(result, fallbackMessage, { includeFallbackWithWarnings: false })

const backupStore = useBackupStore()
const { isMobile } = useDeviceType()

const backupDetailCopyableKeys = ['file_path']
const backupStarting = ref(false)
const recordsLoading = ref(false)
const restoringBackup = ref(false)
const downloadingIds = ref(new Set<number>())
const deletingIds = ref(new Set<number>())
const backupRecords = ref<BackupRecordListItem[]>([])
const statusFilter = ref<BackupStatusFilter>('all')
const currentPage = ref(1)
const pageSize = ref(20)
const totalRecords = ref(0)
const recordsGate = useActiveRequestGate()
let recordsRefreshTimer: ReturnType<typeof setTimeout> | null = null

const matchesBackupStatus = (row: BackupRecordListItem, filter: BackupStatusFilter): boolean => {
  switch (filter) {
    case 'completed':
      return row.status === 'completed'
    case 'failed':
      return row.status === 'failed' || row.status === 'timeout' || row.status === 'unconfirmed'
    case 'running':
      return row.status === 'running' || row.status === 'pending'
    default:
      return true
  }
}

const filteredBackupRecords = computed(() =>
  statusFilter.value === 'all'
    ? backupRecords.value
    : backupRecords.value.filter((row) => matchesBackupStatus(row, statusFilter.value)),
)

const isEmptyFilteredResult = computed(
  () =>
    !recordsLoading.value &&
    statusFilter.value !== 'all' &&
    backupRecords.value.length > 0 &&
    filteredBackupRecords.value.length === 0,
)

const {
  active: activeTimeTooltip,
  show: showVirtualTimeTooltip,
  hide: hideTimeTooltip,
  clear: clearTimeTooltip,
} = useVirtualTooltip<string>({
  clearOn: [isMobile, currentPage, pageSize, statusFilter],
  pruneOn: backupRecords,
})

const showTimeTooltip = (event: Event, timestamp: number | null | undefined) => {
  if (!timestamp) {
    clearTimeTooltip()
    return
  }
  showVirtualTimeTooltip(event, formatDateTime(timestamp))
}

const clearRecordsRefreshTimer = () => {
  if (recordsRefreshTimer === null) return
  clearTimeout(recordsRefreshTimer)
  recordsRefreshTimer = null
}

const reportError = createErrorReporter(backupAPI.backupPublicMessages, {
  isActive: () => recordsGate.isActive(),
})

const backupRecordColumns: RecordColumn<BackupRecordListItem>[] = [
  {
    key: 'id',
    label: 'ID',
    priority: 'primary',
    width: 80,
    align: 'center',
    detailField: { key: 'id', label: 'ID', value: (row) => row.id },
  },
  {
    key: 'status',
    label: '任务状态',
    priority: 'primary',
    width: 110,
    align: 'center',
    detailField: { key: 'status', label: '任务状态', value: (row) => getStatusText(row.status) },
  },
  {
    key: 'backup_type',
    label: '类型',
    priority: 'primary',
    width: 100,
    align: 'center',
    detailField: {
      key: 'backup_type',
      label: '类型',
      value: (row) => (row.backup_type === 'manual' ? '手动' : '自动'),
    },
  },
  {
    key: 'created_at',
    label: '创建时间',
    priority: 'primary',
    width: 180,
    detailField: {
      key: 'created_at',
      label: '创建时间',
      value: (row) => formatDateTime(row.created_at),
    },
  },
  {
    key: 'duration_ms',
    label: '耗时',
    priority: 'detail',
    detailField: {
      key: 'duration_ms',
      label: '耗时',
      value: (row) => formatDurationMs(row.duration_ms),
    },
  },
  {
    key: 'file_size',
    label: '文件大小',
    priority: 'detail',
    detailField: {
      key: 'file_size',
      label: '文件大小',
      value: (row) => (row.file_size ? formatFileSize(row.file_size) : '-'),
    },
  },
  {
    key: 'file_status',
    label: '备份文件',
    priority: 'primary',
    width: 120,
    detailField: {
      key: 'file_status',
      label: '备份文件',
      value: (row) => getFileStatusText(row.file_status),
    },
  },
  {
    key: 'file_path',
    label: '文件路径',
    priority: 'secondary',
    minWidth: 320,
    detailField: {
      key: 'file_path',
      label: '文件路径',
      value: (row) => row.file_path,
      span: 3,
      isLongText: true,
    },
  },
  {
    key: 'created_reason',
    label: '原因',
    priority: 'detail',
    detailField: {
      key: 'created_reason',
      label: '原因',
      value: (row) => row.created_reason,
      span: 3,
      isLongText: true,
    },
  },
]

const getBackupRecordRowKey = (row: BackupRecordListItem) => row.id

const startManualBackup = async () => {
  if (!recordsGate.isActive() || backupStarting.value) return
  backupStarting.value = true
  try {
    const result = await backupAPI.createBackup(http, '手动备份')
    backupStore.startProgressPolling('backup', http)
    if (!recordsGate.isActive()) return
    showBackupOperationResult(result, '备份任务已启动')
    clearRecordsRefreshTimer()
    recordsRefreshTimer = setTimeout(() => {
      recordsRefreshTimer = null
      if (recordsGate.isActive()) loadBackupRecords()
    }, 2000)
  } catch (error: unknown) {
    if (!recordsGate.isActive()) return
    reportError(error, '启动备份任务失败')
  } finally {
    backupStarting.value = false
  }
}

const loadBackupRecordsPage = async (allowPageClamp = true): Promise<void> => {
  if (!recordsGate.isActive()) return
  const requestId = recordsGate.next()
  recordsLoading.value = true
  let clampReloadNeeded = false
  try {
    const requestedPage = currentPage.value
    const requestedPageSize = Math.max(1, pageSize.value)
    const records = await backupAPI.fetchBackupRecords(http, {
      page: requestedPage,
      page_size: requestedPageSize,
      type: 'all',
    })
    if (!recordsGate.isCurrent(requestId)) return
    const list = records.list ?? []
    if (records.total <= 0) {
      if (currentPage.value !== 1) {
        currentPage.value = 1
      }
    } else if (allowPageClamp && list.length === 0 && records.total > 0 && requestedPage > 1) {
      const clampedPage = Math.max(1, Math.ceil(records.total / requestedPageSize))
      if (clampedPage !== requestedPage) {
        currentPage.value = clampedPage
        totalRecords.value = records.total
        clampReloadNeeded = true
      }
    }
    if (!clampReloadNeeded) {
      backupRecords.value = list
      totalRecords.value = records.total
    }
  } catch (error: unknown) {
    if (!recordsGate.isCurrent(requestId)) return
    reportError(error, '加载备份记录失败')
  } finally {
    if (!clampReloadNeeded && recordsGate.isCurrent(requestId)) {
      recordsLoading.value = false
    }
  }
  if (clampReloadNeeded && recordsGate.isCurrent(requestId)) {
    await loadBackupRecordsPage(false)
  }
}

const loadBackupRecords = () => loadBackupRecordsPage(true)

const handlePageSizeChange = () => {
  currentPage.value = 1
  loadBackupRecords()
}

const getFilenameFromPath = (filePath: string): string => {
  if (!filePath) return 'backup.zip'
  return filePath.split(/[/\\]/).pop() || 'backup.zip'
}

const downloadBackup = async (recordId: number, filename: string) => {
  if (!recordsGate.isActive() || downloadingIds.value.has(recordId)) return
  downloadingIds.value.add(recordId)
  try {
    const data = await backupAPI.downloadBackup(http, recordId)
    if (!recordsGate.isActive()) return
    const blob = data instanceof Blob ? data : new Blob([data])
    triggerBlobDownload(blob, filename)
  } catch (error: unknown) {
    if (!recordsGate.isActive()) return
    reportError(error, '下载备份文件失败')
  } finally {
    downloadingIds.value.delete(recordId)
  }
}

const deleteBackupRecord = async (recordId: number) => {
  if (!recordsGate.isActive() || deletingIds.value.has(recordId)) return
  deletingIds.value.add(recordId)
  try {
    const result = await backupAPI.deleteBackup(http, recordId)
    if (!recordsGate.isActive()) return
    showBackupOperationResult(result, '备份记录已删除')
    await loadBackupRecords()
  } catch (error: unknown) {
    if (recordsGate.isActive()) {
      reportError(error, '删除备份记录失败')
    }
  } finally {
    deletingIds.value.delete(recordId)
  }
}

const handleRestoreBackup = async (record: BackupRecordListItem) => {
  if (
    !recordsGate.isActive() ||
    restoringBackup.value ||
    backupStore.isRunning ||
    backupStore.restartRequired
  ) {
    return
  }
  restoringBackup.value = true
  try {
    await confirmDatabaseRestore({
      title: '确认恢复备份',
      details: [
        { label: '备份时间', value: formatDateTime(record.created_at) },
        {
          label: '备份类型',
          value: record.backup_type === 'manual' ? '手动备份' : '自动备份',
        },
        ...(record.created_reason ? [{ label: '备份原因', value: record.created_reason }] : []),
      ],
    })
    if (!recordsGate.isActive()) return

    ElMessage.info('正在启动恢复任务…')
    const result = await backupAPI.restoreBackup(http, record.id)
    backupStore.startProgressPolling('restore', http, result.data?.restore_receipt)
    if (!recordsGate.isActive()) return
    showBackupOperationResult(result, '恢复任务已启动')
  } catch (error) {
    if (!recordsGate.isActive()) return
    reportError(error, '恢复备份失败')
  } finally {
    restoringBackup.value = false
  }
}

const getStatusTagType = (
  status: BackupStatus,
): 'primary' | 'success' | 'info' | 'warning' | 'danger' => {
  switch (status) {
    case 'completed':
      return 'success'
    case 'failed':
      return 'danger'
    case 'running':
      return 'primary'
    case 'timeout':
    case 'unconfirmed':
      return 'warning'
    case 'pending':
    case 'cancelled':
    default:
      return 'info'
  }
}

const getStatusText = (status: BackupStatus): string => {
  switch (status) {
    case 'completed':
      return '成功'
    case 'failed':
      return '失败'
    case 'cancelled':
      return '已取消'
    case 'timeout':
      return '超时'
    case 'running':
      return '运行中'
    case 'pending':
      return '等待中'
    case 'unconfirmed':
      return '结果未记录'
    default:
      return status
  }
}

const getFileStatusText = (status: BackupRecordListItem['file_status']) => {
  switch (status) {
    case 'available':
      return '文件存在'
    case 'missing':
      return '文件已缺失'
    default:
      return '文件不可用'
  }
}

let isPageActive = false

const applyRouteStatusQuery = (): boolean => {
  const matched = consumeWhitelistedStatusQuery(route, router, BACKUP_STATUS_QUERY_MAP)
  if (matched === undefined) return false
  statusFilter.value = matched
  currentPage.value = 1
  return true
}

watch(
  () => route?.query?.status,
  () => {
    if (!isPageActive) return
    if (applyRouteStatusQuery()) {
      void loadBackupRecords()
    }
  },
)

onMounted(() => {
  if (isPageActive) return
  isPageActive = true
  applyRouteStatusQuery()
  loadBackupRecords()
})

onActivated(() => {
  if (isPageActive) return
  isPageActive = true
  if (applyRouteStatusQuery()) {
    void loadBackupRecords()
  }
})

onDeactivated(() => {
  isPageActive = false
})

onBeforeUnmount(() => {
  isPageActive = false
  clearRecordsRefreshTimer()
})
</script>

<style scoped>
.backup-notice-alert {
  margin-bottom: 14px;
  border-radius: var(--qms-radius-inner);
}

.backup-status-filter {
  margin-bottom: 14px;
}

.action-section {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
}

.backup-progress-label {
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-sub, 13px);
}

.backup-record-id {
  color: var(--qms-text-primary);
  font-weight: 600;
}

.backup-file-path {
  font-size: var(--qms-font-size-caption, 12.5px);
  overflow-wrap: anywhere;
  word-break: break-all;
}

.record-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  min-width: 0;
}

.record-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .record-actions {
    gap: 6px 10px;
  }
}
</style>
