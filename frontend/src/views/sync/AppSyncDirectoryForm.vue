<template>
  <div class="sync-directory-form-page" :class="{ 'is-mobile': checkIsMobile }">
    <PageHeader actions-position="start" actions-layout="stacked">
      <template #actions>
        <el-button type="primary" :icon="ArrowLeft" size="small" link @click="goBack">
          返回同步目录
        </el-button>
      </template>
    </PageHeader>

    <el-alert v-if="directoryLoadError" type="error" :closable="false" show-icon>
      <template #title>{{ directoryLoadError }}</template>
      <el-button :loading="loading" @click="loadDirectoryData(Number(route.params.id))">
        重新加载目录
      </el-button>
    </el-alert>

    <section class="qms-card qms-form-card">
      <el-form
        ref="formRef"
        :model="form"
        :rules="formRules"
        :disabled="formDisabled"
        label-width="160px"
        :label-position="checkIsMobile ? 'top' : 'left'"
        scroll-to-error
        @submit.prevent
      >
        <div class="qms-form-section-title qms-form-section-title--first">基础路径</div>
        <el-form-item
          v-if="!isEditMode"
          label="同步源类型"
          prop="source_type"
          :error="getSyncPathFieldError('source_type')"
        >
          <el-select
            v-model="form.source_type"
            placeholder="请选择同步源类型"
            @change="handleSourceTypeChange"
          >
            <el-option
              v-for="typeItem in sourceTypeOptions"
              :key="typeItem.value"
              :label="typeItem.label"
              :value="typeItem.value"
            />
          </el-select>
          <div class="form-tip">
            <div v-if="form.source_type === 'local'">
              如果通过 CD2 挂载其他网盘，请把 CD2 的本地挂载目录映射到容器中（Docker
              部署时尤其需要），然后选择该目录
            </div>
            <div v-if="form.source_type === '115'">需要先添加用于同步的 115 账号并授权</div>
          </div>
        </el-form-item>
        <el-form-item
          v-if="form.source_type !== 'local' && !isEditMode"
          label="网盘账号"
          prop="account_id"
          :error="getSyncPathFieldError('account_id')"
        >
          <el-select
            v-model="form.account_id"
            placeholder="请选择网盘账号"
            :loading="accountsLoading"
            @change="handleAccountChange"
          >
            <el-option
              v-for="account in accounts"
              :key="account.id"
              :label="account.name"
              :value="account.id"
            />
          </el-select>
          <div class="form-tip">选择用于同步的网盘账号</div>
        </el-form-item>
        <el-form-item
          v-if="
            (form.source_type !== 'local' && form.account_id) ||
            form.source_type === 'local' ||
            isEditMode
          "
          label="来源路径"
          prop="base_cid"
          :error="getSyncPathFieldError('base_cid')"
        >
          <div class="qms-form-dir-input">
            <el-input v-model="form.base_cid" placeholder="点击选择按钮选择网盘目录" readonly />
            <el-button type="primary" @click="openDirSelector(false)">选择目录</el-button>
          </div>
          <div v-if="selectedDirPath" class="selected-path-inline">
            <span class="path-label">选中目录路径：</span>
            <code class="path-url">{{ selectedDirPath }}</code>
          </div>
          <div class="form-tip">选择网盘中要同步的目录</div>
        </el-form-item>
        <el-form-item
          v-if="
            (form.source_type !== 'local' && form.account_id) ||
            form.source_type === 'local' ||
            isEditMode
          "
          label="目标路径"
          prop="local_path"
          :error="getSyncPathFieldError('local_path')"
        >
          <div class="qms-form-dir-input">
            <el-input v-model="form.local_path" placeholder="点击选择按钮选择本地目录" readonly />
            <el-button type="primary" @click="openDirSelector(true)">选择目录</el-button>
          </div>
          <div class="form-tip">选择本地目录作为 STRM 文件的存放位置</div>
        </el-form-item>

        <el-form-item
          v-if="
            (form.source_type !== 'local' && form.account_id) ||
            form.source_type === 'local' ||
            isEditMode
          "
          label="STRM 存放目录"
        >
          <el-input
            v-model="form.strm_path"
            placeholder="自动计算：本地目录 + 选中目录路径"
            :disabled="true"
            readonly
          />
          <div class="form-tip">STRM 和元数据实际存放目录（自动生成）</div>
        </el-form-item>

        <div class="qms-form-section-title">自定义 STRM 覆盖</div>
        <el-form-item label="自定义设置" prop="custom_config">
          <el-switch v-model="form.custom_config" :active-value="true" :inactive-value="false" />
          <div class="form-tip">
            开启后可自定义 STRM 配置，包括扩展名和排除规则；否则使用 STRM 设置中的值
          </div>
          <div v-if="form.custom_config" class="form-tip">
            “导入全局设置”会保留当前列表并合并全局中的不重复项，保存后生效。
            非空列表保存后不随全局设置变化；清空相应列表并保存可恢复继承。
          </div>
        </el-form-item>

        <template v-if="form.custom_config">
          <el-form-item label="启用定时同步" prop="enable_cron">
            <el-switch v-model="form.enable_cron" :active-value="true" :inactive-value="false" />
            <div class="form-tip">开启后将按照定时表达式自动执行同步任务</div>
          </el-form-item>
          <el-form-item label="定时同步表达式" prop="cron">
            <CronPreviewInput
              v-model="form.cron"
              placeholder="留空则使用 STRM 设置中的表达式"
              :disabled="formDisabled"
              :examples="syncCronExamples"
              :times="cronTimes"
              :times-loading="cronTimesLoading"
              @blur="loadCronTimes"
            />
          </el-form-item>
          <el-form-item label="STRM 直连地址" prop="strm_base_url">
            <el-input
              v-model="form.strm_base_url"
              placeholder="留空则使用 STRM 设置中的地址"
              @input="updateStrmExample"
            />
            <div v-if="strmExample" class="strm-example-inline">
              <span class="example-label">示例：</span>
              <code class="example-url">{{ strmExample }}</code>
            </div>
            <div class="form-tip">
              STRM 文件将使用此地址作为基础 URL，留空则使用 STRM 设置中的值
            </div>
          </el-form-item>
          <div class="qms-form-section-title">文件过滤与排除规则</div>
          <el-form-item
            label="最小视频文件大小"
            prop="min_video_size_mib"
            :error="getSyncPathFieldError('min_video_size_mib')"
          >
            <div class="setting-number-control">
              <el-input-number
                v-model="form.min_video_size_mib"
                :min="-1"
                :max="MAX_SAFE_MIB"
                :step="1"
                :value-on-clear="-1"
                controls-position="right"
                class="setting-number-input qms-tabular"
                @update:model-value="handleMinVideoSizeChange"
              />
              <span class="field-unit">MiB</span>
            </div>
            <div class="form-help">
              <p>
                小于此大小的视频文件将不会生成 STRM 文件，单位为 MiB。设置为 -1 表示使用 STRM
                设置，设置为 0 表示不限制文件大小
              </p>
              <p v-if="minVideoSizeExactHint">{{ minVideoSizeExactHint }}</p>
            </div>
          </el-form-item>
          <el-form-item label="视频扩展名" prop="video_ext">
            <MetadataExtInput
              v-model="form.video_ext"
              placeholder="输入扩展名后按回车添加，也可用逗号或分号分隔"
              class="meta-ext-input limited-width-input"
              :disabled="formDisabled || importStrmSettingsLoading"
              clearable
            >
              <template #actions>
                <el-button
                  type="primary"
                  size="small"
                  plain
                  :loading="importStrmSettingsLoading"
                  @click="importFromStrmSettings('video_ext')"
                >
                  导入全局设置
                </el-button>
              </template>
            </MetadataExtInput>
            <div class="form-tip">
              指定需要生成 STRM 文件的视频文件扩展名。列表为空时继承全局设置；填写后覆盖全局列表。
            </div>
          </el-form-item>
          <el-form-item label="元数据扩展名" prop="meta_ext">
            <MetadataExtInput
              v-model="form.meta_ext"
              placeholder="输入扩展名后按回车添加，也可用逗号或分号分隔"
              class="meta-ext-input limited-width-input"
              :disabled="formDisabled || importStrmSettingsLoading"
              clearable
            >
              <template #actions>
                <el-button
                  type="primary"
                  size="small"
                  plain
                  :loading="importStrmSettingsLoading"
                  @click="importFromStrmSettings('meta_ext')"
                >
                  导入全局设置
                </el-button>
              </template>
            </MetadataExtInput>
            <div class="form-tip">
              指定需要同步的元数据文件扩展名。列表为空时继承全局设置；填写后覆盖全局列表。
            </div>
          </el-form-item>
          <el-form-item label="排除名称" prop="exclude_name">
            <MetadataExtInput
              v-model="form.exclude_name"
              :autoAddDot="false"
              placeholder="输入名称后按回车添加，也可用逗号或分号分隔"
              class="meta-ext-input limited-width-input"
              :disabled="formDisabled || importStrmSettingsLoading"
              clearable
            >
              <template #actions>
                <el-button
                  type="primary"
                  size="small"
                  plain
                  :loading="importStrmSettingsLoading"
                  @click="importFromStrmSettings('exclude_name')"
                >
                  导入全局设置
                </el-button>
              </template>
            </MetadataExtInput>
            <div class="form-tip">
              完整匹配文件名（含扩展名）或目录名，不区分大小写；目录命中时也排除其下内容。
              列表为空时继承全局排除名称；填写后覆盖全局列表。正则请填写下方“正则排除名称”。
            </div>
          </el-form-item>
          <el-form-item
            label="正则排除名称"
            prop="exclude_name_regex"
            :error="getSyncPathFieldError('exclude_name_regex')"
          >
            <StrmRegexInput
              v-model="form.exclude_name_regex"
              :disabled="formDisabled || importStrmSettingsLoading"
              clearable
              inherit
              @update:model-value="syncPathFieldErrors.exclude_name_regex = ''"
            >
              <template #actions>
                <el-button
                  type="primary"
                  size="small"
                  plain
                  :loading="importStrmSettingsLoading"
                  @click="importFromStrmSettings('exclude_name_regex')"
                >
                  导入全局设置
                </el-button>
              </template>
            </StrmRegexInput>
          </el-form-item>
          <div class="qms-form-section-title">元数据与链接策略</div>
          <el-form-item label="下载元数据" prop="download_meta">
            <el-radio-group v-model="form.download_meta" @change="handleDownloadMetaChange">
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.downloadMeta[0]"
                >使用 STRM 设置</el-radio-button
              >
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.downloadMeta[2]">是</el-radio-button>
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.downloadMeta[1]">否</el-radio-button>
            </el-radio-group>
            <div class="form-help">
              <p>选择“是”时，同步会下载本地缺失且未被排除的元数据文件</p>
              <p>
                选择“否”时，同步不会下载缺失的元数据，<strong class="emphasis-strong"
                  >后续元数据处理也会跳过：已存在的保留，新增的不上传</strong
                >
              </p>
            </div>
          </el-form-item>
          <el-form-item label="网盘不存在的元数据" prop="upload_meta">
            <el-radio-group v-model="form.upload_meta">
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.uploadMeta[0]"
                >使用 STRM 设置</el-radio-button
              >
              <el-radio-button
                :value="STRM_CUSTOM_OPTIONS.uploadMeta[3]"
                :disabled="
                  formDisabled || form.download_meta === STRM_CUSTOM_OPTIONS.downloadMeta[1]
                "
                >删除</el-radio-button
              >
              <el-radio-button
                :value="STRM_CUSTOM_OPTIONS.uploadMeta[2]"
                :disabled="
                  formDisabled || form.download_meta === STRM_CUSTOM_OPTIONS.downloadMeta[1]
                "
                >上传</el-radio-button
              >
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.uploadMeta[1]">保留</el-radio-button>
            </el-radio-group>
            <div class="form-help">
              <p>排除规则优先：命中的文件或整个目录不生成 STRM、不下载、不上传、不清理本地文件。</p>
              <p>删除：本地存在但网盘不存在时，删除本地文件</p>
              <p>
                上传：普通父目录在网盘存在时上传；已删除、移动或改名导致原路径不存在时，删除本地文件。
              </p>
              <p>
                未命中排除规则时，以下附属目录可补建后上传：
                <template v-for="(dir, index) in STRM_AUXILIARY_META_DIRS" :key="dir"
                  ><template v-if="index > 0">、</template><code>{{ dir }}</code></template
                >
              </p>
              <p>
                115 同步只在所属影片、剧名或季目录仍在原位置时补建附属目录，无法确认时保留本地文件。
              </p>
              <p>保留：不处理本地文件，即使网盘中已经不存在</p>
            </div>
          </el-form-item>
          <el-form-item label="检查元数据修改时间" prop="check_meta_mtime">
            <el-radio-group v-model="form.check_meta_mtime">
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.checkMetaMtime[0]"
                >使用 STRM 设置</el-radio-button
              >
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.checkMetaMtime[2]">是</el-radio-button>
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.checkMetaMtime[1]">否</el-radio-button>
            </el-radio-group>
            <div class="form-help">
              <p>选择“是”时会比较网盘和本地文件的修改时间：</p>
              <ol class="form-help-list">
                <li>网盘文件修改时间比本地文件新，则下载网盘文件替换本地文件</li>
                <li>网盘文件修改时间比本地文件旧，则上传本地文件到网盘</li>
              </ol>
            </div>
          </el-form-item>
          <el-form-item label="网盘不存在的空目录" prop="delete_dir">
            <el-radio-group v-model="form.delete_dir">
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.deleteDir[0]"
                >使用 STRM 设置</el-radio-button
              >
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.deleteDir[2]">删除</el-radio-button>
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.deleteDir[1]">不删除</el-radio-button>
            </el-radio-group>
            <div class="form-help">
              <p>同步完成后，删除本地存在但网盘不存在的空目录</p>
            </div>
          </el-form-item>
          <el-form-item label="给 STRM 链接添加路径" prop="add_path">
            <el-radio-group v-model="form.add_path" @change="updateStrmExample">
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.addPath[0]"
                >使用 STRM 设置</el-radio-button
              >
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.addPath[1]">完整路径</el-radio-button>
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.addPath[2]">文件名</el-radio-button>
              <el-radio-button :value="STRM_CUSTOM_OPTIONS.addPath[3]">不添加</el-radio-button>
            </el-radio-group>
            <div class="form-help">
              <p>
                可在 STRM 链接中附加完整原始路径或仅附加文件名，便于排查问题，也可兼容部分播放器
              </p>
            </div>
          </el-form-item>
        </template>
      </el-form>

      <div class="qms-form-footer">
        <span v-if="isDirty" class="qms-form-footer__dirty-hint" aria-live="polite">
          <span class="dirty-dot" aria-hidden="true">●</span>
          <span>有未保存的修改</span>
        </span>
        <el-button @click="goBack">取消</el-button>
        <el-button
          type="primary"
          :loading="loading"
          :disabled="formDisabled || importStrmSettingsLoading"
          @click="handleSubmit"
        >
          {{ isEditMode ? '保存修改' : '确定添加' }}
        </el-button>
      </div>
    </section>

    <!-- 编辑模式：轻量级「已绑定目录监控」卡片 -->
    <section
      v-if="isEditMode && directoryLoaded && form.source_type !== 'local'"
      class="qms-card bound-uploads-card"
    >
      <div class="bound-uploads-card__header">
        <div class="bound-uploads-card__heading">
          <h2 class="bound-uploads-card__title">已绑定目录监控</h2>
          <p class="bound-uploads-card__desc">
            管理绑定到当前同步目录的本地监控上传规则；规则配置与同步目录分开保存，互不影响。
          </p>
        </div>
        <div class="bound-uploads-card__actions">
          <el-button
            size="small"
            :icon="Link"
            :disabled="boundRulesLoading"
            @click="openBindExistingDialog"
          >
            绑定已有独立规则
          </el-button>
          <el-button type="primary" size="small" :icon="Plus" @click="createAndBindDirectoryUpload">
            新建并绑定
          </el-button>
        </div>
      </div>

      <div v-if="boundRulesFeedback" class="bound-rules-alert">
        <SettingsFeedbackAlert :status="boundRulesFeedback" :closable="false" />
        <el-button
          size="small"
          :loading="boundRulesLoading"
          @click="loadBoundDirectoryUploads(form.id)"
        >
          重新加载
        </el-button>
      </div>

      <div v-else-if="boundRulesLoading" class="bound-uploads-empty">正在加载已绑定目录监控…</div>

      <div v-else-if="boundRules.length === 0" class="bound-uploads-empty">
        暂无绑定到当前同步目录的目录监控规则，可点击上方“新建并绑定”或“绑定已有独立规则”。
      </div>

      <div v-else class="qms-grouped-list bound-rules-list">
        <div v-for="rule in boundRules" :key="rule.id" class="qms-grouped-row bound-rule-row">
          <div class="bound-rule-info">
            <div class="bound-rule-title">
              <span class="bound-rule-id qms-tabular">#{{ rule.id }}</span>
              <span class="bound-rule-name">{{ rule.name?.trim() || rule.monitor_path }}</span>
              <el-tag :type="rule.enabled ? 'success' : 'info'" size="small" effect="light">
                {{ rule.enabled ? '已启用' : '已停用' }}
              </el-tag>
            </div>
            <div class="bound-rule-paths qms-mono">
              <span>{{ rule.monitor_path }}</span>
              <span class="bound-rule-arrow">→</span>
              <span>{{ rule.remote_root_path }}</span>
            </div>
          </div>
          <div class="bound-rule-actions">
            <el-button
              size="small"
              link
              type="primary"
              :icon="Edit"
              @click="editBoundDirectoryUpload(rule.id)"
            >
              编辑
            </el-button>
            <InlineConfirmPopover
              title="确定解绑该目录监控规则吗？"
              description="解绑后该规则将转为独立监控，并保留当前同步目录的 STRM 输出设置。"
              confirm-text="确定解绑"
              confirm-type="warning"
              :loading="isUnbindingRule(rule.id)"
              :disabled="isUnbindingRule(rule.id)"
              @confirm="handleUnbindRule(rule)"
            >
              <template #reference>
                <el-button
                  size="small"
                  link
                  type="warning"
                  :loading="isUnbindingRule(rule.id)"
                  :disabled="isUnbindingRule(rule.id)"
                >
                  解绑
                </el-button>
              </template>
            </InlineConfirmPopover>
          </div>
        </div>
      </div>
    </section>

    <el-dialog
      v-model="showBindExistingDialog"
      title="绑定已有独立目录监控规则"
      width="var(--qms-dialog-width-md)"
      :close-on-click-modal="false"
      :close-on-press-escape="!bindExistingSaving"
      :show-close="!bindExistingSaving"
      :before-close="handleBindExistingBeforeClose"
      destroy-on-close
    >
      <div class="bind-dialog-body">
        <p class="bind-dialog-tip">
          仅列出与当前同步目录网盘来源和账号一致的独立监控规则。绑定后规则的远端目标需位于当前同步目录路径下。
        </p>

        <div v-if="unboundRulesLoading" class="bound-uploads-empty">正在加载独立监控规则…</div>

        <el-alert
          v-else-if="compatibleUnboundRules.length === 0"
          type="info"
          :closable="false"
          show-icon
          title="暂无可绑定的独立目录监控规则"
          description="您可以点击“新建并绑定”直接为当前同步目录创建一条监控规则。"
        />

        <el-select
          v-else
          v-model="selectedUnboundRuleId"
          placeholder="请选择独立监控规则"
          class="bind-dialog-select"
          :disabled="bindExistingSaving"
        >
          <el-option
            v-for="rule in compatibleUnboundRules"
            :key="rule.id"
            :label="`#${rule.id} · ${rule.name?.trim() || rule.monitor_path} → ${rule.remote_root_path}`"
            :value="rule.id"
          />
        </el-select>
      </div>
      <template #footer>
        <div class="bind-dialog-footer">
          <el-button :disabled="bindExistingSaving" @click="handleCancelBindExisting">
            取消
          </el-button>
          <el-button
            type="primary"
            :loading="bindExistingSaving"
            :disabled="!selectedUnboundRuleId || bindExistingSaving"
            @click="confirmBindExistingRule"
          >
            确定绑定
          </el-button>
        </div>
      </template>
    </el-dialog>

    <el-dialog
      v-model="showDirDialog"
      :title="directoryDialogTitle"
      width="var(--qms-dialog-width-lg)"
      :close-on-click-modal="false"
      destroy-on-close
    >
      <div class="qms-dir-selector">
        <DirectorySelector
          v-model="tempSelectedDir"
          :root-id="initialRootId"
          :root-path="initialRootPath"
          :source-type="selectedSourceType"
          :account-id="Number(selectedAccountId)"
          :reset-on-select="false"
          @cancel="showDirDialog = false"
          @select="confirmSelectDir"
        />
      </div>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { fetchSystemVersion } from '@/api/systemInfo'
