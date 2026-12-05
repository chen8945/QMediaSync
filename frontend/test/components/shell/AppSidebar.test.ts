// @vitest-environment happy-dom
import { Cloudy, Setting } from '@element-plus/icons-vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElPagination } from 'element-plus'
import { createPinia, setActivePinia } from 'pinia'
import { h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import App from '@/App.vue'
import AppSidebar from '@/components/shell/AppSidebar.vue'
import { getIconComponent } from '@/components/common/iconRegistry'
import { httpKey } from '@/http/client'
import routes from '@/router'
import { useAuthStore } from '@/stores/auth'

enableAutoUnmount(afterEach)

const createTestRouter = async (initialPath: string) => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: routes.getRoutes().map((route) => ({
      path: route.path,
      name: route.name,
      meta: route.meta,
      component: { template: '<div />' },
    })),
  })
  await router.push(initialPath)
  await router.isReady()
  return router
}

const mountApp = async (initialPath: string) => {
  const router = await createTestRouter(initialPath)
  return mount(App, {
    global: {
      plugins: [createPinia(), router, ElementPlus],
      provide: {
        [httpKey]: {},
      },
      stubs: {
        RouterView: { template: '<div />' },
        ElDialog: { template: '<div />' },
      },
    },
  })
}

describe('App 侧栏菜单图标与移动顶栏无障碍', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('初始渲染系统设置菜单时立即显示一级菜单图标，二级子菜单不渲染冗余图标', async () => {
    const wrapper = await mountApp('/settings/emby')

    const settingsSubMenu = wrapper
      .findAll('.el-sub-menu')
      .find((subMenu) => subMenu.find('.el-sub-menu__title').text().includes('系统设置'))

    expect(settingsSubMenu).toBeTruthy()
    if (!settingsSubMenu) {
      return
    }
    expect(settingsSubMenu.exists()).toBe(true)
    expect(settingsSubMenu.find('.el-sub-menu__title .el-icon svg').exists()).toBe(true)
    expect(settingsSubMenu.findAll('.el-menu-item').length).toBeGreaterThan(0)
    expect(settingsSubMenu.findAll('.el-menu-item .el-icon')).toHaveLength(0)
  })

  it('App 通过 el-config-provider 注入中文语言包，分页展示中文文案', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: routes.getRoutes().map((route) => ({
        path: route.path,
        name: route.name,
        meta: route.meta,
        component: {
          render: () =>
            h(ElPagination, {
              total: 42,
              currentPage: 1,
              pageSize: 20,
              pageSizes: [20, 50],
              layout: 'total, sizes, prev, pager, next, jumper',
              'onUpdate:currentPage': () => undefined,
              'onUpdate:pageSize': () => undefined,
            }),
        },
      })),
    })
    await router.push('/accounts')
    await router.isReady()

    const wrapper = mount(App, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: {
          [httpKey]: {},
        },
        stubs: {
          ElDialog: { template: '<div />' },
        },
      },
    })

    const paginationText = wrapper.get('.el-pagination').text()
    expect(paginationText).toContain('共 42 条')
    expect(paginationText).toContain('前往')
    expect(paginationText).not.toContain('Total')
    expect(paginationText).not.toContain('Go to')
  })

  it('移动端顶栏提供完整无障碍属性、抽屉展开状态与页面标题', async () => {
    vi.stubGlobal('innerWidth', 390)
    const wrapper = await mountApp('/accounts')

    const menuButton = wrapper.get('button[aria-controls="mobile-navigation"]')
    expect(menuButton.attributes('aria-label')).toBe('打开菜单')
    expect(menuButton.attributes('aria-expanded')).toBe('false')

    await menuButton.trigger('click')
    expect(menuButton.attributes('aria-label')).toBe('关闭菜单')
    expect(menuButton.attributes('aria-expanded')).toBe('true')

    const userMenuTrigger = wrapper.get('[aria-label="打开用户菜单"]')
    const userMenuSelector = '[role="menu"][aria-label="用户菜单"]'
    expect(userMenuTrigger.attributes('aria-haspopup')).toBe('menu')
    expect(userMenuTrigger.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find(userMenuSelector).exists()).toBe(false)

    await userMenuTrigger.trigger('click')
    expect(userMenuTrigger.attributes('aria-expanded')).toBe('true')
    const userMenu = wrapper.get(userMenuSelector)
    expect(userMenu.text()).toContain('退出登录')

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await wrapper.vm.$nextTick()
    expect(userMenuTrigger.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find(userMenuSelector).exists()).toBe(false)

    await userMenuTrigger.trigger('click')
    expect(wrapper.find(userMenuSelector).exists()).toBe(true)
    document.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
    await wrapper.vm.$nextTick()
    expect(wrapper.find(userMenuSelector).exists()).toBe(false)

    const mobileTitle = wrapper.get('h1.page-title')
    expect(mobileTitle.text().trim()).toBe('网盘账号')
  })

  it('网盘账号菜单使用云服务图标，并与页面头部图标字段分别保留', () => {
    const accounts = routes.resolve('/accounts')

    expect(accounts.meta.icon).toBe('Cloudy')
    expect(accounts.meta.page?.icon).toBe('Cloudy')
    expect(getIconComponent(accounts.meta.icon)).toBe(getIconComponent('Cloudy'))
  })

  it('侧边栏退出按钮使用原地确认气泡，支持取消/Esc/外部点击关闭，确认后直接触发登出', async () => {
    const router = await createTestRouter('/accounts')
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({
      user: { id: '1', username: 'admin' },
      csrfToken: 'csrf-token',
    })
    const logoutSpy = vi.spyOn(authStore, 'logoutWithServer').mockImplementation(async () => {
      authStore.clearAuth()
      return { message: '已退出登录', warnings: [] }
    })

    const wrapper = mount(App, {
      attachTo: document.body,
      global: {
        plugins: [pinia, router, ElementPlus],
        provide: {
          [httpKey]: {},
        },
        stubs: {
          RouterView: { template: '<div />' },
          ElDialog: { template: '<div />' },
        },
      },
    })

    const logoutBtn = wrapper.get('button.qms-sidebar-logout-btn')
    expect(logoutBtn.find('svg.qms-sidebar-logout-icon').exists()).toBe(true)
    expect(logoutBtn.attributes('aria-haspopup')).toBe('dialog')
    expect(logoutBtn.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)

    // 打开气泡但不触发登出
    await logoutBtn.trigger('click')
    expect(logoutBtn.attributes('aria-expanded')).toBe('true')
    const popover = wrapper.get('.qms-sidebar-logout-popover[role="alertdialog"]')
    expect(popover.text()).toContain('退出当前登录？')
    expect(popover.text()).toContain('退出后需重新验证管理员密码。')
    expect(logoutSpy).not.toHaveBeenCalled()

    // 点击取消关闭
    const cancelBtn = popover.findAll('button').find((button) => button.text().trim() === '取消')!
    await cancelBtn.trigger('click')
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)
    expect(logoutSpy).not.toHaveBeenCalled()

    // Esc 关闭
    await logoutBtn.trigger('click')
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(true)
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)

    // 外部 pointerdown 关闭
    await logoutBtn.trigger('click')
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(true)
    document.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)

    // 点击确认退出直接调用 logoutWithServer 并跳转 /login（不弹 ElMessageBox）
    await logoutBtn.trigger('click')
    const confirmBtn = wrapper
      .get('.qms-sidebar-logout-popover')
      .findAll('button')
      .find((button) => button.text().trim() === '确认退出')!
    await confirmBtn.trigger('click')
    await flushPromises()

    expect(logoutSpy).toHaveBeenCalledTimes(1)
    expect(document.body.querySelector('.el-message-box')).toBeNull()
    expect(router.currentRoute.value.path).toBe('/login')
  })

  it('移动端抽屉内按 Esc 优先关闭退出气泡，抽屉收起时自动关闭气泡', async () => {
    const router = await createTestRouter('/accounts')
    const wrapper = mount(AppSidebar, {
      props: {
        isMobile: true,
        isMenuOpen: true,
        isDark: false,
        username: 'admin',
        loggingOut: false,
      },
      global: {
        plugins: [router, ElementPlus],
      },
    })

    await wrapper.get('button.qms-sidebar-logout-btn').trigger('click')
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(true)

    // 首次按 Esc 只收起退出气泡，不连带关闭抽屉
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)
    expect(wrapper.emitted('closeMenu')).toBeUndefined()

    // 再次按 Esc 关闭抽屉
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await wrapper.vm.$nextTick()
    expect(wrapper.emitted('closeMenu')).toHaveLength(1)

    // 抽屉关闭时自动收起已打开的退出气泡
    await wrapper.get('button.qms-sidebar-logout-btn').trigger('click')
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(true)
    await wrapper.setProps({ isMenuOpen: false })
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)
  })

  it('移动端顶栏用户菜单支持两段式原地退出确认，不弹居中确认框', async () => {
    vi.stubGlobal('innerWidth', 390)
    const router = await createTestRouter('/accounts')
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({
      user: { id: '1', username: 'admin' },
      csrfToken: 'csrf-token',
    })
    const logoutSpy = vi.spyOn(authStore, 'logoutWithServer').mockImplementation(async () => {
      authStore.clearAuth()
      return { message: '已退出登录', warnings: [] }
    })

    const wrapper = mount(App, {
      attachTo: document.body,
      global: {
        plugins: [pinia, router, ElementPlus],
        provide: {
          [httpKey]: {},
        },
        stubs: {
          RouterView: { template: '<div />' },
          ElDialog: { template: '<div />' },
        },
      },
    })

    await wrapper.get('[aria-label="打开用户菜单"]').trigger('click')
    const userMenu = wrapper.get('[role="menu"][aria-label="用户菜单"]')
    const logoutStep1 = userMenu
      .findAll('button')
      .find((button) => button.text().trim() === '退出登录')!
    await logoutStep1.trigger('click')

    // 原地切为两段式确认，尚未触发登出
    const confirmBox = userMenu.get('[role="alertdialog"]')
    expect(confirmBox.text()).toContain('确认退出登录？')
    expect(logoutSpy).not.toHaveBeenCalled()

    // 点击取消回到一步菜单
    const cancelBtn = confirmBox
      .findAll('button')
      .find((button) => button.text().trim() === '取消')!
    await cancelBtn.trigger('click')
    expect(userMenu.find('[role="alertdialog"]').exists()).toBe(false)
    expect(userMenu.text()).toContain('退出登录')

    // 再次进入并确认退出
    await userMenu
      .findAll('button')
      .find((button) => button.text().trim() === '退出登录')!
      .trigger('click')
    await userMenu
      .get('[role="alertdialog"]')
      .findAll('button')
      .find((button) => button.text().trim() === '确认退出')!
      .trigger('click')
    await flushPromises()

    expect(logoutSpy).toHaveBeenCalledTimes(1)
    expect(document.body.querySelector('.el-message-box')).toBeNull()
    expect(router.currentRoute.value.path).toBe('/login')
  })
})

describe('共享图标注册表', () => {
  it('提供云服务图标并保留未知图标的 Setting 回退', () => {
    expect(getIconComponent('Cloudy')).toBe(Cloudy)
    expect(getIconComponent('missing-icon')).toBe(Setting)
    expect(getIconComponent()).toBe(Setting)
  })
})
