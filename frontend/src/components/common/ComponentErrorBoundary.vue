<template>
  <slot v-if="!capturedError" />
  <section
    v-else
    class="qms-card qms-error-boundary"
    data-testid="component-error-boundary"
    role="alert"
  >
    <component :is="isMobile ? 'h2' : 'h1'" class="qms-error-boundary__title">
      页面渲染出现异常
    </component>
    <p class="qms-error-boundary__desc">当前视图渲染时发生意外错误，请尝试重试或返回首页继续使用</p>
    <div class="qms-error-boundary__actions">
      <el-button type="primary" @click="handleRetry">重试</el-button>
      <el-button @click="handleHome">返回首页</el-button>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onErrorCaptured, ref, watch } from 'vue'
import { useDeviceType } from '@/composables/useDeviceType'

const { isMobile } = useDeviceType()

const props = withDefaults(
  defineProps<{
    resetKey?: string | number
  }>(),
  {
    resetKey: undefined,
  },
)

const emit = defineEmits<{
  retry: []
  home: []
}>()

const capturedError = ref<Error | null>(null)

const reset = () => {
  capturedError.value = null
}

onErrorCaptured((error, _instance, info) => {
  console.error('[ComponentErrorBoundary]', error, info)
  capturedError.value = error instanceof Error ? error : new Error(String(error))
  return false
})

watch(
  () => props.resetKey,
  () => {
    reset()
  },
)

const handleRetry = () => {
  reset()
  emit('retry')
}

const handleHome = () => {
  emit('home')
}

defineExpose({
  reset,
})
</script>

<style scoped>
.qms-error-boundary {
  display: grid;
  justify-items: center;
  place-content: center;
  min-height: 280px;
  padding: 28px 20px;
  text-align: center;
  border: 1px solid var(--qms-danger-border, var(--el-color-danger-light-7));
  background: var(--qms-bg-surface, var(--el-bg-color));
}

.qms-error-boundary__title {
  margin: 0;
  font-size: 18px;
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  text-wrap: balance;
}

.qms-error-boundary__desc {
  margin: 10px 0 18px;
  max-width: 440px;
  font-size: 13.5px;
  line-height: 1.6;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-error-boundary__actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: center;
  gap: 10px;
}

.qms-error-boundary__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}
</style>
