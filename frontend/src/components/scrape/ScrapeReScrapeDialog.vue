<template>
  <el-dialog
    :model-value="visible"
    title="重新识别"
    width="var(--qms-dialog-width-lg)"
    :close-on-click-modal="false"
    :close-on-press-escape="!reidentifying"
    :show-close="!reidentifying"
    :before-close="handleBeforeClose"
    @update:model-value="handleVisibleUpdate"
  >
    <div class="re-scrape-dialog-content">
      <div class="search-section">
        <el-form
          :label-position="isMobile ? 'top' : 'right'"
          :label-width="isMobile ? 'auto' : '80px'"
          :disabled="Boolean(reidentifying)"
          @submit.prevent="handleSearch"
        >
          <el-form-item label="文件名">
            <el-text class="original-file-name">{{ form.originalFileName }}</el-text>
          </el-form-item>
          <el-form-item label="搜索方式">
            <el-segmented
              :model-value="searchMode"
              :options="SEARCH_MODE_OPTIONS"
              :disabled="Boolean(reidentifying)"
              class="qms-segmented--natural"
              aria-label="搜索方式"
              @update:model-value="handleSearchModeUpdate"
            />
          </el-form-item>
          <div v-if="searchMode === 'name'" class="search-row">
            <el-form-item label="名称" class="name-input">
              <el-input
                :model-value="form.name"
                aria-label="影视剧名称"
                placeholder="请输入影视剧名称"
                @update:model-value="updateFormField('name', $event)"
                @keydown.enter="handleEnterSearch"
              />
            </el-form-item>
            <el-form-item label="年份" class="year-input">
              <el-input
                :model-value="form.year"
                aria-label="年份"
                placeholder="年份"
                type="text"
                inputmode="numeric"
                autocomplete="off"
                :spellcheck="false"
                class="qms-tabular"
                @update:model-value="updateFormField('year', $event)"
                @keydown.enter="handleEnterSearch"
              />
            </el-form-item>
          </div>
          <div v-if="searchMode === 'tmdb'" class="search-row">
            <el-form-item label="TMDB ID" class="tmdb-input">
              <el-input
                :model-value="form.tmdb_id"
                aria-label="TMDB ID"
                placeholder="请输入 TMDB ID"
                type="text"
                inputmode="numeric"
                autocomplete="off"
                :spellcheck="false"
                class="qms-mono qms-tabular"
                @update:model-value="updateFormField('tmdb_id', $event)"
                @keydown.enter="handleEnterSearch"
              />
            </el-form-item>
          </div>
          <el-form-item label="季" v-if="form.type === 'tvshow'">
            <div class="season-episode-row">
              <el-input
                :model-value="form.season"
                placeholder="季数"
                type="text"
                inputmode="numeric"
                autocomplete="off"
                :spellcheck="false"
                class="season-episode-input qms-tabular"
                aria-label="季数"
                @update:model-value="updateFormField('season', $event)"
                @keydown.enter="handleEnterSearch"
              />
              <span class="episode-label">集</span>
              <el-input
                :model-value="form.episode"
                placeholder="集数"
                type="text"
                inputmode="numeric"
                autocomplete="off"
                :spellcheck="false"
                class="season-episode-input qms-tabular"
                aria-label="集数"
                @update:model-value="updateFormField('episode', $event)"
                @keydown.enter="handleEnterSearch"
              />
            </div>
          </el-form-item>
        </el-form>
      </div>

      <div class="search-results-section" v-if="searchResults.length > 0">
        <div class="results-header">
          <el-icon aria-hidden="true">
            <Film />
          </el-icon>
          <span class="qms-tabular">搜索结果（{{ searchResults.length }}）</span>
        </div>
        <div class="results-list">
          <div class="result-item" v-for="item in searchResults" :key="item.tmdb_id">
            <div class="result-poster">
              <el-image :src="item.poster_url" fit="cover" lazy>
                <template #error>
                  <div class="poster-placeholder">
                    <el-icon aria-hidden="true">
                      <Picture />
                    </el-icon>
                  </div>
                </template>
              </el-image>
            </div>
            <div class="result-info">
              <div class="result-title">{{ item.title }}</div>
              <div class="result-original-title" v-if="item.original_title !== item.title">
                原名：{{ item.original_title }}
              </div>
              <div class="result-meta">
                <el-tag size="small" type="info" class="qms-tabular">{{
                  item.year || '未知年份'
                }}</el-tag>
                <el-tag size="small" type="info" class="qms-mono qms-tabular"
                  >TMDB ID：{{ item.tmdb_id }}</el-tag
                >
              </div>
              <div class="result-overview" v-if="item.overview">
                {{ item.overview }}
              </div>
            </div>
            <div class="result-action">
              <el-button
                type="primary"
                size="small"
                :loading="item.selecting"
                :disabled="Boolean(reidentifying)"
                @click="handleSelectResult(item)"
              >
                选择
              </el-button>
            </div>
          </div>
        </div>
      </div>

      <div class="empty-results" v-if="hasSearched && searchResults.length === 0">
        <el-empty description="未找到匹配结果" :image-size="60">
          <el-button
            v-if="searchMode === 'name'"
            size="small"
            @click="handleSearchModeUpdate('tmdb')"
          >
            改用 TMDB ID 搜索
          </el-button>
        </el-empty>
      </div>
    </div>
    <template #footer>
      <div class="dialog-footer">
        <el-button :disabled="Boolean(reidentifying)" @click="handleCancel">取消</el-button>
        <el-button
          type="primary"
          :icon="Search"
          :loading="searchLoading"
          :disabled="Boolean(reidentifying)"
          @click="handleSearch"
        >
          搜索
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import type { ScrapeRecord, TmdbSearchResult } from '@/api/scrapeRecords'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { Film, Picture, Search } from '@element-plus/icons-vue'

