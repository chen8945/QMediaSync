<template>
  <div
    class="log-viewer-container qms-log-viewer"
    :class="{ 'is-fullscreen': props.fullscreen }"
    :style="logViewerStyle"
  >
    <el-card class="log-card" shadow="never">
      <template #header>
        <div class="card-header">
          <div class="header-title-group">
            <h2 v-if="!props.fullscreen" class="card-title">日志查看器</h2>
            <LogLevelFilter v-model="selectedLogLevels" />
          </div>
          <div class="header-actions">
            <LogActionToolbar
              :connected="isConnected"
              :session-active="isSessionActive"
              :show-realtime-controls="isRealTime"
              :download-disabled="!props.logPath.trim()"
              :compact="isMobile"
              @connect="connect"
              @disconnect="stop()"
              @clear="clearLogs"
              @view="viewLogs"
              @download="downloadLogs"
            />
          </div>
        </div>
      </template>

      <div class="log-content">
        <div class="logs-stage">
          <!-- 日志显示区域 -->
          <div
            class="logs"
            :id="logsContainerId"
            ref="logsContainer"
            @scroll="handleScroll"
            @wheel.passive="handleWheel"
            @touchstart.passive="handleTouchStart"
            @touchmove.passive="handleTouchMove"
            @keydown="handleKeydown"
            tabindex="0"
            aria-label="日志，向下滚动加载更早内容"
            v-loading="loading && !logLines.length && !history"
          >
            <div :style="{ height: `${before}px` }" aria-hidden="true" />
            <div
              v-for="log in limitedLogLines"
              :key="log.id"
              :data-log-id="log.id"
              class="log-line"
              :class="`log-level-${log.level}`"
            >
              <span class="log-timestamp qms-tabular">{{ log.timestamp }}</span>
              <span class="log-level">{{ log.level.toUpperCase() }}</span>
              <span class="log-message">{{ log.message }}</span>
            </div>
            <div :style="{ height: `${after}px` }" aria-hidden="true" />
            <div class="log-bottom-anchor" aria-hidden="true" />
            <div v-if="!loading && limitedLogLines.length === 0" class="empty-logs">
              <template v-if="loadedCount > 0">
                <span>当前筛选级别下暂无匹配日志</span>
                <el-button link type="primary" size="small" @click="selectedLogLevels = []">
                  重置筛选
                </el-button>
              </template>
              <span v-else>暂无日志内容</span>
            </div>
          </div>

          <div class="return-latest-anchor">
            <Transition name="qms-pop">
              <button
                v-if="history"
                type="button"
                class="return-latest-pill qms-tabular"
                aria-label="返回最新日志"
                @click="returnLatest"
              >
                <el-icon aria-hidden="true"><Top /></el-icon>
                <span>{{ returnLatestPillLabel }}</span>
              </button>
            </Transition>
          </div>
        </div>

        <!-- 日志信息 -->
        <div class="log-info">
          <el-text size="small">
            <span v-if="streamConnectionState === 'connected'" class="status-indicator connected">
              <span class="status-dot qms-live-dot" aria-hidden="true">●</span> 已连接
            </span>
            <span
              v-else-if="streamConnectionState === 'connecting'"
              class="status-indicator connecting"
            >
              <span class="status-dot" aria-hidden="true">●</span> 正在连接
            </span>
            <span
              v-else-if="streamConnectionState === 'reconnecting'"
              class="status-indicator reconnecting"
            >
              <span class="status-dot qms-live-dot" aria-hidden="true">●</span> 重连中
            </span>
            <span
              v-else-if="streamConnectionState !== 'unsupported'"
              class="status-indicator disconnected"
            >
              <span class="status-dot" aria-hidden="true">●</span> 已断开
            </span>
            <span class="qms-tabular"
              >当前显示 {{ limitedLogLines.length }} / 已加载 {{ loadedCount }} 行日志</span
            >
            <span
              v-if="props.isRealTime && streamConnectionState === 'unsupported'"
              class="stream-status-message"
            >
              当前浏览器不支持实时日志，请手动刷新查看最新内容
            </span>
            <span
              v-else-if="props.isRealTime && streamConnectionState === 'reconnecting'"
              class="stream-status-message"
            >
              实时日志暂时断开，正在重新连接…
            </span>
            <span v-if="history" class="history-status" aria-live="polite">
              <span v-if="historyLoading">正在加载历史日志…</span>
              <template v-else-if="historyError">
                {{ historyError }}
                <el-button link type="primary" size="small" @click="retry">重试</el-button>
              </template>
              <span v-else-if="!hasOlder">已到最早日志</span>
            </span>
          </el-text>
          <el-button v-if="history" link type="primary" size="small" @click="returnLatest">
            返回最新
          </el-button>
        </div>
      </div>
    </el-card>
  </div>
