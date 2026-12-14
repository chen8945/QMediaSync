<script setup lang="ts" generic="T extends string | number = string | number">
import {
  computed,
  nextTick,
  onActivated,
  onBeforeUnmount,
  onBeforeUpdate,
  onDeactivated,
  onMounted,
  shallowRef,
  useTemplateRef,
  watch,
  type ComponentPublicInstance,
} from 'vue'
import { ArrowDown } from '@element-plus/icons-vue'

export interface StatusFilterOption<V extends string | number = string | number> {
  label: string
  value: V
  disabled?: boolean
}

const props = withDefaults(
  defineProps<{
    modelValue: T
    options: readonly StatusFilterOption<T>[]
    moreOptions?: readonly StatusFilterOption<T>[]
    isMobile?: boolean
    mobileMode?: 'select' | 'pills'
    size?: 'small' | 'default' | 'large'
    ariaLabel?: string
    moreLabel?: string
    selectPrefix?: string
  }>(),
  {
    moreOptions: () => [],
    isMobile: false,
    mobileMode: 'select',
    size: 'default',
    ariaLabel: '按状态筛选',
    moreLabel: '更多',
    selectPrefix: '',
  },
)

const emit = defineEmits<{
  'update:modelValue': [value: T]
  change: [value: T]
}>()

const EMPTY_SELECT_VALUE = '__qms_status_filter_empty__'

const controlSize = computed(() => props.size)
const desktopOptions = computed(() => props.options.map((option) => ({ ...option })))
const allOptions = computed<StatusFilterOption<T>[]>(() => [...props.options, ...props.moreOptions])
const allOptionsSignature = computed(() =>
  allOptions.value
    .map(
      (option) =>
        `${typeof option.value}:${String(option.value)}\0${option.label}\0${option.disabled ? '1' : '0'}`,
    )
    .join('\x1f'),
)

const encodeSelectValue = (value: T): string | number => (value === '' ? EMPTY_SELECT_VALUE : value)

const decodeSelectValue = (value: string | number): T =>
  (value === EMPTY_SELECT_VALUE ? '' : value) as T

const selectModelValue = computed(() => encodeSelectValue(props.modelValue))
const selectOptions = computed(() =>
  allOptions.value.map((option) => ({
    ...option,
    selectValue: encodeSelectValue(option.value),
  })),
)

interface ThumbRect {
  x: number
  y: number
  width: number
  height: number
}

const pillsTrackRef = useTemplateRef<HTMLElement>('pillsTrackRef')
const pillEls: HTMLButtonElement[] = []
const pillsColumns = shallowRef<number | null>(null)
const thumbRect = shallowRef<ThumbRect | null>(null)
const thumbAnimated = shallowRef(false)
const moreDropdownOpen = shallowRef(false)
let layoutToken = 0
let columnsFlushPending = false
let resizeObserver: ResizeObserver | null = null
let observedTrack: HTMLElement | null = null
let thumbArmFrameId: number | null = null
let thumbArmFallbackTimer: ReturnType<typeof setTimeout> | null = null
let isDeactivated = false
let isUnmounted = false

const cancelPendingThumbArm = () => {
  if (thumbArmFrameId !== null && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(thumbArmFrameId)
  }
  thumbArmFrameId = null
  if (thumbArmFallbackTimer !== null) {
    clearTimeout(thumbArmFallbackTimer)
    thumbArmFallbackTimer = null
  }
}

const scheduleArmThumbAnimation = (expectedToken: number) => {
  cancelPendingThumbArm()
  const isStale = () =>
    isUnmounted ||
    isDeactivated ||
    expectedToken !== layoutToken ||
    !props.isMobile ||
    props.mobileMode !== 'pills' ||
    thumbRect.value === null
  const commit = () => {
    thumbArmFrameId = null
    thumbArmFallbackTimer = null
    if (isStale()) {
      return
    }
    thumbAnimated.value = true
  }
  if (typeof requestAnimationFrame === 'function') {
    thumbArmFrameId = requestAnimationFrame(() => {
      thumbArmFrameId = null
      if (isStale()) {
        return
      }
      thumbArmFrameId = requestAnimationFrame(commit)
    })
  } else {
    thumbArmFallbackTimer = setTimeout(commit, 0)
  }
}

onBeforeUpdate(() => {
  pillEls.length = 0
})

const setPillRef = (el: Element | ComponentPublicInstance | null, index: number) => {
  if (el instanceof HTMLButtonElement) {
    pillEls[index] = el
  } else if (el === null) {
    delete pillEls[index]
  }
}

