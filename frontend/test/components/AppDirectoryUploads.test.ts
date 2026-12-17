// @vitest-environment happy-dom
import axios from 'axios'
import {
  DOMWrapper,
  enableAutoUnmount,
  flushPromises,
  mount,
  type VueWrapper,
} from '@vue/test-utils'
import { ElInputNumber, ElMessage, ElSegmented, ElSelect, ElTooltip } from 'element-plus'
import { defineComponent, nextTick } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import EntityCard from '@/components/common/EntityCard.vue'
import AppDirectoryUploads from '@/views/sync/AppDirectoryUploads.vue'
import AppDirectoryUploadForm from '@/views/sync/AppDirectoryUploadForm.vue'
import { httpKey } from '@/http/client'
import type { DirectoryUploadRule } from '@/types/directoryUpload'
import { formatDateTime } from '@/utils/timeUtils'
import { createDeferred } from '../support/deferred'

const DialogStub = defineComponent({
  props: { modelValue: Boolean, title: String },
  emits: ['update:modelValue'],
  template:
    '<section v-if="modelValue" role="dialog" :data-title="title"><slot /><slot name="footer" /></section>',
})

const SelectorStub = defineComponent({
  name: 'DirectorySelector',
  props: ['rootId', 'rootPath', 'sourceType', 'accountId'],
  emits: ['update:modelValue', 'select', 'cancel'],
  template: '<div class="selector-stub" />',
})

const sampleAccounts = [
  { id: 1, name: '主 115 账号', source_type: '115' },
  { id: 2, name: '我的百度网盘', source_type: 'baidupan' },
  { id: 3, name: '家庭 OpenList', source_type: 'openlist' },
]

const sampleSyncPaths = [
  {
    id: 12,
    source_type: '115',
    account_id: 1,
    account_name: '主 115 账号',
    base_cid: 'cid-movies',
    local_path: '/strm/movies',
    remote_path: '/网盘/电影',
    enable_cron: true,
    custom_config: false,
    is_running: 0,
  },
  {
    id: 15,
    source_type: 'local',
    account_id: 0,
    account_name: '',
    base_cid: '/local/src',
    local_path: '/strm/local',
    remote_path: '/local/src',
    enable_cron: false,
    custom_config: false,
    is_running: 0,
  },
]

const boundRule: DirectoryUploadRule = {
  id: 101,
  sync_path_id: 12,
  account_id: 1,
  name: '电影下载监控',
  source_type: '115',
  enabled: true,
  monitor_path: '/downloads/movies',
  remote_root_path: '/网盘/电影/新片',
  remote_root_id: 'cid-new',
  recursive: true,
  upload_metadata: true,
  watch_mode: 'auto',
  startup_scan_enabled: true,
  processed_cache_ttl_seconds: 600,
  delete_source_after_success: false,
  ignore_patterns: ['*.tmp'],
  overwrite_mode: 'skip_same',
  strm_enabled: true,
  local_strm_path: '/strm/movies',
  custom_strm_config: false,
  strm_base_url: '',
  strm_url_path_mode: -1,
  min_video_size_bytes: null,
  refresh_media_servers: true,
  runtime_status: {
    rule_id: 101,
    configured_mode: 'auto',
    actual_mode: 'fsnotify',
    fallback_reason: '',
    last_scan_at: 1730000000000,
    last_scan_duration_ms: 85,
    last_scan_candidates: 4,
    last_scan_skipped: 0,
    last_error: '',
    pending_count: 2,
  },
}

const unboundRule: DirectoryUploadRule = {
  id: 102,
  sync_path_id: null,
  account_id: 1,
  name: '独立剧集监控',
  source_type: '115',
  enabled: false,
  monitor_path: '/downloads/tv',
  remote_root_path: '/网盘/电影/剧集',
  remote_root_id: 'cid-tv',
  recursive: true,
  upload_metadata: false,
  watch_mode: 'polling',
  startup_scan_enabled: true,
  processed_cache_ttl_seconds: 600,
  delete_source_after_success: true,
  ignore_patterns: [],
  overwrite_mode: 'replace_conflict',
  strm_enabled: false,
  local_strm_path: '',
  custom_strm_config: false,
  strm_base_url: '',
  strm_url_path_mode: -1,
  min_video_size_bytes: 100 * 1024 * 1024,
  refresh_media_servers: false,
  runtime_status: {
    rule_id: 102,
    configured_mode: 'polling',
    actual_mode: 'polling',
    fallback_reason: '',
    last_scan_at: 0,
    last_scan_duration_ms: 0,
    last_scan_candidates: 0,
    last_scan_skipped: 0,
    last_error: '监控目录暂不可访问',
    pending_count: 0,
  },
}

const createTestRouter = () =>
  createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/directory-uploads', name: 'directory-uploads', component: { template: '<div />' } },
      {
        path: '/directory-upload/add',
        name: 'directory-upload-add',
        component: { template: '<div />' },
      },
      {
        path: '/directory-upload/edit/:id',
        name: 'directory-upload-edit',
        component: { template: '<div />' },
      },
    ],
  })

