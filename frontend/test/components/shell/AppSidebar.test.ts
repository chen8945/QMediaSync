// @vitest-environment happy-dom
import { Cloudy, Setting } from '@element-plus/icons-vue'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus, { ElPagination } from 'element-plus'
import { createPinia } from 'pinia'
import { h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import App from '@/App.vue'
import { getIconComponent } from '@/components/common/iconRegistry'
import { httpKey } from '@/http/client'
import routes from '@/router'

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
})

describe('共享图标注册表', () => {
  it('提供云服务图标并保留未知图标的 Setting 回退', () => {
    expect(getIconComponent('Cloudy')).toBe(Cloudy)
    expect(getIconComponent('missing-icon')).toBe(Setting)
    expect(getIconComponent()).toBe(Setting)
  })
})
