<template>
  <el-dialog
    v-model="backupStore.showProgressDialog"
    :title="backupDialogTitle"
    width="var(--qms-dialog-width-lg)"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    :show-close="false"
    center
  >
    <div class="backup-progress-content">
      <!-- 进度条 -->
      <el-progress
        class="qms-tabular"
        :percentage="backupStore.progress?.progress || 0"
        :status="getProgressStatus()"
        :stroke-width="20"
      />

      <!-- 当前步骤 -->
      <div v-if="backupStore.progress?.current_step || backupStore.isRunning" class="progress-step">
        <span
          v-if="backupStore.isRunning"
          class="progress-live-dot qms-live-dot"
          aria-hidden="true"
        />
        <el-icon v-if="backupStore.isRunning" class="is-loading" aria-hidden="true">
          <Loading />
        </el-icon>
        <span
          v-if="backupStore.progress?.current_step"
          :key="backupStore.progress.current_step"
          class="progress-step__text"
        >
          {{ backupStore.progress.current_step }}
        </span>
      </div>

      <!-- 表处理进度 -->
      <div v-if="backupStore.progress?.total_tables" class="progress-tables qms-tabular">
        <span
          >已处理：{{ backupStore.progress.processed_tables || 0 }} /
          {{ backupStore.progress.total_tables }} 个表</span
        >
      </div>

      <!-- 时间信息 -->
      <div v-if="backupStore.progress?.elapsed_ms !== undefined" class="progress-time">
        <div class="time-item">
          <span class="label">已耗时：</span>
          <span class="value qms-tabular">{{
            formatProgressDuration(backupStore.progress.elapsed_ms)
          }}</span>
        </div>
        <div v-if="backupStore.progress.estimated_ms" class="time-item">
          <span class="label">预计剩余：</span>
          <span class="value qms-tabular">{{
            formatProgressDuration(
              backupStore.progress.estimated_ms - backupStore.progress.elapsed_ms,
            )
          }}</span>
        </div>
      </div>

      <!-- 错误重试提示 -->
      <el-alert
        v-if="backupStore.errorRetryCount > 0 || backupStore.progressQueryError"
        :title="
          backupStore.progressQueryError ||
          `查询进度失败，正在重试 (${backupStore.errorRetryCount}/3)…`
        "
        type="warning"
        :closable="false"
        class="progress-alert qms-tabular"
      />
      <el-alert
        v-if="restartStatusMessage"
        :title="restartStatusMessage"
        :type="backupStore.restartError ? 'warning' : 'info'"
        :closable="false"
        show-icon
        class="progress-alert"
      />
    </div>
    <template v-if="showDialogFooter" #footer>
      <div class="progress-dialog-footer">
        <template v-if="showBackupErrorFooter">
          <el-button @click="backupStore.closeProgressDialog">关闭</el-button>
          <el-button
            type="primary"
            :loading="backupStore.isPolling"
            @click="backupStore.retryProgressPolling"
          >
            重新查询
          </el-button>
        </template>
        <template v-else>
          <el-button
            v-if="backupStore.progress?.status === 'unknown'"
            :loading="backupStore.isPolling"
            @click="backupStore.retryProgressPolling"
          >
            重新查询
          </el-button>
          <el-button
            v-else-if="backupStore.restartPhase === 'ready'"
            type="primary"
            @click="loginAfterRestore"
          >
            重新登录
          </el-button>
          <template v-else-if="backupStore.restartRequired">
            <el-button
              v-if="!restartingService"
              :loading="backupStore.restartPhase === 'checking'"
              @click="backupStore.checkRestartStatus"
            >
              检查服务状态
            </el-button>
            <el-button
              v-if="backupStore.canRestart || restartingService"
              class="restart-service-btn"
              type="primary"
              :loading="restartingService"
              :disabled="!backupStore.canRestart"
              @click="backupStore.requestRestart"
            >
              {{ restartingService ? '正在重启服务…' : '重启服务' }}
            </el-button>
          </template>
          <el-button v-else-if="backupStore.progress" @click="backupStore.closeProgressDialog">
            关闭
          </el-button>
        </template>
      </div>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed, onUnmounted } from 'vue'
