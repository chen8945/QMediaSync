<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef, useTemplateRef } from 'vue'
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
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { isAPIResponse } from '@/http/envelope'
import { parseHttpError, type ParsedHttpError } from '@/http/errors'
import type { APIFieldError, APIResponse } from '@/api/types'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'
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

const props = withDefaults(
  defineProps<{
    active?: boolean
  }>(),
  {
    active: true,
  },
)

const emit = defineEmits<{
  'status-change': [enabled: boolean]
}>()

const twoFactorScope = 'user-settings:2fa'
const readbackScope = 'user-settings:2fa:readback'
const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(
  [twoFactorScope, readbackScope],
  {
    isActive: () => props.active,
  },
)
const statusRequestGate = useActiveRequestGate()
const setupRequestGate = useActiveRequestGate()
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()

const enableFormRef = useTemplateRef<FormInstance>('enableFormRef')
const disableFormRef = useTemplateRef<FormInstance>('disableFormRef')

const twoFactorStatus = reactive<TwoFactorStatus>({
  enabled: false,
})
const statusLoading = shallowRef(false)
const statusLoaded = shallowRef(false)
const statusLoadFailed = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)
const twoFactorSetup = reactive<TwoFactorSetupData>({
  secret: '',
  otpauth_url: '',
})
const twoFactorEnableForm = reactive({
  currentPassword: '',
  enableCode: '',
})
const enableFieldErrors = reactive({
  currentPassword: '',
  enableCode: '',
})
const twoFactorDisableForm = reactive({
  password: '',
  totpCode: '',
})
const disableFieldErrors = reactive({
  password: '',
  totpCode: '',
})
const twoFactorLoading = shallowRef(false)
const twoFactorSubmitting = shallowRef(false)
const twoFactorQrCode = shallowRef('')

const statusDescription = computed(() => {
  if (!statusLoaded.value && statusLoadFailed.value && !statusLoading.value) {
    return '无法获取两步验证状态，请重试加载后再操作。'
  }
  if (!statusLoaded.value) {
    return '正在加载两步验证状态…'
  }
  return twoFactorStatus.enabled
    ? '已启用两步验证，登录时除密码外还需输入动态验证码。'
    : '未启用两步验证，生成配置并绑定验证器后即可启用。'
})

const enableRules: FormRules = {
  currentPassword: [{ required: true, message: '请输入当前密码', trigger: 'blur' }],
  enableCode: [{ required: true, message: '请输入动态验证码', trigger: 'blur' }],
}
const disableRules: FormRules = {
  password: [{ required: true, message: '请输入当前密码', trigger: 'blur' }],
  totpCode: [{ required: true, message: '请输入当前动态验证码', trigger: 'blur' }],
}

const clearEnableFieldErrors = () => {
  enableFieldErrors.currentPassword = ''
  enableFieldErrors.enableCode = ''
}

const clearDisableFieldErrors = () => {
  disableFieldErrors.password = ''
  disableFieldErrors.totpCode = ''
}

const extractFieldErrors = (failure: ParsedHttpError): APIFieldError[] => {
  const response = failure.response
  if (!response || !isAPIResponse(response)) return []
  const body = response.data as APIResponse<unknown>
  return Array.isArray(body.field_errors) ? body.field_errors : []
}

const localizeFieldMessage = (field: string, message: string): string =>
  userSettingsPublicMessages[`${field}：${message}`] ?? message

const reportError = (
  error: unknown,
  title: string,
  scope: typeof twoFactorScope | typeof readbackScope = twoFactorScope,
): ParsedHttpError => {
  const failure = parseHttpError(error, {
    publicMessages: userSettingsPublicMessages,
    fallbackMessage: title,
  })
  if (!failure.shouldNotify) return failure
  console.error(title, failure.diagnostics)
  notify(
    {
      title,
      type: 'error',
      description: failure.message,
    },
    { scope },
  )
  return failure
}

