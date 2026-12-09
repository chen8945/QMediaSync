<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>备份设置</h1>
      <p>配置数据库自动备份策略与恢复入口</p>
    </div>
    <div class="console-actions">
      <RouterLink class="console-btn" to="/database/backup/records">备份记录</RouterLink>
      <RouterLink class="console-btn primary" to="/database/backup/restore">备份恢复</RouterLink>
    </div>
  </div>

  <section class="console-stats">
    <div class="console-card console-stat">
      <div class="console-stat-k">自动备份</div>
      <div class="console-stat-v">{{ configForm.backup_enabled ? '已启用' : '已停用' }}</div>
      <div class="console-stat-s">按定时策略执行</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">备份总数</div>
      <div class="console-stat-v">{{ backupTotal }}</div>
      <div class="console-stat-s">来自备份记录接口</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">最近备份</div>
      <div class="console-stat-v latest-backup">{{ latestBackupTime }}</div>
      <div class="console-stat-s">{{ latestBackupStatus }}</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">保留策略</div>
      <div class="console-stat-v retention">{{ configForm.backup_retention }} 天</div>
      <div class="console-stat-s">最多 {{ configForm.backup_max_count }} 个备份</div>
    </div>
  </section>

  <section class="console-mid-grid console-mid-grid--compact">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">备份配置</div>
          <div class="console-panel-sub">修改后点击底部保存配置</div>
        </div>
      </div>
      <div class="backup-config-body">
        <el-form
          :model="configForm"
          label-width="120px"
          :label-position="isMobile ? 'top' : 'left'"
          hide-required-asterisk
        >
          <el-form-item label="启用自动备份">
            <el-switch v-model="configForm.backup_enabled" :active-value="1" :inactive-value="0" />
          </el-form-item>

          <el-form-item label="定时策略" required class="backup-cron-field">
            <cron-selector
              v-model="configForm.backup_cron"
              v-model:custom-value="backupCustomCron"
            />
            <div v-if="cronTimes.length > 0" class="cron-next-times">
              <p><strong>下 5 次执行时间：</strong></p>
              <div v-loading="cronTimesLoading" class="cron-times-list">
                <div v-for="(time, index) in cronTimes" :key="index" class="cron-time-item">
                  <el-tag type="info" size="small">{{ time }}</el-tag>
                </div>
              </div>
            </div>
          </el-form-item>

          <el-form-item label="保留天数" required>
            <el-input-number
              v-model="configForm.backup_retention"
              :min="1"
              :max="365"
              controls-position="right"
            />
            <span class="backup-settings-unit">天</span>
          </el-form-item>

          <el-form-item label="最大备份数" required>
            <el-input-number
              v-model="configForm.backup_max_count"
              :min="1"
              :max="100"
              controls-position="right"
            />
            <span class="backup-settings-unit">个</span>
          </el-form-item>

          <el-form-item class="backup-settings-actions">
            <el-button type="primary" :icon="Check" :loading="configSaving" @click="saveConfig">
              保存配置
            </el-button>
          </el-form-item>
        </el-form>
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">运行状态与入口</div>
          <div class="console-panel-sub">来自备份服务状态接口</div>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-mini-stat">
          <span>当前状态</span><b>{{ statusLabel }}</b>
        </div>
        <div class="console-mini-stat">
          <span>任务描述</span><b>{{ backupStatus?.desc || '—' }}</b>
        </div>
        <div class="console-mini-stat">
          <span>最近进度</span><b>{{ progressText }}</b>
        </div>
        <div class="console-mini-stat">
          <span>错误信息</span><b>{{ backupStatus?.error_msg || '无' }}</b>
        </div>
      </div>
      <div class="console-side-block backup-shortcuts">
        <RouterLink class="console-btn" to="/database/backup/records">查看备份记录</RouterLink>
        <RouterLink class="console-btn" to="/database/backup/restore">从备份恢复</RouterLink>
        <RouterLink class="console-btn" to="/database/repair">数据库修复</RouterLink>
      </div>
      <div class="console-side-block">
        <el-alert
          title="重要提示：当前备份与恢复功能仍在完善，建议同时使用外部方式备份重要数据；后续将持续完善。"
          type="warning"
          :closable="false"
        />
      </div>
    </div>
  </section>

  <section class="console-card console-panel console-log-panel">
    <div class="console-panel-head">
      <div>
        <div class="console-panel-title">最近备份</div>
        <div class="console-panel-sub">最近 3 条备份记录</div>
      </div>
      <RouterLink class="console-link" to="/database/backup/records">查看全部 ›</RouterLink>
    </div>
    <ConsoleEmpty v-if="!recentBackups.length" text="暂无备份记录" />
    <div v-for="item in recentBackups" :key="item.id" class="backup-recent-row">
      <span class="backup-recent-time">{{ formatTime(item.created_at) }}</span>
      <span class="backup-recent-name">{{ item.created_reason || item.file_path }}</span>
      <span class="backup-recent-size">{{ formatBackupSize(item.file_size) }}</span>
      <span class="console-status" :class="item.status === 'completed' ? 'done' : 'failed'">
        {{ item.status === 'completed' ? '成功' : item.status }}
      </span>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { Check } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { useHttpClient } from '@/http/client'
