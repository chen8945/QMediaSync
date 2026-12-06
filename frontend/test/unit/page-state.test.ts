import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import { describe, it } from 'vitest'

import { useAuthStore } from '../../src/stores/auth'
import { clearPageStateStorage, usePageStateStore } from '../../src/stores/pageState'

const storageKey = 'qmediasync-page-state'
const memory = new Map<string, string>()

function installSessionStorage(storage: Storage | object) {
  Object.defineProperty(globalThis, 'sessionStorage', {
    configurable: true,
    value: storage,
  })
}

function installThrowingSessionStorageGetter() {
  Object.defineProperty(globalThis, 'sessionStorage', {
    configurable: true,
    get() {
      throw new DOMException('storage disabled', 'SecurityError')
    },
  })
}

function installMemorySessionStorage() {
  memory.clear()
  installSessionStorage({
    getItem: (key: string) => memory.get(key) ?? null,
    setItem: (key: string, value: string) => memory.set(key, value),
    removeItem: (key: string) => memory.delete(key),
  })
}

function createStore() {
  setActivePinia(createPinia())
  return usePageStateStore()
}

function assertEmptyMap(value: Record<string, unknown>) {
  assert.deepEqual(Object.keys(value), [])
}

async function main() {
  installMemorySessionStorage()

  const store = createStore()
  const state = store.getPageState('download-queue', {
    currentPage: 2,
    pageSize: 20,
    filters: { status: -1 },
  })

  assert.equal(state.currentPage, 2)
  assert.equal(state.pageSize, 20)

  store.setPagination('download-queue', 3, 50)
  store.setFilter('download-queue', 'status', 1)
  store.setExpandedRowKeys('download-queue', ['1', '2', '3'])
  store.pruneExpandedRowKeys('download-queue', ['2', '3', '4'])
  store.setScrollTop('download-queue', 120)

  const updated = store.getPageState('download-queue')
  assert.equal(updated.currentPage, 3)
  assert.equal(updated.pageSize, 50)
  assert.equal(updated.filters.status, 1)
  assert.deepEqual(updated.expandedRowKeys, ['2', '3'])
  assert.equal(updated.scrollTop, 120)

  installThrowingSessionStorageGetter()
  assert.doesNotThrow(() => {
    const storageBlockedStore = createStore()
    const fallback = storageBlockedStore.getPageState('storage-blocked')
    assert.equal(fallback.currentPage, 1)
    assert.equal(fallback.pageSize, 20)
    assertEmptyMap(fallback.filters)
    assert.deepEqual(fallback.expandedRowKeys, [])
    assert.equal(fallback.scrollTop, 0)
  })

  installSessionStorage({
    getItem: () => null,
    setItem: () => {
      throw new DOMException('quota exceeded', 'QuotaExceededError')
    },
    removeItem: () => undefined,
  })
  const writeBlockedStore = createStore()
  writeBlockedStore.setPagination('write-blocked', 4, 100)
  writeBlockedStore.setFilter('write-blocked', 'keyword', 'movie')
  writeBlockedStore.setScrollTop('write-blocked', 240)
  await nextTick()

  const writeBlocked = writeBlockedStore.getPageState('write-blocked')
  assert.equal(writeBlocked.currentPage, 4)
  assert.equal(writeBlocked.pageSize, 100)
  assert.equal(writeBlocked.filters.keyword, 'movie')
  assert.equal(writeBlocked.scrollTop, 240)

  installMemorySessionStorage()
  memory.set(storageKey, JSON.stringify({ broken: null, legacy: { currentPage: 2 } }))
  const invalidStoredStore = createStore()

  const broken = invalidStoredStore.getPageState('broken')
  assert.equal(broken.currentPage, 1)
  assertEmptyMap(broken.filters)
  assert.equal(broken.scrollTop, 0)

  const legacy = invalidStoredStore.getPageState('legacy')
  assert.equal(legacy.currentPage, 2)
  assert.equal(legacy.pageSize, 20)
  assertEmptyMap(legacy.filters)
  assert.deepEqual(legacy.expandedRowKeys, [])
  assert.equal(legacy.scrollTop, 0)

  installMemorySessionStorage()
  const specialKeyStore = createStore()
  const toStringState = specialKeyStore.getPageState('toString', {
    currentPage: 6,
    filters: { status: 2 },
  })
  assert.equal(typeof toStringState, 'object')
  assert.equal(toStringState.currentPage, 6)
  assert.equal(toStringState.filters.status, 2)
  assert.doesNotThrow(() => specialKeyStore.setFilter('toString', 'keyword', 'movie'))
  assert.equal(specialKeyStore.getPageState('toString').filters.keyword, 'movie')

  installMemorySessionStorage()
  memory.set(
    storageKey,
    '{"__proto__":{"currentPage":7,"pageSize":30,"filters":{"status":3},"expandedRowKeys":["10"],"scrollTop":360}}',
  )
  const protoPageStore = createStore()
  assert.equal('states' in protoPageStore, false)
  assert.equal(({} as Record<string, unknown>).currentPage, undefined)
  const protoPageState = protoPageStore.getPageState('__proto__')
  assert.equal(protoPageState.currentPage, 7)
  assert.equal(protoPageState.pageSize, 30)
  assert.equal(protoPageState.filters.status, 3)
  assert.deepEqual(protoPageState.expandedRowKeys, ['10'])
  assert.equal(protoPageState.scrollTop, 360)
  const unrelatedPageState = protoPageStore.getPageState('unrelated-page')
  assert.equal(unrelatedPageState.currentPage, 1)
  assert.equal(unrelatedPageState.pageSize, 20)

  installMemorySessionStorage()
  memory.set(
    storageKey,
    '{"filters":{"filters":{"__proto__":"proto-filter","toString":"text-filter"}}}',
  )
  const specialFilterStore = createStore()
  const specialFilterState = specialFilterStore.getPageState('filters')
  assert.equal(Object.getPrototypeOf(specialFilterState.filters), null)
  assert.equal(Object.prototype.hasOwnProperty.call(specialFilterState.filters, '__proto__'), true)
  assert.equal(specialFilterState.filters.__proto__, 'proto-filter')
  assert.equal(specialFilterState.filters.toString, 'text-filter')
  assert.doesNotThrow(() => specialFilterStore.setFilter('filters', '__proto__', 'updated-proto'))
  assert.doesNotThrow(() => specialFilterStore.setFilter('filters', 'toString', 'updated-text'))
  assert.equal(specialFilterStore.getPageState('filters').filters.__proto__, 'updated-proto')
  assert.equal(specialFilterStore.getPageState('filters').filters.toString, 'updated-text')
}

