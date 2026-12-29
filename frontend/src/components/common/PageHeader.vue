<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { Search } from '@element-plus/icons-vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { isMacPlatform, useQuickJumpTrigger } from '@/composables/useQuickJumpTrigger'
import {
  getPageDescription,
  getPageIcon,
  getPageTitle,
  getPageVariant,
  type PageHeaderVariant,
} from '@/router/pageMeta'
import { getIconComponent } from './iconRegistry'

const props = defineProps<{
  title?: string
  description?: string
  icon?: string
  variant?: PageHeaderVariant
  actionsPosition?: 'start' | 'end'
  actionsLayout?: 'inline' | 'stacked'
  showIdentityOnMobile?: boolean
}>()

defineSlots<{
  actions?: () => unknown
  stats?: () => unknown
}>()

const route = useRoute()
const { isMobile } = useDeviceType()
const { canOpenQuickJump, openQuickJump } = useQuickJumpTrigger()

const showQuickJumpTrigger = computed(
  () => !isMobile.value && canOpenQuickJump.value && Boolean(openQuickJump),
)
const isMac = isMacPlatform()
const quickJumpShortcutText = isMac ? '⌘ K' : 'Ctrl K'
const quickJumpAriaLabel = isMac
  ? '快速跳转与设置搜索 (Command + K)'
  : '快速跳转与设置搜索 (Ctrl + K)'

const handleOpenQuickJump = () => {
  openQuickJump?.()
}

const resolvedTitle = computed(() => (props.title?.trim() ? props.title : getPageTitle(route.meta)))
const resolvedDescription = computed(() =>
  props.description?.trim() ? props.description : getPageDescription(route.meta),
)
const resolvedIcon = computed(() =>
  props.icon !== undefined ? props.icon.trim() : getPageIcon(route.meta) || route.meta.icon,
)
const resolvedVariant = computed(() => props.variant ?? getPageVariant(route.meta))
const resolvedActionsPosition = computed(() => props.actionsPosition ?? 'end')
const resolvedActionsLayout = computed(() => props.actionsLayout ?? 'inline')
const titleIcon = computed(() => getIconComponent(resolvedIcon.value))

const headerClasses = computed(() => [
  `qms-page-header--${resolvedVariant.value}`,
  `qms-page-header--actions-${resolvedActionsPosition.value}`,
  `qms-page-header--actions-layout-${resolvedActionsLayout.value}`,
  {
    'qms-page-header--show-identity-mobile': props.showIdentityOnMobile,
  },
])
</script>

<template>
  <section
    class="qms-page-header"
    :class="[
      headerClasses,
      {
        'qms-page-header--with-aside': Boolean($slots.actions || $slots.stats),
        'qms-page-header--with-actions': Boolean($slots.actions),
        'qms-page-header--with-stats': Boolean($slots.stats),
      },
    ]"
    data-testid="page-header"
  >
    <div class="qms-page-header__top">
      <div class="qms-page-header__main">
        <div class="qms-page-header__identity">
          <span v-if="resolvedIcon" class="qms-page-header__icon" aria-hidden="true">
            <el-icon><component :is="titleIcon" /></el-icon>
          </span>
          <div class="qms-page-header__copy">
            <component
              :is="isMobile && showIdentityOnMobile ? 'h2' : 'h1'"
              class="qms-page-header__title"
            >
              {{ resolvedTitle }}
            </component>
            <p v-if="resolvedDescription" class="qms-page-header__description">
              {{ resolvedDescription }}
            </p>
          </div>
        </div>
      </div>

      <div v-if="$slots.actions || showQuickJumpTrigger" class="qms-page-header__actions">
        <button
          v-if="showQuickJumpTrigger"
          type="button"
          class="qms-page-header__quick-jump"
          :aria-label="quickJumpAriaLabel"
          :title="`快速跳转与设置搜索 (${quickJumpShortcutText})`"
          data-testid="page-header-quick-jump"
          @click="handleOpenQuickJump"
        >
          <span class="qms-page-header__quick-jump-main" aria-hidden="true">
            <el-icon class="qms-page-header__quick-jump-icon" :size="14">
              <Search />
            </el-icon>
            <span class="qms-page-header__quick-jump-label">搜索</span>
          </span>
          <kbd class="qms-page-header__quick-jump-kbd" aria-hidden="true">
            {{ quickJumpShortcutText }}
          </kbd>
        </button>
        <slot name="actions" />
      </div>
    </div>

    <div v-if="$slots.stats" class="qms-page-header__stats">
      <slot name="stats" />
    </div>
  </section>
