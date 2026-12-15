<script setup lang="ts">
import { computed } from 'vue'
import { CircleCheckFilled, Guide } from '@element-plus/icons-vue'
import type { DashboardOnboardingSummary } from '@/api/dashboard'

const props = withDefaults(
  defineProps<{
    onboarding: DashboardOnboardingSummary | null
    forceShow?: boolean
  }>(),
  {
    forceShow: false,
  },
)

const emit = defineEmits<{
  navigate: [path: string]
  dismiss: []
}>()

interface OnboardingStep {
  key: string
  title: string
  description: string
  done: boolean
  actionLabel: string
  routePath: string
}

const isVisible = computed(() =>
  Boolean(props.onboarding?.available && (props.forceShow || !props.onboarding.all_done)),
)

const steps = computed<OnboardingStep[]>(() => {
  const state = props.onboarding
  if (!state) return []
  return [
    {
      key: 'account',
      title: '添加网盘账号',
      description: '绑定 115、百度网盘或 OpenList 账号并完成授权',
      done: state.has_account,
      actionLabel: '去添加',
      routePath: '/accounts',
    },
    {
      key: 'sync-path',
      title: '新建同步目录',
      description: '选择需要生成 STRM 的源目录与本地目标路径',
      done: state.has_sync_path,
      actionLabel: '去创建',
      routePath: '/sync-directories',
    },
    {
      key: 'strm-media',
      title: '配置 STRM 或媒体服务器',
      description: '设置播放地址、过滤规则或关联 Emby / Jellyfin',
      done: state.has_strm_or_media_library,
      actionLabel: '去配置',
      routePath: '/settings/strm',
    },
    {
      key: 'first-sync',
      title: '运行首次同步',
      description: '启动一次 STRM 同步任务，验证目录与直链生成',
      done: state.has_completed_sync,
      actionLabel: '去同步',
      routePath: '/sync-directories',
    },
  ]
})

const completedCount = computed(() => steps.value.filter((step) => step.done).length)
const progressScale = computed(() =>
  steps.value.length > 0 ? completedCount.value / steps.value.length : 0,
)
</script>

<template>
  <section v-if="isVisible" class="qms-card onboarding-card" aria-label="快速上手清单">
    <header class="onboarding-header">
      <div class="onboarding-title-wrap">
        <span class="onboarding-icon" aria-hidden="true">
          <el-icon><Guide /></el-icon>
        </span>
        <div class="onboarding-copy">
          <h2 class="onboarding-title">快速上手</h2>
          <p class="onboarding-subtitle qms-tabular">
            <template v-if="onboarding?.all_done">
              已完成全部 {{ steps.length }} 步，可随时收起或通过「自定义布局」再次查看
            </template>
            <template v-else>
              已完成 {{ completedCount }} / {{ steps.length }} 步，完成后本清单将自动收起
            </template>
          </p>
        </div>
      </div>
      <div class="onboarding-header-right">
        <div
          class="onboarding-progress"
          role="progressbar"
          :aria-valuenow="completedCount"
          aria-valuemin="0"
          :aria-valuemax="steps.length"
        >
          <div class="onboarding-progress-track">
            <div
              class="onboarding-progress-fill"
              :style="{ transform: `scaleX(${progressScale})` }"
            />
          </div>
        </div>
        <el-button
          link
          size="small"
          class="onboarding-dismiss-btn"
          @click="emit('dismiss')"
        >
          {{ onboarding?.all_done ? '收起' : '跳过引导' }}
        </el-button>
      </div>
    </header>

    <ol class="onboarding-steps">
      <li
        v-for="(step, index) in steps"
        :key="step.key"
        class="onboarding-step"
        :class="{ 'is-done': step.done }"
      >
        <span class="step-badge" aria-hidden="true">
          <el-icon v-if="step.done"><CircleCheckFilled /></el-icon>
          <span v-else>{{ index + 1 }}</span>
        </span>
        <div class="step-body">
          <div class="step-title">{{ step.title }}</div>
          <div class="step-desc">{{ step.description }}</div>
        </div>
        <div class="step-action">
          <el-tag v-if="step.done" type="success" size="small" effect="light">已完成</el-tag>
          <el-button
            v-else
            size="small"
            type="primary"
            plain
            @click="emit('navigate', step.routePath)"
          >
            {{ step.actionLabel }}
          </el-button>
        </div>
      </li>
    </ol>
  </section>
</template>

<style scoped>
.onboarding-card {
  padding: 16px 18px;
}

.onboarding-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px 16px;
  margin-bottom: 12px;
}

.onboarding-title-wrap {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.onboarding-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 17px;
  flex-shrink: 0;
}

.onboarding-copy {
  min-width: 0;
}

.onboarding-title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  line-height: 1.3;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.onboarding-subtitle {
  margin: 2px 0 0;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.onboarding-header-right {
  display: inline-flex;
  align-items: center;
  gap: 12px;
  flex-shrink: 0;
}

.onboarding-progress {
  width: 140px;
  flex-shrink: 0;
}

.onboarding-dismiss-btn {
  padding: 0;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.onboarding-progress-track {
  height: 6px;
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  overflow: hidden;
}

.onboarding-progress-fill {
  height: 100%;
  width: 100%;
  transform-origin: left center;
  border-radius: inherit;
  background: var(--qms-brand, var(--el-color-primary));
  transition: transform var(--qms-duration-base) var(--qms-ease-out);
}

.onboarding-steps {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.onboarding-step {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 12px 14px;
  border-radius: var(--qms-radius-inner, 12px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  min-width: 0;
}

.onboarding-step.is-done {
  opacity: 0.78;
}

.step-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border-radius: 50%;
  background: var(--qms-bg-surface, var(--el-bg-color));
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 600;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  flex-shrink: 0;
}

.onboarding-step.is-done .step-badge {
  background: var(--qms-success-soft, var(--el-color-success-light-9));
  border-color: transparent;
  color: var(--qms-success, var(--el-color-success));
  font-size: 16px;
}

.step-body {
  flex: 1 1 auto;
  min-width: 0;
}

.step-title {
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  line-height: 1.35;
}

.step-desc {
  margin-top: 2px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  line-height: 1.4;
}

.step-action {
  flex-shrink: 0;
}

@media (max-width: 768px) {
  .onboarding-card {
    padding: 14px 16px;
  }

  .onboarding-header-right {
    width: 100%;
  }

  .onboarding-progress {
    flex: 1 1 auto;
    width: auto;
    min-width: 0;
  }

  .onboarding-steps {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 480px) {
  .onboarding-step {
    align-items: flex-start;
    flex-wrap: wrap;
  }

  .step-action {
    width: 100%;
    display: flex;
    justify-content: flex-end;
  }
}
</style>
