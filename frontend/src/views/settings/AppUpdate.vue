<script lang="ts">
interface MarkdownRenderer {
  render: (source: string) => string
}

let markdownRendererPromise: Promise<MarkdownRenderer> | null = null

const loadMarkdownRenderer = (): Promise<MarkdownRenderer> => {
  if (!markdownRendererPromise) {
    markdownRendererPromise = Promise.all([import('markdown-it'), import('dompurify')])
      .then(([{ default: MarkdownIt }, { default: DOMPurify }]) => {
        const md = new MarkdownIt({
          html: true,
          breaks: true,
          linkify: true,
        })
        return {
          render: (source: string) => DOMPurify.sanitize(md.render(source)),
        }
      })
      .catch((error) => {
        markdownRendererPromise = null
        throw error
      })
  }
  return markdownRendererPromise
}
</script>

<script setup lang="ts">
import { computed, inject, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { routerKey } from 'vue-router'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useCronPreview } from '@/composables/useCronPreview'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { cloneSettingsValue, useSettingsDirty } from '@/composables/useSettingsDirty'
import { useUpdate } from '@/composables/useUpdate'
import { useUpdateBadgeState } from '@/composables/useUpdateBadge'
import { useVersion } from '@/composables/useVersion'
import { UPDATE_DEFAULT_CHECK_CRON } from '@/constants/validation'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { formatMaybeUnixDateTime } from '@/utils/timeUtils'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'
import {
  Check,
  CircleCheck,
  Connection,
  InfoFilled,
  Promotion,
  Refresh,
  Setting,
} from '@element-plus/icons-vue'
import { systemSettingsPublicMessages } from '@/api/systemSettings'
import {
  fetchIsFnOS,
  fetchUpdateChannel,
  fetchUpdateSettings,
  fetchUpdateStatus,
  saveUpdateSettings,
  updatePublicMessages,
  type UpdateChannelStatus,
  type UpdateSettingsPayload,
} from '@/api/update'
import { parseHttpError } from '@/http/errors'
import { useHttpClient } from '@/http/client'
import CronPreviewInput, { type CronPresetExample } from '@/components/common/CronPreviewInput.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'

const http = useHttpClient()
const router = inject(routerKey, null)
const { isMobile } = useDeviceType()
const {
  isMounted: isFeedbackMounted,
  isActive: isFeedbackActive,
  close: closeFeedback,
  notify: notifyFeedback,
} = useScopedSettingsFeedback(['update-settings'])
const fnosGate = useActiveRequestGate()
const channelGate = useActiveRequestGate()
const statusGate = useActiveRequestGate()
const settingsGate = useActiveRequestGate()

const activeNames = ref<string[]>([])
const hasInitializedActiveNames = ref(false)
const updateChannelStatus = ref<UpdateChannelStatus | null>(null)
const channelLoading = shallowRef(false)

const { versionInfo, versionLoading } = useVersion()
const { updateStatus, captureUpdateStatusGeneration, syncUpdateStatusFromExternal } =
  useUpdateBadgeState()

const {
  updateList,
  updateLoading,
  isUpdating,
  startingUpdate,
  cancelling,
  updatingVersion,
  updateProgress,
  showUpdateCompleteDialog,
  countdown,
  initializeUpdateState,
  loadUpdateList,
  updateToVersion,
  cancelUpdate,
  handleDownloadClick,
  manuallyRefresh,
} = useUpdate({ autoLoad: false })

const latestAvailableUpdate = computed(() =>
  updateList.value.find((item) => Boolean(item.has_update)),
)

const hasCurrentAsLatest = computed(
  () =>
    !latestAvailableUpdate.value && updateList.value.some((item) => item.latest && item.current),
)

const channelTagType = computed<'success' | 'primary' | 'info'>(() => {
  switch (updateChannelStatus.value?.mode) {
    case 'custom_mirror':
      return 'success'
    case 'proxy':
      return 'primary'
    default:
      return 'info'
  }
})

const channelModeHint = computed(() => {
  switch (updateChannelStatus.value?.mode) {
    case 'custom_mirror':
      return '当前通过自定义 GitHub 加速镜像下载安装包'
    case 'proxy':
      return '当前通过系统出站代理访问 GitHub 并下载安装包'
    case 'builtin_mirror':
      return '当前通过内置加速通道下载安装包，可在网络代理中自定义镜像或代理'
    case 'direct':
      return '当前直连 GitHub 下载安装包，如访问较慢可在网络代理中配置代理或加速镜像'
    default:
      return '在线更新仅通过 GitHub 发布渠道获取，可在网络代理中调整出站代理或加速镜像'
  }
})

