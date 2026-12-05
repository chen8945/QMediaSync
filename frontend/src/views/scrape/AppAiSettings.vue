<template>
  <div class="main-content-container ai-settings-container">
    <PageHeader />

    <el-form ref="formRef" :model="formData" :rules="formRules" class="ai-form">
      <SettingSection
        title="模型与接口配置"
        description="配置兼容 OpenAI API 的模型服务地址、访问密钥和超时上限"
      >
        <SettingRow
          label="API 接口地址"
          prop="aiBaseUrl"
          description="例如：https://api.deepseek.com"
        >
          <el-input
            v-model="formData.aiBaseUrl"
            placeholder="留空使用默认值：https://api.siliconflow.cn"
            :disabled="loading"
            maxlength="255"
            class="setting-text-input"
          />
        </SettingRow>

        <SettingRow label="API Key" prop="aiApiKey" description="API 服务的访问密钥">
          <el-input
            v-model="formData.aiApiKey"
            placeholder="留空使用系统默认 Key；填写自己的更稳定"
            type="password"
            :disabled="loading"
            show-password
            maxlength="255"
            class="setting-text-input"
          />
        </SettingRow>

        <SettingRow
          label="模型名称"
          prop="aiModelName"
          description="可在硅基流动模型广场或模型提供商的 API 文档中查看"
        >
          <el-input
            v-model="formData.aiModelName"
            placeholder="留空使用默认值：deepseek-ai/DeepSeek-R1"
            :disabled="loading"
            maxlength="100"
            class="setting-text-input"
          />
        </SettingRow>

        <SettingRow
          label="请求超时时间"
          prop="ai_timeout"
          description="单次 AI 请求的最长等待时间，默认 120 秒。调小后更容易超时失败。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.ai_timeout"
              :disabled="loading"
              :min="5"
              :max="120"
              :step="1"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              size="large"
              :loading="testing"
              :disabled="loading || testing"
              :icon="Refresh"
              @click="testConnection"
            >
              测试连通性
            </el-button>
            <el-button
              type="primary"
              size="large"
              :loading="loading"
              :disabled="loading || testing || !settingsLoaded"
              :icon="Check"
              @click="saveSettings"
            >
              保存设置
            </el-button>
            <el-button
              v-if="!settingsLoaded"
              size="large"
              :loading="loading"
              :disabled="testing"
              @click="fetchAiSettings"
            >
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <!-- 初始读取失败状态显示 -->
    <SettingsFeedbackAlert :status="loadError" class="save-status" @close="loadError = null" />

    <div class="security-content">
      <div class="warning-section">
        <el-alert title="使用提示" type="warning" :closable="false" show-icon>
          <template #default>
            支持兼容 OpenAI API 的模型。<br />
            系统已内置硅基流动访问配置，使用量不高时可以全部留空，直接使用默认值<br />
            使用 AI 识别会消耗 Token 额度，请合理配置。
          </template>
        </el-alert>
      </div>
    </div>

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="loading"
      :save-disabled="!settingsLoaded || testing"
      @save="saveSettings"
      @discard="discardChanges"
    />
  </div>
</template>

<script setup lang="ts">
import {
  reactive,
  ref,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  useTemplateRef,
  watch,
} from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { Check, Refresh } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import {
  fetchAiSettings as getAiSettings,
  saveAiSettings,
  testAiConnection,
  scrapeSettingsPublicMessages,
} from '@/api/scrapeSettings'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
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

interface AiSettings {
  aiBaseUrl: string
  aiApiKey: string
  aiModelName: string
  ai_timeout: number
}

const saveScope = 'ai-settings:save'
const testScope = 'ai-settings:test'
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = ref(false)
const settingsLoaded = ref(false)
const testing = ref(false)
const loadError = ref<SettingsFeedback | null>(null)
const formRef = useTemplateRef<FormInstance>('formRef')
let mounted = true
let pageActive = true

// 表单数据
const formData = reactive<AiSettings>({
  aiBaseUrl: '',
  aiApiKey: '',
  aiModelName: '',
  ai_timeout: 120,
})
const { isDirty, markSaved, reset: resetDirty, discard } = useSettingsDirty(formData)

const discardChanges = () => {
  discard()
  formRef.value?.clearValidate()
}

