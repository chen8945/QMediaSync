<script setup lang="ts"></script>

<template>
  <div
    class="login-route-loading"
    data-testid="login-route-loading"
    role="status"
    aria-live="polite"
    aria-busy="true"
    aria-label="正在加载登录页"
  >
    <div class="qms-card login-route-loading__card">
      <div class="login-route-loading__form" aria-hidden="true">
        <div class="login-route-loading__brand">
          <span class="login-route-loading__logo" />
          <div class="login-route-loading__brand-copy">
            <span class="login-route-loading__title" />
            <span class="login-route-loading__subtitle" />
          </div>
        </div>
        <div class="login-route-loading__fields">
          <span class="login-route-loading__field" />
          <span class="login-route-loading__field" />
          <span class="login-route-loading__field" />
          <span class="login-route-loading__button" />
        </div>
      </div>
      <div class="login-route-loading__stage" aria-hidden="true">
        <div class="login-route-loading__stage-footer">
          <span class="login-route-loading__stage-label" />
          <div class="login-route-loading__dots">
            <span v-for="i in 6" :key="`d-${i}`" class="login-route-loading__dot" />
          </div>
        </div>
      </div>
      <div class="login-route-loading__mobile-themes" aria-hidden="true">
        <span class="login-route-loading__stage-label" />
        <div class="login-route-loading__dots">
          <span v-for="i in 6" :key="`m-${i}`" class="login-route-loading__dot" />
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.login-route-loading {
  min-height: 100vh;
  min-height: 100svh;
  display: flex;
  flex-direction: column;
  padding: max(24px, env(safe-area-inset-top, 0px)) max(16px, env(safe-area-inset-right, 0px))
    max(24px, env(safe-area-inset-bottom, 0px)) max(16px, env(safe-area-inset-left, 0px));
  background-color: var(--qms-bg-canvas);
  background-image: var(--qms-canvas-art, none);
  background-size: var(--qms-canvas-art-size, 100% 100%);
  animation: qms-fade-in var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out) 150ms both;
}

.login-route-loading__card {
  width: 100%;
  max-width: 900px;
  min-height: 500px;
  margin: auto;
  display: grid;
  grid-template-columns: minmax(340px, 412px) minmax(0, 1fr);
  overflow: hidden;
  padding: 0;
}

.login-route-loading__form {
  display: flex;
  flex-direction: column;
  justify-content: center;
  min-width: 0;
  padding: 36px 34px;
  background: var(--qms-bg-surface);
  animation: login-sk-breath 1.8s var(--qms-ease-in-out, ease-in-out) 300ms infinite;
}

.login-route-loading__brand {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 28px;
}

.login-route-loading__logo {
  width: 44px;
  height: 44px;
  border-radius: 12px;
  background: var(--qms-bg-grouped);
  flex-shrink: 0;
}

.login-route-loading__brand-copy {
  display: flex;
  flex-direction: column;
  gap: 8px;
  flex: 1;
  min-width: 0;
}

.login-route-loading__title {
  width: 128px;
  height: 22px;
  border-radius: var(--qms-radius-sm, 6px);
  background: var(--qms-bg-grouped);
}

.login-route-loading__subtitle {
  width: 84px;
  height: 14px;
  border-radius: var(--qms-radius-sm, 6px);
  background: var(--qms-bg-grouped);
}

.login-route-loading__fields {
  min-height: 296px;
  display: flex;
  flex-direction: column;
  gap: 24px;
}

.login-route-loading__field,
.login-route-loading__button {
  width: 100%;
  height: var(--qms-control-height-cta, 40px);
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped);
}

.login-route-loading__button {
  margin-top: 24px;
}

.login-route-loading__stage {
  display: flex;
  flex-direction: column;
  justify-content: flex-end;
  min-width: 0;
  padding: 20px 24px;
  border-left: var(--qms-border-width, 1px) solid var(--qms-hairline);
  background: var(--qms-bg-grouped);
}

.login-route-loading__stage-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.login-route-loading__stage-label {
  width: 52px;
  height: 14px;
  border-radius: var(--qms-radius-sm, 6px);
  background: var(--qms-bg-surface);
  opacity: 0.7;
}

.login-route-loading__dots {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px;
}

.login-route-loading__dot {
  width: 32px;
  height: 32px;
  padding: 4px;
  border-radius: 50%;
  background: var(--qms-bg-surface);
  background-clip: content-box;
  opacity: 0.72;
}

.login-route-loading__mobile-themes {
  display: none;
}

@keyframes login-sk-breath {
  0%,
  100% {
    opacity: 1;
  }

  50% {
    opacity: 0.65;
  }
}

@media (max-width: 768px) {
  .login-route-loading {
    padding: max(16px, env(safe-area-inset-top, 0px)) max(16px, env(safe-area-inset-right, 0px))
      max(16px, env(safe-area-inset-bottom, 0px)) max(16px, env(safe-area-inset-left, 0px));
  }

  .login-route-loading__card {
    max-width: 420px;
    min-height: auto;
    grid-template-columns: minmax(0, 1fr);
  }

  .login-route-loading__stage {
    display: none;
  }

  .login-route-loading__form {
    padding: 28px 22px 22px;
  }

  .login-route-loading__brand {
    flex-direction: column;
    text-align: center;
    gap: 10px;
    margin-bottom: 24px;
  }

  .login-route-loading__brand-copy {
    align-items: center;
  }

  .login-route-loading__fields {
    min-height: 284px;
    gap: 20px;
  }

  .login-route-loading__mobile-themes {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 12px 22px 16px;
    border-top: 1px solid var(--qms-hairline);
    background: var(--qms-bg-subtle);
  }

  .login-route-loading__mobile-themes .login-route-loading__stage-label,
  .login-route-loading__mobile-themes .login-route-loading__dot {
    background: var(--qms-bg-grouped);
  }

  .login-route-loading__dots {
    gap: 0;
  }

  .login-route-loading__dot {
    width: 44px;
    height: 44px;
    padding: 8px;
  }
}

@media (pointer: coarse) {
  .login-route-loading__dots {
    gap: 0;
  }

  .login-route-loading__dot {
    width: 44px;
    height: 44px;
    padding: 8px;
  }
}

@media (pointer: coarse) and (min-width: 769px) and (max-width: 860px) {
  .login-route-loading__stage-footer {
    flex-direction: column;
    align-items: flex-end;
    gap: 4px;
  }
}

@media (max-width: 480px) {
  .login-route-loading {
    padding: max(12px, env(safe-area-inset-top, 0px)) max(12px, env(safe-area-inset-right, 0px))
      max(12px, env(safe-area-inset-bottom, 0px)) max(12px, env(safe-area-inset-left, 0px));
  }

  .login-route-loading__form {
    padding: 24px 16px 18px;
  }

  .login-route-loading__mobile-themes {
    padding: 12px 16px 14px;
  }
}

/* 与 AppLogin.vue 同步的登录卡局部防折行断点 */
@media (max-width: 400px) {
  .login-route-loading__mobile-themes {
    flex-direction: column;
    align-items: center;
    gap: 8px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .login-route-loading,
  .login-route-loading__form {
    animation: none;
  }
}
</style>