import { fetchStrmDefaults, systemSettingsPublicMessages } from '@/api/systemSettings'
import {
  bindDirectoryUpload,
  directoryUploadPublicMessages,
  listDirectoryUploads,
  unbindDirectoryUpload,
} from '@/api/directoryUploads'
import PageHeader from '@/components/common/PageHeader.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import { STRM_CUSTOM_OPTIONS } from '@/constants/validation'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import {
  computed,
  nextTick,
  onMounted,
  ref,
  reactive,
  shallowRef,
  watch,
  useTemplateRef,
  type Ref,
} from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { ArrowLeft, Edit, Link, Plus } from '@element-plus/icons-vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useCronPreview } from '@/composables/useCronPreview'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { usePendingKeys } from '@/composables/usePendingKeys'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { navigateBackOrReplace } from '@/utils/navigation'
import { sourceTypeOptions } from '@/utils/sourceTypeUtils'
import { buildStrmExampleUrl, STRM_AUXILIARY_META_DIRS } from '@/utils/strmExampleUtils'
import {
  createDirectoryOperationIdempotencyKey,
  shouldRotateDirectoryOperationIdempotencyKey,
} from '@/api/directoryOperations'
import { fetchSyncPath, syncPathPublicMessages, type SaveSyncPathPayload } from '@/api/syncPaths'
import { useSyncDirectorySave } from '@/composables/useSyncDirectorySave'
import MetadataExtInput from '@/components/common/MetadataExtInput.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'
import CronPreviewInput, {
  DEFAULT_CRON_PRESET_EXAMPLES,
} from '@/components/common/CronPreviewInput.vue'
import StrmRegexInput from '@/components/sync/StrmRegexInput.vue'
import {
  createLosslessMiBBaseline,
  formatExactBytesHint,
  MAX_SAFE_MIB,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'
import { strmRegexListError } from '@/utils/strmRegex'
import DirectorySelector from '@/components/files/DirectorySelector.vue'
import type { CloudAccount } from '@/types/account'
import type { DirInfo } from '@/types/files'
import type { DirectoryUploadRule } from '@/types/directoryUpload'

interface VersionInfo {
  version: string
  date: string
  isWindows: boolean
  isRelease: boolean
}

type DirectorySelectTarget = 'source' | 'strmLocal'

const http = useHttpClient()
const syncDirectorySave = useSyncDirectorySave(http)
const route = useRoute()
const router = useRouter()

const { isMobile: checkIsMobile } = useDeviceType()
const initialEditMode = Boolean(route.params.id)
const isEditMode = ref(initialEditMode)
const loading = ref(initialEditMode)
const directoryLoaded = shallowRef(false)
const directoryLoadFailed = ref(false)
const directoryLoadError = shallowRef('')
const directoryLoading = shallowRef(false)
const formDisabled = computed(() => loading.value || (isEditMode.value && !directoryLoaded.value))
const createIdempotencyKey = ref(createDirectoryOperationIdempotencyKey())
const rotateIdempotencyKey = () => {
  createIdempotencyKey.value = createDirectoryOperationIdempotencyKey()
}

const formRef = useTemplateRef<FormInstance>('formRef')
const form = reactive({
  id: 0,
  local_path: '',
  base_cid: '',
  strm_path: '',
  source_type: '',
  account_id: '' as string | number,
  custom_config: false,
  video_ext: [] as string[],
  meta_ext: [] as string[],
  exclude_name: [] as string[],
  exclude_name_regex: [] as string[],
  remote_path: '',
  root_path_parts: undefined as DirInfo['root_path_parts'],
  min_video_size_mib: -1,
  upload_meta: STRM_CUSTOM_OPTIONS.uploadMeta[0] as -1 | 0 | 1 | 2,
  download_meta: STRM_CUSTOM_OPTIONS.downloadMeta[0] as -1 | 0 | 1,
  delete_dir: STRM_CUSTOM_OPTIONS.deleteDir[0] as -1 | 0 | 1,
  add_path: STRM_CUSTOM_OPTIONS.addPath[0] as -1 | 1 | 2 | 3,
  check_meta_mtime: STRM_CUSTOM_OPTIONS.checkMetaMtime[0] as -1 | 0 | 1,
  cron: '',
  enable_cron: false,
  strm_base_url: '',
})

const minVideoSizeBaseline = reactive<LosslessMiBBaseline>(
  createLosslessMiBBaseline(-1, { inheritValue: -1 }),
)
const minVideoSizeExactHint = computed(() => formatExactBytesHint(minVideoSizeBaseline))

const formDirty = useSettingsDirty(form, {
  normalize: (value) => ({
    source_type: value.source_type.trim(),
    account_id: Number(value.account_id) || 0,
    base_cid: value.base_cid.trim(),
    local_path: value.local_path.trim(),
    remote_path: value.remote_path.trim(),
    root_path_parts: value.root_path_parts ?? null,
    custom_config: value.custom_config,
    video_ext: [...value.video_ext],
    meta_ext: [...value.meta_ext],
    exclude_name: [...value.exclude_name],
    exclude_name_regex: [...value.exclude_name_regex],
    min_video_size_mib: value.min_video_size_mib,
    upload_meta: value.upload_meta,
    download_meta: value.download_meta,
    delete_dir: value.delete_dir,
    add_path: value.add_path,
    check_meta_mtime: value.check_meta_mtime,
    cron: value.cron.trim(),
    enable_cron: value.enable_cron,
    strm_base_url: value.strm_base_url.trim(),
  }),
})
const isDirty = computed(
  () =>
    formDirty.isDirty.value ||
    (formDirty.hasSnapshot.value &&
      minVideoSizeBaseline.edited &&
      resolveLosslessBytes(minVideoSizeBaseline, form.min_video_size_mib) !==
        minVideoSizeBaseline.rawBytes),
)

const focusFirstInvalidField = async () => {
  await nextTick()
  const root = formRef.value?.$el as HTMLElement | undefined
  if (!root) return
  const target = root.querySelector<HTMLElement>(
    '.el-form-item.is-error input:not([disabled]):not([type="hidden"]), .el-form-item.is-error textarea:not([disabled]), .el-form-item.is-error [tabindex]:not([tabindex="-1"]), .el-form-item.is-error button:not([disabled])',
  )
  target?.focus?.()
}

const handleMinVideoSizeChange = () => {
  minVideoSizeBaseline.edited = true
  clearSyncPathFieldError('min_video_size_mib')
}

const formRules: FormRules = {
  min_video_size_mib: [
    {
      validator: (_rule, value: unknown, callback) => {
        if (value === -1) {
          callback()
          return
        }
        if (
          typeof value !== 'number' ||
          resolveLosslessBytes(minVideoSizeBaseline, value) === null
        ) {
          callback(new Error('请输入 -1（使用 STRM 设置）或大于等于 0 的有效数字'))
          return
        }
        callback()
      },
      trigger: ['blur', 'change'],
    },
  ],
  exclude_name_regex: [
    {
      validator: (_rule, value: string[], callback) => {
        const error = strmRegexListError(value)
        callback(error ? new Error(error) : undefined)
      },
      trigger: 'change',
    },
  ],
  local_path: [
    { required: true, message: '请选择目标目录', trigger: 'blur' },
    { min: 1, max: 500, message: '长度在 1 到 500 个字符', trigger: 'blur' },
  ],
  base_cid: [
    { required: true, message: '请选择来源目录', trigger: 'blur' },
    { min: 1, max: 100, message: '长度在 1 到 100 个字符', trigger: 'blur' },
  ],
  source_type: [{ required: true, message: '请选择同步源类型', trigger: 'change' }],
  account_id: [{ required: true, message: '请选择网盘账号', trigger: 'change' }],
}

const accounts = ref<CloudAccount[]>([])
const accountsLoading = ref(false)

const showDirDialog = ref(false)
const selectedDirPath = ref('')
const selectedRootLocalPath = ref('')
const tempSelectedDir = ref<DirInfo | null>(null)
const initialRootId = ref('')
const initialRootPath = ref('')
const directorySelectTarget = ref<DirectorySelectTarget>('source')
const directoryDialogTitle = computed(() =>
  directorySelectTarget.value === 'strmLocal' ? '选择 STRM 存放目录' : '选择网盘来源目录',
)
const selectedSourceType = ref('')
const selectedAccountId: Ref<number | string> = ref(0)

const versionInfo = ref<VersionInfo | null>(null)

const accountsRequestGate = useActiveRequestGate()
const directoryRequestGate = useActiveRequestGate()
const boundRulesGate = useActiveRequestGate()
const unboundRulesGate = useActiveRequestGate()
const importStrmGate = useActiveRequestGate()
const syncCronExamples = DEFAULT_CRON_PRESET_EXAMPLES.slice(0, 3)
const strmExample = ref('')
const syncPathFieldErrors = ref<Partial<Record<keyof typeof form, string>>>({})

// 轻量级已绑定目录监控状态
const boundRules = ref<DirectoryUploadRule[]>([])
const boundRulesLoading = ref(false)
const boundRulesLoadError = shallowRef('')
const unbindingRules = usePendingKeys<number>()
const isUnbindingRule = (id: number) => unbindingRules.isPending(id)

const showBindExistingDialog = ref(false)
const unboundRules = ref<DirectoryUploadRule[]>([])
const unboundRulesLoading = ref(false)
const selectedUnboundRuleId = ref<number | undefined>(undefined)
const bindExistingSaving = ref(false)

const {
  handleBeforeClose: handleBindExistingBeforeClose,
  createCancelHandler: createBindExistingCancel,
} = useDialogSubmitGuard(bindExistingSaving)
const handleCancelBindExisting = createBindExistingCancel(() => {
  showBindExistingDialog.value = false
})

const boundRulesFeedback = computed<SettingsFeedback | null>(() =>
  boundRulesLoadError.value
    ? {
        type: 'error',
        title: '加载已绑定目录监控失败',
        description: boundRulesLoadError.value,
      }
    : null,
)

const compatibleUnboundRules = computed(() =>
  unboundRules.value.filter((rule) => {
    if (rule.source_type && form.source_type && rule.source_type !== form.source_type) {
      return false
    }
    if (
      rule.account_id > 0 &&
      Number(form.account_id) > 0 &&
      rule.account_id !== Number(form.account_id)
    ) {
      return false
    }
    return true
  }),
)

const getSyncPathFieldError = (field: keyof typeof form): string =>
  syncPathFieldErrors.value[field] || ''

const clearSyncPathFieldError = (field: keyof typeof form) => {
  if (syncPathFieldErrors.value[field]) {
    delete syncPathFieldErrors.value[field]
  }
}

const setSyncPathFieldError = (field: string, message: string) => {
  const regexField = field.match(/^exclude_name_regex_arr(?:\[(\d+)\])?$/)
  if (regexField) {
    syncPathFieldErrors.value.exclude_name_regex = regexField[1]
      ? `第 ${Number(regexField[1]) + 1} 条：${message}`
      : message
    return
  }
  const normalizedField =
    field === 'remote_path'
      ? 'base_cid'
      : field === 'min_video_size_bytes'
        ? 'min_video_size_mib'
        : field
  if (normalizedField in form) {
    syncPathFieldErrors.value[normalizedField as keyof typeof form] = message
  }
}

const reportRequestError = createErrorReporter(
  { ...systemSettingsPublicMessages, ...syncPathPublicMessages },
  { isActive: () => directoryRequestGate.isActive() },
)
const reportDirectoryUploadError = createErrorReporter(directoryUploadPublicMessages, {
  isActive: () => boundRulesGate.isActive(),
})

const loadBoundDirectoryUploads = async (syncPathId: number) => {
  if (!boundRulesGate.isActive() || !syncPathId || form.source_type === 'local') {
    boundRules.value = []
    boundRulesLoadError.value = ''
    return
  }
  const requestId = boundRulesGate.next()
  boundRulesLoading.value = true
  boundRulesLoadError.value = ''
  try {
    const result = await listDirectoryUploads(http, { sync_path_id: syncPathId })
    if (!boundRulesGate.isCurrent(requestId)) return
    boundRules.value = result.items
  } catch (error) {
    if (!boundRulesGate.isCurrent(requestId)) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载已绑定目录监控失败',
      publicMessages: directoryUploadPublicMessages,
    })
    if (parsed.shouldNotify) {
      boundRulesLoadError.value = parsed.message
      console.error('加载已绑定目录监控失败：', parsed.diagnostics)
    }
  } finally {
    if (boundRulesGate.isCurrent(requestId)) {
      boundRulesLoading.value = false
    }
  }
}

