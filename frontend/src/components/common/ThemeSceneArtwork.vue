<script setup lang="ts">
import { onUnmounted, ref, useId, watch } from 'vue'
import type { BuiltinThemeId } from '@/theme/registry'

const props = withDefaults(
  defineProps<{
    themeId: BuiltinThemeId
    layout?: 'banner' | 'stage'
    animated?: boolean
  }>(),
  {
    layout: 'banner',
    animated: false,
  },
)

const uid = useId()
const beamGradId = `qms-art-beam-${uid}`
const dotPatternId = `qms-art-dots-${uid}`
const gridPatternId = `qms-art-grid-${uid}`

const isDocumentHidden = ref(typeof document !== 'undefined' ? document.hidden : false)

const handleVisibilityChange = () => {
  if (typeof document === 'undefined') return
  isDocumentHidden.value = document.hidden
}

const detachVisibilityListener = () => {
  if (typeof document === 'undefined') return
  document.removeEventListener('visibilitychange', handleVisibilityChange)
}

watch(
  () => props.animated,
  (active) => {
    if (typeof document === 'undefined') return
    if (active) {
      isDocumentHidden.value = document.hidden
      document.addEventListener('visibilitychange', handleVisibilityChange)
    } else {
      detachVisibilityListener()
      isDocumentHidden.value = false
    }
  },
  { immediate: true },
)

onUnmounted(detachVisibilityListener)
</script>

