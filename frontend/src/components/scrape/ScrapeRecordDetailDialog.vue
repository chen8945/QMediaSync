<template>
  <el-dialog
    :model-value="visible"
    title="刮削详情"
    width="600px"
    @update:model-value="emit('update:visible', $event)"
  >
    <div v-if="record" class="detail-content">
      <el-descriptions border direction="vertical">
        <el-descriptions-item label="原始路径">
          <el-tooltip :content="record.path" placement="top">
            <pre class="detail-pre">{{ record.path }}</pre>
          </el-tooltip>
        </el-descriptions-item>
        <el-descriptions-item label="原始文件名">
          <el-tooltip :content="record.file_name" placement="top">
            <pre class="detail-pre">{{ record.file_name }}</pre>
          </el-tooltip>
        </el-descriptions-item>
        <el-descriptions-item label="识别名称">{{ record.media_name || '-' }}</el-descriptions-item>
        <el-descriptions-item label="识别年份">{{ record.year || '-' }}</el-descriptions-item>
        <el-descriptions-item label="识别类型">{{ typeLabel }}</el-descriptions-item>
        <el-descriptions-item label="二级分类">{{
          record.category_name || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="新文件夹">{{
          record.new_dest_path || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="新文件名">{{
          record.new_dest_name || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="TMDB ID">{{ record.tmdb_id || '-' }}</el-descriptions-item>
        <el-descriptions-item label="季集">
          <span v-if="record.type === 'tvshow'">
            S{{ record.season_number }}E{{ record.episode_number }}
          </span>
          <span v-else>-</span>
        </el-descriptions-item>
        <el-descriptions-item label="集名称">{{ record.episode_name || '-' }}</el-descriptions-item>
        <el-descriptions-item label="音轨数量">{{
          record.audio_count || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="字幕数量">{{
          record.subtitle_count || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="分辨率">{{ record.resolution || '-' }}</el-descriptions-item>
        <el-descriptions-item label="分辨率等级">{{
          record.resolution_level || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="HDR">{{ record.is_hdr ? '是' : '否' }}</el-descriptions-item>
        <el-descriptions-item label="状态">{{ statusLabel }}</el-descriptions-item>
        <el-descriptions-item label="识别时间">{{
          formatDateTime(record.scanned_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="刮削时间">{{
          formatDateTime(record.scraped_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="失败原因">
          <pre v-if="record.failed_reason" class="detail-pre">{{ record.failed_reason }}</pre>
          <span v-else>-</span>
        </el-descriptions-item>
      </el-descriptions>
    </div>
  </el-dialog>
</template>

<script setup lang="ts">
import type { ScrapeRecord } from '@/api/scrapeRecords'
import { formatDateTime } from '@/utils/timeUtils'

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
  max-height: 400px;
  overflow-y: auto;
}

.detail-pre {
  margin: 0;
  white-space: pre-wrap;
  word-break: break-all;
  max-height: 100px;
  overflow: auto;
}
</style>
