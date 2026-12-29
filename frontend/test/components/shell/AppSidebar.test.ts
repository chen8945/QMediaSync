// @vitest-environment happy-dom
import { Cloudy, Setting } from '@element-plus/icons-vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElPagination } from 'element-plus'
import { createPinia, setActivePinia } from 'pinia'
import { defineComponent, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import App from '@/App.vue'
import AppSidebar from '@/components/shell/AppSidebar.vue'
import { getIconComponent } from '@/components/common/iconRegistry'
import {
  resetRuntimeLogDialogForTests,
  restoreRuntimeLogReturnFocus,
  runtimeLogDialogOpen,
} from '@/composables/useRuntimeLogDialog'
import { httpKey } from '@/http/client'
import routes from '@/router'
import { useAuthStore } from '@/stores/auth'
import { initAppearance, resetAppearanceForTests } from '@/theme/appearance'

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

const mountApp = async (initialPath: string, attachTo?: HTMLElement | string) => {
  const router = await createTestRouter(initialPath)
  return mount(App, {
    ...(attachTo ? { attachTo } : {}),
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
    resetRuntimeLogDialogForTests()
    resetAppearanceForTests()
    localStorage.clear()
    vi.restoreAllMocks()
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

  it('版本更新作为独立一级菜单展示，有更新时显示柔和绿色「新」角标且无更新时隐藏', async () => {
    const router = await createTestRouter('/accounts')
    const wrapperWithBadge = mount(AppSidebar, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
      },
      props: {
        isMobile: false,
        isMenuOpen: false,
        username: 'admin',
        hasUpdate: true,
      },
    })

    const settingsSubMenu = wrapperWithBadge
      .findAll('.el-sub-menu')
      .find((subMenu) => subMenu.find('.el-sub-menu__title').text().includes('系统设置'))
    expect(settingsSubMenu).toBeDefined()
    expect(settingsSubMenu!.text()).not.toContain('版本更新')

    const allMenuItems = wrapperWithBadge.findAll('.el-menu-item')
    const updateMenuItem = allMenuItems.find((item) => item.text().includes('版本更新'))
    expect(updateMenuItem).toBeDefined()
    expect(updateMenuItem!.find('.qms-menu-badge').text()).toBe('新')

    await wrapperWithBadge.setProps({ hasUpdate: false })
    expect(updateMenuItem!.find('.qms-menu-badge').exists()).toBe(false)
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

    const mainEl = wrapper.get('.qms-main')
    const mobileHeaderEl = wrapper.get('.qms-mobile-header')
    expect(mainEl.attributes('inert')).toBeUndefined()
    expect(mobileHeaderEl.attributes('inert')).toBeUndefined()

    const userMenuTrigger = wrapper.get('[aria-label="打开用户菜单"]')
    await userMenuTrigger.trigger('click')
    expect(wrapper.find('[role="menu"][aria-label="用户菜单"]').exists()).toBe(true)

    const menuButton = wrapper.get('button[aria-controls="mobile-navigation"]')
    expect(menuButton.attributes('aria-label')).toBe('打开菜单')
    expect(menuButton.attributes('aria-expanded')).toBe('false')

    await menuButton.trigger('click')
    expect(menuButton.attributes('aria-label')).toBe('关闭菜单')
    expect(menuButton.attributes('aria-expanded')).toBe('true')
    expect(mainEl.attributes('inert')).toBeDefined()
    expect(mobileHeaderEl.attributes('inert')).toBeDefined()
    expect(wrapper.find('[role="menu"][aria-label="用户菜单"]').exists()).toBe(false)

    await menuButton.trigger('click')
    expect(mainEl.attributes('inert')).toBeUndefined()
    expect(mobileHeaderEl.attributes('inert')).toBeUndefined()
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

  it('移动端抽屉展开时焦点移入侧栏容器，关闭恢复至菜单按钮，切回桌面端不残留 tabindex', async () => {
    vi.stubGlobal('innerWidth', 390)
    const wrapper = await mountApp('/accounts', document.body)

    const menuButton = wrapper.get('button[aria-controls="mobile-navigation"]')
    const aside = wrapper.get('#mobile-navigation')
    expect(aside.attributes('tabindex')).toBe('-1')
    expect(aside.attributes('inert')).toBeDefined()

    ;(menuButton.element as HTMLButtonElement).focus()
    expect(document.activeElement).toBe(menuButton.element)

    // 展开抽屉后清除 :inert 并将焦点移入 #mobile-navigation
    await menuButton.trigger('click')
    await flushPromises()
    expect(aside.attributes('inert')).toBeUndefined()
    expect(document.activeElement).toBe(aside.element)

    // 焦点位于侧栏内部子控件时，按 Esc 关闭抽屉后应恢复到移动端菜单按钮
    const themeBtn = wrapper.get('button.qms-sidebar-theme-btn').element as HTMLButtonElement
    themeBtn.focus()
    expect(document.activeElement).toBe(themeBtn)
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(aside.attributes('inert')).toBeDefined()
    expect(document.activeElement).toBe(menuButton.element)

    // 抽屉打开状态下视口切回桌面端时收起抽屉、不尝试恢复移动顶栏焦点并移除 tabindex
    await menuButton.trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(aside.element)

    vi.stubGlobal('innerWidth', 1280)
    window.dispatchEvent(new Event('resize'))
    await flushPromises()
    expect(wrapper.find('button[aria-controls="mobile-navigation"]').exists()).toBe(false)
    expect(aside.attributes('tabindex')).toBeUndefined()
    expect(aside.attributes('inert')).toBeUndefined()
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

    // 打开气泡但不触发登出，且焦点移入取消按钮
    await logoutBtn.trigger('click')
    await wrapper.vm.$nextTick()
    expect(logoutBtn.attributes('aria-expanded')).toBe('true')
    const popover = wrapper.get('.qms-sidebar-logout-popover[role="alertdialog"]')
    expect(popover.text()).toContain('退出当前登录？')
    expect(popover.text()).toContain('退出后需重新验证管理员密码')
    expect(logoutSpy).not.toHaveBeenCalled()

    // 取消按钮获得焦点；点击取消关闭并恢复焦点到退出按钮
    const cancelBtn = popover.findAll('button').find((button) => button.text().trim() === '取消')!
    expect(document.activeElement).toBe(cancelBtn.element)
    await cancelBtn.trigger('click')
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)
    expect(document.activeElement).toBe(logoutBtn.element)
    expect(logoutSpy).not.toHaveBeenCalled()

    // Esc 关闭并恢复焦点
    await logoutBtn.trigger('click')
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(true)
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)
    expect(document.activeElement).toBe(logoutBtn.element)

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
      .find((button) => button.text().trim() === '退出登录')!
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

  it('AppSidebar 仅在移动端打开抽屉后启用滑动过渡，切回桌面清除状态并关闭残留退出确认', async () => {
    const addListenerSpy = vi.spyOn(document, 'addEventListener')
    const removeListenerSpy = vi.spyOn(document, 'removeEventListener')
    try {
      const router = await createTestRouter('/accounts')
      const wrapper = mount(AppSidebar, {
        props: {
          isMobile: false,
          isMenuOpen: false,
          username: 'admin',
          loggingOut: false,
        },
        global: {
          plugins: [router, ElementPlus],
        },
      })

      // 桌面缩窄到移动端但不打开抽屉时，不触发收起滑出过渡，并自动清理桌面打开的退出气泡
      await wrapper.get('button.qms-sidebar-logout-btn').trigger('click')
      expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(true)

      const keydownAdditions = addListenerSpy.mock.calls.filter(([type]) => type === 'keydown')
      expect(keydownAdditions).toHaveLength(1)
      const escapeHandler = keydownAdditions[0]?.[1]
      expect(escapeHandler).toBeTypeOf('function')

      removeListenerSpy.mockClear()
      await wrapper.setProps({ isMobile: true, isMenuOpen: false })
      const aside = wrapper.get('.qms-sidebar')
      expect(aside.classes()).toContain('mobile-aside')
      expect(aside.classes()).not.toContain('mobile-aside--animated')
      expect(wrapper.find('.qms-sidebar-logout-popover').exists()).toBe(false)

      // 验证全局 Esc 监听已随桌面->移动关闭而解绑同一 handler
      expect(removeListenerSpy).toHaveBeenCalledWith('keydown', escapeHandler)
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      await wrapper.vm.$nextTick()
      expect(wrapper.emitted('closeMenu')).toBeUndefined()

      // 打开一次移动抽屉后启用过渡类，关闭抽屉保持过渡类以便动画收起
      await wrapper.setProps({ isMenuOpen: true })
      expect(aside.classes()).toContain('mobile-aside--animated')
      await wrapper.setProps({ isMenuOpen: false })
      expect(aside.classes()).toContain('mobile-aside--animated')

      // 回到桌面端清理移动端过渡类
      await wrapper.setProps({ isMobile: false, isMenuOpen: false })
      expect(wrapper.get('.qms-sidebar').classes()).not.toContain('mobile-aside--animated')
    } finally {
      addListenerSpy.mockRestore()
      removeListenerSpy.mockRestore()
    }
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

    // 原地切为两段式确认，alertdialog 不嵌套在 role="menu" 内，且焦点移入取消按钮、尚未触发登出
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.user-menu-popover [role="menu"]').exists()).toBe(false)
    const confirmBox = wrapper.get('.user-menu-popover [role="alertdialog"]')
    expect(confirmBox.element.closest('[role="menu"]')).toBeNull()
    expect(confirmBox.text()).toContain('退出当前登录？')
    expect(logoutSpy).not.toHaveBeenCalled()

    // 取消按钮获得焦点；点击取消回到一步菜单并将焦点留在菜单首项（不跳出已打开的浮层）
    const cancelBtn = confirmBox
      .findAll('button')
      .find((button) => button.text().trim() === '取消')!
    expect(document.activeElement).toBe(cancelBtn.element)
    await cancelBtn.trigger('click')
    await wrapper.vm.$nextTick()
    expect(wrapper.find('[role="alertdialog"]').exists()).toBe(false)
    const restoredMenu = wrapper.get('[role="menu"][aria-label="用户菜单"]')
    const restoredFirstItem = restoredMenu.get('button[role="menuitem"]')
    expect(restoredFirstItem.text().trim()).toBe('运行日志')
    expect(document.activeElement).toBe(restoredFirstItem.element)

    // Esc 关闭用户菜单时恢复焦点到用户按钮
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.user-menu-popover').exists()).toBe(false)
    expect(document.activeElement).toBe(wrapper.get('.user-btn').element)

    // 路由切换自动关闭已打开的用户菜单
    await wrapper.get('[aria-label="打开用户菜单"]').trigger('click')
    expect(wrapper.find('.user-menu-popover').exists()).toBe(true)
    await router.push('/settings/user')
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.user-menu-popover').exists()).toBe(false)

    // 再次进入并确认退出
    await wrapper.get('[aria-label="打开用户菜单"]').trigger('click')
    await wrapper
      .get('[role="menu"][aria-label="用户菜单"]')
      .findAll('button')
      .find((button) => button.text().trim() === '退出登录')!
      .trigger('click')
    await wrapper
      .get('.user-menu-popover [role="alertdialog"]')
      .findAll('button')
      .find((button) => button.text().trim() === '退出登录')!
      .trigger('click')
    await flushPromises()

    expect(logoutSpy).toHaveBeenCalledTimes(1)
    expect(document.body.querySelector('.el-message-box')).toBeNull()
    expect(router.currentRoute.value.path).toBe('/login')
  })

  it('侧边栏“使用帮助”渲染在 el-menu 之外，点击仅打开外链并关闭移动端抽屉，不触发路由跳转', async () => {
    const openSpy = vi.spyOn(window, 'open').mockImplementation(() => null)
    const router = await createTestRouter('/accounts')
    const pushSpy = vi.spyOn(router, 'push')

    const wrapper = mount(AppSidebar, {
      props: {
        isMobile: true,
        isMenuOpen: true,
        username: 'admin',
      },
      global: {
        plugins: [router, ElementPlus],
      },
    })

    const helpButton = wrapper
      .findAll('button.qms-sidebar-help-btn')
      .find((btn) => btn.text().includes('使用帮助'))!
    expect(helpButton.attributes('type')).toBe('button')
    expect(helpButton.text()).toContain('使用帮助')
    expect(helpButton.element.closest('.el-menu')).toBeNull()

    await helpButton.trigger('click')
    await flushPromises()

    expect(openSpy).toHaveBeenCalledWith(
      'https://github.com/chen8945/QMediaSync/wiki',
      '_blank',
      'noopener,noreferrer',
    )
    expect(pushSpy).not.toHaveBeenCalled()
    expect(router.currentRoute.value.path).toBe('/accounts')
    expect(wrapper.emitted('closeMenu')).toHaveLength(1)
  })

  it('脱离侧栏的外观面板支持切换主题、方向键切换强调色、与快速跳转互斥且按 Esc 归还焦点，底部常驻运行日志入口可用', async () => {
    initAppearance()
    vi.stubGlobal('innerWidth', 1280)
    const router = await createTestRouter('/accounts')
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({
      user: { id: '1', username: 'admin' },
      csrfToken: 'csrf-token',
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
    await flushPromises()

    const themeBtn = wrapper.get('.qms-sidebar-theme-btn')
    await themeBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()

    const panel = document.body.querySelector<HTMLElement>('.qms-theme-panel')
    expect(panel).not.toBeNull()
    expect(panel!.closest('.qms-sidebar')).toBeNull()

    panel!.querySelector<HTMLButtonElement>('[data-quick-theme="cinema-amber"]')!.click()
    await flushPromises()
    expect(document.documentElement.getAttribute('data-theme')).toBe('cinema-amber')

    // Roving Tabindex：仅选中项 tabindex="0"，方向键组内切换强调色
    const themeAutoRadio = panel!.querySelector<HTMLButtonElement>('[data-quick-accent="theme"]')!
    const blueRadio = panel!.querySelector<HTMLButtonElement>('[data-quick-accent="blue"]')!
    expect(themeAutoRadio.getAttribute('tabindex')).toBe('0')
    expect(blueRadio.getAttribute('tabindex')).toBe('-1')
    themeAutoRadio.focus()
    themeAutoRadio.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }))
    await flushPromises()
    expect(document.documentElement.getAttribute('data-accent')).toBe('blue')
    expect(document.activeElement).toBe(blueRadio)

    // 按 Ctrl+K 呼出快速跳转时自动关闭外观面板，再按 Esc 焦点归还给主题按钮（不掉回 body）
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }))
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(document.body.querySelector('.qms-theme-panel')).toBeNull()
    expect(document.body.querySelector('.qms-quick-jump-panel')).not.toBeNull()

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(document.body.querySelector('.qms-quick-jump-panel')).toBeNull()
    expect(document.activeElement).toBe(themeBtn.element)

    // 打开运行日志并将焦点移入弹窗内部关闭按钮后按 Ctrl+K：
    // 日志互斥关闭且滞后退场不抢输入框焦点，按 Esc 关闭快速跳转后焦点仍回到侧栏「运行日志」按钮
    const runtimeLogBtn = wrapper.get('[data-testid="sidebar-runtime-log-btn"]')
    await runtimeLogBtn.trigger('click')
    expect(runtimeLogDialogOpen.value).toBe(true)
    const transientCloseBtn = document.createElement('button')
    document.body.appendChild(transientCloseBtn)
    transientCloseBtn.focus()
    try {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }))
      await flushPromises()
      transientCloseBtn.remove()
      expect(runtimeLogDialogOpen.value).toBe(false)
      const quickJumpInput = document.body.querySelector<HTMLInputElement>('.qms-quick-jump-input')!
      expect(document.activeElement).toBe(quickJumpInput)
      restoreRuntimeLogReturnFocus()
      expect(document.activeElement).toBe(quickJumpInput)
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
      await flushPromises()
      expect(document.body.querySelector('.qms-quick-jump-panel')).toBeNull()
      expect(document.activeElement).toBe(runtimeLogBtn.element)
    } finally {
      transientCloseBtn.remove()
    }
  })

  it('移动端右上用户菜单提供运行日志与底抽屉外观入口，关闭日志归还用户按钮焦点且登出自动关闭', async () => {
    initAppearance()
    vi.stubGlobal('innerWidth', 375)
    const router = await createTestRouter('/accounts')
    const pinia = createPinia()
    setActivePinia(pinia)
    const authStore = useAuthStore(pinia)
    authStore.login({
      user: { id: '1', username: 'admin' },
      csrfToken: 'csrf-token',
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
    await flushPromises()

    await wrapper.get('[aria-label="打开用户菜单"]').trigger('click')
    await wrapper.get('[data-testid="mobile-menu-appearance"]').trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(document.body.querySelector('.qms-theme-panel.is-mobile-sheet')).not.toBeNull()

    // 移动端过渡期间 pointerdown 命中根节点不会误关底抽屉，只有点击遮罩才关闭
    document.documentElement.dispatchEvent(new Event('pointerdown', { bubbles: true }))
    await flushPromises()
    expect(document.body.querySelector('.qms-theme-panel.is-mobile-sheet')).not.toBeNull()

    // 移动端点击遮罩（pointerdown + click）关闭底抽屉并归还焦点到用户按钮
    const scrim = document.body.querySelector<HTMLElement>('.qms-theme-panel-scrim')!
    scrim.dispatchEvent(new Event('pointerdown', { bubbles: true }))
    scrim.click()
    await flushPromises()
    expect(document.body.querySelector('.qms-theme-panel')).toBeNull()
    expect(document.activeElement).toBe(wrapper.get('.user-btn').element)

    // 移动端从左侧抽屉打开外观面板后关闭，焦点归还给顶栏菜单按钮（不落入 inert 侧栏或 body）
    await wrapper.get('.menu-toggle').trigger('click')
    await flushPromises()
    await wrapper.get('.qms-sidebar-theme-btn').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('.qms-theme-panel.is-mobile-sheet')).not.toBeNull()
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(document.body.querySelector('.qms-theme-panel')).toBeNull()
    expect(document.activeElement).toBe(wrapper.get('.menu-toggle').element)

    // 移动端用户菜单直接切换深浅外观后归焦至用户按钮
    await wrapper.get('[aria-label="打开用户菜单"]').trigger('click')
    await wrapper.get('[data-testid="mobile-menu-toggle-dark"]').trigger('click')
    await flushPromises()
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    expect(document.activeElement).toBe(wrapper.get('.user-btn').element)

    await wrapper.get('[aria-label="打开用户菜单"]').trigger('click')
    await wrapper.get('[data-testid="mobile-menu-runtime-log"]').trigger('click')
    expect(runtimeLogDialogOpen.value).toBe(true)

    restoreRuntimeLogReturnFocus()
    expect(document.activeElement).toBe(wrapper.get('.user-btn').element)

    authStore.clearAuth()
    await flushPromises()
    expect(runtimeLogDialogOpen.value).toBe(false)
  })

  it('App 通过 ComponentErrorBoundary 捕获页面渲染异常并支持重试恢复', async () => {
    const consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    let shouldThrow = true
    const ThrowingRoutePage = defineComponent({
      setup() {
        return () => {
          if (shouldThrow) {
            throw new Error('boom')
          }
          return h('div', { class: 'recovered-route-page' }, '正常渲染')
        }
      },
    })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: routes.getRoutes().map((route) => ({
        path: route.path,
        name: route.name,
        meta: route.meta,
        component: route.path === '/accounts' ? ThrowingRoutePage : { template: '<div />' },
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
    await flushPromises()

    const fallback = wrapper.get('[data-testid="component-error-boundary"]')
    expect(fallback.attributes('role')).toBe('alert')
    expect(fallback.text()).toContain('页面渲染出现异常')
    expect(consoleErrorSpy).toHaveBeenCalled()

    shouldThrow = false
    const retryBtn = fallback.findAll('button').find((button) => button.text().trim() === '重试')!
    await retryBtn.trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="component-error-boundary"]').exists()).toBe(false)
    expect(wrapper.get('.recovered-route-page').text()).toBe('正常渲染')
  })
})

describe('共享图标注册表', () => {
  it('提供云服务图标并保留未知图标的 Setting 回退', () => {
    expect(getIconComponent('Cloudy')).toBe(Cloudy)
    expect(getIconComponent('missing-icon')).toBe(Setting)
    expect(getIconComponent()).toBe(Setting)
  })
})