const pillsTrackStyle = computed(() =>
  pillsColumns.value ? { '--qms-pills-cols': String(pillsColumns.value) } : undefined,
)

const thumbReady = computed(() => thumbRect.value !== null)
const thumbStyle = computed(() =>
  thumbRect.value
    ? {
        width: `${thumbRect.value.width}px`,
        height: `${thumbRect.value.height}px`,
        transform: `translate3d(${thumbRect.value.x}px, ${thumbRect.value.y}px, 0)`,
      }
    : undefined,
)

const computePillsColumns = (trackEl: HTMLElement): number | null => {
  const n = allOptions.value.length
  if (n <= 1) {
    return null
  }
  const trackWidth = trackEl.clientWidth
  if (trackWidth <= 0) {
    return null
  }
  const innerWidth = Math.max(0, trackWidth - 6)
  const gap = 3
  const naturalWidths = allOptions.value.map((_, index) => {
    const labelEl = pillEls[index]?.querySelector('.qms-status-filter-pills__label')
    const labelW =
      labelEl instanceof HTMLElement
        ? Math.max(labelEl.getBoundingClientRect().width, labelEl.offsetWidth)
        : 0
    return Math.ceil(labelW) + 18
  })

  const totalWidth = naturalWidths.reduce((sum, width) => sum + width, 0) + (n - 1) * gap
  if (totalWidth <= innerWidth) {
    return null
  }

  for (let rows = 2; rows <= n; rows += 1) {
    const cols = Math.ceil(n / rows)
    let allRowsFit = true
    for (let row = 0; row < rows; row += 1) {
      const start = row * cols
      if (start >= n) {
        break
      }
      const slice = naturalWidths.slice(start, start + cols)
      const rowGapWidth = Math.max(0, slice.length - 1) * gap
      const rowSum = slice.reduce((sum, width) => sum + width, 0) + rowGapWidth
      const perSlotMax = (innerWidth - rowGapWidth) / slice.length + 0.5
      if (rowSum > innerWidth + 0.5 || slice.some((width) => width > perSlotMax)) {
        allRowsFit = false
        break
      }
    }
    if (allRowsFit) {
      return cols
    }
  }

  return 1
}

const measureActiveThumb = (animate: boolean) => {
  const activeIndex = allOptions.value.findIndex((option) => option.value === props.modelValue)
  const activeEl = activeIndex >= 0 ? pillEls[activeIndex] : undefined
  if (!activeEl || activeEl.offsetWidth <= 0 || activeEl.offsetHeight <= 0) {
    cancelPendingThumbArm()
    thumbRect.value = null
    thumbAnimated.value = false
    return
  }
  if (animate) {
    cancelPendingThumbArm()
    thumbAnimated.value = thumbRect.value !== null
  } else {
    thumbAnimated.value = false
  }
  thumbRect.value = {
    x: activeEl.offsetLeft,
    y: activeEl.offsetTop,
    width: activeEl.offsetWidth,
    height: activeEl.offsetHeight,
  }
  if (!animate) {
    // 非动画重排完成绘制后再开启过渡，确保首次点击切换即可顺滑滑动且挂载/缩放无抖动。
    scheduleArmThumbAnimation(layoutToken)
  }
}

const syncPillsLayout = async (animateThumb = false) => {
  if (!props.isMobile || props.mobileMode !== 'pills') {
    layoutToken += 1
    cancelPendingThumbArm()
    columnsFlushPending = false
    pillsColumns.value = null
    thumbRect.value = null
    thumbAnimated.value = false
    return
  }
  const trackEl = pillsTrackRef.value
  if (!trackEl) {
    return
  }
  const token = ++layoutToken
  cancelPendingThumbArm()
  const nextCols = computePillsColumns(trackEl)
  const columnsChanged = pillsColumns.value !== nextCols
  if (columnsChanged) {
    pillsColumns.value = nextCols
    columnsFlushPending = true
  }
  if (columnsChanged || columnsFlushPending) {
    await nextTick()
    if (token !== layoutToken) {
      return
    }
    columnsFlushPending = false
  }
  measureActiveThumb(animateThumb)
}

const attachTrackObserver = (nextTrack: HTMLElement | null) => {
  if (nextTrack === observedTrack) {
    return
  }
  resizeObserver?.disconnect()
  resizeObserver = null
  observedTrack = nextTrack
  if (!nextTrack) {
    return
  }
  if (typeof ResizeObserver !== 'undefined') {
    resizeObserver = new ResizeObserver(() => {
      void syncPillsLayout(false)
    })
    resizeObserver.observe(nextTrack)
  }
  void syncPillsLayout(false)
}

