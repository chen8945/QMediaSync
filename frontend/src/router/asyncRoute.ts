import { defineAsyncComponent, defineComponent, h, type AsyncComponentLoader } from 'vue'
import RouteLoadError from '@/components/common/RouteLoadError.vue'
import RouteLoading from '@/components/common/RouteLoading.vue'
import { ensureCustomCssOrder } from '@/theme/appearance'

export function createAsyncRouteComponent(name: string, loader: AsyncComponentLoader) {
  const AsyncRoutePage = defineAsyncComponent({
    loader: async () => {
      const resolved = await loader()
      ensureCustomCssOrder()
      return resolved
    },
    loadingComponent: RouteLoading,
    errorComponent: RouteLoadError,
    delay: 0,
    timeout: 30_000,
    suspensible: false,
  })

  return defineComponent({
    name,
    setup: () => () => h(AsyncRoutePage),
  })
}
