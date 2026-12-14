<template>
  <div class="main-content-container user-settings-container">
    <PageHeader v-if="!embedded" />

    <el-form
      ref="formRef"
      :model="formData"
      :rules="formRules"
      scroll-to-error
      class="user-form"
      @submit.prevent="saveSettings"
    >
      <SettingSection title="管理员账号" description="修改后台登录用户名或管理员密码">
        <SettingRow
          label="用户名"
          prop="username"
          :error="serverFieldErrors.username"
          description="用户名长度必须在 3 到 20 个字符之间"
        >
          <el-input
            v-model="formData.username"
            placeholder="请输入新的管理员用户名"
            aria-label="用户名"
            :disabled="formDisabled"
            maxlength="20"
            class="setting-text-input"
            @input="serverFieldErrors.username = ''"
          />
        </SettingRow>

        <SettingRow
          label="当前密码"
          prop="currentPassword"
          :error="serverFieldErrors.currentPassword"
          description="修改用户名或密码前，需要验证当前管理员密码"
        >
          <el-input
            v-model="formData.currentPassword"
            placeholder="请输入当前管理员密码"
            aria-label="当前密码"
            type="password"
            autocomplete="current-password"
            :disabled="formDisabled"
            show-password
            maxlength="100"
            class="setting-text-input"
            @input="serverFieldErrors.currentPassword = ''"
          />
        </SettingRow>

        <SettingRow
          label="新密码"
          prop="password"
          :error="serverFieldErrors.password"
          description="留空则不修改密码；如需修改，长度至少 6 个字符且不超过 72 字节，不能是纯数字或纯字母"
        >
          <el-input
            v-model="formData.password"
            placeholder="请输入新的管理员密码（留空不修改）"
            aria-label="新密码"
            type="password"
            autocomplete="new-password"
            :disabled="formDisabled"
            show-password
            maxlength="72"
            class="setting-text-input"
            @input="serverFieldErrors.password = ''"
          />
        </SettingRow>

        <SettingRow label="确认新密码" prop="confirmPassword" description="请再次输入新密码以确认">
          <el-input
            v-model="formData.confirmPassword"
            placeholder="请再次输入密码"
            aria-label="确认新密码"
            type="password"
            autocomplete="new-password"
            :disabled="formDisabled"
            show-password
            maxlength="72"
            class="setting-text-input"
          />
        </SettingRow>

        <SettingRow
          v-if="twoFactorEnabled"
          label="两步验证码"
          prop="totpCode"
          :error="serverFieldErrors.totpCode"
          description="当前账号已启用两步验证，请输入验证器显示的 6 位动态验证码"
        >
          <el-input
            v-model="formData.totpCode"
            placeholder="请输入 6 位动态验证码"
            aria-label="两步验证码"
            :disabled="formDisabled"
            maxlength="6"
            inputmode="numeric"
            class="setting-text-input qms-tabular"
            @input="serverFieldErrors.totpCode = ''"
          />
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :disabled="!canSubmit"
              :loading="saving"
              :icon="Check"
              @click="saveSettings"
            >
              保存设置
            </el-button>
            <el-button
              v-if="!userLoaded"
              size="large"
              :loading="initialLoading"
              :disabled="saving"
              @click="loadCurrentUsername"
            >
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <!-- 用户名加载失败显示 -->
    <SettingsFeedbackAlert :status="loadError" class="save-status" @close="loadError = null" />

    <div class="security-content">
      <div class="warning-section">
        <el-alert title="重要提醒" type="warning" :closable="false" show-icon>
          <template #default>
            用户名或密码修改后，你需要重新登录。请记好新的用户名和密码。
          </template>
        </el-alert>
      </div>
    </div>

    <TwoFactorSettings
      :active="props.active"
      class="two-factor-block"
      @status-change="handleTwoFactorStatusChange"
    />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="saving"
      :save-disabled="!canSubmit"
      @save="saveSettings"
      @discard="discardChanges"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef, useTemplateRef } from 'vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { Check } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import { isAPIResponse } from '@/http/envelope'
import { parseHttpError, type ParsedHttpError } from '@/http/errors'
import type { APIFieldError, APIResponse } from '@/api/types'
import {
  changeUserCredentials,
  fetchCurrentUser,
  fetchTwoFactorStatus,
  userSettingsPublicMessages,
  type ChangeUserCredentialsPayload,
} from '@/api/userSettings'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { useAuthStore } from '@/stores/auth'
import { useRouter } from 'vue-router'
import TwoFactorSettings from '@/components/user-settings/TwoFactorSettings.vue'
import { validatePassword, validateUsername } from '@/utils/userCredentials'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import type { SettingsFeedback } from '@/utils/settingsFeedback'

interface UserSettings {
  username: string
  currentPassword: string
  password: string
  confirmPassword: string
  totpCode: string
}

