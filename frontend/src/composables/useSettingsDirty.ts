import {
  computed,
  getCurrentInstance,
  inject,
  isReactive,
  isRef,
  onActivated,
  onDeactivated,
  onScopeDispose,
  shallowRef,
  toRaw,
  toValue,
  watch,
  type ComputedRef,
  type MaybeRefOrGetter,
} from 'vue'
import { ElMessageBox } from 'element-plus'
import {
  matchedRouteKey,
  onBeforeRouteLeave,
  routerKey,
  type RouteLocationNormalized,
} from 'vue-router'
import { isAuthIsolatedRoute } from '@/utils/documentTitle'

/** 协调同一路由下多个脏态实例在单次离页导航中仅弹一次确认框，避免多 Tab / 多表单连环弹窗。 */
const pendingLeaveDecisions = new WeakMap<RouteLocationNormalized, Promise<boolean>>()
let activeLeavePromptPending = false

export interface UseSettingsDirtyOptions<T> {
  /** 比较前归一化表单值，例如忽略只读字段或裁剪空白；返回值同样参与深比较。 */
  normalize?: (value: T) => unknown
  /** 自定义“放弃更改”的写回方式；默认对 Ref 赋值，对 reactive 对象就地替换字段。 */
  restore?: (snapshot: T) => void
  /** 是否在脏态时拦截路由离开与关闭标签页（在组件内默认开启）。 */
  guardLeave?: boolean
  /** 离开前确认提示文案。 */
  leaveMessage?: string
}

export interface UseSettingsDirtyReturn<T> {
  /** 已拍快照且当前值与快照深比较不一致。 */
  isDirty: ComputedRef<boolean>
  /** 是否已有可比较的快照（加载成功后才为 true）。 */
  hasSnapshot: ComputedRef<boolean>
  /** 以当前值（或显式传入值）作为新的已保存基线；加载成功与保存成功后调用。 */
  markSaved: (value?: T) => void
  /** 清空快照，isDirty 恢复为 false，直到下次 markSaved；用于重新加载或加载失败。 */
  reset: () => void
  /** 放弃更改：把快照的深拷贝写回表单。无快照时不做任何事并返回 false。 */
  discard: () => boolean
}

const isPlainObject = (value: unknown): value is Record<string, unknown> => {
  if (value === null || typeof value !== 'object') return false
  const proto = Object.getPrototypeOf(value)
  return proto === Object.prototype || proto === null
}

/** 深拷贝表单数据：只处理普通对象、数组、Date 与原始值，自动剥离 Vue 代理。 */
export function cloneSettingsValue<T>(value: T): T {
  const raw = (value !== null && typeof value === 'object' ? toRaw(value) : value) as unknown
  if (Array.isArray(raw)) return raw.map((item) => cloneSettingsValue(item)) as T
  if (raw instanceof Date) return new Date(raw.getTime()) as T
  if (isPlainObject(raw)) {
    const result: Record<string, unknown> = {}
    for (const key of Object.keys(raw)) result[key] = cloneSettingsValue(raw[key])
    return result as T
  }
  return raw as T
}

/**
 * 深比较表单数据：普通对象忽略键顺序，NaN 视为相等。
 * 不剥离代理，确保在 computed 中读取 reactive 表单时能建立依赖追踪。
 */
export function isSettingsValueEqual(left: unknown, right: unknown): boolean {
  if (Object.is(left, right)) return true
  if (Array.isArray(left) || Array.isArray(right)) {
    if (!Array.isArray(left) || !Array.isArray(right) || left.length !== right.length) return false
    return left.every((item, index) => isSettingsValueEqual(item, right[index]))
  }
  if (left instanceof Date || right instanceof Date) {
    return left instanceof Date && right instanceof Date && left.getTime() === right.getTime()
  }
  if (isPlainObject(left) && isPlainObject(right)) {
    const leftKeys = Object.keys(left)
    if (leftKeys.length !== Object.keys(right).length) return false
    return leftKeys.every(
      (key) =>
        Object.prototype.hasOwnProperty.call(right, key) &&
        isSettingsValueEqual(left[key], right[key]),
    )
  }
  return false
}