// 动态表单验证规则
const formRules: FormRules = {
  aiApiKey: [
    {
      validator: (_rule, value: string, callback) => {
        const key = (value ?? '').trim()
        if (formData.aiModelName.trim() && !key) {
          callback(new Error('如果填写了模型名称，必须填写 API Key'))
          return
        }
        if (formData.aiBaseUrl.trim() && !key) {
          callback(new Error('如果填写了 API 接口地址，必须填写模型名称和 API Key'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  aiModelName: [
    {
      validator: (_rule, value: string, callback) => {
        if (formData.aiBaseUrl.trim() && !(value ?? '').trim()) {
          callback(new Error('如果填写了 API 接口地址，必须填写模型名称和 API Key'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
}

watch([() => formData.aiBaseUrl, () => formData.aiApiKey, () => formData.aiModelName], () => {
  formRef.value?.clearValidate(['aiApiKey', 'aiModelName'])
})

const clearNotifications = () => {
  closeSettingsNotification(saveScope)
  closeSettingsNotification(testScope)
}

// 页面挂载时获取当前设置
onMounted(async () => {
  await fetchAiSettings()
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

// 获取 AI 设置
async function fetchAiSettings() {
  if (loading.value || testing.value) return
  try {
    loading.value = true
    loadError.value = null
    closeSettingsNotification(saveScope)
    const settings = await getAiSettings(http)
    if (!pageActive) return
    formData.aiBaseUrl = settings.ai_base_url || ''
    formData.aiApiKey = settings.ai_api_key || ''
    formData.aiModelName = settings.ai_model_name || ''
    formData.ai_timeout = settings.ai_timeout || 120
    settingsLoaded.value = true
    markSaved()
  } catch (error) {
    if (!pageActive) return
    resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取 AI 设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取 AI 设置失败：', parsed.diagnostics)
    loadError.value = {
      title: '获取设置失败',
      type: 'error',
      description: parsed.message,
    }
  } finally {
    if (mounted) loading.value = false
  }
}

const buildSettingsPayload = () => ({
  ai_base_url: formData.aiBaseUrl,
  ai_api_key: formData.aiApiKey,
  ai_model_name: formData.aiModelName,
  ai_timeout: formData.ai_timeout,
})

// 保存 AI 设置
async function saveSettings() {
  if (!settingsLoaded.value || loading.value || testing.value) return
  if (!(await formRef.value?.validate().catch(() => false)) || !pageActive) return
  try {
    loading.value = true
    loadError.value = null
    closeSettingsNotification(saveScope)

    const payload = buildSettingsPayload()
    const result = await saveAiSettings(http, payload)
    if (!pageActive) return
    markSaved({
      aiBaseUrl: payload.ai_base_url,
      aiApiKey: payload.ai_api_key,
      aiModelName: payload.ai_model_name,
      ai_timeout: payload.ai_timeout,
    })

    notifySettingsFeedback(
      {
        title: result.warnings.length ? '设置已保存，尚未完全生效' : '保存成功',
        type: result.warnings.length ? 'warning' : 'success',
        description: result.warnings.length
          ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
          : result.message?.trim() || 'AI 识别设置已成功保存',
      },
      { scope: saveScope },
    )
  } catch (error) {
    if (!pageActive) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存 AI 设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存 AI 设置失败：', parsed.diagnostics)
    notifySettingsFeedback(
      { title: '保存失败', type: 'error', description: parsed.message },
      { scope: saveScope },
    )
  } finally {
    if (mounted) loading.value = false
  }
}

// 测试 AI 连通性
async function testConnection() {
  if (loading.value || testing.value) return
  if (!(await formRef.value?.validate().catch(() => false)) || !pageActive) return
  try {
    testing.value = true
    closeSettingsNotification(testScope)

    const result = await testAiConnection(http, buildSettingsPayload())
    if (!pageActive) return

    notifySettingsFeedback(
      {
        title: '测试成功',
        type: result.warnings.length ? 'warning' : 'success',
        description: result.warnings.length
          ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
          : result.message?.trim() || 'AI 识别连接测试成功',
      },
      { scope: testScope },
    )
  } catch (error) {
    if (!pageActive) return
    const parsed = parseHttpError(error, {
      fallbackMessage: 'AI 服务连通性测试失败，请检查设置',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('测试 AI 连通性失败：', parsed.diagnostics)
    notifySettingsFeedback(
      { title: '测试失败', type: 'error', description: parsed.message },
      { scope: testScope },
    )
  } finally {
    if (mounted) testing.value = false
  }
}
</script>

<style scoped>
.ai-form {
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
</style>
