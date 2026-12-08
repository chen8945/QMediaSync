<template>
  <div class="main-content-container thread-settings-container">
    <PageHeader />

    <el-form :model="formData" class="thread-form" @submit.prevent>
      <SettingSection title="通用并发" description="控制下载、上传并发任务数与文件列表分页参数">
        <SettingRow
          label="同时下载任务数量"
          prop="downloadThreads"
          description="同时处理的下载任务数，也是每秒启动任务数的上限，范围 1 到 10。调低时让正在处理的任务完成，暂停状态不变。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.downloadThreads"
              :min="THREAD_LIMITS.downloadThreads.min"
              :max="THREAD_LIMITS.downloadThreads.max"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">个</span>
          </div>
        </SettingRow>

        <SettingRow
          label="同时上传任务数量"
          prop="uploadThreads"
          description="同时处理的上传任务数，包含准备、秒传等待和完成处理，范围 1 到 10，默认 1。调低时让正在处理的任务完成，暂停状态不变。多个任务共用网盘接口请求上限，增加任务数不会提高每秒请求上限。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.uploadThreads"
              :min="THREAD_LIMITS.uploadThreads.min"
              :max="THREAD_LIMITS.uploadThreads.max"
              :step="1"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">个</span>
          </div>
        </SettingRow>

        <SettingRow
          label="文件列表每页查询数量"
          prop="fileListPageSize"
          description="网盘文件列表接口每页返回的文件数量。网络较慢时可减小此值避免超时，范围 100 到 1150，默认 1150。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.fileListPageSize"
              :min="THREAD_LIMITS.fileListPageSize.min"
              :max="THREAD_LIMITS.fileListPageSize.max"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">条</span>
          </div>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="115 网盘"
        description="控制 115 开放平台接口请求频率与上传秒传等待策略"
      >
        <SettingRow
          label="115 接口每秒请求数量"
          prop="fileDetailThreads"
          description="控制 115 开放平台每秒请求上限，影响同步与文件查询速度，范围 2 到 10。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.fileDetailThreads"
              :min="THREAD_LIMITS.fileDetailThreads.min"
              :max="THREAD_LIMITS.fileDetailThreads.max"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">次/秒</span>
          </div>
        </SettingRow>

        <SettingRow
          label="启用秒传等待"
          prop="uploadRapidWaitEnabled"
          description="上传初始化未命中秒传时，按配置重复尝试秒传；默认关闭。"
        >
          <el-switch
            v-model="formData.uploadRapidWaitEnabled"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading"
          />
        </SettingRow>

        <SettingRow
          label="最小等待文件大小"
          prop="uploadRapidWaitMinSizeMB"
          description="小于该大小的文件不进入秒传等待。设置为 0 表示不限制。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.uploadRapidWaitMinSizeMB"
              :min="0"
              :step="100"
              :precision="0"
              :disabled="loading || !formData.uploadRapidWaitEnabled"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">MB</span>
          </div>
        </SettingRow>

        <SettingRow
          label="强制等待文件大小"
          prop="uploadRapidWaitForceSizeMB"
          description="达到该大小的文件会等待到超时。设置为 0 表示不启用强制等待。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.uploadRapidWaitForceSizeMB"
              :min="0"
              :step="100"
              :precision="0"
              :disabled="loading || !formData.uploadRapidWaitEnabled"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">MB</span>
          </div>
        </SettingRow>

        <SettingRow
          label="等待间隔"
          prop="uploadRapidWaitIntervalSeconds"
          description="没秒传成功时，每隔多少秒再问一次 115。间隔越短越快发现秒传，接口请求也会更多。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.uploadRapidWaitIntervalSeconds"
              :min="RAPID_WAIT_LIMITS.intervalSeconds.min"
              :max="RAPID_WAIT_LIMITS.intervalSeconds.max"
              :step="10"
              :precision="0"
              :disabled="loading || !formData.uploadRapidWaitEnabled"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
        </SettingRow>

        <SettingRow
          label="等待超时"
          prop="uploadRapidWaitTimeoutSeconds"
          description="最多等多久。到点后就停止等待，不会因为上面的间隔更长而多等；设置为 0 表示不等待，未命中秒传时直接进入真实上传。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.uploadRapidWaitTimeoutSeconds"
              :min="RAPID_WAIT_LIMITS.timeoutSeconds.min"
              :max="RAPID_WAIT_LIMITS.timeoutSeconds.max"
              :step="60"
              :precision="0"
              :disabled="loading || !formData.uploadRapidWaitEnabled"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
        </SettingRow>

        <SettingRow
          label="超时后跳过真实上传"
          prop="uploadRapidWaitSkipUpload"
          description="开启后，秒传等待超时不会进入分片上传；该任务不会生成后续 STRM。"
        >
          <el-switch
            v-model="formData.uploadRapidWaitSkipUpload"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading || !formData.uploadRapidWaitEnabled"
          />
        </SettingRow>
      </SettingSection>

      <SettingSection title="OpenList" description="控制 OpenList 接口并发数与失败重试策略">
        <SettingRow
          label="OpenList 接口并发数量"
          prop="openlistQPS"
          description="控制 OpenList 接口同时执行的请求数，影响同步速度，范围 2 到 10。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.openlistQPS"
              :min="THREAD_LIMITS.openlistQPS.min"
              :max="THREAD_LIMITS.openlistQPS.max"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">个</span>
          </div>
        </SettingRow>

        <SettingRow
          label="OpenList 接口重试次数"
          prop="openlistRetryCount"
          description="OpenList 接口请求失败后的重试次数。超过次数仍失败时会停止同步；次数越多，失败场景下耗时越长。范围 1 到 10。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.openlistRetryCount"
              :min="THREAD_LIMITS.openlistRetry.min"
              :max="THREAD_LIMITS.openlistRetry.max"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">次</span>
          </div>
        </SettingRow>

        <SettingRow
          label="OpenList 接口重试间隔"
          prop="openlistRetryDelay"
          description="OpenList 接口每次重试的间隔时间，间隔越大失败后恢复越慢，范围 30 到 3600 秒。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.openlistRetryDelay"
              :min="THREAD_LIMITS.openlistRetryDelay.min"
              :max="THREAD_LIMITS.openlistRetryDelay.max"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="百度网盘"
        description="独立控制百度网盘开放平台接口请求速率，避免触发频控限流"
      >
        <SettingRow
          label="百度网盘接口每秒请求数量"
          prop="baiduPanApiQPS"
          description="控制百度网盘开放平台每秒请求上限，独立于 115 速率，范围 1 到 10，默认 3。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.baiduPanApiQPS"
              :min="THREAD_LIMITS.baiduPanApiQPS.min"
              :max="THREAD_LIMITS.baiduPanApiQPS.max"
              :step="1"
              :precision="0"
              :disabled="loading"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">次/秒</span>
          </div>
        </SettingRow>

        <div class="advanced-collapse-wrapper">
          <el-collapse
            v-model="advancedExpanded"
            class="transfer-advanced-collapse"
            @change="handleAdvancedCollapseChange"
          >
            <el-collapse-item name="advanced">
              <template #title>
                <div class="advanced-collapse-title">
                  <span class="advanced-collapse-title__main">高级设置</span>
                  <span class="advanced-collapse-title__sub">
                    自定义授权中转服务与百度网盘 AppID，保存后立即生效
                  </span>
                </div>
              </template>

              <div class="advanced-collapse-body">
                <p class="advanced-collapse-note">
                  以下参数仅在需要自建授权中转服务或使用自定义百度网盘应用时修改；留空将使用默认配置，保存后立即生效（免重启）。
                </p>

                <SettingsFeedbackAlert
                  :status="advancedLoadError"
                  class="advanced-load-error"
                  @close="advancedLoadError = null"
                />

                <div
                  v-if="!advancedLoaded && !advancedLoading && advancedLoadError"
                  class="advanced-retry-row"
                >
                  <el-button size="small" :loading="advancedLoading" @click="loadAdvancedSettings">
                    重试加载高级设置
                  </el-button>
                </div>

                <SettingRow
                  layout="stacked"
                  label="115 授权中转地址"
                  prop="authServer"
                  :error="advancedFieldErrors.authServer"
                  description="115 OAuth 授权中转服务地址（仅支持 http:// 或 https://），留空使用系统默认地址。"
                >
                  <el-input
                    v-model="advancedData.authServer"
                    :disabled="advancedDisabled"
                    aria-label="115 授权中转地址"
                    placeholder="例如：https://auth.example.com"
                    clearable
                    class="limited-width-input qms-mono"
                    @input="advancedFieldErrors.authServer = ''"
                  />
                </SettingRow>

                <SettingRow
                  layout="stacked"
                  label="新版授权中转地址"
                  prop="newAuthServer"
                  :error="advancedFieldErrors.newAuthServer"
                  description="新版 115 与百度网盘授权中转服务地址（仅支持 http:// 或 https://），留空使用系统默认地址。"
                >
                  <el-input
                    v-model="advancedData.newAuthServer"
                    :disabled="advancedDisabled"
                    aria-label="新版授权中转地址"
                    placeholder="例如：https://auth-v2.example.com"
                    clearable
                    class="limited-width-input qms-mono"
                    @input="advancedFieldErrors.newAuthServer = ''"
                  />
                </SettingRow>

                <SettingRow
                  layout="stacked"
                  label="百度网盘 AppID"
                  prop="baiduPanAppId"
                  :error="advancedFieldErrors.baiduPanAppId"
                  description="自定义百度网盘开放平台 AppID，最长 128 个字符，留空使用系统默认值。"
                >
                  <el-input
                    v-model="advancedData.baiduPanAppId"
                    :disabled="advancedDisabled"
                    maxlength="128"
                    aria-label="百度网盘 AppID"
                    placeholder="留空使用默认 AppID"
                    clearable
                    class="limited-width-input qms-mono"
                    @input="advancedFieldErrors.baiduPanAppId = ''"
                  />
                </SettingRow>
              </div>
            </el-collapse-item>
          </el-collapse>
        </div>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :loading="loading"
              :disabled="!configLoaded"
              :icon="Check"
              @click="saveSettings"
            >
              保存设置
            </el-button>
            <el-button
              v-if="!configLoaded"
              size="large"
              :loading="loading"
              @click="loadTransferSettings"
            >
              重新加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <!-- 加载失败显示 -->
    <SettingsFeedbackAlert :status="loadError" class="save-status" @close="loadError = null" />

    <div class="security-content">
      <div class="warning-section">
        <el-alert title="使用提示" type="warning" :closable="false" show-icon>
          <template #default>
            请求频率过高可能导致 115 或百度网盘提示访问量过高，一般建议总并发控制在合理范围内。<br />
            如果还授权了其他第三方平台，也要把它们的请求量一起算进去。<br />
            如果日志提示访问量过高或触发限流，请适当降低对应网盘的每秒请求数量。<br />
            如果下载文件时出现 403，请降低同时下载任务数量。<br />
          </template>
        </el-alert>
      </div>
    </div>

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="loading"
      :save-disabled="!configLoaded"
      @save="saveSettings"
      @discard="discardChanges"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, shallowRef } from 'vue'
