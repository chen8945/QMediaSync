<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { repairDatabase as requestDatabaseRepair } from '@/api/systemMaintenance'
import { useHttpClient } from '@/http/client'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import PageHeader from '@/components/common/PageHeader.vue'

const http = useHttpClient()
const loading = ref(false)
let mounted = true

onBeforeUnmount(() => {
  mounted = false
  loading.value = false
})

const repairDatabase = async () => {
  if (!mounted || loading.value) return
  try {
    loading.value = true
    const result = await requestDatabaseRepair(http)
    if (!mounted) return
    showOperationResult(result, '数据库修复成功', { includeFallbackWithWarnings: false })
  } catch (error) {
    if (!mounted) return
    notifyHttpError(error, '数据库修复失败：', {
      fallbackMessage: '数据库修复失败',
    })
  } finally {
    if (mounted) {
      loading.value = false
    }
  }
}
</script>

<template>
  <div class="main-content-container database-repair-container">
    <PageHeader />

    <section class="qms-card repair-card">
      <div class="repair-body">
        <p class="repair-description">
          本操作会补齐缺失的数据表、字段和索引，不会删除已存在的表和数据；PostgreSQL
          会同步检查并修复主键序列。当日志出现以下报错时，可执行修复数据库来解决：
        </p>

        <ul class="qms-grouped-list repair-error-list">
          <li class="qms-grouped-row repair-error-row">
            <span class="repair-error-label">SQLite 缺表</span>
            <code class="repair-error-code qms-mono">SQL logic error: no such table: 表名</code>
          </li>
          <li class="qms-grouped-row repair-error-row">
            <span class="repair-error-label">PostgreSQL 序列冲突</span>
            <code class="repair-error-code qms-mono">
              pg duplicate key value violates unique constraint "表名_pkey"
            </code>
          </li>
        </ul>
      </div>

      <div class="repair-footer">
        <el-button type="warning" :loading="loading" :disabled="loading" @click="repairDatabase">
          {{ loading ? '修复中…' : '修复数据库' }}
        </el-button>
      </div>
    </section>
  </div>
</template>

<style scoped>
.database-repair-container {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.database-repair-container :deep(.qms-page-header) {
  margin-bottom: 0;
}

.repair-card {
  overflow: hidden;
}

.repair-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 20px 22px;
}

.repair-description {
  margin: 0;
  font-size: var(--qms-font-size-body, 14px);
  line-height: 1.65;
  color: var(--qms-text-regular);
}

.repair-error-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.repair-error-row {
  flex-wrap: nowrap;
  align-items: baseline;
  justify-content: flex-start;
  gap: 6px 12px;
}

.repair-error-label {
  flex-shrink: 0;
  min-width: 136px;
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 500;
  color: var(--qms-text-secondary);
}

.repair-error-code {
  min-width: 0;
  padding: 2px 7px;
  border-radius: 6px;
  background: var(--qms-code-bg);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-micro, 12px);
  overflow-wrap: anywhere;
}

.repair-footer {
  display: flex;
  align-items: center;
  justify-content: flex-start;
  padding: 14px 22px;
  border-top: 1px solid var(--qms-hairline);
}

@media (max-width: 768px) {
  .repair-error-row {
    flex-wrap: wrap;
  }

  .repair-error-label {
    min-width: auto;
  }

  .repair-body {
    padding: 16px;
  }

  .repair-footer {
    padding: 12px 16px;
  }
}
</style>
