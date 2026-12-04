<template>
  <div class="sync-task-detail-container">
    <section class="qms-card task-detail-card">
      <div class="task-detail-header">
        <PageHeader
          :title="`同步任务详情 #${taskId}`"
          actions-position="start"
          actions-layout="stacked"
          icon=""
          show-identity-on-mobile
        >
          <template #actions>
            <el-button type="primary" :icon="ArrowLeft" @click="goBack" size="small" link>
              返回同步记录
            </el-button>
          </template>
        </PageHeader>
      </div>

      <div class="task-content">
        <!-- 任务基本信息 -->
        <div class="task-info" v-loading="loading && !taskInfo">
          <h3>任务信息</h3>
          <div class="qms-detail-card task-info-card">
            <el-descriptions class="task-info-descriptions" :column="1">
              <el-descriptions-item label="任务 ID">
                <span class="qms-mono qms-tabular">#{{ taskId }}</span>
              </el-descriptions-item>
              <el-descriptions-item label="任务状态">
                <el-tag v-if="taskInfo" :type="getSyncTaskStatusTagType(taskInfo.status)">
                  {{ getSyncTaskStatusText(taskInfo.status) }}
                </el-tag>
                <span v-else>-</span>
              </el-descriptions-item>
              <el-descriptions-item label="子状态">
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
              <el-descriptions-item label="开始时间">
                <span class="qms-tabular">{{
                  taskInfo?.start_time ? formatDateTime(taskInfo.start_time) : '-'
                }}</span>
              </el-descriptions-item>
              <el-descriptions-item label="结束时间">
                <span class="qms-tabular">{{
                  taskInfo?.end_time ? formatDateTime(taskInfo.end_time) : '-'
                }}</span>
              </el-descriptions-item>
              <el-descriptions-item label="总文件数">
                <span class="qms-tabular">{{ taskInfo?.processed_files || 0 }}</span>
              </el-descriptions-item>
              <el-descriptions-item label="处理结果">
                <span v-if="resultLoading">正在加载…</span>
                <span v-else-if="resultErrorMessage"
                  >{{ resultErrorMessage }}
                  <el-button link @click="reloadResult">重试</el-button></span
                >
                <span v-else>{{ getSyncScanSummary(task?.scan_result) }}</span>
              </el-descriptions-item>
              <el-descriptions-item label="缺项清理">
                {{ getSyncCleanupText(task?.scan_result?.cleanup_status) }}
                <span v-if="task?.scan_result?.cleanup_reason">
                  ：{{ task.scan_result.cleanup_reason }}
                </span>
              </el-descriptions-item>
              <el-descriptions-item v-if="task?.fail_reason" label="失败原因">
                <div class="task-copyable-row">
                  <span class="task-error-text">{{ task.fail_reason }}</span>
                  <CopyTextButton :text="task.fail_reason" icon-only aria-label="复制失败原因" />
                </div>
              </el-descriptions-item>
              <el-descriptions-item v-if="task && task.status >= 2" label="失败范围">
                <SyncTaskFailures :sync-id="taskId" :status="task.status" />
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
              <el-descriptions-item label="媒体库刷新">
                <el-tag v-if="taskInfo" :type="embyRefreshDecision.type" effect="light">
                  {{ embyRefreshDecision.label }}
                </el-tag>
                <span v-else>-</span>
                <span v-if="taskInfo" class="emby-refresh-reason">
                  {{ embyRefreshDecision.reason }}
                </span>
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
              <el-descriptions-item label="文件记录更新">
                {{ getSyncLedgerStatusText(task?.ledger_status) }}
              </el-descriptions-item>
              <el-descriptions-item v-if="task?.ledger_error" label="文件记录更新原因">
                <div class="task-copyable-row">
                  <span class="ledger-error">{{ task.ledger_error }}</span>
                  <CopyTextButton
                    :text="task.ledger_error"
                    icon-only
                    aria-label="复制文件记录更新原因"
                  />
                </div>
              </el-descriptions-item>
              <el-descriptions-item label="总耗时">
                <span class="qms-tabular">{{
                  task ? getSyncTotalDuration(task.created_at, task.finish_at, task) : '-'
                }}</span>
              </el-descriptions-item>
            </el-descriptions>
          </div>
        </div>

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
        <div class="execution-timeline" v-if="taskInfo">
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
        </div>

        <!-- 同步日志 -->
        <div class="task-logs">
          <AppLogViewer v-if="logPath" :log-path="logPath" :is-real-time="!terminal" />
        </div>
      </div>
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
  overflow-wrap: anywhere;
  color: var(--qms-danger);
}

