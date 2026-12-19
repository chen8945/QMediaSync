<script setup lang="ts">
import {
  computed,
  defineAsyncComponent,
  defineComponent,
  h,
  inject,
  nextTick,
  onBeforeUnmount,
  onDeactivated,
  reactive,
  ref,
  useTemplateRef,
} from 'vue'
import { routerKey } from 'vue-router'
import {
  ArrowDown,
  ArrowUp,
  Check,
  DataAnalysis,
  Document,
  Hide,
  InfoFilled,
  Operation,
  Rank,
} from '@element-plus/icons-vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ActionRequiredCard from '@/components/dashboard/ActionRequiredCard.vue'
import AnnouncementCard from '@/components/dashboard/AnnouncementCard.vue'
import BusinessOverviewCard from '@/components/dashboard/BusinessOverviewCard.vue'
import DashboardCard from '@/components/dashboard/DashboardCard.vue'
import OnboardingCard from '@/components/dashboard/OnboardingCard.vue'
import QueueStatsCard from '@/components/dashboard/QueueStatsCard.vue'
import RecentActivitiesCard from '@/components/dashboard/RecentActivitiesCard.vue'
import UpcomingSchedulesCard from '@/components/dashboard/UpcomingSchedulesCard.vue'
import VersionManager from '@/components/dashboard/VersionManager.vue'
import { useDashboardSummary } from '@/composables/useDashboardSummary'
import { useHomeBentoLayout } from '@/composables/useHomeBentoLayout'
import { useHomeCardDrag } from '@/composables/useHomeCardDrag'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { realtimeConnectionState } from '@/composables/useRealtimeEvents'
import {
  computeRequiredSummarySections,
  getHomeCardSpan,
  getVisibleHomeCardIds,
  HOME_CARD_META,
  HOME_CARD_SPAN_LABELS,
  isDefaultHomeLayout,
  loadHomeLayoutPrefs,
  resetHomeLayoutPrefs,
  saveHomeLayoutPrefs,
  type HomeCardId,
  type HomeCardSpan,
  type HomeLayoutPrefs,
} from '@/utils/homeLayoutPrefs'

// 异步加载趋势图 chunk 期间渲染零依赖等高占位，避免注释节点被 Bento 误判为空槽位导致前序卡片瞬态换列。
const HourlyStatsChartPlaceholder = defineComponent({
  name: 'HourlyStatsChartPlaceholder',
  setup() {
    return () =>
      h(
        DashboardCard,
        {
          class: 'v115-chart-async-placeholder',
          title: '24 小时请求趋势',
          ariaLabel: '请求趋势',
          iconTone: 'teal',
          loading: true,
        },
        {
          skeleton: () => h('div', { class: 'v115-chart-async-skeleton', 'aria-hidden': 'true' }),
        },
      )
  },
})

const HourlyStatsChart = defineAsyncComponent({
  loader: () => import('@/components/dashboard/HourlyStatsChart.vue'),
  loadingComponent: HourlyStatsChartPlaceholder,
  delay: 0,
})
const AppLogViewer = defineAsyncComponent(() => import('@/components/log/AppLogViewer.vue'))
// 仅在进入自定义布局编辑态时按需加载编辑条，正常浏览零开销。
const HomeLayoutEditorBar = defineAsyncComponent(
  () => import('@/components/dashboard/HomeLayoutEditorBar.vue'),
)

const router = inject(routerKey, null)
const { mobileHeaderTarget } = useMobileHeaderAction()

const layout = reactive<HomeLayoutPrefs>(loadHomeLayoutPrefs())
const isEditingLayout = ref(false)
const showLogDialog = ref(false)
const logViewerRef = useTemplateRef<{ disconnect?: () => void }>('logViewerRef')
const cardsHostRef = useTemplateRef<HTMLDivElement>('cardsHostRef')
const manual115Expanded = ref(false)

const visibleCardIds = computed<HomeCardId[]>(() => getVisibleHomeCardIds(layout))
const isDefaultLayout = computed(() => isDefaultHomeLayout(layout))
const requiredSummarySections = computed(() =>
  computeRequiredSummarySections(visibleCardIds.value, layout.onboardingMode),
)

