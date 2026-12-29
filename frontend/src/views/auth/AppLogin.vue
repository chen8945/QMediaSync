<script setup lang="ts">
import { computed, onMounted, shallowRef } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { useAuthStore } from '@/stores/auth'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import { useAppearance } from '@/composables/useAppearance'
import { resolveThemeTransitionOrigin } from '@/theme/appearance'
import type { BuiltinThemeId } from '@/theme/registry'
import BrandLogoMark from '@/components/common/BrandLogoMark.vue'
import ThemeSceneArtwork from '@/components/common/ThemeSceneArtwork.vue'
import LoginForm, { type LoginSubmitPayload } from '@/components/auth/LoginForm.vue'
import InitialAdminSetupForm, {
  type InitialAdminSubmitPayload,
} from '@/components/auth/InitialAdminSetupForm.vue'
import { createInitialAdmin, fetchSetupStatus, initialAdminErrorOptions, login } from '@/api/auth'

const router = useRouter()
const authStore = useAuthStore()
const http = useHttpClient()
const { themes, resolvedTheme, setTheme } = useAppearance()
const loading = shallowRef(false)
const setupRequired = shallowRef(false)
const setupStatusLoaded = shallowRef(false)

const subtitle = computed(() => (setupRequired.value ? '创建管理员' : '系统登录'))

const handleSelectTheme = (themeId: BuiltinThemeId, event?: MouseEvent) => {
  setTheme(themeId, resolveThemeTransitionOrigin(event))
}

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
    <div class="qms-card qms-login-showcase login-box">
      <div class="qms-login-form-pane">
        <div class="login-header">
          <BrandLogoMark :size="44" :radius="12" class="login-logo" />
          <div class="login-header__copy">
            <h1 class="login-title" translate="no">QMediaSync</h1>
            <p class="login-subtitle">{{ subtitle }}</p>
          </div>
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

      <aside class="qms-login-stage" :data-stage-theme="resolvedTheme.id" aria-label="外观主题预览">
        <div class="qms-login-stage__art" aria-hidden="true">
          <ThemeSceneArtwork :theme-id="resolvedTheme.id" layout="stage" animated />
        </div>

        <div class="qms-login-stage__footer">
          <span class="qms-login-stage__label">{{ resolvedTheme.label }}</span>
          <div class="qms-login-stage__themes" role="group" aria-label="切换内置主题">
            <button
              v-for="theme in themes"
              :key="theme.id"
              type="button"
              class="qms-login-theme-dot"
              :class="{ 'is-active': resolvedTheme.id === theme.id }"
              :aria-pressed="resolvedTheme.id === theme.id"
              :aria-label="`切换为${theme.label}`"
              :title="theme.label"
              :data-login-theme="theme.id"
              @click="handleSelectTheme(theme.id, $event)"
            >
              <span class="qms-login-theme-dot__ring" aria-hidden="true">
                <span
                  class="qms-login-theme-dot__swatch"
                  :style="{
                    background: theme.preview.brand,
                    boxShadow: `inset 0 0 0 2px ${theme.preview.canvas}`,
                  }"
                />
              </span>
            </button>
          </div>
        </div>
      </aside>

      <!-- 移动端紧凑主题快切行（桌面端隐藏，避免移动端顶部塞入拥挤装饰块） -->
      <div class="qms-login-mobile-themes" role="group" aria-label="切换内置主题">
        <span class="qms-login-mobile-themes__label">{{ resolvedTheme.label }}</span>
        <div class="qms-login-stage__themes">
          <button
            v-for="theme in themes"
            :key="`mobile-${theme.id}`"
            type="button"
            class="qms-login-theme-dot"
            :class="{ 'is-active': resolvedTheme.id === theme.id }"
            :aria-pressed="resolvedTheme.id === theme.id"
            :aria-label="`切换为${theme.label}`"
            :title="theme.label"
            @click="handleSelectTheme(theme.id, $event)"
          >
            <span class="qms-login-theme-dot__ring" aria-hidden="true">
              <span
                class="qms-login-theme-dot__swatch"
                :style="{
                  background: theme.preview.brand,
                  boxShadow: `inset 0 0 0 2px ${theme.preview.canvas}`,
                }"
              />
            </span>
          </button>
        </div>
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
  background-color: var(--qms-bg-canvas);
  background-image: var(--qms-canvas-art, none);
  background-size: var(--qms-canvas-art-size, 100% 100%);
  padding: max(24px, env(safe-area-inset-top, 0px)) max(16px, env(safe-area-inset-right, 0px))
    max(24px, env(safe-area-inset-bottom, 0px)) max(16px, env(safe-area-inset-left, 0px));
}

