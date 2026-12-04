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
  <div v-if="$route.name === 'login'" class="login-layout">
    <router-view />
  </div>

  <!-- 主应用布局 -->
  <div v-else class="common-layout qms-shell">
    <el-container>
      <!-- 移动端遮罩层 -->
      <div v-if="isMobile && isMenuOpen" class="mobile-overlay" @click="toggleMenu"></div>

      <!-- 侧边栏 -->
      <el-aside
        id="mobile-navigation"
        :width="isMobile ? '250px' : 'var(--qms-sidebar-width, 236px)'"
        :class="[
          'qms-sidebar',
          {
            'mobile-aside': isMobile,
            'mobile-aside-open': isMobile && isMenuOpen,
            'is-menu-scrolling': isMenuScrolling,
          },
        ]"
        @wheel.passive="handleMenuWheel"
      >
        <!-- 品牌位与浅/暗一键切换 -->
        <div class="qms-sidebar-brand">
          <div class="qms-sidebar-brand__main">
            <BrandLogoMark :size="36" :radius="10" />
            <span class="qms-sidebar-brand__name">QMediaSync</span>
          </div>
          <button
            type="button"
            class="qms-sidebar-theme-btn"
            :title="isDark ? '切换为浅色模式' : '切换为深色模式'"
            :aria-label="isDark ? '切换为浅色模式' : '切换为深色模式'"
            @click="toggleDark"
          >
            <el-icon :size="16" aria-hidden="true">
              <Sunny v-if="isDark" />
              <Moon v-else />
            </el-icon>
          </button>
        </div>

        <el-menu
          ref="menuRef"
          :default-active="$route.path"
          :default-openeds="defaultOpeneds"
          router
          class="el-menu-vertical"
          @select="handleMenuSelect"
        >
          <!-- 遍历一级菜单 -->
          <template v-for="menu in menuItems" :key="menu.path">
            <!-- 如果是子菜单 -->
            <el-sub-menu v-if="menu.children && menu.children.length > 0" :index="menu.path">
              <template #title>
                <el-icon>
                  <component :is="menu.iconComponent" :key="menu.meta.icon" />
                </el-icon>
                <span>{{ menu.meta.title }}</span>
              </template>
              <!-- 遍历子菜单 -->
              <el-menu-item v-for="child in menu.children" :key="child.path" :index="child.path">
                <el-icon>
                  <component :is="child.iconComponent" :key="child.meta.icon" />
                </el-icon>
                <span>{{ child.meta.title }}</span>
              </el-menu-item>
            </el-sub-menu>
            <!-- 如果是普通菜单 -->
            <el-menu-item v-else :index="menu.path">
              <el-icon>
                <component :is="menu.iconComponent" :key="menu.meta.icon" />
              </el-icon>
              <span>{{ menu.meta.title }}</span>
            </el-menu-item>
          </template>
          <!-- 使用帮助 -->
          <el-menu-item index="help" @click="openHelp">
            <el-icon>
              <QuestionFilled />
            </el-icon>
            <span>使用帮助</span>
          </el-menu-item>
        </el-menu>

        <!-- 方案 A：左下角单色极简用户单行 -->
        <div class="qms-sidebar-user">
          <div class="qms-sidebar-user__identity">
            <el-icon class="qms-sidebar-user__icon" :size="15" aria-hidden="true">
              <User />
            </el-icon>
            <span class="qms-sidebar-user__name">{{ authStore.user?.username || '用户' }}</span>
          </div>
          <button
            type="button"
            class="qms-sidebar-logout-btn"
            title="退出登录"
            aria-label="退出登录"
            @click="handleLogout"
          >
            <el-icon :size="15" aria-hidden="true">
              <SwitchButton />
            </el-icon>
          </button>
        </div>
      </el-aside>

      <!-- 主内容区 -->
      <el-main class="main-content qms-main" :data-qms-page="String(route.name || '')">
        <!-- 移动端顶部栏 -->
        <div v-if="isMobile" class="mobile-header qms-mobile-header">
          <div class="left-section">
            <el-button
              link
              class="menu-toggle"
              :icon="Menu"
              :aria-label="isMenuOpen ? '关闭菜单' : '打开菜单'"
              :aria-expanded="isMenuOpen"
              aria-controls="mobile-navigation"
              @click="toggleMenu"
            />
            <h1 class="page-title">{{ getCurrentPageTitle() }}</h1>
          </div>
          <el-dropdown class="user-dropdown">
            <el-button
              link
              class="user-btn"
              :icon="User"
              aria-label="打开用户菜单"
              aria-haspopup="menu"
            />
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item>{{ authStore.user?.username }}</el-dropdown-item>
                <el-dropdown-item divided @click="handleLogout">退出登录</el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </div>
        <el-alert
          v-if="realtimeActive && !realtimeSupported"
          class="realtime-status-alert"
          title="当前浏览器不支持自动刷新，请手动刷新页面查看最新状态"
          type="warning"
          :closable="false"
          show-icon
        />
        <el-alert
          v-else-if="realtimeActive && realtimeConnectionState === 'reconnecting'"
          class="realtime-status-alert"
          title="实时更新暂时断开，正在重新连接…"
          type="warning"
          :closable="false"
          show-icon
        />
        <el-alert
          v-else-if="realtimeActive && realtimeConnectionState === 'disconnected'"
          class="realtime-status-alert"
          title="实时更新已断开，请刷新页面恢复"
          type="warning"
          :closable="false"
          show-icon
        />
        <DirectoryOperations />
        <router-view v-slot="{ Component, route: routeView }">
          <keep-alive :include="cachedComponentNames">
            <component :is="Component" :key="getRouteViewKey(routeView.name, routeView.fullPath)" />
          </keep-alive>
        </router-view>
      </el-main>
    </el-container>
  </div>

  <!-- 全局备份/恢复进度弹窗 -->
  <el-dialog
    v-model="backupStore.showProgressDialog"
    :title="backupDialogTitle"
    :width="isMobile ? '90%' : '600px'"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    :show-close="false"
    center
  >
    <div class="backup-progress-content">
      <!-- 进度条 -->
      <el-progress
        :percentage="backupStore.progress?.progress || 0"
        :status="getProgressStatus()"
        :stroke-width="20"
      />

      <!-- 当前步骤 -->
      <div v-if="backupStore.progress?.current_step" class="progress-step">
        <el-icon v-if="backupStore.isRunning" class="is-loading">
          <Loading />
        </el-icon>
        <span>{{ backupStore.progress.current_step }}</span>
      </div>

      <!-- 表处理进度 -->
      <div v-if="backupStore.progress?.total_tables" class="progress-tables">
        <span
          >已处理：{{ backupStore.progress.processed_tables || 0 }} /
          {{ backupStore.progress.total_tables }} 个表</span
        >
      </div>

      <!-- 时间信息 -->
      <div v-if="backupStore.progress?.elapsed_seconds !== undefined" class="progress-time">
        <div class="time-item">
          <span class="label">已耗时：</span>
          <span class="value">{{ formatDuration(backupStore.progress.elapsed_seconds) }}</span>
        </div>
        <div v-if="backupStore.progress.estimated_seconds" class="time-item">
          <span class="label">预计剩余：</span>
          <span class="value">{{
            formatDuration(
              backupStore.progress.estimated_seconds - backupStore.progress.elapsed_seconds,
            )
          }}</span>
        </div>
      </div>

      <!-- 错误重试提示 -->
      <el-alert
        v-if="backupStore.errorRetryCount > 0 || backupStore.progressQueryError"
        :title="
          backupStore.progressQueryError ||
          `查询进度失败，正在重试 (${backupStore.errorRetryCount}/${3})…`
        "
        type="warning"
        :closable="false"
        style="margin-top: 16px"
      />
      <el-alert
        v-if="restartStatusMessage"
        :title="restartStatusMessage"
        :type="backupStore.restartError ? 'warning' : 'info'"
        :closable="false"
        show-icon
        style="margin-top: 16px"
      />
    </div>
    <template v-if="backupStore.taskType === 'restore' && !backupStore.isRunning" #footer>
      <el-button
        v-if="backupStore.progress?.status === 'unknown'"
        :loading="backupStore.isPolling"
        @click="backupStore.retryProgressPolling"
      >
        重新查询
      </el-button>
      <el-button
        v-else-if="backupStore.restartPhase === 'ready'"
        type="primary"
        @click="loginAfterRestore"
      >
        重新登录
      </el-button>
      <template v-else-if="backupStore.restartRequired">
        <el-button
          v-if="backupStore.canRestart || restartingService"
          type="primary"
          :loading="restartingService"
          :disabled="!backupStore.canRestart"
          @click="backupStore.requestRestart"
        >
          {{ restartingService ? '正在重启服务' : '重启服务' }}
        </el-button>
        <el-button
          v-if="!restartingService"
          :loading="backupStore.restartPhase === 'checking'"
          @click="backupStore.checkRestartStatus"
        >
          检查服务状态
        </el-button>
      </template>
      <el-button v-else-if="backupStore.progress" @click="backupStore.closeProgressDialog">
        关闭
      </el-button>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import BrandLogoMark from '@/components/common/BrandLogoMark.vue'
