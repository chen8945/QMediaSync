<script setup lang="ts">
import { computed } from 'vue'
import { DataAnalysis, WarningFilled } from '@element-plus/icons-vue'
import DashboardCard from './DashboardCard.vue'
import { useQueueStats } from '@/composables/useQueueStats'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { formatDateTime, formatRelativeTime } from '@/utils/timeUtils'

const DEFAULT_QPS_WARNING_THRESHOLD = 3

const { queueStats, queueStatsLoading } = useQueueStats()
const relativeNowMs = useRelativeTimeNow()
const isQpsHigh = computed(() => {
  const stats = queueStats.value
  if (!stats) return false
  const limit =
    typeof stats.qps_limit === 'number' && Number.isFinite(stats.qps_limit) && stats.qps_limit > 0
      ? stats.qps_limit
      : DEFAULT_QPS_WARNING_THRESHOLD
  return stats.qps_count >= limit
})
const responseTimeFormatter = new Intl.NumberFormat('zh-CN', {
  maximumFractionDigits: 2,
})
const formatResponseTimeMs = (value: number): string =>
  Number.isFinite(value) && value >= 0 ? responseTimeFormatter.format(value) : '0'

const lastThrottleTimeMs = computed<number | null>(() => {
  const raw = queueStats.value?.last_throttle_time
  if (typeof raw === 'number') {
    return Number.isFinite(raw) && raw > 0 ? raw : null
  }
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    if (/^\d+$/.test(trimmed)) {
      const parsed = Number(trimmed)
      return Number.isFinite(parsed) && parsed > 0 ? parsed : null
    }
  }
  return null
})

const showLastThrottleHint = computed(() =>
  Boolean(queueStats.value && !queueStats.value.is_throttled && lastThrottleTimeMs.value),
)
const lastThrottleRelativeText = computed(() =>
  lastThrottleTimeMs.value ? formatRelativeTime(lastThrottleTimeMs.value, relativeNowMs.value) : '',
)
const lastThrottleAbsoluteText = computed(() =>
  lastThrottleTimeMs.value ? formatDateTime(lastThrottleTimeMs.value) : '',
)
</script>

<template>
  <DashboardCard
    class="stats-card-main"
    title="115 接口监控"
    subtitle="请求频率与限流状态"
    :icon="DataAnalysis"
    :loading="queueStatsLoading && !queueStats"
  >
    <template #skeleton>
      <div class="stats-skeleton" aria-hidden="true">
        <el-skeleton animated :rows="3" />
      </div>
    </template>
    <template v-if="queueStats" #header-extra>
      <div
        class="status-badge"
        :class="queueStats.is_throttled ? 'status-warning' : 'status-success'"
      >
        <span class="status-dot qms-live-dot" aria-hidden="true" />
        <span>{{ queueStats.is_throttled ? '限流中' : '运行正常' }}</span>
      </div>
    </template>

    <div v-if="queueStats" class="stats-content">
      <Transition name="qms-fade">
        <div v-if="queueStats.is_throttled" class="throttle-warning">
          <span class="throttle-icon" aria-hidden="true">
            <el-icon><WarningFilled /></el-icon>
          </span>
          <div class="throttle-details">
            <div class="throttle-item">
              <span class="label">等待时间</span>
              <span class="value qms-tabular">{{ queueStats.throttle_wait_time }}</span>
            </div>
            <div class="throttle-item">
              <span class="label">已过时间</span>
              <span class="value qms-tabular">{{ queueStats.throttled_elapsed_time }}</span>
            </div>
            <div class="throttle-item">
              <span class="label">剩余时间</span>
              <span class="value qms-tabular">{{ queueStats.throttled_remaining_time }}</span>
            </div>
          </div>
        </div>
      </Transition>

      <el-tooltip
        v-if="showLastThrottleHint"
        :content="lastThrottleAbsoluteText"
        placement="top"
        popper-class="qms-contained-tooltip"
        :popper-options="{ strategy: 'fixed' }"
      >
        <div
          class="last-throttle-hint"
          tabindex="0"
          :aria-label="`上次限流：${lastThrottleAbsoluteText}`"
        >
          <span>上次限流：</span>
          <span class="last-throttle-value qms-tabular">{{ lastThrottleRelativeText }}</span>
        </div>
      </el-tooltip>

      <div class="qms-grouped-list rate-strip">
        <div class="rate-cell" :class="{ 'is-warning': isQpsHigh }">
          <div class="rate-value qms-tabular">{{ queueStats.qps_count }}</div>
          <div class="rate-label">
            每秒 QPS<span v-if="isQpsHigh" class="rate-warn-badge">偏高</span>
          </div>
        </div>
        <div class="rate-cell">
          <div class="rate-value qms-tabular">{{ queueStats.qpm_count }}</div>
          <div class="rate-label">每分 QPM</div>
        </div>
        <div class="rate-cell">
          <div class="rate-value qms-tabular">{{ queueStats.qph_count }}</div>
          <div class="rate-label">每时 QPH</div>
        </div>
      </div>

      <div class="highlight-grid">
        <div class="highlight-card highlight-teal">
          <div class="highlight-label">平均响应</div>
          <div class="highlight-value qms-tabular">
            {{ formatResponseTimeMs(queueStats.avg_response_time_ms)
            }}<span class="highlight-unit">ms</span>
          </div>
        </div>
        <div
          class="highlight-card"
          :class="queueStats.throttled_count > 0 ? 'highlight-danger' : 'highlight-neutral'"
        >
          <div class="highlight-label">触发限流</div>
          <div class="highlight-value qms-tabular">
            {{ queueStats.throttled_count }}<span class="highlight-unit">次</span>
          </div>
        </div>
      </div>
    </div>

    <div v-else-if="!queueStatsLoading" class="compact-empty-row">
      <span class="compact-empty-text">暂无接口统计数据</span>
    </div>
  </DashboardCard>
