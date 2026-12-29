<template>
  <div class="main-content-container thread-settings-container">
    <PageHeader />

    <el-form :model="formData" scroll-to-error class="thread-form" @submit.prevent="saveSettings">
      <SettingSection title="通用并发" description="控制下载、上传并发任务数与文件列表分页参数">
        <SettingRow
          label="同时下载任务数量"
          prop="downloadThreads"
          description="同时处理的下载任务数，也是每秒启动任务数的上限，范围 1 到 10。调低时让正在处理的任务完成，暂停状态不变"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.downloadThreads"
              aria-label="同时下载任务数量"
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
          description="同时处理的上传任务数，包含准备、上传和完成处理（115 秒传等待冷却期间自动释放名额，不阻塞其他上传），范围 1 到 10，默认 1。调低时让正在处理的任务完成，暂停状态不变。多个任务共用网盘接口请求上限，增加任务数不会提高每秒请求上限"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.uploadThreads"
              aria-label="同时上传任务数量"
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
          description="网盘文件列表接口每页返回的文件数量。网络较慢时可减小此值避免超时，范围 100 到 1150，默认 1150"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.fileListPageSize"
              aria-label="文件列表每页查询数量"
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
          description="控制 115 开放平台每秒请求上限，影响同步与文件查询速度，范围 2 到 10"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.fileDetailThreads"
              aria-label="115 接口每秒请求数量"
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
          description="无法立即秒传时，稍后再重试几次，默认关闭"
        >
          <el-switch
            v-model="formData.uploadRapidWaitEnabled"
            aria-label="启用秒传等待"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading"
          />
        </SettingRow>

        <div v-show="formData.uploadRapidWaitEnabled" class="rapid-wait-subfields">
          <SettingRow
            label="最小等待文件大小"
            prop="uploadRapidWaitMinSizeMiB"
            description="小于该大小的文件直接上传，不等待；0 表示不限"
          >
            <div class="setting-number-control">
              <el-input-number
                v-model="formData.uploadRapidWaitMinSizeMiB"
                aria-label="最小等待文件大小（MB）"
                :min="0"
                :max="MAX_SAFE_MIB"
                :step="100"
                :disabled="loading || !formData.uploadRapidWaitEnabled"
                controls-position="right"
                class="setting-number-input qms-tabular"
                @update:model-value="minSizeBaseline.edited = true"
              />
              <span class="field-unit">MB</span>
            </div>
            <template v-if="minSizeExactHint" #extra>
              <p>{{ minSizeExactHint }}</p>
            </template>
          </SettingRow>

          <SettingRow
            label="强制等待文件大小"
            prop="uploadRapidWaitForceSizeMiB"
            description="达到该大小时忽略最小大小限制，仍按次数与时长上限等待；0 表示不启用"
          >
            <div class="setting-number-control">
              <el-input-number
                v-model="formData.uploadRapidWaitForceSizeMiB"
                aria-label="强制等待文件大小（MB）"
                :min="0"
                :max="MAX_SAFE_MIB"
                :step="100"
                :disabled="loading || !formData.uploadRapidWaitEnabled"
                controls-position="right"
                class="setting-number-input qms-tabular"
                @update:model-value="forceSizeBaseline.edited = true"
              />
              <span class="field-unit">MB</span>
            </div>
            <template v-if="forceSizeExactHint" #extra>
              <p>{{ forceSizeExactHint }}</p>
            </template>
          </SettingRow>

          <SettingRow
            label="初始等待间隔"
            prop="uploadRapidWaitIntervalSeconds"
            description="首次重试前的等待时间；最大间隔更大时会自动拉长间隔"
          >
            <div class="setting-number-control">
              <el-input-number
                v-model="formData.uploadRapidWaitIntervalSeconds"
                aria-label="初始等待间隔（秒）"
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
            label="最大等待间隔"
            prop="uploadRapidWaitMaxIntervalSeconds"
            description="重试间隔拉长的上限；0 或等于初始间隔时保持固定间隔"
          >
            <div class="setting-number-control">
              <el-input-number
                v-model="formData.uploadRapidWaitMaxIntervalSeconds"
                aria-label="最大等待间隔（秒）"
                :min="RAPID_WAIT_LIMITS.maxIntervalSeconds.min"
                :max="RAPID_WAIT_LIMITS.maxIntervalSeconds.max"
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
            label="等待超时"
            prop="uploadRapidWaitTimeoutSeconds"
            description="最长等待时间，与最大次数先到为准；0 表示不限时长"
          >
            <div class="setting-number-control">
              <el-input-number
                v-model="formData.uploadRapidWaitTimeoutSeconds"
                aria-label="等待超时（秒）"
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
            label="最大等待次数"
            prop="uploadRapidWaitMaxAttempts"
            description="最多累计重试几次，与等待超时先到为准；0 表示不限次数"
          >
            <div class="setting-number-control">
              <el-input-number
                v-model="formData.uploadRapidWaitMaxAttempts"
                aria-label="最大等待次数（次）"
                :min="RAPID_WAIT_LIMITS.maxAttempts.min"
                :max="RAPID_WAIT_LIMITS.maxAttempts.max"
                :step="1"
                :precision="0"
                :disabled="loading || !formData.uploadRapidWaitEnabled"
                controls-position="right"
                class="setting-number-input qms-tabular"
              />
              <span class="field-unit">次</span>
            </div>
          </SettingRow>

          <SettingRow
            label="等待结束后跳过真实上传"
            prop="uploadRapidWaitSkipUpload"
            description="开启后，等完仍无法秒传时直接跳过，不上传也不生成 STRM"
          >
            <el-switch
              v-model="formData.uploadRapidWaitSkipUpload"
              aria-label="等待结束后跳过真实上传"
              :active-value="true"
              :inactive-value="false"
              :disabled="loading || !formData.uploadRapidWaitEnabled"
            />
          </SettingRow>

          <p
            class="rapid-wait-summary qms-tabular"
            :class="{ 'is-warning': rapidWaitSummary.warning }"
            role="status"
            aria-live="polite"
          >
            {{ rapidWaitSummary.text }}
          </p>
        </div>
      </SettingSection>

      <SettingSection title="OpenList" description="控制 OpenList 接口并发数与失败重试策略">
        <SettingRow
          label="OpenList 接口并发数量"
          prop="openlistQPS"
          description="控制 OpenList 接口同时执行的请求数，影响同步速度，范围 2 到 10"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.openlistQPS"
              aria-label="OpenList 接口并发数量"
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
          description="OpenList 接口请求失败后的重试次数，超过次数仍失败时会停止同步，范围 1 到 10"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.openlistRetryCount"
              aria-label="OpenList 接口重试次数"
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
          description="OpenList 接口每次重试的间隔时间，间隔越大失败后恢复越慢，范围 30 到 3600 秒"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.openlistRetryDelay"
              aria-label="OpenList 接口重试间隔（秒）"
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
          description="控制百度网盘开放平台每秒请求上限，独立于 115 速率，范围 1 到 10，默认 3"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.baiduPanApiQPS"
              aria-label="百度网盘接口每秒请求数量"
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

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              native-type="submit"
              size="large"
              :loading="loading"
              :disabled="!configLoaded"
              :icon="Check"
              @click.prevent="saveSettings"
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
    <SettingsFeedbackAlert
      :status="loadError"
      class="save-status qms-settings-save-status"
      @close="loadError = null"
    />

    <div class="security-content thread-usage-tips">
      <div class="warning-section">
        <el-alert title="使用提示" type="warning" :closable="false" show-icon>
          <template #default>
            <ul class="usage-tip-list">
              <li>请求频率过高可能导致 115 或百度网盘提示访问量过高，建议总并发控制在合理范围内</li>
              <li>若还授权了其他第三方平台，应将其请求量一并计入</li>
              <li>若日志提示访问量过高或触发限流，请适当降低对应网盘的每秒请求数量</li>
              <li>若下载文件时出现 403，请降低同时下载任务数量</li>
            </ul>
          </template>
        </el-alert>
      </div>
    </div>

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="loading"
      :save-disabled="!configLoaded"
      @save="saveSettings"
      @discard="discard"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef } from 'vue'
