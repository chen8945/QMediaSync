<template>
  <div ref="pageContainerRef" class="upload-queue-container">
    <TransferQueueToolbar
      header-class="upload-queue-page-header"
      :is-mobile="isMobileView"
      :control-size="queueControlSize"
      :background-refreshing="backgroundRefreshing"
      :mutation-pending="isQueueMutationPending"
      :can-pause-all="canPauseAllTasks"
      :can-resume-all="canResumeAllTasks"
      v-model:status-filter="statusFilter"
      :status-options="uploadStatusOptions"
      :more-status-options="uploadMoreStatusOptions"
      stats-aria-label="上传队列任务统计"
      processing-label="上传中"
      :remaining-tasks="remainingTasks"
      :pending-tasks="queueStatusSnapshot.pending"
      :processing-tasks="queueStatusSnapshot.processing"
      @refresh="refreshQueue"
      @pause-all="pauseAllTasks"
      @resume-all="resumeAllTasks"
      @retry-failed="retryAllFailedTasks"
      @clear-pending="clearQueue"
      @clear-finished="clearSuccessAndFailedTasks"
      @status-change="handleStatusChange"
    >
      <template v-if="!mobileHeaderTarget" #header-actions>
        <el-tooltip
          content="查看 STRM 后处理结果（Webhook / 上传触发）"
          placement="bottom"
          :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
          popper-class="qms-contained-tooltip"
        >
          <el-button
            class="queue-neutral-btn"
            circle
            :icon="List"
            :size="isMobileView ? 'small' : 'default'"
            aria-label="查看 STRM 后处理结果"
            @click="openStrmResults()"
          />
        </el-tooltip>
      </template>
    </TransferQueueToolbar>

    <Teleport v-if="mobileHeaderTarget" :to="mobileHeaderTarget">
      <button
        type="button"
        class="qms-mobile-header-action qms-mobile-header-action--icon-only"
        aria-label="查看 STRM 后处理结果"
        @click="openStrmResults()"
      >
        <el-icon :size="15" aria-hidden="true">
          <List />
        </el-icon>
      </button>
    </Teleport>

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
        :row-key="(row: UploadTask) => String(row.id)"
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
            :description="statusFilter !== -1 ? '当前筛选状态下暂无上传任务' : '暂无上传任务'"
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
              v-if="scope.$index >= 0"
              :expanded="isRowExpanded(scope.row)"
              :label="getExpandButtonLabel(scope.row)"
              :controls="isRowExpanded(scope.row) ? getDetailRegionId(scope.row) : undefined"
              @toggle="toggleRowExpansion(scope.row)"
            />
          </template>
        </el-table-column>

        <el-table-column prop="speed" label="上传文件">
          <template #default="scope">
            <div v-if="scope.$index >= 0" class="mobile-task-summary">
              <div class="mobile-task-meta">
                <span class="mobile-task-meta-text">
                  <span class="mobile-task-id">#{{ scope.row.id }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span>{{ getUploadSourceName(scope.row.source) }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span class="task-source-type-accent">
                    {{ getTaskSourceTypeName(scope.row.source_type) }}
                  </span>
                </span>
                <el-tag size="small" :type="getUploadStatusTagType(scope.row.status)">
                  {{ getUploadStatusText(scope.row.status) }}
                </el-tag>
              </div>
              <div class="mobile-task-title-row">
                <span class="mobile-task-file-name">{{ getUploadTaskName(scope.row) }}</span>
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
              <div class="mobile-task-metrics qms-tabular">
                <span>{{ getUploadProgressSizeText(scope.row) }}</span>
                <span
                  v-if="scope.row.status === 1 && scope.row.upload_speed_bytes"
                  class="progress-speed"
                >
                  {{ formatByteRate(scope.row.upload_speed_bytes) }}
                </span>
                <span
                  v-else-if="getUploadIncrementalHint(scope.row)"
                  class="status-incremental-hint"
                  :class="`is-${getUploadStageResultTagType(scope.row)}`"
                >
                  {{ getUploadIncrementalHint(scope.row) }}
                </span>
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
        :row-key="(row: UploadTask) => String(row.id)"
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
            :description="statusFilter !== -1 ? '当前筛选状态下暂无上传任务' : '暂无上传任务'"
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
              :aria-label="`上传任务 ${scope.row.id} 详情`"
            >
              <QueueTaskDetails :groups="buildUploadTaskDetailGroups(scope.row)" :max-columns="4" />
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
                @mouseenter="showCellTooltip($event, getUploadTaskTooltipContent(scope.row))"
                @mouseleave="hideCellTooltip($event)"
                @focusin="showCellTooltip($event, getUploadTaskTooltipContent(scope.row))"
                @focusout="hideCellTooltip($event)"
              >
                <MiddleTruncateText
                  class="desktop-task-file-name"
                  :text="getUploadTaskName(scope.row)"
                />
                <span class="desktop-task-meta">
                  <span class="desktop-task-id">#{{ scope.row.id }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span>{{ getUploadSourceName(scope.row.source) }}</span>
                  <span class="task-meta-sep" aria-hidden="true">·</span>
                  <span class="task-source-type-accent">
                    {{ getTaskSourceTypeName(scope.row.source_type) }}
                  </span>
                </span>
              </div>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="status" label="状态" width="124">
          <template #default="scope">
            <div v-if="scope.$index >= 0" class="status-cell">
              <el-tag
                :type="getUploadStatusTagType(scope.row.status)"
                :class="{ 'has-detail-tooltip': Boolean(getUploadStatusTooltip(scope.row)) }"
                :tabindex="getUploadStatusTooltip(scope.row) ? 0 : undefined"
                @mouseenter="showCellTooltip($event, getUploadStatusTooltip(scope.row))"
                @mouseleave="hideCellTooltip($event)"
                @focusin="showCellTooltip($event, getUploadStatusTooltip(scope.row))"
                @focusout="hideCellTooltip($event)"
              >
                {{ getUploadStatusText(scope.row.status) }}
              </el-tag>
              <span
                v-if="getUploadIncrementalHint(scope.row)"
                class="status-incremental-hint"
                :class="`is-${getUploadStageResultTagType(scope.row)}`"
                tabindex="0"
                @mouseenter="showCellTooltip($event, getUploadHintTooltip(scope.row))"
                @mouseleave="hideCellTooltip($event)"
                @focusin="showCellTooltip($event, getUploadHintTooltip(scope.row))"
                @focusout="hideCellTooltip($event)"
              >
                {{ getUploadIncrementalHint(scope.row) }}
              </span>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="progress_percent" label="进度" width="180">
          <template #default="scope">
            <div v-if="scope.$index >= 0" class="progress-cell">
              <div
                class="queue-progress"
                role="progressbar"
                aria-label="上传进度"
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
                <span class="progress-percent qms-tabular">
                  {{ getUploadProgressPercent(scope.row) }}%
                </span>
              </div>
              <div
                v-if="
                  getUploadedSizeLabel(scope.row) !== '-' ||
                  (scope.row.status === 1 && scope.row.upload_speed_bytes)
                "
                class="progress-meta qms-tabular"
              >
                <span v-if="getUploadedSizeLabel(scope.row) !== '-'" class="progress-size">
                  {{ getUploadedSizeLabel(scope.row) }}
                </span>
                <span
                  v-if="scope.row.status === 1 && scope.row.upload_speed_bytes"
                  class="progress-speed"
                >
                  {{ formatByteRate(scope.row.upload_speed_bytes) }}
                </span>
              </div>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="上传位置" min-width="180">
          <template #default="scope">
            <div
              v-if="scope.$index >= 0 && getUploadQueueLocationSummary(scope.row)"
              class="desktop-location-summary qms-mono"
              tabindex="0"
              @mouseenter="
                showCellTooltip(
                  $event,
                  getUploadQueueLocationSummary(scope.row),
                  getUploadQueueLocationTooltipSections(scope.row),
                )
              "
              @mouseleave="hideCellTooltip($event)"
              @focusin="
                showCellTooltip(
                  $event,
                  getUploadQueueLocationSummary(scope.row),
                  getUploadQueueLocationTooltipSections(scope.row),
                )
              "
              @focusout="hideCellTooltip($event)"
            >
              <template v-if="hasUploadPathPair(scope.row)">
                <MiddleTruncateText
                  class="location-line location-source"
                  :text="getQueuePathDirectory(scope.row.local_full_path)"
                  mode="balanced"
                />
                <span class="location-line location-target location-target-row">
                  <span class="location-arrow" aria-hidden="true">→</span>
                  <MiddleTruncateText
                    class="location-path-text"
                    :text="getQueuePathDirectory(getUploadTargetPath(scope.row))"
                    mode="balanced"
                  />
                </span>
              </template>
              <span
                v-else-if="scope.row.source_type !== 'local' || scope.row.remote_full_path"
                class="location-line location-target location-target-row"
              >
                <span class="location-arrow" aria-hidden="true">→</span>
                <MiddleTruncateText
                  class="location-path-text"
                  :text="getQueuePathDirectory(getUploadTargetPath(scope.row))"
                  mode="balanced"
                />
              </span>
              <MiddleTruncateText
                v-else
                class="location-line location-source"
                :text="getQueuePathDirectory(scope.row.local_full_path)"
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
    <StrmResultsDialog
      v-if="strmResultsMounted"
      v-model="strmResultsVisible"
      :upload-task-id="strmResultsUploadTaskId"
    />
  </div>
