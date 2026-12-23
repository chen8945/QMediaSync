<template>
  <div class="main-content-container ai-settings-container">
    <PageHeader v-if="!embedded" />

    <el-form
      ref="formRef"
      :model="formData"
      :rules="formRules"
      scroll-to-error
      class="ai-form"
      @submit.prevent="saveSettings"
    >
      <SettingSection
        title="模型与接口配置"
        description="配置全局默认 AI 识别模式、接口协议、代理与模型连接参数"
      >
        <SettingRow
          label="默认识别模式"
          prop="enableAi"
          :error="serverFieldErrors.enableAi"
          description="刮削目录选择“跟随全局”时生效。辅助识别优先按常规规则解析，失败时再调用 AI；强制使用始终仅用 AI 识别且不回退常规规则，必须配置自定义接口与密钥。"
        >
          <el-segmented
            v-model="formData.enableAi"
            :options="AI_MODE_OPTIONS"
            :disabled="loading"
            class="qms-segmented--natural"
            aria-label="默认识别模式"
          />
        </SettingRow>

        <SettingRow
          label="接口协议"
          prop="aiProtocol"
          :error="serverFieldErrors.aiProtocol"
          description="按所选模型服务商支持的协议选择；切换协议后请核对下方接口地址与模型名称"
        >
          <el-select
            v-model="formData.aiProtocol"
            aria-label="接口协议"
            :disabled="loading"
            class="setting-text-input"
          >
            <el-option
              v-for="option in AI_PROTOCOL_OPTIONS"
              :key="option.value"
              :label="option.label"
              :value="option.value"
            />
          </el-select>
        </SettingRow>

        <SettingRow
          label="使用系统代理"
          prop="aiEnableProxy"
          description="开启后，AI 识别与连通性测试将通过系统出站代理发送请求"
        >
          <el-switch
            v-model="formData.aiEnableProxy"
            aria-label="使用系统代理"
            :disabled="loading"
          />
          <template #extra>
            <p class="proxy-hint-extra">
              如需配置或调整系统出站代理，可前往
              <router-link to="/settings/operations#network">系统运维 → 网络代理</router-link>
            </p>
          </template>
        </SettingRow>

        <SettingRow
          label="API 接口地址"
          prop="aiBaseUrl"
          :error="serverFieldErrors.aiBaseUrl"
          :description="activeProtocolMeta.baseUrlDescription"
        >
          <el-input
            v-model="formData.aiBaseUrl"
            inputmode="url"
            autocomplete="off"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            :placeholder="activeProtocolMeta.baseUrlPlaceholder"
            :disabled="loading"
            maxlength="255"
            class="setting-url-input qms-mono"
          />
        </SettingRow>

        <SettingRow
          label="API Key"
          prop="aiApiKey"
          :error="serverFieldErrors.aiApiKey"
          :description="apiKeyDescription"
        >
          <el-input
            v-model="formData.aiApiKey"
            :placeholder="apiKeyPlaceholder"
            type="password"
            autocomplete="new-password"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            :disabled="loading"
            show-password
            maxlength="255"
            class="setting-text-input qms-mono"
          />
        </SettingRow>

        <SettingRow
          label="模型名称"
          prop="aiModelName"
          :error="serverFieldErrors.aiModelName"
          :description="activeProtocolMeta.modelDescription"
        >
          <el-input
            v-model="formData.aiModelName"
            autocomplete="off"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            :placeholder="activeProtocolMeta.modelPlaceholder"
            :disabled="loading"
            maxlength="128"
            class="setting-text-input qms-mono"
          />
        </SettingRow>

        <SettingRow
          label="请求超时时间"
          prop="ai_timeout_seconds"
          :error="serverFieldErrors.ai_timeout_seconds"
          :description="`单次 AI 请求的最长等待时间，范围 ${AI_TIMEOUT_LIMITS.min}–${AI_TIMEOUT_LIMITS.max} 秒，默认 ${AI_TIMEOUT_LIMITS.default} 秒。调小后更容易超时失败。`"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.ai_timeout_seconds"
              :disabled="loading"
              :min="AI_TIMEOUT_LIMITS.min"
              :max="AI_TIMEOUT_LIMITS.max"
              :step="1"
              :precision="0"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="提示词配置"
        description="留空时使用系统内置默认提示词，也可填写自定义提示词覆盖默认行为"
      >
        <SettingRow
          layout="stacked"
          label="自定义提示词"
          prop="aiPrompt"
          :error="serverFieldErrors.aiPrompt"
          description="用于指导 AI 从文件名提取影视名称与年份；清空并保存后将恢复使用系统内置提示词"
        >
          <el-input
            v-model="formData.aiPrompt"
            type="textarea"
            :rows="4"
            maxlength="2000"
            placeholder="留空将使用系统内置默认提示词"
            :disabled="loading"
            class="setting-wide-input"
          />
          <template #extra>
            <div class="prompt-extra">
              <span v-if="!formData.aiPrompt.trim()" class="prompt-default-hint">
                当前将使用内置默认提示词：{{ DEFAULT_BUILTIN_PROMPT }}
              </span>
              <el-button
                v-else
                link
                type="primary"
                size="small"
                :disabled="loading"
                @click="clearCustomPrompt"
              >
                恢复默认提示词
              </el-button>
            </div>
          </template>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              native-type="submit"
              size="large"
              :loading="loading"
              :disabled="loading || testing || !settingsLoaded"
              :icon="Check"
              @click.prevent="saveSettings"
            >
              保存设置
            </el-button>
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
    <SettingsFeedbackAlert
      :status="loadError"
      class="save-status qms-settings-save-status"
      @close="loadError = null"
    />

    <div class="security-content">
      <div class="warning-section">
        <el-alert title="使用提示" type="info" :closable="false" show-icon>
          <template #default>
            支持 OpenAI Chat Completions、OpenAI Responses、Anthropic Messages（Claude）与 Google
            Gemini 四种接口协议。<br />
            在「辅助识别 + OpenAI Chat」模式下，接口地址、API Key
            和模型名称全部留空时可使用系统内置默认配置（默认模型
            Qwen/Qwen2.5-7B-Instruct）；切换至「强制使用」或其他协议时，须完整填写自定义接口地址、API
            Key 与模型名称。<br />
            使用 AI 识别会消耗模型服务商额度，请合理配置模式与超时时间。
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
import { computed, nextTick, onMounted, reactive, ref, useTemplateRef, watch } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { Check, Refresh } from '@element-plus/icons-vue'
import { AI_TIMEOUT_LIMITS } from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { extractFieldErrors, parseHttpError, type ParsedHttpError } from '@/http/errors'
import {
  fetchAiSettings as getAiSettings,
  saveAiSettings,
  testAiConnection,
  scrapeSettingsPublicMessages,
  type AiAction,
  type AiProtocol,
  type AiSettings as AiSettingsPayload,
} from '@/api/scrapeSettings'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'