import { Check } from '@element-plus/icons-vue'
import { PROXY_PORT_RANGE, THREAD_LIMITS } from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { isAPIResponse } from '@/http/envelope'
import { parseHttpError, type ParsedHttpError } from '@/http/errors'
import type { APIFieldError, APIResponse } from '@/api/types'
import {
  fetchAdvancedSettings,
  fetchTransferProviderSettings,
  saveAdvancedSettings,
  saveTransferProviderSettings,
  systemSettingsPublicMessages,
  type TransferProviderSettings,
  type TransferProviderSettingsPayload,
} from '@/api/systemSettings'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { cloneSettingsValue, useSettingsDirty } from '@/composables/useSettingsDirty'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'

type OptionalNumber = number | null | undefined

interface TransferFormState {
  downloadThreads: OptionalNumber
  uploadThreads: OptionalNumber
  fileDetailThreads: OptionalNumber
  openlistQPS: OptionalNumber
  openlistRetryCount: OptionalNumber
  openlistRetryDelay: OptionalNumber
  baiduPanApiQPS: OptionalNumber
  fileListPageSize: OptionalNumber
  uploadRapidWaitEnabled: boolean
  uploadRapidWaitTimeoutSeconds: OptionalNumber
  uploadRapidWaitIntervalSeconds: OptionalNumber
  uploadRapidWaitMinSizeMB: OptionalNumber
  uploadRapidWaitForceSizeMB: OptionalNumber
  uploadRapidWaitSkipUpload: boolean
}

