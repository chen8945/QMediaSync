<script setup lang="ts">
import { computed, onMounted, reactive, ref, shallowRef } from 'vue'
import { Check, Delete, RefreshLeft } from '@element-plus/icons-vue'
import {
  fetchAccessSecuritySettings,
  saveAccessSecuritySettings,
  systemSettingsPublicMessages,
} from '@/api/systemSettings'
import type { APIFieldError, APIResponse } from '@/api/types'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { PROXY_PORT_RANGE } from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { isAPIResponse } from '@/http/envelope'
import { parseHttpError, type ParsedHttpError } from '@/http/errors'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'

const FALLBACK_DEFAULT_TRUSTED_PROXIES = [
  '127.0.0.1/8',
  '::1/128',
  '10.0.0.0/8',
  '172.16.0.0/12',
  '192.168.0.0/16',
  'fc00::/7',
] as const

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

const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const { isMounted, close, notify } = useScopedSettingsFeedback(['access-security-settings'], {
  isActive: () => props.active,
})
const loadRequestGate = useActiveRequestGate()

const loading = shallowRef(false)
const saving = shallowRef(false)
const configLoaded = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)
const defaultTrustedProxies = ref<string[]>([...FALLBACK_DEFAULT_TRUSTED_PROXIES])

const formData = reactive({
  trustedOriginsText: '',
  trustedProxiesText: '',
})

const fieldErrors = reactive({
  trustedOrigins: '',
  trustedProxies: '',
})

const parseLines = (text: string): string[] =>
  text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0)

const joinLines = (items: readonly string[]): string => items.join('\n')

const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard,
} = useSettingsDirty(formData, {
  normalize: (value) => ({
    trustedOrigins: parseLines(value.trustedOriginsText),
    trustedProxies: parseLines(value.trustedProxiesText),
  }),
})

const formDisabled = computed(() => loading.value || saving.value || !configLoaded.value)
const parsedOrigins = computed(() => parseLines(formData.trustedOriginsText))
const parsedProxies = computed(() => parseLines(formData.trustedProxiesText))
const isUsingDefaultProxies = computed(
  () =>
    parsedProxies.value.length === defaultTrustedProxies.value.length &&
    parsedProxies.value.every((item, index) => item === defaultTrustedProxies.value[index]),
)

const clearFieldErrors = () => {
  fieldErrors.trustedOrigins = ''
  fieldErrors.trustedProxies = ''
}

const discardChanges = () => {
  if (discard()) {
    clearFieldErrors()
  }
}

const validateOriginLine = (raw: string, lineNumber: number): string | null => {
  if (/\s/.test(raw)) {
    return `第 ${lineNumber} 条来源地址不能包含空白字符`
  }
  const schemeMatch = /^([a-z][a-z\d+.-]*):\/\//i.exec(raw)
  if (!schemeMatch) {
    return `第 ${lineNumber} 条来源地址必须是有效的 http:// 或 https:// 地址`
  }
  const scheme = schemeMatch[1]!.toLowerCase()
  if (scheme !== 'http' && scheme !== 'https') {
    return `第 ${lineNumber} 条来源地址只支持 http 或 https`
  }
  let parsed: URL
  try {
    parsed = new URL(raw)
  } catch {
    return `第 ${lineNumber} 条来源地址格式无效`
  }
  if (!parsed.hostname) {
    return `第 ${lineNumber} 条来源地址缺少有效主机名`
  }
  if (parsed.username || parsed.password) {
    return `第 ${lineNumber} 条来源地址不能包含用户名或密码`
  }
  if (parsed.pathname && parsed.pathname !== '/') {
    return `第 ${lineNumber} 条来源地址不能包含路径（仅填写协议、域名和可选端口）`
  }
  if (parsed.search || parsed.hash) {
    return `第 ${lineNumber} 条来源地址不能包含查询参数或片段`
  }
  if (parsed.port) {
    const port = Number(parsed.port)
    if (!Number.isInteger(port) || port < PROXY_PORT_RANGE.min || port > PROXY_PORT_RANGE.max) {
      return `第 ${lineNumber} 条来源地址端口必须在 ${PROXY_PORT_RANGE.min}-${PROXY_PORT_RANGE.max} 之间`
    }
  }
  return null
}

const validateProxyLine = (raw: string, lineNumber: number): string | null => {
  if (/\s/.test(raw)) {
    return `第 ${lineNumber} 条代理网段不能包含空白字符`
  }
  const parts = raw.split('/')
  if (parts.length > 2) {
    return `第 ${lineNumber} 条代理网段格式无效，应为 IP 或 CIDR（如 10.0.0.0/8）`
  }
  const [address, prefix] = parts
  if (!address) {
    return `第 ${lineNumber} 条代理网段缺少 IP 地址`
  }
  if (prefix !== undefined) {
    if (!/^\d+$/.test(prefix)) {
      return `第 ${lineNumber} 条代理网段前缀长度无效`
    }
    const maxPrefix = address.includes(':') ? 128 : 32
    const prefixNum = Number(prefix)
    if (prefixNum < 0 || prefixNum > maxPrefix) {
      return `第 ${lineNumber} 条代理网段前缀长度必须在 0 到 ${maxPrefix} 之间`
    }
  }
  return null
}

