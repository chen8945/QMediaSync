<template>
  <!-- 移动端遮罩层 -->
  <Transition name="qms-fade">
    <div v-if="isMobile && isMenuOpen" class="mobile-overlay" @click="emit('toggleMenu')" />
  </Transition>

  <!-- 侧边栏 -->
  <el-aside
    id="mobile-navigation"
    ref="asideRef"
    :tabindex="isMobile ? -1 : undefined"
    :width="isMobile ? '250px' : 'var(--qms-sidebar-width, 236px)'"
    :inert="isMobile && !isMenuOpen"
    :class="[
      'qms-sidebar',
      {
        'mobile-aside': isMobile,
        'mobile-aside--animated': isMobile && animateMobileDrawer,
        'mobile-aside--closing': isMobile && isDrawerClosing,
        'mobile-aside-open': isMobile && isMenuOpen,
        'is-menu-scrolling': isMenuScrolling,
      },
    ]"
    @transitionend="handleDrawerTransitionEnd"
    @wheel.passive="handleMenuWheel"
  >
    <!-- 品牌位与外观速选入口 -->
    <div class="qms-sidebar-brand">
      <div class="qms-sidebar-brand__main">
        <BrandLogoMark :size="36" :radius="10" />
        <span class="qms-sidebar-brand__name">QMediaSync</span>
      </div>
      <button
        ref="themeTriggerRef"
        type="button"
        class="qms-sidebar-theme-btn"
        :class="{ 'is-open': themePanelOpen }"
        title="切换主题与强调色"
        aria-label="切换主题与强调色"
        aria-haspopup="dialog"
        :aria-expanded="themePanelOpen"
        @click="handleThemeButtonClick"
      >
        <svg
          class="qms-sidebar-palette-icon"
          width="17"
          height="17"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="1.85"
          stroke-linecap="round"
          stroke-linejoin="round"
          aria-hidden="true"
        >
          <path
            d="M12 3a9 9 0 0 0 0 18h1.5a2.5 2.5 0 0 0 0-5H13a2 2 0 0 1 0-4h3.5A4.5 4.5 0 0 0 21 7.5 9 9 0 0 0 12 3Z"
          />
          <circle cx="7.5" cy="10.5" r="1.25" fill="var(--qms-brand)" stroke="none" />
          <circle cx="10.5" cy="7.5" r="1.15" fill="currentColor" stroke="none" />
          <circle cx="15" cy="7.8" r="1.15" fill="currentColor" stroke="none" />
        </svg>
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
            <el-icon aria-hidden="true">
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
          <el-icon aria-hidden="true">
            <component :is="menu.iconComponent" :key="menu.meta.icon" />
          </el-icon>
          <span class="qms-menu-item-label">{{ menu.meta.title }}</span>
          <span
            v-if="hasUpdate && menu.name === 'update'"
            class="qms-menu-badge"
            aria-label="有可用新版本"
          >
            新
          </span>
        </el-menu-item>
      </template>
    </el-menu>

    <div class="qms-sidebar-help">
      <button
        ref="runtimeLogBtnRef"
        type="button"
        class="qms-sidebar-help-btn"
        data-testid="sidebar-runtime-log-btn"
        @click="handleOpenRuntimeLog"
      >
        <el-icon class="qms-sidebar-help-btn__icon" :size="16" aria-hidden="true">
          <Document />
        </el-icon>
        <span>运行日志</span>
      </button>
      <button type="button" class="qms-sidebar-help-btn" @click="openHelp">
        <el-icon class="qms-sidebar-help-btn__icon" :size="16" aria-hidden="true">
          <QuestionFilled />
        </el-icon>
        <span>使用帮助</span>
      </button>
    </div>

    <!-- 左下角用户身份单行与零依赖原生就地退出确认气泡 -->
    <div ref="userAreaRef" class="qms-sidebar-user">
      <div class="qms-sidebar-user__identity">
        <el-icon class="qms-sidebar-user__icon" :size="15" aria-hidden="true">
          <User />
        </el-icon>
        <span class="qms-sidebar-user__name">{{ username || '用户' }}</span>
      </div>
      <button
        ref="logoutTriggerRef"
        type="button"
        class="qms-sidebar-logout-btn"
        :class="{ 'is-open': logoutConfirmOpen }"
        title="退出登录"
        aria-label="退出登录"
        aria-haspopup="dialog"
        :aria-expanded="logoutConfirmOpen"
        @click="toggleLogoutConfirm"
      >
        <svg
          class="qms-sidebar-logout-icon"
          width="15"
          height="15"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
          aria-hidden="true"
        >
          <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
          <polyline points="16 17 21 12 16 7" />
          <line x1="21" y1="12" x2="9" y2="12" />
        </svg>
      </button>

      <Transition name="qms-pop">
        <div
          v-if="logoutConfirmOpen"
          ref="logoutPopoverRef"
          class="qms-sidebar-logout-popover"
          role="alertdialog"
          aria-modal="false"
          :aria-labelledby="logoutTitleId"
          :aria-describedby="logoutDescId"
        >
          <div :id="logoutTitleId" class="qms-sidebar-logout-popover__title">退出当前登录？</div>
          <p :id="logoutDescId" class="qms-sidebar-logout-popover__desc">
            退出后需重新验证管理员密码
          </p>
          <div class="qms-sidebar-logout-popover__actions">
            <el-button
              ref="logoutCancelBtnRef"
              size="small"
              :disabled="loggingOut"
              @click="closeLogoutConfirm(true)"
            >
              取消
            </el-button>
            <el-button
              type="danger"
              size="small"
              :loading="loggingOut"
              @click="handleConfirmLogout"
            >
              退出登录
            </el-button>
          </div>
        </div>
      </Transition>
    </div>
  </el-aside>
