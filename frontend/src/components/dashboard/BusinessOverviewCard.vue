<script setup lang="ts">
import { computed, type Component } from 'vue'
import { Coin, Film, FolderOpened, Upload, VideoPlay } from '@element-plus/icons-vue'
import type { DashboardSummary } from '@/api/dashboard'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { formatRelativeTime } from '@/utils/timeUtils'

const props = withDefaults(
  defineProps<{
    summary: DashboardSummary | null
    loading?: boolean
  }>(),
  {
    loading: false,
  },
)

const emit = defineEmits<{
  navigate: [path: string]
}>()

const relativeNowMs = useRelativeTimeNow()

interface OverviewTile {
  key: string
  label: string
  icon: Component
  tone: 'brand' | 'teal' | 'warning' | 'danger' | 'neutral'
  available: boolean
  value: string | number
  unit?: string
  meta: string
  routePath: string
}

const formatLatestMediaSync = (embyAt: number, jellyfinAt: number): number =>
  Math.max(embyAt > 0 ? embyAt : 0, jellyfinAt > 0 ? jellyfinAt : 0)

const tiles = computed<OverviewTile[]>(() => {
  const data = props.summary
  const now = relativeNowMs.value

  const syncTile: OverviewTile = (() => {
    if (!data || !data.sync.available) {
      return {
        key: 'sync',
        label: '同步目录',
        icon: FolderOpened,
        tone: 'neutral',
        available: false,
        value: '暂不可用',
        meta: '同步状态读取失败',
        routePath: '/sync-directories',
      }
    }
    const { total, running, waiting, cron_enabled, failed_24h } = data.sync
    const parts: string[] = []
    if (running > 0) parts.push(`运行中 ${running}`)
    if (waiting > 0) parts.push(`等待 ${waiting}`)
    parts.push(`定时 ${cron_enabled}`)
    if (failed_24h > 0) parts.push(`24h 失败 ${failed_24h}`)
    return {
      key: 'sync',
      label: '同步目录',
      icon: FolderOpened,
      tone: failed_24h > 0 ? 'danger' : running > 0 ? 'brand' : 'teal',
      available: true,
      value: total,
      unit: '个',
      meta: parts.join(' · '),
      routePath: '/sync-directories',
    }
  })()

  const queuesTile: OverviewTile = (() => {
    if (!data || !data.queues.available) {
      return {
        key: 'queues',
        label: '传输队列',
        icon: Upload,
        tone: 'neutral',
        available: false,
        value: '暂不可用',
        meta: '队列状态读取失败',
        routePath: '/upload-queue',
      }
    }
    const { upload_active, upload_failed, download_active, download_failed } = data.queues
    const activeTotal = upload_active + download_active
    const failedTotal = upload_failed + download_failed
    const parts = [`上传 ${upload_active}`, `下载 ${download_active}`]
    if (failedTotal > 0) parts.push(`失败 ${failedTotal}`)
    const targetRoute =
      upload_failed > 0
        ? '/upload-queue?status=failed'
        : download_failed > 0
          ? '/download-queue?status=failed'
          : download_active > 0 && upload_active === 0
            ? '/download-queue'
            : '/upload-queue'
    return {
      key: 'queues',
      label: '传输队列',
      icon: Upload,
      tone: failedTotal > 0 ? 'warning' : activeTotal > 0 ? 'brand' : 'teal',
      available: true,
      value: activeTotal,
      unit: '进行中',
      meta: parts.join(' · '),
      routePath: targetRoute,
    }
  })()

  const scrapeTile: OverviewTile = (() => {
    if (!data || !data.scrape.available) {
      return {
        key: 'scrape',
        label: '刮削目录',
        icon: Film,
        tone: 'neutral',
        available: false,
        value: '暂不可用',
        meta: '刮削状态读取失败',
        routePath: '/scrape-paths',
      }
    }
    const { total, running, failed_total } = data.scrape
    const parts: string[] = [running > 0 ? `刮削中 ${running}` : '空闲']
    if (failed_total > 0) parts.push(`失败 ${failed_total}`)
    return {
      key: 'scrape',
      label: '刮削目录',
      icon: Film,
      tone: failed_total > 0 ? 'warning' : running > 0 ? 'brand' : 'teal',
      available: true,
      value: total,
      unit: '个',
      meta: parts.join(' · '),
      routePath: '/scrape-paths',
    }
  })()

  const mediaTile: OverviewTile = (() => {
    if (!data || !data.media_library.available) {
      return {
        key: 'media-library',
        label: '媒体库',
        icon: VideoPlay,
        tone: 'neutral',
        available: false,
        value: '暂不可用',
        meta: '媒体库状态读取失败',
        routePath: '/settings/media-library',
      }
    }
    const {
      emby_configured,
      emby_last_sync_at,
      emby_last_status,
      jellyfin_configured,
      jellyfin_last_sync_at,
      jellyfin_last_status,
    } = data.media_library
    const configuredNames: string[] = []
    if (emby_configured) configuredNames.push('Emby')
    if (jellyfin_configured) configuredNames.push('Jellyfin')
    const hasFailed =
      (emby_configured && emby_last_status.toLowerCase() === 'failed') ||
      (jellyfin_configured && jellyfin_last_status.toLowerCase() === 'failed')
    const latestSync = formatLatestMediaSync(emby_last_sync_at, jellyfin_last_sync_at)
    const meta =
      configuredNames.length === 0
        ? '尚未配置媒体服务器'
        : latestSync > 0
          ? `${configuredNames.join(' / ')} · ${formatRelativeTime(latestSync, now)}`
          : `${configuredNames.join(' / ')} · 尚未同步`
    return {
      key: 'media-library',
      label: '媒体库',
      icon: VideoPlay,
      tone: hasFailed ? 'warning' : configuredNames.length > 0 ? 'teal' : 'neutral',
      available: true,
      value: configuredNames.length,
      unit: '已接入',
      meta,
      routePath: '/settings/media-library',
    }
  })()

  const backupTile: OverviewTile = (() => {
    if (!data || !data.backup.available) {
      return {
        key: 'backup',
        label: '数据库备份',
        icon: Coin,
        tone: 'neutral',
        available: false,
        value: '暂不可用',
        meta: '备份状态读取失败',
        routePath: '/database/backup/records',
      }
    }
    const { cron_enabled, last_success_at, is_overdue } = data.backup
    const meta =
      last_success_at > 0
        ? `最近成功 ${formatRelativeTime(last_success_at, now)}`
        : '尚无成功备份记录'
    return {
      key: 'backup',
      label: '数据库备份',
      icon: Coin,
      tone: is_overdue ? 'warning' : cron_enabled ? 'teal' : 'neutral',
      available: true,
      value: cron_enabled ? '已开启' : '未开启',
      meta,
      routePath: '/database/backup/records',
    }
  })()

  return [syncTile, queuesTile, scrapeTile, mediaTile, backupTile]
})
</script>

