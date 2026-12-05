<script setup lang="ts">
import {
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  reactive,
  shallowRef,
  useTemplateRef,
} from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { Key, CircleCheck, Lock } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import {
  fetchTwoFactorStatus,
  setupTwoFactor as requestTwoFactorSetup,
  enableTwoFactor as requestTwoFactorEnable,
  disableTwoFactor as requestTwoFactorDisable,
  userSettingsPublicMessages,
} from '@/api/userSettings'
import { useDeviceType } from '@/composables/useDeviceType'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import { parseHttpError } from '@/http/errors'
import { closeSettingsNotification, notifySettingsFeedback } from '@/utils/settingsFeedback'
import type * as QRCodeNamespace from 'qrcode'

type QrCodeModule = typeof QRCodeNamespace & {
  default?: Partial<typeof QRCodeNamespace>
}

interface TwoFactorStatus {
  enabled: boolean
}

interface TwoFactorSetupData {
  secret: string
  otpauth_url: string
}

const twoFactorScope = 'user-settings:2fa'
const readbackScope = 'user-settings:2fa:readback'
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
let mounted = true
let pageActive = true

const enableFormRef = useTemplateRef<FormInstance>('enableFormRef')
const disableFormRef = useTemplateRef<FormInstance>('disableFormRef')

const twoFactorStatus = reactive<TwoFactorStatus>({
  enabled: false,
})
const twoFactorSetup = reactive<TwoFactorSetupData>({
  secret: '',
  otpauth_url: '',
})
const twoFactorEnableForm = reactive({
  enableCode: '',
})
const twoFactorDisableForm = reactive({
  password: '',
  totpCode: '',
})
const twoFactorLoading = shallowRef(false)
const twoFactorSubmitting = shallowRef(false)
const twoFactorQrCode = shallowRef('')

const enableRules: FormRules = {
  enableCode: [{ required: true, message: '请输入动态验证码', trigger: 'blur' }],
}
const disableRules: FormRules = {
  password: [{ required: true, message: '请输入当前密码', trigger: 'blur' }],
  totpCode: [{ required: true, message: '请输入当前动态验证码', trigger: 'blur' }],
}

const clearNotifications = () => {
  closeSettingsNotification(twoFactorScope)
  closeSettingsNotification(readbackScope)
}

const reportError = (error: unknown, title: string, scope = twoFactorScope) => {
  const failure = parseHttpError(error, {
    publicMessages: userSettingsPublicMessages,
    fallbackMessage: title,
  })
  if (!failure.shouldNotify) return
  console.error(title, failure.diagnostics)
  notifySettingsFeedback(
    {
      title,
      type: 'error',
      description: failure.message,
    },
    { scope },
  )
}

const loadTwoFactorStatus = async (afterMutation = false) => {
  try {
    const data = await fetchTwoFactorStatus(http)
    if (!pageActive) return
    twoFactorStatus.enabled = data.enabled
  } catch (error) {
    if (!pageActive) return
    reportError(error, '加载两步验证状态失败', afterMutation ? readbackScope : twoFactorScope)
  }
}

const setupTwoFactor = async () => {
  if (twoFactorLoading.value || twoFactorSubmitting.value) return
  clearNotifications()
  twoFactorLoading.value = true
  try {
    const data = await requestTwoFactorSetup(http)
    if (!pageActive) return
    const qrCodeModule = (await import('qrcode')) as QrCodeModule
    const toDataURL = qrCodeModule.default?.toDataURL ?? qrCodeModule.toDataURL
    const qrCode = await toDataURL(data.otpauth_url)
    if (!pageActive) return
    twoFactorSetup.secret = data.secret
    twoFactorSetup.otpauth_url = data.otpauth_url
    twoFactorQrCode.value = qrCode
  } catch (error) {
    if (!pageActive) return
    reportError(error, '生成两步验证密钥失败')
  } finally {
    if (mounted) twoFactorLoading.value = false
  }
}

