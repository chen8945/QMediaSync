<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, useTemplateRef, watch } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import DashboardCard from './DashboardCard.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHourlyStats, type RequestStatsRange } from '@/composables/useHourlyStats'

const ENTRY_ANIMATION_DURATION_MS = 320
const BLUR_ON_NEXT_FOCUS_CLEANUP_MS = 400

const rangeOptions: ReadonlyArray<{ value: RequestStatsRange; label: string }> = [
  { value: '24h', label: '24 小时' },
  { value: '7d', label: '7 天' },
]

const { isMobile } = useDeviceType()
const {
  range,
  hourlyStats,
  dailyStats,
  hourlyStatsLoading,
  hourlyStatsRefreshing,
  loadHourlyStats,
  setRange,
} = useHourlyStats()
const uid = useId()
const barGradId = `qms-hourly-bar-${uid}`
const areaGradId = `qms-hourly-area-${uid}`

const series = [
  { key: 'requests', label: '请求数', shortLabel: '请求', unit: '次' },
  { key: 'throttled', label: '限流次数', shortLabel: '限流', unit: '次' },
  { key: 'duration', label: '平均响应时间', shortLabel: '响应', unit: 'ms' },
] as const
const visible = ref({ requests: true, throttled: true, duration: true })
const hoveredKey = ref<string | null>(null)
const lockedKey = ref<string | null>(null)
const selectedKey = computed(() => lockedKey.value ?? hoveredKey.value)
const isLocked = computed(() => lockedKey.value !== null)
const plot = useTemplateRef<HTMLDivElement>('plot')
const width = ref(640)
const isCompactChart = computed(() => width.value < 420)
const left = computed(() => (isCompactChart.value ? 46 : 48))
const right = computed(() => width.value - (isCompactChart.value ? 48 : 52))
const axisLabelOffset = computed(() => (isCompactChart.value ? 6 : 8))
const top = 22
const bottom = 176
const chartHeight = 216
const numberFormatter = new Intl.NumberFormat('zh-CN')
const durationFormatter = new Intl.NumberFormat('zh-CN', {
  maximumFractionDigits: 2,
})
const axisFormatter = new Intl.NumberFormat('zh-CN', {
  notation: 'compact',
  maximumFractionDigits: 1,
})
const nonnegative = (value: unknown) => {
  const number = Number(value)
  return Number.isFinite(number) ? Math.max(0, number) : 0
}

const activeStats = computed(() => (range.value === '24h' ? hourlyStats.value : dailyStats.value))
const chartHeading = computed(() => (range.value === '24h' ? '24 小时请求趋势' : '7 天请求趋势'))
const plotAriaLabel = computed(() =>
  range.value === '24h'
    ? '每小时请求趋势，使用左右方向键查看，Home 和 End 跳到首尾，Escape 清除选择'
    : '近 7 天请求趋势，使用左右方向键查看，Home 和 End 跳到首尾，Escape 清除选择',
)

interface ChartPoint {
  key: string
  time: string
  primaryTick: string
  secondaryTick: string
  requests: number
  throttled: number
  duration: number | null
}