const AI_MODE_OPTIONS = [
  { label: '禁用', value: 'off' },
  { label: '辅助识别', value: 'assist' },
  { label: '强制使用', value: 'enforce' },
]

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

interface AiProtocolMeta {
  value: AiProtocol
  label: string
  baseUrlPlaceholder: string
  modelPlaceholder: string
  baseUrlDescription: string
  modelDescription: string
}

const DEFAULT_BUILTIN_PROMPT =
  '从文件名中提取电影名称和年份；名称中不能包含点、下划线、横杠、斜杠等特殊字符'

const AI_PROTOCOL_OPTIONS: readonly AiProtocolMeta[] = [
  {
    value: 'openai_chat',
    label: 'OpenAI Chat Completions（兼容绝大多数平台）',
    baseUrlPlaceholder: 'https://api.siliconflow.cn',
    modelPlaceholder: 'Qwen/Qwen2.5-7B-Instruct',
    baseUrlDescription:
      '例如 https://api.openai.com 或 https://api.deepseek.com；辅助模式下三项均留空时默认使用 https://api.siliconflow.cn',
    modelDescription:
      '可在模型服务商文档查看；辅助模式下三项均留空时默认使用 Qwen/Qwen2.5-7B-Instruct',
  },
  {
    value: 'openai_responses',
    label: 'OpenAI Responses API',
    baseUrlPlaceholder: 'https://api.openai.com',
    modelPlaceholder: 'gpt-4o-mini',
    baseUrlDescription: '填写接口基础地址，例如 https://api.openai.com（会自动补全 /v1/responses）',
    modelDescription: '填写支持 Responses API 的模型名称，例如 gpt-4o-mini',
  },
  {
    value: 'anthropic_messages',
    label: 'Anthropic Messages（Claude）',
    baseUrlPlaceholder: 'https://api.anthropic.com',
    modelPlaceholder: 'claude-3-5-haiku-latest',
    baseUrlDescription:
      '填写接口基础地址，例如 https://api.anthropic.com（会自动补全 /v1/messages）',
    modelDescription: '填写 Claude 模型名称，例如 claude-3-5-haiku-latest',
  },
  {
    value: 'gemini',
    label: 'Google Gemini API',
    baseUrlPlaceholder: 'https://generativelanguage.googleapis.com',
    modelPlaceholder: 'gemini-2.5-flash',
    baseUrlDescription:
      '填写接口基础地址，例如 https://generativelanguage.googleapis.com（会自动补全接口路径）',
    modelDescription: '填写 Gemini 模型名称，例如 gemini-2.5-flash',
  },
] as const