const validateForm = (): { origins: string[]; proxies: string[] } | null => {
  clearFieldErrors()
  const origins = parseLines(formData.trustedOriginsText)
  for (let index = 0; index < origins.length; index += 1) {
    const error = validateOriginLine(origins[index]!, index + 1)
    if (error) {
      fieldErrors.trustedOrigins = error
      return null
    }
  }

  const proxies = parseLines(formData.trustedProxiesText)
  for (let index = 0; index < proxies.length; index += 1) {
    const error = validateProxyLine(proxies[index]!, index + 1)
    if (error) {
      fieldErrors.trustedProxies = error
      return null
    }
  }

  return { origins, proxies }
}

const extractFieldErrors = (failure: ParsedHttpError): APIFieldError[] => {
  const response = failure.response
  if (!response || !isAPIResponse(response)) return []
  const body = response.data as APIResponse<unknown>
  return Array.isArray(body.field_errors) ? body.field_errors : []
}

const applyServerFieldErrors = (failure: ParsedHttpError) => {
  for (const item of extractFieldErrors(failure)) {
    const originMatch = /^trusted_origins\[(\d+)\]$/.exec(item.field)
    if (originMatch) {
      fieldErrors.trustedOrigins = `第 ${Number(originMatch[1]) + 1} 条来源地址无效：${item.message}`
      continue
    }
    if (item.field === 'trusted_origins') {
      fieldErrors.trustedOrigins = item.message
      continue
    }
    const proxyMatch = /^trusted_proxies\[(\d+)\]$/.exec(item.field)
    if (proxyMatch) {
      fieldErrors.trustedProxies = `第 ${Number(proxyMatch[1]) + 1} 条代理网段无效：${item.message}`
      continue
    }
    if (item.field === 'trusted_proxies') {
      fieldErrors.trustedProxies = item.message
    }
  }
}

const resetDefaultProxies = () => {
  if (formDisabled.value) return
  formData.trustedProxiesText = joinLines(defaultTrustedProxies.value)
  fieldErrors.trustedProxies = ''
}

const clearProxies = () => {
  if (formDisabled.value) return
  formData.trustedProxiesText = ''
  fieldErrors.trustedProxies = ''
}