</template>

<script setup lang="ts">
import {
  computed,
  nextTick,
  onUnmounted,
  ref,
  useId,
  useTemplateRef,
  watch,
  type Component as VueComponent,
  type ComponentPublicInstance,
} from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { ButtonInstance, MenuInstance } from 'element-plus'
import { Document, QuestionFilled, User } from '@element-plus/icons-vue'
import BrandLogoMark from '@/components/common/BrandLogoMark.vue'
import { getIconComponent } from '@/components/common/iconRegistry'
import type { PageMeta } from '@/router/pageMeta'

const props = withDefaults(
  defineProps<{
    isMobile: boolean
    isMenuOpen: boolean
    themePanelOpen?: boolean
    username: string
    loggingOut?: boolean
    hasUpdate?: boolean
  }>(),
  {
    themePanelOpen: false,
    loggingOut: false,
    hasUpdate: false,
  },
)

const emit = defineEmits<{
  toggleMenu: []
  closeMenu: []
  toggleThemePanel: [triggerEl: HTMLElement | null]
  closeThemePanel: []
  openRuntimeLog: [triggerEl: HTMLElement | null]
  logout: []
}>()

const route = useRoute()
const router = useRouter()
const menuRef = useTemplateRef<MenuInstance>('menuRef')
const asideRef = useTemplateRef<ComponentPublicInstance>('asideRef')
const themeTriggerRef = useTemplateRef<HTMLButtonElement>('themeTriggerRef')
const runtimeLogBtnRef = useTemplateRef<HTMLButtonElement>('runtimeLogBtnRef')
const userAreaRef = useTemplateRef<HTMLElement>('userAreaRef')
const logoutTriggerRef = useTemplateRef<HTMLButtonElement>('logoutTriggerRef')
const logoutPopoverRef = useTemplateRef<HTMLElement>('logoutPopoverRef')
const logoutCancelBtnRef = useTemplateRef<ButtonInstance>('logoutCancelBtnRef')
const logoutConfirmOpen = ref(false)
const animateMobileDrawer = ref(false)
const isDrawerClosing = ref(false)
let drawerCloseTimer: ReturnType<typeof setTimeout> | undefined
const sidebarUid = useId()
const logoutTitleId = `qms-sidebar-logout-title-${sidebarUid}`
const logoutDescId = `qms-sidebar-logout-desc-${sidebarUid}`

