import { AxiosError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ElInputNumber, ElMessage, ElSelect } from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { defineComponent, nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppScrapePathForm from '@/views/scrape/AppScrapePathForm.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError } from '@/http/errors'
import type { ScrapePath } from '@/api/scrapePaths'
import { createDeferred } from '../support/deferred'

const DialogStub = defineComponent({
  props: { modelValue: Boolean },
  template: '<section v-if="modelValue" role="dialog"><slot /></section>',
})
const SelectorStub = defineComponent({
  name: 'DirectorySelector',
  emits: ['update:modelValue', 'select', 'cancel'],
  template: '<div />',
})

const directory: ScrapePath = {
  id: 12,
  source_type: 'local',
  account_id: 0,
  media_type: 'tvshow',
  source_path: '/source',
  source_path_id: '/source',
  dest_path: '/dest',
  dest_path_id: '/dest',
  scrape_type: 'scrape_and_rename',
  rename_type: 'copy',
  enable_category: false,
  folder_name_template: 'custom/{title}',
  file_name_template: '',
  delete_keyword: [],
  min_video_size_bytes: 0,
  video_ext_list: ['.mkv'],
  exclude_no_image_actor: false,
  enable_ai: 'off',
  ai_prompt: '',
  force_delete_source_path: false,
  enable_cron: false,
  cron_expression: '',
  enable_fanart_tv: false,
  max_threads: 5,
  is_running: 0,
}

const accounts = [
  { id: 1, source_type: '115', name: '账号 A', authorized: true },
  { id: 2, source_type: '115', name: '账号 B', authorized: true },
  { id: 3, source_type: 'openlist', name: 'OpenList', authorized: true },
]

const mountForm = async (existing?: Partial<ScrapePath>, accountList = accounts) => {
  const http = {
    get: vi.fn(async (url: string) => ({
      status: 200,
      data: {
        status: 200,
        data: url.endsWith('/scrape/paths/12') ? { ...directory, ...existing } : accountList,
      },
    })),
    post: vi.fn().mockResolvedValue({ status: 200, data: { status: 200, data: null } }),
  }
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/scrape-path/add', component: { template: '<div />' } },
      { path: '/scrape-path/edit/:id', component: { template: '<div />' } },
      { path: '/scrape-paths', name: 'scrape-paths', component: { template: '<div />' } },
      { path: '/settings/scrape', name: 'settings-scrape', component: { template: '<div />' } },
    ],
  })
  await router.push(existing ? '/scrape-path/edit/12' : '/scrape-path/add')
  const wrapper = mount(AppScrapePathForm, {
    attachTo: document.body,
    global: {
      plugins: [router],
      provide: { [httpKey]: http },
      stubs: { PageHeader: true, ElDialog: DialogStub, DirectorySelector: SelectorStub },
    },
  })
  await flushPromises()
  const submit = async () => {
    await wrapper
      .findAll('button')
      .find((button) => button.text() === (existing ? '保存修改' : '添加刮削目录'))!
      .trigger('click')
    await flushPromises()
  }
  return { wrapper, http, router, submit }
}

const field = (wrapper: VueWrapper, label: string) =>
  wrapper
    .findAll('.el-form-item')
    .find((item) => item.find('.el-form-item__label').text() === label)!