<template>
  <!-- 登录页方形展板构图：主体严格居中留白，永不裁切 -->
  <template v-if="layout === 'stage'">
    <svg
      v-if="themeId === 'cinema-amber'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 400 400"
      preserveAspectRatio="xMidYMid meet"
      aria-hidden="true"
    >
      <defs>
        <linearGradient :id="beamGradId" x1="0.2" y1="0" x2="0.85" y2="1">
          <stop offset="0%" stop-color="#f0a83e" stop-opacity="0.3" />
          <stop offset="65%" stop-color="#f0a83e" stop-opacity="0.06" />
          <stop offset="100%" stop-color="#f0a83e" stop-opacity="0" />
        </linearGradient>
      </defs>
      <g :class="{ 'qms-art-beam': animated }">
        <polygon points="150,0 320,0 260,360 60,360" :fill="`url(#${beamGradId})`" />
      </g>
      <g fill="rgba(255,220,175,0.14)">
        <rect x="348" y="42" width="22" height="14" rx="3" />
        <rect x="348" y="80" width="22" height="14" rx="3" />
        <rect x="348" y="118" width="22" height="14" rx="3" />
        <rect x="348" y="156" width="22" height="14" rx="3" />
        <rect x="348" y="194" width="22" height="14" rx="3" />
        <rect x="348" y="232" width="22" height="14" rx="3" />
        <rect x="348" y="270" width="22" height="14" rx="3" />
      </g>
      <g stroke="rgba(240,168,62,0.36)" fill="none" stroke-width="1.5">
        <circle cx="196" cy="184" r="96" />
        <g :class="{ 'qms-art-spin': animated }">
          <circle cx="196" cy="184" r="64" stroke-dasharray="5 6" />
        </g>
        <circle cx="196" cy="184" r="30" fill="rgba(240,168,62,0.14)" />
      </g>
      <polygon points="187,171 213,184 187,197" fill="#f0a83e" opacity="0.92" />
    </svg>

    <svg
      v-else-if="themeId === 'obsidian-emerald'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 400 400"
      preserveAspectRatio="xMidYMid meet"
      aria-hidden="true"
    >
      <g fill="none" stroke="#34d399">
        <g :class="{ 'qms-art-pulse': animated }">
          <circle cx="200" cy="184" r="56" stroke-width="1.4" />
        </g>
        <g :class="{ 'qms-art-pulse-delay': animated }">
          <circle cx="200" cy="184" r="56" stroke-width="1.2" />
        </g>
        <circle cx="200" cy="184" r="98" stroke-opacity="0.22" stroke-width="1.1" />
        <g :class="{ 'qms-art-spin': animated }">
          <circle
            cx="200"
            cy="184"
            r="138"
            stroke-opacity="0.16"
            stroke-width="1.1"
            stroke-dasharray="5 7"
          />
        </g>
      </g>
      <path
        d="M44 236 Q128 176 200 184 T356 132"
        fill="none"
        stroke="rgba(52,211,153,0.46)"
        stroke-width="1.6"
      />
      <circle cx="200" cy="184" r="6" fill="#34d399" />
      <circle cx="118" cy="204" r="3.5" fill="#6ee7b7" />
      <circle cx="286" cy="162" r="3.5" fill="#2dd4bf" />
    </svg>

    <svg
      v-else-if="themeId === 'starlight'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 400 400"
      preserveAspectRatio="xMidYMid meet"
      aria-hidden="true"
    >
      <g :class="{ 'qms-art-breathe': animated }">
        <circle cx="218" cy="168" r="70" fill="rgba(217,130,43,0.18)" />
      </g>
      <g :class="{ 'qms-art-float': animated }" fill="none" stroke="#0f685c" stroke-linecap="round">
        <path d="M308 32 Q242 152 174 282" stroke-width="2.4" stroke-opacity="0.4" />
        <path d="M332 76 Q272 176 218 296" stroke-width="1.5" stroke-opacity="0.26" />
        <path
          d="M224 162 Q166 156 132 188 Q182 192 224 162 Z"
          fill="rgba(15,104,92,0.19)"
          stroke="none"
        />
        <path
          d="M262 118 Q308 94 336 114 Q296 140 262 118 Z"
          fill="rgba(15,104,92,0.25)"
          stroke="none"
        />
        <path
          d="M196 216 Q148 220 118 254 Q166 248 196 216 Z"
          fill="rgba(15,104,92,0.15)"
          stroke="none"
        />
      </g>
      <path
        d="M52 292 Q156 264 256 286 T352 272"
        fill="none"
        stroke="rgba(62,50,34,0.12)"
        stroke-width="1.1"
      />
    </svg>

    <svg
      v-else-if="themeId === 'studio-paper'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 400 400"
      preserveAspectRatio="xMidYMid meet"
      aria-hidden="true"
    >
      <rect
        x="110"
        y="94"
        width="180"
        height="180"
        fill="none"
        stroke="#18181b"
        stroke-width="1.5"
        opacity="0.26"
      />
      <g :class="{ 'qms-art-breathe': animated }">
        <rect x="148" y="132" width="104" height="104" fill="#18181b" opacity="0.08" />
      </g>
      <g :class="{ 'qms-art-float': animated }">
        <circle cx="200" cy="184" r="38" fill="#18181b" opacity="0.88" />
        <line
          x1="84"
          y1="184"
          x2="316"
          y2="184"
          stroke="#18181b"
          stroke-width="1"
          stroke-dasharray="4 4"
          opacity="0.36"
        />
        <line
          x1="200"
          y1="68"
          x2="200"
          y2="300"
          stroke="#18181b"
          stroke-width="1"
          stroke-dasharray="4 4"
          opacity="0.36"
        />
      </g>
    </svg>

    <svg
      v-else-if="themeId === 'dark'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 400 400"
      preserveAspectRatio="xMidYMid meet"
      aria-hidden="true"
    >
      <g fill="none" stroke="#52a6ff">
        <ellipse
          cx="200"
          cy="184"
          rx="144"
          ry="54"
          transform="rotate(-18 200 184)"
          stroke-opacity="0.26"
          stroke-width="1.3"
        />
        <ellipse
          cx="200"
          cy="184"
          rx="94"
          ry="34"
          transform="rotate(-18 200 184)"
          stroke-opacity="0.44"
          stroke-width="1.2"
        />
        <g :class="{ 'qms-art-pulse': animated }">
          <circle cx="200" cy="184" r="42" stroke-opacity="0.52" stroke-width="1.2" />
        </g>
      </g>
      <g :class="{ 'qms-art-float': animated }">
        <circle
          cx="200"
          cy="184"
          r="14"
          fill="rgba(82,166,255,0.24)"
          stroke="#52a6ff"
          stroke-width="1.5"
        />
        <circle cx="102" cy="216" r="4" fill="#64d2ff" />
        <circle cx="298" cy="150" r="4.5" fill="#9b99ff" />
      </g>
    </svg>

    <svg
      v-else
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 400 400"
      preserveAspectRatio="xMidYMid meet"
      aria-hidden="true"
    >
      <g :class="{ 'qms-art-beam': animated }">
        <circle cx="236" cy="146" r="112" fill="rgba(0,112,243,0.11)" />
        <circle cx="148" cy="224" r="78" fill="rgba(8,108,122,0.08)" />
      </g>
      <g fill="none" stroke="#005ec2" stroke-opacity="0.24" stroke-width="1.35">
        <path d="M44 248 C126 154, 246 134, 356 188" />
        <path d="M68 286 C152 194, 266 174, 366 226" stroke-dasharray="5 6" />
      </g>
      <g :class="{ 'qms-art-float': animated }">
        <rect
          x="124"
          y="144"
          width="152"
          height="84"
          rx="20"
          fill="rgba(255,255,255,0.84)"
          stroke="rgba(0,94,194,0.22)"
          stroke-width="1.2"
        />
        <circle cx="162" cy="186" r="16" fill="rgba(0,94,194,0.14)" />
        <polygon points="157,179 170,186 157,193" fill="#005ec2" />
        <rect x="192" y="175" width="60" height="8" rx="4" fill="rgba(17,36,66,0.24)" />
        <rect x="192" y="191" width="40" height="6" rx="3" fill="rgba(17,36,66,0.14)" />
      </g>
    </svg>
  </template>

  <!-- 画廊 5:2 宽幅构图：主体位于右侧，左侧留给微缩字形样本 -->
  <template v-else>
    <svg
      v-if="themeId === 'cinema-amber'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 500 240"
      preserveAspectRatio="xMidYMid slice"
      aria-hidden="true"
    >
      <defs>
        <linearGradient :id="beamGradId" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0%" stop-color="#f0a83e" stop-opacity="0.34" />
          <stop offset="65%" stop-color="#f0a83e" stop-opacity="0.06" />
          <stop offset="100%" stop-color="#f0a83e" stop-opacity="0" />
        </linearGradient>
      </defs>
      <g :class="{ 'qms-art-beam': animated }">
        <polygon points="350,-20 520,-20 300,260 150,260" :fill="`url(#${beamGradId})`" />
      </g>
      <g fill="rgba(255,220,175,0.14)">
        <rect x="458" y="18" width="22" height="14" rx="3" />
        <rect x="458" y="52" width="22" height="14" rx="3" />
        <rect x="458" y="86" width="22" height="14" rx="3" />
        <rect x="458" y="120" width="22" height="14" rx="3" />
        <rect x="458" y="154" width="22" height="14" rx="3" />
        <rect x="458" y="188" width="22" height="14" rx="3" />
      </g>
      <g stroke="rgba(240,168,62,0.34)" fill="none" stroke-width="1.4">
        <circle cx="365" cy="118" r="64" />
        <circle cx="365" cy="118" r="40" stroke-dasharray="4 5" />
        <circle cx="365" cy="118" r="18" fill="rgba(240,168,62,0.14)" />
      </g>
      <polygon points="359,109 377,118 359,127" fill="#f0a83e" opacity="0.9" />
    </svg>

    <svg
      v-else-if="themeId === 'obsidian-emerald'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 500 240"
      preserveAspectRatio="xMidYMid slice"
      aria-hidden="true"
    >
      <defs>
        <pattern :id="dotPatternId" width="20" height="20" patternUnits="userSpaceOnUse">
          <circle cx="2" cy="2" r="1" fill="rgba(167,243,208,0.16)" />
        </pattern>
      </defs>
      <rect width="500" height="240" :fill="`url(#${dotPatternId})`" />
      <g fill="none" stroke="#34d399">
        <g :class="{ 'qms-art-pulse': animated }">
          <circle cx="372" cy="114" r="44" stroke-width="1.3" />
        </g>
        <g :class="{ 'qms-art-pulse-delay': animated }">
          <circle cx="372" cy="114" r="44" stroke-width="1.1" />
        </g>
        <circle cx="372" cy="114" r="84" stroke-opacity="0.2" stroke-width="1" />
        <circle
          cx="372"
          cy="114"
          r="122"
          stroke-opacity="0.12"
          stroke-width="1"
          stroke-dasharray="5 7"
        />
      </g>
      <path
        d="M180 175 Q275 110 372 114 T495 72"
        fill="none"
        stroke="rgba(52,211,153,0.45)"
        stroke-width="1.6"
      />
      <circle cx="372" cy="114" r="5" fill="#34d399" />
    </svg>

    <svg
      v-else-if="themeId === 'starlight'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 500 240"
      preserveAspectRatio="xMidYMid slice"
      aria-hidden="true"
    >
      <circle cx="385" cy="96" r="48" fill="rgba(217,130,43,0.18)" />
      <g :class="{ 'qms-art-float': animated }" fill="none" stroke="#0f685c" stroke-linecap="round">
        <path d="M465 -10 Q412 90 356 200" stroke-width="2.2" stroke-opacity="0.38" />
        <path d="M490 22 Q440 112 396 214" stroke-width="1.4" stroke-opacity="0.26" />
        <path
          d="M388 100 Q342 96 314 122 Q356 124 388 100 Z"
          fill="rgba(15,104,92,0.18)"
          stroke="none"
        />
        <path
          d="M424 66 Q462 46 484 62 Q450 82 424 66 Z"
          fill="rgba(15,104,92,0.24)"
          stroke="none"
        />
        <path
          d="M366 144 Q326 148 302 174 Q342 170 366 144 Z"
          fill="rgba(15,104,92,0.14)"
          stroke="none"
        />
      </g>
    </svg>

    <svg
      v-else-if="themeId === 'studio-paper'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 500 240"
      preserveAspectRatio="xMidYMid slice"
      aria-hidden="true"
    >
      <defs>
        <pattern :id="gridPatternId" width="28" height="28" patternUnits="userSpaceOnUse">
          <path d="M 28 0 L 0 0 0 28" fill="none" stroke="rgba(24,24,27,0.08)" stroke-width="1" />
        </pattern>
      </defs>
      <rect width="500" height="240" :fill="`url(#${gridPatternId})`" />
      <rect
        x="292"
        y="34"
        width="140"
        height="140"
        fill="none"
        stroke="#18181b"
        stroke-width="1.5"
        opacity="0.26"
      />
      <rect x="322" y="64" width="80" height="80" fill="#18181b" opacity="0.06" />
      <g :class="{ 'qms-art-float': animated }">
        <circle cx="362" cy="104" r="28" fill="#18181b" opacity="0.88" />
        <line
          x1="274"
          y1="104"
          x2="452"
          y2="104"
          stroke="#18181b"
          stroke-width="1"
          stroke-dasharray="4 4"
          opacity="0.38"
        />
        <line
          x1="362"
          y1="18"
          x2="362"
          y2="192"
          stroke="#18181b"
          stroke-width="1"
          stroke-dasharray="4 4"
          opacity="0.38"
        />
      </g>
    </svg>

    <svg
      v-else-if="themeId === 'dark'"
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 500 240"
      preserveAspectRatio="xMidYMid slice"
      aria-hidden="true"
    >
      <g fill="none" stroke="#52a6ff">
        <ellipse
          cx="368"
          cy="116"
          rx="118"
          ry="44"
          transform="rotate(-16 368 116)"
          stroke-opacity="0.26"
          stroke-width="1.3"
        />
        <ellipse
          cx="368"
          cy="116"
          rx="76"
          ry="28"
          transform="rotate(-16 368 116)"
          stroke-opacity="0.42"
          stroke-width="1.2"
        />
        <g :class="{ 'qms-art-pulse': animated }">
          <circle cx="368" cy="116" r="34" stroke-opacity="0.52" stroke-width="1.2" />
        </g>
      </g>
      <g :class="{ 'qms-art-float': animated }">
        <circle
          cx="368"
          cy="116"
          r="11"
          fill="rgba(82,166,255,0.24)"
          stroke="#52a6ff"
          stroke-width="1.5"
        />
        <circle cx="282" cy="142" r="3.5" fill="#64d2ff" />
        <circle cx="446" cy="88" r="4" fill="#9b99ff" />
      </g>
    </svg>

    <svg
      v-else
      class="qms-theme-art-svg"
      :class="{ 'is-anim-paused': isDocumentHidden }"
      viewBox="0 0 500 240"
      preserveAspectRatio="xMidYMid slice"
      aria-hidden="true"
    >
      <g :class="{ 'qms-art-beam': animated }">
        <circle cx="395" cy="88" r="108" fill="rgba(0,112,243,0.12)" />
        <circle cx="305" cy="156" r="72" fill="rgba(8,108,122,0.08)" />
      </g>
      <g fill="none" stroke="#005ec2" stroke-opacity="0.24" stroke-width="1.3">
        <path d="M180 170 C260 95, 370 76, 488 128" />
        <path d="M210 202 C295 128, 398 110, 498 158" stroke-dasharray="5 6" />
      </g>
      <g :class="{ 'qms-art-float': animated }">
        <rect
          x="310"
          y="76"
          width="114"
          height="68"
          rx="18"
          fill="rgba(255,255,255,0.78)"
          stroke="rgba(0,94,194,0.22)"
        />
        <circle cx="340" cy="110" r="12" fill="rgba(0,94,194,0.14)" />
        <polygon points="336,105 346,110 336,115" fill="#005ec2" />
        <rect x="362" y="102" width="46" height="6" rx="3" fill="rgba(17,36,66,0.24)" />
        <rect x="362" y="114" width="30" height="5" rx="2.5" fill="rgba(17,36,66,0.14)" />
      </g>
    </svg>
  </template>