const handleThemeButtonClick = () => {
  if (logoutConfirmOpen.value) {
    logoutConfirmOpen.value = false
  }
  if (props.isMobile && props.isMenuOpen) {
    emit('closeMenu')
  }
  emit('toggleThemePanel', themeTriggerRef.value)
}

const handleOpenRuntimeLog = () => {
  if (props.isMobile && props.isMenuOpen) {
    emit('closeMenu')
    emit('openRuntimeLog', null)
    return
  }
  emit('openRuntimeLog', runtimeLogBtnRef.value)
}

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

const activeParentMenuIndex = computed(() => {
  const parentName = route.meta.parent
  if (!parentName) return ''
  const parentMenu = menuItems.value.find((menu) => menu.name === parentName)
  if (!parentMenu?.children?.length) return ''
  return parentMenu.path
})

const defaultOpeneds = computed(() => {
  const index = activeParentMenuIndex.value
  return index ? [index] : []
})

watch(activeParentMenuIndex, (index) => {
  if (!index) return
  menuRef.value?.open(index)
})

const openHelp = () => {
  window.open('https://github.com/chen8945/QMediaSync/wiki', '_blank', 'noopener,noreferrer')
  if (props.isMobile && props.isMenuOpen) {
    emit('closeMenu')
  }
}

const closeLogoutConfirm = (restoreFocus = false) => {
  if (props.loggingOut) return
  logoutConfirmOpen.value = false
  if (restoreFocus) {
    logoutTriggerRef.value?.focus()
  }
}

const toggleLogoutConfirm = () => {
  if (props.loggingOut) return
  const nextOpen = !logoutConfirmOpen.value
  if (nextOpen && props.themePanelOpen) {
    emit('closeThemePanel')
  }
  logoutConfirmOpen.value = nextOpen
}

const handleConfirmLogout = () => {
  if (props.loggingOut) return
  emit('logout')
}

const handleEscapeKey = (event: KeyboardEvent) => {
  if (event.key === 'Tab' && logoutConfirmOpen.value && logoutPopoverRef.value) {
    const focusables = Array.from(
      logoutPopoverRef.value.querySelectorAll<HTMLElement>(
        'button:not([disabled]), [href], [tabindex]:not([tabindex="-1"])',
      ),
    )
    if (focusables.length === 0) return
    const first = focusables[0]!
    const last = focusables[focusables.length - 1]!
    const activeEl = document.activeElement as HTMLElement | null
    if (event.shiftKey) {
      if (!activeEl || activeEl === first || !logoutPopoverRef.value.contains(activeEl)) {
        event.preventDefault()
        last.focus({ preventScroll: true })
      }
    } else if (!activeEl || activeEl === last || !logoutPopoverRef.value.contains(activeEl)) {
      event.preventDefault()
      first.focus({ preventScroll: true })
    }
    return
  }
  if (event.key !== 'Escape') return
  if (logoutConfirmOpen.value) {
    closeLogoutConfirm(true)
    return
  }
  if (props.isMobile && props.isMenuOpen) {
    emit('closeMenu')
  }
}

const handleLogoutPointerDown = (event: PointerEvent) => {
  if (props.loggingOut) return
  const target = event.target as Node | null
  if (target && userAreaRef.value?.contains(target)) return
  logoutConfirmOpen.value = false
}

watch(
  () => (props.isMobile && props.isMenuOpen) || logoutConfirmOpen.value,
  (active) => {
    if (active) {
      document.addEventListener('keydown', handleEscapeKey)
    } else {
      document.removeEventListener('keydown', handleEscapeKey)
    }
  },
  { immediate: true },
)

