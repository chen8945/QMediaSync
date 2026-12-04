<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useTemplateRef, watch } from 'vue'
import { useHourlyStats } from '@/composables/useHourlyStats'
import { formatDateTime } from '@/utils/timeUtils'

const { hourlyStats, hourlyStatsLoading, hourlyStatsRefreshing, loadHourlyStats } = useHourlyStats()
const series = [
  { key: 'requests', label: '请求数', unit: '次' },
  { key: 'throttled', label: '限流次数', unit: '次' },
  { key: 'duration', label: '平均响应时间', unit: 'ms' },
] as const
const visible = ref({ requests: true, throttled: true, duration: true })
const hoveredHour = ref<number | null>(null)
const lockedHour = ref<number | null>(null)
const selectedHour = computed(() => lockedHour.value ?? hoveredHour.value)
const isLocked = computed(() => lockedHour.value !== null)
const plot = useTemplateRef<HTMLDivElement>('plot')
const width = ref(640)
const left = 44
const right = computed(() => width.value - 48)
const top = 28
const bottom = 224
const chartHeight = 268
const numberFormatter = new Intl.NumberFormat('zh-CN')
const axisFormatter = new Intl.NumberFormat('zh-CN', {
  notation: 'compact',
  maximumFractionDigits: 1,
})
const nonnegative = (value: unknown) => {
  const number = Number(value)
  return Number.isFinite(number) ? Math.max(0, number) : 0
}
const points = computed(() =>
  (hourlyStats.value?.hourly_stats ?? [])
    .filter((item) => Number.isFinite(item.hour_ts))
    .map((item) => ({
      hour: item.hour_ts,
      time: formatDateTime(item.hour_ts),
      requests: nonnegative(item.total_requests),
      throttled: nonnegative(item.throttled_requests),
      duration: Math.round(nonnegative(parseFloat(item.avg_duration))),
    })),
)
const hasVisibleSeries = computed(() => Object.values(visible.value).some(Boolean))
const showCounts = computed(() => visible.value.requests || visible.value.throttled)

// 四段等距刻度，最小步长为 1，零值也保留有效坐标范围。
const axisMaximum = (values: number[]) => {
  const maximum = Math.max(0, ...values)
  if (!maximum) return 4
  const step = maximum / 4
  const magnitude = 10 ** Math.floor(Math.log10(step))
  const multiplier = [1, 2, 2.5, 5, 10].find((value) => value * magnitude >= step) ?? 10
  return Math.max(1, multiplier * magnitude) * 4
}
const countMaximum = computed(() =>
  axisMaximum(
    points.value.flatMap((point) => [
      visible.value.requests ? point.requests : 0,
      visible.value.throttled ? point.throttled : 0,
    ]),
  ),
)
const durationMaximum = computed(() => axisMaximum(points.value.map((point) => point.duration)))
const stepWidth = computed(() => (right.value - left) / Math.max(1, points.value.length))
const barWidth = computed(() => Math.min(12, stepWidth.value * 0.3))
const x = (index: number) => left + (index + 0.5) * stepWidth.value
const y = (value: number, maximum: number) => bottom - (value / maximum) * (bottom - top)
const linePoints = computed(() =>
  points.value
    .map((point, index) => `${x(index)},${y(point.duration, durationMaximum.value)}`)
    .join(' '),
)
const tickIndexes = computed(() => {
  const count = Math.min(points.value.length, width.value < 480 ? 3 : 5)
  return Array.from({ length: count }, (_, index) =>
    count === 1 ? 0 : Math.round((index * (points.value.length - 1)) / (count - 1)),
  )
})
const selectedIndex = computed(() =>
  points.value.findIndex((point) => point.hour === selectedHour.value),
)
const selected = computed(() => points.value[selectedIndex.value])
let moveFrameId: number | null = null
let pendingPointerX: number | null = null

