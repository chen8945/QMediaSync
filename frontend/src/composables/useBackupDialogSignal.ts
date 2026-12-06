import { shallowRef } from 'vue'

export const backupDialogActive = shallowRef(false)

const authClearHandlers = new Set<() => void>()

export const activateBackupDialog = (): void => {
  backupDialogActive.value = true
}

export const deactivateBackupDialog = (): void => {
  backupDialogActive.value = false
}

export const registerBackupAuthClearHandler = (handler: () => void): (() => void) => {
  authClearHandlers.add(handler)
  return () => {
    authClearHandlers.delete(handler)
  }
}

export const notifyBackupAuthCleared = (): void => {
  for (const handler of [...authClearHandlers]) {
    try {
      handler()
    } catch {
      // 备份 store 作用域可能已销毁，忽略单个回调异常以保证认证清理完成。
    }
  }
}
