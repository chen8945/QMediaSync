// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { defineComponent, h, nextTick, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import AppMobileHeader from '@/components/shell/AppMobileHeader.vue'
import { provideMobileHeaderTarget } from '@/composables/useMobileHeaderTarget'
import { provideQuickJumpTrigger } from '@/composables/useQuickJumpTrigger'

enableAutoUnmount(afterEach)

const createHeaderRouter = async () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: { template: '<div />' } }],
  })
  await router.push('/')
  await router.isReady()
  return router
}

describe('AppMobileHeader 快速跳转入口', () => {
  it('未注入触发器时不渲染搜索按钮', async () => {
    const router = await createHeaderRouter()
    const wrapper = mount(AppMobileHeader, {
      props: {
        title: '控制台',
        username: 'admin',
        isMenuOpen: false,
      },
      global: { plugins: [router, ElementPlus] },
    })

    expect(wrapper.find('[data-testid="mobile-header-quick-jump"]').exists()).toBe(false)
  })

  it('注入并启用触发器时在 .mobile-header-actions 内渲染纯图标搜索按钮并响应点击', async () => {
    const router = await createHeaderRouter()
    const enabled = ref(true)
    const onOpen = vi.fn()

    const Host = defineComponent({
      setup() {
        provideMobileHeaderTarget()
        provideQuickJumpTrigger(onOpen, enabled)
        return () =>
          h(AppMobileHeader, {
            title: '控制台',
            username: 'admin',
            isMenuOpen: false,
          })
      },
    })

    const wrapper = mount(Host, {
      global: { plugins: [router, ElementPlus] },
    })

    const searchBtn = wrapper.find(
      '.mobile-header-actions [data-testid="mobile-header-quick-jump"]',
    )
    expect(searchBtn.exists()).toBe(true)
    expect(searchBtn.classes()).toContain('qms-mobile-header-action')
    expect(searchBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(searchBtn.attributes('aria-label')).toBe('快速跳转与设置搜索')
    expect(searchBtn.text().trim()).toBe('')

    await searchBtn.trigger('click')
    expect(onOpen).toHaveBeenCalledTimes(1)

    enabled.value = false
    await nextTick()
    expect(wrapper.find('[data-testid="mobile-header-quick-jump"]').exists()).toBe(false)
  })
})