import DirectoryOperations from '@/components/shell/DirectoryOperations.vue'
import {
  Loading,
  Menu,
  Moon,
  QuestionFilled,
  Sunny,
  SwitchButton,
  User,
} from '@element-plus/icons-vue'
import {
  ref,
  onUnmounted,
  computed,
  useTemplateRef,
  watch,
  type Component as VueComponent,
} from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useBackupStore } from '@/stores/backup'
import { http } from '@/http/client'
import { useAppearance } from '@/composables/useAppearance'
import { useDeviceType } from '@/composables/useDeviceType'
import {
  realtimeActive,
  realtimeConnectionState,
  realtimeSupported,
} from '@/composables/useRealtimeEvents'
import { setAppearanceRoute } from '@/theme/appearance'
import { ElMessage, ElMessageBox, type MenuInstance } from 'element-plus'
import { formatDuration } from '@/utils/timeUtils'
import { getIconComponent } from '@/components/common/iconRegistry'
import type { PageMeta } from '@/router/pageMeta'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const backupStore = useBackupStore()
const { isMobile } = useDeviceType()
const { isDark, safeModeActive, toggleDark, clearCustomCssAndExitSafeMode, exitSafeMode } =
  useAppearance()
const isMenuOpen = ref(false)
const menuRef = useTemplateRef<MenuInstance>('menuRef')