import * as backupAPI from '@/api/backup'
import type { BackupStatusResponse } from '@/api/backup'
import type { BackupRecordListItem } from '@/types/backup'
import { fetchCronTimes, systemSettingsPublicMessages } from '@/api/systemSettings'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { useDeviceType } from '@/composables/useDeviceType'
import { formatTime } from '@/utils/timeUtils'
import CronSelector from '@/components/common/CronSelector.vue'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'

const http = useHttpClient()
const { isMobile } = useDeviceType()

const configForm = reactive({
  backup_enabled: 1 as 0 | 1,
  backup_cron: '0 3 * * *',
  backup_retention: 7,
  backup_max_count: 10,
  backup_compress: 1 as 0 | 1,
})

const configSaving = ref(false)
const cronTimes = ref<(string | number)[]>([])
const cronTimesLoading = ref(false)
const backupCustomCron = shallowRef('')
const backupStatus = shallowRef<BackupStatusResponse | null>(null)
const recentBackups = ref<BackupRecordListItem[]>([])
const backupTotal = ref(0)

const statusLabel = computed(() => {
  const status = backupStatus.value
  if (!status) return '未知'
  const state = backupAPI.getBackupTaskStatus(status)
  return { running: '运行中', completed: '上次成功', failed: '失败', unknown: '空闲' }[state]
})

const progressText = computed(() => {
  const status = backupStatus.value
  if (!status) return '—'
  return `${status.count ?? 0} / ${status.total ?? 0}`
})

const latestBackup = computed(() => recentBackups.value[0] ?? null)
const latestBackupTime = computed(() =>
  latestBackup.value ? formatTime(latestBackup.value.created_at) : '—',
)
const latestBackupStatus = computed(() =>
  latestBackup.value
    ? `${latestBackup.value.backup_type} · ${latestBackup.value.status}`
    : '暂无记录',
)