const openBindExistingDialog = async () => {
  if (!unboundRulesGate.isActive()) return
  selectedUnboundRuleId.value = undefined
  showBindExistingDialog.value = true
  const requestId = unboundRulesGate.next()
  unboundRulesLoading.value = true
  try {
    const result = await listDirectoryUploads(http, { unbound: true })
    if (!unboundRulesGate.isCurrent(requestId)) return
    unboundRules.value = result.items
  } catch (error) {
    if (!unboundRulesGate.isCurrent(requestId)) return
    unboundRules.value = []
    reportDirectoryUploadError(error, '加载独立目录监控规则失败')
  } finally {
    if (unboundRulesGate.isCurrent(requestId)) {
      unboundRulesLoading.value = false
    }
  }
}

const confirmBindExistingRule = async () => {
  const ruleId = selectedUnboundRuleId.value
  if (!boundRulesGate.isActive() || !ruleId || !form.id || bindExistingSaving.value) return
  bindExistingSaving.value = true
  try {
    const result = await bindDirectoryUpload(http, ruleId, form.id)
    if (!boundRulesGate.isActive()) return
    showBindExistingDialog.value = false
    showOperationResult(result, '已绑定到当前同步目录', { includeFallbackWithWarnings: false })
    void loadBoundDirectoryUploads(form.id)
  } catch (error) {
    reportDirectoryUploadError(error, '绑定目录监控规则失败')
  } finally {
    bindExistingSaving.value = false
  }
}