watch(
  () => props.themePanelOpen,
  (open) => {
    if (open && logoutConfirmOpen.value && !props.loggingOut) {
      logoutConfirmOpen.value = false
    }
  },
)

watch(logoutConfirmOpen, async (open) => {
  if (open) {
    document.addEventListener('pointerdown', handleLogoutPointerDown, true)
    await nextTick()
    if (logoutConfirmOpen.value) {
      logoutCancelBtnRef.value?.ref?.focus()
    }
  } else {
    document.removeEventListener('pointerdown', handleLogoutPointerDown, true)
  }
})

const handleDrawerTransitionEnd = (event: TransitionEvent) => {
  if (event.target !== event.currentTarget || event.propertyName !== 'transform') return
  clearTimeout(drawerCloseTimer)
  drawerCloseTimer = undefined
  isDrawerClosing.value = false
}

watch(
  () => [props.isMobile, props.isMenuOpen] as const,
  ([mobile, open], prev) => {
    clearTimeout(drawerCloseTimer)
    drawerCloseTimer = undefined
    if (!mobile) {
      animateMobileDrawer.value = false
      isDrawerClosing.value = false
      return
    }
    if (open) {
      animateMobileDrawer.value = true
      isDrawerClosing.value = false
      return
    }
    if (prev?.[0] && prev?.[1] && animateMobileDrawer.value) {
      isDrawerClosing.value = true
      drawerCloseTimer = setTimeout(() => {
        isDrawerClosing.value = false
        drawerCloseTimer = undefined
      }, 260)
    } else {
      isDrawerClosing.value = false
    }
  },
  { immediate: true },
)

watch(
  () => [props.isMobile, props.isMenuOpen] as const,
  ([mobile, open]) => {
    if (mobile && !open && !props.loggingOut) {
      logoutConfirmOpen.value = false
    }
  },
)

watch(
  () => route.fullPath,
  () => {
    if (!props.loggingOut) {
      logoutConfirmOpen.value = false
    }
  },
)

watch(
  () => props.loggingOut,
  (next, prev) => {
    if (prev && !next) {
      logoutConfirmOpen.value = false
    }
  },
)

onUnmounted(() => {
  clearTimeout(menuScrollIdleTimer)
  clearTimeout(drawerCloseTimer)
  document.removeEventListener('keydown', handleEscapeKey)
  document.removeEventListener('pointerdown', handleLogoutPointerDown, true)
})

const getAsideElement = (): HTMLElement | null => {
  const el = asideRef.value?.$el as HTMLElement | undefined
  return el && typeof el.focus === 'function' ? el : null
}

const focusNavigation = () => {
  if (!props.isMobile || !props.isMenuOpen) return
  const asideEl = getAsideElement()
  if (!asideEl || asideEl.hasAttribute('inert')) return
  asideEl.focus({ preventScroll: true })
}

const containsElement = (element: Node | null): boolean => {
  const asideEl = getAsideElement()
  return Boolean(
    asideEl && element && typeof asideEl.contains === 'function' && asideEl.contains(element),
  )
}

const closeLogoutIfOpen = () => {
  if (!props.loggingOut) {
    logoutConfirmOpen.value = false
  }
}

defineExpose({ focusNavigation, containsElement, closeLogoutIfOpen })
</script>

<style>
.el-aside {
  --submenu-fade-in: 0.3s;
  --submenu-fade-out: 0.2s;

  background-color: var(--qms-bg-sidebar, #efeff4);
  border-right: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  z-index: var(--qms-z-drawer-scrim);
  display: flex;
  flex-direction: column;
}

#mobile-navigation.mobile-aside:focus-visible {
  outline-offset: -2px;
}

.qms-sidebar-brand {
  position: relative;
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
  position: relative;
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
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease);
}

.qms-sidebar-theme-btn::after,
.qms-sidebar-logout-btn::after {
  content: '';
  position: absolute;
  inset: -3px;
}

