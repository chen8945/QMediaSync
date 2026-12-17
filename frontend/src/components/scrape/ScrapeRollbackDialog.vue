<template>
  <el-dialog
    :model-value="visible"
    title="回滚刮削记录"
    width="var(--qms-dialog-width-xs)"
    :close-on-click-modal="false"
    :close-on-press-escape="!submitting"
    :show-close="!submitting"
    :before-close="handleBeforeClose"
    @update:model-value="handleVisibleUpdate"
  >
    <p>
      确认回滚这条刮削记录吗？回滚后，视频和字幕会放回原目录，并根据已查询到的 TMDB
      信息重命名；这条记录会被删除，后续扫描时会重新刮削该影片。
    </p>
    <template #footer>
      <div class="dialog-footer">
        <el-button :disabled="Boolean(submitting)" @click="handleCancel">取消</el-button>
        <el-button type="warning" :loading="Boolean(submitting)" @click="emit('confirm')">
          确认回滚
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'

const props = defineProps<{
  visible: boolean
  submitting?: boolean
  beforeClose?: (done: () => void) => void
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  cancel: []
  confirm: []
}>()

const { handleBeforeClose: guardBeforeClose, createCancelHandler } = useDialogSubmitGuard(() =>
  Boolean(props.submitting),
)

const handleBeforeClose = (done: () => void) => {
  guardBeforeClose(() => {
    if (props.beforeClose) {
      props.beforeClose(done)
      return
    }
    done()
  })
}

const handleVisibleUpdate = (value: boolean) => {
  if (!value && props.submitting) return
  emit('update:visible', value)
}

const handleCancel = createCancelHandler(() => {
  emit('cancel')
})
</script>
