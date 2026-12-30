<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Bell } from '@element-plus/icons-vue'
import DashboardCard from './DashboardCard.vue'
import { useAnnouncement, type Announcement } from '@/composables/useAnnouncement'
import { loadMarkdownRenderer, type MarkdownRenderer } from '@/utils/markdown'

const { announcementList } = useAnnouncement()

const markdownRenderer = shallowRef<MarkdownRenderer | null>(null)
const rendererFailed = ref(false)
const renderedCache = new Map<string, string>()
let isMounted = true

onBeforeUnmount(() => {
  isMounted = false
  renderedCache.clear()
})

const sortedAnnouncements = computed<Announcement[]>(() => {
  const list = announcementList.value
  if (list.length <= 1) return list
  const pinned: Announcement[] = []
  const normal: Announcement[] = []
  for (const item of list) {
    if (item.pinned) {
      pinned.push(item)
    } else {
      normal.push(item)
    }
  }
  return pinned.length > 0 ? [...pinned, ...normal] : list
})

watch(
  () => announcementList.value,
  (list) => {
    renderedCache.clear()
    if (list.length === 0 || markdownRenderer.value) {
      return
    }
    void loadMarkdownRenderer()
      .then((renderer) => {
        if (!isMounted) return
        rendererFailed.value = false
        markdownRenderer.value = renderer
      })
      .catch(() => {
        if (isMounted) rendererFailed.value = true
      })
  },
  { immediate: true },
)

const renderMd = (content: string): string => {
  const renderer = markdownRenderer.value
  if (!renderer || !content) return ''
  const cached = renderedCache.get(content)
  if (cached !== undefined) return cached
  const rendered = renderer.render(content)
  renderedCache.set(content, rendered)
  return rendered
}

const getLevelTag = (
  level?: Announcement['level'],
): { text: string; type: 'warning' | 'danger' } | null => {
  if (level === 'warning') return { text: '提醒', type: 'warning' }
  if (level === 'danger') return { text: '重要', type: 'danger' }
  return null
}

const getItemLevelClass = (level?: Announcement['level']): string => {
  if (level === 'warning') return 'announcement-item--warning'
  if (level === 'danger') return 'announcement-item--danger'
  return ''
}
</script>

<template>
  <Transition name="qms-fade">
    <DashboardCard
      v-if="sortedAnnouncements.length > 0"
      class="announcement-section"
      title="系统公告"
      :icon="Bell"
    >
      <div class="qms-grouped-list announcement-list">
        <div
          v-for="(announcement, index) in sortedAnnouncements"
          :key="`${announcement.id ?? 'i'}-${index}`"
          class="qms-grouped-row announcement-item"
          :class="getItemLevelClass(announcement.level)"
        >
          <div class="announcement-body">
            <div class="announcement-header">
              <div class="announcement-title-group">
                <el-tag
                  v-if="announcement.pinned"
                  size="small"
                  effect="plain"
                  class="announcement-badge"
                >
                  置顶
                </el-tag>
                <el-tag
                  v-if="getLevelTag(announcement.level)"
                  size="small"
                  effect="plain"
                  :type="getLevelTag(announcement.level)!.type"
                  class="announcement-badge"
                >
                  {{ getLevelTag(announcement.level)!.text }}
                </el-tag>
                <h3 class="announcement-title">{{ announcement.title }}</h3>
              </div>
              <div v-if="announcement.time" class="announcement-time qms-tabular">
                {{ announcement.time }}
              </div>
            </div>
            <div class="announcement-content">
              <div v-if="rendererFailed" class="content-text content-text--plain">
                {{ announcement.content }}
              </div>
              <!-- eslint-disable vue/no-v-html -->
              <div
                v-else
                class="content-text qms-prose"
                v-html="renderMd(announcement.content)"
              ></div>
              <!-- eslint-enable vue/no-v-html -->
            </div>
          </div>
        </div>
      </div>
    </DashboardCard>
  </Transition>
</template>

<style scoped>
.announcement-list {
  display: flex;
  flex-direction: column;
}

.announcement-item {
  align-items: stretch;
  padding: 12px 14px;
}

.announcement-item--warning {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
}

.announcement-item--danger {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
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

.announcement-title-group {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  flex: 1 1 160px;
  min-width: 0;
}

.announcement-badge {
  flex-shrink: 0;
}

.announcement-time {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
}

.announcement-title {
  margin: 0;
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  min-width: 0;
  text-wrap: balance;
}

.announcement-content .content-text {
  font-size: var(--qms-font-size-sub, 13px);
  line-height: 1.65;
  word-break: break-word;
}

.announcement-content .content-text--plain {
  white-space: pre-wrap;
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.announcement-content .content-text :deep(h1),
.announcement-content .content-text :deep(h2),
.announcement-content .content-text :deep(h3),
.announcement-content .content-text :deep(h4) {
  margin: 8px 0 4px;
  font-size: 13.5px;
  line-height: 1.45;
  border-bottom: none;
  padding-bottom: 0;
}

.announcement-content .content-text :deep(p) {
  margin: 4px 0;
}

.announcement-content .content-text :deep(ul),
.announcement-content .content-text :deep(ol) {
  margin: 4px 0 6px;
  padding-left: 18px;
}

.announcement-content .content-text :deep(img) {
  max-width: 100%;
  height: auto;
  border-radius: var(--qms-radius-control, 8px);
}

.announcement-content .content-text :deep(table) {
  display: block;
  overflow-x: auto;
  overscroll-behavior-x: contain;
  max-width: 100%;
}
</style>
