<template>
  <div class="main-content-container category-strategy-container">
    <PageHeader />

    <el-tabs v-model="activeTab" @tab-change="handleTabChange" type="card">
      <!-- 电影分类 tab -->
      <el-tab-pane label="电影" name="movie">
        <div class="tab-content">
          <div class="card-actions-header">
            <el-button type="primary" :icon="Plus" @click="handleAdd('movie')" class="add-button">
              添加分类
            </el-button>
          </div>

          <div class="cards-container">
            <el-card
              shadow="never"
              class="qms-card category-card"
              v-for="row in movieCategories"
              :key="row.id"
            >
              <template #header>
                <div class="card-header">
                  <div class="card-title">
                    <el-tooltip class="box-item" :content="'ID：' + row.id" placement="bottom">
                      #{{ row.id }} {{ row.name }}
                    </el-tooltip>
                  </div>
                </div>
              </template>

              <div class="card-body">
                <div class="info-item">
                  <span class="info-label">语言：</span>
                  <span class="info-value">
                    {{
                      row.language_array && row.language_array.length > 0
                        ? row.language_array.map((l: string) => getLanguageName(l)).join(', ')
                        : '全部语言'
                    }}
                  </span>
                </div>
                <div class="info-item">
                  <span class="info-label">类别：</span>
                  <span class="info-value">
                    {{
                      row.genre_id_array && row.genre_id_array.length > 0
                        ? row.genre_id_array.map((g: number) => getMovieGenreName(g)).join(', ')
                        : '全部分类'
                    }}
                  </span>
                </div>
                <div class="info-item">
                  <span class="info-label">创建时间：</span>
                  <span class="info-value qms-tabular">{{
                    formatDateTime(row.created_at ? row.created_at : 0)
                  }}</span>
                </div>
              </div>

              <template #footer>
                <div class="card-actions">
                  <span v-if="row.id === 1" class="text-muted">系统预设</span>
                  <template v-else>
                    <el-button
                      type="primary"
                      size="small"
                      :icon="Edit"
                      @click="handleEdit('movie', row)"
                    >
                      编辑
                    </el-button>
                    <el-button
                      type="danger"
                      size="small"
                      :icon="Delete"
                      @click="handleDelete('movie', row.id)"
                    >
                      删除
                    </el-button>
                  </template>
                </div>
              </template>
            </el-card>

            <div v-if="movieCategories.length === 0" class="empty-card-col">
              <el-card shadow="never" class="empty-card">
                <div class="empty-content">
                  <el-icon class="empty-icon">
                    <Folder />
                  </el-icon>
                  <p class="empty-text">暂无电影分类策略</p>
                </div>
              </el-card>
            </div>
          </div>
        </div>
      </el-tab-pane>

      <!-- 电视剧分类 tab -->
      <el-tab-pane label="电视剧" name="tvshow">
        <div class="tab-content">
          <div class="card-actions-header">
            <el-button type="primary" :icon="Plus" @click="handleAdd('tvshow')" class="add-button">
              添加分类
            </el-button>
          </div>

          <div class="cards-container">
            <el-card
              shadow="never"
              class="qms-card category-card"
              v-for="row in tvshowCategories"
              :key="row.id"
            >
              <template #header>
                <div class="card-header">
                  <div class="card-title">
                    <el-tooltip class="box-item" :content="'ID：' + row.id" placement="bottom">
                      #{{ row.id }} {{ row.name }}
                    </el-tooltip>
                  </div>
                </div>
              </template>

              <div class="card-body">
                <div class="info-item">
                  <span class="info-label">国家或地区：</span>
                  <span class="info-value">
                    {{
                      row.country_array && row.country_array.length > 0
                        ? row.country_array.map((c: string) => getCountryName(c)).join(', ')
                        : '全部国家'
                    }}
                  </span>
                </div>
                <div class="info-item">
                  <span class="info-label">类别：</span>
                  <span class="info-value">
                    {{
                      row.genre_id_array && row.genre_id_array.length > 0
                        ? row.genre_id_array.map((g: number) => getTvshowGenreName(g)).join(', ')
                        : '全部分类'
                    }}
                  </span>
                </div>
                <div class="info-item">
                  <span class="info-label">创建时间：</span>
                  <span class="info-value qms-tabular">{{
                    formatDateTime(row.created_at ? row.created_at : 0)
                  }}</span>
                </div>
              </div>

              <template #footer>
                <div class="card-actions">
                  <span v-if="row.id === 1" class="text-muted">系统预设</span>
                  <template v-else>
                    <el-button
                      type="primary"
                      size="small"
                      :icon="Edit"
                      @click="handleEdit('tvshow', row)"
                    >
                      编辑
                    </el-button>
                    <el-button
                      type="danger"
                      size="small"
                      :icon="Delete"
                      @click="handleDelete('tvshow', row.id)"
                    >
                      删除
                    </el-button>
                  </template>
                </div>
              </template>
            </el-card>

            <div v-if="tvshowCategories.length === 0" class="empty-card-col">
              <el-card shadow="never" class="empty-card">
                <div class="empty-content">
                  <el-icon class="empty-icon">
                    <Folder />
                  </el-icon>
                  <p class="empty-text">暂无电视剧分类策略</p>
                </div>
              </el-card>
            </div>
          </div>
        </div>
      </el-tab-pane>
    </el-tabs>

    <!-- 添加/编辑弹窗 -->
    <el-dialog
      v-model="dialogVisible"
      :title="dialogType === 'add' ? '添加分类' : '编辑分类'"
      width="500px"
      :close-on-click-modal="false"
      @close="handleDialogClose"
    >
      <el-form ref="formRef" :model="formData" :rules="formRules" label-width="100px">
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
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" @click="handleSubmit">确认</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { ref, reactive, computed, onMounted, useTemplateRef } from 'vue'
import { ElMessage, ElMessageBox, type FormInstance } from 'element-plus'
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
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { useHttpClient } from '@/http/client'
import { Plus, Edit, Delete, Folder } from '@element-plus/icons-vue'
import PageHeader from '@/components/common/PageHeader.vue'

