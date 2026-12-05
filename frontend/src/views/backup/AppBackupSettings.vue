<template>
  <div class="main-content-container backup-settings-container">
    <PageHeader />

    <el-alert
      title="重要提示：当前备份与恢复功能仍在完善，建议同时使用外部方式备份重要数据；后续将持续完善。"
      type="warning"
      :closable="false"
      class="backup-notice-alert"
    />

    <el-form :model="configForm" hide-required-asterisk class="backup-form">
      <SettingSection title="自动备份策略" description="控制定时备份计划及历史备份的保留上限">
        <SettingRow
          label="启用自动备份"
          prop="backup_enabled"
          description="开启后将按下方定时策略自动创建数据库备份。"
        >
          <el-switch v-model="configForm.backup_enabled" :active-value="1" :inactive-value="0" />
        </SettingRow>

        <SettingRow
          label="定时策略"
          prop="backup_cron"
          layout="stacked"
          required
          :error="cronError"
          class="backup-cron-field"
        >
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
        </SettingRow>

        <SettingRow
          label="保留天数"
          prop="backup_retention"
          required
          description="超过保留天数的历史备份会自动清理，范围 1 到 365 天。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="configForm.backup_retention"
              :min="1"
              :max="365"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">天</span>
          </div>
        </SettingRow>

        <SettingRow
          label="最大备份数"
          prop="backup_max_count"
          required
          description="达到上限时会删除较早的自动备份，范围 1 到 100 个。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="configForm.backup_max_count"
              :min="1"
              :max="100"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">个</span>
          </div>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="isMobile" embedded>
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
            <el-button
              v-if="!configLoaded"
              size="large"
              :loading="configLoading"
              @click="loadBackupConfig"
            >
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <SettingsFeedbackAlert
      :status="loadError"
      class="backup-save-status"
      @close="loadError = null"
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
import {
  ref,
  reactive,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  watch,
  shallowRef,
  useTemplateRef,
} from 'vue'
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
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import {
  closeSettingsNotification,
  notifySettingsFeedback,
  type SettingsFeedback,
} from '@/utils/settingsFeedback'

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
const loadError = ref<SettingsFeedback | null>(null)
let mounted = true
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
  loadError.value = null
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
    if (parsed.shouldNotify && !configLoaded.value) {
      console.error('加载备份配置失败', parsed.diagnostics)
      loadError.value = {
        title: '加载备份配置失败',
        type: 'error',
        description: parsed.message,
      }
    }
  } finally {
    if (mounted) configLoading.value = false
  }
}

const saveConfig = async () => {
  if (!configLoaded.value || configLoading.value || configSaving.value) return
  configSaving.value = true
  closeSettingsNotification('backup-settings')
  const savedSnapshot = cloneSettingsValue(configForm)
  try {
    const result = await backupAPI.saveBackupConfig(http, savedSnapshot)
    if (!pageActive) return
    markSaved(savedSnapshot)
    notifySettingsFeedback(
      result.warnings.length
        ? {
            title: '配置已保存，尚未完全生效',
            type: 'warning',
            description: [result.message?.trim(), ...result.warnings].filter(Boolean).join('；'),
          }
        : {
            title: '保存成功',
            type: 'success',
            description: result.message?.trim() || '备份配置保存成功',
          },
      { scope: 'backup-settings' },
    )
    await loadCronTimes()
  } catch (error: unknown) {
    if (!pageActive) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存备份配置失败',
      publicMessages: backupErrorMessages,
    })
    if (parsed.shouldNotify) {
      console.error('保存备份配置失败', parsed.diagnostics)
      notifySettingsFeedback(
        { title: '保存备份配置失败', type: 'error', description: parsed.message },
        { scope: 'backup-settings' },
      )
    }
  } finally {
    if (mounted) configSaving.value = false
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

onActivated(() => {
  pageActive = true
})

onDeactivated(() => {
  pageActive = false
  cronRequestGate.invalidate()
  clearTimeout(cronTimer)
  closeSettingsNotification('backup-settings')
})

onBeforeUnmount(() => {
  mounted = false
  pageActive = false
  cronRequestGate.invalidate()
  clearTimeout(cronTimer)
  closeSettingsNotification('backup-settings')
})
</script>

<style scoped>
.backup-notice-alert {
  margin-bottom: 18px;
  border-radius: var(--qms-radius-inner);
}

.backup-form {
  margin: 0;
}

.backup-cron-field :deep(.qms-cron-preview) {
  width: 100%;
}

.backup-save-status {
  margin-top: 16px;
}
</style>
