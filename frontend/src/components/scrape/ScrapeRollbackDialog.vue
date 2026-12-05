<template>
  <el-dialog
    :model-value="visible"
    title="注意"
    width="min(320px, calc(100vw - 32px))"
    :close-on-click-modal="false"
    :before-close="beforeClose"
    @update:model-value="emit('update:visible', $event)"
  >
    <p>
      确认回滚这条刮削记录吗？回滚后，视频和字幕会放回原目录，并根据已查询到的 TMDB
      信息重命名；这条记录会被删除，后续扫描时会重新刮削该影片。
    </p>
    <template #footer>
      <div class="dialog-footer">
        <el-button @click="emit('cancel')">取消</el-button>
        <el-button type="primary" @click="emit('confirm')"> 确认 </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
defineProps<{
  visible: boolean
  beforeClose?: (done: () => void) => void
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  cancel: []
  confirm: []
}>()
</script>