const points = computed<ChartPoint[]>(() => {
  if (range.value === '24h') {
    return (hourlyStats.value?.hourly_stats ?? [])
      .filter((item) => Number.isFinite(item.hour_ts))
      .map((item) => {
        const time = item.hour_local.slice(0, 19).replace('T', ' ')
        return {
          key: String(item.hour_ts),
          time,
          primaryTick: time.slice(11, 16),
          secondaryTick: time.slice(5, 10),
          requests: nonnegative(item.total_requests),
          throttled: nonnegative(item.throttled_requests),
          duration: item.avg_duration === null ? null : nonnegative(item.avg_duration),
        }
      })
  }
  return (dailyStats.value?.daily_stats ?? [])
    .filter((item) => typeof item.date === 'string' && item.date.trim().length > 0)
    .map((item) => {
      const date = item.date.trim()
      return {
        key: date,
        time: date,
        primaryTick: date.length >= 10 ? date.slice(5, 10) : date,
        secondaryTick: date.length >= 4 ? date.slice(0, 4) : '',
        requests: nonnegative(item.total_requests),
        throttled: nonnegative(item.throttled_requests),
        duration: item.avg_duration === null ? null : nonnegative(item.avg_duration),
      }
    })
})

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
const durationMaximum = computed(() =>
  axisMaximum(points.value.map((point) => point.duration ?? 0)),
)
const stepWidth = computed(() => (right.value - left.value) / Math.max(1, points.value.length))
const barWidth = computed(() => Math.max(5, Math.min(18, stepWidth.value * 0.44)))
const throttledBarWidth = computed(() => Math.max(4, Math.min(10, barWidth.value * 0.44)))
const x = (index: number) => left.value + (index + 0.5) * stepWidth.value
const y = (value: number, maximum: number) => bottom - (value / maximum) * (bottom - top)
const durationSegments = computed(() => {
  const runs: [number, number][][] = []
  let run: [number, number][] = []
  points.value.forEach((point, index) => {
    if (point.duration === null) {
      run = []
      return
    }
    if (!run.length) runs.push(run)
    run.push([x(index), y(point.duration, durationMaximum.value)])
  })
  return runs
    .filter((coords) => coords.length > 1)
    .map((coords) => {
      const firstX = coords[0]![0]
      const lastX = coords.at(-1)![0]
      let length = 0
      for (let i = 1; i < coords.length; i += 1) {
        const [cx, cy] = coords[i]!
        const [px, py] = coords[i - 1]!
        length += Math.hypot(cx - px, cy - py)
      }
      return {
        firstX,
        length: Math.ceil(length),
        line: coords.join(' '),
        area: `M${coords.join(' L')} L${lastX},${bottom} L${firstX},${bottom} Z`,
      }
    })
})
const durationGapPath = computed(() => {
  const segments: string[] = []
  const buckets = points.value
  const maximum = durationMaximum.value
  for (let index = 1; index < buckets.length - 1; index += 1) {
    const before = buckets[index - 1]!.duration
    const after = buckets[index + 1]!.duration
    if (buckets[index]!.duration !== null || before === null || after === null) continue
    segments.push(`M${x(index - 1)},${y(before, maximum)} L${x(index + 1)},${y(after, maximum)}`)
  }
  return segments.join(' ')
})
const tickIndexes = computed(() => {
  const count = Math.min(points.value.length, width.value < 480 ? 3 : 5)
  return Array.from({ length: count }, (_, index) =>
    count === 1 ? 0 : Math.round((index * (points.value.length - 1)) / (count - 1)),
  )
})
const selectedIndex = computed(() =>
  points.value.findIndex((point) => point.key === selectedKey.value),
)
const hasSelection = computed(() => selectedIndex.value >= 0 && hasVisibleSeries.value)
const selected = computed(() => points.value[selectedIndex.value])
const hasPlayedEntry = ref(false)
const isEntryAnimating = ref(false)
let entryTimer: ReturnType<typeof setTimeout> | null = null
let moveFrameId: number | null = null
let pendingPointerX: number | null = null
let blurOnNextFocus = false
let blurOnNextFocusTimer: ReturnType<typeof setTimeout> | null = null

const isNonMousePointer = (event: PointerEvent) =>
  Boolean(event.pointerType) && event.pointerType !== 'mouse'

const clearBlurOnNextFocus = () => {
  blurOnNextFocus = false
  if (blurOnNextFocusTimer !== null) {
    clearTimeout(blurOnNextFocusTimer)
    blurOnNextFocusTimer = null
  }
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', clearBlurOnNextFocus, true)
  }
}

const armBlurOnNextFocus = () => {
  clearBlurOnNextFocus()
  blurOnNextFocus = true
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', clearBlurOnNextFocus, { capture: true, once: true })
  }
}