interface AiSettingsForm {
  enableAi: AiAction
  aiProtocol: AiProtocol
  aiEnableProxy: boolean
  aiBaseUrl: string
  aiApiKey: string
  aiModelName: string
  aiPrompt: string
  ai_timeout_seconds: number
}

type AiServerErrorField =
  | 'enableAi'
  | 'aiProtocol'
  | 'aiBaseUrl'
  | 'aiApiKey'
  | 'aiModelName'
  | 'aiPrompt'
  | 'ai_timeout_seconds'

const backendFieldMap: Record<string, AiServerErrorField> = {
  enable_ai: 'enableAi',
  ai_protocol: 'aiProtocol',
  ai_base_url: 'aiBaseUrl',
  ai_api_key: 'aiApiKey',
  ai_model_name: 'aiModelName',
  ai_prompt: 'aiPrompt',
  ai_timeout_seconds: 'ai_timeout_seconds',
}

const backendFieldRequiredMessageMap: Record<string, string> = {
  enable_ai: '请选择默认识别模式',
  ai_protocol: '请选择接口协议',
  ai_base_url: '请填写 API 接口地址',
  ai_api_key: '请填写 API Key',
  ai_model_name: '请填写模型名称',
  ai_prompt: '请填写自定义提示词',
  ai_timeout_seconds: '请填写请求超时时间',
}

const normalizeAiAction = (value?: string): AiAction =>
  value === 'off' || value === 'assist' || value === 'enforce' ? value : 'assist'

const normalizeAiProtocol = (value?: string): AiProtocol =>
  value === 'openai_chat' ||
  value === 'openai_responses' ||
  value === 'anthropic_messages' ||
  value === 'gemini'
    ? value
    : 'openai_chat'

const normalizeAiTimeout = (value?: number): number => {
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) {
    return AI_TIMEOUT_LIMITS.default
  }
  return Math.min(AI_TIMEOUT_LIMITS.max, Math.max(AI_TIMEOUT_LIMITS.min, Math.trunc(value)))
}

