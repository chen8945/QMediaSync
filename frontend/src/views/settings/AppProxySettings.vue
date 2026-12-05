<template>
  <!-- 网络代理设置部分 -->
  <div class="main-content-container proxy-section">
    <PageHeader />

    <el-form
      ref="formRef"
      :model="proxyData"
      :rules="proxyRules"
      scroll-to-error
      class="proxy-form"
      @submit.prevent="saveProxy"
    >
      <SettingSection title="出站代理" description="配置全局 HTTP 或 SOCKS5 代理，留空表示直连网络">
        <SettingRow
          label="代理地址"
          prop="proxy_url"
          :error="proxyTestError"
          layout="stacked"
          :description="PROXY_URL_HELP"
        >
          <el-input
            v-model="proxyData.proxy_url"
            :placeholder="PROXY_URL_PLACEHOLDER"
            :disabled="proxyLoading || proxyConfigLoading"
            clearable
            @update:model-value="handleProxyUrlInput"
          />
          <template v-if="credentialsMasked" #extra>
            <p class="proxy-credentials-masked">
              {{ PROXY_CREDENTIALS_MASKED_HINT }}
            </p>
          </template>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              size="large"
              :icon="Connection"
              :loading="testingProxy"
              :disabled="proxyLoading || proxyConfigLoading || testingProxy"
              @click="testProxy"
            >
              测试
            </el-button>
            <el-button
              type="primary"
              size="large"
              :icon="Check"
              :loading="proxyLoading"
              :disabled="testingProxy || proxyConfigLoading || !proxyConfigLoaded"
              @click="saveProxy"
            >
              保存
            </el-button>
            <el-button
              v-if="!proxyConfigLoaded"
              size="large"
              :loading="proxyConfigLoading"
              :disabled="testingProxy || proxyLoading"
              @click="loadProxy()"
            >
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <!-- 代理加载失败显示 -->
    <SettingsFeedbackAlert :status="loadError" class="proxy-status" @close="loadError = null" />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="proxyLoading"
      :save-disabled="testingProxy || proxyConfigLoading || !proxyConfigLoaded"
      save-label="保存"
      @save="saveProxy"
      @discard="discardChanges"
    />
  </div>
</template>

<script setup lang="ts">
import {
  fetchProxySettings,
  proxySettingsPublicMessages,
  saveProxySettings,
  testProxyConnection,
} from '@/api/proxySettings'
import { parseHttpError } from '@/http/errors'
import {
  PROXY_CREDENTIALS_MASKED_HINT,
  PROXY_PORT_RANGE,
  PROXY_SCHEMES,
  PROXY_URL_HELP,
  PROXY_URL_MESSAGES,
  PROXY_URL_PLACEHOLDER,
} from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { Connection, Check } from '@element-plus/icons-vue'
import {
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  reactive,
  ref,
  useTemplateRef,
} from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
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
const { isMobile: checkIsMobile } = useDeviceType()
interface ProxyData {
  proxy_url: string
}

const http = useHttpClient()
const formRef = useTemplateRef<FormInstance>('formRef')
let mounted = true
let pageActive = true

// 代理相关状态
const proxyLoading = ref(false)
const proxyConfigLoading = ref(false)
const proxyConfigLoaded = ref(false)
const testingProxy = ref(false)
const loadError = ref<SettingsFeedback | null>(null)
const proxyTestError = ref('')
// 已保存的凭据是否被后端脱敏，决定是否展示占位串说明
const credentialsMasked = ref(false)
// 初始脱敏值尚未编辑时可自动请求保留当前凭据；用户输入后，xxxxx 是可保存的普通凭据。
const proxyCredentialsEdited = ref(false)

const proxyData = reactive<ProxyData>({
  proxy_url: '',
})

const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard,
} = useSettingsDirty(
  () => ({
    proxy_url: proxyData.proxy_url,
    credentialsMasked: credentialsMasked.value,
    proxyCredentialsEdited: proxyCredentialsEdited.value,
  }),
  {
    restore(snapshot) {
      proxyData.proxy_url = snapshot.proxy_url
      credentialsMasked.value = snapshot.credentialsMasked
      proxyCredentialsEdited.value = snapshot.proxyCredentialsEdited
    },
  },
)

const discardChanges = () => {
  if (discard()) {
    proxyTestError.value = ''
    formRef.value?.clearValidate()
  }
}

