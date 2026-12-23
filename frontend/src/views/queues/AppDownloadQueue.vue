<template>
  <div ref="pageContainerRef" class="download-queue-container">
    <TransferQueueToolbar
      header-class="download-queue-page-header"
      :is-mobile="isMobileView"
      :control-size="queueControlSize"
      :background-refreshing="backgroundRefreshing"
      :mutation-pending="isQueueMutationPending"
      :can-pause-all="canPauseAllTasks"
      :can-resume-all="canResumeAllTasks"
      v-model:status-filter="statusFilter"
      :status-options="downloadStatusOptions"
      stats-aria-label="下载队列任务统计"
      processing-label="下载中"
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

    <section
      class="qms-card queue-table-shell"
      :aria-busy="showInitialLoading || isQueryRefreshing || undefined"
    >
      <div v-if="isQueryRefreshing" class="qms-refresh-bar" aria-hidden="true" />
      <el-table
        v-if="isMobileView"
        ref="mobileTableRef"
        :data="queueData"
        style="width: 100%"
        v-loading="showInitialLoading"
        :inert="isQueryRefreshing || undefined"
        :show-header="queueData.length > 0"
        :row-key="(row: DownloadTask) => String(row.id)"
        :row-class-name="getQueueRowClassName"
        :expand-row-keys="pageState.expandedRowKeys"
        @expand-change="handleExpandChange"
        @row-click="handleQueueRowClick"
        flexible
        :class="['qms-table', 'queue-table-mobile', { 'qms-refresh-dimmed': isQueryRefreshing }]"
      >
        <template #empty>
          <el-empty
            :image-size="80"
            :description="statusFilter !== -1 ? '当前筛选状态下暂无下载任务' : '暂无下载任务'"
          >
            <el-button v-if="statusFilter !== -1" size="small" @click="handleStatusChange(-1)">
              查看全部
            </el-button>
          </el-empty>
        </template>
        <!-- 隐藏 1px 展开载体列仅负责挂接 Element Plus 展开行，可见交互由紧邻的 QueueTaskExpandButton 承载，避免默认展开列占宽。 -->
        <el-table-column
          type="expand"
          width="1"
          class-name="queue-expand-carrier"
          label-class-name="queue-expand-carrier"
        >
          <template #default="scope">
            <section
              v-if="scope.$index >= 0"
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
              v-if="scope.$index >= 0"
              :expanded="isRowExpanded(scope.row)"
              :label="getExpandButtonLabel(scope.row)"
              :controls="isRowExpanded(scope.row) ? getDetailRegionId(scope.row) : undefined"
              @toggle="toggleRowExpansion(scope.row)"
            />
          </template>
        </el-table-column>
        <el-table-column prop="speed" label="下载文件">
          <template #default="scope">
            <div v-if="scope.$index >= 0" class="mobile-task-summary">
              <div class="mobile-task-meta">
                <span class="mobile-task-meta-text">
                  <span class="mobile-task-id">#{{ scope.row.id }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span>{{ getDownloadSourceName(scope.row.source) }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span class="task-source-type-accent">
                    {{ getTaskSourceTypeName(scope.row.source_type) }}
                  </span>
                </span>
                <el-tag size="small" :type="getDownloadStatusTagType(scope.row.status)">
                  {{ getDownloadStatusText(scope.row.status) }}
                </el-tag>
              </div>
              <div class="mobile-task-title-row">
                <span class="mobile-task-file-name">{{ getDownloadTaskName(scope.row) }}</span>
              </div>
              <div class="mobile-task-metrics qms-tabular">
                文件大小：{{ formatFileSize(scope.row.file_size) }}
              </div>
              <div v-if="scope.row.error" class="mobile-task-error">
                {{ scope.row.error }}
              </div>
            </div>
          </template>
        </el-table-column>
      </el-table>
      <el-table
        v-else
        ref="desktopTableRef"
        :data="queueData"
        style="width: 100%"
        v-loading="showInitialLoading"
        :inert="isQueryRefreshing || undefined"
        :row-key="(row: DownloadTask) => String(row.id)"
        :row-class-name="getQueueRowClassName"
        :expand-row-keys="pageState.expandedRowKeys"
        @expand-change="handleExpandChange"
        @row-click="handleQueueRowClick"
        flexible
        :class="['qms-table', 'queue-table-desktop', { 'qms-refresh-dimmed': isQueryRefreshing }]"
      >
        <template #empty>
          <el-empty
            :image-size="80"
            :description="statusFilter !== -1 ? '当前筛选状态下暂无下载任务' : '暂无下载任务'"
          >
            <el-button v-if="statusFilter !== -1" size="small" @click="handleStatusChange(-1)">
              查看全部
            </el-button>
          </el-empty>
        </template>
        <!-- 隐藏 1px 展开载体列仅负责挂接 Element Plus 展开行，可见交互由紧邻的 QueueTaskExpandButton 承载，避免默认展开列占宽。 -->
        <el-table-column
          type="expand"
          width="1"
          class-name="queue-expand-carrier"
          label-class-name="queue-expand-carrier"
        >
          <template #default="scope">
            <section
              v-if="scope.$index >= 0"
              :id="getDetailRegionId(scope.row)"
              class="queue-task-details-region"
              role="region"
              :aria-label="`下载任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails
                :groups="buildDownloadTaskDetailGroups(scope.row)"
                :max-columns="4"
              />
            </section>
          </template>
        </el-table-column>
        <el-table-column
          width="40"
          align="center"
          class-name="queue-expand-column"
          label-class-name="queue-expand-column"
        >
          <template #default="scope">
            <QueueTaskExpandButton
              v-if="scope.$index >= 0"
              :expanded="isRowExpanded(scope.row)"
              :label="getExpandButtonLabel(scope.row)"
              :controls="isRowExpanded(scope.row) ? getDetailRegionId(scope.row) : undefined"
              @toggle="toggleRowExpansion(scope.row)"
            />
          </template>
        </el-table-column>
        <el-table-column label="任务" min-width="200">
          <template #default="scope">
            <div v-if="scope.$index >= 0" class="desktop-task-summary">
              <div
                class="desktop-task-summary-text"
                tabindex="0"
                @mouseenter="showCellTooltip($event, getDownloadTaskTooltipContent(scope.row))"
                @mouseleave="hideCellTooltip($event)"
                @focusin="showCellTooltip($event, getDownloadTaskTooltipContent(scope.row))"
                @focusout="hideCellTooltip($event)"
              >
                <MiddleTruncateText
                  class="desktop-task-file-name"
                  :text="getDownloadTaskName(scope.row)"
                />
                <span class="desktop-task-meta">
                  <span class="desktop-task-id">#{{ scope.row.id }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span>{{ getDownloadSourceName(scope.row.source) }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span class="task-source-type-accent">
                    {{ getTaskSourceTypeName(scope.row.source_type) }}
                  </span>
                </span>
              </div>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="status" label="状态" width="112">
          <template #default="scope">
            <template v-if="scope.$index >= 0">
              <el-tag
                v-if="scope.row.error"
                :type="getDownloadStatusTagType(scope.row.status)"
                class="has-detail-tooltip"
                tabindex="0"
                @mouseenter="showCellTooltip($event, `失败原因：${scope.row.error}`)"
                @mouseleave="hideCellTooltip($event)"
                @focusin="showCellTooltip($event, `失败原因：${scope.row.error}`)"
                @focusout="hideCellTooltip($event)"
              >
                {{ getDownloadStatusText(scope.row.status) }}
              </el-tag>
              <el-tag v-else :type="getDownloadStatusTagType(scope.row.status)">
                {{ getDownloadStatusText(scope.row.status) }}
              </el-tag>
            </template>
          </template>
        </el-table-column>
        <el-table-column prop="file_size" label="大小" width="104">
          <template #default="scope">
            <span v-if="scope.$index >= 0" class="qms-tabular">{{
              formatFileSize(scope.row.file_size)
            }}</span>
          </template>
        </el-table-column>
        <el-table-column label="下载位置" min-width="180">
          <template #default="scope">
            <div
              v-if="scope.$index >= 0 && getDownloadQueueLocationSummary(scope.row)"
              class="desktop-location-summary qms-mono"
              tabindex="0"
              @mouseenter="
                showCellTooltip(
                  $event,
                  getDownloadQueueLocationSummary(scope.row),
                  getDownloadQueueLocationTooltipSections(scope.row),
                )
              "
              @mouseleave="hideCellTooltip($event)"
              @focusin="
                showCellTooltip(
                  $event,
                  getDownloadQueueLocationSummary(scope.row),
                  getDownloadQueueLocationTooltipSections(scope.row),
                )
              "
              @focusout="hideCellTooltip($event)"
            >
              <template v-if="hasDownloadPathPair(scope.row)">
                <MiddleTruncateText
                  class="location-line location-source"
                  :text="
                    getQueuePathDirectory(getQueueRemotePathSummary(scope.row.remote_full_path))
                  "
                  mode="balanced"
                />
                <span class="location-line location-target location-target-row">
                  <span class="location-arrow" aria-hidden="true">→</span>
                  <MiddleTruncateText
                    class="location-path-text"
                    :text="getQueuePathDirectory(scope.row.local_full_path)"
                    mode="balanced"
                  />
                </span>
              </template>
              <span
                v-else-if="scope.row.local_full_path"
                class="location-line location-target location-target-row"
              >
                <span class="location-arrow" aria-hidden="true">→</span>
                <MiddleTruncateText
                  class="location-path-text"
                  :text="getQueuePathDirectory(scope.row.local_full_path)"
                  mode="balanced"
                />
              </span>
              <MiddleTruncateText
                v-else
                class="location-line location-source"
                :text="getQueuePathDirectory(getQueueRemotePathSummary(scope.row.remote_full_path))"
                mode="balanced"
              />
            </div>
          </template>
        </el-table-column>
        <el-table-column
          prop="start_time"
          label="时间"
          width="150"
          class-name="queue-time-column"
          label-class-name="queue-time-column"
        >
          <template #default="scope">
            <div
              v-if="scope.$index >= 0"
              class="queue-time-summary qms-tabular"
              tabindex="0"
              @mouseenter="showCellTooltip($event, getQueueTimeTooltip(scope.row))"
              @mouseleave="hideCellTooltip($event)"
              @focusin="showCellTooltip($event, getQueueTimeTooltip(scope.row))"
              @focusout="hideCellTooltip($event)"
            >
              <span v-if="scope.row.start_time" class="queue-time-primary">
                {{ formatRelativeTime(scope.row.start_time, relativeNowMs) }}
              </span>
              <span v-if="scope.row.end_time" class="queue-time-secondary">
                {{ formatRelativeTime(scope.row.end_time, relativeNowMs) }}
              </span>
              <span v-if="scope.row.retry_count > 0" class="queue-time-retry">
                重试 {{ scope.row.retry_count }} 次
              </span>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <!-- 页面级单例虚拟触发 Tooltip，避免桌面队列每行挂载多个独立 Popper 实例。 -->
    <VirtualCellTooltip
      :visible="Boolean(activeCellTooltip)"
      :virtual-ref="activeCellTooltip?.trigger"
      :content="activeCellTooltip?.content ?? ''"
    >
      <template v-if="activeCellTooltip?.sections?.length" #content>
        <div class="qms-tooltip-sections">
          <div
            v-for="section in activeCellTooltip.sections"
            :key="section.label"
            class="qms-tooltip-section"
          >
            <span class="qms-tooltip-section__label">{{ section.label }}</span>
            <span class="qms-tooltip-section__value qms-mono">{{ section.value }}</span>
          </div>
        </div>
      </template>
    </VirtualCellTooltip>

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
</template>