watch(updateList, (updates) => {
  if (hasInitializedActiveNames.value || activeNames.value.length > 0 || updates.length === 0) {
    return
  }

  activeNames.value = [`update-${updates[0].version}`]
  hasInitializedActiveNames.value = true
})

const isFnOS = ref(false)
const isFnOSLoading = ref(false)
const isFnOSChecked = ref(false)

interface UpdateSettingsFormState {
  auto_check_update: boolean
  auto_update: boolean
  update_check_cron: string
}

const settingsForm = reactive<UpdateSettingsFormState>({
  auto_check_update: true,
  auto_update: false,
  update_check_cron: UPDATE_DEFAULT_CHECK_CRON,
})
const settingsMeta = ref({
  online_update_supported: true,
  is_prerelease_current: false,
  auto_update_eligible: true,
})
const settingsLoading = ref(false)
const settingsLoaded = ref(false)
const settingsSaving = ref(false)
const settingsLoadError = ref<SettingsFeedback | null>(null)
const settingsExpandedPanels = ref<string[]>([])

const expandUpdateSettings = () => {
  if (!settingsExpandedPanels.value.includes('update-settings')) {
    settingsExpandedPanels.value = ['update-settings']
  }
}

const updateSettingsSummary = computed(() => {
  if (!settingsLoaded.value) {
    if (settingsLoadError.value) return '加载失败，请重试加载'
    return settingsLoading.value ? '加载中…' : '配置后台自动检查正式版与无人值守自动升级策略'
  }
  if (!settingsForm.auto_check_update) {
    return '自动检查：已关闭 · 自动更新：已关闭'
  }
  const cronText = settingsForm.update_check_cron.trim() || UPDATE_DEFAULT_CHECK_CRON
  const autoUpdateText = !settingsMeta.value.online_update_supported
    ? '不支持在线安装'
    : settingsForm.auto_update
      ? '已开启'
      : '已关闭'
  return `自动检查：已开启（${cronText}）· 自动更新：${autoUpdateText}`
})
const updateSettingsErrorMessages = { ...updatePublicMessages, ...systemSettingsPublicMessages }
const updateCronExamples: readonly CronPresetExample[] = [
  { expr: '0 5 * * *', desc: '每天凌晨 5 点检查（默认，避开凌晨备份与维护）' },
  { expr: '0 6 * * *', desc: '每天早上 6 点检查' },
  { expr: '0 */12 * * *', desc: '每 12 小时检查一次' },
]

const isPrereleaseCurrent = computed(() =>
  Boolean(updateStatus.value?.is_prerelease_current || settingsMeta.value.is_prerelease_current),
)

const autoUpdateDescription = computed(() => {
  if (!settingsMeta.value.online_update_supported) {
    return '当前运行环境不支持程序内在线安装，已禁用自动更新；您仍可保留自动检查以点亮更新角标'
  }
  if (isPrereleaseCurrent.value) {
    return '当前正在运行测试版，系统将跳过无人值守自动更新，仅点亮「新」角标供您手动确认。开启自动更新仅对正式版生效，升级时可能触发服务重启'
  }
  return '仅在每日定时检查发现新版本且系统空闲时无人值守安装，升级期间会触发服务重启；手动点击检查不会自动安装'
})

const {
  cronTimes,
  cronTimesLoading,
  cronError,
  refresh: loadCronTimes,
} = useCronPreview({
  http,
  expression: () => settingsForm.update_check_cron,
  enabled: computed(() => settingsLoaded.value && settingsForm.auto_check_update),
  debounceMs: 300,
  fallbackMessage: '查询 Cron 执行时间失败',
  publicMessages: updateSettingsErrorMessages,
})

const {
  isDirty,
  markSaved,
  reset: resetDirty,
  discard: discardSettingsChanges,
} = useSettingsDirty(settingsForm, {
  normalize: (value) => ({
    auto_check_update: value.auto_check_update,
    auto_update: value.auto_check_update ? value.auto_update : false,
    update_check_cron: value.auto_check_update ? value.update_check_cron.trim() : '',
  }),
  restore: (snapshot) => {
    Object.assign(settingsForm, snapshot)
  },
})

watch(
  () => settingsForm.auto_check_update,
  (enabled) => {
    if (!enabled && settingsForm.auto_update) {
      settingsForm.auto_update = false
    }
  },
)

const markdownRenderer = shallowRef<MarkdownRenderer | null>(null)
let isMounted = true

onBeforeUnmount(() => {
  isMounted = false
})