watch(
  () => route.name,
  (name) => {
    setAppearanceRoute(name)
  },
  { immediate: true },
)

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

// 定义菜单项类型
interface MenuItem {
  path: string
  name?: string
  meta: {
    title: string
    icon: string
    showInMenu: boolean
    parent?: string
  }
  iconComponent: VueComponent
  children?: MenuItem[]
}

// 计算属性：生成菜单数据
const menuItems = computed(() => {
  // 使用 router.options.routes 保持路由定义的顺序
  type RouteConfig = {
    path: string
    name?: string
    meta?: {
      title: string
      requiresAuth: boolean
      parent?: string
      icon?: string
      showInMenu?: boolean
      page?: PageMeta
    }
    redirect?: string
  }
  const routes = router.options.routes as RouteConfig[]
  // 获取所有需要在菜单中显示的路由
  const allRoutes = routes.filter((route) => route.meta?.showInMenu)

  // 构建菜单结构
  const menuMap = new Map<string, MenuItem>()
  const rootMenus: MenuItem[] = []

  // 首先处理所有路由，构建菜单映射
  allRoutes.forEach((route) => {
    // 如果有父菜单
    if (route.meta?.parent) {
      // 确保父菜单存在
      if (!menuMap.has(route.meta.parent)) {
        // 查找父菜单路由
        const parentRoute = routes.find((r) => r.name === route.meta?.parent)
        if (parentRoute && parentRoute.meta) {
          const parentMenuItem: MenuItem = {
            path: parentRoute.path,
            name: typeof parentRoute.name === 'string' ? parentRoute.name : undefined,
            meta: {
              title: parentRoute.meta.title,
              icon: parentRoute.meta.icon || 'Setting',
              showInMenu: parentRoute.meta.showInMenu || false,
              parent: parentRoute.meta.parent,
            },
            iconComponent: getIconComponent(parentRoute.meta.icon),
            children: [],
          }
          menuMap.set(route.meta.parent, parentMenuItem)
          rootMenus.push(parentMenuItem)
        }
      }
      // 将当前路由添加到父菜单的子菜单中
      if (route.meta.parent && menuMap.has(route.meta.parent) && route.meta) {
        const childMenuItem: MenuItem = {
          path: route.path,
          name: typeof route.name === 'string' ? route.name : undefined,
          meta: {
            title: route.meta.title,
            icon: route.meta.icon || 'Setting',
            showInMenu: route.meta.showInMenu || false,
            parent: route.meta.parent,
          },
          iconComponent: getIconComponent(route.meta.icon),
        }
        menuMap.get(route.meta.parent)?.children?.push(childMenuItem)
      }
    } else if (route.meta) {
      // 没有父菜单，是一级菜单
      const routeNameKey = typeof route.name === 'string' ? route.name : ''
      if (!menuMap.has(routeNameKey)) {
        const menuItem: MenuItem = {
          path: route.path,
          name: typeof route.name === 'string' ? route.name : undefined,
          meta: {
            title: route.meta.title,
            icon: route.meta.icon || 'Setting',
            showInMenu: route.meta.showInMenu || false,
            parent: route.meta.parent,
          },
          iconComponent: getIconComponent(route.meta.icon),
          children: [],
        }
        menuMap.set(routeNameKey, menuItem)
        rootMenus.push(menuItem)
      }
    }
  })

  return rootMenus
})

