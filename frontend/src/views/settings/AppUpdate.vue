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
import { computed, inject, ref, shallowRef, onMounted, onBeforeUnmount, watch } from 'vue'
import { routerKey } from 'vue-router'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useUpdate } from '@/composables/useUpdate'
import { useVersion } from '@/composables/useVersion'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { formatMaybeUnixDateTime } from '@/utils/timeUtils'
import {
  CircleCheck,
  Connection,
  InfoFilled,
  Promotion,
  Refresh,
  Setting,
} from '@element-plus/icons-vue'
import {
  fetchIsFnOS,
  fetchUpdateChannel,
  updatePublicMessages,
  type UpdateChannelStatus,
} from '@/api/update'
import { parseHttpError } from '@/http/errors'
import { useHttpClient } from '@/http/client'
import PageHeader from '@/components/common/PageHeader.vue'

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

const http = useHttpClient()
const router = inject(routerKey, null)
const fnosGate = useActiveRequestGate()
const channelGate = useActiveRequestGate()

const activeNames = ref<string[]>([])
const hasInitializedActiveNames = ref(false)
const updateChannelStatus = ref<UpdateChannelStatus | null>(null)
const channelLoading = shallowRef(false)

const { versionInfo, versionLoading } = useVersion()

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
  loadUpdateList,
  updateToVersion,
  cancelUpdate,
  handleDownloadClick,
  manuallyRefresh,
} = useUpdate()

const latestAvailableUpdate = computed(() =>
  updateList.value.find((item) => item.latest && !item.current),
)

const hasCurrentAsLatest = computed(() =>
  updateList.value.some((item) => item.latest && item.current),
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
      return '当前通过自定义 GitHub 加速镜像获取版本信息与安装包。'
    case 'proxy':
      return '当前通过系统出站代理访问 GitHub 发布版本。'
    case 'builtin_mirror':
      return '当前通过内置加速通道获取 GitHub 发布版本，可在网络代理中自定义镜像或代理。'
    case 'direct':
      return '当前直连 GitHub 获取发布版本，如访问较慢可在网络代理中配置代理或加速镜像。'
    default:
      return '在线更新仅通过 GitHub 发布渠道获取，可在网络代理中调整出站代理或加速镜像。'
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

const markdownRenderer = shallowRef<MarkdownRenderer | null>(null)
let isMounted = true

onBeforeUnmount(() => {
  isMounted = false
})

const checkIsFnOS = async () => {
  const requestId = fnosGate.next()
  try {
    isFnOSLoading.value = true
    const fnos = await fetchIsFnOS(http)
    if (!fnosGate.isCurrent(requestId) || !isMounted) return
    isFnOS.value = fnos
  } catch (error) {
    if (!fnosGate.isCurrent(requestId) || !isMounted) return
    const failure = parseHttpError(error, {
      fallbackMessage: '检查飞牛环境失败',
      publicMessages: updatePublicMessages,
    })
    if (failure.shouldNotify) console.error('检查飞牛环境失败', failure.diagnostics)
    isFnOS.value = false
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

const handleCheckUpdates = () => {
  void loadUpdateList(true)
  void loadUpdateChannel()
}

const goToNetworkSettings = () => {
  if (router) {
    void router.push('/settings/operations#network')
  }
}

watch(
  () => props.active,
  (active, previous) => {
    if (active && previous === false && !isFnOS.value) {
      void loadUpdateChannel()
    }
  },
)

onMounted(() => {
  void checkIsFnOS()
  void loadUpdateChannel()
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
    <PageHeader v-if="!embedded" />

    <section
      v-if="!isFnOS"
      class="qms-card update-channel-banner"
      role="region"
      aria-label="当前更新通道"
    >
      <div class="update-channel-main">
        <div class="update-channel-head">
          <el-icon class="update-channel-icon"><Connection /></el-icon>
          <span class="update-channel-title">当前更新通道</span>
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
                <el-tag
                  v-if="!isFnOS && latestAvailableUpdate"
                  type="success"
                  size="small"
                  effect="light"
                >
                  发现新版本 {{ latestAvailableUpdate.version }}
                </el-tag>
                <el-tag
                  v-else-if="!isFnOS && hasCurrentAsLatest"
                  type="info"
                  size="small"
                  effect="light"
                >
                  已是最新版本
                </el-tag>
              </div>
              <div class="version-number qms-mono">{{ versionInfo.version }}</div>
              <div class="version-date qms-tabular">编译时间：{{ formatVersionBuildTime() }}</div>
            </div>
          </div>
          <div v-if="!isFnOS" class="current-version-actions">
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

    <div class="update-section" v-if="!isFnOS">
      <section class="qms-card section-card" v-loading="isFnOSLoading || updateLoading">
        <div class="section-header">
          <div class="section-header-left">
            <el-icon class="section-icon"><Promotion /></el-icon>
            <span>可用版本</span>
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
                >
                  <el-progress
                    :percentage="updateProgress.progress"
                    :stroke-width="8"
                    :show-text="false"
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
                    取消
                  </el-button>
                </div>

                <!-- eslint-disable-next-line vue/no-v-html -->
                <div class="update-note qms-prose" v-html="renderMarkdown(update.note)"></div>
              </div>
            </el-collapse-item>
          </el-collapse>
        </div>

        <div v-else-if="!isFnOSLoading && !updateLoading" class="empty-state">
          <el-empty description="暂无版本信息" :image-size="80" />
        </div>
        <div v-else class="loading-placeholder loading-placeholder--list" aria-hidden="true" />
      </section>
    </div>

    <div class="update-section fnos-tip" v-else>
      <section class="qms-card section-card">
        <div class="section-header">
          <div class="section-header-left">
            <el-icon class="section-icon"><InfoFilled /></el-icon>
            <span>提示</span>
          </div>
        </div>
        <div class="fnos-content">
          <p>请在飞牛应用中心更新 QMediaSync。手动安装的版本，请按发布说明下载对应的 FPK 更新。</p>
        </div>
      </section>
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
  border-radius: 6px;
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
  padding: 0 16px;
  border: 1px solid var(--qms-border-subtle);
  height: 52px;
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