const loadSettings = async () => {
  if (loading.value || saving.value) return
  const requestId = loadRequestGate.next()
  loading.value = true
  loadError.value = null
  try {
    const data = await fetchAccessSecuritySettings(http)
    if (!loadRequestGate.isCurrent(requestId) || !isMounted()) return
    defaultTrustedProxies.value =
      data.default_trusted_proxies.length > 0
        ? [...data.default_trusted_proxies]
        : [...FALLBACK_DEFAULT_TRUSTED_PROXIES]
    formData.trustedOriginsText = joinLines(data.trusted_origins)
    formData.trustedProxiesText = joinLines(data.trusted_proxies)
    clearFieldErrors()
    configLoaded.value = true
    markSaved()
  } catch (error) {
    if (!loadRequestGate.isCurrent(requestId) || !isMounted()) return
    if (!configLoaded.value) resetDirty()
    const failure = parseHttpError(error, {
      fallbackMessage: '加载访问与代理安全设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!failure.shouldNotify) return
    console.error('加载访问与代理安全设置失败', failure.diagnostics)
    if (!configLoaded.value) {
      loadError.value = {
        title: '加载访问与代理安全设置失败',
        type: 'error',
        description: failure.message,
      }
    } else {
      notify({
        title: '加载访问与代理安全设置失败',
        type: 'error',
        description: failure.message,
      })
    }
  } finally {
    if (loadRequestGate.isCurrent(requestId) && isMounted()) {
      loading.value = false
    }
  }
}

const saveSettings = async () => {
  if (!configLoaded.value || loading.value || saving.value) return
  const validated = validateForm()
  if (!validated) return
  close()
  saving.value = true
  try {
    const result = await saveAccessSecuritySettings(http, {
      trusted_origins: validated.origins,
      trusted_proxies: validated.proxies,
    })
    if (!isMounted()) return
    defaultTrustedProxies.value =
      result.data.default_trusted_proxies.length > 0
        ? [...result.data.default_trusted_proxies]
        : [...FALLBACK_DEFAULT_TRUSTED_PROXIES]
    formData.trustedOriginsText = joinLines(result.data.trusted_origins)
    formData.trustedProxiesText = joinLines(result.data.trusted_proxies)
    clearFieldErrors()
    markSaved()
    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        warningTitle: '访问安全设置已保存，尚未完全生效',
        fallbackMessage: '访问与代理安全设置已保存并即时生效',
      }),
    )
  } catch (error) {
    if (!isMounted()) return
    const failure = parseHttpError(error, {
      fallbackMessage: '保存访问与代理安全设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!failure.shouldNotify) return
    console.error('保存访问与代理安全设置失败', failure.diagnostics)
    applyServerFieldErrors(failure)
    notify({
      title: '保存失败',
      type: 'error',
      description: failure.message,
    })
  } finally {
    if (isMounted()) {
      saving.value = false
    }
  }
}

onMounted(() => {
  void loadSettings()
})
</script>

<template>
  <div class="main-content-container access-security-container">
    <PageHeader v-if="!embedded" />

    <el-form :model="formData" class="access-security-form" @submit.prevent="saveSettings">
      <SettingSection
        title="受信任访问来源"
        description="通过反向代理或自定义域名访问管理页面时，可在此补充允许的浏览器来源地址，保存后立即生效。"
      >
        <SettingRow
          label="受信任来源列表"
          prop="trustedOriginsText"
          :error="fieldErrors.trustedOrigins"
          layout="stacked"
          description="每行填写一个完整来源（格式：http(s)://主机[:端口]，不含路径），留空表示仅信任当前访问域名。"
        >
          <el-input
            v-model="formData.trustedOriginsText"
            type="textarea"
            :rows="4"
            :disabled="formDisabled"
            aria-label="受信任来源列表"
            placeholder="例如：&#10;https://qms.example.com&#10;http://192.168.1.10:12333"
            class="limited-width-input qms-mono"
            @input="fieldErrors.trustedOrigins = ''"
          />
          <template #extra>
            <div class="list-meta-row">
              <span class="list-count qms-tabular">
                当前已填写 {{ parsedOrigins.length }} 条来源地址
              </span>
            </div>
          </template>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="受信任反向代理"
        description="配置允许透传客户端真实 IP 与协议头的反向代理地址，确保登录限流与安全校验准确识别访客来源。"
      >
        <SettingRow
          label="受信任代理 IP / 网段"
          prop="trustedProxiesText"
          :error="fieldErrors.trustedProxies"
          layout="stacked"
          description="默认已信任本机与局域网/Docker 常见私网代理（127.0.0.1/8、::1/128、10.0.0.0/8、172.16.0.0/12、192.168.0.0/16、fc00::/7）；如使用公网云服务器反代可按需补充代理 IP 或网段，保存即时生效。"
        >
          <el-input
            v-model="formData.trustedProxiesText"
            type="textarea"
            :rows="6"
            :disabled="formDisabled"
            aria-label="受信任代理 IP / 网段"
            placeholder="每行一个 IP 或 CIDR 网段，例如：&#10;127.0.0.1/8&#10;192.168.0.0/16&#10;203.0.113.10"
            class="limited-width-input qms-mono"
            @input="fieldErrors.trustedProxies = ''"
          />
          <template #extra>
            <div class="list-meta-row">
              <span class="list-count qms-tabular">
                当前已配置 {{ parsedProxies.length }} 条代理规则
              </span>
              <div class="proxy-quick-actions">
                <el-button
                  size="small"
                  :icon="RefreshLeft"
                  :disabled="formDisabled || isUsingDefaultProxies"
                  @click="resetDefaultProxies"
                >
                  恢复默认私网代理
                </el-button>
                <InlineConfirmPopover
                  title="确认清空受信任代理列表？"
                  description="清空并保存后，系统将不再信任任何反向代理转发的访客地址头，可随时恢复默认。"
                  confirm-text="确认清空"
                  confirm-type="danger"
                  :disabled="formDisabled || parsedProxies.length === 0"
                  @confirm="clearProxies"
                >
                  <template #reference>
                    <el-button
                      size="small"
                      type="danger"
                      plain
                      :icon="Delete"
                      :disabled="formDisabled || parsedProxies.length === 0"
                    >
                      清空列表
                    </el-button>
                  </template>
                </InlineConfirmPopover>
              </div>
            </div>
          </template>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :icon="Check"
              :loading="saving"
              :disabled="formDisabled"
              @click="saveSettings"
            >
              保存设置
            </el-button>
            <el-button
              v-if="!configLoaded"
              size="large"
              :loading="loading"
              :disabled="saving"
              @click="loadSettings"
            >
              重新加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <SettingsFeedbackAlert :status="loadError" class="save-status" @close="loadError = null" />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="saving"
      :save-disabled="formDisabled"
      @save="saveSettings"
      @discard="discardChanges"
    />
  </div>
</template>

<style scoped>
.access-security-container {
  min-width: 0;
}

.access-security-form {
  margin: 0;
}

.list-meta-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  max-width: 680px;
}

.list-count {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.proxy-quick-actions {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.proxy-quick-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.save-status {
  margin-top: 16px;
}

@media (max-width: 768px) {
  .list-meta-row {
    max-width: none;
  }
}
</style>
