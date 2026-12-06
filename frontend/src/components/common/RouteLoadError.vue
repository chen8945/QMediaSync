<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { getPageTitle } from '@/router/pageMeta'

const { error } = defineProps<{ error: Error }>()
const route = useRoute()
const pageTitle = computed(() => getPageTitle(route.meta))
const reload = () => window.location.reload()
</script>

<template>
  <section class="route-load-error" data-testid="route-load-error" role="alert">
    <h1 class="route-load-error-title">{{ pageTitle }}</h1>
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
  border: 1px solid var(--qms-danger-border, var(--el-color-danger-light-7));
  border-radius: 8px;
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
}

.route-load-error-title {
  margin: 0;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-size: 20px;
}

.route-load-error-message {
  margin: 0;
  color: var(--qms-danger, var(--el-color-danger));
}

.route-load-error-retry {
  padding: 9px 14px;
  border: 0;
  border-radius: 4px;
  background: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  color: var(--qms-on-brand, var(--el-color-white));
  cursor: pointer;
  font: inherit;
}

.route-load-error-retry:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: 2px;
}

@media (max-width: 768px) {
  .route-load-error-title {
    display: none;
  }
}
</style>
