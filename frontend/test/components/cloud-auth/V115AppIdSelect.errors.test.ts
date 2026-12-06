// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import axios, { CanceledError, type AxiosInstance } from 'axios'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, nextTick } from 'vue'
import V115AppIdSelect from '@/components/cloud-auth/V115AppIdSelect.vue'
import { httpKey } from '@/http/client'
import { markAuthInvalidationHandled } from '@/http/errors'
import { createDeferred } from '../../support/deferred'

const ElFormItemStub = defineComponent({
  name: 'ElFormItem',
  props: {
    label: { type: String, default: '' },
    error: { type: String, default: '' },
  },
  template:
    '<div><label>{{ label }}</label><slot /><p v-if="error" role="alert">{{ error }}</p></div>',
})

const ElSelectStub = defineComponent({
  name: 'ElSelect',
  props: {
    remoteMethod: { type: Function, default: undefined },
    loading: { type: Boolean, default: undefined },
  },
  emits: ['visible-change'],
  template:
    '<div><input aria-label="搜索 APP ID" @focus="$emit(\'visible-change\', true)" @input="remoteMethod?.($event.target.value)" /><slot name="header" /><slot /><slot name="footer" /></div>',
})

const ElOptionStub = defineComponent({
  name: 'ElOption',
  props: {
    label: { type: String, default: '' },
    value: { type: String, default: '' },
  },
  template: '<span class="v115-option">{{ label }}</span>',
})

const ElButtonStub = defineComponent({
  name: 'ElButton',
  props: {
    loading: { type: Boolean, default: false },
  },
  emits: ['click'],
  template: '<button type="button" @click="$emit(\'click\', $event)"><slot /></button>',
})

enableAutoUnmount(afterEach)

const mountSelect = (get: AxiosInstance['get'], attachTo?: Element) => {
  const http = axios.create()
  http.get = get
  return mount(V115AppIdSelect, {
    ...(attachTo ? { attachTo } : {}),
    props: {
      selectedQrApp: { appId: '100197849', appName: 'QMediaSync' },
      customAppId: '',
      customAppName: '',
    },
    global: {
      provide: { [httpKey]: http },
      stubs: {
        ElFormItem: ElFormItemStub,
        ElSelect: ElSelectStub,
        ElOption: ElOptionStub,
        ElButton: ElButtonStub,
      },
    },
  })
}

const appIdsSuccess = (
  items: Array<{ app_id: string; app_name: string; display_name?: string }>,
  total = items.length,
) => ({
  data: {
    status: 200,
    data: { items, total },
  },
  status: 200,
})

const appIdsFailure = (message: string) => ({
  data: {
    status: 500,
    message,
    data: null,
    instance: '/request-errors/ComponentTestFailure0001',
    error_code: 'TEST_REQUEST_FAILED',
  },
  status: 500,
})