watch(pillsTrackRef, attachTrackObserver, { flush: 'post' })

onMounted(() => {
  attachTrackObserver(pillsTrackRef.value)
  if (typeof document !== 'undefined' && document.fonts?.ready) {
    void document.fonts.ready.then(() => {
      if (!isUnmounted && !isDeactivated && props.isMobile && props.mobileMode === 'pills') {
        void syncPillsLayout(false)
      }
    })
  }
})

watch(
  () => [props.isMobile, props.mobileMode, allOptionsSignature.value] as const,
  () => {
    void syncPillsLayout(false)
  },
  { flush: 'post' },
)

watch(
  () => props.modelValue,
  () => {
    if (props.isMobile && props.mobileMode === 'pills') {
      measureActiveThumb(true)
    }
  },
  { flush: 'post' },
)

onActivated(() => {
  isDeactivated = false
  if (props.isMobile && props.mobileMode === 'pills') {
    if (observedTrack === pillsTrackRef.value) {
      void syncPillsLayout(false)
    } else {
      attachTrackObserver(pillsTrackRef.value)
    }
  }
})

onDeactivated(() => {
  isDeactivated = true
  moreDropdownOpen.value = false
  layoutToken += 1
  cancelPendingThumbArm()
  columnsFlushPending = false
  observedTrack = null
  resizeObserver?.disconnect()
  resizeObserver = null
})

onBeforeUnmount(() => {
  isUnmounted = true
  moreDropdownOpen.value = false
  layoutToken += 1
  cancelPendingThumbArm()
  columnsFlushPending = false
  observedTrack = null
  resizeObserver?.disconnect()
  resizeObserver = null
})

const activeMoreOption = computed(
  () => props.moreOptions.find((option) => option.value === props.modelValue) ?? null,
)
const segmentedModelValue = computed<T | undefined>(() =>
  activeMoreOption.value ? undefined : props.modelValue,
)

const emitSelection = (value: T) => {
  if (value === props.modelValue) {
    return
  }
  emit('update:modelValue', value)
  emit('change', value)
}

const handleSegmentedUpdate = (value: string | number | boolean | undefined) => {
  if (value === undefined || typeof value === 'boolean') {
    return
  }
  emit('update:modelValue', value as T)
}

const handleSegmentedChange = (value: string | number | boolean | undefined) => {
  if (value === undefined || typeof value === 'boolean') {
    return
  }
  emit('change', value as T)
}

const handleSelectUpdate = (value: string | number) => {
  emit('update:modelValue', decodeSelectValue(value))
}

const handleSelectChange = (value: string | number) => {
  emit('change', decodeSelectValue(value))
}

const handleDropdownCommand = (command: string | number) => {
  emitSelection(command as T)
}

const handleDropdownVisibleChange = (visible: boolean) => {
  moreDropdownOpen.value = visible
}

const activeTabbablePillIndex = computed(() => {
  const selectedIndex = allOptions.value.findIndex(
    (option) => option.value === props.modelValue && !option.disabled,
  )
  if (selectedIndex >= 0) {
    return selectedIndex
  }
  return allOptions.value.findIndex((option) => !option.disabled)
})

const handlePillClick = (option: StatusFilterOption<T>) => {
  if (option.disabled) {
    return
  }
  emitSelection(option.value)
}

const handlePillKeydown = (event: KeyboardEvent, currentIndex: number) => {
  if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) {
    return
  }
  let step: 1 | -1 | null = null
  if (event.key === 'ArrowRight' || event.key === 'ArrowDown') {
    step = 1
  } else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') {
    step = -1
  } else {
    return
  }

  const options = allOptions.value
  const total = options.length
  if (total <= 1) {
    return
  }

  event.preventDefault()
  for (let offset = 1; offset <= total; offset += 1) {
    const nextIndex = (currentIndex + step * offset + total) % total
    const candidate = options[nextIndex]
    if (!candidate || candidate.disabled) {
      continue
    }
    if (nextIndex !== currentIndex) {
      pillEls[nextIndex]?.focus()
      emitSelection(candidate.value)
    }
    return
  }
}
</script>

