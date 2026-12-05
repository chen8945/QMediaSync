// @vitest-environment happy-dom
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import CopyTextButton from '@/components/common/CopyTextButton.vue'
import { copyText } from '@/utils/clipboard'
import { createDeferred } from '../../support/deferred'

vi.mock('@/utils/clipboard', () => ({
  copyText: vi.fn(),
}))

const ElButtonStub = defineComponent({
  name: 'ElButton',
  props: {
    type: { type: String, default: '' },
    disabled: { type: Boolean, default: false },
    ariaLabel: { type: String, default: '' },
  },
  emits: ['click'],
  template: `
    <button
      type="button"
      :disabled="disabled"
      :data-type="type"
      :aria-label="ariaLabel"
      @click="$emit('click', $event)"
    >
      <slot />
    </button>
  `,
})

const mountCopyButton = (props: Record<string, unknown>) =>
  mount(CopyTextButton, {
    props: props as { text: string },
    global: {
      stubs: {
        ElButton: ElButtonStub,
      },
    },
  })

describe('CopyTextButton', () => {
  beforeEach(() => {
    vi.mocked(copyText).mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('复制成功后切换为已复制状态并在 1500ms 后自动复原', async () => {
    vi.useFakeTimers()
    vi.mocked(copyText).mockResolvedValue(true)
    const successSpy = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))

    const wrapper = mountCopyButton({ text: '0 2 * * *' })
    const button = wrapper.get('button')
    expect(button.text()).toBe('复制')
    expect(button.attributes('title')).toBe('复制')
    expect(button.attributes('aria-label')).toBe('复制')
    expect(button.attributes('data-type')).toBe('primary')

    await button.trigger('click')
    await flushPromises()

    expect(copyText).toHaveBeenCalledExactlyOnceWith('0 2 * * *')
    expect(successSpy).toHaveBeenCalledExactlyOnceWith('已复制到剪贴板')
    expect(wrapper.emitted('copied')).toEqual([['0 2 * * *']])
    expect(button.text()).toBe('已复制')
    expect(button.attributes('aria-label')).toBe('已复制')
    expect(button.attributes('data-type')).toBe('success')

    await vi.advanceTimersByTimeAsync(1499)
    expect(button.text()).toBe('已复制')

    await vi.advanceTimersByTimeAsync(1)
    expect(button.text()).toBe('复制')
    expect(button.attributes('aria-label')).toBe('复制')
    expect(button.attributes('data-type')).toBe('primary')

    wrapper.unmount()
  })

  it('复原倒计时内卸载组件会清理定时器', async () => {
    vi.useFakeTimers()
    vi.mocked(copyText).mockResolvedValue(true)
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))

    const wrapper = mountCopyButton({ text: 'token-123' })
    await wrapper.get('button').trigger('click')
    await flushPromises()

    expect(vi.getTimerCount()).toBe(1)

    wrapper.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('异步复制返回前组件已卸载时，不创建定时器也不弹消息或派发事件', async () => {
    vi.useFakeTimers()
    const deferred = createDeferred<boolean>()
    vi.mocked(copyText).mockReturnValue(deferred.promise)
    const successSpy = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const errorSpy = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const onCopied = vi.fn()
    const onFailed = vi.fn()

    const wrapper = mountCopyButton({
      text: 'secret-key',
      onCopied,
      onFailed,
    })

    await wrapper.get('button').trigger('click')
    wrapper.unmount()

    deferred.resolve(true)
    await flushPromises()

    expect(vi.getTimerCount()).toBe(0)
    expect(successSpy).not.toHaveBeenCalled()
    expect(errorSpy).not.toHaveBeenCalled()
    expect(onCopied).not.toHaveBeenCalled()
    expect(onFailed).not.toHaveBeenCalled()
  })

  it('复制失败时提示错误、触发 failed 且不进入已复制状态', async () => {
    vi.mocked(copyText).mockResolvedValue(false)
    const errorSpy = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const successSpy = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))

    const wrapper = mountCopyButton({ text: 'fail-text' })
    const button = wrapper.get('button')

    await button.trigger('click')
    await flushPromises()

    expect(errorSpy).toHaveBeenCalledExactlyOnceWith('复制失败，请手动复制')
    expect(successSpy).not.toHaveBeenCalled()
    expect(wrapper.emitted('failed')).toHaveLength(1)
    expect(wrapper.emitted('copied')).toBeUndefined()
    expect(button.text()).toBe('复制')

    wrapper.unmount()
  })

  it('空文本或 disabled 为 true 时禁用按钮且不调用 copyText', async () => {
    const emptyWrapper = mountCopyButton({ text: '' })
    expect(emptyWrapper.get('button').attributes('disabled')).toBeDefined()
    await emptyWrapper.get('button').trigger('click')
    expect(copyText).not.toHaveBeenCalled()
    emptyWrapper.unmount()

    const disabledWrapper = mountCopyButton({ text: 'non-empty', disabled: true })
    expect(disabledWrapper.get('button').attributes('disabled')).toBeDefined()
    await disabledWrapper.get('button').trigger('click')
    expect(copyText).not.toHaveBeenCalled()
    disabledWrapper.unmount()
  })

  it('iconOnly 模式不渲染文字并挂载静音图标样式类，复制成功后切为已复制态', async () => {
    vi.mocked(copyText).mockResolvedValue(true)
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))

    const wrapper = mountCopyButton({
      text: '/media/movies',
      iconOnly: true,
      ariaLabel: '复制路径',
    })
    const button = wrapper.get('button')
    expect(button.text()).toBe('')
    expect(button.classes()).toContain('is-icon-only')
    expect(button.classes()).not.toContain('is-copied')
    expect(button.attributes('title')).toBe('复制路径')
    expect(button.attributes('aria-label')).toBe('复制路径')

    await button.trigger('click')
    await flushPromises()

    expect(button.classes()).toContain('is-copied')
    expect(button.attributes('data-type')).toBe('success')
    wrapper.unmount()
  })
})
