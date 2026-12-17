<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { useDeviceType } from '@/composables/useDeviceType'
import { getPageTitle } from '@/router/pageMeta'

const { error } = defineProps<{ error: Error }>()
const route = useRoute()
const { isMobile } = useDeviceType()
const pageTitle = computed(() => getPageTitle(route.meta))
const reload = () => window.location.reload()
</script>

<template>
  <section class="route-load-error" data-testid="route-load-error" role="alert">
    <h1 v-if="!isMobile" class="route-load-error-title">{{ pageTitle }}</h1>
    <p v-if="error" class="route-load-error-message">页面加载失败</p>
    <button class="route-load-error-retry" type="button" aria-label="重新加载页面" @click="reload">
      重新加载
    </button>
  </section>
</template>

<style scoped>
.route-load-error {
  display: grid;
  min-height: 300px;
  place-content: center;
  justify-items: center;
  gap: 12px;
  padding: 24px 20px;
  border: 1px solid var(--qms-danger-border, var(--el-color-danger-light-7));
  border-radius: var(--qms-radius-card, 18px);
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  text-align: center;
}

.route-load-error-title {
  margin: 0;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-size: var(--qms-font-size-page-title, 20px);
  text-wrap: balance;
}

.route-load-error-message {
  margin: 0;
  font-size: var(--qms-font-size-body, 14px);
  color: var(--qms-danger, var(--el-color-danger));
}

.route-load-error-retry {
  min-height: var(--qms-control-height, 36px);
  padding: 8px 14px;
  border: 0;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  color: var(--qms-on-brand, var(--el-color-white));
  cursor: pointer;
  font: inherit;
  font-size: var(--qms-font-size-control, 14px);
  touch-action: manipulation;
  user-select: none;
}

@media (max-width: 768px) {
  .route-load-error-retry {
    min-height: 44px;
    padding: 10px 18px;
  }
}

.route-load-error-retry:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: 2px;
}

@media (max-width: 768px) {
  .route-load-error {
    padding: 20px 16px;
  }

  .route-load-error-title {
    display: none;
  }
}
</style>
