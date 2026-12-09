<script setup lang="ts">
import { computed } from 'vue'

import type { ConsoleLogEntry } from './types'

const props = withDefaults(
  defineProps<{
    title: string
    entries: readonly ConsoleLogEntry[]
    limit?: number
    defaultScope?: string
    emptyText?: string
  }>(),
  { limit: 3, defaultScope: 'app', emptyText: '暂无日志' },
)

const visibleEntries = computed(() => props.entries.slice(-props.limit))
const subtitle = computed(() => `app.log · 最近 ${props.limit} 条`)
</script>

<template>
  <section class="console-card console-panel console-log-panel">
    <div class="console-panel-head">
      <div>
        <div class="console-panel-title">{{ title }}</div>
        <div class="console-panel-sub">{{ subtitle }}</div>
      </div>
      <slot name="actions" />
    </div>
    <div class="console-log-body">
      <div v-if="!visibleEntries.length" class="console-empty">{{ emptyText }}</div>
      <div v-for="(log, index) in visibleEntries" :key="index" class="console-log-line">
        <span class="console-log-time">{{ log.time }}</span
        ><span class="console-log-level" :class="log.level">{{ log.level.toUpperCase() }}</span
        ><span class="console-log-scope">{{ log.scope || defaultScope }}</span
        ><span class="console-log-msg">{{ log.message }}</span>
      </div>
    </div>
  </section>
</template>
