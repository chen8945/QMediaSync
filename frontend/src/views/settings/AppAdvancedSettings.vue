<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef } from 'vue'
import { Check, RefreshLeft } from '@element-plus/icons-vue'
import {
  fetchAdvancedSettings,
  saveAdvancedSettings,
  systemSettingsPublicMessages,
  type AdvancedSettings,
} from '@/api/systemSettings'
import type { APIFieldError, APIResponse } from '@/api/types'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { CACHE_SIZE_MB_LIMITS } from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { isAPIResponse } from '@/http/envelope'
import { parseHttpError, type ParsedHttpError } from '@/http/errors'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'

type OptionalNumber = number | null | undefined

withDefaults(
  defineProps<{
    embedded?: boolean
  }>(),
  {
    embedded: false,
  },
)

const BYTES_PER_MIB = 1024 * 1024

const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const { isMounted, isActive, close, notify } = useScopedSettingsFeedback(['advanced-settings'])
const loadRequestGate = useActiveRequestGate()

const loading = shallowRef(false)
const saving = shallowRef(false)
const configLoaded = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)
const cacheFieldError = shallowRef('')

const minCacheSizeMB = shallowRef<number>(CACHE_SIZE_MB_LIMITS.min)
const maxCacheSizeMB = shallowRef<number>(CACHE_SIZE_MB_LIMITS.max)
const defaultCacheSizeMB = shallowRef<number>(CACHE_SIZE_MB_LIMITS.default)

const formData = reactive<{ cacheSizeMB: OptionalNumber }>({
  cacheSizeMB: CACHE_SIZE_MB_LIMITS.default,
})

const { isDirty, markSaved, reset: resetDirty, discard } = useSettingsDirty(formData)

const formDisabled = computed(() => loading.value || saving.value || !configLoaded.value)
const isDefaultCacheSize = computed(() => formData.cacheSizeMB === defaultCacheSizeMB.value)

const bytesToMiB = (bytes: number | undefined, fallback: number): number => {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes <= 0) {
    return fallback
  }
  return Math.round(bytes / BYTES_PER_MIB)
}

const applyResponse = (data: AdvancedSettings) => {
  minCacheSizeMB.value = bytesToMiB(data.min_cache_size_bytes, CACHE_SIZE_MB_LIMITS.min)
  maxCacheSizeMB.value = bytesToMiB(data.max_cache_size_bytes, CACHE_SIZE_MB_LIMITS.max)
  defaultCacheSizeMB.value = bytesToMiB(data.default_cache_size_bytes, CACHE_SIZE_MB_LIMITS.default)
  const resolvedMB =
    typeof data.cache_size_mb === 'number' &&
    Number.isFinite(data.cache_size_mb) &&
    data.cache_size_mb > 0
      ? Math.round(data.cache_size_mb)
      : bytesToMiB(data.cache_size_bytes, defaultCacheSizeMB.value)
  formData.cacheSizeMB = resolvedMB
}

const discardChanges = () => {
  if (discard()) {
    cacheFieldError.value = ''
  }
}

const resetToDefault = () => {
  if (formDisabled.value) return
  formData.cacheSizeMB = defaultCacheSizeMB.value
  cacheFieldError.value = ''
}

const validateCacheSize = (): number | null => {
  cacheFieldError.value = ''
  const value = formData.cacheSizeMB
  if (
    typeof value !== 'number' ||
    !Number.isInteger(value) ||
    value < minCacheSizeMB.value ||
    value > maxCacheSizeMB.value
  ) {
    cacheFieldError.value = `内存缓存大小必须是 ${minCacheSizeMB.value} 到 ${maxCacheSizeMB.value} MiB 之间的整数`
    return null
  }
  return value
}

const extractFieldErrors = (failure: ParsedHttpError): APIFieldError[] => {
  const response = failure.response
  if (!response || !isAPIResponse(response)) return []
  const body = response.data as APIResponse<unknown>
  return Array.isArray(body.field_errors) ? body.field_errors : []
}