.task-copyable-row {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}

.sync-task-detail-container {
  width: 100%;
  max-width: none;
  display: flex;
  flex-direction: column;
  gap: 0;
  padding: 0;
}

.task-detail-card {
  width: 100%;
  max-width: none;
  margin: 0;
  overflow: hidden;
}

.task-detail-header {
  padding: 18px 22px 14px;
  border-bottom: 1px solid var(--qms-hairline);
}

.task-detail-card :deep(.qms-page-header) {
  margin-bottom: 0;
}

.task-content {
  padding: 20px 22px 22px;
}

.task-info {
  margin-bottom: 24px;
}

.task-info h3,
.execution-timeline h3 {
  margin: 0 0 12px 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
}

.task-info-card {
  background: var(--qms-bg-grouped);
}

.task-info-descriptions :deep(.el-descriptions__body) {
  background: transparent;
}

.task-info-descriptions :deep(.el-descriptions__table) {
  width: 100%;
}

.task-info-descriptions :deep(.el-descriptions__cell) {
  padding: 8px 10px;
  border-bottom: 1px solid var(--qms-hairline);
}

.task-info-descriptions :deep(tr:last-child .el-descriptions__cell) {
  border-bottom: 0;
}

.task-info-descriptions :deep(.el-descriptions__label) {
  width: 140px;
  color: var(--qms-text-secondary);
  font-weight: 500;
}

.task-info-descriptions :deep(.el-descriptions__content) {
  color: var(--qms-text-primary);
}

.execution-timeline {
  margin-bottom: 24px;
}

.task-stream-alert {
  margin-bottom: 20px;
}

.task-stream-alert__actions {
  margin-top: 8px;
}

.emby-refresh-reason {
  margin-left: 8px;
  color: var(--qms-text-secondary);
  font-size: 13px;
}

.horizontal-timeline {
  display: flex;
  align-items: flex-start;
  gap: 0;
  padding: 16px 0;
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
  color: var(--qms-bg-surface);
}

.timeline-step.current .step-icon {
  background-color: var(--qms-brand);
  border-color: var(--qms-brand);
  color: var(--qms-bg-surface);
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
  color: var(--qms-text-muted);
}

.step-time {
  font-size: 12px;
  color: var(--qms-text-secondary);
  margin-bottom: 2px;
  font-variant-numeric: tabular-nums;
}

.timeline-step:not(.completed):not(.current) .step-time {
  color: var(--qms-text-muted);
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
  .task-detail-header {
    padding: 14px 16px 12px;
  }

  .task-content {
    padding: 16px;
  }

  .horizontal-timeline {
    padding: 12px 0;
  }

  .timeline-step {
    min-width: 100px;
  }

  .step-content {
    max-width: 90px;
  }

  .step-title {
    font-size: 12px;
  }

  .step-time {
    font-size: 11px;
  }

  .step-duration {
    font-size: 11px;
  }

  .step-icon {
    width: 35px;
    height: 35px;
    margin-bottom: 8px;
  }

  .step-icon .el-icon {
    font-size: 18px;
  }

  .step-connector {
    top: 16px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .step-icon .el-icon.loading {
    animation: none;
  }
}
</style>
