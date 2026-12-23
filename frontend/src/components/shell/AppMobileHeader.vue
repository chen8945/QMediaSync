<template>
  <div class="mobile-header qms-mobile-header">
    <div class="left-section">
      <button
        ref="menuToggleRef"
        type="button"
        class="menu-toggle"
        :aria-label="isMenuOpen ? '关闭菜单' : '打开菜单'"
        :aria-expanded="isMenuOpen"
        aria-controls="mobile-navigation"
        @click="emit('toggleMenu')"
      >
        <el-icon :size="15" aria-hidden="true">
          <Menu />
        </el-icon>
      </button>
      <h1 class="page-title">{{ title }}</h1>
    </div>

    <div class="right-section">
      <div ref="actionsSlotRef" class="mobile-header-actions">
        <button
          v-if="canOpenQuickJump && openQuickJump"
          type="button"
          class="qms-mobile-header-action qms-mobile-header-action--icon-only qms-mobile-header-search"
          aria-label="快速跳转与设置搜索"
          data-testid="mobile-header-quick-jump"
          @click="openQuickJump"
        >
          <el-icon :size="15" aria-hidden="true">
            <Search />
          </el-icon>
        </button>
      </div>
      <div ref="userMenuRef" class="user-menu">
        <button
          ref="userBtnRef"
          type="button"
          class="user-btn"
          aria-label="打开用户菜单"
          aria-haspopup="menu"
          :aria-expanded="userMenuOpen"
          @click="toggleUserMenu"
        >
          <el-icon :size="15" aria-hidden="true">
            <User />
          </el-icon>
        </button>
        <Transition name="qms-pop">
          <div v-if="userMenuOpen" ref="userMenuPopoverRef" class="user-menu-popover">
            <div class="user-menu-identity">{{ username || '用户' }}</div>
            <div class="user-menu-divider" aria-hidden="true" />
            <div v-if="!confirmingLogout" role="menu" aria-label="用户菜单">
              <button
                ref="userMenuFirstItemRef"
                type="button"
                class="user-menu-item"
                role="menuitem"
                data-testid="mobile-menu-runtime-log"
                @click="handleOpenRuntimeLog"
              >
                <el-icon :size="15" aria-hidden="true"><Document /></el-icon>
                <span>运行日志</span>
              </button>
              <button
                type="button"
                class="user-menu-item"
                role="menuitem"
                data-testid="mobile-menu-toggle-dark"
                @click="handleToggleDark($event)"
              >
                <el-icon :size="15" aria-hidden="true">
                  <Sunny v-if="isDark" />
                  <Moon v-else />
                </el-icon>
                <span>{{ isDark ? '切换为浅色外观' : '切换为深色外观' }}</span>
              </button>
              <button
                type="button"
                class="user-menu-item"
                role="menuitem"
                data-testid="mobile-menu-appearance"
                @click="handleOpenThemePanel"
              >
                <el-icon :size="15" aria-hidden="true"><Setting /></el-icon>
                <span>外观与主题</span>
              </button>
              <div class="user-menu-divider" aria-hidden="true" />
              <button
                type="button"
                class="user-menu-item user-menu-item--danger"
                role="menuitem"
                @click="confirmingLogout = true"
              >
                退出登录
              </button>
            </div>
            <div
              v-else
              class="user-menu-confirm"
              role="alertdialog"
              aria-modal="false"
              aria-label="确认退出登录"
            >
              <div class="user-menu-confirm__title">退出当前登录？</div>
              <div class="user-menu-confirm__actions">
                <el-button
                  ref="logoutCancelBtnRef"
                  size="small"
                  :disabled="loggingOut"
                  @click="cancelLogoutConfirm"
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
          </div>
        </Transition>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { inject, nextTick, onBeforeUnmount, onUnmounted, ref, useTemplateRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import type { ButtonInstance } from 'element-plus'
import { Document, Menu, Moon, Search, Setting, Sunny, User } from '@element-plus/icons-vue'
import { useAppearance } from '@/composables/useAppearance'
import { mobileHeaderActionsKey } from '@/composables/useMobileHeaderTarget'
import { useQuickJumpTrigger } from '@/composables/useQuickJumpTrigger'
import type { ThemeTransitionOrigin } from '@/theme/appearance'

const props = withDefaults(
  defineProps<{
    title: string
    username: string
    isMenuOpen: boolean
    loggingOut?: boolean
  }>(),
  {
    loggingOut: false,
  },
)

const emit = defineEmits<{
  toggleMenu: []
  openRuntimeLog: [triggerEl: HTMLElement | null]
  openThemePanel: [triggerEl: HTMLElement | null]
  logout: []
}>()

const route = useRoute()
const { isDark, toggleDark } = useAppearance()
const { canOpenQuickJump, openQuickJump } = useQuickJumpTrigger()
const actionsSlotRef = useTemplateRef<HTMLElement>('actionsSlotRef')
const injectedHeaderActionsTarget = inject(mobileHeaderActionsKey, null)
const userMenuRef = useTemplateRef<HTMLElement>('userMenuRef')
const menuToggleRef = useTemplateRef<HTMLButtonElement>('menuToggleRef')
const userBtnRef = useTemplateRef<HTMLButtonElement>('userBtnRef')
const userMenuPopoverRef = useTemplateRef<HTMLElement>('userMenuPopoverRef')
const userMenuFirstItemRef = useTemplateRef<HTMLButtonElement>('userMenuFirstItemRef')
const logoutCancelBtnRef = useTemplateRef<ButtonInstance>('logoutCancelBtnRef')
const userMenuOpen = ref(false)
const confirmingLogout = ref(false)
let registeredActionsEl: HTMLElement | null = null

watch(
  actionsSlotRef,
  (el) => {
    if (!injectedHeaderActionsTarget) return
    if (el) {
      registeredActionsEl = el
      injectedHeaderActionsTarget.value = el
    } else if (registeredActionsEl && injectedHeaderActionsTarget.value === registeredActionsEl) {
      injectedHeaderActionsTarget.value = null
      registeredActionsEl = null
    }
  },
  { immediate: true },
)

const closeUserMenu = (restoreFocus = false) => {
  if (props.loggingOut) return
  userMenuOpen.value = false
  confirmingLogout.value = false
  if (restoreFocus) {
    userBtnRef.value?.focus()
  }
}

const cancelLogoutConfirm = async () => {
  if (props.loggingOut) return
  confirmingLogout.value = false
  await nextTick()
  if (userMenuOpen.value && !confirmingLogout.value) {
    userMenuFirstItemRef.value?.focus({ preventScroll: true })
  }
}

const toggleUserMenu = () => {
  if (props.loggingOut) return
  userMenuOpen.value = !userMenuOpen.value
  if (!userMenuOpen.value) {
    confirmingLogout.value = false
  }
}

const handleConfirmLogout = () => {
  if (props.loggingOut) return
  emit('logout')
}

const handleOpenRuntimeLog = () => {
  closeUserMenu(false)
  emit('openRuntimeLog', userBtnRef.value)
}

const handleToggleDark = (event: MouseEvent) => {
  const origin: ThemeTransitionOrigin | undefined =
    event.clientX || event.clientY ? { x: event.clientX, y: event.clientY } : undefined
  toggleDark(origin)
  closeUserMenu(true)
}

const handleOpenThemePanel = () => {
  closeUserMenu(false)
  emit('openThemePanel', userBtnRef.value)
}

const handleKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape') {
    closeUserMenu(true)
    return
  }
  if (event.key === 'Tab' && userMenuOpen.value && userMenuPopoverRef.value) {
    const focusables = Array.from(
      userMenuPopoverRef.value.querySelectorAll<HTMLElement>(
        'button:not([disabled]), [href], [tabindex]:not([tabindex="-1"])',
      ),
    )
    if (focusables.length === 0) return
    const first = focusables[0]!
    const last = focusables[focusables.length - 1]!
    const activeEl = document.activeElement as HTMLElement | null
    if (event.shiftKey) {
      if (!activeEl || activeEl === first || !userMenuPopoverRef.value.contains(activeEl)) {
        event.preventDefault()
        last.focus({ preventScroll: true })
      }
    } else if (!activeEl || activeEl === last || !userMenuPopoverRef.value.contains(activeEl)) {
      event.preventDefault()
      first.focus({ preventScroll: true })
    }
  }
}