const handleUnbindRule = async (rule: DirectoryUploadRule) => {
  const id = rule.id
  if (!boundRulesGate.isActive()) return
  await unbindingRules.run(id, async () => {
    try {
      const result = await unbindDirectoryUpload(http, id)
      if (!boundRulesGate.isActive()) return
      boundRules.value = boundRules.value.filter((item) => item.id !== id)
      showOperationResult(result, '已解绑为独立监控规则', { includeFallbackWithWarnings: false })
    } catch (error) {
      reportDirectoryUploadError(error, '解绑目录监控规则失败')
    }
  })
}

const createAndBindDirectoryUpload = () => {
  void router.push({
    name: 'directory-upload-add',
    query: { sync_path_id: String(form.id) },
  })
}

const editBoundDirectoryUpload = (ruleId: number) => {
  void router.push({
    name: 'directory-upload-edit',
    params: { id: ruleId },
  })
}

const buildSaveSyncPathPayload = (): SaveSyncPathPayload => ({
  sync_path: {
    source_type: form.source_type.trim(),
    account_id: Number(form.account_id) || 0,
    base_cid: form.base_cid.trim(),
    local_path: form.local_path.trim(),
    remote_path: selectedDirPath.value,
    ...(form.root_path_parts ? { root_path_parts: form.root_path_parts } : {}),
    enable_cron: form.enable_cron,
    custom_config: form.custom_config,
    setting: {
      local_proxy: 0,
      strm_base_url: form.strm_base_url.trim(),
      cron: form.cron.trim(),
      min_video_size_bytes:
        form.min_video_size_mib < 0
          ? -1
          : (resolveLosslessBytes(minVideoSizeBaseline, form.min_video_size_mib) ?? 0),
      video_ext_arr: form.video_ext,
      meta_ext_arr: form.meta_ext,
      exclude_name_arr: form.exclude_name,
      exclude_name_regex_arr: form.exclude_name_regex,
      upload_meta: form.upload_meta,
      download_meta: form.download_meta,
      delete_dir: form.delete_dir,
      add_path: form.add_path,
      check_meta_mtime: form.check_meta_mtime,
    },
  },
  directory_upload: null,
})