const OPTION_LABELS: Record<string, string> = {
  '115': '115 网盘',
  baidupan: '百度网盘',
  openlist: 'OpenList',
  local: '本地目录',
  movie: '电影',
  tvshow: '电视剧',
  other: '其他',
  only_scrape: '仅刮削',
  scrape_and_rename: '刮削和整理',
  only_rename: '仅整理',
  move: '移动',
  copy: '复制',
  soft_symlink: '软链接',
  hard_symlink: '硬链接',
  '': '跟随全局',
  off: '禁用',
  assist: '辅助识别',
  enforce: '强制使用',
}
const optionInput = (container: { findAll: VueWrapper['findAll'] }, value: string) => {
  const label = OPTION_LABELS[value] ?? value
  return container
    .findAll('.el-segmented__item')
    .find((item) => item.text().trim() === label)!
    .get<HTMLInputElement>('input')
}
const choose = async (wrapper: VueWrapper, value: string) => {
  await optionInput(wrapper, value).setValue(true)
  await flushPromises()
}
const chooseAccount = async (wrapper: VueWrapper, id: number) => {
  const select = field(wrapper, '网盘账号').findComponent(ElSelect)
  select.vm.$emit('update:modelValue', id)
  select.vm.$emit('change', id)
  await flushPromises()
}
const chooseDirectory = async (wrapper: VueWrapper, label: string, id: string, path = id) => {
  await field(wrapper, label).get('button').trigger('click')
  const selector = wrapper.findComponent(SelectorStub)
  selector.vm.$emit('update:modelValue', { id, path, name: path })
  await nextTick()
  selector.vm.$emit('select')
  await nextTick()
}
const fillDirectories = async (wrapper: VueWrapper, prefix = '') => {
  await chooseDirectory(wrapper, '来源路径', `${prefix}/source`)
  await chooseDirectory(wrapper, '目标路径', `${prefix}/dest`)
}
const selectedRenameType = (wrapper: VueWrapper) =>
  field(wrapper, '整理方式').getComponent({ name: 'ElSegmented' }).props('modelValue')

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('刮削目录表单请求失败行为', () => {
  it('表单校验失败只展示字段错误，不提示保存失败', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const { wrapper, http, submit } = await mountForm(undefined, [])
    await choose(wrapper, 'local')
    await choose(wrapper, 'only_scrape')
    await submit()
    await vi.waitFor(() => expect(wrapper.text()).toContain('请选择来源目录'))
    expect(http.post).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('开启定时任务后通过 CronPreviewInput 校验表达式并更新描述', async () => {
    const { wrapper, http } = await mountForm(undefined, [])
    http.post.mockResolvedValueOnce({
      status: 200,
      data: { status: 200, data: { description: '每天 03:00 执行' } },
    })
    await field(wrapper, '定时任务').get('.el-switch').trigger('click')
    await nextTick()
    expect(wrapper.find('.qms-cron-preview').exists()).toBe(true)
    const cronInput = field(wrapper, 'Cron 表达式').get('input')
    await cronInput.setValue('0 3 * * *')
    await flushPromises()
    expect(http.post).toHaveBeenCalledTimes(1)
    expect(http.post).toHaveBeenCalledWith('/api/cron/validate', { cron_expression: '0 3 * * *' })
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(wrapper.get('.cron-description').text()).toBe('每天 03:00 执行')
  })

  it('Cron 校验受请求代次门控保护，清空输入与卸载时丢弃过期响应', async () => {
    vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const { wrapper, http } = await mountForm(undefined, [])
    await field(wrapper, '定时任务').get('.el-switch').trigger('click')
    await nextTick()
    const cronInput = field(wrapper, 'Cron 表达式').get('input')

    const staleReply = createDeferred<unknown>()
    const latestReply = createDeferred<unknown>()
    http.post.mockReturnValueOnce(staleReply.promise).mockReturnValueOnce(latestReply.promise)

    await cronInput.setValue('0 1 * * *')
    await cronInput.setValue('0 2 * * *')

    latestReply.resolve({
      status: 200,
      data: { status: 200, data: { description: '每天 02:00 执行' } },
    })
    await flushPromises()
    expect(wrapper.get('.cron-description').text()).toBe('每天 02:00 执行')

    staleReply.resolve({
      status: 200,
      data: { status: 200, data: { description: '过期 01:00 描述' } },
    })
    await flushPromises()
    expect(wrapper.get('.cron-description').text()).toBe('每天 02:00 执行')

    // 清空输入后在途旧校验失效，不覆写已清空描述也不报错
    const clearedPending = createDeferred<void>()
    http.post.mockImplementationOnce(async () => {
      await clearedPending.promise
      throw new Error('stale clear error')
    })
    await cronInput.setValue('0 4 * * *')
    await cronInput.setValue('')
    clearedPending.resolve()
    await flushPromises()
    expect(wrapper.get('.cron-description').text()).toBe('请输入有效的 Cron 表达式')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.warning).not.toHaveBeenCalled()

    // 卸载后在途请求失败静默
    const unmountPending = createDeferred<void>()
    http.post.mockImplementationOnce(async () => {
      await unmountPending.promise
      throw new Error('late unmount error')
    })
    await cronInput.setValue('0 5 * * *')
    wrapper.unmount()
    unmountPending.resolve()
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.warning).not.toHaveBeenCalled()
  })

  it.each(['success', 'failure'])('卸载后保存 %s 不会触发提示或路由跳转', async (kind) => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
    const { wrapper, http, router, submit } = await mountForm(undefined, [])
    const replaceSpy = vi.spyOn(router, 'replace')

    await choose(wrapper, 'local')
    await choose(wrapper, 'only_scrape')
    await chooseDirectory(wrapper, '来源路径', '/source')

    const pending = createDeferred<void>()
    http.post.mockImplementationOnce(async () => {
      await pending.promise
      if (kind === 'failure') throw new Error('late save failure')
      return { status: 200, data: { status: 200, data: null } }
    })
    await submit()
    expect(http.post).toHaveBeenCalledTimes(1)

    wrapper.unmount()
    pending.resolve()
    await flushPromises()

    expect(replaceSpy).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.warning).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('快速切换来源类型及切回本地时丢弃过期账号响应，卸载后加载失败保持静默', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const firstAccounts = createDeferred<void>()
    const secondAccounts = createDeferred<unknown>()
    const thirdAccounts = createDeferred<void>()
    let accountCall = 0
    const http = {
      get: vi.fn(async (url: string) => {
        if (url.endsWith('/account/list')) {
          accountCall += 1
          if (accountCall === 1) {
            await firstAccounts.promise
            throw new Error('stale 115 error')
          }
          if (accountCall === 2) return secondAccounts.promise
          await thirdAccounts.promise
          throw new Error('late unmount accounts error')
        }
        return { status: 200, data: { status: 200, data: null } }
      }),
      post: vi.fn(),
    }
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/scrape-path/add', component: { template: '<div />' } },
        { path: '/scrape-paths', name: 'scrape-paths', component: { template: '<div />' } },
        { path: '/settings/scrape', name: 'settings-scrape', component: { template: '<div />' } },
      ],
    })
    await router.push('/scrape-path/add')
    const wrapper = mount(AppScrapePathForm, {
      attachTo: document.body,
      global: {
        plugins: [router],
        provide: { [httpKey]: http },
        stubs: { PageHeader: true, ElDialog: DialogStub, DirectorySelector: SelectorStub },
      },
    })
    await flushPromises()

    // 115 -> openlist：openlist 先返回后，迟到的 115 失败或列表不得覆盖或报错
    await choose(wrapper, 'openlist')
    secondAccounts.resolve({
      status: 200,
      data: {
        status: 200,
        data: [{ id: 3, source_type: 'openlist', name: '新 OpenList 账号', authorized: true }],
      },
    })
    await flushPromises()

    firstAccounts.resolve()
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(field(wrapper, '网盘账号').findComponent(ElSelect).props('loading')).toBe(false)

    // 切回 115 后再切到 local，旧 115 请求卸载/切换后均静默
    await choose(wrapper, '115')
    await choose(wrapper, 'local')
    wrapper.unmount()
    thirdAccounts.resolve()
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })
})

