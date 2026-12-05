<template>
  <div class="mobile-header qms-mobile-header">
    <div class="left-section">
      <button
        type="button"
        class="menu-toggle"
        :aria-label="isMenuOpen ? '关闭菜单' : '打开菜单'"
        :aria-expanded="isMenuOpen"
        aria-controls="mobile-navigation"
        @click="emit('toggleMenu')"
      >
        <el-icon :size="16" aria-hidden="true">
          <Menu />
        </el-icon>
      </button>
      <h1 class="page-title">{{ title }}</h1>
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
        <el-icon :size="16" aria-hidden="true">
          <User />
        </el-icon>
      </button>
      <div v-if="userMenuOpen" class="user-menu-popover">
        <div class="user-menu-identity">{{ username || '用户' }}</div>
        <div class="user-menu-divider" aria-hidden="true" />
        <div v-if="!confirmingLogout" role="menu" aria-label="用户菜单">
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
          <div class="user-menu-confirm__title">确认退出登录？</div>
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
              确认退出
            </el-button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { nextTick, onUnmounted, ref, useTemplateRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import type { ButtonInstance } from 'element-plus'
import { Menu, User } from '@element-plus/icons-vue'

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
  logout: []
}>()

const route = useRoute()
const userMenuRef = useTemplateRef<HTMLElement>('userMenuRef')
const userBtnRef = useTemplateRef<HTMLButtonElement>('userBtnRef')
const logoutCancelBtnRef = useTemplateRef<ButtonInstance>('logoutCancelBtnRef')
const userMenuOpen = ref(false)
const confirmingLogout = ref(false)

const closeUserMenu = (restoreFocus = false) => {
  if (props.loggingOut) return
  userMenuOpen.value = false
  confirmingLogout.value = false
  if (restoreFocus) {
    userBtnRef.value?.focus()
  }
}

const cancelLogoutConfirm = () => {
  if (props.loggingOut) return
  confirmingLogout.value = false
  userBtnRef.value?.focus()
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

const handleKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape') {
    closeUserMenu(true)
  }
}

const handlePointerDown = (event: PointerEvent) => {
  const target = event.target as Node | null
  if (target && userMenuRef.value?.contains(target)) return
  closeUserMenu()
}

watch(userMenuOpen, (open) => {
  if (open) {
    document.addEventListener('keydown', handleKeydown)
    document.addEventListener('pointerdown', handlePointerDown, true)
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

onUnmounted(() => {
  document.removeEventListener('keydown', handleKeydown)
  document.removeEventListener('pointerdown', handlePointerDown, true)
})
</script>

<style scoped>
.mobile-header {
  position: sticky;
  top: 0;
  z-index: 20;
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

.left-section {
  display: flex;
  align-items: center;
  min-width: 0;
  flex: 1 1 auto;
}

.menu-toggle,
.user-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 auto;
  width: 30px;
  height: 30px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background-color: var(--qms-bg-grouped, var(--el-fill-color));
  color: var(--qms-text-regular, var(--el-text-color-regular));
  cursor: pointer;
  transition: transform 80ms ease;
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
  font-size: 17px;
  font-weight: 600;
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
  z-index: 900;
  min-width: 176px;
  padding: 6px;
  border-radius: 14px;
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  background: var(--qms-bg-surface, var(--el-bg-color));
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
    padding: 8px 12px;
    margin: -10px -10px 8px -10px;
  }

  .page-title {
    font-size: 16px;
  }
}

@media (max-width: 768px) and (max-height: 500px) and (orientation: landscape) {
  .mobile-header {
    padding: 6px 12px;
    margin: -8px -8px 8px -8px;
  }
}
</style>
