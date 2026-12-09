<script setup lang="ts">
withDefaults(
  defineProps<{
    panel?: boolean
  }>(),
  { panel: false },
)
</script>

<template>
  <div class="console-card" :class="{ 'console-panel': panel }">
    <slot />
  </div>
</template>
