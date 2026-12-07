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

    <div class="cards-container">
      <el-card
        shadow="never"
        class="qms-card category-card"
        v-for="row in activeCategories"
        :key="`${activeTab}-${row.id}`"
      >
        <template #header>
          <div class="category-card-header">
            <div class="card-title">
              <el-tooltip :content="'ID：' + row.id" placement="bottom">
                <span class="qms-tabular">#{{ row.id }}</span>
              </el-tooltip>
              {{ row.name }}
            </div>
          </div>
        </template>

        <div class="category-card-body">
          <div class="category-info-item">
            <span class="info-label">{{ activeTab === 'movie' ? '语言：' : '国家或地区：' }}</span>
            <span class="info-value">{{ getRegionSummary(row) }}</span>
          </div>
          <div class="category-info-item">
            <span class="info-label">类别：</span>
            <span class="info-value">{{ getGenreSummary(row) }}</span>
          </div>
          <div class="category-info-item">
            <span class="info-label">创建时间：</span>
            <span class="info-value qms-tabular">{{
              row.created_at ? formatDateTime(row.created_at) : ''
            }}</span>
          </div>
        </div>

        <template #footer>
          <div class="card-actions">
            <span v-if="row.id === 1" class="text-muted">系统预设</span>
            <template v-else>
              <el-tooltip content="编辑分类" placement="top">
                <el-button
                  class="qms-card-tool"
                  circle
                  :icon="Edit"
                  :disabled="deletingId !== null"
                  aria-label="编辑分类"
                  @click="handleEdit(activeTab, row)"
                />
              </el-tooltip>
              <el-tooltip content="删除分类" placement="top">
                <el-button
                  class="qms-card-tool qms-card-tool--danger"
                  circle
                  :icon="Delete"
                  :loading="isDeletingCategory(activeTab, row.id)"
                  :disabled="deletingId !== null"
                  aria-label="删除分类"
                  @click="handleDelete(activeTab, row.id)"
                />
              </el-tooltip>
            </template>
          </div>
        </template>
      </el-card>

      <div v-if="activeCategories.length === 0" class="qms-card category-empty-state">
        <el-empty
          :description="activeTab === 'movie' ? '暂无电影分类策略' : '暂无电视剧分类策略'"
          :image-size="80"
        />
      </div>
    </div>

    <!-- 添加/编辑弹窗 -->
    <el-dialog
      v-model="dialogVisible"
      :title="dialogType === 'add' ? '添加分类' : '编辑分类'"
      width="min(500px, calc(100vw - 32px))"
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
        <el-button :disabled="submitting" @click="dialogVisible = false">取消</el-button>
        <el-button
          type="primary"
          :loading="submitting"
          :disabled="submitting"
          @click="handleSubmit"
        >
          确认
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { ref, reactive, computed, onMounted, useTemplateRef } from 'vue'
import { ElMessageBox, type FormInstance } from 'element-plus'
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
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { showOperationResult } from '@/utils/operationFeedback'
import { formatDateTime } from '@/utils/timeUtils'
import { useHttpClient } from '@/http/client'
import { useDeviceType } from '@/composables/useDeviceType'
import { Plus, Edit, Delete } from '@element-plus/icons-vue'
import PageHeader from '@/components/common/PageHeader.vue'

// 响应式数据
const { isMobile } = useDeviceType()
const activeTab = ref<ScrapeCategoryType>('movie')
const dialogVisible = ref(false)
const dialogType = ref<'add' | 'edit'>('add')
const editingId = ref<number | null>(null)
const editingType = ref<'movie' | 'tvshow'>('movie')
const submitting = ref(false)
const deletingId = ref<string | null>(null)
let confirmingDelete = false
const categoriesRequestGate = useActiveRequestGate()
const formRef = useTemplateRef<FormInstance>('formRef')
const http = useHttpClient()

const getDeletingKey = (type: ScrapeCategoryType, id: number) => `${type}:${id}`
const isDeletingCategory = (type: ScrapeCategoryType, id: number) =>
  deletingId.value === getDeletingKey(type, id)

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
  loadCategories()
}

const reportError = (error: unknown, fallbackMessage: string, refreshAfterSuccess = false) => {
  if (!categoriesRequestGate.isActive()) return
  const messagePrefix = refreshAfterSuccess ? '操作已成功，但刷新分类列表失败' : undefined
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage: messagePrefix ?? fallbackMessage,
    publicMessages: scrapeCategoryPublicMessages,
    messagePrefix,
  })
}

