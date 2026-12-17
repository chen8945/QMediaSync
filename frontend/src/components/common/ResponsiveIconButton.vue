<script setup lang="ts">
import { computed, type Component } from 'vue'

const props = withDefaults(
  defineProps<{
    icon: Component
    label: string
    type?: 'primary' | 'success' | 'warning' | 'danger' | 'info' | ''
    size?: 'small' | 'default' | 'large'
    loading?: boolean
    disabled?: boolean
    isMobile?: boolean
    mobileIconOnly?: boolean
  }>(),
  {
    type: '',
    size: 'default',
    loading: false,
    disabled: false,
    isMobile: false,
    mobileIconOnly: true,
  },
)

const emit = defineEmits<{
  click: [event: MouseEvent]
}>()

const iconOnly = computed(() => props.isMobile && props.mobileIconOnly)

function handleClick(event: MouseEvent) {
  emit('click', event)
}
</script>

<template>
  <el-button
    :type="type || undefined"
    :size="size"
    :loading="loading"
    :disabled="disabled"
    :aria-label="iconOnly ? label : undefined"
    class="responsive-icon-button"
    :class="{ 'responsive-icon-button--icon-only': iconOnly }"
    @click="handleClick"
  >
    <template v-if="!loading" #icon>
      <component :is="icon" aria-hidden="true" />
    </template>
    <template v-if="!iconOnly" #default>
      <span class="responsive-icon-button__label">{{ label }}</span>
    </template>
  </el-button>
</template>

<style scoped>
.responsive-icon-button {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  touch-action: manipulation;
  user-select: none;
}

.responsive-icon-button--icon-only {
  width: var(--qms-control-height, 32px);
  height: var(--qms-control-height, 32px);
  padding: 0;
}

.responsive-icon-button--icon-only.el-button--small {
  width: var(--qms-control-height-sm, 28px);
  height: var(--qms-control-height-sm, 28px);
}

.responsive-icon-button--icon-only.el-button--small::after {
  content: '';
  position: absolute;
  inset: -2px;
}

@media (max-width: 768px) {
  .responsive-icon-button--icon-only,
  .responsive-icon-button--icon-only.el-button--small {
    width: 36px;
    height: 36px;
  }

  .responsive-icon-button--icon-only::after,
  .responsive-icon-button--icon-only.el-button--small::after {
    content: '';
    position: absolute;
    inset: -4px;
  }
}

@media (max-width: 768px) and (pointer: coarse) {
  .responsive-icon-button--icon-only,
  .responsive-icon-button--icon-only.el-button--small {
    width: 40px;
    height: 40px;
  }

  .responsive-icon-button--icon-only::after,
  .responsive-icon-button--icon-only.el-button--small::after {
    inset: -2px;
  }
}
</style>