const formatBackupSize = (size: number) => {
  if (!size) return '—'
  if (size < 1024) return `${size} B`
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`
  return `${(size / 1024 / 1024).toFixed(1)} MB`
}

const reportError = (error: unknown, fallbackMessage: string) => {
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage,
    publicMessages: { ...backupAPI.backupPublicMessages, ...systemSettingsPublicMessages },
  })
}

const loadBackupConfig = async () => {
  try {
    const config = await backupAPI.fetchBackupConfig(http)
    if (config) {
      const cronExpression = config.backup_cron || '0 3 * * *'
      const cronChanged = configForm.backup_cron !== cronExpression

      Object.assign(configForm, {
        backup_enabled: config.backup_enabled,
        backup_cron: cronExpression,
        backup_retention: config.backup_retention,
        backup_max_count: config.backup_max_count,
        backup_compress: config.backup_compress,
      })
      backupCustomCron.value = cronExpression
      if (!cronChanged) {
        await loadCronTimes()
      }
    }
  } catch (error: unknown) {
    reportError(error, '加载备份配置失败')
  }
}

const loadBackupOverview = async () => {
  const [statusResult, recordsResult] = await Promise.allSettled([
    backupAPI.fetchBackupStatus(http),
    backupAPI.fetchBackupRecords(http, { page: 1, page_size: 3, type: '' }),
  ])
  if (statusResult.status === 'fulfilled') backupStatus.value = statusResult.value
  else reportError(statusResult.reason, '加载备份状态失败')
  if (recordsResult.status === 'fulfilled') {
    recentBackups.value = recordsResult.value.list
    backupTotal.value = recordsResult.value.total
  } else reportError(recordsResult.reason, '加载备份记录失败')
}

const saveConfig = async () => {
  configSaving.value = true
  try {
    const result = await backupAPI.saveBackupConfig(http, configForm)
    if (result.warnings.length)
      ElMessage.warning([result.message?.trim(), ...result.warnings].filter(Boolean).join('；'))
    else ElMessage.success(result.message?.trim() || '备份配置保存成功')
    await loadCronTimes()
  } catch (error: unknown) {
    reportError(error, '保存备份配置失败')
  } finally {
    configSaving.value = false
  }
}

const loadCronTimes = async () => {
  if (!configForm.backup_cron) {
    cronTimes.value = []
    return
  }

  try {
    cronTimesLoading.value = true
    cronTimes.value = await fetchCronTimes(http, configForm.backup_cron)
  } catch (error) {
    reportError(error, '查询 Cron 执行时间失败')
    cronTimes.value = []
  } finally {
    cronTimesLoading.value = false
  }
}

watch(
  () => configForm.backup_cron,
  (newCron) => {
    if (newCron && newCron.trim()) {
      loadCronTimes()
    } else {
      cronTimes.value = []
    }
  },
)

onMounted(() => {
  loadBackupConfig()
  loadBackupOverview()
})
</script>

<style scoped>
.backup-config-body {
  padding: 14px 20px 0;
}

.latest-backup,
.retention {
  font-size: var(--c-font-4);
}

.console-stat-v.latest-backup {
  font-size: var(--c-font-3);
}

.backup-shortcuts {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.cron-next-times {
  margin-top: 12px;
  padding: 12px;
  background-color: var(--el-fill-color-light);
  border-radius: 4px;
}

.backup-settings-unit {
  margin-left: 8px;
  color: var(--c-muted);
}

.backup-cron-field :deep(.el-form-item__content) {
  max-width: 720px;
}

.cron-next-times p {
  margin: 0 0 8px 0;
  color: var(--el-text-color-regular);
}

.cron-times-list {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.cron-time-item {
  display: inline-flex;
}

.backup-settings-actions :deep(.el-form-item__content) {
  margin-left: 0 !important;
}

.backup-recent-row {
  display: grid;
  grid-template-columns: 116px minmax(0, 1fr) 92px 72px;
  align-items: center;
  gap: 12px;
  padding: 9px 20px;
  border-bottom: 1px solid var(--c-border-soft);
  font-size: var(--c-font-1);
}

.backup-recent-time,
.backup-recent-size {
  color: var(--c-muted);
}

.backup-recent-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--c-text);
}

@media (max-width: 768px) {
  .backup-recent-row {
    grid-template-columns: 108px minmax(0, 1fr) 64px;
  }

  .backup-recent-size {
    display: none;
  }

  .backup-cron-field :deep(.el-form-item__content) {
    max-width: none;
  }
}
</style>