</template>

<script setup lang="ts">
import { defineAsyncComponent, onDeactivated, ref, useTemplateRef } from 'vue'
import type { TableInstance } from 'element-plus'
import { List } from '@element-plus/icons-vue'
import MiddleTruncateText from '@/components/common/MiddleTruncateText.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import VirtualCellTooltip from '@/components/common/VirtualCellTooltip.vue'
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
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { useTransferQueuePage } from '@/composables/useTransferQueuePage'
import { getTaskSourceTypeName, getUploadSourceName } from '@/utils/taskSourceUtils'
import { formatDateTime, formatRelativeTime } from '@/utils/timeUtils'
import {
  buildUploadTaskDetailGroups,
  getQueuePathDirectory,
  getQueueRemotePathSummary,
  getUploadIncrementalHint,
  getUploadStageResultTagType,
  getUploadStageSummaryLabel,
  getUploadStatusTagType,
  getUploadStatusText,
  getUploadQueueLocationSummary,
  getUploadQueueLocationTooltipSections,
  getUploadTransportDetailSummary,
} from '@/utils/queueTaskDetailUtils'
import {
  applyUploadQueuePatch,
  formatByteRate,
  getUploadedSizeLabel,
  getUploadProgressPercent,
  type UploadQueuePatch,
} from '@/utils/uploadQueueDisplayUtils'

