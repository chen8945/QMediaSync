<script setup lang="ts">
import { computed } from 'vue'
import {
  Refresh,
  Timer,
  Clock,
  FolderOpened,
  Calendar,
  WarningFilled,
  Loading,
} from '@element-plus/icons-vue'
import type { MediaLibrarySyncInfo, MediaLibrarySyncMode } from '@/api/mediaLibrary'
import { formatMaybeUnixDateTime, formatRelativeTime } from '@/utils/timeUtils'

const props = defineProps<{
  productName: string
  syncInfo: MediaLibrarySyncInfo | null
  errorMessage?: string
  isSyncRunning: boolean
  starting: boolean
  disabled: boolean
}>()
const emit = defineEmits<{ start: [] }>()
const syncModeLabels = computed<Record<Exclude<MediaLibrarySyncMode, ''>, string>>(() => ({
  idle: '空闲',
  full: `全量同步 ${props.productName} 条目`,
  incremental: `增量同步 ${props.productName} 条目`,
  webhook: `Webhook 单条同步 ${props.productName} 条目`,
  refresh_library: `刷新 ${props.productName} 媒体库`,
}))
const currentSyncModeLabel = computed(
  () =>
    syncModeLabels.value[props.syncInfo?.sync_mode || 'idle'] ||
    (props.isSyncRunning ? '同步中' : '空闲'),
)
const lastSuccessSyncHelper = computed(() => {
  if (!props.syncInfo?.last_sync_time) return ''
  const mode = props.syncInfo.last_success_sync_mode
  return [
    formatSyncAbsoluteTime(props.syncInfo.last_sync_time),
    mode && mode !== 'idle' ? syncModeLabels.value[mode] : '',
  ]
    .filter(Boolean)
    .join(' · ')
})
const formatSyncRelativeTime = (timestamp: number | null | undefined) => {
  const formatted = formatRelativeTime(timestamp)
  return formatted === '-' ? '未同步' : formatted
}
const formatSyncAbsoluteTime = (timestamp: number | null | undefined) => {
  const formatted = formatMaybeUnixDateTime(timestamp)
  return formatted === '-' ? '' : formatted
}
</script>

