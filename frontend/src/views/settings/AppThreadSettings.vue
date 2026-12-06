<template>
  <div class="main-content-container thread-settings-container">
    <PageHeader />

    <el-form :model="formData" class="thread-form" @submit.prevent>
      <SettingSection title="任务与接口并发" description="控制下载、上传及网盘接口的并发与分页参数">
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
          description="同时处理的上传任务数，包含准备、秒传等待和完成处理，范围 1 到 10，默认 1。调低时让正在处理的任务完成，暂停状态不变。多个任务共用 115 接口请求上限，增加任务数不会提高每秒请求上限。"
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
          label="网盘接口每秒请求数量"
          prop="fileDetailThreads"
          description="控制 115 或百度网盘开放平台每秒请求数，影响同步速度，范围 2 到 10。"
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

        <SettingRow
          label="115 文件列表每页查询数量"
          prop="fileListPageSize"
          description="115 网盘文件列表接口每页返回的文件数量。网络较慢时可减小此值避免超时，范围 100 到 1150，默认 1150。"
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
        title="115 直链缓存有效性检查"
        description="控制直链缓存命中后的 HEAD 探测与超时上限"
      >
        <SettingRow
          label="启用有效性检查"
          prop="urlValidityCheckEnabled"
          description="仅影响 115 直链缓存命中后的 HEAD 检查。关闭后会直接使用缓存链接，不会发起 HEAD。"
        >
          <el-switch
            v-model="formData.urlValidityCheckEnabled"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading"
          />
        </SettingRow>

        <SettingRow
          label="有效性检查总超时"
          prop="urlValidityCheckTimeoutSeconds"
          description="HEAD 检查的总超时时间，范围 1 到 9 秒，默认 3 秒。该设置不影响百度网盘或 OpenList。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.urlValidityCheckTimeoutSeconds"
              :min="THREAD_LIMITS.urlValidityCheckTimeout.min"
              :max="THREAD_LIMITS.urlValidityCheckTimeout.max"
              :step="1"
              :precision="0"
              :disabled="loading || !formData.urlValidityCheckEnabled"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="115 秒传等待策略"
        description="上传初始化未命中秒传时的轮询等待与兜底策略"
      >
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
              :min="1"
              :max="3600"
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
              :min="0"
              :max="86400"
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
          description="开启后，秒传等待超时不会进入 OSS 分片上传；该任务不会生成后续 STRM。"
        >
          <el-switch
            v-model="formData.uploadRapidWaitSkipUpload"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading || !formData.uploadRapidWaitEnabled"
          />
        </SettingRow>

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
              @click="fetchThreadSettings"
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
            线程数过高可能导致 115 提示访问量过高，一般建议总线程数不超过 10。<br />
            如果还授权了其他第三方平台，也要把它们的线程数一起算进去。<br />
            如果日志提示访问量过高，请降低接口请求 QPS。<br />
            如果下载文件时出现 403，请降低下载 QPS。<br />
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
import { onMounted, reactive, ref } from 'vue'
import { Check } from '@element-plus/icons-vue'
import { THREAD_LIMITS } from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import {
  fetchThreadSettings as getThreadSettings,
  saveThreadSettings,
  systemSettingsPublicMessages,
  type ThreadSettings as ThreadSettingsPayload,
} from '@/api/systemSettings'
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

interface ThreadSettings {
  downloadThreads: OptionalNumber
  uploadThreads: OptionalNumber
  fileDetailThreads: OptionalNumber
  openlistQPS: OptionalNumber
  openlistRetryCount: OptionalNumber
  openlistRetryDelay: OptionalNumber
  fileListPageSize: OptionalNumber
  urlValidityCheckEnabled: boolean
  urlValidityCheckTimeoutSeconds: OptionalNumber
  uploadRapidWaitEnabled: boolean
  uploadRapidWaitTimeoutSeconds: OptionalNumber
  uploadRapidWaitIntervalSeconds: OptionalNumber
  uploadRapidWaitMinSizeMB: OptionalNumber
  uploadRapidWaitForceSizeMB: OptionalNumber
  uploadRapidWaitSkipUpload: boolean
}

const MAX_RAPID_WAIT_SIZE_MB = Math.floor(Number.MAX_SAFE_INTEGER / (1024 * 1024))
const RAPID_WAIT_LIMITS = {
  intervalSeconds: { min: 1, max: 3600 },
  timeoutSeconds: { min: 0, max: 86400 },
} as const

const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(['thread-settings'])
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = ref(false)
const configLoaded = ref(false)
const loadError = ref<SettingsFeedback | null>(null)

// 表单数据
const formData = reactive<ThreadSettings>({
  downloadThreads: 1,
  uploadThreads: 1,
  fileDetailThreads: 3,
  openlistQPS: 2,
  openlistRetryCount: 1,
  openlistRetryDelay: 30,
  fileListPageSize: 1150,
  urlValidityCheckEnabled: true,
  urlValidityCheckTimeoutSeconds: 3,
  uploadRapidWaitEnabled: false,
  uploadRapidWaitTimeoutSeconds: 0,
  uploadRapidWaitIntervalSeconds: 60,
  uploadRapidWaitMinSizeMB: 0,
  uploadRapidWaitForceSizeMB: 0,
  uploadRapidWaitSkipUpload: false,
})
const { isDirty, markSaved, reset: resetDirty, discard } = useSettingsDirty(formData)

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

