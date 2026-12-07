// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { defineComponent, h, KeepAlive, nextTick, onMounted, ref, shallowRef } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import AppMobileHeader from '@/components/shell/AppMobileHeader.vue'
import {
  mobileHeaderActionsKey,
  provideMobileHeaderTarget,
} from '@/composables/useMobileHeaderTarget'
import AppHome from '@/views/dashboard/AppHome.vue'

const { disconnect, logViewerMounts } = vi.hoisted(() => ({
  disconnect: vi.fn(),
  logViewerMounts: vi.fn(),
}))

// defineAsyncComponent 只会对带 __esModule 标记的模块取 default。
vi.mock('@/components/log/AppLogViewer.vue', () => ({
  __esModule: true,
  default: defineComponent({
    name: 'AppLogViewer',
    props: {
      logPath: { type: String, default: '' },
      isRealTime: { type: Boolean, default: false },
      fullscreen: { type: Boolean, default: false },
      height: { type: String, default: '' },
      mobileHeight: { type: String, default: '' },
    },
    setup(props, { expose }) {
      onMounted(() => {
        logViewerMounts({
          logPath: props.logPath,
          isRealTime: props.isRealTime,
          fullscreen: props.fullscreen,
          height: props.height,
          mobileHeight: props.mobileHeight,
        })
      })
      expose({ disconnect })
      return () => h('div', { class: 'log-viewer-double' })
    },
  }),
}))

vi.mock('@/components/dashboard/HourlyStatsChart.vue', () => ({
  __esModule: true,
  default: defineComponent({ name: 'HourlyStatsChart', render: () => h('div') }),
}))

enableAutoUnmount(afterEach)

const mountHome = () =>
  mount(AppHome, {
    attachTo: document.body,
    global: {
      plugins: [ElementPlus],
      stubs: {
        // 保留真实 Transition，让 ElDialog 关闭时正常触发生命周期钩子 beforeLeave/afterLeave。
        transition: false,
        PageHeader: { template: '<header><slot name="actions" /></header>' },
        AnnouncementCard: true,
        QueueStatsCard: true,
        VersionManager: true,
      },
    },
  })

