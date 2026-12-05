<template>
  <div class="upload-queue-container">
    <TransferQueueToolbar
      header-class="upload-queue-page-header"
      :control-size="queueControlSize"
      :background-refreshing="backgroundRefreshing"
      :mutation-pending="isQueueMutationPending"
      :can-pause-all="canPauseAllTasks"
      :can-resume-all="canResumeAllTasks"
      v-model:status-filter="statusFilter"
      :status-options="uploadStatusOptions"
      stats-aria-label="上传队列任务统计"
      :remaining-tasks="remainingTasks"
      :pending-tasks="queueStatusSnapshot.pending"
      :processing-tasks="queueStatusSnapshot.processing"
      :cleanup-mobile-columns="2"
      @refresh="refreshQueue"
      @pause-all="pauseAllTasks"
      @resume-all="resumeAllTasks"
      @retry-failed="retryAllFailedTasks"
      @clear-pending="clearQueue"
      @clear-finished="clearSuccessAndFailedTasks"
      @status-change="handleStatusChange"
    >
      <template #extra-cleanup-actions>
        <el-button class="queue-neutral-btn" :size="queueControlSize" @click="openStrmResults()"
          >处理结果</el-button
        >
      </template>
    </TransferQueueToolbar>

    <section class="qms-card queue-table-shell">
      <el-table
        v-if="isMobileView"
        ref="mobileTableRef"
        :data="queueData"
        style="width: 100%"
        v-loading="initialLoading || queryLoading"
        :show-header="queueData.length > 0"
        empty-text="暂无上传任务"
        :row-key="(row: UploadTask) => String(row.id)"
        :expand-row-keys="pageState.expandedRowKeys"
        @expand-change="handleExpandChange"
        @row-click="handleQueueRowClick"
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
              :aria-label="`上传任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails :groups="buildUploadTaskDetailGroups(scope.row)" :max-columns="2" />
              <div class="queue-task-details-footer">
                <el-button
                  link
                  type="primary"
                  size="small"
                  @click.stop="openStrmResults(scope.row.id)"
                >
                  查看 STRM 处理结果
                </el-button>
              </div>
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

        <el-table-column prop="speed" label="上传文件">
          <template #default="scope">
            <div class="mobile-task-summary">
              <div class="mobile-task-meta">
                <span class="mobile-task-id"># {{ scope.row.id }}</span>
                <el-tag size="small" effect="plain">{{
                  getUploadSourceName(scope.row.source)
                }}</el-tag>
                <el-tag size="small" :type="getTaskSourceTypeTagType(scope.row.source_type)">
                  {{ getTaskSourceTypeName(scope.row.source_type) }}
                </el-tag>
                <el-tag size="small" :type="getUploadStatusTagType(scope.row.status)">
                  {{ getUploadStatusText(scope.row.status) }}
                </el-tag>
              </div>
              <div class="mobile-task-title-row">
                <span class="mobile-task-file-name">{{ getUploadTaskName(scope.row) }}</span>
              </div>
              <div class="mobile-task-metrics">
                <span>{{ getUploadedSizeLabel(scope.row) }}</span>
                <span> · {{ getUploadProgressPercent(scope.row) }}%</span>
                <span v-if="scope.row.status === 1 && scope.row.upload_speed_bytes">
                  · {{ formatByteRate(scope.row.upload_speed_bytes) }}
                </span>
              </div>
              <div
                class="queue-progress mobile-progress"
                role="progressbar"
                :aria-valuenow="getUploadProgressPercent(scope.row)"
                aria-valuemin="0"
                aria-valuemax="100"
              >
                <div class="queue-progress-track">
                  <div
                    class="queue-progress-fill"
                    :class="{
                      'is-done': scope.row.status === 2,
                      'is-failed': scope.row.status === 3,
                    }"
                    :style="{ transform: `scaleX(${getUploadProgressScale(scope.row)})` }"
                  />
                </div>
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
        v-loading="initialLoading || queryLoading"
        empty-text="暂无上传任务"
        :row-key="(row: UploadTask) => String(row.id)"
        :expand-row-keys="pageState.expandedRowKeys"
        @expand-change="handleExpandChange"
        @row-click="handleQueueRowClick"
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
              :aria-label="`上传任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails :groups="buildUploadTaskDetailGroups(scope.row)" :max-columns="5" />
              <div class="queue-task-details-footer">
                <el-button
                  link
                  type="primary"
                  size="small"
                  @click.stop="openStrmResults(scope.row.id)"
                >
                  查看 STRM 处理结果
                </el-button>
              </div>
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
              :expanded="isRowExpanded(scope.row)"
              :label="getExpandButtonLabel(scope.row)"
              :controls="isRowExpanded(scope.row) ? getDetailRegionId(scope.row) : undefined"
              @toggle="toggleRowExpansion(scope.row)"
            />
          </template>
        </el-table-column>
        <el-table-column label="任务" min-width="188">
          <template #default="scope">
            <div class="desktop-task-summary">
              <div
                class="desktop-task-summary-text"
                @mouseenter="showCellTooltip($event, getUploadTaskTooltipContent(scope.row))"
                @mouseleave="hideCellTooltip($event)"
              >
                <span class="desktop-task-file-name">{{ getUploadTaskName(scope.row) }}</span>
                <span class="desktop-task-meta">
                  <span class="desktop-task-id"># {{ scope.row.id }}</span> ·
                  <el-tag class="desktop-task-source" size="small" effect="plain">
                    {{ getUploadSourceName(scope.row.source) }}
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
                :type="getUploadStatusTagType(scope.row.status)"
                @mouseenter="showCellTooltip($event, scope.row.error)"
                @mouseleave="hideCellTooltip($event)"
              >
                <el-icon>
                  <WarningFilled />
                </el-icon>
                {{ getUploadStatusText(scope.row.status) }}
              </el-tag>
            </div>
            <div v-else>
              <el-tag :type="getUploadStatusTagType(scope.row.status)">
                {{ getUploadStatusText(scope.row.status) }}
              </el-tag>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="progress_percent" label="进度" width="140">
          <template #default="scope">
            <div class="progress-cell">
              <div
                class="queue-progress"
                role="progressbar"
                :aria-valuenow="getUploadProgressPercent(scope.row)"
                aria-valuemin="0"
                aria-valuemax="100"
              >
                <div class="queue-progress-track">
                  <div
                    class="queue-progress-fill"
                    :class="{
                      'is-done': scope.row.status === 2,
                      'is-failed': scope.row.status === 3,
                    }"
                    :style="{ transform: `scaleX(${getUploadProgressScale(scope.row)})` }"
                  />
                </div>
                <span class="queue-progress-text">{{ getUploadProgressPercent(scope.row) }}%</span>
              </div>
              <div class="progress-meta">
                <span>{{ getUploadedSizeLabel(scope.row) }}</span>
                <span v-if="scope.row.status === 1 && scope.row.upload_speed_bytes">
                  {{ formatByteRate(scope.row.upload_speed_bytes) }}
                </span>
              </div>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="upload_phase" label="结果" width="140">
          <template #default="scope">
            <div class="stage-result-cell">
              <el-tag
                v-if="shouldShowUploadStageSummary(scope.row)"
                :type="getUploadStageResultTagType(scope.row)"
                effect="light"
              >
                {{ getUploadStageSummaryLabel(scope.row) }}
              </el-tag>
              <el-text
                v-if="getUploadTransportDetailSummary(scope.row)"
                class="stage-detail-link"
                type="info"
                @mouseenter="showCellTooltip($event, getUploadTransportDetailSummary(scope.row))"
                @mouseleave="hideCellTooltip($event)"
                >详情</el-text
              >
            </div>
          </template>
        </el-table-column>
        <el-table-column label="上传位置" min-width="148">
          <template #default="scope">
            <span
              v-if="getUploadQueueLocationSummary(scope.row)"
              class="desktop-location-summary"
              @mouseenter="showCellTooltip($event, getUploadQueueLocationSummary(scope.row))"
              @mouseleave="hideCellTooltip($event)"
            >
              <template
                v-if="
                  scope.row.source_type !== 'local' &&
                  scope.row.local_full_path &&
                  scope.row.remote_full_path
                "
              >
                {{ scope.row.local_full_path }}<br />
                <span class="desktop-location-direction">上传至</span>
                {{ scope.row.remote_full_path }}
              </template>
              <template v-else>{{ getUploadQueueLocationSummary(scope.row) }}</template>
            </span>
          </template>
        </el-table-column>
        <el-table-column prop="start_time" label="时间" width="196">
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
    <StrmResultsDialog
      v-if="strmResultsMounted"
      v-model="strmResultsVisible"
      :upload-task-id="strmResultsUploadTaskId"
    />
  </div>