<template>
  <el-card class="qms-card sync-management-card" shadow="never">
    <template #header>
      <div class="card-header-wrapper">
        <div class="card-header-icon sync-icon" aria-hidden="true">
          <el-icon :size="20"><Refresh /></el-icon>
        </div>
        <div class="card-header-content">
          <h3 class="card-title">同步状态</h3>
          <p class="card-subtitle">查看 {{ productName }} 条目同步状态或手动启动同步</p>
        </div>
        <div class="card-header-action">
          <el-button
            type="primary"
            @click="emit('start')"
            :loading="starting"
            :icon="Refresh"
            :disabled="disabled || isSyncRunning"
            size="default"
          >
            {{ isSyncRunning ? '同步进行中…' : '启动全量同步' }}
          </el-button>
        </div>
      </div>
    </template>

    <el-alert
      v-if="errorMessage"
      :title="`查询 ${productName} 同步状态失败`"
      :description="errorMessage"
      type="error"
      :closable="false"
      show-icon
      class="sync-status-error"
      role="alert"
    />

    <div v-if="syncInfo" class="sync-info-grid">
      <div class="sync-stat-card">
        <div class="stat-icon status-icon" aria-hidden="true">
          <el-icon :size="20"><Refresh /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">当前状态</div>
          <div class="stat-value" :class="{ 'is-enabled': isSyncRunning }">
            {{ currentSyncModeLabel }}
          </div>
          <div v-if="syncInfo.started_at" class="stat-helper qms-tabular">
            开始：{{ formatSyncAbsoluteTime(syncInfo.started_at) }}
          </div>
        </div>
      </div>

      <div class="sync-stat-card">
        <div class="stat-icon auto-sync-icon" aria-hidden="true">
          <el-icon :size="20"><Timer /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">自动同步</div>
          <div class="stat-value" :class="{ 'is-enabled': syncInfo.sync_enabled }">
            {{ syncInfo.sync_enabled ? '已启用' : '已禁用' }}
          </div>
        </div>
      </div>

      <div class="sync-stat-card">
        <div class="stat-icon cycle-icon" aria-hidden="true">
          <el-icon :size="20"><Clock /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">同步周期</div>
          <div class="stat-value qms-mono qms-tabular">{{ syncInfo.sync_cron }}</div>
        </div>
      </div>

      <div class="sync-stat-card">
        <div class="stat-icon items-icon" aria-hidden="true">
          <el-icon :size="20"><FolderOpened /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">已同步 Item 数</div>
          <div class="stat-value highlight qms-tabular">{{ syncInfo.total_items || 0 }}</div>
        </div>
      </div>

      <div class="sync-stat-card">
        <div class="stat-icon time-icon" aria-hidden="true">
          <el-icon :size="20"><Calendar /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">最近成功同步</div>
          <div class="stat-value">{{ formatSyncRelativeTime(syncInfo.last_sync_time) }}</div>
          <div class="stat-helper qms-tabular">{{ lastSuccessSyncHelper }}</div>
        </div>
      </div>

      <div class="sync-stat-card">
        <div class="stat-icon time-icon" aria-hidden="true">
          <el-icon :size="20"><Calendar /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">最近增量同步</div>
          <div class="stat-value">
            {{ formatSyncRelativeTime(syncInfo.last_incremental_sync_at) }}
          </div>
          <div class="stat-helper qms-tabular">
            {{ formatSyncAbsoluteTime(syncInfo.last_incremental_sync_at) }}
          </div>
        </div>
      </div>

      <div class="sync-stat-card">
        <div class="stat-icon time-icon" aria-hidden="true">
          <el-icon :size="20"><Calendar /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">最近全量同步</div>
          <div class="stat-value">{{ formatSyncRelativeTime(syncInfo.last_full_sync_at) }}</div>
          <div class="stat-helper qms-tabular">
            {{ formatSyncAbsoluteTime(syncInfo.last_full_sync_at) }}
          </div>
        </div>
      </div>

      <div class="sync-stat-card">
        <div class="stat-icon items-icon" aria-hidden="true">
          <el-icon :size="20"><FolderOpened /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">最近处理数量</div>
          <div class="stat-value highlight qms-tabular">
            {{ syncInfo.last_processed_count || 0 }}
          </div>
        </div>
      </div>

      <div v-if="syncInfo.last_error" class="sync-stat-card error-card">
        <div class="stat-icon error-icon" aria-hidden="true">
          <el-icon :size="20"><WarningFilled /></el-icon>
        </div>
        <div class="stat-content">
          <div class="stat-label">最近错误</div>
          <div class="stat-value error-text">上次同步失败，请查看服务日志</div>
        </div>
      </div>
    </div>

    <div v-if="isSyncRunning" class="sync-progress">
      <div class="progress-indicator">
        <el-icon class="sync-progress-loading-icon" :size="20"><Loading /></el-icon>
        <span>{{ currentSyncModeLabel }}进行中，请稍候…</span>
      </div>
    </div>

    <div v-if="!syncInfo" class="sync-empty">
      <el-empty description="暂无同步数据，请点击上方按钮启动同步" :image-size="80" />
    </div>
  </el-card>
</template>

<style scoped>
.sync-management-card {
  width: 100%;
  margin-right: 0;
  margin-bottom: 20px;
  overflow: hidden;
  border-radius: var(--qms-radius-card);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-surface);
  box-shadow: var(--qms-shadow-card);
}

.sync-management-card :deep(.el-card__header) {
  padding: 16px 20px;
  border-bottom: 1px solid var(--qms-hairline);
}

.sync-management-card :deep(.el-card__body) {
  background: var(--qms-bg-surface);
}

