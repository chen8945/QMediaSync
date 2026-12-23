// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { defineComponent, h, ref } from 'vue'
import { createMemoryHistory, createRouter, type RouteRecordRaw } from 'vue-router'
import { afterEach, describe, expect, it } from 'vitest'

import {
  resetRuntimeLogDialogForTests,
  restoreRuntimeLogReturnFocus,
  runtimeLogDialogOpen,
} from '@/composables/useRuntimeLogDialog'
import QuickJumpPalette from '@/components/shell/QuickJumpPalette.vue'
import { isEditableTarget, useQuickJumpShortcut } from '@/composables/useQuickJumpShortcut'
import appRouter from '@/router'
import {
  buildQuickJumpCandidates,
  buildQuickJumpSettingCandidates,
  filterQuickJumpCandidates,
  splitHighlightSegments,
} from '@/utils/quickJump'
import { QUICK_JUMP_SETTINGS } from '@/utils/quickJumpSettings'

enableAutoUnmount(afterEach)

const createPaletteRouter = async (initialPath = '/') => {
  const routes: RouteRecordRaw[] = appRouter.getRoutes().map((record) =>
    record.redirect
      ? {
          path: record.path,
          name: record.name,
          redirect: record.redirect,
          meta: record.meta,
        }
      : {
          path: record.path,
          name: record.name,
          meta: record.meta,
          component: { template: '<div />' },
        },
  )
  const router = createRouter({
    history: createMemoryHistory(),
    routes,
  })
  await router.push(initialPath)
  await router.isReady()
  return router
}