</template>

<script setup lang="ts">
import { defineAsyncComponent, ref, useTemplateRef } from 'vue'
import type { TableInstance } from 'element-plus'
import { WarningFilled } from '@element-plus/icons-vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import QueueTaskExpandButton from '@/components/queue/QueueTaskExpandButton.vue'
import QueueTaskDetails from '@/components/queue/QueueTaskDetails.vue'
import TransferQueueToolbar, {
  type QueueStatusOption,
} from '@/components/queue/TransferQueueToolbar.vue'
import {
  fetchUploadQueue,
  fetchUploadQueueStatus,
  clearPendingUploadQueue,
  clearCompletedUploadQueue,
  retryFailedUploadQueue,
  pauseUploadQueue,
  resumeUploadQueue,
  type UploadTask,
} from '@/api/uploadQueue'
import { useTransferQueuePage } from '@/composables/useTransferQueuePage'
import {
  getTaskSourceTypeName,
  getTaskSourceTypeTagType,
  getUploadSourceName,
} from '@/utils/taskSourceUtils'
import { formatDateTime } from '@/utils/timeUtils'
import {
  buildUploadTaskDetailGroups,
  getUploadStageResultTagType,
  getUploadStageSummaryLabel,
  getUploadStatusTagType,
  getUploadStatusText,
  getUploadQueueLocationSummary,
  getUploadTransportDetailSummary,
} from '@/utils/queueTaskDetailUtils'
import {
  applyUploadQueuePatch,
  formatByteRate,
  getUploadedSizeLabel,
  getUploadProgressPercent,
  type UploadQueuePatch,
} from '@/utils/uploadQueueDisplayUtils'

