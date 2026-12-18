<template>
  <div class="scrape-path-form-page" :class="{ 'is-mobile': checkIsMobile }">
    <PageHeader actions-position="start" actions-layout="stacked">
      <template #actions>
        <el-button type="primary" :icon="ArrowLeft" @click="goBack" size="small" link>
          返回刮削目录
        </el-button>
      </template>
    </PageHeader>

    <el-alert v-if="directoryLoadError" type="error" :closable="false" show-icon>
      <template #title>{{ directoryLoadError }}</template>
      <el-button :loading="loading" @click="loadDirectoryData(Number(route.params.id))">
        重新加载目录
      </el-button>
    </el-alert>

    <section class="qms-card qms-form-card">
      <el-form
        ref="formRef"
        :model="form"
        :rules="formRules"
        :disabled="formDisabled"
        label-width="140px"
        :label-position="checkIsMobile ? 'top' : 'left'"
        scroll-to-error
        @submit.prevent="handleSubmit"
      >
        <div class="qms-form-section-title qms-form-section-title--first">基础与路径</div>
        <el-form-item label="来源类型" prop="source_type" v-if="!isEditMode">
          <el-radio-group v-model="form.source_type" @change="handleSourceTypeChange">
            <el-radio-button
              v-for="typeItem in sourceTypeOptions"
              :key="typeItem.value"
              :value="typeItem.value"
            >
              {{ typeItem.label }}
            </el-radio-button>
          </el-radio-group>
          <div class="form-tip">
            <div v-if="form.source_type === 'local'">本地目录路径</div>
            <div v-if="form.source_type === '115'">需要先添加用于刮削的 115 账号并授权</div>
          </div>
        </el-form-item>
        <el-form-item
          label="网盘账号"
          prop="account_id"
          v-if="form.source_type !== 'local' && !isEditMode"
        >
          <el-select
            v-model="form.account_id"
            placeholder="请选择网盘账号"
            :loading="accountsLoading"
            @change="handleAccountChange"
          >
            <template v-for="account in accounts">
              <el-option
                v-if="account.source_type === form.source_type && account.authorized"
                :key="account.id"
                :label="account.name"
                :value="account.id"
              ></el-option>
            </template>
          </el-select>
          <div class="form-tip">选择用于刮削的网盘账号</div>
        </el-form-item>
        <el-form-item label="媒体类型" prop="media_type">
          <el-radio-group
            v-model="form.media_type"
            :disabled="formDisabled || isEditMode"
            @change="handleMediaTypeChange"
          >
            <el-radio-button value="movie">电影</el-radio-button>
            <el-radio-button value="tvshow">电视剧</el-radio-button>
            <el-radio-button value="other">其他</el-radio-button>
          </el-radio-group>
          <div class="form-tip">其他：只能整理不能刮削</div>
        </el-form-item>
        <el-form-item label="操作方式" prop="scrape_type">
          <el-radio-group v-model="form.scrape_type">
            <el-radio-button
              value="only_scrape"
              :disabled="formDisabled || form.media_type === 'other'"
              >仅刮削</el-radio-button
            >
            <el-radio-button
              value="scrape_and_rename"
              :disabled="formDisabled || form.media_type === 'other'"
              >刮削和整理</el-radio-button
            >
            <el-radio-button value="only_rename">仅整理</el-radio-button>
          </el-radio-group>
          <div class="form-tip">
            仅刮削：不移动、不重命名文件，只生成对应视频的 NFO、封面等元数据，不需要选择目标路径<br />
            刮削和整理：根据刮削结果移动并重命名文件，同时生成对应视频的
            NFO、封面等元数据，需要选择目标路径<br />
            仅整理：不重新刮削，只使用已查询到的信息整理文件；媒体类型为“其他”时必须已有
            NFO，否则无法获取整理信息
          </div>
        </el-form-item>
        <el-form-item label="整理方式" prop="rename_type" v-if="form.scrape_type !== 'only_scrape'">
          <el-radio-group v-model="form.rename_type">
            <el-radio-button value="move">移动</el-radio-button>
            <el-radio-button value="copy">复制</el-radio-button>
            <el-radio-button
              value="soft_symlink"
              :disabled="formDisabled || form.source_type !== 'local'"
              >软链接</el-radio-button
            >
            <el-radio-button
              value="hard_symlink"
              :disabled="formDisabled || form.source_type !== 'local'"
              >硬链接</el-radio-button
            >
          </el-radio-group>
          <div class="form-tip">
            移动：将视频文件移动到目标路径，元数据（NFO、字幕等）也会生成或移动到目标路径<br />
            复制：将文件复制到目标路径，元数据（NFO、字幕等）也会生成或复制到目标路径<br />
            软链接：在目标路径创建文件软链接，元数据（NFO、字幕等）会生成或复制到目标路径<br />
            硬链接：在目标路径创建文件硬链接，元数据（NFO、字幕等）会生成或复制到目标路径
          </div>
        </el-form-item>
        <el-form-item
          label="来源路径"
          prop="source_path"
          v-if="
            (form.source_type !== 'local' && form.account_id) ||
            form.source_type === 'local' ||
            isEditMode
          "
        >
          <div class="qms-form-dir-input">
            <el-input
              v-model="form.source_path"
              placeholder="点击选择目录"
              spellcheck="false"
              autocomplete="off"
              class="qms-mono"
              readonly
            />
            <el-button @click="openDirSelector(true)"> 选择目录 </el-button>
          </div>
          <div v-if="form.source_path != ''" class="selected-path-inline">
            <span class="path-label">选中目录路径：</span>
            <code class="path-url">{{ form.source_path }}</code>
          </div>
          <div class="form-tip">选择要刮削的源目录，系统会扫描该目录下的所有视频文件</div>
        </el-form-item>
        <el-form-item
          label="目标路径"
          prop="dest_path"
          v-if="
            ((form.source_type !== 'local' && form.account_id) ||
              form.source_type === 'local' ||
              isEditMode) &&
            form.scrape_type !== 'only_scrape'
          "
        >
          <div class="qms-form-dir-input">
            <el-input
              v-model="form.dest_path"
              placeholder="点击选择目标目录"
              spellcheck="false"
              autocomplete="off"
              class="qms-mono"
              readonly
            />
            <el-button @click="openDirSelector(false)"> 选择目录 </el-button>
          </div>
          <div v-if="form.dest_path != ''" class="selected-path-inline">
            <span class="path-label">选中目录路径：</span>
            <code class="path-url">{{ form.dest_path }}</code>
          </div>
          <div class="form-tip">选择刮削后文件的存放位置</div>
        </el-form-item>
        <div v-if="form.scrape_type !== 'only_scrape'" class="qms-form-section-title">
          分类与重命名
        </div>
        <el-form-item
          label="开启二级分类"
          prop="enable_category"
          v-if="form.scrape_type !== 'only_scrape'"
        >
          <el-switch v-model="form.enable_category" :active-value="true" :inactive-value="false" />
          <div class="form-tip">
            开启后会按二级分类策略组织文件，并在目标路径下先创建二级分类目录
          </div>
        </el-form-item>
        <el-form-item
          label="文件夹重命名模板"
          prop="folder_name_template"
          v-if="form.scrape_type !== 'only_scrape'"
        >
          <el-input
            v-model="form.folder_name_template"
            placeholder="留空保留原名称"
            spellcheck="false"
            autocomplete="off"
            class="qms-mono"
          />
          <div class="form-tip">
            详细请参考：<a
              href="https://github.com/chen8945/QMediaSync/wiki/%E6%95%B4%E7%90%86%E6%96%87%E4%BB%B6%EF%BC%88%E5%A4%B9%EF%BC%89%E6%A8%A1%E6%9D%BF%E5%8F%AF%E7%94%A8%E5%8F%98%E9%87%8F"
              target="_blank"
              rel="noopener noreferrer"
              >文件夹重命名模板</a
            >
          </div>
        </el-form-item>
        <el-form-item
          label="文件重命名模板"
          prop="file_name_template"
          v-if="form.scrape_type !== 'only_scrape'"
        >
          <el-input
            v-model="form.file_name_template"
            placeholder="留空保留原名称"
            spellcheck="false"
            autocomplete="off"
            class="qms-mono"
          />
          <div class="form-tip">
            详细请参考：<a
              href="https://github.com/chen8945/QMediaSync/wiki/%E6%95%B4%E7%90%86%E6%96%87%E4%BB%B6%EF%BC%88%E5%A4%B9%EF%BC%89%E6%A8%A1%E6%9D%BF%E5%8F%AF%E7%94%A8%E5%8F%98%E9%87%8F"
              target="_blank"
              rel="noopener noreferrer"
              >文件重命名模板</a
            >
          </div>
        </el-form-item>
        <div class="qms-form-section-title">扫描过滤与性能</div>
        <el-form-item label="要删除的关键词" prop="delete_keyword">
          <MetadataExtInput
            v-model="form.delete_keyword"
            placeholder="输入关键词后按回车添加"
            class="meta-ext-input limited-width-input"
            :autoAddDot="false"
            :disabled="formDisabled"
          />
          <div class="form-tip">
            从视频文件名中提取影视剧标题前会先删除这些关键词，有助于提升识别准确率
          </div>
        </el-form-item>
        <el-form-item label="最小视频文件大小" prop="min_video_size_mib">
          <div class="setting-number-control">
            <el-input-number
              v-model="form.min_video_size_mib"
              :min="0"
              :max="MAX_SAFE_MIB"
              :step="1"
              controls-position="right"
              class="setting-number-input qms-tabular"
              placeholder="请输入最小视频文件大小"
              @update:model-value="minVideoSizeBaseline.edited = true"
            />
            <span class="field-unit">MB</span>
          </div>
          <div class="form-tip">
            单位：MB，小于此值的视频文件将被忽略
            <template v-if="minVideoSizeExactHint">（{{ minVideoSizeExactHint }}）</template>
          </div>
        </el-form-item>
        <el-form-item label="视频文件扩展名" prop="video_ext_list">
          <MetadataExtInput
            v-model="form.video_ext_list"
            placeholder="输入视频文件扩展名后按回车添加"
            class="meta-ext-input limited-width-input"
            :disabled="formDisabled"
          />
          <div class="form-tip">支持的视频文件扩展名，用于筛选视频文件</div>
        </el-form-item>
        <el-form-item label="过滤无头像演员" prop="exclude_no_image_actor">
          <el-switch
            v-model="form.exclude_no_image_actor"
            :active-value="true"
            :inactive-value="false"
          />
          <div class="form-tip">没有头像的演员不会加入到 NFO 文件中</div>
        </el-form-item>
        <el-form-item label="删除整理完的非空路径" prop="force_delete_source_path">
          <el-switch
            v-model="form.force_delete_source_path"
            :active-value="true"
            :inactive-value="false"
          />
          <div class="form-tip">
            开启后，整理完成会强制删除源文件所在目录（常用于清理残留广告文件）；关闭时只会删除空目录
          </div>
        </el-form-item>
        <el-form-item label="刮削线程数" prop="max_threads">
          <div class="setting-number-control">
            <el-input-number
              v-model="form.max_threads"
              :min="SCRAPE_THREAD_LIMITS.min"
              :max="
                form.source_type === 'local'
                  ? SCRAPE_THREAD_LIMITS.localMax
                  : SCRAPE_THREAD_LIMITS.remoteMax
              "
              :step="1"
              :precision="0"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">个</span>
          </div>
          <div class="form-help">
            本地文件刮削的最大并发数，值越高速度越快；网盘刮削不受该设置影响。默认 5，在
            <router-link to="/settings/scrape#tmdb">刮削设置 → TMDB / 刮削源</router-link>
            中配置自己的 TMDB API Key 后才能修改本地目录并发数。
          </div>
        </el-form-item>
        <div class="qms-form-section-title">AI 识别与定时任务</div>
        <el-form-item label="启用 AI 识别" prop="enable_ai">
          <el-radio-group v-model="form.enable_ai">
            <el-radio-button value="">跟随全局</el-radio-button>
            <el-radio-button value="off">禁用</el-radio-button>
            <el-radio-button value="assist">辅助识别</el-radio-button>
            <el-radio-button value="enforce">强制使用</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            跟随全局：沿用
            <router-link to="/settings/scrape#ai">刮削设置 → AI 识别</router-link>
            中的全局默认识别模式。<br />
            辅助识别：优先使用常规规则解析，无法识别时再调用 AI；使用 OpenAI Chat
            且未填写自定义凭据时可使用系统内置默认配置。<br />
            强制使用：始终仅使用 AI 识别，失败时不再回退常规规则；必须在
            <router-link to="/settings/scrape#ai">刮削设置 → AI 识别</router-link>
            中配置自定义接口地址、API Key 和模型名称。<br />
            禁用：本目录不使用 AI 识别，仅使用常规规则解析。
          </div>
        </el-form-item>
        <el-form-item label="提示词" prop="ai_prompt">
          <el-input
            v-model="form.ai_prompt"
            type="textarea"
            placeholder="留空沿用全局或内置默认提示词"
            :disabled="formDisabled || form.enable_ai === 'off'"
            :rows="4"
            maxlength="1000"
          />
          <div class="form-help">
            用于覆盖当前目录的 AI 识别提示词；留空时优先沿用
            <router-link to="/settings/scrape#ai">刮削设置 → AI 识别</router-link>
            中的全局提示词，未配置则使用系统内置默认提示词。<br />
            <span v-if="form.ai_prompt === ''">
              内置默认提示词：{{ defaultAiPrompt }}{{ defaultAiPromptSuffix }}
            </span>
          </div>
        </el-form-item>
        <el-form-item label="定时任务" prop="enable_cron">
          <el-switch v-model="form.enable_cron" :active-value="true" :inactive-value="false" />
          <div class="form-tip">开启后会按 Cron 表达式定时执行刮削任务</div>
        </el-form-item>
        <template v-if="form.enable_cron">
          <el-form-item label="Cron 表达式" prop="cron_expression">
            <CronPreviewInput
              v-model="form.cron_expression"
              placeholder="0 3 * * *"
              :disabled="formDisabled"
              @change="validateCronExpression"
            >
              <template #help>
                <div class="form-tip">
                  标准 Cron 表达式格式：分 时 日 月 周（例如：0 3 * * * 表示每天凌晨 3 点）
                </div>
              </template>
            </CronPreviewInput>
          </el-form-item>
          <el-form-item label="Cron 描述">
            <div class="cron-description">
              {{ form.cron_description || '请输入有效的 Cron 表达式' }}
            </div>
          </el-form-item>
          <el-form-item label="快速选择">
            <el-select
              v-model="selectedCronPreset"
              placeholder="选择预设模板"
              @change="applyCronPreset"
            >
              <el-option label="每天凌晨 3 点" value="0 3 * * *" />
              <el-option label="每天凌晨 2 点" value="0 2 * * *" />
              <el-option label="每 2 小时" value="0 */2 * * *" />
              <el-option label="每 6 小时" value="0 */6 * * *" />
              <el-option label="周一到周五凌晨 3 点" value="0 3 * * 1-5" />
              <el-option label="每周日凌晨 3 点" value="0 3 * * 0" />
              <el-option label="每月 1 号凌晨 3 点" value="0 3 1 * *" />
            </el-select>
          </el-form-item>
        </template>
        <el-form-item
          label="启用 fanart.tv"
          prop="enable_fanart_tv"
          v-if="form.media_type == 'movie'"
        >
          <el-switch v-model="form.enable_fanart_tv" :active-value="true" :inactive-value="false" />
          <div class="form-tip">开启后会从 fanart.tv 下载高清图片，速度较慢，可能降低刮削效率</div>
        </el-form-item>
        <button type="submit" class="qms-sr-only" tabindex="-1" aria-hidden="true" />
      </el-form>

      <div class="qms-form-footer">
        <span v-if="isDirty" class="qms-form-footer__dirty-hint" aria-live="polite">
          <span class="dirty-dot" aria-hidden="true">●</span>
          <span>有未保存的修改</span>
        </span>
        <el-button @click="goBack">取消</el-button>
        <el-button
          type="primary"
          @click="handleSubmit"
          :loading="loading"
          :disabled="isEditMode && !directoryLoaded"
        >
          {{ isEditMode ? '保存修改' : '添加刮削目录' }}
        </el-button>
      </div>
    </section>

    <el-dialog
      v-model="showDirDialog"
      :title="isSelectSource ? '选择来源目录' : '选择目标目录'"
      width="var(--qms-dialog-width-lg)"
      :close-on-click-modal="false"
      destroy-on-close
    >
      <div class="qms-dir-selector">
        <DirectorySelector
          v-model="tempSelectedDir"
          :source-type="selectedSourceType"
          :account-id="selectedAccountId"
          :reset-on-select="false"
          @cancel="showDirDialog = false"
          @select="confirmSelectDir"
        />
      </div>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import PageHeader from '@/components/common/PageHeader.vue'
