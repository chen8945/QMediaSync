// @vitest-environment happy-dom
import axios, { AxiosError, CanceledError, type InternalAxiosRequestConfig } from 'axios'
import { flushPromises, mount, shallowMount, type VueWrapper } from '@vue/test-utils'
import ElementPlus, {
  ElForm,
  ElFormItem,
  ElMessage,
  ElMessageBox,
  ElOption,
  ElSelect,
  type MessageBoxData,
} from 'element-plus'
import { createPinia } from 'pinia'
import { defineComponent, h, nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ScrapeReScrapeDialog from '@/components/scrape/ScrapeReScrapeDialog.vue'
import ScrapeRecordDetailDialog from '@/components/scrape/ScrapeRecordDetailDialog.vue'
import AppScrapeRecords from '@/views/scrape/AppScrapeRecords.vue'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { httpKey } from '@/http/client'
import { markAuthInvalidationHandled } from '@/http/errors'
import type { ScrapeRecord } from '@/api/scrapeRecords'
import { createDeferred } from '../support/deferred'

vi.mock('@/composables/useRealtimeEvents', () => ({ useRealtimeEvent: vi.fn() }))

const makeRecord = (
  id: number,
  status: ScrapeRecord['status'] = 'scrape_failed',
): ScrapeRecord => ({
  id,
  status,
  type: 'movie',
  path: '/media',
  file_name: `movie-${id}.mkv`,
  media_name: `电影 ${id}`,
  original_name: '',
  year: 2024,
  tmdb_id: 0,
  season_number: -1,
  episode_number: -1,
  failed_reason: '无法识别',
  created_at: 0,
  updated_at: 0,
  scanned_at: 0,
  scraped_at: 0,
  renamed_at: 0,
  audio_count: 0,
  subtitle_count: 0,
  resolution: '',
  resolution_level: '',
  is_hdr: false,
  category_name: '',
  new_dest_path: '',
  new_dest_name: '',
  path_is_scraping: false,
  source_full_path: '',
  dest_full_path: '',
  source_type: 'local',
  rename_type: '',
  scrape_type: '',
})

const records = [makeRecord(2), makeRecord(7), makeRecord(9, 'scraped')]
const result = {
  tmdb_id: 550,
  title: '找到的电影',
  original_title: 'Movie',
  year: 2024,
  poster_url: '',
  overview: '',
}
const success = (data: unknown = null, message = '') => ({ status: 200, message, data })
const failureBody = {
  status: 500,
  message: '刮削请求失败，请稍后重试',
  data: null,
  error_code: 'TEST_REQUEST_FAILED',
  instance: '/request-errors/ComponentTestFailure0001',
  field_errors: [{ field: 'id', message: '记录校验失败' }],
}

function forbidden(config: InternalAxiosRequestConfig, errorCode: string) {
  return new AxiosError(
    'Request failed with status code 403',
    'ERR_BAD_REQUEST',
    config,
    {},
    {
      config,
      data: {
        status: 403,
        message: 'private-secret',
        data: null,
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: errorCode ?? 'TEST_REQUEST_FAILED',
      },
      status: 403,
      statusText: 'Forbidden',
      headers: {},
    },
  )
}

const wrappers: VueWrapper[] = []
let messageError: ReturnType<typeof vi.spyOn>
let messageSuccess: ReturnType<typeof vi.spyOn>
let consoleError: ReturnType<typeof vi.spyOn>

const popoverStub = defineComponent({
  name: 'ElPopover',
  props: {
    visible: { type: Boolean, default: false },
    disabled: { type: Boolean, default: false },
  },
  emits: ['update:visible'],
  setup: (props, { slots, emit }) => {
    return () =>
      h('span', { class: 'el-popover-stub' }, [
        h(
          'span',
          {
            class: 'el-popover-stub__reference',
            onClick: () => {
              if (!props.disabled) emit('update:visible', !props.visible)
            },
          },
          slots.reference?.(),
        ),
        props.visible ? h('div', { class: 'el-popover-stub__content' }, slots.default?.()) : null,
      ])
  },
})

const segmentedStub = defineComponent({
  name: 'ElSegmented',
  props: {
    modelValue: { type: [String, Number, Boolean], default: '' },
    options: { type: Array, default: () => [] },
  },
  emits: ['update:modelValue', 'change'],
  setup: () => () => h('div', { class: 'el-segmented-stub' }),
})

async function createWrapper(
  respond?: (config: InternalAxiosRequestConfig) => unknown | Promise<unknown>,
) {
  const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
    const responseBody =
      (await respond?.(config)) ??
      (config.url?.endsWith('/scrape/records') && config.method === 'get'
        ? success({ list: records, total: records.length })
        : config.url?.endsWith('/tmdb-search')
          ? success([result])
          : success())
    return {
      config,
      data: responseBody,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
    }
  })
  const http = axios.create({ adapter })
  const wrapper = shallowMount(AppScrapeRecords, {
    global: {
      plugins: [createPinia()],
      provide: { [httpKey]: http },
      renderStubDefaultSlot: true,
      directives: { loading: {} },
      stubs: {
        PageHeader: { template: '<header><slot name="actions" /></header>' },
        StatusFilterBar: false,
        InlineConfirmPopover: false,
        VirtualCellTooltip: false,
        ElPopover: popoverStub,
        ElSegmented: segmentedStub,
        ScrapeRecordDetailDialog: false,
        ScrapeReScrapeDialog: false,
        ScrapeRollbackDialog: false,
        ElButton: {
          props: {
            disabled: Boolean,
            loading: Boolean,
            type: { type: String, default: '' },
            plain: Boolean,
          },
          template:
            '<button :disabled="disabled || loading" :data-type="type" :data-plain="String(plain)"><slot /></button>',
        },
        ElInput: {
          props: ['modelValue', 'placeholder'],
          emits: ['update:modelValue'],
          template:
            '<input :value="modelValue" :placeholder="placeholder" @input="$emit(\'update:modelValue\', $event.target.value)" />',
        },
        ElDialog: {
          props: [
            'modelValue',
            'title',
            'width',
            'closeOnClickModal',
            'closeOnPressEscape',
            'showClose',
            'beforeClose',
          ],
          template:
            '<section v-if="modelValue" role="dialog" :aria-label="title" :data-width="width" :data-close-on-click-modal="String(closeOnClickModal)" :data-close-on-press-escape="String(closeOnPressEscape)" :data-show-close="String(showClose)"><slot /><slot name="footer" /></section>',
        },
        ElDrawer: {
          props: [
            'modelValue',
            'title',
            'size',
            'closeOnClickModal',
            'closeOnPressEscape',
            'showClose',
            'beforeClose',
          ],
          template:
            '<section v-if="modelValue" role="dialog" :aria-label="title" :data-size="size" :data-close-on-click-modal="String(closeOnClickModal)" :data-close-on-press-escape="String(closeOnPressEscape)" :data-show-close="String(showClose)"><slot /><slot name="footer" /></section>',
        },
        ElForm: {
          props: ['labelPosition', 'labelWidth'],
          template: '<form :data-label-position="labelPosition"><slot /></form>',
        },
        ElTooltip: {
          props: ['content', 'visible', 'popperOptions', 'popperClass', 'disabled'],
          template:
            '<span data-testid="tooltip" :data-visible="String(Boolean(visible))" :data-disabled="String(Boolean(disabled))" :data-content="content" :data-popper-class="popperClass ?? \'\'" :data-strategy="popperOptions?.strategy ?? \'\'" :data-popper-modifiers="JSON.stringify(popperOptions?.modifiers ?? [])"><slot /></span>',
        },
        ElDescriptions: {
          name: 'ElDescriptions',
          props: ['border', 'column', 'direction'],
          template:
            '<div data-testid="el-descriptions" :data-border="String(Boolean(border))" :data-column="String(column ?? \'\')"><slot /></div>',
        },
        ElDescriptionsItem: {
          props: ['label', 'span'],
          template:
            '<div class="desc-item" :data-label="label" :data-span="String(span ?? 1)"><div class="desc-label"><slot name="label">{{ label }}</slot></div><div class="desc-content"><slot /></div></div>',
        },
        CopyTextButton: {
          name: 'CopyTextButton',
          props: ['text', 'ariaLabel'],
          template: '<button data-testid="copy-btn" :data-text="text" :aria-label="ariaLabel" />',
        },
        ResponsiveRecordTable: {
          props: ['rows', 'actions', 'loading', 'refreshing'],
          emits: ['selection-change', 'action'],
          template: `
            <div data-testid="record-table" :data-loading="String(Boolean(loading))" :data-refreshing="String(Boolean(refreshing))">
              <button @click="$emit('selection-change', rows)">选择记录</button>
              <div v-for="row in rows" :key="row.id">
                <slot name="cell-path" :row="row" />
                <template v-for="action in actions" :key="action.key">
                  <button v-if="!action.visible || action.visible(row)"
                    :disabled="action.disabled ? action.disabled(row) : false"
                    @click="$emit('action', { actionKey: action.key, row })"
                  >{{ action.label }} {{ row.id }}</button>
                </template>
              </div>
            </div>
          `,
        },
      },
    },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return {
    wrapper,
    adapter,
    listCalls: () =>
      adapter.mock.calls.filter(
        ([config]) => config.url?.endsWith('/scrape/records') && config.method === 'get',
      ).length,
  }
}

async function click(wrapper: VueWrapper, label: string) {
  const button = wrapper.findAll('button').find((item) => item.text().trim() === label)
  expect(button, `按钮 ${label}`).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}

const inlineConfirmButtons: Record<string, string> = {
  删除所选记录: '删除记录',
  重新整理所选: '重新整理',
  清除失败记录: '清除失败记录',
}

async function triggerAction(wrapper: VueWrapper, label: string) {
  await click(wrapper, label)
  const confirmLabel = inlineConfirmButtons[label]
  if (confirmLabel) {
    const popover = wrapper.get('[role="alertdialog"]')
    const confirmBtn = popover.findAll('button').find((item) => item.text().trim() === confirmLabel)
    expect(confirmBtn, `确认按钮 ${confirmLabel}`).toBeDefined()
    await confirmBtn!.trigger('click')
    await flushPromises()
  }
}

async function openSearch(wrapper: VueWrapper, id = 2) {
  await click(wrapper, `重新识别 ${id}`)
  await wrapper.find('input[placeholder="请输入影视剧名称"]').setValue('保留的搜索词')
  await wrapper.find('input[placeholder="年份"]').setValue('2023')
}

function expectNoSuccessOrSecrets() {
  expect(messageSuccess).not.toHaveBeenCalled()
  expect(JSON.stringify(messageError.mock.calls)).not.toContain('private-secret')
  expect(JSON.stringify(consoleError.mock.calls)).not.toContain('private-secret')
  for (const [, diagnostics] of consoleError.mock.calls) {
    expect(Object.keys(diagnostics)).toEqual(expect.arrayContaining(['method', 'path', 'status']))
    expect(
      Object.keys(diagnostics).every((key) =>
        ['method', 'path', 'status', 'errorCode', 'instance'].includes(key),
      ),
    ).toBe(true)
  }
}

beforeEach(() => {
  sessionStorage.clear()
  vi.mocked(useRealtimeEvent).mockClear()
  messageError = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  messageSuccess = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined)
  // Element Plus 声明为输入结果与 Action 的交叉类型，但普通确认框实际返回字符串 Action。
  vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as MessageBoxData)
})

