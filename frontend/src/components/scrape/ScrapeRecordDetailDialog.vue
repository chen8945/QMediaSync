<template>
  <el-dialog
    :model-value="visible"
    title="刮削详情"
    width="min(600px, calc(100vw - 32px))"
    @update:model-value="emit('update:visible', $event)"
  >
    <div v-if="record" class="detail-content">
      <div class="qms-detail-card scrape-detail-card">
        <el-descriptions
          class="scrape-detail"
          :column="isMobile ? 1 : 2"
          direction="vertical"
          size="small"
        >
          <el-descriptions-item label="原始路径" :span="fullSpan">
            <template #label>
              <span class="scrape-detail__label">
                <span>原始路径</span>
                <CopyTextButton
                  v-if="record.path"
                  :text="record.path"
                  icon-only
                  aria-label="复制原始路径"
                />
              </span>
            </template>
            <div class="scrape-detail__row">
              <pre class="detail-pre scrape-detail__value">{{ record.path || '-' }}</pre>
            </div>
          </el-descriptions-item>
          <el-descriptions-item label="原始文件名" :span="fullSpan">
            <template #label>
              <span class="scrape-detail__label">
                <span>原始文件名</span>
                <CopyTextButton
                  v-if="record.file_name"
                  :text="record.file_name"
                  icon-only
                  aria-label="复制原始文件名"
                />
              </span>
            </template>
            <div class="scrape-detail__row">
              <pre class="detail-pre scrape-detail__value">{{ record.file_name || '-' }}</pre>
            </div>
          </el-descriptions-item>
          <el-descriptions-item label="识别名称">{{
            record.media_name || '-'
          }}</el-descriptions-item>
          <el-descriptions-item label="识别年份"
            ><span class="qms-tabular">{{ record.year || '-' }}</span></el-descriptions-item
          >
          <el-descriptions-item label="识别类型">{{ typeLabel }}</el-descriptions-item>
          <el-descriptions-item label="二级分类">{{
            record.category_name || '-'
          }}</el-descriptions-item>
          <el-descriptions-item label="新文件夹" :span="fullSpan">
            <template #label>
              <span class="scrape-detail__label">
                <span>新文件夹</span>
                <CopyTextButton
                  v-if="record.new_dest_path"
                  :text="record.new_dest_path"
                  icon-only
                  aria-label="复制新文件夹"
                />
              </span>
            </template>
            <div class="scrape-detail__row">
              <span class="scrape-detail__value scrape-detail__value--long">{{
                record.new_dest_path || '-'
              }}</span>
            </div>
          </el-descriptions-item>
          <el-descriptions-item label="新文件名" :span="fullSpan">
            <template #label>
              <span class="scrape-detail__label">
                <span>新文件名</span>
                <CopyTextButton
                  v-if="record.new_dest_name"
                  :text="record.new_dest_name"
                  icon-only
                  aria-label="复制新文件名"
                />
              </span>
            </template>
            <div class="scrape-detail__row">
              <span class="scrape-detail__value scrape-detail__value--long">{{
                record.new_dest_name || '-'
              }}</span>
            </div>
          </el-descriptions-item>
          <el-descriptions-item label="TMDB ID">
            <template #label>
              <span class="scrape-detail__label">
                <span>TMDB ID</span>
                <CopyTextButton
                  v-if="record.tmdb_id"
                  :text="String(record.tmdb_id)"
                  icon-only
                  aria-label="复制 TMDB ID"
                />
              </span>
            </template>
            <div class="scrape-detail__row">
              <span class="scrape-detail__value qms-mono qms-tabular">{{
                record.tmdb_id || '-'
              }}</span>
            </div>
          </el-descriptions-item>
          <el-descriptions-item label="季集">
            <span v-if="record.type === 'tvshow'" class="qms-mono qms-tabular">
              S{{ record.season_number }}E{{ record.episode_number }}
            </span>
            <span v-else>-</span>
          </el-descriptions-item>
          <el-descriptions-item label="集名称">{{
            record.episode_name || '-'
          }}</el-descriptions-item>
          <el-descriptions-item label="音轨数量"
            ><span class="qms-tabular">{{ record.audio_count || '-' }}</span></el-descriptions-item
          >
          <el-descriptions-item label="字幕数量"
            ><span class="qms-tabular">{{
              record.subtitle_count || '-'
            }}</span></el-descriptions-item
          >
          <el-descriptions-item label="分辨率">{{ record.resolution || '-' }}</el-descriptions-item>
          <el-descriptions-item label="分辨率等级">{{
            record.resolution_level || '-'
          }}</el-descriptions-item>
          <el-descriptions-item label="HDR">{{ record.is_hdr ? '是' : '否' }}</el-descriptions-item>
          <el-descriptions-item label="状态">{{ statusLabel }}</el-descriptions-item>
          <el-descriptions-item label="识别时间"
            ><span class="qms-tabular">{{
              formatDateTime(record.scanned_at)
            }}</span></el-descriptions-item
          >
          <el-descriptions-item label="刮削时间" :span="fullSpan"
            ><span class="qms-tabular">{{
              formatDateTime(record.scraped_at)
            }}</span></el-descriptions-item
          >
          <el-descriptions-item label="失败原因" :span="fullSpan">
            <template #label>
              <span class="scrape-detail__label">
                <span>失败原因</span>
                <CopyTextButton
                  v-if="record.failed_reason"
                  :text="record.failed_reason"
                  icon-only
                  aria-label="复制失败原因"
                />
              </span>
            </template>
            <div v-if="record.failed_reason" class="scrape-detail__row">
              <pre class="detail-pre scrape-detail__value scrape-detail__value--danger">{{
                record.failed_reason
              }}</pre>
            </div>
            <span v-else>-</span>
          </el-descriptions-item>
        </el-descriptions>
      </div>
    </div>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import type { ScrapeRecord } from '@/api/scrapeRecords'
