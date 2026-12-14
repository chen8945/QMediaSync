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
    refreshing?: boolean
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
    refreshing: false,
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
const hasRowActions = computed(() => props.actions.length > 0 || Boolean(slots.actions))
const isMobileTitleHead = computed(() => visibleColumns.value[0]?.width == null)

const MAX_MOBILE_HEAD_BADGES = 2

const isMobileHeadColumn = (column: RecordColumn<TRow>, index: number) => {
  if (isMobileTitleHead.value) {
    return index === 0
  }
  return column.width != null && column.width <= 140
}

const mobileHeadColumns = computed(() => {
  const candidates = visibleColumns.value.filter((column, index) =>
    isMobileHeadColumn(column, index),
  )
  return isMobileTitleHead.value
    ? candidates.slice(0, 1)
    : candidates.slice(0, MAX_MOBILE_HEAD_BADGES)
})
const mobileHeadKeySet = computed(
  () => new Set(mobileHeadColumns.value.map((column) => column.key)),
)
const mobileBodyColumns = computed(() =>
  visibleColumns.value.filter((column) => !mobileHeadKeySet.value.has(column.key)),
)
const getCellValue = (row: TRow, key: string) => (row as Record<string, unknown>)[key] ?? '-'
const handleExpandChange = (row: TRow, expandedRows: TRow[]) => {
  emit('expandChange', row, expandedRows)
}

const handleAction = (payload: RecordActionPayload<TRow>) => {
  if (props.refreshing) {
    return
  }
  emit('action', payload)
}

const handleSelectionChange = (selection: TRow[]) => {
  if (props.refreshing && selection.length > 0) {
    tableRef.value?.clearSelection?.()
    emit('selectionChange', [])
    return
  }
  emit('selectionChange', selection)
}

const handleRowClick = (row: TRow, _column: unknown, event: Event) => {
  if (props.refreshing || !hasDetails.value) {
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
  <div class="qms-card record-table-shell" :aria-busy="loading || refreshing || undefined">
    <div v-if="refreshing" class="qms-refresh-bar" aria-hidden="true" />
    <el-table
      ref="tableRef"
      v-loading="loading"
      :inert="refreshing || undefined"
      :data="rows"
      :row-key="rowKey"
      :expand-row-keys="expandedRowKeys"
      :height="height"
      :empty-text="emptyText"
      :show-header="!isMobile || showSelection"
      :class="[
        'qms-table',
        'record-table',
        rowHeightClass,
        {
          'record-table--expandable': hasDetails,
          'record-table--mobile': isMobile,
          'record-table--mobile-inset': isMobile && (showSelection || hasDetails),
          'qms-refresh-dimmed': refreshing,
        },
      ]"
      :show-overflow-tooltip="true"
      :tooltip-options="{ popperClass: 'qms-contained-tooltip', strategy: 'fixed' }"
      style="width: 100%"
      @selection-change="handleSelectionChange"
      @expand-change="handleExpandChange"
      @row-click="handleRowClick"
    >
      <template v-if="slots.empty" #empty>
        <slot name="empty" />
      </template>
      <el-table-column
        v-if="showSelection"
        type="selection"
        :width="isMobile ? 34 : 44"
        align="center"
        :selectable="selectable"
      />
      <el-table-column v-if="hasDetails" type="expand" :width="isMobile ? 30 : 42">
        <template #default="{ row, $index }">
          <div v-if="$index >= 0" class="record-table-expand-body">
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
        v-if="isMobile"
        label="记录"
        min-width="0"
        class-name="record-mobile-summary-column"
        :show-overflow-tooltip="false"
      >
        <template #default="{ row, $index }">
          <div v-if="$index >= 0" class="record-mobile-row">
            <slot name="mobile-row" :row="row" :columns="visibleColumns" :actions="actions">
              <div
                v-if="mobileHeadColumns.length > 0 || hasRowActions"
                class="record-mobile-row__head"
              >
                <div class="record-mobile-row__primary">
                  <div
                    v-for="column in mobileHeadColumns"
                    :key="column.key"
                    :class="[
                      'record-mobile-row__head-item',
                      { 'record-mobile-row__head-item--title': isMobileTitleHead },
                    ]"
                  >
                    <slot :name="`cell-${column.key}`" :row="row">
                      {{ getCellValue(row, column.key) }}
                    </slot>
                  </div>
                </div>
                <div v-if="hasRowActions" class="record-mobile-row__actions">
                  <slot v-if="slots.actions" name="actions" :row="row" />
                  <RecordActionButtons
                    v-else
                    :row="row"
                    :actions="actions"
                    @action="handleAction"
                  />
                </div>
              </div>
              <div v-if="mobileBodyColumns.length > 0" class="record-mobile-row__body">
                <div
                  v-for="column in mobileBodyColumns"
                  :key="column.key"
                  :class="[
                    'record-mobile-row__field',
                    { 'record-mobile-row__field--inline': column.width != null },
                  ]"
                >
                  <span class="record-mobile-row__label">{{ column.label }}</span>
                  <div class="record-mobile-row__value">
                    <slot :name="`cell-${column.key}`" :row="row">
                      {{ getCellValue(row, column.key) }}
                    </slot>
                  </div>
                </div>
              </div>
            </slot>
          </div>
        </template>
      </el-table-column>
      <template v-else>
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
          <template #default="{ row, $index }">
            <slot v-if="$index >= 0" :name="`cell-${column.key}`" :row="row">
              {{ getCellValue(row, column.key) }}
            </slot>
          </template>
        </el-table-column>
        <el-table-column
          v-if="hasRowActions"
          label="操作"
          width="132"
          align="right"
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
              @action="handleAction"
            />
          </template>
        </el-table-column>
      </template>
    </el-table>
  </div>