const {
  cronTimes,
  cronTimesLoading,
  refresh: loadCronTimes,
} = useCronPreview({
  http,
  expression: () => form.cron,
  trim: false,
  onError: (error) => {
    reportRequestError(error, '获取 Cron 执行时间失败')
  },
})

const importStrmSettingsLoading = ref(false)
const importFromStrmSettings = async (
  field: 'video_ext' | 'meta_ext' | 'exclude_name' | 'exclude_name_regex',
) => {
  if (!importStrmGate.isActive() || loading.value || importStrmSettingsLoading.value) return
  const requestId = importStrmGate.next()
  try {
    importStrmSettingsLoading.value = true
    const data = await fetchStrmDefaults(http)
    if (!importStrmGate.isCurrent(requestId)) return

    if (data) {
      const imported: unknown = data[`${field}_arr`] ?? []
      if (!Array.isArray(imported) || !imported.every((value) => typeof value === 'string')) {
        ElMessage.error('全局设置中的列表格式无效')
        return
      }
      const key = (value: string) => (field === 'exclude_name_regex' ? value : value.toLowerCase())
      const merged = [...form[field]]
      const seen = new Set(merged.map(key))
      for (const value of imported) {
        if (!seen.has(key(value))) {
          merged.push(value)
          seen.add(key(value))
        }
      }
      form[field] = merged
      if (field === 'exclude_name_regex') syncPathFieldErrors.value.exclude_name_regex = ''
      ElMessage.success('已导入全局设置并合并去重，保存后生效')
    } else {
      ElMessage.error('获取全局 STRM 设置失败')
    }
  } catch (error) {
    if (!importStrmGate.isCurrent(requestId)) return
    reportRequestError(error, '获取全局 STRM 设置失败')
  } finally {
    if (importStrmGate.isCurrent(requestId)) {
      importStrmSettingsLoading.value = false
    }
  }
}