import { useDeviceType } from '@/composables/useDeviceType'
import { formatDateTime } from '@/utils/timeUtils'

const { isMobile } = useDeviceType()
const fullSpan = computed(() => (isMobile.value ? 1 : 2))

defineProps<{
  visible: boolean
  record: ScrapeRecord | null
  typeLabel: string
  statusLabel: string
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
}>()
</script>

<style scoped>
.detail-content {
  max-height: 460px;
  overflow-y: auto;
}

.scrape-detail-card {
  min-width: 0;
}

.scrape-detail :deep(.el-descriptions__body) {
  background: transparent;
}

.scrape-detail :deep(.el-descriptions__table) {
  width: 100%;
  table-layout: fixed;
  border-collapse: separate;
  border-spacing: 0;
}

.scrape-detail
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
  ) {
  padding: 6px 12px 2px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 400;
}

.scrape-detail
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
  ) {
  padding: 0 12px 10px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 500;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.scrape-detail__label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  max-width: 100%;
}

.scrape-detail__row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  min-width: 0;
}

.scrape-detail__value {
  flex: 1 1 auto;
  min-width: 0;
  font-variant-numeric: tabular-nums;
  color: var(--qms-text-primary);
}

.scrape-detail__value--long {
  white-space: pre-wrap;
}

.scrape-detail__value--danger {
  color: var(--qms-danger);
}

.detail-pre {
  margin: 0;
  font-family: var(--qms-font-mono);
  white-space: pre-wrap;
  word-break: break-all;
  max-height: 120px;
  overflow: auto;
}

@media (max-width: 768px) {
  .detail-content {
    max-height: none;
    overflow-y: visible;
  }

  .scrape-detail
    :deep(
      .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
    ),
  .scrape-detail
    :deep(
      .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
    ) {
    padding-right: 0;
  }
}
</style>
