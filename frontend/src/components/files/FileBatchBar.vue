<template>
  <div class="file-manager-batch-bar">
    <span class="file-manager-batch-summary qms-tabular">已选 {{ selectedCount }} 项</span>
    <div class="file-manager-batch-actions">
      <el-button size="small" :disabled="loading" @click="emit('toggle-select-all')">
        全选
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
      <el-button size="small" :disabled="loading" @click="emit('exit')">退出批量</el-button>
    </div>
  </div>
</template>

<script setup lang="ts">
defineProps<{
  selectedCount: number
  loading: boolean
}>()

const emit = defineEmits<{
  'toggle-select-all': []
  move: []
  copy: []
  'generate-strm': []
  delete: []
  exit: []
}>()
</script>

<style scoped>
.file-manager-batch-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding: 10px 18px;
  background: var(--qms-brand-soft);
  border-bottom: 1px solid var(--qms-brand-border);
}

.file-manager-batch-summary {
  color: var(--qms-brand);
  font-size: 13px;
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
    align-items: flex-start;
    flex-direction: column;
    gap: 8px;
    padding: 8px 12px;
  }

  .file-manager-batch-actions {
    justify-content: flex-start;
    width: 100%;
  }
}
</style>