const field = (wrapper: VueWrapper, label: string) =>
  wrapper
    .findAll('.el-form-item')
    .find((item) => item.find('.el-form-item__label').text() === label)!

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('独立目录监控列表页 (AppDirectoryUploads)', () => {
  const mountList = async (initialRules: DirectoryUploadRule[] = [boundRule, unboundRule]) => {
    const adapter = vi.fn(async (config) => {
      const url = config.url ?? ''
      let data: unknown = null
      let message = ''
      if (config.method === 'get' && url === '/api/directory-uploads') {
        data = { items: initialRules, total: initialRules.length }
      } else if (config.method === 'get' && url === '/api/account/list') {
        data = sampleAccounts
      } else if (config.method === 'get' && url === '/api/sync/path-list') {
        data = { list: sampleSyncPaths, total: sampleSyncPaths.length }
      } else if (config.method === 'post' && url.endsWith('/scan')) {
        data = { rule_id: 101, accepted: 3 }
        message = '目录监控扫描已完成'
      } else if (config.method === 'post' && url.endsWith('/unbind')) {
        data = { ...boundRule, sync_path_id: null }
        message = '已解绑为独立目录监控规则'
      } else if (config.method === 'post' && url.endsWith('/bind')) {
        data = { ...unboundRule, sync_path_id: 12 }
        message = '已绑定到同步目录'
      } else if (config.method === 'post' && url.endsWith('/enabled')) {
        const parsed = JSON.parse(config.data)
        data = { ...boundRule, enabled: parsed.enabled }
        message = parsed.enabled ? '已启用目录监控规则' : '已停用目录监控规则'
      } else if (config.method === 'put' && url.startsWith('/api/directory-uploads/')) {
        const parsed = JSON.parse(config.data)
        data = { ...boundRule, ...parsed }
        message = '目录监控规则已更新'
      } else if (config.method === 'delete' && url.startsWith('/api/directory-uploads/')) {
        data = { id: 102 }
        message = '目录监控规则已删除'
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, message, warnings: [], data },
      }
    })

    const router = createTestRouter()
    await router.push('/directory-uploads')
    await router.isReady()
    const pushSpy = vi.spyOn(router, 'push')

    const wrapper = mount(AppDirectoryUploads, {
      attachTo: document.body,
      global: {
        plugins: [router],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<div><slot name="actions" /><slot name="stats" /></div>' },
          PageStats: true,
          ElDialog: DialogStub,
        },
      },
    })
    await flushPromises()
    return { wrapper, adapter, pushSpy }
  }

  it('展示绑定/独立徽章、账号路径与运行态，并支持筛选、扫描、启停、绑定/解绑与删除', async () => {
    const { wrapper, adapter, pushSpy } = await mountList()

    expect(wrapper.findAll('.rule-card')).toHaveLength(2)
    expect(wrapper.text()).toContain('已绑定同步目录')
    expect(wrapper.text()).toContain('独立监控')
    expect(wrapper.text()).toContain('主 115 账号')
    expect(wrapper.text()).toContain('/downloads/movies')
    expect(wrapper.text()).toContain('/网盘/电影/新片')
    expect(wrapper.text()).toContain('实时监听')
    expect(wrapper.text()).toContain('待上传 2')
    expect(wrapper.text()).toContain('监控目录暂不可访问')

    // 分段筛选：仅查看独立监控
    const segmented = wrapper.getComponent(ElSegmented)
    segmented.vm.$emit('update:modelValue', 'unbound')
    await flushPromises()
    expect(wrapper.findAll('.rule-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('独立剧集监控')

    // 快捷绑定同步目录
    await wrapper.get('button[aria-label="绑定同步目录"]').trigger('click')
    await flushPromises()
    const bindDialog = wrapper.get('[data-title="绑定到同步目录"]')
    bindDialog.getComponent(ElSelect).vm.$emit('update:modelValue', 12)
    await nextTick()
    await bindDialog
      .findAll('button')
      .find((btn) => btn.text().trim() === '确定绑定')!
      .trigger('click')
    await flushPromises()
    const bindCall = adapter.mock.calls.find(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads/102/bind',
    )
    expect(bindCall).toBeDefined()
    expect(JSON.parse(bindCall![0].data)).toEqual({ sync_path_id: 12 })

    // 切回全部，立即扫描规则 #101
    segmented.vm.$emit('update:modelValue', 'all')
    await flushPromises()
    await wrapper.findAll('button[aria-label="立即扫描"]')[0]!.trigger('click')
    await flushPromises()
    expect(
      adapter.mock.calls.some(
        ([config]) => config.method === 'post' && config.url === '/api/directory-uploads/101/scan',
      ),
    ).toBe(true)
    expect(ElMessage.success).toHaveBeenCalledWith(expect.stringContaining('已加入 3 个候选文件'))

    // 停用规则 #101（仅提交 enabled，避免整包缓存覆写并发修改的删源/覆盖策略）
    await wrapper.findAll('[role="switch"]')[0]!.trigger('click')
    await flushPromises()
    const toggleCall = adapter.mock.calls.find(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads/101/enabled',
    )
    expect(toggleCall).toBeDefined()
    expect(JSON.parse(toggleCall![0].data)).toEqual({ enabled: false })
    expect(
      adapter.mock.calls.some(
        ([config]) => config.method === 'put' && config.url === '/api/directory-uploads/101',
      ),
    ).toBe(false)

    // 解绑规则 #101
    await wrapper.findAll('button[aria-label="解绑同步目录"]')[0]!.trigger('click')
    const findVisiblePopovers = (selector: string) =>
      new DOMWrapper(document.body).findAll(selector).filter((popup) => popup.isVisible())
    await vi.waitFor(() =>
      expect(findVisiblePopovers('.qms-inline-confirm[aria-label*="解绑"]')).toHaveLength(1),
    )
    const unbindPopover = findVisiblePopovers('.qms-inline-confirm[aria-label*="解绑"]')[0]!
    await unbindPopover
      .findAll('button')
      .find((btn) => btn.text().trim() === '确定解绑')!
      .trigger('click')
    await flushPromises()
    expect(
      adapter.mock.calls.some(
        ([config]) =>
          config.method === 'post' && config.url === '/api/directory-uploads/101/unbind',
      ),
    ).toBe(true)

    // 删除规则 #102
    await wrapper.findAll('button[aria-label="删除目录监控"]')[1]!.trigger('click')
    await vi.waitFor(() =>
      expect(findVisiblePopovers('.qms-inline-confirm[aria-label*="删除"]')).toHaveLength(1),
    )
    const deletePopover = findVisiblePopovers('.qms-inline-confirm[aria-label*="删除"]')[0]!
    await deletePopover
      .findAll('button')
      .find((btn) => btn.text().trim() === '确定删除')!
      .trigger('click')
    await flushPromises()
    expect(
      adapter.mock.calls.some(
        ([config]) => config.method === 'delete' && config.url === '/api/directory-uploads/102',
      ),
    ).toBe(true)

    // 新建与编辑路由跳转
    const strmResultsBtn = wrapper.get('button[aria-label="查看 STRM 后处理结果"]')
    expect(strmResultsBtn.classes()).toContain('is-circle')
    const strmResultsTooltip = wrapper
      .findAllComponents(ElTooltip)
      .find((t) => t.props('content') === '查看 STRM 后处理结果（Webhook / 上传触发）')
    expect(strmResultsTooltip).toBeDefined()
    expect(strmResultsTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(strmResultsTooltip!.props('popperOptions')).toMatchObject({ strategy: 'fixed' })

    await wrapper
      .findAll('button')
      .find((btn) => btn.text().includes('新建目录监控'))!
      .trigger('click')
    expect(pushSpy).toHaveBeenCalledWith({ name: 'directory-upload-add' })

    await wrapper.get('button[aria-label="编辑目录监控"]').trigger('click')
    expect(pushSpy).toHaveBeenCalledWith({ name: 'directory-upload-edit', params: { id: 101 } })
  })

  it('上次扫描展示相对时间与绝对时间提示，并附带候选/跳过/耗时统计，未扫描显示尚未扫描', async () => {
    const recentScanAt = Date.now() - 10 * 60_000
    const scannedRule: DirectoryUploadRule = {
      ...boundRule,
      runtime_status: {
        ...boundRule.runtime_status!,
        last_scan_at: recentScanAt,
        last_scan_candidates: 12,
        last_scan_skipped: 3,
        last_scan_duration_ms: 1500,
      },
    }
    const { wrapper } = await mountList([scannedRule, unboundRule])
    const cards = wrapper.findAllComponents(EntityCard)
    expect(cards).toHaveLength(2)

    expect(cards[0]!.text()).toContain('上次扫描')
    expect(cards[0]!.text()).toContain('10 分钟前')
    expect(cards[0]!.text()).toContain('候选 12 · 跳过 3 · 耗时 1.5 秒')

    const scanTooltip = cards[0]!
      .findAllComponents(ElTooltip)
      .find((t) => t.props('content') === formatDateTime(recentScanAt))
    expect(scanTooltip).toBeDefined()
    expect(scanTooltip!.props('popperClass')).toBe('qms-contained-tooltip')
    expect(scanTooltip!.props('popperOptions')).toMatchObject({ strategy: 'fixed' })

    expect(cards[1]!.text()).toContain('尚未扫描')
    expect(cards[1]!.text()).not.toContain('候选 ')
  })
})

describe('独立目录监控表单页 (AppDirectoryUploadForm)', () => {
  const mountForm = async (
    path: string,
    options?: {
      syncPaths?: typeof sampleSyncPaths
      ruleResponse?: () => Promise<unknown>
      saveResponse?: (data: unknown) => Promise<unknown>
    },
  ) => {
    const syncPaths = options?.syncPaths ?? sampleSyncPaths
    const adapter = vi.fn(async (config) => {
      const url = config.url ?? ''
      let status = 200
      let body: Record<string, unknown> = { status: 200, message: '', warnings: [], data: null }
      if (config.method === 'get' && url === '/api/sync/path-list') {
        body.data = { list: syncPaths, total: syncPaths.length }
      } else if (config.method === 'get' && url === '/api/account/list') {
        body.data = sampleAccounts
      } else if (config.method === 'get' && url.startsWith('/api/directory-uploads/')) {
        if (options?.ruleResponse) {
          const custom = (await options.ruleResponse()) as {
            status: number
            body: Record<string, unknown>
          }
          status = custom.status
          body = custom.body
        } else {
          body.data = unboundRule
        }
      } else if (config.method === 'post' || config.method === 'put') {
        if (options?.saveResponse) {
          const custom = (await options.saveResponse(JSON.parse(config.data))) as {
            status: number
            body: Record<string, unknown>
          }
          status = custom.status
          body = custom.body
        } else {
          body = {
            status: config.method === 'post' ? 201 : 200,
            message: config.method === 'post' ? '目录监控规则已创建' : '目录监控规则已更新',
            warnings: [],
            data: { ...boundRule, id: 200 },
          }
          status = body.status as number
        }
      }
      return {
        config,
        status,
        statusText: status >= 400 ? 'Error' : 'OK',
        headers: {},
        data: body,
      }
    })

    const router = createTestRouter()
    await router.push(path)
    await router.isReady()
    const replaceSpy = vi.spyOn(router, 'replace')

    const wrapper = mount(AppDirectoryUploadForm, {
      attachTo: document.body,
      global: {
        plugins: [router],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<div><slot name="actions" /></div>' },
          DirectorySelector: SelectorStub,
          ElDialog: DialogStub,
        },
      },
    })
    await flushPromises()
    return { wrapper, adapter, replaceSpy }
  }

  it('通过 ?sync_path_id=12 预填进入绑定模式，锁定同步目录属性并限定网盘目录选择器子树', async () => {
    const { wrapper, adapter, replaceSpy } = await mountForm(
      '/directory-upload/add?sync_path_id=12',
    )

    expect(wrapper.get('.bound-summary').text()).toContain('主 115 账号')
    expect(wrapper.get('.bound-summary').text()).toContain('/网盘/电影')
    expect(wrapper.get('.bound-summary').text()).toContain('/strm/movies')
    expect(
      (field(wrapper, '本地 STRM 输出目录').get('input').element as HTMLInputElement).disabled,
    ).toBe(true)

    // 打开远端目录选择器，应自动限定在同步目录子树下
    await field(wrapper, '远端上传目录').get('button').trigger('click')
    await nextTick()
    const selector = wrapper.getComponent(SelectorStub)
    expect(selector.props()).toMatchObject({
      sourceType: '115',
      accountId: 1,
      rootId: 'cid-movies',
      rootPath: '/网盘/电影',
    })
    selector.vm.$emit('update:modelValue', {
      id: 'cid-sub',
      path: '/网盘/电影/4K',
      name: '4K',
    })
    await nextTick()
    selector.vm.$emit('select')
    await flushPromises()

    await field(wrapper, '本地监控目录').get('input').setValue('/downloads/4k')
    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '创建监控规则')!
      .trigger('click')
    await flushPromises()

    const postCall = adapter.mock.calls.find(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads',
    )
    expect(postCall).toBeDefined()
    expect(JSON.parse(postCall![0].data)).toMatchObject({
      sync_path_id: 12,
      account_id: 1,
      source_type: '115',
      monitor_path: '/downloads/4k',
      remote_root_path: '/网盘/电影/4K',
      remote_root_id: 'cid-sub',
      local_strm_path: '/strm/movies',
    })
    expect(replaceSpy).toHaveBeenCalledWith({ name: 'directory-uploads' })
  })

  it('独立监控模式可自由配置网盘来源、STRM 参数并透传 400 field_errors', async () => {
    let attempt = 0
    const { wrapper, adapter, replaceSpy } = await mountForm('/directory-upload/add', {
      saveResponse: async () => {
        attempt += 1
        if (attempt === 1) {
          return {
            status: 400,
            body: {
              status: 400,
              error_code: 'INVALID_REQUEST',
              message: '监控目录不能等于 STRM 本地目录',
              data: null,
              instance: '/request-errors/ComponentTestFailure0001',
              field_errors: [{ field: 'monitor_path', message: '监控目录不能等于 STRM 本地目录' }],
            },
          }
        }
        return {
          status: 201,
          body: {
            status: 201,
            message: '目录监控规则已创建',
            warnings: [],
            data: { ...unboundRule, id: 201 },
          },
        }
      },
    })

    // 选择百度网盘与账号
    const sourceSelect = field(wrapper, '网盘来源').getComponent(ElSelect)
    sourceSelect.vm.$emit('update:modelValue', 'baidupan')
    sourceSelect.vm.$emit('change', 'baidupan')
    await nextTick()

    const accountSelect = field(wrapper, '网盘账号').getComponent(ElSelect)
    accountSelect.vm.$emit('update:modelValue', 2)
    accountSelect.vm.$emit('change', 2)
    await nextTick()

    await field(wrapper, '规则名称').get('input').setValue('百度独立监控')
    await field(wrapper, '本地监控目录').get('input').setValue('/downloads/bd')

    await field(wrapper, '远端上传目录').get('button').trigger('click')
    await nextTick()
    const selector = wrapper.getComponent(SelectorStub)
    expect(selector.props()).toMatchObject({
      sourceType: 'baidupan',
      accountId: 2,
      rootId: '',
      rootPath: '',
    })
    selector.vm.$emit('update:modelValue', { id: '/movies', path: '/movies', name: 'movies' })
    await nextTick()
    selector.vm.$emit('select')
    await flushPromises()

    await field(wrapper, '本地 STRM 输出目录').get('input').setValue('/strm/bd')
    await field(wrapper, 'STRM 直连地址').get('input').setValue('http://qms.local:12333')

    // 首次提交收到 400 field_errors，在字段下展示并不跳转
    const submitBtn = () =>
      wrapper.findAll('button').find((btn) => btn.text().trim() === '创建监控规则')!
    await submitBtn().trigger('click')
    await flushPromises()

    await vi.waitFor(() =>
      expect(field(wrapper, '本地监控目录').text()).toContain('监控目录不能等于 STRM 本地目录'),
    )
    expect(ElMessage.error).toHaveBeenCalledWith('监控目录不能等于 STRM 本地目录')
    expect(replaceSpy).not.toHaveBeenCalled()

    // 修正后再次提交成功
    await field(wrapper, '本地监控目录').get('input').setValue('/downloads/bd-fixed')
    await submitBtn().trigger('click')
    await flushPromises()

    const postCalls = adapter.mock.calls.filter(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads',
    )
    expect(postCalls).toHaveLength(2)
    expect(JSON.parse(postCalls[1]![0].data)).toMatchObject({
      sync_path_id: null,
      source_type: 'baidupan',
      account_id: 2,
      name: '百度独立监控',
      monitor_path: '/downloads/bd-fixed',
      remote_root_path: '/movies',
      strm_enabled: true,
      local_strm_path: '/strm/bd',
      strm_base_url: 'http://qms.local:12333',
      refresh_media_servers: true,
    })
    expect(replaceSpy).toHaveBeenCalledWith({ name: 'directory-uploads' })
  })

  it('编辑模式遇到 404 时展示错误提示并锁定保存按钮', async () => {
    const { wrapper } = await mountForm('/directory-upload/edit/999', {
      ruleResponse: async () => ({
        status: 404,
        body: {
          status: 404,
          error_code: 'DIRECTORY_UPLOAD_RULE_NOT_FOUND',
          message: '目录监控规则不存在',
          data: null,
          instance: '/request-errors/ComponentTestFailure0002',
        },
      }),
    })

    expect(wrapper.get('.load-error-banner').text()).toContain('目录监控规则不存在')
    const saveBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '保存修改')!
    expect(saveBtn.attributes('disabled')).toBeDefined()
  })

  it('编辑模式当 loadSyncPaths 先于 loadRule 返回时，仍能对齐绑定同步目录属性并保留远端上传路径', async () => {
    const ruleDeferred = createDeferred<{ status: number; body: Record<string, unknown> }>()
    const { wrapper, adapter, replaceSpy } = await mountForm('/directory-upload/edit/101', {
      ruleResponse: () => ruleDeferred.promise,
    })

    // 此时 /api/sync/path-list 已返回，/api/directory-uploads/101 尚未返回
    expect(
      adapter.mock.calls.some(
        ([config]) => config.method === 'get' && config.url === '/api/sync/path-list',
      ),
    ).toBe(true)

    ruleDeferred.resolve({
      status: 200,
      body: {
        status: 200,
        message: '',
        warnings: [],
        data: {
          ...boundRule,
          source_type: 'openlist',
          account_id: 99,
          local_strm_path: '/stale/strm-path',
          remote_root_path: '/网盘/电影/新片',
          remote_root_id: 'cid-new',
        },
      },
    })
    await flushPromises()

    expect(wrapper.get('.bound-summary').text()).toContain('主 115 账号')
    expect(wrapper.get('.bound-summary').text()).toContain('/strm/movies')
    expect(
      (field(wrapper, '本地 STRM 输出目录').get('input').element as HTMLInputElement).value,
    ).toBe('/strm/movies')
    expect((field(wrapper, '远端上传目录').get('input').element as HTMLInputElement).value).toBe(
      '/网盘/电影/新片',
    )

    // 防重缓存时长下限应为 1 秒
    expect(field(wrapper, '防重缓存时长').getComponent(ElInputNumber).props('min')).toBe(1)

    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '保存修改')!
      .trigger('click')
    await flushPromises()

    const putCall = adapter.mock.calls.find(
      ([config]) => config.method === 'put' && config.url === '/api/directory-uploads/101',
    )
    expect(putCall).toBeDefined()
    expect(JSON.parse(putCall![0].data)).toMatchObject({
      sync_path_id: 12,
      source_type: '115',
      account_id: 1,
      local_strm_path: '/strm/movies',
      remote_root_path: '/网盘/电影/新片',
      remote_root_id: 'cid-new',
    })
    expect(replaceSpy).toHaveBeenCalledWith({ name: 'directory-uploads' })
  })

  it('关闭 strm_enabled 时，隐藏的 STRM 地址与过滤列表不泄漏到提交载荷', async () => {
    const { wrapper, adapter } = await mountForm('/directory-upload/edit/102', {
      ruleResponse: async () => ({
        status: 200,
        body: {
          status: 200,
          message: '',
          warnings: [],
          data: {
            ...unboundRule,
            strm_enabled: true,
            local_strm_path: '/strm/tv',
            custom_strm_config: true,
            strm_base_url: 'http://qms.local:12333',
            strm_url_path_mode: 2,
            video_exts_json: '[".mkv"]',
            meta_exts_json: '[".nfo"]',
            exclude_names_json: '["sample"]',
            exclude_name_regexes_json: '["^tmp"]',
          },
        },
      }),
    })

    await field(wrapper, '上传后生成 STRM').get('[role="switch"]').trigger('click')
    await nextTick()
    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '保存修改')!
      .trigger('click')
    await flushPromises()

    const putCall = adapter.mock.calls.find(
      ([config]) => config.method === 'put' && config.url === '/api/directory-uploads/102',
    )
    expect(putCall).toBeDefined()
    expect(JSON.parse(putCall![0].data)).toMatchObject({
      strm_enabled: false,
      custom_strm_config: false,
      strm_base_url: '',
      strm_url_path_mode: -1,
      video_exts: [],
      meta_exts: [],
      exclude_names: [],
      exclude_name_regexes: [],
    })
  })

  it('绑定模式关闭 custom_strm_config 时，隐藏的 STRM 地址与路径模式不泄漏到提交载荷', async () => {
    const { wrapper, adapter } = await mountForm('/directory-upload/edit/101', {
      ruleResponse: async () => ({
        status: 200,
        body: {
          status: 200,
          message: '',
          warnings: [],
          data: {
            ...boundRule,
            strm_enabled: true,
            custom_strm_config: true,
            strm_base_url: 'http://bound.local:12333',
            strm_url_path_mode: 1,
            video_exts_json: '[".mp4"]',
          },
        },
      }),
    })

    await field(wrapper, '自定义 STRM 过滤').get('[role="switch"]').trigger('click')
    await nextTick()
    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '保存修改')!
      .trigger('click')
    await flushPromises()

    const putCall = adapter.mock.calls.find(
      ([config]) => config.method === 'put' && config.url === '/api/directory-uploads/101',
    )
    expect(putCall).toBeDefined()
    expect(JSON.parse(putCall![0].data)).toMatchObject({
      sync_path_id: 12,
      strm_enabled: true,
      custom_strm_config: false,
      strm_base_url: '',
      strm_url_path_mode: -1,
      video_exts: [],
      meta_exts: [],
      exclude_names: [],
      exclude_name_regexes: [],
    })
  })

  it('编辑路由携带非数字 :id 参数时展示错误提示，不陷入永久加载也不请求详情接口', async () => {
    const { wrapper, adapter } = await mountForm('/directory-upload/edit/abc')

    expect(wrapper.get('.load-error-banner').text()).toContain('无效的目录监控规则 ID')
    expect(
      wrapper.findAll('button').find((btn) => btn.text().trim() === '重新加载'),
    ).toBeUndefined()
    const saveBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '保存修改')!
    expect(saveBtn.attributes('disabled')).toBeDefined()
    expect(saveBtn.classes()).not.toContain('is-loading')
    expect(
      adapter.mock.calls.some(([config]) =>
        (config.url ?? '').startsWith('/api/directory-uploads/'),
      ),
    ).toBe(false)
  })

  it('切换绑定到不同账号或来源的同步目录时，即使路径仍在子树内也会重置远端目录与 ID', async () => {
    const multiSyncPaths = [
      ...sampleSyncPaths,
      {
        id: 13,
        source_type: '115',
        account_id: 9,
        account_name: '备用 115 账号',
        base_cid: 'cid-movies-account-b',
        local_path: '/strm/movies-b',
        remote_path: '/网盘/电影',
        enable_cron: true,
        custom_config: false,
        is_running: 0,
      },
      {
        id: 14,
        source_type: 'baidupan',
        account_id: 9,
        account_name: '同 ID 百度账号',
        base_cid: '/网盘/电影',
        local_path: '/strm/movies-bd',
        remote_path: '/网盘/电影',
        enable_cron: true,
        custom_config: false,
        is_running: 0,
      },
    ]
    const { wrapper, adapter } = await mountForm('/directory-upload/add?sync_path_id=12', {
      syncPaths: multiSyncPaths,
    })

    // 先在账号 1 下选择子目录 /网盘/电影/4K (cid-account-a-4k)
    await field(wrapper, '远端上传目录').get('button').trigger('click')
    await nextTick()
    const selector = wrapper.getComponent(SelectorStub)
    selector.vm.$emit('update:modelValue', {
      id: 'cid-account-a-4k',
      path: '/网盘/电影/4K',
      name: '4K',
    })
    await nextTick()
    selector.vm.$emit('select')
    await flushPromises()
    expect((field(wrapper, '远端上传目录').get('input').element as HTMLInputElement).value).toBe(
      '/网盘/电影/4K',
    )

    // 切换到不同账号（account_id=9）但根路径同为 /网盘/电影 的同步目录 #13
    const syncSelect = field(wrapper, '绑定同步目录').getComponent(ElSelect)
    syncSelect.vm.$emit('update:modelValue', 13)
    syncSelect.vm.$emit('change', 13)
    await nextTick()
    expect((field(wrapper, '远端上传目录').get('input').element as HTMLInputElement).value).toBe(
      '/网盘/电影',
    )

    await field(wrapper, '本地监控目录').get('input').setValue('/downloads/movies-b')
    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '创建监控规则')!
      .trigger('click')
    await flushPromises()

    const firstPost = adapter.mock.calls.find(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads',
    )
    expect(firstPost).toBeDefined()
    expect(JSON.parse(firstPost![0].data)).toMatchObject({
      sync_path_id: 13,
      source_type: '115',
      account_id: 9,
      remote_root_path: '/网盘/电影',
      remote_root_id: 'cid-movies-account-b',
    })

    // 在账号 9（115）下选子目录后再切换到同 account_id=9 但不同 source_type=baidupan 的同步目录 #14
    await field(wrapper, '远端上传目录').get('button').trigger('click')
    await nextTick()
    const selectorAfter = wrapper.getComponent(SelectorStub)
    selectorAfter.vm.$emit('update:modelValue', {
      id: 'cid-account-b-sub',
      path: '/网盘/电影/HDR',
      name: 'HDR',
    })
    await nextTick()
    selectorAfter.vm.$emit('select')
    await flushPromises()

    syncSelect.vm.$emit('update:modelValue', 14)
    syncSelect.vm.$emit('change', 14)
    await nextTick()
    expect((field(wrapper, '远端上传目录').get('input').element as HTMLInputElement).value).toBe(
      '/网盘/电影',
    )

    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '创建监控规则')!
      .trigger('click')
    await flushPromises()

    const postCalls = adapter.mock.calls.filter(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads',
    )
    expect(postCalls).toHaveLength(2)
    expect(JSON.parse(postCalls[1]![0].data)).toMatchObject({
      sync_path_id: 14,
      source_type: 'baidupan',
      account_id: 9,
      remote_root_path: '/网盘/电影',
      remote_root_id: '/网盘/电影',
    })
  })

  it('切换绑定到同来源同账号的同步目录时保留合法子目录，115 远端 ID 为空时仍重置', async () => {
    const sameAccountSyncPaths = [
      ...sampleSyncPaths,
      {
        id: 16,
        source_type: '115',
        account_id: 1,
        account_name: '主 115 账号',
        base_cid: 'cid-pan-root',
        local_path: '/strm/all',
        remote_path: '/网盘',
        enable_cron: true,
        custom_config: false,
        is_running: 0,
      },
    ]
    const { wrapper, adapter } = await mountForm('/directory-upload/add?sync_path_id=12', {
      syncPaths: sameAccountSyncPaths,
    })

    // 在账号 1 下选择合法子目录（含非空 CID）
    await field(wrapper, '远端上传目录').get('button').trigger('click')
    await nextTick()
    const selector = wrapper.getComponent(SelectorStub)
    selector.vm.$emit('update:modelValue', {
      id: 'cid-sub-4k',
      path: '/网盘/电影/4K',
      name: '4K',
    })
    await nextTick()
    selector.vm.$emit('select')
    await flushPromises()

    // 切换到同一来源同一账号且包含该子目录的同步目录 #16，应保留原合法子目录与 CID
    const syncSelect = field(wrapper, '绑定同步目录').getComponent(ElSelect)
    syncSelect.vm.$emit('update:modelValue', 16)
    syncSelect.vm.$emit('change', 16)
    await nextTick()

    await field(wrapper, '本地监控目录').get('input').setValue('/downloads/same-account')
    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '创建监控规则')!
      .trigger('click')
    await flushPromises()

    const firstPost = adapter.mock.calls.find(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads',
    )
    expect(firstPost).toBeDefined()
    expect(JSON.parse(firstPost![0].data)).toMatchObject({
      sync_path_id: 16,
      source_type: '115',
      account_id: 1,
      remote_root_path: '/网盘/电影/4K',
      remote_root_id: 'cid-sub-4k',
    })

    // 若 115 远端 ID 为空，再切回同来源同账号的同步目录 #12 时应重置为同步目录默认路径与 base_cid
    await field(wrapper, '远端上传目录').get('button').trigger('click')
    await nextTick()
    const selectorEmptyId = wrapper.getComponent(SelectorStub)
    selectorEmptyId.vm.$emit('update:modelValue', {
      id: '',
      path: '/网盘/电影/无ID目录',
      name: '无ID目录',
    })
    await nextTick()
    selectorEmptyId.vm.$emit('select')
    await flushPromises()

    syncSelect.vm.$emit('update:modelValue', 12)
    syncSelect.vm.$emit('change', 12)
    await nextTick()
    expect((field(wrapper, '远端上传目录').get('input').element as HTMLInputElement).value).toBe(
      '/网盘/电影',
    )

    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '创建监控规则')!
      .trigger('click')
    await flushPromises()

    const postCalls = adapter.mock.calls.filter(
      ([config]) => config.method === 'post' && config.url === '/api/directory-uploads',
    )
    expect(postCalls).toHaveLength(2)
    expect(JSON.parse(postCalls[1]![0].data)).toMatchObject({
      sync_path_id: 12,
      source_type: '115',
      account_id: 1,
      remote_root_path: '/网盘/电影',
      remote_root_id: 'cid-movies',
    })
  })

  it.each([
    {
      label: '未编辑 1 B 时保持无损往返并提示精确字节',
      initialBytes: 1,
      expectedDisplay: 0,
      expectedHint: '1 B',
      nextInput: undefined,
      expectedSubmitted: 1,
    },
    {
      label: '加载 524288 B 回显 0.5 MiB 且主动编辑为 1.5 MiB 精确提交 1572864 B',
      initialBytes: 524288,
      expectedDisplay: 0.5,
      expectedHint: undefined,
      nextInput: 1.5,
      expectedSubmitted: 1572864,
    },
    {
      label: '加载 1572864 B 回显 1.5 MiB 且切回 -1 时提交唯一继承语义 null',
      initialBytes: 1572864,
      expectedDisplay: 1.5,
      expectedHint: undefined,
      nextInput: -1,
      expectedSubmitted: null,
    },
  ])(
    '最小视频大小：$label',
    async ({ initialBytes, expectedDisplay, expectedHint, nextInput, expectedSubmitted }) => {
      const { wrapper, adapter } = await mountForm('/directory-upload/edit/102', {
        ruleResponse: async () => ({
          status: 200,
          body: {
            status: 200,
            message: '',
            warnings: [],
            data: { ...unboundRule, min_video_size_bytes: initialBytes },
          },
        }),
      })

      const sizeField = field(wrapper, '最小视频大小')
      expect(sizeField.text()).toContain('MB')
      if (expectedHint) {
        expect(sizeField.text()).toContain(expectedHint)
      }

      const control = sizeField.getComponent(ElInputNumber)
      expect(control.props('modelValue')).toBe(expectedDisplay)

      if (nextInput !== undefined) {
        control.vm.$emit('update:modelValue', nextInput)
        await flushPromises()
      }

      await wrapper
        .findAll('button')
        .find((btn) => btn.text().trim() === '保存修改')!
        .trigger('click')
      await flushPromises()

      const putCall = adapter.mock.calls.find(
        ([config]) => config.method === 'put' && config.url === '/api/directory-uploads/102',
      )!
      expect(JSON.parse(putCall[0].data).min_video_size_bytes).toBe(expectedSubmitted)
    },
  )

  it('新建模式含 ?sync_path_id 预填回填后不误报脏态，修改字段后展示未保存提示', async () => {
    const prefilled = await mountForm('/directory-upload/add?sync_path_id=12')
    expect(prefilled.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
    await field(prefilled.wrapper, '规则名称').get('input').setValue('新电影监控')
    await nextTick()
    const hint = prefilled.wrapper.find('.qms-form-footer__dirty-hint')
    expect(hint.exists()).toBe(true)
    expect(hint.attributes('aria-live')).toBe('polite')
    expect(hint.text()).toContain('有未保存的修改')
  })

  it('编辑模式回填后不误报脏态，修改后显示未保存提示并在保存成功后清除', async () => {
    const edited = await mountForm('/directory-upload/edit/102')
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
    await field(edited.wrapper, '规则名称').get('input').setValue('已修改规则')
    await nextTick()
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(true)
    await edited.wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '保存修改')!
      .trigger('click')
    await flushPromises()
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
  })

  it('编辑模式加载失败或路由 ID 非法时不误报脏态', async () => {
    const notFound = await mountForm('/directory-upload/edit/999', {
      ruleResponse: async () => ({
        status: 404,
        body: {
          status: 404,
          error_code: 'DIRECTORY_UPLOAD_RULE_NOT_FOUND',
          message: '目录监控规则不存在',
          data: null,
          instance: '/request-errors/ComponentTestFailure0002',
        },
      }),
    })
    expect(notFound.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)

    const invalid = await mountForm('/directory-upload/edit/abc')
    expect(invalid.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
  })

  it('表单提交与脏态比对保留远端根目录尾随空格，避免裁成相邻目录', async () => {
    const trailingSpaceRule: DirectoryUploadRule = {
      ...unboundRule,
      source_type: 'openlist',
      account_id: 3,
      remote_root_path: '/alist/media ',
      remote_root_id: '',
    }
    const { wrapper, adapter } = await mountForm('/directory-upload/edit/102', {
      ruleResponse: async () => ({
        status: 200,
        body: { status: 200, message: '', warnings: [], data: trailingSpaceRule },
      }),
    })
    expect(wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)

    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '保存修改')!
      .trigger('click')
    await flushPromises()

    const putCall = adapter.mock.calls.find(
      ([config]) => config.method === 'put' && config.url === '/api/directory-uploads/102',
    )!
    expect(JSON.parse(putCall[0].data).remote_root_path).toBe('/alist/media ')
  })
})
