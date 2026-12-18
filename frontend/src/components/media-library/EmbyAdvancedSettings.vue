<script setup lang="ts">
import { computed, reactive, ref, shallowRef } from 'vue'
import { Check, Delete, Edit, Plus } from '@element-plus/icons-vue'
import type {
  CustomAssetItem,
  CustomAssetKind,
  CustomAssetType,
  EmbyProxyOptions,
} from '@/api/mediaLibrary'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import { EMBY_ADVANCED_LIMITS } from '@/constants/validation'
import {
  EMBY_CACHE_EXPIRED_PRESETS,
  EMBY_DOWNLOAD_STRATEGY_OPTIONS,
  EMBY_PROXY_ERROR_STRATEGY_OPTIONS,
  MAX_CUSTOM_ASSET_COUNT,
  MAX_CUSTOM_ASSET_NAME_LENGTH,
  validateCustomAssetItem,
  validateCustomAssets,
} from './embyAdvancedOptions'

const props = withDefaults(
  defineProps<{
    proxyOptions: EmbyProxyOptions
    customAssets: CustomAssetItem[]
    disabled?: boolean
    proxyOptionsError?: string
    customAssetsError?: string
  }>(),
  {
    disabled: false,
    proxyOptionsError: '',
    customAssetsError: '',
  },
)

const emit = defineEmits<{
  'update:proxyOptions': [value: EmbyProxyOptions]
  'update:customAssets': [value: CustomAssetItem[]]
  'clear-errors': []
}>()

const expandedPanels = ref<string[]>([])
const editorOpen = shallowRef(false)
const editingIndex = shallowRef<number | null>(null)
const editorError = shallowRef('')

const assetDraft = reactive<CustomAssetItem>({
  name: '',
  kind: 'inline',
  asset_type: 'js',
  content: '',
  enabled: true,
})

const expand = () => {
  if (!expandedPanels.value.includes('advanced')) {
    expandedPanels.value = ['advanced']
  }
}

defineExpose({ expand })

const updateProxyOption = <K extends keyof EmbyProxyOptions>(
  key: K,
  value: EmbyProxyOptions[K],
) => {
  emit('clear-errors')
  emit('update:proxyOptions', {
    ...props.proxyOptions,
    [key]: value,
  })
}

const handleImagesQualityChange = (value: number | null | undefined) => {
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    return
  }
  updateProxyOption('images_quality', Math.round(value))
}

const resetDraft = () => {
  assetDraft.name = ''
  assetDraft.kind = 'inline'
  assetDraft.asset_type = 'js'
  assetDraft.content = ''
  assetDraft.enabled = true
  editorError.value = ''
}

const openAddEditor = () => {
  if (props.disabled || props.customAssets.length >= MAX_CUSTOM_ASSET_COUNT) return
  editingIndex.value = null
  resetDraft()
  editorOpen.value = true
}

const openEditEditor = (index: number) => {
  if (props.disabled) return
  const target = props.customAssets[index]
  if (!target) return
  editingIndex.value = index
  assetDraft.name = target.name
  assetDraft.kind = target.kind
  assetDraft.asset_type = target.asset_type
  assetDraft.content = target.content
  assetDraft.enabled = target.enabled
  editorError.value = ''
  editorOpen.value = true
}

const closeEditor = () => {
  editorOpen.value = false
  editingIndex.value = null
  resetDraft()
}

const saveAssetDraft = () => {
  if (props.disabled) return
  const candidate: CustomAssetItem = {
    name: assetDraft.name.trim(),
    kind: assetDraft.kind as CustomAssetKind,
    asset_type: assetDraft.asset_type as CustomAssetType,
    content: assetDraft.kind === 'url' ? assetDraft.content.trim() : assetDraft.content,
    enabled: assetDraft.enabled,
  }
  const itemError = validateCustomAssetItem(candidate)
  if (itemError) {
    editorError.value = itemError
    return
  }

  const nextAssets = props.customAssets.map((item) => ({ ...item }))
  if (editingIndex.value === null) {
    nextAssets.push(candidate)
  } else {
    nextAssets.splice(editingIndex.value, 1, candidate)
  }

  const listError = validateCustomAssets(nextAssets)
  if (listError) {
    editorError.value = listError
    return
  }

  emit('clear-errors')
  emit('update:customAssets', nextAssets)
  closeEditor()
}

