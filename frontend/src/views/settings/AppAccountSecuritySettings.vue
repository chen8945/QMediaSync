<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useDeviceType } from '@/composables/useDeviceType'
import PageHeader from '@/components/common/PageHeader.vue'
import AppUserSettings from './tabs/AppUserSettings.vue'
import LoginSessions from './tabs/LoginSessions.vue'
import AppApiKeys from './tabs/AppApiKeys.vue'
import AppAccessSecuritySettings from './tabs/AppAccessSecuritySettings.vue'

type AccountSecurityTab = 'security' | 'sessions' | 'api-keys' | 'access'

const tabOptions: Array<{ label: string; value: AccountSecurityTab }> = [
  { label: '密码与验证', value: 'security' },
  { label: '登录设备', value: 'sessions' },
  { label: 'API Key', value: 'api-keys' },
  { label: '访问与代理', value: 'access' },
]

const isAccountSecurityTab = (value: string | number | boolean): value is AccountSecurityTab =>
  value === 'security' || value === 'sessions' || value === 'api-keys' || value === 'access'

const route = useRoute()
const router = useRouter()
const { isMobile } = useDeviceType()

const activeTab = computed<AccountSecurityTab>(() => {
  const hash = route.hash.replace(/^#/, '')
  return isAccountSecurityTab(hash) ? hash : 'security'
})

const visited = reactive(new Set<AccountSecurityTab>())
watch(activeTab, (tab) => visited.add(tab), { immediate: true })

const selectTab = (tab: string | number | boolean) => {
  if (isAccountSecurityTab(tab)) {
    void router.replace({ path: route.path, query: route.query, hash: `#${tab}` })
  }
}
</script>

<template>
  <div class="main-content-container account-security-content">
    <PageHeader>
      <template #actions>
        <el-segmented
          class="account-security-tabs qms-segmented--natural"
          :model-value="activeTab"
          :options="tabOptions"
          :size="isMobile ? 'small' : 'default'"
          :block="isMobile"
          aria-label="账号与安全分组"
          @change="selectTab"
        />
      </template>
    </PageHeader>

    <div class="account-security-panels">
      <div
        v-if="visited.has('security')"
        v-show="activeTab === 'security'"
        class="settings-tab-panel"
      >
        <AppUserSettings :embedded="true" :active="activeTab === 'security'" />
      </div>
      <div
        v-if="visited.has('sessions')"
        v-show="activeTab === 'sessions'"
        class="settings-tab-panel"
      >
        <LoginSessions :embedded="true" />
      </div>
      <div
        v-if="visited.has('api-keys')"
        v-show="activeTab === 'api-keys'"
        class="settings-tab-panel"
      >
        <AppApiKeys :embedded="true" />
      </div>
      <div v-if="visited.has('access')" v-show="activeTab === 'access'" class="settings-tab-panel">
        <AppAccessSecuritySettings :embedded="true" :active="activeTab === 'access'" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.account-security-content,
.account-security-panels,
.settings-tab-panel {
  min-width: 0;
}

@media (max-width: 768px) {
  .account-security-content :deep(.account-security-tabs) {
    width: 100%;
  }
}
</style>
