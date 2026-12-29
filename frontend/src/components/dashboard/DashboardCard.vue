<script setup lang="ts">
import { computed, type Component } from 'vue'

export type DashboardCardIconTone = 'brand' | 'teal' | 'neutral'
export type DashboardCardVariant = 'default' | 'sm'

const props = withDefaults(
  defineProps<{
    title: string
    subtitle?: string
    icon?: Component
    iconTone?: DashboardCardIconTone
    variant?: DashboardCardVariant
    loading?: boolean
    ariaLabel?: string
  }>(),
  {
    subtitle: '',
    icon: undefined,
    iconTone: 'brand',
    variant: 'default',
    loading: false,
    ariaLabel: undefined,
  },
)

const trimmedSubtitle = computed(() => props.subtitle.trim())
</script>

<template>
  <section
    v-loading="loading && !$slots.skeleton"
    class="qms-dashboard-card"
    :class="[
      variant === 'sm' ? 'qms-card-sm' : 'qms-card',
      `qms-dashboard-card--tone-${iconTone}`,
      { 'qms-dashboard-card--with-subtitle': Boolean(trimmedSubtitle || $slots.subtitle) },
    ]"
    :aria-label="ariaLabel || title"
    :aria-busy="loading || undefined"
  >
    <header class="qms-dashboard-card__header">
      <div class="qms-dashboard-card__title-wrap">
        <span v-if="icon || $slots.icon" class="qms-dashboard-card__icon" aria-hidden="true">
          <slot name="icon">
            <el-icon><component :is="icon" /></el-icon>
          </slot>
        </span>
        <div class="qms-dashboard-card__copy">
          <h2 class="qms-dashboard-card__title">{{ title }}</h2>
          <p v-if="trimmedSubtitle && !$slots.subtitle" class="qms-dashboard-card__subtitle">
            {{ trimmedSubtitle }}
          </p>
          <slot v-else-if="$slots.subtitle" name="subtitle" />
        </div>
      </div>
      <slot name="header-extra" />
    </header>
    <slot v-if="loading && $slots.skeleton" name="skeleton" />
    <slot v-else />
  </section>
</template>

<style scoped>
/* 统一使用 :where(...) 压低内部权重，保证用户自定义 CSS 无需 !important 即可直接覆盖。 */
:where(.qms-dashboard-card) {
  display: flex;
  flex-direction: column;
  min-width: 0;
  padding: var(--qms-dashboard-card-padding, 16px 18px);
}

:where(.qms-dashboard-card__header) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  margin-bottom: var(--qms-dashboard-card-header-gap, 10px);
}

:where(.qms-dashboard-card--with-subtitle) :where(.qms-dashboard-card__header) {
  margin-bottom: var(--qms-dashboard-card-header-gap-lg, 12px);
}

:where(.qms-dashboard-card__title-wrap) {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

:where(.qms-dashboard-card--with-subtitle) :where(.qms-dashboard-card__title-wrap) {
  gap: 10px;
}

:where(.qms-dashboard-card__icon) {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border-radius: var(--qms-radius-control, 10px);
  font-size: 15px;
  flex-shrink: 0;
}

:where(.qms-dashboard-card--with-subtitle) :where(.qms-dashboard-card__icon) {
  width: 32px;
  height: 32px;
  font-size: 17px;
}

:where(.qms-dashboard-card--tone-brand) :where(.qms-dashboard-card__icon) {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

:where(.qms-dashboard-card--tone-teal) :where(.qms-dashboard-card__icon) {
  background: var(--qms-teal-soft, var(--el-color-success-light-9));
  color: var(--qms-teal, var(--el-color-success));
}

:where(.qms-dashboard-card--tone-neutral) :where(.qms-dashboard-card__icon) {
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

:where(.qms-dashboard-card__copy) {
  min-width: 0;
}

:where(.qms-dashboard-card__title) {
  margin: 0;
  font-family: var(--qms-font-display, var(--qms-font-sans));
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  line-height: 1.3;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  text-wrap: balance;
}

:where(.qms-dashboard-card__subtitle),
:where(.qms-dashboard-card__copy) :deep(:where(.qms-dashboard-card__subtitle)) {
  margin: 2px 0 0;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.4;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

@media (max-width: 768px) {
  :where(.qms-dashboard-card) {
    padding: var(--qms-dashboard-card-padding-mobile, var(--qms-dashboard-card-padding, 14px 16px));
  }

  :where(.qms-dashboard-card__icon) {
    width: 26px;
    height: 26px;
    font-size: 14px;
  }

  :where(.qms-dashboard-card--with-subtitle) :where(.qms-dashboard-card__icon) {
    width: 30px;
    height: 30px;
    font-size: 16px;
  }
}
</style>
