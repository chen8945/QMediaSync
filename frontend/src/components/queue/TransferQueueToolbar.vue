<template>
  <PageHeader :class="headerClass">
    <template v-if="$slots['header-actions']" #actions>
      <slot name="header-actions" />
    </template>
  </PageHeader>

  <div class="queue-toolbar qms-card-sm">
    <div class="queue-toolbar-top">
      <div class="status-filter-bar">
        <el-segmented
          :model-value="primarySegmentedValue"
          :options="segmentedOptions"
          :size="controlSize"
          aria-label="按状态筛选"
          class="status-filter-segmented"
          @update:model-value="handleSegmentedUpdate"
          @change="handleSegmentedChange"
        />
        <el-dropdown
          v-if="moreStatusOptions.length > 0"
          trigger="click"
          @command="handleMoreStatusCommand"
        >
          <el-button
            class="more-status-trigger"
            :class="{ 'is-active': Boolean(activeMoreStatusOption) }"
            :size="controlSize"
            :aria-label="
              activeMoreStatusOption ? `更多状态：${activeMoreStatusOption.label}` : '更多状态'
            "
          >
            <span>{{ activeMoreStatusOption ? activeMoreStatusOption.label : '更多状态' }}</span>
            <el-icon class="el-icon--right more-status-caret" aria-hidden="true">
              <ArrowDown />
            </el-icon>
          </el-button>
          <template #dropdown>
            <el-dropdown-menu>
              <el-dropdown-item
                v-for="option in moreStatusOptions"
                :key="option.value"
                :command="option.value"
                :class="{ 'is-selected-status': option.value === statusFilter }"
              >
                {{ option.label }}
              </el-dropdown-item>
            </el-dropdown-menu>
          </template>
        </el-dropdown>
      </div>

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
import { ArrowDown, Refresh } from '@element-plus/icons-vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'

export interface QueueStatusOption {
  label: string
  value: number
}

const props = withDefaults(
  defineProps<{
    headerClass?: string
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
    moreStatusOptions: () => [],
    processingLabel: '处理中',
  },
)

const segmentedOptions = computed(() => [...props.statusOptions])

const activeMoreStatusOption = computed(
  () => props.moreStatusOptions.find((option) => option.value === props.statusFilter) ?? null,
)

const primarySegmentedValue = computed<number | undefined>(() =>
  activeMoreStatusOption.value ? undefined : props.statusFilter,
)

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

const handleSegmentedUpdate = (value: string | number | boolean) => {
  emit('update:statusFilter', Number(value))
}

const handleSegmentedChange = (value: string | number | boolean) => {
  emit('status-change', Number(value))
}

const handleMoreStatusCommand = (command: string | number | object) => {
  const status = Number(command)
  if (!Number.isFinite(status)) {
    return
  }
  emit('update:statusFilter', status)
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

.status-filter-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  flex: 1 1 auto;
  min-width: 0;
  max-width: 100%;
}

.status-filter-segmented {
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: thin;
}

.more-status-trigger.is-active {
  --el-button-bg-color: var(--qms-brand-soft);
  --el-button-border-color: var(--qms-brand-border);
  --el-button-text-color: var(--qms-brand);
  --el-button-hover-bg-color: var(--qms-brand-soft);
  --el-button-hover-border-color: var(--qms-brand);
  --el-button-hover-text-color: var(--qms-brand);
  font-weight: 600;
}

.more-status-caret {
  font-size: 12px;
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
  font-size: 12.5px;
  font-variant-numeric: tabular-nums;
}

.queue-stat-item {
  white-space: nowrap;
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

  .status-filter-bar {
    flex: 1 1 100%;
    width: 100%;
  }

  .queue-stats {
    padding: 4px 10px;
    font-size: 12px;
  }

  .queue-toolbar-actions {
    flex-direction: column;
    align-items: stretch;
    gap: 6px;
    padding-top: 8px;
  }

  .queue-control-actions {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    width: 100%;
    gap: 6px;
  }

  .queue-cleanup-actions {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    width: 100%;
    gap: 6px;
  }

  .queue-control-actions :deep(.el-button),
  .queue-cleanup-actions :deep(.el-button) {
    width: 100%;
    min-width: 0;
  }
}
</style>
