<template>
  <!-- 网络代理与 GitHub 更新加速镜像设置 -->
  <div class="main-content-container proxy-section">
    <PageHeader v-if="!embedded" />

    <el-form
      ref="formRef"
      :model="networkData"
      :rules="networkRules"
      scroll-to-error
      class="proxy-form"
      @submit.prevent="saveSettings"
    >
      <SettingSection
        title="系统出站代理"
        description="配置全局 HTTP 或 SOCKS5 代理，用于 TMDB、AI、通知渠道及版本更新等外部网络访问，留空表示直连"
      >
        <SettingRow
          label="出站代理地址"
          prop="outbound_proxy_url"
          :error="proxyFieldError"
          layout="stacked"
          :description="PROXY_URL_HELP"
        >
          <el-input
            v-model="networkData.outbound_proxy_url"
            inputmode="url"
            autocomplete="off"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            :placeholder="PROXY_URL_PLACEHOLDER"
            aria-label="出站代理地址"
            :disabled="inputsDisabled"
            clearable
            class="setting-url-input qms-mono"
            @update:model-value="handleProxyUrlInput"
          />
          <template v-if="credentialsMasked" #extra>
            <p class="proxy-credentials-masked">
              {{ PROXY_CREDENTIALS_MASKED_HINT }}
            </p>
          </template>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="GitHub 更新加速镜像"
        description="自定义 GitHub 发布包加速地址；留空时按出站代理、直连或内置加速自动择优，保存后立即生效"
      >
        <SettingRow
          v-if="activeGitHubChannel"
          label="当前生效通道"
          description="检查更新与在线升级安装包将按当前生效通道下载"
        >
          <div class="active-channel-display">
            <el-tag
              size="small"
              effect="light"
              round
              :type="activeGitHubChannel.mode === 'custom_mirror' ? 'success' : 'info'"
            >
              {{ activeGitHubChannel.label }}
            </el-tag>
            <code v-if="activeGitHubChannel.mirror_url" class="active-channel-url qms-mono">
              {{ activeGitHubChannel.mirror_url }}
            </code>
          </div>
        </SettingRow>

        <SettingRow
          label="GitHub 加速镜像地址"
          prop="github_mirror_url"
          :error="mirrorFieldError"
          layout="stacked"
          description="支持前缀拼接地址或带 {url} 占位符的模板；仅支持 http:// 或 https://，不能包含用户名或密码"
        >
          <el-input
            v-model="networkData.github_mirror_url"
            inputmode="url"
            autocomplete="off"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            placeholder="例如：https://mirror.example.com 或 https://mirror.example.com/{url}"
            aria-label="GitHub 加速镜像地址"
            :disabled="inputsDisabled"
            clearable
            class="setting-url-input qms-mono"
            @update:model-value="handleMirrorUrlInput"
          />
          <template #extra>
            <div class="mirror-examples">
              <span class="example-label">常用格式示例：</span>
              <ul class="qms-code-example-list">
                <li class="qms-code-example-row">
                  <code class="qms-code-example-code qms-mono">https://mirror.example.com</code>
                  <span class="qms-code-example-desc"
                    >前缀模式，自动在末尾拼接 GitHub 原始地址</span
                  >
                </li>
                <li class="qms-code-example-row">
                  <code class="qms-code-example-code qms-mono"
                    >https://mirror.example.com/{url}</code
                  >
                  <span class="qms-code-example-desc"
                    >模板模式，将 {url} 替换为目标 GitHub 地址</span
                  >
                </li>
              </ul>
              <p v-if="builtinGitHubMirrorUrl" class="builtin-mirror-hint">
                留空时如未配置系统出站代理且直连受限，将自动回退至内置加速地址：
                <code class="builtin-mirror-url qms-mono">{{ builtinGitHubMirrorUrl }}</code>
              </p>
            </div>
          </template>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              native-type="submit"
              size="large"
              :icon="Check"
              :loading="saving"
              :disabled="isTesting || configLoading || !configLoaded"
              @click.prevent="saveSettings"
            >
              保存设置
            </el-button>
            <el-button
              size="large"
              :icon="Connection"
              :loading="testingTarget === 'proxy'"
              :disabled="inputsDisabled"
              @click="runNetworkTest('proxy')"
            >
              测试代理
            </el-button>
            <el-button
              size="large"
              :icon="Connection"
              :loading="testingTarget === 'github_mirror'"
              :disabled="inputsDisabled"
              @click="runNetworkTest('github_mirror')"
            >
              测试镜像
            </el-button>
            <el-button
              size="large"
              :icon="Connection"
              :loading="testingTarget === 'all'"
              :disabled="inputsDisabled || !hasAnyTestableTarget"
              @click="runNetworkTest('all')"
            >
              全部测试
            </el-button>
            <el-button
              v-if="!configLoaded"
              size="large"
              :loading="configLoading"
              :disabled="isTesting || saving"
              @click="loadSettings()"
            >
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <!-- 首次加载失败提示 -->
    <SettingsFeedbackAlert
      :status="loadError"
      class="proxy-status qms-settings-save-status"
      @close="loadError = null"
    />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="saving"
      :save-disabled="isTesting || configLoading || !configLoaded"
      save-label="保存设置"
      @save="saveSettings"
      @discard="discardChanges"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, shallowRef, useTemplateRef } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { Check, Connection } from '@element-plus/icons-vue'
