<script setup lang="ts">
import {
  computed,
  onBeforeUnmount,
  onMounted,
  reactive,
  ref,
  toRef,
  useTemplateRef,
  watch,
} from 'vue'
import {
  Check,
  Refresh,
  Monitor,
  Link,
  Key,
  Setting,
  InfoFilled,
  WarningFilled,
  FolderOpened,
} from '@element-plus/icons-vue'
import type { FormInstance, FormRules } from 'element-plus'
import {
  extractMediaLibraryMediaInfo,
  fetchMediaLibraryConfig,
  fetchMediaLibraryLibraries,
  mediaLibraryMessages,
  saveMediaLibraryConfig,
  startMediaLibrarySync,
  type MediaLibraryConfig,
  type MediaLibraryLibraryOption,
  type MediaServerType,
} from '@/api/mediaLibrary'
import { fetchCronTimes, systemSettingsPublicMessages } from '@/api/systemSettings'
import { CRON_DEFAULTS, HTTP_URL_PATTERN } from '@/constants/validation'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useMediaLibrarySyncStatus } from '@/composables/useMediaLibrarySyncStatus'
import { useDeviceType } from '@/composables/useDeviceType'
import { cloneSettingsValue, useSettingsDirty } from '@/composables/useSettingsDirty'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { formatMaybeUnixDateTime } from '@/utils/timeUtils'
import CronPreviewInput from '@/components/common/CronPreviewInput.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'
import MediaWebhookSettings from './MediaWebhookSettings.vue'
import MediaSyncStatus from './MediaSyncStatus.vue'

