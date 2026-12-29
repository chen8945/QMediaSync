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
  valueKind?: 'numeric' | 'status'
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
      emby_sync_enabled,
      emby_last_sync_at,
      emby_last_status,
      jellyfin_configured,
      jellyfin_sync_enabled,
      jellyfin_last_sync_at,
      jellyfin_last_status,
    } = data.media_library
    const configuredNames: string[] = []
    if (emby_configured) configuredNames.push('Emby')
    if (jellyfin_configured) configuredNames.push('Jellyfin')
    const hasFailed =
      (emby_configured && emby_sync_enabled && emby_last_status.toLowerCase() === 'failed') ||
      (jellyfin_configured &&
        jellyfin_sync_enabled &&
        jellyfin_last_status.toLowerCase() === 'failed')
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
      tone: cron_enabled && is_overdue ? 'warning' : cron_enabled ? 'teal' : 'neutral',
      available: true,
      value: cron_enabled ? '已开启' : '未开启',
      valueKind: 'status',
      meta,
      routePath: '/database/backup/records',
    }
  })()

  return [syncTile, queuesTile, scrapeTile, mediaTile, backupTile]
})
</script>

<template>
  <section
    class="overview-grid"
    aria-label="业务总览"
    :aria-busy="(loading && !summary) || undefined"
  >
    <template v-if="loading && !summary">
      <div
        v-for="idx in 5"
        :key="`sk-${idx}`"
        class="qms-card-sm overview-tile overview-tile--skeleton"
        aria-hidden="true"
      >
        <el-skeleton animated>
          <template #template>
            <div class="overview-skeleton-head">
              <el-skeleton-item variant="text" style="width: 52%" />
              <el-skeleton-item
                variant="rect"
                style="width: 22px; height: 22px; border-radius: 6px"
              />
            </div>
            <el-skeleton-item variant="h3" style="width: 44%; margin-top: 8px" />
            <el-skeleton-item variant="text" style="width: 72%; margin-top: 6px" />
          </template>
        </el-skeleton>
      </div>
    </template>
    <button
      v-else
      v-for="tile in tiles"
      :key="tile.key"
      type="button"
      class="qms-card-sm overview-tile"
      :class="[`tone-${tile.tone}`, { 'is-status-tile': tile.valueKind === 'status' }]"
      @click="emit('navigate', tile.routePath)"
    >
      <span class="tile-header">
        <span class="tile-label">{{ tile.label }}</span>
        <span class="tile-icon" aria-hidden="true">
          <el-icon><component :is="tile.icon" /></el-icon>
        </span>
      </span>
      <span class="tile-value-row">
        <span
          :key="String(tile.value)"
          class="tile-value qms-value-in"
          :class="{
            'qms-tabular': tile.valueKind !== 'status' && tile.available,
            'is-status-text': tile.valueKind === 'status' && tile.available,
            'is-unavailable': !tile.available,
          }"
        >
          {{ tile.value }}
        </span>
        <span v-if="tile.unit && tile.available" class="tile-unit">{{ tile.unit }}</span>
      </span>
      <el-tooltip
        :content="tile.meta"
        placement="bottom"
        popper-class="qms-contained-tooltip"
        :popper-options="{ strategy: 'fixed' }"
      >
        <span class="tile-meta qms-tabular">{{ tile.meta }}</span>
      </el-tooltip>
    </button>
  </section>
</template>

<style scoped>
.overview-grid {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 12px;
  width: 100%;
}

.overview-tile {
  position: relative;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  gap: 4px;
  min-width: 0;
  min-height: 82px;
  padding: 11px 13px;
  text-align: left;
  cursor: pointer;
  font: inherit;
  color: inherit;
  background: var(--qms-tile-bg, var(--qms-bg-surface));
  border-radius: var(--qms-tile-shape, var(--qms-radius-inner));
  box-shadow: var(--qms-shadow-sm), var(--qms-tile-rim, var(--qms-card-bevel, none));
  transition:
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out),
    border-color var(--qms-duration-fast, 120ms) var(--qms-ease-out),
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out);
}

@media (hover: hover) {
  .overview-tile:hover {
    border-color: var(--qms-brand-border, var(--qms-border-default, var(--el-border-color)));
  }
}

.overview-tile:active {
  transform: scale(0.985);
}

.overview-tile--skeleton {
  cursor: default;
  pointer-events: none;
}

.overview-skeleton-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.overview-tile:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: 2px;
}

.tile-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
  min-width: 0;
}

.tile-label {
  min-width: 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 500;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.tile-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border-radius: var(--qms-tile-icon-shape, var(--qms-radius-sm, 6px));
  border: 1px solid var(--qms-tile-icon-border, transparent);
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

.tile-value-row {
  display: inline-flex;
  align-items: baseline;
  gap: 4px;
  min-height: 24px;
  min-width: 0;
}

.tile-value {
  font-family: var(--qms-font-metric, var(--qms-font-sans));
  font-size: 22px;
  font-weight: var(--qms-display-weight, 700);
  line-height: 1.18;
  letter-spacing: var(--qms-display-tracking, -0.02em);
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.tile-value.is-status-text {
  font-family: var(--qms-font-sans);
  display: inline-flex;
  align-items: center;
  align-self: center;
  padding: 2px 9px;
  border-radius: var(--qms-radius-pill, 999px);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 600;
  line-height: 1.3;
  letter-spacing: 0;
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.tone-brand .tile-value.is-status-text {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.tone-teal .tile-value.is-status-text {
  background: var(--qms-teal-soft, var(--el-color-success-light-9));
  color: var(--qms-teal, var(--el-color-success));
}

.tone-warning .tile-value.is-status-text {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
}

.tone-danger .tile-value.is-status-text {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

.tile-value.is-unavailable {
  font-family: var(--qms-font-sans);
  align-self: center;
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 500;
  letter-spacing: 0;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.tile-unit {
  font-size: 11.5px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
}

.tile-meta {
  display: block;
  width: 100%;
  font-size: 11.5px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  line-height: 1.3;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

@media (max-width: 1024px) {
  .overview-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}

@media (max-width: 768px) {
  .overview-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 10px;
  }

  .overview-tile {
    min-height: 76px;
    padding: 10px 12px;
  }

  .tile-value {
    font-size: 18px;
  }

  .overview-tile:last-child {
    grid-column: 1 / -1;
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    grid-template-rows: auto auto;
    align-items: center;
    column-gap: 10px;
    row-gap: 2px;
    min-height: 56px;
    padding: 10px 12px;
  }

  .overview-tile:last-child .tile-header {
    display: contents;
  }

  .overview-tile:last-child .tile-icon {
    grid-column: 1;
    grid-row: 1 / 3;
  }

  .overview-tile:last-child .tile-label {
    grid-column: 2;
    grid-row: 1;
    align-self: end;
  }

  .overview-tile:last-child .tile-meta {
    grid-column: 2;
    grid-row: 2;
    align-self: start;
  }

  .overview-tile:last-child .tile-value-row {
    grid-column: 3;
    grid-row: 1 / 3;
    justify-self: end;
    align-self: center;
    min-height: 0;
  }
}

@media (max-width: 360px) {
  .overview-grid {
    grid-template-columns: 1fr;
  }

  .overview-tile:last-child {
    grid-column: auto;
    display: flex;
    flex-direction: column;
    align-items: stretch;
    gap: 4px;
    min-height: 76px;
    padding: 10px 12px;
  }

  .overview-tile:last-child .tile-header {
    display: flex;
  }

  .overview-tile:last-child .tile-value-row {
    justify-self: auto;
    align-self: flex-start;
    min-height: 24px;
  }
}
</style>