const cancelScheduledPointerMove = () => {
  if (moveFrameId !== null) {
    cancelAnimationFrame(moveFrameId)
    moveFrameId = null
  }
  pendingPointerX = null
}

const clearSelection = () => {
  cancelScheduledPointerMove()
  hoveredHour.value = null
  lockedHour.value = null
}
const resolvePointerHourAt = (clientX: number): number | null => {
  if (!plot.value || !points.value.length) return null
  // 必须使用 getBoundingClientRect() 获取 bounds.left，ResizeObserver 不提供水平视口偏移。
  const bounds = plot.value.getBoundingClientRect()
  if (!bounds.width) return null
  const position = ((clientX - bounds.left) * width.value) / bounds.width
  const index = Math.max(
    0,
    Math.min(points.value.length - 1, Math.floor((position - left) / stepWidth.value)),
  )
  return points.value[index]!.hour
}
const handlePointerMove = (event: PointerEvent) => {
  if (event.pointerType && event.pointerType !== 'mouse') return
  if (lockedHour.value !== null) return
  pendingPointerX = event.clientX
  if (moveFrameId !== null) return
  moveFrameId = requestAnimationFrame(() => {
    moveFrameId = null
    const clientX = pendingPointerX
    pendingPointerX = null
    if (clientX === null || lockedHour.value !== null) return
    const hour = resolvePointerHourAt(clientX)
    if (hour !== null) hoveredHour.value = hour
  })
}
const handlePointerDown = (event: PointerEvent) => {
  cancelScheduledPointerMove()
  const hour = resolvePointerHourAt(event.clientX)
  if (hour === null) return
  if (lockedHour.value === hour) {
    clearSelection()
  } else {
    lockedHour.value = hour
    hoveredHour.value = null
  }
}
const handlePointerLeave = (event: PointerEvent) => {
  if (event.pointerType && event.pointerType !== 'mouse') return
  cancelScheduledPointerMove()
  hoveredHour.value = null
}
const selectKey = (event: KeyboardEvent) => {
  if (!points.value.length) return
  let index = selectedIndex.value
  if (index < 0) index = event.key === 'ArrowLeft' ? points.value.length : -1
  switch (event.key) {
    case 'ArrowLeft':
      index--
      break
    case 'ArrowRight':
      index++
      break
    case 'Home':
      index = 0
      break
    case 'End':
      index = points.value.length - 1
      break
    case 'Escape':
      clearSelection()
      return
    default:
      return
  }
  event.preventDefault()
  cancelScheduledPointerMove()
  hoveredHour.value = points.value[Math.max(0, Math.min(points.value.length - 1, index))]!.hour
  lockedHour.value = null
}
watch(points, (nextPoints) => {
  if (lockedHour.value !== null && !nextPoints.some((point) => point.hour === lockedHour.value)) {
    lockedHour.value = null
  }
  if (hoveredHour.value !== null && !nextPoints.some((point) => point.hour === hoveredHour.value)) {
    hoveredHour.value = null
  }
})
let observer: ResizeObserver | undefined
onMounted(() => {
  if (!plot.value) return
  observer = new ResizeObserver(([entry]) => {
    if (entry && entry.contentRect.width > 0) width.value = Math.max(220, entry.contentRect.width)
  })
  observer.observe(plot.value)
})
onBeforeUnmount(() => {
  cancelScheduledPointerMove()
  observer?.disconnect()
})
</script>

