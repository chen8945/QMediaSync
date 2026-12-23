<template>
  <el-config-provider :locale="zhCn">
    <SafeThemeBanner />

    <!-- 登录页面 -->
    <div v-if="route.name === 'login'" class="login-layout">
      <router-view />
    </div>

    <!-- 主应用布局 -->
    <div v-else class="common-layout qms-shell">
      <el-container>
        <AppSidebar
          ref="sidebarRef"
          :is-mobile="isMobile"
          :is-menu-open="isMenuOpen"
          :is-dark="isDark"
          :theme-panel-open="themePanelOpen"
          :username="authStore.user?.username || ''"
          :logging-out="authStore.isLoggingOut"
          :has-update="hasUpdateBadge"
          @toggle-menu="toggleMenu"
          @close-menu="closeMenu"
          @toggle-theme-panel="handleToggleThemePanel"
          @close-theme-panel="closeThemePanel(false)"
          @open-runtime-log="handleOpenRuntimeLog"
          @logout="handleLogout"
        />

        <!-- 主内容区 -->
        <div class="qms-main-shell">
          <AppMobileHeader
            v-if="isMobile"
            ref="mobileHeaderRef"
            :inert="isMobile && isMenuOpen"
            :title="currentPageTitle"
            :username="authStore.user?.username || ''"
            :is-menu-open="isMenuOpen"
            :logging-out="authStore.isLoggingOut"
            @toggle-menu="toggleMenu"
            @open-theme-panel="handleOpenThemePanel"
            @open-runtime-log="handleOpenRuntimeLog"
            @logout="handleLogout"
          />
          <el-main
            class="main-content qms-main"
            :data-qms-page="String(route.name || '')"
            :inert="isMobile && isMenuOpen"
          >
            <div class="qms-main-inner">
              <RealtimeStatusBanner />
              <DirectoryOperations />
              <router-view v-slot="{ Component, route: routeView }">
                <ComponentErrorBoundary
                  ref="errorBoundaryRef"
                  :reset-key="routeView.fullPath"
                  @home="handleErrorGoHome"
                >
                  <Transition name="qms-page" @leave="handleRouteLeave">
                    <keep-alive :include="cachedComponentNames" :max="isMobile ? 2 : 3">
                      <component
                        :is="Component"
                        :key="getRouteViewKey(routeView.name, routeView.path)"
                      />
                    </keep-alive>
                  </Transition>
                </ComponentErrorBoundary>
              </router-view>
            </div>
          </el-main>
        </div>
      </el-container>
    </div>

    <ThemeQuickPanel
      v-if="themePanelMounted && route.name !== 'login'"
      :open="themePanelOpen"
      :is-mobile="isMobile"
      :anchor-el="themePanelAnchor"
      @close="closeThemePanel"
    />
    <GlobalBackupProgressDialog v-if="backupDialogActive" />
    <GlobalRuntimeLogDialog v-if="runtimeLogDialogMounted && canUseGlobalShortcuts" />
    <QuickJumpPalette v-if="quickJumpMounted" :open="quickJumpOpen" @close="closeQuickJump" />
  </el-config-provider>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, ref, useTemplateRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import ComponentErrorBoundary from '@/components/common/ComponentErrorBoundary.vue'
import AppMobileHeader from '@/components/shell/AppMobileHeader.vue'
import AppSidebar from '@/components/shell/AppSidebar.vue'
import DirectoryOperations from '@/components/shell/DirectoryOperations.vue'
import RealtimeStatusBanner from '@/components/shell/RealtimeStatusBanner.vue'
import SafeThemeBanner from '@/components/shell/SafeThemeBanner.vue'
import { useAppearance } from '@/composables/useAppearance'
import { backupDialogActive } from '@/composables/useBackupDialogSignal'
import { useDeviceType } from '@/composables/useDeviceType'
import { useGlobalTaskActivity } from '@/composables/useGlobalTaskActivity'
import { provideMobileHeaderTarget } from '@/composables/useMobileHeaderTarget'
import { useQuickJumpShortcut } from '@/composables/useQuickJumpShortcut'
import { provideQuickJumpTrigger } from '@/composables/useQuickJumpTrigger'
import {
  closeRuntimeLogDialog,
  openRuntimeLogDialog,
  restoreRuntimeLogReturnFocus,
  runtimeLogDialogMounted,
  runtimeLogDialogOpen,
} from '@/composables/useRuntimeLogDialog'
import { useTaskResultToasts } from '@/composables/useTaskResultToasts'
import { useUpdateBadge } from '@/composables/useUpdateBadge'
import { http } from '@/http/client'
import { useAuthStore } from '@/stores/auth'
import { setAppearanceRoute } from '@/theme/appearance'
import { isAuthIsolatedRoute } from '@/utils/documentTitle'
import { showOperationResult } from '@/utils/operationFeedback'
import { useSettingFocusOnRoute } from '@/utils/settingFocus'

