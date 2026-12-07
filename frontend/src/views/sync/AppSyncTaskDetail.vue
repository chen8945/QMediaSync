<template>
  <div class="sync-task-detail-container">
    <PageHeader
      class="task-detail-page-header"
      :title="`同步任务详情 #${taskId}`"
      actions-position="start"
      actions-layout="stacked"
      show-identity-on-mobile
    >
      <template #actions>
        <el-button type="primary" :icon="ArrowLeft" @click="goBack" size="small" link>
          返回同步记录
        </el-button>
      </template>
    </PageHeader>

    <!-- 任务基本信息 -->
    <section class="qms-card task-section-card" v-loading="loading && !taskInfo">
      <h3>任务信息</h3>
      <el-descriptions
        class="task-info-descriptions"
        :column="detailColumns"
        direction="vertical"
        size="small"
      >
        <el-descriptions-item label="任务 ID">
          <span class="qms-mono qms-tabular">#{{ taskId }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="任务状态">
          <el-tag v-if="taskInfo" :type="getSyncTaskStatusTagType(taskInfo.status)">
            {{ getSyncTaskStatusText(taskInfo.status) }}
          </el-tag>
          <span v-else>-</span>
        </el-descriptions-item>
        <el-descriptions-item label="子状态" :span="isMobileView ? 2 : 1">
          <el-tag
            v-if="taskInfo && taskInfo.status === 1"
            type="primary"
            size="small"
            effect="light"
          >
            {{ getSyncTaskSubStatusText(taskInfo.sub_status) }}
          </el-tag>
          <span v-else>-</span>
        </el-descriptions-item>
        <el-descriptions-item label="开始时间" :span="isMobileView ? 2 : 1">
          <span class="qms-tabular">{{
            taskInfo?.start_time ? formatDateTime(taskInfo.start_time) : '-'
          }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="结束时间" :span="isMobileView ? 2 : 1">
          <span class="qms-tabular">{{
            taskInfo?.end_time ? formatDateTime(taskInfo.end_time) : '-'
          }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="总文件数">
          <span class="qms-tabular">{{ taskInfo?.processed_files || 0 }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="生成 STRM">
          <span class="qms-tabular">{{ taskInfo?.created_strm || 0 }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="下载元数据数">
          <span class="qms-tabular">{{ taskInfo?.downloaded_meta || 0 }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="上传元数据数">
          <span class="qms-tabular">{{ taskInfo?.uploaded_meta || 0 }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="生成耗时">
          <span class="qms-tabular">{{
            task
              ? getSyncGenerationDuration(
                  task.created_at,
                  task.finish_at,
                  task.generation_duration_ms,
                )
              : '-'
          }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="总耗时">
          <span class="qms-tabular">{{
            task ? getSyncTotalDuration(task.created_at, task.finish_at, task) : '-'
          }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="文件记录更新" :span="isMobileView ? 2 : 1">
          {{ getSyncLedgerStatusText(task?.ledger_status) }}
        </el-descriptions-item>
        <el-descriptions-item label="处理结果" :span="detailColumns">
          <span v-if="resultLoading">正在加载…</span>
          <span v-else-if="resultErrorMessage"
            >{{ resultErrorMessage }} <el-button link @click="reloadResult">重试</el-button></span
          >
          <span v-else>{{ getSyncScanSummary(task?.scan_result) }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="缺项清理" :span="detailColumns">
          {{ getSyncCleanupText(task?.scan_result?.cleanup_status) }}
          <span v-if="task?.scan_result?.cleanup_reason">
            ：{{ task.scan_result.cleanup_reason }}
          </span>
        </el-descriptions-item>
        <el-descriptions-item label="媒体库刷新" :span="detailColumns">
          <div v-if="taskInfo" class="emby-refresh-row">
            <el-tag :type="embyRefreshDecision.type" effect="light">
              {{ embyRefreshDecision.label }}
            </el-tag>
            <span class="emby-refresh-reason">
              {{ embyRefreshDecision.reason }}
            </span>
          </div>
          <span v-else>-</span>
        </el-descriptions-item>
        <el-descriptions-item v-if="task?.fail_reason" label="失败原因" :span="detailColumns">
          <template #label>
            <span class="task-detail-label">
              <span>失败原因</span>
              <CopyTextButton :text="task.fail_reason" icon-only aria-label="复制失败原因" />
            </span>
          </template>
          <span class="task-error-text">{{ task.fail_reason }}</span>
        </el-descriptions-item>
        <el-descriptions-item
          v-if="task && task.status >= 2"
          label="失败范围"
          :span="detailColumns"
        >
          <SyncTaskFailures :sync-id="taskId" :status="task.status" />
        </el-descriptions-item>
        <el-descriptions-item
          v-if="task?.ledger_error"
          label="文件记录更新原因"
          :span="detailColumns"
        >
          <template #label>
            <span class="task-detail-label">
              <span>文件记录更新原因</span>
              <CopyTextButton
                :text="task.ledger_error"
                icon-only
                aria-label="复制文件记录更新原因"
              />
            </span>
          </template>
          <span class="ledger-error">{{ task.ledger_error }}</span>
        </el-descriptions-item>
      </el-descriptions>
    </section>

    <el-alert
      v-if="unsupported"
      class="task-stream-alert"
      type="warning"
      title="当前浏览器不支持实时更新，任务状态会定期刷新"
      :closable="false"
      show-icon
    />
    <el-alert
      v-if="!unsupported && !terminal && connectionState === 'reconnecting'"
      class="task-stream-alert"
      type="warning"
      title="实时更新暂时断开，正在重新连接…"
      :closable="false"
      show-icon
    />
    <el-alert
      v-else-if="errorMessage"
      class="task-stream-alert"
      type="warning"
      :title="errorMessage"
      :closable="false"
      show-icon
    >
      <template v-if="!terminal" #default>
        <div class="task-stream-alert__actions">
          <el-button size="small" :loading="loading" @click="reconnect">重试</el-button>
        </div>
      </template>
    </el-alert>

    <!-- 执行时间线 -->
    <section class="qms-card task-section-card" v-if="taskInfo">
      <h3>执行时间线</h3>
      <div class="horizontal-timeline">
        <div
          v-for="(item, index) in getTimelineItems()"
          :key="index"
          class="timeline-step"
          :class="{ completed: item.completed, current: item.current }"
        >
          <div class="step-icon">
            <el-icon :class="{ loading: item.current && !item.completed }">
              <component :is="item.icon" />
            </el-icon>
          </div>
          <div class="step-content">
            <div class="step-title">{{ item.title }}</div>
            <div class="step-time" v-if="item.time && item.time !== '进行中…'">
              {{ item.time }}
            </div>
            <div class="step-time" v-else-if="item.time === '进行中…'">进行中…</div>
            <div class="step-duration" v-if="item.duration">耗时：{{ item.duration }}</div>
          </div>
          <div
            v-if="index < getTimelineItems().length - 1"
            class="step-connector"
            :class="{ active: item.completed }"
          ></div>
        </div>
      </div>
    </section>

    <!-- 同步日志 -->
    <section v-if="logPath" class="qms-card task-section-card task-logs-card">
      <AppLogViewer :log-path="logPath" :is-real-time="!terminal" />
    </section>
  </div>
</template>

<script setup lang="ts">
import {
  ArrowLeft,
  Clock,
  Loading,
  Document,
  Download,
  SuccessFilled,
} from '@element-plus/icons-vue'
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import AppLogViewer from '@/components/log/AppLogViewer.vue'
import SyncTaskFailures from '@/components/sync-task/SyncTaskFailures.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSyncTaskStream } from '@/composables/useSyncTaskStream'
import { navigateBackOrReplace } from '@/utils/navigation'
import { getEmbyRefreshDecision } from '@/utils/syncRefreshDecision'
import type { SyncTaskStatus } from '@/types/syncTaskStream'
import {
  getSyncTaskStatusTagType,
  getSyncTaskStatusText,
  getSyncTaskSubStatusText,
  getSyncScanSummary,
  getSyncCleanupText,
  getSyncLedgerStatusText,
  getSyncGenerationDuration,
  getSyncTotalDuration,
  formatSyncDuration,
} from '@/utils/syncTaskStatusUtils'
import { formatDateTime } from '@/utils/timeUtils'

// 任务详情数据结构
interface TaskInfo {
  id: number
  start_time: number
  end_time: number | null
  status: SyncTaskStatus
  sub_status: 0 | 1 | 2 // 0-待开始，1-正在处理网盘文件列表，2-正在处理本地文件列表
  processed_files: number
  created_strm: number
  downloaded_meta: number
  uploaded_meta: number
  // 时间线相关字段
  net_file_start_at: number | null
  net_file_finish_at: number | null
  local_file_start_at: number | null
  local_file_finish_at: number | null
}

const route = useRoute()
const router = useRouter()
const { isMobile: isMobileView } = useDeviceType()
const detailColumns = computed(() => (isMobileView.value ? 2 : 3))

// 获取任务 ID
const taskId = computed(() => Number(route.params.id))

const {
  task,
  loading,
  connectionState,
  terminal,
  unsupported,
  errorMessage,
  logPath,
  resultErrorMessage,
  resultLoading,
  reloadResult,
  reconnect,
} = useSyncTaskStream(taskId)
const taskInfo = computed<TaskInfo | null>(() => {
  if (!task.value) return null
  return {
    id: task.value.id,
    start_time: task.value.created_at,
    end_time: task.value.finish_at || null,
    status: task.value.status,
    sub_status: task.value.sub_status,
    processed_files: task.value.total,
    created_strm: task.value.new_strm,
    downloaded_meta: task.value.new_meta || 0,
    uploaded_meta: task.value.new_upload || 0,
    net_file_start_at: task.value.net_file_start_at || null,
    net_file_finish_at: task.value.net_file_finish_at || null,
    local_file_start_at: task.value.local_file_start_at || null,
    local_file_finish_at: task.value.local_file_finish_at || null,
  }
})

const embyRefreshDecision = computed(() =>
  getEmbyRefreshDecision({
    createdStrm: taskInfo.value?.created_strm || 0,
    downloadedMeta: taskInfo.value?.downloaded_meta || 0,
    status: taskInfo.value?.status,
  }),
)

// 返回上一页
const goBack = () => {
  void navigateBackOrReplace(router, { name: 'sync-records' })
}

// 获取时间线项目
const getTimelineItems = () => {
  if (!taskInfo.value) return []

  const items = []

  // 阶段 1：开始
  const startTime = taskInfo.value.start_time
  items.push({
    title: '开始任务',
    time: startTime ? formatDateTime(startTime) : '未开始',
    icon: Clock,
    duration: null, // 不计算时长
    completed: !!startTime,
    current:
      taskInfo.value.status === 1 &&
      taskInfo.value.sub_status === 0 &&
      !taskInfo.value.net_file_start_at,
  })

  // 阶段 2：处理网盘文件
  const netFileStartAt = taskInfo.value.net_file_start_at
  const netFileFinishAt = taskInfo.value.net_file_finish_at
  const netFileCompleted = netFileStartAt && netFileFinishAt
  const netFileCurrent = taskInfo.value.status === 1 && taskInfo.value.sub_status === 1

  let netFileDuration = null
  if (netFileCompleted) {
    netFileDuration = formatSyncDuration(
      netFileFinishAt! - netFileStartAt!,
      task.value?.net_file_duration_ms,
    )
  }

  items.push({
    title: netFileCompleted
      ? '已完成处理网盘文件'
      : netFileCurrent
        ? '正在处理网盘文件'
        : '处理网盘文件',
    time: netFileStartAt
      ? netFileFinishAt
        ? formatDateTime(netFileStartAt)
        : '进行中…'
      : '未开始',
    icon: netFileCurrent ? Loading : Document,
    duration: netFileDuration,
    completed: !!netFileCompleted,
    current: netFileCurrent,
  })

  // 阶段 3：处理本地文件
  const localFileStartAt = taskInfo.value.local_file_start_at
  const localFileFinishAt = taskInfo.value.local_file_finish_at
  const localFileCompleted = localFileStartAt && localFileFinishAt
  const localFileCurrent = taskInfo.value.status === 1 && taskInfo.value.sub_status === 2

  let localFileDuration = null
  if (localFileCompleted) {
    localFileDuration = formatSyncDuration(
      localFileFinishAt! - localFileStartAt!,
      task.value?.local_file_duration_ms,
    )
  }

  items.push({
    title: localFileCompleted
      ? '已完成处理本地文件'
      : localFileCurrent
        ? '正在处理本地文件'
        : '处理本地文件',
    time: localFileStartAt
      ? localFileFinishAt
        ? formatDateTime(localFileStartAt)
        : '进行中…'
      : '未开始',
    icon: localFileCurrent ? Loading : Download,
    duration: localFileDuration,
    completed: !!localFileCompleted,
    current: localFileCurrent,
  })

  // 阶段 4：生成结束
  const endTime = taskInfo.value.end_time
  items.push({
    title: endTime ? `任务状态：${getSyncTaskStatusText(taskInfo.value.status)}` : '生成结束',
    time: endTime ? formatDateTime(endTime) : '未完成',
    icon: SuccessFilled,
    duration: null, // 不计算时长
    completed: !!endTime,
    current: false,
  })

  return items
}
</script>

<style scoped>
.ledger-error,
.task-error-text {
  color: var(--qms-danger);
}

.task-detail-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  max-width: 100%;
}

.sync-task-detail-container {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 16px;
  padding: 0;
}

.sync-task-detail-container :deep(.task-detail-page-header) {
  margin-bottom: 0;
}

.task-section-card {
  width: 100%;
  padding: 20px 22px;
  box-sizing: border-box;
  overflow: hidden;
}

.task-section-card h3 {
  margin: 0 0 14px;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.task-info-descriptions :deep(.el-descriptions__body) {
  background: transparent;
}

.task-info-descriptions :deep(.el-descriptions__table) {
  width: 100%;
  table-layout: fixed;
  border-collapse: separate;
  border-spacing: 0;
}

.task-info-descriptions
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
  ) {
  padding: 6px 14px 2px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 400;
}

.task-info-descriptions
  :deep(
    .el-descriptions__body
      .el-descriptions__table
      tbody
      tr:not(:first-child)
      > .el-descriptions__label.el-descriptions__cell
  ) {
  padding-top: 10px;
  border-top: 1px solid var(--qms-hairline);
}

.task-info-descriptions
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
  ) {
  padding: 0 14px 10px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 500;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.task-info-descriptions
  :deep(
    .el-descriptions__body
      .el-descriptions__table
      tbody
      tr:last-child
      > .el-descriptions__content.el-descriptions__cell
  ) {
  padding-bottom: 2px;
}

.task-stream-alert {
  margin: 0;
}

.task-stream-alert__actions {
  margin-top: 8px;
}

.emby-refresh-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 8px;
  min-width: 0;
}

.emby-refresh-reason {
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 400;
  min-width: 0;
}

.horizontal-timeline {
  display: flex;
  align-items: flex-start;
  gap: 0;
  padding: 12px 0 4px;
  overflow-x: auto;
}

.timeline-step {
  display: flex;
  flex-direction: column;
  align-items: center;
  position: relative;
  min-width: 140px;
  flex-shrink: 0;
}

.timeline-step.completed .step-icon {
  background-color: var(--qms-success);
  border-color: var(--qms-success);
  color: var(--qms-on-success);
}

.timeline-step.current .step-icon {
  background-color: var(--qms-brand-solid, var(--qms-brand));
  border-color: var(--qms-brand-solid, var(--qms-brand));
  color: var(--qms-on-brand);
  box-shadow: 0 0 0 4px var(--qms-brand-border);
}

.timeline-step:not(.completed):not(.current) .step-icon {
  background-color: var(--qms-bg-grouped);
  border-color: var(--qms-border-default);
  color: var(--qms-text-muted);
}

.step-icon {
  width: 40px;
  height: 40px;
  border-radius: 50%;
  border: 2px solid;
  display: flex;
  align-items: center;
  justify-content: center;
  margin-bottom: 12px;
  transition:
    border-color 0.2s ease,
    background-color 0.2s ease,
    color 0.2s ease;
  z-index: 2;
  position: relative;
}

.step-icon .el-icon {
  font-size: 20px;
}

.step-icon .el-icon.loading {
  animation: rotate 2s linear infinite;
}

.step-content {
  text-align: center;
  max-width: 120px;
}

.step-title {
  font-size: 14px;
  font-weight: 600;
  color: var(--qms-text-primary);
  margin-bottom: 4px;
  line-height: 1.4;
  word-break: break-word;
}

.timeline-step:not(.completed):not(.current) .step-title {
  color: var(--qms-text-secondary);
}

.step-time {
  font-size: 12px;
  color: var(--qms-text-secondary);
  margin-bottom: 2px;
  font-variant-numeric: tabular-nums;
}

.step-duration {
  font-size: 12px;
  color: var(--qms-success);
  font-weight: 500;
  font-variant-numeric: tabular-nums;
}

.step-connector {
  position: absolute;
  top: 19px;
  left: 50%;
  right: -50%;
  height: 2px;
  background-color: var(--qms-border-default);
  z-index: 1;
}

.step-connector.active {
  background-color: var(--qms-success);
}

.timeline-step:last-child .step-connector {
  display: none;
}

@keyframes rotate {
  from {
    transform: rotate(0deg);
  }

  to {
    transform: rotate(360deg);
  }
}

/* 移动端适配 */
@media (max-width: 768px) {
  .sync-task-detail-container {
    gap: 12px;
  }

  .task-section-card {
    padding: 14px 16px;
  }

  .task-info-descriptions
    :deep(
      .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
    ) {
    padding: 6px 10px 2px 0;
  }

  .task-info-descriptions
    :deep(
      .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
    ) {
    padding: 0 10px 8px 0;
  }

  .horizontal-timeline {
    flex-direction: column;
    align-items: stretch;
    padding: 4px 0 0;
    overflow-x: visible;
  }

  .timeline-step {
    flex-direction: row;
    align-items: flex-start;
    min-width: 0;
    width: 100%;
    gap: 12px;
    padding-bottom: 16px;
  }

  .timeline-step:last-child {
    padding-bottom: 0;
  }

  .step-content {
    text-align: left;
    max-width: none;
    flex: 1 1 auto;
    min-width: 0;
    padding-top: 2px;
  }

  .step-title {
    font-size: var(--qms-font-size-sub, 12.5px);
  }

  .step-time {
    font-size: var(--qms-font-size-micro, 11.5px);
  }

  .step-duration {
    font-size: var(--qms-font-size-micro, 11.5px);
  }

  .step-icon {
    width: 32px;
    height: 32px;
    margin-bottom: 0;
    flex-shrink: 0;
  }

  .step-icon .el-icon {
    font-size: 16px;
  }

  .step-connector {
    top: 32px;
    bottom: 0;
    left: 15px;
    right: auto;
    width: 2px;
    height: auto;
  }
}

@media (max-width: 480px) {
  .task-section-card.task-logs-card {
    padding: 10px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .step-icon .el-icon.loading {
    animation: none;
  }
}
</style>
