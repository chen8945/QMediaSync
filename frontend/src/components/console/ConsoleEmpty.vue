<script setup lang="ts">
withDefaults(
  defineProps<{
    text?: string
    illustration?: boolean
    imageSize?: number
  }>(),
  { text: '暂无数据', illustration: false, imageSize: undefined },
)
</script>

<template>
  <div v-if="illustration" class="console-empty console-empty--illustrated">
    <el-empty :description="text" :image-size="imageSize">
      <template v-if="$slots.icon" #image>
        <slot name="icon" />
      </template>
      <slot />
    </el-empty>
  </div>
  <div v-else class="console-empty">{{ text }}</div>
</template>