</template>

<script setup lang="ts">
import {
  ref,
  computed,
  onMounted,
  onUnmounted,
  shallowRef,
  useId,
  watch,
  useTemplateRef,
} from 'vue'
import { Top } from '@element-plus/icons-vue'
import LogActionToolbar from '@/components/log/LogActionToolbar.vue'
import LogLevelFilter from '@/components/log/LogLevelFilter.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useLogFileActions } from '@/composables/useLogFileActions'
import { useLogBuffer } from '@/composables/useLogBuffer'
import { useLogScroll } from '@/composables/useLogScroll'
import { registerRealtimeSource } from '@/composables/realtimeSources'
import type { LogEntry, LogLevel } from '@/types/log'
import { DEFAULT_VISIBLE_LOG_LEVELS } from '@/utils/logLevel'
import { formatDateTime } from '@/utils/timeUtils'
import { fetchLogSnapshot, fetchLogCatchUp } from '@/api/logs'
import { parseHttpError } from '@/http/errors'

interface Props {
  logPath: string
  isRealTime: boolean
  height?: string
  mobileHeight?: string
  fullscreen?: boolean
}
const props = withDefaults(defineProps<Props>(), {
  isRealTime: true,
  height: '',
  mobileHeight: '',
  fullscreen: false,
})
const { isMobile } = useDeviceType()
const logsContainerId = `logs-${useId()}`
const logViewerStyle = computed<Record<string, string>>(() => {
  const style: Record<string, string> = {}
  if (props.height) {
    style['--log-viewer-height'] = props.height
  }
  if (props.mobileHeight || props.height) {
    style['--log-viewer-mobile-height'] = props.mobileHeight || props.height
  }
  return style
})
type StreamConnectionState = 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'unsupported'
const stream = shallowRef<EventSource | null>(null)
const buffer = useLogBuffer()
const logLines = buffer.logs
const selectedLogLevels = ref<LogLevel[]>([...DEFAULT_VISIBLE_LOG_LEVELS])
const streamConnectionState = ref<StreamConnectionState>('idle')
const recovering = ref(false)
const isConnected = computed(() => streamConnectionState.value === 'connected')
const isSessionActive = computed(
  () =>
    recovering.value ||
    (streamConnectionState.value !== 'idle' && streamConnectionState.value !== 'unsupported'),
)
const loading = ref(false)
const logsContainer = useTemplateRef<HTMLElement>('logsContainer')
const { viewLogFile, downloadLogFile } = useLogFileActions()
let fileID: string | undefined
const scrolling = useLogScroll(
  logLines,
  selectedLogLevels,
  logsContainer,
  loading,
  () => props.logPath,
  () => fileID,
  () => void recover(true),
)
const {
  loadedCount,
  rows: limitedLogLines,
  before,
  after,
  history,
  historyLoading,
  historyError,
  hasOlder,
  handleScroll,
  handleWheel,
  handleTouchStart,
  handleTouchMove,
  handleKeydown,
  retry,
} = scrolling
const unreadLogCount = ref(0)
const returnLatestPillLabel = computed(() =>
  unreadLogCount.value > 0 ? `返回最新 (+${unreadLogCount.value})` : '返回最新',
)
watch(history, (value) => {
  if (!value) unreadLogCount.value = 0
})
const returnLatest = () => {
  unreadLogCount.value = 0
  buffer.flush()
  scrolling.returnLatest()
}
let cursor: number | undefined
let hasInitialSnapshot = false
let unregisterStream: (() => void) | null = null
let requestID = 0
let recoveryID = 0
let controller: AbortController | null = null
let liveRequested = false
let closedRecoveryAttempted = false