const GlobalBackupProgressDialog = defineAsyncComponent(
  () => import('@/components/backup/GlobalBackupProgressDialog.vue'),
)
const GlobalRuntimeLogDialog = defineAsyncComponent(
  () => import('@/components/shell/GlobalRuntimeLogDialog.vue'),
)
const ThemeQuickPanel = defineAsyncComponent(() => import('@/components/shell/ThemeQuickPanel.vue'))
const QuickJumpPalette = defineAsyncComponent(
  () => import('@/components/shell/QuickJumpPalette.vue'),
)

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const { isMobile } = useDeviceType()
const { isDark } = useAppearance()
provideMobileHeaderTarget()
const isMenuOpen = ref(false)
const themePanelMounted = ref(false)
const themePanelOpen = ref(false)
const themePanelAnchor = ref<HTMLElement | null>(null)
const quickJumpMounted = ref(false)
const quickJumpOpen = ref(false)
const sidebarRef = useTemplateRef<InstanceType<typeof AppSidebar>>('sidebarRef')
const mobileHeaderRef = useTemplateRef<InstanceType<typeof AppMobileHeader>>('mobileHeaderRef')
const errorBoundaryRef =
  useTemplateRef<InstanceType<typeof ComponentErrorBoundary>>('errorBoundaryRef')

const canUseGlobalShortcuts = computed(
  () => authStore.isAuthenticated && !isAuthIsolatedRoute(route.name),
)

const closeThemePanel = (restoreFocus = false) => {
  const anchor = themePanelAnchor.value
  themePanelOpen.value = false
  if (restoreFocus && anchor && anchor.isConnected && !anchor.closest('[inert]')) {
    anchor.focus({ preventScroll: true })
  }
}

const handleOpenThemePanel = (triggerEl: HTMLElement | null) => {
  const effectiveAnchor =
    isMobile.value && triggerEl && sidebarRef.value?.containsElement?.(triggerEl)
      ? (mobileHeaderRef.value?.getMenuToggleElement?.() ?? null)
      : triggerEl
  themePanelAnchor.value = effectiveAnchor
  themePanelMounted.value = true
  themePanelOpen.value = true
}

const handleToggleThemePanel = (triggerEl: HTMLElement | null) => {
  if (themePanelOpen.value) {
    closeThemePanel(false)
    return
  }
  handleOpenThemePanel(triggerEl)
}

const openQuickJump = () => {
  if (!canUseGlobalShortcuts.value) return
  if (themePanelOpen.value) {
    closeThemePanel(true)
  }
  if (runtimeLogDialogOpen.value) {
    restoreRuntimeLogReturnFocus()
    closeRuntimeLogDialog({ restoreFocus: false })
  }
  sidebarRef.value?.closeLogoutIfOpen?.()
  quickJumpMounted.value = true
  quickJumpOpen.value = true
}

const handleOpenRuntimeLog = (triggerEl?: HTMLElement | null) => {
  if (!canUseGlobalShortcuts.value) return
  closeThemePanel(false)
  sidebarRef.value?.closeLogoutIfOpen?.()
  const fallbackTarget =
    triggerEl === null && isMobile.value
      ? (mobileHeaderRef.value?.getMenuToggleElement?.() ?? null)
      : triggerEl
  openRuntimeLogDialog(fallbackTarget)
}

provideQuickJumpTrigger(openQuickJump, canUseGlobalShortcuts)
useSettingFocusOnRoute()
useGlobalTaskActivity()
useTaskResultToasts()
const { hasUpdateBadge } = useUpdateBadge()
useQuickJumpShortcut({
  enabled: canUseGlobalShortcuts,
  onTrigger: () => {
    if (quickJumpOpen.value) {
      quickJumpOpen.value = false
      return
    }
    openQuickJump()
  },
})

const closeQuickJump = () => {
  quickJumpOpen.value = false
}

watch(canUseGlobalShortcuts, (enabled) => {
  if (!enabled) {
    quickJumpOpen.value = false
    themePanelOpen.value = false
    closeRuntimeLogDialog({ restoreFocus: false })
  }
})

watch(runtimeLogDialogOpen, (isOpen) => {
  if (isOpen) {
    themePanelOpen.value = false
  }
})

watch(
  () => route.name,
  (name) => {
    setAppearanceRoute(name)
  },
  { immediate: true },
)

watch(
  () => route.fullPath,
  () => {
    isMenuOpen.value = false
    themePanelOpen.value = false
  },
)

watch(isMobile, () => {
  isMenuOpen.value = false
})

