<template>
  <div class="file-manager-batch-bar">
    <span class="file-manager-batch-summary">已选 {{ selectedCount }} 项</span>
    <div class="file-manager-batch-actions">
      <el-button size="small" :disabled="loading" @click="emit('toggle-select-all')">
        全选
      </el-button>
      <el-button
        size="small"
        type="primary"
        :disabled="selectedCount === 0 || loading"
        @click="emit('move')"
      >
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
        type="danger"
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
  margin-bottom: 12px;
  padding: 10px 14px;
  background: var(--qms-brand-soft);
  border: 1px solid var(--qms-brand-border);
  border-radius: var(--qms-radius-inner);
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

@media (max-width: 768px) {
  .file-manager-batch-bar {
    align-items: flex-start;
    flex-direction: column;
    gap: 8px;
    margin-bottom: 10px;
  }

  .file-manager-batch-actions {
    justify-content: flex-start;
    width: 100%;
  }
}
</style>