// 切换菜单显示状态
const toggleMenu = () => {
  isMenuOpen.value = !isMenuOpen.value
}

// 滚轮滚动期间关闭菜单命中测试，避免每帧重算 hover 触发重绘；触摸和拖动滚动条不触发 wheel。
// 空闲阈值要覆盖滚轮事件之间的间隔，又不能长到滚动停止后仍吞掉点击。
const MENU_SCROLL_IDLE_MS = 120
const isMenuScrolling = ref(false)
let menuScrollIdleTimer: ReturnType<typeof setTimeout> | undefined

const handleMenuWheel = () => {
  isMenuScrolling.value = true
  clearTimeout(menuScrollIdleTimer)
  menuScrollIdleTimer = setTimeout(() => {
    isMenuScrolling.value = false
  }, MENU_SCROLL_IDLE_MS)
}

// 处理菜单选择，移动端选择后关闭菜单
const handleMenuSelect = () => {
  if (isMobile.value) {
    isMenuOpen.value = false
  }
}

// 处理登出
const handleLogout = async () => {
  try {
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

// 获取当前页面标题
const getCurrentPageTitle = (): string => {
  return typeof route.meta.title === 'string' && route.meta.title.trim() ? route.meta.title : '首页'
}

// 当前页所属一级菜单的 index（即父级路由 path）。以 route.meta.parent 为准，
// 因为存在 /settings/strm 归属 sync、/settings/tmdb 归属 scrape 这类路径前缀与父菜单不一致的路由。
// 只有真正渲染成 el-sub-menu 的一级菜单才可展开，因此要求父菜单存在子菜单。
const activeParentMenuIndex = computed(() => {
  const parentName = route.meta.parent
  if (!parentName) return ''
  const parentMenu = menuItems.value.find((menu) => menu.name === parentName)
  if (!parentMenu?.children?.length) return ''
  return parentMenu.path
})

// el-menu 只在初始化时读取一次 default-openeds，之后不再监听该 prop，
// 因此它只决定首屏（硬刷新、登录后首次进入）的展开状态。
const defaultOpeneds = computed(() => {
  const index = activeParentMenuIndex.value
  return index ? [index] : []
})

// SPA 内跳转时，Element Plus 只能根据 default-active 命中的 el-menu-item 自行展开其祖先子菜单；
// 详情页和表单页这类 showInMenu 为 false 的路由没有对应菜单项，必须由这里补上展开。
watch(activeParentMenuIndex, (index) => {
  if (!index) return
  menuRef.value?.open(index)
})

// 获取进度状态样式
const backupDialogTitle = computed(() => {
  const action = backupStore.taskType === 'backup' ? '备份' : '数据库恢复'
  switch (backupStore.progress?.status) {
    case 'completed':
      return `${action}已完成`
    case 'failed':
      return `${action}失败`
    case 'unknown':
      return `${action}结果待确认`
    default:
      return `${action}进行中`
  }
})

const restartingService = computed(() =>
  ['requesting', 'waiting'].includes(backupStore.restartPhase),
)

const restartStatusMessage = computed(() => {
  if (backupStore.restartError) return backupStore.restartError
  if (backupStore.restartPhase === 'requesting') return '正在请求重启服务…'
  if (backupStore.restartPhase === 'waiting') return '正在等待服务重新上线，请勿关闭或刷新本页。'
  if (backupStore.restartPhase === 'checking') return '正在检查服务状态，请勿关闭或刷新本页。'
  if (backupStore.restartPhase === 'ready') return '服务已重新上线，请重新登录。恢复结果见上方。'
  if (backupStore.restartRequired && !backupStore.restartSupported)
    return '当前运行方式不支持页面重启，请手动重启 QMediaSync 服务，再点击“检查服务状态”。'
  return ''
})

const loginAfterRestore = async () => {
  if (backupStore.restartPhase !== 'ready') return
  authStore.clearAuth()
  await router.replace('/login')
  backupStore.showProgressDialog = false
  backupStore.resetState()
}

const getProgressStatus = () => {
  if (!backupStore.progress?.status) return undefined
  switch (backupStore.progress.status) {
    case 'completed':
      return 'success'
    case 'failed':
    case 'timeout':
      return 'exception'
    case 'cancelled':
      return 'warning'
    default:
      return undefined
  }
}

const openHelp = () => {
  window.open('https://github.com/chen8945/QMediaSync/wiki', '_blank')
}

const handleMobileMenuEscape = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && isMenuOpen.value) {
    isMenuOpen.value = false
  }
}

