import 'element-plus/theme-chalk/dark/css-vars.css'
import './assets/tokens.css'
import './assets/themes/dark.css'
import './assets/themes/starlight.css'
import './assets/themes/obsidian-emerald.css'
import './assets/themes/studio-paper.css'
import './assets/themes/cinema-amber.css'
import './assets/themes/accents.css'
import './assets/main.css'

import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { ElMessage } from 'element-plus'
import App from './App.vue'

import router from './router/index'
import { useAuthStore } from '@/stores/auth'
import { configureHttpClient, http, httpKey } from '@/http/client'
import { initAppearance, setAppearanceRoute } from '@/theme/appearance'

initAppearance()
setAppearanceRoute(null)

configureHttpClient({
  getAuthStore: useAuthStore,
  onAuthenticationInvalidated: async () => {
    ElMessage.error('登录已失效，请重新登录')
    await router.replace('/login')
  },
})

const pinia = createPinia()
const app = createApp(App)

app.use(pinia)

const bootstrap = async () => {
  const authStore = useAuthStore()
  await authStore.bootstrapAuth(http)

  app.use(router)
  app.provide(httpKey, http)

  await router.isReady()
  setAppearanceRoute(router.currentRoute.value.name)
  app.mount('#app')
}

void bootstrap()