</template>

<style scoped>
.stats-card-main {
  min-height: 180px;
}

.stats-skeleton {
  padding: 6px 2px;
}

.compact-empty-row {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px 12px;
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
}

.status-badge {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 10px;
  border-radius: var(--qms-radius-pill, 999px);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
}

.status-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
  flex-shrink: 0;
}

.status-success {
  background: var(--qms-success-soft, var(--el-color-success-light-9));
  color: var(--qms-success, var(--el-color-success));
}

.status-warning {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
}

.stats-content {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.last-throttle-hint {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 12px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.last-throttle-value {
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.throttle-warning {
  display: flex;
  align-items: flex-start;
  gap: 12px;
  padding: 12px 14px;
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  border: 1px solid var(--qms-warning-border, var(--el-color-warning-light-7));
  border-radius: var(--qms-radius-inner, 12px);
}

.throttle-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: 18px;
  color: var(--qms-warning, var(--el-color-warning));
  flex-shrink: 0;
  margin-top: 2px;
}

.throttle-details {
  display: flex;
  flex-wrap: wrap;
  gap: 10px 16px;
  flex: 1;
  min-width: 0;
}

.throttle-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.throttle-item .label {
  font-size: var(--qms-font-size-micro, 11.5px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.throttle-item .value {
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.rate-strip {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.rate-cell {
  display: flex;
  flex-direction: column;
  justify-content: center;
  padding: 12px 6px;
  text-align: center;
  min-width: 0;
}

.rate-cell + .rate-cell {
  border-left: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

.rate-value {
  font-size: 20px;
  font-weight: 700;
  letter-spacing: -0.02em;
  line-height: 1.25;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.rate-label {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 2px 4px;
  margin-top: 4px;
  font-size: var(--qms-font-size-micro, 11.5px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.rate-cell.is-warning {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
}

.rate-cell.is-warning .rate-value {
  color: var(--qms-warning, var(--el-color-warning));
}

.rate-cell.is-warning .rate-label {
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.highlight-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.highlight-card {
  padding: 12px 14px;
  border-radius: var(--qms-radius-inner, 12px);
  text-align: center;
  min-width: 0;
}

.highlight-teal {
  background: var(--qms-teal-soft, var(--el-color-primary-light-9));
  color: var(--qms-teal, var(--el-color-primary));
}

.highlight-danger {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

.highlight-card.highlight-neutral {
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.rate-warn-badge {
  padding: 0 4px;
  border: 1px solid var(--qms-warning-border, var(--el-color-warning-light-7));
  border-radius: var(--qms-radius-xs, 4px);
  background: var(--qms-bg-surface, var(--el-bg-color));
  color: var(--qms-warning, var(--el-color-warning));
  font-size: 10.5px;
  font-weight: 600;
}

.highlight-label {
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
}

.highlight-value {
  margin-top: 4px;
  font-size: 19px;
  font-weight: 700;
  letter-spacing: -0.02em;
  line-height: 1.25;
}

.highlight-unit {
  margin-left: 3px;
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
}

.empty-state {
  padding: 28px 16px;
  text-align: center;
}

@media (max-width: 768px) {
  .stats-card-main {
    min-height: 0;
  }

  .stats-content {
    gap: 8px;
  }

  .rate-cell {
    padding: 8px 4px;
  }

  .rate-value {
    font-size: 16px;
  }

  .rate-label {
    margin-top: 2px;
  }

  .highlight-grid {
    gap: 8px;
  }

  .highlight-card {
    padding: 8px 10px;
  }

  .highlight-value {
    margin-top: 2px;
    font-size: 16px;
  }
}

@media (max-width: 360px) {
  .rate-cell {
    padding: 7px 4px;
  }

  .rate-value {
    font-size: 15px;
  }

  .highlight-card {
    padding: 7px 8px;
  }

  .highlight-value {
    font-size: 15px;
  }
}
</style>