watch(
  () => isMobile.value && isMenuOpen.value,
  (open) => {
    if (open) {
      document.addEventListener('keydown', handleMobileMenuEscape)
    } else {
      document.removeEventListener('keydown', handleMobileMenuEscape)
    }
  },
)

watch(isMobile, (nextIsMobile) => {
  if (!nextIsMobile) {
    isMenuOpen.value = false
  }
})

onUnmounted(() => {
  // 清理轮询定时器
  backupStore.stopProgressPolling()
  clearTimeout(menuScrollIdleTimer)
  document.removeEventListener('keydown', handleMobileMenuEscape)
})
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

.el-aside {
  --submenu-fade-in: 0.3s;
  --submenu-fade-out: 0.2s;

  background-color: var(--qms-bg-sidebar, #efeff4);
  border-right: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  z-index: 1000;
  display: flex;
  flex-direction: column;
}

.qms-sidebar-brand {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 16px 14px 12px;
  flex: 0 0 auto;
}

.qms-sidebar-brand__main {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.qms-sidebar-brand__name {
  font-size: 14px;
  font-weight: 600;
  letter-spacing: -0.015em;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.qms-sidebar-theme-btn,
.qms-sidebar-logout-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  cursor: pointer;
  flex: 0 0 auto;
  transition: transform 80ms ease;
}

.qms-sidebar-theme-btn:hover {
  background: var(--qms-bg-hover, rgba(0, 0, 0, 0.042));
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.qms-sidebar-logout-btn:hover {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

.qms-sidebar-theme-btn:active,
.qms-sidebar-logout-btn:active {
  transform: scale(0.92);
}

.qms-sidebar-user {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 14px;
  border-top: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  flex: 0 0 auto;
}

.qms-sidebar-user__identity {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-sidebar-user__icon {
  flex: 0 0 auto;
  opacity: 0.8;
}

.qms-sidebar-user__name {
  font-size: 12.5px;
  font-weight: 500;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.el-menu-vertical {
  --el-menu-bg-color: transparent;
  --el-menu-hover-bg-color: var(--qms-bg-hover, rgba(0, 0, 0, 0.042));
  --el-menu-text-color: var(--qms-text-regular, var(--el-text-color-regular));
  --el-menu-active-color: var(--qms-brand, var(--el-color-primary));
  --el-menu-item-height: 40px;
  --el-menu-sub-item-height: 36px;

  background-color: transparent;
  border-right: none;
  padding: 4px 10px 10px;
  overflow-y: auto;
  flex: 1;
  /* 规避 Chromium 缺陷：菜单整体位移后图标 <path> 会被跳过绘制，提升为独立合成层修复 */
  will-change: transform;
}

.el-aside .el-menu--inline {
  background-color: transparent;
}

.el-aside .el-menu-item,
.el-aside .el-sub-menu__title {
  border-radius: var(--qms-radius-control, 10px);
  margin-bottom: 2px;
  transition: none;
}

.el-aside .el-menu-item.is-active {
  background-color: var(--qms-bg-active, rgba(0, 122, 255, 0.11));
  color: var(--qms-brand, var(--el-color-primary));
  font-weight: 600;
}

.el-aside.is-menu-scrolling .el-menu-vertical {
  pointer-events: none;
}

.el-aside .el-collapse-transition-enter-active {
  transition: none;
  animation: submenu-fade var(--submenu-fade-in) ease-out;
}

.el-aside .el-collapse-transition-leave-active {
  /* 只有 max-height 需要推迟：Element Plus 的内联子菜单没有上下内边距，padding 是 0 到 0 */
  transition: max-height 0s var(--submenu-fade-out);
  animation: submenu-fade var(--submenu-fade-out) ease-out reverse;
}

@keyframes submenu-fade {
  from {
    opacity: 0;
    transform: translateY(-8px);
  }
}

.main-content {
  padding: 24px 28px;
  background-color: var(--qms-bg-canvas, #f5f5f7);
  overflow-y: auto;
}

.realtime-status-alert {
  margin-bottom: 16px;
}

/* 移动端样式 */
@media (max-width: 768px) {
  .mobile-aside {
    position: fixed !important;
    top: 0;
    left: 0;
    height: 100vh !important;
    transform: translateX(-100%);
    transition: transform 0.22s ease;
    will-change: transform;
    z-index: 1001;
  }

  .mobile-aside-open {
    transform: translateX(0) !important;
  }

  .mobile-overlay {
    position: fixed;
    top: 0;
    left: 0;
    width: 100vw;
    height: 100vh;
    background-color: rgba(0, 0, 0, 0.45);
    z-index: 1000;
  }

  .main-content {
    padding: 12px;
    margin-left: 0 !important;
    width: 100% !important;
  }

  .mobile-header {
    display: flex;
    min-width: 0;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    background-color: var(--qms-bg-surface, var(--el-bg-color));
    padding: 10px 14px;
    margin: -12px -12px 10px -12px;
    border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  }

  .mobile-header .left-section {
    display: flex;
    align-items: center;
    min-width: 0;
    flex: 1 1 auto;
  }

  .menu-toggle {
    flex: 0 0 auto;
    margin-right: 10px;
    font-size: 18px;
    color: var(--qms-text-regular, var(--el-text-color-regular)) !important;
  }

  .page-title {
    min-width: 0;
    margin: 0;
    font-size: 17px;
    font-weight: 600;
    color: var(--qms-text-primary, var(--el-text-color-primary));
    flex: 1 1 auto;
    overflow-wrap: anywhere;
    word-break: break-word;
  }

  .user-dropdown {
    flex: 0 0 auto;
    margin-left: 0;
  }

  .user-btn {
    flex: 0 0 auto;
    color: var(--qms-text-regular, var(--el-text-color-regular)) !important;
    font-size: 18px;
  }

  .mobile-aside .el-menu-item,
  .mobile-aside .el-sub-menu__title {
    height: 48px !important;
    line-height: 48px !important;
  }

  .mobile-aside .el-menu-item > .el-icon,
  .mobile-aside .el-sub-menu__title > .el-icon:not(.el-sub-menu__icon-arrow) {
    width: 22px;
    margin-right: 10px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .mobile-aside {
    transition: none;
  }

  .el-aside .el-collapse-transition-enter-active,
  .el-aside .el-collapse-transition-leave-active {
    transition: none;
    animation: none;
  }
}

/* 桌面端样式 */
@media (min-width: 769px) {
  .mobile-header {
    display: none;
  }
}

/* 平板端适配 */
@media (min-width: 769px) and (max-width: 1024px) {
  .main-content {
    padding: 18px;
  }
}

/* 小屏移动设备优化 */
@media (max-width: 480px) {
  .el-aside.mobile-aside {
    width: min(264px, 82vw);
  }

  .main-content {
    padding: 10px;
  }

  .mobile-header {
    padding: 8px 12px;
    margin: -10px -10px 8px -10px;
  }

  .page-title {
    font-size: 16px;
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

/* 备份进度弹窗样式 */
.backup-progress-content {
  padding: 20px 0;
}

.progress-step {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 20px;
  font-size: 14px;
  color: var(--el-text-color-regular);
}

.progress-tables {
  margin-top: 12px;
  font-size: 13px;
  color: var(--el-text-color-secondary);
  text-align: center;
}

.progress-time {
  display: flex;
  justify-content: space-around;
  margin-top: 16px;
  padding: 12px;
  background-color: var(--el-fill-color-light);
  border-radius: 4px;
}

.progress-time .time-item {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 4px;
}

.progress-time .label {
  font-size: 12px;
  color: var(--el-text-color-secondary);
}

.progress-time .value {
  font-size: 16px;
  font-weight: 600;
  color: var(--el-color-primary);
}
</style>