const cancelRequest = (preserveView = false) => {
  requestID++
  controller?.abort()
  controller = null
  if (!preserveView) loading.value = false
}
const cancelHistory = scrolling.cancel
const addSystemLog = (message: string, level: LogEntry['level'] = 'info') => {
  buffer.append([{ level, message, timestamp: formatDateTime(Date.now()) }])
  buffer.flush()
}
const showFailure = (error: unknown, message: string) => {
  const failure = parseHttpError(error, { fallbackMessage: message })
  if (failure.shouldNotify) {
    console.error(`${message}：`, failure.diagnostics)
    addSystemLog(failure.message, 'error')
  }
}
const loadInitialLogs = async (resetHistory = false): Promise<boolean> => {
  const path = props.logPath.trim()
  if (!path) return false
  if (resetHistory) {
    cursor = undefined
    fileID = undefined
    hasInitialSnapshot = false
    unreadLogCount.value = 0
    scrolling.returnLatest()
    scrolling.setSnapshot(0, 0)
    buffer.clear()
  }
  cancelRequest()
  const currentID = ++requestID
  const current = new AbortController()
  controller = current
  loading.value = true
  try {
    const page = await fetchLogSnapshot(path, -1, 1000, current.signal)
    if (currentID !== requestID) return false
    if (fileID !== undefined && page.file_id !== fileID) {
      unreadLogCount.value = 0
      scrolling.returnLatest()
    }
    buffer.replace(
      props.isRealTime && page.cursor !== undefined
        ? page.entries.filter((entry) => !!entry.cursor)
        : page.entries,
    )
    cursor = page.cursor
    fileID = page.file_id
    scrolling.setSnapshot(page.pos, page.start_pos ?? page.cursor ?? 0)
    hasInitialSnapshot = true
    return true
  } catch (error) {
    if (!current.signal.aborted && currentID === requestID) {
      showFailure(error, '加载初始日志失败')
      hasInitialSnapshot = false
      streamConnectionState.value = 'idle'
    }
    return false
  } finally {
    if (currentID === requestID) {
      loading.value = false
      controller = null
    }
  }
}
const disconnect = (current = stream.value, preserveView = false) => {
  if (current && stream.value !== current) return
  stream.value = null
  unregisterStream?.()
  unregisterStream = null
  current?.close()
  if (preserveView) {
    buffer.discardPending()
  } else {
    streamConnectionState.value = 'idle'
    buffer.flush()
  }
}
const stop = (preserveView = false) => {
  liveRequested = false
  recoveryID += 1
  if (!preserveView) recovering.value = false
  cancelRequest(preserveView)
  cancelHistory(preserveView)
  disconnect(stream.value, preserveView)
}
const recover = async (reset: boolean) => {
  if (recovering.value) return
  const currentRecoveryID = ++recoveryID
  recovering.value = true
  disconnect()
  cancelRequest()
  const currentID = ++requestID
  const current = new AbortController()
  controller = current
  if (liveRequested && props.isRealTime) {
    streamConnectionState.value = 'reconnecting'
  }
  let reloaded = false
  try {
    if (reset || cursor === undefined || fileID === undefined) {
      if (!(await loadInitialLogs(reset))) return
      reloaded = true
      if (reset) addSystemLog('日志位置已变化，已重新加载最新窗口')
    } else {
      let more = true
      // shortcut: 一次恢复最多补读 20 页，持续落后时回到最新窗口，历史仍可分页。
      for (let page = 0; page < 20 && more; page++) {
        const data = await fetchLogCatchUp(props.logPath, cursor!, current.signal, fileID)
        if (currentID !== requestID || currentRecoveryID !== recoveryID) return
        buffer.append(data.entries)
        if (history.value && data.entries.length > 0) {
          unreadLogCount.value += data.entries.length
        }
        cursor = data.cursor
        more = data.has_more
      }
      if (more) {
        if (!(await loadInitialLogs())) return
        reloaded = true
        addSystemLog('实时日志积压较多，已恢复最新窗口；较早内容可通过历史分页查看')
      }
    }
    if (currentRecoveryID !== recoveryID) return
    buffer.flush()
    if (reloaded || !current.signal.aborted) openStream()
  } catch (error) {
    if (!current.signal.aborted && currentID === requestID && currentRecoveryID === recoveryID) {
      const changed = parseHttpError(error).diagnostics.errorCode === 'LOG_CURSOR_INVALID'
      if (await loadInitialLogs(changed)) {
        if (changed) addSystemLog('日志位置已变化，已重新加载最新窗口')
        if (props.isRealTime && currentRecoveryID === recoveryID) openStream()
      }
    }
  } finally {
    if (currentRecoveryID === recoveryID) {
      recovering.value = false
      if (!stream.value && streamConnectionState.value === 'reconnecting') {
        streamConnectionState.value = 'idle'
      }
    }
  }
}
const openStream = () => {
  if (!liveRequested || stream.value || !props.logPath.trim()) return
  if (typeof EventSource === 'undefined') {
    streamConnectionState.value = 'unsupported'
    return
  }
  const position = cursor === undefined ? '' : `&cursor=${cursor}`
  const identity = fileID === undefined ? '' : `&file_id=${encodeURIComponent(fileID)}`
  const source = new EventSource(
    `/api/logs/stream?path=${encodeURIComponent(props.logPath.trim())}${position}${identity}`,
  )
  stream.value = source
  streamConnectionState.value = 'connecting'
  unregisterStream = registerRealtimeSource(stop)
  let opened = false
  source.onopen = () => {
    if (stream.value !== source) return
    closedRecoveryAttempted = false
    if (opened) {
      void recover(false)
      return
    }
    opened = true
    streamConnectionState.value = 'connected'
  }
  source.onerror = (event) => {
    if ('data' in event || stream.value !== source) return
    if (source.readyState === EventSource.CLOSED) {
      disconnect(source)
      if (!closedRecoveryAttempted) {
        closedRecoveryAttempted = true
        void recover(false)
      }
    } else streamConnectionState.value = 'reconnecting'
  }
  source.addEventListener('log_batch', (event) => {
    if (stream.value !== source) return
    try {
      const data = JSON.parse((event as MessageEvent<string>).data) as {
        entries: LogEntry[]
        cursor: number
        file_id: string
      }
      if (!data.file_id || data.file_id !== fileID) {
        void recover(true)
        return
      }
      const incoming = data.entries.filter(
        (entry) => !entry.cursor || cursor === undefined || entry.cursor > cursor,
      )
      if (incoming.length > 0) {
        buffer.append(incoming)
        if (history.value) {
          unreadLogCount.value += incoming.length
        }
      }
      cursor = Math.max(cursor || 0, data.cursor)
    } catch {
      addSystemLog('解析实时日志失败', 'error')
    }
  })
  source.addEventListener('resync_required', (event) => {
    if (stream.value !== source) return
    let reason = ''
    try {
      const payload = JSON.parse((event as MessageEvent<string>).data) as {
        reason?: string
      } | null
      reason = typeof payload?.reason === 'string' ? payload.reason : ''
    } catch {
      void recover(true)
      return
    }
    void recover(!['subscriber_queue_full', 'catch_up_limit_reached'].includes(reason))
  })
  source.addEventListener('error', (event) => {
    if (stream.value !== source) return
    try {
      const { reason } = JSON.parse((event as MessageEvent<string>).data) as { reason?: string }
      addSystemLog(`实时日志错误：${reason || '未知错误'}`, 'error')
    } catch {
      addSystemLog('解析实时日志错误失败', 'error')
    }
  })
}
const connect = async () => {
  if (stream.value || recovering.value || streamConnectionState.value === 'connecting') return
  closedRecoveryAttempted = false
  liveRequested = true
  if (!props.logPath.trim()) {
    addSystemLog('请输入日志文件路径', 'error')
    return
  }
  streamConnectionState.value = 'connecting'
  if (!hasInitialSnapshot && !(await loadInitialLogs())) return
  openStream()
}
watch(
  () => [props.logPath, props.isRealTime] as const,
  async ([path, live], previous) => {
    closedRecoveryAttempted = false
    liveRequested = live
    recoveryID += 1
    recovering.value = false
    disconnect()
    cancelRequest()
    if (path !== previous?.[0]) {
      cancelHistory()
      buffer.clear()
      unreadLogCount.value = 0
      scrolling.returnLatest()
      cursor = undefined
      fileID = undefined
      hasInitialSnapshot = false
    }
    if (path.trim() && live) streamConnectionState.value = 'connecting'
    if (path.trim() && (await loadInitialLogs()) && live && props.isRealTime) openStream()
  },
)
onMounted(async () => {
  liveRequested = props.isRealTime
  if (!props.logPath.trim()) return
  if (props.isRealTime) streamConnectionState.value = 'connecting'
  if ((await loadInitialLogs()) && props.isRealTime) openStream()
})
onUnmounted(stop)
const clearLogs = () => {
  cancelHistory()
  buffer.clear()
  unreadLogCount.value = 0
  scrolling.returnLatest()
}
const viewLogs = () => viewLogFile(props.logPath)
const downloadLogs = () =>
  downloadLogFile(props.logPath, {
    emptyMessage: '请输入日志文件路径',
    errorPrefix: '下载日志失败',
  })
