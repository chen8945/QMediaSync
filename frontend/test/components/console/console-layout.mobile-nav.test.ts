import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { route } = vi.hoisted(() => ({ route: { path: '/', meta: {} as Record<string, unknown> } }))

vi.mock('vue-router', () => ({
  useRoute: () => route,
  useRouter: () => ({ replace: vi.fn() }),
  RouterLink: {
    props: ['to', 'class'],
    template: "<a :href=\"typeof to === 'string' ? to : '#'\"><slot /></a>",
  },
}))

vi.mock('@/http/client', () => ({ useHttpClient: () => ({}) }))
vi.mock('@/composables/useQueueStats', () => ({
  useQueueStats: () => ({ queueStats: { value: null } }),
}))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ user: { username: 'admin' }, logoutWithServer: vi.fn() }),
}))

import ConsoleLayout from '@/components/console/ConsoleLayout.vue'

describe('控制台移动端底部导航', () => {
  beforeEach(() => {
    route.path = '/file-manager'
    localStorage.clear()
  })

  it('固定五项之外提供更多抽屉，分组列出全部二级入口', async () => {
    const wrapper = mount(ConsoleLayout, {
      global: {
        stubs: {
          RouterView: true,
          'el-drawer': {
            props: ['modelValue'],
            template: '<div v-if="modelValue" class="drawer"><slot /></div>',
          },
        },
      },
    })

    const nav = wrapper.find('.console-mobile-nav')
    expect(nav.findAll('a')).toHaveLength(5)

    const more = nav.find('.console-mobile-more')
    expect(more.exists()).toBe(true)

    await more.trigger('click')

    const drawer = wrapper.find('.drawer')
    expect(drawer.exists()).toBe(true)

    for (const label of [
      '文件管理',
      '上传下载',
      'STRM 管理',
      '刮削任务',
      '备份管理',
      '网盘账号',
      '同步目录',
      '刮削目录',
      '用户管理',
      'API Key',
      '备份记录',
      '数据库修复',
    ]) {
      expect(drawer.text()).toContain(label)
    }
  })

  it('桌面侧栏可展开二级菜单', async () => {
    const wrapper = mount(ConsoleLayout, {
      global: {
        stubs: {
          RouterView: true,
          'el-drawer': {
            props: ['modelValue'],
            template: '<div v-if="modelValue" class="drawer"><slot /></div>',
          },
        },
      },
    })

    expect(wrapper.find('.console-nav-sub').exists()).toBe(false)
    const toggles = wrapper.findAll('.console-nav-toggle')
    expect(toggles.length).toBeGreaterThan(0)
    await toggles[0].trigger('click')
    expect(wrapper.find('.console-nav-sub').exists()).toBe(true)
  })

  it('顶栏头像只取用户名首字母', () => {
    const wrapper = mount(ConsoleLayout, {
      global: { stubs: { RouterView: true, 'el-drawer': true } },
    })

    // mock 用户名为 admin：取两位会是 AD，只取首字母应为 A。
    expect(wrapper.find('.console-avatar').text()).toBe('A')
  })

  it('轻量模式切换同步侧栏文案、外壳 data-decor 与本地存储', async () => {
    const wrapper = mount(ConsoleLayout, {
      global: { stubs: { RouterView: true, 'el-drawer': true } },
    })

    const consoleMeter = () => wrapper.findAll('.console-meter-head')[0].text()
    const toggle = wrapper.find('button[aria-label="开启轻量模式"]')
    expect(consoleMeter()).toContain('标准模式')
    expect(wrapper.find('.console-app').attributes('data-decor')).toBe('on')

    await toggle.trigger('click')

    expect(consoleMeter()).toContain('轻量模式')
    expect(wrapper.find('.console-app').attributes('data-decor')).toBe('off')
    expect(localStorage.getItem('qms-console-lite')).toBe('on')

    await wrapper.find('button[aria-label="关闭轻量模式"]').trigger('click')

    expect(consoleMeter()).toContain('标准模式')
    expect(wrapper.find('.console-app').attributes('data-decor')).toBe('on')
    expect(localStorage.getItem('qms-console-lite')).toBe('off')
  })
})