const loadTwoFactorStatus = async (afterMutation = false) => {
  if (!isMounted()) return
  if (!afterMutation && statusLoading.value) return
  const requestId = statusRequestGate.next()
  if (!afterMutation) {
    statusLoading.value = true
    loadError.value = null
  }
  try {
    const data = await fetchTwoFactorStatus(http)
    if (!statusRequestGate.isCurrent(requestId) || !isMounted()) return
    twoFactorStatus.enabled = data.enabled
    statusLoaded.value = true
    statusLoadFailed.value = false
    loadError.value = null
    emit('status-change', data.enabled)
  } catch (error) {
    if (!statusRequestGate.isCurrent(requestId) || !isMounted()) return
    if (afterMutation || statusLoaded.value) {
      reportError(error, '加载两步验证状态失败', afterMutation ? readbackScope : twoFactorScope)
    } else {
      statusLoadFailed.value = true
      const failure = parseHttpError(error, {
        publicMessages: userSettingsPublicMessages,
        fallbackMessage: '加载两步验证状态失败',
      })
      if (failure.shouldNotify) {
        console.error('加载两步验证状态失败', failure.diagnostics)
        loadError.value = {
          title: '加载两步验证状态失败',
          type: 'error',
          description: failure.message,
        }
      }
    }
  } finally {
    if (!afterMutation && statusRequestGate.isCurrent(requestId) && isMounted()) {
      statusLoading.value = false
    }
  }
}

const setupTwoFactor = async () => {
  if (
    !statusLoaded.value ||
    statusLoading.value ||
    twoFactorStatus.enabled ||
    twoFactorLoading.value ||
    twoFactorSubmitting.value
  )
    return
  close()
  const requestId = setupRequestGate.next()
  twoFactorLoading.value = true
  try {
    const data = await requestTwoFactorSetup(http)
    if (!setupRequestGate.isCurrent(requestId) || !isMounted() || twoFactorStatus.enabled) return
    const qrCodeModule = (await import('qrcode')) as QrCodeModule
    const toDataURL = qrCodeModule.default?.toDataURL ?? qrCodeModule.toDataURL
    const qrCode = await toDataURL(data.otpauth_url)
    if (!setupRequestGate.isCurrent(requestId) || !isMounted() || twoFactorStatus.enabled) return
    twoFactorSetup.secret = data.secret
    twoFactorSetup.otpauth_url = data.otpauth_url
    twoFactorQrCode.value = qrCode
    clearEnableFieldErrors()
  } catch (error) {
    if (!setupRequestGate.isCurrent(requestId) || !isMounted()) return
    const failure = reportError(error, '生成两步验证密钥失败')
    if (
      failure.diagnostics.status === 409 &&
      failure.diagnostics.errorCode === 'TWO_FACTOR_ALREADY_ENABLED'
    ) {
      twoFactorStatus.enabled = true
      emit('status-change', true)
    }
  } finally {
    if (setupRequestGate.isCurrent(requestId) && isMounted()) {
      twoFactorLoading.value = false
    }
  }
}

