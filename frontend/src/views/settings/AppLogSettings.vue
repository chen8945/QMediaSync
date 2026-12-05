<script setup lang="ts">
import type { LogLevel } from '@/types/log'
import { isLogLevel, LOG_LEVEL_OPTIONS } from '@/utils/logLevel'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { useHttpClient } from '@/http/client'
import { Check } from '@element-plus/icons-vue'
import { onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, shallowRef } from 'vue'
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
import { parseHttpError } from '@/http/errors'
import {
  fetchLogSettings,
  saveLogSettings,
  systemSettingsPublicMessages,
} from '@/api/systemSettings'

const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = shallowRef(false)
const configLoaded = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)
let mounted = true
let pageActive = true
const LOG_ROTATION_LIMITS = {
  maxSizeMB: { min: 1, max: 1024 },
  maxBackups: { min: 1, max: 100 },
  maxAgeDays: { min: 1, max: 365 },
} as const

const formData = reactive<{
  level: LogLevel
  maxSizeMB: number
  maxBackups: number
  maxAgeDays: number
}>({
  level: 'info',
  maxSizeMB: 10,
  maxBackups: 15,
  maxAgeDays: 7,
})
const { isDirty, markSaved, reset: resetDirty, discard } = useSettingsDirty(formData)

function normalizeLevel(value: unknown): LogLevel {
  return isLogLevel(value) ? value : 'info'
}

function normalizeNumber(value: unknown, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback
}

function validateRange(label: string, value: number, min: number, max: number): string | null {
  if (!Number.isInteger(value)) {
    return `${label}必须是整数`
  }
  if (value < min || value > max) {
    return `${label}必须在 ${min}-${max} 之间`
  }
  return null
}

function validateLogSettingForm(): string | null {
  const sizeError = validateRange(
    '单文件最大大小',
    formData.maxSizeMB,
    LOG_ROTATION_LIMITS.maxSizeMB.min,
    LOG_ROTATION_LIMITS.maxSizeMB.max,
  )
  if (sizeError) {
    return sizeError
  }

  const backupsError = validateRange(
    '保留备份数',
    formData.maxBackups,
    LOG_ROTATION_LIMITS.maxBackups.min,
    LOG_ROTATION_LIMITS.maxBackups.max,
  )
  if (backupsError) {
    return backupsError
  }

  return validateRange(
    '保留天数',
    formData.maxAgeDays,
    LOG_ROTATION_LIMITS.maxAgeDays.min,
    LOG_ROTATION_LIMITS.maxAgeDays.max,
  )
}

async function fetchLogSetting() {
  if (loading.value) return
  loadError.value = null
  try {
    loading.value = true
    const settings = await fetchLogSettings(http)
    if (!pageActive) return
    formData.level = normalizeLevel(settings.level)
    formData.maxSizeMB = normalizeNumber(settings.maxSizeMB, 10)
    formData.maxBackups = normalizeNumber(settings.maxBackups, 15)
    formData.maxAgeDays = normalizeNumber(settings.maxAgeDays, 7)
    configLoaded.value = true
    markSaved()
  } catch (error) {
    if (!pageActive) return
    resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取日志设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取日志设置失败：', parsed.diagnostics)
    loadError.value = {
      title: '获取日志设置失败',
      type: 'error',
      description: parsed.message,
    }
  } finally {
    if (mounted) loading.value = false
  }
}

