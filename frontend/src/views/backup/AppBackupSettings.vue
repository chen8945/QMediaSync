<template>
  <div class="backup-settings-container">
    <PageHeader />

    <el-alert
      title="重要提示：当前备份与恢复功能仍在完善，建议同时使用外部方式备份重要数据；后续将持续完善。"
      type="warning"
      :closable="false"
      class="backup-notice-alert"
    />

    <section class="qms-card backup-settings-card">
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
          <cron-selector v-model="configForm.backup_cron" v-model:custom-value="backupCustomCron" />
          <div v-if="cronTimes.length > 0" class="cron-next-times">
            <p><strong>下 5 次执行时间：</strong></p>
            <div v-loading="cronTimesLoading" class="cron-times-list">
              <div v-for="(time, index) in cronTimes" :key="index" class="cron-time-item">
                <el-tag type="info" size="small" class="qms-tabular">{{ time }}</el-tag>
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
          <span class="field-unit">天</span>
        </el-form-item>

        <el-form-item label="最大备份数" required>
          <el-input-number
            v-model="configForm.backup_max_count"
            :min="1"
            :max="100"
            controls-position="right"
          />
          <span class="field-unit">个</span>
        </el-form-item>

        <el-form-item label-width="0" class="backup-settings-actions">
          <el-button
            type="success"
            size="large"
            :icon="Check"
            :loading="configSaving"
            @click="saveConfig"
          >
            保存配置
          </el-button>
        </el-form-item>
      </el-form>
    </section>
  </div>
</template>

<script setup lang="ts">
import { ref, reactive, onMounted, watch, shallowRef } from 'vue'
import { Check } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { useHttpClient } from '@/http/client'
import * as backupAPI from '@/api/backup'
import { fetchCronTimes, systemSettingsPublicMessages } from '@/api/systemSettings'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { useDeviceType } from '@/composables/useDeviceType'
import PageHeader from '@/components/common/PageHeader.vue'
import CronSelector from '@/components/common/CronSelector.vue'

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
})
</script>

<style scoped>
.backup-settings-container {
  max-width: 960px;
}

.backup-notice-alert {
  margin-bottom: 18px;
  border-radius: var(--qms-radius-inner);
}

.backup-settings-card {
  padding: 20px 24px;
}

.field-unit {
  margin-left: 8px;
  color: var(--qms-text-secondary);
}

.cron-next-times {
  margin-top: 12px;
  padding: 12px 14px;
  background-color: var(--qms-bg-grouped);
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
}

.backup-cron-field :deep(.el-form-item__content) {
  max-width: 720px;
}

.cron-next-times p {
  margin: 0 0 8px 0;
  font-size: 13px;
  color: var(--qms-text-secondary);
}

.cron-times-list {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.cron-time-item {
  display: inline-flex;
}

.backup-settings-actions {
  margin-bottom: 0;
}

@media (max-width: 768px) {
  .backup-settings-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }

  .backup-cron-field :deep(.el-form-item__content) {
    max-width: none;
  }
}
</style>