<template>
  <section class="qms-card chart-card" v-loading="hourlyStatsLoading" aria-label="请求趋势">
    <header class="chart-header">
      <div class="chart-title-wrap">
        <span class="title-icon" aria-hidden="true">
          <span class="title-icon-bar title-icon-bar--sm"></span>
          <span class="title-icon-bar title-icon-bar--lg"></span>
          <span class="title-icon-bar title-icon-bar--md"></span>
        </span>
        <div>
          <h2>24 小时请求趋势</h2>
          <p class="chart-period qms-tabular" v-if="hourlyStats">
            {{ hourlyStats.start_date }} — {{ hourlyStats.end_date }}
          </p>
        </div>
      </div>
      <el-button
        size="small"
        :loading="hourlyStatsRefreshing"
        @click="loadHourlyStats"
        aria-label="刷新请求趋势"
        >刷新</el-button
      >
    </header>

    <div v-if="hourlyStats" class="chart-summary" aria-label="请求汇总">
      <div class="summary-item">
        <span>总请求</span><strong>{{ numberFormatter.format(hourlyStats.total_requests) }}</strong>
      </div>
      <div class="summary-item" :class="{ 'summary-danger': hourlyStats.total_throttled > 0 }">
        <span>总限流</span
        ><strong>{{ numberFormatter.format(hourlyStats.total_throttled) }}</strong>
      </div>
    </div>

    <div v-if="points.length" class="chart-legend" aria-label="显示的数据系列">
      <button
        v-for="item in series"
        :key="item.key"
        type="button"
        :class="[item.key, { muted: !visible[item.key] }]"
        :aria-pressed="visible[item.key]"
        @click="visible[item.key] = !visible[item.key]"
      >
        <span class="series-marker" aria-hidden="true" />{{ item.label
        }}<span v-if="item.key === 'duration'" class="legend-unit">ms</span>
      </button>
    </div>

    <div
      ref="plot"
      class="chart-plot"
      :tabindex="points.length ? 0 : undefined"
      role="group"
      aria-label="每小时请求趋势，使用左右方向键查看，Home 和 End 跳到首尾，Escape 清除选择"
      @keydown="selectKey"
      @blur="clearSelection"
    >
      <svg
        v-if="points.length"
        :viewBox="`0 0 ${width} ${chartHeight}`"
        role="img"
        aria-label="请求数与限流次数柱形图、平均响应时间折线图"
        @pointermove="handlePointerMove"
        @pointerdown="handlePointerDown"
        @pointerleave="handlePointerLeave"
      >
        <g class="axis-labels" aria-hidden="true">
          <text v-if="showCounts" :x="left" y="14">次数</text>
          <text v-if="visible.duration" :x="right" y="14" text-anchor="end">响应时间 / ms</text>
          <g v-for="tick in 5" :key="tick">
            <line
              class="grid-line"
              :x1="left"
              :x2="right"
              :y1="y(tick - 1, 4)"
              :y2="y(tick - 1, 4)"
            />
            <text v-if="showCounts" :x="left - 8" :y="y(tick - 1, 4) + 4" text-anchor="end">
              {{ axisFormatter.format(((tick - 1) * countMaximum) / 4) }}
            </text>
            <text v-if="visible.duration" :x="right + 8" :y="y(tick - 1, 4) + 4">
              {{ axisFormatter.format(((tick - 1) * durationMaximum) / 4) }}
            </text>
          </g>
          <g v-for="index in tickIndexes" :key="index">
            <text :x="x(index)" y="244" text-anchor="middle">
              {{ points[index]!.time.slice(11, 16) }}
            </text>
            <text class="date-label" :x="x(index)" y="260" text-anchor="middle">
              {{ points[index]!.time.slice(5, 10) }}
            </text>
          </g>
        </g>
        <rect
          v-if="selected && hasVisibleSeries"
          class="selection-band"
          :class="{ 'is-locked': isLocked }"
          :x="x(selectedIndex) - stepWidth / 2"
          :y="top"
          :width="stepWidth"
          :height="bottom - top"
          rx="4"
        />
        <g v-for="(point, index) in points" :key="point.hour" aria-hidden="true">
          <rect
            v-if="visible.requests && point.requests > 0"
            class="requests bar"
            :x="x(index) - barWidth - 1"
            :y="y(point.requests, countMaximum)"
            :width="barWidth"
            :height="bottom - y(point.requests, countMaximum)"
            rx="2"
          />
          <rect
            v-if="visible.throttled && point.throttled > 0"
            class="throttled bar"
            :x="x(index) + 1"
            :y="y(point.throttled, countMaximum)"
            :width="barWidth"
            :height="bottom - y(point.throttled, countMaximum)"
            rx="2"
          />
        </g>
        <polyline
          v-if="visible.duration"
          class="duration trend-line"
          :points="linePoints"
          aria-hidden="true"
        />
        <circle
          v-if="visible.duration && (selected || points.length === 1)"
          class="duration trend-dot"
          :cx="x(selected ? selectedIndex : 0)"
          :cy="y((selected ?? points[0]!).duration, durationMaximum)"
          r="4"
          aria-hidden="true"
        />
        <text
          v-if="!hasVisibleSeries"
          class="axis-labels"
          :x="width / 2"
          y="130"
          text-anchor="middle"
        >
          点击图例显示数据
        </text>
      </svg>
      <el-empty v-else description="暂无统计数据" :image-size="60" />
    </div>

    <div v-if="points.length" class="chart-detail" aria-live="polite" aria-atomic="true">
      <template v-if="selected && hasVisibleSeries">
        <div class="chart-detail-header">
          <time>{{ selected.time }}</time>
          <span v-if="isLocked" class="chart-detail-lock">已锁定</span>
        </div>
        <dl>
          <template v-for="item in series" :key="item.key">
            <div v-if="visible[item.key]">
              <dt :class="item.key">
                <span class="series-marker" aria-hidden="true" />{{ item.label }}
              </dt>
              <dd>
                {{ numberFormatter.format(selected[item.key]) }} <span>{{ item.unit }}</span>
              </dd>
            </div>
          </template>
        </dl>
      </template>
      <p v-else class="chart-detail-placeholder">
        {{ hasVisibleSeries ? '悬停或点击柱条查看该时段详情' : '点击上方图例显示数据系列' }}
      </p>
    </div>
  </section>
