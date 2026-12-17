import { defineComponent, h, reactive, ref, toValue } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { ElMessageBox } from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { describe, expect, it, vi } from 'vitest'
import {
  cloneSettingsValue,
  isSettingsValueEqual,
  useSettingsDirty,
} from '@/composables/useSettingsDirty'

describe('useSettingsDirty', () => {
  it('未拍快照时 isDirty 恒为 false，discard 返回 false', () => {
    const form = reactive({ host: 'localhost', port: 8080 })
    const { isDirty, hasSnapshot, discard } = useSettingsDirty(form)

    expect(hasSnapshot.value).toBe(false)
    expect(isDirty.value).toBe(false)

    form.port = 9090
    expect(isDirty.value).toBe(false)
    expect(discard()).toBe(false)
    expect(form.port).toBe(9090)
  })

  it('对 reactive 表单做深比较并在放弃更改时深拷贝写回', () => {
    const form = reactive<{
      name: string
      tags: string[]
      nested: { enabled: boolean; extra?: string }
      updatedAt: Date
    }>({
      name: 'default',
      tags: ['.mp4', '.mkv'],
      nested: { enabled: true },
      updatedAt: new Date('2026-01-01T00:00:00Z'),
    })
    const { isDirty, hasSnapshot, markSaved, discard, reset } = useSettingsDirty(form)

    markSaved()
    expect(hasSnapshot.value).toBe(true)
    expect(isDirty.value).toBe(false)

    form.tags.push('.avi')
    form.nested.enabled = false
    form.nested.extra = 'draft'
    expect(isDirty.value).toBe(true)

    // 改回与快照一致后自动恢复非脏
    form.tags.pop()
    form.nested.enabled = true
    delete form.nested.extra
    expect(isDirty.value).toBe(false)

    // 再次修改并放弃更改
    form.name = 'changed'
    form.tags.push('.ts')
    form.updatedAt = new Date('2026-06-01T00:00:00Z')
    expect(isDirty.value).toBe(true)

    expect(discard()).toBe(true)
    expect(isDirty.value).toBe(false)
    expect(form.name).toBe('default')
    expect(form.tags).toEqual(['.mp4', '.mkv'])
    expect(form.updatedAt.getTime()).toBe(new Date('2026-01-01T00:00:00Z').getTime())

    // 修改恢复后的数组不污染内部快照，再次放弃仍可恢复
    form.tags.push('.flv')
    expect(isDirty.value).toBe(true)
    expect(discard()).toBe(true)
    expect(form.tags).toEqual(['.mp4', '.mkv'])

    reset()
    expect(hasSnapshot.value).toBe(false)
    expect(isDirty.value).toBe(false)
  })

  it('支持 Ref 来源、显式 markSaved 基线与 normalize 归一化', () => {
    const draft = ref('  hello  ')
    const { isDirty, markSaved, discard } = useSettingsDirty(draft, {
      normalize: (value) => value.trim(),
    })

    markSaved('hello')
    expect(isDirty.value).toBe(false)

    draft.value = 'world'
    expect(isDirty.value).toBe(true)

    // 显式以已提交值标记保存（模拟提交在途时用户又改动）
    markSaved('submitted')
    expect(isDirty.value).toBe(true)

    expect(discard()).toBe(true)
    expect(toValue(draft)).toBe('submitted')
    expect(isDirty.value).toBe(false)
  })

  it('支持 getter 来源配合自定义 restore，缺少 restore 时抛错', () => {
    const url = ref('http://a:8080')
    const masked = ref(true)
    const dirty = useSettingsDirty(() => ({ url: url.value, masked: masked.value }), {
      restore(snapshot) {
        url.value = snapshot.url
        masked.value = snapshot.masked
      },
    })

    dirty.markSaved()
    url.value = 'http://b:8080'
    masked.value = false
    expect(dirty.isDirty.value).toBe(true)

    expect(dirty.discard()).toBe(true)
    expect(toValue(url)).toBe('http://a:8080')
    expect(toValue(masked)).toBe(true)
    expect(dirty.isDirty.value).toBe(false)

    const withoutRestore = useSettingsDirty(() => ({ url: url.value }))
    withoutRestore.markSaved()
    expect(() => withoutRestore.discard()).toThrow('restore')
  })

  it('cloneSettingsValue 与 isSettingsValueEqual 处理键顺序与 NaN', () => {
    expect(isSettingsValueEqual({ a: 1, b: NaN }, { b: NaN, a: 1 })).toBe(true)
    expect(isSettingsValueEqual({ a: 1 }, { a: 1, b: undefined })).toBe(false)
    const source = reactive({ list: [{ k: 1 }] })
    const cloned = cloneSettingsValue(source)
    cloned.list[0]!.k = 2
    expect(source.list[0]!.k).toBe(1)
  })

  it('在路由组件内仅脏态拦截离页与 beforeunload，同路径参数切换放行且卸载清理监听', async () => {
    const confirmSpy = vi.spyOn(ElMessageBox, 'confirm')
    const addSpy = vi.spyOn(window, 'addEventListener')
    const removeSpy = vi.spyOn(window, 'removeEventListener')
    const draft = ref('initial')

    const SettingsPage = defineComponent({
      setup() {
        const { markSaved } = useSettingsDirty(draft)
        markSaved()
        return () => h('div', draft.value)
      },
    })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/settings', component: SettingsPage },
        { path: '/other', component: { template: '<div>other</div>' } },
      ],
    })
    await router.push('/settings')
    await router.isReady()

    const wrapper = mount({ template: '<router-view />' }, { global: { plugins: [router] } })
    try {
      // 干净态不注册 beforeunload
      expect(addSpy.mock.calls.filter(([event]) => event === 'beforeunload')).toHaveLength(0)

      // 脏态挂载 beforeunload，且同路径 query/hash 切换不拦截
      draft.value = 'modified'
      await flushPromises()
      expect(addSpy.mock.calls.filter(([event]) => event === 'beforeunload')).toHaveLength(1)

      await router.replace('/settings?tab=1#sec')
      await flushPromises()
      expect(confirmSpy).not.toHaveBeenCalled()

      // 跨路径跳转时取消则停留原页，确认则放行
      confirmSpy.mockRejectedValueOnce('cancel')
      await router.push('/other')
      await flushPromises()
      expect(router.currentRoute.value.path).toBe('/settings')

      confirmSpy.mockResolvedValueOnce('confirm' as never)
      await router.push('/other')
      await flushPromises()
      expect(router.currentRoute.value.path).toBe('/other')
      expect(
        removeSpy.mock.calls.filter(([event]) => event === 'beforeunload').length,
      ).toBeGreaterThanOrEqual(1)
    } finally {
      wrapper.unmount()
      vi.restoreAllMocks()
    }
  })
})