afterEach(() => {
  for (const wrapper of wrappers.splice(0)) wrapper.unmount()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('AppScrapeRecords 请求失败', () => {
  it.each([
    ['删除所选记录', '/scrape/records?ids=2,7,9'],
    ['重新整理所选', '/scrape/rename-failed?ids=2,7,9'],
    ['清除失败记录', '/scrape/clear-failed'],
    ['清空记录', '/scrape/truncate-all'],
    ['标记已整理 9', '/scrape/finish'],
  ])('%s 的受理消息与警告进入原有反馈，保留后续刷新', async (label, endpoint) => {
    const message = '服务器确认测试记录操作'
    const warning = '测试记录操作需要人工确认'
    const { wrapper, listCalls } = await createWrapper((config) =>
      config.url?.endsWith(endpoint)
        ? { ...success(null, message), warnings: [warning] }
        : undefined,
    )
    await click(wrapper, '选择记录')
    await triggerAction(wrapper, label)
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(`${message}；${warning}`)
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(listCalls()).toBe(2)
  })

  it('搜索业务失败保留输入，不展示成功或空结果状态', async () => {
    const { wrapper, adapter } = await createWrapper((config) =>
      config.url?.endsWith('/tmdb-search') ? failureBody : undefined,
    )
    await openSearch(wrapper)
    await click(wrapper, '搜索')

    expect(wrapper.find('input[placeholder="请输入影视剧名称"]').element).toHaveProperty(
      'value',
      '保留的搜索词',
    )
    expect(wrapper.find('input[placeholder="年份"]').element).toHaveProperty('value', '2023')
    expect(wrapper.find('.result-item').exists()).toBe(false)
    expect(wrapper.find('.empty-results').exists()).toBe(false)
    expect(messageError).toHaveBeenCalledWith('搜索失败：刮削请求失败，请稍后重试')
    const searchConfig = adapter.mock.calls.find(([config]) =>
      config.url?.endsWith('/tmdb-search'),
    )?.[0]
    expect(searchConfig).toMatchObject({
      params: { type: 'movie', name: '保留的搜索词', year: '2023' },
      timeout: 30000,
    })
    expectNoSuccessOrSecrets()
  })

  it.each([
    ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
    ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
  ])('搜索 %s 显示准确原因并保留输入', async (code, message) => {
    const { wrapper } = await createWrapper((config) => {
      if (config.url?.endsWith('/tmdb-search')) throw forbidden(config, code)
    })
    await openSearch(wrapper)
    await click(wrapper, '搜索')
    expect(messageError).toHaveBeenCalledOnce()
    expect(messageError).toHaveBeenCalledWith(expect.stringContaining(`搜索失败：${message}`))
    expect(wrapper.find('input[placeholder="请输入影视剧名称"]').element).toHaveProperty(
      'value',
      '保留的搜索词',
    )
    expectNoSuccessOrSecrets()
  })

  it.each(['business', 'REQUEST_ORIGIN_INVALID', 'CSRF_TOKEN_INVALID'])(
    '选择结果 %s 失败保持弹窗、结果和输入，不刷新列表',
    async (kind) => {
      const { wrapper, listCalls, adapter } = await createWrapper((config) => {
        if (!config.url?.endsWith('/re-scrape')) return
        if (kind === 'business') return failureBody
        throw forbidden(config, kind)
      })
      await openSearch(wrapper)
      await click(wrapper, '搜索')
      await click(wrapper, '选择')
      expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(true)
      expect(wrapper.find('.result-item').text()).toContain('找到的电影')
      expect(wrapper.find('input[placeholder="请输入影视剧名称"]').element).toHaveProperty(
        'value',
        '保留的搜索词',
      )
      expect(listCalls()).toBe(1)
      expect(messageError).toHaveBeenCalledOnce()
      expect(messageError).toHaveBeenCalledWith(expect.stringContaining('重新识别失败：'))
      const request = adapter.mock.calls.find(([config]) => config.url?.endsWith('/re-scrape'))?.[0]
      expect(request?.timeout).toBe(60000)
      expect(JSON.parse(request!.data)).toEqual({ id: 2, tmdb_id: 550, season: -1, episode: -1 })
      expectNoSuccessOrSecrets()
    },
  )

  it.each([
    ['删除所选记录', '/scrape/records?ids=2,7,9'],
    ['重新整理所选', '/scrape/rename-failed?ids=2,7,9'],
    ['清除失败记录', '/scrape/clear-failed'],
    ['清空记录', '/scrape/truncate-all'],
    ['标记已整理 9', '/scrape/finish'],
  ])('%s 业务失败不清空选择、不刷新列表', async (label, endpoint) => {
    const { wrapper, listCalls } = await createWrapper((config) =>
      config.url?.endsWith(endpoint) ? failureBody : undefined,
    )
    await click(wrapper, '选择记录')
    await triggerAction(wrapper, label)
    expect(wrapper.find('.selected-count').text()).toBe('已选择 3 条记录')
    expect(listCalls()).toBe(1)
    expect(messageError).toHaveBeenCalledOnce()
    expectNoSuccessOrSecrets()
  })

  it.each([
    ['REQUEST_ORIGIN_INVALID', '访问地址校验失败'],
    ['CSRF_TOKEN_INVALID', '请求安全校验失败'],
  ])('删除 %s 不误报网络故障或清空选择', async (code, message) => {
    const { wrapper, listCalls } = await createWrapper((config) => {
      if (config.method === 'delete') throw forbidden(config, code)
    })
    await click(wrapper, '选择记录')
    await triggerAction(wrapper, '删除所选记录')
    expect(wrapper.find('.selected-count').text()).toBe('已选择 3 条记录')
    expect(listCalls()).toBe(1)
    expect(messageError).toHaveBeenCalledWith(expect.stringContaining(`删除失败：${message}`))
    expectNoSuccessOrSecrets()
  })

  it.each(['cancelled', 'handled401'])('%s 不重复提示、不执行成功动作', async (kind) => {
    const { wrapper, listCalls } = await createWrapper((config) => {
      if (!config.url?.endsWith('/re-scrape')) return
      if (kind === 'cancelled') throw new CanceledError('cancelled', config)
      const error = new AxiosError(
        'Unauthorized',
        'ERR_BAD_REQUEST',
        config,
        {},
        {
          config,
          data: {
            status: 401,
            data: null,
            message: '请求处理失败',
            instance: '/request-errors/ComponentTestFailure0001',
            error_code: 'SESSION_INVALID',
          },
          status: 401,
          statusText: 'Unauthorized',
          headers: {},
        },
      )
      markAuthInvalidationHandled(error)
      throw error
    })
    await openSearch(wrapper)
    await click(wrapper, '搜索')
    await click(wrapper, '选择')
    expect(messageError).not.toHaveBeenCalled()
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(consoleError).not.toHaveBeenCalled()
    expect(listCalls()).toBe(1)
    expect(wrapper.find('.result-item').exists()).toBe(true)
  })

  it('重新识别超时说明结果未确认，且不自动重试', async () => {
    const { wrapper, adapter, listCalls } = await createWrapper((config) => {
      if (config.url?.endsWith('/re-scrape')) throw new AxiosError('timeout', 'ETIMEDOUT', config)
    })
    await openSearch(wrapper)
    await click(wrapper, '搜索')
    await click(wrapper, '选择')
    expect(messageError).toHaveBeenCalledWith(expect.stringContaining('操作结果尚未确认'))
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/re-scrape')),
    ).toHaveLength(1)
    expect(listCalls()).toBe(1)
    expect(messageSuccess).not.toHaveBeenCalled()
  })

  it.each(['success', 'failure'])(
    '关闭旧搜索弹窗后，迟到的 %s 不会影响另一条记录',
    async (kind) => {
      const pending = createDeferred<ReturnType<typeof success>>()
      const { wrapper } = await createWrapper((config) =>
        config.url?.endsWith('/tmdb-search') ? pending.promise : undefined,
      )
      await openSearch(wrapper)
      await click(wrapper, '搜索')
      await click(wrapper, '取消')
      await click(wrapper, '重新识别 7')
      pending.resolve(kind === 'success' ? success([result]) : failureBody)
      await flushPromises()
      expect(wrapper.find('input[placeholder="请输入影视剧名称"]').element).toHaveProperty(
        'value',
        '电影 7',
      )
      expect(wrapper.find('.result-item').exists()).toBe(false)
      expect(messageError).not.toHaveBeenCalled()
    },
  )

  it('重新识别在途期间锁定关闭、搜索与其它选择按钮，失败后解除锁定', async () => {
    const secondResult = {
      ...result,
      tmdb_id: 551,
      title: '第二部电影',
    }
    const pending = createDeferred<ReturnType<typeof success>>()
    const { wrapper, adapter } = await createWrapper((config) => {
      if (config.url?.endsWith('/tmdb-search')) return success([result, secondResult])
      if (config.url?.endsWith('/re-scrape')) return pending.promise
      return undefined
    })

    await openSearch(wrapper)
    await click(wrapper, '搜索')

    const dialog = () => wrapper.get('[role="dialog"][aria-label="重新识别"]')
    const selectButtons = () =>
      dialog()
        .findAll('button')
        .filter((item) => item.text().trim() === '选择')
    const cancelBtn = () =>
      dialog()
        .findAll('button')
        .find((item) => item.text().trim() === '取消')!
    const searchBtn = () =>
      dialog()
        .findAll('button')
        .find((item) => item.text().trim() === '搜索')!

    expect(selectButtons()).toHaveLength(2)
    await selectButtons()[0]!.trigger('click')
    await flushPromises()

    expect(dialog().attributes('data-close-on-click-modal')).toBe('false')
    expect(dialog().attributes('data-close-on-press-escape')).toBe('false')
    expect(dialog().attributes('data-show-close')).toBe('false')
    expect(cancelBtn().attributes('disabled')).toBeDefined()
    expect(searchBtn().attributes('disabled')).toBeDefined()
    expect(selectButtons()[0]!.attributes('disabled')).toBeDefined()
    expect(selectButtons()[1]!.attributes('disabled')).toBeDefined()

    // 在途期间点击另一条选择、搜索、取消及触发 before-close 均被拦截
    await selectButtons()[1]!.trigger('click')
    await searchBtn().trigger('click')
    await cancelBtn().trigger('click')
    const reScrapeDialog = wrapper.findComponent(ScrapeReScrapeDialog)
    reScrapeDialog.vm.$emit('update:visible', false)
    reScrapeDialog.vm.$emit('cancel')
    reScrapeDialog.vm.$emit('search')
    reScrapeDialog.vm.$emit('select-result', secondResult)
    const beforeClose = reScrapeDialog.props('beforeClose') as
      ((done: () => void) => void) | undefined
    const doneSpy = vi.fn()
    beforeClose?.(doneSpy)
    await flushPromises()

    expect(doneSpy).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(true)
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/re-scrape')),
    ).toHaveLength(1)
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/tmdb-search')),
    ).toHaveLength(1)

    // 失败后释放锁并允许重新选择或取消关闭
    pending.resolve(failureBody)
    await flushPromises()
    expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(true)
    expect(dialog().attributes('data-close-on-press-escape')).toBe('true')
    expect(dialog().attributes('data-show-close')).toBe('true')
    expect(cancelBtn().attributes('disabled')).toBeUndefined()
    expect(searchBtn().attributes('disabled')).toBeUndefined()
    expect(selectButtons()[1]!.attributes('disabled')).toBeUndefined()

    await cancelBtn().trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(false)
  })

  it.each(['success', 'failure'] as const)(
    '重新识别在途期间 SSE 刷新移除当前记录后，%s 仍正常提示并关闭弹窗',
    async (kind) => {
      let currentRows = [...records]
      const reScrapePending = createDeferred<ReturnType<typeof success>>()
      const { wrapper, listCalls } = await createWrapper((config) => {
        if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
          return success({ list: currentRows, total: currentRows.length })
        }
        if (config.url?.endsWith('/re-scrape')) return reScrapePending.promise
        return undefined
      })

      await openSearch(wrapper, 2)
      await click(wrapper, '搜索')
      await click(wrapper, '选择')
      expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(true)

      const itemCompleteCall = vi
        .mocked(useRealtimeEvent)
        .mock.calls.find(([eventType]) => eventType === 'scraper_item_complete')
      expect(itemCompleteCall).toBeDefined()

      currentRows = [makeRecord(7), makeRecord(9, 'scraped')]
      itemCompleteCall?.[1]?.({})
      await flushPromises()
      expect(listCalls()).toBe(2)
      expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(true)

      reScrapePending.resolve(kind === 'success' ? success(null, '重新识别已受理') : failureBody)
      await flushPromises()

      expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(false)
      if (kind === 'success') {
        expect(messageSuccess).toHaveBeenCalledExactlyOnceWith('重新识别已受理')
        expect(messageError).not.toHaveBeenCalled()
        expect(listCalls()).toBe(3)
      } else {
        expect(messageError).toHaveBeenCalledExactlyOnceWith(
          expect.stringContaining('重新识别失败：'),
        )
        expect(messageSuccess).not.toHaveBeenCalled()
        expect(listCalls()).toBe(2)
      }
    },
  )

  it.each(['success', 'failure'])('旧重新识别 %s 不能关闭新的弹窗或触发刷新', async (kind) => {
    const pending = createDeferred<ReturnType<typeof success>>()
    const { wrapper, listCalls } = await createWrapper((config) =>
      config.url?.endsWith('/re-scrape') ? pending.promise : undefined,
    )
    await openSearch(wrapper)
    await click(wrapper, '搜索')
    await click(wrapper, '选择')
    // 列表重新筛选使旧记录操作上下文失效，随后打开另一条记录的弹窗
    await wrapper.find('input[placeholder="按文件名模糊搜索"]').setValue('新筛选')
    await click(wrapper, '筛选')
    await click(wrapper, '重新识别 7')
    pending.resolve(kind === 'success' ? success() : failureBody)
    await flushPromises()
    expect(wrapper.find('input[placeholder="请输入影视剧名称"]').element).toHaveProperty(
      'value',
      '电影 7',
    )
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).not.toHaveBeenCalled()
    expect(listCalls()).toBe(2)
  })

  it.each(['success', 'failure'])('卸载后旧重新识别与搜索 %s 不会触发提示或刷新', async (kind) => {
    const searchPending = createDeferred<ReturnType<typeof success>>()
    const reScrapePending = createDeferred<ReturnType<typeof success>>()
    let reScrapeMode = false
    const { wrapper, listCalls } = await createWrapper((config) => {
      if (config.url?.endsWith('/tmdb-search')) {
        return reScrapeMode ? success([result]) : searchPending.promise
      }
      if (config.url?.endsWith('/re-scrape')) return reScrapePending.promise
      return undefined
    })

    await openSearch(wrapper)
    await click(wrapper, '搜索')
    wrapper.unmount()
    searchPending.resolve(kind === 'success' ? success([result]) : failureBody)
    await flushPromises()
    expect(messageError).not.toHaveBeenCalled()
    expect(listCalls()).toBe(1)

    reScrapeMode = true
    const second = await createWrapper((config) => {
      if (config.url?.endsWith('/tmdb-search')) return success([result])
      if (config.url?.endsWith('/re-scrape')) return reScrapePending.promise
      return undefined
    })
    await openSearch(second.wrapper)
    await click(second.wrapper, '搜索')
    await click(second.wrapper, '选择')
    second.wrapper.unmount()
    reScrapePending.resolve(kind === 'success' ? success() : failureBody)
    await flushPromises()
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).not.toHaveBeenCalled()
    expect(second.listCalls()).toBe(1)
  })

  it('切换筛选后旧删除响应不能清空当前选择或重复刷新', async () => {
    const pending = createDeferred<ReturnType<typeof success>>()
    const { wrapper, listCalls } = await createWrapper((config) =>
      config.method === 'delete' ? pending.promise : undefined,
    )
    await click(wrapper, '选择记录')
    await triggerAction(wrapper, '删除所选记录')
    await wrapper.find('input[placeholder="按文件名模糊搜索"]').setValue('新筛选')
    await click(wrapper, '筛选')
    await click(wrapper, '选择记录')
    pending.resolve(success())
    await flushPromises()
    expect(wrapper.find('.selected-count').text()).toBe('已选择 3 条记录')
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).not.toHaveBeenCalled()
    expect(listCalls()).toBe(2)
  })

  it.each([
    ['network', '无法获取服务器响应'],
    ['program', '请稍后重试'],
  ])('搜索 %s 使用准确分类和安全提示', async (kind, message) => {
    const { wrapper } = await createWrapper((config) => {
      if (!config.url?.endsWith('/tmdb-search')) return
      if (kind === 'network') throw new AxiosError('private-secret', 'ERR_NETWORK', config)
      throw new Error('private-secret')
    })
    await openSearch(wrapper)
    await click(wrapper, '搜索')
    expect(messageError).toHaveBeenCalledWith(expect.stringContaining(`搜索失败：${message}`))
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(JSON.stringify(consoleError.mock.calls)).not.toContain('private-secret')
  })

  it('重新识别成功保留服务端后续处理说明，关闭弹窗并刷新', async () => {
    const message = '下次扫描会按新的名称和年份重新刮削'
    const { wrapper, listCalls } = await createWrapper((config) =>
      config.url?.endsWith('/re-scrape') ? success(null, message) : undefined,
    )
    await openSearch(wrapper)
    await click(wrapper, '搜索')
    await click(wrapper, '选择')
    expect(messageSuccess).toHaveBeenCalledWith(message)
    expect(wrapper.find('[role="dialog"][aria-label="重新识别"]').exists()).toBe(false)
    expect(listCalls()).toBe(2)
  })

  it('导出窗口被拦截时提示原因，不误报下载成功', async () => {
    vi.spyOn(window, 'open').mockReturnValue(null)
    const { wrapper } = await createWrapper()
    await click(wrapper, '选择记录')
    await click(wrapper, '导出识别错误')
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).toHaveBeenCalledExactlyOnceWith(
      '浏览器阻止了下载窗口，请允许弹出窗口后重试',
    )
  })

  it('导出继续通过新窗口下载，不新增 Axios 下载请求', async () => {
    const popup: { opener: Window | null } = { opener: window }
    const open = vi.spyOn(window, 'open').mockReturnValue(popup as unknown as Window)
    const { wrapper, adapter } = await createWrapper()
    await click(wrapper, '选择记录')
    await click(wrapper, '导出识别错误')
    expect(open).toHaveBeenCalledExactlyOnceWith('/api/scrape/records/export?ids=2,7,9', '_blank')
    expect(popup.opener).toBeNull()
    expect(adapter).toHaveBeenCalledTimes(1)
    expect(messageSuccess).toHaveBeenCalledWith('导出请求已发送')
  })

  it('路径 Tooltip 显式保留“到”关系词并为缺失路径使用占位符', async () => {
    const tooltipRecords: ScrapeRecord[] = [
      {
        ...makeRecord(101),
        source_full_path: '/source/movie.mkv',
        dest_full_path: '/dest/Movie (2024)/movie.mkv',
        rename_type: 'move',
      },
      {
        ...makeRecord(102),
        source_full_path: '',
        dest_full_path: '',
        rename_type: 'copy',
      },
      {
        ...makeRecord(103),
        source_full_path: '/source/only.mkv',
        dest_full_path: '',
        rename_type: 'same',
      },
    ]
    const { wrapper } = await createWrapper((config) =>
      config.url?.endsWith('/scrape/records') && config.method === 'get'
        ? success({ list: tooltipRecords, total: tooltipRecords.length })
        : undefined,
    )

    const pathCells = wrapper.findAll('.scrape-path-cell')
    expect(pathCells).toHaveLength(3)
    expect(pathCells[2]!.text()).toContain('不整理')

    vi.useFakeTimers()
    try {
      await pathCells[0]!.trigger('mouseenter')
      await vi.advanceTimersByTimeAsync(300)
      const fullTooltip = wrapper.find('[data-testid="tooltip"][data-visible="true"]')
      expect(fullTooltip.exists()).toBe(true)
      expect(fullTooltip.attributes('data-strategy')).toBe('fixed')
      expect(JSON.parse(fullTooltip.attributes('data-popper-modifiers') || '[]')).toEqual([
        { name: 'preventOverflow', options: { padding: 12 } },
        { name: 'flip', options: { padding: 12 } },
      ])
      expect(fullTooltip.attributes('data-content')).toBe(
        '/source/movie.mkv\n到\n/dest/Movie (2024)/movie.mkv',
      )
      expect(fullTooltip.attributes('data-content')).not.toContain('移动')

      await pathCells[1]!.trigger('mouseenter')
      expect(
        wrapper.find('[data-testid="tooltip"][data-visible="true"]').attributes('data-content'),
      ).toBe('-\n到\n-')

      await pathCells[2]!.trigger('mouseenter')
      expect(
        wrapper.find('[data-testid="tooltip"][data-visible="true"]').attributes('data-content'),
      ).toBe('/source/only.mkv\n到\n-')

      await pathCells[2]!.trigger('mouseleave')
      expect(wrapper.find('[data-testid="tooltip"][data-visible="true"]').exists()).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })

  it('分段状态筛选即时带参请求，表格挂 .qms-table，就地确认支持取消且详情弹窗无边框带复制按钮', async () => {
    const detailedRecord: ScrapeRecord = {
      ...makeRecord(201),
      path: '/media/incoming',
      file_name: 'Inception.2010.mkv',
      new_dest_path: '/media/movies/Inception (2010)',
      new_dest_name: 'Inception (2010).mkv',
      tmdb_id: 27205,
      failed_reason: 'TMDB 超时',
    }
    const { wrapper, adapter } = await createWrapper((config) =>
      config.url?.endsWith('/scrape/records') && config.method === 'get'
        ? success({ list: [detailedRecord], total: 1 })
        : undefined,
    )

    // .qms-table 已收口到 ResponsiveRecordTable 内层 el-table，外层 wrapper 不再重复挂类
    expect(wrapper.find('.scrape-record-table').exists()).toBe(true)
    expect(wrapper.find('.scrape-record-table').classes()).not.toContain('qms-table')

    // 合并电视剧集默认中性按钮，合并态切为 plain + primary
    const mergeBtn = () =>
      wrapper
        .findAll('button')
        .find((item) => ['合并电视剧集', '显示电视剧集'].includes(item.text().trim()))!
    expect(mergeBtn().attributes('data-type')).toBe('')
    expect(mergeBtn().attributes('data-plain')).toBe('false')
    await mergeBtn().trigger('click')
    expect(mergeBtn().text().trim()).toBe('显示电视剧集')
    expect(mergeBtn().attributes('data-type')).toBe('primary')
    expect(mergeBtn().attributes('data-plain')).toBe('true')

    // P0#3 el-segmented 即时筛选
    const segmented = wrapper.getComponent({ name: 'ElSegmented' })
    expect(
      (segmented.props('options') as Array<{ value: string }>).map((item) => item.value),
    ).toEqual([
      '',
      'scanned',
      'scraping',
      'scraped',
      'scrape_failed',
      'renaming',
      'renamed',
      'rename_failed',
    ])
    segmented.vm.$emit('update:modelValue', 'scrape_failed')
    segmented.vm.$emit('change', 'scrape_failed')
    await flushPromises()
    const listRequests = adapter.mock.calls.filter(
      ([config]) => config.url?.endsWith('/scrape/records') && config.method === 'get',
    )
    expect(listRequests).toHaveLength(2)
    expect(listRequests.at(-1)?.[0].params).toMatchObject({ page: 1, status: 'scrape_failed' })

    // P0#2 InlineConfirmPopover 取消不触发删除且不调 ElMessageBox.confirm
    await click(wrapper, '选择记录')
    await click(wrapper, '删除所选记录')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    await click(wrapper, '取消')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(adapter.mock.calls.filter(([config]) => config.method === 'delete')).toHaveLength(0)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()

    // P1#3 ScrapeRecordDetailDialog 去掉 border 并附带 CopyTextButton
    await click(wrapper, '详情 201')
    const descriptions = wrapper.get('[data-testid="el-descriptions"]')
    expect(descriptions.attributes('data-border')).toBe('false')
    expect(descriptions.attributes('data-column')).toBe('2')
    expect(wrapper.get('.desc-item[data-label="刮削时间"]').attributes('data-span')).toBe('2')
    expect(wrapper.get('.desc-item[data-label="失败原因"]').attributes('data-span')).toBe('2')
    const copyButtons = wrapper.findAll('.desc-label [data-testid="copy-btn"]')
    expect(wrapper.find('.desc-content [data-testid="copy-btn"]').exists()).toBe(false)
    expect(copyButtons.map((btn) => btn.attributes('aria-label'))).toEqual([
      '复制原始路径',
      '复制原始文件名',
      '复制新文件夹',
      '复制新文件名',
      '复制 TMDB ID',
      '复制失败原因',
    ])
    expect(copyButtons.map((btn) => btn.attributes('data-text'))).toEqual([
      '/media/incoming',
      'Inception.2010.mkv',
      '/media/movies/Inception (2010)',
      'Inception (2010).mkv',
      '27205',
      'TMDB 超时',
    ])
  })

  it.each([
    ['删除所选记录', '删除记录', '/scrape/records?ids=2,7,9'],
    ['重新整理所选', '重新整理', '/scrape/rename-failed?ids=2,7,9'],
  ])(
    '%s 在途期间防重入并禁用按钮与就地气泡，气泡打开时禁用内嵌 Tooltip',
    async (triggerLabel, confirmLabel, endpoint) => {
      const pending = createDeferred<ReturnType<typeof success>>()
      const { wrapper, adapter } = await createWrapper((config) =>
        config.url?.endsWith(endpoint) ? pending.promise : undefined,
      )
      await click(wrapper, '选择记录')

      // 打开就地气泡时内嵌 Tooltip 自动禁用，避免与气泡重叠
      await click(wrapper, triggerLabel)
      expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
      const actionBtn = () =>
        wrapper.findAll('button').find((item) => item.text().trim() === triggerLabel)!
      const innerTooltip = actionBtn().element.closest('[data-testid="tooltip"]')
      expect(innerTooltip?.getAttribute('data-disabled')).toBe('true')

      // 确认提交后按钮进入 loading/disabled，重复点击不会打开气泡或重发请求
      await click(wrapper, confirmLabel)
      expect(actionBtn().attributes('disabled')).toBeDefined()
      await actionBtn().trigger('click')
      await flushPromises()
      expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
      expect(adapter.mock.calls.filter(([config]) => config.url?.endsWith(endpoint))).toHaveLength(
        1,
      )

      // 首次请求返回后正常处理结果（未被代次推进误丢弃）并恢复按钮状态（清空选择后批量条隐藏）
      pending.resolve(success())
      await flushPromises()
      expect(messageSuccess).toHaveBeenCalledOnce()
      expect(wrapper.find('.scrape-batch-bar').exists()).toBe(false)
    },
  )

  it('4 项批量变更共享在途互斥锁：任一批量操作进行中锁定全部 4 个入口且防重入', async () => {
    const deleteDeferred = createDeferred<ReturnType<typeof success>>()
    const clearFailedDeferred = createDeferred<ReturnType<typeof success>>()
    const truncateDeferred = createDeferred<ReturnType<typeof success>>()
    const { wrapper, adapter } = await createWrapper((config) => {
      if (config.url?.endsWith('/scrape/records?ids=2,7,9')) return deleteDeferred.promise
      if (config.url?.endsWith('/scrape/clear-failed')) return clearFailedDeferred.promise
      if (config.url?.endsWith('/scrape/truncate-all')) return truncateDeferred.promise
      return undefined
    })

    const btn = (label: string) =>
      wrapper.findAll('button').find((item) => item.text().trim() === label)!

    // 1. 删除所选在途期间，其余 3 项批量按钮全部禁用且点击不踩锁、不重发
    await click(wrapper, '选择记录')
    await triggerAction(wrapper, '删除所选记录')
    for (const label of ['删除所选记录', '重新整理所选', '清除失败记录', '清空记录']) {
      expect(btn(label).attributes('disabled'), `${label} 应禁用`).toBeDefined()
    }
    await btn('清除失败记录').trigger('click')
    await btn('清空记录').trigger('click')
    await flushPromises()
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/clear-failed')),
    ).toHaveLength(0)
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/truncate-all')),
    ).toHaveLength(0)

    deleteDeferred.resolve(success())
    await flushPromises()
    expect(messageSuccess).toHaveBeenCalledWith('删除成功')

    // 2. 清除失败记录经 InlineConfirmPopover 确认后在途防重入且锁定全部 4 个入口
    await click(wrapper, '选择记录')
    await triggerAction(wrapper, '清除失败记录')
    for (const label of ['删除所选记录', '重新整理所选', '清除失败记录', '清空记录']) {
      expect(btn(label).attributes('disabled'), `${label} 应禁用`).toBeDefined()
    }
    await btn('清除失败记录').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/clear-failed')),
    ).toHaveLength(1)

    clearFailedDeferred.resolve(success())
    await flushPromises()
    expect(messageSuccess).toHaveBeenCalledWith('刮削失败记录已清除')
    expect(wrapper.find('.scrape-batch-bar').exists()).toBe(false)

    // 3. 清空记录在途期间防双击且锁定全部 4 个入口
    await click(wrapper, '选择记录')
    await click(wrapper, '清空记录')
    for (const label of ['删除所选记录', '重新整理所选', '清除失败记录', '清空记录']) {
      expect(btn(label).attributes('disabled'), `${label} 应禁用`).toBeDefined()
    }
    await btn('清空记录').trigger('click')
    await flushPromises()
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/truncate-all')),
    ).toHaveLength(1)

    truncateDeferred.resolve(success())
    await flushPromises()
    expect(messageSuccess).toHaveBeenCalledWith('清空记录成功')
    expect(btn('清空记录').attributes('disabled')).toBeUndefined()
  })

  it('刮削弹窗使用响应式宽度、窄屏表单与列数切换及回滚遮罩保护', async () => {
    const renamedRecord = makeRecord(301, 'renamed')
    try {
      vi.stubGlobal('innerWidth', 390)
      window.dispatchEvent(new Event('resize'))
      const { wrapper } = await createWrapper((config) =>
        config.url?.endsWith('/scrape/records') && config.method === 'get'
          ? success({ list: [renamedRecord], total: 1 })
          : undefined,
      )

      await click(wrapper, '详情 301')
      const detailDialog = wrapper.get('[role="dialog"][aria-label="刮削详情"]')
      expect(detailDialog.attributes('data-size')).toBe('min(560px, 100vw)')
      expect(wrapper.get('[data-testid="el-descriptions"]').attributes('data-column')).toBe('1')

      await click(wrapper, '重新识别 301')
      const rollbackDialog = wrapper.get('[role="dialog"][aria-label="回滚刮削记录"]')
      expect(rollbackDialog.attributes('data-width')).toBe('var(--qms-dialog-width-xs)')
      expect(rollbackDialog.attributes('data-close-on-click-modal')).toBe('false')

      await click(wrapper, '确认回滚')
      const reScrapeDialog = wrapper.get('[role="dialog"][aria-label="重新识别"]')
      expect(reScrapeDialog.attributes('data-width')).toBe('var(--qms-dialog-width-lg)')
      expect(reScrapeDialog.get('form').attributes('data-label-position')).toBe('top')
    } finally {
      vi.unstubAllGlobals()
      window.dispatchEvent(new Event('resize'))
    }
  })

  it('移动端筛选栏按视觉顺序渲染 DOM，切换回桌面端恢复分段栏在前且不重复渲染控件', async () => {
    const orderClasses = [
      'filter-input',
      'filter-apply-btn',
      'scrape-status-filter',
      'filter-select-small',
      'filter-reset-btn',
    ] as const
    const readFilterOrder = (wrapper: VueWrapper) =>
      wrapper
        .get('.search-filter-section')
        .findAll(orderClasses.map((cls) => `.${cls}`).join(', '))
        .map((node) => orderClasses.find((cls) => node.classes().includes(cls)))

    try {
      vi.stubGlobal('innerWidth', 390)
      window.dispatchEvent(new Event('resize'))
      const { wrapper } = await createWrapper()

      expect(readFilterOrder(wrapper)).toEqual([
        'filter-input',
        'filter-apply-btn',
        'scrape-status-filter',
        'filter-select-small',
        'filter-reset-btn',
      ])
      expect(wrapper.get('.search-filter-section .filter-apply-btn').text().trim()).toBe('筛选')
      expect(wrapper.get('.search-filter-section .filter-reset-btn').text().trim()).toBe('重置')
      expect(wrapper.findAll('.scrape-status-filter')).toHaveLength(1)
      expect(wrapper.findAll('.filter-apply-btn')).toHaveLength(1)

      vi.stubGlobal('innerWidth', 1200)
      window.dispatchEvent(new Event('resize'))
      await flushPromises()

      expect(readFilterOrder(wrapper)).toEqual([
        'scrape-status-filter',
        'filter-input',
        'filter-select-small',
        'filter-apply-btn',
        'filter-reset-btn',
      ])
      expect(wrapper.findAll('.scrape-status-filter')).toHaveLength(1)
      expect(wrapper.findAll('.filter-apply-btn')).toHaveLength(1)
    } finally {
      vi.unstubAllGlobals()
      window.dispatchEvent(new Event('resize'))
    }
  })

  it('真实表格重整理后同步 clearSelection，避免 mergeStableList 复用引用导致已操作行静默复活误删', async () => {
    const rowA = makeRecord(10, 'rename_failed')
    const rowB = makeRecord(11, 'rename_failed')
    let renamed = false
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      let body: unknown = success()
      if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
        body = success({
          list: [{ ...rowA, status: renamed ? 'scraped' : 'rename_failed' }, { ...rowB }],
          total: 2,
        })
      } else if (config.url?.includes('/scrape/rename-failed')) {
        renamed = true
        body = success()
      }
      return {
        config,
        data: body,
        status: (body as { status: number }).status,
        statusText: 'OK',
        headers: {},
      }
    })
    const http = axios.create({ adapter })
    const wrapper = mount(AppScrapeRecords, {
      attachTo: document.body,
      global: {
        plugins: [createPinia(), ElementPlus],
        provide: { [httpKey]: http },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          ResponsivePagination: true,
          ElPopover: popoverStub,
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()

    expect(wrapper.get('.el-table').classes()).toContain('qms-table')

    const checkboxes = () => wrapper.findAll('.el-table__body-wrapper .el-checkbox__original')
    await checkboxes()[0]!.setValue(true)
    await flushPromises()
    expect(wrapper.find('.selected-count').text()).toBe('已选择 1 条记录')

    // 重新整理所选记录 A：列表刷新经 mergeStableList 原地复用行 A 对象引用
    await triggerAction(wrapper, '重新整理所选')
    await flushPromises()
    expect(wrapper.find('.scrape-batch-bar').exists()).toBe(false)
    expect((checkboxes()[0]!.element as HTMLInputElement).checked).toBe(false)

    // 仅勾选记录 B 并执行删除所选：行 A 不得静默复活并被一起删除
    await checkboxes()[1]!.setValue(true)
    await flushPromises()
    expect(wrapper.find('.selected-count').text()).toBe('已选择 1 条记录')
    await triggerAction(wrapper, '删除所选记录')
    await flushPromises()

    const deleteCalls = adapter.mock.calls.filter(([config]) => config.method === 'delete')
    expect(deleteCalls).toHaveLength(1)
    expect(deleteCalls[0]![0].url).toContain('ids=11')
    expect(deleteCalls[0]![0].url).not.toContain('10')
  })

  it('独立文件名模糊搜索输入框向真实原生 input 透传清晰 aria-label', async () => {
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => ({
      config,
      data: success({ list: [], total: 0 }),
      status: 200,
      statusText: 'OK',
      headers: {},
    }))
    const wrapper = mount(AppScrapeRecords, {
      attachTo: document.body,
      global: {
        plugins: [createPinia(), ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          ResponsivePagination: true,
          ElPopover: popoverStub,
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()

    const searchInput = wrapper.get<HTMLInputElement>(
      'input.el-input__inner[aria-label="按文件名模糊搜索"]',
    )
    expect(searchInput.attributes('placeholder')).toBe('按文件名模糊搜索')
  })

  it('类型筛选「全部」选项使用非空值，初始加载、切回及重置后均展示「全部」且不透传 type 参数', async () => {
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => ({
      config,
      data: success({ list: [], total: 0 }),
      status: 200,
      statusText: 'OK',
      headers: {},
    }))
    const wrapper = mount(AppScrapeRecords, {
      attachTo: document.body,
      global: {
        plugins: [createPinia(), ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          ResponsivePagination: true,
          ElPopover: popoverStub,
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()
    await nextTick()

    const listParams = () =>
      adapter.mock.calls
        .filter(([config]) => config.url?.endsWith('/scrape/records') && config.method === 'get')
        .map(([config]) => config.params as Record<string, unknown>)

    expect(listParams()).toHaveLength(1)
    expect(listParams()[0]).not.toHaveProperty('type')

    const typeSelect = wrapper
      .findAllComponents(ElSelect)
      .find((select) => select.classes().includes('filter-select-small'))!
    expect(typeSelect.exists()).toBe(true)

    const optionByLabel = (label: string) =>
      typeSelect.findAllComponents(ElOption).find((option) => option.props('label') === label)!

    const allOption = optionByLabel('全部')
    expect(allOption.exists()).toBe(true)
    expect(allOption.props('value')).toBeTruthy()
    expect(allOption.props('value')).not.toBe('')

    const placeholderEl = () =>
      wrapper.get('.filter-select-small .el-select__selected-item.el-select__placeholder')
    expect(placeholderEl().text()).toBe('全部')
    expect(placeholderEl().text()).not.toBe('筛选类型')
    expect(placeholderEl().classes()).not.toContain('is-transparent')

    await optionByLabel('电影').trigger('click')
    await flushPromises()
    await nextTick()
    expect(placeholderEl().text()).toBe('电影')

    await click(wrapper, '筛选')
    expect(listParams()).toHaveLength(2)
    expect(listParams()[1]).toMatchObject({ type: 'movie' })

    await allOption.trigger('click')
    await flushPromises()
    await nextTick()
    expect(placeholderEl().text()).toBe('全部')
    expect(placeholderEl().text()).not.toBe('筛选类型')
    expect(placeholderEl().classes()).not.toContain('is-transparent')

    await click(wrapper, '筛选')
    expect(listParams()).toHaveLength(3)
    expect(listParams()[2]).not.toHaveProperty('type')

    await optionByLabel('电视剧').trigger('click')
    await flushPromises()
    await nextTick()
    expect(placeholderEl().text()).toBe('电视剧')

    await click(wrapper, '重置')
    await nextTick()
    expect(placeholderEl().text()).toBe('全部')
    expect(placeholderEl().text()).not.toBe('筛选类型')
    expect(placeholderEl().classes()).not.toContain('is-transparent')
    expect(listParams()).toHaveLength(4)
    expect(listParams()[3]).not.toHaveProperty('type')
  })

  it('未选记录时批量条不占位，选中后浮现并去彩虹化，清除失败记录经 InlineConfirmPopover 支持取消与 Esc 防误触', async () => {
    const { wrapper, adapter } = await createWrapper()
    const btn = (label: string) =>
      wrapper.findAll('button').find((item) => item.text().trim() === label)!

    // 未选记录时不渲染批量条，不占据顶部高度
    expect(wrapper.find('.scrape-batch-bar').exists()).toBe(false)

    // 选中后浮现浅蓝批量条
    await click(wrapper, '选择记录')
    expect(wrapper.find('.scrape-batch-bar').exists()).toBe(true)

    // 次级操作统一中性按钮，批量条内删除使用 .qms-btn-tinted-danger，全局清空保留 danger plain，仅筛选保留 primary 主层级
    for (const neutralLabel of ['导出识别错误', '重新整理所选', '合并电视剧集', '清除失败记录']) {
      expect(btn(neutralLabel).attributes('data-type'), `${neutralLabel} 应中性`).toBe('')
      expect(btn(neutralLabel).attributes('data-plain'), `${neutralLabel} 不应 plain`).toBe('false')
    }
    expect(btn('删除所选记录').classes()).toContain('qms-btn-tinted-danger')
    expect(btn('删除所选记录').attributes('data-plain')).toBe('false')
    expect(btn('清空记录').attributes('data-type')).toBe('danger')
    expect(btn('清空记录').attributes('data-plain')).toBe('true')
    expect(btn('筛选').attributes('data-type')).toBe('primary')
    expect(btn('筛选').attributes('data-plain')).toBe('false')

    // 清除失败记录点选打开就地气泡，取消不发请求
    await click(wrapper, '清除失败记录')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    await click(wrapper, '取消')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/clear-failed')),
    ).toHaveLength(0)

    // Esc 关闭就地气泡同样不发请求、不调用 ElMessageBox.confirm
    await click(wrapper, '清除失败记录')
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(true)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    expect(
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/clear-failed')),
    ).toHaveLength(0)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
  })

  it.each(['success', 'failure'] as const)(
    'markAsFinished 在途防重入，且 SSE 移除当前行后 %s 仍正常提示并解除禁用',
    async (outcome) => {
      let currentRows = [...records]
      const finishPending = createDeferred<ReturnType<typeof success>>()
      const { wrapper, adapter } = await createWrapper((config) => {
        if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
          return success({ list: currentRows, total: currentRows.length })
        }
        if (config.url?.endsWith('/scrape/finish')) return finishPending.promise
        return undefined
      })

      const finishBtn = () =>
        wrapper.findAll('button').find((item) => item.text().trim() === '标记已整理 9')!
      await finishBtn().trigger('click')
      await flushPromises()
      expect(finishBtn().attributes('disabled')).toBeDefined()
      await finishBtn().trigger('click')
      await flushPromises()
      expect(
        adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/finish')),
      ).toHaveLength(1)

      // SSE 刷新移除了记录 9，保留另一条可标记记录 19 用于验证结束后解锁
      currentRows = [makeRecord(2), makeRecord(19, 'scraped')]
      const itemCompleteCall = vi
        .mocked(useRealtimeEvent)
        .mock.calls.find(([eventType]) => eventType === 'scraper_item_complete')
      itemCompleteCall?.[1]?.({})
      await flushPromises()
      expect(
        wrapper
          .findAll('button')
          .find((item) => item.text().trim() === '标记已整理 19')!
          .attributes('disabled'),
      ).toBeDefined()

      finishPending.resolve(outcome === 'success' ? success(null, '已标记整理完成') : failureBody)
      await flushPromises()

      if (outcome === 'success') {
        expect(messageSuccess).toHaveBeenCalledExactlyOnceWith('已标记整理完成')
        expect(messageError).not.toHaveBeenCalled()
      } else {
        expect(messageError).toHaveBeenCalledExactlyOnceWith(
          expect.stringContaining('标记为已整理失败：'),
        )
        expect(messageSuccess).not.toHaveBeenCalled()
      }
      expect(
        wrapper
          .findAll('button')
          .find((item) => item.text().trim() === '标记已整理 19')!
          .attributes('disabled'),
      ).toBeUndefined()
    },
  )

  it.each([
    ['详情 2', '刮削详情'],
    ['重新识别 2', '重新识别'],
  ] as const)(
    'markAsFinished 在途期间打开 %s 保持按钮锁定，完成后仍提示并刷新且不关闭弹窗',
    async (actionLabel, dialogLabel) => {
      const finishPending = createDeferred<ReturnType<typeof success>>()
      const { wrapper, adapter, listCalls } = await createWrapper((config) =>
        config.url?.endsWith('/scrape/finish') ? finishPending.promise : undefined,
      )

      const finishBtn = () =>
        wrapper.findAll('button').find((item) => item.text().trim() === '标记已整理 9')!

      await finishBtn().trigger('click')
      await flushPromises()
      expect(finishBtn().attributes('disabled')).toBeDefined()

      // 打开其他行弹窗时，不得解锁在途标记操作或使其上下文失效
      await click(wrapper, actionLabel)
      expect(wrapper.find(`[role="dialog"][aria-label="${dialogLabel}"]`).exists()).toBe(true)
      expect(finishBtn().attributes('disabled')).toBeDefined()

      await finishBtn().trigger('click')
      await flushPromises()
      expect(
        adapter.mock.calls.filter(([config]) => config.url?.endsWith('/scrape/finish')),
      ).toHaveLength(1)

      finishPending.resolve(success(null, '已标记整理完成'))
      await flushPromises()

      expect(messageSuccess).toHaveBeenCalledExactlyOnceWith('已标记整理完成')
      expect(messageError).not.toHaveBeenCalled()
      expect(listCalls()).toBe(2)
      expect(finishBtn().attributes('disabled')).toBeUndefined()
      expect(wrapper.find(`[role="dialog"][aria-label="${dialogLabel}"]`).exists()).toBe(true)
    },
  )

  it('切换筛选时使在途 markAsFinished 失效，解除禁用并忽略迟到响应', async () => {
    const finishPending = createDeferred<ReturnType<typeof success>>()
    const { wrapper, listCalls } = await createWrapper((config) =>
      config.url?.endsWith('/scrape/finish') ? finishPending.promise : undefined,
    )

    const finishBtn = () =>
      wrapper.findAll('button').find((item) => item.text().trim() === '标记已整理 9')!

    await finishBtn().trigger('click')
    await flushPromises()
    expect(finishBtn().attributes('disabled')).toBeDefined()

    await wrapper.find('input[placeholder="按文件名模糊搜索"]').setValue('新筛选')
    await click(wrapper, '筛选')
    expect(finishBtn().attributes('disabled')).toBeUndefined()

    finishPending.resolve(success(null, '过期标记完成'))
    await flushPromises()
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).not.toHaveBeenCalled()
    expect(listCalls()).toBe(2)
  })

  it.each(['success', 'failure'] as const)(
    '重新识别切换搜索方式使在途 TMDB 搜索失效，旧 %s 响应不覆盖新模式结果',
    async (oldOutcome) => {
      const staleNameSearch = createDeferred<ReturnType<typeof success>>()
      const tmdbIdResult = {
        ...result,
        tmdb_id: 999,
        title: '按 TMDB ID 找到的新电影',
      }
      const { wrapper } = await createWrapper((config) => {
        if (!config.url?.endsWith('/tmdb-search')) return undefined
        if (config.params?.tmdb_id) return success([tmdbIdResult])
        return staleNameSearch.promise
      })

      await openSearch(wrapper)
      await click(wrapper, '搜索')
      const reScrapeDialog = wrapper.findComponent(ScrapeReScrapeDialog)
      expect(reScrapeDialog.props('searchLoading')).toBe(true)

      // 搜索在途时切换到 TMDB ID 模式：立即失效旧请求并解除 loading
      reScrapeDialog.vm.$emit('update:searchMode', 'tmdb')
      reScrapeDialog.vm.$emit('search-mode-change', 'tmdb')
      await flushPromises()
      expect(reScrapeDialog.props('searchLoading')).toBe(false)

      await wrapper.find('input[placeholder="请输入 TMDB ID"]').setValue('999')
      await click(wrapper, '搜索')
      expect(wrapper.find('.result-item').text()).toContain('按 TMDB ID 找到的新电影')

      // 旧名称搜索迟到返回或报错均不得覆盖当前 TMDB ID 结果
      staleNameSearch.resolve(oldOutcome === 'success' ? success([result]) : failureBody)
      await flushPromises()
      expect(wrapper.findAll('.result-item')).toHaveLength(1)
      expect(wrapper.find('.result-item').text()).toContain('按 TMDB ID 找到的新电影')
      expect(wrapper.text()).not.toContain('找到的电影')
      expect(messageError).not.toHaveBeenCalled()
    },
  )

  it('在途刷新期间收到高频 scraper_item_complete 事件不丢弃当前快照，合并补读一次且解除首刷 loading', async () => {
    vi.useFakeTimers()
    try {
      const firstSnapshot = createDeferred<ReturnType<typeof success>>()
      const secondSnapshot = createDeferred<ReturnType<typeof success>>()
      let fetchCount = 0
      const { wrapper, listCalls } = await createWrapper((config) => {
        if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
          fetchCount += 1
          return fetchCount === 1 ? firstSnapshot.promise : secondSnapshot.promise
        }
        return undefined
      })

      expect(listCalls()).toBe(1)
      expect(wrapper.get('[data-testid="record-table"]').attributes('data-loading')).toBe('false')
      await vi.advanceTimersByTimeAsync(200)
      await nextTick()
      expect(wrapper.get('[data-testid="record-table"]').attributes('data-loading')).toBe('true')

      const itemCompleteCall = vi
        .mocked(useRealtimeEvent)
        .mock.calls.find(([eventType]) => eventType === 'scraper_item_complete')
      expect(itemCompleteCall).toBeDefined()

      // 在途期间连续收到多条 SSE 事件：不得推进请求代次丢弃首次快照
      for (let i = 0; i < 5; i += 1) {
        itemCompleteCall?.[1]?.({})
      }
      expect(listCalls()).toBe(1)

      firstSnapshot.resolve(success({ list: [makeRecord(101)], total: 1 }))
      await flushPromises()
      await vi.advanceTimersByTimeAsync(300)
      await nextTick()
      expect(wrapper.text()).toContain('重新识别 101')
      expect(wrapper.get('[data-testid="record-table"]').attributes('data-loading')).toBe('false')
      expect(listCalls()).toBe(2)

      secondSnapshot.resolve(success({ list: [makeRecord(102)], total: 1 }))
      await flushPromises()
      expect(wrapper.text()).toContain('重新识别 102')
      expect(listCalls()).toBe(2)
    } finally {
      vi.useRealTimers()
    }
  })

  it('筛选切换期间保留旧行降暗态、立即清空勾选并阻止旧行操作，响应后原子替换且所有 Tooltip 遵守 fixed 约束', async () => {
    const nextFilterReply = createDeferred<ReturnType<typeof success>>()
    let listCall = 0
    const { wrapper } = await createWrapper((config) => {
      if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
        listCall += 1
        return listCall === 1
          ? success({ list: records, total: records.length })
          : nextFilterReply.promise
      }
      return undefined
    })

    // 静态与虚拟 Tooltip 统一绑定 fixed 定位与 qms-contained-tooltip
    await click(wrapper, '选择记录')
    const tooltips = wrapper.findAll('[data-testid="tooltip"]')
    expect(tooltips.length).toBeGreaterThanOrEqual(5)
    for (const tip of tooltips) {
      expect(tip.attributes('data-strategy')).toBe('fixed')
      expect(tip.attributes('data-popper-class')).toContain('qms-contained-tooltip')
    }

    await wrapper.find('input[placeholder="按文件名模糊搜索"]').setValue('新筛选')
    await click(wrapper, '筛选')

    // 保留旧行但进入降暗态，已选清空，旧行操作被拦截
    expect(wrapper.get('[data-testid="record-table"]').attributes('data-refreshing')).toBe('true')
    expect(wrapper.get('[data-testid="record-table"]').attributes('data-loading')).toBe('false')
    expect(wrapper.find('.scrape-batch-bar').exists()).toBe(false)
    expect(wrapper.text()).toContain('重新识别 2')

    await click(wrapper, '详情 2')
    expect(wrapper.find('[role="dialog"][aria-label="刮削详情"]').exists()).toBe(false)

    nextFilterReply.resolve(success({ list: [makeRecord(88)], total: 1 }))
    await flushPromises()
    expect(wrapper.get('[data-testid="record-table"]').attributes('data-refreshing')).toBe('false')
    expect(wrapper.text()).toContain('重新识别 88')
    expect(wrapper.text()).not.toContain('重新识别 2')
  })

  it('搜索框支持清空后立即查询，非法恢复的每页条数自动回退到 20 且分页选项包含 50 与 500', async () => {
    sessionStorage.setItem(
      'qmediasync-page-state',
      JSON.stringify({
        'scrape-records': {
          currentPage: 1,
          pageSize: 15,
          filters: { status: '', type: '', name: '阿凡达' },
          expandedRowKeys: [],
          scrollTop: 0,
        },
      }),
    )
    const capturedParams: Array<Record<string, unknown>> = []
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
        capturedParams.push({ ...(config.params as Record<string, unknown>) })
      }
      return {
        config,
        data: success({ list: [makeRecord(1)], total: 50 }),
        status: 200,
        statusText: 'OK',
        headers: {},
      }
    })
    const wrapper = mount(AppScrapeRecords, {
      attachTo: document.body,
      global: {
        plugins: [createPinia(), ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /></header>' },
          ElPopover: popoverStub,
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()

    expect(capturedParams[0]).toMatchObject({ page: 1, page_size: 20, name: '阿凡达' })
    const pagination = wrapper.getComponent({ name: 'ResponsivePagination' })
    expect(pagination.props('pageSizes')).toEqual([20, 50, 100, 200, 500])

    const searchElInput = wrapper.getComponent({ name: 'ElInput' })
    expect(searchElInput.props('clearable')).toBe(true)
    expect(searchElInput.props('prefixIcon')).toBeDefined()

    searchElInput.vm.$emit('update:modelValue', '')
    searchElInput.vm.$emit('clear')
    await flushPromises()

    expect(capturedParams).toHaveLength(2)
    expect(capturedParams[1]).toEqual({ page: 1, page_size: 20 })
    expect(capturedParams[1]).not.toHaveProperty('name')
  })

  it('重新识别保留第 0 季/集（S00 特别篇），清空季/集输入时提交 -1 而非 NaN/null', async () => {
    const specialEpisode: ScrapeRecord = {
      ...makeRecord(88, 'scrape_failed'),
      type: 'tvshow',
      media_name: '特别篇剧集',
      season_number: 0,
      episode_number: 0,
    }
    const { wrapper, adapter } = await createWrapper((config) => {
      if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
        return success({ list: [specialEpisode], total: 1 })
      }
      return undefined
    })

    await click(wrapper, '重新识别 88')
    const seasonInput = () => wrapper.get<HTMLInputElement>('input[placeholder="季数"]')
    const episodeInput = () => wrapper.get<HTMLInputElement>('input[placeholder="集数"]')
    expect(seasonInput().element.value).toBe('0')
    expect(episodeInput().element.value).toBe('0')

    await click(wrapper, '搜索')
    await click(wrapper, '选择')
    const reScrapeRequests = () =>
      adapter.mock.calls.filter(([config]) => config.url?.endsWith('/re-scrape'))
    expect(reScrapeRequests()).toHaveLength(1)
    expect(JSON.parse(reScrapeRequests()[0]![0].data)).toEqual({
      id: 88,
      tmdb_id: 550,
      season: 0,
      episode: 0,
    })

    // 再次打开并清空季/集输入，必须提交 -1 而非 null
    await click(wrapper, '重新识别 88')
    await seasonInput().setValue('')
    await episodeInput().setValue('')
    await click(wrapper, '搜索')
    await click(wrapper, '选择')
    expect(reScrapeRequests()).toHaveLength(2)
    expect(JSON.parse(reScrapeRequests()[1]![0].data)).toEqual({
      id: 88,
      tmdb_id: 550,
      season: -1,
      episode: -1,
    })
  })
})

