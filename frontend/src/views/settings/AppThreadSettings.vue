<template>
  <div class="main-content-container thread-settings-container">
    <PageHeader />

    <el-form
      :model="formData"
      :label-position="checkIsMobile ? 'top' : 'left'"
      :label-width="200"
      class="thread-form"
    >
      <section class="qms-card thread-section-card">
        <header class="thread-section-header">
          <h2 class="thread-section-title">任务与接口并发</h2>
          <p class="thread-section-subtitle">控制下载、上传及网盘接口的并发与分页参数</p>
        </header>

        <el-form-item label="同时下载任务数量" prop="downloadThreads">
          <el-input-number
            v-model="formData.downloadThreads"
            :min="THREAD_LIMITS.downloadThreads.min"
            :max="THREAD_LIMITS.downloadThreads.max"
            :disabled="loading"
            size="large"
          />
          <div class="form-help">
            同时处理的下载任务数，也是每秒启动任务数的上限，范围 1 到
            10。调低时让正在处理的任务完成，暂停状态不变。
          </div>
        </el-form-item>

        <el-form-item label="同时上传任务数量" prop="uploadThreads">
          <el-input-number
            v-model="formData.uploadThreads"
            :min="THREAD_LIMITS.uploadThreads.min"
            :max="THREAD_LIMITS.uploadThreads.max"
            :step="1"
            :precision="0"
            :disabled="loading"
            size="large"
          />
          <div class="form-help">
            同时处理的上传任务数，包含准备、秒传等待和完成处理，范围 1 到 10，默认 1。
            调低时让正在处理的任务完成，暂停状态不变。多个任务共用 115
            接口请求上限，增加任务数不会提高每秒请求上限。
          </div>
        </el-form-item>

        <el-form-item label="网盘接口每秒请求数量" prop="fileDetailThreads">
          <el-input-number
            v-model="formData.fileDetailThreads"
            :min="THREAD_LIMITS.fileDetailThreads.min"
            :max="THREAD_LIMITS.fileDetailThreads.max"
            :disabled="loading"
            size="large"
          />
          <div class="form-help">
            控制 115 或百度网盘开放平台每秒请求数，影响同步速度，范围 2 到 10。
          </div>
        </el-form-item>

        <el-form-item label="OpenList 接口并发数量" prop="openlistQPS">
          <el-input-number
            v-model="formData.openlistQPS"
            :min="THREAD_LIMITS.openlistQPS.min"
            :max="THREAD_LIMITS.openlistQPS.max"
            :disabled="loading"
            size="large"
          />
          <div class="form-help">
            控制 OpenList 接口同时执行的请求数，影响同步速度，范围 2 到 10。
          </div>
        </el-form-item>

        <el-form-item label="OpenList 接口重试次数" prop="openlistRetryCount">
          <el-input-number
            v-model="formData.openlistRetryCount"
            :min="THREAD_LIMITS.openlistRetry.min"
            :max="THREAD_LIMITS.openlistRetry.max"
            :disabled="loading"
            size="large"
          />
          <div class="form-help">
            OpenList
            接口请求失败后的重试次数。超过次数仍失败时会停止同步；次数越多，失败场景下耗时越长。范围
            1 到 10。
          </div>
        </el-form-item>

        <el-form-item label="OpenList 接口重试间隔秒数" prop="openlistRetryDelay">
          <el-input-number
            v-model="formData.openlistRetryDelay"
            :min="THREAD_LIMITS.openlistRetryDelay.min"
            :max="THREAD_LIMITS.openlistRetryDelay.max"
            :disabled="loading"
            size="large"
          />
          <div class="form-help">
            OpenList 接口每次重试的间隔时间，单位为秒。间隔越大，失败后恢复越慢，范围 30 到 3600。
          </div>
        </el-form-item>

        <el-form-item label="115 文件列表每页查询数量" prop="fileListPageSize">
          <el-input-number
            v-model="formData.fileListPageSize"
            :min="THREAD_LIMITS.fileListPageSize.min"
            :max="THREAD_LIMITS.fileListPageSize.max"
            :disabled="loading"
            size="large"
          />
          <div class="form-help">
            115 网盘文件列表接口每页返回的文件数量。网络较慢时可减小此值避免超时，范围 100 到
            1150，默认 1150。
          </div>
        </el-form-item>
      </section>

      <section class="qms-card thread-section-card">
        <header class="thread-section-header">
          <h2 class="thread-section-title">115 直链缓存有效性检查</h2>
          <p class="thread-section-subtitle">控制直链缓存命中后的 HEAD 探测与超时上限</p>
        </header>

        <el-form-item label="启用有效性检查" prop="urlValidityCheckEnabled">
          <el-switch
            v-model="formData.urlValidityCheckEnabled"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading"
          />
          <div class="form-help">
            仅影响 115 直链缓存命中后的 HEAD 检查。关闭后会直接使用缓存链接，不会发起 HEAD。
          </div>
        </el-form-item>
        <el-form-item label="有效性检查总超时秒数" prop="urlValidityCheckTimeoutSeconds">
          <el-input-number
            v-model="formData.urlValidityCheckTimeoutSeconds"
            :min="THREAD_LIMITS.urlValidityCheckTimeout.min"
            :max="THREAD_LIMITS.urlValidityCheckTimeout.max"
            :step="1"
            :precision="0"
            :disabled="loading || !formData.urlValidityCheckEnabled"
            size="large"
          />
          <div class="form-help">
            HEAD 检查的总超时时间，范围 1 到 9 秒，默认 3 秒。该设置不影响百度网盘或 OpenList。
          </div>
        </el-form-item>
      </section>

      <section class="qms-card thread-section-card">
        <header class="thread-section-header">
          <h2 class="thread-section-title">115 秒传等待策略</h2>
          <p class="thread-section-subtitle">上传初始化未命中秒传时的轮询等待与兜底策略</p>
        </header>

        <el-form-item label="启用秒传等待" prop="uploadRapidWaitEnabled">
          <el-switch
            v-model="formData.uploadRapidWaitEnabled"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading"
          />
          <div class="form-help">上传初始化未命中秒传时，按配置重复尝试秒传；默认关闭。</div>
        </el-form-item>
        <el-form-item label="最小等待文件大小 (MB)" prop="uploadRapidWaitMinSizeMB">
          <el-input-number
            v-model="formData.uploadRapidWaitMinSizeMB"
            :min="0"
            :step="100"
            :precision="0"
            :disabled="loading || !formData.uploadRapidWaitEnabled"
            size="large"
          />
          <div class="form-help">小于该大小的文件不进入秒传等待。设置为 0 表示不限制。</div>
        </el-form-item>
        <el-form-item label="强制等待文件大小 (MB)" prop="uploadRapidWaitForceSizeMB">
          <el-input-number
            v-model="formData.uploadRapidWaitForceSizeMB"
            :min="0"
            :step="100"
            :precision="0"
            :disabled="loading || !formData.uploadRapidWaitEnabled"
            size="large"
          />
          <div class="form-help">达到该大小的文件会等待到超时。设置为 0 表示不启用强制等待。</div>
        </el-form-item>
        <el-form-item label="等待间隔秒数" prop="uploadRapidWaitIntervalSeconds">
          <el-input-number
            v-model="formData.uploadRapidWaitIntervalSeconds"
            :min="1"
            :max="3600"
            :step="10"
            :precision="0"
            :disabled="loading || !formData.uploadRapidWaitEnabled"
            size="large"
          />
          <div class="form-help">
            没秒传成功时，每隔多少秒再问一次 115。间隔越短越快发现秒传，接口请求也会更多。
          </div>
        </el-form-item>
        <el-form-item label="等待超时秒数" prop="uploadRapidWaitTimeoutSeconds">
          <el-input-number
            v-model="formData.uploadRapidWaitTimeoutSeconds"
            :min="0"
            :max="86400"
            :step="60"
            :precision="0"
            :disabled="loading || !formData.uploadRapidWaitEnabled"
            size="large"
          />
          <div class="form-help">
            最多等多久。到点后就停止等待，不会因为上面的间隔更长而多等；设置为 0
            表示不等待，未命中秒传时直接进入真实上传。
          </div>
        </el-form-item>
        <el-form-item label="超时后跳过真实上传" prop="uploadRapidWaitSkipUpload">
          <el-switch
            v-model="formData.uploadRapidWaitSkipUpload"
            :active-value="true"
            :inactive-value="false"
            :disabled="loading || !formData.uploadRapidWaitEnabled"
          />
          <div class="form-help">
            开启后，秒传等待超时不会进入 OSS 分片上传；该任务不会生成后续 STRM。
          </div>
        </el-form-item>
      </section>

      <div class="form-actions">
        <el-button
          type="success"
          @click="saveSettings"
          :loading="loading"
          :disabled="!configLoaded"
          size="large"
          :icon="Check"
        >
          保存设置
        </el-button>
        <el-button v-if="!configLoaded" :loading="loading" @click="fetchThreadSettings">
          重新加载
        </el-button>
      </div>
    </el-form>

    <!-- 保存状态显示 -->
    <el-alert
      v-if="saveStatus"
      ref="feedbackRef"
      :title="saveStatus.title"
      :type="saveStatus.type"
      :description="saveStatus.description"
      :closable="true"
      @close="saveStatus = null"
      show-icon
      class="save-status"
    />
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
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, onMounted, onBeforeUnmount } from 'vue'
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
import { useFeedbackScroll } from '@/composables/useFeedbackScroll'
import PageHeader from '@/components/common/PageHeader.vue'