describe('APP ID 选择器请求错误', () => {
  it('业务失败就地显示安全文案，重试成功后恢复结果', async () => {
    const get = vi
      .fn()
      .mockResolvedValueOnce({
        data: {
          status: 500,
          message: '搜索服务繁忙',
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
        status: 500,
      })
      .mockResolvedValueOnce({
        data: {
          status: 200,
          data: {
            items: [{ app_id: '1001', app_name: '测试应用', display_name: '测试应用' }],
            total: 1,
          },
        },
        status: 200,
      })
    const wrapper = mountSelect(get)
    await wrapper.get('input').setValue('测试')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('搜索服务繁忙')
    expect(wrapper.emitted('update:selectedQrApp')).toBeUndefined()
    await wrapper.get('input').setValue('测试应用')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('测试应用')
    wrapper.unmount()
  })

  it('取消和已经处理的 401 不再显示错误', async () => {
    const handled = {
      response: {
        status: 401,
        data: {
          status: 401,
          message: 'private-token',
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
      },
    }
    markAuthInvalidationHandled(handled)
    const wrapper = mountSelect(
      vi.fn().mockRejectedValueOnce(new CanceledError()).mockRejectedValueOnce(handled),
    )
    await wrapper.get('input').setValue('第一次')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    await wrapper.get('input').setValue('第二次')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('搜索在途期间不绑定 ElSelect loading、保留已结算选项并在失败后清理', async () => {
    const pendingSearch = createDeferred<ReturnType<typeof appIdsFailure>>()
    const get = vi
      .fn()
      .mockResolvedValueOnce(appIdsSuccess([], 0))
      .mockResolvedValueOnce(
        appIdsSuccess([{ app_id: '1001', app_name: '旧搜索应用', display_name: '旧搜索应用' }], 1),
      )
      .mockReturnValueOnce(pendingSearch.promise)

    const wrapper = mountSelect(get)
    const select = wrapper.getComponent(ElSelectStub)
    const input = wrapper.get('input')

    await input.trigger('focus')
    await flushPromises()
    expect(select.props('loading')).toBeUndefined()
    expect(wrapper.get('.v115-select-hint').text()).toBe('输入应用名或 APP ID 搜索更多内置应用')
    expect(wrapper.find('.v115-select-status').exists()).toBe(false)

    await input.setValue('旧搜索')
    await flushPromises()
    expect(select.props('loading')).toBeUndefined()
    expect(wrapper.findAll('.v115-option').map((item) => item.text())).toEqual([
      '旧搜索应用',
      '自定义 APP ID',
    ])
    expect(wrapper.find('.v115-option.is-refreshing').exists()).toBe(false)

    await input.setValue('失败应用')
    await nextTick()

    expect(select.props('loading')).toBeUndefined()
    expect(wrapper.get('.v115-select-hint').text()).toBe('输入应用名或 APP ID 搜索更多内置应用')
    expect(wrapper.get('.v115-select-status').text()).toBe('搜索中…')
    const inFlightOptions = wrapper.findAll('.v115-option')
    expect(inFlightOptions.map((item) => item.text())).toEqual(['旧搜索应用', '自定义 APP ID'])
    expect(inFlightOptions.every((item) => item.classes().includes('is-refreshing'))).toBe(true)

    pendingSearch.resolve(appIdsFailure('搜索服务繁忙'))
    await flushPromises()

    expect(select.props('loading')).toBeUndefined()
    expect(wrapper.find('.v115-select-status').exists()).toBe(false)
    expect(wrapper.findAll('.v115-option').map((item) => item.text())).toEqual(['自定义 APP ID'])
    expect(wrapper.find('.v115-option.is-refreshing').exists()).toBe(false)
    expect(wrapper.get('[role="alert"]').text()).toBe('搜索服务繁忙')
  })

  it('首次搜索在途期间保留默认选项，空结果完成后收敛为自定义选项', async () => {
    const pendingSearch = createDeferred<ReturnType<typeof appIdsSuccess>>()
    const get = vi
      .fn()
      .mockResolvedValueOnce(appIdsSuccess([], 0))
      .mockReturnValueOnce(pendingSearch.promise)

    const wrapper = mountSelect(get)
    const select = wrapper.getComponent(ElSelectStub)
    const input = wrapper.get('input')

    await input.trigger('focus')
    await flushPromises()
    const defaultLabels = wrapper.findAll('.v115-option').map((item) => item.text())
    expect(defaultLabels).toContain('QMediaSync')
    expect(defaultLabels).toContain('自定义 APP ID')

    await input.setValue('不存在的应用')
    await nextTick()

    expect(select.props('loading')).toBeUndefined()
    expect(wrapper.get('.v115-select-status').text()).toBe('搜索中…')
    const inFlightOptions = wrapper.findAll('.v115-option')
    expect(inFlightOptions.map((item) => item.text())).toEqual(defaultLabels)
    expect(inFlightOptions.every((item) => item.classes().includes('is-refreshing'))).toBe(true)

    pendingSearch.resolve(appIdsSuccess([], 0))
    await flushPromises()

    expect(wrapper.find('.v115-select-status').exists()).toBe(false)
    expect(wrapper.findAll('.v115-option').map((item) => item.text())).toEqual(['自定义 APP ID'])
    expect(wrapper.find('.v115-option.is-refreshing').exists()).toBe(false)
  })

  it('加载更多期间不绑定 ElSelect loading、保持选项可见并阻止 mousedown 抢夺焦点', async () => {
    const pendingMore = createDeferred<ReturnType<typeof appIdsSuccess>>()
    const get = vi
      .fn()
      .mockResolvedValueOnce(
        appIdsSuccess([{ app_id: '1001', app_name: '远程应用1', display_name: '远程应用1' }], 2),
      )
      .mockReturnValueOnce(pendingMore.promise)

    const wrapper = mountSelect(get, document.body)
    const select = wrapper.getComponent(ElSelectStub)
    const input = wrapper.get<HTMLInputElement>('input')

    input.element.focus()
    await input.trigger('focus')
    await flushPromises()
    expect(document.activeElement).toBe(input.element)

    await wrapper.get('.v115-load-more-button').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.v115-option').map((item) => item.text())).toContain('远程应用1')

    const loadMoreBtn = wrapper.getComponent(ElButtonStub)
    const mousedownEvent = new MouseEvent('mousedown', { bubbles: true, cancelable: true })
    loadMoreBtn.element.dispatchEvent(mousedownEvent)
    expect(mousedownEvent.defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(input.element)

    await loadMoreBtn.trigger('click')
    await nextTick()

    expect(select.props('loading')).toBeUndefined()
    expect(loadMoreBtn.props('loading')).toBe(true)
    expect(wrapper.get('.v115-select-status').text()).toBe('加载中…')
    expect(wrapper.findAll('.v115-option').map((item) => item.text())).toContain('远程应用1')
    expect(wrapper.find('.v115-option.is-refreshing').exists()).toBe(false)

    pendingMore.resolve(
      appIdsSuccess([{ app_id: '1002', app_name: '远程应用2', display_name: '远程应用2' }], 2),
    )
    await flushPromises()

    expect(select.props('loading')).toBeUndefined()
    expect(wrapper.find('.v115-select-status').exists()).toBe(false)
    expect(wrapper.find('.v115-load-more-button').exists()).toBe(false)
    expect(wrapper.findAll('.v115-option').map((item) => item.text())).toContain('远程应用2')
  })

  it('无搜索词展开默认远程列表时底部统计口径与后端 total 对齐并去重', async () => {
    const get = vi.fn().mockResolvedValueOnce(
      appIdsSuccess(
        [
          { app_id: '100197849', app_name: 'QMediaSync', display_name: 'QMediaSync' },
          { app_id: '100197847', app_name: 'MoviePilot-115', display_name: 'MoviePilot-115' },
          { app_id: '100197303', app_name: 'OpenList', display_name: 'OpenList' },
          { app_id: '100195313', app_name: 'CloudDrive', display_name: 'CloudDrive' },
          { app_id: '100195125', app_name: '媒体播放器', display_name: '媒体播放器' },
          { app_id: '1001', app_name: '扩展应用', display_name: '扩展应用' },
          { app_id: '1001', app_name: '扩展应用', display_name: '扩展应用' },
        ],
        6,
      ),
    )

    const wrapper = mountSelect(get)
    await wrapper.get('input').trigger('focus')
    await flushPromises()

    await wrapper.get('.v115-load-more-button').trigger('click')
    await flushPromises()

    expect(wrapper.get('.v115-result-summary').text()).toBe('已显示 6 / 6')
    expect(wrapper.find('.v115-load-more-button').exists()).toBe(false)
    expect(
      wrapper.findAll('.v115-option').filter((item) => item.text() === '扩展应用'),
    ).toHaveLength(1)
  })
})