interface AdvancedProviderFormState {
  authServer: string
  newAuthServer: string
  baiduPanAppId: string
}

interface CombinedDirtySnapshot {
  transfer: TransferFormState
  advancedLoaded: boolean
  advanced: AdvancedProviderFormState
}

const DEFAULT_BAIDUPAN_API_QPS = 3
const MAX_BAIDUPAN_APP_ID_LENGTH = 128
const MAX_RAPID_WAIT_SIZE_MB = Math.floor(Number.MAX_SAFE_INTEGER / (1024 * 1024))
const RAPID_WAIT_LIMITS = {
  intervalSeconds: { min: 1, max: 3600 },
  timeoutSeconds: { min: 0, max: 86400 },
} as const

const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(['thread-settings'])
const transferLoadGate = useActiveRequestGate()
const advancedLoadGate = useActiveRequestGate()
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()

const loading = shallowRef(false)
const configLoaded = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)

const advancedExpanded = ref<string[]>([])
const advancedLoading = shallowRef(false)
const advancedLoaded = shallowRef(false)
const advancedLoadError = shallowRef<SettingsFeedback | null>(null)

const formData = reactive<TransferFormState>({
  downloadThreads: 1,
  uploadThreads: 1,
  fileDetailThreads: 3,
  openlistQPS: 2,
  openlistRetryCount: 1,
  openlistRetryDelay: 30,
  baiduPanApiQPS: DEFAULT_BAIDUPAN_API_QPS,
  fileListPageSize: 1150,
  uploadRapidWaitEnabled: false,
  uploadRapidWaitTimeoutSeconds: 0,
  uploadRapidWaitIntervalSeconds: 60,
  uploadRapidWaitMinSizeMB: 0,
  uploadRapidWaitForceSizeMB: 0,
  uploadRapidWaitSkipUpload: false,
})