// 页面挂载时获取当前设置
onMounted(async () => {
  await fetchThreadSettings()
})

// 获取线程设置
async function fetchThreadSettings() {
  if (loading.value) return
  loadError.value = null
  try {
    loading.value = true
    const settings = await getThreadSettings(http)
    if (!isActive()) return

    formData.downloadThreads = settings.download_threads
    formData.uploadThreads = settings.upload_threads ?? 1
    formData.fileDetailThreads = settings.file_detail_threads
    formData.openlistQPS = settings.openlist_qps
    formData.openlistRetryCount = settings.openlist_retry
    formData.openlistRetryDelay = settings.openlist_retry_delay
    formData.fileListPageSize = settings.file_list_page_size || 1150
    formData.urlValidityCheckEnabled = settings.url_validity_check_enabled !== 0
    const urlValidityCheckTimeout = settings.url_validity_check_timeout_seconds || 3
    formData.urlValidityCheckTimeoutSeconds = Math.min(
      Math.max(urlValidityCheckTimeout, THREAD_LIMITS.urlValidityCheckTimeout.min),
      THREAD_LIMITS.urlValidityCheckTimeout.max,
    )
    formData.uploadRapidWaitEnabled = settings.upload_rapid_wait_enabled === 1
    formData.uploadRapidWaitTimeoutSeconds = settings.upload_rapid_wait_timeout_seconds || 0
    formData.uploadRapidWaitIntervalSeconds = settings.upload_rapid_wait_interval_seconds || 60
    formData.uploadRapidWaitMinSizeMB = bytesToMB(settings.upload_rapid_wait_min_size)
    formData.uploadRapidWaitForceSizeMB = bytesToMB(settings.upload_rapid_wait_force_size)
    formData.uploadRapidWaitSkipUpload = settings.upload_rapid_wait_skip_upload === 1
    configLoaded.value = true
    markSaved()
  } catch (error) {
    if (!isActive()) return
    if (!configLoaded.value) resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取线程设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取线程设置失败：', parsed.diagnostics)
    if (!configLoaded.value) {
      loadError.value = {
        title: '获取线程设置失败',
        type: 'error',
        description: parsed.message,
      }
    }
  } finally {
    if (isMounted()) loading.value = false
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

function buildValidatedPayload(): { payload: ThreadSettingsPayload } | { error: string } {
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
      '网盘接口每秒请求数量',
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
      '115 文件列表每页查询数量',
      formData.fileListPageSize,
      THREAD_LIMITS.fileListPageSize.min,
      THREAD_LIMITS.fileListPageSize.max,
    ) ??
    validateIntegerField(
      '有效性检查总超时',
      formData.urlValidityCheckTimeoutSeconds,
      THREAD_LIMITS.urlValidityCheckTimeout.min,
      THREAD_LIMITS.urlValidityCheckTimeout.max,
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
      file_list_page_size: formData.fileListPageSize as number,
      url_validity_check_enabled: formData.urlValidityCheckEnabled ? 1 : 0,
      url_validity_check_timeout_seconds: formData.urlValidityCheckTimeoutSeconds as number,
      upload_rapid_wait_enabled: formData.uploadRapidWaitEnabled ? 1 : 0,
      upload_rapid_wait_timeout_seconds: formData.uploadRapidWaitTimeoutSeconds as number,
      upload_rapid_wait_interval_seconds: formData.uploadRapidWaitIntervalSeconds as number,
      upload_rapid_wait_min_size: mbToBytes(formData.uploadRapidWaitMinSizeMB as number),
      upload_rapid_wait_force_size: mbToBytes(formData.uploadRapidWaitForceSizeMB as number),
      upload_rapid_wait_skip_upload: formData.uploadRapidWaitSkipUpload ? 1 : 0,
    },
  }
}

// 保存线程设置
async function saveSettings() {
  if (!configLoaded.value || loading.value) return
  close()
  const validated = buildValidatedPayload()
  if ('error' in validated) {
    notify({
      title: '保存失败',
      type: 'error',
      description: validated.error,
    })
    return
  }

  try {
    loading.value = true

    const savedForm = { ...formData }
    const result = await saveThreadSettings(http, validated.payload)
    if (!isActive()) return
    markSaved(savedForm)

    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        warningTitle: '线程设置已保存，尚未完全生效',
        fallbackMessage: '线程设置已成功保存',
      }),
    )
  } catch (error) {
    if (!isActive()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存线程设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存线程设置失败：', parsed.diagnostics)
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
.thread-form {
  margin: 0;
}

.save-status {
  margin-top: 16px;
}

.security-content {
  margin-top: 20px;
}
</style>
