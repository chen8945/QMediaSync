<script lang="ts">
export interface CronPresetExample {
  expr: string
  desc: string
}

export const DEFAULT_CRON_PRESET_EXAMPLES: readonly CronPresetExample[] = [
  { expr: '0 0 * * *', desc: '每天 0 点执行' },
  { expr: '0 */6 * * *', desc: '每 6 小时执行一次' },
  { expr: '0 2 * * *', desc: '每天凌晨 2 点执行' },
  { expr: '0 0 * * 0', desc: '每周日 0 点执行' },
]
</script>

<script setup lang="ts">
import CopyTextButton from '@/components/common/CopyTextButton.vue'

withDefaults(
  defineProps<{
    modelValue: string
    placeholder?: string
    disabled?: boolean
    clearable?: boolean
    inputClass?: string
    times?: readonly (string | number)[]
    timesLoading?: boolean
    timesLabel?: string
    examples?: readonly CronPresetExample[]
    examplesLabel?: string
  }>(),
  {
    placeholder: '输入 Cron 表达式，如：0 2 * * *',
    disabled: false,
    clearable: false,
    inputClass: 'setting-short-input',
    times: () => [],
    timesLoading: false,
    timesLabel: '下 5 次执行时间：',
    examples: undefined,
    examplesLabel: '常用示例：',
  },
)

const emit = defineEmits<{
  'update:modelValue': [value: string]
  blur: [event: FocusEvent]
  change: [value: string]
}>()

defineSlots<{
  // 替换默认输入框，例如带预设的 CronSelector；预览与帮助区域保持一致。
  input?: () => unknown
  help?: () => unknown
}>()
</script>

<template>
  <div class="qms-cron-preview">
    <slot name="input">
      <el-input
        :model-value="modelValue"
        :placeholder="placeholder"
        :disabled="disabled"
        :clearable="clearable"
        :spellcheck="false"
        autocomplete="off"
        autocapitalize="off"
        autocorrect="off"
        :class="inputClass || 'setting-short-input'"
        @update:model-value="emit('update:modelValue', $event)"
        @blur="emit('blur', $event)"
        @change="emit('change', String($event))"
      />
    </slot>

    <div v-if="examples?.length || times.length > 0 || $slots.help" class="qms-cron-preview__help">
      <slot name="help" />

      <div v-if="examples?.length" class="qms-cron-preview__examples">
        <p class="qms-cron-preview__heading">{{ examplesLabel }}</p>
        <ul
          class="qms-code-example-list qms-code-example-list--with-action qms-cron-preview__example-list"
        >
          <li
            v-for="item in examples"
            :key="item.expr"
            class="qms-code-example-row qms-cron-preview__example-item"
          >
            <code class="qms-mono qms-code-example-code qms-cron-preview__code">{{
              item.expr
            }}</code>
            <span class="qms-code-example-desc">{{ item.desc }}</span>
            <CopyTextButton
              :text="item.expr"
              icon-only
              :aria-label="`复制 Cron 示例 ${item.expr}`"
              size="small"
            />
          </li>
        </ul>
      </div>

      <div v-if="times.length > 0" class="qms-cron-preview__times">
        <p class="qms-cron-preview__heading">{{ timesLabel }}</p>
        <div v-loading="timesLoading" class="qms-cron-preview__times-list">
          <el-tag
            v-for="(time, index) in times"
            :key="index"
            type="info"
            size="small"
            class="qms-tabular"
          >
            {{ time }}
          </el-tag>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.qms-cron-preview {
  display: flex;
  flex-direction: column;
  width: 100%;
  min-width: 0;
}

.qms-cron-preview__help {
  margin-top: 8px;
  font-size: 12.5px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  line-height: 1.55;
}

.qms-cron-preview__heading {
  margin: 0 0 6px;
  font-weight: 600;
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.qms-cron-preview__times {
  margin-top: 10px;
  padding: 10px 12px;
  border-radius: var(--qms-radius-control, 10px);
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
}

.qms-cron-preview__times-list {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
</style>