import { Check } from '@element-plus/icons-vue'
import { DEFAULT_BAIDUPAN_API_QPS, RAPID_WAIT_LIMITS, THREAD_LIMITS } from '@/constants/validation'
import {
  createLosslessMiBBaseline,
  formatExactBytesHint,
  MAX_SAFE_MIB,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'
import { validateIntegerRange } from '@/utils/formValidation'
import { formatDuration } from '@/utils/timeUtils'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import {
  fetchTransferProviderSettings,
  saveTransferProviderSettings,
  systemSettingsPublicMessages,
  type TransferProviderSettings,
  type TransferProviderSettingsPayload,
} from '@/api/systemSettings'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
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
  uploadRapidWaitMaxIntervalSeconds: OptionalNumber
  uploadRapidWaitMaxAttempts: OptionalNumber
  uploadRapidWaitMinSizeMiB: OptionalNumber
  uploadRapidWaitForceSizeMiB: OptionalNumber
  uploadRapidWaitSkipUpload: boolean
}

const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(['thread-settings'])
const transferLoadGate = useActiveRequestGate()
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()

const loading = shallowRef(false)
const configLoaded = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)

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
  uploadRapidWaitTimeoutSeconds: 1800,
  uploadRapidWaitIntervalSeconds: 60,
  uploadRapidWaitMaxIntervalSeconds: 900,
  uploadRapidWaitMaxAttempts: 5,
  uploadRapidWaitMinSizeMiB: 0,
  uploadRapidWaitForceSizeMiB: 0,
  uploadRapidWaitSkipUpload: false,
})

