<template>
  <!-- 移动端遮罩层 -->
  <div v-if="isMobile && isMenuOpen" class="mobile-overlay" @click="emit('toggleMenu')" />

  <!-- 侧边栏 -->
  <el-aside
    id="mobile-navigation"
    :width="isMobile ? '250px' : 'var(--qms-sidebar-width, 236px)'"
    :inert="isMobile && !isMenuOpen"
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
        @click="emit('toggleDark')"
      >
        <el-icon :size="16" aria-hidden="true">
          <Sunny v-if="isDark" />
          <Moon v-else />
        </el-icon>
      </button>
    </div>

    <el-menu
      ref="menuRef"
      :default-active="route.path"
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
        <span class="qms-sidebar-user__name">{{ username || '用户' }}</span>
      </div>
      <button
        type="button"
        class="qms-sidebar-logout-btn"
        title="退出登录"
        aria-label="退出登录"
        @click="emit('logout')"
      >
        <el-icon :size="15" aria-hidden="true">
          <SwitchButton />
        </el-icon>
      </button>
    </div>
  </el-aside>
</template>

<script setup lang="ts">
import {
  computed,
  onUnmounted,
  ref,
  useTemplateRef,
  watch,
  type Component as VueComponent,
} from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { MenuInstance } from 'element-plus'
import { Moon, QuestionFilled, Sunny, SwitchButton, User } from '@element-plus/icons-vue'
import BrandLogoMark from '@/components/common/BrandLogoMark.vue'
import { getIconComponent } from '@/components/common/iconRegistry'
import type { PageMeta } from '@/router/pageMeta'

const props = defineProps<{
  isMobile: boolean
  isMenuOpen: boolean
  isDark: boolean
  username: string
}>()

const emit = defineEmits<{
  toggleMenu: []
  closeMenu: []
  toggleDark: []
  logout: []
}>()

const route = useRoute()
const router = useRouter()
const menuRef = useTemplateRef<MenuInstance>('menuRef')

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

const menuItems = computed(() => {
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
  const allRoutes = routes.filter((item) => item.meta?.showInMenu)

  const menuMap = new Map<string, MenuItem>()
  const rootMenus: MenuItem[] = []

  allRoutes.forEach((item) => {
    if (item.meta?.parent) {
      if (!menuMap.has(item.meta.parent)) {
        const parentRoute = routes.find((r) => r.name === item.meta?.parent)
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
          menuMap.set(item.meta.parent, parentMenuItem)
          rootMenus.push(parentMenuItem)
        }
      }
      if (item.meta.parent && menuMap.has(item.meta.parent) && item.meta) {
        const childMenuItem: MenuItem = {
          path: item.path,
          name: typeof item.name === 'string' ? item.name : undefined,
          meta: {
            title: item.meta.title,
            icon: item.meta.icon || 'Setting',
            showInMenu: item.meta.showInMenu || false,
            parent: item.meta.parent,
          },
          iconComponent: getIconComponent(item.meta.icon),
        }
        menuMap.get(item.meta.parent)?.children?.push(childMenuItem)
      }
    } else if (item.meta) {
      const routeNameKey = typeof item.name === 'string' ? item.name : ''
      if (!menuMap.has(routeNameKey)) {
        const menuItem: MenuItem = {
          path: item.path,
          name: typeof item.name === 'string' ? item.name : undefined,
          meta: {
            title: item.meta.title,
            icon: item.meta.icon || 'Setting',
            showInMenu: item.meta.showInMenu || false,
            parent: item.meta.parent,
          },
          iconComponent: getIconComponent(item.meta.icon),
          children: [],
        }
        menuMap.set(routeNameKey, menuItem)
        rootMenus.push(menuItem)
      }
    }
  })

  return rootMenus
})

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

const handleMenuSelect = () => {
  if (props.isMobile) {
    emit('closeMenu')
  }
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

const openHelp = () => {
  window.open('https://github.com/chen8945/QMediaSync/wiki', '_blank', 'noopener,noreferrer')
}

const handleMobileMenuEscape = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && props.isMenuOpen) {
    emit('closeMenu')
  }
}

watch(
  () => props.isMobile && props.isMenuOpen,
  (open) => {
    if (open) {
      document.addEventListener('keydown', handleMobileMenuEscape)
    } else {
      document.removeEventListener('keydown', handleMobileMenuEscape)
    }
  },
)

onUnmounted(() => {
  clearTimeout(menuScrollIdleTimer)
  document.removeEventListener('keydown', handleMobileMenuEscape)
})
</script>

<style>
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
  --el-menu-base-level-padding: 11px;
  --el-menu-level-padding: 23px;
  --el-menu-icon-width: 16px;
  --el-menu-item-height: 36px;
  --el-menu-sub-item-height: 34px;
  --el-menu-item-font-size: 13.5px;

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

.el-aside .el-menu-item > .el-icon,
.el-aside .el-sub-menu__title > .el-icon:not(.el-sub-menu__icon-arrow) {
  margin-right: 7px;
  font-size: 16px;
}

.el-aside .el-sub-menu .el-menu-item {
  font-size: 13px;
}

.el-aside .el-menu-item.is-active {
  background-color: var(--qms-bg-active, rgba(0, 102, 204, 0.1));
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

@media (max-width: 768px) {
  .mobile-aside {
    position: fixed !important;
    top: 0;
    left: 0;
    height: 100vh !important;
    height: 100dvh !important;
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

  .mobile-aside .el-menu-vertical {
    --el-menu-level-padding: 32px;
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

@media (max-width: 480px) {
  .el-aside.mobile-aside {
    width: min(250px, 82vw);
  }
}
</style>