const { summary, summaryLoading, summaryRefreshing, summaryLoaded, summaryError, loadSummary } =
  useDashboardSummary(requiredSummarySections)

const hasNo115Account = computed(() => {
  const accounts = summary.value?.accounts
  if (!accounts || !accounts.available) return false
  return !((accounts.by_source_type?.['115'] ?? 0) > 0)
})

const show115Monitor = computed(() => {
  if (manual115Expanded.value) return true
  if (summary.value?.accounts.available) return !hasNo115Account.value
  if (summaryLoading.value || summaryRefreshing.value) return false
  return summaryLoaded.value || summaryError.value
})

const firstVisible115CardId = computed<HomeCardId | null>(
  () => visibleCardIds.value.find((id) => id === 'v115-monitor' || id === 'v115-chart') ?? null,
)

const is115Collapsed = computed(() => hasNo115Account.value && !manual115Expanded.value)

const getEffectiveCardSpan = (cardId: HomeCardId): HomeCardSpan => {
  if (is115Collapsed.value && !isEditingLayout.value && firstVisible115CardId.value === cardId) {
    return 12
  }
  return getHomeCardSpan(layout, cardId)
}

const visibleCardSpecs = computed(() =>
  visibleCardIds.value.map((id) => ({ id, span: getEffectiveCardSpan(id) })),
)

const { isBentoActive, emptySlots, setInnerElement, getSlotBentoStyle, measureAll } =
  useHomeBentoLayout(cardsHostRef, () => visibleCardSpecs.value)

const persistLayout = () => {
  const saved = saveHomeLayoutPrefs({
    order: [...layout.order],
    hidden: [...layout.hidden],
    spans: { ...layout.spans },
    onboardingMode: layout.onboardingMode,
  })
  layout.order = saved.order
  layout.hidden = saved.hidden
  layout.spans = saved.spans
  layout.onboardingMode = saved.onboardingMode
}

const handleReorder = (nextOrder: HomeCardId[]) => {
  layout.order = nextOrder
  persistLayout()
}

const toggleCardVisibility = (cardId: HomeCardId) => {
  const hiddenIndex = layout.hidden.indexOf(cardId)
  if (hiddenIndex >= 0) {
    layout.hidden.splice(hiddenIndex, 1)
  } else {
    layout.hidden.push(cardId)
  }
  persistLayout()
}

const setCardSpan = (cardId: HomeCardId, span: HomeCardSpan) => {
  if (span === HOME_CARD_META[cardId].defaultSpan) {
    delete layout.spans[cardId]
  } else {
    layout.spans[cardId] = span
  }
  persistLayout()
  void nextTick(() => {
    measureAll()
  })
}

const handleResetLayout = () => {
  const defaults = resetHomeLayoutPrefs(layout.onboardingMode)
  layout.order = defaults.order
  layout.hidden = defaults.hidden
  layout.spans = defaults.spans
  layout.onboardingMode = defaults.onboardingMode
  void nextTick(() => {
    measureAll()
  })
}

const toggleEditLayout = () => {
  isEditingLayout.value = !isEditingLayout.value
}

const { draggingId, setCardElement, onHandlePointerDown, moveCard } = useHomeCardDrag({
  isEditing: isEditingLayout,
  getFullOrder: () => layout.order,
  getVisibleIds: () => visibleCardIds.value,
  onReorder: handleReorder,
})

const showOnboarding = computed(() => {
  if (layout.onboardingMode === 'dismissed') return false
  if (!requiredSummarySections.value.includes('onboarding')) return false
  if (!summary.value?.onboarding.available) return false
  if (layout.onboardingMode === 'shown') return true
  return !summary.value.onboarding.all_done
})

const onboardingActive = computed(() => {
  if (layout.onboardingMode === 'dismissed') return false
  if (layout.onboardingMode === 'shown') return true
  return showOnboarding.value
})

const dismissOnboarding = () => {
  layout.onboardingMode = 'dismissed'
  persistLayout()
}

const toggleOnboardingVisibility = () => {
  layout.onboardingMode = onboardingActive.value ? 'dismissed' : 'shown'
  persistLayout()
}