export interface SelectableTmdbSearchResult extends TmdbSearchResult {
  selecting: boolean
}

export interface ReScrapeFormState {
  type: ScrapeRecord['type'] | ''
  id: number
  name: string
  year: string
  tmdb_id: string
  originalFileName: string
  season: number | string
  episode: number | string
  status: ScrapeRecord['status'] | ''
}

export type ReScrapeSearchMode = 'name' | 'tmdb'

const props = defineProps<{
  visible: boolean
  form: ReScrapeFormState
  searchMode: ReScrapeSearchMode
  searchResults: SelectableTmdbSearchResult[]
  searchLoading: boolean
  reidentifying?: boolean
  hasSearched: boolean
  beforeClose?: (done: () => void) => void
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  'update:form': [value: ReScrapeFormState]
  'update:searchMode': [value: ReScrapeSearchMode]
  'search-mode-change': [value: ReScrapeSearchMode]
  search: []
  'select-result': [item: SelectableTmdbSearchResult]
  cancel: []
}>()

const { isMobile } = useDeviceType()

const updateFormField = <K extends keyof ReScrapeFormState>(
  key: K,
  value: ReScrapeFormState[K],
) => {
  if (props.reidentifying) return
  emit('update:form', {
    ...props.form,
    [key]: value,
  })
}

const SEARCH_MODE_OPTIONS = [
  { label: '名称+年份', value: 'name' },
  { label: 'TMDB ID', value: 'tmdb' },
]

const handleSearchModeUpdate = (value: string | number | boolean | undefined) => {
  if (props.reidentifying) return
  if (value === 'name' || value === 'tmdb') {
    emit('update:searchMode', value)
    emit('search-mode-change', value)
  }
}

const { handleBeforeClose: guardBeforeClose, createCancelHandler } = useDialogSubmitGuard(() =>
  Boolean(props.reidentifying),
)

const handleBeforeClose = (done: () => void) => {
  guardBeforeClose(() => {
    if (props.beforeClose) {
      props.beforeClose(done)
      return
    }
    done()
  })
}

