<template>
  <div class="main-content-container backup-settings-container">
    <PageHeader />

    <el-alert
      title="当前备份与恢复功能仍在持续完善，建议同时使用外部方式备份重要数据"
      type="warning"
      :closable="false"
      class="backup-notice-alert"
    />

    <el-form
      ref="formRef"
      :model="configForm"
      :rules="formRules"
      :disabled="configLoading || configSaving"
      hide-required-asterisk
      scroll-to-error
      class="backup-form"
      @submit.prevent="saveConfig"
    >
      <SettingSection title="自动备份策略" description="控制定时备份计划及历史备份的保留上限">
        <SettingRow
          label="启用自动备份"
          prop="backup_enabled"
          description="开启后将按下方定时策略自动创建数据库备份（保存后生效）"
        >
          <el-switch
            v-model="configForm.backup_enabled"
            aria-label="启用自动备份"
            :active-value="1"
            :inactive-value="0"
          />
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
          description="超过保留天数的历史备份会自动清理，范围 1 到 365 天"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="configForm.backup_retention"
              aria-label="保留天数"
              :min="BACKUP_LIMITS.retention.min"
              :max="BACKUP_LIMITS.retention.max"
              :precision="0"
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
          description="达到上限时会删除较早的自动备份，0 表示不限制，范围 0 到 1000 个"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="configForm.backup_max_count"
              aria-label="最大备份数"
              :min="BACKUP_LIMITS.maxCount.min"
              :max="BACKUP_LIMITS.maxCount.max"
              :precision="0"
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
              native-type="submit"
              size="large"
              :icon="Check"
              :loading="configSaving"
              :disabled="!configLoaded || configLoading"
              @click.prevent="saveConfig"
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
      class="qms-settings-save-status backup-save-status"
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
import { ref, reactive, onMounted, shallowRef, useTemplateRef } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { Check } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import * as backupAPI from '@/api/backup'
import { systemSettingsPublicMessages } from '@/api/systemSettings'
import { BACKUP_DEFAULT_CRON, BACKUP_LIMITS } from '@/constants/validation'
import { useCronPreview } from '@/composables/useCronPreview'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { cloneSettingsValue, useSettingsDirty } from '@/composables/useSettingsDirty'
import CronPreviewInput from '@/components/common/CronPreviewInput.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import CronSelector from '@/components/common/CronSelector.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { validateIntegerRange } from '@/utils/formValidation'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'

const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(['backup-settings'])
const http = useHttpClient()
const { isMobile } = useDeviceType()

type OptionalNumber = number | null | undefined

interface BackupConfigForm {
  backup_enabled: 0 | 1
  backup_cron: string
  backup_retention: OptionalNumber
  backup_max_count: OptionalNumber
  backup_compress: 0 | 1
}

const configForm = reactive<BackupConfigForm>({
  backup_enabled: 1,
  backup_cron: BACKUP_DEFAULT_CRON,
  backup_retention: 7,
  backup_max_count: 10,
  backup_compress: 1,
})

const configLoading = ref(false)
const configLoaded = ref(false)
const configSaving = ref(false)
const formRef = useTemplateRef<FormInstance>('formRef')
const cronSelectorRef = useTemplateRef<InstanceType<typeof CronSelector>>('cronSelectorRef')

const formRules: FormRules<BackupConfigForm> = {
  backup_retention: [
    {
      validator: (_rule, value: OptionalNumber, callback) => {
        const err = validateIntegerRange(
          value,
          BACKUP_LIMITS.retention.min,
          BACKUP_LIMITS.retention.max,
          '保留天数',
        )
        callback(err ? new Error(err) : undefined)
      },
      trigger: 'change',
    },
  ],
  backup_max_count: [
    {
      validator: (_rule, value: OptionalNumber, callback) => {
        const err = validateIntegerRange(
          value,
          BACKUP_LIMITS.maxCount.min,
          BACKUP_LIMITS.maxCount.max,
          '最大备份数',
        )
        callback(err ? new Error(err) : undefined)
      },
      trigger: 'change',
    },
  ],
}
const backupCustomCron = shallowRef('')
const loadError = ref<SettingsFeedback | null>(null)
const backupErrorMessages = { ...backupAPI.backupPublicMessages, ...systemSettingsPublicMessages }
const {
  cronTimes,
  cronTimesLoading,
  cronError,
  refresh: loadCronTimes,
} = useCronPreview({
  http,
  expression: () => configForm.backup_cron,
  enabled: configLoaded,
  debounceMs: 300,
  fallbackMessage: '查询 Cron 执行时间失败',
  publicMessages: backupErrorMessages,
})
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

const loadBackupConfig = async () => {
  if (configLoading.value) return
  configLoading.value = true
  loadError.value = null
  try {
    const config = await backupAPI.fetchBackupConfig(http)
    if (!isActive()) return
    if (config) {
      const cronExpression = config.backup_cron || BACKUP_DEFAULT_CRON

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
    if (!isActive()) return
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
    if (isMounted()) configLoading.value = false
  }
}

const buildValidatedPayload = (): { payload: backupAPI.BackupConfigInput } | { error: string } => {
  const error =
    validateIntegerRange(
      configForm.backup_retention,
      BACKUP_LIMITS.retention.min,
      BACKUP_LIMITS.retention.max,
      '保留天数',
    ) ??
    validateIntegerRange(
      configForm.backup_max_count,
      BACKUP_LIMITS.maxCount.min,
      BACKUP_LIMITS.maxCount.max,
      '最大备份数',
    )

  if (error) {
    return { error }
  }

  return {
    payload: {
      backup_enabled: configForm.backup_enabled,
      backup_cron: configForm.backup_cron,
      backup_retention: configForm.backup_retention as number,
      backup_max_count: configForm.backup_max_count as number,
      backup_compress: configForm.backup_compress,
    },
  }
}

const saveConfig = async () => {
  if (!configLoaded.value || configLoading.value || configSaving.value) return
  const validated = buildValidatedPayload()
  if ('error' in validated) {
    notify({
      title: '保存备份配置失败',
      type: 'error',
      description: validated.error,
    })
    return
  }
  configSaving.value = true
  close()
  const savedSnapshot = cloneSettingsValue(validated.payload)
  try {
    const result = await backupAPI.saveBackupConfig(http, savedSnapshot)
    if (!isActive()) return
    markSaved(savedSnapshot)
    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        warningTitle: '配置已保存，尚未完全生效',
        fallbackMessage: '备份配置保存成功',
      }),
    )
    await loadCronTimes()
  } catch (error: unknown) {
    if (!isActive()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存备份配置失败',
      publicMessages: backupErrorMessages,
    })
    if (parsed.shouldNotify) {
      console.error('保存备份配置失败', parsed.diagnostics)
      notify({ title: '保存备份配置失败', type: 'error', description: parsed.message })
    }
  } finally {
    if (isMounted()) configSaving.value = false
  }
}

onMounted(() => {
  loadBackupConfig()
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
</style>
