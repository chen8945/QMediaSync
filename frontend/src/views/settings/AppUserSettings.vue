<template>
  <div class="main-content-container user-settings-container">
    <PageHeader />

    <section class="qms-card user-card">
      <el-form
        :model="formData"
        :label-position="checkIsMobile ? 'top' : 'left'"
        :label-width="90"
        class="user-form"
      >
        <el-form-item label="用户名" prop="username">
          <el-input
            v-model="formData.username"
            placeholder="请输入新的管理员用户名"
            :disabled="formDisabled"
            maxlength="20"
          />
          <div class="form-help">用户名长度必须在 3 到 20 个字符之间</div>
        </el-form-item>

        <el-form-item label="密码" prop="password">
          <el-input
            v-model="formData.password"
            placeholder="请输入管理员密码"
            type="password"
            :disabled="formDisabled"
            show-password
            maxlength="100"
          />
          <div class="form-help">密码长度至少 6 个字符</div>
        </el-form-item>

        <el-form-item label="确认密码" prop="confirmPassword">
          <el-input
            v-model="formData.confirmPassword"
            placeholder="请再次输入密码"
            type="password"
            :disabled="formDisabled"
            show-password
            maxlength="100"
          />
          <div class="form-help">请再次输入密码以确认</div>
        </el-form-item>

        <ResponsiveActionBar :is-mobile="checkIsMobile" class="settings-action-bar">
          <template #actions>
            <el-button
              type="primary"
              @click="saveSettings"
              :disabled="!canSubmit"
              :loading="saving"
              size="large"
              :icon="Check"
            >
              保存设置
            </el-button>
            <el-button
              v-if="!userLoaded"
              :loading="initialLoading"
              :disabled="saving"
              @click="loadCurrentUsername"
            >
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </el-form>
    </section>

    <!-- 保存状态显示 -->
    <SettingsFeedbackAlert :status="saveStatus" :closable="false" class="save-status" />
    <div class="security-content">
      <div class="warning-section">
        <el-alert title="重要提醒" type="warning" :closable="false" show-icon>
          <template #default>
            用户名或密码修改后，你需要重新登录。请记好新的用户名和密码。
          </template>
        </el-alert>
      </div>
    </div>
    <TwoFactorSettings />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="saving"
      :save-disabled="!canSubmit"
      @save="saveSettings"
      @discard="discard"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, shallowRef } from 'vue'
import { ElMessage } from 'element-plus'
import { Check } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import {
  changeUserCredentials,
  fetchCurrentUser,
  userSettingsPublicMessages,
} from '@/api/userSettings'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { useAuthStore } from '@/stores/auth'
import { useRouter } from 'vue-router'
import TwoFactorSettings from '@/components/user-settings/TwoFactorSettings.vue'
import { validatePassword, validateUsername } from '@/utils/userCredentials'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'
interface UserSettings {
  username: string
  password: string
  confirmPassword: string
}

const authStore = useAuthStore()
const router = useRouter()
const { isMobile: checkIsMobile } = useDeviceType()
const http = useHttpClient()
const initialCachedUsername = authStore.user?.username?.trim() || ''
const initialLoading = shallowRef(false)
const userLoaded = shallowRef(initialCachedUsername !== '')
const saving = shallowRef(false)
const saveStatus = shallowRef<SettingsFeedback | null>(null)
const originalUsername = shallowRef(initialCachedUsername)
let mounted = true