<script setup lang="ts">
import { useTemplateRef } from 'vue'
import type { TableInstance } from 'element-plus'
import MiddleTruncateText from '@/components/common/MiddleTruncateText.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import VirtualCellTooltip from '@/components/common/VirtualCellTooltip.vue'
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
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { useTransferQueuePage } from '@/composables/useTransferQueuePage'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { getDownloadSourceName, getTaskSourceTypeName } from '@/utils/taskSourceUtils'
import { formatDateTime, formatRelativeTime } from '@/utils/timeUtils'
import {
  buildDownloadTaskDetailGroups,
  getDownloadStatusTagType,
  getDownloadStatusText,
  getDownloadQueueLocationSummary,
  getDownloadQueueLocationTooltipSections,
  getQueuePathDirectory,
  getQueueRemotePathSummary,
} from '@/utils/queueTaskDetailUtils'

const downloadStatusOptions: ReadonlyArray<QueueStatusOption> = [
  { label: '全部', value: -1 },
  { label: '等待', value: 0 },
  { label: '下载中', value: 1 },
  { label: '已完成', value: 2 },
  { label: '失败', value: 3 },
  { label: '已取消', value: 4 },
]

const DOWNLOAD_STATUS_QUERY_MAP: Readonly<Record<string, number>> = {
  all: -1,
  pending: 0,
  downloading: 1,
  processing: 1,
  completed: 2,
  failed: 3,
  cancelled: 4,
}