const handleDownloadMetaChange = () => {
  if (
    form.download_meta === STRM_CUSTOM_OPTIONS.downloadMeta[1] &&
    (form.upload_meta === STRM_CUSTOM_OPTIONS.uploadMeta[2] ||
      form.upload_meta === STRM_CUSTOM_OPTIONS.uploadMeta[3])
  ) {
    form.upload_meta = STRM_CUSTOM_OPTIONS.uploadMeta[1]
  }
}

const updateStrmExample = () => {
  strmExample.value = buildStrmExampleUrl(form.strm_base_url, form.add_path)
}

const goBack = () => {
  void navigateBackOrReplace(router, { name: 'sync-directories' })
}

const returnToDirectoryList = () => {
  if (!directoryRequestGate.isActive()) return
  void router.replace({ name: 'sync-directories' })
}

const handleAccountChange = () => {
  clearSyncPathFieldError('account_id')
  clearSyncPathFieldError('base_cid')
  form.base_cid = ''
  form.root_path_parts = undefined
  selectedRootLocalPath.value = ''
  form.remote_path = ''
  selectedDirPath.value = ''
  showDirDialog.value = false
  tempSelectedDir.value = null
  initialRootId.value = ''
  initialRootPath.value = ''
  selectedSourceType.value = ''
  selectedAccountId.value = 0
  directorySelectTarget.value = 'source'
  updateStrmPath()
}

