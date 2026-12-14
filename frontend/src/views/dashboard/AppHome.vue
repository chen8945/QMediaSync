<script setup lang="ts">
import { computed, defineAsyncComponent, inject, reactive, ref, useTemplateRef } from 'vue'
import { routerKey } from 'vue-router'
import { DataAnalysis, Document, InfoFilled } from '@element-plus/icons-vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ActionRequiredCard from '@/components/dashboard/ActionRequiredCard.vue'
import AnnouncementCard from '@/components/dashboard/AnnouncementCard.vue'
import BusinessOverviewCard from '@/components/dashboard/BusinessOverviewCard.vue'
import OnboardingCard from '@/components/dashboard/OnboardingCard.vue'
import QueueStatsCard from '@/components/dashboard/QueueStatsCard.vue'
import RecentActivitiesCard from '@/components/dashboard/RecentActivitiesCard.vue'
import VersionManager from '@/components/dashboard/VersionManager.vue'
import { useDashboardSummary } from '@/composables/useDashboardSummary'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { realtimeConnectionState } from '@/composables/useRealtimeEvents'

const HourlyStatsChart = defineAsyncComponent(
  () => import('@/components/dashboard/HourlyStatsChart.vue'),
)
const AppLogViewer = defineAsyncComponent(() => import('@/components/log/AppLogViewer.vue'))

const HOME_TIPS_STORAGE_KEY = 'qms:home-tips:v1'

interface HomeTipsPrefs {
  collapsed: boolean
  dismissed: boolean
}

const loadHomeTipsPrefs = (): HomeTipsPrefs => {
  try {
    const raw = window.localStorage.getItem(HOME_TIPS_STORAGE_KEY)
    if (!raw) return { collapsed: false, dismissed: false }
    const parsed = JSON.parse(raw) as Partial<HomeTipsPrefs> | null
    return {
      collapsed: parsed?.collapsed === true,
      dismissed: parsed?.dismissed === true,
    }
  } catch {
    return { collapsed: false, dismissed: false }
  }
}

const saveHomeTipsPrefs = (prefs: HomeTipsPrefs) => {
  try {
    window.localStorage.setItem(
      HOME_TIPS_STORAGE_KEY,
      JSON.stringify({ collapsed: prefs.collapsed, dismissed: prefs.dismissed }),
    )
  } catch {
    // 浏览器隐私模式或禁用存储时静默降级为内存态。
  }
}

const router = inject(routerKey, null)
const { mobileHeaderTarget } = useMobileHeaderAction()
const { summary, summaryLoading, summaryLoaded, summaryError, loadSummary } = useDashboardSummary()

const showLogDialog = ref(false)
const logViewerRef = useTemplateRef<{ disconnect?: () => void }>('logViewerRef')
const manual115Expanded = ref(false)
const tipsPrefs = reactive<HomeTipsPrefs>(loadHomeTipsPrefs())

const showOnboarding = computed(() =>
  Boolean(summary.value?.onboarding.available && !summary.value.onboarding.all_done),
)

const hasNo115Account = computed(() => {
  const accounts = summary.value?.accounts
  if (!accounts || !accounts.available) return false
  return !((accounts.by_source_type?.['115'] ?? 0) > 0)
})

const show115Monitor = computed(() => {
  if (manual115Expanded.value) return true
  if (summaryLoaded.value) return !hasNo115Account.value
  return summaryError.value
})

const navigateTo = (path: string) => {
  if (!path) return
  void router?.push(path)
}

const toggleTipsCollapsed = () => {
  tipsPrefs.collapsed = !tipsPrefs.collapsed
  saveHomeTipsPrefs(tipsPrefs)
}

const dismissTips = () => {
  tipsPrefs.dismissed = true
  saveHomeTipsPrefs(tipsPrefs)
}

const restoreTips = () => {
  tipsPrefs.dismissed = false
  tipsPrefs.collapsed = false
  saveHomeTipsPrefs(tipsPrefs)
}

const handleLogDialogClose = () => {
  logViewerRef.value?.disconnect?.()
}
</script>