const loadUpdateStatus = async () => {
  const requestId = statusGate.next()
  const statusGeneration = captureUpdateStatusGeneration()
  try {
    const status = await fetchUpdateStatus(http)
    if (!statusGate.isCurrent(requestId) || !isMounted) return
    syncUpdateStatusFromExternal(status, statusGeneration)
  } catch (error) {
    if (!statusGate.isCurrent(requestId) || !isMounted) return
    const failure = parseHttpError(error, {
      fallbackMessage: '获取版本状态摘要失败',
      publicMessages: updatePublicMessages,
    })
    if (failure.shouldNotify) console.error('获取版本状态摘要失败', failure.diagnostics)
  }
}

const loadUpdateSettings = async () => {
  if (settingsLoading.value) return
  const requestId = settingsGate.next()
  settingsLoading.value = true
  settingsLoadError.value = null
  try {
    const data = await fetchUpdateSettings(http)
    if (!settingsGate.isCurrent(requestId) || !isFeedbackActive()) return
    const autoCheck = data.auto_check_update
    const autoUpdate = autoCheck && data.online_update_supported ? data.auto_update : false
    Object.assign(settingsForm, {
      auto_check_update: autoCheck,
      auto_update: autoUpdate,
      update_check_cron: data.update_check_cron || UPDATE_DEFAULT_CHECK_CRON,
    })
    settingsMeta.value = {
      online_update_supported: data.online_update_supported,
      is_prerelease_current: data.is_prerelease_current,
      auto_update_eligible: data.auto_update_eligible,
    }
    settingsLoaded.value = true
    markSaved()
    if (settingsForm.auto_check_update) {
      await loadCronTimes()
    }
  } catch (error: unknown) {
    if (!settingsGate.isCurrent(requestId) || !isFeedbackActive()) return
    resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载更新设置失败',
      publicMessages: updateSettingsErrorMessages,
    })
    if (parsed.shouldNotify && !settingsLoaded.value) {
      console.error('加载更新设置失败', parsed.diagnostics)
      settingsLoadError.value = {
        title: '加载更新设置失败',
        type: 'error',
        description: parsed.message,
      }
      expandUpdateSettings()
    }
  } finally {
    if (isFeedbackMounted()) {
      settingsLoading.value = false
    }
  }
}

const saveUpdateSettingsConfig = async () => {
  if (!settingsLoaded.value || settingsLoading.value || settingsSaving.value) return
  const trimmedCron = settingsForm.update_check_cron.trim()
  if (settingsForm.auto_check_update && !trimmedCron) {
    notifyFeedback({
      title: '保存更新设置失败',
      type: 'error',
      description: '检测时间 Cron 表达式不能为空',
    })
    return
  }

  const payload: UpdateSettingsPayload = settingsForm.auto_check_update
    ? {
        auto_check_update: true,
        auto_update: settingsMeta.value.online_update_supported ? settingsForm.auto_update : false,
        update_check_cron: trimmedCron,
      }
    : {
        auto_check_update: false,
        auto_update: false,
      }

  settingsSaving.value = true
  closeFeedback()
  try {
    const result = await saveUpdateSettings(http, payload)
    if (!isFeedbackActive()) return
    const { settings } = result
    const nextSnapshot = cloneSettingsValue<UpdateSettingsFormState>({
      auto_check_update: settings.auto_check_update,
      auto_update: settings.auto_update,
      update_check_cron: settings.update_check_cron || UPDATE_DEFAULT_CHECK_CRON,
    })
    Object.assign(settingsForm, nextSnapshot)
    settingsMeta.value = {
      online_update_supported: settings.online_update_supported,
      is_prerelease_current: settings.is_prerelease_current,
      auto_update_eligible: settings.auto_update_eligible,
    }
    markSaved(nextSnapshot)
    notifyFeedback(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        warningTitle: '设置已保存，尚未完全生效',
        fallbackMessage: '更新设置保存成功',
      }),
    )
    if (settingsForm.auto_check_update) {
      await loadCronTimes()
    }
    await loadUpdateStatus()
  } catch (error: unknown) {
    if (!isFeedbackActive()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存更新设置失败',
      publicMessages: updateSettingsErrorMessages,
    })
    if (parsed.shouldNotify) {
      console.error('保存更新设置失败', parsed.diagnostics)
      notifyFeedback({
        title: '保存更新设置失败',
        type: 'error',
        description: parsed.message,
      })
    }
  } finally {
    if (isFeedbackMounted()) {
      settingsSaving.value = false
    }
  }
}

