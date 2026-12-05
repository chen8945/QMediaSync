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
  <el-form-item label="渠道名称" required>
    <el-input
      :model-value="modelValue.channel_name"
      placeholder="请输入渠道显示名称"
      @update:model-value="updateField('channel_name', $event)"
    />
  </el-form-item>

  <!-- Telegram 配置 -->
  <template v-if="channelType === 'telegram'">
    <el-form-item label="Bot Token" required>
      <el-input
        :model-value="modelValue.bot_token"
        placeholder="123456:ABC-DEF..."
        @update:model-value="updateField('bot_token', $event)"
      />
    </el-form-item>
    <el-form-item label="Chat ID" required>
      <el-input
        :model-value="modelValue.chat_id"
        placeholder="123456789"
        @update:model-value="updateField('chat_id', $event)"
      />
    </el-form-item>
  </template>

  <!-- MeoW 配置 -->
  <template v-if="channelType === 'meow'">
    <el-form-item label="昵称" required>
      <el-input
        :model-value="modelValue.nickname"
        placeholder="my_nickname"
        @update:model-value="updateField('nickname', $event)"
      />
    </el-form-item>
    <el-form-item label="API 地址">
      <el-input
        :model-value="modelValue.endpoint"
        placeholder="http://api.chuckfang.com"
        @update:model-value="updateField('endpoint', $event)"
      />
    </el-form-item>
  </template>

  <!-- Bark 配置 -->
  <template v-if="channelType === 'bark'">
    <el-form-item label="设备密钥" required>
      <el-input
        :model-value="modelValue.device_key"
        placeholder="your_device_key_here"
        @update:model-value="updateField('device_key', $event)"
      />
    </el-form-item>
    <el-form-item label="服务器地址">
      <el-input
        :model-value="modelValue.server_url"
        placeholder="https://api.day.app"
        @update:model-value="updateField('server_url', $event)"
      />
    </el-form-item>
    <el-form-item label="通知声音">
      <el-input
        :model-value="modelValue.sound"
        placeholder="alert"
        @update:model-value="updateField('sound', $event)"
      />
    </el-form-item>
    <el-form-item label="通知图标">
      <el-input
        :model-value="modelValue.icon"
        placeholder="https://example.com/icon.png"
        @update:model-value="updateField('icon', $event)"
      />
    </el-form-item>
  </template>

  <!-- Server酱 配置 -->
  <template v-if="channelType === 'serverchan'">
    <el-form-item label="SCKEY" required>
      <el-input
        :model-value="modelValue.sc_key"
        placeholder="SCU1234567890abcdef"
        @update:model-value="updateField('sc_key', $event)"
      />
    </el-form-item>
    <el-form-item label="API 地址">
      <el-input
        :model-value="modelValue.endpoint"
        placeholder="https://sc.ftqq.com"
        @update:model-value="updateField('endpoint', $event)"
      />
    </el-form-item>
  </template>

  <!-- Webhook 配置 -->
  <template v-if="channelType === 'webhook'">
    <el-form-item label="请求地址" required>
      <el-input
        :model-value="modelValue.endpoint"
        placeholder="https://example.com/webhook"
        @update:model-value="updateField('endpoint', $event)"
      />
    </el-form-item>
    <el-form-item label="请求方法" required>
      <el-select
        :model-value="modelValue.method"
        placeholder="选择请求方法"
        class="full-width-control"
        @update:model-value="updateField('method', $event)"
      >
        <el-option label="GET" value="GET" />
        <el-option label="POST" value="POST" />
      </el-select>
    </el-form-item>
    <el-form-item v-if="modelValue.method === 'POST'" label="数据格式" required>
      <el-select
        :model-value="modelValue.format"
        placeholder="选择数据格式"
        class="full-width-control"
        @update:model-value="updateField('format', $event)"
      >
        <el-option label="JSON" value="json" />
        <el-option label="Form" value="form" />
        <el-option label="Text" value="text" />
      </el-select>
    </el-form-item>
    <el-form-item label="消息模板" required>
      <el-input
        :model-value="modelValue.template"
        type="textarea"
        :rows="6"
        placeholder="支持变量：&#123;&#123;title&#125;&#125;, &#123;&#123;content&#125;&#125;, &#123;&#123;timestamp&#125;&#125;, &#123;&#123;image&#125;&#125;"
        @update:model-value="updateField('template', $event)"
      />
      <div class="webhook-template-help">
        <div class="webhook-help-section">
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
        <div class="webhook-help-section">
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
    <el-form-item v-if="modelValue.method === 'GET'" label="查询参数名">
      <el-input
        :model-value="modelValue.query_param"
        placeholder="默认：q"
        @update:model-value="updateField('query_param', $event)"
      />
    </el-form-item>
    <el-form-item label="鉴权类型">
      <el-select
        :model-value="modelValue.auth_type"
        placeholder="选择鉴权方式"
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
      <el-form-item :label="modelValue.auth_type === 'bearer' ? 'Token' : '参数值'">
        <el-input
          :model-value="modelValue.auth_token"
          placeholder="输入 Token 或参数值"
          @update:model-value="updateField('auth_token', $event)"
        />
      </el-form-item>
      <el-form-item v-if="modelValue.auth_type === 'query'" label="参数名">
        <el-input
          :model-value="modelValue.auth_query_key"
          placeholder="例如：token"
          @update:model-value="updateField('auth_query_key', $event)"
        />
      </el-form-item>
    </template>
    <template v-if="modelValue.auth_type === 'basic'">
      <el-form-item label="用户名">
        <el-input
          :model-value="modelValue.auth_user"
          placeholder="Basic Auth 用户名"
          @update:model-value="updateField('auth_user', $event)"
        />
      </el-form-item>
      <el-form-item label="密码">
        <el-input
          :model-value="modelValue.auth_pass"
          type="password"
          placeholder="Basic Auth 密码"
          show-password
          @update:model-value="updateField('auth_pass', $event)"
        />
      </el-form-item>
    </template>
    <template v-if="modelValue.auth_type === 'header'">
      <el-form-item label="Header 名称">
        <el-input
          :model-value="modelValue.auth_header_key"
          placeholder="例如：X-Api-Key"
          @update:model-value="updateField('auth_header_key', $event)"
        />
      </el-form-item>
      <el-form-item label="Header 值">
        <el-input
          :model-value="modelValue.auth_token"
          placeholder="输入 Header 值"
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
  font-size: 12px;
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
