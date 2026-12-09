<script setup lang="ts">
import { computed } from 'vue'

import type { ConsoleStatusType } from './types'

const props = withDefaults(
  defineProps<{
    type?: ConsoleStatusType
    label?: string
  }>(),
  { type: 'idle', label: '' },
)

const statusLabels: Record<ConsoleStatusType, string> = {
  running: '运行中',
  queued: '排队中',
  failed: '失败',
  idle: '空闲',
  done: '已完成',
}

const text = computed(() => props.label || statusLabels[props.type])
</script>

<template>
  <span class="console-status" :class="type">{{ text }}</span>
</template>
