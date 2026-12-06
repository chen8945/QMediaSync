import {
  computed,
  onBeforeUnmount,
  onDeactivated,
  ref,
  shallowRef,
  unref,
  watch,
  type ComputedRef,
  type MaybeRef,
  type Ref,
  type ShallowRef,
} from 'vue'
import type { SettingsSaveResult } from '@/api/types'
import type { DirectoryRelationOption } from '@/components/sync/DirectoryRelationDialog.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { parseHttpError, type ParsedHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'

export type { DirectoryRelationOption }

export interface DirectoryRelationTarget {
  id: number
}

export interface UseDirectoryRelationDialogOptions<
  TItem extends DirectoryRelationTarget,
  TSaveResult = SettingsSaveResult,
> {
  /** 读取候选关联目录列表（不得使用 MaybeRefOrGetter，避免把函数误当 getter 执行）。 */
  loadOptions: MaybeRef<(target: TItem) => Promise<DirectoryRelationOption[]>>
  /** 读取当前目标已关联的目录 ID 列表。 */
  loadRelated: MaybeRef<(target: TItem) => Promise<number[]>>
  /** 保存当前目标的关联目录 ID 列表。 */
  saveRelations: MaybeRef<(target: TItem, selectedIds: number[]) => Promise<TSaveResult>>
  /** 加载失败时的默认回退文案与诊断标签。 */
  loadErrorFallbackMessage: string
  /** 保存成功时的默认回退提示文案（未提供 `onSaved` 时使用）。 */
  saveSuccessFallbackMessage?: string
  /** 保存失败时的默认回退文案与诊断标签（未提供 `onSaveError` 时使用）。 */
  saveErrorFallbackMessage: string
  /** 错误消息改写表，同时用于加载和保存失败解析。 */
  publicMessages?: Readonly<Record<string, string>>
  /** 自定义加载失败处理；未提供时在 `parsed.shouldNotify` 为真时写入 `loadError` 并记录诊断。 */
  onLoadError?: MaybeRef<(error: unknown, parsed: ParsedHttpError) => void>
  /** 保存成功且请求仍有效时的回调（在关闭弹窗前调用）；未提供时默认调用 `showOperationResult`。 */
  onSaved?: MaybeRef<(result: TSaveResult, target: TItem, selectedIds: number[]) => void>
  /** 保存失败且请求仍有效时的回调；未提供时默认调用 `notifyHttpError`。 */
  onSaveError?: MaybeRef<(error: unknown, target: TItem) => void>
}

export interface UseDirectoryRelationDialogReturn<TItem extends DirectoryRelationTarget> {
  visible: Ref<boolean>
  target: ShallowRef<TItem | null>
  selectedIds: Ref<number[]>
  options: Ref<DirectoryRelationOption[]>
  loading: Ref<boolean>
  saving: Ref<boolean>
  ready: Ref<boolean>
  optionsLoadFailed: Ref<boolean>
  relationsLoadFailed: Ref<boolean>
  loadFailed: ComputedRef<boolean>
  loadError: Ref<string>
  open: (item: TItem) => Promise<void>
  reload: () => Promise<void>
  save: () => Promise<void>
  close: () => void
}

const runAsync = <T>(fn: () => Promise<T>): Promise<T> => {
  try {
    return Promise.resolve(fn())
  } catch (error) {
    return Promise.reject(error)
  }
}

const isSettingsSaveResultLike = (
  value: unknown,
): value is Pick<SettingsSaveResult, 'message' | 'warnings'> =>
  typeof value === 'object' &&
  value !== null &&
  'warnings' in value &&
  Array.isArray((value as { warnings?: unknown }).warnings)

/**
 * 管理同步目录与刮削目录双向关联弹窗的加载、保存、请求代次与生命周期收敛。
 *
 * 必须同时成功加载候选列表与当前绑定后才允许保存；关闭、切换目标、失活或卸载会重置状态并使在途请求失效。
 */
export function useDirectoryRelationDialog<
  TItem extends DirectoryRelationTarget,
  TSaveResult = SettingsSaveResult,
