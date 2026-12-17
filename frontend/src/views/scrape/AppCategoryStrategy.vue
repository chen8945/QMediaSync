<template>
  <div class="main-content-container category-strategy-container">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <el-segmented
            v-model="activeTab"
            :options="categoryTypeOptions"
            :size="isMobile ? 'small' : 'default'"
            aria-label="分类类型"
            @change="handleTabChange"
          />
          <el-button
            type="primary"
            :size="isMobile ? 'small' : 'default'"
            :icon="Plus"
            @click="handleAdd(activeTab)"
          >
            添加分类
          </el-button>
        </div>
      </template>
    </PageHeader>

    <div class="category-state-block">
      <ListStateBlock
        :loading="loading && !activeCategories.length"
        :empty="activeCategories.length === 0"
        :empty-description="activeTab === 'movie' ? '暂无电影分类策略' : '暂无电视剧分类策略'"
      >
        <template #empty-actions>
          <el-button type="primary" :icon="Plus" @click="handleAdd(activeTab)">
            添加分类
          </el-button>
        </template>
        <TransitionGroup tag="div" :name="cardTransitionName" class="qms-card-grid">
          <EntityCard
            v-for="row in activeCategories"
            :key="`${activeTab}-${row.id}`"
            class="category-card"
            status-tone="none"
          >
            <template #header>
              <div class="qms-entity-card__title-wrapper">
                <el-tooltip
                  :content="'ID：' + row.id"
                  placement="bottom"
                  popper-class="qms-contained-tooltip"
                  :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                >
                  <span class="qms-entity-card__id qms-tabular">#{{ row.id }}</span>
                </el-tooltip>
                <span class="category-card-title">{{ row.name }}</span>
              </div>
            </template>

            <div class="qms-grouped-list qms-entity-card__info-list">
              <div class="qms-grouped-row qms-entity-card__info-row">
                <span class="qms-entity-card__info-label">{{
                  activeTab === 'movie' ? '语言' : '国家或地区'
                }}</span>
                <span class="qms-entity-card__info-value">{{ getRegionSummary(row) }}</span>
              </div>
              <div class="qms-grouped-row qms-entity-card__info-row">
                <span class="qms-entity-card__info-label">类别</span>
                <span class="qms-entity-card__info-value">{{ getGenreSummary(row) }}</span>
              </div>
              <div class="qms-grouped-row qms-entity-card__info-row">
                <span class="qms-entity-card__info-label">创建时间</span>
                <span class="qms-entity-card__info-value qms-tabular">{{
                  row.created_at ? formatDateTime(row.created_at) : ''
                }}</span>
              </div>
            </div>

            <template #footer>
              <div class="card-actions">
                <span v-if="row.id === 1" class="text-muted">系统预设</span>
                <template v-else>
                  <el-tooltip
                    content="编辑分类"
                    placement="top"
                    popper-class="qms-contained-tooltip"
                    :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                  >
                    <el-button
                      class="qms-card-tool"
                      circle
                      :icon="Edit"
                      :disabled="deleting.hasAnyPending.value"
                      aria-label="编辑分类"
                      @click="handleEdit(activeTab, row)"
                    />
                  </el-tooltip>
                  <InlineConfirmPopover
                    title="删除该分类策略？"
                    :description="`将删除分类策略“${row.name}”，删除后无法恢复`"
                    confirm-text="删除分类"
                    confirm-type="danger"
                    placement="top-end"
                    :loading="isDeletingCategory(activeTab, row.id)"
                    :disabled="deleting.hasAnyPending.value"
                    @confirm="handleDelete(activeTab, row.id)"
                  >
                    <template #reference="{ open }">
                      <span class="card-tool-trigger">
                        <el-tooltip
                          :disabled="open"
                          content="删除分类"
                          placement="top"
                          popper-class="qms-contained-tooltip"
                          :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                        >
                          <el-button
                            class="qms-card-tool qms-card-tool--danger"
                            circle
                            :icon="Delete"
                            :loading="isDeletingCategory(activeTab, row.id)"
                            :disabled="deleting.hasAnyPending.value"
                            aria-label="删除分类"
                          />
                        </el-tooltip>
                      </span>
                    </template>
                  </InlineConfirmPopover>
                </template>
              </div>
            </template>
          </EntityCard>
        </TransitionGroup>
      </ListStateBlock>
    </div>

    <!-- 添加/编辑弹窗 -->
    <el-dialog
      v-model="dialogVisible"
      :title="dialogType === 'add' ? '添加分类' : '编辑分类'"
      width="var(--qms-dialog-width-md)"
      :close-on-click-modal="false"
      :close-on-press-escape="!submitting"
      :show-close="!submitting"
      :before-close="handleDialogBeforeClose"
      destroy-on-close
      @close="handleDialogClose"
    >
      <el-form
        ref="formRef"
        :model="formData"
        :rules="formRules"
        :label-position="isMobile ? 'top' : 'right'"
        :label-width="isMobile ? 'auto' : '100px'"
        @submit.prevent="handleSubmit"
      >
        <el-form-item label="分类名称" prop="name">
          <el-input v-model="formData.name" placeholder="请输入分类名称" />
        </el-form-item>

        <el-form-item :label="editingType === 'movie' ? '语言' : '国家'" prop="languages">
          <el-select
            v-model="formData.languages"
            multiple
            collapse-tags
            collapse-tags-tooltip
            filterable
            :placeholder="
              editingType === 'movie'
                ? '请输入语言名称搜索或选择（多选）'
                : '请输入国家名称搜索或选择（多选）'
            "
            style="width: 100%"
          >
            <el-option
              v-for="item in editingType === 'movie' ? languages : countries"
              :key="item.code"
              :label="item.name"
              :value="item.code"
            />
          </el-select>
        </el-form-item>

        <el-form-item label="类别" prop="genres">
          <el-select
            v-model="formData.genres"
            multiple
            collapse-tags
            collapse-tags-tooltip
            filterable
            placeholder="请输入类别名称搜索或选择（多选）"
            style="width: 100%"
          >
            <el-option
              v-for="genre in currentGenres"
              :key="genre.id"
              :label="genre.name"
              :value="genre.id"
            />
          </el-select>
        </el-form-item>
      </el-form>

      <template #footer>
        <el-button :disabled="submitting" @click="handleCancelDialog">取消</el-button>
        <el-button
          type="primary"
          :loading="submitting"
          :disabled="submitting"
          @click="handleSubmit"
        >
          {{ dialogType === 'add' ? '添加分类' : '保存修改' }}
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { ref, reactive, computed, nextTick, onMounted, useTemplateRef } from 'vue'
import type { FormInstance } from 'element-plus'
import {
  deleteScrapeCategory,
  fetchScrapeCategories,
  fetchScrapeCountries,
  fetchScrapeGenres,
  fetchScrapeLanguages,
  saveScrapeCategory,
  scrapeCategoryPublicMessages,
  type ScrapeCategory,
  type ScrapeCategoryType,
} from '@/api/scrapeCategories'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { usePendingKeys } from '@/composables/usePendingKeys'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { formatDateTime } from '@/utils/timeUtils'
import { useHttpClient } from '@/http/client'
import { useDeviceType } from '@/composables/useDeviceType'
import { Plus, Edit, Delete } from '@element-plus/icons-vue'
import EntityCard from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import ListStateBlock from '@/components/common/ListStateBlock.vue'
import PageHeader from '@/components/common/PageHeader.vue'

