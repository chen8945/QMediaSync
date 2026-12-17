<template>
  <el-dialog
    :model-value="visible"
    :title="dialogTitle"
    class="account-dialog"
    width="var(--qms-dialog-width-md)"
    :align-center="isMobile"
    :close-on-click-modal="false"
    :close-on-press-escape="!loading"
    :show-close="!loading"
    :before-close="handleBeforeClose"
    @update:model-value="handleVisibleUpdate"
  >
    <el-form
      v-if="mode === 'add'"
      :model="newAccountForm"
      :label-position="isMobile ? 'top' : 'right'"
      :label-width="isMobile ? 'auto' : '100px'"
      @submit.prevent="handleSubmit"
    >
      <el-form-item label="网盘类型">
        <el-select v-model="newAccountForm.type" placeholder="请选择网盘类型">
          <template v-for="typeItem in sourceTypeOptions" :key="typeItem.value">
            <el-option
              v-if="typeItem.value !== 'local'"
              :label="typeItem.label"
              :value="typeItem.value"
            ></el-option>
          </template>
        </el-select>
      </el-form-item>
      <el-form-item label="账号备注" v-if="newAccountForm.type !== 'openlist'">
        <el-input
          v-model="newAccountForm.name"
          aria-label="账号备注"
          placeholder="请输入账号备注"
        />
      </el-form-item>
      <el-form-item label="访问地址" v-if="newAccountForm.type === 'openlist'">
        <el-input
          v-model="newAccountForm.base_url"
          aria-label="OpenList 访问地址"
          placeholder="请输入 OpenList 地址：http://ip:5244"
        />
      </el-form-item>
      <el-form-item label="认证方式" v-if="newAccountForm.type === 'openlist'">
        <el-select v-model="newAccountForm.auth_type" placeholder="请选择认证方式">
          <el-option label="用户名密码" value="password"></el-option>
          <el-option label="令牌" value="token"></el-option>
        </el-select>
      </el-form-item>
      <template
        v-if="newAccountForm.type === 'openlist' && newAccountForm.auth_type === 'password'"
      >
        <el-form-item label="用户名">
          <el-input
            v-model="newAccountForm.username"
            aria-label="OpenList 用户名"
            placeholder="请输入用户名"
          />
        </el-form-item>
        <el-form-item label="密码">
          <el-input
            type="password"
            v-model="newAccountForm.password"
            aria-label="OpenList 密码"
            placeholder="请输入密码"
            show-password
          />
        </el-form-item>
      </template>
      <el-form-item
        label="令牌"
        v-if="newAccountForm.type === 'openlist' && newAccountForm.auth_type === 'token'"
      >
        <el-input
          type="password"
          v-model="newAccountForm.token"
          aria-label="OpenList 令牌"
          placeholder="请输入令牌"
          show-password
        />
      </el-form-item>
      <V115AppSelector
        v-if="newAccountForm.type === '115'"
        v-model:auth-mode="newAccountForm.auth_mode"
        v-model:selected-qr-app="newAccountForm.selected_qr_app"
        v-model:selected-web-provider="newAccountForm.selected_web_provider"
        v-model:custom-app-id="newAccountForm.custom_v115_app_id"
        v-model:custom-app-name="newAccountForm.custom_v115_app_name"
      />
      <button type="submit" class="account-form-hidden-submit" tabindex="-1" aria-hidden="true" />
    </el-form>

    <el-form
      v-else
      :model="editAccountForm"
      :label-position="isMobile ? 'top' : 'right'"
      :label-width="isMobile ? 'auto' : '100px'"
      @submit.prevent="handleSubmit"
    >
      <el-form-item label="账号备注">
        <el-input
          v-model="editAccountForm.name"
          aria-label="账号备注"
          placeholder="请输入账号备注"
        />
      </el-form-item>
      <template v-if="canEditCustomAppName">
        <el-form-item label="应用名">
          <el-input
            v-model="editAccountForm.app_id_name"
            aria-label="应用名"
            placeholder="请输入应用名，可留空"
            clearable
          />
        </el-form-item>
        <el-form-item label="APP ID">
          <el-input v-model="editAccountForm.app_id" aria-label="APP ID" disabled />
        </el-form-item>
      </template>
      <template v-if="editAccountForm.source_type === 'openlist'">
        <el-form-item label="访问地址" prop="base_url">
          <el-input
            v-model="editAccountForm.base_url"
            aria-label="OpenList 访问地址"
            placeholder="请输入 OpenList 地址：http://ip:5244"
          />
        </el-form-item>
        <el-form-item label="认证方式">
          <el-select v-model="editAccountForm.auth_type" placeholder="请选择认证方式">
            <el-option label="用户名密码" value="password"></el-option>
            <el-option label="令牌" value="token"></el-option>
          </el-select>
        </el-form-item>
        <template v-if="editAccountForm.auth_type === 'password'">
          <el-form-item label="用户名">
            <el-input
              v-model="editAccountForm.username"
              aria-label="OpenList 用户名"
              placeholder="请输入用户名"
            />
          </el-form-item>
          <el-form-item label="密码">
            <el-input
              type="password"
              v-model="editAccountForm.password"
              aria-label="OpenList 密码"
              placeholder="请输入密码（留空则不修改）"
              show-password
            />
          </el-form-item>
        </template>
        <el-form-item label="令牌" v-if="editAccountForm.auth_type === 'token'">
          <el-input
            type="password"
            v-model="editAccountForm.token"
            aria-label="OpenList 令牌"
            placeholder="请输入令牌"
            show-password
          />
        </el-form-item>
      </template>
      <button type="submit" class="account-form-hidden-submit" tabindex="-1" aria-hidden="true" />
    </el-form>

    <template #footer>
      <span class="dialog-footer">
        <el-button :disabled="loading" @click="handleCancel">取消</el-button>
        <el-button type="primary" :loading="loading" :disabled="loading" @click="handleSubmit">
          {{ mode === 'edit' ? '保存修改' : '添加账号' }}
        </el-button>
      </span>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import type { CreateAccountPayload, OpenListAccountPayload } from '@/api/accounts'
