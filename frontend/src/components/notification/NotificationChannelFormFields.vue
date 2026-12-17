<script setup lang="ts">
import WebhookHeadersEditor from '@/components/notification/WebhookHeadersEditor.vue'
import type { ChannelType, WebhookHeaderRow } from '@/utils/notificationUtils'

export interface NotificationChannelFormData {
  channel_name: string
  // Telegram
  bot_token: string
  chat_id: string
  // MeoW
  nickname: string
  // 通用
  endpoint: string
  // Bark
  device_key: string
  server_url: string
  sound: string
  icon: string
  // Server酱
  sc_key: string
  // Webhook
  method: string
  format: string
  template: string
  query_param: string
  auth_type: string
  auth_token: string
  auth_user: string
  auth_pass: string
  auth_header_key: string
  auth_query_key: string
  headers: WebhookHeaderRow[]
  description: string
}

const props = defineProps<{
  channelType: ChannelType | ''
  modelValue: NotificationChannelFormData
  mode?: 'create' | 'edit'
}>()

const emit = defineEmits<{
  'update:modelValue': [value: NotificationChannelFormData]
}>()

const updateField = <K extends keyof NotificationChannelFormData>(
  field: K,
  value: NotificationChannelFormData[K],
) => {
  emit('update:modelValue', {
    ...props.modelValue,
    [field]: value,
  })
}
</script>

