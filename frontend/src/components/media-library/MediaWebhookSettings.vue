<script setup lang="ts">
import { computed } from 'vue'
import { Link } from '@element-plus/icons-vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import { SERVER_URL } from '@/constants/http'
import type { MediaServerType } from '@/api/mediaLibrary'

const props = defineProps<{
  serverType: MediaServerType
  productName: string
  disabled: boolean
}>()
const auth = defineModel<number>('auth', { required: true })
const notification = defineModel<number>('notification', { required: true })
const overview = defineModel<number>('overview', { required: true })
const progress = defineModel<number>('progress', { required: true })
const webhookUrl = computed(
  () =>
    `${SERVER_URL === '/api' ? window.location.origin : SERVER_URL.replace(/\/api$/, '')}/${props.serverType}/webhook`,
)
</script>

<template>
  <SettingSection
    class="webhook-section"
    title="通知链接配置"
    :description="`连接 ${productName} 与 QMediaSync`"
  >
    <SettingRow layout="stacked" :label="`${productName} 通知链接`">
      <el-input
        :model-value="webhookUrl"
        readonly
        spellcheck="false"
        :aria-label="`${productName} 通知链接`"
        :prefix-icon="Link"
        class="setting-url-input qms-mono"
      >
        <template #append>
          <CopyTextButton
            :text="webhookUrl"
            icon-only
            success-message="Webhook 链接已复制到剪贴板"
            size="default"
            type="default"
            :link="false"
            aria-label="复制通知链接"
          />
        </template>
      </el-input>
      <template #extra>
        <p v-if="serverType === 'jellyfin'">
          安装 Jellyfin 官方 Webhook 插件，添加 Generic Destination，将此链接设为 Webhook URL。
          使用标准 JSON 输出，并设置请求头 Content-Type:
          application/json；按需勾选媒体新增、移除和播放事件。
          提取媒体信息需要服务器中有可播放对应媒体的用户。
        </p>
        <template v-else>
          <p>
            在 Emby 通知设置中选择
            JSON（application/json），关闭“分组”（GroupItems），按需勾选媒体库、“已添加新媒体”（library.new）和“媒体已移除”（library.deleted）。
          </p>
          <p>
            不要勾选“移动”“重命名”“扫描失效”“移除媒体库”等独立事件。通知所属用户与用户事件过滤分别设置，实际操作用户须能发送所选事件。
          </p>
          <p>
            官方通知即可使用。神医助手或 MediaInfoKeeper
            只需开启“通知增强”，并加勾“媒体深度删除”（deep.delete）；请关闭插件自带的物理删除功能。
          </p>
        </template>
        <p>删除源文件由“删除时联动删除网盘文件”控制，通知开关不影响同步、提取或联动删除</p>
        <p v-if="auth" class="warning-text">
          已开启鉴权，请通过 X-API-Key 请求头或 api_key 查询参数携带 QMediaSync API Key，例如：<code
            class="qms-mono"
            >{{ webhookUrl }}?api_key=你的 API Key</code
          >。
        </p>
      </template>
    </SettingRow>

    <SettingRow label="通知链接鉴权" prop="enable_auth">
      <template #description>
        外网使用时建议开启。前往
        <router-link to="/settings/account-security#api-keys">API Key 模块</router-link>生成密钥。
      </template>
      <el-switch
        v-model="auth"
        :active-value="1"
        :inactive-value="0"
        :disabled="disabled"
        aria-label="通知链接鉴权"
      />
    </SettingRow>

    <SettingRow
      label="发送媒体通知"
      prop="enable_media_notification"
      description="只控制本服务器的通知发送，渠道和事件规则在通知渠道中统一设置"
    >
      <el-switch
        v-model="notification"
        :active-value="1"
        :inactive-value="0"
        :disabled="disabled"
        aria-label="发送媒体通知"
      />
    </SettingRow>

    <SettingRow
      label="播放通知显示剧情简介"
      prop="enable_playback_overview"
      description="显示剧情简介，超过 100 字自动截断"
    >
      <el-switch
        v-model="overview"
        :active-value="1"
        :inactive-value="0"
        :disabled="disabled"
        aria-label="播放通知显示剧情简介"
      />
    </SettingRow>

    <SettingRow
      label="播放通知显示播放进度"
      prop="enable_playback_progress"
      description="显示播放进度与总时长"
    >
      <el-switch
        v-model="progress"
        :active-value="1"
        :inactive-value="0"
        :disabled="disabled"
        aria-label="播放通知显示播放进度"
      />
    </SettingRow>
  </SettingSection>
</template>

<style scoped>
.warning-text {
  color: var(--qms-warning);
  overflow-wrap: anywhere;
}

.warning-text code {
  padding: 1px 5px;
  border-radius: var(--qms-radius-xs, 4px);
  background: var(--qms-code-bg);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-micro, 12px);
}
</style>
