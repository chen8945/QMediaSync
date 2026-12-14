<template>
  <PageHeader :class="headerClass">
    <template v-if="$slots['header-actions']" #actions>
      <slot name="header-actions" />
    </template>
  </PageHeader>

  <div class="queue-toolbar qms-card-sm">
    <div class="queue-toolbar-top">
      <StatusFilterBar
        :model-value="statusFilter"
        :options="statusOptions"
        :more-options="moreStatusOptions"
        :is-mobile="resolvedIsMobile"
        mobile-mode="select"
        :size="controlSize"
        aria-label="按状态筛选"
        more-label="更多状态"
        select-prefix="状态"
        class="queue-status-filter"
        @update:model-value="handleStatusFilterUpdate"
        @change="handleStatusFilterChange"
      />

      <div class="queue-stats qms-tabular" role="group" :aria-label="statsAriaLabel">
        <span class="queue-stat-item">
          剩余 <strong class="queue-stat-value is-remaining">{{ remainingTasks }}</strong>
        </span>
        <span class="queue-stat-sep" aria-hidden="true">·</span>
        <span class="queue-stat-item">
          排队 <strong class="queue-stat-value is-pending">{{ pendingTasks }}</strong>
        </span>
        <span class="queue-stat-sep" aria-hidden="true">·</span>
        <span class="queue-stat-item">
          <span
            v-if="processingTasks > 0"
            class="queue-processing-dot qms-live-dot"
            aria-hidden="true"
          />
          {{ processingLabel }}
          <strong class="queue-stat-value is-processing">{{ processingTasks }}</strong>
        </span>
      </div>
    </div>

    <div class="queue-toolbar-actions">
      <div class="queue-control-actions">
        <el-button
          class="queue-neutral-btn"
          size="small"
          :icon="Refresh"
          :loading="backgroundRefreshing"
          @click="emit('refresh')"
          >刷新</el-button
        >
        <el-button
          class="queue-neutral-btn"
          size="small"
          :disabled="mutationPending || !canPauseAll"
          @click="emit('pause-all')"
          >全部暂停</el-button
        >
        <el-button
          class="queue-neutral-btn"
          size="small"
          :disabled="mutationPending || !canResumeAll"
          @click="emit('resume-all')"
          >全部恢复</el-button
        >
        <InlineConfirmPopover
          title="确认重试所有失败任务？"
          description="失败任务将重新加入队列执行。"
          confirm-text="重试"
          confirm-type="warning"
          :disabled="mutationPending"
          @confirm="emit('retry-failed')"
        >
          <template #reference>
            <el-button class="queue-neutral-btn" size="small" :disabled="mutationPending"
              >重试失败</el-button
            >
          </template>
        </InlineConfirmPopover>
      </div>

      <div class="queue-cleanup-actions">
        <el-button
          class="queue-neutral-btn"
          size="small"
          :disabled="mutationPending"
          @click="emit('clear-pending')"
          >清空等待</el-button
        >
        <InlineConfirmPopover
          title="确认清空已完成和失败记录？"
          description="仅清理历史记录，不影响等待中和处理中的任务。"
          confirm-text="清空"
          confirm-type="danger"
          :disabled="mutationPending"
          @confirm="emit('clear-finished')"
        >
          <template #reference>
            <el-button class="qms-btn-tinted-danger" size="small" :disabled="mutationPending"
              >清空完成/失败</el-button
            >
          </template>
        </InlineConfirmPopover>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'

export interface QueueStatusOption {
  label: string
  value: number
}

const props = withDefaults(
  defineProps<{
    headerClass?: string
    isMobile?: boolean
    controlSize: 'small' | 'default'
    backgroundRefreshing: boolean
    mutationPending: boolean
    canPauseAll: boolean
    canResumeAll: boolean
    statusFilter: number
    statusOptions: ReadonlyArray<QueueStatusOption>
    moreStatusOptions?: ReadonlyArray<QueueStatusOption>
    statsAriaLabel: string
    processingLabel?: string
    remainingTasks: number
    pendingTasks: number
    processingTasks: number
  }>(),
  {
    headerClass: '',
    isMobile: undefined,
    moreStatusOptions: () => [],
    processingLabel: '处理中',
  },
)

const resolvedIsMobile = computed(() => props.isMobile ?? props.controlSize === 'small')

const emit = defineEmits<{
  refresh: []
  'pause-all': []
  'resume-all': []
  'retry-failed': []
  'clear-pending': []
  'clear-finished': []
  'update:statusFilter': [value: number]
  'status-change': [value: number]
}>()

const handleStatusFilterUpdate = (value: string | number) => {
  const status = Number(value)
  if (!Number.isFinite(status)) {
    return
  }
  emit('update:statusFilter', status)
}

const handleStatusFilterChange = (value: string | number) => {
  const status = Number(value)
  if (!Number.isFinite(status)) {
    return
  }
  emit('status-change', status)
}
</script>

<style scoped>
.queue-toolbar {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
  margin-bottom: 14px;
}

.queue-toolbar-top {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: center;
  gap: 10px 14px;
}

.queue-status-filter {
  flex: 1 1 auto;
  min-width: 0;
  max-width: 100%;
}

.queue-stats {
  flex-shrink: 0;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 12px;
  border-radius: var(--qms-radius-control);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-secondary);
  flex-wrap: wrap;
  font-size: var(--qms-font-size-caption, 12.5px);
  font-variant-numeric: tabular-nums;
}

.queue-stat-item {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  white-space: nowrap;
}

.queue-processing-dot {
  width: 6px;
  height: 6px;
  border-radius: var(--qms-radius-pill);
  background: var(--qms-brand);
  flex-shrink: 0;
}

.queue-stat-sep {
  color: var(--qms-text-muted);
}

.queue-stat-value {
  font-weight: 600;
}

.queue-stat-value.is-remaining {
  color: var(--qms-text-primary);
}

.queue-stat-value.is-pending {
  color: var(--qms-warning);
}

.queue-stat-value.is-processing {
  color: var(--qms-brand);
}

.queue-toolbar-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: center;
  gap: 8px 12px;
  padding-top: 10px;
  border-top: 1px solid var(--qms-hairline);
}

.queue-control-actions,
.queue-cleanup-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.queue-toolbar-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .queue-toolbar {
    gap: 8px;
    padding: 10px 12px;
  }

  .queue-toolbar-top {
    gap: 8px;
  }

  .queue-status-filter {
    flex: 1 1 100%;
    width: 100%;
  }

  .queue-stats {
    padding: 4px 10px;
  }

  .queue-toolbar-actions {
    justify-content: flex-start;
    gap: 6px;
    padding-top: 8px;
  }

  .queue-control-actions,
  .queue-cleanup-actions {
    display: contents;
  }
}
</style>
