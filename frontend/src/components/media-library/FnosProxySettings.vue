<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, shallowRef, useTemplateRef } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { Check } from '@element-plus/icons-vue'
import {
  fetchFnosProxySettings,
  fnosProxyPublicMessage,
  saveFnosProxySettings,
  type FnosProxyConfig,
  type FnosProxyRuntime,
  type FnosProxySettings,
} from '@/api/fnosProxy'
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
import FnosPathMappings from '@/components/fnos-proxy/FnosPathMappings.vue'
import FnosProxyStatus from '@/components/fnos-proxy/FnosProxyStatus.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'

withDefaults(defineProps<{ active?: boolean }>(), { active: true })
const notificationScope = 'fnos-proxy'
const http = useHttpClient()
const { isMobile } = useDeviceType()
const formRef = useTemplateRef<FormInstance>('formRef')
const form = reactive<FnosProxyConfig>({
  enabled: false,
  fnos_url: '',
  path_mappings: [],
})
const runtime = shallowRef<FnosProxyRuntime | null>(null)
const savedEnabled = shallowRef(false)
const loaded = shallowRef(false)
const loading = shallowRef(false)
const saving = shallowRef(false)
const loadError = shallowRef<SettingsFeedback | null>(null)
const disabled = computed(() => !loaded.value || loading.value || saving.value)
const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard: discardChanges,
} = useSettingsDirty(form, {
  normalize: (value) => ({
    enabled: value.enabled,
    fnos_url: value.fnos_url,
    path_mappings: value.path_mappings,
  }),
  restore: (snapshot) => {
    form.enabled = snapshot.enabled
    form.fnos_url = snapshot.fnos_url
    form.path_mappings = snapshot.path_mappings.map((row) => ({ ...row }))
    formRef.value?.clearValidate()
  },
})
let mounted = true
onBeforeUnmount(() => {
  mounted = false
})

const applySettings = (settings: FnosProxySettings) => {
  form.enabled = settings.config.enabled
  form.fnos_url = settings.config.fnos_url
  form.path_mappings = settings.config.path_mappings.map((row) => ({ ...row }))
  savedEnabled.value = settings.config.enabled
  runtime.value = settings.runtime
}
const showLoadFailure = (error: unknown, title: string) => {
  const failure = parseHttpError(error, { fallbackMessage: title })
  if (failure.shouldNotify) {
    loadError.value = {
      type: 'error',
      title,
      description: fnosProxyPublicMessage(failure.message),
    }
  }
}
const showSaveFailure = (error: unknown, title: string) => {
  const failure = parseHttpError(error, { fallbackMessage: title })
  if (failure.shouldNotify) {
    notifySettingsFeedback(
      {
        type: 'error',
        title,
        description: fnosProxyPublicMessage(failure.message),
      },
      { scope: notificationScope },
    )
  }
}
const load = async () => {
  if (loading.value || saving.value) return
  loading.value = true
  loadError.value = null
  closeSettingsNotification(notificationScope)
  try {
    const result = await fetchFnosProxySettings(http)
    if (!mounted) return
    applySettings(result)
    loaded.value = true
    markSaved()
  } catch (error) {
    if (mounted) {
      resetDirty()
      showLoadFailure(error, '读取设置失败')
    }
  } finally {
    if (mounted) loading.value = false
  }
}

