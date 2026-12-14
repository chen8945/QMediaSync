<script lang="ts">
type SanitizeFn = (dirty: string) => string

let sanitizerPromise: Promise<SanitizeFn> | null = null

const DANGER_COLOR_NAMES = new Set([
  'red',
  'crimson',
  'darkred',
  'firebrick',
  'orangered',
  'tomato',
])

const WARNING_COLOR_NAMES = new Set(['orange', 'darkorange', 'goldenrod', 'chocolate'])

const parseRgbChannels = (raw: string): [number, number, number] | null => {
  const value = raw.trim().toLowerCase()
  const hexMatch = /^#([0-9a-f]{3}|[0-9a-f]{6})$/.exec(value)
  if (hexMatch) {
    const hex = hexMatch[1]!
    if (hex.length === 3) {
      return [
        Number.parseInt(hex[0]! + hex[0]!, 16),
        Number.parseInt(hex[1]! + hex[1]!, 16),
        Number.parseInt(hex[2]! + hex[2]!, 16),
      ]
    }
    return [
      Number.parseInt(hex.slice(0, 2), 16),
      Number.parseInt(hex.slice(2, 4), 16),
      Number.parseInt(hex.slice(4, 6), 16),
    ]
  }

  const rgbMatch = /^rgba?\(\s*(\d{1,3})\s*[,\s]\s*(\d{1,3})\s*[,\s]\s*(\d{1,3})/.exec(value)
  if (rgbMatch) {
    return [Number(rgbMatch[1]), Number(rgbMatch[2]), Number(rgbMatch[3])]
  }

  return null
}

const classifyHighlightColor = (raw: string): 'danger' | 'warning' | null => {
  const value = raw.trim().toLowerCase()
  if (!value) return null
  if (DANGER_COLOR_NAMES.has(value)) return 'danger'
  if (WARNING_COLOR_NAMES.has(value)) return 'warning'

  const rgb = parseRgbChannels(value)
  if (!rgb) return null
  const [r, g, b] = rgb
  if (r >= 180 && g >= 75 && g <= 185 && b <= 90 && r - b >= 90 && g - b >= 40) {
    return 'warning'
  }
  if (r >= 165 && r - g >= 60 && r - b >= 60) {
    return 'danger'
  }
  return null
}

// 规范化后端富文本公告中的内联黑字、白底与超大字号，避免暗色下隐身或破坏排版层次，同时保留醒目语义色。
const normalizeAnnouncementHtml = (cleanHtml: string): string => {
  if (!cleanHtml || typeof document === 'undefined') return cleanHtml
  const template = document.createElement('template')
  template.innerHTML = cleanHtml

  const elements = template.content.querySelectorAll('*')
  for (const el of elements) {
    if (!(el instanceof HTMLElement)) continue

    let rawColor = el.style.color || ''
    if (el.tagName === 'FONT') {
      if (!rawColor) {
        rawColor = el.getAttribute('color') || ''
      }
      el.removeAttribute('color')
      el.removeAttribute('size')
      el.removeAttribute('face')
    }

    const tone = classifyHighlightColor(rawColor)
    if (tone === 'danger') {
      el.classList.add('qms-announcement-danger')
    } else if (tone === 'warning') {
      el.classList.add('qms-announcement-warning')
    }

    if (el.hasAttribute('style')) {
      el.style.removeProperty('color')
      el.style.removeProperty('background')
      el.style.removeProperty('background-color')
      el.style.removeProperty('font-size')
      el.style.removeProperty('line-height')
      el.style.removeProperty('font-family')
      if (!el.getAttribute('style')?.trim()) {
        el.removeAttribute('style')
      }
    }

    if (el.tagName === 'A' && el.getAttribute('target') === '_blank') {
      el.setAttribute('rel', 'noopener noreferrer')
    }
  }

  return template.innerHTML
}

const loadSanitizer = (): Promise<SanitizeFn> => {
  if (!sanitizerPromise) {
    sanitizerPromise = import('dompurify')
      .then(
        ({ default: DOMPurify }) =>
          (dirty: string) =>
            normalizeAnnouncementHtml(DOMPurify.sanitize(dirty)),
      )
      .catch((error) => {
        sanitizerPromise = null
        throw error
      })
  }
  return sanitizerPromise
}
</script>

<script setup lang="ts">
import { onBeforeUnmount, shallowRef, watch } from 'vue'
import { Bell } from '@element-plus/icons-vue'
import { useAnnouncement } from '@/composables/useAnnouncement'

const { announcementList, announcementLoading } = useAnnouncement()

const sanitize = shallowRef<SanitizeFn | null>(null)
let isMounted = true

onBeforeUnmount(() => {
  isMounted = false
})

watch(
  () => announcementList.value.length > 0,
  (hasAnnouncements) => {
    if (!hasAnnouncements || sanitize.value) {
      return
    }
    void loadSanitizer()
      .then((fn) => {
        if (isMounted) sanitize.value = fn
      })
      .catch(() => {})
  },
  { immediate: true },
)

const sanitizeHtml = (content: string): string => {
  if (!sanitize.value || !content) return ''
  return sanitize.value(content)
}
</script>

<template>
  <Transition name="qms-fade">
    <section
      v-if="announcementList.length > 0"
      v-loading="announcementLoading"
      class="qms-card-sm announcement-section"
      aria-label="系统公告"
    >
      <div class="section-header">
        <div class="section-title">
          <span class="title-icon" aria-hidden="true">
            <el-icon><Bell /></el-icon>
          </span>
          <span>系统公告</span>
        </div>
      </div>

      <div class="qms-grouped-list announcement-list">
        <div
          v-for="(announcement, index) in announcementList"
          :key="announcement.id || index"
          class="qms-grouped-row announcement-item"
        >
          <div class="announcement-body">
            <div class="announcement-header">
              <div class="announcement-title">{{ announcement.title }}</div>
              <div v-if="announcement.time" class="announcement-time qms-tabular">
                {{ announcement.time }}
              </div>
            </div>
            <div class="announcement-content">
              <!-- eslint-disable-next-line vue/no-v-html -->
              <div class="content-text" v-html="sanitizeHtml(announcement.content)"></div>
            </div>
          </div>
        </div>
      </div>
    </section>
  </Transition>
</template>

<style scoped>
.announcement-section {
  padding: 16px 20px;
}

.section-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-bottom: 12px;
}