import V115AppSelector from '@/components/cloud-auth/V115AppSelector.vue'
import {
  buildV115CreatePayload,
  defaultWebAuthProviderValue,
  pinnedBuiltInAppIDs,
  type V115AuthMode,
  type V115SelectedQrApp,
} from '@/components/cloud-auth/v115AuthSources'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import type { CloudAccount } from '@/types/account'
import { isCustomV115App } from '@/utils/cloudAccountUtils'
import { sourceTypeOptions } from '@/utils/sourceTypeUtils'
import { ElMessage } from 'element-plus'
import { computed, ref, watch } from 'vue'

export type AddAccountSubmitPayload =
  | {
      kind: 'openlist'
      payload: OpenListAccountPayload
    }
  | {
      kind: 'standard'
      payload: CreateAccountPayload
    }

export interface EditAccountSubmitPayload {
  id: number
  name: string
  app_id_name?: string
  openListConfig?: OpenListAccountPayload
}

const props = withDefaults(
  defineProps<{
    visible: boolean
    mode: 'add' | 'edit'
    account?: CloudAccount | null
    loading?: boolean
    isMobile: boolean
    resetSeed?: number
  }>(),
  {
    account: null,
    loading: false,
    resetSeed: 0,
  },
)

const emit = defineEmits<{
  'update:visible': [value: boolean]
  'submit-add': [payload: AddAccountSubmitPayload]
  'submit-edit': [payload: EditAccountSubmitPayload]
}>()

const defaultPinnedQrApp = pinnedBuiltInAppIDs[0]

const createDefaultNewAccountForm = () => ({
  type: '',
  name: '',
  base_url: '',
  username: '',
  password: '',
  token: '',
  auth_type: 'password',
  auth_mode: 'qr' as V115AuthMode,
  selected_qr_app: {
    appId: defaultPinnedQrApp.value,
    appName: defaultPinnedQrApp.appName,
  } as V115SelectedQrApp,
  selected_web_provider: defaultWebAuthProviderValue,
  custom_v115_app_id: '',
  custom_v115_app_name: '',
})

