<script setup lang="ts">
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import type {
  QueueTaskDetailColumns,
  QueueTaskDetailField,
  QueueTaskDetailGroup,
} from '@/utils/queueTaskDetailUtils'

const props = withDefaults(
  defineProps<{
    groups: QueueTaskDetailGroup[]
    maxColumns: 2 | 4 | 5
  }>(),
  {
    maxColumns: 4,
  },
)

const COPYABLE_FIELD_KEYS = new Set([
  'error',
  'local-path',
  'local-source-path',
  'remote-path',
  'remote-full-path',
  'remote-pick-code',
  'remote-file-id',
  'remote-path-id',
  'replaced-remote-file-id',
  'remote-sha1',
  'remote-md5',
  'relative-path',
  'upload-清理失败原因',
])

const MONO_FIELD_KEYS = new Set([
  'task-id',
  'local-path',
  'local-source-path',
  'remote-path',
  'remote-full-path',
  'remote-pick-code',
  'remote-file-id',
  'remote-path-id',
  'replaced-remote-file-id',
  'remote-sha1',
  'remote-md5',
  'relative-path',
])

const ERROR_FIELD_KEYS = new Set(['error', 'upload-清理失败原因'])

const getGroupColumns = (group: QueueTaskDetailGroup): QueueTaskDetailColumns =>
  Math.min(group.columns, props.maxColumns) as QueueTaskDetailColumns

const getFieldSpan = (group: QueueTaskDetailGroup, fieldIndex: number): QueueTaskDetailColumns => {
  const columns = getGroupColumns(group)
  let occupiedColumns = 0

  for (let index = 0; index <= fieldIndex; index += 1) {
    const field = group.fields[index]
    if (field.fullWidth) {
      if (index === fieldIndex) {
        return columns
      }
      occupiedColumns = 0
      continue
    }

    const fillsRowBeforeFullWidthField = group.fields[index + 1]?.fullWidth
    const span = fillsRowBeforeFullWidthField ? columns - occupiedColumns : 1
    if (index === fieldIndex) {
      return span as QueueTaskDetailColumns
    }
    occupiedColumns = (occupiedColumns + span) % columns
  }

  return 1
}

const isCopyableField = (field: QueueTaskDetailField): boolean =>
  !field.tagType &&
  COPYABLE_FIELD_KEYS.has(field.key) &&
  field.value.trim().length > 0 &&
  field.value.trim() !== '-'

const isMonoField = (field: QueueTaskDetailField): boolean => MONO_FIELD_KEYS.has(field.key)

const isErrorField = (field: QueueTaskDetailField): boolean => ERROR_FIELD_KEYS.has(field.key)
</script>

<template>
  <div class="queue-task-details qms-detail-card">
    <section v-for="group in groups" :key="group.key" class="queue-task-detail-section">
      <h3 class="queue-task-detail-title">{{ group.label }}</h3>
      <el-descriptions
        class="queue-task-detail-descriptions"
        :column="getGroupColumns(group)"
        direction="vertical"
        size="small"
      >
        <el-descriptions-item
          v-for="(field, fieldIndex) in group.fields"
          :key="field.key"
          :label="field.label"
          :span="getFieldSpan(group, fieldIndex)"
        >
          <template #label>
            <span class="queue-task-detail-label">
              <span>{{ field.label }}</span>
              <CopyTextButton
                v-if="isCopyableField(field)"
                :text="field.value"
                icon-only
                :aria-label="`复制${field.label}`"
              />
            </span>
          </template>
          <el-tag v-if="field.tagType" :type="field.tagType" size="small">
            {{ field.value }}
          </el-tag>
          <span
            v-else
            class="queue-task-detail-value qms-tabular"
            :class="{
              'qms-mono': isMonoField(field),
              'is-error': isErrorField(field),
            }"
            >{{ field.value }}</span
          >
        </el-descriptions-item>
      </el-descriptions>
    </section>
  </div>
</template>

<style scoped>
.queue-task-details {
  min-width: 0;
}

.queue-task-detail-section {
  min-width: 0;
}

.queue-task-detail-section + .queue-task-detail-section {
  margin-top: 12px;
  padding-top: 12px;
  border-top: 1px solid var(--qms-hairline);
}

.queue-task-detail-title {
  margin: 0 0 6px;
  font-size: 11.5px;
  font-weight: 600;
  letter-spacing: 0.01em;
  color: var(--qms-text-secondary);
}

.queue-task-detail-descriptions :deep(.el-descriptions__body) {
  background: transparent;
}

.queue-task-detail-descriptions :deep(.el-descriptions__table) {
  width: 100%;
  table-layout: fixed;
  border-collapse: separate;
  border-spacing: 0;
}

.queue-task-detail-descriptions :deep(.el-descriptions__label.el-descriptions__cell) {
  padding: 4px 12px 2px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-secondary);
  font-size: 12px;
  font-weight: 400;
}

.queue-task-detail-descriptions :deep(.el-descriptions__content.el-descriptions__cell) {
  padding: 0 12px 8px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-primary);
  font-size: 13px;
  font-weight: 500;
}

.queue-task-detail-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  max-width: 100%;
}

.queue-task-detail-value {
  display: block;
  min-width: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  color: var(--qms-text-primary);
}

.queue-task-detail-value.is-error {
  color: var(--qms-danger);
}

@media (max-width: 768px) {
  .queue-task-detail-section + .queue-task-detail-section {
    margin-top: 10px;
    padding-top: 10px;
  }

  .queue-task-detail-descriptions :deep(.el-descriptions__label.el-descriptions__cell) {
    padding: 4px 8px 2px 0;
  }

  .queue-task-detail-descriptions :deep(.el-descriptions__content.el-descriptions__cell) {
    padding: 0 8px 6px 0;
  }
}
</style>