interface TransferDirtySnapshot {
  form: TransferFormState
  uploadRapidWaitMinSizeBytes: number | null
  uploadRapidWaitForceSizeBytes: number | null
}

const minSizeBaseline = reactive<LosslessMiBBaseline>(createLosslessMiBBaseline(0))
const forceSizeBaseline = reactive<LosslessMiBBaseline>(createLosslessMiBBaseline(0))
const minSizeExactHint = computed(() => formatExactBytesHint(minSizeBaseline))
const forceSizeExactHint = computed(() => formatExactBytesHint(forceSizeBaseline))

const rapidWaitSummary = computed<{ text: string; warning: boolean }>(() => {
  const interval = formData.uploadRapidWaitIntervalSeconds
  const maxInterval = formData.uploadRapidWaitMaxIntervalSeconds
  const timeout = formData.uploadRapidWaitTimeoutSeconds
  const maxAttempts = formData.uploadRapidWaitMaxAttempts

  if (
    typeof interval !== 'number' ||
    !Number.isInteger(interval) ||
    interval < RAPID_WAIT_LIMITS.intervalSeconds.min ||
    interval > RAPID_WAIT_LIMITS.intervalSeconds.max
  ) {
    return { text: '当前生效：请填写有效的初始等待间隔', warning: true }
  }
  if (
    typeof maxInterval !== 'number' ||
    !Number.isInteger(maxInterval) ||
    maxInterval < RAPID_WAIT_LIMITS.maxIntervalSeconds.min ||
    maxInterval > RAPID_WAIT_LIMITS.maxIntervalSeconds.max
  ) {
    return { text: '当前生效：请填写有效的最大等待间隔', warning: true }
  }
  if (maxInterval > 0 && maxInterval < interval) {
    return { text: '当前生效：最大等待间隔不能小于初始等待间隔', warning: true }
  }
  if (
    typeof timeout !== 'number' ||
    !Number.isInteger(timeout) ||
    timeout < RAPID_WAIT_LIMITS.timeoutSeconds.min ||
    timeout > RAPID_WAIT_LIMITS.timeoutSeconds.max ||
    typeof maxAttempts !== 'number' ||
    !Number.isInteger(maxAttempts) ||
    maxAttempts < RAPID_WAIT_LIMITS.maxAttempts.min ||
    maxAttempts > RAPID_WAIT_LIMITS.maxAttempts.max
  ) {
    return { text: '当前生效：请填写有效的等待超时与最大等待次数', warning: true }
  }
  if (timeout === 0 && maxAttempts === 0) {
    return {
      text: '当前生效：等待超时与最大次数均为 0，不会进入秒传等待',
      warning: true,
    }
  }

  const intervalText =
    maxInterval > interval
      ? `从 ${formatDuration(interval)}起逐步拉长至 ${formatDuration(maxInterval)}重试`
      : `每 ${formatDuration(interval)}固定重试一次`

  let limitText: string
  if (timeout > 0 && maxAttempts > 0) {
    limitText = `最多 ${maxAttempts} 次或 ${formatDuration(timeout)}（先到为准）`
  } else if (timeout > 0) {
    limitText = `最多等待 ${formatDuration(timeout)}`
  } else {
    limitText = `最多重试 ${maxAttempts} 次`
  }

  const endActionText = formData.uploadRapidWaitSkipUpload ? '未命中则跳过上传' : '未命中则正常上传'
  return {
    text: `当前生效：${intervalText}，${limitText}，${endActionText}`,
    warning: false,
  }
})