import {
  fetchNetworkSettings,
  proxySettingsPublicMessages,
  saveNetworkSettings,
  testNetworkSettings,
  type NetworkSettings,
  type NetworkTestResult,
  type NetworkTestTarget,
  type TestNetworkSettingsPayload,
} from '@/api/proxySettings'
import type { UpdateChannelStatus } from '@/api/update'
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
import {
  PROXY_CREDENTIALS_MASKED_HINT,
  PROXY_PORT_RANGE,
  PROXY_SCHEMES,
  PROXY_URL_HELP,
  PROXY_URL_MESSAGES,
  PROXY_URL_PLACEHOLDER,
} from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { extractFieldErrors, parseHttpError, type ParsedHttpError } from '@/http/errors'
import { formatDurationMs } from '@/utils/timeUtils'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'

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

interface NetworkFormState {
  outbound_proxy_url: string
  github_mirror_url: string
}

const proxyScope = 'proxy-settings'
const readbackScope = 'proxy-settings:readback'
const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(
  [proxyScope, readbackScope],
  {
    isActive: () => props.active,
  },
)
const loadRequestGate = useActiveRequestGate()
const testRequestGate = useActiveRequestGate()
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const formRef = useTemplateRef<FormInstance>('formRef')

const saving = shallowRef(false)
const configLoading = shallowRef(false)
const configLoaded = shallowRef(false)
const testingTarget = shallowRef<NetworkTestTarget | null>(null)
const loadError = ref<SettingsFeedback | null>(null)
const proxyFieldError = shallowRef('')
const mirrorFieldError = shallowRef('')

// 已保存的代理凭据是否被后端脱敏，决定是否展示占位串说明
const credentialsMasked = shallowRef(false)
// 初始脱敏值尚未编辑时自动请求保留当前凭据；用户输入后，xxxxx 是可保存的普通凭据。
const proxyCredentialsEdited = shallowRef(false)
const builtinGitHubMirrorUrl = shallowRef('')
const activeGitHubChannel = ref<UpdateChannelStatus | null>(null)

const networkData = reactive<NetworkFormState>({
  outbound_proxy_url: '',
  github_mirror_url: '',
})

const isTesting = computed(() => testingTarget.value !== null)
const inputsDisabled = computed(() => saving.value || configLoading.value || isTesting.value)
const hasAnyTestableTarget = computed(
  () =>
    networkData.outbound_proxy_url.trim().length > 0 ||
    networkData.github_mirror_url.trim().length > 0,
)