</template>

<style scoped>
.chart-card {
  display: flex;
  flex-direction: column;
  min-width: 0;
  padding: 20px;
}
.chart-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 16px;
}
.chart-title-wrap {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
h2 {
  margin: 0;
  font-size: 14.5px;
  font-weight: 600;
  line-height: 1.3;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}
.title-icon {
  display: inline-flex;
  align-items: flex-end;
  justify-content: center;
  gap: 2.5px;
  width: 34px;
  height: 34px;
  padding-bottom: 9px;
  box-sizing: border-box;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-teal-soft, var(--el-color-primary-light-9));
  color: var(--qms-teal, var(--el-color-primary));
  flex-shrink: 0;
}
.title-icon-bar {
  width: 3px;
  border-radius: 2px;
  background: currentColor;
}
.title-icon-bar--sm {
  height: 7px;
  opacity: 0.65;
}
.title-icon-bar--lg {
  height: 15px;
}
.title-icon-bar--md {
  height: 11px;
  opacity: 0.85;
}
.chart-period {
  margin: 2px 0 0;
  color: var(--qms-text-muted, var(--el-text-color-secondary));
  font-size: 12px;
}
.chart-summary {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  margin-bottom: 14px;
}
.summary-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 12px 16px;
  border-radius: var(--qms-radius-inner, 12px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
}
.summary-item > span {
  font-size: 12px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}