defineExpose({ stopForClose: () => stop(true), refresh: loadInitialLogs })
</script>

<style scoped>
.log-viewer-container {
  width: 100%;
  max-width: none;
  display: flex;
  flex-direction: column;
  gap: 20px;
  padding: 0;
}

.log-viewer-container.is-fullscreen {
  flex: 1 1 auto;
  min-height: 0;
  height: 100%;
  gap: 0;
}

.log-viewer-container.is-fullscreen .log-card {
  flex: 1 1 auto;
  min-height: 0;
  height: 100%;
  display: flex;
  flex-direction: column;
}

.log-viewer-container.is-fullscreen .log-card :deep(.el-card__header) {
  flex: 0 0 auto;
}

.log-viewer-container.is-fullscreen .log-card :deep(.el-card__body) {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.log-viewer-container.is-fullscreen .log-content {
  flex: 1 1 auto;
  min-height: 0;
  margin-top: 0;
  display: flex;
  flex-direction: column;
}

.log-viewer-container.is-fullscreen .logs-stage {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.log-viewer-container.is-fullscreen .logs {
  flex: 1 1 auto;
  height: auto;
  min-height: 0;
  overscroll-behavior: contain;
}

.log-viewer-container.is-fullscreen .log-info {
  flex: 0 0 auto;
}

.log-card {
  width: 100%;
  max-width: none;
  margin: 0;
}

.card-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px 20px;
}

.header-title-group {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  min-width: 0;
}

.header-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 12px;
}