const checkIsFnOS = async (): Promise<boolean> => {
  const requestId = fnosGate.next()
  try {
    isFnOSLoading.value = true
    const fnos = await fetchIsFnOS(http)
    if (!fnosGate.isCurrent(requestId) || !isMounted) return true
    isFnOS.value = fnos
    return fnos
  } catch (error) {
    if (!fnosGate.isCurrent(requestId) || !isMounted) return true
    const failure = parseHttpError(error, {
      fallbackMessage: '检查飞牛环境失败',
      publicMessages: updatePublicMessages,
    })
    if (failure.shouldNotify) console.error('检查飞牛环境失败', failure.diagnostics)
    isFnOS.value = false
    return false
  } finally {
    if (fnosGate.isCurrent(requestId) && isMounted) {
      isFnOSLoading.value = false
      isFnOSChecked.value = true
    }
  }
}

const loadUpdateChannel = async () => {
  const requestId = channelGate.next()
  channelLoading.value = true
  try {
    const status = await fetchUpdateChannel(http)
    if (!channelGate.isCurrent(requestId) || !isMounted) return
    updateChannelStatus.value = status
  } catch (error) {
    if (!channelGate.isCurrent(requestId) || !isMounted) return
    const failure = parseHttpError(error, {
      fallbackMessage: '获取更新通道状态失败',
      publicMessages: updatePublicMessages,
    })
    if (failure.shouldNotify) console.error('获取更新通道状态失败', failure.diagnostics)
  } finally {
    if (channelGate.isCurrent(requestId) && isMounted) {
      channelLoading.value = false
    }
  }
}

const handleCheckUpdates = async () => {
  await loadUpdateList(true)
  await Promise.all([loadUpdateChannel(), loadUpdateStatus()])
}

let refreshedChannelForCurrentDownload = false
watch(
  () => [updateProgress.value.status, updateProgress.value.downloaded] as const,
  ([status, downloaded]) => {
    if (status === 'downloading') {
      if (!refreshedChannelForCurrentDownload && downloaded > 0) {
        refreshedChannelForCurrentDownload = true
        void loadUpdateChannel()
      }
      return
    }
    if (refreshedChannelForCurrentDownload) {
      refreshedChannelForCurrentDownload = false
    } else if (status === 'install' || status === 'completed') {
      void loadUpdateChannel()
    }
  },
)

const goToNetworkSettings = () => {
  if (router) {
    void router.push('/settings/operations#network')
  }
}

onMounted(() => {
  void checkIsFnOS().then((fnos) => {
    if (!isMounted || fnos) return
    void initializeUpdateState()
    void loadUpdateChannel()
    void loadUpdateStatus()
    void loadUpdateSettings()
  })
})

watch(
  [isFnOSChecked, isFnOS, updateList],
  ([checked, fnos, updates]) => {
    if (!checked || fnos || updates.length === 0 || markdownRenderer.value) {
      return
    }
    void loadMarkdownRenderer()
      .then((renderer) => {
        if (isMounted) markdownRenderer.value = renderer
      })
      .catch(() => {})
  },
  { immediate: true },
)

const renderedMarkdownCache = new Map<string, string>()
const renderMarkdown = (content: string): string => {
  const renderer = markdownRenderer.value
  if (!renderer) return ''
  const source = content || ''
  const cached = renderedMarkdownCache.get(source)
  if (cached !== undefined) return cached
  const rendered = renderer.render(source)
  renderedMarkdownCache.set(source, rendered)
  return rendered
}

const formatVersionBuildTime = (): string => {
  if (!versionInfo.value) {
    return '-'
  }

  return formatMaybeUnixDateTime(versionInfo.value.build_time || versionInfo.value.date)
}

const formatUpdatePublishedAt = (update: { published_at?: number; date?: string }): string => {
  return formatMaybeUnixDateTime(update.published_at || update.date)
}
</script>