const handlePointerDown = (event: PointerEvent) => {
  const target = event.target as Node | null
  if (target && userMenuRef.value?.contains(target)) return
  closeUserMenu()
}

watch(userMenuOpen, async (open) => {
  if (open) {
    document.addEventListener('keydown', handleKeydown)
    document.addEventListener('pointerdown', handlePointerDown, true)
    await nextTick()
    if (userMenuOpen.value && !confirmingLogout.value) {
      userMenuFirstItemRef.value?.focus({ preventScroll: true })
    }
  } else {
    confirmingLogout.value = false
    document.removeEventListener('keydown', handleKeydown)
    document.removeEventListener('pointerdown', handlePointerDown, true)
  }
})

watch(confirmingLogout, async (confirming) => {
  if (!confirming) return
  await nextTick()
  if (userMenuOpen.value && confirmingLogout.value) {
    logoutCancelBtnRef.value?.ref?.focus()
  }
})

watch(
  () => props.isMenuOpen,
  (open) => {
    if (open && !props.loggingOut) {
      userMenuOpen.value = false
      confirmingLogout.value = false
    }
  },
)

watch(
  () => route.fullPath,
  () => {
    if (!props.loggingOut) {
      userMenuOpen.value = false
      confirmingLogout.value = false
    }
  },
)