<template>
  <div class="home-container">
    <PageHeader class="home-page-header">
      <template v-if="!mobileHeaderTarget" #actions>
        <div class="home-header__actions">
          <el-button
            type="primary"
            class="home-log-button"
            :icon="Document"
            @click="showLogDialog = true"
          >
            运行日志
          </el-button>
        </div>
      </template>
    </PageHeader>

    <Teleport v-if="mobileHeaderTarget" :to="mobileHeaderTarget">
      <button
        type="button"
        class="qms-mobile-header-action"
        aria-label="运行日志"
        @click="showLogDialog = true"
      >
        <el-icon :size="14" aria-hidden="true">
          <Document />
        </el-icon>
        <span>日志</span>
      </button>
    </Teleport>

    <AnnouncementCard />

    <OnboardingCard
      v-if="showOnboarding"
      :onboarding="summary?.onboarding ?? null"
      @navigate="navigateTo"
    />

    <ActionRequiredCard
      :summary="summary"
      :loading="summaryLoading"
      :realtime-state="realtimeConnectionState"
      @navigate="navigateTo"
      @refresh="loadSummary()"
    />

    <BusinessOverviewCard :summary="summary" :loading="summaryLoading" @navigate="navigateTo" />

    <RecentActivitiesCard
      :activities="summary?.recent_activities ?? null"
      :loading="summaryLoading"
      @navigate="navigateTo"
    />

    <section
      v-if="hasNo115Account && !manual115Expanded"
      class="qms-card-sm v115-collapsed-notice"
      aria-label="115 接口监控"
    >
      <div class="v115-collapsed-main">
        <span class="v115-collapsed-icon" aria-hidden="true">
          <el-icon><DataAnalysis /></el-icon>
        </span>
        <span class="v115-collapsed-text">
          未检测到 115 网盘账号，已折叠 115 接口监控与趋势图
        </span>
      </div>
      <el-button link type="primary" size="small" @click="manual115Expanded = true">
        展开查看
      </el-button>
    </section>

    <div v-else-if="show115Monitor" class="bento-grid-host">
      <div v-if="hasNo115Account && manual115Expanded" class="v115-expanded-bar">
        <span class="v115-expanded-note">当前未绑定 115 账号（手动展开）</span>
        <el-button link type="primary" size="small" @click="manual115Expanded = false">
          收起 115 监控
        </el-button>
      </div>
      <div class="bento-grid">
        <QueueStatsCard />
        <HourlyStatsChart class="bento-chart-card" />
      </div>
    </div>

    <VersionManager />

    <section
      v-if="!tipsPrefs.dismissed"
      class="qms-card qms-usage-tips notice-card"
      :class="{ 'is-collapsed': tipsPrefs.collapsed }"
      aria-label="使用提示"
    >
      <div class="notice-card-header">
        <div class="notice-card-heading">
          <span class="notice-header-icon" aria-hidden="true">
            <el-icon><InfoFilled /></el-icon>
          </span>
          <h2 class="notice-card-title">使用提示</h2>
        </div>
        <div class="notice-card-actions">
          <el-button link size="small" @click="toggleTipsCollapsed">
            {{ tipsPrefs.collapsed ? '展开' : '收起' }}
          </el-button>
          <el-button link size="small" @click="dismissTips">不再显示</el-button>
        </div>
      </div>
      <div v-if="!tipsPrefs.collapsed" class="qms-grouped-list notice-list">
        <div class="qms-grouped-row notice-item notice-important">
          <span class="notice-number">1</span>
          <span>115 开放平台有频率限制，高频扫描可能触发限流，请按需开启定时任务。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">2</span>
          <span>播放、下载与媒体提取等操作的总并发建议控制在 5 以内。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">3</span>
          <span>建议将神医助手线程数设置为 1 或 2。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">4</span>
          <span>刮削整理与 STRM 同步互不干扰，可在同步目录中按需关联触发。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">5</span>
          <span>
            遇到问题请在
            <a
              href="https://github.com/chen8945/QMediaSync"
              target="_blank"
              rel="noopener noreferrer"
              >GitHub</a
            >
            提交 Issue。
          </span>
        </div>
      </div>
    </section>

    <div v-else class="home-tips-restore">
      <el-button link size="small" @click="restoreTips">重新显示使用提示</el-button>
    </div>

    <!-- 日志查看弹窗 -->
    <el-dialog
      v-model="showLogDialog"
      title="运行日志"
      class="log-dialog"
      :fullscreen="true"
      :close-on-click-modal="true"
      :close-on-press-escape="true"
      :show-close="true"
      :destroy-on-close="true"
      @close="handleLogDialogClose"
    >
      <div class="log-dialog-content">
        <AppLogViewer
          v-if="showLogDialog"
          ref="logViewerRef"
          log-path="app.log"
          :is-real-time="true"
          fullscreen
        />
      </div>
    </el-dialog>
  </div>
