import { flushPromises, type VueWrapper } from '@vue/test-utils'
import { ElButton, ElTableColumn } from 'element-plus'
import { expect, vi } from 'vitest'

export async function clickButton(wrapper: VueWrapper, label: string) {
  const button = wrapper
    .findAll('button')
    .find((item) => item.text().trim() === label || item.attributes('aria-label') === label)
  expect(button, label).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}

export const dialogSubmit = (dialog: VueWrapper) =>
  dialog
    .findAllComponents(ElButton)
    .find((button) =>
      button.element.matches('.el-dialog__footer button.el-button--primary, button[type="submit"]'),
    )!

export async function submitDialog(dialog: VueWrapper) {
  await dialogSubmit(dialog).trigger('click')
  await flushPromises()
}

export async function confirmPopover(action: string, label: string) {
  const popover = document.body.querySelector(`.qms-inline-confirm[aria-label*="${action}"]`)
  expect(popover, action).toBeTruthy()
  const confirm = Array.from(popover!.querySelectorAll('button')).find(
    (button) => button.textContent?.trim() === label,
  )
  expect(confirm, label).toBeDefined()
  confirm!.click()
  await flushPromises()
}

export async function checkActionColumn(mountPage: () => VueWrapper | Promise<VueWrapper>) {
  try {
    for (const [width, fixed] of [
      [1280, 'right'],
      [320, false],
    ] as const) {
      vi.stubGlobal('innerWidth', width)
      const wrapper = await mountPage()
      await flushPromises()
      const column = wrapper
        .findAllComponents(ElTableColumn)
        .map((item) => item.props() as { label?: string; fixed?: boolean | string })
        .find((props) => props.label === '操作')
      expect(column?.fixed).toBe(fixed)
    }
  } finally {
    vi.unstubAllGlobals()
  }
}