const advancedData = reactive<AdvancedProviderFormState>({
  authServer: '',
  newAuthServer: '',
  baiduPanAppId: '',
})

const advancedFieldErrors = reactive({
  authServer: '',
  newAuthServer: '',
  baiduPanAppId: '',
})

const savedTransferBaseline = ref<TransferFormState | null>(null)
const savedAdvancedBaseline = ref<AdvancedProviderFormState | null>(null)

const clearAdvancedFieldErrors = () => {
  advancedFieldErrors.authServer = ''
  advancedFieldErrors.newAuthServer = ''
  advancedFieldErrors.baiduPanAppId = ''
}

const getDirtySnapshot = (): CombinedDirtySnapshot => ({
  transfer: { ...formData },
  advancedLoaded: advancedLoaded.value,
  advanced: {
    authServer: advancedData.authServer.trim(),
    newAuthServer: advancedData.newAuthServer.trim(),
    baiduPanAppId: advancedData.baiduPanAppId.trim(),
  },
})

const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard,
} = useSettingsDirty(getDirtySnapshot, {
  restore(snapshot) {
    Object.assign(formData, snapshot.transfer)
    if (snapshot.advancedLoaded) {
      Object.assign(advancedData, snapshot.advanced)
    }
    clearAdvancedFieldErrors()
  },
})

const advancedDisabled = computed(
  () => loading.value || advancedLoading.value || !advancedLoaded.value,
)

const hasTransferChanges = computed(() => {
  if (!savedTransferBaseline.value) return true
  const base = savedTransferBaseline.value
  return (
    formData.downloadThreads !== base.downloadThreads ||
    formData.uploadThreads !== base.uploadThreads ||
    formData.fileDetailThreads !== base.fileDetailThreads ||
    formData.openlistQPS !== base.openlistQPS ||
    formData.openlistRetryCount !== base.openlistRetryCount ||
    formData.openlistRetryDelay !== base.openlistRetryDelay ||
    formData.baiduPanApiQPS !== base.baiduPanApiQPS ||
    formData.fileListPageSize !== base.fileListPageSize ||
    formData.uploadRapidWaitEnabled !== base.uploadRapidWaitEnabled ||
    formData.uploadRapidWaitTimeoutSeconds !== base.uploadRapidWaitTimeoutSeconds ||
    formData.uploadRapidWaitIntervalSeconds !== base.uploadRapidWaitIntervalSeconds ||
    formData.uploadRapidWaitMinSizeMB !== base.uploadRapidWaitMinSizeMB ||
    formData.uploadRapidWaitForceSizeMB !== base.uploadRapidWaitForceSizeMB ||
    formData.uploadRapidWaitSkipUpload !== base.uploadRapidWaitSkipUpload
  )
})

const hasAdvancedChanges = computed(() => {
  if (!advancedLoaded.value || !savedAdvancedBaseline.value) return false
  const base = savedAdvancedBaseline.value
  return (
    advancedData.authServer.trim() !== base.authServer ||
    advancedData.newAuthServer.trim() !== base.newAuthServer ||
    advancedData.baiduPanAppId.trim() !== base.baiduPanAppId
  )
})

const discardChanges = () => {
  if (discard()) {
    clearAdvancedFieldErrors()
  }
}

