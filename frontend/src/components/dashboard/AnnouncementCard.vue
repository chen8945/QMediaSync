<script lang="ts">
type SanitizeFn = (dirty: string) => string

let sanitizerPromise: Promise<SanitizeFn> | null = null

const loadSanitizer = (): Promise<SanitizeFn> => {
  if (!sanitizerPromise) {
    sanitizerPromise = import('dompurify')
      .then(
        ({ default: DOMPurify }) =>
          (dirty: string) =>
            DOMPurify.sanitize(dirty),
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
  font-size: 14.5px;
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
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.announcement-time {
  font-size: 12px;
  color: var(--qms-text-muted, var(--el-text-color-secondary));
  white-space: nowrap;
}

.announcement-title {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  flex: 1;
  min-width: 0;
}

.announcement-content .content-text {
  font-size: 13px;
  color: var(--qms-text-regular, var(--el-text-color-regular));
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
}

@media (max-width: 768px) {
  .announcement-section {
    padding: 14px 16px;
  }
}
</style>