const rules: FormRules = {
  fnos_url: [
    {
      validator: (_rule, value: string, callback) => {
        const address = value.trim()
        if (!address && !form.enabled) return callback()
        // 保留后端允许的本机地址简写，不能让 URL 构造器悄悄修正错误输入。
        if (!/^https?:\/\/[^/?#\s@]+\/?$/i.test(address)) {
          return callback(new Error('请输入飞牛影视完整服务地址，如 http://192.168.1.10:8005'))
        }
        try {
          const parsed = new URL(
            address.replace(/^(https?:\/\/):/i, (_match, prefix: string) => `${prefix}127.0.0.1:`),
          )
          if (parsed.port === '0') throw new Error('port')
          callback()
        } catch {
          callback(new Error('请检查飞牛影视地址，端口须在 1–65535 之间'))
        }
      },
      trigger: 'blur',
    },
  ],
}

const save = async () => {
  if (disabled.value || !formRef.value) return
  saving.value = true
  try {
    await formRef.value.validate()
  } catch {
    if (mounted) saving.value = false
    return
  }
  if (!mounted) return
  loadError.value = null
  closeSettingsNotification(notificationScope)
  try {
    const result = await saveFnosProxySettings(http, {
      enabled: form.enabled,
      fnos_url: form.fnos_url.trim(),
      path_mappings: form.path_mappings.map((row) => ({ ...row })),
    })
    if (!mounted) return
    applySettings(result)
    markSaved()
    notifySettingsFeedback(
      result.warnings.length || result.runtime.last_error || result.runtime.restart_required
        ? {
            title: '设置未完全应用',
            type: 'warning',
            description: result.warnings.length
              ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
              : [result.message?.trim(), '设置已保存，请检查运行状态后重新保存']
                  .filter(Boolean)
                  .join('；'),
          }
        : {
            title: '保存成功',
            type: 'success',
            description: result.message?.trim() || '设置已保存并应用',
          },
      { scope: notificationScope },
    )
  } catch (error) {
    if (mounted) showSaveFailure(error, '保存失败')
  } finally {
    if (mounted) {
      saving.value = false
    }
  }
}

onMounted(load)
</script>

<template>
  <div class="fnos-proxy-content">
    <FnosProxyStatus :runtime="runtime" :saved-enabled="savedEnabled" />
    <div class="fnos-settings-wrapper">
      <div v-if="!loaded" class="load-state">
        <p>
          {{ loading ? '正在读取飞牛影视设置…' : '设置尚未读取，重试成功后才能编辑和保存。' }}
        </p>
        <el-button v-if="!loading" @click="load">重试加载</el-button>
      </div>

      <el-form
        class="fnos-settings-form"
        ref="formRef"
        :model="form"
        :rules="rules"
        :disabled="disabled"
        :label-position="isMobile ? 'top' : 'left'"
        :label-width="180"
        scroll-to-error
        @submit.prevent="save"
      >
        <SettingSection title="连接设置">
          <SettingRow
            label="启用反代"
            prop="enabled"
            description="在飞牛影视网页和支持 Emby 连接方式的播放器中播放 STRM 媒体。"
          >
            <el-switch v-model="form.enabled" aria-label="启用反代" />
          </SettingRow>

          <SettingRow
            layout="stacked"
            label="飞牛影视地址"
            prop="fnos_url"
            description="填写完整服务地址，包含 http:// 或 https:// 和所需端口。"
          >
            <el-input
              v-model="form.fnos_url"
              aria-label="飞牛影视地址"
              placeholder="如 http://192.168.1.10:8005"
              class="limited-width-input qms-mono"
              clearable
            />
            <template #extra>
              <p>
                想减少播放等待？可前往
                <router-link to="/settings/strm">STRM 设置</router-link>开启预加载。
              </p>
            </template>
          </SettingRow>
        </SettingSection>

        <SettingSection>
          <div class="fnos-mappings-body">
            <FnosPathMappings v-model="form.path_mappings" :disabled="disabled" />
          </div>
          <ResponsiveActionBar :is-mobile="isMobile" embedded class="fnos-save-actions">
            <template #actions>
              <el-button
                type="primary"
                size="large"
                :icon="Check"
                :loading="saving"
                :disabled="disabled"
                native-type="submit"
              >
                保存设置
              </el-button>
            </template>
          </ResponsiveActionBar>
          <SettingsFeedbackAlert
            :status="loadError"
            class="settings-feedback"
            @close="loadError = null"
          />
        </SettingSection>
      </el-form>
      <SettingsDirtyBar
        :dirty="isDirty"
        :saving="saving"
        :save-disabled="disabled"
        @save="save"
        @discard="discardChanges"
      />
    </div>
  </div>
</template>

<style scoped>
.fnos-proxy-content {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.fnos-settings-wrapper {
  width: 100%;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.load-state {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 18px;
  background: var(--qms-bg-surface);
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  color: var(--qms-text-secondary);
  font-size: 13.5px;
}

.load-state p {
  margin: 0;
}

.fnos-settings-form {
  min-width: 0;
}

.limited-width-input {
  width: 100%;
  max-width: 680px;
}

.fnos-mappings-body {
  padding: 18px 20px;
}

.fnos-mappings-body :deep(.card-title) {
  margin: 0 0 8px;
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
}

.settings-feedback {
  width: auto;
  margin: 0 20px 16px;
}

@media (max-width: 640px) {
  .fnos-mappings-body {
    padding: 14px 16px;
  }

  .settings-feedback {
    margin: 0 16px 14px;
  }
}
</style>
