// @vitest-environment happy-dom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus, { ElIcon } from 'element-plus'
import { defineComponent, h, nextTick, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import AppMobileHeader from '@/components/shell/AppMobileHeader.vue'
import { provideMobileHeaderTarget } from '@/composables/useMobileHeaderTarget'
import { provideQuickJumpTrigger } from '@/composables/useQuickJumpTrigger'
import { extractMediaBlock, extractRule } from '../../support/css'

enableAutoUnmount(afterEach)

const mobileHeaderSource = readFileSync(
  resolve(__dirname, '../../../src/components/shell/AppMobileHeader.vue'),
  'utf-8',
)

const createHeaderRouter = async () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: { template: '<div />' } }],
  })
  await router.push('/')
  await router.isReady()
  return router
}

describe('AppMobileHeader 快速跳转入口与图标规范', () => {
  it('未注入触发器时不渲染搜索按钮，左右圆形按钮统一使用 15px 图标', async () => {
    const router = await createHeaderRouter()
    const wrapper = mount(AppMobileHeader, {
      props: {
        title: '仪表盘',
        username: 'admin',
        isMenuOpen: false,
      },
      global: { plugins: [router, ElementPlus] },
    })

    expect(wrapper.find('[data-testid="mobile-header-quick-jump"]').exists()).toBe(false)
    expect(wrapper.get('.menu-toggle').getComponent(ElIcon).props('size')).toBe(15)
    expect(wrapper.get('.user-btn').getComponent(ElIcon).props('size')).toBe(15)
  })

  it('注入并启用触发器时在 .mobile-header-actions 内渲染 15px 纯图标搜索按钮并响应点击', async () => {
    const router = await createHeaderRouter()
    const enabled = ref(true)
    const onOpen = vi.fn()

    const Host = defineComponent({
      setup() {
        provideMobileHeaderTarget()
        provideQuickJumpTrigger(onOpen, enabled)
        return () =>
          h(AppMobileHeader, {
            title: '仪表盘',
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
    expect(searchBtn.getComponent(ElIcon).props('size')).toBe(15)

    await searchBtn.trigger('click')
    expect(onOpen).toHaveBeenCalledTimes(1)

    enabled.value = false
    await nextTick()
    expect(wrapper.find('[data-testid="mobile-header-quick-jump"]').exists()).toBe(false)
  })

  it('样式契约统一 32px 视觉按钮、42px 触控热区、30px 横屏紧凑尺寸与主色新增变体', () => {
    const rightSectionRule = extractRule(mobileHeaderSource, '.right-section')
    expect(rightSectionRule).toContain('gap: 6px;')

    const actionsRowRule = extractRule(mobileHeaderSource, '.mobile-header-actions')
    expect(actionsRowRule).toContain('gap: 6px;')

    const actionBaseRule = extractRule(
      mobileHeaderSource,
      '.mobile-header-actions :deep(.qms-mobile-header-action)',
    )
    expect(actionBaseRule).toContain('height: 32px;')

    const iconOnlyRule = extractRule(
      mobileHeaderSource,
      '.mobile-header-actions :deep(.qms-mobile-header-action--icon-only)',
    )
    expect(iconOnlyRule).toContain('width: 32px;')
    expect(iconOnlyRule).toContain('height: 32px;')

    const iconOnlyHitAreaRule = extractRule(
      mobileHeaderSource,
      '.mobile-header-actions :deep(.qms-mobile-header-action--icon-only)::after',
    )
    expect(iconOnlyHitAreaRule).toContain('inset: -5px;')

    const menuUserRule = extractRule(mobileHeaderSource, '.menu-toggle,\n.user-btn')
    expect(menuUserRule).toContain('width: 32px;')
    expect(menuUserRule).toContain('height: 32px;')

    const menuUserHitAreaRule = extractRule(
      mobileHeaderSource,
      '.menu-toggle::after,\n.user-btn::after',
    )
    expect(menuUserHitAreaRule).toContain('inset: -5px;')

    const primaryRule = extractRule(
      mobileHeaderSource,
      '.mobile-header-actions :deep(.qms-mobile-header-action--primary)',
    )
    expect(primaryRule).toContain('--qms-brand-solid')
    expect(primaryRule).toContain('border-color: transparent;')
    expect(primaryRule).toContain('--qms-on-brand')

    const primaryActiveRule = extractRule(
      mobileHeaderSource,
      '.mobile-header-actions :deep(.qms-mobile-header-action--primary:active:not(:disabled))',
    )
    expect(primaryActiveRule).toContain('transform: scale(0.94);')

    const primaryFocusRule = extractRule(
      mobileHeaderSource,
      '.mobile-header-actions :deep(.qms-mobile-header-action--primary:focus-visible:not(:disabled))',
    )
    expect(primaryFocusRule).toContain('--qms-brand-solid-hover')

    const landscapeBlock = extractMediaBlock(
      mobileHeaderSource,
      '@media (max-width: 768px) and (max-height: 500px) and (orientation: landscape)',
    )
    expect(extractRule(landscapeBlock, '.menu-toggle,\n  .user-btn')).toContain('width: 30px;')
    expect(extractRule(landscapeBlock, '.menu-toggle,\n  .user-btn')).toContain('height: 30px;')
    expect(
      extractRule(landscapeBlock, '.mobile-header-actions :deep(.qms-mobile-header-action)'),
    ).toContain('height: 30px;')
    expect(
      extractRule(
        landscapeBlock,
        '.mobile-header-actions :deep(.qms-mobile-header-action--icon-only)',
      ),
    ).toContain('width: 30px;')
    expect(
      extractRule(
        landscapeBlock,
        '.mobile-header-actions :deep(.qms-mobile-header-action--icon-only)',
      ),
    ).toContain('height: 30px;')
  })
})