<template>
  <div
    :class="[
      'qms-status-filter-bar',
      isMobile ? `qms-status-filter-bar--mobile-${mobileMode}` : 'qms-status-filter-bar--desktop',
    ]"
  >
    <template v-if="!isMobile">
      <el-segmented
        :model-value="segmentedModelValue"
        :options="desktopOptions"
        :size="controlSize"
        :aria-label="ariaLabel"
        class="qms-segmented--natural qms-status-filter-bar__segmented"
        @update:model-value="handleSegmentedUpdate"
        @change="handleSegmentedChange"
      />
      <el-dropdown
        v-if="moreOptions.length > 0"
        trigger="click"
        @command="handleDropdownCommand"
        @visible-change="handleDropdownVisibleChange"
      >
        <el-button
          :size="controlSize"
          :class="[
            'qms-status-filter-bar__more-btn',
            'more-status-trigger',
            { 'is-active': Boolean(activeMoreOption) },
          ]"
        >
          <span>{{ activeMoreOption ? activeMoreOption.label : moreLabel }}</span>
          <el-icon
            :class="['el-icon--right', 'more-status-caret', { 'is-open': moreDropdownOpen }]"
            aria-hidden="true"
          >
            <ArrowDown />
          </el-icon>
        </el-button>
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item
              v-for="option in moreOptions"
              :key="String(option.value)"
              :command="option.value"
              :disabled="option.disabled"
              :class="[
                'qms-status-filter-bar__dropdown-item',
                { 'is-active': option.value === modelValue },
              ]"
            >
              {{ option.label }}
            </el-dropdown-item>
          </el-dropdown-menu>
        </template>
      </el-dropdown>
    </template>

    <el-select
      v-else-if="mobileMode === 'select'"
      :model-value="selectModelValue"
      size="small"
      :aria-label="ariaLabel"
      class="qms-status-filter-bar__select"
      @update:model-value="handleSelectUpdate"
      @change="handleSelectChange"
    >
      <template v-if="selectPrefix" #prefix>
        <span class="qms-status-filter-bar__prefix">{{ selectPrefix }}</span>
      </template>
      <el-option
        v-for="option in selectOptions"
        :key="String(option.selectValue)"
        :label="option.label"
        :value="option.selectValue"
        :disabled="option.disabled"
      />
    </el-select>

    <div
      v-else
      ref="pillsTrackRef"
      :class="[
        'qms-status-filter-pills',
        { 'qms-status-filter-pills--wrapped': Boolean(pillsColumns), 'has-thumb': thumbReady },
      ]"
      :style="pillsTrackStyle"
      role="radiogroup"
      :aria-label="ariaLabel"
    >
      <span
        v-if="thumbReady"
        :class="['qms-status-filter-pills__thumb', { 'is-animated': thumbAnimated }]"
        :style="thumbStyle"
        aria-hidden="true"
      />
      <button
        v-for="(option, index) in allOptions"
        :key="String(option.value)"
        :ref="(el) => setPillRef(el, index)"
        type="button"
        role="radio"
        :aria-checked="option.value === modelValue"
        :tabindex="index === activeTabbablePillIndex ? 0 : -1"
        :disabled="option.disabled"
        :class="['qms-status-filter-pills__item', { 'is-active': option.value === modelValue }]"
        @click="handlePillClick(option)"
        @keydown="handlePillKeydown($event, index)"
      >
        <span class="qms-status-filter-pills__label">{{ option.label }}</span>
      </button>
    </div>
  </div>
</template>

<style scoped>
.qms-status-filter-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  max-width: 100%;
}

.qms-status-filter-bar--desktop {
  flex-wrap: wrap;
}

.qms-status-filter-bar__segmented {
  max-width: 100%;
}

.qms-status-filter-bar__more-btn {
  flex: 0 0 auto;
}

.more-status-trigger.is-active {
  --el-button-bg-color: var(--qms-brand-soft, var(--el-color-primary-light-9));
  --el-button-border-color: var(--qms-brand-border, var(--el-color-primary-light-7));
  --el-button-text-color: var(--qms-brand, var(--el-color-primary));
  --el-button-hover-bg-color: var(--qms-brand-soft, var(--el-color-primary-light-9));
  --el-button-hover-border-color: var(--qms-brand, var(--el-color-primary));
  --el-button-hover-text-color: var(--qms-brand, var(--el-color-primary));
  --el-button-active-bg-color: var(--qms-brand-soft, var(--el-color-primary-light-9));
  --el-button-active-border-color: var(--qms-brand-border, var(--el-color-primary-light-7));
  --el-button-active-text-color: var(--qms-brand, var(--el-color-primary));
  font-weight: 600;
}