const enableTwoFactor = async () => {
  if (twoFactorSubmitting.value) return
  const valid = enableFormRef.value?.validate
    ? await enableFormRef.value.validate().catch(() => false)
    : Boolean(twoFactorEnableForm.enableCode)
  if (!valid || !pageActive) return
  clearNotifications()
  twoFactorSubmitting.value = true
  try {
    const result = await requestTwoFactorEnable(http, twoFactorEnableForm.enableCode)
    if (!pageActive) return
    notifySettingsFeedback(
      {
        title: result.warnings.length ? '两步验证已启用，存在提醒' : '两步验证已启用',
        type: result.warnings.length ? 'warning' : 'success',
        description: result.warnings.length
          ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
          : result.message?.trim() || '两步验证已成功启用',
      },
      { scope: twoFactorScope },
    )
    twoFactorEnableForm.enableCode = ''
    twoFactorSetup.secret = ''
    twoFactorSetup.otpauth_url = ''
    twoFactorQrCode.value = ''
    enableFormRef.value?.clearValidate()
    await loadTwoFactorStatus(true)
  } catch (error) {
    if (!pageActive) return
    reportError(error, '启用两步验证失败')
  } finally {
    if (mounted) twoFactorSubmitting.value = false
  }
}

const disableTwoFactor = async () => {
  if (twoFactorSubmitting.value) return
  const valid = disableFormRef.value?.validate
    ? await disableFormRef.value.validate().catch(() => false)
    : Boolean(twoFactorDisableForm.password && twoFactorDisableForm.totpCode)
  if (!valid || !pageActive) return
  clearNotifications()
  twoFactorSubmitting.value = true
  try {
    const result = await requestTwoFactorDisable(http, {
      password: twoFactorDisableForm.password,
      totp_code: twoFactorDisableForm.totpCode,
    })
    if (!pageActive) return
    notifySettingsFeedback(
      {
        title: result.warnings.length ? '两步验证已关闭，存在提醒' : '两步验证已关闭',
        type: result.warnings.length ? 'warning' : 'success',
        description: result.warnings.length
          ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
          : result.message?.trim() || '两步验证已成功关闭',
      },
      { scope: twoFactorScope },
    )
    twoFactorDisableForm.password = ''
    twoFactorDisableForm.totpCode = ''
    disableFormRef.value?.clearValidate()
    await loadTwoFactorStatus(true)
  } catch (error) {
    if (!pageActive) return
    reportError(error, '关闭两步验证失败')
  } finally {
    if (mounted) twoFactorSubmitting.value = false
  }
}

onMounted(() => {
  void loadTwoFactorStatus()
})

onActivated(() => {
  pageActive = true
})

onDeactivated(() => {
  pageActive = false
  clearNotifications()
})

onBeforeUnmount(() => {
  mounted = false
  pageActive = false
  clearNotifications()
})
</script>