const formData = reactive<UserSettings>({
  username: initialCachedUsername,
  password: '',
  confirmPassword: '',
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

if (initialCachedUsername !== '') {
  markSaved({ username: initialCachedUsername, password: '', confirmPassword: '' })
}

const formDisabled = computed(() => initialLoading.value || saving.value || !userLoaded.value)

const hasCredentialChanges = computed(
  () => formData.username.trim() !== originalUsername.value || formData.password !== '',
)

const canSubmit = computed(
  () => userLoaded.value && !initialLoading.value && !saving.value && hasCredentialChanges.value,
)

// 表单验证
const validateForm = (): boolean => {
  const usernameError = validateUsername(formData.username)
  if (usernameError) {
    ElMessage.error(usernameError)
    return false
  }

  if (formData.password) {
    const passwordError = validatePassword(formData.password)
    if (passwordError) {
      ElMessage.error(passwordError)
      return false
    }
  }

  if (!formData.password && formData.confirmPassword) {
    ElMessage.error('请输入密码')
    return false
  }

  if (formData.password !== formData.confirmPassword) {
    ElMessage.error('两次输入的密码不一致')
    return false
  }

  return true
}

// 保存设置
const saveSettings = async () => {
  if (!canSubmit.value) {
    return
  }
  if (!validateForm()) {
    return
  }

  try {
    saving.value = true
    saveStatus.value = null

    const savedUsername = formData.username.trim()
    const result = await changeUserCredentials(http, {
      username: savedUsername,
      new_password: formData.password,
    })

    saveStatus.value = {
      title: result.message?.trim() || '用户设置已保存',
      type: result.warnings.length ? 'warning' : 'success',
      description: ['用户名和密码已更新，下次登录时请使用新的凭据', ...result.warnings].join('；'),
    }
    formData.username = savedUsername
    formData.confirmPassword = ''
    formData.password = ''
    originalUsername.value = savedUsername
    markSaved({ username: savedUsername, password: '', confirmPassword: '' })
    if (result.data === true) {
      authStore.clearAuth()
      const message = [result.message?.trim(), ...result.warnings, '已退出登录']
        .filter(Boolean)
        .join('；')
      if (result.warnings.length) ElMessage.warning(message)
      else ElMessage.success(message)
      void router.replace('/login')
    }
  } catch (error) {
    showSettingsError(error, '保存用户设置失败')
  } finally {
    saving.value = false
  }
}

const showSettingsError = (error: unknown, fallbackMessage: string, reveal = true) => {
  const failure = parseHttpError(error, {
    publicMessages: userSettingsPublicMessages,
    fallbackMessage,
  })
  if (!failure.shouldNotify) return
  console.error(fallbackMessage, failure.diagnostics)
  saveStatus.value = {
    title: fallbackMessage,
    type: 'error',
    description: failure.message,
    reveal,
  }
}

// 组件挂载时加载当前用户名
onMounted(() => {
  void loadCurrentUsername()
})

onBeforeUnmount(() => {
  mounted = false
})

// 加载当前用户名
const loadCurrentUsername = async () => {
  if (initialLoading.value) return
  saveStatus.value = null
  const cachedUsername = authStore.user?.username?.trim() || ''
  if (cachedUsername !== '') {
    formData.username = cachedUsername
    originalUsername.value = cachedUsername
    userLoaded.value = true
    markSaved({ username: originalUsername.value, password: '', confirmPassword: '' })
    return
  }

  initialLoading.value = true
  userLoaded.value = false
  try {
    const user = await fetchCurrentUser(http)
    if (!mounted) return
    const loadedUsername = user.username.trim()
    formData.username = loadedUsername
    originalUsername.value = loadedUsername
    userLoaded.value = true
    markSaved({ username: originalUsername.value, password: '', confirmPassword: '' })
  } catch (error) {
    if (!mounted) return
    userLoaded.value = false
    originalUsername.value = ''
    resetDirty()
    showSettingsError(error, '加载当前用户名失败', false)
  } finally {
    if (mounted) initialLoading.value = false
  }
}
</script>

<style scoped>
.user-settings-container {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.user-card {
  padding: 20px 24px;
}

.user-form {
  width: 100%;
}

.user-form .el-form-item {
  margin-bottom: 20px;
}

.form-help {
  font-size: 12.5px;
  color: var(--qms-text-secondary);
  margin-top: 6px;
  line-height: 1.45;
}

.settings-action-bar {
  margin-top: 16px;
  padding: 0;
  border: 0;
  border-radius: 0;
  background: transparent;
  box-shadow: none;
}

.security-content {
  font-size: 13.5px;
  line-height: 1.6;
}

.warning-section :deep(.el-alert) {
  border-radius: var(--qms-radius-inner);
}

@media (max-width: 768px) {
  .user-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }
}
</style>
