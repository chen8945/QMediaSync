<template>
  <el-dialog
    :model-value="visible"
    title="新建文件夹"
    width="min(400px, calc(100vw - 32px))"
    :close-on-click-modal="false"
    @update:model-value="emit('update:visible', $event)"
    @closed="emit('closed')"
  >
    <el-form
      ref="createFormRef"
      :model="formModel"
      :rules="createRules"
      :label-position="isMobile ? 'top' : 'right'"
      :label-width="isMobile ? 'auto' : '80px'"
    >
      <el-form-item label="文件夹名称" prop="name">
        <el-input
          :model-value="name"
          placeholder="请输入文件夹名称"
          clearable
          @update:model-value="emit('update:name', $event)"
        />
      </el-form-item>
    </el-form>
    <template #footer>
      <span class="dialog-footer">
        <el-button @click="emit('cancel')">取消</el-button>
        <el-button type="primary" :loading="loading" @click="emit('confirm')">确定</el-button>
      </span>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed, useTemplateRef } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { useDeviceType } from '@/composables/useDeviceType'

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

async function validate(): Promise<boolean> {
  if (!createFormRef.value) return false
  await createFormRef.value.validate()
  return true
}

defineExpose({
  validate,
})
</script>
