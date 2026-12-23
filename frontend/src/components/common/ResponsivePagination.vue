<script setup lang="ts">
import { computed } from 'vue'

const currentPage = defineModel<number>('currentPage', { required: true })
const pageSize = defineModel<number>('pageSize', { required: true })

const props = withDefaults(
  defineProps<{
    total: number
    pageSizes?: number[]
    isMobile?: boolean
    mobileLayout?: string
    desktopLayout?: string
    background?: boolean
  }>(),
  {
    pageSizes: () => [10, 20, 50, 100],
    isMobile: false,
    mobileLayout: 'prev, pager, next, sizes, total',
    desktopLayout: 'total, sizes, prev, pager, next, jumper',
    background: true,
  },
)

const emit = defineEmits<{
  sizeChange: [size: number]
  currentChange: [page: number]
}>()

const layout = computed(() => (props.isMobile ? props.mobileLayout : props.desktopLayout))
const pagerCount = computed(() => (props.isMobile ? 5 : 7))
</script>

<template>
  <div class="responsive-pagination">
    <el-pagination
      v-model:current-page="currentPage"
      v-model:page-size="pageSize"
      :page-sizes="pageSizes"
      :pager-count="pagerCount"
      :size="isMobile ? 'small' : 'default'"
      :background="background"
      :layout="layout"
      :total="total"
      @size-change="emit('sizeChange', $event)"
      @current-change="emit('currentChange', $event)"
    />
  </div>
</template>

<style scoped>
.responsive-pagination {
  display: flex;
  justify-content: center;
  margin-top: 20px;
  overflow: visible;
}

.responsive-pagination :deep(.el-pagination) {
  --el-pagination-font-size: 13px;
  --el-pagination-button-width: 28px;
  --el-pagination-button-height: 28px;
  --el-component-size: 28px;
  justify-content: center;
  flex-wrap: wrap;
  gap: 6px 10px;
  font-variant-numeric: tabular-nums;
}

.responsive-pagination :deep(.btn-prev),
.responsive-pagination :deep(.btn-next),
.responsive-pagination :deep(.el-pager li) {
  touch-action: manipulation;
  user-select: none;
}

.responsive-pagination :deep(.el-pagination__total),
.responsive-pagination :deep(.el-pagination__sizes),
.responsive-pagination :deep(.el-pagination__jump) {
  margin-right: 0;
}

@media (max-width: 768px) {
  .responsive-pagination {
    margin-top: 12px;
  }

  .responsive-pagination :deep(.el-pagination) {
    --el-pagination-font-size: 12.5px;
    --el-pagination-button-width: 28px;
    --el-pagination-button-height: 28px;
    --el-component-size-small: 28px;
    gap: 6px;
  }

  .responsive-pagination :deep(.el-pagination.is-background .btn-prev),
  .responsive-pagination :deep(.el-pagination.is-background .btn-next),
  .responsive-pagination :deep(.el-pagination.is-background .el-pager li) {
    min-width: 28px;
    height: 28px;
    line-height: 28px;
  }
}

@media (max-width: 768px) and (pointer: coarse) {
  .responsive-pagination :deep(.el-pagination.is-background .btn-prev),
  .responsive-pagination :deep(.el-pagination.is-background .btn-next),
  .responsive-pagination :deep(.el-pagination.is-background .el-pager li) {
    position: relative;
    min-width: 32px;
    height: 32px;
    line-height: 32px;
  }

  .responsive-pagination :deep(.el-pagination.is-background .btn-prev::after),
  .responsive-pagination :deep(.el-pagination.is-background .btn-next::after),
  .responsive-pagination :deep(.el-pagination.is-background .el-pager li::after) {
    content: '';
    position: absolute;
    inset: -6px -3px;
  }
}
</style>