const createDefaultEditAccountForm = () => ({
  id: 0,
  source_type: '',
  auth_source_type: undefined as CloudAccount['auth_source_type'],
  base_url: '',
  username: '',
  password: '',
  token: '',
  auth_type: 'password',
  token_failed_reason: '',
  name: '',
  app_id: '',
  app_id_name: '',
})

const newAccountForm = ref(createDefaultNewAccountForm())
const editAccountForm = ref(createDefaultEditAccountForm())

const getOpenListAuthType = (account: CloudAccount): 'password' | 'token' => {
  if (account.auth_type === 'password' || account.auth_type === 'token') {
    return account.auth_type
  }
  return account.username && account.password ? 'password' : 'token'
}

const syncEditAccountForm = (account: CloudAccount) => {
  editAccountForm.value = {
    id: account.id,
    source_type: account.source_type,
    auth_source_type: account.auth_source_type,
    name: account.name,
    base_url: account.base_url,
    username: account.username,
    password: account.password || '',
    token: '',
    auth_type: getOpenListAuthType(account),
    token_failed_reason: account.token_failed_reason || '',
    app_id: account.app_id || '',
    app_id_name: account.app_id_name || '',
  }
}

watch(
  () => props.resetSeed,
  () => {
    if (props.mode === 'add') {
      newAccountForm.value = createDefaultNewAccountForm()
    }
  },
)

watch(
  [() => props.visible, () => props.account] as const,
  ([isVisible, account], [prevVisible, prevAccount]) => {
    if (props.mode !== 'edit' || !isVisible || !account) return
    if (!prevVisible || account !== prevAccount) {
      syncEditAccountForm(account)
    }
  },
  { immediate: true },
)

const dialogTitle = computed(() => {
  if (props.mode === 'add') return '添加账号'
  return editAccountForm.value.source_type === 'openlist' ? '编辑 OpenList 账号' : '编辑账号'
})

const canEditCustomAppName = computed(() =>
  isCustomV115App({
    source_type: editAccountForm.value.source_type,
    auth_source_type: editAccountForm.value.auth_source_type,
    app_id: editAccountForm.value.app_id,
  }),
)

const validateAccountName = (name: string): string | null => {
  const accountName = name.trim()
  if (!accountName) {
    return '请先填写账号备注'
  }
  if (Array.from(accountName).length > 64) {
    return '账号备注不能超过 64 个字符'
  }
  return null
}

const getAddAccountValidationMessage = (): string | null => {
  const form = newAccountForm.value
  const sourceType = form.type.trim()
  if (!sourceType) {
    return '请先选择网盘类型'
  }

  if (sourceType === 'openlist') {
    if (!form.base_url.trim()) {
      return '请先填写 OpenList 访问地址'
    }
    if (form.auth_type === 'token') {
      return form.token.trim() ? null : '请先填写 OpenList 令牌'
    }
    if (!form.username.trim()) {
      return '请先填写 OpenList 用户名'
    }
    if (!form.password.trim()) {
      return '请先填写 OpenList 密码'
    }
    return null
  }

  const nameError = validateAccountName(form.name)
  if (nameError) {
    return nameError
  }
  if (sourceType === '115' && form.auth_mode === 'qr') {
    const selectedAppId = (form.selected_qr_app?.appId ?? '').trim()
    if (!selectedAppId) {
      return '请选择 115 开放平台 APP ID'
    }
    if (selectedAppId === 'custom' && !form.custom_v115_app_id.trim()) {
      return '请填写自定义 APP ID'
    }
  }
  return null
}

const getOpenListUpdateValidationMessage = (): string | null => {
  const original = props.account
  if (!original || editAccountForm.value.source_type !== 'openlist') {
    return null
  }

  const originalAuthType = getOpenListAuthType(original)
  const targetAuthType = editAccountForm.value.auth_type
  if (targetAuthType === 'token' && originalAuthType !== 'token') {
    if (!editAccountForm.value.token.trim()) {
      return '切换为令牌认证时请填写新的令牌'
    }
  }
  if (targetAuthType === 'password' && originalAuthType !== 'password') {
    if (!editAccountForm.value.username.trim()) {
      return '切换为用户名密码认证时请填写用户名'
    }
    if (!editAccountForm.value.password.trim()) {
      return '切换为用户名密码认证时请填写密码'
    }
  }
  return null
}