const StrmResultsDialog = defineAsyncComponent(
  () => import('@/components/sync/StrmResultsDialog.vue'),
)

const uploadStatusOptions: ReadonlyArray<QueueStatusOption> = [
  { label: '全部状态', value: -1 },
  { label: '等待上传', value: 0 },
  { label: '正在上传', value: 1 },
  { label: '上传完成', value: 2 },
  { label: '上传失败', value: 3 },
  { label: '已取消', value: 4 },
  { label: '等待完成处理', value: 5 },
  { label: '正在完成处理', value: 6 },
]

const progressPatchFields = [
  'uploaded_bytes',
  'file_size',
  'progress_percent',
  'upload_speed_bytes',
  'upload_phase',
  'upload_result',
  'resume_state',
  'rapid_wait_until',
  'total_parts',
  'uploaded_parts',
  'source_cleanup_status',
  'source_cleanup_error',
  'source_deleted_at',
] as const

const uploadQueuePatchReasons = ['progress', 'source_cleanup_changed'] as const

const isUploadQueuePatch = (data: Record<string, unknown>): boolean => {
  if (!uploadQueuePatchReasons.includes(data.reason as (typeof uploadQueuePatchReasons)[number])) {
    return false
  }
  if (data.task_id === undefined && data.id === undefined) {
    return false
  }
  return progressPatchFields.some((field) => data[field] !== undefined)
}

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
  handleExpandChange,
  removeQueueRowByTaskId,
  refreshQueue,
  runClearQueue,
  runMutation,
  handleSizeChange,
  handleCurrentChange,
  handleStatusChange,
} = useTransferQueuePage({
  pageKey: 'upload-queue',
  queueType: 'upload',
  taskLabel: '上传任务',
  fetchList: fetchUploadQueue,
  fetchStatus: fetchUploadQueueStatus,
  getActiveCount: (data) => data.uploading || 0,
  isTaskActive: (task) =>
    task.status === 0 || task.status === 1 || task.status === 5 || task.status === 6,
  listErrorFallback: '获取上传队列数据失败',
  statusErrorFallback: '获取上传队列状态失败',
  statusChangedEvent: 'upload_queue_status_changed',
  queueChangedEvent: 'upload_queue_changed',
  getActiveTable: (isMobile) => (isMobile ? mobileTableRef.value : desktopTableRef.value),
  // 上传队列例外：仅 progress / source_cleanup_changed 事件执行局部合并，其余原因回退权威快照刷新。
  onQueueChangedPatch: (data) => {
    if (!isUploadQueuePatch(data)) {
      return false
    }
    const patch = data as UploadQueuePatch
    const taskId = patch.task_id ?? patch.id
    if (!applyUploadQueuePatch(queueData.value, patch)) {
      return false
    }
    const row = queueData.value.find((item) => String(item.id) === String(taskId))
    if (row && statusFilter.value !== -1 && row.status !== statusFilter.value) {
      removeQueueRowByTaskId(taskId)
    }
    return true
  },
})

const getUploadTaskName = (task: UploadTask): string => task.file_name || task.local_full_path

const getUploadProgressScale = (task: UploadTask): number => getUploadProgressPercent(task) / 100

const shouldShowUploadStageSummary = (task: UploadTask): boolean =>
  Boolean(getUploadStageSummaryLabel(task))

const getUploadTaskTooltipContent = (task: UploadTask): string =>
  [
    getUploadTaskName(task),
    `${getUploadSourceName(task.source)} · ${getTaskSourceTypeName(task.source_type)}`,
  ]
    .filter(Boolean)
    .join('\n')

