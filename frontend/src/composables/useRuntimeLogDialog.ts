import { readonly, shallowRef } from 'vue'

const mounted = shallowRef(false)
const open = shallowRef(false)
let returnFocusTarget: HTMLElement | null = null

export const runtimeLogDialogMounted = readonly(mounted)
export const runtimeLogDialogOpen = readonly(open)

export const openRuntimeLogDialog = (triggerEl?: HTMLElement | null): void => {
  if (triggerEl !== undefined) {
    returnFocusTarget = triggerEl
  } else if (typeof document !== 'undefined' && document.activeElement instanceof HTMLElement) {
    returnFocusTarget = document.activeElement
  } else {
    returnFocusTarget = null
  }
  mounted.value = true
  open.value = true
}

export const closeRuntimeLogDialog = (options?: { restoreFocus?: boolean }): void => {
  if (options?.restoreFocus === false) {
    returnFocusTarget = null
  }
  open.value = false
}

export const restoreRuntimeLogReturnFocus = (): void => {
  const target = returnFocusTarget
  returnFocusTarget = null
  if (target && target.isConnected) {
    target.focus({ preventScroll: true })
  }
}

export const clearRuntimeLogReturnFocus = (): void => {
  returnFocusTarget = null
}

export const resetRuntimeLogDialogForTests = (): void => {
  open.value = false
  mounted.value = false
  returnFocusTarget = null
}
