import { onMounted, onUnmounted } from 'vue'
import { onDirectoryOperationCompleted } from '@/composables/useDirectoryOperationsBus'

export function useDirectoryOperationRefresh(refresh: () => unknown) {
  let unsubscribe: (() => void) | null = null
  onMounted(() => {
    unsubscribe = onDirectoryOperationCompleted(() => {
      void refresh()
    })
  })
  onUnmounted(() => {
    unsubscribe?.()
    unsubscribe = null
  })
}