const strmResultsMounted = ref(false)
const strmResultsVisible = ref(false)
const strmResultsUploadTaskId = ref<number | undefined>(undefined)

const openStrmResults = (uploadTaskId?: number) => {
  strmResultsMounted.value = true
  strmResultsUploadTaskId.value = uploadTaskId
  strmResultsVisible.value = true
}

const clearQueue = async () =>
  runClearQueue({
    execute: () => clearPendingUploadQueue(http),
    confirm: { message: '只能清空等待上传的记录，是否继续？此操作不可恢复。' },
    successMessage: '队列已清空',
    requestErrorMessage: '清空队列失败',
  })

const clearSuccessAndFailedTasks = () =>
  runMutation({
    execute: () => clearCompletedUploadQueue(http),
    successMessage: '队列已清空',
    requestErrorMessage: '清空队列失败',
  })

const retryAllFailedTasks = () =>
  runMutation({
    execute: () => retryFailedUploadQueue(http),
    successMessage: '已开始重试所有失败任务',
    requestErrorMessage: '重试失败任务时出错',
  })

const pauseAllTasks = () =>
  runMutation({
    execute: () => pauseUploadQueue(http),
    successMessage: '已暂停所有任务',
    requestErrorMessage: '暂停所有任务失败',
  })

const resumeAllTasks = () =>
  runMutation({
    execute: () => resumeUploadQueue(http),
    successMessage: '已恢复所有任务',
    requestErrorMessage: '恢复所有任务失败',
  })
</script>

<style scoped>
.upload-queue-container {
  position: relative;
  width: 100%;
  padding: 0;
  box-sizing: border-box;
}

.upload-queue-container :deep(.upload-queue-page-header) {
  margin-bottom: 14px;
}

.queue-table-shell {
  overflow: hidden;
}

.queue-task-details-region {
  padding: 10px 16px 14px;
  background: var(--qms-bg-grouped);
}

.queue-task-details-footer {
  display: flex;
  justify-content: flex-end;
  margin-top: 8px;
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
  line-height: 1.45;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.desktop-task-meta {
  margin-top: 3px;
  font-size: 12px;
  color: var(--qms-text-secondary);
}

.desktop-task-source,
.desktop-task-source-type {
  vertical-align: baseline;
}

.desktop-location-summary {
  display: -webkit-box;
  overflow: hidden;
  white-space: pre-line;
  font-size: 12.5px;
  line-height: 1.45;
  color: var(--qms-text-regular);
  overflow-wrap: anywhere;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 3;
}

.desktop-location-direction {
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.queue-time-summary {
  min-width: 0;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  color: var(--qms-text-secondary);
}

.progress-cell {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}

.queue-progress {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
}

.queue-progress-track {
  flex: 1;
  min-width: 0;
  height: 6px;
  border-radius: var(--qms-radius-pill);
  background-color: var(--qms-bg-track);
  overflow: hidden;
}

.mobile-progress .queue-progress-track {
  height: 5px;
}

.queue-progress-fill {
  width: 100%;
  height: 100%;
  border-radius: inherit;
  background-color: var(--qms-brand);
  transform-origin: left center;
  transition: transform 0.2s ease;
}

.queue-progress-fill.is-done {
  background-color: var(--qms-status-running);
}

.queue-progress-fill.is-failed {
  background-color: var(--qms-danger);
}

.queue-progress-text {
  flex-shrink: 0;
  min-width: 36px;
  text-align: right;
  font-size: 12px;
  line-height: 1;
  color: var(--qms-text-regular);
  font-variant-numeric: tabular-nums;
}

@media (prefers-reduced-motion: reduce) {
  .queue-progress-fill {
    transition: none;
  }
}

.progress-meta {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
  line-height: 1.4;
  color: var(--qms-text-secondary);
  font-variant-numeric: tabular-nums;
}

.stage-result-cell {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 8px;
  min-width: 0;
}

.stage-detail-link {
  flex-shrink: 0;
  white-space: nowrap;
  cursor: help;
  font-size: 12px;
}

.mobile-task-summary {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}

.mobile-task-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.mobile-task-id,
.desktop-task-id {
  color: var(--qms-brand);
  font-family: var(--qms-font-mono);
  font-variant-numeric: tabular-nums;
}

.mobile-task-title-row {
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

.mobile-task-metrics {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px;
  color: var(--qms-text-secondary);
  font-variant-numeric: tabular-nums;
}

.mobile-progress {
  max-width: 100%;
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

:deep(.queue-table-desktop .el-table__row),
:deep(.queue-table-mobile .el-table__row) {
  cursor: pointer;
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
