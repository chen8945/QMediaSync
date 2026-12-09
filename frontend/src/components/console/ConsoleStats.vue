<script setup lang="ts">
import type { ConsoleStatItem } from './types'

defineProps<{
  items: readonly ConsoleStatItem[]
}>()
</script>

<template>
  <section class="console-stats">
    <div v-for="item in items" :key="item.label" class="console-card console-stat">
      <div class="console-stat-k">{{ item.label }}</div>
      <div class="console-stat-v">{{ item.prefix || '' }}{{ item.value }}</div>
      <div v-if="item.hint" class="console-stat-s">
        <span v-if="item.trend" class="console-trend-up">{{ item.hint }}</span>
        <span v-else>{{ item.hint }}</span>
      </div>
    </div>
  </section>
</template>