const overviewSummary = computed(() => {
  const data = summary.value
  if (data && !data.sync.available && summaryRefreshing.value) {
    return null
  }
  return data
})

const overviewLoading = computed(
  () => summaryLoading.value || (summaryRefreshing.value && !summary.value?.sync.available),
)

const recentActivitiesData = computed(() => {
  const data = summary.value?.recent_activities ?? null
  if (data && !data.available && summaryRefreshing.value) {
    return null
  }
  return data
})

const recentActivitiesLoading = computed(
  () =>
    summaryLoading.value ||
    (summaryRefreshing.value && !summary.value?.recent_activities.available),
)

const upcomingSchedulesData = computed(() => {
  const data = summary.value?.upcoming_tasks ?? null
  if (data && !data.available && summaryRefreshing.value) {
    return null
  }
  return data
})

const upcomingSchedulesLoading = computed(
  () =>
    summaryLoading.value || (summaryRefreshing.value && !summary.value?.upcoming_tasks?.available),
)

const navigateTo = (path: string) => {
  if (!path) return
  void router?.push(path)
}

const handleLogDialogClose = () => {
  logViewerRef.value?.disconnect?.()
}

onDeactivated(() => {
  isEditingLayout.value = false
})

onBeforeUnmount(() => {
  isEditingLayout.value = false
})
</script>