const handleEditorEnter = (event: Event) => {
  const keyboardEvent = event as KeyboardEvent
  if (keyboardEvent.isComposing || keyboardEvent.keyCode === 229) return
  keyboardEvent.preventDefault()
  saveAssetDraft()
}

const toggleAssetEnabled = (index: number, enabled: boolean) => {
  if (props.disabled) return
  const nextAssets = props.customAssets.map((item, currentIndex) =>
    currentIndex === index ? { ...item, enabled } : { ...item },
  )
  emit('clear-errors')
  emit('update:customAssets', nextAssets)
}

const removeAsset = (index: number) => {
  if (props.disabled) return
  const nextAssets = props.customAssets
    .filter((_, currentIndex) => currentIndex !== index)
    .map((item) => ({ ...item }))
  if (editingIndex.value === index) {
    closeEditor()
  } else if (editingIndex.value !== null && editingIndex.value > index) {
    editingIndex.value -= 1
  }
  emit('clear-errors')
  emit('update:customAssets', nextAssets)
}

const summarizeContent = (item: CustomAssetItem): string => {
  const singleLine = item.content.trim().replace(/\s+/g, ' ')
  return singleLine.length > 96 ? `${singleLine.slice(0, 96)}…` : singleLine
}

const canAddAsset = computed(
  () => !props.disabled && props.customAssets.length < MAX_CUSTOM_ASSET_COUNT,
)
</script>