const props = defineProps<{ serverType: MediaServerType; active: boolean }>()
// eslint-disable-next-line vue/no-setup-props-reactivity-loss -- 实例在页面生命周期内固定绑定产品，切标签只改变 active。
const serverType = props.serverType
const productName = serverType === 'emby' ? 'Emby' : 'Jellyfin'
const http = useHttpClient()
const { isMobile } = useDeviceType()
const formRef = useTemplateRef<FormInstance>('formRef')
const defaults: MediaLibraryConfig = {
  enabled: false,
  server_url: '',
  api_key: '',
  enable_media_notification: 0,
  sync_enabled: 0,
  sync_cron: CRON_DEFAULTS.embySync,
  enable_refresh_library: 0,
  enable_extract_media_info: 0,
  enable_delete_netdisk: 0,
  enable_auth: 1,
  sync_all_libraries: 1,
  selected_libraries: '[]',
  enable_daily_first_full_sync: 1,
  enable_playback_overview: 0,
  enable_playback_progress: 0,
  path_mappings: [],
}
const form = reactive<MediaLibraryConfig>({ ...defaults })
const loaded = ref(false)
const busy = ref(false)
const syncStartLoading = ref(false)
const savedEnabled = ref(false)
const savedSyncEnabled = ref(false)
const savedConnection = ref(false)
const availableLibraries = ref<MediaLibraryLibraryOption[]>([])
const selectedLibraryIds = ref<string[]>([])
const cronNextTimes = ref<string[]>([])
const cronTimesLoading = ref(false)
const cronError = ref('')
const readbackFailure = ref('')
const feedback = ref<SettingsFeedback | null>(null)
let mounted = true
const cronGate = createActiveRequestGate(() => mounted)
const libraryGate = createActiveRequestGate(() => mounted)
type MediaServerDirtyState = {
  form: Omit<MediaLibraryConfig, 'path_mappings' | 'selected_libraries'>
  selectedLibraryIds: string[]
}
const getDirtyState = (): MediaServerDirtyState => {
  const { path_mappings: _pathMappings, selected_libraries: _selectedLibraries, ...rest } = form
  void _pathMappings
  void _selectedLibraries
  return {
    form: rest,
    selectedLibraryIds: [...selectedLibraryIds.value],
  }
}
const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard: discardChanges,
} = useSettingsDirty(getDirtyState, {
  normalize: (state) => ({
    ...state,
    selectedLibraryIds: [...state.selectedLibraryIds].sort(),
  }),
  restore: (snapshot) => {
    Object.assign(form, snapshot.form)
    selectedLibraryIds.value = [...snapshot.selectedLibraryIds]
    form.selected_libraries = JSON.stringify(snapshot.selectedLibraryIds)
    libraryGate.invalidate()
    if (form.sync_all_libraries === 0 && availableLibraries.value.length === 0) {
      void loadLibraries()
    }
    formRef.value?.clearValidate()
  },
})
const {
  status: syncInfo,
  running: isSyncRunning,
  error: syncError,
  refresh: refreshStatus,
} = useMediaLibrarySyncStatus(http, serverType, toRef(props, 'active'))
const isStartSyncDisabled = computed(
  () =>
    busy.value ||
    syncStartLoading.value ||
    !loaded.value ||
    !savedEnabled.value ||
    !savedSyncEnabled.value ||
    !savedConnection.value ||
    isSyncRunning.value,
)
const publicMessages = mediaLibraryMessages(serverType)
const failureMessage = (error: unknown, title: string) => {
  const failure = parseHttpError(error, { publicMessages, fallbackMessage: title })
  if (!failure.shouldNotify) return null
  console.error(title, failure.diagnostics)
  return failure
}
const showFailure = (error: unknown, title: string, reveal = true) => {
  const failure = failureMessage(error, title)
  if (failure)
    feedback.value = {
      title:
        failure.kind === 'origin' || failure.kind === 'csrf' ? '请求被 QMediaSync 拒绝' : title,
      type: 'error',
      description: failure.message,
      reveal,
    }
}
const syncFailure = computed(() =>
  syncError.value
    ? parseHttpError(syncError.value, {
        publicMessages,
        fallbackMessage: `查询 ${productName} 同步状态失败`,
      })
    : null,
)
watch(syncFailure, (failure) => {
  if (failure?.shouldNotify) console.error(`查询 ${productName} 同步状态失败`, failure.diagnostics)
})
const clearFeedback = () => {
  feedback.value = null
  readbackFailure.value = ''
}
const formRules: FormRules = {
  server_url: [
    {
      pattern: HTTP_URL_PATTERN,
      message: '请输入有效的 URL 格式，如：http://ip:port',
      trigger: 'blur',
    },
  ],
}
const loadConfig = async (afterSave = false) => {
  try {
    const result = await fetchMediaLibraryConfig(http, serverType)
    if (!mounted) return false
    Object.assign(form, defaults, result.exists ? result.config : {})
    form.server_url ??= ''
    form.api_key ??= ''
    savedEnabled.value = form.enabled
    savedSyncEnabled.value = Boolean(form.sync_enabled)
    savedConnection.value = Boolean(form.server_url && form.api_key)
    try {
      const selected: unknown = JSON.parse(form.selected_libraries)
      selectedLibraryIds.value = Array.isArray(selected)
        ? selected.filter((id): id is string => typeof id === 'string')
        : []
    } catch {
      selectedLibraryIds.value = []
    }
    loaded.value = true
    markSaved()
    return true
  } catch (error) {
    if (!mounted) return false
    const title = afterSave
      ? `${productName} 配置已保存，但刷新失败`
      : `加载 ${productName} 配置失败`
    if (afterSave) {
      const failure = failureMessage(error, title)
      if (failure)
        readbackFailure.value = `${title}：${failure.kind === 'origin' || failure.kind === 'csrf' ? '请求被 QMediaSync 拒绝：' : ''}${failure.message}`
    } else {
      resetDirty()
      showFailure(error, title, false)
    }
    return false
  }
}
const loadLibraries = async (afterSave = false) => {
  if (form.sync_all_libraries !== 0) return
  const requestId = libraryGate.next()
  try {
    const result = await fetchMediaLibraryLibraries(http, serverType)
    if (!libraryGate.isCurrent(requestId)) return
    availableLibraries.value = result.libraries
    if (result.warnings.length)
      feedback.value = {
        title: afterSave
          ? '配置已保存，媒体库清理未完成'
          : `${productName} 媒体库列表已更新，清理未完成`,
        type: 'warning',
        description: [
          afterSave ? feedback.value?.description || `${productName} 配置已保存` : '',
          ...result.warnings,
        ]
          .filter(Boolean)
          .join('；'),
        reveal: afterSave,
      }
  } catch (error) {
    if (!libraryGate.isCurrent(requestId)) return
    const title = afterSave
      ? `${productName} 配置已保存，但无法获取媒体库`
      : `无法获取 ${productName} 媒体库`
    if (afterSave) {
      const failure = failureMessage(error, title)
      if (failure) readbackFailure.value = `${title}：${failure.message}`
    } else showFailure(error, title, false)
  }
}
const loadSettings = async () => {
  if (busy.value) return
  busy.value = true
  clearFeedback()
  try {
    if (await loadConfig()) await loadLibraries()
  } finally {
    if (mounted) busy.value = false
  }
}
const handleSyncModeChange = (value: number) => {
  libraryGate.invalidate()
  if (value === 0) void loadLibraries()
}
const save = async () => {
  if (!loaded.value || busy.value || syncStartLoading.value || !formRef.value) return
  libraryGate.invalidate()
  busy.value = true
  try {
    await formRef.value.validate()
  } catch {
    if (mounted) busy.value = false
    return
  }
  if (!mounted) return
  clearFeedback()
  const savedSnapshot = cloneSettingsValue(getDirtyState())
  try {
    // 隐藏映射不提交，保留服务器上更新后的映射。
    const fields = { ...form }
    delete (fields as Partial<MediaLibraryConfig>).path_mappings
    const result = await saveMediaLibraryConfig(http, serverType, {
      ...fields,
      server_url: form.server_url.trim(),
      api_key: form.api_key.trim(),
      selected_libraries: JSON.stringify(selectedLibraryIds.value),
    })
    if (!mounted) return
    savedEnabled.value = form.enabled
    savedSyncEnabled.value = Boolean(form.sync_enabled)
    savedConnection.value = Boolean(form.server_url.trim() && form.api_key.trim())
    markSaved(savedSnapshot)
    feedback.value = {
      title: result.warnings.length ? '配置已保存，尚未完全生效' : '保存成功',
      type: result.warnings.length ? 'warning' : 'success',
      description: [result.message?.trim() || `${productName} 配置已保存`, ...result.warnings].join(
        '；',
      ),
    }
    if (await loadConfig(true)) await loadLibraries(true)
    void refreshStatus()
  } catch (error) {
    if (mounted) showFailure(error, `保存 ${productName} 配置失败`)
  } finally {
    if (mounted) {
      busy.value = false
    }
  }
}
const extract = async () => {
  if (busy.value || syncStartLoading.value || !savedEnabled.value || !savedConnection.value) return
  libraryGate.invalidate()
  busy.value = true
  clearFeedback()
  try {
    const result = await extractMediaLibraryMediaInfo(http, serverType)
    if (mounted)
      feedback.value = {
        title: '触发提取媒体信息成功',
        type: result.warnings.length ? 'warning' : 'success',
        description: [
          result.message?.trim(),
          ...result.warnings,
          '已提交提取任务，请在下载队列查看进度',
        ]
          .filter(Boolean)
          .join('；'),
        reveal: false,
      }
  } catch (error) {
    if (mounted) showFailure(error, '触发提取媒体信息失败', false)
  } finally {
    if (mounted) busy.value = false
  }
}
const startSync = async () => {
  if (isStartSyncDisabled.value) return
  libraryGate.invalidate()
  syncStartLoading.value = true
  clearFeedback()
  try {
    const result = await startMediaLibrarySync(http, serverType)
    if (!mounted) return
    feedback.value = {
      title: '同步请求已受理',
      type: result.warnings.length ? 'warning' : 'success',
      description: result.warnings.length
        ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
        : result.message?.trim() || `${productName} 条目同步请求已受理`,
      reveal: false,
    }
    await refreshStatus(true)
  } catch (error) {
    if (mounted) showFailure(error, `启动 ${productName} 同步失败`, false)
  } finally {
    if (mounted) syncStartLoading.value = false
  }
}
const fetchCronNextTimes = async () => {
  const requestId = cronGate.next()
  cronError.value = ''
  if (!form.sync_cron.trim()) {
    cronNextTimes.value = []
    cronTimesLoading.value = false
    return
  }
  cronTimesLoading.value = true
  try {
    const times = await fetchCronTimes(http, form.sync_cron.trim())
    if (cronGate.isCurrent(requestId)) cronNextTimes.value = times.map(formatMaybeUnixDateTime)
  } catch (error) {
    if (!cronGate.isCurrent(requestId)) return
    cronNextTimes.value = []
    const failure = parseHttpError(error, {
      fallbackMessage: '获取 Cron 执行时间失败',
      publicMessages: systemSettingsPublicMessages,
    })
    if (failure.shouldNotify) {
      console.error('获取 Cron 执行时间失败', failure.diagnostics)
      cronError.value = failure.message
    }
  } finally {
    if (cronGate.isCurrent(requestId)) cronTimesLoading.value = false
  }
}
watch(
  () => form.sync_cron,
  () => {
    cronGate.invalidate()
    cronNextTimes.value = []
    cronTimesLoading.value = false
    cronError.value = ''
  },
  { flush: 'sync' },
)
onMounted(loadSettings)
onBeforeUnmount(() => {
  mounted = false
  cronGate.invalidate()
  libraryGate.invalidate()
})
</script>