.more-status-caret {
  font-size: var(--qms-font-size-micro, 12px);
  transition: transform var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

.more-status-caret.is-open {
  transform: rotate(180deg);
}

:global(.qms-status-filter-bar__dropdown-item.is-active) {
  color: var(--qms-brand, var(--el-color-primary));
  font-weight: 600;
}

.qms-status-filter-bar--mobile-select {
  width: 100%;
}

.qms-status-filter-bar__select {
  width: 100%;
  min-width: 0;
}

.qms-status-filter-bar__prefix {
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-control-sm, 12px);
  white-space: nowrap;
}

.qms-status-filter-bar--mobile-pills {
  width: 100%;
}

.qms-status-filter-pills {
  position: relative;
  display: flex;
  flex-wrap: wrap;
  align-items: stretch;
  gap: 3px;
  width: 100%;
  min-width: 0;
  padding: 3px;
  border-radius: var(--qms-radius-control, 10px);
  background-color: var(--qms-bg-track, rgba(118, 118, 128, 0.12));
  box-sizing: border-box;
}

.qms-status-filter-pills:not(.qms-status-filter-pills--wrapped) {
  flex-wrap: nowrap;
}

.qms-status-filter-pills__thumb {
  position: absolute;
  top: 0;
  left: 0;
  border-radius: 7.5px;
  background-color: var(--qms-segmented-thumb, var(--qms-bg-surface, var(--el-bg-color)));
  box-shadow: var(--qms-segmented-thumb-shadow);
  pointer-events: none;
  z-index: 0;
}

.qms-status-filter-pills__thumb.is-animated {
  transition:
    transform var(--qms-duration-base, 180ms) var(--qms-ease-out, ease),
    width var(--qms-duration-base, 180ms) var(--qms-ease-out, ease),
    height var(--qms-duration-base, 180ms) var(--qms-ease-out, ease);
}

.qms-status-filter-pills__item {
  position: relative;
  z-index: 1;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 1 0 auto;
  min-width: 0;
  min-height: 30px;
  padding: 5px 8px;
  border: 0;
  border-radius: 7.5px;
  background-color: transparent;
  color: var(--qms-text-regular, var(--el-text-color-regular));
  font: inherit;
  font-size: var(--qms-font-size-control-sm, 12px);
  font-weight: 500;
  line-height: 1.2;
  white-space: nowrap;
  box-sizing: border-box;
  cursor: pointer;
  -webkit-tap-highlight-color: transparent;
  transition: color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

.qms-status-filter-pills__item:focus-visible {
  z-index: 2;
}

.qms-status-filter-pills--wrapped .qms-status-filter-pills__item {
  flex: 1 0 calc((100% - (var(--qms-pills-cols) - 1) * 3px - 1px) / var(--qms-pills-cols));
}

.qms-status-filter-pills__label {
  display: inline-block;
  white-space: nowrap;
  transition: transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease);
}

.qms-status-filter-pills__item:active:not(:disabled) {
  transform: none;
}

.qms-status-filter-pills__item:not(:disabled):active .qms-status-filter-pills__label {
  transform: scale(0.97);
}

.qms-status-filter-pills__item:hover:not(:disabled):not(.is-active) {
  background-color: var(--qms-bg-hover, rgba(0, 0, 0, 0.042));
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.qms-status-filter-pills__item.is-active {
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-weight: 600;
}

.qms-status-filter-pills:not(.has-thumb) .qms-status-filter-pills__item.is-active {
  background-color: var(--qms-segmented-thumb, var(--qms-bg-surface, var(--el-bg-color)));
  box-shadow: var(--qms-segmented-thumb-shadow);
}

.qms-status-filter-pills__item:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

@media (min-width: 769px) and (max-width: 900px) {
  .qms-status-filter-bar--desktop {
    flex-wrap: nowrap;
    overflow-x: auto;
    scrollbar-width: none;
  }

  .qms-status-filter-bar--desktop::-webkit-scrollbar {
    display: none;
  }

  .qms-status-filter-bar__segmented {
    flex: 0 0 auto;
    max-width: none;
  }
}

@media (pointer: coarse) {
  .qms-status-filter-pills__item {
    min-height: 36px;
    padding: 6px 10px;
  }

  .qms-status-filter-pills .qms-status-filter-pills__item:focus-visible {
    outline: none;
  }

  .qms-status-filter-bar__select :deep(.el-select__wrapper) {
    min-height: 36px;
  }
}
</style>