watch([isMobile, isMenuOpen], async ([mobile, open], [prevMobile, prevOpen]) => {
  if (mobile && open && !prevOpen) {
    await nextTick()
    if (isMobile.value && isMenuOpen.value) {
      sidebarRef.value?.focusNavigation?.()
    }
    return
  }

  if (mobile && prevMobile && prevOpen && !open) {
    const activeElement = typeof document !== 'undefined' ? document.activeElement : null
    const shouldRestore =
      !activeElement ||
      activeElement === document.body ||
      activeElement === document.documentElement ||
      Boolean(sidebarRef.value?.containsElement?.(activeElement))
    if (!shouldRestore) return

    await nextTick()
    if (isMobile.value && !isMenuOpen.value) {
      mobileHeaderRef.value?.focusMenuToggle?.()
    }
  }
})

// KeepAlive include 匹配组件名，不匹配路由名
const cachedComponentNames = [
  'AppUploadQueue',
  'AppDownloadQueue',
  'AppSyncRecords',
  'AppScrapeRecords',
  'AppFileManager',
]

const cachedRouteNames = new Set([
  'upload-queue',
  'download-queue',
  'sync-records',
  'scrape-records',
  'file-manager',
])

const stableTabbedRouteNames = new Set([
  'settings-account-security',
  'settings-media-library',
  'settings-operations',
  'settings-scrape',
])

const getRouteViewKey = (routeName: unknown, routePath: string) => {
  if (
    typeof routeName === 'string' &&
    (stableTabbedRouteNames.has(routeName) || cachedRouteNames.has(routeName))
  ) {
    return routeName
  }
  return routePath
}

const currentPageTitle = computed(() =>
  typeof route.meta.title === 'string' && route.meta.title.trim() ? route.meta.title : '仪表盘',
)

const toggleMenu = () => {
  isMenuOpen.value = !isMenuOpen.value
}

const closeMenu = () => {
  isMenuOpen.value = false
}

const handleRouteLeave = (_el: Element, done: () => void) => {
  done()
}

const handleErrorGoHome = async () => {
  if (route.path === '/') {
    errorBoundaryRef.value?.reset()
    return
  }
  await router.push('/')
}

const handleLogout = async () => {
  if (authStore.isLoggingOut) return
  isMenuOpen.value = false
  const result = await authStore.logoutWithServer(http)
  if (authStore.isAuthenticated) return
  showOperationResult(result ?? { message: '', warnings: [] }, '已退出登录')
  router.replace('/login')
}
</script>

<style>
#app {
  display: flex;
  flex-direction: column;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  height: 100vh;
  height: 100dvh;
  overflow: hidden;
}

.common-layout,
.login-layout {
  flex: 1;
  min-height: 0;
}

.login-layout {
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-gutter: stable;
  -webkit-overflow-scrolling: touch;
  background-color: var(--qms-bg-canvas, var(--el-bg-color-page));
}

.el-container {
  height: 100%;
  position: relative;
}

.qms-main-shell {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  height: 100%;
  overflow: hidden;
}

.main-content {
  flex: 1 1 auto;
  min-height: 0;
  padding: 24px 28px;
  background-color: var(--qms-bg-canvas, var(--el-bg-color-page));
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-gutter: stable;
}

.qms-main-inner {
  width: 100%;
  max-width: var(--qms-page-max-width, 1440px);
  margin: 0 auto;
  min-height: 100%;
}

@media (max-width: 768px) {
  .main-content {
    padding: 12px max(12px, env(safe-area-inset-right, 0px))
      calc(12px + env(safe-area-inset-bottom, 0px)) max(12px, env(safe-area-inset-left, 0px));
    margin-left: 0 !important;
    width: 100% !important;
  }
}

@media (min-width: 769px) and (max-width: 1024px) {
  .main-content {
    padding: 18px;
  }
}

@media (max-width: 480px) {
  .main-content {
    padding: 10px max(10px, env(safe-area-inset-right, 0px))
      calc(10px + env(safe-area-inset-bottom, 0px)) max(10px, env(safe-area-inset-left, 0px));
  }
}

/* 滚动条样式统一，普通主内容容器使用 6px；日志容器在自身样式中覆盖为 8px。 */
html {
  scrollbar-width: thin;
  scrollbar-color: var(--qms-border-default, var(--el-border-color)) transparent;
}

::-webkit-scrollbar {
  width: 6px;
}

::-webkit-scrollbar-track {
  background: transparent;
}

::-webkit-scrollbar-thumb {
  background: var(--qms-border-default, var(--el-border-color));
  border-radius: 3px;
}

::-webkit-scrollbar-thumb:hover {
  background: var(--qms-border-strong, var(--el-border-color-darker));
}
</style>
