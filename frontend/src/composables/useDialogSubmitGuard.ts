import { toValue, type MaybeRefOrGetter } from 'vue'

export interface UseDialogSubmitGuardReturn {
  handleBeforeClose: (done: () => void) => void
  createCancelHandler: (onClose: () => void) => () => void
}

/**
 * 弹窗提交期间阻止关闭（ESC / 右上角关闭按钮 / 取消按钮）。
 */
export function useDialogSubmitGuard(
  submitting: MaybeRefOrGetter<boolean>,
): UseDialogSubmitGuardReturn {
  const handleBeforeClose = (done: () => void): void => {
    if (toValue(submitting)) return
    done()
  }

  const createCancelHandler = (onClose: () => void) => (): void => {
    if (toValue(submitting)) return
    onClose()
  }

  return {
    handleBeforeClose,
    createCancelHandler,
  }
}
