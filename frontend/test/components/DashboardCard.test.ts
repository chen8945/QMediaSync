// @vitest-environment happy-dom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { Calendar } from '@element-plus/icons-vue'
import { afterEach, describe, expect, it } from 'vitest'
import DashboardCard from '@/components/dashboard/DashboardCard.vue'

enableAutoUnmount(afterEach)

describe('DashboardCard 首页标准卡片薄壳与自定义 CSS 可覆盖性', () => {
  it('默认输出单行 h2 标题与 .qms-card/.qms-dashboard-card 地标，传 subtitle 时自动切入双行档', () => {
    const single = mount(DashboardCard, {
      props: {
        title: '即将运行',
        icon: Calendar,
      },
      attrs: {
        class: 'qms-usage-tips',
      },
      slots: {
        'header-extra': '<span class="extra-slot">共 4 项</span>',
        default: '<div class="card-body">内容</div>',
      },
      global: { plugins: [ElementPlus] },
    })

    const section = single.get('section')
    expect(section.attributes('aria-label')).toBe('即将运行')
    expect(section.classes()).toContain('qms-card')
    expect(section.classes()).toContain('qms-dashboard-card')
    expect(section.classes()).toContain('qms-dashboard-card--tone-brand')
    expect(section.classes()).toContain('qms-usage-tips')
    expect(section.classes()).not.toContain('qms-dashboard-card--with-subtitle')
    expect(single.get('h2.qms-dashboard-card__title').text()).toBe('即将运行')
    expect(single.get('.extra-slot').text()).toBe('共 4 项')

    const withSubtitle = mount(DashboardCard, {
      props: {
        title: '115 接口监控',
        subtitle: '请求频率与限流状态',
        iconTone: 'teal',
        variant: 'sm',
        ariaLabel: '自定义地标',
      },
      slots: {
        icon: '<span class="custom-icon-slot" />',
      },
      global: { plugins: [ElementPlus] },
    })

    const subSection = withSubtitle.get('section')
    expect(subSection.attributes('aria-label')).toBe('自定义地标')
    expect(subSection.classes()).toContain('qms-card-sm')
    expect(subSection.classes()).toContain('qms-dashboard-card--tone-teal')
    expect(subSection.classes()).toContain('qms-dashboard-card--with-subtitle')
    expect(withSubtitle.get('.qms-dashboard-card__subtitle').text()).toBe('请求频率与限流状态')
    expect(withSubtitle.find('.custom-icon-slot').exists()).toBe(true)
  })

  it('样式使用 :where(...) 压低权重并暴露间距 CSS 变量，保证用户自定义 CSS 无需 !important 即可覆盖', () => {
    const source = readFileSync(
      resolve(__dirname, '../../src/components/dashboard/DashboardCard.vue'),
      'utf8',
    )
    expect(source).toContain(':where(.qms-dashboard-card)')
    expect(source).toContain('var(--qms-dashboard-card-padding, 16px 18px)')
    expect(source).toContain(
      'var(--qms-dashboard-card-padding-mobile, var(--qms-dashboard-card-padding, 14px 16px))',
    )
  })
})