const enableTwoFactor = async () => {
  if (twoFactorSubmitting.value || twoFactorLoading.value) return
  clearEnableFieldErrors()
  const valid = await enableFormRef.value?.validate().catch(() => false)
  if (!valid || !isActive() || twoFactorSubmitting.value || twoFactorLoading.value) return
  close()
  twoFactorSubmitting.value = true
  try {
    const result = await requestTwoFactorEnable(http, {
      current_password: twoFactorEnableForm.currentPassword,
      totp_code: twoFactorEnableForm.enableCode.trim(),
    })
    if (!isMounted()) return
    setupRequestGate.invalidate()
    twoFactorLoading.value = false
    twoFactorEnableForm.currentPassword = ''
    twoFactorEnableForm.enableCode = ''
    clearEnableFieldErrors()
    twoFactorSetup.secret = ''
    twoFactorSetup.otpauth_url = ''
    twoFactorQrCode.value = ''
    enableFormRef.value?.clearValidate()
    twoFactorStatus.enabled = true
    emit('status-change', true)
    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '两步验证已启用',
        warningTitle: '两步验证已启用，存在提醒',
        fallbackMessage: '两步验证已成功启用',
      }),
      { scope: twoFactorScope },
    )
    await loadTwoFactorStatus(true)
  } catch (error) {
    if (!isMounted()) return
    const failure = reportError(error, '启用两步验证失败')
    for (const item of extractFieldErrors(failure)) {
      const msg = localizeFieldMessage(item.field, item.message)
      if (item.field === 'current_password') {
        enableFieldErrors.currentPassword = msg
      } else if (item.field === 'totp_code') {
        enableFieldErrors.enableCode = msg
      }
    }
    if (
      failure.diagnostics.errorCode === 'CURRENT_PASSWORD_INVALID' &&
      !enableFieldErrors.currentPassword
    ) {
      enableFieldErrors.currentPassword = failure.message
    } else if (
      failure.diagnostics.errorCode === 'TWO_FACTOR_CODE_INVALID' &&
      !enableFieldErrors.enableCode
    ) {
      enableFieldErrors.enableCode = failure.message
    } else if (
      failure.diagnostics.status === 409 &&
      failure.diagnostics.errorCode === 'TWO_FACTOR_ALREADY_ENABLED'
    ) {
      twoFactorEnableForm.currentPassword = ''
      twoFactorEnableForm.enableCode = ''
      twoFactorSetup.secret = ''
      twoFactorSetup.otpauth_url = ''
      twoFactorQrCode.value = ''
      twoFactorStatus.enabled = true
      emit('status-change', true)
    }
  } finally {
    if (isMounted()) twoFactorSubmitting.value = false
  }
}

const disableTwoFactor = async () => {
  if (twoFactorSubmitting.value) return
  clearDisableFieldErrors()
  const valid = await disableFormRef.value?.validate().catch(() => false)
  if (!valid || !isActive() || twoFactorSubmitting.value) return
  close()
  twoFactorSubmitting.value = true
  try {
    const result = await requestTwoFactorDisable(http, {
      password: twoFactorDisableForm.password,
      totp_code: twoFactorDisableForm.totpCode.trim(),
    })
    if (!isMounted()) return
    setupRequestGate.invalidate()
    twoFactorDisableForm.password = ''
    twoFactorDisableForm.totpCode = ''
    clearDisableFieldErrors()
    disableFormRef.value?.clearValidate()
    twoFactorStatus.enabled = false
    emit('status-change', false)
    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '两步验证已关闭',
        warningTitle: '两步验证已关闭，存在提醒',
        fallbackMessage: '两步验证已成功关闭',
      }),
      { scope: twoFactorScope },
    )
    await loadTwoFactorStatus(true)
  } catch (error) {
    if (!isMounted()) return
    const failure = reportError(error, '关闭两步验证失败')
    for (const item of extractFieldErrors(failure)) {
      const msg = localizeFieldMessage(item.field, item.message)
      if (item.field === 'password') {
        disableFieldErrors.password = msg
      } else if (item.field === 'totp_code') {
        disableFieldErrors.totpCode = msg
      }
    }
    if (
      failure.diagnostics.status === 409 &&
      failure.diagnostics.errorCode === 'TWO_FACTOR_NOT_ENABLED'
    ) {
      twoFactorDisableForm.password = ''
      twoFactorDisableForm.totpCode = ''
      twoFactorStatus.enabled = false
      emit('status-change', false)
    }
  } finally {
    if (isMounted()) twoFactorSubmitting.value = false
  }
}

onMounted(() => {
  void loadTwoFactorStatus()
})
</script>