function installMemoryStorage(
  name: 'localStorage' | 'sessionStorage',
  backing: Map<string, string>,
) {
  backing.clear()
  Object.defineProperty(globalThis, name, {
    configurable: true,
    value: {
      getItem: (key: string) => backing.get(key) ?? null,
      setItem: (key: string, value: string) => backing.set(key, value),
      removeItem: (key: string) => backing.delete(key),
    },
  })
}

describe('usePageStateStore', () => {
  it('在存储不可用、损坏数据和特殊键名下保持页面状态可用', async () => {
    await main()
  })

  it('持久化并恢复文件管理上下文，同时安全忽略损坏的上下文数据', async () => {
    installMemorySessionStorage()

    const store = createStore()
    store.setFileManagerContext('file-manager', {
      selectedAccountId: 2,
      pathItems: [
        { id: 'dir-movies', name: 'Movies', path: 'Movies', is_directory: true },
        { id: 'dir-scifi', name: 'Sci-Fi', path: 'Movies/Sci-Fi', is_directory: true },
      ],
    })
    await nextTick()

    const restoredStore = createStore()
    const restored = restoredStore.getPageState('file-manager')
    assert.deepEqual(restored.fileManager, {
      selectedAccountId: 2,
      pathItems: [
        { id: 'dir-movies', name: 'Movies', path: 'Movies', is_directory: true },
        { id: 'dir-scifi', name: 'Sci-Fi', path: 'Movies/Sci-Fi', is_directory: true },
      ],
    })

    installMemorySessionStorage()
    memory.set(
      storageKey,
      JSON.stringify({
        'file-manager': {
          fileManager: {
            selectedAccountId: -5,
            pathItems: [null, { id: 42 }, { id: 7, name: 'Valid' }, 'bad'],
          },
        },
        brokenContext: {
          fileManager: 'not-an-object',
        },
      }),
    )

    const sanitizedStore = createStore()
    assert.deepEqual(sanitizedStore.getPageState('file-manager').fileManager, {
      selectedAccountId: null,
      pathItems: [{ id: '7', name: 'Valid', path: 'Valid', is_directory: true }],
    })
    assert.equal(sanitizedStore.getPageState('brokenContext').fileManager, undefined)
  })

  it('仅在状态序列化结果变化时写入 sessionStorage，清空后不再回写空对象', async () => {
    memory.clear()
    let setItemCalls = 0
    let removeItemCalls = 0
    installSessionStorage({
      getItem: (key: string) => memory.get(key) ?? null,
      setItem: (key: string, value: string) => {
        setItemCalls += 1
        memory.set(key, value)
      },
      removeItem: (key: string) => {
        removeItemCalls += 1
        memory.delete(key)
      },
    })

    const store = createStore()
    store.setPagination('file-manager', 2, 50)
    store.setExpandedRowKeys('file-manager', ['row-1', 'row-2'])
    store.setScrollTop('file-manager', 120)
    store.setFileManagerContext('file-manager', {
      selectedAccountId: 1,
      pathItems: [{ id: 'dir-1', name: 'Media', path: 'Media', is_directory: true }],
    })
    await nextTick()
    assert.equal(setItemCalls, 1)

    // 重复写入相同状态不应触发额外 sessionStorage.setItem
    store.setPagination('file-manager', 2, 50)
    store.setExpandedRowKeys('file-manager', ['row-1', 'row-2', 'row-1'])
    store.setScrollTop('file-manager', 120)
    store.setFileManagerContext('file-manager', {
      selectedAccountId: 1,
      pathItems: [{ id: 'dir-1', name: 'Media', path: 'Media', is_directory: true }],
    })
    await nextTick()
    assert.equal(setItemCalls, 1)

    store.setScrollTop('file-manager', 240)
    await nextTick()
    assert.equal(setItemCalls, 2)

    store.clearAllStates()
    assert.equal(memory.has(storageKey), false)
    await nextTick()
    assert.equal(setItemCalls, 2)
    assert.equal(removeItemCalls, 1)
    assert.equal(memory.has(storageKey), false)

    const clearedFileManagerState = store.getPageState('file-manager')
    assert.equal(clearedFileManagerState.currentPage, 1)
    assert.equal(clearedFileManagerState.pageSize, 20)
    assert.deepEqual(clearedFileManagerState.expandedRowKeys, [])
    assert.equal(clearedFileManagerState.scrollTop, 0)
    assert.equal(clearedFileManagerState.fileManager, undefined)
  })

  it('clearAuth 同步清空页面状态内存与 sessionStorage，存储异常时保持静默降级', async () => {
    installMemoryStorage('localStorage', new Map<string, string>())
    installMemorySessionStorage()

    const pinia = createPinia()
    setActivePinia(pinia)
    const pageStateStore = usePageStateStore()
    const authStore = useAuthStore()

    pageStateStore.setPagination('download-queue', 4, 50)
    pageStateStore.setFileManagerContext('file-manager', {
      selectedAccountId: 3,
      pathItems: [{ id: 'dir-private', name: 'Private', path: 'Private', is_directory: true }],
    })
    await nextTick()
    assert.equal(memory.has(storageKey), true)

    authStore.clearAuth()
    assert.equal(memory.has(storageKey), false)
    await nextTick()
    assert.equal(memory.has(storageKey), false)

    const resetQueueState = pageStateStore.getPageState('download-queue')
    assert.equal(resetQueueState.currentPage, 1)
    assert.equal(resetQueueState.pageSize, 20)
    const resetFileManagerState = pageStateStore.getPageState('file-manager')
    assert.equal(resetFileManagerState.fileManager, undefined)

    installThrowingSessionStorageGetter()
    assert.doesNotThrow(() => {
      clearPageStateStorage()
    })
  })

  it('peekPageState 只读返回已有状态，不存在时返回 undefined 且不写入 sessionStorage', async () => {
    installMemorySessionStorage()

    const store = createStore()
    assert.equal(store.peekPageState('sync-records'), undefined)
    await nextTick()
    assert.equal(memory.has(storageKey), false)

    store.getPageState('sync-records', { currentPage: 2 })
    assert.equal(store.peekPageState('sync-records')?.currentPage, 2)
    await nextTick()
    assert.equal(memory.has(storageKey), true)

    store.clearAllStates()
    assert.equal(store.peekPageState('sync-records'), undefined)
    await nextTick()
    assert.equal(memory.has(storageKey), false)
  })
})