</template>

<style scoped>
.qms-theme-art-svg {
  width: 100%;
  height: 100%;
  display: block;
}

.qms-theme-art-svg.is-anim-paused .qms-art-beam,
.qms-theme-art-svg.is-anim-paused .qms-art-pulse,
.qms-theme-art-svg.is-anim-paused .qms-art-pulse-delay,
.qms-theme-art-svg.is-anim-paused .qms-art-float,
.qms-theme-art-svg.is-anim-paused .qms-art-spin,
.qms-theme-art-svg.is-anim-paused .qms-art-breathe {
  animation-play-state: paused;
}

.qms-art-beam,
.qms-art-pulse,
.qms-art-pulse-delay,
.qms-art-float,
.qms-art-spin,
.qms-art-breathe {
  transform-box: fill-box;
  transform-origin: center;
}

.qms-art-beam {
  animation: qms-art-beam-drift 4.2s ease-in-out infinite alternate;
}

.qms-art-pulse {
  animation: qms-art-ring-pulse 2.8s var(--qms-ease-out, cubic-bezier(0.22, 1, 0.36, 1)) infinite;
}

.qms-art-pulse-delay {
  animation: qms-art-ring-pulse 2.8s var(--qms-ease-out, cubic-bezier(0.22, 1, 0.36, 1)) 1.4s
    infinite;
}