.section-title {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.title-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 16px;
  flex-shrink: 0;
}

.announcement-list {
  display: flex;
  flex-direction: column;
}

.announcement-item {
  align-items: stretch;
  padding: 12px 14px;
}

.announcement-body {
  display: flex;
  flex-direction: column;
  gap: 6px;
  width: 100%;
  min-width: 0;
}

.announcement-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 4px 12px;
}

.announcement-time {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
}

.announcement-title {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  flex: 1 1 160px;
  min-width: 0;
}

.announcement-content .content-text {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-regular, var(--el-text-color-regular));
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
}

.announcement-content .content-text :deep(img) {
  max-width: 100%;
  height: auto;
}

.announcement-content .content-text :deep(table) {
  display: block;
  overflow-x: auto;
  max-width: 100%;
}

.announcement-content .content-text :deep(h1),
.announcement-content .content-text :deep(h2),
.announcement-content .content-text :deep(h3),
.announcement-content .content-text :deep(h4) {
  margin: 4px 0;
  font-size: 13.5px;
  font-weight: 600;
  line-height: 1.5;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.announcement-content .content-text :deep(p) {
  margin: 0 0 4px;
  font-size: inherit;
  line-height: inherit;
}

.announcement-content .content-text :deep(p:last-child) {
  margin-bottom: 0;
}

.announcement-content .content-text :deep(ul),
.announcement-content .content-text :deep(ol) {
  margin: 4px 0;
  padding-left: 18px;
}

.announcement-content .content-text :deep(a) {
  color: var(--qms-brand, var(--el-color-primary));
  text-decoration: none;
}

.announcement-content .content-text :deep(a:hover) {
  text-decoration: underline;
}

.announcement-content .content-text :deep(.qms-announcement-danger) {
  color: var(--qms-danger, var(--el-color-danger));
  font-weight: 500;
}

.announcement-content .content-text :deep(.qms-announcement-warning) {
  color: var(--qms-warning, var(--el-color-warning));
  font-weight: 500;
}

@media (max-width: 768px) {
  .announcement-section {
    padding: 14px 16px;
  }
}
</style>