<template>
  <el-form-item label="渠道名称" prop="channel_name" required>
    <el-input
      :model-value="modelValue.channel_name"
      placeholder="例如：运维告警群"
      @update:model-value="updateField('channel_name', $event)"
    />
  </el-form-item>

  <!-- Telegram 配置 -->
  <template v-if="channelType === 'telegram'">
    <el-form-item label="Bot Token" prop="bot_token" :required="mode !== 'edit'">
      <el-input
        :model-value="modelValue.bot_token"
        type="password"
        show-password
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="123456:ABC-DEF…"
        @update:model-value="updateField('bot_token', $event)"
      />
    </el-form-item>
    <el-form-item label="Chat ID" prop="chat_id" :required="mode !== 'edit'">
      <el-input
        :model-value="modelValue.chat_id"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono qms-tabular"
        placeholder="123456789"
        @update:model-value="updateField('chat_id', $event)"
      />
    </el-form-item>
  </template>

  <!-- MeoW 配置 -->
  <template v-if="channelType === 'meow'">
    <el-form-item label="昵称" prop="nickname" :required="mode !== 'edit'">
      <el-input
        :model-value="modelValue.nickname"
        autocomplete="off"
        :spellcheck="false"
        placeholder="my_nickname"
        @update:model-value="updateField('nickname', $event)"
      />
    </el-form-item>
    <el-form-item label="API 地址" prop="endpoint">
      <el-input
        :model-value="modelValue.endpoint"
        inputmode="url"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="http://api.chuckfang.com"
        @update:model-value="updateField('endpoint', $event)"
      />
    </el-form-item>
  </template>

  <!-- Bark 配置 -->
  <template v-if="channelType === 'bark'">
    <el-form-item label="设备密钥" prop="device_key" :required="mode !== 'edit'">
      <el-input
        :model-value="modelValue.device_key"
        type="password"
        show-password
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="your_device_key_here"
        @update:model-value="updateField('device_key', $event)"
      />
    </el-form-item>
    <el-form-item label="服务器地址" prop="server_url">
      <el-input
        :model-value="modelValue.server_url"
        inputmode="url"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="https://api.day.app"
        @update:model-value="updateField('server_url', $event)"
      />
    </el-form-item>
    <el-form-item label="通知声音" prop="sound">
      <el-input
        :model-value="modelValue.sound"
        autocomplete="off"
        :spellcheck="false"
        placeholder="alert"
        @update:model-value="updateField('sound', $event)"
      />
    </el-form-item>
    <el-form-item label="通知图标" prop="icon">
      <el-input
        :model-value="modelValue.icon"
        inputmode="url"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="https://example.com/icon.png"
        @update:model-value="updateField('icon', $event)"
      />
    </el-form-item>
  </template>

  <!-- Server酱 配置 -->
  <template v-if="channelType === 'serverchan'">
    <el-form-item label="SCKEY" prop="sc_key" :required="mode !== 'edit'">
      <el-input
        :model-value="modelValue.sc_key"
        type="password"
        show-password
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="SCU1234567890abcdef"
        @update:model-value="updateField('sc_key', $event)"
      />
    </el-form-item>
    <el-form-item label="API 地址" prop="endpoint">
      <el-input
        :model-value="modelValue.endpoint"
        inputmode="url"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="https://sc.ftqq.com"
        @update:model-value="updateField('endpoint', $event)"
      />
    </el-form-item>
  </template>

  <!-- Webhook 配置 -->
  <template v-if="channelType === 'webhook'">
    <el-form-item label="请求地址" prop="endpoint" :required="mode !== 'edit'">
      <el-input
        :model-value="modelValue.endpoint"
        inputmode="url"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="https://example.com/webhook"
        @update:model-value="updateField('endpoint', $event)"
      />
    </el-form-item>
    <el-form-item label="请求方法" prop="method" :required="mode !== 'edit'">
      <el-select
        :model-value="modelValue.method"
        class="full-width-control"
        @update:model-value="updateField('method', $event)"
      >
        <el-option label="GET" value="GET" />
        <el-option label="POST" value="POST" />
      </el-select>
    </el-form-item>
    <el-form-item
      v-if="modelValue.method === 'POST'"
      label="数据格式"
      prop="format"
      :required="mode !== 'edit'"
    >
      <el-select
        :model-value="modelValue.format"
        class="full-width-control"
        @update:model-value="updateField('format', $event)"
      >
        <el-option label="JSON" value="json" />
        <el-option label="Form" value="form" />
        <el-option label="Text" value="text" />
      </el-select>
    </el-form-item>
    <el-form-item label="消息模板" prop="template" :required="mode !== 'edit'">
      <el-input
        :model-value="modelValue.template"
        type="textarea"
        :rows="6"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="支持变量：&#123;&#123;title&#125;&#125;, &#123;&#123;content&#125;&#125;, &#123;&#123;timestamp&#125;&#125;, &#123;&#123;image&#125;&#125;"
        @update:model-value="updateField('template', $event)"
      />
      <div class="webhook-template-help">
        <div>
          <p class="webhook-help-title">支持的变量</p>
          <ul class="qms-code-example-list">
            <li class="qms-code-example-row">
              <code class="qms-mono qms-code-example-code">&#123;&#123;title&#125;&#125;</code>
              <span class="qms-code-example-desc">通知标题</span>
            </li>
            <li class="qms-code-example-row">
              <code class="qms-mono qms-code-example-code">&#123;&#123;content&#125;&#125;</code>
              <span class="qms-code-example-desc">通知内容</span>
            </li>
            <li class="qms-code-example-row">
              <code class="qms-mono qms-code-example-code">&#123;&#123;timestamp&#125;&#125;</code>
              <span class="qms-code-example-desc">时间戳</span>
            </li>
            <li class="qms-code-example-row">
              <code class="qms-mono qms-code-example-code">&#123;&#123;image&#125;&#125;</code>
              <span class="qms-code-example-desc">图片 URL（如果有）</span>
            </li>
          </ul>
        </div>
        <div>
          <p class="webhook-help-title">格式示例</p>
          <ul class="qms-code-example-list">
            <li class="qms-code-example-row">
              <span class="qms-code-example-label">POST JSON</span>
              <code class="qms-mono qms-code-example-code webhook-example-snippet">
                {"title":"&#123;&#123;title&#125;&#125;","content":"&#123;&#123;content&#125;&#125;"}
              </code>
            </li>
            <li class="qms-code-example-row">
              <span class="qms-code-example-label">POST Form</span>
              <code class="qms-mono qms-code-example-code webhook-example-snippet">
                title=&#123;&#123;title&#125;&#125;&amp;content=&#123;&#123;content&#125;&#125;
              </code>
            </li>
            <li class="qms-code-example-row">
              <span class="qms-code-example-label">GET/Text</span>
              <code class="qms-mono qms-code-example-code webhook-example-snippet">
                【&#123;&#123;title&#125;&#125;】&#123;&#123;content&#125;&#125;
              </code>
            </li>
          </ul>
        </div>
      </div>
    </el-form-item>
    <el-form-item v-if="modelValue.method === 'GET'" label="查询参数名" prop="query_param">
      <el-input
        :model-value="modelValue.query_param"
        autocomplete="off"
        :spellcheck="false"
        autocapitalize="off"
        autocorrect="off"
        class="qms-mono"
        placeholder="默认：q"
        @update:model-value="updateField('query_param', $event)"
      />
    </el-form-item>
    <el-form-item label="鉴权类型" prop="auth_type">
      <el-select
        :model-value="modelValue.auth_type"
        class="full-width-control"
        @update:model-value="updateField('auth_type', $event)"
      >
        <el-option label="无鉴权" value="none" />
        <el-option label="Bearer Token" value="bearer" />
        <el-option label="Basic Auth" value="basic" />
        <el-option label="自定义 Header" value="header" />
        <el-option label="Query 参数" value="query" />
      </el-select>
    </el-form-item>
    <template v-if="modelValue.auth_type === 'bearer' || modelValue.auth_type === 'query'">
      <el-form-item
        :label="modelValue.auth_type === 'bearer' ? 'Token' : '参数值'"
        prop="auth_token"
      >
        <el-input
          :model-value="modelValue.auth_token"
          type="password"
          show-password
          autocomplete="off"
          :spellcheck="false"
          autocapitalize="off"
          autocorrect="off"
          class="qms-mono"
          @update:model-value="updateField('auth_token', $event)"
        />
      </el-form-item>
      <el-form-item v-if="modelValue.auth_type === 'query'" label="参数名" prop="auth_query_key">
        <el-input
          :model-value="modelValue.auth_query_key"
          autocomplete="off"
          :spellcheck="false"
          autocapitalize="off"
          autocorrect="off"
          class="qms-mono"
          placeholder="例如：token"
          @update:model-value="updateField('auth_query_key', $event)"
        />
      </el-form-item>
    </template>
    <template v-if="modelValue.auth_type === 'basic'">
      <el-form-item label="用户名" prop="auth_user">
        <el-input
          :model-value="modelValue.auth_user"
          autocomplete="off"
          :spellcheck="false"
          autocapitalize="off"
          autocorrect="off"
          @update:model-value="updateField('auth_user', $event)"
        />
      </el-form-item>
      <el-form-item label="密码" prop="auth_pass">
        <el-input
          :model-value="modelValue.auth_pass"
          type="password"
          autocomplete="new-password"
          :spellcheck="false"
          show-password
          @update:model-value="updateField('auth_pass', $event)"
        />
      </el-form-item>
    </template>
    <template v-if="modelValue.auth_type === 'header'">
      <el-form-item label="Header 名称" prop="auth_header_key">
        <el-input
          :model-value="modelValue.auth_header_key"
          autocomplete="off"
          :spellcheck="false"
          autocapitalize="off"
          autocorrect="off"
          class="qms-mono"
          placeholder="例如：X-Api-Key"
          @update:model-value="updateField('auth_header_key', $event)"
        />
      </el-form-item>
      <el-form-item label="Header 值" prop="auth_token">
        <el-input
          :model-value="modelValue.auth_token"
          type="password"
          show-password
          autocomplete="off"
          :spellcheck="false"
          autocapitalize="off"
          autocorrect="off"
          class="qms-mono"
          @update:model-value="updateField('auth_token', $event)"
        />
      </el-form-item>
    </template>
    <WebhookHeadersEditor
      :model-value="modelValue.headers"
      @update:model-value="updateField('headers', $event)"
    />
    <el-form-item label="备注说明">
      <el-input
        :model-value="modelValue.description"
        type="textarea"
        :rows="2"
        placeholder="可选的备注信息"
        @update:model-value="updateField('description', $event)"
      />
    </el-form-item>
  </template>
</template>

<style scoped>
.full-width-control {
  width: 100%;
}

.webhook-template-help {
  display: flex;
  flex-direction: column;
  gap: 10px;
  width: 100%;
  min-width: 0;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.55;
  color: var(--qms-text-secondary);
  margin-top: 8px;
}

.webhook-help-title {
  margin: 0 0 6px;
  font-weight: 600;
  color: var(--qms-text-regular);
}

.webhook-example-snippet {
  min-width: 0;
  max-width: 100%;
  white-space: normal;
  overflow-wrap: anywhere;
}
</style>
