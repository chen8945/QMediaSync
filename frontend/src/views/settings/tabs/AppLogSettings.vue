<script setup lang="ts">
import type { LogLevel } from '@/types/log'
import { isLogLevel, LOG_LEVEL_OPTIONS } from '@/utils/logLevel'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { useHttpClient } from '@/http/client'
import { Check } from '@element-plus/icons-vue'
import { computed, onMounted, reactive, shallowRef } from 'vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { LOG_ROTATION_LIMITS } from '@/constants/validation'
import {
  createLosslessMiBBaseline,
  formatExactBytesHint,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'
import { validateIntegerRange } from '@/utils/formValidation'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'
import { parseHttpError } from '@/http/errors'
import {
  fetchLogSettings,
  saveLogSettings,
  systemSettingsPublicMessages,
} from '@/api/systemSettings'

const props = withDefaults(
  defineProps<{
    embedded?: boolean
    active?: boolean
  }>(),
  {
    embedded: false,
    active: true,
  },
)

const { isMounted, close, notify } = useScopedSettingsFeedback(['log-settings'], {
  isActive: () => props.active,
})
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = shallowRef(false)
const configLoaded = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)

interface LogFormState {
  level: LogLevel
  maxSizeMiB: number
  maxBackups: number
  maxAgeDays: number
}

interface LogDirtySnapshot {
  form: LogFormState
  maxSizeBytes: number | null
}

const formData = reactive<LogFormState>({
  level: 'info',
  maxSizeMiB: LOG_ROTATION_LIMITS.maxSizeMiB.default,
  maxBackups: LOG_ROTATION_LIMITS.maxBackups.default,
  maxAgeDays: LOG_ROTATION_LIMITS.maxAgeDays.default,
})
const maxSizeBaseline = reactive<LosslessMiBBaseline>(
  createLosslessMiBBaseline(LOG_ROTATION_LIMITS.maxSizeBytes.default),
)
const maxSizeExactHint = computed(() => formatExactBytesHint(maxSizeBaseline))
const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard,
} = useSettingsDirty<LogDirtySnapshot>(
  () => ({
    form: { ...formData },
    maxSizeBytes: resolveLosslessBytes(maxSizeBaseline, formData.maxSizeMiB),
  }),
  {
    restore(snapshot) {
      Object.assign(formData, snapshot.form)
      maxSizeBaseline.edited = false
    },
  },
)

function normalizeLevel(value: unknown): LogLevel {
  return isLogLevel(value) ? value : 'info'
}

function normalizeNumber(value: unknown, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback
}

function validateLogSettingForm(): string | null {
  const maxSizeBytes = resolveLosslessBytes(maxSizeBaseline, formData.maxSizeMiB)
  if (
    maxSizeBytes === null ||
    maxSizeBytes < LOG_ROTATION_LIMITS.maxSizeBytes.min ||
    maxSizeBytes > LOG_ROTATION_LIMITS.maxSizeBytes.max
  ) {
    return `单文件最大大小必须在 ${LOG_ROTATION_LIMITS.maxSizeMiB.min}-${LOG_ROTATION_LIMITS.maxSizeMiB.max} MB 之间`
  }

  const backupsError = validateIntegerRange(
    formData.maxBackups,
    LOG_ROTATION_LIMITS.maxBackups.min,
    LOG_ROTATION_LIMITS.maxBackups.max,
    '保留备份数',
  )
  if (backupsError) {
    return backupsError
  }

  return validateIntegerRange(
    formData.maxAgeDays,
    LOG_ROTATION_LIMITS.maxAgeDays.min,
    LOG_ROTATION_LIMITS.maxAgeDays.max,
    '保留天数',
  )
}

async function fetchLogSetting() {
  if (loading.value) return
  loadError.value = null
  try {
    loading.value = true
    const settings = await fetchLogSettings(http)
    if (!isMounted()) return
    formData.level = normalizeLevel(settings.level)
    Object.assign(
      maxSizeBaseline,
      createLosslessMiBBaseline(
        normalizeNumber(settings.max_size_bytes, LOG_ROTATION_LIMITS.maxSizeBytes.default),
      ),
    )
    formData.maxSizeMiB = maxSizeBaseline.displayMiB
    formData.maxBackups = normalizeNumber(
      settings.max_backups,
      LOG_ROTATION_LIMITS.maxBackups.default,
    )
    formData.maxAgeDays = normalizeNumber(
      settings.max_age_days,
      LOG_ROTATION_LIMITS.maxAgeDays.default,
    )
    configLoaded.value = true
    markSaved()
  } catch (error) {
    if (!isMounted()) return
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
    if (isMounted()) loading.value = false
  }
}