import { useRouter } from 'vue-router'
import { Loading } from '@element-plus/icons-vue'
import { useAuthStore } from '@/stores/auth'
import { useBackupStore } from '@/stores/backup'
import { formatDurationMs } from '@/utils/timeUtils'

const formatProgressDuration = (milliseconds: number): string => {
  if (!Number.isFinite(milliseconds) || milliseconds <= 0) return '0 ms'
  return formatDurationMs(milliseconds)
}

const router = useRouter()
const authStore = useAuthStore()
const backupStore = useBackupStore()

const backupDialogTitle = computed(() => {
  const action = backupStore.taskType === 'backup' ? '备份' : '数据库恢复'
  switch (backupStore.progress?.status) {
    case 'completed':
      return `${action}已完成`
    case 'failed':
      return `${action}失败`
    case 'unknown':
      return `${action}结果待确认`
    default:
      return `${action}进行中`
  }
})

const restartingService = computed(() =>
  ['requesting', 'waiting'].includes(backupStore.restartPhase),
)

const showBackupErrorFooter = computed(
  () =>
    backupStore.taskType === 'backup' &&
    !backupStore.isRunning &&
    Boolean(backupStore.progressQueryError),
)

const showDialogFooter = computed(
  () =>
    (backupStore.taskType === 'restore' && !backupStore.isRunning) || showBackupErrorFooter.value,
)

const restartStatusMessage = computed(() => {
  if (backupStore.restartError) return backupStore.restartError
  if (backupStore.restartPhase === 'requesting') return '正在请求重启服务…'
  if (backupStore.restartPhase === 'waiting') return '正在等待服务重新上线，请勿关闭或刷新本页。'
  if (backupStore.restartPhase === 'checking') return '正在检查服务状态，请勿关闭或刷新本页。'
  if (backupStore.restartPhase === 'ready') return '服务已重新上线，请重新登录。恢复结果见上方。'
  if (backupStore.restartRequired && !backupStore.restartSupported)
    return '当前运行方式不支持页面重启，请手动重启 QMediaSync 服务，再点击“检查服务状态”。'
  return ''
})

const loginAfterRestore = async () => {
  if (backupStore.restartPhase !== 'ready') return
  authStore.clearAuth()
  await router.replace('/login')
  backupStore.showProgressDialog = false
  backupStore.resetState()
}

const getProgressStatus = () => {
  if (!backupStore.progress?.status) return undefined
  switch (backupStore.progress.status) {
    case 'completed':
      return 'success'
    case 'failed':
    case 'timeout':
      return 'exception'
    case 'cancelled':
      return 'warning'
    default:
      return undefined
  }
}

onUnmounted(() => {
  if (backupStore.showProgressDialog) {
    backupStore.stopProgressPolling()
  }
})
</script>

<style scoped>
.backup-progress-content {
  padding: 20px 0;
}

.progress-step {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 20px;
  font-size: var(--qms-font-size-body, 14px);
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.progress-live-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--qms-status-running, var(--qms-brand));
  flex-shrink: 0;
}

.progress-step__text {
  animation: qms-fade-in var(--qms-duration-fast) var(--qms-ease-out) both;
}

.progress-tables {
  margin-top: 12px;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  text-align: center;
}

.progress-time {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-around;
  gap: 12px;
  margin-top: 16px;
  padding: 12px;
  background-color: var(--qms-bg-subtle, var(--el-fill-color-light));
  border-radius: var(--qms-radius-control);
}

.progress-time .time-item {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 4px;
}

.progress-time .label {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.progress-time .value {
  font-size: 16px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  color: var(--qms-brand, var(--el-color-primary));
}

.progress-alert {
  margin-top: 16px;
}

.progress-dialog-footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 8px;
}

.progress-dialog-footer :deep(.el-button + .el-button) {
  margin-left: 0;
}
</style>