<template>
  <div class="update-page">
    <PageHeader />

    <section
      v-if="isFnOSChecked && !isFnOS"
      class="qms-card update-channel-banner"
      role="region"
      aria-label="当前下载通道"
    >
      <div class="update-channel-main">
        <div class="update-channel-head">
          <el-icon class="update-channel-icon" aria-hidden="true"><Connection /></el-icon>
          <span class="update-channel-title">当前下载通道</span>
          <el-tag
            v-if="updateChannelStatus"
            :type="channelTagType"
            size="small"
            effect="light"
            round
          >
            {{ updateChannelStatus.label }}
          </el-tag>
          <el-tag v-else-if="channelLoading" type="info" size="small" effect="light" round>
            检测中…
          </el-tag>
          <el-tag v-else type="info" size="small" effect="light" round>GitHub</el-tag>
          <code v-if="updateChannelStatus?.mirror_url" class="update-channel-mirror qms-mono">
            {{ updateChannelStatus.mirror_url }}
          </code>
        </div>
        <p class="update-channel-desc">{{ channelModeHint }}</p>
      </div>
      <div class="update-channel-actions">
        <el-button size="small" :icon="Setting" @click="goToNetworkSettings">
          前往网络代理调整
        </el-button>
      </div>
    </section>

    <div class="current-version-section" v-loading="versionLoading">
      <section class="qms-card section-card current-version-card">
        <div v-if="versionInfo" class="current-version-hero">
          <div class="current-version-identity">
            <div class="version-info">
              <div class="version-heading-row">
                <span class="version-kicker">当前版本</span>
                <el-tag v-if="isPrereleaseCurrent" type="warning" size="small" effect="light">
                  测试版
                </el-tag>
                <el-tag
                  v-if="isFnOSChecked && !isFnOS && latestAvailableUpdate"
                  type="success"
                  size="small"
                  effect="light"
                >
                  <span class="qms-tabular">发现新版本 {{ latestAvailableUpdate.version }}</span>
                </el-tag>
                <el-tag
                  v-else-if="isFnOSChecked && !isFnOS && hasCurrentAsLatest"
                  type="info"
                  size="small"
                  effect="light"
                >
                  已是最新版本
                </el-tag>
              </div>
              <div class="version-number qms-mono">{{ versionInfo.version }}</div>
              <div class="version-meta-row qms-tabular">
                <span class="version-date">编译时间：{{ formatVersionBuildTime() }}</span>
                <span
                  v-if="isFnOSChecked && !isFnOS && updateStatus?.checked_at"
                  class="version-date"
                >
                  上次检查：{{ formatMaybeUnixDateTime(updateStatus.checked_at) }}
                </span>
              </div>
            </div>
          </div>
          <div v-if="isFnOSChecked && !isFnOS" class="current-version-actions">
            <el-button :icon="Refresh" :loading="updateLoading" @click="handleCheckUpdates">
              检查更新
            </el-button>
          </div>
        </div>
        <div v-else-if="!versionLoading" class="empty-state">
          <el-empty description="无法获取版本信息" :image-size="40" />
        </div>
        <div v-else class="loading-placeholder" aria-hidden="true" />
      </section>
    </div>

    <div class="update-section" v-if="isFnOSChecked && !isFnOS">
      <section class="qms-card section-card" v-loading="isFnOSLoading || updateLoading">
        <div class="section-header">
          <div class="section-header-left">
            <el-icon class="section-icon" aria-hidden="true"><Promotion /></el-icon>
            <h2 class="section-header-title">可用版本</h2>
          </div>
        </div>

        <div v-if="updateList.length > 0" class="update-list">
          <el-collapse v-model="activeNames" class="update-collapse">
            <el-collapse-item
              v-for="update in updateList"
              :key="update.version"
              :name="`update-${update.version}`"
            >
              <template #title>
                <div class="update-title-row">
                  <div class="update-version">
                    <span class="version-number qms-mono">{{ update.version }}</span>
                    <span class="version-date qms-tabular">{{
                      formatUpdatePublishedAt(update)
                    }}</span>
                  </div>
                  <div class="update-tags">
                    <el-tag v-if="update.latest" type="success" size="small" effect="light"
                      >最新</el-tag
                    >
                    <el-tag v-if="update.current" type="primary" size="small" effect="light"
                      >当前</el-tag
                    >
                  </div>
                </div>
              </template>
              <div class="update-detail">
                <div v-if="!update.current" class="update-actions">
                  <el-button
                    type="primary"
                    size="small"
                    :disabled="isUpdating"
                    @click="updateToVersion(update.version)"
                  >
                    在线更新
                  </el-button>
                  <el-button type="default" size="small" @click="handleDownloadClick(update)">
                    手动下载
                  </el-button>
                </div>

                <div
                  v-if="isUpdating && update.version === updatingVersion"
                  class="update-progress"
                  role="status"
                  aria-live="polite"
                >
                  <el-progress
                    :percentage="updateProgress.progress"
                    :stroke-width="8"
                    :show-text="false"
                    aria-label="更新包下载进度"
                  />
                  <div class="progress-info qms-tabular">
                    <span
                      >{{ formatFileSize(updateProgress.downloaded) }} /
                      {{ formatFileSize(updateProgress.total_size) }}</span
                    >
                    <span>{{
                      updateProgress.status === 'downloading'
                        ? '下载中'
                        : updateProgress.status === 'install'
                          ? '安装中'
                          : ''
                    }}</span>
                  </div>
                  <el-button
                    v-if="updateProgress.status === 'downloading' && !startingUpdate"
                    type="danger"
                    size="small"
                    :loading="cancelling"
                    :disabled="cancelling"
                    @click="cancelUpdate"
                  >
                    取消下载
                  </el-button>
                </div>

                <!-- eslint-disable-next-line vue/no-v-html -->
                <div class="update-note qms-prose" v-html="renderMarkdown(update.note)"></div>
              </div>
            </el-collapse-item>
          </el-collapse>
        </div>

        <div v-else-if="!isFnOSLoading && !updateLoading" class="empty-state">
          <el-empty description="暂无可用版本信息" :image-size="80">
            <el-button :icon="Refresh" @click="handleCheckUpdates">重新检查</el-button>
          </el-empty>
        </div>
        <div v-else class="loading-placeholder loading-placeholder--list" aria-hidden="true" />
      </section>
    </div>

    <div class="update-section fnos-tip" v-else-if="isFnOSChecked && isFnOS">
      <section class="qms-card section-card">
        <div class="section-header">
          <div class="section-header-left">
            <el-icon class="section-icon" aria-hidden="true"><InfoFilled /></el-icon>
            <h2 class="section-header-title">飞牛环境更新方式</h2>
          </div>
        </div>
        <div class="fnos-content">
          <p>请在飞牛应用中心更新 QMediaSync。手动安装的版本，请按发布说明下载对应的 FPK 更新</p>
        </div>
      </section>
    </div>

    <div v-if="isFnOSChecked && !isFnOS" class="update-settings-section">
      <section class="qms-card update-settings-card">
        <el-collapse v-model="settingsExpandedPanels" class="update-settings-collapse">
          <el-collapse-item name="update-settings">
            <template #title>
              <div class="update-settings-title">
                <span class="update-settings-title__lead">
                  <el-icon class="section-icon" aria-hidden="true"><Setting /></el-icon>
                  <h2 class="update-settings-title__main">更新设置</h2>
                </span>
                <span class="update-settings-title__sub qms-tabular">
                  {{ updateSettingsSummary }}
                </span>
              </div>
            </template>

            <div class="update-settings-body">
              <p class="update-settings-note">
                配置后台自动检查正式版与无人值守自动升级策略，保存后即时生效
              </p>

              <el-form
                :model="settingsForm"
                :disabled="settingsLoading || settingsSaving"
                hide-required-asterisk
                scroll-to-error
                class="update-settings-form"
                @submit.prevent="saveUpdateSettingsConfig"
              >
                <SettingRow
                  label="自动检查更新"
                  prop="auto_check_update"
                  description="开启后按设定时间检查 GitHub 最新正式版并在侧栏显示「新」提示；关闭后仍支持手动检查更新"
                >
                  <el-switch v-model="settingsForm.auto_check_update" aria-label="自动检查更新" />
                </SettingRow>

                <SettingRow
                  label="检测时间"
                  prop="update_check_cron"
                  layout="stacked"
                  required
                  :error="cronError"
                  description="按服务端时区触发后台检查；默认每天凌晨 5 点，位于自动备份与数据库维护之后"
                  class="update-cron-field"
                >
                  <CronPreviewInput
                    v-model="settingsForm.update_check_cron"
                    :disabled="!settingsForm.auto_check_update"
                    placeholder="输入 5 段 Cron 表达式，如：0 5 * * *"
                    :times="cronTimes"
                    :times-loading="cronTimesLoading"
                    :examples="updateCronExamples"
                  />
                </SettingRow>

                <SettingRow
                  label="自动更新"
                  prop="auto_update"
                  :description="autoUpdateDescription"
                >
                  <el-switch
                    v-model="settingsForm.auto_update"
                    :disabled="
                      !settingsForm.auto_check_update || !settingsMeta.online_update_supported
                    "
                    aria-label="自动更新"
                  />
                </SettingRow>

                <ResponsiveActionBar :is-mobile="isMobile" embedded>
                  <template #actions>
                    <el-button
                      type="primary"
                      native-type="submit"
                      size="large"
                      :icon="Check"
                      :loading="settingsSaving"
                      :disabled="!settingsLoaded || settingsLoading"
                      @click.prevent="saveUpdateSettingsConfig"
                    >
                      保存更新设置
                    </el-button>
                    <el-button
                      v-if="!settingsLoaded"
                      size="large"
                      :loading="settingsLoading"
                      @click="loadUpdateSettings"
                    >
                      重试加载
                    </el-button>
                  </template>
                </ResponsiveActionBar>
              </el-form>

              <SettingsFeedbackAlert
                :status="settingsLoadError"
                class="qms-settings-save-status update-settings-feedback"
                @close="settingsLoadError = null"
              />
            </div>
          </el-collapse-item>
        </el-collapse>
      </section>

      <SettingsDirtyBar
        :dirty="isDirty"
        :saving="settingsSaving"
        :save-disabled="!settingsLoaded || settingsLoading"
        save-label="保存更新设置"
        @save="saveUpdateSettingsConfig"
        @discard="discardSettingsChanges"
      />
    </div>

    <!-- 更新完成弹窗 -->
    <el-dialog
      v-model="showUpdateCompleteDialog"
      title="正在安装更新"
      class="update-complete-dialog"
      width="var(--qms-dialog-width-md)"
      :close-on-click-modal="false"
      :close-on-press-escape="false"
      :show-close="false"
      :destroy-on-close="true"
    >
      <div class="dialog-content">
        <el-icon>
          <CircleCheck />
        </el-icon>
        <h3>安装包已下载，正在更新中</h3>
        <p class="qms-tabular">
          系统将在 <strong>{{ countdown }}</strong> 秒后自动刷新页面
        </p>
        <div class="dialog-tips">
          <p>
            提示：刷新页面后，新版本将生效。如未生效，请手动刷新或手动下载最新版本；Docker
            部署请更新镜像
          </p>
        </div>
      </div>
      <template #footer>
        <div class="dialog-footer">
          <el-button type="primary" @click="manuallyRefresh"> 立即刷新 </el-button>
        </div>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.update-page {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 20px;
  padding: 0;
}