import { SCRAPE_THREAD_LIMITS } from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import {
  createDirectoryOperationIdempotencyKey,
  shouldRotateDirectoryOperationIdempotencyKey,
} from '@/api/directoryOperations'
import {
  fetchScrapePath,
  saveScrapePath,
  validateScrapePathCron,
  scrapePathErrorOptions,
  type ScrapePath,
} from '@/api/scrapePaths'
import {
  computed,
  nextTick,
  onMounted,
  ref,
  reactive,
  shallowRef,
  watch,
  useTemplateRef,
} from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { ArrowLeft } from '@element-plus/icons-vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { navigateBackOrReplace } from '@/utils/navigation'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { sourceTypeOptions } from '@/utils/sourceTypeUtils'
import {
  createLosslessMiBBaseline,
  formatExactBytesHint,
  MAX_SAFE_MIB,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'
import MetadataExtInput from '@/components/common/MetadataExtInput.vue'
import CronPreviewInput from '@/components/common/CronPreviewInput.vue'
import DirectorySelector from '@/components/files/DirectorySelector.vue'
import type { CloudAccount } from '@/types/account'
import type { DirInfo } from '@/types/files'

const http = useHttpClient()
const route = useRoute()
const router = useRouter()

const defaultAiPrompt = [
  '从文件名中提取电影名称和年份；名称中不能包含点、下划线、横杠、斜杠等特殊字符',
  '',
].join('\n')
const defaultAiPromptSuffix = [
  '输出格式：请严格按以下 JSON 格式返回，不要添加任何其他内容：{"name": "提取出的影视剧名称", "year": 年份或 0}',
  '现在请处理文件名：{{filename}}',
].join('\n')

const { isMobile: checkIsMobile } = useDeviceType()
const isEditMode = ref(Boolean(route.params.id))
const loading = ref(false)
const directoryLoaded = shallowRef(false)
const directoryLoadError = shallowRef('')
const formDisabled = computed(() => loading.value || (isEditMode.value && !directoryLoaded.value))

const formRef = useTemplateRef<FormInstance>('formRef')
const form = reactive<
  Omit<ScrapePath, 'is_running' | 'cron_expression' | 'account_id' | 'min_video_size_bytes'> & {
    account_id: number | ''
    cron_expression: string
    min_video_size_mib: number
  }
>({
  id: 0,
  source_type: '115',
  account_id: '',
  media_type: 'movie',
  source_path: '',
  source_path_id: '',
  dest_path: '',
  dest_path_id: '',
  scrape_type: 'scrape_and_rename',
  rename_type: '',
  enable_category: false,
  folder_name_template: '{title} ({year})',
  file_name_template: '{title} ({year})',
  delete_keyword: [] as string[],
  min_video_size_mib: 0,
  video_ext_list: [
    '.mp4',
    '.mkv',
    '.avi',
    '.mov',
    '.wmv',
    '.webm',
    '.flv',
    '.ts',
    '.m4v',
    '.iso',
    '.rmvb',
    '.strm',
  ],
  exclude_no_image_actor: false,
  enable_ai: '',
  ai_prompt: '',
  force_delete_source_path: false,
  enable_cron: false,
  cron_expression: '',
  cron_description: '',
  enable_fanart_tv: false,
  max_threads: SCRAPE_THREAD_LIMITS.remoteMax,
})

const minVideoSizeBaseline = reactive<LosslessMiBBaseline>(createLosslessMiBBaseline(0))
const minVideoSizeExactHint = computed(() => formatExactBytesHint(minVideoSizeBaseline))

const formDirty = useSettingsDirty(form, {
  normalize: (value) => ({
    source_type: value.source_type,
    account_id: Number(value.account_id) || 0,
    media_type: value.media_type,
    source_path: value.source_path,
    source_path_id: value.source_path_id,
    dest_path: value.dest_path,
    dest_path_id: value.dest_path_id,
    scrape_type: value.scrape_type,
    rename_type: value.rename_type,
    enable_category: value.enable_category,
    folder_name_template: value.folder_name_template,
    file_name_template: value.file_name_template,
    delete_keyword: [...value.delete_keyword],
    min_video_size_mib: value.min_video_size_mib,
    video_ext_list: [...value.video_ext_list],
    exclude_no_image_actor: value.exclude_no_image_actor,
    enable_ai: value.enable_ai,
    ai_prompt: value.ai_prompt,
    force_delete_source_path: value.force_delete_source_path,
    enable_cron: Boolean(value.enable_cron),
    cron_expression: value.cron_expression.trim(),
    enable_fanart_tv: value.enable_fanart_tv,
    max_threads: Math.trunc(Number(value.max_threads)),
  }),
})
const isDirty = computed(
  () =>
    formDirty.isDirty.value ||
    (formDirty.hasSnapshot.value &&
      minVideoSizeBaseline.edited &&
      resolveLosslessBytes(minVideoSizeBaseline, form.min_video_size_mib) !==
        minVideoSizeBaseline.rawBytes),
)

const focusFirstInvalidField = async () => {
  await nextTick()
  const root = formRef.value?.$el as HTMLElement | undefined
  if (!root) return
  const target = root.querySelector<HTMLElement>(
    '.el-form-item.is-error input:not([disabled]):not([type="hidden"]), .el-form-item.is-error textarea:not([disabled]), .el-form-item.is-error [tabindex]:not([tabindex="-1"]), .el-form-item.is-error button:not([disabled])',
  )
  target?.focus?.()
}

const formRules: FormRules = {
  source_type: [{ required: true, message: '请选择来源类型', trigger: 'change' }],
  account_id: [{ required: true, message: '请选择网盘账号', trigger: 'change' }],
  media_type: [{ required: true, message: '请选择媒体类型', trigger: 'change' }],
  source_path: [
    { required: true, message: '请选择来源目录', trigger: 'blur' },
    { min: 1, max: 500, message: '长度在 1 到 500 个字符', trigger: 'blur' },
  ],
  dest_path: [
    { required: true, message: '请选择目标目录', trigger: 'blur' },
    { min: 1, max: 500, message: '长度在 1 到 500 个字符', trigger: 'blur' },
  ],
  scrape_type: [{ required: true, message: '请选择操作方式', trigger: 'change' }],
  rename_type: [
    {
      required: true,
      message: '请选择整理方式',
      trigger: 'change',
    },
  ],
  min_video_size_mib: [
    {
      validator: (_rule, value: unknown, callback) => {
        if (
          typeof value !== 'number' ||
          resolveLosslessBytes(minVideoSizeBaseline, value) === null
        ) {
          callback(new Error('最小视频文件大小必须是大于等于 0 的有效数字'))
          return
        }
        callback()
      },
      trigger: ['blur', 'change'],
    },
  ],
  video_ext_list: [
    { type: 'array', required: true, message: '请至少添加一个视频文件扩展名', trigger: 'change' },
  ],
}

const accounts = ref<CloudAccount[]>([])
const accountsLoading = ref(false)

const selectedCronPreset = ref('')
const cronRequestGate = useActiveRequestGate()
const accountsRequestGate = useActiveRequestGate()
const directoryRequestGate = useActiveRequestGate()

const showDirDialog = ref(false)
const tempSelectedDir = ref<DirInfo | null>(null)
const isSelectSource = ref(true)
const selectedSourceType = ref('')
const selectedAccountId = ref(0)

const reportError = createErrorReporter(scrapePathErrorOptions.publicMessages, {
  isActive: () => directoryRequestGate.isActive(),
})

const goBack = () => {
  void navigateBackOrReplace(router, { name: 'scrape-paths' })
}

const returnToScrapePathList = () => {
  if (!directoryRequestGate.isActive()) return
  void router.replace({ name: 'scrape-paths' })
}

const handleAccountChange = () => {
  form.source_path = ''
  form.source_path_id = ''
  form.dest_path = ''
  form.dest_path_id = ''
  showDirDialog.value = false
  tempSelectedDir.value = null
  selectedSourceType.value = ''
  selectedAccountId.value = 0
}

const handleSourceTypeChange = () => {
  form.account_id = ''
  handleAccountChange()
  if (form.source_type !== 'local' && ['soft_symlink', 'hard_symlink'].includes(form.rename_type)) {
    form.rename_type = ''
  }
  if (form.source_type !== 'local') {
    form.max_threads = Math.min(
      Number(form.max_threads) || SCRAPE_THREAD_LIMITS.remoteMax,
      SCRAPE_THREAD_LIMITS.remoteMax,
    )
    void loadAccounts()
  } else {
    accountsRequestGate.invalidate()
    accounts.value = []
    accountsLoading.value = false
  }
}

const loadAccounts = async () => {
  if (!accountsRequestGate.isActive()) return
  const requestId = accountsRequestGate.next()
  const sourceType = form.source_type
  try {
    accountsLoading.value = true
    const loadedAccounts = await listAccounts(http, sourceType)
    if (!accountsRequestGate.isCurrent(requestId)) return
    accounts.value = loadedAccounts
  } catch (error) {
    if (!accountsRequestGate.isCurrent(requestId)) return
    notifyHttpError(error, '加载账号列表失败：', {
      publicMessages: accountPublicMessages,
      fallbackMessage: '加载账号列表失败',
    })
    accounts.value = []
  } finally {
    if (accountsRequestGate.isCurrent(requestId)) {
      accountsLoading.value = false
    }
  }
}

const loadDirectoryData = async (id: number) => {
  if (!directoryRequestGate.isActive() || loading.value) return
  const requestId = directoryRequestGate.next()
  formDirty.reset()
  try {
    loading.value = true
    directoryLoaded.value = false
    directoryLoadError.value = ''
    const directory = await fetchScrapePath(http, id)
    if (!directoryRequestGate.isCurrent(requestId)) return
    if (!directory || directory.id !== id) throw new Error('刮削目录响应不完整')
    form.id = directory.id || 0
    form.source_type = directory.source_type
    form.account_id = directory.account_id || ''
    form.media_type = directory.media_type
    form.source_path = directory.source_path
    form.source_path_id = directory.source_path_id
    form.dest_path = directory.dest_path
    form.dest_path_id = directory.dest_path_id
    form.scrape_type = directory.scrape_type
    form.rename_type = directory.rename_type === 'same' ? '' : directory.rename_type
    form.enable_category = directory.enable_category
    form.folder_name_template = directory.folder_name_template
    form.file_name_template = directory.file_name_template
    form.delete_keyword = [...directory.delete_keyword]
    Object.assign(
      minVideoSizeBaseline,
      createLosslessMiBBaseline(directory.min_video_size_bytes || 0),
    )
    form.min_video_size_mib = minVideoSizeBaseline.displayMiB
    form.video_ext_list = directory.video_ext_list || []
    form.exclude_no_image_actor = directory.exclude_no_image_actor || false
    form.enable_ai =
      directory.enable_ai === 'off' ||
      directory.enable_ai === 'assist' ||
      directory.enable_ai === 'enforce'
        ? directory.enable_ai
        : ''
    form.ai_prompt = directory.ai_prompt || ''
    form.force_delete_source_path = directory.force_delete_source_path || false
    form.enable_cron = directory.enable_cron || false
    form.cron_expression = directory.cron_expression || ''
    form.cron_description = directory.cron_description || ''
    form.enable_fanart_tv = directory.enable_fanart_tv || false
    form.max_threads = parseInt(directory.max_threads + '') || SCRAPE_THREAD_LIMITS.remoteMax
    directoryLoaded.value = true
    formDirty.markSaved()
  } catch (error) {
    if (!directoryRequestGate.isCurrent(requestId)) return
    formDirty.reset()
    const failure = parseHttpError(error, {
      ...scrapePathErrorOptions,
      fallbackMessage: '加载刮削目录失败',
    })
    if (failure.shouldNotify) {
      directoryLoadError.value = failure.message
      console.error('加载刮削目录失败', failure.diagnostics)
    }
  } finally {
    if (directoryRequestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

const openDirSelector = (isSource: boolean = false) => {
  showDirDialog.value = true
  tempSelectedDir.value = null
  selectedSourceType.value = form.source_type
  selectedAccountId.value = Number(form.account_id) || 0
  isSelectSource.value = isSource
}

const confirmSelectDir = () => {
  if (!showDirDialog.value || !tempSelectedDir.value) return
  if (isSelectSource.value) {
    form.source_path = tempSelectedDir.value.path
    form.source_path_id = tempSelectedDir.value.id
  } else {
    form.dest_path = tempSelectedDir.value.path
    form.dest_path_id = tempSelectedDir.value.id
  }

  showDirDialog.value = false
}

// 验证并解析 Cron 表达式
const validateCronExpression = async () => {
  if (!cronRequestGate.isActive()) return
  const expression = form.cron_expression?.trim() || ''
  if (!expression) {
    cronRequestGate.invalidate()
    form.cron_description = ''
    return
  }

  const requestId = cronRequestGate.next()
  try {
    const data = await validateScrapePathCron(http, expression)
    if (!cronRequestGate.isCurrent(requestId)) return
    form.cron_description = data.description || '有效表达式'
  } catch (error) {
    if (!cronRequestGate.isCurrent(requestId)) return
    const failure = parseHttpError(error, {
      ...scrapePathErrorOptions,
      fallbackMessage: 'Cron 表达式验证失败',
    })
    if (!failure.shouldNotify) return
    console.error('验证 Cron 表达式失败：', failure.diagnostics)
    if (failure.kind === 'application') {
      form.cron_description = '无效表达式'
      ElMessage.warning(failure.message)
    } else {
      ElMessage.error(failure.message)
    }
  }
}

// 应用预设的 Cron 表达式（快速选择）
const applyCronPreset = () => {
  if (!selectedCronPreset.value) {
    return
  }

  form.cron_expression = selectedCronPreset.value
  selectedCronPreset.value = ''
  validateCronExpression()
}

const saveIdempotencyKey = ref(createDirectoryOperationIdempotencyKey())
const rotateSaveIdempotencyKey = () => {
  saveIdempotencyKey.value = createDirectoryOperationIdempotencyKey()
}

watch(
  [form, () => minVideoSizeBaseline.edited],
  () => {
    rotateSaveIdempotencyKey()
  },
  { deep: true, flush: 'sync' },
)

const handleSubmit = async () => {
  if (
    !directoryRequestGate.isActive() ||
    loading.value ||
    (isEditMode.value && !directoryLoaded.value)
  )
    return
  if (!formRef.value) return
  // 表单校验失败由字段自身展示，避免把校验对象作为请求错误处理。
  if (!(await formRef.value.validate().catch(() => false))) {
    void focusFirstInvalidField()
    return
  }
  if (!directoryRequestGate.isActive()) return
  if (form.scrape_type !== 'only_scrape' && form.dest_path_id === '') {
    ElMessage.error('请先选择目标路径，并确认重命名模板已填写')
    return
  }
  const renameType = form.scrape_type === 'only_scrape' ? 'same' : form.rename_type

  try {
    loading.value = true

    const result = await saveScrapePath(
      http,
      {
        id: isEditMode.value ? form.id : 0,
        ...(isEditMode.value
          ? {}
          : {
              source_type: form.source_type,
              account_id: form.source_type !== 'local' ? Number(form.account_id) || 0 : 0,
              media_type: form.media_type,
            }),
        source_path: form.source_path,
        source_path_id: form.source_path_id,
        dest_path: form.dest_path,
        dest_path_id: form.dest_path_id,
        scrape_type: form.scrape_type,
        rename_type: renameType,
        enable_category: form.enable_category,
        folder_name_template: form.folder_name_template,
        file_name_template: form.file_name_template,
        delete_keyword: form.delete_keyword,
        min_video_size_bytes:
          resolveLosslessBytes(minVideoSizeBaseline, form.min_video_size_mib) ?? 0,
        video_ext_list: form.video_ext_list,
        exclude_no_image_actor: form.exclude_no_image_actor,
        enable_ai: form.enable_ai,
        ai_prompt: form.ai_prompt,
        force_delete_source_path: form.force_delete_source_path,
        enable_cron: form.enable_cron,
        cron_expression: form.cron_expression || '',
        cron_description: form.cron_description || '',
        enable_fanart_tv: form.enable_fanart_tv,
        max_threads: Math.trunc(Number(form.max_threads)),
      },
      saveIdempotencyKey.value,
    )
    rotateSaveIdempotencyKey()
    if (!directoryRequestGate.isActive()) return
    formDirty.markSaved()

    if (result.submitted) ElMessage.success('已保存')
    else
      showOperationResult(result, isEditMode.value ? '编辑刮削目录成功' : '添加刮削目录成功', {
        includeFallbackWithWarnings: false,
      })
    returnToScrapePathList()
  } catch (error) {
    if (shouldRotateDirectoryOperationIdempotencyKey(parseHttpError(error))) {
      rotateSaveIdempotencyKey()
    }
    if (!directoryRequestGate.isActive()) return
    reportError(error, isEditMode.value ? '编辑刮削目录失败' : '添加刮削目录失败')
  } finally {
    if (directoryRequestGate.isActive()) {
      loading.value = false
    }
  }
}

const handleMediaTypeChange = () => {
  const newType = form.media_type
  if (newType === 'other') {
    form.scrape_type = 'only_rename'
    form.folder_name_template = '{actors}/{num}'
    form.file_name_template = '{num}'
  } else if (
    newType === 'movie' &&
    (form.file_name_template.includes('{num}') ||
      form.file_name_template.includes('{season_episode}'))
  ) {
    form.folder_name_template = '{title} ({year})'
    form.file_name_template = '{title} ({year})'
  } else if (newType === 'tvshow' && !form.file_name_template.includes('{season_episode}')) {
    form.folder_name_template = '{title} ({year})'
    form.file_name_template = '{title} - {season_episode} - 第 {episode_number} 集'
  }
}

watch(
  () => form.scrape_type,
  (newType) => {
    if (newType === 'only_scrape') {
      form.enable_category = false
    }
  },
)

watch(
  () => form.cron_expression,
  (newVal, oldVal) => {
    if (newVal !== oldVal) {
      cronRequestGate.invalidate()
      if (!newVal.trim()) {
        form.cron_description = ''
      }
    }
  },
  { flush: 'sync' },
)

watch(
  () => form.enable_cron,
  (enabled) => {
    if (!enabled) {
      cronRequestGate.invalidate()
    }
  },
)

onMounted(async () => {
  const id = route.params.id as string
  if (id) {
    isEditMode.value = true
    await loadDirectoryData(Number(id))
  } else {
    await loadAccounts()
    if (directoryRequestGate.isActive()) {
      formDirty.markSaved()
    }
  }
})
</script>

<style scoped>
.scrape-path-form-page {
  width: 100%;
}

.dirty-dot {
  color: var(--qms-status-waiting);
  font-size: 10px;
  line-height: 1;
}

.selected-path-inline {
  margin-top: 8px;
  padding: 8px 12px;
  background: var(--qms-bg-grouped);
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-control);
  font-size: var(--qms-font-size-micro, 12px);
  overflow-wrap: anywhere;
}

.path-label {
  color: var(--qms-text-secondary);
  font-weight: 500;
}

.path-url {
  color: var(--qms-text-primary);
  background: var(--qms-bg-surface);
  padding: 2px 6px;
  border-radius: var(--qms-radius-xs, 4px);
  border: 1px solid var(--qms-border-subtle);
  font-family: var(--qms-font-mono);
  word-break: break-word;
}

.meta-ext-input {
  width: 100%;
}
</style>