describe('AppScrapeRecords 分页', () => {
  const storageKey = 'qmediasync-page-state'

  function primeScrapeRecordsState() {
    sessionStorage.setItem(
      storageKey,
      JSON.stringify({
        'scrape-records': {
          currentPage: 1,
          pageSize: 20,
          filters: {
            status: '',
            type: '',
            name: '',
          },
          expandedRowKeys: [],
          scrollTop: 0,
        },
      }),
    )
  }

  function createScrapeRecordsResponse(page: number, total = 45) {
    return {
      data: {
        status: 200,
        data: {
          list: Array.from({ length: 20 }, (_, index) => ({
            id: (page - 1) * 20 + index + 1,
          })),
          total,
          page,
          page_size: 20,
        },
      },
      status: 200,
    }
  }

  it('切换页码时保留上一份总数，避免分页组件把当前页归一到第一页', async () => {
    primeScrapeRecordsState()

    const requestedPages: number[] = []
    const pageTwoResponse = createDeferred<ReturnType<typeof createScrapeRecordsResponse>>()
    const http = {
      get: vi.fn((url: string, config?: { params?: { page?: number } }) => {
        if (!url.endsWith('/scrape/records')) {
          return Promise.reject(new Error(`unexpected url: ${url}`))
        }

        const page = config?.params?.page ?? 1
        requestedPages.push(page)

        if (page === 2) {
          return pageTwoResponse.promise
        }

        return Promise.resolve(createScrapeRecordsResponse(page))
      }),
    }

    const wrapper = shallowMount(AppScrapeRecords, {
      global: {
        plugins: [createPinia()],
        provide: {
          [httpKey]: http,
        },
        stubs: {
          ResponsiveRecordTable: {
            props: ['rows'],
            template: '<div data-testid="record-table"><slot /></div>',
          },
          ResponsivePagination: {
            props: ['currentPage', 'pageSize', 'pageSizes', 'total', 'isMobile'],
            emits: ['currentChange', 'sizeChange', 'update:currentPage', 'update:pageSize'],
            watch: {
              total(value: number) {
                if (value === 0 && this.currentPage > 1) {
                  this.$emit('update:currentPage', 1)
                  this.$emit('currentChange', 1)
                }
              },
            },
            template: `
              <div
                data-testid="responsive-pagination"
                :data-total="total"
                :data-current-page="currentPage"
              >
                <button
                  data-testid="page-2"
                  @click="$emit('update:currentPage', 2); $emit('currentChange', 2)"
                >
                  2
                </button>
              </div>
            `,
          },
        },
      },
    })
    wrappers.push(wrapper)

    await flushPromises()
    await flushPromises()

    expect(requestedPages).toEqual([1])

    await wrapper.find('[data-testid="page-2"]').trigger('click')
    await nextTick()

    const paginationWhileLoading = wrapper.find('[data-testid="responsive-pagination"]')
    const totalWhileLoading = paginationWhileLoading.attributes('data-total')

    pageTwoResponse.resolve(createScrapeRecordsResponse(2))
    await flushPromises()
    await flushPromises()
    await flushPromises()

    const pagination = wrapper.find('[data-testid="responsive-pagination"]')
    expect(totalWhileLoading).toBe('45')
    expect(requestedPages).toEqual([1, 2])
    expect(pagination.attributes('data-current-page')).toBe('2')
    expect(pagination.attributes('data-total')).toBe('45')
  })

  it('当前页越界时回退到末页并只补读一次，持续越界不死循环且总数为 0 时复位到第一页', async () => {
    sessionStorage.setItem(
      storageKey,
      JSON.stringify({
        'scrape-records': {
          currentPage: 4,
          pageSize: 20,
          filters: { status: '', type: '', name: '' },
          expandedRowKeys: [],
          scrollTop: 0,
        },
      }),
    )

    const requestedPages: number[] = []
    const http = {
      get: vi.fn((url: string, config?: { params?: { page?: number } }) => {
        if (!url.endsWith('/scrape/records')) {
          return Promise.reject(new Error(`unexpected url: ${url}`))
        }
        const page = config?.params?.page ?? 1
        requestedPages.push(page)
        if (requestedPages.length === 1) {
          return Promise.resolve({
            data: { status: 200, data: { list: [], total: 25, page, page_size: 20 } },
            status: 200,
          })
        }
        if (requestedPages.length === 2) {
          // 即使第二次仍返回越界总数，也不得继续循环补读
          return Promise.resolve({
            data: { status: 200, data: { list: [], total: 10, page, page_size: 20 } },
            status: 200,
          })
        }
        return Promise.resolve({
          data: { status: 200, data: { list: [], total: 0, page, page_size: 20 } },
          status: 200,
        })
      }),
    }

    const wrapper = shallowMount(AppScrapeRecords, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: http },
        stubs: {
          ResponsiveRecordTable: {
            props: ['rows'],
            template: '<div data-testid="record-table"><slot /></div>',
          },
          ResponsivePagination: {
            props: ['currentPage', 'pageSize', 'pageSizes', 'total', 'isMobile'],
            template:
              '<div data-testid="responsive-pagination" :data-current-page="currentPage" :data-total="total" />',
          },
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()

    expect(requestedPages).toEqual([4, 2])
    expect(
      wrapper.find('[data-testid="responsive-pagination"]').attributes('data-current-page'),
    ).toBe('2')

    const taskComplete = vi
      .mocked(useRealtimeEvent)
      .mock.calls.find(([eventType]) => eventType === 'scraper_task_complete')
    taskComplete?.[1]?.({})
    await flushPromises()
    expect(requestedPages).toEqual([4, 2, 2])
    expect(
      wrapper.find('[data-testid="responsive-pagination"]').attributes('data-current-page'),
    ).toBe('1')
  })

  it('列表查询严格发送规范 page_size 参数（不发送 pageSize），并友好展示分页字段校验错误', async () => {
    primeScrapeRecordsState()

    const capturedParams: Array<Record<string, unknown>> = []
    let rejectNext = false
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      if (config.url?.endsWith('/scrape/records') && config.method === 'get') {
        capturedParams.push({ ...(config.params as Record<string, unknown>) })
        if (rejectNext) {
          return {
            config,
            status: 400,
            statusText: 'Bad Request',
            headers: {},
            data: {
              status: 400,
              message: 'page_size：取值超出允许范围',
              data: null,
              error_code: 'INVALID_REQUEST',
              field_errors: [{ field: 'page_size', message: '取值超出允许范围' }],
              instance: '/request-errors/ComponentTestFailure0001',
            },
          }
        }
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, message: '', data: { list: records, total: 45 } },
        }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, message: '', data: null },
      }
    })

    const wrapper = shallowMount(AppScrapeRecords, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          ResponsiveRecordTable: {
            props: ['rows'],
            template: '<div data-testid="record-table"><slot /></div>',
          },
          ResponsivePagination: {
            props: ['currentPage', 'pageSize', 'pageSizes', 'total', 'isMobile'],
            emits: ['currentChange', 'sizeChange', 'update:currentPage', 'update:pageSize'],
            template: `
              <div data-testid="responsive-pagination">
                <button
                  data-testid="size-100"
                  @click="$emit('update:pageSize', 100); $emit('sizeChange', 100)"
                >
                  100
                </button>
              </div>
            `,
          },
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()

    expect(capturedParams[0]).toEqual({ page: 1, page_size: 20 })
    expect(capturedParams[0]).not.toHaveProperty('pageSize')

    rejectNext = true
    await wrapper.get('[data-testid="size-100"]').trigger('click')
    await flushPromises()

    expect(capturedParams[1]).toEqual({ page: 1, page_size: 100 })
    expect(capturedParams[1]).not.toHaveProperty('pageSize')
    expect(messageError).toHaveBeenCalledWith('加载刮削记录失败：每页条数超出允许范围')
  })
})