const props = withDefaults(
  defineProps<{
    embedded?: boolean
    active?: boolean
  }>(),
  {
    embedded: false,
    active: true,
  },
)

const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(['user-settings'], {
  isActive: () => props.active,
})
const userLoadGate = useActiveRequestGate()
const twoFactorGate = useActiveRequestGate()
const authStore = useAuthStore()
const router = useRouter()
const { isMobile: checkIsMobile } = useDeviceType()
const http = useHttpClient()
const initialCachedUsername = authStore.user?.username?.trim() || ''
const initialLoading = shallowRef(false)
const userLoaded = shallowRef(initialCachedUsername !== '')
const twoFactorEnabled = shallowRef(false)
const saving = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)
const formRef = useTemplateRef<FormInstance>('formRef')

const formData = reactive<UserSettings>({
  username: initialCachedUsername,
  currentPassword: '',
  password: '',
  confirmPassword: '',
  totpCode: '',
})

const serverFieldErrors = reactive({
  username: '',
  currentPassword: '',
  password: '',
  totpCode: '',
})

const clearServerFieldErrors = () => {
  serverFieldErrors.username = ''
  serverFieldErrors.currentPassword = ''
  serverFieldErrors.password = ''
  serverFieldErrors.totpCode = ''
}

const createBaseline = (username: string): UserSettings => ({
  username,
  currentPassword: '',
  password: '',
  confirmPassword: '',
  totpCode: '',
})

const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard,
} = useSettingsDirty(formData, {
  normalize: (value) => ({
    username: value.username.trim(),
    password: value.password,
  }),
})

const discardChanges = () => {
  if (discard()) {
    clearServerFieldErrors()
    formRef.value?.clearValidate()
  }
}

if (initialCachedUsername !== '') {
  markSaved(createBaseline(initialCachedUsername))
}

const formDisabled = computed(() => initialLoading.value || saving.value || !userLoaded.value)

const canSubmit = computed(
  () => userLoaded.value && !initialLoading.value && !saving.value && isDirty.value,
)