const bytesToMB = (value: number | undefined): number => {
  if (!value || value <= 0) {
    return 0
  }
  return Math.round(value / 1024 / 1024)
}

const mbToBytes = (value: number): number => {
  if (!value || value <= 0) {
    return 0
  }
  return Math.round(value * 1024 * 1024)
}

const applyTransferResponse = (settings: TransferProviderSettings) => {
  formData.downloadThreads = settings.download_threads
  formData.uploadThreads = settings.upload_threads ?? 1
  formData.fileDetailThreads = settings.file_detail_threads
  formData.openlistQPS = settings.openlist_qps
  formData.openlistRetryCount = settings.openlist_retry
  formData.openlistRetryDelay = settings.openlist_retry_delay
  formData.baiduPanApiQPS = settings.baidupan_api_qps || DEFAULT_BAIDUPAN_API_QPS
  formData.fileListPageSize = settings.file_list_page_size || 1150
  formData.uploadRapidWaitEnabled = settings.upload_rapid_wait_enabled === 1
  formData.uploadRapidWaitTimeoutSeconds = settings.upload_rapid_wait_timeout_seconds || 0
  formData.uploadRapidWaitIntervalSeconds = settings.upload_rapid_wait_interval_seconds || 60
  formData.uploadRapidWaitMinSizeMB = bytesToMB(settings.upload_rapid_wait_min_size)
  formData.uploadRapidWaitForceSizeMB = bytesToMB(settings.upload_rapid_wait_force_size)
  formData.uploadRapidWaitSkipUpload = settings.upload_rapid_wait_skip_upload === 1
}

const syncDirtyBaseline = () => {
  if (!configLoaded.value) return
  markSaved({
    transfer: cloneSettingsValue(savedTransferBaseline.value ?? { ...formData }),
    advancedLoaded: advancedLoaded.value,
    advanced: cloneSettingsValue(
      savedAdvancedBaseline.value ?? {
        authServer: advancedData.authServer.trim(),
        newAuthServer: advancedData.newAuthServer.trim(),
        baiduPanAppId: advancedData.baiduPanAppId.trim(),
      },
    ),
  })
}

onMounted(() => {
  void loadTransferSettings()
})

async function loadTransferSettings() {
  if (loading.value) return
  const requestId = transferLoadGate.next()
  loadError.value = null
  try {
    loading.value = true
    const settings = await fetchTransferProviderSettings(http)
    if (!transferLoadGate.isCurrent(requestId) || !isActive()) return

    applyTransferResponse(settings)
    configLoaded.value = true
    savedTransferBaseline.value = { ...formData }
    syncDirtyBaseline()
  } catch (error) {
    if (!transferLoadGate.isCurrent(requestId) || !isActive()) return
    if (!configLoaded.value) resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取网盘与传输策略失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取网盘与传输策略失败：', parsed.diagnostics)
    if (!configLoaded.value) {
      loadError.value = {
        title: '获取网盘与传输策略失败',
        type: 'error',
        description: parsed.message,
      }
    }
  } finally {
    if (transferLoadGate.isCurrent(requestId) && isMounted()) loading.value = false
  }
}

