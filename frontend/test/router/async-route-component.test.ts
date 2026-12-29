// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, nextTick, type Component } from 'vue'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { createAsyncRouteComponent } from '@/router/asyncRoute'

import { createDeferred } from '../support/deferred'

const createHarness = (component: Component, title: string) => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', component: { template: '<div>首页</div>' } },
      { path: '/target', component, meta: { title, requiresAuth: false } },
    ],
  })
  const wrapper = mount(
    defineComponent({ components: { RouterView }, template: '<RouterView />' }),
    {
      global: { plugins: [router] },
    },
  )

  return { router, wrapper }
}

describe('createAsyncRouteComponent', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('在页面模块未完成时立即导航并显示极简加载态', async () => {
    const deferred = createDeferred<Component>()
    const loader = vi.fn(() => deferred.promise)
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => undefined)
    const { router, wrapper } = createHarness(
      createAsyncRouteComponent('SlowRoutePage', loader),
      '慢速页面',
    )

    await router.push('/')
    await router.isReady()
    await router.push('/target')
    await nextTick()

    expect(router.currentRoute.value.path).toBe('/target')
    expect(loader).toHaveBeenCalledTimes(1)
    const loading = wrapper.get('[data-testid="route-loading"]')
    expect(loading.attributes('role')).toBe('status')
    expect(loading.attributes('aria-live')).toBe('polite')
    expect(loading.attributes('aria-busy')).toBe('true')
    expect(loading.text()).toContain('慢速页面')
    expect(loading.text()).toContain('加载中…')
    expect(warn.mock.calls.flat().join(' ')).not.toContain('VUE_ROUTER_R0029')

    deferred.resolve(defineComponent({ template: '<div data-testid="loaded-page">已加载</div>' }))
    await flushPromises()

    expect(wrapper.get('[data-testid="loaded-page"]').text()).toBe('已加载')
    wrapper.unmount()
  })

  it('支持通过 options.loadingComponent 覆盖默认列表骨架占位', async () => {
    const deferred = createDeferred<Component>()
    const CustomLoading = defineComponent({
      template: '<div data-testid="custom-route-loading">自定义占位</div>',
    })
    const { router, wrapper } = createHarness(
      createAsyncRouteComponent('LoginLikePage', () => deferred.promise, {
        loadingComponent: CustomLoading,
      }),
      '登录',
    )

    await router.push('/')
    await router.isReady()
    await router.push('/target')
    await nextTick()

    expect(wrapper.find('[data-testid="route-loading"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="custom-route-loading"]').text()).toBe('自定义占位')

    deferred.resolve(defineComponent({ template: '<div data-testid="loaded-login">表单</div>' }))
    await flushPromises()
    expect(wrapper.get('[data-testid="loaded-login"]').text()).toBe('表单')
    wrapper.unmount()
  })

  it('在页面模块加载失败时显示重新加载操作', async () => {
    const { router, wrapper } = createHarness(
      createAsyncRouteComponent('FailedRoutePage', () =>
        Promise.reject(new Error('chunk unavailable')),
      ),
      '失败页面',
    )
    vi.spyOn(console, 'error').mockImplementation(() => undefined)

    await router.push('/')
    await router.isReady()
    await router.push('/target')
    await flushPromises()

    const errorSection = wrapper.get('[data-testid="route-load-error"]')
    expect(errorSection.attributes('role')).toBe('alert')
    expect(errorSection.text()).toContain('失败页面')
    const retryButton = errorSection.get('button')
    expect(retryButton.attributes('type')).toBe('button')
    expect(retryButton.attributes('aria-label')).toBe('重新加载页面')
    expect(retryButton.text()).toBe('重新加载')
    const reload = vi.fn()
    vi.stubGlobal('location', { ...window.location, reload })
    await retryButton.trigger('click')
    expect(reload).toHaveBeenCalledOnce()
    wrapper.unmount()
  })
})