const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard,
} = useSettingsDirty<TransferDirtySnapshot>(
  () => ({
    form: { ...formData },
    uploadRapidWaitMinSizeBytes: resolveLosslessBytes(
      minSizeBaseline,
      formData.uploadRapidWaitMinSizeMiB,
    ),
    uploadRapidWaitForceSizeBytes: resolveLosslessBytes(
      forceSizeBaseline,
      formData.uploadRapidWaitForceSizeMiB,
    ),
  }),
  {
    restore(snapshot) {
      Object.assign(formData, snapshot.form)
      minSizeBaseline.edited = false
      forceSizeBaseline.edited = false
    },
  },
)

const applyTransferResponse = (settings: TransferProviderSettings) => {
  formData.downloadThreads = settings.download_threads
  formData.uploadThreads = settings.upload_threads ?? 1
  formData.fileDetailThreads = settings.file_detail_threads
  formData.openlistQPS = settings.openlist_qps
  formData.openlistRetryCount = settings.openlist_retry
  formData.openlistRetryDelay = settings.openlist_retry_delay_seconds
  formData.baiduPanApiQPS = settings.baidupan_api_qps || DEFAULT_BAIDUPAN_API_QPS
  formData.fileListPageSize = settings.file_list_page_size || 1150
  formData.uploadRapidWaitEnabled = settings.upload_rapid_wait_enabled === 1
  formData.uploadRapidWaitTimeoutSeconds = settings.upload_rapid_wait_timeout_seconds ?? 0
  formData.uploadRapidWaitIntervalSeconds = settings.upload_rapid_wait_interval_seconds || 60
  formData.uploadRapidWaitMaxIntervalSeconds = settings.upload_rapid_wait_max_interval_seconds ?? 0
  formData.uploadRapidWaitMaxAttempts = settings.upload_rapid_wait_max_attempts ?? 0
  Object.assign(minSizeBaseline, createLosslessMiBBaseline(settings.upload_rapid_wait_min_size))
  Object.assign(forceSizeBaseline, createLosslessMiBBaseline(settings.upload_rapid_wait_force_size))
  formData.uploadRapidWaitMinSizeMiB = minSizeBaseline.displayMiB
  formData.uploadRapidWaitForceSizeMiB = forceSizeBaseline.displayMiB
  formData.uploadRapidWaitSkipUpload = settings.upload_rapid_wait_skip_upload === 1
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
    markSaved()
  } catch (error) {
    if (!transferLoadGate.isCurrent(requestId) || !isActive()) return
    if (!configLoaded.value) resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取并发与限流设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取并发与限流设置失败：', parsed.diagnostics)
    if (!configLoaded.value) {
      loadError.value = {
        title: '获取并发与限流设置失败',
        type: 'error',
        description: parsed.message,
      }
    }
  } finally {
    if (transferLoadGate.isCurrent(requestId) && isMounted()) loading.value = false
  }
}