const FIXED_TOOLTIP_POPPER_OPTIONS = { strategy: 'fixed' as const }

// 响应式数据
const { isMobile } = useDeviceType()
const activeTab = ref<ScrapeCategoryType>('movie')
const loading = ref(true)
const dialogVisible = ref(false)
const dialogType = ref<'add' | 'edit'>('add')
const editingId = ref<number | null>(null)
const editingType = ref<'movie' | 'tvshow'>('movie')
const submitting = ref(false)
const deleting = usePendingKeys<string>()
const categoriesRequestGate = useActiveRequestGate()
const formRef = useTemplateRef<FormInstance>('formRef')
const http = useHttpClient()

const suppressCardTransition = ref(false)
let cardTransitionToken = 0
const cardTransitionName = computed(() => (suppressCardTransition.value ? '' : 'qms-card-list'))
const runWithoutCardTransition = () => {
  suppressCardTransition.value = true
  const token = ++cardTransitionToken
  void nextTick(() => {
    if (token === cardTransitionToken) {
      suppressCardTransition.value = false
    }
  })
}

const reportError = createErrorReporter(scrapeCategoryPublicMessages, {
  isActive: () => categoriesRequestGate.isActive(),
})

const { handleBeforeClose: handleDialogBeforeClose, createCancelHandler: createDialogCancel } =
  useDialogSubmitGuard(submitting)