const relativeNowMs = useRelativeTimeNow()

const pageContainerRef = useTemplateRef<HTMLElement>('pageContainerRef')
const mobileTableRef = useTemplateRef<TableInstance>('mobileTableRef')
const desktopTableRef = useTemplateRef<TableInstance>('desktopTableRef')

const {
  http,
  pageState,
  backgroundRefreshing,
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
  getDetailRegionId,
  isRowExpanded,
  getQueueRowClassName,
  getExpandButtonLabel,
  toggleRowExpansion,
  handleQueueRowClick,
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
  getScrollContainer: pageContainerRef,
  statusQueryMap: DOWNLOAD_STATUS_QUERY_MAP,
})

const getDownloadTaskName = (task: DownloadTask): string => task.file_name || task.remote_file_id

const hasDownloadPathPair = (task: DownloadTask): boolean =>
  task.source_type !== 'local' &&
  task.source_type !== 'emby_media' &&
  task.source_type !== 'jellyfin_media' &&
  Boolean(task.local_full_path)

const getDownloadTaskTooltipContent = (task: DownloadTask): string =>
  [
    getDownloadTaskName(task),
    `${getDownloadSourceName(task.source)} · ${getTaskSourceTypeName(task.source_type)}`,
  ]
    .filter(Boolean)
    .join('\n')

