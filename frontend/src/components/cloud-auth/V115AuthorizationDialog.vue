<script setup lang="ts">
import { useV115DeviceAuthorization } from '@/composables/useV115DeviceAuthorization'
import V115QrCode from './V115QrCode.vue'
import { CircleCheck, Refresh } from '@element-plus/icons-vue'
import { computed, watch } from 'vue'
import { useHttpClient } from '@/http/client'

const visible = defineModel<boolean>('visible', { required: true })

const props = defineProps<{
  accountId: number | null
  accountName: string
  authorizationId?: string | null
}>()

const emit = defineEmits<{
  confirmed: []
}>()

const http = useHttpClient()
const {
  qrCode,
  status,
  tip,
  loading,
  isPolling,
  startAuthorization,
  stopPolling,
  resetAuthorization,
} = useV115DeviceAuthorization(http)

const statusType = computed(() => {
  if (status.value === 'confirmed') return 'success' as const
  if (status.value === 'expired' || status.value === 'failed') return 'danger' as const
  if (status.value === 'scanned') return 'warning' as const
  if (status.value === 'waiting') return 'primary' as const
  return 'info' as const
})

const showScannedOverlay = computed(() => Boolean(qrCode.value) && status.value === 'scanned')
const showRefreshOverlay = computed(
  () => !loading.value && (status.value === 'expired' || status.value === 'failed'),
)

watch(
  () => visible.value,
  (isVisible) => {
    if (isVisible && props.accountId) {
      void startAuthorization(props.accountId, props.authorizationId ?? undefined)
      return
    }
    stopPolling()
  },
  { immediate: true },
)

watch(status, (value) => {
  if (value === 'confirmed') {
    emit('confirmed')
    visible.value = false
  }
})

const refreshQrCode = () => {
  if (props.accountId) {
    void startAuthorization(props.accountId, props.authorizationId ?? undefined)
  }
}

const handleClosed = () => {
  resetAuthorization()
}
</script>

<template>
  <el-dialog
    v-model="visible"
    title="115 二维码授权"
    width="var(--qms-dialog-width-xs)"
    :close-on-click-modal="false"
    destroy-on-close
    @closed="handleClosed"
  >
    <div class="v115-auth-dialog">
      <div class="v115-auth-dialog__name">{{ accountName }}</div>
      <div class="v115-auth-dialog__qr-stage">
        <V115QrCode v-if="qrCode" :content="qrCode.qrcode" />
        <el-skeleton v-else class="v115-auth-dialog__skeleton" :animated="loading">
          <template #template>
            <el-skeleton-item class="v115-auth-dialog__skeleton-box" variant="rect" />
          </template>
        </el-skeleton>

        <Transition name="qms-fade">
          <div
            v-if="showScannedOverlay"
            class="v115-auth-dialog__overlay v115-auth-dialog__overlay--scanned"
            role="status"
            aria-live="polite"
          >
            <el-icon class="v115-auth-dialog__overlay-icon"><CircleCheck /></el-icon>
            <span class="v115-auth-dialog__overlay-text">请在手机确认</span>
          </div>
          <div
            v-else-if="showRefreshOverlay"
            class="v115-auth-dialog__overlay v115-auth-dialog__overlay--action"
            role="status"
            aria-live="polite"
          >
            <span class="v115-auth-dialog__overlay-text">
              {{ status === 'expired' ? '二维码已过期' : '二维码授权失败' }}
            </span>
            <el-button
              type="primary"
              size="small"
              :icon="Refresh"
              :loading="loading"
              @click="refreshQrCode"
            >
              点击刷新二维码
            </el-button>
          </div>
        </Transition>
      </div>
      <el-tag
        :type="statusType"
        class="v115-auth-dialog__status"
        :class="{ 'v115-auth-dialog__status--failed': status === 'failed' }"
      >
        {{ tip || '等待授权' }}
      </el-tag>
      <el-button
        :icon="Refresh"
        :loading="loading"
        :disabled="isPolling && status !== 'expired'"
        @click="refreshQrCode"
      >
        刷新二维码
      </el-button>
    </div>
  </el-dialog>
</template>

<style scoped>
.v115-auth-dialog {
  display: grid;
  justify-items: center;
  gap: 12px;
  min-width: 0;
}

.v115-auth-dialog__name {
  max-width: 100%;
  overflow-wrap: anywhere;
  font-size: var(--qms-font-size-body, 14px);
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.v115-auth-dialog__qr-stage {
  position: relative;
  width: min(220px, 55vw, 38dvh);
  aspect-ratio: 1;
  border-radius: var(--qms-radius-inner);
  overflow: hidden;
}

.v115-auth-dialog__skeleton {
  display: block;
  width: 100%;
  height: 100%;
}

.v115-auth-dialog__skeleton-box {
  width: 100%;
  height: 100%;
  border-radius: var(--qms-radius-inner);
}

.v115-auth-dialog__overlay {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 16px;
  text-align: center;
  background: var(--qms-scrim);
  color: var(--qms-on-brand, #ffffff);
  border-radius: var(--qms-radius-inner);
}

.v115-auth-dialog__overlay-icon {
  font-size: 32px;
  color: var(--qms-on-brand, #ffffff);
}

.v115-auth-dialog__overlay-text {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 500;
  line-height: 1.4;
}

.v115-auth-dialog__status {
  width: 100%;
  max-width: 100%;
  min-width: 0;
  height: auto;
  max-height: 96px;
  box-sizing: border-box;
  align-items: center;
  justify-content: center;
  padding: 6px 9px;
  overflow-y: auto;
  overscroll-behavior: contain;
  overflow-wrap: anywhere;
  word-break: break-word;
  white-space: normal;
  text-align: center;
  line-height: 1.5;
}

.v115-auth-dialog__status--failed {
  align-items: flex-start;
  justify-content: flex-start;
  text-align: left;
}
</style>