const handleCancelDialog = createDialogCancel(() => {
  dialogVisible.value = false
})

const getDeletingKey = (type: ScrapeCategoryType, id: number) => `${type}:${id}`
const isDeletingCategory = (type: ScrapeCategoryType, id: number) =>
  deleting.isPending(getDeletingKey(type, id))

const movieCategories = ref<ScrapeCategory[]>([])
const tvshowCategories = ref<ScrapeCategory[]>([])

// 语言、国家和类别数据
const languages = ref<{ code: string; name: string }[]>([])
const countries = ref<{ code: string; name: string }[]>([])
const movieGenres = ref<{ id: number; name: string }[]>([])
const tvshowGenres = ref<{ id: number; name: string }[]>([])

// 表单数据
const formData = reactive({
  id: 0,
  name: '',
  languages: [] as string[],
  genres: [] as number[],
})

// 表单验证规则
const formRules = {
  name: [{ required: true, message: '请输入分类名称', trigger: 'blur' }],
}

const categoryTypeOptions: { label: string; value: ScrapeCategoryType }[] = [
  { label: '电影', value: 'movie' },
  { label: '电视剧', value: 'tvshow' },
]

// 计算属性
const activeCategories = computed(() => {
  return activeTab.value === 'movie' ? movieCategories.value : tvshowCategories.value
})

const currentGenres = computed(() => {
  return editingType.value === 'movie' ? movieGenres.value : tvshowGenres.value
})

// 方法
const getLanguageName = (code: string) => {
  const lang = languages.value.find((l) => l.code === code.toLowerCase())
  return lang ? lang.name : code
}

const getCountryName = (code: string) => {
  const country = countries.value.find((c) => c.code === code)
  return country ? country.name : code
}

const getMovieGenreName = (id: number): string => {
  const genre = movieGenres.value.find((g) => g.id === id)
  return genre ? genre.name : id.toString()
}

const getTvshowGenreName = (id: number): string => {
  const genre = tvshowGenres.value.find((g) => g.id === id)
  return genre ? genre.name : id.toString()
}

const getRegionSummary = (row: ScrapeCategory): string => {
  if (activeTab.value === 'movie') {
    return row.language_array && row.language_array.length > 0
      ? row.language_array.map((l) => getLanguageName(l)).join(', ')
      : '全部语言'
  }
  return row.country_array && row.country_array.length > 0
    ? row.country_array.map((c) => getCountryName(c)).join(', ')
    : '全部国家'
}

const getGenreSummary = (row: ScrapeCategory): string => {
  if (!row.genre_id_array || row.genre_id_array.length === 0) {
    return '全部分类'
  }
  const resolveGenre = activeTab.value === 'movie' ? getMovieGenreName : getTvshowGenreName
  return row.genre_id_array.map((g) => resolveGenre(g)).join(', ')
}

const handleTabChange = () => {
  runWithoutCardTransition()
  void loadCategories()
}

const loadLanguages = async () => {
  try {
    const data = await fetchScrapeLanguages(http)
    if (!categoriesRequestGate.isActive()) return
    languages.value = data
  } catch (error) {
    reportError(error, '加载语言列表失败')
  }
}

const loadCountries = async () => {
  try {
    const data = await fetchScrapeCountries(http)
    if (!categoriesRequestGate.isActive()) return
    countries.value = data
  } catch (error) {
    reportError(error, '加载国家列表失败')
  }
}

const loadMovieGenres = async () => {
  try {
    const data = await fetchScrapeGenres(http, 'movie')
    if (!categoriesRequestGate.isActive()) return
    movieGenres.value = data
  } catch (error) {
    reportError(error, '加载电影类别失败')
  }
}

const loadTvshowGenres = async () => {
  try {
    const data = await fetchScrapeGenres(http, 'tvshow')
    if (!categoriesRequestGate.isActive()) return
    tvshowGenres.value = data
  } catch (error) {
    reportError(error, '加载电视剧类别失败')
  }
}