.card-title {
  margin: 0;
  font-size: var(--qms-font-size-page-title, 20px);
  font-weight: 600;
  color: var(--el-text-color-primary);
}

.log-content {
  margin-top: 20px;
}

.logs-stage {
  position: relative;
}

.logs {
  /* 隔离高频日志重排重绘边界；不可改为 contain: strict 以免无显式高度场景塌陷为 0px。 */
  contain: content;
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-xs, 4px);
  padding: 10px;
  height: var(--log-viewer-height, calc(100vh - 320px));
  height: var(--log-viewer-height, calc(100dvh - 320px));
  overflow-y: auto;
  overflow-anchor: none;
  background-color: var(--qms-code-pre-bg, var(--qms-bg-subtle, var(--el-fill-color-light)));
  font-family: var(--qms-font-mono);
  font-size: var(--qms-font-size-sub, 13px);
  line-height: 1.5;
}

.return-latest-anchor {
  position: absolute;
  left: 0;
  right: 0;
  bottom: calc(14px + env(safe-area-inset-bottom, 0px));
  display: flex;
  justify-content: center;
  pointer-events: none;
  z-index: var(--qms-z-sticky);
}

.return-latest-pill {
  pointer-events: auto;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-height: 32px;
  padding: 0 14px;
  border: 0;
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-brand-solid, var(--qms-brand, var(--el-color-primary)));
  color: var(--qms-on-brand, #ffffff);
  box-shadow: var(--qms-shadow-sm);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  line-height: 1;
  cursor: pointer;
  user-select: none;
  touch-action: manipulation;
  transition:
    background-color var(--qms-duration-fast) var(--qms-ease-out),
    transform var(--qms-duration-instant) var(--qms-ease-out);
}

@media (hover: hover) {
  .return-latest-pill:hover {
    background: var(
      --qms-brand-solid-hover,
      var(--qms-brand-hover, var(--el-color-primary-light-3))
    );
  }
}

.return-latest-pill:active {
  transform: scale(0.96);
}

.log-line {
  padding: 2px 0;
  display: flex;
  flex-direction: row;
  align-items: flex-start;
  word-break: break-all;
  white-space: pre-wrap;
  overflow-anchor: none;
}

.log-bottom-anchor {
  height: 1px;
  overflow-anchor: auto;
}

.log-timestamp {
  color: var(--el-text-color-secondary);
  margin-right: 12px;
  min-width: 180px;
  flex-shrink: 0;
}

.log-level {
  font-weight: bold;
  margin-right: 12px;
  min-width: 60px;
  text-align: center;
  border-radius: 3px;
  padding: 0 4px;
  font-size: 11px;
  line-height: 16px;
  flex-shrink: 0;
}

.log-level-info {
  color: var(--el-text-color-regular);
}

.log-level-info .log-level {
  background-color: var(--el-color-primary-light-9);
  color: var(--el-color-primary);
}

.log-level-warn {
  color: var(--el-color-warning);
}

.log-level-warn .log-level {
  background-color: var(--el-color-warning-light-9);
  color: var(--el-color-warning);
}

.log-level-error {
  color: var(--el-color-danger);
}