async function saveLogSetting() {
  if (!configLoaded.value || loading.value) return
  closeSettingsNotification('log-settings')
  const validationError = validateLogSettingForm()
  if (validationError) {
    notifySettingsFeedback(
      {
        title: '保存失败',
        type: 'error',
        description: validationError,
      },
      { scope: 'log-settings' },
    )
    return
  }

  try {
    loading.value = true
    const settings = await saveLogSettings(http, {
      level: formData.level,
      maxSizeMB: formData.maxSizeMB,
      maxBackups: formData.maxBackups,
      maxAgeDays: formData.maxAgeDays,
    })
    if (!pageActive) return
    formData.level = normalizeLevel(settings.level)
    formData.maxSizeMB = normalizeNumber(settings.maxSizeMB, formData.maxSizeMB)
    formData.maxBackups = normalizeNumber(settings.maxBackups, formData.maxBackups)
    formData.maxAgeDays = normalizeNumber(settings.maxAgeDays, formData.maxAgeDays)
    markSaved()
    notifySettingsFeedback(
      {
        title: settings.warnings.length ? '设置已保存，尚未完全生效' : '保存成功',
        type: settings.warnings.length ? 'warning' : 'success',
        description: settings.warnings.length
          ? [settings.message?.trim(), ...settings.warnings].filter(Boolean).join('；')
          : settings.message?.trim() || '日志设置已保存',
      },
      { scope: 'log-settings' },
    )
  } catch (error) {
    if (!pageActive) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存日志设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存日志设置失败：', parsed.diagnostics)
    notifySettingsFeedback(
      {
        title: '保存失败',
        type: 'error',
        description: parsed.message,
      },
      { scope: 'log-settings' },
    )
  } finally {
    if (mounted) loading.value = false
  }
}

onMounted(() => {
  void fetchLogSetting()
})

onActivated(() => {
  pageActive = true
})

onDeactivated(() => {
  pageActive = false
  closeSettingsNotification('log-settings')
})

onBeforeUnmount(() => {
  mounted = false
  pageActive = false
  closeSettingsNotification('log-settings')
})
</script>

<template>
  <div class="main-content-container log-settings-container">
    <PageHeader />

    <el-form :model="formData" class="log-form">
      <SettingSection title="日志输出">
        <SettingRow
          label="日志等级"
          prop="level"
          description="控制主日志及各子系统的记录详略程度，排查问题时可临时切换为调试级别。"
        >
          <el-radio-group v-model="formData.level" :disabled="loading">
            <el-radio-button
              v-for="option in LOG_LEVEL_OPTIONS"
              :key="option.value"
              :value="option.value"
            >
              {{ option.label }}
            </el-radio-button>
          </el-radio-group>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="日志轮转与保留"
        description="历史日志按天数和数量清理，达到任一上限会删除较早的日志。"
      >
        <SettingRow
          label="单文件最大大小"
          prop="maxSizeMB"
          description="单个日志文件达到上限后自动切分归档，范围 1 到 1024 MB。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.maxSizeMB"
              :disabled="loading"
              :min="LOG_ROTATION_LIMITS.maxSizeMB.min"
              :max="LOG_ROTATION_LIMITS.maxSizeMB.max"
              :step="1"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">MB</span>
          </div>
        </SettingRow>

        <SettingRow
          label="保留备份数"
          prop="maxBackups"
          description="最多保留的历史归档日志数量，范围 1 到 100 个。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.maxBackups"
              :disabled="loading"
              :min="LOG_ROTATION_LIMITS.maxBackups.min"
              :max="LOG_ROTATION_LIMITS.maxBackups.max"
              :step="1"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">个</span>
          </div>
        </SettingRow>

        <SettingRow
          label="保留天数"
          prop="maxAgeDays"
          description="超过保留天数的历史日志将在维护时自动清理，范围 1 到 365 天。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.maxAgeDays"
              :disabled="loading"
              :min="LOG_ROTATION_LIMITS.maxAgeDays.min"
              :max="LOG_ROTATION_LIMITS.maxAgeDays.max"
              :step="1"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">天</span>
          </div>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :icon="Check"
              :loading="loading"
              :disabled="!configLoaded"
              @click="saveLogSetting"
            >
              保存设置
            </el-button>
            <el-button
              v-if="!configLoaded"
              size="large"
              :loading="loading"
              @click="fetchLogSetting"
            >
              重新加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <SettingsFeedbackAlert :status="loadError" class="save-status" @close="loadError = null" />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="loading"
      :save-disabled="!configLoaded"
      @save="saveLogSetting"
      @discard="discard"
    />
  </div>
</template>

<style scoped>
.log-form {
  margin: 0;
}

.save-status {
  margin-top: 16px;
}

@media (max-width: 640px) {
  .log-form :deep(.el-radio-group) {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    width: 100%;
  }

  .log-form :deep(.el-radio-button__inner) {
    width: 100%;
    text-align: center;
  }
}
</style>
