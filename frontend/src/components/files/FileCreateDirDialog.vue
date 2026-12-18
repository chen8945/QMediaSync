<template>
  <el-dialog
    :model-value="visible"
    title="新建文件夹"
    width="var(--qms-dialog-width-sm)"
    destroy-on-close
    :close-on-click-modal="false"
    :close-on-press-escape="!loading"
    :show-close="!loading"
    :before-close="handleBeforeClose"
    @update:model-value="handleVisibleUpdate"
    @closed="handleClosed"
  >
    <el-form
      ref="createFormRef"
      :model="formModel"
      :rules="createRules"
      :label-position="isMobile ? 'top' : 'right'"
      :label-width="isMobile ? 'auto' : '100px'"
      @submit.prevent="handleConfirm"
    >
      <el-form-item label="文件夹名称" prop="name">
        <el-input
          :model-value="name"
          placeholder="请输入文件夹名称"
          :spellcheck="false"
          autocomplete="off"
          autocapitalize="off"
          autocorrect="off"
          clearable
          @update:model-value="emit('update:name', $event)"
        />
      </el-form-item>
    </el-form>
    <template #footer>
      <span class="dialog-footer">
        <el-button :disabled="loading" @click="handleCancel">取消</el-button>
        <el-button type="primary" :loading="loading" :disabled="loading" @click="handleConfirm"
          >创建</el-button
        >
      </span>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed, nextTick, useTemplateRef, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'

const { isMobile } = useDeviceType()

const props = defineProps<{
  visible: boolean
  name: string
  loading: boolean
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  'update:name': [value: string]
  cancel: []
  confirm: []
  closed: []
}>()

const createFormRef = useTemplateRef<FormInstance>('createFormRef')
const formModel = computed(() => ({ name: props.name }))
const createRules: FormRules = {
  name: [
    { required: true, message: '请输入文件夹名称', trigger: 'blur' },
    { min: 1, max: 255, message: '文件夹名称长度在 1 到 255 个字符', trigger: 'blur' },
  ],
}

const { handleBeforeClose: guardBeforeClose, createCancelHandler } = useDialogSubmitGuard(
  () => props.loading,
)

function handleBeforeClose(done: () => void) {
  guardBeforeClose(() => {
    done()
    emit('cancel')
  })
}

function handleVisibleUpdate(value: boolean) {
  if (!value && props.loading) return
  emit('update:visible', value)
}

const handleCancel = createCancelHandler(() => {
  emit('cancel')
})

function handleConfirm() {
  if (props.loading) return
  emit('confirm')
}

function handleClosed() {
  createFormRef.value?.clearValidate()
  emit('closed')
}

watch(
  () => props.visible,
  (visible) => {
    createFormRef.value?.clearValidate()
    if (visible) {
      void nextTick(() => {
        createFormRef.value?.clearValidate()
      })
    }
  },
)

async function validate(): Promise<boolean> {
  if (!createFormRef.value) return false
  // 表单校验失败由字段自身展示，避免把校验错误对象上抛为请求失败。
  return Boolean(await createFormRef.value.validate().catch(() => false))
}

defineExpose({
  validate,
})
</script>
