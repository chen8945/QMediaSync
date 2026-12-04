<template>
  <div class="backup-settings-container">
    <PageHeader />

    <el-alert
      title="重要提示：当前备份与恢复功能仍在完善，建议同时使用外部方式备份重要数据；后续将持续完善。"
      type="warning"
      :closable="false"
      class="backup-notice-alert"
    />

    <section class="qms-card backup-settings-card">
      <el-form
        :model="configForm"
        label-width="120px"
        :label-position="isMobile ? 'top' : 'left'"
        hide-required-asterisk
      >
        <el-form-item label="启用自动备份">
          <el-switch v-model="configForm.backup_enabled" :active-value="1" :inactive-value="0" />
        </el-form-item>

        <el-form-item label="定时策略" required :error="cronError" class="backup-cron-field">
          <CronPreviewInput
            v-model="configForm.backup_cron"
            :times="cronTimes"
            :times-loading="cronTimesLoading"
          >
            <template #input>
              <CronSelector
                ref="cronSelectorRef"
                v-model="configForm.backup_cron"
                v-model:custom-value="backupCustomCron"
              />
            </template>
          </CronPreviewInput>
        </el-form-item>

        <el-form-item label="保留天数" required>
          <el-input-number
            v-model="configForm.backup_retention"
            :min="1"
            :max="365"
            controls-position="right"
          />
          <span class="field-unit">天</span>
        </el-form-item>

        <el-form-item label="最大备份数" required>
          <el-input-number
            v-model="configForm.backup_max_count"
            :min="1"
            :max="100"
            controls-position="right"
          />
          <span class="field-unit">个</span>
        </el-form-item>

        <ResponsiveActionBar :is-mobile="isMobile" class="backup-settings-actions">
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :icon="Check"
              :loading="configSaving"
              :disabled="!configLoaded || configLoading"
              @click="saveConfig"
            >
              保存配置
            </el-button>
            <el-button v-if="!configLoaded" :loading="configLoading" @click="loadBackupConfig">
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </el-form>
    </section>

    <SettingsFeedbackAlert
      :status="saveStatus"
      :auto-close-ms="3000"
      class="backup-save-status"
      @close="saveStatus = null"
    />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="configSaving"
      :save-disabled="!configLoaded || configLoading"
      save-label="保存配置"
      @save="saveConfig"
      @discard="discardChanges"
    />
  </div>
</template>

<script setup lang="ts">
import { ref, reactive, onBeforeUnmount, onMounted, watch, shallowRef, useTemplateRef } from 'vue'
import { Check } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import * as backupAPI from '@/api/backup'
import { fetchCronTimes, systemSettingsPublicMessages } from '@/api/systemSettings'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { cloneSettingsValue, useSettingsDirty } from '@/composables/useSettingsDirty'
import CronPreviewInput from '@/components/common/CronPreviewInput.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import CronSelector from '@/components/common/CronSelector.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'

const http = useHttpClient()
const { isMobile } = useDeviceType()

const configForm = reactive({
  backup_enabled: 1 as 0 | 1,
  backup_cron: '0 3 * * *',
  backup_retention: 7,
  backup_max_count: 10,
  backup_compress: 1 as 0 | 1,
})

const configLoading = ref(false)
const configLoaded = ref(false)
const configSaving = ref(false)
const cronSelectorRef = useTemplateRef<InstanceType<typeof CronSelector>>('cronSelectorRef')
const cronTimes = ref<(string | number)[]>([])
const cronTimesLoading = ref(false)
const cronError = ref('')
const backupCustomCron = shallowRef('')
const saveStatus = ref<SettingsFeedback | null>(null)
let pageActive = true
const cronRequestGate = createActiveRequestGate(() => pageActive)
let cronTimer: ReturnType<typeof setTimeout> | undefined
const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard: discardChanges,
} = useSettingsDirty(configForm, {
  restore: (snapshot) => {
    Object.assign(configForm, snapshot)
    backupCustomCron.value = snapshot.backup_cron
    cronSelectorRef.value?.syncFromModel?.(snapshot.backup_cron)
  },
})

const backupErrorMessages = { ...backupAPI.backupPublicMessages, ...systemSettingsPublicMessages }