const handleSourceTypeChange = () => {
  clearSyncPathFieldError('source_type')
  form.account_id = ''
  handleAccountChange()
  accounts.value = []
  if (form.source_type !== 'local') {
    void loadAccounts()
  } else {
    accountsRequestGate.invalidate()
    accountsLoading.value = false
  }
}

const loadAccounts = async () => {
  if (!accountsRequestGate.isActive()) return
  const targetSourceType = form.source_type
  const requestId = accountsRequestGate.next()
  try {
    accountsLoading.value = true
    const data = await listAccounts(http)
    if (!accountsRequestGate.isCurrent(requestId)) return
    accounts.value = data.filter((account) => account.source_type === targetSourceType)
  } catch (error) {
    if (!accountsRequestGate.isCurrent(requestId)) return
    notifyHttpError(error, '加载账号列表失败：', {
      publicMessages: accountPublicMessages,
      fallbackMessage: '加载账号列表失败',
    })
    accounts.value = []
  } finally {
    if (accountsRequestGate.isCurrent(requestId)) {
      accountsLoading.value = false
    }
  }
}

const loadVersionInfo = async () => {
  if (!directoryRequestGate.isActive()) return
  try {
    const info = await fetchSystemVersion(http)
    if (!directoryRequestGate.isActive()) return
    versionInfo.value = info
    updateStrmPath()
  } catch (error) {
    if (!directoryRequestGate.isActive()) return
    const failure = parseHttpError(error)
    if (failure.shouldNotify) console.error('加载系统版本信息失败：', failure.diagnostics)
    versionInfo.value = null
  }
}

const loadDirectoryData = async (id: number) => {
  if (!directoryRequestGate.isActive() || directoryLoading.value) return
  const requestId = directoryRequestGate.next()
  formDirty.reset()
  try {
    directoryLoading.value = true
    loading.value = true
    directoryLoaded.value = false
    directoryLoadFailed.value = false
    directoryLoadError.value = ''
    boundRulesGate.invalidate()
    boundRules.value = []
    boundRulesLoadError.value = ''
    syncPathFieldErrors.value = {}
    const directory = await fetchSyncPath(http, id)
    if (!directoryRequestGate.isCurrent(requestId)) return
    form.id = directory.id
    form.account_id = directory.account_id
    form.local_path = directory.local_path
    form.base_cid = directory.base_cid
    form.root_path_parts = directory.root_path_parts
    selectedRootLocalPath.value = directory.root_local_path || ''
    form.source_type = directory.source_type
    form.custom_config = directory.custom_config
    form.video_ext = directory.video_ext_arr || []
    form.meta_ext = directory.meta_ext_arr || []
    form.exclude_name = directory.exclude_name_arr || []
    form.exclude_name_regex = directory.exclude_name_regex_arr || []
    form.remote_path = directory.remote_path
    selectedDirPath.value = directory.remote_path
    Object.assign(
      minVideoSizeBaseline,
      createLosslessMiBBaseline(directory.min_video_size_bytes, { inheritValue: -1 }),
    )
    form.min_video_size_mib = minVideoSizeBaseline.displayMiB
    form.upload_meta = directory.upload_meta
    form.download_meta = directory.download_meta
    form.delete_dir = directory.delete_dir
    form.add_path = directory.add_path
    form.check_meta_mtime = directory.check_meta_mtime
    form.cron = directory.cron || ''
    form.enable_cron = directory.enable_cron !== false
    form.strm_base_url = directory.strm_base_url || ''
    updateStrmPath()
    if (form.strm_base_url) {
      updateStrmExample()
    }
    directoryLoaded.value = true
    formDirty.markSaved()
    if (directory.source_type !== 'local') {
      void loadBoundDirectoryUploads(directory.id)
    }
  } catch (error) {
    if (!directoryRequestGate.isCurrent(requestId)) return
    formDirty.reset()
    directoryLoadFailed.value = true
    const failure = parseHttpError(error, {
      publicMessages: { ...systemSettingsPublicMessages, ...syncPathPublicMessages },
      fallbackMessage: '加载同步目录失败',
    })
    if (failure.shouldNotify) {
      directoryLoadError.value = failure.message
      console.error('加载同步目录失败', failure.diagnostics)
    }
  } finally {
    if (directoryRequestGate.isCurrent(requestId)) {
      directoryLoading.value = false
      loading.value = false
    }
  }
}

