<script setup lang="ts">
import { ref } from 'vue'
import { ElMessage } from 'element-plus'
import { repairDatabase as requestDatabaseRepair } from '@/api/systemMaintenance'
import { useHttpClient } from '@/http/client'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import PageHeader from '@/components/common/PageHeader.vue'

const http = useHttpClient()
const loading = ref(false)

const repairDatabase = async () => {
  try {
    loading.value = true
    const result = await requestDatabaseRepair(http)
    if (result.warnings.length)
      ElMessage.warning([result.message?.trim(), ...result.warnings].filter(Boolean).join('；'))
    else ElMessage.success(result.message?.trim() || '数据库修复成功')
  } catch (error) {
    notifyHttpError(error, '数据库修复失败：', {
      fallbackMessage: '数据库修复失败',
    })
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="main-content-container database-repair-container">
    <PageHeader />

    <div class="section-card qms-card">
      <div class="repair-content">
        <p class="repair-description">
          本操作会补齐缺失的数据表、字段和索引，不会删除已存在的表和数据；PostgreSQL
          会同步检查并修复主键序列。如果有以下问题：<br />
          日志错误提示：SQL logic error: no such table: 表名 <br />
          日志错误提示：pg duplicate key value violates unique constraint "表名_pkey" <br />
          <br />

          都可以执行修复数据库来解决问题。
        </p>
        <el-button type="warning" size="large" :loading="loading" @click="repairDatabase" round>
          {{ loading ? '修复中…' : '修复数据库' }}
        </el-button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.database-repair-container {
  width: 100%;
  max-width: 820px;
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.database-repair-container :deep(.qms-page-header) {
  margin-bottom: 0;
}

.section-card {
  background: var(--qms-bg-surface);
  border-radius: var(--qms-radius-card);
  padding: 24px;
  box-shadow: var(--qms-shadow-card);
  border: 1px solid var(--qms-border-subtle);
}

.repair-content {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 20px;
  padding: 20px 12px;
}

.repair-description {
  font-size: 13.5px;
  color: var(--qms-text-regular);
  text-align: left;
  margin: 0;
  line-height: 1.7;
}

@media (max-width: 768px) {
  .section-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }
}
</style>
