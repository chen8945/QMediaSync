<template>
  <div
    v-if="$route.name === 'login'"
    class="login-layout console-app login-shell"
    :data-theme="consoleTheme"
  >
    <router-view />
  </div>
  <div v-else class="console-layout">
    <ConsoleLayout />
  </div>

  <!-- 实时状态提示与目录操作入口：新旧布局阶段保持全局能力一致 -->
  <el-alert
    v-if="realtimeActive && !realtimeSupported"
    class="realtime-status-alert"
    title="当前浏览器不支持自动刷新，请手动刷新页面查看最新状态"
    type="warning"
    :closable="false"
    show-icon
  />
  <el-alert
    v-else-if="realtimeActive && realtimeConnectionState === 'reconnecting'"
    class="realtime-status-alert"
    title="实时更新暂时断开，正在重新连接…"
    type="warning"
    :closable="false"
    show-icon
  />
  <el-alert
    v-else-if="realtimeActive && realtimeConnectionState === 'disconnected'"
    class="realtime-status-alert"
    title="实时更新已断开，请刷新页面恢复"
    type="warning"
    :closable="false"
    show-icon
  />
  <DirectoryOperations />

  <!-- 全局备份/恢复进度弹窗 -->
  <el-dialog
    v-model="backupStore.showProgressDialog"
    :title="backupDialogTitle"
    width="600px"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    :show-close="false"
    center
  >
    <div class="backup-progress-content">
      <el-progress
        :percentage="backupStore.progress?.progress || 0"
        :status="getProgressStatus()"
        :stroke-width="20"
      />
      <div v-if="backupStore.progress?.current_step" class="progress-step">
        <el-icon v-if="backupStore.isRunning" class="is-loading"><Loading /></el-icon>
        <span>{{ backupStore.progress.current_step }}</span>
      </div>
      <div v-if="backupStore.progress?.total_tables" class="progress-tables">
        已处理：{{ backupStore.progress.processed_tables || 0 }} /
        {{ backupStore.progress.total_tables }} 个表
      </div>
      <div v-if="backupStore.progress?.elapsed_seconds !== undefined" class="progress-time">
        <div class="time-item">
          <span class="label">已耗时：</span>
          <span class="value">{{ formatDuration(backupStore.progress.elapsed_seconds) }}</span>
        </div>
        <div v-if="backupStore.progress.estimated_seconds" class="time-item">
          <span class="label">预计剩余：</span>
          <span class="value">
            {{
              formatDuration(
                backupStore.progress.estimated_seconds - backupStore.progress.elapsed_seconds,
              )
            }}
          </span>
        </div>
      </div>
      <el-alert
        v-if="backupStore.errorRetryCount > 0 || backupStore.progressQueryError"
        :title="
          backupStore.progressQueryError ||
          `查询进度失败，正在重试 (${backupStore.errorRetryCount}/${3})…`
        "
        type="warning"
        :closable="false"
        style="margin-top: 16px"
      />
      <el-alert
        v-if="restartStatusMessage"
        :title="restartStatusMessage"
        :type="backupStore.restartError ? 'warning' : 'info'"
        :closable="false"
        show-icon
        style="margin-top: 16px"
      />
    </div>
    <template v-if="backupStore.taskType === 'restore' && !backupStore.isRunning" #footer>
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
          v-if="backupStore.canRestart || restartingService"
          type="primary"
          :loading="restartingService"
          :disabled="!backupStore.canRestart"
          @click="backupStore.requestRestart"
        >
          {{ restartingService ? '正在重启服务' : '重启服务' }}
        </el-button>
        <el-button
          v-if="!restartingService"
          :loading="backupStore.restartPhase === 'checking'"
          @click="backupStore.checkRestartStatus"
        >
          检查服务状态
        </el-button>
      </template>
      <el-button v-else-if="backupStore.progress" @click="backupStore.closeProgressDialog">
        关闭
      </el-button>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import '@/assets/console.css'
import ConsoleLayout from '@/components/console/ConsoleLayout.vue'
import DirectoryOperations from '@/components/common/DirectoryOperations.vue'
import { Loading } from '@element-plus/icons-vue'
import { computed, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useBackupStore } from '@/stores/backup'
import {
  realtimeActive,
  realtimeConnectionState,
  realtimeSupported,
} from '@/composables/useRealtimeEvents'
import { formatDuration } from '@/utils/timeUtils'

const router = useRouter()
const authStore = useAuthStore()
const backupStore = useBackupStore()

const consoleTheme = ref<'dark' | 'light'>(
  typeof localStorage !== 'undefined' && localStorage.getItem('qms-console-theme') === 'light'
    ? 'light'
    : 'dark',
)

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
  backupStore.stopProgressPolling()
})
</script>

<style>
#app {
  height: 100vh;
  overflow: hidden;
}

.login-layout,
.console-layout {
  height: 100vh;
  overflow: hidden;
}

.login-shell {
  padding: 0;
  background: var(--c-bg) var(--c-bg-decor);
}

.console-overlay-alert {
  position: fixed;
  top: 10px;
  left: 50%;
  z-index: 3000;
  width: min(560px, calc(100vw - 32px));
  transform: translateX(-50%);
  border-radius: 10px;
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.2);
}

.backup-progress-content {
  padding: 20px 0;
}

.progress-step {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 20px;
  font-size: 14px;
  color: var(--c-muted, var(--el-text-color-regular));
}

.progress-tables {
  margin-top: 12px;
  font-size: 13px;
  text-align: center;
  color: var(--c-muted, var(--el-text-color-secondary));
}

.progress-time {
  display: flex;
  justify-content: space-around;
  margin-top: 16px;
  padding: 12px;
  background: rgba(127, 127, 127, 0.08);
  border-radius: 10px;
}

.progress-time .time-item {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 4px;
}

.progress-time .label {
  font-size: 12px;
  color: var(--c-subtle, var(--el-text-color-secondary));
}

.progress-time .value {
  font-size: 16px;
  font-weight: 600;
  color: var(--c-accent, var(--el-color-primary));
}
</style>