<template>
  <div class="emby-advanced-wrapper">
    <el-collapse v-model="expandedPanels" class="emby-advanced-collapse">
      <el-collapse-item name="advanced">
        <template #title>
          <div class="emby-advanced-title">
            <span class="emby-advanced-title__main">高级设置</span>
            <span class="emby-advanced-title__sub">
              代理转发运行参数与自定义 JS / CSS，保存后即时生效（免重启）
            </span>
          </div>
        </template>

        <div class="emby-advanced-body">
          <p class="emby-advanced-note">
            以下配置保存后会立即热生效，无需重启服务，并会随数据库自动备份与恢复
          </p>

          <p v-if="proxyOptionsError" role="alert" class="advanced-inline-error">
            {{ proxyOptionsError }}
          </p>

          <div class="advanced-subgroup">
            <h3 class="advanced-subgroup__title">代理运行参数</h3>

            <SettingRow
              label="忽略上游 HTTPS 证书校验"
              description="当 Emby 使用自签名或内网 HTTPS 证书时可开启"
            >
              <el-switch
                :model-value="proxyOptions.insecure_skip_verify"
                :disabled="disabled"
                aria-label="忽略上游 HTTPS 证书校验"
                @update:model-value="updateProxyOption('insecure_skip_verify', Boolean($event))"
              />
            </SettingRow>

            <SettingRow
              label="下载请求策略"
              description="控制客户端发起文件下载时的处理方式，默认使用直链重定向（会校验 Emby 用户下载权限，本地或代理资源回源下载）"
            >
              <el-radio-group
                :model-value="proxyOptions.download_strategy"
                :disabled="disabled"
                aria-label="下载请求策略"
                @update:model-value="
                  updateProxyOption(
                    'download_strategy',
                    $event as EmbyProxyOptions['download_strategy'],
                  )
                "
              >
                <el-radio-button
                  v-for="option in EMBY_DOWNLOAD_STRATEGY_OPTIONS"
                  :key="option.value"
                  :value="option.value"
                >
                  {{ option.label }}
                </el-radio-button>
              </el-radio-group>
            </SettingRow>

            <SettingRow
              label="直链异常兜底策略"
              description="获取直链或重定向失败时的处理方式，默认回源 Emby 播放"
            >
              <el-radio-group
                :model-value="proxyOptions.proxy_error_strategy"
                :disabled="disabled"
                aria-label="直链异常兜底策略"
                @update:model-value="
                  updateProxyOption(
                    'proxy_error_strategy',
                    $event as EmbyProxyOptions['proxy_error_strategy'],
                  )
                "
              >
                <el-radio-button
                  v-for="option in EMBY_PROXY_ERROR_STRATEGY_OPTIONS"
                  :key="option.value"
                  :value="option.value"
                >
                  {{ option.label }}
                </el-radio-button>
              </el-radio-group>
            </SettingRow>

            <SettingRow
              label="返回原图"
              description="开启后跳过图片质量压缩，直接返回 Emby 原始海报与剧照"
            >
              <el-switch
                :model-value="proxyOptions.images_original"
                :disabled="disabled"
                aria-label="返回原图"
                @update:model-value="updateProxyOption('images_original', Boolean($event))"
              />
            </SettingRow>

            <SettingRow
              label="图片压缩质量"
              description="未开启返回原图时生效，范围 1 到 100，默认 100"
              :class="{ 'is-disabled': proxyOptions.images_original }"
            >
              <div class="setting-number-control">
                <el-input-number
                  :model-value="proxyOptions.images_quality"
                  :min="EMBY_ADVANCED_LIMITS.imagesQuality.min"
                  :max="EMBY_ADVANCED_LIMITS.imagesQuality.max"
                  :step="5"
                  :precision="0"
                  :disabled="disabled || proxyOptions.images_original"
                  aria-label="图片压缩质量"
                  controls-position="right"
                  class="setting-number-input qms-tabular"
                  @update:model-value="handleImagesQualityChange"
                />
                <span class="field-unit">%</span>
              </div>
            </SettingRow>

            <SettingRow
              label="重排随机推荐条目"
              description="对 Emby 随机推荐接口返回结果重新排序，提升推荐多样性"
            >
              <el-switch
                :model-value="proxyOptions.resort_random_items"
                :disabled="disabled"
                aria-label="重排随机推荐条目"
                @update:model-value="updateProxyOption('resort_random_items', Boolean($event))"
              />
            </SettingRow>

            <SettingRow
              label="启用接口响应缓存"
              description="开启后缓存部分 Emby 元数据接口响应以降低回源压力，默认关闭"
            >
              <el-switch
                :model-value="proxyOptions.cache_enable"
                :disabled="disabled"
                aria-label="启用接口响应缓存"
                @update:model-value="updateProxyOption('cache_enable', Boolean($event))"
              />
            </SettingRow>

            <SettingRow
              layout="stacked"
              label="缓存有效时长"
              description="缓存保留时长，支持正整数加 s / m / h / d 单位（最长 365 天），如 12h、24h、1d、7d"
              :class="{ 'is-disabled': !proxyOptions.cache_enable }"
            >
              <div class="cache-expired-control">
                <el-input
                  :model-value="proxyOptions.cache_expired"
                  :disabled="disabled || !proxyOptions.cache_enable"
                  spellcheck="false"
                  autocomplete="off"
                  autocapitalize="off"
                  aria-label="缓存有效时长"
                  placeholder="例如：12h、1d、7d"
                  class="setting-short-input qms-mono"
                  @update:model-value="updateProxyOption('cache_expired', String($event))"
                />
                <div class="cache-preset-list">
                  <el-button
                    v-for="preset in EMBY_CACHE_EXPIRED_PRESETS"
                    :key="preset"
                    size="small"
                    class="qms-tabular"
                    :type="proxyOptions.cache_expired.trim() === preset ? 'primary' : 'default'"
                    plain
                    :disabled="disabled || !proxyOptions.cache_enable"
                    @click="updateProxyOption('cache_expired', preset)"
                  >
                    {{ preset }}
                  </el-button>
                </div>
              </div>
            </SettingRow>
          </div>

          <div class="advanced-subgroup">
            <div class="assets-header">
              <div>
                <h3 class="advanced-subgroup__title">自定义脚本与样式（JS / CSS）</h3>
                <p class="assets-desc">
                  向 Emby
                  网页端注入自定义脚本或样式，支持内联代码与外部链接；保存后即时生效，并随数据库自动备份
                </p>
              </div>
              <el-button
                size="small"
                type="primary"
                plain
                :icon="Plus"
                :disabled="!canAddAsset"
                @click="openAddEditor"
              >
                添加自定义资源
              </el-button>
            </div>

            <p v-if="customAssetsError" role="alert" class="advanced-inline-error">
              {{ customAssetsError }}
            </p>

            <div
              v-if="editorOpen"
              role="group"
              :aria-label="editingIndex === null ? '新增自定义资源' : '编辑自定义资源'"
              class="asset-editor"
              @keydown.esc.stop="closeEditor"
            >
              <div class="asset-editor__title">
                {{ editingIndex === null ? '新增自定义资源' : '编辑自定义资源' }}
              </div>

              <div class="asset-editor__grid">
                <div class="asset-field">
                  <label class="asset-field__label" for="emby-asset-name">名称</label>
                  <el-input
                    id="emby-asset-name"
                    v-model="assetDraft.name"
                    :maxlength="MAX_CUSTOM_ASSET_NAME_LENGTH"
                    :disabled="disabled"
                    aria-label="自定义资源名称"
                    placeholder="例如：首页海报美化样式"
                    @input="editorError = ''"
                    @keydown.enter="handleEditorEnter"
                  />
                </div>

                <div class="asset-field-row">
                  <div class="asset-field">
                    <span class="asset-field__label">资源格式</span>
                    <el-radio-group
                      v-model="assetDraft.asset_type"
                      :disabled="disabled"
                      aria-label="自定义资源格式"
                      @change="editorError = ''"
                    >
                      <el-radio-button value="js">JS</el-radio-button>
                      <el-radio-button value="css">CSS</el-radio-button>
                    </el-radio-group>
                  </div>

                  <div class="asset-field">
                    <span class="asset-field__label">加载方式</span>
                    <el-radio-group
                      v-model="assetDraft.kind"
                      :disabled="disabled"
                      aria-label="自定义资源加载方式"
                      @change="editorError = ''"
                    >
                      <el-radio-button value="inline">内联代码</el-radio-button>
                      <el-radio-button value="url">外部链接</el-radio-button>
                    </el-radio-group>
                  </div>

                  <div class="asset-field asset-field--switch">
                    <span class="asset-field__label">启用</span>
                    <el-switch
                      v-model="assetDraft.enabled"
                      :disabled="disabled"
                      aria-label="启用此自定义资源"
                    />
                  </div>
                </div>

                <div class="asset-field">
                  <label class="asset-field__label" for="emby-asset-content">
                    {{ assetDraft.kind === 'url' ? '外部资源链接' : '内联代码内容' }}
                  </label>
                  <el-input
                    v-if="assetDraft.kind === 'url'"
                    id="emby-asset-content"
                    v-model="assetDraft.content"
                    inputmode="url"
                    spellcheck="false"
                    autocomplete="off"
                    autocapitalize="off"
                    :disabled="disabled"
                    aria-label="自定义资源内容"
                    placeholder="例如：https://cdn.example.com/emby-theme.css"
                    class="qms-mono"
                    @input="editorError = ''"
                    @keydown.enter="handleEditorEnter"
                  />
                  <el-input
                    v-else
                    id="emby-asset-content"
                    v-model="assetDraft.content"
                    type="textarea"
                    :rows="4"
                    spellcheck="false"
                    autocomplete="off"
                    autocapitalize="off"
                    :disabled="disabled"
                    aria-label="自定义资源内容"
                    :placeholder="
                      assetDraft.asset_type === 'css' ? 'CSS 样式代码' : 'JavaScript 代码'
                    "
                    class="qms-mono"
                    @input="editorError = ''"
                  />
                </div>
              </div>

              <p v-if="editorError" role="alert" class="advanced-inline-error">
                {{ editorError }}
              </p>

              <div class="asset-editor__actions">
                <el-button size="small" :disabled="disabled" @click="closeEditor">取消</el-button>
                <el-button
                  size="small"
                  type="primary"
                  :icon="Check"
                  :disabled="disabled"
                  @click="saveAssetDraft"
                >
                  {{ editingIndex === null ? '添加条目' : '更新条目' }}
                </el-button>
              </div>
            </div>

            <div v-if="customAssets.length > 0" class="asset-list qms-grouped-list">
              <div
                v-for="(item, index) in customAssets"
                :key="`${item.name}-${item.asset_type}-${item.kind}-${index}`"
                class="asset-row"
              >
                <div class="asset-row__main">
                  <div class="asset-row__head">
                    <span class="asset-row__name">{{ item.name }}</span>
                    <el-tag
                      size="small"
                      effect="light"
                      :type="item.asset_type === 'js' ? 'info' : 'primary'"
                    >
                      {{ item.asset_type.toUpperCase() }}
                    </el-tag>
                    <el-tag size="small" effect="plain" type="info">
                      {{ item.kind === 'url' ? '外部链接' : '内联代码' }}
                    </el-tag>
                  </div>
                  <div class="asset-row__preview qms-mono">{{ summarizeContent(item) }}</div>
                </div>

                <div class="asset-row__controls">
                  <el-switch
                    :model-value="item.enabled"
                    :disabled="disabled"
                    :aria-label="`启用 ${item.name}`"
                    @update:model-value="toggleAssetEnabled(index, Boolean($event))"
                  />
                  <el-button
                    size="small"
                    :icon="Edit"
                    :disabled="disabled"
                    @click="openEditEditor(index)"
                  >
                    编辑
                  </el-button>
                  <InlineConfirmPopover
                    :title="`删除“${item.name}”？`"
                    description="删除后需点击“保存设置”才会同步到服务器"
                    confirm-text="删除"
                    confirm-type="danger"
                    placement="top-end"
                    :disabled="disabled"
                    @confirm="removeAsset(index)"
                  >
                    <template #reference>
                      <el-button
                        size="small"
                        type="danger"
                        plain
                        :icon="Delete"
                        :disabled="disabled"
                      >
                        删除
                      </el-button>
                    </template>
                  </InlineConfirmPopover>
                </div>
              </div>
            </div>

            <div v-else class="assets-empty">
              <span>暂未添加自定义脚本或样式</span>
              <el-button
                size="small"
                type="primary"
                link
                :icon="Plus"
                :disabled="!canAddAsset"
                @click="openAddEditor"
              >
                添加自定义资源
              </el-button>
            </div>
          </div>
        </div>
      </el-collapse-item>
    </el-collapse>
  </div>
