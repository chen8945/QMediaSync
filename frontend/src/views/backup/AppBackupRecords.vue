<template>
  <div class="backup-records-container">
    <PageHeader>
      <template #actions>
        <div class="action-section">
          <el-button
            type="primary"
            :icon="Upload"
            :loading="backupStarting"
            :disabled="backupStore.isRunning || backupStore.restartRequired"
            @click="startManualBackup"
          >
            <span>手动备份</span>
          </el-button>
          <span v-if="backupStore.isRunning" class="backup-progress-label"> 备份正在进行中… </span>
        </div>
      </template>
    </PageHeader>

    <el-alert
      title="重要提示：当前备份与恢复功能仍在完善，建议同时使用外部方式备份重要数据；后续将持续完善。"
      type="warning"
      :closable="false"
      class="backup-notice-alert"
    />

    <ResponsiveRecordTable
      :rows="backupRecords"
      :columns="backupRecordColumns"
      :row-key="getBackupRecordRowKey"
      :loading="recordsLoading"
      :is-mobile="isMobile"
      show-all-details
      :detail-columns="3"
      :detail-copyable-keys="backupDetailCopyableKeys"
    >
      <template #actions="{ row }">
        <div class="record-actions">
          <el-button
            v-if="row.file_status === 'available'"
            type="primary"
            size="small"
            link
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
            description="当前备份目录内关联的文件也将删除。"
            confirm-text="确定删除"
            confirm-type="danger"
            placement="left"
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
        <span class="qms-tabular">{{ formatDateTime(row.created_at) }}</span>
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

    <ResponsivePagination
      v-model:current-page="currentPage"
      v-model:page-size="pageSize"
      :total="totalRecords"
      :page-sizes="[10, 20, 50, 100]"
      :is-mobile="isMobile"
      @current-change="loadBackupRecords"
      @size-change="handlePageSizeChange"
    />
  </div>
</template>

<script setup lang="ts">
import { h, ref, onMounted, onBeforeUnmount } from 'vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { Upload } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useHttpClient } from '@/http/client'
import * as backupAPI from '@/api/backup'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { useBackupStore } from '@/stores/backup'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import type { BackupRecordListItem, BackupStatus } from '@/types/backup'
import type { RecordColumn } from '@/types/recordTable'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { formatDateTime, formatDuration } from '@/utils/timeUtils'
import { showOperationResult } from '@/utils/operationFeedback'

const http = useHttpClient()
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
const deletingIds = ref(new Set<number>())
const backupRecords = ref<BackupRecordListItem[]>([])
const currentPage = ref(1)
const pageSize = ref(20)
const totalRecords = ref(0)
let mounted = true
const recordsGate = createActiveRequestGate(() => mounted)
let recordsRefreshTimer: ReturnType<typeof setTimeout> | null = null

const clearRecordsRefreshTimer = () => {
  if (recordsRefreshTimer === null) return
  clearTimeout(recordsRefreshTimer)
  recordsRefreshTimer = null
}

const reportError = (error: unknown, fallbackMessage: string) => {
  if (isMessageBoxCancelError(error)) return
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage,
    publicMessages: backupAPI.backupPublicMessages,
  })
}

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
    key: 'backup_duration',
    label: '耗时',
    priority: 'detail',
    detailField: {
      key: 'backup_duration',
      label: '耗时',
      value: (row) => formatDuration(row.backup_duration),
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
  if (!mounted || backupStarting.value) return
  backupStarting.value = true
  try {
    const result = await backupAPI.createBackup(http, '手动备份')
    backupStore.startProgressPolling('backup', http)
    if (!mounted) return
    showBackupOperationResult(result, '备份任务已启动')
    clearRecordsRefreshTimer()
    recordsRefreshTimer = setTimeout(() => {
      recordsRefreshTimer = null
      if (mounted) loadBackupRecords()
    }, 2000)
  } catch (error: unknown) {
    if (!mounted) return
    reportError(error, '启动备份任务失败')
  } finally {
    if (mounted) {
      backupStarting.value = false
    }
  }
}

const loadBackupRecords = async () => {
  if (!mounted) return
  const requestId = recordsGate.next()
  recordsLoading.value = true
  try {
    const records = await backupAPI.fetchBackupRecords(http, {
      page: currentPage.value,
      page_size: pageSize.value,
      type: 'all',
    })
    if (!recordsGate.isCurrent(requestId)) return
    backupRecords.value = records.list
    totalRecords.value = records.total
  } catch (error: unknown) {
    if (!recordsGate.isCurrent(requestId)) return
    reportError(error, '加载备份记录失败')
  } finally {
    if (recordsGate.isCurrent(requestId)) {
      recordsLoading.value = false
    }
  }
}