function validateNonNegativeSizeMiB(
  label: string,
  baseline: LosslessMiBBaseline,
  value: OptionalNumber,
): string | null {
  if (resolveLosslessBytes(baseline, value) === null) {
    return `${label}必须是大于等于 0 的有效数字`
  }
  return null
}

function buildValidatedTransferPayload():
  { payload: TransferProviderSettingsPayload } | { error: string } {
  const error =
    validateIntegerRange(
      formData.downloadThreads,
      THREAD_LIMITS.downloadThreads.min,
      THREAD_LIMITS.downloadThreads.max,
      '同时下载任务数量',
    ) ??
    validateIntegerRange(
      formData.uploadThreads,
      THREAD_LIMITS.uploadThreads.min,
      THREAD_LIMITS.uploadThreads.max,
      '同时上传任务数',
    ) ??
    validateIntegerRange(
      formData.fileListPageSize,
      THREAD_LIMITS.fileListPageSize.min,
      THREAD_LIMITS.fileListPageSize.max,
      '文件列表每页查询数量',
    ) ??
    validateIntegerRange(
      formData.fileDetailThreads,
      THREAD_LIMITS.fileDetailThreads.min,
      THREAD_LIMITS.fileDetailThreads.max,
      '115 接口每秒请求数量',
    ) ??
    validateIntegerRange(
      formData.openlistQPS,
      THREAD_LIMITS.openlistQPS.min,
      THREAD_LIMITS.openlistQPS.max,
      'OpenList 接口并发数量',
    ) ??
    validateIntegerRange(
      formData.openlistRetryCount,
      THREAD_LIMITS.openlistRetry.min,
      THREAD_LIMITS.openlistRetry.max,
      'OpenList 接口重试次数',
    ) ??
    validateIntegerRange(
      formData.openlistRetryDelay,
      THREAD_LIMITS.openlistRetryDelay.min,
      THREAD_LIMITS.openlistRetryDelay.max,
      'OpenList 接口重试间隔',
    ) ??
    validateIntegerRange(
      formData.baiduPanApiQPS,
      THREAD_LIMITS.baiduPanApiQPS.min,
      THREAD_LIMITS.baiduPanApiQPS.max,
      '百度网盘接口每秒请求数量',
    ) ??
    validateNonNegativeSizeMiB(
      '最小等待文件大小',
      minSizeBaseline,
      formData.uploadRapidWaitMinSizeMiB,
    ) ??
    validateNonNegativeSizeMiB(
      '强制等待文件大小',
      forceSizeBaseline,
      formData.uploadRapidWaitForceSizeMiB,
    ) ??
    validateIntegerRange(
      formData.uploadRapidWaitIntervalSeconds,
      RAPID_WAIT_LIMITS.intervalSeconds.min,
      RAPID_WAIT_LIMITS.intervalSeconds.max,
      '初始等待间隔',
    ) ??
    validateIntegerRange(
      formData.uploadRapidWaitMaxIntervalSeconds,
      RAPID_WAIT_LIMITS.maxIntervalSeconds.min,
      RAPID_WAIT_LIMITS.maxIntervalSeconds.max,
      '最大等待间隔',
    ) ??
    validateIntegerRange(
      formData.uploadRapidWaitTimeoutSeconds,
      RAPID_WAIT_LIMITS.timeoutSeconds.min,
      RAPID_WAIT_LIMITS.timeoutSeconds.max,
      '等待超时',
    ) ??
    validateIntegerRange(
      formData.uploadRapidWaitMaxAttempts,
      RAPID_WAIT_LIMITS.maxAttempts.min,
      RAPID_WAIT_LIMITS.maxAttempts.max,
      '最大等待次数',
    )

  if (error) {
    return { error }
  }

  const intervalSeconds = formData.uploadRapidWaitIntervalSeconds as number
  const maxIntervalSeconds = formData.uploadRapidWaitMaxIntervalSeconds as number
  if (maxIntervalSeconds > 0 && maxIntervalSeconds < intervalSeconds) {
    return { error: '最大等待间隔不能小于初始等待间隔' }
  }

  return {
    payload: {
      download_threads: formData.downloadThreads as number,
      upload_threads: formData.uploadThreads as number,
      file_detail_threads: formData.fileDetailThreads as number,
      openlist_qps: formData.openlistQPS as number,
      openlist_retry: formData.openlistRetryCount as number,
      openlist_retry_delay_seconds: formData.openlistRetryDelay as number,
      baidupan_api_qps: formData.baiduPanApiQPS as number,
      file_list_page_size: formData.fileListPageSize as number,
      upload_rapid_wait_enabled: formData.uploadRapidWaitEnabled ? 1 : 0,
      upload_rapid_wait_timeout_seconds: formData.uploadRapidWaitTimeoutSeconds as number,
      upload_rapid_wait_interval_seconds: intervalSeconds,
      upload_rapid_wait_max_interval_seconds: maxIntervalSeconds,
      upload_rapid_wait_max_attempts: formData.uploadRapidWaitMaxAttempts as number,
      upload_rapid_wait_min_size: resolveLosslessBytes(
        minSizeBaseline,
        formData.uploadRapidWaitMinSizeMiB,
      )!,
      upload_rapid_wait_force_size: resolveLosslessBytes(
        forceSizeBaseline,
        formData.uploadRapidWaitForceSizeMiB,
      )!,
      upload_rapid_wait_skip_upload: formData.uploadRapidWaitSkipUpload ? 1 : 0,
    },
  }
}