</template>

<style scoped>
.qms-page-header {
  width: 100%;
  margin-bottom: 20px;
  padding: 0;
  border-bottom: 0;
  background: transparent;
  box-sizing: border-box;
}

.qms-page-header--with-stats {
  margin-bottom: 20px;
}

.qms-page-header__top {
  display: flex;
  align-items: center;
  gap: 20px;
}

.qms-page-header__main {
  min-width: 0;
  flex: 1 1 auto;
}

.qms-page-header__identity {
  display: flex;
  min-width: 0;
  align-items: flex-start;
  gap: 10px;
}

.qms-page-header__icon {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 26px;
  border-radius: 0;
  background: transparent;
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 20px;
}

.qms-page-header__copy {
  min-width: 0;
}

.qms-page-header__title {
  margin: 0;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-family: var(--qms-font-display, var(--qms-font-sans));
  font-size: var(--qms-font-size-page-title, 20px);
  font-weight: var(--qms-display-weight, 600);
  letter-spacing: var(--qms-display-tracking, -0.015em);
  line-height: 1.3;
  text-wrap: balance;
  overflow-wrap: anywhere;
}

.qms-page-header__description {
  max-width: 760px;
  margin: 3px 0 0;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-caption, 12.5px);
  line-height: 1.45;
  overflow-wrap: anywhere;
}

.qms-page-header__stats {
  display: flex;
  width: 100%;
  min-width: 0;
  align-self: flex-start;
  align-items: flex-start;
  justify-content: flex-start;
  margin-top: 12px;
}

.qms-page-header__actions {
  display: flex;
  min-width: 0;
  flex: 0 1 auto;
  max-width: 100%;
  align-items: center;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
}

.qms-page-header__quick-jump {
  display: inline-flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  min-width: 156px;
  height: var(--qms-control-height, 32px);
  padding: 0 6px 0 12px;
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-bg-surface, var(--el-bg-color));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font: inherit;
  font-size: var(--qms-font-size-control-sm, 12.5px);
  line-height: 1;
  white-space: nowrap;
  cursor: pointer;
  flex-shrink: 0;
  box-sizing: border-box;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    border-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out);
}

