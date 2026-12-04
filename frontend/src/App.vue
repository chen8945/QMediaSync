<template>
  <!-- 安全模式逃生条（?safe_theme=1）：使用高优先级内联样式，确保极端场景下依然可读可点 -->
  <div
    v-if="safeModeActive"
    role="region"
    aria-label="外观安全模式"
    style="
      background: #fffbeb;
      color: #92400e;
      border-bottom: 1px solid #fcd34d;
      padding: 10px 18px;
      font-size: 13px;
      line-height: 1.4;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      flex-wrap: wrap;
      position: relative;
      z-index: 9999;
      flex: 0 0 auto;
    "
  >
    <span style="color: #92400e; font-weight: 500">
      安全模式（?safe_theme=1）：已跳过自定义 CSS，可一键清空或退出安全模式。
    </span>
    <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap">
      <button
        type="button"
        style="
          background: #b45309;
          color: #ffffff;
          border: 0;
          border-radius: 8px;
          padding: 5px 12px;
          font-size: 12px;
          font-weight: 500;
          cursor: pointer;
        "
        @click="clearCustomCssAndExitSafeMode"
      >
        清空并恢复
      </button>
      <button
        type="button"
        style="
          background: #ffffff;
          color: #92400e;
          border: 1px solid #f59e0b;
          border-radius: 8px;
          padding: 5px 12px;
          font-size: 12px;
          font-weight: 500;
          cursor: pointer;
        "
        @click="exitSafeMode"
      >
        退出安全模式
      </button>
    </div>
  </div>

  <!-- 登录页面 -->
  <div v-if="route.name === 'login'" class="login-layout">
    <router-view />
  </div>

  <!-- 主应用布局 -->
  <div v-else class="common-layout qms-shell">
    <el-container>
      <AppSidebar
        :is-mobile="isMobile"
        :is-menu-open="isMenuOpen"
        :is-dark="isDark"
        :username="authStore.user?.username || ''"
        @toggle-menu="toggleMenu"
        @close-menu="closeMenu"
        @toggle-dark="toggleDark"
        @logout="handleLogout"
      />

      <!-- 主内容区 -->
      <el-main class="main-content qms-main" :data-qms-page="String(route.name || '')">
        <AppMobileHeader
          v-if="isMobile"
          :title="currentPageTitle"
          :username="authStore.user?.username || ''"
          :is-menu-open="isMenuOpen"
          @toggle-menu="toggleMenu"
          @logout="handleLogout"
        />
        <RealtimeStatusBanner />
        <DirectoryOperations />
        <router-view v-slot="{ Component, route: routeView }">
          <keep-alive :include="cachedComponentNames" :max="isMobile ? 2 : 3">
            <component :is="Component" :key="getRouteViewKey(routeView.name, routeView.fullPath)" />
          </keep-alive>
        </router-view>
      </el-main>
    </el-container>
  </div>

  <GlobalBackupProgressDialog v-if="backupDialogActive" />
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import AppMobileHeader from '@/components/shell/AppMobileHeader.vue'
import AppSidebar from '@/components/shell/AppSidebar.vue'
import DirectoryOperations from '@/components/shell/DirectoryOperations.vue'
import RealtimeStatusBanner from '@/components/shell/RealtimeStatusBanner.vue'
import { useAppearance } from '@/composables/useAppearance'
import { backupDialogActive } from '@/composables/useBackupDialogSignal'
import { useDeviceType } from '@/composables/useDeviceType'
import { http } from '@/http/client'
import { useAuthStore } from '@/stores/auth'
import { setAppearanceRoute } from '@/theme/appearance'

const GlobalBackupProgressDialog = defineAsyncComponent(
  () => import('@/components/backup/GlobalBackupProgressDialog.vue'),
)

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const { isMobile } = useDeviceType()
const { isDark, safeModeActive, toggleDark, clearCustomCssAndExitSafeMode, exitSafeMode } =
  useAppearance()
const isMenuOpen = ref(false)

watch(
  () => route.name,
  (name) => {
    setAppearanceRoute(name)
  },
  { immediate: true },
)

watch(isMobile, (nextIsMobile) => {
  if (!nextIsMobile) {
    isMenuOpen.value = false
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

const getRouteViewKey = (routeName: unknown, fullPath: string) => {
  if (
    typeof routeName === 'string' &&
    (routeName === 'settings-media-library' || cachedRouteNames.has(routeName))
  ) {
    return routeName
  }
  return fullPath
}

const currentPageTitle = computed(() =>
  typeof route.meta.title === 'string' && route.meta.title.trim() ? route.meta.title : '首页',
)

const toggleMenu = () => {
  isMenuOpen.value = !isMenuOpen.value
}

const closeMenu = () => {
  isMenuOpen.value = false
}

const handleLogout = async () => {
  try {
    const [{ ElMessageBox }] = await Promise.all([
      import('element-plus/es/components/message-box/index'),
      // @ts-expect-error Element Plus style/css 副作用入口无 .d.ts 声明
      import('element-plus/es/components/message-box/style/css'),
    ])
    await ElMessageBox.confirm('确定要退出登录吗？', '提示', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      type: 'warning',
    })

    const result = await authStore.logoutWithServer(http)
    const message = result?.message?.trim() || '已退出登录'
    if (result?.warnings.length) ElMessage.warning([message, ...result.warnings].join('；'))
    else ElMessage.success(message)
    router.replace('/login')
  } catch {
    // 用户取消
  }
}
</script>

<style>
#app {
  display: flex;
  flex-direction: column;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  height: 100vh;
  overflow: hidden;
}

.common-layout,
.login-layout {
  flex: 1;
  min-height: 0;
}

.el-container {
  height: 100%;
  position: relative;
}

.main-content {
  padding: 24px 28px;
  background-color: var(--qms-bg-canvas, #f5f5f7);
  overflow-y: auto;
}

@media (max-width: 768px) {
  .main-content {
    padding: 12px;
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
    padding: 10px;
  }
}

/* 滚动条样式统一，普通主内容容器使用 6px；日志容器在自身样式中覆盖为 8px。 */
html {
  scrollbar-width: thin;
  scrollbar-color: var(--qms-border-default, #c1c1c1) transparent;
}

::-webkit-scrollbar {
  width: 6px;
}

::-webkit-scrollbar-track {
  background: transparent;
}

::-webkit-scrollbar-thumb {
  background: var(--qms-border-default, #c1c1c1);
  border-radius: 3px;
}

::-webkit-scrollbar-thumb:hover {
  background: var(--qms-border-strong, #a1a1a1);
}
</style>