async function loadAdvancedSettings() {
  if (advancedLoading.value) return
  const requestId = advancedLoadGate.next()
  advancedLoadError.value = null
  advancedLoading.value = true
  try {
    const data = await fetchAdvancedSettings(http)
    if (!advancedLoadGate.isCurrent(requestId) || !isActive()) return

    advancedData.authServer = data.auth_server ?? ''
    advancedData.newAuthServer = data.new_auth_server ?? ''
    advancedData.baiduPanAppId = data.baidupan_app_id ?? ''
    clearAdvancedFieldErrors()
    advancedLoaded.value = true
    savedAdvancedBaseline.value = {
      authServer: advancedData.authServer.trim(),
      newAuthServer: advancedData.newAuthServer.trim(),
      baiduPanAppId: advancedData.baiduPanAppId.trim(),
    }
    syncDirtyBaseline()
  } catch (error) {
    if (!advancedLoadGate.isCurrent(requestId) || !isActive()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取高级设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取高级设置失败：', parsed.diagnostics)
    advancedLoadError.value = {
      title: '获取高级设置失败',
      type: 'error',
      description: parsed.message,
    }
  } finally {
    if (advancedLoadGate.isCurrent(requestId) && isMounted()) advancedLoading.value = false
  }
}

function handleAdvancedCollapseChange(activeNames: string | number | Array<string | number>) {
  const expanded = Array.isArray(activeNames)
    ? activeNames.includes('advanced')
    : activeNames === 'advanced'
  if (expanded && !advancedLoaded.value && !advancedLoading.value) {
    void loadAdvancedSettings()
  }
}

function validateIntegerField(
  label: string,
  value: OptionalNumber,
  min: number,
  max: number,
): string | null {
  if (typeof value !== 'number' || !Number.isInteger(value) || value < min || value > max) {
    return `${label}必须是 ${min} 到 ${max} 的整数`
  }
  return null
}

function validateNonNegativeSizeMB(label: string, value: OptionalNumber): string | null {
  if (
    typeof value !== 'number' ||
    !Number.isInteger(value) ||
    value < 0 ||
    value > MAX_RAPID_WAIT_SIZE_MB
  ) {
    return `${label}必须是大于等于 0 的有效整数`
  }
  return null
}

function validateOptionalHttpUrl(label: string, raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed) return null
  if (/\s/.test(trimmed)) {
    return `${label}不能包含空白字符`
  }
  const schemeMatch = /^([a-z][a-z\d+.-]*):\/\//i.exec(trimmed)
  if (!schemeMatch) {
    return `${label}必须是有效的 HTTP URL`
  }
  const scheme = schemeMatch[1]!.toLowerCase()
  if (scheme !== 'http' && scheme !== 'https') {
    return `${label}只支持 HTTP 或 HTTPS`
  }
  try {
    const parsed = new URL(trimmed)
    if (!parsed.hostname) {
      return `${label}必须是有效的 HTTP URL`
    }
    if (parsed.port) {
      const port = Number(parsed.port)
      if (!Number.isInteger(port) || port < PROXY_PORT_RANGE.min || port > PROXY_PORT_RANGE.max) {
        return `${label}端口必须在 ${PROXY_PORT_RANGE.min}-${PROXY_PORT_RANGE.max} 之间`
      }
    }
  } catch {
    return `${label}必须是有效的 HTTP URL`
  }
  return null
}

function validateAdvancedForm(): {
  auth_server: string
  new_auth_server: string
  baidupan_app_id: string
} | null {
  clearAdvancedFieldErrors()
  const authServerError = validateOptionalHttpUrl('115 授权中转地址', advancedData.authServer)
  if (authServerError) {
    advancedFieldErrors.authServer = authServerError
    return null
  }
  const newAuthServerError = validateOptionalHttpUrl('新版授权中转地址', advancedData.newAuthServer)
  if (newAuthServerError) {
    advancedFieldErrors.newAuthServer = newAuthServerError
    return null
  }
  const trimmedAppId = advancedData.baiduPanAppId.trim()
  if (Array.from(trimmedAppId).length > MAX_BAIDUPAN_APP_ID_LENGTH) {
    advancedFieldErrors.baiduPanAppId = `百度网盘 AppID 长度不能超过 ${MAX_BAIDUPAN_APP_ID_LENGTH} 个字符`
    return null
  }
  return {
    auth_server: advancedData.authServer.trim(),
    new_auth_server: advancedData.newAuthServer.trim(),
    baidupan_app_id: trimmedAppId,
  }
}

