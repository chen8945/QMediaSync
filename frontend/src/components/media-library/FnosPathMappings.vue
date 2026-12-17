<script setup lang="ts">
import { ref, toRaw, watch } from 'vue'
import type { FnosPathMapping } from '@/api/fnosProxy'
import type { DirInfo } from '@/types/files'
import DirectorySelector from '@/components/files/DirectorySelector.vue'

const mappings = defineModel<FnosPathMapping[]>({ required: true })
const props = defineProps<{ disabled?: boolean }>()
const rowKeys = new WeakMap<FnosPathMapping, number>()
let nextKey = 0
const rowKey = (row: FnosPathMapping) => {
  const raw = toRaw(row)
  if (!rowKeys.has(raw)) rowKeys.set(raw, ++nextKey)
  return rowKeys.get(raw)!
}
const updateRow = (index: number, change: Partial<FnosPathMapping>) => {
  if (props.disabled) return
  mappings.value = mappings.value.map((row, position) => {
    if (position !== index) return row
    const updated = { ...row, ...change }
    rowKeys.set(updated, rowKey(row))
    return updated
  })
}
const addRow = () => {
  if (!props.disabled) mappings.value = [...mappings.value, { fnos_root: '', local_root: '' }]
}

interface Picker {
  id: number
  row: number
  selected: DirInfo | null
  update: (value: DirInfo | null) => void
  confirm: () => void
  cancel: () => void
}
const dialogVisible = ref(false)
const picker = ref<Picker | null>(null)
let nextPicker = 0
let activePickerId = 0

const closePicker = () => {
  activePickerId = 0
  dialogVisible.value = false
}

const openPicker = (row: FnosPathMapping) => {
  if (props.disabled) return
  const id = ++nextPicker
  activePickerId = id
  const key = rowKey(row)
  picker.value = {
    id,
    row: key,
    selected: null,
    update: (value) => {
      if (activePickerId === id && picker.value?.id === id && !props.disabled) {
        picker.value.selected = value
      }
    },
    confirm: () => {
      if (
        activePickerId !== id ||
        picker.value?.id !== id ||
        props.disabled ||
        !picker.value.selected
      ) {
        return
      }
      const index = mappings.value.findIndex((mapping) => rowKey(mapping) === key)
      if (index >= 0) updateRow(index, { local_root: picker.value.selected.path })
      closePicker()
    },
    cancel: () => {
      if (activePickerId === id) closePicker()
    },
  }
  dialogVisible.value = true
}

const handleDialogVisibleChange = (visible: boolean) => {
  if (!visible) closePicker()
}

const handleDialogClosed = () => {
  if (!dialogVisible.value && activePickerId === 0) {
    picker.value = null
  }
}

const removeRow = (index: number) => {
  if (props.disabled) return
  if (picker.value?.row === rowKey(mappings.value[index]!)) closePicker()
  mappings.value = mappings.value.filter((_, position) => position !== index)
}
watch(
  () => props.disabled,
  (disabled) => {
    if (disabled) closePicker()
  },
)
const rootRules = [
  { required: true, message: '请输入完整文件夹路径', trigger: 'blur' },
  {
    pattern: /^(?:\/|[A-Za-z]:[/\\]|\\\\)/,
    message: '请输入完整文件夹路径，如 /media/strm',
    trigger: 'blur',
  },
]
</script>