const scheduleBlurOnNextFocusCleanup = () => {
  if (!blurOnNextFocus) return
  if (blurOnNextFocusTimer !== null) {
    clearTimeout(blurOnNextFocusTimer)
  }
  blurOnNextFocusTimer = setTimeout(() => {
    clearBlurOnNextFocus()
  }, BLUR_ON_NEXT_FOCUS_CLEANUP_MS)
}

const cancelScheduledPointerMove = () => {
  if (moveFrameId !== null) {
    cancelAnimationFrame(moveFrameId)
    moveFrameId = null
  }
  pendingPointerX = null
}

const clearSelection = () => {
  cancelScheduledPointerMove()
  hoveredKey.value = null
  lockedKey.value = null
}
// 失焦仅清理临时悬停态，保留用户点击锁定的时段，避免点击图例或刷新按钮时丢失明细。
const handlePlotBlur = () => {
  cancelScheduledPointerMove()
  hoveredKey.value = null
}
// 触屏或手写笔点按时不调用 preventDefault()（避免阻断兼容鼠标事件导致外部浮层 v-click-outside 失效），
// 改为在随后触发 focus 时立即失焦，保留点击锁定明细且不残留焦点环。
const handlePlotFocus = () => {
  if (!blurOnNextFocus) return
  clearBlurOnNextFocus()
  plot.value?.blur()
}
const resolvePointerKeyAt = (clientX: number): string | null => {
  if (!plot.value || !points.value.length) return null
  // 必须使用 getBoundingClientRect() 获取 bounds.left，ResizeObserver 不提供水平视口偏移。
  const bounds = plot.value.getBoundingClientRect()
  if (!bounds.width) return null
  const position = ((clientX - bounds.left) * width.value) / bounds.width
  const index = Math.max(
    0,
    Math.min(points.value.length - 1, Math.floor((position - left.value) / stepWidth.value)),
  )
  return points.value[index]!.key
}
const handlePointerMove = (event: PointerEvent) => {
  if (isNonMousePointer(event)) return
  clearBlurOnNextFocus()
  if (lockedKey.value !== null) return
  pendingPointerX = event.clientX
  if (moveFrameId !== null) return
  moveFrameId = requestAnimationFrame(() => {
    moveFrameId = null
    const clientX = pendingPointerX
    pendingPointerX = null
    if (clientX === null || lockedKey.value !== null) return
    const key = resolvePointerKeyAt(clientX)
    if (key !== null) hoveredKey.value = key
  })
}
const handlePointerDown = (event: PointerEvent) => {
  if (isNonMousePointer(event)) {
    armBlurOnNextFocus()
  } else {
    clearBlurOnNextFocus()
  }
  cancelScheduledPointerMove()
  const key = resolvePointerKeyAt(event.clientX)
  if (key === null) return
  if (lockedKey.value === key) {
    clearSelection()
  } else {
    lockedKey.value = key
    hoveredKey.value = null
  }
}
const handlePointerUp = (event: PointerEvent) => {
  if (isNonMousePointer(event)) {
    scheduleBlurOnNextFocusCleanup()
  }
}
const handlePointerCancel = () => {
  clearBlurOnNextFocus()
}
const handlePlotClick = () => {
  clearBlurOnNextFocus()
}
const handlePointerLeave = (event: PointerEvent) => {
  if (isNonMousePointer(event)) {
    scheduleBlurOnNextFocusCleanup()
    return
  }
  cancelScheduledPointerMove()
  hoveredKey.value = null
}
const selectKey = (event: KeyboardEvent) => {
  clearBlurOnNextFocus()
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
  hoveredKey.value = points.value[Math.max(0, Math.min(points.value.length - 1, index))]!.key
  lockedKey.value = null
}
const handleRangeSelect = (nextRange: RequestStatsRange) => {
  if (nextRange === range.value) return
  clearSelection()
  setRange(nextRange)
}
const prefersReducedMotion = () =>
  typeof window !== 'undefined' &&
  typeof window.matchMedia === 'function' &&
  window.matchMedia('(prefers-reduced-motion: reduce)').matches

