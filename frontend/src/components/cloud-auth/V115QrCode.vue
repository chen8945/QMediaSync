<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef, watch } from 'vue'
import type * as QRCodeNamespace from 'qrcode'

type QrCodeModule = typeof QRCodeNamespace & {
  default?: Partial<typeof QRCodeNamespace>
}

const props = defineProps<{
  content: string
}>()

const canvasRef = useTemplateRef<HTMLCanvasElement>('canvas')
const renderError = shallowRef('')
let renderToken = 0

onBeforeUnmount(() => {
  renderToken += 1
})

const renderQrCode = async () => {
  const token = ++renderToken
  await nextTick()
  const canvas = canvasRef.value
  const content = props.content
  if (token !== renderToken || !canvas || !content) return

  try {
    const qrCodeModule = (await import('qrcode')) as QrCodeModule
    const toCanvas = qrCodeModule.default?.toCanvas ?? qrCodeModule.toCanvas
    if (token !== renderToken || canvasRef.value !== canvas) return
    const rootStyle =
      typeof window !== 'undefined' ? window.getComputedStyle(document.documentElement) : null
    const qrFg = rootStyle?.getPropertyValue('--qms-qr-fg').trim() || '#1f2937'
    const qrBg = rootStyle?.getPropertyValue('--qms-qr-bg').trim() || '#ffffff'
    await toCanvas(canvas, content, {
      width: 220,
      margin: 2,
      errorCorrectionLevel: 'M',
      color: {
        dark: qrFg,
        light: qrBg,
      },
    })
    if (token === renderToken) renderError.value = ''
  } catch (error) {
    if (token === renderToken) {
      renderError.value = error instanceof Error ? error.message : '二维码生成失败'
    }
  }
}

onMounted(() => void renderQrCode())

watch(
  () => props.content,
  () => void renderQrCode(),
  { flush: 'post' },
)
</script>

<template>
  <div class="v115-qr-code">
    <canvas
      v-show="!renderError"
      ref="canvas"
      class="v115-qr-code__canvas"
      width="220"
      height="220"
      role="img"
      aria-label="115 授权二维码"
    />
    <div v-if="renderError" class="v115-qr-code__error">
      {{ renderError }}
    </div>
  </div>
</template>

<style scoped>
.v115-qr-code {
  position: relative;
  width: min(220px, 55vw, 38vh);
  width: min(220px, 55vw, 38dvh);
  aspect-ratio: 1;
  padding: 10px;
  box-sizing: border-box;
  background: var(--qms-qr-bg);
  border-radius: var(--qms-radius-inner);
  overflow: hidden;
}

.v115-qr-code__canvas {
  display: block;
  width: 100% !important;
  height: 100% !important;
}

.v115-qr-code__error {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  padding: 16px;
  text-align: center;
  color: var(--qms-danger, var(--el-color-danger));
  background-color: var(--qms-bg-surface, var(--el-bg-color));
  background-image: linear-gradient(
    var(--qms-danger-soft, var(--el-color-danger-light-9)),
    var(--qms-danger-soft, var(--el-color-danger-light-9))
  );
  font-size: var(--qms-font-size-sub, 13px);
  line-height: 1.4;
}
</style>