<template>
  <div class="media-server-settings">
    <div class="emby-settings-wrapper">
      <el-form
        :model="form"
        :rules="formRules"
        :disabled="!loaded || busy || syncStartLoading"
        :label-position="isMobile ? 'top' : 'left'"
        :label-width="200"
        class="emby-form"
        ref="formRef"
        @submit.prevent="save"
      >
        <el-card class="qms-card settings-card emby-server-card" shadow="never">
          <template #header>
            <div class="card-header-wrapper">
              <div class="card-header-icon server-icon" aria-hidden="true">
                <el-icon :size="20"><Monitor /></el-icon>
              </div>
              <div class="card-header-content">
                <h2 class="card-title">{{ productName }} 服务器配置</h2>
                <p class="card-subtitle">配置服务器连接信息</p>
              </div>
            </div>
          </template>
          <el-form-item :label="`启用 ${productName}`" prop="enabled">
            <el-switch v-model="form.enabled" :aria-label="`启用 ${productName}`" />
            <p class="form-help">关闭后暂停此服务器的同步与联动，已保存的设置会保留。</p>
          </el-form-item>
          <el-form-item :label="`${productName} 服务器地址`" prop="server_url">
            <el-input
              v-model="form.server_url"
              :placeholder="`请输入 ${productName} 服务器地址，格式：http://ip:port`"
              :aria-label="`${productName} 服务器地址`"
              class="limited-width-input"
              :prefix-icon="Link"
              clearable
            />
            <p class="form-help">填写完整服务地址，支持反向代理子路径。更改后请保存设置。</p>
          </el-form-item>
          <el-form-item :label="`${productName} API Key`" prop="api_key">
            <el-input
              v-model="form.api_key"
              type="password"
              show-password
              :placeholder="`请输入 ${productName} API Key`"
              :aria-label="`${productName} API Key`"
              class="limited-width-input"
              :prefix-icon="Key"
            />
            <p class="form-help">
              使用对应服务器生成的 API Key。同步、刷新和提取使用已保存的配置。
            </p>
          </el-form-item>
        </el-card>
        <MediaWebhookSettings
          :server-type="serverType"
          :product-name="productName"
          :disabled="!loaded || busy || syncStartLoading"
          :active="active"
          v-model:auth="form.enable_auth"
          v-model:notification="form.enable_media_notification"
          v-model:overview="form.enable_playback_overview"
          v-model:progress="form.enable_playback_progress"
        />
        <el-card class="qms-card settings-card sync-features-card" shadow="never">
          <template #header>
            <div class="card-header-wrapper">
              <div class="card-header-icon features-icon" aria-hidden="true">
                <el-icon :size="20"><Setting /></el-icon>
              </div>
              <div class="card-header-content">
                <h3 class="card-title">同步和功能配置</h3>
                <p class="card-subtitle">配置 STRM 同步与媒体库联动功能</p>
              </div>
            </div>
          </template>

          <div class="feature-item">
            <el-form-item label="入库后提取媒体信息" prop="enable_extract_media_info">
              <div class="switch-wrapper">
                <el-switch
                  v-model="form.enable_extract_media_info"
                  :active-value="1"
                  :inactive-value="0"
                  :disabled="busy"
                />
                <span class="switch-label" :class="{ 'is-active': form.enable_extract_media_info }">
                  {{ form.enable_extract_media_info ? '启用' : '禁用' }}
                </span>
              </div>
            </el-form-item>
            <div class="feature-description">
              <p class="feature-note">
                QMediaSync 收到
                {{ productName }} 入库通知后，会自动提取该资源的视频、音频、内封字幕等媒体信息，帮助
                {{ productName }} 更快起播。
              </p>
            </div>
          </div>

          <el-divider class="feature-divider" />

          <div class="feature-item">
            <el-form-item label="启用同步" prop="sync_enabled">
              <div class="switch-wrapper">
                <el-switch
                  v-model="form.sync_enabled"
                  :active-value="1"
                  :inactive-value="0"
                  :disabled="busy"
                />
                <span class="switch-label" :class="{ 'is-active': form.sync_enabled }">
                  {{ form.sync_enabled ? '已启用' : '已禁用' }}
                </span>
              </div>
            </el-form-item>
            <div class="feature-description">
              <p class="feature-note">
                启用后会把 {{ productName }} 条目同步到 QMediaSync
                本地，并与网盘文件建立关联，用于刷新媒体库和联动删除网盘文件。
              </p>
            </div>
          </div>

          <!-- {{ productName }} 条目同步范围选择卡片 - 只有启用同步时才显示 -->
          <el-card
            v-if="form.sync_enabled === 1"
            class="qms-card-sm settings-card library-selection-card"
            shadow="never"
          >
            <template #header>
              <div class="card-header-wrapper">
                <div class="card-header-icon library-icon" aria-hidden="true">
                  <el-icon :size="20"><FolderOpened /></el-icon>
                </div>
                <div class="card-header-content">
                  <h3 class="card-title">媒体库条目同步选择</h3>
                  <p class="card-subtitle">选择需要同步条目的 {{ productName }} 媒体库</p>
                </div>
              </div>
            </template>

            <el-form-item label="同步模式">
              <el-radio-group v-model="form.sync_all_libraries" @change="handleSyncModeChange">
                <el-radio :value="1">全部媒体库</el-radio>
                <el-radio :value="0">指定媒体库</el-radio>
              </el-radio-group>
              <div class="form-help">
                <el-icon><InfoFilled /></el-icon>
                <span
                  >选择“全部媒体库”会同步所有媒体库中的条目（包括未来新增的媒体库）；选择“指定媒体库”可手动选择需要同步条目的媒体库</span
                >
              </div>
            </el-form-item>

            <el-form-item label="选择媒体库" v-if="form.sync_all_libraries === 0">
              <el-checkbox-group v-model="selectedLibraryIds" class="library-checkbox-group">
                <el-checkbox
                  v-for="lib in availableLibraries"
                  :key="lib.library_id"
                  :value="lib.library_id"
                  class="library-checkbox"
                >
                  {{ lib.name }}
                </el-checkbox>
              </el-checkbox-group>
              <div class="form-help" v-if="availableLibraries.length === 0">
                <el-icon><WarningFilled /></el-icon>
                <span class="warning-text">请先保存服务器连接配置，再重新选择媒体库</span>
              </div>
            </el-form-item>
          </el-card>

          <el-divider class="feature-divider" />

          <div class="feature-item" :class="{ 'is-disabled': !form.sync_enabled }">
            <el-form-item label="同步时间" prop="sync_cron" :error="cronError">
              <CronPreviewInput
                v-model="form.sync_cron"
                :placeholder="`请输入 Cron 表达式，如：${CRON_DEFAULTS.embySync}`"
                :disabled="busy || !form.sync_enabled"
                input-class="limited-width-input"
                clearable
                :times="cronNextTimes"
                :times-loading="cronTimesLoading"
                times-label="接下来 5 次执行时间："
                @blur="fetchCronNextTimes"
              >
                <template #help>
                  <div class="form-help">
                    <el-icon><InfoFilled /></el-icon>
                    <span
                      >Cron 表达式，格式：分 时 日 月 周（如：{{
                        CRON_DEFAULTS.embySync
                      }}
                      表示每小时整点执行）</span
                    >
                  </div>
                </template>
              </CronPreviewInput>
            </el-form-item>
            <el-form-item label="每日首次全量同步" prop="enable_daily_first_full_sync">
              <div class="switch-wrapper">
                <el-switch
                  v-model="form.enable_daily_first_full_sync"
                  :active-value="1"
                  :inactive-value="0"
                  :disabled="busy || !form.sync_enabled"
                />
                <span
                  class="switch-label"
                  :class="{ 'is-active': form.enable_daily_first_full_sync }"
                >
                  {{ form.enable_daily_first_full_sync ? '启用' : '禁用' }}
                </span>
              </div>
              <div class="form-help">
                <el-icon><InfoFilled /></el-icon>
                <span>启用后，每天第一次定时同步执行全量同步，之后当天定时同步执行增量同步</span>
              </div>
            </el-form-item>
          </div>

          <el-divider class="feature-divider" />

          <div class="feature-item" :class="{ 'is-disabled': !form.sync_enabled }">
            <el-form-item label="同步后刷新媒体库" prop="enable_refresh_library">
              <div class="switch-wrapper">
                <el-switch
                  v-model="form.enable_refresh_library"
                  :active-value="1"
                  :inactive-value="0"
                  :disabled="busy || !form.sync_enabled"
                />
                <span class="switch-label" :class="{ 'is-active': form.enable_refresh_library }">
                  {{ form.enable_refresh_library ? '启用' : '禁用' }}
                </span>
              </div>
            </el-form-item>
            <div class="feature-description">
              <p>
                开启后，已保存的 STRM 同步目录新增 STRM 或元数据下载任务，以及上传后 STRM
                实际新增或更新时，QMediaSync 会通知 {{ productName }} 刷新相关媒体。
              </p>
              <p>
                请先完成一次条目全量同步，建立媒体库与同步目录的关联。刷新会等待相关同步和元数据下载结束；是否扫描完成，以
                {{ productName }} 中的实际结果为准。条目同步本身不会触发服务器扫描。
              </p>
              <p>
                临时手动同步不触发刷新；STRM Webhook
                需由调用方显式开启刷新。服务器实时监控可作为补充。
              </p>
            </div>
          </div>

          <el-divider class="feature-divider" />

          <div class="feature-item danger-item">
            <div class="delete-settings" :class="{ 'is-disabled': !form.sync_enabled }">
              <el-form-item label="删除时联动删除网盘文件" prop="enable_delete_netdisk">
                <div class="switch-wrapper">
                  <el-switch
                    v-model="form.enable_delete_netdisk"
                    :active-value="1"
                    :inactive-value="0"
                    :disabled="busy || !form.sync_enabled"
                    class="danger-switch"
                  />
                  <span class="switch-label" :class="{ 'is-danger': form.enable_delete_netdisk }">
                    {{ form.enable_delete_netdisk ? '启用' : '禁用' }}
                  </span>
                </div>
              </el-form-item>
              <div class="feature-description">
                <p>
                  开启前，请先完成当前服务器的条目全量同步，并
                  <template v-if="serverType === 'jellyfin'"
                    >配置 Jellyfin 官方 Webhook 插件，</template
                  >
                  <template v-else>在 Emby 中配置媒体删除通知，</template>
                  确认 STRM、同步目录与网盘源文件对应。收到删除通知后，QMediaSync 会核对原条目、STRM
                  和文件归属，再删除已确认的网盘源文件及附件。
                </p>
                <el-alert type="warning" :closable="false" class="danger-alert">
                  <p>
                    电影、整季或整剧满足目录清理条件时，可能删除整个网盘目录，包括其中的其他文件和子目录；条件不足时，仅处理已确认的文件及附件。仍被本服务器其他媒体使用的文件会保留。
                  </p>
                  <p>
                    只想清理本地 STRM
                    时，请先关闭并保存。关闭期间收到的删除通知不会在重新开启后补删。
                  </p>
                  <p>
                    删除仅核验本服务器的媒体；多个服务器共用源文件时，各端不会互相检查引用，请自行管理。
                  </p>
                </el-alert>
              </div>
            </div>
          </div>
        </el-card>

        <ResponsiveActionBar :is-mobile="isMobile">
          <template #actions>
            <el-button
              type="primary"
              size="large"
              :icon="Check"
              :loading="busy"
              :disabled="!loaded || busy || syncStartLoading"
              @click="save"
              >保存设置</el-button
            >

            <el-button v-if="!loaded" :disabled="busy" @click="loadSettings">重试加载</el-button>
            <el-button
              size="large"
              :icon="Refresh"
              :disabled="!savedEnabled || !savedConnection || busy || syncStartLoading"
              @click="extract"
              >提取媒体信息</el-button
            >
          </template>
          <template #help
            ><p>
              提取结果可在<router-link to="/download-queue">下载队列页</router-link>查看。
            </p></template
          >
        </ResponsiveActionBar>
      </el-form>
      <SettingsFeedbackAlert
        :status="feedback"
        :auto-reveal="active"
        class="emby-status-alert"
        @close="clearFeedback"
      />
      <el-alert
        v-if="readbackFailure"
        :title="readbackFailure"
        type="error"
        :closable="false"
        show-icon
        class="readback-failure"
        role="alert"
      />
      <MediaSyncStatus
        :product-name="productName"
        :sync-info="syncInfo"
        :error-message="syncFailure?.shouldNotify ? syncFailure.message : ''"
        :is-sync-running="isSyncRunning"
        :starting="syncStartLoading"
        :disabled="isStartSyncDisabled"
        @start="startSync"
      />
      <SettingsDirtyBar
        :dirty="isDirty"
        :saving="busy"
        :save-disabled="!loaded || syncStartLoading"
        @save="save"
        @discard="discardChanges"
      />
    </div>
  </div>