describe('刮削目录选项联动', () => {
  beforeEach(() => vi.stubGlobal('innerWidth', 1280))

  it('新增不默认选择整理方式，未选择时阻止保存并提示', async () => {
    const { wrapper, http, submit } = await mountForm()
    await choose(wrapper, 'local')
    await fillDirectories(wrapper)
    expect(field(wrapper, '整理方式').find('input:checked').exists()).toBe(false)
    await submit()
    await vi.waitFor(() => expect(wrapper.text()).toContain('请选择整理方式'))
    expect(http.post).not.toHaveBeenCalled()
  })

  it('窄屏仅刮削不要求整理方式，提交 same，切回整理仍未选中', async () => {
    vi.stubGlobal('innerWidth', 390)
    const { wrapper, http, submit } = await mountForm()
    await choose(wrapper, 'local')
    await choose(wrapper, 'only_scrape')
    await chooseDirectory(wrapper, '来源路径', '/source')
    await submit()
    expect(http.post).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({ rename_type: 'same' }),
      expect.any(Object),
    )
    await choose(wrapper, 'only_rename')
    expect(field(wrapper, '整理方式').find('input:checked').exists()).toBe(false)
  })

  it.each(['move', 'copy'])('保留 %s 选择，经过仅刮削后切回仍按原选择提交', async (renameType) => {
    const { wrapper, http, submit } = await mountForm()
    await choose(wrapper, 'local')
    await choose(wrapper, renameType)
    await fillDirectories(wrapper)
    await choose(wrapper, 'only_scrape')
    await submit()
    expect(http.post).toHaveBeenLastCalledWith(
      expect.any(String),
      expect.objectContaining({ rename_type: 'same' }),
      expect.any(Object),
    )
    await choose(wrapper, 'only_rename')
    expect(selectedRenameType(wrapper)).toBe(renameType)
    await submit()
    expect(http.post).toHaveBeenLastCalledWith(
      expect.any(String),
      expect.objectContaining({ rename_type: renameType }),
      expect.any(Object),
    )
  })

  it.each(['soft_symlink', 'hard_symlink'])(
    '切换远程来源后清空 %s，仍禁用链接且不自动选择移动',
    async (renameType) => {
      const { wrapper } = await mountForm()
      await choose(wrapper, 'local')
      await choose(wrapper, renameType)
      await choose(wrapper, '115')
      expect(field(wrapper, '整理方式').find('input:checked').exists()).toBe(false)
      expect(optionInput(wrapper, renameType).attributes('disabled')).toBeDefined()
    },
  )

  it('仅刮削隐藏的链接选择也在切换远程来源后失效', async () => {
    const { wrapper, http, submit } = await mountForm()
    await choose(wrapper, 'local')
    await choose(wrapper, 'soft_symlink')
    await choose(wrapper, 'only_scrape')
    await choose(wrapper, '115')
    await chooseAccount(wrapper, 1)
    await choose(wrapper, 'scrape_and_rename')
    await fillDirectories(wrapper)
    await submit()
    await vi.waitFor(() => expect(wrapper.text()).toContain('请选择整理方式'))
    expect(http.post).not.toHaveBeenCalled()
  })

  it.each(['move', 'copy'])(
    '切换来源保留合法的 %s，清理账号与旧目录后提交新目录',
    async (renameType) => {
      const { wrapper, http, submit } = await mountForm()
      await chooseAccount(wrapper, 1)
      await choose(wrapper, renameType)
      await fillDirectories(wrapper, '/old')
      await choose(wrapper, 'openlist')
      expect(field(wrapper, '网盘账号').findComponent(ElSelect).props('modelValue')).toBe('')
      expect(wrapper.text()).not.toContain('/old/source')
      await chooseAccount(wrapper, 3)
      expect(field(wrapper, '来源路径').get('input').element.value).toBe('')
      expect(field(wrapper, '目标路径').get('input').element.value).toBe('')
      expect(selectedRenameType(wrapper)).toBe(renameType)
      await fillDirectories(wrapper, '/new')
      await submit()
      expect(http.post).toHaveBeenCalledWith(
        expect.any(String),
        expect.objectContaining({
          account_id: 3,
          source_type: 'openlist',
          source_path: '/new/source',
          source_path_id: '/new/source',
          dest_path: '/new/dest',
          dest_path_id: '/new/dest',
          rename_type: renameType,
        }),
        expect.any(Object),
      )
    },
  )

  it('切换同来源账号清理目录和选择器草稿，保留合法整理方式', async () => {
    const { wrapper, http, submit } = await mountForm()
    await chooseAccount(wrapper, 1)
    await choose(wrapper, 'copy')
    await fillDirectories(wrapper, '/old')
    await field(wrapper, '来源路径').get('button').trigger('click')
    const staleSelector = wrapper.findComponent(SelectorStub)
    staleSelector.vm.$emit('update:modelValue', {
      id: 'old-draft',
      path: '/old/draft',
      name: 'old',
    })
    await nextTick()
    await chooseAccount(wrapper, 2)
    staleSelector.vm.$emit('update:modelValue', {
      id: 'old-draft',
      path: '/old/draft',
      name: 'old',
    })
    staleSelector.vm.$emit('select')
    await nextTick()
    expect(field(wrapper, '来源路径').get('input').element.value).toBe('')
    expect(field(wrapper, '目标路径').get('input').element.value).toBe('')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(selectedRenameType(wrapper)).toBe('copy')
    await fillDirectories(wrapper, '/new')
    await submit()
    expect(http.post).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({
        account_id: 2,
        source_path: '/new/source',
        source_path_id: '/new/source',
        dest_path: '/new/dest',
        dest_path_id: '/new/dest',
      }),
      expect.any(Object),
    )
  })

  it.each([
    { media_type: 'other', file_name_template: '{num} - {title}' },
    { media_type: 'tvshow', file_name_template: '{{ title }} - {{ season_episode }}' },
    { media_type: 'tvshow', file_name_template: '' },
  ])('编辑 $media_type 时禁用媒体类型，回填及保存保留模板 $file_name_template', async (saved) => {
    const { wrapper, http, submit } = await mountForm({
      ...saved,
      scrape_type: saved.media_type === 'other' ? 'only_rename' : 'scrape_and_rename',
    })
    for (const input of field(wrapper, '媒体类型').findAll('input')) {
      expect(input.attributes('disabled')).toBeDefined()
    }
    expect(field(wrapper, '文件夹重命名模板').get('input').element.value).toBe(
      directory.folder_name_template,
    )
    expect(field(wrapper, '文件重命名模板').get('input').element.value).toBe(
      saved.file_name_template,
    )
    expect(selectedRenameType(wrapper)).toBe('copy')
    await submit()
    expect(http.post).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({
        source_path: directory.source_path,
        dest_path: directory.dest_path,
        folder_name_template: directory.folder_name_template,
        file_name_template: saved.file_name_template,
      }),
      expect.any(Object),
    )
  })

  it('编辑仅刮削目录切回整理时要求手动选择', async () => {
    const { wrapper, http, submit } = await mountForm({
      scrape_type: 'only_scrape',
      rename_type: 'same',
    })
    await choose(wrapper, 'only_rename')
    expect(field(wrapper, '整理方式').find('input:checked').exists()).toBe(false)
    await submit()
    await vi.waitFor(() => expect(wrapper.text()).toContain('请选择整理方式'))
    expect(http.post).not.toHaveBeenCalled()
  })

  it('新增时主动切换媒体类型仍应用默认模板及其他类型的仅整理限制', async () => {
    const { wrapper } = await mountForm()
    await choose(wrapper, 'tvshow')
    expect(field(wrapper, '文件重命名模板').get('input').element.value).toContain(
      '{season_episode}',
    )
    await choose(wrapper, 'other')
    expect(optionInput(wrapper, 'only_rename').element.checked).toBe(true)
    expect(optionInput(wrapper, 'only_scrape').attributes('disabled')).toBeDefined()
    expect(field(wrapper, '文件重命名模板').get('input').element.value).toBe('{num}')
  })

  it('从本地切回远程来源时将超限刮削线程数钳制到远程上限，未超限时保留原值', async () => {
    const { wrapper, http, submit } = await mountForm()
    const threadsInput = () => field(wrapper, '刮削线程数').getComponent(ElInputNumber)

    await choose(wrapper, 'local')
    threadsInput().vm.$emit('update:modelValue', 10)
    await nextTick()
    expect(threadsInput().props('modelValue')).toBe(10)

    await choose(wrapper, '115')
    expect(threadsInput().props('modelValue')).toBe(5)

    // 低于远程上限的值切换来源后保持不变
    await choose(wrapper, 'local')
    threadsInput().vm.$emit('update:modelValue', 3)
    await nextTick()
    await choose(wrapper, '115')
    expect(threadsInput().props('modelValue')).toBe(3)

    // 再次设超限并提交验证请求体不会发出超限值
    await choose(wrapper, 'local')
    threadsInput().vm.$emit('update:modelValue', 12)
    await nextTick()
    await choose(wrapper, '115')
    await chooseAccount(wrapper, 1)
    await choose(wrapper, 'move')
    await fillDirectories(wrapper)
    await submit()
    expect(http.post).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({ source_type: '115', max_threads: 5 }),
      expect.any(Object),
    )
  })
})