// 响应式数据
const activeTab = ref<ScrapeCategoryType>('movie')
const dialogVisible = ref(false)
const dialogType = ref<'add' | 'edit'>('add')
const editingId = ref<number | null>(null)
const editingType = ref<'movie' | 'tvshow'>('movie')
const formRef = useTemplateRef<FormInstance>('formRef')
const http = useHttpClient()

// 时间格式化函数
const formatDateTime = (timestamp: number) => {
  if (!timestamp) return ''
  const date = new Date(timestamp * 1000) // 转换为毫秒
  const year = date.getFullYear()
  const month = String(date.getMonth() + 1).padStart(2, '0')
  const day = String(date.getDate()).padStart(2, '0')
  const hours = String(date.getHours()).padStart(2, '0')
  const minutes = String(date.getMinutes()).padStart(2, '0')
  const seconds = String(date.getSeconds()).padStart(2, '0')
  return `${year}-${month}-${day} ${hours}:${minutes}:${seconds}`
}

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

// 计算属性
const currentGenres = computed(() => {
  return activeTab.value === 'movie' ? movieGenres.value : tvshowGenres.value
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

const handleTabChange = () => {
  loadCategories()
}

const reportError = (error: unknown, fallbackMessage: string, refreshAfterSuccess = false) => {
  const messagePrefix = refreshAfterSuccess ? '操作已成功，但刷新分类列表失败' : undefined
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage: messagePrefix ?? fallbackMessage,
    publicMessages: scrapeCategoryPublicMessages,
    messagePrefix,
  })
}

const loadLanguages = async () => {
  try {
    languages.value = await fetchScrapeLanguages(http)
  } catch (error) {
    reportError(error, '加载语言列表失败')
  }
}

const loadCountries = async () => {
  try {
    countries.value = await fetchScrapeCountries(http)
  } catch (error) {
    reportError(error, '加载国家列表失败')
  }
}

const loadMovieGenres = async () => {
  try {
    movieGenres.value = await fetchScrapeGenres(http, 'movie')
  } catch (error) {
    reportError(error, '加载电影类别失败')
  }
}

const loadTvshowGenres = async () => {
  try {
    tvshowGenres.value = await fetchScrapeGenres(http, 'tvshow')
  } catch (error) {
    reportError(error, '加载电视剧类别失败')
  }
}

const loadCategories = async (refreshAfterSuccess = false) => {
  try {
    const type = activeTab.value
    // 按发起请求时的分类类型写回，避免切换页签后写入另一类列表。
    const categories = (await fetchScrapeCategories(http, type)).map((item) => ({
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
  try {
    await ElMessageBox.confirm('确定要删除该分类吗？', '确认删除', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      type: 'warning',
    })

    const result = await deleteScrapeCategory(http, type, id)
    if (result.warnings.length > 0)
      ElMessage.warning([result.message?.trim(), ...result.warnings].filter(Boolean).join('；'))
    else ElMessage.success(result.message?.trim() || '删除成功')
    await loadCategories(true)
  } catch (error: unknown) {
    if (!isMessageBoxCancelError(error)) {
      reportError(error, '删除分类失败')
    }
  }
}

const resetForm = () => {
  formData.id = 0
  formData.name = ''
  formData.languages = []
  formData.genres = []
  if (formRef.value) {
    formRef.value.resetFields()
  }
}

const handleDialogClose = () => {
  resetForm()
}

const handleSubmit = async () => {
  // 表单校验失败由字段自身展示，避免把校验对象作为请求错误处理。
  if (!formRef.value || !(await formRef.value.validate().catch(() => false))) return

  const action = dialogType.value === 'add' ? '添加' : '编辑'
  try {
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
    if (result.warnings.length)
      ElMessage.warning([result.message?.trim(), ...result.warnings].filter(Boolean).join('；'))
    else ElMessage.success(result.message?.trim() || `${action}成功`)
    dialogVisible.value = false
    await loadCategories(true)
  } catch (error: unknown) {
    reportError(error, `${action}分类失败`)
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

.card-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
}

.card-title {
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
}

.cards-container {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(300px, 1fr));
  gap: 16px;
  margin-top: 16px;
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

.card-actions-header {
  margin-bottom: 16px;
}

.card-body {
  padding: 6px 0;
  min-height: 120px;
}

.info-item {
  display: flex;
  align-items: flex-start;
  margin-bottom: 10px;
  font-size: 13px;
}

.info-item:last-child {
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

.empty-card-col {
  grid-column: 1 / -1;
}

.empty-card {
  display: flex;
  justify-content: center;
  align-items: center;
  height: 180px;
  border: 1px dashed var(--qms-border-default);
  border-radius: var(--qms-radius-inner);
  background-color: var(--qms-bg-grouped);
}

.empty-content {
  text-align: center;
  color: var(--qms-text-secondary);
}

.empty-icon {
  font-size: 42px;
  margin-bottom: 12px;
}

.empty-text {
  margin: 0;
  font-size: 13.5px;
}

.text-muted {
  font-size: 12.5px;
  color: var(--qms-text-muted);
}

@media (max-width: 768px) {
  .cards-container {
    grid-template-columns: 1fr;
  }
}
</style>
