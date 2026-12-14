<script setup lang="ts">
import { defineAsyncComponent, ref, useTemplateRef } from 'vue'
import { Document, InfoFilled } from '@element-plus/icons-vue'
import PageHeader from '@/components/common/PageHeader.vue'
import VersionManager from '@/components/dashboard/VersionManager.vue'
import QueueStatsCard from '@/components/dashboard/QueueStatsCard.vue'
import AnnouncementCard from '@/components/dashboard/AnnouncementCard.vue'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'

const HourlyStatsChart = defineAsyncComponent(
  () => import('@/components/dashboard/HourlyStatsChart.vue'),
)
const AppLogViewer = defineAsyncComponent(() => import('@/components/log/AppLogViewer.vue'))

const { mobileHeaderTarget } = useMobileHeaderAction()
const showLogDialog = ref(false)
const logViewerRef = useTemplateRef<{ disconnect?: () => void }>('logViewerRef')

const handleLogDialogClose = () => {
  logViewerRef.value?.disconnect?.()
}
</script>

<template>
  <div class="home-container">
    <PageHeader class="home-page-header">
      <template v-if="!mobileHeaderTarget" #actions>
        <div class="home-header__actions">
          <el-button
            type="primary"
            class="home-log-button"
            :icon="Document"
            @click="showLogDialog = true"
          >
            运行日志
          </el-button>
        </div>
      </template>
    </PageHeader>

    <Teleport v-if="mobileHeaderTarget" :to="mobileHeaderTarget">
      <button
        type="button"
        class="qms-mobile-header-action"
        aria-label="运行日志"
        @click="showLogDialog = true"
      >
        <el-icon :size="14" aria-hidden="true">
          <Document />
        </el-icon>
        <span>日志</span>
      </button>
    </Teleport>

    <AnnouncementCard />

    <div class="bento-grid-host">
      <div class="bento-grid">
        <div class="bento-left">
          <QueueStatsCard />
          <VersionManager class="bento-version-card" />
        </div>
        <HourlyStatsChart class="bento-chart-card" />
      </div>
    </div>

    <section class="qms-card qms-usage-tips notice-card" aria-label="使用提示">
      <div class="notice-card-header">
        <span class="notice-header-icon" aria-hidden="true">
          <el-icon><InfoFilled /></el-icon>
        </span>
        <h2 class="notice-card-title">使用提示</h2>
      </div>
      <div class="qms-grouped-list notice-list">
        <div class="qms-grouped-row notice-item notice-important">
          <span class="notice-number">1</span>
          <span>115 开放平台有频率限制，高频扫描可能触发限流，请按需开启定时任务。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">2</span>
          <span>播放、下载与媒体提取等操作的总并发建议控制在 5 以内。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">3</span>
          <span>建议将神医助手线程数设置为 1 或 2。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">4</span>
          <span>刮削整理与 STRM 同步互不干扰，可在同步目录中按需关联触发。</span>
        </div>
        <div class="qms-grouped-row notice-item">
          <span class="notice-number">5</span>
          <span>
            遇到问题请在
            <a
              href="https://github.com/chen8945/QMediaSync"
              target="_blank"
              rel="noopener noreferrer"
              >GitHub</a
            >
            提交 Issue。
          </span>
        </div>
      </div>
    </section>

    <!-- 日志查看弹窗 -->
    <el-dialog
      v-model="showLogDialog"
      title="运行日志"
      class="log-dialog"
      :fullscreen="true"
      :close-on-click-modal="true"
      :close-on-press-escape="true"
      :show-close="true"
      :destroy-on-close="true"
      @close="handleLogDialogClose"
    >
      <div class="log-dialog-content">
        <AppLogViewer
          v-if="showLogDialog"
          ref="logViewerRef"
          log-path="app.log"
          :is-real-time="true"
          fullscreen
        />
      </div>
    </el-dialog>
  </div>
</template>

<style scoped>
.home-container {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 20px;
  padding: 0;
}

.home-page-header {
  margin-bottom: 0;
}

.home-header__actions {
  display: flex;
  align-items: center;
  flex: 0 0 auto;
  gap: 10px;
}

.home-log-button {
  min-width: 108px;
  font-weight: 500;
}

.bento-grid-host {
  container-type: inline-size;
  container-name: home-bento;
  width: 100%;
}

.bento-grid {
  display: grid;
  grid-template-columns: minmax(290px, 320px) minmax(0, 1fr);
  gap: 20px;
  align-items: stretch;
}

.bento-left {
  display: flex;
  flex-direction: column;
  gap: 20px;
  min-width: 0;
}

.bento-version-card {
  flex: 1 1 auto;
}

.bento-chart-card {
  height: 100%;
}

.notice-card {
  padding: 20px;
}

.notice-card-header {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 14px;
}

.notice-header-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 16px;
  flex-shrink: 0;
}

.notice-card-title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.notice-list {
  display: flex;
  flex-direction: column;
}

.notice-item {
  justify-content: flex-start;
  align-items: flex-start;
  gap: 10px;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-regular, var(--el-text-color-regular));
  line-height: 1.55;
}

.notice-item.notice-important {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
  font-weight: 500;
}

.notice-number {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  box-sizing: border-box;
  width: 20px;
  height: 20px;
  padding: 0;
  margin-top: 1px;
  background: var(--qms-bg-surface, var(--el-bg-color));
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  border-radius: 50%;
  font-family: var(--qms-font-sans);
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1;
  font-weight: 600;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  flex-shrink: 0;
}

.notice-item.notice-important .notice-number {
  background: var(--qms-danger, var(--el-color-danger));
  border-color: transparent;
  color: var(--qms-on-danger, var(--el-color-white));
}

.notice-item a {
  color: var(--qms-brand, var(--el-color-primary));
  text-decoration: none;
  font-weight: 500;
}

.notice-item a:hover {
  text-decoration: underline;
}

.log-dialog-content {
  flex: 1 1 auto;
  min-height: 0;
  width: 100%;
  display: flex;
  flex-direction: column;
}

:global(.el-dialog.is-fullscreen.log-dialog) {
  display: flex;
  flex-direction: column;
  height: 100vh;
  height: 100dvh;
  max-height: 100dvh;
  padding: 0;
  overflow: hidden;
  border: 0;
  border-radius: 0;
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__header) {
  flex: 0 0 auto;
  padding: 12px 20px;
  margin: 0;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 12px 16px 16px;
  overflow: hidden;
}

/* 按内容区实际宽度而非视口宽度折叠双列布局，确保侧栏折叠时充分利用可用空间。 */
@container home-bento (max-width: 720px) {
  .bento-grid {
    grid-template-columns: 1fr;
  }

  .bento-version-card {
    flex: initial;
  }
}

@media (max-width: 768px) {
  .home-container {
    gap: 14px;
  }

  .bento-grid,
  .bento-left {
    gap: 14px;
  }

  .notice-card {
    padding: 16px;
  }

  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
    padding: 8px 10px 10px;
  }
}
</style>