.summary-item strong {
  font-size: 22px;
  font-weight: 700;
  letter-spacing: -0.02em;
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}
.summary-danger {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
}
.summary-danger strong {
  color: var(--qms-danger, var(--el-color-danger));
}
.chart-legend {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 10px;
  margin-bottom: 8px;
}
.chart-legend button {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-height: 28px;
  padding: 4px 10px;
  border: 0;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  font: inherit;
  font-size: 12px;
  color: var(--qms-text-regular, var(--el-text-color-regular));
  cursor: pointer;
}
.chart-legend button:hover {
  background: var(--qms-bg-track, var(--el-fill-color));
}
.legend-unit {
  color: var(--qms-text-muted, var(--el-text-color-secondary));
  font-size: 10px;
}
.chart-legend button.muted {
  opacity: 0.45;
  text-decoration: line-through;
}
.series-marker {
  display: inline-block;
  flex: 0 0 auto;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--series-color);
}
.requests {
  --series-color: var(--qms-brand, var(--el-color-primary));
}
.throttled {
  --series-color: var(--qms-danger, var(--el-color-danger));
}
.duration {
  --series-color: var(--qms-teal, var(--el-color-success));
}
.duration .series-marker {
  width: 12px;
  height: 3px;
  border-radius: 2px;
}
.chart-plot {
  flex: 1 1 auto;
  display: flex;
  align-items: center;
  min-height: 268px;
  border-radius: var(--qms-radius-control, 10px);
}
.chart-plot:focus-visible,
.chart-legend button:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: 2px;
}
svg {
  display: block;
  width: 100%;
  height: 268px;
  touch-action: pan-y;
  cursor: pointer;
}
.axis-labels {
  fill: var(--qms-text-muted, var(--el-text-color-secondary));
  font-size: 11px;
}
.date-label {
  fill: var(--qms-text-muted, var(--el-text-color-placeholder));
  font-size: 10px;
}
.grid-line {
  stroke: var(--qms-chart-grid, var(--el-border-color-lighter));
  stroke-dasharray: 3 5;
}
.bar {
  fill: var(--series-color);
  opacity: 0.86;
}
.selection-band {
  fill: var(--qms-brand-soft, var(--el-color-primary-light-9));
}
.selection-band.is-locked {
  fill: var(--qms-brand-border, var(--el-color-primary-light-8));
}
.trend-line {
  fill: none;
  stroke: var(--series-color);
  stroke-width: 2.5;
  stroke-linejoin: round;
  stroke-linecap: round;
}
.trend-dot {
  fill: var(--series-color);
  stroke: var(--qms-bg-surface, var(--el-bg-color));
  stroke-width: 2;
}
.chart-detail {
  display: flex;
  flex-direction: column;
  justify-content: center;
  min-height: 83px;
  box-sizing: border-box;
  margin-top: 10px;
  padding: 10px 14px;
  border-radius: var(--qms-radius-inner, 12px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
}
.chart-detail-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.chart-detail time {
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}
.chart-detail-lock {
  padding: 1px 8px;
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  font-size: 11px;
  font-weight: 500;
  color: var(--qms-brand, var(--el-color-primary));
}
.chart-detail-placeholder {
  margin: 0;
  font-size: 12px;
  color: var(--qms-text-muted, var(--el-text-color-secondary));
}
.chart-detail dl {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 24px;
  margin: 8px 0 0;
}
.chart-detail dt {
  display: flex;
  align-items: center;
  gap: 5px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 11.5px;
}
.chart-detail dd {
  margin: 4px 0 0 13px;
  font-size: 13px;
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-variant-numeric: tabular-nums;
}
.chart-detail dd span {
  font-size: 10.5px;
  font-weight: 400;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}
@media (max-width: 768px) {
  .chart-card {
    padding: 16px;
  }
}
@media (max-width: 480px) {
  .chart-card {
    padding: 14px 12px;
  }
  .chart-period {
    font-size: 11px;
  }
  .chart-summary {
    gap: 8px;
  }
  .summary-item {
    padding: 10px 12px;
  }
  .summary-item strong {
    font-size: 20px;
  }
  .chart-legend {
    column-gap: 8px;
  }
  .chart-legend button {
    min-height: 32px;
    font-size: 11px;
  }
  .chart-detail {
    min-height: 90px;
  }
  .chart-detail dl {
    gap: 8px 16px;
  }
}
</style>
