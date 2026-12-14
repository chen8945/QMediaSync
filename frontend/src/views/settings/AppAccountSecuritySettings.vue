<script setup lang="ts">
import SettingsTabShell from '@/components/common/SettingsTabShell.vue'
import type { HashTabItem } from '@/composables/useHashTabs'
import AppUserSettings from './tabs/AppUserSettings.vue'
import LoginSessions from './tabs/LoginSessions.vue'
import AppApiKeys from './tabs/AppApiKeys.vue'
import AppAccessSecuritySettings from './tabs/AppAccessSecuritySettings.vue'

type AccountSecurityTab = 'security' | 'sessions' | 'api-keys' | 'access'

const tabOptions: readonly HashTabItem<AccountSecurityTab>[] = [
  { label: '密码与验证', value: 'security' },
  { label: '登录设备', value: 'sessions' },
  { label: 'API Key', value: 'api-keys' },
  { label: '访问与代理', value: 'access' },
]
</script>

<template>
  <SettingsTabShell
    class="account-security-content"
    :tabs="tabOptions"
    default-tab="security"
    tabs-aria-label="账号与安全分组"
  >
    <template #security="{ active }">
      <AppUserSettings :embedded="true" :active="active" />
    </template>
    <template #sessions>
      <LoginSessions :embedded="true" />
    </template>
    <template #api-keys>
      <AppApiKeys :embedded="true" />
    </template>
    <template #access="{ active }">
      <AppAccessSecuritySettings :embedded="true" :active="active" />
    </template>
  </SettingsTabShell>
</template>
