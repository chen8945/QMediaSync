<template>
  <div class="file-manager-batch-bar" role="toolbar" aria-label="批量文件操作">
    <span class="file-manager-batch-summary qms-tabular" aria-live="polite"
      >已选 {{ selectedCount }} 项</span
    >
    <el-button
      v-if="isMobile"
      size="small"
      class="file-manager-batch-exit"
      :disabled="loading"
      @click="emit('exit')"
    >
      退出批量
    </el-button>
    <div class="file-manager-batch-actions">
      <el-button
        size="small"
        :disabled="loading"
        :aria-pressed="allSelected"
        @click="emit('toggle-select-all')"
      >
        {{ allSelected ? '取消全选' : '全选' }}
      </el-button>
      <el-button size="small" :disabled="selectedCount === 0 || loading" @click="emit('move')">
        移动
      </el-button>
      <el-button size="small" :disabled="selectedCount === 0 || loading" @click="emit('copy')">
        复制
      </el-button>
      <el-button
        size="small"
        :disabled="selectedCount === 0 || loading"
        @click="emit('generate-strm')"
      >
        STRM 生成
      </el-button>
      <el-button
        size="small"
        class="qms-btn-tinted-danger"
        :disabled="selectedCount === 0 || loading"
        @click="emit('delete')"
      >
        删除
      </el-button>
    </div>
    <el-button
      v-if="!isMobile"
      size="small"
      class="file-manager-batch-exit"
      :disabled="loading"
      @click="emit('exit')"
    >
      退出批量
    </el-button>
  </div>
</template>

<script setup lang="ts">
import { useDeviceType } from '@/composables/useDeviceType'

withDefaults(
  defineProps<{
    selectedCount: number
    allSelected?: boolean
    loading: boolean
  }>(),
  {
    allSelected: false,
  },
)

const emit = defineEmits<{
  'toggle-select-all': []
  move: []
  copy: []
  'generate-strm': []
  delete: []
  exit: []
}>()

const { isMobile } = useDeviceType()
</script>

<style scoped>
.file-manager-batch-bar {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px 6px;
  flex-wrap: wrap;
  padding: 10px 18px;
  background: var(--qms-brand-soft);
  border-bottom: 1px solid var(--qms-brand-border);
}

.file-manager-batch-summary {
  margin-right: auto;
  color: var(--qms-brand);
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
}

.file-manager-batch-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.file-manager-batch-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .file-manager-batch-bar {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 8px;
    padding: 8px 12px;
  }

  .file-manager-batch-summary {
    margin-right: 0;
  }

  .file-manager-batch-exit {
    justify-self: end;
  }

  .file-manager-batch-actions {
    grid-column: 1 / -1;
    justify-content: flex-start;
    width: 100%;
  }
}
</style>