const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard,
} = useSettingsDirty(
  () => ({
    outbound_proxy_url: networkData.outbound_proxy_url,
    github_mirror_url: networkData.github_mirror_url,
    credentialsMasked: credentialsMasked.value,
    proxyCredentialsEdited: proxyCredentialsEdited.value,
  }),
  {
    restore(snapshot) {
      networkData.outbound_proxy_url = snapshot.outbound_proxy_url
      networkData.github_mirror_url = snapshot.github_mirror_url
      credentialsMasked.value = snapshot.credentialsMasked
      proxyCredentialsEdited.value = snapshot.proxyCredentialsEdited
    },
  },
)

const discardChanges = () => {
  if (discard()) {
    proxyFieldError.value = ''
    mirrorFieldError.value = ''
    formRef.value?.clearValidate()
  }
}

// 后端 net/url 拒绝码位小于 0x20 或等于 0x7f 的字符，而 new URL 会把 \t、\n 静默删掉。
const PROXY_CONTROL_CHAR_PATTERN = /[\u0000-\u0020\u007f]/
const PROXY_URL_PATTERN =
  /^([A-Za-z][A-Za-z0-9+.-]*):\/\/(?:[^/?#]*@)?(\[[^\]]*\]|[^:/?#]*)(?::([^/?#]*))?(?:[/?#]|$)/
const PROXY_PORT_PATTERN = /^\d+$/
const MIRROR_PLACEHOLDER = '{url}'

const validateProxyUrl = (raw: string): string | null => {
  if (PROXY_CONTROL_CHAR_PATTERN.test(raw)) {
    return PROXY_URL_MESSAGES.whitespace
  }
  const matched = PROXY_URL_PATTERN.exec(raw)
  if (!matched) {
    return PROXY_URL_MESSAGES.format
  }
  const [, scheme, host, port] = matched
  if (!host && port === undefined) {
    return PROXY_URL_MESSAGES.format
  }
  if (port && !PROXY_PORT_PATTERN.test(port)) {
    return PROXY_URL_MESSAGES.format
  }
  try {
    new URL(`http://${host || '127.0.0.1'}`)
  } catch {
    return PROXY_URL_MESSAGES.format
  }
  if (!(PROXY_SCHEMES as readonly string[]).includes(scheme!.toLowerCase())) {
    return PROXY_URL_MESSAGES.scheme
  }
  if (port) {
    const portNumber = Number(port)
    if (portNumber < PROXY_PORT_RANGE.min || portNumber > PROXY_PORT_RANGE.max) {
      return PROXY_URL_MESSAGES.port
    }
  }
  return null
}

const hasPathTraversal = (pathname: string): boolean => {
  const segments = pathname.split('/')
  for (const segment of segments) {
    if (segment === '..') return true
    try {
      if (decodeURIComponent(segment) === '..') return true
    } catch {
      // 无法解码的片段交给后端进一步校验
    }
  }
  return false
}

const validateMirrorUrl = (raw: string): string | null => {
  if (PROXY_CONTROL_CHAR_PATTERN.test(raw)) {
    return 'GitHub 镜像地址不能包含空白字符'
  }
  if (raw.includes('\\')) {
    return 'GitHub 镜像地址不能包含反斜杠'
  }
  if (raw.includes('#')) {
    return 'GitHub 镜像地址不能包含片段标识'
  }
  const placeholderMatches = raw.split(MIRROR_PLACEHOLDER).length - 1
  if (placeholderMatches > 1) {
    return 'GitHub 镜像地址只能包含一个 {url} 占位符'
  }
  const withoutPlaceholder = raw.replaceAll(MIRROR_PLACEHOLDER, '')
  if (withoutPlaceholder.includes('{') || withoutPlaceholder.includes('}')) {
    return 'GitHub 镜像地址包含无效的占位符'
  }
  const schemeMatch = /^([A-Za-z][A-Za-z0-9+.-]*):\/\//.exec(raw)
  if (!schemeMatch) {
    return 'GitHub 镜像地址格式无效，请填写 http:// 或 https:// 地址'
  }
  const scheme = schemeMatch[1]!.toLowerCase()
  if (scheme !== 'http' && scheme !== 'https') {
    return 'GitHub 镜像地址只支持 http 或 https 协议'
  }
  const sampleUrl =
    placeholderMatches === 1 ? raw.replace(MIRROR_PLACEHOLDER, 'https://github.com/test/repo') : raw
  let parsed: URL
  try {
    parsed = new URL(sampleUrl)
  } catch {
    return 'GitHub 镜像地址格式无效'
  }
  if (parsed.username || parsed.password) {
    return 'GitHub 镜像地址不能包含用户名或密码'
  }
  if (!parsed.hostname) {
    return 'GitHub 镜像地址缺少有效主机名'
  }
  if (parsed.port) {
    const portNumber = Number(parsed.port)
    if (
      !Number.isInteger(portNumber) ||
      portNumber < PROXY_PORT_RANGE.min ||
      portNumber > PROXY_PORT_RANGE.max
    ) {
      return `GitHub 镜像地址端口必须在 ${PROXY_PORT_RANGE.min}-${PROXY_PORT_RANGE.max} 之间`
    }
  }
  if (hasPathTraversal(parsed.pathname)) {
    return 'GitHub 镜像地址不能包含路径穿越'
  }
  if (placeholderMatches === 0 && parsed.search) {
    return '不带 {url} 占位符的 GitHub 镜像地址不能包含查询参数'
  }
  return null
}

const handleProxyUrlInput = (): void => {
  proxyFieldError.value = ''
  if (credentialsMasked.value) {
    proxyCredentialsEdited.value = true
    credentialsMasked.value = false
  }
}

const handleMirrorUrlInput = (): void => {
  mirrorFieldError.value = ''
}

const networkRules: FormRules = {
  outbound_proxy_url: [
    {
      validator: (_rule, value: string, callback) => {
        const trimmed = (value ?? '').trim()
        if (!trimmed) {
          callback()
          return
        }
        const validationError = validateProxyUrl(trimmed)
        callback(validationError ? new Error(validationError) : undefined)
      },
      trigger: 'blur',
    },
  ],
  github_mirror_url: [
    {
      validator: (_rule, value: string, callback) => {
        const trimmed = (value ?? '').trim()
        if (!trimmed) {
          callback()
          return
        }
        const validationError = validateMirrorUrl(trimmed)
        callback(validationError ? new Error(validationError) : undefined)
      },
      trigger: 'blur',
    },
  ],
}

const shouldPreserveProxyCredentials = (): boolean =>
  credentialsMasked.value && !proxyCredentialsEdited.value

const applyNetworkResponse = (data: NetworkSettings) => {
  networkData.outbound_proxy_url = data.outbound_proxy_url
  networkData.github_mirror_url = data.github_mirror_url
  credentialsMasked.value = data.credentials_masked
  proxyCredentialsEdited.value = false
  builtinGitHubMirrorUrl.value = data.builtin_github_mirror_url
  activeGitHubChannel.value = { ...data.active_github_channel }
}

const applyServerFieldErrors = (failure: ParsedHttpError) => {
  for (const item of extractFieldErrors(failure)) {
    const localized = proxySettingsPublicMessages[`${item.field}：${item.message}`] ?? item.message
    if (item.field === 'outbound_proxy_url' || item.field === 'http_proxy') {
      proxyFieldError.value = localized
    } else if (item.field === 'github_mirror_url') {
      mirrorFieldError.value = localized
    }
  }
}

const summarizeNetworkTestResult = (
  target: NetworkTestTarget,
  data: NetworkTestResult | undefined,
): string => {
  const parts: string[] = []
  if (data?.proxy) {
    parts.push(
      data.proxy.success
        ? '出站代理连接正常'
        : data.proxy.error_message || '出站代理连接测试失败，请检查代理配置和服务状态',
    )
  }
  if (data?.github_mirror) {
    if (data.github_mirror.success) {
      const latencyText =
        typeof data.github_mirror.latency_ms === 'number' && data.github_mirror.latency_ms >= 0
          ? `（耗时 ${formatDurationMs(data.github_mirror.latency_ms)}）`
          : ''
      parts.push(`GitHub 更新镜像连接正常${latencyText}`)
    } else {
      parts.push(data.github_mirror.error_message || 'GitHub 更新镜像连接测试失败')
    }
  }
  if (parts.length > 0) {
    return parts.join('；')
  }
  if (target === 'github_mirror') return 'GitHub 更新镜像连接正常'
  if (target === 'all') return '网络连接测试成功'
  return '代理服务器连接正常，可以正常使用'
}

const buildFailureFeedback = (
  error: unknown,
  title: string,
  target?: NetworkTestTarget,
): SettingsFeedback | null => {
  const failure = parseHttpError(error, {
    publicMessages: proxySettingsPublicMessages,
    fallbackMessage: title,
  })
  if (!failure.shouldNotify) return null
  console.error(title, failure.diagnostics)
  applyServerFieldErrors(failure)
  const qmsRejected = failure.kind === 'origin' || failure.kind === 'csrf'
  let description = failure.message
  if (
    !qmsRejected &&
    target === 'all' &&
    failure.details &&
    typeof failure.details === 'object' &&
    !Array.isArray(failure.details)
  ) {
    const detailSummary = summarizeNetworkTestResult(target, failure.details as NetworkTestResult)
    if (detailSummary) {
      description = detailSummary
    }
  }
  return {
    title: qmsRejected ? '请求被 QMediaSync 拒绝' : title,
    type: 'error',
    description,
  }
}

const runNetworkTest = async (target: NetworkTestTarget) => {
  if (isTesting.value || saving.value || configLoading.value) return
  proxyFieldError.value = ''
  mirrorFieldError.value = ''

  const trimmedProxy = networkData.outbound_proxy_url.trim()
  const trimmedMirror = networkData.github_mirror_url.trim()

  if (target === 'proxy') {
    if (!trimmedProxy) {
      proxyFieldError.value = '请输入代理服务器地址'
      return
    }
    const valid = await formRef.value?.validateField('outbound_proxy_url').then(
      () => true,
      () => false,
    )
    if (!valid || !isActive()) return
  } else if (target === 'github_mirror') {
    if (!trimmedMirror) {
      mirrorFieldError.value = '请输入 GitHub 更新加速镜像地址'
      return
    }
    const valid = await formRef.value?.validateField('github_mirror_url').then(
      () => true,
      () => false,
    )
    if (!valid || !isActive()) return
  } else {
    if (!trimmedProxy && !trimmedMirror) {
      proxyFieldError.value = '请至少填写出站代理地址或 GitHub 更新加速镜像地址'
      return
    }
    const valid = await formRef.value?.validate().catch(() => false)
    if (!valid || !isActive()) return
  }

  const requestId = testRequestGate.next()
  testingTarget.value = target
  close()

  try {
    const payload: TestNetworkSettingsPayload = {
      target,
      ...(trimmedProxy
        ? {
            outbound_proxy_url: trimmedProxy,
            preserve_proxy_credentials: shouldPreserveProxyCredentials(),
          }
        : {}),
      ...(trimmedMirror ? { github_mirror_url: trimmedMirror } : {}),
    }
    const result = await testNetworkSettings(http, payload)
    if (!testRequestGate.isCurrent(requestId) || !isMounted()) return
    const successTitle =
      target === 'proxy'
        ? '代理测试成功'
        : target === 'github_mirror'
          ? '镜像测试成功'
          : '网络测试成功'
    const fallbackMessage = summarizeNetworkTestResult(target, result.data)
    const serverMessage = result.message?.trim()
    const detailSuffix =
      target !== 'proxy' && result.data.github_mirror?.success
        ? summarizeNetworkTestResult(target, result.data)
        : ''
    const displayMessage =
      detailSuffix && serverMessage && !serverMessage.includes('ms')
        ? `${serverMessage}；${detailSuffix}`
        : serverMessage || fallbackMessage

    notify(
      buildSettingsSaveFeedback(
        {
          message: displayMessage,
          warnings: result.warnings,
        },
        {
          successTitle,
          warningTitle: successTitle,
          fallbackMessage,
        },
      ),
      { scope: proxyScope },
    )
  } catch (error) {
    if (!testRequestGate.isCurrent(requestId) || !isMounted()) return
    const failTitle =
      target === 'proxy'
        ? '代理测试失败'
        : target === 'github_mirror'
          ? '镜像测试失败'
          : '网络测试失败'
    const feedback = buildFailureFeedback(error, failTitle, target)
    if (feedback) notify(feedback, { scope: proxyScope })
  } finally {
    if (testRequestGate.isCurrent(requestId) && isMounted()) {
      testingTarget.value = null
    }
  }
}

const saveSettings = async () => {
  if (!configLoaded.value || configLoading.value || saving.value || isTesting.value) return
  proxyFieldError.value = ''
  mirrorFieldError.value = ''
  const valid = await formRef.value?.validate().catch(() => false)
  if (!valid || !isActive()) return

  const trimmedProxy = networkData.outbound_proxy_url.trim()
  const trimmedMirror = networkData.github_mirror_url.trim()

  saving.value = true
  close()
  try {
    const result = await saveNetworkSettings(http, {
      outbound_proxy_url: trimmedProxy,
      preserve_proxy_credentials: shouldPreserveProxyCredentials(),
      github_mirror_url: trimmedMirror,
    })
    if (!isMounted()) return

    applyNetworkResponse(result.data)
    proxyFieldError.value = ''
    mirrorFieldError.value = ''
    formRef.value?.clearValidate()
    markSaved()

    const fallbackMessage =
      result.data.outbound_proxy_url || result.data.github_mirror_url
        ? '网络代理与更新镜像设置已更新并即时生效'
        : '已清除出站代理与自定义镜像，恢复默认直连策略'

    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '网络设置已保存',
        warningTitle: '网络设置已保存，尚未完全生效',
        fallbackMessage,
      }),
      { scope: proxyScope },
    )
  } catch (error) {
    if (!isMounted()) return
    const feedback = buildFailureFeedback(error, '保存网络设置失败')
    if (feedback) notify(feedback, { scope: proxyScope })
  } finally {
    if (isMounted()) saving.value = false
  }
}

