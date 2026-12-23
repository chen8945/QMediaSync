<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    text: string
    /** 末尾至少保留的字符数（除扩展名外额外保留部分字符，便于辨识同系列文件） */
    tailChars?: number
    /** filename：优先保扩展名与尾部特征；balanced：首尾对称均分居中截断（适合目录路径） */
    mode?: 'filename' | 'balanced'
  }>(),
  {
    tailChars: 15,
    mode: 'filename',
  },
)

const splitParts = computed(() => {
  const value = props.text ?? ''
  const chars = Array.from(value)
  if (props.mode === 'balanced') {
    if (chars.length <= 10) {
      return { head: value, tail: '' }
    }
    const cutIndex = Math.ceil(chars.length / 2)
    return {
      head: chars.slice(0, cutIndex).join(''),
      tail: chars.slice(cutIndex).join(''),
    }
  }
  if (chars.length <= props.tailChars + 6) {
    return { head: value, tail: '' }
  }
  const lastDot = chars.lastIndexOf('.')
  // 识别常见扩展名（1~8 字符，不含路径分隔符）
  const extSlice = lastDot > 0 ? chars.slice(lastDot) : []
  const hasExt =
    lastDot > 0 &&
    lastDot < chars.length - 1 &&
    extSlice.length <= 9 &&
    !extSlice.some((ch) => ch === '/' || ch === '\\')
  const extLen = hasExt ? extSlice.length : 0
  const keepTail = Math.min(Math.floor(chars.length / 2), extLen + props.tailChars)
  if (keepTail <= 0) {
    return { head: value, tail: '' }
  }
  const cutIndex = chars.length - keepTail
  return {
    head: chars.slice(0, cutIndex).join(''),
    tail: chars.slice(cutIndex).join(''),
  }
})
</script>

<template>
  <span :class="['qms-mid-trunc', { 'is-balanced': mode === 'balanced' }]">
    <span class="qms-mid-trunc__head">{{ splitParts.head }}</span>
    <span v-if="splitParts.tail" class="qms-mid-trunc__tail"
      ><bdi v-if="mode === 'balanced'" dir="ltr">{{ splitParts.tail }}</bdi
      ><template v-else>{{ splitParts.tail }}</template></span
    >
  </span>
</template>

<style scoped>
.qms-mid-trunc {
  display: inline-flex;
  align-items: baseline;
  max-width: 100%;
  min-width: 0;
  overflow: hidden;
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

.qms-mid-trunc.is-balanced .qms-mid-trunc__tail {
  flex: 0 1 auto;
  min-width: 0;
  overflow: hidden;
  direction: rtl;
  text-align: left;
  text-overflow: clip;
}

.qms-mid-trunc.is-balanced .qms-mid-trunc__tail > bdi {
  unicode-bidi: isolate;
}
</style>