</template>

<style scoped>
.emby-advanced-wrapper {
  border-top: 1px solid var(--qms-hairline);
}

.emby-advanced-collapse {
  border: none;
}

.emby-advanced-collapse :deep(.el-collapse-item__header) {
  height: auto;
  min-height: 56px;
  padding: 12px 20px;
  line-height: 1.45;
  background: transparent;
  border-bottom: none;
  color: var(--qms-text-primary);
}

.emby-advanced-collapse :deep(.el-collapse-item__wrap) {
  border-bottom: none;
  background: transparent;
}

.emby-advanced-collapse :deep(.el-collapse-item__content) {
  padding: 0;
}

.emby-advanced-title {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 12px;
  min-width: 0;
  padding-right: 12px;
}

.emby-advanced-title__main {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.emby-advanced-title__sub {
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 400;
  color: var(--qms-text-secondary);
}

.emby-advanced-body {
  border-top: 1px solid var(--qms-hairline);
  padding-bottom: 8px;
}

.emby-advanced-note {
  margin: 0;
  padding: 12px 20px 8px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  line-height: 1.55;
}

.advanced-subgroup {
  padding-top: 4px;
}

.advanced-subgroup + .advanced-subgroup {
  margin-top: 8px;
  border-top: 1px solid var(--qms-hairline);
  padding: 16px 20px 12px;
}

.advanced-subgroup__title {
  margin: 0;
  padding: 8px 20px 4px;
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.advanced-subgroup + .advanced-subgroup .advanced-subgroup__title {
  padding: 0;
}

.cache-expired-control {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.cache-expired-input {
  width: 180px;
}

.cache-preset-list {
  display: inline-flex;
  flex-wrap: wrap;
  gap: 6px;
}

.cache-preset-list :deep(.el-button + .el-button) {
  margin-left: 0;
}

.assets-header {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px 16px;
  margin-bottom: 12px;
}

.assets-desc {
  margin: 4px 0 0;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  line-height: 1.55;
}

.advanced-inline-error {
  margin: 8px 20px;
  padding: 8px 12px;
  border-radius: var(--qms-radius-control);
  background: var(--qms-danger-soft);
  color: var(--qms-danger);
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.5;
}

.advanced-subgroup + .advanced-subgroup .advanced-inline-error {
  margin: 8px 0;
}

.asset-editor {
  padding: 14px 16px;
  margin-bottom: 12px;
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-grouped);
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.asset-editor__title {
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.asset-editor__grid {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.asset-field-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px 20px;
}

.asset-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.asset-field--switch {
  align-items: flex-start;
}

.asset-field__label {
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  color: var(--qms-text-secondary);
}

.asset-editor__actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.asset-editor__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.asset-list {
  display: flex;
  flex-direction: column;
  overflow: visible;
}

.cache-preset-list :deep(.el-button--small),
.assets-header :deep(.el-button--small),
.asset-editor__actions :deep(.el-button--small),
.asset-row__controls :deep(.el-button--small) {
  min-height: 32px;
}

.asset-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px 14px;
  padding: 12px 14px;
}

.asset-row + .asset-row {
  border-top: 1px solid var(--qms-hairline);
}

.asset-row__main {
  flex: 1 1 240px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.asset-row__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.asset-row__name {
  font-size: var(--qms-font-size-sub, 13.5px);
  font-weight: 600;
  color: var(--qms-text-primary);
  overflow-wrap: anywhere;
}

.asset-row__preview {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.asset-row__controls {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.asset-row__controls :deep(.el-button + .el-button) {
  margin-left: 0;
}

.assets-empty {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  margin: 0;
  padding: 12px 14px;
  border-radius: var(--qms-radius-inner);
  border: 1px dashed var(--qms-border-subtle);
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  line-height: 1.5;
}

@media (max-width: 768px) {
  .cache-preset-list :deep(.el-button--small),
  .assets-header :deep(.el-button--small),
  .asset-editor__actions :deep(.el-button--small),
  .asset-row__controls :deep(.el-button--small) {
    min-height: 44px;
  }
  .emby-advanced-collapse :deep(.el-collapse-item__header) {
    padding: 12px 16px;
  }

  .emby-advanced-note {
    padding: 10px 16px 6px;
  }

  .advanced-subgroup__title {
    padding: 8px 16px 4px;
  }

  .advanced-subgroup + .advanced-subgroup {
    padding: 14px 16px 10px;
  }

  .cache-expired-input {
    width: 100%;
  }
}
</style>