<template>
  <div class="two-factor-section">
    <SettingSection
      title="两步验证"
      description="使用身份验证器应用生成的 6 位动态验证码保护管理员登录"
    >
      <SettingRow label="当前状态" :description="statusDescription">
        <div class="two-factor-status-control">
          <el-tag
            v-if="!statusLoaded && statusLoadFailed && !statusLoading"
            type="danger"
            effect="light"
            round
          >
            加载失败
          </el-tag>
          <el-tag v-else-if="!statusLoaded" type="info" effect="light" round> 加载中… </el-tag>
          <el-tag v-else :type="twoFactorStatus.enabled ? 'success' : 'info'" effect="light" round>
            {{ twoFactorStatus.enabled ? '已启用' : '未启用' }}
          </el-tag>
          <el-button
            v-if="!statusLoaded && statusLoadFailed"
            :loading="statusLoading"
            @click="loadTwoFactorStatus()"
          >
            重试加载
          </el-button>
          <el-button
            v-else-if="statusLoaded && !twoFactorStatus.enabled"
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
        v-if="statusLoaded && !twoFactorStatus.enabled && twoFactorQrCode"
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
          label="当前密码"
          prop="currentPassword"
          :error="enableFieldErrors.currentPassword"
          description="启用两步验证前需要验证当前管理员密码。"
        >
          <el-input
            v-model="twoFactorEnableForm.currentPassword"
            :disabled="twoFactorSubmitting || twoFactorLoading"
            type="password"
            show-password
            autocomplete="current-password"
            aria-label="当前密码"
            placeholder="请输入当前密码"
            class="setting-text-input"
            @input="enableFieldErrors.currentPassword = ''"
          />
        </SettingRow>

        <SettingRow
          label="动态验证码"
          prop="enableCode"
          :error="enableFieldErrors.enableCode"
          description="输入验证器当前显示的 6 位数字验证码以确认启用。"
        >
          <el-input
            v-model="twoFactorEnableForm.enableCode"
            :disabled="twoFactorSubmitting || twoFactorLoading"
            aria-label="动态验证码"
            placeholder="输入动态验证码确认启用"
            maxlength="6"
            inputmode="numeric"
            class="setting-text-input qms-tabular"
            @input="enableFieldErrors.enableCode = ''"
          />
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :icon="CircleCheck"
              :loading="twoFactorSubmitting"
              :disabled="twoFactorSubmitting || twoFactorLoading"
              @click="enableTwoFactor"
            >
              启用两步验证
            </el-button>
          </template>
        </ResponsiveActionBar>
      </el-form>

      <el-form
        v-else-if="statusLoaded && twoFactorStatus.enabled"
        ref="disableFormRef"
        :model="twoFactorDisableForm"
        :rules="disableRules"
        hide-required-asterisk
        @submit.prevent="disableTwoFactor"
      >
        <SettingRow
          label="当前密码"
          prop="password"
          :error="disableFieldErrors.password"
          description="关闭两步验证前需要验证当前管理员密码。"
        >
          <el-input
            v-model="twoFactorDisableForm.password"
            :disabled="twoFactorSubmitting"
            type="password"
            show-password
            autocomplete="current-password"
            aria-label="当前密码"
            placeholder="当前密码"
            class="setting-text-input"
            @input="disableFieldErrors.password = ''"
          />
        </SettingRow>

        <SettingRow
          label="当前动态验证码"
          prop="totpCode"
          :error="disableFieldErrors.totpCode"
          description="输入验证器当前显示的 6 位动态验证码。"
        >
          <el-input
            v-model="twoFactorDisableForm.totpCode"
            :disabled="twoFactorSubmitting"
            aria-label="当前动态验证码"
            placeholder="当前动态验证码"
            maxlength="6"
            inputmode="numeric"
            class="setting-text-input qms-tabular"
            @input="disableFieldErrors.totpCode = ''"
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

    <SettingsFeedbackAlert
      :status="loadError"
      class="two-factor-load-error"
      @close="loadError = null"
    />
  </div>
</template>

<style scoped>
.two-factor-status-control {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
}

.two-factor-load-error {
  margin-top: 16px;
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
  flex: 1 1 180px;
  min-width: 0;
}

@media (max-width: 768px) {
  .two-factor-secret-row {
    max-width: none;
  }
}
</style>
