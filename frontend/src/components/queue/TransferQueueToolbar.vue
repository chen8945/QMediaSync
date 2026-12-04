<template>
  <PageHeader :class="headerClass">
    <template #actions>
      <div class="header-actions">
        <div class="queue-control-actions">
          <el-button
            type="info"
            class="queue-neutral-btn"
            :size="controlSize"
            :loading="backgroundRefreshing"
            @click="emit('refresh')"
            >刷新</el-button
          >
          <el-button
            type="warning"
            class="queue-neutral-btn"
            :size="controlSize"
            :disabled="mutationPending || !canPauseAll"
            @click="emit('pause-all')"
            >全部暂停</el-button
          >
          <el-button
            type="success"
            class="queue-neutral-btn"
            :size="controlSize"
            :disabled="mutationPending || !canResumeAll"
            @click="emit('resume-all')"
            >全部恢复</el-button
          >
        </div>
        <div
          class="queue-cleanup-actions"
          :class="{ 'is-mobile-two-col': cleanupMobileColumns === 2 }"
        >
          <el-button
            class="queue-neutral-btn"
            :size="controlSize"
            :disabled="mutationPending"
            @click="emit('retry-failed')"
            >重试失败</el-button
          >
          <el-button
            class="queue-neutral-btn"
            :size="controlSize"
            :disabled="mutationPending"
            @click="emit('clear-pending')"
            >清空等待</el-button
          >
          <el-button
            type="danger"
            plain
            :size="controlSize"
            :disabled="mutationPending"
            @click="emit('clear-finished')"
            >清空完成/失败</el-button
          >
          <slot name="extra-cleanup-actions" />
        </div>
      </div>
    </template>
  </PageHeader>

  <div class="queue-toolbar-row qms-card-sm">
    <div class="filter-container">
      <el-select
        :model-value="statusFilter"
        :size="controlSize"
        placeholder="请选择状态"
        @update:model-value="emit('update:statusFilter', Number($event))"
        @change="emit('status-change', Number($event))"
      >
        <el-option
          v-for="option in statusOptions"
          :key="option.value"
          :label="option.label"
          :value="option.value"
        />
      </el-select>
    </div>

    <div class="queue-stats qms-tabular" role="group" :aria-label="statsAriaLabel">
      <span class="queue-stat-item">剩余 {{ remainingTasks }}</span>
      <span class="queue-stat-item">· 排队 {{ pendingTasks }}</span>
      <span class="queue-stat-item">· 处理中 {{ processingTasks }}</span>
    </div>
  </div>
</template>

<script setup lang="ts">
import PageHeader from '@/components/common/PageHeader.vue'

export interface QueueStatusOption {
  label: string
  value: number
}

withDefaults(
  defineProps<{
    headerClass?: string
    controlSize: 'small' | 'default'
    backgroundRefreshing: boolean
    mutationPending: boolean
    canPauseAll: boolean
    canResumeAll: boolean
    statusFilter: number
    statusOptions: ReadonlyArray<QueueStatusOption>
    statsAriaLabel: string
    remainingTasks: number
    pendingTasks: number
    processingTasks: number
    cleanupMobileColumns?: 2 | 3
  }>(),
  {
    headerClass: '',
    cleanupMobileColumns: 3,
  },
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
</script>

<style scoped>
.header-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-start;
  align-items: center;
  gap: 8px;
}

.queue-control-actions,
.queue-cleanup-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.header-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.header-actions :deep(.queue-neutral-btn.el-button) {
  --el-button-bg-color: var(--qms-bg-surface);
  --el-button-border-color: var(--qms-border-default);
  --el-button-text-color: var(--qms-text-primary);
  --el-button-hover-bg-color: var(--qms-bg-grouped);
  --el-button-hover-border-color: var(--qms-border-strong);
  --el-button-hover-text-color: var(--qms-text-primary);
  --el-button-active-bg-color: var(--qms-bg-track);
  --el-button-active-border-color: var(--qms-border-strong);
  --el-button-active-text-color: var(--qms-text-primary);
  --el-button-disabled-bg-color: var(--qms-bg-subtle);
  --el-button-disabled-border-color: var(--qms-border-subtle);
  --el-button-disabled-text-color: var(--qms-text-muted);
}

.queue-toolbar-row {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  gap: 12px 16px;
  align-items: center;
  padding: 12px 16px;
  margin-bottom: 14px;
}

.filter-container {
  width: 136px;
}

.queue-stats {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  border-radius: var(--qms-radius-control);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-secondary);
  flex-wrap: wrap;
  font-size: 13px;
  font-variant-numeric: tabular-nums;
}

.queue-stat-item {
  white-space: nowrap;
}

@media (max-width: 768px) {
  .header-actions {
    width: 100%;
    align-self: stretch;
    display: grid;
    justify-content: stretch;
    align-items: stretch;
    gap: 6px;
  }

  .queue-control-actions,
  .queue-cleanup-actions {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    width: 100%;
    gap: 6px;
  }

  .queue-cleanup-actions.is-mobile-two-col {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .queue-control-actions :deep(.el-button),
  .queue-cleanup-actions :deep(.el-button) {
    width: 100%;
    min-width: 0;
  }

  .queue-toolbar-row {
    gap: 8px;
    padding: 10px 12px;
  }

  .filter-container {
    width: 120px;
  }

  .queue-stats {
    padding: 5px 10px;
    font-size: 12px;
  }
}
</style>