const formRules: FormRules = {
  username: [
    {
      validator: (_rule, value: string, callback) => {
        const usernameError = validateUsername(value ?? '')
        callback(usernameError ? new Error(usernameError) : undefined)
      },
      trigger: 'blur',
    },
  ],
  currentPassword: [
    {
      validator: (_rule, value: string, callback) => {
        if (!value) {
          callback(new Error('请输入当前密码'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  password: [
    {
      validator: (_rule, value: string, callback) => {
        if (value) {
          const passwordError = validatePassword(value)
          callback(passwordError ? new Error(passwordError) : undefined)
          return
        }
        if (formData.confirmPassword) {
          callback(new Error('请输入密码'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  confirmPassword: [
    {
      validator: (_rule, value: string, callback) => {
        if (formData.password !== (value ?? '')) {
          callback(new Error('两次输入的密码不一致'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  totpCode: [
    {
      validator: (_rule, value: string, callback) => {
        if (twoFactorEnabled.value && !(value ?? '').trim()) {
          callback(new Error('请输入两步验证码'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
}

const extractFieldErrors = (failure: ParsedHttpError): APIFieldError[] => {
  const response = failure.response
  if (!response || !isAPIResponse(response)) return []
  const body = response.data as APIResponse<unknown>
  return Array.isArray(body.field_errors) ? body.field_errors : []
}

const localizeFieldMessage = (field: string, message: string): string =>
  userSettingsPublicMessages[`${field}：${message}`] ?? message

const applyServerFieldErrors = (failure: ParsedHttpError) => {
  for (const item of extractFieldErrors(failure)) {
    const localized = localizeFieldMessage(item.field, item.message)
    if (item.field === 'username') {
      serverFieldErrors.username = localized
    } else if (item.field === 'current_password') {
      serverFieldErrors.currentPassword = localized
    } else if (item.field === 'new_password') {
      serverFieldErrors.password = localized
    } else if (item.field === 'totp_code') {
      twoFactorEnabled.value = true
      serverFieldErrors.totpCode = localized
    }
  }
  const errorCode = failure.diagnostics.errorCode
  if (errorCode === 'CURRENT_PASSWORD_INVALID' && !serverFieldErrors.currentPassword) {
    serverFieldErrors.currentPassword = failure.message
  } else if (errorCode === 'TWO_FACTOR_CODE_REQUIRED') {
    twoFactorEnabled.value = true
    if (!serverFieldErrors.totpCode) {
      serverFieldErrors.totpCode = '请输入两步验证码'
    }
  } else if (errorCode === 'TWO_FACTOR_CODE_INVALID') {
    twoFactorEnabled.value = true
    if (!serverFieldErrors.totpCode) {
      serverFieldErrors.totpCode = failure.message
    }
  }
}

const handleTwoFactorStatusChange = (enabled: boolean) => {
  twoFactorEnabled.value = enabled
  if (!enabled) {
    formData.totpCode = ''
    serverFieldErrors.totpCode = ''
    formRef.value?.clearValidate('totpCode')
  }
}

// 保存设置
const saveSettings = async () => {
  if (!canSubmit.value) {
    return
  }
  clearServerFieldErrors()
  const valid = await formRef.value?.validate().catch(() => false)
  if (!valid || !isActive()) {
    return
  }
  close()

  try {
    saving.value = true

    const savedUsername = formData.username.trim()
    const payload: ChangeUserCredentialsPayload = {
      username: savedUsername,
      current_password: formData.currentPassword,
      new_password: formData.password,
      ...(twoFactorEnabled.value ? { totp_code: formData.totpCode.trim() } : {}),
    }
    const result = await changeUserCredentials(http, payload)
    if (!isMounted()) return

    formData.username = savedUsername
    formData.currentPassword = ''
    formData.password = ''
    formData.confirmPassword = ''
    formData.totpCode = ''
    clearServerFieldErrors()
    markSaved(createBaseline(savedUsername))
    formRef.value?.clearValidate()
    if (result.data === true) {
      authStore.clearAuth()
      const message = [result.message?.trim(), ...result.warnings, '已退出登录']
        .filter(Boolean)
        .join('；')
      if (result.warnings.length) ElMessage.warning(message)
      else ElMessage.success(message)
      void router.replace('/login')
    } else {
      notify({
        title: result.message?.trim() || '用户设置已保存',
        type: result.warnings.length ? 'warning' : 'success',
        description: ['用户名和密码已更新，下次登录时请使用新的凭据', ...result.warnings].join(
          '；',
        ),
      })
    }
  } catch (error) {
    if (!isMounted()) return
    const failure = parseHttpError(error, {
      publicMessages: userSettingsPublicMessages,
      fallbackMessage: '保存用户设置失败',
    })
    if (!failure.shouldNotify) return
    console.error('保存用户设置失败', failure.diagnostics)
    applyServerFieldErrors(failure)
    const title =
      failure.kind === 'rate-limit'
        ? '操作过于频繁'
        : failure.diagnostics.status === 409
          ? '凭据未发生变更'
          : '保存用户设置失败'
    notify({
      title,
      type: 'error',
      description: failure.message,
    })
  } finally {
    if (isMounted()) saving.value = false
  }
}

// 加载两步验证状态以决定是否展示验证码输入框
const loadTwoFactorStatus = async () => {
  const requestId = twoFactorGate.next()
  try {
    const data = await fetchTwoFactorStatus(http)
    if (!twoFactorGate.isCurrent(requestId) || !isMounted()) return
    if (data && typeof data.enabled === 'boolean') {
      handleTwoFactorStatusChange(data.enabled)
    }
  } catch {
    // 2FA 状态查询失败不阻塞管理员用户名读取；若实际启用 2FA，提交时后端仍会校验并引导输入验证码。
  }
}

// 组件挂载时加载当前用户名与两步验证状态
onMounted(() => {
  void loadCurrentUsername()
  void loadTwoFactorStatus()
})

// 加载当前用户名
const loadCurrentUsername = async () => {
  if (initialLoading.value) return
  loadError.value = null
  const cachedUsername = authStore.user?.username?.trim() || ''
  if (cachedUsername !== '') {
    formData.username = cachedUsername
    userLoaded.value = true
    markSaved(createBaseline(cachedUsername))
    return
  }

  const requestId = userLoadGate.next()
  initialLoading.value = true
  userLoaded.value = false
  try {
    const user = await fetchCurrentUser(http)
    if (!userLoadGate.isCurrent(requestId) || !isMounted()) return
    const loadedUsername = user.username.trim()
    formData.username = loadedUsername
    userLoaded.value = true
    markSaved(createBaseline(loadedUsername))
  } catch (error) {
    if (!userLoadGate.isCurrent(requestId) || !isMounted()) return
    userLoaded.value = false
    resetDirty()
    const failure = parseHttpError(error, {
      publicMessages: userSettingsPublicMessages,
      fallbackMessage: '加载当前用户名失败',
    })
    if (!failure.shouldNotify) return
    console.error('加载当前用户名失败', failure.diagnostics)
    loadError.value = {
      title: '加载当前用户名失败',
      type: 'error',
      description: failure.message,
    }
  } finally {
    if (userLoadGate.isCurrent(requestId) && isMounted()) initialLoading.value = false
  }
}
</script>

<style scoped>
.user-form {
  margin: 0;
}

.save-status {
  margin-top: 16px;
}

.security-content {
  margin-top: 20px;
}

.two-factor-block {
  margin-top: 20px;
}
</style>