const FIXED_TOOLTIP_POPPER_OPTIONS = { strategy: 'fixed' as const }

const StrmResultsDialog = defineAsyncComponent(
  () => import('@/components/sync/StrmResultsDialog.vue'),
)

const uploadStatusOptions: ReadonlyArray<QueueStatusOption> = [
  { label: '全部', value: -1 },
  { label: '等待', value: 0 },
  { label: '上传中', value: 1 },
  { label: '已完成', value: 2 },
  { label: '失败', value: 3 },
]

const uploadMoreStatusOptions: ReadonlyArray<QueueStatusOption> = [
  { label: '已取消', value: 4 },
  { label: '待后处理', value: 5 },
  { label: '后处理中', value: 6 },
]

const UPLOAD_STATUS_QUERY_MAP: Readonly<Record<string, number>> = {
  all: -1,
  pending: 0,
  uploading: 1,
  processing: 1,
  completed: 2,
  failed: 3,
  cancelled: 4,
  post_pending: 5,
  post_processing: 6,
}

const relativeNowMs = useRelativeTimeNow()
const { mobileHeaderTarget } = useMobileHeaderAction()

const progressPatchFields = [
  'uploaded_bytes',
  'file_size',
  'progress_percent',
  'upload_speed_bytes',
  'upload_phase',
  'upload_result',
  'resume_state',
  'rapid_wait_attempts',
  'rapid_wait_until',
  'total_parts',
  'uploaded_parts',
  'source_cleanup_status',
  'source_cleanup_error',
  'source_deleted_at',
] as const

const uploadQueuePatchReasons = ['progress', 'phase_changed', 'source_cleanup_changed'] as const

const isUploadQueuePatch = (data: Record<string, unknown>): boolean => {
  if (!uploadQueuePatchReasons.includes(data.reason as (typeof uploadQueuePatchReasons)[number])) {
    return false
  }
  if (data.task_id === undefined && data.id === undefined) {
    return false
  }
  return progressPatchFields.some((field) => data[field] !== undefined)
}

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
  getScrollContainer: pageContainerRef,
  statusQueryMap: UPLOAD_STATUS_QUERY_MAP,
  // 上传队列例外：仅 progress / phase_changed / source_cleanup_changed 事件执行局部合并，其余原因回退权威快照刷新。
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
  shouldRefreshAfterInFlightPatch: (data) => data.reason === 'source_cleanup_changed',
})

