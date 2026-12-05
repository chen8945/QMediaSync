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
              :loading="testing"
              :disabled="loading"
              :icon="Refresh"
              @click="testConnection"
            >
              测试连通性
            </el-button>
            <el-button
              type="primary"
              :loading="loading"
              :disabled="loading || !settingsLoaded"
              :icon="Check"
              @click="saveSettings"
            >
              保存设置
            </el-button>
            <el-button v-if="!settingsLoaded" :loading="loading" @click="fetchAiSettings">
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <!-- 保存状态显示 -->
    <SettingsFeedbackAlert
      :status="saveStatus"
      :auto-close-ms="3000"
      class="save-status"
      @close="clearSaveStatus"
    />

    <!-- 测试状态显示 -->
    <SettingsFeedbackAlert
      :status="testStatus"
      :auto-close-ms="5000"
      class="test-status"
      @close="clearTestStatus"
    />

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
      :save-disabled="!settingsLoaded"
      @save="saveSettings"
      @discard="discardChanges"
    />
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, onMounted, computed, useTemplateRef } from 'vue'
import { ElMessage, type FormInstance } from 'element-plus'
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
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'

interface AiSettings {
  aiBaseUrl: string
  aiApiKey: string
  aiModelName: string
  ai_timeout: number
}

const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = ref(false)
const settingsLoaded = ref(false)
const testing = ref(false)
const saveStatus = ref<SettingsFeedback | null>(null)
const testStatus = ref<SettingsFeedback | null>(null)
const formRef = useTemplateRef<FormInstance>('formRef')

const clearSaveStatus = () => {
  saveStatus.value = null
}

const clearTestStatus = () => {
  testStatus.value = null
}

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
const formRules = computed(() => {
  return {
    aiBaseUrl: [
      {
        message: '请输入 API 接口地址',
        trigger: 'blur',
      },
    ],
    aiApiKey: [
      {
        message: '请输入 API Key',
        trigger: 'blur',
      },
    ],
    aiModelName: [
      {
        message: '请输入模型名称',
        trigger: 'blur',
      },
    ],
  }
})

// 页面挂载时获取当前设置
onMounted(async () => {
  await fetchAiSettings()
})

// 获取 AI 设置
async function fetchAiSettings() {
  if (loading.value) return
  try {
    loading.value = true
    clearSaveStatus()
    const settings = await getAiSettings(http)
    formData.aiBaseUrl = settings.ai_base_url || ''
    formData.aiApiKey = settings.ai_api_key || ''
    formData.aiModelName = settings.ai_model_name || ''
    formData.ai_timeout = settings.ai_timeout || 120
    settingsLoaded.value = true
    markSaved()
  } catch (error) {
    resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取 AI 设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取 AI 设置失败：', parsed.diagnostics)
    saveStatus.value = {
      title: '获取设置失败',
      type: 'error',
      description: parsed.message,
      reveal: false,
    }
  } finally {
    loading.value = false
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
  if (!settingsLoaded.value || loading.value) return
  if (!(await formRef.value?.validate().catch(() => false))) return
  try {
    if (formData.aiModelName && !formData.aiApiKey) {
      ElMessage.error('如果填写了模型名称，必须填写 API Key')
      return
    }
    if (formData.aiBaseUrl && (!formData.aiApiKey || !formData.aiModelName)) {
      ElMessage.error('如果填写了 API 接口地址，必须填写模型名称和 API Key')
      return
    }
    loading.value = true
    clearSaveStatus()

    const payload = buildSettingsPayload()
    const result = await saveAiSettings(http, payload)
    markSaved({
      aiBaseUrl: payload.ai_base_url,
      aiApiKey: payload.ai_api_key,
      aiModelName: payload.ai_model_name,
      ai_timeout: payload.ai_timeout,
    })

    saveStatus.value = {
      title: result.warnings.length ? '设置已保存，尚未完全生效' : '保存成功',
      type: result.warnings.length ? 'warning' : 'success',
      description: result.warnings.length
        ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
        : result.message?.trim() || 'AI 识别设置已成功保存',
    }
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存 AI 设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存 AI 设置失败：', parsed.diagnostics)
    saveStatus.value = { title: '保存失败', type: 'error', description: parsed.message }
  } finally {
    loading.value = false
  }
}

// 测试 AI 连通性
async function testConnection() {
  if (!(await formRef.value?.validate().catch(() => false))) return
  try {
    testing.value = true
    clearTestStatus()

    const result = await testAiConnection(http, buildSettingsPayload())

    testStatus.value = {
      title: '测试成功',
      type: result.warnings.length ? 'warning' : 'success',
      description: result.warnings.length
        ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
        : result.message?.trim() || 'AI 识别连接测试成功',
    }
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: 'AI 服务连通性测试失败，请检查设置',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('测试 AI 连通性失败：', parsed.diagnostics)
    testStatus.value = { title: '测试失败', type: 'error', description: parsed.message }
  } finally {
    testing.value = false
  }
}
</script>

<style scoped>
.ai-settings-container {
  max-width: 820px;
}

.ai-form {
  margin: 0;
}

.setting-text-input {
  width: 340px;
  max-width: 100%;
}

.setting-number-control {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.setting-number-input {
  width: 148px;
}

.field-unit {
  font-size: 13px;
  color: var(--qms-text-secondary);
  white-space: nowrap;
}

.save-status,
.test-status {
  margin-top: 16px;
}

.security-content {
  margin-top: 20px;
}

.warning-section :deep(.el-alert) {
  border-radius: var(--qms-radius-inner);
}

@media (max-width: 1024px) {
  .setting-text-input {
    width: 260px;
  }
}

@media (max-width: 640px) {
  .setting-text-input {
    width: 100%;
  }

  .setting-number-control {
    width: 100%;
  }

  .setting-number-input {
    flex: 1 1 0;
    width: auto;
    min-width: 0;
  }
}
</style>
