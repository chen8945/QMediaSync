import { shallowRef } from 'vue'

export const backupDialogActive = shallowRef(false)

export const activateBackupDialog = (): void => {
  backupDialogActive.value = true
}

export const deactivateBackupDialog = (): void => {
  backupDialogActive.value = false
}