const loadBackupConfig = async () => {
  if (configLoading.value) return
  configLoading.value = true
  saveStatus.value = null
  try {
    const config = await backupAPI.fetchBackupConfig(http)
    if (!pageActive) return
    if (config) {
      const cronExpression = config.backup_cron || '0 3 * * *'

      Object.assign(configForm, {
        backup_enabled: config.backup_enabled,
        backup_cron: cronExpression,
        backup_retention: config.backup_retention,
        backup_max_count: config.backup_max_count,
        backup_compress: config.backup_compress,
      })
      backupCustomCron.value = cronExpression
      cronSelectorRef.value?.syncFromModel?.(cronExpression)
      configLoaded.value = true
      markSaved()
      await loadCronTimes()
    }
  } catch (error: unknown) {
    if (!pageActive) return
    resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载备份配置失败',
      publicMessages: backupErrorMessages,
    })
    if (parsed.shouldNotify) {
      console.error('加载备份配置失败', parsed.diagnostics)
      saveStatus.value = {
        title: '加载备份配置失败',
        type: 'error',
        description: parsed.message,
        reveal: false,
      }
    }
  } finally {
    if (pageActive) configLoading.value = false
  }
}

const saveConfig = async () => {
  if (!configLoaded.value || configLoading.value || configSaving.value) return
  configSaving.value = true
  saveStatus.value = null
  const savedSnapshot = cloneSettingsValue(configForm)
  try {
    const result = await backupAPI.saveBackupConfig(http, savedSnapshot)
    if (!pageActive) return
    markSaved(savedSnapshot)
    saveStatus.value = result.warnings.length
      ? {
          title: '配置已保存，尚未完全生效',
          type: 'warning',
          description: [result.message?.trim(), ...result.warnings].filter(Boolean).join('；'),
        }
      : {
          title: '保存成功',
          type: 'success',
          description: result.message?.trim() || '备份配置保存成功',
        }
    await loadCronTimes()
  } catch (error: unknown) {
    if (!pageActive) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存备份配置失败',
      publicMessages: backupErrorMessages,
    })
    if (parsed.shouldNotify) {
      console.error('保存备份配置失败', parsed.diagnostics)
      saveStatus.value = { title: '保存备份配置失败', type: 'error', description: parsed.message }
    }
  } finally {
    if (pageActive) configSaving.value = false
  }
}

const loadCronTimes = async () => {
  if (!pageActive) return
  clearTimeout(cronTimer)
  const requestId = cronRequestGate.next()
  cronError.value = ''
  const expression = configForm.backup_cron.trim()
  if (!expression) {
    cronTimes.value = []
    cronTimesLoading.value = false
    return
  }

  try {
    cronTimesLoading.value = true
    const times = await fetchCronTimes(http, expression)
    if (!cronRequestGate.isCurrent(requestId)) return
    cronTimes.value = times
  } catch (error) {
    if (!cronRequestGate.isCurrent(requestId)) return
    cronTimes.value = []
    const parsed = parseHttpError(error, {
      fallbackMessage: '查询 Cron 执行时间失败',
      publicMessages: backupErrorMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('查询 Cron 执行时间失败', parsed.diagnostics)
    cronError.value = parsed.message
  } finally {
    if (cronRequestGate.isCurrent(requestId)) cronTimesLoading.value = false
  }
}

watch(
  () => configForm.backup_cron,
  (newCron) => {
    cronRequestGate.invalidate()
    clearTimeout(cronTimer)
    cronTimes.value = []
    cronError.value = ''
    cronTimesLoading.value = false
    if (configLoaded.value && newCron.trim()) {
      cronTimer = setTimeout(() => void loadCronTimes(), 300)
    }
  },
  { flush: 'sync' },
)

onMounted(() => {
  loadBackupConfig()
})

onBeforeUnmount(() => {
  pageActive = false
  cronRequestGate.invalidate()
  clearTimeout(cronTimer)
})
</script>

<style scoped>
.backup-settings-container {
  max-width: 960px;
}

.backup-notice-alert {
  margin-bottom: 18px;
  border-radius: var(--qms-radius-inner);
}

.backup-settings-card {
  padding: 20px 24px;
}

.field-unit {
  margin-left: 8px;
  color: var(--qms-text-secondary);
}

.backup-cron-field :deep(.el-form-item__content) {
  max-width: 720px;
}

.backup-settings-actions {
  margin-top: 8px;
}

.backup-save-status {
  margin-top: 16px;
}

@media (max-width: 768px) {
  .backup-settings-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }

  .backup-cron-field :deep(.el-form-item__content) {
    max-width: none;
  }
}
</style>
