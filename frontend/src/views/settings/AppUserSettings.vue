<template>
  <div class="main-content-container user-settings-container">
    <PageHeader />

    <el-form :model="formData" class="user-form">
      <SettingSection title="管理员账号" description="修改后台登录用户名或管理员密码">
        <SettingRow
          label="用户名"
          prop="username"
          description="用户名长度必须在 3 到 20 个字符之间"
        >
          <el-input
            v-model="formData.username"
            placeholder="请输入新的管理员用户名"
            :disabled="formDisabled"
            maxlength="20"
            class="setting-text-input"
          />
        </SettingRow>

        <SettingRow label="密码" prop="password" description="密码长度至少 6 个字符">
          <el-input
            v-model="formData.password"
            placeholder="请输入管理员密码"
            type="password"
            :disabled="formDisabled"
            show-password
            maxlength="100"
            class="setting-text-input"
          />
        </SettingRow>

        <SettingRow label="确认密码" prop="confirmPassword" description="请再次输入密码以确认">
          <el-input
            v-model="formData.confirmPassword"
            placeholder="请再次输入密码"
            type="password"
            :disabled="formDisabled"
            show-password
            maxlength="100"
            class="setting-text-input"
          />
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              :disabled="!canSubmit"
              :loading="saving"
              :icon="Check"
              @click="saveSettings"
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

    <TwoFactorSettings class="two-factor-block" />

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
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import {
  closeSettingsNotification,
  notifySettingsFeedback,
  type SettingsFeedback,
} from '@/utils/settingsFeedback'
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
const loadError = shallowRef<SettingsFeedback | null>(null)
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
  closeSettingsNotification('user-settings')
  if (!validateForm()) {
    return
  }

  try {
    saving.value = true

    const savedUsername = formData.username.trim()
    const result = await changeUserCredentials(http, {
      username: savedUsername,
      new_password: formData.password,
    })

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
    } else {
      notifySettingsFeedback(
        {
          title: result.message?.trim() || '用户设置已保存',
          type: result.warnings.length ? 'warning' : 'success',
          description: ['用户名和密码已更新，下次登录时请使用新的凭据', ...result.warnings].join(
            '；',
          ),
        },
        { scope: 'user-settings' },
      )
    }
  } catch (error) {
    const failure = parseHttpError(error, {
      publicMessages: userSettingsPublicMessages,
      fallbackMessage: '保存用户设置失败',
    })
    if (!failure.shouldNotify) return
    console.error('保存用户设置失败', failure.diagnostics)
    notifySettingsFeedback(
      {
        title: '保存用户设置失败',
        type: 'error',
        description: failure.message,
      },
      { scope: 'user-settings' },
    )
  } finally {
    saving.value = false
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
  loadError.value = null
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
    if (mounted) initialLoading.value = false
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

.warning-section :deep(.el-alert) {
  border-radius: var(--qms-radius-inner);
}

.two-factor-block {
  margin-top: 20px;
}
</style>