.qms-art-float {
  animation: qms-art-soft-float 3.4s ease-in-out infinite alternate;
}

.qms-art-spin {
  animation: qms-art-gentle-spin 16s linear infinite;
}

.qms-art-breathe {
  animation: qms-art-soft-breathe 3.6s ease-in-out infinite alternate;
}

@keyframes qms-art-beam-drift {
  from {
    transform: translate3d(-16px, 0, 0) rotate(-5deg);
    opacity: 0.42;
  }

  to {
    transform: translate3d(18px, 6px, 0) rotate(4deg);
    opacity: 0.95;
  }
}

@keyframes qms-art-ring-pulse {
  0% {
    transform: scale(0.45);
    opacity: 0.78;
  }

  100% {
    transform: scale(1.65);
    opacity: 0;
  }
}

@keyframes qms-art-soft-float {
  from {
    transform: translate3d(-3px, -9px, 0);
  }

  to {
    transform: translate3d(5px, 9px, 0);
  }
}

@keyframes qms-art-gentle-spin {
  from {
    transform: rotate(0deg);
  }

  to {
    transform: rotate(360deg);
  }
}

@keyframes qms-art-soft-breathe {
  from {
    transform: scale(0.94);
    opacity: 0.65;
  }

  to {
    transform: scale(1.08);
    opacity: 1;
  }
}

@media (prefers-reduced-motion: reduce) {
  .qms-art-beam,
  .qms-art-pulse,
  .qms-art-pulse-delay,
  .qms-art-float,
  .qms-art-spin,
  .qms-art-breathe {
    animation: none;
  }
}
</style>