.card-header-wrapper {
  display: flex;
  align-items: center;
  gap: 14px;
}

.card-header-icon {
  width: 38px;
  height: 38px;
  border-radius: var(--qms-radius-control);
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.sync-icon {
  background: var(--qms-success-soft);
  color: var(--qms-success);
}

.card-header-content {
  flex: 1;
  min-width: 0;
}

.card-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
  line-height: 1.4;
}

.card-subtitle {
  margin: 2px 0 0;
  font-size: 12.5px;
  color: var(--qms-text-secondary);
}

.card-header-action {
  margin-left: auto;
}

.sync-info-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 14px;
}

.sync-status-error {
  margin-bottom: 16px;
}

.sync-stat-card {
  display: flex;
  align-items: center;
  width: 100%;
  min-width: 0;
  gap: 12px;
  padding: 14px 16px;
  background: var(--qms-bg-grouped);
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-border-subtle);
}

.stat-icon {
  width: 40px;
  height: 40px;
  border-radius: var(--qms-radius-control);
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.status-icon {
  background: var(--qms-success-soft);
  color: var(--qms-success);
}

.auto-sync-icon {
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.cycle-icon {
  background: var(--qms-accent-soft);
  color: var(--qms-accent);
}

.items-icon {
  background: var(--qms-teal-soft);
  color: var(--qms-teal);
}

.time-icon {
  background: var(--qms-warning-soft);
  color: var(--qms-warning);
}

.error-icon {
  background: var(--qms-danger-soft);
  color: var(--qms-danger);
}

.stat-content {
  flex: 1;
  min-width: 0;
}

.stat-label {
  font-size: 12px;
  color: var(--qms-text-secondary);
  margin-bottom: 3px;
}

.stat-value {
  font-size: 16px;
  font-weight: 600;
  color: var(--qms-text-primary);
  line-height: 1.35;
  overflow-wrap: anywhere;
}

.stat-value.is-enabled {
  color: var(--qms-success);
}

.stat-value.highlight {
  color: var(--qms-brand);
}

.stat-helper {
  margin-top: 3px;
  font-size: 12px;
  color: var(--qms-text-secondary);
  line-height: 1.4;
  overflow-wrap: anywhere;
}

.error-card {
  border-color: var(--qms-danger-border);
  background: var(--qms-danger-soft);
}

.error-text {
  color: var(--qms-danger);
  font-size: 13.5px;
}

.sync-progress {
  margin-top: 16px;
  padding: 14px 16px;
  background: var(--qms-brand-soft);
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-brand-border);
}

.progress-indicator {
  display: flex;
  align-items: center;
  gap: 10px;
  color: var(--qms-brand);
  font-size: 13.5px;
  font-weight: 500;
}

.sync-progress-loading-icon {
  animation: rotating 2s linear infinite;
}

@keyframes rotating {
  0% {
    transform: rotate(0deg);
  }

  100% {
    transform: rotate(360deg);
  }
}

.sync-empty {
  padding: 16px;
}

@media (max-width: 1200px) {
  .sync-info-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 768px) {
  .sync-management-card {
    border-radius: var(--qms-radius-inner);
  }

  .card-header-wrapper {
    flex-wrap: wrap;
  }

  .card-header-icon {
    width: 34px;
    height: 34px;
  }

  .card-title {
    font-size: 14.5px;
  }

  .card-subtitle {
    font-size: 12px;
  }

  .card-header-action {
    width: 100%;
    margin-top: 8px;
  }

  .card-header-action .el-button {
    width: 100%;
  }

  .sync-info-grid {
    grid-template-columns: 1fr;
    gap: 10px;
  }

  .sync-stat-card {
    padding: 12px 14px;
    gap: 10px;
  }

  .stat-icon {
    width: 36px;
    height: 36px;
  }

  .stat-value {
    font-size: 15px;
  }

  .sync-progress {
    padding: 12px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .sync-progress-loading-icon {
    animation: none;
  }
}
</style>
