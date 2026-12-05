<script setup lang="ts">
import { computed, useSlots } from 'vue'

const props = defineProps<{
  title?: string
  description?: string
}>()

const slots = useSlots()

const hasHeader = computed(() =>
  Boolean(props.title || props.description || slots.title || slots.description || slots.actions),
)
</script>

<template>
  <section class="qms-setting-group">
    <header v-if="hasHeader" class="qms-setting-group__header">
      <div class="qms-setting-group__heading">
        <h2 v-if="title || $slots.title" class="qms-setting-group__title">
          <slot name="title">{{ title }}</slot>
        </h2>
        <p v-if="description || $slots.description" class="qms-setting-group__desc">
          <slot name="description">{{ description }}</slot>
        </p>
      </div>
      <div v-if="$slots.actions" class="qms-setting-group__actions">
        <slot name="actions" />
      </div>
    </header>
    <div class="qms-card qms-setting-group__card">
      <slot />
    </div>
  </section>
</template>