describe('刮削目录表单账号校验与加载失败锁定', () => {
  it('远程来源默认网盘账号为空而非 0，仅刮削未选账号时校验拦截提交', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const { wrapper, http, submit } = await mountForm()
    expect(field(wrapper, '网盘账号').findComponent(ElSelect).props('modelValue')).toBe('')
    await choose(wrapper, 'only_scrape')
    await submit()
    await vi.waitFor(() => expect(wrapper.text()).toContain('请选择网盘账号'))
    expect(http.post).not.toHaveBeenCalled()
  })

  it('默认刮削和整理模式未选账号提交时触发表单字段校验，不提示隐藏的目标路径错误', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const { wrapper, http, submit } = await mountForm()
    expect(field(wrapper, '网盘账号').findComponent(ElSelect).props('modelValue')).toBe('')
    expect(wrapper.findAll('.el-form-item__label').map((item) => item.text())).not.toContain(
      '目标路径',
    )
    await submit()
    await vi.waitFor(() => {
      expect(wrapper.text()).toContain('请选择网盘账号')
      expect(wrapper.text()).toContain('请选择整理方式')
    })
    expect(http.post).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('编辑加载失败后整表单及元数据输入保持禁用，重试成功后恢复可用', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    let shouldFail = true
    const http = {
      get: vi.fn(async (url: string) => {
        if (url.endsWith('/scrape/paths/12')) {
          if (shouldFail) {
            return {
              status: 500,
              data: {
                status: 500,
                message: '目录详情不可用',
                data: null,
                error_code: 'TEST_REQUEST_FAILED',
                instance: '/request-errors/ComponentTestFailure0001',
              },
            }
          }
          return { status: 200, data: { status: 200, data: { ...directory } } }
        }
        return { status: 200, data: { status: 200, data: accounts } }
      }),
      post: vi.fn().mockResolvedValue({ status: 200, data: { status: 200, data: null } }),
    }
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/scrape-path/edit/:id', component: { template: '<div />' } },
        { path: '/scrape-paths', name: 'scrape-paths', component: { template: '<div />' } },
        { path: '/settings/scrape', name: 'settings-scrape', component: { template: '<div />' } },
      ],
    })
    await router.push('/scrape-path/edit/12')
    const wrapper = mount(AppScrapePathForm, {
      attachTo: document.body,
      global: {
        plugins: [router],
        provide: { [httpKey]: http },
        stubs: { PageHeader: true, ElDialog: DialogStub, DirectorySelector: SelectorStub },
      },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('目录详情不可用')
    expect(field(wrapper, '文件夹重命名模板').get('input').attributes('disabled')).toBeDefined()
    expect(field(wrapper, '来源路径').get('button').attributes('disabled')).toBeDefined()
    expect(
      field(wrapper, '要删除的关键词')
        .findAll('button')
        .find((btn) => btn.text().trim() === '+ 添加')!
        .attributes('disabled'),
    ).toBeDefined()
    expect(
      field(wrapper, '视频文件扩展名')
        .findAll('button')
        .find((btn) => btn.text().trim() === '+ 添加')!
        .attributes('disabled'),
    ).toBeDefined()
    expect(
      wrapper
        .findAll('button')
        .find((btn) => btn.text().trim() === '保存修改')!
        .attributes('disabled'),
    ).toBeDefined()

    shouldFail = false
    await wrapper
      .findAll('button')
      .find((btn) => btn.text().trim() === '重新加载目录')!
      .trigger('click')
    await flushPromises()

    expect(field(wrapper, '文件夹重命名模板').get('input').attributes('disabled')).toBeUndefined()
    expect(
      field(wrapper, '要删除的关键词')
        .findAll('button')
        .find((btn) => btn.text().trim() === '+ 添加')!
        .attributes('disabled'),
    ).toBeUndefined()
    expect(
      field(wrapper, '视频文件扩展名')
        .findAll('button')
        .find((btn) => btn.text().trim() === '+ 添加')!
        .attributes('disabled'),
    ).toBeUndefined()
    expect(
      wrapper
        .findAll('button')
        .find((btn) => btn.text().trim() === '保存修改')!
        .attributes('disabled'),
    ).toBeUndefined()
  })

  it('AI 识别模式支持跟随全局/禁用/辅助/强制四种选项，保留空值继承并指向规范刮削设置锚点', async () => {
    const created = await mountForm(undefined, [])
    const aiField = field(created.wrapper, '启用 AI 识别')
    const aiLabels = aiField.findAll('.el-segmented__item').map((el) => el.text().trim())
    expect(aiLabels).toEqual(['跟随全局', '禁用', '辅助识别', '强制使用'])
    expect(optionInput(aiField, '').element.checked).toBe(true)
    expect(aiField.text()).toContain('跟随全局')
    expect(aiField.text()).toContain('优先使用常规规则解析，无法识别时再调用 AI')
    expect(aiField.text()).toContain('不再回退常规规则')
    expect(aiField.text()).toContain('自定义接口地址、API Key 和模型名称')

    const hrefs = created.wrapper.findAll('a').map((link) => link.attributes('href'))
    expect(hrefs).toContain('/settings/scrape#ai')
    expect(hrefs).toContain('/settings/scrape#tmdb')
    expect(hrefs.some((href) => href?.includes('scrape-pathes'))).toBe(false)

    // 跟随全局时提示词可编辑；切为禁用后提示词输入框禁用
    expect(field(created.wrapper, '提示词').get('textarea').attributes('disabled')).toBeUndefined()
    await choose(created.wrapper, 'off')
    expect(field(created.wrapper, '提示词').get('textarea').attributes('disabled')).toBeDefined()

    // 编辑已保存为跟随全局（enable_ai: ''）的目录时，不回退为 off，提交保留空值继承
    const inherited = await mountForm({ enable_ai: '' })
    expect(optionInput(field(inherited.wrapper, '启用 AI 识别'), '').element.checked).toBe(true)
    await inherited.submit()
    expect(inherited.http.post).toHaveBeenCalledWith(
      '/api/scrape/paths',
      expect.objectContaining({ id: 12, enable_ai: '' }),
      expect.any(Object),
    )
    expect(inherited.router.currentRoute.value.path).toBe('/scrape-paths')
  })

  it('最小视频文件大小支持无损字节往返（1 B / 0.5 MiB）与小数 MiB 编辑', async () => {
    const preserved = await mountForm({ min_video_size_bytes: 1 })
    const sizeField = field(preserved.wrapper, '最小视频文件大小')
    expect(sizeField.text()).toContain('MB')
    expect(sizeField.text()).toContain('1 B')
    await preserved.submit()
    expect(preserved.http.post).toHaveBeenCalledWith(
      '/api/scrape/paths',
      expect.objectContaining({ min_video_size_bytes: 1 }),
      expect.any(Object),
    )

    const edited = await mountForm({ min_video_size_bytes: 524288 })
    const sizeInput = field(edited.wrapper, '最小视频文件大小').getComponent(ElInputNumber)
    expect(sizeInput.props('modelValue')).toBe(0.5)
    sizeInput.vm.$emit('update:modelValue', 1.5)
    await nextTick()
    await edited.submit()
    expect(edited.http.post).toHaveBeenCalledWith(
      '/api/scrape/paths',
      expect.objectContaining({ min_video_size_bytes: 1572864 }),
      expect.any(Object),
    )
  })

  it('刮削线程数声明 precision=0 并在新增与编辑提交时统一截断为整数', async () => {
    const created = await mountForm(undefined, [])
    await choose(created.wrapper, 'local')
    await choose(created.wrapper, 'copy')
    await fillDirectories(created.wrapper)
    const threadsInput = field(created.wrapper, '刮削线程数').getComponent(ElInputNumber)
    expect(threadsInput.props('precision')).toBe(0)
    threadsInput.vm.$emit('update:modelValue', 7.9)
    await nextTick()
    await created.submit()
    expect(created.http.post).toHaveBeenCalledWith(
      '/api/scrape/paths',
      expect.objectContaining({ id: 0, max_threads: 7 }),
      expect.any(Object),
    )
  })

  it('保存刮削目录在无响应网络错误时复用幂等键，4xx/5xx 失败响应或修改表单后立即轮换幂等键', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const { wrapper, http, router, submit } = await mountForm(undefined, [])
    await choose(wrapper, 'local')
    await choose(wrapper, 'copy')
    await fillDirectories(wrapper)

    // 1. 无 HTTP 响应网络错误：复用原幂等键
    http.post.mockRejectedValueOnce(new AxiosError('network down', 'ERR_NETWORK'))
    await submit()

    // 2. 确定性 400 失败响应：之后必须轮换新键
    http.post.mockRejectedValueOnce(
      new HttpResponseError({
        status: 400,
        data: {
          status: 400,
          message: '源路径无效',
          error_code: 'INVALID_REQUEST',
          data: null,
          instance: '/request-errors/ScrapeFailure00000000001',
        },
      }),
    )
    await submit()

    // 3. 确定性 500 失败响应：之后必须轮换新键
    http.post.mockRejectedValueOnce(
      new HttpResponseError({
        status: 500,
        data: {
          status: 500,
          message: '数据库异常',
          error_code: 'DATABASE_SAVE_FAILED',
          data: null,
          instance: '/request-errors/ScrapeFailure00000000002',
        },
      }),
    )
    await submit()

    // 4. 无响应超时后未修改表单重试：复用同一键
    http.post.mockRejectedValueOnce(new AxiosError('timeout', 'ETIMEDOUT'))
    await submit()
    http.post.mockRejectedValueOnce(new AxiosError('network down again', 'ERR_NETWORK'))
    await submit()

    // 5. 修改表单后即使上一次无响应，也必须轮换新键
    await chooseDirectory(wrapper, '目标路径', '/dest-edited')
    http.post.mockResolvedValueOnce({ status: 200, data: { status: 200, data: null } })
    await submit()

    const saveCalls = http.post.mock.calls.filter(([url]) => url === '/api/scrape/paths')
    const keys = saveCalls.map(
      ([, , config]) =>
        (config as { headers?: Record<string, string> })?.headers?.['Idempotency-Key'],
    )
    expect(keys).toHaveLength(6)
    expect(keys.every(Boolean)).toBe(true)
    expect(keys[1]).toBe(keys[0])
    expect(keys[2]).not.toBe(keys[1])
    expect(keys[3]).not.toBe(keys[2])
    expect(keys[4]).toBe(keys[3])
    expect(keys[5]).not.toBe(keys[4])
    expect(new Set([keys[0], keys[2], keys[3], keys[5]]).size).toBe(4)
    expect(router.currentRoute.value.path).toBe('/scrape-paths')
  })

  it('新建与编辑模式回填后不误报脏态，修改后展示未保存提示，保存成功后清除且加载失败保持干净', async () => {
    // 1. 新建模式：异步账号加载完成后不误报脏态
    const created = await mountForm()
    expect(created.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
    await choose(created.wrapper, 'local')
    const hint = created.wrapper.find('.qms-form-footer__dirty-hint')
    expect(hint.exists()).toBe(true)
    expect(hint.attributes('aria-live')).toBe('polite')
    expect(hint.text()).toContain('有未保存的修改')

    // 2. 编辑模式：详情回填完成后不误报，修改模板后出现，保存成功后清除
    const edited = await mountForm({ folder_name_template: '{title} ({year})' })
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
    await field(edited.wrapper, '文件夹重命名模板').get('input').setValue('{title} [{year}]')
    await nextTick()
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(true)
    await edited.submit()
    expect(edited.wrapper.find('.qms-form-footer__dirty-hint').exists()).toBe(false)
  })
})