const calculateStrmPath = (localPath: string, dirPath: string): string => {
  if (!localPath || !dirPath) return ''

  dirPath =
    form.source_type === '115' && selectedRootLocalPath.value
      ? selectedRootLocalPath.value
      : dirPath
  let cleanDirPath = dirPath
  if (versionInfo.value?.isWindows) {
    cleanDirPath = dirPath.replace(/^[/\\]+/, '').replace(/\//g, '\\')
  }
  let pathSeparator = '/'
  if (versionInfo.value?.isWindows) {
    pathSeparator = '\\'
  }
  return dirPath ? `${localPath}${pathSeparator}${cleanDirPath}` : localPath
}

const updateStrmPath = () => {
  if (form.source_type !== 'local') {
    form.strm_path = calculateStrmPath(form.local_path, selectedDirPath.value)
  } else {
    form.strm_path = form.local_path
  }
}

const openDirSelector = async (isLocalPath: boolean = false) => {
  showDirDialog.value = true
  tempSelectedDir.value = null
  directorySelectTarget.value = isLocalPath ? 'strmLocal' : 'source'
  selectedSourceType.value = isLocalPath ? 'local' : form.source_type
  selectedAccountId.value = form.account_id
  initialRootId.value = ''
  initialRootPath.value = ''
}

const confirmSelectDir = async () => {
  if (!showDirDialog.value || !tempSelectedDir.value) return

  const selectedDir = tempSelectedDir.value

  if (directorySelectTarget.value === 'strmLocal') {
    form.local_path = selectedDir.path ? selectedDir.path : selectedDir.name
    clearSyncPathFieldError('local_path')
  } else {
    form.base_cid = selectedDir.id
    clearSyncPathFieldError('base_cid')
    form.root_path_parts = selectedDir.root_path_parts
    selectedRootLocalPath.value = selectedDir.local_relative_path || ''
    form.remote_path = selectedDir.path
    selectedDirPath.value = selectedDir.path
    updateStrmPath()
  }

  showDirDialog.value = false
  tempSelectedDir.value = null
  directorySelectTarget.value = 'source'
}

const handleSubmit = async () => {
  if (
    !directoryRequestGate.isActive() ||
    !formRef.value ||
    loading.value ||
    importStrmSettingsLoading.value
  )
    return
  if (directoryLoadFailed.value || (isEditMode.value && !directoryLoaded.value)) {
    ElMessage.error('同步目录加载失败，请刷新后再保存')
    return
  }

  try {
    loading.value = true
    syncPathFieldErrors.value = {}
    try {
      await formRef.value.validate()
    } catch {
      void focusFirstInvalidField()
      return
    }
    if (!directoryRequestGate.isActive()) return
    updateStrmPath()
    const result = await syncDirectorySave.saveAndRun(
      isEditMode.value ? form.id : 0,
      buildSaveSyncPathPayload(),
      createIdempotencyKey.value,
      (saved) => {
        rotateIdempotencyKey()
        if (!directoryRequestGate.isActive()) return
        formDirty.markSaved()
        for (const warning of saved.warnings) {
          ElMessage.warning(warning)
        }
        if (saved.submitted) {
          ElMessage.success('已保存')
        } else {
          ElMessage.success(
            saved.message?.trim() || (isEditMode.value ? '编辑同步目录成功' : '添加同步目录成功'),
          )
        }
        returnToDirectoryList()
      },
    )
    if (!result && syncDirectorySave.shouldRotateIdempotencyKey.value) {
      rotateIdempotencyKey()
    }
    if (!directoryRequestGate.isActive()) return
    if (!result) {
      syncPathFieldErrors.value = {}
      for (const fieldError of syncDirectorySave.fieldErrors.value) {
        if (!fieldError.client_id) {
          setSyncPathFieldError(fieldError.field, fieldError.message)
        }
      }
      if (syncDirectorySave.errorMessage.value)
        ElMessage.error(syncDirectorySave.errorMessage.value)
      return
    }
  } catch (error) {
    if (shouldRotateDirectoryOperationIdempotencyKey(parseHttpError(error))) {
      rotateIdempotencyKey()
    }
    if (!directoryRequestGate.isActive()) return
    reportRequestError(error, isEditMode.value ? '编辑同步目录失败' : '添加同步目录失败')
  } finally {
    if (directoryRequestGate.isActive()) {
      loading.value = false
    }
  }
}

watch(
  [form, selectedDirPath, () => minVideoSizeBaseline.edited],
  () => {
    rotateIdempotencyKey()
  },
  { deep: true, flush: 'sync' },
)

watch(
  () => form.local_path,
  () => {
    updateStrmPath()
  },
)

onMounted(async () => {
  const id = route.params.id as string
  if (id) {
    isEditMode.value = true
    await Promise.all([loadVersionInfo(), loadDirectoryData(Number(id))])
  } else {
    await loadVersionInfo()
    if (directoryRequestGate.isActive()) {
      formDirty.markSaved()
    }
  }
})
</script>

<style scoped>
.sync-directory-form-page {
  width: 100%;
}

.dirty-dot {
  color: var(--qms-status-waiting);
  font-size: 10px;
  line-height: 1;
}

.form-help-list {
  margin: 4px 0;
  padding-left: 18px;
}

.emphasis-strong {
  color: var(--qms-text-primary);
  font-weight: 600;
}

.selected-path-inline {
  margin-top: 8px;
  padding: 8px 12px;
  background: var(--qms-bg-grouped);
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-control);
  font-size: var(--qms-font-size-micro, 12px);
  overflow-wrap: anywhere;
}

.path-label {
  color: var(--qms-text-secondary);
  font-weight: 500;
}

.path-url {
  color: var(--qms-text-primary);
  background: var(--qms-bg-surface);
  padding: 2px 6px;
  border-radius: 6px;
  border: 1px solid var(--qms-border-subtle);
  font-family: var(--qms-font-mono);
  word-break: break-word;
}

.strm-example-inline {
  margin-top: 8px;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  background: var(--qms-bg-grouped);
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-control);
  font-size: var(--qms-font-size-micro, 12px);
}

.bound-uploads-card {
  width: 100%;
  padding: 20px;
  margin-top: 16px;
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.bound-uploads-card__header {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.bound-uploads-card__heading {
  min-width: 0;
  flex: 1 1 240px;
}

.bound-uploads-card__title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.bound-uploads-card__desc {
  margin: 4px 0 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary);
  line-height: 1.5;
}

.bound-uploads-card__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.bound-uploads-card__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.bound-rules-alert {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 10px;
}

.bound-rules-alert :deep(.qms-settings-feedback-alert) {
  width: 100%;
}

.bound-uploads-empty {
  padding: 14px 16px;
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-sub, 13px);
}

.bound-rules-list {
  width: 100%;
}

.bound-rule-row {
  align-items: center;
  gap: 12px;
}

.bound-rule-info {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.bound-rule-title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.bound-rule-id {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  background: var(--qms-bg-surface);
  padding: 1px 7px;
  border-radius: var(--qms-radius-pill);
  border: 1px solid var(--qms-border-subtle);
}

.bound-rule-name {
  font-size: var(--qms-font-size-sub, 13.5px);
  font-weight: 500;
  color: var(--qms-text-primary);
  word-break: break-all;
}

.bound-rule-paths {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  word-break: break-all;
}

.bound-rule-arrow {
  color: var(--qms-text-muted);
}

.bound-rule-actions {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-shrink: 0;
}

.bound-rule-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.bind-dialog-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.bind-dialog-tip {
  margin: 0;
  font-size: var(--qms-font-size-sub, 13px);
  line-height: 1.55;
  color: var(--qms-text-secondary);
}

.bind-dialog-select {
  width: 100%;
}

.bind-dialog-footer {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.bind-dialog-footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

.sync-directory-form-page.is-mobile .bound-uploads-card {
  padding: 14px;
}

@media (max-width: 768px) {
  .bound-rule-row {
    flex-direction: column;
    align-items: flex-start;
  }

  .bound-rule-actions {
    width: 100%;
    justify-content: flex-end;
  }
}
</style>