<template>
  <div class="home-container">
    <PageHeader class="home-page-header">
      <template v-if="!mobileHeaderTarget" #actions>
        <div class="home-header__actions">
          <el-button
            :type="isEditingLayout ? 'primary' : 'default'"
            class="home-layout-button"
            :icon="isEditingLayout ? Check : Operation"
            @click="toggleEditLayout"
          >
            {{ isEditingLayout ? '完成布局' : '自定义布局' }}
          </el-button>
          <el-button
            type="primary"
            plain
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
        class="qms-mobile-header-action qms-mobile-header-action--icon-only"
        :class="{ 'is-active': isEditingLayout }"
        :aria-label="isEditingLayout ? '完成布局' : '自定义布局'"
        :aria-pressed="isEditingLayout"
        data-testid="mobile-home-layout-btn"
        @click="toggleEditLayout"
      >
        <el-icon :size="15" aria-hidden="true">
          <Check v-if="isEditingLayout" />
          <Operation v-else />
        </el-icon>
      </button>
      <button
        type="button"
        class="qms-mobile-header-action qms-mobile-header-action--icon-only"
        aria-label="运行日志"
        data-testid="mobile-home-log-btn"
        @click="showLogDialog = true"
      >
        <el-icon :size="15" aria-hidden="true">
          <Document />
        </el-icon>
      </button>
    </Teleport>

    <HomeLayoutEditorBar
      v-if="isEditingLayout"
      :hidden="layout.hidden"
      :onboarding-active="onboardingActive"
      :is-default="isDefaultLayout"
      @toggle-card="toggleCardVisibility"
      @toggle-onboarding="toggleOnboardingVisibility"
      @reset="handleResetLayout"
      @done="isEditingLayout = false"
    />

    <OnboardingCard
      v-if="showOnboarding"
      :onboarding="summary?.onboarding ?? null"
      :force-show="layout.onboardingMode === 'shown'"
      @navigate="navigateTo"
      @dismiss="dismissOnboarding"
    />

    <div v-if="visibleCardIds.length === 0" class="qms-card-sm home-empty-layout">
      <span class="home-empty-layout-text">当前已隐藏全部首页模块</span>
      <div class="home-empty-layout-actions">
        <el-button
          v-if="!isEditingLayout"
          size="small"
          :icon="Operation"
          @click="isEditingLayout = true"
        >
          自定义布局
        </el-button>
        <el-button size="small" type="primary" plain @click="handleResetLayout">
          恢复默认
        </el-button>
      </div>
    </div>

    <div v-else ref="cardsHostRef" class="home-cards-host">
      <div
        class="home-cards-flow"
        :class="{
          'is-editing': isEditingLayout,
          'is-bento-packed': isBentoActive,
        }"
      >
        <div
          v-for="(cardId, index) in visibleCardIds"
          :key="cardId"
          :ref="isEditingLayout ? (el) => setCardElement(cardId, el) : undefined"
          class="home-card-slot"
          :data-home-card-id="cardId"
          :class="[
            `is-span-${getEffectiveCardSpan(cardId)}`,
            {
              'is-editing': isEditingLayout,
              'is-dragging': isEditingLayout && draggingId === cardId,
              'is-empty-slot': !isEditingLayout && Boolean(emptySlots[cardId]),
            },
          ]"
          :style="getSlotBentoStyle(cardId)"
        >
          <div
            :ref="(el) => setInnerElement(cardId, el)"
            class="home-card-inner"
            :class="{
              'is-editing': isEditingLayout,
              'is-dragging': isEditingLayout && draggingId === cardId,
            }"
          >
            <div v-if="isEditingLayout" class="home-card-chrome">
              <div class="home-card-chrome-left">
                <button
                  type="button"
                  class="home-drag-handle"
                  :aria-label="`拖动排序：${HOME_CARD_META[cardId].label}`"
                  @pointerdown="onHandlePointerDown(cardId, $event)"
                >
                  <el-icon aria-hidden="true"><Rank /></el-icon>
                </button>
                <span class="home-card-chrome-title">{{ HOME_CARD_META[cardId].label }}</span>
                <span v-if="HOME_CARD_META[cardId].editHint" class="home-card-chrome-hint">
                  {{ HOME_CARD_META[cardId].editHint }}
                </span>
              </div>
              <div class="home-card-chrome-actions">
                <div
                  v-if="HOME_CARD_META[cardId].allowedSpans.length > 1"
                  class="home-span-switcher"
                  role="group"
                  :aria-label="`${HOME_CARD_META[cardId].label} 宽度`"
                >
                  <button
                    v-for="spanOption in HOME_CARD_META[cardId].allowedSpans"
                    :key="spanOption"
                    type="button"
                    class="home-span-option"
                    :class="{ 'is-active': getHomeCardSpan(layout, cardId) === spanOption }"
                    :aria-pressed="getHomeCardSpan(layout, cardId) === spanOption"
                    @click="setCardSpan(cardId, spanOption)"
                  >
                    {{ HOME_CARD_SPAN_LABELS[spanOption] }}
                  </button>
                </div>
                <el-button
                  size="small"
                  text
                  :icon="ArrowUp"
                  :disabled="index === 0"
                  :aria-label="`上移 ${HOME_CARD_META[cardId].label}`"
                  @click="moveCard(cardId, -1)"
                />
                <el-button
                  size="small"
                  text
                  :icon="ArrowDown"
                  :disabled="index === visibleCardIds.length - 1"
                  :aria-label="`下移 ${HOME_CARD_META[cardId].label}`"
                  @click="moveCard(cardId, 1)"
                />
                <el-button
                  size="small"
                  text
                  type="danger"
                  :icon="Hide"
                  :aria-label="`隐藏 ${HOME_CARD_META[cardId].label}`"
                  @click="toggleCardVisibility(cardId)"
                >
                  隐藏
                </el-button>
              </div>
            </div>

            <AnnouncementCard v-if="cardId === 'announcement'" />

            <ActionRequiredCard
              v-else-if="cardId === 'action-required'"
              :summary="summary"
              :loading="summaryLoading"
              :realtime-state="realtimeConnectionState"
              :editing="isEditingLayout"
              @navigate="navigateTo"
              @refresh="loadSummary()"
            />

            <BusinessOverviewCard
              v-else-if="cardId === 'business-overview'"
              :summary="overviewSummary"
              :loading="overviewLoading"
              @navigate="navigateTo"
            />

            <template v-else-if="cardId === 'v115-monitor'">
              <section
                v-if="is115Collapsed && firstVisible115CardId === 'v115-monitor'"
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
              <section
                v-else-if="is115Collapsed && isEditingLayout"
                class="qms-card-sm v115-collapsed-notice"
                aria-label="115 接口监控"
              >
                <span class="v115-collapsed-text">未绑定 115 账号（已折叠）</span>
              </section>
              <template v-else-if="show115Monitor">
                <div
                  v-if="
                    hasNo115Account && manual115Expanded && firstVisible115CardId === 'v115-monitor'
                  "
                  class="v115-expanded-bar"
                >
                  <span class="v115-expanded-note">当前未绑定 115 账号（手动展开）</span>
                  <el-button link type="primary" size="small" @click="manual115Expanded = false">
                    收起 115 监控
                  </el-button>
                </div>
                <QueueStatsCard />
              </template>
            </template>

            <template v-else-if="cardId === 'v115-chart'">
              <section
                v-if="is115Collapsed && firstVisible115CardId === 'v115-chart'"
                class="qms-card-sm v115-collapsed-notice"
                aria-label="115 请求趋势"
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
              <section
                v-else-if="is115Collapsed && isEditingLayout"
                class="qms-card-sm v115-collapsed-notice"
                aria-label="115 请求趋势"
              >
                <span class="v115-collapsed-text">未绑定 115 账号（已折叠）</span>
              </section>
              <template v-else-if="show115Monitor">
                <div
                  v-if="
                    hasNo115Account && manual115Expanded && firstVisible115CardId === 'v115-chart'
                  "
                  class="v115-expanded-bar"
                >
                  <span class="v115-expanded-note">当前未绑定 115 账号（手动展开）</span>
                  <el-button link type="primary" size="small" @click="manual115Expanded = false">
                    收起 115 监控
                  </el-button>
                </div>
                <HourlyStatsChart />
              </template>
            </template>

            <UpcomingSchedulesCard
              v-else-if="cardId === 'upcoming-schedules'"
              :schedules="upcomingSchedulesData"
              :loading="upcomingSchedulesLoading"
              @navigate="navigateTo"
            />

            <RecentActivitiesCard
              v-else-if="cardId === 'recent-activities'"
              :activities="recentActivitiesData"
              :loading="recentActivitiesLoading"
              @navigate="navigateTo"
            />

            <VersionManager v-else-if="cardId === 'version'" />

            <DashboardCard
              v-else-if="cardId === 'usage-tips'"
              class="qms-usage-tips"
              title="使用提示"
              :icon="InfoFilled"
            >
              <div class="qms-grouped-list notice-list">
                <div class="qms-grouped-row notice-item notice-important">
                  <span class="notice-number">1</span>
                  <span>115 开放平台有频率限制，高频扫描可能触发限流，请按需开启定时任务</span>
                </div>
                <div class="qms-grouped-row notice-item">
                  <span class="notice-number">2</span>
                  <span>播放、下载与媒体提取等操作的总并发建议控制在 5 以内</span>
                </div>
                <div class="qms-grouped-row notice-item">
                  <span class="notice-number">3</span>
                  <span>建议将神医助手线程数设置为 1 或 2</span>
                </div>
                <div class="qms-grouped-row notice-item">
                  <span class="notice-number">4</span>
                  <span>刮削整理与 STRM 同步互不干扰，可在同步目录中按需关联触发</span>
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
                    提交 Issue
                  </span>
                </div>
              </div>
            </DashboardCard>
          </div>
        </div>
      </div>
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
  gap: 16px;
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

