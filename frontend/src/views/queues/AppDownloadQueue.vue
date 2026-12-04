<template>
  <div class="download-queue-container">
    <TransferQueueToolbar
      header-class="download-queue-page-header"
      :control-size="queueControlSize"
      :background-refreshing="backgroundRefreshing"
      :mutation-pending="isQueueMutationPending"
      :can-pause-all="canPauseAllTasks"
      :can-resume-all="canResumeAllTasks"
      v-model:status-filter="statusFilter"
      :status-options="downloadStatusOptions"
      stats-aria-label="下载队列任务统计"
      :remaining-tasks="remainingTasks"
      :pending-tasks="queueStatusSnapshot.pending"
      :processing-tasks="queueStatusSnapshot.processing"
      @refresh="refreshQueue"
      @pause-all="pauseAllTasks"
      @resume-all="resumeAllTasks"
      @retry-failed="retryFailedTasks"
      @clear-pending="clearQueue"
      @clear-finished="clearSuccessAndFailedTasks"
      @status-change="handleStatusChange"
    />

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
        class="qms-table queue-table-mobile"
      >
        <!-- 隐藏 1px 展开载体列仅负责挂接 Element Plus 展开行，可见交互由紧邻的 QueueTaskExpandButton 承载，避免默认展开列占宽。 -->
        <el-table-column
          type="expand"
          width="1"
          class-name="queue-expand-carrier"
          label-class-name="queue-expand-carrier"
        >
          <template #default="scope">
            <section
              :id="getDetailRegionId(scope.row)"
              class="queue-task-details-region"
              role="region"
              :aria-label="`下载任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails
                :groups="buildDownloadTaskDetailGroups(scope.row)"
                :max-columns="2"
              />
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
              :expanded="isRowExpanded(scope.row)"
              :label="getExpandButtonLabel(scope.row)"
              :controls="isRowExpanded(scope.row) ? getDetailRegionId(scope.row) : undefined"
              @toggle="toggleRowExpansion(scope.row)"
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
        class="qms-table queue-table-desktop"
      >
        <!-- 隐藏 1px 展开载体列仅负责挂接 Element Plus 展开行，可见交互由紧邻的 QueueTaskExpandButton 承载，避免默认展开列占宽。 -->
        <el-table-column
          type="expand"
          width="1"
          class-name="queue-expand-carrier"
          label-class-name="queue-expand-carrier"
        >
          <template #default="scope">
            <section
              :id="getDetailRegionId(scope.row)"
              class="queue-task-details-region"
              role="region"
              :aria-label="`下载任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails
                :groups="buildDownloadTaskDetailGroups(scope.row)"
                :max-columns="5"
              />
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
              :expanded="isRowExpanded(scope.row)"
              :label="getExpandButtonLabel(scope.row)"
              :controls="isRowExpanded(scope.row) ? getDetailRegionId(scope.row) : undefined"
              @toggle="toggleRowExpansion(scope.row)"
            />
          </template>
        </el-table-column>
        <el-table-column label="任务" width="320">
          <template #default="scope">
            <div class="desktop-task-summary">
              <div
                class="desktop-task-summary-text"
                @mouseenter="showCellTooltip($event, getDownloadTaskTooltipContent(scope.row))"
                @mouseleave="hideCellTooltip($event)"
              >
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
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="status" label="状态" width="104">
          <template #default="scope">
            <div v-if="scope.row.error">
              <el-tag
                :type="getDownloadStatusTagType(scope.row.status)"
                @mouseenter="showCellTooltip($event, scope.row.error)"
                @mouseleave="hideCellTooltip($event)"
              >
                <el-icon>
                  <WarningFilled />
                </el-icon>
                {{ getDownloadStatusText(scope.row.status) }}
              </el-tag>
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
            <span
              v-if="getDownloadQueueLocationSummary(scope.row)"
              class="desktop-location-summary"
              @mouseenter="showCellTooltip($event, getDownloadQueueLocationSummary(scope.row))"
              @mouseleave="hideCellTooltip($event)"
            >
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

    <!-- 页面级单例虚拟触发 Tooltip，避免桌面队列每行挂载多个独立 Popper 实例。 -->
    <el-tooltip
      :visible="Boolean(activeCellTooltip)"
      :virtual-ref="activeCellTooltip?.trigger"
      virtual-triggering
      :persistent="false"
      :enterable="false"
      :content="activeCellTooltip?.content ?? ''"
      placement="top"
      popper-class="qms-contained-tooltip"
      :popper-options="{ strategy: 'fixed' }"
      append-to="body"
    />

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
import { useTemplateRef } from 'vue'
import type { TableInstance } from 'element-plus'
import { WarningFilled } from '@element-plus/icons-vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import QueueTaskExpandButton from '@/components/queue/QueueTaskExpandButton.vue'
import QueueTaskDetails from '@/components/queue/QueueTaskDetails.vue'
import TransferQueueToolbar, {
  type QueueStatusOption,
} from '@/components/queue/TransferQueueToolbar.vue'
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
import { useTransferQueuePage } from '@/composables/useTransferQueuePage'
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

const downloadStatusOptions: ReadonlyArray<QueueStatusOption> = [
  { label: '全部状态', value: -1 },
  { label: '等待下载', value: 0 },
  { label: '正在下载', value: 1 },
  { label: '下载完成', value: 2 },
  { label: '下载失败', value: 3 },
  { label: '已取消', value: 4 },
]

const mobileTableRef = useTemplateRef<TableInstance>('mobileTableRef')
const desktopTableRef = useTemplateRef<TableInstance>('desktopTableRef')

const {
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
  getDetailRegionId,
  isRowExpanded,
  getExpandButtonLabel,
  toggleRowExpansion,
  handleQueueRowClick,
  tableRowClassName,
  handleExpandChange,
  refreshQueue,
  runClearQueue,
  runMutation,
  handleSizeChange,
  handleCurrentChange,
  handleStatusChange,
} = useTransferQueuePage({
  pageKey: 'download-queue',
  queueType: 'download',
  taskLabel: '下载任务',
  fetchList: fetchDownloadQueue,
  fetchStatus: fetchDownloadQueueStatus,
  getActiveCount: (data) => data.downloading || 0,
  isTaskActive: (task) => task.status <= 1,
  listErrorFallback: '获取下载队列数据失败',
  statusErrorFallback: '获取下载队列状态失败',
  statusChangedEvent: 'download_queue_status_changed',
  queueChangedEvent: 'download_queue_changed',
  getActiveTable: (isMobile) => (isMobile ? mobileTableRef.value : desktopTableRef.value),
})

const getDownloadTaskName = (task: DownloadTask): string => task.file_name || task.remote_file_id

const getDownloadTaskTooltipContent = (task: DownloadTask): string =>
  [
    getDownloadTaskName(task),
    `${getDownloadSourceName(task.source)} · ${getTaskSourceTypeName(task.source_type)}`,
  ]
    .filter(Boolean)
    .join('\n')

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
    successMessage: '队列已清空',
    requestErrorMessage: '清空队列失败',
  })

const retryFailedTasks = () =>
  runMutation({
    execute: () => retryFailedDownloadQueue(http),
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

.desktop-task-summary-text {
  display: block;
  width: 100%;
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
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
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

/* 1px 载体列仅用于驱动 Element Plus 展开行，禁止删改或设 0px（0px 会回退默认列宽）。 */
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