.update-page :deep(.qms-page-header) {
  margin-bottom: 0;
}

.section-card {
  padding: 20px;
}

.update-channel-banner {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px 16px;
  padding: 14px 18px;
}

.update-channel-main {
  flex: 1 1 260px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.update-channel-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.update-channel-icon {
  font-size: 16px;
  color: var(--qms-brand);
}

.update-channel-title {
  font-size: var(--qms-font-size-sub, 13.5px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.update-channel-mirror {
  padding: 2px 8px;
  border-radius: var(--qms-radius-xs, 4px);
  background: var(--qms-code-bg, var(--el-fill-color-light));
  color: var(--qms-text-regular);
  font-size: var(--qms-font-size-micro, 12px);
  word-break: break-all;
}

.update-channel-desc {
  margin: 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary);
  line-height: 1.5;
}

.update-channel-actions {
  flex-shrink: 0;
}

.current-version-hero {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 16px;
}

.current-version-identity {
  display: flex;
  align-items: center;
  gap: 16px;
  min-width: 0;
}

.current-version-actions {
  flex-shrink: 0;
}

.version-info {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.version-heading-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.version-kicker {
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  color: var(--qms-text-secondary);
}

.version-info .version-number {
  font-size: 22px;
  font-weight: 700;
  letter-spacing: -0.02em;
  color: var(--qms-text-primary);
  line-height: 1.25;
}

.version-info .version-date {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
}

.version-meta-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 16px;
}

.update-settings-card {
  padding: 0;
  overflow: visible;
}

.update-settings-collapse {
  border: none;
}

.update-settings-collapse :deep(.el-collapse-item__header) {
  height: auto;
  min-height: 56px;
  padding: 12px 20px;
  line-height: 1.45;
  background: transparent;
  border-bottom: none;
  color: var(--qms-text-primary);
}

.update-settings-collapse :deep(.el-collapse-item__wrap) {
  border-bottom: none;
  background: transparent;
}

.update-settings-collapse :deep(.el-collapse-item__content) {
  padding: 0;
}

.update-settings-title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 4px 12px;
  width: 100%;
  min-width: 0;
  padding-right: 12px;
}

.update-settings-title__lead {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.update-settings-title__main {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.update-settings-title__sub {
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 400;
  color: var(--qms-text-secondary);
}

.update-settings-body {
  border-top: 1px solid var(--qms-hairline);
}

.update-settings-note {
  margin: 0;
  padding: 12px 20px 4px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  line-height: 1.55;
}

.update-settings-form {
  margin: 0;
}

.update-settings-feedback {
  margin: 0 20px 16px;
}

.update-cron-field :deep(.qms-cron-preview) {
  width: 100%;
}

.section-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  margin-bottom: 16px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--qms-hairline);
}

.section-header-left {
  display: flex;
  min-width: 0;
  align-items: center;
  gap: 8px;
}

.section-header-title {
  margin: 0;
  font-size: inherit;
  font-weight: inherit;
  line-height: inherit;
  color: inherit;
}

.section-icon {
  font-size: 17px;
  color: var(--qms-brand);
}

.update-collapse {
  border: none;
}

.update-collapse :deep(.el-collapse-item) {
  margin-bottom: 10px;
}

.update-collapse :deep(.el-collapse-item:last-child) {
  margin-bottom: 0;
}

.update-collapse :deep(.el-collapse-item__header) {
  background: var(--qms-bg-grouped);
  border-radius: var(--qms-radius-inner);
  padding: 10px 16px;
  border: 1px solid var(--qms-border-subtle);
  height: auto;
  min-height: 52px;
  color: var(--qms-text-primary);
}

.update-collapse :deep(.el-collapse-item__wrap) {
  border: none;
  background: transparent;
}

.update-collapse :deep(.el-collapse-item__content) {
  padding: 0;
}

.update-title-row {
  display: flex;
  min-width: 0;
  justify-content: space-between;
  align-items: center;
  gap: 12px;
  width: 100%;
  padding-right: 8px;
}

.update-version {
  display: flex;
  min-width: 0;
  flex: 1 1 auto;
  align-items: center;
  gap: 12px;
}

.update-version .version-number {
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.update-version .version-date {
  overflow-wrap: anywhere;
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary);
}

.update-tags {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 6px;
}

.update-detail {
  padding: 14px 4px 6px;
}

.update-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  padding-bottom: 12px;
  margin-bottom: 12px;
  border-bottom: 1px solid var(--qms-hairline);
}