describe('QuickJumpPalette 与 Ctrl+K / Cmd+K 快速跳转', () => {
  afterEach(() => {
    document.body.innerHTML = ''
  })

  it('基于 meta.showInMenu 生成候选并支持按中文标题、父级分组与路径模糊匹配', () => {
    const candidates = buildQuickJumpCandidates(appRouter.getRoutes())
    expect(candidates.length).toBeGreaterThan(10)

    // 纯 redirect 一级分组容器不重复作为跳转项，子菜单携带父级分组标题
    expect(candidates.some((item) => item.path === '/sync')).toBe(false)
    expect(candidates.some((item) => item.path === '/login')).toBe(false)

    const syncRecords = candidates.find((item) => item.path === '/sync-records')
    expect(syncRecords).toMatchObject({
      title: '同步记录',
      parentTitle: 'STRM 同步',
      path: '/sync-records',
    })

    // 按标题匹配
    expect(filterQuickJumpCandidates(candidates, '同步记录')[0]?.path).toBe('/sync-records')
    // 按父级分组匹配
    const scrapeGroup = filterQuickJumpCandidates(candidates, '刮削整理')
    expect(scrapeGroup.some((item) => item.path === '/scrape-paths')).toBe(true)
    expect(scrapeGroup.some((item) => item.path === '/scrape-records')).toBe(true)
    // 按路径大小写不敏感匹配
    expect(filterQuickJumpCandidates(candidates, '/UPLOAD-QUEUE')[0]?.path).toBe('/upload-queue')
    // 顺序子序列模糊匹配
    expect(
      filterQuickJumpCandidates(candidates, '备记').some(
        (item) => item.path === '/database/backup/records',
      ),
    ).toBe(true)
  })

  it('Ctrl+K / Cmd+K 仅在启用且焦点不在可编辑控件时触发', async () => {
    const enabled = ref(true)
    let triggers = 0

    const Host = defineComponent({
      setup() {
        useQuickJumpShortcut({
          enabled,
          onTrigger: () => {
            triggers += 1
          },
        })
        return () =>
          h('div', [
            h('button', { id: 'plain-btn', type: 'button' }, '普通按钮'),
            h('input', { id: 'text-input', type: 'text' }),
            h('textarea', { id: 'text-area' }),
            h('select', { id: 'select-box' }),
            h('div', { id: 'rich-editor', contenteditable: 'true' }),
          ])
      },
    })

    const wrapper = mount(Host, { attachTo: document.body })

    // 普通按钮上支持 Ctrl+K 与 Cmd+K
    const btn = wrapper.get('#plain-btn').element
    btn.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }))
    btn.dispatchEvent(new KeyboardEvent('keydown', { key: 'K', metaKey: true, bubbles: true }))
    expect(triggers).toBe(2)

    // 长按 repeat 与输入法合成态 isComposing 必须忽略
    btn.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, repeat: true, bubbles: true }),
    )
    btn.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, isComposing: true, bubbles: true }),
    )
    expect(triggers).toBe(2)

    // 输入控件与 contenteditable 内必须忽略
    for (const selector of ['#text-input', '#text-area', '#select-box', '#rich-editor']) {
      const el = wrapper.get(selector).element
      expect(isEditableTarget(el)).toBe(true)
      el.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }))
    }
    expect(triggers).toBe(2)

    // 禁用态（未登录或隔离路由）不触发
    enabled.value = false
    btn.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }))
    expect(triggers).toBe(2)

    wrapper.unmount()
  })

  it('打开聚焦搜索框，支持 ArrowDown/ArrowUp 循环、Enter 跳转，以及 Escape/遮罩点击关闭并恢复原焦点', async () => {
    setActivePinia(createPinia())
    const router = await createPaletteRouter('/')

    const triggerButton = document.createElement('button')
    triggerButton.type = 'button'
    triggerButton.textContent = '触发前焦点按钮'
    document.body.appendChild(triggerButton)
    triggerButton.focus()
    expect(document.activeElement).toBe(triggerButton)

    let closeCalls = 0
    const wrapper = mount(QuickJumpPalette, {
      attachTo: document.body,
      props: {
        open: false,
        onClose: () => {
          closeCalls += 1
          void wrapper.setProps({ open: false })
        },
      },
      global: { plugins: [router] },
    })

    // 打开面板：自动聚焦搜索框
    await wrapper.setProps({ open: true })
    await flushPromises()

    const searchInput = document.body.querySelector<HTMLInputElement>('.qms-quick-jump-input')
    expect(searchInput).not.toBeNull()
    expect(document.activeElement).toBe(searchInput)

    // 按 Escape 关闭并恢复原焦点
    searchInput!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(closeCalls).toBe(1)
    expect(wrapper.props('open')).toBe(false)
    expect(document.activeElement).toBe(triggerButton)

    // 焦点位于搜索输入框内时，再按 Ctrl+K 关闭面板并恢复原焦点；Tab 焦点限制在弹窗内
    await wrapper.setProps({ open: true })
    await flushPromises()
    const focusedInput = document.body.querySelector<HTMLInputElement>('.qms-quick-jump-input')!
    focusedInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true }))
    expect(document.activeElement).toBe(focusedInput)

    focusedInput.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }),
    )
    await flushPromises()
    expect(closeCalls).toBe(2)
    expect(wrapper.props('open')).toBe(false)
    expect(document.activeElement).toBe(triggerButton)

    // 焦点移出输入框后按全局 Escape 仍可关闭并恢复原焦点
    await wrapper.setProps({ open: true })
    await flushPromises()
    const emptyFooter = document.body.querySelector<HTMLElement>('.qms-quick-jump-footer')!
    emptyFooter.focus()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(closeCalls).toBe(3)
    expect(wrapper.props('open')).toBe(false)
    expect(document.activeElement).toBe(triggerButton)

    // 重新打开并通过遮罩点击关闭也恢复焦点
    await wrapper.setProps({ open: true })
    await flushPromises()
    const backdrop = document.body.querySelector<HTMLElement>('.qms-quick-jump-backdrop')!
    backdrop.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    await flushPromises()
    expect(closeCalls).toBe(4)
    expect(wrapper.props('open')).toBe(false)
    expect(document.activeElement).toBe(triggerButton)

    // 再次打开，过滤后用 ArrowDown / ArrowUp 循环切换并 Enter 跳转
    await wrapper.setProps({ open: true })
    await flushPromises()
    const activeInput = document.body.querySelector<HTMLInputElement>('.qms-quick-jump-input')!
    activeInput.value = '队列'
    activeInput.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    const getItems = () =>
      Array.from(document.body.querySelectorAll<HTMLLIElement>('.qms-quick-jump-item'))
    expect(getItems().length).toBe(2)
    expect(getItems()[0]!.classList.contains('is-active')).toBe(true)

    // ArrowUp 从首项循环到末项（下载队列）
    activeInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', bubbles: true }))
    await flushPromises()
    expect(getItems()[1]!.classList.contains('is-active')).toBe(true)

    // ArrowDown 从末项循环回首项（上传队列），再 ArrowDown 选中末项（下载队列）
    activeInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    await flushPromises()
    expect(getItems()[0]!.classList.contains('is-active')).toBe(true)

    activeInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    await flushPromises()
    expect(getItems()[1]!.classList.contains('is-active')).toBe(true)

    // Enter 跳转并关闭面板
    activeInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(closeCalls).toBe(5)
    expect(wrapper.props('open')).toBe(false)
    expect(router.currentRoute.value.path).toBe('/download-queue')

    wrapper.unmount()
  })

  it('不展示原始路由路径、仅在激活项显示回车提示，并支持搜索设置项跳转到目标标签页与 setting 参数', async () => {
    setActivePinia(createPinia())
    const router = await createPaletteRouter('/')

    const wrapper = mount(QuickJumpPalette, {
      attachTo: document.body,
      props: {
        open: true,
        onClose: () => {
          void wrapper.setProps({ open: false })
        },
      },
      global: { plugins: [router] },
    })
    await flushPromises()

    // 列表项中不再展示 /settings/... 等路径文本，且 ↵ 仅出现在当前激活项上
    const initialItems = Array.from(
      document.body.querySelectorAll<HTMLLIElement>('.qms-quick-jump-item'),
    )
    expect(initialItems.length).toBeGreaterThan(5)
    expect(document.body.querySelector('.qms-quick-jump-item__path')).toBeNull()
    expect(initialItems.every((el) => !el.textContent?.includes('/settings/'))).toBe(true)
    expect(document.body.querySelectorAll('.qms-quick-jump-item__enter')).toHaveLength(1)
    expect(initialItems[0]!.querySelector('.qms-quick-jump-item__enter')).not.toBeNull()

    // 搜索设置项关键词：展示匹配高亮 <mark> 与设置项分组，并跳转携带 hash 与 query.setting
    const input = document.body.querySelector<HTMLInputElement>('.qms-quick-jump-input')!
    input.value = '出站代理'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    const matchedItems = Array.from(
      document.body.querySelectorAll<HTMLLIElement>('.qms-quick-jump-item'),
    )
    expect(matchedItems.length).toBeGreaterThanOrEqual(1)
    expect(matchedItems[0]!.dataset.kind).toBe('setting')
    expect(matchedItems[0]!.querySelector('mark.qms-quick-jump-mark')?.textContent).toBe('出站代理')
    expect(matchedItems[0]!.textContent).toContain('系统运维 · 网络代理')
    expect(matchedItems[0]!.textContent).not.toContain('/settings/operations')

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()

    expect(router.currentRoute.value.path).toBe('/settings/operations')
    expect(router.currentRoute.value.hash).toBe('#network')
    expect(router.currentRoute.value.query.setting).toBe('出站代理地址')

    // 无特定 SettingRow 的标签页入口（如登录设备管理）仅跳路由与 hash，不附加空的 setting query
    await wrapper.setProps({ open: true })
    await flushPromises()
    const nextInput = document.body.querySelector<HTMLInputElement>('.qms-quick-jump-input')!
    nextInput.value = '登录设备管理'
    nextInput.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    nextInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/settings/account-security')
    expect(router.currentRoute.value.hash).toBe('#sessions')
    expect(router.currentRoute.value.query.setting).toBeUndefined()

    // 搜索「运行日志」并按回车直接唤起全局日志弹窗，同时交接原触发焦点
    resetRuntimeLogDialogForTests()
    const opener = document.createElement('button')
    opener.textContent = '触发源'
    document.body.appendChild(opener)
    opener.focus()
    try {
      await wrapper.setProps({ open: true })
      await flushPromises()
      const logInput = document.body.querySelector<HTMLInputElement>('.qms-quick-jump-input')!
      logInput.value = '运行日志'
      logInput.dispatchEvent(new Event('input', { bubbles: true }))
      await flushPromises()
      logInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
      await flushPromises()

      expect(runtimeLogDialogOpen.value).toBe(true)
      restoreRuntimeLogReturnFocus()
      expect(document.activeElement).toBe(opener)
    } finally {
      resetRuntimeLogDialogForTests()
      opener.remove()
    }

    wrapper.unmount()
  })

  it('设置项索引 id 唯一、均对应有效路由，且高亮切分不丢失原文', () => {
    const ids = new Set<string>()
    const routePaths = new Set(appRouter.getRoutes().map((r) => r.path))
    expect(QUICK_JUMP_SETTINGS.length).toBeGreaterThanOrEqual(45)

    for (const item of QUICK_JUMP_SETTINGS) {
      expect(ids.has(item.id)).toBe(false)
      ids.add(item.id)
      expect(routePaths.has(item.routePath)).toBe(true)
    }

    const settingCandidates = buildQuickJumpSettingCandidates(QUICK_JUMP_SETTINGS)
    const passwordMatches = filterQuickJumpCandidates(settingCandidates, '修改密码')
    expect(passwordMatches[0]?.id).toBe('setting:security-password')

    const segments = splitHighlightSegments('STRM 直连地址', 'strm')
    expect(segments.map((s) => s.text).join('')).toBe('STRM 直连地址')
    expect(segments[0]).toEqual({ text: 'STRM', matched: true })
  })
})