async function saveSettings() {
  if (!configLoaded.value || loading.value) return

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

  close()
  loading.value = true

  try {
    const result = await saveTransferProviderSettings(http, validatedTransfer.payload)
    if (!isActive()) return
    applyTransferResponse(result.data)
    markSaved()

    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        warningTitle: '并发与限流设置已保存，尚未完全生效',
        fallbackMessage: '并发与限流设置已成功保存',
      }),
    )
  } catch (error) {
    if (!isActive()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存并发与限流设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存并发与限流设置失败：', parsed.diagnostics)
    notify({
      title: '保存失败',
      type: 'error',
      description: parsed.message,
    })
  } finally {
    if (isMounted()) loading.value = false
  }
}
</script>

<style scoped>
.rapid-wait-subfields {
  position: relative;
}

.rapid-wait-subfields::before {
  content: '';
  position: absolute;
  top: 0;
  left: 20px;
  right: 20px;
  height: 1px;
  background: var(--qms-hairline);
}

.rapid-wait-summary {
  margin: 4px 20px 16px;
  padding: 8px 12px;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-sm);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-caption);
  line-height: 1.5;
}

.rapid-wait-summary.is-warning {
  color: var(--qms-warning);
  background: var(--qms-warning-soft);
  border-color: var(--qms-warning-border);
}

@media (max-width: 768px) {
  .rapid-wait-subfields::before {
    left: 14px;
    right: 14px;
  }

  .rapid-wait-summary {
    margin: 4px 14px 12px;
  }
}

.thread-usage-tips {
  margin-top: 20px;
}

.usage-tip-list {
  margin: 0;
  padding-left: 18px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
</style>