<template>
  <section v-loading="loading && !summary" class="qms-card-sm overview-strip" aria-label="业务总览">
    <button
      v-for="tile in tiles"
      :key="tile.key"
      type="button"
      class="overview-tile"
      :class="`tone-${tile.tone}`"
      @click="emit('navigate', tile.routePath)"
    >
      <div class="tile-main-row">
        <span class="tile-heading">
          <span class="tile-icon" aria-hidden="true">
            <el-icon><component :is="tile.icon" /></el-icon>
          </span>
          <span class="tile-label">{{ tile.label }}</span>
        </span>
        <span class="tile-value-row">
          <span
            :key="String(tile.value)"
            class="tile-value qms-value-in qms-tabular"
            :class="{ 'is-unavailable': !tile.available }"
          >
            {{ tile.value }}
          </span>
          <span v-if="tile.unit && tile.available" class="tile-unit">{{ tile.unit }}</span>
        </span>
      </div>
      <div class="tile-meta" :title="tile.meta">{{ tile.meta }}</div>
    </button>
  </section>
</template>

<style scoped>
.overview-strip {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  padding: 0;
  overflow: hidden;
}

.overview-tile {
  position: relative;
  display: flex;
  flex-direction: column;
  justify-content: center;
  gap: 5px;
  min-width: 0;
  padding: 11px 14px;
  border: 0;
  border-right: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  background: transparent;
  text-align: left;
  cursor: pointer;
  font: inherit;
  color: inherit;
  transition: background-color var(--qms-duration-fast) var(--qms-ease-out);
}

.overview-tile:last-child {
  border-right: 0;
}

@media (hover: hover) {
  .overview-tile:hover {
    background: var(--qms-bg-grouped, var(--el-fill-color-light));
  }
}

.overview-tile:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: -2px;
  z-index: 1;
}

.tile-main-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  width: 100%;
  min-width: 0;
}

.tile-heading {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.tile-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border-radius: var(--qms-radius-xs, 6px);
  font-size: 13px;
  flex-shrink: 0;
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.tone-brand .tile-icon {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.tone-teal .tile-icon {
  background: var(--qms-teal-soft, var(--el-color-success-light-9));
  color: var(--qms-teal, var(--el-color-success));
}

.tone-warning .tile-icon {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
}

.tone-danger .tile-icon {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

.tile-label {
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 500;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.tile-value-row {
  display: inline-flex;
  align-items: baseline;
  gap: 3px;
  flex-shrink: 0;
}

.tile-value {
  font-size: 18px;
  font-weight: 700;
  line-height: 1.2;
  letter-spacing: -0.02em;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.tile-value.is-unavailable {
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 500;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.tile-unit {
  font-size: 11px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
}

.tile-meta {
  width: 100%;
  font-size: 11.5px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  line-height: 1.35;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

@media (max-width: 1024px) {
  .overview-strip {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .overview-tile {
    border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  }

  .overview-tile:nth-child(3n) {
    border-right: 0;
  }

  .overview-tile:nth-child(n + 4) {
    border-bottom: 0;
  }
}

@media (max-width: 768px) {
  .overview-strip {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .overview-tile {
    padding: 10px 12px;
    border-right: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
    border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  }

  .overview-tile:nth-child(3n) {
    border-right: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  }

  .overview-tile:nth-child(2n),
  .overview-tile:last-child {
    border-right: 0;
  }

  .overview-tile:nth-child(n + 4) {
    border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  }

  .overview-tile:last-child {
    grid-column: 1 / -1;
    border-bottom: 0;
  }

  .tile-value {
    font-size: 17px;
  }
}

@media (max-width: 360px) {
  .overview-strip {
    grid-template-columns: 1fr;
  }

  .overview-tile,
  .overview-tile:nth-child(3n),
  .overview-tile:nth-child(2n) {
    grid-column: auto;
    border-right: 0;
    border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  }

  .overview-tile:last-child {
    border-bottom: 0;
  }
}
</style>