// 后端 net/url 拒绝码位小于 0x20 或等于 0x7f 的字符，而 new URL 会把 \t、\n 静默删掉，
// 不先挡住的话，从换行终端粘贴的地址能过前端校验，却被服务端用通用错误拒绝，用户看不出哪里错了。
// 空格一并拒绝：代理地址里出现空格必定是误输入
const PROXY_CONTROL_CHAR_PATTERN = /[\u0000-\u0020\u007f]/
// 协议必须写成“协议://”：new URL('proxy.example.com:8080') 不抛错，会把 proxy.example.com 当协议，
// 直接用 new URL 会把漏写协议的输入误判成缺少主机名。
// 一次切出协议、主机和端口：userinfo 取到最后一个 @，主机兼容 [::1] 形式，端口单独捕获以区分格式错误和越界
const PROXY_URL_PATTERN =
  /^([A-Za-z][A-Za-z0-9+.-]*):\/\/(?:[^/?#]*@)?(\[[^\]]*\]|[^:/?#]*)(?::([^/?#]*))?(?:[/?#]|$)/
const PROXY_PORT_PATTERN = /^\d+$/

// 校验代理地址，返回错误提示；地址合法时返回 null
// 规则与后端 validation.ProxyURL 对齐，判断顺序也一致：先是地址本身能否解析，再是协议白名单，最后是端口范围。
// 省略主机名（如 http://:7890）是合法的本机代理简写，Go 解析后按本机出站，前后端都必须放行。
const validateProxyUrl = (raw: string): string | null => {
  if (PROXY_CONTROL_CHAR_PATTERN.test(raw)) {
    return PROXY_URL_MESSAGES.whitespace
  }
  const matched = PROXY_URL_PATTERN.exec(raw)
  if (!matched) {
    return PROXY_URL_MESSAGES.format
  }
  const [, scheme, host, port] = matched
  // 后端要求 Host 段非空，只有协议、连端口都没写的地址没有拨号目标
  if (!host && port === undefined) {
    return PROXY_URL_MESSAGES.format
  }
  // 端口非数字属于解析失败，与后端一样归入格式错误
  if (port && !PROXY_PORT_PATTERN.test(port)) {
    return PROXY_URL_MESSAGES.format
  }
  // 主机名语法交给 URL 解析判断，空主机名用占位地址代入，保持“省略主机名即本机”的语义
  try {
    new URL(`http://${host || '127.0.0.1'}`)
  } catch {
    return PROXY_URL_MESSAGES.format
  }
  if (!(PROXY_SCHEMES as readonly string[]).includes(scheme.toLowerCase())) {
    return PROXY_URL_MESSAGES.scheme
  }
  // URL 构造器会直接对越界端口抛错，端口必须自己判断，否则用户看到的是格式错误，会去改协议而不是改端口
  if (port) {
    const portNumber = Number(port)
    if (portNumber < PROXY_PORT_RANGE.min || portNumber > PROXY_PORT_RANGE.max) {
      return PROXY_URL_MESSAGES.port
    }
  }
  return null
}

const handleProxyUrlInput = (): void => {
  proxyTestError.value = ''
  if (credentialsMasked.value) {
    proxyCredentialsEdited.value = true
    credentialsMasked.value = false
  }
}

const proxyRules: FormRules = {
  proxy_url: [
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
}

const clearProxyNotifications = () => {
  closeSettingsNotification('proxy-settings')
  closeSettingsNotification('proxy-settings:readback')
}

const shouldPreserveProxyCredentials = (): boolean =>
  credentialsMasked.value && !proxyCredentialsEdited.value

const buildProxyFailureFeedback = (
  error: unknown,
  title: string,
  preserveTitle = false,
): SettingsFeedback | null => {
  const failure = parseHttpError(error, {
    publicMessages: proxySettingsPublicMessages,
    fallbackMessage: title,
  })
  if (!failure.shouldNotify) return null
  console.error(title, failure.diagnostics)
  const qmsRejected = failure.kind === 'origin' || failure.kind === 'csrf'
  return {
    title: !preserveTitle && qmsRejected ? '请求被 QMediaSync 拒绝' : title,
    type: 'error',
    description:
      preserveTitle && qmsRejected ? `请求被 QMediaSync 拒绝：${failure.message}` : failure.message,
  }
}

// 测试代理连接
const testProxy = async () => {
  if (testingProxy.value || proxyLoading.value || proxyConfigLoading.value) return
  proxyTestError.value = ''
  const trimmedUrl = proxyData.proxy_url.trim()
  if (!trimmedUrl) {
    proxyTestError.value = '请输入代理服务器地址'
    return
  }

  const valid = formRef.value?.validate
    ? await formRef.value.validate().catch(() => false)
    : !validateProxyUrl(trimmedUrl)
  if (!valid || !pageActive) {
    return
  }

  try {
    testingProxy.value = true
    clearProxyNotifications()

    // 与校验用的是同一份规范化结果，否则带首尾空白的地址会通过校验但在后端解析失败
    const requestData = {
      http_proxy: trimmedUrl,
      preserve_proxy_credentials: shouldPreserveProxyCredentials(),
    }

    const result = await testProxyConnection(http, requestData)
    if (!pageActive) return
    notifySettingsFeedback(
      {
        title: '代理测试成功',
        type: result.warnings.length ? 'warning' : 'success',
        description: result.warnings.length
          ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
          : result.message?.trim() || '代理服务器连接正常，可以正常使用',
      },
      { scope: 'proxy-settings' },
    )
  } catch (error) {
    if (!pageActive) return
    const feedback = buildProxyFailureFeedback(error, '代理测试失败')
    if (feedback) notifySettingsFeedback(feedback, { scope: 'proxy-settings' })
  } finally {
    if (mounted) testingProxy.value = false
  }
}

// 保存代理设置
const saveProxy = async () => {
  if (
    !proxyConfigLoaded.value ||
    proxyConfigLoading.value ||
    proxyLoading.value ||
    testingProxy.value
  )
    return
  proxyTestError.value = ''
  const trimmedUrl = proxyData.proxy_url.trim()
  const valid = formRef.value?.validate
    ? await formRef.value.validate().catch(() => false)
    : !trimmedUrl || !validateProxyUrl(trimmedUrl)
  if (!valid || !pageActive) {
    return
  }

  try {
    proxyLoading.value = true
    clearProxyNotifications()

    const requestData = {
      http_proxy: trimmedUrl,
      preserve_proxy_credentials: shouldPreserveProxyCredentials(),
    }

    const savedSnapshot = {
      proxy_url: proxyData.proxy_url,
      credentialsMasked: credentialsMasked.value,
      proxyCredentialsEdited: proxyCredentialsEdited.value,
    }
    const result = await saveProxySettings(http, requestData)
    if (!pageActive) return
    markSaved(savedSnapshot)
    const hasWarnings = result.warnings.length > 0
    if (hasWarnings) {
      notifySettingsFeedback(
        {
          title: '代理设置已保存，尚未完全生效',
          type: 'warning',
          description: [result.message?.trim(), ...result.warnings].filter(Boolean).join('；'),
        },
        { scope: 'proxy-settings' },
      )
    }
    // 脱敏回读失败保留用户输入和已提交配置的应用警告。
    if (!(await loadProxy('代理设置已保存，但刷新失败', hasWarnings))) return
    if (!pageActive || hasWarnings) return
    notifySettingsFeedback(
      {
        title: '代理设置已保存',
        type: 'success',
        description:
          result.message?.trim() ||
          (proxyData.proxy_url ? '已设置代理服务器' : '已清除代理设置，使用直连网络'),
      },
      { scope: 'proxy-settings' },
    )
  } catch (error) {
    if (!pageActive) return
    const feedback = buildProxyFailureFeedback(error, '保存代理设置失败')
    if (feedback) notifySettingsFeedback(feedback, { scope: 'proxy-settings' })
  } finally {
    if (mounted) proxyLoading.value = false
  }
}

// 加载代理设置
const loadProxy = async (refreshFailureTitle?: string, preserveActiveWarning = false) => {
  if (proxyConfigLoading.value) return false
  proxyConfigLoading.value = true
  if (!proxyConfigLoaded.value) loadError.value = null
  try {
    const data = await fetchProxySettings(http)
    if (!pageActive) return false
    proxyData.proxy_url = data.http_proxy
    credentialsMasked.value = data.credentials_masked === '1'
    proxyCredentialsEdited.value = false
    proxyConfigLoaded.value = true
    proxyTestError.value = ''
    formRef.value?.clearValidate()
    markSaved()
    return true
  } catch (error) {
    if (!pageActive) return false
    if (!proxyConfigLoaded.value) resetDirty()
    const feedback = buildProxyFailureFeedback(
      error,
      refreshFailureTitle ?? '加载代理设置失败',
      !!refreshFailureTitle,
    )
    if (feedback) {
      if (!proxyConfigLoaded.value && !refreshFailureTitle) {
        loadError.value = feedback
      } else {
        notifySettingsFeedback(feedback, {
          scope: preserveActiveWarning ? 'proxy-settings:readback' : 'proxy-settings',
        })
      }
    }
    return false
  } finally {
    if (mounted) proxyConfigLoading.value = false
  }
}

onMounted(() => {
  void loadProxy()
})

onActivated(() => {
  pageActive = true
})

onDeactivated(() => {
  pageActive = false
  clearProxyNotifications()
})

onBeforeUnmount(() => {
  mounted = false
  pageActive = false
  clearProxyNotifications()
})
</script>

<style scoped>
.proxy-form {
  margin: 0;
}

.proxy-credentials-masked {
  color: var(--qms-warning);
}

.proxy-status {
  margin-top: 16px;
}
</style>