const handleVisibleUpdate = (value: boolean) => {
  if (!value && props.reidentifying) return
  emit('update:visible', value)
}

const handleCancel = createCancelHandler(() => {
  emit('cancel')
})

const handleSearch = () => {
  if (props.reidentifying || props.searchLoading) return
  emit('search')
}

const handleEnterSearch = (event: KeyboardEvent) => {
  if (event.isComposing || event.keyCode === 229) return
  event.preventDefault()
  handleSearch()
}

const handleSelectResult = (item: SelectableTmdbSearchResult) => {
  if (props.reidentifying) return
  emit('select-result', item)
}
</script>

<style scoped>
.re-scrape-dialog-content {
  max-height: min(62vh, 560px);
  max-height: min(62dvh, 560px);
  overflow-y: auto;
  overscroll-behavior: contain;
}

.original-file-name {
  min-width: 0;
  max-width: 100%;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.search-section {
  margin-bottom: 20px;
}

.search-row {
  display: flex;
  gap: 12px;
}

.search-row .name-input {
  flex: 1;
  min-width: 0;
}

.search-row .year-input {
  width: 150px;
}

.search-row .tmdb-input {
  flex: 1;
  min-width: 0;
  max-width: 250px;
}

.season-episode-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  width: 100%;
}

.season-episode-input {
  width: 100px;
  max-width: 100%;
}

.episode-label {
  color: var(--qms-text-regular);
  font-size: var(--qms-font-size-body, 14px);
  flex-shrink: 0;
}

.search-results-section {
  margin-top: 16px;
  border-top: 1px solid var(--qms-hairline);
  padding-top: 16px;
}

.results-header {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.results-list {
  display: flex;
  flex-direction: column;
  gap: 12px;
  max-height: 300px;
  overflow-y: auto;
  overscroll-behavior: contain;
}

.result-item {
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 12px;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
}

.result-poster {
  width: 60px;
  height: 90px;
  flex-shrink: 0;
  border-radius: 6px;
  overflow: hidden;
  background: var(--qms-bg-track);
}

.result-poster .el-image {
  width: 100%;
  height: 100%;
}

.poster-placeholder {
  width: 100%;
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--qms-text-muted);
  font-size: 24px;
}

.result-info {
  flex: 1;
  min-width: 0;
}

.result-title {
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  margin-bottom: 4px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.result-original-title {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
  margin-bottom: 8px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.result-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 8px;
}

.result-overview {
  margin-top: 8px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  line-height: 1.5;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
  text-overflow: ellipsis;
}

.result-action {
  flex-shrink: 0;
}

.empty-results {
  padding: 20px 0;
}

@media (max-width: 768px) {
  .re-scrape-dialog-content {
    max-height: min(64vh, calc(100vh - 200px));
    max-height: min(64dvh, calc(100dvh - 200px));
    overflow-y: auto;
    -webkit-overflow-scrolling: touch;
  }

  .results-list {
    max-height: min(38vh, 280px);
    max-height: min(38dvh, 280px);
    overflow-y: auto;
    -webkit-overflow-scrolling: touch;
  }

  .search-row {
    flex-direction: column;
    gap: 0;
  }

  .search-row .year-input,
  .search-row .tmdb-input {
    width: 100%;
    max-width: 100%;
  }

  .result-item {
    display: grid;
    grid-template-columns: 48px minmax(0, 1fr);
    align-items: start;
    gap: 10px 12px;
    padding: 10px;
  }

  .result-poster {
    grid-column: 1;
    grid-row: 1;
    width: 48px;
    height: 72px;
  }

  .result-info {
    grid-column: 2;
    grid-row: 1;
    width: 100%;
  }

  .result-action {
    grid-column: 1 / -1;
    grid-row: 2;
    width: 100%;
    margin-top: 2px;
  }

  .result-action .el-button {
    width: 100%;
  }
}
</style>
