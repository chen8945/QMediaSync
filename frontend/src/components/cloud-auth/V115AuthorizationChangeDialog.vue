<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'

import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import V115AppSelector from './V115AppSelector.vue'
import {
  buildV115CreatePayload,
  getDefaultV115ChangeSelection,
  type V115AccountAuthInfo,
  type V115CreatePayload,
  type V115CreateSelection,
} from './v115AuthSources'

interface V115AuthorizationChangeAccount extends V115AccountAuthInfo {
  id: number
  name: string
  user_id?: string
}

const visible = defineModel<boolean>('visible', { required: true })

const props = withDefaults(
  defineProps<{
    account: V115AuthorizationChangeAccount | null
    loading?: boolean
  }>(),
  {
    loading: false,
  },
)

const emit = defineEmits<{
  confirmed: [payload: V115CreatePayload]
}>()

const selection = reactive<V115CreateSelection>(
  getDefaultV115ChangeSelection({
    source_type: '115',
  }),
)
const riskConfirmed = ref(false)

const resetForm = () => {
  Object.assign(selection, getDefaultV115ChangeSelection(props.account ?? { source_type: '115' }))
  riskConfirmed.value = false
}

watch(
  () => [visible.value, props.account?.id] as const,
  ([isVisible]) => {
    if (isVisible) resetForm()
  },
)

const { handleBeforeClose, createCancelHandler } = useDialogSubmitGuard(() => props.loading)

const handleVisibleUpdate = (value: boolean) => {
  if (!value && props.loading) return
  visible.value = value
}

const handleCancel = createCancelHandler(() => {
  visible.value = false
})

const submit = () => {
  if (!props.account || !riskConfirmed.value || props.loading) return

  const payload = buildV115CreatePayload(selection)
  if (payload.auth_source_type === 'custom_appid') {
    if (!(payload.app_id ?? '').trim()) {
      ElMessage.warning('请填写自定义 APP ID')
      return
    }
  } else if (payload.auth_source_type === 'built_in_appid') {
    if (!(payload.app_id ?? '').trim()) {
      ElMessage.warning('请选择 115 开放平台 APP ID')
      return
    }
  }

  emit('confirmed', payload)
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    title="更换 115 授权"
    width="var(--qms-dialog-width-lg)"
    :close-on-click-modal="false"
    :close-on-press-escape="!loading"
    :show-close="!loading"
    :before-close="handleBeforeClose"
    destroy-on-close
    @update:model-value="handleVisibleUpdate"
  >
    <template v-if="account">
      <el-alert type="warning" :closable="false">
        <template #title>账号关联会保留，但云盘用户可能发生变化</template>
        <div class="authorization-change-warning">
          <p>
            当前账号 ID：{{ account.id }}。更换成功后，STRM
            同步目录、刮削目录和任务历史仍关联此账号。
          </p>
          <p>如果新授权属于其他 115 用户，旧路径或文件 ID 可能不再对应，后续同步和刮削可能失败。</p>
        </div>
      </el-alert>

      <el-form
        class="authorization-change-form"
        label-position="top"
        :disabled="loading"
        @submit.prevent="submit"
      >
        <V115AppSelector
          v-model:auth-mode="selection.authMode"
          v-model:selected-qr-app="selection.selectedQrApp"
          v-model:selected-web-provider="selection.selectedWebProvider"
          v-model:custom-app-id="selection.customAppId"
          v-model:custom-app-name="selection.customAppName"
        />
        <el-checkbox v-model="riskConfirmed">
          我已确认保留本地账号关联，并了解不同 115 用户可能导致旧路径或文件 ID 失效
        </el-checkbox>
        <button
          type="submit"
          class="qms-sr-only"
          tabindex="-1"
          aria-hidden="true"
          :disabled="!account || !riskConfirmed || loading"
        />
      </el-form>
    </template>

    <template #footer>
      <el-button :disabled="loading" @click="handleCancel">取消</el-button>
      <el-button
        type="primary"
        :loading="loading"
        :disabled="!account || !riskConfirmed || loading"
        @click="submit"
      >
        更换授权
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.authorization-change-warning {
  display: grid;
  gap: 6px;
  line-height: 1.6;
}

.authorization-change-warning p {
  margin: 0;
}

.authorization-change-form {
  display: grid;
  gap: 14px;
  margin-top: 18px;
}

:deep(.el-checkbox) {
  align-items: flex-start;
  white-space: normal;
}

:deep(.el-checkbox__label) {
  line-height: 1.5;
  white-space: normal;
}
</style>