.log-level-error .log-level {
  background-color: var(--el-color-danger-light-9);
  color: var(--el-color-danger);
}

.log-level-debug {
  color: var(--el-text-color-secondary);
}

.log-level-debug .log-level {
  background-color: var(--el-color-info-light-9);
  color: var(--el-color-info);
}

.log-message {
  flex: 1;
  min-width: 0;
  color: var(--el-text-color-primary);
}

.empty-logs {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  text-align: center;
  color: var(--el-text-color-secondary);
  padding: 20px 0;
}

.log-info {
  margin-top: 10px;
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: center;
  gap: 6px 12px;
}

.log-info > .el-button {
  flex-shrink: 0;
  min-height: 32px;
}

.history-status {
  margin-left: 10px;
}

.status-indicator {
  margin-right: 10px;
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
}

.status-dot {
  display: inline-block;
}

.status-indicator.connected {
  color: var(--qms-success, var(--el-color-success));
}

.status-indicator.connecting,
.status-indicator.reconnecting {
  color: var(--qms-warning, var(--el-color-warning));
}

.status-indicator.disconnected {
  color: var(--qms-danger, var(--el-color-danger));
}

.stream-status-message {
  margin-left: 10px;
  color: var(--el-color-warning);
}

/* 滚动条样式：日志是高频长内容容器，保留更大的拖动目标。 */
.logs {
  scrollbar-width: auto;
  scrollbar-color: var(--qms-border-default, var(--el-border-color))
    var(--qms-bg-grouped, var(--el-fill-color));
}

.logs::-webkit-scrollbar {
  width: 8px;
  height: 8px;
}

.logs::-webkit-scrollbar-track {
  background: var(--qms-bg-grouped, var(--el-fill-color));
  border-radius: 4px;
}

.logs::-webkit-scrollbar-thumb {
  background: var(--qms-border-default, var(--el-border-color));
  border-radius: 4px;
}

.logs::-webkit-scrollbar-thumb:hover {
  background: var(--qms-border-strong, var(--el-border-color-dark));
}

/* 平板端收紧时间戳列宽，为正文留出阅读空间。 */
@media (min-width: 769px) and (max-width: 1024px) {
  .log-timestamp {
    min-width: 148px;
    margin-right: 8px;
  }

  .log-level {
    margin-right: 8px;
  }
}

@media (pointer: coarse), (max-width: 768px) {
  .log-viewer-container.is-fullscreen .header-actions {
    padding-block: 8px;
  }

  .log-viewer-container.is-fullscreen .header-actions :deep(.log-action-toolbar) {
    row-gap: 18px;
  }

  .log-viewer-container.is-fullscreen .header-actions :deep(.el-button) {
    position: relative;
    min-width: 44px;
  }

  /* 扩大图标按钮命中区，保留紧凑工具栏的可见高度。 */
  .log-viewer-container.is-fullscreen .header-actions :deep(.el-button)::after {
    position: absolute;
    inset: 50% 0 auto;
    height: 44px;
    transform: translateY(-50%);
    content: '';
  }

  .log-viewer-container.is-fullscreen .return-latest-pill {
    min-height: 44px;
  }
}

/* 移动端适配 */
@media (max-width: 768px) {
  .log-card :deep(.el-card__header) {
    padding: 10px 12px;
  }

  .log-card :deep(.el-card__body) {
    padding: 10px 12px;
  }

  .log-content {
    margin-top: 0;
  }

  .card-header {
    align-items: stretch;
    flex-direction: column;
    gap: 8px;
  }

  .header-title-group {
    align-items: stretch;
    flex-direction: column;
    gap: 6px;
  }

  .header-actions {
    align-items: stretch;
    justify-content: flex-start;
  }

  .logs {
    height: var(--log-viewer-mobile-height, clamp(280px, 52vh, 480px));
    height: var(--log-viewer-mobile-height, clamp(280px, 52dvh, 480px));
    max-height: none;
    font-size: 12px;
  }

  .log-viewer-container.is-fullscreen .logs {
    flex: 1 1 auto;
    height: auto;
    min-height: 0;
  }

  .log-line {
    flex-wrap: wrap;
  }

  .log-timestamp {
    min-width: auto;
    width: 100%;
    margin-right: 0;
    margin-bottom: 2px;
    font-size: 11px;
  }

  .log-level {
    min-width: 40px;
    margin-right: 8px;
    font-size: 10px;
  }

  .log-message {
    min-width: 0;
  }
}
</style>