let observer: ResizeObserver | undefined

const syncPlotWidth = (el: HTMLDivElement | null = plot.value) => {
  if (!el) return
  const measured = el.clientWidth || el.getBoundingClientRect().width
  if (Number.isFinite(measured) && measured > 0) {
    width.value = Math.max(220, measured)
  }
}

watch(
  plot,
  (el) => {
    clearBlurOnNextFocus()
    observer?.disconnect()
    observer = undefined
    if (!el) return
    syncPlotWidth(el)
    if (typeof ResizeObserver === 'undefined') return
    observer = new ResizeObserver(([entry]) => {
      if (entry && entry.contentRect.width > 0) {
        width.value = Math.max(220, entry.contentRect.width)
      }
    })
    observer.observe(el)
  },
  { flush: 'post', immediate: true },
)

watch(
  () => points.value.length > 0,
  (hasData) => {
    if (!hasData || hasPlayedEntry.value) return
    hasPlayedEntry.value = true
    if (prefersReducedMotion()) {
      isEntryAnimating.value = false
      return
    }
    syncPlotWidth()
    isEntryAnimating.value = true
    entryTimer = setTimeout(() => {
      isEntryAnimating.value = false
      entryTimer = null
    }, ENTRY_ANIMATION_DURATION_MS)
  },
  { immediate: true, flush: 'post' },
)
watch(points, (nextPoints) => {
  if (!nextPoints.length) {
    clearBlurOnNextFocus()
  }
  if (lockedKey.value !== null && !nextPoints.some((point) => point.key === lockedKey.value)) {
    lockedKey.value = null
  }
  if (hoveredKey.value !== null && !nextPoints.some((point) => point.key === hoveredKey.value)) {
    hoveredKey.value = null
  }
})
onBeforeUnmount(() => {
  clearBlurOnNextFocus()
  cancelScheduledPointerMove()
  if (entryTimer !== null) {
    clearTimeout(entryTimer)
    entryTimer = null
  }
  observer?.disconnect()
  observer = undefined
})
</script>