.update-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.update-note {
  padding: 0;
}

.update-note :deep(img) {
  max-width: 100%;
  height: auto;
}

.update-progress {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px 14px;
  padding: 10px 14px;
  margin-bottom: 12px;
  border-radius: var(--qms-radius-control);
  background: var(--qms-bg-grouped);
}

.update-progress .el-progress {
  flex: 1 1 160px;
  min-width: 0;
}

.progress-info {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  min-width: 120px;
}

.empty-state {
  padding: 36px 20px;
  text-align: center;
}

.loading-placeholder {
  min-height: 92px;
}

.loading-placeholder--list {
  min-height: 160px;
}

:deep(.update-complete-dialog.el-dialog),
:deep(.update-complete-dialog .el-dialog) {
  border-radius: var(--qms-radius-card);
}

.dialog-content {
  text-align: center;
  padding: 24px 16px;
}

.dialog-content .el-icon {
  font-size: 48px;
  color: var(--qms-success);
  margin-bottom: 16px;
}

.dialog-content h3 {
  font-size: var(--qms-font-size-page-title, 18px);
  font-weight: 600;
  margin: 0 0 10px 0;
  color: var(--qms-text-primary);
}

.dialog-content p {
  font-size: var(--qms-font-size-body, 14px);
  color: var(--qms-text-regular);
  margin: 0 0 14px 0;
}

