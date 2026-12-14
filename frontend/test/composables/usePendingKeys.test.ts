import { ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { usePendingKeys } from '@/composables/usePendingKeys'
import { createDeferred } from '../support/deferred'

describe('usePendingKeys', () => {
  it('阻止同一 key 的并发重复执行，并在结束后清理状态', async () => {
    const pending = usePendingKeys<number>()
    const first = createDeferred<string>()
    const firstFn = vi.fn(() => first.promise)
    const duplicateFn = vi.fn(async () => 'duplicate')

    expect(pending.hasAnyPending.value).toBe(false)
    expect(pending.isPending(1)).toBe(false)

    const p1 = pending.run(1, firstFn)
    expect(pending.isPending(1)).toBe(true)
    expect(pending.hasAnyPending.value).toBe(true)
    expect(pending.pendingKeys.value.has(1)).toBe(true)

    const p2 = pending.run(1, duplicateFn)
    expect(await p2).toBeUndefined()
    expect(duplicateFn).not.toHaveBeenCalled()

    first.resolve('ok')
    expect(await p1).toBe('ok')
    expect(pending.isPending(1)).toBe(false)
    expect(pending.hasAnyPending.value).toBe(false)
  })

  it('任务抛出异常时仍在 finally 清理 pending 状态并透传错误', async () => {
    const pending = usePendingKeys<string>()

    await expect(
      pending.run('a', async () => {
        expect(pending.isPending('a')).toBe(true)
        throw new Error('boom')
      }),
    ).rejects.toThrow('boom')

    expect(pending.isPending('a')).toBe(false)
    expect(pending.hasAnyPending.value).toBe(false)
  })

  it('允许不同 key 并发执行，并支持跨分组 isAnyPending 检测', async () => {
    const toggling = usePendingKeys<number>()
    const deleting = usePendingKeys<number>()
    const externalSet = ref<ReadonlySet<number>>(new Set([99]))

    const d1 = createDeferred<void>()
    const d2 = createDeferred<void>()

    const p1 = toggling.run(1, () => d1.promise)
    const p2 = deleting.run(2, () => d2.promise)

    expect(toggling.isAnyPending(1, deleting)).toBe(true)
    expect(toggling.isAnyPending(2, deleting)).toBe(true)
    expect(toggling.isAnyPending(3, deleting)).toBe(false)
    expect(toggling.isAnyPending(99, deleting, externalSet)).toBe(true)
    expect(toggling.hasAnyPending.value).toBe(true)

    d1.resolve()
    await p1
    expect(toggling.isPending(1)).toBe(false)
    expect(toggling.hasAnyPending.value).toBe(false)
    expect(toggling.isAnyPending(2, deleting)).toBe(true)

    d2.resolve()
    await p2
    expect(toggling.isAnyPending(2, deleting)).toBe(false)
  })
})