<template>
  <DashboardCard
    class="chart-card"
    :title="chartHeading"
    aria-label="请求趋势"
    icon-tone="teal"
    :loading="hourlyStatsLoading && !points.length"
  >
    <template #skeleton>
      <div class="chart-skeleton" aria-hidden="true">
        <el-skeleton animated>
          <template #template>
            <el-skeleton-item variant="rect" class="chart-skeleton-rect" />
          </template>
        </el-skeleton>
      </div>
    </template>
    <template #icon>
      <span class="chart-bars-glyph">
        <span class="title-icon-bar title-icon-bar--sm"></span>
        <span class="title-icon-bar title-icon-bar--lg"></span>
        <span class="title-icon-bar title-icon-bar--md"></span>
      </span>
    </template>

    <template #subtitle>
      <el-tooltip
        v-if="activeStats"
        :content="`${activeStats.start_date} — ${activeStats.end_date}`"
        placement="top"
        popper-class="qms-contained-tooltip"
        :popper-options="{ strategy: 'fixed' }"
      >
        <p class="qms-dashboard-card__subtitle chart-period qms-tabular" aria-label="请求汇总">
          共 {{ numberFormatter.format(activeStats.total_requests) }} 次请求 · 限流
          <strong
            class="chart-period-throttled"
            :class="{ 'is-danger': activeStats.total_throttled > 0 }"
            >{{ numberFormatter.format(activeStats.total_throttled) }}</strong
          >
          次
        </p>
      </el-tooltip>
    </template>

    <template #header-extra>
      <div class="chart-header-controls">
        <div class="chart-range-switch" role="group" aria-label="统计时间范围">
          <button
            v-for="option in rangeOptions"
            :key="option.value"
            type="button"
            class="chart-range-tab"
            :class="{ 'is-active': range === option.value }"
            :aria-pressed="range === option.value"
            @click="handleRangeSelect(option.value)"
          >
            {{ option.label }}
          </button>
        </div>

        <div v-if="points.length" class="chart-legend" aria-label="显示的数据系列">
          <button
            v-for="item in series"
            :key="item.key"
            type="button"
            :class="[item.key, { muted: !visible[item.key] }]"
            :aria-pressed="visible[item.key]"
            :aria-label="item.label"
            @click="visible[item.key] = !visible[item.key]"
          >
            <span class="series-marker" aria-hidden="true" />{{ item.shortLabel }}
          </button>
        </div>

        <el-tooltip
          content="刷新请求趋势"
          placement="top"
          popper-class="qms-contained-tooltip"
          :popper-options="{ strategy: 'fixed' }"
        >
          <el-button
            circle
            size="small"
            class="qms-card-tool chart-refresh-tool"
            :icon="Refresh"
            :loading="hourlyStatsRefreshing"
            aria-label="刷新请求趋势"
            @click="loadHourlyStats()"
          />
        </el-tooltip>
      </div>
    </template>

    <div
      ref="plot"
      class="chart-plot"
      :tabindex="points.length ? 0 : undefined"
      role="group"
      :aria-label="plotAriaLabel"
      @focus="handlePlotFocus"
      @keydown="selectKey"
      @blur="handlePlotBlur"
    >
      <svg
        v-if="points.length"
        class="chart-svg"
        :class="{ 'is-entry-animating': isEntryAnimating }"
        :viewBox="`0 0 ${width} ${chartHeight}`"
        role="img"
        aria-label="请求数与限流次数柱形图、平均响应时间折线图"
        @pointermove="handlePointerMove"
        @pointerdown="handlePointerDown"
        @pointerup="handlePointerUp"
        @pointercancel="handlePointerCancel"
        @pointerleave="handlePointerLeave"
        @click="handlePlotClick"
      >
        <defs>
          <linearGradient :id="barGradId" x1="0" y1="0" x2="0" y2="1">
            <stop
              offset="0%"
              stop-color="var(--qms-brand, var(--el-color-primary))"
              stop-opacity="0.92"
            />
            <stop
              offset="100%"
              stop-color="var(--qms-brand, var(--el-color-primary))"
              stop-opacity="0.38"
            />
          </linearGradient>
          <linearGradient :id="areaGradId" x1="0" y1="0" x2="0" y2="1">
            <stop
              offset="0%"
              stop-color="var(--qms-teal, var(--el-color-success))"
              stop-opacity="0.22"
            />
            <stop
              offset="100%"
              stop-color="var(--qms-teal, var(--el-color-success))"
              stop-opacity="0"
            />
          </linearGradient>
        </defs>
        <g class="axis-labels" aria-hidden="true">
          <text v-if="showCounts" :x="left" y="13">次数</text>
          <text v-if="visible.duration" :x="right" y="13" text-anchor="end">响应时间 / ms</text>
          <g v-for="tick in 5" :key="tick">
            <line
              class="grid-line"
              :x1="left"
              :x2="right"
              :y1="y(tick - 1, 4)"
              :y2="y(tick - 1, 4)"
            />
            <text
              v-if="showCounts"
              :x="left - axisLabelOffset"
              :y="y(tick - 1, 4) + 4"
              text-anchor="end"
            >
              {{ axisFormatter.format(((tick - 1) * countMaximum) / 4) }}
            </text>
            <text v-if="visible.duration" :x="right + axisLabelOffset" :y="y(tick - 1, 4) + 4">
              {{ axisFormatter.format(((tick - 1) * durationMaximum) / 4) }}
            </text>
          </g>
          <g v-for="index in tickIndexes" :key="index">
            <text :x="x(index)" y="194" text-anchor="middle">
              {{ points[index]!.primaryTick }}
            </text>
            <text
              v-if="points[index]!.secondaryTick"
              class="date-label"
              :x="x(index)"
              y="209"
              text-anchor="middle"
            >
              {{ points[index]!.secondaryTick }}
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
          rx="6"
        />
        <g v-for="(point, index) in points" :key="point.key" aria-hidden="true">
          <rect
            v-if="visible.requests && point.requests > 0"
            class="requests bar"
            :class="{
              'is-active': selectedIndex === index,
              'is-dimmed': hasSelection && selectedIndex !== index,
            }"
            :x="x(index) - barWidth / 2"
            :y="y(point.requests, countMaximum)"
            :width="barWidth"
            :height="bottom - y(point.requests, countMaximum)"
            :fill="`url(#${barGradId})`"
            rx="4"
          />
          <rect
            v-if="visible.throttled && point.throttled > 0"
            class="throttled bar"
            :class="{
              'is-active': selectedIndex === index,
              'is-dimmed': hasSelection && selectedIndex !== index,
            }"
            :x="
              visible.requests && point.requests > 0
                ? x(index) + barWidth * 0.14
                : x(index) - throttledBarWidth / 2
            "
            :y="y(point.throttled, countMaximum)"
            :width="throttledBarWidth"
            :height="bottom - y(point.throttled, countMaximum)"
            rx="2.5"
          />
        </g>
        <template v-if="visible.duration">
          <template v-for="segment in durationSegments" :key="segment.firstX">
            <path
              class="duration trend-area"
              :d="segment.area"
              :fill="`url(#${areaGradId})`"
              aria-hidden="true"
            />
            <polyline
              class="duration trend-line"
              :points="segment.line"
              :style="
                isEntryAnimating ? { '--trend-line-length': String(segment.length) } : undefined
              "
              aria-hidden="true"
            />
          </template>
          <path
            v-if="durationGapPath"
            class="duration trend-gap"
            :d="durationGapPath"
            aria-hidden="true"
          />
          <template v-for="(point, index) in points" :key="point.key">
            <circle
              v-if="point.duration !== null"
              class="duration trend-dot"
              :class="{
                'is-active': selectedIndex === index,
                'is-dimmed': hasSelection && selectedIndex !== index,
              }"
              :cx="x(index)"
              :cy="y(point.duration, durationMaximum)"
              :r="selectedIndex === index || points.length === 1 ? 4.5 : 2.5"
              aria-hidden="true"
            />
          </template>
        </template>
        <text
          v-if="!hasVisibleSeries"
          class="axis-labels"
          :x="width / 2"
          y="108"
          text-anchor="middle"
        >
          点击图例显示数据
        </text>
      </svg>
      <el-empty
        v-else-if="!hourlyStatsLoading"
        class="qms-compact-empty chart-empty"
        description="暂无请求趋势数据"
        :image-size="64"
      >
        <el-button size="small" plain @click="loadHourlyStats()">重新加载</el-button>
      </el-empty>
    </div>

    <div v-if="points.length" class="chart-detail" aria-live="polite" aria-atomic="true">
      <template v-if="selected && hasVisibleSeries">
        <div class="chart-detail-header">
          <time>{{ selected.time }}</time>
          <span v-if="isLocked" class="chart-detail-lock">已锁定 · 再点取消</span>
        </div>
        <dl>
          <template v-for="item in series" :key="item.key">
            <div v-if="visible[item.key]">
              <dt :class="item.key">
                <span class="series-marker" aria-hidden="true" />{{ item.shortLabel }}
              </dt>
              <dd :class="item.key">
                <template v-if="item.key === 'duration' && selected.duration === null">—</template>
                <template v-else>
                  {{
                    item.key === 'duration'
                      ? durationFormatter.format(selected.duration ?? 0)
                      : numberFormatter.format(selected[item.key])
                  }}
                  <span>{{ item.unit }}</span>
                </template>
              </dd>
            </div>
          </template>
        </dl>
      </template>
      <p v-else class="chart-detail-placeholder">
        {{
          hasVisibleSeries
            ? isMobile
              ? '点击柱条查看详情'
              : '悬停或点击柱条查看该时段详情'
            : '点击上方图例显示数据系列'
        }}
      </p>
    </div>
  </DashboardCard>