const getEditAccountValidationMessage = (): string | null => {
  const nameError = validateAccountName(editAccountForm.value.name)
  if (nameError) {
    return nameError
  }
  if (editAccountForm.value.source_type === 'openlist') {
    if (!editAccountForm.value.base_url.trim()) {
      return '请先填写 OpenList 访问地址'
    }
    if (hasOpenListConfigChanged()) {
      return getOpenListUpdateValidationMessage()
    }
  }
  return null
}

const hasOpenListConfigChanged = (): boolean => {
  const original = props.account
  if (!original || editAccountForm.value.source_type !== 'openlist') {
    return false
  }
  return (
    editAccountForm.value.base_url !== original.base_url ||
    editAccountForm.value.auth_type !== getOpenListAuthType(original) ||
    editAccountForm.value.username !== original.username ||
    (editAccountForm.value.auth_type === 'token' && editAccountForm.value.token.trim() !== '') ||
    editAccountForm.value.password !== ''
  )
}

const { handleBeforeClose, createCancelHandler } = useDialogSubmitGuard(() => props.loading)

const handleVisibleUpdate = (value: boolean) => {
  if (!value && props.loading) return
  emit('update:visible', value)
}

const handleCancel = createCancelHandler(() => emit('update:visible', false))

const handleSubmit = () => {
  if (props.loading) return
  if (props.mode === 'add') {
    const validationMessage = getAddAccountValidationMessage()
    if (validationMessage) {
      ElMessage.warning(validationMessage)
      return
    }

    const data: CreateAccountPayload = {
      source_type: newAccountForm.value.type,
      name: newAccountForm.value.name,
    }
    if (newAccountForm.value.type === '115') {
      Object.assign(data, {
        ...buildV115CreatePayload({
          authMode: newAccountForm.value.auth_mode,
          selectedQrApp: newAccountForm.value.selected_qr_app,
          selectedWebProvider: newAccountForm.value.selected_web_provider,
          customAppId: newAccountForm.value.custom_v115_app_id,
          customAppName: newAccountForm.value.custom_v115_app_name,
        }),
      })
    }

    if (newAccountForm.value.type === 'openlist') {
      emit('submit-add', {
        kind: 'openlist',
        payload: {
          ...data,
          base_url: newAccountForm.value.base_url,
          auth_type: newAccountForm.value.auth_type,
          ...(newAccountForm.value.auth_type === 'token'
            ? { token: newAccountForm.value.token }
            : {
                username: newAccountForm.value.username,
                password: newAccountForm.value.password,
              }),
        },
      })
      return
    }

    emit('submit-add', {
      kind: 'standard',
      payload: data,
    })
    return
  }

  const editValidationMessage = getEditAccountValidationMessage()
  if (editValidationMessage) {
    ElMessage.warning(editValidationMessage)
    return
  }

  let openListConfig: OpenListAccountPayload | undefined
  if (hasOpenListConfigChanged()) {
    openListConfig = {
      id: editAccountForm.value.id,
      base_url: editAccountForm.value.base_url,
      auth_type: editAccountForm.value.auth_type,
      ...(editAccountForm.value.auth_type === 'token'
        ? { token: editAccountForm.value.token }
        : {
            username: editAccountForm.value.username,
            password: editAccountForm.value.password,
          }),
    }
  }

  emit('submit-edit', {
    id: editAccountForm.value.id,
    name: editAccountForm.value.name,
    ...(canEditCustomAppName.value ? { app_id_name: editAccountForm.value.app_id_name } : {}),
    openListConfig,
  })
}
</script>

<style scoped>
.account-form-hidden-submit {
  position: absolute;
  width: 0;
  height: 0;
  padding: 0;
  border: 0;
  overflow: hidden;
  clip-path: inset(50%);
}

.dialog-footer {
  display: flex;
  justify-content: flex-end;
  gap: 10px;
}
</style>