</template>
<style scoped>
.media-server-settings {
  display: block;
  background: transparent;
}

.emby-settings-wrapper {
  margin: 0 auto;
}

.emby-form {
  display: flex;
  flex-direction: column;
  gap: 20px;
  margin-bottom: 24px;
}

.settings-card {
  width: 100%;
  margin-right: 0;
  overflow: hidden;
  border-radius: var(--qms-radius-card);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-surface);
  box-shadow: var(--qms-shadow-card);
}

.settings-card :deep(.el-card__header) {
  padding: 16px 20px;
  border-bottom: 1px solid var(--qms-hairline);
}

.settings-card :deep(.el-card__body) {
  background: var(--qms-bg-surface);
}

.library-selection-card {
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
  box-shadow: none;
}

.library-selection-card :deep(.el-card__body) {
  background: var(--qms-bg-grouped);
}

.card-header-wrapper {
  display: flex;
  align-items: center;
  gap: 14px;
}

.card-header-icon {
  width: 38px;
  height: 38px;
  border-radius: var(--qms-radius-control);
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.server-icon {
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.features-icon {
  background: var(--qms-teal-soft);
  color: var(--qms-teal);
}

.library-icon {
  background: var(--qms-accent-soft);
  color: var(--qms-accent);
}

.card-header-content {
  flex: 1;
  min-width: 0;
}

.card-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
  line-height: 1.4;
}

.card-subtitle {
  margin: 2px 0 0;
  font-size: 12.5px;
  color: var(--qms-text-secondary);
}

.limited-width-input,
.media-server-settings :deep(.limited-width-input) {
  max-width: 600px;
}

.form-help {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  font-size: 13px;
  color: var(--qms-text-secondary);
  margin-top: 8px;
  line-height: 1.55;
}

.form-help .el-icon {
  margin-top: 3px;
  flex-shrink: 0;
}

.switch-wrapper {
  display: flex;
  align-items: center;
  gap: 12px;
}

.danger-switch {
  --el-switch-on-color: var(--qms-danger);
}

.switch-label {
  font-size: 13.5px;
  color: var(--qms-text-secondary);
  font-weight: 500;
  transition: color 0.15s ease;
}

.switch-label.is-active {
  color: var(--qms-success);
}

.switch-label.is-danger {
  color: var(--qms-danger);
}

.warning-text {
  color: var(--qms-warning);
}

.feature-item {
  padding: 16px 0;
}

.feature-item:first-child {
  padding-top: 0;
}

.feature-item.is-disabled,
.delete-settings.is-disabled {
  opacity: 0.55;
  pointer-events: none;
}

.danger-item {
  background: var(--qms-danger-soft);
  padding: 18px 20px;
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-danger-border);
}

