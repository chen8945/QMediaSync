<script setup lang="ts" generic="TRow">
import { computed, useSlots, useTemplateRef } from 'vue'
import type { TableInstance } from 'element-plus'
import { useResponsiveRecordTable } from '@/composables/useResponsiveRecordTable'
import type {
  RecordAction,
  RecordActionPayload,
  RecordColumn,
  RecordRowKey,
  RecordTableDensity,
} from '@/types/recordTable'
import RecordActionButtons from './RecordActionButtons.vue'
import RecordDetailDescriptions from './RecordDetailDescriptions.vue'

const props = withDefaults(
  defineProps<{
    rows: TRow[]
    columns: RecordColumn<TRow>[]
    actions?: RecordAction<TRow>[]
    rowKey: (row: TRow) => RecordRowKey
    loading?: boolean
    isMobile?: boolean
    density?: RecordTableDensity
    emptyText?: string
    height?: string
    expandedRowKeys?: RecordRowKey[]
    showSelection?: boolean
    selectable?: (row: TRow) => boolean
    showAllDetails?: boolean
    detailColumns?: 2 | 3
    detailCopyableKeys?: string[]
  }>(),
  {
    actions: () => [],
    loading: false,
    isMobile: false,
    density: 'compact',
    emptyText: '暂无记录',
    height: undefined,
    expandedRowKeys: undefined,
    showSelection: false,
    selectable: undefined,
    showAllDetails: false,
    detailColumns: 2,
    detailCopyableKeys: () => [],
  },
)

const emit = defineEmits<{
  action: [payload: RecordActionPayload<TRow>]
  selectionChange: [rows: TRow[]]
  expandChange: [row: TRow, expandedRows: TRow[]]
}>()

const slots = useSlots()
const tableRef = useTemplateRef<TableInstance>('tableRef')

const { visibleColumns, detailFields, rowHeightClass } = useResponsiveRecordTable({
  columns: computed(() => props.columns),
  density: computed(() => props.density),
  isMobile: computed(() => props.isMobile),
  showAllDetails: computed(() => props.showAllDetails),
})

const hasDetails = computed(() => detailFields.value.length > 0 || Boolean(slots.expand))
const getCellValue = (row: TRow, key: string) => (row as Record<string, unknown>)[key] ?? '-'
const handleExpandChange = (row: TRow, expandedRows: TRow[]) => {
  emit('expandChange', row, expandedRows)
}

const handleRowClick = (row: TRow, _column: unknown, event: Event) => {
  if (!hasDetails.value) {
    return
  }
  const target = event?.target as HTMLElement | null
  if (
    target?.closest(
      'button, a, input, textarea, select, label, .el-button, .el-checkbox, .el-switch, .el-select, .el-table__expand-icon, .qms-inline-confirm, .el-popover-stub',
    )
  ) {
    return
  }
  if (typeof window !== 'undefined' && window.getSelection?.()?.toString()) {
    return
  }
  tableRef.value?.toggleRowExpansion(row as Record<string, unknown>)
}

defineExpose({
  clearSelection: () => tableRef.value?.clearSelection?.(),
  toggleAllSelection: () => tableRef.value?.toggleAllSelection?.(),
})
</script>

<template>
  <div :class="['qms-card', 'record-table-shell', { 'record-table-scroll': isMobile }]">
    <el-table
      ref="tableRef"
      v-loading="loading"
      :data="rows"
      :row-key="rowKey"
      :expand-row-keys="expandedRowKeys"
      :height="height"
      :empty-text="emptyText"
      :class="[
        'qms-table',
        'record-table',
        rowHeightClass,
        { 'record-table--expandable': hasDetails, 'record-table--mobile': isMobile },
      ]"
      :show-overflow-tooltip="true"
      :tooltip-options="{ popperClass: 'qms-contained-tooltip', strategy: 'fixed' }"
      :style="{ width: isMobile ? 'max-content' : '100%' }"
      @selection-change="emit('selectionChange', $event)"
      @expand-change="handleExpandChange"
      @row-click="handleRowClick"
    >
      <template v-if="slots.empty" #empty>
        <slot name="empty" />
      </template>
      <el-table-column
        v-if="showSelection"
        type="selection"
        width="44"
        align="center"
        :selectable="selectable"
      />
      <el-table-column v-if="hasDetails" type="expand" width="42">
        <template #default="{ row }">
          <div class="record-table-expand-body">
            <slot name="expand" :row="row">
              <RecordDetailDescriptions
                :row="row"
                :fields="detailFields"
                :columns="isMobile ? 1 : detailColumns"
                :copyable-keys="detailCopyableKeys"
              />
            </slot>
          </div>
        </template>
      </el-table-column>
      <el-table-column
        v-for="column in visibleColumns"
        :key="column.key"
        :label="column.label"
        :width="column.width"
        :min-width="column.minWidth"
        :align="column.align"
        :class-name="column.className"
        :show-overflow-tooltip="column.showOverflowTooltip ?? true"
      >
        <template #default="{ row }">
          <slot :name="`cell-${column.key}`" :row="row">
            {{ getCellValue(row, column.key) }}
          </slot>
        </template>
      </el-table-column>
      <el-table-column
        v-if="actions.length > 0 || Boolean(slots.actions)"
        label="操作"
        width="132"
        :align="isMobile ? 'center' : 'right'"
        class-name="record-actions-column"
        label-class-name="record-actions-column"
        :show-overflow-tooltip="false"
      >
        <template #default="{ row, $index }">
          <slot v-if="$index >= 0 && slots.actions" name="actions" :row="row" />
          <RecordActionButtons
            v-else-if="$index >= 0"
            :row="row"
            :actions="actions"
            @action="emit('action', $event)"
          />
        </template>
      </el-table-column>
    </el-table>
  </div>
</template>

<style scoped>
.record-table-shell {
  overflow: hidden;
}

.record-table-scroll {
  max-width: 100%;
  overflow-x: auto;
}

.record-table {
  min-width: 100%;
}

.record-table :deep(.cell) {
  min-width: 0;
}

.record-table--expandable :deep(.el-table__row) {
  cursor: pointer;
}

.record-table--compact :deep(td.el-table__cell:not(.el-table__expanded-cell)) {
  padding: 12px 0;
}

.record-table--comfortable :deep(td.el-table__cell:not(.el-table__expanded-cell)) {
  padding: 14px 0;
}

.record-table:not(.record-table--mobile) :deep(.record-actions-column .record-actions) {
  justify-content: flex-end;
}

.record-table :deep(.el-table__expanded-cell) {
  padding: 0;
  background: var(--qms-bg-grouped);
}

.record-table-expand-body {
  padding: 12px 16px;
  background: var(--qms-bg-grouped);
}

@media (max-width: 768px) {
  .record-table-expand-body {
    padding: 10px 12px;
  }
}
</style>
