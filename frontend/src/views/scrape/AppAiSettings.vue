<template>
  <div class="main-content-container ai-settings-container">
    <PageHeader />

    <section class="qms-card ai-card">
      <el-form
        :model="formData"
        :label-position="checkIsMobile ? 'top' : 'left'"
        :label-width="120"
        :rules="formRules"
        ref="formRef"
        class="ai-form"
      >
        <el-form-item label="API 接口地址" prop="aiBaseUrl">
          <el-input
            v-model="formData.aiBaseUrl"
            placeholder="留空使用默认值：https://api.siliconflow.cn"
            :disabled="loading"
            maxlength="255"
          />
          <div class="form-help">例如：https://api.deepseek.com</div>
        </el-form-item>

        <el-form-item label="API Key" prop="aiApiKey">
          <el-input
            v-model="formData.aiApiKey"
            placeholder="留空使用系统默认 Key；填写自己的更稳定"
            type="password"
            :disabled="loading"
            show-password
            maxlength="255"
          />
          <div class="form-help">API 服务的访问密钥</div>
        </el-form-item>

        <el-form-item label="模型名称" prop="aiModelName">
          <el-input
            v-model="formData.aiModelName"
            placeholder="留空使用默认值：deepseek-ai/DeepSeek-R1"
            :disabled="loading"
            maxlength="100"
          />
          <div class="form-help">可在硅基流动模型广场或模型提供商的 API 文档中查看</div>
        </el-form-item>

        <el-form-item label="请求超时时间" prop="ai_timeout">
          <el-input-number
            v-model="formData.ai_timeout"
            :disabled="loading"
            :min="5"
            :max="120"
            :step="1"
            style="width: 100%"
          />
          <div class="form-help">
            单次 AI 请求的最长等待时间，单位为秒，默认 120 秒。调小后更容易超时失败。
          </div>
        </el-form-item>

        <ResponsiveActionBar :is-mobile="checkIsMobile" class="settings-action-bar">
          <template #actions>
            <el-button
              type="primary"
              @click="testConnection"
              :loading="testing"
              :disabled="loading"
              size="large"
              :icon="Refresh"
            >
              测试连通性
            </el-button>
            <el-button
              type="success"
              @click="saveSettings"
              :loading="loading"
              :disabled="loading || !settingsLoaded"
              size="large"
              :icon="Check"
            >
              保存设置
            </el-button>
            <el-button v-if="!settingsLoaded" :loading="loading" @click="fetchAiSettings">
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </el-form>
    </section>

    <!-- 保存状态显示 -->
    <SettingsFeedbackAlert
      v-if="saveStatus"
      ref="saveFeedbackRef"
      :status="saveStatus"
      class="save-status"
      @close="clearSaveStatus"
    />

    <!-- 测试状态显示 -->
    <SettingsFeedbackAlert
      v-if="testStatus"
      ref="testFeedbackRef"
      :status="testStatus"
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
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, onMounted, onBeforeUnmount, computed, useTemplateRef } from 'vue'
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
import { useFeedbackScroll } from '@/composables/useFeedbackScroll'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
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
const { feedbackRef: saveFeedbackRef, revealFeedback: revealSaveFeedback } =
  useFeedbackScroll(saveStatus)
const { feedbackRef: testFeedbackRef, revealFeedback: revealTestFeedback } =
  useFeedbackScroll(testStatus)
const formRef = useTemplateRef<FormInstance>('formRef')
let saveStatusTimer: ReturnType<typeof setTimeout> | undefined
let testStatusTimer: ReturnType<typeof setTimeout> | undefined

const clearSaveStatusTimer = () => {
  clearTimeout(saveStatusTimer)
  saveStatusTimer = undefined
}

const clearTestStatusTimer = () => {
  clearTimeout(testStatusTimer)
  testStatusTimer = undefined
}

const clearSaveStatus = () => {
  clearSaveStatusTimer()
  saveStatus.value = null
}

const clearTestStatus = () => {
  clearTestStatusTimer()
  testStatus.value = null
}

onBeforeUnmount(() => {
  clearSaveStatusTimer()
  clearTestStatusTimer()
})

// 表单数据
const formData = reactive<AiSettings>({
  aiBaseUrl: '',
  aiApiKey: '',
  aiModelName: '',
  ai_timeout: 120,
})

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
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取 AI 设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取 AI 设置失败：', parsed.diagnostics)
    saveStatus.value = { title: '获取设置失败', type: 'error', description: parsed.message }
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

    const result = await saveAiSettings(http, buildSettingsPayload())

    saveStatus.value = {
      title: result.warnings.length ? '设置已保存，尚未完全生效' : '保存成功',
      type: result.warnings.length ? 'warning' : 'success',
      description: result.warnings.length
        ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
        : result.message?.trim() || 'AI 识别设置已成功保存',
    }
    void revealSaveFeedback()

    const status = saveStatus.value
    clearSaveStatusTimer()
    saveStatusTimer = setTimeout(() => {
      if (saveStatus.value === status) saveStatus.value = null
      saveStatusTimer = undefined
    }, 3000)
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存 AI 设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存 AI 设置失败：', parsed.diagnostics)
    saveStatus.value = { title: '保存失败', type: 'error', description: parsed.message }
    void revealSaveFeedback()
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

    const status = testStatus.value
    clearTestStatusTimer()
    testStatusTimer = setTimeout(() => {
      if (testStatus.value === status) testStatus.value = null
      testStatusTimer = undefined
    }, 5000)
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
    void revealTestFeedback()
  }
}
</script>

<style scoped>
.ai-settings-container {
  max-width: 820px;
}

.ai-card {
  padding: 20px 24px;
}

.ai-form {
  margin: 0;
}

.form-help {
  color: var(--qms-text-secondary);
  font-size: 12.5px;
  margin-top: 6px;
  line-height: 1.5;
}

.settings-action-bar {
  margin-top: 24px;
  padding: 0;
  border: 0;
  border-radius: 0;
  background: transparent;
  box-shadow: none;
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

@media (max-width: 768px) {
  .ai-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }
}
</style>