const loadSettings = async () => {
  if (loading.value || saving.value) return
  const requestId = loadRequestGate.next()
  loading.value = true
  loadError.value = null
  try {
    const data = await fetchAdvancedSettings(http)
    if (!loadRequestGate.isCurrent(requestId) || !isActive()) return
    applyResponse(data)
    cacheFieldError.value = ''
    configLoaded.value = true
    markSaved()
  } catch (error) {
    if (!loadRequestGate.isCurrent(requestId) || !isActive()) return
    if (!configLoaded.value) resetDirty()
    const failure = parseHttpError(error, {
      fallbackMessage: '加载高级系统参数失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!failure.shouldNotify) return
    console.error('加载高级系统参数失败', failure.diagnostics)
    if (!configLoaded.value) {
      loadError.value = {
        title: '加载高级系统参数失败',
        type: 'error',
        description: failure.message,
      }
    } else {
      notify({
        title: '加载高级系统参数失败',
        type: 'error',
        description: failure.message,
      })
    }
  } finally {
    if (loadRequestGate.isCurrent(requestId) && isMounted()) {
      loading.value = false
    }
  }
}

const saveSettings = async () => {
  if (!configLoaded.value || loading.value || saving.value) return
  const validCacheSizeMB = validateCacheSize()
  if (validCacheSizeMB === null) {
    notify({
      title: '保存失败',
      type: 'error',
      description: cacheFieldError.value,
    })
    return
  }

  close()
  saving.value = true
  try {
    const result = await saveAdvancedSettings(http, {
      cache_size_mb: validCacheSizeMB,
    })
    if (!isActive()) return
    applyResponse(result.data)
    cacheFieldError.value = ''
    markSaved()
    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        warningTitle: '高级设置已保存，尚未完全生效',
        fallbackMessage: '内存缓存大小已更新并即时生效',
      }),
    )
  } catch (error) {
    if (!isActive()) return
    const failure = parseHttpError(error, {
      fallbackMessage: '保存高级系统参数失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!failure.shouldNotify) return
    console.error('保存高级系统参数失败', failure.diagnostics)
    for (const item of extractFieldErrors(failure)) {
      if (item.field === 'cache_size_mb' || item.field === 'cache_size_bytes') {
        cacheFieldError.value = item.message
      }
    }
    notify({
      title: '保存失败',
      type: 'error',
      description: failure.message,
    })
  } finally {
    if (isMounted()) {
      saving.value = false
    }
  }
}

onMounted(() => {
  void loadSettings()
})
</script>

<template>
  <div class="main-content-container advanced-settings-container">
    <PageHeader v-if="!embedded" />

    <el-form :model="formData" class="advanced-settings-form" @submit.prevent="saveSettings">
      <SettingSection
        title="内存缓存"
        description="调整进程内缓存上限，更改保存后即时生效，无需重启服务。"
      >
        <SettingRow
          label="内存缓存大小"
          prop="cacheSizeMB"
          :error="cacheFieldError"
          description="用于直链与版本查询的内存缓存，默认 20 MiB，范围 8–512 MiB，保存即时热生效（免重启）"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="formData.cacheSizeMB"
              :min="minCacheSizeMB"
              :max="maxCacheSizeMB"
              :step="4"
              :precision="0"
              :disabled="formDisabled"
              aria-label="内存缓存大小"
              controls-position="right"
              class="setting-number-input qms-tabular"
              @change="cacheFieldError = ''"
            />
            <span class="field-unit">MiB</span>
          </div>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :icon="Check"
              :loading="saving"
              :disabled="formDisabled"
              @click="saveSettings"
            >
              保存设置
            </el-button>
            <el-button
              size="large"
              :icon="RefreshLeft"
              :disabled="formDisabled || isDefaultCacheSize"
              @click="resetToDefault"
            >
              恢复默认
            </el-button>
            <el-button
              v-if="!configLoaded"
              size="large"
              :loading="loading"
              :disabled="saving"
              @click="loadSettings"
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
      :saving="saving"
      :save-disabled="formDisabled"
      @save="saveSettings"
      @discard="discardChanges"
    />
  </div>
</template>

<style scoped>
.advanced-settings-container {
  min-width: 0;
}

.advanced-settings-form {
  margin: 0;
}

.save-status {
  margin-top: 16px;
}
</style>
