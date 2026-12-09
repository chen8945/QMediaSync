<script setup lang="ts">
defineProps<{
  title: string
  description?: string
}>()
</script>

<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>{{ title }}</h1>
      <p v-if="description">{{ description }}</p>
    </div>
    <div v-if="$slots.actions" class="console-actions">
      <slot name="actions" />
    </div>
  </div>
</template>
