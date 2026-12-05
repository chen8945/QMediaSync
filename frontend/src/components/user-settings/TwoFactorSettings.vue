<script setup lang="ts">
import { onMounted, reactive, shallowRef } from 'vue'
import { ElMessage } from 'element-plus'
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
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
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

const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()

const twoFactorStatus = reactive<TwoFactorStatus>({
  enabled: false,
})
const twoFactorSetup = reactive<TwoFactorSetupData>({
  secret: '',
  otpauth_url: '',
})
const twoFactorEnableCode = shallowRef('')
const twoFactorDisableForm = reactive({
  password: '',
  totpCode: '',
})
const twoFactorLoading = shallowRef(false)
const twoFactorSubmitting = shallowRef(false)
const twoFactorQrCode = shallowRef('')

const reportError = (error: unknown, fallbackMessage: string) => {
  notifyHttpError(error, fallbackMessage, {
    publicMessages: userSettingsPublicMessages,
    fallbackMessage,
  })
}

const loadTwoFactorStatus = async () => {
  try {
    const data = await fetchTwoFactorStatus(http)
    twoFactorStatus.enabled = data.enabled
  } catch (error) {
    reportError(error, '加载两步验证状态失败')
  }
}

const setupTwoFactor = async () => {
  if (twoFactorLoading.value || twoFactorSubmitting.value) return
  twoFactorLoading.value = true
  try {
    const data = await requestTwoFactorSetup(http)
    const qrCodeModule = (await import('qrcode')) as QrCodeModule
    const toDataURL = qrCodeModule.default?.toDataURL ?? qrCodeModule.toDataURL
    const qrCode = await toDataURL(data.otpauth_url)
    twoFactorSetup.secret = data.secret
    twoFactorSetup.otpauth_url = data.otpauth_url
    twoFactorQrCode.value = qrCode
  } catch (error) {
    reportError(error, '生成两步验证密钥失败')
  } finally {
    twoFactorLoading.value = false
  }
}

const enableTwoFactor = async () => {
  if (twoFactorSubmitting.value) return
  if (!twoFactorEnableCode.value) {
    ElMessage.error('请输入动态验证码')
    return
  }
  twoFactorSubmitting.value = true
  try {
    const result = await requestTwoFactorEnable(http, twoFactorEnableCode.value)
    showOperationResult(result, '两步验证已启用')
    twoFactorEnableCode.value = ''
    twoFactorSetup.secret = ''
    twoFactorSetup.otpauth_url = ''
    twoFactorQrCode.value = ''
    await loadTwoFactorStatus()
  } catch (error) {
    reportError(error, '启用两步验证失败')
  } finally {
    twoFactorSubmitting.value = false
  }
}

const disableTwoFactor = async () => {
  if (twoFactorSubmitting.value) return
  if (!twoFactorDisableForm.password || !twoFactorDisableForm.totpCode) {
    ElMessage.error('请输入当前密码和当前动态验证码')
    return
  }
  twoFactorSubmitting.value = true
  try {
    const result = await requestTwoFactorDisable(http, {
      password: twoFactorDisableForm.password,
      totp_code: twoFactorDisableForm.totpCode,
    })
    showOperationResult(result, '两步验证已关闭')
    twoFactorDisableForm.password = ''
    twoFactorDisableForm.totpCode = ''
    await loadTwoFactorStatus()
  } catch (error) {
    reportError(error, '关闭两步验证失败')
  } finally {
    twoFactorSubmitting.value = false
  }
}

onMounted(() => {
  loadTwoFactorStatus()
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

    <template v-if="!twoFactorStatus.enabled && twoFactorQrCode">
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

      <SettingRow label="动态验证码" description="输入验证器当前显示的 6 位数字验证码以确认启用。">
        <el-input
          v-model="twoFactorEnableCode"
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
            :icon="CircleCheck"
            :loading="twoFactorSubmitting"
            :disabled="twoFactorSubmitting"
            @click="enableTwoFactor"
          >
            启用两步验证
          </el-button>
        </template>
      </ResponsiveActionBar>
    </template>

    <template v-else-if="twoFactorStatus.enabled">
      <SettingRow label="当前密码" description="关闭两步验证前需要验证当前管理员密码。">
        <el-input
          v-model="twoFactorDisableForm.password"
          type="password"
          show-password
          aria-label="当前密码"
          placeholder="当前密码"
          class="two-factor-input"
        />
      </SettingRow>

      <SettingRow label="当前动态验证码" description="输入验证器当前显示的 6 位动态验证码。">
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
            :icon="Lock"
            :loading="twoFactorSubmitting"
            :disabled="twoFactorSubmitting"
            @click="disableTwoFactor"
          >
            关闭两步验证
          </el-button>
        </template>
      </ResponsiveActionBar>
    </template>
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