.dialog-tips {
  padding: 12px 14px;
  background: var(--qms-brand-soft);
  border: 1px solid var(--qms-brand-border);
  border-radius: var(--qms-radius-control);
}

.dialog-tips p {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
  margin: 0;
}

.dialog-footer {
  display: flex;
  justify-content: center;
  padding: 12px 16px;
  border-top: 1px solid var(--qms-hairline);
}

.fnos-content {
  padding: 12px 4px;
}

.fnos-content p {
  font-size: var(--qms-font-size-body, 14px);
  color: var(--qms-text-regular);
  margin: 0;
  line-height: 1.65;
}

@media (max-width: 768px) {
  .section-card {
    padding: 16px;
  }

  .version-info .version-number {
    font-size: 18px;
  }

  .section-header {
    align-items: flex-start;
    flex-direction: column;
  }

  .update-title-row {
    align-items: center;
    gap: 8px;
  }

  .update-collapse :deep(.el-collapse-item__header) {
    height: auto;
    min-height: 42px;
    padding: 8px 12px;
    line-height: 1.4;
  }

  .update-settings-collapse :deep(.el-collapse-item__header) {
    padding: 12px 16px;
  }

  .update-settings-note {
    padding: 12px 16px 4px;
  }

  .update-settings-feedback {
    margin: 0 16px 14px;
  }

  .update-version {
    min-width: 0;
    flex-wrap: wrap;
    row-gap: 2px;
  }

  .update-actions {
    flex-wrap: wrap;
  }

  .update-progress {
    gap: 10px 12px;
  }

  .update-progress .el-progress {
    flex: 1 0 100%;
  }

  .progress-info {
    flex: 1 1 auto;
    min-width: 0;
  }

  .dialog-content {
    padding: 20px 12px;
  }

  .dialog-footer {
    padding: 10px 12px;
  }
}
</style>