const getQueueTimeTooltip = (task: DownloadTask): string => {
  const lines: string[] = []
  if (task.start_time) lines.push(`开始：${formatDateTime(task.start_time)}`)
  if (task.end_time) lines.push(`结束：${formatDateTime(task.end_time)}`)
  return lines.join('\n')
}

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
  padding: 12px 16px 14px;
  background: var(--qms-bg-grouped);
  animation: qms-fade-in 140ms var(--qms-ease-out) both;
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
  display: flex;
  width: 100%;
  min-width: 0;
  font-weight: 600;
  color: var(--qms-text-primary);
  line-height: 1.4;
}

.desktop-task-meta,
.queue-time-summary span {
  display: block;
  overflow: hidden;
  line-height: 1.45;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.desktop-task-meta {
  margin-top: 3px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.task-meta-sep {
  margin: 0 4px;
  color: var(--qms-text-muted);
}

.task-source-type-accent {
  color: var(--qms-brand);
  font-weight: 500;
}

.has-detail-tooltip {
  cursor: help;
}

.desktop-location-summary {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.45;
}

.location-line {
  min-width: 0;
  max-width: 100%;
}

.location-source {
  color: var(--qms-text-secondary);
}

.location-target {
  color: var(--qms-text-primary);
}

.location-target-row {
  display: flex;
  align-items: baseline;
  gap: 4px;
  min-width: 0;
}

.location-path-text {
  flex: 1 1 auto;
  min-width: 0;
}

.location-arrow {
  flex: 0 0 auto;
  font-family: var(--qms-font-sans);
  color: var(--qms-text-muted);
}

.queue-time-summary {
  min-width: 0;
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  color: var(--qms-text-secondary);
}

.queue-time-primary {
  color: var(--qms-text-regular);
}

.queue-time-secondary {
  color: var(--qms-text-secondary);
}

.queue-time-retry {
  color: var(--qms-warning);
}

.mobile-task-summary {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}

.mobile-task-title-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.mobile-task-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.mobile-task-meta-text {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.mobile-task-file-name {
  flex: 1 1 0;
  min-width: 0;
  font-weight: 600;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  color: var(--qms-text-primary);
}

.mobile-task-id,
.desktop-task-id {
  color: var(--qms-text-secondary);
  font-family: var(--qms-font-mono);
  font-variant-numeric: tabular-nums;
}

.mobile-task-metrics {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  font-variant-numeric: tabular-nums;
}

.mobile-task-error {
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.4;
  color: var(--qms-danger);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
  overflow-wrap: anywhere;
  word-break: break-word;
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

:deep(.el-table__cell.queue-expand-column > .cell) {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  padding: 0;
}

:deep(.el-table__cell.queue-time-column > .cell) {
  padding: 0 8px;
}

:deep(.queue-table-desktop .el-table__row),
:deep(.queue-table-mobile .el-table__row) {
  cursor: pointer;
}

:deep(.queue-row--expanded > td.el-table__cell) {
  background-color: var(--qms-bg-grouped);
}

:deep(.el-table__expanded-cell) {
  padding: 0;
  background: var(--qms-bg-grouped);
}

/* 移动端适配 */
@media (max-width: 768px) {
  .queue-task-details-region {
    padding: 8px 10px 12px;
  }

  :deep(.el-table.qms-table td:not(.el-table__expanded-cell)) {
    padding: 6px 0;
  }
}
</style>
