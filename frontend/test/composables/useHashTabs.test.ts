// @vitest-environment happy-dom
import { defineComponent, ref, type MaybeRefOrGetter } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useHashTabs, type HashTabItem } from '@/composables/useHashTabs'

enableAutoUnmount(afterEach)

type DemoTab = 'first' | 'second' | 'third' | 'fourth'

const TABS: readonly HashTabItem<DemoTab>[] = [
  { value: 'first', label: '第一项' },
  { value: 'second', label: '第二项' },
  { value: 'third', label: '第三项' },
]

async function setupHashTabs(
  initialPath: string,
  extraOptions?: {
    tabs?: MaybeRefOrGetter<readonly HashTabItem<DemoTab>[]>
    defaultTab?: MaybeRefOrGetter<DemoTab>
    resolveHash?: (rawHash: string) => DemoTab | null
    onBeforeSelect?: (nextTab: DemoTab) => boolean | void
    skipVisit?: MaybeRefOrGetter<boolean>
  },
) {
  let api!: ReturnType<typeof useHashTabs<DemoTab>>

  const Host = defineComponent({
    setup() {
      api = useHashTabs<DemoTab>({
        tabs: extraOptions?.tabs ?? TABS,
        defaultTab: extraOptions?.defaultTab ?? 'first',
        resolveHash: extraOptions?.resolveHash,
        onBeforeSelect: extraOptions?.onBeforeSelect,
        skipVisit: extraOptions?.skipVisit,
      })
      return {}
    },
    template: '<div />',
  })

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/settings/demo', name: 'demo', component: Host }],
  })
  await router.push(initialPath)
  await router.isReady()

  const wrapper = mount(Host, {
    global: { plugins: [router] },
  })
  await flushPromises()

  return { router, wrapper, api }
}

describe('useHashTabs', () => {
  it('根据 route.hash 解析初始标签、未知 hash 回退默认标签并立即标记 visited', async () => {
    const { api } = await setupHashTabs('/settings/demo#unknown')

    expect(api.activeTab.value).toBe('first')
    expect(api.isVisited('first')).toBe(true)
    expect(api.isVisited('second')).toBe(false)
    expect(api.visited.has('first')).toBe(true)
  })

  it('selectTab 保留当前 query、返回 true 并通过 router.replace 更新 hash 与 visited', async () => {
    const { api, router } = await setupHashTabs('/settings/demo?safe_theme=1#second')

    expect(api.activeTab.value).toBe('second')
    expect(api.isVisited('second')).toBe(true)
    expect(api.isVisited('first')).toBe(false)

    expect(api.selectTab('first')).toBe(true)
    await flushPromises()

    expect(router.currentRoute.value.hash).toBe('#first')
    expect(router.currentRoute.value.query).toEqual({ safe_theme: '1' })
    expect(api.activeTab.value).toBe('first')
    expect(api.isVisited('first')).toBe(true)
    expect(api.isVisited('second')).toBe(true)
  })

  it('onBeforeSelect 返回 false 时中止切换、返回 false 且不修改 hash 或 visited', async () => {
    const onBeforeSelect = vi.fn((nextTab: DemoTab) => nextTab !== 'third')
    const { api, router } = await setupHashTabs('/settings/demo#first', { onBeforeSelect })

    expect(api.selectTab('third')).toBe(false)
    await flushPromises()

    expect(onBeforeSelect).toHaveBeenCalledWith('third')
    expect(router.currentRoute.value.hash).toBe('#first')
    expect(api.activeTab.value).toBe('first')
    expect(api.isVisited('third')).toBe(false)

    expect(api.selectTab('second')).toBe(true)
    await flushPromises()

    expect(router.currentRoute.value.hash).toBe('#second')
    expect(api.isVisited('second')).toBe(true)
  })

  it('支持 resolveHash 映射别名，且非法 tab 切换返回 false', async () => {
    const { api, router } = await setupHashTabs('/settings/demo#legacy', {
      resolveHash: (rawHash) => (rawHash === 'legacy' ? 'third' : null),
    })

    expect(api.activeTab.value).toBe('third')
    expect(api.isVisited('third')).toBe(true)

    expect(api.selectTab('non-existent' as DemoTab)).toBe(false)
    await flushPromises()
    expect(router.currentRoute.value.hash).toBe('#legacy')
  })

  it('skipVisit 为 true 时不提前标记 visited，解除后立即标记当前标签', async () => {
    const skipVisit = ref(true)
    const { api } = await setupHashTabs('/settings/demo#update', {
      skipVisit: () => skipVisit.value,
    })

    expect(api.activeTab.value).toBe('first')
    expect(api.isVisited('first')).toBe(false)

    skipVisit.value = false
    await flushPromises()

    expect(api.isVisited('first')).toBe(true)
  })

  it('响应 tabs 与 defaultTab 的动态变化', async () => {
    const dynamicTabs = ref<HashTabItem<DemoTab>[]>([...TABS])
    const defaultTab = ref<DemoTab>('first')
    const { api, router } = await setupHashTabs('/settings/demo#fourth', {
      tabs: () => dynamicTabs.value,
      defaultTab: () => defaultTab.value,
    })

    expect(api.activeTab.value).toBe('first')
    expect(api.selectTab('fourth')).toBe(false)

    dynamicTabs.value = [...TABS, { value: 'fourth', label: '第四项' }]
    await flushPromises()

    expect(api.activeTab.value).toBe('fourth')
    expect(api.isVisited('fourth')).toBe(true)

    await router.replace('/settings/demo#unknown')
    await flushPromises()
    defaultTab.value = 'second'
    await flushPromises()
    expect(api.activeTab.value).toBe('second')
  })
})