.danger-alert {
  margin-bottom: 12px;
  border-radius: var(--qms-radius-control);
}

.feature-description {
  font-size: 13px;
  color: var(--qms-text-regular);
  line-height: 1.75;
  margin-top: 8px;
}

.feature-description p {
  margin: 6px 0;
}

.feature-note {
  color: var(--qms-text-secondary);
}

.feature-divider {
  margin: 16px 0;
  border-color: var(--qms-hairline);
}

.emby-status-alert,
.readback-failure {
  margin-bottom: 20px;
  border-radius: var(--qms-radius-inner);
}

@media (max-width: 768px) {
  .emby-settings-wrapper {
    max-width: 100%;
  }

  .emby-form {
    gap: 16px;
  }

  .settings-card {
    border-radius: var(--qms-radius-inner);
  }

  .card-header-wrapper {
    flex-wrap: wrap;
  }

  .card-header-icon {
    width: 34px;
    height: 34px;
  }

  .card-title {
    font-size: 14.5px;
  }

  .card-subtitle {
    font-size: 12px;
  }

  .limited-width-input,
  .media-server-settings :deep(.limited-width-input) {
    max-width: 100%;
  }

  .form-help {
    flex-wrap: wrap;
  }

  .feature-item {
    padding: 12px 0;
  }

  .danger-item {
    padding: 14px;
  }

  .danger-alert {
    font-size: 12px;
  }
}

@media (max-width: 480px) {
  .switch-wrapper {
    flex-direction: column;
    align-items: flex-start;
    gap: 8px;
  }

  .switch-label {
    font-size: 13px;
  }

  .feature-description {
    font-size: 12.5px;
  }
}
</style>