/**
 * 设置页未保存更改检测：加载成功后对表单拍快照，用深比较算出 dirty。
 *
 * 只追踪显式保存流程的表单；快照为空时 isDirty 恒为 false，避免加载中或加载失败误报。
 */
export function useSettingsDirty<T>(
  source: MaybeRefOrGetter<T>,
  options: UseSettingsDirtyOptions<T> = {},
): UseSettingsDirtyReturn<T> {
  const snapshot = shallowRef<{ value: T } | null>(null)
  const project = (value: T) => (options.normalize ? options.normalize(value) : value)

  const hasSnapshot = computed(() => snapshot.value !== null)
  const isDirty = computed(() => {
    const saved = snapshot.value
    if (!saved) return false
    return !isSettingsValueEqual(project(toValue(source)), project(saved.value))
  })

  const markSaved = (value?: T) => {
    snapshot.value = { value: cloneSettingsValue(value === undefined ? toValue(source) : value) }
  }

  const reset = () => {
    snapshot.value = null
  }

  const writeBack = (next: T) => {
    if (options.restore) {
      options.restore(next)
      return
    }
    if (isRef(source)) {
      ;(source as { value: T }).value = next
      return
    }
    if (isReactive(source) && isPlainObject(next)) {
      const target = source as Record<string, unknown>
      for (const key of Object.keys(target)) {
        if (!(key in next)) delete target[key]
      }
      Object.assign(target, next)
      return
    }
    throw new Error('useSettingsDirty: 无法写回 getter 来源，请提供 restore 选项')
  }

  const discard = () => {
    const saved = snapshot.value
    if (!saved) return false
    writeBack(cloneSettingsValue(saved.value))
    return true
  }

  if (options.guardLeave !== false && getCurrentInstance()) {
    const active = shallowRef(true)
    let unloadBound = false

    const handleBeforeUnload = (event: BeforeUnloadEvent) => {
      if (!active.value || !isDirty.value) return
      event.preventDefault()
      event.returnValue = ''
    }

    const syncBeforeUnload = (shouldGuard: boolean) => {
      if (typeof window === 'undefined') return
      if (shouldGuard && !unloadBound) {
        window.addEventListener('beforeunload', handleBeforeUnload)
        unloadBound = true
      } else if (!shouldGuard && unloadBound) {
        window.removeEventListener('beforeunload', handleBeforeUnload)
        unloadBound = false
      }
    }

    watch(
      () => active.value && isDirty.value,
      (shouldGuard) => syncBeforeUnload(shouldGuard),
      { immediate: true },
    )

    onActivated(() => {
      active.value = true
    })
    onDeactivated(() => {
      active.value = false
    })
    onScopeDispose(() => {
      active.value = false
      syncBeforeUnload(false)
    })

    try {
      const hasRouter = Boolean(
        inject(routerKey, null) &&
        inject(matchedRouteKey, null) &&
        typeof onBeforeRouteLeave === 'function',
      )
      if (hasRouter) {
        const leaveMessage = options.leaveMessage ?? '当前页面有未保存的更改，离开后这些修改将丢失'
        onBeforeRouteLeave(async (to, from) => {
          if (
            !active.value ||
            !isDirty.value ||
            to.path === from.path ||
            isAuthIsolatedRoute(to.name) ||
            to.path === '/login'
          ) {
            return true
          }
          const existingDecision = pendingLeaveDecisions.get(to)
          if (existingDecision) {
            return existingDecision
          }
          if (activeLeavePromptPending) {
            return false
          }
          activeLeavePromptPending = true
          const decision = Promise.resolve()
            .then(() =>
              ElMessageBox.confirm(leaveMessage, '离开当前页面', {
                confirmButtonText: '离开并放弃修改',
                cancelButtonText: '继续编辑',
                type: 'warning',
                closeOnClickModal: false,
              }),
            )
            .then(
              () => true,
              () => {
                pendingLeaveDecisions.delete(to)
                return false
              },
            )
            .finally(() => {
              activeLeavePromptPending = false
            })
          pendingLeaveDecisions.set(to, decision)
          return decision
        })
      }
    } catch {
      // 无真实 vue-router 实例或单测局部 mock 路由时降级跳过路由离开守卫
    }
  }

  return { isDirty, hasSnapshot, markSaved, reset, discard }
}