.qms-login-showcase {
  width: 100%;
  max-width: 900px;
  min-height: 500px;
  margin: auto;
  display: grid;
  grid-template-columns: minmax(340px, 412px) minmax(0, 1fr);
  overflow: hidden;
  padding: 0;
}

.qms-login-form-pane {
  display: flex;
  flex-direction: column;
  justify-content: center;
  padding: 36px 34px;
  background: var(--qms-bg-surface);
  min-width: 0;
}

.login-header {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 28px;
}

.login-header__copy {
  min-width: 0;
}

.login-logo {
  flex-shrink: 0;
}

.login-title {
  font-family: var(--qms-font-display, var(--qms-font-sans));
  font-size: 22px;
  font-weight: var(--qms-display-weight, 600);
  letter-spacing: var(--qms-display-tracking, -0.02em);
  color: var(--qms-text-primary);
  margin: 0 0 2px;
  text-wrap: balance;
}

.login-subtitle {
  font-size: var(--qms-font-size-sub, 13px);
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

.qms-login-stage {
  position: relative;
  overflow: hidden;
  isolation: isolate;
  display: flex;
  flex-direction: column;
  justify-content: flex-end;
  padding: 20px 24px;
  border-left: var(--qms-border-width, 1px) solid var(--qms-hairline);
  background: var(--stage-bg);
  color: var(--stage-ink);
  min-width: 0;
}

.qms-login-stage[data-stage-theme='light'] {
  --stage-bg: linear-gradient(155deg, #e7f1ff 0%, #dceafc 52%, #edf3fa 100%);
  --stage-ink: #112442;
  --stage-chip-bg: rgba(255, 255, 255, 0.8);
  --stage-chip-border: rgba(0, 94, 194, 0.18);
  --stage-scrim-0: rgba(235, 243, 255, 0.86);
  --stage-scrim-1: rgba(235, 243, 255, 0.32);
}

.qms-login-stage[data-stage-theme='dark'] {
  --stage-bg: linear-gradient(155deg, #0d1322 0%, #111829 55%, #0c0e14 100%);
  --stage-ink: #f3f7ff;
  --stage-chip-bg: rgba(255, 255, 255, 0.09);
  --stage-chip-border: rgba(255, 255, 255, 0.16);
  --stage-scrim-0: rgba(11, 14, 22, 0.86);
  --stage-scrim-1: rgba(11, 14, 22, 0.34);
}

.qms-login-stage[data-stage-theme='starlight'] {
  --stage-bg: linear-gradient(150deg, #ede5d6 0%, #f5efe3 52%, #e4ece6 100%);
  --stage-ink: #1e2a23;
  --stage-chip-bg: rgba(252, 250, 245, 0.84);
  --stage-chip-border: rgba(62, 50, 34, 0.18);
  --stage-scrim-0: rgba(242, 236, 224, 0.86);
  --stage-scrim-1: rgba(242, 236, 224, 0.34);
}

.qms-login-stage[data-stage-theme='obsidian-emerald'] {
  --stage-bg:
    radial-gradient(rgba(167, 243, 208, 0.14) 1px, transparent 1px) 0 0 / 24px 24px,
    linear-gradient(155deg, #071511 0%, #0d231c 56%, #08120f 100%);
  --stage-ink: #ebfaf3;
  --stage-chip-bg: rgba(52, 211, 153, 0.12);
  --stage-chip-border: rgba(167, 243, 208, 0.24);
  --stage-scrim-0: rgba(7, 17, 14, 0.86);
  --stage-scrim-1: rgba(7, 17, 14, 0.34);
}

.qms-login-stage[data-stage-theme='studio-paper'] {
  --stage-bg:
    linear-gradient(to right, rgba(24, 24, 27, 0.065) 1px, transparent 1px) 0 0 / 32px 32px,
    linear-gradient(to bottom, rgba(24, 24, 27, 0.065) 1px, transparent 1px) 0 0 / 32px 32px,
    #ebeae6;
  --stage-ink: #18181b;
  --stage-chip-bg: #ffffff;
  --stage-chip-border: rgba(24, 24, 27, 0.2);
  --stage-scrim-0: rgba(235, 234, 230, 0.88);
  --stage-scrim-1: rgba(235, 234, 230, 0.36);
}

.qms-login-stage[data-stage-theme='cinema-amber'] {
  --stage-bg: linear-gradient(155deg, #1b130d 0%, #26190f 48%, #100c09 100%);
  --stage-ink: #fbf4e9;
  --stage-chip-bg: rgba(240, 168, 62, 0.12);
  --stage-chip-border: rgba(255, 220, 175, 0.24);
  --stage-scrim-0: rgba(16, 12, 9, 0.86);
  --stage-scrim-1: rgba(16, 12, 9, 0.34);
}

.qms-login-stage::after {
  content: '';
  position: absolute;
  inset: auto 0 0 0;
  height: 28%;
  pointer-events: none;
  z-index: 1;
  background: linear-gradient(
    to top,
    var(--stage-scrim-0) 0%,
    var(--stage-scrim-1) 52%,
    transparent 100%
  );
}

.qms-login-stage__art {
  position: absolute;
  inset: 0 12px 52px;
  z-index: 0;
  pointer-events: none;
}

.qms-login-stage__footer {
  position: relative;
  z-index: 2;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.qms-login-stage__label {
  font-size: 12px;
  font-weight: 500;
  color: var(--stage-ink);
  opacity: 0.78;
  white-space: nowrap;
}

.qms-login-stage__themes {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px;
}

.qms-login-mobile-themes {
  display: none;
}

.qms-login-theme-dot {
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  touch-action: manipulation;
}

.qms-login-theme-dot__ring {
  width: 24px;
  height: 24px;
  border-radius: 50%;
  border: 1.5px solid var(--stage-chip-border, var(--qms-border-default));
  background: var(--stage-chip-bg, var(--qms-bg-grouped));
  display: inline-flex;
  align-items: center;
  justify-content: center;
  transition: transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out);
}

@media (hover: hover) {
  .qms-login-theme-dot:hover:not(.is-active) .qms-login-theme-dot__ring {
    transform: scale(1.08);
  }
}

.qms-login-theme-dot:active .qms-login-theme-dot__ring {
  transform: scale(0.92);
}

.qms-login-theme-dot.is-active .qms-login-theme-dot__ring {
  border-color: var(--qms-brand);
  box-shadow: 0 0 0 2px var(--qms-brand-soft);
}

.qms-login-theme-dot__swatch {
  width: 13px;
  height: 13px;
  border-radius: 50%;
  display: block;
}

@media (max-width: 768px) {
  .login-container {
    padding: max(16px, env(safe-area-inset-top, 0px)) max(16px, env(safe-area-inset-right, 0px))
      max(16px, env(safe-area-inset-bottom, 0px)) max(16px, env(safe-area-inset-left, 0px));
  }

  .qms-login-showcase {
    max-width: 420px;
    min-height: auto;
    grid-template-columns: minmax(0, 1fr);
  }

  .qms-login-stage {
    display: none;
  }

  .qms-login-form-pane {
    padding: 28px 22px 22px;
  }

  .login-header {
    justify-content: center;
    flex-direction: column;
    text-align: center;
    gap: 10px;
    margin-bottom: 24px;
  }

  .login-title {
    font-size: 21px;
  }

  .login-body {
    min-height: 284px;
  }

  .login-skeleton {
    gap: 20px;
  }

  .qms-login-mobile-themes {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 12px 22px 16px;
    border-top: 1px solid var(--qms-hairline);
    background: var(--qms-bg-subtle);
  }

  .qms-login-mobile-themes__label {
    font-size: 12px;
    color: var(--qms-text-secondary);
    white-space: nowrap;
  }

  .qms-login-stage__themes {
    gap: 0;
  }

  .qms-login-theme-dot {
    width: 44px;
    height: 44px;
  }

  .qms-login-theme-dot__ring {
    width: 28px;
    height: 28px;
  }
}

@media (pointer: coarse) {
  .qms-login-stage__themes {
    gap: 0;
  }

  .qms-login-theme-dot {
    width: 44px;
    height: 44px;
  }

  .qms-login-theme-dot__ring {
    width: 28px;
    height: 28px;
  }
}

@media (pointer: coarse) and (min-width: 769px) and (max-width: 860px) {
  .qms-login-stage__art {
    inset: 0 12px 84px;
  }

  .qms-login-stage__footer {
    flex-direction: column;
    align-items: flex-end;
    gap: 4px;
  }
}

@media (max-width: 480px) {
  .login-container {
    padding: max(12px, env(safe-area-inset-top, 0px)) max(12px, env(safe-area-inset-right, 0px))
      max(12px, env(safe-area-inset-bottom, 0px)) max(12px, env(safe-area-inset-left, 0px));
  }

  .qms-login-form-pane {
    padding: 24px 16px 18px;
  }

  .qms-login-mobile-themes {
    padding: 12px 16px 14px;
  }

  .login-title {
    font-size: 20px;
  }
}

/* 登录卡局部防折行断点：6×44px 主题圆点与主题名在 <=400px 时改为上下排布 */
@media (max-width: 400px) {
  .qms-login-mobile-themes {
    flex-direction: column;
    align-items: center;
    gap: 8px;
  }
}
</style>