<template>
  <SettingSection
    title="两步验证"
    description="使用身份验证器应用生成的 6 位动态验证码保护管理员登录"
    class="two-factor-section"
  >
    <SettingRow
      label="当前状态"
      :description="
        twoFactorStatus.enabled
          ? '已启用两步验证，登录时除密码外还需输入动态验证码。'
          : '未启用两步验证，生成配置并绑定验证器后即可启用。'
      "
    >
      <div class="two-factor-status-control">
        <el-tag :type="twoFactorStatus.enabled ? 'success' : 'info'" effect="light" round>
          {{ twoFactorStatus.enabled ? '已启用' : '未启用' }}
        </el-tag>
        <el-button
          v-if="!twoFactorStatus.enabled"
          type="primary"
          :icon="Key"
          :loading="twoFactorLoading"
          :disabled="twoFactorSubmitting"
          @click="setupTwoFactor"
        >
          生成配置
        </el-button>
      </div>
    </SettingRow>

    <el-form
      v-if="!twoFactorStatus.enabled && twoFactorQrCode"
      ref="enableFormRef"
      :model="twoFactorEnableForm"
      :rules="enableRules"
      hide-required-asterisk
      @submit.prevent="enableTwoFactor"
    >
      <SettingRow
        label="扫码或复制密钥"
        layout="stacked"
        description="使用身份验证器应用扫描下方二维码，或手动复制密钥完成添加。"
      >
        <div class="two-factor-bind">
          <img :src="twoFactorQrCode" alt="TOTP QR Code" class="two-factor-qr" />
          <div class="two-factor-secret-row">
            <el-input
              v-model="twoFactorSetup.secret"
              readonly
              aria-label="两步验证密钥"
              class="two-factor-secret-input qms-mono"
            />
            <CopyTextButton
              :text="twoFactorSetup.secret"
              icon-only
              success-message="两步验证密钥已复制到剪贴板"
              aria-label="复制两步验证密钥"
              size="default"
              type="default"
              :link="false"
            />
          </div>
        </div>
      </SettingRow>

      <SettingRow
        label="动态验证码"
        prop="enableCode"
        description="输入验证器当前显示的 6 位数字验证码以确认启用。"
      >
        <el-input
          v-model="twoFactorEnableForm.enableCode"
          aria-label="动态验证码"
          placeholder="输入动态验证码确认启用"
          maxlength="6"
          inputmode="numeric"
          class="two-factor-input qms-tabular"
        />
      </SettingRow>

      <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
        <template #actions>
          <el-button
            type="primary"
            size="large"
            :icon="CircleCheck"
            :loading="twoFactorSubmitting"
            :disabled="twoFactorSubmitting"
            @click="enableTwoFactor"
          >
            启用两步验证
          </el-button>
        </template>
      </ResponsiveActionBar>
    </el-form>

    <el-form
      v-else-if="twoFactorStatus.enabled"
      ref="disableFormRef"
      :model="twoFactorDisableForm"
      :rules="disableRules"
      hide-required-asterisk
      @submit.prevent="disableTwoFactor"
    >
      <SettingRow
        label="当前密码"
        prop="password"
        description="关闭两步验证前需要验证当前管理员密码。"
      >
        <el-input
          v-model="twoFactorDisableForm.password"
          type="password"
          show-password
          aria-label="当前密码"
          placeholder="当前密码"
          class="two-factor-input"
        />
      </SettingRow>

      <SettingRow
        label="当前动态验证码"
        prop="totpCode"
        description="输入验证器当前显示的 6 位动态验证码。"
      >
        <el-input
          v-model="twoFactorDisableForm.totpCode"
          aria-label="当前动态验证码"
          placeholder="当前动态验证码"
          maxlength="6"
          inputmode="numeric"
          class="two-factor-input qms-tabular"
        />
      </SettingRow>

      <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
        <template #actions>
          <el-button
            type="danger"
            size="large"
            :icon="Lock"
            :loading="twoFactorSubmitting"
            :disabled="twoFactorSubmitting"
            @click="disableTwoFactor"
          >
            关闭两步验证
          </el-button>
        </template>
      </ResponsiveActionBar>
    </el-form>
  </SettingSection>
</template>

<style scoped>
.two-factor-status-control {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
}

.two-factor-bind {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 12px;
  width: 100%;
}

.two-factor-qr {
  width: 180px;
  height: 180px;
  padding: 8px;
  box-sizing: border-box;
  background: #ffffff;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
}

.two-factor-secret-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  width: 100%;
  max-width: 460px;
}

.two-factor-secret-input {
  flex: 1 1 220px;
  min-width: 0;
}

.two-factor-input {
  width: 340px;
  max-width: 100%;
}

@media (max-width: 1024px) {
  .two-factor-input {
    width: 260px;
  }
}

@media (max-width: 640px) {
  .two-factor-secret-row {
    max-width: none;
  }

  .two-factor-input {
    width: 100%;
  }
}
</style>