interface ThreadSettings {
  downloadThreads: number
  uploadThreads: number | null | undefined
  fileDetailThreads: number
  openlistQPS: number
  openlistRetryCount: number
  openlistRetryDelay: number
  fileListPageSize: number
  urlValidityCheckEnabled: boolean
  urlValidityCheckTimeoutSeconds: number
  uploadRapidWaitEnabled: boolean
  uploadRapidWaitTimeoutSeconds: number
  uploadRapidWaitIntervalSeconds: number
  uploadRapidWaitMinSizeMB: number
  uploadRapidWaitForceSizeMB: number
  uploadRapidWaitSkipUpload: boolean
}

interface SaveStatus {
  title: string
  type: 'success' | 'warning' | 'error' | 'info'
  description: string
}
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = ref(false)
const configLoaded = ref(false)
const saveStatus = ref<SaveStatus | null>(null)
const { feedbackRef, revealFeedback } = useFeedbackScroll(saveStatus)
let saveStatusTimer: ReturnType<typeof setTimeout> | undefined
const clearSaveStatusTimer = () => {
  clearTimeout(saveStatusTimer)
  saveStatusTimer = undefined
}
onBeforeUnmount(clearSaveStatusTimer)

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
  clearSaveStatusTimer()
  saveStatus.value = null
  try {
    loading.value = true
    const settings = await getThreadSettings(http)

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
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取线程设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取线程设置失败：', parsed.diagnostics)
    saveStatus.value = { title: '获取线程设置失败', type: 'error', description: parsed.message }
  } finally {
    loading.value = false
  }
}