async function saveLogSetting() {
  if (!configLoaded.value || loading.value) return
  close()
  const validationError = validateLogSettingForm()
  if (validationError) {
    notify({
      title: '保存失败',
      type: 'error',
      description: validationError,
    })
    return
  }

  const maxSizeBytes = resolveLosslessBytes(maxSizeBaseline, formData.maxSizeMiB)
  if (maxSizeBytes === null) return

  try {
    loading.value = true
    const settings = await saveLogSettings(http, {
      level: formData.level,
      max_size_bytes: maxSizeBytes,
      max_backups: formData.maxBackups,
      max_age_days: formData.maxAgeDays,
    })
    if (!isMounted()) return
    formData.level = normalizeLevel(settings.level)
    Object.assign(
      maxSizeBaseline,
      createLosslessMiBBaseline(normalizeNumber(settings.max_size_bytes, maxSizeBytes)),
    )
    formData.maxSizeMiB = maxSizeBaseline.displayMiB
    formData.maxBackups = normalizeNumber(settings.max_backups, formData.maxBackups)
    formData.maxAgeDays = normalizeNumber(settings.max_age_days, formData.maxAgeDays)
    markSaved()
    notify(
      buildSettingsSaveFeedback(settings, {
        successTitle: '保存成功',
        fallbackMessage: '日志设置已保存',
      }),
    )
  } catch (error) {
    if (!isMounted()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存日志设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存日志设置失败：', parsed.diagnostics)
    notify({
      title: '保存失败',
      type: 'error',
      description: parsed.message,
    })
  } finally {
    if (isMounted()) loading.value = false
  }
}

onMounted(() => {
  void fetchLogSetting()
})
</script>

<template>
  <div class="main-content-container log-settings-container">
    <PageHeader v-if="!embedded" />

    <el-form :model="formData" scroll-to-error class="log-form" @submit.prevent="saveLogSetting">
      <SettingSection title="日志输出">
        <SettingRow
          label="日志等级"
          prop="level"
          description="控制主日志及各子系统的记录详略程度，排查问题时可临时切换为调试级别"
        >
          <el-radio-group v-model="formData.level" aria-label="日志等级" :disabled="loading">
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
        description="历史日志按天数和数量清理，达到任一上限会删除较早的日志"
      >
        <SettingRow
          label="单文件最大大小"
          prop="maxSizeMiB"
          description="单个日志文件达到上限后自动切分归档，范围 1 到 1024 MB"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.maxSizeMiB"
              aria-label="单文件最大大小（MB）"
              :disabled="loading"
              :min="LOG_ROTATION_LIMITS.maxSizeMiB.min"
              :max="LOG_ROTATION_LIMITS.maxSizeMiB.max"
              :step="1"
              controls-position="right"
              class="setting-number-input qms-tabular"
              @update:model-value="maxSizeBaseline.edited = true"
            />
            <span class="field-unit">MB</span>
          </div>
          <template v-if="maxSizeExactHint" #extra>
            <p>{{ maxSizeExactHint }}</p>
          </template>
        </SettingRow>

        <SettingRow
          label="保留备份数"
          prop="maxBackups"
          description="最多保留的历史归档日志数量，范围 1 到 100 个"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.maxBackups"
              aria-label="保留备份数"
              :disabled="loading"
              :min="LOG_ROTATION_LIMITS.maxBackups.min"
              :max="LOG_ROTATION_LIMITS.maxBackups.max"
              :step="1"
              :precision="0"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">个</span>
          </div>
        </SettingRow>

        <SettingRow
          label="保留天数"
          prop="maxAgeDays"
          description="超过保留天数的历史日志将在维护时自动清理，范围 1 到 365 天"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.maxAgeDays"
              aria-label="保留天数"
              :disabled="loading"
              :min="LOG_ROTATION_LIMITS.maxAgeDays.min"
              :max="LOG_ROTATION_LIMITS.maxAgeDays.max"
              :step="1"
              :precision="0"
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
              native-type="submit"
              size="large"
              :icon="Check"
              :loading="loading"
              :disabled="!configLoaded"
              @click.prevent="saveLogSetting"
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

    <SettingsFeedbackAlert
      :status="loadError"
      class="save-status qms-settings-save-status"
      @close="loadError = null"
    />

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="loading"
      :save-disabled="!configLoaded"
      @save="saveLogSetting"
      @discard="discard"
    />
  </div>
</template>