const saveScope = 'ai-settings:save'
const testScope = 'ai-settings:test'
const { isMounted, isActive, close, notify } = useScopedSettingsFeedback([saveScope, testScope], {
  isActive: () => props.active,
})

const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = ref(false)
const settingsLoaded = ref(false)
const testing = ref(false)
const loadError = ref<SettingsFeedback | null>(null)
const formRef = useTemplateRef<FormInstance>('formRef')
const validationMode = ref<'save' | 'test'>('save')

// 表单数据
const formData = reactive<AiSettingsForm>({
  enableAi: 'assist',
  aiProtocol: 'openai_chat',
  aiEnableProxy: false,
  aiBaseUrl: '',
  aiApiKey: '',
  aiModelName: '',
  aiPrompt: '',
  ai_timeout_seconds: AI_TIMEOUT_LIMITS.default,
})

const serverFieldErrors = reactive<Record<AiServerErrorField, string>>({
  enableAi: '',
  aiProtocol: '',
  aiBaseUrl: '',
  aiApiKey: '',
  aiModelName: '',
  aiPrompt: '',
  ai_timeout_seconds: '',
})

const clearServerFieldErrors = (fields?: AiServerErrorField[]): boolean => {
  const keys = fields ?? (Object.keys(serverFieldErrors) as AiServerErrorField[])
  let cleared = false
  for (const key of keys) {
    if (serverFieldErrors[key]) {
      serverFieldErrors[key] = ''
      cleared = true
    }
  }
  return cleared
}

const applyServerFieldErrors = (failure: ParsedHttpError) => {
  for (const item of extractFieldErrors(failure)) {
    const formField = backendFieldMap[item.field]
    if (!formField) continue
    const compositeKey = `${item.field}：${item.message}`
    const localized = Object.hasOwn(scrapeSettingsPublicMessages, compositeKey)
      ? scrapeSettingsPublicMessages[compositeKey]!
      : item.message === '必须填写'
        ? (backendFieldRequiredMessageMap[item.field] ?? '请填写必填项')
        : item.message
    serverFieldErrors[formField] = localized
  }
}

const activeProtocolMeta = computed<AiProtocolMeta>(
  () =>
    AI_PROTOCOL_OPTIONS.find((item) => item.value === formData.aiProtocol) ??
    AI_PROTOCOL_OPTIONS[0]!,
)

const canUseBuiltinDefault = computed(
  () => formData.enableAi !== 'enforce' && formData.aiProtocol === 'openai_chat',
)

const apiKeyPlaceholder = computed(() =>
  canUseBuiltinDefault.value ? '留空使用系统内置默认 Key' : '请输入 API Key',
)

const apiKeyDescription = computed(() =>
  canUseBuiltinDefault.value
    ? 'API 服务的访问密钥；辅助模式下使用 OpenAI Chat 且接口地址、API Key 和模型名称均留空时可使用内置默认配置，填写自己的更稳定'
    : '当前识别模式或接口协议不支持内置默认配置，请填写自己的 API Key',
)

const { isDirty, markSaved, reset: resetDirty, discard } = useSettingsDirty(formData)

const discardChanges = () => {
  discard()
  clearServerFieldErrors()
  formRef.value?.clearValidate()
}

const clearCustomPrompt = () => {
  formData.aiPrompt = ''
}

const requiresCustomCredentials = (mode: 'save' | 'test'): boolean => {
  if (formData.enableAi === 'enforce') return true
  if (formData.aiProtocol !== 'openai_chat') {
    return mode === 'test' || formData.enableAi !== 'off'
  }
  return false
}

const customCredentialRequiredMessage = (fieldLabel: string): string =>
  formData.enableAi === 'enforce'
    ? `强制使用模式下不支持内置默认配置，请填写 ${fieldLabel}`
    : `当前接口协议不支持内置默认配置，请填写 ${fieldLabel}`

