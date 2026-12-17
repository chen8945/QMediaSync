<script setup lang="ts">
import { computed, onMounted, shallowRef } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { useAuthStore } from '@/stores/auth'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import BrandLogoMark from '@/components/common/BrandLogoMark.vue'
import LoginForm, { type LoginSubmitPayload } from '@/components/auth/LoginForm.vue'
import InitialAdminSetupForm, {
  type InitialAdminSubmitPayload,
} from '@/components/auth/InitialAdminSetupForm.vue'
import { createInitialAdmin, fetchSetupStatus, initialAdminErrorOptions, login } from '@/api/auth'

const router = useRouter()
const authStore = useAuthStore()
const http = useHttpClient()
const loading = shallowRef(false)
const setupRequired = shallowRef(false)
const setupStatusLoaded = shallowRef(false)

const subtitle = computed(() => (setupRequired.value ? '创建管理员' : '系统登录'))

const loadSetupStatus = async () => {
  try {
    const status = await fetchSetupStatus(http)
    setupRequired.value = status.required
  } catch (error) {
    const failure = parseHttpError(error)
    if (failure.shouldNotify) console.error('查询初始化状态失败：', failure.diagnostics)
    setupRequired.value = false
  } finally {
    setupStatusLoaded.value = true
  }
}

const handleCreateInitialAdmin = async (payload: InitialAdminSubmitPayload) => {
  if (loading.value) return
  loading.value = true
  try {
    const result = await createInitialAdmin(http, payload)
    showOperationResult(result, '管理员创建成功，请登录')
    setupRequired.value = false
  } catch (error: unknown) {
    notifyHttpError(error, '创建管理员失败：', initialAdminErrorOptions)
  } finally {
    loading.value = false
  }
}

const handleLogin = async (payload: LoginSubmitPayload) => {
  if (loading.value) return

  try {
    loading.value = true
    const result = await login(http, payload)
    const sessionResult = await authStore.refreshSession(http)
    if (sessionResult.state === 'anonymous') {
      ElMessage.error(
        '登录会话未能建立，请允许本站 Cookie 后重试；若问题持续，请清除本站点数据或停用拦截扩展',
      )
      return
    }
    if (sessionResult.state === 'unavailable') {
      if (sessionResult.error?.shouldNotify) ElMessage.error(sessionResult.error.message)
      return
    }

    showOperationResult(result, '登录成功')

    // 跳转到首页或原本要访问的页面
    const redirect = router.currentRoute.value.query.redirect as string
    router.replace(redirect || '/')
  } catch (error: unknown) {
    notifyHttpError(error, '登录错误：', { fallbackMessage: '登录失败' })
  } finally {
    loading.value = false
  }
}

// 检查是否已经登录
onMounted(() => {
  if (authStore.isAuthenticated) {
    router.replace('/')
    return
  }
  void loadSetupStatus()
})
</script>

<template>
  <div class="login-container">
    <div class="qms-card login-box">
      <div class="login-header">
        <BrandLogoMark :size="52" :radius="14" class="login-logo" />
        <h1 class="login-title">QMediaSync</h1>
        <p class="login-subtitle">{{ subtitle }}</p>
      </div>

      <div class="login-body">
        <div
          v-if="!setupStatusLoaded"
          class="login-skeleton"
          role="status"
          aria-busy="true"
          aria-label="正在加载登录状态"
        >
          <div class="login-skeleton__field" />
          <div class="login-skeleton__field" />
          <div class="login-skeleton__field" />
          <div class="login-skeleton__button" />
        </div>
        <InitialAdminSetupForm
          v-else-if="setupRequired"
          class="login-form-reveal"
          :loading="loading"
          @submit="handleCreateInitialAdmin"
        />
        <LoginForm v-else class="login-form-reveal" :loading="loading" @submit="handleLogin" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.login-container {
  min-height: 100vh;
  min-height: 100svh;
  display: flex;
  flex-direction: column;
  background: var(--qms-bg-canvas);
  padding: 24px 16px;
}

.login-box {
  width: 100%;
  max-width: 420px;
  margin: auto;
  padding: 36px 32px;
}

.login-header {
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  margin-bottom: 28px;
}

.login-logo {
  margin-bottom: 14px;
}

.login-title {
  font-size: 24px;
  font-weight: 600;
  letter-spacing: -0.02em;
  color: var(--qms-text-primary);
  margin: 0 0 6px 0;
  text-wrap: balance;
}

.login-subtitle {
  font-size: var(--qms-font-size-body, 14px);
  color: var(--qms-text-secondary);
  margin: 0;
}

.login-body {
  min-height: 296px;
}

.login-skeleton {
  display: flex;
  flex-direction: column;
  gap: 24px;
}

.login-skeleton__field,
.login-skeleton__button {
  width: 100%;
  height: var(--qms-control-height-cta, 40px);
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped);
}

.login-skeleton__button {
  margin-top: 24px;
}

.login-form-reveal {
  animation: qms-fade-in var(--qms-duration-base) var(--qms-ease-out) both;
}

@media (max-width: 768px) {
  .login-container {
    padding: 16px;
  }

  .login-box {
    max-width: 100%;
    padding: 28px 20px;
  }

  .login-title {
    font-size: 22px;
  }

  .login-body {
    min-height: 268px;
  }

  .login-skeleton {
    gap: 16px;
  }
}

@media (max-width: 480px) {
  .login-container {
    padding: 12px;
  }

  .login-box {
    padding: 24px 16px;
  }

  .login-title {
    font-size: 20px;
  }
}
</style>