describe('首页运行日志弹窗', () => {
  afterEach(() => {
    disconnect.mockClear()
    logViewerMounts.mockClear()
    document.body.innerHTML = ''
    vi.unstubAllGlobals()
  })

  it('仅在打开弹窗时挂载日志查看器，关闭弹窗时断开实时日志连接并卸载', async () => {
    const warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => undefined)
    try {
      const wrapper = mountHome()
      await flushPromises()

      expect(logViewerMounts).not.toHaveBeenCalled()
      expect(document.body.querySelector('.log-viewer-double')).toBeNull()

      const openButton = wrapper.findAll('button').find((button) => button.text() === '运行日志')
      expect(openButton).toBeTruthy()
      await openButton?.trigger('click')
      await flushPromises()

      expect(logViewerMounts).toHaveBeenCalledExactlyOnceWith({
        logPath: 'app.log',
        isRealTime: true,
        fullscreen: true,
        height: '',
        mobileHeight: '',
      })
      expect(document.body.querySelector('.log-viewer-double')).not.toBeNull()
      expect(disconnect).not.toHaveBeenCalled()

      const closeButton = document.body.querySelector<HTMLButtonElement>('.el-dialog__headerbtn')
      expect(closeButton).not.toBeNull()
      closeButton?.click()
      await flushPromises()

      expect(disconnect).toHaveBeenCalledTimes(1)

      // 等待 ElDialog 退出过渡完成（afterLeave 同步 v-model=false），确认仅弹窗开启时挂载日志组件。
      await new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      )
      await flushPromises()
      expect(document.body.querySelector('.log-viewer-double')).toBeNull()
      expect(warnSpy).not.toHaveBeenCalled()
    } finally {
      warnSpy.mockRestore()
    }
  })

  it('使用提示卡片暴露稳定 .qms-usage-tips 类钩子，且圆形序号不混用 tabular-nums', async () => {
    const wrapper = mountHome()
    await flushPromises()

    const tipsCard = wrapper.get('section.qms-usage-tips[aria-label="使用提示"]')
    const badges = tipsCard.findAll('.notice-number')
    expect(badges.map((badge) => badge.text())).toEqual(['1', '2', '3', '4', '5'])
    badges.forEach((badge) => {
      expect(badge.classes()).not.toContain('qms-tabular')
    })
  })

  it('移动端通过顶栏动作槽传送「日志」按钮、避免重复渲染且卸载时自动清理', async () => {
    const slotEl = document.createElement('div')
    slotEl.className = 'mobile-header-actions'
    document.body.appendChild(slotEl)
    const targetRef = shallowRef<HTMLElement | null>(slotEl)

    try {
      vi.stubGlobal('innerWidth', 375)
      const wrapper = mount(AppHome, {
        attachTo: document.body,
        global: {
          plugins: [ElementPlus],
          provide: {
            [mobileHeaderActionsKey]: targetRef,
          },
          stubs: {
            transition: false,
            PageHeader: { template: '<header><slot name="actions" /></header>' },
            AnnouncementCard: true,
            QueueStatsCard: true,
            VersionManager: true,
          },
        },
      })
      await flushPromises()

      // 移动端不再在 PageHeader 内重复渲染「运行日志」按钮
      expect(wrapper.findAll('button').some((button) => button.text().includes('运行日志'))).toBe(
        false,
      )

      const teleportedButtons = slotEl.querySelectorAll<HTMLButtonElement>(
        'button.qms-mobile-header-action',
      )
      expect(teleportedButtons).toHaveLength(1)
      expect(teleportedButtons[0]?.getAttribute('aria-label')).toBe('运行日志')
      expect(teleportedButtons[0]?.textContent?.trim()).toBe('日志')

      teleportedButtons[0]?.click()
      await flushPromises()
      expect(logViewerMounts).toHaveBeenCalledTimes(1)

      wrapper.unmount()
      await flushPromises()
      expect(slotEl.querySelectorAll('button.qms-mobile-header-action')).toHaveLength(0)
    } finally {
      slotEl.remove()
      vi.unstubAllGlobals()
    }
  })

  it('集成真实 PageHeader、AppMobileHeader 与 KeepAlive：隐藏移动端空页头、支持缓存切换与视口尺寸回退', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/',
          component: { template: '<div />' },
          meta: { title: '首页', requiresAuth: false },
        },
      ],
    })
    await router.push('/')
    await router.isReady()

    const active = ref<'home' | 'other'>('home')
    const showMobileHeader = ref(true)
    const OtherPage = defineComponent({
      name: 'OtherPage',
      template: '<div class="other-page">其他页面</div>',
    })

    const ShellHost = defineComponent({
      components: { AppMobileHeader, AppHome, OtherPage, KeepAlive },
      setup() {
        provideMobileHeaderTarget()
        return { active, showMobileHeader }
      },
      template: `
        <div>
          <AppMobileHeader
            v-if="showMobileHeader"
            title="首页"
            username="admin"
            :is-menu-open="false"
          />
          <KeepAlive>
            <AppHome v-if="active === 'home'" />
            <OtherPage v-else />
          </KeepAlive>
        </div>
      `,
    })

    try {
      vi.stubGlobal('innerWidth', 375)
      const wrapper = mount(ShellHost, {
        attachTo: document.body,
        global: {
          plugins: [router, ElementPlus],
          stubs: {
            transition: false,
            AnnouncementCard: true,
            QueueStatsCard: true,
            VersionManager: true,
          },
        },
      })
      await flushPromises()

      // 移动端挂载完成后，按钮传送到 AppMobileHeader 且真实 PageHeader 同步去掉 with-aside / with-actions
      const pageHeader = wrapper.get('[data-testid="page-header"]')
      expect(pageHeader.classes()).not.toContain('qms-page-header--with-aside')
      expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')
      expect(
        wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action'),
      ).toHaveLength(1)

      // KeepAlive 切走时清理顶栏传送按钮，切回时自动恢复
      active.value = 'other'
      await nextTick()
      await flushPromises()
      expect(
        wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action'),
      ).toHaveLength(0)

      active.value = 'home'
      await nextTick()
      await flushPromises()
      expect(
        wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action'),
      ).toHaveLength(1)

      // 切回桌面端（AppMobileHeader 卸载并清零 target）时回退至 PageHeader #actions
      vi.stubGlobal('innerWidth', 1280)
      window.dispatchEvent(new Event('resize'))
      showMobileHeader.value = false
      await nextTick()
      await flushPromises()

      const desktopHeader = wrapper.get('[data-testid="page-header"]')
      expect(desktopHeader.classes()).toContain('qms-page-header--with-aside')
      expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
      expect(desktopHeader.find('.home-log-button').exists()).toBe(true)

      // 再次缩窄到移动端，PageHeader 恢复隐藏 actions 类并重新传送到 AppMobileHeader
      vi.stubGlobal('innerWidth', 375)
      window.dispatchEvent(new Event('resize'))
      showMobileHeader.value = true
      await nextTick()
      await flushPromises()

      expect(wrapper.get('[data-testid="page-header"]').classes()).not.toContain(
        'qms-page-header--with-aside',
      )
      expect(
        wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action'),
      ).toHaveLength(1)
    } finally {
      vi.unstubAllGlobals()
    }
  })
})
