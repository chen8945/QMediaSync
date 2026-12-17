<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    text: string
    /** 末尾至少保留的字符数（除扩展名外额外保留部分字符，便于辨识同系列文件） */
    tailChars?: number
  }>(),
  {
    tailChars: 4,
  },
)

const splitParts = computed(() => {
  const value = props.text ?? ''
  if (value.length <= props.tailChars + 6) {
    return { head: value, tail: '' }
  }
  const lastDot = value.lastIndexOf('.')
  // 识别常见扩展名（1~8 字符，不含路径分隔符）
  const hasExt =
    lastDot > 0 &&
    lastDot < value.length - 1 &&
    value.length - lastDot <= 9 &&
    !/[/\\]/.test(value.slice(lastDot))
  const extLen = hasExt ? value.length - lastDot : 0
  const keepTail = Math.min(value.length - 4, extLen + props.tailChars)
  if (keepTail <= 0) {
    return { head: value, tail: '' }
  }
  return {
    head: value.slice(0, value.length - keepTail),
    tail: value.slice(value.length - keepTail),
  }
})
</script>

<template>
  <span class="qms-mid-trunc">
    <span class="qms-mid-trunc__head">{{ splitParts.head }}</span>
    <span v-if="splitParts.tail" class="qms-mid-trunc__tail">{{ splitParts.tail }}</span>
  </span>
</template>

<style scoped>
.qms-mid-trunc {
  display: inline-flex;
  align-items: baseline;
  max-width: 100%;
  min-width: 0;
  vertical-align: bottom;
}

.qms-mid-trunc__head {
  flex: 0 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.qms-mid-trunc__tail {
  flex-shrink: 0;
  white-space: nowrap;
}
</style>