const loadLanguages = async () => {
  try {
    const data = await fetchScrapeLanguages(http)
    if (!categoriesRequestGate.isActive()) return
    languages.value = data
  } catch (error) {
    if (!categoriesRequestGate.isActive()) return
    reportError(error, '加载语言列表失败')
  }
}

const loadCountries = async () => {
  try {
    const data = await fetchScrapeCountries(http)
    if (!categoriesRequestGate.isActive()) return
    countries.value = data
  } catch (error) {
    if (!categoriesRequestGate.isActive()) return
    reportError(error, '加载国家列表失败')
  }
}

const loadMovieGenres = async () => {
  try {
    const data = await fetchScrapeGenres(http, 'movie')
    if (!categoriesRequestGate.isActive()) return
    movieGenres.value = data
  } catch (error) {
    if (!categoriesRequestGate.isActive()) return
    reportError(error, '加载电影类别失败')
  }
}

const loadTvshowGenres = async () => {
  try {
    const data = await fetchScrapeGenres(http, 'tvshow')
    if (!categoriesRequestGate.isActive()) return
    tvshowGenres.value = data
  } catch (error) {
    if (!categoriesRequestGate.isActive()) return
    reportError(error, '加载电视剧类别失败')
  }
}

const loadCategories = async (refreshAfterSuccess = false) => {
  if (!categoriesRequestGate.isActive()) return
  const requestId = categoriesRequestGate.next()
  const type = activeTab.value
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

    if (type === 'movie') {
      movieCategories.value = categories
    } else {
      tvshowCategories.value = categories
    }
  } catch (error) {
    if (!categoriesRequestGate.isCurrent(requestId)) return
    reportError(error, '加载分类列表失败', refreshAfterSuccess)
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
  if (!categoriesRequestGate.isActive() || confirmingDelete || deletingId.value !== null) return

  try {
    confirmingDelete = true
    await ElMessageBox.confirm('确定要删除该分类吗？', '确认删除', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      type: 'warning',
    })
    confirmingDelete = false
    if (!categoriesRequestGate.isActive()) return

    if (deletingId.value !== null) return
    deletingId.value = key

    const result = await deleteScrapeCategory(http, type, id)
    if (!categoriesRequestGate.isActive()) return
    showOperationResult(result, '删除成功', { includeFallbackWithWarnings: false })
    await loadCategories(true)
  } catch (error: unknown) {
    if (!categoriesRequestGate.isActive()) return
    if (!isMessageBoxCancelError(error)) {
      reportError(error, '删除分类失败')
    }
  } finally {
    confirmingDelete = false
    if (categoriesRequestGate.isActive() && deletingId.value === key) {
      deletingId.value = null
    }
  }
}

const resetForm = () => {
  formData.id = 0
  formData.name = ''
  formData.languages = []
  formData.genres = []
  formRef.value?.clearValidate()
}

const handleDialogBeforeClose = (done: () => void) => {
  if (submitting.value) return
  done()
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

.category-card-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
}

.card-title {
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.cards-container {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(340px, 1fr));
  gap: 16px;
}

.category-card {
  border-radius: var(--qms-radius-card);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-surface);
  box-shadow: var(--qms-shadow-card);
  transition: border-color 0.15s ease;
}

.category-card:hover {
  border-color: var(--qms-border-strong);
}

.category-card-body {
  padding: 6px 0;
  min-height: 120px;
}

.category-info-item {
  display: flex;
  align-items: flex-start;
  margin-bottom: 10px;
  font-size: var(--qms-font-size-sub, 13px);
}

.category-info-item:last-child {
  margin-bottom: 0;
}

.info-label {
  font-weight: 500;
  color: var(--qms-text-secondary);
  margin-right: 8px;
  min-width: 64px;
  white-space: nowrap;
}

.info-value {
  flex: 1;
  color: var(--qms-text-primary);
  word-break: break-word;
}

.card-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.card-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.category-empty-state {
  grid-column: 1 / -1;
  padding: 12px 0;
}

.text-muted {
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary);
}

@media (max-width: 768px) {
  .cards-container {
    grid-template-columns: 1fr;
    gap: 12px;
  }

  .category-card-body {
    min-height: 0;
  }
}
</style>