const handlePageSizeChange = () => {
  currentPage.value = 1
  loadBackupRecords()
}

const getFilenameFromPath = (filePath: string): string => {
  if (!filePath) return 'backup.zip'
  return filePath.split('/').pop() || 'backup.zip'
}

const downloadBackup = async (recordId: number, filename: string) => {
  if (!mounted) return
  try {
    const data = await backupAPI.downloadBackup(http, recordId)
    if (!mounted) return
    const url = window.URL.createObjectURL(new Blob([data]))
    const link = document.createElement('a')
    link.href = url
    link.setAttribute('download', filename)
    document.body.appendChild(link)
    link.click()
    link.remove()
    window.URL.revokeObjectURL(url)
  } catch (error: unknown) {
    if (!mounted) return
    reportError(error, '下载备份文件失败')
  }
}

const deleteBackupRecord = async (recordId: number) => {
  if (!mounted || deletingIds.value.has(recordId)) return
  deletingIds.value.add(recordId)
  try {
    const result = await backupAPI.deleteBackup(http, recordId)
    if (!mounted) return
    showBackupOperationResult(result, '备份记录已删除')
    await loadBackupRecords()
  } catch (error: unknown) {
    if (mounted) {
      reportError(error, '删除备份记录失败')
    }
  } finally {
    if (mounted) {
      deletingIds.value.delete(recordId)
    }
  }
}

const handleRestoreBackup = async (record: BackupRecordListItem) => {
  if (!mounted || restoringBackup.value || backupStore.isRunning || backupStore.restartRequired) {
    return
  }
  restoringBackup.value = true
  try {
    const confirmContent = h('div', { style: 'line-height: 1.8;' }, [
      h('p', [h('strong', '备份时间：'), formatDateTime(record.created_at)]),
      h('p', [
        h('strong', '备份类型：'),
        record.backup_type === 'manual' ? '手动备份' : '自动备份',
      ]),
      ...(record.created_reason
        ? [h('p', [h('strong', '备份原因：'), record.created_reason])]
        : []),
      h(
        'p',
        '此操作将替换当前业务数据，本实例的备份历史保留，导入失败会回滚；如果提交结果异常，请查看日志核验数据。',
      ),
      h('p', '迁移时请一并保留原 config/，尤其是 encryption.key。'),
      h(
        'p',
        {
          style:
            'color: var(--el-color-danger); font-weight: bold; font-size: 16px; margin-top: 8px;',
        },
        '恢复期间服务暂停；进入维护后，无论恢复成功或失败，都需重启应用服务后重新登录。支持的运行方式可在结果弹窗中点击“重启服务”。',
      ),
    ])

    await ElMessageBox.confirm(confirmContent, '确认恢复备份', {
      confirmButtonText: '确认恢复',
      cancelButtonText: '取消',
      type: 'warning',
    })
    if (!mounted) return

    // 用户确认后，调用恢复 API
    await restoreBackup(record.id)
  } catch (error) {
    if (!mounted) return
    reportError(error, '恢复备份失败')
  } finally {
    if (mounted) {
      restoringBackup.value = false
    }
  }
}

const restoreBackup = async (recordId: number) => {
  if (!mounted) return
  try {
    restoringBackup.value = true
    ElMessage.info('正在启动恢复任务…')

    const result = await backupAPI.restoreBackup(http, recordId)
    backupStore.startProgressPolling('restore', http, result.data?.restore_receipt)
    if (!mounted) return
    showBackupOperationResult(result, '恢复任务已启动')
  } catch (error) {
    if (!mounted) return
    reportError(error, '恢复备份失败')
  } finally {
    if (mounted) {
      restoringBackup.value = false
    }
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

onMounted(() => {
  loadBackupRecords()
})

onBeforeUnmount(() => {
  mounted = false
  recordsGate.invalidate()
  clearRecordsRefreshTimer()
})
</script>

<style scoped>
.backup-notice-alert {
  margin-bottom: 18px;
  border-radius: var(--qms-radius-inner);
}

.action-section {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
}

.backup-progress-label {
  color: var(--qms-text-secondary);
  font-size: 13px;
}

.backup-record-id {
  color: var(--qms-text-primary);
  font-weight: 600;
}

.backup-file-path {
  font-size: 12.5px;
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
</style>