function buildValidatedTransferPayload():
  { payload: TransferProviderSettingsPayload } | { error: string } {
  const error =
    validateIntegerField(
      '同时下载任务数量',
      formData.downloadThreads,
      THREAD_LIMITS.downloadThreads.min,
      THREAD_LIMITS.downloadThreads.max,
    ) ??
    validateIntegerField(
      '同时上传任务数',
      formData.uploadThreads,
      THREAD_LIMITS.uploadThreads.min,
      THREAD_LIMITS.uploadThreads.max,
    ) ??
    validateIntegerField(
      '文件列表每页查询数量',
      formData.fileListPageSize,
      THREAD_LIMITS.fileListPageSize.min,
      THREAD_LIMITS.fileListPageSize.max,
    ) ??
    validateIntegerField(
      '115 接口每秒请求数量',
      formData.fileDetailThreads,
      THREAD_LIMITS.fileDetailThreads.min,
      THREAD_LIMITS.fileDetailThreads.max,
    ) ??
    validateIntegerField(
      'OpenList 接口并发数量',
      formData.openlistQPS,
      THREAD_LIMITS.openlistQPS.min,
      THREAD_LIMITS.openlistQPS.max,
    ) ??
    validateIntegerField(
      'OpenList 接口重试次数',
      formData.openlistRetryCount,
      THREAD_LIMITS.openlistRetry.min,
      THREAD_LIMITS.openlistRetry.max,
    ) ??
    validateIntegerField(
      'OpenList 接口重试间隔',
      formData.openlistRetryDelay,
      THREAD_LIMITS.openlistRetryDelay.min,
      THREAD_LIMITS.openlistRetryDelay.max,
    ) ??
    validateIntegerField(
      '百度网盘接口每秒请求数量',
      formData.baiduPanApiQPS,
      THREAD_LIMITS.baiduPanApiQPS.min,
      THREAD_LIMITS.baiduPanApiQPS.max,
    ) ??
    validateNonNegativeSizeMB('最小等待文件大小', formData.uploadRapidWaitMinSizeMB) ??
    validateNonNegativeSizeMB('强制等待文件大小', formData.uploadRapidWaitForceSizeMB) ??
    validateIntegerField(
      '等待间隔',
      formData.uploadRapidWaitIntervalSeconds,
      RAPID_WAIT_LIMITS.intervalSeconds.min,
      RAPID_WAIT_LIMITS.intervalSeconds.max,
    ) ??
    validateIntegerField(
      '等待超时',
      formData.uploadRapidWaitTimeoutSeconds,
      RAPID_WAIT_LIMITS.timeoutSeconds.min,
      RAPID_WAIT_LIMITS.timeoutSeconds.max,
    )

  if (error) {
    return { error }
  }

  return {
    payload: {
      download_threads: formData.downloadThreads as number,
      upload_threads: formData.uploadThreads as number,
      file_detail_threads: formData.fileDetailThreads as number,
      openlist_qps: formData.openlistQPS as number,
      openlist_retry: formData.openlistRetryCount as number,
      openlist_retry_delay: formData.openlistRetryDelay as number,
      baidupan_api_qps: formData.baiduPanApiQPS as number,
      file_list_page_size: formData.fileListPageSize as number,
      upload_rapid_wait_enabled: formData.uploadRapidWaitEnabled ? 1 : 0,
      upload_rapid_wait_timeout_seconds: formData.uploadRapidWaitTimeoutSeconds as number,
      upload_rapid_wait_interval_seconds: formData.uploadRapidWaitIntervalSeconds as number,
      upload_rapid_wait_min_size: mbToBytes(formData.uploadRapidWaitMinSizeMB as number),
      upload_rapid_wait_force_size: mbToBytes(formData.uploadRapidWaitForceSizeMB as number),
      upload_rapid_wait_skip_upload: formData.uploadRapidWaitSkipUpload ? 1 : 0,
    },
  }
}

function extractFieldErrors(failure: ParsedHttpError): APIFieldError[] {
  const response = failure.response
  if (!response || !isAPIResponse(response)) return []
  const body = response.data as APIResponse<unknown>
  return Array.isArray(body.field_errors) ? body.field_errors : []
}

function applyAdvancedFieldErrors(failure: ParsedHttpError) {
  for (const item of extractFieldErrors(failure)) {
    const localized = systemSettingsPublicMessages[`${item.field}：${item.message}`] ?? item.message
    if (item.field === 'auth_server') {
      advancedFieldErrors.authServer = localized
    } else if (item.field === 'new_auth_server') {
      advancedFieldErrors.newAuthServer = localized
    } else if (item.field === 'baidupan_app_id') {
      advancedFieldErrors.baiduPanAppId = localized
    }
  }
}