</template>

<style scoped>
.home-container {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 20px;
  padding: 0;
}

.home-page-header {
  margin-bottom: 0;
}

.home-header__actions {
  display: flex;
  align-items: center;
  flex: 0 0 auto;
  gap: 10px;
}

.home-log-button {
  min-width: 108px;
  font-weight: 500;
}

.v115-collapsed-notice {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 18px;
}

.v115-collapsed-main {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.v115-collapsed-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 15px;
  flex-shrink: 0;
}

.v115-collapsed-text {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.v115-expanded-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 10px;
  padding: 0 4px;
}

.v115-expanded-note {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.bento-grid-host {
  container-type: inline-size;
  container-name: home-bento;
  width: 100%;
}

.bento-grid {
  display: grid;
  grid-template-columns: minmax(290px, 340px) minmax(0, 1fr);
  gap: 20px;
  align-items: stretch;
}

.bento-chart-card {
  height: 100%;
}

.notice-card {
  padding: 20px;
}

.notice-card.is-collapsed {
  padding: 14px 20px;
}

.notice-card-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 14px;
}

.notice-card.is-collapsed .notice-card-header {
  margin-bottom: 0;
}

.notice-card-heading {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.notice-card-actions {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.notice-card-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.notice-header-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 16px;
  flex-shrink: 0;
}

.notice-card-title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.notice-list {
  display: flex;
  flex-direction: column;
}

.notice-item {
  justify-content: flex-start;
  align-items: flex-start;
  gap: 10px;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-regular, var(--el-text-color-regular));
  line-height: 1.55;
}

.notice-item.notice-important {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
  font-weight: 500;
}

.notice-number {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  box-sizing: border-box;
  width: 20px;
  height: 20px;
  padding: 0;
  margin-top: 1px;
  background: var(--qms-bg-surface, var(--el-bg-color));
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  border-radius: 50%;
  font-family: var(--qms-font-sans);
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1;
  font-weight: 600;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  flex-shrink: 0;
}

.notice-item.notice-important .notice-number {
  background: var(--qms-danger, var(--el-color-danger));
  border-color: transparent;
  color: var(--qms-on-danger, var(--el-color-white));
}

.notice-item a {
  color: var(--qms-brand, var(--el-color-primary));
  text-decoration: none;
  font-weight: 500;
}

.notice-item a:hover {
  text-decoration: underline;
}

.home-tips-restore {
  display: flex;
  justify-content: center;
  padding: 4px 0;
}

.log-dialog-content {
  flex: 1 1 auto;
  min-height: 0;
  width: 100%;
  display: flex;
  flex-direction: column;
}

:global(.el-dialog.is-fullscreen.log-dialog) {
  display: flex;
  flex-direction: column;
  height: 100vh;
  height: 100dvh;
  max-height: 100dvh;
  padding: 0;
  overflow: hidden;
  border: 0;
  border-radius: 0;
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__header) {
  flex: 0 0 auto;
  padding: 12px 20px;
  margin: 0;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 12px 16px 16px;
  overflow: hidden;
}

/* 按内容区实际宽度而非视口宽度折叠双列布局，确保侧栏折叠时充分利用可用空间。 */
@container home-bento (max-width: 720px) {
  .bento-grid {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 768px) {
  .home-container {
    gap: 14px;
  }

  .bento-grid {
    gap: 14px;
  }

  .v115-collapsed-notice {
    padding: 12px 14px;
    flex-wrap: wrap;
  }

  .notice-card {
    padding: 16px;
  }

  .notice-card.is-collapsed {
    padding: 12px 16px;
  }

  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
    padding: 8px 10px 10px;
  }
}
</style>
