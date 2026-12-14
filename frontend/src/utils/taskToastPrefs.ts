import { readonly, ref } from 'vue'

export const TASK_TOAST_PREFS_STORAGE_KEY = 'qms:task-toast-prefs:v1'

export interface TaskToastPrefs {
  onFailure: boolean
  onSuccess: boolean
  showTabTaskTitle: boolean
}

export const DEFAULT_TASK_TOAST_PREFS: Readonly<TaskToastPrefs> = Object.freeze({
  onFailure: false,
  onSuccess: false,
  showTabTaskTitle: false,
})

const authClearHandlers = new Set<() => void>()

const safeGetLocalStorage = (): Storage | null => {
  if (typeof globalThis === 'undefined') return null
  try {
    return globalThis.localStorage ?? null
  } catch {
    return null
  }
}

/** 将任意反序列化对象收口为固定布尔开关结构，防止存储膨胀或脏字段污染。 */
export function sanitizeTaskToastPrefs(raw: unknown): TaskToastPrefs {
  if (typeof raw !== 'object' || raw === null) {
    return { ...DEFAULT_TASK_TOAST_PREFS }
  }
  const record = raw as Record<string, unknown>
  return {
    onFailure:
      typeof record.onFailure === 'boolean' ? record.onFailure : DEFAULT_TASK_TOAST_PREFS.onFailure,
    onSuccess:
      typeof record.onSuccess === 'boolean' ? record.onSuccess : DEFAULT_TASK_TOAST_PREFS.onSuccess,
    showTabTaskTitle:
      typeof record.showTabTaskTitle === 'boolean'
        ? record.showTabTaskTitle
        : DEFAULT_TASK_TOAST_PREFS.showTabTaskTitle,
  }
}

/** 读取浏览器本地任务提示偏好；存储不可用或损坏时自动回退默认值。 */
export function loadTaskToastPrefs(): TaskToastPrefs {
  const storage = safeGetLocalStorage()
  if (!storage) {
    return { ...DEFAULT_TASK_TOAST_PREFS }
  }
  try {
    const raw = storage.getItem(TASK_TOAST_PREFS_STORAGE_KEY)
    if (!raw) {
      return { ...DEFAULT_TASK_TOAST_PREFS }
    }
    return sanitizeTaskToastPrefs(JSON.parse(raw))
  } catch {
    return { ...DEFAULT_TASK_TOAST_PREFS }
  }
}

const prefsState = ref<TaskToastPrefs>(loadTaskToastPrefs())

/** 保存固定布尔开关结构到浏览器 localStorage；隐私模式或配额受限时静默降级为内存态。 */
export function saveTaskToastPrefs(next: Partial<TaskToastPrefs>): TaskToastPrefs {
  const normalized: TaskToastPrefs = {
    onFailure: typeof next.onFailure === 'boolean' ? next.onFailure : prefsState.value.onFailure,
    onSuccess: typeof next.onSuccess === 'boolean' ? next.onSuccess : prefsState.value.onSuccess,
    showTabTaskTitle:
      typeof next.showTabTaskTitle === 'boolean'
        ? next.showTabTaskTitle
        : prefsState.value.showTabTaskTitle,
  }
  prefsState.value = normalized

  const storage = safeGetLocalStorage()
  if (storage) {
    try {
      storage.setItem(TASK_TOAST_PREFS_STORAGE_KEY, JSON.stringify(normalized))
    } catch {
      // 存储受限或配额已满时降级为仅内存态，不阻断交互。
    }
  }
  return normalized
}

/** 从 localStorage 重新加载偏好，用于测试隔离或外部重置。 */
export function reloadTaskToastPrefs(): TaskToastPrefs {
  const loaded = loadTaskToastPrefs()
  prefsState.value = loaded
  return loaded
}

/** 响应式读写浏览器本地任务提示偏好。 */
export function useTaskToastPrefs() {
  return {
    prefs: readonly(prefsState),
    setOnFailure: (enabled: boolean) => saveTaskToastPrefs({ onFailure: enabled }),
    setOnSuccess: (enabled: boolean) => saveTaskToastPrefs({ onSuccess: enabled }),
    setShowTabTaskTitle: (enabled: boolean) => saveTaskToastPrefs({ showTabTaskTitle: enabled }),
    updatePrefs: saveTaskToastPrefs,
  }
}

/** 注册登出/认证清理时的全局任务态重置回调，避免 auth store 反向耦合实时或通知模块。 */
export function registerGlobalTaskAuthClearHandler(handler: () => void): () => void {
  authClearHandlers.add(handler)
  return () => {
    authClearHandlers.delete(handler)
  }
}

/** 在 clearAuth() 时触发所有已注册的全局任务态与提示缓冲区清理回调。 */
export function notifyGlobalTaskAuthCleared(): void {
  for (const handler of [...authClearHandlers]) {
    try {
      handler()
    } catch {
      // 作用域可能已销毁，忽略单个回调异常以保证认证清理完成。
    }
  }
}
