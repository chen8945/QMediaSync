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
import SettingSection from '@/components/common/SettingSection.vue'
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
  <SettingSection
    class="sync-management-section"
    title="同步状态"
    :description="`查看 ${productName} 条目同步状态或手动启动同步`"
  >
    <template #actions>
      <el-button
        type="primary"
        size="small"
        :icon="Refresh"
        :loading="starting"
        :disabled="disabled || isSyncRunning"
        @click="emit('start')"
      >
        {{ isSyncRunning ? '同步进行中…' : '启动全量同步' }}
      </el-button>
    </template>

    <div class="sync-management-body">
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
            <el-icon :size="18"><Refresh /></el-icon>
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
            <el-icon :size="18"><Timer /></el-icon>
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
            <el-icon :size="18"><Clock /></el-icon>
          </div>
          <div class="stat-content">
            <div class="stat-label">同步周期</div>
            <div class="stat-value qms-mono qms-tabular">{{ syncInfo.sync_cron }}</div>
          </div>
        </div>

        <div class="sync-stat-card">
          <div class="stat-icon items-icon" aria-hidden="true">
            <el-icon :size="18"><FolderOpened /></el-icon>
          </div>
          <div class="stat-content">
            <div class="stat-label">已同步 Item 数</div>
            <div class="stat-value highlight qms-tabular">{{ syncInfo.total_items || 0 }}</div>
          </div>
        </div>

        <div class="sync-stat-card">
          <div class="stat-icon time-icon" aria-hidden="true">
            <el-icon :size="18"><Calendar /></el-icon>
          </div>
          <div class="stat-content">
            <div class="stat-label">最近成功同步</div>
            <div class="stat-value">{{ formatSyncRelativeTime(syncInfo.last_sync_time) }}</div>
            <div class="stat-helper qms-tabular">{{ lastSuccessSyncHelper }}</div>
          </div>
        </div>

        <div class="sync-stat-card">
          <div class="stat-icon time-icon" aria-hidden="true">
            <el-icon :size="18"><Calendar /></el-icon>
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
            <el-icon :size="18"><Calendar /></el-icon>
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
            <el-icon :size="18"><FolderOpened /></el-icon>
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
            <el-icon :size="18"><WarningFilled /></el-icon>
          </div>
          <div class="stat-content">
            <div class="stat-label">最近错误</div>
            <div class="stat-value error-text">上次同步失败，请查看服务日志</div>
          </div>
        </div>
      </div>

      <div v-if="isSyncRunning" class="sync-progress">
        <div class="progress-indicator">
          <el-icon class="sync-progress-loading-icon" :size="18"><Loading /></el-icon>
          <span>{{ currentSyncModeLabel }}进行中，请稍候…</span>
        </div>
      </div>

      <div v-if="!syncInfo" class="sync-empty">
        <el-empty description="暂无同步数据，请点击上方按钮启动同步" :image-size="60" />
      </div>
    </div>
  </SettingSection>
</template>

<style scoped>
.sync-management-section {
  margin-bottom: 20px;
}

.sync-management-body {
  padding: 18px 20px;
}

.sync-info-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
}

.sync-status-error {
  margin-bottom: 14px;
}

.sync-stat-card {
  display: flex;
  align-items: center;
  width: 100%;
  min-width: 0;
  gap: 10px;
  padding: 12px 14px;
  background: var(--qms-bg-grouped);
  border-radius: var(--qms-radius-inner);
}

.stat-icon {
  width: 34px;
  height: 34px;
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
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  margin-bottom: 2px;
}

.stat-value {
  font-size: var(--qms-font-size-body, 14px);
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
  margin-top: 2px;
  font-size: var(--qms-font-size-micro, 11.5px);
  color: var(--qms-text-secondary);
  line-height: 1.4;
  overflow-wrap: anywhere;
}

.error-card {
  grid-column: 1 / -1;
  border: 1px solid var(--qms-danger-border);
  background: var(--qms-danger-soft);
}

.error-text {
  color: var(--qms-danger);
  font-size: var(--qms-font-size-sub, 13px);
}

.sync-progress {
  margin-top: 14px;
  padding: 12px 14px;
  background: var(--qms-brand-soft);
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-brand-border);
}

.progress-indicator {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--qms-brand);
  font-size: 13px;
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
  padding: 8px 0;
}

@media (max-width: 1024px) {
  .sync-info-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 768px) {
  .sync-management-body {
    padding: 12px 14px;
  }

  .sync-info-grid {
    gap: 8px;
  }

  .sync-stat-card {
    padding: 10px 12px;
    gap: 8px;
  }

  .stat-icon {
    width: 30px;
    height: 30px;
  }

  .stat-value {
    font-size: var(--qms-font-size-sub, 12.5px);
  }
}

@media (max-width: 360px) {
  .sync-info-grid {
    grid-template-columns: 1fr;
  }
}

@media (prefers-reduced-motion: reduce) {
  .sync-progress-loading-icon {
    animation: none;
  }
}
</style>