</template>

<style scoped>
.record-table-shell {
  overflow: hidden;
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

.record-table--mobile :deep(td.el-table__cell:not(.el-table__expanded-cell)) {
  padding: 10px 0;
  vertical-align: top;
}

.record-table--mobile :deep(.el-table-column--selection > .cell) {
  padding: 0 2px;
}

.record-table--mobile :deep(.el-table__expand-column > .cell) {
  padding: 0;
}

.record-table--mobile :deep(.record-mobile-summary-column > .cell) {
  padding: 0 10px;
  white-space: normal;
  overflow: visible;
}

.record-table--mobile-inset :deep(.record-mobile-summary-column > .cell) {
  padding: 0 8px 0 4px;
}

.record-mobile-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
  width: 100%;
  min-width: 0;
}

.record-mobile-row__head {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 6px 8px;
  min-width: 0;
}

.record-mobile-row__primary {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 6px;
  min-width: 0;
  flex: 1 1 100px;
}

.record-mobile-row__head-item {
  min-width: 0;
  max-width: 100%;
}

.record-mobile-row__head-item--title {
  flex: 1 1 100%;
  font-size: var(--qms-font-size-body, 13.5px);
  font-weight: 500;
  line-height: 1.4;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.record-mobile-row__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  flex: 0 0 auto;
  max-width: 100%;
  min-width: 0;
  margin-left: auto;
}

.record-mobile-row__actions :deep(.record-actions),
.record-mobile-row__actions :deep(.sync-row-actions) {
  justify-content: flex-end;
}

.record-mobile-row__body {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.record-mobile-row__field {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.record-mobile-row__field--inline {
  flex-direction: row;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 2px 8px;
}

.record-mobile-row__label {
  flex: 0 0 auto;
  font-size: var(--qms-font-size-micro, 11.5px);
  line-height: 1.4;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.record-mobile-row__value {
  min-width: 0;
  max-width: 100%;
  font-size: var(--qms-font-size-sub, 12.5px);
  line-height: 1.45;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  overflow-wrap: anywhere;
  word-break: break-word;
}

.record-table:not(.record-table--mobile) :deep(.record-actions-column .record-actions) {
  justify-content: flex-end;
}

.record-table :deep(.el-table__row.expanded > td.el-table__cell),
.record-table :deep(.el-table__row:has(+ tr > .el-table__expanded-cell) > td.el-table__cell) {
  background-color: var(--qms-bg-grouped);
}

.record-table :deep(.el-table__expanded-cell) {
  padding: 0;
  background: var(--qms-bg-grouped);
}

.record-table-expand-body {
  padding: 12px 16px;
  background: var(--qms-bg-grouped);
  animation: qms-fade-in 140ms var(--qms-ease-out) both;
}

@media (max-width: 768px) {
  .record-table-expand-body {
    padding: 10px 12px;
  }
}

@media (max-width: 360px) {
  .record-table--mobile-inset :deep(.record-mobile-summary-column > .cell) {
    padding: 0 6px 0 2px;
  }

  .record-mobile-row__head {
    gap: 4px 6px;
  }

  .record-mobile-row__actions {
    width: 100%;
    justify-content: flex-start;
    margin-left: 0;
  }
}
</style>
