<script setup lang="ts">
import { computed, inject, useSlots } from 'vue'
import { formContextKey, type FormItemRule } from 'element-plus'

const props = withDefaults(
  defineProps<{
    label?: string
    labelId?: string
    settingKey?: string
    description?: string
    layout?: 'inline' | 'stacked'
    danger?: boolean
    prop?: string
    rules?: FormItemRule | FormItemRule[]
    error?: string
    required?: boolean
  }>(),
  {
    layout: 'inline',
    danger: false,
    required: undefined,
  },
)

const slots = useSlots()
const formContext = inject(formContextKey, undefined)

const isFormItem = computed(
  () =>
    Boolean(props.prop) ||
    props.rules !== undefined ||
    props.error !== undefined ||
    props.required === true ||
    Boolean(formContext),
)

const hasLabel = computed(() => Boolean(props.label || slots.label))
const hasDescription = computed(() => Boolean(props.description || slots.description))

const rowClasses = computed(() => ({
  'qms-setting-row--stacked': props.layout === 'stacked',
  'qms-setting-row--danger': props.danger,
  'qms-setting-row--has-desc': hasDescription.value,
}))
</script>

<template>
  <el-form-item
    v-if="isFormItem"
    class="qms-setting-row qms-setting-row--grid"
    :class="rowClasses"
    :label="label"
    :prop="prop"
    :rules="rules"
    :error="error"
    :required="required"
    :data-setting-key="settingKey || undefined"
    :data-setting-label="label || undefined"
    label-width=""
  >
    <template v-if="$slots.label || labelId" #label>
      <span v-if="labelId" :id="labelId">
        <slot name="label">{{ label }}</slot>
      </span>
      <slot v-else name="label">{{ label }}</slot>
    </template>

    <div v-if="hasDescription" class="qms-setting-row__desc">
      <slot name="description">{{ description }}</slot>
    </div>

    <div class="qms-setting-row__control">
      <slot />
    </div>

    <div v-if="$slots.extra" class="qms-setting-row__extra">
      <slot name="extra" />
    </div>
  </el-form-item>

  <div
    v-else
    class="qms-setting-row qms-setting-row--grid"
    :class="rowClasses"
    :data-setting-key="settingKey || undefined"
    :data-setting-label="label || undefined"
  >
    <div v-if="hasLabel" :id="labelId" class="qms-setting-row__label">
      <slot name="label">{{ label }}</slot>
    </div>

    <div v-if="hasDescription" class="qms-setting-row__desc">
      <slot name="description">{{ description }}</slot>
    </div>

    <div class="qms-setting-row__control">
      <slot />
    </div>

    <div v-if="$slots.extra" class="qms-setting-row__extra">
      <slot name="extra" />
    </div>
  </div>
</template>