const loadSettings = async () => {
  if (configLoading.value) return false
  const requestId = loadRequestGate.next()
  configLoading.value = true
  if (!configLoaded.value) loadError.value = null
  try {
    const data = await fetchNetworkSettings(http)
    if (!loadRequestGate.isCurrent(requestId) || !isMounted()) return false
    applyNetworkResponse(data)
    configLoaded.value = true
    proxyFieldError.value = ''
    mirrorFieldError.value = ''
    formRef.value?.clearValidate()
    markSaved()
    return true
  } catch (error) {
    if (!loadRequestGate.isCurrent(requestId) || !isMounted()) return false
    if (!configLoaded.value) resetDirty()
    const feedback = buildFailureFeedback(error, '加载网络设置失败')
    if (feedback) {
      if (!configLoaded.value) {
        loadError.value = feedback
      } else {
        notify(feedback, { scope: proxyScope })
      }
    }
    return false
  } finally {
    if (loadRequestGate.isCurrent(requestId) && isMounted()) configLoading.value = false
  }
}

onMounted(() => {
  void loadSettings()
})
</script>

<style scoped>
.proxy-form {
  margin: 0;
}

.proxy-credentials-masked {
  color: var(--qms-warning);
}

.active-channel-display {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.active-channel-url {
  padding: 2px 8px;
  border-radius: var(--qms-radius-sm, 6px);
  background: var(--qms-code-bg, var(--el-fill-color-light));
  color: var(--qms-text-regular);
  font-size: var(--qms-font-size-micro, 12px);
  word-break: break-all;
}

.mirror-examples {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.builtin-mirror-hint {
  margin: 2px 0 0;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  line-height: 1.6;
}

.builtin-mirror-url {
  padding: 1px 6px;
  border-radius: var(--qms-radius-xs, 4px);
  background: var(--qms-code-bg, var(--el-fill-color-light));
  color: var(--qms-text-regular);
  font-size: var(--qms-font-size-micro, 12px);
  word-break: break-all;
}
</style>