async function saveSettings() {
  if (!configLoaded.value || loading.value) return

  const shouldSaveAdvanced = advancedLoaded.value && hasAdvancedChanges.value
  const shouldSaveTransfer = hasTransferChanges.value || !shouldSaveAdvanced

  let transferPayload: TransferProviderSettingsPayload | null = null
  if (shouldSaveTransfer) {
    const validatedTransfer = buildValidatedTransferPayload()
    if ('error' in validatedTransfer) {
      close()
      notify({
        title: '保存失败',
        type: 'error',
        description: validatedTransfer.error,
      })
      return
    }
    transferPayload = validatedTransfer.payload
  }

  let advancedPayload: {
    auth_server: string
    new_auth_server: string
    baidupan_app_id: string
  } | null = null
  if (shouldSaveAdvanced) {
    advancedPayload = validateAdvancedForm()
    if (!advancedPayload) {
      if (!advancedExpanded.value.includes('advanced')) {
        advancedExpanded.value = ['advanced']
      }
      return
    }
  }

  close()
  loading.value = true
  let transferSaved = false
  let transferMessage = ''
  const accumulatedWarnings: string[] = []

  try {
    if (transferPayload) {
      const transferResult = await saveTransferProviderSettings(http, transferPayload)
      if (!isActive()) return
      applyTransferResponse(transferResult.data)
      savedTransferBaseline.value = { ...formData }
      transferSaved = true
      transferMessage = transferResult.message?.trim() ?? ''
      accumulatedWarnings.push(...transferResult.warnings)
      syncDirtyBaseline()
    }

    let advancedMessage = ''
    if (advancedPayload) {
      const advancedResult = await saveAdvancedSettings(http, advancedPayload)
      if (!isActive()) return
      advancedData.authServer = advancedResult.data.auth_server ?? ''
      advancedData.newAuthServer = advancedResult.data.new_auth_server ?? ''
      advancedData.baiduPanAppId = advancedResult.data.baidupan_app_id ?? ''
      clearAdvancedFieldErrors()
      savedAdvancedBaseline.value = {
        authServer: advancedData.authServer.trim(),
        newAuthServer: advancedData.newAuthServer.trim(),
        baiduPanAppId: advancedData.baiduPanAppId.trim(),
      }
      advancedMessage = advancedResult.message?.trim() ?? ''
      accumulatedWarnings.push(...advancedResult.warnings)
      syncDirtyBaseline()
    }

    const combinedMessage = [transferMessage, advancedMessage].filter(Boolean).join('；')
    notify(
      buildSettingsSaveFeedback(
        {
          message: combinedMessage || undefined,
          warnings: accumulatedWarnings,
        },
        {
          successTitle: '保存成功',
          warningTitle: '网盘与传输策略已保存，尚未完全生效',
          fallbackMessage: '网盘与传输策略已成功保存',
        },
      ),
    )
  } catch (error) {
    if (!isActive()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: transferSaved
        ? '高级设置保存失败，请核对后重试'
        : '保存网盘与传输策略失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存网盘与传输策略失败：', parsed.diagnostics)
    if (advancedPayload && (transferSaved || !transferPayload)) {
      applyAdvancedFieldErrors(parsed)
    }
    if (transferSaved) {
      const detailParts = [
        transferMessage || '网盘与传输策略已保存',
        ...accumulatedWarnings,
        `高级设置保存失败：${parsed.message}`,
      ]
      notify({
        title: '部分配置未保存',
        type: 'error',
        description: detailParts.join('；'),
      })
    } else {
      notify({
        title: '保存失败',
        type: 'error',
        description: parsed.message,
      })
    }
  } finally {
    if (isMounted()) loading.value = false
  }
}
</script>

<style scoped>
.thread-form {
  margin: 0;
}

.save-status {
  margin-top: 16px;
}

.security-content {
  margin-top: 20px;
}

.advanced-collapse-wrapper {
  border-top: 1px solid var(--qms-hairline);
}

.transfer-advanced-collapse {
  border: none;
}

.transfer-advanced-collapse :deep(.el-collapse-item__header) {
  height: auto;
  min-height: 54px;
  padding: 12px 20px;
  line-height: 1.45;
  background: transparent;
  border-bottom: none;
  color: var(--qms-text-primary);
}

.transfer-advanced-collapse :deep(.el-collapse-item__wrap) {
  border-bottom: none;
  background: transparent;
}

.transfer-advanced-collapse :deep(.el-collapse-item__content) {
  padding: 0;
}

.advanced-collapse-title {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 12px;
  min-width: 0;
  padding-right: 12px;
}

.advanced-collapse-title__main {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.advanced-collapse-title__sub {
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 400;
  color: var(--qms-text-secondary);
}

.advanced-collapse-body {
  border-top: 1px solid var(--qms-hairline);
  padding-bottom: 4px;
}

.advanced-collapse-note {
  margin: 0;
  padding: 12px 20px 6px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  line-height: 1.55;
}

.advanced-load-error {
  margin: 8px 20px;
}

.advanced-retry-row {
  padding: 0 20px 8px;
}

@media (max-width: 768px) {
  .transfer-advanced-collapse :deep(.el-collapse-item__header) {
    padding: 12px 16px;
  }

  .advanced-collapse-note {
    padding: 10px 16px 6px;
  }

  .advanced-load-error {
    margin: 8px 16px;
  }

  .advanced-retry-row {
    padding: 0 16px 8px;
  }
}
</style>