.qms-page-header__quick-jump:hover,
.qms-page-header__quick-jump:focus-visible {
  border-color: var(--qms-brand-border, var(--el-color-primary-light-7));
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-page-header__quick-jump:active {
  transform: scale(0.97);
}

.qms-page-header__quick-jump-main {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.qms-page-header__quick-jump-icon {
  flex-shrink: 0;
  color: inherit;
}

.qms-page-header__quick-jump-label {
  color: inherit;
  font-weight: 400;
  line-height: 1;
}

.qms-page-header__quick-jump-kbd {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  height: 20px;
  padding: 0 7px;
  border-radius: var(--qms-radius-pill, 999px);
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-family: var(--qms-font-sans, inherit);
  font-size: 11px;
  font-weight: 500;
  letter-spacing: 0.01em;
  line-height: 1;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    border-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out);
}

.qms-page-header__quick-jump:hover .qms-page-header__quick-jump-kbd,
.qms-page-header__quick-jump:focus-visible .qms-page-header__quick-jump-kbd {
  border-color: var(--qms-brand-border, var(--el-color-primary-light-7));
  background: var(--qms-bg-surface, var(--el-bg-color));
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-page-header--actions-layout-stacked .qms-page-header__quick-jump {
  order: 99;
  margin-left: auto;
}

.qms-page-header__actions :deep(.header-actions) {
  margin-top: 0;
}

.qms-page-header--actions-start .qms-page-header__top {
  align-items: flex-start;
  justify-content: flex-start;
}

.qms-page-header--actions-start .qms-page-header__main {
  order: 2;
}

.qms-page-header--actions-start .qms-page-header__identity {
  min-width: 0;
}

.qms-page-header--actions-start .qms-page-header__actions {
  order: 1;
  justify-content: flex-start;
}

.qms-page-header--actions-layout-stacked .qms-page-header__top {
  flex-direction: column;
  align-items: stretch;
  gap: 8px;
}

.qms-page-header--actions-layout-stacked .qms-page-header__actions {
  order: 1;
  justify-content: flex-start;
}

.qms-page-header--actions-layout-stacked .qms-page-header__actions :deep(.el-button.is-link) {
  padding-left: 0;
  padding-right: 0;
  height: auto;
  font-size: 13px;
}

.qms-page-header--actions-layout-stacked .qms-page-header__main {
  order: 2;
}

.qms-page-header--compact {
  margin-bottom: 12px;
}

.qms-page-header--management .qms-page-header__top {
  gap: 16px;
}

.qms-page-header--settings,
.qms-page-header--detail {
  margin-bottom: 16px;
}

@media (max-width: 768px) {
  .qms-page-header__quick-jump {
    display: none;
  }

  .qms-page-header:not(.qms-page-header--with-aside) {
    display: none;
  }

  .qms-page-header--with-aside {
    margin-bottom: 12px;
    padding: 0;
  }

  .qms-page-header__top {
    flex-direction: column;
    align-items: stretch;
    gap: 8px;
  }

  .qms-page-header__main {
    display: none;
    width: 100%;
    flex: none;
  }

  .qms-page-header.qms-page-header--show-identity-mobile {
    display: block;
  }

  .qms-page-header.qms-page-header--show-identity-mobile .qms-page-header__main {
    display: block;
  }

  .qms-page-header__icon {
    width: 18px;
    height: 22px;
    font-size: 18px;
  }

  .qms-page-header__actions {
    order: -1;
    width: 100%;
    flex: none;
    justify-content: flex-start;
    align-items: flex-start;
    padding-top: 0;
  }

  .qms-page-header--actions-end .qms-page-header__actions {
    padding-top: 0;
  }

  .qms-page-header.qms-page-header--show-identity-mobile .qms-page-header__actions {
    order: 0;
  }

  .qms-page-header__actions > :deep(*) {
    width: auto;
  }

  .qms-page-header__actions :deep(.header-actions) {
    margin-top: 0;
  }

  .qms-page-header__stats {
    width: 100%;
    margin-top: 0;
  }

  .qms-page-header--with-actions .qms-page-header__stats,
  .qms-page-header--show-identity-mobile .qms-page-header__stats {
    margin-top: 8px;
  }

  .qms-page-header--compact {
    margin-bottom: 8px;
  }

  .qms-page-header__actions :deep(.el-button) {
    max-width: 100%;
  }

  .qms-page-header--actions-start .qms-page-header__actions {
    width: 100%;
    justify-content: flex-start;
    padding-top: 0;
  }

  .qms-page-header--actions-start .qms-page-header__main {
    order: 0;
  }

  .qms-page-header.qms-page-header--actions-layout-stacked .qms-page-header__actions {
    order: 1;
  }

  .qms-page-header.qms-page-header--actions-layout-stacked .qms-page-header__main {
    order: 2;
  }
}

@media (prefers-reduced-motion: reduce) {
  .qms-page-header__quick-jump,
  .qms-page-header__quick-jump-kbd {
    transition: none;
  }
}
</style>
