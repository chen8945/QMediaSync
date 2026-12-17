<script setup lang="ts" generic="K extends string = string">
import { computed } from 'vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHashTabs, type HashTabItem } from '@/composables/useHashTabs'
import type { PageHeaderVariant } from '@/router/pageMeta'
import PageHeader from './PageHeader.vue'

const props = withDefaults(
  defineProps<{
    tabs: readonly HashTabItem<K>[]
    defaultTab: K
    tabsAriaLabel?: string
    title?: string
    description?: string
    icon?: string
    variant?: PageHeaderVariant
    resolveHash?: (rawHash: string) => K | null
    onBeforeSelect?: (nextTab: K) => boolean | void
    suppressPanels?: boolean
  }>(),
  {
    tabsAriaLabel: '设置分组',
    title: undefined,
    description: undefined,
    icon: undefined,
    variant: undefined,
    resolveHash: undefined,
    onBeforeSelect: undefined,
    suppressPanels: false,
  },
)

const emit = defineEmits<{
  change: [tab: K]
}>()

const { isMobile } = useDeviceType()
const { activeTab, visited, isVisited, selectTab } = useHashTabs<K>({
  tabs: () => props.tabs,
  defaultTab: () => props.defaultTab,
  resolveHash: (rawHash) => props.resolveHash?.(rawHash) ?? null,
  onBeforeSelect: (nextTab) => props.onBeforeSelect?.(nextTab),
  skipVisit: () => props.suppressPanels,
})

const segmentedOptions = computed(() =>
  props.tabs.map((tab) => ({ label: tab.label, value: tab.value })),
)

const handleSelectTab = (value: string | number | boolean) => {
  if (typeof value !== 'string') return
  const matched = props.tabs.find((tab) => tab.value === value)
  if (!matched) return
  if (selectTab(matched.value)) {
    emit('change', matched.value)
  }
}

defineExpose({
  activeTab,
  visited,
  isVisited,
  selectTab,
})
</script>

<template>
  <div class="main-content-container qms-settings-tab-shell">
    <PageHeader :title="title" :description="description" :icon="icon" :variant="variant">
      <template #actions>
        <div class="qms-settings-tab-shell__header-actions">
          <div class="qms-settings-tab-shell__tabs-wrap">
            <el-segmented
              class="qms-settings-tab-shell__tabs"
              :class="{ 'qms-segmented--natural': !isMobile }"
              :model-value="activeTab"
              :options="segmentedOptions"
              :size="isMobile ? 'small' : 'default'"
              :block="isMobile"
              :aria-label="tabsAriaLabel"
              @change="handleSelectTab"
            />
          </div>
          <slot name="actions" :active-tab="activeTab" />
        </div>
      </template>
    </PageHeader>

    <slot name="before-panels" :active-tab="activeTab" />

    <div v-if="!suppressPanels" class="qms-settings-tab-shell__panels">
      <template v-for="tab in tabs" :key="tab.value">
        <div
          v-if="isVisited(tab.value)"
          v-show="activeTab === tab.value"
          class="settings-tab-panel"
        >
          <slot :name="tab.value" :active="activeTab === tab.value" :tab="tab.value">
            <slot name="panel" :tab="tab.value" :active="activeTab === tab.value" />
          </slot>
        </div>
      </template>
    </div>
  </div>
</template>

<style scoped>
.qms-settings-tab-shell,
.qms-settings-tab-shell__panels,
.settings-tab-panel {
  min-width: 0;
}

.qms-settings-tab-shell__header-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  max-width: 100%;
}

.qms-settings-tab-shell__tabs-wrap {
  max-width: 100%;
  min-width: 0;
}

.settings-tab-panel {
  animation: qms-fade-in var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out) both;
}

@media (max-width: 768px) {
  .qms-settings-tab-shell__header-actions {
    width: 100%;
  }

  .qms-settings-tab-shell__tabs-wrap {
    width: 100%;
    overflow-x: auto;
    overscroll-behavior-x: contain;
    scrollbar-width: none;
    padding: 2px;
    margin: -2px;
  }

  .qms-settings-tab-shell__tabs-wrap::-webkit-scrollbar {
    display: none;
  }

  .qms-settings-tab-shell__tabs {
    width: 100%;
    min-width: max-content;
  }

  .qms-settings-tab-shell__tabs :deep(.el-segmented__item) {
    min-height: 40px;
  }
}
</style>