describe('ScrapeReScrapeDialog 移动端季/集表单布局', () => {
  it('窄屏下季标签沿用 label-top，不把 season-episode-row 挂在 el-form-item 自身', async () => {
    try {
      vi.stubGlobal('innerWidth', 320)
      window.dispatchEvent(new Event('resize'))
      const wrapper = mount(ScrapeReScrapeDialog, {
        props: {
          visible: true,
          form: {
            type: 'tvshow',
            id: 1,
            name: '测试剧集',
            year: '2025',
            tmdb_id: '',
            originalFileName: 'Show.S01E02.mkv',
            season: 1,
            episode: 2,
            status: 'scrape_failed',
          },
          searchMode: 'name',
          searchResults: [],
          searchLoading: false,
          hasSearched: false,
        },
        global: {
          stubs: {
            ElDialog: { template: '<div role="dialog"><slot /><slot name="footer" /></div>' },
          },
        },
      })
      wrappers.push(wrapper)
      await flushPromises()

      expect(wrapper.findComponent(ElForm).props('labelPosition')).toBe('top')
      const seasonFormItem = wrapper
        .findAllComponents(ElFormItem)
        .find((item) => item.props('label') === '季')!
      expect(seasonFormItem.classes()).toContain('el-form-item--label-top')
      expect(seasonFormItem.classes()).not.toContain('season-episode-row')
      const seasonContentRow = seasonFormItem.get('.el-form-item__content .season-episode-row')
      expect(seasonContentRow.findAll('.season-episode-input')).toHaveLength(2)
      expect(seasonContentRow.text()).toContain('集')
    } finally {
      vi.unstubAllGlobals()
      window.dispatchEvent(new Event('resize'))
    }
  })

  it('ScrapeReScrapeDialog 在 reidentifying=true 时禁用取消、搜索、选择并拦截关闭事件', async () => {
    const wrapper = mount(ScrapeReScrapeDialog, {
      props: {
        visible: true,
        form: {
          type: 'movie',
          id: 1,
          name: '测试电影',
          year: '2025',
          tmdb_id: '',
          originalFileName: 'Movie.2025.mkv',
          season: -1,
          episode: -1,
          status: 'scrape_failed',
        },
        searchMode: 'name',
        searchResults: [
          { ...result, tmdb_id: 101, selecting: true },
          { ...result, tmdb_id: 102, selecting: false },
        ],
        searchLoading: false,
        reidentifying: true,
        hasSearched: true,
        beforeClose: (done) => done(),
      },
      global: {
        stubs: {
          ElDialog: {
            name: 'ElDialog',
            props: ['closeOnClickModal', 'closeOnPressEscape', 'showClose', 'beforeClose'],
            template: '<div role="dialog"><slot /><slot name="footer" /></div>',
          },
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()

    const elDialog = wrapper.getComponent({ name: 'ElDialog' })
    expect(elDialog.props('closeOnClickModal')).toBe(false)
    expect(elDialog.props('closeOnPressEscape')).toBe(false)
    expect(elDialog.props('showClose')).toBe(false)

    const doneSpy = vi.fn()
    ;(elDialog.props('beforeClose') as (done: () => void) => void)(doneSpy)
    expect(doneSpy).not.toHaveBeenCalled()

    elDialog.vm.$emit('update:modelValue', false)
    for (const btn of wrapper.findAll('button')) {
      expect(btn.attributes('disabled')).toBeDefined()
      await btn.trigger('click')
    }
    expect(wrapper.emitted('update:visible')).toBeUndefined()
    expect(wrapper.emitted('cancel')).toBeUndefined()
    expect(wrapper.emitted('search')).toBeUndefined()
    expect(wrapper.emitted('select-result')).toBeUndefined()
  })

  it('ScrapeReScrapeDialog 在名称、年份和 TMDB ID 输入框按 Enter 时直接触发搜索', async () => {
    const wrapper = mount(ScrapeReScrapeDialog, {
      props: {
        visible: true,
        form: {
          type: 'movie',
          id: 1,
          name: '盗梦空间',
          year: '2010',
          tmdb_id: '27205',
          originalFileName: 'Inception.2010.mkv',
          season: -1,
          episode: -1,
          status: 'scrape_failed',
        },
        searchMode: 'name',
        searchResults: [],
        searchLoading: false,
        reidentifying: false,
        hasSearched: false,
      },
      global: {
        plugins: [ElementPlus],
        stubs: {
          ElDialog: { template: '<div role="dialog"><slot /><slot name="footer" /></div>' },
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()

    await wrapper.get('input[placeholder="请输入影视剧名称"]').trigger('keydown', { key: 'Enter' })
    expect(wrapper.emitted('search')).toHaveLength(1)

    await wrapper.get('input[placeholder="年份"]').trigger('keydown', { key: 'Enter' })
    expect(wrapper.emitted('search')).toHaveLength(2)

    await wrapper.setProps({ searchMode: 'tmdb' })
    await nextTick()
    await wrapper.get('input[placeholder="请输入 TMDB ID"]').trigger('keydown', { key: 'Enter' })
    expect(wrapper.emitted('search')).toHaveLength(3)
  })
})

describe('ScrapeRecordDetailDialog 桌面端详情跨列布局', () => {
  it('桌面端刮削时间与失败原因各自独占整行（colSpan === 2）', async () => {
    try {
      vi.stubGlobal('innerWidth', 1200)
      window.dispatchEvent(new Event('resize'))
      const wrapper = mount(ScrapeRecordDetailDialog, {
        props: {
          visible: true,
          record: {
            ...makeRecord(401),
            scanned_at: 1700000000,
            scraped_at: 1700000060,
            failed_reason: 'TMDB 匹配超时',
          },
          typeLabel: '电影',
          statusLabel: '刮削失败',
        },
        global: {
          plugins: [ElementPlus],
          stubs: {
            ElDrawer: { template: '<div role="dialog"><slot /></div>' },
          },
        },
      })
      wrappers.push(wrapper)
      await flushPromises()

      const rows = wrapper.findAll('tbody tr')
      const findRow = (labelText: string) => {
        for (let i = 0; i < rows.length; i += 2) {
          const labels = rows[i]!.findAll('.el-descriptions__label')
          const contents = rows[i + 1]!.findAll('.el-descriptions__content')
          const index = labels.findIndex((cell) => cell.text().includes(labelText))
          if (index >= 0) {
            return {
              labelCell: labels[index]!,
              contentCell: contents[index]!,
              rowSize: contents.length,
            }
          }
        }
        throw new Error(`未找到详情字段: ${labelText}`)
      }

      const scanned = findRow('识别时间')
      expect(scanned.rowSize).toBe(2)
      expect((scanned.contentCell.element as HTMLTableCellElement).colSpan).toBe(1)

      const scraped = findRow('刮削时间')
      expect(scraped.rowSize).toBe(1)
      expect((scraped.labelCell.element as HTMLTableCellElement).colSpan).toBe(2)
      expect((scraped.contentCell.element as HTMLTableCellElement).colSpan).toBe(2)

      const failed = findRow('失败原因')
      expect(failed.rowSize).toBe(1)
      expect((failed.labelCell.element as HTMLTableCellElement).colSpan).toBe(2)
      expect((failed.contentCell.element as HTMLTableCellElement).colSpan).toBe(2)
    } finally {
      vi.unstubAllGlobals()
      window.dispatchEvent(new Event('resize'))
    }
  })
})