<template>
  <section class="fnos-path-mappings" aria-label="STRM 路径映射">
    <h2 class="card-title">STRM 路径映射（可选）</h2>
    <p class="form-help">
      一般可以先留空。找不到 STRM 文件，且飞牛影视与 QMediaSync 中的文件夹路径不同时，
      再填写两边的对应路径。路径映射只用于找到 STRM 文件，不会移动或修改文件。
    </p>
    <details class="mapping-example">
      <summary>两边路径不同，怎样填写？</summary>
      <p class="form-help">
        同一份文件，飞牛影视看到
        <code class="qms-mono qms-code-example-code">/vol1/media/strm/电影/示例.strm</code>，
        QMediaSync 看到
        <code class="qms-mono qms-code-example-code">/media/strm/电影/示例.strm</code>，
        两栏分别填写 <code class="qms-mono qms-code-example-code">/vol1/media/strm</code> 和
        <code class="qms-mono qms-code-example-code">/media/strm</code>。
        文件夹中的层级和名称应一致。
      </p>
    </details>
    <div
      v-for="(mapping, index) in mappings"
      :key="rowKey(mapping)"
      class="mapping-row"
      role="group"
      :aria-label="`路径映射 ${index + 1}`"
    >
      <div class="mapping-row__header">
        <span class="mapping-row__title qms-tabular">路径映射 {{ index + 1 }}</span>
        <el-button
          type="danger"
          plain
          size="small"
          class="mapping-delete-btn"
          :disabled="disabled"
          @click="removeRow(index)"
        >
          删除此映射
        </el-button>
      </div>
      <el-form-item
        label="飞牛影视中的文件夹"
        :prop="`path_mappings.${index}.fnos_root`"
        :rules="rootRules"
      >
        <el-input
          :model-value="mapping.fnos_root"
          :aria-label="`映射 ${index + 1} 飞牛影视中的 STRM 文件夹`"
          placeholder="如 /vol1/media/strm"
          spellcheck="false"
          autocomplete="off"
          autocapitalize="off"
          class="qms-mono"
          :disabled="disabled"
          @update:model-value="updateRow(index, { fnos_root: $event })"
        />
      </el-form-item>
      <el-form-item
        label="QMediaSync 中的文件夹"
        :prop="`path_mappings.${index}.local_root`"
        :rules="rootRules"
      >
        <div class="local-path-input">
          <el-input
            :model-value="mapping.local_root"
            :aria-label="`映射 ${index + 1} QMediaSync 中的 STRM 文件夹`"
            placeholder="如 /media/strm"
            spellcheck="false"
            autocomplete="off"
            autocapitalize="off"
            class="qms-mono"
            :disabled="disabled"
            @update:model-value="updateRow(index, { local_root: $event })"
          />
          <el-button :disabled="disabled" @click="openPicker(mapping)">选择文件夹</el-button>
        </div>
      </el-form-item>
    </div>
    <p class="form-help">请先确认 QMediaSync 能访问这些文件夹，使用 Docker 时填写容器内的路径</p>
    <el-button :disabled="disabled" @click="addRow">添加路径映射</el-button>

    <el-dialog
      :model-value="dialogVisible"
      title="选择 QMediaSync 中的 STRM 文件夹"
      width="var(--qms-dialog-width-lg)"
      :close-on-click-modal="false"
      destroy-on-close
      @update:model-value="handleDialogVisibleChange"
      @closed="handleDialogClosed"
    >
      <div v-if="picker" class="qms-dir-selector dir-selector">
        <DirectorySelector
          :key="picker.id"
          :model-value="picker.selected"
          source-type="local"
          :reset-on-select="false"
          @update:model-value="picker.update"
          @select="picker.confirm"
          @cancel="picker.cancel"
        />
      </div>
    </el-dialog>
  </section>
</template>

<style scoped>
.fnos-path-mappings {
  overflow-wrap: anywhere;
}
.mapping-example {
  margin: 12px 0;
}
.mapping-example summary {
  cursor: pointer;
  font-size: var(--qms-font-size-sub, 13px);
  min-height: 32px;
  display: inline-flex;
  align-items: center;
  user-select: none;
  touch-action: manipulation;
}
.mapping-delete-btn {
  min-height: 32px;
}
.mapping-row {
  min-width: 0;
  margin: 16px 0;
  padding: 14px 16px;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
}
.mapping-row__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 12px;
}
.mapping-row__title {
  font-size: var(--qms-font-size-body, 13.5px);
  font-weight: 600;
  color: var(--qms-text-primary);
}
.local-path-input {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
}
.local-path-input .el-input {
  flex: 1 1 auto;
  min-width: 0;
}
.local-path-input .el-button {
  flex-shrink: 0;
}

@media (max-width: 768px) {
  .mapping-example summary,
  .mapping-delete-btn {
    min-height: 44px;
  }

  .mapping-row {
    margin: 12px 0;
    padding: 12px;
  }

  .mapping-row__header {
    flex-wrap: wrap;
    gap: 8px;
    margin-bottom: 10px;
  }
}

@media (max-width: 480px) {
  .local-path-input {
    flex-direction: column;
    align-items: stretch;
  }

  .local-path-input .el-button {
    width: 100%;
  }
}
</style>
