<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { useDeviceType } from '@/composables/useDeviceType'
import { getPageTitle } from '@/router/pageMeta'

const route = useRoute()
const { isMobile } = useDeviceType()
const pageTitle = computed(() => getPageTitle(route.meta))
</script>

<template>
  <section
    class="route-loading"
    data-testid="route-loading"
    role="status"
    aria-live="polite"
    aria-busy="true"
  >
    <header class="route-loading-header">
      <h1 v-if="!isMobile" class="route-loading-title">{{ pageTitle }}</h1>
      <span class="route-loading-status"
        ><span class="route-loading-spinner qms-spin" aria-hidden="true" />加载中…</span
      >
    </header>
    <div class="route-loading-skeleton" aria-hidden="true">
      <span v-for="index in 5" :key="index" class="route-loading-skeleton-row" />
    </div>
  </section>
</template>

<style scoped>
.route-loading {
  min-height: 360px;
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-card, 18px);
  background: var(--qms-bg-surface, var(--el-bg-color));
  animation: qms-fade-in var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out) 150ms both;
}

.route-loading-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 24px;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

.route-loading-title {
  margin: 0;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-size: var(--qms-font-size-page-title, 20px);
  font-weight: 600;
  text-wrap: balance;
}

.route-loading-status {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-sub, 13px);
}

.route-loading-spinner {
  width: 15px;
  height: 15px;
  border: 2px solid var(--qms-brand-border, var(--el-color-primary-light-7));
  border-top-color: var(--qms-brand, var(--el-color-primary));
  border-radius: 50%;
}

.route-loading-skeleton {
  display: grid;
  gap: 16px;
  padding: 24px;
  animation: route-loading-breath 1.8s var(--qms-ease-in-out, ease-in-out) 300ms infinite;
}

.route-loading-skeleton-row {
  display: block;
  height: 42px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
}

@keyframes route-loading-breath {
  0%,
  100% {
    opacity: 1;
  }

  50% {
    opacity: 0.65;
  }
}

@media (max-width: 768px) {
  .route-loading-header {
    justify-content: center;
    padding: 16px;
  }

  .route-loading-title {
    display: none;
  }

  .route-loading-skeleton {
    gap: 12px;
    padding: 16px;
  }
}
</style>
