<script setup lang="ts">
import { computed } from 'vue'
import type { Placement } from 'element-plus'

const props = withDefaults(
  defineProps<{
    visible: boolean
    virtualRef?: HTMLElement | null
    content?: string
    placement?: Placement
    enterable?: boolean
    appendTo?: string | HTMLElement
    popperClass?: string
  }>(),
  {
    virtualRef: null,
    content: '',
    placement: 'top',
    enterable: false,
    appendTo: 'body',
    popperClass: '',
  },
)

defineSlots<{
  content?: () => unknown
}>()

const popperOptions = {
  strategy: 'fixed',
  modifiers: [
    { name: 'preventOverflow', options: { padding: 12 } },
    { name: 'flip', options: { padding: 12 } },
  ],
}

const resolvedPopperClass = computed(() =>
  props.popperClass ? `qms-contained-tooltip ${props.popperClass}` : 'qms-contained-tooltip',
)
</script>

<template>
  <el-tooltip
    :visible="visible"
    :virtual-ref="virtualRef ?? undefined"
    virtual-triggering
    :persistent="false"
    :enterable="enterable"
    :content="content"
    :placement="placement"
    :popper-class="resolvedPopperClass"
    :popper-options="popperOptions"
    :append-to="appendTo"
  >
    <template v-if="$slots.content" #content>
      <slot name="content" />
    </template>
  </el-tooltip>
</template>
