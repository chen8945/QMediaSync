<template>
  <!-- 网络代理设置部分 -->
  <div class="main-content-container proxy-section">
    <PageHeader />

    <section class="qms-card proxy-card">
      <el-form
        :model="proxyData"
        :label-position="checkIsMobile ? 'top' : 'left'"
        :label-width="120"
        class="proxy-form"
      >
        <el-form-item label="代理地址" prop="proxy_url">
          <el-input
            v-model="proxyData.proxy_url"
            @update:model-value="markProxyCredentialsEdited"
            :placeholder="PROXY_URL_PLACEHOLDER"
            :disabled="proxyLoading || proxyConfigLoading"
            clearable
          />
          <div class="form-help">{{ PROXY_URL_HELP }}</div>
          <div v-if="credentialsMasked" class="form-help proxy-credentials-masked">
            {{ PROXY_CREDENTIALS_MASKED_HINT }}
          </div>
        </el-form-item>
        <ResponsiveActionBar :is-mobile="checkIsMobile" class="settings-action-bar">
          <template #actions>
            <el-button
              size="large"
              :icon="Connection"
              @click="testProxy"
              :loading="testingProxy"
              :disabled="proxyLoading || proxyConfigLoading"
            >
              测试
            </el-button>
            <el-button
              type="primary"
              size="large"
              :icon="Check"
              @click="saveProxy"
              :loading="proxyLoading"
              :disabled="testingProxy || proxyConfigLoading || !proxyConfigLoaded"
            >
              保存
            </el-button>
            <el-button v-if="!proxyConfigLoaded" :loading="proxyConfigLoading" @click="loadProxy()">
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </el-form>
    </section>

    <!-- 代理状态显示 -->
    <SettingsFeedbackAlert :status="proxyStatus" class="proxy-status" @close="proxyStatus = null" />
    <SettingsFeedbackAlert
      :status="proxyReadbackStatus"
      :auto-reveal="false"
      class="proxy-readback-status"
      @close="proxyReadbackStatus = null"
    />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="proxyLoading"
      :save-disabled="testingProxy || proxyConfigLoading || !proxyConfigLoaded"
      save-label="保存"
      @save="saveProxy"
      @discard="discard"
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
import { onMounted, reactive, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'
const { isMobile: checkIsMobile } = useDeviceType()
interface ProxyData {
  proxy_url: string
}

const http = useHttpClient()

// 代理相关状态
const proxyLoading = ref(false)
const proxyConfigLoading = ref(false)
const proxyConfigLoaded = ref(false)
const testingProxy = ref(false)
const proxyStatus = ref<SettingsFeedback | null>(null)
const proxyReadbackStatus = ref<SettingsFeedback | null>(null)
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

const markProxyCredentialsEdited = (): void => {
  if (credentialsMasked.value) {
    proxyCredentialsEdited.value = true
    credentialsMasked.value = false
  }
}

const shouldPreserveProxyCredentials = (): boolean =>
  credentialsMasked.value && !proxyCredentialsEdited.value

const showProxyFailure = (error: unknown, title: string, preserveTitle = false, reveal = true) => {
  const failure = parseHttpError(error, {
    publicMessages: proxySettingsPublicMessages,
    fallbackMessage: title,
  })
  if (!failure.shouldNotify) return
  console.error(title, failure.diagnostics)
  const qmsRejected = failure.kind === 'origin' || failure.kind === 'csrf'
  const status: SettingsFeedback = {
    title: !preserveTitle && qmsRejected ? '请求被 QMediaSync 拒绝' : title,
    type: 'error',
    description:
      preserveTitle && qmsRejected ? `请求被 QMediaSync 拒绝：${failure.message}` : failure.message,
    reveal,
  }
  if (preserveTitle && proxyStatus.value?.type === 'warning') proxyReadbackStatus.value = status
  else proxyStatus.value = status
}

// 测试代理连接
const testProxy = async () => {
  const trimmedUrl = proxyData.proxy_url.trim()
  if (!trimmedUrl) {
    ElMessage.warning('请输入代理服务器地址')
    return
  }

  const validationError = validateProxyUrl(trimmedUrl)
  if (validationError) {
    ElMessage.error(validationError)
    return
  }

  try {
    testingProxy.value = true
    proxyStatus.value = null
    proxyReadbackStatus.value = null

    // 与校验用的是同一份规范化结果，否则带首尾空白的地址会通过校验但在后端解析失败
    const requestData = {
      http_proxy: trimmedUrl,
      preserve_proxy_credentials: shouldPreserveProxyCredentials(),
    }

    const result = await testProxyConnection(http, requestData)
    proxyStatus.value = {
      title: '代理测试成功',
      type: result.warnings.length ? 'warning' : 'success',
      description: result.warnings.length
        ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
        : result.message?.trim() || '代理服务器连接正常，可以正常使用',
    }
  } catch (error) {
    showProxyFailure(error, '代理测试失败')
  } finally {
    testingProxy.value = false
  }
}

// 保存代理设置
const saveProxy = async () => {
  if (!proxyConfigLoaded.value || proxyConfigLoading.value || proxyLoading.value) return
  const trimmedUrl = proxyData.proxy_url.trim()
  // 留空表示清除代理，不做协议校验
  if (trimmedUrl) {
    const validationError = validateProxyUrl(trimmedUrl)
    if (validationError) {
      ElMessage.error(validationError)
      return
    }
  }

  try {
    proxyLoading.value = true
    proxyStatus.value = null
    proxyReadbackStatus.value = null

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
    markSaved(savedSnapshot)
    if (result.warnings.length) {
      proxyStatus.value = {
        title: '代理设置已保存，尚未完全生效',
        type: 'warning',
        description: [result.message?.trim(), ...result.warnings].filter(Boolean).join('；'),
      }
    }
    // 脱敏回读失败保留用户输入和已提交配置的应用警告。
    if (!(await loadProxy('代理设置已保存，但刷新失败'))) return
    if (result.warnings.length) return
    proxyStatus.value = {
      title: '代理设置已保存',
      type: 'success',
      description:
        result.message?.trim() ||
        (proxyData.proxy_url ? '已设置代理服务器' : '已清除代理设置，使用直连网络'),
    }
  } catch (error) {
    showProxyFailure(error, '保存代理设置失败')
  } finally {
    proxyLoading.value = false
  }
}

// 加载代理设置
const loadProxy = async (refreshFailureTitle?: string) => {
  if (proxyConfigLoading.value) return false
  proxyConfigLoading.value = true
  if (!proxyConfigLoaded.value) proxyStatus.value = null
  try {
    const data = await fetchProxySettings(http)
    proxyData.proxy_url = data.http_proxy
    credentialsMasked.value = data.credentials_masked === '1'
    proxyCredentialsEdited.value = false
    proxyConfigLoaded.value = true
    markSaved()
    return true
  } catch (error) {
    if (!proxyConfigLoaded.value) resetDirty()
    showProxyFailure(
      error,
      refreshFailureTitle ?? '加载代理设置失败',
      !!refreshFailureTitle,
      !!refreshFailureTitle,
    )
    return false
  } finally {
    proxyConfigLoading.value = false
  }
}

onMounted(() => {
  loadProxy()
})
</script>

<style scoped>
.proxy-section {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.proxy-card {
  padding: 20px 24px;
}

.proxy-form {
  margin: 0;
}

.proxy-form .el-form-item {
  margin-bottom: 20px;
}

.settings-action-bar {
  margin-top: 24px;
  padding: 0;
  border: 0;
  border-radius: 0;
  background: transparent;
  box-shadow: none;
}

.form-help {
  font-size: 12.5px;
  color: var(--qms-text-secondary);
  margin-top: 6px;
  line-height: 1.5;
}

.proxy-credentials-masked {
  color: var(--qms-warning);
}

@media (max-width: 768px) {
  .proxy-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }
}
</style>
