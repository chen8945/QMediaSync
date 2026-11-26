import { onMounted, onUnmounted } from 'vue'

export function useDirectoryOperationRefresh(refresh: () => unknown) {
  const listener = () => {
    void refresh()
  }
  onMounted(() => window.addEventListener('directory-operation-completed', listener))
  onUnmounted(() => window.removeEventListener('directory-operation-completed', listener))
}
