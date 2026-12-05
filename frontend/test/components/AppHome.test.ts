// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { defineComponent, h, onMounted } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'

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
})