</template>

<style scoped>
.chart-bars-glyph {
  display: inline-flex;
  align-items: flex-end;
  justify-content: center;
  gap: 2.5px;
  height: 15px;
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
.chart-period-throttled {
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}
.chart-period-throttled.is-danger {
  color: var(--qms-danger, var(--el-color-danger));
}
.chart-header-controls {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.chart-range-switch {
  display: inline-flex;
  align-items: center;
  padding: 2px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
}
.chart-range-tab {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 24px;
  padding: 0 10px;
  border: 0;
  border-radius: calc(var(--qms-radius-control, 10px) - 2px);
  background: transparent;
  font: inherit;
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  cursor: pointer;
  white-space: nowrap;
  transition:
    background-color var(--qms-duration-fast) var(--qms-ease-out),
    color var(--qms-duration-fast) var(--qms-ease-out);
}
.chart-range-tab:hover {
  color: var(--qms-text-primary, var(--el-text-color-primary));
}
.chart-range-tab.is-active {
  background: var(--qms-bg-surface, var(--el-bg-color));
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-weight: 600;
}
.chart-legend {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.chart-legend button {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border: 0;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  font: inherit;
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  color: var(--qms-text-regular, var(--el-text-color-regular));
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast) var(--qms-ease-out),
    color var(--qms-duration-fast) var(--qms-ease-out),
    opacity var(--qms-duration-fast) var(--qms-ease-out),
    transform var(--qms-duration-instant) var(--qms-ease-out);
}
.chart-legend button:hover {
  background: var(--qms-bg-track, var(--el-fill-color));
  color: var(--qms-text-primary, var(--el-text-color-primary));
}
.chart-legend button.muted {
  opacity: 0.42;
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
  width: 10px;
  height: 2.5px;
  border-radius: 2px;
}
.chart-card {
  --chart-plot-height: 216px;
}
.chart-plot {
  flex: 1 1 auto;
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: var(--chart-plot-height);
  border-radius: var(--qms-radius-control, 10px);
  -webkit-tap-highlight-color: transparent;
  user-select: none;
}
.chart-plot:focus-visible,
.chart-range-tab:focus-visible,
.chart-legend button:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: 2px;
}
svg {
  display: block;
  width: 100%;
  height: var(--chart-plot-height);
  touch-action: pan-y;
  cursor: pointer;
  -webkit-tap-highlight-color: transparent;
  user-select: none;
}
.axis-labels {
  fill: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 11px;
}
.date-label {
  fill: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 10px;
}
.grid-line {
  stroke: var(--qms-chart-grid, var(--el-border-color-lighter));
  stroke-width: 1;
}
.bar {
  opacity: 0.88;
  transition:
    opacity var(--qms-duration-fast) var(--qms-ease-out),
    transform var(--qms-duration-fast) var(--qms-ease-out);
}
.bar.is-active {
  opacity: 1;
}
.bar.is-dimmed {
  opacity: 0.45;
}
.throttled.bar {
  fill: var(--series-color);
}
.selection-band {
  fill: var(--qms-brand-soft, var(--el-color-primary-light-9));
  transition:
    opacity var(--qms-duration-fast) var(--qms-ease-out),
    fill var(--qms-duration-fast) var(--qms-ease-out);
}
.selection-band.is-locked {
  fill: var(--qms-brand-border, var(--el-color-primary-light-8));
}
.trend-area {
  pointer-events: none;
}
.trend-line,
.trend-gap {
  fill: none;
  stroke: var(--series-color);
  stroke-width: 2.2;
  stroke-linejoin: round;
  stroke-linecap: round;
}
.trend-gap {
  stroke-width: 1.6;
  stroke-dasharray: 4 4;
  stroke-opacity: 0.46;
  pointer-events: none;
}
.trend-dot {
  fill: var(--series-color);
  stroke: var(--qms-bg-surface, var(--el-bg-color));
  stroke-width: 1.8;
  transition:
    opacity var(--qms-duration-fast) var(--qms-ease-out),
    transform var(--qms-duration-fast) var(--qms-ease-out);
}
.trend-dot.is-dimmed {
  opacity: 0.45;
}
.chart-svg.is-entry-animating .bar {
  transform-box: fill-box;
  transform-origin: bottom;
  animation: qms-chart-bar-grow var(--qms-duration-slow) var(--qms-ease-out) both;
}
.chart-svg.is-entry-animating .trend-line {
  stroke-dasharray: var(--trend-line-length, 1000);
  animation: qms-chart-line-draw var(--qms-duration-slow) var(--qms-ease-out) both;
}
@keyframes qms-chart-bar-grow {
  from {
    transform: scaleY(0);
  }
}
@keyframes qms-chart-line-draw {
  from {
    stroke-dashoffset: var(--trend-line-length, 1000);
  }
}
.chart-detail {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 14px;
  min-height: 40px;
  box-sizing: border-box;
  margin-top: 10px;
  padding: 8px 14px;
  border-radius: var(--qms-radius-inner, 12px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
}
.chart-detail-header {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.chart-detail time {
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  white-space: nowrap;
}
.chart-detail-lock {
  padding: 1px 8px;
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  font-size: 11px;
  font-weight: 500;
  color: var(--qms-brand, var(--el-color-primary));
  white-space: nowrap;
}
.chart-detail-placeholder {
  margin: 0;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}
.chart-detail dl {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 16px;
  margin: 0;
}
.chart-detail dl > div {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
.chart-detail dt {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.4;
}
.chart-detail dd {
  margin: 0;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.4;
  font-weight: 600;
  color: var(--series-color, var(--qms-text-primary, var(--el-text-color-primary)));
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.chart-detail dd span {
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.4;
  font-weight: 500;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}
@media (max-width: 768px) {
  .chart-header-controls {
    width: 100%;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
  }

  .chart-refresh-tool {
    margin-left: auto;
  }

  .chart-legend {
    flex: 1 1 auto;
    min-width: 0;
    gap: 4px;
  }

  .chart-legend button {
    padding: 0 8px;
    font-size: var(--qms-font-size-micro, 11.5px);
  }
}
@media (max-width: 480px) {
  .chart-card {
    padding: 14px 12px;
  }
  .chart-range-tab {
    padding: 0 8px;
    font-size: var(--qms-font-size-micro, 11.5px);
  }
  .chart-legend button {
    height: 26px;
    padding: 0 7px;
  }
  .chart-detail {
    min-height: 36px;
    padding: 6px 10px;
    gap: 4px 10px;
  }
  .chart-detail time,
  .chart-detail-placeholder,
  .chart-detail dt,
  .chart-detail dd,
  .chart-detail dd span {
    font-size: var(--qms-font-size-micro, 11.5px);
  }
  .chart-detail dl {
    gap: 4px 10px;
  }
}
@media (max-width: 360px) {
  .chart-header-controls {
    flex-wrap: wrap;
    gap: 8px;
  }
  .chart-legend button {
    padding: 0 6px;
    gap: 4px;
  }
}
.chart-skeleton {
  padding: 0;
}

.chart-skeleton :deep(.chart-skeleton-rect) {
  width: 100%;
  height: var(--chart-plot-height);
  border-radius: var(--qms-radius-control, 10px);
}

.chart-empty {
  --qms-compact-empty-padding: 16px 12px;
  min-height: var(--chart-plot-height);
}

.axis-labels {
  font-variant-numeric: tabular-nums;
}

.chart-range-tab,
.chart-legend button {
  user-select: none;
  touch-action: manipulation;
}

@media (prefers-reduced-motion: reduce) {
  .chart-plot svg path.is-entering {
    animation: none;
    stroke-dasharray: none;
  }
}
</style>