// 动态表单验证规则
const formRules: FormRules = {
  aiBaseUrl: [
    {
      validator: (_rule, value: string, callback) => {
        const url = (value ?? '').trim()
        if (!url) {
          if (requiresCustomCredentials(validationMode.value)) {
            callback(new Error(customCredentialRequiredMessage('API 接口地址')))
            return
          }
          if (formData.aiApiKey.trim() || formData.aiModelName.trim()) {
            callback(new Error('填写自定义配置时，必须同时填写 API 接口地址'))
            return
          }
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  aiApiKey: [
    {
      validator: (_rule, value: string, callback) => {
        const key = (value ?? '').trim()
        if (!key) {
          if (requiresCustomCredentials(validationMode.value)) {
            callback(new Error(customCredentialRequiredMessage('API Key')))
            return
          }
          if (formData.aiModelName.trim()) {
            callback(new Error('如果填写了模型名称，必须填写 API Key'))
            return
          }
          if (formData.aiBaseUrl.trim()) {
            callback(new Error('如果填写了 API 接口地址，必须填写模型名称和 API Key'))
            return
          }
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  aiModelName: [
    {
      validator: (_rule, value: string, callback) => {
        const model = (value ?? '').trim()
        if (!model) {
          if (requiresCustomCredentials(validationMode.value)) {
            callback(new Error(customCredentialRequiredMessage('模型名称')))
            return
          }
          if (formData.aiBaseUrl.trim()) {
            callback(new Error('如果填写了 API 接口地址，必须填写模型名称和 API Key'))
            return
          }
          if (formData.aiApiKey.trim()) {
            callback(new Error('如果填写了 API Key，必须填写模型名称'))
            return
          }
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  ai_timeout_seconds: [
    {
      validator: (_rule, value: unknown, callback) => {
        if (
          typeof value !== 'number' ||
          !Number.isInteger(value) ||
          value < AI_TIMEOUT_LIMITS.min ||
          value > AI_TIMEOUT_LIMITS.max
        ) {
          callback(
            new Error(
              `AI 请求超时时间必须在 ${AI_TIMEOUT_LIMITS.min} 到 ${AI_TIMEOUT_LIMITS.max} 秒之间`,
            ),
          )
          return
        }
        callback()
      },
      trigger: 'change',
    },
  ],
}

watch(
  [
    () => formData.enableAi,
    () => formData.aiProtocol,
    () => formData.aiBaseUrl,
    () => formData.aiApiKey,
    () => formData.aiModelName,
  ],
  () => {
    clearServerFieldErrors(['enableAi', 'aiProtocol', 'aiBaseUrl', 'aiApiKey', 'aiModelName'])
    formRef.value?.clearValidate(['aiBaseUrl', 'aiApiKey', 'aiModelName'])
  },
)

watch(
  () => formData.ai_timeout_seconds,
  () => {
    clearServerFieldErrors(['ai_timeout_seconds'])
    formRef.value?.clearValidate(['ai_timeout_seconds'])
  },
)

watch(
  () => formData.aiPrompt,
  () => {
    clearServerFieldErrors(['aiPrompt'])
    formRef.value?.clearValidate(['aiPrompt'])
  },
)

// 页面挂载时获取当前设置
onMounted(async () => {
  await fetchAiSettings()
})

// 获取 AI 设置
async function fetchAiSettings() {
  if (loading.value || testing.value) return
  try {
    loading.value = true
    loadError.value = null
    clearServerFieldErrors()
    close(saveScope)
    const settings = await getAiSettings(http)
    if (!isMounted()) return
    formData.enableAi = normalizeAiAction(settings.enable_ai)
    formData.aiProtocol = normalizeAiProtocol(settings.ai_protocol)
    formData.aiEnableProxy = Boolean(settings.ai_enable_proxy)
    formData.aiBaseUrl = settings.ai_base_url || ''
    formData.aiApiKey = settings.ai_api_key || ''
    formData.aiModelName = settings.ai_model_name || ''
    formData.aiPrompt = settings.ai_prompt || ''
    formData.ai_timeout_seconds = normalizeAiTimeout(settings.ai_timeout_seconds)
    settingsLoaded.value = true
    markSaved()
  } catch (error) {
    if (!isMounted()) return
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
    if (isMounted()) loading.value = false
  }
}

const buildSettingsPayload = (): AiSettingsPayload => ({
  enable_ai: formData.enableAi,
  ai_protocol: formData.aiProtocol,
  ai_enable_proxy: formData.aiEnableProxy,
  ai_base_url: formData.aiBaseUrl,
  ai_api_key: formData.aiApiKey,
  ai_model_name: formData.aiModelName,
  ai_prompt: formData.aiPrompt,
  ai_timeout_seconds: formData.ai_timeout_seconds,
})

const validateForm = async (mode: 'save' | 'test'): Promise<boolean> => {
  validationMode.value = mode
  const hadServerErrors = clearServerFieldErrors()
  if (hadServerErrors) {
    await nextTick()
  }
  try {
    return Boolean(await formRef.value?.validate().catch(() => false))
  } finally {
    validationMode.value = 'save'
  }
}

let savePending = false

// 保存 AI 设置
async function saveSettings() {
  if (!settingsLoaded.value || loading.value || testing.value || savePending) return
  savePending = true
  try {
    if (!(await validateForm('save')) || !isActive()) return
    loading.value = true
    loadError.value = null
    close(saveScope)

    const payload = buildSettingsPayload()
    const result = await saveAiSettings(http, payload)
    if (!isMounted()) return
    markSaved({
      enableAi: payload.enable_ai ?? 'assist',
      aiProtocol: payload.ai_protocol ?? 'openai_chat',
      aiEnableProxy: Boolean(payload.ai_enable_proxy),
      aiBaseUrl: payload.ai_base_url,
      aiApiKey: payload.ai_api_key,
      aiModelName: payload.ai_model_name,
      aiPrompt: payload.ai_prompt ?? '',
      ai_timeout_seconds: payload.ai_timeout_seconds,
    })

    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        fallbackMessage: 'AI 识别设置已成功保存',
      }),
      { scope: saveScope },
    )
  } catch (error) {
    if (!isMounted()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存 AI 设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    applyServerFieldErrors(parsed)
    if (!parsed.shouldNotify) return
    console.error('保存 AI 设置失败：', parsed.diagnostics)
    notify({ title: '保存失败', type: 'error', description: parsed.message }, { scope: saveScope })
  } finally {
    savePending = false
    if (isMounted()) loading.value = false
  }
}

// 测试 AI 连通性
async function testConnection() {
  if (loading.value || testing.value) return
  if (!(await validateForm('test')) || !isActive()) return
  try {
    testing.value = true
    close(testScope)

    const result = await testAiConnection(http, buildSettingsPayload())
    if (!isMounted()) return

    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '测试成功',
        warningTitle: '测试成功',
        fallbackMessage: 'AI 识别连接测试成功',
      }),
      { scope: testScope },
    )
  } catch (error) {
    if (!isMounted()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: 'AI 服务连通性测试失败，请检查设置',
      publicMessages: scrapeSettingsPublicMessages,
    })
    applyServerFieldErrors(parsed)
    if (!parsed.shouldNotify) return
    console.error('测试 AI 连通性失败：', parsed.diagnostics)
    notify({ title: '测试失败', type: 'error', description: parsed.message }, { scope: testScope })
  } finally {
    if (isMounted()) testing.value = false
  }
}
</script>

<style scoped>
.ai-form {
  margin: 0;
}

.security-content {
  margin-top: 20px;
}

.proxy-hint-extra {
  margin: 0;
}

.prompt-extra {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.prompt-default-hint {
  color: var(--qms-text-secondary);
}
</style>