>(
  config: UseDirectoryRelationDialogOptions<TItem, TSaveResult>,
): UseDirectoryRelationDialogReturn<TItem> {
  const gate = useActiveRequestGate()
  const visible = ref(false)
  const target: ShallowRef<TItem | null> = shallowRef(null)
  const selectedIds = ref<number[]>([])
  const options = ref<DirectoryRelationOption[]>([])
  const loading = ref(false)
  const saving = ref(false)
  const ready = ref(false)
  const optionsLoadFailed = ref(false)
  const relationsLoadFailed = ref(false)
  const loadFailed = computed(() => optionsLoadFailed.value || relationsLoadFailed.value)
  const loadError = ref('')

  const isRequestCurrent = (requestId: number, targetId: number) =>
    gate.isCurrent(requestId) && visible.value && target.value?.id === targetId

  const resetState = () => {
    gate.invalidate()
    target.value = null
    ready.value = false
    loading.value = false
    saving.value = false
    optionsLoadFailed.value = false
    relationsLoadFailed.value = false
    loadError.value = ''
    options.value = []
    selectedIds.value = []
  }

  const reload = async () => {
    const current = target.value
    if (!gate.isActive() || !visible.value || !current?.id || saving.value) return

    const targetId = current.id
    const requestId = gate.next()
    ready.value = false
    optionsLoadFailed.value = false
    relationsLoadFailed.value = false
    loadError.value = ''
    selectedIds.value = []
    options.value = []
    loading.value = true

    try {
      const [optionsResult, relatedResult] = await Promise.allSettled([
        runAsync(() => unref(config.loadOptions)(current)),
        runAsync(() => unref(config.loadRelated)(current)),
      ])
      if (!isRequestCurrent(requestId, targetId)) return

      const optFailed = optionsResult.status === 'rejected'
      const relFailed = relatedResult.status === 'rejected'
      optionsLoadFailed.value = optFailed
      relationsLoadFailed.value = relFailed

      if (optFailed || relFailed) {
        const errors: unknown[] = []
        if (optFailed) errors.push(optionsResult.reason)
        if (relFailed) errors.push(relatedResult.reason)

        let chosenError: unknown = errors[0]
        let chosenParsed: ParsedHttpError | null = null
        for (const err of errors) {
          const parsed = parseHttpError(err, {
            publicMessages: config.publicMessages,
            fallbackMessage: config.loadErrorFallbackMessage,
          })
          if (!chosenParsed || (!chosenParsed.shouldNotify && parsed.shouldNotify)) {
            chosenError = err
            chosenParsed = parsed
          }
        }

        if (chosenParsed) {
          const onLoadError = unref(config.onLoadError)
          if (onLoadError) {
            onLoadError(chosenError, chosenParsed)
          } else if (chosenParsed.shouldNotify) {
            loadError.value = chosenParsed.message
            console.error(config.loadErrorFallbackMessage, chosenParsed.diagnostics)
          }
        }
        return
      }

      options.value = Array.isArray(optionsResult.value) ? optionsResult.value : []
      selectedIds.value = Array.isArray(relatedResult.value) ? [...relatedResult.value] : []
      ready.value = true
    } finally {
      if (isRequestCurrent(requestId, targetId)) {
        loading.value = false
      }
    }
  }

  const open = async (item: TItem) => {
    if (!gate.isActive()) return
    gate.invalidate()
    saving.value = false
    target.value = item
    visible.value = true
    await reload()
  }

  const save = async () => {
    const current = target.value
    if (
      !gate.isActive() ||
      !visible.value ||
      !current?.id ||
      !ready.value ||
      loading.value ||
      saving.value ||
      optionsLoadFailed.value ||
      relationsLoadFailed.value
    ) {
      return
    }

    const targetId = current.id
    const requestId = gate.next()
    const idsToSave = [...selectedIds.value]

    try {
      saving.value = true
      const result = await runAsync(() => unref(config.saveRelations)(current, idsToSave))
      if (!isRequestCurrent(requestId, targetId)) return
      saving.value = false
      const onSaved = unref(config.onSaved)
      if (onSaved) {
        onSaved(result, current, idsToSave)
      } else if (isSettingsSaveResultLike(result)) {
        showOperationResult(result, config.saveSuccessFallbackMessage ?? '保存关联成功', {
          includeFallbackWithWarnings: false,
        })
      }
      visible.value = false
    } catch (error) {
      if (!isRequestCurrent(requestId, targetId)) return
      const onSaveError = unref(config.onSaveError)
      if (onSaveError) {
        onSaveError(error, current)
      } else {
        notifyHttpError(error, config.saveErrorFallbackMessage, {
          publicMessages: config.publicMessages,
          fallbackMessage: config.saveErrorFallbackMessage,
        })
      }
    } finally {
      if (isRequestCurrent(requestId, targetId)) {
        saving.value = false
      }
    }
  }

  const close = () => {
    if (saving.value) return
    if (visible.value) {
      visible.value = false
    } else {
      resetState()
    }
  }

  watch(
    visible,
    (isVisible) => {
      if (isVisible) return
      resetState()
    },
    { flush: 'sync' },
  )

  onDeactivated(() => {
    visible.value = false
    resetState()
  })

  onBeforeUnmount(() => {
    visible.value = false
    resetState()
  })

  return {
    visible,
    target,
    selectedIds,
    options,
    loading,
    saving,
    ready,
    optionsLoadFailed,
    relationsLoadFailed,
    loadFailed,
    loadError,
    open,
    reload,
    save,
    close,
  }
}