const loadCategories = async (refreshAfterSuccess = false) => {
  if (!categoriesRequestGate.isActive()) return
  const requestId = categoriesRequestGate.next()
  const type = activeTab.value
  loading.value = true
  try {
    // 按发起请求时的分类类型写回，避免切换页签后写入另一类列表。
    const response = await fetchScrapeCategories(http, type)
    if (!categoriesRequestGate.isCurrent(requestId)) return
    const categories = response.map((item) => ({
      id: item.id,
      name: item.name,
      language_array: item.language_array || [],
      country_array: item.country_array || [],
      genre_id_array: item.genre_id_array || [],
      created_at: item.created_at,
    }))

    runWithoutCardTransition()
    if (type === 'movie') {
      movieCategories.value = categories
    } else {
      tvshowCategories.value = categories
    }
  } catch (error) {
    if (!categoriesRequestGate.isCurrent(requestId)) return
    if (refreshAfterSuccess) {
      notifyHttpError(error, '加载分类列表失败', {
        fallbackMessage: '操作已成功，但刷新分类列表失败',
        publicMessages: scrapeCategoryPublicMessages,
        messagePrefix: '操作已成功，但刷新分类列表失败',
      })
    } else {
      reportError(error, '加载分类列表失败')
    }
  } finally {
    if (categoriesRequestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

const handleAdd = (type: 'movie' | 'tvshow') => {
  dialogType.value = 'add'
  editingType.value = type
  editingId.value = null
  resetForm()
  dialogVisible.value = true
}

const handleEdit = (type: 'movie' | 'tvshow', row: ScrapeCategory) => {
  dialogType.value = 'edit'
  editingType.value = type
  editingId.value = row.id

  // 填充表单数据
  formData.id = row.id
  formData.name = row.name
  // 根据类型使用不同的数组字段
  if (type === 'movie') {
    formData.languages = [...(row.language_array || [])]
  } else {
    formData.languages = [...(row.country_array || [])]
  }
  formData.genres = [...(row.genre_id_array || [])]

  dialogVisible.value = true
}

const handleDelete = async (type: 'movie' | 'tvshow', id: number) => {
  const key = getDeletingKey(type, id)
  if (!categoriesRequestGate.isActive() || deleting.hasAnyPending.value) return

  await deleting.run(key, async () => {
    try {
      const result = await deleteScrapeCategory(http, type, id)
      if (!categoriesRequestGate.isActive()) return
      showOperationResult(result, '删除成功', { includeFallbackWithWarnings: false })
      await loadCategories(true)
    } catch (error: unknown) {
      reportError(error, '删除分类失败')
    }
  })
}

const resetForm = () => {
  formData.id = 0
  formData.name = ''
  formData.languages = []
  formData.genres = []
  formRef.value?.clearValidate()
}

const handleDialogClose = () => {
  resetForm()
}

const handleSubmit = async () => {
  if (!categoriesRequestGate.isActive() || submitting.value || !formRef.value) return

  const action = dialogType.value === 'add' ? '添加' : '编辑'
  submitting.value = true
  let saved = false
  try {
    // 表单校验失败由字段自身展示，避免把校验对象作为请求错误处理。
    if (!(await formRef.value.validate().catch(() => false))) return
    if (!categoriesRequestGate.isActive()) return

    const payload: ScrapeCategory = {
      id: dialogType.value === 'add' ? 0 : formData.id,
      name: formData.name,
      genre_id_array: formData.genres,
    }

    if (editingType.value === 'movie') {
      payload.language_array = formData.languages
    } else {
      payload.country_array = formData.languages
    }

    const result = await saveScrapeCategory(http, editingType.value, payload)
    if (!categoriesRequestGate.isActive()) return
    showOperationResult(result, `${action}成功`, { includeFallbackWithWarnings: false })
    saved = true
  } catch (error: unknown) {
    if (!categoriesRequestGate.isActive()) return
    reportError(error, `${action}分类失败`)
  } finally {
    if (categoriesRequestGate.isActive()) {
      submitting.value = false
    }
  }
  if (saved && categoriesRequestGate.isActive()) {
    dialogVisible.value = false
    await loadCategories(true)
  }
}

// 初始化
onMounted(async () => {
  await Promise.all([
    loadLanguages(),
    loadCountries(),
    loadMovieGenres(),
    loadTvshowGenres(),
    loadCategories(),
  ])
})
</script>

<style scoped>
.category-strategy-container {
  border: 0;
}

.header-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px;
}

.category-state-block :deep(.qms-list-state) {
  margin-bottom: 20px;
}

.category-card-title {
  min-width: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  word-break: break-word;
  line-height: 1.4;
}

.card-actions {
  display: flex;
  justify-content: flex-end;
  align-items: center;
  gap: 8px;
}

.card-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.card-tool-trigger {
  display: inline-flex;
}

.text-muted {
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary);
}
</style>
