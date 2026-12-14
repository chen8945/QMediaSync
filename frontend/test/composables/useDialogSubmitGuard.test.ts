import { ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'

describe('useDialogSubmitGuard', () => {
  it('提交中阻止 handleBeforeClose 与 cancelHandler，空闲时放行', () => {
    const submitting = ref(true)
    const { handleBeforeClose, createCancelHandler } = useDialogSubmitGuard(submitting)

    const done = vi.fn()
    const onClose = vi.fn()
    const cancel = createCancelHandler(onClose)

    handleBeforeClose(done)
    cancel()
    expect(done).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()

    submitting.value = false
    handleBeforeClose(done)
    cancel()
    expect(done).toHaveBeenCalledTimes(1)
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('支持 getter 作为提交态来源', () => {
    let busy = true
    const { handleBeforeClose } = useDialogSubmitGuard(() => busy)
    const done = vi.fn()

    handleBeforeClose(done)
    expect(done).not.toHaveBeenCalled()

    busy = false
    handleBeforeClose(done)
    expect(done).toHaveBeenCalledTimes(1)
  })
})
