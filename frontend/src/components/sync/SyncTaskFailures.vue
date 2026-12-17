<script setup lang="ts">
import { computed, onBeforeUnmount, shallowRef, watch } from 'vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import { fetchSyncTaskFailures } from '@/api/syncTasks'
import { useDelayedFlag } from '@/composables/useDelayedFlag'
import { useDeviceType } from '@/composables/useDeviceType'
import { parseHttpError } from '@/http/errors'
import type { SyncScanFailure } from '@/types/syncTaskStream'

const props = defineProps<{ syncId: number; status: number }>()
const { isMobile } = useDeviceType()
const entries = shallowRef<SyncScanFailure[]>([])
const total = shallowRef(0)
const recorded = shallowRef(false)
const page = shallowRef(1)
const loading = shallowRef(false)
const showInitialLoading = useDelayedFlag(() => loading.value && entries.value.length === 0)
const isPageRefreshing = computed(() => loading.value && entries.value.length > 0)
const errorMessage = shallowRef('')
let controller: AbortController | null = null
let requestedPage = 1
const load = async (nextPage = 1) => {
  controller?.abort()
  const current = new AbortController()
  controller = current
  loading.value = true
  errorMessage.value = ''
  requestedPage = nextPage
  try {
    const data = await fetchSyncTaskFailures(props.syncId, (nextPage - 1) * 100, current.signal)
    if (current.signal.aborted) return
    entries.value = data.entries
    total.value = data.total
    recorded.value = data.recorded
    page.value = nextPage
  } catch (error) {
    if (current.signal.aborted) return
    const failure = parseHttpError(error, { fallbackMessage: '加载失败范围失败' })
    if (failure.shouldNotify) errorMessage.value = failure.message
  } finally {
    if (controller === current) loading.value = false
  }
}
watch(
  [() => props.syncId, () => props.status],
  ([nextSyncId], [prevSyncId]) => {
    controller?.abort()
    const syncChanged = nextSyncId !== prevSyncId
    if (syncChanged) {
      entries.value = []
      total.value = 0
      recorded.value = false
      page.value = 1
    }
    loading.value = false
    errorMessage.value = ''
    if (props.status >= 2) void load(syncChanged ? 1 : page.value)
  },
  { immediate: true },
)
const formatFailureCopyText = (failure: SyncScanFailure) =>
  `${failure.kind === 'directory' ? '目录' : '文件'} ${failure.path}：${failure.reason}`

const allFailuresCopyText = computed(() => entries.value.map(formatFailureCopyText).join('\n'))

onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <div
    v-loading="showInitialLoading"
    :aria-busy="showInitialLoading || isPageRefreshing || undefined"
  >
    <div v-if="isPageRefreshing" class="qms-refresh-bar" aria-hidden="true" />
    <span v-if="errorMessage" class="scan-failures-error" role="alert"
      >{{ errorMessage }} <el-button link @click="load(requestedPage)">重试</el-button></span
    >
    <div
      v-if="entries.length"
      :class="['scan-failures-container', { 'qms-refresh-dimmed': isPageRefreshing }]"
      :inert="isPageRefreshing || undefined"
    >
      <div class="scan-failures-toolbar">
        <CopyTextButton
          :text="allFailuresCopyText"
          label="复制本页失败记录"
          aria-label="复制本页失败记录"
        />
      </div>
      <ul class="scan-failures">
        <li
          v-for="(failure, index) in entries"
          :key="`${failure.kind}:${failure.path}:${index}`"
          class="scan-failure-item"
        >
          <span class="scan-failure-text qms-mono">{{ formatFailureCopyText(failure) }}</span>
          <CopyTextButton
            :text="formatFailureCopyText(failure)"
            icon-only
            :aria-label="`复制失败记录 ${failure.path}`"
          />
        </li>
      </ul>
    </div>
    <span v-else-if="!loading && !errorMessage">{{ recorded ? '无失败范围' : '未记录' }}</span>
    <!-- 保留空 @update:current-page 监听：Vue defineModel 需要显式监听 update:current-page 才能保持受控态，防止翻页失败后分页器高亮停留在失败页 -->
    <ResponsivePagination
      v-if="total > 100"
      :is-mobile="isMobile"
      mobile-layout="prev, pager, next, total"
      desktop-layout="prev, pager, next, total"
      :background="false"
      :current-page="page"
      :page-size="100"
      :total="total"
      @update:current-page="() => {}"
      @current-change="load"
    />
  </div>
</template>

<style scoped>
.scan-failures-error {
  color: var(--qms-danger, var(--el-color-danger));
}

.scan-failures-container {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.scan-failures-toolbar {
  display: flex;
  justify-content: flex-end;
}

.scan-failures {
  margin: 0;
  padding-left: 0;
  list-style: none;
  overflow-wrap: anywhere;
}

.scan-failure-item {
  display: flex;
  align-items: flex-start;
  justify-content: flex-start;
  gap: 6px;
  padding: 4px 0;
}

.scan-failure-item + .scan-failure-item {
  border-top: 1px solid var(--qms-hairline);
}

.scan-failure-text {
  flex: 0 1 auto;
  min-width: 0;
  color: var(--qms-text-primary);
}
</style>