const getUploadTaskName = (task: UploadTask): string => task.file_name || task.local_full_path

const getUploadProgressScale = (task: UploadTask): number => getUploadProgressPercent(task) / 100

const getUploadProgressSizeText = (task: UploadTask): string => {
  const sizeLabel = getUploadedSizeLabel(task)
  const percent = getUploadProgressPercent(task)
  return sizeLabel === '-' ? `${percent}%` : `${sizeLabel} (${percent}%)`
}

const getUploadStatusTooltip = (task: UploadTask): string =>
  task.error
    ? getUploadTransportDetailSummary(task) || task.error
    : getUploadTransportDetailSummary(task)

const getUploadHintTooltip = (task: UploadTask): string =>
  getUploadTransportDetailSummary(task) || getUploadStageSummaryLabel(task)

const hasUploadPathPair = (task: UploadTask): boolean => {
  if (task.source_type === 'emby_media' || task.source_type === 'jellyfin_media') {
    return false
  }
  if (task.source_type === 'local') {
    return Boolean(task.local_full_path && task.remote_full_path)
  }
  return Boolean(task.local_full_path)
}

const getUploadTargetPath = (task: UploadTask): string =>
  task.source_type === 'local'
    ? task.remote_full_path
    : getQueueRemotePathSummary(task.remote_full_path)

const getUploadTaskTooltipContent = (task: UploadTask): string =>
  [
    getUploadTaskName(task),
    `${getUploadSourceName(task.source)} · ${getTaskSourceTypeName(task.source_type)}`,
  ]
    .filter(Boolean)
    .join('\n')

const getQueueTimeTooltip = (task: UploadTask): string => {
  const lines: string[] = []
  if (task.start_time) lines.push(`开始：${formatDateTime(task.start_time)}`)
  if (task.end_time) lines.push(`结束：${formatDateTime(task.end_time)}`)
  return lines.join('\n')
}

const strmResultsMounted = ref(false)
const strmResultsVisible = ref(false)
const strmResultsUploadTaskId = ref<number | undefined>(undefined)

const openStrmResults = (uploadTaskId?: number) => {
  strmResultsMounted.value = true
  strmResultsUploadTaskId.value = uploadTaskId
  strmResultsVisible.value = true
}

onDeactivated(() => {
  strmResultsVisible.value = false
})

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
  padding: 12px 16px 14px;
  background: var(--qms-bg-grouped);
  animation: qms-fade-in 140ms var(--qms-ease-out) both;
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

.status-cell {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
  min-width: 0;
}

.status-cell .has-detail-tooltip {
  cursor: help;
}

.status-cell .status-incremental-hint {
  padding-left: 10.5px;
}

.status-incremental-hint {
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 11.5px;
  line-height: 1.3;
  color: var(--qms-text-secondary);
  cursor: help;
}

.status-incremental-hint.is-success {
  color: var(--qms-success);
}

.status-incremental-hint.is-warning {
  color: var(--qms-warning);
}

.status-incremental-hint.is-primary {
  color: var(--qms-brand);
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

.progress-percent {
  flex-shrink: 0;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.2;
  color: var(--qms-text-regular);
  font-weight: 500;
}

.queue-progress-track {
  width: 100%;
  min-width: 0;
  height: 5px;
  border-radius: var(--qms-radius-pill);
  background-color: var(--qms-bg-track);
  overflow: hidden;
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

@media (prefers-reduced-motion: reduce) {
  .queue-progress-fill {
    transition: none;
  }
}

.progress-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  justify-content: space-between;
  gap: 2px 8px;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.35;
  color: var(--qms-text-secondary);
  font-variant-numeric: tabular-nums;
}

.progress-size {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.progress-speed {
  flex-shrink: 0;
  white-space: nowrap;
  color: var(--qms-brand);
  font-weight: 600;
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

.mobile-task-id,
.desktop-task-id {
  color: var(--qms-text-secondary);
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
  font-weight: 600;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  color: var(--qms-text-primary);
}

.mobile-task-metrics {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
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