// 保存线程设置
async function saveSettings() {
  if (!configLoaded.value || loading.value) return
  clearSaveStatusTimer()
  saveStatus.value = null
  const uploadThreads = formData.uploadThreads
  if (
    typeof uploadThreads !== 'number' ||
    !Number.isInteger(uploadThreads) ||
    uploadThreads < THREAD_LIMITS.uploadThreads.min ||
    uploadThreads > THREAD_LIMITS.uploadThreads.max
  ) {
    saveStatus.value = {
      title: '保存失败',
      type: 'error',
      description: `同时上传任务数必须是 ${THREAD_LIMITS.uploadThreads.min} 到 ${THREAD_LIMITS.uploadThreads.max} 的整数`,
    }
    void revealFeedback()
    return
  }

  try {
    loading.value = true

    const payload: ThreadSettingsPayload = {
      download_threads: formData.downloadThreads,
      upload_threads: uploadThreads,
      file_detail_threads: formData.fileDetailThreads,
      openlist_qps: formData.openlistQPS,
      openlist_retry: formData.openlistRetryCount,
      openlist_retry_delay: formData.openlistRetryDelay,
      file_list_page_size: formData.fileListPageSize,
      url_validity_check_enabled: formData.urlValidityCheckEnabled ? 1 : 0,
      url_validity_check_timeout_seconds: formData.urlValidityCheckTimeoutSeconds,
      upload_rapid_wait_enabled: formData.uploadRapidWaitEnabled ? 1 : 0,
      upload_rapid_wait_timeout_seconds: formData.uploadRapidWaitTimeoutSeconds,
      upload_rapid_wait_interval_seconds: formData.uploadRapidWaitIntervalSeconds,
      upload_rapid_wait_min_size: mbToBytes(formData.uploadRapidWaitMinSizeMB),
      upload_rapid_wait_force_size: mbToBytes(formData.uploadRapidWaitForceSizeMB),
      upload_rapid_wait_skip_upload: formData.uploadRapidWaitSkipUpload ? 1 : 0,
    }

    const result = await saveThreadSettings(http, payload)

    saveStatus.value = {
      title: result.warnings.length ? '线程设置已保存，尚未完全生效' : '保存成功',
      type: result.warnings.length ? 'warning' : 'success',
      description: result.warnings.length
        ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
        : result.message?.trim() || '线程设置已成功保存',
    }

    if (!result.warnings.length) {
      saveStatusTimer = setTimeout(() => {
        saveStatus.value = null
      }, 3000)
    }
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存线程设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存线程设置失败：', parsed.diagnostics)
    saveStatus.value = {
      title: '保存失败',
      type: 'error',
      description: parsed.message,
    }
  } finally {
    loading.value = false
    void revealFeedback()
  }
}
</script>

<style scoped>
.thread-settings-container {
  max-width: 880px;
}

.thread-form {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.thread-section-card {
  padding: 20px 24px;
}

.thread-section-header {
  margin-bottom: 18px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--qms-hairline);
}

.thread-section-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
  line-height: 1.4;
}

.thread-section-subtitle {
  margin: 3px 0 0;
  font-size: 12.5px;
  color: var(--qms-text-secondary);
}

.thread-section-card :deep(.el-form-item:last-child) {
  margin-bottom: 0;
}

.form-help {
  color: var(--qms-text-secondary);
  font-size: 12.5px;
  margin-top: 6px;
  line-height: 1.5;
}

.form-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
}

.save-status {
  margin-top: 16px;
  border-radius: var(--qms-radius-inner);
}

.security-content {
  margin-top: 20px;
}

.warning-section :deep(.el-alert) {
  border-radius: var(--qms-radius-inner);
}

@media (max-width: 768px) {
  .thread-section-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }

  .thread-form :deep(.el-input-number) {
    width: 100%;
  }
}
</style>
