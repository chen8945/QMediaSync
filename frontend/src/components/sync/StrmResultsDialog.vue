<script setup lang="ts">
import { onDeactivated, ref, watch } from 'vue'
import { fetchStrmResults, strmResultStatus, type StrmResult } from '@/api/strmResults'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'

const requestGate = useActiveRequestGate()
const visible = defineModel<boolean>({ required: true })
const props = defineProps<{ uploadTaskId?: number; syncPathId?: number }>()
const http = useHttpClient()
const { isMobile } = useDeviceType()
const items = ref<StrmResult[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(20)
const parent = ref<StrmResult>()
const loading = ref(false)

type StrmResultTagType = 'success' | 'primary' | 'warning' | 'danger' | 'info'

function statusTagType(status: string): StrmResultTagType {
  switch (status) {
    case 'completed':
      return 'success'
    case 'running':
    case 'finalizing':
      return 'primary'
    case 'skipped':
      return 'warning'
    case 'failed':
      return 'danger'
    default:
      return 'info'
  }
}

async function load() {
  const requestId = requestGate.next()
  loading.value = true
  try {
    const result = await fetchStrmResults(http, {
      page: page.value,
      page_size: pageSize.value,
      upload_task_id: props.uploadTaskId,
      sync_path_id: props.syncPathId,
      parent_task_id: parent.value?.id,
    })
    if (requestGate.isCurrent(requestId)) {
      items.value = result.items
      total.value = result.total
    }
  } catch (error) {
    if (requestGate.isCurrent(requestId)) {
      items.value = []
      total.value = 0
      notifyHttpError(error, '读取 STRM 结果失败')
    }
  } finally {
    if (requestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

function resizePage() {
  page.value = 1
  void load()
}

function showChildren(item?: StrmResult) {
  parent.value = item
  page.value = 1
  void load()
}

onDeactivated(() => {
  visible.value = false
  loading.value = false
})

watch(
  () => [visible.value, props.uploadTaskId, props.syncPathId],
  () => {
    requestGate.invalidate()
    if (!visible.value) {
      loading.value = false
      return
    }
    parent.value = undefined
    page.value = 1
    items.value = []
    void load()
  },
  { immediate: true },
)
</script>

<template>
  <el-dialog v-model="visible" title="STRM 处理结果" width="min(960px, calc(100vw - 32px))">
    <div class="strm-results-dialog">
      <p class="strm-results-dialog__tip">
        上传完成或 Webhook 接收成功只表示进入处理队列。已跳过的文件会保留上传源文件。
      </p>
      <div class="strm-results-dialog__toolbar">
        <el-button v-if="parent" @click="showChildren()">返回任务列表</el-button>
        <el-button :loading="loading" @click="load">刷新结果</el-button>
        <p v-if="parent" class="strm-results-dialog__scope qms-tabular">
          任务 <span class="qms-mono">#{{ parent.id }}</span> 的子项
        </p>
      </div>
      <div class="strm-results-dialog__table-wrap">
        <el-table
          class="qms-table"
          :data="items"
          v-loading="loading"
          empty-text="暂无 STRM 后处理记录"
        >
          <el-table-column prop="id" label="任务 ID" width="96">
            <template #default="{ row }">
              <span class="strm-results-dialog__id qms-mono qms-tabular">#{{ row.id }}</span>
            </template>
          </el-table-column>
          <el-table-column label="文件或目录" min-width="180"
            ><template #default="{ row }">{{
              row.file_name || row.directory_path || '批量文件'
            }}</template></el-table-column
          >
          <el-table-column label="状态" min-width="130">
            <template #default="{ row }">
              <el-tag :type="statusTagType(row.status)" size="small" effect="light">
                {{ strmResultStatus(row.status) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column label="跳过原因" min-width="140">
            <template #default="{ row }">
              <span
                v-if="row.skip_reason || row.status === 'skipped'"
                class="strm-results-dialog__skip-reason"
              >
                {{ row.skip_reason || '未记录' }}
              </span>
              <span v-else class="strm-results-dialog__muted">—</span>
            </template>
          </el-table-column>
          <el-table-column label="目录 / 批量统计" min-width="220"
            ><template #default="{ row }"
              ><template v-if="row.task_type !== 'file'"
                ><span class="qms-tabular"
                  >总计 {{ row.total_items ?? '未记录' }}，完成
                  {{ row.accepted_items ?? '未记录' }}，失败
                  {{ row.failed_items ?? '未记录' }}，跳过 {{ row.skipped_items ?? '未记录' }}</span
                ><el-button
                  class="strm-results-dialog__children-btn"
                  link
                  type="primary"
                  @click="showChildren(row)"
                  >查看子项</el-button
                ></template
              ><span v-else class="strm-results-dialog__muted">—</span></template
            ></el-table-column
          >
        </el-table>
      </div>
      <ResponsivePagination
        class="strm-results-dialog__pagination"
        v-model:current-page="page"
        v-model:page-size="pageSize"
        :total="total"
        :is-mobile="isMobile"
        @current-change="load"
        @size-change="resizePage"
      />
    </div>
  </el-dialog>
</template>

<style scoped>
.strm-results-dialog {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.strm-results-dialog__tip {
  margin: 0;
  font-size: 13px;
  line-height: 1.5;
  color: var(--qms-text-secondary);
}

.strm-results-dialog__toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.strm-results-dialog__toolbar :deep(.el-button + .el-button) {
  margin-left: 0;
}

.strm-results-dialog__scope {
  margin: 0;
  font-size: 13px;
  color: var(--qms-text-regular);
}

.strm-results-dialog__table-wrap {
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  overflow: hidden;
}

.strm-results-dialog__id {
  font-size: 12.5px;
  color: var(--qms-text-secondary);
}

.strm-results-dialog__skip-reason {
  color: var(--qms-warning);
}

.strm-results-dialog__muted {
  color: var(--qms-text-muted);
}

.strm-results-dialog__children-btn {
  margin-left: 8px;
}

.strm-results-dialog__pagination {
  margin-top: 4px;
}
</style>