watch(
  () => props.loggingOut,
  (next, prev) => {
    if (prev && !next) {
      userMenuOpen.value = false
      confirmingLogout.value = false
    }
  },
)

onBeforeUnmount(() => {
  if (
    injectedHeaderActionsTarget &&
    registeredActionsEl &&
    injectedHeaderActionsTarget.value === registeredActionsEl
  ) {
    injectedHeaderActionsTarget.value = null
  }
  registeredActionsEl = null
})

onUnmounted(() => {
  document.removeEventListener('keydown', handleKeydown)
  document.removeEventListener('pointerdown', handlePointerDown, true)
})

const focusMenuToggle = () => {
  const el = menuToggleRef.value
  if (!el || typeof el.focus !== 'function') return
  el.focus({ preventScroll: true })
}

const getMenuToggleElement = (): HTMLElement | null => menuToggleRef.value

defineExpose({ focusMenuToggle, getMenuToggleElement })
</script>

<style scoped>
.mobile-header {
  position: relative;
  z-index: var(--qms-z-header);
  flex: 0 0 auto;
  display: flex;
  min-width: 0;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  background-color: var(--qms-bg-surface, var(--el-bg-color));
  padding: calc(10px + env(safe-area-inset-top, 0px)) max(14px, env(safe-area-inset-right, 0px))
    10px max(14px, env(safe-area-inset-left, 0px));
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

.left-section {
  display: flex;
  align-items: center;
  min-width: 0;
  flex: 1 1 auto;
}

.right-section {
  display: flex;
  align-items: center;
  gap: 6px;
  flex: 0 0 auto;
}

.mobile-header-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex: 0 0 auto;
}

.mobile-header-actions:empty {
  display: none;
}

.mobile-header-actions :deep(.qms-mobile-header-action) {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 32px;
  padding: 0 12px;
  border: 1px solid var(--qms-brand-border, var(--el-color-primary-light-7));
  border-radius: var(--qms-radius-pill, 999px);
  background-color: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  font: inherit;
  font-size: var(--qms-font-size-control-sm, 12px);
  font-weight: 500;
  line-height: 1;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    border-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease);
}

.mobile-header-actions :deep(.qms-mobile-header-action)::after {
  content: '';
  position: absolute;
  inset: -5px 0;
}

.mobile-header-actions
  :deep(
    .qms-mobile-header-action:not(.qms-mobile-header-action--icon-only):not(
        .qms-mobile-header-action--primary
      ):hover:not(:disabled)
  ),
