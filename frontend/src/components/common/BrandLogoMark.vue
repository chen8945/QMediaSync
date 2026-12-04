<script lang="ts">
let brandLogoUid = 0
</script>

<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    size?: number
    radius?: number
  }>(),
  {
    size: 36,
    radius: 10,
  },
)

const instanceUid = ++brandLogoUid
const qGradientId = `qms-q-${instanceUid}`
const cloudGradientId = `qms-cloud-${instanceUid}`

const innerSize = computed(() => Math.round(props.size * 0.88))
const containerStyle = computed(() => ({
  width: `${props.size}px`,
  height: `${props.size}px`,
  borderRadius: `${props.radius}px`,
}))
</script>

<template>
  <span class="qms-brand-logo-mark" :style="containerStyle" aria-hidden="true">
    <svg :width="innerSize" :height="innerSize" viewBox="0 0 64 64" fill="none" aria-hidden="true">
      <defs>
        <linearGradient
          :id="qGradientId"
          x1="12"
          y1="10"
          x2="54"
          y2="52"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0%" stop-color="var(--qms-logo-q-a)" />
          <stop offset="52%" stop-color="var(--qms-logo-q-b)" />
          <stop offset="100%" stop-color="var(--qms-logo-q-c)" />
        </linearGradient>
        <linearGradient
          :id="cloudGradientId"
          x1="30"
          y1="22"
          x2="30"
          y2="37"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0%" stop-color="var(--qms-logo-cloud-a)" />
          <stop offset="100%" stop-color="var(--qms-logo-cloud-b)" />
        </linearGradient>
      </defs>
      <path
        d="M41.5 41.8 A16.5 16.5 0 1 0 30.5 46.0 C37.0 46.0 41.4 45.4 46.4 45.7"
        :stroke="`url(#${qGradientId})`"
        stroke-width="6.3"
        stroke-linecap="round"
      />
      <path
        d="M44.3 39.5 L54.6 45.7 L44.3 51.9 C43.5 52.4 42.5 51.7 42.8 50.8 L44.2 45.7 L42.8 40.6 C42.5 39.7 43.5 39.0 44.3 39.5 Z"
        :fill="`url(#${qGradientId})`"
      />
      <path
        d="M16.9 25.0 A14.4 14.4 0 0 1 42.3 20.4"
        stroke="var(--qms-logo-sheen)"
        stroke-width="1.65"
        stroke-linecap="round"
      />
      <path
        d="M33.2 44.0 C38.2 44.0 41.8 43.7 45.6 43.9"
        stroke="var(--qms-logo-sheen)"
        stroke-width="1.3"
        stroke-linecap="round"
        opacity="0.8"
      />
      <path
        d="M24.0 36.0 H37.0 C39.6 36.0 41.6 34.0 41.6 31.5 C41.6 29.2 39.9 27.3 37.6 27.0 C36.9 24.3 34.4 22.4 31.4 22.4 C28.1 22.4 25.4 24.8 25.0 27.9 C24.6 27.8 24.2 27.8 23.8 27.8 C21.3 27.8 19.4 29.6 19.4 31.9 C19.4 34.2 21.4 36.0 24.0 36.0 Z"
        :fill="`url(#${cloudGradientId})`"
        stroke="var(--qms-logo-cloud-stroke)"
        stroke-width="1.05"
      />
      <path
        d="M28.8 27.2 L34.4 30.4 L28.8 33.6 Z"
        fill="var(--qms-logo-play)"
        stroke="var(--qms-logo-play)"
        stroke-width="1.2"
        stroke-linejoin="round"
      />
    </svg>
  </span>
</template>

<style scoped>
.qms-brand-logo-mark {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  background: var(--qms-icon-bg);
  box-shadow: var(--qms-icon-rim);
}
</style>
