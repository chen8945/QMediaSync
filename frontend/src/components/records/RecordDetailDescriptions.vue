<script setup lang="ts" generic="TRow">
import { computed } from 'vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import type { RecordDetailField } from '@/types/recordTable'

const props = withDefaults(
  defineProps<{
    row: TRow
    fields: RecordDetailField<TRow>[]
    columns?: 1 | 2 | 3
    copyableKeys?: string[]
  }>(),
  {
    columns: 2,
    copyableKeys: () => [],
  },
)

const DANGER_FIELD_KEYS = new Set(['fail_reason', 'ledger_error', 'failed_reason'])
const MONO_FIELD_KEYS = new Set([
  'id',
  'path',
  'file_path',
  'local_path',
  'remote_path',
  'source_full_path',
  'dest_full_path',
  'tmdb_id',
])
const copyableKeySet = computed(() => new Set(props.copyableKeys))

const getValue = (field: RecordDetailField<TRow>) => {
  const value = field.value(props.row)
  return value === null || value === undefined || value === '' ? '-' : String(value)
}

const isCopyable = (field: RecordDetailField<TRow>) => {
  if (!copyableKeySet.value.has(field.key)) {
    return false
  }
  const value = getValue(field).trim()
  return value.length > 0 && value !== '-'
}

const isDangerField = (field: RecordDetailField<TRow>) =>
  DANGER_FIELD_KEYS.has(field.key) && getValue(field) !== '-'

const isMonoField = (field: RecordDetailField<TRow>) =>
  MONO_FIELD_KEYS.has(field.key) || field.key.endsWith('_path')

const fieldSpans = computed(() => {
  const columns = props.columns
  if (columns <= 1) {
    return props.fields.map(() => 1)
  }

  const spans: number[] = []
  let occupied = 0

  for (let i = 0; i < props.fields.length; i += 1) {
    const requested = Math.min(columns, Math.max(1, props.fields[i]?.span ?? 1))
    if (occupied > 0 && occupied + requested > columns) {
      spans[i - 1] = (spans[i - 1] ?? 1) + (columns - occupied)
      occupied = 0
    }
    spans.push(requested)
    occupied = (occupied + requested) % columns
  }

  return spans
})
</script>

<template>
  <div class="qms-detail-card record-detail-card">
    <el-descriptions
      :class="['record-detail', { 'record-detail--single-column': columns === 1 }]"
      :column="columns"
      direction="vertical"
      size="small"
    >
      <el-descriptions-item
        v-for="(field, index) in fields"
        :key="field.key"
        :label="field.label"
        :span="fieldSpans[index] ?? 1"
      >
        <template #label>
          <span class="record-detail__label">
            <span>{{ field.label }}</span>
            <CopyTextButton
              v-if="isCopyable(field)"
              :text="getValue(field)"
              icon-only
              :aria-label="`复制${field.label}`"
            />
          </span>
        </template>
        <div class="record-detail__row">
          <span
            :class="[
              'record-detail__value',
              {
                'record-detail__value--long': field.isLongText,
                'record-detail__value--danger': isDangerField(field),
                'qms-mono': isMonoField(field),
                'record-detail__value--mono': isMonoField(field),
              },
            ]"
          >
            {{ getValue(field) }}
          </span>
        </div>
      </el-descriptions-item>
    </el-descriptions>
  </div>
</template>

<style scoped>
.record-detail-card {
  min-width: 0;
}

.record-detail :deep(.el-descriptions__body) {
  background: transparent;
}

.record-detail :deep(.el-descriptions__table) {
  table-layout: fixed;
  width: 100%;
  border-collapse: separate;
  border-spacing: 0;
}

.record-detail
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
  ) {
  padding: 6px 12px 2px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 400;
}

.record-detail
  :deep(
    .el-descriptions__body
      .el-descriptions__table
      tbody
      tr:not(:first-child)
      > .el-descriptions__label.el-descriptions__cell
  ) {
  padding-top: 10px;
  border-top: 1px solid var(--qms-hairline);
}

.record-detail
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
  ) {
  padding: 0 12px 10px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 500;
}

.record-detail--single-column
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
  ),
.record-detail--single-column
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
  ) {
  padding-right: 0;
}

.record-detail
  :deep(
    .el-descriptions__body
      .el-descriptions__table
      tbody
      tr:last-child
      > .el-descriptions__content.el-descriptions__cell
  ) {
  padding-bottom: 2px;
}

.record-detail__label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  max-width: 100%;
}

.record-detail__row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  min-width: 0;
}

.record-detail__value {
  flex: 1 1 auto;
  min-width: 0;
  font-variant-numeric: tabular-nums;
  color: var(--qms-text-primary);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.record-detail__value--long {
  white-space: pre-wrap;
}

.record-detail__value--mono {
  font-size: var(--qms-font-size-caption, 12.5px);
}

.record-detail__value--danger {
  color: var(--qms-danger);
}
</style>