.mobile-header-actions
  :deep(
    .qms-mobile-header-action:not(.qms-mobile-header-action--icon-only):not(
        .qms-mobile-header-action--primary
      ):focus-visible:not(:disabled)
  ) {
  background-color: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  border-color: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  color: var(--qms-on-brand, #ffffff);
}

.mobile-header-actions :deep(.qms-mobile-header-action.is-active) {
  background-color: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  border-color: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  color: var(--qms-on-brand, #ffffff);
}

.mobile-header-actions :deep(.qms-mobile-header-action--icon-only) {
  width: 32px;
  height: 32px;
  padding: 0;
  gap: 0;
  border-radius: 50%;
  border-color: var(--qms-border-subtle, var(--el-border-color-lighter));
  background-color: var(--qms-bg-grouped, var(--el-fill-color));
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.mobile-header-actions :deep(.qms-mobile-header-action--icon-only)::after {
  inset: -5px;
}

@media (hover: hover) {
  .mobile-header-actions
    :deep(
      .qms-mobile-header-action--icon-only:not(.is-active):not(
          .qms-mobile-header-action--primary
        ):hover:not(:disabled)
    ) {
    background-color: var(--qms-brand-soft, var(--el-color-primary-light-9));
    border-color: var(--qms-brand-border, var(--el-color-primary-light-7));
    color: var(--qms-brand, var(--el-color-primary));
  }
}

.mobile-header-actions
  :deep(
    .qms-mobile-header-action--icon-only:not(.is-active):not(
        .qms-mobile-header-action--primary
      ):focus-visible:not(:disabled)
  ) {
  background-color: var(--qms-brand-soft, var(--el-color-primary-light-9));
  border-color: var(--qms-brand-border, var(--el-color-primary-light-7));
  color: var(--qms-brand, var(--el-color-primary));
}

.mobile-header-actions :deep(.qms-mobile-header-action--icon-only.is-active) {
  background-color: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  border-color: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  color: var(--qms-on-brand, #ffffff);
}

.mobile-header-actions :deep(.qms-mobile-header-action--primary) {
  background-color: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  border-color: transparent;
  color: var(--qms-on-brand, #ffffff);
}

@media (hover: hover) {
  .mobile-header-actions :deep(.qms-mobile-header-action--primary:hover:not(:disabled)) {
    background-color: var(
      --qms-brand-solid-hover,
      var(--qms-brand-hover, var(--el-color-primary-light-3))
    );
    border-color: transparent;
    color: var(--qms-on-brand, #ffffff);
  }
}

.mobile-header-actions :deep(.qms-mobile-header-action--primary:focus-visible:not(:disabled)) {
  background-color: var(
    --qms-brand-solid-hover,
    var(--qms-brand-hover, var(--el-color-primary-light-3))
  );
  border-color: transparent;
  color: var(--qms-on-brand, #ffffff);
}

.mobile-header-actions :deep(.qms-mobile-header-action:active:not(:disabled)) {
  transform: scale(0.95);
}

.mobile-header-actions :deep(.qms-mobile-header-action--primary:active:not(:disabled)) {
  background-color: var(
    --qms-brand-solid-active,
    var(--qms-brand-active, var(--el-color-primary-dark-2))
  );
  border-color: transparent;
  color: var(--qms-on-brand, #ffffff);
  transform: scale(0.94);
}

.mobile-header-actions :deep(.qms-mobile-header-action:disabled) {
  opacity: 0.55;
  cursor: not-allowed;
}

.menu-toggle,
.user-btn {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 auto;
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background-color: var(--qms-bg-grouped, var(--el-fill-color));
  color: var(--qms-text-regular, var(--el-text-color-regular));
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease);
}

.menu-toggle::after,
.user-btn::after {
  content: '';
  position: absolute;
  inset: -5px;
}

.menu-toggle {
  margin-right: 10px;
}

.menu-toggle:hover,
.user-btn:hover {
  background-color: var(--qms-bg-track, var(--el-fill-color-dark));
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.menu-toggle:active,
.user-btn:active {
  transform: scale(0.92);
}

.page-title {
  min-width: 0;
  margin: 0;
  font-size: var(--qms-font-size-page-title, 16.5px);
  font-weight: 600;
  line-height: 1.3;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  flex: 1 1 auto;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.user-menu {
  position: relative;
  flex: 0 0 auto;
}

.user-menu-popover {
  position: absolute;
  top: calc(100% + 6px);
  right: 0;
  z-index: var(--qms-z-header-popover);
  min-width: 188px;
  max-width: calc(100vw - 24px);
  padding: 6px;
  border-radius: var(--qms-radius-popover, 14px);
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  background: var(--qms-bg-elevated, var(--qms-bg-surface));
  box-shadow: var(--qms-shadow-pop);
}

.user-menu-identity {
  padding: 8px 10px;
  font-size: 13px;
  font-weight: 500;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.user-menu-divider {
  height: 1px;
  margin: 4px 6px;
  background: var(--qms-hairline, var(--el-border-color-lighter));
}

.user-menu-item {
  display: flex;
  width: 100%;
  align-items: center;
  gap: 8px;
  min-height: 44px;
  padding: 8px 10px;
  border: 0;
  border-radius: var(--qms-radius-control, 10px);
  background: transparent;
  font: inherit;
  font-size: 13px;
  font-weight: 500;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  text-align: left;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

@media (hover: hover) {
  .user-menu-item:hover:not(.user-menu-item--danger) {
    background: var(--qms-bg-hover, rgba(0, 0, 0, 0.042));
  }
}

.user-menu-item--danger {
  color: var(--qms-danger, var(--el-color-danger));
}

.user-menu-item--danger:hover {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
}

.user-menu-confirm {
  padding: 6px 8px 4px;
}

.user-menu-confirm__title {
  font-size: 13px;
  font-weight: 600;
  line-height: 1.4;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.user-menu-confirm__actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 10px;
}

.user-menu-confirm__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (min-width: 769px) {
  .mobile-header {
    display: none;
  }
}

@media (max-width: 480px) {
  .mobile-header {
    padding: calc(8px + env(safe-area-inset-top, 0px)) max(12px, env(safe-area-inset-right, 0px))
      8px max(12px, env(safe-area-inset-left, 0px));
  }
}

@media (max-width: 360px) {
  .right-section {
    gap: 6px;
  }

  .mobile-header-actions {
    gap: 5px;
  }
}

@media (max-width: 768px) and (max-height: 500px) and (orientation: landscape) {
  .mobile-header {
    padding: calc(6px + env(safe-area-inset-top, 0px)) max(12px, env(safe-area-inset-right, 0px))
      6px max(12px, env(safe-area-inset-left, 0px));
  }

  .menu-toggle,
  .user-btn {
    width: 30px;
    height: 30px;
  }

  .mobile-header-actions :deep(.qms-mobile-header-action) {
    height: 30px;
  }

  .mobile-header-actions :deep(.qms-mobile-header-action--icon-only) {
    width: 30px;
    height: 30px;
  }
}
</style>