.home-header__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.home-log-button {
  min-width: 108px;
  font-weight: 500;
}

.home-empty-layout {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px 14px;
  padding: 16px 18px;
}

.home-empty-layout-text {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.home-empty-layout-actions {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.home-empty-layout-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.home-cards-host {
  container-type: inline-size;
  container-name: home-flow;
  width: 100%;
}

.home-cards-flow {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 16px;
  width: 100%;
  align-items: start;
}

.home-card-slot {
  min-width: 0;
}

.home-layout-button {
  min-width: 112px;
}

.home-card-slot.is-empty-slot {
  display: none;
}

.home-card-slot.is-dragging {
  position: relative;
  z-index: 4;
  user-select: none;
}

.home-card-inner {
  display: flex;
  flex-direction: column;
  min-width: 0;
  width: 100%;
  transition: transform var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out);
}

.home-card-inner.is-editing {
  gap: 8px;
  padding: 10px;
  border: 1px dashed var(--qms-border-default, var(--el-border-color));
  border-radius: var(--qms-radius-card, 14px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  animation: home-card-enter var(--qms-duration-fast, 160ms) var(--qms-ease-out, ease-out) both;
}

.home-card-inner.is-dragging {
  border-color: var(--qms-brand, var(--el-color-primary));
  background: var(--qms-bg-surface, var(--el-bg-color));
  box-shadow: var(--qms-shadow-pop);
  transform: scale(1.01);
}

@keyframes home-card-enter {
  from {
    opacity: 0;
    transform: scale(0.98);
  }
}

.home-card-chrome {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 8px;
  min-height: 28px;
}

.home-card-chrome-left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.home-drag-handle {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  border-radius: var(--qms-radius-xs, 6px);
  background: var(--qms-bg-surface, var(--el-bg-color));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  cursor: grab;
  user-select: none;
  touch-action: none;
  flex-shrink: 0;
  transition:
    border-color var(--qms-duration-fast) var(--qms-ease-out),
    color var(--qms-duration-fast) var(--qms-ease-out);
}

.home-drag-handle:active {
  cursor: grabbing;
}

@media (hover: hover) {
  .home-drag-handle:hover {
    border-color: var(--qms-brand-border, var(--el-color-primary-light-5));
    color: var(--qms-brand, var(--el-color-primary));
  }
}

.home-card-chrome-title {
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  white-space: nowrap;
}

.home-card-chrome-hint {
  min-width: 0;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.home-card-chrome-actions {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 2px 4px;
  flex: 0 1 auto;
  min-width: 0;
  max-width: 100%;
}

.home-card-chrome-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.home-span-switcher {
  display: none;
  align-items: center;
  padding: 2px;
  margin-right: 4px;
  border-radius: var(--qms-radius-xs, 6px);
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  background: var(--qms-bg-surface, var(--el-bg-color));
  gap: 2px;
}

.home-span-option {
  border: none;
  background: transparent;
  min-height: 26px;
  padding: 2px 7px;
  border-radius: 4px;
  font: inherit;
  font-size: 11px;
  line-height: 1.3;
  white-space: nowrap;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  cursor: pointer;
  user-select: none;
  touch-action: manipulation;
  transition:
    background-color var(--qms-duration-fast) var(--qms-ease-out),
    color var(--qms-duration-fast) var(--qms-ease-out);
}

.home-span-option.is-active {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  font-weight: 600;
}

.home-span-option:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: 1px;
}

.v115-collapsed-notice {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  padding: 11px 18px;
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

.v115-chart-async-placeholder :deep(.v115-chart-async-skeleton) {
  width: 100%;
  height: 216px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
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
  line-height: 1.5;
}

.notice-item.notice-important {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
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
  background: var(--qms-warning, var(--el-color-warning));
  border-color: transparent;
  color: var(--qms-on-warning, var(--el-color-white));
}

.notice-item a {
  color: var(--qms-brand, var(--el-color-primary));
  text-decoration: none;
  font-weight: 500;
}

@media (hover: hover) {
  .notice-item a:hover {
    text-decoration: underline;
  }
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

@container home-flow (min-width: 820px) {
  .home-cards-flow {
    grid-template-columns: repeat(12, minmax(0, 1fr));
    grid-auto-flow: dense;
    align-items: start;
  }

  /* 启用 ResizeObserver 细粒度行跨度回填：相邻列自动向上紧密补位，彻底消除长短腿空白。 */
  .home-cards-flow.is-bento-packed {
    grid-auto-rows: 4px;
    column-gap: 16px;
    row-gap: 0;
    margin-bottom: -16px;
  }

  .home-cards-flow.is-bento-packed .home-card-slot {
    padding-bottom: 16px;
  }

  .home-card-slot.is-span-12 {
    grid-column: span 12;
  }

  .home-card-slot.is-span-8 {
    grid-column: span 8;
  }

  .home-card-slot.is-span-6 {
    grid-column: span 6;
  }

  .home-card-slot.is-span-4 {
    grid-column: span 4;
  }

  .home-span-switcher {
    display: inline-flex;
  }
}

@media (max-width: 768px) {
  .home-container {
    gap: 12px;
  }

  .home-cards-flow {
    gap: 12px;
  }

  .v115-collapsed-notice {
    padding: 10px 16px;
  }

  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
    padding: 8px 10px 10px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .home-card-inner.is-editing {
    animation: none;
  }
}
</style>
