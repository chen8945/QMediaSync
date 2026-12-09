<script setup lang="ts">
withDefaults(
  defineProps<{
    // 页面内部已有独立卡片时，只保留布局容器，不重复绘制边框和背景。
    flush?: boolean
  }>(),
  { flush: false },
)
</script>

<template>
  <section class="console-surface" :class="{ 'console-surface--flush': flush }">
    <slot />
  </section>
</template>