.qms-sidebar-palette-icon {
  display: block;
}

@media (hover: hover) {
  .qms-sidebar-theme-btn:hover {
    background: var(--qms-bg-hover, rgba(0, 0, 0, 0.042));
    color: var(--qms-text-primary, var(--el-text-color-primary));
  }
}

.qms-sidebar-theme-btn.is-open {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-sidebar-logout-btn:hover,
.qms-sidebar-logout-btn.is-open {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

.qms-sidebar-logout-icon {
  display: block;
}

.qms-sidebar-theme-btn:active,
.qms-sidebar-logout-btn:active {
  transform: scale(0.92);
}

.qms-sidebar-user {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 14px;
  border-top: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  flex: 0 0 auto;
}

.qms-sidebar-logout-popover {
  position: absolute;
  left: 10px;
  right: 10px;
  bottom: calc(100% + 8px);
  z-index: var(--qms-z-sidebar-popover);
  max-height: calc(100vh - 120px);
  max-height: calc(100dvh - 120px);
  overflow-y: auto;
  padding: 14px;
  border-radius: var(--qms-radius-popover, 14px);
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  background: var(--qms-bg-elevated, var(--qms-bg-surface));
  box-shadow: var(--qms-shadow-pop);
}

.qms-sidebar-logout-popover__title {
  font-size: 13.5px;
  font-weight: 600;
  line-height: 1.4;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.qms-sidebar-logout-popover__desc {
  margin: 5px 0 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-sidebar-logout-popover__actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 12px;
}

.qms-sidebar-logout-popover__actions .el-button + .el-button {
  margin-left: 0;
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
  --el-menu-item-font-size: var(--qms-font-size-nav, 13.5px);

  background-color: transparent;
  border-right: none;
  padding: 4px 10px 10px;
  overflow-y: auto;
  overscroll-behavior: contain;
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
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

.el-aside .el-menu-item > .el-icon,
.el-aside .el-sub-menu__title > .el-icon:not(.el-sub-menu__icon-arrow) {
  margin-right: 7px;
  font-size: 16px;
}

.el-aside .el-sub-menu .el-menu-item {
  font-size: 13px;
}

.qms-menu-item-label {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.qms-menu-badge {
  margin-left: 8px;
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 18px;
  padding: 0 6px;
  border-radius: var(--qms-radius-pill, 999px);
  border: 1px solid var(--qms-success-border, var(--el-color-success-light-7));
  background: var(--qms-success-soft, var(--el-color-success-light-9));
  color: var(--qms-success, var(--el-color-success));
  font-size: 11px;
  font-weight: 600;
  line-height: 1;
  white-space: nowrap;
}

.el-aside .el-menu-item.is-active {
  background-color: var(--qms-nav-active-bg, var(--qms-bg-active, rgba(0, 102, 204, 0.1)));
  color: var(--qms-nav-active-fg, var(--qms-brand, var(--el-color-primary)));
  box-shadow: var(--qms-nav-active-ring, none);
  font-weight: 600;
}

.el-aside .el-menu-item.is-active .qms-menu-badge {
  background: var(
    --qms-nav-active-badge-bg,
    var(--qms-success-soft, var(--el-color-success-light-9))
  );
  color: var(--qms-nav-active-badge-fg, var(--qms-success, var(--el-color-success)));
  border-color: var(
    --qms-nav-active-badge-border,
    var(--qms-success-border, var(--el-color-success-light-7))
  );
}

.el-aside .el-menu-item.is-active:hover {
  background-color: var(--qms-nav-active-bg, var(--qms-bg-active, rgba(0, 102, 204, 0.1)));
  color: var(--qms-nav-active-fg, var(--qms-brand, var(--el-color-primary)));
}

.el-aside.is-menu-scrolling .el-menu-vertical {
  pointer-events: none;
}

.qms-sidebar-help {
  flex: 0 0 auto;
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 6px 10px 8px;
  border-top: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

.qms-sidebar-help-btn {
  display: flex;
  align-items: center;
  gap: 7px;
  width: 100%;
  height: 36px;
  padding: 0 11px;
  border: 0;
  border-radius: var(--qms-radius-control, 10px);
  background: transparent;
  font: inherit;
  font-size: var(--qms-font-size-nav, 13.5px);
  color: var(--qms-text-regular, var(--el-text-color-regular));
  text-align: left;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

@media (hover: hover) {
  .qms-sidebar-help-btn:hover {
    background-color: var(--qms-bg-hover, rgba(0, 0, 0, 0.042));
  }
}

.qms-sidebar-help-btn__icon {
  flex: 0 0 auto;
  font-size: 16px;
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
    visibility: hidden;
    z-index: var(--qms-z-drawer);
  }

  .mobile-aside--animated {
    transition:
      transform 0.22s var(--qms-ease-out, ease),
      visibility 0s linear 0.22s;
  }

  .mobile-aside--closing {
    will-change: transform;
  }

  .mobile-aside-open {
    transform: translateX(0) !important;
    visibility: visible;
    will-change: transform;
    transition-delay: 0s;
  }

  .mobile-overlay {
    position: fixed;
    top: 0;
    left: 0;
    width: 100vw;
    height: 100vh;
    height: 100dvh;
    background-color: var(--qms-scrim, rgba(0, 0, 0, 0.45));
    touch-action: none;
    z-index: var(--qms-z-drawer-scrim);
  }

  .mobile-aside .qms-sidebar-brand {
    padding-top: calc(16px + env(safe-area-inset-top, 0px));
  }

  .mobile-aside .qms-sidebar-user {
    padding-bottom: calc(10px + env(safe-area-inset-bottom, 0px));
  }

  .mobile-aside .qms-sidebar-theme-btn,
  .mobile-aside .qms-sidebar-logout-btn {
    width: 40px;
    height: 40px;
  }

  .mobile-aside .el-menu-vertical {
    --el-menu-level-padding: 32px;
  }

  .mobile-aside .el-menu-item,
  .mobile-aside .el-sub-menu__title {
    height: 44px !important;
    line-height: 44px !important;
    font-size: 14px;
  }

  .mobile-aside .el-sub-menu .el-menu-item {
    font-size: 13.5px;
  }

  .mobile-aside .el-menu-item > .el-icon,
  .mobile-aside .el-sub-menu__title > .el-icon:not(.el-sub-menu__icon-arrow) {
    width: 22px;
    margin-right: 10px;
  }

  .mobile-aside .qms-sidebar-help-btn {
    height: 44px;
    font-size: 14px;
    gap: 10px;
  }

  .mobile-aside .qms-sidebar-help-btn__icon {
    width: 22px;
  }
}

@media (max-width: 768px) and (pointer: coarse) {
  .mobile-aside .qms-sidebar-theme-btn,
  .mobile-aside .qms-sidebar-logout-btn {
    width: 44px;
    height: 44px;
  }
}

@media (max-width: 768px) and (max-height: 500px) and (orientation: landscape) {
  .mobile-aside .qms-sidebar-brand {
    padding: calc(10px + env(safe-area-inset-top, 0px)) 14px 8px;
  }

  .mobile-aside .el-menu-item,
  .mobile-aside .el-sub-menu__title {
    height: 36px !important;
    line-height: 36px !important;
  }

  .mobile-aside .qms-sidebar-help {
    padding-bottom: 4px;
  }

  .mobile-aside .qms-sidebar-help-btn {
    height: 36px;
  }

  .mobile-aside .qms-sidebar-user {
    padding: 6px 14px calc(6px + env(safe-area-inset-bottom, 0px));
  }
}

@media (prefers-reduced-motion: reduce) {
  .mobile-aside,
  .mobile-aside--animated {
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
